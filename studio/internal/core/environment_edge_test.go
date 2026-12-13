package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"inferyard/internal/provisioning"
)

func TestEnvSetupRefusesNonEmptyDirWithoutCreatingSubdirs(t *testing.T) {
	svc, _ := setupEnvTestService(t, false)
	dirtyDir := filepath.Join(t.TempDir(), "existing-project")
	mustWriteFile(t, filepath.Join(dirtyDir, "README.md"), []byte("user project"), 0o644)

	rawWS, _ := json.Marshal(dirtyDir)
	_, apiErr := svc.UpdateSettings(map[string]json.RawMessage{"workspace_root": rawWS})
	mustAPI(t, apiErr)

	st, err := svc.EnsureEnvironment(context.Background())
	if err == nil || err.Code != "conflict" || err.Details["reason"] != "output_exists" || st.Phase != EnvPhaseFailed {
		t.Fatalf("expected conflict/output_exists failure, got st=%+v err=%+v", st, err)
	}
	for _, sub := range []string{"results", "models", "engines"} {
		if _, statErr := os.Stat(filepath.Join(dirtyDir, sub)); !os.IsNotExist(statErr) {
			t.Fatalf("unexpected subdir %q created inside non-empty user dir", sub)
		}
	}
}

func TestEnsureEnvironmentWaitsWithoutCancellingAutoSetup(t *testing.T) {
	svc, _ := setupEnvTestService(t, true)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32
	origInit := initWorkspace
	t.Cleanup(SetTestInitWorkspace(func(ctx context.Context, opts provisioning.InitWorkspaceOptions) (map[string]any, error) {
		calls.Add(1)
		close(started)
		select {
		case <-release:
			return origInit(ctx, opts)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}))

	svc.StartAutoEnvironmentSetup()
	<-started

	shortCtx, cancelShort := context.WithCancel(context.Background())
	cancelShort()
	if _, err := svc.EnsureEnvironment(shortCtx); err == nil || err.Code != "cancelled" {
		t.Fatalf("expected caller cancel to return cancelled, got %+v", err)
	}
	if st := svc.EnvironmentStatus(); st.Phase != EnvPhaseRunning {
		t.Fatalf("caller cancel must not abort background auto setup, got %+v", st)
	}

	doneCh := make(chan EnvironmentState, 1)
	go func() {
		st, err := svc.EnsureEnvironment(context.Background())
		if err != nil {
			t.Errorf("EnsureEnvironment wait failed: %+v", err)
		}
		doneCh <- st
	}()
	close(release)

	got := <-doneCh
	if got.Phase != EnvPhaseReady || calls.Load() != 1 {
		t.Fatalf("expected shared single init to finish ready, phase=%s calls=%d", got.Phase, calls.Load())
	}
}
