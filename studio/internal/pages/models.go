package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/engines"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	installedModelIconSize  = 36
	standaloneCustomContext = "custom"
)

var (
	environmentName          = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	modelParamSizeRe         = regexp.MustCompile(`(?i)(?:^|[-_.\s])(\d+(?:\.\d+)?[BM])(?:$|[-_.\s])`)
	standaloneContextPresets = []int64{4096, 8192, 16384, 32768, 65536, 131072}
	revealAssetFunc          = func(s *core.Service, kind, name string) *core.ApiError { return s.RevealAsset(kind, name) }
	downloadStateKinds       = map[string]design.StateKind{"done": design.StateSuccess, "cancelling": design.StateWarning, "failed": design.StateDanger, "downloading": design.StateActive}
	engineCheckBadgeMap      = map[string]struct {
		key  string
		kind design.StateKind
	}{core.EngineCheckEligible: {"engine.badge.eligible", design.StateSuccess}, core.EngineCheckChecking: {"engine.badge.checking", design.StateActive}, core.EngineCheckIneligible: {"common.unavailable", design.StateDanger}}
	modelBrandCanon = map[string]string{"qwen": "Qwen", "qwen2": "Qwen2", "qwen2.5": "Qwen2.5", "qwen3": "Qwen3", "llama": "Llama", "llama3": "Llama 3", "bonsai": "Bonsai", "ternary-bonsai": "Ternary-Bonsai", "smollm2": "SmolLM2", "deepseek": "DeepSeek", "deepseek2": "DeepSeek2", "gemma": "Gemma", "gemma2": "Gemma 2", "gemma3": "Gemma 3", "mistral": "Mistral", "phi": "Phi", "phi3": "Phi-3", "phi4": "Phi-4", "lfm2": "LFM2"}
)

func quote(s string) string           { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
func joinParts(parts []string) string { return strings.Join(parts, " · ") }
func mdlFillCol(gap float32, fn func()) ui.Element {
	return ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(gap)).Children(fn)
}
func mdlNoShrink(fn func()) ui.Element { return ui.Box().Style(style.NoShrink(true)).Children(fn) }
func mdlGrow() ui.Element              { return ui.Box().Style(style.Grow(1)) }
func mdlCenter(w, h float32, attrs ...style.Attr) ui.Element {
	return ui.Box().Style(append([]style.Attr{style.Width(w), style.Height(h), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)}, attrs...)...)
}
func mdlIcon(svg func() *ui.SVG, sz float32, c style.Color) ui.Element {
	return design.Icon(svg).Style(style.Width(sz), style.Height(sz), style.NoShrink(true), style.TextColor(c))
}
func mdlIfTip(el ui.Element, txt string, size float32) {
	design.TooltipIfTruncated(el, txt, txt, size, false)
}
func mdlTipVis(el ui.Element, tip string) ui.Element {
	mdlWhen(tip != "", func() { design.TooltipVisual(el, tip) })
	return el
}
func mdlTip(el ui.Element, txt string) ui.Element {
	mdlWhen(txt != "", func() { design.Tooltip(el, txt) })
	return el
}
func mdlWhen(ok bool, fn func()) {
	if ok {
		fn()
	}
}
func mdlInitMap[K comparable, V any](m *map[K]V) {
	if *m == nil {
		*m = map[K]V{}
	}
}
func mdlAddIf[T any](dst *[]T, ok bool, v T) {
	if ok {
		*dst = append(*dst, v)
	}
}
func mdlPosInt64(p *int64) int64 {
	if p != nil && *p > 0 {
		return *p
	}
	return 0
}
func (s *viewState) mdlNav(page string) func() { return func() { s.navigateTo(page, ""); s.notify() } }
func mdlDivList[T any](items []T, fn func(T)) {
	for i, it := range items {
		mdlWhen(i > 0, func() { cardDivider() })
		fn(it)
	}
}
func nonEmptyStrings(items ...string) []string {
	var out []string
	for _, s := range items {
		mdlAddIf(&out, strings.TrimSpace(s) != "", strings.TrimSpace(s))
	}
	return out
}
func mdlWellRow(key, label string, selected bool) ui.Element {
	t := design.TokensOf()
	attrs := []style.Attr{style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Cursor(style.CursorPointer)}
	if selected {
		attrs = append(attrs, style.Background(t.Color.AccentSelection))
		mdlWhen(currentPreferences().HighContrast, func() { attrs = append(attrs, style.BorderWidth(1), style.BorderColor(t.Color.Accent)) })
	} else {
		attrs = append(attrs, style.Background(style.Transparent), style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed)))
	}
	return ui.Column().Key(key).Style(attrs...).Role(ui.RoleButton).Focusable().Label(label)
}

// --- Hardware status & engine summary ---

func (s *viewState) sidebarHardwareRow() {
	t, isRemote, node, reg, dev := design.TokensOf(), s.remoteView(), s.activeNode(), s.activeRegistry(), s.activeDevice()
	snapshot, parseError := parseDeviceSnapshot(dev.Snapshot)
	summary := s.hardwareCompactSummary(snapshot, parseError)
	if isRemote {
		summary = cmp.Or(s.nodeHardwareLabel(node), summary)
		mdlWhen(reg.DiskFreeBytes != nil, func() {
			summary += " · " + trf("nodes.lib.hw_disk_free", "disk", formatDownloadBytes(*reg.DiskFreeBytes))
		})
	}
	type hwBadge struct {
		key, action, page string
		kind              design.StateKind
	}
	var badges []hwBadge
	if isRemote && !node.Online {
		badges = []hwBadge{{key: "nodes.lib.hw_cached", kind: design.StateNeutral}}
	} else if !reg.ScanIncomplete && reg.ModelError == nil {
		assets := registryTaskAssets(reg)
		mdlAddIf(&badges, !assets.engine, hwBadge{"library.hw.missing_engine", "library.hw.go_engines", "engines", design.StateWarning})
		mdlAddIf(&badges, !assets.model, hwBadge{"library.hw.missing_model", "common.action.download_model", "models", design.StateWarning})
		mdlAddIf(&badges, len(badges) == 0, hwBadge{key: "library.hw.ready", kind: design.StateSuccess})
	}
	hasErr := parseError != nil || (!isRemote && s.device.LastError != nil && !s.suppressOutdatedCLIError(s.device.LastError))
	hasWarn := !hasErr && slices.ContainsFunc(badges, func(b hwBadge) bool { return b.kind == design.StateWarning })
	kind, hwHint := pick(hasErr, design.StateDanger, pick(hasWarn, design.StateWarning, design.StateSuccess)), cmp.Or(hardwarePrimaryBrandHint(snapshot.object("hardware")), summary)
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-hardware-status", label: summary, ariaLabel: tr("library.hw.title") + " · " + summary,
		dot: hasErr || hasWarn, kind: kind, highlight: hasErr, progress: -1, popWidth: currentTheme().Space(96), open: &s.libraryHwExpanded,
		leadingWith: func(hovered bool) {
			renderBrandHardwareIcon(hwHint, 15, remixicon.Cpu, pick(hasErr, design.TokensOf().State.ForKind(kind), pick(hovered || s.libraryHwExpanded, t.Color.FgPrimary, t.Color.FgSecondary)))
		},
		pop: func(close func()) {
			verticalFadeScrollBleed("library-hw-popover-scroll", 420, tr("library.hw.title"), t.Card.Padding, func() {
				mdlFillCol(t.Space.Rel.Tight, func() {
					fillRow(t.Space.Rel.Tight, func() {
						renderBrandHardwareIcon(hwHint, 15, remixicon.Cpu, design.TokensOf().State.ForKind(design.StateActive))
						truncTextMiddle(summary, t.Type.Body, 700, t.Color.FgPrimary, true).Style(style.Grow(1))
						mdlWhen(!isRemote, func() { s.libraryDeviceRefreshButton(tr("device.action.refresh")) })
					})
					hWrap(t.Space.Rel.Atomic, func() {
						for _, b := range badges {
							smBadge(tr(b.key), b.kind, badgeSoft)
							mdlWhen(b.action != "", func() {
								pg := b.page
								ghostButton(tr(b.action)).OnClick(func() { s.navigateTo(pg, ""); close(); s.notify() })
							})
						}
					}).Key("library-hw-badges").Style(style.MinWidth(0), style.MinHeight(t.Control.MD))
					mdlFillCol(t.Space.Rel.Tight, func() {
						if snapshot != nil && parseError == nil {
							if hw := pick(isRemote, nodeHardware(snapshot), snapshot.object("hardware")); !isRemote || len(hw) > 0 {
								s.renderProcessInterferenceNotice(pick(isRemote, "sidebar-hw-interference-remote", "sidebar-hw-interference-local"), true, snapshot, sidebarInterferenceMaxShown, false)
								if specs := collectDeviceHardwareSpecs(hw, true); len(specs) > 0 {
									items := make([]factGridItem, len(specs))
									for i, sp := range specs {
										items[i] = factGridItem{Label: sp.label, Value: sp.value, Leading: sp.icon}
									}
									factGridWell(items, factGridOptions{MaxCols: 2, MinColWidth: 140})
								}
							}
						}
						if isRemote {
							return
						}
						goSettings := func() { s.openGeneralSettings(); s.notify() }
						errorRecoveryBanner(pick(s.suppressOutdatedCLIError(s.device.LastError), (*core.ApiError)(nil), s.device.LastError), func() {
							s.libraryDeviceRefreshButton(tr("common.retry"))
							button(tr("common.action.go_settings")).OnClick(goSettings)
						})
						if parseError != nil {
							noticeBanner(noticeBannerOptions{Kind: design.StateDanger, Message: tr("device.error.unreadable_snapshot"), Actions: func() {
								s.libraryDeviceRefreshButton(tr("device.action.recollect"))
								button(tr("device.action.check_settings")).OnClick(goSettings)
							}})
						} else {
							mdlWhen(snapshot == nil && s.device.LastError == nil && !s.device.Refreshing, func() { secondaryCaption(tr("library.hw.summary_uncollected")) })
						}
					}).Key("library-hw-details").Style(style.MinHeight(180), sizeHeightTransition())
				}).Key("library-hw-popover")
			})
		},
	})
}
func (s *viewState) hardwareCompactSummary(snapshot deviceObject, parseError error) string {
	if snapshot == nil || parseError != nil {
		return tr("library.hw.title")
	}
	hw, missing := snapshot.object("hardware"), tr("common.unknown")
	cpu, mem := deviceMeasurementFor(hw, "cpu_model", false), deviceBytesFor(hw["memory_total_bytes"])
	return cmp.Or(joinParts(nonEmptyStrings(pick(cpu != missing, cpu, ""), pick(mem != missing, mem, ""))), tr("library.hw.title"))
}
func (s *viewState) libraryDeviceRefreshButton(label string) {
	refreshIconButton(label, s.device.Refreshing || s.actionBusy("refresh-device")).Disabled(s.deviceCollectionBlocked()).OnClick(func() { s.refreshDevice(); s.notify() })
}
func modelRowButton(render func(func() *ui.SVG, string) ui.Element, icon func() *ui.SVG, label, modelName, reason string, onClick func()) {
	if reason != "" {
		iconButtonWithTooltip(reason, func() ui.Element { return render(icon, "").Label(label + " · " + modelName).Disabled(true) })
		return
	}
	btn := mdlTipVis(render(icon, "").Label(label+" · "+modelName), label)
	mdlWhen(onClick != nil, func() { btn.OnClick(onClick) })
}
func (s *viewState) engineBadgeState(engine core.EngineAsset) (string, design.StateKind) {
	if b, ok := engineCheckBadgeMap[s.eligibility(engine.Name).State]; ok {
		return l10n.TR(b.key), b.kind
	}
	return l10n.TR("engine.badge.unknown"), design.StateNeutral
}
func (s *viewState) engineFit() string {
	if !s.checks.Supported && len(s.registry.Engines) > 0 {
		return l10n.TR("common.cli_outdated_verify_hint")
	}
	counts, families := map[string]int{}, map[string]struct{}{}
	for _, e := range s.registry.Engines {
		families[core.EngineFamilyKey(e.Family, e.Name)] = struct{}{}
		counts[s.eligibility(e.Name).State]++
	}
	eligible, ineligible, fams, checking := counts[core.EngineCheckEligible], counts[core.EngineCheckIneligible], len(families), s.checks.Checking
	grouped, unverified := fams > 0 && len(s.registry.Engines) > fams, max(0, len(s.registry.Engines)-eligible-ineligible)
	key := "engine.fit." + pick(grouped, "grouped_", "") + pick(checking == 0 && ineligible == 0 && eligible > 0, "available_only", pick(checking > 0, "checking", "summary"))
	summary := l10n.TRf(key, "families", strconv.Itoa(fams), "eligible", strconv.Itoa(eligible), "ineligible", strconv.Itoa(ineligible))
	return pick(checking == 0 && unverified > 0, summary+" · "+l10n.TRf("engine.fit.unverified_part", "count", strconv.Itoa(unverified)), summary)
}
func (s *viewState) refreshAssetsAction() {
	if s.refreshing || s.busy || s.service == nil {
		return
	}
	s.refreshing = true
	_ = s.service.RefreshAssets()
	_ = s.service.RefreshDevice()
	go s.service.VerifyEngines()
	go s.refresh(true)
}

// --- Model engine inventory, recommendation & compare dialog ---

type modelEngineInventory struct {
	ready, pending, builds []core.EngineAsset
	releases               map[string]string
}
type modelEngineChoices struct {
	ready, install []core.EngineAsset
	releases       map[string]string
	checking       bool
	checkingEngine *core.EngineAsset
	evidence       core.ModelEvidenceSummary
}
type modelEngineKey struct{ node, path, name string }

func (s *viewState) localEngineAssetForCompat(eng core.EngineAsset) core.EngineAsset {
	if eng.Name == "" {
		return eng
	}
	el := s.eligibility(eng.Name)
	mdlWhen(el.State == core.EngineCheckEligible, func() {
		eng.Family, eng.Backend = cmp.Or(eng.Family, el.Family), cmp.Or(core.BackendFromEligibility(el), eng.Backend)
	})
	return core.EngineWithVerifiedVersion(eng, el)
}
func (s *viewState) modelNinferBuildIDForTarget(remote bool, node core.NodeSnapshot) string {
	snapshot, _ := parseDeviceSnapshot(pick(remote, node.DeviceSnapshot.Snapshot, s.device.Snapshot))
	buildFor := func(gpu deviceObject) string {
		return starterNinferEngineIDForGPU(&core.StarterRecommendationGPU{Name: gpu.valueWithMissing("name", ""), ComputeCap: gpu.valueWithMissing("compute_capability", "")})
	}
	if id := buildFor(snapshot.object("starter_recommendation").object("gpu")); id != "" {
		return id
	}
	for _, device := range nodeHardware(snapshot).object("gpu").list("devices") {
		if id := buildFor(deviceItem(device)); id != "" {
			return id
		}
	}
	return pick(remote, starterNinferEngineIDForGPU(&core.StarterRecommendationGPU{Name: node.Record.HardwareSummary}), "")
}
func engineForBuild(family string, rel core.EngineRelease, build core.EnginePlatformBuild) core.EngineAsset {
	return core.EngineAsset{Family: family, Version: rel.Version, Distribution: rel.Distribution, Name: build.ID, IsDefault: rel.Recommended, Backend: core.DetectEngineBackend(core.EngineBackendQuery{Family: family, Variant: build.Variant, Platform: build.Platform})}
}
func (s *viewState) modelEngineInventory(engines []core.EngineAsset) modelEngineInventory {
	inv, remote, node := modelEngineInventory{releases: map[string]string{}}, s.remoteView(), s.activeNode()
	inv.ready, inv.pending = s.checkedStandaloneEngines(engines)
	platform, families, cuda := s.downloadsHostPlatform(), s.engineCatalogRegistry().Families(), s.localPrefersCUDA()
	mdlWhen(remote, func() {
		platform, families, cuda = nodeTargetPlatform(node), s.remoteEngineFamilies(node), nodePrefersCUDA(node)
	})
	for _, fam := range families {
		if fam.ExternalApp {
			continue
		}
		wantID := ""
		mdlWhen(fam.ID == "ninfer" && platform == "windows/amd64", func() { wantID = s.modelNinferBuildIDForTarget(remote, node) })
		for _, rel := range fam.Releases {
			builds := slices.DeleteFunc(rel.BuildsForPlatform(platform), func(b core.EnginePlatformBuild) bool {
				if (fam.ID == "ninfer" && b.ID != wantID) || (isCUDAEngineBuild(b) && !(cuda || wantID != "") && !slices.Contains(core.ComputeBackendList(b.Variant), "cpu")) {
					return true
				}
				return pick(remote, !remoteEngineBuildInstallable(b, platform), pick(b.AcquireMode == core.EngineAcquireManualArchive || b.AcquireMode == core.EngineAcquireExternalPage, b.PrimaryURL() == "", !(b.CanDirectDownloadOn(platform) || b.CanManagedVenvInstallOn(platform) || b.AcquireMode == core.EngineAcquireManagedSetup)))
			})
			if len(builds) > 0 {
				if build := pickEngineBuildForIDPref(wantID, builds, cuda); remote || !s.isCatalogEngineBuildInstalled(fam.ID, rel, build, platform) {
					inv.builds, inv.releases[build.ID] = append(inv.builds, engineForBuild(fam.ID, rel, build)), rel.ID
				}
			}
		}
	}
	return inv
}
func (s *viewState) openModelEngineInstall(eng core.EngineAsset, releaseID string) {
	if s.remoteView() {
		st := s.remoteEngineUI()
		st.drawerStableOnly, st.selectedRelease[eng.Family], st.selectedBuild[eng.Family] = false, releaseID, eng.Name
		s.openEngineInstallDrawer(eng.Family, true)
		return
	}
	st := s.ensureDownloadsUI()
	st.drawerStableOnly = false
	st.openEngineDrawer(eng.Family, releaseID, s.downloadsHostPlatform(), eng.Name)
}
func modelEngineLabel(eng core.EngineAsset) string {
	return strings.TrimSpace(engineFamilyTitle(eng.Family, eng.Name) + " " + core.EngineVariantLabel(eng))
}
func (s *viewState) isEngineChecking(engName string) bool {
	st := s.eligibility(engName).State
	return st == core.EngineCheckChecking || (st == core.EngineCheckUnknown && s.engineVerifyPending)
}
func (s *viewState) modelEngineKey(m core.ModelAsset) modelEngineKey {
	return modelEngineKey{s.activeNodeID(), m.Path, m.Name}
}
func (ch modelEngineChoices) speed(eng core.EngineAsset) core.EngineSpeedRecord {
	return ch.evidence.RecommendationRecord(eng)
}
func (ch modelEngineChoices) reason(m core.ModelAsset, e core.EngineAsset, entry *core.CatalogEntry) string {
	return pick(core.IsPrismOnlyGGUF(m), tr("models.card.prism_required"), pick(entry != nil && entry.Family == e.Family, tr("models.card.catalog_engine"), pick(len(ch.ready)+len(ch.install) == 1, tr("models.card.only_engine"), trf("models.card.supports_format", "format", core.ModelFormatLabel(m.Format)))))
}
func (s *viewState) modelEngineChoices(model core.ModelAsset, inv modelEngineInventory) modelEngineChoices {
	evidence := s.modelEngineEvidence(model)
	ch, seen := modelEngineChoices{releases: inv.releases, evidence: evidence}, map[string]bool{}
	collect := func(dst *[]core.EngineAsset, list []core.EngineAsset, ev core.ModelEvidenceSummary) {
		for _, eng := range core.RankedModelEngines(model, list, ev) {
			mdlWhen(!seen[eng.Family], func() { *dst, seen[eng.Family] = append(*dst, eng), true })
		}
	}
	collect(&ch.ready, inv.ready, evidence)
	for _, eng := range inv.pending {
		if core.CompatibleStandaloneEngine(model, eng) {
			seen[cmp.Or(eng.Family, "llama-cpp")] = true
			if s.isEngineChecking(eng.Name) {
				ch.checking = true
				mdlWhen(ch.checkingEngine == nil, func() { cand := eng; ch.checkingEngine = &cand })
			}
		}
	}
	mdlWhen(len(ch.ready) > 0 || !ch.checking, func() { collect(&ch.install, inv.builds, core.ModelEvidenceSummary{}) })
	return ch
}
func (s *viewState) selectedModelEngine(m core.ModelAsset, opts []design.NativeSelectOption[string]) string {
	if name := s.modelLibrary.enginePicks[s.modelEngineKey(m)]; name != "" && hasSelectOption(opts, name) {
		return name
	}
	return firstStandaloneEngine(opts)
}
func (s *viewState) cardEngine(m core.ModelAsset, ch modelEngineChoices) (core.EngineAsset, bool) {
	key := s.modelEngineKey(m)
	if name := s.modelLibrary.enginePicks[key]; name != "" {
		if idx := slices.IndexFunc(ch.ready, func(e core.EngineAsset) bool { return e.Name == name }); idx >= 0 {
			return ch.ready[idx], true
		}
		delete(s.modelLibrary.enginePicks, key)
	}
	return pick(len(ch.ready) > 0, ch.ready, ch.install)[0], false
}
func modelEngineLaunchSlotWidth(engineLabel string) float32 {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	return max(squareIconButtonSize(), float32(math.Ceil(float64(cachedMeasureTextWidth(trf("models.card.launch", "engine", engineLabel), m.LabelSize, 600, false))))+m.IconSize+m.IconGap+m.PaddingX+m.IconPaddingX+m.Border*2)
}
func modelEngineWellMinHeight(title, engLabel string) float32 {
	t := design.TokensOf()
	singleH := max(float32(72), t.Space.Rel.Tight*2+max(squareIconButtonSize(), t.Type.Body)+t.Space.Rel.Atomic+captionLineHeight()+2)
	if innerW := estimatedContentWidth(); engLabel != "" && innerW > 0 && innerW < max(float32(178), 22+boldStableWidth(title, t.Type.Body))+t.Space.Rel.Tight+modelEngineLaunchSlotWidth(engLabel)+t.Space.Rel.Group*2 {
		return max(singleH, singleH+t.Space.Rel.Tight+t.Control.MD)
	}
	return singleH
}

func (s *viewState) renderModelEngines(m core.ModelAsset, ch modelEngineChoices, entry *core.CatalogEntry) {
	if !m.Available {
		return
	}
	t, modelKey, remote := design.TokensOf(), installedModelKey(m), s.remoteView()
	wellAttrs := func(minH float32, justify style.Attr, bg style.Color) []style.Attr {
		return []style.Attr{style.MinWidth(0), style.MinHeight(minH), justify, style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(t.Radius.Inset), style.Background(bg)}
	}
	mdlFillCol(t.Space.Rel.Group, func() {
		if len(ch.ready)+len(ch.install) == 0 {
			candLabel, candTitle := "", ""
			mdlWhen(ch.checking && ch.checkingEngine != nil, func() {
				candLabel = modelEngineLabel(*ch.checkingEngine)
				candTitle = trf("models.card.recommended_engine", "engine", candLabel)
			})
			fillRow(t.Space.Rel.Tight, func() {
				vGrow(t.Space.Rel.Atomic, func() {
					pick(ch.checking, func() ui.Element {
						return inlineBadge(tr("engine.badge.checking"), design.StateActive, badgeOptions{Size: design.SizeSM, Live: true})
					}, func() ui.Element { return secondaryCaption(tr("models.card.no_compatible_engine")) })()
				}).Style(style.Align(style.Start))
				mdlWhen(!remote, func() {
					ui.Row().Key("model-engine-action-"+modelKey).Style(style.NoShrink(true), style.MinHeight(t.Control.MD), style.Justify(style.End), style.Align(style.Center)).Children(func() { s.renderModelStandalonePrimaryAction(m, ch.checking) })
				})
			}).Key("model-engine-well-" + modelKey).Style(wellAttrs(modelEngineWellMinHeight(candTitle, candLabel), style.Justify(style.SpaceBetween), pick(ch.checking, t.Color.AccentSubtleBg, t.Color.Sunken))...)
			return
		}
		e, manual := s.cardEngine(m, ch)
		installed, engLabel, rowState := len(ch.ready) > 0, modelEngineLabel(e), ""
		title := trf(pick(manual, "models.card.selected_engine", pick(installed, "models.card.recommended_engine", "models.card.recommend_install")), "engine", engLabel)
		mdlWhen(!remote, func() { rowState, _, _, _, _ = s.standaloneRowState(m) })
		hWrap(t.Space.Rel.Tight, func() {
			vGrow(t.Space.Rel.Atomic, func() {
				mdlTipVis(fillRow(t.Space.Rel.Tight, func() {
					renderBrandEngineIcon(e.Family, 16, design.StateScale(design.StateInfo).Fg)
					ui.Text(title).Style(style.FontSize(t.Type.Body), style.FontWeight(600), style.TextColor(design.StateScale(design.StateInfo).Fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				}), computeBackendChoiceLabel(e.Name, s.engineComputeBackend(e)))
				if speed := ch.speed(e).TokensPerSecond; installed && speed > 0 {
					full := trf("models.card.measured", "rate", fmt.Sprintf("%.1f", speed))
					if idx := slices.IndexFunc(ch.ready, func(o core.EngineAsset) bool { return o.Family != e.Family && ch.speed(o).TokensPerSecond > 0 }); idx >= 0 {
						full += fmt.Sprintf("  %s %.1f tok/s", modelEngineLabel(ch.ready[idx]), ch.speed(ch.ready[idx]).TokensPerSecond)
					}
					var txtEl ui.Element
					tooltipOnParentIfTruncated(fillRow(0, func() {
						txtEl = captionNum(full).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
					}), txtEl, full, t.Type.Caption, 400)
				} else {
					reason := ch.reason(m, e, entry)
					mdlIfTip(secondaryCaption(reason).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle(), reason, t.Type.Caption)
				}
			}).Style(style.MinWidth(max(178, 22+boldStableWidth(title, t.Type.Body))), style.MaxWidth(style.Percent(100)))
			actionAttrs := append([]style.Attr{style.NoShrink(true), style.MinHeight(t.Control.MD), style.Justify(style.End), style.Align(style.Center)}, pick(installed, []style.Attr{style.MinWidth(modelEngineLaunchSlotWidth(engLabel))}, nil)...)
			ui.Row().Key("model-engine-action-" + modelKey).Style(actionAttrs...).Children(func() {
				switch {
				case !remote && rowState != "" && (installed || rowState != "failed"):
					s.renderModelStandalonePrimaryAction(m, installed || ch.checking)
				case !installed:
					mdlTipVis(sizedIconLabelButton(design.ButtonPrimary, design.SizeMD, buttonIconLeading, remixicon.Download, trf("models.card.install_engine", "engine", engLabel)).Style(style.AlignSelf(style.Center)).Label(trf("models.card.install_engine_label", "engine", engLabel, "model", m.Name)).Disabled(!s.activeNodeOnline() || s.busy), computeBackendChoiceLabel(engLabel+" "+core.EngineDisplayVersion(e), e.Backend)).OnClick(func() { s.openModelEngineInstall(e, ch.releases[e.Name]); s.notify() })
				default:
					reason, text := pick(remote, "", cmp.Or(s.standaloneStartBlockReason(), pick(s.serveProbing, tr("models.serve.blocked.probing"), ""))), trf("models.card.launch", "engine", engLabel)
					mdlTipVis(sizedIconLabelButton(design.ButtonPrimary, design.SizeMD, buttonIconLeading, remixicon.Play, text).Style(style.AlignSelf(style.Center)).Label(tr(pick(remote, "nodes.lib.serve_on_node", "common.start"))+" · "+m.Name).Description(cmp.Or(reason, text)).Disabled(reason != "" || s.busy || !s.activeNodeOnline()), reason).OnClick(func() {
						pick(remote, func() { s.openServiceParamsDrawerForModel(m); s.navigateTo("services", "") }, func() { s.requestStandaloneStart(m, false) })()
						s.notify()
					})
				}
			})
		}).Key("model-engine-well-" + modelKey).Style(wellAttrs(modelEngineWellMinHeight(title, pick(installed, engLabel, "")), style.Justify(style.End), t.Color.AccentSubtleBg)...)
		var badgeBuilders []func()
		var hiddenLabels []string
		for i, alt := range append(slices.Clone(ch.ready), ch.install...) {
			if alt.Name == e.Name {
				continue
			}
			eng, ready, lbl := alt, i < len(ch.ready), modelEngineLabel(alt)
			mdlAddIf(&hiddenLabels, len(badgeBuilders) >= 2, lbl)
			badgeBuilders = append(badgeBuilders, pick(ready, func() { engineBadge(lbl, eng.Family, design.StateNeutral, 400) }, func() { smBadge(lbl, design.StateNeutral, badgeOutline) }))
		}
		if len(badgeBuilders) == 0 {
			return
		}
		label := tr("models.card.compare")
		hWrap(t.Space.Rel.Atomic, func() {
			capBadges(badgeBuilders, 2, strings.Join(hiddenLabels, tr("common.list_separator")))
			mdlGrow()
			secondaryCaption(label).Style(style.SingleLine(true))
			mdlIcon(remixicon.ChevronRight, 13, t.Color.FgTertiary).Role(ui.RoleNone)
		}).Style(style.MinWidth(0), style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), style.Radius(t.Radius.Control), style.Cursor(style.CursorPointer), style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed))).Role(ui.RoleButton).Focusable().Label(label + " · " + m.Name).OnClick(func() { s.modelLibrary.compareKey, s.modelLibrary.compareOpen = s.modelEngineKey(m), true; s.notify() })
	}).Key("model-engine-section-" + modelKey)
}

func (s *viewState) modelEngineDialog() {
	c, st, title := ui.Current(), &s.modelLibrary, tr("models.card.compare")
	var m core.ModelAsset
	var ch modelEngineChoices
	if st.compareOpen {
		m, _ = s.findModelAsset(st.compareKey.name)
		if !m.Available || s.modelEngineKey(m) != st.compareKey || s.selected != "models" || s.modelsTab != modelsTabInstalled {
			st.compareOpen = false
		} else {
			ch = s.modelEngineChoices(m, s.modelEngineInventory(s.activeRegistry().Engines))
			mdlWhen(len(ch.ready)+len(ch.install) == 0, func() { st.compareOpen = false })
		}
	}
	studioDialog(&st.compareOpen, design.DialogOptions{Label: title}, func(panel ui.Element) {
		if len(ch.ready)+len(ch.install) == 0 {
			return
		}
		selected, manual := s.cardEngine(m, ch)
		panel.Style(style.Width(c.Theme().Space(122)), style.MaxWidth(style.Percent(92)))
		design.DialogScrollScaffold("model-engine-comparison", func() { heading(title, 2); secondaryCaption(m.Name).Style(style.MaxLines(2)) }, func() {
			cardInsetWell(mdlFillCol(0, func() {
				rowIdx := 0
				renderRow := func(e core.EngineAsset, sel, rec, install bool) {
					mdlWhen(rowIdx > 0, func() { cardDivider() })
					rowIdx++
					t, label := design.TokensOf(), modelEngineLabel(e)
					text := pick(rec, trf(pick(install, "models.card.recommend_install", "models.card.recommended_engine"), "engine", label), label)
					row := mdlWellRow("compare-"+e.Name, trf(pick(install, "models.card.install_engine", "models.card.select_engine"), "engine", label), sel)
					mdlWhen(install, func() { row.Disabled(!s.activeNodeOnline() || s.busy) })
					mdlWhen(!install, func() { row.Checked(sel) })
					row.Children(func() {
						hCenter(t.Space.Rel.Tight, func() {
							renderBrandEngineIcon(e.Family, 16, t.Color.FgSecondary)
							ui.Text(text).Style(style.Grow(1), style.MinWidth(0), style.FontSize(t.Type.Body), style.FontWeight(600), style.TextColor(pick(rec, design.StateScale(design.StateInfo).Fg, t.Color.FgPrimary)))
							actCol := pick(sel, design.StateScale(design.StateInfo).Fg, t.Color.FgSecondary)
							hShrink(t.Space.Rel.Atomic, func() {
								mdlWhen(sel || install, func() { mdlIcon(pick(sel, remixicon.Check, remixicon.Download), 14, actCol) })
								ui.Text(tr(pick(sel, "models.card.chosen", pick(install, "models.card.needs_install", "models.card.choose")))).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(actCol))
							})
						}).Style(style.Width(style.Fill))
						hWrap(t.Space.Rel.Atomic, func() {
							secondaryCaption(joinParts(nonEmptyStrings(core.EngineDisplayVersion(e), core.ComputeBackendLabel(s.engineComputeBackend(e)), pick(!install, tr("downloads.badge.installed"), "")))).Style(style.Grow(1), style.FontFeatures("tnum"))
							if rec := ch.speed(e); !install && rec.TokensPerSecond > 0 {
								captionNum(trf("models.card.measured", "rate", fmt.Sprintf("%.1f", rec.TokensPerSecond))).Style(style.FontWeight(600))
							}
						})
					}).OnClick(func() {
						if install {
							s.openModelEngineInstall(e, ch.releases[e.Name])
						} else {
							mdlWhen(!sel, func() { setMap(&st.enginePicks, st.compareKey, e.Name) })
						}
						st.compareOpen = false
						s.notify()
					})
				}
				for i, e := range append(slices.Clone(ch.ready), ch.install...) {
					ins := i >= len(ch.ready)
					renderRow(e, !ins && selected.Name == e.Name, i == 0, ins)
				}
			}))
		}, func() {
			dialogActionsRow(func() {
				button(tr("common.close")).OnClick(func() { st.compareOpen = false; s.notify() })
				mdlWhen(manual, func() {
					primaryButton(tr("models.card.follow")).OnClick(func() { delete(st.enginePicks, st.compareKey); st.compareOpen = false; s.notify() })
				})
			})
		})
	})
}

// --- Model card metadata, homepages, shells & installed model cards ---

type modelHomepageLink struct{ URL, SourceLabel string }

func formatModelBrandArch(arch string) string {
	return cmp.Or(modelBrandCanon[strings.ToLower(strings.TrimSpace(arch))], strings.TrimSpace(arch))
}
func modelSourceInfo(rawURL string) (label, key string) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return "", ""
	}
	host := strings.ToLower(u.Host)
	return pick(strings.Contains(host, "huggingface.co"), "Hugging Face", pick(strings.Contains(host, "modelscope.cn"), "ModelScope", u.Host)),
		pick(strings.Contains(host, "huggingface.co"), core.DownloadSourceHuggingFace, pick(strings.Contains(host, "modelscope.cn"), core.DownloadSourceModelScope, ""))
}
func appendModelHomepageLink(links []modelHomepageLink, rawURL, sourceLabel string) []modelHomepageLink {
	cleanURL := strings.TrimSpace(rawURL)
	if cleanURL == "" {
		return links
	}
	hostLbl, sourceKey := modelSourceInfo(cleanURL)
	normURL := strings.TrimRight(strings.ToLower(cleanURL), "/")
	if slices.ContainsFunc(links, func(ex modelHomepageLink) bool {
		_, k := modelSourceInfo(ex.URL)
		return strings.TrimRight(strings.ToLower(ex.URL), "/") == normURL || (sourceKey != "" && k == sourceKey)
	}) {
		return links
	}
	return append(links, modelHomepageLink{cleanURL, cmp.Or(sourceLabel, hostLbl)})
}
func modelCatalogHomepages(entry core.CatalogEntry, preferredSource string) []modelHomepageLink {
	var links []modelHomepageLink
	addRepo := func(raw, fallback string) {
		if repo := modelCatalogRepoURL(raw); repo != "" {
			lbl, _ := modelSourceInfo(repo)
			links = appendModelHomepageLink(links, repo, cmp.Or(fallback, lbl))
		}
	}
	activeURL, activeLabel := modelCatalogSource(entry, preferredSource)
	addRepo(activeURL, activeLabel)
	addRepo(entry.URL, "")
	mdlWhen(len(links) == 0, func() { addRepo(entry.URL, "Hugging Face") })
	mdlWhen(entry.MirrorURL != "", func() { addRepo(entry.MirrorURL, modelCatalogMirrorLabel(entry)) })
	mdlWhen(len(links) == 0 && entry.HomepageURL != "", func() {
		lbl, _ := modelSourceInfo(entry.HomepageURL)
		links = appendModelHomepageLink(links, entry.HomepageURL, lbl)
	})
	return links
}
func normalizeModelCatalogLookupKey(v string) string {
	for _, key := range []string{"downloads.model.title_suffix.gguf", "downloads.model.title_suffix.directory", "downloads.model.title_suffix.ninfer"} {
		v = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(v, l10n.TR(key)), l10n.T(l10n.LanguageZhHans, key)), l10n.T(l10n.LanguageEn, key))
	}
	v = strings.ToLower(strings.TrimSpace(v))
	for _, suf := range []string{".gguf", ".ninfer", " (directory model)", " (ninfer container)"} {
		v = strings.TrimSuffix(v, suf)
	}
	return strings.TrimSpace(v)
}
func (s *viewState) matchCatalogEntryForModel(m core.ModelAsset) (core.CatalogEntry, bool) {
	cands := [2]string{normalizeModelCatalogLookupKey(m.Name), normalizeModelCatalogLookupKey(remotePathBase(m.Path))}
	for _, entry := range core.Catalog() {
		if entry.Kind != core.CatalogModel || (m.Format != "" && modelCatalogFormat(entry) != m.Format) {
			continue
		}
		titleKey, urlKey := normalizeModelCatalogLookupKey(modelCatalogTitle(entry)), ""
		if u, err := url.Parse(entry.URL); err == nil && u.Path != "" {
			urlKey = normalizeModelCatalogLookupKey(path.Base(u.Path))
		}
		if slices.ContainsFunc(cands[:], func(c string) bool { return c != "" && (c == titleKey || c == urlKey) }) {
			return entry, true
		}
	}
	return core.CatalogEntry{}, false
}
func (s *viewState) installedModelHomepagesFor(isRemote bool, node core.NodeSnapshot, m core.ModelAsset, preferredSource string) (links []modelHomepageLink, matched *core.CatalogEntry) {
	addSrc := func(rawURL string) {
		if repo := modelCatalogRepoURL(rawURL); repo != "" {
			lbl, _ := modelSourceInfo(repo)
			links = appendModelHomepageLink(links, repo, lbl)
		}
		mdlWhen(matched == nil, func() {
			if entry, ok := core.CatalogEntryByURL(rawURL); ok {
				matched = &entry
			}
		})
	}
	addSrc(m.SourceURL)
	if isRemote && len(links) == 0 {
		norm := func(r string) string {
			return strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(r), `\`, "/"), "/")
		}
		a := norm(m.Path)
		for i := len(node.Downloads) - 1; i >= 0; i-- {
			task, o := node.Downloads[i], norm(node.Downloads[i].OutPath)
			samePath := a != "" && o != "" && (strings.EqualFold(a, o) || pick(len(o) >= 2 && o[1] == ':', strings.HasPrefix(strings.ToLower(a), strings.ToLower(o)+"/"), strings.HasPrefix(a, o+"/")))
			if task.Kind == "model" && task.State == "done" && samePath && modelCatalogRepoURL(task.SourceURL) != "" {
				addSrc(task.SourceURL)
				break
			}
		}
	} else if !isRemote {
		for _, task := range s.downloads {
			mdlWhen(task.Kind == "model" && modelAssetMatchesOutDir(m.Path, task.OutDir), func() { addSrc(task.SourceUrl); addSrc(task.RequestedSourceUrl) })
		}
	}
	if matched == nil {
		if entry, ok := s.matchCatalogEntryForModel(m); ok {
			matched = &entry
		}
	}
	mdlWhen(matched != nil, func() {
		for _, link := range modelCatalogHomepages(*matched, preferredSource) {
			links = appendModelHomepageLink(links, link.URL, link.SourceLabel)
		}
	})
	return links, matched
}
func inferModelQuantBadge(name string) string {
	upper := strings.ToUpper(name)
	for _, tag := range []string{"PTQ1_0", "PQ2_0", "IQ2_XXS", "IQ3_XXS", "IQ4_XS", "Q2_K", "Q3_K_XL", "Q3_K_M", "Q4_K_M", "Q4_K_S", "Q4_0", "Q5_K_M", "Q5_K_S", "Q6_K", "Q8_0", "FP16", "BF16", "4BIT", "4-BIT", "8BIT", "8-BIT"} {
		if strings.Contains(upper, tag) {
			return pick(tag == "4BIT", "4-bit", pick(tag == "8BIT", "8-bit", tag))
		}
	}
	return ""
}
func modelCardGridColumns(count int) int {
	if count <= 0 || isCompactContent(0) {
		return 1
	}
	return contentColumns(360, 3)
}
func modelCardShellLabeled(key, ariaLabel string, selected bool, body func()) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	attrs := []style.Attr{style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Group), style.Padding(t.Card.PaddingY, t.Card.PaddingX), style.Radius(t.Radius.Surface), style.Background(pick(selected && c.Theme().Dark, t.Color.Elevated, t.Color.Surface))}
	mdlWhen(!selected, func() {
		attrs = append(attrs, style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault), style.Hover(append([]style.Attr{style.BorderColor(t.Color.BorderStrong)}, pick(c.Theme().Dark, []style.Attr{style.Background(t.Color.Elevated)}, nil)...)...))
	})
	cardBox := ui.Column().Key(key).Style(attrs...)
	mdlWhen(ariaLabel != "", func() { cardBox.Role(ui.RoleGroup).Label(ariaLabel) })
	mdlWhen(selected, func() { applyAccentBorderOverlay(cardBox, t.Color.Accent, t.Radius.Surface) })
	design.ApplyShadow(cardBox, t.Elevation.XS)
	innerW := max(float32(200), containerWidth(cardBox, 0)-t.Card.PaddingX*2-2)
	return cardBox.Children(func() { withContainerWidthHint(innerW, body) })
}
func (s *viewState) modelCardHomepageButtons(title string, links []modelHomepageLink) {
	if len(links) == 0 {
		return
	}
	t := design.TokensOf()
	design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Height(t.Control.SM), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
		for _, link := range links {
			if u, src := link.URL, link.SourceLabel; u != "" {
				label := pick(src != "", trf("models.card.homepage_source_label", "source", src, "name", title), trf("models.card.homepage_label", "name", title))
				btn := mdlCenter(t.Control.SM, t.Control.SM, style.Radius(t.Radius.SM)).Key("homepage-" + src + "-" + u).Role(ui.RoleButton).Focusable().Label(label)
				mdlTipVis(applyHoverPressBg(btn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() { renderModelSourceLogo(u, src, 15, t.Color.FgSecondary) }), label+"\n"+u).OnClick(func() { s.openDownloadURL(title, u); s.notify() })
			}
		}
	})
}
func installedModelKey(m core.ModelAsset) string { return m.Name + "|" + m.Path }
func (s *viewState) installedModelCard(m core.ModelAsset, inv modelEngineInventory, pending *pendingAssetDelete) {
	s.renderInstalledModelCardUnified(false, core.NodeSnapshot{}, inv, m, pending)
}
func (s *viewState) remoteInstalledModelCard(node core.NodeSnapshot, inv modelEngineInventory, m core.ModelAsset, pending *pendingAssetDelete) {
	s.renderInstalledModelCardUnified(true, node, inv, m, pending)
}

func (s *viewState) renderInstalledModelCardUnified(isRemote bool, node core.NodeSnapshot, inventory modelEngineInventory, m core.ModelAsset, pending *pendingAssetDelete) {
	t, engines := design.TokensOf(), s.modelEngineChoices(m, inventory)
	title := pick(isRemote, cmp.Or(m.Name, remotePathBase(m.Path)), cmp.Or(strings.TrimSpace(m.Name), modelLabel(m)))
	homepages, catalogMatch := s.installedModelHomepagesFor(isRemote, node, m, pick(isRemote, s.nodes.remoteModelSource, s.effectiveDownloadSource()))
	summaryText, summaryWarn := "", false
	if !isRemote && !m.Available {
		if reason := cmp.Or(strings.TrimSpace(deviceLabel(m.Reason)), strings.TrimSpace(m.Reason)); reason != "" {
			summaryText, summaryWarn = trf("common.unavailable_reason", "reason", reason), true
		}
	} else if catalogMatch != nil {
		summaryText = catalogMatch.Summary
	}
	sizeVal, params, quant, archVal, ctxVal := "", "", "", formatModelBrandArch(m.Architecture), ""
	mdlWhen(mdlPosInt64(m.SizeBytes) > 0, func() { sizeVal = pick(isRemote, formatDownloadBytes(*m.SizeBytes), compactAssetBytes(*m.SizeBytes)) })
	mdlWhen(catalogMatch != nil, func() {
		params, quant, archVal = catalogMatch.Parameters, catalogMatch.Quantization, pick(archVal == "" && !isRemote, formatModelBrandArch(catalogMatch.Architecture), archVal)
	})
	if match := modelParamSizeRe.FindStringSubmatch(title); params == "" && len(match) >= 2 {
		params = strings.ToUpper(match[1])
	}
	quant = cmp.Or(quant, inferModelQuantBadge(title))
	cl := mdlPosInt64(m.ContextLength)
	mdlWhen(cl == 0 && !isRemote && catalogMatch != nil && catalogMatch.RecommendedContext > 0, func() { cl = catalogMatch.RecommendedContext })
	mdlWhen(cl > 0, func() { ctxVal = starterContextShort(cl) })
	modelKey, cardKey := installedModelKey(m), pick(isRemote, "remote-inst-model-"+m.Path, "installed-model-card-"+installedModelKey(m))
	selected := (s.serviceParams.open && s.serviceParams.model == title) || (!isRemote && s.standalone.drawerOpen && s.standalone.modelName == m.Name)
	var standaloneSub modelStandaloneSubrow
	var runningSvc core.EngineState
	var remoteRunning bool
	if isRemote {
		svc, ok := s.findRunningServiceByModelEngine(title, "")
		runningSvc, remoteRunning = svc, ok && svc.State == "running"
	} else if m.Available {
		rowState, svc, endpoint, logPath, canWebUI := s.standaloneRowState(m)
		standaloneSub = modelStandaloneSubrow{rowState: rowState, svc: svc, endpoint: endpoint, logPath: logPath}
		if rowState == "failed" {
			lastErr := s.standalone.lastErrors[m.Name]
			standaloneSub.hasLastErr, standaloneSub.apiErr = lastErr != nil, pick(lastErr != nil, lastErr, svc.Error)
			mdlWhen(standaloneSub.apiErr != nil, func() { standaloneSub.errSummary = apiErrorSummary(standaloneSub.apiErr) })
		} else if canWebUI && mdlStandaloneActive(rowState) {
			standaloneSub.webURL, standaloneSub.webOK, _ = serviceWebUIInfo(svc)
		}
	}
	modelCardShellLabeled(cardKey, title, selected, func() {
		ui.Row().Style(style.Width(style.Fill), style.MinHeight(max(float32(installedModelIconSize), badgeRowMinHeight()*2+t.Space.Rel.Atomic)), style.Align(style.Start), style.Gap(t.Space.Rel.Tight)).Children(func() {
			modelIconBox(pick(isRemote, title, title+" "+s.modelIconHint(m.Name)), installedModelIconSize, t.Radius.Inset)
			vGrow(t.Space.Rel.Atomic, func() {
				fillRow(t.Space.Rel.Tight, func() {
					ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
						titleEl := ui.Text(title).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
						if summaryText != "" && !summaryWarn && m.Available {
							design.TooltipVisual(titleEl, title+"\n"+summaryText)
						} else {
							design.TooltipIfTruncated(titleEl, title, title, t.Type.Body, true)
						}
						if !m.Available {
							smBadge(tr("common.unavailable"), design.StateWarning, badgeDot)
						} else if badgeState := pick(isRemote, pick(remoteRunning, "running", ""), standaloneSub.rowState); badgeState != "" {
							minW := dotBadgeMinWidth(currentTheme().Rem(.86), 12+t.Space.Rel.Atomic, tr("models.serve.badge.preparing"), tr("models.serve.badge.starting"), tr("models.serve.badge.running"), tr("models.serve.badge.stopping"), tr("models.serve.badge.failed"))
							smBadge(tr("models.serve.badge."+badgeState), pick(badgeState == "running", design.StateSuccess, pick(badgeState == "failed", design.StateDanger, design.StateActive)), badgeDot).Style(style.MinWidth(minW))
						}
					})
					mdlWhen(sizeVal != "", func() {
						ui.Text(sizeVal).Style(style.FontWeight(600), style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.NoShrink(true), style.SingleLine(true))
					})
				}).Style(style.MinHeight(badgeRowMinHeight()))
				hWrap(t.Space.Rel.Tight, func() {
					if fmtLbl := core.ModelFormatLabel(m.Format); (isRemote || m.Format != "") && fmtLbl != "" {
						smBadge(fmtLbl, design.StateNeutral, badgeOutline)
					}
					for _, sp := range nonEmptyStrings(params, quant, archVal, ctxVal) {
						captionNum(sp).Style(style.SingleLine(true))
					}
				}).Style(style.MinHeight(badgeRowMinHeight()))
			})
		})
		mdlFillCol(0, func() {
			s.renderModelEngines(m, engines, catalogMatch)
			if isRemote && remoteRunning {
				chatLabel, targetID := tr("models.serve.action.chat"), chatRemoteTargetID(node.Record.NodeID, runningSvc.ServiceID)
				fillRow(0, func() {
					tactileLabeledButton(labeledActionPrimary, remixicon.MessageSquare, chatLabel).Label(chatLabel + " · " + title).Style(style.NoShrink(true)).Disabled(!node.Online || s.busy || s.chatTargetSwitchBlocked(targetID)).OnClick(func() { s.openChatForTargetID(targetID); s.notify() })
				}).Key("remote-inst-chat-row-"+m.Path).Style(style.Justify(style.End), style.Padding(t.Space.Inset.NestedX, 0, 0, 0))
			} else if !isRemote {
				collapseRevealPadded("installed-model-standalone-subrow-"+modelKey, standaloneSub.visible(), collapseSpacing{Top: t.Space.Inset.NestedX}, func() { s.renderModelStandaloneSubrow(m, standaloneSub) })
			}
		})
		mdlWhen(summaryText != "" && (summaryWarn || !m.Available), func() {
			fillRow(0, func() {
				mdlIfTip(ui.Text(summaryText).Style(style.FontSize(t.Type.Caption), style.TextColor(pick(summaryWarn, design.TokensOf().State.ForKind(design.StateWarning), t.Color.FgSecondary)), style.Grow(1), style.MinWidth(0), style.MaxLines(2)), summaryText, t.Type.Caption)
			}).Style(style.MinHeight(max(18, t.Type.Caption*1.55)))
		})
		ui.Column().Key("installed-card-footer-"+cardKey).Style(style.Width(style.Fill), style.Grow(1), style.Justify(style.End), style.Gap(t.Space.Rel.Tight)).Children(func() {
			cardDivider()
			fillRow(t.Space.Rel.Tight, func() {
				ui.Box().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
					cleaned, label := strings.TrimRight(strings.ReplaceAll(strings.TrimSpace(m.Path), `\`, "/"), "/"), tr("models.card.local_file")
					if dir := path.Dir(cleaned); cleaned != "" && dir != "" && dir != "." && dir != "/" {
						mdlWhen(path.Base(dir) != "" && path.Base(dir) != "." && path.Base(dir) != "/", func() { label = trf("models.card.local_badge_dir", "dir", path.Base(dir)) })
					}
					var el ui.Element
					row := ui.Row().Style(style.MinWidth(0), style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.SM), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
						mdlIcon(remixicon.HardDrive, 13, t.Color.FgTertiary)
						el = secondaryCaption(label).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
					})
					tooltipOnParentIfCut(row, el, label, cmp.Or(strings.TrimSpace(m.Path), label), t.Type.Caption)
				})
				design.TooltipGroup(ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
					if !isRemote && m.Available {
						reason := pick(s.environmentMissing(), tr("shell.nav.new_task_hint.env_missing"), pick(s.busy, tr("models.action.blocked.busy"), pick(s.roundWorkActive(), tr("models.action.benchmark_blocked_hint"), "")))
						modelRowButton(cardGhostIconButton, remixicon.Gauge, tr("models.action.benchmark_with_model"), m.Name, reason, func() {
							eng := s.resolveCompatibleEngineForModel(m.Name)
							pick(eng != "", func() { s.newBenchmarkWithSelection(eng, m.Name) }, s.newBenchmark)()
							s.notify()
						})
					}
					moreMenuButton(moreMenuOptions{ID: pick(isRemote, "remote-model-"+node.Record.NodeID+"-"+m.Path, "installed-model-"+modelKey), Tooltip: tr("common.more") + " · " + title, Items: s.installedModelMoreItemsUnified(isRemote, node, m, title, engines, homepages, standaloneSub, pending)})
				})
			})
		})
	})
}
func (s *viewState) installedModelMoreItemsUnified(isRemote bool, node core.NodeSnapshot, m core.ModelAsset, title string, engines modelEngineChoices, homepages []modelHomepageLink, sub modelStandaloneSubrow, pending *pendingAssetDelete) []moreMenuItem {
	var items []moreMenuItem
	if !isRemote {
		active := mdlStandaloneActive(sub.rowState)
		mdlAddIf(&items, active && sub.endpoint != "", moreMenuItem{Label: tr("engine.action.copy_endpoint"), Icon: remixicon.Copy, OnClick: func() { s.copyServiceEndpoint(sub.svc) }})
		mdlAddIf(&items, active && sub.webOK, moreMenuItem{Label: tr("common.action.open_web_ui"), Icon: remixicon.ExternalLink, OnClick: func() { s.openEngineWebUI(sub.webURL) }})
		mdlAddIf(&items, sub.logPath != "", moreMenuItem{Label: tr("common.action.open_log"), Icon: remixicon.FileText, OnClick: func() { s.openEngineCardLog(sub.logPath) }})
	}
	firstModelSection := len(items) > 0
	addModel := func(ok bool, it moreMenuItem) {
		mdlWhen(ok, func() { it.DividerBefore, firstModelSection = firstModelSection, false; items = append(items, it) })
	}
	addModel(m.Path != "" && !isRemote, moreMenuItem{Label: tr("models.card.open_dir_action"), Icon: remixicon.FolderOpen, Disabled: s.busy, OnClick: func() { s.revealAsset("model", m.Name) }})
	addModel(m.Path != "", moreMenuItem{Label: tr("models.card.copy_path"), Icon: remixicon.Copy, OnClick: func() { s.copyToClipboardKeys(m.Path, "common.copied", "common.copy_failed") }})
	addModel(m.Available && len(engines.ready)+len(engines.install) >= 2, moreMenuItem{Label: tr("models.card.compare"), Icon: remixicon.Cpu, OnClick: func() { s.modelLibrary.compareKey, s.modelLibrary.compareOpen = s.modelEngineKey(m), true }})
	if !isRemote && m.Available && len(engines.ready) > 0 {
		if eng, _ := s.cardEngine(m, engines); engines.speed(eng).ReportRef != "" {
			ref := engines.speed(eng).ReportRef
			addModel(true, moreMenuItem{Label: tr("common.action.view_report"), Icon: remixicon.FileText, OnClick: func() { s.openReport(ref) }})
		}
	}
	for _, link := range homepages {
		if u, src := link.URL, link.SourceLabel; u != "" {
			items = append(items, moreMenuItem{Label: pick(src != "", trf("models.card.homepage_source_label", "source", src, "name", title), trf("models.card.homepage_label", "name", title)), Icon: remixicon.Globe, OnClick: func() { s.openDownloadURL(title, u) }})
		}
	}
	mdlAddIf(&items, m.Deletable, moreMenuItem{
		Label: pick(isRemote, tr("nodes.lib.delete_remote_asset"), trf("models.action.delete_label", "name", m.Name)), Icon: remixicon.Trash, Danger: true,
		Disabled: pick(isRemote, !node.Online || s.busy, s.busy || pending.inspecting), DividerBefore: len(items) > 0,
		OnClick: pick(isRemote, func() {
			s.openRemoteDeleteConfirm(pending, node.Record.NodeID, "model", title, m.Path, m.DeletePath, m.SizeBytes)
		}, func() {
			s.openDeleteConfirm(pending, assetDeleteTarget{kind: "model", name: m.Name, path: m.Path, format: m.Format, sizeBytes: m.SizeBytes})
		}),
	})
	return items
}

// --- Model benchmark evidence, exclusivity & engine updates ---

func (s *viewState) modelEvidenceFor(modelName string) (core.ModelEvidenceSummary, bool) {
	if key := core.NormalizeModelEvidenceKey(modelName); len(s.modelEvidence) > 0 && key != "" {
		summary, ok := s.modelEvidence[key]
		return summary, ok && summary.Best != nil
	}
	return core.ModelEvidenceSummary{}, false
}
func (s *viewState) bestSpeedForService(svc core.EngineState) (*core.EngineSpeedRecord, bool) {
	candidates := appendNonEmpty(nil, strings.TrimSpace(svc.ModelName), strings.TrimSpace(svc.Model))
	if len(candidates) == 0 {
		return nil, false
	}
	wantEngine := core.NormalizeEvidenceEngineKey(cmp.Or(strings.TrimSpace(svc.Family), strings.TrimSpace(svc.EngineName), strings.TrimSpace(svc.Adapter)))
	if s.modelEvidence == nil && s.service != nil && !s.modelEvidenceLoading {
		if s.win == nil && s.updateWindow == nil {
			ev := s.service.ModelBenchmarkEvidence()
			mdlInitMap(&ev)
			s.modelEvidence = ev
		} else if s.ctx == nil || s.ctx.Err() == nil {
			sv := s.service
			s.modelEvidenceLoading = true
			go func() {
				ev := sv.ModelBenchmarkEvidence()
				mdlInitMap(&ev)
				s.updateViewIfActive(func() {
					s.modelEvidenceLoading = false
					mdlWhen(s.modelEvidence == nil, func() { s.modelEvidence = ev })
				})
			}()
		}
	}
	for _, model := range candidates {
		summary, ok := s.modelEvidenceFor(model)
		if !ok {
			continue
		}
		rec := summary.Best
		if wantEngine != "" {
			rec = nil
			if idx := slices.IndexFunc(summary.ByEngine, func(r core.EngineSpeedRecord) bool { return core.NormalizeEvidenceEngineKey(r.Engine) == wantEngine }); idx >= 0 {
				rec = &summary.ByEngine[idx]
			}
		}
		if rec != nil {
			cp := *rec
			return &cp, true
		}
		return nil, false
	}
	return nil, false
}
func serviceMemoryDisplay(state core.EngineState) string {
	gb, measured, known := core.ServiceMemoryUsage(state)
	return pick(!known, "—", trf(pick(measured, "services.card.metric.memory_measured", "services.card.metric.memory_estimated"), "gb", fmt.Sprintf("%.1f", gb)))
}
func exclusivityBadge(status string) {
	if s := strings.TrimSpace(status); s == core.ExclusivityExclusive || s == core.ExclusivityExternal {
		inlineBadge(tr("reports.exclusivity."+s), pick(s == core.ExclusivityExclusive, design.StateSuccess, design.StateWarning), badgeOptions{Size: design.SizeSM})
	}
}
func fetchRemoteReportExclusivity(svc *core.Service, nodeID, reportID string) string {
	if svc != nil {
		if meta, err := svc.RemoteReportMetadata(nodeID, reportID); err == nil {
			return cmp.Or(strings.TrimSpace(meta.Exclusivity), core.ExclusivityUnknown)
		}
	}
	return core.ExclusivityUnknown
}
func (s *viewState) reportExclusivity(ref string) string {
	ref = strings.TrimSpace(ref)
	if nodeID, reportID, remote := remoteReportReferenceParts(ref); remote {
		if idx := slices.IndexFunc(s.reportSummaries(), func(r core.UnifiedReportSummary) bool {
			return r.ReportRef == ref && strings.TrimSpace(r.Exclusivity) != ""
		}); idx >= 0 {
			return s.reportSummaries()[idx].Exclusivity
		}
		if cached, ok := s.nodes.remoteReportExclusivities[ref]; ok {
			return cached
		}
		if s.service == nil {
			return core.ExclusivityUnknown
		}
		if s.win == nil && s.updateWindow == nil {
			status := fetchRemoteReportExclusivity(s.service, nodeID, reportID)
			setMap(&s.nodes.remoteReportExclusivities, ref, status)
			return status
		}
		if !s.nodes.remoteReportExclLoading[ref] && (s.ctx == nil || s.ctx.Err() == nil) {
			svc := s.service
			setMap(&s.nodes.remoteReportExclLoading, ref, true)
			go func() {
				status := fetchRemoteReportExclusivity(svc, nodeID, reportID)
				s.updateViewIfActive(func() {
					delete(s.nodes.remoteReportExclLoading, ref)
					setMap(&s.nodes.remoteReportExclusivities, ref, status)
				})
			}()
		}
		return core.ExclusivityUnknown
	}
	if ref == "" {
		return core.ExclusivityUnknown
	}
	base := filepath.Base(ref)
	return cmp.Or(strings.TrimSpace(s.reportExclusivities[ref]), pick(base != "" && base != "." && base != "/", strings.TrimSpace(s.reportExclusivities[base]), ""), core.ExclusivityUnknown)
}
func displayEngineUpdateVersion(eng core.EngineAsset, rawLatest string) string {
	trimmed := strings.TrimSpace(rawLatest)
	return pick(trimmed == "", "", cmp.Or(core.EngineDisplayVersion(core.EngineAsset{Name: eng.Name, Family: eng.Family, Distribution: eng.Distribution, Backend: eng.Backend, Version: trimmed}), trimmed))
}
func (s *viewState) pendingEngineUpdate(eng core.EngineAsset) (upd core.EngineUpdateInfo, rawLatest string, repairOnly, ok bool) {
	upd, ok = s.activeEngineUpdateMap()[eng.Name]
	rawLatest, repairOnly = strings.TrimSpace(upd.LatestVersion), upd.IsComponentRepairOnly()
	ok = ok && upd.HasUpdate && !upd.LatestInstalled && (repairOnly || rawLatest != "")
	return upd, rawLatest, repairOnly, ok
}
func (s *viewState) renderEngineUpdateBadge(eng core.EngineAsset) {
	upd, rawLatest, repairOnly, ok := s.pendingEngineUpdate(eng)
	if !ok {
		return
	}
	t, dispLatest := design.TokensOf(), displayEngineUpdateVersion(eng, rawLatest)
	availLabel := pick(repairOnly, tr("models.engine.repair_needed"), trf("models.engine.update_available", "version", dispLatest))
	updatingLabel := tr(pick(repairOnly, "models.engine.action.repairing", "models.engine.action.updating"))
	minW := dotBadgeMinWidth(currentTheme().Rem(.86), 2*t.Space.Rel.Tight+2, availLabel, trf("models.engine.update_available", "version", "v0.0.00"), updatingLabel)
	ui.Box().Key("eng-update-badge-"+eng.Name).Style(style.NoShrink(true), style.AlignSelf(style.Center), collapseTransition()).Children(func() {
		if s.activeEngineUpdateTaskActive(eng, upd) {
			inlineBadge(updatingLabel, design.StateActive, badgeOptions{Size: design.SizeSM, Live: true}).Style(style.MinWidth(minW))
			return
		}
		mdlTipVis(inlineBadge(availLabel, pick(repairOnly, design.StateWarning, design.StateInfo), badgeOptions{Size: design.SizeSM}).Style(style.MinWidth(minW)), pick(repairOnly, strings.Join(upd.MissingComponents, ", "), pick(dispLatest != rawLatest, rawLatest, "")))
	})
}
func (s *viewState) renderEngineUpdateAction(eng core.EngineAsset) {
	upd, rawLatest, repairOnly, ok := s.pendingEngineUpdate(eng)
	if !ok {
		return
	}
	updateLabel := pick(repairOnly, trf("models.engine.action.repair_label", "name", eng.Name, "components", strings.Join(upd.MissingComponents, ", ")), trf("models.engine.action.update_label", "name", eng.Name))
	targetLabel := pick(!repairOnly && rawLatest != "", trf("models.engine.action.update_to_label", "name", eng.Name, "version", rawLatest), updateLabel)
	active, oneClick, isHintCmd := s.activeEngineUpdateTaskActive(eng, upd), upd.CanOneClickUpdate(), strings.TrimSpace(upd.HintCommand) != ""
	tipText := tr(pick(active, pick(repairOnly, "models.engine.action.repairing", "models.engine.action.updating"), pick(oneClick, pick(repairOnly, "models.engine.action.repair_components", "models.engine.action.one_click_update"), pick(isHintCmd, "models.engine.action.copy_update_cmd", "models.engine.action.update"))))
	ui.Box().Label(tipText).Style(style.NoShrink(true), style.AlignSelf(style.Center)).Children(func() {
		btn := pick(!active && oneClick, primaryIconButton, outlineIconButton)(pick(!active && !oneClick && isHintCmd, remixicon.Copy, remixicon.CircleArrowUp), tipText).Label(updateLabel).Description(targetLabel).Disabled(active || s.busy || !s.activeNodeOnline())
		mdlWhen(!active, func() {
			btn.OnClick(func() {
				switch {
				case oneClick:
					s.updateActiveEngine(eng, upd)
				case isHintCmd:
					s.copyDownloadText(tr("downloads.copy_subject.install_cmd"), upd.HintCommand)
				case upd.Source == "remote" && strings.TrimSpace(upd.ReleaseID) == "" && strings.TrimSpace(upd.ReleaseURL) != "":
					s.openDownloadURL(eng.Name, upd.ReleaseURL)
				case s.remoteView():
					st := s.remoteEngineUI()
					mdlWhen(strings.TrimSpace(upd.ReleaseID) != "", func() { st.selectedRelease[upd.Family] = upd.ReleaseID })
					delete(st.selectedBuild, upd.Family)
					s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath, s.nodes.remoteEngineDetails = true, pick(eng.Deletable, eng.Path, ""), upd.Family
				default:
					s.triggerEngineUpdate(eng, upd)
				}
				s.notify()
			})
		})
	})
}
func (s *viewState) triggerEngineUpdate(eng core.EngineAsset, upd core.EngineUpdateInfo) {
	familyID := cmp.Or(strings.TrimSpace(eng.Family), inferEngineAssetFromText("", eng.Name, "").Family)
	fam, ok := s.engineCatalogRegistry().FamilyByID(familyID)
	st, hostPlatform := s.ensureDownloadsUI(), s.downloadsHostPlatform()
	hostReleases := fam.ReleasesForPlatform(hostPlatform, false)
	mdlWhen(len(hostReleases) == 0, func() { hostReleases = fam.Releases })
	if !ok || len(hostReleases) == 0 {
		s.openLocalEngineWizard(familyID)
		return
	}
	wantID, wantVer := strings.TrimSpace(upd.ReleaseID), cmp.Or(strings.TrimSpace(upd.ReleaseVersion), strings.TrimSpace(upd.LatestVersion))
	rel, matched := core.EngineRelease{}, false
	for _, list := range [][]core.EngineRelease{hostReleases, fam.Releases} {
		if idx := slices.IndexFunc(list, func(r core.EngineRelease) bool { return wantID != "" && r.ID == wantID }); !matched && idx >= 0 {
			rel, matched = list[idx], true
		}
		if idx := slices.IndexFunc(list, func(r core.EngineRelease) bool {
			return wantVer != "" && strings.EqualFold(strings.TrimSpace(r.Version), wantVer)
		}); !matched && idx >= 0 {
			rel, matched = list[idx], true
		}
	}
	mdlWhen(!matched, func() { rel = resolveEngineRelease(st.selectedRelease[fam.ID], hostReleases) })
	mdlWhen(rel.Channel != core.ReleaseStable && rel.Channel != core.ReleaseLatest, func() { st.drawerStableOnly = false })
	st.selectedRelease[fam.ID], st.selectedBuild[fam.ID] = rel.ID, ""
	build := pickEngineBuildForPlatform(st, fam.ID, rel, hostPlatform)
	st.openEngineDrawer(fam.ID, rel.ID, build.Platform, build.ID)
}

// --- Library controls: search, filtering, pagination & stable grid height ---

type modelLibraryUIState struct {
	enginePicks                                               map[modelEngineKey]string
	compareKey                                                modelEngineKey
	compareOpen                                               bool
	recommendedPage, installedPage, catalogPage               int
	installedQuery, installedLastQuery, installedEngineFilter string
	installedEngineName, catalogQuery, catalogLastQuery       string
}
type paginatedGridHeightState struct {
	fullPageH, lastMeasuredW float32
	lastScopeKey             string
	lastCols                 int
	lastPageWasFull          bool
}
type paginatedModelGridOpts struct {
	key, scopeKey                              string
	cols, pageItemsCount, pageSize, totalPages int
	header                                     func()
}

func (st *modelLibraryUIState) normalizeInstalledEngineFilter() string {
	if st == nil {
		return "all"
	}
	st.installedEngineFilter = cmp.Or(strings.TrimSpace(st.installedEngineFilter), "all")
	mdlWhen(st.installedEngineFilter == "all", func() { st.installedEngineName = "" })
	return st.installedEngineFilter
}
func (st *modelLibraryUIState) syncInstalledQuery() {
	mdlWhen(st.installedQuery != st.installedLastQuery, func() { st.installedLastQuery, st.installedPage = st.installedQuery, 0 })
}
func modelCardPageSize(cols int) int { return pick(cols >= 3, 6, 4) }
func paginateModelSlice[T any](items []T, page *int, pageSize int) ([]T, int, int) {
	return paginateSlice(items, page, pick(pageSize <= 0, 4, pageSize))
}
func installedModelMatchesEngine(m core.ModelAsset, family, defaultBackend string, engines []core.EngineAsset) bool {
	if family == "" || family == "all" {
		return true
	}
	if !m.Available {
		return false
	}
	if len(engines) > 0 {
		return slices.ContainsFunc(engines, func(eng core.EngineAsset) bool { return core.CompatibleStandaloneEngine(m, eng) })
	}
	return pick(family == "llama-cpp", m.Format == "gguf", core.CompatibleStandaloneEngine(m, core.EngineAsset{Family: family, Backend: defaultBackend}))
}
func (s *viewState) renderInstalledEngineSelect(models []core.ModelAsset) {
	active, targetDarwin, families := s.modelLibrary.normalizeInstalledEngineFilter(), s.activeTargetIsDarwin(), make([]string, 0, len(catalogEngineFilterOrder))
	for _, family := range catalogEngineFilterOrder {
		engines, _ := s.resolveFilterEngines(family, "")
		defBackend := uninstalledEngineBackend(family, "", targetDarwin)
		mdlAddIf(&families, family == active || slices.ContainsFunc(models, func(m core.ModelAsset) bool { return installedModelMatchesEngine(m, family, defBackend, engines) }), family)
	}
	renderEngineFilterSelect("installed-engine-select", families, &s.modelLibrary.installedEngineFilter, func(string) { s.modelLibrary.installedEngineName, s.modelLibrary.installedPage = "", 0 })
}
func (s *viewState) filterInstalledModelsWithEngine(models []core.ModelAsset, query, family, engineName string) []core.ModelAsset {
	family, q := cmp.Or(strings.TrimSpace(family), "all"), strings.ToLower(strings.TrimSpace(query))
	if family == "all" && q == "" {
		return models
	}
	var engines []core.EngineAsset
	var defaultBackend string
	mdlWhen(family != "all", func() {
		engines, _ = s.resolveFilterEngines(family, engineName)
		defaultBackend = uninstalledEngineBackend(family, "", s.activeTargetIsDarwin())
	})
	out := make([]core.ModelAsset, 0, len(models))
	for _, m := range models {
		if family != "all" && !installedModelMatchesEngine(m, family, defaultBackend, engines) {
			continue
		}
		if q != "" {
			parts := []string{m.Name, modelLabel(m), m.Format, core.ModelFormatLabel(m.Format), m.Architecture, formatModelBrandArch(m.Architecture), inferModelQuantBadge(m.Name), m.Path}
			if entry, ok := s.matchCatalogEntryForModel(m); ok {
				parts = append(parts, entry.Publisher, entry.Parameters, entry.Quantization, entry.Summary, modelCatalogEngineLabel(entry))
			}
			if !strings.Contains(strings.ToLower(strings.Join(parts, " ")), q) {
				continue
			}
		}
		out = append(out, m)
	}
	return out
}
func (s *viewState) filterInstalledModels(models []core.ModelAsset, query string) []core.ModelAsset {
	return s.filterInstalledModelsWithEngine(models, query, s.modelLibrary.normalizeInstalledEngineFilter(), s.modelLibrary.installedEngineName)
}
func renderPaginatedModelGrid(opts paginatedModelGridOpts, buildCards func()) {
	t := design.TokensOf()
	slot := ui.Column().Key(opts.key+"-slot").Style(style.Width(style.Fill), style.MinWidth(0))
	st := pageWindowState("paginated-grid-h-"+opts.key, func() paginatedGridHeightState { return paginatedGridHeightState{} })
	measuredW := slot.LayoutBounds().W
	mdlWhen(st.lastScopeKey != opts.scopeKey || st.lastCols != opts.cols || (st.lastMeasuredW > 0 && measuredW > 0 && math.Abs(float64(measuredW-st.lastMeasuredW)) > 16), func() { st.fullPageH, st.lastPageWasFull = 0, false })
	mdlWhen(measuredW > 0, func() { st.lastMeasuredW = measuredW })
	st.lastScopeKey, st.lastCols = opts.scopeKey, opts.cols
	perCardW := max(float32(220), (containerWidth(slot, 0)-t.Space.Rel.Group*float32(max(0, opts.cols-1)))/float32(max(1, opts.cols)))
	slot.Children(func() {
		body := ui.Column().Key(opts.key+"-body").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0))
		if opts.totalPages > 1 {
			mdlWhen(st.lastPageWasFull && body.LayoutBounds().H > st.fullPageH, func() { st.fullPageH = body.LayoutBounds().H })
			mdlWhen(st.fullPageH > 0, func() { slot.Style(style.MinHeight(st.fullPageH)) })
			st.lastPageWasFull = opts.pageItemsCount == opts.pageSize
		} else {
			st.fullPageH, st.lastPageWasFull = 0, false
		}
		body.Children(func() {
			mdlWhen(opts.header != nil, opts.header)
			ui.Box().Key(opts.key).Style(style.Width(style.Fill), style.Columns(style.Repeat(opts.cols, style.Fr(1))), style.Gap(t.Space.Rel.Group)).Children(func() { withContainerWidthHint(perCardW, buildCards) })
		})
	})
}
func modelCardSearchControl(key string, query *string, placeholder string) ui.Element {
	t := design.TokensOf()
	phW := cachedMeasureTextWidth(placeholder, t.Type.Body, 0, false)
	targetW, availW := max(float32(236), min(float32(340), phW+72)), estimatedContentWidth()
	host := ui.Box().Key(key).Style(style.Width(targetW), style.MaxWidth(style.Percent(100)), style.NoShrink(true))
	hostW := containerWidth(host, pick(availW > 0 && availW < targetW, availW, targetW))
	mdlWhen(availW > 0 && availW < hostW, func() { hostW = availW })
	return host.Children(func() {
		querySig := bindSignal(query, false)
		clearQuery := func() { *query = ""; querySig.Set(""); notifyActiveView() }
		studioTextBox(query, design.TextBoxOptions{Placeholder: pick(hostW > 0 && phW+70 > hostW, tr("common.select.search_placeholder"), placeholder), LeadingIcon: remixicon.Search(), OnSubmit: notifyActiveView}).
			Style(style.Width(style.Fill), style.Padding(t.Space.Inset.ControlY, t.Space.Scale.S8, t.Space.Inset.ControlY, t.Space.Scale.S9)).Label(placeholder).
			OnShortcut(0, ui.KeyEscape, func() { mdlWhen(querySig.Peek() != "", clearQuery) })
		ui.Show(func() bool { return strings.TrimSpace(querySig.Get()) != "" }, func() {
			ui.Row().Style(style.Position(style.Absolute), style.Top(0), style.Bottom(0), style.Right(7), style.Align(style.Center), style.Justify(style.Center)).PassThrough(true).Children(func() {
				clearBtn := mdlCenter(20, 20, style.Radius(t.Radius.Full)).Key(key + "-clear").Group().Role(ui.RoleButton).Focusable().Label(tr("models.search.clear") + " · " + placeholder)
				mdlTipVis(applyHoverPressBg(clearBtn, t.Color.Sunken, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() {
					design.Icon(remixicon.X).Style(style.Width(12), style.Height(12), style.TextColor(t.Color.FgSecondary), style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary)))
				}), tr("models.search.clear")).OnClick(clearQuery)
			})
		})
	})
}
func modelCardSearchNoMatch(onClear func()) {
	emptyGuideCard(emptyGuideOptions{Icon: remixicon.FileSearch, Title: tr("models.search.no_match_title"), Description: tr("models.search.no_match_desc"), Surface: emptySunken, Action: func() { mdlWhen(onClear != nil, func() { ghostButton(tr("models.search.clear")).OnClick(onClear) }) }})
}
func modelCardPaginationBar(key string, page *int, totalPages, totalCount int) {
	collapseReveal(key+"-wrap", totalPages > 1, 0, func() {
		t, cur := design.TokensOf(), min(max(0, *page), totalPages-1)
		*page = cur
		sectionScope := tr(pick(strings.Contains(key, "catalog"), "library.section.catalog_models", pick(strings.Contains(key, "recommended"), "models.recommended.more_heading", "models.section.installed_models")))
		hWrap(t.Space.Rel.Tight, func() {
			captionNum(trf("models.pagination.status", "page", cur+1, "totalPages", totalPages, "count", totalCount))
			mdlGrow()
			design.TooltipGroup(ui.Row().Style(style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
				compactPaginationIconButton(remixicon.ArrowLeft, tr("models.pagination.prev")).Label(tr("models.pagination.prev") + " · " + sectionScope).Disabled(cur == 0).OnClick(func() { *page = cur - 1; notifyActiveView() })
				pages := []int{0}
				start, end := min(max(1, cur-1), max(1, totalPages-4)), max(min(totalPages-2, cur+1), min(3, totalPages-2))
				mdlWhen(totalPages <= 7, func() { start, end = 1, totalPages-2 })
				mdlAddIf(&pages, start > 1, -1)
				for i := start; i <= end; i++ {
					pages = append(pages, i)
				}
				mdlAddIf(&pages, end < totalPages-2, -1)
				pages = append(pages, totalPages-1)
				for slotIdx, idx := range pages {
					if idx < 0 {
						ui.Box().Key(key+"-ell-"+strconv.Itoa(slotIdx)).Style(style.MinWidth(18), style.MinHeight(t.Control.SM), style.Align(style.Center), style.Justify(style.Center)).Children(func() { tertiaryCaption("…").Style(style.SingleLine(true)) })
						continue
					}
					active, pageStr, target := idx == cur, strconv.Itoa(idx+1), idx
					btnAttrs := append([]style.Attr{style.MinWidth(t.Control.SM), style.MinHeight(t.Control.SM), style.Padding(0, t.Space.Inset.ControlCompact), style.Radius(t.Radius.SM), style.Align(style.Center), style.Justify(style.Center), style.BorderWidth(1), style.BorderColor(pick(active, t.Color.Accent, style.Transparent))}, pick(active, []style.Attr{style.Background(t.Color.AccentSubtleBg)}, nil)...)
					btn := ui.Box().Key(key + "-p-" + strconv.Itoa(idx)).Style(btnAttrs...).Role(ui.RoleButton).Focusable().AccessSelected(active).Label(trf("models.pagination.page_btn_label", "page", idx+1) + " · " + sectionScope)
					mdlWhen(!active, func() {
						applyHoverPressBg(btn.Group(), style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
					})
					btn.Children(func() {
						ui.Box().Style(style.MinWidth(boldStableWidth(pageStr, t.Type.Caption)), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
							ui.Text(pageStr).Style(append([]style.Attr{style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.SingleLine(true)}, pick(active, []style.Attr{style.TextColor(t.Color.FgPrimary), style.FontWeight(style.Bold)}, []style.Attr{style.TextColor(t.Color.FgSecondary), style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary))})...)...)
						})
					}).OnClick(func() { *page = target; notifyActiveView() })
				}
				compactPaginationIconButton(remixicon.ArrowRight, tr("models.pagination.next")).Label(tr("models.pagination.next") + " · " + sectionScope).Disabled(cur >= totalPages-1).OnClick(func() { *page = cur + 1; notifyActiveView() })
			})
		}).Key(key).Style(style.Padding(t.Space.Inset.ControlY, 0, 0, 0))
	})
}

// --- Local downloads list, task cards & active engine installs banner ---

func isEngineDownloadKind(kind string) bool          { return core.IsEngineDownloadKind(kind) }
func downloadDisplayName(t core.DownloadTask) string { return cmp.Or(t.DisplayName, t.OutName) }
func formatDownloadBytes(v int64) string {
	for _, u := range [3]struct {
		n int64
		f string
	}{{1 << 30, "%.2f GiB"}, {1 << 20, "%.2f MiB"}, {1 << 10, "%.1f KiB"}} {
		if v >= u.n {
			return fmt.Sprintf(u.f, float64(v)/float64(u.n))
		}
	}
	return fmt.Sprintf("%d B", v)
}
func formatDownloadETA(seconds float64) string {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 1 {
		return l10n.TR("downloads.eta.almost_done")
	}
	total := int64(math.Round(seconds))
	return pick(total < 60, fmt.Sprintf("%02ds", total), pick(total < 3600, fmt.Sprintf("%dm %02ds", total/60, total%60), fmt.Sprintf("%dh %02dm", total/3600, (total%3600)/60)))
}
func downloadStateKind(state string) design.StateKind {
	if k, ok := downloadStateKinds[state]; ok {
		return k
	}
	return design.StateNeutral
}
func downloadStageLabel(stage string) string {
	if stage == "downloading" {
		return l10n.TR("common.state.downloading")
	}
	msg, _ := l10nLookupPrefix("", "downloads.stage.", stage)
	return msg
}
func renderDownloadIconAndDot(dotKey, kind, iconHint, stage, state string, spinning bool, progress float64) {
	t := design.TokensOf()
	pick(kind == "engine" || kind == "engine_update", engineIconBox, modelIconBox)(iconHint, 22, t.Radius.XS)
	mdlCenter(14, 14).Children(func() {
		if !spinning {
			ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.Background(design.StateScale(downloadStateKind(state)).Solid))
		} else if stage == "verifying" || stage == "verifying_installation" {
			design.DotProgressMorph(dotKey, dots.PatternScan, 0, 14, t.Color.Active.Solid, "")
		} else {
			design.DotProgressRing(dotKey, progress, 14, t.Color.Active.Solid, "")
		}
	})
}
func measuredMDButtonWidth(label string) float32 {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	return float32(math.Ceil(float64(cachedMeasureTextWidth(label, m.LabelSize, 600, false)))) + tactileButtonHorizontalChrome(design.ButtonOutline, m) + 2
}
func (s *viewState) downloadsView(scope downloadsScope) {
	type rankedTask struct {
		task     core.DownloadTask
		priority int
	}
	ranked := make([]rankedTask, 0, len(s.downloads))
	for i, task := range s.downloads {
		mdlAddIf(&ranked, !s.isDownloadDismissed(task) && scope.includes(task.Kind), rankedTask{task, pick(task.State == "downloading", 0, pick(task.State == "failed" && !s.downloadResolved(task, i), 1, 2))})
	}
	if len(ranked) == 0 {
		ui.Text(tr("downloads.tasks.empty"))
		return
	}
	slices.SortStableFunc(ranked, func(a, b rankedTask) int {
		if d := cmp.Compare(a.priority, b.priority); d != 0 {
			return d
		}
		ae, be := isEngineDownloadKind(a.task.Kind), isEngineDownloadKind(b.task.Kind)
		return pick(ae == be, 0, pick(ae, -1, 1))
	})
	items := design.BeginStaggerListKeyed("downloads-task-list", 0)
	ui.Column().Key("downloads-task-list").Style(style.Width(style.Fill)).Children(func() {
		for idx, item := range ranked {
			task := item.task
			items.Item("dl-task-"+cmp.Or(task.TaskId, fmt.Sprintf("idx-%d-%s", idx, task.OutName)), func() { mdlWhen(idx > 0, func() { cardDivider() }); s.downloadTaskCard(task) })
		}
		items.End()
	})
}
func (s *viewState) downloadTaskCard(task core.DownloadTask) {
	if isGuidedInstallTask(task) {
		s.polystrataDownloadTaskCard(task)
		return
	}
	t, loc := design.TokensOf(), design.ContextLocale()
	kind := tr(pick(task.Kind == "engine", "common.engine", pick(task.Kind == "engine_update", "downloads.kind.engine_update", "common.model")))
	indeterminate := (task.Kind == "engine" && task.TotalBytes == nil && task.DownloadedBytes == 0 && task.BytesPerSecond == nil && task.Stage == "") || task.Kind == "engine_update"
	meta, cancelStore := downloadTaskMetaLine(task, indeterminate), cancellingDownloadsStore()
	mdlWhen(terminal(task.State), func() { cancelStore.set(task.TaskId, false) })
	cancelling := !terminal(task.State) && cancelStore.has(task.TaskId)
	badgeState := pick(cancelling, "cancelling", task.State)
	stateMinW := dotBadgeMinWidth(currentTheme().Rem(.86), 2*t.Space.Rel.Tight+2, stateLabelFor(loc, "downloading"), stateLabelFor(loc, "cancelling"), stateLabelFor(loc, "done"), stateLabelFor(loc, "failed"), stateLabelFor(loc, "cancelled"), stateLabelFor(loc, "queued"))
	dismissW := squareIconButtonSize()
	actionSlotW := max(measuredMDButtonWidth(tr("common.action.cancel_download")), dismissW)
	mdlWhen(task.Kind != "engine_update", func() {
		actionSlotW = max(actionSlotW, max(measuredMDButtonWidth(tr("downloads.action.resume")), measuredMDButtonWidth(tr("downloads.action.recreate")), downloadCompletionSlotWidth(task.Kind))+t.Space.Rel.Tight+dismissW)
	})
	fromHF, hfOnly, _ := modelDownloadSourceState(task)
	directHFMirror := task.Kind == "model" && fromHF && effectiveHFMirrorMode(s.settings) != hfMirrorOff
	ui.Column().Key(task.TaskId).Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
		hWrap(t.Space.Rel.Tight, func() {
			dlName := downloadDisplayName(task)
			renderDownloadIconAndDot("dl-dots-"+task.TaskId, task.Kind, pick(task.Kind != "engine" && task.Kind != "engine_update", dlName+" "+task.OutName, dlName), task.Stage, task.State, task.State == "downloading", pick(!indeterminate && task.TotalBytes != nil, progressValue(task.DownloadedBytes, task.TotalBytes), -1.0))
			truncTextMiddle(dlName, t.Type.Caption, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
			smBadge(kind, design.StateNeutral, badgeOutline)
			mdlWhen(hfOnly, renderHuggingFaceOnlyBadge)
			smBadge(stateLabel(badgeState), downloadStateKind(badgeState), badgeSoft).Style(style.MinWidth(stateMinW))
			mdlGrow()
			ui.Row().Style(style.NoShrink(true), style.MinWidth(actionSlotW), style.MaxWidth(style.Percent(100)), style.MinHeight(t.Control.MD), style.Justify(style.End), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() { s.downloadActions(task, cancelling, cancelStore) })
		}).Style(style.MinWidth(0))
		hRow(0, func() {
			mdlWhen(meta != "", func() {
				mdlIfTip(ui.Text(meta).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true)), meta, t.Type.ShellLabel)
			})
		}).Style(style.MinWidth(0), style.MinHeight(shellLabelLineHeight()))
		collapseReveal("dl-progress-"+task.TaskId, task.State == "downloading" && task.TotalBytes != nil, 0, func() {
			progressBar(progressValue(task.DownloadedBytes, task.TotalBytes), tr("downloads.progress.download_label")).Style(style.Height(4))
		})
		collapseReveal("dl-error-"+task.TaskId, task.Error != nil, 0, func() {
			err, pk := s.downloadErrorForTask(task)
			s.downloadErrorViewWithOptions(err, true, directHFMirror, pk)
		})
		s.modelDownloadSourceGuidance(task)
	})
}
func (s *viewState) downloadTaskInCurrentWorkspace(task core.DownloadTask) bool {
	if task.Kind == "polystrata" || task.Kind == "polystrata_model" {
		return true
	}
	root := emptyText(s.settings.Effective.ModelsRoot)
	if task.Kind == "engine" || task.Kind == core.ManagedStrataInstallMode {
		root = ""
		if s.service != nil && s.service.BoundPaths() != nil {
			root = s.service.BoundPaths().Engines
		} else if ws := emptyText(s.settings.Effective.WorkspaceRoot); ws != "" {
			root = filepath.Join(ws, "engines")
		}
	}
	if root == "" || task.OutDir == "" {
		return true
	}
	_, err := core.Resolve(root, task.OutDir)
	return filepath.IsAbs(task.OutDir) && err == nil
}
func (s *viewState) downloadRetryActive(task core.DownloadTask) bool {
	isPoly := func(k string) bool {
		return k == "polystrata" || k == "polystrata_model" || k == core.ManagedStrataInstallMode
	}
	return slices.ContainsFunc(s.downloads, func(other core.DownloadTask) bool {
		return other.TaskId != task.TaskId && other.State == "downloading" && ((isPoly(task.Kind) && isPoly(other.Kind)) || (task.Kind == other.Kind && task.SourceUrl != "" && task.SourceUrl == other.SourceUrl && s.downloadTaskInCurrentWorkspace(other)))
	})
}
func (s *viewState) downloadActions(task core.DownloadTask, cancelling bool, cancelStore *cancellingDownloadsState) {
	if task.State == "downloading" || (s.pendingDestructive.kind == string(destructiveCancelDownload) && s.pendingDestructive.id == task.TaskId) {
		s.destructiveDialog(destructiveOption{kind: destructiveCancelDownload, id: task.TaskId, label: tr("common.action.cancel_download"), confirmLabel: tr("downloads.action.cancel_confirm"), prompt: tr("downloads.action.cancel_prompt"), disabled: s.busy || cancelling}, func() {
			cancelStore.set(task.TaskId, true)
			s.workDownload(func() (string, *core.ApiError) {
				_, e := s.service.CancelDownload(task.TaskId)
				mdlWhen(e != nil, func() { cancelStore.set(task.TaskId, false) })
				return l10n.TR("downloads.toast.cancel_requested"), e
			})
			s.notify()
		})
		return
	}
	switch task.State {
	case "done":
		s.renderDownloadCompletionAction(task)
	case "failed", "cancelled":
		if task.Kind != "engine_update" {
			cancelled := task.State == "cancelled"
			button(tr(pick(cancelled, "downloads.action.resume", "downloads.action.recreate"))).Disabled(s.busy || s.downloadRetryActive(task)).OnClick(func() {
				s.workDownload(func() (string, *core.ApiError) {
					_, e := s.service.RetryDownload(task.TaskId)
					return l10n.TR(pick(cancelled, "downloads.toast.resumed", "downloads.toast.recreated")), e
				})
				s.notify()
			})
		}
	default:
		return
	}
	dismissLabel := tr("downloads.action.dismiss")
	outlineIconButton(remixicon.X, dismissLabel).Label(dismissLabel + " · " + downloadDisplayName(task)).OnClick(func() { s.dismissDownloadTask(task); s.notify() })
}
func readLogTail(p string, maxBytes int64) string {
	info, err := os.Lstat(p)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 || maxBytes <= 0 {
		return ""
	}
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	offset := max(int64(0), info.Size()-maxBytes)
	buf := make([]byte, min(info.Size(), maxBytes))
	n, err := f.ReadAt(buf, offset)
	if n == 0 || (err != nil && err != io.EOF) {
		return ""
	}
	for buf = buf[:n]; offset > 0 && len(buf) > 0 && !utf8.Valid(buf[:1]) && !utf8.RuneStart(buf[0]); buf = buf[1:] {
	}
	return strings.TrimSpace(string(buf))
}
func downloadDismissSignature(task core.DownloadTask) string {
	if task.Error == nil {
		return task.State + "\x00"
	}
	return task.State + "\x00" + task.Error.Code + "\x00" + task.Error.Message
}
func (s *viewState) isDownloadDismissed(task core.DownloadTask) bool {
	return task.TaskId != "" && terminal(task.State) && len(s.dismissedDownloadIDs) > 0 && s.dismissedDownloadIDs[task.TaskId] == downloadDismissSignature(task)
}
func (s *viewState) dismissDownloadTask(task core.DownloadTask) {
	mdlWhen(task.TaskId != "" && terminal(task.State), func() { setMap(&s.dismissedDownloadIDs, task.TaskId, downloadDismissSignature(task)) })
}
func renderDownloadLogSnippet(caption, body string) {
	diagnosticLogBlock("dl-log-"+caption, caption, body, false)
}
func enrichDownloadFeedbackError(e *core.ApiError, logSnippet string) *core.ApiError {
	if trimmed := strings.TrimSpace(logSnippet); e == nil || trimmed == "" || strings.TrimSpace(stringDetail(e.Details, "log_tail")) != "" || strings.TrimSpace(stringDetail(e.Details, "output_tail")) != "" {
		return e
	}
	cp := *e
	cp.Details = maps.Clone(e.Details)
	mdlInitMap(&cp.Details)
	cp.Details["log_tail"] = strings.TrimSpace(logSnippet)
	return &cp
}
func (s *viewState) downloadErrorForTask(task core.DownloadTask) (*core.ApiError, string) {
	if task.Error == nil {
		return nil, ""
	}
	logPath := strings.TrimSpace(emptyText(task.LogPath))
	if logPath == "" {
		return task.Error, ""
	}
	enriched := enrichDownloadFeedbackError(task.Error, s.readDownloadLogSnippet(task.TaskId, logPath))
	return enriched, pick(strings.TrimSpace(stringDetail(enriched.Details, "log_tail")) == "" && strings.TrimSpace(stringDetail(enriched.Details, "output_tail")) == "", downloadLogTailKey(task.TaskId, logPath), "")
}
func (s *viewState) downloadErrorViewWithOptions(e *core.ApiError, showFailureStage, directMirror bool, pendingLogKey string) {
	if e == nil {
		return
	}
	t := design.TokensOf()
	blockers, failureStage := extractPreflightBlockers(e.Details), strings.TrimSpace(stringDetail(e.Details, "failure_stage"))
	blockerCodes, blockerLines := buildPreflightBlockerIndex(blockers)
	message, matchedKnown := resolveDownloadErrorHeadline(e, blockers, blockerCodes, failureStage, directMirror)
	dangerLines := collectDownloadErrorLines(e, message, blockerCodes, blockerLines, directMirror)
	shownLines := make(map[string]bool, len(dangerLines))
	for _, line := range dangerLines {
		prettyText(line).Style(style.TextColor(design.TokensOf().State.ForKind(design.StateDanger)))
		shownLines[line] = true
	}
	mdlWhen(showFailureStage && failureStage != "", func() {
		prettyText(trf("downloads.error.failure_stage", "stage", downloadFailureStageLabel(failureStage))).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
	})
	s.renderDownloadPreflightBlockers(blockers, shownLines)
	renderDownloadErrorSnippets(e, matchedKnown, shownLines)
	hWrapCenter(t.Space.Rel.Tight, func() { renderErrorFeedbackActionsWithLogKey(s, "", e, message, pendingLogKey) })
}
func downloadTaskMetaLine(task core.DownloadTask, indeterminate bool) string {
	if indeterminate {
		return l10n.TR(pick(task.Kind == "engine_update", "downloads.engine_update.", "downloads.engine_archive.") + pick(task.State == "downloading" || task.State == "done" || task.State == "failed" || task.State == "cancelled", task.State, "unknown"))
	}
	if task.TotalBytes != nil {
		total := *task.TotalBytes
		parts := []string{fmt.Sprintf("%s / %s (%.1f%%)", formatDownloadBytes(task.DownloadedBytes), formatDownloadBytes(total), max(0.0, progressValue(task.DownloadedBytes, task.TotalBytes)*100))}
		if task.BytesPerSecond != nil && *task.BytesPerSecond > 0 {
			parts = append(parts, formatRate(*task.BytesPerSecond))
			mdlAddIf(&parts, task.State == "downloading" && task.DownloadedBytes < total && (task.Stage == "" || task.Stage == "downloading"), trf("downloads.eta.remaining", "eta", formatDownloadETA(float64(total-task.DownloadedBytes)/(*task.BytesPerSecond))))
		} else if st := downloadStageLabel(task.Stage); task.State == "downloading" && st != "" && task.Stage != "downloading" {
			parts = append(parts, st)
		}
		return strings.Join(parts, "  ")
	}
	parts := []string{formatDownloadBytes(task.DownloadedBytes)}
	mdlWhen(task.BytesPerSecond != nil && *task.BytesPerSecond > 0, func() { parts = append(parts, formatRate(*task.BytesPerSecond)) })
	return strings.Join(appendNonEmpty(parts, downloadStageLabel(task.Stage)), "  ")
}
func (s *viewState) renderActiveEngineInstallsBanner() {
	var tasks []core.RemoteDownloadTask
	for _, task := range s.activeDownloads() {
		mdlAddIf(&tasks, !terminal(task.State) && (isEngineDownloadKind(task.Kind) || task.Kind == "engine_install"), task)
	}
	nodeID := s.activeNodeID()
	collapseReveal("models-active-engine-banner-"+nodeID, len(tasks) > 0, 0, func() {
		t, scale, names := design.TokensOf(), design.StateScale(design.StateActive), make([]string, 0, len(tasks))
		var totalBytes, doneBytes int64
		var sumPct float64
		pctCount := 0
		for _, task := range tasks {
			names = append(names, cmp.Or(strings.TrimSpace(task.Title), tr("common.engine")))
			if task.TotalBytes > 0 {
				totalBytes, doneBytes = totalBytes+task.TotalBytes, doneBytes+min(task.DownloadedBytes, task.TotalBytes)
			}
			mdlWhen(task.Percent != nil, func() { sumPct, pctCount = sumPct+max(0.0, min(100.0, *task.Percent)), pctCount+1 })
		}
		pct := pick(totalBytes > 0, int(math.Round(max(0.0, min(100.0, float64(doneBytes)*100/float64(max(int64(1), totalBytes)))))), pick(pctCount > 0, int(math.Round(sumPct/float64(max(1, pctCount)))), -1))
		msg := trf("downloads.banner.installing_"+pick(len(tasks) == 1, "engine", "engines")+pick(pct >= 0, "_pct", ""), "count", len(tasks), "names", strings.Join(names, l10n.TR("common.list_separator")), "percent", fmt.Sprintf("%d", pct))
		applyNeutralNoticeStrip(ui.Row().Key("models-active-engine-strip-"+nodeID).Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), scale, false).Children(func() {
			design.DotLoader(dots.PatternSpinner, 13, semanticAccentColor(scale), "").Style(style.NoShrink(true))
			ui.Text(msg).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(180))
			outlineButton(tr("downloads.banner.view_engines")).OnClick(func() { s.selectPage("engines"); s.notify() })
		})
	})
}

// --- Asset deletion, storage & extra model roots ---

type pendingAssetDelete struct {
	open, inspecting, preservedShared, preservedExternal, keepsModelData bool
	seq                                                                  int
	nodeID, kind, name, path, displayPath, fingerprint, scope            string
	reclaimableBytes                                                     *int64
}
type assetDeleteTarget struct {
	kind, name, path, format, family string
	sizeBytes                        *int64
}

func cloneBytesPtr(v *int64) *int64 {
	if v == nil {
		return nil
	}
	cp := *v
	return &cp
}
func compactAssetBytes(bytes int64) string {
	return pick(bytes >= 1<<40, fmt.Sprintf("%.2f TiB", float64(bytes)/(1<<40)), formatDownloadBytes(bytes))
}
func engineEligibilityBadgeMinWidth() float32 {
	return dotBadgeMinWidth(currentTheme().Rem(.86), dotBadgeChrome(design.SizeSM), tr("engine.badge.eligible"), tr("engine.badge.checking"), tr("common.unavailable"), tr("engine.badge.unknown"))
}
func (s *viewState) revealAsset(kind, name string) {
	mdlWhen(s.service != nil, func() {
		if err := revealAssetFunc(s.service, kind, name); err != nil {
			s.submissionFailed(err)
		}
	})
}
func (s *viewState) openRemoteDeleteConfirm(pending *pendingAssetDelete, nodeID, kind, name, assetPath, deletePath string, sizeBytes *int64) {
	*pending = pendingAssetDelete{open: true, seq: pending.seq + 1, nodeID: nodeID, kind: kind, name: name, path: assetPath, displayPath: cmp.Or(strings.TrimSpace(deletePath), assetPath), scope: "standard", reclaimableBytes: cloneBytesPtr(sizeBytes)}
}
func (s *viewState) openDeleteConfirm(pending *pendingAssetDelete, target assetDeleteTarget) {
	if pending.inspecting {
		return
	}
	seq, scope, initialSize := pending.seq+1, "standard", cloneBytesPtr(target.sizeBytes)
	switch {
	case target.kind == "engine" && target.family == "polystrata":
		scope, initialSize = "polystrata_engine", nil
	case target.kind == "model" && target.format == "strata_pack":
		scope = "polystrata_model"
	case target.kind == "engine" && strings.HasSuffix(target.path, "installation.json"):
		scope, initialSize = "managed_venv_engine", nil
	}
	next := pendingAssetDelete{open: true, seq: seq, kind: target.kind, name: target.name, path: target.path, scope: scope, reclaimableBytes: initialSize}
	finish := func(info core.AssetDeleteInfo, err *core.ApiError, onErr func(*core.ApiError)) {
		if err != nil {
			*pending = pendingAssetDelete{seq: seq}
			onErr(err)
			return
		}
		next.path, next.fingerprint, next.scope, next.reclaimableBytes = cmp.Or(info.TargetPath, next.path), info.Fingerprint, info.Scope, cloneBytesPtr(info.ReclaimableBytes)
		next.preservedShared, next.preservedExternal, next.keepsModelData = info.PreservedShared, info.PreservedExternal, info.KeepsModelData
		*pending = next
	}
	if s.service == nil {
		*pending = next
		return
	}
	if s.win == nil && s.updateWindow == nil {
		info, err := s.service.InspectDeleteAsset(target.kind, target.name)
		finish(info, err, s.submissionFailed)
		return
	}
	*pending = pendingAssetDelete{seq: seq, inspecting: true, kind: target.kind, name: target.name}
	originPage, svc := s.selected, s.service
	go func() {
		info, err := svc.InspectDeleteAsset(target.kind, target.name)
		s.runOnUI(func() {
			mdlWhen(pending.seq == seq && pending.inspecting, func() { finish(info, err, func(e *core.ApiError) { s.submissionFailedOnPage(originPage, e) }) })
		})
	}()
}
func assetDeleteConfirmMessage(p pendingAssetDelete) string {
	sizeClause, pathClause := "", ""
	mdlWhen(p.reclaimableBytes != nil, func() {
		sizeClause = l10n.TRf("models.delete.clause.size", "size", compactAssetBytes(*p.reclaimableBytes))
	})
	mdlWhen(cmp.Or(p.displayPath, p.path) != "", func() { pathClause = l10n.TRf("models.delete.clause.path", "path", cmp.Or(p.displayPath, p.path)) })
	switch p.scope {
	case "managed_venv_engine":
		return l10n.TRf("models.delete.confirm.managed_venv_engine", "name", p.name, "pathClause", pathClause, "sizeClause", sizeClause)
	case "polystrata_engine":
		return strings.Join(nonEmptyStrings(l10n.TRf("models.delete.confirm.polystrata_engine", "name", p.name, "pathClause", pathClause, "sizeClause", sizeClause), pick(p.keepsModelData, l10n.TR("models.delete.note.keeps_model_data"), "")), " ")
	case "polystrata_model", "polystrata_model_config_only":
		return strings.Join(nonEmptyStrings(l10n.TRf("models.delete.confirm."+p.scope, "name", p.name, "sizeClause", sizeClause), pick(p.preservedShared, l10n.TR("models.delete.note.preserved_shared"), ""), pick(p.preservedExternal, l10n.TR(pick(p.scope == "polystrata_model_config_only", "models.delete.note.preserved_external", "models.delete.note.preserved_external_managed")), "")), " ")
	default:
		return l10n.TRf(pick(p.reclaimableBytes != nil, "models.delete.confirm.standard_sized", "models.delete.confirm.standard"), "name", p.name, "pathClause", pathClause, "sizeClause", sizeClause)
	}
}
func (s *viewState) assetDeleteDialog(pending *pendingAssetDelete) {
	title := tr("models.delete.dialog_title")
	confirmAlertDialog(&pending.open, title, title, assetDeleteConfirmMessage(*pending), tr("models.delete.confirm_button"), "", true,
		func() {
			p := *pending
			*pending = pendingAssetDelete{seq: p.seq}
			if p.nodeID != "" && p.nodeID != core.LocalNodeID {
				if node, ok := s.findNode(p.nodeID); ok {
					s.deleteRemoteAsset(node, p.path, p.kind, p.name)
				}
				s.notify()
				return
			}
			if s.service != nil {
				execDelete := pick(p.path != "", func() *core.ApiError {
					return s.service.DeleteManagedAssetVerified(p.kind, p.name, p.path, p.fingerprint)
				}, func() *core.ApiError { return s.service.DeleteManagedAsset(p.kind, p.name) })
				toast := l10n.TRf("models.asset.toast.deleted", "name", p.name)
				if s.win != nil {
					s.workAs("delete-asset-"+p.kind+"-"+p.name, func() (string, *core.ApiError) { err := execDelete(); return pick(err != nil, "", toast), err })
				} else if err := execDelete(); err != nil {
					s.submissionFailed(err)
				} else {
					s.settings, s.registry, s.checks = s.service.Settings(), s.service.Registry(), s.service.EngineChecks()
					mdlWhen(p.kind == "model" && s.model == p.name, func() { s.model = "" })
					mdlWhen(p.kind == "engine" && s.engine == p.name, func() { s.engine, s.model = "", "" })
					s.enqueueStatusToast(toast)
				}
			}
			s.notify()
		},
		func() { *pending = pendingAssetDelete{seq: pending.seq}; s.notify() },
	)
	mdlWhen(!pending.open && !pending.inspecting, func() { *pending = pendingAssetDelete{seq: pending.seq} })
}
func sameModelRoot(a, b string) bool {
	ca, cb := filepath.Clean(strings.TrimSpace(a)), filepath.Clean(strings.TrimSpace(b))
	if ca == cb {
		return true
	}
	ea, errA := filepath.EvalSymlinks(ca)
	eb, errB := filepath.EvalSymlinks(cb)
	return errA == nil && errB == nil && ea == eb
}
func (s *viewState) mutateExtraModelsRoot(dir string, remove bool) {
	if dir = strings.TrimSpace(dir); dir == "" || s.service == nil {
		return
	}
	applyRoots := pick(remove, func() {
		s.registry.ModelRoots = slices.DeleteFunc(s.registry.ModelRoots, func(r string) bool { return sameModelRoot(r, dir) })
	}, func() {
		mdlAddIf(&s.registry.ModelRoots, !slices.ContainsFunc(s.registry.ModelRoots, func(r string) bool { return sameModelRoot(r, dir) }), dir)
	})
	action, toast, call := pick(remove, "remove-models-root", "add-models-root"), l10n.TRf(pick(remove, "models.roots.toast.removed", "models.roots.toast.added"), "dir", dir), pick(remove, s.service.RemoveExtraModelsRoot, s.service.AddExtraModelsRoot)
	if s.win != nil || s.updateWindow != nil {
		s.workAs(action, func() (string, *core.ApiError) {
			v, err := call(dir)
			if err != nil {
				return "", err
			}
			s.updateViewIfActive(func() { s.settings = v; applyRoots() })
			return toast, nil
		})
		return
	}
	if v, err := call(dir); err != nil {
		s.submissionFailed(err)
	} else {
		s.settings = v
		applyRoots()
		s.enqueueStatusToast(toast)
	}
}
func (s *viewState) addExtraModelsRoot(dir string) { s.mutateExtraModelsRoot(dir, false) }
func (s *viewState) pickExtraModelsRoot(defaultPath string) {
	open := s.openDialog
	if open == nil {
		if s.win == nil {
			return
		}
		open = mygo.Dialog.Open
	}
	opts := mygo.OpenDialogOptions{Parent: s.win, Title: l10n.TR("browse.title.models"), DefaultPath: defaultPath, Directory: true, CreateDirectories: true}
	apply := func(paths []string, err error) {
		if err != nil {
			s.enqueueErrorToast(browseFailureText())
		} else if len(paths) > 0 && strings.TrimSpace(paths[0]) != "" {
			s.addExtraModelsRoot(paths[0])
		}
	}
	if s.win == nil && s.updateWindow == nil {
		apply(open(opts))
		return
	}
	go func() { paths, err := open(opts); s.updateViewIfActive(func() { apply(paths, err) }) }()
}
func (s *viewState) modelStorageAndRootsView() {
	t, primaryRoot := design.TokensOf(), emptyText(s.settings.Effective.ModelsRoot)
	extraRoots := slices.DeleteFunc(slices.Clone(s.registry.ModelRoots), func(d string) bool { return strings.TrimSpace(primaryRoot) != "" && sameModelRoot(d, primaryRoot) })
	free := "—"
	mdlWhen(s.registry.DiskFreeBytes != nil, func() { free = compactAssetBytes(*s.registry.DiskFreeBytes) })
	vStack(t.Space.Rel.Tight, func() {
		hCenter(t.Space.Rel.Atomic, func() {
			mdlIcon(remixicon.HardDrive, 14, t.Color.FgSecondary)
			captionNum(l10n.TRf("models.storage.summary", "used", compactAssetBytes(s.registry.TotalModelBytes), "free", free))
		})
		collapseReveal("model-extra-roots-row", len(extraRoots) > 0, 0, func() {
			hWrap(t.Space.Rel.Atomic, func() {
				for _, dir := range extraRoots {
					d := dir
					ui.Row().Key("extra-model-root-"+d).Style(style.MaxWidth(style.Percent(100)), style.MinWidth(0), style.MinHeight(26), style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic), style.Radius(t.Radius.Full), style.Background(t.Color.Sunken), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle)).Children(func() {
						mdlIcon(remixicon.Folder, 12, t.Color.FgSecondary)
						mdlIfTip(ui.Text(d).Style(style.FontSize(t.Type.ShellLabel), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle(), d, t.Type.ShellLabel)
						rmBtn := mdlCenter(18, 18, style.Radius(t.Radius.Full)).Key("remove-extra-root-" + d).Group().Role(ui.RoleButton).Focusable().Label(trf("models.roots.remove_label", "dir", d)).Disabled(s.busy)
						mdlTipVis(applyHoverPressBg(rmBtn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false).Children(func() {
							design.Icon(remixicon.X).Style(style.Width(11), style.Height(11), style.TextColor(t.Color.FgTertiary), style.GroupHover(style.TextColor(t.Color.FgPrimary)), style.GroupPressed(style.TextColor(t.Color.FgPrimary)))
						}), tr("models.roots.remove")).OnClick(func() { s.mutateExtraModelsRoot(d, true); s.notify() })
					})
				}
			}).Key("model-extra-roots-chips").Style(sizeHeightTransition())
		})
		var suggestions []core.SuggestedModelDir
		mdlWhen(s.service != nil, func() { suggestions = core.SuggestLocalModelDirs(s.registry.ModelRoots) })
		collapseReveal("model-suggested-dirs-row", len(suggestions) > 0, 0, func() {
			hWrap(t.Space.Rel.Tight, func() {
				secondaryCaption(tr("models.roots.suggested"))
				for _, dir := range suggestions {
					d := dir
					mdlTip(sizedButton(design.ButtonOutline, design.SizeSM, "+ "+d.Label).Label(trf("models.roots.add_suggested_label", "label", d.Label)).Description(d.Path).Disabled(s.busy), d.Path).OnClick(func() { s.addExtraModelsRoot(d.Path); s.notify() })
				}
			}).Key("model-suggested-dirs-chips").Style(sizeHeightTransition())
		})
	})
}

// --- Standalone serving state, MLX repair & dialogs/drawer ---

type standaloneAttempt struct {
	engine  string
	context int64
}
type standaloneRepairTarget struct{ nodeID, model, engine string }
type standaloneServeState struct {
	drawerOpen, switchConfirm, switchPrefill, benchmarkConfirm     bool
	modelName, engineName, contextPreset, customContext, lastModel string
	preparing                                                      map[string]bool
	preparingByNode                                                map[string]map[string]bool
	preparingNode, switchModel                                     string
	lastParams                                                     map[string]standaloneAttempt
	lastErrors                                                     map[string]*core.ApiError
	lastErrorTargets                                               map[string]standaloneRepairTarget
	bannerRepairTarget                                             standaloneRepairTarget
	dismissedSvcErrors                                             map[string]string
	switchAction, benchmarkAction                                  func()
}

func mdlCanonNode(id string) string { return cmp.Or(strings.TrimSpace(id), core.LocalNodeID) }
func mdlStandaloneActive(st string) bool {
	return st == "preparing" || st == "starting" || st == "running" || st == "stopping"
}
func (st *standaloneServeState) isPreparing(m string) bool { return m != "" && st.preparing[m] }
func (st *standaloneServeState) syncPreparingView(nodeID string) {
	st.preparingNode = mdlCanonNode(nodeID)
	st.preparing = pick(len(st.preparingByNode[st.preparingNode]) > 0, maps.Clone(st.preparingByNode[st.preparingNode]), (map[string]bool)(nil))
}
func (st *standaloneServeState) isPreparingForNode(nodeID, model string) bool {
	if model == "" {
		return false
	}
	if nodeID = mdlCanonNode(nodeID); st.preparingByNode[nodeID] != nil {
		return st.preparingByNode[nodeID][model]
	}
	return nodeID == mdlCanonNode(st.preparingNode) && st.preparing[model]
}
func (st *standaloneServeState) setPreparingForNode(nodeID, model string, active bool, activeNodeID string) {
	if model == "" {
		return
	}
	nodeID, activeNode := mdlCanonNode(nodeID), mdlCanonNode(activeNodeID)
	mdlWhen(nodeID == activeNode && mdlCanonNode(st.preparingNode) != activeNode, func() { st.syncPreparingView(activeNode) })
	if active {
		setNestedMap(&st.preparingByNode, nodeID, model, true)
		mdlWhen(nodeID == activeNode, func() { setMap(&st.preparing, model, true); delete(st.dismissedSvcErrors, model) })
		return
	}
	delete(st.preparingByNode[nodeID], model)
	mdlWhen(len(st.preparingByNode[nodeID]) == 0, func() { delete(st.preparingByNode, nodeID) })
	mdlWhen(nodeID == activeNode, func() { delete(st.preparing, model) })
}
func (st *standaloneServeState) clearPreparingForNode(nodeID, activeNodeID string) {
	nodeID = mdlCanonNode(nodeID)
	delete(st.preparingByNode, nodeID)
	mdlWhen(nodeID == mdlCanonNode(activeNodeID), func() { st.preparingNode, st.preparing = nodeID, nil })
}
func (st *standaloneServeState) setPreparing(model string, active bool) {
	n := mdlCanonNode(st.preparingNode)
	st.setPreparingForNode(n, model, active, n)
}
func (st *standaloneServeState) setLastErrorForTarget(model, nodeID, engine string, err *core.ApiError) {
	if model == "" {
		return
	}
	if err == nil {
		delete(st.lastErrors, model)
		delete(st.lastErrorTargets, model)
		return
	}
	setMap(&st.lastErrors, model, err)
	setMap(&st.lastErrorTargets, model, standaloneRepairTarget{mdlCanonNode(nodeID), model, strings.TrimSpace(engine)})
}
func (st *standaloneServeState) setLastError(model string, err *core.ApiError) {
	st.setLastErrorForTarget(model, core.LocalNodeID, st.lastParams[model].engine, err)
}
func (st *standaloneServeState) resetNodeScopedState() {
	st.lastModel, st.lastParams, st.lastErrors, st.lastErrorTargets, st.bannerRepairTarget, st.dismissedSvcErrors = "", nil, nil, nil, standaloneRepairTarget{}, nil
}
func engineOriginLabel(origin string) string {
	return l10n.TR(pick(origin == core.EngineOriginStandalone, "engine.origin.standalone", pick(origin == core.EngineOriginContextSpeed, "common.context_speed", "workspace.benchmark")))
}
func (s *viewState) checkedStandaloneEngines(engines []core.EngineAsset) (ready, pending []core.EngineAsset) {
	for _, eng := range engines {
		if eng = s.engineAssetForCompat(eng); eng.Name != "" && s.isStandaloneEngineUsable(eng) {
			ready = append(ready, eng)
		} else {
			mdlAddIf(&pending, s.eligibility(eng.Name).State != core.EngineCheckIneligible, eng)
		}
	}
	return ready, pending
}
func (s *viewState) modelEngineEvidence(model core.ModelAsset) core.ModelEvidenceSummary {
	if ev, ok := s.modelEvidenceFor(model.Name); !s.remoteView() && ok {
		return ev.AtContext(s.recommendedStandaloneContext(model))
	}
	return core.ModelEvidenceSummary{}
}
func (s *viewState) standaloneEngineOptions(model core.ModelAsset) []design.NativeSelectOption[string] {
	return s.standaloneEngineOptionsFor(model, s.modelEngineEvidence(model))
}
func (s *viewState) standaloneEngineOptionsFor(model core.ModelAsset, evidence core.ModelEvidenceSummary) []design.NativeSelectOption[string] {
	ready, _ := s.checkedStandaloneEngines(s.activeRegistry().Engines)
	ranked := core.RankedModelEngines(model, ready, evidence)
	opts := make([]design.NativeSelectOption[string], len(ranked))
	for i, eng := range ranked {
		opts[i] = design.NativeSelectOption[string]{Value: eng.Name, Label: computeBackendChoiceLabel(eng.Name, s.engineComputeBackend(eng))}
	}
	return opts
}
func firstStandaloneEngine(options []design.NativeSelectOption[string]) string {
	if len(options) == 0 {
		return ""
	}
	return options[0].Value
}
func snapshotInt64(raw any) (int64, bool) {
	switch v := raw.(type) {
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n, true
		}
		f, err := v.Float64()
		return int64(f), err == nil
	case float64:
		return int64(v), true
	case int64:
		return v, true
	}
	return 0, false
}
func (s *viewState) recommendedStandaloneContext(model core.ModelAsset) int64 {
	var rec int64
	if snap, err := parseDeviceSnapshot(s.activeDevice().Snapshot); model.Path != "" && err == nil && snap != nil {
		if sel, ok := snap.object("recommendation")["selected"].(map[string]any); ok {
			if selPath, _ := sel["model_path"].(string); selPath != "" && cleanMatchPath(selPath) == cleanMatchPath(model.Path) {
				if v, ok := snapshotInt64(sel["context_size"]); ok && v > 0 {
					rec = v
				}
			}
		}
	}
	rec = cmp.Or(rec, int64(8192))
	mdlWhen(mdlPosInt64(model.ContextLength) > 0, func() { rec = min(rec, *model.ContextLength) })
	return rec
}
func standaloneContextOptions(model core.ModelAsset) []design.NativeSelectOption[string] {
	var opts []design.NativeSelectOption[string]
	cl := mdlPosInt64(model.ContextLength)
	for _, v := range standaloneContextPresets {
		mdlAddIf(&opts, cl == 0 || v <= cl, design.NativeSelectOption[string]{Value: strconv.FormatInt(v, 10), Label: formatContextTokens(v)})
	}
	return append(opts, design.NativeSelectOption[string]{Value: standaloneCustomContext, Label: l10n.TR("common.custom")})
}
func (s *viewState) standaloneMemoryShortfall(model core.ModelAsset) string {
	if mem := mdlPosInt64(model.EffectiveMemoryBytes()); mem > 0 {
		if snap, err := parseDeviceSnapshot(s.activeDevice().Snapshot); err == nil && snap != nil {
			if avail, ok := snapshotInt64(snap.object("hardware")["memory_available_bytes"]); ok && avail > 0 && mem > avail {
				return l10n.TRf("models.serve.drawer.insufficient_memory", "avail", fmt.Sprintf("%.1f GiB", float64(avail)/(1<<30)), "size", fmt.Sprintf("%.1f GiB", float64(mem)/(1<<30)))
			}
		}
	}
	return ""
}
func (s *viewState) findModelAsset(name string) (core.ModelAsset, bool) {
	if idx := slices.IndexFunc(s.activeRegistry().Models, func(m core.ModelAsset) bool { return m.Name == name }); idx >= 0 {
		return s.activeRegistry().Models[idx], true
	}
	return core.ModelAsset{}, false
}
func standaloneServiceMatchesModel(st core.EngineState, m core.ModelAsset) bool {
	return st.Origin == core.EngineOriginStandalone && ((m.Name != "" && st.ModelName == m.Name) ||
		(m.Name != "" && st.EngineName != "" && st.ServiceID != "" && st.ServiceID == core.ServiceIDFor(m.Name, st.EngineName)) ||
		(m.Path != "" && st.Model != "" && cleanMatchPath(st.Model) == cleanMatchPath(m.Path)) || (m.Name != "" && st.Model == m.Name))
}
func standaloneSvcErrorSig(svc core.EngineState) string {
	var errCode, errMsg, errDetail string
	mdlWhen(svc.Error != nil, func() {
		errCode, errMsg, errDetail = svc.Error.Code, svc.Error.Message, stringDetail(svc.Error.Details, "detail")+"|"+stringDetail(svc.Error.Details, "log_tail")
	})
	return strings.Join([]string{svc.ServiceID, svc.StartedAt, strconv.FormatInt(svc.StartTicks, 10), strconv.FormatInt(svc.Pid, 10), svc.LogPath, errCode, errMsg, errDetail}, "|")
}
func (s *viewState) standaloneRowState(m core.ModelAsset) (state string, svc core.EngineState, endpoint, logPath string, canWebUI bool) {
	if s.standalone.isPreparing(m.Name) {
		return "preparing", core.EngineState{}, "", "", false
	}
	for _, st := range s.effectiveManagedServices() {
		if standaloneServiceMatchesModel(st, m) && (st.State == "starting" || st.State == "running" || st.State == "stopping") {
			ep, _ := serviceEndpointDisplay(st)
			_, ok, _ := serviceWebUIInfo(st)
			return st.State, st, ep, st.LogPath, ok
		}
	}
	if standaloneServiceMatchesModel(s.engineState, m) && s.engineState.State == "failed" && !(m.Name != "" && s.standalone.dismissedSvcErrors[m.Name] == standaloneSvcErrorSig(s.engineState)) {
		return "failed", s.engineState, "", s.engineState.LogPath, false
	}
	return pick(s.standalone.lastErrors[m.Name] != nil, "failed", ""), core.EngineState{}, "", "", false
}
func (s *viewState) standaloneStartBlockReason() string {
	switch {
	case s.environmentMissing():
		return l10n.TR(pick(s.ready.CLI.Status == "outdated" && s.ready.Workspace.Initialized && s.ready.Results.Exists && s.ready.Models.Exists, "models.serve.blocked.cli_outdated", "models.serve.blocked.env_missing"))
	case s.busy:
		return l10n.TR("models.action.blocked.busy")
	case s.roundWorkActive():
		return l10n.TR("models.serve.blocked.run_active")
	case s.engineState.State == "orphaned" || s.hasOrphanService(""):
		return l10n.TR("models.serve.blocked.orphaned")
	case !s.serveSupported && !s.serveProbing:
		return l10n.TR("models.serve.blocked.cli_outdated")
	default:
		return ""
	}
}
func (s *viewState) openStandaloneDrawer(model core.ModelAsset, prefillLast bool) {
	s.verifyTaskEngines()
	s.refreshDrawerMemorySnapshot()
	options, rec, cl := s.standaloneEngineOptions(model), s.recommendedStandaloneContext(model), mdlPosInt64(model.ContextLength)
	attempt, hasAttempt := s.standalone.lastParams[model.Name]
	mdlWhen(prefillLast && hasAttempt && attempt.context > 0 && (cl == 0 || attempt.context <= cl), func() { rec = attempt.context })
	preset := pick(slices.Contains(standaloneContextPresets, rec) && (cl == 0 || rec <= cl), strconv.FormatInt(rec, 10), standaloneCustomContext)
	selectedEngine := pick(prefillLast && hasAttempt && attempt.engine != "" && hasSelectOption(options, attempt.engine), attempt.engine, s.selectedModelEngine(model, options))
	s.standalone.drawerOpen, s.standalone.modelName, s.standalone.engineName, s.standalone.contextPreset, s.standalone.customContext = true, model.Name, selectedEngine, preset, strconv.FormatInt(rec, 10)
}
func (s *viewState) headerStandaloneModel() (core.ModelAsset, bool) {
	if s.engineState.Model != "" {
		want := cleanMatchPath(s.engineState.Model)
		if idx := slices.IndexFunc(s.registry.Models, func(m core.ModelAsset) bool { return m.Available && m.Path != "" && cleanMatchPath(m.Path) == want }); idx >= 0 {
			return s.registry.Models[idx], true
		}
	}
	if m, ok := s.findModelAsset(s.standalone.lastModel); ok && m.Available {
		return m, true
	}
	return core.ModelAsset{}, false
}
func (s *viewState) openStandaloneFromHeader(prefillLast bool) {
	target, hasTarget := s.headerStandaloneModel()
	openNow := func() {
		s.selectPageNow("models")
		mdlWhen(hasTarget, func() { s.requestStandaloneStart(target, prefillLast) })
	}
	mdlWhen(!s.guardLeaveSettings("models", openNow), openNow)
}
func (s *viewState) requestStandaloneStart(model core.ModelAsset, prefillLast bool) {
	if s.standaloneStartBlockReason() != "" || s.serveProbing || s.standalone.isPreparing(model.Name) {
		return
	}
	if rowState, _, _, _, _ := s.standaloneRowState(model); !mdlStandaloneActive(rowState) {
		s.openStandaloneDrawer(model, prefillLast)
	}
}
func (s *viewState) stopStandaloneService() {
	if s.service == nil {
		return
	}
	s.workWithRefresh(refreshCore, func() (string, *core.ApiError) {
		state, apiErr := s.service.StopEngine()
		mdlWhen(apiErr == nil, func() { s.updateViewIfActive(func() { s.engineState = state }) })
		return "", apiErr
	})
}
func (s *viewState) stopActiveServiceThen(after func()) {
	if s.service == nil || s.stoppingForHandoff {
		return
	}
	originPage := s.selected
	s.stoppingForHandoff = true
	go func() {
		parentCtx := pick(s.ctx != nil, s.ctx, context.Background())
		stopCtx, cancel := context.WithTimeout(parentCtx, 15*time.Second)
		defer cancel()
		apiErr := s.service.StopActiveServicesAndWait(stopCtx)
		s.runOnUI(func() {
			s.stoppingForHandoff = false
			if parentCtx.Err() != nil {
				return
			}
			if apiErr != nil {
				s.failure, s.failurePage = apiErr, originPage
				return
			}
			s.managedServices, s.engineState = s.service.ManagedServices(), s.service.Engine()
			mdlWhen(after != nil, after)
		})
	}()
}

// --- MLX component repair (local + remote) ---

func (s *viewState) isMLXLMRepairable(remote bool, eng core.EngineAsset) bool {
	if !strings.EqualFold(strings.TrimSpace(eng.Family), "mlx-lm") {
		return false
	}
	if remote {
		return eng.InstallMode == "managed_venv" && eng.Deletable
	}
	fallback := eng.InstallMode == "managed_venv" || eng.Managed || eng.Deletable || eng.Kind == "local_installation"
	p := strings.TrimSpace(eng.Path)
	if p == "" {
		return fallback
	}
	slash := filepath.ToSlash(strings.ToLower(p))
	if strings.HasPrefix(slash, "/opt/homebrew/") || strings.Contains(slash, "/homebrew/cellar/") {
		return false
	}
	if s.service != nil && s.service.BoundPaths() != nil && slices.ContainsFunc(s.service.BoundPaths().ReadOnlyEngines, func(ro string) bool {
		rel, err := filepath.Rel(filepath.Clean(ro), filepath.Clean(p))
		return ro != "" && err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}) {
		return false
	}
	if _, err := os.Stat(p); err != nil {
		return fallback
	}
	exe := p
	if strings.EqualFold(filepath.Ext(exe), ".json") {
		var decl struct {
			Executable string `json:"executable"`
		}
		if raw, err := os.ReadFile(exe); err != nil || json.Unmarshal(raw, &decl) != nil || strings.TrimSpace(decl.Executable) == "" {
			return false
		}
		exe = strings.TrimSpace(decl.Executable)
		mdlWhen(!filepath.IsAbs(exe), func() { exe = filepath.Join(filepath.Dir(p), exe) })
	}
	venvRoot := engines.VenvRootFromExecutable(exe)
	if base := strings.ToLower(filepath.Base(filepath.Dir(exe))); venvRoot == "" && (base == "bin" || base == "scripts") {
		venvRoot = filepath.Dir(filepath.Dir(exe))
	}
	cands := pick(runtime.GOOS == "windows", []string{filepath.Join(venvRoot, "Scripts", "python.exe"), filepath.Join(venvRoot, "python.exe")}, []string{filepath.Join(venvRoot, "bin", "python"), filepath.Join(venvRoot, "bin", "python3")})
	return venvRoot != "" && (strings.HasPrefix(strings.ToLower(filepath.Base(exe)), "python") || slices.ContainsFunc(cands, func(c string) bool { info, err := os.Stat(c); return err == nil && !info.IsDir() }))
}
func (s *viewState) startMLXComponentRepair(target standaloneRepairTarget, eng core.EngineAsset, errCode string) {
	if target.nodeID != strings.TrimSpace(s.activeNodeID()) {
		return
	}
	mdlWhen(s.standalone.bannerRepairTarget == target, func() { s.failure, s.failurePage, s.standalone.bannerRepairTarget = nil, "", standaloneRepairTarget{} })
	if target.model != "" {
		s.standalone.setLastError(target.model, nil)
		if m, ok := s.findModelAsset(target.model); ok {
			if _, svc, _, _, _ := s.standaloneRowState(m); svc.State == "failed" {
				setMap(&s.standalone.dismissedSvcErrors, target.model, standaloneSvcErrorSig(svc))
			}
		}
	}
	needsVLM := errCode == "mlx_vlm_required" || core.EngineNeedsMLXVLMRepair(eng)
	if target.nodeID != core.LocalNodeID {
		if node := s.activeNode(); node.Record.NodeID == target.nodeID {
			if !needsVLM {
				s.startRemoteEngineUpdateByName(node, eng.Name)
			} else if req, err := s.buildRemoteMLXVLMRepairRequest(node, eng); err != nil {
				s.submissionFailed(err)
			} else {
				s.requestNodeDownloadWithTarget(node, req, eng.Name, nil)
			}
		}
		return
	}
	s.workDownload(func() (string, *core.ApiError) {
		var err *core.ApiError
		switch {
		case needsVLM:
			_, err = s.callRepairMLXVLM(eng.Name)
		case s.service != nil:
			_, err = s.service.RepairMLXTiktoken(eng.Name)
		case s.engineUpdateRunFn != nil:
			_, err = s.engineUpdateRunFn(eng.Name)
		default:
			err = core.Err("internal_error")
		}
		return pick(err != nil, "", l10n.TRf("models.engine.toast.repair_started", "name", eng.Name)), err
	})
}
func (s *viewState) renderMLXRepairAction(modelName string, e *core.ApiError, cardStyle bool) {
	if e == nil || (e.Code != "mlx_vlm_required" && e.Code != "tiktoken_required") {
		return
	}
	target := s.standalone.bannerRepairTarget
	if m := strings.TrimSpace(modelName); m != "" {
		var ok bool
		if target, ok = s.standalone.lastErrorTargets[m]; !ok {
			return
		}
	}
	activeNodeID := strings.TrimSpace(s.activeNodeID())
	if target.nodeID == "" || target.nodeID != activeNodeID || target.engine == "" {
		return
	}
	remote := activeNodeID != core.LocalNodeID
	idx := slices.IndexFunc(s.activeRegistry().Engines, func(eng core.EngineAsset) bool {
		if eng.Name != target.engine || !s.isMLXLMRepairable(remote, eng) {
			return false
		}
		if remote && e.Code == "tiktoken_required" && !core.EngineNeedsMLXVLMRepair(eng) {
			upd, ok := s.activeEngineUpdateMap()[eng.Name]
			return ok && upd.CanOneClickUpdate()
		}
		return true
	})
	if idx < 0 {
		return
	}
	eng := s.activeRegistry().Engines[idx]
	upd, hasUpd := s.activeEngineUpdateMap()[eng.Name]
	active := (hasUpd && s.activeEngineUpdateTaskActive(eng, upd)) || (!s.remoteView() && slices.ContainsFunc(s.downloads, func(d core.DownloadTask) bool {
		return !terminal(d.State) && d.Kind == "engine_update" && d.OutName == eng.Name
	}))
	label := tr(pick(active, "models.engine.action.repairing", "models.engine.action.repair_mlx"))
	btn := pick(cardStyle, func() ui.Element {
		return outlineButton(label).Style(style.NoShrink(true)).Label(label + " · " + eng.Name)
	}, func() ui.Element { return primaryButton(label) })()
	btn.Disabled(s.busy || active || !s.activeNodeOnline()).OnClick(func() { s.startMLXComponentRepair(target, eng, e.Code); s.notify() })
}
func (s *viewState) mlxRepairErrorBannerAction(e *core.ApiError) {
	s.renderMLXRepairAction("", e, false)
}

// --- Standalone drawer, dialogs, badges & subrows ---

func (s *viewState) standaloneDrawer() {
	drawer(&s.standalone.drawerOpen, drawerOptions{Title: tr("common.action.start_model_service")}, func(_ ui.Element) {
		model, ok := s.findModelAsset(s.standalone.modelName)
		if !ok {
			s.standalone.drawerOpen = false
			return
		}
		s.verifyTaskEngines()
		engineOptions, cl := s.standaloneEngineOptions(model), mdlPosInt64(model.ContextLength)
		mdlWhen(len(engineOptions) > 0 && !hasSelectOption(engineOptions, s.standalone.engineName), func() { s.standalone.engineName = firstStandaloneEngine(engineOptions) })
		customCtxSig := bindSignal(&s.standalone.customContext, false)
		compute := func() (int64, string, core.ServiceMemoryBudget, serviceMemoryBarOptions, string, bool) {
			s.standalone.customContext = customCtxSig.Get()
			ctxVal, err := strconv.ParseInt(pick(s.standalone.contextPreset == standaloneCustomContext, strings.TrimSpace(s.standalone.customContext), s.standalone.contextPreset), 10, 64)
			ctxErr := ""
			if err != nil || ctxVal <= 0 || (cl > 0 && ctxVal > cl) {
				ctxVal, ctxErr = 0, pick(cl > 0, l10n.TRf("models.serve.drawer.context_invalid", "limit", strconv.FormatInt(cl, 10)), l10n.TR("models.serve.drawer.context_invalid_nolimit"))
			}
			budget, weightsGB, _ := s.estimateLocalMemoryBudgetWithFactor(model.Name, s.standalone.engineName, pick(ctxVal > 0, ctxVal, int64(8192)), nil, 1.0)
			memBarOpts := serviceMemoryBarOptions{CanLowerContext: engineSupportsContextTuning(s.serviceParamsEngineFamily(s.standalone.engineName)) && weightsGB <= budget.RemainingGB+1e-6, OnRefresh: s.drawerMemoryRefreshAction()}
			memErr := pick(budget.Known, "", s.standaloneMemoryShortfall(model))
			return ctxVal, ctxErr, budget, memBarOpts, memErr, len(engineOptions) > 0 && s.standalone.engineName != "" && ctxErr == "" && (!budget.Known || budget.Enough) && memErr == "" && !s.busy && !s.standalone.isPreparing(model.Name)
		}
		revealDyn := func(key string, show func() bool, body func()) {
			ui.DynamicOn(show, func(vis bool) { collapseReveal(key, vis, 0, func() { ui.Dynamic(body) }) })
		}
		revealNotice := func(key string, msgFn func() string) {
			revealDyn(key, func() bool { return msgFn() != "" }, func() {
				if msg := msgFn(); msg != "" {
					noticeBanner(noticeBannerOptions{Key: key + "-notice", Kind: design.StateWarning, Size: bannerCompact, Message: msg, NoTransition: true})
				}
			})
		}
		drawerScrollScaffold("standalone-drawer-scroll", func() {
			keyValueRowWithIcon(tr("common.model"), modelLabel(model), false, func() { renderBrandModelIcon(modelLabel(model)+" "+s.modelIconHint(model.Name), 15) })
			ui.Column().Key("standalone-drawer-engine-slot").Style(style.Width(style.Fill), style.MinHeight(62), sizeHeightTransition()).Children(func() {
				if len(engineOptions) > 0 {
					s.engineSelectField("standalone-drawer-engine-select", tr("common.engine"), "", &s.standalone.engineName, engineOptions)
				} else if s.checks.Checking > 0 {
					ui.Text(trf("dashboard.candidate.verifying_engines", "count", s.checks.Checking)).Style(style.FontFeatures("tnum"), style.TextColor(style.Palette.TextMuted))
				} else if !s.engineVerifyPending {
					compactNotice(design.StateWarning, tr("models.serve.drawer.no_engine"))
				}
			})
			selectFieldStableHint(tr("common.context_length"), pick(cl > 0, trf("models.serve.drawer.context_limit", "limit", strconv.FormatInt(cl, 10)), ""), &s.standalone.contextPreset, standaloneContextOptions(model))
			collapseReveal("standalone-drawer-custom-ctx", s.standalone.contextPreset == standaloneCustomContext, 0, func() { field(tr("models.serve.drawer.context_custom_label"), &s.standalone.customContext) })
			revealNotice("standalone-drawer-ctx-err", func() string { _, ctxErr, _, _, _, _ := compute(); return ctxErr })
			revealDyn("standalone-drawer-mem-budget", func() bool { _, _, b, _, _, _ := compute(); return b.Known }, func() {
				_, _, b, opts, _, _ := compute()
				mdlFillCol(0, func() { s.serviceMemoryBudgetBarWithOptions(b, opts) })
			})
			revealNotice("standalone-drawer-mem-err", func() string { _, _, b, _, memErr, _ := compute(); return pick(!b.Known, memErr, "") })
		}, func() {
			button(tr("common.cancel")).OnClick(func() { s.standalone.drawerOpen = false; s.notify() })
			ui.Dynamic(func() {
				ctxVal, _, _, _, _, canStart := compute()
				primaryButton(tr("common.action.start_model")).Disabled(!canStart).OnClick(func() {
					s.launchStandaloneRequest(core.StandaloneStartRequest{Model: model.Name, Engine: s.standalone.engineName, ContextSize: ctxVal})
					s.notify()
				})
			})
		})
	})
}
func (s *viewState) standaloneDialogs() {
	switchTitle := tr("models.serve.switch.title")
	clearSwitch := func() {
		s.standalone.switchConfirm, s.standalone.switchModel, s.standalone.switchPrefill, s.standalone.switchAction = false, "", false, nil
	}
	confirmAlertDialog(&s.standalone.switchConfirm, switchTitle, switchTitle, trf("models.serve.switch.message", "model", s.standalone.switchModel), tr("models.serve.action.switch_confirm"), "", false,
		func() {
			targetName, prefill, action := s.standalone.switchModel, s.standalone.switchPrefill, s.standalone.switchAction
			clearSwitch()
			mdlWhen(action == nil, func() {
				action = func() {
					if target, ok := s.findModelAsset(targetName); ok {
						s.openStandaloneDrawer(target, prefill)
					}
				}
			})
			s.stopActiveServiceThen(action)
			s.notify()
		},
		func() { clearSwitch(); s.notify() },
	)
	activeCount := len(s.activeStandaloneServices())
	multi := activeCount > 1
	handoffTitle := tr(pick(multi, "models.serve.handoff.multi_title", "models.serve.handoff.title"))
	confirmAlertDialog(&s.standalone.benchmarkConfirm, handoffTitle, handoffTitle, pick(multi, trf("models.serve.handoff.multi_message", "count", strconv.Itoa(activeCount)), tr("models.serve.handoff.message")), tr(pick(multi, "models.serve.handoff.multi_confirm", "models.serve.handoff.confirm")), "", false,
		func() {
			next := s.standalone.benchmarkAction
			s.standalone.benchmarkConfirm, s.standalone.benchmarkAction = false, nil
			s.stopActiveServiceThen(next)
			s.notify()
		},
		func() { s.standalone.benchmarkConfirm, s.standalone.benchmarkAction = false, nil; s.notify() },
	)
}

type modelStandaloneSubrow struct {
	rowState, endpoint, logPath, webURL, errSummary string
	svc                                             core.EngineState
	webOK, hasLastErr                               bool
	apiErr                                          *core.ApiError
}

func (sub modelStandaloneSubrow) visible() bool {
	if sub.rowState == "failed" {
		return sub.errSummary != "" || sub.logPath != "" || sub.hasLastErr
	}
	return mdlStandaloneActive(sub.rowState) && (sub.endpoint != "" || sub.rowState == "running")
}
func (s *viewState) renderModelStandaloneSubrow(m core.ModelAsset, sub modelStandaloneSubrow) {
	if !sub.visible() {
		return
	}
	t := design.TokensOf()
	mdlFillCol(0, func() {
		if sub.rowState == "failed" {
			design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)), func() {
				pick(sub.errSummary != "", func() {
					mdlIcon(remixicon.CircleAlert, 14, design.TokensOf().State.ForKind(design.StateDanger)).Role(ui.RoleNone)
					mdlIfTip(ui.Text(sub.errSummary).Style(style.FontSize(t.Type.Caption), style.TextColor(design.TokensOf().State.ForKind(design.StateDanger)), style.Grow(1), style.MinWidth(0), style.SingleLine(true)), sub.errSummary, t.Type.Caption)
				}, func() { mdlGrow() })()
				if sub.apiErr != nil {
					s.renderMLXRepairAction(m.Name, sub.apiErr, true)
					dismissLabel := tr("models.serve.action.dismiss_error")
					cardGhostIconButton(remixicon.X, dismissLabel).Label(dismissLabel + " · " + m.Name).OnClick(func() {
						s.standalone.setLastError(m.Name, nil)
						mdlWhen(sub.svc.State == "failed", func() { setMap(&s.standalone.dismissedSvcErrors, m.Name, standaloneSvcErrorSig(sub.svc)) })
						s.notify()
					})
				}
			})
			return
		}
		design.TooltipGroup(ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)), func() {
			pick(sub.endpoint != "", func() {
				mdlIfTip(captionNum(sub.endpoint).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle().Selectable(), sub.endpoint, t.Type.Caption)
			}, func() { mdlGrow() })()
			mdlWhen(sub.rowState == "running", func() {
				chatLabel := tr("models.serve.action.chat")
				tactileLabeledButton(labeledActionPrimary, remixicon.MessageSquare, chatLabel).Label(chatLabel + " · " + m.Name).Style(style.NoShrink(true)).Disabled(s.busy || s.chatTargetSwitchBlocked(s.chatServiceTargetID(sub.svc))).OnClick(func() { s.openChatForService(sub.svc); s.notify() })
			})
		})
	}).Key("standalone-subrow-inner-" + installedModelKey(m))
}
func (s *viewState) renderModelStandalonePrimaryAction(m core.ModelAsset, canConfigure bool) {
	if !m.Available {
		return
	}
	rowState, _, _, _, _ := s.standaloneRowState(m)
	switch rowState {
	case "preparing":
		t, prepLabel, sz := design.TokensOf(), tr("models.serve.badge.preparing"), squareIconButtonSize()
		mdlTip(ui.ButtonBase().Style(style.Width(sz), style.Height(sz), style.NoShrink(true), style.Radius(max(t.Radius.SM, t.Radius.Control-2)), style.AlignSelf(style.Center), style.Align(style.Center), style.Justify(style.Center), style.Background(t.Color.AccentSubtleBg), style.BorderWidth(1), style.BorderColor(t.Color.Accent.Alpha(.28)), style.TextColor(t.Color.Accent)).Label(prepLabel+" · "+m.Name).Disabled(true).Children(func() { design.DotLoader(dots.PatternOrbit, 14, t.Color.Accent, prepLabel) }), prepLabel)
		return
	case "starting", "running", "stopping":
		modelRowButton(cardActiveDangerIconButton, remixicon.Square, tr("common.stop"), m.Name, pick(rowState == "stopping", tr("models.serve.badge.stopping"), pick(s.busy, tr("models.action.blocked.busy"), "")), func() {
			s.pendingDestructive = destructiveRequest{kind: string(destructiveStopStandalone), id: m.Name}
			s.notify()
		})
		return
	}
	retry := rowState == "failed"
	reason := cmp.Or(s.standaloneStartBlockReason(), pick(s.serveProbing, tr("models.serve.blocked.probing"), ""), pick(!canConfigure, tr("models.serve.drawer.no_engine"), ""))
	modelRowButton(pick(retry, cardGhostIconButton, cardPrimaryIconButton), pick(retry, remixicon.RotateCw, remixicon.Play), tr(pick(retry, "common.retry", "common.start")), m.Name, reason, func() { s.requestStandaloneStart(m, retry); s.notify() })
}
func (s *viewState) standaloneStopDialog() {
	targetModel := pick(destructiveKind(s.pendingDestructive.kind) == destructiveStopStandalone, s.pendingDestructive.id, "")
	targetID, displayModel, disabled := "", targetModel, !s.idleForEngineStop()
	if targetModel != "" {
		if m, ok := s.findModelAsset(targetModel); ok {
			rowState, svc, _, _, _ := s.standaloneRowState(m)
			targetID, displayModel = svc.ServiceID, cmp.Or(s.serviceModelTitle(svc), displayModel)
			disabled = disabled || (rowState != "starting" && rowState != "running")
		} else {
			disabled = true
		}
	}
	s.destructiveDialogModal(destructiveOption{kind: destructiveStopStandalone, id: targetModel, label: tr("common.confirm.stop_engine.label"), confirmLabel: tr("services.card.stop_confirm_action"), prompt: trf("services.card.stop_confirm_prompt", "model", displayModel), disabled: disabled}, func() {
		pick(targetID != "", func() { s.stopManagedServiceByID(targetID) }, s.stopStandaloneService)()
		s.notify()
	})
}
