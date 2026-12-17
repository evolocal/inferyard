package pages

import (
	"cmp"
	"inferyard/studio/internal/design"
	"net/url"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
)

func (s *viewState) catalogEngineFilterActive() bool {
	filter := s.modelCatalog.engineFilter
	return s.selected == "models" && s.modelsTab == modelsTabDownloadable && filter != "" && filter != "all"
}

func (s *viewState) resetModelSearch() {
	st := s.ensureModelCatalogUI()
	st.curationFilter, st.intentFilter, st.engineFilter, st.engineName = "all", "all", "all", ""
	st.onlyCompatible, st.batchPlanOpen, st.drawerOpen = false, false, false
	s.modelLibrary.catalogQuery, s.modelLibrary.catalogLastQuery, s.modelLibrary.catalogPage = "", "", 0
}

func (s *viewState) browseModels(family, engineName string) {
	s.resetInferenceAssetPage()
	s.resetModelSearch()
	s.modelCatalog.engineFilter, s.modelCatalog.engineName = family, engineName
	s.modelsTab = modelsTabDownloadable
	s.navigateTo("models", "")
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
}

func supportedModelsEmptyTooltip(familyID string) string {
	if familyID == inferyard.StrataFamily {
		return tr("models.catalog.engine.strata_empty_desc")
	}
	return tr("models.engine.action.no_catalog_models_tip")
}

func (s *viewState) renderSupportedModelsButton(group engineFamilyGroup, name string) {
	if _, ok := engineFamilyTitles[group.FamilyID]; !ok {
		return
	}
	label := tr("models.engine.action.supported_models")
	opts := s.modelsCatalogOpts(s.remoteView(), s.activeNode())
	snap := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)
	count := -1
	if len(snap.Families) > 0 {
		count = s.cachedSupportedModelsCount(opts.nodeKey, snap, group.FamilyID, name)
		label = trf("models.engine.action.supported_count", "count", count)
	}
	width := boldStableWidth(trf("models.engine.action.supported_count", "count", 99), tokens().Type.Caption) + 54
	ariaLabel := trf("models.engine.action.supported_models_label", "name", cmp.Or(name, group.Title))
	if count == 0 {
		withDisabledTooltip(supportedModelsEmptyTooltip(group.FamilyID), func() ui.Element {
			return trailingIconButton(design.ButtonSecondary, label, remixicon.ArrowRight).
				Style(style.MinWidth(width), style.FontFeatures("tnum"), style.AlignSelf(style.Center)).
				Label(ariaLabel).Disabled(true)
		})
		return
	}
	trailingIconButton(design.ButtonSecondary, label, remixicon.ArrowRight).Style(style.MinWidth(width), style.FontFeatures("tnum"), style.AlignSelf(style.Center)).
		Label(ariaLabel).
		OnClick(func() { s.browseModels(group.FamilyID, name); s.notify() })
}

func (s *viewState) catalogVersionFilterLabel(st *modelCatalogUIState) string {
	label := st.engineName
	if eng, ok := s.findEngineAsset(st.engineName); ok {
		eng = s.engineAssetForCompat(eng)
		if version := core.EngineDisplayVersion(eng); version != "" {
			label = strings.Join(nonEmptyStrings(core.EngineVariantLabel(eng), version), " ")
		}
	}
	return label
}

func (s *viewState) catalogVersionFilterWidth(st *modelCatalogUIState) float32 {
	if st.engineName == "" {
		return 0
	}
	m := tactileButtonMetricsFor(sizeSM)
	tw := cachedMeasureTextWidth(s.catalogVersionFilterLabel(st), m.LabelSize, 600, false)
	w := tw + m.IconSize + m.IconGap + tactileButtonHorizontalChrome(design.ButtonSecondary, m) + 4
	return min(currentTheme().Rem(16), w)
}

func (s *viewState) renderCatalogVersionFilter(st *modelCatalogUIState) {
	if st.engineName == "" {
		return
	}
	label := s.catalogVersionFilterLabel(st)
	btn := sizedIconLabelButton(design.ButtonSecondary, sizeSM, buttonIconTrailing, remixicon.X, label).
		Style(style.MaxWidth(currentTheme().Rem(16)), style.AlignSelf(style.Center)).Label(trf("models.catalog.engine.clear_version", "name", st.engineName))
	studioTooltipVisual(btn, st.engineName)
	btn.OnClick(func() { st.engineName, s.modelLibrary.catalogPage = "", 0; s.notify() })
}

func (s *viewState) renderCatalogVersions(st *modelCatalogUIState, count int) {
	if st.engineFilter == "all" {
		return
	}
	t := tokens()
	hWrapCenter(t.Space.Rel.Tight, func() {
		showLabel := true
		for _, eng := range s.activeRegistry().Engines {
			if core.EngineFamilyKey(eng.Family, eng.Name) != st.engineFilter || eng.Name == st.engineName {
				continue
			}
			if showLabel {
				secondaryCaption(tr("models.catalog.engine.switch"))
				showLabel = false
			}
			eng = s.engineAssetForCompat(eng)
			label := strings.Join(nonEmptyStrings(core.EngineVariantLabel(eng), cmp.Or(core.EngineDisplayVersion(eng), eng.Name)), " ")
			b := inlineButton(design.ButtonOutline, label).Style(style.MaxWidth(currentTheme().Rem(16))).Label(trf("models.catalog.engine.version", "name", eng.Name))
			studioTooltipVisual(b, eng.Name)
			b.OnClick(func() {
				st.engineName, s.modelLibrary.catalogPage = eng.Name, 0
				s.notify()
			})
		}
		ui.Box().Style(style.Grow(1))
		secondaryCaption(trf("models.catalog.engine.matches", "count", count)).Style(style.FontFeatures("tnum"), style.NoShrink(true))
	}).Style(style.Width(style.Fill))
}

// A group matches any ready installation. If checks are still pending or all
// failed, keep the registered versions' constraints for browsing.
func (s *viewState) catalogFilterEngines(st *modelCatalogUIState) []core.EngineAsset {
	if st.engineFilter == "all" {
		return nil
	}
	var installed, ready []core.EngineAsset
	for _, eng := range s.activeRegistry().Engines {
		if core.EngineFamilyKey(eng.Family, eng.Name) != st.engineFilter {
			continue
		}
		eng = s.engineAssetForCompat(eng)
		if eng.Name == st.engineName && st.engineName != "" {
			return []core.EngineAsset{eng}
		}
		installed = append(installed, eng)
		if s.isStandaloneEngineUsable(eng) {
			ready = append(ready, eng)
		}
	}
	st.engineName = ""
	if len(ready) > 0 {
		return ready
	}
	return installed
}

func catalogVariantEngine(model core.ModelAsset, family, backend string, engines []core.EngineAsset) (core.EngineAsset, bool) {
	if len(engines) != 0 {
		matches := core.RankedModelEngines(model, engines, core.ModelEvidenceSummary{})
		if len(matches) == 0 {
			return core.EngineAsset{}, false
		}
		return matches[0], true
	}
	eng := core.EngineAsset{Family: family, Backend: backend}
	// Before installation, the family covers both upstream and PrismML builds.
	if family == "llama-cpp" {
		return eng, model.Format == "gguf"
	}
	return eng, core.CompatibleStandaloneEngine(model, eng)
}

func catalogVariantForEngine(v inferyard.ModelCatalogVariant, eng core.EngineAsset) inferyard.ModelCatalogVariant {
	backend := core.NormalizeComputeBackend(eng.Backend)
	if core.CatalogVariantEngineFamily(v) == eng.Family && (backend == "" || backend == v.Fit.Backend) {
		v.Engine = eng.Family
		return v
	}
	var context int64
	if v.RecommendedContext >= catalog.LongContext {
		context = v.RecommendedContext
	}
	return v.ForRun(eng.Family, backend, context)
}

// Keep the catalog's hardware-ranked order without mutating its cached slices.
// Cards, counts, search and the variant drawer all use the same projection.
func catalogFamilyForEngine(fam inferyard.ModelCatalogFamily, family string, engines []core.EngineAsset) (inferyard.ModelCatalogFamily, bool) {
	if family == "" || family == "all" {
		return fam, true
	}
	variants := fam.Variants
	if len(variants) == 0 && fam.BestVariant.ID != "" {
		variants = []inferyard.ModelCatalogVariant{fam.BestVariant}
	}
	fam.Variants = nil
	for _, v := range variants {
		if eng, ok := catalogVariantEngine(core.CatalogVariantModel(fam, v), family, v.Fit.Backend, engines); ok {
			fam.Variants = append(fam.Variants, catalogVariantForEngine(v, eng))
		}
	}
	if len(fam.Variants) == 0 {
		return inferyard.ModelCatalogFamily{}, false
	}
	fam.BestVariant = fam.Variants[0]
	return fam, true
}

func (s *viewState) matchFilteredCatalogModel(entry core.CatalogEntry, opt starterOption) (core.ModelAsset, bool) {
	reg := s.activeRegistry()
	if isPolystrataCatalogEntry(entry) {
		if !s.remoteView() {
			return s.matchPolystrataStarterModel(reg, opt, true)
		}
		entry.URL = remoteCatalogModelRequest(entry, s.nodes.remoteModelSource).SourceURL
	}
	for _, m := range reg.Models {
		if m.Available && m.Format == entry.Format && m.SourceURL != "" && (m.SourceURL == entry.URL || m.SourceURL == entry.MirrorURL) {
			return m, true
		}
	}
	u, err := url.Parse(entry.URL)
	if err != nil {
		return core.ModelAsset{}, false
	}
	if entry.Format == "directory" {
		return matchDirectoryStarterByRepo(reg, u)
	}
	return matchSingleFileStarterByBase(reg, u)
}
