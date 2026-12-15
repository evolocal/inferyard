package pages

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestTrayQuitAndWindowClosePolicies(t *testing.T) {
	runningSvc := []core.EngineState{runningStandaloneSvc("svc-1", "Qwen3-8B", "", "", 0, 0)}

	// Close to tray hides without quit dialog; Cmd+Q with minimizeToTray still shows quit dialog.
	sHide := readyState("services")
	sHide.minimizeToTray, sHide.managedServices = true, runningSvc
	sHide.handleWindowClose(&mygo.CloseEvent{})
	if sHide.quitDialog.open {
		t.Fatal("window X close must not open quit dialog when minimizeToTray is enabled")
	}
	sHide.quitDialog.appQuitting = true
	sHide.handleWindowClose(&mygo.CloseEvent{})
	if !sHide.quitDialog.open || !sHide.quitDialog.quitApp {
		t.Fatalf("Cmd+Q with minimizeToTray must open quitApp dialog: %+v", sHide.quitDialog)
	}

	// Tray quit immediate when only benchmark engine (no standalone) is running.
	sImm := readyState("services")
	sImm.minimizeToTray = true
	restored, quitCalls := 0, 0
	sImm.restoreFromTray, sImm.quitDialog.quitAppFn = func() { restored++ }, func() { quitCalls++ }
	sImm.engineState = core.EngineState{Origin: core.EngineOriginBenchmark, State: "running"}
	sImm.requestTrayQuit()
	if quitCalls != 1 || restored != 0 || sImm.quitDialog.open {
		t.Fatalf("unexpected immediate tray quit: quit=%d restored=%d open=%v", quitCalls, restored, sImm.quitDialog.open)
	}

	// Tray quit with standalone running shows dialog and calls quitApp (not closeWindow).
	for _, keepKey := range []string{"services.quit_dialog.keep_and_quit", "services.quit_dialog.stop_all_and_quit"} {
		t.Run(keepKey, func(t *testing.T) {
			s := readyState("services")
			s.minimizeToTray, s.managedServices = true, runningSvc
			rest, closeWin, quitApp := 0, 0, 0
			s.restoreFromTray, s.quitDialog.closeWindow, s.quitDialog.quitAppFn = func() { rest++ }, func() { closeWin++ }, func() { quitApp++ }
			s.requestTrayQuit()
			if rest != 1 || !s.quitDialog.open || !s.quitDialog.quitApp {
				t.Fatalf("expected restored window and quitApp dialog: rest=%d open=%v quitApp=%v", rest, s.quitDialog.open, s.quitDialog.quitApp)
			}
			tt := testUI(func(c *ui.Context) { s.quitServiceDialog(c) }, 900, 600)
			click(t, tt, l10n.TR(keepKey))
			tt.Frame()
			if quitApp != 1 || closeWin != 0 || s.quitDialog.open {
				t.Fatalf("confirming tray quit must call quitApp: quitApp=%d closeWin=%d open=%v", quitApp, closeWin, s.quitDialog.open)
			}
		})
	}

	// Window close without tray uses closeWindow on confirm.
	sWin := readyState("services")
	sWin.managedServices = runningSvc
	closeWin, quitApp := 0, 0
	sWin.quitDialog.closeWindow, sWin.quitDialog.quitAppFn = func() { closeWin++ }, func() { quitApp++ }
	sWin.handleWindowClose(&mygo.CloseEvent{})
	if !sWin.quitDialog.open || sWin.quitDialog.quitApp {
		t.Fatalf("expected window-close dialog with quitApp=false: %+v", sWin.quitDialog)
	}
	sWin.confirmQuitWithServicePolicy(false)
	if closeWin != 1 || quitApp != 0 {
		t.Fatalf("expected closeWindow=1 quitApp=0, got %d / %d", closeWin, quitApp)
	}

	// Cancelled context and closing service bypass quit dialog.
	ctx, cancel := context.WithCancel(context.Background())
	sSig := readyState("services")
	sSig.ctx, sSig.managedServices = ctx, runningSvc
	cancel()
	sSig.handleWindowClose(&mygo.CloseEvent{})
	if sSig.quitDialog.open {
		t.Fatal("cancelled context must bypass quit dialog")
	}
	svc, _ := newTestService(t, core.UserSettings{})
	if err := svc.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	sDown := readyState("services")
	sDown.service, sDown.managedServices = svc, runningSvc
	sDown.handleWindowClose(&mygo.CloseEvent{})
	if sDown.quitDialog.open {
		t.Fatal("closing service must bypass quit dialog")
	}
}

func TestBindWindowHooksSyncsInitialMinimizeToTray(t *testing.T) {
	newStartupState := func(t *testing.T, persisted bool) (*core.Service, *viewState, bool) {
		t.Helper()
		svc, _ := newTestService(t, core.UserSettings{MinimizeToTray: persisted})
		initTray := svc.MinimizeToTray()
		if initTray != persisted {
			t.Fatalf("expected MinimizeToTray()=%v from persisted settings, got %v", persisted, initTray)
		}
		s := &viewState{
			service:           svc,
			settingsViewState: settingsViewState{minimizeToTray: initTray},
		}
		return svc, s, initTray
	}

	t.Run("persisted enabled syncs tray controller on startup", func(t *testing.T) {
		_, s, initTray := newStartupState(t, true)
		var applied []bool
		off := s.bindWindowHooks(nil, []WindowHooks{{
			BindTray: func(*mygo.Window) func(bool) error {
				return func(enabled bool) error {
					applied = append(applied, enabled)
					return nil
				}
			},
		}}, initTray)
		defer off()

		if !slices.Equal(applied, []bool{true}) {
			t.Fatalf("expected startup BindTray to apply [true], got %v", applied)
		}
		if !s.minimizeToTray || !s.appliedMinimizeToTray || s.trayUnavailable {
			t.Fatalf("unexpected tray state after startup sync: minimize=%v applied=%v unavailable=%v",
				s.minimizeToTray, s.appliedMinimizeToTray, s.trayUnavailable)
		}
	})

	t.Run("persisted enabled falls back when tray is unavailable", func(t *testing.T) {
		svc, s, initTray := newStartupState(t, true)
		var applied []bool
		off := s.bindWindowHooks(nil, []WindowHooks{{
			BindTray: func(*mygo.Window) func(bool) error {
				return func(enabled bool) error {
					applied = append(applied, enabled)
					return errors.New("tray unavailable")
				}
			},
		}}, initTray)
		defer off()

		if !slices.Equal(applied, []bool{true}) {
			t.Fatalf("expected startup BindTray to attempt [true], got %v", applied)
		}
		if s.minimizeToTray || s.appliedMinimizeToTray || !s.trayUnavailable {
			t.Fatalf("expected fallback to disabled unavailable tray: minimize=%v applied=%v unavailable=%v",
				s.minimizeToTray, s.appliedMinimizeToTray, s.trayUnavailable)
		}
		s.loadTraySettings(svc.Settings())
		if s.minimizeToTray || !s.trayUnavailable {
			t.Fatalf("expected unavailable tray to stay disabled after settings reload: minimize=%v unavailable=%v",
				s.minimizeToTray, s.trayUnavailable)
		}
	})

	t.Run("persisted disabled does not enable tray on startup", func(t *testing.T) {
		_, s, initTray := newStartupState(t, false)
		var applied []bool
		off := s.bindWindowHooks(nil, []WindowHooks{{
			BindTray: func(*mygo.Window) func(bool) error {
				return func(enabled bool) error {
					applied = append(applied, enabled)
					return nil
				}
			},
		}}, initTray)
		defer off()

		if len(applied) != 0 {
			t.Fatalf("expected no tray apply calls when disabled, got %v", applied)
		}
		if s.minimizeToTray || s.appliedMinimizeToTray || s.trayUnavailable {
			t.Fatalf("unexpected disabled tray state: minimize=%v applied=%v unavailable=%v",
				s.minimizeToTray, s.appliedMinimizeToTray, s.trayUnavailable)
		}
	})

	t.Run("without BindTray hook marks initial state as applied", func(t *testing.T) {
		_, s, initTray := newStartupState(t, true)
		off := s.bindWindowHooks(nil, nil, initTray)
		defer off()

		if !s.minimizeToTray || !s.appliedMinimizeToTray || s.trayUnavailable {
			t.Fatalf("expected headless state applied: minimize=%v applied=%v unavailable=%v",
				s.minimizeToTray, s.appliedMinimizeToTray, s.trayUnavailable)
		}
	})
}
