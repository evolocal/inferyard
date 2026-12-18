package core

import (
	"context"
	"encoding/json"
	"errors"
	"inferyard/internal/embedded"
	"inferyard/internal/provisioning"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func setupEnvTestService(t *testing.T, withWorkspace bool) (*Service, string) {
	t.Helper()
	withHubVersion(t, "0.20.0")
	origWait := envDeviceWaitLimit
	envDeviceWaitLimit = 2 * time.Second
	t.Cleanup(func() { envDeviceWaitLimit = origWait })

	root := t.TempDir()
	home := filepath.Join(root, "home")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	wsDir := filepath.Join(root, "workspace")
	settingsPath := filepath.Join(root, "settings.json")
	user := UserSettings{}
	if withWorkspace {
		user.WorkspaceRoot = ptr(wsDir)
	}
	mustWriteJSON(t, settingsPath, user, 0o600)

	svc := newTestService(t, Options{
		SettingsPath:  settingsPath,
		HostStatePath: filepath.Join(root, "host.json"),
	})
	return svc, wsDir
}

func waitEnvPhase(t *testing.T, svc *Service, want EnvironmentPhase) EnvironmentState {
	t.Helper()
	var st EnvironmentState
	wait(t, func() bool {
		st = svc.EnvironmentStatus()
		return st.Phase == want
	})
	return st
}

func TestBuiltinCLIProbeAndLegacySettingsIgnored(t *testing.T) {
	withHubVersion(t, "dev")
	p := builtinCLIProbe()
	if p.Status != "ok" || p.Source != "builtin" || str(p.Version) != embedded.ToolVersion() {
		t.Fatalf("builtinCLIProbe(dev) = %+v, want ok/builtin/%q", p, embedded.ToolVersion())
	}

	withHubVersion(t, "v0.25.1")
	p = builtinCLIProbe()
	if p.Status != "ok" || p.Source != "builtin" || str(p.Version) != "0.25.1" {
		t.Fatalf("builtinCLIProbe(v0.25.1) = %+v, want ok/builtin/0.25.1", p)
	}

	dir := t.TempDir()
	settingsPath := filepath.Join(dir, "settings.json")
	mustWriteFile(t, settingsPath, []byte(`{"inferyard_path":"/legacy/inferyard","theme":"dark"}`), 0o600)
	svc := newTestService(t, Options{SettingsPath: settingsPath, HostStatePath: filepath.Join(dir, "host.json")})
	if st := svc.Settings(); st.Settings.Theme != "dark" || st.Effective.InferyardStatus != "ok" || str(st.Effective.InferyardVersion) != "0.25.1" {
		t.Fatalf("unexpected settings after loading legacy inferyard_path: %+v", st)
	}
	if local := svc.localNodeRecord(); local.CLIVersion != "0.25.1" {
		t.Fatalf("expected local node CLIVersion=0.25.1, got %q", local.CLIVersion)
	}
	rawCLI, _ := json.Marshal("/tmp/inferyard")
	if _, apiErr := svc.UpdateSettings(map[string]json.RawMessage{"inferyard_path": rawCLI}); apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("expected invalid_request for removed inferyard_path setting, got %+v", apiErr)
	}
}

func TestStartAutoEnvironmentSetupFullFirstRun(t *testing.T) {
	svc, _ := setupEnvTestService(t, false)

	_, unsub, cursor := svc.Bus.Subscribe()
	defer unsub()

	svc.StartAutoEnvironmentSetup()
	st := waitEnvPhase(t, svc, EnvPhaseReady)

	if len(st.Steps) != 3 || st.Steps[0].ID != StepDirectories || st.Steps[1].ID != StepWorkspace || st.Steps[2].ID != StepDeviceScan {
		t.Fatalf("expected 3 clean setup steps, got %+v", st.Steps)
	}
	for _, step := range st.Steps {
		if step.Status != StepDone {
			t.Fatalf("expected all steps done, got %+v", st.Steps)
		}
	}
	r := svc.Readiness()
	if !isReadinessComplete(r) || r.CLI.Status != "ok" || r.CLI.Source != "builtin" {
		t.Fatalf("expected full built-in readiness after auto setup, got %+v", r)
	}

	events, _, _ := svc.Bus.After(cursor)
	var sawEnvState, sawReset bool
	for _, ev := range events {
		if ev.Type == "env.state" {
			sawEnvState = true
		}
		var payload map[string]string
		if ev.Type == "sync.reset" && json.Unmarshal(ev.Data, &payload) == nil && payload["reason"] == "environment_ready" {
			sawReset = true
		}
	}
	if !sawEnvState || !sawReset {
		t.Fatalf("expected env.state and sync.reset(environment_ready), sawEnv=%v sawReset=%v", sawEnvState, sawReset)
	}
}

func TestStartAutoEnvironmentSetupMarksFailedWorkspaceAndRestartsOnSettingsChange(t *testing.T) {
	svc, _ := setupEnvTestService(t, true)
	var failInit atomic.Bool
	failInit.Store(true)
	origInit := initWorkspace
	t.Cleanup(SetTestInitWorkspace(func(ctx context.Context, opts provisioning.InitWorkspaceOptions) (map[string]any, error) {
		if failInit.Load() {
			return nil, errors.New("disk permission denied")
		}
		return origInit(ctx, opts)
	}))

	svc.StartAutoEnvironmentSetup()
	failed := waitEnvPhase(t, svc, EnvPhaseFailed)
	if failed.Error == nil || failed.Steps[0].Status != StepDone || failed.Steps[1].Status != StepFailed || failed.Steps[1].Error == nil {
		t.Fatalf("expected directories done and workspace failed, got %+v", failed)
	}

	failInit.Store(false)
	// The default model download source is Hugging Face, so switch to ModelScope to make
	// this an actual settings change.
	rawSource, _ := json.Marshal(DownloadSourceModelScope)
	_, apiErr := svc.UpdateSettings(map[string]json.RawMessage{"download_source": rawSource})
	mustAPI(t, apiErr)

	st := waitEnvPhase(t, svc, EnvPhaseReady)
	if st.Error != nil {
		t.Fatalf("expected ready after settings change restart, got %+v", st)
	}
}

func TestCancelEnvironmentSetupCancelsInFlightWorkspaceInit(t *testing.T) {
	svc, _ := setupEnvTestService(t, true)
	started := make(chan struct{})
	t.Cleanup(SetTestInitWorkspace(func(ctx context.Context, _ provisioning.InitWorkspaceOptions) (map[string]any, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	}))

	svc.StartEnvironmentSetup()
	<-started
	svc.envMu.Lock()
	envDone := svc.envDone
	svc.envMu.Unlock()
	st := svc.CancelEnvironmentSetup()
	if st.Phase != EnvPhaseCancelled {
		t.Fatalf("expected cancelled phase, got %+v", st)
	}
	if envDone != nil {
		select {
		case <-envDone:
		case <-time.After(3 * time.Second):
			t.Fatal("cancelled environment setup goroutine did not exit")
		}
	}
	if after := svc.EnvironmentStatus(); after.Phase != EnvPhaseCancelled {
		t.Fatalf("expected phase to remain cancelled after old goroutine exits, got %+v", after)
	}
}
