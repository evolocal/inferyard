package pages

import (
	"slices"
	"testing"

	"inferyard/internal/clientconnect"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestClientsTerminalSelectionAcrossBarDetailAndDockHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	f := newClientsFixture(t)
	f.magpie.ProviderConfigured = false
	f.routes = []core.GatewayRoute{
		{ModelID: "qwen3-8b", UpstreamModel: "qwen3-8b", DisplayName: "Qwen3 8B", Scope: "local", ContextWindow: 65536, IsCurrent: true},
	}
	f.extras = []core.ClientStatus{
		{
			ClientID: "dima", DisplayName: "Dima", Kind: clientconnect.ClientKindCLI,
			Installed: true, Configured: true, Ready: true, UsesGateway: true, CanLaunch: true,
			Phase: clientconnect.PhaseReady, LaunchSnippet: "inferyard launch dima",
			PrimaryAction: core.ClientConnectAction{Kind: clientconnect.ActionLaunch, LabelKey: "client.action.launch"},
		},
		{
			ClientID: "codex", DisplayName: "Codex", Kind: clientconnect.ClientKindCLI,
			Installed: true, Configured: true, Ready: true, UsesGateway: true, CanConfigure: true, CanLaunch: true,
			Phase: clientconnect.PhaseReady, LaunchSnippet: "inferyard launch codex",
			PrimaryAction: core.ClientConnectAction{Kind: clientconnect.ActionLaunch, LabelKey: "client.action.launch"},
		},
	}

	installed := []core.ClientTerminalApp{
		{ID: "terminal", DisplayName: "Terminal", Path: "/System/Applications/Utilities/Terminal.app", IsDefault: true},
		{ID: "iterm2", DisplayName: "iTerm2", Path: "/Applications/iTerm.app"},
		{ID: "ghostty", DisplayName: "Ghostty", Path: "/Applications/Ghostty.app"},
	}
	savedPref := "iterm2"
	var savedHistory []string
	f.s.clients.terminals.detectFn = func() []core.ClientTerminalApp { return slices.Clone(installed) }
	f.s.clients.terminals.loadPrefFn = func() string { return savedPref }
	f.s.clients.terminals.savePrefFn = func(id string) { savedPref = id; savedHistory = append(savedHistory, id) }

	svc := runningStandaloneSvc("svc-qwen", "Qwen3-8B-Q4.gguf", "llama.cpp · Metal", "llama-cpp", 65536, 8081)
	f.s.managedServices, f.s.engineState = []core.EngineState{svc}, svc
	f.focus(t, "initial services view with agent dock")
	requireTexts(t, f.tt, tr("services.clients.terminal.label"), "iTerm2")

	rlSelectOption(t, f.tt, tr("services.clients.terminal.label"), "Ghostty")
	t1Must(t, f.s.effectiveClientTerminal() == "ghostty" && savedPref == "ghostty", "dock selection=%q saved=%q", f.s.effectiveClientTerminal(), savedPref)

	click(t, f.tt, trf("services.tab.clients_count", "count", 2))
	f.drain(t, "switch to clients tab")
	requireTexts(t, f.tt, tr("services.clients.terminal.label"), "Ghostty")

	click(t, f.tt, trf("services.clients.action.launch", "client", "Dima"))
	f.drain(t, "launch dima with ghostty")
	t1Must(t, len(f.launched) == 1 && f.launched[0].id == "dima" && f.launched[0].opts.Terminal == "ghostty", "launched=%+v", f.launched)

	overlayClickSettle(t, f.tt, trf("services.clients.action.details_for", "client", "Codex"))
	requireTexts(t, f.tt, tr("services.clients.terminal.detail_label"))

	rlSelectOption(t, f.tt, tr("services.clients.terminal.detail_label"), "Terminal")
	t1Must(t, f.s.effectiveClientTerminal() == "terminal" && savedPref == "terminal", "detail selection=%q saved=%q", f.s.effectiveClientTerminal(), savedPref)

	click(t, f.tt, trf("services.clients.action.launch", "client", "Codex"))
	f.drain(t, "launch codex with terminal")
	t1Must(t, len(f.launched) == 2 && f.launched[1].id == "codex" && f.launched[1].opts.Terminal == "terminal", "launched=%+v", f.launched)

	autoOpt := trf("services.clients.terminal.auto_with_name", "terminal", "Terminal")
	rlSelectOption(t, f.tt, tr("services.clients.terminal.detail_label"), autoOpt)
	t1Must(t, f.s.effectiveClientTerminal() == "" && savedPref == "", "auto selection=%q saved=%q", f.s.effectiveClientTerminal(), savedPref)
	t1Must(t, slices.Equal(savedHistory, []string{"ghostty", "terminal", ""}), "savedHistory=%v", savedHistory)

	f.s.setSelectedClientTerminal("ghostty")
	installed = []core.ClientTerminalApp{
		{ID: "terminal", DisplayName: "Terminal", Path: "/System/Applications/Utilities/Terminal.app", IsDefault: true},
	}
	f.s.probeClientTerminals(true)
	t1Must(t, f.s.effectiveClientTerminal() == "", "uninstalled terminal must fall back to empty default, got %q", f.s.effectiveClientTerminal())
}
