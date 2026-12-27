package pages

import (
	"cmp"
	"net/url"
	"strings"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

func catalogFitReasonText(f mdlCatFit) string {
	k, b, key := mdlFitReasonKind[f.ReasonCode], mdlPosInt64(f.ReasonBytes), "models.catalog.reason."+f.ReasonCode
	if k == 2 || k == 3 {
		return trf(key, "val", pick(k == 2, f.ReasonText, pick(b > 0, catalogHumanSize(b), "")))
	}
	return pick(k == 0, func() string { return mdlFitLbl(f.Level) }, func() string { return tr(pick(k == 4, "services.params.memory.over_budget", key)) })()
}

func catalogLiveLaunchStatusBadgeSpec(status core.LiveLaunchabilityStatus, installed bool) (string, design.StateKind) {
	if installed {
		return liveLaunchStatusBadgeSpec(status)
	}
	switch status {
	case core.LiveLaunchRunnableNow:
		return tr("models.catalog.live_status.download_runnable_now"), design.StateSuccess
	case core.LiveLaunchRunnableAfterStop:
		return tr("models.catalog.live_status.download_runnable_after_stop"), design.StateWarning
	case core.LiveLaunchExceedsLiveFree:
		return tr("models.catalog.live_status.download_exceeds_live_free"), design.StateWarning
	case core.LiveLaunchExceedsHardwareBudget:
		return tr("models.catalog.live_status.download_exceeds_hardware_budget"), design.StateDanger
	default:
		return liveLaunchStatusBadgeSpec(status)
	}
}

func catalogBudgetExplanation(assess core.DualLayerMemoryAssessment) string {
	if assess.Hardware.CapGB > 0 && assess.Budget.TotalGB > assess.Hardware.CapGB+0.5 {
		return trf("models.catalog.budget_explain", "total", mdlFmt("%.1f", assess.Budget.TotalGB), "cap", mdlFmt("%.1f", assess.Hardware.CapGB))
	}
	return ""
}

func catalogJoinTip(parts ...string) string {
	kept := retainSlice(parts, func(p string) bool { return strings.TrimSpace(p) != "" })
	return strings.Join(kept, " · ")
}

func catalogMemoryBarSpec(fit mdlCatFit, assess core.DualLayerMemoryAssessment) (hasMem bool, memText, tipText string, fill float32, kind design.StateKind, hwCaption, hwTip string) {
	memOverCap := fit.MemUsedBytes > 0 && fit.MemCapBytes > 0 && fit.MemUsedBytes > fit.MemCapBytes
	useLive := assess.Live.Known && (fit.Level != catalog.FitIncompatible || memOverCap)
	budgetNote := catalogBudgetExplanation(assess)
	if useLive {
		estGB := cmp.Or(assess.Live.EstimatedGB, float64(fit.MemUsedBytes)/float64(1<<30))
		if assess.Live.Status == core.LiveLaunchExceedsHardwareBudget {
			capGB := cmp.Or(assess.Hardware.CapGB, float64(fit.MemCapBytes)/float64(1<<30))
			if assess.Hardware.Known && assess.Hardware.CapGB > 0 {
				hwCaption = trf("models.catalog.hw_cap_caption", "cap", mdlFmt("%.1f", assess.Hardware.CapGB), "fit", hardwareFitLabel(assess.Hardware.Status))
				hwTip = catalogJoinTip(hwCaption, budgetNote)
			}
			if estGB > 0 && capGB > 0 {
				hasMem = true
				memText = trf("models.catalog.mem_bar_hw_exceed", "used", mdlFmt("%.1f", estGB), "cap", mdlFmt("%.1f", capGB))
				tipText = catalogJoinTip(memText, budgetNote)
				fill = 1
				kind = mdlSD
			}
			return
		}
		_, kind = liveLaunchStatusBadgeSpec(assess.Live.Status)
		freeGB := max(0.0, assess.Live.LiveFreeGB)
		if estGB > 0 {
			hasMem = true
			key := pick(assess.Live.Status == core.LiveLaunchRunnableNow, "models.catalog.mem_bar_live", "models.catalog.mem_bar_live_short")
			memText = trf(key, "used", mdlFmt("%.1f", estGB), "free", mdlFmt("%.1f", freeGB))
			if freeGB <= 0 {
				fill = 1
			} else {
				fill = min(max(float32(estGB/freeGB), 0.04), 1)
			}
		}
		if assess.Hardware.Known && assess.Hardware.CapGB > 0 {
			hwCaption = trf("models.catalog.hw_cap_caption", "cap", mdlFmt("%.1f", assess.Hardware.CapGB), "fit", hardwareFitLabel(assess.Hardware.Status))
			hwTip = catalogJoinTip(hwCaption, budgetNote)
		}
		tipText = catalogJoinTip(memText, hwCaption, budgetNote)
		return
	}
	kind = pick(fit.Level == catalog.FitIncompatible, mdlSD, mdlFitKind[fit.Level])
	if fit.MemUsedBytes > 0 && fit.MemCapBytes > 0 {
		hasMem = true
		memText = trf("models.catalog.mem_bar", "used", mdlFmt("%.1f", float64(fit.MemUsedBytes)/float64(1<<30)), "cap", mdlFmt("%.1f", float64(fit.MemCapBytes)/float64(1<<30)))
		fill = min(max(float32(fit.MemRatio), 0.04), 1)
	}
	tipText = catalogJoinTip(memText, budgetNote)
	return
}

func renderCatalogMemoryBar(fit mdlCatFit, assess core.DualLayerMemoryAssessment) {
	slotH := max(float32(16), shellLabelLineHeight())
	hasMem, mem, tip, fill, kind, _, _ := catalogMemoryBarSpec(fit, assess)
	if !hasMem {
		ui.Box().Style(mdlFill, sy.MinHeight(slotH))
		return
	}
	t := design.TokensOf()
	fill = max(fill, 0.06)
	col, rad, hF, bg := mdlStateCol(kind), sy.Radius(t.Radius.Full), sy.Height(sy.Fill), sy.Background(t.Color.BorderSubtle)
	bar := mdlDo(func() { ui.Box().Style(sy.Grow(fill), hF, rad, sy.Background(col)) }, mdlFn(1-fill > 0.005, func() { ui.Box().Style(sy.Grow(1-fill), hF) }))
	trk := func() {
		ui.Row().Style(mdlGrow1, sy.MinWidth(32), sy.Height(t.Space.Rel.Atomic), rad, bg).Children(bar)
	}
	mdlTip(mdlMinRow(slotH, t.Space.Rel.Tight, mdlDo(trk, func() { mdlDetailNum(mem) })), tip)
}

func renderCatalogCardFitBar(fit mdlCatFit, assess core.DualLayerMemoryAssessment, installed bool, extra func()) {
	t := design.TokensOf()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	fitLbl, fitKind := mdlFitLbl(fit.Level), mdlFitKind[fit.Level]
	memOverCap := fit.MemUsedBytes > 0 && fit.MemCapBytes > 0 && fit.MemUsedBytes > fit.MemCapBytes
	if fit.Level == catalog.FitIncompatible {
		fitKind = mdlSD
		if !memOverCap && fit.ReasonCode != "" {
			fitLbl = catalogFitReasonText(fit)
		}
	}
	if assess.Live.Known && (fit.Level != catalog.FitIncompatible || memOverCap) {
		fitLbl, fitKind = catalogLiveLaunchStatusBadgeSpec(assess.Live.Status, installed)
	}
	fitFg := design.StateScale(fitKind).Fg
	hasMem, mem, tip, fill, barKind, hwCap, hwTip := catalogMemoryBarSpec(fit, assess)
	if !hasMem {
		barKind = fitKind
	}
	hwSlotH := shellLabelLineHeight()
	vStack(g.Atomic, func() {
		fillRow(g.Tight, func() {
			hCenter(g.Atomic, func() {
				mdlT(fitLbl, ty.Caption, 500, fitFg, false, false, mdlNoShr)
				mdlWhen(extra != nil, extra)
			}).Style(growMin0)
			mdlWhen(mem != "", func() { mdlTxt(mem, ty.Caption, 400, c.FgTertiary, mdlTnum, noShrink, mdlOneLn) })
		}).Style(sy.MinHeight(captionLineHeight()))
		if hasMem {
			col, rad, hF, bg := mdlStateCol(barKind), sy.Radius(t.Radius.Full), sy.Height(sy.Fill), sy.Background(t.Color.BorderSubtle)
			bar := mdlDo(func() { ui.Box().Style(sy.Grow(fill), hF, rad, sy.Background(col)) }, mdlFn(1-fill > 0.005, func() { ui.Box().Style(sy.Grow(1-fill), hF) }))
			mdlTip(ui.Row().Style(mdlFill, sy.Height(4), rad, bg).Children(bar), tip)
		} else {
			ui.Box().Style(mdlFill, sy.Height(4))
		}
		if hwCap != "" {
			hwEl := mdlTxt(hwCap, ty.ShellLabel, 400, c.FgTertiary, mdlTnum, mdlMin0, sy.Shrink(1), mdlOneLn).TruncateMiddle()
			if hwTip != hwCap {
				mdlTip(hwEl, hwTip)
			} else {
				mdlIfTip(hwEl, hwCap, ty.ShellLabel)
			}
		} else {
			ui.Box().Style(mdlFill, sy.MinHeight(hwSlotH))
		}
	})
}

func (plan catalogLaunch) canLaunch() bool {
	return plan.installed && plan.ready && plan.fit.Level != "incompatible"
}

func (s *viewState) catalogLaunchFor(fam mdlCatFam, v mdlCatVar) catalogLaunch {
	return s.cachedCatalogLaunchFor(fam, v, func() catalogLaunch {
		return s.computeCatalogLaunchFor(fam, v)
	})
}

func (s *viewState) computeCatalogLaunchFor(fam mdlCatFam, v mdlCatVar) catalogLaunch {
	mdlWhen(!v.Evidence.UsableForRecommendation(), func() { v = v.ForRun(v.Engine, v.Fit.Backend, v.RecommendedContext) })
	entry, opt, reg := core.CatalogEntryFromVariant(fam, v, "en"), starterOptionFromVariant(v, "en"), s.activeRegistry()
	m, installed := mdlModel{}, false
	if isPolystrataCatalogEntry(entry) && !s.remoteView() {
		m, installed = s.matchPolystrataStarterModel(reg, opt, true)
	} else {
		eURL, f, mu := pick(isPolystrataCatalogEntry(entry), remoteCatalogModelRequest(entry, s.nodes.remoteModelSource).SourceURL, entry.URL), entry.Format, entry.MirrorURL
		if found, ok := mdlFind(reg.Models, func(x mdlModel) bool {
			return x.Available && x.Format == f && x.SourceURL != "" && (x.SourceURL == eURL || x.SourceURL == mu)
		}); ok {
			m, installed = found, true
		} else if u, err := url.Parse(eURL); err == nil {
			m, installed = pick(f == "directory", matchDirectoryStarterByRepo, matchSingleFileStarterByBase)(reg, u)
		}
	}
	mdlWhen(!installed, func() { m = core.CatalogVariantModel(fam, v) })
	engines := s.catalogFilterEngines(&modelCatalogUIState{
		engineFilter: opt.Engine,
		engineName:   pick(s.catalogEngineFilterActive() && s.modelCatalog.engineFilter == opt.Engine, s.modelCatalog.engineName, ""),
	})
	mdlWhen(installed && !s.catalogEngineFilterActive(), func() {
		cand, ok := s.findEngineAsset(s.selectedModelEngine(m, s.standaloneEngineOptionsFor(m, s.modelEngineEvidence(m).AtContext(s.starterContext(opt, m)))))
		mdlWhen(ok, func() { engines = []mdlEng{s.engineAssetForCompat(cand)} })
	})
	eng, ok := catalogVariantEngine(m, opt.Engine, opt.Backend, engines, s.activeTargetIsDarwin())
	ready := ok && eng.Name != "" && s.isStandaloneEngineUsable(eng)
	checking := ok && eng.Name != "" && !ready && !s.remoteView() && s.isEngineChecking(eng.Name)
	mdlWhen(!ok, func() { eng = mdlEng{Family: opt.Engine} })
	mdlWhen(ready || checking, func() { v = catalogVariantForEngine(v, eng); opt = starterOptionFromVariant(v, "en") })
	opt.RecommendedContext = s.starterContext(opt, m)
	mdlWhen(v.RecommendedContext != opt.RecommendedContext && (v.RecommendedContext > 0 || v.Evidence != nil), func() { v = v.ForRun(v.Engine, v.Fit.Backend, opt.RecommendedContext) })
	plan := catalogLaunch{variant: v, model: m, engine: eng, opt: opt, installed: installed, ready: ready, checking: checking, fit: v.Fit, missingSource: !installed && s.remoteView() && remoteCatalogModelRequest(entry, s.nodes.remoteModelSource).SourceURL == ""}
	mdlWhen(installed && ready, func() {
		rec, pv := s.modelEngineEvidence(m).AtContext(opt.RecommendedContext).RecommendationRecord(eng), &plan.variant
		plan.localSpeed = rec.TokensPerSecond
		mdlWhen(rec.Measurement != nil, func() { pv.Evidence, pv.ReferenceOnly, pv.CurationTier = rec.Measurement, false, "verified" })
	})
	var liveBudget core.ServiceMemoryBudget
	engFam := cmp.Or(eng.Family, opt.Engine)
	kvFactor := core.ExtraArgsKVFactor(engFam, opt.RecommendedArgs)
	assessModel := m
	if mdlPosInt64(assessModel.EffectiveMemoryBytes()) == 0 && v.DownloadBytes > 0 {
		sz := v.DownloadBytes
		assessModel.SizeBytes = &sz
	}
	if mdlTrim(assessModel.SourceURL) == "" {
		assessModel.SourceURL = cmp.Or(v.URL, v.MirrorURL)
	}
	if !installed && v.ID != "" {
		assessModel.Name = v.ID
	}
	estGB := core.EstimateCatalogVariantLaunchGB(assessModel, v, engFam, opt.RecommendedContext, kvFactor)
	baseFit := v.HardwareFitForInstalled(installed)
	if v.Fit.Backend != "" {
		baseFit.Backend = v.Fit.Backend
	}
	isHybridEntry := baseFit.Level == catalog.FitHybrid || isPolystrataCatalogEntry(entry)
	useHostPool := isHybridEntry || opt.Backend == "cpu" || !baseFit.UsesVRAMBudget()
	if !installed && isHybridEntry {
		liveBudget = s.memorySummaryForPool(s.localHardwareMemoryBudget(true))
	} else {
		mem := m.EffectiveMemoryBytes()
		mdlWhen(mdlPosInt64(mem) == 0, func() { mem = &v.DownloadBytes })
		liveBudget, _, _ = s.modelMemoryBudget(mem, pick(installed, m.Name, ""), cmp.Or(eng.Name, engFam), opt.RecommendedContext, pick(opt.Backend == "cpu", mdlPtr(0), (*int)(nil)), kvFactor)
	}
	if estGB <= 0 {
		estGB = liveBudget.EstimatedGB
	}
	if liveBudget.Known && estGB > 0 {
		liveBudget.EstimatedGB = estGB
		liveBudget.Enough = estGB <= liveBudget.RemainingGB+1e-6
	}
	plan.liveBudget = liveBudget
	hwPool := s.localHardwareMemoryBudget(useHostPool)
	steadyCapGB, steadyKnown := hwPool.CapGB, hwPool.Known
	if !steadyKnown && baseFit.MemCapBytes > 0 {
		steadyCapGB, steadyKnown = roundUIMemoryGB(float64(baseFit.MemCapBytes)/uiBytesPerGiB), true
	}
	if steadyKnown && baseFit.UsesVRAMBudget() && baseFit.MemCapBytes > 0 {
		vCap := roundUIMemoryGB(float64(baseFit.MemCapBytes) / uiBytesPerGiB)
		if hwPool.TotalGB > vCap {
			steadyCapGB = min(steadyCapGB, vCap)
		}
	}
	plan.fit = catalog.WithLaunchBudget(baseFit, estGB, steadyCapGB, steadyKnown)
	gpuPtr := pick(opt.Backend == "cpu", mdlPtr(0), (*int)(nil))
	exclID := pick(installed && eng.Name != "", core.ServiceIDFor(m.Name, eng.Name), "")
	assess := s.assessDualLayerMemoryFor(assessModel, cmp.Or(eng.Name, engFam), opt.RecommendedContext, gpuPtr, opt.RecommendedArgs, exclID)
	if estGB > 0 && liveBudget.Known {
		assess.Hardware.EstimatedGB = estGB
		assess.Live.EstimatedGB = estGB
		if steadyKnown && steadyCapGB > 0 {
			assess.Hardware.Known = true
			assess.Hardware.CapGB = steadyCapGB
			assess.Hardware.Fits = estGB <= steadyCapGB+1e-6
			switch {
			case !assess.Hardware.Fits:
				assess.Hardware.Status = core.HardwareFitExceeds
			case estGB/steadyCapGB >= 0.85:
				assess.Hardware.Status = core.HardwareFitTight
			case steadyCapGB >= estGB*1.35:
				assess.Hardware.Status = core.HardwareFitOptimal
			default:
				assess.Hardware.Status = core.HardwareFitFits
			}
		}
		assess.Live.Known = true
		assess.Live.LiveFreeGB = liveBudget.RemainingGB
		assess.Live.AvailableAfterStopGB = liveBudget.AvailableGB
		assess.Live.ManagedUsedGB = liveBudget.UsedGB
		assess.Live.ShortfallNowGB = roundUIMemoryGB(max(0.0, estGB-liveBudget.RemainingGB))
		assess.Live.ShortfallAfterStopGB = roundUIMemoryGB(max(0.0, estGB-liveBudget.AvailableGB))
		switch {
		case assess.Hardware.Known && !assess.Hardware.Fits:
			assess.Live.Status, assess.Live.RunnableNow, assess.Live.RunnableAfterStop = core.LiveLaunchExceedsHardwareBudget, false, false
		case plan.fit.Level == catalog.FitIncompatible:
			assess.Live.Known = false
			assess.Live.Status, assess.Live.RunnableNow, assess.Live.RunnableAfterStop = core.LiveLaunchUnknown, false, false
		case estGB <= liveBudget.RemainingGB+1e-6:
			assess.Live.Status, assess.Live.RunnableNow, assess.Live.RunnableAfterStop = core.LiveLaunchRunnableNow, true, true
		case estGB <= liveBudget.AvailableGB+1e-6 && len(assess.Live.ReclaimableServiceIDs) > 0 && assess.Live.ReclaimableGB > 0:
			assess.Live.Status, assess.Live.RunnableNow, assess.Live.RunnableAfterStop = core.LiveLaunchRunnableAfterStop, false, true
		default:
			assess.Live.Status, assess.Live.RunnableNow, assess.Live.RunnableAfterStop = core.LiveLaunchExceedsLiveFree, false, false
		}
		assess.Budget = liveBudget
	}
	plan.assess = assess
	return plan
}
