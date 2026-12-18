package progress

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/provisioning"
	"inferyard/internal/store"
)

func copySealedRunFixtureForProgress(t *testing.T, dst string) {
	t.Helper()
	src := filepath.Join("..", "reporting", "testdata", "sealed_run")
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", src, err)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(src, ent.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dst, ent.Name()), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestInspectWorkspaceSelfHealsLegacyUnindexedTelemetryRowAndHandlesClosedDB(t *testing.T) {
	ctx := context.Background()
	ws := filepath.Join(t.TempDir(), "ws")
	if _, err := provisioning.InitWorkspace(ctx, provisioning.InitWorkspaceOptions{
		OutDir:  ws,
		Bundles: []string{"zh-smoke"},
	}); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}
	runDir := filepath.Join(ws, "results", "sealed-run-1")
	copySealedRunFixtureForProgress(t, runDir)

	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	// Seed a legacy v3-style row (telemetry_indexed=0 and 0 rows in run_telemetry).
	td, err := analysis.ReadTrial(runDir, analysis.ReadTrialOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("ReadTrial: %v", err)
	}
	rec, err := analysis.BackfillTrialToStore(ctx, wdb, td, runDir, "")
	if err != nil {
		t.Fatalf("BackfillTrialToStore: %v", err)
	}
	if _, err := wdb.DB().Writer.ExecContext(ctx, `DELETE FROM run_telemetry WHERE run_id = ?;`, rec.RunID); err != nil {
		t.Fatalf("delete run_telemetry: %v", err)
	}
	if _, err := wdb.DB().Writer.ExecContext(ctx, `UPDATE runs SET telemetry_indexed = 0 WHERE run_id = ?;`, rec.RunID); err != nil {
		t.Fatalf("reset telemetry_indexed: %v", err)
	}

	// InspectWorkspace must detect telemetry_indexed=0 and re-backfill telemetry automatically.
	if _, err := InspectWorkspace(ctx, InspectOptions{Workspace: ws, WorkspaceDB: wdb}); err != nil {
		t.Fatalf("InspectWorkspace: %v", err)
	}
	healed, found, err := wdb.GetRun(ctx, rec.RunID)
	if err != nil || !found || !healed.TelemetryIndexed {
		t.Fatalf("expected InspectWorkspace to self-heal TelemetryIndexed=true, found=%v rec=%+v err=%v", found, healed, err)
	}
	tel, err := wdb.ListRunTelemetry(ctx, rec.RunID, store.Budget{})
	if err != nil || len(tel) != len(td.Samples) {
		t.Fatalf("expected %d self-healed telemetry rows, got %d (err=%v)", len(td.Samples), len(tel), err)
	}

	// Closing WorkspaceDB mid-flight must return a closed error without panicking.
	if err := wdb.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := InspectWorkspace(ctx, InspectOptions{Workspace: ws, WorkspaceDB: wdb}); err == nil || !store.IsClosedError(err) {
		t.Fatalf("expected store closed error on closed WorkspaceDB, got %v", err)
	}
}
