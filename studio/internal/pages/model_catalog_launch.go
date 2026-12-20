package pages

import (
	"cmp"
	"fmt"
	"inferyard/studio/internal/design"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

// Keep the advertised engine, the size preview and the launch preset tied to
// the very same version. Scanned metadata takes precedence over catalog hints.
type catalogLaunch struct {
	variant                    inferyard.ModelCatalogVariant
	localSpeed                 float64
	model                      core.ModelAsset
	engine                     core.EngineAsset
	opt                        starterOption
	installed, ready, checking bool
	missingSource              bool
	fit                        inferyard.ModelCatalogFit
}

func (s *viewState) catalogLaunchFor(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant) catalogLaunch {
	return s.catalogLaunchForWithProj(fam, v, s.hashCatalogProjectionState())
}

func (s *viewState) catalogLaunchForWithProj(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, projHash uint64) catalogLaunch {
	lc := &s.modelsCache.launches
	if lc.entries == nil || lc.projHash != projHash {
		lc.projHash = projHash
		if lc.entries == nil {
			lc.entries = make(map[catalogLaunchCacheKey]catalogLaunch, 96)
		} else {
			clear(lc.entries)
		}
	}
	key := catalogLaunchCacheKey{
		famID: fam.ID, varID: v.ID, engine: v.Engine, backend: string(v.Fit.Backend), ctx: v.RecommendedContext,
	}
	if cached, ok := lc.entries[key]; ok {
		return cached
	}
	if !v.Evidence.UsableForRecommendation() {
		v = v.ForRun(v.Engine, v.Fit.Backend, v.RecommendedContext)
	}
	entry := core.CatalogEntryFromVariant(fam, v, "en")
	opt := starterOptionFromVariant(v, "en")
	m, installed := s.matchFilteredCatalogModel(entry, opt)
	if !installed {
		m = core.CatalogVariantModel(fam, v)
	}
	eng, ready, checking := s.catalogLaunchEngine(m, opt, installed)
	if ready || checking {
		v = catalogVariantForEngine(v, eng)
		opt = starterOptionFromVariant(v, "en")
	}
	opt.RecommendedContext = s.starterContext(opt, m)
	// A launch fallback alone is not a catalog preset for a different engine.
	if v.RecommendedContext != opt.RecommendedContext && (v.RecommendedContext > 0 || v.Evidence != nil) {
		v = v.ForRun(v.Engine, v.Fit.Backend, opt.RecommendedContext)
	}
	plan := catalogLaunch{variant: v, model: m, engine: eng, opt: opt, installed: installed, ready: ready, checking: checking, fit: v.Fit}
	if installed && ready {
		record := s.modelEngineEvidence(m).AtContext(opt.RecommendedContext).RecommendationRecord(eng)
		plan.localSpeed = record.TokensPerSecond
		if ev := record.Measurement; ev != nil {
			plan.variant.Evidence = ev
			plan.variant.ReferenceOnly = false
			plan.variant.CurationTier = "verified"
		}
	}
	if !installed && s.remoteView() {
		plan.missingSource = remoteCatalogModelRequest(entry, s.nodes.remoteModelSource).SourceURL == ""
	}
	plan.fit = s.catalogLaunchFit(plan, v, entry)
	lc.entries[key] = plan
	return plan
}

func (s *viewState) catalogLaunchEngine(m core.ModelAsset, opt starterOption, installed bool) (core.EngineAsset, bool, bool) {
	filter := modelCatalogUIState{engineFilter: opt.Engine}
	if s.catalogEngineFilterActive() {
		filter.engineName = s.modelCatalog.engineName
	}
	engines := s.catalogFilterEngines(&filter)
	if installed && !s.catalogEngineFilterActive() {
		evidence := s.modelEngineEvidence(m).AtContext(s.starterContext(opt, m))
		name := s.selectedModelEngine(m, s.standaloneEngineOptionsFor(m, evidence))
		if candidate, found := s.findEngineAsset(name); found {
			engines = []core.EngineAsset{s.engineAssetForCompat(candidate)}
		}
	}
	eng, ok := catalogVariantEngine(m, opt.Engine, opt.Backend, engines, s.activeTargetIsDarwin())
	ready := ok && eng.Name != "" && s.isStandaloneEngineUsable(eng)
	checking := ok && eng.Name != "" && !ready && !s.remoteView() && s.isEngineChecking(eng.Name)
	if !ok {
		eng = core.EngineAsset{Family: opt.Engine}
	}
	return eng, ready, checking
}

func (plan catalogLaunch) canRecommend() bool {
	return !plan.missingSource && plan.fit.Level != "incompatible"
}

func (plan catalogLaunch) canLaunch() bool {
	return plan.installed && plan.ready && plan.fit.Level != "incompatible"
}

func (s *viewState) catalogLaunchFit(plan catalogLaunch, v inferyard.ModelCatalogVariant, entry core.CatalogEntry) inferyard.ModelCatalogFit {
	m, eng, opt, installed := plan.model, plan.engine, plan.opt, plan.installed
	// The pack profile already estimates resident host memory, including overhead.
	if !installed && (v.Fit.Level == "hybrid" || isPolystrataCatalogEntry(entry)) {
		budget := s.memorySummaryForPool(s.localHardwareMemoryBudget(true))
		if !budget.Known {
			return v.Fit
		}
		budget.EstimatedGB = v.EstimatedLaunchGB()
		budget.Enough = budget.EstimatedGB <= budget.RemainingGB
		return budgetedCatalogFit(v, budget)
	}
	mem := m.EffectiveMemoryBytes()
	if mem == nil || *mem <= 0 {
		mem = &v.DownloadBytes
	}
	var modelName string
	if installed {
		modelName = m.Name
	}
	var layers *int
	if opt.Backend == "cpu" {
		layers = new(int)
	}
	budget, _, _ := s.modelMemoryBudget(mem, modelName, eng.Name, opt.RecommendedContext, layers, core.ExtraArgsKVFactor(opt.Engine, opt.RecommendedArgs))
	return budgetedCatalogFit(v, budget)
}

func budgetedCatalogFit(v inferyard.ModelCatalogVariant, budget core.ServiceMemoryBudget) inferyard.ModelCatalogFit {
	fit := v.Fit
	if budget.Known {
		fit = v.HardwareFit()
		fit.Backend = v.Fit.Backend
		// Service budgets can span GPUs. A single-GPU profile must still
		// fit on the card selected by the catalog, even when its free VRAM is zero.
		if fit.UsesVRAMBudget() &&
			fit.MemCapBytes > 0 && budget.TotalGB > roundUIMemoryGB(float64(fit.MemCapBytes)/uiBytesPerGiB) {
			budget.RemainingGB = min(budget.RemainingGB, roundUIMemoryGB(float64(v.Fit.MemCapBytes)/uiBytesPerGiB))
		}
	}
	return catalog.WithLaunchBudget(fit, budget.EstimatedGB, budget.RemainingGB, budget.Known)
}

func (plan catalogLaunch) engineLabel() string {
	if plan.engine.Name == "" {
		return starterEngineLabel(plan.opt.Engine)
	}
	return strings.Join(nonEmptyStrings(modelEngineLabel(plan.engine), core.EngineDisplayVersion(plan.engine)), " ")
}

func catalogLaunchReason(plan catalogLaunch) string {
	fit := plan.fit
	if fit.ReasonCode == "launch_memory" {
		return tr("services.params.memory.over_budget")
	}
	var parts []string
	if plan.ready {
		parts = append(parts, tr("models.catalog.spot.engine_ready"))
	}
	if ev := plan.variant.Evidence; ev != nil && ev.HardwareLabel != "" && plan.localSpeed == 0 {
		parts = append(parts, trf("models.catalog.spot.test_device", "hardware", ev.HardwareLabel))
	}
	parts = append(parts, catalogBudgetReason(plan))
	return cmp.Or(strings.Join(nonEmptyStrings(parts...), " "), tr("models.catalog.spot.primary_why"))
}

func catalogBudgetReason(plan catalogLaunch) string {
	fit := plan.fit
	if fit.MemCapBytes >= fit.MemUsedBytes && fit.MemUsedBytes > 0 && fit.Level != "hybrid" {
		return trf("models.catalog.spot.headroom", "context", starterContextShort(plan.opt.RecommendedContext), "free", fmt.Sprintf("%.1f", float64(fit.MemCapBytes-fit.MemUsedBytes)/uiBytesPerGiB))
	} else if fit.ReasonCode != "" {
		return catalogFitReasonText(fit)
	}
	return ""
}

func (s *viewState) renderCatalogNextAction(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, opts unifiedCatalogOpts, plan catalogLaunch) {
	ctaKey := "spot-next-cta-" + opts.nodeKey
	if !plan.installed {
		s.renderCatalogVariantCTAWithKey(fam, v, opts, false, ctaKey)
		return
	}
	if !plan.ready {
		if plan.checking {
			morphingLabelButton(ctaKey, design.ButtonSecondary, design.SizeMD, tr("engine.badge.checking")).
				Disabled(true)
			return
		}
		ch := s.modelEngineChoices(plan.model, s.modelEngineInventory(s.activeRegistry().Engines))
		for _, build := range ch.install {
			if build.Family == plan.opt.Engine && (!s.catalogEngineFilterActive() || s.modelCatalog.engineName == "") {
				engLabel := modelEngineLabel(build)
				text := trf("models.card.install_engine", "engine", engLabel)
				btn := morphingLabelButton(ctaKey, design.ButtonPrimary, design.SizeMD, text).
					Label(trf("models.card.install_engine_label", "engine", engLabel, "model", plan.model.Name)).
					Disabled(!s.activeNodeOnline() || s.busy)
				design.TooltipVisual(btn, computeBackendChoiceLabel(engLabel+" "+core.EngineDisplayVersion(build), build.Backend))
				btn.OnClick(func() {
					s.openModelEngineInstall(build, ch.releases[build.Name])
					s.notify()
				})
				return
			}
		}
		label := tr(pick(ch.checking, "engine.badge.checking", "models.catalog.spot.check_engine"))
		morphingLabelButton(ctaKey, design.ButtonSecondary, design.SizeMD, label).
			Disabled(ch.checking).OnClick(func() { s.navigateTo("engines", ""); s.notify() })
		return
	}
	if runningSvc, running := s.findRunningServiceByModelEngine(plan.model.Name, plan.engine.Name); running {
		hCenter(design.TokensOf().Space.Rel.Tight, func() {
			outlineButton(tr("overview.rec.action.view_service")).
				OnClick(func() { s.navigateTo("services", ""); s.notify() })
			morphingLabelButton(ctaKey, design.ButtonPrimary, design.SizeMD, tr("models.serve.action.chat")).
				Disabled(runningSvc.State != "running" || s.busy || s.chatTargetSwitchBlocked(s.chatServiceTargetID(runningSvc))).
				OnClick(func() {
					s.openChatForService(runningSvc)
					s.notify()
				})
		})
		return
	}
	label := trf("models.card.launch", "engine", modelEngineLabel(plan.engine))
	morphingLabelButton(ctaKey, design.ButtonPrimary, design.SizeMD, label).
		Disabled(s.busy || !s.activeNodeOnline()).OnClick(func() {
		s.launchStarterPair(plan.opt, plan.model, plan.engine, true)
		s.notify()
	})
}

func renderCatalogSteps(plan catalogLaunch) {
	t := design.TokensOf()
	hCenter(t.Space.Rel.Atomic, func() {
		step := func(text string, done, active bool) {
			color := pick(active, design.StateScale(design.StateInfo).Fg, t.Color.FgSecondary)
			if done {
				ui.Box().Key("spot-step-done-"+text).Style(style.Width(13), style.Height(13), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center), collapseTransition()).Children(func() {
					design.Icon(remixicon.Check).Style(style.Width(13), style.Height(13), style.TextColor(t.Color.Success.Solid))
				})
			}
			w := cachedMeasureTextWidth(text, t.Type.Caption, 600, false)
			ui.Box().Style(style.MinWidth(float32(math.Ceil(float64(w)))), style.NoShrink(true), style.Align(style.Start)).Children(func() {
				ui.Text(text).Style(style.FontSize(t.Type.Caption), style.FontWeight(style.Weight(pick(active, 600, 400))), style.TextColor(color), style.SingleLine(true))
			})
		}
		arrow := func() {
			design.Icon(remixicon.ChevronRight).Style(style.Width(13), style.Height(13), style.NoShrink(true), style.TextColor(t.Color.FgTertiary))
		}
		step(tr("models.catalog.spot.download"), plan.installed, !plan.installed)
		if !plan.ready {
			arrow()
			if plan.checking {
				step(tr("engine.badge.checking"), false, plan.installed)
			} else {
				step(trf("models.card.install_engine", "engine", starterEngineLabel(plan.opt.Engine)), false, plan.installed)
			}
		}
		arrow()
		step(tr("models.catalog.spot.confirm"), false, plan.installed && plan.ready)
	}).Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)))
}
