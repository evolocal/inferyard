package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"inferyard/internal/engines"
)

func writeStubEngineInstallation(t *testing.T, dir string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(dir, "strata-poly")
	if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	instPath := filepath.Join(dir, "installation.json")
	raw := `{"schema_version":1,"family":"polystrata","executable":"` + filepath.ToSlash(exe) + `"}`
	if err := os.WriteFile(instPath, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	return instPath
}

func TestFinishInstalledEngineSetupCancelledSkipsRegistrationAndCallback(t *testing.T) {
	ws := t.TempDir()
	s := newTestService(t, Options{SettingsPath: filepath.Join(ws, "settings.json")})
	outDir := filepath.Join(ws, "engines", "polystrata-new")
	instPath := writeStubEngineInstallation(t, outDir)
	resumeMarker := filepath.Join(outDir, "runtime.keep")
	if err := os.WriteFile(resumeMarker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	d := &downloadEntry{
		Task: DownloadTask{
			TaskId:      "ps-cancel-1",
			Kind:        "polystrata",
			DisplayName: "PolyStrata · v0.2.20-poly.16",
			OutDir:      outDir,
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
		installedEngineArtifacts{instPath: instPath},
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
	if _, err := os.Lstat(instPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected unpublished installation.json to be removed on cancel, stat err=%v", err)
	}
	if _, err := os.Stat(resumeMarker); err != nil {
		t.Fatalf("expected resumable runtime files to be preserved on cancel, err=%v", err)
	}
}

func TestFinishInstalledEngineSetupCommitBoundaryRejectsCancelOnSettingsEvent(t *testing.T) {
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := newTestService(t, Options{SettingsPath: filepath.Join(ws, "settings.json")})
	outDir := filepath.Join(ws, "engines", "polystrata-new")
	instPath := writeStubEngineInstallation(t, outDir)

	t.Cleanup(SetTestCheckEngine(func(_ context.Context, _ engines.CheckOptions) (*engines.CheckExecution, error) {
		return &engines.CheckExecution{
			ExitCode: 0, Status: "checked", Completeness: "complete", Limitations: []string{},
			Result: &engines.EngineCheck{
				Eligible:          true,
				Family:            ptr("polystrata"),
				VerificationScope: "installation_runtime_closure_only",
			},
		}, nil
	}))

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	d := &downloadEntry{
		Task: DownloadTask{
			TaskId:      "ps-commit-boundary",
			Kind:        "polystrata",
			DisplayName: "PolyStrata · v0.2.20-poly.16",
			OutDir:      outDir,
			State:       "downloading",
			Stage:       "downloading_runtime",
		},
		cancel: cancel,
	}
	s.mu.Lock()
	s.downloads = append(s.downloads, d)
	s.mu.Unlock()

	wake, unsub, cursor := s.Bus.Subscribe()
	defer unsub()

	cancelErrCh := make(chan *ApiError, 1)
	go func() {
		for range wake {
			events, _, next := s.Bus.After(cursor)
			cursor = next
			for _, ev := range events {
				if ev.Type == "settings.updated" {
					_, apiErr := s.CancelDownload(d.Task.TaskId)
					cancelErrCh <- apiErr
					return
				}
			}
		}
	}()

	onRegisteredCalled := false
	s.finishInstalledEngineSetup(
		ctx,
		d,
		installedEngineArtifacts{instPath: instPath},
		func(string) { onRegisteredCalled = true },
		nil,
	)

	select {
	case apiErr := <-cancelErrCh:
		if apiErr == nil || apiErr.Code != "conflict" || apiErr.Details["reason"] != "invalid_state" {
			t.Fatalf("expected CancelDownload after commit seal to fail with conflict/invalid_state, got code=%q details=%+v", apiErr.Code, apiErr.Details)
		}
	case <-time.After(1 * time.Second):
		s.mu.Lock()
		st, tkErr := d.Task.State, d.Task.Error
		s.mu.Unlock()
		t.Fatalf("timed out waiting for settings.updated cancel attempt (state=%q err=%+v)", st, tkErr)
	}

	s.mu.Lock()
	gotState := d.Task.State
	s.mu.Unlock()
	if gotState != "done" {
		t.Fatalf("expected committed installation to finish done, got %q", gotState)
	}
	if !onRegisteredCalled {
		t.Fatal("expected onRegistered to run after commit succeeded")
	}
	canonInst, _ := canonical(instPath)
	if !slices.Contains(s.userSettings().EngineInstallations, canonInst) {
		t.Fatalf("expected %s to remain registered in settings", canonInst)
	}
}

func TestFinishInstalledEngineSetupCancelDuringProbeRemovesDeclarationAndSkipsDiscovery(t *testing.T) {
	ws, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := newTestService(t, Options{SettingsPath: filepath.Join(ws, "settings.json")})
	enginesRoot := filepath.Join(ws, "engines")
	outDir := filepath.Join(enginesRoot, "polystrata-probe-cancel")
	instPath := writeStubEngineInstallation(t, outDir)
	resumeMarker := filepath.Join(outDir, "runtime.keep")
	if err := os.WriteFile(resumeMarker, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	probeEntered := make(chan struct{})
	t.Cleanup(SetTestCheckEngine(func(ctx context.Context, _ engines.CheckOptions) (*engines.CheckExecution, error) {
		close(probeEntered)
		<-ctx.Done()
		return nil, ctx.Err()
	}))

	ctx, cancel := context.WithCancel(t.Context())
	d := &downloadEntry{
		Task: DownloadTask{
			TaskId:      "ps-probe-cancel",
			Kind:        "polystrata",
			DisplayName: "PolyStrata · v0.2.20-poly.16",
			OutDir:      outDir,
			State:       "downloading",
			Stage:       "downloading_runtime",
		},
		cancel: cancel,
	}
	s.mu.Lock()
	s.downloads = append(s.downloads, d)
	s.mu.Unlock()

	done := make(chan struct{})
	onRegisteredCalled := false
	go func() {
		defer close(done)
		s.finishInstalledEngineSetup(
			ctx,
			d,
			installedEngineArtifacts{instPath: instPath},
			func(string) { onRegisteredCalled = true },
			nil,
		)
	}()

	<-probeEntered
	if _, apiErr := s.CancelDownload(d.Task.TaskId); apiErr != nil {
		t.Fatalf("expected CancelDownload during engine probe to succeed, got %+v", apiErr)
	}
	<-done

	if onRegisteredCalled {
		t.Fatal("expected onRegistered not to run when cancelled during probe")
	}
	s.mu.Lock()
	gotState := d.Task.State
	s.mu.Unlock()
	if gotState != "cancelled" {
		t.Fatalf("expected cancelled state, got %q", gotState)
	}
	if len(s.userSettings().EngineInstallations) != 0 {
		t.Fatalf("expected 0 registered installations, got %v", s.userSettings().EngineInstallations)
	}
	if _, err := os.Lstat(instPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected cancelled declaration %s to be removed, stat err=%v", instPath, err)
	}
	if found := discoverManagedEngineInstallations(enginesRoot); len(found) != 0 {
		t.Fatalf("expected cancelled install not to be auto-discovered, got %v", found)
	}
	if _, err := os.Stat(resumeMarker); err != nil {
		t.Fatalf("expected resumable files in %s to remain intact, err=%v", outDir, err)
	}
}
