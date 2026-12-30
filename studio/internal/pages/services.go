package pages

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/engine"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

const (
	servicesTabServices                                           = 0
	servicesTabClients                                            = 1
	uiBytesPerGiB                                                 = 1024.0 * 1024.0 * 1024.0
	recentServicesCollapseThreshold, recentServicesDefaultVisible = 5, 4
	svcSN, svcSS, svcSW, svcSD, svcSI, svcSA                      = design.StateNeutral, design.StateSuccess, design.StateWarning, design.StateDanger, design.StateInfo, design.StateActive
)

var (
	svcWFill, svcMin0, svcG1, svc1L, svcNoShr, svcMax100 = sy.Width(sy.Fill), sy.MinWidth(0), sy.Grow(1), sy.SingleLine(true), sy.NoShrink(true), sy.MaxWidth(sy.Percent(100))
	svcFill0, svcGrow0, svcOneLine, svcTNum              = sy.Of(svcWFill, svcMin0), sy.Of(svcG1, svcMin0), sy.Of(svcMin0, svc1L), sy.FontFeatures("tnum")
	svcFmt                                               = fmt.Sprintf
)

type (
	uiHardwareMemoryInfo  = catalog.MemoryPool
	uiHardwareMemoryCache struct {
		valid          bool
		rawCopy        []byte
		host, discrete uiHardwareMemoryInfo
		parseCount     int
	}
	pendingServicePrep struct {
		model, engine string
		contextSize   int64
	}
	serviceMemoryBarOptions struct {
		WeightsGB, KVGB                   float64
		HasLowMemoryTier, CanLowerContext bool
		OnRefresh                         func()
	}
	serviceMetricTileSpec struct {
		Radius            float32
		Label, Value, Sub string
		Tabular           bool
		Icon              func()
	}
	recentServiceEntry struct {
		preset                                     core.ServicePreset
		modelAvailable, siblingRunning, memBlocked bool
		runningSvc                                 core.EngineState
		budget                                     core.ServiceMemoryBudget
	}
	discEntry struct {
		s inferyard.DiscoveredService
		e inferyard.DiscoveredEndpoint
	}
	svcES = core.EngineState
	svcEA = core.EngineAsset
	svcMA = core.ModelAsset
	svcSP = core.ServicePreset
	svcEN = core.ServiceExitNotice
	svcEP = core.ExternalConnProbe
	svcUS = core.EngineUpdatesStatus
	svcPK = core.ServicePresetKey
	svcSK = design.StateKind
)

func svcFilterMap[T, U any](in []T, fn func(T) (U, bool)) (out []U) {
	for _, v := range in {
		u, ok := fn(v)
		pushIf(&out, ok, u)
	}
	return
}
func defaultServiceContextSize(v int64) int64 { return cmp.Or(v, core.DefaultStandaloneContext) }
func nonEmptyOrMissing(v string) string       { return pick(trim(v) == "", "—", v) }
func roundUIMemoryGB(v float64) float64       { return pick(v <= 0, 0.0, math.Round(v*100)/100) }
func engineSupportsContextTuning(f string) bool {
	caps, ok := engine.CapabilitiesOf(f)
	return !ok || caps.SupportsContextTuning
}
func engineSupportsFormalMode(f string) bool {
	caps, ok := engine.CapabilitiesOf(f)
	return ok && caps.SupportsFormalMode
}
func applyAccentBorderOverlay(e ui.Element, a sy.Color, r float32) {
	design.ApplyBorderOverlay(e, 1.5, a, r)
}
func svcAt() float32 { return design.TokensOf().Space.Rel.Atomic }
func svcDo(fs ...func()) func() {
	return func() {
		for _, f := range fs {
			callIf(f != nil, f)
		}
	}
}
func svcIf(c bool, t, f func())                        { callIf(c, t); callIf(!c, f) }
func svcFn(c bool, f func()) func()                    { return pick(c, f, nil) }
func svcV(g float32, fs ...func()) ui.Element          { return vStack(g, svcDo(fs...)) }
func svcH(g float32, fs ...func()) ui.Element          { return hRow(g, svcDo(fs...)) }
func svcW(g float32, fs ...func()) ui.Element          { return hWrap(g, svcDo(fs...)) }
func svcAttr(b bool, a sy.Attr) sy.Attr                { return pick(b, a, sy.Attr{}) }
func svcTip(e ui.Element, tip string)                  { callIf(tip != "", func() { design.Tooltip(e, tip) }) }
func svcKV(b bool, l, v string, tab bool)              { callIf(b && v != "", func() { keyValueRow(l, v, tab) }) }
func svcDiv(b bool)                                    { callIf(b, func() { cardDivider() }) }
func svcRev(k string, b bool, f func())                { collapseReveal(k, b, svcAt(), f) }
func svcBadge(b bool, l string, k svcSK, s badgeStyle) { callIf(b, func() { smBadge(l, k, s) }) }
func svcHCBorder(a []sy.Attr, c sy.Color) []sy.Attr {
	return pick(currentPreferences().HighContrast, append(a, sy.BorderWidth(1), sy.BorderColor(c)), a)
}
func svcTxt(s string, sz float32, c sy.Color, ex ...sy.Attr) ui.Element {
	return ui.Text(s).Style(append([]sy.Attr{sy.FontSize(sz), sy.TextColor(c)}, ex...)...)
}
func svcWrap(el ui.Element, k string, fn func(), a ...sy.Attr) ui.Element {
	el.Style(a...)
	callIf(k != "", func() { el.Key(k) })
	callIf(fn != nil, func() { el.Children(fn) })
	return el
}
func svcBox(k string, fn func(), a ...sy.Attr) ui.Element { return svcWrap(ui.Box(), k, fn, a...) }
func svcCol(k string, g float32, fn func(), a ...sy.Attr) ui.Element {
	return svcWrap(ui.Column().Style(svcFill0, sy.Gap(g)), k, fn, a...)
}
func svcTipRow(g float32, fn func(), a ...sy.Attr) {
	design.TooltipGroup(ui.Row().Style(append([]sy.Attr{sy.Align(sy.Center), sy.Gap(g)}, a...)...), fn)
}
func svcIconBtn(b bool, mk func(func() *ui.SVG, string) ui.Element, ic func() *ui.SVG, k string, d bool, fn func()) {
	callIf(b, func() { mk(ic, tr(k)).Disabled(d).OnClick(fn) })
}
func svcLblBtn(b bool, mk func(string) ui.Element, k string, d bool, fn func()) {
	callIf(b, func() { mk(tr(k)).Disabled(d).OnClick(fn) })
}
func svcDestr(s *viewState, b bool, k destructiveKind, id, lk, ck, pk string, d bool, fn func()) {
	opt := destructiveOption{kind: k, id: id, disabled: d, label: tr(lk), confirmLabel: tr(ck), prompt: tr(pk)}
	callIf(b, func() { s.destructiveDialog(opt, fn) })
}
func svcMaxSampleW(mw, sz float32, w int, tab bool, xs ...string) float32 {
	c, st := ui.Current(), sy.Of(sy.FontSize(sz), sy.FontWeight(sy.Weight(w)))
	for _, s := range xs {
		mw = max(mw, pick(tab, func() float32 { return tabularSampleWidth(s, sz, w) }, func() float32 { return c.ShapeText(s, st, 0).Width })())
	}
	return mw
}
func svcTipCap(l string, sz float32, c sy.Color, a ...sy.Attr) {
	design.TooltipIfTruncated(svcTxt(l, sz, c, append([]sy.Attr{svcOneLine}, a...)...), l, l, sz, false)
}
func (s *viewState) servicesView() {
	emitIf(s.servicesTab < servicesTabServices || s.servicesTab > servicesTabClients, func() { s.servicesTab = servicesTabServices })
	t := design.TokensOf()
	vStack(t.Space.Rel.Section, func() {
		centeredCanvas(layoutMaxWorkbench, func() {
			s.pageUnderlineTabsWithChange(&s.servicesTab, func(next int) {
				if next == servicesTabClients {
					s.refreshVisibleClientsStatus()
				} else {
					s.clients.detailOpen = false
				}
			}, tr("services.tab.services"), s.clientsTabLabel())
		})
		design.TabPanel("services", s.servicesTab, t.Space.Rel.Section, pick(s.servicesTab == servicesTabClients, s.clientsPageView, s.servicesOverviewTabView))
	}).Key("services-tabs")
}
func (s *viewState) managedServiceSection() {
	g, rt, preps := design.TokensOf().Space.Rel, s.activeRuntimeSlice(), s.pendingStandalonePreparations()
	svcs, st, multi := rt.Services, rt.PrimaryState, len(rt.Services)+len(preps) > 1
	vStack(g.Group, func() {
		if len(svcs) > 0 || len(preps) > 0 {
			staggerColumn("managed-service-list", g.Group, func(items *design.StaggerList) {
				for i, sv := range svcs {
					items.Item(pick(sv.ServiceID != "", "svc-"+sv.ServiceID, svcFmt("svc-at-%d", i)), pick(sv.State == "orphaned", func() { s.renderOrphanedServiceCard(sv) }, func() { s.renderRunningServiceCard(sv, i, multi) }))
				}
				for _, p := range preps {
					items.Item("prep-"+p.engine+"|"+p.model, func() { s.renderPreparingServiceCard(p) })
				}
			})
		} else if st.State == "failed" {
			ft, oLog, canR := tr("services.failed.title"), func() { s.openEngineCardLog(st.LogPath) }, s.canStartManagedEngine()
			acts := func() {
				svcIconBtn(st.LogPath != "", outlineIconButton, remixicon.FileText, "services.card.action.log", false, oLog)
				svcIconBtn(canR, outlineIconButton, remixicon.RotateCw, "services.card.action.retry", false, s.startManagedEngine)
			}
			nOpt := noticeBannerOptions{Kind: svcSD, Icon: remixicon.CircleAlert, Title: ft, Actions: acts}
			svcIf(st.Error != nil, func() { errorRecoveryBannerWithHeadline(ft, "", st.Error, acts) }, func() { noticeBanner(nOpt) })
		} else {
			sl, sb, sc, ml, ol, openNew := tr("common.action.start_service"), s.actionBusy("start-engine"), s.act(s.startManagedEngine), tr("common.action.start_model"), !rt.Online || s.busy, s.act(s.openServiceParamsDrawerForNew)
			nav := func(p string) func() { return s.act(func() { s.navigateTo(p, "") }) }
			rmB, locB := func() { leadingIconButton(design.ButtonSecondary, remixicon.Plus, ml).Disabled(ol).OnClick(openNew) }, func() { secondaryActionButton(sl, sb).Disabled(s.busy).OnClick(sc) }
			bRow := svcDo(svcFn(rt.IsRemote, rmB), svcFn(!rt.IsRemote && s.canStartManagedEngine(), locB), func() { svcLblBtn(true, button, "overview.action.view_recommendations", false, nav("overview")) }, func() {
				svcLblBtn(true, button, "common.action.open_models", false, s.act(func() { s.browseInstalledModels("all", "") }))
			})
			emptyGuideCard(emptyGuideOptions{Icon: remixicon.Server, Title: tr("services.empty.title"), Description: tr("services.empty.desc"), Surface: emptySunken, Action: func() { hWrapCenter(g.Tight, bRow) }})
		}
	}).Key("managed-service-section").Role(ui.RoleGroup).Label(tr("services.section.managed")).Style(sizeHeightTransition())
}
func (s *viewState) renderServiceEndpointCopyChip(st core.EngineState, innerR float32) {
	url, ok := serviceEndpointDisplay(st)
	callIf(ok, func() {
		t := design.TokensOf()
		c, in, m, short := t.Color, t.Space.Inset, sy.Font("monospace"), strings.TrimPrefix(strings.TrimPrefix(url, "http://"), "https://")
		pill := pick(st.LANAccess, trf("services.card.lan_listen", "addr", short), short)
		chip := applyHoverPressBg(ui.Row().Key("svc-endpoint-pill-"+serviceKey(st)).Style(svcHCBorder([]sy.Attr{sy.AlignSelf(sy.Center), sy.Align(sy.Center), svcMin0, svcMax100, sy.MinHeight(t.Control.SM), sy.Gap(t.Space.Rel.Atomic), sy.Padding(in.ControlY, in.ControlCompact), sy.Radius(min(innerR, t.Radius.Control)), collapseTransition()}, c.BorderSubtle)...).Role(ui.RoleButton).Focusable().Label(tr("services.card.copy_endpoint")+" · "+pill).OnClick(func() { s.copyServiceEndpoint(st) }), pick(ui.Current().Theme().Dark, c.Sunken, c.Canvas), c.SurfaceHover, c.SurfacePressed, false)
		design.Tooltip(chip, tr("services.card.copy_endpoint")+"\n"+url)
		chip.Children(svcDo(func() { svcTxt(pill, t.Type.Caption, c.FgSecondary, m, svcTNum, svcOneLine).TruncateMiddle() }, func() { decorIcon(remixicon.Copy, 12, c.FgTertiary) }))
	})
}
func (s *viewState) renderRunningServiceCard(st core.EngineState, idx int, multi bool) {
	t, rt := design.TokensOf(), s.activeRuntimeSlice()
	g, in, c, ty, outerR, innerR, sk := t.Space.Rel, t.Space.Inset, t.Color, t.Type, t.Radius.Surface, design.ConcentricRadius(t.Radius.Surface, t.Card.Padding), serviceKey(st)
	exp, hasE := s.expandedServices[sk]
	exp, mn, et := pick(hasE, exp, idx == 0), s.serviceModelTitle(st), serviceEngineTitle(st)
	ctxStr, tk := cmp.Or(formatContextTokens(st.ContextSize), pick(!multi && !rt.IsRemote && s.startup.ContextSize > 0, formatContextTokens(s.startup.ContextSize), "")), s.serviceGatewayTargetKey(rt, st)
	lu, hl := serviceLocalURL(st)
	tun, isCur := s.tunnelForService(rt.NodeID, st.ServiceID), tk != "" && isCurrentGatewayTarget(s.gatewayStatusSnapshot(), tk)
	act := (s.serviceParams.open && s.serviceParams.mode == serviceParamsModeRunning && (s.serviceParams.serviceID == st.ServiceID || (st.ServiceID == "" && s.serviceParams.model == mn))) || (s.serviceUsage.open && ((!rt.IsRemote && hl && normalizeOpenAIBaseURL(lu) == s.serviceUsage.baseURL) || (rt.IsRemote && tun != nil && normalizeOpenAIBaseURL(tun.LocalURL) == s.serviceUsage.baseURL)))
	cb := cardColumn(g.Group, func() {
		hWrap(g.Tight, func() {
			tog := applyHoverPressBg(ui.Row().Key("toggle-"+sk).Style(svcG1, sy.MinWidth(200), svcMax100, sy.Align(sy.Center), sy.Gap(g.Group), sy.Padding(in.ControlY), sy.Radius(t.Radius.XS), siblingPositionTransition()).Role(ui.RoleButton).Focusable().Expanded(exp).Label(mn).OnClick(s.act(func() { setMap(&s.expandedServices, sk, !exp) })), sy.Transparent, c.SurfaceHover, c.SurfacePressed, false)
			var nameEl, engEl, metaEl ui.Element
			be := trim(core.ComputeBackendLabel(s.serviceComputeBackend(st)))
			ps, tips := strings.Split(be, "·"), []string(nil)
			mp := appendNonEmpty(nil, pick(be != "" && et != "" && trim(ps[len(ps)-1]) != "" && strings.Contains(strings.ToLower(et), lowerTrim(ps[len(ps)-1])), "", be), pick(st.Adopted, tr("services.card.badge.adopted"), ""), pick(isCur && st.LANAccess, tr("services.card.badge.lan"), ""))
			ml, eHint, mHint, ch, m55 := pick(len(mp) > 0, pick(et != "", "· ", "")+strings.Join(mp, " · "), ""), st.Family+" "+st.Adapter+" "+s.engineIconHint(et)+" "+st.Executable, cmp.Or(s.modelIconHint(mn), s.modelIconHint(st.Model)), sy.MinHeight(captionLineHeight()), sy.MaxWidth(sy.Percent(55))
			eRow := svcDo(func() { renderBrandEngineIcon(eHint, 12, c.FgSecondary) }, func() { engEl = secondaryCaption(et).Style(svcNoShr, svcOneLine, m55).TruncateMiddle() })
			mRow, nRow := func() { metaEl = captionNum(ml).Style(svcGrow0, sy.Shrink(1), svc1L).TruncateMiddle() }, func() { nameEl = truncTextMiddleNoFocus(mn, ty.CardTitle, 700, c.FgPrimary, false).Style(svcMax100) }
			sr := svcDo(svcFn(et != "", eRow), svcFn(ml != "", mRow))
			tog.Children(svcDo(func() { chevronBox(exp); modelIconBox(mHint, t.Control.MD, innerR) }, func() { vGrow(g.Atomic, svcDo(nRow, func() { hRow(g.Atomic, sr).Style(svcMin0, ch) })) }))
			appendTruncatedTip(&tips, nameEl, mn, ty.CardTitle, 700)
			appendTruncatedTip(&tips, engEl, et, ty.Caption, 400)
			pushIf(&tips, ml != "" && isElementTextTruncated(metaEl, ml, ml, ty.Caption, 400), strings.TrimPrefix(ml, "· "))
			svcTip(tog, strings.Join(tips, "\n"))
			loc, bLbl, bTip := design.ContextLocale(), tr(pick(isCur, "services.gateway.badge.current", "services.card.badge.lan")), pick(isCur && st.LANAccess, tr("services.card.badge.lan"), "")
			minW, bOpt, stL, stK := dotBadgeMinWidth(currentTheme().Rem(.86), 12+g.Atomic, stateLabelFor(loc, "running"), stateLabelFor(loc, "starting"), stateLabelFor(loc, "stopping"), stateLabelFor(loc, "stopped"), stateLabelFor(loc, "failed")), badgeOptions{Size: design.SizeSM, Style: badgeDot, Live: st.State == "starting" || st.State == "stopping"}, stateLabelFor(loc, st.State), engineStateKind(st.State)
			hShrink(g.Atomic, svcDo(func() { inlineBadge(stL, stK, bOpt).Style(sy.MinWidth(minW)) }, func() { s.renderServiceAgentBadge(st) }, svcFn(isCur || st.LANAccess, func() { svcTip(smBadge(bLbl, svcSN, badgeSoft), bTip) })))
		}).Style(sy.MinHeight(40))
		collapseReveal("svc-body-"+sk, exp, g.Group, func() {
			pCtx, src := nonEmptyOrMissing(joinParts(appendNonEmpty(nil, pick(st.Port > 0, trf("services.recent.port_fixed", "port", svcFmt("%d", st.Port)), ""), ctxStr))), pick(rt.IsRemote, s.nodeName(s.runtimeNodeSnapshot(rt)), pick(st.Adopted, tr("services.card.source.adopted"), tr("services.card.source.managed")))
			src, well := pick(st.Pid > 0, svcFmt("PID %d · %s", st.Pid, src), src), ui.Box().Style(svcFill0)
			cols := gridColumnsForWidth(max(float32(160), containerWidth(well, 0)), 172, g.Section, 3)
			col := func(k string, fn func()) {
				ui.Column().Style(svcMin0, sy.Gap(g.Atomic)).Children(svcDo(func() { svcTipCap(tr(k), ty.ShellLabel, c.FgTertiary) }, fn))
			}
			spd := func() {
				best, _ := s.bestSpeedForService(st)
				ui.Row().Style(svcFill0, sy.Wrap(true), sy.Align(sy.Baseline), sy.Gap(g.Tight), sy.MinHeight(t.Control.SM)).Children(func() {
					if best == nil {
						truncText(tr("services.card.metric.speed_unmeasured"), ty.Caption, 400, c.FgTertiary, false)
						return
					}
					sv, sw, sc, rl, ra, op := trf("services.card.metric.speed_value", "tps", svcFmt("%.1f", best.TokensPerSecond)), tabularSampleWidth(trf("services.card.metric.speed_value", "tps", "999.9"), ty.Section, 600), t.State.ForKind(svcSS), tr("services.card.metric.view_report"), trf("services.card.metric.view_report_label", "model", mn), s.act(func() { s.openReport(best.ReportRef) })
					svcBox("", func() { truncTextMiddle(sv, ty.Section, 600, sc, true).Style(svcMax100) }, sy.MinWidth(sw), sy.Shrink(1), svcMax100)
					callIf(best.ReportRef != "", func() { sizedButton(design.ButtonLink, design.SizeSM, rl).Label(ra).Style(svcNoShr).OnClick(op) })
				})
			}
			mem := func() {
				gb, _, ok := core.ServiceMemoryUsage(st)
				ms := s.currentMemorySummary()
				r := pick(ok && ms.Known && ms.AvailableGB > 0, max(0, min(1, gb/max(1e-9, ms.AvailableGB))), -1)
				truncText(serviceMemoryDisplay(st), ty.Section, 600, c.FgPrimary, true)
				svcIf(r >= 0, func() { miniProgressBar(r, pick(r >= 0.85, c.Warning.Solid, c.Accent), 180) }, func() { svcBox("", nil, svcWFill, sy.MaxWidth(180), sy.Height(4)) })
			}
			rtm := svcDo(func() { truncText(pCtx, ty.Section, 600, c.FgPrimary, true) }, func() { truncText(src, ty.Caption, 400, c.FgSecondary, true) })
			_, memMeasured, _ := core.ServiceMemoryUsage(st)
			well.Style(sy.Columns(sy.Repeat(cols, sy.Fr(1))), sy.Gap(g.Section)).Children(svcDo(func() { col("services.card.metric.speed", spd) }, func() { col(pick(memMeasured, "services.card.metric.memory_live", "services.card.metric.memory"), mem) }, func() { col("services.card.metric.runtime", rtm) }))
			svcRev("svc-progress-"+sk, st.State == "starting" || st.State == "stopping", func() { progressBar(-1, tr("engine.status.transitioning")) })
			svcCol("svc-footer-"+sk, g.Group, func() { s.renderServiceCardActionsAndTunnel(st, mn, et, innerR, multi) }, siblingPositionTransition())
			callIf(s.pageSupportsRunningClientsDock() && !rt.IsRemote && st.State == "running" && s.isPrimaryDockService(rt, st, idx), func() {
				s.renderRunningServiceClientsDock(innerR)
			})
		})
	}).Key("managed-service-card-" + sk).Style(sy.Radius(outerR))
	callIf(act, func() { design.ApplyBorderOverlay(cb, 1.5, c.BorderStrong, outerR) })
}
func (s *viewState) renderOrphanedServiceCard(st core.EngineState) {
	ep, ok := serviceEndpointDisplay(st)
	dis, det := s.busy || s.running() != nil, func() {
		vStack(svcAt(), func() {
			svcKV(st.ModelName != "", tr("common.model"), st.ModelName, false)
			svcKV(st.ModelName == "" && st.Candidate != "", tr("engine.service.candidate_label"), displayName(st.Candidate), false)
			svcKV(st.Pid > 0, "PID", svcFmt("%d", st.Pid), true)
			svcKV(ok, tr("common.service_endpoint"), ep, true)
		}).Key("orphan-details-" + serviceKey(st))
	}
	acts := pick(st.ServiceID == "", s.stopOrphanButton, func() {
		svcDestr(s, true, destructiveStopOrphan, st.ServiceID, "engine.orphan.stop", "engine.orphan.stop_confirm", "engine.orphan.stop_prompt", dis, s.act(func() { s.runOrphanAction(st.ServiceID, false) }))
		svcDestr(s, orphanRecordRecoverable(st), destructiveDiscardOrphan, st.ServiceID, "engine.orphan.discard", "engine.orphan.discard_confirm", "engine.orphan.discard_prompt", dis, s.act(func() { s.runOrphanAction(st.ServiceID, true) }))
	})
	noticeBanner(noticeBannerOptions{Kind: svcSW, Icon: remixicon.CircleAlert, Title: tr("services.orphan.title"), Message: tr("engine.service.orphan_notice"), Details: det, Actions: acts})
}
func knownMemoryKPIItems(m core.ServiceMemoryBudget) (kpiStripItem, kpiStripItem) {
	uS, aS, r := pick(m.AvailableGB > 0, trf("services.kpi.memory_budget_sub", "available", svcFmt("%.1f", m.AvailableGB)), ""), pick(m.TotalGB > 0, trf("services.kpi.memory_total_sub", "total", svcFmt("%.0f", m.TotalGB)), ""), pick(m.AvailableGB > 0, m.UsedGB/max(1e-9, m.AvailableGB), 0.0)
	return kpiStripItem{Icon: remixicon.Activity, Label: tr("services.kpi.memory_used"), Value: svcFmt("%.1f", m.UsedGB), Unit: "GiB", Sub: uS},
		kpiStripItem{Icon: remixicon.Cpu, Label: tr("services.kpi.memory_available"), Value: svcFmt("%.1f", m.RemainingGB), Unit: "GiB", Sub: aS, ShowBar: m.AvailableGB > 0 && aS == "", BarRatio: r, BarKind: pick(r >= 0.98, svcSD, pick(r >= 0.85, svcSW, svcSS))}
}
func (s *viewState) pendingStandalonePreparations() (out []pendingServicePrep) {
	svcs := s.effectiveManagedServices()
	for model, active := range s.standalone.preparing {
		callIf(active && trim(model) != "", func() {
			ma, hm := s.findModelAsset(model)
			att := s.standalone.lastParams[model]
			wid := pick(att.engine != "", core.ServiceIDFor(model, att.engine), "")
			pushIf(&out, !slices.ContainsFunc(svcs, func(st svcES) bool {
				return pick(wid != "" && st.ServiceID != "", st.ServiceID == wid, ((st.ModelName != "" && st.ModelName == model) || displayName(st.Model) == model || (hm && standaloneServiceMatchesModel(st, ma))) && (att.engine == "" || st.EngineName == "" || st.EngineName == att.engine))
			}), pendingServicePrep{model, att.engine, att.context})
		})
	}
	slices.SortFunc(out, func(a, b pendingServicePrep) int { return cmp.Compare(a.model, b.model) })
	return
}
func (s *viewState) renderPreparingServiceCard(p pendingServicePrep) {
	t := design.TokensOf()
	g, c, ty, ir, ctx, mh, pb := t.Space.Rel, t.Color, t.Type, design.ConcentricRadius(t.Radius.Surface, t.Card.Padding), formatContextTokens(p.contextSize), s.modelIconHint(p.model), tr("models.serve.badge.preparing")
	bRow := svcDo(func() { design.DotLoader(dots.PatternOrbit, 14, c.Active.Solid, "") }, func() { smBadge(pb, svcSA, badgeSoft) })
	hdr := svcDo(func() { modelIconBox(mh, 28, ir) }, func() { truncTextMiddle(p.model, ty.CardTitle, 700, c.FgPrimary, false).Style(svcMax100) }, svcFn(p.engine != "", func() { s.enginePill(p.engine) }), func() { svcBadge(ctx != "", ctx, svcSN, badgeOutline) }, func() { hCenter(g.Atomic, bRow) })
	design.ApplyMaterial(ui.Column().Key("preparing-service-card-"+core.ServiceIDFor(p.model, p.engine)).Style(svcWFill, sy.MinHeight(140), sy.Padding(t.Card.Padding), sy.Gap(g.Tight), sy.Radius(t.Radius.Surface)), design.MaterialCard).Children(svcDo(func() { hWrap(g.Tight, hdr) }, func() { progressBar(-1, tr("sidebar.status.service_starting")) }))
}
func (s *viewState) renderExitedServiceCard() {
	t, ns := design.TokensOf(), s.effectiveExitedNotices()
	g, c, ty, title, waDesc, logT := t.Space.Rel, t.Color, t.Type, tr("services.exited.title"), tr("services.exited.while_away_desc"), tr("services.exited.log_tail")
	collapseReveal("services-exited-notices", len(ns) > 0, g.Group, func() {
		multi, hc, sc := len(ns) > 1, currentPreferences().HighContrast, design.StateScale(svcSD)
		staggerColumn("services-exited-list", g.Group, func(items *design.StaggerList) {
			for i, n := range ns {
				ck, mn := cmp.Or(n.ID, svcFmt("idx-%d", i)), cmp.Or(trim(n.Model), tr("engine.card.title"))
				items.Item("exited-notice-"+ck, func() {
					box := ui.Column().Key("service-exited-notice-card-"+ck).Style(svcWFill, sy.Padding(t.Card.PaddingY, t.Card.PaddingX), sy.Radius(t.Radius.Surface), sy.Gap(g.Group), sy.Background(c.Surface), sy.BorderWidth(pick(hc, float32(1.5), t.Card.Edge)), sy.BorderColor(pick(hc, sc.Solid, c.BorderSubtle)))
					tm := pick(n.ExitedAt != "", trf("services.exited.exited_at", "time", formatTimestampShort(n.ExitedAt)), pick(n.DetectedAt != "", trf("services.exited.detected_at", "time", formatTimestampShort(n.DetectedAt)), ""))
					meta, hint, lt, can, mh, waB, ecB := joinParts(appendNonEmpty([]string{mn}, trim(n.Engine), pick(n.Port > 0, trf("services.recent.port_fixed", "port", svcFmt("%d", n.Port)), ""), tm)), pick(trim(n.Hint) == core.ExitHintOOM, tr("core.service.exit_hint.oom"), trim(n.Hint)), strings.Join(n.LogTail, "\n"), !s.standalone.isPreparing(n.Model) && s.activeCanLaunchService(), s.modelIconHint(n.Model), tr("services.exited.while_away_badge"), trf("services.exited.exit_code", "code", svcFmt("%d", derefOr(n.ExitCode)))
					diag := strings.Join(appendNonEmpty(nil, meta, pick(n.ExitCode != nil, ecB, ""), hint, lt), "\n")
					act := func(on bool, r func(func() *ui.SVG, string) ui.Element, ic func() *ui.SVG, k string, dis bool, fn func()) {
						l, cb := tr(k), s.act(fn)
						callIf(on, func() { r(ic, l).Label(pick(multi, l+" · "+mn, l)).Disabled(dis).OnClick(cb) })
					}
					topR, metaR := svcDo(func() { truncText(title, ty.Body, 600, c.FgPrimary, false) }, func() { svcBadge(n.WhileAway, waB, svcSD, badgeSoft) }, func() { svcBadge(n.ExitCode != nil, ecB, svcSD, badgeOutline) }), svcDo(svcFn(trim(n.Model) != "", func() { svcBox("", func() { renderBrandModelIcon(mh, 14) }, svcNoShr) }), func() { svcTxt(meta, ty.Caption, c.FgSecondary, svcTNum, svcGrow0) })
					hdrC := svcDo(func() { hWrap(g.Tight, topR) }, func() { ui.Row().Style(svcFill0, sy.Align(sy.Start), sy.Gap(g.Atomic)).Children(metaR) })
					box.Children(func() {
						svcW(g.Group, func() { noticeIconBadge(remixicon.CircleAlert, sc) }, func() { ui.Column().Style(svcG1, sy.MinWidth(180), sy.Gap(g.Atomic)).Children(hdrC) })
						callIf(n.WhileAway, func() { prettyText(waDesc).Style(sy.TextColor(c.FgSecondary), sy.FontSize(ty.Caption)) })
						callIf(hint != "", func() { diagnosticCalloutLine(hint, svcSD) })
						callIf(len(n.LogTail) > 0, func() { diagnosticLogBlock("exited-log-"+ck, logT, lt, false) })
						svcTipRow(g.Tight, func() {
							act(true, outlineIconButton, remixicon.RotateCw, "services.exited.action.restart_same", !can || n.Model == "" || n.Engine == "", func() { s.handleExitNoticeAction(n, false) })
							act(true, outlineIconButton, remixicon.SlidersHorizontal, "services.exited.action.adjust_params", !can, func() { s.handleExitNoticeAction(n, true) })
							act(!s.remoteView(), outlineIconButton, remixicon.FileText, "services.exited.action.view_log", trim(n.LogPath) == "", func() { s.openEngineCardLog(n.LogPath) })
							act(hint != "" || lt != "", outlineIconButton, remixicon.Copy, "common.error.copy_diagnostics", false, func() {
								s.copyToClipboardKeys(diag, "common.error.diagnostics_copied", "common.error.diagnostics_copy_failed")
							})
							ui.Box().Style(svcG1)
							act(true, outlineIconButton, remixicon.X, "services.exited.action.dismiss", false, func() { s.dismissExitedServiceNoticeByID(n.ID) })
						}, svcWFill, sy.Wrap(true))
					})
				})
			}
		})
	})
}
