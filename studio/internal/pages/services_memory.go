package pages

import (
	"bytes"
	"cmp"
	"time"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const catalogMemoryRefreshInterval = 2 * time.Second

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
		u, _, _ := core.ServiceMemoryUsage(st)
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
	engFam := ""
	if ea, okE := s.findEngineAsset(eng); okE {
		engFam = s.engineCatalogFamilyFor(ea, false)
	} else if trim(eng) != "" {
		engFam = s.serviceParamsEngineFamily(eng)
	}
	if hasM {
		if derefOr(m.EffectiveMemoryBytes()) == 0 && derefOr(mb) > 0 {
			m.SizeBytes = mb
		}
		w, k, est, estK = core.EstimateModelAssetMemory(m, engFam, ctx, kv)
	} else if derefOr(mb) > 0 {
		w, k, est, estK = core.EstimateModelAssetMemory(core.ModelAsset{Name: model, SizeBytes: mb}, engFam, ctx, kv)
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
func (s *viewState) refreshCatalogMemorySnapshotThrottled() {
	if s.remoteView() || s.service == nil {
		return
	}
	st := s.ensureModelCatalogUI()
	now := time.Now()
	if !st.memoryRefreshedAt.IsZero() && now.Sub(st.memoryRefreshedAt) < catalogMemoryRefreshInterval {
		return
	}
	st.memoryRefreshedAt = now
	s.refreshDrawerMemorySnapshot()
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
			wpA, rad := sy.Width(sy.Percent(float32(p))), pick(full, float32(1), float32(0))
			callIf(p > 0, func() { svcBox("", nil, wpA, sy.Height(4), sy.Background(bg), sy.Radius(rad)) })
		}
		hdr := svcDo(func() { svcTxt(mt, ty.ShellLabel, c.FgTertiary, svcOneLine, svcG1) }, svcFn(o.OnRefresh != nil, func() { cardGhostIconButton(remixicon.RefreshCw, rl).Style(svcNoShr).OnClick(s.act(o.OnRefresh)) }), func() { badge(lbl, kind, badgeOptions{Size: design.SizeSM, Style: badgeDot}).Style(sy.MinWidth(minW)) })
		barSt, bar := []sy.Attr{svcWFill, sy.Height(4), sy.Radius(1), sy.Overflow(sy.Clip), sy.Background(c.BorderSubtle)}, svcDo(func() { seg(up, c.FgTertiary.Alpha(0.45), false); seg(wp, c.Accent, false) }, func() { seg(pick(hasBD, min(100-up-wp, (kv/b.AvailableGB)*100), r*100), kvC, !hasBD) })
		ui.Column().Key("service-memory-budget-card").Style(svcFill0, sy.Gap(g.Atomic), sy.Padding(in.NestedY, 0), sizeHeightTransition()).Children(svcDo(func() { hRow(g.Atomic, hdr) }, func() { ui.Row().Style(barSt...).Children(bar) }, func() { svcBox("", func() { captionNum(sum) }, svcFill0, ch) }))
		nk := pick(o.HasLowMemoryTier, "services.params.memory.insufficient", pick(b.UsedGB > 0 && o.CanLowerContext, "services.params.memory.insufficient_ctx_stop", pick(b.UsedGB > 0, "services.params.memory.insufficient_stop", pick(o.CanLowerContext, "services.params.memory.insufficient_ctx", "services.params.memory.insufficient_free_ram"))))
		compactNoticeReveal("service-memory-over-budget", !b.Enough, g.Atomic, svcSD, trf(nk, "remaining", svcFmt("%.1f", b.RemainingGB), "est", svcFmt("%.1f", b.EstimatedGB)))
	})
}
func serviceMetricTileWithIcon(sp serviceMetricTileSpec) {
	t := design.TokensOf()
	g, in, c, ty, hd := t.Space.Rel, t.Space.Inset, t.Color, t.Type, hasDigit(sp.Sub)
	vRow := svcDo(svcFn(sp.Icon != nil, func() { centerBox(16, 16, sp.Icon) }), func() { truncTextMiddle(sp.Value, ty.Section, 600, c.FgPrimary, sp.Tabular).Style(svcG1) })
	sRow := svcDo(svcFn(sp.Sub != "", func() { truncTextMiddle(sp.Sub, ty.Caption, 400, c.FgSecondary, hd) }))
	cardInsetWell(ui.Column().Style(svcFill0, sy.Padding(in.NestedX, in.Surface), sy.Gap(g.Atomic))).Style(sy.Radius(sp.Radius)).Children(svcDo(func() { svcTipCap(sp.Label, ty.ShellLabel, c.FgTertiary) }, func() { hRow(g.Atomic, vRow).Style(svcMin0) }, func() { hRow(0, sRow).Style(sy.MinHeight(t.Control.SM)) }))
}
