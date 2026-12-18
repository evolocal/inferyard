package localnode

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"

	"inferyard/studio/internal/core/proctree"
	_ "modernc.org/sqlite"
)

func TestStoreSchemaV1ToV2MigrationAndExtendedServiceRecord(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), DefaultDBName)

	// 1. Seed a genuine Schema v1 node.db with a legacy service row.
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open raw sqlite: %v", err)
	}
	v1Stmts := []string{
		`PRAGMA journal_mode=WAL;`,
		`CREATE TABLE services (
			service_id TEXT PRIMARY KEY,
			owner_client_id TEXT NOT NULL,
			owner_kind TEXT NOT NULL,
			cmd TEXT NOT NULL,
			args_json TEXT NOT NULL,
			pid INTEGER NOT NULL,
			start_ticks INTEGER NOT NULL,
			retention TEXT NOT NULL CHECK(retention IN ('keep_on_exit', 'stop_with_owner')),
			state TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`CREATE TABLE jobs (
			job_id TEXT PRIMARY KEY,
			owner_client_id TEXT NOT NULL,
			owner_kind TEXT NOT NULL,
			state TEXT NOT NULL,
			created_at TEXT NOT NULL,
			updated_at TEXT NOT NULL
		);`,
		`INSERT INTO services (
			service_id, owner_client_id, owner_kind, cmd, args_json,
			pid, start_ticks, retention, state, created_at, updated_at
		) VALUES (
			'svc-legacy', 'cli-1', 'cli', '/bin/echo', '["hi"]',
			101, 202, 'keep_on_exit', 'running', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z'
		);`,
		`PRAGMA user_version = 1;`,
	}
	for _, stmt := range v1Stmts {
		if _, err := rawDB.ExecContext(ctx, stmt); err != nil {
			_ = rawDB.Close()
			t.Fatalf("seed v1 (%s): %v", stmt, err)
		}
	}
	if err := rawDB.Close(); err != nil {
		t.Fatalf("close raw v1 db: %v", err)
	}

	// 2. OpenStore migrates v1 -> v2 smoothly and keeps legacy row readable with defaults.
	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore migrate v1->v2: %v", err)
	}
	defer func() { _ = st.Close() }()

	var userVer int
	if err := st.db.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&userVer); err != nil || userVer != 2 {
		t.Fatalf("expected user_version=2 after migration, got %d (err=%v)", userVer, err)
	}
	legacy, found, err := st.GetService(ctx, "svc-legacy")
	if err != nil || !found {
		t.Fatalf("GetService(svc-legacy): found=%v err=%v", found, err)
	}
	if legacy.PID != 101 || legacy.Endpoint != "" || legacy.Port != 0 || len(legacy.Workers) != 0 || len(legacy.ExtraArgs) != 0 || legacy.Origin != "" {
		t.Fatalf("unexpected migrated legacy row: %+v", legacy)
	}

	// 3. Upsert and read back full extended ServiceRecord fields.
	extended := ServiceRecord{
		ServiceID:     "svc-v2",
		OwnerClientID: "studio-1",
		OwnerKind:     ClientKindStudio,
		Cmd:           "/opt/llama-server",
		Args:          []string{"-m", "model.gguf", "--port", "48857"},
		PID:           555,
		StartTicks:    999,
		Retention:     RetentionKeepOnExit,
		State:         ServiceStateRunning,
		Endpoint:      "http://127.0.0.1:48857",
		Model:         "/models/qwen.gguf",
		Engine:        "llama-cpp",
		Port:          48857,
		LogFile:       "engine-svc-v2.log",
		Workers:       []proctree.Identity{{PID: 556, StartTicks: 1001}, {PID: 557, StartTicks: 1002}},
		ExtraArgs:     []string{"--ctx-size", "8192", "--flash-attn", "on"},
		Origin:        "standalone",
		CreatedAt:     "2026-02-01T00:00:00Z",
		UpdatedAt:     "2026-02-01T00:00:01Z",
	}
	if err := st.UpsertService(ctx, extended); err != nil {
		t.Fatalf("UpsertService(svc-v2): %v", err)
	}

	got, found, err := st.GetService(ctx, "svc-v2")
	if err != nil || !found {
		t.Fatalf("GetService(svc-v2): found=%v err=%v", found, err)
	}
	if !reflect.DeepEqual(got, extended) {
		t.Fatalf("extended ServiceRecord mismatch:\ngot:  %+v\nwant: %+v", got, extended)
	}

	list, err := st.ListServices(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListServices: len=%d err=%v", len(list), err)
	}
	if list[0].ServiceID != "svc-legacy" || list[1].ServiceID != "svc-v2" || list[1].Port != 48857 || list[1].Origin != "standalone" {
		t.Fatalf("unexpected ListServices result: %+v", list)
	}
	if integrity, err := st.IntegrityCheck(ctx); err != nil || integrity != "ok" {
		t.Fatalf("IntegrityCheck: %q err=%v", integrity, err)
	}
}
