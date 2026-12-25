package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestWorkspaceDBLegacyMigrationsV1ToV4(t *testing.T) {
	ctx := context.Background()

	// Seed a genuine minimal v1 workspace.db (including legacy diagnostics table and user sweep/model rows).
	wsV1 := t.TempDir()
	raw, err := Open(filepath.Join(wsV1, WorkspaceDBFileName), OpenOptions{RootDir: wsV1})
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			CREATE TABLE meta_kv (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL);
			CREATE TABLE bundles (bundle_sha256 TEXT PRIMARY KEY, bundle_id TEXT NOT NULL, version TEXT NOT NULL DEFAULT '', case_count INTEGER NOT NULL DEFAULT 0, payload_json TEXT NOT NULL, updated_at TEXT NOT NULL);
			CREATE TABLE runs (run_id TEXT PRIMARY KEY, batch_id TEXT NOT NULL DEFAULT '', run_path TEXT NOT NULL UNIQUE, bundle_id TEXT NOT NULL DEFAULT '', bundle_sha256 TEXT NOT NULL DEFAULT '', model_name TEXT NOT NULL DEFAULT '', model_path TEXT NOT NULL DEFAULT '', engine_name TEXT NOT NULL DEFAULT '', engine_family TEXT NOT NULL DEFAULT '', backend TEXT NOT NULL DEFAULT '', context_size INTEGER NOT NULL DEFAULT 0, reasoning_mode TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT '', completeness TEXT NOT NULL DEFAULT '', sealed INTEGER NOT NULL DEFAULT 0, passed_cases INTEGER NOT NULL DEFAULT 0, valid_cases INTEGER NOT NULL DEFAULT 0, total_cases INTEGER NOT NULL DEFAULT 0, decode_tps REAL, output_tps REAL, prefill_tps REAL, peak_memory_bytes INTEGER, started_at TEXT NOT NULL DEFAULT '', finished_at TEXT NOT NULL DEFAULT '', summary_json TEXT NOT NULL DEFAULT '{}', updated_at TEXT NOT NULL);
			CREATE TABLE run_cases (run_id TEXT NOT NULL, ord INTEGER NOT NULL, case_id TEXT NOT NULL, category TEXT NOT NULL DEFAULT '', execution_state TEXT NOT NULL DEFAULT '', quality_state TEXT NOT NULL DEFAULT '', prompt_tokens INTEGER, completion_tokens INTEGER, ttft_ms REAL, decode_tps REAL, output_tps REAL, duration_ms REAL, payload_json TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (run_id, ord));
			CREATE TABLE run_telemetry (run_id TEXT NOT NULL, seq INTEGER NOT NULL, recorded_at TEXT NOT NULL, cpu_pct REAL, rss_bytes INTEGER, vram_bytes INTEGER, gpu_util_pct REAL, power_watts REAL, payload_json TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (run_id, seq));
			CREATE TABLE reports (report_id TEXT PRIMARY KEY, report_path TEXT NOT NULL UNIQUE, schema_version INTEGER NOT NULL DEFAULT 3, modified_at TEXT NOT NULL, run_count INTEGER NOT NULL DEFAULT 0, summary_json TEXT NOT NULL DEFAULT '{}', updated_at TEXT NOT NULL);
			CREATE TABLE sweeps (sweep_id TEXT PRIMARY KEY, schema_version INTEGER NOT NULL DEFAULT 1, node_id TEXT NOT NULL DEFAULT 'local', state TEXT NOT NULL, mode TEXT NOT NULL DEFAULT '', family TEXT NOT NULL DEFAULT '', bundle TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL, header_json TEXT NOT NULL);
			CREATE TABLE diagnostics (diag_id TEXT PRIMARY KEY, kind TEXT NOT NULL);
			INSERT INTO runs (run_id, run_path, sealed, updated_at) VALUES ('legacy-r1', '/tmp/legacy-r1', 1, '2026-04-01T00:00:00Z');
			INSERT INTO sweeps (sweep_id, state, created_at, updated_at, header_json) VALUES ('legacy-sw', 'done', '2026-04-01T00:00:00Z', '2026-04-01T00:00:00Z', '{}');
			PRAGMA user_version = 1;
		`)
		return err
	}); err != nil {
		_ = raw.Close()
		t.Fatalf("seed v1: %v", err)
	}
	_ = raw.Close()

	wdb, err := OpenWorkspaceDB(wsV1, OpenOptions{RootDir: wsV1})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB migrate v1->v4: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	var ver int
	if err := wdb.DB().Reader.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err != nil || ver != WorkspaceSchemaVersion {
		t.Fatalf("user_version = %d (err=%v), want %d", ver, err, WorkspaceSchemaVersion)
	}
	var diagCnt int
	_ = wdb.DB().Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='diagnostics';`).Scan(&diagCnt)
	if diagCnt != 0 {
		t.Fatalf("expected unused diagnostics table dropped on migration")
	}
	rec, ok, err := wdb.GetRun(ctx, "legacy-r1")
	if err != nil || !ok || !rec.Sealed || rec.TelemetryIndexed {
		t.Fatalf("migrated legacy-r1 unexpected: ok=%v rec=%+v err=%v", ok, rec, err)
	}
	if _, _, ok, err := wdb.GetSweep(ctx, "legacy-sw"); err != nil || !ok {
		t.Fatalf("migrated legacy-sw lost: ok=%v err=%v", ok, err)
	}
	if _, err := wdb.UpsertBundle(ctx, BundleRecord{BundleID: "b", Version: "v1", PayloadJSON: []byte(`{"cases":[]}`)}); err != nil {
		t.Fatalf("UpsertBundle after v1->v4 migration: %v", err)
	}
	if err := wdb.UpsertServiceOwner(ctx, ServiceOwnerRow{ServiceID: PrimaryServiceOwnerID, IsPrimary: true, OwnerJSON: `{"pid":1}`}); err != nil {
		t.Fatalf("UpsertServiceOwner after v1->v4 migration: %v", err)
	}
}

func TestWorkspaceDBCRUDClearArtifactsAndBudget(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ctxLen := int64(32768)
	if err := wdb.UpsertModelMeta(ctx, ModelMetaRow{
		ModelPath: "/models/qwen.gguf", SizeBytes: 4096, MTimeNS: 123456, CacheVersion: 3,
		DisplayName: "Qwen3", Architecture: "qwen3", ContextLength: &ctxLen,
		TensorCount: 42, HasTensorCount: true, MetadataJSON: `{"general.architecture":"qwen3"}`,
	}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertEngineMeta(ctx, EngineMetaRow{
		DirPath: "/engines/llama", StatSig: "sig-1", Family: "llama-cpp", Version: "b9000", Managed: true,
	}, EngineFileRow{FilePath: "/engines/llama/llama-server", RelPath: "llama-server", SizeBytes: 100, MTimeNS: 1, Executable: true}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertServiceOwner(ctx, ServiceOwnerRow{ServiceID: PrimaryServiceOwnerID, IsPrimary: true, OwnerJSON: `{"pid":111}`}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertServiceOwner(ctx, ServiceOwnerRow{ServiceID: "svc-a", OwnerJSON: `{"pid":222}`}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertExclusivity(ctx, ExclusivityRecord{Kind: "run", TargetID: "r1", Status: "exclusive"}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertExclusivity(ctx, ExclusivityRecord{Kind: "run", TargetID: "r2", Status: "external"}); err != nil {
		t.Fatal(err)
	}
	if _, err := wdb.ListExclusivity(ctx, Budget{MaxRows: 1}); !errors.Is(err, ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded, got %v", err)
	}
	if err := wdb.SaveSweep(ctx, SweepRow{SweepID: "sw1", SchemaVersion: 1, NodeID: "local", State: "running", CreatedAt: "2026-12-01T00:00:00Z", HeaderJSON: `{}`},
		[]SweepItemRow{{SweepID: "sw1", ItemIndex: 0, Status: "pending", ItemJSON: `{}`}}); err != nil {
		t.Fatal(err)
	}
	if ok, err := wdb.UpsertSweepItem(ctx, "sw1", "2026-12-01T00:01:00Z", SweepItemRow{SweepID: "sw1", ItemIndex: 0, Status: "done", RunID: "r1", ItemJSON: `{}`}); err != nil || !ok {
		t.Fatalf("UpsertSweepItem = (%v, %v)", ok, err)
	}
	if n, err := wdb.AppendTuningLedgerRows(ctx, []TuningLedgerRow{
		{Source: "sweep", RunID: "sw1", Variant: "#1", EntryJSON: `{}`},
		{Source: "sweep", RunID: "sw1", Variant: "#1", EntryJSON: `{}`},
	}); err != nil || n != 1 {
		t.Fatalf("AppendTuningLedgerRows = (%d, %v), want 1", n, err)
	}
	if err := wdb.UpsertAgentBenchTask(ctx, AgentBenchTaskRow{TaskID: "ab1", State: "done", Stage: "done", AgentID: "dima", ScenarioID: "agent-repo-debug-v1", ContextTier: 204800, RunPath: "/results/ab1", CreatedAt: "2026-12-01T00:00:00Z", TaskJSON: `{"task_id":"ab1"}`}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.SaveAgentBenchResult(ctx, "ab1", `{"read_state":"readable"}`); err != nil {
		t.Fatal(err)
	}
	if gotRes, ok, err := wdb.GetAgentBenchResult(ctx, "ab1"); err != nil || !ok || !strings.Contains(gotRes, "readable") {
		t.Fatalf("GetAgentBenchResult = (%q, %v, %v)", gotRes, ok, err)
	}
	if err := wdb.UpsertBatch(ctx, BatchRecord{BatchID: "b1", BatchPath: "/batches/b1", Status: "done"}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertRun(ctx, RunRecord{RunID: "r1", RunPath: "/results/r1", Status: "done", Sealed: true}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertReport(ctx, ReportRecord{ReportID: "rep1", ReportPath: "/reports/rep1", ModifiedAt: "2026-12-01T00:00:00Z", RunCount: 1, RunIDs: []string{"r1"}}); err != nil {
		t.Fatal(err)
	}

	// Service owner CAS replace & delete.
	if ok, err := wdb.CompareAndReplaceServiceOwner(ctx, "svc-a", func(string) bool { return false }, ServiceOwnerRow{ServiceID: "svc-a", OwnerJSON: `{}`}); err != nil || ok {
		t.Fatalf("CAS replace mismatch = (%v, %v)", ok, err)
	}
	if ok, err := wdb.CompareAndReplaceServiceOwner(ctx, "svc-a", func(cur string) bool { return cur == `{"pid":222}` }, ServiceOwnerRow{ServiceID: "svc-a", OwnerJSON: `{"pid":333}`}); err != nil || !ok {
		t.Fatalf("CAS replace match = (%v, %v)", ok, err)
	}

	// ClearArtifacts wipes transient rows while preserving assets & service_owners.
	if err := wdb.ClearArtifacts(ctx); err != nil {
		t.Fatal(err)
	}
	if excl, _ := wdb.ListExclusivity(ctx, Budget{}); len(excl) != 0 {
		t.Fatalf("exclusivity not cleared")
	}
	if sweeps, _ := wdb.ListSweeps(ctx, Budget{}); len(sweeps) != 0 {
		t.Fatalf("sweeps not cleared")
	}
	if ab, _ := wdb.ListAgentBenchTasks(ctx, Budget{}); len(ab) != 0 {
		t.Fatalf("agent_bench_tasks not cleared")
	}
	if m, ok, err := wdb.GetModelMeta(ctx, "/models/qwen.gguf", 4096, 123456, 3); err != nil || !ok || !m.HasTensorCount || m.TensorCount != 42 {
		t.Fatalf("model metadata lost: ok=%v m=%+v err=%v", ok, m, err)
	}
	if e, ok, err := wdb.GetEngineMeta(ctx, "/engines/llama", "sig-1"); err != nil || !ok || e.Version != "b9000" {
		t.Fatalf("engine metadata lost: ok=%v e=%+v err=%v", ok, e, err)
	}
	if owners, err := wdb.ListServiceOwners(ctx); err != nil || len(owners) != 2 || !owners[0].IsPrimary {
		t.Fatalf("service_owners lost on ClearArtifacts: %+v err=%v", owners, err)
	}
	if ok, err := wdb.CompareAndDeleteServiceOwner(ctx, PrimaryServiceOwnerID, func(cur string) bool { return cur == `{"pid":111}` }); err != nil || !ok {
		t.Fatalf("CAS delete = (%v, %v)", ok, err)
	}
	_ = wdb.Close()

	// Matrix DB standalone via OpenWorkspaceDBAt.
	mxDir := t.TempDir()
	mxDB, err := OpenWorkspaceDBAt(filepath.Join(mxDir, ".node-state", "matrix.db"), OpenOptions{RootDir: mxDir, AllowDeleteFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mxDB.Close() }()
	if err := mxDB.UpsertMatrixRunWithTrials(ctx, MatrixRunRow{MatrixID: "mx1", OutputDir: mxDir, Status: "running"},
		[]MatrixTrialRow{{MatrixID: "mx1", TrialID: "t1", Status: "pending"}, {MatrixID: "mx1", TrialID: "t2", Status: "pending"}}); err != nil {
		t.Fatal(err)
	}
	if err := mxDB.UpsertMatrixTrial(ctx, MatrixTrialRow{MatrixID: "mx1", TrialID: "t1", Status: "done", RunID: "r1"}); err != nil {
		t.Fatal(err)
	}
	if mr, ok, err := mxDB.GetMatrixRunByOutputDir(ctx, mxDir); err != nil || !ok || mr.MatrixID != "mx1" {
		t.Fatalf("GetMatrixRunByOutputDir: ok=%v mr=%+v err=%v", ok, mr, err)
	}
	if trs, err := mxDB.ListMatrixTrials(ctx, "mx1"); err != nil || len(trs) != 2 || trs[0].Status != "done" {
		t.Fatalf("ListMatrixTrials: %+v err=%v", trs, err)
	}
}

func TestBundleDedupAndReportSweepSnapshotReads(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = wdb.Close() }()

	// Bundle validation, SHA dedup, and UpdatedAt preservation.
	payload := []byte(`{"bundle_id":"b1","cases":[]}`)
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])
	if _, err := wdb.UpsertBundle(ctx, BundleRecord{BundleID: "b1"}); err == nil {
		t.Fatal("expected error for empty payload")
	}
	if _, err := wdb.UpsertBundle(ctx, BundleRecord{BundleID: "b1", BundleSHA256: strings.ToUpper(wantSHA), PayloadJSON: payload}); err == nil {
		t.Fatal("expected error for uppercase sha256")
	}
	if _, err := wdb.UpsertBundle(ctx, BundleRecord{BundleID: "b1", BundleSHA256: strings.Repeat("b", 64), PayloadJSON: payload}); err == nil {
		t.Fatal("expected error for mismatched sha256")
	}
	t1 := "2026-04-01T10:00:00Z"
	if sha, err := wdb.UpsertBundle(ctx, BundleRecord{BundleID: "b1", Version: "v1", CaseCount: 1, PayloadJSON: payload, UpdatedAt: t1}); err != nil || sha != wantSHA {
		t.Fatalf("UpsertBundle: sha=%q err=%v", sha, err)
	}
	if _, err := wdb.UpsertBundle(ctx, BundleRecord{BundleSHA256: wantSHA, BundleID: "b1", Version: "v1", CaseCount: 1, PayloadJSON: payload, UpdatedAt: "2026-04-02T10:00:00Z"}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := wdb.GetBundle(ctx, wantSHA); err != nil || !ok || got.UpdatedAt != t1 || string(got.PayloadJSON) != string(payload) {
		t.Fatalf("GetBundle mismatch: ok=%v got=%+v err=%v", ok, got, err)
	}

	// Report RunCount validation, stale payload clearing, and concurrent read snapshot consistency.
	if err := wdb.UpsertReport(ctx, ReportRecord{ReportID: "bad", RunCount: 2, RunIDs: []string{"r1"}}); err == nil {
		t.Fatal("expected error for RunCount mismatch")
	}
	if err := wdb.UpsertReport(ctx, ReportRecord{ReportID: "rep1", ReportPath: "/r/1", ModifiedAt: t1, RunIDs: []string{"v0-r0"}, SummaryJSON: `{"v":0}`, PayloadJSON: []byte(`{"x":1}`)}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertReport(ctx, ReportRecord{ReportID: "rep1", ReportPath: "/r/1", ModifiedAt: t1, RunIDs: []string{"v0-r0"}, SummaryJSON: `{"v":0}`, PayloadJSON: nil}); err != nil {
		t.Fatal(err)
	}
	if got, ok, err := wdb.GetReport(ctx, "rep1"); err != nil || !ok || len(got.PayloadJSON) != 0 || got.PayloadBytes != 0 {
		t.Fatalf("stale report payload not cleared: ok=%v bytes=%d err=%v", ok, got.PayloadBytes, err)
	}

	stop := make(chan struct{})
	errCh := make(chan error, 4)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				if r, ok, err := wdb.GetReportSummary(ctx, "rep1"); err != nil {
					errCh <- err
					return
				} else if ok {
					var h struct{ V int }
					_ = json.Unmarshal([]byte(r.SummaryJSON), &h)
					if r.RunCount != len(r.RunIDs) || (len(r.RunIDs) > 0 && !strings.HasPrefix(r.RunIDs[0], fmt.Sprintf("v%d-", h.V))) {
						errCh <- fmt.Errorf("torn report snapshot: v=%d ids=%v", h.V, r.RunIDs)
						return
					}
				}
			}
		}
	}()
	for v := 1; v <= 12; v++ {
		ids := make([]string, (v%4)+1)
		for i := range ids {
			ids[i] = fmt.Sprintf("v%d-r%d", v, i)
		}
		if err := wdb.UpsertReport(ctx, ReportRecord{
			ReportID: "rep1", ReportPath: "/r/1", ModifiedAt: fmt.Sprintf("2026-04-01T10:%02d:00Z", v),
			SummaryJSON: fmt.Sprintf(`{"v":%d}`, v), RunIDs: ids,
		}); err != nil {
			close(stop)
			wg.Wait()
			t.Fatal(err)
		}
	}
	close(stop)
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}
