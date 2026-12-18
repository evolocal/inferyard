package core

import (
	"context"
	"path/filepath"
	"testing"
)

func TestFinishInstalledEngineSetupCancelledSkipsRegistrationAndCallback(t *testing.T) {
	s := newTestService(t, Options{SettingsPath: filepath.Join(t.TempDir(), "settings.json")})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	d := &downloadEntry{
		Task: DownloadTask{
			TaskId:      "ps-cancel-1",
			Kind:        "polystrata",
			DisplayName: "PolyStrata · v0.2.20-poly.16",
			State:       "downloading",
			Stage:       "downloading_runtime",
		},
		cancel: cancel,
	}
	s.mu.Lock()
	s.downloads = append(s.downloads, d)
	s.mu.Unlock()

	onRegisteredCalled := false
	onDoneAsyncCalled := false
	s.finishInstalledEngineSetup(
		ctx,
		d,
		installedEngineArtifacts{instPath: filepath.Join(t.TempDir(), "installation.json")},
		func(string) { onRegisteredCalled = true },
		func(context.Context, string, *PolystrataModelRequest) { onDoneAsyncCalled = true },
	)

	if onRegisteredCalled {
		t.Fatal("expected onRegistered not to run after cancellation")
	}
	if onDoneAsyncCalled {
		t.Fatal("expected onDoneAsync not to run after cancellation")
	}
	s.mu.Lock()
	gotState := d.Task.State
	s.mu.Unlock()
	if gotState != "cancelled" {
		t.Fatalf("expected cancelled task state, got %q", gotState)
	}
}
