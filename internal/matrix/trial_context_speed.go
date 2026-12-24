package matrix

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/internal/reporting"
	rt "inferyard/internal/runtime"
)

func (e *NodeTrialExecutor) runContextSpeedTrial(ctx context.Context, jobDir string, params map[string]any) (outcome TrialOutcome, retErr error) {
	opsDir, resultsRoot := filepath.Join(jobDir, "ops"), filepath.Join(jobDir, "results")
	defer func() { _ = removeMatrixDirectChild(jobDir, opsDir) }()
	for _, dir := range []string{filepath.Join(opsDir, "candidates"), filepath.Join(opsDir, "bound"), filepath.Join(opsDir, "plans"), resultsRoot} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return TrialOutcome{State: "failed", Reason: err.Error()}, nil
		}
	}
	ctxPtr := optionalInt(params["context_size"])
	if ctxPtr == nil {
		return TrialOutcome{State: "failed", Reason: "context_unsupported"}, nil
	}
	port, err := allocateFreeLoopbackPort()
	if err != nil {
		return TrialOutcome{State: "failed", Reason: err.Error()}, nil
	}
	batchDir := filepath.Join(resultsRoot, "context-speed-batch")
	extraArgs, _ := asStringSlice(params["extra_args"])
	family := resolveContextSpeedEngineFamily(params)
	if caps, ok := engine.CapabilitiesOf(family); !ok || !caps.SupportsContextSpeed {
		return TrialOutcome{State: "failed", Reason: "context_speed_engine_unsupported"}, nil
	}
	candPath, tempPlan, err := prepareContextSpeedCandidateAndPlan(ctx, opsDir, batchDir, port, *ctxPtr, family, params, extraArgs, e.ContextSpeedCandidateOptionsHook)
	if err != nil {
		return mapJobFailure(ctx, err)
	}
	ep, err := e.Supervisor.StartAndWait(ctx, map[string]any{
		"plan": tempPlan, "port": port, "model_name": asString(params["model_name"]),
		"engine_name": asString(params["engine_name"]), "engine_family": family,
	})
	if err != nil {
		return mapJobFailure(ctx, err)
	}
	defer func() {
		if e.Supervisor.Stop(ep.ServiceID) == nil && retErr == nil && outcome.State == "done" {
			_ = e.Supervisor.RemoveStopped(ep.ServiceID)
		}
	}()
	if ctx != nil && ctx.Err() != nil {
		return TrialOutcome{State: "cancelled"}, context.Canceled
	}
	if !processIdentityMatches(ep.ServerPID, ep.StartTicks) {
		return TrialOutcome{State: "failed", Reason: "service_identity_changed"}, nil
	}
	boundDir, planDir := filepath.Join(opsDir, "bound", "zh-context-speed"), filepath.Join(opsDir, "plans", "zh-context-speed")
	if _, err := preparation.BindService(ctx, preparation.BindServiceOptions{
		CandidatePath: candPath, PID: ep.ServerPID, Endpoint: ep.URL, OutDir: boundDir,
	}); err != nil {
		return mapJobFailure(ctx, err)
	}
	if _, err := config.WriteContextSpeedPlan(config.ContextSpeedPlanOptions{
		ConfigPath: filepath.Join(boundDir, "config.toml"), OutDir: planDir,
	}); err != nil {
		return mapJobFailure(ctx, err)
	}
	recToken, recNote := RecoveryFields(e.HostStatePath, map[string]any{
		"server_pid": ep.ServerPID, "process_start_ticks": ep.StartTicks,
	}, platforms.ProcessStartTicks)
	batchOpts := rt.BatchRunOptions{
		PlanDir: filepath.Join(planDir, "plan.json"), OutputRoot: batchDir, RecoveryToken: recToken,
		RecoveryNote: recNote, LockPath: e.HostLockPath, StatePath: e.HostStatePath, EngineLogPath: ep.LogPath,
	}
	if e.BatchRunOptionsHook != nil {
		e.BatchRunOptionsHook(&batchOpts)
	}
	res := rt.ExecuteBatchRun(ctx, batchOpts)
	if res.ExitCode == ExitInterrupted || (ctx != nil && ctx.Err() != nil) {
		return TrialOutcome{State: "cancelled", RunPath: batchDir}, context.Canceled
	}
	if res.ExitCode != ExitComplete {
		reason := "context_speed_batch_failed"
		if len(res.Limitations) > 0 && res.Limitations[0] != "" {
			reason = res.Limitations[0]
		}
		return TrialOutcome{State: "failed", Reason: reason, RunPath: batchDir, Tuning: collectTrialTuningEvidence(family, extraArgs, batchDir, nil)}, nil
	}
	return finalizeContextSpeedTrial(ctx, family, batchDir, asString(params["context_speed_report_dir"]), filepath.Base(filepath.Dir(jobDir)), extraArgs)
}

func finalizeContextSpeedTrial(ctx context.Context, family, batchDir, reportDir, trialID string, extraArgs []string) (TrialOutcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	fail := func(reason string) (TrialOutcome, error) {
		return TrialOutcome{State: "failed", Reason: reason, RunPath: batchDir, Tuning: collectTrialTuningEvidence(family, extraArgs, batchDir, nil)}, nil
	}
	inputs, err := analysis.ReadContextSpeedInputs(ctx, batchDir)
	if err != nil {
		return fail(err.Error())
	}
	projected, err := analysis.ProjectContextSpeed(ctx, inputs)
	if err != nil {
		return fail(err.Error())
	}
	execRes, err := analysis.ExecuteContextSpeed(ctx, batchDir)
	if err != nil {
		return fail(err.Error())
	}
	metrics, complete, failReason := ExtractContextSpeedMetrics(inputs, projected)
	if reportDir != "" {
		if err := WriteContextSpeedTrialReport(reportDir, trialID, projected, metrics["peak_rss_bytes"]); err != nil {
			return fail(err.Error())
		}
	}
	if !complete || execRes.ExitCode != ExitComplete {
		if failReason == "" {
			failReason = "context_speed_incomplete"
		}
		return fail(failReason)
	}
	return TrialOutcome{State: "done", RunPath: batchDir, Metrics: metrics, Tuning: collectTrialTuningEvidence(family, extraArgs, batchDir, nil)}, nil
}

func resolveContextSpeedEngineFamily(params map[string]any) string {
	if family := resolveEngineFamily(params); family != "" {
		return engine.CanonicalID(family)
	}
	if engPath := strings.TrimSpace(asString(params["engine_path"])); engPath != "" {
		if inferred, ok := engine.InferFamilyFromBinary(engPath); ok {
			return inferred
		}
	}
	if ids := engine.IDsByCapability(func(c engine.Capabilities) bool { return c.SupportsContextSpeed }); len(ids) > 0 {
		return ids[0]
	}
	return ""
}

func prepareContextSpeedCandidateAndPlan(
	ctx context.Context,
	opsDir, batchDir string,
	port, ctxSize int,
	family string,
	params map[string]any,
	extraArgs []string,
	hook func(*preparation.ContextSpeedCandidateOptions),
) (string, map[string]any, error) {
	caps, ok := engine.CapabilitiesOf(family)
	if !ok || !caps.SupportsContextSpeed {
		return "", nil, fmt.Errorf("context_speed_engine_unsupported")
	}
	candOut := filepath.Join(opsDir, "candidates", bundles.ContextSpeedBundleID)
	if !caps.UsesLocalContextSpeed {
		candOpts := preparation.ContextSpeedCandidateOptions{
			EnginePath: asString(params["engine_path"]), RuntimeReceipt: asString(params["runtime_receipt"]),
			ModelPath: asString(params["model_path"]), ContextSize: ctxSize, Port: port,
			OutDir: candOut, ResultsDir: batchDir,
			GPULayers: optionalInt(params["gpu_layers"]), ExtraArgs: extraArgs,
		}
		if hook != nil {
			hook(&candOpts)
		}
		candRes, err := preparation.CreateContextSpeedCandidate(ctx, candOpts)
		if err != nil {
			return "", nil, err
		}
		tempPlan, err := buildTempServicePlan(ctx, candRes.CandidatePath)
		if err != nil {
			return "", nil, err
		}
		tempPlan["family"], tempPlan["adapter"] = family, preparation.PrismLlamaServerAdapter
		return candRes.CandidatePath, tempPlan, nil
	}
	instFile, err := resolveInstallationForCandidate(ctx, params, opsDir)
	if err != nil {
		return "", nil, err
	}
	if _, err := preparation.CreateCandidate(ctx, preparation.CreateCandidateOptions{
		Installation: instFile, Model: asString(params["model_path"]), Bundle: bundles.ContextSpeedBundleID,
		Out: candOut, Results: batchDir, Port: preparation.IntPtr(port), ContextSize: &ctxSize,
		Profile: "context-speed", ReasoningMode: "off", ServedModel: asString(params["model_name"]),
		ExtraArgs: extraArgs,
	}); err != nil {
		return "", nil, err
	}
	candPath := filepath.Join(candOut, "candidate.toml")
	tempPlan, err := buildTempServicePlan(ctx, candPath)
	if err != nil {
		return "", nil, err
	}
	tempPlan["family"], tempPlan["adapter"] = family, preparation.LocalAdapter
	return candPath, tempPlan, nil
}

// ExtractContextSpeedMetrics maps a projected context_speed_result.v1 doc into matrix_summary trial metrics.
func ExtractContextSpeedMetrics(inputs *analysis.ContextSpeedInputs, projected map[string]any) (map[string]any, bool, string) {
	meas := asMap(projected["measurement"])
	if asString(meas["status"]) != "complete" {
		reasons, _ := asStringSlice(meas["reasons"])
		for _, r := range reasons {
			if strings.TrimSpace(r) != "" {
				return nil, false, strings.TrimSpace(r)
			}
		}
		return nil, false, "context_speed_incomplete"
	}
	cols := asMap(asMap(projected["summary"])["columns"])
	var promptTokens, validSamples any
	if n, ok := optionalInt64(asMap(cols["prompt_length"])["value"]); ok && n >= 0 {
		promptTokens = n
	}
	if n, ok := optionalInt64(meas["valid_count"]); ok && n >= 0 {
		validSamples = n
	}
	return map[string]any{
		"passed": nil, "total": nil, "output_tokens_per_second": nil,
		"decode_tokens_per_second":  asMap(cols["decode"])["median"],
		"speed_metric":              "decode_tokens_per_second",
		"prefill_tokens_per_second": asMap(cols["prefill"])["median"],
		"prefill_time_seconds":      asMap(cols["time"])["median"],
		"prompt_tokens":             promptTokens,
		"valid_samples":             validSamples,
		"peak_rss_bytes":            maxContextSpeedPeakRSSBytes(inputs, projected),
	}, true, ""
}

func maxContextSpeedPeakRSSBytes(inputs *analysis.ContextSpeedInputs, projected map[string]any) any {
	if inputs == nil || len(inputs.Runs) == 0 {
		return nil
	}
	validIDs := validContextSpeedTrialIDs(projected)
	var hasPeak bool
	var maxPeak float64
	for _, run := range inputs.Runs {
		if run == nil || run.Trial == nil || (len(validIDs) > 0 && !validIDs[asString(run.Trial.Run["trial_id"])]) {
			continue
		}
		dash := reporting.DashboardView(run.Trial.Summary, run.Trial.Requests, run.Trial.Samples)
		if val, ok := asFloat64(dash["sampled_peak_rss_bytes"]); ok && val >= 0 && (!hasPeak || val > maxPeak) {
			maxPeak, hasPeak = val, true
		}
	}
	if !hasPeak {
		return nil
	}
	return maxPeak
}

func validContextSpeedTrialIDs(projected map[string]any) map[string]bool {
	samples, _ := asSliceOfMaps(projected["samples"])
	if len(samples) == 0 {
		return nil
	}
	out := make(map[string]bool, len(samples))
	for _, s := range samples {
		if asBool(asMap(s["measurement"])["valid"]) {
			if tid := asString(s["trial_id"]); tid != "" {
				out[tid] = true
			}
		}
	}
	return out
}

// WriteContextSpeedTrialReport writes context-speed-result.json and summary.md into reportDir.
func WriteContextSpeedTrialReport(reportDir, trialID string, projected map[string]any, peakRSS any) error {
	if strings.TrimSpace(reportDir) == "" {
		return nil
	}
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		return err
	}
	if err := writePrettyJSON(filepath.Join(reportDir, "context-speed-result.json"), projected); err != nil {
		return err
	}
	meta, meas, cols := asMap(projected["metadata"]), asMap(projected["measurement"]), asMap(asMap(projected["summary"])["columns"])
	dash := func(s string) string {
		if strings.TrimSpace(s) == "" {
			return "—"
		}
		return s
	}
	fmtInt := func(v any) string {
		if n, ok := optionalInt64(v); ok {
			return fmt.Sprintf("%d", n)
		}
		return "—"
	}
	fmtFlt := func(v any) string {
		if f, ok := asFloat64(v); ok {
			return fmt.Sprintf("%.2f", f)
		}
		return "—"
	}
	title := strings.TrimSpace(trialID)
	if title == "" {
		title = "context-speed"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "# 长上下文速度摘要：%s\n\n- 模型：%s\n- 上下文长度：%s\n- 测量状态：%s（有效样本：%s/5）\n",
		title, dash(asString(asMap(meta["model"])["display_name"])), fmtInt(meta["selected_context_tokens"]), dash(asString(meas["status"])), fmtInt(meas["valid_count"]))
	if reasons, ok := asStringSlice(meas["reasons"]); ok && len(reasons) > 0 {
		fmt.Fprintf(&sb, "- 原因：%s\n", strings.Join(reasons, ", "))
	}
	sb.WriteString("\n| 指标 | 中位数 / 实测值 | 最小值 | 最大值 |\n|---|---:|---:|---:|\n")
	if cols != nil {
		fmt.Fprintf(&sb, "| 实际输入 token 数 | %s | — | — |\n", fmtInt(asMap(cols["prompt_length"])["value"]))
		for _, r := range []struct{ label, key string }{{"预填充速度 (tok/s)", "prefill"}, {"解码速度 (tok/s)", "decode"}, {"输入耗时 (s)", "time"}} {
			c := asMap(cols[r.key])
			fmt.Fprintf(&sb, "| %s | %s | %s | %s |\n", r.label, fmtFlt(c["median"]), fmtFlt(c["min"]), fmtFlt(c["max"]))
		}
	}
	if peakVal, ok := asFloat64(peakRSS); ok && peakVal >= 0 {
		fmt.Fprintf(&sb, "| 峰值进程内存 (GiB) | %.2f | — | — |\n", peakVal/float64(GiB))
	} else {
		sb.WriteString("| 峰值进程内存 (GiB) | — | — | — |\n")
	}
	return evidence.AtomicBytes(filepath.Join(reportDir, "summary.md"), []byte(sb.String()))
}

func allDoneRecordsContextSpeed(records []map[string]any) bool {
	hasDone := false
	for _, rec := range records {
		if asString(rec["status"]) == "done" {
			hasDone = true
			if !isContextSpeedSuite(asString(rec["suite"])) {
				return false
			}
		}
	}
	return hasDone
}

func exportContextSpeedTrialReports(ctx context.Context, records []map[string]any, outDir string, stderr io.Writer) {
	if ctx == nil {
		ctx = context.Background()
	}
	for _, rec := range records {
		if asString(rec["status"]) != "done" || !isContextSpeedSuite(asString(rec["suite"])) {
			continue
		}
		runPath, trialID := asString(rec["run_path"]), asString(rec["trial_id"])
		reportDir := filepath.Join(outDir, "report", "context-speed", trialID)
		if runPath == "" || trialID == "" || !isRegularNoSymlinkFile(filepath.Join(runPath, "batch.json")) ||
			(isRegularNoSymlinkFile(filepath.Join(reportDir, "context-speed-result.json")) && isRegularNoSymlinkFile(filepath.Join(reportDir, "summary.md"))) {
			continue
		}
		inputs, err := analysis.ReadContextSpeedInputs(ctx, runPath)
		if err != nil {
			logMatrix(stderr, fmt.Sprintf("context-speed report read skipped (%s): %v", trialID, err))
			continue
		}
		projected, err := analysis.ProjectContextSpeed(ctx, inputs)
		if err != nil {
			logMatrix(stderr, fmt.Sprintf("context-speed report project skipped (%s): %v", trialID, err))
			continue
		}
		if err := WriteContextSpeedTrialReport(reportDir, trialID, projected, maxContextSpeedPeakRSSBytes(inputs, projected)); err != nil {
			logMatrix(stderr, fmt.Sprintf("context-speed report write skipped (%s): %v", trialID, err))
		}
	}
}
