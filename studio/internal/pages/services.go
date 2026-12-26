package pages

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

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
func defaultServiceContextSize(v int64) int64 { return cmp.Or(v, int64(8192)) }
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

type quickStartModelCandidate struct {
	model  core.ModelAsset
	engine core.EngineAsset
	assess core.DualLayerMemoryAssessment
	rank   int
	order  int
}

func (s *viewState) servicesLiveMemoryAssessment() core.DualLayerMemoryAssessment {
	dev := s.activeDevice()
	hw := s.localHardwareMemoryBudget(false)
	if hw.Known {
		capAt := pick(hw.UsingHostPool && dev.HostMemoryCapturedAt != nil, dev.HostMemoryCapturedAt, dev.CapturedAt)
		assess := core.AssessDualLayerMemory(dev.Snapshot, capAt, s.activeManagedServices(), core.ModelAsset{}, "", 0, nil, nil, "")
		if !s.remoteView() && s.memorySummary.Known {
			if assess.Live.ManagedUsedGB == 0 && s.memorySummary.UsedGB > 0 {
				assess.Live.ManagedUsedGB = s.memorySummary.UsedGB
				assess.Live.LiveFreeGB = s.memorySummary.RemainingGB
				assess.Live.AvailableAfterStopGB = s.memorySummary.AvailableGB
				assess.Live.ReclaimableGB = roundUIMemoryGB(max(0, s.memorySummary.AvailableGB-s.memorySummary.RemainingGB))
			}
		}
		assess.Live.Known = true
		assess.Live.RunnableNow = assess.Live.LiveFreeGB >= 2.0 && (assess.Hardware.CapGB <= 0 || assess.Live.LiveFreeGB >= assess.Hardware.CapGB*0.15)
		return assess
	}
	if sum := s.currentMemorySummary(); sum.Known {
		reclaim := roundUIMemoryGB(max(0, sum.AvailableGB-sum.RemainingGB))
		return core.DualLayerMemoryAssessment{
			Hardware: core.HardwareFit{TotalGB: sum.TotalGB, CapGB: sum.AvailableGB},
			Live: core.LiveLaunchability{
				Known:                true,
				RunnableNow:          sum.RemainingGB >= 2.0 && (sum.AvailableGB <= 0 || sum.RemainingGB >= sum.AvailableGB*0.15),
				LiveFreeGB:           sum.RemainingGB,
				AvailableAfterStopGB: sum.AvailableGB,
				ManagedUsedGB:        sum.UsedGB,
				ReclaimableGB:        reclaim,
			},
			Budget: sum,
		}
	}
	return core.DualLayerMemoryAssessment{}
}

func (s *viewState) selectServicesDefaultRunnable() core.DefaultModelSelection {
	reg, dev := s.activeRegistry(), s.activeDevice()
	hw := s.localHardwareMemoryBudget(false)
	capAt := pick(hw.UsingHostPool && dev.HostMemoryCapturedAt != nil, dev.HostMemoryCapturedAt, dev.CapturedAt)
	engines := keepWhere(orderEnginesWithinTracks(reg.Engines), s.isStandaloneEngineUsable)
	if len(engines) == 0 {
		engines = orderEnginesWithinTracks(reg.Engines)
	}
	opts := core.DefaultModelSelectOptions{
		PreferredEngine: s.engine,
		Snapshot:        dev.Snapshot,
		CapturedAt:      capAt,
		ActiveServices:  s.activeManagedServices(),
		Compatible:      s.compatibleStandaloneEngine,
	}
	return core.SelectDefaultRunnableModel(reg.Models, engines, opts)
}

func (s *viewState) servicesQuickStartModels(limit int) []quickStartModelCandidate {
	reg, dev := s.activeRegistry(), s.activeDevice()
	hw := s.localHardwareMemoryBudget(false)
	capAt := pick(hw.UsingHostPool && dev.HostMemoryCapturedAt != nil, dev.HostMemoryCapturedAt, dev.CapturedAt)
	engines := keepWhere(orderEnginesWithinTracks(reg.Engines), s.isStandaloneEngineUsable)
	if len(engines) == 0 {
		engines = orderEnginesWithinTracks(reg.Engines)
	}
	activeSvcs := s.activeManagedServices()
	var cands []quickStartModelCandidate
	for idx, m := range reg.Models {
		if !m.Available {
			continue
		}
		var bestEng core.EngineAsset
		for _, e := range engines {
			if s.compatibleStandaloneEngine(m, e) {
				bestEng = e
				break
			}
		}
		if bestEng.Name == "" {
			continue
		}
		ctxSize := defaultServiceContextSize(s.recommendedStandaloneContext(m))
		assess := core.AssessDualLayerMemory(dev.Snapshot, capAt, activeSvcs, m, bestEng.Family, ctxSize, nil, nil, "")
		rank := 4
		switch assess.Live.Status {
		case core.LiveLaunchRunnableNow:
			rank = 0
		case core.LiveLaunchRunnableAfterStop:
			rank = 1
		case core.LiveLaunchUnknown:
			rank = 2
		case core.LiveLaunchExceedsLiveFree:
			rank = 3
		}
		cands = append(cands, quickStartModelCandidate{model: m, engine: bestEng, assess: assess, rank: rank, order: idx})
	}
	slices.SortFunc(cands, func(a, b quickStartModelCandidate) int {
		if a.rank != b.rank {
			return cmp.Compare(a.rank, b.rank)
		}
		return cmp.Compare(a.order, b.order)
	})
	if limit > 0 && len(cands) > limit {
		return cands[:limit]
	}
	return cands
}

func (s *viewState) isPrimaryDockService(rt core.NodeRuntimeSlice, st core.EngineState, idx int) bool {
	gw := s.gatewayStatusSnapshot()
	tk := s.serviceGatewayTargetKey(rt, st)
	if tk != "" && isCurrentGatewayTarget(gw, tk) {
		return true
	}
	for _, other := range rt.Services {
		if other.State != "running" {
			continue
		}
		if otk := s.serviceGatewayTargetKey(rt, other); otk != "" && isCurrentGatewayTarget(gw, otk) {
			return false
		}
	}
	for i, other := range rt.Services {
		if other.State == "running" {
			return i == idx
		}
	}
	return false
}

func (s *viewState) renderServicesLiveMemoryCard(rt core.NodeRuntimeSlice) {
	t := design.TokensOf()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	assess := s.servicesLiveMemoryAssessment()
	gw := s.gatewayStatusSnapshot()
	refFn := s.drawerMemoryRefreshAction()
	anyLAN := slices.ContainsFunc(s.activeManagedServices(), func(st core.EngineState) bool { return st.LANAccess })

	cardColumn(g.Group, func() {
		hRow(g.Tight, func() {
			heading(tr("services.memory_card.title"), 3).Style(svcGrow0)
			svcIconBtn(refFn != nil, cardGhostIconButton, remixicon.RefreshCw, "services.params.memory.refresh", false, s.act(refFn))
		}).Style(svcFill0)
		renderLiveMemoryBar(assess)
		if assess.Live.ReclaimableGB > 0 {
			capTxt(trf("services.memory_card.reclaimable",
				"reclaim", formatMemoryGiB(assess.Live.ReclaimableGB),
				"after", formatMemoryGiB(assess.Live.AvailableAfterStopGB),
			), c.FgSecondary, svcTNum, sy.Pretty(true))
		} else if assess.Live.Known {
			capTxt(tr("services.memory_card.live_note"), c.FgTertiary, sy.Pretty(true))
		}
		if !rt.IsRemote && gw.Running {
			cardDivider()
			hostPort := cmp.Or(gatewayHostPort(gw.BaseURL), trim(gw.BaseURL))
			curModel := s.currentGatewayModelName()
			vStack(g.Atomic, func() {
				hRow(g.Tight, func() {
					hCenter(g.Atomic, func() {
						colorDot(6, c.Success.Solid)
						ui.Text(tr("services.memory_card.gateway_title")).Style(sy.FontSize(ty.Caption), sy.FontWeight(600), sy.TextColor(c.FgPrimary), svc1L)
					}).Style(svcGrow0)
					callIf(anyLAN, func() { smBadge(tr("services.memory_card.lan_active"), svcSW, badgeSoft) })
				}).Style(svcFill0)
				hRow(g.Tight, func() {
					gwEl := ui.Text(hostPort).Key("services-memory-card-gw").Style(svcGrow0, sy.FontSize(ty.Caption), sy.TextColor(c.FgSecondary), sy.Font("monospace"), svcTNum, svcOneLine).TruncateMiddle()
					design.Tooltip(gwEl, trim(gw.BaseURL))
					callIf(trim(gw.BaseURL) != "", func() {
						clientCopyIconBtn("services-memory-card-copy-gw", tr("services.clients.action.copy_gateway"), s.svcCp(gw.BaseURL, "services.clients.toast.gateway_copied"))
					})
				}).Style(svcFill0)
				callIf(curModel != "", func() {
					capTxt(trf("services.memory_card.gateway_model", "model", curModel), c.FgTertiary, svcOneLine).TruncateMiddle()
				})
			})
		}
	}).Key("services-live-memory-card")
}

func (s *viewState) renderServicesEmptyHeroCard(rt core.NodeRuntimeSlice) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	sel := s.selectServicesDefaultRunnable()
	nav := func(p string) func() { return s.act(func() { s.navigateTo(p, "") }) }

	cardColumn(g.Group, func() {
		hCenter(g.Tight, func() {
			iconTileBox(t.Control.MD, t.Radius.Control, c.AccentSubtleBg, c.Accent.Alpha(0.28), remixicon.Server, 16, c.AccentFg)
			vGrow(g.Atomic, func() {
				capTxt(tr("services.empty.title"), c.FgTertiary, svcOneLine)
				heading(tr("services.empty.hero_title"), 2).Style(svcMin0)
			})
		}).Style(svcFill0)

		prettyText(tr(pick(sel.Found, "services.empty.hero_desc", "services.empty.desc"))).Style(sy.FontSize(ty.Body), sy.TextColor(c.FgSecondary))

		if sel.Found {
			m, eng, assess := sel.Model, sel.Engine, sel.Assessment
			title := cmp.Or(trim(m.Name), modelLabel(m))
			sizeStr := pick(m.SizeBytes != nil && *m.SizeBytes > 0, formatBytes(m.SizeBytes), "")
			canDirectRun := (!assess.Live.Known || assess.Live.RunnableNow) && !s.busy && rt.Online
			cardInsetWell(ui.Column().Key("services-empty-preselected").Style(svcFill0, sy.Gap(g.Tight), sy.Padding(in.NestedX, in.Surface))).Children(func() {
				hRow(g.Tight, func() {
					shellTxt(tr("services.empty.preselected_label"), c.FgTertiary, sy.FontWeight(600), svcOneLine)
					ui.Spacer()
					callIf(sizeStr != "", func() { capTxt(sizeStr, c.FgSecondary, svcTNum, svcNoShr) })
				}).Style(svcFill0)
				hCenter(g.Tight, func() {
					modelIconBox(s.modelIconHint(title), t.Control.SM, t.Radius.SM)
					vGrow(g.Atomic, func() {
						truncTextMiddle(title, ty.CardTitle, 700, c.FgPrimary, false).Style(svcMax100)
						hCenter(g.Atomic, func() {
							renderBrandEngineIcon(eng.Family, 12, c.FgSecondary)
							secondaryCaption(eng.Name).Style(svcOneLine).TruncateMiddle()
						}).Style(svcMin0)
					})
				}).Style(svcFill0)
				renderDualLayerMemoryBadges(assess)
				hWrap(g.Tight, func() {
					if canDirectRun {
						leadingIconButton(design.ButtonPrimary, remixicon.Play, tr("overview.rec.action.run_now")).
							Key("services-empty-hero-launch").
							OnClick(s.act(func() { s.launchModelWithBudgetFallback(m, eng.Name) }))
					}
					outlineButton(tr("overview.rec.action.configure_run")).
						Key("services-empty-hero-configure").
						Disabled(s.busy || !rt.Online).
						OnClick(s.act(func() { s.openServiceParamsDrawerForModelEngine(m, eng.Name) }))
				}).Style(svcFill0)
			})
		}

		hWrap(g.Tight, func() {
			callIf(rt.IsRemote, func() {
				leadingIconButton(design.ButtonSecondary, remixicon.Plus, tr("common.action.start_model")).
					Disabled(!rt.Online || s.busy).
					OnClick(s.act(s.openServiceParamsDrawerForNew))
			})
			callIf(!rt.IsRemote && s.canStartManagedEngine(), func() {
				secondaryActionButton(tr("common.action.start_service"), s.actionBusy("start-engine")).
					Disabled(s.busy).
					OnClick(s.act(s.startManagedEngine))
			})
			svcLblBtn(true, button, "overview.action.view_recommendations", false, nav("overview"))
			svcLblBtn(true, button, "common.action.open_models", false, s.act(func() { s.browseInstalledModels("all", "") }))
		}).Style(svcFill0)
	}).Key("services-empty-hero-card")
}

func (s *viewState) renderServicesEmptyQuickStartCard(rt core.NodeRuntimeSlice) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	cands := s.servicesQuickStartModels(4)

	vStack(g.Group, func() {
		s.renderServicesLiveMemoryCard(rt)
		cardColumn(g.Group, func() {
			vStack(g.Atomic, func() {
				heading(tr("services.empty.quickstart_title"), 3).Style(svcMin0)
				capTxt(tr("services.empty.quickstart_sub"), c.FgSecondary, svcMin0)
			})
			if len(cands) == 0 {
				cardInsetWell(ui.Column().Key("services-empty-no-models").Style(svcFill0, sy.Gap(g.Atomic), sy.Padding(in.NestedX, in.Surface))).Children(func() {
					bodyTxt(tr("services.empty.quickstart_none_title"), c.FgPrimary, sy.FontWeight(600))
					prettyText(tr("services.empty.quickstart_none_desc")).Style(sy.FontSize(ty.Caption), sy.TextColor(c.FgSecondary))
				})
				return
			}
			vStack(g.Tight, func() {
				for _, item := range cands {
					m, eng, assess := item.model, item.engine, item.assess
					title := cmp.Or(trim(m.Name), modelLabel(m))
					badgeLbl, badgeKind := liveLaunchStatusBadgeSpec(assess.Live.Status)
					metaParts := appendNonEmpty(nil,
						pick(m.SizeBytes != nil && *m.SizeBytes > 0, formatBytes(m.SizeBytes), ""),
						pick(assess.Live.EstimatedGB > 0, trf("common.model_picker.est_memory", "gb", formatMemoryGiB(assess.Live.EstimatedGB)), ""),
						eng.Name,
					)
					canRun := (!assess.Live.Known || assess.Live.RunnableNow) && !s.busy && rt.Online
					cardInsetWell(ui.Row().Key("services-quickstart-row-"+m.Name).Style(svcFill0, sy.Align(sy.Center), sy.Gap(g.Tight), sy.Padding(in.NestedY, in.NestedX))).Children(func() {
						modelIconBox(s.modelIconHint(title), t.Control.SM, t.Radius.SM)
						vGrow(g.Atomic, func() {
							hWrapCenter(g.Tight, func() {
								truncTextMiddle(title, ty.Body, 600, c.FgPrimary, false).Style(svcGrow0)
								smBadge(badgeLbl, badgeKind, badgeSoft)
							}).Style(svcFill0)
							capTxt(strings.Join(metaParts, " · "), c.FgSecondary, svcTNum, svcOneLine).TruncateMiddle()
						})
						if canRun {
							sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.Play, tr("common.start")).
								Key("services-quickstart-run-" + m.Name).
								Label(tr("common.start") + " · " + title).
								Style(svcNoShr).
								OnClick(s.act(func() { s.launchModelWithBudgetFallback(m, eng.Name) }))
						} else {
							sizedButton(design.ButtonOutline, design.SizeSM, tr("common.params")).
								Key("services-quickstart-params-" + m.Name).
								Label(tr("common.params") + " · " + title).
								Style(svcNoShr).
								Disabled(s.busy || !rt.Online).
								OnClick(s.act(func() { s.openServiceParamsDrawerForModelEngine(m, eng.Name) }))
						}
					})
				}
			}).Key("services-quickstart-list")
		}).Key("services-empty-quickstart-card")
		collapseReveal("services-empty-recent-section", s.hasVisibleRecentServices(), g.Group, s.renderRecentServicesBlock)
	})
}

func (s *viewState) servicesOverviewTabView() {
	g, rt := design.TokensOf().Space.Rel, s.activeRuntimeSlice()
	act, prep, rem := s.activeManagedServices(), s.pendingStandalonePreparations(), s.remoteView()
	orph, fail := !rem && (slices.ContainsFunc(s.effectiveManagedServices(), func(st svcES) bool { return st.State == "orphaned" }) || s.engineState.State == "orphaned"), !rem && s.engineState.State == "failed"
	dot := pick(len(act) > 0, svcSS, pick(len(prep) > 0, svcSA, pick(orph, svcSW, pick(fail, svcSD, svcSN))))
	sub := pick(len(act) > 0, trf("services.kpi.instances_count", "count", len(act)), pick(len(prep) > 0, tr("sidebar.status.service_starting"), pick(orph, tr("services.page.summary_orphaned"), pick(fail, tr("services.page.summary_failed"), tr("services.kpi.idle_sub")))))
	uI, aI := kpiStripItem{Icon: remixicon.Activity, Label: tr("services.kpi.memory_used"), Value: "—"}, kpiStripItem{Icon: remixicon.Cpu, Label: tr("services.kpi.memory_available"), Value: "—"}
	if mem := s.currentMemorySummary(); mem.Known {
		uI, aI = knownMemoryKPIItems(mem)
	} else if snap, err := parseDeviceSnapshot(s.activeDevice().Snapshot); snap != nil && err == nil {
		hw, miss := snap.object("hardware"), tr("common.unknown")
		db := func(k string) string { v := deviceBytesFor(hw[k]); return pick(v == miss, "", v) }
		av, tot := db("memory_available_bytes"), db("memory_total_bytes")
		aI.Value, aI.Sub = cmp.Or(av, "—"), pick(tot != "", trf("services.page.summary_memory", "available", cmp.Or(av, miss), "total", tot), "")
	}
	rl, dis, rfA := tr("engine.discovery.refresh"), s.discovering || s.busy, s.act(s.refreshDiscovery)
	rf := func() { refreshIconButton(rl, s.discovering).Disabled(dis).OnClick(rfA) }
	sec := func(gap float32, tk string, trl, body func()) {
		hd := func() { heading(tr(tk), 3).Style(svcGrow0) }
		svcV(gap, func() { svcH(g.Tight, hd, trl) }, body)
	}
	renderTopChrome := func() {
		collapseReveal("services-remote-offline-"+rt.NodeID, rt.IsRemote && !rt.Online, 0, func() { s.libraryRemoteOfflineStrip(s.runtimeNodeSnapshot(rt)) })
		kpiStrip([]kpiStripItem{{Icon: remixicon.Server, Label: tr("services.kpi.active"), Value: svcFmt("%d", len(act)), Sub: sub, DotKind: dot, ShowDot: true}, uI, aI})
		s.renderExitedServiceCard()
	}

	isEmpty := len(rt.Services) == 0 && len(prep) == 0 && !fail
	if isEmpty {
		centeredCanvas(layoutMaxFocusedDualEmpty, func() {
			vStack(g.Section, func() {
				renderTopChrome()
				layoutFocusedDualEmpty(
					func() { s.renderServicesEmptyHeroCard(rt) },
					func() { s.renderServicesEmptyQuickStartCard(rt) },
				)
				callIf(!rt.IsRemote, func() { sec(g.Tight, "services.section.discovered", rf, s.discoveredServicesSection) })
			})
		})
		return
	}

	centeredCanvas(layoutMaxWorkbench, func() {
		vStack(g.Section, func() {
			renderTopChrome()
			layoutWorkbench(
				func() {
					vStack(g.Section, func() {
						sec(g.Group, "services.section.managed", nil, s.managedServiceSection)
						callIf(!rt.IsRemote, func() { sec(g.Tight, "services.section.discovered", rf, s.discoveredServicesSection) })
					})
				},
				func() {
					vStack(g.Section, func() {
						s.renderServicesLiveMemoryCard(rt)
						collapseReveal("services-recent-section", s.hasVisibleRecentServices(), g.Group, s.renderRecentServicesBlock)
					})
				},
			)
		})
	})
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
	}).Key("managed-service-section").Style(sizeHeightTransition())
}
func (s *viewState) renderServiceEndpointCopyChip(st core.EngineState, innerR float32) {
	url, ok := serviceEndpointDisplay(st)
	callIf(ok, func() {
		t := design.TokensOf()
		c, in, m, short := t.Color, t.Space.Inset, sy.Font("monospace"), strings.TrimPrefix(strings.TrimPrefix(url, "http://"), "https://")
		pill := pick(st.LANAccess, trf("services.card.lan_listen", "addr", short), short)
		chip := applyHoverPressBg(ui.Row().Key("svc-endpoint-pill-"+serviceKey(st)).Style(svcHCBorder([]sy.Attr{sy.AlignSelf(sy.Center), sy.Align(sy.Center), svcMin0, svcMax100, sy.MinHeight(t.Control.XS), sy.Gap(t.Space.Rel.Atomic), sy.Padding(in.ControlY, in.MicroX), sy.Radius(min(innerR, t.Radius.SM)), collapseTransition()}, c.BorderDefault)...).Role(ui.RoleButton).Focusable().Label(tr("services.card.copy_endpoint")+" · "+pill).OnClick(func() { s.copyServiceEndpoint(st) }), sy.Transparent, c.SurfaceHover, c.SurfacePressed, false)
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
			hShrink(g.Atomic, svcDo(func() { inlineBadge(stL, stK, bOpt).Style(sy.MinWidth(minW)) }, svcFn(isCur || st.LANAccess, func() { svcTip(smBadge(bLbl, svcSN, badgeSoft), bTip) })))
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
			well.Style(sy.Columns(sy.Repeat(cols, sy.Fr(1))), sy.Gap(g.Section)).Children(svcDo(func() { col("services.card.metric.speed", spd) }, func() { col("services.card.metric.memory", mem) }, func() { col("services.card.metric.runtime", rtm) }))
			svcRev("svc-progress-"+sk, st.State == "starting" || st.State == "stopping", func() { progressBar(-1, tr("engine.status.transitioning")) })
			svcCol("svc-footer-"+sk, g.Group, func() { s.renderServiceCardActionsAndTunnel(st, mn, et, innerR, multi) }, siblingPositionTransition())
			callIf(canonicalPageID(s.selected) == "services" && !rt.IsRemote && st.State == "running" && s.isPrimaryDockService(rt, st, idx), func() {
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
func parseUIMemoryTimestamp(r string) (time.Time, bool) {
	ts, err := time.Parse(time.RFC3339Nano, trim(r))
	return ts, err == nil
}
func (s *viewState) localHardwareMemoryBudget(forceHost bool) uiHardwareMemoryInfo {
	if snap := s.activeDevice().Snapshot; !s.hwMemoryCache.valid || !bytes.Equal(s.hwMemoryCache.rawCopy, snap) {
		h, d := catalog.LaunchMemoryPools(snap)
		s.hwMemoryCache = uiHardwareMemoryCache{true, append(s.hwMemoryCache.rawCopy[:0], snap...), h, d, s.hwMemoryCache.parseCount + 1}
	}
	return pick(forceHost, s.hwMemoryCache.host, s.hwMemoryCache.discrete)
}
func uiEffectiveAvailableMemoryGB(hw uiHardwareMemoryInfo, ref, excl float64) float64 {
	return pick(!hw.Known, 0.0, roundUIMemoryGB(pick(hw.HasSnapshotFree, min(hw.CapGB, hw.SnapshotFreeGB+ref+excl), hw.CapGB)))
}
func (s *viewState) activeLocalServicesMemoryForPool(hw uiHardwareMemoryInfo, exclID string) (used, refUsed, exclRef float64) {
	dev := s.activeDevice()
	capT, okC := parseUIMemoryTimestamp(derefOr(pick(hw.UsingHostPool && dev.HostMemoryCapturedAt != nil, dev.HostMemoryCapturedAt, dev.CapturedAt)))
	for _, st := range s.activeManagedServices() {
		if (st.State != "starting" && st.State != "running") || (hw.Known && !hw.Unified && (st.GPULayers != nil && *st.GPULayers == 0) != hw.UsingHostPool) {
			continue
		}
		u := cmp.Or(st.EstimatedMemoryGB, derefOr(st.RuntimeMemoryGB))
		if m, ok := s.findModelAsset(cmp.Or(trim(st.ModelName), displayName(st.Model))); u <= 0 && ok {
			_, _, u, _ = core.EstimateModelAssetMemory(m, st.Family, st.ContextSize, 1.0)
		}
		callIf(u > 0, func() {
			stT, okS := parseUIMemoryTimestamp(st.StartedAt)
			r := pick(st.State == "running" && okC && okS && !stT.After(capT), u, 0.0)
			svcIf(exclID != "" && (st.ServiceID == exclID || serviceKey(st) == exclID), func() { exclRef += r }, func() { used, refUsed = used+u, refUsed+r })
		})
	}
	return roundUIMemoryGB(used), roundUIMemoryGB(refUsed), roundUIMemoryGB(exclRef)
}
func (s *viewState) estimateLocalMemoryBudgetWithFactor(m, e string, ctx int64, gpu *int, kv float64) (core.ServiceMemoryBudget, float64, float64) {
	ma, _ := s.findModelAsset(m)
	return s.modelMemoryBudget(ma.EffectiveMemoryBytes(), m, e, ctx, gpu, kv)
}
func (s *viewState) modelMemoryBudget(mb *int64, model, eng string, ctx int64, gpu *int, kv float64) (core.ServiceMemoryBudget, float64, float64) {
	m, hasM := s.findModelAsset(model)
	fh := gpu != nil && *gpu == 0
	hw := s.localHardwareMemoryBudget(fh)
	used, ref, excl := s.activeLocalServicesMemoryForPool(hw, pick(trim(model) != "" && trim(eng) != "", core.ServiceIDFor(model, eng), ""))
	hwK := hw.Known || (!s.remoteView() && !fh && s.memorySummary.Known)
	tot, av := pick(hw.Known, hw.TotalGB, pick(hwK, s.memorySummary.TotalGB, 0)), pick(hw.Known, uiEffectiveAvailableMemoryGB(hw, ref, excl), pick(hwK, s.memorySummary.AvailableGB, 0))
	w, k, est, estK := 0.0, 0.0, 0.0, false
	if hasM {
		engFam := ""
		if ea, okE := s.findEngineAsset(eng); okE {
			engFam = s.engineCatalogFamilyFor(ea, false)
		}
		if derefOr(m.EffectiveMemoryBytes()) == 0 && derefOr(mb) > 0 {
			m.SizeBytes = mb
		}
		w, k, est, estK = core.EstimateModelAssetMemory(m, engFam, ctx, kv)
	} else if derefOr(mb) > 0 {
		w, k, est, estK = catalog.EstimateModelMemoryWithArch(*mb, ctx, kv, m.KVArch())
	}
	rem, known := roundUIMemoryGB(max(0.0, av-used)), hwK && estK
	return core.ServiceMemoryBudget{TotalGB: tot, AvailableGB: av, UsedGB: used, EstimatedGB: est, RemainingGB: rem, Enough: !known || est <= rem+1e-6, Known: known}, w, k
}
func (s *viewState) checkMemoryBudget(m, e string, c int64, g *int) core.ServiceMemoryBudget {
	b, _, _ := s.estimateLocalMemoryBudgetWithFactor(m, e, c, g, 1.0)
	return b
}
func (s *viewState) currentMemorySummary() core.ServiceMemoryBudget {
	return pick(!s.remoteView() && s.memorySummary.Known, s.memorySummary, s.memorySummaryForPool(s.localHardwareMemoryBudget(false)))
}
func (s *viewState) memorySummaryForPool(hw uiHardwareMemoryInfo) core.ServiceMemoryBudget {
	used, ref, _ := s.activeLocalServicesMemoryForPool(hw, "")
	av := uiEffectiveAvailableMemoryGB(hw, ref, 0)
	rem := roundUIMemoryGB(max(0.0, av-used))
	return pick(!hw.Known, core.ServiceMemoryBudget{UsedGB: used, Enough: true}, core.ServiceMemoryBudget{TotalGB: hw.TotalGB, AvailableGB: av, UsedGB: used, RemainingGB: rem, Enough: rem > 0, Known: true})
}
func (s *viewState) refreshDrawerMemorySnapshotSync() {
	callIf(!s.remoteView() && s.service != nil && s.service.RefreshHostMemorySnapshot(), func() { s.device, s.memorySummary = s.service.Device(), s.service.CurrentServiceMemorySummary() })
}
func (s *viewState) refreshDrawerMemorySnapshot() {
	callIf(!s.remoteView() && s.service != nil, func() {
		svcIf(s.win == nil && s.updateWindow == nil, s.refreshDrawerMemorySnapshotSync, func() {
			svc := s.service
			go func() {
				callIf(svc.RefreshHostMemorySnapshot(), func() {
					dev, sum := svc.Device(), svc.CurrentServiceMemorySummary()
					s.updateView(func() { callIf(!s.remoteView(), func() { s.device, s.memorySummary = dev, sum }) })
				})
			}()
		})
	})
}
func (s *viewState) drawerMemoryRefreshAction() func() {
	return pick(s.remoteView() || s.service == nil, (func())(nil), s.refreshDrawerMemorySnapshot)
}
func (s *viewState) serviceMemoryBudgetBarWithOptions(b core.ServiceMemoryBudget, o serviceMemoryBarOptions) {
	t, w, kv := design.TokensOf(), o.WeightsGB, o.KVGB
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	svcRev("service-memory-budget-reveal", b.Known && b.AvailableGB > 0, func() {
		r, hasBD := max(0.0, min(1.0, (b.UsedGB+b.EstimatedGB)/b.AvailableGB)), w > 0 || kv > 0
		kvC, kind := pick(!b.Enough, c.Danger.Solid, pick(r >= 0.85, c.Warning.Solid, c.Success.Solid)), pick(!b.Enough, svcSD, pick(r >= 0.85, svcSW, svcSS))
		lbl, mt, rl := pick(!b.Enough, tr("services.params.memory.over_budget"), pick(r >= 0.85, tr("services.params.memory.tight"), trf("services.params.memory.headroom", "free", svcFmt("%.1f", max(0.0, b.RemainingGB-b.EstimatedGB))))), tr("services.params.memory.title"), tr("services.params.memory.refresh")
		minW, ch := min(float32(160), svcMaxSampleW(0, ui.Current().Theme().Rem(.86), 400, true, trf("services.params.memory.headroom", "free", "999.9"), tr("services.params.memory.tight"), tr("services.params.memory.over_budget"))+g.Tight*2+2), sy.MinHeight(captionLineHeight()*2)
		sum := pick(hasBD, trf("services.params.memory.breakdown", "weights", svcFmt("%.1f", w), "kv", svcFmt("%.1f", kv), "est", svcFmt("%.1f", b.EstimatedGB), "remaining", svcFmt("%.1f", b.RemainingGB)), trf("services.params.memory.summary", "used", svcFmt("%.1f", b.UsedGB), "est", svcFmt("%.1f", b.EstimatedGB), "remaining", svcFmt("%.1f", b.RemainingGB), "available", svcFmt("%.1f", b.AvailableGB)))
		up, wp := min(100.0, (b.UsedGB/b.AvailableGB)*100), pick(hasBD, min(100-min(100.0, (b.UsedGB/b.AvailableGB)*100), (w/b.AvailableGB)*100), 0)
		seg := func(p float64, bg sy.Color, full bool) {
			wpA, rad := sy.Width(sy.Percent(float32(p))), pick(full, t.Radius.Full, float32(0))
			callIf(p > 0, func() { svcBox("", nil, wpA, sy.Height(4), sy.Background(bg), sy.Radius(rad)) })
		}
		hdr := svcDo(func() { svcTxt(mt, ty.ShellLabel, c.FgTertiary, svcOneLine, svcG1) }, svcFn(o.OnRefresh != nil, func() { cardGhostIconButton(remixicon.RefreshCw, rl).Style(svcNoShr).OnClick(s.act(o.OnRefresh)) }), func() { badge(lbl, kind, badgeOptions{Size: design.SizeSM}).Style(sy.MinWidth(minW)) })
		barSt, bar := []sy.Attr{svcWFill, sy.Height(4), sy.Radius(t.Radius.Full), sy.Overflow(sy.Clip), sy.Background(c.BorderSubtle)}, svcDo(func() { seg(up, c.FgTertiary.Alpha(0.45), false); seg(wp, c.Accent, false) }, func() { seg(pick(hasBD, min(100-up-wp, (kv/b.AvailableGB)*100), r*100), kvC, !hasBD) })
		ui.Column().Key("service-memory-budget-card").Style(svcFill0, sy.Gap(g.Atomic), sy.Padding(in.NestedY, 0), sizeHeightTransition()).Children(svcDo(func() { hRow(g.Atomic, hdr) }, func() { ui.Row().Style(barSt...).Children(bar) }, func() { svcBox("", func() { captionNum(sum) }, svcFill0, ch) }))
		nk := pick(o.HasLowMemoryTier, "services.params.memory.insufficient", pick(b.UsedGB > 0 && o.CanLowerContext, "services.params.memory.insufficient_ctx_stop", pick(b.UsedGB > 0, "services.params.memory.insufficient_stop", pick(o.CanLowerContext, "services.params.memory.insufficient_ctx", "services.params.memory.insufficient_free_ram"))))
		compactNoticeReveal("service-memory-over-budget", !b.Enough, g.Atomic, svcSD, trf(nk, "remaining", svcFmt("%.1f", b.RemainingGB), "est", svcFmt("%.1f", b.EstimatedGB)))
	})
}
func serviceMetricTile(r float32, l, v, sub string, tab bool) {
	serviceMetricTileWithIcon(serviceMetricTileSpec{r, l, v, sub, tab, nil})
}
func serviceMetricTileWithIcon(sp serviceMetricTileSpec) {
	t := design.TokensOf()
	g, in, c, ty, hd := t.Space.Rel, t.Space.Inset, t.Color, t.Type, hasDigit(sp.Sub)
	vRow := svcDo(svcFn(sp.Icon != nil, func() { centerBox(16, 16, sp.Icon) }), func() { truncTextMiddle(sp.Value, ty.Section, 600, c.FgPrimary, sp.Tabular).Style(svcG1) })
	sRow := svcDo(svcFn(sp.Sub != "", func() { truncTextMiddle(sp.Sub, ty.Caption, 400, c.FgSecondary, hd) }))
	cardInsetWell(ui.Column().Style(svcFill0, sy.Padding(in.NestedX, in.Surface), sy.Gap(g.Atomic))).Style(sy.Radius(sp.Radius)).Children(svcDo(func() { svcTipCap(sp.Label, ty.ShellLabel, c.FgTertiary) }, func() { hRow(g.Atomic, vRow).Style(svcMin0) }, func() { hRow(0, sRow).Style(sy.MinHeight(t.Control.SM)) }))
}
func recentPresetKey(p core.ServicePreset) core.ServicePresetKey {
	return svcPK{Model: trim(p.Model), Engine: trim(p.Engine), PresetName: trim(p.PresetName)}
}
func recentPresetUniqueID(p core.ServicePreset) string {
	return trim(p.Model) + "\x00" + trim(p.Engine) + "\x00" + trim(p.PresetName)
}
func recentPresetDisplayTitle(m string) string {
	t := trim(m)
	return pick(len(t) > 5 && strings.EqualFold(t[max(0, len(t)-5):], ".gguf"), cmp.Or(trim(t[:max(0, len(t)-5)]), t), t)
}
func (s *viewState) presetRunningStatus(p svcSP) (bool, bool, svcES) {
	st, ok := s.findRunningServiceByModelEngine(p.Model, p.Engine)
	if !ok {
		return false, false, svcES{}
	}
	name, rp := trim(st.PresetName), st.RequestedPort
	f, hit := findOne(s.lookupServicePresets(p.Model, p.Engine), func(x svcSP) bool {
		return name == "" && trim(x.PresetName) != "" && presetMatchesServiceState(x, st, rp)
	})
	setIf(&name, hit, trim(f.PresetName))
	return name == trim(p.PresetName), name != trim(p.PresetName), st
}
func (s *viewState) hasVisibleRecentServices() bool {
	return slices.ContainsFunc(s.activeRecentServices(), func(p svcSP) bool { e, _, _ := s.presetRunningStatus(p); return !e })
}
func (s *viewState) isRecentPresetSelected(p svcSP) bool {
	return s.serviceParams.open && s.serviceParams.mode == serviceParamsModePreset && s.serviceParams.model == p.Model && s.serviceParams.engine == p.Engine && trim(s.serviceParams.presetChoice) == trim(p.PresetName)
}
func (s *viewState) recentPresetTuningChips(family string, preset svcSP) []string {
	p, fam := core.ParseDrawerRunParams(family, core.StandaloneStartRequest{ExtraArgs: preset.ExtraArgs}), trim(family)
	caps, _ := engine.CapabilitiesOf(fam)
	kv, conc, gpu := pick(fam == "vllm", p.KVCacheDtype, pick(fam == "splash", p.SplashKVFormat, pick(p.KVCacheType != "f16", p.KVCacheType, ""))), cmp.Or(p.MaxNumSeqs, pick(p.OMLXMaxConc != "1", p.OMLXMaxConc, ""), pick(p.SplashMaxConc != "1", p.SplashMaxConc, ""), pick(p.ParallelSlots != "1", p.ParallelSlots, "")), !caps.DirectoryModel && preset.GPULayers != nil && *preset.GPULayers >= 0
	chips := appendNonEmpty(nil, pick(kv != "", trf("services.recent.chip.kv", "value", kv), ""), pick(p.TensorParallel != "" && p.TensorParallel != "1", trf("services.recent.chip.tp", "count", p.TensorParallel), ""), pick(p.MaxTokens != "", trf("services.recent.chip.max_tokens", "count", p.MaxTokens), ""), pick(p.OMLXMemGuard != "", trf("services.recent.chip.mem_guard", "value", p.OMLXMemGuard), ""), pick(conc != "", trf("services.recent.chip.parallel", "count", conc), ""), pick(p.OMLXHotCache != "", trf("services.recent.chip.hot_cache", "value", p.OMLXHotCache), ""), pick(p.OMLXNoCache == "on", tr("services.recent.chip.no_cache"), ""), pick(gpu, pick(derefOr(preset.GPULayers) == 0, tr("services.recent.chip.cpu_only"), trf("services.recent.chip.gpu_layers", "count", svcFmt("%d", derefOr(preset.GPULayers)))), ""), pick(p.FlashAttn == "on", tr("common.flash_attn"), ""))
	return chips[:min(2, len(chips))]
}
func (s *viewState) formatRecentStartedAgo(raw string, compact bool) (string, string) {
	ts, ok := parseUIMemoryTimestamp(raw)
	if !ok {
		return "", ""
	}
	now := s.currentTime()
	d, loc := max(0, now.Sub(ts)), ts.In(now.Location())
	u := func(n int, suf, k string) string { return pick(compact, svcFmt("%d%s", n, suf), trf(k, "count", n)) }
	return pick(d < time.Minute, tr("nodes.time.just_now"), pick(d < time.Hour, u(max(1, int(d.Minutes())), "m", "common.time.minutes_ago"), pick(d < 24*time.Hour, u(max(1, int(d.Hours())), "h", "common.time.hours_ago"), pick(d < 48*time.Hour, pick(compact, "1d", tr("services.recent.time.yesterday")), pick(d < 30*24*time.Hour, u(max(2, int(d.Hours()/24)), "d", "nodes.time.days_ago"), loc.Format(pick(loc.Year() == now.Year(), "01/02", "2006/01/02"))))))), formatTimestampShort(raw)
}
func (s *viewState) renderRecentServicesBlock() {
	entries, unavail := []recentServiceEntry(nil), []svcPK(nil)
	for _, p := range s.activeRecentServices() {
		if exact, sib, run := s.presetRunningStatus(p); !exact {
			m, found := s.findModelAsset(p.Model)
			av, b, kvF := found && m.Available, core.ServiceMemoryBudget{}, core.ExtraArgsKVFactor(s.serviceParamsEngineFamily(p.Engine), p.ExtraArgs)
			if av {
				b, _, _ = s.estimateLocalMemoryBudgetWithFactor(p.Model, p.Engine, defaultServiceContextSize(p.ContextSize), p.GPULayers, kvF)
			}
			pushIf(&unavail, !av, recentPresetKey(p))
			entries = append(entries, recentServiceEntry{p, av, sib, av && b.Known && !b.Enough, run, b})
		}
	}
	if len(entries) == 0 {
		return
	}
	t, uiC := design.TokensOf(), ui.Current()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	fg, rt, cnt, canB, coll := sy.Of(sy.TextColor(c.FgSecondary), sy.GroupHover(sy.TextColor(c.FgPrimary)), sy.GroupPressed(sy.TextColor(c.FgPrimary))), tr("services.section.recent"), svcFmt("%d", len(entries)), s.activeCanLaunchService(), len(entries) > recentServicesCollapseThreshold
	exp, outerR, pad := !coll || s.recentServicesExpanded[s.activeNodeID()], t.Radius.LG, in.ControlY
	vis, rowR := pick(coll && !exp, recentServicesDefaultVisible, len(entries)), design.ConcentricRadius(outerR, pad)
	capBtn := func(on bool, k, lbl string, bg sy.Color, ic func() *ui.SVG, fn func(), as ...sy.Attr) {
		if !on {
			return
		}
		ch := svcDo(func() { ui.Text(lbl).Style(sy.FontSize(ty.Caption), svcTNum, fg, svc1L) }, svcFn(ic != nil, func() { design.Icon(ic).Style(sy.Width(13), sy.Height(13), fg).Role(ui.RoleNone) }))
		svcWrap(applyHoverPressBg(ui.ButtonBase().Group().Label(lbl).OnClick(s.act(fn)), bg, c.SurfaceHover, c.SurfacePressed, false), k, func() { hCenter(g.Atomic, ch) }, append([]sy.Attr{sy.Align(sy.Center), sy.Justify(sy.Center)}, as...)...)
	}
	vStack(g.Group, func() {
		hRow(g.Tight, func() {
			svcH(g.Tight, func() { heading(rt, 3) }, func() { svcBadge(len(entries) > 1, cnt, svcSN, badgeSoft) }).Style(svcGrow0)
			capBtn(len(unavail) > 0, "", trf("services.recent.action.prune_unavailable", "count", len(unavail)), sy.Transparent, nil, func() { s.deleteRecentPresets(unavail, false, "services.recent.toast.pruned_unavailable") }, svcNoShr, sy.MinHeight(t.Control.XS), sy.Padding(in.ControlY, in.ControlCompact), sy.Radius(t.Radius.XS))
		}).Style(sy.MinHeight(badgeRowMinHeight()))
		surf := design.ApplyMaterial(ui.Column().Key("recent-services-surface").Style(svcWFill, sy.Padding(pad), sy.Radius(outerR)), design.MaterialCard)
		compact := isCompactContainer(surf, 0) || isCompactContent(0)
		agoW := svcMaxSampleW(68, ty.Caption, 400, true, tr("services.recent.time.yesterday"), trf("common.time.minutes_ago", "count", 59), trf("common.time.hours_ago", "count", 23), trf("nodes.time.days_ago", "count", 29), "2026/12/31")
		surf.Children(func() {
			staggerColumn("recent-services-list", 0, func(items *design.StaggerList) {
				for _, e := range entries[:vis] {
					items.Item("recent-row-"+recentPresetUniqueID(e.preset), func() {
						p, pName, title, uid := e.preset, trim(e.preset.PresetName), recentPresetDisplayTitle(e.preset.Model), recentPresetUniqueID(e.preset)
						bodyLbl, rowKey, sel, prep := p.Model+pick(pName != "", " · "+pName, ""), "recent-svc-"+uid, s.isRecentPresetSelected(p), s.standalone.isPreparing(p.Model)
						ago, fullTS := s.formatRecentStartedAgo(p.LastStartedAt, compact)
						row := ui.Row().Key(rowKey).Style(svcWFill, sy.Align(sy.Center), sy.Gap(g.Tight), sy.Padding(in.NestedY, in.NestedX), sy.Radius(rowR), sy.MinHeight(56), pick(sel, sy.Background(c.SurfaceHover), sy.Hover(sy.Background(c.SurfaceHover))))
						row.Children(func() {
							body := ui.Row().Key("body-"+rowKey).Style(svcGrow0, sy.Overflow(sy.ClipX), sy.Align(sy.Center), sy.Gap(g.Group)).Role(ui.RoleButton).Focusable().Label(tr("common.params") + " · " + bodyLbl).OnClick(s.act(func() { s.openServiceParamsDrawerForPreset(p) }))
							av, tw, mh, tFg := e.modelAvailable, pick(e.modelAvailable, 700, 400), s.modelIconHint(p.Model), pick(e.modelAvailable, c.FgPrimary, c.FgTertiary)
							natW := uiC.ShapeText(title, sy.Of(sy.FontSize(ty.Body), sy.FontWeight(sy.Weight(tw))), 0).Width
							var titleEl, presetEl, tailEl ui.Element
							tc, tailJoined := pick(av && e.siblingRunning, c.Success.Fg, c.FgSecondary), strings.Join(appendNonEmpty(nil, pick(!av, trim(p.Engine), pick(e.siblingRunning, tr("services.recent.sibling_running"), pick(!e.memBlocked && p.Port > 0, svcFmt(":%d", p.Port), pick(!e.memBlocked && !compact, tr("services.recent.port_auto"), "")))), pick(compact, ago, "")), " · ")
							tailText, tMin, rk := pick(tailJoined != "", "· "+tailJoined, ""), sy.MinWidth(min(float32(140), natW+2)), "recent-meta-"+uid
							icoFn := func() {
								if av {
									modelIconBox(mh, t.Control.MD, t.Radius.SM)
								} else {
									svcBox("", func() { modelIconBox(mh, t.Control.MD, t.Radius.SM) }, svcNoShr, sy.Opacity(0.55))
								}
							}
							topB := svcDo(func() { titleEl = truncTextMiddleNoFocus(title, ty.Body, tw, tFg, false).Style(tMin, svcMax100) }, svcFn(av, func() { s.enginePill(p.Engine) }), svcFn(pName != "", func() { presetEl = smBadge(pName, svcSN, badgeOutline) }), func() { svcBadge(p.LANAccess && av, tr("common.lan"), svcSW, badgeSoft) }, func() { svcBadge(!av, tr("services.recent.badge.model_missing"), svcSN, badgeOutline) })
							metaR := func() {
								metaCount := 0
								emitMeta := func(l string, danger bool) {
									callIf(l != "", func() {
										callIf(metaCount > 0, func() { svcTxt("·", ty.Caption, c.FgTertiary) })
										metaCount++
										fg, w := pick(danger, c.Danger.Fg, c.FgSecondary), pick(danger, 700, 400)
										txt := svcTxt(l, ty.Caption, fg, svcTNum, sy.FontWeight(sy.Weight(w)), svcOneLine, svcMax100)
										design.TooltipIfTruncated(txt, l, l, ty.Caption, w >= 600)
									})
								}
								emitMeta(formatContextTokens(defaultServiceContextSize(p.ContextSize)), false)
								callIf(av, func() {
									for _, chip := range s.recentPresetTuningChips(s.serviceParamsEngineFamily(p.Engine), p) {
										emitMeta(chip, false)
									}
									emitMeta(pick(e.memBlocked, trf("services.recent.chip.memory_shortfall", "est", svcFmt("%.1f", e.budget.EstimatedGB), "remaining", svcFmt("%.1f", e.budget.RemainingGB)), pick(e.budget.Known && e.budget.EstimatedGB > 0, trf("services.recent.chip.memory_est", "est", svcFmt("%.1f", e.budget.EstimatedGB)), "")), e.memBlocked)
								})
								callIf(tailText != "", func() { tailEl = truncTextNoFocus(tailText, ty.Caption, 400, tc, true).Style(svcMax100) })
							}
							colFn := svcDo(func() { hWrap(g.Tight, topB).Style(svcMin0) }, func() { hWrap(g.Atomic, metaR).Key(rk).Style(svcMin0, sizeHeightTransition()) })
							body.Children(svcDo(icoFn, func() { vGrow(g.Atomic, colFn) }))
							tips := appendNonEmpty(nil, pick(isElementTextTruncated(titleEl, title, p.Model, ty.Body, tw), p.Model, ""), pick(pName != "" && presetEl.Valid() && presetEl.LayoutBounds().W > 0 && uiC.ShapeText(pName, sy.FontSize(currentTheme().Rem(.86)), 0).Width > presetEl.LayoutBounds().W, pName, ""), pick(tailJoined != "" && tailEl.Valid() && isElementTextTruncated(tailEl, tailText, tailJoined, ty.Caption, 400), tailJoined, ""))
							svcTip(body, strings.Join(tips, "\n"))
							agoF := func() { svcTip(mutedNum(ago).Style(svc1L), fullTS) }
							callIf(!compact && ago != "", func() { svcBox("", agoF, sy.MinWidth(agoW), svcNoShr, sy.Align(sy.End)) })
							svcTipRow(g.Atomic, func() {
								rem, delA := tr(pick(pName != "", "services.recent.action.delete_preset", "services.recent.action.remove")), s.act(func() { s.requestDeleteRecentPreset(p) })
								if !av {
									cardDangerIconButton(remixicon.Trash, rem).Label(rem + " · " + bodyLbl).OnClick(delA)
									return
								}
								cardDangerIconButton(remixicon.X, rem).Label(rem + " · " + bodyLbl).OnClick(delA)
								pLbl, fg := tr("common.params"), pick(sel, c.Accent, c.FgPrimary)
								pSt := cardSquareButtonStyle{iconSize: 14, bg: pick(sel, c.AccentSubtleBg, c.Surface), hoverBg: c.SurfaceHover, pressedBg: c.SurfacePressed, border: pick(sel, c.Accent.Alpha(.38), c.BorderStrong), hoverBorder: c.BorderStrong, pressedBorder: c.BorderStrong, fg: fg, hoverFg: fg}
								pick(e.memBlocked || sel, func() ui.Element { return cardSquareIconButton(remixicon.SlidersHorizontal, pLbl, pSt) }, func() ui.Element { return cardGhostIconButton(remixicon.SlidersHorizontal, pLbl) })().Label(pLbl + " · " + p.Model).OnClick(s.act(func() { s.openServiceParamsDrawerForPreset(p) }))
								lLbl, dis, ic, disB := tr(pick(e.siblingRunning, "services.recent.action.switch_restart", "common.start")), pick(prep, tr("services.recent.disabled.preparing"), pick(e.memBlocked, trf("services.recent.disabled.memory_insufficient", "est", svcFmt("%.1f", e.budget.EstimatedGB), "remaining", svcFmt("%.1f", e.budget.RemainingGB)), pick(s.remoteView() && !s.activeNodeOnline(), tr("services.recent.disabled.node_offline"), pick(!canB, tr("services.recent.disabled.unavailable"), "")))), pick(e.siblingRunning, remixicon.RotateCw, remixicon.Play), !(canB && !prep && av && !e.memBlocked)
								tip, aria := pick(dis == "", lLbl, ""), lLbl+" · "+p.Model
								iconButtonWithTooltip(dis, func() ui.Element { return outlineIconButton(ic, tip).Label(aria).Disabled(disB) }).OnClick(s.act(func() { s.startFromPresetWithRestart(p, pick(e.siblingRunning, e.runningSvc.ServiceID, "")) }))
							}, svcNoShr)
						})
					})
				}
			})
			capBtn(coll, "recent-services-toggle-expand", pick(exp, tr("services.recent.action.collapse"), trf("services.recent.action.expand_more", "count", len(entries)-vis)), c.Sunken, pick(exp, remixicon.ChevronUp, remixicon.ChevronDown), func() { setMap(&s.recentServicesExpanded, s.activeNodeID(), !exp) }, svcWFill, sy.MinHeight(t.Control.SM), sy.Margin(g.Atomic, 0, 0, 0), sy.Padding(in.ControlY, in.NestedX), sy.Radius(design.ConcentricRadius(rowR, in.ControlY)))
		})
	}).Key("recent-services-block")
}
func (s *viewState) refreshDiscovery() {
	callIf(!s.discovering, func() {
		s.engineState, s.discovering = s.service.Engine(), true
		cliKey, ctx := s.discoveryCLI, s.nodeContext()
		go func() {
			if res, e := s.service.Discover(ctx); ctx.Err() == nil {
				retry, done := func() { s.discovering = false; s.refreshDiscovery() }, func() { s.discovery, s.discoveryError, s.discovering, s.discoveryLoaded = res, e, false, true }
				s.updateViewIfActive(func() { svcIf(cliKey != s.discoveryCLI, retry, done) })
			}
		}()
	})
}
func (s *viewState) managedEndpoint(svc inferyard.DiscoveredService, ep inferyard.DiscoveredEndpoint) bool {
	return !ep.AmbiguousListener && slices.ContainsFunc(s.activeManagedServices(), func(st svcES) bool {
		u, ok := serviceLocalURL(st)
		return st.Pid > 0 && svc.PID == st.Pid && ((st.Endpoint != "" && ep.URL == st.Endpoint) || (ok && ep.URL == u))
	})
}
func (s *viewState) externalDiscoveredEntries() (out []discEntry) {
	for _, svc := range s.discovery.Services {
		for _, ep := range svc.Endpoints {
			pushIf(&out, ep.Models != nil && !s.managedEndpoint(svc, ep), discEntry{svc, ep})
		}
	}
	return
}
func (s *viewState) discoveryEmptyMessage() string {
	return tr(pick(!s.discoveryLoaded, "engine.discovery.not_loaded", pick(len(s.activeManagedServices()) > 0, "engine.discovery.none_other_found", "engine.discovery.none_found")))
}
func renderDiscoveredModelsFold(prefix string, pid int64, rawURL string, models []string, sz float32) {
	t, id := design.TokensOf(), svcFmt("%d-%s", pid, rawURL)
	list := func() {
		vStack(t.Space.Rel.Atomic, func() {
			for _, m := range models {
				truncTextMiddle(m, sz, 400, t.Color.FgPrimary, false).Selectable()
			}
		}).Style(svcMin0)
	}
	design.FoldKeyed(prefix+"-fold-"+id, trf("engine.discovery.model_catalog_count", "count", svcFmt("%d", len(models))), pick(len(models) > 8, func() { verticalFadeScroll(prefix+"-"+id, 220, tr("nav.models"), list) }, list))
}
func (s *viewState) discoveryBody(bindable bool) {
	t, st, active := design.TokensOf(), s.engineState, len(s.activeManagedServices()) > 0
	g, c := t.Space.Rel, t.Color
	svcIf(active || st.State == "orphaned", func() {
		heading(tr(pick(active, "engine.service.managed_heading", "engine.service.orphan_heading")), 3)
		svcIf(active, func() { ui.Text(trf("engine.service.state_line", "state", stateLabel(st.State))) }, func() { compactNotice(svcSW, tr("engine.service.orphan_notice")) })
		svcKV(true, tr("common.source"), engineOriginLabel(st.Origin), false)
		svcKV(st.Origin == core.EngineOriginStandalone && st.Model != "", tr("common.model"), displayName(st.Model), false)
		svcKV(st.Origin == core.EngineOriginStandalone, tr("common.context"), formatContextTokens(st.ContextSize), true)
		svcKV(st.Origin != core.EngineOriginStandalone && st.Candidate != "", tr("engine.service.candidate_label"), displayName(st.Candidate), false)
		svcKV(st.Pid > 0, "PID", svcFmt("%d", st.Pid), true)
		svcKV(st.Endpoint != "", tr("common.service_endpoint"), loopbackEndpoint(st.Endpoint), true)
		callIf(active, func() {
			_, okU := validLoopbackURL(st.Endpoint)
			_, canO, _ := engineWebUIInfo(st)
			svcTipRow(g.Tight, func() {
				svcIconBtn(okU, outlineIconButton, remixicon.Copy, "engine.action.copy_endpoint", false, func() { s.copyEngineEndpoint(st.Endpoint) })
				svcIconBtn(canO, outlineIconButton, remixicon.ExternalLink, "common.action.open_web_ui", false, func() { s.openEngineWebUI(st.Endpoint) })
				svcIconBtn(st.LogPath != "", outlineIconButton, remixicon.FileText, "common.action.open_log", false, func() { s.openEngineCardLog(st.LogPath) })
				svcIconBtn(true, dangerIconButton, remixicon.Square, "common.stop", st.State == "stopping" || s.roundWorkActive() || s.busy, s.act(s.stopStandaloneService))
			}, sy.Wrap(true))
		})
	}, func() { ui.Text(tr("engine.service.none_managed")).Style(sy.TextColor(c.FgSecondary)) })
	svcRev("disc-body-err", s.discoveryError != nil, func() { errorView(s.discoveryError) })
	entries, emptyMsg, ch, rl, rfA := s.externalDiscoveredEntries(), s.discoveryEmptyMessage(), sy.MinHeight(captionLineHeight()*2), tr("engine.discovery.refresh"), s.act(s.refreshDiscovery)
	eMsg := svcFn(len(entries) == 0 && s.discoveryError == nil && !s.discovering, func() { ui.Text(emptyMsg).Style(sy.TextColor(c.FgSecondary)) })
	svcCol("disc-body-content", g.Tight, func() {
		svcTipRow(g.Tight, svcDo(func() { svcBox("disc-body-empty-slot", eMsg, svcGrow0, ch) }, func() { refreshIconButton(rl, s.discovering).Disabled(s.discovering || s.busy).OnClick(rfA) }), svcWFill)
		collapseReveal("disc-body-entries", len(entries) > 0, g.Tight, func() {
			design.FoldKeyed("disc-compatible-fold", tr("engine.discovery.compatible_fold"), func() {
				for _, entry := range entries {
					svc, ep := entry.s, entry.e
					hl, bDis := pick(ep.Health == nil, tr("engine.discovery.health_missing"), trf("engine.discovery.health_value", "status", derefOr(ep.Health))), s.busy || s.discovering || !s.bindingPhase()
					ui.Column().Key(svcFmt("service-%d-%s", svc.PID, ep.URL)).Style(sy.Gap(g.Tight)).Children(func() {
						heading(displayName(svc.ProcessName), 3)
						ui.Textf("PID %d · %s", svc.PID, ep.URL).Style(svcTNum)
						ui.Text(hl)
						callIf(ep.AmbiguousListener, func() { warningBanner(tr("engine.discovery.ambiguous_listener")) })
						callIf(ep.Reason != nil, func() { ui.Text(human(*ep.Reason)) })
						renderDiscoveredModelsFold("compat-models", svc.PID, ep.URL, ep.Models, t.Type.Body)
						svcLblBtn(bindable, button, "engine.discovery.bind", bDis, s.act(func() { s.bindDiscovered(svc.PID, ep.URL) }))
					})
				}
			})
		})
	}, sizeHeightTransition())
}
func (s *viewState) discoveredServicesSection() {
	t, entries := design.TokensOf(), s.externalDiscoveredEntries()
	g, in, c, ty, ch := t.Space.Rel, t.Space.Inset, t.Color, t.Type, sy.MinHeight(captionLineHeight()*2)
	svcRev("discovered-svc-err", s.discoveryError != nil, func() { errorView(s.discoveryError) })
	collapseReveal("discovered-svc-list", len(entries) > 0, g.Group, func() {
		cardColumn(g.Group, func() {
			for _, entry := range entries {
				svc, ep, name, id := entry.s, entry.e, displayName(entry.s.ProcessName), svcFmt("%d-%s", entry.s.PID, entry.e.URL)
				vu, hasU := validLoopbackURL(ep.URL)
				bg, badgeTxt, fm, tid := pick(s.serviceUsage.open && hasU && normalizeOpenAIBaseURL(vu) == s.serviceUsage.baseURL, c.Sunken, sy.Transparent), tr("services.discovered.external_badge")+" · "+trf("common.models_count", "count", len(ep.Models)), trim(orDefault(ep.Models, nil)), chatDiscoveredTargetID(ep.URL)
				hdr := svcDo(func() { truncTextMiddle(name, ty.Section, 700, c.FgPrimary, false).Style(svcMax100) }, func() { svcTipCap(badgeTxt, ty.Caption, c.FgTertiary, svcTNum, svcMax100) })
				info, mFold := svcDo(func() { hWrapCenter(g.Tight, hdr).Style(svcMin0) }, func() { captionNum(svcFmt("PID %d · %s", svc.PID, ep.URL)).Style(svcMin0) }), func() { renderDiscoveredModelsFold("disc-models", svc.PID, ep.URL, ep.Models, ty.Caption) }
				acts := func() {
					cL, cA, cD, cFn := tr("chat.nav.label"), tr("services.card.action.chat")+" · "+name, s.busy || s.chatTargetSwitchBlocked(tid), s.act(func() { s.openChatForTargetID(tid) })
					callIf(hasU && fm != "", func() {
						tactileLabeledButton(labeledActionSecondary, remixicon.MessageSquare, cL).Label(cA).Disabled(cD).OnClick(cFn)
					})
					callIf(hasU, func() {
						outlineIconButton(remixicon.Copy, tr("common.copy_url")).OnClick(func() { s.copyEngineEndpoint(vu) })
						tactileLabeledButton(labeledActionSecondary, remixicon.Code, tr("common.usage_examples")).OnClick(s.act(func() { s.openExternalServiceUsageDrawer(vu, cmp.Or(fm, name), name) }))
					})
					tactileLabeledButton(labeledActionSecondary, remixicon.Gauge, tr("services.discovered.benchmark")).Disabled(s.probingReuse || s.busy).OnClick(s.act(func() { s.startBenchmarkForDiscoveredService(svc, ep) }))
				}
				vStack(g.Tight, func() {
					svcW(g.Tight, func() { engineIconBox(name, t.Control.MD, t.Radius.Inset) }, func() { ui.Column().Style(svcG1, sy.MinWidth(180), sy.Gap(g.Atomic)).Children(info) }, func() { svcTipRow(g.Tight, acts, sy.Wrap(true)) })
					svcRev("disc-ambig-"+id, ep.AmbiguousListener, func() { warningBanner(tr("engine.discovery.ambiguous_listener")) })
					callIf(len(ep.Models) > 0, func() { svcBox("disc-models-wrap-"+id, mFold, svcFill0, siblingPositionTransition()) })
				}).Key("disc-svc-"+id).Style(sy.Padding(in.NestedY, in.NestedX), sy.Radius(t.Radius.Inset), sy.Background(bg))
			}
		}).Key("discovered-svc-group")
	})
	emFn := svcFn(!s.discovering, func() { secondaryCaption(s.discoveryEmptyMessage()) })
	svcRev("discovered-svc-empty", len(entries) == 0 && s.discoveryError == nil, func() { svcBox("discovered-svc-empty-slot", emFn, svcFill0, ch, sizeHeightTransition()) })
}
