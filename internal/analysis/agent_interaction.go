package analysis

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

func AnalyzeAgentInteractionRun(runDir string) (*agentbench.Result, error) {
	return agentbench.AnalyzeRun(runDir)
}

func BackfillAgentInteractionToStore(ctx context.Context, wdb *store.WorkspaceDB, runDir, batchID string) (store.RunRecord, error) {
	if wdb == nil {
		return store.RunRecord{}, nil
	}
	res, err := agentbench.AnalyzeRun(runDir)
	if err != nil {
		return store.RunRecord{}, err
	}
	if res == nil || res.ReadState != agentbench.ReadStateReadable || !res.Sealed || res.ManifestSHA256 == nil {
		return store.RunRecord{}, fmt.Errorf("agent-interaction run at %q is not readable and sealed", runDir)
	}
	if strings.TrimSpace(res.RunID) == "" {
		return store.RunRecord{}, fmt.Errorf("agent-interaction run at %q has empty run_id", runDir)
	}

	existing, found, err := wdb.GetRun(ctx, res.RunID)
	if err != nil {
		return store.RunRecord{}, err
	}
	if found && existing.Sealed {
		return existing, nil
	}

	rec, sp := buildStoreRecordFromAgentResult(res, canonicalDirPath(runDir), batchID)
	rec.Sealed = false
	if err := wdb.UpsertRun(ctx, rec); err != nil {
		return store.RunRecord{}, err
	}
	digest, err := wdb.SealRun(ctx, sp)
	if err != nil {
		return store.RunRecord{}, err
	}
	rec.RunDigest = digest
	rec.Sealed = true
	return rec, nil
}

func buildStoreRecordFromAgentResult(res *agentbench.Result, canonDir, batchID string) (store.RunRecord, store.RunSealParams) {
	var modelName, servedModel, engineName, agentID string
	var contextTier int64
	if res.Model != nil {
		modelName = strings.TrimSpace(res.Model.DisplayName)
		servedModel = strings.TrimSpace(res.Model.ServedModel)
	}
	if res.Engine != nil {
		engineName = strings.TrimSpace(res.Engine.Adapter)
	}
	if res.Agent != nil {
		agentID = strings.TrimSpace(res.Agent.ID)
	}
	if res.Scenario != nil {
		contextTier = res.Scenario.ContextTier
	}

	var passed, total int64
	var passRate *float64
	if res.Verification != nil {
		passed = int64(res.Verification.PassedCount)
		total = int64(res.Verification.TotalCount)
		if total > 0 {
			rate := math.RoundToEven(float64(passed)/float64(total)*1e6) / 1e6
			passRate = &rate
		}
	}

	var decodeTPS, prefillTPS, latP50, latP95 *float64
	var stopReason string
	var metricsJSON string
	if res.Metrics != nil {
		decodeTPS = res.Metrics.DecodeTPSMedian
		prefillTPS = res.Metrics.ColdPrefillTPS
		latP50 = res.Metrics.WarmTTFTP50MS
		latP95 = res.Metrics.WarmTTFTP95MS
		stopReason = strings.TrimSpace(res.Metrics.CompletionStatus)
		if contextTier == 0 {
			contextTier = res.Metrics.ContextTier
		}
		if cm := res.ToCommunityMetrics(); cm != nil {
			metricsJSON = compactJSONOr(cm, "{}")
		}
	}
	if metricsJSON == "" {
		metricsJSON = "{}"
	}

	var peakRSS, peakVRAM *int64
	if res.Resources != nil {
		peakRSS = res.Resources.PeakRSSBytes
		peakVRAM = res.Resources.PeakVRAMBytes
	}

	status, completeness := agentStatusAndCompleteness(stopReason, res.Execution)
	finishedAt := strings.TrimSpace(res.FinishedAt)
	if finishedAt == "" {
		finishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	manifestSHA := ""
	if res.ManifestSHA256 != nil {
		manifestSHA = strings.TrimSpace(*res.ManifestSHA256)
	}

	summaryJSON := compactJSONOr(res, "{}")
	modelPaths := extractRunDirModelPaths(canonDir)
	modelPath := ""
	if len(modelPaths) > 0 {
		modelPath = modelPaths[0]
	}
	dirSec, dirMem := detectRunDirOverrides(canonDir, modelPaths...)
	secOverride := res.SecurityOverride || dirSec
	memOverride := res.MemoryOverride || dirMem
	configSnapshotJSON := "{}"
	if secOverride || memOverride {
		cfgSnap := map[string]any{}
		if secOverride {
			cfgSnap["security_override"] = true
		}
		if memOverride {
			cfgSnap["memory_override"] = true
		}
		configSnapshotJSON = compactJSONOr(cfgSnap, "{}")
	}
	mtime := RunDirSignatureMTime(canonDir)
	bundleVer := agentbench.BundleVersion
	if res.Scenario != nil && strings.TrimSpace(res.Scenario.Version) != "" {
		bundleVer = strings.TrimSpace(res.Scenario.Version)
	}

	sp := store.RunSealParams{
		RunID:              res.RunID,
		Status:             status,
		Completeness:       completeness,
		StopReason:         stopReason,
		PassedCases:        passed,
		ValidCases:         total,
		TotalCases:         total,
		PassRate:           passRate,
		DecodeTPS:          decodeTPS,
		PrefillTPS:         prefillTPS,
		LatencyP50MS:       latP50,
		LatencyP95MS:       latP95,
		PeakMemoryBytes:    peakRSS,
		PeakGPUMemoryBytes: peakVRAM,
		FinishedAt:         finishedAt,
		ScorerVersion:      scoring.ScorerVersion,
		BundleVersion:      bundleVer,
		TelemetryIndexed:   true,
		MemoryOverride:     memOverride,
		ConfigSnapshotJSON: configSnapshotJSON,
		SummaryJSON:        summaryJSON,
		AgentID:            agentID,
		AgentMetricsJSON:   metricsJSON,
		SourceMTimeNS:      mtime,
		RunDigest:          manifestSHA,
	}

	rec := store.RunRecord{
		RunID:              res.RunID,
		BatchID:            batchID,
		RunPath:            canonDir,
		RunDigest:          manifestSHA,
		BundleID:           agentbench.SuiteID,
		BundleVersion:      bundleVer,
		ModelName:          modelName,
		ModelPath:          modelPath,
		ServedModel:        servedModel,
		EngineName:         engineName,
		ContextSize:        contextTier,
		ReasoningMode:      "off",
		Kind:               "agent_interaction",
		Relation:           "initial",
		ExecutionMode:      "agent",
		MemoryOverride:     memOverride,
		ScorerVersion:      scoring.ScorerVersion,
		Status:             status,
		Completeness:       completeness,
		StopReason:         stopReason,
		Sealed:             res.Sealed,
		TelemetryIndexed:   true,
		IsAgentBench:       true,
		AgentID:            agentID,
		AgentMetricsJSON:   metricsJSON,
		PassedCases:        passed,
		ValidCases:         total,
		TotalCases:         total,
		PassRate:           passRate,
		DecodeTPS:          decodeTPS,
		PrefillTPS:         prefillTPS,
		LatencyP50MS:       latP50,
		LatencyP95MS:       latP95,
		PeakMemoryBytes:    peakRSS,
		PeakGPUMemoryBytes: peakVRAM,
		StartedAt:          strings.TrimSpace(res.StartedAt),
		FinishedAt:         finishedAt,
		ConfigSnapshotJSON: configSnapshotJSON,
		SummaryJSON:        summaryJSON,
		SourceMTimeNS:      mtime,
	}
	return rec, sp
}

func agentStatusAndCompleteness(completionStatus string, exec *agentbench.ExecutionSummary) (string, string) {
	if completionStatus == agentbench.CompletionStatusCancelled || (exec != nil && exec.Cancelled) {
		return "cancelled", "partial"
	}
	if exec != nil && (exec.DriverExitCode != 0 || exec.TimedOut) {
		return "failed", "partial"
	}
	switch completionStatus {
	case agentbench.CompletionStatusCompleted, agentbench.CompletionStatusTaskFailed:
		return "completed", "complete"
	default:
		return "failed", "partial"
	}
}
