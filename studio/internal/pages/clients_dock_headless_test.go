package pages

import (
	"context"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func seedSeparatedDockFixture(t *testing.T, w, h float32) *clientsFixture {
	t.Helper()
	f := c3SeedClientsFixture(t, w, h)
	f.routes = []core.GatewayRoute{
		{
			ModelID: "muse-glimmer-30b", UpstreamModel: "muse-glimmer-30b",
			DisplayName: "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf",
			TargetKey:   core.GatewayTargetKeyLocal("svc-muse", 48857),
			Scope:       "local", ServiceID: "svc-muse", ContextWindow: 131072, IsCurrent: true,
		},
	}
	f.extras = []core.ClientStatus{
		{
			ClientID: "codex", DisplayName: "Codex", Kind: clientconnect.ClientKindCLI, Installed: true, Version: "0.180.0",
			CanConfigure: true, CanLaunch: true, CanRestore: false,
			Phase: clientconnect.PhaseNeedsUpdate, ConfigPath: "~/.codex/config.toml",
		},
		{
			ClientID: "dima", DisplayName: "Dima", Kind: clientconnect.ClientKindCLI, Installed: true, Version: "0.4.0",
			Configured: true, Ready: true, UsesGateway: true, CanLaunch: true, CanRestore: false,
			Phase: clientconnect.PhaseReady, LaunchSnippet: "inferyard launch dima",
		},
		{
			ClientID: "pi", DisplayName: "Pi", Kind: clientconnect.ClientKindCLI, Installed: true, Version: "1.2.0",
			CanConfigure: true, CanLaunch: true, CanRestore: false,
			Phase: clientconnect.PhaseNeedsConnect, ConfigPath: "~/.pi/agent/models.json",
		},
	}
	f.s.launchClientPlanFn = func(_ context.Context, id string, opts clientconnect.LaunchOptions) (core.ClientLaunchPlan, *core.ApiError) {
		f.launched = append(f.launched, clientLaunchCall{id: id, opts: opts})
		return core.ClientLaunchPlan{ClientID: id}, nil
	}
	f.s.clients.terminals.detectFn = func() []core.ClientTerminalApp {
		return []core.ClientTerminalApp{
			{ID: "terminal", DisplayName: "Terminal", IsDefault: true},
			{ID: "con-beta", DisplayName: "con Beta"},
			{ID: "iterm2", DisplayName: "iTerm2"},
			{ID: "ghostty", DisplayName: "Ghostty"},
			{ID: "warp", DisplayName: "Warp"},
			{ID: "kitty", DisplayName: "kitty"},
			{ID: "alacritty", DisplayName: "Alacritty"},
			{ID: "wezterm", DisplayName: "WezTerm"},
			{ID: "rio", DisplayName: "Rio"},
		}
	}
	f.s.clients.terminals.loadPrefFn = func() string { return "con-beta" }

	svc := runningStandaloneSvc("svc-muse", "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf", "llama.cpp · b13722", "llama-cpp", 131072, 48857)
	svc.Endpoint, svc.EstimatedMemoryGB = "http://127.0.0.1:48857", 16.5
	f.s.selected = "overview"
	f.s.applyServiceStateSnapshot(serviceStateSnapshot{
		seq:     f.s.appliedSnapshotSeq + 1,
		managed: []core.EngineState{svc},
		engine:  svc,
		gateway: f.s.gatewayStatusFn(),
	})
	f.s.bumpUIRev()
	f.drain(t, "overview dock seeded with magpie/codex/dima/pi")
	return f
}

func TestTerminalBrandIconsResolveAllCatalogIDs(t *testing.T) {
	ids := []string{
		"", "terminal", "con", "con-beta", "iterm2", "ghostty", "warp", "kitty",
		"alacritty", "wezterm", "rio", "x-terminal-emulator", "gnome-terminal",
		"konsole", "xfce4-terminal", "xterm", "windows-terminal", "pwsh", "cmd",
	}
	for _, id := range ids {
		if svg := resolveTerminalBrandIcon(id); svg == nil {
			t.Fatalf("resolveTerminalBrandIcon(%q) returned nil", id)
		}
	}
}

func TestClientsDockSeparatesLaunchAndClientsTabHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	f := seedSeparatedDockFixture(t, 1440, 900)

	cases := []struct {
		name      string
		actionLbl string
	}{
		{"Magpie", tr("services.magpie.action.open")},
		{"Codex", trf("services.card.clients_dock.connect_for", "client", "Codex")},
		{"Dima", trf("services.clients.action.launch", "client", "Dima")},
		{"Pi", trf("services.card.clients_dock.connect_for", "client", "Pi")},
	}
	actRects := make(map[string]ui.Rect, len(cases))
	detailRects := make(map[string]ui.Rect, len(cases))
	for _, tc := range cases {
		nameR := requireFind(t, f.tt, tc.name)
		actR := requireFind(t, f.tt, tc.actionLbl)
		detailR := requireFind(t, f.tt, trf("services.clients.action.details_for", "client", tc.name))
		assertHeightParity(t, tc.name+" action vs detail button", actR, detailR, 0.5)
		assertMidYParity(t, tc.name+" action vs detail button", actR, detailR, 0.5)
		t1Must(t, nameR.X+nameR.W < actR.X, "%s label overlaps action button: name=%+v act=%+v", tc.name, nameR, actR)
		t1Must(t, actR.X+actR.W < detailR.X, "%s action button overlaps detail button: act=%+v detail=%+v", tc.name, actR, detailR)
		actRects[tc.name] = actR
		detailRects[tc.name] = detailR
	}

	rdCapture(t, f.tt, "dock-v3-1440-zh-light.png", 1440, 900)

	f.tt.MoveTo(detailRects["Dima"].Center())
	f.tt.Advance(700 * time.Millisecond)
	f.tt.Frame()
	rdCapture(t, f.tt, "dock-v3-1440-zh-hover-detail.png", 1440, 900)

	f.tt.MoveTo(actRects["Dima"].Center())
	f.tt.Advance(700 * time.Millisecond)
	f.tt.Frame()
	rdCapture(t, f.tt, "dock-v3-1440-zh-hover-launch.png", 1440, 900)

	f.tt.MoveTo(ui.Point{X: 2, Y: 2})
	clickMatchedRole(t, f.tt, ui.RolePopUpButton, tr("services.clients.terminal.label"), true)
	advanceSettle(f.tt, 300*time.Millisecond)
	rdCapture(t, f.tt, "dock-v3-1440-zh-terminal-open.png", 1440, 900)
	f.tt.Key(0, ui.KeyEscape)
	f.tt.MoveTo(ui.Point{X: 2, Y: 2})
	advanceSettle(f.tt, 300*time.Millisecond)

	f.tt.SetDark(true)
	f.s.themeMode = core.ThemeDark
	f.s.bumpUIRev()
	settleFrames(f.tt)
	rdCapture(t, f.tt, "dock-v3-1440-zh-dark.png", 1440, 900)

	f.tt.SetDark(false)
	f.s.themeMode = core.ThemeLight
	f.s.bumpUIRev()
	settleFrames(f.tt)

	f.tt.ClickAt(requireFind(t, f.tt, "Dima").Center())
	f.tt.Frame()
	f.drain(t, "clicking dima info label does not navigate or launch")
	t1Must(t, f.s.selected == "overview" && f.s.servicesTab == servicesTabServices, "clicking info label navigated away: page=%q tab=%d", f.s.selected, f.s.servicesTab)
	t1Must(t, len(f.launched) == 0 && len(f.opened) == 0, "clicking info label triggered action: launched=%+v opened=%v", f.launched, f.opened)

	click(t, f.tt, trf("services.clients.action.launch", "client", "Dima"))
	f.drain(t, "direct launch dima stays on overview")
	t1Must(t, f.s.selected == "overview" && f.s.servicesTab == servicesTabServices, "launching dima navigated away: page=%q tab=%d", f.s.selected, f.s.servicesTab)
	t1Must(t, len(f.launched) == 1 && f.launched[0].id == "dima" && f.launched[0].opts.Terminal == "con-beta", "launched=%+v", f.launched)

	click(t, f.tt, tr("services.magpie.action.open"))
	f.drain(t, "direct open magpie stays on overview")
	t1Must(t, f.s.selected == "overview" && len(f.launched) == 2 && f.launched[1].id == "magpie", "launched=%+v", f.launched)

	click(t, f.tt, trf("services.clients.action.details_for", "client", "Dima"))
	f.drain(t, "detail button opens dima in clients tab")
	t1Must(t, f.s.selected == "services" && f.s.servicesTab == servicesTabClients && f.s.clients.detailID == "dima",
		"expected services/clients detail dima, got page=%q tab=%d detailID=%q", f.s.selected, f.s.servicesTab, f.s.clients.detailID)
	rdCapture(t, f.tt, "dock-v3-1440-clients-tab-light.png", 1440, 900)

	t.Run("many_agents_overflow_chip", func(t *testing.T) {
		fm := seedSeparatedDockFixture(t, 1440, 900)
		extraIDs := []struct{ id, name string }{
			{"dsh", "DSH"},
			{"claude", "Claude Code"},
			{"opencode", "OpenCode"},
			{"goose", "Goose"},
			{"aider", "Aider"},
			{"cline", "Cline"},
		}
		for _, item := range extraIDs {
			fm.extras = append(fm.extras, core.ClientStatus{
				ClientID: item.id, DisplayName: item.name, Kind: clientconnect.ClientKindCLI,
				Installed: true, Configured: true, Ready: true, UsesGateway: true, CanLaunch: true,
				Phase: clientconnect.PhaseReady,
			})
		}
		fm.s.probeClientsStatus(true)
		fm.drain(t, "probe 10 installed agents")
		moreLbl := trf("services.card.clients_dock.more_count", "count", 2)
		requireTexts(t, fm.tt, moreLbl, "Magpie", "Codex", "Dima", "Pi", "DSH", "Claude Code", "OpenCode", "Goose")
		requireNoTexts(t, fm.tt, "Aider", "Cline")
		rdCapture(t, fm.tt, "dock-v3-10agents-light.png", 1440, 900)

		click(t, fm.tt, moreLbl)
		fm.drain(t, "more chip navigates to clients tab")
		t1Must(t, fm.s.selected == "services" && fm.s.servicesTab == servicesTabClients, "expected services/clients tab from more chip")
	})

	t.Run("english_narrow_dual_col", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
		fe := seedSeparatedDockFixture(t, 1380, 900)
		for _, tc := range []struct {
			name      string
			actionLbl string
		}{
			{"Magpie", tr("services.magpie.action.open")},
			{"Codex", trf("services.card.clients_dock.connect_for", "client", "Codex")},
			{"Dima", trf("services.clients.action.launch", "client", "Dima")},
			{"Pi", trf("services.card.clients_dock.connect_for", "client", "Pi")},
		} {
			nameR := requireFind(t, fe.tt, tc.name)
			actR := requireFind(t, fe.tt, tc.actionLbl)
			detailR := requireFind(t, fe.tt, trf("services.clients.action.details_for", "client", tc.name))
			assertHeightParity(t, "en "+tc.name+" action vs detail", actR, detailR, 0.5)
			t1Must(t, nameR.X+nameR.W < actR.X && actR.X+actR.W < detailR.X, "en %s overlap: name=%+v act=%+v detail=%+v", tc.name, nameR, actR, detailR)
		}
		rdCapture(t, fe.tt, "dock-v3-1380-en-light.png", 1380, 900)
	})
}
