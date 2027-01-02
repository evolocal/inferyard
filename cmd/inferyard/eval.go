package main

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"inferyard/internal/matrix"
	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
)

const evalSpec = "url~ suite:ss variant~=auto context:i=0 engine~=auto token-env* out@ dry-run:b+ yes/y:b skip-bench:b+ allow-unsafe-model:b+ progress-json:b+ proxy-origin* timeout-seconds:f=1800 reports-root~ prune-raw:b+ json:b+"

var (
	evalBuiltinSuites = []string{"zh-core", "zh-smoke", "zh-os-ops", "zh-vision", "zh-svg-pelican", "agent-interaction"}
	evalSuiteTokenRE  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	evalPlanFamilyRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)
	evalSlugRE        = regexp.MustCompile(`[^a-z0-9._-]+`)
	evalBlockMessages = map[string]string{"engine_manual_required": "该引擎需手动安装", "engine_install_confirmation_required": "需要确认自动安装引擎；非交互模式请追加 --yes", "engine_install_declined": "用户拒绝了引擎自动安装", "engine_family_unavailable": "指定的引擎族在本机不可用，请改用 --engine auto 或安装对应引擎"}
)

type (
	evalDeps struct {
		stderr         io.Writer
		isTTYFn        func() bool
		inspectFn      func(context.Context, provisioning.ModelInspectOptions) (provisioning.ModelInspectResult, error)
		acquireFn      func(context.Context, provisioning.ModelAcquireOptions, string, bool, bool) (map[string]any, error)
		acquireModelFn func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error)
		matrixRunFn    func(context.Context, matrix.ExecuteOptions) (int, matrix.CommandEnvelope, error)
		probeServiceFn func(context.Context, evalProbeRequest) (evalProbeResult, error)
		inspectLocalFn func(context.Context, modelguard.LocalInspectRequest, modelguard.Policy) (modelguard.Report, error)
		homeDirFn      func() (string, error)
		hostnameFn     func() (string, error)
	}
	evalProbeRequest struct {
		StateDir, ModelPath, ModelName, EnginePath, EngineName, EngineFamily string
		ContextSize                                                          int
	}
	evalProbeResult struct {
		URL, ServedModel, LogPath string
		ServerPID                 int
	}
	evalSuite  struct{ ID, Path, DirKey string }
	evalEngine struct {
		Name, Path, Family string
		Info               map[string]any
	}
	evalEngineSpec struct{ Family, LocalPath string }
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
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		pos, rest = strings.TrimSpace(args[0]), args[1:]
	}
	a, code := parseOptsCore("eval", rest, evalSpec, 1, "", nil)
	if code >= 0 {
		return nil, "", code
	}
	if extra := a.fs.Args(); len(extra) > 0 {
		if pos != "" {
			return nil, "", emitArgumentError("eval", "unexpected positional arguments")
		}
		pos = strings.TrimSpace(extra[0])
	}
	flagURL := strings.TrimSpace(a.s("url"))
	if pos != "" && flagURL != "" {
		return nil, "", emitArgumentError("eval", "pass the model URL either as a positional argument or --url, not both")
	}
	if url := cmp.Or(pos, flagURL); url != "" {
		return a, url, -1
	}
	return nil, "", emitArgumentError("eval", "model URL is required (positional argument or --url)")
}
func runEvalWithDeps(ctx context.Context, args []string, deps evalDeps) int {
	a, rawURL, code := parseEvalArgs(args)
	if code >= 0 {
		return code
	}
	suites, err := resolveEvalSuites(a.ss("suite"))
	if err != nil {
		return emitArgumentError("eval", err.Error())
	}
	if a.i("context") < 0 {
		return emitArgumentError("eval", "--context must be non-negative")
	}
	spec, err := evalParseEngineFlag(a.s("engine"))
	if err != nil {
		return emitArgumentError("eval", err.Error())
	}
	prog := evalProgress{w: deps.stderr, json: a.b("progress-json")}
	res := &evalResult{RawURL: rawURL, Suites: suites, AllowUnsafe: a.b("allow-unsafe-model"), Yes: a.b("yes"),
		JSONOutput: a.b("json"), TokenEnv: strings.TrimSpace(a.s("token-env")), VariantSelector: strings.TrimSpace(a.s("variant"))}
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
	if inspect.Security.Blocked() && !inspect.Security.CanOverride {
		return block(modelguard.ErrorCodeBlocked, "模型被安全策略阻断且不可人工覆盖")
	}
	if !dryRun && inspect.Security.Blocked() && !res.AllowUnsafe {
		return block(modelguard.ErrorCodeBlocked, "模型命中可覆盖的启发式安全阻断；确认风险后追加 --allow-unsafe-model")
	}
	if inspect.Security.Blocked() && inspect.Security.CanOverride && res.AllowUnsafe {
		res.SecurityOverride = true
	}
	selected, err := provisioning.SelectInspectVariant(inspect, res.VariantSelector)
	if err != nil {
		return block("invalid_input", err.Error())
	}
	res.Selected = &selected
	res.Engine = evalEngine{Name: inspect.Engine.Family, Family: inspect.Engine.Family}
	if dryRun {
		res.OutDir, _ = evalResolveOut(a, deps, inspect)
		res.Status = "planned"
		prog.event(1, "done", "预检完成")
		prog.event(5, "done", "计划完成（--dry-run 不下载模型）")
		return emitEvalResult(exitOK, prog, res, "")
	}
	if reason, msg := evalPreflightBlock(inspect, selected, res, deps.isTTYFn()); reason != "" {
		return block(reason, msg)
	}
	outDir, err := evalResolveOut(a, deps, inspect)
	if err != nil {
		return emitCmdError("eval", err, cmdErrCfg{label: "eval out failed"})
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return emitIOError("eval", err)
	}
	res.OutDir = outDir
	prog.event(1, "done", "预检完成")
	prog.event(2, "start", "下载模型与落盘复审")
	modelPath, eng, mCode, done := evalMaterialize(ctx, deps, prog, res, a, inspect, selected, spec, outDir)
	if done {
		return mCode
	}
	res.ModelPath, res.Engine = modelPath, eng
	if a.b("skip-bench") {
		return evalRunSkipBench(ctx, deps, prog, res, modelPath, eng, suites, a.i("context"))
	}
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
		r.MemoryOverride = true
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
		ExpectedSize: pick(selected.Bytes > 0, &selected.Bytes, nil),
		TokenEnv:     res.TokenEnv, ProxyOrigin: strings.TrimSpace(a.s("proxy-origin")), Resume: true,
		AllowUnsafeModel: res.AllowUnsafe, Timeout: parseTransferTimeout(a.f("timeout-seconds"))}
	modelPath, reusable, localRep := evalTryReuseModel(ctx, deps, modelDir, inspect, selected)
	var eng evalEngine
	if reusable {
		res.ModelPath, res.LocalSecurity = modelPath, &localRep
		if localRep.Blocked() {
			if !localRep.CanOverride || !res.AllowUnsafe {
				return fail(exitBlocked, modelguard.ErrorCodeBlocked, "本地已落盘模型复审阻断")
			}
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
		if strings.TrimSpace(modelPath) == "" {
			return fail(exitError, "model_path_missing", "模型下载结果缺少本地模型路径")
		}
		rep, aErr := deps.inspectLocalFn(ctx, modelguard.LocalInspectRequest{ModelPath: modelPath, ModelName: selected.Filename,
			Format: selected.Kind, SourcePlatform: inspect.Platform, SourceRepo: inspect.Repository,
			SourceRevision: inspect.Revision, SourceURL: inspect.SourceURL}, modelguard.ActivePolicy())
		if aErr != nil {
			rep = modelguard.Report{Verdict: modelguard.VerdictPass}
		}
		res.LocalSecurity = &rep
		if rep.Blocked() {
			if !rep.CanOverride || !res.AllowUnsafe {
				return fail(exitBlocked, modelguard.ErrorCodeBlocked, "本地已落盘模型复审阻断")
			}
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
		if errors.Is(err, context.Canceled) || ctx.Err() != nil {
			return emitCancelled("eval")
		}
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
