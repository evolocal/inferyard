package runtime

import (
	"cmp"
	"context"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

func marshalCompactOr(v any, fallback string) string {
	if v != nil {
		if raw, err := canonicaljson.MarshalCompact(v); err == nil {
			return string(raw)
		}
	}
	return fallback
}

func canonicalRunDir(runDir string) string {
	if abs, err := filepath.Abs(runDir); err == nil {
		r, rErr := filepath.EvalSymlinks(abs)
		return filepath.Clean(pick(rErr == nil, r, abs))
	}
	return runDir
}

func (tr *trialRun) baseWorkspaceRunRecord(runID, bundleSHA string) store.RunRecord {
	eng, model, gen, cond := asMap(tr.cfg["engine"]), asMap(tr.cfg["model"]), asMap(tr.cfg["generation"]), asMap(tr.cfg["conditions"])
	ctxSize, _ := strictInt64(cond["context_size"])
	startedAt := ""
	if !tr.startedAt.IsZero() {
		startedAt = tr.startedAt.UTC().Format(time.RFC3339Nano)
	}
	cfgSnap := tr.cfg
	if tr.memoryOverride || tr.securityOverride {
		cfgCopy := compactCopyMap(tr.cfg)
		if tr.memoryOverride {
			cfgCopy["memory_override"] = true
		}
		if tr.securityOverride {
			cfgCopy["security_override"] = true
		}
		cfgSnap = cfgCopy
	}
	return store.RunRecord{
		RunID: runID, BatchID: tr.batchID, RunPath: canonicalRunDir(tr.store.Dir()), BundleID: asString(tr.bundle["bundle_id"]),
		BundleVersion: asString(tr.bundle["version"]), BundleSHA256: bundleSHA, ModelName: asString(model["display_name"]),
		ModelPath: asString(model["local_path"]), ServedModel: asString(eng["served_model"]), EngineName: asString(eng["adapter"]),
		EngineFamily: asString(eng["family"]), Backend: asString(eng["backend"]), ContextSize: ctxSize,
		ReasoningMode: strings.TrimSpace(asString(gen["reasoning_mode"])), Kind: tr.effectiveKind(), Relation: cmp.Or(tr.relation, "initial"),
		ParentRunID: tr.parentRunID, TrialID: tr.trialID, PlanSHA256: planDigestOrHash(tr.plan), ExecutionMode: pick(tr.single, "single", "experiment"),
		Diagnostic: tr.diagnostic, MemoryOverride: tr.memoryOverride, ScorerVersion: scoring.ScorerVersion, Status: "running", TotalCases: int64(len(tr.selected)),
		StartedAt: startedAt, ConfigSnapshotJSON: marshalCompactOr(cfgSnap, "{}"),
		PlanTrialsJSON: analysis.MarshalCompactPlanMeta(tr.plan),
	}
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
		bundleSHA = evidence.SHA256Bytes(rawBundle)
	}
	if err := tr.workspaceDB.BeginRun(bgCtx, tr.baseWorkspaceRunRecord(runID, bundleSHA)); err != nil {
		logRuntimeWarn("runtime_workspace_db_failed", tr.redactor, err, "op", "begin_run", "run_id", runID, "batch_id", tr.batchID)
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
		existing, found, err := tr.workspaceDB.GetRun(bgCtx, runID)
		if err != nil {
			logRuntimeWarn("runtime_workspace_db_failed", tr.redactor, err, "op", "get_run", "run_id", runID, "stop_reason", tr.reason)
		} else if !found || !existing.Sealed {
			rec := existing
			if !found {
				rec = tr.baseWorkspaceRunRecord(runID, "")
			}
			rec.RunID = runID
			if rec.RunPath == "" {
				rec.RunPath = canonicalRunDir(tr.store.Dir())
			}
			rec.Completeness = "incomplete"
			rec.StopReason = tr.reason
			rec.Status = evidence.RunStatus(false, "incomplete", tr.reason, false)
			rec.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
			rec.ScorerVersion = cmp.Or(scoring.ScorerVersion, rec.ScorerVersion)
			if bv := asString(tr.bundle["version"]); bv != "" {
				rec.BundleVersion = bv
			}
			rec.TotalCases = int64(len(tr.selected))
			if mt := analysis.RunDirSignatureMTime(tr.store.Dir()); mt > 0 {
				rec.SourceMTimeNS = mt
			}
			if len(tr.cfg) > 0 {
				if cfgJSON := marshalCompactOr(tr.cfg, ""); cfgJSON != "" {
					rec.ConfigSnapshotJSON = cfgJSON
				}
			}
			rec.Sealed = false
			rec.TelemetryIndexed = false
			if err := tr.workspaceDB.UpsertRun(bgCtx, rec); err != nil {
				logRuntimeWarn("runtime_workspace_db_failed", tr.redactor, err, "op", "upsert_unsealed_run", "run_id", runID, "stop_reason", tr.reason)
			}
		}
	}
	if err := store.ReleaseMemoryForModel(bgCtx, tr.workspaceDB.DB()); err != nil {
		logRuntimeWarn("runtime_workspace_db_failed", tr.redactor, err, "op", "release_memory_seal", "run_id", runID)
	}
}
