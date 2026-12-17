package matrix

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	"inferyard/internal/reporting"
	rt "inferyard/internal/runtime"
)

func (e *NodeTrialExecutor) runContextSpeedTrial(
	ctx context.Context,
	jobDir string,
	params map[string]any,
) (outcome TrialOutcome, retErr error) {
	opsDir := filepath.Join(jobDir, "ops")
	defer func() { _ = removeMatrixDirectChild(jobDir, opsDir) }()
	resultsRoot := filepath.Join(jobDir, "results")
	for _, dir := range []string{
		filepath.Join(opsDir, "candidates"),
		filepath.Join(opsDir, "bound"),
		filepath.Join(opsDir, "plans"),
		resultsRoot,
	} {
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
	candOpts := preparation.ContextSpeedCandidateOptions{
		EnginePath:     asString(params["engine_path"]),
		RuntimeReceipt: asString(params["runtime_receipt"]),
		ModelPath:      asString(params["model_path"]),
		ContextSize:    *ctxPtr,
		Port:           port,
		OutDir:         filepath.Join(opsDir, "candidates", "zh-context-speed"),
		ResultsDir:     batchDir,
		GPULayers:      optionalInt(params["gpu_layers"]),
		ExtraArgs:      extraArgs,
	}
	if e.ContextSpeedCandidateOptionsHook != nil {
		e.ContextSpeedCandidateOptionsHook(&candOpts)
	}
	candRes, err := preparation.CreateContextSpeedCandidate(ctx, candOpts)
	if err != nil {
		return mapJobFailure(ctx, err)
	}

	tempPlan, err := buildTempServicePlan(ctx, candRes.CandidatePath)
	if err != nil {
		return mapJobFailure(ctx, err)
	}
	tempPlan["family"] = "llama-cpp"
	tempPlan["adapter"] = preparation.PrismLlamaServerAdapter

	ep, err := e.Supervisor.StartAndWait(ctx, map[string]any{
		"plan":          tempPlan,
		"port":          port,
		"model_name":    asString(params["model_name"]),
		"engine_name":   asString(params["engine_name"]),
		"engine_family": "llama-cpp",
	})
	if err != nil {
		return mapJobFailure(ctx, err)
	}
	tempSvcID := ep.ServiceID
	defer func() {
		if stopErr := e.Supervisor.Stop(tempSvcID); stopErr == nil && retErr == nil && outcome.State == "done" {
			_ = e.Supervisor.RemoveStopped(tempSvcID)
		}
	}()

	if ctx != nil && ctx.Err() != nil {
		return TrialOutcome{State: "cancelled"}, context.Canceled
	}
	if !processIdentityMatches(ep.ServerPID, ep.StartTicks) {
		return TrialOutcome{State: "failed", Reason: "service_identity_changed"}, nil
	}

	boundDir := filepath.Join(opsDir, "bound", "zh-context-speed")
	if _, err := preparation.BindService(ctx, preparation.BindServiceOptions{
		CandidatePath: candRes.CandidatePath,
		PID:           ep.ServerPID,
		Endpoint:      ep.URL,
		OutDir:        boundDir,
	}); err != nil {
		return mapJobFailure(ctx, err)
	}

	planDir := filepath.Join(opsDir, "plans", "zh-context-speed")
	if _, err := config.WriteContextSpeedPlan(config.ContextSpeedPlanOptions{
		ConfigPath: filepath.Join(boundDir, "config.toml"),
		OutDir:     planDir,
	}); err != nil {
		return mapJobFailure(ctx, err)
	}

	recToken, recNote := RecoveryFields(e.HostStatePath, map[string]any{
		"server_pid":          ep.ServerPID,
		"process_start_ticks": ep.StartTicks,
	}, platforms.ProcessStartTicks)

	batchOpts := rt.BatchRunOptions{
		PlanDir:       filepath.Join(planDir, "plan.json"),
		OutputRoot:    batchDir,
		RecoveryToken: recToken,
		RecoveryNote:  recNote,
		LockPath:      e.HostLockPath,
		StatePath:     e.HostStatePath,
		EngineLogPath: ep.LogPath,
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
		tuningEv := collectTrialTuningEvidence("llama-cpp", extraArgs, batchDir, nil)
		return TrialOutcome{State: "failed", Reason: reason, RunPath: batchDir, Tuning: tuningEv}, nil
	}

	trialID := filepath.Base(filepath.Dir(jobDir))
	reportDir := asString(params["context_speed_report_dir"])
	return finalizeContextSpeedTrial(ctx, batchDir, reportDir, trialID, extraArgs, jobDir)
}

func finalizeContextSpeedTrial(
	ctx context.Context, batchDir, reportDir, trialID string, extraArgs []string, jobDir string,
) (TrialOutcome, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	inputs, err := analysis.ReadContextSpeedInputs(ctx, batchDir)
	if err != nil {
		tuningEv := collectTrialTuningEvidence("llama-cpp", extraArgs, batchDir, nil)
		return TrialOutcome{State: "failed", Reason: err.Error(), RunPath: batchDir, Tuning: tuningEv}, nil
	}
	projected, err := analysis.ProjectContextSpeed(ctx, inputs)
	if err != nil {
		tuningEv := collectTrialTuningEvidence("llama-cpp", extraArgs, batchDir, nil)
		return TrialOutcome{State: "failed", Reason: err.Error(), RunPath: batchDir, Tuning: tuningEv}, nil
	}
	execRes, execErr := analysis.ExecuteContextSpeed(ctx, batchDir)
	if execErr != nil {
		tuningEv := collectTrialTuningEvidence("llama-cpp", extraArgs, batchDir, nil)
		return TrialOutcome{State: "failed", Reason: execErr.Error(), RunPath: batchDir, Tuning: tuningEv}, nil
	}

	metrics, complete, failReason := ExtractContextSpeedMetrics(inputs, projected)
	if reportDir != "" {
		var peakRSS any
		if metrics != nil {
			peakRSS = metrics["peak_rss_bytes"]
		}
		if wErr := WriteContextSpeedTrialReport(reportDir, trialID, projected, peakRSS); wErr != nil {
			tuningEv := collectTrialTuningEvidence("llama-cpp", extraArgs, batchDir, nil)
			return TrialOutcome{State: "failed", Reason: wErr.Error(), RunPath: batchDir, Tuning: tuningEv}, nil
		}
	}

	tuningEv := collectTrialTuningEvidence("llama-cpp", extraArgs, batchDir, nil)
	if !complete || execRes.ExitCode != ExitComplete {
		reason := failReason
		if reason == "" {
			reason = "context_speed_incomplete"
		}
		return TrialOutcome{State: "failed", Reason: reason, RunPath: batchDir, Tuning: tuningEv}, nil
	}
	if jobDir != "" {
		jobID := fmt.Sprintf("%s-%s", trialID, randomHex16()[:8])
		saveJobReceipt(jobDir, jobID, batchDir, "done")
	}
	return TrialOutcome{
		State:   "done",
		RunPath: batchDir,
		Metrics: metrics,
		Tuning:  tuningEv,
	}, nil
}

// ExtractContextSpeedMetrics maps a projected context_speed_result.v1 document
// and its verified batch inputs into matrix_summary trial metrics.
func ExtractContextSpeedMetrics(
	inputs *analysis.ContextSpeedInputs,
	projected map[string]any,
) (map[string]any, bool, string) {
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
	summary := asMap(projected["summary"])
	cols := asMap(summary["columns"])
	decodeMedian := asMap(cols["decode"])["median"]
	prefillMedian := asMap(cols["prefill"])["median"]
	timeMedian := asMap(cols["time"])["median"]

	var promptTokens any
	if n, ok := optionalInt64(asMap(cols["prompt_length"])["value"]); ok && n >= 0 {
		promptTokens = n
	}
	var validSamples any
	if n, ok := optionalInt64(meas["valid_count"]); ok && n >= 0 {
		validSamples = n
	}
	peakRSS := maxContextSpeedPeakRSSBytes(inputs, projected)

	return map[string]any{
		"passed":                    nil,
		"total":                     nil,
		"decode_tokens_per_second":  decodeMedian,
		"output_tokens_per_second":  nil,
		"speed_metric":              "decode_tokens_per_second",
		"prefill_tokens_per_second": prefillMedian,
		"prefill_time_seconds":      timeMedian,
		"prompt_tokens":             promptTokens,
		"valid_samples":             validSamples,
		"peak_rss_bytes":            peakRSS,
	}, true, ""
}

func maxContextSpeedPeakRSSBytes(inputs *analysis.ContextSpeedInputs, projected map[string]any) any {
	if inputs == nil || len(inputs.Runs) == 0 {
		return nil
	}
	validIDs := validContextSpeedTrialIDs(projected)
	var (
		hasPeak bool
		maxPeak float64
	)
	for _, run := range inputs.Runs {
		if run == nil || run.Trial == nil {
			continue
		}
		if len(validIDs) > 0 && !validIDs[asString(run.Trial.Run["trial_id"])] {
			continue
		}
		dash := reporting.DashboardView(run.Trial.Summary, run.Trial.Requests, run.Trial.Samples)
		rawPeak := dash["sampled_peak_rss_bytes"]
		if rawPeak == nil {
			continue
		}
		if val, ok := asFloat64(rawPeak); ok && val >= 0 {
			if !hasPeak || val > maxPeak {
				maxPeak = val
				hasPeak = true
			}
		}
	}
	if !hasPeak {
		return nil
	}
	return maxPeak
}

func validContextSpeedTrialIDs(projected map[string]any) map[string]bool {
	samples, ok := asSliceOfMaps(projected["samples"])
	if !ok || len(samples) == 0 {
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

// WriteContextSpeedTrialReport writes context-speed-result.json and summary.md
// into reportDir (typically <out>/report/context-speed/<trial_id>/).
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
	md := renderContextSpeedSummaryMarkdown(trialID, projected, peakRSS)
	return evidence.AtomicBytes(filepath.Join(reportDir, "summary.md"), []byte(md))
}

func renderContextSpeedSummaryMarkdown(trialID string, projected map[string]any, peakRSS any) string {
	meta := asMap(projected["metadata"])
	meas := asMap(projected["measurement"])
	model := asMap(meta["model"])
	summary := asMap(projected["summary"])
	cols := asMap(summary["columns"])

	title := strings.TrimSpace(trialID)
	if title == "" {
		title = "context-speed"
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "# 长上下文速度摘要：%s\n\n", title)
	fmt.Fprintf(&sb, "- 模型：%s\n", nonEmptyOrDash(asString(model["display_name"])))
	fmt.Fprintf(&sb, "- 上下文长度：%s\n", formatIntAny(meta["selected_context_tokens"]))
	fmt.Fprintf(&sb, "- 测量状态：%s（有效样本：%s/5）\n", nonEmptyOrDash(asString(meas["status"])), formatIntAny(meas["valid_count"]))
	if reasons, ok := asStringSlice(meas["reasons"]); ok && len(reasons) > 0 {
		fmt.Fprintf(&sb, "- 原因：%s\n", strings.Join(reasons, ", "))
	}
	sb.WriteString("\n| 指标 | 中位数 / 实测值 | 最小值 | 最大值 |\n|---|---:|---:|---:|\n")
	if cols != nil {
		fmt.Fprintf(&sb, "| 实际输入 token 数 | %s | — | — |\n", formatIntAny(asMap(cols["prompt_length"])["value"]))
		writeMetricRow(&sb, "预填充速度 (tok/s)", asMap(cols["prefill"]))
		writeMetricRow(&sb, "解码速度 (tok/s)", asMap(cols["decode"]))
		writeMetricRow(&sb, "输入耗时 (s)", asMap(cols["time"]))
	}
	if peakVal, ok := asFloat64(peakRSS); ok && peakVal >= 0 {
		fmt.Fprintf(&sb, "| 峰值进程内存 (GiB) | %.2f | — | — |\n", peakVal/float64(GiB))
	} else {
		sb.WriteString("| 峰值进程内存 (GiB) | — | — | — |\n")
	}
	return sb.String()
}

func writeMetricRow(sb *strings.Builder, label string, col map[string]any) {
	fmt.Fprintf(sb, "| %s | %s | %s | %s |\n",
		label, formatFloatAny(col["median"]), formatFloatAny(col["min"]), formatFloatAny(col["max"]),
	)
}

func formatFloatAny(v any) string {
	if f, ok := asFloat64(v); ok {
		return fmt.Sprintf("%.2f", f)
	}
	return "—"
}

func formatIntAny(v any) string {
	if n, ok := optionalInt64(v); ok {
		return fmt.Sprintf("%d", n)
	}
	return "—"
}

func nonEmptyOrDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "—"
	}
	return s
}

func allDoneRecordsContextSpeed(records []map[string]any) bool {
	hasDone := false
	for _, rec := range records {
		if asString(rec["status"]) != "done" {
			continue
		}
		hasDone = true
		if !isContextSpeedSuite(asString(rec["suite"])) {
			return false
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
		runPath := asString(rec["run_path"])
		trialID := asString(rec["trial_id"])
		if runPath == "" || trialID == "" {
			continue
		}
		reportDir := filepath.Join(outDir, "report", "context-speed", trialID)
		if isRegularNoSymlinkFile(filepath.Join(reportDir, "context-speed-result.json")) &&
			isRegularNoSymlinkFile(filepath.Join(reportDir, "summary.md")) {
			continue
		}
		if !isRegularNoSymlinkFile(filepath.Join(runPath, "batch.json")) {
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
		peakRSS := maxContextSpeedPeakRSSBytes(inputs, projected)
		if err := WriteContextSpeedTrialReport(reportDir, trialID, projected, peakRSS); err != nil {
			logMatrix(stderr, fmt.Sprintf("context-speed report write skipped (%s): %v", trialID, err))
		}
	}
}
