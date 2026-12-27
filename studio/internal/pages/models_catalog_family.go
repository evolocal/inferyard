package pages

import (
	"cmp"
	"math"
	"net/url"
	"slices"
	"strings"

	sy "github.com/egoist/mygo/style"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type catalogInstalledVariant struct {
	family  mdlCatFam
	variant mdlCatVar
	plan    catalogLaunch
}

type catalogFamilyInstalledState struct {
	installed []catalogInstalledVariant
	best      *catalogInstalledVariant
}

type catalogVariantDelta struct {
	base            catalogInstalledVariant
	targetFamily    mdlCatFam
	targetVariant   mdlCatVar
	sameFamily      bool
	hasQualityDelta bool
	passedDelta     int
	qualitySuite    string
	hasSpeedDelta   bool
	speedDeltaTPS   float64
	extraDiskBytes  int64
	reusesEngine    bool
	engineLabel     string
}

type modelDownloadSiblingContext struct {
	FamilyTitle     string
	ExistingSummary string
	TargetSummary   string
	DeltaSummary    string
	ExtraDiskBytes  int64
	DiskFreeBytes   *int64
	SiblingCount    int
}

func (s *viewState) matchInstalledCatalogVariantIn(reg core.Registry, remote bool, remoteSource string, fam mdlCatFam, v mdlCatVar) (mdlModel, bool) {
	entry, opt := core.CatalogEntryFromVariant(fam, v, "en"), starterOptionFromVariant(v, "en")
	if isPolystrataCatalogEntry(entry) && !remote {
		return s.matchPolystrataStarterModel(reg, opt, true)
	}
	eURL := pick(isPolystrataCatalogEntry(entry), remoteCatalogModelRequest(entry, remoteSource).SourceURL, entry.URL)
	f, mu := entry.Format, entry.MirrorURL
	if found, ok := mdlFind(reg.Models, func(x mdlModel) bool {
		return x.Available && x.Format == f && x.SourceURL != "" && core.CatalogURLMatches(eURL, mu, f, x.SourceURL)
	}); ok {
		return found, true
	}
	if u, err := url.Parse(eURL); err == nil && eURL != "" {
		return pick(f == "directory", matchDirectoryStarterByRepo, matchSingleFileStarterByBase)(reg, u)
	}
	return mdlModel{}, false
}

func (s *viewState) catalogFamilyInstalled(fam mdlCatFam) catalogFamilyInstalledState {
	opts := s.modelsCatalogOpts(s.remoteView(), s.activeNode())
	return s.cachedCatalogFamilyInstalled(opts.nodeKey, fam, func() catalogFamilyInstalledState {
		target := fam
		if fullSnap := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON); len(fullSnap.Families) > 0 {
			if fullFam, ok := findCatalogFamily(fullSnap.Families, fam.ID); ok && len(fullFam.Variants) > 0 {
				target = fullFam
			}
		}
		vars := pick(len(target.Variants) == 0 && target.BestVariant.ID != "", []mdlCatVar{target.BestVariant}, target.Variants)
		var out catalogFamilyInstalledState
		seen := map[string]bool{}
		for _, v := range vars {
			plan := s.catalogLaunchFor(target, v)
			if !plan.installed {
				continue
			}
			key := cmp.Or(plan.model.Path, plan.model.Name, v.ID)
			if seen[key] {
				continue
			}
			seen[key] = true
			out.installed = append(out.installed, catalogInstalledVariant{family: target, variant: plan.variant, plan: plan})
		}
		if len(out.installed) > 0 {
			first := out.installed[0]
			out.best = &first
		}
		return out
	})
}

func (s *viewState) catalogInstalledBaselineCandidates(snap mdlCatSnap) []catalogInstalledVariant {
	return s.cachedInstalledBaselineCandidates(s.activeNodeID(), snap, func() []catalogInstalledVariant {
		var out []catalogInstalledVariant
		seen := map[string]bool{}
		for _, fam := range snap.Families {
			st := s.catalogFamilyInstalled(fam)
			for _, item := range st.installed {
				key := cmp.Or(item.plan.model.Path, item.plan.model.Name, item.variant.ID)
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, item)
			}
		}
		return out
	})
}

func catalogBaselineOptionKey(item catalogInstalledVariant) string {
	return item.family.ID + "|" + item.variant.ID
}

func catalogBaselineOptionLabel(item catalogInstalledVariant) string {
	return mdlJoin(" · ", item.family.Title, item.variant.Quantization)
}

func (s *viewState) selectedCatalogBaseline(snap mdlCatSnap) (catalogInstalledVariant, bool) {
	cands := s.catalogInstalledBaselineCandidates(snap)
	if len(cands) == 0 {
		return catalogInstalledVariant{}, false
	}
	st := s.ensureModelCatalogUI()
	if st.baselineModelKey == "none" {
		return catalogInstalledVariant{}, false
	}
	if st.baselineModelKey != "" {
		if found, ok := mdlFind(cands, func(it catalogInstalledVariant) bool { return catalogBaselineOptionKey(it) == st.baselineModelKey }); ok {
			return found, true
		}
		st.baselineModelKey = ""
	}
	return cands[0], true
}

func (s *viewState) renderRecommendedBaselineBar(snap mdlCatSnap, opts unifiedCatalogOpts) {
	cands := s.catalogInstalledBaselineCandidates(snap)
	if len(cands) == 0 {
		return
	}
	st := s.ensureModelCatalogUI()
	selected := st.baselineModelKey
	if selected == "" {
		selected = catalogBaselineOptionKey(cands[0])
	} else if selected != "none" && !slices.ContainsFunc(cands, func(it catalogInstalledVariant) bool { return catalogBaselineOptionKey(it) == selected }) {
		selected = catalogBaselineOptionKey(cands[0])
		st.baselineModelKey = ""
	}
	c := design.TokensOf().Color
	selOpts := make([]richSelectOption[string], 0, len(cands)+1)
	for _, it := range cands {
		lbl := catalogBaselineOptionLabel(it)
		selOpts = append(selOpts, richSelectOption[string]{
			Value:   catalogBaselineOptionKey(it),
			Label:   lbl,
			Leading: func() { mdlIcon(remixicon.Layers, 14, c.FgSecondary) },
		})
	}
	selOpts = append(selOpts, richSelectOption[string]{
		Value:   "none",
		Label:   tr("models.catalog.baseline.none"),
		Leading: func() { mdlIcon(remixicon.X, 14, c.FgTertiary) },
	})
	selVal := selected
	spec := studioSelectSpec[string]{
		Key:       "models-rec-baseline-" + opts.nodeKey,
		Name:      tr("models.catalog.baseline.label"),
		Selected:  &selVal,
		Options:   selOpts,
		MinPopupW: 220,
		Rich:      true,
	}
	onChange := func(v string) {
		st.baselineModelKey = v
		s.notify()
	}
	hCenter(design.TokensOf().Space.Rel.Tight, func() {
		secondaryCaption(tr("models.catalog.baseline.label")).Style(mdlNoShr)
		boxOf(mdlDo(func() { bindSignal(&selVal, true, onChange) }, func() { renderStudioSelect(spec) }), sy.Width(240), mdlFullW, mdlNoShr).Key("models-rec-baseline-wrap-" + opts.nodeKey)
	}).Style(mdlMin0)
}

func comparableSpeedValue(v mdlCatVar, localSpeed float64) (val float64, metric, hwLabel string, ctx int64, ok bool) {
	if localSpeed > 0 {
		return localSpeed, "local", "local", v.RecommendedContext, true
	}
	if !catalogSpeedAtContext(v) || v.Evidence == nil || v.Evidence.SpeedTPS == nil {
		return 0, "", "", 0, false
	}
	m := "output_tps"
	if v.Evidence.SpeedMetric != nil && *v.Evidence.SpeedMetric != "" {
		m = *v.Evidence.SpeedMetric
	} else if v.Evidence.DecodeTPS != nil && *v.Evidence.DecodeTPS > 0 {
		m = "decode_tps"
	}
	return *v.Evidence.SpeedTPS, m, strings.TrimSpace(v.Evidence.HardwareLabel), v.RecommendedContext, true
}

func computeCatalogVariantDelta(base catalogInstalledVariant, targetFam mdlCatFam, targetVar mdlCatVar, targetPlan catalogLaunch) catalogVariantDelta {
	d := catalogVariantDelta{
		base:          base,
		targetFamily:  targetFam,
		targetVariant: targetVar,
		sameFamily:    base.family.ID == targetFam.ID,
		reusesEngine:  targetPlan.ready,
		engineLabel:   cmp.Or(modelEngineLabel(targetPlan.engine), starterEngineLabel(targetPlan.opt.Engine)),
	}
	if !targetPlan.installed && targetVar.DownloadBytes > 0 {
		d.extraDiskBytes = targetVar.DownloadBytes
	}
	bev, tev := base.variant.Evidence, targetVar.Evidence
	if bev != nil && tev != nil && bev.Passed != nil && bev.Total != nil && tev.Passed != nil && tev.Total != nil &&
		*bev.Total > 0 && *bev.Total == *tev.Total &&
		bev.Suite == tev.Suite && bev.ReasoningMode == tev.ReasoningMode {
		d.hasQualityDelta = true
		d.passedDelta = *tev.Passed - *bev.Passed
		d.qualitySuite = cmp.Or(tev.Suite, "zh-core")
	}
	bSpd, bMet, bHW, bCtx, bOK := comparableSpeedValue(base.variant, base.plan.localSpeed)
	tSpd, tMet, tHW, tCtx, tOK := comparableSpeedValue(targetVar, targetPlan.localSpeed)
	if bOK && tOK && bMet == tMet && bHW == tHW && bCtx == tCtx {
		d.hasSpeedDelta = true
		d.speedDeltaTPS = math.Round((tSpd-bSpd)*10) / 10
	}
	return d
}

func formatCatalogDeltaSummary(d catalogVariantDelta, includeEngineReuse bool) string {
	var parts []string
	if d.hasQualityDelta {
		switch {
		case d.passedDelta > 0:
			parts = append(parts, trf("models.catalog.delta.quality_up", "diff", d.passedDelta))
		case d.passedDelta < 0:
			parts = append(parts, trf("models.catalog.delta.quality_down", "diff", -d.passedDelta))
		default:
			parts = append(parts, tr("models.catalog.delta.quality_same"))
		}
	}
	if d.hasSpeedDelta && math.Abs(d.speedDeltaTPS) >= 0.1 {
		sign := pick(d.speedDeltaTPS > 0, "+", "")
		parts = append(parts, trf("models.catalog.delta.speed", "diff", mdlFmt("%s%.1f", sign, d.speedDeltaTPS)))
	}
	if d.extraDiskBytes > 0 {
		parts = append(parts, trf("models.catalog.delta.extra_disk", "size", catalogHumanSize(d.extraDiskBytes)))
	}
	if includeEngineReuse && d.reusesEngine && d.engineLabel != "" {
		parts = append(parts, trf("models.catalog.delta.reuses_engine", "engine", d.engineLabel))
	}
	return strings.Join(parts, " · ")
}

func formatVariantSnapshotSummary(v mdlCatVar, localSpeed float64, sizeBytes int64) string {
	parts := []string{cmp.Or(v.Quantization, v.ID)}
	if sz := cmp.Or(sizeBytes, v.DownloadBytes); sz > 0 {
		parts = append(parts, catalogHumanSize(sz))
	}
	if sc, ok := mdlEvScore(v); ok {
		parts = append(parts, sc)
	}
	if localSpeed > 0 {
		parts = append(parts, mdlFmt("%.1f tok/s", localSpeed))
	} else if catalogSpeedAtContext(v) {
		parts = append(parts, compactCatalogSpeed(v))
	}
	return strings.Join(parts, " · ")
}

func renderCatalogComparisonStrip(d catalogVariantDelta, includeEngineReuse bool) {
	t := design.TokensOf()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	baseSize := cmp.Or(mdlPosInt64(d.base.plan.model.SizeBytes), d.base.variant.DownloadBytes)
	baseLabel := pick(d.sameFamily, cmp.Or(d.base.variant.Quantization, d.base.variant.ID), catalogBaselineOptionLabel(d.base))
	targetLabel := pick(d.sameFamily, cmp.Or(d.targetVariant.Quantization, d.targetVariant.ID), mdlJoin(" · ", d.targetFamily.Title, d.targetVariant.Quantization))
	headline := trf(
		pick(d.sameFamily, "models.catalog.compare.sibling_pair", "models.catalog.compare.baseline_pair"),
		"installed", mdlJoin(" ", baseLabel, pick(baseSize > 0, "("+catalogHumanSize(baseSize)+")", "")),
		"target", mdlJoin(" ", targetLabel, pick(d.targetVariant.DownloadBytes > 0, "("+catalogHumanSize(d.targetVariant.DownloadBytes)+")", "")),
	)
	deltaTxt := formatCatalogDeltaSummary(d, includeEngineReuse)
	if !d.hasQualityDelta && !d.hasSpeedDelta {
		incomp := tr("models.catalog.compare.not_comparable")
		deltaTxt = pick(deltaTxt != "", deltaTxt+" · "+incomp, incomp)
	}
	vStack(g.Atomic, func() {
		hWrapCenter(g.Tight, func() {
			mdlIcon(remixicon.Layers, 14, mdlStateFg(mdlSI))
			mdlT(headline, ty.Caption, 600, c.FgPrimary, true, false)
		})
		mdlWhen(deltaTxt != "", func() {
			captionNum(deltaTxt).Style(sy.TextColor(c.FgSecondary))
		})
	})
}

func renderLiveMemoryBudgetHint(plan catalogLaunch) {
	if plan.assess.Live.Known || plan.fit.Level == catalog.FitIncompatible || !plan.liveBudget.Known || plan.liveBudget.Enough {
		return
	}
	msg := trf("models.catalog.live_memory_hint",
		"free", mdlFmt("%.1f", plan.liveBudget.RemainingGB),
		"est", mdlFmt("%.1f", plan.liveBudget.EstimatedGB),
	)
	compactNotice(mdlSW, msg)
}

func (s *viewState) findInstalledFamilySiblings(intent modelDownloadIntent) *modelDownloadSiblingContext {
	reg := pick(intent.Remote, core.ProjectNodeRegistry(intent.Node), s.registry)
	if len(reg.Models) == 0 {
		return nil
	}
	opts := s.modelsCatalogOpts(intent.Remote, intent.Node)
	snap := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)
	fams := snap.Families
	if len(fams) == 0 {
		if repo, evMap := core.BundledCatalogData(); repo != nil {
			fams = catalog.RecommendCatalog(repo, evMap, catalog.HardwareProfile{Platform: "Darwin", Backend: "metal"}, catalog.RecommendOptions{}).Families
		}
	}
	srcURL := strings.TrimSpace(pick(intent.Remote, cmp.Or(intent.RemoteReq.SourceURL, intent.SourceURL), intent.SourceURL))
	var matchedFam mdlCatFam
	var matchedVar mdlCatVar
	found := false
	for _, fam := range fams {
		for _, v := range fam.Variants {
			if (intent.ModelID != "" && v.ID == intent.ModelID) || (srcURL != "" && core.CatalogURLMatches(v.URL, v.MirrorURL, v.Format, srcURL)) {
				matchedFam, matchedVar, found = fam, v, true
				break
			}
		}
		if found {
			break
		}
	}
	if !found {
		return nil
	}
	remoteSrc := cmp.Or(s.nodes.remoteModelSource, "huggingface")
	var siblings []catalogInstalledVariant
	seen := map[string]bool{}
	for _, v := range matchedFam.Variants {
		if v.ID == matchedVar.ID {
			continue
		}
		m, ok := s.matchInstalledCatalogVariantIn(reg, intent.Remote, remoteSrc, matchedFam, v)
		if !ok {
			continue
		}
		if srcURL != "" && m.SourceURL != "" && core.CatalogURLMatches(matchedVar.URL, matchedVar.MirrorURL, matchedVar.Format, m.SourceURL) {
			continue
		}
		key := cmp.Or(m.Path, m.Name, v.ID)
		if seen[key] {
			continue
		}
		seen[key] = true
		siblings = append(siblings, catalogInstalledVariant{
			family:  matchedFam,
			variant: v,
			plan:    catalogLaunch{variant: v, model: m, installed: true},
		})
	}
	if len(siblings) == 0 {
		return nil
	}
	base := siblings[0]
	targetPlan := catalogLaunch{variant: matchedVar, installed: false}
	delta := computeCatalogVariantDelta(base, matchedFam, matchedVar, targetPlan)
	existingSum := formatVariantSnapshotSummary(base.variant, 0, mdlPosInt64(base.plan.model.SizeBytes))
	if len(siblings) > 1 {
		existingSum = trf("models.catalog.sibling.more_installed", "primary", existingSum, "more", len(siblings)-1)
	}
	return &modelDownloadSiblingContext{
		FamilyTitle:     matchedFam.Title,
		ExistingSummary: existingSum,
		TargetSummary:   formatVariantSnapshotSummary(matchedVar, 0, matchedVar.DownloadBytes),
		DeltaSummary:    formatCatalogDeltaSummary(delta, false),
		ExtraDiskBytes:  matchedVar.DownloadBytes,
		DiskFreeBytes:   reg.DiskFreeBytes,
		SiblingCount:    len(siblings),
	}
}
