package pages

import (
	"cmp"
	"slices"
	"strings"
	"time"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/engine"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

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
							body := ui.Row().Key("body-"+rowKey).Style(svcGrow0, sy.Overflow(sy.ClipX), sy.Align(sy.Center), sy.Gap(g.Group)).Role(ui.RoleButton).Focusable().Label(tr("common.params") + " · " + bodyLbl).OnClick(s.act(func() { s.openRecentServiceParamsDrawer(p) }))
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
							topB := svcDo(func() { titleEl = truncTextMiddleNoFocus(title, ty.Body, tw, tFg, false).Style(tMin, svcMax100) }, svcFn(av, func() { hCenter(g.Atomic, func() { s.enginePill(p.Engine); s.renderPresetAgentBadge(p, av) }) }), svcFn(pName != "", func() { presetEl = smBadge(pName, svcSN, badgeOutline) }), func() { svcBadge(p.LANAccess && av, tr("common.lan"), svcSW, badgeSoft) }, func() { svcBadge(!av, tr("services.recent.badge.model_missing"), svcSN, badgeOutline) }, func() { svcBadge(av && s.recentPresetEngineUnavailable(p), tr("services.recent.badge.engine_missing"), svcSW, badgeOutline) })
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
								pick(e.memBlocked || sel, func() ui.Element { return cardSquareIconButton(remixicon.SlidersHorizontal, pLbl, pSt) }, func() ui.Element { return cardGhostIconButton(remixicon.SlidersHorizontal, pLbl) })().Label(pLbl + " · " + p.Model).OnClick(s.act(func() { s.openRecentServiceParamsDrawer(p) }))
								lLbl, dis, ic, disB := tr(pick(e.siblingRunning, "services.recent.action.switch_restart", "common.start")), pick(prep, tr("services.recent.disabled.preparing"), pick(e.memBlocked, trf("services.recent.disabled.memory_insufficient", "est", svcFmt("%.1f", e.budget.EstimatedGB), "remaining", svcFmt("%.1f", e.budget.RemainingGB)), pick(s.remoteView() && !s.activeNodeOnline(), tr("services.recent.disabled.node_offline"), pick(!canB, tr("services.recent.disabled.unavailable"), "")))), pick(e.siblingRunning, remixicon.RotateCw, remixicon.Play), !(canB && !prep && av && !e.memBlocked)
								tip, aria := pick(dis == "", lLbl, ""), lLbl+" · "+p.Model
								iconButtonWithTooltip(dis, func() ui.Element { return outlineIconButton(ic, tip).Label(aria).Disabled(disB) }).OnClick(s.act(func() { s.startFromRecentPreset(p, pick(e.siblingRunning, e.runningSvc.ServiceID, "")) }))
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
		design.ApplyMaterial(ui.Column().Key("discovered-svc-group").Style(svcFill0, sy.Padding(in.ControlCompact), sy.Gap(g.Atomic)), design.MaterialCard).Children(func() {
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
		})
	})
	emFn := svcFn(!s.discovering, func() { secondaryCaption(s.discoveryEmptyMessage()) })
	svcRev("discovered-svc-empty", len(entries) == 0 && s.discoveryError == nil, func() { svcBox("discovered-svc-empty-slot", emFn, svcFill0, ch, sizeHeightTransition()) })
}
