package reporting

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/store"
)

func TestStudioReportAndStorePreserveMemoryOverride(t *testing.T) {
	tmp := t.TempDir()
	runDir := filepath.Join(tmp, "sealed_mem_override")
	copyDir(t, filepath.Join("testdata", "sealed_run"), runDir)

	manifestPath := filepath.Join(runDir, "manifest.json")
	manifest, err := evidence.ReadJSONObject(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	manifest["memory_override"] = true
	if err := evidence.ValidateManifestDocument(manifest); err != nil {
		t.Fatalf("ValidateManifestDocument rejected memory_override: %v", err)
	}
	updatedManifest, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, updatedManifest, 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := filepath.Join(tmp, "studio-out")
	res, rawStudio, err := WriteStudioReportWithStoreContext(context.Background(), nil, []string{runDir}, outDir)
	if err != nil || res.Report == nil || len(res.Report.Runs) != 1 {
		t.Fatalf("WriteStudioReportWithStoreContext err=%v res=%+v", err, res)
	}
	validateStudioSchema(t, rawStudio)
	if !res.Report.Runs[0].MemoryOverride {
		t.Fatalf("expected StudioRun.MemoryOverride=true, got %+v", res.Report.Runs[0])
	}

	td, err := analysis.ReadTrial(runDir, analysis.ReadTrialOptions{AllowUnsealed: false})
	if err != nil {
		t.Fatalf("ReadTrial: %v", err)
	}
	wdb, err := store.OpenWorkspaceDB(tmp, store.OpenOptions{RootDir: tmp})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	rec, err := analysis.BackfillTrialToStore(context.Background(), wdb, td, runDir, "")
	if err != nil {
		t.Fatalf("BackfillTrialToStore: %v", err)
	}
	if !rec.MemoryOverride {
		t.Fatalf("expected BackfillTrialToStore RunRecord.MemoryOverride=true, got %+v", rec)
	}
	stored, found, err := wdb.GetRun(context.Background(), rec.RunID)
	if err != nil || !found {
		t.Fatalf("GetRun err=%v found=%v", err, found)
	}
	if !stored.MemoryOverride || !strings.Contains(stored.ConfigSnapshotJSON, `"memory_override":true`) {
		t.Fatalf("expected stored run to preserve memory_override, got flag=%v cfg=%s", stored.MemoryOverride, stored.ConfigSnapshotJSON)
	}
}
