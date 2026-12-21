package pages

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const catalogFingerprintStatInterval = 500 * time.Millisecond

var (
	catalogEngineFilterOrder = []string{"mlx-lm", "omlx", "llama-cpp", "polystrata", "strata", "ninfer", "vllm"}
	catalogFitStateKinds     = map[catalog.FitTier]design.StateKind{"optimal": design.StateSuccess, "fits": design.StateInfo, "tight": design.StateWarning, "hybrid": design.StateActive}
)

type modelCatalogUIState struct {
	snapshots                                                       map[string]inferyard.ModelCatalogSnapshot
	snapshotHashes, loadingHashes                                   map[string]string
	cachedFingerprint                                               string
	fingerprintCheckedAt                                            time.Time
	remoteRefreshStarted, onlyCompatible, batchPlanOpen, drawerOpen bool
	curationFilter, intentFilter, engineFilter, engineName          string
	drawerNodeKey, drawerFamilyID, drawerVariantID                  string
}
type modelsReturnTarget struct {
	page, labelKey, nodeID string
	reopenServiceDrawer    bool
}
type unifiedCatalogOpts struct {
	keyPrefix, nodeKey, targetLabel      string
	rawDeviceJSON                        json.RawMessage
	source                               *string
	onSourceChange                       func(string)
	hideHeading, showBrowseAll, isRemote bool
	remoteNode                           core.NodeSnapshot
	remoteAssets                         inferyard.AssetScan
}
type catalogDisplayOrderState struct {
	scopeKey string
	order    []string
}
type catalogLaunch struct {
	variant                                   inferyard.ModelCatalogVariant
	localSpeed                                float64
	model                                     core.ModelAsset
	engine                                    core.EngineAsset
	opt                                       starterOption
	installed, ready, checking, missingSource bool
	fit                                       inferyard.ModelCatalogFit
}

func (s *viewState) ensureModelCatalogUI() *modelCatalogUIState {
	st := &s.modelCatalog
	mdlInitMap(&st.snapshots)
	mdlInitMap(&st.snapshotHashes)
	mdlInitMap(&st.loadingHashes)
	st.curationFilter, st.intentFilter, st.engineFilter = cmp.Or(st.curationFilter, "all"), cmp.Or(st.intentFilter, "all"), cmp.Or(st.engineFilter, "all")
	return st
}
func catalogForTarget(nodeKey string, snap inferyard.ModelCatalogSnapshot) inferyard.ModelCatalogSnapshot {
	if nodeKey == "" || nodeKey == "local" {
		return snap
	}
	packs, families := map[string]bool{}, snap.Families[:0]
	for _, fam := range snap.Families {
		fam.Variants = slices.DeleteFunc(fam.Variants, func(v inferyard.ModelCatalogVariant) bool {
			mdlWhen(v.Format == "strata_pack", func() { packs[v.ID] = true })
			return v.Format == "strata_pack"
		})
		mdlWhen(len(fam.Variants) > 0, func() { fam.BestVariant = fam.Variants[0]; families = append(families, fam) })
	}
	snap.Families = catalog.RankModels(families, "all")
	snap.Spotlight = catalog.BuildSpotlight(snap.Families)
	snap.PendingForHardware = slices.DeleteFunc(snap.PendingForHardware, func(item inferyard.ModelCatalogPendingItem) bool { return packs[item.ArtifactID] })
	return snap
}
func (s *viewState) modelCatalogSnapshotFor(nodeKey string, rawDeviceJSON json.RawMessage) inferyard.ModelCatalogSnapshot {
	st, ctx := s.ensureModelCatalogUI(), pick(s.ctx != nil, s.ctx, context.Background())
	if !st.remoteRefreshStarted {
		envURL := strings.TrimSpace(os.Getenv("INFERYARD_CATALOG_URL"))
		if envURL == "off" || envURL == "disabled" || s.win != nil || envURL != "" {
			st.remoteRefreshStarted = true
			if envURL != "off" && envURL != "disabled" {
				go func() {
					if core.RefreshModelCatalogRemote(ctx).Status == "updated" {
						s.updateViewIfActive(func() {
							cur := s.ensureModelCatalogUI()
							clear(cur.snapshots)
							clear(cur.snapshotHashes)
							cur.fingerprintCheckedAt = time.Time{}
						})
					}
				}()
			}
		}
	}
	trimmed := bytes.TrimSpace(rawDeviceJSON)
	mdlWhen(st.fingerprintCheckedAt.IsZero() || time.Since(st.fingerprintCheckedAt) >= catalogFingerprintStatInterval, func() { st.cachedFingerprint, st.fingerprintCheckedAt = core.CatalogCacheFingerprint(), time.Now() })
	hwKey := "empty"
	if len(trimmed) > 0 {
		norm := trimmed
		var doc map[string]any
		if json.Unmarshal(trimmed, &doc) == nil && doc != nil {
			hw, _ := doc["hardware"].(map[string]any)
			for _, m := range [2]map[string]any{doc, hw} {
				delete(m, "memory_available_bytes")
				delete(m, "host_memory_captured_at")
			}
			if b, err := json.Marshal(doc); err == nil {
				norm = b
			}
		}
		sum := sha256.Sum256(norm)
		hwKey = hex.EncodeToString(sum[:8])
	}
	hwHash := pick(st.cachedFingerprint == "", hwKey, hwKey+"|cache:"+st.cachedFingerprint)
	if snap, ok := st.snapshots[nodeKey]; ok && len(snap.Families) > 0 && (st.snapshotHashes[nodeKey] == hwHash || (st.snapshotHashes[nodeKey] == "" && s.service == nil)) {
		return snap
	}
	if len(trimmed) > 0 {
		if snap, ok := core.EvaluateBundledModelCatalog(trimmed); ok && len(snap.Families) > 0 {
			snap = catalogForTarget(nodeKey, snap)
			st.snapshots[nodeKey], st.snapshotHashes[nodeKey] = snap, hwHash
			delete(st.loadingHashes, nodeKey)
			return snap
		}
	} else if nodeKey != "" && nodeKey != "local" {
		return inferyard.ModelCatalogSnapshot{}
	}
	if s.service != nil && s.ready.CLI.Status == "ok" && (s.win != nil || s.updateWindow != nil) && st.loadingHashes[nodeKey] != hwHash {
		st.loadingHashes[nodeKey] = hwHash
		hwArg, svc := append(json.RawMessage(nil), trimmed...), s.service
		go func() {
			snap, err := svc.ModelCatalogForHardware(ctx, hwArg)
			s.updateViewIfActive(func() {
				if cur := s.ensureModelCatalogUI(); cur.loadingHashes[nodeKey] == hwHash {
					delete(cur.loadingHashes, nodeKey)
					mdlWhen(err == nil && len(snap.Families) > 0, func() { cur.snapshots[nodeKey], cur.snapshotHashes[nodeKey] = catalogForTarget(nodeKey, snap), hwHash })
				}
			})
		}()
	}
	if len(trimmed) == 0 {
		return inferyard.ModelCatalogSnapshot{}
	}
	return catalogForTarget(nodeKey, core.BuildFallbackModelCatalogSnapshotFromDevice(trimmed))
}
func catalogFitStateKind(level catalog.FitTier) design.StateKind {
	if k, ok := catalogFitStateKinds[level]; ok {
		return k
	}
	return design.StateNeutral
}
func catalogFitLabel(level catalog.FitTier) string {
	_, ok := catalogFitStateKinds[level]
	return tr(pick(ok, "models.catalog.fit."+string(level), "models.catalog.fit.incompatible"))
}
func smFitBadge(level catalog.FitTier) ui.Element {
	return smBadge(catalogFitLabel(level), catalogFitStateKind(level), badgeSoft)
}
func renderCatalogCurationBadge(tier string) {
	smBadge(tr(pick(tier == "verified", "models.catalog.curation_badge.verified", "models.catalog.curation_badge.pending")), pick(tier == "verified", design.StateNeutral, design.StateWarning), badgeOutline)
}
func catalogFitReasonText(fit inferyard.ModelCatalogFit) string {
	switch fit.ReasonCode {
	case "launch_memory":
		return tr("services.params.memory.over_budget")
	case "optimal_headroom", "fits_recommended_context", "tight_memory", "hybrid_offload", "cpu_runs", "smaller_tier_available":
		return tr("models.catalog.reason." + fit.ReasonCode)
	case "platform_unsupported", "backend_unsupported":
		return trf("models.catalog.reason."+fit.ReasonCode, "val", fit.ReasonText)
	case "insufficient_vram", "insufficient_ram", "insufficient_disk":
		b := mdlPosInt64(fit.ReasonBytes)
		return trf("models.catalog.reason."+fit.ReasonCode, "val", pick(b > 0, catalogHumanSize(b), ""))
	default:
		return catalogFitLabel(fit.Level)
	}
}
func renderCatalogMemoryBar(fit inferyard.ModelCatalogFit) {
	slotH := max(float32(16), shellLabelLineHeight())
	if fit.MemUsedBytes <= 0 || fit.MemCapBytes <= 0 {
		ui.Box().Style(style.Width(style.Fill), style.MinHeight(slotH))
		return
	}
	t, fill := design.TokensOf(), min(max(float32(fit.MemRatio), 0.06), 1)
	memText := trf("models.catalog.mem_bar", "used", fmt.Sprintf("%.1f", float64(fit.MemUsedBytes)/float64(1<<30)), "cap", fmt.Sprintf("%.1f", float64(fit.MemCapBytes)/float64(1<<30)))
	mdlTip(fillRow(t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Grow(1), style.MinWidth(32), style.Height(5), style.Radius(t.Radius.Full), style.Background(t.Color.BorderSubtle)).Children(func() {
			ui.Box().Style(style.Grow(fill), style.Height(style.Fill), style.Radius(t.Radius.Full), style.Background(t.State.ForKind(catalogFitStateKind(fit.Level))))
			mdlWhen(1-fill > 0.005, func() { ui.Box().Style(style.Grow(1-fill), style.Height(style.Fill)) })
		})
		mutedNum(memText).Style(style.FontSize(currentTheme().Rem(.86)), style.NoShrink(true), style.SingleLine(true))
	}).Style(style.MinHeight(slotH)), memText)
}
func (s *viewState) catalogEngineFilterActive() bool {
	return s.selected == "models" && s.modelsTab == modelsTabDownloadable && s.modelCatalog.engineFilter != "" && s.modelCatalog.engineFilter != "all"
}
func (s *viewState) resetModelSearch() {
	st := s.ensureModelCatalogUI()
	st.curationFilter, st.intentFilter, st.engineFilter, st.engineName, st.onlyCompatible, st.batchPlanOpen, st.drawerOpen = "all", "all", "all", "", false, false, false
	s.modelLibrary.catalogQuery, s.modelLibrary.catalogLastQuery, s.modelLibrary.catalogPage = "", "", 0
	s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, s.modelLibrary.installedPage, s.modelLibrary.installedQuery, s.modelLibrary.installedLastQuery = "all", "", 0, "", ""
}
func (s *viewState) browseModelsTab(downloadable bool, family, engineName string) {
	s.clearModelsReturn()
	s.resetInferenceAssetPage()
	s.resetModelSearch()
	if family = normalizeCatalogEngineFamily(family); family == "" {
		family, engineName = "all", ""
	}
	if downloadable {
		s.modelCatalog.engineFilter, s.modelCatalog.engineName, s.modelsTab = family, engineName, modelsTabDownloadable
	} else {
		s.modelLibrary.installedEngineFilter, s.modelLibrary.installedEngineName, s.modelLibrary.installedPage, s.modelsTab = family, engineName, 0, modelsTabInstalled
	}
	s.navigateTo("models", "")
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
}
func (s *viewState) browseModels(f, e string)          { s.browseModelsTab(true, f, e) }
func (s *viewState) browseInstalledModels(f, e string) { s.browseModelsTab(false, f, e) }
func (s *viewState) supportedModelsCount(_ string, snap inferyard.ModelCatalogSnapshot, familyID, engineName string) int {
	engines, targetDarwin, count := s.catalogFilterEngines(&modelCatalogUIState{engineFilter: familyID, engineName: engineName}), s.activeTargetIsDarwin(), 0
	for _, fam := range snap.Families {
		_, ok := catalogFamilyForEngineOnPlatform(fam, familyID, engines, targetDarwin)
		mdlWhen(ok, func() { count++ })
	}
	return count
}
func (s *viewState) installedModelsCount(_, familyID, engineName string) int {
	engines, _ := s.resolveFilterEngines(familyID, engineName)
	defaultBackend, count := uninstalledEngineBackend(familyID, "", s.activeTargetIsDarwin()), 0
	for _, m := range s.activeRegistry().Models {
		mdlWhen(installedModelMatchesEngine(m, familyID, defaultBackend, engines), func() { count++ })
	}
	return count
}
func (s *viewState) renderSupportedModelsButton(group engineFamilyGroup, name string) {
	if _, ok := engineFamilyTitles[group.FamilyID]; !ok {
		return
	}
	opts := s.modelsCatalogOpts(s.remoteView(), s.activeNode())
	snap := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)
	installedCount, catalogCount, label := s.installedModelsCount(opts.nodeKey, group.FamilyID, name), -1, tr("models.engine.action.supported_models")
	mdlWhen(len(snap.Families) > 0, func() {
		catalogCount = s.supportedModelsCount(opts.nodeKey, snap, group.FamilyID, name)
		label = trf("models.engine.action.supported_count", "count", catalogCount)
	})
	width, targetName := boldStableWidth(trf("models.engine.action.supported_count", "count", 99), design.TokensOf().Type.Caption)+54, cmp.Or(name, group.Title)
	ariaLabel, openInst := trf("models.engine.action.supported_models_label", "name", targetName), func() { s.browseInstalledModels(group.FamilyID, name); s.notify() }
	if installedCount > 0 && catalogCount == 0 {
		trailingIconButton(design.ButtonSecondary, trf("models.engine.action.installed_count", "count", installedCount), remixicon.ArrowRight).Style(style.MinWidth(width), style.FontFeatures("tnum"), style.AlignSelf(style.Center)).Label(ariaLabel).OnClick(openInst)
		return
	}
	mdlWhen(installedCount > 0, func() {
		outlineButton(trf("models.engine.action.installed_count", "count", installedCount)).Style(style.FontFeatures("tnum"), style.AlignSelf(style.Center)).Label(trf("models.engine.action.installed_models_label", "name", targetName)).OnClick(openInst)
	})
	btn := trailingIconButton(design.ButtonSecondary, label, remixicon.ArrowRight).Style(style.MinWidth(width), style.FontFeatures("tnum"), style.AlignSelf(style.Center)).Label(ariaLabel)
	if catalogCount == 0 {
		mdlTipVis(btn.Disabled(true), tr(pick(group.FamilyID == inferyard.StrataFamily, "models.catalog.engine.strata_empty_desc", "models.engine.action.no_catalog_models_tip")))
		return
	}
	btn.OnClick(func() { s.browseModels(group.FamilyID, name); s.notify() })
}
func (s *viewState) engineVersionFilterLabel(engineName string) string {
	if eng, ok := s.findEngineAsset(engineName); ok {
		if eng = s.engineAssetForCompat(eng); core.EngineDisplayVersion(eng) != "" {
			return strings.Join(nonEmptyStrings(core.EngineVariantLabel(eng), core.EngineDisplayVersion(eng)), " ")
		}
	}
	return engineName
}
func (s *viewState) renderEngineVersionFilterPill(engineName string, onClear func()) {
	mdlWhen(engineName != "", func() {
		mdlTipVis(sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconTrailing, remixicon.X, s.engineVersionFilterLabel(engineName)).Style(style.MaxWidth(currentTheme().Rem(16)), style.AlignSelf(style.Center)).Label(trf("models.catalog.engine.clear_version", "name", engineName)), engineName).OnClick(onClear)
	})
}
func (s *viewState) renderEngineVersionSwitcherRow(family, engineName string, count int, onPick func(string)) {
	if family == "" || family == "all" {
		return
	}
	hWrap(design.TokensOf().Space.Rel.Tight, func() {
		showLabel := true
		for _, eng := range s.activeRegistry().Engines {
			if s.engineCatalogFamilyFor(eng, false) != family || eng.Name == engineName {
				continue
			}
			mdlWhen(showLabel, func() { secondaryCaption(tr("models.catalog.engine.switch")); showLabel = false })
			eng = s.engineAssetForCompat(eng)
			engName := eng.Name
			mdlTipVis(inlineButton(design.ButtonOutline, strings.Join(nonEmptyStrings(core.EngineVariantLabel(eng), cmp.Or(core.EngineDisplayVersion(eng), engName)), " ")).Style(style.MaxWidth(currentTheme().Rem(16))).Label(trf("models.catalog.engine.version", "name", engName)), engName).OnClick(func() { onPick(engName) })
		}
		mdlGrow()
		secondaryCaption(trf("models.catalog.engine.matches", "count", count)).Style(style.FontFeatures("tnum"), style.NoShrink(true))
	})
}
func (s *viewState) resolveFilterEngines(family, engineName string) ([]core.EngineAsset, bool) {
	if family == "" || family == "all" {
		return nil, false
	}
	var installed, ready []core.EngineAsset
	for _, eng := range s.activeRegistry().Engines {
		if s.engineCatalogFamilyFor(eng, false) != family {
			continue
		}
		eng = s.engineAssetForCompat(eng)
		if engineName != "" && eng.Name == engineName {
			return []core.EngineAsset{eng}, true
		}
		installed = append(installed, eng)
		mdlAddIf(&ready, s.isStandaloneEngineUsable(eng), eng)
	}
	return pick(len(ready) > 0, ready, installed), false
}
func (s *viewState) catalogFilterEngines(st *modelCatalogUIState) []core.EngineAsset {
	engines, matched := s.resolveFilterEngines(st.engineFilter, st.engineName)
	mdlWhen(!matched, func() { st.engineName = "" })
	return engines
}
func (s *viewState) activeTargetIsDarwin() bool {
	platFrom := func(raw json.RawMessage) string {
		var doc struct{ Hardware struct{ Platform string } }
		if len(raw) > 0 && json.Unmarshal(raw, &doc) == nil {
			return strings.TrimSpace(doc.Hardware.Platform)
		}
		return ""
	}
	var plat string
	switch {
	case s == nil:
		plat = core.CurrentPlatform()
	case s.remoteView():
		node := s.activeNode()
		plat = cmp.Or(strings.TrimSpace(nodeTargetPlatform(node)), platFrom(node.DeviceSnapshot.Snapshot))
	default:
		mdlWhen(s.downloadsUI != nil, func() { plat = strings.TrimSpace(s.downloadsUI.hostPlatform) })
		plat = cmp.Or(plat, platFrom(s.device.Snapshot), core.CurrentPlatform())
	}
	return strings.HasPrefix(strings.ToLower(plat), "darwin")
}
func uninstalledEngineBackend(family, fallback string, targetDarwin bool) string {
	return pick(family == inferyard.StrataFamily && targetDarwin, "metal", fallback)
}
func catalogVariantEngine(model core.ModelAsset, family, backend string, engines []core.EngineAsset, targetDarwin bool) (core.EngineAsset, bool) {
	if len(engines) != 0 {
		if matches := core.RankedModelEngines(model, engines, core.ModelEvidenceSummary{}); len(matches) > 0 {
			return matches[0], true
		}
		return core.EngineAsset{}, false
	}
	eng := core.EngineAsset{Family: family, Backend: uninstalledEngineBackend(family, backend, targetDarwin)}
	return eng, pick(family == "llama-cpp", model.Format == "gguf", core.CompatibleStandaloneEngine(model, eng))
}
func catalogVariantForEngine(v inferyard.ModelCatalogVariant, eng core.EngineAsset) inferyard.ModelCatalogVariant {
	backend := core.NormalizeComputeBackend(eng.Backend)
	if core.CatalogVariantEngineFamily(v) == eng.Family && (backend == "" || backend == v.Fit.Backend) {
		v.Engine = eng.Family
		return v
	}
	return v.ForRun(eng.Family, backend, pick(v.RecommendedContext >= catalog.LongContext, v.RecommendedContext, int64(0)))
}
func catalogFamilyForEngineOnPlatform(fam inferyard.ModelCatalogFamily, family string, engines []core.EngineAsset, targetDarwin bool) (inferyard.ModelCatalogFamily, bool) {
	if family == "" || family == "all" {
		return fam, true
	}
	variants := fam.Variants
	mdlWhen(len(variants) == 0 && fam.BestVariant.ID != "", func() { variants = []inferyard.ModelCatalogVariant{fam.BestVariant} })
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
func normalizeCatalogEngineFamily(family string) string {
	for _, cand := range []string{strings.TrimSpace(family), core.EngineFamilyKey(strings.TrimSpace(family), "")} {
		if _, ok := engineFamilyTitles[cand]; cand != "" && ok {
			return cand
		}
	}
	return ""
}
func (s *viewState) engineCatalogFamilyFor(eng core.EngineAsset, localOnly bool) string {
	eng = pick(localOnly, s.localEngineAssetForCompat, s.engineAssetForCompat)(eng)
	return cmp.Or(normalizeCatalogEngineFamily(core.EngineFamilyKey(eng.Family, eng.Name)), pick(strings.TrimSpace(eng.Family) == "" && eng.Kind != "local_installation", "llama-cpp", ""))
}
func (s *viewState) clearModelsReturn() { s.modelsReturn = nil }
func (s *viewState) modelsReturnToBenchmark() *modelsReturnTarget {
	return &modelsReturnTarget{page: "benchmarks", labelKey: "models.back.benchmarks", nodeID: s.activeNodeID()}
}
func (s *viewState) modelsReturnToServiceDrawer() *modelsReturnTarget {
	return &modelsReturnTarget{page: "services", labelKey: "models.back.services", nodeID: s.activeNodeID(), reopenServiceDrawer: true}
}
func (s *viewState) browseModelsForEngine(engineName string, ret *modelsReturnTarget) {
	family, resolvedName := "all", ""
	if name := strings.TrimSpace(engineName); name != "" {
		if eng, ok := s.findEngineAsset(name); ok {
			if fam := s.engineCatalogFamilyFor(eng, false); fam != "" {
				family, resolvedName = fam, eng.Name
			}
		} else {
			family = cmp.Or(normalizeCatalogEngineFamily(name), "all")
		}
	}
	s.browseModels(family, resolvedName)
	mdlWhen(ret != nil, func() { cp := *ret; s.modelsReturn = &cp })
}
func (s *viewState) modelsBackAction() (string, func()) {
	ret := s.modelsReturn
	if ret == nil || ret.nodeID != s.activeNodeID() {
		return "", nil
	}
	target := *ret
	return tr(target.labelKey), func() {
		s.modelsReturn = nil
		if target.page == "benchmarks" {
			s.benchFlowOpen = true
			s.navigateToNow("benchmarks", "")
		} else if target.page == "services" {
			s.navigateToNow("services", "")
			s.serviceParams.open = s.serviceParams.open || target.reopenServiceDrawer
		}
	}
}
func (s *viewState) renderDownloadCompatibleModelsButton(engineName string, ret *modelsReturnTarget) {
	sizedIconLabelButton(design.ButtonOutline, design.SizeSM, buttonIconLeading, remixicon.Download, tr("downloads.action.download_compatible_models")).OnClick(func() { s.browseModelsForEngine(engineName, ret); s.notify() })
}
func (s *viewState) speedConfigNoticeAction(reason string) func() {
	if reason == l10n.TR("dashboard.candidate.no_compatible_models_hint") && s.engine != "" && len(s.compatibleModelsForSelectedEngine()) == 0 {
		return func() { s.renderDownloadCompatibleModelsButton(s.engine, s.modelsReturnToBenchmark()) }
	}
	if engineLocked(s.engineState.State) {
		return func() {
			s.dangerIconDestructiveDialog(remixicon.Square, destructiveOption{kind: destructiveStopEngine, label: tr("speed.stop_engine.label"), confirmLabel: tr("speed.stop_engine.confirm"), prompt: tr("speed.stop_engine.prompt"), disabled: s.busy || s.engineState.State == "stopping"}, func() { s.stopEngine(); s.notify() })
		}
	}
	return nil
}
func (s *viewState) renderSweepStartReasonBanner(show bool, reason string) {
	var actions func()
	mdlWhen(show && s.sweepState().mode != sweepModeCombo && reason == l10n.TR("dashboard.candidate.no_compatible_models_hint") && s.engine != "" && len(s.compatibleModelsForSelectedEngine()) == 0, func() {
		actions = func() { s.renderDownloadCompatibleModelsButton(s.engine, s.modelsReturnToBenchmark()) }
	})
	collapseReveal("sweep-start-reason", show, 0, func() {
		noticeBanner(noticeBannerOptions{Key: "sweep-start-reason-notice", Kind: design.StateWarning, Size: bannerCompact, Message: reason, Actions: actions, NoTransition: true})
	})
}
func (s *viewState) renderRemoteBenchmarkMissingAssetsCard(reg core.Registry) {
	action := func() { primaryButton(tr("overview.action.view_recommendations")).OnClick(s.mdlNav("overview")) }
	if len(reg.Engines) > 0 && len(remoteBenchmarkModelOptions(reg)) == 0 {
		targetEngine := pick(len(reg.Engines) == 1, reg.Engines[0].Name, "")
		if _, found := s.findEngineAsset(s.engine); s.engine != "" && found {
			targetEngine = s.engine
		}
		action = func() {
			leadingIconButton(design.ButtonPrimary, remixicon.Download, tr(pick(targetEngine != "", "downloads.action.download_compatible_models", "common.action.download_model"))).OnClick(func() { s.browseModelsForEngine(targetEngine, s.modelsReturnToBenchmark()); s.notify() })
		}
	}
	emptyGuideCard(emptyGuideOptions{Icon: remixicon.Box, Title: tr("dashboard.assets.missing_title"), Description: tr("dashboard.assets.missing_body"), Surface: emptyCard, Action: action})
}
func (s *viewState) modelsCatalogOpts(isRemote bool, node core.NodeSnapshot) unifiedCatalogOpts {
	if isRemote {
		return unifiedCatalogOpts{nodeKey: node.Record.NodeID, targetLabel: s.nodeName(node), rawDeviceJSON: node.DeviceSnapshot.Snapshot, source: &s.nodes.remoteModelSource, isRemote: true, remoteNode: node, remoteAssets: nodeAssetScan(node)}
	}
	st := s.ensureDownloadsUI()
	return unifiedCatalogOpts{nodeKey: "local", targetLabel: tr("models.catalog.local_target"), rawDeviceJSON: s.device.Snapshot, source: &st.modelSource, onSourceChange: st.setDirectModelSource}
}
func (s *viewState) renderLocalUnifiedModelCatalog(st *downloadsUIState) {
	s.renderUnifiedModelCatalog(unifiedCatalogOpts{nodeKey: "local", targetLabel: tr("models.catalog.local_target"), rawDeviceJSON: s.device.Snapshot, source: &st.modelSource, onSourceChange: st.setDirectModelSource})
}
func (s *viewState) renderRemoteUnifiedModelCatalog(node core.NodeSnapshot, assets inferyard.AssetScan) {
	opts := s.modelsCatalogOpts(true, node)
	opts.remoteAssets = assets
	s.renderUnifiedModelCatalog(opts)
}

func (s *viewState) renderUnifiedModelCatalog(opts unifiedCatalogOpts) {
	snap, st := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON), s.ensureModelCatalogUI()
	if len(snap.Families) == 0 {
		if s.isCatalogSpotlightPending(opts) {
			renderCatalogGridSkeleton(opts)
			return
		}
		emptyGuideCard(emptyGuideOptions{Icon: remixicon.Layers, Title: tr("models.catalog.empty_title"), Description: tr(pick(opts.isRemote && !opts.remoteNode.Online, "models.catalog.offline_desc", "models.catalog.empty_desc")), Surface: emptySunken, Action: pick(!opts.isRemote && !s.deviceCollectionBlocked(), func() {
			outlineButton(tr("downloads.starter.redetect")).OnClick(func() { s.refreshDevice(); s.notify() })
		}, (func())(nil))})
		return
	}
	t, querySig := design.TokensOf(), bindSignal(&s.modelLibrary.catalogQuery, false)
	orderState := pageWindowState("catalog-display-order-"+opts.nodeKey, func() catalogDisplayOrderState { return catalogDisplayOrderState{} })
	mdlFillCol(0, func() {
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Justify(style.SpaceBetween), style.Wrap(true), style.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Row().Style(style.Grow(1), style.MinWidth(240), style.MaxWidth(style.Percent(100)), style.Align(style.Center), style.Wrap(true), style.Gap(t.Space.Rel.Tight)).Children(func() {
				ui.Row().Style(style.MinHeight(t.Control.MD), style.Align(style.Center)).Children(func() { heading(tr("library.section.catalog_models"), 2) })
				s.renderCatalogChipGroup("cat-cur-", [][2]string{{"all", "models.catalog.curation.all"}, {"verified", "models.catalog.curation.verified"}, {"pending", "models.catalog.curation.pending"}}, &st.curationFilter, true, false)
				mdlWhen(st.engineFilter == "all" && len(snap.PendingForHardware) > 0, func() {
					inlineButton(design.ButtonOutline, trf("models.catalog.batch.action", "count", len(snap.PendingForHardware))).Style(style.FontFeatures("tnum")).OnClick(func() { st.batchPlanOpen = !st.batchPlanOpen; s.notify() })
				})
			})
			ui.Row().Key("catalog-source-slot-"+opts.nodeKey).Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.MD), style.Align(style.Center)).Children(func() {
				modelSourceSegmented(tr("downloads.models.source_label"), opts.source, "ModelScope", opts.onSourceChange)
			})
		})
		collapseRevealPadded("catalog-batch-panel", st.engineFilter == "all" && st.batchPlanOpen, collapseSpacing{Top: t.Space.Inset.NestedY}, func() { s.renderCatalogPendingBatchPanel(snap, opts) })
		mdlFillCol(0, func() {
			bar := ui.Row().Key("catalog-filter-bar").Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Wrap(true), style.Gap(t.Space.Rel.Tight))
			reservedW := catalogEngineSelectWidth() + t.Space.Rel.Tight
			mdlWhen(st.engineName != "", func() {
				m := design.TactileButtonMetricsFor(design.SizeSM)
				reservedW += min(currentTheme().Rem(16), cachedMeasureTextWidth(s.engineVersionFilterLabel(st.engineName), m.LabelSize, 600, false)+m.IconSize+m.IconGap+tactileButtonHorizontalChrome(design.ButtonSecondary, m)+4) + t.Space.Rel.Tight
			})
			availSearchW := max(float32(120), containerWidth(bar, 0)-reservedW)
			bar.Children(func() {
				ui.Row().Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
					withContainerWidthHint(availSearchW, func() {
						modelCardSearchControl("catalog-models-search", &s.modelLibrary.catalogQuery, tr("models.search.catalog_placeholder")).Style(style.MinWidth(0), style.Shrink(1))
					})
					renderEngineFilterSelect("catalog-engine-select", s.catalogEngineFilterFamilies(opts.nodeKey, snap, st.engineFilter), &st.engineFilter, func(string) { st.engineName, st.batchPlanOpen, s.modelLibrary.catalogPage = "", false, 0 })
					s.renderEngineVersionFilterPill(st.engineName, func() { st.engineName, s.modelLibrary.catalogPage = "", 0; s.notify() })
				})
				hWrapCenter(t.Space.Rel.Tight, func() {
					s.renderCatalogChipGroup("cat-intent-", [][2]string{{"all", "models.catalog.intent.all"}, {"balanced", "models.catalog.intent.balanced"}, {"coding", "models.catalog.intent.coding"}, {"fast", "models.catalog.intent.fast"}, {"quality", "models.catalog.intent.quality"}, {"long_context", "models.catalog.intent.long_context"}}, &st.intentFilter, false, true)
					sweepOptionChip("catalog-only-compat", tr("models.catalog.only_compatible"), &st.onlyCompatible)
				}).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)))
			})
		}).Key("catalog-filter-section-"+opts.nodeKey).Style(style.Padding(t.Space.Inset.NestedY, 0, 0, 0), siblingPositionTransition())
		ui.Dynamic(func() {
			s.modelLibrary.catalogQuery = querySig.Get()
			mdlWhen(s.modelLibrary.catalogQuery != s.modelLibrary.catalogLastQuery, func() { s.modelLibrary.catalogLastQuery, s.modelLibrary.catalogPage = s.modelLibrary.catalogQuery, 0 })
			query := strings.ToLower(strings.TrimSpace(s.modelLibrary.catalogQuery))
			compat, incompat := s.filterCatalogFamilies(snap.Families, st, query, design.ContextLocale())
			hideIncompat := st.onlyCompatible && query == ""
			shown := pick(hideIncompat, compat, append(slices.Clone(compat), incompat...))
			totalShown, hasPrimary, showPrimary := len(shown), false, false
			var primaryFam inferyard.ModelCatalogFamily
			if st.engineFilter != "all" && len(compat) > 0 {
				if idx := slices.IndexFunc(compat, func(f inferyard.ModelCatalogFamily) bool {
					p := s.catalogLaunchFor(f, f.BestVariant)
					return st.engineName == "" || p.ready || p.checking
				}); idx >= 0 {
					primaryFam, showPrimary, hasPrimary = compat[idx], s.modelLibrary.catalogPage == 0, true
					shown = append(slices.Clone(shown[:idx]), shown[idx+1:]...)
				}
			}
			scopeKey := fmt.Sprintf("%s|%s|%s|%s|%s|%t|%s", opts.nodeKey, st.engineFilter, st.engineName, st.intentFilter, st.curationFilter, hideIncompat, query)
			shown = stabilizeCatalogFamilyOrder(orderState, scopeKey, shown)
			mdlFillCol(0, func() {
				collapseRevealPadded("catalog-versions-wrap-"+opts.nodeKey, st.engineFilter != "all", collapseSpacing{Top: t.Space.Inset.NestedY}, func() {
					s.renderEngineVersionSwitcherRow(st.engineFilter, st.engineName, totalShown, func(name string) { st.engineName, s.modelLibrary.catalogPage = name, 0; s.notify() })
				})
				if hasPrimary && len(shown) == 0 {
					collapseRevealPadded("catalog-spotlight-wrap-"+opts.nodeKey, showPrimary, collapseSpacing{Top: t.Space.Inset.NestedY}, func() { s.renderCatalogSpotlightPrimary(primaryFam, opts) })
				} else {
					spotHdr := func() {
						collapseRevealPadded("catalog-spotlight-wrap-"+opts.nodeKey, showPrimary, collapseSpacing{Bottom: t.Space.Inset.NestedY}, func() { s.renderCatalogSpotlightPrimary(primaryFam, opts) })
					}
					mdlFillCol(t.Space.Rel.Tight, func() {
						if len(shown) == 0 {
							reset := func() { s.resetModelSearch(); s.notify() }
							if st.engineFilter == "all" {
								modelCardSearchNoMatch(reset)
							} else {
								strataEmpty := st.engineFilter == inferyard.StrataFamily && s.supportedModelsCount(opts.nodeKey, snap, st.engineFilter, st.engineName) == 0
								emptyGuideCard(emptyGuideOptions{Icon: remixicon.FileSearch, Title: pick(strataEmpty, tr("models.catalog.engine.strata_empty_title"), trf("models.catalog.engine.no_matches", "name", cmp.Or(st.engineName, engineFamilyTitle(st.engineFilter, st.engineFilter)))), Description: pick(strataEmpty, tr("models.catalog.engine.strata_empty_desc"), ""), Surface: emptySunken, Action: func() { ghostButton(tr("models.catalog.browse_all")).OnClick(reset) }})
							}
							return
						}
						cols := modelCardGridColumns(len(shown))
						pageSize := modelCardPageSize(cols)
						pageItems, _, totalPages := paginateModelSlice(shown, &s.modelLibrary.catalogPage, pageSize)
						renderPaginatedModelGrid(paginatedModelGridOpts{"unified-catalog-grid-" + opts.nodeKey, scopeKey, cols, len(pageItems), pageSize, totalPages, spotHdr}, func() {
							for _, fam := range pageItems {
								s.renderCatalogFamilyCard(fam, opts)
							}
						})
						modelCardPaginationBar("unified-catalog-pager-"+opts.nodeKey, &s.modelLibrary.catalogPage, totalPages, len(shown))
					}).Key("unified-catalog-results-"+opts.nodeKey).Style(style.MinHeight(220), style.Padding(t.Space.Inset.NestedY, 0, 0, 0))
				}
				collapseRevealPadded("catalog-unsupported-fold-wrap-"+opts.nodeKey, hideIncompat && len(incompat) > 0, collapseSpacing{Top: t.Space.Inset.NestedY}, func() {
					design.FoldKeyed("catalog-unsupported-fold-"+opts.nodeKey, trf("models.catalog.fold.unsupported", "count", len(incompat)), func() {
						vStack(t.Space.Rel.Atomic, func() {
							for _, fam := range incompat {
								f, v := fam, fam.BestVariant
								hWrap(t.Space.Rel.Tight, func() {
									vGrow(t.Space.Rel.Atomic, func() {
										truncTextMiddle(f.Title, t.Type.Caption, 600, t.Color.FgPrimary, false)
										sub := strings.Join(nonEmptyStrings(f.Params, v.Quantization), " / ")
										mdlIfTip(tertiaryCaption(sub).Style(style.FontFeatures("tnum"), style.MinWidth(0), style.SingleLine(true)), sub, t.Type.Caption)
									}).Style(style.MinWidth(140))
									smBadge(catalogFitReasonText(v.Fit), design.StateNeutral, badgeOutline)
									inlineButton(design.ButtonGhost, tr("models.catalog.drawer.inspect_req")).OnClick(func() { s.openModelFamilyDrawer(opts.nodeKey, f.ID, v.ID); s.notify() })
								}).Key("cat-unsup-"+opts.nodeKey+"-"+f.ID).Style(style.MinWidth(0), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken))
							}
						})
					})
				})
			})
		})
	}).Key("catalog-dir-" + opts.nodeKey)
}

func (s *viewState) renderCatalogChipGroup(keyPrefix string, items [][2]string, target *string, tabularNonAll, wrap bool) {
	t := design.TokensOf()
	pick(wrap, hWrapCenter, hShrink)(t.Space.Rel.Atomic, func() {
		for _, it := range items {
			id, lbl, active := it[0], tr(it[1]), *target == it[0]
			chip := ui.Row().Key(keyPrefix+id).Style(style.Align(style.Center), style.MinHeight(t.Control.XS), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.ControlCompact), style.Radius(t.Radius.Control)).Role(ui.RoleButton).Focusable().Label(lbl).Checked(active)
			applySweepSelectableStyle(chip, active, t.Color.BorderStrong, t.Color.BorderDefault)
			chip.Children(func() {
				ui.Box().Style(style.MinWidth(boldStableWidth(lbl, t.Type.Caption)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
					truncText(lbl, t.Type.Caption, pick(active, 600, 500), pick(active, design.StateScale(design.StateActive).Fg, t.Color.FgSecondary), tabularNonAll && id != "all")
				})
			}).OnClick(func() { *target, s.modelLibrary.catalogPage = id, 0; s.notify() })
		}
	}).Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)))
}
func catalogEngineSelectWidth() float32 {
	t := design.TokensOf()
	maxOptW := cachedMeasureTextWidth(tr("models.catalog.engine.all"), t.Type.Body, 0, false)
	for _, family := range catalogEngineFilterOrder {
		maxOptW = max(maxOptW, cachedMeasureTextWidth(engineFamilyTitle(family, family), t.Type.Body, 0, false))
	}
	return min(float32(180), max(float32(132), float32(math.Ceil(float64(maxOptW)))+62+t.Space.Rel.Tight))
}
func renderEngineFilterSelect(key string, families []string, selected *string, onChange func(string)) {
	t := design.TokensOf()
	opts := []richSelectOption[string]{{Value: "all", Label: tr("models.catalog.engine.all"), Leading: func() { mdlIcon(remixicon.Cpu, 14, t.Color.FgSecondary) }}}
	for _, family := range families {
		fam := family
		opts = append(opts, richSelectOption[string]{Value: fam, Label: engineFamilyTitle(fam, fam), Leading: func() { renderBrandEngineIcon(fam, 14, t.Color.FgPrimary) }})
	}
	ui.Box().Key(key+"-wrap").Style(style.Width(catalogEngineSelectWidth()), style.MaxWidth(style.Percent(100)), style.NoShrink(true)).Children(func() {
		bindSignal(selected, true, onChange)
		renderStudioSelect(studioSelectSpec[string]{Key: key, Name: tr("models.catalog.engine.label"), Selected: selected, Options: opts, MinPopupW: 160, Rich: true})
	})
}
func (s *viewState) catalogEngineFilterFamilies(nodeKey string, snap inferyard.ModelCatalogSnapshot, active string) []string {
	out := make([]string, 0, len(catalogEngineFilterOrder))
	for _, family := range catalogEngineFilterOrder {
		mdlAddIf(&out, family == active || len(snap.Families) == 0 || s.supportedModelsCount(nodeKey, snap, family, "") > 0, family)
	}
	return out
}

func (s *viewState) renderCatalogFamilyCard(fam inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t, locale, v := design.TokensOf(), design.ContextLocale(), fam.BestVariant
	v.Fit = s.catalogLaunchFor(fam, v).fit
	bestEntry, detail := core.CatalogEntryFromVariant(fam, v, locale), currentTheme().Rem(.86)
	links, fitBadgeW := modelCatalogHomepages(bestEntry, catalogSourcePref(opts)), dotBadgeMinWidth(detail, 2*t.Space.Rel.Tight+2, catalogFitLabel("optimal"), catalogFitLabel("fits"), catalogFitLabel("tight"), catalogFitLabel("hybrid"), catalogFitLabel("incompatible"))
	modelCardShellLabeled(cmp.Or(opts.keyPrefix, "cat")+"-fam-"+opts.nodeKey+"-"+fam.ID, fam.Title, s.modelCatalog.drawerOpen && s.modelCatalog.drawerFamilyID == fam.ID, func() {
		ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
			modelIconBox(fam.Title, 32, t.Radius.Control)
			vGrow(t.Space.Rel.Atomic, func() {
				fillRow(t.Space.Rel.Atomic, func() {
					truncTextMiddleNoFocus(fam.Title, t.Type.Body, 600, t.Color.FgPrimary, false).Style(style.Grow(1))
					mdlWhen(len(links) > 0, func() {
						mdlNoShrink(func() { s.modelCardHomepageButtons(modelCatalogTitle(bestEntry), links) }).OnClick(func() {})
					})
				}).Style(style.MinHeight(t.Control.SM))
				fillRow(t.Space.Rel.Atomic, func() {
					renderCatalogCurationBadge(fam.CurationTier)
					smFitBadge(v.Fit.Level).Style(style.MinWidth(fitBadgeW))
					mdlWhen(isHuggingFaceOnlyVariant(v), renderHuggingFaceOnlyBadge)
				}).Style(style.MinHeight(badgeRowMinHeight()))
				fillRow(0, func() {
					meta := strings.Join(nonEmptyStrings(fam.Publisher, fam.Params, fam.Architecture), " / ")
					mdlWhen(meta != "", func() {
						truncTextMiddleNoFocus(meta, detail, 400, t.Color.FgSecondary, true).Style(style.Grow(1), style.MinWidth(0))
					})
				}).Style(style.MinHeight(shellLabelLineHeight()))
			})
		})
		secondaryCaption(cmp.Or(strings.TrimSpace(v.Summary.ForLocale(locale)), fam.Summary.ForLocale(locale))).Style(style.MaxLines(2), style.MinHeight(captionLineHeight()*2))
		ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
			renderCatalogMemoryBar(v.Fit)
			sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
				fillRow(t.Space.Rel.Tight, func() {
					vGrow(t.Space.Rel.Atomic, func() {
						truncTextMiddleNoFocus(v.Quantization, t.Type.Caption, 600, t.Color.FgPrimary, false).Style(style.Width(style.Fill))
						fillRow(t.Space.Rel.Tight, func() {
							ui.Text(starterEngineLabel(core.CatalogVariantEngineFamily(v))).Style(style.FontSize(detail), style.FontWeight(500), style.TextColor(t.Color.FgSecondary), style.NoShrink(true), style.SingleLine(true))
							mutedNum(catalogHumanSize(v.DownloadBytes)).Style(style.FontSize(detail), style.NoShrink(true), style.SingleLine(true))
							truncTextMiddleNoFocus(catalogFitReasonText(v.Fit), detail, 400, t.Color.FgTertiary, false).Style(style.Grow(1), style.MinWidth(0))
						})
					})
					ui.Column().Style(style.Align(style.End), style.NoShrink(true), style.Gap(t.Space.Rel.Atomic), style.MinHeight(captionLineHeight()*2)).Children(func() {
						if v.Evidence != nil && v.Evidence.Passed != nil && v.Evidence.Total != nil {
							truncTextNoFocus(fmt.Sprintf("%d/%d", *v.Evidence.Passed, *v.Evidence.Total), t.Type.Caption, 600, t.Color.FgPrimary, true)
							mdlWhen(v.Evidence.SpeedTPS != nil, func() { mutedNum(compactCatalogSpeed(v)).Style(style.FontSize(detail), style.SingleLine(true)) })
						} else {
							secondaryCaption(tr("models.catalog.unmeasured")).Style(style.SingleLine(true))
							tertiaryCaption("—").Style(style.SingleLine(true))
						}
					})
				})
			})
		})
		fillRow(t.Space.Rel.Tight, func() {
			ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				truncTextNoFocus(joinParts(nonEmptyStrings(trf("models.catalog.variants_count", "count", len(fam.Variants)), pick(v.DownloadBytes > 0, catalogHumanSize(v.DownloadBytes), ""))), t.Type.Caption, 500, t.Color.FgSecondary, true).Style(style.MinWidth(0))
				mdlIcon(remixicon.ChevronRight, 13, t.Color.FgTertiary).Role(ui.RoleNone)
			})
			mdlNoShrink(func() { s.renderCatalogVariantCTAWithKey(fam, v, opts, true, "") }).OnClick(func() {})
		})
	}).Role(ui.RoleGroup).Focusable().Label(trf("models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants))).Style(style.Cursor(style.CursorPointer)).OnClick(func() { s.openModelFamilyDrawer(opts.nodeKey, fam.ID, v.ID); s.notify() })
}
func catalogSourcePref(opts unifiedCatalogOpts) string {
	if opts.source != nil && strings.TrimSpace(*opts.source) != "" {
		return *opts.source
	}
	return "huggingface"
}
func isPolystrataCatalogEntry(entry core.CatalogEntry) bool {
	return entry.Format == "strata_pack" || strings.TrimSpace(entry.PolystrataFamily) != ""
}
func catalogPreferredURL(entry core.CatalogEntry, sourcePref string) string {
	return pick(entry.ModelScopeOnly() || (sourcePref == "modelscope" && entry.MirrorURL != ""), entry.MirrorURL, entry.URL)
}
func starterOptionFromVariant(v inferyard.ModelCatalogVariant, locale string) starterOption {
	strPtr := func(s string) *string { return pick(s != "", &s, (*string)(nil)) }
	return starterOption{Engine: core.CatalogVariantEngineFamily(v), Backend: v.Fit.Backend, ModelID: v.ID, ModelTitle: v.Title.ForLocale(locale), Family: strPtr(v.PolystrataFamily), Size: strPtr(v.PolystrataModel), ModelFormat: v.Format, RecommendedContext: v.RecommendedContext, RecommendedArgs: slices.Clone(v.RecommendedArgs)}
}
func (s *viewState) renderCatalogVariantCTAWithKey(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, opts unifiedCatalogOpts, compact bool, ctaKey string) {
	t, entry, sourcePref := design.TokensOf(), core.CatalogEntryFromVariant(fam, v, design.ContextLocale()), catalogSourcePref(opts)
	var req core.NodeDownloadStartRequest
	activeURL, defaultKey, downloading, disabled := "", "cat-dl-local-"+entry.ID, false, false
	if opts.isRemote {
		req = remoteCatalogModelRequest(entry, sourcePref)
		downloading, defaultKey = remoteDownloadInFlight(opts.remoteNode, req.Title, req.SourceURL), "cat-dl-remote-"+opts.nodeKey+"-"+entry.ID
		disabled = downloading || !opts.remoteNode.Online || s.busy || req.SourceURL == ""
	} else {
		activeURL, downloading = catalogPreferredURL(entry, sourcePref), s.isModelEntryDownloading(entry)
		disabled = downloading || s.busy || (activeURL == "" && !isPolystrataCatalogEntry(entry))
	}
	rowAttrs := []style.Attr{style.NoShrink(true), style.MinHeight(pick(compact, t.Control.SM, t.Control.MD)), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)}
	mdlWhen(compact, func() {
		m := design.TactileButtonMetricsFor(design.SizeSM)
		measureSM := func(lbl string) float32 {
			return float32(math.Ceil(float64(cachedMeasureTextWidth(lbl, m.LabelSize, 600, false)))) + tactileButtonHorizontalChrome(design.ButtonSecondary, m) + 2
		}
		rowAttrs = append(rowAttrs, style.MinWidth(max(measureSM(tr("downloads.action.download")), measureSM(tr("downloads.action.downloading")), dotBadgeMinWidth(currentTheme().Rem(.86), 2*t.Space.Rel.Tight+2, tr("downloads.badge.installed")))))
	})
	ui.Row().Style(rowAttrs...).Children(func() {
		if !downloading {
			installed := false
			if s.remoteView() || s.catalogEngineFilterActive() {
				if plan := s.catalogLaunchFor(fam, v); plan.installed || (!s.remoteView() && s.isModelEntryDownloaded(entry)) {
					if !compact && plan.canLaunch() {
						svc, running := s.findRunningServiceByModelEngine(plan.model.Name, plan.engine.Name)
						s.renderInstalledServiceActions(svc, running, func(cfg bool) {
							s.modelCatalog.drawerOpen = false
							s.launchStarterPair(plan.opt, plan.model, plan.engine, cfg)
							s.notify()
						})
						return
					}
					installed = true
				}
			} else if opt := starterOptionFromVariant(v, design.ContextLocale()); s.isStarterOptionInstalled(opt) {
				if !compact {
					s.renderStarterInstalledCTAs(opt)
					return
				}
				installed = true
			} else {
				installed = slices.ContainsFunc(s.registry.Models, func(m core.ModelAsset) bool {
					return entry.URL != "" && (m.SourceURL == entry.URL || (entry.MirrorURL != "" && m.SourceURL == entry.MirrorURL))
				})
			}
			if installed {
				smBadge(tr("downloads.badge.installed"), design.StateSuccess, badgeSoft)
				return
			}
		}
		lbl := pick(!compact && !downloading && entry.Bytes > 0, trf("models.catalog.spot.download_size", "size", catalogHumanSize(entry.Bytes)), tr(pick(downloading, "downloads.action.downloading", "downloads.action.download")))
		btn := morphingLabelButton(cmp.Or(ctaKey, defaultKey), pick(downloading || compact, design.ButtonSecondary, design.ButtonPrimary), pick(compact, design.SizeSM, design.SizeMD), lbl).Style(style.AlignSelf(style.Center)).Label(trf("downloads.model_drawer.download_this_label", "id", entry.ID)).Disabled(disabled)
		mdlWhen(!downloading, func() {
			btn.OnClick(func() {
				s.modelCatalog.drawerOpen = false
				mdlWhen(opts.isRemote || isPolystrataCatalogEntry(entry) || activeURL != "", func() {
					model := core.CatalogVariantModel(fam, v)
					s.requestModelDownload(catalogDownloadIntent(opts.isRemote, opts.remoteNode, entry, &model, core.CatalogVariantEngineFamily(v), sourcePref, activeURL, req))
				})
				s.notify()
			})
		})
	})
}
func (s *viewState) openModelFamilyDrawer(nodeKey, familyID, variantID string) {
	st := s.ensureModelCatalogUI()
	st.drawerOpen, st.drawerNodeKey, st.drawerFamilyID, st.drawerVariantID = true, nodeKey, familyID, variantID
}
func (s *viewState) renderCatalogPendingBatchPanel(snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	t := design.TokensOf()
	sunkenColumn(t.Space.Inset.NestedX, t.Space.Inset.NestedX, t.Space.Rel.Tight, func() {
		hWrap(t.Space.Rel.Tight, func() {
			vGrow(t.Space.Rel.Atomic, func() {
				heading(trf("models.catalog.batch.heading", "target", opts.targetLabel), 3)
				secondaryCaption(tr("models.catalog.batch.sub"))
			}).Style(style.MinWidth(220))
			mdlWhen(len(snap.PendingForHardware) > 0, func() {
				cmd := fmt.Sprintf("inferyard catalog plan-matrix --node %s --out pending-matrix.json", opts.nodeKey)
				primaryButton(tr("models.catalog.batch.copy_cmd")).Style(style.AlignSelf(style.Center)).OnClick(func() { s.copyDownloadText(tr("models.catalog.batch.copy_cmd"), cmd); s.notify() })
			})
		})
		if len(snap.PendingForHardware) == 0 {
			tertiaryCaption(tr("models.catalog.batch.empty"))
			return
		}
		sizeColW := tabularSampleWidth("999.99 MiB", t.Type.ShellDetail, 400)
		vStack(0, func() {
			mdlDivList(snap.PendingForHardware, func(item inferyard.ModelCatalogPendingItem) {
				hWrap(t.Space.Rel.Tight, func() {
					truncTextMiddle(item.FamilyTitle, t.Type.Caption, 600, t.Color.FgPrimary, false).Style(style.MinWidth(min(float32(120), cachedMeasureTextWidth(item.FamilyTitle, t.Type.Caption, 600, false)+2)), style.MaxWidth(style.Percent(100)))
					smBadge(item.Quantization, design.StateNeutral, badgeSoft)
					smBadge(item.Engine, design.StateNeutral, badgeSoft)
					mdlGrow()
					smFitBadge(item.Fit.Level)
					ui.Row().Style(style.Width(sizeColW), style.NoShrink(true), style.Justify(style.End), style.Align(style.Center)).Children(func() {
						mutedNum(catalogHumanSize(item.DownloadBytes)).Style(style.FontSize(t.Type.ShellDetail), style.NoShrink(true), style.SingleLine(true))
					})
				}).Key("batch-item-"+item.ArtifactID).Style(style.MinWidth(0), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlY))
			})
		})
	})
}

func (s *viewState) renderModelFamilyDrawer() {
	st, opts := s.ensureModelCatalogUI(), s.modelsCatalogOpts(s.remoteView(), s.activeNode())
	var snap inferyard.ModelCatalogSnapshot
	var fam inferyard.ModelCatalogFamily
	found := false
	if st.drawerOpen && st.drawerFamilyID != "" {
		snap = s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)
		if fam, found = findCatalogFamily(snap.Families, st.drawerFamilyID); found {
			filter := pick(s.selected == "models" && s.modelsTab == modelsTabDownloadable, st, &modelCatalogUIState{engineFilter: "all", intentFilter: "all", curationFilter: "all"})
			compat, excluded := s.filterCatalogFamilies([]inferyard.ModelCatalogFamily{fam}, filter, "", "")
			fam, found = findCatalogFamily(append(compat, excluded...), st.drawerFamilyID)
		}
	}
	if !found || len(fam.Variants) == 0 {
		st.drawerOpen = false
		title := tr("models.catalog.drawer.title")
		drawer(&st.drawerOpen, drawerOptions{Label: title, Title: title}, nil)
		return
	}
	sel := fam.BestVariant
	if idx := slices.IndexFunc(fam.Variants, func(v inferyard.ModelCatalogVariant) bool { return v.ID == st.drawerVariantID }); idx >= 0 {
		sel = fam.Variants[idx]
	}
	t, locale, detailSize := design.TokensOf(), design.ContextLocale(), currentTheme().Rem(.86)
	links := modelCatalogHomepages(core.CatalogEntryFromVariant(fam, sel, locale), catalogSourcePref(opts))
	drawer(&st.drawerOpen, drawerOptions{
		Label: fam.Title, Title: fam.Title, Subtitle: joinParts(nonEmptyStrings(fam.Publisher, fam.Params, fam.Architecture)),
		ID: sel.ID, CopyableID: true, ScrollKey: "unified-family-drawer-scroll", Width: 460,
		HeaderTools: func() { s.modelCardHomepageButtons(fam.Title, links) },
		Footer: func() {
			button(tr("common.close")).Style(style.AlignSelf(style.Center)).OnClick(func() { st.drawerOpen = false; s.notify() })
			mdlGrow()
			s.renderCatalogVariantCTAWithKey(fam, sel, opts, false, "family-drawer-cta")
		},
	}, func(ui.Element) {
		vStack(t.Space.Rel.Section, func() {
			vStack(t.Space.Rel.Atomic, func() {
				hRow(0, func() { renderCatalogCurationBadge(sel.CurationTier) })
				prettyText(fam.Summary.ForLocale(locale))
				renderCatalogMemoryBar(s.catalogLaunchFor(fam, sel).fit)
				collapseReveal("catalog-drawer-hf-only", isHuggingFaceOnlyVariant(sel), 0, func() { compactNotice(design.StateWarning, tr("downloads.model_drawer.hf_only_notice")) })
			})
			vStack(t.Space.Rel.Tight, func() {
				heading(tr("models.catalog.drawer.variants_heading"), 3)
				cardInsetWell(mdlFillCol(0, func() {
					mdlDivList(fam.Variants, func(v inferyard.ModelCatalogVariant) {
						plan := s.catalogLaunchFor(fam, v)
						v.Fit = plan.fit
						row, vid := mdlWellRow("fam-dw-var-"+v.ID, v.Quantization+" "+v.Engine, v.ID == sel.ID), v.ID
						var quantEl, detailEl ui.Element
						hasEv := v.Evidence != nil && v.Evidence.Passed != nil && v.Evidence.Total != nil && v.Evidence.SpeedTPS != nil
						detailText := catalogFitReasonText(v.Fit)
						mdlWhen(hasEv, func() {
							detailText = fmt.Sprintf("%d/%d  %s", *v.Evidence.Passed, *v.Evidence.Total, compactCatalogSpeed(v))
						})
						row.OnClick(func() { st.drawerVariantID = vid; s.notify() }).Children(func() {
							ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
								ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
									quantEl = truncTextMiddleNoFocus(v.Quantization, t.Type.Body, 600, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
									smBadge(starterEngineLabel(core.CatalogVariantEngineFamily(v)), design.StateNeutral, badgeSoft)
									mdlWhen(v.ID == fam.BestVariant.ID && !plan.missingSource && plan.fit.Level != "incompatible", func() { smBadge(tr("models.catalog.drawer.recommended"), design.StateInfo, badgeSoft) })
									mdlWhen(isHuggingFaceOnlyVariant(v), renderHuggingFaceOnlyBadge)
								})
								mdlNoShrink(func() { smFitBadge(v.Fit.Level) })
							})
							hWrap(t.Space.Rel.Tight, func() {
								hShrink(t.Space.Rel.Tight, func() {
									mutedNum(catalogHumanSize(v.DownloadBytes)).Style(style.FontSize(detailSize), style.SingleLine(true))
									mdlWhen(v.RecommendedContext > 0, func() {
										mutedNum(starterContextShort(v.RecommendedContext)).Style(style.FontSize(detailSize), style.SingleLine(true))
									})
								})
								mdlGrow()
								detailEl = truncTextNoFocus(detailText, detailSize, 400, pick(hasEv, t.Color.FgSecondary, t.Color.FgTertiary), hasEv).Style(style.MaxWidth(style.Percent(100)))
							}).Style(style.MinWidth(0))
						})
						var rowTips []string
						appendTruncatedTip(&rowTips, quantEl, v.Quantization, t.Type.Body, 600)
						mdlWhen(detailText != "", func() { appendTruncatedTip(&rowTips, detailEl, detailText, detailSize, 400) })
						mdlTip(row, strings.Join(rowTips, "\n"))
					})
				}))
			}).Key("fam-drawer-variants").Style(siblingPositionTransition())
			collapseReveal("catalog-drawer-args", len(sel.RecommendedArgs) > 0, t.Space.Rel.Atomic, func() {
				heading(tr("models.catalog.drawer.args_heading"), 3)
				sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
					ui.Text(sel.Engine+" "+strings.Join(sel.RecommendedArgs, " ")).Style(style.Font("monospace"), style.FontSize(t.Type.ShellDetail), style.TextColor(t.Color.FgSecondary), style.FontFeatures("tnum"), style.MinWidth(0)).Selectable()
				})
			})
			s.renderDrawerCommunityBenchmarks(sel.ID, snap.Hardware.GPULabel)
		})
	})
}

func (plan catalogLaunch) canLaunch() bool {
	return plan.installed && plan.ready && plan.fit.Level != "incompatible"
}
func (plan catalogLaunch) engineLabel() string {
	return pick(plan.engine.Name == "", starterEngineLabel(plan.opt.Engine), strings.Join(nonEmptyStrings(modelEngineLabel(plan.engine), core.EngineDisplayVersion(plan.engine)), " "))
}
func (s *viewState) catalogLaunchFor(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant) catalogLaunch {
	mdlWhen(!v.Evidence.UsableForRecommendation(), func() { v = v.ForRun(v.Engine, v.Fit.Backend, v.RecommendedContext) })
	entry, opt, reg := core.CatalogEntryFromVariant(fam, v, "en"), starterOptionFromVariant(v, "en"), s.activeRegistry()
	var m core.ModelAsset
	var installed bool
	if isPolystrataCatalogEntry(entry) && !s.remoteView() {
		m, installed = s.matchPolystrataStarterModel(reg, opt, true)
	} else {
		eURL := pick(isPolystrataCatalogEntry(entry), remoteCatalogModelRequest(entry, s.nodes.remoteModelSource).SourceURL, entry.URL)
		if idx := slices.IndexFunc(reg.Models, func(x core.ModelAsset) bool {
			return x.Available && x.Format == entry.Format && x.SourceURL != "" && (x.SourceURL == eURL || x.SourceURL == entry.MirrorURL)
		}); idx >= 0 {
			m, installed = reg.Models[idx], true
		} else if u, err := url.Parse(eURL); err == nil {
			m, installed = pick(entry.Format == "directory", matchDirectoryStarterByRepo, matchSingleFileStarterByBase)(reg, u)
		}
	}
	mdlWhen(!installed, func() { m = core.CatalogVariantModel(fam, v) })
	engines := s.catalogFilterEngines(&modelCatalogUIState{engineFilter: opt.Engine, engineName: pick(s.catalogEngineFilterActive(), s.modelCatalog.engineName, "")})
	if installed && !s.catalogEngineFilterActive() {
		if cand, ok := s.findEngineAsset(s.selectedModelEngine(m, s.standaloneEngineOptionsFor(m, s.modelEngineEvidence(m).AtContext(s.starterContext(opt, m))))); ok {
			engines = []core.EngineAsset{s.engineAssetForCompat(cand)}
		}
	}
	eng, ok := catalogVariantEngine(m, opt.Engine, opt.Backend, engines, s.activeTargetIsDarwin())
	ready := ok && eng.Name != "" && s.isStandaloneEngineUsable(eng)
	checking := ok && eng.Name != "" && !ready && !s.remoteView() && s.isEngineChecking(eng.Name)
	if !ok {
		eng = core.EngineAsset{Family: opt.Engine}
	} else if ready || checking {
		v = catalogVariantForEngine(v, eng)
		opt = starterOptionFromVariant(v, "en")
	}
	opt.RecommendedContext = s.starterContext(opt, m)
	mdlWhen(v.RecommendedContext != opt.RecommendedContext && (v.RecommendedContext > 0 || v.Evidence != nil), func() { v = v.ForRun(v.Engine, v.Fit.Backend, opt.RecommendedContext) })
	plan := catalogLaunch{variant: v, model: m, engine: eng, opt: opt, installed: installed, ready: ready, checking: checking, fit: v.Fit, missingSource: !installed && s.remoteView() && remoteCatalogModelRequest(entry, s.nodes.remoteModelSource).SourceURL == ""}
	if installed && ready {
		rec := s.modelEngineEvidence(m).AtContext(opt.RecommendedContext).RecommendationRecord(eng)
		plan.localSpeed = rec.TokensPerSecond
		mdlWhen(rec.Measurement != nil, func() {
			plan.variant.Evidence, plan.variant.ReferenceOnly, plan.variant.CurationTier = rec.Measurement, false, "verified"
		})
	}
	applyBudget := func(budget core.ServiceMemoryBudget) inferyard.ModelCatalogFit {
		fit := v.Fit
		if budget.Known {
			fit = v.HardwareFit()
			fit.Backend = v.Fit.Backend
			mdlWhen(fit.UsesVRAMBudget() && fit.MemCapBytes > 0 && budget.TotalGB > roundUIMemoryGB(float64(fit.MemCapBytes)/uiBytesPerGiB), func() {
				budget.RemainingGB = min(budget.RemainingGB, roundUIMemoryGB(float64(v.Fit.MemCapBytes)/uiBytesPerGiB))
			})
		}
		return catalog.WithLaunchBudget(fit, budget.EstimatedGB, budget.RemainingGB, budget.Known)
	}
	if !installed && (v.Fit.Level == "hybrid" || isPolystrataCatalogEntry(entry)) {
		if budget := s.memorySummaryForPool(s.localHardwareMemoryBudget(true)); budget.Known {
			budget.EstimatedGB, budget.Enough = v.EstimatedLaunchGB(), v.EstimatedLaunchGB() <= budget.RemainingGB
			plan.fit = applyBudget(budget)
		}
		return plan
	}
	mem := m.EffectiveMemoryBytes()
	mdlWhen(mdlPosInt64(mem) == 0, func() { mem = &v.DownloadBytes })
	budget, _, _ := s.modelMemoryBudget(mem, pick(installed, m.Name, ""), eng.Name, opt.RecommendedContext, pick(opt.Backend == "cpu", new(int), (*int)(nil)), core.ExtraArgsKVFactor(opt.Engine, opt.RecommendedArgs))
	plan.fit = applyBudget(budget)
	return plan
}
func (s *viewState) renderCatalogNextAction(fam inferyard.ModelCatalogFamily, v inferyard.ModelCatalogVariant, opts unifiedCatalogOpts, plan catalogLaunch) {
	ctaKey := "spot-next-cta-" + opts.nodeKey
	if !plan.installed {
		s.renderCatalogVariantCTAWithKey(fam, v, opts, false, ctaKey)
		return
	}
	if !plan.ready {
		if plan.checking {
			morphingLabelButton(ctaKey, design.ButtonSecondary, design.SizeMD, tr("engine.badge.checking")).Disabled(true)
			return
		}
		ch := s.modelEngineChoices(plan.model, s.modelEngineInventory(s.activeRegistry().Engines))
		for _, build := range ch.install {
			if build.Family == plan.opt.Engine && (!s.catalogEngineFilterActive() || s.modelCatalog.engineName == "") {
				engLabel := modelEngineLabel(build)
				mdlTipVis(morphingLabelButton(ctaKey, design.ButtonPrimary, design.SizeMD, trf("models.card.install_engine", "engine", engLabel)).Label(trf("models.card.install_engine_label", "engine", engLabel, "model", plan.model.Name)).Disabled(!s.activeNodeOnline() || s.busy), computeBackendChoiceLabel(engLabel+" "+core.EngineDisplayVersion(build), build.Backend)).OnClick(func() { s.openModelEngineInstall(build, ch.releases[build.Name]); s.notify() })
				return
			}
		}
		morphingLabelButton(ctaKey, design.ButtonSecondary, design.SizeMD, tr(pick(ch.checking, "engine.badge.checking", "models.catalog.spot.check_engine"))).Disabled(ch.checking).OnClick(s.mdlNav("engines"))
		return
	}
	if runningSvc, running := s.findRunningServiceByModelEngine(plan.model.Name, plan.engine.Name); running {
		hCenter(design.TokensOf().Space.Rel.Tight, func() {
			outlineButton(tr("overview.rec.action.view_service")).OnClick(s.mdlNav("services"))
			morphingLabelButton(ctaKey, design.ButtonPrimary, design.SizeMD, tr("models.serve.action.chat")).Disabled(runningSvc.State != "running" || s.busy || s.chatTargetSwitchBlocked(s.chatServiceTargetID(runningSvc))).OnClick(func() { s.openChatForService(runningSvc); s.notify() })
		})
		return
	}
	morphingLabelButton(ctaKey, design.ButtonPrimary, design.SizeMD, trf("models.card.launch", "engine", modelEngineLabel(plan.engine))).Disabled(s.busy || !s.activeNodeOnline()).OnClick(func() { s.launchStarterPair(plan.opt, plan.model, plan.engine, true); s.notify() })
}

func (s *viewState) filterCatalogFamilies(families []inferyard.ModelCatalogFamily, st *modelCatalogUIState, query, locale string) (compatible, excluded []inferyard.ModelCatalogFamily) {
	engines, targetDarwin := s.catalogFilterEngines(st), s.activeTargetIsDarwin()
	var candidates []inferyard.ModelCatalogFamily
	for _, fam := range families {
		projected, ok := catalogFamilyForEngineOnPlatform(fam, st.engineFilter, engines, targetDarwin)
		if !ok {
			continue
		}
		variants := projected.Variants
		mdlWhen(len(variants) == 0 && projected.BestVariant.ID != "", func() { variants = []inferyard.ModelCatalogVariant{projected.BestVariant} })
		projected.Variants = make([]inferyard.ModelCatalogVariant, 0, len(variants))
		for _, v := range variants {
			mdlWhen(st.intentFilter == "long_context", func() { v = v.ForRun(v.Engine, v.Fit.Backend, catalog.LongContext) })
			plan := s.catalogLaunchFor(projected, v)
			if plan.missingSource || (st.intentFilter == "long_context" && plan.opt.RecommendedContext < catalog.LongContext) {
				continue
			}
			v = plan.variant
			v.Fit, v.Ready = plan.fit, plan.canLaunch()
			mdlAddIf(&projected.Variants, v.MatchesFilters(projected.Intents, projected.MaxContext, st.intentFilter, st.curationFilter), v)
		}
		if len(projected.Variants) == 0 {
			continue
		}
		projected.BestVariant = projected.Variants[0]
		mdlAddIf(&candidates, query == "" || strings.Contains(strings.ToLower(projected.Title+" "+projected.Publisher+" "+projected.Architecture+" "+projected.Params+" "+projected.Summary.ForLocale(locale)), query) || slices.ContainsFunc(projected.Variants, func(v inferyard.ModelCatalogVariant) bool {
			return strings.Contains(strings.ToLower(v.ID+" "+v.Title.ForLocale(locale)+" "+v.Engine+" "+starterEngineLabel(core.CatalogVariantEngineFamily(v))+" "+v.Quantization), query)
		}), projected)
	}
	for _, fam := range catalog.RankModels(candidates, st.intentFilter) {
		dst := pick(fam.BestVariant.Fit.Level == catalog.FitIncompatible, &excluded, &compatible)
		*dst = append(*dst, fam)
	}
	return compatible, excluded
}
func (s *viewState) launchableSpotlight(snap inferyard.ModelCatalogSnapshot) inferyard.ModelCatalogSnapshot {
	snap.Families, _ = s.filterCatalogFamilies(snap.Families, &modelCatalogUIState{engineFilter: "all", intentFilter: "all", curationFilter: "all"}, "", "")
	snap.Spotlight = catalog.BuildSpotlight(snap.Families)
	return snap
}
func stabilizeCatalogFamilyOrder(st *catalogDisplayOrderState, scopeKey string, families []inferyard.ModelCatalogFamily) []inferyard.ModelCatalogFamily {
	if st == nil || len(families) <= 1 {
		return families
	}
	byID, out := make(map[string]inferyard.ModelCatalogFamily, len(families)), make([]inferyard.ModelCatalogFamily, 0, len(families))
	if st.scopeKey != scopeKey || len(st.order) == 0 {
		st.scopeKey, out = scopeKey, families
	} else {
		for _, f := range families {
			byID[f.ID] = f
		}
		for _, id := range st.order {
			if f, ok := byID[id]; ok {
				out = append(out, f)
				delete(byID, id)
			}
		}
		for _, f := range families {
			if _, ok := byID[f.ID]; ok {
				out = append(out, f)
				delete(byID, f.ID)
			}
		}
	}
	st.order = make([]string, len(out))
	for i, f := range out {
		st.order[i] = f.ID
	}
	return out
}
func (s *viewState) recommendedEngineFamilies() map[string]bool {
	ids, raw := map[string]bool{}, s.activeDevice().Snapshot
	snap := s.modelCatalogSnapshotFor(s.activeNodeID(), raw)
	if snap.Hardware.RAMTotalBytes == 0 && snap.Hardware.VRAMBytes == 0 {
		if rec, ok := core.ParseStarterRecommendation(raw); ok {
			for _, opt := range starterOptions(rec) {
				ids[opt.Engine] = true
			}
		}
		return ids
	}
	live := s.launchableSpotlight(snap)
	picks := live.Spotlight.SidePicks
	mdlWhen(live.Spotlight.Primary != nil, func() { picks = append([]inferyard.ModelCatalogSpotlightPick{*live.Spotlight.Primary}, picks...) })
	for _, p := range picks {
		if fam, ok := findCatalogFamily(live.Families, p.FamilyID); ok {
			ids[core.CatalogVariantEngineFamily(fam.BestVariant)] = true
		}
	}
	return ids
}
func findCatalogFamily(families []inferyard.ModelCatalogFamily, id string) (inferyard.ModelCatalogFamily, bool) {
	if idx := slices.IndexFunc(families, func(f inferyard.ModelCatalogFamily) bool { return f.ID == id }); idx >= 0 {
		return families[idx], true
	}
	return inferyard.ModelCatalogFamily{}, false
}
func (s *viewState) renderOverviewModelSpotlight(isRemote bool, node core.NodeSnapshot) {
	opts := s.modelsCatalogOpts(isRemote, node)
	opts.showBrowseAll = true
	s.renderCatalogSpotlight(s.launchableSpotlight(s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)), opts)
}
func (s *viewState) isCatalogSpotlightPending(opts unifiedCatalogOpts) bool {
	return s.ensureModelCatalogUI().loadingHashes[opts.nodeKey] != "" || pick(opts.isRemote, opts.remoteNode.Online && s.nodeChecking(opts.nodeKey), s.device.Refreshing)
}

func mdlSkelBars(bars ...[2]float32) {
	t := design.TokensOf()
	for _, b := range bars {
		ui.Box().Style(style.Width(b[0]), style.Height(b[1]), style.Radius(t.Radius.XS), style.Background(t.Color.Sunken))
	}
}
func mdlSkelBox(w, h, r float32) {
	ui.Box().Style(style.Width(w), style.Height(h), style.NoShrink(true), style.Radius(r), style.Background(design.TokensOf().Color.Sunken))
}
func mdlSkelCard(key string, minH, gap float32, fn func()) {
	t := design.TokensOf()
	design.ApplyMaterial(ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(minH), style.Gap(gap), style.Padding(t.Card.PaddingY, t.Card.PaddingX)), design.MaterialCard).Children(fn)
}
func renderCatalogSpotlightSkeleton(opts unifiedCatalogOpts) {
	t := design.TokensOf()
	mdlWhen(!opts.hideHeading || opts.showBrowseAll, func() {
		fillRow(0, func() {
			mdlSkelBars([2]float32{180, 18})
			mdlWhen(opts.showBrowseAll, func() { mdlSkelBars([2]float32{96, 20}) })
		}).Style(style.MinHeight(t.Control.SM), style.Justify(style.SpaceBetween))
	})
	mdlSkelCard("spot-skeleton-primary-"+opts.nodeKey, 230, t.Space.Rel.Tight, func() {
		hRow(0, func() { mdlSkelBars([2]float32{160, 14}, [2]float32{84, 22}) }).Style(style.Justify(style.SpaceBetween))
		hRow(t.Space.Rel.Group, func() {
			mdlSkelBox(42, 42, t.Radius.Control)
			vGrow(t.Space.Rel.Atomic, func() { mdlSkelBars([2]float32{200, 18}, [2]float32{140, 13}) })
		})
		mdlSkelBars([2]float32{240, 13})
		ui.Box().Style(style.Width(style.Fill), style.Height(54), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken))
		hRow(0, func() { mdlSkelBars([2]float32{160, 14}, [2]float32{128, t.Control.MD}) }).Style(style.Justify(style.SpaceBetween))
	})
	sideRowH := max(float32(50), singleLineTextHeight(t.Type.Body)+captionLineHeight()+t.Space.Rel.Tight*2+2)
	design.ApplyMaterial(mdlFillCol(0, func() {
		mdlDivList([]int{0, 1, 2}, func(i int) {
			fillRow(t.Space.Rel.Tight, func() {
				mdlSkelBox(28, 28, t.Radius.Control)
				vGrow(t.Space.Rel.Atomic, func() { mdlSkelBars([2]float32{140, 14}, [2]float32{180, 11}) })
				mdlSkelBars([2]float32{96, 13}, [2]float32{56, 13})
			}).Key(fmt.Sprintf("spot-skeleton-side-%s-%d", opts.nodeKey, i)).Style(style.MinHeight(sideRowH), style.Padding(t.Space.Inset.NestedY, t.Card.PaddingX))
		})
	}).Key("spot-skeleton-sides-"+opts.nodeKey), design.MaterialCard)
}
func renderCatalogGridSkeleton(opts unifiedCatalogOpts) {
	t, cols := design.TokensOf(), modelCardGridColumns(6)
	vStack(t.Space.Rel.Tight, func() {
		fillRow(t.Space.Rel.Tight, func() {
			hCenter(t.Space.Rel.Tight, func() { mdlSkelBars([2]float32{150, 20}, [2]float32{72, 24}, [2]float32{72, 24}) })
			mdlSkelBars([2]float32{200, t.Control.MD})
		}).Style(style.MinHeight(t.Control.MD), style.Justify(style.SpaceBetween))
		fillRow(t.Space.Rel.Tight, func() { mdlSkelBars([2]float32{240, t.Control.MD}, [2]float32{140, t.Control.MD}) }).Style(style.MinHeight(t.Control.MD))
		ui.Box().Key("catalog-skeleton-grid-"+opts.nodeKey).Style(style.Width(style.Fill), style.Columns(style.Repeat(cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() {
			for i := range cols * 2 {
				mdlSkelCard(fmt.Sprintf("catalog-skeleton-card-%s-%d", opts.nodeKey, i), 230, t.Space.Rel.Group, func() {
					ui.Row().Style(style.Width(style.Fill), style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
						mdlSkelBox(32, 32, t.Radius.Control)
						vGrow(t.Space.Rel.Atomic, func() { mdlSkelBars([2]float32{150, 16}, [2]float32{120, 14}) })
					})
					mdlSkelBars([2]float32{200, 14})
					ui.Box().Style(style.Width(style.Fill), style.Height(52), style.Radius(t.Radius.Control), style.Background(t.Color.Sunken))
					hRow(0, func() { mdlSkelBars([2]float32{76, 24}, [2]float32{88, 28}) }).Style(style.Justify(style.SpaceBetween))
				})
			}
		})
	}).Key("catalog-grid-skeleton-" + opts.nodeKey)
}

func (s *viewState) renderCatalogSpotlight(snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	var primaryFam inferyard.ModelCatalogFamily
	hasPrimary := false
	mdlWhen(snap.Spotlight.Primary != nil, func() { primaryFam, hasPrimary = findCatalogFamily(snap.Families, snap.Spotlight.Primary.FamilyID) })
	t, prefix := design.TokensOf(), cmp.Or(opts.keyPrefix, "overview")
	collapseReveal(prefix+"-spotlight-"+opts.nodeKey, hasPrimary || s.isCatalogSpotlightPending(opts), t.Space.Rel.Tight, func() {
		mdlFillCol(t.Space.Rel.Tight, func() {
			if !hasPrimary {
				renderCatalogSpotlightSkeleton(opts)
				return
			}
			mdlWhen(!opts.hideHeading || opts.showBrowseAll, func() {
				hWrap(t.Space.Rel.Tight, func() {
					pick(!opts.hideHeading, func() ui.Element {
						return heading(trf("models.catalog.spot.heading", "target", opts.targetLabel), 2).Style(style.Grow(1), style.MinWidth(0))
					}, mdlGrow)()
					mdlWhen(opts.showBrowseAll, func() {
						inlineButton(design.ButtonGhost, tr("models.catalog.browse_all")+" →").Style(style.NoShrink(true)).OnClick(func() { s.browseModels("all", ""); s.notify() })
					})
				}).Style(style.MinWidth(0), style.Justify(style.SpaceBetween))
			})
			s.renderCatalogSpotlightPrimary(primaryFam, opts)
			mdlWhen(len(snap.Spotlight.SidePicks) > 0, func() { s.renderCatalogSpotlightSidePicks(snap, opts) })
		}).Key(prefix + "-spotlight-body-" + opts.nodeKey).Style(sizeHeightTransition())
	})
}
func catalogSpeedAtContext(v inferyard.ModelCatalogVariant) bool {
	return v.Evidence != nil && v.Evidence.SpeedTPS != nil && pick(v.Evidence.ContextSize == nil, v.RecommendedContext < catalog.LongContext, v.RecommendedContext <= 0 || (v.Evidence.ContextSize != nil && *v.Evidence.ContextSize == v.RecommendedContext))
}
func compactCatalogSpeed(v inferyard.ModelCatalogVariant) string {
	if !catalogSpeedAtContext(v) {
		return tr("models.catalog.unmeasured")
	}
	return pick(v.ReferenceOnly, trf("models.catalog.metric.reference_rate", "rate", fmt.Sprintf("%.1f", *v.Evidence.SpeedTPS)), fmt.Sprintf("%.1f tok/s", *v.Evidence.SpeedTPS))
}
func (s *viewState) renderCatalogSpotlightPrimary(fam inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t, plan := design.TokensOf(), s.catalogLaunchFor(fam, fam.BestVariant)
	v := plan.variant
	v.Fit = plan.fit
	reason := tr("services.params.memory.over_budget")
	if plan.fit.ReasonCode != "launch_memory" {
		parts := []string{pick(plan.ready, tr("models.catalog.spot.engine_ready"), "")}
		mdlWhen(plan.variant.Evidence != nil && plan.variant.Evidence.HardwareLabel != "" && plan.localSpeed == 0, func() {
			parts = append(parts, trf("models.catalog.spot.test_device", "hardware", plan.variant.Evidence.HardwareLabel))
		})
		if plan.fit.MemCapBytes >= plan.fit.MemUsedBytes && plan.fit.MemUsedBytes > 0 && plan.fit.Level != "hybrid" {
			parts = append(parts, trf("models.catalog.spot.headroom", "context", starterContextShort(plan.opt.RecommendedContext), "free", fmt.Sprintf("%.1f", float64(plan.fit.MemCapBytes-plan.fit.MemUsedBytes)/uiBytesPerGiB)))
		} else {
			mdlAddIf(&parts, plan.fit.ReasonCode != "", catalogFitReasonText(plan.fit))
		}
		reason = cmp.Or(strings.Join(nonEmptyStrings(parts...), " "), tr("models.catalog.spot.primary_why"))
	}
	modelCardShellLabeled("spot-primary-card-"+opts.nodeKey, fam.Title, true, func() {
		hRow(t.Space.Rel.Atomic, func() {
			mdlIcon(remixicon.Star, 16, design.StateScale(design.StateInfo).Fg)
			ui.Text(tr(pick(s.catalogEngineFilterActive(), "models.catalog.spot.engine_badge", "models.catalog.spot.primary_badge"))).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(design.StateScale(design.StateInfo).Fg), style.MinWidth(0))
			mdlGrow()
			sizedIconLabelButton(design.ButtonGhost, design.SizeSM, buttonIconTrailing, remixicon.ChevronRight, trf("models.catalog.variants_count", "count", len(fam.Variants))).Label(trf("models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants))).OnClick(func() { s.openModelFamilyDrawer(opts.nodeKey, fam.ID, fam.BestVariant.ID); s.notify() })
		})
		fillRow(t.Space.Rel.Group, func() {
			modelIconBox(fam.Title, 42, t.Radius.Control)
			vGrow(t.Space.Rel.Atomic, func() {
				truncTextMiddle(fam.Title, t.Type.PageTitle, 700, t.Color.FgPrimary, false)
				hWrap(t.Space.Rel.Tight, func() {
					secondaryCaption(fam.BestVariant.Quantization)
					renderBrandEngineIcon(plan.opt.Engine, 16, t.Color.FgSecondary)
					ui.Text(plan.engineLabel()).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(t.Color.FgSecondary))
					mdlWhen(plan.fit.Level == "tight" || plan.fit.Level == "hybrid" || plan.fit.Level == "incompatible", func() { smFitBadge(plan.fit.Level) })
				})
			})
		})
		secondaryCaption(reason).Style(style.FontFeatures("tnum"))
		renderCatalogSpotlightMetrics(v, plan.localSpeed)
		hWrap(t.Space.Rel.Tight, func() {
			hCenter(t.Space.Rel.Atomic, func() {
				step := func(text string, done, active bool) {
					mdlWhen(done, func() {
						mdlCenter(13, 13, collapseTransition()).Key("spot-step-done-" + text).Children(func() { mdlIcon(remixicon.Check, 13, t.Color.Success.Solid) })
					})
					ui.Box().Style(style.MinWidth(float32(math.Ceil(float64(cachedMeasureTextWidth(text, t.Type.Caption, 600, false))))), style.NoShrink(true), style.Align(style.Start)).Children(func() {
						ui.Text(text).Style(style.FontSize(t.Type.Caption), style.FontWeight(style.Weight(pick(active, 600, 400))), style.TextColor(pick(active, design.StateScale(design.StateInfo).Fg, t.Color.FgSecondary)), style.SingleLine(true))
					})
				}
				step(tr("models.catalog.spot.download"), plan.installed, !plan.installed)
				mdlWhen(!plan.ready, func() {
					mdlIcon(remixicon.ChevronRight, 13, t.Color.FgTertiary)
					step(pick(plan.checking, tr("engine.badge.checking"), trf("models.card.install_engine", "engine", starterEngineLabel(plan.opt.Engine))), false, plan.installed)
				})
				mdlIcon(remixicon.ChevronRight, 13, t.Color.FgTertiary)
				step(tr("models.catalog.spot.confirm"), false, plan.installed && plan.ready)
			}).Style(style.NoShrink(true), style.MaxWidth(style.Percent(100)))
			s.renderCatalogNextAction(fam, v, opts, plan)
		}).Style(style.MinWidth(0), style.Justify(style.SpaceBetween))
	})
}
func renderCatalogSpotlightMetrics(v inferyard.ModelCatalogVariant, localSpeed float64) {
	t, scoreVal, suite := design.TokensOf(), tr("models.catalog.unmeasured"), "zh-core"
	mdlWhen(v.Evidence != nil, func() {
		suite = cmp.Or(v.Evidence.Suite, suite)
		mdlWhen(v.Evidence.Passed != nil && v.Evidence.Total != nil, func() { scoreVal = fmt.Sprintf("%d/%d", *v.Evidence.Passed, *v.Evidence.Total) })
	})
	tpsVal, tpsLabel := tr("models.catalog.unmeasured"), tr("models.catalog.metric.speed")
	if localSpeed > 0 {
		tpsVal, tpsLabel = fmt.Sprintf("%.1f tok/s", localSpeed), tr("models.catalog.metric.local_speed")
	} else if catalogSpeedAtContext(v) {
		key := pick(v.ReferenceOnly, "models.catalog.metric.reference_speed", "models.catalog.metric.speed")
		mdlWhen(!v.ReferenceOnly && v.Evidence.SpeedMetric != nil, func() {
			key = cmp.Or(map[string]string{"decode_tps": "models.catalog.metric.decode", "output_tps": "models.catalog.metric.output"}[*v.Evidence.SpeedMetric], key)
		})
		tpsVal, tpsLabel = fmt.Sprintf("%.1f tok/s", *v.Evidence.SpeedTPS), tr(key)
	}
	metric := func(value, label string) {
		val, unit := strings.TrimSpace(value), ""
		for _, suffix := range []string{" tok/s", " GiB", " MiB", " KiB", " TiB", " TB", " GB", " MB", " KB"} {
			if head, ok := strings.CutSuffix(val, suffix); ok && strings.TrimSpace(head) != "" {
				val, unit = strings.TrimSpace(head), strings.TrimSpace(suffix)
				break
			}
		}
		ui.Column().Style(style.Align(style.Start), style.Grow(1), style.MinWidth(92), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			secondaryCaption(label).Style(style.FontSize(t.Type.ShellLabel), style.MinHeight(shellLabelLineHeight()), style.SingleLine(true))
			ui.Row().Style(style.MinWidth(0), style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Label(value).Children(func() {
				ui.Text(val).Style(style.FontSize(t.Type.CardTitle), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
				mdlWhen(unit != "", func() {
					ui.Text(unit).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgTertiary), style.NoShrink(true), style.SingleLine(true))
				})
			})
		})
	}
	sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
		row := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Start), style.Gap(t.Space.Rel.Section))
		mdlWhen(compactForWidth(containerWidth(row, max(float32(180), estimatedContentWidth()-t.Space.Rel.Group*2-2)), 420), func() { row.Style(style.Gap(t.Space.Rel.Tight)) })
		row.Children(func() {
			metric(scoreVal, trf("models.catalog.metric.score", "suite", suite))
			metric(tpsVal, tpsLabel)
			metric(catalogHumanSize(v.DownloadBytes), tr("models.catalog.metric.size"))
			ui.Column().Style(style.Grow(2), style.MinWidth(182), style.MaxWidth(style.Percent(100)), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				pick(v.Fit.MemUsedBytes > 0 && v.Fit.MemCapBytes > 0, func() ui.Element {
					return secondaryCaption(tr("models.catalog.spot.memory")).Style(style.FontSize(t.Type.ShellLabel), style.MinHeight(shellLabelLineHeight()))
				}, func() ui.Element {
					return ui.Box().Style(style.Width(style.Fill), style.MinHeight(shellLabelLineHeight()))
				})()
				renderCatalogMemoryBar(v.Fit)
			})
		})
	})
}
func spotlightCompactSizeColWidth(t design.Tokens) float32 {
	return tabularSampleWidth("999.99 MiB", t.Type.Caption, 400)
}
func (s *viewState) renderCatalogSpotlightSidePicks(snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	t := design.TokensOf()
	speedColW := max(tabularSampleWidth(trf("models.catalog.metric.reference_rate", "rate", "199.9"), t.Type.Caption, 400), tabularSampleWidth("199.9 tok/s", t.Type.Caption, 400), tabularSampleWidth(tr("models.catalog.unmeasured"), t.Type.Caption, 400))
	sizeColW := spotlightCompactSizeColWidth(t)
	mdlFillCol(0, func() {
		shown := 0
		for _, sp := range snap.Spotlight.SidePicks {
			fam, found := findCatalogFamily(snap.Families, sp.FamilyID)
			if !found {
				continue
			}
			mdlWhen(shown > 0, func() { cardDivider() })
			shown++
			v, role := fam.BestVariant, tr("models.catalog.spot."+sp.Role)
			fillRow(t.Space.Rel.Tight, func() {
				modelIconBox(fam.Title, 28, t.Radius.Control)
				vGrow(t.Space.Rel.Atomic, func() {
					truncTextMiddleNoFocus(fam.Title, t.Type.Body, 600, t.Color.FgPrimary, false).Style(style.Width(style.Fill))
					fillRow(t.Space.Rel.Tight, func() {
						secondaryCaption(role).Style(style.NoShrink(true))
						truncTextNoFocus(strings.Join(nonEmptyStrings(v.Quantization, starterEngineLabel(core.CatalogVariantEngineFamily(v))), " / "), t.Type.Caption, 400, t.Color.FgTertiary, false).Style(style.Grow(1))
					})
				})
				hShrink(t.Space.Rel.Tight, func() {
					ui.Box().Style(style.Width(speedColW), style.NoShrink(true), style.Align(style.End)).Children(func() {
						hasSpd := v.Evidence != nil && v.Evidence.SpeedTPS != nil
						ui.Text(pick(hasSpd, compactCatalogSpeed(v), "—")).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(pick(hasSpd, t.Color.FgSecondary, t.Color.FgTertiary)), style.SingleLine(true))
					})
					ui.Box().Style(style.Width(sizeColW), style.NoShrink(true), style.Align(style.End)).Children(func() { captionNum(catalogHumanSize(v.DownloadBytes)).Style(style.SingleLine(true)) })
				})
				mdlIcon(remixicon.ChevronRight, 14, t.Color.FgSecondary)
			}).Key("spot-side-"+opts.nodeKey+"-"+fam.ID).Style(style.Padding(t.Space.Inset.NestedY, t.Card.PaddingX), style.Radius(t.Radius.Inset), style.Hover(style.Background(t.Color.SurfaceHover))).
				Role(ui.RoleButton).Focusable().Label(role + " " + fam.Title).OnClick(func() { s.openModelFamilyDrawer(opts.nodeKey, fam.ID, v.ID); s.notify() })
		}
	}).Key("spot-sides-"+opts.nodeKey).Style(style.Radius(t.Radius.Surface), style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault))
}
