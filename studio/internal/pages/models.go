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
	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/engines"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

const (
	installedModelIconSize, standaloneCustomContext = 36, "custom"
	mdlSN, mdlSS, mdlSW, mdlSD, mdlSI, mdlSA        = design.StateNeutral, design.StateSuccess, design.StateWarning, design.StateDanger, design.StateInfo, design.StateActive
	mdlBP, mdlBS, mdlBO, mdlBG, mdlSM, mdlMD        = design.ButtonPrimary, design.ButtonSecondary, design.ButtonOutline, design.ButtonGhost, design.SizeSM, design.SizeMD
)

var (
	environmentName, modelParamSizeRe                                                                          = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`), regexp.MustCompile(`(?i)(?:^|[-_.\s])(\d+(?:\.\d+)?[BM])(?:$|[-_.\s])`)
	standaloneContextPresets                                                                                   = []int64{4096, 8192, 16384, 32768, 65536, 131072}
	downloadStateKinds                                                                                         = map[string]design.StateKind{"done": mdlSS, "cancelling": mdlSW, "failed": mdlSD, "downloading": mdlSA}
	modelBrandCanon                                                                                            = map[string]string{"qwen": "Qwen", "qwen2": "Qwen2", "qwen2.5": "Qwen2.5", "qwen3": "Qwen3", "llama": "Llama", "llama3": "Llama 3", "bonsai": "Bonsai", "ternary-bonsai": "Ternary-Bonsai", "smollm2": "SmolLM2", "deepseek": "DeepSeek", "deepseek2": "DeepSeek2", "gemma": "Gemma", "gemma2": "Gemma 2", "gemma3": "Gemma 3", "mistral": "Mistral", "phi": "Phi", "phi3": "Phi-3", "phi4": "Phi-4", "lfm2": "LFM2"}
	mdlQuantTags                                                                                               = []string{"PTQ1_0", "PQ2_0", "IQ2_XXS", "IQ3_XXS", "IQ4_XS", "Q2_K", "Q3_K_XL", "Q3_K_M", "Q4_K_M", "Q4_K_S", "Q4_0", "Q5_K_M", "Q5_K_S", "Q6_K", "Q8_0", "FP16", "BF16", "4BIT", "4-BIT", "8BIT", "8-BIT"}
	mdlActStates                                                                                               = map[string]bool{"preparing": true, "starting": true, "running": true, "stopping": true}
	mdlFill, mdlFullW, mdlNoShr, mdlOneLn, mdlMin0, mdlGrow1, mdlSelfC, mdlTnum, mdlSpBet, mdlWrap, mdlJustEnd = sy.Width(sy.Fill), sy.MaxWidth(sy.Percent(100)), sy.NoShrink(true), sy.SingleLine(true), sy.MinWidth(0), sy.Grow(1), sy.AlignSelf(sy.Center), sy.FontFeatures("tnum"), sy.Justify(sy.SpaceBetween), sy.Wrap(true), sy.Justify(sy.End)
	mdlFill0, mdlGrow0, mdlOneLine, mdlCtrAll, mdlFmt, mdlTR, mdlTRf                                           = sy.Of(mdlFill, mdlMin0), sy.Of(mdlGrow1, mdlMin0), sy.Of(mdlMin0, mdlOneLn), sy.Of(sy.Align(sy.Center), sy.Justify(sy.Center)), fmt.Sprintf, l10n.TR, l10n.TRf
)

type (
	mdlEng                 = core.EngineAsset
	mdlModel               = core.ModelAsset
	mdlErr                 = core.ApiError
	mdlBtnV                = design.ButtonVariant
	mdlOpt                 = design.NativeSelectOption[string]
	mdlEvMap               = map[string]core.ModelEvidenceSummary
	modelEngineKey         struct{ node, path, name string }
	modelHomepageLink      struct{ URL, SourceLabel string }
	standaloneRepairTarget struct{ nodeID, model, engine string }
	mdlHwBadge             struct {
		k, a, p string
		d       design.StateKind
	}
	mdlRankedDL struct {
		t core.DownloadTask
		p int
	}
	modelEngineInventory struct {
		ready, pending, builds []mdlEng
		releases               map[string]string
	}
	modelEngineChoices struct {
		ready, install []mdlEng
		releases       map[string]string
		checking       bool
		checkingEngine *mdlEng
		evidence       core.ModelEvidenceSummary
	}
	modelLibraryUIState struct {
		enginePicks                                                                                           map[modelEngineKey]string
		compareKey                                                                                            modelEngineKey
		compareOpen                                                                                           bool
		recommendedPage, catalogPage                                                                          int
		suggestedDirsGen                                                                                      int
		installedQuery, installedLastQuery, installedEngineFilter, installedEngineName, installedSourceFilter string
		catalogQuery, catalogLastQuery                                                                        string
	}
	paginatedGridHeightState struct {
		fullPageH, lastMeasuredW float32
		lastScopeKey             string
		lastCols                 int
		lastPageWasFull          bool
	}
	paginatedModelGridOpts struct {
		key, scopeKey                              string
		cols, pageItemsCount, pageSize, totalPages int
		header                                     func()
	}
	pendingAssetDelete struct {
		open, inspecting, preservedShared, preservedExternal, keepsModelData bool
		seq                                                                  int
		nodeID, kind, name, path, displayPath, fingerprint, scope            string
		reclaimableBytes                                                     *int64
	}
	assetDeleteTarget struct {
		kind, name, path, format, family string
		sizeBytes                        *int64
	}
	standaloneAttempt struct {
		engine  string
		context int64
	}
	standaloneServeState struct {
		drawerOpen, switchConfirm, switchPrefill, benchmarkConfirm                                 bool
		modelName, engineName, contextPreset, customContext, lastModel, preparingNode, switchModel string
		preparing                                                                                  map[string]bool
		preparingByNode                                                                            map[string]map[string]bool
		lastParams                                                                                 map[string]standaloneAttempt
		lastErrors                                                                                 map[string]*mdlErr
		lastErrorTargets                                                                           map[string]standaloneRepairTarget
		bannerRepairTarget                                                                         standaloneRepairTarget
		dismissedSvcErrors                                                                         map[string]string
		switchAction, benchmarkAction                                                              func()
	}
	modelStandaloneSubrow struct {
		rowState, endpoint, logPath, webURL, errSummary string
		svc                                             core.EngineState
		webOK, hasLastErr                               bool
		apiErr                                          *mdlErr
	}
)

func quote(s string) string                   { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
func joinParts(parts []string) string         { return strings.Join(parts, " · ") }
func mdlTrim(s string) string                 { return strings.TrimSpace(s) }
func mdlJoin(sep string, s ...string) string  { return strings.Join(nonEmptyStrings(s...), sep) }
func mdlDetailSz() float32                    { return currentTheme().Rem(.86) }
func mdlStateFg(k design.StateKind) sy.Color  { return design.StateScale(k).Fg }
func mdlStateCol(k design.StateKind) sy.Color { return design.TokensOf().State.ForKind(k) }
func (s *viewState) mdlHasUI() bool           { return s.win != nil || s.updateWindow != nil }
func mdlNoShrink(fn func()) ui.Element        { return ui.Box().Style(noShrink).Children(fn) }
func mdlGrow() ui.Element                     { return ui.Box().Style(mdlGrow1) }
func mdlKids(e ui.Element, fn func()) ui.Element {
	mdlWhen(fn != nil, func() { e.Children(fn) })
	return e
}
func mdlMinRow(h, g float32, fn func()) ui.Element { return fillRow(g, fn).Style(sy.MinHeight(h)) }
func mdlFillCol(g float32, fn func()) ui.Element   { return mdlCol(g, fn, fillMin0) }
func mdlStartRow(g float32, fn func()) ui.Element {
	return mdlKids(ui.Row().Style(sy.Gap(g), fillMin0, sy.Align(sy.Start)), fn)
}
func mdlEndRow(g, h float32, fn func()) ui.Element {
	return mdlKids(ui.Row().Style(sy.Align(sy.Center), sy.Gap(g), noShrink, sy.MinHeight(h), mdlJustEnd), fn)
}
func mdlCol(g float32, fn func(), a ...sy.Attr) ui.Element {
	return mdlKids(ui.Column().Style(append([]sy.Attr{sy.Gap(g)}, a...)...), fn)
}
func mdlTxt(s string, sz float32, w sy.Weight, c sy.Color, a ...sy.Attr) ui.Element {
	return ui.Text(s).Style(append([]sy.Attr{sy.FontSize(sz), sy.FontWeight(w), sy.TextColor(c)}, a...)...)
}
func mdlT(s string, sz float32, w int, c sy.Color, tab, mid bool, a ...sy.Attr) ui.Element {
	return pick(mid, truncTextMiddleNoFocus, truncTextNoFocus)(s, sz, w, c, tab).Style(a...)
}
func mdlIcon(svg func() *ui.SVG, sz float32, c sy.Color) ui.Element {
	return design.Icon(svg).Style(sy.Width(sz), sy.Height(sz), noShrink, sy.TextColor(c))
}
func mdlChev(sz float32, c sy.Color) ui.Element                       { return mdlIcon(remixicon.ChevronRight, sz, c) }
func mdlIfTip(e ui.Element, s string, z float32)                      { design.TooltipIfTruncated(e, s, s, z, false) }
func mdlTipVis(e ui.Element, s string)                                { mdlWhen(s != "", func() { design.TooltipVisual(e, s) }) }
func mdlTip(e ui.Element, s string)                                   { mdlWhen(s != "", func() { design.Tooltip(e, s) }) }
func mdlIsEngineTaskKind(k string) bool                               { return isEngineDownloadKind(k) || k == "engine_install" }
func mdlHasCPU(v string) bool                                         { return slices.Contains(core.ComputeBackendList(v), "cpu") }
func mdlBadge(k string, st design.StateKind, b badgeStyle) ui.Element { return smBadge(tr(k), st, b) }
func mdlTag(s string) ui.Element                                      { return smBadge(s, mdlSN, badgeSoft) }
func mdlRev(k string, show bool, fn func())                           { collapseReveal(k, show, 0, fn) }
func mdlRevTop(k string, show bool, fn func()) {
	collapseRevealPadded(k, show, collapseSpacing{Top: design.TokensOf().Space.Inset.NestedY}, fn)
}
func mdlSunk(fn func()) {
	sunkenColumn(design.TokensOf().Space.Inset.NestedY, design.TokensOf().Space.Inset.NestedX, design.TokensOf().Space.Rel.Atomic, fn)
}
func mdlChatBtn(lbl, aria string, dis bool, fn func()) {
	tactileLabeledButton(labeledActionPrimary, remixicon.MessageSquare, lbl).Label(aria).Style(mdlNoShr).Disabled(dis).OnClick(fn)
}
func mdlFn(ok bool, fn func()) func()              { return pick(ok, fn, nil) }
func mdlStyle(e ui.Element, ok bool, a ...sy.Attr) { mdlWhen(ok, func() { e.Style(a...) }) }
func mdlCall(f func())                             { pick(f != nil, f, func() {})() }
func mdlWhen(ok bool, fn func())                   { mdlCall(mdlFn(ok, fn)) }
func mdlIf(ok bool, a, b func())                   { mdlCall(pick(ok, a, b)) }
func mdlInitMap[K comparable, V any](m *map[K]V)   { mdlWhen(*m == nil, func() { *m = map[K]V{} }) }
func mdlAddIf[T any](d *[]T, ok bool, v T)         { mdlWhen(ok, func() { *d = append(*d, v) }) }
func mdlPosInt64(p *int64) int64                   { return max(int64(0), mdlDeref(p)) }
func mdlDeref[T any](p *T) (v T)                   { mdlWhen(p != nil, func() { v = *p }); return v }
func mdlFirst[T any](a []T) (v T)                  { mdlWhen(len(a) > 0, func() { v = a[0] }); return v }
func mdlPtr[T any](v T) *T                         { return &v }
func mdlCond[T any](ok bool, fn func() T) (v T)    { mdlWhen(ok, func() { v = fn() }); return v }
func (s *viewState) mdlNav(p string) func()        { return func() { s.navigateTo(p, ""); s.notify() } }
func mdlDo(f ...func()) func()                     { return func() { mdlEach(f, mdlCall) } }
func mdlCanonNode(id string) string                { return cmp.Or(mdlTrim(id), core.LocalNodeID) }
func mdlHoverBg(el ui.Element, rest sy.Color) ui.Element {
	return applyHoverPressBg(el, rest, design.TokensOf().Color.SurfaceHover, design.TokensOf().Color.SurfacePressed, false)
}
func mdlHoverXBtn(key, lbl, tip string, sz, icoSz float32, restBg, icoFg sy.Color, dis bool, onClick func()) {
	t := design.TokensOf()
	p, btn := t.Color.FgPrimary, ui.Box().Style(sy.Width(sz), sy.Height(sz), noShrink, centerXY, sy.Radius(t.Radius.Full)).Key(key).Group().Role(ui.RoleButton).Focusable().Label(lbl).Disabled(dis)
	icoS := sy.Of(sy.Width(icoSz), sy.Height(icoSz), sy.TextColor(icoFg), sy.GroupHover(sy.TextColor(p)), sy.GroupPressed(sy.TextColor(p)))
	mdlTipVis(mdlHoverBg(btn, restBg).Children(func() { design.Icon(remixicon.X).Style(icoS) }).OnClick(onClick), tip)
}
func mdlBuildAutoInstallable(remote bool, plat string, b core.EnginePlatformBuild) bool {
	return pick(remote, remoteEngineBuildInstallable(b, plat), b.CanDirectDownloadOn(plat) || b.CanManagedVenvInstallOn(plat) || (b.AcquireMode == core.EngineAcquireManagedSetup && (b.Platform == plat || b.Platform == "any")))
}
func (s *viewState) mdlTargetCatalog(rem bool, n core.NodeSnapshot) (string, []core.EngineFamilyCatalog, bool) {
	if rem {
		return nodeTargetPlatform(n), s.remoteEngineFamilies(n), nodePrefersCUDA(n)
	}
	return s.downloadsHostPlatform(), s.engineCatalogRegistry().Families(), s.localPrefersCUDA()
}
func (s *viewState) mdlLatestNode(n core.NodeSnapshot) core.NodeSnapshot {
	l, ok := s.findNode(n.Record.NodeID)
	return pick(ok, l, n)
}
func mdlBtnW(v mdlBtnV, sz design.ControlSize, lbl string) float32 {
	m := design.TactileButtonMetricsFor(sz)
	return float32(math.Ceil(float64(cachedMeasureTextWidth(lbl, m.LabelSize, 600, false)))) + tactileButtonHorizontalChrome(v, m) + 2
}
func mdlIconGrow(g float32, a sy.Alignment, icon, body func()) ui.Element {
	return ui.Row().Style(mdlFill0, sy.Align(a), sy.Gap(g)).Children(mdlDo(icon, func() { vGrow(design.TokensOf().Space.Rel.Atomic, body) }))
}
func mdlMap[A, B any](a []A, fn func(A) B) []B {
	return mdlFilterMap(a, func(x A) (B, bool) { return fn(x), true })
}
func mdlFind[T any](a []T, fn func(T) bool) (v T, ok bool) {
	i := slices.IndexFunc(a, fn)
	mdlWhen(i >= 0, func() { v, ok = a[i], true })
	return
}
func mdlFilterMap[A, B any](a []A, fn func(A) (B, bool)) (out []B) {
	for _, x := range a {
		y, ok := fn(x)
		mdlAddIf(&out, ok, y)
	}
	return
}
func mdlEach[T any](a []T, fn func(T)) {
	for _, x := range a {
		fn(x)
	}
}
func mdlAsync[T any](s *viewState, ok bool, mark func(), fetch func() T, apply func(T)) {
	bg := mdlDo(mark, func() { go func() { v := fetch(); s.updateViewIfActive(func() { apply(v) }) }() })
	mdlWhen(ok, func() { mdlIf(!s.mdlHasUI(), func() { apply(fetch()) }, mdlFn(s.ctx == nil || s.ctx.Err() == nil, bg)) })
}
func (s *viewState) mdlCheckedForTarget(rem bool, n core.NodeSnapshot) (r, p []mdlEng) {
	if rem {
		return core.ProjectNodeRegistry(n).Engines, nil
	}
	mdlEach(s.registry.Engines, func(raw mdlEng) {
		e, st := s.localEngineAssetForCompat(raw), s.eligibility(raw.Name).State
		ok := e.Name != "" && st == core.EngineCheckEligible
		mdlAddIf(pick(ok, &r, &p), ok || st != core.EngineCheckIneligible, e)
	})
	return
}
func mdlDiv() { cardDivider() }
func mdlDivList[T any](a []T, fn func(T)) {
	for i, it := range a {
		mdlDo(mdlFn(i > 0, mdlDiv), func() { fn(it) })()
	}
}
func nonEmptyStrings(items ...string) []string {
	return mdlFilterMap(items, func(s string) (string, bool) { s = mdlTrim(s); return s, s != "" })
}
func mdlWellRow(key, lbl string, sel bool) ui.Element {
	t := design.TokensOf()
	return ui.Column().Key(key).Style(fillMin0, sy.Gap(t.Space.Rel.Atomic), sy.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), sy.Cursor(sy.CursorPointer), hoverSelStyle(sel), styleIf(sel && currentPreferences().HighContrast, border1(t.Color.Accent))).Role(ui.RoleButton).Focusable().Label(lbl)
}
func (s *viewState) sidebarHardwareRow() {
	t, isRem, node, reg, dev := design.TokensOf(), s.remoteView(), s.activeNode(), s.activeRegistry(), s.activeDevice()
	g, c, ty := t.Space.Rel, t.Color, t.Type
	snap, parseErr := parseDeviceSnapshot(dev.Snapshot)
	sum := pick(isRem, cmp.Or(s.nodeHardwareLabel(node), s.hardwareCompactSummary(snap, parseErr)), s.hardwareCompactSummary(snap, parseErr))
	mdlWhen(isRem && reg.DiskFreeBytes != nil, func() { sum += " · " + trf("nodes.lib.hw_disk_free", "disk", formatDownloadBytes(*reg.DiskFreeBytes)) })
	badges := pick(isRem && !node.Online, []mdlHwBadge{{k: "nodes.lib.hw_cached", d: mdlSN}}, nil)
	mdlWhen(!(isRem && !node.Online) && !reg.ScanIncomplete && reg.ModelError == nil, func() {
		as := registryTaskAssets(reg)
		mdlAddIf(&badges, !as.engine, mdlHwBadge{"library.hw.missing_engine", "library.hw.go_engines", "engines", mdlSW})
		mdlAddIf(&badges, !as.model, mdlHwBadge{"library.hw.missing_model", "common.action.download_model", "models", mdlSW})
		mdlAddIf(&badges, len(badges) == 0, mdlHwBadge{k: "library.hw.ready", d: mdlSS})
	})
	hasErr := parseErr != nil || (!isRem && s.device.LastError != nil && !s.suppressOutdatedCLIError(s.device.LastError))
	kind, hwHint := pick(hasErr, mdlSD, pick(!hasErr && slices.ContainsFunc(badges, func(b mdlHwBadge) bool { return b.d == mdlSW }), mdlSW, mdlSS)), cmp.Or(hardwarePrimaryBrandHint(snap.object("hardware")), sum)
	lead := func(hov bool) {
		renderBrandHardwareIcon(hwHint, 15, remixicon.Cpu, pick(hasErr, mdlStateCol(kind), pick(hov || s.libraryHwExpanded, c.FgPrimary, c.FgSecondary)))
	}
	s.sidebarStatusRow(sidebarStatusSpec{
		key: "sidebar-hardware-status", label: sum, ariaLabel: tr("library.hw.title") + " · " + sum,
		dot: hasErr || kind == mdlSW, kind: kind, highlight: hasErr, progress: -1, popWidth: currentTheme().Space(96), open: &s.libraryHwExpanded, leadingWith: lead,
		pop: func(close func()) {
			verticalFadeScrollBleed("library-hw-popover-scroll", 420, tr("library.hw.title"), t.Card.Padding, func() {
				goSet, refB := s.withNotify(s.openGeneralSettings), func(k string) func() { return func() { s.libraryDeviceRefreshButton(tr(k)) } }
				actP := func(rk, sk string) func() { return mdlDo(refB(rk), func() { button(tr(sk)).OnClick(goSet) }) }
				mdlFillCol(g.Tight, func() {
					fillRow(g.Tight, func() {
						renderBrandHardwareIcon(hwHint, 15, remixicon.Cpu, mdlStateCol(mdlSA))
						truncTextMiddle(sum, ty.Body, 700, c.FgPrimary, true).Style(mdlGrow1)
						mdlWhen(!isRem, refB("device.action.refresh"))
					})
					hWrap(g.Atomic, func() {
						for _, b := range badges {
							mdlBadge(b.k, b.d, badgeSoft)
							mdlWhen(b.a != "", func() { ghostButton(tr(b.a)).OnClick(s.withNotify(func() { s.navigateTo(b.p, ""); close() })) })
						}
					}).Key("library-hw-badges").Style(mdlMin0, sy.MinHeight(t.Control.MD))
					mdlFillCol(g.Tight, func() {
						if hw := pick(isRem, nodeHardware(snap), snap.object("hardware")); snap != nil && parseErr == nil && (!isRem || len(hw) > 0) {
							s.renderProcessInterferenceNotice(pick(isRem, "sidebar-hw-interference-remote", "sidebar-hw-interference-local"), true, snap, sidebarInterferenceMaxShown, false)
							if specs := collectDeviceHardwareSpecs(hw, true); len(specs) > 0 {
								factGridWell(mdlMap(specs, func(p hardwareSpecItem) factGridItem {
									return factGridItem{Label: p.label, Value: p.value, Leading: p.icon}
								}), factGridOptions{MaxCols: 2, MinColWidth: 140})
							}
						}
						if !isRem {
							errorRecoveryBanner(pick(s.suppressOutdatedCLIError(s.device.LastError), (*mdlErr)(nil), s.device.LastError), actP("common.retry", "common.action.go_settings"))
							mdlIf(parseErr != nil, func() {
								noticeBanner(noticeBannerOptions{Kind: mdlSD, Message: tr("device.error.unreadable_snapshot"), Actions: actP("device.action.recollect", "device.action.check_settings")})
							}, mdlFn(snap == nil && s.device.LastError == nil && !s.device.Refreshing, func() { secondaryCaption(tr("library.hw.summary_uncollected")) }))
						}
					}).Key("library-hw-details").Style(sy.MinHeight(180), sizeHeightTransition())
				}).Key("library-hw-popover")
			})
		},
	})
}
func (s *viewState) hardwareCompactSummary(snap deviceObject, parseErr error) string {
	hw, m := snap.object("hardware"), tr("common.unknown")
	cpu, mem := deviceMeasurementFor(hw, "cpu_model", false), deviceBytesFor(hw["memory_total_bytes"])
	return cmp.Or(pick(snap != nil && parseErr == nil, joinNonEmptyParts(pick(cpu != m, cpu, ""), pick(mem != m, mem, "")), ""), tr("library.hw.title"))
}
func (s *viewState) libraryDeviceRefreshButton(lbl string) {
	refreshIconButton(lbl, s.device.Refreshing || s.actionBusy("refresh-device")).Disabled(s.deviceCollectionBlocked()).OnClick(s.withNotify(s.refreshDevice))
}
func modelRowButton(render func(func() *ui.SVG, string) ui.Element, ico func() *ui.SVG, lbl, modelName, rsn string, onClick func()) {
	mk := func() ui.Element { return render(ico, "").Label(lbl + " · " + modelName) }
	mdlIf(rsn != "", func() { iconButtonWithTooltip(rsn, func() ui.Element { return mk().Disabled(true) }) }, func() {
		b := mk()
		mdlTipVis(b, lbl)
		mdlWhen(onClick != nil, func() { b.OnClick(onClick) })
	})
}
func (s *viewState) engineBadgeState(e core.EngineAsset) (string, design.StateKind) {
	st := s.eligibility(e.Name).State
	return mdlTR(pick(st == core.EngineCheckEligible, "engine.badge.eligible", pick(st == core.EngineCheckChecking, "engine.badge.checking", pick(st == core.EngineCheckIneligible, "common.unavailable", "engine.badge.unknown")))), pick(st == core.EngineCheckEligible, mdlSS, pick(st == core.EngineCheckChecking, mdlSA, pick(st == core.EngineCheckIneligible, mdlSD, mdlSN)))
}
func (s *viewState) engineFit() string {
	if !s.checks.Supported && len(s.registry.Engines) > 0 {
		return mdlTR("common.cli_outdated_verify_hint")
	}
	cnt, fams := map[string]int{}, map[string]struct{}{}
	mdlEach(s.registry.Engines, func(e mdlEng) {
		fams[core.EngineFamilyKey(e.Family, e.Name)] = struct{}{}
		cnt[s.eligibility(e.Name).State]++
	})
	el, inel, nf, chk := cnt[core.EngineCheckEligible], cnt[core.EngineCheckIneligible], len(fams), s.checks.Checking
	k := "engine.fit." + pick(nf > 0 && len(s.registry.Engines) > nf, "grouped_", "") + pick(chk == 0 && inel == 0 && el > 0, "available_only", pick(chk > 0, "checking", "summary"))
	sum, unv := mdlTRf(k, "families", strconv.Itoa(nf), "eligible", strconv.Itoa(el), "ineligible", strconv.Itoa(inel)), max(0, len(s.registry.Engines)-el-inel)
	return pick(chk == 0 && unv > 0, sum+" · "+mdlTRf("engine.fit.unverified_part", "count", strconv.Itoa(unv)), sum)
}
func (s *viewState) refreshAssetsAction() {
	r1, r2 := func() {
		s.refreshing = true
		s.modelLibrary.suggestedDirsGen++
		_ = s.service.RefreshAssets()
		_ = s.service.RefreshDevice()
	}, func() { go s.service.VerifyEngines(); go s.refresh(true) }
	mdlWhen(!s.refreshing && !s.busy && s.service != nil, mdlDo(r1, r2))
}
func (s *viewState) localEngineAssetForCompat(eng core.EngineAsset) core.EngineAsset {
	if eng.Name == "" {
		return eng
	}
	el := s.eligibility(eng.Name)
	ok := el.State == core.EngineCheckEligible
	eng.Family, eng.Backend = pick(ok, cmp.Or(eng.Family, el.Family), eng.Family), pick(ok, cmp.Or(core.BackendFromEligibility(el), eng.Backend), eng.Backend)
	return core.EngineWithVerifiedVersion(eng, el)
}
func (s *viewState) modelNinferBuildIDForTarget(rem bool, node core.NodeSnapshot) string {
	snap, _ := parseDeviceSnapshot(pick(rem, node.DeviceSnapshot.Snapshot, s.device.Snapshot))
	bg := func(g deviceObject) string {
		return starterNinferEngineIDForGPU(&core.StarterRecommendationGPU{Name: g.valueWithMissing("name", ""), ComputeCap: g.valueWithMissing("compute_capability", "")})
	}
	dev, ok := mdlFind(nodeHardware(snap).object("gpu").list("devices"), func(d any) bool { return bg(deviceItem(d)) != "" })
	return cmp.Or(bg(snap.object("starter_recommendation").object("gpu")), pick(ok, bg(deviceItem(dev)), pick(rem, starterNinferEngineIDForGPU(&core.StarterRecommendationGPU{Name: node.Record.HardwareSummary}), "")))
}
func engineForBuild(fam string, rel core.EngineRelease, b core.EnginePlatformBuild) mdlEng {
	return mdlEng{Family: fam, Version: rel.Version, Distribution: rel.Distribution, Name: b.ID, IsDefault: rel.Recommended, Backend: core.DetectEngineBackend(core.EngineBackendQuery{Family: fam, Variant: b.Variant, Platform: b.Platform})}
}
func (s *viewState) modelEngineInventory(engines []core.EngineAsset) modelEngineInventory {
	inv, rem, node := modelEngineInventory{releases: map[string]string{}}, s.remoteView(), s.activeNode()
	inv.ready, inv.pending = s.checkedStandaloneEngines(engines)
	plat, families, cuda := s.mdlTargetCatalog(rem, node)
	for _, fam := range families {
		wantID := pick(fam.ID == "ninfer" && plat == "windows/amd64", s.modelNinferBuildIDForTarget(rem, node), "")
		for _, rel := range pick(fam.ExternalApp, nil, fam.Releases) {
			bs := slices.DeleteFunc(rel.BuildsForPlatform(plat), func(b core.EnginePlatformBuild) bool {
				return (fam.ID == "ninfer" && b.ID != wantID) || (isCUDAEngineBuild(b) && !(cuda || wantID != "") && !mdlHasCPU(b.Variant)) || pick(rem, !remoteEngineBuildInstallable(b, plat), pick(b.AcquireMode == core.EngineAcquireManualArchive || b.AcquireMode == core.EngineAcquireExternalPage, b.PrimaryURL() == "", !(b.CanDirectDownloadOn(plat) || b.CanManagedVenvInstallOn(plat) || b.AcquireMode == core.EngineAcquireManagedSetup)))
			})
			mdlWhen(len(bs) > 0, func() {
				b := pickEngineBuildForIDPref(wantID, bs, cuda)
				mdlWhen(rem || !s.isCatalogEngineBuildInstalled(fam.ID, rel, b, plat), func() { inv.builds, inv.releases[b.ID] = append(inv.builds, engineForBuild(fam.ID, rel, b)), rel.ID })
			})
		}
	}
	return inv
}
func (s *viewState) openModelEngineInstall(eng mdlEng, relID string) {
	if s.remoteView() {
		st := s.remoteEngineUI()
		st.drawerStableOnly, st.selectedRelease[eng.Family], st.selectedBuild[eng.Family] = false, relID, eng.Name
		s.openEngineInstallDrawer(eng.Family, true)
		return
	}
	st := s.ensureDownloadsUI()
	st.drawerStableOnly = false
	st.openEngineDrawer(eng.Family, relID, s.downloadsHostPlatform(), eng.Name)
}
func modelEngineLabel(e core.EngineAsset) string {
	return mdlTrim(engineFamilyTitle(e.Family, e.Name) + " " + core.EngineVariantLabel(e))
}
func (s *viewState) isEngineChecking(n string) bool {
	st := s.eligibility(n).State
	return st == core.EngineCheckChecking || (st == core.EngineCheckUnknown && s.engineVerifyPending)
}
func (s *viewState) modelEngineKey(m core.ModelAsset) modelEngineKey {
	return modelEngineKey{s.activeNodeID(), m.Path, m.Name}
}
func (ch modelEngineChoices) speed(e core.EngineAsset) core.EngineSpeedRecord {
	return ch.evidence.RecommendationRecord(e)
}
func (ch modelEngineChoices) reason(m core.ModelAsset, e core.EngineAsset, entry *core.CatalogEntry) string {
	return pick(core.IsPrismOnlyGGUF(m), tr("models.card.prism_required"), pick(entry != nil && entry.Family == e.Family, tr("models.card.catalog_engine"), pick(len(ch.ready)+len(ch.install) == 1, tr("models.card.only_engine"), trf("models.card.supports_format", "format", core.ModelFormatLabel(m.Format)))))
}
func (s *viewState) modelEngineChoices(m mdlModel, inv modelEngineInventory) modelEngineChoices {
	ev, seen := s.modelEngineEvidence(m), map[string]bool{}
	ch := modelEngineChoices{releases: inv.releases, evidence: ev}
	col := func(d *[]mdlEng, list []mdlEng, e core.ModelEvidenceSummary) {
		mdlEach(core.RankedModelEngines(m, list, e), func(x mdlEng) { mdlWhen(!seen[x.Family], func() { *d, seen[x.Family] = append(*d, x), true }) })
	}
	col(&ch.ready, inv.ready, ev)
	for _, e := range inv.pending {
		if core.CompatibleStandaloneEngine(m, e) {
			seen[cmp.Or(e.Family, "llama-cpp")] = true
			mdlWhen(s.isEngineChecking(e.Name), func() { ch.checking, ch.checkingEngine = true, cmp.Or(ch.checkingEngine, mdlPtr(e)) })
		}
	}
	mdlWhen(len(ch.ready) > 0 || !ch.checking, func() { col(&ch.install, inv.builds, core.ModelEvidenceSummary{}) })
	return ch
}
func (s *viewState) selectedModelEngine(m core.ModelAsset, opts []design.NativeSelectOption[string]) string {
	name := s.modelLibrary.enginePicks[s.modelEngineKey(m)]
	return pick(name != "" && hasSelectOption(opts, name), name, mdlFirst(opts).Value)
}
func (s *viewState) cardEngine(m mdlModel, ch modelEngineChoices) (mdlEng, bool) {
	k := s.modelEngineKey(m)
	name := s.modelLibrary.enginePicks[k]
	if eng, ok := mdlFind(ch.ready, func(e mdlEng) bool { return name != "" && e.Name == name }); ok {
		return eng, true
	}
	mdlWhen(name != "", func() { delete(s.modelLibrary.enginePicks, k) })
	return mdlFirst(pick(len(ch.ready) > 0, ch.ready, ch.install)), false
}
func (s *viewState) installedModelCardEngineTrigger(isRem bool, m mdlModel, ch modelEngineChoices, catM *core.CatalogEntry, sub modelStandaloneSubrow) {
	t, mk := design.TokensOf(), installedModelKey(m)
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	triggerRow := func(body func()) ui.Element {
		return ui.Row().Key("model-engine-trigger-"+mk).Style(mdlMin0, mdlFullW, sy.Align(sy.Center), sy.Gap(g.Atomic), sy.Padding(in.MicroY, 0)).Children(body)
	}
	if !m.Available {
		r := cmp.Or(mdlTrim(deviceLabel(m.Reason)), mdlTrim(m.Reason))
		mdlWhen(r == "", func() { r = tr("common.unavailable") })
		triggerRow(func() {
			mdlIcon(remixicon.CircleAlert, 13, mdlStateCol(mdlSW)).Role(ui.RoleNone)
			el := mdlTxt(r, ty.Caption, 400, mdlStateFg(mdlSW), mdlMin0, sy.Shrink(1), mdlOneLn)
			mdlIfTip(el, r, ty.Caption)
		})
		return
	}
	if !isRem && sub.rowState == "failed" && sub.visible() {
		triggerRow(func() {
			mdlIcon(remixicon.CircleAlert, 13, mdlStateCol(mdlSD)).Role(ui.RoleNone)
			mdlWhen(sub.errSummary != "", func() {
				el := mdlTxt(sub.errSummary, ty.Caption, 400, mdlStateFg(mdlSD), mdlMin0, sy.Shrink(1), mdlOneLn)
				mdlIfTip(el, sub.errSummary, ty.Caption)
			})
		})
		return
	}
	isLocalRun := !isRem && mdlActStates[sub.rowState]
	if len(ch.ready)+len(ch.install) == 0 {
		if isLocalRun && sub.endpoint != "" {
			shortEp := strings.TrimPrefix(strings.TrimPrefix(sub.endpoint, "http://"), "https://")
			epEl := mdlTxt(shortEp, ty.Caption, 400, c.FgTertiary, sy.Font("monospace"), mdlTnum, mdlMin0, sy.Shrink(1), mdlOneLn).TruncateMiddle().Selectable()
			mdlTipVis(epEl, sub.endpoint)
			return
		}
		mdlIf(ch.checking, func() {
			inlineBadge(tr("engine.badge.checking"), mdlSA, badgeOptions{Size: mdlSM, Live: true})
		}, func() {
			secondaryCaption(tr("models.card.no_compatible_engine")).Style(mdlOneLine).TruncateMiddle()
		})
		return
	}
	e, manual := s.cardEngine(m, ch)
	if isLocalRun && sub.svc.EngineName != "" {
		if ea, ok := s.findEngineAsset(sub.svc.EngineName); ok {
			e = s.engineAssetForCompat(ea)
		}
	}
	inst, engLbl, otherCnt := len(ch.ready) > 0, modelEngineLabel(e), len(ch.ready)+len(ch.install)-1
	canSwitch := !isLocalRun && otherCnt > 0
	engText := pick(manual && !isLocalRun, trf("models.card.selected_engine", "engine", engLbl), engLbl)
	tip := mdlJoin(" · ", computeBackendChoiceLabel(e.Name, s.engineComputeBackend(e)), ch.reason(m, e, catM))
	if isLocalRun && sub.endpoint != "" {
		tip = sub.endpoint
	}
	body := func() {
		renderBrandEngineIcon(e.Family, 14, c.FgSecondary)
		mdlTxt(engText, ty.Caption, 600, c.FgPrimary, mdlMin0, sy.Shrink(1), mdlOneLn).TruncateMiddle()
		if isLocalRun && sub.endpoint != "" {
			shortEp := strings.TrimPrefix(strings.TrimPrefix(sub.endpoint, "http://"), "https://")
			mdlTxt("· "+shortEp, ty.Caption, 400, c.FgTertiary, sy.Font("monospace"), mdlTnum, mdlMin0, sy.Shrink(1), mdlOneLn).TruncateMiddle().Selectable()
		} else if !inst {
			mdlTxt("· "+tr("common.not_installed"), ty.Caption, 500, mdlStateFg(mdlSW), noShrink, mdlOneLn)
		} else if sp := ch.speed(e).TokensPerSecond; sp > 0 {
			mdlTxt(mdlFmt("· %.1f tok/s", sp), ty.Caption, 600, mdlStateFg(mdlSS), mdlTnum, noShrink, mdlOneLn)
		} else if canSwitch {
			mdlTxt(mdlFmt("· +%d", otherCnt), ty.Caption, 400, c.FgTertiary, mdlTnum, noShrink, mdlOneLn)
		}
		mdlWhen(canSwitch, func() { mdlIcon(remixicon.ChevronDown, 12, c.FgTertiary).Role(ui.RoleNone) })
	}
	if canSwitch {
		btn := ui.Row().Key("model-engine-trigger-"+mk).Style(
			mdlMin0, mdlFullW, sy.Align(sy.Center), sy.Gap(g.Atomic),
			sy.Margin(0, 0, 0, -in.MicroX), sy.Padding(in.MicroY, in.MicroX), sy.Radius(t.Radius.SM), sy.Cursor(sy.CursorPointer),
			sy.Hover(sy.Background(c.SurfaceHover)), sy.Pressed(sy.Background(c.SurfacePressed)),
		).Role(ui.RoleButton).Focusable().Label(tr("models.card.compare") + " · " + m.Name).Children(body).OnClick(s.withNotify(func() {
			s.modelLibrary.compareKey, s.modelLibrary.compareOpen = s.modelEngineKey(m), true
		}))
		mdlTipVis(btn, tip)
		return
	}
	row := ui.Row().Key("model-engine-trigger-"+mk).Style(mdlMin0, mdlFullW, sy.Align(sy.Center), sy.Gap(g.Atomic), sy.Padding(in.MicroY, 0)).Children(body)
	mdlTipVis(row, tip)
}
func (s *viewState) installedModelCardActions(isRem bool, node core.NodeSnapshot, m mdlModel, title string, ch modelEngineChoices, homepages []modelHomepageLink, sub modelStandaloneSubrow, runSvc core.EngineState, remRun bool, pending *pendingAssetDelete) {
	t, mk := design.TokensOf(), installedModelKey(m)
	g, hc := t.Space.Rel, currentPreferences().HighContrast
	hasEng := len(ch.ready)+len(ch.install) > 0
	e, _ := s.cardEngine(m, ch)
	inst, engLbl, rs := len(ch.ready) > 0, modelEngineLabel(e), pick(isRem, "", sub.rowState)
	isLocalRun := !isRem && mdlActStates[rs]
	remEngRunning := isRem && inst && s.isModelEngineServiceRunning(m.Name, e.Name)
	rsn := pick(isRem, "", cmp.Or(s.standaloneStartBlockReason(), pick(s.serveProbing, tr("models.serve.blocked.probing"), "")))
	startDis := rsn != "" || s.busy || !s.activeNodeOnline()

	cfgBtn := mdlFn(m.Available && inst && (isRem || rs == ""), func() {
		cfgLbl := tr("models.card.configure")
		dis := pick(remEngRunning, s.busy || !s.activeNodeOnline(), startDis)
		cardGhostIconButton(remixicon.SlidersHorizontal, cfgLbl).Style(mdlSelfC).Label(cfgLbl + " · " + m.Name).Disabled(dis).OnClick(s.withNotify(func() {
			s.openServiceParamsDrawerForModelEngine(m, e.Name)
		}))
	})
	benchBtn := mdlFn(!isRem && m.Available && !isLocalRun && rs != "failed", func() {
		bRsn := pick(s.environmentMissing(), tr("shell.nav.new_task_hint.env_missing"), pick(s.busy, tr("models.action.blocked.busy"), pick(s.roundWorkActive(), tr("models.action.benchmark_blocked_hint"), "")))
		modelRowButton(cardGhostIconButton, remixicon.Gauge, tr("models.action.benchmark_with_model"), m.Name, bRsn, s.withNotify(func() {
			eng := s.resolveCompatibleEngineForModel(m.Name)
			mdlIf(eng != "", func() { s.newBenchmarkWithSelection(eng, m.Name) }, s.newBenchmark)
		}))
	})
	mOpt := moreMenuOptions{
		ID:      pick(isRem, "remote-model-"+node.Record.NodeID+"-"+m.Path, "installed-model-"+mk),
		Tooltip: tr("common.more") + " · " + title,
		Items:   s.installedModelMoreItemsUnified(isRem, node, m, title, ch, homepages, sub, pending),
	}

	quietAttrs := []sy.Attr{sy.Align(sy.Center), sy.Gap(g.Atomic), noShrink}
	if !hc {
		quietAttrs = append(quietAttrs, sy.Opacity(0.48), sy.GroupHover(sy.Opacity(1)), sy.Hover(sy.Opacity(1)))
		if design.MotionAnimated() {
			quietAttrs = append(quietAttrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: 160 * time.Millisecond, Ease: ui.EaseOut}, Opacity: true}))
		}
	}

	remChatBtn := func() {
		cLbl, tid := tr("models.serve.action.chat"), chatRemoteTargetID(node.Record.NodeID, runSvc.ServiceID)
		dis := !node.Online || s.busy || s.chatTargetSwitchBlocked(tid)
		mdlChatBtn(cLbl, cLbl+" · "+title, dis, s.withNotify(func() { s.openChatForTargetID(tid) }))
	}

	ui.Row().Key("model-engine-action-"+mk).Style(sy.Align(sy.Center), sy.Gap(g.Tight), noShrink).Children(func() {
		tipRow(g.Atomic, mdlDo(cfgBtn, benchBtn, func() { moreMenuButton(mOpt) }), quietAttrs...)
		if !m.Available {
			return
		}
		if !isRem && rs == "failed" && sub.visible() {
			lbl := tr("models.serve.action.dismiss_error")
			cardGhostIconButton(remixicon.X, lbl).Label(lbl + " · " + m.Name).OnClick(s.withNotify(func() {
				s.standalone.setLastError(m.Name, nil)
				mdlWhen(sub.svc.State == "failed", func() { setMap(&s.standalone.dismissedSvcErrors, m.Name, standaloneSvcErrorSig(sub.svc)) })
			}))
			repaired := sub.apiErr != nil && s.renderMLXRepairAction(m.Name, sub.apiErr, true)
			if inst {
				if repaired {
					s.renderModelStandalonePrimaryAction(m, inst || ch.checking)
				} else {
					retryLbl := tr("common.retry")
					retryRsn := cmp.Or(s.standaloneStartBlockReason(), pick(s.serveProbing, tr("models.serve.blocked.probing"), ""))
					btn := sizedIconLabelButton(mdlBS, mdlMD, buttonIconLeading, remixicon.RotateCw, retryLbl).
						Style(mdlSelfC).
						Label(retryLbl + " · " + m.Name).
						Disabled(retryRsn != "").
						OnClick(s.withNotify(func() { s.requestStandaloneStart(m, true) }))
					mdlTipVis(btn, retryRsn)
				}
			}
			return
		}
		if !isRem && rs != "" && (inst || rs != "failed") {
			s.renderModelStandalonePrimaryAction(m, inst || ch.checking)
			mdlWhen(rs == "running", func() {
				lbl := tr("models.serve.action.chat")
				dis := s.busy || s.chatTargetSwitchBlocked(s.chatServiceTargetID(sub.svc))
				mdlChatBtn(lbl, lbl+" · "+m.Name, dis, s.withNotify(func() { s.openChatForService(sub.svc) }))
			})
			return
		}
		if !hasEng {
			mdlWhen(!isRem, func() { s.renderModelStandalonePrimaryAction(m, ch.checking) })
			mdlWhen(isRem && remRun, remChatBtn)
			return
		}
		if !inst {
			mdlTipVis(
				sizedIconLabelButton(mdlBS, mdlMD, buttonIconLeading, remixicon.Download, tr("library.hw.go_engines")).
					Style(mdlSelfC).
					Label(trf("models.card.install_engine_label", "engine", engLbl, "model", m.Name)).
					Disabled(!s.activeNodeOnline() || s.busy).
					OnClick(s.withNotify(func() { s.openModelEngineInstall(e, ch.releases[e.Name]) })),
				computeBackendChoiceLabel(engLbl+" "+core.EngineDisplayVersion(e), e.Backend),
			)
			mdlWhen(isRem && remRun, remChatBtn)
			return
		}
		if remEngRunning {
			sizedIconLabelButton(mdlBS, mdlMD, buttonIconLeading, remixicon.Server, tr("overview.rec.action.view_service")).
				Style(mdlSelfC).
				Label(tr("overview.rec.action.view_service") + " · " + m.Name).
				OnClick(s.withNotify(func() { s.navigateTo("services", "") }))
			mdlWhen(remRun, remChatBtn)
			return
		}
		launchDesc := trf("models.card.launch", "engine", engLbl)
		mdlTipVis(
			sizedIconLabelButton(mdlBS, mdlMD, buttonIconLeading, remixicon.Play, tr("common.start")).
				Style(mdlSelfC).
				Label(tr(pick(isRem, "nodes.lib.serve_on_node", "common.start")) + " · " + m.Name).
				Description(cmp.Or(rsn, launchDesc)).
				Disabled(startDis).
				OnClick(s.withNotify(func() { s.launchModelWithBudgetFallback(m, e.Name) })),
			cmp.Or(rsn, launchDesc),
		)
		mdlWhen(isRem && remRun, remChatBtn)
	})
}
func (s *viewState) modelEngineDialog() {
	cl, st, title, m, ch := ui.Current(), &s.modelLibrary, tr("models.card.compare"), mdlModel{}, modelEngineChoices{}
	mdlWhen(st.compareOpen, func() {
		m, _ = s.findModelAsset(st.compareKey.name)
		ok := m.Available && s.modelEngineKey(m) == st.compareKey && s.selected == "models" && s.modelsTab == modelsTabInstalled
		mdlWhen(ok, func() { ch = s.modelEngineChoices(m, s.modelEngineInventory(s.activeRegistry().Engines)) })
		mdlWhen(!ok || len(ch.ready)+len(ch.install) == 0, func() { st.compareOpen = false })
	})
	studioDialog(&st.compareOpen, design.DialogOptions{Label: title}, func(panel ui.Element) {
		mdlWhen(len(ch.ready)+len(ch.install) > 0, func() {
			selected, manual := s.cardEngine(m, ch)
			t, all := design.TokensOf(), append(slices.Clone(ch.ready), ch.install...)
			g, c, ty, infoFg := t.Space.Rel, t.Color, t.Type, mdlStateFg(mdlSI)
			panel.Style(sy.Width(cl.Theme().Space(122)), sy.MaxWidth(sy.Percent(92)))
			hdr, cls, fol := mdlDo(func() { heading(title, 2) }, func() { secondaryCaption(m.Name).Style(sy.MaxLines(2)) }), s.flagClick(&st.compareOpen, false), s.withNotify(func() { delete(st.enginePicks, st.compareKey); st.compareOpen = false })
			ftr := mdlDo(func() { button(tr("common.close")).OnClick(cls) }, mdlFn(manual, func() { primaryButton(tr("models.card.follow")).OnClick(fol) }))
			design.DialogScrollScaffold("model-engine-comparison", hdr, func() {
				cardInsetWell(mdlFillCol(0, func() {
					for i, eng := range all {
						mdlWhen(i > 0, mdlDiv)
						e, ins, rec := eng, i >= len(ch.ready), i == 0
						sel, lbl := !ins && selected.Name == e.Name, modelEngineLabel(e)
						txt, actC, actLbl, sp := pick(rec, trf(pick(ins, "models.card.recommend_install", "models.card.recommended_engine"), "engine", lbl), lbl), pick(sel, infoFg, c.FgSecondary), tr(pick(sel, "models.card.chosen", pick(ins, "models.card.needs_install", "models.card.choose"))), ch.speed(e)
						row := mdlWellRow("compare-"+e.Name, trf(pick(ins, "models.card.install_engine", "models.card.select_engine"), "engine", lbl), sel)
						mdlIf(ins, func() { row.Disabled(!s.activeNodeOnline() || s.busy) }, func() { row.Checked(sel) })
						meta, spS := joinNonEmptyParts(core.EngineDisplayVersion(e), core.ComputeBackendLabel(s.engineComputeBackend(e)), pick(!ins, tr("downloads.badge.installed"), "")), mdlCond(!ins && sp.TokensPerSecond > 0, func() string { return trf("models.card.measured", "rate", mdlFmt("%.1f", sp.TokensPerSecond)) })
						aIco := mdlFn(sel || ins, func() { mdlIcon(pick(sel, remixicon.Check, remixicon.Download), 14, actC) })
						rTop := mdlDo(func() { renderBrandEngineIcon(e.Family, 16, c.FgSecondary) }, func() { mdlTxt(txt, ty.Body, 600, pick(rec, infoFg, c.FgPrimary), mdlGrow0) }, func() { hShrink(g.Atomic, mdlDo(aIco, func() { mdlTxt(actLbl, ty.Caption, 600, actC) })) })
						rBot := mdlDo(func() { secondaryCaption(meta).Style(mdlGrow1, mdlTnum) }, mdlFn(spS != "", func() { captionNum(spS).Style(sy.FontWeight(600)) }))
						act := pick(ins, func() { s.openModelEngineInstall(e, ch.releases[e.Name]) }, mdlFn(!sel, func() { setMap(&st.enginePicks, st.compareKey, e.Name) }))
						row.Children(mdlDo(func() { hCenter(g.Tight, rTop).Style(mdlFill) }, func() { hWrap(g.Atomic, rBot) })).OnClick(s.withNotify(func() { mdlCall(act); st.compareOpen = false }))
					}
				}))
			}, func() { dialogActionsRow(ftr) })
		})
	})
}
func formatModelBrandArch(a string) string {
	return cmp.Or(modelBrandCanon[strings.ToLower(mdlTrim(a))], mdlTrim(a))
}
func modelSourceInfo(rawURL string) (string, string) {
	u, err := url.Parse(rawURL)
	h := mdlCond(err == nil && u.Host != "", func() string { return strings.ToLower(u.Host) })
	hf, ms := strings.Contains(h, "huggingface.co"), strings.Contains(h, "modelscope.cn")
	return pick(h == "", "", pick(hf, "Hugging Face", pick(ms, "ModelScope", u.Host))), pick(hf, core.DownloadSourceHuggingFace, pick(ms, core.DownloadSourceModelScope, ""))
}
func appendModelHomepageLink(links []modelHomepageLink, rawURL, srcLbl string) []modelHomepageLink {
	clean := mdlTrim(rawURL)
	hostLbl, srcKey := modelSourceInfo(clean)
	norm := strings.TrimRight(strings.ToLower(clean), "/")
	dup := clean == "" || slices.ContainsFunc(links, func(ex modelHomepageLink) bool {
		_, k := modelSourceInfo(ex.URL)
		return strings.TrimRight(strings.ToLower(ex.URL), "/") == norm || (srcKey != "" && k == srcKey)
	})
	return pick(dup, links, append(links, modelHomepageLink{clean, cmp.Or(srcLbl, hostLbl)}))
}
func mdlAddRepoLink(links *[]modelHomepageLink, raw, fb string) {
	r := modelCatalogRepoURL(raw)
	l, _ := modelSourceInfo(r)
	mdlWhen(r != "", func() { *links = appendModelHomepageLink(*links, r, cmp.Or(fb, l)) })
}
func modelCatalogHomepages(e core.CatalogEntry, pref string) (links []modelHomepageLink) {
	u, l := modelCatalogSource(e, pref)
	mdlAddRepoLink(&links, u, l)
	mdlAddRepoLink(&links, e.URL, "")
	mdlWhen(len(links) == 0, func() { mdlAddRepoLink(&links, e.URL, "Hugging Face") })
	mdlAddRepoLink(&links, e.MirrorURL, modelCatalogMirrorLabel(e))
	hl, _ := modelSourceInfo(e.HomepageURL)
	mdlWhen(len(links) == 0 && e.HomepageURL != "", func() { links = appendModelHomepageLink(links, e.HomepageURL, hl) })
	return
}
func normalizeModelCatalogLookupKey(v string) string {
	for _, k := range []string{"downloads.model.title_suffix.gguf", "downloads.model.title_suffix.directory", "downloads.model.title_suffix.ninfer"} {
		v = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(v, mdlTR(k)), l10n.T(l10n.LanguageZhHans, k)), l10n.T(l10n.LanguageEn, k))
	}
	v = strings.ToLower(mdlTrim(v))
	mdlEach([]string{".gguf", ".ninfer", " (directory model)", " (ninfer container)"}, func(s string) { v = strings.TrimSuffix(v, s) })
	return mdlTrim(v)
}
func (s *viewState) matchCatalogEntryForModel(m mdlModel) (core.CatalogEntry, bool) {
	cands := [2]string{normalizeModelCatalogLookupKey(m.Name), normalizeModelCatalogLookupKey(remotePathBase(m.Path))}
	return mdlFind(core.Catalog(), func(e core.CatalogEntry) bool {
		u, err := url.Parse(e.URL)
		tk, uk := normalizeModelCatalogLookupKey(modelCatalogTitle(e)), mdlCond(err == nil && u.Path != "", func() string { return normalizeModelCatalogLookupKey(path.Base(u.Path)) })
		return e.Kind == core.CatalogModel && (m.Format == "" || modelCatalogFormat(e) == m.Format) && slices.ContainsFunc(cands[:], func(c string) bool { return c != "" && (c == tk || c == uk) })
	})
}
func (s *viewState) installedModelHomepagesFor(isRem bool, node core.NodeSnapshot, m mdlModel, pref string) (links []modelHomepageLink, matched *core.CatalogEntry) {
	addSrc := func(raw string) {
		mdlAddRepoLink(&links, raw, "")
		mdlWhen(matched == nil, func() { e, ok := core.CatalogEntryByURL(raw); mdlWhen(ok, func() { matched = &e }) })
	}
	norm := func(r string) string { return strings.TrimRight(strings.ReplaceAll(mdlTrim(r), `\`, "/"), "/") }
	addSrc(m.SourceURL)
	if isRem && len(links) == 0 {
		a := norm(m.Path)
		for i := len(node.Downloads) - 1; i >= 0; i-- {
			tk, o := node.Downloads[i], norm(node.Downloads[i].OutPath)
			if same := a != "" && o != "" && (strings.EqualFold(a, o) || pick(len(o) >= 2 && o[1] == ':', strings.HasPrefix(strings.ToLower(a), strings.ToLower(o)+"/"), strings.HasPrefix(a, o+"/"))); tk.Kind == "model" && tk.State == "done" && same && modelCatalogRepoURL(tk.SourceURL) != "" {
				addSrc(tk.SourceURL)
				break
			}
		}
	} else if !isRem {
		for _, tk := range s.downloads {
			mdlWhen(tk.Kind == "model" && modelAssetMatchesOutDir(m.Path, tk.OutDir), func() { addSrc(tk.SourceUrl); addSrc(tk.RequestedSourceUrl) })
		}
	}
	mdlWhen(matched == nil, func() { e, ok := s.matchCatalogEntryForModel(m); mdlWhen(ok, func() { matched = &e }) })
	addL := func(l modelHomepageLink) { links = appendModelHomepageLink(links, l.URL, l.SourceLabel) }
	mdlWhen(matched != nil, func() { mdlEach(modelCatalogHomepages(*matched, pref), addL) })
	return
}
func inferModelQuantBadge(name string) string {
	tag, ok := mdlFind(mdlQuantTags, func(t string) bool { return strings.Contains(strings.ToUpper(name), t) })
	return pick(!ok, "", pick(tag == "4BIT", "4-bit", pick(tag == "8BIT", "8-bit", tag)))
}
func modelCardGridColumns(n int) int {
	return pick(n <= 0 || isCompactContent(0), 1, contentColumns(360, 3))
}
func modelCardShellLabeled(key, ariaLabel string, sel bool, body func()) ui.Element {
	dk, t := ui.Current().Theme().Dark, design.TokensOf()
	c := t.Color
	box := ui.Column().Key(key).Style(fillMin0, sy.Gap(t.Space.Rel.Group), sy.Padding(t.Card.PaddingY, t.Card.PaddingX), sy.Radius(t.Radius.Surface), sy.Background(pick(sel && dk, c.Elevated, c.Surface)), styleIf(sel, border1(c.BorderStrong)), styleIf(!sel, border1(c.BorderSubtle), sy.Hover(sy.BorderColor(c.BorderStrong), styleIf(dk, sy.Background(c.Elevated)))))
	mdlWhen(ariaLabel != "", func() { box.Role(ui.RoleGroup).Label(ariaLabel) })
	return withCardInnerWidth(box, t.Card.PaddingX, body)
}
func installedModelCardShell(key, ariaLabel string, sel bool, body func()) ui.Element {
	dk, t := ui.Current().Theme().Dark, design.TokensOf()
	c, in, sc := t.Color, t.Space.Inset, t.Space.Scale
	box := ui.Column().Key(key).Group().Style(
		fillMin0,
		sy.Gap(t.Space.Rel.Section),
		sy.Padding(in.Surface, sc.S5, in.Surface, sc.S5),
		sy.Radius(t.Radius.Surface),
		sy.Background(pick(sel && dk, c.Elevated, c.Surface)),
		styleIf(sel, border1(c.BorderStrong)),
		styleIf(!sel, border1(c.BorderSubtle), sy.Hover(sy.BorderColor(c.BorderStrong), styleIf(dk, sy.Background(c.Elevated)))),
	)
	mdlWhen(ariaLabel != "", func() { box.Role(ui.RoleGroup).Label(ariaLabel) })
	return withCardInnerWidth(box, sc.S5, body)
}
func (s *viewState) modelCardHomepageButtons(title string, links []modelHomepageLink) {
	mdlWhen(len(links) > 0, func() {
		t := design.TokensOf()
		tipRow(t.Space.Rel.Atomic, func() {
			for _, l := range links {
				if u, src := l.URL, l.SourceLabel; u != "" {
					lbl := pick(src != "", trf("models.card.homepage_source_label", "source", src, "name", title), trf("models.card.homepage_label", "name", title))
					btn := ui.Box().Style(sy.Width(t.Control.SM), sy.Height(t.Control.SM), noShrink, centerXY, sy.Radius(t.Radius.SM)).Key("homepage-" + src + "-" + u).Role(ui.RoleButton).Focusable().Label(lbl)
					mdlTipVis(mdlHoverBg(btn, sy.Transparent).Children(func() { renderModelSourceLogo(u, src, 15, t.Color.FgSecondary) }).OnClick(s.withNotify(func() { s.openDownloadURL(title, u) })), lbl+"\n"+u)
				}
			}
		}, noShrink, sy.Height(t.Control.SM))
	})
}
func installedModelKey(m mdlModel) string { return m.Name + "|" + m.Path }
func (s *viewState) installedModelCard(m core.ModelAsset, inv modelEngineInventory, p *pendingAssetDelete) {
	s.renderInstalledModelCardUnified(false, core.NodeSnapshot{}, inv, m, p)
}
func (s *viewState) remoteInstalledModelCard(node core.NodeSnapshot, inv modelEngineInventory, m core.ModelAsset, p *pendingAssetDelete) {
	s.renderInstalledModelCardUnified(true, node, inv, m, p)
}
func (s *viewState) renderInstalledModelCardUnified(isRem bool, node core.NodeSnapshot, inv modelEngineInventory, m mdlModel, pending *pendingAssetDelete) {
	t, engines := design.TokensOf(), s.modelEngineChoices(m, inv)
	g, c, ty := t.Space.Rel, t.Color, t.Type
	title := pick(isRem, cmp.Or(m.Name, remotePathBase(m.Path)), cmp.Or(mdlTrim(m.Name), modelLabel(m)))
	homepages, catM := s.installedModelHomepagesFor(isRem, node, m, pick(isRem, s.nodes.remoteModelSource, s.effectiveDownloadSource()))
	sumTxt, params, quant, archVal, cl := "", "", "", formatModelBrandArch(m.Architecture), mdlPosInt64(m.ContextLength)
	mdlWhen(catM != nil, func() {
		sumTxt, params, quant = pick(isRem || m.Available, catM.Summary, ""), catM.Parameters, catM.Quantization
		archVal, cl = pick(archVal == "" && !isRem, formatModelBrandArch(catM.Architecture), archVal), pick(cl == 0 && !isRem && catM.RecommendedContext > 0, catM.RecommendedContext, cl)
	})
	pm := modelParamSizeRe.FindStringSubmatch(title)
	params, quant = cmp.Or(params, mdlCond(len(pm) >= 2, func() string { return strings.ToUpper(pm[1]) })), cmp.Or(quant, inferModelQuantBadge(title))
	sizeVal, ctxVal := mdlCond(mdlPosInt64(m.SizeBytes) > 0, func() string { return pick(isRem, formatDownloadBytes(*m.SizeBytes), compactAssetBytes(*m.SizeBytes)) }), mdlCond(cl > 0, func() string { return starterContextShort(cl) })
	mk, cardKey := installedModelKey(m), pick(isRem, "remote-inst-model-"+m.Path, "installed-model-card-"+installedModelKey(m))
	sel, sub, runSvc, remRun := (s.installedFocusModel != "" && s.installedFocusModel == mk) || (s.serviceParams.open && s.serviceParams.model == title) || (!isRem && s.standalone.drawerOpen && s.standalone.modelName == m.Name), modelStandaloneSubrow{}, core.EngineState{}, false
	if isRem {
		svc, ok := s.findRunningServiceByModelEngine(title, "")
		runSvc, remRun = svc, ok && svc.State == "running"
	} else if m.Available {
		rs, svc, ep, lp, web := s.standaloneRowState(m)
		le := s.standalone.lastErrors[m.Name]
		ae := pick(rs == "failed", cmp.Or(le, svc.Error), (*mdlErr)(nil))
		wURL, wOK, _ := serviceWebUIInfo(svc)
		sub = modelStandaloneSubrow{rowState: rs, svc: svc, endpoint: ep, logPath: lp, webURL: pick(rs != "failed" && web && mdlActStates[rs], wURL, ""), webOK: rs != "failed" && web && mdlActStates[rs] && wOK, hasLastErr: rs == "failed" && le != nil, apiErr: ae, errSummary: mdlCond(ae != nil, func() string { return apiErrorSummary(ae) })}
	}
	installedModelCardShell(cardKey, title, sel, func() {
		ih, bs := pick(isRem, title, title+" "+s.modelIconHint(m.Name)), pick(isRem, pick(remRun, "running", ""), sub.rowState)
		// 1. Identity block (tight 8px Gestalt grouping: top title row + single quiet spec line)
		mdlFillCol(g.Tight, func() {
			fillRow(g.Tight, func() {
				rowOf(g.Tight, func() {
					modelIconBox(ih, 26, t.Radius.SM)
					te := mdlTxt(title, ty.Body*1.04, 600, c.FgPrimary, mdlMin0, sy.Shrink(1), mdlOneLn).TruncateMiddle()
					mdlIf(sumTxt != "" && m.Available, func() { design.TooltipVisual(te, title+"\n"+sumTxt) }, func() { design.TooltipIfTruncated(te, title, title, ty.Body*1.04, true) })
					mdlIf(!m.Available, func() { mdlBadge("common.unavailable", mdlSW, badgeDot) }, mdlFn(bs != "", func() {
						smBadge(tr("models.serve.badge."+bs), pick(bs == "running", mdlSS, pick(bs == "failed", mdlSD, mdlSA)), badgeDot)
					}))
				}, growMin0, sy.Align(sy.Center))
				mdlWhen(sizeVal != "", func() { mdlTxt(sizeVal, ty.Caption, 500, c.FgSecondary, mdlTnum, noShrink, mdlOneLn) })
			}).Style(sy.MinHeight(26))

			fl := mdlCond(isRem || m.Format != "", func() string { return core.ModelFormatLabel(m.Format) })
			srcLbl, roLbl := installedModelSourceParts(isRem, m)
			specLine := joinParts(nonEmptyStrings(fl, params, quant, archVal, ctxVal, srcLbl, roLbl))
			fillRow(g.Tight, func() {
				mdlWhen(specLine != "", func() {
					spEl := mdlTxt(specLine, ty.Caption, 400, c.FgSecondary, mdlTnum, mdlFill0, mdlOneLn).TruncateMiddle()
					mdlIfTip(spEl, specLine, ty.Caption)
				})
			}).Style(sy.MinHeight(captionLineHeight()))
		})

		// 2. Quiet bottom bar: left inline engine trigger | right softened utility icons + crisp CTA
		mdlCol(0, func() {
			fillRow(g.Tight, func() {
				ui.Row().Style(growMin0, sy.Align(sy.Center), sy.Justify(sy.Start)).Children(func() {
					s.installedModelCardEngineTrigger(isRem, m, engines, catM, sub)
				})
				s.installedModelCardActions(isRem, node, m, title, engines, homepages, sub, runSvc, remRun, pending)
			}).Style(sy.MinHeight(t.Control.MD))
		}, wFill, mdlGrow1, mdlJustEnd).Key("installed-card-footer-" + cardKey)
	})
}
func (s *viewState) installedModelMoreItemsUnified(isRem bool, node core.NodeSnapshot, m mdlModel, title string, engines modelEngineChoices, homepages []modelHomepageLink, sub modelStandaloneSubrow, pending *pendingAssetDelete) (items []moreMenuItem) {
	mdlWhen(!isRem, func() {
		act := mdlActStates[sub.rowState]
		mdlAddIf(&items, act && sub.endpoint != "", moreMenuItem{Label: tr("engine.action.copy_endpoint"), Icon: remixicon.Copy, OnClick: func() { s.copyServiceEndpoint(sub.svc) }})
		mdlAddIf(&items, act && sub.webOK, moreMenuItem{Label: tr("common.action.open_web_ui"), Icon: remixicon.ExternalLink, OnClick: func() { s.openEngineWebUI(sub.webURL) }})
		mdlAddIf(&items, sub.logPath != "", moreMenuItem{Label: tr("common.action.open_log"), Icon: remixicon.FileText, OnClick: func() { s.openEngineCardLog(sub.logPath) }})
	})
	firstSec := len(items) > 0
	addM := func(ok bool, it moreMenuItem) {
		mdlWhen(ok, func() { it.DividerBefore, firstSec, items = firstSec, false, append(items, it) })
	}
	addM(m.Path != "" && !isRem, moreMenuItem{Label: tr("models.card.open_dir_action"), Icon: remixicon.FolderOpen, Disabled: s.busy, OnClick: func() { s.revealAsset("model", m.Name) }})
	addM(m.Path != "", moreMenuItem{Label: tr("models.card.copy_path"), Icon: remixicon.Copy, OnClick: func() { s.copyToClipboardKeys(m.Path, "common.copied", "common.copy_failed") }})
	addM(m.Available && len(engines.ready)+len(engines.install) >= 2, moreMenuItem{Label: tr("models.card.compare"), Icon: remixicon.Cpu, OnClick: func() { s.modelLibrary.compareKey, s.modelLibrary.compareOpen = s.modelEngineKey(m), true }})
	mdlWhen(!isRem && m.Available && len(engines.ready) > 0, func() {
		eng, _ := s.cardEngine(m, engines)
		ref := engines.speed(eng).ReportRef
		addM(ref != "", moreMenuItem{Label: tr("common.action.view_report"), Icon: remixicon.FileText, OnClick: func() { s.openReport(ref) }})
	})
	mdlEach(homepages, func(l modelHomepageLink) {
		mdlAddIf(&items, l.URL != "", moreMenuItem{Label: pick(l.SourceLabel != "", trf("models.card.homepage_source_label", "source", l.SourceLabel, "name", title), trf("models.card.homepage_label", "name", title)), Icon: remixicon.Globe, OnClick: func() { s.openDownloadURL(title, l.URL) }})
	})
	dt, nid := assetDeleteTarget{kind: "model", name: m.Name, path: m.Path, format: m.Format, sizeBytes: m.SizeBytes}, node.Record.NodeID
	del := pick(isRem, func() { s.openRemoteDeleteConfirm(pending, nid, "model", title, m.Path, m.DeletePath, m.SizeBytes) }, func() { s.openDeleteConfirm(pending, dt) })
	mdlAddIf(&items, m.Deletable, moreMenuItem{Label: pick(isRem, tr("nodes.lib.delete_remote_asset"), trf("models.action.delete_label", "name", m.Name)), Icon: remixicon.Trash, Danger: true, Disabled: pick(isRem, !node.Online || s.busy, s.busy || pending.inspecting), DividerBefore: len(items) > 0, OnClick: del})
	return
}
func (s *viewState) modelEvidenceFor(name string) (core.ModelEvidenceSummary, bool) {
	sum, ok := s.modelEvidence[core.NormalizeModelEvidenceKey(name)]
	return sum, len(s.modelEvidence) > 0 && core.NormalizeModelEvidenceKey(name) != "" && ok && sum.Best != nil
}
func (s *viewState) bestSpeedForService(svc core.EngineState) (*core.EngineSpeedRecord, bool) {
	cands, wantEng, sv, evP := appendNonEmpty(nil, mdlTrim(svc.ModelName), mdlTrim(svc.Model)), core.NormalizeEvidenceEngineKey(cmp.Or(mdlTrim(svc.Family), mdlTrim(svc.EngineName), mdlTrim(svc.Adapter))), s.service, &s.modelEvidence
	mdlAsync(s, len(cands) > 0 && *evP == nil && sv != nil && !s.modelEvidenceLoading, func() { s.modelEvidenceLoading = true }, func() mdlEvMap { ev := sv.ModelBenchmarkEvidence(); mdlInitMap(&ev); return ev }, func(ev mdlEvMap) { s.modelEvidenceLoading = false; mdlWhen(*evP == nil, func() { *evP = ev }) })
	for _, m := range cands {
		if sum, ok := s.modelEvidenceFor(m); ok {
			r, rok := mdlFind(sum.ByEngine, func(r core.EngineSpeedRecord) bool {
				return wantEng != "" && core.NormalizeEvidenceEngineKey(r.Engine) == wantEng
			})
			return pick(wantEng == "", mdlPtr(*sum.Best), pick(rok, &r, (*core.EngineSpeedRecord)(nil))), wantEng == "" || rok
		}
	}
	return nil, false
}
func serviceMemoryDisplay(st core.EngineState) string {
	gb, m, ok := core.ServiceMemoryUsage(st)
	return pick(!ok, "—", trf(pick(m, "services.card.metric.memory_measured", "services.card.metric.memory_estimated"), "gb", mdlFmt("%.1f", gb)))
}
func exclusivityBadge(status string) {
	s, k := mdlTrim(status), pick(mdlTrim(status) == core.ExclusivityExclusive, mdlSS, mdlSW)
	mdlWhen(s == core.ExclusivityExclusive || s == core.ExclusivityExternal, func() { inlineBadge(tr("reports.exclusivity."+s), k, badgeOptions{Size: mdlSM}) })
}
func fetchRemoteReportExclusivity(svc *core.Service, nid, rid string) string {
	return cmp.Or(mdlCond(svc != nil, func() string {
		m, err := svc.RemoteReportMetadata(nid, rid)
		return pick(err == nil, mdlTrim(m.Exclusivity), "")
	}), core.ExclusivityUnknown)
}
func (s *viewState) reportExclusivity(ref string) string {
	ref = mdlTrim(ref)
	if nid, rid, rem := remoteReportReferenceParts(ref); rem {
		if r, ok := mdlFind(s.reportSummaries(), func(r core.UnifiedReportSummary) bool { return r.ReportRef == ref && mdlTrim(r.Exclusivity) != "" }); ok {
			return r.Exclusivity
		}
		sv, load, excl := s.service, &s.nodes.remoteReportExclLoading, &s.nodes.remoteReportExclusivities
		c, has := (*excl)[ref]
		mdlAsync(s, !has && sv != nil && !(*load)[ref], func() { setMap(load, ref, true) }, func() string { return fetchRemoteReportExclusivity(sv, nid, rid) }, func(st string) { delete(*load, ref); setMap(excl, ref, st) })
		return pick(has, c, cmp.Or((*excl)[ref], core.ExclusivityUnknown))
	}
	b := filepath.Base(ref)
	return pick(ref == "", core.ExclusivityUnknown, cmp.Or(mdlTrim(s.reportExclusivities[ref]), pick(b != "" && b != "." && b != "/", mdlTrim(s.reportExclusivities[b]), ""), core.ExclusivityUnknown))
}
func displayEngineUpdateVersion(e core.EngineAsset, raw string) string {
	trm := mdlTrim(raw)
	return pick(trm == "", "", cmp.Or(core.EngineDisplayVersion(mdlEng{Name: e.Name, Family: e.Family, Distribution: e.Distribution, Backend: e.Backend, Version: trm}), trm))
}
func (s *viewState) pendingEngineUpdate(e mdlEng) (u core.EngineUpdateInfo, raw string, rep, ok bool) {
	u, ok = s.activeEngineUpdateMap()[e.Name]
	return u, mdlTrim(u.LatestVersion), u.IsComponentRepairOnly(), ok && u.HasUpdate && !u.LatestInstalled && (u.IsComponentRepairOnly() || mdlTrim(u.LatestVersion) != "")
}
func (s *viewState) renderEngineUpdateBadge(e core.EngineAsset) {
	upd, raw, rep, ok := s.pendingEngineUpdate(e)
	mdlWhen(ok, func() {
		disp := displayEngineUpdateVersion(e, raw)
		aLbl, uLbl, tip := pick(rep, tr("models.engine.repair_needed"), trf("models.engine.update_available", "version", disp)), tr(pick(rep, "models.engine.action.repairing", "models.engine.action.updating")), pick(rep, strings.Join(upd.MissingComponents, ", "), pick(disp != raw, raw, ""))
		mw, st := sy.MinWidth(dotBadgeMinWidth(mdlDetailSz(), 2*design.TokensOf().Space.Rel.Tight+2, aLbl, trf("models.engine.update_available", "version", "v0.0.00"), uLbl)), pick(rep, mdlSW, mdlSI)
		onAct, onUpd := func() { inlineBadge(uLbl, mdlSA, badgeOptions{Size: mdlSM, Live: true}).Style(mw) }, func() { mdlTipVis(inlineBadge(aLbl, st, badgeOptions{Size: mdlSM}).Style(mw), tip) }
		boxOf(func() { mdlIf(s.activeEngineUpdateTaskActive(e, upd), onAct, onUpd) }, mdlNoShr, mdlSelfC, collapseTransition()).Key("eng-update-badge-" + e.Name)
	})
}
func (s *viewState) renderEngineUpdateAction(e core.EngineAsset) {
	upd, raw, rep, ok := s.pendingEngineUpdate(e)
	mdlWhen(ok, func() {
		uLbl := pick(rep, trf("models.engine.action.repair_label", "name", e.Name, "components", strings.Join(upd.MissingComponents, ", ")), trf("models.engine.action.update_label", "name", e.Name))
		tLbl, act, oneC, hint := pick(!rep && raw != "", trf("models.engine.action.update_to_label", "name", e.Name, "version", raw), uLbl), s.activeEngineUpdateTaskActive(e, upd), upd.CanOneClickUpdate(), mdlTrim(upd.HintCommand) != ""
		tip := tr(pick(act, pick(rep, "models.engine.action.repairing", "models.engine.action.updating"), pick(oneC, pick(rep, "models.engine.action.repair_components", "models.engine.action.one_click_update"), pick(hint, "models.engine.action.copy_update_cmd", "models.engine.action.update"))))
		remUpd := func() {
			st := s.remoteEngineUI()
			mdlDo(mdlFn(mdlTrim(upd.ReleaseID) != "", func() { st.selectedRelease[upd.Family] = upd.ReleaseID }), func() { delete(st.selectedBuild, upd.Family) })()
			s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath, s.nodes.remoteEngineDetails = true, pick(e.Deletable, e.Path, ""), upd.Family
		}
		onClk := s.withNotify(pick(oneC, func() { s.updateActiveEngine(e, upd) }, pick(hint, func() { s.copyDownloadText(tr("downloads.copy_subject.install_cmd"), upd.HintCommand) }, pick(upd.Source == "remote" && mdlTrim(upd.ReleaseID) == "" && mdlTrim(upd.ReleaseURL) != "", func() { s.openDownloadURL(e.Name, upd.ReleaseURL) }, pick(s.remoteView(), remUpd, func() { s.triggerEngineUpdate(e, upd) })))))
		boxOf(func() {
			btn := outlineIconButton(pick(!act && !oneC && hint, remixicon.Copy, remixicon.CircleArrowUp), tip).Label(uLbl).Description(tLbl).Disabled(act || s.busy || !s.activeNodeOnline())
			mdlWhen(!act, func() { btn.OnClick(onClk) })
		}, mdlNoShr, mdlSelfC).Label(tip)
	})
}
func (s *viewState) triggerEngineUpdate(e mdlEng, upd core.EngineUpdateInfo) {
	famID := cmp.Or(mdlTrim(e.Family), inferEngineAssetFromText("", e.Name, "").Family)
	fam, ok := s.engineCatalogRegistry().FamilyByID(famID)
	st, plat := s.ensureDownloadsUI(), s.downloadsHostPlatform()
	hRels := fam.ReleasesForPlatform(plat, false)
	hRels = pick(len(hRels) > 0, hRels, fam.Releases)
	if !ok || len(hRels) == 0 {
		s.openLocalEngineWizard(famID)
		return
	}
	wID, wVer, rel, hit := mdlTrim(upd.ReleaseID), cmp.Or(mdlTrim(upd.ReleaseVersion), mdlTrim(upd.LatestVersion)), core.EngineRelease{}, false
	for _, list := range [][]core.EngineRelease{hRels, fam.Releases} {
		r1, ok1 := mdlFind(list, func(r core.EngineRelease) bool { return wID != "" && r.ID == wID })
		r2, ok2 := mdlFind(list, func(r core.EngineRelease) bool { return wVer != "" && strings.EqualFold(mdlTrim(r.Version), wVer) })
		mdlWhen(!hit && (ok1 || ok2), func() { rel, hit = pick(ok1, r1, r2), true })
	}
	mdlWhen(!hit, func() { rel = resolveEngineRelease(st.selectedRelease[fam.ID], hRels) })
	mdlWhen(rel.Channel != core.ReleaseStable && rel.Channel != core.ReleaseLatest, func() { st.drawerStableOnly = false })
	st.selectedRelease[fam.ID], st.selectedBuild[fam.ID] = rel.ID, ""
	b := pickEngineBuildForPlatform(st, fam.ID, rel, plat)
	st.openEngineDrawer(fam.ID, rel.ID, b.Platform, b.ID)
}
func (st *modelLibraryUIState) normalizeInstalledEngineFilter() string {
	return pick(st == nil, "all", mdlCond(st != nil, func() string {
		st.installedEngineFilter = cmp.Or(mdlTrim(st.installedEngineFilter), "all")
		mdlWhen(st.installedEngineFilter == "all", func() { st.installedEngineName = "" })
		return st.installedEngineFilter
	}))
}
func (st *modelLibraryUIState) syncInstalledQuery() {
	mdlWhen(st.installedQuery != st.installedLastQuery, func() { st.installedLastQuery = st.installedQuery })
}
func modelCardPageSize(cols int) int { return pick(cols >= 3, 6, 4) }
func paginateModelSlice[T any](items []T, page *int, pageSize int) ([]T, int, int) {
	return paginateSlice(items, page, pick(pageSize <= 0, 4, pageSize))
}
func installedModelMatchesEngine(m mdlModel, fam, def string, engs []mdlEng) bool {
	return fam == "" || fam == "all" || (m.Available && pick(len(engs) > 0, slices.ContainsFunc(engs, func(e mdlEng) bool { return core.CompatibleStandaloneEngine(m, e) }), pick(fam == "llama-cpp", m.Format == "gguf", core.CompatibleStandaloneEngine(m, mdlEng{Family: fam, Backend: def}))))
}
func (s *viewState) renderInstalledEngineSelect(models []core.ModelAsset) {
	act, dw, ml := s.modelLibrary.normalizeInstalledEngineFilter(), s.activeTargetIsDarwin(), &s.modelLibrary
	fams := retainSlice(catalogEngineFilterOrder, func(f string) bool {
		engs, _ := s.resolveFilterEngines(f, "")
		def := uninstalledEngineBackend(f, "", dw)
		return f == act || slices.ContainsFunc(models, func(m mdlModel) bool { return installedModelMatchesEngine(m, f, def, engs) })
	})
	renderEngineFilterSelect("installed-engine-select", fams, &ml.installedEngineFilter, func(string) { ml.installedEngineName = "" })
}
func (s *viewState) filterInstalledModelsWithEngine(models []core.ModelAsset, query, fam, engName string) []core.ModelAsset {
	fam, src, q := cmp.Or(mdlTrim(fam), "all"), s.modelLibrary.normalizeInstalledSourceFilter(), strings.ToLower(mdlTrim(query))
	if fam == "all" && src == installedSourceAll && q == "" {
		return models
	}
	engs, def := []mdlEng(nil), mdlCond(fam != "all", func() string { return uninstalledEngineBackend(fam, "", s.activeTargetIsDarwin()) })
	mdlWhen(fam != "all", func() { engs, _ = s.resolveFilterEngines(fam, engName) })
	return retainSlice(models, func(m mdlModel) bool {
		if !installedModelMatchesSource(m, src) {
			return false
		}
		if okM := fam == "all" || installedModelMatchesEngine(m, fam, def, engs); !okM || q == "" {
			return okM
		}
		ps := []string{m.Name, modelLabel(m), m.Format, core.ModelFormatLabel(m.Format), m.Architecture, formatModelBrandArch(m.Architecture), inferModelQuantBadge(m.Name), m.Path, modelSourceDisplayLabel(m)}
		if e, ok := s.matchCatalogEntryForModel(m); ok {
			ps = append(ps, e.Publisher, e.Parameters, e.Quantization, e.Summary, modelCatalogEngineLabel(e))
		}
		return strings.Contains(strings.ToLower(strings.Join(ps, " ")), q)
	})
}
func (s *viewState) filterInstalledModels(models []core.ModelAsset, q string) []core.ModelAsset {
	return s.filterInstalledModelsWithEngine(models, q, s.modelLibrary.normalizeInstalledEngineFilter(), s.modelLibrary.installedEngineName)
}
func renderModelCardGrid(key string, cols int, buildCards func()) {
	t, slot := design.TokensOf(), mdlFillCol(0, nil).Key(key+"-slot")
	perW := max(float32(220), (containerWidth(slot, 0)-t.Space.Rel.Group*float32(max(0, cols-1)))/float32(max(1, cols)))
	slot.Children(func() {
		gridCols(cols, t.Space.Rel.Group).Key(key).Children(func() { withContainerWidthHint(perW, buildCards) })
	})
}
func renderPaginatedModelGrid(o paginatedModelGridOpts, buildCards func()) {
	t, slot := design.TokensOf(), mdlFillCol(0, nil).Key(o.key+"-slot")
	st, mw := pageWindowState("paginated-grid-h-"+o.key, func() paginatedGridHeightState { return paginatedGridHeightState{} }), slot.LayoutBounds().W
	mdlDo(mdlFn(st.lastScopeKey != o.scopeKey || st.lastCols != o.cols || (st.lastMeasuredW > 0 && mw > 0 && math.Abs(float64(mw-st.lastMeasuredW)) > 16), func() { st.fullPageH, st.lastPageWasFull = 0, false }), mdlFn(mw > 0, func() { st.lastMeasuredW = mw }))()
	st.lastScopeKey, st.lastCols = o.scopeKey, o.cols
	perW := max(float32(220), (containerWidth(slot, 0)-t.Space.Rel.Group*float32(max(0, o.cols-1)))/float32(max(1, o.cols)))
	slot.Children(func() {
		body := mdlFillCol(0, nil).Key(o.key + "-body")
		mdlIf(o.totalPages > 1, func() {
			mdlWhen(st.lastPageWasFull && body.LayoutBounds().H > st.fullPageH, func() { st.fullPageH = body.LayoutBounds().H })
			mdlStyle(slot, st.fullPageH > 0, sy.MinHeight(st.fullPageH))
			st.lastPageWasFull = o.pageItemsCount == o.pageSize
		}, func() { st.fullPageH, st.lastPageWasFull = 0, false })
		body.Children(mdlDo(o.header, func() {
			gridCols(o.cols, t.Space.Rel.Group).Key(o.key).Children(func() { withContainerWidthHint(perW, buildCards) })
		}))
	})
}
func modelCardSearchControl(key string, query *string, ph string) ui.Element {
	t, availW := design.TokensOf(), estimatedContentWidth()
	in, c, phW := t.Space.Inset, t.Color, cachedMeasureTextWidth(ph, t.Type.Body, 0, false)
	targetW := max(float32(236), min(float32(340), phW+72))
	host := ui.Box().Style(sy.Width(targetW), mdlFullW, mdlNoShr).Key(key)
	hostW := min(containerWidth(host, pick(availW > 0 && availW < targetW, availW, targetW)), pick(availW > 0, availW, float32(1e9)))
	return host.Children(func() {
		sig, clrL := bindSignal(query, false), tr("models.search.clear")
		clrQ, boxS := func() { *query = ""; sig.Set(""); notifyActiveView() }, sy.Of(mdlFill, sy.Padding(in.ControlY, t.Space.Scale.S8, in.ControlY, t.Space.Scale.S9))
		studioTextBox(query, design.TextBoxOptions{Placeholder: pick(hostW > 0 && phW+70 > hostW, tr("common.select.search_placeholder"), ph), LeadingIcon: remixicon.Search(), OnSubmit: notifyActiveView}).Style(boxS).Label(ph).OnShortcut(0, ui.KeyEscape, func() { mdlWhen(sig.Peek() != "", clrQ) })
		clrS, xBtn := sy.Of(sy.Position(sy.Absolute), sy.Top(0), sy.Bottom(0), sy.Right(7), sy.Justify(sy.Center)), func() { mdlHoverXBtn(key+"-clear", clrL+" · "+ph, clrL, 20, 12, c.Sunken, c.FgSecondary, false, clrQ) }
		ui.Show(func() bool { return mdlTrim(sig.Get()) != "" }, func() { rowOf(0, xBtn, clrS).PassThrough(true) })
	})
}
func modelCardSearchNoMatch(onClear func()) {
	emptyGuideCard(emptyGuideOptions{Icon: remixicon.FileSearch, Title: tr("models.search.no_match_title"), Description: tr("models.search.no_match_desc"), Surface: emptySunken, Action: func() { mdlWhen(onClear != nil, func() { ghostButton(tr("models.search.clear")).OnClick(onClear) }) }})
}
func modelCardPaginationBar(key string, page *int, totalPages, totalCount int) {
	mdlRev(key+"-wrap", totalPages > 1, func() {
		t, cur := design.TokensOf(), min(max(0, *page), totalPages-1)
		g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
		*page = cur
		scope, status := tr(pick(strings.Contains(key, "catalog"), "library.section.catalog_models", pick(strings.Contains(key, "recommended"), "models.recommended.more_heading", "models.section.installed_models"))), trf("models.pagination.status", "page", cur+1, "totalPages", totalPages, "count", totalCount)
		baseS, ellS := sy.Of(sy.MinWidth(t.Control.SM), sy.MinHeight(t.Control.SM), sy.Padding(0, in.ControlCompact), sy.Radius(t.Radius.SM), mdlCtrAll), sy.Of(sy.MinWidth(18), sy.MinHeight(t.Control.SM), mdlCtrAll)
		actTS, idlTS := sy.Of(sy.FontSize(ty.Caption), mdlTnum, mdlOneLn, sy.TextColor(c.FgPrimary), sy.FontWeight(sy.Bold)), sy.Of(sy.FontSize(ty.Caption), mdlTnum, mdlOneLn, sy.TextColor(c.FgSecondary), sy.GroupHover(sy.TextColor(c.FgPrimary)), sy.GroupPressed(sy.TextColor(c.FgPrimary)))
		hWrap(g.Tight, func() {
			mdlDo(func() { captionNum(status) }, func() { mdlGrow() })()
			tipRow(g.Atomic, func() {
				compactPaginationIconButton(remixicon.ArrowLeft, tr("models.pagination.prev")).Label(tr("models.pagination.prev") + " · " + scope).Disabled(cur == 0).OnClick(notifyClick(func() { *page = cur - 1 }))
				pages, st, en := []int{0}, pick(totalPages <= 7, 1, min(max(1, cur-1), max(1, totalPages-4))), pick(totalPages <= 7, totalPages-2, max(min(totalPages-2, cur+1), min(3, totalPages-2)))
				mdlAddIf(&pages, st > 1, -1)
				for i := st; i <= en; i++ {
					pages = append(pages, i)
				}
				mdlAddIf(&pages, en < totalPages-2, -1)
				for si, idx := range append(pages, totalPages-1) {
					if idx < 0 {
						boxOf(func() { tertiaryCaption("…").Style(mdlOneLn) }, ellS).Key(key + "-ell-" + strconv.Itoa(si))
						continue
					}
					act, ps, tgt := idx == cur, strconv.Itoa(idx+1), idx
					btn := ui.Box().Style(baseS, styleIf(act, border1(c.Accent), sy.Background(c.AccentSubtleBg))).Key(key + "-p-" + strconv.Itoa(idx)).Role(ui.RoleButton).Focusable().AccessSelected(act).Label(trf("models.pagination.page_btn_label", "page", idx+1) + " · " + scope)
					mdlWhen(!act, func() { mdlHoverBg(btn.Group(), sy.Transparent) })
					ta, bw := pick(act, actTS, idlTS), sy.MinWidth(boldStableWidth(ps, ty.Caption))
					btn.Children(func() { boxOf(func() { ui.Text(ps).Style(ta) }, bw, centerXY) }).OnClick(notifyClick(func() { *page = tgt }))
				}
				compactPaginationIconButton(remixicon.ArrowRight, tr("models.pagination.next")).Label(tr("models.pagination.next") + " · " + scope).Disabled(cur >= totalPages-1).OnClick(notifyClick(func() { *page = cur + 1 }))
			}, mdlWrap)
		}).Key(key).Style(sy.Padding(in.ControlY, 0, 0, 0))
	})
}
func isEngineDownloadKind(k string) bool              { return core.IsEngineDownloadKind(k) }
func downloadDisplayName(t core.DownloadTask) string  { return cmp.Or(t.DisplayName, t.OutName) }
func downloadStateKind(state string) design.StateKind { return downloadStateKinds[state] }
func formatDownloadBytes(v int64) string {
	return pick(v >= 1<<30, mdlFmt("%.2f GiB", float64(v)/(1<<30)), pick(v >= 1<<20, mdlFmt("%.2f MiB", float64(v)/(1<<20)), pick(v >= 1<<10, mdlFmt("%.1f KiB", float64(v)/(1<<10)), mdlFmt("%d B", v))))
}
func formatDownloadETA(sec float64) string {
	t := int64(math.Round(sec))
	return pick(math.IsNaN(sec) || math.IsInf(sec, 0) || sec < 1, mdlTR("downloads.eta.almost_done"), pick(t < 60, mdlFmt("%02ds", t), pick(t < 3600, mdlFmt("%dm %02ds", t/60, t%60), mdlFmt("%dh %02dm", t/3600, (t%3600)/60))))
}
func downloadStageLabel(stage string) string {
	return pick(stage == "downloading", mdlTR("common.state.downloading"), mdlCond(stage != "downloading", func() string { m, _ := l10nLookupPrefix("", "downloads.stage.", stage); return m }))
}
func renderDownloadIconAndDot(dotKey, kind, hint, stage, _ string, spin bool, prog float64) {
	t := design.TokensOf()
	pick(kind == "engine" || kind == "engine_update", engineIconBox, modelIconBox)(hint, 22, t.Radius.XS)
	actC := t.Color.Active.Solid
	f1, f2 := func() { design.DotProgressMorph(dotKey, dots.PatternScan, 0, 14, actC, "") }, func() { design.DotProgressRing(dotKey, prog, 14, actC, "") }
	mdlWhen(spin, func() {
		centeredSlot(14, 14, pick(stage == "verifying" || stage == "verifying_installation", f1, f2))
	})
}
func (s *viewState) downloadsView(scope downloadsScope) {
	var ranked []mdlRankedDL
	for i, tk := range s.downloads {
		mdlAddIf(&ranked, !s.isDownloadDismissed(tk) && scope.includes(tk.Kind), mdlRankedDL{tk, pick(tk.State == "downloading", 0, pick(tk.State == "failed" && !s.downloadResolved(tk, i), 1, 2))})
	}
	mdlIf(len(ranked) == 0, func() { ui.Text(tr("downloads.tasks.empty")) }, func() {
		ek := func(k string) int { return pick(isEngineDownloadKind(k), 0, 1) }
		slices.SortStableFunc(ranked, func(a, b mdlRankedDL) int {
			return cmp.Or(cmp.Compare(a.p, b.p), cmp.Compare(ek(a.t.Kind), ek(b.t.Kind)))
		})
		staggerColumn("downloads-task-list", 0, func(items *design.StaggerList) {
			for i, it := range ranked {
				items.Item("dl-task-"+cmp.Or(it.t.TaskId, mdlFmt("idx-%d-%s", i, it.t.OutName)), mdlDo(mdlFn(i > 0, mdlDiv), func() { s.downloadTaskCard(it.t) }))
			}
		})
	})
}
func (s *viewState) downloadTaskCard(tk core.DownloadTask) {
	if isGuidedInstallTask(tk) {
		s.polystrataDownloadTaskCard(tk)
		return
	}
	t, loc := design.TokensOf(), design.ContextLocale()
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	kind := tr(pick(tk.Kind == "engine", "common.engine", pick(tk.Kind == "engine_update", "downloads.kind.engine_update", "common.model")))
	indet := (tk.Kind == "engine" && tk.TotalBytes == nil && tk.DownloadedBytes == 0 && tk.BytesPerSecond == nil && tk.Stage == "") || tk.Kind == "engine_update"
	meta, cStore := downloadTaskMetaLine(tk, indet), cancellingDownloadsStore()
	mdlWhen(terminal(tk.State), func() { cStore.set(tk.TaskId, false) })
	cancelling := !terminal(tk.State) && cStore.has(tk.TaskId)
	bState, sMinW := pick(cancelling, "cancelling", tk.State), dotBadgeMinWidth(mdlDetailSz(), 2*g.Tight+2, stateLabelFor(loc, "downloading"), stateLabelFor(loc, "cancelling"), stateLabelFor(loc, "done"), stateLabelFor(loc, "failed"), stateLabelFor(loc, "cancelled"), stateLabelFor(loc, "queued"))
	fromHF, hfOnly, _ := modelDownloadSourceState(tk)
	directHF, name, pVal, pLbl := tk.Kind == "model" && fromHF && effectiveHFMirrorMode(s.settings) != hfMirrorOff, downloadDisplayName(tk), progressValue(tk.DownloadedBytes, tk.TotalBytes), tr("downloads.progress.download_label")
	hint, prog := pick(tk.Kind != "engine" && tk.Kind != "engine_update", name+" "+tk.OutName, name), pick(!indet && tk.TotalBytes != nil, pVal, -1.0)
	mdlCol(g.Tight, func() {
		downloadTaskHeaderRow("dl-hdr-"+tk.TaskId, downloadTaskStackWidth, func() {
			downloadTaskLead("dl-dots-"+tk.TaskId, tk.Kind, hint, tk.Stage, tk.State, tk.State == "downloading", prog, name, ty.Caption)
			smBadge(kind, mdlSN, badgeOutline)
			mdlWhen(hfOnly, renderHuggingFaceOnlyBadge)
			smBadge(stateLabel(bState), downloadStateKind(bState), badgeSoft).Style(sy.MinWidth(sMinW))
		}, func() { s.downloadActions(tk, cancelling, cStore) })
		mS := sy.Of(mdlTnum, mdlOneLine)
		hRow(0, mdlDo(mdlFn(meta != "", func() { mdlIfTip(mdlTxt(meta, ty.ShellLabel, 400, c.FgSecondary, mS), meta, ty.ShellLabel) }))).Style(mdlMin0, sy.MinHeight(shellLabelLineHeight()))
		mdlRev("dl-progress-"+tk.TaskId, tk.State == "downloading" && tk.TotalBytes != nil, func() { progressBar(pVal, pLbl).Style(sy.Height(4)) })
		mdlRev("dl-error-"+tk.TaskId, tk.Error != nil, func() {
			e, pk := s.downloadErrorForTask(tk)
			s.downloadErrorViewWithOptions(e, true, directHF, pk, s.modelDownloadErrorHint(tk))
		})
		s.modelDownloadSourceGuidance(tk)
	}, mdlFill, sy.Padding(in.NestedY, 0)).Key(tk.TaskId)
}
func (s *viewState) downloadTaskInCurrentWorkspace(tk core.DownloadTask) bool {
	root, ws := emptyText(s.settings.Effective.ModelsRoot), emptyText(s.settings.Effective.WorkspaceRoot)
	if tk.Kind == "engine" || tk.Kind == core.ManagedStrataInstallMode {
		root = pick(s.service != nil && s.service.BoundPaths() != nil, mdlCond(s.service != nil && s.service.BoundPaths() != nil, func() string { return s.service.BoundPaths().Engines }), pick(ws != "", filepath.Join(ws, "engines"), ""))
	}
	_, err := core.Resolve(root, tk.OutDir)
	return tk.Kind == "polystrata" || tk.Kind == "polystrata_model" || root == "" || tk.OutDir == "" || (filepath.IsAbs(tk.OutDir) && err == nil)
}
func (s *viewState) downloadRetryActive(tk core.DownloadTask) bool {
	pK := tk.Kind == "polystrata" || tk.Kind == "polystrata_model" || tk.Kind == core.ManagedStrataInstallMode
	return slices.ContainsFunc(s.downloads, func(o core.DownloadTask) bool {
		return o.TaskId != tk.TaskId && o.State == "downloading" && ((pK && (o.Kind == "polystrata" || o.Kind == "polystrata_model" || o.Kind == core.ManagedStrataInstallMode)) || (tk.Kind == o.Kind && tk.SourceUrl != "" && tk.SourceUrl == o.SourceUrl && s.downloadTaskInCurrentWorkspace(o)))
	})
}
func (s *viewState) downloadActions(tk core.DownloadTask, cancelling bool, cStore *cancellingDownloadsState) {
	if tk.State == "downloading" || (s.pendingDestructive.kind == string(destructiveCancelDownload) && s.pendingDestructive.id == tk.TaskId) {
		doCancel := func() (string, *mdlErr) {
			_, e := s.service.CancelDownload(tk.TaskId)
			mdlWhen(e != nil, func() { cStore.set(tk.TaskId, false) })
			return mdlTR("downloads.toast.cancel_requested"), e
		}
		s.destructiveDialog(destructiveOption{kind: destructiveCancelDownload, id: tk.TaskId, label: tr("common.action.cancel_download"), confirmLabel: tr("downloads.action.cancel_confirm"), prompt: tr("downloads.action.cancel_prompt"), disabled: s.busy || cancelling}, s.withNotify(func() { cStore.set(tk.TaskId, true); s.workDownload(doCancel) }))
		return
	}
	mdlWhen(tk.State == "done" || tk.State == "failed" || tk.State == "cancelled", func() {
		c, lbl := tk.State == "cancelled", tr("downloads.action.dismiss")
		rLbl, rMsg := tr(pick(c, "downloads.action.resume", "downloads.action.recreate")), mdlTR(pick(c, "downloads.toast.resumed", "downloads.toast.recreated"))
		retryMeta := s.downloadOriginMetaForTaskID(tk.TaskId)
		if retryMeta.origin == downloadOriginUnknown {
			retryMeta = s.currentDownloadOriginMeta()
		}
		doRetry := func() (string, *mdlErr) {
			nt, e := s.service.RetryDownload(tk.TaskId)
			if e == nil && nt.TaskId != "" {
				s.recordDownloadOriginMeta(nt.TaskId, retryMeta)
			}
			return rMsg, e
		}
		goR := s.withNotify(func() { s.workDownload(doRetry) })
		rBtn := mdlFn(tk.Kind != "engine_update", func() { button(rLbl).Disabled(s.busy || s.downloadRetryActive(tk)).OnClick(goR) })
		mdlIf(tk.State == "done", func() { s.renderDownloadCompletionAction(tk) }, rBtn)
		outlineIconButton(remixicon.X, lbl).Label(lbl + " · " + downloadDisplayName(tk)).OnClick(s.withNotify(func() { s.dismissDownloadTask(tk) }))
	})
}
func readLogTail(p string, maxB int64) string {
	info, err := os.Lstat(p)
	if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() <= 0 || maxB <= 0 {
		return ""
	}
	if f, err := os.Open(p); err == nil {
		defer f.Close()
		off, buf := max(int64(0), info.Size()-maxB), make([]byte, min(info.Size(), maxB))
		n, rErr := f.ReadAt(buf, off)
		for buf = buf[:n]; off > 0 && len(buf) > 0 && !utf8.Valid(buf[:1]) && !utf8.RuneStart(buf[0]); buf = buf[1:] {
		}
		return pick(n == 0 || (rErr != nil && rErr != io.EOF), "", mdlTrim(string(buf)))
	}
	return ""
}
func downloadDismissSignature(t core.DownloadTask) string {
	return t.State + "\x00" + mdlCond(t.Error != nil, func() string { return t.Error.Code + "\x00" + t.Error.Message })
}
func (s *viewState) isDownloadDismissed(t core.DownloadTask) bool {
	return t.TaskId != "" && terminal(t.State) && len(s.dismissedDownloadIDs) > 0 && s.dismissedDownloadIDs[t.TaskId] == downloadDismissSignature(t)
}
func (s *viewState) dismissDownloadTask(t core.DownloadTask) {
	mdlWhen(t.TaskId != "" && terminal(t.State), func() { setMap(&s.dismissedDownloadIDs, t.TaskId, downloadDismissSignature(t)) })
}
func renderDownloadLogSnippet(c, b string) { diagnosticLogBlock("dl-log-"+c, c, b, false) }
func enrichDownloadFeedbackError(e *mdlErr, snip string) *mdlErr {
	if trm := mdlTrim(snip); e != nil && trm != "" && mdlTrim(stringDetail(e.Details, "log_tail")) == "" && mdlTrim(stringDetail(e.Details, "output_tail")) == "" {
		cp := *e
		cp.Details = maps.Clone(e.Details)
		setMap(&cp.Details, "log_tail", any(trm))
		return &cp
	}
	return e
}
func (s *viewState) downloadErrorForTask(t core.DownloadTask) (*mdlErr, string) {
	if lp := mdlTrim(emptyText(t.LogPath)); t.Error != nil && lp != "" {
		en := enrichDownloadFeedbackError(t.Error, s.readDownloadLogSnippet(t.TaskId, lp))
		return en, pick(mdlTrim(stringDetail(en.Details, "log_tail")) == "" && mdlTrim(stringDetail(en.Details, "output_tail")) == "", downloadLogTailKey(t.TaskId, lp), "")
	}
	return t.Error, ""
}

type downloadErrorHint struct {
	text, actionLabel, ariaLabel string
	onAction                     func()
}

func renderDownloadErrorSurface(key string, topLeft, topRight, body func()) {
	t, sc := design.TokensOf(), design.StateScale(mdlSD)
	g, in := t.Space.Rel, t.Space.Inset
	col := ui.Column().Key(key).Style(mdlFill0, sy.Gap(g.Tight), sy.Padding(in.NestedY, in.NestedX), sy.Radius(t.Radius.Control))
	hcBorderOr(col, t.Radius.Control, sc.Solid, sc.SubtleBg, sc.Border)
	col.Children(func() {
		ui.Row().Style(mdlFill0, sy.Align(sy.Center), sy.Wrap(true), sy.Gap(g.Tight)).Children(func() {
			ui.Row().Style(mdlGrow0, sy.MinWidth(180), sy.Align(sy.Start), sy.Gap(g.Tight)).Children(func() {
				boxOf(func() { svgGlyph(remixicon.CircleAlert, 16, semanticAccentColor(sc)) }, noShrink)
				ui.Column().Style(mdlGrow0, sy.Gap(g.Atomic)).Children(topLeft)
			})
			design.TooltipGroup(ui.Row().Style(sy.Align(sy.Center), sy.Gap(g.Atomic), sy.Justify(sy.End), mdlFullW, mdlWrap), topRight)
		})
		mdlWhen(body != nil, func() {
			ui.Column().Style(mdlFill0, sy.Gap(g.Tight), sy.PaddingStart(t.Space.Scale.S6)).Children(body)
		})
	})
}

func downloadErrorHasBody(e *mdlErr, matched, hasBlockers bool, shown map[string]bool, hintText string) bool {
	if hasBlockers || hintText != "" {
		return true
	}
	det := mdlTrim(stringDetail(e.Details, "detail"))
	if det == "" && matched && !isBoilerplateErrorMessage(e.Code, e.Message, e.Details) {
		det = mdlTrim(e.Message)
	}
	for _, s := range []string{det, mdlTrim(stringDetail(e.Details, "log_tail")), cmp.Or(mdlTrim(stringDetail(e.Details, "output_tail")), mdlTrim(stringDetail(e.Details, "output")))} {
		if s != "" && !shown[s] {
			return true
		}
	}
	fs := stringDetail(e.Details, "failure_stage")
	for k, val := range e.Details {
		sv, isStr := val.(string)
		if !dlSkipErrorDetailKeys[k] && !(k == "stage" && fs != "" && isStr && sv == fs) {
			return true
		}
	}
	return false
}

func (s *viewState) downloadErrorViewWithOptions(e *mdlErr, showStage, directMirror bool, pendingLogKey string, hint downloadErrorHint) {
	mdlWhen(e != nil, func() {
		t, sc, stage, blk := design.TokensOf(), design.StateScale(mdlSD), mdlTrim(stringDetail(e.Details, "failure_stage")), extractPreflightBlockers(e.Details)
		bC, bL := buildPreflightBlockerIndex(blk)
		msg, matched := resolveDownloadErrorHeadline(e, blk, bC, stage, directMirror)
		lines := collectDownloadErrorLines(e, msg, bC, bL, directMirror)
		shown := make(map[string]bool, len(lines))
		mdlEach(lines, func(l string) { shown[l] = true })
		var bodyFn func()
		if downloadErrorHasBody(e, matched, len(blk) > 0, shown, hint.text) {
			bodyFn = func() {
				s.renderDownloadPreflightBlockers(blk, shown)
				renderDownloadErrorSnippets(e, matched, shown)
				mdlWhen(hint.text != "", func() { secondaryCaption(hint.text).Style(sy.LineHeight(1.45)) })
			}
		}
		renderDownloadErrorSurface("dl-err-box-"+cmp.Or(pendingLogKey, e.Code), func() {
			for i, l := range lines {
				if i == 0 {
					prettyText(l).Style(sy.FontSize(t.Type.Caption), sy.FontWeight(600), sy.TextColor(sc.Fg), sy.LineHeight(1.42))
				} else {
					prettyText(l).Style(sy.FontSize(t.Type.Caption), sy.TextColor(sc.Fg), sy.LineHeight(1.42))
				}
			}
			if showStage && stage != "" {
				prettyText(trf("downloads.error.failure_stage", "stage", downloadFailureStageLabel(stage))).Style(sy.FontSize(t.Type.ShellLabel), sy.TextColor(t.Color.FgSecondary))
			}
		}, func() {
			mdlWhen(hint.actionLabel != "" && hint.onAction != nil, func() {
				btn := outlineButton(hint.actionLabel).OnClick(hint.onAction)
				mdlWhen(hint.ariaLabel != "", func() { btn.Label(hint.ariaLabel) })
			})
			renderErrorFeedbackActionsWithLogKey(s, "", e, msg, pendingLogKey)
		}, bodyFn)
	})
}
func downloadTaskMetaLine(t core.DownloadTask, indet bool) string {
	if indet {
		return mdlTR(pick(t.Kind == "engine_update", "downloads.engine_update.", "downloads.engine_archive.") + pick(t.State == "downloading" || t.State == "done" || t.State == "failed" || t.State == "cancelled", t.State, "unknown"))
	}
	tot, bps, st := mdlDeref(t.TotalBytes), mdlDeref(t.BytesPerSecond), mdlTrim(downloadStageLabel(t.Stage))
	ps := []string{pick(t.TotalBytes != nil, mdlFmt("%s / %s (%.1f%%)", formatDownloadBytes(t.DownloadedBytes), formatDownloadBytes(tot), max(0.0, progressValue(t.DownloadedBytes, t.TotalBytes)*100)), formatDownloadBytes(t.DownloadedBytes))}
	mdlAddIf(&ps, bps > 0, formatRate(bps))
	mdlAddIf(&ps, t.TotalBytes != nil && bps > 0 && t.State == "downloading" && t.DownloadedBytes < tot && (t.Stage == "" || t.Stage == "downloading"), trf("downloads.eta.remaining", "eta", formatDownloadETA(float64(tot-t.DownloadedBytes)/max(bps, 1e-9))))
	mdlAddIf(&ps, st != "" && (t.TotalBytes == nil || (bps <= 0 && t.State == "downloading" && t.Stage != "downloading")), st)
	return strings.Join(ps, "  ")
}
func (s *viewState) renderActiveEngineInstallsBanner() {
	tasks, nid := retainSlice(s.activeDownloads(), func(tk core.RemoteDownloadTask) bool { return !terminal(tk.State) && mdlIsEngineTaskKind(tk.Kind) }), s.activeNodeID()
	mdlRev("models-active-engine-banner-"+nid, len(tasks) > 0, func() {
		t, sc, names, totB, doneB, sumP, pCnt := design.TokensOf(), design.StateScale(mdlSA), make([]string, 0, len(tasks)), int64(0), int64(0), 0.0, 0
		for _, tk := range tasks {
			names = append(names, cmp.Or(mdlTrim(tk.Title), tr("common.engine")))
			mdlDo(mdlFn(tk.TotalBytes > 0, func() { totB, doneB = totB+tk.TotalBytes, doneB+min(tk.DownloadedBytes, tk.TotalBytes) }), mdlFn(tk.Percent != nil, func() { sumP, pCnt = sumP+max(0.0, min(100.0, *tk.Percent)), pCnt+1 }))()
		}
		pct := pick(totB > 0, int(math.Round(max(0.0, min(100.0, float64(doneB)*100/float64(max(int64(1), totB)))))), pick(pCnt > 0, int(math.Round(sumP/float64(max(1, pCnt)))), -1))
		msg, goE := trf("downloads.banner.installing_"+pick(len(tasks) == 1, "engine", "engines")+pick(pct >= 0, "_pct", ""), "count", len(tasks), "names", strings.Join(names, mdlTR("common.list_separator")), "percent", mdlFmt("%d", pct)), s.withNotify(func() { s.selectPage("engines") })
		applyNeutralNoticeStrip(keyRow("models-active-engine-strip-"+nid, t.Space.Rel.Tight, mdlDo(func() { design.DotLoader(dots.PatternSpinner, 13, semanticAccentColor(sc), "").Style(noShrink) }, func() { mdlTxt(msg, t.Type.Caption, 400, t.Color.FgPrimary, mdlTnum, mdlGrow1, sy.MinWidth(180)) }, func() { outlineButton(tr("downloads.banner.view_engines")).OnClick(goE) }), wFill, mdlWrap), sc, false)
	})
}
func cloneBytesPtr(v *int64) *int64 { return pick(v == nil, (*int64)(nil), mdlPtr(mdlDeref(v))) }
func compactAssetBytes(b int64) string {
	return pick(b >= 1<<40, mdlFmt("%.2f TiB", float64(b)/(1<<40)), formatDownloadBytes(b))
}
func engineEligibilityBadgeMinWidth() float32 {
	return dotBadgeMinWidth(mdlDetailSz(), dotBadgeChrome(mdlSM), tr("engine.badge.eligible"), tr("engine.badge.checking"), tr("common.unavailable"), tr("engine.badge.unknown"))
}
func (s *viewState) revealAsset(kind, name string) {
	mdlWhen(s.service != nil, func() { e := s.service.RevealAsset(kind, name); mdlWhen(e != nil, func() { s.submissionFailed(e) }) })
}
func (s *viewState) openRemoteDeleteConfirm(p *pendingAssetDelete, nid, kind, name, ap, dp string, sz *int64) {
	*p = pendingAssetDelete{open: true, seq: p.seq + 1, nodeID: nid, kind: kind, name: name, path: ap, displayPath: cmp.Or(mdlTrim(dp), ap), scope: "standard", reclaimableBytes: cloneBytesPtr(sz)}
}
func (s *viewState) openDeleteConfirm(pending *pendingAssetDelete, tgt assetDeleteTarget) {
	mdlWhen(!pending.inspecting, func() {
		seq, scope := pending.seq+1, pick(tgt.kind == "model" && tgt.format == "strata_pack", "polystrata_model", pick(tgt.kind == "engine" && tgt.family == "polystrata", "polystrata_engine", pick(tgt.kind == "engine" && strings.HasSuffix(tgt.path, "installation.json"), "managed_venv_engine", "standard")))
		next := pendingAssetDelete{open: true, seq: seq, kind: tgt.kind, name: tgt.name, path: tgt.path, scope: scope, reclaimableBytes: pick(scope == "polystrata_engine" || scope == "managed_venv_engine", (*int64)(nil), cloneBytesPtr(tgt.sizeBytes))}
		finish := func(info core.AssetDeleteInfo, err *mdlErr, onErr func(*mdlErr)) {
			mdlIf(err != nil, mdlDo(func() { *pending = pendingAssetDelete{seq: seq} }, func() { onErr(err) }), func() {
				next.path, next.fingerprint, next.scope, next.reclaimableBytes, next.preservedShared, next.preservedExternal, next.keepsModelData = cmp.Or(info.TargetPath, next.path), info.Fingerprint, info.Scope, cloneBytesPtr(info.ReclaimableBytes), info.PreservedShared, info.PreservedExternal, info.KeepsModelData
				*pending = next
			})
		}
		if s.service == nil {
			*pending = next
		} else if !s.mdlHasUI() {
			info, err := s.service.InspectDeleteAsset(tgt.kind, tgt.name)
			finish(info, err, s.submissionFailed)
		} else {
			*pending = pendingAssetDelete{seq: seq, inspecting: true, kind: tgt.kind, name: tgt.name}
			orig, svc := s.selected, s.service
			go func() {
				info, err := svc.InspectDeleteAsset(tgt.kind, tgt.name)
				fail := func(e *mdlErr) { s.submissionFailedOnPage(orig, e) }
				s.runOnUI(func() { mdlWhen(pending.seq == seq && pending.inspecting, func() { finish(info, err, fail) }) })
			}()
		}
	})
}
func assetDeleteConfirmMessage(p pendingAssetDelete) string {
	dp, rb := cmp.Or(p.displayPath, p.path), p.reclaimableBytes
	sc, pc := mdlCond(rb != nil, func() string { return mdlTRf("models.delete.clause.size", "size", compactAssetBytes(*rb)) }), mdlCond(dp != "", func() string { return mdlTRf("models.delete.clause.path", "path", dp) })
	if p.scope == "managed_venv_engine" || p.scope == "polystrata_engine" {
		return mdlJoin(" ", mdlTRf("models.delete.confirm."+p.scope, "name", p.name, "pathClause", pc, "sizeClause", sc), pick(p.scope == "polystrata_engine" && p.keepsModelData, mdlTR("models.delete.note.keeps_model_data"), ""))
	}
	if p.scope == "polystrata_model" || p.scope == "polystrata_model_config_only" {
		return mdlJoin(" ", mdlTRf("models.delete.confirm."+p.scope, "name", p.name, "sizeClause", sc), pick(p.preservedShared, mdlTR("models.delete.note.preserved_shared"), ""), pick(p.preservedExternal, mdlTR(pick(p.scope == "polystrata_model_config_only", "models.delete.note.preserved_external", "models.delete.note.preserved_external_managed")), ""))
	}
	return mdlTRf(pick(rb != nil, "models.delete.confirm.standard_sized", "models.delete.confirm.standard"), "name", p.name, "pathClause", pc, "sizeClause", sc)
}
func (s *viewState) assetDeleteDialog(pending *pendingAssetDelete) {
	title := tr("models.delete.dialog_title")
	confirmAlertDialog(&pending.open, title, title, assetDeleteConfirmMessage(*pending), tr("models.delete.confirm_button"), "", true, s.withNotify(func() {
		p := *pending
		*pending = pendingAssetDelete{seq: p.seq}
		if p.nodeID != "" && p.nodeID != core.LocalNodeID {
			n, ok := s.findNode(p.nodeID)
			mdlWhen(ok, func() { s.deleteRemoteAsset(n, p.path, p.kind, p.name) })
		} else if s.service != nil {
			execDel, toast := pick(p.path != "", func() *mdlErr { return s.service.DeleteManagedAssetVerified(p.kind, p.name, p.path, p.fingerprint) }, func() *mdlErr { return s.service.DeleteManagedAsset(p.kind, p.name) }), mdlTRf("models.asset.toast.deleted", "name", p.name)
			work := func() (string, *mdlErr) { e := execDel(); return pick(e != nil, "", toast), e }
			mdlIf(s.win != nil, func() { s.workAs("delete-asset-"+p.kind+"-"+p.name, work) }, func() {
				err := execDel()
				mdlIf(err != nil, func() { s.submissionFailed(err) }, func() {
					s.settings, s.registry, s.checks = s.service.Settings(), s.service.Registry(), s.service.EngineChecks()
					mdlDo(mdlFn(p.kind == "model" && s.model == p.name, func() { s.model = "" }), mdlFn(p.kind == "engine" && s.engine == p.name, func() { s.engine, s.model = "", "" }), func() { s.enqueueStatusToast(toast) })()
				})
			})
		}
	}), s.withNotify(func() { *pending = pendingAssetDelete{seq: pending.seq} }))
	mdlWhen(!pending.open && !pending.inspecting, func() { *pending = pendingAssetDelete{seq: pending.seq} })
}
func sameModelRoot(a, b string) bool {
	ea, eA := filepath.EvalSymlinks(filepath.Clean(mdlTrim(a)))
	eb, eB := filepath.EvalSymlinks(filepath.Clean(mdlTrim(b)))
	return filepath.Clean(mdlTrim(a)) == filepath.Clean(mdlTrim(b)) || (eA == nil && eB == nil && ea == eb)
}
func (s *viewState) mutateExtraModelsRoot(dir string, rm bool) {
	mdlWhen(mdlTrim(dir) != "" && s.service != nil, func() {
		dir = mdlTrim(dir)
		eq := func(r string) bool { return sameModelRoot(r, dir) }
		apply := pick(rm, func() {
			s.registry.ModelRoots = slices.DeleteFunc(s.registry.ModelRoots, eq)
			s.modelLibrary.suggestedDirsGen++
		}, func() {
			mdlAddIf(&s.registry.ModelRoots, !slices.ContainsFunc(s.registry.ModelRoots, eq), dir)
			s.modelLibrary.suggestedDirsGen++
		})
		act, toast, call := pick(rm, "remove-models-root", "add-models-root"), mdlTRf(pick(rm, "models.roots.toast.removed", "models.roots.toast.added"), "dir", dir), pick(rm, s.service.RemoveExtraModelsRoot, s.service.AddExtraModelsRoot)
		run := func() (string, *mdlErr) {
			v, err := call(dir)
			mdlWhen(err == nil, func() { s.updateViewIfActive(func() { s.settings = v; apply() }) })
			return pick(err != nil, "", toast), err
		}
		mdlIf(s.mdlHasUI(), func() { s.workAs(act, run) }, func() {
			v, err := call(dir)
			mdlIf(err != nil, func() { s.submissionFailed(err) }, func() { s.settings = v; apply(); s.enqueueStatusToast(toast) })
		})
	})
}
func (s *viewState) addExtraModelsRoot(dir string) { s.mutateExtraModelsRoot(dir, false) }
func (s *viewState) pickExtraModelsRoot(defaultPath string) {
	open := pick(s.openDialog != nil, s.openDialog, pick(s.win != nil, mygo.Dialog.Open, (func(mygo.OpenDialogOptions) ([]string, error))(nil)))
	mdlWhen(open != nil, func() {
		opts, onErr := mygo.OpenDialogOptions{Parent: s.win, Title: mdlTR("browse.title.models"), DefaultPath: defaultPath, Directory: true, CreateDirectories: true}, func() { s.enqueueErrorToast(browseFailureText()) }
		apply := func(ps []string, err error) {
			mdlIf(err != nil, onErr, mdlFn(mdlTrim(mdlFirst(ps)) != "", func() { s.addExtraModelsRoot(ps[0]) }))
		}
		mdlIf(!s.mdlHasUI(), func() { apply(open(opts)) }, func() { go func() { ps, err := open(opts); s.updateViewIfActive(func() { apply(ps, err) }) }() })
	})
}
func (s *viewState) modelStorageAndRootsView() {
	t, prim := design.TokensOf(), emptyText(s.settings.Effective.ModelsRoot)
	g, in, c, ty := t.Space.Rel, t.Space.Inset, t.Color, t.Type
	extra := slices.DeleteFunc(slices.Clone(s.registry.ModelRoots), func(d string) bool { return mdlTrim(prim) != "" && sameModelRoot(d, prim) })
	free, sug := cmp.Or(mdlCond(s.registry.DiskFreeBytes != nil, func() string { return compactAssetBytes(*s.registry.DiskFreeBytes) }), "—"), s.suggestedDirsForView()
	chipS, rmTip, dS := sy.Of(mdlFullW, mdlMin0, sy.MinHeight(26), sy.Padding(in.MicroY, in.MicroX), sy.Radius(t.Radius.Full), sy.Background(c.Sunken)), tr("models.roots.remove"), sy.Of(mdlTnum, mdlGrow0, mdlOneLn)
	sumT, szH := mdlTRf("models.storage.summary", "used", compactAssetBytes(s.registry.TotalModelBytes), "free", free), sizeHeightTransition()
	extFn := func() {
		for _, d := range extra {
			rm, rl, trn := s.withNotify(func() { s.mutateExtraModelsRoot(d, true) }), trf("models.roots.remove_label", "dir", d), sy.Transparent
			r1, r2, r3 := func() { mdlIcon(remixicon.Folder, 12, c.FgSecondary) }, func() { mdlIfTip(mdlTxt(d, ty.ShellLabel, 400, c.FgPrimary, dS).TruncateMiddle(), d, ty.ShellLabel) }, func() { mdlHoverXBtn("remove-extra-root-"+d, rl, rmTip, 18, 11, trn, c.FgTertiary, s.busy, rm) }
			rowOf(g.Atomic, mdlDo(r1, r2, r3), chipS).Key("extra-model-root-" + d)
		}
	}
	sugFn := func() {
		secondaryCaption(tr("models.roots.suggested"))
		for _, d := range sug {
			d := d
			mdlTip(sizedButton(mdlBO, mdlSM, suggestedDirButtonText(d)).Label(trf("models.roots.add_suggested_label", "label", d.Label)).Description(d.Path).Disabled(s.busy).OnClick(s.withNotify(func() { s.addExtraModelsRoot(d.Path) })), d.Path)
		}
	}
	vStack(g.Tight, func() {
		hCenter(g.Atomic, mdlDo(func() { mdlIcon(remixicon.HardDrive, 14, c.FgSecondary) }, func() { captionNum(sumT) }))
		mdlRev("model-extra-roots-row", len(extra) > 0, func() { hWrap(g.Atomic, extFn).Key("model-extra-roots-chips").Style(szH) })
		mdlRev("model-suggested-dirs-row", len(sug) > 0, func() { hWrap(g.Tight, sugFn).Key("model-suggested-dirs-chips").Style(szH) })
	})
}
func (st *standaloneServeState) isPreparing(m string) bool { return m != "" && st.preparing[m] }
func (st *standaloneServeState) syncPreparingView(nid string) {
	st.preparingNode, st.preparing = mdlCanonNode(nid), pick(len(st.preparingByNode[mdlCanonNode(nid)]) > 0, maps.Clone(st.preparingByNode[mdlCanonNode(nid)]), (map[string]bool)(nil))
}
func (st *standaloneServeState) isPreparingForNode(nid, m string) bool {
	return m != "" && pick(st.preparingByNode[mdlCanonNode(nid)] != nil, st.preparingByNode[mdlCanonNode(nid)][m], mdlCanonNode(nid) == mdlCanonNode(st.preparingNode) && st.preparing[m])
}
func (st *standaloneServeState) setPreparingForNode(nid, m string, act bool, activeNID string) {
	mdlWhen(m != "", func() {
		nid, an := mdlCanonNode(nid), mdlCanonNode(activeNID)
		mdlWhen(nid == an && mdlCanonNode(st.preparingNode) != an, func() { st.syncPreparingView(an) })
		if act {
			setNestedMap(&st.preparingByNode, nid, m, true)
			mdlWhen(nid == an, func() { setMap(&st.preparing, m, true); delete(st.dismissedSvcErrors, m) })
		} else {
			delete(st.preparingByNode[nid], m)
			mdlWhen(len(st.preparingByNode[nid]) == 0, func() { delete(st.preparingByNode, nid) })
			mdlWhen(nid == an, func() { delete(st.preparing, m) })
		}
	})
}
func (st *standaloneServeState) clearPreparingForNode(nid, activeNID string) {
	mdlDo(func() { delete(st.preparingByNode, mdlCanonNode(nid)) }, mdlFn(mdlCanonNode(nid) == mdlCanonNode(activeNID), func() { st.preparingNode, st.preparing = mdlCanonNode(nid), nil }))()
}
func (st *standaloneServeState) setPreparing(m string, act bool) {
	st.setPreparingForNode(st.preparingNode, m, act, st.preparingNode)
}
func (st *standaloneServeState) setLastErrorForTarget(m, nid, eng string, err *mdlErr) {
	t := standaloneRepairTarget{mdlCanonNode(nid), m, mdlTrim(eng)}
	mdlWhen(m != "", func() {
		mdlIf(err == nil, func() { delete(st.lastErrors, m); delete(st.lastErrorTargets, m) }, func() { setMap(&st.lastErrors, m, err); setMap(&st.lastErrorTargets, m, t) })
	})
}
func (st *standaloneServeState) setLastError(m string, err *mdlErr) {
	st.setLastErrorForTarget(m, core.LocalNodeID, st.lastParams[m].engine, err)
}
func (st *standaloneServeState) resetNodeScopedState() {
	st.lastModel, st.lastParams, st.lastErrors, st.lastErrorTargets, st.bannerRepairTarget, st.dismissedSvcErrors = "", nil, nil, nil, standaloneRepairTarget{}, nil
}
func engineOriginLabel(o string) string {
	return mdlTR(pick(o == core.EngineOriginStandalone, "engine.origin.standalone", pick(o == core.EngineOriginContextSpeed, "common.context_speed", "workspace.benchmark")))
}
func (s *viewState) checkedStandaloneEngines(engines []mdlEng) (ready, pending []mdlEng) {
	mdlEach(engines, func(e mdlEng) {
		e = s.engineAssetForCompat(e)
		ok := e.Name != "" && s.isStandaloneEngineUsable(e)
		mdlAddIf(pick(ok, &ready, &pending), ok || s.eligibility(e.Name).State != core.EngineCheckIneligible, e)
	})
	return
}
func (s *viewState) modelEngineEvidence(m mdlModel) core.ModelEvidenceSummary {
	ev, ok := s.modelEvidenceFor(m.Name)
	return mdlCond(!s.remoteView() && ok, func() core.ModelEvidenceSummary { return ev.AtContext(s.recommendedStandaloneContext(m)) })
}
func (s *viewState) standaloneEngineOptions(m core.ModelAsset) []design.NativeSelectOption[string] {
	return s.standaloneEngineOptionsFor(m, s.modelEngineEvidence(m))
}
func (s *viewState) standaloneEngineOptionsFor(m mdlModel, ev core.ModelEvidenceSummary) []mdlOpt {
	r, _ := s.checkedStandaloneEngines(s.activeRegistry().Engines)
	return mdlMap(core.RankedModelEngines(m, r, ev), func(e mdlEng) mdlOpt {
		return mdlOpt{Value: e.Name, Label: computeBackendChoiceLabel(e.Name, s.engineComputeBackend(e))}
	})
}
func snapshotInt64(raw any) (int64, bool) {
	if n, ok := raw.(json.Number); ok {
		v, err := n.Int64()
		f, fe := n.Float64()
		return pick(err == nil, v, int64(f)), err == nil || fe == nil
	}
	f, okF := raw.(float64)
	v, okI := raw.(int64)
	return pick(okF, int64(f), v), okF || okI
}
func (s *viewState) recommendedStandaloneContext(m core.ModelAsset) int64 {
	rec, cl := int64(0), mdlPosInt64(m.ContextLength)
	if snap, err := parseDeviceSnapshot(s.activeDevice().Snapshot); m.Path != "" && err == nil && snap != nil {
		sel, _ := snap.object("recommendation")["selected"].(map[string]any)
		sp, _ := sel["model_path"].(string)
		v, vok := snapshotInt64(sel["context_size"])
		rec = pick(sp != "" && cleanMatchPath(sp) == cleanMatchPath(m.Path) && vok && v > 0, v, int64(0))
	}
	return pick(cl > 0, min(cmp.Or(rec, int64(8192)), cl), cmp.Or(rec, int64(8192)))
}
func standaloneContextOptions(m core.ModelAsset) []design.NativeSelectOption[string] {
	cl := mdlPosInt64(m.ContextLength)
	return append(mdlFilterMap(standaloneContextPresets, func(v int64) (mdlOpt, bool) {
		return mdlOpt{Value: strconv.FormatInt(v, 10), Label: formatContextTokens(v)}, cl == 0 || v <= cl
	}), mdlOpt{Value: standaloneCustomContext, Label: mdlTR("common.custom")})
}
func (s *viewState) standaloneMemoryShortfall(m core.ModelAsset) string {
	mem := mdlPosInt64(m.EffectiveMemoryBytes())
	snap, err := parseDeviceSnapshot(s.activeDevice().Snapshot)
	av, ok := snapshotInt64(mdlCond(mem > 0 && err == nil && snap != nil, func() any { return snap.object("hardware")["memory_available_bytes"] }))
	gb := func(b int64) string { return mdlFmt("%.1f GiB", float64(b)/(1<<30)) }
	return pick(ok && av > 0 && mem > av, mdlTRf("models.serve.drawer.insufficient_memory", "avail", gb(av), "size", gb(mem)), "")
}
func (s *viewState) findModelAsset(name string) (core.ModelAsset, bool) {
	return mdlFind(s.activeRegistry().Models, func(m mdlModel) bool { return m.Name == name })
}
func standaloneServiceMatchesModel(st core.EngineState, m core.ModelAsset) bool {
	return st.Origin == core.EngineOriginStandalone && ((m.Name != "" && st.ModelName == m.Name) || (m.Name != "" && st.EngineName != "" && st.ServiceID != "" && st.ServiceID == core.ServiceIDFor(m.Name, st.EngineName)) || (m.Path != "" && st.Model != "" && cleanMatchPath(st.Model) == cleanMatchPath(m.Path)) || (m.Name != "" && st.Model == m.Name))
}
func standaloneSvcErrorSig(svc core.EngineState) string {
	e := cmp.Or(svc.Error, &mdlErr{})
	det := mdlCond(svc.Error != nil, func() string { return stringDetail(e.Details, "detail") + "|" + stringDetail(e.Details, "log_tail") })
	return strings.Join([]string{svc.ServiceID, svc.StartedAt, strconv.FormatInt(svc.StartTicks, 10), strconv.FormatInt(svc.Pid, 10), svc.LogPath, e.Code, e.Message, det}, "|")
}
func (s *viewState) standaloneRowState(m core.ModelAsset) (string, core.EngineState, string, string, bool) {
	if s.standalone.isPreparing(m.Name) {
		return "preparing", core.EngineState{}, "", "", false
	}
	if st, ok := mdlFind(s.effectiveManagedServices(), func(st core.EngineState) bool {
		return standaloneServiceMatchesModel(st, m) && st.State != "preparing" && mdlActStates[st.State]
	}); ok {
		ep, _ := serviceEndpointDisplay(st)
		_, webOK, _ := serviceWebUIInfo(st)
		return st.State, st, ep, st.LogPath, webOK
	}
	if standaloneServiceMatchesModel(s.engineState, m) && s.engineState.State == "failed" && !(m.Name != "" && s.standalone.dismissedSvcErrors[m.Name] == standaloneSvcErrorSig(s.engineState)) {
		return "failed", s.engineState, "", s.engineState.LogPath, false
	}
	return pick(s.standalone.lastErrors[m.Name] != nil, "failed", ""), core.EngineState{}, "", "", false
}
func (s *viewState) standaloneStartBlockReason() string {
	outd, orph := s.ready.CLI.Status == "outdated" && s.ready.Workspace.Initialized && s.ready.Results.Exists && s.ready.Models.Exists, s.engineState.State == "orphaned" || slices.ContainsFunc(s.effectiveManagedServices(), func(st core.EngineState) bool { return st.State == "orphaned" })
	k := cmp.Or(pick(s.environmentMissing(), pick(outd, "models.serve.blocked.cli_outdated", "models.serve.blocked.env_missing"), ""), pick(s.busy, "models.action.blocked.busy", ""), pick(s.roundWorkActive(), "models.serve.blocked.run_active", ""), pick(orph, "models.serve.blocked.orphaned", ""), pick(!s.serveSupported && !s.serveProbing, "models.serve.blocked.cli_outdated", ""))
	return mdlCond(k != "", func() string { return mdlTR(k) })
}
func (s *viewState) openStandaloneDrawer(m mdlModel, pre bool) {
	mdlDo(s.verifyTaskEngines, s.refreshDrawerMemorySnapshot)()
	st, opts, rec, cl := &s.standalone, s.standaloneEngineOptions(m), s.recommendedStandaloneContext(m), mdlPosInt64(m.ContextLength)
	att, has := st.lastParams[m.Name]
	mdlWhen(pre && has && att.context > 0 && (cl == 0 || att.context <= cl), func() { rec = att.context })
	st.drawerOpen, st.modelName, st.engineName, st.contextPreset, st.customContext = true, m.Name, pick(pre && has && att.engine != "" && hasSelectOption(opts, att.engine), att.engine, s.selectedModelEngine(m, opts)), pick(slices.Contains(standaloneContextPresets, rec) && (cl == 0 || rec <= cl), strconv.FormatInt(rec, 10), standaloneCustomContext), strconv.FormatInt(rec, 10)
}
func (s *viewState) headerStandaloneModel() (core.ModelAsset, bool) {
	em, w := s.engineState.Model, cleanMatchPath(s.engineState.Model)
	m, ok := mdlFind(s.registry.Models, func(m mdlModel) bool { return em != "" && m.Available && m.Path != "" && cleanMatchPath(m.Path) == w })
	m2, ok2 := s.findModelAsset(s.standalone.lastModel)
	return pick(ok, m, pick(ok2 && m2.Available, m2, mdlModel{})), ok || (ok2 && m2.Available)
}
func (s *viewState) openStandaloneFromHeader(pre bool) {
	tgt, has := s.headerStandaloneModel()
	openNow := mdlDo(func() { s.selectPageNow("models") }, mdlFn(has, func() { s.requestStandaloneStart(tgt, pre) }))
	mdlWhen(!s.guardLeaveSettings("models", openNow), openNow)
}
func (s *viewState) requestStandaloneStart(m mdlModel, pre bool) {
	st, _, _, _, _ := s.standaloneRowState(m)
	mdlWhen(s.standaloneStartBlockReason() == "" && !s.serveProbing && !s.standalone.isPreparing(m.Name) && !mdlActStates[st], func() { s.openStandaloneDrawer(m, pre) })
}
func (s *viewState) stopStandaloneService() {
	stop := func() (string, *mdlErr) {
		st, err := s.service.StopEngine()
		mdlWhen(err == nil, func() { s.updateViewIfActive(func() { s.engineState = st }) })
		return "", err
	}
	mdlWhen(s.service != nil, func() { s.workWithRefresh(refreshCore, stop) })
}
func (s *viewState) stopActiveServiceThen(after func()) {
	mdlWhen(s.service != nil && !s.stoppingForHandoff, func() {
		orig, pCtx := s.selected, pick(s.ctx != nil, s.ctx, context.Background())
		s.stoppingForHandoff = true
		go func() {
			stopCtx, cancel := context.WithTimeout(pCtx, 15*time.Second)
			err := s.service.StopActiveServicesAndWait(stopCtx)
			cancel()
			s.runOnUI(func() {
				s.stoppingForHandoff = false
				mdlWhen(pCtx.Err() == nil && err != nil, func() { s.failure, s.failurePage = err, orig })
				mdlWhen(pCtx.Err() == nil && err == nil, func() {
					s.managedServices, s.engineState = s.service.ManagedServices(), s.service.Engine()
					mdlCall(after)
				})
			})
		}()
	})
}
func (s *viewState) isMLXLMRepairable(rem bool, eng mdlEng) bool {
	fb, p := eng.InstallMode == "managed_venv" || eng.Managed || eng.Deletable || eng.Kind == "local_installation", mdlTrim(eng.Path)
	if !strings.EqualFold(mdlTrim(eng.Family), "mlx-lm") || rem || p == "" {
		return strings.EqualFold(mdlTrim(eng.Family), "mlx-lm") && pick(rem, eng.InstallMode == "managed_venv" && eng.Deletable, fb)
	}
	slash := filepath.ToSlash(strings.ToLower(p))
	if strings.HasPrefix(slash, "/opt/homebrew/") || strings.Contains(slash, "/homebrew/cellar/") || (s.service != nil && s.service.BoundPaths() != nil && slices.ContainsFunc(s.service.BoundPaths().ReadOnlyEngines, func(ro string) bool {
		rel, err := filepath.Rel(filepath.Clean(ro), filepath.Clean(p))
		return ro != "" && err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	})) {
		return false
	}
	if _, err := os.Stat(p); err != nil {
		return fb
	}
	exe := p
	if strings.EqualFold(filepath.Ext(exe), ".json") {
		var d struct{ Executable string }
		if raw, err := os.ReadFile(exe); err != nil || json.Unmarshal(raw, &d) != nil || mdlTrim(d.Executable) == "" {
			return false
		}
		exe = pick(filepath.IsAbs(mdlTrim(d.Executable)), mdlTrim(d.Executable), filepath.Join(filepath.Dir(p), mdlTrim(d.Executable)))
	}
	venv, base := engines.VenvRootFromExecutable(exe), strings.ToLower(filepath.Base(filepath.Dir(exe)))
	mdlWhen(venv == "" && (base == "bin" || base == "scripts"), func() { venv = filepath.Dir(filepath.Dir(exe)) })
	cands := pick(runtime.GOOS == "windows", []string{filepath.Join(venv, "Scripts", "python.exe"), filepath.Join(venv, "python.exe")}, []string{filepath.Join(venv, "bin", "python"), filepath.Join(venv, "bin", "python3")})
	return venv != "" && (strings.HasPrefix(strings.ToLower(filepath.Base(exe)), "python") || slices.ContainsFunc(cands, func(c string) bool { info, err := os.Stat(c); return err == nil && !info.IsDir() }))
}
func (s *viewState) startMLXComponentRepair(tgt standaloneRepairTarget, eng mdlEng, errCode string) {
	mdlWhen(tgt.nodeID == mdlTrim(s.activeNodeID()), func() {
		mdlWhen(s.standalone.bannerRepairTarget == tgt, func() { s.failure, s.failurePage, s.standalone.bannerRepairTarget = nil, "", standaloneRepairTarget{} })
		if tgt.model != "" {
			s.standalone.setLastError(tgt.model, nil)
			if m, ok := s.findModelAsset(tgt.model); ok {
				_, svc, _, _, _ := s.standaloneRowState(m)
				mdlWhen(svc.State == "failed", func() { setMap(&s.standalone.dismissedSvcErrors, tgt.model, standaloneSvcErrorSig(svc)) })
			}
		}
		vlm := errCode == "mlx_vlm_required" || core.EngineNeedsMLXVLMRepair(eng)
		if node := s.activeNode(); tgt.nodeID != core.LocalNodeID {
			if node.Record.NodeID == tgt.nodeID && !vlm {
				s.startRemoteEngineUpdateByName(node, eng.Name)
			} else if node.Record.NodeID == tgt.nodeID {
				req, err := s.buildRemoteMLXVLMRepairRequest(node, eng)
				mdlIf(err != nil, func() { s.submissionFailed(err) }, func() { s.requestNodeDownloadWithTarget(node, req, eng.Name, nil) })
			}
			return
		}
		run, toast := pick(vlm, func() *mdlErr { return s.callRepairMLXVLM(eng.Name) }, pick(s.service != nil, func() *mdlErr { _, e := s.service.RepairMLXTiktoken(eng.Name); return e }, pick(s.engineUpdateRunFn != nil, func() *mdlErr { _, e := s.engineUpdateRunFn(eng.Name); return e }, func() *mdlErr { return core.Err("internal_error") }))), mdlTRf("models.engine.toast.repair_started", "name", eng.Name)
		s.workDownload(func() (string, *mdlErr) { e := run(); return pick(e != nil, "", toast), e })
	})
}
func (s *viewState) renderMLXRepairAction(modelName string, e *mdlErr, cardStyle bool) bool {
	rendered := false
	mdlWhen(e != nil && (e.Code == "mlx_vlm_required" || e.Code == "tiktoken_required"), func() {
		tgt, ok, nid := s.standalone.bannerRepairTarget, true, mdlTrim(s.activeNodeID())
		mdlWhen(mdlTrim(modelName) != "", func() { tgt, ok = s.standalone.lastErrorTargets[mdlTrim(modelName)] })
		rem, uMap := nid != core.LocalNodeID, s.activeEngineUpdateMap()
		eng, found := mdlFind(s.activeRegistry().Engines, func(x mdlEng) bool {
			u, has := uMap[x.Name]
			return ok && tgt.nodeID != "" && tgt.nodeID == nid && tgt.engine != "" && x.Name == tgt.engine && s.isMLXLMRepairable(rem, x) && (!rem || e.Code != "tiktoken_required" || core.EngineNeedsMLXVLMRepair(x) || (has && u.CanOneClickUpdate()))
		})
		mdlWhen(found, func() {
			rendered = true
			u, hasU := uMap[eng.Name]
			act := (hasU && s.activeEngineUpdateTaskActive(eng, u)) || (!s.remoteView() && slices.ContainsFunc(s.downloads, func(d core.DownloadTask) bool {
				return !terminal(d.State) && d.Kind == "engine_update" && d.OutName == eng.Name
			}))
			lbl := tr(pick(act, "models.engine.action.repairing", "models.engine.action.repair_mlx"))
			pick(cardStyle, func() ui.Element { return outlineButton(lbl).Style(mdlNoShr, mdlSelfC).Label(lbl + " · " + eng.Name) }, func() ui.Element { return primaryButton(lbl) })().Disabled(s.busy || act || !s.activeNodeOnline()).OnClick(s.withNotify(func() { s.startMLXComponentRepair(tgt, eng, e.Code) }))
		})
	})
	return rendered
}
func (s *viewState) mlxRepairErrorBannerAction(e *mdlErr) { s.renderMLXRepairAction("", e, false) }
func (s *viewState) standaloneDrawer() {
	st := &s.standalone
	drawer(&st.drawerOpen, drawerOptions{Title: tr("common.action.start_model_service")}, func(_ ui.Element) {
		m, ok := s.findModelAsset(st.modelName)
		mdlIf(!ok, func() { st.drawerOpen = false }, func() {
			s.verifyTaskEngines()
			eOpts, cl, cSig := s.standaloneEngineOptions(m), mdlPosInt64(m.ContextLength), bindSignal(&st.customContext, false)
			mdlWhen(len(eOpts) > 0 && !hasSelectOption(eOpts, st.engineName), func() { st.engineName = mdlFirst(eOpts).Value })
			compute := func() (int64, string, core.ServiceMemoryBudget, serviceMemoryBarOptions, string, bool) {
				st.customContext = cSig.Get()
				cv, err := strconv.ParseInt(pick(st.contextPreset == standaloneCustomContext, mdlTrim(st.customContext), st.contextPreset), 10, 64)
				bad := err != nil || cv <= 0 || (cl > 0 && cv > cl)
				cErr, cv := pick(!bad, "", pick(cl > 0, mdlTRf("models.serve.drawer.context_invalid", "limit", strconv.FormatInt(cl, 10)), mdlTR("models.serve.drawer.context_invalid_nolimit"))), pick(bad, int64(0), cv)
				b, wGB, _ := s.estimateLocalMemoryBudgetWithFactor(m.Name, st.engineName, pick(cv > 0, cv, int64(8192)), nil, 1.0)
				o, mErr := serviceMemoryBarOptions{CanLowerContext: engineSupportsContextTuning(s.serviceParamsEngineFamily(st.engineName)) && wGB <= b.RemainingGB+1e-6, OnRefresh: s.drawerMemoryRefreshAction()}, pick(b.Known, "", s.standaloneMemoryShortfall(m))
				return cv, cErr, b, o, mErr, len(eOpts) > 0 && st.engineName != "" && cErr == "" && (!b.Known || b.Enough) && mErr == "" && !s.busy && !st.isPreparing(m.Name)
			}
			revD := func(k string, sh func() bool, b func()) {
				ui.DynamicOn(sh, func(v bool) { mdlRev(k, v, func() { ui.Dynamic(b) }) })
			}
			revN := func(k string, f func() string) {
				revD(k, func() bool { return f() != "" }, func() {
					if msg := f(); msg != "" {
						noticeBanner(noticeBannerOptions{Key: k + "-notice", Kind: mdlSW, Size: bannerCompact, Message: msg, NoTransition: true})
					}
				})
			}
			drawerScrollScaffold("standalone-drawer-scroll", func() {
				keyValueRowWithIcon(tr("common.model"), modelLabel(m), false, func() { renderBrandModelIcon(modelLabel(m)+" "+s.modelIconHint(m.Name), 15) })
				mdlCol(0, func() {
					if len(eOpts) > 0 {
						s.engineSelectField("standalone-drawer-engine-select", tr("common.engine"), "", &st.engineName, eOpts)
					} else if s.checks.Checking > 0 {
						ui.Text(trf("dashboard.candidate.verifying_engines", "count", s.checks.Checking)).Style(mdlTnum, sy.TextColor(sy.Palette.TextMuted))
					} else {
						mdlWhen(!s.engineVerifyPending, func() { compactNotice(mdlSW, tr("models.serve.drawer.no_engine")) })
					}
				}, mdlFill, sy.MinHeight(62), sizeHeightTransition()).Key("standalone-drawer-engine-slot")
				selectFieldStableHint(tr("common.context_length"), pick(cl > 0, trf("models.serve.drawer.context_limit", "limit", strconv.FormatInt(cl, 10)), ""), &st.contextPreset, standaloneContextOptions(m))
				mdlRev("standalone-drawer-custom-ctx", st.contextPreset == standaloneCustomContext, func() { field(tr("models.serve.drawer.context_custom_label"), &st.customContext) })
				revN("standalone-drawer-ctx-err", func() string { _, ce, _, _, _, _ := compute(); return ce })
				revD("standalone-drawer-mem-budget", func() bool { _, _, b, _, _, _ := compute(); return b.Known }, func() {
					_, _, b, o, _, _ := compute()
					mdlFillCol(0, func() { s.serviceMemoryBudgetBarWithOptions(b, o) })
				})
				revN("standalone-drawer-mem-err", func() string { _, _, b, _, me, _ := compute(); return pick(!b.Known, me, "") })
			}, func() {
				button(tr("common.cancel")).OnClick(s.flagClick(&st.drawerOpen, false))
				ui.Dynamic(func() {
					cv, _, _, _, _, can := compute()
					req := core.StandaloneStartRequest{Model: m.Name, Engine: st.engineName, ContextSize: cv}
					primaryButton(tr("common.action.start_model")).Disabled(!can).OnClick(s.withNotify(func() { s.launchStandaloneRequest(req) }))
				})
			})
		})
	})
}
func (s *viewState) standaloneDialogs() {
	st, swT := &s.standalone, tr("models.serve.switch.title")
	clrSw := func() { st.switchConfirm, st.switchModel, st.switchPrefill, st.switchAction = false, "", false, nil }
	confirmAlertDialog(&st.switchConfirm, swT, swT, trf("models.serve.switch.message", "model", st.switchModel), tr("models.serve.action.switch_confirm"), "", false, s.withNotify(func() {
		tgt, pre, act := st.switchModel, st.switchPrefill, st.switchAction
		clrSw()
		s.stopActiveServiceThen(pick(act != nil, act, func() { t, ok := s.findModelAsset(tgt); mdlWhen(ok, func() { s.openStandaloneDrawer(t, pre) }) }))
	}), s.withNotify(clrSw))
	cnt, clrBm := len(s.activeStandaloneServices()), func() { st.benchmarkConfirm, st.benchmarkAction = false, nil }
	m, hoT := cnt > 1, tr(pick(cnt > 1, "models.serve.handoff.multi_title", "models.serve.handoff.title"))
	confirmAlertDialog(&st.benchmarkConfirm, hoT, hoT, pick(m, trf("models.serve.handoff.multi_message", "count", strconv.Itoa(cnt)), tr("models.serve.handoff.message")), tr(pick(m, "models.serve.handoff.multi_confirm", "models.serve.handoff.confirm")), "", false, s.withNotify(func() { next := st.benchmarkAction; clrBm(); s.stopActiveServiceThen(next) }), s.withNotify(clrBm))
}
func (sub modelStandaloneSubrow) visible() bool {
	return pick(sub.rowState == "failed", sub.errSummary != "" || sub.logPath != "" || sub.hasLastErr, mdlActStates[sub.rowState] && (sub.endpoint != "" || sub.rowState == "running"))
}
func (s *viewState) renderModelStandalonePrimaryAction(m mdlModel, canCfg bool) {
	mdlWhen(m.Available, func() {
		rs, _, _, _, _ := s.standaloneRowState(m)
		if rs == "preparing" {
			t, lbl, sz := design.TokensOf(), tr("models.serve.badge.preparing"), squareIconButtonSize()
			st := sy.Of(sy.Width(sz), sy.Height(sz), mdlNoShr, sy.Radius(max(t.Radius.SM, t.Radius.Control-2)), mdlSelfC, mdlCtrAll, sy.Background(t.Color.AccentSubtleBg), sy.BorderWidth(1), sy.BorderColor(t.Color.Accent.Alpha(.28)), sy.TextColor(t.Color.Accent))
			mdlTip(ui.ButtonBase().Style(st).Label(lbl+" · "+m.Name).Disabled(true).Children(func() { design.DotLoader(dots.PatternOrbit, 14, t.Color.Accent, lbl) }), lbl)
		} else if rs == "starting" || rs == "running" || rs == "stopping" {
			modelRowButton(cardActiveDangerIconButton, remixicon.Square, tr("common.stop"), m.Name, pick(rs == "stopping", tr("models.serve.badge.stopping"), pick(s.busy, tr("models.action.blocked.busy"), "")), s.withNotify(func() { s.pendingDestructive = destructiveRequest{kind: string(destructiveStopStandalone), id: m.Name} }))
		} else {
			retry, rsn := rs == "failed", cmp.Or(s.standaloneStartBlockReason(), pick(s.serveProbing, tr("models.serve.blocked.probing"), ""), pick(!canCfg, tr("models.serve.drawer.no_engine"), ""))
			modelRowButton(pick(retry, cardGhostIconButton, cardPrimaryIconButton), pick(retry, remixicon.RotateCw, remixicon.Play), tr(pick(retry, "common.retry", "common.start")), m.Name, rsn, s.withNotify(func() { s.requestStandaloneStart(m, retry) }))
		}
	})
}
func (s *viewState) standaloneStopDialog() {
	tgt := pick(destructiveKind(s.pendingDestructive.kind) == destructiveStopStandalone, s.pendingDestructive.id, "")
	tid, disp, dis := "", tgt, s.busy || s.newTaskPending || s.running() != nil
	mdlWhen(tgt != "", func() {
		m, ok := s.findModelAsset(tgt)
		mdlIf(ok, func() {
			rs, svc, _, _, _ := s.standaloneRowState(m)
			tid, disp, dis = svc.ServiceID, cmp.Or(s.serviceModelTitle(svc), disp), dis || (rs != "starting" && rs != "running")
		}, func() { dis = true })
	})
	s.destructiveDialogModal(destructiveOption{kind: destructiveStopStandalone, id: tgt, label: tr("common.confirm.stop_engine.label"), confirmLabel: tr("services.card.stop_confirm_action"), prompt: trf("services.card.stop_confirm_prompt", "model", disp), disabled: dis}, s.withNotify(func() { mdlIf(tid != "", func() { s.stopManagedServiceByID(tid) }, s.stopStandaloneService) }))
}
