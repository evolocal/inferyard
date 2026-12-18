package pages

import (
	"context"
	"slices"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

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

	click(t, tt, l10n.TR("common.more")+" · DeepSeek-R1-8B.gguf")
	tt.Frame()
	settleFrames(tt)
	click(t, tt, l10n.TR("services.magpie.action.set_current"))
	tt.Frame()
	settleFrames(tt)

	if !slices.Equal(switchedTo, []string{key2}) {
		t.Fatalf("expected SetCurrentGatewayTarget(%q), got %v", key2, switchedTo)
	}

	// Now svc1 should offer "Set as current" and clicking it switches back.
	click(t, tt, l10n.TR("common.more")+" · Qwen3-8B-Q4.gguf")
	tt.Frame()
	settleFrames(tt)
	click(t, tt, l10n.TR("services.magpie.action.set_current"))
	tt.Frame()
	settleFrames(tt)
	if !slices.Equal(switchedTo, []string{key2, key1}) {
		t.Fatalf("expected switching back to %q, got %v", key1, switchedTo)
	}
}

func TestServicesMagpieGatewayUnavailableState(t *testing.T) {
	s, updates := newMagpieTestState(t)
	const gwErr = "listen local gateway: ports 11435-11445 unavailable"

	s.gatewayStatusFn = func() core.GatewayStatus {
		return core.GatewayStatus{
			CurrentModel: core.LocalGatewayCurrentModel,
			Error:        gwErr,
		}
	}
	s.detectMagpieFn = func(context.Context) core.MagpieStatus {
		return core.MagpieStatus{
			Installed:              true,
			Running:                true,
			Version:                "0.2.0",
			Port:                   3425,
			ProviderConfigured:     true,
			ProviderEnabled:        true,
			ProviderURLMatches:     false,
			ProviderCurrentExposed: true,
			GatewayError:           gwErr,
		}
	}

	// Usage drawer shows gateway_unavailable instead of a dead URL and keeps copy disabled.
	s.openServiceUsageDrawer("http://127.0.0.1:8080", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal")
	tt := renderThemed(s.view, 1200, 1000)
	settleFrames(tt)

	if !tt.HasText(l10n.TR("services.magpie.status.gateway_unavailable")) {
		t.Fatal("expected usage drawer to show gateway_unavailable caption")
	}
	if tt.HasText("127.0.0.1:11435/v1 · current") {
		t.Fatal("expected usage drawer not to display a dead gateway URL")
	}
	click(t, tt, l10n.TR("services.magpie.copy_cmd"))
	tt.Frame()
	if tt.Clipboard() != "" {
		t.Fatalf("expected disabled copy button not to write clipboard, got %q", tt.Clipboard())
	}

	// Guided dialog surfaces gateway_unavailable (never ready), hides CLI box, and omits import CTA.
	click(t, tt, l10n.TR("services.magpie.drawer.action"))
	drainNodeUpdates(t, updates, "magpie gateway unavailable", func() bool { return !s.magpie.detecting })
	tt.Frame()
	settleFrames(tt)

	if !s.magpie.dialogOpen {
		t.Fatal("expected magpie dialog to open")
	}
	if !tt.HasText(l10n.TR("services.magpie.status.gateway_unavailable")) || tt.HasText(l10n.TR("services.magpie.status.ready")) {
		t.Fatal("expected gateway_unavailable badge and never ready when gateway failed to bind")
	}
	wantHint := l10n.TRf("services.magpie.dialog.gateway_unavailable_hint", "error", gwErr)
	if !tt.HasText(wantHint) {
		t.Fatalf("expected gateway unavailable notice %q", wantHint)
	}
	if tt.HasText(l10n.TR("services.magpie.cli_label")) || tt.HasText(l10n.TR("services.magpie.gateway_label")) {
		t.Fatal("expected copyable gateway/CLI box to be hidden when gateway is unavailable")
	}
	for _, hiddenCTA := range []string{
		l10n.TR("services.magpie.action.connect"),
		l10n.TR("services.magpie.action.update"),
		l10n.TR("services.magpie.action.reopen"),
		l10n.TR("services.magpie.action.try_open"),
		l10n.TR("services.magpie.action.download"),
	} {
		if tt.HasText(hiddenCTA) {
			t.Fatalf("expected import/download CTA %q to be omitted when gateway is unavailable", hiddenCTA)
		}
	}
}
