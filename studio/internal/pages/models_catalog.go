package pages

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/engine"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const catalogFingerprintStatInterval = 500 * time.Millisecond

var (
	catalogEngineFilterOrder = engine.CatalogOrderedIDs()
	mdlFitKind               = map[mdlFitTier]design.StateKind{"optimal": mdlSS, "fits": mdlSI, "tight": mdlSW, "hybrid": mdlSA}
	mdlFitReasonKind         = map[string]int{"optimal_headroom": 1, "fits_recommended_context": 1, "tight_memory": 1, "hybrid_offload": 1, "cpu_runs": 1, "smaller_tier_available": 1, "platform_unsupported": 2, "backend_unsupported": 2, "apple_silicon_gen_unsupported": 2, "macos_version_unsupported": 2, "insufficient_vram": 3, "insufficient_ram": 3, "insufficient_disk": 3, "launch_memory": 4}
	mdlCatCurations          = [][2]string{{"all", "models.catalog.curation.all"}, {"verified", "models.catalog.curation.verified"}, {"pending", "models.catalog.curation.pending"}}
	mdlCatIntents            = [][2]string{{"all", "models.catalog.intent.all"}, {"balanced", "models.catalog.intent.balanced"}, {"coding", "models.catalog.intent.coding"}, {"fast", "models.catalog.intent.fast"}, {"quality", "models.catalog.intent.quality"}, {"long_context", "models.catalog.intent.long_context"}}
	mdlSpeedMetricKeys       = map[string]string{"decode_tps": "models.catalog.metric.decode", "output_tps": "models.catalog.metric.output"}
	mdlUnitSuffixes          = []string{" tok/s", " GiB", " MiB", " KiB", " TiB", " TB", " GB", " MB", " KB"}
)

type (
	mdlCatSnap          = inferyard.ModelCatalogSnapshot
	mdlCatFam           = inferyard.ModelCatalogFamily
	mdlCatVar           = inferyard.ModelCatalogVariant
	mdlCatFit           = inferyard.ModelCatalogFit
	mdlCatPend          = inferyard.ModelCatalogPendingItem
	mdlCatPick          = inferyard.ModelCatalogSpotlightPick
	mdlFitTier          = catalog.FitTier
	mdlWH               = [2]float32
	modelCatalogUIState struct {
		snapshots                                                                 map[string]mdlCatSnap
		snapshotHashes, loadingHashes                                             map[string]string
		cachedFingerprint, curationFilter, intentFilter, engineFilter, engineName string
		drawerNodeKey, drawerFamilyID, drawerVariantID                            string
		baselineModelKey                                                          string
		fingerprintCheckedAt                                                      time.Time
		remoteRefreshStarted, onlyCompatible, drawerOpen                          bool
	}
	modelsReturnTarget struct {
		page, labelKey, nodeID string
		reopenServiceDrawer    bool
	}
	unifiedCatalogOpts struct {
		keyPrefix, nodeKey, targetLabel      string
		rawDeviceJSON                        json.RawMessage
		source                               *string
		onSourceChange                       func(string)
		hideHeading, showBrowseAll, isRemote bool
		remoteNode                           core.NodeSnapshot
	}
	catalogLaunch struct {
		variant                                   mdlCatVar
		localSpeed                                float64
		model                                     mdlModel
		engine                                    mdlEng
		opt                                       starterOption
		installed, ready, checking, missingSource bool
		fit                                       mdlCatFit
		liveBudget                                core.ServiceMemoryBudget
		assess                                    core.DualLayerMemoryAssessment
	}
)

func mdlSwallow(fn func())                { mdlNoShrink(fn).OnClick(func() {}) }
func mdlFitBadge(l mdlFitTier) ui.Element { return smBadge(mdlFitLbl(l), mdlFitKind[l], badgeSoft) }
func mdlDetailNum(s string)               { mutedNum(s).Style(sy.FontSize(mdlDetailSz()), mdlNoShr, mdlOneLn) }
func mdlEndNum(w float32, s string, sz float32, c sy.Color) {
	boxOf(func() { mdlT(s, sz, 400, c, true, false) }, sy.Width(w), mdlNoShr, sy.Align(sy.End))
}
func mdlFitLbl(l mdlFitTier) string {
	return tr(pick(mdlFitKind[l] != 0, "models.catalog.fit."+string(l), "models.catalog.fit.incompatible"))
}
func mdlCurBadge(tier string) {
	mdlBadge(pick(tier == "verified", "models.catalog.curation_badge.verified", "models.catalog.curation_badge.pending"), pick(tier == "verified", mdlSN, mdlSW), badgeOutline)
}
func mdlEvScore(v mdlCatVar) (string, bool) {
	ok := v.Evidence != nil && v.Evidence.Passed != nil && v.Evidence.Total != nil
	return mdlCond(ok, func() string { return mdlFmt("%d/%d", *v.Evidence.Passed, *v.Evidence.Total) }), ok
}
func (s *viewState) mdlOpenDrawer(nk, fid, vid string) {
	st := s.ensureModelCatalogUI()
	mdlDo(func() { st.drawerOpen, st.drawerNodeKey, st.drawerFamilyID, st.drawerVariantID = true, nk, fid, vid }, s.notify)()
}
func (s *viewState) ensureModelCatalogUI() *modelCatalogUIState {
	st := &s.modelCatalog
	mdlDo(func() { mdlInitMap(&st.snapshots) }, func() { mdlInitMap(&st.snapshotHashes) }, func() { mdlInitMap(&st.loadingHashes) })()
	st.curationFilter, st.intentFilter, st.engineFilter = cmp.Or(st.curationFilter, "all"), cmp.Or(st.intentFilter, "all"), cmp.Or(st.engineFilter, "all")
	return st
}
func catalogForTarget(nk string, snap mdlCatSnap) mdlCatSnap {
	if nk == "" || nk == "local" {
		return snap
	}
	packs := map[string]bool{}
	snap.Families = catalog.RankModels(mdlFilterMap(snap.Families, func(f mdlCatFam) (mdlCatFam, bool) {
		f.Variants = slices.DeleteFunc(f.Variants, func(v mdlCatVar) bool { p := v.Format == "strata_pack"; packs[v.ID] = p; return p })
		mdlWhen(len(f.Variants) > 0, func() { f.BestVariant = f.Variants[0] })
		return f, len(f.Variants) > 0
	}), "all")
	snap.Spotlight, snap.PendingForHardware = catalog.BuildSpotlight(snap.Families), slices.DeleteFunc(snap.PendingForHardware, func(it mdlCatPend) bool { return packs[it.ArtifactID] })
	return snap
}
func (s *viewState) modelCatalogSnapshotFor(nk string, rawDeviceJSON json.RawMessage) inferyard.ModelCatalogSnapshot {
	st, ctx := s.ensureModelCatalogUI(), pick(s.ctx != nil, s.ctx, context.Background())
	if envURL := mdlTrim(os.Getenv("INFERYARD_CATALOG_URL")); !st.remoteRefreshStarted && (envURL != "" || s.win != nil) {
		st.remoteRefreshStarted = true
		inv := func() {
			c := s.ensureModelCatalogUI()
			c.snapshots, c.snapshotHashes, c.fingerprintCheckedAt = nil, nil, time.Time{}
		}
		mdlWhen(envURL != "off" && envURL != "disabled", func() {
			go func() {
				mdlWhen(core.RefreshModelCatalogRemote(ctx).Status == "updated", func() { s.updateViewIfActive(inv) })
			}()
		})
	}
	trimmed, hwKey := bytes.TrimSpace(rawDeviceJSON), "empty"
	mdlWhen(st.fingerprintCheckedAt.IsZero() || time.Since(st.fingerprintCheckedAt) >= catalogFingerprintStatInterval, func() { st.cachedFingerprint, st.fingerprintCheckedAt = core.CatalogCacheFingerprint(), time.Now() })
	mdlWhen(len(trimmed) > 0, func() {
		norm, doc := trimmed, map[string]any(nil)
		mdlWhen(json.Unmarshal(trimmed, &doc) == nil && doc != nil, func() {
			hw, _ := doc["hardware"].(map[string]any)
			mdlEach([]string{"memory_available_bytes", "host_memory_captured_at"}, func(k string) { delete(doc, k); delete(hw, k) })
			b, err := json.Marshal(doc)
			mdlWhen(err == nil, func() { norm = b })
		})
		sum := sha256.Sum256(norm)
		hwKey = hex.EncodeToString(sum[:8])
	})
	hwHash := pick(st.cachedFingerprint == "", hwKey, hwKey+"|cache:"+st.cachedFingerprint)
	if snap, ok := st.snapshots[nk]; ok && len(snap.Families) > 0 && (st.snapshotHashes[nk] == hwHash || (st.snapshotHashes[nk] == "" && s.service == nil)) {
		return snap
	}
	if len(trimmed) > 0 {
		if snap, ok := core.EvaluateBundledModelCatalog(trimmed); ok && len(snap.Families) > 0 {
			snap = catalogForTarget(nk, snap)
			mdlDo(func() { st.snapshots[nk], st.snapshotHashes[nk] = snap, hwHash }, func() { delete(st.loadingHashes, nk) })()
			return snap
		}
	} else if nk != "" && nk != "local" {
		return mdlCatSnap{}
	}
	mdlWhen(s.service != nil && s.ready.CLI.Status == "ok" && s.mdlHasUI() && st.loadingHashes[nk] != hwHash, func() {
		st.loadingHashes[nk] = hwHash
		hwArg, svc := append(json.RawMessage(nil), trimmed...), s.service
		go func() {
			snap, err := svc.ModelCatalogForHardware(ctx, hwArg)
			s.updateViewIfActive(func() {
				c := s.ensureModelCatalogUI()
				mdlWhen(c.loadingHashes[nk] == hwHash, func() {
					delete(c.loadingHashes, nk)
					mdlWhen(err == nil && len(snap.Families) > 0, func() { c.snapshots[nk], c.snapshotHashes[nk] = catalogForTarget(nk, snap), hwHash })
				})
			})
		}()
	})
	fb := func() mdlCatSnap {
		return catalogForTarget(nk, core.BuildFallbackModelCatalogSnapshotFromDevice(trimmed))
	}
	return mdlCond(len(trimmed) > 0, fb)
}
func catalogFitReasonText(f mdlCatFit) string {
	k, b, key := mdlFitReasonKind[f.ReasonCode], mdlPosInt64(f.ReasonBytes), "models.catalog.reason."+f.ReasonCode
	if k == 2 || k == 3 {
		return trf(key, "val", pick(k == 2, f.ReasonText, pick(b > 0, catalogHumanSize(b), "")))
	}
	return pick(k == 0, func() string { return mdlFitLbl(f.Level) }, func() string { return tr(pick(k == 4, "services.params.memory.over_budget", key)) })()
}
func renderCatalogMemoryBar(fit mdlCatFit) {
	slotH := max(float32(16), shellLabelLineHeight())
	if fit.MemUsedBytes <= 0 || fit.MemCapBytes <= 0 {
		ui.Box().Style(mdlFill, sy.MinHeight(slotH))
		return
	}
	t, fill := design.TokensOf(), min(max(float32(fit.MemRatio), 0.06), 1)
	mem, col, rad, hF, bg := trf("models.catalog.mem_bar", "used", mdlFmt("%.1f", float64(fit.MemUsedBytes)/float64(1<<30)), "cap", mdlFmt("%.1f", float64(fit.MemCapBytes)/float64(1<<30))), mdlStateCol(mdlFitKind[fit.Level]), sy.Radius(t.Radius.Full), sy.Height(sy.Fill), sy.Background(t.Color.BorderSubtle)
	bar := mdlDo(func() { ui.Box().Style(sy.Grow(fill), hF, rad, sy.Background(col)) }, mdlFn(1-fill > 0.005, func() { ui.Box().Style(sy.Grow(1-fill), hF) }))
	trk := func() {
		ui.Row().Style(mdlGrow1, sy.MinWidth(32), sy.Height(t.Space.Rel.Atomic), rad, bg).Children(bar)
	}
	mdlTip(mdlMinRow(slotH, t.Space.Rel.Tight, mdlDo(trk, func() { mdlDetailNum(mem) })), mem)
}
func renderCatalogCardFitBar(fit mdlCatFit, assess core.DualLayerMemoryAssessment, extra func()) {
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
		fitLbl, fitKind = liveLaunchStatusBadgeSpec(assess.Live.Status)
	}
	fitFg := design.StateScale(fitKind).Fg
	hasMem := fit.MemUsedBytes > 0 && fit.MemCapBytes > 0
	mem := ""
	if hasMem {
		mem = trf("models.catalog.mem_bar", "used", mdlFmt("%.1f", float64(fit.MemUsedBytes)/float64(1<<30)), "cap", mdlFmt("%.1f", float64(fit.MemCapBytes)/float64(1<<30)))
	}
	vStack(g.Atomic, func() {
		fillRow(g.Tight, func() {
			hCenter(g.Atomic, func() {
				mdlT(fitLbl, ty.Caption, 500, fitFg, false, false, mdlNoShr)
				mdlWhen(extra != nil, extra)
			}).Style(growMin0)
			mdlWhen(mem != "", func() { mdlTxt(mem, ty.Caption, 400, c.FgTertiary, mdlTnum, noShrink, mdlOneLn) })
		}).Style(sy.MinHeight(captionLineHeight()))
		if hasMem {
			fill := min(max(float32(fit.MemRatio), 0.04), 1)
			col, rad, hF, bg := mdlStateCol(fitKind), sy.Radius(t.Radius.Full), sy.Height(sy.Fill), sy.Background(t.Color.BorderSubtle)
			bar := mdlDo(func() { ui.Box().Style(sy.Grow(fill), hF, rad, sy.Background(col)) }, mdlFn(1-fill > 0.005, func() { ui.Box().Style(sy.Grow(1-fill), hF) }))
			mdlTip(ui.Row().Style(mdlFill, sy.Height(4), rad, bg).Children(bar), mem)
		} else {
			ui.Box().Style(mdlFill, sy.Height(4))
		}
	})
}
func (s *viewState) catalogEngineFilterActive() bool {
	return s.selected == "models" && s.modelsTab == modelsTabDownloadable && s.modelCatalog.engineFilter != "" && s.modelCatalog.engineFilter != "all"
}
func (s *viewState) resetModelSearch() {
	st, ml := s.ensureModelCatalogUI(), &s.modelLibrary
	st.curationFilter, st.intentFilter, st.engineFilter, st.engineName, st.onlyCompatible, st.drawerOpen = "all", "all", "all", "", false, false
	ml.catalogQuery, ml.installedEngineFilter, ml.installedEngineName, ml.installedSourceFilter, ml.installedQuery = "", "all", "", installedSourceAll, ""
}
func (s *viewState) browseModelsTab(dl bool, fam, eng string) {
	mdlDo(s.clearModelsReturn, s.resetInferenceAssetPage, s.resetModelSearch)()
	s.installedFocusModel, s.installedFocusScroll = "", false
	fam = normalizeCatalogEngineFamily(fam)
	mdlWhen(fam == "", func() { fam, eng = "all", "" })
	c, l := &s.modelCatalog, &s.modelLibrary
	targetTab := pick(dl, modelsTabDownloadable, modelsTabInstalled)
	mdlIf(dl, func() { c.engineFilter, c.engineName = fam, eng }, func() {
		l.installedEngineFilter, l.installedEngineName = fam, eng
	})
	s.recordProgrammaticModelsTab(targetTab)
	mdlDo(func() { s.navigateTo("models", "") }, func() { s.recordProgrammaticModelsTab(targetTab); s.pageScroll().ScrollTo(0, 0, ui.Animation{}) })()
}
func (s *viewState) browseModels(f, e string)          { s.browseModelsTab(true, f, e) }
func (s *viewState) browseInstalledModels(f, e string) { s.browseModelsTab(false, f, e) }
func (s *viewState) supportedModelsCount(_ string, snap inferyard.ModelCatalogSnapshot, famID, engName string) int {
	engs, dw := s.catalogFilterEngines(&modelCatalogUIState{engineFilter: famID, engineName: engName}), s.activeTargetIsDarwin()
	return len(retainSlice(snap.Families, func(f mdlCatFam) bool { _, ok := catalogFamilyForEngineOnPlatform(f, famID, engs, dw); return ok }))
}
func (s *viewState) installedModelsCount(_, famID, engName string) int {
	engs, _ := s.resolveFilterEngines(famID, engName)
	def := uninstalledEngineBackend(famID, "", s.activeTargetIsDarwin())
	return len(retainSlice(s.activeRegistry().Models, func(m mdlModel) bool { return installedModelMatchesEngine(m, famID, def, engs) }))
}
func (s *viewState) renderSupportedModelsButton(g engineFamilyGroup, name string) {
	if !engine.Has(g.FamilyID) {
		return
	}
	opts := s.modelsCatalogOpts(s.remoteView(), s.activeNode())
	snap, instCnt, catCnt, lbl := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON), s.installedModelsCount(opts.nodeKey, g.FamilyID, name), -1, tr("models.engine.action.supported_models")
	mdlWhen(len(snap.Families) > 0, func() {
		catCnt = s.supportedModelsCount(opts.nodeKey, snap, g.FamilyID, name)
		lbl = trf("models.engine.action.supported_count", "count", catCnt)
	})
	w, tName := boldStableWidth(trf("models.engine.action.supported_count", "count", 99), design.TokensOf().Type.Caption)+54, cmp.Or(name, g.Title)
	aria, instLbl, instAria := trf("models.engine.action.supported_models_label", "name", tName), trf("models.engine.action.installed_count", "count", instCnt), trf("models.engine.action.installed_models_label", "name", tName)
	openInst, openCat, bs, ar := s.withNotify(func() { s.browseInstalledModels(g.FamilyID, name) }), s.withNotify(func() { s.browseModels(g.FamilyID, name) }), sy.Of(sy.MinWidth(w), mdlTnum, mdlSelfC), remixicon.ArrowRight
	secBtn := func(l string) ui.Element {
		return trailingIconButton(design.ButtonSecondary, l, ar).Style(bs).Label(aria)
	}
	mdlIf(instCnt > 0 && catCnt == 0, func() { secBtn(instLbl).OnClick(openInst) }, func() {
		mdlWhen(instCnt > 0, func() { outlineButton(instLbl).Style(mdlTnum, mdlSelfC).Label(instAria).OnClick(openInst) })
		btn, noTip := secBtn(lbl), tr(pick(g.FamilyID == inferyard.StrataFamily, "models.catalog.engine.strata_empty_desc", "models.engine.action.no_catalog_models_tip"))
		mdlIf(catCnt == 0, func() { mdlTipVis(btn.Disabled(true), noTip) }, func() { btn.OnClick(openCat) })
	})
}
func (s *viewState) engineVersionFilterLabel(name string) string {
	eng, ok := s.findEngineAsset(name)
	mdlWhen(ok, func() { eng = s.engineAssetForCompat(eng) })
	return pick(ok && core.EngineDisplayVersion(eng) != "", mdlJoin(" ", core.EngineVariantLabel(eng), core.EngineDisplayVersion(eng)), name)
}
func (s *viewState) renderEngineVersionFilterPill(name string, onClear func()) {
	mdlWhen(name != "", func() {
		b := sizedIconLabelButton(design.ButtonSecondary, design.SizeSM, buttonIconTrailing, remixicon.X, s.engineVersionFilterLabel(name)).Style(sy.MaxWidth(currentTheme().Rem(16)), mdlSelfC)
		mdlTipVis(b.Label(trf("models.catalog.engine.clear_version", "name", name)).OnClick(onClear), name)
	})
}
func (s *viewState) renderEngineVersionSwitcherRow(family, engineName string, count int, onPick func(string)) {
	if family == "" || family == "all" {
		return
	}
	alts, mw := retainSlice(s.activeRegistry().Engines, func(e mdlEng) bool { return s.engineCatalogFamilyFor(e, false) == family && e.Name != engineName }), sy.MaxWidth(currentTheme().Rem(16))
	toolbarRow(func() {
		mdlWhen(len(alts) > 0, func() { secondaryCaption(tr("models.catalog.engine.switch")) })
		for _, eng := range alts {
			eng = s.engineAssetForCompat(eng)
			n := eng.Name
			mdlTipVis(inlineButton(design.ButtonOutline, mdlJoin(" ", core.EngineVariantLabel(eng), cmp.Or(core.EngineDisplayVersion(eng), n))).Style(mw).Label(trf("models.catalog.engine.version", "name", n)).OnClick(func() { onPick(n) }), n)
		}
		mdlDo(func() { mdlGrow() }, func() { captionNum(trf("models.catalog.engine.matches", "count", count)).Style(mdlNoShr) })()
	})
}
func (s *viewState) resolveFilterEngines(family, engineName string) ([]core.EngineAsset, bool) {
	var installed, ready []mdlEng
	for _, eng := range pick(family != "" && family != "all", s.activeRegistry().Engines, nil) {
		if s.engineCatalogFamilyFor(eng, false) == family {
			if eng = s.engineAssetForCompat(eng); engineName != "" && eng.Name == engineName {
				return []mdlEng{eng}, true
			}
			mdlDo(func() { installed = append(installed, eng) }, func() { mdlAddIf(&ready, s.isStandaloneEngineUsable(eng), eng) })()
		}
	}
	return pick(len(ready) > 0, ready, installed), false
}
func (s *viewState) catalogFilterEngines(st *modelCatalogUIState) []mdlEng {
	engs, ok := s.resolveFilterEngines(st.engineFilter, st.engineName)
	mdlWhen(!ok, func() { st.engineName = "" })
	return engs
}
func (s *viewState) activeTargetIsDarwin() bool {
	plat, raw := core.CurrentPlatform(), json.RawMessage(nil)
	mdlWhen(s != nil, func() {
		mdlIf(s.remoteView(), func() { n := s.activeNode(); plat, raw = mdlTrim(nodeTargetPlatform(n)), n.DeviceSnapshot.Snapshot }, func() {
			plat, raw = "", s.device.Snapshot
			mdlWhen(s.downloadsUI != nil, func() { plat = mdlTrim(s.downloadsUI.hostPlatform) })
		})
	})
	mdlWhen(plat == "" && len(raw) > 0, func() {
		var d struct{ Hardware struct{ Platform string } }
		mdlWhen(json.Unmarshal(raw, &d) == nil, func() { plat = mdlTrim(d.Hardware.Platform) })
	})
	return strings.HasPrefix(strings.ToLower(cmp.Or(plat, pick(s != nil && !s.remoteView(), core.CurrentPlatform(), ""))), "darwin")
}
func uninstalledEngineBackend(f, fb string, darwin bool) string {
	return pick(f == inferyard.StrataFamily && darwin, "metal", fb)
}
func catalogVariantEngine(model mdlModel, family, backend string, engines []mdlEng, darwin bool) (mdlEng, bool) {
	if len(engines) != 0 {
		m := core.RankedModelEngines(model, engines, core.ModelEvidenceSummary{})
		return mdlFirst(m), len(m) > 0
	}
	eng := mdlEng{Family: family, Backend: uninstalledEngineBackend(family, backend, darwin)}
	return eng, pick(family == "llama-cpp", model.Format == "gguf", core.CompatibleStandaloneEngine(model, eng))
}
func catalogVariantForEngine(v mdlCatVar, eng mdlEng) mdlCatVar {
	b := core.NormalizeComputeBackend(eng.Backend)
	return pick(core.CatalogVariantEngineFamily(v) == eng.Family && (b == "" || b == v.Fit.Backend), func() mdlCatVar { v.Engine = eng.Family; return v }, func() mdlCatVar {
		return v.ForRun(eng.Family, b, pick(v.RecommendedContext >= catalog.LongContext, v.RecommendedContext, int64(0)))
	})()
}
func catalogFamilyForEngineOnPlatform(fam inferyard.ModelCatalogFamily, family string, engines []core.EngineAsset, darwin bool) (inferyard.ModelCatalogFamily, bool) {
	if family == "" || family == "all" {
		return fam, true
	}
	vars := pick(len(fam.Variants) == 0 && fam.BestVariant.ID != "", []mdlCatVar{fam.BestVariant}, fam.Variants)
	out := mdlFilterMap(vars, func(v mdlCatVar) (mdlCatVar, bool) {
		eng, ok := catalogVariantEngine(core.CatalogVariantModel(fam, v), family, v.Fit.Backend, engines, darwin)
		return pick(ok, func() mdlCatVar { return catalogVariantForEngine(v, eng) }, func() mdlCatVar { return v })(), ok
	})
	mdlWhen(len(out) > 0, func() { fam.Variants, fam.BestVariant = out, out[0] })
	return pick(len(out) > 0, fam, mdlCatFam{}), len(out) > 0
}
func normalizeCatalogEngineFamily(family string) string {
	s := mdlTrim(family)
	c, _ := mdlFind([]string{s, core.EngineFamilyKey(s, "")}, func(k string) bool { return k != "" && engine.Has(k) })
	return c
}
func (s *viewState) engineCatalogFamilyFor(eng core.EngineAsset, localOnly bool) string {
	eng = pick(localOnly, s.localEngineAssetForCompat, s.engineAssetForCompat)(eng)
	return cmp.Or(normalizeCatalogEngineFamily(core.EngineFamilyKey(eng.Family, eng.Name)), pick(mdlTrim(eng.Family) == "" && eng.Kind != "local_installation", "llama-cpp", ""))
}
func (s *viewState) clearModelsReturn() { s.modelsReturn = nil }
func (s *viewState) modelsReturnToBenchmark() *modelsReturnTarget {
	return &modelsReturnTarget{"benchmarks", "models.back.benchmarks", s.activeNodeID(), false}
}
func (s *viewState) modelsReturnToServiceDrawer() *modelsReturnTarget {
	return &modelsReturnTarget{"services", "models.back.services", s.activeNodeID(), true}
}
func (s *viewState) browseModelsForEngine(engineName string, ret *modelsReturnTarget) {
	fam, res, name := "all", "", mdlTrim(engineName)
	mdlWhen(name != "", func() {
		eng, ok := s.findEngineAsset(name)
		f := mdlCond(ok, func() string { return s.engineCatalogFamilyFor(eng, false) })
		mdlIf(ok, func() { mdlWhen(f != "", func() { fam, res = f, eng.Name }) }, func() { fam = cmp.Or(normalizeCatalogEngineFamily(name), "all") })
	})
	mdlDo(func() { s.browseModels(fam, res) }, mdlFn(ret != nil, func() { cp := *ret; s.modelsReturn = &cp }))()
}
func (s *viewState) modelsBackAction() (string, func()) {
	if s.modelsReturn == nil || s.modelsReturn.nodeID != s.activeNodeID() {
		return "", nil
	}
	t := *s.modelsReturn
	goB, goS := func() { s.benchFlowOpen = true; s.navigateToNow("benchmarks", "") }, func() {
		s.navigateToNow("services", "")
		s.serviceParams.open = s.serviceParams.open || t.reopenServiceDrawer
	}
	return tr(t.labelKey), mdlDo(func() { s.modelsReturn = nil }, mdlFn(t.page == "benchmarks", goB), mdlFn(t.page == "services", goS))
}
func (s *viewState) renderDownloadCompatibleModelsButton(engineName string, ret *modelsReturnTarget) {
	sizedIconLabelButton(design.ButtonOutline, design.SizeSM, buttonIconLeading, remixicon.Download, tr("downloads.action.download_compatible_models")).OnClick(s.withNotify(func() { s.browseModelsForEngine(engineName, ret) }))
}
func (s *viewState) mdlMissingModelsAction(reason string) func() {
	return mdlFn(reason == l10n.TR("dashboard.candidate.no_compatible_models_hint") && s.engine != "" && len(s.compatibleModelsForSelectedEngine()) == 0, func() { s.renderDownloadCompatibleModelsButton(s.engine, s.modelsReturnToBenchmark()) })
}
func (s *viewState) agentBenchConfigNoticeAction(reason string) func() {
	if act := s.mdlMissingModelsAction(reason); act != nil {
		return act
	}
	opt := destructiveOption{kind: destructiveStopEngine, label: tr("agent_bench.stop_engine.label"), confirmLabel: tr("agent_bench.stop_engine.confirm"), prompt: tr("agent_bench.stop_engine.prompt"), disabled: s.busy || s.engineState.State == "stopping"}
	return mdlFn(engineLocked(s.engineState.State), func() { s.dangerIconDestructiveDialog(remixicon.Square, opt, s.withNotify(s.stopEngine)) })
}
func (s *viewState) renderSweepStartReasonBanner(show bool, reason string) {
	act := pick(show && s.sweepState().mode != sweepModeCombo, s.mdlMissingModelsAction(reason), (func())(nil))
	opt := noticeBannerOptions{Key: "sweep-start-reason-notice", Kind: mdlSW, Size: bannerCompact, Message: reason, Actions: act, NoTransition: true}
	mdlRev("sweep-start-reason", show, func() { noticeBanner(opt) })
}
func (s *viewState) renderRemoteBenchmarkMissingAssetsCard(reg core.Registry) {
	act := func() { primaryButton(tr("overview.action.view_recommendations")).OnClick(s.mdlNav("overview")) }
	mdlWhen(len(reg.Engines) > 0 && len(remoteBenchmarkModelOptions(reg)) == 0, func() {
		_, found := s.findEngineAsset(s.engine)
		target := pick(s.engine != "" && found, s.engine, pick(len(reg.Engines) == 1, reg.Engines[0].Name, ""))
		lbl, goDL := tr(pick(target != "", "downloads.action.download_compatible_models", "common.action.download_model")), s.withNotify(func() { s.browseModelsForEngine(target, s.modelsReturnToBenchmark()) })
		act = func() { leadingIconButton(design.ButtonPrimary, remixicon.Download, lbl).OnClick(goDL) }
	})
	emptyGuideCard(emptyGuideOptions{Icon: remixicon.Box, Title: tr("dashboard.assets.missing_title"), Description: tr("dashboard.assets.missing_body"), Surface: emptyCard, Action: act})
}
func (s *viewState) modelsCatalogOpts(isRemote bool, node core.NodeSnapshot) unifiedCatalogOpts {
	if isRemote {
		return unifiedCatalogOpts{nodeKey: node.Record.NodeID, targetLabel: s.nodeName(node), rawDeviceJSON: node.DeviceSnapshot.Snapshot, source: &s.nodes.remoteModelSource, isRemote: true, remoteNode: node}
	}
	st := s.ensureDownloadsUI()
	return unifiedCatalogOpts{nodeKey: "local", targetLabel: tr("models.catalog.local_target"), rawDeviceJSON: s.device.Snapshot, source: &st.modelSource, onSourceChange: st.setDirectModelSource}
}
func (s *viewState) renderLocalUnifiedModelCatalog(st *downloadsUIState) {
	s.renderUnifiedModelCatalog(unifiedCatalogOpts{nodeKey: "local", targetLabel: tr("models.catalog.local_target"), rawDeviceJSON: s.device.Snapshot, source: &st.modelSource, onSourceChange: st.setDirectModelSource})
}
func (s *viewState) renderRemoteUnifiedModelCatalog(node core.NodeSnapshot, _ inferyard.AssetScan) {
	s.renderUnifiedModelCatalog(s.modelsCatalogOpts(true, node))
}
func (s *viewState) renderUnifiedModelCatalog(opts unifiedCatalogOpts) {
	snap, st, ml, nk := s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON), s.ensureModelCatalogUI(), &s.modelLibrary, opts.nodeKey
	if len(snap.Families) == 0 {
		mdlIf(s.isCatalogSpotlightPending(opts), func() { renderCatalogGridSkeleton(opts) }, func() {
			rd := func() { outlineButton(tr("downloads.starter.redetect")).OnClick(s.withNotify(s.refreshDevice)) }
			emptyGuideCard(emptyGuideOptions{Icon: remixicon.Layers, Title: tr("models.catalog.empty_title"), Description: tr(pick(opts.isRemote && !opts.remoteNode.Online, "models.catalog.offline_desc", "models.catalog.empty_desc")), Surface: emptySunken, Action: mdlFn(!opts.isRemote && !s.deviceCollectionBlocked(), rd)})
		})
		return
	}
	t, q, querySig := design.TokensOf(), &ml.catalogQuery, bindSignal(&ml.catalogQuery, false)
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	orderState, srcLbl, h2 := pageWindowState("catalog-display-order-"+nk, func() []string { return nil }), tr("downloads.models.source_label"), tr("library.section.catalog_models")
	mdH, srcS := sy.MinHeight(t.Control.MD), sy.Of(mdlFullW, sy.MinHeight(t.Control.MD))
	hEl, curEl := func() { hCenter(0, func() { heading(h2, 2) }).Style(mdH) }, func() { s.renderCatalogChipGroup("cat-cur-", mdlCatCurations, &st.curationFilter, true, false) }
	seg := func() { modelSourceSegmented(srcLbl, opts.source, "ModelScope", opts.onSourceChange) }
	srcEl := func() { hShrink(0, seg).Key("catalog-source-slot-" + nk).Style(srcS) }
	mdlFillCol(0, func() {
		mdlStartRow(g.Tight, mdlDo(func() { hWrapCenter(g.Tight, mdlDo(hEl, curEl)).Style(mdlGrow1, sy.MinWidth(240), mdlFullW) }, srcEl)).Style(mdlSpBet, mdlWrap)
		mdlFillCol(0, func() {
			bar, resW, m := ui.Row().Key("catalog-filter-bar").Style(wFill, sy.Align(sy.Center), sy.Gap(g.Tight), mdlWrap, mdlMin0, mdlSpBet), catalogEngineSelectWidth()+g.Tight, design.TactileButtonMetricsFor(design.SizeSM)
			mdlWhen(st.engineName != "", func() {
				resW += min(currentTheme().Rem(16), mdlBtnW(design.ButtonSecondary, design.SizeSM, s.engineVersionFilterLabel(st.engineName))+m.IconSize+m.IconGap+2) + g.Tight
			})
			availW, ph, ocLbl, fams := max(float32(120), containerWidth(bar, 0)-resW), tr("models.search.catalog_placeholder"), tr("models.catalog.only_compatible"), s.catalogEngineFilterFamilies(nk, snap, st.engineFilter)
			clearVer, onEng := s.withNotify(func() { st.engineName = "" }), func(string) { st.engineName = "" }
			sIn := func() { modelCardSearchControl("catalog-models-search", q, ph).Style(mdlMin0, sy.Shrink(1)) }
			sBox, eSel, vPill := func() { withContainerWidthHint(availW, sIn) }, func() { renderEngineFilterSelect("catalog-engine-select", fams, &st.engineFilter, onEng) }, func() { s.renderEngineVersionFilterPill(st.engineName, clearVer) }
			iChips, ocChip := func() { s.renderCatalogChipGroup("cat-intent-", mdlCatIntents, &st.intentFilter, false, true) }, func() { sweepOptionChip("catalog-only-compat", ocLbl, &st.onlyCompatible) }
			bar.Children(mdlDo(func() { hCenter(g.Tight, mdlDo(sBox, eSel, vPill)).Style(mdlFullW, mdlMin0) }, func() { hWrapCenter(g.Tight, mdlDo(iChips, ocChip)).Style(mdlMin0, mdlFullW) }))
		}).Key("catalog-filter-section-"+nk).Style(sy.Padding(in.NestedY, 0, 0, 0), siblingPositionTransition())
		ui.Dynamic(func() {
			*q = querySig.Get()
			query, hideIncompat := strings.ToLower(mdlTrim(*q)), st.onlyCompatible && mdlTrim(*q) == ""
			compat, incompat := s.filterCatalogFamilies(snap.Families, st, query, design.ContextLocale())
			shown, hasPrimary, primaryFam := pick(hideIncompat, compat, append(slices.Clone(compat), incompat...)), false, mdlCatFam{}
			totalShown := len(shown)
			if st.engineFilter != "all" && len(compat) > 0 {
				if idx := slices.IndexFunc(compat, func(f mdlCatFam) bool {
					p := s.catalogLaunchFor(f, f.BestVariant)
					return st.engineName == "" || p.ready || p.checking
				}); idx >= 0 {
					primaryFam, hasPrimary, shown = compat[idx], true, append(slices.Clone(compat[:idx]), shown[idx+1:]...)
				}
			}
			scopeKey := mdlFmt("%s|%s|%s|%s|%s|%t|%s", nk, st.engineFilter, st.engineName, st.intentFilter, st.curationFilter, hideIncompat, query)
			mdlWhen(orderState != nil && len(shown) > 1, func() {
				if len(*orderState) > 1 && (*orderState)[0] == scopeKey {
					byID := make(map[string]mdlCatFam, len(shown))
					mdlEach(shown, func(f mdlCatFam) { byID[f.ID] = f })
					shown = append(mdlFilterMap((*orderState)[1:], func(id string) (mdlCatFam, bool) { f, ok := byID[id]; delete(byID, id); return f, ok }), retainSlice(shown, func(f mdlCatFam) bool { return byID[f.ID].ID != "" })...)
				}
				*orderState = append([]string{scopeKey}, mdlMap(shown, func(f mdlCatFam) string { return f.ID })...)
			})
			drawSpot, pickVer := func() { s.renderCatalogSpotlightPrimary(primaryFam, opts, &snap) }, func(n string) { st.engineName = n; s.notify() }
			spot, inspLbl := func(p collapseSpacing) { collapseRevealPadded("catalog-spotlight-wrap-"+nk, hasPrimary, p, drawSpot) }, tr("models.catalog.drawer.inspect_req")
			mdlFillCol(0, func() {
				mdlRevTop("catalog-versions-wrap-"+nk, st.engineFilter != "all", func() { s.renderEngineVersionSwitcherRow(st.engineFilter, st.engineName, totalShown, pickVer) })
				mdlIf(hasPrimary && len(shown) == 0, func() { spot(collapseSpacing{Top: in.NestedY}) }, func() {
					mdlFillCol(g.Tight, func() {
						if len(shown) == 0 {
							reset := s.withNotify(s.resetModelSearch)
							mdlIf(st.engineFilter == "all", func() { modelCardSearchNoMatch(reset) }, func() {
								se := st.engineFilter == inferyard.StrataFamily && s.supportedModelsCount(nk, snap, st.engineFilter, st.engineName) == 0
								emptyGuideCard(emptyGuideOptions{Icon: remixicon.FileSearch, Title: pick(se, tr("models.catalog.engine.strata_empty_title"), trf("models.catalog.engine.no_matches", "name", cmp.Or(st.engineName, engineFamilyTitle(st.engineFilter, st.engineFilter)))), Description: pick(se, tr("models.catalog.engine.strata_empty_desc"), ""), Surface: emptySunken, Action: func() { ghostButton(tr("models.catalog.browse_all")).OnClick(reset) }})
							})
							return
						}
						mdlFillCol(0, func() {
							spot(collapseSpacing{Bottom: in.NestedY})
							renderModelCardGrid("unified-catalog-grid-"+nk, modelCardGridColumns(len(shown)), func() {
								mdlEach(shown, func(f mdlCatFam) { s.renderCatalogFamilyCard(f, opts) })
							})
						})
					}).Key("unified-catalog-results-"+nk).Style(sy.MinHeight(220), sy.Padding(in.NestedY, 0, 0, 0))
				})
				mdlRevTop("catalog-unsupported-fold-wrap-"+nk, hideIncompat && len(incompat) > 0, func() {
					rowS := sy.Of(mdlMin0, sy.Padding(in.ControlY, in.NestedY), sy.Radius(t.Radius.Control), sy.Background(c.Sunken))
					design.FoldKeyed("catalog-unsupported-fold-"+nk, trf("models.catalog.fold.unsupported", "count", len(incompat)), func() {
						vStack(g.Atomic, func() {
							for _, f := range incompat {
								v, sub, fid := f.BestVariant, mdlJoin(" / ", f.Params, f.BestVariant.Quantization), f.ID
								t1, t2 := func() { truncTextMiddle(f.Title, ty.Caption, 600, c.FgPrimary, false) }, func() { mdlIfTip(mutedNum(sub).Style(mdlOneLine), sub, ty.Caption) }
								b1, b2, b3 := func() { vGrow(g.Atomic, mdlDo(t1, t2)).Style(sy.MinWidth(140)) }, func() { smBadge(catalogFitReasonText(v.Fit), mdlSN, badgeOutline) }, func() { inlineButton(design.ButtonGhost, inspLbl).OnClick(func() { s.mdlOpenDrawer(nk, fid, v.ID) }) }
								toolbarRow(mdlDo(b1, b2, b3)).Key("cat-unsup-" + nk + "-" + fid).Style(rowS)
							}
						})
					})
				})
			})
		})
	}).Key("catalog-dir-" + nk)
}
func (s *viewState) renderCatalogChipGroup(keyPrefix string, items [][2]string, target *string, tabularNonAll, wrap bool) {
	t := design.TokensOf()
	in, c, ty := t.Space.Inset, t.Color, t.Type
	cs := sy.Of(sy.MinHeight(t.Control.XS), sy.Padding(in.ControlY, in.ControlCompact), sy.Radius(t.Radius.Control))
	pick(wrap, hWrapCenter, hShrink)(t.Space.Rel.Atomic, func() {
		for _, it := range items {
			id, lbl, act := it[0], tr(it[1]), *target == it[0]
			chip := ui.Row().Key(keyPrefix+id).Style(sy.Align(sy.Center), cs).Role(ui.RoleButton).Focusable().Label(lbl).Checked(act)
			if act {
				applySweepSelectableStyle(chip, true, c.BorderStrong, c.BorderDefault)
			} else {
				chip.Style(sy.Background(c.Sunken), sy.Hover(sy.Background(c.SurfaceHover)), sy.Pressed(sy.Background(c.SurfacePressed)), styleIf(currentPreferences().HighContrast, border1(c.BorderDefault)))
			}
			fg, w, tab, sw := pick(act, mdlStateFg(mdlSA), c.FgSecondary), pick(act, 600, 500), tabularNonAll && id != "all", sy.MinWidth(boldStableWidth(lbl, ty.Caption))
			txt := func() { truncText(lbl, ty.Caption, w, fg, tab) }
			chip.Children(func() { boxOf(txt, sw, mdlCtrAll) }).OnClick(s.withNotify(func() { *target = id }))
		}
	}).Style(mdlMin0, mdlFullW)
}
func catalogEngineSelectWidth() float32 {
	t, maxW := design.TokensOf(), cachedMeasureTextWidth(tr("models.catalog.engine.all"), design.TokensOf().Type.Body, 0, false)
	for _, f := range catalogEngineFilterOrder {
		maxW = max(maxW, cachedMeasureTextWidth(engineFamilyTitle(f, f), t.Type.Body, 0, false))
	}
	return min(float32(180), max(float32(132), float32(math.Ceil(float64(maxW)))+62+t.Space.Rel.Tight))
}
func renderEngineFilterSelect(key string, families []string, selected *string, onChange func(string)) {
	c := design.TokensOf().Color
	mk := func(f string) richSelectOption[string] {
		ic := func() { renderBrandEngineIcon(f, 14, c.FgPrimary) }
		return richSelectOption[string]{Value: f, Label: engineFamilyTitle(f, f), Leading: ic}
	}
	opts := append([]richSelectOption[string]{{Value: "all", Label: tr("models.catalog.engine.all"), Leading: func() { mdlIcon(remixicon.Cpu, 14, c.FgSecondary) }}}, mdlMap(families, mk)...)
	spec := studioSelectSpec[string]{Key: key, Name: tr("models.catalog.engine.label"), Selected: selected, Options: opts, MinPopupW: 160, Rich: true}
	boxOf(mdlDo(func() { bindSignal(selected, true, onChange) }, func() { renderStudioSelect(spec) }), sy.Width(catalogEngineSelectWidth()), mdlFullW, mdlNoShr).Key(key + "-wrap")
}
func (s *viewState) catalogEngineFilterFamilies(nk string, snap inferyard.ModelCatalogSnapshot, active string) []string {
	empty := len(snap.Families) == 0
	return retainSlice(catalogEngineFilterOrder, func(f string) bool { return f == active || empty || s.supportedModelsCount(nk, snap, f, "") > 0 })
}
func (s *viewState) renderCatalogFamilyCard(fam inferyard.ModelCatalogFamily, opts unifiedCatalogOpts) {
	t, loc, v := design.TokensOf(), design.ContextLocale(), fam.BestVariant
	bestPlan, famInst := s.catalogLaunchFor(fam, v), s.catalogFamilyInstalled(fam)
	v.Fit = bestPlan.fit
	g, c, ty := t.Space.Rel, t.Color, t.Type
	unm := tr("models.catalog.unmeasured")
	engS, szS, hf := starterEngineLabel(core.CatalogVariantEngineFamily(v)), catalogHumanSize(v.DownloadBytes), isHuggingFaceOnlyVariant(v)
	ident := resolveCatalogVariantIdentity(fam, v)
	orgLbl := cmp.Or(ident.Org, fam.Publisher)
	specTail := joinNonEmptyParts(fam.Params, v.Quantization, engS)
	varLbl := joinNonEmptyParts(pick(v.DownloadBytes > 0, szS, ""), trf("models.catalog.variants_count", "count", len(fam.Variants)))
	sumTxt := cmp.Or(mdlTrim(v.Summary.ForLocale(loc)), mdlTrim(fam.Summary.ForLocale(loc)))
	score, okEv := mdlEvScore(v)
	curLbl := tr(pick(fam.CurationTier == "verified", "models.catalog.curation_badge.verified", "models.catalog.curation_badge.pending"))
	curFg := pick(fam.CurationTier == "verified", c.FgTertiary, c.Warning.Fg)
	cta := func() { mdlSwallow(func() { s.renderCatalogVariantCTAWithKey(fam, v, opts, true, "") }) }
	vRow := mdlDo(
		func() {
			el := mdlTxt(varLbl, ty.Caption, 500, c.FgSecondary, mdlTnum, mdlMin0, sy.Shrink(1), mdlOneLn).TruncateMiddle()
			mdlIfTip(el, varLbl, ty.Caption)
		},
		func() { mdlChev(13, c.FgTertiary).Style(sy.GroupHover(sy.TextColor(c.FgPrimary))).Role(ui.RoleNone) },
	)
	fitExtra := func() {
		mdlWhen(bestPlan.installed || famInst.best != nil, func() {
			mdlT("·", ty.Caption, 400, c.FgTertiary, false, false, mdlNoShr)
			if bestPlan.installed {
				mdlT(tr("downloads.badge.installed"), ty.Caption, 500, c.Success.Fg, false, false, mdlNoShr)
			} else {
				sibLbl := trf("models.catalog.installed_sibling_badge", "quant", cmp.Or(famInst.best.variant.Quantization, famInst.best.variant.ID))
				el := mdlTxt(sibLbl, ty.Caption, 500, c.Info.Fg, mdlMin0, sy.Shrink(1), mdlOneLn).TruncateMiddle()
				mdlIfTip(el, sibLbl, ty.Caption)
			}
		})
		mdlWhen(hf, func() {
			mdlT("·", ty.Caption, 400, c.FgTertiary, false, false, mdlNoShr)
			design.Tooltip(mdlTxt(tr("models.catalog.hf_only_badge"), ty.Caption, 400, c.Warning.Fg, mdlMin0, sy.Shrink(1), mdlOneLn).TruncateMiddle(), tr("models.catalog.hf_only_tooltip"))
		})
	}
	cardAria := trf("models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants))
	modelGridCardShell(cmp.Or(opts.keyPrefix, "cat")+"-fam-"+opts.nodeKey+"-"+fam.ID, cardAria, s.modelCatalog.drawerOpen && s.modelCatalog.drawerFamilyID == fam.ID, func() {
		// 1. Identity block (24px title row + 2-line subtitle: org/derived + speed, then spec tail)
		mdlFillCol(g.Tight, func() {
			fillRow(g.Tight, func() {
				rowOf(g.Tight, func() {
					modelIconBox(ident.Org, t.Space.Scale.S6, t.Radius.SM)
					te := mdlTxt(fam.Title, ty.Body, 600, c.FgPrimary, mdlMin0, sy.Shrink(1), mdlOneLn).TruncateMiddle()
					mdlIf(sumTxt != "", func() { design.TooltipVisual(te, fam.Title+"\n"+sumTxt) }, func() { design.TooltipIfTruncated(te, fam.Title, fam.Title, ty.Body, true) })
				}, growMin0, sy.Align(sy.Center))
				if okEv {
					mdlTxt(score, ty.Body, 600, c.FgPrimary, mdlTnum, noShrink, mdlOneLn)
				} else {
					mdlTxt(curLbl, ty.Caption, 500, curFg, noShrink, mdlOneLn)
				}
			}).Style(sy.MinHeight(t.Control.XS))

			fillRow(g.Tight, func() {
				ui.Row().Style(growMin0, sy.Align(sy.Center), sy.Gap(g.Atomic)).Children(func() {
					mdlWhen(orgLbl != "", func() {
						mdlTxt(orgLbl, ty.Caption, 500, c.FgSecondary, mdlNoShr, mdlOneLn)
					})
					mdlWhen(ident.Derived != nil, func() {
						mdlWhen(orgLbl != "", func() { mdlT("·", ty.Caption, 400, c.FgTertiary, false, false, mdlNoShr) })
						renderDerivedFromInline(ident.Derived, c.FgSecondary)
					})
				})
				if okEv {
					if catalogSpeedAtContext(v) {
						mdlTxt(compactCatalogSpeed(v), ty.Caption, 400, c.FgTertiary, mdlTnum, noShrink, mdlOneLn)
					} else {
						mdlTxt(curLbl, ty.Caption, 400, curFg, noShrink, mdlOneLn)
					}
				} else if fam.CurationTier == "verified" {
					mdlTxt(unm, ty.Caption, 400, c.FgTertiary, noShrink, mdlOneLn)
				}
			}).Style(sy.MinHeight(captionLineHeight()))

			fillRow(g.Tight, func() {
				ui.Row().Style(growMin0, sy.Align(sy.Center), sy.Gap(g.Atomic)).Children(func() {
					hasPrev := false
					sep := func() {
						mdlWhen(hasPrev, func() { mdlT("·", ty.Caption, 400, c.FgTertiary, false, false, mdlNoShr) })
						hasPrev = true
					}
					mdlWhen(fam.Params != "", func() {
						sep()
						mdlTxt(fam.Params, ty.Caption, 400, c.FgSecondary, mdlTnum, mdlNoShr, mdlOneLn)
					})
					mdlWhen(v.Quantization != "", func() {
						sep()
						mdlTxt(v.Quantization, ty.Caption, 500, c.FgSecondary, mdlTnum, mdlNoShr, mdlOneLn)
					})
					mdlWhen(engS != "", func() {
						sep()
						spEl := mdlTxt(engS, ty.Caption, 400, c.FgTertiary, mdlGrow0, sy.Shrink(1), mdlOneLn).TruncateMiddle()
						mdlIfTip(spEl, specTail, ty.Caption)
					})
				})
			}).Style(sy.MinHeight(captionLineHeight()))
		})

		// 2. Fit bar + quiet bottom bar aligned to Control.MD with SizeMD CTA
		mdlCol(g.Group, func() {
			renderCatalogCardFitBar(v.Fit, bestPlan.assess, fitExtra)
			fillRow(g.Tight, func() {
				fillRow(g.Atomic, vRow).Style(growMin0)
				cta()
			}).Style(sy.MinHeight(t.Control.MD))
		}, mdlFill, mdlGrow1, sy.Justify(sy.End))
	}).Focusable().Style(sy.Cursor(sy.CursorPointer)).OnClick(func() { s.mdlOpenDrawer(opts.nodeKey, fam.ID, v.ID) })
}
func catalogSourcePref(o unifiedCatalogOpts) string {
	return cmp.Or(mdlTrim(mdlDeref(o.source)), "huggingface")
}
func isPolystrataCatalogEntry(e core.CatalogEntry) bool {
	return e.Format == "strata_pack" || mdlTrim(e.PolystrataFamily) != ""
}
func catalogPreferredURL(e core.CatalogEntry, src string) string {
	return pick(e.ModelScopeOnly() || (src == "modelscope" && e.MirrorURL != ""), e.MirrorURL, e.URL)
}
func starterOptionFromVariant(v mdlCatVar, locale string) starterOption {
	sp := func(s string) *string { return pick(s != "", mdlPtr(s), (*string)(nil)) }
	return starterOption{Engine: core.CatalogVariantEngineFamily(v), Backend: v.Fit.Backend, ModelID: v.ID, ModelTitle: v.Title.ForLocale(locale), Family: sp(v.PolystrataFamily), Size: sp(v.PolystrataModel), ModelFormat: v.Format, RecommendedContext: v.RecommendedContext, RecommendedArgs: slices.Clone(v.RecommendedArgs)}
}
func (s *viewState) renderCatalogVariantCTAWithKey(fam mdlCatFam, v mdlCatVar, opts unifiedCatalogOpts, compact bool, ctaKey string) {
	t, loc, st := design.TokensOf(), design.ContextLocale(), &s.modelCatalog
	entry, srcPref := core.CatalogEntryFromVariant(fam, v, loc), catalogSourcePref(opts)
	req, activeURL, defKey, dl := core.NodeDownloadStartRequest{}, "", "cat-dl-local-"+entry.ID, false
	if opts.isRemote {
		req = remoteCatalogModelRequest(entry, srcPref)
		dl, defKey = remoteDownloadInFlight(opts.remoteNode, req.Title, req.SourceURL), "cat-dl-remote-"+opts.nodeKey+"-"+entry.ID
	} else {
		activeURL, dl = catalogPreferredURL(entry, srcPref), s.isModelEntryDownloading(entry)
	}
	disabled := dl || s.busy || pick(opts.isRemote, !opts.remoteNode.Online || req.SourceURL == "", activeURL == "" && !isPolystrataCatalogEntry(entry))
	row := mdlEndRow(t.Space.Rel.Tight, t.Control.MD, nil)
	mdlStyle(row, compact, sy.MinWidth(max(mdlBtnW(design.ButtonSecondary, design.SizeMD, tr("downloads.action.download")), mdlBtnW(design.ButtonSecondary, design.SizeMD, tr("downloads.action.downloading")), dotBadgeMinWidth(mdlDetailSz(), 2*t.Space.Rel.Tight+2, tr("downloads.badge.installed")))))
	row.Children(func() {
		if !dl {
			u, mu := entry.URL, entry.MirrorURL
			p := s.catalogLaunchFor(fam, v)
			instModel, inst := p.model, p.installed
			if !inst && !s.remoteView() && s.isModelEntryDownloaded(entry) {
				if matched, ok := findOne(s.activeRegistry().Models, func(m mdlModel) bool {
					return u != "" && (m.SourceURL == u || (mu != "" && m.SourceURL == mu))
				}); ok {
					instModel, inst = matched, true
				} else {
					inst = true
				}
			}
			if !inst {
				if matched, ok := findOne(s.activeRegistry().Models, func(m mdlModel) bool {
					return u != "" && (m.SourceURL == u || (mu != "" && m.SourceURL == mu))
				}); ok {
					instModel, inst = matched, true
				}
			}
			if !inst && !s.remoteView() {
				if opt := starterOptionFromVariant(v, loc); s.isStarterOptionInstalled(opt) {
					if m, ok := s.matchStarterModelIn(s.activeRegistry(), opt, true, true); ok {
						instModel = m
					}
					inst = true
				}
			}
			if inst {
				svc, running := core.EngineState{}, false
				if instModel.Name != "" {
					svc, running = s.findRunningServiceByModelEngine(instModel.Name, p.engine.Name)
					callIf(!running, func() { svc, running = s.findRunningServiceByModelEngine(instModel.Name, "") })
				}
				if !compact {
					if p.canLaunch() {
						s.renderInstalledServiceActions(svc, running, func(c bool) { st.drawerOpen = false; s.launchStarterPair(p.opt, p.model, p.engine, c); s.notify() })
						return
					}
					if !s.remoteView() {
						if opt := starterOptionFromVariant(v, loc); s.isStarterOptionInstalled(opt) {
							s.renderStarterInstalledCTAs(opt)
							return
						}
					}
					outlineButton(tr("downloads.action.view_installed")).Style(mdlSelfC).Label(tr("downloads.action.view_installed") + " · " + fam.Title).OnClick(s.withNotify(func() {
						st.drawerOpen = false
						s.openInstalledModel(instModel)
					}))
					return
				}
				if running {
					sizedIconLabelButton(design.ButtonSecondary, design.SizeMD, buttonIconLeading, remixicon.Server, tr("overview.rec.action.view_service")).Style(mdlSelfC).Label(tr("overview.rec.action.view_service") + " · " + fam.Title).OnClick(s.withNotify(func() {
						st.drawerOpen = false
						s.navigateTo("services", "")
					}))
					return
				}
				if p.canLaunch() {
					rsn := pick(opts.isRemote, "", cmp.Or(s.standaloneStartBlockReason(), pick(s.serveProbing, tr("models.serve.blocked.probing"), "")))
					dis := rsn != "" || s.busy || !s.activeNodeOnline()
					mdlTipVis(sizedIconLabelButton(design.ButtonSecondary, design.SizeMD, buttonIconLeading, remixicon.Play, tr("common.start")).Style(mdlSelfC).Label(tr("common.start")+" · "+fam.Title).Disabled(dis).OnClick(s.withNotify(func() {
						st.drawerOpen = false
						s.launchModelWithBudgetFallback(p.model, p.engine.Name)
					})), rsn)
					return
				}
				sizedIconLabelButton(design.ButtonOutline, design.SizeMD, buttonIconLeading, remixicon.ArrowRight, tr("downloads.action.view_installed")).Style(mdlSelfC).Label(tr("downloads.action.view_installed") + " · " + fam.Title).OnClick(s.withNotify(func() {
					st.drawerOpen = false
					s.openInstalledModel(instModel)
				}))
				return
			}
		}
		hasSibling := !compact && !dl && s.catalogFamilyInstalled(fam).best != nil
		sizeKey := pick(hasSibling, "models.catalog.spot.download_alongside_size", "models.catalog.spot.download_size")
		lbl := pick(!compact && !dl && entry.Bytes > 0, trf(sizeKey, "size", catalogHumanSize(entry.Bytes)), tr(pick(dl, "downloads.action.downloading", "downloads.action.download")))
		btn := morphingLabelButton(cmp.Or(ctaKey, defKey), pick(dl || compact, design.ButtonSecondary, design.ButtonPrimary), design.SizeMD, lbl).Style(mdlSelfC).Label(trf("downloads.model_drawer.download_this_label", "id", entry.ID)).Disabled(disabled)
		goDL := s.withNotify(func() {
			st.drawerOpen = false
			if opts.isRemote || isPolystrataCatalogEntry(entry) || activeURL != "" {
				m := core.CatalogVariantModel(fam, v)
				s.requestModelDownload(catalogDownloadIntent(pick(opts.isRemote, &opts.remoteNode, nil), entry, &m, core.CatalogVariantEngineFamily(v), srcPref, activeURL, &req))
			}
		})
		mdlWhen(!dl, func() { btn.OnClick(goDL) })
	})
}
func (s *viewState) renderModelFamilyDrawer() {
	st, opts := s.ensureModelCatalogUI(), s.modelsCatalogOpts(s.remoteView(), s.activeNode())
	snap, fam, found := mdlCatSnap{}, mdlCatFam{}, false
	mdlWhen(st.drawerOpen && st.drawerFamilyID != "", func() {
		snap = s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)
		if fam, found = findCatalogFamily(snap.Families, st.drawerFamilyID); found {
			c, e := s.filterCatalogFamilies([]mdlCatFam{fam}, pick(s.selected == "models" && s.modelsTab == modelsTabDownloadable, st, &modelCatalogUIState{engineFilter: "all", intentFilter: "all", curationFilter: "all"}), "", "")
			fam, found = findCatalogFamily(append(c, e...), st.drawerFamilyID)
		}
	})
	if !found || len(fam.Variants) == 0 {
		st.drawerOpen = false
		title := tr("models.catalog.drawer.title")
		drawer(&st.drawerOpen, drawerOptions{Label: title, Title: title}, nil)
		return
	}
	sel, okSel := mdlFind(fam.Variants, func(v mdlCatVar) bool { return v.ID == st.drawerVariantID })
	mdlWhen(!okSel, func() { sel = fam.BestVariant })
	t, loc, dSz := design.TokensOf(), design.ContextLocale(), mdlDetailSz()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	links, cls := modelCatalogHomepages(core.CatalogEntryFromVariant(fam, sel, loc), catalogSourcePref(opts)), s.withNotify(func() { st.drawerOpen = false })
	selIdent := resolveCatalogVariantIdentity(fam, sel)
	cta := func() { s.renderCatalogVariantCTAWithKey(fam, sel, opts, false, "family-drawer-cta") }
	drawer(&st.drawerOpen, drawerOptions{
		Label: fam.Title, Title: fam.Title, Subtitle: joinNonEmptyParts(fam.Params, fam.Architecture), ID: sel.ID, CopyableID: true, ScrollKey: "unified-family-drawer-scroll", Width: ui.Untrack(func() float32 { return ui.Current().Theme().Space(116) }),
		HeaderTools: func() { s.modelCardHomepageButtons(fam.Title, links) }, Footer: mdlDo(func() { button(tr("common.close")).Style(mdlSelfC).OnClick(cls) }, cta),
	}, func(ui.Element) {
		hfMsg, argsTxt, aH3 := tr("downloads.model_drawer.hf_only_notice"), sel.Engine+" "+strings.Join(sel.RecommendedArgs, " "), tr("models.catalog.drawer.args_heading")
		hfFn := func() { compactNotice(mdlSW, hfMsg) }
		selPlan, famInst := s.catalogLaunchFor(fam, sel), s.catalogFamilyInstalled(fam)
		cmpFn := mdlFn(!selPlan.installed && famInst.best != nil, func() {
			renderCatalogComparisonStrip(computeCatalogVariantDelta(*famInst.best, fam, sel, selPlan), false)
		})
		drawerOrg := cmp.Or(selIdent.Org, fam.Publisher)
		s1, s2, s3, s4 := func() {
			hWrapCenter(g.Tight, mdlDo(
				func() {
					hCenter(g.Atomic, mdlDo(func() { modelIconBox(selIdent.Org, 20, t.Radius.XS) }, mdlFn(drawerOrg != "", func() { mdlTxt(drawerOrg, ty.Caption, 600, c.FgPrimary, mdlNoShr, mdlOneLn) })))
				},
				mdlFn(selIdent.Derived != nil, func() {
					mdlWhen(drawerOrg != "", func() { tertiaryCaption("·") })
					renderDerivedFromInline(selIdent.Derived, c.FgSecondary)
				}),
				func() { mdlCurBadge(sel.CurationTier) },
				mdlFn(selPlan.installed, func() { mdlBadge("downloads.badge.installed", mdlSS, badgeSoft) }),
			))
		}, func() { prettyText(fam.Summary.ForLocale(loc)) }, func() { renderCatalogMemoryBar(selPlan.fit) }, func() { mdlRev("catalog-drawer-hf-only", isHuggingFaceOnlyVariant(sel), hfFn) }
		vStack(g.Section, func() {
			vStack(g.Atomic, mdlDo(s1, s2, s3, mdlFn(selPlan.assess.Live.Known || selPlan.assess.Hardware.Known, func() { renderDualLayerMemoryBadges(selPlan.assess) }), cmpFn, func() { renderLiveMemoryBudgetHint(selPlan) }, s4))
			vStack(g.Tight, func() {
				heading(tr("models.catalog.drawer.variants_heading"), 3)
				cardInsetWell(mdlFillCol(0, func() {
					mdlDivList(fam.Variants, func(v mdlCatVar) {
						plan := s.catalogLaunchFor(fam, v)
						v.Fit = plan.fit
						row, vid := mdlWellRow("fam-dw-var-"+v.ID, v.Quantization+" "+v.Engine, v.ID == sel.ID), v.ID
						score, okSc := mdlEvScore(v)
						hasEv, ctxS := okSc && v.Evidence.SpeedTPS != nil, pick(v.RecommendedContext > 0, starterContextShort(v.RecommendedContext), "")
						dTxt, rec := pick(hasEv, score+"  "+compactCatalogSpeed(v), catalogFitReasonText(v.Fit)), v.ID == fam.BestVariant.ID && !plan.missingSource && plan.fit.Level != "incompatible"
						if !plan.installed && famInst.best != nil {
							if deltaS := formatCatalogDeltaSummary(computeCatalogVariantDelta(*famInst.best, fam, v, plan), false); deltaS != "" {
								dTxt = pick(dTxt != "", dTxt+" · "+deltaS, deltaS)
							}
						}
						var quantEl, detailEl ui.Element
						szS, engS, hf := catalogHumanSize(v.DownloadBytes), starterEngineLabel(core.CatalogVariantEngineFamily(v)), isHuggingFaceOnlyVariant(v)
						vIdent := resolveCatalogVariantIdentity(fam, v)
						qEl, recB := func() { quantEl = mdlT(v.Quantization, ty.Body, 600, c.FgPrimary, false, true, mdlFullW) }, func() { mdlBadge("models.catalog.drawer.recommended", mdlSI, badgeSoft) }
						instRowB := func() { mdlBadge("downloads.badge.installed", mdlSS, badgeSoft) }
						tKids, bKids := mdlDo(func() { modelIconBox(vIdent.Org, t.Space.Scale.S4, t.Radius.XS) }, qEl, func() { mdlTag(engS) }, mdlFn(plan.installed, instRowB), mdlFn(rec, recB), mdlFn(hf, renderHuggingFaceOnlyBadge)), mdlDo(mdlFn(vIdent.Org != "", func() { secondaryCaption(vIdent.Org).Style(mdlNoShr, mdlOneLn) }), func() { mdlDetailNum(szS) }, mdlFn(ctxS != "", func() { mdlDetailNum(ctxS) }))
						topL, topR := func() { hWrapCenter(g.Atomic, tKids).Style(mdlGrow0) }, func() { mdlNoShrink(func() { mdlFitBadge(v.Fit.Level) }) }
						dC, botL := pick(hasEv, c.FgSecondary, c.FgTertiary), func() { hShrink(g.Tight, bKids) }
						botR := func() { mdlGrow(); detailEl = mdlT(dTxt, dSz, 400, dC, true, false, mdlFullW) }
						row.OnClick(s.withNotify(func() { st.drawerVariantID = vid })).Children(mdlDo(func() { mdlStartRow(g.Tight, mdlDo(topL, topR)) }, func() { toolbarRow(mdlDo(botL, botR)).Style(mdlMin0) }))
						var tips []string
						mdlDo(func() { appendTruncatedTip(&tips, quantEl, v.Quantization, ty.Body, 600) }, mdlFn(dTxt != "", func() { appendTruncatedTip(&tips, detailEl, dTxt, dSz, 400) }))()
						mdlTip(row, strings.Join(tips, "\n"))
					})
				}))
			}).Key("fam-drawer-variants").Style(siblingPositionTransition())
			argsToks := append([]string{sel.Engine}, sel.RecommendedArgs...)
			collapseReveal("catalog-drawer-args", len(sel.RecommendedArgs) > 0, g.Atomic, func() {
				s.studioCodeBlock(studioCodeBlockOptions{
					Key:       "catalog-drawer-args-" + sel.ID,
					Title:     aH3,
					Lang:      "sh",
					Code:      formatShellCommandMultiline(argsToks, false, false),
					CopyText:  argsTxt,
					CopyLabel: tr("common.copy"),
					OnCopy:    s.copyUsageText,
					Compact:   true,
				})
			})
			s.renderDrawerCommunityBenchmarks(sel.ID, snap.Hardware.GPULabel)
		})
	})
}
func (plan catalogLaunch) canLaunch() bool {
	return plan.installed && plan.ready && plan.fit.Level != "incompatible"
}
func (s *viewState) catalogLaunchFor(fam mdlCatFam, v mdlCatVar) catalogLaunch {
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
	kvFactor := core.ExtraArgsKVFactor(opt.Engine, opt.RecommendedArgs)
	estGB := v.EstimatedLaunchGBFor(opt.RecommendedContext, kvFactor)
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
		liveBudget, _, _ = s.modelMemoryBudget(mem, pick(installed, m.Name, ""), eng.Name, opt.RecommendedContext, pick(opt.Backend == "cpu", mdlPtr(0), (*int)(nil)), kvFactor)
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
	assessModel := m
	if mdlPosInt64(assessModel.EffectiveMemoryBytes()) == 0 && v.DownloadBytes > 0 {
		sz := v.DownloadBytes
		assessModel.SizeBytes = &sz
	}
	gpuPtr := pick(opt.Backend == "cpu", mdlPtr(0), (*int)(nil))
	exclID := pick(installed && eng.Name != "", core.ServiceIDFor(m.Name, eng.Name), "")
	assess := s.assessDualLayerMemoryFor(assessModel, cmp.Or(eng.Name, opt.Engine), opt.RecommendedContext, gpuPtr, opt.RecommendedArgs, exclID)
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
func (s *viewState) renderCatalogNextAction(fam mdlCatFam, v mdlCatVar, opts unifiedCatalogOpts, plan catalogLaunch) {
	ctaKey := "spot-next-cta-" + opts.nodeKey
	heroVar := pick(opts.showBrowseAll, design.ButtonSecondary, design.ButtonPrimary)
	cta := func(vr mdlBtnV, l string) ui.Element { return morphingLabelButton(ctaKey, vr, design.SizeMD, l) }
	if !plan.installed {
		s.renderCatalogVariantCTAWithKey(fam, v, opts, opts.showBrowseAll, ctaKey)
	} else if !plan.ready && plan.checking {
		cta(design.ButtonSecondary, tr("engine.badge.checking")).Disabled(true)
	} else if !plan.ready {
		ch, allowVer := s.modelEngineChoices(plan.model, s.modelEngineInventory(s.activeRegistry().Engines)), !s.catalogEngineFilterActive() || s.modelCatalog.engineName == ""
		b, ok := mdlFind(ch.install, func(b mdlEng) bool { return b.Family == plan.opt.Engine && allowVer })
		chkLbl := tr(pick(ch.checking, "engine.badge.checking", "models.catalog.spot.check_engine"))
		mdlIf(ok, func() {
			lbl := modelEngineLabel(b)
			mdlTipVis(cta(heroVar, trf("models.card.install_engine", "engine", lbl)).Label(trf("models.card.install_engine_label", "engine", lbl, "model", plan.model.Name)).Disabled(!s.activeNodeOnline() || s.busy).OnClick(s.withNotify(func() { s.openModelEngineInstall(b, ch.releases[b.Name]) })), computeBackendChoiceLabel(lbl+" "+core.EngineDisplayVersion(b), b.Backend))
		}, func() { cta(design.ButtonSecondary, chkLbl).Disabled(ch.checking).OnClick(s.mdlNav("engines")) })
	} else if svc, running := s.findRunningServiceByModelEngine(plan.model.Name, plan.engine.Name); running {
		dis, goChat := svc.State != "running" || s.busy || s.chatTargetSwitchBlocked(s.chatServiceTargetID(svc)), s.withNotify(func() { s.openChatForService(svc) })
		hCenter(design.TokensOf().Space.Rel.Tight, mdlDo(func() { outlineButton(tr("overview.rec.action.view_service")).OnClick(s.mdlNav("services")) }, func() { cta(heroVar, tr("models.serve.action.chat")).Disabled(dis).OnClick(goChat) }))
	} else {
		cta(heroVar, trf("models.card.launch", "engine", modelEngineLabel(plan.engine))).Disabled(s.busy || !s.activeNodeOnline()).OnClick(s.withNotify(func() { s.launchStarterPair(plan.opt, plan.model, plan.engine, true) }))
	}
}
func (s *viewState) filterCatalogFamilies(families []inferyard.ModelCatalogFamily, st *modelCatalogUIState, query, locale string) (compatible, excluded []inferyard.ModelCatalogFamily) {
	engines, darwin := s.catalogFilterEngines(st), s.activeTargetIsDarwin()
	cands := mdlFilterMap(families, func(fam mdlCatFam) (mdlCatFam, bool) {
		proj, ok := catalogFamilyForEngineOnPlatform(fam, st.engineFilter, engines, darwin)
		if !ok {
			return proj, false
		}
		vars := pick(len(proj.Variants) == 0 && proj.BestVariant.ID != "", []mdlCatVar{proj.BestVariant}, proj.Variants)
		proj.Variants = mdlFilterMap(vars, func(v mdlCatVar) (mdlCatVar, bool) {
			mdlWhen(st.intentFilter == "long_context", func() { v = v.ForRun(v.Engine, v.Fit.Backend, catalog.LongContext) })
			plan := s.catalogLaunchFor(proj, v)
			v, v.Fit, v.Ready = plan.variant, plan.fit, plan.canLaunch()
			return v, !plan.missingSource && (st.intentFilter != "long_context" || plan.opt.RecommendedContext >= catalog.LongContext) && v.MatchesFilters(proj.Intents, proj.MaxContext, st.intentFilter, st.curationFilter)
		})
		if len(proj.Variants) == 0 {
			return proj, false
		}
		proj.BestVariant = proj.Variants[0]
		matchV := func(v mdlCatVar) bool {
			return strings.Contains(strings.ToLower(v.ID+" "+v.Title.ForLocale(locale)+" "+v.Publisher+" "+v.Engine+" "+starterEngineLabel(core.CatalogVariantEngineFamily(v))+" "+v.Quantization), query)
		}
		return proj, query == "" || strings.Contains(strings.ToLower(proj.Title+" "+proj.Publisher+" "+proj.BaseModel+" "+proj.Architecture+" "+proj.Params+" "+proj.Summary.ForLocale(locale)), query) || slices.ContainsFunc(proj.Variants, matchV)
	})
	for _, f := range catalog.RankModels(cands, st.intentFilter) {
		mdlAddIf(pick(f.BestVariant.Fit.Level == catalog.FitIncompatible, &excluded, &compatible), true, f)
	}
	return
}
func (s *viewState) launchableSpotlight(snap inferyard.ModelCatalogSnapshot) inferyard.ModelCatalogSnapshot {
	snap.Families, _ = s.filterCatalogFamilies(snap.Families, &modelCatalogUIState{engineFilter: "all", intentFilter: "all", curationFilter: "all"}, "", "")
	snap.Spotlight = catalog.BuildSpotlight(snap.Families)
	return snap
}
func (s *viewState) recommendedEngineFamilies() map[string]bool {
	ids, raw := map[string]bool{}, s.activeDevice().Snapshot
	snap := s.modelCatalogSnapshotFor(s.activeNodeID(), raw)
	if snap.Hardware.RAMTotalBytes == 0 && snap.Hardware.VRAMBytes == 0 {
		rec, ok := core.ParseStarterRecommendation(raw)
		mdlWhen(ok, func() { mdlEach(starterOptions(rec), func(o starterOption) { ids[o.Engine] = true }) })
		return ids
	}
	live := s.launchableSpotlight(snap)
	picks := live.Spotlight.SidePicks
	mdlWhen(live.Spotlight.Primary != nil, func() { picks = append([]mdlCatPick{*live.Spotlight.Primary}, picks...) })
	mdlEach(picks, func(p mdlCatPick) {
		f, ok := findCatalogFamily(live.Families, p.FamilyID)
		mdlWhen(ok, func() { ids[core.CatalogVariantEngineFamily(f.BestVariant)] = true })
	})
	return ids
}
func findCatalogFamily(fams []inferyard.ModelCatalogFamily, id string) (inferyard.ModelCatalogFamily, bool) {
	return mdlFind(fams, func(f mdlCatFam) bool { return f.ID == id })
}
func (s *viewState) renderOverviewModelSpotlight(isRemote bool, node core.NodeSnapshot) {
	opts := s.modelsCatalogOpts(isRemote, node)
	opts.showBrowseAll = true
	s.renderCatalogSpotlight(s.launchableSpotlight(s.modelCatalogSnapshotFor(opts.nodeKey, opts.rawDeviceJSON)), opts)
}
func (s *viewState) isCatalogSpotlightPending(opts unifiedCatalogOpts) bool {
	return s.ensureModelCatalogUI().loadingHashes[opts.nodeKey] != "" || pick(opts.isRemote, opts.remoteNode.Online && s.nodeChecking(opts.nodeKey), s.device.Refreshing)
}
func mdlSkelBars(bars ...mdlWH) {
	t := design.TokensOf()
	s := sy.Of(sy.Radius(t.Radius.XS), sy.Background(t.Color.Sunken))
	mdlEach(bars, func(b mdlWH) { ui.Box().Style(sy.Width(b[0]), sy.Height(b[1]), s) })
}
func mdlSkelHead(sz, w1, h1, w2, h2 float32) {
	t := design.TokensOf()
	ui.Box().Style(sy.Width(sz), sy.Height(sz), mdlNoShr, sy.Radius(t.Radius.Control), sy.Background(t.Color.Sunken))
	vGrow(t.Space.Rel.Atomic, func() { mdlSkelBars(mdlWH{w1, h1}, mdlWH{w2, h2}) })
}
func mdlSkelModelCard(key string, gap, headSz float32, headStart bool, top []mdlWH, head [2]mdlWH, mid mdlWH, fillH float32, bot [2]mdlWH) {
	t := design.TokensOf()
	g, bS, mkH := t.Space.Rel, sy.Of(mdlFill, sy.Height(fillH), sy.Radius(t.Radius.Control), sy.Background(t.Color.Sunken)), func() { mdlSkelHead(headSz, head[0][0], head[0][1], head[1][0], head[1][1]) }
	rTop, rHd := mdlFn(len(top) > 0, func() { hRow(0, func() { mdlSkelBars(top...) }).Style(mdlSpBet) }), func() { pick(headStart, mdlStartRow, hRow)(pick(headStart, g.Tight, g.Group), mkH) }
	rBot := mdlDo(func() { mdlSkelBars(mid); ui.Box().Style(bS) }, func() { hRow(0, func() { mdlSkelBars(bot[:]...) }).Style(mdlSpBet) })
	design.ApplyMaterial(mdlCol(gap, mdlDo(rTop, rHd, rBot), mdlFill0, sy.MinHeight(230), sy.Padding(t.Card.PaddingY, t.Card.PaddingX)).Key(key), design.MaterialCard)
}
func renderCatalogSpotlightSkeleton(opts unifiedCatalogOpts) {
	t, nk := design.TokensOf(), opts.nodeKey
	g, b1, b2 := t.Space.Rel, func() { mdlSkelBars(mdlWH{180, 18}) }, mdlFn(opts.showBrowseAll, func() { mdlSkelBars(mdlWH{96, 20}) })
	mdlWhen(!opts.hideHeading || opts.showBrowseAll, func() { mdlMinRow(t.Control.SM, 0, mdlDo(b1, b2)).Style(mdlSpBet) })
	mdlSkelModelCard("spot-skeleton-primary-"+nk, g.Tight, 42, false, []mdlWH{{160, 14}, {84, 22}}, [2]mdlWH{{200, 18}, {140, 13}}, mdlWH{240, 13}, 54, [2]mdlWH{{160, 14}, {128, t.Control.MD}})
	sideRowH, pad, sk := max(float32(50), singleLineTextHeight(t.Type.Body)+captionLineHeight()+g.Tight*2+2), sy.Padding(t.Space.Inset.NestedY, t.Card.PaddingX), "spot-skeleton-side-"+nk+"-%d"
	row := mdlDo(func() { mdlSkelHead(28, 140, 14, 180, 11) }, func() { mdlSkelBars(mdlWH{96, 13}, mdlWH{56, 13}) })
	mkS := func(i int) { mdlMinRow(sideRowH, g.Tight, row).Key(mdlFmt(sk, i)).Style(pad) }
	design.ApplyMaterial(mdlFillCol(0, func() { mdlDivList([]int{0, 1, 2}, mkS) }).Key("spot-skeleton-sides-"+nk), design.MaterialCard)
}
func renderCatalogGridSkeleton(opts unifiedCatalogOpts) {
	t, cols, nk := design.TokensOf(), modelCardGridColumns(6), opts.nodeKey
	g, md, gs := t.Space.Rel, t.Control.MD, sy.Of(mdlFill, sy.Columns(sy.Repeat(cols, sy.Fr(1))), sy.Gap(t.Space.Rel.Group))
	r1, r2 := mdlDo(func() { hCenter(g.Tight, func() { mdlSkelBars(mdlWH{150, 20}, mdlWH{72, 24}, mdlWH{72, 24}) }) }, func() { mdlSkelBars(mdlWH{200, md}) }), func() { mdlSkelBars(mdlWH{240, md}, mdlWH{140, md}) }
	cards := func() {
		for i := range cols * 2 {
			mdlSkelModelCard(mdlFmt("catalog-skeleton-card-%s-%d", nk, i), g.Group, 32, true, nil, [2]mdlWH{{150, 16}, {120, 14}}, mdlWH{200, 14}, 52, [2]mdlWH{{76, 24}, {88, 28}})
		}
	}
	vStack(g.Tight, mdlDo(func() { mdlMinRow(md, g.Tight, r1).Style(mdlSpBet) }, func() { mdlMinRow(md, g.Tight, r2) }, func() { boxOf(cards, gs).Key("catalog-skeleton-grid-" + nk) })).Key("catalog-grid-skeleton-" + nk)
}
func (s *viewState) renderCatalogSpotlight(snap inferyard.ModelCatalogSnapshot, opts unifiedCatalogOpts) {
	primaryFam, hasPrimary := mdlCatFam{}, false
	mdlWhen(snap.Spotlight.Primary != nil, func() { primaryFam, hasPrimary = findCatalogFamily(snap.Families, snap.Spotlight.Primary.FamilyID) })
	prefix, tg := cmp.Or(opts.keyPrefix, "overview"), design.TokensOf().Space.Rel.Tight
	collapseReveal(prefix+"-spotlight-"+opts.nodeKey, hasPrimary || s.isCatalogSpotlightPending(opts), tg, func() {
		mdlFillCol(tg, func() {
			mdlIf(!hasPrimary, func() { renderCatalogSpotlightSkeleton(opts) }, func() {
				mdlWhen(!opts.hideHeading || opts.showBrowseAll, func() {
					hT, bLbl, bAll := trf("models.catalog.spot.heading", "target", opts.targetLabel), tr("models.catalog.browse_all")+" →", s.withNotify(func() { s.browseModels("all", "") })
					hEl, bEl := func() { mdlIf(!opts.hideHeading, func() { heading(hT, 2).Style(mdlGrow0) }, func() { mdlGrow() }) }, mdlFn(opts.showBrowseAll, func() { inlineButton(design.ButtonGhost, bLbl).Style(mdlNoShr).OnClick(bAll) })
					toolbarRow(mdlDo(hEl, bEl)).Style(mdlMin0, mdlSpBet)
				})
				mdlDo(func() { s.renderCatalogSpotlightPrimary(primaryFam, opts, &snap) }, mdlFn(len(snap.Spotlight.SidePicks) > 0, func() { s.renderCatalogSpotlightSidePicks(snap, opts) }))()
			})
		}).Key(prefix + "-spotlight-body-" + opts.nodeKey).Style(sizeHeightTransition())
	})
}
func catalogSpeedAtContext(v mdlCatVar) bool {
	return v.Evidence != nil && v.Evidence.SpeedTPS != nil && pick(v.Evidence.ContextSize == nil, v.RecommendedContext < catalog.LongContext, v.RecommendedContext <= 0 || (v.Evidence.ContextSize != nil && *v.Evidence.ContextSize == v.RecommendedContext))
}
func compactCatalogSpeed(v mdlCatVar) string {
	return pick(!catalogSpeedAtContext(v), tr("models.catalog.unmeasured"), mdlCond(catalogSpeedAtContext(v), func() string {
		return pick(v.ReferenceOnly, trf("models.catalog.metric.reference_rate", "rate", mdlFmt("%.1f", *v.Evidence.SpeedTPS)), mdlFmt("%.1f tok/s", *v.Evidence.SpeedTPS))
	}))
}
func (s *viewState) renderCatalogSpotlightPrimary(fam mdlCatFam, opts unifiedCatalogOpts, snapPtr ...*mdlCatSnap) {
	t, plan, famInst := design.TokensOf(), s.catalogLaunchFor(fam, fam.BestVariant), s.catalogFamilyInstalled(fam)
	g, c, ty, v, reason := t.Space.Rel, t.Color, t.Type, plan.variant, tr("services.params.memory.over_budget")
	v.Fit = plan.fit
	var cmpDelta *catalogVariantDelta
	if !plan.installed && famInst.best != nil {
		d := computeCatalogVariantDelta(*famInst.best, fam, v, plan)
		cmpDelta = &d
	} else if !plan.installed && len(snapPtr) > 0 && snapPtr[0] != nil && s.selected == "models" && s.modelsTab == modelsTabRecommended {
		if base, ok := s.selectedCatalogBaseline(*snapPtr[0]); ok && base.family.ID != fam.ID {
			d := computeCatalogVariantDelta(base, fam, v, plan)
			cmpDelta = &d
		}
	}
	mdlWhen(plan.fit.ReasonCode != "launch_memory", func() {
		parts := []string{pick(plan.ready, tr("models.catalog.spot.engine_ready"), "")}
		mdlAddIf(&parts, v.Evidence != nil && v.Evidence.HardwareLabel != "" && plan.localSpeed == 0, mdlCond(v.Evidence != nil && v.Evidence.HardwareLabel != "", func() string { return trf("models.catalog.spot.test_device", "hardware", v.Evidence.HardwareLabel) }))
		hr := plan.fit.MemCapBytes >= plan.fit.MemUsedBytes && plan.fit.MemUsedBytes > 0 && plan.fit.Level != "hybrid"
		mdlIf(hr, func() {
			parts = append(parts, trf("models.catalog.spot.headroom", "context", starterContextShort(plan.opt.RecommendedContext), "free", mdlFmt("%.1f", float64(plan.fit.MemCapBytes-plan.fit.MemUsedBytes)/uiBytesPerGiB)))
		}, func() { mdlAddIf(&parts, plan.fit.ReasonCode != "", catalogFitReasonText(plan.fit)) })
		reason = cmp.Or(mdlJoin(" ", parts...), tr("models.catalog.spot.primary_why"))
	})
	infoFg, engLbl := mdlStateFg(mdlSI), pick(plan.engine.Name == "", starterEngineLabel(plan.opt.Engine), mdlJoin(" ", modelEngineLabel(plan.engine), core.EngineDisplayVersion(plan.engine)))
	badgeKey := pick(s.catalogEngineFilterActive(), "models.catalog.spot.engine_badge", "models.catalog.spot.primary_badge")
	if cmpDelta != nil && cmpDelta.sameFamily {
		badgeKey = pick(cmpDelta.hasQualityDelta && cmpDelta.passedDelta > 0, "models.catalog.spot.sibling_upgrade_badge", "models.catalog.spot.sibling_alt_badge")
	}
	badgeTxt, vCnt, vAria := tr(badgeKey), trf("models.catalog.variants_count", "count", len(fam.Variants)), trf("models.catalog.variants_aria", "model", fam.Title, "count", len(fam.Variants))
	openD, showFit := func() { s.mdlOpenDrawer(opts.nodeKey, fam.ID, fam.BestVariant.ID) }, plan.fit.Level == "tight" || plan.fit.Level == "hybrid" || plan.fit.Level == "incompatible"
	spotIdent := resolveCatalogVariantIdentity(fam, v)
	subMeta := mdlDo(
		mdlFn(spotIdent.Org != "", func() { mdlTxt(spotIdent.Org, ty.Caption, 500, c.FgSecondary, mdlNoShr, mdlOneLn) }),
		mdlFn(spotIdent.Org != "" && spotIdent.Derived != nil, func() { tertiaryCaption("·") }),
		mdlFn(spotIdent.Derived != nil, func() { renderDerivedFromInline(spotIdent.Derived, c.FgSecondary) }),
		mdlFn(spotIdent.Org != "" || spotIdent.Derived != nil, func() { tertiaryCaption("·") }),
		func() { secondaryCaption(fam.BestVariant.Quantization) },
		func() { renderBrandEngineIcon(plan.opt.Engine, 16, c.FgSecondary) },
		func() { mdlTxt(engLbl, ty.Caption, 600, c.FgSecondary, mdlTnum) },
		func() { tertiaryCaption("·") },
		func() { tertiaryCaption(badgeTxt) },
		mdlFn(plan.installed, func() { mdlBadge("downloads.badge.installed", mdlSS, badgeSoft) }),
		mdlFn(showFit, func() { mdlFitBadge(plan.fit.Level) }),
	)
	chv, chk, gb, sm, trl := remixicon.ChevronRight, func() { mdlIcon(remixicon.Check, 13, c.Success.Solid) }, design.ButtonGhost, design.SizeSM, buttonIconTrailing
	vBtn := func() { sizedIconLabelButton(gb, sm, trl, chv, vCnt).Label(vAria).OnClick(openD) }
	titB := mdlDo(func() {
		hRow(g.Tight, mdlDo(func() { truncTextMiddle(fam.Title, ty.PageTitle, 700, c.FgPrimary, false).Style(mdlGrow1) }, vBtn))
	}, func() { toolbarRow(subMeta) })
	drawStep := func(sep, done, act bool, txt string) {
		mdlDo(mdlFn(sep, func() { mdlChev(13, c.FgTertiary) }), mdlFn(done, func() { centeredSlot(13, 13, chk).Key("spot-step-done-" + txt).Style(collapseTransition()) }))()
		fg, w, mw := pick(act, infoFg, c.FgSecondary), pick(act, 600, 400), float32(math.Ceil(float64(cachedMeasureTextWidth(txt, ty.Caption, 600, false))))
		boxOf(func() { mdlT(txt, ty.Caption, w, fg, false, false) }, sy.MinWidth(mw), mdlNoShr, sy.Align(sy.Start))
	}
	engSt := pick(plan.checking, tr("engine.badge.checking"), trf("models.card.install_engine", "engine", starterEngineLabel(plan.opt.Engine)))
	stepsFn := mdlDo(func() { drawStep(false, plan.installed, !plan.installed, tr("models.catalog.spot.download")) }, mdlFn(!plan.ready, func() { drawStep(true, false, plan.installed, engSt) }), func() { drawStep(true, false, plan.installed && plan.ready, tr("models.catalog.spot.confirm")) })
	modelCardShellLabeled("spot-primary-card-"+opts.nodeKey, fam.Title, false, func() {
		mdlIconGrow(g.Group, sy.Center, func() { modelIconBox(spotIdent.Org, 42, t.Radius.Control) }, titB)
		mdlDo(
			func() { captionNum(reason) },
			mdlFn(plan.assess.Live.Known || plan.assess.Hardware.Known, func() { renderDualLayerMemoryBadges(plan.assess) }),
			mdlFn(cmpDelta != nil, func() { renderCatalogComparisonStrip(*cmpDelta, !cmpDelta.sameFamily) }),
			func() { renderLiveMemoryBudgetHint(plan) },
			func() { renderCatalogSpotlightMetrics(v, plan.localSpeed) },
		)()
		toolbarRow(mdlDo(func() { hCenter(g.Atomic, stepsFn).Style(mdlNoShr, mdlFullW) }, func() { s.renderCatalogNextAction(fam, v, opts, plan) })).Style(mdlMin0, mdlSpBet)
	})
}
func renderCatalogSpotlightMetrics(v mdlCatVar, localSpeed float64) {
	t, unm := design.TokensOf(), tr("models.catalog.unmeasured")
	g, c, ty := t.Space.Rel, t.Color, t.Type
	scoreVal, suite, tpsVal, tpsLabel := unm, "zh-core", unm, tr("models.catalog.metric.speed")
	sc, okSc := mdlEvScore(v)
	mdlDo(mdlFn(v.Evidence != nil, func() { suite = cmp.Or(v.Evidence.Suite, suite) }), mdlFn(okSc, func() { scoreVal = sc }))()
	if localSpeed > 0 {
		tpsVal, tpsLabel = mdlFmt("%.1f tok/s", localSpeed), tr("models.catalog.metric.local_speed")
	} else if catalogSpeedAtContext(v) {
		key := pick(v.ReferenceOnly, "models.catalog.metric.reference_speed", "models.catalog.metric.speed")
		mdlWhen(!v.ReferenceOnly && v.Evidence.SpeedMetric != nil, func() { key = cmp.Or(mdlSpeedMetricKeys[*v.Evidence.SpeedMetric], key) })
		tpsVal, tpsLabel = mdlFmt("%.1f tok/s", *v.Evidence.SpeedTPS), tr(key)
	}
	shH, memLbl, lblS := shellLabelLineHeight(), tr("models.catalog.spot.memory"), sy.Of(sy.FontSize(ty.ShellLabel), sy.MinHeight(shellLabelLineHeight()))
	metric := func(value, label string) {
		val, unit := mdlTrim(value), ""
		sfx, ok := mdlFind(mdlUnitSuffixes, func(s string) bool { h, ok := strings.CutSuffix(val, s); return ok && mdlTrim(h) != "" })
		mdlWhen(ok, func() { val, unit = mdlTrim(strings.TrimSuffix(val, sfx)), mdlTrim(sfx) })
		vRow, lEl := mdlDo(func() { mdlT(val, ty.CardTitle, 600, c.FgPrimary, true, false) }, mdlFn(unit != "", func() { mutedNum(unit).Style(mdlNoShr, mdlOneLn) })), func() { secondaryCaption(label).Style(lblS, mdlOneLn) }
		mdlCol(g.Atomic, mdlDo(lEl, func() { ui.Row().Style(mdlMin0, sy.Align(sy.Baseline), sy.Gap(g.Atomic)).Label(value).Children(vRow) }), sy.Align(sy.Start), mdlGrow1, sy.MinWidth(92))
	}
	row := mdlStartRow(g.Section, nil).Style(mdlWrap)
	mdlStyle(row, compactForWidth(containerWidth(row, max(float32(180), estimatedContentWidth()-g.Group*2-2)), 420), sy.Gap(g.Tight))
	memH := pick(v.Fit.MemUsedBytes > 0 && v.Fit.MemCapBytes > 0, func() { secondaryCaption(memLbl).Style(lblS) }, func() { ui.Box().Style(mdlFill, sy.MinHeight(shH)) })
	m1, m2, m3 := func() { metric(scoreVal, trf("models.catalog.metric.score", "suite", suite)); metric(tpsVal, tpsLabel) }, func() { metric(catalogHumanSize(v.DownloadBytes), tr("models.catalog.metric.size")) }, mdlDo(memH, func() { renderCatalogMemoryBar(v.Fit) })
	row.Children(mdlDo(m1, m2, func() { mdlCol(g.Atomic, m3, sy.Grow(2), sy.MinWidth(182), mdlFullW) }))
}
func spotlightCompactSizeColWidth(t design.Tokens) float32 {
	return tabularSampleWidth("999.99 MiB", t.Type.Caption, 400)
}
func (s *viewState) renderCatalogSpotlightSidePicks(snap mdlCatSnap, opts unifiedCatalogOpts) {
	t := design.TokensOf()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	speedW, sizeW := max(tabularSampleWidth(trf("models.catalog.metric.reference_rate", "rate", "199.9"), ty.Caption, 400), tabularSampleWidth("199.9 tok/s", ty.Caption, 400), tabularSampleWidth(tr("models.catalog.unmeasured"), ty.Caption, 400)), spotlightCompactSizeColWidth(t)
	rStyle := sy.Of(sy.Padding(t.Space.Inset.NestedY, t.Card.PaddingX), sy.Radius(t.Radius.Inset), sy.Hover(sy.Background(c.SurfaceHover)))
	items := retainSlice(snap.Spotlight.SidePicks, func(sp mdlCatPick) bool { _, ok := findCatalogFamily(snap.Families, sp.FamilyID); return ok })
	design.ApplyMaterial(mdlFillCol(0, func() {
		mdlEach(items, func(sp mdlCatPick) {
			fam, _ := findCatalogFamily(snap.Families, sp.FamilyID)
			v, role := fam.BestVariant, tr("models.catalog.spot."+sp.Role)
			plan, famInst := s.catalogLaunchFor(fam, v), s.catalogFamilyInstalled(fam)
			sub, hasSpd := mdlJoin(" / ", v.Quantization, starterEngineLabel(core.CatalogVariantEngineFamily(v))), v.Evidence != nil && v.Evidence.SpeedTPS != nil
			if !plan.installed && famInst.best != nil {
				d := computeCatalogVariantDelta(*famInst.best, fam, v, plan)
				pair := trf("models.catalog.compare.sibling_short", "installed", cmp.Or(famInst.best.variant.Quantization, famInst.best.variant.ID), "target", cmp.Or(v.Quantization, v.ID))
				if deltaS := formatCatalogDeltaSummary(d, false); deltaS != "" {
					sub = pair + " · " + deltaS
				} else {
					sub = pair
				}
			}
			spd, spdFg, szLbl := pick(hasSpd, compactCatalogSpeed(v), "—"), pick(hasSpd, c.FgSecondary, c.FgTertiary), catalogHumanSize(v.DownloadBytes)
			sideIdent := resolveCatalogVariantIdentity(fam, v)
			subRow := mdlDo(
				func() { secondaryCaption(role).Style(mdlNoShr) },
				mdlFn(sideIdent.Org != "", func() {
					tertiaryCaption("·")
					mdlTxt(sideIdent.Org, ty.Caption, 500, c.FgSecondary, mdlNoShr, mdlOneLn)
				}),
				mdlFn(plan.installed, func() { mdlBadge("downloads.badge.installed", mdlSS, badgeSoft) }),
				mdlFn(sideIdent.Derived != nil, func() { tertiaryCaption("·"); renderDerivedFromInline(sideIdent.Derived, c.FgSecondary) }),
				func() { tertiaryCaption("·"); mdlT(sub, ty.Caption, 400, c.FgTertiary, true, false, mdlGrow1) },
			)
			ico, body := func() { modelIconBox(sideIdent.Org, 28, t.Radius.Control) }, mdlDo(func() { mdlT(fam.Title, ty.Body, 600, c.FgPrimary, false, true, mdlFill) }, func() { fillRow(g.Tight, subRow) })
			nums := mdlDo(func() { mdlEndNum(speedW, spd, ty.Caption, spdFg) }, func() { mdlEndNum(sizeW, szLbl, ty.Caption, c.FgSecondary) })
			vDiv := func() {
				ui.Box().Style(sy.Width(1), sy.Height(t.Space.Scale.S4), noShrink, sy.Background(c.BorderSubtle))
			}
			row := mdlDo(func() { mdlIconGrow(g.Tight, sy.Center, ico, body).Style(mdlGrow1) }, vDiv, func() { hShrink(g.Tight, nums); mdlChev(14, c.FgSecondary) })
			fillRow(g.Tight, row).Key("spot-side-" + opts.nodeKey + "-" + fam.ID).Style(rStyle).Role(ui.RoleButton).Focusable().Label(role + " " + fam.Title).OnClick(func() { s.mdlOpenDrawer(opts.nodeKey, fam.ID, v.ID) })
		})
	}).Key("spot-sides-"+opts.nodeKey), design.MaterialCard).Style(sy.Overflow(sy.Clip))
}
