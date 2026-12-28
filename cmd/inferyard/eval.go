package main
import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/matrix"
	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
)
const evalSpec = "url~ suite:ss variant~=auto context:i=0 engine~=auto token-env* out@ dry-run:b+ yes/y:b skip-bench:b+ allow-unsafe-model:b+ progress-json:b+ proxy-origin* timeout-seconds:f=1800 reports-root~ prune-raw:b+"
var (
	evalBuiltinSuites = []string{"zh-core", "zh-smoke", "zh-os-ops", "zh-svg-pelican", "agent-interaction"}
	evalSuiteTokenRE  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	evalPlanFamilyRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)
	evalSlugRE        = regexp.MustCompile(`[^a-z0-9._-]+`)
	evalBlockMessages = map[string]string{"engine_manual_required": "该引擎需手动安装", "engine_install_confirmation_required": "需要确认自动安装引擎；非交互模式请追加 --yes", "engine_install_declined": "用户拒绝了引擎自动安装", "engine_family_unavailable": "指定的引擎族在本机不可用，请改用 --engine auto 或安装对应引擎"}
)
type (
	evalDeps struct{ stderr io.Writer; isTTYFn func() bool; inspectFn func(context.Context, provisioning.ModelInspectOptions) (provisioning.ModelInspectResult, error); acquireFn func(context.Context, provisioning.ModelAcquireOptions, string, bool, bool) (map[string]any, error); acquireModelFn func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error); matrixRunFn func(context.Context, matrix.ExecuteOptions) (int, matrix.CommandEnvelope, error); probeServiceFn func(context.Context, evalProbeRequest) (evalProbeResult, error); inspectLocalFn func(context.Context, modelguard.LocalInspectRequest, modelguard.Policy) (modelguard.Report, error); homeDirFn func() (string, error); hostnameFn func() (string, error) }
	evalProbeRequest struct{ StateDir, ModelPath, ModelName, EnginePath, EngineName, EngineFamily string; ContextSize int }
	evalProbeResult  struct{ URL, ServedModel, LogPath string; ServerPID int }
	evalSuite        struct{ ID, Path, DirKey string }
	evalEngine       struct{ Name, Path, Family string; Info map[string]any }
	evalEngineSpec   struct{ Family, LocalPath string }
)
func init() { registerCmds(map[string]func([]string) int{"eval": handleEval}) }
func handleEval(args []string) int {
	ctx, stop := termCtx()
	defer stop()
	return runEvalWithDeps(ctx, args, defaultEvalDeps())
}
func defaultEvalDeps() evalDeps {
	return evalDeps{stderr: os.Stderr, isTTYFn: func() bool { return isTerminalFile(os.Stdin) }, inspectFn: provisioning.InspectModelSource,
		acquireFn: acquireModelWithEngine, acquireModelFn: provisioning.AcquireModel, matrixRunFn: matrix.ExecuteMatrixRun,
		probeServiceFn: defaultEvalProbeService, inspectLocalFn: modelguard.InspectLocalModel, homeDirFn: os.UserHomeDir, hostnameFn: os.Hostname}
}
func parseEvalArgs(args []string) (*parsedOpts, string, int) {
	pos, rest := "", args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") { pos, rest = strings.TrimSpace(args[0]), args[1:] }
	a, code := parseOptsCore("eval", rest, evalSpec, 1, "", nil)
	if code >= 0 { return nil, "", code }
	if extra := a.fs.Args(); len(extra) > 0 {
		if pos != "" { return nil, "", emitArgumentError("eval", "unexpected positional arguments") }
		pos = strings.TrimSpace(extra[0])
	}
	flagURL := strings.TrimSpace(a.s("url"))
	if pos != "" && flagURL != "" { return nil, "", emitArgumentError("eval", "pass the model URL either as a positional argument or --url, not both") }
	if url := cmp.Or(pos, flagURL); url != "" { return a, url, -1 }
	return nil, "", emitArgumentError("eval", "model URL is required (positional argument or --url)")
}
func runEvalWithDeps(ctx context.Context, args []string, deps evalDeps) int {
	a, rawURL, code := parseEvalArgs(args)
	if code >= 0 { return code }
	suites, err := resolveEvalSuites(a.ss("suite"))
	if err != nil { return emitArgumentError("eval", err.Error()) }
	if a.i("context") < 0 { return emitArgumentError("eval", "--context must be non-negative") }
	spec, err := evalParseEngineFlag(a.s("engine"))
	if err != nil { return emitArgumentError("eval", err.Error()) }
	prog := evalProgress{w: deps.stderr, json: a.b("progress-json")}
	res := &evalResult{RawURL: rawURL, Suites: suites, AllowUnsafe: a.b("allow-unsafe-model"), Yes: a.b("yes"),
		TokenEnv: strings.TrimSpace(a.s("token-env")), VariantSelector: strings.TrimSpace(a.s("variant"))}
	block := func(reason, msg string) int {
		res.Status, res.Reason, res.Message = "blocked", reason, msg
		prog.event(1, "failed", msg)
		return emitEvalResult(exitBlocked, prog, res, "eval: "+reason+pick(msg != "", ": "+msg, ""))
	}
	prog.event(1, "start", "解析模型来源与安全预检")
	inspect, err := deps.inspectFn(ctx, provisioning.ModelInspectOptions{URL: rawURL, Kind: "auto", TokenEnv: res.TokenEnv,
		ProxyOrigin: strings.TrimSpace(a.s("proxy-origin")), Suites: evalSuiteIDs(suites)})
	if err != nil {
		prog.event(1, "failed", err.Error())
		return emitCmdError("eval", err, cmdErrCfg{label: "eval inspect failed", includeCause: true})
	}
	res.Inspect = inspect
	dryRun := a.b("dry-run")
	if inspect.Security.Blocked() && !inspect.Security.CanOverride { return block(modelguard.ErrorCodeBlocked, "模型被安全策略阻断且不可人工覆盖") }
	if !dryRun && inspect.Security.Blocked() && !res.AllowUnsafe { return block(modelguard.ErrorCodeBlocked, "模型命中可覆盖的启发式安全阻断；确认风险后追加 --allow-unsafe-model") }
	if inspect.Security.Blocked() && inspect.Security.CanOverride && res.AllowUnsafe { res.SecurityOverride = true }
	selected, err := provisioning.SelectInspectVariant(inspect, res.VariantSelector)
	if err != nil { return block("invalid_input", err.Error()) }
	res.Selected = &selected
	res.Engine = evalEngine{Name: inspect.Engine.Family, Family: inspect.Engine.Family}
	if dryRun {
		res.OutDir, _ = evalResolveOut(a, deps, inspect)
		res.Status = "planned"
		prog.event(1, "done", "预检完成")
		prog.event(5, "done", "计划完成（--dry-run 不下载模型）")
		return emitEvalResult(exitOK, prog, res, "")
	}
	if reason, msg := evalPreflightBlock(inspect, selected, res, deps.isTTYFn()); reason != "" { return block(reason, msg) }
	outDir, err := evalResolveOut(a, deps, inspect)
	if err != nil {
		return emitCmdError("eval", err, cmdErrCfg{label: "eval out failed"})
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil { return emitIOError("eval", err) }
	res.OutDir = outDir
	prog.event(1, "done", "预检完成")
	prog.event(2, "start", "下载模型与落盘复审")
	modelPath, eng, mCode, done := evalMaterialize(ctx, deps, prog, res, a, inspect, selected, spec, outDir)
	if done { return mCode }
	res.ModelPath, res.Engine = modelPath, eng
	if a.b("skip-bench") { return evalRunSkipBench(ctx, deps, prog, res, modelPath, eng, suites, a.i("context")) }
	return evalRunSuites(ctx, a, deps, prog, res, inspect, selected, eng, modelPath, suites, a.i("context"))
}
func evalPreflightBlock(inspect provisioning.ModelInspectResult, selected provisioning.ModelInspectVariant, r *evalResult, isTTY bool) (string, string) {
	switch {
	case !selected.DiskOK:
		r.Alternatives = evalAlternatives(inspect, selected)
		return "insufficient_disk_space", "目标磁盘空间不足，无法容纳所选变体"
	case selected.Fit == "wont_fit" && !r.Yes:
		r.Alternatives = evalAlternatives(inspect, selected)
		return "insufficient_memory", "目标变体显存/内存不足；请改用备选变体，或用 --yes 显式覆盖"
	case r.Yes && selected.Fit == "wont_fit":
		r.Message = "已由 --yes 显式覆盖显存不足提示"
	case !r.Yes && inspect.NeedsVariantSelect && strings.EqualFold(r.VariantSelector, "auto") && !isTTY:
		return "confirmation_required", "存在多个可用变体；非交互模式需显式指定 --variant 或 --yes"
	}
	return "", ""
}
func evalMaterialize(ctx context.Context, deps evalDeps, prog evalProgress, res *evalResult, a *parsedOpts, inspect provisioning.ModelInspectResult, selected provisioning.ModelInspectVariant, spec evalEngineSpec, outDir string) (string, evalEngine, int, bool) {
	fail := func(code int, reason, msg string) (string, evalEngine, int, bool) {
		res.Status, res.Reason, res.Message = pick(code == exitBlocked, "blocked", "error"), reason, msg
		prog.event(2, "failed", msg)
		return "", evalEngine{}, emitEvalResult(code, prog, res, "eval: "+reason+pick(msg != "", ": "+msg, "")), true
	}
	modelDir := filepath.Join(outDir, "model")
	acqOpts := provisioning.ModelAcquireOptions{Source: selected.PinnedURL, OutDir: modelDir, Kind: selected.Kind,
		TokenEnv: res.TokenEnv, ProxyOrigin: strings.TrimSpace(a.s("proxy-origin")), Resume: true,
		AllowUnsafeModel: res.AllowUnsafe, Timeout: parseTransferTimeout(a.f("timeout-seconds"))}
	modelPath, reusable, localRep := evalTryReuseModel(ctx, deps, modelDir, inspect, selected)
	var eng evalEngine
	if reusable {
		res.ModelPath, res.LocalSecurity = modelPath, &localRep
		if localRep.Blocked() {
			if !localRep.CanOverride || !res.AllowUnsafe { return fail(exitBlocked, modelguard.ErrorCodeBlocked, "本地已落盘模型复审阻断") }
			res.SecurityOverride = true
		}
		prog.event(2, "done", "复用已下载模型："+modelPath)
		reuseEng, reason, err := evalEnsureReuseEngine(ctx, deps, outDir, selected, spec, acqOpts, res.Yes)
		if err != nil {
			prog.event(2, "failed", err.Error())
			return "", evalEngine{}, emitCmdError("eval", err, cmdErrCfg{label: "eval engine install failed", includeCause: true}), true
		}
		if reason != "" {
			res.Engine = reuseEng
			return fail(exitBlocked, reason, cmp.Or(evalBlockMessages[reason], reason))
		}
		eng = reuseEng
	} else {
		det, err := evalAcquire(ctx, deps, spec, acqOpts, filepath.Join(outDir, "engines"), res.Yes)
		if err != nil {
			return "", evalEngine{}, evalAcquireFailure(ctx, prog, res, err), true
		}
		engDet, _ := det["engine"].(map[string]any)
		eng = evalEngineFromDet(engDet)
		status := stringField(engDet, "status")
		if status == "manual_required" || status == "skipped_by_user" {
			reason := pick(status == "manual_required", "engine_manual_required", "engine_install_declined")
			res.Engine = eng
			return fail(exitBlocked, reason, cmp.Or(evalBlockMessages[reason], reason))
		}
		if spec.Family != "" && !strings.EqualFold(eng.Family, spec.Family) {
			res.Engine = eng
			return fail(exitBlocked, "engine_family_unavailable", "自动解析得到的引擎族为 "+cmp.Or(eng.Family, "unknown")+"，与 --engine "+spec.Family+" 不一致")
		}
		modelPath = stringField(det, "model")
		if strings.TrimSpace(modelPath) == "" { return fail(exitError, "model_path_missing", "模型下载结果缺少本地模型路径") }
		rep, aErr := deps.inspectLocalFn(ctx, modelguard.LocalInspectRequest{ModelPath: modelPath, ModelName: selected.Filename,
			Format: selected.Kind, SourcePlatform: inspect.Platform, SourceRepo: inspect.Repository,
			SourceRevision: inspect.Revision, SourceURL: inspect.SourceURL}, modelguard.ActivePolicy())
		if aErr != nil {
			rep = modelguard.Report{Verdict: modelguard.VerdictPass}
		}
		res.LocalSecurity = &rep
		if rep.Blocked() {
			if !rep.CanOverride || !res.AllowUnsafe { return fail(exitBlocked, modelguard.ErrorCodeBlocked, "本地已落盘模型复审阻断") }
			res.SecurityOverride = true
		}
		prog.event(2, "done", "模型已下载并通过落盘复审："+modelPath)
	}
	return modelPath, eng, 0, false
}
func evalAcquire(ctx context.Context, deps evalDeps, spec evalEngineSpec, opts provisioning.ModelAcquireOptions, enginesRoot string, yes bool) (map[string]any, error) {
	if spec.LocalPath != "" {
		det, err := deps.acquireModelFn(ctx, opts)
		if err == nil {
			det["engine"] = map[string]any{"status": "local_path", "path": spec.LocalPath, "family": spec.Family}
		}
		return det, err
	}
	return deps.acquireFn(ctx, opts, enginesRoot, yes, false)
}
func evalRunSkipBench(ctx context.Context, deps evalDeps, prog evalProgress, res *evalResult, modelPath string, eng evalEngine, suites []evalSuite, reqCtx int) int {
	prog.event(3, "start", "启动临时服务并探活")
	pr, err := deps.probeServiceFn(ctx, evalProbeRequest{StateDir: filepath.Join(res.OutDir, "probe"),
		ModelPath: modelPath, ModelName: cmp.Or(res.Selected.Filename, filepath.Base(modelPath)),
		EnginePath: eng.Path, EngineName: cmp.Or(eng.Name, eng.Family), EngineFamily: eng.Family,
		ContextSize: evalProbeContext(suites, reqCtx)})
	if err != nil {
		if errors.Is(err, context.Canceled) || ctx.Err() != nil { return emitCancelled("eval") }
		res.Status, res.Reason, res.Message = "error", "service_probe_failed", err.Error()
		prog.event(3, "failed", err.Error())
		return emitEvalResult(exitError, prog, res, "eval: service_probe_failed: "+err.Error())
	}
	res.Extra = map[string]any{"probe": map[string]any{"url": pr.URL, "served_model": pr.ServedModel, "log_path": pr.LogPath, "server_pid": pr.ServerPID}}
	res.Status = "ready"
	prog.event(3, "done", "服务已就绪并干净停止")
	prog.event(4, "skipped", "--skip-bench 已跳过测评")
	prog.event(5, "done", "就绪摘要已输出")
	return emitEvalResult(exitOK, prog, res, "")
}
func evalRunSuites(ctx context.Context, a *parsedOpts, deps evalDeps, prog evalProgress, res *evalResult, inspect provisioning.ModelInspectResult, selected provisioning.ModelInspectVariant, eng evalEngine, modelPath string, suites []evalSuite, reqCtx int) int {
	publishRoot, err := evalPublishRoot(a, res.OutDir)
	if err != nil { return emitIOError("eval", err) }
	node, _ := deps.hostnameFn()
	prog.event(4, "start", "运行测评")
	results, reportPaths, lims, codes, completed := map[string]any{}, map[string]string{}, []string{}, []int{}, 0
	for _, suite := range suites {
		mout := evalMatrixOut(res.OutDir, suite, len(suites) > 1)
		plan, pErr := evalMatrixPlan(suite, inspect, selected, eng, modelPath, evalContextFor(suite.ID, reqCtx), node)
		if pErr != nil {
			prog.event(4, "failed", pErr.Error())
			return emitCmdError("eval", pErr, cmdErrCfg{label: "eval matrix plan invalid"})
		}
		if err := os.MkdirAll(mout, 0o755); err != nil { return emitIOError("eval", err) }
		raw, err := json.MarshalIndent(plan, "", "  ")
		if err != nil { return emitIOError("eval", err) }
		planPath := filepath.Join(mout, "matrix-plan.json")
		if err := evidence.AtomicBytes(planPath, append(raw, '\n')); err != nil { return emitIOError("eval", err) }
		code, env, err := evalExecuteMatrix(ctx, deps, matrix.ExecuteOptions{PlanPath: planPath, OutDir: mout, Version: effectiveVersion(), Stderr: deps.stderr, PublishReportsRoot: publishRoot, PruneRaw: a.b("prune-raw")}, suite)
		if err != nil {
			if errors.Is(err, context.Canceled) || ctx.Err() != nil { return emitCancelled("eval") }
			prog.event(4, "failed", err.Error())
			return emitCmdError("eval", err, cmdErrCfg{label: "eval matrix failed", includeCause: true})
		}
		summary, reportPath := evalSuiteSummary(suite, code, env)
		results[suite.ID] = summary
		if reportPath != "" { reportPaths[suite.ID] = reportPath }
		for _, l := range env.Limitations {
			if l != "" && !slices.Contains(lims, l) { lims = append(lims, l) }
		}
		codes = append(codes, code)
		if code == exitOK { completed++ }
		prog.event(4, "done", "题集 "+suite.ID+"："+cmp.Or(env.Status, "done"))
	}
	overall := evalAggregateCode(codes)
	res.Status, res.ReportPaths = evalStatusForCode(overall), reportPaths
	res.Summary = map[string]any{"status": res.Status, "suites_total": len(suites), "suites_completed": completed, "suites": results}
	if overall != exitOK && len(lims) == 0 { lims = append(lims, "matrix_incomplete") }
	if len(lims) > 0 { res.Reason = lims[0] }
	prog.event(5, "done", "完成摘要与报告路径")
	return emitEvalResultWithLims(overall, prog, res, lims, "")
}
func evalAggregateCode(codes []int) int {
	rank := map[int]int{exitOK: 0, exitIncomplete: 1, exitBlocked: 2, exitError: 3, exitInterrupted: 4}
	best, bestRank := exitOK, 0
	for _, c := range codes {
		r, ok := rank[c]
		if !ok { r = 3 }
		if r > bestRank { best, bestRank = c, r }
	}
	return best
}
func evalStatusForCode(code int) string {
	if s, ok := map[int]string{exitOK: "completed", exitBlocked: "blocked", exitIncomplete: "partial", exitInterrupted: "interrupted"}[code]; ok { return s }
	return "error"
}
func evalExecuteMatrix(ctx context.Context, deps evalDeps, opts matrix.ExecuteOptions, suite evalSuite) (int, matrix.CommandEnvelope, error) {
	if suite.Path == "" { return deps.matrixRunFn(ctx, opts) }
	wd, err := os.Getwd()
	if err != nil {
		return 0, matrix.CommandEnvelope{}, err
	}
	if err := os.Chdir(filepath.Dir(suite.Path)); err != nil {
		return 0, matrix.CommandEnvelope{}, err
	}
	defer func() { _ = os.Chdir(wd) }()
	return deps.matrixRunFn(ctx, opts)
}
func evalMatrixOut(outDir string, suite evalSuite, multi bool) string {
	if !multi { return filepath.Join(outDir, "matrix") }
	return filepath.Join(outDir, "matrix-"+suite.DirKey)
}
func evalMatrixPlan(suite evalSuite, inspect provisioning.ModelInspectResult, selected provisioning.ModelInspectVariant, eng evalEngine, modelPath string, ctxSize int, node string) (map[string]any, error) {
	if strings.TrimSpace(eng.Path) == "" { return nil, errors.New("engine_path_missing") }
	engObj := map[string]any{"name": cmp.Or(eng.Name, eng.Family, "engine"), "path": eng.Path}
	if fam := strings.TrimSpace(eng.Family); fam != "" && evalPlanFamilyRE.MatchString(fam) { engObj["family"] = fam }
	modelName := cmp.Or(selected.Filename, selected.ID, filepath.Base(modelPath), "model")
	return matrix.CheckPlan(map[string]any{"schema_version": 3, "run_id": evalRunID(inspect.Repository, inspect.Revision, suite.DirKey),
		"node": cmp.Or(strings.TrimSpace(node), "local"), "suite": suite.ID,
		"groups": []any{map[string]any{"id": "g1", "engines": []any{engObj}, "models": []any{map[string]any{"name": modelName, "path": modelPath}}, "context_sizes": []any{ctxSize}}}})
}
func evalRunID(repo, rev, suite string) string {
	san := func(s string) string {
		return strings.Trim(evalSlugRE.ReplaceAllString(strings.ToLower(s), "-"), "-._")
	}
	revPart, suitePart := san(rev), cmp.Or(san(suite), "suite")
	if len(revPart) > 7 { revPart = revPart[:7] }
	revPart = cmp.Or(revPart, "rev")
	slug := san(strings.ReplaceAll(strings.ToLower(repo), "/", "-"))
	base := "eval-" + cmp.Or(slug, "model") + "-" + revPart + "-" + suitePart
	if len(base) > 64 {
		keep := max(1, len(slug)-(len(base)-64))
		slug = strings.Trim(slug[:min(keep, len(slug))], "-._")
		base = "eval-" + cmp.Or(slug, "m") + "-" + revPart + "-" + suitePart
	}
	if len(base) > 64 { base = strings.TrimRight(base[:64], "-._") }
	return base
}
func evalSuiteSummary(suite evalSuite, code int, env matrix.CommandEnvelope) (map[string]any, string) {
	reportPath := cmp.Or(stringField(env.Details, "published_studio_report"), stringField(env.Details, "studio_report"))
	return map[string]any{"suite": suite.ID, "status": env.Status, "completeness": env.Completeness,
		"exit_code": code, "evidence_dir": derefStr(env.EvidenceDir), "limitations": env.Limitations, "details": env.Details}, reportPath
}
func evalPublishRoot(a *parsedOpts, outDir string) (string, error) {
	if a.has("reports-root") {
		if t := strings.TrimSpace(a.s("reports-root")); t != "" { return evidence.ResolvePath(t) }
		return "", nil
	}
	if isSubpath(filepath.Clean(outDir), filepath.Clean(os.TempDir())) { return "", nil }
	return defaultStudioReportsRoot(), nil
}
func evalParseEngineFlag(raw string) (evalEngineSpec, error) {
	req := strings.TrimSpace(raw)
	if req == "" || strings.EqualFold(req, "auto") {
		return evalEngineSpec{}, nil
	}
	if expanded, err := evalExpandHome(req); err == nil {
		if info, sErr := os.Stat(expanded); sErr == nil && (info.IsDir() || info.Mode().IsRegular()) {
			abs, aErr := evidence.AbsolutePreserveLinks(expanded)
			if aErr != nil { abs = expanded }
			return evalEngineSpec{Family: evalInferEngineFamily(abs), LocalPath: abs}, nil
		}
	}
	if _, ok := engine.CapabilitiesOf(req); ok {
		return evalEngineSpec{Family: engine.CanonicalID(req)}, nil
	}
	return evalEngineSpec{}, fmt.Errorf("invalid --engine %q: expected auto, an engine family, or a local engine path", raw)
}
func evalAcquireFailure(ctx context.Context, prog evalProgress, res *evalResult, err error) int {
	if errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) { return emitCancelled("eval") }
	pe, ok := errors.AsType[*provisioning.PreparationError](err)
	if !ok || pe == nil {
		prog.event(2, "failed", err.Error())
		return emitCmdError("eval", err, cmdErrCfg{label: "eval acquisition failed", includeCause: true})
	}
	code := cmp.Or(pe.Code, exitBlocked)
	res.Status, res.Reason = pick(code == exitBlocked, "blocked", "error"), cmp.Or(strings.TrimSpace(pe.Reason), "preparation_failed")
	res.Message = cmp.Or(stringField(pe.Details, "message"), err.Error())
	if eng, ok := pe.Details["engine"].(map[string]any); ok { res.Engine = evalEngineFromDet(eng) }
	repMap, _ := pe.Details["security_report"].(map[string]any)
	if rep, ok := modelguard.ReportFromMap(repMap); ok { res.LocalSecurity = &rep }
	prog.event(2, "failed", res.Message)
	return emitEvalResult(code, prog, res, "eval: "+res.Reason+": "+res.Message)
}
func defaultEvalProbeService(ctx context.Context, req evalProbeRequest) (evalProbeResult, error) {
	sup, err := matrix.NewServiceSupervisor(req.StateDir, 0)
	if err != nil {
		return evalProbeResult{}, err
	}
	defer sup.StopOwned()
	ep, err := sup.StartAndWait(ctx, map[string]any{"model_path": req.ModelPath, "model_name": req.ModelName, "engine_path": req.EnginePath, "engine_name": req.EngineName, "engine_family": req.EngineFamily, "context_size": req.ContextSize})
	if err != nil {
		return evalProbeResult{}, err
	}
	return evalProbeResult{URL: ep.URL, ServedModel: ep.ServedModel, LogPath: ep.LogPath, ServerPID: ep.ServerPID}, nil
}
func resolveEvalSuites(raw []string) ([]evalSuite, error) {
	if len(raw) == 0 {
		raw = []string{provisioning.DefaultEvalSuite}
	}
	out := make([]evalSuite, 0, len(raw))
	for _, item := range raw {
		if s := strings.TrimSpace(item); s != "" {
			spec, err := resolveEvalSuite(s)
			if err != nil { return nil, err }
			if !slices.ContainsFunc(out, func(o evalSuite) bool { return o.ID == spec.ID }) { out = append(out, spec) }
		}
	}
	if len(out) == 0 { return nil, errors.New("at least one --suite is required") }
	return out, nil
}
func resolveEvalSuite(raw string) (evalSuite, error) {
	if slices.Contains(evalBuiltinSuites, raw) {
		return evalSuite{ID: raw, DirKey: raw}, nil
	}
	expanded, err := evalExpandHome(raw)
	if err != nil {
		return evalSuite{}, fmt.Errorf("suite bundle %q: %v", raw, err)
	}
	_, statErr := os.Stat(expanded)
	if !strings.ContainsAny(raw, `/\`) && !strings.HasSuffix(strings.ToLower(raw), ".json") && statErr != nil {
		return evalSuite{}, fmt.Errorf("unsupported suite %q (available: %s, or a custom .json bundle path)", raw, strings.Join(evalBuiltinSuites, ", "))
	}
	resolved, err := evidence.ResolvePathStrict(expanded)
	if err != nil {
		return evalSuite{}, fmt.Errorf("suite bundle %q: %v", raw, err)
	}
	info, err := os.Stat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return evalSuite{}, fmt.Errorf("suite bundle %q is not a readable file", raw)
	}
	rawJSON, err := os.ReadFile(resolved)
	if err != nil {
		return evalSuite{}, fmt.Errorf("suite bundle %q: %v", raw, err)
	}
	if _, err := bundles.ValidateBundleBytes(rawJSON); err != nil {
		return evalSuite{}, fmt.Errorf("invalid suite bundle %q: %v", raw, err)
	}
	base := filepath.Base(resolved)
	if base == "." || !evalSuiteTokenRE.MatchString(base) {
		return evalSuite{}, fmt.Errorf("suite bundle filename %q is not a valid suite token", base)
	}
	return evalSuite{ID: base, Path: resolved, DirKey: strings.TrimSuffix(base, ".json")}, nil
}
func evalResolveOut(a *parsedOpts, deps evalDeps, inspect provisioning.ModelInspectResult) (string, error) {
	if raw := strings.TrimSpace(a.s("out")); raw != "" {
		expanded, err := evalExpandHome(raw)
		if err != nil { return "", err }
		return evidence.ResolvePath(expanded)
	}
	home, err := deps.homeDirFn()
	if err != nil || strings.TrimSpace(home) == "" { return "", errors.New("cannot resolve user home for default --out") }
	return evalDefaultOut(home, inspect.Repository, inspect.Revision), nil
}
func evalContextFor(suite string, requested int) int {
	if requested > 0 { return requested }
	if suite == "agent-interaction" { return 204800 }
	return 8192
}
func evalProbeContext(suites []evalSuite, requested int) int {
	out := 8192
	for _, s := range suites { out = max(out, evalContextFor(s.ID, requested)) }
	return out
}
