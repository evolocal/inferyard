package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
)

func TestWorkspaceDBWave3BBundlesRunsCasesTelemetryReportsBatches(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	// 1. Bundle deduplication + gzip compression.
	bundleRaw := []byte(`{"bundle_id":"zh-smoke","version":"v1","cases":[{"case_id":"c1","category":"qa"}]}`)
	sha1, err := wdb.UpsertBundle(ctx, BundleRecord{
		BundleID:    "zh-smoke",
		Version:     "v1",
		CaseCount:   1,
		PayloadJSON: bundleRaw,
	})
	if err != nil || !IsValidHexSHA256(sha1) {
		t.Fatalf("UpsertBundle 1 failed: sha=%q err=%v", sha1, err)
	}
	sha2, err := wdb.UpsertBundle(ctx, BundleRecord{
		BundleID:    "zh-smoke",
		Version:     "v1",
		CaseCount:   1,
		PayloadJSON: bundleRaw,
	})
	if err != nil || sha2 != sha1 {
		t.Fatalf("UpsertBundle dedup mismatch: sha1=%q sha2=%q err=%v", sha1, sha2, err)
	}
	cnt, err := wdb.CountBundles(ctx)
	if err != nil || cnt != 1 {
		t.Fatalf("expected 1 deduplicated bundle row, got %d (err=%v)", cnt, err)
	}
	gotBundle, ok, err := wdb.GetBundle(ctx, sha1)
	if err != nil || !ok || string(gotBundle.PayloadJSON) != string(bundleRaw) {
		t.Fatalf("GetBundle mismatch: ok=%v payload=%q err=%v", ok, string(gotBundle.PayloadJSON), err)
	}

	// 2. Batch + BeginRun + UpsertRunCaseWithTelemetry + SealRun + deterministic run_digest.
	if err := wdb.UpsertBatch(ctx, BatchRecord{
		BatchID:    "batch-1",
		BatchPath:  filepath.Join(ws, "results", "batch-1"),
		Kind:       "benchmark",
		PlanSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ModelName:  "Qwen3-4B",
		EngineName: "llama-cpp",
		Status:     "running",
	}); err != nil {
		t.Fatalf("UpsertBatch: %v", err)
	}
	gotBatch, found, err := wdb.GetBatch(ctx, "batch-1")
	if err != nil || !found || gotBatch.BatchID != "batch-1" {
		t.Fatalf("GetBatch: found=%v got=%+v err=%v", found, gotBatch, err)
	}

	runPath := filepath.Join(ws, "results", "run-1")
	if err := wdb.BeginRun(ctx, RunRecord{
		RunID:         "run-1",
		BatchID:       "batch-1",
		RunPath:       runPath,
		BundleID:      "zh-smoke",
		BundleVersion: "v1",
		BundleSHA256:  sha1,
		ModelName:     "Qwen3-4B",
		EngineName:    "llama-cpp",
		EngineFamily:  "llama-cpp",
		Backend:       "metal",
		ContextSize:   8192,
		TrialID:       "trial-1",
		PlanSHA256:    "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ExecutionMode: "single",
		TotalCases:    2,
		StartedAt:     "2026-04-01T10:00:00Z",
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}

	passTrue, passFalse := true, false
	ttft1, decode1, dur1 := 12.5, 45.2, 120.0
	tSend1, tEnd1, toks1, rss1 := int64(1000), int64(121000000), int64(64), int64(1<<30)
	if err := wdb.UpsertRunCaseWithTelemetry(ctx, RunCaseRecord{
		RunID:            "run-1",
		Ord:              0,
		CaseID:           "c1",
		RequestID:        "req-1",
		Category:         "qa",
		ExecutionState:   "completed",
		QualityState:     "pass",
		Passed:           &passTrue,
		CompletionTokens: &toks1,
		TTFTMS:           &ttft1,
		DecodeTPS:        &decode1,
		DurationMS:       &dur1,
		TSendNS:          &tSend1,
		TTerminalNS:      &tEnd1,
		RawFinishReason:  "stop",
		ResponseText:     "北京",
		ScoreDetailJSON:  `{"quality_state":"pass"}`,
	}, []RunTelemetryRecord{
		{RunID: "run-1", Seq: 1, Phase: "request", RequestID: "req-1", MetricName: "service_rss", RSSBytes: &rss1, RecordedAt: "2026-04-01T10:00:01Z"},
	}); err != nil {
		t.Fatalf("UpsertRunCaseWithTelemetry 0: %v", err)
	}
	if err := wdb.UpsertRunCaseWithTelemetry(ctx, RunCaseRecord{
		RunID:           "run-1",
		Ord:             1,
		CaseID:          "c2",
		RequestID:       "req-2",
		Category:        "math",
		ExecutionState:  "completed",
		QualityState:    "fail",
		Passed:          &passFalse,
		RawFinishReason: "stop",
		ResponseText:    "wrong",
		ScoreDetailJSON: `{"quality_state":"fail"}`,
	}, nil); err != nil {
		t.Fatalf("UpsertRunCaseWithTelemetry 1: %v", err)
	}

	rate := 0.5
	digest1, err := wdb.SealRun(ctx, RunSealParams{
		RunID:              "run-1",
		Status:             "complete",
		Completeness:       "complete",
		StopReason:         "plan_finished",
		FinishedAt:         "2026-04-01T10:01:00Z",
		ScorerVersion:      "phase2.v3",
		BundleVersion:      "v1",
		PassedCases:        1,
		ValidCases:         2,
		TotalCases:         2,
		PassRate:           &rate,
		DecodeTPS:          &decode1,
		PeakMemoryBytes:    &rss1,
		L05StatsJSON:       `{"p50":18.5}`,
		StartupParamsJSON:  `{"ctx":8192}`,
		EnvSnapshotJSON:    `{"gpu_model":"Apple M3 Max"}`,
		ConfigSnapshotJSON: `{"model":{"display_name":"Qwen3-4B"}}`,
		LimitationsJSON:    `[]`,
		CategoryScoresJSON: `{"qa":{"passed":1,"total":1,"pass_rate":1}}`,
		SummaryJSON:        `{"completeness":"complete"}`,
	})
	if err != nil || !IsValidHexSHA256(digest1) {
		t.Fatalf("SealRun failed: digest=%q err=%v", digest1, err)
	}
	// Deterministic digest check: sealing again or rescoring must yield identical digest over immutable fields.
	gotRun, ok, err := wdb.GetRun(ctx, "run-1")
	if err != nil || !ok || !gotRun.Sealed || gotRun.RunDigest != digest1 {
		t.Fatalf("GetRun after SealRun: ok=%v run=%+v err=%v", ok, gotRun, err)
	}
	gotCases, err := wdb.ListRunCases(ctx, "run-1", Budget{})
	if err != nil || len(gotCases) != 2 {
		t.Fatalf("ListRunCases: len=%d err=%v", len(gotCases), err)
	}
	digestAgain, err := ComputeRunDigest(gotRun, gotCases)
	if err != nil || digestAgain != digest1 {
		t.Fatalf("ComputeRunDigest not deterministic: got %q want %q (err=%v)", digestAgain, digest1, err)
	}
	// Changing mutable scoring output (Passed / QualityState / ScoreDetailJSON) must NOT change ComputeRunDigest.
	mutatedCases := append([]RunCaseRecord(nil), gotCases...)
	mutatedCases[1].Passed = &passTrue
	mutatedCases[1].QualityState = "pass"
	mutatedCases[1].ScoreDetailJSON = `{"quality_state":"pass"}`
	digestAfterScoreMut, err := ComputeRunDigest(gotRun, mutatedCases)
	if err != nil || digestAfterScoreMut != digest1 {
		t.Fatalf("ComputeRunDigest must be independent of rescore fields: got %q want %q", digestAfterScoreMut, digest1)
	}

	tel, err := wdb.ListRunTelemetry(ctx, "run-1", Budget{})
	if err != nil || len(tel) != 1 || tel[0].RSSBytes == nil || *tel[0].RSSBytes != rss1 {
		t.Fatalf("ListRunTelemetry: %+v err=%v", tel, err)
	}

	// 3. ListRuns pagination & Budget.
	if err := wdb.BeginRun(ctx, RunRecord{RunID: "run-2", RunPath: filepath.Join(ws, "results", "run-2"), StartedAt: "2026-04-02T10:00:00Z"}); err != nil {
		t.Fatalf("BeginRun run-2: %v", err)
	}
	page1, err := wdb.ListRuns(ctx, RunListOptions{Limit: 1, Offset: 0})
	if err != nil || len(page1) != 1 || page1[0].RunID != "run-2" {
		t.Fatalf("ListRuns page1: %+v err=%v", page1, err)
	}
	page2, err := wdb.ListRuns(ctx, RunListOptions{Limit: 1, Offset: 1})
	if err != nil || len(page2) != 1 || page2[0].RunID != "run-1" {
		t.Fatalf("ListRuns page2: %+v err=%v", page2, err)
	}

	// 4. Reports: UpsertReport (gzipped payload_gz), ListReportSummaries (no payload_gz), GetReport, DeleteReport.
	bigPayload, _ := json.Marshal(map[string]any{
		"schema_version": 3,
		"kind":           "studio_report.v3",
		"runs":           []map[string]any{{"source": map[string]any{"run_id": "run-1", "path": runPath}}},
	})
	if err := wdb.UpsertReport(ctx, ReportRecord{
		ReportID:      "report-1",
		ReportPath:    filepath.Join(ws, "reports", "report-1"),
		SchemaVersion: 3,
		ModifiedAt:    "2026-04-01T10:02:00Z",
		SummaryJSON:   `{"v":1,"run_ids":["run-1"]}`,
		PayloadJSON:   bigPayload,
		SourceMTimeNS: 12345,
		SourceSize:    int64(len(bigPayload)),
		RunIDs:        []string{"run-1"},
		RunPaths:      []string{runPath},
	}); err != nil {
		t.Fatalf("UpsertReport: %v", err)
	}
	summaries, err := wdb.ListReportSummaries(ctx, Budget{})
	if err != nil || len(summaries) != 1 || summaries[0].ReportID != "report-1" || len(summaries[0].RunIDs) != 1 || summaries[0].RunPaths[0] != runPath {
		t.Fatalf("ListReportSummaries: %+v err=%v", summaries, err)
	}
	fullRep, ok, err := wdb.GetReport(ctx, "report-1")
	if err != nil || !ok || string(fullRep.PayloadJSON) != string(bigPayload) {
		t.Fatalf("GetReport: ok=%v payload=%q err=%v", ok, string(fullRep.PayloadJSON), err)
	}
	if err := wdb.DeleteReport(ctx, "report-1"); err != nil {
		t.Fatalf("DeleteReport: %v", err)
	}
	if _, ok, err := wdb.GetReport(ctx, "report-1"); err != nil || ok {
		t.Fatalf("expected deleted report gone, ok=%v err=%v", ok, err)
	}
}

func TestWorkspaceDBSchemaV1ToV2Migration(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	dbPath := filepath.Join(ws, WorkspaceDBFileName)

	// Bootstrap a v1 workspace.db directly, then reopen via OpenWorkspaceDB to verify v1->v2 upgrade.
	rawDB, err := Open(dbPath, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("Open raw v1 db: %v", err)
	}
	if err := rawDB.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, stmt := range workspaceSchemaV1DDL {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `PRAGMA user_version = 1;`)
		return err
	}); err != nil {
		t.Fatalf("seed v1 schema: %v", err)
	}
	_ = rawDB.Close()

	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB v1->v2 migration failed: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	var uv int
	if err := wdb.DB().Reader.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&uv); err != nil || uv != WorkspaceSchemaVersion {
		t.Fatalf("expected user_version=%d after migration, got %d (err=%v)", WorkspaceSchemaVersion, uv, err)
	}
	// Verify new v2 columns are live and writable.
	if _, err := wdb.UpsertBundle(ctx, BundleRecord{
		BundleID:    "mig-bundle",
		Version:     "v1",
		CaseCount:   0,
		PayloadJSON: []byte(`{"bundle_id":"mig-bundle","cases":[]}`),
	}); err != nil {
		t.Fatalf("UpsertBundle after v1->v2 migration failed: %v", err)
	}
}
