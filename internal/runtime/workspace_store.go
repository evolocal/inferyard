package runtime

import (
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

// telemetryBuffer collects scalar telemetry samples in memory during an active request
// so ZERO SQLite writes occur inside [t_send_ns, t_terminal_ns].
type telemetryBuffer struct {
	mu      sync.Mutex
	runID   string
	nextSeq int64
	rows    []store.RunTelemetryRecord
}

func newTelemetryBuffer(runID string) *telemetryBuffer {
	return &telemetryBuffer{runID: runID}
}

func (b *telemetryBuffer) appendRow(row map[string]any) {
	if b == nil || len(row) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextSeq++
	seq := b.nextSeq
	if s, ok := strictInt64(row["seq"]); ok && s > 0 {
		seq = s
		if seq > b.nextSeq {
			b.nextSeq = seq
		}
	}
	metricName := asString(row["metric_name"])
	rec := store.RunTelemetryRecord{
		RunID:      b.runID,
		Seq:        seq,
		RecordedAt: asString(row["utc"]),
		Phase:      asString(row["phase"]),
		RequestID:  asString(row["request_id"]),
		MetricName: metricName,
		Source:     asString(row["source"]),
		ClockID:    asString(row["clock_id"]),
	}
	if mono, ok := strictInt64(row["monotonic_ns"]); ok {
		v := mono
		rec.MonotonicNS = &v
	}
	if val, ok := toFloat64(row["value"]); ok && !math.IsNaN(val) && !math.IsInf(val, 0) {
		switch metricName {
		case "service_rss", "system_mem_available":
			n := int64(val)
			rec.RSSBytes = &n
		case "service_gpu_memory":
			n := int64(val)
			rec.VRAMBytes = &n
		case "cpu_pct":
			v := val
			rec.CPUPct = &v
		case "gpu_util_pct":
			v := val
			rec.GPUUtilPct = &v
		case "power_watts":
			v := val
			rec.PowerWatts = &v
		}
	}
	if raw, err := canonicaljson.MarshalCompact(row); err == nil {
		rec.PayloadJSON = string(raw)
	}
	b.rows = append(b.rows, rec)
}

func (b *telemetryBuffer) drain() []store.RunTelemetryRecord {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.rows) == 0 {
		return nil
	}
	out := b.rows
	b.rows = nil
	return out
}

func (tr *trialRun) beginWorkspaceRun(ctx context.Context) {
	wdb := tr.opts.WorkspaceDB
	if wdb == nil || tr.store == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	// Cold boundary before benchmark starts: free idle SQLite pages & OS memory for the LLM.
	_ = store.ReleaseMemoryForModel(bgCtx, wdb.DB())

	bundleSHA := ""
	if rawBundle, err := canonicaljson.MarshalCompact(tr.bundle); err == nil && len(rawBundle) > 0 {
		if sha, bErr := wdb.UpsertBundle(bgCtx, store.BundleRecord{
			BundleID:    asString(tr.bundle["bundle_id"]),
			Version:     asString(tr.bundle["version"]),
			CaseCount:   len(asMapSlice(tr.bundle["cases"])),
			PayloadJSON: rawBundle,
		}); bErr == nil {
			bundleSHA = sha
		}
	}

	runDir := tr.store.Dir()
	if abs, err := filepath.Abs(runDir); err == nil {
		if resolved, rErr := filepath.EvalSymlinks(abs); rErr == nil {
			runDir = filepath.Clean(resolved)
		} else {
			runDir = filepath.Clean(abs)
		}
	}

	eng := asMap(tr.cfg["engine"])
	model := asMap(tr.cfg["model"])
	gen := asMap(tr.cfg["generation"])
	cond := asMap(tr.cfg["conditions"])
	ctxSize, _ := strictInt64(cond["context_size"])
	kind := "run"
	if tr.single && tr.profile != nil && tr.profile.Kind != "" {
		kind = tr.profile.Kind
	}
	execMode := "experiment"
	if tr.single {
		execMode = "single"
	}
	relation := "initial"
	parentRunID := ""
	if tr.opts.Parent != nil {
		if len(tr.opts.ResumeCaseIDs) > 0 {
			relation = "resume"
		} else {
			relation = "repeat"
		}
		parentRunID = asString(tr.opts.Parent.Run["run_id"])
	} else if tr.opts.RerunParent != nil {
		relation = "rerun"
		parentRunID = asString(tr.opts.RerunParent.Run["run_id"])
	}
	planSHA := asString(tr.plan["plan_sha256"])
	if planSHA == "" {
		if rawPlan, err := canonicaljson.MarshalCompact(tr.plan); err == nil {
			planSHA = evidence.SHA256Bytes(rawPlan)
		}
	}
	planTrialsJSON := analysis.MarshalCompactPlanMeta(tr.plan)
	cfgJSON := "{}"
	if raw, err := canonicaljson.MarshalCompact(tr.cfg); err == nil {
		cfgJSON = string(raw)
	}
	isCtxSpeed := asString(asMap(tr.plan["experiment"])["profile"]) == "context-speed.v1"

	_ = wdb.BeginRun(bgCtx, store.RunRecord{
		RunID:              tr.store.RunID(),
		BatchID:            tr.opts.BatchID,
		RunPath:            runDir,
		BundleID:           asString(tr.bundle["bundle_id"]),
		BundleVersion:      asString(tr.bundle["version"]),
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
		ParentRunID:        parentRunID,
		TrialID:            tr.trialID,
		PlanSHA256:         planSHA,
		ExecutionMode:      execMode,
		Diagnostic:         tr.opts.Diagnostic,
		ScorerVersion:      scoring.ScorerVersion,
		Status:             "running",
		TotalCases:         int64(len(tr.selected)),
		StartedAt:          tr.startedAt.UTC().Format(time.RFC3339Nano),
		ConfigSnapshotJSON: cfgJSON,
		PlanTrialsJSON:     planTrialsJSON,
		IsContextSpeed:     isCtxSpeed,
	})
}

func (r *TrialRequests) persistCaseToWorkspaceDB(
	caseDoc, terminal, score map[string]any,
	key string,
	ord int,
	redacted bool,
	timings []map[string]any,
) {
	if r == nil || r.WorkspaceDB == nil || caseDoc == nil || r.Store == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cat := asString(caseDoc["category"])
	execState := asString(terminal["execution_state"])
	qualState := "not_scored"
	var passedPtr *bool
	scoreJSON := "{}"
	if score != nil {
		if qs := asString(score["quality_state"]); qs != "" {
			qualState = qs
		}
		if raw, err := canonicaljson.MarshalCompact(score); err == nil {
			scoreJSON = string(raw)
		}
	} else if cat == "performance" || cat == "svg" {
		qualState = "not_applicable"
	} else if execState == "failed" {
		qualState = "fail"
	}
	switch qualState {
	case "pass":
		b := true
		passedPtr = &b
	case "fail":
		b := false
		passedPtr = &b
	}

	rec := store.RunCaseRecord{
		RunID:           r.Store.RunID(),
		Ord:             ord,
		CaseID:          asString(caseDoc["case_id"]),
		RequestID:       key,
		Category:        cat,
		ExecutionState:  execState,
		QualityState:    qualState,
		Passed:          passedPtr,
		TokenSource:     asString(terminal["token_source"]),
		TokenScope:      asString(terminal["token_scope"]),
		RawFinishReason: asString(terminal["raw_finish_reason"]),
		ErrorCategory:   asString(terminal["error_category"]),
		Redacted:        redacted,
		ResponseText:    asString(terminal["content"]),
		ReasoningText:   asString(terminal["reasoning"]),
		ScoreDetailJSON: scoreJSON,
	}
	if v, ok := strictInt64(terminal["completion_tokens"]); ok {
		rec.CompletionTokens = &v
	}
	if v, ok := strictInt64(terminal["t_send_ns"]); ok {
		rec.TSendNS = &v
	}
	if v, ok := strictInt64(terminal["t_first_content_ns"]); ok {
		rec.TFirstContentNS = &v
	}
	if v, ok := strictInt64(terminal["t_first_answer_ns"]); ok {
		rec.TFirstAnswerNS = &v
	}
	if v, ok := strictInt64(terminal["t_terminal_ns"]); ok {
		rec.TTerminalNS = &v
	}
	if rec.TSendNS != nil && rec.TTerminalNS != nil && *rec.TTerminalNS >= *rec.TSendNS {
		dur := float64(*rec.TTerminalNS-*rec.TSendNS) / 1e6
		rec.DurationMS = &dur
		if rec.CompletionTokens != nil && *rec.CompletionTokens > 0 && dur > 0 {
			tps := float64(*rec.CompletionTokens) / (dur / 1000.0)
			rec.OutputTPS = &tps
		}
	}
	if rec.TSendNS != nil && rec.TFirstContentNS != nil && *rec.TFirstContentNS >= *rec.TSendNS {
		ttft := float64(*rec.TFirstContentNS-*rec.TSendNS) / 1e6
		rec.TTFTMS = &ttft
	}
	if len(timings) > 0 {
		if raw, err := canonicaljson.MarshalCompact(timings); err == nil {
			rec.TimingsJSON = string(raw)
		}
		// Extract prompt_tokens & L07 decode_tps when available.
		for _, t := range timings {
			if asBool(t["final"]) {
				if pn, ok := strictInt64(t["prompt_n"]); ok {
					rec.PromptTokens = &pn
				}
			}
		}
		rates := timing.EngineRates(map[string]any{
			"engine_timings":        timings,
			"engine_build_verified": true,
			"execution_state":       execState,
		})
		if l07 := asMap(rates["L07"]); l07 != nil {
			if v, ok := toFloat64(l07["value"]); ok && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
				rec.DecodeTPS = &v
			}
		}
	}
	if bi := asMap(terminal["block_intervals"]); len(bi) > 0 {
		if raw, err := canonicaljson.MarshalCompact(map[string]any{"block_intervals": bi}); err == nil {
			rec.PayloadJSON = string(raw)
		}
	}

	var telRows []store.RunTelemetryRecord
	if r.TelemetryBuffer != nil {
		telRows = r.TelemetryBuffer.drain()
	}
	_ = r.WorkspaceDB.UpsertRunCaseWithTelemetry(bgCtx, rec, telRows)
}

func (tr *trialRun) sealWorkspaceRun(td *analysis.TrialData) {
	wdb := tr.opts.WorkspaceDB
	if wdb == nil || tr.store == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Drain any remaining finalizing/residual telemetry samples buffered after the last case.
	if tr.telBuf != nil {
		if rem := tr.telBuf.drain(); len(rem) > 0 {
			_ = wdb.AppendRunTelemetry(bgCtx, tr.store.RunID(), rem)
		}
	}

	// Ensure unexecuted cases (e.g., on cancelled/partial runs) and engine_build_verified flags
	// match reduced TrialData cleanly.
	if td != nil {
		tr.syncMissingCasesFromTrialData(bgCtx, wdb, td)
	}

	p := buildSealParamsFromTrial(tr, td)
	_, _ = wdb.SealRun(bgCtx, p)
	_ = store.ReleaseMemoryForModel(bgCtx, wdb.DB())
}

func (tr *trialRun) syncMissingCasesFromTrialData(ctx context.Context, wdb *store.WorkspaceDB, td *analysis.TrialData) {
	if td == nil || len(td.Requests) == 0 {
		return
	}
	existing, err := wdb.ListRunCases(ctx, tr.store.RunID(), store.Budget{})
	if err != nil {
		return
	}
	byOrd := make(map[int]store.RunCaseRecord, len(existing))
	for _, c := range existing {
		byOrd[c.Ord] = c
	}
	var toUpsert []store.RunCaseRecord
	for i, req := range td.Requests {
		prev, exists := byOrd[i]
		// Update payload_json with engine_build_verified / engine_timings so DB-backed Studio report
		// produces identical L07 / L03 / L05 values without touching disk.
		needUpsert := !exists
		payloadMap := map[string]any{}
		if exists && strings.TrimSpace(prev.PayloadJSON) != "" && prev.PayloadJSON != "{}" {
			_ = json.Unmarshal([]byte(prev.PayloadJSON), &payloadMap)
		}
		if ebv, ok := req["engine_build_verified"].(bool); ok {
			if cur, has := payloadMap["engine_build_verified"].(bool); !has || cur != ebv {
				payloadMap["engine_build_verified"] = ebv
				needUpsert = true
			}
		}
		if et := req["engine_timings"]; et != nil && (!exists || prev.TimingsJSON == "" || prev.TimingsJSON == "{}") {
			if raw, mErr := canonicaljson.MarshalCompact(et); mErr == nil {
				prev.TimingsJSON = string(raw)
				needUpsert = true
			}
		}
		if !needUpsert {
			continue
		}
		if !exists {
			prev = requestMapToStoreCase(tr.store.RunID(), i, req)
		}
		if len(payloadMap) > 0 {
			if raw, mErr := canonicaljson.MarshalCompact(payloadMap); mErr == nil {
				prev.PayloadJSON = string(raw)
			}
		}
		toUpsert = append(toUpsert, prev)
	}
	if len(toUpsert) > 0 {
		_ = wdb.UpsertRunCases(ctx, toUpsert)
	}
}

func requestMapToStoreCase(runID string, ord int, req map[string]any) store.RunCaseRecord {
	rec := store.RunCaseRecord{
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
	switch rec.QualityState {
	case "pass":
		b := true
		rec.Passed = &b
	case "fail":
		b := false
		rec.Passed = &b
	}
	if sc := asMap(req["score"]); len(sc) > 0 {
		if raw, err := canonicaljson.MarshalCompact(sc); err == nil {
			rec.ScoreDetailJSON = string(raw)
		}
	}
	if et := req["engine_timings"]; et != nil {
		if raw, err := canonicaljson.MarshalCompact(et); err == nil {
			rec.TimingsJSON = string(raw)
		}
	}
	if v, ok := strictInt64(req["completion_tokens"]); ok {
		rec.CompletionTokens = &v
	}
	if v, ok := strictInt64(req["t_send_ns"]); ok {
		rec.TSendNS = &v
	}
	if v, ok := strictInt64(req["t_first_content_ns"]); ok {
		rec.TFirstContentNS = &v
	}
	if v, ok := strictInt64(req["t_first_answer_ns"]); ok {
		rec.TFirstAnswerNS = &v
	}
	if v, ok := strictInt64(req["t_terminal_ns"]); ok {
		rec.TTerminalNS = &v
	}
	if rec.TSendNS != nil && rec.TTerminalNS != nil && *rec.TTerminalNS >= *rec.TSendNS {
		dur := float64(*rec.TTerminalNS-*rec.TSendNS) / 1e6
		rec.DurationMS = &dur
	}
	return rec
}

func buildSealParamsFromTrial(tr *trialRun, td *analysis.TrialData) store.RunSealParams {
	p := store.RunSealParams{
		RunID:         tr.store.RunID(),
		StopReason:    tr.reason,
		FinishedAt:    time.Now().UTC().Format(time.RFC3339Nano),
		ScorerVersion: scoring.ScorerVersion,
		BundleVersion: asString(tr.bundle["version"]),
		TotalCases:    int64(len(tr.selected)),
		SourceMTimeNS: analysis.RunDirSignatureMTime(tr.store.Dir()),
	}
	if rawCfg, err := canonicaljson.MarshalCompact(tr.cfg); err == nil {
		p.ConfigSnapshotJSON = string(rawCfg)
	}
	if td == nil {
		p.Completeness = "incomplete"
		p.Status = evidence.RunStatus(true, p.Completeness, p.StopReason, false)
		return p
	}

	summary := td.Summary
	if comp := asString(summary["completeness"]); comp != "" {
		p.Completeness = comp
	} else {
		p.Completeness = "incomplete"
	}
	if sr := asString(summary["stop_reason"]); sr != "" {
		p.StopReason = sr
	}
	p.Status = evidence.RunStatus(td.ManifestSealed, p.Completeness, p.StopReason, false)

	// Extract quality totals & category scores from summary.quality.Q01.
	var passedSum, validSum int64
	catScores := map[string]map[string]any{}
	if q01 := asMap(asMap(summary["quality"])["Q01"]); len(q01) > 0 {
		for cat, rawG := range q01 {
			g := asMap(rawG)
			passed, _ := strictInt64(g["passed"])
			valid, _ := strictInt64(g["valid"])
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
	p.PassedCases = passedSum
	p.ValidCases = validSum
	if len(td.Requests) > 0 {
		p.TotalCases = int64(len(td.Requests))
	}
	if validSum > 0 && p.Completeness == "complete" {
		rate := math.RoundToEven(float64(passedSum)/float64(validSum)*1e6) / 1e6
		p.PassRate = &rate
	}
	if len(catScores) > 0 {
		if raw, err := json.Marshal(catScores); err == nil {
			p.CategoryScoresJSON = string(raw)
		}
	}

	// Extract latency, throughput, L05, memory peaks from metric_observations & samples.
	l05Map := map[string]any{}
	for _, obs := range asMapSlice(summary["metric_observations"]) {
		mid := asString(obs["metric_id"])
		stat := asString(obs["statistic"])
		val, hasVal := toFloat64(obs["value"])
		switch {
		case mid == "L07" && stat == "p50" && hasVal && val > 0:
			v := val
			p.DecodeTPS = &v
		case mid == "T01" && stat == "value" && hasVal && val > 0:
			v := val
			p.OutputTPS = &v
		case mid == "L06" && stat == "p50" && hasVal && val > 0:
			v := val
			p.PrefillTPS = &v
		case mid == "L03" && stat == "p50" && hasVal && val >= 0:
			v := val
			p.LatencyP50MS = &v
		case mid == "L03" && stat == "p95" && hasVal && val >= 0:
			v := val
			p.LatencyP95MS = &v
		case mid == "L05" && stat != "":
			l05Map[stat] = obs["value"]
		}
	}
	if td.Evidence != nil {
		if biObs, err := td.Evidence.Observation("block_intervals_summary", "finalizing", ""); err == nil && len(biObs) > 0 {
			l05Map["block_intervals_summary"] = biObs
		}
		if spObs, err := td.Evidence.Observation("startup_parameters", "pre_idle", ""); err == nil && len(spObs) > 0 {
			if raw, mErr := canonicaljson.MarshalCompact(spObs); mErr == nil {
				p.StartupParamsJSON = string(raw)
			}
		}
	}
	if len(l05Map) > 0 {
		if raw, err := canonicaljson.MarshalCompact(l05Map); err == nil {
			p.L05StatsJSON = string(raw)
		}
	}

	// Peak service RSS & GPU memory from samples (excluding residual/cycle_confirmed_idle).
	var maxRSS, maxGPU int64
	var hasRSS, hasGPU bool
	for _, s := range td.Samples {
		if asString(s["phase"]) == "residual" || strings.HasSuffix(asString(s["source"]), ":cycle_confirmed_idle") {
			continue
		}
		val, ok := toFloat64(s["value"])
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
	if hasRSS {
		p.PeakMemoryBytes = &maxRSS
	}
	if hasGPU {
		p.PeakGPUMemoryBytes = &maxGPU
	}

	// Resumability check.
	for _, req := range td.Requests {
		if asString(req["execution_state"]) == "not_executed" {
			p.ResumableByEvents = true
			break
		}
	}
	if !p.ResumableByEvents {
		if dur := asMap(summary["duration"]); len(dur) > 0 {
			if !asBool(dur["window_completed"]) {
				p.ResumableByEvents = true
			}
		}
	}

	if td.EnvironmentStart != nil {
		if raw, err := canonicaljson.MarshalCompact(td.EnvironmentStart); err == nil {
			p.EnvSnapshotJSON = string(raw)
		}
	}
	if td.Config != nil {
		if raw, err := canonicaljson.MarshalCompact(td.Config); err == nil {
			p.ConfigSnapshotJSON = string(raw)
		}
	}
	if lims := toStringSlice(summary["limitations"]); len(lims) > 0 {
		if raw, err := json.Marshal(lims); err == nil {
			p.LimitationsJSON = string(raw)
		}
	}
	if rawSum, err := canonicaljson.MarshalCompact(summary); err == nil {
		p.SummaryJSON = string(rawSum)
	}
	return p
}
