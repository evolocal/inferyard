package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/provisioning"
)

func copySealedRunFixture(t *testing.T, dst string) {
	t.Helper()
	src := "../../../internal/reporting/testdata/sealed_run"
	entries, err := os.ReadDir(src)
	must(t, err)
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		raw, rErr := os.ReadFile(filepath.Join(src, ent.Name()))
		must(t, rErr)
		mustWriteFile(t, filepath.Join(dst, ent.Name()), raw, 0o600)
	}
}

func copySealedRunFixtureWithID(t *testing.T, dst, runID string) {
	t.Helper()
	copySealedRunFixture(t, dst)
	var manifest map[string]any
	mPath := filepath.Join(dst, "manifest.json")
	mRaw, err := os.ReadFile(mPath)
	must(t, err)
	must(t, json.Unmarshal(mRaw, &manifest))
	files, _ := manifest["files"].(map[string]any)
	for name, entry := range files {
		p := filepath.Join(dst, name)
		raw, rErr := os.ReadFile(p)
		must(t, rErr)
		updated := bytes.ReplaceAll(raw, []byte(`"sealed_run"`), []byte(`"`+runID+`"`))
		if !bytes.Equal(updated, raw) {
			mustWriteFile(t, p, updated, 0o600)
			sum := sha256.Sum256(updated)
			if em, ok := entry.(map[string]any); ok {
				em["bytes"] = len(updated)
				em["sha256"] = hex.EncodeToString(sum[:])
			}
		}
	}
	manifest["run_id"] = runID
	out, err := json.Marshal(manifest)
	must(t, err)
	mustWriteFile(t, mPath, out, 0o600)
}

func TestStudioWave3BWorkspaceDBFastPathAndLazyBackfill(t *testing.T) {
	ctx := context.Background()
	s := testService(t)

	// 1. Initialize a real workspace so workspace.db is active for read & write paths.
	ws := filepath.Join(t.TempDir(), "ws")
	if _, err := provisioning.InitWorkspace(ctx, provisioning.InitWorkspaceOptions{
		OutDir:  ws,
		Bundles: []string{"zh-smoke"},
	}); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}
	s.settings.WorkspaceRoot = &ws

	// 2. Drop an external CLI sealed run on disk -> first History() + ProgressCached() lazily backfills workspace.db.
	runDir := filepath.Join(ws, "results", "cli-run-1")
	copySealedRunFixture(t, runDir)

	// Index the full run via analysis.BackfillTrialToStore (simulating a runtime-written run or post-Progress backfill).
	wdb := s.workspaceDBForWrite()
	if wdb == nil {
		t.Fatal("expected workspace.db opened")
	}
	td, err := analysis.ReadTrial(runDir, analysis.ReadTrialOptions{AllowUnsealed: true})
	must(t, err)
	if _, err := analysis.BackfillTrialToStore(ctx, wdb, td, runDir, ""); err != nil {
		t.Fatalf("BackfillTrialToStore: %v", err)
	}

	// 3. Corrupt events.jsonl[.gz] while preserving exact mtime so any disk decompression would fail immediately.
	for _, evName := range []string{"events.jsonl", "events.jsonl.gz"} {
		p := filepath.Join(runDir, evName)
		if info, statErr := os.Lstat(p); statErr == nil && info.Mode().IsRegular() {
			origMTime := info.ModTime()
			mustWriteFile(t, p, []byte("CORRUPT_NOT_GZIP_OR_JSONL"), 0o600)
			if err := os.Chtimes(p, origMTime, origMTime); err != nil {
				t.Fatalf("Chtimes %s: %v", p, err)
			}
		}
	}

	// Clear all in-memory caches to simulate a completely cold Studio startup!
	s.caches.clearAll()

	// 4. History() must succeed with 0 decompression by hitting workspace.db.
	hist, apiErr := s.History()
	mustAPI(t, apiErr)
	if len(hist.StandaloneRuns) != 1 || hist.StandaloneRuns[0].RunId != "sealed_run" {
		t.Fatalf("History DB fast path unexpected: %+v", hist.StandaloneRuns)
	}

	// 5. CreateReport() must build directly from workspace.db (0 decompression!) and save into workspace.db `reports`.
	rep, apiErr := s.CreateReport(CreateReportRequest{RunPaths: []string{runDir}})
	mustAPI(t, apiErr)
	if rep.ReportId == "" || len(rep.RunIds) != 1 || rep.RunIds[0] != "sealed_run" {
		t.Fatalf("CreateReport DB fast path unexpected: %+v", rep)
	}

	// 6. Corrupt disk studio.json while preserving (size, mtime) to prove Reports() & ReadReport() hit workspace.db!
	studioPath := filepath.Join(rep.Path, "studio.json")
	origInfo, err := os.Stat(studioPath)
	must(t, err)
	garbage := make([]byte, origInfo.Size())
	for i := range garbage {
		garbage[i] = 'X'
	}
	mustWriteFile(t, studioPath, garbage, 0o600)
	must(t, os.Chtimes(studioPath, origInfo.ModTime(), origInfo.ModTime()))

	s.caches.clearAll()

	// Reports() / AllReports() hit workspace.db summary_json directly (0 disk studio.json reads, 0 payload_gz reads).
	_, reps, apiErr := s.Reports()
	mustAPI(t, apiErr)
	if len(reps) != 1 || reps[0].Unreadable || reps[0].ReportId != rep.ReportId {
		t.Fatalf("Reports() DB fast path failed: %+v", reps)
	}
	allReps, apiErr := s.AllReports()
	mustAPI(t, apiErr)
	if len(allReps) != 1 || allReps[0].ReportId != rep.ReportId {
		t.Fatalf("AllReports() DB fast path failed: %+v", allReps)
	}

	// ReadReport() / ReportIndex() decompresses single payload_gz on demand from workspace.db without reading corrupt disk file.
	loadedRep, apiErr := s.ReadReport(rep.ReportId)
	mustAPI(t, apiErr)
	if loadedRep == nil || len(loadedRep.Runs) != 1 || loadedRep.Runs[0].Source.RunID != "sealed_run" {
		t.Fatalf("ReadReport() DB on-demand payload load failed: %+v", loadedRep)
	}

	// ProgressCached() must succeed without decompressing corrupted events.jsonl[.gz] or reading corrupted studio.json!
	s.caches.clearAll()
	progResp, apiErr := s.ProgressCached(ctx)
	mustAPI(t, apiErr)
	if progResp.Progress == nil || len(progResp.Progress.Bundles) == 0 {
		t.Fatalf("ProgressCached() DB fast path unexpected: %+v", progResp)
	}

	// 7. Lazy backfill of a brand-new external CLI run and legacy disk report added after cold start.
	extRunDir := filepath.Join(ws, "results", "cli-run-external")
	copySealedRunFixtureWithID(t, extRunDir, "cli_run_external")
	// Bump mtime slightly to ensure fresh stat signature.
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(filepath.Join(extRunDir, "inputs.json"), future, future)

	s.caches.clearAll()
	hist2, apiErr := s.History()
	mustAPI(t, apiErr)
	if len(hist2.StandaloneRuns) != 2 {
		t.Fatalf("expected external CLI run discovered by History(), got %d runs", len(hist2.StandaloneRuns))
	}
	canonExt, err := canonical(extRunDir)
	must(t, err)
	if _, found, qErr := wdb.GetRunByPath(ctx, canonExt); qErr != nil || !found {
		t.Fatalf("expected external CLI run lazily backfilled into workspace.db, found=%v err=%v", found, qErr)
	}

	// Legacy disk report created outside Studio must be discovered and lazily imported into workspace.db.
	legacyDir := filepath.Join(ws, "reports", "legacy-report-1")
	dbRep, found, err := wdb.GetReport(ctx, rep.ReportId)
	must(t, err)
	if !found || len(dbRep.PayloadJSON) == 0 {
		t.Fatalf("expected report payload in workspace.db")
	}
	mustWriteFile(t, filepath.Join(legacyDir, "studio.json"), dbRep.PayloadJSON, 0o600)

	s.caches.clearAll()
	_, reps2, apiErr := s.Reports()
	mustAPI(t, apiErr)
	if len(reps2) != 2 {
		t.Fatalf("expected legacy disk report discovered by Reports(), got %d", len(reps2))
	}
	if _, found, qErr := wdb.GetReportSummary(ctx, "legacy-report-1"); qErr != nil || !found {
		t.Fatalf("expected legacy disk report lazily imported into workspace.db, found=%v err=%v", found, qErr)
	}
}
