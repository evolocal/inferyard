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
type RunSummaryMetrics struct {
	DecodeTPS, OutputTPS, PrefillTPS, LatencyP50MS, LatencyP95MS *float64
	PeakMemoryBytes, PeakGPUMemoryBytes                          *int64
	L05Stats, StartupParams                                      map[string]any
}

func RunDirSignatureMTime(dir string) int64 {
	var maxMT int64
	for _, name := range []string{"inputs.json", "manifest.json", "events.jsonl", "events.jsonl.gz"} {
		if info, err := os.Lstat(filepath.Join(dir, name)); err == nil && info.Mode().IsRegular() {
			maxMT = max(maxMT, info.ModTime().UnixNano())
		}
	}
	return maxMT
}

func MarshalCompactPlanMeta(plan map[string]any) string {
	var meta CompactPlanMeta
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
	for _, w := range asMapSlice(asMap(plan["experiment"])["workloads"]) {
		if asString(asMap(w["protocol"])["kind"]) == "duration" {
			meta.HasDurationWorkload = true
			break
		}
	}
	if raw, err := json.Marshal(meta); err == nil {
		return string(raw)
	}
	return "{}"
}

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

func BuildRunTelemetryRecord(runID string, seq int64, row map[string]any) store.RunTelemetryRecord {
	mn := asString(row["metric_name"])
	rec := store.RunTelemetryRecord{
		RunID: runID, Seq: seq, RecordedAt: asString(row["utc"]), Phase: asString(row["phase"]),
		RequestID: asString(row["request_id"]), MetricName: mn, Source: asString(row["source"]), ClockID: asString(row["clock_id"]),
	}
	if mono, ok := strictInt(row["monotonic_ns"]); ok {
		rec.MonotonicNS = &mono
	}
	if val, ok := strictFiniteFloat(row["value"]); ok {
		n := int64(val)
		switch mn {
		case "service_rss", "system_mem_available":
			rec.RSSBytes = &n
		case "service_gpu_memory":
			rec.VRAMBytes = &n
		case "cpu_pct":
			rec.CPUPct = &val
		case "gpu_util_pct":
			rec.GPUUtilPct = &val
		case "power_watts":
			rec.PowerWatts = &val
		}
	}
	if raw, err := canonicaljson.MarshalCompact(row); err == nil {
		rec.PayloadJSON = string(raw)
	}
	return rec
}

func BuildRunTelemetryRecords(runID string, samples []map[string]any) []store.RunTelemetryRecord {
	if len(samples) == 0 {
		return nil
	}
	out := make([]store.RunTelemetryRecord, 0, len(samples))
	for i, row := range samples {
		if len(row) > 0 {
			out = append(out, BuildRunTelemetryRecord(runID, int64(i), row))
		}
	}
	return out
}

func SingleSourceMemoryPeaks(samples []map[string]any) (*int64, *int64) {
	var rows []map[string]any
	clocks := map[any]bool{}
	for _, s := range samples {
		mn := asString(s["metric_name"])
		if (mn != "service_rss" && mn != "system_mem_available" && mn != "service_gpu_memory") ||
			asString(s["phase"]) == "residual" || strings.HasSuffix(asString(s["source"]), ":cycle_confirmed_idle") {
			continue
		}
		rows, clocks[s["clock_id"]] = append(rows, s), true
	}
	if len(rows) == 0 || len(clocks) != 1 {
		return nil, nil
	}
	peak := func(metric string) *int64 {
		sources, best, has := map[string]bool{}, 0.0, false
		for _, r := range rows {
			if asString(r["metric_name"]) != metric {
				continue
			}
			sources[asString(r["source"])] = true
			if v, ok := strictFiniteFloat(r["value"]); r["value"] != nil && ok && v >= 0 && v < float64(math.MaxInt64) && (!has || v > best) {
				best, has = v, true
			}
		}
		if len(sources) != 1 || !has {
			return nil
		}
		n := int64(best)
		return &n
	}
	return peak("service_rss"), peak("service_gpu_memory")
}

func ExtractRunSummaryMetrics(td *TrialData) RunSummaryMetrics {
	out := RunSummaryMetrics{L05Stats: map[string]any{}}
	if td == nil {
		return out
	}
	var l07, l06, l03 []float64
	for _, req := range td.Requests {
		if asString(req["execution_state"]) != "completed" {
			continue
		}
		tm := RequestTiming(req)
		if v, ok := strictFiniteFloat(asMap(tm["L07"])["value"]); ok && v > 0 {
			l07 = append(l07, v)
		}
		if v, ok := strictFiniteFloat(asMap(tm["L06"])["value"]); ok && v > 0 {
			l06 = append(l06, v)
		}
		if v, ok := strictFiniteFloat(asMap(tm["L03"])["value"]); ok && v >= 0 {
			l03 = append(l03, v)
		}
	}
	distPtr := func(vals []float64, stat string, strictPos bool) *float64 {
		if len(vals) == 0 {
			return nil
		}
		if v, ok := strictFiniteFloat(Distribution(vals)[stat]); ok && ((strictPos && v > 0) || (!strictPos && v >= 0)) {
			return &v
		}
		return nil
	}
	out.DecodeTPS, out.PrefillTPS = distPtr(l07, "p50", true), distPtr(l06, "p50", true)
	out.LatencyP50MS, out.LatencyP95MS = distPtr(l03, "p50", false), distPtr(l03, "p95", false)
	for _, obs := range asMapSlice(td.Summary["metric_observations"]) {
		mid, stat := asString(obs["metric_id"]), asString(obs["statistic"])
		val, ok := strictFiniteFloat(obs["value"])
		switch {
		case mid == "N04" && stat == "output_tokens_per_second" && ok && val > 0:
			v := val
			out.OutputTPS = &v
		case mid == "L05" && stat != "":
			out.L05Stats[stat] = obs["value"]
		case len(td.Requests) == 0 && ok:
			v := val
			switch mid + ":" + stat {
			case "L07:p50":
				if val > 0 {
					out.DecodeTPS = &v
				}
			case "L06:p50":
				if val > 0 {
					out.PrefillTPS = &v
				}
			case "L03:p50":
				if val >= 0 {
					out.LatencyP50MS = &v
				}
			case "L03:p95":
				if val >= 0 {
					out.LatencyP95MS = &v
				}
			}
		}
	}
	if td.Evidence != nil {
		if bi, err := td.Evidence.Observation("block_intervals_summary", "finalizing", ""); err == nil && len(bi) > 0 {
			out.L05Stats["block_intervals_summary"] = bi
		}
		if sp, err := td.Evidence.Observation("startup_parameters", "pre_idle", ""); err == nil && len(sp) > 0 {
			out.StartupParams = sp
		}
	}
	out.PeakMemoryBytes, out.PeakGPUMemoryBytes = SingleSourceMemoryPeaks(td.Samples)
	return out
}

func BackfillTrialToStore(ctx context.Context, wdb *store.WorkspaceDB, td *TrialData, runDir, batchID string) (store.RunRecord, error) {
	if wdb == nil || td == nil || asString(td.Run["run_id"]) == "" {
		return store.RunRecord{}, nil
	}
	canonDir := canonicalDirPath(runDir)
	if canonDir == "" {
		canonDir = canonicalDirPath(td.Root)
	}
	bundleSHA := ""
	if len(td.Bundle) > 0 {
		if raw, err := canonicaljson.MarshalCompact(td.Bundle); err == nil && len(raw) > 0 {
			if sha, bErr := wdb.UpsertBundle(ctx, store.BundleRecord{
				BundleID: asString(td.Bundle["bundle_id"]), Version: asString(td.Bundle["version"]),
				CaseCount: len(asMapSlice(td.Bundle["cases"])), PayloadJSON: raw,
			}); bErr == nil {
				bundleSHA = sha
			}
		}
	}
	rec, sealParams, cases, telemetry := buildStoreRecordsFromTrial(td, canonDir, batchID, bundleSHA)
	existing, found, err := wdb.GetRun(ctx, rec.RunID)
	if err != nil {
		return store.RunRecord{}, err
	}
	if found && existing.Sealed {
		if existing.TelemetryIndexed {
			return existing, nil
		}
		if err := wdb.ReplaceRunTelemetry(ctx, existing.RunID, telemetry); err != nil {
			return store.RunRecord{}, err
		}
		sealParams.FinishedAt, sealParams.TelemetryIndexed = existing.FinishedAt, true
		digest, err := wdb.SealRun(ctx, sealParams)
		if err != nil {
			return store.RunRecord{}, err
		}
		existing.TelemetryIndexed, existing.RunDigest = true, digest
		return existing, nil
	}
	rec.Sealed, rec.TelemetryIndexed = false, false
	if err := wdb.UpsertRun(ctx, rec); err != nil {
		return store.RunRecord{}, err
	}
	if len(cases) > 0 {
		if err := wdb.UpsertRunCases(ctx, cases); err != nil {
			return store.RunRecord{}, err
		}
	}
	if err := wdb.ReplaceRunTelemetry(ctx, rec.RunID, telemetry); err != nil {
		return store.RunRecord{}, err
	}
	rec.TelemetryIndexed, sealParams.TelemetryIndexed = true, true
	if td.ManifestSealed {
		digest, err := wdb.SealRun(ctx, sealParams)
		if err != nil {
			return store.RunRecord{}, err
		}
		rec.Sealed, rec.RunDigest = true, digest
	} else if err := wdb.UpsertRun(ctx, rec); err != nil {
		return store.RunRecord{}, err
	}
	return rec, nil
}

func canonicalDirPath(p string) string {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return ""
	}
	if resolved, err := evidence.ResolvePath(trimmed); err == nil {
		return resolved
	}
	return filepath.Clean(trimmed)
}

func compactJSONOr(v any, fallback string) string {
	if v != nil {
		if raw, err := canonicaljson.MarshalCompact(v); err == nil {
			return string(raw)
		}
	}
	return fallback
}

func buildStoreRecordsFromTrial(td *TrialData, canonDir, batchID, bundleSHA string) (store.RunRecord, store.RunSealParams, []store.RunCaseRecord, []store.RunTelemetryRecord) {
	runID := asString(td.Run["run_id"])
	eng, model, gen := asMap(td.Config["engine"]), asMap(td.Config["model"]), asMap(td.Config["generation"])
	ctxSize, _ := strictInt(asMap(td.Config["conditions"])["context_size"])
	strDef := func(v, def string) string {
		if v == "" {
			return def
		}
		return v
	}
	planSHA := strDef(asString(td.Run["plan_sha256"]), asString(td.Plan["plan_sha256"]))
	if planSHA == "" && len(td.Plan) > 0 {
		if raw, err := canonicaljson.MarshalCompact(td.Plan); err == nil {
			planSHA = evidence.SHA256Bytes(raw)
		}
	}
	scorerVer := scoring.ScorerVersion
	if defs := asMap(td.Run["definition_versions"]); defs != nil {
		scorerVer = strDef(strDef(asString(defs["scoring"]), asString(defs["scorer"])), scorerVer)
	}
	finishedAt := asString(asMap(td.Manifest)["created_at"])
	if finishedAt == "" && td.ManifestSealed {
		finishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	comp, stopReason := asString(td.Summary["completeness"]), asString(td.Summary["stop_reason"])
	var passedSum, validSum int64
	catScores := map[string]map[string]any{}
	for cat, rawG := range asMap(asMap(td.Summary["quality"])["Q01"]) {
		g := asMap(rawG)
		p, _ := strictInt(g["passed"])
		v, _ := strictInt(g["valid"])
		passedSum, validSum = passedSum+p, validSum+v
		if v > 0 {
			catScores[cat] = map[string]any{"passed": int(p), "total": int(v), "pass_rate": math.Round(float64(p)/float64(v)*10000) / 10000}
		}
	}
	totalCases := int64(len(td.Requests))
	if totalCases == 0 {
		totalCases = int64(len(stringSlice(td.Selection["case_ids"])))
	}
	var passRate *float64
	if validSum > 0 && comp == "complete" {
		r := math.RoundToEven(float64(passedSum)/float64(validSum)*1e6) / 1e6
		passRate = &r
	}
	m, resumable := ExtractRunSummaryMetrics(td), false
	for _, req := range td.Requests {
		if asString(req["execution_state"]) == "not_executed" {
			resumable = true
			break
		}
	}
	if dur := asMap(td.Summary["duration"]); !resumable && len(dur) > 0 && !asBool(dur["window_completed"]) {
		resumable = true
	}
	sp := store.RunSealParams{
		RunID: runID, Status: evidence.RunStatus(td.ManifestSealed, comp, stopReason, false), Completeness: comp, StopReason: stopReason,
		FinishedAt: finishedAt, ScorerVersion: scorerVer, BundleVersion: asString(td.Bundle["version"]),
		PassedCases: passedSum, ValidCases: validSum, TotalCases: totalCases, PassRate: passRate,
		DecodeTPS: m.DecodeTPS, OutputTPS: m.OutputTPS, PrefillTPS: m.PrefillTPS,
		LatencyP50MS: m.LatencyP50MS, LatencyP95MS: m.LatencyP95MS, PeakMemoryBytes: m.PeakMemoryBytes, PeakGPUMemoryBytes: m.PeakGPUMemoryBytes,
		ResumableByEvents: resumable, L05StatsJSON: compactJSONOr(m.L05Stats, "{}"), StartupParamsJSON: compactJSONOr(m.StartupParams, "{}"),
		EnvSnapshotJSON: compactJSONOr(td.EnvironmentStart, "{}"), ConfigSnapshotJSON: compactJSONOr(td.Config, "{}"),
		LimitationsJSON: compactJSONOr(stringSlice(td.Summary["limitations"]), "[]"), CategoryScoresJSON: compactJSONOr(catScores, "{}"),
		SummaryJSON: compactJSONOr(td.Summary, "{}"), SourceMTimeNS: RunDirSignatureMTime(canonDir),
	}
	rec := store.RunRecord{
		RunID: runID, BatchID: batchID, RunPath: canonDir, BundleID: asString(td.Bundle["bundle_id"]), BundleVersion: sp.BundleVersion, BundleSHA256: bundleSHA,
		ModelName: asString(model["display_name"]), ModelPath: asString(model["local_path"]), ServedModel: asString(eng["served_model"]),
		EngineName: asString(eng["adapter"]), EngineFamily: asString(eng["family"]), Backend: asString(eng["backend"]), ContextSize: ctxSize,
		ReasoningMode: strings.TrimSpace(asString(gen["reasoning_mode"])), Kind: strDef(asString(td.Run["kind"]), "run"),
		Relation: strDef(asString(td.Run["relation"]), "initial"), ParentRunID: asString(td.Run["parent_run_id"]), TrialID: asString(td.Run["trial_id"]),
		PlanSHA256: planSHA, ExecutionMode: strDef(asString(td.Run["execution_mode"]), "single"), Diagnostic: asBool(td.Run["diagnostic"]),
		ScorerVersion: sp.ScorerVersion, Status: sp.Status, Completeness: sp.Completeness, StopReason: sp.StopReason, Sealed: td.ManifestSealed,
		PassedCases: sp.PassedCases, ValidCases: sp.ValidCases, TotalCases: sp.TotalCases, PassRate: sp.PassRate,
		DecodeTPS: sp.DecodeTPS, OutputTPS: sp.OutputTPS, PrefillTPS: sp.PrefillTPS, LatencyP50MS: sp.LatencyP50MS, LatencyP95MS: sp.LatencyP95MS,
		PeakMemoryBytes: sp.PeakMemoryBytes, PeakGPUMemoryBytes: sp.PeakGPUMemoryBytes, StartedAt: asString(td.FirstEventUTC), FinishedAt: sp.FinishedAt,
		ResumableByEvents: sp.ResumableByEvents, IsContextSpeed: asString(asMap(td.Plan["experiment"])["profile"]) == "context-speed.v1",
		L05StatsJSON: sp.L05StatsJSON, StartupParamsJSON: sp.StartupParamsJSON, EnvSnapshotJSON: sp.EnvSnapshotJSON,
		ConfigSnapshotJSON: sp.ConfigSnapshotJSON, LimitationsJSON: sp.LimitationsJSON, CategoryScoresJSON: sp.CategoryScoresJSON,
		PlanTrialsJSON: MarshalCompactPlanMeta(td.Plan), SummaryJSON: sp.SummaryJSON, SourceMTimeNS: sp.SourceMTimeNS,
	}
	cases := make([]store.RunCaseRecord, len(td.Requests))
	for i, req := range td.Requests {
		cases[i] = trialRequestToStoreCase(runID, i, req)
	}
	return rec, sp, cases, BuildRunTelemetryRecords(runID, td.Samples)
}

func trialRequestToStoreCase(runID string, ord int, req map[string]any) store.RunCaseRecord {
	c := store.RunCaseRecord{
		RunID: runID, Ord: ord, CaseID: asString(req["case_id"]), RequestID: asString(req["request_id"]),
		Category: asString(req["category"]), ExecutionState: asString(req["execution_state"]),
		QualityState: asString(req["quality_state"]), TokenSource: asString(req["token_source"]),
		TokenScope: asString(req["token_scope"]), RawFinishReason: asString(req["raw_finish_reason"]),
		ErrorCategory: asString(req["error_category"]), ResponseText: asString(req["content"]),
		ReasoningText: asString(req["reasoning"]), Redacted: asBool(req["redacted"]),
	}
	if c.QualityState == "pass" || c.QualityState == "fail" {
		b := c.QualityState == "pass"
		c.Passed = &b
	}
	if sc := asMap(req["score"]); len(sc) > 0 {
		c.ScoreDetailJSON = compactJSONOr(sc, "")
	}
	intF := func(k string) *int64 {
		if v, ok := strictInt(req[k]); ok {
			return &v
		}
		return nil
	}
	c.CompletionTokens, c.TSendNS, c.TFirstContentNS, c.TFirstAnswerNS, c.TTerminalNS =
		intF("completion_tokens"), intF("t_send_ns"), intF("t_first_content_ns"), intF("t_first_answer_ns"), intF("t_terminal_ns")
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
		c.TimingsJSON = compactJSONOr(et, "")
		for _, t := range asMapSlice(et) {
			if asBool(t["final"]) {
				if pn, ok := strictInt(t["prompt_n"]); ok {
					c.PromptTokens = &pn
				}
			}
		}
		if v, ok := strictFiniteFloat(asMap(timing.EngineRates(req)["L07"])["value"]); ok && v > 0 {
			c.DecodeTPS = &v
		}
	}
	pm := map[string]any{}
	if ebv, ok := req["engine_build_verified"].(bool); ok {
		pm["engine_build_verified"] = ebv
	}
	if bi := asMap(req["block_intervals"]); len(bi) > 0 {
		pm["block_intervals"] = bi
	}
	if len(pm) > 0 {
		c.PayloadJSON = compactJSONOr(pm, "")
	}
	return c
}
