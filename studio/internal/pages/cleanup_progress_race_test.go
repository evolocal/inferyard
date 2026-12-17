package pages

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func initTestWorkspaceDir(t *testing.T, dir string) {
	t.Helper()
	if _, err := provisioning.InitWorkspace(context.Background(), provisioning.InitWorkspaceOptions{OutDir: dir}); err != nil {
		t.Fatalf("InitWorkspace(%s): %v", dir, err)
	}
}

func newInitializedTestWorkspace(t *testing.T) (*core.Service, string) {
	t.Helper()
	ws := filepath.Join(t.TempDir(), "ws")
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(ws)); err == nil {
		ws = filepath.Join(resolved, filepath.Base(ws))
	}
	initTestWorkspaceDir(t, ws)
	svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &ws})
	return svc, ws
}

func newQueuedRefreshTestState(t *testing.T, page string, svc *core.Service) (*viewState, chan func()) {
	t.Helper()
	s := readyState(page)
	s.ctx = t.Context()
	s.service = svc
	// Suppress host-wide local service port discovery during unit tests so parallel
	// test processes' httptest servers are never probed by syncDiscoveryForReadyCLI.
	s.discovering, s.discoveryLoaded = true, true
	updates := make(chan func(), 32)
	s.updateWindow = func(fn func()) { updates <- fn }
	return s, updates
}

func requireDefaultBundlesPresent(t *testing.T, progress *inferyard.WorkspaceProgress) {
	t.Helper()
	if progress == nil {
		t.Fatal("expected non-nil workspace progress with bundles, got nil")
	}
	found := map[string]bool{}
	for _, b := range progress.Bundles {
		found[b.Bundle] = true
	}
	for _, want := range []string{inferyard.DefaultBundleCore, inferyard.DefaultBundlePelican, inferyard.DefaultBundleOSOps} {
		if !found[want] {
			t.Fatalf("expected bundle %q in progress, got %+v", want, progress.Bundles)
		}
	}
}

func drainExactUIUpdates(t *testing.T, updates <-chan func(), count int) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for i := range count {
		select {
		case fn := <-updates:
			fn()
		case <-deadline:
			t.Fatalf("timed out waiting for queued update %d/%d", i+1, count)
		}
	}
}

func drainUIUpdatesUntil(t *testing.T, updates <-chan func(), timeout time.Duration, done func() bool) {
	t.Helper()
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	for !done() {
		select {
		case fn := <-updates:
			fn()
		case <-deadline.C:
			t.Fatalf("timed out after %v waiting for expected UI state", timeout)
		}
	}
}

func requireNoStaleRetryScheduled(t *testing.T, s *viewState) {
	t.Helper()
	s.staleRetryMu.Lock()
	running, mask := s.staleRetryRunning, s.staleRetryMask
	s.staleRetryMu.Unlock()
	if running || mask != refreshNone {
		t.Fatalf("expected first refresh to commit without stale retry, got running=%v mask=%v", running, mask)
	}
}

func TestCleanWorkspaceArtifactsRestoresProgressWithQueuedUIUpdates(t *testing.T) {
	svc, ws := newInitializedTestWorkspace(t)
	writeTestFile(t, filepath.Join(ws, "candidates", "zh-core-1", "candidate.toml"), []byte("schema_version = 3\n"))

	s, updates := newQueuedRefreshTestState(t, "benchmarks", svc)
	s.refreshMask(refreshAll)
	drainExactUIUpdates(t, updates, 2)
	requireDefaultBundlesPresent(t, s.progress)

	refreshDone := make(chan struct{}, 1)
	s.workRefreshHook = func(mask refreshMask) {
		s.refreshMask(mask)
		refreshDone <- struct{}{}
	}

	epochBefore := s.settingsSequence()
	s.cleanWorkspaceArtifacts()

	// Wait until startWork's refreshMask(refreshAll) has finished while clearCleanedWorkspaceState
	// is still buffered in the UI queue — matching real async win.Update ordering.
	select {
	case <-refreshDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-cleanup refreshMask")
	}

	if got := s.settingsSequence(); got <= epochBefore {
		t.Fatalf("expected settingsEpoch to advance before post-cleanup refreshMask (before=%d, got=%d)", epochBefore, got)
	}

	// Drain only the 4 updates from this single cleanup + refreshMask cycle:
	// clearCleanedWorkspaceState, finishWorkOnTarget, refreshing=true, commitRefreshBatch.
	drainExactUIUpdates(t, updates, 4)
	requireNoStaleRetryScheduled(t, s)
	requireDefaultBundlesPresent(t, s.progress)
	if len(s.checkedBundles()) == 0 {
		t.Fatal("expected default bundle to remain selectable after workspace cleanup")
	}
	if s.refreshFailure != nil {
		t.Fatalf("expected nil refreshFailure after cleanup, got %+v", s.refreshFailure)
	}
}

func TestPersistWorkspaceSettingsRestoresProgressWithQueuedUIUpdates(t *testing.T) {
	svc, _ := newInitializedTestWorkspace(t)
	ws2 := filepath.Join(t.TempDir(), "ws2")
	if resolved, err := filepath.EvalSymlinks(filepath.Dir(ws2)); err == nil {
		ws2 = filepath.Join(resolved, filepath.Base(ws2))
	}
	initTestWorkspaceDir(t, ws2)

	s, updates := newQueuedRefreshTestState(t, "settings", svc)
	s.refreshMask(refreshAll)
	drainExactUIUpdates(t, updates, 2)
	requireDefaultBundlesPresent(t, s.progress)

	refreshDone := make(chan struct{}, 1)
	s.workRefreshHook = func(mask refreshMask) {
		s.refreshMask(mask)
		refreshDone <- struct{}{}
	}

	rawWS2, err := json.Marshal(ws2)
	if err != nil {
		t.Fatal(err)
	}
	epochBefore := s.settingsSequence()
	s.applySettingsPatch("save-workspace", map[string]json.RawMessage{"workspace_root": rawWS2}, "saved")

	select {
	case <-refreshDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-settings refreshMask")
	}

	if got := s.settingsSequence(); got <= epochBefore {
		t.Fatalf("expected settingsEpoch to advance before post-settings refreshMask (before=%d, got=%d)", epochBefore, got)
	}

	// Drain only the 4 updates from this single settings save + refreshMask cycle:
	// syncSavedGroups, finishWorkOnTarget, refreshing=true, commitRefreshBatch.
	drainExactUIUpdates(t, updates, 4)
	requireNoStaleRetryScheduled(t, s)
	requireDefaultBundlesPresent(t, s.progress)
	if filepath.Clean(s.progress.Workspace) != filepath.Clean(ws2) {
		t.Fatalf("expected progress workspace %q, got %q", ws2, s.progress.Workspace)
	}
}

func TestStaleRefreshRejectedByConcurrentSettingsBumpRetriesAndRestoresProgress(t *testing.T) {
	svc, _ := newInitializedTestWorkspace(t)

	s, updates := newQueuedRefreshTestState(t, "benchmarks", svc)
	s.progress = nil
	s.hydrating = true

	s.refreshMask(refreshAll)
	// Simulate a concurrent instant setting toggle bumping settingsEpoch before commitRefreshBatch runs on UI thread.
	s.bumpSettingsEpoch()

	// First 2 updates belong to the stale refresh (refreshing=true, rejected commitRefreshBatch),
	// which schedules a coalesced retry; wait deterministically for the retry commit.
	drainExactUIUpdates(t, updates, 2)
	if s.progress != nil {
		t.Fatal("expected stale batch to be rejected before retry commits")
	}
	drainUIUpdatesUntil(t, updates, 3*time.Second, func() bool {
		return s.progress != nil && !s.hydrating
	})
	requireDefaultBundlesPresent(t, s.progress)
}
