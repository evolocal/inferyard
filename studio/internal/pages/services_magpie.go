package pages

import (
	"cmp"
	"context"
	"net/url"
	"slices"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

type (
	magpieConnectState struct {
		detecting, checked, opening, dialogOpen, openFailed bool
		seq                                                 uint64
		lastStatus                                          core.MagpieStatus
	}
	magpiePhase string
	// magpiePhaseView is what the dialog says in one phase: a badge and a sentence.
	// The phase's single next step is chosen in magpiePrimaryAction.
	magpiePhaseView struct {
		badge, text string
		kind        design.StateKind
	}
)

const (
	magpieMissing        magpiePhase = "missing"
	magpieGatewayDown    magpiePhase = "gateway_down"
	magpieConnect        magpiePhase = "connect"
	magpieUpdate         magpiePhase = "update"
	magpieDisabled       magpiePhase = "disabled"
	magpiePluginDisabled magpiePhase = "plugin_disabled"
	magpiePluginSignIn   magpiePhase = "plugin_sign_in"
	magpieNotRunning     magpiePhase = "not_running"
	magpieNoModel        magpiePhase = "no_model"
	magpiePluginStale    magpiePhase = "plugin_stale"
	magpieReady          magpiePhase = "ready"
	magpiePluginReady    magpiePhase = "plugin_ready"
)

var magpiePhaseViews = map[magpiePhase]magpiePhaseView{
	magpieMissing:        {"services.magpie.status.not_found", "services.magpie.text.missing", design.StateNeutral},
	magpieGatewayDown:    {"services.magpie.status.gateway_unavailable", "services.magpie.text.gateway_unavailable", design.StateWarning},
	magpieConnect:        {"services.magpie.status.needs_connect", "services.magpie.text.connect", design.StateInfo},
	magpieUpdate:         {"services.magpie.status.needs_update", "services.magpie.text.update", design.StateWarning},
	magpieDisabled:       {"services.magpie.status.disabled", "services.magpie.text.disabled", design.StateWarning},
	magpiePluginDisabled: {"services.magpie.status.disabled", "services.magpie.text.plugin_disabled", design.StateWarning},
	magpiePluginSignIn:   {"services.magpie.status.needs_sign_in", "services.magpie.text.plugin_sign_in", design.StateWarning},
	magpieNotRunning:     {"services.magpie.status.not_running", "services.magpie.text.not_running", design.StateWarning},
	magpieNoModel:        {"services.magpie.status.ready", "services.magpie.text.no_model", design.StateSuccess},
	magpiePluginStale:    {"services.magpie.status.models_outdated", "services.magpie.text.plugin_stale", design.StateWarning},
	magpieReady:          {"services.magpie.status.ready", "services.magpie.text.ready", design.StateSuccess},
	magpiePluginReady:    {"services.magpie.status.ready", "services.magpie.text.plugin_ready", design.StateSuccess},
}

func (p magpiePhase) connected() bool {
	return p == magpieReady || p == magpiePluginReady || p == magpieNoModel
}

func (p magpiePhase) needsRepair() bool {
	return p == magpieUpdate || p == magpieDisabled || p == magpiePluginDisabled || p == magpiePluginSignIn
}

// introducesMagpie reports whether the user may not know yet what Magpie is for.
func (p magpiePhase) introducesMagpie() bool { return p == magpieMissing || p == magpieConnect }

func magpiePhaseOf(st core.MagpieStatus, routes []core.GatewayRoute) magpiePhase {
	switch {
	case !st.Installed && !st.Running:
		return magpieMissing
	case st.PluginOff:
		return magpiePluginDisabled
	case st.ViaPlugin && !st.PluginSignedIn:
		return magpiePluginSignIn
	case !st.ViaPlugin && trim(st.GatewayError) != "":
		return magpieGatewayDown
	case !st.ProviderConfigured:
		return magpieConnect
	case !st.ProviderEnabled:
		return magpieDisabled
	case !st.ViaPlugin && (!st.ProviderURLMatches || !st.ProviderCurrentExposed):
		return magpieUpdate
	case !st.Running:
		return magpieNotRunning
	case len(routes) == 0:
		return magpieNoModel
	case st.ProviderCurrentExposed:
		return magpieReady
	case len(st.PluginModels(routes).Missing) > 0:
		return magpiePluginStale
	}
	return magpiePluginReady
}

func (s *viewState) magpiePhase() magpiePhase {
	return magpiePhaseOf(s.magpie.lastStatus, s.gatewayStatusSnapshot().Routes)
}

// magpieText names the models involved, since what Magpie shows depends on what is
// running: "current" always works, while a plugin without it shows real model names.
func (s *viewState) magpieText(phase magpiePhase) string {
	key, routes := magpiePhaseViews[phase].text, s.gatewayStatusSnapshot().Routes
	models := s.magpie.lastStatus.PluginModels(routes)
	switch phase {
	case magpieReady:
		current := max(0, slices.IndexFunc(routes, func(r core.GatewayRoute) bool { return r.IsCurrent }))
		return trf(key, "model", gatewayRouteName(routes[current]))
	case magpiePluginReady:
		return trf(key, "models", strings.Join(models.Usable, ", "))
	case magpiePluginStale:
		return trf(key, "models", strings.Join(models.Missing, ", "))
	}
	return tr(key)
}

func gatewayRouteName(r core.GatewayRoute) string {
	return cmp.Or(trim(r.DisplayName), trim(r.ModelID))
}

// magpieUsesGateway reports whether tools may be calling local models through Magpie
// and Studio's gateway. The plugin does so only for "current".
func (s *viewState) magpieUsesGateway() bool {
	st := s.magpie.lastStatus
	return st.ProviderConfigured && st.ProviderEnabled && (!st.ViaPlugin || st.ProviderCurrentExposed)
}

// setGatewayStatus is the one way a refresh replaces the gateway state, so a switch is
// noticed whichever refresh sees it first.
func (s *viewState) setGatewayStatus(next core.GatewayStatus) {
	s.noteCurrentModelSwitch(s.gatewayStatus, next)
	s.gatewayStatus = next
}

// noteCurrentModelSwitch tells the user when "current" moved to another model on its
// own, as a newly started model takes it over while the former one still runs.
func (s *viewState) noteCurrentModelSwitch(prev, next core.GatewayStatus) {
	was, now := prev.CurrentTarget, next.CurrentTarget
	if was == nil || now == nil || was.TargetKey == now.TargetKey || !gatewayHasRoute(next, was.TargetKey) {
		return
	}
	if s.magpieUsesGateway() {
		s.enqueueStatusToast(l10n.TRf("services.magpie.toast.current_moved", "model", gatewayRouteName(*now)))
	}
}

// magpieStoppedModels are models Magpie still offers although they no longer run.
func (s *viewState) magpieStoppedModels(phase magpiePhase) []string {
	if st := s.magpie.lastStatus; st.ViaPlugin && (phase.connected() || phase == magpiePluginStale) {
		return st.PluginModels(s.gatewayStatusSnapshot().Routes).Stopped
	}
	return nil
}

// startMagpieConnect opens the dialog: at once when the state is already known,
// otherwise as soon as the first check returns.
func (s *viewState) startMagpieConnect() {
	mp := &s.magpie
	mp.openFailed = false
	mp.dialogOpen, mp.opening = mp.dialogOpen || mp.checked, !mp.checked
	s.probeMagpieStatus()
}

func (s *viewState) recheckMagpie() {
	s.magpie.openFailed = false
	s.probeMagpieStatus()
}

func (s *viewState) probeMagpieStatus() {
	mp := &s.magpie
	if mp.detecting {
		return
	}
	mp.detecting, mp.seq = true, mp.seq+1
	seq, detect := mp.seq, s.detectMagpieFn
	if detect == nil {
		detect = s.service.DetectMagpie
	}
	runAsyncUI(s, s.ctx, detect, func(st core.MagpieStatus) {
		if mp.seq != seq {
			return
		}
		mp.detecting, mp.checked, mp.lastStatus = false, true, st
		mp.dialogOpen, mp.opening = mp.dialogOpen || mp.opening, false
		mp.openFailed = mp.openFailed && !s.magpiePhase().connected()
	})
}

// refreshVisibleMagpieStatus re-checks quietly when the state is on screen, so
// coming back from Magpie shows the result without a manual refresh.
func (s *viewState) refreshVisibleMagpieStatus() {
	visible := s.selected == "services" || s.serviceUsage.open || s.magpie.dialogOpen
	if visible && !s.isHeadlessView() && (s.service != nil || s.detectMagpieFn != nil) {
		s.probeMagpieStatus()
	}
}

// refreshMagpieOnFocus also makes the first check, whatever the page, so notices about
// Magpie do not depend on the Services page having been opened.
func (s *viewState) refreshMagpieOnFocus() {
	if !s.magpie.checked && s.service != nil {
		s.probeMagpieStatus()
		return
	}
	s.refreshVisibleMagpieStatus()
}

func (s *viewState) openMagpieURL(raw, okKey, errKey string) {
	u, err := url.Parse(trim(raw))
	if err != nil || (u.Scheme != "magpie" && (u.Scheme != "https" || u.Host == "")) {
		return
	}
	done := func(err error) {
		s.magpie.openFailed = err != nil && u.Scheme == "magpie"
		if err != nil {
			s.enqueueErrorToast(l10n.TR(errKey))
		} else {
			s.enqueueStatusToast(l10n.TR(okKey))
		}
		s.notify()
	}
	if s.openExternalFn != nil {
		done(s.openExternalFn(u.String()))
		return
	}
	ui.Current().OpenURLThen(u.String(), done)
}

func (s *viewState) openInMagpie(link string) func() {
	return func() {
		s.openMagpieURL(link, "services.magpie.toast.opened", "services.magpie.toast.open_failed")
	}
}

func (s *viewState) launchMagpie() {
	command, launch := s.magpie.lastStatus.LaunchCommand, s.launchMagpieFn
	if launch == nil {
		launch = core.LaunchMagpie
	}
	runAsyncUI(s, s.ctx, func(context.Context) error { return launch(command) }, func(err error) {
		s.magpie.openFailed = err != nil
		if err != nil {
			s.enqueueErrorToast(l10n.TR("services.magpie.toast.open_failed"))
			return
		}
		s.enqueueStatusToast(l10n.TR("services.magpie.toast.opened"))
	})
}

func (s *viewState) magpieGatewayURL() string {
	return cmp.Or(trim(s.magpie.lastStatus.GatewayBaseURL), trim(s.gatewayStatusSnapshot().BaseURL))
}

func (s *viewState) renderMagpieConnectTrigger(key string) {
	if s.magpie.opening {
		secondaryActionButton(tr("services.magpie.connect"), true).Key(key + "-busy").Style(svcNoShr).Disabled(true)
		return
	}
	label, icon := "services.magpie.connect", magpieBrandIcon
	if s.magpie.checked {
		phase := s.magpiePhase()
		if phase.connected() {
			label, icon = "services.magpie.connected", remixicon.Check
		} else if phase.needsRepair() {
			label = "services.magpie.repair"
		} else if phase == magpiePluginStale {
			label = "services.magpie.refresh_models"
		} else if phase == magpieNotRunning {
			label = "services.magpie.not_running"
		}
	}
	leadingIconButton(design.ButtonOutline, icon, tr(label)).Key(key).Style(svcNoShr).OnClick(s.act(s.startMagpieConnect))
}

func (s *viewState) magpieDrawerSection() {
	t := design.TokensOf()
	g := t.Space.Rel
	vStack(g.Atomic, func() {
		svcH(g.Tight, func() {
			vGrow(g.Atomic, func() {
				heading(tr("services.magpie.drawer.title"), 3).Style(svcMin0)
				prettyText(tr("services.magpie.purpose")).Style(sy.FontSize(t.Type.Caption), sy.TextColor(t.Color.FgSecondary))
			}).Style(svcMin0)
		}, func() { s.renderMagpieConnectTrigger("usage-magpie-connect") })
	}).Key("service-usage-magpie")
}

func (s *viewState) magpieConnectDialog() {
	title := tr("services.magpie.dialog.title")
	studioDialogWidth(&s.magpie.dialogOpen, design.DialogOptions{Label: title}, currentTheme().Space(120), func(panel ui.Element) {
		panel.Key("magpie-connect-dialog")
		t, phase := design.TokensOf(), s.magpiePhase()
		g, view := t.Space.Rel, magpiePhaseViews[phase]
		header := func() {
			svcH(g.Group, func() {
				brandIconBox(32, t.Radius.SM, func() {
					ui.Icon(magpieBrandIcon()).Style(sy.Width(20), sy.Height(20), svcNoShr, sy.TextColor(t.Color.FgPrimary))
				})
			}, func() {
				vGrow(g.Atomic, func() {
					heading(title, 2)
					svcTxt(tr(view.badge), t.Type.Caption, design.StateScale(view.kind).Fg)
				})
			}, func() {
				refreshIconButton(tr("services.magpie.action.recheck"), s.magpie.detecting).Key("magpie-recheck").Disabled(s.magpie.detecting).OnClick(s.act(s.recheckMagpie))
			})
		}
		body := func() {
			if phase.introducesMagpie() {
				prettyText(tr("services.magpie.purpose")).Key("magpie-purpose").Style(sy.FontSize(t.Type.Body), sy.TextColor(t.Color.FgSecondary))
			}
			prettyText(s.magpieText(phase)).Key("magpie-text").Role(ui.RoleStatus).Style(sy.FontSize(t.Type.Body), sy.TextColor(t.Color.FgPrimary))
			if stopped := s.magpieStoppedModels(phase); len(stopped) > 0 {
				prettyText(trf("services.magpie.stopped_models", "models", strings.Join(stopped, ", "))).Key("magpie-stopped").Style(sy.FontSize(t.Type.Caption), sy.TextColor(t.Color.FgSecondary))
			}
			if phase == magpieGatewayDown {
				compactNotice(design.StateWarning, trim(s.magpie.lastStatus.GatewayError))
			}
			if s.magpie.openFailed {
				compactNotice(design.StateWarning, tr("services.magpie.dialog.open_failed_hint"))
			}
			if st := s.magpie.lastStatus; !st.ViaPlugin && trim(st.GatewayError) == "" && phase != magpieMissing {
				design.FoldKeyed("magpie-advanced", tr("services.magpie.advanced"), s.magpieAdvanced)
			}
		}
		design.DialogScrollScaffold("dlg-scroll-magpie-connect", header, body, func() { s.magpieDialogActions(phase) })
	})
}

func (s *viewState) magpieAdvanced() {
	t, gw := design.TokensOf(), s.magpieGatewayURL()
	ui.Column().Key("magpie-info-box").Style(svcFill0, sy.Gap(t.Space.Rel.Tight), sy.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
		s.serviceCopyRow("magpie-gw-row", tr("services.magpie.gateway_label"), gw, "", "magpie-copy-gw", tr("services.magpie.action.copy_gateway"), "", t.Type.Body, t.Color.FgSecondary, s.svcCp(gw, "services.magpie.toast.gateway_copied"))
	})
}

// magpieDialogActions offers the phase's one next step beside closing the dialog.
func (s *viewState) magpieDialogActions(phase magpiePhase) {
	finished := phase == magpieReady || phase == magpiePluginReady
	button(tr(pick(finished, "services.magpie.action.done", "common.close"))).Key("magpie-close").OnClick(s.act(func() { s.magpie.dialogOpen = false }))
	primary := func(labelKey string, onClick func()) {
		leadingIconButton(design.ButtonPrimary, magpieBrandIcon, tr(labelKey)).Key("magpie-primary").OnClick(onClick)
	}
	switch phase {
	case magpieMissing:
		trailingIconButton(design.ButtonPrimary, tr("services.magpie.action.download"), remixicon.ArrowUpRight).Key("magpie-primary").OnClick(func() {
			s.openMagpieURL(core.MagpieWebsiteURL, "services.magpie.toast.website_opened", "services.magpie.toast.website_failed")
		})
	case magpieConnect:
		primary("services.magpie.action.connect", s.openInMagpie(core.MagpieImportDeepLink(s.magpieGatewayURL())))
	case magpieUpdate:
		primary("services.magpie.action.update", s.openInMagpie(core.MagpieImportDeepLink(s.magpieGatewayURL())))
	case magpiePluginDisabled, magpiePluginSignIn:
		primary("services.magpie.action.open_plugin", s.openInMagpie(core.MagpiePluginLink))
	case magpieNoModel:
		canOpen, _ := s.activeLauncherStatus()
		leadingIconButton(design.ButtonPrimary, remixicon.Plus, tr("common.action.start_model")).Key("magpie-primary").Disabled(!canOpen || s.busy).OnClick(s.act(func() {
			s.magpie.dialogOpen, s.serviceUsage.open = false, false
			s.openServiceParamsDrawerForNew()
		}))
	case magpieDisabled, magpieNotRunning, magpiePluginStale, magpieReady, magpiePluginReady:
		if len(s.magpie.lastStatus.LaunchCommand) > 0 {
			primary("services.magpie.action.open", s.launchMagpie)
		}
	}
}
