package runtime

import (
	"cmp"
	"context"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

type telemetryBuffer struct {
	mu          sync.Mutex
	runID       string
	nextSeq     int64
	rows        []store.RunTelemetryRecord
	writeFailed atomic.Bool
}

func (b *telemetryBuffer) appendRow(row M) {
	if b != nil && len(row) > 0 {
		b.mu.Lock()
		b.rows, b.nextSeq = append(b.rows, analysis.BuildRunTelemetryRecord(b.runID, b.nextSeq, row)), b.nextSeq+1
		b.mu.Unlock()
	}
}

func (b *telemetryBuffer) drain() (out []store.RunTelemetryRecord) {
	if b != nil {
		b.mu.Lock()
		out, b.rows = b.rows, nil
		b.mu.Unlock()
	}
	return out
}

func marshalCompactOr(v any, fallback string) string {
	if v != nil {
		if raw, err := canonicaljson.MarshalCompact(v); err == nil {
			return string(raw)
		}
	}
	return fallback
}

func (tr *trialRun) beginWorkspaceRun(ctx context.Context) {
	if tr.workspaceDB == nil || tr.store == nil {
		return
	}
	runID := tr.store.RunID()
	bgCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := store.ReleaseMemoryForModel(bgCtx, tr.workspaceDB.DB()); err != nil {
		logRuntimeWarn("runtime_workspace_db_failed", tr.redactor, err, "op", "release_memory_begin", "run_id", runID)
	}
	bundleSHA := ""
	if rawBundle, err := canonicaljson.MarshalCompact(tr.bundle); err != nil {
		logRuntimeWarn("runtime_workspace_db_failed", tr.redactor, err, "op", "marshal_bundle", "run_id", runID)
	} else if len(rawBundle) > 0 {
		var uErr error
		bundleSHA, uErr = tr.workspaceDB.UpsertBundle(bgCtx, store.BundleRecord{BundleID: asString(tr.bundle["bundle_id"]), Version: asString(tr.bundle["version"]), CaseCount: len(asMapSlice(tr.bundle["cases"])), PayloadJSON: rawBundle})
		if uErr != nil {
			logRuntimeWarn("runtime_workspace_db_failed", tr.redactor, uErr, "op", "upsert_bundle", "run_id", runID, "bundle_id", asString(tr.bundle["bundle_id"]))
		}
	}
	runDir := tr.store.Dir()
	if abs, err := filepath.Abs(runDir); err == nil {
		r, rErr := filepath.EvalSymlinks(abs)
		runDir = filepath.Clean(pick(rErr == nil, r, abs))
	}
	eng, model, gen, cond := asMap(tr.cfg["engine"]), asMap(tr.cfg["model"]), asMap(tr.cfg["generation"]), asMap(tr.cfg["conditions"])
	ctxSize, _ := strictInt64(cond["context_size"])
	if err := tr.workspaceDB.BeginRun(bgCtx, store.RunRecord{
		RunID: runID, BatchID: tr.batchID, RunPath: runDir, BundleID: asString(tr.bundle["bundle_id"]),
		BundleVersion: asString(tr.bundle["version"]), BundleSHA256: bundleSHA, ModelName: asString(model["display_name"]),
		ModelPath: asString(model["local_path"]), ServedModel: asString(eng["served_model"]), EngineName: asString(eng["adapter"]),
		EngineFamily: asString(eng["family"]), Backend: asString(eng["backend"]), ContextSize: ctxSize,
		ReasoningMode: strings.TrimSpace(asString(gen["reasoning_mode"])), Kind: tr.effectiveKind(), Relation: cmp.Or(tr.relation, "initial"),
		ParentRunID: tr.parentRunID, TrialID: tr.trialID, PlanSHA256: planDigestOrHash(tr.plan), ExecutionMode: pick(tr.single, "single", "experiment"),
		Diagnostic: tr.diagnostic, ScorerVersion: scoring.ScorerVersion, Status: "running", TotalCases: int64(len(tr.selected)),
		StartedAt: tr.startedAt.UTC().Format(time.RFC3339Nano), ConfigSnapshotJSON: marshalCompactOr(tr.cfg, "{}"),
		PlanTrialsJSON: analysis.MarshalCompactPlanMeta(tr.plan),
	}); err != nil {
		logRuntimeWarn("runtime_workspace_db_failed", tr.redactor, err, "op", "begin_run", "run_id", runID, "batch_id", tr.batchID)
	}
}

func (r *trialRequests) persistCaseToWorkspaceDB(caseDoc, terminal, score M, key string, ord int, redacted bool, timings []M) {
	if r == nil || r.WorkspaceDB == nil || caseDoc == nil || r.Store == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cat, execState := asString(caseDoc["category"]), asString(terminal["execution_state"])
	rec := store.RunCaseRecord{
		RunID: r.Store.RunID(), Ord: ord, CaseID: asString(caseDoc["case_id"]), RequestID: key, Category: cat,
		ExecutionState: execState, TokenSource: asString(terminal["token_source"]), TokenScope: asString(terminal["token_scope"]),
		RawFinishReason: asString(terminal["raw_finish_reason"]), ErrorCategory: asString(terminal["error_category"]),
		ResponseText: asString(terminal["content"]), ReasoningText: asString(terminal["reasoning"]),
		CompletionTokens: optInt64Ptr(terminal, "completion_tokens"), TSendNS: optInt64Ptr(terminal, "t_send_ns"),
		TFirstContentNS: optInt64Ptr(terminal, "t_first_content_ns"), TFirstAnswerNS: optInt64Ptr(terminal, "t_first_answer_ns"),
		TTerminalNS: optInt64Ptr(terminal, "t_terminal_ns"), Redacted: redacted, ScoreDetailJSON: marshalCompactOr(score, "{}"),
		QualityState: cmp.Or(asString(score["quality_state"]), pick(cat == "performance" || cat == "svg", "not_applicable", pick(execState == "failed", "fail", "not_scored"))),
	}
	msDelta := func(a, b *int64) *float64 {
		if a == nil || b == nil || *b < *a {
			return nil
		}
		v := float64(*b-*a) / 1e6
		return &v
	}
	rec.DurationMS, rec.TTFTMS = msDelta(rec.TSendNS, rec.TTerminalNS), msDelta(rec.TSendNS, rec.TFirstContentNS)
	if rec.DurationMS != nil && *rec.DurationMS > 0 && rec.CompletionTokens != nil && *rec.CompletionTokens > 0 {
		tps := float64(*rec.CompletionTokens) / (*rec.DurationMS / 1000.0)
		rec.OutputTPS = &tps
	}
	if rec.QualityState == "pass" || rec.QualityState == "fail" {
		b := rec.QualityState == "pass"
		rec.Passed = &b
	}
	if len(timings) > 0 {
		rec.TimingsJSON = marshalCompactOr(timings, "")
		for _, t := range timings {
			if asBool(t["final"]) {
				if pn := optInt64Ptr(t, "prompt_n"); pn != nil {
					rec.PromptTokens = pn
				}
			}
		}
		if v, ok := asFloat64(asMap(timing.EngineRates(M{"engine_timings": timings, "engine_build_verified": false, "execution_state": execState})["L07"])["value"]); ok && !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
			rec.DecodeTPS = &v
		}
	}
	if bi := asMap(terminal["block_intervals"]); len(bi) > 0 {
		rec.PayloadJSON = marshalCompactOr(M{"block_intervals": bi}, "")
	}
	if err := r.WorkspaceDB.UpsertRunCaseWithTelemetry(bgCtx, rec, r.TelemetryBuffer.drain()); err != nil {
		logRuntimeWarn("runtime_workspace_db_failed", r.Redactor, err, "op", "upsert_run_case", "run_id", rec.RunID, "case_id", rec.CaseID, "request_id", key)
		if r.TelemetryBuffer != nil {
			r.TelemetryBuffer.writeFailed.Store(true)
		}
	}
}

func (tr *trialRun) sealWorkspaceRun(td *analysis.TrialData) {
	if tr.workspaceDB == nil || tr.store == nil {
		return
	}
	runID := tr.store.RunID()
	bgCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if td != nil {
		if _, err := analysis.BackfillTrialToStore(bgCtx, tr.workspaceDB, td, tr.store.Dir(), tr.batchID); err != nil {
			logRuntimeWarn("runtime_workspace_db_failed", tr.redactor, err, "op", "backfill_trial", "run_id", runID, "batch_id", tr.batchID)
		}
	} else {
		telOK := true
		if tr.telBuf != nil {
			rem := tr.telBuf.drain()
			if len(rem) > 0 {
				if err := tr.workspaceDB.AppendRunTelemetry(bgCtx, runID, rem); err != nil {
					logRuntimeWarn("runtime_workspace_db_failed", tr.redactor, err, "op", "append_telemetry", "run_id", runID, "row_count", len(rem))
					telOK = false
				}
			}
			if tr.telBuf.writeFailed.Load() {
				telOK = false
			}
		}
		if _, err := tr.workspaceDB.SealRun(bgCtx, store.RunSealParams{
			RunID: runID, Completeness: "incomplete", StopReason: tr.reason,
			Status: evidence.RunStatus(false, "incomplete", tr.reason, false), FinishedAt: time.Now().UTC().Format(time.RFC3339Nano),
			ScorerVersion: scoring.ScorerVersion, BundleVersion: asString(tr.bundle["version"]),
			TotalCases: int64(len(tr.selected)), SourceMTimeNS: analysis.RunDirSignatureMTime(tr.store.Dir()),
			ConfigSnapshotJSON: marshalCompactOr(tr.cfg, ""), TelemetryIndexed: telOK,
		}); err != nil {
			logRuntimeWarn("runtime_workspace_db_failed", tr.redactor, err, "op", "seal_run", "run_id", runID, "stop_reason", tr.reason)
		}
	}
	if err := store.ReleaseMemoryForModel(bgCtx, tr.workspaceDB.DB()); err != nil {
		logRuntimeWarn("runtime_workspace_db_failed", tr.redactor, err, "op", "release_memory_seal", "run_id", runID)
	}
}
