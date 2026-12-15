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
		[]core.ModelAsset{
			{Name: "Qwen3-8B-Q4.gguf", Format: "gguf", Available: true, Path: "/models/qwen3.gguf"},
			{Name: "DeepSeek-R1-8B.gguf", Format: "gguf", Available: true, Path: "/models/deepseek.gguf"},
		},
	)
	s.ctx = t.Context()
	updates := make(chan func(), 16)
	s.updateWindow = func(fn func()) { updates <- fn }
	return s, updates
}

func TestServicesMagpieGuideConnectUpdateAndRecheckFlow(t *testing.T) {
	s, updates := newMagpieTestState(t)

	const gwURL = "http://127.0.0.1:11435/v1"
	wantLink := core.MagpieImportDeepLink(gwURL)
	wantAddCmd := core.MagpieCLICommand(gwURL, false)
	wantUpdateCmd := core.MagpieCLICommand(gwURL, true)

	var mu sync.Mutex
	var opened []string
	var openErr error
	nextStatus := core.MagpieStatus{
		Installed:      true,
		Running:        true,
		Version:        "0.2.0",
		Port:           3425,
		GatewayBaseURL: gwURL,
		GatewayRunning: true,
		ImportDeepLink: wantLink,
		CLICommand:     wantAddCmd,
	}
	s.openExternalFn = func(rawURL string) error {
		mu.Lock()
		defer mu.Unlock()
		opened = append(opened, rawURL)
		return openErr
	}
	s.detectMagpieFn = func(context.Context) core.MagpieStatus {
		mu.Lock()
		defer mu.Unlock()
		return nextStatus
	}

	tt := renderThemed(s.view, 1200, 900)
	click(t, tt, l10n.TR("services.magpie.connect"))
	drainNodeUpdates(t, updates, "magpie connect ready to import", func() bool { return !s.magpie.detecting })
	tt.Frame()
	settleFrames(tt)

	if !s.magpie.dialogOpen {
		t.Fatal("expected connect-to-magpie dialog to open")
	}
	if !tt.HasText(l10n.TR("services.magpie.status.needs_connect")) {
		t.Fatal("expected needs_connect badge when provider is not configured")
	}
	if !tt.HasText(gwURL+" · "+core.LocalGatewayCurrentModel) || !tt.HasText(wantAddCmd) {
		t.Fatalf("expected gateway summary and CLI command in dialog")
	}

	// Copy gateway URL button copies the normalized loopback gateway base URL.
	click(t, tt, l10n.TR("services.magpie.action.copy_gateway"))
	tt.Frame()
	if tt.Clipboard() != gwURL {
		t.Fatalf("expected gateway URL %q copied, got %q", gwURL, tt.Clipboard())
	}

	// Clicking primary connect opens magpie://import deep link.
	click(t, tt, l10n.TR("services.magpie.action.connect"))
	tt.Frame()
	mu.Lock()
	gotOpened := slices.Clone(opened)
	mu.Unlock()
	if !slices.Equal(gotOpened, []string{wantLink}) {
		t.Fatalf("expected import deep link %q opened once, got %v", wantLink, gotOpened)
	}
	if s.magpie.openFailed {
		t.Fatal("expected openFailed=false on successful deep link launch")
	}

	// Re-checking when configured with mismatched port shows needs_update and update CTA.
	mu.Lock()
	nextStatus.ProviderConfigured = true
	nextStatus.ProviderEnabled = true
	nextStatus.ProviderURLMatches = false
	nextStatus.CLICommand = wantUpdateCmd
	mu.Unlock()
	click(t, tt, l10n.TR("services.magpie.action.recheck"))
	drainNodeUpdates(t, updates, "magpie recheck outdated", func() bool { return !s.magpie.detecting })
	tt.Frame()
	settleFrames(tt)
	if !tt.HasText(l10n.TR("services.magpie.status.needs_update")) || !tt.HasText(wantUpdateCmd) {
		t.Fatal("expected needs_update badge and update CLI command")
	}
	if !tt.HasText(l10n.TR("services.magpie.action.update")) {
		t.Fatal("expected Update in Magpie CTA when provider endpoint mismatches")
	}

	// Re-checking when configured but disabled shows provider_disabled badge.
	mu.Lock()
	nextStatus.ProviderEnabled = false
	nextStatus.ProviderURLMatches = true
	mu.Unlock()
	click(t, tt, l10n.TR("services.magpie.action.recheck"))
	drainNodeUpdates(t, updates, "magpie recheck disabled", func() bool { return !s.magpie.detecting })
	tt.Frame()
	settleFrames(tt)
	if !tt.HasText(l10n.TR("services.magpie.status.provider_disabled")) {
		t.Fatal("expected provider_disabled badge when provider is disabled")
	}

	// Re-checking when configured, enabled, and matching shows ready state.
	mu.Lock()
	nextStatus.ProviderEnabled = true
	nextStatus.ProviderURLMatches = true
	mu.Unlock()
	click(t, tt, l10n.TR("services.magpie.action.recheck"))
	drainNodeUpdates(t, updates, "magpie recheck ready", func() bool { return !s.magpie.detecting })
	tt.Frame()
	settleFrames(tt)
	if !tt.HasText(l10n.TR("services.magpie.status.ready")) {
		t.Fatal("expected ready badge after re-check detects enabled matching provider")
	}

	// Open error keeps the dialog open and sets openFailed so the inline hint renders.
	mu.Lock()
	openErr = errors.New("no handler registered")
	mu.Unlock()
	click(t, tt, l10n.TR("services.magpie.action.reopen"))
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

	const gwURL = "http://127.0.0.1:11435/v1"
	wantLink := core.MagpieImportDeepLink(gwURL)
	wantAddCmd := core.MagpieCLICommand(gwURL, false)

	var mu sync.Mutex
	var opened []string
	s.openExternalFn = func(rawURL string) error {
		mu.Lock()
		defer mu.Unlock()
		opened = append(opened, rawURL)
		return nil
	}
	s.detectMagpieFn = func(context.Context) core.MagpieStatus {
		return core.MagpieStatus{
			Installed:      false,
			Running:        false,
			Port:           3425,
			GatewayBaseURL: gwURL,
			ImportDeepLink: wantLink,
			CLICommand:     wantAddCmd,
		}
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
	if tt.Clipboard() != wantAddCmd {
		t.Fatalf("expected clipboard %q, got %q", wantAddCmd, tt.Clipboard())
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
	if !slices.Equal(afterTryOpen, []string{core.MagpieWebsiteURL, wantLink}) {
		t.Fatalf("expected import deep link after try-open, got %v", afterTryOpen)
	}
}

func TestServiceUsageDrawerMagpieSection(t *testing.T) {
	s, updates := newMagpieTestState(t)

	const gwURL = "http://127.0.0.1:11435/v1"
	wantAddCmd := core.MagpieCLICommand(gwURL, false)
	s.openExternalFn = func(string) error { return nil }
	s.detectMagpieFn = func(context.Context) core.MagpieStatus {
		return core.MagpieStatus{
			Installed:      true,
			Running:        true,
			Version:        "0.2.0",
			Port:           3425,
			GatewayBaseURL: gwURL,
			GatewayRunning: true,
			ImportDeepLink: core.MagpieImportDeepLink(gwURL),
			CLICommand:     wantAddCmd,
		}
	}

	s.openServiceUsageDrawer("http://127.0.0.1:8080", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal")
	tt := renderThemed(s.view, 1200, 1000)
	settleFrames(tt)

	wantSummary := gwURL + " · " + core.LocalGatewayCurrentModel
	if !tt.HasText(wantSummary) {
		t.Fatalf("expected usage drawer to show %q", wantSummary)
	}

	click(t, tt, l10n.TR("services.magpie.copy_cmd"))
	tt.Frame()
	if tt.Clipboard() != wantAddCmd {
		t.Fatalf("expected drawer copy icon to write %q, got %q", wantAddCmd, tt.Clipboard())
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

	if tt.HasText(l10n.TR("services.magpie.drawer.action")) || tt.HasText("127.0.0.1:11435/v1 · current") {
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

func TestCurrentGatewayBadgeAndSwitcherMultiService(t *testing.T) {
	if mask, all := refreshMaskForEvent(core.Event{Type: "gateway.state"}); mask != refreshCore || all {
		t.Fatalf("expected gateway.state event to trigger refreshCore, got mask=%v all=%v", mask, all)
	}

	s, _ := newMagpieTestState(t)
	const eng = "llama.cpp · Metal"
	svc1 := core.EngineState{
		ServiceID: "svc-qwen", State: "running", Origin: core.EngineOriginStandalone,
		Family: "llama-cpp", EngineName: eng, ModelName: "Qwen3-8B-Q4.gguf", Model: "Qwen3-8B-Q4.gguf",
		ServedModel: "qwen3-8b", Port: 8081, Endpoint: "http://127.0.0.1:8081",
	}
	svc2 := core.EngineState{
		ServiceID: "svc-deepseek", State: "running", Origin: core.EngineOriginStandalone,
		Family: "llama-cpp", EngineName: eng, ModelName: "DeepSeek-R1-8B.gguf", Model: "DeepSeek-R1-8B.gguf",
		ServedModel: "deepseek-r1-8b", Port: 8082, Endpoint: "http://127.0.0.1:8082",
	}
	key1 := core.GatewayTargetKeyLocal(svc1.ServiceID, svc1.Port)
	key2 := core.GatewayTargetKeyLocal(svc2.ServiceID, svc2.Port)
	activeKey := key1
	buildStatus := func() core.GatewayStatus {
		r1 := core.GatewayRoute{ModelID: "qwen3-8b", TargetKey: key1, Scope: "local", ServiceID: svc1.ServiceID, IsCurrent: activeKey == key1}
		r2 := core.GatewayRoute{ModelID: "deepseek-r1-8b", TargetKey: key2, Scope: "local", ServiceID: svc2.ServiceID, IsCurrent: activeKey == key2}
		cur := r1
		if activeKey == key2 {
			cur = r2
		}
		return core.GatewayStatus{
			Running:       true,
			Port:          core.LocalGatewayDefaultPort,
			BaseURL:       "http://127.0.0.1:11435/v1",
			CurrentModel:  core.LocalGatewayCurrentModel,
			CurrentTarget: &cur,
			Routes:        []core.GatewayRoute{r1, r2},
		}
	}

	var switchedTo []string
	s.managedServices = []core.EngineState{svc1, svc2}
	s.engineState = svc1
	s.expandedServices = map[string]bool{serviceKey(svc1): true, serviceKey(svc2): true}
	s.gatewayStatusFn = buildStatus
	s.setCurrentGatewayFn = func(targetKey string) bool {
		switchedTo = append(switchedTo, targetKey)
		activeKey = targetKey
		return true
	}

	tt := renderThemed(s.view, 1240, 1400)
	settleFrames(tt)

	if !tt.HasText(l10n.TR("services.magpie.badge.current")) {
		t.Fatal("expected current badge rendered on active gateway service")
	}

	setCurrentForSvc2 := l10n.TR("services.magpie.action.set_current") + " · DeepSeek-R1-8B.gguf"
	click(t, tt, setCurrentForSvc2)
	tt.Frame()
	settleFrames(tt)

	if !slices.Equal(switchedTo, []string{key2}) {
		t.Fatalf("expected SetCurrentGatewayTarget(%q), got %v", key2, switchedTo)
	}

	// Now svc1 should offer "Set as current" and clicking it switches back.
	setCurrentForSvc1 := l10n.TR("services.magpie.action.set_current") + " · Qwen3-8B-Q4.gguf"
	click(t, tt, setCurrentForSvc1)
	tt.Frame()
	settleFrames(tt)
	if !slices.Equal(switchedTo, []string{key2, key1}) {
		t.Fatalf("expected switching back to %q, got %v", key1, switchedTo)
	}
}
