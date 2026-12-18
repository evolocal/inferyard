package analysis

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

// RunDirSignatureMTime returns the maximum modification time (UnixNano) across
// a run directory's key evidence files (inputs.json, manifest.json, events.jsonl[.gz]).
// It uses os.Lstat only and never reads or decompresses any file.
func RunDirSignatureMTime(dir string) int64 {
	var maxMTime int64
	for _, name := range []string{"inputs.json", "manifest.json", "events.jsonl", "events.jsonl.gz"} {
		if info, err := os.Lstat(filepath.Join(dir, name)); err == nil && info.Mode().IsRegular() {
			if mt := info.ModTime().UnixNano(); mt > maxMTime {
				maxMTime = mt
			}
		}
	}
	return maxMTime
}

// CompactPlanMeta holds the tiny subset of a frozen plan needed by progress & history
// queries so workspace.db never needs to reopen inputs.json or frozen-plan/plan.json.
type CompactPlanMeta struct {
	Trials              []CompactPlanTrial   `json:"trials,omitempty"`
	RuntimeBindings     []CompactPlanBinding `json:"runtime_bindings,omitempty"`
	HasDurationWorkload bool                 `json:"has_duration_workload,omitempty"`
}

type CompactPlanTrial struct {
	TrialID string `json:"trial_id"`
}

type CompactPlanBinding struct {
	SourceDirectory string `json:"source_directory"`
}

// MarshalCompactPlanMeta encodes plan's trials, runtime_bindings, and duration-workload flag.
func MarshalCompactPlanMeta(plan map[string]any) string {
	meta := CompactPlanMeta{}
	for _, item := range asMapSlice(plan["trials"]) {
		if tid := asString(item["trial_id"]); tid != "" {
			meta.Trials = append(meta.Trials, CompactPlanTrial{TrialID: tid})
		}
	}
	for _, item := range asMapSlice(plan["runtime_bindings"]) {
		if sd := asString(item["source_directory"]); sd != "" {
			meta.RuntimeBindings = append(meta.RuntimeBindings, CompactPlanBinding{SourceDirectory: sd})
		}
	}
	if exp := asMap(plan["experiment"]); exp != nil {
		for _, w := range asMapSlice(exp["workloads"]) {
			if asString(asMap(w["protocol"])["kind"]) == "duration" {
				meta.HasDurationWorkload = true
				break
			}
		}
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return "{}"
	}
	return string(raw)
}

// ParseCompactPlanMeta decodes PlanTrialsJSON supporting both the structured CompactPlanMeta
// object and legacy string-array `["trial-1", ...]` format.
func ParseCompactPlanMeta(raw string) CompactPlanMeta {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "{}" {
		return CompactPlanMeta{}
	}
	if strings.HasPrefix(trimmed, "[") {
		var ids []string
		if json.Unmarshal([]byte(trimmed), &ids) == nil {
			out := CompactPlanMeta{Trials: make([]CompactPlanTrial, 0, len(ids))}
			for _, id := range ids {
				if id != "" {
					out.Trials = append(out.Trials, CompactPlanTrial{TrialID: id})
				}
			}
			return out
		}
		return CompactPlanMeta{}
	}
	var out CompactPlanMeta
	_ = json.Unmarshal([]byte(trimmed), &out)
	return out
}

// BackfillTrialToStore lazily indexes an externally written (CLI or legacy) run directory
// into workspace.db (deduplicated bundle, run row, run_cases, and sealed digest if sealed).
func BackfillTrialToStore(ctx context.Context, wdb *store.WorkspaceDB, td *TrialData, runDir, batchID string) (store.RunRecord, error) {
	if wdb == nil || td == nil {
		return store.RunRecord{}, nil
	}
	runID := asString(td.Run["run_id"])
	if runID == "" {
		return store.RunRecord{}, nil
	}
	canonDir := canonicalRunDirPath(runDir)
	if canonDir == "" && td.Root != "" {
		canonDir = canonicalRunDirPath(td.Root)
	}

	bundleSHA := ""
	if len(td.Bundle) > 0 {
		if rawBundle, err := canonicaljson.MarshalCompact(td.Bundle); err == nil && len(rawBundle) > 0 {
			if sha, bErr := wdb.UpsertBundle(ctx, store.BundleRecord{
				BundleID:    asString(td.Bundle["bundle_id"]),
				Version:     asString(td.Bundle["version"]),
				CaseCount:   len(asMapSlice(td.Bundle["cases"])),
				PayloadJSON: rawBundle,
			}); bErr == nil {
				bundleSHA = sha
			}
		}
	}

	rec, sealParams, cases := buildStoreRecordsFromTrial(td, canonDir, batchID, bundleSHA)
	if err := wdb.UpsertRun(ctx, rec); err != nil {
		return store.RunRecord{}, err
	}
	if len(cases) > 0 {
		if err := wdb.UpsertRunCases(ctx, cases); err != nil {
			return store.RunRecord{}, err
		}
	}
	if td.ManifestSealed {
		digest, err := wdb.SealRun(ctx, sealParams)
		if err != nil {
			return store.RunRecord{}, err
		}
		rec.Sealed = true
		rec.RunDigest = digest
	}
	return rec, nil
}

func canonicalRunDirPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return filepath.Clean(trimmed)
	}
	if resolved, rErr := filepath.EvalSymlinks(abs); rErr == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(abs)
}

func buildStoreRecordsFromTrial(
	td *TrialData,
	canonDir, batchID, bundleSHA string,
) (store.RunRecord, store.RunSealParams, []store.RunCaseRecord) {
	runID := asString(td.Run["run_id"])
	eng := asMap(td.Config["engine"])
	model := asMap(td.Config["model"])
	gen := asMap(td.Config["generation"])
	cond := asMap(td.Config["conditions"])
	ctxSize, _ := strictInt(cond["context_size"])

	planSHA := asString(td.Run["plan_sha256"])
	if planSHA == "" {
		planSHA = asString(td.Plan["plan_sha256"])
	}
	if planSHA == "" && len(td.Plan) > 0 {
		if rawPlan, err := canonicaljson.MarshalCompact(td.Plan); err == nil {
			planSHA = evidence.SHA256Bytes(rawPlan)
		}
	}
	execMode := asString(td.Run["execution_mode"])
	if execMode == "" {
		execMode = "single"
	}
	kind := asString(td.Run["kind"])
	if kind == "" {
		kind = "run"
	}
	relation := asString(td.Run["relation"])
	if relation == "" {
		relation = "initial"
	}
	diagnostic, _ := td.Run["diagnostic"].(bool)
	scorerVer := scoring.ScorerVersion
	if defs := asMap(td.Run["definition_versions"]); defs != nil {
		if sv := asString(defs["scorer"]); sv != "" {
			scorerVer = sv
		}
	}
	isCtxSpeed := asString(asMap(td.Plan["experiment"])["profile"]) == "context-speed.v1"

	startedAt := asString(td.FirstEventUTC)
	finishedAt := ""
	if td.Manifest != nil {
		finishedAt = asString(td.Manifest["created_at"])
	}
	if finishedAt == "" && td.ManifestSealed {
		finishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}

	comp := asString(td.Summary["completeness"])
	stopReason := asString(td.Summary["stop_reason"])
	status := evidence.RunStatus(td.ManifestSealed, comp, stopReason, false)

	var passedSum, validSum int64
	catScores := map[string]map[string]any{}
	if q01 := asMap(asMap(td.Summary["quality"])["Q01"]); len(q01) > 0 {
		for cat, rawG := range q01 {
			g := asMap(rawG)
			passed, _ := strictInt(g["passed"])
			valid, _ := strictInt(g["valid"])
			passedSum += passed
			validSum += valid
			if valid > 0 {
				catScores[cat] = map[string]any{
					"passed":    int(passed),
					"total":     int(valid),
					"pass_rate": math.Round(float64(passed)/float64(valid)*10000) / 10000,
				}
			}
		}
	}
	totalCases := int64(len(td.Requests))
	if totalCases == 0 {
		if ids, ok := td.Selection["case_ids"].([]any); ok {
			totalCases = int64(len(ids))
		}
	}
	var passRate *float64
	if validSum > 0 && comp == "complete" {
		rate := math.RoundToEven(float64(passedSum)/float64(validSum)*1e6) / 1e6
		passRate = &rate
	}
	catScoresJSON := "{}"
	if len(catScores) > 0 {
		if raw, err := json.Marshal(catScores); err == nil {
			catScoresJSON = string(raw)
		}
	}

	var decodeTPS, outputTPS, prefillTPS, latP50, latP95 *float64
	l05Map := map[string]any{}
	for _, obs := range asMapSlice(td.Summary["metric_observations"]) {
		mid := asString(obs["metric_id"])
		stat := asString(obs["statistic"])
		val, hasVal := strictFiniteFloat(obs["value"])
		switch {
		case mid == "L07" && stat == "p50" && hasVal && val > 0:
			v := val
			decodeTPS = &v
		case mid == "T01" && stat == "value" && hasVal && val > 0:
			v := val
			outputTPS = &v
		case mid == "L06" && stat == "p50" && hasVal && val > 0:
			v := val
			prefillTPS = &v
		case mid == "L03" && stat == "p50" && hasVal && val >= 0:
			v := val
			latP50 = &v
		case mid == "L03" && stat == "p95" && hasVal && val >= 0:
			v := val
			latP95 = &v
		case mid == "L05" && stat != "":
			l05Map[stat] = obs["value"]
		}
	}
	startupParamsJSON := "{}"
	if td.Evidence != nil {
		if biObs, err := td.Evidence.Observation("block_intervals_summary", "finalizing", ""); err == nil && len(biObs) > 0 {
			l05Map["block_intervals_summary"] = biObs
		}
		if spObs, err := td.Evidence.Observation("startup_parameters", "pre_idle", ""); err == nil && len(spObs) > 0 {
			if raw, mErr := canonicaljson.MarshalCompact(spObs); mErr == nil {
				startupParamsJSON = string(raw)
			}
		}
	}
	l05JSON := "{}"
	if len(l05Map) > 0 {
		if raw, err := canonicaljson.MarshalCompact(l05Map); err == nil {
			l05JSON = string(raw)
		}
	}

	var maxRSS, maxGPU int64
	var hasRSS, hasGPU bool
	for _, s := range td.Samples {
		if asString(s["phase"]) == "residual" || strings.HasSuffix(asString(s["source"]), ":cycle_confirmed_idle") {
			continue
		}
		val, ok := strictFiniteFloat(s["value"])
		if !ok || val < 0 || math.IsNaN(val) || math.IsInf(val, 0) {
			continue
		}
		switch asString(s["metric_name"]) {
		case "service_rss":
			n := int64(val)
			if !hasRSS || n > maxRSS {
				maxRSS, hasRSS = n, true
			}
		case "service_gpu_memory":
			n := int64(val)
			if !hasGPU || n > maxGPU {
				maxGPU, hasGPU = n, true
			}
		}
	}
	var peakMem, peakGPU *int64
	if hasRSS {
		peakMem = &maxRSS
	}
	if hasGPU {
		peakGPU = &maxGPU
	}

	resumable := false
	for _, req := range td.Requests {
		if asString(req["execution_state"]) == "not_executed" {
			resumable = true
			break
		}
	}
	if !resumable {
		if dur := asMap(td.Summary["duration"]); len(dur) > 0 {
			if wc, _ := dur["window_completed"].(bool); !wc {
				resumable = true
			}
		}
	}

	envJSON := "{}"
	if td.EnvironmentStart != nil {
		if raw, err := canonicaljson.MarshalCompact(td.EnvironmentStart); err == nil {
			envJSON = string(raw)
		}
	}
	cfgJSON := "{}"
	if td.Config != nil {
		if raw, err := canonicaljson.MarshalCompact(td.Config); err == nil {
			cfgJSON = string(raw)
		}
	}
	limJSON := "[]"
	if rawLims, ok := td.Summary["limitations"].([]any); ok && len(rawLims) > 0 {
		lims := make([]string, 0, len(rawLims))
		for _, item := range rawLims {
			if s, ok := item.(string); ok {
				lims = append(lims, s)
			}
		}
		if raw, err := json.Marshal(lims); err == nil {
			limJSON = string(raw)
		}
	}
	summaryJSON := "{}"
	if td.Summary != nil {
		if raw, err := canonicaljson.MarshalCompact(td.Summary); err == nil {
			summaryJSON = string(raw)
		}
	}
	planTrialsJSON := MarshalCompactPlanMeta(td.Plan)
	mtimeNS := RunDirSignatureMTime(canonDir)

	rec := store.RunRecord{
		RunID:              runID,
		BatchID:            batchID,
		RunPath:            canonDir,
		BundleID:           asString(td.Bundle["bundle_id"]),
		BundleVersion:      asString(td.Bundle["version"]),
		BundleSHA256:       bundleSHA,
		ModelName:          asString(model["display_name"]),
		ModelPath:          asString(model["local_path"]),
		ServedModel:        asString(eng["served_model"]),
		EngineName:         asString(eng["adapter"]),
		EngineFamily:       asString(eng["family"]),
		Backend:            asString(eng["backend"]),
		ContextSize:        ctxSize,
		ReasoningMode:      strings.TrimSpace(asString(gen["reasoning_mode"])),
		Kind:               kind,
		Relation:           relation,
		ParentRunID:        asString(td.Run["parent_run_id"]),
		TrialID:            asString(td.Run["trial_id"]),
		PlanSHA256:         planSHA,
		ExecutionMode:      execMode,
		Diagnostic:         diagnostic,
		ScorerVersion:      scorerVer,
		Status:             status,
		Completeness:       comp,
		StopReason:         stopReason,
		Sealed:             td.ManifestSealed,
		PassedCases:        passedSum,
		ValidCases:         validSum,
		TotalCases:         totalCases,
		PassRate:           passRate,
		DecodeTPS:          decodeTPS,
		OutputTPS:          outputTPS,
		PrefillTPS:         prefillTPS,
		LatencyP50MS:       latP50,
		LatencyP95MS:       latP95,
		PeakMemoryBytes:    peakMem,
		PeakGPUMemoryBytes: peakGPU,
		StartedAt:          startedAt,
		FinishedAt:         finishedAt,
		ResumableByEvents:  resumable,
		IsContextSpeed:     isCtxSpeed,
		L05StatsJSON:       l05JSON,
		StartupParamsJSON:  startupParamsJSON,
		EnvSnapshotJSON:    envJSON,
		ConfigSnapshotJSON: cfgJSON,
		LimitationsJSON:    limJSON,
		CategoryScoresJSON: catScoresJSON,
		PlanTrialsJSON:     planTrialsJSON,
		SummaryJSON:        summaryJSON,
		SourceMTimeNS:      mtimeNS,
	}

	sealParams := store.RunSealParams{
		RunID:              runID,
		Status:             status,
		Completeness:       comp,
		StopReason:         stopReason,
		FinishedAt:         finishedAt,
		ScorerVersion:      scorerVer,
		BundleVersion:      rec.BundleVersion,
		PassedCases:        passedSum,
		ValidCases:         validSum,
		TotalCases:         totalCases,
		PassRate:           passRate,
		DecodeTPS:          decodeTPS,
		OutputTPS:          outputTPS,
		PrefillTPS:         prefillTPS,
		LatencyP50MS:       latP50,
		LatencyP95MS:       latP95,
		PeakMemoryBytes:    peakMem,
		PeakGPUMemoryBytes: peakGPU,
		ResumableByEvents:  resumable,
		L05StatsJSON:       l05JSON,
		StartupParamsJSON:  startupParamsJSON,
		EnvSnapshotJSON:    envJSON,
		ConfigSnapshotJSON: cfgJSON,
		LimitationsJSON:    limJSON,
		CategoryScoresJSON: catScoresJSON,
		SummaryJSON:        summaryJSON,
		SourceMTimeNS:      mtimeNS,
	}

	cases := make([]store.RunCaseRecord, 0, len(td.Requests))
	for i, req := range td.Requests {
		cases = append(cases, trialRequestToStoreCase(runID, i, req))
	}
	return rec, sealParams, cases
}

func trialRequestToStoreCase(runID string, ord int, req map[string]any) store.RunCaseRecord {
	c := store.RunCaseRecord{
		RunID:           runID,
		Ord:             ord,
		CaseID:          asString(req["case_id"]),
		RequestID:       asString(req["request_id"]),
		Category:        asString(req["category"]),
		ExecutionState:  asString(req["execution_state"]),
		QualityState:    asString(req["quality_state"]),
		TokenSource:     asString(req["token_source"]),
		TokenScope:      asString(req["token_scope"]),
		RawFinishReason: asString(req["raw_finish_reason"]),
		ErrorCategory:   asString(req["error_category"]),
		ResponseText:    asString(req["content"]),
		ReasoningText:   asString(req["reasoning"]),
	}
	if red, ok := req["redacted"].(bool); ok {
		c.Redacted = red
	}
	switch c.QualityState {
	case "pass":
		b := true
		c.Passed = &b
	case "fail":
		b := false
		c.Passed = &b
	}
	if sc := asMap(req["score"]); len(sc) > 0 {
		if raw, err := canonicaljson.MarshalCompact(sc); err == nil {
			c.ScoreDetailJSON = string(raw)
		}
	}
	if v, ok := strictInt(req["completion_tokens"]); ok {
		c.CompletionTokens = &v
	}
	if v, ok := strictInt(req["t_send_ns"]); ok {
		c.TSendNS = &v
	}
	if v, ok := strictInt(req["t_first_content_ns"]); ok {
		c.TFirstContentNS = &v
	}
	if v, ok := strictInt(req["t_first_answer_ns"]); ok {
		c.TFirstAnswerNS = &v
	}
	if v, ok := strictInt(req["t_terminal_ns"]); ok {
		c.TTerminalNS = &v
	}
	if c.TSendNS != nil && c.TTerminalNS != nil && *c.TTerminalNS >= *c.TSendNS {
		dur := float64(*c.TTerminalNS-*c.TSendNS) / 1e6
		c.DurationMS = &dur
		if c.CompletionTokens != nil && *c.CompletionTokens > 0 && dur > 0 {
			tps := float64(*c.CompletionTokens) / (dur / 1000.0)
			c.OutputTPS = &tps
		}
	}
	if c.TSendNS != nil && c.TFirstContentNS != nil && *c.TFirstContentNS >= *c.TSendNS {
		ttft := float64(*c.TFirstContentNS-*c.TSendNS) / 1e6
		c.TTFTMS = &ttft
	}
	if et := req["engine_timings"]; et != nil {
		if raw, err := canonicaljson.MarshalCompact(et); err == nil {
			c.TimingsJSON = string(raw)
		}
		for _, t := range asMapSlice(et) {
			if fin, _ := t["final"].(bool); fin {
				if pn, ok := strictInt(t["prompt_n"]); ok {
					c.PromptTokens = &pn
				}
			}
		}
		rates := timing.EngineRates(req)
		if l07 := asMap(rates["L07"]); l07 != nil {
			if v, ok := strictFiniteFloat(l07["value"]); ok && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
				c.DecodeTPS = &v
			}
		}
	}
	payloadMap := map[string]any{}
	if ebv, ok := req["engine_build_verified"].(bool); ok {
		payloadMap["engine_build_verified"] = ebv
	}
	if bi := asMap(req["block_intervals"]); len(bi) > 0 {
		payloadMap["block_intervals"] = bi
	}
	if len(payloadMap) > 0 {
		if raw, err := canonicaljson.MarshalCompact(payloadMap); err == nil {
			c.PayloadJSON = string(raw)
		}
	}
	return c
}
