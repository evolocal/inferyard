package pages

import (
	"cmp"
	"encoding/json"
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
	s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, s.modelLibrary.installedPage = "all", "", 0
	s.modelLibrary.installedQuery, s.modelLibrary.installedLastQuery = "", ""
}

func (s *viewState) browseModels(family, engineName string) {
	s.clearModelsReturn()
	s.resetInferenceAssetPage()
	s.resetModelSearch()
	if norm := normalizeCatalogEngineFamily(family); norm != "" {
		family = norm
	} else {
		family, engineName = "all", ""
	}
	s.modelCatalog.engineFilter, s.modelCatalog.engineName = family, engineName
	s.modelsTab = modelsTabDownloadable
	s.navigateTo("models", "")
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
}

func (s *viewState) browseInstalledModels(family, engineName string) {
	s.clearModelsReturn()
	s.resetInferenceAssetPage()
	s.resetModelSearch()
	if norm := normalizeCatalogEngineFamily(family); norm != "" {
		family = norm
	} else {
		family, engineName = "all", ""
	}
	s.modelLibrary.installedEngineFilter = family
	s.modelLibrary.installedEngineName = engineName
	s.modelLibrary.installedPage = 0
	s.modelsTab = modelsTabInstalled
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
	opts := s.modelsCatalogOpts(s.remoteView(), s.activeNode())
	snap := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)
	installedCount := s.cachedInstalledModelsCount(opts.nodeKey, group.FamilyID, name)
	catalogCount := -1
	label := tr("models.engine.action.supported_models")
	if len(snap.Families) > 0 {
		catalogCount = s.cachedSupportedModelsCount(opts.nodeKey, snap, group.FamilyID, name)
		label = trf("models.engine.action.supported_count", "count", catalogCount)
	}
	width := boldStableWidth(trf("models.engine.action.supported_count", "count", 99), design.TokensOf().Type.Caption) + 54
	targetName := cmp.Or(name, group.Title)
	ariaLabel := trf("models.engine.action.supported_models_label", "name", targetName)

	if installedCount > 0 && catalogCount == 0 {
		instLabel := trf("models.engine.action.installed_count", "count", installedCount)
		trailingIconButton(design.ButtonSecondary, instLabel, remixicon.ArrowRight).
			Style(style.MinWidth(width), style.FontFeatures("tnum"), style.AlignSelf(style.Center)).
			Label(ariaLabel).
			OnClick(func() { s.browseInstalledModels(group.FamilyID, name); s.notify() })
		return
	}

	if installedCount > 0 {
		instLabel := trf("models.engine.action.installed_count", "count", installedCount)
		instAria := trf("models.engine.action.installed_models_label", "name", targetName)
		outlineButton(instLabel).
			Style(style.FontFeatures("tnum"), style.AlignSelf(style.Center)).
			Label(instAria).
			OnClick(func() { s.browseInstalledModels(group.FamilyID, name); s.notify() })
	}

	btn := trailingIconButton(design.ButtonSecondary, label, remixicon.ArrowRight).
		Style(style.MinWidth(width), style.FontFeatures("tnum"), style.AlignSelf(style.Center)).
		Label(ariaLabel)
	if catalogCount == 0 {
		btn.Disabled(true)
		design.TooltipVisual(btn, supportedModelsEmptyTooltip(group.FamilyID))
		return
	}
	btn.OnClick(func() { s.browseModels(group.FamilyID, name); s.notify() })
}

func (s *viewState) engineVersionFilterLabel(engineName string) string {
	label := engineName
	if eng, ok := s.findEngineAsset(engineName); ok {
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
	m := design.TactileButtonMetricsFor(design.SizeSM)
	tw := cachedMeasureTextWidth(s.engineVersionFilterLabel(st.engineName), m.LabelSize, 600, false)
	w := tw + m.IconSize + m.IconGap + tactileButtonHorizontalChrome(design.ButtonSecondary, m) + 4
	return min(currentTheme().Rem(16), w)
}

func (s *viewState) renderEngineVersionFilterPill(engineName string, onClear func()) {
	if engineName == "" {
		return
	}
	label := s.engineVersionFilterLabel(engineName)
	btn := sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconTrailing, remixicon.X, label).
		Style(style.MaxWidth(currentTheme().Rem(16)), style.AlignSelf(style.Center)).Label(trf("models.catalog.engine.clear_version", "name", engineName))
	design.TooltipVisual(btn, engineName)
	btn.OnClick(onClear)
}

func (s *viewState) renderCatalogVersionFilter(st *modelCatalogUIState) {
	s.renderEngineVersionFilterPill(st.engineName, func() {
		st.engineName, s.modelLibrary.catalogPage = "", 0
		s.notify()
	})
}

func (s *viewState) renderEngineVersionSwitcherRow(family, engineName string, count int, onPick func(string)) {
	if family == "" || family == "all" {
		return
	}
	t := design.TokensOf()
	hWrapCenter(t.Space.Rel.Tight, func() {
		showLabel := true
		for _, eng := range s.activeRegistry().Engines {
			if s.engineCatalogFamily(eng) != family || eng.Name == engineName {
				continue
			}
			if showLabel {
				secondaryCaption(tr("models.catalog.engine.switch"))
				showLabel = false
			}
			eng = s.engineAssetForCompat(eng)
			label := strings.Join(nonEmptyStrings(core.EngineVariantLabel(eng), cmp.Or(core.EngineDisplayVersion(eng), eng.Name)), " ")
			b := inlineButton(design.ButtonOutline, label).Style(style.MaxWidth(currentTheme().Rem(16))).Label(trf("models.catalog.engine.version", "name", eng.Name))
			design.TooltipVisual(b, eng.Name)
			engName := eng.Name
			b.OnClick(func() { onPick(engName) })
		}
		ui.Box().Style(style.Grow(1))
		secondaryCaption(trf("models.catalog.engine.matches", "count", count)).Style(style.FontFeatures("tnum"), style.NoShrink(true))
	}).Style(style.Width(style.Fill))
}

func (s *viewState) renderCatalogVersions(st *modelCatalogUIState, count int) {
	s.renderEngineVersionSwitcherRow(st.engineFilter, st.engineName, count, func(name string) {
		st.engineName, s.modelLibrary.catalogPage = name, 0
		s.notify()
	})
}

// A group matches any ready installation. If checks are still pending or all
// failed, keep the registered versions' constraints for browsing.
func (s *viewState) resolveFilterEngines(family, engineName string) ([]core.EngineAsset, bool) {
	if family == "" || family == "all" {
		return nil, false
	}
	var installed, ready []core.EngineAsset
	for _, eng := range s.activeRegistry().Engines {
		if s.engineCatalogFamily(eng) != family {
			continue
		}
		eng = s.engineAssetForCompat(eng)
		if engineName != "" && eng.Name == engineName {
			return []core.EngineAsset{eng}, true
		}
		installed = append(installed, eng)
		if s.isStandaloneEngineUsable(eng) {
			ready = append(ready, eng)
		}
	}
	if len(ready) > 0 {
		return ready, false
	}
	return installed, false
}

func (s *viewState) installedFilterEngines(family, engineName string) []core.EngineAsset {
	engines, _ := s.resolveFilterEngines(family, engineName)
	return engines
}

func (s *viewState) catalogFilterEngines(st *modelCatalogUIState) []core.EngineAsset {
	engines, matched := s.resolveFilterEngines(st.engineFilter, st.engineName)
	if !matched {
		st.engineName = ""
	}
	return engines
}

func snapshotPlatformIsDarwin(raw json.RawMessage) (bool, bool) {
	if len(raw) == 0 {
		return false, false
	}
	var doc struct {
		Hardware struct {
			Platform string `json:"platform"`
		} `json:"hardware"`
	}
	if json.Unmarshal(raw, &doc) != nil || strings.TrimSpace(doc.Hardware.Platform) == "" {
		return false, false
	}
	return strings.EqualFold(strings.TrimSpace(doc.Hardware.Platform), "darwin"), true
}

func (s *viewState) activeTargetIsDarwin() bool {
	if s == nil {
		return strings.HasPrefix(strings.ToLower(core.CurrentPlatform()), "darwin")
	}
	if s.remoteView() {
		node := s.activeNode()
		if plat := strings.ToLower(strings.TrimSpace(nodeTargetPlatform(node))); plat != "" {
			return strings.HasPrefix(plat, "darwin")
		}
		if isDarwin, ok := snapshotPlatformIsDarwin(node.DeviceSnapshot.Snapshot); ok {
			return isDarwin
		}
		return false
	}
	if s.downloadsUI != nil && strings.TrimSpace(s.downloadsUI.hostPlatform) != "" {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(s.downloadsUI.hostPlatform)), "darwin")
	}
	if isDarwin, ok := snapshotPlatformIsDarwin(s.device.Snapshot); ok {
		return isDarwin
	}
	return strings.HasPrefix(strings.ToLower(core.CurrentPlatform()), "darwin")
}

func uninstalledEngineBackend(family, fallback string, targetDarwin bool) string {
	if family == inferyard.StrataFamily && targetDarwin {
		return "metal"
	}
	return fallback
}

func (s *viewState) uninstalledFilterBackend(family, fallback string) string {
	return uninstalledEngineBackend(family, fallback, s.activeTargetIsDarwin())
}

func catalogVariantEngine(model core.ModelAsset, family, backend string, engines []core.EngineAsset, targetDarwin bool) (core.EngineAsset, bool) {
	if len(engines) != 0 {
		matches := core.RankedModelEngines(model, engines, core.ModelEvidenceSummary{})
		if len(matches) == 0 {
			return core.EngineAsset{}, false
		}
		return matches[0], true
	}
	eng := core.EngineAsset{Family: family, Backend: uninstalledEngineBackend(family, backend, targetDarwin)}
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
func catalogFamilyForEngineOnPlatform(fam inferyard.ModelCatalogFamily, family string, engines []core.EngineAsset, targetDarwin bool) (inferyard.ModelCatalogFamily, bool) {
	if family == "" || family == "all" {
		return fam, true
	}
	variants := fam.Variants
	if len(variants) == 0 && fam.BestVariant.ID != "" {
		variants = []inferyard.ModelCatalogVariant{fam.BestVariant}
	}
	fam.Variants = nil
	for _, v := range variants {
		if eng, ok := catalogVariantEngine(core.CatalogVariantModel(fam, v), family, v.Fit.Backend, engines, targetDarwin); ok {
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
