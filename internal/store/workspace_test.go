package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestWorkspaceDBLegacyMigrationsV1ToV6(t *testing.T) {
	ctx := context.Background()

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
		t.Fatalf("OpenWorkspaceDB migrate v1->v6: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	var ver int
	if err := wdb.DB().Reader.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err != nil || ver != WorkspaceSchemaVersion {
		t.Fatalf("user_version = %d (err=%v), want %d", ver, err, WorkspaceSchemaVersion)
	}
	for _, dropped := range []string{"diagnostics", "run_telemetry", "run_cases", "reports", "bundles"} {
		var cnt int
		_ = wdb.DB().Reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?;`, dropped).Scan(&cnt)
		if cnt != 0 {
			t.Fatalf("expected legacy table %s dropped on migration", dropped)
		}
	}
	rec, ok, err := wdb.GetRun(ctx, "legacy-r1")
	if err != nil || !ok || !rec.Sealed || rec.TelemetryIndexed {
		t.Fatalf("migrated legacy-r1 unexpected: ok=%v rec=%+v err=%v", ok, rec, err)
	}
	if _, _, ok, err := wdb.GetSweep(ctx, "legacy-sw"); err != nil || !ok {
		t.Fatalf("migrated legacy-sw lost: ok=%v err=%v", ok, err)
	}
	if err := wdb.UpsertServiceOwner(ctx, ServiceOwnerRow{ServiceID: PrimaryServiceOwnerID, IsPrimary: true, OwnerJSON: `{"pid":1}`}); err != nil {
		t.Fatalf("UpsertServiceOwner after v1->v6 migration: %v", err)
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
	sharedTpl := strings.Repeat("{% for m in messages %}{{ m.content }}{% endfor %}", 40)
	metaJSON := `{"general.architecture":"qwen3","tokenizer.chat_template":"` + sharedTpl + `"}`
	if err := wdb.UpsertModelMeta(ctx, ModelMetaRow{
		ModelPath: "/models/qwen.gguf", SizeBytes: 4096, MTimeNS: 123456, CacheVersion: 3,
		DisplayName: "Qwen3", Architecture: "qwen3", ContextLength: &ctxLen,
		TensorCount: 42, HasTensorCount: true, MetadataJSON: metaJSON,
	}); err != nil {
		t.Fatal(err)
	}
	if err := wdb.UpsertModelMeta(ctx, ModelMetaRow{
		ModelPath: "/models/qwen2.gguf", SizeBytes: 8192, MTimeNS: 654321, CacheVersion: 3,
		DisplayName: "Qwen3-2", Architecture: "qwen3", MetadataJSON: metaJSON,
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

	if ok, err := wdb.CompareAndReplaceServiceOwner(ctx, "svc-a", func(string) bool { return false }, ServiceOwnerRow{ServiceID: "svc-a", OwnerJSON: `{}`}); err != nil || ok {
		t.Fatalf("CAS replace mismatch = (%v, %v)", ok, err)
	}
	if ok, err := wdb.CompareAndReplaceServiceOwner(ctx, "svc-a", func(cur string) bool { return cur == `{"pid":222}` }, ServiceOwnerRow{ServiceID: "svc-a", OwnerJSON: `{"pid":333}`}); err != nil || !ok {
		t.Fatalf("CAS replace match = (%v, %v)", ok, err)
	}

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
	if m, ok, err := wdb.GetModelMeta(ctx, "/models/qwen.gguf", 4096, 123456, 3); err != nil || !ok || !m.HasTensorCount || m.TensorCount != 42 || !strings.Contains(m.MetadataJSON, sharedTpl) {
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

func TestWorkspaceDBV5ToV6MigrationCompactsTo512BAndPreservesSurvivingState(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	dbPath := filepath.Join(ws, WorkspaceDBFileName)

	raw, err := Open(dbPath, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatal(err)
	}
	sharedTpl := strings.Repeat("{% if message['role'] == 'user' %}{{ message['content'] }}{% endif %}\n", 60)
	bloatedSummary := `{"engine_observation":{"raw":"` + strings.Repeat("x", 32768) + `"}}`
	envJSON := `{"cpu_model":"Apple M3 Max","memory_total_bytes":68719476736,"extra_noise":"` + strings.Repeat("n", 4096) + `"}`
	cfgJSON := `{"model":{"display_name":"Qwen3","artifact_id":"qwen3.gguf","security_override":true},"engine":{"family":"llama-cpp","backend":"metal","unused":"` + strings.Repeat("u", 4096) + `"},"conditions":{"context_size":8192}}`
	bundleSHA := strings.Repeat("a", 64)
	if err := raw.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			CREATE TABLE meta_kv (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL);
			CREATE TABLE bundles (bundle_sha256 TEXT PRIMARY KEY, bundle_id TEXT NOT NULL, version TEXT NOT NULL DEFAULT '', case_count INTEGER NOT NULL DEFAULT 0, payload_json TEXT NOT NULL, payload_gz BLOB, updated_at TEXT NOT NULL);
			CREATE TABLE engines (dir_path TEXT PRIMARY KEY, stat_sig TEXT NOT NULL, family TEXT NOT NULL DEFAULT '', version TEXT NOT NULL DEFAULT '', release_id TEXT NOT NULL DEFAULT '', build_id TEXT NOT NULL DEFAULT '', install_mode TEXT NOT NULL DEFAULT '', source_url TEXT NOT NULL DEFAULT '', installed_at TEXT NOT NULL DEFAULT '', managed INTEGER NOT NULL DEFAULT 0, metadata_json TEXT NOT NULL DEFAULT '{}', updated_at TEXT NOT NULL);
			CREATE TABLE engine_files (file_path TEXT PRIMARY KEY, dir_path TEXT NOT NULL, rel_path TEXT NOT NULL DEFAULT '', size_bytes INTEGER NOT NULL DEFAULT 0, mtime_ns INTEGER NOT NULL DEFAULT 0, sha256 TEXT NOT NULL DEFAULT '', executable INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
			CREATE TABLE models (model_path TEXT PRIMARY KEY, size_bytes INTEGER NOT NULL, mtime_ns INTEGER NOT NULL, cache_version INTEGER NOT NULL DEFAULT 3, format TEXT NOT NULL DEFAULT 'gguf', display_name TEXT NOT NULL DEFAULT '', architecture TEXT NOT NULL DEFAULT '', context_length INTEGER, file_type INTEGER, tensor_count INTEGER, has_tensor_count INTEGER NOT NULL DEFAULT 0, metadata_json TEXT NOT NULL, updated_at TEXT NOT NULL);
			CREATE TABLE runs (run_id TEXT PRIMARY KEY, batch_id TEXT NOT NULL DEFAULT '', run_path TEXT NOT NULL UNIQUE, run_digest TEXT NOT NULL DEFAULT '', bundle_id TEXT NOT NULL DEFAULT '', bundle_version TEXT NOT NULL DEFAULT '', bundle_sha256 TEXT NOT NULL DEFAULT '', model_name TEXT NOT NULL DEFAULT '', model_path TEXT NOT NULL DEFAULT '', served_model TEXT NOT NULL DEFAULT '', engine_name TEXT NOT NULL DEFAULT '', engine_family TEXT NOT NULL DEFAULT '', backend TEXT NOT NULL DEFAULT '', context_size INTEGER NOT NULL DEFAULT 0, reasoning_mode TEXT NOT NULL DEFAULT '', kind TEXT NOT NULL DEFAULT 'run', relation TEXT NOT NULL DEFAULT '', parent_run_id TEXT NOT NULL DEFAULT '', trial_id TEXT NOT NULL DEFAULT '', plan_sha256 TEXT NOT NULL DEFAULT '', execution_mode TEXT NOT NULL DEFAULT '', diagnostic INTEGER NOT NULL DEFAULT 0, scorer_version TEXT NOT NULL DEFAULT '', status TEXT NOT NULL DEFAULT '', completeness TEXT NOT NULL DEFAULT '', stop_reason TEXT NOT NULL DEFAULT '', sealed INTEGER NOT NULL DEFAULT 0, telemetry_indexed INTEGER NOT NULL DEFAULT 0, resumable_by_events INTEGER NOT NULL DEFAULT 0, is_agent_bench INTEGER NOT NULL DEFAULT 0, agent_id TEXT NOT NULL DEFAULT '', agent_metrics_json TEXT NOT NULL DEFAULT '{}', passed_cases INTEGER NOT NULL DEFAULT 0, valid_cases INTEGER NOT NULL DEFAULT 0, total_cases INTEGER NOT NULL DEFAULT 0, pass_rate REAL, decode_tps REAL, output_tps REAL, prefill_tps REAL, latency_p50_ms REAL, latency_p95_ms REAL, peak_memory_bytes INTEGER, peak_gpu_memory_bytes INTEGER, started_at TEXT NOT NULL DEFAULT '', finished_at TEXT NOT NULL DEFAULT '', l05_stats_json TEXT NOT NULL DEFAULT '{}', startup_params_json TEXT NOT NULL DEFAULT '{}', env_snapshot_json TEXT NOT NULL DEFAULT '{}', config_snapshot_json TEXT NOT NULL DEFAULT '{}', limitations_json TEXT NOT NULL DEFAULT '[]', category_scores_json TEXT NOT NULL DEFAULT '{}', plan_trials_json TEXT NOT NULL DEFAULT '[]', summary_json TEXT NOT NULL DEFAULT '{}', source_mtime_ns INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
			CREATE TABLE run_cases (run_id TEXT NOT NULL, ord INTEGER NOT NULL, case_id TEXT NOT NULL, category TEXT NOT NULL DEFAULT '', response_text TEXT NOT NULL DEFAULT '', reasoning_text TEXT NOT NULL DEFAULT '', score_detail_json TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (run_id, ord));
			CREATE TABLE run_telemetry (run_id TEXT NOT NULL, seq INTEGER NOT NULL, recorded_at TEXT NOT NULL, payload_json TEXT NOT NULL DEFAULT '{}', PRIMARY KEY (run_id, seq));
			CREATE TABLE reports (report_id TEXT PRIMARY KEY, report_path TEXT NOT NULL UNIQUE, schema_version INTEGER NOT NULL DEFAULT 3, modified_at TEXT NOT NULL, run_count INTEGER NOT NULL DEFAULT 0, summary_json TEXT NOT NULL DEFAULT '{}', payload_gz BLOB, payload_bytes INTEGER NOT NULL DEFAULT 0, source_mtime_ns INTEGER NOT NULL DEFAULT 0, source_size INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
			CREATE TABLE report_runs (report_id TEXT NOT NULL, ord INTEGER NOT NULL, run_id TEXT NOT NULL, run_path TEXT NOT NULL DEFAULT '', PRIMARY KEY (report_id, ord));
			CREATE TABLE sweeps (sweep_id TEXT PRIMARY KEY, schema_version INTEGER NOT NULL DEFAULT 1, node_id TEXT NOT NULL DEFAULT 'local', state TEXT NOT NULL, mode TEXT NOT NULL DEFAULT '', family TEXT NOT NULL DEFAULT '', bundle TEXT NOT NULL DEFAULT '', created_at TEXT NOT NULL, updated_at TEXT NOT NULL, header_json TEXT NOT NULL);
			CREATE TABLE sweep_items (sweep_id TEXT NOT NULL, item_index INTEGER NOT NULL, round INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL, run_id TEXT NOT NULL DEFAULT '', item_json TEXT NOT NULL, updated_at TEXT NOT NULL, PRIMARY KEY (sweep_id, item_index));
			CREATE TABLE tuning_ledger (source TEXT NOT NULL, run_id TEXT NOT NULL, variant TEXT NOT NULL, recorded_at TEXT NOT NULL DEFAULT '', engine TEXT NOT NULL DEFAULT '', family TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', verdict TEXT NOT NULL DEFAULT '', entry_json TEXT NOT NULL, PRIMARY KEY (source, run_id, variant));
			CREATE TABLE exclusivity_records (kind TEXT NOT NULL, target_id TEXT NOT NULL, status TEXT NOT NULL, details_json TEXT NOT NULL DEFAULT '', updated_at TEXT NOT NULL, PRIMARY KEY (kind, target_id));
			CREATE TABLE service_owners (service_id TEXT PRIMARY KEY, is_primary INTEGER NOT NULL DEFAULT 0, owner_json TEXT NOT NULL, updated_at TEXT NOT NULL);
		`)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO bundles (bundle_sha256, bundle_id, version, payload_json, updated_at) VALUES (?, 'zh-svg-pelican', '1.0.0', ?, '2026-12-29T00:00:00Z');`, bundleSHA, strings.Repeat("b", 16384)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO runs (run_id, run_path, bundle_id, bundle_sha256, sealed, telemetry_indexed, env_snapshot_json, config_snapshot_json, summary_json, updated_at) VALUES ('r-svg', '/tmp/r-svg', 'zh-svg-pelican', ?, 1, 1, ?, ?, ?, '2026-12-29T00:00:00Z');`, bundleSHA, envJSON, cfgJSON, bloatedSummary); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO runs (run_id, run_path, sealed, telemetry_indexed, is_agent_bench, summary_json, updated_at) VALUES ('r-agent', '/tmp/r-agent', 1, 1, 1, '{"agent_id":"dima","custom":true}', '2026-12-29T00:00:00Z');`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO run_cases (run_id, ord, case_id, category, response_text, reasoning_text) VALUES ('r-svg', 0, 'svg-01', 'svg', '<svg><circle/></svg>', ?), ('r-svg', 1, 'math-01', 'math', '42', ?);`, strings.Repeat("r", 32768), strings.Repeat("q", 32768)); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO reports (report_id, report_path, modified_at, payload_gz, updated_at) VALUES ('rep-legacy', '/tmp/rep', '2026-12-29T00:00:00Z', ?, '2026-12-29T00:00:00Z');`, []byte(strings.Repeat("R", 65536))); err != nil {
			return err
		}
		pad := `{"metric_name":"temperature","pad":"` + strings.Repeat("z", 700) + `"}`
		for seq := 1; seq <= 400; seq++ {
			if _, err := tx.ExecContext(ctx, `INSERT INTO run_telemetry (run_id, seq, recorded_at, payload_json) VALUES ('r-svg', ?, '2026-12-29T00:00:06Z', ?);`, seq, pad); err != nil {
				return err
			}
		}
		modelMeta := `{"general.architecture":"qwen3","tokenizer.chat_template":` + `"` + strings.ReplaceAll(sharedTpl, "\n", `\n`) + `"}`
		for _, mp := range []string{"/models/m1.gguf", "/models/m2.gguf"} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO models (model_path, size_bytes, mtime_ns, cache_version, metadata_json, updated_at) VALUES (?, 100, 200, 3, ?, '2026-12-29T00:00:00Z');`, mp, modelMeta); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO sweeps (sweep_id, state, created_at, updated_at, header_json) VALUES ('sw-v5', 'done', '2026-12-29T00:00:00Z', '2026-12-29T00:00:00Z', '{"id":"sw-v5"}');`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO sweep_items (sweep_id, item_index, round, status, run_id, item_json, updated_at) VALUES ('sw-v5', 0, 1, 'done', 'r-svg', '{"index":0}', '2026-12-29T00:00:00Z');`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO tuning_ledger (source, run_id, variant, entry_json) VALUES ('sweep', 'sw-v5', '#1', '{"v":1}');`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO exclusivity_records (kind, target_id, status, updated_at) VALUES ('run', 'r-svg', 'exclusive', '2026-12-29T00:00:00Z');`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO service_owners (service_id, is_primary, owner_json, updated_at) VALUES ('__primary__', 1, '{"pid":9}', '2026-12-29T00:00:00Z');`); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `PRAGMA user_version = 5;`)
		return err
	}); err != nil {
		_ = raw.Close()
		t.Fatalf("seed v5: %v", err)
	}
	_ = raw.Close()

	beforeInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}

	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB v5->v6: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	afterInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Size() >= beforeInfo.Size()/10 {
		t.Fatalf("expected v5->v6 compaction >=10x: before=%d after=%d", beforeInfo.Size(), afterInfo.Size())
	}

	var pageSize, autoVac int
	_ = wdb.DB().Reader.QueryRowContext(ctx, "PRAGMA page_size;").Scan(&pageSize)
	_ = wdb.DB().Reader.QueryRowContext(ctx, "PRAGMA auto_vacuum;").Scan(&autoVac)
	if pageSize != workspacePageSize || autoVac != 2 {
		t.Fatalf("expected page_size=%d auto_vacuum=2, got page_size=%d auto_vacuum=%d", workspacePageSize, pageSize, autoVac)
	}
	if err := wdb.DB().IntegrityCheck(ctx); err != nil {
		t.Fatalf("IntegrityCheck: %v", err)
	}

	rec, ok, err := wdb.GetRun(ctx, "r-svg")
	if err != nil || !ok {
		t.Fatalf("GetRun(r-svg): ok=%v err=%v", ok, err)
	}
	if rec.BundleVersion != "1.0.0" || !strings.Contains(rec.SVGOutputsJSON, "<svg><circle/></svg>") {
		t.Fatalf("migrated r-svg missing bundle version or SVG output: %+v", rec)
	}
	if !strings.Contains(rec.ConfigSnapshotJSON, `"security_override":true`) || strings.Contains(rec.ConfigSnapshotJSON, "unused") {
		t.Fatalf("config_snapshot_json compaction mismatch: %s", rec.ConfigSnapshotJSON)
	}
	if !strings.Contains(rec.EnvSnapshotJSON, `"Apple M3 Max"`) || strings.Contains(rec.EnvSnapshotJSON, "extra_noise") {
		t.Fatalf("env_snapshot_json compaction mismatch: %s", rec.EnvSnapshotJSON)
	}
	if rec.SummaryJSON != "{}" {
		t.Fatalf("expected non-agent summary_json cleared, got %s", rec.SummaryJSON)
	}
	agentRec, okAgent, err := wdb.GetRun(ctx, "r-agent")
	if err != nil || !okAgent || !strings.Contains(agentRec.SummaryJSON, `"agent_id":"dima"`) {
		t.Fatalf("agent run summary must remain intact: ok=%v rec=%+v err=%v", okAgent, agentRec, err)
	}
	if m1, ok, err := wdb.GetModelMeta(ctx, "/models/m1.gguf", 100, 200, 3); err != nil || !ok || !strings.Contains(m1.MetadataJSON, `message['role']`) {
		t.Fatalf("migrated model m1 chat_template lost: ok=%v m=%+v err=%v", ok, m1, err)
	}
	if _, items, ok, err := wdb.GetSweep(ctx, "sw-v5"); err != nil || !ok || len(items) != 1 || items[0].RunID != "r-svg" {
		t.Fatalf("migrated sweep lost: ok=%v items=%+v err=%v", ok, items, err)
	}
	if ledger, err := wdb.ListTuningLedgerRows(ctx, Budget{}); err != nil || len(ledger) != 1 {
		t.Fatalf("migrated tuning_ledger lost: %+v err=%v", ledger, err)
	}
	if excl, err := wdb.GetExclusivityStatuses(ctx, "run", []string{"r-svg"}); err != nil || excl["r-svg"] != "exclusive" {
		t.Fatalf("migrated exclusivity lost: %+v err=%v", excl, err)
	}
	if owners, err := wdb.ListServiceOwners(ctx); err != nil || len(owners) != 1 || !owners[0].IsPrimary {
		t.Fatalf("migrated service_owners lost: %+v err=%v", owners, err)
	}
}

func TestWorkspaceDBConcurrentMigrationCompletes512BCompactionOnExclusiveReopen(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	dbPath := filepath.Join(ws, WorkspaceDBFileName)

	raw, err := Open(dbPath, OpenOptions{RootDir: ws, AllowDeleteFallback: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := raw.WriteTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			CREATE TABLE meta_kv (key TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL);
			CREATE TABLE runs (run_id TEXT PRIMARY KEY, run_path TEXT NOT NULL UNIQUE, sealed INTEGER NOT NULL DEFAULT 0, updated_at TEXT NOT NULL);
			INSERT INTO meta_kv (key, value, updated_at) VALUES ('k', 'v', '2026-12-29T00:00:00Z');
			PRAGMA user_version = 5;
		`)
		return err
	}); err != nil {
		_ = raw.Close()
		t.Fatal(err)
	}
	_ = raw.Close()

	peer, err := Open(dbPath, OpenOptions{RootDir: ws, AllowDeleteFallback: true, BusyTimeoutMS: 200})
	if err != nil {
		t.Fatal(err)
	}
	wdb1, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, AllowDeleteFallback: true, BusyTimeoutMS: 200})
	if err != nil {
		_ = peer.Close()
		t.Fatalf("concurrent OpenWorkspaceDB: %v", err)
	}
	_ = wdb1.Close()
	_ = peer.Close()

	wdb2, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws, AllowDeleteFallback: true})
	if err != nil {
		t.Fatalf("exclusive reopen OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb2.Close() }()

	var page, ver, av int
	var mode string
	if err := wdb2.DB().Reader.QueryRowContext(ctx, `SELECT page_size, user_version, auto_vacuum, journal_mode FROM pragma_page_size, pragma_user_version, pragma_auto_vacuum, pragma_journal_mode;`).Scan(&page, &ver, &av, &mode); err != nil {
		t.Fatal(err)
	}
	if ver != WorkspaceSchemaVersion || page != workspacePageSize || av != 2 || mode != "wal" {
		t.Fatalf("exclusive reopen pragmas: ver=%d page=%d av=%d mode=%s", ver, page, av, mode)
	}
	if v, ok, err := wdb2.GetMeta(ctx, "k"); err != nil || !ok || v != "v" {
		t.Fatalf("meta lost after compaction: v=%q ok=%v err=%v", v, ok, err)
	}
}
