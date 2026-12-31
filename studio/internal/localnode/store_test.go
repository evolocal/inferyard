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
