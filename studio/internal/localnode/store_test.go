package localnode

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"inferyard/internal/supervisor/proctree"
)

func TestStoreMigrationCRUDAndInvariants(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), DefaultDBName)

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`CREATE TABLE services (service_id TEXT PRIMARY KEY, owner_client_id TEXT NOT NULL, owner_kind TEXT NOT NULL, cmd TEXT NOT NULL, args_json TEXT NOT NULL, pid INTEGER NOT NULL, start_ticks INTEGER NOT NULL, retention TEXT NOT NULL CHECK(retention IN ('keep_on_exit', 'stop_with_owner')), state TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);`,
		`CREATE TABLE jobs (job_id TEXT PRIMARY KEY, owner_client_id TEXT NOT NULL, owner_kind TEXT NOT NULL, state TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);`,
		`INSERT INTO services VALUES ('legacy-svc','cli-1','cli','/bin/echo','["hi"]',42,100,'keep_on_exit','running','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z');`,
		`PRAGMA user_version = 1;`,
	} {
		if _, err := rawDB.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	_ = rawDB.Close()

	st, err := OpenStore(dbPath)
	if err != nil {
		t.Fatalf("OpenStore migrate v1->v2 failed: %v", err)
	}
	defer func() { _ = st.Close() }()

	if ok, err := st.IntegrityCheck(ctx); err != nil || ok != "ok" {
		t.Fatalf("IntegrityCheck = (%q, %v)", ok, err)
	}
	leg, found, err := st.GetService(ctx, "legacy-svc")
	if err != nil || !found || leg.PID != 42 || leg.StartTicks != 100 {
		t.Fatalf("legacy row after migration: (%+v, %v, %v)", leg, found, err)
	}

	rec := ServiceRecord{
		ServiceID: "svc-v2", OwnerClientID: "studio-1", OwnerKind: ClientKindStudio,
		Cmd: "/usr/bin/llama-server", Args: []string{"--port", "8080"}, PID: 99, StartTicks: 777,
		Retention: RetentionKeepOnExit, State: ServiceStateStarting,
		Endpoint: "http://127.0.0.1:8080", Model: "qwen.gguf", ServedModel: "launch-model", ContextSize: 8192,
		RequireMLXVLM: true, Engine: "llama-cpp", Port: 8080,
		LogFile: "/tmp/s.log", Workers: []proctree.Identity{{PID: 100, StartTicks: 778}},
		ExtraArgs: []string{"--flash-attn"}, Origin: "studio", CreatedAt: nowRFC3339(), UpdatedAt: nowRFC3339(),
	}
	if err := st.UpsertService(ctx, rec); err != nil {
		t.Fatalf("UpsertService: %v", err)
	}
	got, found, err := st.GetService(ctx, "svc-v2")
	if err != nil || !found || got.Endpoint != rec.Endpoint || got.Port != 8080 || got.ServedModel != "launch-model" || got.ContextSize != 8192 || !got.RequireMLXVLM || !reflect.DeepEqual(got.Workers, rec.Workers) || !reflect.DeepEqual(got.ExtraArgs, rec.ExtraArgs) {
		t.Fatalf("GetService v3 mismatch: %+v", got)
	}
	if upd, err := st.UpdateServiceReadyIfMatch(ctx, "svc-v2", 99, 777, "actual-model", 4096, nowRFC3339()); err != nil || !upd {
		t.Fatalf("UpdateServiceReadyIfMatch failed: (%v, %v)", upd, err)
	}
	if upd, err := st.UpdateServiceReadyIfMatch(ctx, "svc-v2", 99, 777, "late-model", 1024, nowRFC3339()); err != nil || upd {
		t.Fatalf("UpdateServiceReadyIfMatch should not update non-starting row: (%v, %v)", upd, err)
	}
	got, found, err = st.GetService(ctx, "svc-v2")
	if err != nil || !found || got.State != ServiceStateRunning || got.ServedModel != "actual-model" || got.ContextSize != 4096 {
		t.Fatalf("GetService after ready mismatch: %+v", got)
	}

	if upd, err := st.UpdateServiceStateIfMatch(ctx, "svc-v2", 99, 999, ServiceStateStopped, nowRFC3339()); err != nil || upd {
		t.Fatalf("mismatched ticks unexpectedly updated: (%v, %v)", upd, err)
	}
	if upd, err := st.UpdateServiceStateIfMatch(ctx, "svc-v2", 99, 777, ServiceStateExited, nowRFC3339()); err != nil || !upd {
		t.Fatalf("expected transition to exited: (%v, %v)", upd, err)
	}
	if upd, err := st.UpdateServiceStateIfMatch(ctx, "svc-v2", 99, 777, ServiceStateIdentityUnverified, nowRFC3339()); err != nil || upd {
		t.Fatalf("terminal exited must not revert to identity_unverified: (%v, %v)", upd, err)
	}

	now := nowRFC3339()
	if err := st.InsertJob(ctx, JobRecord{"job-1", "studio-1", ClientKindStudio, JobStateQueued, now, now}); err != nil {
		t.Fatal(err)
	}
	if err := st.InsertJob(ctx, JobRecord{"job-1", "studio-1", ClientKindStudio, JobStateQueued, now, now}); !errors.Is(err, ErrJobAlreadyExists) {
		t.Fatalf("expected ErrJobAlreadyExists, got %v", err)
	}
	if err := st.InsertJob(ctx, JobRecord{"job-2", "cli-1", ClientKindCLI, JobStateQueued, now, now}); err != nil {
		t.Fatal(err)
	}
	cancelled, err := st.CancelQueuedJobsByOwner(ctx, "studio-1", nowRFC3339())
	if err != nil || !reflect.DeepEqual(cancelled, []string{"job-1"}) {
		t.Fatalf("CancelQueuedJobsByOwner = (%v, %v)", cancelled, err)
	}
	if _, err := st.CancelJob(ctx, "missing", nowRFC3339()); !errors.Is(err, ErrJobNotFound) {
		t.Fatalf("expected ErrJobNotFound, got %v", err)
	}
	if job2, err := st.CancelJob(ctx, "job-2", nowRFC3339()); err != nil || job2.State != JobStateCancelled {
		t.Fatalf("CancelJob(job-2) = (%+v, %v)", job2, err)
	}
	if jobs, err := st.ListJobs(ctx); err != nil || len(jobs) != 2 {
		t.Fatalf("ListJobs = (%d, %v)", len(jobs), err)
	}
}

func TestStoreMigrationsV1V2V3ToV4AndExitOps(t *testing.T) {
	ctx := context.Background()

	cases := []struct {
		name  string
		stmts []string
		want  ServiceRecord
	}{
		{
			name: "v1_to_v4",
			stmts: []string{
				`CREATE TABLE services (service_id TEXT PRIMARY KEY, owner_client_id TEXT NOT NULL, owner_kind TEXT NOT NULL, cmd TEXT NOT NULL, args_json TEXT NOT NULL, pid INTEGER NOT NULL, start_ticks INTEGER NOT NULL, retention TEXT NOT NULL CHECK(retention IN ('keep_on_exit', 'stop_with_owner')), state TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);`,
				`CREATE TABLE jobs (job_id TEXT PRIMARY KEY, owner_client_id TEXT NOT NULL, owner_kind TEXT NOT NULL, state TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);`,
				`INSERT INTO services VALUES ('svc-v1','cli-1','cli','/bin/echo','["v1"]',11,101,'keep_on_exit','running','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z');`,
				`PRAGMA user_version = 1;`,
			},
			want: ServiceRecord{ServiceID: "svc-v1", PID: 11, StartTicks: 101, State: ServiceStateRunning},
		},
		{
			name: "v2_to_v4",
			stmts: []string{
				`CREATE TABLE services (service_id TEXT PRIMARY KEY, owner_client_id TEXT NOT NULL, owner_kind TEXT NOT NULL, cmd TEXT NOT NULL, args_json TEXT NOT NULL, pid INTEGER NOT NULL, start_ticks INTEGER NOT NULL, retention TEXT NOT NULL CHECK(retention IN ('keep_on_exit', 'stop_with_owner')), state TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, endpoint TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', engine TEXT NOT NULL DEFAULT '', port INTEGER NOT NULL DEFAULT 0, log_file TEXT NOT NULL DEFAULT '', workers_json TEXT NOT NULL DEFAULT '', extra_args_json TEXT NOT NULL DEFAULT '', origin TEXT NOT NULL DEFAULT '');`,
				`CREATE TABLE jobs (job_id TEXT PRIMARY KEY, owner_client_id TEXT NOT NULL, owner_kind TEXT NOT NULL, state TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);`,
				`INSERT INTO services VALUES ('svc-v2','studio-1','studio','/bin/llama','["--port","8080"]',22,202,'keep_on_exit','running','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','http://127.0.0.1:8080','qwen','llama-cpp',8080,'/tmp/a.log','','[]','standalone');`,
				`PRAGMA user_version = 2;`,
			},
			want: ServiceRecord{ServiceID: "svc-v2", PID: 22, StartTicks: 202, State: ServiceStateRunning, Endpoint: "http://127.0.0.1:8080", Port: 8080},
		},
		{
			name: "v3_to_v4",
			stmts: []string{
				`CREATE TABLE services (service_id TEXT PRIMARY KEY, owner_client_id TEXT NOT NULL, owner_kind TEXT NOT NULL, cmd TEXT NOT NULL, args_json TEXT NOT NULL, pid INTEGER NOT NULL, start_ticks INTEGER NOT NULL, retention TEXT NOT NULL CHECK(retention IN ('keep_on_exit', 'stop_with_owner')), state TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, endpoint TEXT NOT NULL DEFAULT '', model TEXT NOT NULL DEFAULT '', engine TEXT NOT NULL DEFAULT '', port INTEGER NOT NULL DEFAULT 0, log_file TEXT NOT NULL DEFAULT '', workers_json TEXT NOT NULL DEFAULT '', extra_args_json TEXT NOT NULL DEFAULT '', origin TEXT NOT NULL DEFAULT '', served_model TEXT NOT NULL DEFAULT '', context_size INTEGER NOT NULL DEFAULT 0, require_mlx_vlm INTEGER NOT NULL DEFAULT 0);`,
				`CREATE TABLE jobs (job_id TEXT PRIMARY KEY, owner_client_id TEXT NOT NULL, owner_kind TEXT NOT NULL, state TEXT NOT NULL, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);`,
				`INSERT INTO services VALUES ('svc-v3','studio-1','studio','/bin/mlx','[]',33,303,'keep_on_exit','starting','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','http://127.0.0.1:8081','qwen-vl','mlx-lm',8081,'/tmp/b.log','','[]','standalone','served-v3',16384,1);`,
				`PRAGMA user_version = 3;`,
			},
			want: ServiceRecord{ServiceID: "svc-v3", PID: 33, StartTicks: 303, State: ServiceStateStarting, Endpoint: "http://127.0.0.1:8081", Port: 8081, ServedModel: "served-v3", ContextSize: 16384, RequireMLXVLM: true},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dbPath := filepath.Join(t.TempDir(), DefaultDBName)
			rawDB, err := sql.Open("sqlite", dbPath)
			if err != nil {
				t.Fatal(err)
			}
			for _, stmt := range tc.stmts {
				if _, err := rawDB.Exec(stmt); err != nil {
					_ = rawDB.Close()
					t.Fatalf("seed %s: %v", tc.name, err)
				}
			}
			_ = rawDB.Close()

			st, err := OpenStore(dbPath)
			if err != nil {
				t.Fatalf("OpenStore(%s): %v", tc.name, err)
			}
			defer func() { _ = st.Close() }()

			if ok, err := st.IntegrityCheck(ctx); err != nil || ok != "ok" {
				t.Fatalf("IntegrityCheck = (%q, %v)", ok, err)
			}
			var ver int
			if err := st.db.Writer.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err != nil || ver != 4 {
				t.Fatalf("user_version = (%d, %v), want 4", ver, err)
			}
			got, found, err := st.GetService(ctx, tc.want.ServiceID)
			if err != nil || !found {
				t.Fatalf("GetService(%s) = (%+v, %v, %v)", tc.want.ServiceID, got, found, err)
			}
			if got.PID != tc.want.PID || got.StartTicks != tc.want.StartTicks || got.State != tc.want.State ||
				got.Endpoint != tc.want.Endpoint || got.Port != tc.want.Port || got.ServedModel != tc.want.ServedModel ||
				got.ContextSize != tc.want.ContextSize || got.RequireMLXVLM != tc.want.RequireMLXVLM ||
				got.ExitCode != nil || got.ExitReason != "" || got.ExitAcked {
				t.Fatalf("migrated record mismatch: got=%+v want=%+v", got, tc.want)
			}
		})
	}

	futureDB := filepath.Join(t.TempDir(), DefaultDBName)
	rawDB, err := sql.Open("sqlite", futureDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.Exec("PRAGMA user_version = 5;"); err != nil {
		t.Fatal(err)
	}
	_ = rawDB.Close()
	if st, err := OpenStore(futureDB); err == nil {
		_ = st.Close()
		t.Fatal("expected error opening schema v5")
	}

	st, err := OpenStore(filepath.Join(t.TempDir(), DefaultDBName))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	now := nowRFC3339()
	if err := st.UpsertService(ctx, ServiceRecord{
		ServiceID: "svc-exit-guard", OwnerClientID: "studio-1", OwnerKind: ClientKindStudio,
		Cmd: "/bin/app", PID: 50, StartTicks: 500, Retention: RetentionKeepOnExit,
		State: ServiceStateRunning, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	code42 := 42
	if upd, err := st.UpdateServiceExitIfMatch(ctx, "svc-exit-guard", 50, 500, ServiceStateExited, &code42, "boom", nowRFC3339()); err != nil || !upd {
		t.Fatalf("UpdateServiceExitIfMatch failed: (%v, %v)", upd, err)
	}
	if acked, err := st.AcknowledgeServiceExit(ctx, "svc-exit-guard", 50, 500); err != nil || !acked {
		t.Fatalf("AcknowledgeServiceExit first call = (%v, %v)", acked, err)
	}
	if acked, err := st.AcknowledgeServiceExit(ctx, "svc-exit-guard", 50, 500); err != nil || acked {
		t.Fatalf("AcknowledgeServiceExit repeat = (%v, %v)", acked, err)
	}
	code9 := 9
	if upd, err := st.UpdateServiceExitIfMatch(ctx, "svc-exit-guard", 50, 500, ServiceStateExited, &code9, "late", nowRFC3339()); err != nil || upd {
		t.Fatalf("late UpdateServiceExitIfMatch must not overwrite exited row: (%v, %v)", upd, err)
	}
	got, _, err := st.GetService(ctx, "svc-exit-guard")
	if err != nil || got.ExitCode == nil || *got.ExitCode != 42 || got.ExitReason != "boom" || !got.ExitAcked {
		t.Fatalf("exited row mutated by late update: %+v err=%v", got, err)
	}
	if del, err := st.DeleteServiceIfState(ctx, "svc-exit-guard", ServiceStateIdentityUnverified); err != nil || del {
		t.Fatalf("DeleteServiceIfState wrong state = (%v, %v)", del, err)
	}
	if del, err := st.DeleteServiceIfState(ctx, "svc-exit-guard", ServiceStateExited); err != nil || !del {
		t.Fatalf("DeleteServiceIfState matching state = (%v, %v)", del, err)
	}
}
