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

	td, err := analysis.ReadTrial(runDir, analysis.ReadTrialOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("ReadTrial: %v", err)
	}
	rec, err := analysis.BackfillTrialToStore(ctx, wdb, td, runDir, "")
	if err != nil {
		t.Fatalf("BackfillTrialToStore: %v", err)
	}
	if err := wdb.DeleteRun(ctx, rec.RunID); err != nil {
		t.Fatalf("DeleteRun: %v", err)
	}
	legacy := rec
	legacy.Sealed = false
	legacy.TelemetryIndexed = false
	if err := wdb.UpsertRun(ctx, legacy); err != nil {
		t.Fatalf("UpsertRun legacy unindexed: %v", err)
	}
	if _, err := wdb.SealRun(ctx, store.RunSealParams{
		RunID: rec.RunID, Status: rec.Status, Completeness: rec.Completeness, StopReason: rec.StopReason,
		PassedCases: rec.PassedCases, ValidCases: rec.ValidCases, TotalCases: rec.TotalCases,
		PassRate: rec.PassRate, DecodeTPS: rec.DecodeTPS, OutputTPS: rec.OutputTPS, PrefillTPS: rec.PrefillTPS,
		LatencyP50MS: rec.LatencyP50MS, LatencyP95MS: rec.LatencyP95MS,
		PeakMemoryBytes: rec.PeakMemoryBytes, PeakGPUMemoryBytes: rec.PeakGPUMemoryBytes,
		FinishedAt: rec.FinishedAt, ScorerVersion: rec.ScorerVersion, BundleVersion: rec.BundleVersion,
		TelemetryIndexed: false, ResumableByEvents: rec.ResumableByEvents,
		EnvSnapshotJSON: rec.EnvSnapshotJSON, ConfigSnapshotJSON: rec.ConfigSnapshotJSON,
		CategoryScoresJSON: rec.CategoryScoresJSON, SVGOutputsJSON: rec.SVGOutputsJSON,
		SourceMTimeNS: rec.SourceMTimeNS, RunDigest: rec.RunDigest,
	}); err != nil {
		t.Fatalf("SealRun legacy unindexed: %v", err)
	}

	if _, err := InspectWorkspace(ctx, InspectOptions{Workspace: ws, WorkspaceDB: wdb}); err != nil {
		t.Fatalf("InspectWorkspace: %v", err)
	}
	healed, found, err := wdb.GetRun(ctx, rec.RunID)
	if err != nil || !found || !healed.TelemetryIndexed {
		t.Fatalf("expected InspectWorkspace to self-heal TelemetryIndexed=true, found=%v rec=%+v err=%v", found, healed, err)
	}

	if err := wdb.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := InspectWorkspace(ctx, InspectOptions{Workspace: ws, WorkspaceDB: wdb}); err == nil || !store.IsClosedError(err) {
		t.Fatalf("expected store closed error on closed WorkspaceDB, got %v", err)
	}
}
