package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/hostlock"
	"inferyard/internal/progress"
	"inferyard/internal/provisioning"
	"inferyard/internal/reporting"
	"inferyard/internal/store"
)

func setupReviewFixtureService(t *testing.T) (*Service, string, string) {
	t.Helper()
	ws := filepath.Join(t.TempDir(), "ws")
	_, err := provisioning.InitWorkspace(context.Background(), provisioning.InitWorkspaceOptions{
		OutDir:  ws,
		Bundles: []string{"zh-smoke"},
	})
	must(t, err)
	runDir := filepath.Join(ws, "results", "cli-run-1")
	copySealedRunFixture(t, runDir)
	s := testService(t)
	s.mu.Lock()
	s.settings.WorkspaceRoot = &ws
	s.mu.Unlock()
	return s, ws, runDir
}

func TestProgressCachedWorkspaceSwitchNoPanicAndDiscardsStale(t *testing.T) {
	s, _, _ := setupReviewFixtureService(t)
	newWS := initTestWorkspaceRoot(t)
	rawNewWS, err := json.Marshal(newWS)
	must(t, err)

	orig := inspectWorkspace
	t.Cleanup(func() { inspectWorkspace = orig })
	inspectWorkspace = func(ctx context.Context, opts progress.InspectOptions) (progress.WorkspaceProgress, error) {
		_, apiErr := s.UpdateSettings(map[string]json.RawMessage{"workspace_root": rawNewWS})
		mustAPI(t, apiErr)
		return orig(ctx, opts)
	}

	resp, apiErr := s.ProgressCached(context.Background())
	if apiErr == nil || apiErr.Code != "cancelled" {
		t.Fatalf("expected cancelled after mid-flight workspace switch, got resp=%+v err=%+v", resp, apiErr)
	}
	s.caches.mu.Lock()
	cached := s.caches.progress
	s.caches.mu.Unlock()
	if cached != nil {
		t.Fatalf("expected stale progress response not to be cached, got %+v", cached)
	}
}

func TestCleanWorkspaceArtifactsBlockedByExternalHostLock(t *testing.T) {
	ctx := context.Background()
	ws := initTestWorkspaceRoot(t)
	lockDir := t.TempDir()
	lockPath := filepath.Join(lockDir, hostlock.LockFileName)
	statePath := filepath.Join(lockDir, hostlock.StateFileName)

	runDir := filepath.Join(ws, "results", "active-run-1")
	mustWriteFile(t, filepath.Join(runDir, "inputs.json"), []byte(`{}`), 0o600)

	s := newRestartableTestService(t, filepath.Join(t.TempDir(), "settings.json"), statePath, ws)
	wdb := s.workspaceDBForWrite()
	if wdb == nil {
		t.Fatal("expected workspace.db opened")
	}
	must(t, wdb.BeginRun(ctx, store.RunRecord{
		RunID:   "active-run-1",
		RunPath: runDir,
		Status:  "running",
	}))

	lk, err := hostlock.Acquire(lockPath, statePath)
	must(t, err)
	released := false
	defer func() {
		if !released {
			_ = lk.Release()
		}
	}()

	if _, apiErr := s.CleanWorkspaceArtifacts(); apiErr == nil || apiErr.Code != "run_active" {
		t.Fatalf("expected run_active while external host lock is held, got %+v", apiErr)
	}
	mustExist(t, runDir)
	rows, err := wdb.ListRuns(ctx, store.RunListOptions{})
	must(t, err)
	if len(rows) != 1 || rows[0].RunID != "active-run-1" {
		t.Fatalf("expected active run row preserved in workspace.db, got %+v", rows)
	}

	must(t, lk.Release())
	released = true

	if _, apiErr := s.CleanWorkspaceArtifacts(); apiErr != nil {
		t.Fatalf("expected cleanup to succeed after external lock released, got %+v", apiErr)
	}
	mustNotExist(t, runDir)
	rowsAfter, err := wdb.ListRuns(ctx, store.RunListOptions{})
	must(t, err)
	if len(rowsAfter) != 0 {
		t.Fatalf("expected workspace.db run rows cleared after lock released, got %+v", rowsAfter)
	}
}

func TestBackfilledRunReportPreservesSampledResourceMetrics(t *testing.T) {
	ctx := context.Background()
	s, _, runDir := setupReviewFixtureService(t)

	diskDoc, err := reporting.BuildStudioReport([]string{runDir})
	must(t, err)

	_, apiErr := s.ProgressCached(ctx)
	mustAPI(t, apiErr)

	rep, apiErr := s.CreateManualReport(CreateReportRequest{RunPaths: []string{runDir}})
	mustAPI(t, apiErr)

	storeRaw, err := os.ReadFile(filepath.Join(rep.Path, "studio.json"))
	must(t, err)
	diskRaw, err := json.Marshal(diskDoc)
	must(t, err)

	extractDash := func(raw []byte) map[string]any {
		var obj map[string]any
		must(t, json.Unmarshal(raw, &obj))
		return obj["runs"].([]any)[0].(map[string]any)["dashboard"].(map[string]any)
	}
	diskDash := extractDash(diskRaw)
	storeDash := extractDash(storeRaw)

	for _, key := range []string{
		"sampled_peak_rss_bytes",
		"sampled_peak_rss_reason",
		"sampled_minimum_available_bytes",
		"minimum_available_reason",
	} {
		if storeDash[key] != diskDash[key] {
			t.Fatalf("dashboard[%q] mismatch: backfilled=%#v disk=%#v", key, storeDash[key], diskDash[key])
		}
	}
	if storeDash["sampled_peak_rss_bytes"] == nil {
		t.Fatalf("expected non-nil sampled_peak_rss_bytes after ProgressCached backfill, got nil (reason=%v)", storeDash["sampled_peak_rss_reason"])
	}
}
