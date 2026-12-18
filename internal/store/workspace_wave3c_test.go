package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
)

func TestWorkspaceDBSchemaV2ToV3MigrationAndServiceOwners(t *testing.T) {
	ctx := context.Background()
	ws := t.TempDir()
	dbPath := filepath.Join(ws, WorkspaceDBFileName)

	// 1. Create a genuine Schema v2 database first.
	raw, err := Open(dbPath, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("Open raw db: %v", err)
	}
	if err := raw.WriteTx(ctx, func(tx *sql.Tx) error {
		for _, stmt := range workspaceSchemaV1DDL {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		for _, stmt := range workspaceSchemaV2DDL {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		_ = raw.Close()
		t.Fatalf("apply v1+v2: %v", err)
	}
	var ver int
	if err := raw.Reader.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err != nil || ver != 2 {
		_ = raw.Close()
		t.Fatalf("expected seeded user_version=2, got %d (err=%v)", ver, err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("close raw v2: %v", err)
	}

	// 2. OpenWorkspaceDB upgrades v2 -> v3 smoothly.
	wdb, err := OpenWorkspaceDB(ws, OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB migrate v2->v3: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	if err := wdb.DB().Reader.QueryRowContext(ctx, "PRAGMA user_version;").Scan(&ver); err != nil || ver != WorkspaceSchemaVersion {
		t.Fatalf("expected user_version=%d, got %d (err=%v)", WorkspaceSchemaVersion, ver, err)
	}

	// 3. Service owners CRUD + CAS replace/delete + preservation across ClearArtifacts.
	primary := ServiceOwnerRow{
		ServiceID: PrimaryServiceOwnerID,
		IsPrimary: true,
		OwnerJSON: `{"pid":111,"start_ticks":222,"log_file":"engine-main.log"}`,
	}
	standalone := ServiceOwnerRow{
		ServiceID: "svc-alpha",
		IsPrimary: false,
		OwnerJSON: `{"service_id":"svc-alpha","pid":333,"start_ticks":444,"log_file":"engine-alpha.log"}`,
	}
	if err := wdb.UpsertServiceOwner(ctx, primary); err != nil {
		t.Fatalf("UpsertServiceOwner(primary): %v", err)
	}
	if err := wdb.UpsertServiceOwner(ctx, standalone); err != nil {
		t.Fatalf("UpsertServiceOwner(standalone): %v", err)
	}
	list, err := wdb.ListServiceOwners(ctx)
	if err != nil || len(list) != 2 || !list[0].IsPrimary || list[0].ServiceID != PrimaryServiceOwnerID || list[1].ServiceID != "svc-alpha" {
		t.Fatalf("ListServiceOwners unexpected: %+v err=%v", list, err)
	}

	// CompareAndReplace rejects mismatch and applies match.
	ok, err := wdb.CompareAndReplaceServiceOwner(ctx, "svc-alpha", func(cur string) bool { return false }, ServiceOwnerRow{
		ServiceID: "svc-alpha", OwnerJSON: `{"pid":999}`,
	})
	if err != nil || ok {
		t.Fatalf("expected CAS replace mismatch=false, got ok=%v err=%v", ok, err)
	}
	ok, err = wdb.CompareAndReplaceServiceOwner(ctx, "svc-alpha", func(cur string) bool { return cur == standalone.OwnerJSON }, ServiceOwnerRow{
		ServiceID: "svc-alpha", OwnerJSON: `{"service_id":"svc-alpha","pid":333,"start_ticks":444,"workers":[{"pid":334,"start_ticks":445}]}`,
	})
	if err != nil || !ok {
		t.Fatalf("expected CAS replace match=true, got ok=%v err=%v", ok, err)
	}

	// ClearArtifacts must preserve service_owners (active services survive cleanup).
	if err := wdb.ClearArtifacts(ctx); err != nil {
		t.Fatalf("ClearArtifacts: %v", err)
	}
	afterClear, err := wdb.ListServiceOwners(ctx)
	if err != nil || len(afterClear) != 2 {
		t.Fatalf("expected service_owners preserved after ClearArtifacts, got %+v err=%v", afterClear, err)
	}

	// CompareAndDelete rejects mismatch, deletes on match.
	ok, err = wdb.CompareAndDeleteServiceOwner(ctx, PrimaryServiceOwnerID, func(cur string) bool { return false })
	if err != nil || ok {
		t.Fatalf("expected CAS delete mismatch=false, got ok=%v err=%v", ok, err)
	}
	ok, err = wdb.CompareAndDeleteServiceOwner(ctx, PrimaryServiceOwnerID, func(cur string) bool { return cur == primary.OwnerJSON })
	if err != nil || !ok {
		t.Fatalf("expected CAS delete match=true, got ok=%v err=%v", ok, err)
	}
	if _, found, err := wdb.GetServiceOwner(ctx, PrimaryServiceOwnerID); err != nil || found {
		t.Fatalf("expected primary owner deleted, found=%v err=%v", found, err)
	}
}

func TestWorkspaceDBMatrixRunsAndSingleRowTrialUpdates(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, ".node-state", "matrix.db")
	wdb, err := OpenWorkspaceDBAt(dbPath, OpenOptions{
		RootDir:             dir,
		AllowDeleteFallback: true,
	})
	if err != nil {
		t.Fatalf("OpenWorkspaceDBAt: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	run := MatrixRunRow{
		MatrixID:    "mx-run-1",
		OutputDir:   dir,
		Status:      "running",
		PlanSHA256:  "abc123",
		PayloadJSON: `{"started_at":"2026-04-01T00:00:00Z"}`,
	}
	trials := []MatrixTrialRow{
		{MatrixID: "mx-run-1", TrialID: "t1", Attempt: 1, Status: "pending", PayloadJSON: `{"trial_id":"t1","status":"pending"}`},
		{MatrixID: "mx-run-1", TrialID: "t2", Attempt: 1, Status: "pending", PayloadJSON: `{"trial_id":"t2","status":"pending"}`},
	}
	if err := wdb.UpsertMatrixRunWithTrials(ctx, run, trials); err != nil {
		t.Fatalf("UpsertMatrixRunWithTrials: %v", err)
	}

	if err := wdb.UpsertMatrixTrial(ctx, MatrixTrialRow{
		MatrixID:    "mx-run-1",
		TrialID:     "t1",
		Attempt:     1,
		Status:      "done",
		RunID:       "r1",
		PayloadJSON: `{"trial_id":"t1","status":"done"}`,
	}); err != nil {
		t.Fatalf("UpsertMatrixTrial: %v", err)
	}

	gotRun, found, err := wdb.GetMatrixRunByOutputDir(ctx, dir)
	if err != nil || !found || gotRun.MatrixID != "mx-run-1" {
		t.Fatalf("GetMatrixRunByOutputDir: found=%v row=%+v err=%v", found, gotRun, err)
	}
	gotTrials, err := wdb.ListMatrixTrials(ctx, "mx-run-1")
	if err != nil || len(gotTrials) != 2 || gotTrials[0].Status != "done" || gotTrials[1].Status != "pending" {
		t.Fatalf("ListMatrixTrials unexpected: %+v err=%v", gotTrials, err)
	}
}
