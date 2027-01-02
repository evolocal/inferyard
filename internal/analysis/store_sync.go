package analysis

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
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
	for _, name := range []string{"inputs.json", "manifest.json", "run.json", "events.jsonl", "events.jsonl.gz"} {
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
	meta.HasDurationWorkload = slices.ContainsFunc(asMapSlice(asMap(plan["experiment"])["workloads"]), func(w dict) bool {
		return asString(asMap(w["protocol"])["kind"]) == "duration"
	})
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
	var out CompactPlanMeta
	if strings.HasPrefix(trimmed, "[") {
		var ids []string
		if json.Unmarshal([]byte(trimmed), &ids) == nil {
			out.Trials = mapSlice(filterSlice(ids, func(id string) bool { return id != "" }), func(id string) CompactPlanTrial { return CompactPlanTrial{TrialID: id} })
		}
		return out
	}
	_ = json.Unmarshal([]byte(trimmed), &out)
	return out
}

func validateFiniteValue(v any, field string) error {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return fmt.Errorf("analysis: non-finite float in %s", field)
		}
	case float32:
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return fmt.Errorf("analysis: non-finite float in %s", field)
		}
	case json.Number:
		if f, err := x.Float64(); err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Errorf("analysis: non-finite number in %s", field)
		}
	case map[string]any:
		for _, item := range x {
			if err := validateFiniteValue(item, field); err != nil {
				return err
			}
		}
	case []map[string]any:
		for _, item := range x {
			if err := validateFiniteValue(item, field); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range x {
			if err := validateFiniteValue(item, field); err != nil {
				return err
			}
		}
	}
	return nil
}

func SingleSourceMemoryPeaks(samples []map[string]any) (*int64, *int64) {
	rows := filterSlice(samples, func(s dict) bool {
		return strIn(asString(s["metric_name"]), "service_rss", "system_mem_available", "service_gpu_memory") && isActiveSample(s)
	})
	clocks := map[any]bool{}
	for _, s := range rows {
		clocks[s["clock_id"]] = true
	}
	if len(rows) == 0 || len(clocks) != 1 {
		return nil, nil
	}
	peak := func(metric string) *int64 {
		sources, best, has := map[string]bool{}, 0.0, false
		for _, r := range rows {
			if asString(r["metric_name"]) == metric {
				sources[asString(r["source"])] = true
				if v, ok := strictFiniteFloat(r["value"]); r["value"] != nil && ok && v >= 0 && v < float64(math.MaxInt64) && (!has || v > best) {
					best, has = v, true
				}
			}
		}
		return valPtr(int64(best), len(sources) == 1 && has)
	}
	return peak("service_rss"), peak("service_gpu_memory")
}

func ExtractRunSummaryMetrics(td *TrialData) RunSummaryMetrics {
	out := RunSummaryMetrics{L05Stats: dict{}}
	if td == nil {
		return out
	}
	var l07, l06, l03 []float64
	push := func(dst *[]float64, v *float64) {
		if v != nil {
			*dst = append(*dst, *v)
		}
	}
	for _, req := range td.Requests {
		if asString(req["execution_state"]) == "completed" {
			tm := RequestTiming(req)
			push(&l07, posFloatPtr(asMap(tm["L07"])["value"]))
			push(&l06, posFloatPtr(asMap(tm["L06"])["value"]))
			push(&l03, nonNegFloatPtr(asMap(tm["L03"])["value"]))
		}
	}
	distPtr := func(vals []float64, stat string, strictPos bool) *float64 {
		if len(vals) == 0 {
			return nil
		}
		v := Distribution(vals)[stat]
		return pick(strictPos, posFloatPtr(v), nonNegFloatPtr(v))
	}
	out.DecodeTPS, out.PrefillTPS = distPtr(l07, "p50", true), distPtr(l06, "p50", true)
	out.LatencyP50MS, out.LatencyP95MS = distPtr(l03, "p50", false), distPtr(l03, "p95", false)
	fallbacks := map[string]struct {
		dst       **float64
		strictPos bool
	}{"L07:p50": {&out.DecodeTPS, true}, "L06:p50": {&out.PrefillTPS, true}, "L03:p50": {&out.LatencyP50MS, false}, "L03:p95": {&out.LatencyP95MS, false}}
	for _, obs := range asMapSlice(td.Summary["metric_observations"]) {
		mid, stat := asString(obs["metric_id"]), asString(obs["statistic"])
		if mid == "N04" && stat == "output_tokens_per_second" {
			if v := posFloatPtr(obs["value"]); v != nil {
				out.OutputTPS = v
			}
		} else if mid == "L05" && stat != "" {
			out.L05Stats[stat] = obs["value"]
		} else if fb, ok := fallbacks[mid+":"+stat]; len(td.Requests) == 0 && ok {
			if v := pick(fb.strictPos, posFloatPtr(obs["value"]), nonNegFloatPtr(obs["value"])); v != nil {
				*fb.dst = v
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
	runID := asString(td.Run["run_id"])
	existing, found, err := wdb.GetRun(ctx, runID)
	if err != nil {
		return store.RunRecord{}, err
	}
	if found && existing.Sealed && existing.TelemetryIndexed {
		return existing, nil
	}
	var bundleSHA string
	if len(td.Bundle) > 0 {
		rawBundle, err := canonicaljson.MarshalCompact(td.Bundle)
		if err != nil {
			return store.RunRecord{}, fmt.Errorf("analysis: marshal bundle: %w", err)
		}
		bundleSHA = evidence.SHA256Bytes(rawBundle)
	}
	canonDir := firstStr(canonicalDirPath(runDir), canonicalDirPath(td.Root))
	rec, sealParams, extras, cases, err := buildStoreRecordsFromTrial(td, canonDir, batchID, bundleSHA)
	if err != nil {
		return store.RunRecord{}, err
	}
	var g errGuard
	if found && existing.Sealed {
		sealParams.FinishedAt, sealParams.TelemetryIndexed, sealParams.RunDigest = existing.FinishedAt, true, existing.RunDigest
		existing.RunDigest = guard(&g, func() (string, error) { return wdb.SealRun(ctx, sealParams) })
		if g.err == nil {
			if refreshed, ok, err := wdb.GetRun(ctx, runID); err == nil && ok {
				return refreshed, nil
			}
			existing.TelemetryIndexed = true
			existing.MemoryOverride = existing.MemoryOverride || sealParams.MemoryOverride
			if sealParams.SVGOutputsJSON != "" {
				existing.SVGOutputsJSON = sealParams.SVGOutputsJSON
			}
		}
		return existing, g.err
	}
	rec.Sealed, rec.TelemetryIndexed = false, false
	g.do(func() error { return wdb.UpsertRun(ctx, rec) })
	rec.TelemetryIndexed, sealParams.TelemetryIndexed = true, true
	if td.ManifestSealed {
		digest := guard(&g, func() (string, error) { return store.ComputeRunDigest(rec, extras, cases) })
		sealParams.RunDigest = digest
		rec.RunDigest = guard(&g, func() (string, error) { return wdb.SealRun(ctx, sealParams) })
		rec.Sealed = g.err == nil
	} else {
		g.do(func() error { return wdb.UpsertRun(ctx, rec) })
	}
	return rec, g.err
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
func marshalCompactStrict(v any, fallback, field string) (string, error) {
	if v == nil {
		return fallback, nil
	}
	raw, err := canonicaljson.MarshalCompact(v)
	if err != nil {
		return "", fmt.Errorf("analysis: marshal %s: %w", field, err)
	}
	return string(raw), nil
}
func buildStoreRecordsFromTrial(td *TrialData, canonDir, batchID, bundleSHA string) (store.RunRecord, store.RunSealParams, store.RunDigestExtras, []store.RunCaseRecord, error) {
	runID := asString(td.Run["run_id"])
	eng, model, gen := asMap(td.Config["engine"]), asMap(td.Config["model"]), asMap(td.Config["generation"])
	planSHA := firstStr(asString(td.Run["plan_sha256"]), asString(td.Plan["plan_sha256"]))
	if planSHA == "" && len(td.Plan) > 0 {
		raw, err := canonicaljson.MarshalCompact(td.Plan)
		if err != nil {
			return store.RunRecord{}, store.RunSealParams{}, store.RunDigestExtras{}, nil, fmt.Errorf("analysis: marshal plan: %w", err)
		}
		planSHA = evidence.SHA256Bytes(raw)
	}
	defs := asMap(td.Run["definition_versions"])
	scorerVer := firstStr(asString(defs["scoring"]), asString(defs["scorer"]), scoring.ScorerVersion)
	finishedAt := asString(asMap(td.Manifest)["created_at"])
	if finishedAt == "" && td.ManifestSealed {
		finishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	}
	comp, stopReason := asString(td.Summary["completeness"]), asString(td.Summary["stop_reason"])
	var passedSum, validSum int64
	catScores := map[string]dict{}
	for cat, rawG := range asMap(asMap(td.Summary["quality"])["Q01"]) {
		g := asMap(rawG)
		p, v := intOf(g["passed"]), intOf(g["valid"])
		passedSum, validSum = passedSum+p, validSum+v
		if v > 0 {
			catScores[cat] = dict{"passed": int(p), "total": int(v), "pass_rate": math.Round(float64(p)/float64(v)*10000) / 10000}
		}
	}
	totalCases := int64(pick(len(td.Requests) > 0, len(td.Requests), len(stringSlice(td.Selection["case_ids"]))))
	passRate := valPtr(math.RoundToEven(float64(passedSum)/float64(max(int64(1), validSum))*1e6)/1e6, validSum > 0 && comp == "complete")
	m, dur := ExtractRunSummaryMetrics(td), asMap(td.Summary["duration"])
	resumable := slices.ContainsFunc(td.Requests, func(r dict) bool { return asString(r["execution_state"]) == "not_executed" }) ||
		(len(dur) > 0 && !asBool(dur["window_completed"]))
	var g errGuard
	g.do(func() error { return validateFiniteValue(td.Summary, "summary") })
	g.do(func() error { return validateFiniteValue(td.Samples, "telemetry") })
	l05StatsJSON := guard(&g, func() (string, error) { return marshalCompactStrict(m.L05Stats, "{}", "l05_stats") })
	startupParamsJSON := guard(&g, func() (string, error) { return marshalCompactStrict(m.StartupParams, "{}", "startup_params") })
	envSnapshotJSON := guard(&g, func() (string, error) { return marshalCompactStrict(td.EnvironmentStart, "{}", "env_snapshot") })
	secOverride, memOverride := detectTrialOverrides(td, canonDir)
	cfgForSnap := td.Config
	if memOverride || secOverride {
		cfgCopy := make(map[string]any, len(td.Config)+2)
		for k, v := range td.Config {
			cfgCopy[k] = v
		}
		if memOverride {
			cfgCopy["memory_override"] = true
		}
		if secOverride {
			cfgCopy["security_override"] = true
		}
		cfgForSnap = cfgCopy
	}
	configSnapshotJSON := guard(&g, func() (string, error) { return marshalCompactStrict(cfgForSnap, "{}", "config_snapshot") })
	limitationsJSON := guard(&g, func() (string, error) {
		return marshalCompactStrict(stringSlice(td.Summary["limitations"]), "[]", "limitations")
	})
	categoryScoresJSON := guard(&g, func() (string, error) { return marshalCompactStrict(catScores, "{}", "category_scores") })
	cases := make([]store.RunCaseRecord, len(td.Requests))
	type svgCaseItem struct {
		CaseID       string `json:"case_id"`
		ResponseText string `json:"response_text"`
	}
	var svgItems []svgCaseItem
	for i, req := range td.Requests {
		cases[i] = guard(&g, func() (store.RunCaseRecord, error) { return trialRequestToStoreCase(runID, i, req) })
		if cases[i].Category == "svg" && cases[i].ResponseText != "" {
			svgItems = append(svgItems, svgCaseItem{CaseID: cases[i].CaseID, ResponseText: cases[i].ResponseText})
		}
	}
	svgOutputsJSON := ""
	if len(svgItems) > 0 {
		if rawSVG, mErr := canonicaljson.MarshalCompact(svgItems); mErr == nil {
			svgOutputsJSON = strings.TrimSpace(string(rawSVG))
		}
	}
	if g.err != nil {
		return store.RunRecord{}, store.RunSealParams{}, store.RunDigestExtras{}, nil, g.err
	}
	extras := store.RunDigestExtras{
		StartupParamsJSON:  startupParamsJSON,
		ConfigSnapshotJSON: configSnapshotJSON,
		EnvSnapshotJSON:    envSnapshotJSON,
		L05StatsJSON:       l05StatsJSON,
		LimitationsJSON:    limitationsJSON,
	}
	sp := store.RunSealParams{
		RunID: runID, Status: evidence.RunStatus(td.ManifestSealed, comp, stopReason, false), Completeness: comp, StopReason: stopReason,
		FinishedAt: finishedAt, ScorerVersion: scorerVer, BundleVersion: asString(td.Bundle["version"]),
		PassedCases: passedSum, ValidCases: validSum, TotalCases: totalCases, PassRate: passRate,
		DecodeTPS: m.DecodeTPS, OutputTPS: m.OutputTPS, PrefillTPS: m.PrefillTPS,
		LatencyP50MS: m.LatencyP50MS, LatencyP95MS: m.LatencyP95MS, PeakMemoryBytes: m.PeakMemoryBytes, PeakGPUMemoryBytes: m.PeakGPUMemoryBytes,
		ResumableByEvents: resumable, MemoryOverride: memOverride, EnvSnapshotJSON: envSnapshotJSON, ConfigSnapshotJSON: configSnapshotJSON,
		CategoryScoresJSON: categoryScoresJSON, SVGOutputsJSON: svgOutputsJSON, SourceMTimeNS: RunDirSignatureMTime(canonDir),
	}
	rec := store.RunRecord{
		RunID: runID, BatchID: batchID, RunPath: canonDir, BundleID: asString(td.Bundle["bundle_id"]), BundleVersion: sp.BundleVersion, BundleSHA256: bundleSHA,
		ModelName: asString(model["display_name"]), ModelPath: asString(model["local_path"]), ServedModel: asString(eng["served_model"]),
		EngineName: asString(eng["adapter"]), EngineFamily: asString(eng["family"]), Backend: asString(eng["backend"]), ContextSize: intOf(asMap(td.Config["conditions"])["context_size"]),
		ReasoningMode: strings.TrimSpace(asString(gen["reasoning_mode"])), Kind: firstStr(asString(td.Run["kind"]), "run"),
		Relation: firstStr(asString(td.Run["relation"]), "initial"), ParentRunID: asString(td.Run["parent_run_id"]), TrialID: asString(td.Run["trial_id"]),
		PlanSHA256: planSHA, ExecutionMode: firstStr(asString(td.Run["execution_mode"]), "single"), Diagnostic: asBool(td.Run["diagnostic"]), MemoryOverride: memOverride,
		ScorerVersion: sp.ScorerVersion, Status: sp.Status, Completeness: sp.Completeness, StopReason: sp.StopReason, Sealed: td.ManifestSealed,
		PassedCases: sp.PassedCases, ValidCases: sp.ValidCases, TotalCases: sp.TotalCases, PassRate: sp.PassRate,
		DecodeTPS: sp.DecodeTPS, OutputTPS: sp.OutputTPS, PrefillTPS: sp.PrefillTPS, LatencyP50MS: sp.LatencyP50MS, LatencyP95MS: sp.LatencyP95MS,
		PeakMemoryBytes: sp.PeakMemoryBytes, PeakGPUMemoryBytes: sp.PeakGPUMemoryBytes, StartedAt: asString(td.FirstEventUTC), FinishedAt: sp.FinishedAt,
		ResumableByEvents: sp.ResumableByEvents, EnvSnapshotJSON: sp.EnvSnapshotJSON, ConfigSnapshotJSON: sp.ConfigSnapshotJSON,
		CategoryScoresJSON: sp.CategoryScoresJSON, PlanTrialsJSON: MarshalCompactPlanMeta(td.Plan), SVGOutputsJSON: sp.SVGOutputsJSON, SourceMTimeNS: sp.SourceMTimeNS,
	}
	return rec, sp, extras, cases, nil
}

func trialRequestToStoreCase(runID string, ord int, req dict) (store.RunCaseRecord, error) {
	c := store.RunCaseRecord{
		RunID: runID, Ord: ord, CaseID: asString(req["case_id"]), RequestID: asString(req["request_id"]),
		Category: asString(req["category"]), ExecutionState: asString(req["execution_state"]),
		QualityState: asString(req["quality_state"]), TokenSource: asString(req["token_source"]),
		TokenScope: asString(req["token_scope"]), RawFinishReason: asString(req["raw_finish_reason"]),
		ErrorCategory: asString(req["error_category"]), ResponseText: asString(req["content"]),
		ReasoningText: asString(req["reasoning"]), Redacted: asBool(req["redacted"]),
		CompletionTokens: intPtrOf(req["completion_tokens"]), TSendNS: intPtrOf(req["t_send_ns"]),
		TFirstContentNS: intPtrOf(req["t_first_content_ns"]), TFirstAnswerNS: intPtrOf(req["t_first_answer_ns"]), TTerminalNS: intPtrOf(req["t_terminal_ns"]),
	}
	c.Passed = valPtr(c.QualityState == "pass", c.QualityState == "pass" || c.QualityState == "fail")
	var err error
	if sc := asMap(req["score"]); len(sc) > 0 {
		if c.ScoreDetailJSON, err = marshalCompactStrict(sc, "", "case.score"); err != nil {
			return store.RunCaseRecord{}, err
		}
	}
	if c.TSendNS != nil && c.TTerminalNS != nil && *c.TTerminalNS >= *c.TSendNS {
		dur := float64(*c.TTerminalNS-*c.TSendNS) / 1e6
		c.DurationMS = &dur
		if c.CompletionTokens != nil && *c.CompletionTokens > 0 && dur > 0 {
			c.OutputTPS = ptr(float64(*c.CompletionTokens) / (dur / 1000.0))
		}
	}
	if c.TSendNS != nil && c.TFirstContentNS != nil && *c.TFirstContentNS >= *c.TSendNS {
		c.TTFTMS = ptr(float64(*c.TFirstContentNS-*c.TSendNS) / 1e6)
	}
	if et := req["engine_timings"]; et != nil {
		if c.TimingsJSON, err = marshalCompactStrict(et, "", "case.engine_timings"); err != nil {
			return store.RunCaseRecord{}, err
		}
		for _, t := range asMapSlice(et) {
			if pn := intPtrOf(t["prompt_n"]); asBool(t["final"]) && pn != nil {
				c.PromptTokens = pn
			}
		}
		c.DecodeTPS = posFloatPtr(asMap(timing.EngineRates(req)["L07"])["value"])
	}
	pm := dict{}
	ebv, okEBV := req["engine_build_verified"].(bool)
	setIf(pm, okEBV, "engine_build_verified", ebv)
	bi := asMap(req["block_intervals"])
	setIf(pm, len(bi) > 0, "block_intervals", bi)
	if len(pm) > 0 {
		if c.PayloadJSON, err = marshalCompactStrict(pm, "", "case.payload"); err != nil {
			return store.RunCaseRecord{}, err
		}
	}
	return c, nil
}
