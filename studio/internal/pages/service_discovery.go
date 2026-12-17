package pages

import (
	"fmt"
	"strings"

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

func (s *viewState) discoveryEmptyMessage(c *ui.Context) string {
	if !s.discoveryLoaded {
		return tr(c, "engine.discovery.not_loaded")
	}
	return tr(c, pick(s.managedServiceActive(), "engine.discovery.none_other_found", "engine.discovery.none_found"))
}

func (s *viewState) managedServiceView(c *ui.Context) {
	state := s.engineState
	switch {
	case s.managedServiceActive():
		heading(c, tr(c, "engine.service.managed_heading"), 3)
		ui.Text(c, trf(c, "engine.service.state_line", "state", stateLabel(state.State)))
	case state.State == "orphaned":
		heading(c, tr(c, "engine.service.orphan_heading"), 3)
		compactNotice(c, stateWarning, tr(c, "engine.service.orphan_notice"))
	default:
		ui.Text(c, tr(c, "engine.service.none_managed")).TextColor(tokens(c).Color.FgSecondary)
		return
	}
	keyValueRow(c, tr(c, "common.source"), engineOriginLabel(state.Origin), false)
	if state.Origin == core.EngineOriginStandalone {
		if state.Model != "" {
			keyValueRow(c, tr(c, "common.model"), displayName(state.Model), false)
		}
		if ctxStr := formatContextTokens(state.ContextSize); ctxStr != "" {
			keyValueRow(c, tr(c, "common.context"), ctxStr, true)
		}
	} else if state.Candidate != "" {
		keyValueRow(c, tr(c, "engine.service.candidate_label"), displayName(state.Candidate), false)
	}
	if state.Pid > 0 {
		keyValueRow(c, "PID", fmt.Sprintf("%d", state.Pid), true)
	}
	if state.Endpoint != "" {
		keyValueRow(c, tr(c, "common.service_endpoint"), loopbackEndpoint(state.Endpoint), true)
	}
	if s.managedServiceActive() {
		studioTooltipGroup(c, ui.Row(c).Wrap().AlignItems(ui.Center).Gap(tokens(c).Space.Rel.Tight), func() {
			if _, ok := validLoopbackURL(state.Endpoint); ok {
				outlineIconButton(c, remixicon.Copy, tr(c, "engine.action.copy_endpoint")).OnClick(func() { s.copyEngineEndpoint(c, state.Endpoint) })
			}
			if _, canOpen, _ := engineWebUIInfo(state); canOpen {
				outlineIconButton(c, remixicon.ExternalLink, tr(c, "common.action.open_web_ui")).OnClick(func() { s.openEngineWebUI(c, state.Endpoint) })
			}
			if state.LogPath != "" {
				outlineIconButton(c, remixicon.FileText, tr(c, "common.action.open_log")).OnClick(func() { s.openEngineCardLog(state.LogPath) })
			}
			dangerIconButton(c, remixicon.Square, tr(c, "common.stop")).Disabled(state.State == "stopping" || s.roundWorkActive() || s.busy).OnClick(s.stopStandaloneService)
		})
	}
}

func (s *viewState) discoveryBody(c *ui.Context, bindable bool) {
	s.managedServiceView(c)
	t := tokens(c)
	refreshBtn := func() {
		refreshIconButton(c, tr(c, "engine.discovery.refresh"), s.discovering).Disabled(s.discovering || s.busy).OnClick(s.refreshDiscovery)
	}
	collapseReveal(c, "disc-body-err", s.discoveryError != nil, t.Space.Rel.Atomic, func() {
		errorView(c, s.discoveryError)
	})
	entries := s.externalDiscoveredEntries()
	ui.Column(c.Key("disc-body-content")).FillWidth().MinWidth(0).Gap(t.Space.Rel.Tight).
		Transition(sizeHeightTransition(c)).Children(func() {
		studioTooltipGroup(c, ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
			slot := ui.Box(c.Key("disc-body-empty-slot")).Grow(1).MinWidth(0).MinHeight(captionLineHeight(c) * 2)
			if len(entries) == 0 && s.discoveryError == nil && !s.discovering {
				slot.Children(func() { ui.Text(c, s.discoveryEmptyMessage(c)).TextColor(t.Color.FgSecondary) })
			}
			refreshBtn()
		})
		collapseReveal(c, "disc-body-entries", len(entries) > 0, t.Space.Rel.Tight, func() {
			componentFoldKeyed(c, "disc-compatible-fold", tr(c, "engine.discovery.compatible_fold"), func() {
				for _, entry := range entries {
					s.compatibleEndpointView(c, entry.service, entry.endpoint, bindable)
				}
			})
		})
	})
}

func (s *viewState) compatibleEndpointView(c *ui.Context, service inferyard.DiscoveredService, endpoint inferyard.DiscoveredEndpoint, bindable bool) {
	ui.Column(c.Key(fmt.Sprintf("service-%d-%s", service.PID, endpoint.URL))).Gap(tokens(c).Space.Rel.Tight).Children(func() {
		heading(c, displayName(service.ProcessName), 3)
		ui.Text(c, fmt.Sprintf("PID %d · %s", service.PID, endpoint.URL)).FontFeatures("tnum")
		if endpoint.Health == nil {
			ui.Text(c, tr(c, "engine.discovery.health_missing"))
		} else {
			ui.Text(c, trf(c, "engine.discovery.health_value", "status", *endpoint.Health))
		}
		if endpoint.AmbiguousListener {
			warningBanner(c, tr(c, "engine.discovery.ambiguous_listener"))
		}
		if endpoint.Reason != nil {
			ui.Text(c, human(*endpoint.Reason))
		}
		componentFoldKeyed(c, fmt.Sprintf("compat-models-fold-%d-%s", service.PID, endpoint.URL),
			trf(c, "engine.discovery.model_catalog_count", "count", fmt.Sprintf("%d", len(endpoint.Models))), func() {
				renderDiscoveredModelIDList(c, fmt.Sprintf("compat-models-%d-%s", service.PID, endpoint.URL), endpoint.Models, tokens(c).Type.Body)
			})
		if bindable {
			button(c, tr(c, "engine.discovery.bind")).Disabled(s.busy || s.discovering || !s.bindingPhase()).
				OnClick(func() { s.bindDiscovered(service.PID, endpoint.URL) })
		}
	})
}

func (s *viewState) discoveredServicesSection(c *ui.Context) {
	t := tokens(c)
	collapseReveal(c, "discovered-svc-err", s.discoveryError != nil, t.Space.Rel.Atomic, func() { errorView(c, s.discoveryError) })
	entries := s.externalDiscoveredEntries()
	collapseReveal(c, "discovered-svc-list", len(entries) > 0, t.Space.Rel.Group, func() {
		applyMaterial(c, ui.Column(c.Key("discovered-svc-group")).FillWidth().Padding(t.Card.Padding).Gap(t.Space.Rel.Group), materialCard).Children(func() {
			for idx, entry := range entries {
				if idx > 0 {
					cardDivider(c)
				}
				s.renderDiscoveredServiceRow(c, entry.service, entry.endpoint)
			}
		})
	})
	collapseReveal(c, "discovered-svc-empty", len(entries) == 0 && s.discoveryError == nil, t.Space.Rel.Atomic, func() {
		ui.Box(c.Key("discovered-svc-empty-slot")).FillWidth().MinWidth(0).
			MinHeight(captionLineHeight(c) * 2).Transition(sizeHeightTransition(c)).Children(func() {
			if !s.discovering {
				secondaryCaption(c, s.discoveryEmptyMessage(c))
			}
		})
	})
}

func (s *viewState) renderDiscoveredServiceRow(c *ui.Context, service inferyard.DiscoveredService, endpoint inferyard.DiscoveredEndpoint) {
	t, name := tokens(c), displayName(service.ProcessName)
	validURL, hasValidURL := validLoopbackURL(endpoint.URL)
	innerR := t.Radius.Inset
	rowEl := ui.Column(c.Key(fmt.Sprintf("disc-svc-%d-%s", service.PID, endpoint.URL))).FillWidth().Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(innerR)
	if s.serviceUsage.open && hasValidURL && normalizeOpenAIBaseURL(validURL) == s.serviceUsage.baseURL {
		rowEl.Background(t.Color.Sunken)
	}
	rowEl.Children(func() {
		hWrap(c, t.Space.Rel.Tight, func() {
			engineIconBox(c, name, 32, innerR)
			ui.Column(c).Grow(1).MinWidth(180).Gap(t.Space.Rel.Atomic).Children(func() {
				hWrapCenter(c, t.Space.Rel.Tight, func() {
					truncTextMiddle(c, name, t.Type.Section, 700, t.Color.FgPrimary, false).MaxWidthPercent(100)
					extLabel := tr(c, "services.discovered.external_badge") + " · " + trf(c, "common.models_count", "count", len(endpoint.Models))
					extEl := tertiaryCaption(c, extLabel).FontFeatures("tnum").MinWidth(0).MaxWidthPercent(100).SingleLine()
					studioTooltipIfTruncated(c, extEl, extLabel, extLabel, t.Type.Caption, false)
				}).MinWidth(0)
				captionNum(c, fmt.Sprintf("PID %d · %s", service.PID, endpoint.URL)).MinWidth(0)
			})
			studioTooltipGroup(c, ui.Row(c).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight), func() {
				if hasValidURL {
					outlineIconButton(c, remixicon.Copy, tr(c, "common.copy_url")).OnClick(func() { s.copyEngineEndpoint(c, validURL) })
					tactileLabeledButton(c, labeledActionSecondary, remixicon.Code, tr(c, "common.usage_examples")).OnClick(func() {
						targetModel := name
						if len(endpoint.Models) > 0 && strings.TrimSpace(endpoint.Models[0]) != "" {
							targetModel = endpoint.Models[0]
						}
						s.openExternalServiceUsageDrawer(validURL, targetModel, name)
					})
				}
				tactileLabeledButton(c, labeledActionSecondary, remixicon.Gauge, tr(c, "services.discovered.benchmark")).
					Disabled(s.probingReuse || s.busy).OnClick(func() { s.startBenchmarkForDiscoveredService(service, endpoint) })
			})
		})
		collapseReveal(c, fmt.Sprintf("disc-ambig-%d-%s", service.PID, endpoint.URL), endpoint.AmbiguousListener, t.Space.Rel.Atomic, func() {
			warningBanner(c, tr(c, "engine.discovery.ambiguous_listener"))
		})
		if len(endpoint.Models) > 0 {
			ui.Box(c.Key(fmt.Sprintf("disc-models-wrap-%d-%s", service.PID, endpoint.URL))).FillWidth().MinWidth(0).
				Transition(siblingPositionTransition(c)).Children(func() {
				componentFoldKeyed(c, fmt.Sprintf("disc-models-fold-%d-%s", service.PID, endpoint.URL),
					trf(c, "engine.discovery.model_catalog_count", "count", fmt.Sprintf("%d", len(endpoint.Models))), func() {
						renderDiscoveredModelIDList(c, fmt.Sprintf("disc-models-%d-%s", service.PID, endpoint.URL), endpoint.Models, t.Type.Caption)
					})
			})
		}
	})
}

func renderDiscoveredModelIDList(c *ui.Context, key string, models []string, fontSize float32) {
	t := tokens(c)
	renderList := func() {
		ui.Column(c).FillWidth().MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
			for _, model := range models {
				truncTextMiddle(c, model, fontSize, 400, t.Color.FgPrimary, false).Selectable()
			}
		})
	}
	if len(models) > 8 {
		verticalFadeScroll(c, key, 220, tr(c, "nav.models"), renderList)
		return
	}
	renderList()
}
