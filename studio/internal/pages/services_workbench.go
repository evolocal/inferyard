package pages

import (
	"cmp"
	"math"
	"slices"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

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
		if prefName := s.defaultServiceEngineForModel(m.Name); prefName != "" {
			if matched, ok := findOne(engines, func(e core.EngineAsset) bool { return e.Name == prefName && s.compatibleStandaloneEngine(m, e) }); ok {
				bestEng = matched
			}
		}
		if bestEng.Name == "" {
			for _, e := range engines {
				if s.compatibleStandaloneEngine(m, e) {
					bestEng = e
					break
				}
			}
		}
		if bestEng.Name == "" {
			continue
		}
		ctxSize := defaultServiceContextSize(s.recommendedStandaloneContextFor(m, bestEng.Name))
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
	anyLAN := slices.ContainsFunc(s.activeManagedServices(), func(st core.EngineState) bool { return st.LANAccess })

	cardColumn(g.Group, func() {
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
	}).Key("services-live-memory-card").Role(ui.RoleGroup).Label(tr("services.memory_card.title"))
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
			ui.Column().Key("services-empty-preselected").Style(
				svcFill0, sy.Gap(g.Tight), sy.Padding(in.NestedX, in.Surface),
				sy.Radius(t.Radius.Control),
				sy.Background(pick(canDirectRun, c.AccentSubtleBg, c.Sunken)),
				border1(pick(canDirectRun, c.Accent.Alpha(0.28), c.BorderSubtle)),
			).Children(func() {
				hRow(g.Tight, func() {
					shellTxt(tr("services.empty.preselected_label"), c.FgTertiary, sy.FontWeight(600), svcOneLine)
					ui.Spacer()
					callIf(sizeStr != "", func() { capTxt(sizeStr, c.FgSecondary, svcTNum, svcNoShr) })
				}).Style(svcFill0)
				hCenter(g.Tight, func() {
					modelIconBox(resolveRichModelBrandIconHint(s.modelIconHint(title), formatModelBrandArch(m.Architecture), title), t.Control.SM, t.Radius.SM)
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
			callIf(rt.IsRemote && !sel.Found, func() {
				leadingIconButton(design.ButtonSecondary, remixicon.Plus, tr("common.action.start_model")).
					Disabled(!rt.Online || s.busy).
					OnClick(s.act(s.openServiceParamsDrawerForNew))
			})
			callIf(!rt.IsRemote && !sel.Found && s.canStartManagedEngine(), func() {
				secondaryActionButton(tr("common.action.start_service"), s.actionBusy("start-engine")).
					Disabled(s.busy).
					OnClick(s.act(s.startManagedEngine))
			})
			if !sel.Found && !rt.IsRemote {
				primaryButton(tr("overview.action.view_recommendations")).OnClick(nav("overview"))
				sizedIconLabelButton(design.ButtonSecondary, design.SizeMD, buttonIconLeading, remixicon.FolderPlus, tr("models.action.add_model_dir")).Disabled(s.busy).OnClick(s.act(s.openLocalModelDirModal))
			} else {
				svcLblBtn(true, button, "overview.action.view_recommendations", false, nav("overview"))
				svcLblBtn(true, button, "common.action.open_models", false, s.act(func() { s.browseInstalledModels("all", "") }))
			}
		}).Style(svcFill0)
	}).Key("services-empty-hero-card").Role(ui.RoleGroup).Label(tr("services.empty.hero_title"))
}

func (s *viewState) renderServicesEmptyQuickStartCard(rt core.NodeRuntimeSlice) {
	t := design.TokensOf()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	cands := s.servicesQuickStartModels(4)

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
		btnM := design.TactileButtonMetricsFor(design.SizeSM)
		btnTxtStyle := sy.Of(sy.FontSize(btnM.LabelSize), sy.FontWeight(600))
		startLbl, paramsLbl := tr("common.start"), tr("common.params")
		actionMinW := float32(math.Ceil(float64(max(
			ui.Current().ShapeText(startLbl, btnTxtStyle, 0).Width+btnM.IconSize+btnM.IconGap+btnM.IconPaddingX+btnM.PaddingX,
			ui.Current().ShapeText(paramsLbl, btnTxtStyle, 0).Width+btnM.PaddingX*2,
		) + btnM.Border*2)))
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
				metaTxt := strings.Join(metaParts, " · ")
				canRun := (!assess.Live.Known || assess.Live.RunnableNow) && !s.busy && rt.Online
				cardInsetWell(ui.Row().Key("services-quickstart-row-"+m.Name).Style(svcFill0, sy.Align(sy.Center), sy.Gap(g.Tight), sy.Padding(in.NestedY, in.NestedX))).Children(func() {
					modelIconBox(resolveRichModelBrandIconHint(s.modelIconHint(title), formatModelBrandArch(m.Architecture), title), t.Control.SM, t.Radius.SM)
					rowOf(g.Tight, func() {
						ui.Column().Style(sy.Grow(1), sy.Basis(0), sy.MinWidth(140), svcMax100, sy.Gap(g.Atomic)).Children(func() {
							truncTextMiddle(title, ty.Body, 600, c.FgPrimary, false).Style(svcMax100)
							tipTrunc(capTxt(metaTxt, c.FgSecondary, svcTNum, svcOneLine, svcMax100), metaTxt, ty.Caption, false)
						})
						hWrapCenter(g.Tight, func() {
							inlineBadge(badgeLbl, badgeKind, badgeOptions{Size: design.SizeSM, Style: badgeDot}).Style(sy.MinHeight(btnM.Height))
							if canRun {
								sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconLeading, remixicon.Play, startLbl).
									Key("services-quickstart-run-"+m.Name).
									Label(startLbl+" · "+title).
									Style(svcNoShr, sy.MinWidth(actionMinW), sy.AlignSelf(sy.Center)).
									OnClick(s.act(func() { s.launchModelWithBudgetFallback(m, eng.Name) }))
							} else {
								sizedButton(design.ButtonOutline, design.SizeSM, paramsLbl).
									Key("services-quickstart-params-"+m.Name).
									Label(paramsLbl+" · "+title).
									Style(svcNoShr, sy.MinWidth(actionMinW), sy.AlignSelf(sy.Center)).
									Disabled(s.busy || !rt.Online).
									OnClick(s.act(func() { s.openServiceParamsDrawerForModelEngine(m, eng.Name) }))
							}
						}).Style(svcMax100, sy.AlignSelf(sy.Center))
					}, svcGrow0, sy.Wrap(true))
				})
			}
		}).Key("services-quickstart-list")
	}).Key("services-empty-quickstart-card")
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
	memRefFn := s.drawerMemoryRefreshAction()
	memRf := svcFn(memRefFn != nil, func() {
		refreshIconButton(tr("services.params.memory.refresh"), false).Key("services-memory-refresh").OnClick(s.act(memRefFn))
	})
	sec := func(gap float32, tk string, trl, body func()) {
		workbenchSection(gap, tr(tk), trl, body)
	}
	renderTopChrome := func() {
		collapseReveal("services-remote-offline-"+rt.NodeID, rt.IsRemote && !rt.Online, 0, func() { s.libraryRemoteOfflineStrip(s.runtimeNodeSnapshot(rt)) })
		kpiStrip([]kpiStripItem{{Icon: remixicon.Server, Label: tr("services.kpi.active"), Value: svcFmt("%d", len(act)), Sub: sub, DotKind: dot, ShowDot: true}, uI, aI})
		s.renderExitedServiceCard()
	}

	isEmpty := len(rt.Services) == 0 && len(prep) == 0 && !fail
	if isEmpty {
		centeredCanvas(layoutMaxWorkbench, func() {
			vStack(g.Section, func() {
				renderTopChrome()
				layoutWorkbenchRatio(layoutMaxWorkbench, layoutBreakFocusedDual, 1, 1,
					func() {
						sec(g.Group, "services.section.managed", nil, func() {
							vStack(g.Group, func() {
								s.renderServicesEmptyHeroCard(rt)
								collapseReveal("services-empty-recent-section", s.hasVisibleRecentServices(), g.Group, s.renderRecentServicesBlock)
							})
						})
					},
					func() {
						vStack(g.Group, func() {
							sec(g.Group, "services.memory_card.title", memRf, func() { s.renderServicesLiveMemoryCard(rt) })
							s.renderServicesEmptyQuickStartCard(rt)
						})
					},
				)
				callIf(!rt.IsRemote && len(s.discovery.Services) > 0, func() { sec(g.Group, "services.section.discovered", rf, s.discoveredServicesSection) })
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
						callIf(!rt.IsRemote && len(s.discovery.Services) > 0, func() { sec(g.Group, "services.section.discovered", rf, s.discoveredServicesSection) })
					})
				},
				func() {
					vStack(g.Section, func() {
						sec(g.Group, "services.memory_card.title", memRf, func() { s.renderServicesLiveMemoryCard(rt) })
						collapseReveal("services-recent-section", s.hasVisibleRecentServices(), g.Group, s.renderRecentServicesBlock)
					})
				},
			)
		})
	})
}
