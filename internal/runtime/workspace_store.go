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
	mu          sync.Mutex
	runID       string
	nextSeq     int64
	rows        []store.RunTelemetryRecord
	writeFailed bool
}

func newTelemetryBuffer(runID string) *telemetryBuffer { return &telemetryBuffer{runID: runID} }

func (b *telemetryBuffer) appendRow(row map[string]any) {
	if b == nil || len(row) == 0 {
		return
	}
	b.mu.Lock()
	seq := b.nextSeq
	b.nextSeq++
	b.rows = append(b.rows, analysis.BuildRunTelemetryRecord(b.runID, seq, row))
	b.mu.Unlock()
}

func (b *telemetryBuffer) markWriteFailed() {
	if b != nil {
		b.mu.Lock()
		b.writeFailed = true
		b.mu.Unlock()
	}
}

func (b *telemetryBuffer) hadWriteFailure() bool {
	if b == nil {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.writeFailed
}

func (b *telemetryBuffer) drain() []store.RunTelemetryRecord {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.rows
	b.rows = nil
	return out
}

func marshalCompactOr(v any, fallback string) string {
	if v == nil {
		return fallback
	}
	if raw, err := canonicaljson.MarshalCompact(v); err == nil {
		return string(raw)
	}
	return fallback
}

func extractPositiveDecodeTPS(timings any, verified bool, execState string) *float64 {
	rates := timing.EngineRates(map[string]any{
		"engine_timings": timings, "engine_build_verified": verified, "execution_state": execState,
	})
	if v, ok := asFloat64(asMap(rates["L07"])["value"]); ok && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
		return &v
	}
	return nil
}

func populateCaseFields(rec *store.RunCaseRecord, src map[string]any) {
	rec.ExecutionState = asString(src["execution_state"])
	rec.TokenSource = asString(src["token_source"])
	rec.TokenScope = asString(src["token_scope"])
	rec.RawFinishReason = asString(src["raw_finish_reason"])
	rec.ErrorCategory = asString(src["error_category"])
	rec.ResponseText = asString(src["content"])
	rec.ReasoningText = asString(src["reasoning"])
	rec.CompletionTokens = optInt64Ptr(src, "completion_tokens")
	rec.TSendNS = optInt64Ptr(src, "t_send_ns")
	rec.TFirstContentNS = optInt64Ptr(src, "t_first_content_ns")
	rec.TFirstAnswerNS = optInt64Ptr(src, "t_first_answer_ns")
	rec.TTerminalNS = optInt64Ptr(src, "t_terminal_ns")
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
	switch rec.QualityState {
	case "pass":
		b := true
		rec.Passed = &b
	case "fail":
		b := false
		rec.Passed = &b
	}
}

func (tr *trialRun) beginWorkspaceRun(ctx context.Context) {
	wdb := tr.opts.WorkspaceDB
	if wdb == nil || tr.store == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = store.ReleaseMemoryForModel(bgCtx, wdb.DB())

	bundleSHA := ""
	if rawBundle, err := canonicaljson.MarshalCompact(tr.bundle); err == nil && len(rawBundle) > 0 {
		if sha, bErr := wdb.UpsertBundle(bgCtx, store.BundleRecord{
			BundleID: asString(tr.bundle["bundle_id"]), Version: asString(tr.bundle["version"]),
			CaseCount: len(asMapSlice(tr.bundle["cases"])), PayloadJSON: rawBundle,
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
	eng, model, gen, cond := asMap(tr.cfg["engine"]), asMap(tr.cfg["model"]), asMap(tr.cfg["generation"]), asMap(tr.cfg["conditions"])
	ctxSize, _ := strictInt64(cond["context_size"])
	kind, execMode, relation, parentRunID := "run", "experiment", "initial", ""
	if tr.single {
		execMode = "single"
		if tr.profile != nil && tr.profile.Kind != "" {
			kind = tr.profile.Kind
		}
	}
	if tr.opts.Parent != nil {
		relation = "repeat"
		if len(tr.opts.ResumeCaseIDs) > 0 {
			relation = "resume"
		}
		parentRunID = asString(tr.opts.Parent.Run["run_id"])
	} else if tr.opts.RerunParent != nil {
		relation, parentRunID = "rerun", asString(tr.opts.RerunParent.Run["run_id"])
	}
	planSHA := asString(tr.plan["plan_sha256"])
	if planSHA == "" {
		if rawPlan, err := canonicaljson.MarshalCompact(tr.plan); err == nil {
			planSHA = evidence.SHA256Bytes(rawPlan)
		}
	}
	_ = wdb.BeginRun(bgCtx, store.RunRecord{
		RunID: tr.store.RunID(), BatchID: tr.opts.BatchID, RunPath: runDir,
		BundleID: asString(tr.bundle["bundle_id"]), BundleVersion: asString(tr.bundle["version"]), BundleSHA256: bundleSHA,
		ModelName: asString(model["display_name"]), ModelPath: asString(model["local_path"]),
		ServedModel: asString(eng["served_model"]), EngineName: asString(eng["adapter"]),
		EngineFamily: asString(eng["family"]), Backend: asString(eng["backend"]),
		ContextSize: ctxSize, ReasoningMode: strings.TrimSpace(asString(gen["reasoning_mode"])),
		Kind: kind, Relation: relation, ParentRunID: parentRunID, TrialID: tr.trialID,
		PlanSHA256: planSHA, ExecutionMode: execMode, Diagnostic: tr.opts.Diagnostic,
		ScorerVersion: scoring.ScorerVersion, Status: "running", TotalCases: int64(len(tr.selected)),
		StartedAt:          tr.startedAt.UTC().Format(time.RFC3339Nano),
		ConfigSnapshotJSON: marshalCompactOr(tr.cfg, "{}"),
		PlanTrialsJSON:     analysis.MarshalCompactPlanMeta(tr.plan),
		IsContextSpeed:     asString(asMap(tr.plan["experiment"])["profile"]) == "context-speed.v1",
	})
}

func (r *TrialRequests) persistCaseToWorkspaceDB(caseDoc, terminal, score map[string]any, key string, ord int, redacted bool, timings []map[string]any) {
	if r == nil || r.WorkspaceDB == nil || caseDoc == nil || r.Store == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cat, execState := asString(caseDoc["category"]), asString(terminal["execution_state"])
	qualState := "not_scored"
	if qs := asString(score["quality_state"]); qs != "" {
		qualState = qs
	} else if cat == "performance" || cat == "svg" {
		qualState = "not_applicable"
	} else if execState == "failed" {
		qualState = "fail"
	}
	rec := store.RunCaseRecord{
		RunID: r.Store.RunID(), Ord: ord, CaseID: asString(caseDoc["case_id"]),
		RequestID: key, Category: cat, QualityState: qualState, Redacted: redacted,
		ScoreDetailJSON: marshalCompactOr(score, "{}"),
	}
	populateCaseFields(&rec, terminal)
	if len(timings) > 0 {
		rec.TimingsJSON = marshalCompactOr(timings, "")
		for _, t := range timings {
			if asBool(t["final"]) {
				if pn := optInt64Ptr(t, "prompt_n"); pn != nil {
					rec.PromptTokens = pn
				}
			}
		}
		rec.DecodeTPS = extractPositiveDecodeTPS(timings, false, execState)
	}
	if bi := asMap(terminal["block_intervals"]); len(bi) > 0 {
		rec.PayloadJSON = marshalCompactOr(map[string]any{"block_intervals": bi}, "")
	}
	var telRows []store.RunTelemetryRecord
	if r.TelemetryBuffer != nil {
		telRows = r.TelemetryBuffer.drain()
	}
	if err := r.WorkspaceDB.UpsertRunCaseWithTelemetry(bgCtx, rec, telRows); err != nil && r.TelemetryBuffer != nil {
		r.TelemetryBuffer.markWriteFailed()
	}
}

func (tr *trialRun) sealWorkspaceRun(td *analysis.TrialData) {
	wdb := tr.opts.WorkspaceDB
	if wdb == nil || tr.store == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	telOK := true
	if tr.telBuf != nil {
		if rem := tr.telBuf.drain(); len(rem) > 0 && wdb.AppendRunTelemetry(bgCtx, tr.store.RunID(), rem) != nil {
			telOK = false
		}
		if tr.telBuf.hadWriteFailure() {
			telOK = false
		}
	}
	if !telOK && td != nil {
		telOK = wdb.ReplaceRunTelemetry(bgCtx, tr.store.RunID(), analysis.BuildRunTelemetryRecords(tr.store.RunID(), td.Samples)) == nil
	}
	if td != nil {
		tr.syncMissingCasesFromTrialData(bgCtx, wdb, td)
	}
	p := buildSealParamsFromTrial(tr, td)
	p.TelemetryIndexed = telOK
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
			if ebv && prev.DecodeTPS == nil && req["engine_timings"] != nil {
				if v := extractPositiveDecodeTPS(req["engine_timings"], true, asString(req["execution_state"])); v != nil {
					prev.DecodeTPS, needUpsert = v, true
				}
			}
		}
		if et := req["engine_timings"]; et != nil && (!exists || prev.TimingsJSON == "" || prev.TimingsJSON == "{}") {
			if raw := marshalCompactOr(et, ""); raw != "" {
				prev.TimingsJSON, needUpsert = raw, true
			}
		}
		if !needUpsert {
			continue
		}
		if !exists {
			prev = store.RunCaseRecord{
				RunID: tr.store.RunID(), Ord: i, CaseID: asString(req["case_id"]),
				RequestID: asString(req["request_id"]), Category: asString(req["category"]),
				QualityState: asString(req["quality_state"]),
				ScoreDetailJSON: marshalCompactOr(asMap(req["score"]), ""),
				TimingsJSON: marshalCompactOr(req["engine_timings"], ""),
			}
			populateCaseFields(&prev, req)
		}
		if len(payloadMap) > 0 {
			prev.PayloadJSON = marshalCompactOr(payloadMap, prev.PayloadJSON)
		}
		toUpsert = append(toUpsert, prev)
	}
	if len(toUpsert) > 0 {
		_ = wdb.UpsertRunCases(ctx, toUpsert)
	}
}

func buildSealParamsFromTrial(tr *trialRun, td *analysis.TrialData) store.RunSealParams {
	p := store.RunSealParams{
		RunID: tr.store.RunID(), StopReason: tr.reason, FinishedAt: time.Now().UTC().Format(time.RFC3339Nano),
		ScorerVersion: scoring.ScorerVersion, BundleVersion: asString(tr.bundle["version"]),
		TotalCases: int64(len(tr.selected)), SourceMTimeNS: analysis.RunDirSignatureMTime(tr.store.Dir()),
		ConfigSnapshotJSON: marshalCompactOr(tr.cfg, ""),
	}
	if td == nil {
		p.Completeness = "incomplete"
		p.Status = evidence.RunStatus(false, p.Completeness, p.StopReason, false)
		return p
	}
	summary := td.Summary
	p.Completeness = asString(summary["completeness"])
	if p.Completeness == "" {
		p.Completeness = "incomplete"
	}
	if sr := asString(summary["stop_reason"]); sr != "" {
		p.StopReason = sr
	}
	p.Status = evidence.RunStatus(td.ManifestSealed, p.Completeness, p.StopReason, false)

	var passedSum, validSum int64
	catScores := map[string]map[string]any{}
	for cat, rawG := range asMap(asMap(summary["quality"])["Q01"]) {
		g := asMap(rawG)
		passed, _ := strictInt64(g["passed"])
		valid, _ := strictInt64(g["valid"])
		passedSum += passed
		validSum += valid
		if valid > 0 {
			catScores[cat] = map[string]any{"passed": int(passed), "total": int(valid), "pass_rate": math.Round(float64(passed)/float64(valid)*10000) / 10000}
		}
	}
	p.PassedCases, p.ValidCases = passedSum, validSum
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
	m := analysis.ExtractRunSummaryMetrics(td)
	p.DecodeTPS, p.OutputTPS, p.PrefillTPS = m.DecodeTPS, m.OutputTPS, m.PrefillTPS
	p.LatencyP50MS, p.LatencyP95MS = m.LatencyP50MS, m.LatencyP95MS
	p.PeakMemoryBytes, p.PeakGPUMemoryBytes = m.PeakMemoryBytes, m.PeakGPUMemoryBytes
	if len(m.StartupParams) > 0 {
		p.StartupParamsJSON = marshalCompactOr(m.StartupParams, "")
	}
	if len(m.L05Stats) > 0 {
		p.L05StatsJSON = marshalCompactOr(m.L05Stats, "")
	}
	for _, req := range td.Requests {
		if asString(req["execution_state"]) == "not_executed" {
			p.ResumableByEvents = true
			break
		}
	}
	if !p.ResumableByEvents && len(asMap(summary["duration"])) > 0 && !asBool(asMap(summary["duration"])["window_completed"]) {
		p.ResumableByEvents = true
	}
	p.EnvSnapshotJSON = marshalCompactOr(td.EnvironmentStart, "")
	if td.Config != nil {
		p.ConfigSnapshotJSON = marshalCompactOr(td.Config, p.ConfigSnapshotJSON)
	}
	if lims := toStringSlice(summary["limitations"]); len(lims) > 0 {
		if raw, err := json.Marshal(lims); err == nil {
			p.LimitationsJSON = string(raw)
		}
	}
	p.SummaryJSON = marshalCompactOr(summary, "")
	return p
}
