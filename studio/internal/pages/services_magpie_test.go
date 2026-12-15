package pages

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func newMagpieTestState(t *testing.T) (*viewState, chan func()) {
	t.Helper()
	const eng = "llama.cpp · Metal"
	s := newRegistryState("services",
		[]core.EngineAsset{{Name: eng, Family: "llama-cpp", Path: "/engines/llama-server"}},
		[]core.ModelAsset{{Name: "Qwen3-8B-Q4.gguf", Format: "gguf", Available: true, Path: "/models/qwen3.gguf"}},
	)
	s.ctx = t.Context()
	updates := make(chan func(), 16)
	s.updateWindow = func(fn func()) { updates <- fn }
	return s, updates
}

func TestServicesMagpieGuideInstallAndRecheckFlow(t *testing.T) {
	s, updates := newMagpieTestState(t)

	var mu sync.Mutex
	var opened []string
	var openErr error
	pluginReady := false
	s.openExternalFn = func(rawURL string) error {
		mu.Lock()
		defer mu.Unlock()
		opened = append(opened, rawURL)
		return openErr
	}
	s.detectMagpieFn = func(context.Context) core.MagpieStatus {
		mu.Lock()
		ready := pluginReady
		mu.Unlock()
		return core.MagpieStatus{
			Installed:       true,
			Running:         true,
			Version:         "0.1.6437",
			Port:            3425,
			PluginInstalled: ready,
			PluginEnabled:   ready,
		}
	}

	tt := renderThemed(s.view, 1200, 900)
	click(t, tt, l10n.TR("services.magpie.connect"))
	drainNodeUpdates(t, updates, "magpie connect needs plugin", func() bool { return !s.magpie.detecting })
	tt.Frame()
	settleFrames(tt)

	if !s.magpie.dialogOpen {
		t.Fatal("expected guided install dialog to open")
	}
	if !tt.HasText(l10n.TR("services.magpie.status.needs_plugin")) {
		t.Fatal("expected needs_plugin badge when plugin is not installed")
	}
	if !tt.HasText(core.MagpieInstallCommand) {
		t.Fatalf("expected CLI command %q in guided dialog", core.MagpieInstallCommand)
	}

	// Clicking the primary install action opens the magpie:// plugin deep link.
	click(t, tt, l10n.TR("services.magpie.action.install_plugin"))
	tt.Frame()
	mu.Lock()
	gotOpened := slices.Clone(opened)
	mu.Unlock()
	if !slices.Equal(gotOpened, []string{core.MagpiePluginDeepLink}) {
		t.Fatalf("expected deep link %q opened once, got %v", core.MagpiePluginDeepLink, gotOpened)
	}
	if s.magpie.openFailed {
		t.Fatal("expected openFailed=false on successful deep link launch")
	}

	// Re-checking after installation updates the dialog to ready state and swaps the CTA.
	mu.Lock()
	pluginReady = true
	mu.Unlock()
	click(t, tt, l10n.TR("services.magpie.action.recheck"))
	drainNodeUpdates(t, updates, "magpie recheck ready", func() bool { return !s.magpie.detecting })
	tt.Frame()
	settleFrames(tt)
	if !tt.HasText(l10n.TR("services.magpie.status.ready")) {
		t.Fatal("expected ready badge after re-check detects enabled plugin")
	}

	// Open error keeps the dialog open and sets openFailed so the inline hint renders.
	mu.Lock()
	openErr = errors.New("no handler registered")
	mu.Unlock()
	click(t, tt, l10n.TR("services.magpie.action.open_plugin"))
	tt.Frame()
	if !s.magpie.dialogOpen || !s.magpie.openFailed {
		t.Fatalf("expected dialog open with openFailed=true after open error, got open=%v failed=%v", s.magpie.dialogOpen, s.magpie.openFailed)
	}
	if !tt.HasText(l10n.TR("services.magpie.dialog.open_failed_hint")) {
		t.Fatal("expected inline open-failed hint after deep link launch failure")
	}

	// Re-checking clears stale openFailed state and removes the inline warning hint.
	click(t, tt, l10n.TR("services.magpie.action.recheck"))
	drainNodeUpdates(t, updates, "magpie recheck clears openFailed", func() bool { return !s.magpie.detecting })
	tt.Frame()
	settleFrames(tt)
	if s.magpie.openFailed {
		t.Fatal("expected openFailed=false after re-check completes")
	}
	if tt.HasText(l10n.TR("services.magpie.dialog.open_failed_hint")) {
		t.Fatal("expected stale open-failed hint to disappear after re-check")
	}
}

func TestServicesMagpieGuideNotDetectedFlow(t *testing.T) {
	s, updates := newMagpieTestState(t)

	var mu sync.Mutex
	var opened []string
	s.openExternalFn = func(rawURL string) error {
		mu.Lock()
		defer mu.Unlock()
		opened = append(opened, rawURL)
		return nil
	}
	s.detectMagpieFn = func(context.Context) core.MagpieStatus {
		return core.MagpieStatus{Installed: false, Running: false, Port: 3425}
	}

	tt := renderThemed(s.view, 1200, 900)
	click(t, tt, l10n.TR("services.magpie.connect"))
	drainNodeUpdates(t, updates, "magpie not detected", func() bool { return !s.magpie.detecting })
	tt.Frame()
	settleFrames(tt)

	if !s.magpie.dialogOpen || !tt.HasText(l10n.TR("services.magpie.status.not_found")) {
		t.Fatalf("expected not-found guided dialog open, got open=%v", s.magpie.dialogOpen)
	}

	click(t, tt, l10n.TR("services.magpie.action.copy_cmd"))
	tt.Frame()
	if tt.Clipboard() != core.MagpieInstallCommand {
		t.Fatalf("expected clipboard %q, got %q", core.MagpieInstallCommand, tt.Clipboard())
	}

	click(t, tt, l10n.TR("services.magpie.action.download"))
	tt.Frame()
	mu.Lock()
	afterDownload := slices.Clone(opened)
	mu.Unlock()
	if !slices.Equal(afterDownload, []string{core.MagpieWebsiteURL}) {
		t.Fatalf("expected website URL %q opened, got %v", core.MagpieWebsiteURL, afterDownload)
	}

	click(t, tt, l10n.TR("services.magpie.action.try_open"))
	tt.Frame()
	mu.Lock()
	afterTryOpen := slices.Clone(opened)
	mu.Unlock()
	if !slices.Equal(afterTryOpen, []string{core.MagpieWebsiteURL, core.MagpiePluginDeepLink}) {
		t.Fatalf("expected deep link after try-open, got %v", afterTryOpen)
	}
}

func TestServiceUsageDrawerMagpieSection(t *testing.T) {
	s, updates := newMagpieTestState(t)

	s.openExternalFn = func(string) error { return nil }
	s.detectMagpieFn = func(context.Context) core.MagpieStatus {
		return core.MagpieStatus{Installed: true, Running: true, Version: "0.1.6437", Port: 3425}
	}

	s.openServiceUsageDrawer("http://127.0.0.1:8080", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal")
	tt := renderThemed(s.view, 1200, 1000)
	settleFrames(tt)

	if !tt.HasText(core.MagpieInstallCommand) {
		t.Fatalf("expected usage drawer to show %q", core.MagpieInstallCommand)
	}

	click(t, tt, l10n.TR("services.magpie.copy_cmd"))
	tt.Frame()
	if tt.Clipboard() != core.MagpieInstallCommand {
		t.Fatalf("expected drawer copy icon to write %q, got %q", core.MagpieInstallCommand, tt.Clipboard())
	}

	click(t, tt, l10n.TR("services.magpie.drawer.action"))
	drainNodeUpdates(t, updates, "drawer magpie guide open", func() bool { return !s.magpie.detecting })
	tt.Frame()
	settleFrames(tt)
	if !s.magpie.dialogOpen || !s.serviceUsage.open {
		t.Fatalf("expected guided dialog to overlay usage drawer, got dialog=%v drawer=%v", s.magpie.dialogOpen, s.serviceUsage.open)
	}
	click(t, tt, l10n.TR("common.close"))
	tt.Frame()
	settleFrames(tt)
	if s.magpie.dialogOpen || !s.serviceUsage.open {
		t.Fatalf("expected closing guided dialog to keep usage drawer open, got dialog=%v drawer=%v", s.magpie.dialogOpen, s.serviceUsage.open)
	}
}

func TestExternalServiceUsageDrawerHidesMagpieSection(t *testing.T) {
	s, _ := newMagpieTestState(t)
	s.openExternalServiceUsageDrawer("http://127.0.0.1:11434", "qwen3:8b", "Ollama")
	tt := renderThemed(s.view, 1200, 1000)
	settleFrames(tt)

	if tt.HasText(l10n.TR("services.magpie.drawer.action")) || tt.HasText(core.MagpieInstallCommand) {
		t.Fatal("expected external discovered service usage drawer to hide Magpie integration section")
	}
}

func TestServicesMagpieConnectDebouncesInFlightProbe(t *testing.T) {
	s, updates := newMagpieTestState(t)

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var calls atomic.Int32
	s.detectMagpieFn = func(context.Context) core.MagpieStatus {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return core.MagpieStatus{Installed: true, Running: true, Port: 3425}
	}
	s.openExternalFn = func(string) error { return nil }

	tt := renderThemed(s.view, 1200, 900)
	click(t, tt, l10n.TR("services.magpie.connect"))
	<-started
	s.startMagpieConnect()
	close(release)
	drainNodeUpdates(t, updates, "debounced magpie connect", func() bool { return !s.magpie.detecting })
	tt.Frame()

	if got := calls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 detection call while in flight, got %d", got)
	}
}
