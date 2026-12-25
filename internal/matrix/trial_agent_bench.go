package matrix

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/agentbench"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
)

const defaultAgentBenchAgentID = "dima"

func (e *NodeTrialExecutor) runAgentBenchTrial(ctx context.Context, jobDir string, params map[string]any) (outcome TrialOutcome, retErr error) {
	resultsRoot := filepath.Join(jobDir, "results")
	if err := os.MkdirAll(resultsRoot, 0o755); err != nil {
		return TrialOutcome{State: "failed", Reason: err.Error()}, nil
	}

	ctxTier := agentbench.Tier200K
	if ctxPtr := optionalInt(params["context_size"]); ctxPtr != nil {
		ctxTier = int64(*ctxPtr)
	}
	if !agentbench.ValidContextTier(ctxTier) {
		return TrialOutcome{State: "failed", Reason: "context_unsupported"}, nil
	}

	agentID := strings.TrimSpace(asString(params["agent_id"]))
	if agentID == "" {
		agentID = defaultAgentBenchAgentID
	}
	if _, err := agentbench.LookupDriver(agentID); err != nil {
		return TrialOutcome{State: "failed", Reason: "agent_id_unsupported"}, nil
	}

	scenarioID, err := agentbench.ValidateScenarioID(asString(params["scenario_id"]))
	if err != nil {
		return TrialOutcome{State: "failed", Reason: "scenario_id_unsupported"}, nil
	}

	repeats := 1
	if r := optionalInt(params["repeats"]); r != nil && *r > 0 {
		repeats = *r
	}

	family := resolveAgentBenchEngineFamily(params)
	caps, ok := engine.CapabilitiesOf(family)
	if !ok || !caps.SupportsAgentBench {
		return TrialOutcome{State: "failed", Reason: "agent_bench_engine_unsupported"}, nil
	}

	port, err := allocateFreeLoopbackPort()
	if err != nil {
		return TrialOutcome{State: "failed", Reason: err.Error()}, nil
	}
	svcParams := extractServiceParams(params)
	svcParams["port"] = port
	svcParams["context_size"] = int(ctxTier)
	if family != "" {
		svcParams["engine_family"] = family
	}

	ep, err := e.Supervisor.StartAndWait(ctx, svcParams)
	if err != nil {
		return mapStartFailure(ctx, err)
	}
	e.startCount.Add(1)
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

	servedModel := strings.TrimSpace(ep.ServedModel)
	if servedModel == "" {
		servedModel = strings.TrimSpace(asString(params["model_name"]))
	}
	if servedModel == "" {
		servedModel = filepath.Base(asString(params["model_path"]))
	}
	supportsResponses := caps.SupportsNativeResponsesAPI
	runFn := agentbench.Run
	if e.AgentBenchRunHook != nil {
		runFn = e.AgentBenchRunHook
	}

	var (
		selectedRes    *agentbench.Result
		selectedRunDir string
		lastErr        error
	)
	for rep := 1; rep <= repeats; rep++ {
		if ctx != nil && ctx.Err() != nil {
			return TrialOutcome{State: "cancelled", RunPath: selectedRunDir}, context.Canceled
		}
		runDir := filepath.Join(resultsRoot, "agent-run")
		if repeats > 1 {
			runDir = filepath.Join(resultsRoot, fmt.Sprintf("run-%d", rep))
		}
		res, runErr := runFn(ctx, agentbench.RunOptions{
			RunDir:                    runDir,
			UpstreamBaseURL:           ep.URL,
			ServedModel:               servedModel,
			ModelDisplayName:          strings.TrimSpace(asString(params["model_name"])),
			EngineAdapter:             family,
			AgentID:                   agentID,
			ScenarioID:                scenarioID,
			ContextTier:               ctxTier,
			UpstreamSupportsResponses: &supportsResponses,
			ServerPID:                 ep.ServerPID,
		})
		if runErr != nil {
			lastErr = runErr
			if ctx != nil && ctx.Err() != nil {
				return TrialOutcome{State: "cancelled", RunPath: runDir}, context.Canceled
			}
			continue
		}
		selectedRes, selectedRunDir = res, runDir
		if res != nil && res.Metrics != nil && res.Metrics.CompletionStatus == agentbench.CompletionStatusCompleted {
			break
		}
	}

	extraArgs, _ := asStringSlice(params["extra_args"])
	if selectedRes == nil {
		reason := "agent_bench_failed"
		if lastErr != nil && strings.TrimSpace(lastErr.Error()) != "" {
			reason = strings.TrimSpace(lastErr.Error())
		}
		return TrialOutcome{State: "failed", Reason: reason, RunPath: selectedRunDir, Tuning: collectTrialTuningEvidence(family, extraArgs, "", nil)}, nil
	}

	trialID := filepath.Base(filepath.Dir(jobDir))
	return finalizeAgentBenchTrial(family, selectedRunDir, asString(params["agent_bench_report_dir"]), trialID, extraArgs, selectedRes)
}

func finalizeAgentBenchTrial(family, runDir, reportDir, trialID string, extraArgs []string, res *agentbench.Result) (TrialOutcome, error) {
	if reportDir != "" {
		if err := WriteAgentBenchTrialReport(reportDir, trialID, res); err != nil {
			return TrialOutcome{State: "failed", Reason: err.Error(), RunPath: runDir, Tuning: collectTrialTuningEvidence(family, extraArgs, "", nil)}, nil
		}
	}
	metrics, ok, failReason := ExtractAgentBenchMetrics(res)
	if !ok {
		if failReason == "" {
			failReason = "agent_bench_incomplete"
		}
		return TrialOutcome{State: "failed", Reason: failReason, RunPath: runDir, Metrics: metrics, Tuning: collectTrialTuningEvidence(family, extraArgs, "", nil)}, nil
	}
	return TrialOutcome{State: "done", RunPath: runDir, Metrics: metrics, Tuning: collectTrialTuningEvidence(family, extraArgs, "", nil)}, nil
}

func resolveAgentBenchEngineFamily(params map[string]any) string {
	if family := resolveEngineFamily(params); family != "" {
		return engine.CanonicalID(family)
	}
	if engPath := strings.TrimSpace(asString(params["engine_path"])); engPath != "" {
		if inferred, ok := engine.InferFamilyFromBinary(engPath); ok {
			return inferred
		}
	}
	return ""
}

// ExtractAgentBenchMetrics maps a verified agent_interaction_result.v1 into matrix_summary trial metrics.
func ExtractAgentBenchMetrics(res *agentbench.Result) (map[string]any, bool, string) {
	if res == nil || res.ReadState != agentbench.ReadStateReadable || res.Metrics == nil {
		if res != nil && res.Error != nil && strings.TrimSpace(res.Error.Code) != "" {
			return nil, false, strings.TrimSpace(res.Error.Code)
		}
		return nil, false, "agent_bench_unreadable"
	}
	m := res.Metrics

	var passedVal, totalVal any
	if res.Verification != nil && res.Verification.TotalCount > 0 {
		passedVal = int64(res.Verification.PassedCount)
		totalVal = int64(res.Verification.TotalCount)
	}
	var decodeVal, prefillVal, prefillTimeVal any
	if m.DecodeTPSMedian != nil {
		decodeVal = *m.DecodeTPSMedian
	}
	if m.ColdPrefillTPS != nil {
		prefillVal = *m.ColdPrefillTPS
	}
	if m.ColdTTFTS != nil {
		prefillTimeVal = *m.ColdTTFTS
	}
	var promptTokensVal, validSamplesVal any
	if m.ActualContextMaxTokens != nil && *m.ActualContextMaxTokens >= 0 {
		promptTokensVal = *m.ActualContextMaxTokens
	}
	if m.PrimaryTurns > 0 {
		validSamplesVal = int64(m.PrimaryTurns)
	}
	var peakRSSVal any
	if res.Resources != nil && res.Resources.PeakRSSBytes != nil && *res.Resources.PeakRSSBytes >= 0 {
		peakRSSVal = *res.Resources.PeakRSSBytes
	}
	var agentIDVal, scenarioIDVal, contextTierVal any
	if res.Agent != nil && strings.TrimSpace(res.Agent.ID) != "" {
		agentIDVal = strings.TrimSpace(res.Agent.ID)
	} else if strings.TrimSpace(m.AgentID) != "" {
		agentIDVal = strings.TrimSpace(m.AgentID)
	}
	if res.Scenario != nil && strings.TrimSpace(res.Scenario.ID) != "" {
		scenarioIDVal = strings.TrimSpace(res.Scenario.ID)
	} else if strings.TrimSpace(m.ScenarioID) != "" {
		scenarioIDVal = strings.TrimSpace(m.ScenarioID)
	}
	if res.Scenario != nil && res.Scenario.ContextTier > 0 {
		contextTierVal = res.Scenario.ContextTier
	} else if m.ContextTier > 0 {
		contextTierVal = m.ContextTier
	}

	var agentMetricsMap any
	if cm := res.ToCommunityMetrics(); cm != nil {
		if raw, err := json.Marshal(cm); err == nil {
			var decoded map[string]any
			if json.Unmarshal(raw, &decoded) == nil {
				agentMetricsMap = decoded
			}
		}
	}

	metrics := map[string]any{
		"passed":                    passedVal,
		"total":                     totalVal,
		"decode_tokens_per_second":  decodeVal,
		"output_tokens_per_second":  nil,
		"prefill_tokens_per_second": prefillVal,
		"prefill_time_seconds":      prefillTimeVal,
		"prompt_tokens":             promptTokensVal,
		"valid_samples":             validSamplesVal,
		"peak_rss_bytes":            peakRSSVal,
		"agent_id":                  agentIDVal,
		"scenario_id":               scenarioIDVal,
		"context_tier":              contextTierVal,
		"agent_metrics":             agentMetricsMap,
	}

	status := strings.TrimSpace(m.CompletionStatus)
	if status != agentbench.CompletionStatusCompleted {
		if status == "" {
			status = "agent_bench_incomplete"
		}
		return metrics, false, status
	}
	return metrics, true, ""
}

// WriteAgentBenchTrialReport writes agent-interaction-result.json and summary.md into reportDir.
func WriteAgentBenchTrialReport(reportDir, trialID string, res *agentbench.Result) error {
	if strings.TrimSpace(reportDir) == "" || res == nil {
		return nil
	}
	if err := os.MkdirAll(reportDir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(res, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	if err := evidence.AtomicBytes(filepath.Join(reportDir, "agent-interaction-result.json"), raw); err != nil {
		return err
	}

	dash := func(s string) string {
		if strings.TrimSpace(s) == "" {
			return "—"
		}
		return strings.TrimSpace(s)
	}
	fmtIntPtr := func(p *int64) string {
		if p == nil {
			return "—"
		}
		return fmt.Sprintf("%d", *p)
	}
	fmtFltPtr := func(p *float64) string {
		if p == nil {
			return "—"
		}
		return fmt.Sprintf("%.2f", *p)
	}
	fmtPctPtr := func(p *float64) string {
		if p == nil {
			return "—"
		}
		return fmt.Sprintf("%.1f%%", *p*100.0)
	}

	title := strings.TrimSpace(trialID)
	if title == "" {
		title = agentbench.SuiteID
	}
	modelName, agentLabel, scenarioID, completionStatus := "—", "—", "—", "—"
	var tier int64
	if res.Model != nil {
		modelName = dash(res.Model.DisplayName)
	}
	if res.Agent != nil {
		agentLabel = dash(res.Agent.ID)
	}
	if res.Scenario != nil {
		scenarioID = dash(res.Scenario.ID)
		tier = res.Scenario.ContextTier
	}
	if res.Metrics != nil {
		completionStatus = dash(res.Metrics.CompletionStatus)
	}

	var sb strings.Builder
	fmt.Fprintf(&sb, "# Agent 交互摘要：%s\n\n- 模型：%s\n- Agent：%s\n- 场景：%s\n- 上下文档位：%d\n- 完成状态：%s\n",
		title, modelName, agentLabel, scenarioID, tier, completionStatus)
	if res.Verification != nil && res.Verification.TotalCount > 0 {
		fmt.Fprintf(&sb, "- 任务验证：%d/%d\n", res.Verification.PassedCount, res.Verification.TotalCount)
	}
	sb.WriteString("\n| 指标 | 实测值 |\n|---|---:|\n")
	if m := res.Metrics; m != nil {
		fmt.Fprintf(&sb, "| 峰值上下文 (tokens) | %s |\n", fmtIntPtr(m.ActualContextMaxTokens))
		fmt.Fprintf(&sb, "| 冷启动预填充 (tok/s) | %s |\n", fmtFltPtr(m.ColdPrefillTPS))
		fmt.Fprintf(&sb, "| 冷启动 TTFT (s) | %s |\n", fmtFltPtr(m.ColdTTFTS))
		fmt.Fprintf(&sb, "| 热轮次 TTFT P50 (ms) | %s |\n", fmtFltPtr(m.WarmTTFTP50MS))
		fmt.Fprintf(&sb, "| 热轮次 TTFT P95 (ms) | %s |\n", fmtFltPtr(m.WarmTTFTP95MS))
		fmt.Fprintf(&sb, "| KV 缓存命中率 | %s |\n", fmtPctPtr(m.CacheHitRate))
		fmt.Fprintf(&sb, "| 解码速度中位数 (tok/s) | %s |\n", fmtFltPtr(m.DecodeTPSMedian))
		fmt.Fprintf(&sb, "| 主轮次数 / 工具调用数 | %d / %d |\n", m.PrimaryTurns, m.TotalToolCalls)
	}
	if res.Resources != nil && res.Resources.PeakRSSBytes != nil && *res.Resources.PeakRSSBytes >= 0 {
		fmt.Fprintf(&sb, "| 峰值进程内存 (GiB) | %.2f |\n", float64(*res.Resources.PeakRSSBytes)/float64(GiB))
	} else {
		sb.WriteString("| 峰值进程内存 (GiB) | — |\n")
	}
	return evidence.AtomicBytes(filepath.Join(reportDir, "summary.md"), []byte(sb.String()))
}

func allDoneRecordsAgentBench(records []map[string]any) bool {
	hasDone := false
	for _, rec := range records {
		if asString(rec["status"]) == "done" {
			hasDone = true
			if !isAgentBenchSuite(asString(rec["suite"])) {
				return false
			}
		}
	}
	return hasDone
}

func exportAgentBenchTrialReports(_ context.Context, records []map[string]any, outDir string, stderr io.Writer) {
	for _, rec := range records {
		if asString(rec["status"]) != "done" || !isAgentBenchSuite(asString(rec["suite"])) {
			continue
		}
		runPath, trialID := asString(rec["run_path"]), asString(rec["trial_id"])
		reportDir := filepath.Join(outDir, "report", "agent-interaction", trialID)
		if runPath == "" || trialID == "" || !isRegularNoSymlinkFile(filepath.Join(runPath, "manifest.json")) ||
			(isRegularNoSymlinkFile(filepath.Join(reportDir, "agent-interaction-result.json")) && isRegularNoSymlinkFile(filepath.Join(reportDir, "summary.md"))) {
			continue
		}
		res, err := agentbench.AnalyzeRun(runPath)
		if err != nil {
			logMatrix(stderr, fmt.Sprintf("agent-interaction report read skipped (%s): %v", trialID, err))
			continue
		}
		if err := WriteAgentBenchTrialReport(reportDir, trialID, res); err != nil {
			logMatrix(stderr, fmt.Sprintf("agent-interaction report write skipped (%s): %v", trialID, err))
		}
	}
}
