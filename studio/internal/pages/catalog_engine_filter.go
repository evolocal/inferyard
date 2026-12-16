package pages

import (
	"cmp"
	"net/url"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) renderSupportedModelsButton(c *ui.Context, group engineFamilyGroup, name string) {
	if _, ok := engineFamilyTitles[group.FamilyID]; !ok {
		return
	}
	label := tr(c, "models.engine.action.supported_models")
	opts := s.modelsCatalogOpts(c, s.remoteView(), s.activeNode())
	snap := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)
	if len(snap.Families) > 0 {
		filter := modelCatalogUIState{engineFilter: group.FamilyID, engineName: name}
		engines := s.catalogFilterEngines(&filter)
		count := 0
		for _, fam := range snap.Families {
			if _, ok := catalogFamilyForEngine(fam, group.FamilyID, engines); ok {
				count++
			}
		}
		label = trf(c, "models.engine.action.supported_count", "count", count)
	}
	width := boldStableWidth(c, trf(c, "models.engine.action.supported_count", "count", 99), tokens(c).Type.Caption) + 54
	trailingIconButton(c, components.ButtonSecondary, label, remixicon.ArrowRight).MinWidth(width).FontFeatures("tnum").AlignSelf(ui.Center).
		Label(trf(c, "models.engine.action.supported_models_label", "name", cmp.Or(name, group.Title))).
		OnClick(func() { s.browseModels(group.FamilyID, name) })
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

func (s *viewState) catalogVersionFilterWidth(c *ui.Context, st *modelCatalogUIState) float32 {
	if st.engineName == "" {
		return 0
	}
	m := tactileButtonMetricsFor(c, sizeSM)
	tw, _ := c.MeasureText(0, ui.Span{Text: s.catalogVersionFilterLabel(st), Size: m.LabelSize, Weight: 600})
	w := tw + m.IconSize + m.IconGap + tactileButtonHorizontalChrome(components.ButtonSecondary, m) + 4
	return min(c.Theme().Rem(16), w)
}

func (s *viewState) renderCatalogVersionFilter(c *ui.Context, st *modelCatalogUIState) {
	if st.engineName == "" {
		return
	}
	label := s.catalogVersionFilterLabel(st)
	btn := sizedIconLabelButton(c, components.ButtonSecondary, sizeSM, buttonIconTrailing, remixicon.X, label).
		MaxWidth(c.Theme().Rem(16)).AlignSelf(ui.Center).Label(trf(c, "models.catalog.engine.clear_version", "name", st.engineName))
	studioTooltipVisual(c, btn, st.engineName)
	btn.OnClick(func() { st.engineName, s.modelLibrary.catalogPage = "", 0 })
}

func (s *viewState) renderCatalogVersions(c *ui.Context, st *modelCatalogUIState, count int) {
	if st.engineFilter == "all" {
		return
	}
	t := tokens(c)
	hWrapCenter(c, t.Space.Rel.Tight, func() {
		showLabel := true
		for _, eng := range s.activeRegistry().Engines {
			if core.EngineFamilyKey(eng.Family, eng.Name) != st.engineFilter || eng.Name == st.engineName {
				continue
			}
			if showLabel {
				secondaryCaption(c, tr(c, "models.catalog.engine.switch"))
				showLabel = false
			}
			eng = s.engineAssetForCompat(eng)
			label := strings.Join(nonEmptyStrings(core.EngineVariantLabel(eng), cmp.Or(core.EngineDisplayVersion(eng), eng.Name)), " ")
			b := inlineButton(c, components.ButtonOutline, label).MaxWidth(c.Theme().Rem(16)).Label(trf(c, "models.catalog.engine.version", "name", eng.Name))
			studioTooltipVisual(c, b, eng.Name)
			if b.Clicked() {
				st.engineName, s.modelLibrary.catalogPage = eng.Name, 0
			}
		}
		ui.Box(c).Grow(1)
		secondaryCaption(c, trf(c, "models.catalog.engine.matches", "count", count)).FontFeatures("tnum").Shrink(0)
	}).FillWidth()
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
