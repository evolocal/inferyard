package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

type discoveredEntry struct {
	service  inferyard.DiscoveredService
	endpoint inferyard.DiscoveredEndpoint
}

func (s *viewState) refreshDiscovery() {
	if s.discovering {
		return
	}
	s.engineState, s.discovering = s.service.Engine(), true
	cliKey, ctx := s.discoveryCLI, s.nodeContext()
	go func() {
		result, e := s.service.Discover(ctx)
		if ctx.Err() != nil {
			return
		}
		s.updateViewIfActive(func() {
			if cliKey != s.discoveryCLI {
				s.discovering = false
				s.refreshDiscovery()
				return
			}
			s.discovery, s.discoveryError, s.discovering, s.discoveryLoaded = result, e, false, true
		})
	}()
}

func (s *viewState) managedServiceActive() bool { return len(s.activeManagedServices()) > 0 }

func (s *viewState) managedEndpoint(service inferyard.DiscoveredService, endpoint inferyard.DiscoveredEndpoint) bool {
	if endpoint.AmbiguousListener {
		return false
	}
	for _, st := range s.activeManagedServices() {
		if st.Pid <= 0 || service.PID != st.Pid {
			continue
		}
		if (st.Endpoint != "" && endpoint.URL == st.Endpoint) || func() bool { u, ok := serviceLocalURL(st); return ok && endpoint.URL == u }() {
			return true
		}
	}
	return false
}

func (s *viewState) externalDiscoveredEntries() []discoveredEntry {
	var entries []discoveredEntry
	for _, service := range s.discovery.Services {
		for _, endpoint := range service.Endpoints {
			if endpoint.Models != nil && !s.managedEndpoint(service, endpoint) {
				entries = append(entries, discoveredEntry{service: service, endpoint: endpoint})
			}
		}
	}
	return entries
}

func (s *viewState) discoveryEmptyMessage() string {
	if !s.discoveryLoaded {
		return tr("engine.discovery.not_loaded")
	}
	return tr(pick(s.managedServiceActive(), "engine.discovery.none_other_found", "engine.discovery.none_found"))
}

func (s *viewState) managedServiceView() {
	state := s.engineState
	switch {
	case s.managedServiceActive():
		heading(tr("engine.service.managed_heading"), 3)
		ui.Text(trf("engine.service.state_line", "state", stateLabel(state.State)))
	case state.State == "orphaned":
		heading(tr("engine.service.orphan_heading"), 3)
		compactNotice(design.StateWarning, tr("engine.service.orphan_notice"))
	default:
		ui.Text(tr("engine.service.none_managed")).Style(style.TextColor(design.TokensOf().Color.FgSecondary))
		return
	}
	keyValueRow(tr("common.source"), engineOriginLabel(state.Origin), false)
	if state.Origin == core.EngineOriginStandalone {
		if state.Model != "" {
			keyValueRow(tr("common.model"), displayName(state.Model), false)
		}
		if ctxStr := formatContextTokens(state.ContextSize); ctxStr != "" {
			keyValueRow(tr("common.context"), ctxStr, true)
		}
	} else if state.Candidate != "" {
		keyValueRow(tr("engine.service.candidate_label"), displayName(state.Candidate), false)
	}
	if state.Pid > 0 {
		keyValueRow("PID", fmt.Sprintf("%d", state.Pid), true)
	}
	if state.Endpoint != "" {
		keyValueRow(tr("common.service_endpoint"), loopbackEndpoint(state.Endpoint), true)
	}
	if s.managedServiceActive() {
		design.TooltipGroup(ui.Row().Style(style.Wrap(true), style.Align(style.Center), style.Gap(design.TokensOf().Space.Rel.Tight)), func() {
			if _, ok := validLoopbackURL(state.Endpoint); ok {
				outlineIconButton(remixicon.Copy, tr("engine.action.copy_endpoint")).OnClick(func() { s.copyEngineEndpoint(state.Endpoint) })
			}
			if _, canOpen, _ := engineWebUIInfo(state); canOpen {
				outlineIconButton(remixicon.ExternalLink, tr("common.action.open_web_ui")).OnClick(func() { s.openEngineWebUI(state.Endpoint) })
			}
			if state.LogPath != "" {
				outlineIconButton(remixicon.FileText, tr("common.action.open_log")).OnClick(func() { s.openEngineCardLog(state.LogPath) })
			}
			dangerIconButton(remixicon.Square, tr("common.stop")).Disabled(state.State == "stopping" || s.roundWorkActive() || s.busy).OnClick(func() {
				s.stopStandaloneService()
				s.notify()
			})
		})
	}
}

func (s *viewState) discoveryBody(bindable bool) {
	s.managedServiceView()
	t := design.TokensOf()
	refreshBtn := func() {
		refreshIconButton(tr("engine.discovery.refresh"), s.discovering).Disabled(s.discovering || s.busy).OnClick(func() {
			s.refreshDiscovery()
			s.notify()
		})
	}
	collapseReveal("disc-body-err", s.discoveryError != nil, t.Space.Rel.Atomic, func() {
		errorView(s.discoveryError)
	})
	entries := s.externalDiscoveredEntries()
	ui.Column().Key("disc-body-content").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight), sizeHeightTransition()).Children(func() {
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			slot := ui.Box().Key("disc-body-empty-slot").Style(style.Grow(1), style.MinWidth(0), style.MinHeight(captionLineHeight()*2))
			if len(entries) == 0 && s.discoveryError == nil && !s.discovering {
				slot.Children(func() {
					ui.Text(s.discoveryEmptyMessage()).Style(style.TextColor(t.Color.FgSecondary))
				})
			}
			refreshBtn()
		})
		collapseReveal("disc-body-entries", len(entries) > 0, t.Space.Rel.Tight, func() {
			design.FoldKeyed("disc-compatible-fold", tr("engine.discovery.compatible_fold"), func() {
				for _, entry := range entries {
					s.compatibleEndpointView(entry.service, entry.endpoint, bindable)
				}
			})
		})
	})
}

func (s *viewState) compatibleEndpointView(service inferyard.DiscoveredService, endpoint inferyard.DiscoveredEndpoint, bindable bool) {
	ui.Column().Key(fmt.Sprintf("service-%d-%s", service.PID, endpoint.URL)).Style(style.Gap(design.TokensOf().Space.Rel.Tight)).Children(func() {
		heading(displayName(service.ProcessName), 3)
		ui.Textf("PID %d · %s", service.PID, endpoint.URL).Style(style.FontFeatures("tnum"))
		if endpoint.Health == nil {
			ui.Text(tr("engine.discovery.health_missing"))
		} else {
			ui.Text(trf("engine.discovery.health_value", "status", *endpoint.Health))
		}
		if endpoint.AmbiguousListener {
			warningBanner(tr("engine.discovery.ambiguous_listener"))
		}
		if endpoint.Reason != nil {
			ui.Text(human(*endpoint.Reason))
		}
		design.FoldKeyed(fmt.Sprintf("compat-models-fold-%d-%s", service.PID, endpoint.URL),
			trf("engine.discovery.model_catalog_count", "count", fmt.Sprintf("%d", len(endpoint.Models))), func() {
				renderDiscoveredModelIDList(fmt.Sprintf("compat-models-%d-%s", service.PID, endpoint.URL), endpoint.Models, design.TokensOf().Type.Body)
			})
		if bindable {
			button(tr("engine.discovery.bind")).Disabled(s.busy || s.discovering || !s.bindingPhase()).
				OnClick(func() {
					s.bindDiscovered(service.PID, endpoint.URL)
					s.notify()
				})
		}
	})
}

func (s *viewState) discoveredServicesSection() {
	t := design.TokensOf()
	collapseReveal("discovered-svc-err", s.discoveryError != nil, t.Space.Rel.Atomic, func() { errorView(s.discoveryError) })
	entries := s.externalDiscoveredEntries()
	collapseReveal("discovered-svc-list", len(entries) > 0, t.Space.Rel.Group, func() {
		design.ApplyMaterial(ui.Column().Key("discovered-svc-group").Style(style.Width(style.Fill), style.Padding(t.Card.Padding), style.Gap(t.Space.Rel.Group)), design.MaterialCard).Children(func() {
			for idx, entry := range entries {
				if idx > 0 {
					cardDivider()
				}
				s.renderDiscoveredServiceRow(entry.service, entry.endpoint)
			}
		})
	})
	collapseReveal("discovered-svc-empty", len(entries) == 0 && s.discoveryError == nil, t.Space.Rel.Atomic, func() {
		ui.Box().Key("discovered-svc-empty-slot").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(captionLineHeight()*2), sizeHeightTransition()).Children(func() {
			if !s.discovering {
				secondaryCaption(s.discoveryEmptyMessage())
			}
		})
	})
}

func (s *viewState) renderDiscoveredServiceRow(service inferyard.DiscoveredService, endpoint inferyard.DiscoveredEndpoint) {
	t, name := design.TokensOf(), displayName(service.ProcessName)
	validURL, hasValidURL := validLoopbackURL(endpoint.URL)
	innerR := t.Radius.Inset
	rowAttrs := []style.Attr{style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(innerR)}
	if s.serviceUsage.open && hasValidURL && normalizeOpenAIBaseURL(validURL) == s.serviceUsage.baseURL {
		rowAttrs = append(rowAttrs, style.Background(t.Color.Sunken))
	}
	rowEl := ui.Column().Key(fmt.Sprintf("disc-svc-%d-%s", service.PID, endpoint.URL)).Style(rowAttrs...)
	rowEl.Children(func() {
		hWrap(t.Space.Rel.Tight, func() {
			engineIconBox(name, 32, innerR)
			ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				hWrapCenter(t.Space.Rel.Tight, func() {
					truncTextMiddle(name, t.Type.Section, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
					extLabel := tr("services.discovered.external_badge") + " · " + trf("common.models_count", "count", len(endpoint.Models))
					extEl := tertiaryCaption(extLabel).Style(style.FontFeatures("tnum"), style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.SingleLine(true))
					design.TooltipIfTruncated(extEl, extLabel, extLabel, t.Type.Caption, false)
				}).Style(style.MinWidth(0))
				captionNum(fmt.Sprintf("PID %d · %s", service.PID, endpoint.URL)).Style(style.MinWidth(0))
			})
			design.TooltipGroup(ui.Row().Style(style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
				if hasValidURL && len(endpoint.Models) > 0 && strings.TrimSpace(endpoint.Models[0]) != "" {
					targetID := chatDiscoveredTargetID(endpoint.URL)
					tactileLabeledButton(labeledActionPrimary, remixicon.MessageSquare, tr("chat.nav.label")).
						Label(tr("services.card.action.chat") + " · " + name).
						Disabled(s.busy || s.chatTargetSwitchBlocked(targetID)).OnClick(func() {
						s.openChatForTargetID(targetID)
						s.notify()
					})
				}
				if hasValidURL {
					outlineIconButton(remixicon.Copy, tr("common.copy_url")).OnClick(func() { s.copyEngineEndpoint(validURL) })
					tactileLabeledButton(labeledActionSecondary, remixicon.Code, tr("common.usage_examples")).OnClick(func() {
						targetModel := name
						if len(endpoint.Models) > 0 && strings.TrimSpace(endpoint.Models[0]) != "" {
							targetModel = endpoint.Models[0]
						}
						s.openExternalServiceUsageDrawer(validURL, targetModel, name)
						s.notify()
					})
				}
				tactileLabeledButton(labeledActionSecondary, remixicon.Gauge, tr("services.discovered.benchmark")).
					Disabled(s.probingReuse || s.busy).OnClick(func() {
					s.startBenchmarkForDiscoveredService(service, endpoint)
					s.notify()
				})
			})
		})
		collapseReveal(fmt.Sprintf("disc-ambig-%d-%s", service.PID, endpoint.URL), endpoint.AmbiguousListener, t.Space.Rel.Atomic, func() {
			warningBanner(tr("engine.discovery.ambiguous_listener"))
		})
		if len(endpoint.Models) > 0 {
			ui.Box().Key(fmt.Sprintf("disc-models-wrap-%d-%s", service.PID, endpoint.URL)).Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
				design.FoldKeyed(fmt.Sprintf("disc-models-fold-%d-%s", service.PID, endpoint.URL),
					trf("engine.discovery.model_catalog_count", "count", fmt.Sprintf("%d", len(endpoint.Models))), func() {
						renderDiscoveredModelIDList(fmt.Sprintf("disc-models-%d-%s", service.PID, endpoint.URL), endpoint.Models, t.Type.Caption)
					})
			})
		}
	})
}

func renderDiscoveredModelIDList(key string, models []string, fontSize float32) {
	t := design.TokensOf()
	renderList := func() {
		ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			for _, model := range models {
				truncTextMiddle(model, fontSize, 400, t.Color.FgPrimary, false).Selectable()
			}
		})
	}
	if len(models) > 8 {
		verticalFadeScroll(key, 220, tr("nav.models"), renderList)
		return
	}
	renderList()
}
