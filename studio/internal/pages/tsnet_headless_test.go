package pages

import (
	"context"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/remote"
)

func TestTSNetSettingsAndAddNodeHeadless(t *testing.T) {
	t.Run("settings_toggle_login_and_logout", func(t *testing.T) {
		s := seedHeadlessNodesState("settings", false)
		s.nodes.tsnetStatus = remote.TSNetStatus{State: remote.TSNetStateDisabled}

		var gotCfg []remote.TSNetConfig
		var openedURL string
		var logoutCalls int

		s.openExternalFn = func(u string) error {
			openedURL = u
			return nil
		}
		s.nodes.tsnetConfigureFn = func(cfg remote.TSNetConfig) (remote.TSNetStatus, *core.ApiError) {
			gotCfg = append(gotCfg, cfg)
			if cfg.Enabled {
				return remote.TSNetStatus{
					Enabled: true,
					State:   remote.TSNetStateNeedsLogin,
					AuthURL: "https://login.tailscale.com/a/studio-settings",
				}, nil
			}
			return remote.TSNetStatus{State: remote.TSNetStateDisabled}, nil
		}
		s.nodes.tsnetLogoutFn = func(context.Context) (remote.TSNetStatus, *core.ApiError) {
			logoutCalls++
			return remote.TSNetStatus{State: remote.TSNetStateDisabled}, nil
		}

		tt := renderThemed(s.networkSettingsView, 980, 1600)
		t.Cleanup(tt.Close)
		settleFrames(tt)
		requireTexts(t, tt, tr("settings.tsnet.title"), tr("settings.tsnet.badge.disabled"))

		// Enable embedded Tailscale via Settings switch.
		click(t, tt, tr("settings.tsnet.switch_label"))
		settleFrames(tt)
		if len(gotCfg) != 1 || !gotCfg[0].Enabled {
			t.Fatalf("expected ConfigureTSNet(Enabled: true), got %+v", gotCfg)
		}
		requireTexts(t, tt, tr("settings.tsnet.badge.needs_login"), tr("settings.tsnet.action.login"))

		// Open Tailscale auth URL in browser and copy auth URL.
		click(t, tt, tr("settings.tsnet.action.login"))
		settleFrames(tt)
		if openedURL != "https://login.tailscale.com/a/studio-settings" {
			t.Fatalf("openExternalFn got %q", openedURL)
		}
		click(t, tt, tr("settings.tsnet.action.copy_login"))
		settleFrames(tt)
		if tt.Clipboard() != "https://login.tailscale.com/a/studio-settings" {
			t.Fatalf("clipboard = %q, want login URL", tt.Clipboard())
		}

		// Transition to connected -> IPv4 badge & logout action appear.
		s.nodes.tsnetStatus = remote.TSNetStatus{
			Enabled:     true,
			State:       remote.TSNetStateConnected,
			IPv4:        "100.64.9.10",
			DNSName:     "mac-hub.tail.ts.net",
			Account:     "dev@example.com",
			TailnetName: "example.ts.net",
		}
		settleFrames(tt)
		requireTexts(t, tt, trf("settings.tsnet.badge.connected_ip", "ip", "100.64.9.10"), "mac-hub.tail.ts.net", tr("settings.tsnet.action.logout"))

		click(t, tt, tr("settings.tsnet.action.logout"))
		settleFrames(tt)
		if logoutCalls != 1 || s.nodes.tsnetStatus.State != remote.TSNetStateDisabled {
			t.Fatalf("logoutCalls=%d status=%+v", logoutCalls, s.nodes.tsnetStatus)
		}
	})

	t.Run("add_node_dialog_tsnet_tab_states", func(t *testing.T) {
		s := seedHeadlessNodesState("overview", false)
		s.nodes.activeID, s.nodes.addOpen, s.nodes.pairMode = core.LocalNodeID, true, 2
		s.nodes.tsnetStatus = remote.TSNetStatus{State: remote.TSNetStateDisabled}
		now := time.Now()
		tsCmd := "inferyardd node join 839-204 --tsnet --hub 100.64.9.10:48855 --ca-sha256 " + strings.Repeat("ab", 32)
		s.nodes.pairing = &remote.PairingSession{
			Code:          "839204",
			FormattedCode: "839-204",
			CLICommand:    "inferyardd node join 839-204",
			TSNetAddrs:    []string{"100.64.9.10:48855"},
			TSNetCommand:  tsCmd,
			CreatedAt:     now,
			ExpiresAt:     now.Add(5 * time.Minute),
		}

		var enabledCalls int
		var openedURL string
		s.openExternalFn = func(u string) error { openedURL = u; return nil }
		s.nodes.tsnetConfigureFn = func(cfg remote.TSNetConfig) (remote.TSNetStatus, *core.ApiError) {
			if cfg.Enabled {
				enabledCalls++
				return remote.TSNetStatus{
					Enabled: true,
					State:   remote.TSNetStateNeedsLogin,
					AuthURL: "https://login.tailscale.com/a/add-node",
				}, nil
			}
			return remote.TSNetStatus{State: remote.TSNetStateDisabled}, nil
		}

		tt := renderThemed(s.view, 1200, 1800)
		t.Cleanup(tt.Close)
		settleFrames(tt)

		// Disabled state shows one-click enable button.
		requireTexts(t, tt, tr("nodes.pairing.tsnet_enable_action"))
		overlayClickSettle(t, tt, tr("nodes.pairing.tsnet_enable_action"))
		if enabledCalls != 1 {
			t.Fatalf("enabledCalls = %d, want 1", enabledCalls)
		}

		// NeedsLogin state shows browser login CTA.
		requireTexts(t, tt, tr("nodes.pairing.tsnet_needs_login"), tr("settings.tsnet.action.login"))
		overlayClickSettle(t, tt, tr("settings.tsnet.action.login"))
		if openedURL != "https://login.tailscale.com/a/add-node" {
			t.Fatalf("openedURL = %q", openedURL)
		}

		// Connected state displays ready-to-copy cross-network join command.
		s.nodes.tsnetStatus = remote.TSNetStatus{
			Enabled:    true,
			State:      remote.TSNetStateConnected,
			IPv4:       "100.64.9.10",
			DNSName:    "mac-hub.tail.ts.net",
			ListenAddr: "100.64.9.10:48855",
		}
		settleFrames(tt)
		requireTexts(t, tt, tsCmd, "100.64.9.10:48855")
		overlayClickSettle(t, tt, tr("nodes.pairing.copy"))
		if tt.Clipboard() != tsCmd {
			t.Fatalf("copied tsnet command = %q, want %q", tt.Clipboard(), tsCmd)
		}
	})

	t.Run("add_node_dialog_loading_with_nil_pairing_session", func(t *testing.T) {
		for _, mode := range []int{0, 1, 2} {
			s := seedHeadlessNodesState("overview", false)
			s.nodes.activeID, s.nodes.addOpen, s.nodes.pairMode = core.LocalNodeID, true, mode
			s.nodes.pairing, s.nodes.pairingLoading = nil, true
			s.nodes.tsnetStatus = remote.TSNetStatus{State: remote.TSNetStateDisabled}

			tt := renderThemed(s.view, 1200, 1800)
			settleFrames(tt)
			requireTexts(t, tt, tr("nodes.dialog.title"), tr("common.dots.loading"))
			tt.Close()
		}
	})
}
