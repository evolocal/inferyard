package pages

import (
	"cmp"
	"slices"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func hasManualFlashAttnFlag(args []string) bool {
	return slices.ContainsFunc(args, func(raw string) bool {
		key, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(raw)), "=")
		return key == "-fa" || key == "--flash-attn" || key == "--flash_attn"
	})
}

func agentReadinessReasonText(ar core.AgentReadiness) string {
	ctx := cmp.Or(formatContextTokens(ar.ContextWindow), "—")
	if ar.Ready {
		if ar.ContextWindow > 0 {
			return trf("services.agent_ready.tip.ready", "ctx", ctx)
		}
		return tr("services.agent_ready.tip.ready_default")
	}
	switch ar.Reason {
	case core.AgentReasonFormalMode:
		return tr("services.agent_ready.reason.formal_mode")
	case core.AgentReasonEngineUnsupported:
		return tr("services.agent_ready.reason.engine_unsupported")
	case core.AgentReasonToolCallingOff:
		return tr("services.agent_ready.reason.tool_calling_disabled")
	case core.AgentReasonLowMaxTokens:
		return tr("services.agent_ready.reason.low_max_tokens")
	case core.AgentReasonModelUnsupported:
		return tr("services.agent_ready.reason.model_unsupported")
	case core.AgentReasonSecurityBlocked:
		return tr("services.agent_ready.reason.security_blocked")
	default:
		return trf("services.agent_ready.reason.context_too_small", "ctx", ctx)
	}
}

func renderAgentReadinessBadge(key string, ar core.AgentReadiness) {
	label := tr(pick(ar.Ready, "services.agent_ready.badge", "services.agent_ready.badge_not"))
	kind := pick(ar.Ready, design.StateSuccess, design.StateWarning)
	style := pick(ar.Ready, badgeSoft, badgeOutline)
	el := smBadge(label, kind, style).Style(svcNoShr)
	if key != "" {
		el.Key(key)
	}
	svcTip(el, agentReadinessReasonText(ar))
}

func (s *viewState) renderServiceAgentBadge(st core.EngineState) {
	if st.State != "running" && st.State != "starting" {
		return
	}
	renderAgentReadinessBadge("svc-agent-ready-"+serviceKey(st), core.AssessServiceAgentReadiness(st))
}

func (s *viewState) presetAgentReadiness(p core.ServicePreset) core.AgentReadiness {
	m, ok := s.findModelAsset(p.Model)
	var maxCtx int64
	if ok && m.ContextLength != nil {
		maxCtx = *m.ContextLength
	}
	fam := s.serviceParamsEngineFamily(p.Engine)
	pCopy := p
	pCopy.ContextSize = defaultServiceContextSize(p.ContextSize)
	return core.AssessPresetAgentReadiness(pCopy, fam, maxCtx)
}

func (s *viewState) renderPresetAgentBadge(p core.ServicePreset, available bool) {
	if !available {
		return
	}
	renderAgentReadinessBadge("preset-agent-ready-"+recentPresetUniqueID(p), s.presetAgentReadiness(p))
}

func (s *viewState) presetSelectOptionLabel(p core.ServicePreset) string {
	name := trim(p.PresetName)
	if name == "" {
		return ""
	}
	if s.presetAgentReadiness(p).Ready {
		return trf("services.agent_ready.preset_tag", "name", name)
	}
	return name
}

func formatStandaloneContextOptionLabel(ctx int64) string {
	label := formatContextTokens(ctx)
	if ctx >= core.MinAgentContextWindow {
		return trf("services.agent_ready.ctx_tag", "ctx", label)
	}
	return label
}

func (s *viewState) activeClientGatewayRoute(routes []core.GatewayRoute) (core.GatewayRoute, bool) {
	if len(routes) == 0 {
		return core.GatewayRoute{}, false
	}
	if sel := s.effectiveClientModel(routes); sel != "" {
		if idx := slices.IndexFunc(routes, func(r core.GatewayRoute) bool { return trim(r.ModelID) == sel }); idx >= 0 {
			return routes[idx], true
		}
	}
	if idx := slices.IndexFunc(routes, func(r core.GatewayRoute) bool { return r.IsCurrent }); idx >= 0 {
		return routes[idx], true
	}
	return routes[0], true
}

func (s *viewState) routeMatchesActiveNode(r core.GatewayRoute) bool {
	if strings.EqualFold(trim(r.Scope), "remote") || (trim(r.NodeID) != "" && core.CanonicalNodeID(r.NodeID) != core.LocalNodeID) {
		return s.remoteView() && core.CanonicalNodeID(r.NodeID) == s.activeNodeID()
	}
	return !s.remoteView()
}

func (s *viewState) gatewayRouteAgentReadiness(r core.GatewayRoute) core.AgentReadiness {
	if s.routeMatchesActiveNode(r) {
		return core.AssessGatewayRouteAgentReadiness(r, s.effectiveManagedServices())
	}
	return core.AssessGatewayRouteAgentReadiness(r, nil)
}

func (s *viewState) formatClientModelOptionLabel(r core.GatewayRoute) string {
	name := gatewayRouteName(r)
	ar := s.gatewayRouteAgentReadiness(r)
	ctx := formatContextTokens(ar.ContextWindow)
	if ctx == "" {
		return name
	}
	if ar.Ready {
		return trf("services.agent_ready.model_opt_ready", "model", name, "ctx", ctx)
	}
	return trf("services.agent_ready.model_opt_not_ready", "model", name, "ctx", ctx)
}

func (s *viewState) findRunningServiceForRoute(r core.GatewayRoute) (core.EngineState, bool) {
	if !s.routeMatchesActiveNode(r) {
		return core.EngineState{}, false
	}
	if sid := trim(r.ServiceID); sid != "" {
		for _, st := range s.effectiveManagedServices() {
			if trim(st.ServiceID) == sid {
				return st, true
			}
		}
	}
	return core.EngineState{}, false
}

func (s *viewState) renderAgentRouteWarningBar(key string, r core.GatewayRoute) {
	ar := s.gatewayRouteAgentReadiness(r)
	if ar.Ready {
		return
	}
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	sc := design.StateScale(design.StateWarning)
	svc, hasSvc := s.findRunningServiceForRoute(r)
	ui.Row().Key(key).Style(
		svcFill0, sy.Align(sy.Center), sy.Wrap(true), sy.Gap(g.Tight),
		sy.Padding(in.ControlY, in.NestedX), sy.Radius(t.Radius.Control),
		sy.Background(sc.SubtleBg), border1(sc.Border),
	).Children(func() {
		hCenter(g.Atomic, func() {
			svgGlyph(remixicon.TriangleAlert, 13, semanticAccentColor(sc))
			ui.Text(trf("services.agent_ready.dock_warn", "reason", agentReadinessReasonText(ar))).Style(
				sy.FontSize(ty.Caption), sy.TextColor(c.FgPrimary), svcGrow0,
			)
		}).Style(svcGrow0, sy.MinWidth(220))
		callIf(hasSvc && !s.remoteView(), func() {
			sizedButton(design.ButtonLink, design.SizeSM, tr("services.agent_ready.action.adjust_service")).
				Key(key + "-adjust").Style(svcNoShr).
				OnClick(s.act(func() { s.openServiceParamsDrawerForService(svc) }))
		})
	})
}

func (s *viewState) renderClientsBarAgentBadge(routes []core.GatewayRoute) {
	r, ok := s.activeClientGatewayRoute(routes)
	if !ok {
		return
	}
	ar := s.gatewayRouteAgentReadiness(r)
	renderAgentReadinessBadge("clients-bar-agent-ready", ar)
}

func agentReadinessCompactSummary(ar core.AgentReadiness) string {
	ctx := cmp.Or(formatContextTokens(ar.ContextWindow), "—")
	if ar.Ready {
		if ar.ContextWindow > 0 {
			return trf("services.agent_ready.summary.ready", "ctx", ctx)
		}
		return tr("services.agent_ready.summary.ready_default")
	}
	return agentReadinessReasonText(ar)
}

func (s *viewState) renderServiceParamsAgentStatus(ma core.ModelAsset, hm bool, req core.StandaloneStartRequest, fam string) {
	if !hm && trim(s.serviceParams.engine) == "" {
		return
	}
	var maxCtx int64
	if hm && ma.ContextLength != nil {
		maxCtx = *ma.ContextLength
	}
	effReq := req
	effReq.ContextSize = defaultServiceContextSize(req.ContextSize)
	ar := core.AssessStartRequestAgentReadiness(effReq, fam, maxCtx)
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	sc := design.StateScale(pick(ar.Ready, design.StateSuccess, design.StateWarning))
	canFix := !ar.Ready && (ar.Reason == core.AgentReasonContextTooSmall || ar.Reason == core.AgentReasonFormalMode) && (maxCtx == 0 || maxCtx >= core.MinAgentContextWindow)
	if ar.Ready {
		ui.Row().Key("service-params-agent-readiness").Style(
			svcFill0, sy.Align(sy.Center), sy.Wrap(true), sy.Gap(g.Tight),
			sy.Padding(in.ControlY, in.NestedX), sy.Radius(t.Radius.Control),
			sy.Background(sc.SubtleBg), border1(sc.Border),
		).Children(func() {
			hCenter(g.Atomic, func() {
				svgGlyph(remixicon.Check, 13, sc.Fg)
				ui.Text(tr("services.agent_ready.badge")).
					Key("service-params-agent-badge").
					Style(sy.FontSize(ty.Caption), sy.FontWeight(600), sy.TextColor(sc.Fg), svcNoShr, svc1L)
			})
			ui.Text("·").Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgTertiary), svcNoShr, svc1L)
			ui.Text(agentReadinessCompactSummary(ar)).Style(svcGrow0, sy.FontSize(ty.Caption), sy.TextColor(c.FgSecondary))
		})
		return
	}
	ui.Column().Key("service-params-agent-readiness").Style(
		svcFill0, sy.Gap(g.Atomic),
		sy.Padding(in.ControlY, in.NestedX), sy.Radius(t.Radius.Control),
		sy.Background(sc.SubtleBg), border1(sc.Border),
	).Children(func() {
		ui.Row().Style(svcFill0, sy.Align(sy.Center), sy.Gap(g.Tight)).Children(func() {
			hCenter(g.Atomic, func() {
				svgGlyph(remixicon.TriangleAlert, 13, sc.Fg)
				ui.Text(tr("services.agent_ready.badge_not")).
					Key("service-params-agent-badge").
					Style(sy.FontSize(ty.Caption), sy.FontWeight(600), sy.TextColor(sc.Fg), svcNoShr, svc1L)
			}).Style(svcGrow0)
			callIf(canFix, func() {
				sizedButton(design.ButtonLink, design.SizeSM, tr("services.agent_ready.action.fix_params")).
					Key("service-params-agent-fix").Style(svcNoShr).
					OnClick(s.act(func() {
						s.serviceParams.formal = false
						target := max(s.recommendedStandaloneContextFor(ma, s.serviceParams.engine), core.MinAgentContextWindow)
						if maxCtx > 0 {
							target = min(target, maxCtx)
						}
						s.svcSetCtx(ma, hm, target)
						s.serviceParams.tier = serviceParamsTierBalanced
					}))
			})
		})
		ui.Text(agentReadinessCompactSummary(ar)).Style(svcFill0, sy.FontSize(ty.Caption), sy.TextColor(c.FgSecondary))
	})
}
