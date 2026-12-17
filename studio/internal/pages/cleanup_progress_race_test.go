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

func drainBufferedUIUpdates(t *testing.T, updates <-chan func(), minCount int, quiet time.Duration) {
	t.Helper()
	for i := range minCount {
		select {
		case fn := <-updates:
			fn()
		case <-time.After(3 * time.Second):
			t.Fatalf("timed out waiting for queued update %d/%d", i+1, minCount)
		}
	}
	timer := time.NewTimer(quiet)
	defer timer.Stop()
	for {
		select {
		case fn := <-updates:
			fn()
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timer.Reset(quiet)
		case <-timer.C:
			return
		}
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

func TestCleanWorkspaceArtifactsRestoresProgressWithQueuedUIUpdates(t *testing.T) {
	svc, ws := newInitializedTestWorkspace(t)
	writeTestFile(t, filepath.Join(ws, "candidates", "zh-core-1", "candidate.toml"), []byte("schema_version = 3\n"))

	s := readyState("benchmarks")
	s.ctx = t.Context()
	s.service = svc
	updates := make(chan func(), 32)
	s.updateWindow = func(fn func()) { updates <- fn }

	s.refreshMask(refreshAll)
	drainBufferedUIUpdates(t, updates, 2, 20*time.Millisecond)
	requireDefaultBundlesPresent(t, s.progress)

	refreshDone := make(chan struct{}, 1)
	s.workRefreshHook = func(mask refreshMask) {
		s.refreshMask(mask)
		refreshDone <- struct{}{}
	}

	s.cleanWorkspaceArtifacts()

	// Wait until startWork's refreshMask(refreshAll) has finished while clearCleanedWorkspaceState
	// is still buffered in the UI queue — matching real async win.Update ordering.
	select {
	case <-refreshDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-cleanup refreshMask")
	}

	drainBufferedUIUpdates(t, updates, 4, 80*time.Millisecond)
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

	s := readyState("settings")
	s.ctx = t.Context()
	s.service = svc
	updates := make(chan func(), 32)
	s.updateWindow = func(fn func()) { updates <- fn }

	s.refreshMask(refreshAll)
	drainBufferedUIUpdates(t, updates, 2, 20*time.Millisecond)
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
	s.applySettingsPatch("save-workspace", map[string]json.RawMessage{"workspace_root": rawWS2}, "saved")

	select {
	case <-refreshDone:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for post-settings refreshMask")
	}

	drainBufferedUIUpdates(t, updates, 4, 80*time.Millisecond)
	requireDefaultBundlesPresent(t, s.progress)
	if filepath.Clean(s.progress.Workspace) != filepath.Clean(ws2) {
		t.Fatalf("expected progress workspace %q, got %q", ws2, s.progress.Workspace)
	}
}

func TestStaleRefreshRejectedByConcurrentSettingsBumpRetriesAndRestoresProgress(t *testing.T) {
	svc, _ := newInitializedTestWorkspace(t)

	s := readyState("benchmarks")
	s.ctx = t.Context()
	s.service = svc
	s.progress = nil
	s.hydrating = true
	updates := make(chan func(), 32)
	s.updateWindow = func(fn func()) { updates <- fn }

	s.refreshMask(refreshAll)
	// Simulate a concurrent instant setting toggle bumping settingsEpoch before commitRefreshBatch runs on UI thread.
	s.bumpSettingsEpoch()

	drainBufferedUIUpdates(t, updates, 2, 120*time.Millisecond)
	requireDefaultBundlesPresent(t, s.progress)
	if s.hydrating {
		t.Fatal("expected hydrating to clear once retried refreshAll commits")
	}
}
