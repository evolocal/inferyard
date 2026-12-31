package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/internal/bundles"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/matrix"
	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
	"inferyard/internal/supervisor"
)

type evalStartupFailure struct {
	configKey   string
	contextSize int
	code        supervisor.FailureCode
	detail      string
}

func matchEvalStartupFailure(failures []evalStartupFailure, configKey string, ctxSize int) (evalStartupFailure, bool) {
	for _, f := range failures {
		if f.configKey == configKey && ctxSize >= f.contextSize {
			return f, true
		}
	}
	return evalStartupFailure{}, false
}

func evalRunSuites(ctx context.Context, a *parsedOpts, deps evalDeps, prog evalProgress, res *evalResult, inspect provisioning.ModelInspectResult, selected provisioning.ModelInspectVariant, eng evalEngine, modelPath string, suites []evalSuite, reqCtx int) int {
	publishRoot, err := evalPublishRoot(a, res.OutDir)
	if err != nil {
		return emitIOError("eval", err)
	}
	node, _ := deps.hostnameFn()
	prog.event(4, "start", "运行测评")
	results, reportPaths, lims, codes, completed := map[string]any{}, map[string]string{}, []string{}, []int{}, 0
	shortCircuited, shortCircuitReason, skippedCount := false, "", 0
	baseCfgKey := strings.TrimSpace(modelPath) + "\x00" + strings.TrimSpace(eng.Path) + "\x00" + strings.TrimSpace(eng.Family)
	var startupFailures []evalStartupFailure
	for _, suite := range suites {
		suiteCtx := evalContextFor(suite.ID, reqCtx)
		if hit, ok := matchEvalStartupFailure(startupFailures, baseCfgKey, suiteCtx); ok {
			shortCircuited = true
			if shortCircuitReason == "" {
				shortCircuitReason = hit.detail
			}
			results[suite.ID] = map[string]any{
				"suite": suite.ID, "status": "skipped", "completeness": "incomplete",
				"reason": "skipped_after_" + string(hit.code), "skipped_reason": hit.detail,
			}
			skippedCount++
			prog.event(4, "skipped", "已跳过题集 "+suite.ID+"（前置启动失败："+string(hit.code)+"）")
			continue
		}
		mout := evalMatrixOut(res.OutDir, suite, len(suites) > 1)
		plan, pErr := evalMatrixPlan(suite, inspect, selected, eng, modelPath, suiteCtx, node, res.MemoryOverride)
		if pErr != nil {
			prog.event(4, "failed", pErr.Error())
			return emitCmdError("eval", pErr, cmdErrCfg{label: "eval matrix plan invalid"})
		}
		if err := os.MkdirAll(res.OutDir, 0o755); err != nil {
			return emitIOError("eval", err)
		}
		raw, err := json.MarshalIndent(plan, "", "  ")
		if err != nil {
			return emitIOError("eval", err)
		}
		planPath := filepath.Join(res.OutDir, "eval-plan-"+suite.DirKey+".json")
		if err := evidence.AtomicBytes(planPath, append(raw, '\n')); err != nil {
			return emitIOError("eval", err)
		}
		code, env, err := evalExecuteMatrix(ctx, deps, matrix.ExecuteOptions{PlanPath: planPath, OutDir: mout, Version: effectiveVersion(), Stderr: deps.stderr, PublishReportsRoot: publishRoot, PruneRaw: a.b("prune-raw"), AllowUnsafeModel: a.b("allow-unsafe-model"), MemoryOverride: res.MemoryOverride}, suite)
		if err != nil {
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				return emitCancelled("eval")
			}
			prog.event(4, "failed", err.Error())
			return emitCmdError("eval", err, cmdErrCfg{label: "eval matrix failed", includeCause: true})
		}
		summary, reportPath := evalSuiteSummary(suite, code, env)
		results[suite.ID] = summary
		if reportPath != "" {
			reportPaths[suite.ID] = reportPath
		}
		for _, l := range env.Limitations {
			if l != "" && !slices.Contains(lims, l) {
				lims = append(lims, l)
			}
		}
		codes = append(codes, code)
		if code == exitOK {
			completed++
		}
		prog.event(4, "done", "题集 "+suite.ID+"："+cmp.Or(env.Status, "done"))
		if code != exitOK {
			if failCode, failDetail := evalSuiteStartupFailure(env); failCode != "" {
				if !slices.Contains(lims, string(failCode)) {
					lims = append([]string{string(failCode)}, lims...)
				}
				startupFailures = append(startupFailures, evalStartupFailure{
					configKey:   baseCfgKey,
					contextSize: suiteCtx,
					code:        failCode,
					detail:      cmp.Or(failDetail, string(failCode)),
				})
			}
		}
	}
	overall := evalAggregateCode(codes)
	res.Status, res.ReportPaths = evalStatusForCode(overall), reportPaths
	sumMap := map[string]any{"status": res.Status, "suites_total": len(suites), "suites_completed": completed, "suites": results}
	if shortCircuited {
		sumMap["short_circuited"] = true
		sumMap["short_circuit_reason"] = shortCircuitReason
		sumMap["suites_skipped"] = skippedCount
	}
	res.Summary = sumMap
	if overall != exitOK && len(lims) == 0 {
		lims = append(lims, "matrix_incomplete")
	}
	if len(lims) > 0 {
		res.Reason = lims[0]
	}
	prog.event(5, "done", "完成摘要与报告路径")
	return emitEvalResultWithLims(overall, prog, res, lims, "")
}

func evalSuiteStartupFailure(env matrix.CommandEnvelope) (supervisor.FailureCode, string) {
	detail := stringField(env.Details, "failure_reason")
	for _, l := range env.Limitations {
		if code := supervisor.ExtractFailureCode(l); supervisor.IsStartupFailureCode(code) {
			return code, cmp.Or(detail, l)
		}
	}
	if code := supervisor.ExtractFailureCode(detail); supervisor.IsStartupFailureCode(code) {
		return code, detail
	}
	summaryPath := stringField(env.Details, "summary")
	if summaryPath == "" {
		return "", ""
	}
	raw, err := os.ReadFile(summaryPath)
	if err != nil {
		return "", ""
	}
	var doc struct {
		Trials []struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
		} `json:"trials"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return "", ""
	}
	for _, tr := range doc.Trials {
		if tr.Status != "failed" && tr.Status != "smoke_blocked" {
			continue
		}
		if code := supervisor.ExtractFailureCode(tr.Reason); supervisor.IsStartupFailureCode(code) {
			return code, strings.TrimSpace(tr.Reason)
		}
	}
	return "", ""
}

func evalAggregateCode(codes []int) int {
	rank := map[int]int{exitOK: 0, exitIncomplete: 1, exitBlocked: 2, exitError: 3, exitInterrupted: 4}
	best, bestRank := exitOK, 0
	for _, c := range codes {
		r, ok := rank[c]
		if !ok {
			r = 3
		}
		if r > bestRank {
			best, bestRank = c, r
		}
	}
	return best
}

func evalStatusForCode(code int) string {
	if s, ok := map[int]string{exitOK: "completed", exitBlocked: "blocked", exitIncomplete: "partial", exitInterrupted: "interrupted"}[code]; ok {
		return s
	}
	return "error"
}

func evalExecuteMatrix(ctx context.Context, deps evalDeps, opts matrix.ExecuteOptions, suite evalSuite) (int, matrix.CommandEnvelope, error) {
	if suite.Path == "" {
		return deps.matrixRunFn(ctx, opts)
	}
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
	return matrix.EvalSuiteMatrixDir(outDir, suite.DirKey, multi)
}

func evalMatrixPlan(suite evalSuite, inspect provisioning.ModelInspectResult, selected provisioning.ModelInspectVariant, eng evalEngine, modelPath string, ctxSize int, node string, memoryOverride bool) (map[string]any, error) {
	if strings.TrimSpace(eng.Path) == "" {
		return nil, errors.New("engine_path_missing")
	}
	engObj := map[string]any{"name": cmp.Or(eng.Name, eng.Family, "engine"), "path": eng.Path}
	if fam := strings.TrimSpace(eng.Family); fam != "" && evalPlanFamilyRE.MatchString(fam) {
		engObj["family"] = fam
	}
	modelName := cmp.Or(selected.Filename, selected.ID, filepath.Base(modelPath), "model")
	planDoc := map[string]any{
		"schema_version": 3,
		"run_id":         evalRunID(inspect.Repository, inspect.Revision, suite.DirKey),
		"node":           cmp.Or(strings.TrimSpace(node), "local"),
		"suite":          suite.ID,
		"groups": []any{map[string]any{
			"id":            "g1",
			"engines":       []any{engObj},
			"models":        []any{map[string]any{"name": modelName, "path": modelPath}},
			"context_sizes": []any{ctxSize},
		}},
	}
	if memoryOverride {
		planDoc["memory_override"] = true
	}
	return matrix.CheckPlan(planDoc)
}

func evalRunID(repo, rev, suite string) string {
	san := func(s string) string {
		return strings.Trim(evalSlugRE.ReplaceAllString(strings.ToLower(s), "-"), "-._")
	}
	revPart, suitePart := san(rev), cmp.Or(san(suite), "suite")
	if len(revPart) > 7 {
		revPart = revPart[:7]
	}
	revPart = cmp.Or(revPart, "rev")
	slug := san(strings.ReplaceAll(strings.ToLower(repo), "/", "-"))
	base := "eval-" + cmp.Or(slug, "model") + "-" + revPart + "-" + suitePart
	if len(base) > 64 {
		keep := max(1, len(slug)-(len(base)-64))
		slug = strings.Trim(slug[:min(keep, len(slug))], "-._")
		base = "eval-" + cmp.Or(slug, "m") + "-" + revPart + "-" + suitePart
	}
	if len(base) > 64 {
		base = strings.TrimRight(base[:64], "-._")
	}
	return base
}

func evalSuiteSummary(suite evalSuite, code int, env matrix.CommandEnvelope) (map[string]any, string) {
	reportPath := cmp.Or(stringField(env.Details, "published_studio_report"), stringField(env.Details, "studio_report"))
	return map[string]any{
		"suite": suite.ID, "status": env.Status, "completeness": env.Completeness,
		"exit_code": code, "evidence_dir": derefStr(env.EvidenceDir),
		"limitations": env.Limitations, "details": env.Details,
	}, reportPath
}

func evalPublishRoot(a *parsedOpts, outDir string) (string, error) {
	if a.has("reports-root") {
		if t := strings.TrimSpace(a.s("reports-root")); t != "" {
			return evidence.ResolvePath(t)
		}
		return "", nil
	}
	if isSubpath(filepath.Clean(outDir), filepath.Clean(os.TempDir())) {
		return "", nil
	}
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
			if aErr != nil {
				abs = expanded
			}
			return evalEngineSpec{Family: evalInferEngineFamily(abs), LocalPath: abs}, nil
		}
	}
	if _, ok := engine.CapabilitiesOf(req); ok {
		return evalEngineSpec{Family: engine.CanonicalID(req)}, nil
	}
	return evalEngineSpec{}, fmt.Errorf("invalid --engine %q: expected auto, an engine family, or a local engine path", raw)
}

func evalAcquireFailure(ctx context.Context, prog evalProgress, res *evalResult, err error) int {
	if errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
		return emitCancelled("eval")
	}
	pe, ok := errors.AsType[*provisioning.PreparationError](err)
	if !ok || pe == nil {
		prog.event(2, "failed", err.Error())
		return emitCmdError("eval", err, cmdErrCfg{label: "eval acquisition failed", includeCause: true})
	}
	code := cmp.Or(pe.Code, exitBlocked)
	res.Status, res.Reason = pick(code == exitBlocked, "blocked", "error"), cmp.Or(strings.TrimSpace(pe.Reason), "preparation_failed")
	res.Message = cmp.Or(stringField(pe.Details, "message"), err.Error())
	if eng, ok := pe.Details["engine"].(map[string]any); ok {
		res.Engine = evalEngineFromDet(eng)
	}
	repMap, _ := pe.Details["security_report"].(map[string]any)
	if rep, ok := modelguard.ReportFromMap(repMap); ok {
		res.LocalSecurity = &rep
	}
	prog.event(2, "failed", res.Message)
	return emitEvalResult(code, prog, res, "eval: "+res.Reason+": "+res.Message)
}

func defaultEvalProbeService(ctx context.Context, req evalProbeRequest) (evalProbeResult, error) {
	sup, err := matrix.NewServiceSupervisor(req.StateDir, 0)
	if err != nil {
		return evalProbeResult{}, err
	}
	sup.ConfigureLocalNode(effectiveVersion(), "")
	defer func() { _ = sup.Close() }()
	ep, err := sup.StartAndWait(ctx, map[string]any{
		"model_path": req.ModelPath, "model_name": req.ModelName,
		"engine_path": req.EnginePath, "engine_name": req.EngineName,
		"engine_family": req.EngineFamily, "context_size": req.ContextSize,
	})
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
			if err != nil {
				return nil, err
			}
			if !slices.ContainsFunc(out, func(o evalSuite) bool { return o.ID == spec.ID }) {
				out = append(out, spec)
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("at least one --suite is required")
	}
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
	if _, err := bundles.ValidateStandaloneBundleBytes(rawJSON); err != nil {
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
		if err != nil {
			return "", err
		}
		return evidence.ResolvePath(expanded)
	}
	home, err := deps.homeDirFn()
	if err != nil || strings.TrimSpace(home) == "" {
		return "", errors.New("cannot resolve user home for default --out")
	}
	return evalDefaultOut(home, inspect.Repository, inspect.Revision), nil
}

func evalContextFor(suite string, requested int) int {
	if requested > 0 {
		return requested
	}
	if suite == "agent-interaction" {
		return 204800
	}
	return bundles.RecommendedContextSize(nil, suite)
}

func evalProbeContext(suites []evalSuite, requested int) int {
	out := 8192
	for _, s := range suites {
		out = max(out, evalContextFor(s.ID, requested))
	}
	return out
}
