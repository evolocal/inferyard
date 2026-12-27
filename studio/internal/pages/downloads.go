package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

type (
	dlBld            = core.EnginePlatformBuild
	dlRel            = core.EngineRelease
	dlFam            = core.EngineFamilyCatalog
	dlTask           = core.DownloadTask
	dlEng            = core.EngineAsset
	dlMod            = core.ModelAsset
	dlRemTask        = core.RemoteDownloadTask
	dlFG             = factGridItem
	dlSM             = map[string]string
	dlCA             = downloadCompletionAction
	dlEl             = ui.Element
	downloadsUIState struct {
		activeTab                                                                                                              int
		hostPlatform, engineDrawerFamilyID, modelSource, polystrataModelSource, modelDrawerID, customEngineURL, customModelURL string
		selectedRelease, selectedPlatform, selectedBuild                                                                       dlSM
		drawerStableOnly, engineDrawerOpen, sourceCustomized, modelDrawerOpen                                                  bool
		customModelResolve                                                                                                     *modelResolveState
		execHooks                                                                                                              *modelDownloadExecHooks
	}
	modelResolveOutcome struct {
		reqID                     uint64
		source, tokenEnv, errText string
		resolved                  *inferyard.ModelResolve
	}
	modelResolveMailbox struct {
		mu      sync.Mutex
		latest  uint64
		pending *modelResolveOutcome
	}
	modelResolveState struct {
		reqID                     uint64
		source, tokenEnv, errText string
		resolving                 bool
		resolved                  *inferyard.ModelResolve
		cancel                    context.CancelFunc
		mailbox                   *modelResolveMailbox
	}
	downloadsScope         int
	hfMirrorMode           int
	starterOption          = core.StarterAlternative
	downloadCompletionMode uint8
	taskSelectionKind      uint8
	remoteDrawerState      struct {
		openSig    *ui.Signal[bool]
		lastSynced bool
		onClose    func()
		gen        uint64
	}
	catalogEngineRowSpec struct {
		key, openLabel                          string
		selected, showRec                       bool
		fam                                     dlFam
		statusBadges, metaLine, onOpen, actions func()
	}
	downloadCompletionAction struct {
		mode                        downloadCompletionMode
		cardLabelKey, notifLabelKey string
		onClick                     func()
	}
	pendingTaskBenchmarkSelection struct {
		task                        dlTask
		kind                        taskSelectionKind
		initialEngine, initialModel string
	}
	preflightBlockerItem struct {
		code, message, fixCommand string
		requiredBytes, freeBytes  *int64
	}
	cancellingDownloadsState struct {
		mu  sync.Mutex
		ids map[string]bool
	}
)

const (
	dlSN, dlSS, dlSW, dlSD, dlSI, dlSA                                                                             = design.StateNeutral, design.StateSuccess, design.StateWarning, design.StateDanger, design.StateInfo, design.StateActive
	downloadsScopeAll, downloadsScopeModels, downloadsScopeEngines                                                 = downloadsScope(0), downloadsScope(1), downloadsScope(2)
	hfMirrorOff, hfMirrorBySetting, hfMirrorByEnv                                                                  = hfMirrorMode(0), hfMirrorMode(1), hfMirrorMode(2)
	completionNone, completionGoBenchmark, completionDownloadModels, completionViewInstalled, completionStartModel = downloadCompletionMode(0), downloadCompletionMode(1), downloadCompletionMode(2), downloadCompletionMode(3), downloadCompletionMode(4)
	taskSelectionKindEngine, taskSelectionKindModel                                                                = taskSelectionKind(0), taskSelectionKind(1)
)

var (
	dlFill, dlMin0, dlNoSh, dlSingle, dlGrow = s.Width(s.Fill), s.MinWidth(0), s.NoShrink(true), s.SingleLine(true), s.Grow(1)
	dlFM, dlCtr, dlMaxW, dlTN                = s.Of(dlFill, dlMin0), s.Of(s.Align(s.Center), s.Justify(s.Center)), s.MaxWidth(s.Percent(100)), s.Of(s.FontFeatures("tnum"), dlSingle)
	dlTR, dlTRf, dlFmt                       = l10n.TR, l10n.TRf, fmt.Sprintf
	dlLow, dlHas, dlEq, dlTrimSfx            = strings.ToLower, strings.Contains, strings.EqualFold, strings.TrimSuffix
	polystrataKnownQuantSizes                = []string{"ud-q4_k_m", "ud-q3_k_m", "ud-q2_k_xl", "ud-q3_k_xl", "ud-q4_k_xl", "iq1_m", "q2_0", "iq3_xxs", "iq3_s"}
	catalogArchMap                           = dlSM{"gemma4-moe": "gemma4", "qwen3.5-moe": "qwen35moe", "qwen3.6-moe": "qwen35moe", "qwen4-moe": "qwen4exp", "lfm2-moe": "lfm2moe", "lfm2.5-moe": "lfm2moe", "flint-moe": "flint"}
	polystrataPhaseLabelKeys                 = []string{"downloads.polystrata.phase.preflight", "downloads.polystrata.phase.runtime", "downloads.polystrata.phase.setup", "downloads.polystrata.phase.verify"}
	polystrataModelPhaseLabelKeys            = []string{"downloads.polystrata.phase.preflight", "common.action.download_model", "downloads.polystrata.phase.verify"}
	downloadFailureStageKeys                 = dlSM{"token": "downloads.failure_stage.token", "listing": "downloads.failure_stage.listing", "download_open": "downloads.failure_stage.download_open", "download_body": "downloads.failure_stage.download_body", "disk_write": "downloads.failure_stage.disk_write", "checksum": "downloads.failure_stage.checksum", "verify": "downloads.failure_stage.checksum"}
	polystrataStageMap                       = map[string]int{"preflight": 0, "downloading_runtime": 1, "extracting": 1, "setup_engine": 2, "downloading_model": 3, "verifying": 3, "verifying_installation": 3}
	polystrataModelStageMap                  = map[string]int{"preflight": 0, "downloading_model": 1, "setup_engine": 1, "verifying": 2, "verifying_installation": 2}
	polystrataTaskKindKeys                   = dlSM{core.ManagedStrataInstallMode: "downloads.strata.task_kind", "polystrata_model": "common.model", "engine": "common.engine", "engine_update": "downloads.kind.engine_update"}
	dlSkipErrorDetailKeys                    = map[string]bool{"failure_cause": true, "failure_stage": true, "blockers": true, "detail": true, "log_tail": true, "output_tail": true, "output": true, internalErrorScopeKey: true}
)

func dlRev(k string, on bool, fn func())              { collapseReveal(k, on, 0, fn) }
func dlErrRev(k string, e *core.ApiError)             { dlRev(k, e != nil, func() { errorView(e) }) }
func dlWarn(on bool, m string)                        { callIf(on, func() { compactNotice(dlSW, m) }) }
func dlMutedIf(on bool, x string)                     { callIf(on, func() { mutedCaption(x) }) }
func dlSecIf(on bool, x string)                       { callIf(on, func() { secondaryCaption(x) }) }
func dlKeyed(on bool, k string, tr s.Attr, fn func()) { callIf(on, func() { keyedWrap(k, tr, fn) }) }
func dlSoft(l string, k design.StateKind) dlEl        { return smBadge(l, k, badgeSoft) }
func dlCleanPtr(p *string) string                     { return cleanMatchPath(emptyText(p)) }
func (v *viewState) dlLeaveTo(page string, fn func()) { callIf(!v.guardLeaveSettings(page, fn), fn) }
func dlAny[T any](xs []T, fn func(T) bool) bool       { return slices.ContainsFunc(xs, fn) }
func dlCall(f func())                                 { callIf(true, f) }
func dlDo(fns ...func()) func()                       { return func() { dlEach(fns, dlCall) } }
func dlAct(st string) bool                            { return st == "downloading" }
func dlNE[T any](a, b []T) []T                        { return pick(len(a) > 0, a, b) }
func dlF(on bool, it dlFG) dlFG                       { return pick(on, it, dlFG{}) }
func dlFacts(xs ...dlFG) []dlFG                       { return keepWhere(xs, func(x dlFG) bool { return x.Label != "" }) }
func dlCI(b dlBld, h string) bool                     { return b.CanDirectDownloadOn(h) || b.CanManagedVenvInstallOn(h) }
func dlIM(ms ...*dlSM)                                { dlEach(ms, func(m *dlSM) { callIf(*m == nil, func() { *m = dlSM{} }) }) }
func dlEach[T any](xs []T, fn func(T)) {
	for _, x := range xs {
		fn(x)
	}
}
func (v *viewState) dlTaskToast(k string, fn func() (dlTask, *core.ApiError)) {
	v.dlTaskToastWithOrigin(k, v.currentDownloadOriginMeta(), fn)
}
func (v *viewState) dlTaskToastWithOrigin(k string, meta downloadOriginMeta, fn func() (dlTask, *core.ApiError)) {
	v.workDownload(func() (string, *core.ApiError) {
		t, e := fn()
		if e == nil && t.TaskId != "" {
			v.recordDownloadOriginMeta(t.TaskId, meta)
		}
		return dlTR(k), e
	})
}
func dlCapIf(on bool, x string, c s.Color) {
	callIf(on, func() { prettyText(x).Style(s.FontSize(design.TokensOf().Type.Caption), s.TextColor(c)) })
}
func dlCatBadge(on bool, k, l string, st design.StateKind, w float32) {
	dlKeyed(on, k, collapseTransition(), func() { b := smBadge(l, st, badgeSoft); callIf(w > 0, func() { b.Style(s.MinWidth(w)) }) })
}
func dlBtn(on bool, mk func() dlEl, aria string, dis bool, fn func()) {
	callIf(on, func() {
		b := mk().Disabled(dis)
		dlDo(func() { callIf(aria != "", func() { b.Label(aria) }) }, func() { callIf(fn != nil, func() { b.OnClick(fn) }) })()
	})
}
func dlIconBtn(on bool, mk func(func() *ui.SVG, string) dlEl, ic func() *ui.SVG, tip, aria string, dis bool, fn func()) {
	dlBtn(on, func() dlEl { return mk(ic, tip) }, aria, dis, fn)
}
func dlActBtn(on bool, mk func(string) dlEl, txt, aria string, dis bool, fn func()) {
	dlBtn(on, func() dlEl { return mk(txt) }, aria, dis, fn)
}
func (st *modelResolveState) invalidate(src, tok string) {
	callIf(st.cancel != nil, func() { st.cancel(); st.cancel = nil })
	st.reqID, st.source, st.tokenEnv, st.resolving, st.resolved, st.errText = st.reqID+1, src, tok, false, nil, ""
	mb := st.mailbox
	callIf(mb != nil, func() { mb.mu.Lock(); mb.latest, mb.pending = st.reqID, nil; mb.mu.Unlock() })
}
func (v *viewState) ensureDownloadsUI() *downloadsUIState {
	def, ms, hf := v.effectiveDownloadSource(), core.DownloadSourceModelScope, core.DownloadSourceHuggingFace
	callIf(v.downloadsUI == nil, func() { v.downloadsUI = &downloadsUIState{modelSource: def, polystrataModelSource: def} })
	st := v.downloadsUI
	dlIM(&st.selectedRelease, &st.selectedPlatform, &st.selectedBuild)
	pm, cr := &st.polystrataModelSource, &st.customModelResolve
	dlDo(func() { setIf(&st.modelSource, st.modelSource != ms && st.modelSource != hf, def) }, func() { setIf(pm, *pm != ms && *pm != hf && *pm != "auto", def) }, func() { callIf(*cr == nil, func() { *cr = &modelResolveState{} }) }, func() { callIf((*cr).mailbox == nil, func() { (*cr).mailbox = &modelResolveMailbox{} }) })()
	return st
}
func (v *viewState) downloadsHostPlatform() string {
	return cmp.Or(trim(v.ensureDownloadsUI().hostPlatform), core.CurrentPlatform())
}
func (v *viewState) engineCatalogRegistry() *core.EngineCatalogRegistry {
	return pick(v.engineCatalog != nil, v.engineCatalog, core.DefaultEngineCatalog())
}
func (st *downloadsUIState) openEngineDrawer(f, r, p, b string) {
	st.modelDrawerOpen, st.engineDrawerOpen, st.engineDrawerFamilyID = false, true, f
	dlDo(func() { callIf(r != "", func() { st.selectedRelease[f] = r }) }, func() { callIf(p != "", func() { st.selectedPlatform[f] = p }) }, func() { callIf(b != "", func() { st.selectedBuild[f] = b }) })()
}
func (st *downloadsUIState) dlSetSrc(src string, c bool) {
	n := core.NormalizeDownloadSource(src)
	st.modelSource, st.polystrataModelSource, st.sourceCustomized = n, n, c
}
func (st *downloadsUIState) applyDefaultModelSource(s string) { st.dlSetSrc(s, false) }
func (st *downloadsUIState) setDirectModelSource(s string)    { st.dlSetSrc(s, true) }
func (v *viewState) remoteEngineUI() *downloadsUIState {
	st := &v.nodes.remoteEngineSelection
	dlIM(&st.selectedRelease, &st.selectedBuild, &st.selectedPlatform)
	return st
}
func (sc downloadsScope) includes(k string) bool {
	return pick(sc == downloadsScopeModels, !isEngineDownloadKind(k), sc != downloadsScopeEngines || isEngineDownloadKind(k))
}
func (v *viewState) isDownloadVisibleInCard(d dlTask) bool { return d.State != "done" && !v.isDownloadDismissed(d) }
func (v *viewState) activeDownloads() []core.RemoteDownloadTask {
	if v.remoteView() {
		n := v.activeNode()
		return visibleRemoteDownloads(n.Downloads, v.nodes.engineUpdateTargets[n.Record.NodeID])
	}
	return mapTo(keepWhere(v.downloads, v.isDownloadVisibleInCard), func(d dlTask) dlRemTask {
		return dlRemTask{TaskID: d.TaskId, Kind: d.Kind, Title: cmp.Or(d.DisplayName, d.OutName), Source: d.ModelSource, SourceURL: d.SourceUrl, State: d.State, DownloadedBytes: d.DownloadedBytes, TotalBytes: derefOr(d.TotalBytes), BytesPerSecond: derefOr(d.BytesPerSecond), Percent: cmp.Or(d.OverallPercent, d.Percent), StartedAt: d.StartedAt, FinishedAt: d.FinishedAt}
	})
}
func (v *viewState) activeEngineInstallCount() int {
	return countWhere(v.activeDownloads(), func(t dlRemTask) bool { return dlAct(t.State) && isEngineDownloadKind(t.Kind) })
}
func (v *viewState) downloadsPage() string {
	act := keepWhere(v.activeDownloads(), func(t dlRemTask) bool { return !terminal(t.State) })
	he, hm := dlAny(act, func(t dlRemTask) bool { return isEngineDownloadKind(t.Kind) }), dlAny(act, func(t dlRemTask) bool { return !isEngineDownloadKind(t.Kind) })
	return pick(he && !hm, "engines", "models")
}
func (v *viewState) renderActiveDownloadsCard(scope downloadsScope) {
	dls, t, tt, n := keepWhere(v.activeDownloads(), func(t dlRemTask) bool { return scope.includes(t.Kind) }), design.TokensOf(), tr("downloads.section.tasks"), v.activeNode()
	hdr := dlDo(func() { ndTxt(tt, t.Type.Section, t.Color.FgPrimary, s.FontWeight(s.Bold)) }, func() { dlSoft(strconv.Itoa(len(dls)), dlSN) })
	body := dlDo(func() { hRow(t.Space.Rel.Atomic, hdr) }, func() { vStack(0, func() { v.downloadsView(scope) }) })
	dlRev(pick(v.remoteView(), "active-downloads-card-"+n.Record.NodeID, "active-downloads-card-local"), len(dls) > 0, pick(v.remoteView(), func() { v.renderRemoteDownloadsCard(n, dls) }, func() { cardColumn(t.Space.Rel.Tight, body).Key("library-downloads-card") }))
}
func (v *viewState) renderActiveLibraryDrawers() {
	v.modelEngineDialog()
	rem, n := v.remoteView(), ndSnap{}
	callIf(rem, func() { n = v.activeNode() })
	ndIf(rem, dlDo(func() { v.renderModelDetailDrawer(true, n, nodeAssetScan(n)) }, func() { v.renderEngineDetailDrawer(true, n) }), dlDo(v.standaloneDrawer, v.standaloneStopDialog, func() { v.renderEngineDetailDrawer(false, n) }, func() { v.renderModelDetailDrawer(false, n, inferyard.AssetScan{}) }))
	v.renderModelFamilyDrawer()
}
func (v *viewState) copyDownloadText(lbl, val string) {
	v.copyToClipboard(val, dlTRf("downloads.toast.copied", "label", lbl), dlTRf("downloads.toast.copy_failed", "label", lbl), nil)
}
func (v *viewState) openDownloadURL(_, raw string) {
	m := dlTR("downloads.toast.open_url_failed")
	fail := func(e error) { callIf(e != nil, func() { v.enqueueErrorToast(m) }) }
	callIf(strings.HasPrefix(raw, "https://"), func() { ui.Current().OpenURLThen(raw, fail) })
}
func downloadURLError(val string) string {
	u, err := url.Parse(trim(val))
	return pick(val == "", "", pick(err != nil || u.Scheme != "https" || u.Host == "", dlTR("downloads.validation.https_url"), ""))
}
func customModelURLError(val string) string {
	t := trim(val)
	return pick(t == "", "", cmp.Or(downloadURLError(t), pick(core.IsSupportedModelURL(t), "", dlTR("downloads.validation.model_url"))))
}
func catalogHumanSize(b int64) string {
	return pick(b <= 0, dlTR("downloads.size.unknown"), formatDownloadBytes(b))
}
func (v *viewState) downloadsModelsTab() {
	st, t := v.ensureDownloadsUI(), design.TokensOf()
	vStack(t.Space.Rel.Section, func() {
		v.renderLocalUnifiedModelCatalog(st)
		res, urlSig, tokSig := st.customModelResolve, bindSignal(&st.customModelURL, false), bindSignal(&v.tokenEnv, false)
		syncIn := func(peek bool) (string, string) {
			raw, tok := pick(peek, urlSig.Peek(), urlSig.Get()), pick(peek, tokSig.Peek(), tokSig.Get())
			st.customModelURL, v.tokenEnv = raw, tok
			trm, mb := trim(raw), res.mailbox
			callIf(res.source != trm || res.tokenEnv != tok, func() { res.invalidate(trm, tok) })
			mb.mu.Lock()
			p := mb.pending
			mb.pending = nil
			mb.mu.Unlock()
			callIf(p != nil && p.reqID == res.reqID && p.source == trm && p.tokenEnv == tok, func() { res.resolving, res.resolved, res.errText = false, p.resolved, p.errText })
			return trm, tok
		}
		design.FoldKeyed("downloads-custom-model-url", tr("downloads.models.custom_url_fold"), func() {
			vStack(t.Space.Rel.Tight, func() {
				submit := v.act(func() {
					trm, tok := syncIn(true)
					in := localCustomModelDownloadIntent(cmp.Or(pick(res.resolved != nil, derefOr(res.resolved).PinnedURL, ""), trm), tok, res.resolved)
					callIf(!v.busy && trm != "" && customModelURLError(trm) == "" && tokenNameError(tok) == "", func() { v.requestModelDownload(in) })
				})
				monoFieldWithSubmit(tr("downloads.models.custom_url_label"), tr("downloads.models.custom_url_desc"), "", customModelURLError(st.customModelURL), &st.customModelURL, submit)
				aL, aD := tr("downloads.models.token_env_label"), tr("downloads.models.token_env_desc")
				design.FoldKeyed("downloads-custom-model-auth", tr("downloads.models.auth_fold"), func() { monoFieldWithSubmit(aL, aD, "", tokenNameError(v.tokenEnv), &v.tokenEnv, submit) })
				ui.Dynamic(func() {
					trm, tok := syncIn(false)
					tokOK := tokenNameError(tok) == ""
					onRes := v.act(func() {
						callIf(res.mailbox == nil, func() { res.mailbox = &modelResolveMailbox{} })
						res.invalidate(trm, tok)
						ndIf(v.service == nil, func() { res.errText = dlTR("downloads.resolve.service_not_ready") }, func() {
							reqCtx, cancel := context.WithCancel(v.nodeContext())
							res.cancel, res.resolving = cancel, true
							reqID, mb := res.reqID, res.mailbox
							go func() {
								defer cancel()
								resolved, err := v.service.ResolveModelURL(reqCtx, trm, tok)
								msg, cause := "", ""
								callIf(err != nil, func() { msg, cause = cmp.Or(err.Message, human(err.Code)), stringDetail(err.Details, "failure_cause") })
								out := &modelResolveOutcome{reqID: reqID, source: trm, tokenEnv: tok, resolved: pick(err == nil, &resolved, (*inferyard.ModelResolve)(nil)), errText: pick(err == nil, "", pick(cause != "", dlTRf("downloads.resolve.error_with_cause", "message", msg, "cause", human(cause)), msg))}
								mb.mu.Lock()
								stale := mb.latest != reqID
								setIf(&mb.pending, !stale, out)
								mb.mu.Unlock()
								callIf(!stale && reqCtx.Err() == nil, func() { v.updateViewIfActive(ndNoop) })
							}()
						})
					})
					resD, dlD := v.busy || res.resolving || trm == "" || !core.IsResolvableModelURL(trm) || !tokOK, v.busy || trm == "" || customModelURLError(trm) != "" || !tokOK
					rL, dL, dA := tr("downloads.models.resolve_url"), tr("common.action.download_model"), tr("downloads.models.download_custom_label")
					dialogActionsRow(dlDo(func() { outlineButton(rL).Disabled(resD).OnClick(onRes) }, func() { dlActBtn(true, primaryButton, dL, dA, dlD, submit) }))
				})
				rBody := func() {
					syncIn(false)
					rOK := func() {
						r := res.resolved
						cpPin, pT, cT, rvT, fT := v.act(func() { v.copyDownloadText(tr("downloads.copy_subject.pinned_url"), r.PinnedURL) }), trf("downloads.models.resolved_pinned_url", "url", r.PinnedURL), tr("downloads.models.copy_pinned_url"), trf("downloads.models.resolved_revision", "revision", r.Revision), trf("downloads.models.resolved_file", "filename", r.Filename, "size", catalogHumanSize(derefOr(r.Bytes)))
						hR := dlDo(func() { secondaryCaption(pT).Style(dlGrow, dlMin0).Selectable() }, func() { outlineIconButton(remixicon.Copy, cT).Style(dlNoSh).OnClick(cpPin) })
						insetColumn("custom-model-resolved-inset", dlDo(func() { ui.Text(rvT).Selectable().Style(s.FontSize(t.Type.Caption), s.FontFeatures("tnum")) }, func() { captionNum(fT) }, func() { hRow(t.Space.Rel.Atomic, hR) }))
					}
					ndCol("custom-model-resolution-body", 0, dlDo(func() {
						callIf(res.resolving, func() {
							hCenter(t.Space.Rel.Tight, func() {
								design.DotLoader(dots.PatternOrbit, 12, t.Color.Active.Solid, "")
								mutedCaption(tr("downloads.models.resolving"))
							})
						})
					}, func() {
						dlCapIf(!res.resolving && res.errText != "", res.errText, design.StateScale(design.StateDanger).Fg)
					}, func() { callIf(!res.resolving && res.errText == "" && res.resolved != nil, rOK) }), sizeHeightTransition())
				}
				ui.DynamicOn(func() bool { syncIn(false); return res.resolving || res.errText != "" || res.resolved != nil }, func(show bool) { dlRev("custom-model-resolution-reveal", show, func() { ui.Dynamic(rBody) }) })
			})
		})
	}).Key("downloads-models-tab")
}
func isCUDAEngineBuild(b core.EnginePlatformBuild) bool {
	return dlHas(dlLow(b.Variant+" "+b.Profile), "cuda")
}
func dlHasNVIDIA(x string) bool {
	return hasAnySubstring(dlLow(x), "nvidia", "geforce", "rtx", "quadro", "tesla")
}
func dlSnapHasNVIDIA(raw json.RawMessage) bool {
	snap, err := parseDeviceSnapshot(raw)
	return err == nil && snap != nil && dlAny(nodeHardware(snap).object("gpu").list("devices"), func(raw any) bool {
		g := deviceItem(raw)
		return dlEq(trim(g.valueWithMissing("vendor", "")), "nvidia") || dlHasNVIDIA(g.valueWithMissing("name", ""))
	})
}
func nodePrefersCUDA(n core.NodeSnapshot) bool {
	return dlHasNVIDIA(n.Record.HardwareSummary) || dlSnapHasNVIDIA(n.DeviceSnapshot.Snapshot)
}
func (v *viewState) localPrefersCUDA() bool {
	rec, ok := core.ParseStarterRecommendation(v.device.Snapshot)
	return (ok && rec.Backend == "cuda") || dlSnapHasNVIDIA(v.device.Snapshot)
}
func pickEngineBuildForIDPref(wantID string, builds []core.EnginePlatformBuild, preferCUDA bool) core.EnginePlatformBuild {
	b, _ := findFirstMatch(builds, func(b dlBld) bool { return b.ID == wantID }, func(b dlBld) bool { return preferCUDA && isCUDAEngineBuild(b) }, func(dlBld) bool { return true })
	return b
}
func pickEngineBuildForPlatformPref(st *downloadsUIState, f string, rel dlRel, p string, cuda bool) dlBld {
	bs := rel.BuildsForPlatform(p)
	return pick(len(bs) > 0, pickEngineBuildForIDPref(st.selectedBuild[f], bs, cuda), rel.Builds[0])
}
func pickEngineBuildForPlatform(st *downloadsUIState, f string, rel core.EngineRelease, p string) core.EnginePlatformBuild {
	return pickEngineBuildForPlatformPref(st, f, rel, p, false)
}
func engineReleaseOptionLabel(rel core.EngineRelease) string {
	lbl := rel.Version + " · " + core.DistributionLabel(rel.Distribution) + " · " + core.ChannelLabel(rel.Channel)
	return pick(rel.Recommended, dlTRf("downloads.engine_drawer.release_recommended", "label", lbl), lbl)
}
func resolveEngineRelease(wantID string, rels []core.EngineRelease) core.EngineRelease {
	return orDefault(rels, func(r dlRel) bool { return r.ID == wantID })
}
func resolveEngineReleaseForInstall(wantID string, rels []dlRel, host string) dlRel {
	okB := func(b dlBld) bool { return dlCI(b, host) || b.AcquireMode == core.EngineAcquireManagedSetup }
	r, _ := findFirstMatch(rels, func(r dlRel) bool { return r.ID == wantID }, func(r dlRel) bool { return dlAny(r.Builds, okB) }, func(dlRel) bool { return true })
	return r
}
func enginePlatformSummary(rel dlRel) string {
	return strings.Join(mapTo(rel.Platforms(), core.PlatformLabel), dlTR("common.list_separator"))
}
func engineCatalogMeta(fam dlFam, rel dlRel, b dlBld, ex ...string) string {
	return joinParts(slices.Compact(nonEmptyStrings(append([]string{core.ModelFormatLabel(fam.ModelFormat), core.DistributionLabel(rel.Distribution), rel.Version, core.PlatformLabel(b.Platform), b.Variant}, ex...)...)))
}
func dlEngFam(e dlEng, id string) bool {
	return e.Family == id || (id == "llama-cpp" && e.Family == "" && dlHas(dlLow(e.Name), "llama"))
}
func (v *viewState) isEngineFamilyInstalled(id string) bool {
	return dlAny(v.registry.Engines, func(e dlEng) bool { return dlEngFam(e, id) })
}
func (v *viewState) isCatalogEngineBuildInstalled(famID string, rel core.EngineRelease, b core.EnginePlatformBuild, host string) bool {
	norm := func(raw string) string { return strings.TrimPrefix(lowerTrim(raw), "v") }
	wantV, chkCUDA, wantCUDA := norm(rel.Version), famID == "llama-cpp" && len(rel.BuildsForPlatform(host)) > 1, isCUDAEngineBuild(b)
	return v.isEngineFamilyInstalled(famID) && dlAny(v.registry.Engines, func(e dlEng) bool {
		el := v.eligibility(e.Name)
		verOK := wantV == "" || norm(e.Version) == wantV || norm(el.Version) == wantV || (el.State == core.EngineCheckEligible && norm(el.Release) == wantV) || dlHas(dlLow(e.Name), wantV)
		return dlEngFam(e, famID) && verOK && (!chkCUDA || hasAnySubstring(dlLow(e.Distribution+" "+e.Path+" "+e.Name), "cuda") == wantCUDA)
	})
}
func (v *viewState) isEngineFamilyDownloading(fam dlFam) bool {
	hasU := func(u string) bool {
		okB := func(b dlBld) bool { return b.PrimaryURL() != "" && u == b.PrimaryURL() }
		return dlAny(fam.Releases, func(r dlRel) bool { return dlAny(r.Builds, okB) })
	}
	return dlAny(v.downloads, func(t dlTask) bool {
		return dlAct(t.State) && ((fam.ID == "polystrata" && t.Kind == "polystrata") || ((t.Kind == "engine" || t.Kind == "engine_install") && v.downloadTaskInCurrentWorkspace(t) && (strings.HasPrefix(t.RequestedSourceUrl, fam.ID+":") || (fam.ID == "llama-cpp" && (t.DisplayName == "llama-server" || dlHas(dlLow(t.SourceUrl), "llama"))) || hasU(t.SourceUrl))))
	})
}
func polystrataEngineRequestForBuild(rel core.EngineRelease, b core.EnginePlatformBuild) core.PolystrataSetupRequest {
	req := core.PolystrataSetupRequest{EngineOnly: true, DisplayVersion: trim(rel.Version), Backend: pick(strings.HasPrefix(b.Platform, "darwin/"), "metal", "cuda")}
	dlEach(b.Artifacts, func(a core.EngineArtifact) {
		setIf(&req.Source, a.Role == "source", cmp.Or(req.Source, trim(a.URL)))
		callIf(a.Role == "engine" && req.PrebuiltSource == "", func() { req.PrebuiltSource, req.PrebuiltSHA256 = trim(a.URL), trim(a.SHA256) })
	})
	return req
}
func strataEngineRequestForBuild(rel core.EngineRelease, b core.EnginePlatformBuild) core.StrataSetupRequest {
	req := core.StrataSetupRequest{DisplayVersion: trim(rel.Version)}
	dlEach(b.Artifacts, func(a core.EngineArtifact) {
		callIf(a.Role == "engine", func() { req.TerminalURL, req.TerminalSHA256 = trim(a.URL), trim(a.SHA256) })
		dir, _ := path.Split(trim(a.URL))
		setIf(&req.FeedURL, a.Role == "update_feed" && dir != "", dlTrimSfx(dir, "/"))
	})
	return req
}
func (v *viewState) engineHardwareIncompat(isRem bool, node ndSnap, famID, plat string) (string, string) {
	if plat != "" && !strings.HasPrefix(plat, "darwin/") {
		return "", ""
	}
	if isRem {
		return core.SnapshotEngineHardwareIncompatReason(famID, node.DeviceSnapshot.Snapshot)
	}
	if len(v.device.Snapshot) > 0 {
		if code, detail := core.SnapshotEngineHardwareIncompatReason(famID, v.device.Snapshot); code != "" {
			return code, detail
		}
	}
	return core.HostEngineHardwareIncompatReason(famID)
}
func (v *viewState) startLocalEngineDownload(fam dlFam, rel dlRel, b dlBld, host string) (string, bool, func()) {
	q := func(k string, fn func() (dlTask, *core.ApiError)) func() { return func() { v.dlTaskToast(k, fn) } }
	_, hwDetail := v.engineHardwareIncompat(false, ndSnap{}, fam.ID, host)
	if b.AcquireMode == core.EngineAcquireManagedSetup && (b.Platform == host || b.Platform == "any") && hwDetail == "" {
		sm := core.ManagedStrataInstallMode
		isB := func(t dlTask) bool { return dlAct(t.State) && (t.Kind == "polystrata" || t.Kind == sm) }
		sR, pR := strataEngineRequestForBuild(rel, b), polystrataEngineRequestForBuild(rel, b)
		onS, onP := q("downloads.toast.queued", func() (dlTask, *core.ApiError) { return v.service.CreateStrataSetup(sR, nil) }), q("downloads.toast.polystrata_started", func() (dlTask, *core.ApiError) { return v.service.CreatePolystrataSetup(pR) })
		return "install", dlAny(v.downloads, isB), pick(fam.ID == inferyard.StrataFamily, onS, onP)
	}
	if b.CanManagedVenvInstallOn(host) && hwDetail == "" {
		req := core.ManagedEngineInstallRequest{Family: fam.ID, ReleaseID: rel.ID, BuildID: b.ID}
		return "install", v.isEngineFamilyDownloading(fam), q("downloads.toast.queued", func() (dlTask, *core.ApiError) { return v.service.CreateManagedEngineInstall(v.ctx, req) })
	}
	src := b.PrimaryURL()
	if b.CanDirectDownloadOn(host) && hwDetail == "" {
		inW := v.downloadTaskInCurrentWorkspace
		isD := func(t dlTask) bool { return t.Kind == "engine" && dlAct(t.State) && t.SourceUrl == src && inW(t) }
		goD := q("downloads.toast.queued", func() (dlTask, *core.ApiError) { return v.service.CreateEngineDownload(src, "") })
		return "download", src != "" && dlAny(v.downloads, isD), func() { callIf(downloadURLError(src) == "", goD) }
	}
	return pick(src != "", "link", ""), false, pick(src != "", func() { v.openDownloadURL(fam.Name, src) }, (func())(nil))
}
func dlEngBadgeW() float32 {
	t := design.TokensOf()
	return dotBadgeMinWidth(ui.Current().Theme().Rem(.86), 2*t.Space.Rel.Tight+2, tr("downloads.badge.installing"), tr("downloads.badge.installed"), tr("common.badge.linked"))
}
func (v *viewState) catalogHomepageBtn(fam dlFam, rel dlRel) {
	hp, lbl := core.EngineFamilyHomepageURL(fam.ID, "", rel.Version, rel.Distribution), trf("downloads.engines.homepage_label", "id", fam.ID)
	dlIconBtn(hp != "", cardGhostIconButton, remixicon.Globe, lbl, lbl, false, v.act(func() { v.openDownloadURL(fam.Name, hp) }))
}
func (v *viewState) renderCatalogEngineRow(sp catalogEngineRowSpec) {
	t, canO := design.TokensOf(), sp.onOpen != nil
	row := ui.Row().Key(sp.key).Style(dlFill, s.Align(s.Center), s.Gap(t.Space.Rel.Group), s.Padding(t.Space.Inset.NestedX, t.Card.PaddingX), s.Radius(t.Radius.Control))
	hov, bSt, trFn, recL, oLbl := s.Of(s.Cursor(s.CursorPointer), s.Hover(s.Background(t.Color.SurfaceHover)), s.Pressed(s.Background(t.Color.SurfacePressed))), s.Of(dlGrow, dlMin0, s.Gap(t.Space.Rel.Atomic), sizeHeightTransition()), pick(canO, truncTextNoFocus, truncText), tr("engines.badge.recommended"), cmp.Or(sp.openLabel, sp.fam.Name)
	dlDo(func() { callIf(sp.selected, func() { row.Style(s.Background(t.Color.AccentSelection)) }) }, func() { callIf(!sp.selected && canO, func() { row.Style(hov) }) }, func() { callIf(canO, func() { row.Role(ui.RoleGroup).Focusable().Label(oLbl).OnClick(sp.onOpen) }) })()
	titleFn := func() { trFn(sp.fam.Name, t.Type.Body, 700, t.Color.FgPrimary, false) }
	actWrap := func() {
		aw := ui.Row().Style(dlNoSh, s.Align(s.Center), s.Gap(t.Space.Rel.Tight))
		callIf(canO, func() { aw.OnClick(ndNoop) })
		design.TooltipGroup(aw, sp.actions)
	}
	topB := dlDo(titleFn, func() { dlKeyed(sp.showRec, sp.key+"-rec-badge", collapseTransition(), func() { txtOf("· "+recL, t.Type.Caption, t.Color.AccentFg, s.FontWeight(600), s.SingleLine(true), dlNoSh) }) }, sp.statusBadges)
	bodyC := dlDo(func() { hWrapCenter(t.Space.Rel.Tight, topB) }, sp.metaLine, func() { dlMutedIf(sp.fam.Description != "", sp.fam.Description) })
	shB := dlDo(func() { callIf(sp.actions != nil, actWrap) }, func() { callIf(canO, func() { decorIcon(remixicon.ChevronRight, 14, t.Color.FgTertiary) }) })
	row.Children(dlDo(func() { engineIconBox(sp.fam.Name+" "+sp.fam.ID, engineRowIconSize, t.Radius.Control) }, func() { ui.Column().Key(sp.key + "-body").Style(bSt).Children(bodyC) }, func() { hShrink(t.Space.Rel.Tight, shB) }))
}
func (v *viewState) renderManagedCatalogEngineRow(isRem bool, node ndSnap, assets inferyard.AssetScan, st *downloadsUIState, fam dlFam, plat string, prefCUDA, showRec bool) {
	rel := resolveEngineReleaseForInstall(st.selectedRelease[fam.ID], pick(isRem, fam.Releases, fam.ReleasesForPlatform(plat, false)), plat)
	b, nd := pickEngineBuildForPlatformPref(st, fam.ID, rel, plat, prefCUDA), &v.nodes
	_, hwDetail := v.engineHardwareIncompat(isRem, node, fam.ID, plat)
	installed, installing, installable, exactInst, isUpg, locAct, req, targetName, locKind, locRun := false, false, false, false, false, false, core.NodeDownloadStartRequest{}, "", "", (func())(nil)
	if isRem {
		req, targetName, isUpg = remoteEngineRequestForTarget(node, fam, rel, b, false, "")
		alt := pick(fam.ID == "llama-cpp", "llama-server", fam.ID)
		hasFam := dlAny(assets.Engines, func(e inferyard.ScannedEngine) bool { return hasAnySubstring(dlLow(e.Path), fam.ID, alt) })
		exactInst, installable, installing = remoteEngineExactBuildInstalled(node, fam, rel, b), remoteEngineBuildInstallable(b, plat) && hwDetail == "", remoteDownloadInFlight(node, req.Title, req.SourceURL)
		installed = exactInst || (hasFam && !isUpg && len(rel.BuildsForPlatform(plat)) <= 1)
	} else {
		installed, installing = v.isCatalogEngineBuildInstalled(fam.ID, rel, b, plat), v.isEngineFamilyDownloading(fam)
		locKind, locAct, locRun = v.startLocalEngineDownload(fam, rel, b, plat)
	}
	meta := pick(isRem, engineCatalogMeta(fam, rel, b), engineCatalogMeta(fam, rel, b, core.ChannelLabel(rel.Channel), pick(b.TotalBytes() > 0, catalogHumanSize(b.TotalBytes()), "")))
	onRemO := dlDo(func() { nd.remoteEngineDetails, nd.remoteEngineUpgradeExplicit = fam.ID, false }, func() { nd.remoteEngineUpgradePath = "" }, func() { st.selectedRelease[fam.ID], st.selectedBuild[fam.ID] = rel.ID, b.ID })
	remL, remF, oIB, rD := remoteEngineActionLabel(isUpg), v.act(func() { v.requestNodeDownloadWithTarget(node, req, targetName, nil) }), outlineIconButton, !node.Online || v.busy || installing || exactInst
	lP, lI, lD, lF, lOn, rA := trf("downloads.action.open_download_page_label", "id", fam.ID), trf("downloads.engines.install_label", "id", fam.ID), locAct || installed || v.busy, v.act(locRun), pick(!locAct && !installed, v.act(locRun), (func())(nil)), remL+" · "+fam.Name
	remA, locA := func() { dlIconBtn(installable, oIB, remixicon.Download, remL, rA, rD, remF) }, dlDo(func() { dlIconBtn(locKind == "link", oIB, remixicon.ExternalLink, lP, "", false, lF) }, func() { dlIconBtn(locKind != "" && locKind != "link", oIB, remixicon.Download, lI, "", lD, lOn) })
	stB := func() {
		k, bw := pick(isRem, "remote-cat-eng-status-", "cat-eng-status-")+fam.ID, dlEngBadgeW()
		dlCatBadge(isRem && installing, k, tr("downloads.badge.installing"), dlSA, bw)
		dlCatBadge(!(isRem && installing) && (installed || (!isRem && installing)), k, tr(pick(installed, "downloads.badge.installed", "downloads.badge.installing")), pick(installed, dlSS, dlSA), bw)
		dlCatBadge(hwDetail != "" && !installed && !installing, k+"-hw", trf("downloads.engine_drawer.hardware_badge", "requirement", hwDetail), dlSW, 0)
		dlCatBadge(isRem && hwDetail == "" && !installing && !installed && !installable, k, pick(b.AcquireMode == core.EngineAcquireManagedSetup, tr("nodes.lib.cli_setup_badge"), core.AcquireModeLabel(b.AcquireMode)), dlSN, 0)
	}
	v.renderCatalogEngineRow(catalogEngineRowSpec{key: pick(isRem, "remote-cat-eng-", "downloads-engine-") + fam.ID, selected: pick(isRem, nd.remoteEngineDetails == fam.ID, st.engineDrawerOpen && st.engineDrawerFamilyID == fam.ID), showRec: showRec, fam: fam, openLabel: trf("downloads.engines.versions_urls_label", "id", fam.ID), onOpen: v.act(func() { ndIf(isRem, onRemO, func() { st.openEngineDrawer(fam.ID, rel.ID, b.Platform, b.ID) }) }), metaLine: func() { captionNum(meta).Style(dlMin0) }, actions: dlDo(func() { v.catalogHomepageBtn(fam, rel) }, pick(isRem, remA, locA)), statusBadges: stB})
}
func (v *viewState) downloadsEnginesTab() {
	st, t, host, instB := v.ensureDownloadsUI(), design.TokensOf(), v.downloadsHostPlatform(), v.isCatalogEngineBuildInstalled
	rec, prefCUDA, hasSupp, zS, zA := v.recommendedEngineFamilies(), v.localPrefersCUDA(), false, ndSnap{}, inferyard.AssetScan{}
	var managed, managedRest, extApps, otherPlat []dlFam
	dlEach(v.engineCatalogRegistry().Families(), func(fam dlFam) {
		hrs := fam.ReleasesForPlatform(host, false)
		pushIf(&otherPlat, len(hrs) == 0, fam)
		pushIf(&extApps, len(hrs) > 0 && fam.ExternalApp, fam)
		callIf(len(hrs) > 0 && !fam.ExternalApp, func() {
			hasSupp = true
			rel := resolveEngineReleaseForInstall(st.selectedRelease[fam.ID], hrs, host)
			bs := rel.BuildsForPlatform(host)
			pushIf(pick(rec[fam.ID], &managed, &managedRest), !v.isEngineFamilyInstalled(fam.ID) || (len(bs) > 1 && dlAny(bs, func(b dlBld) bool { return dlCI(b, host) && !instB(fam.ID, rel, b, host) })), fam)
		})
	})
	managed = append(managed, managedRest...)
	vStack(t.Space.Rel.Section, func() {
		cP := s.Of(dlFM, s.Padding(t.Space.Inset.ControlY, 0), s.Gap(0), s.Overflow(s.Clip))
		mCol := func() {
			staggerColumn("downloads-catalog-engines-list", 0, func(items *design.StaggerList) {
				for i, fc := range managed {
					idx, fam := i, fc
					items.Item("cat-eng-"+fam.ID, func() {
						callIf(idx > 0, func() { cardDivider() })
						v.renderManagedCatalogEngineRow(false, zS, zA, st, fam, host, prefCUDA, rec[fam.ID])
					})
				}
			})
		}
		collapseReveal("downloads-catalog-engines-section", len(managed) > 0, t.Space.Rel.Tight, dlDo(func() { heading(tr("library.section.catalog_engines"), 2) }, func() { design.ApplyMaterial(ui.Column().Style(cP), design.MaterialCard).Children(mCol) }))
		dlSecIf(len(managed) == 0 && !hasSupp, tr("downloads.engines.none_available"))
		extRows := func() {
			bw, lk := dlEngBadgeW(), tr("common.badge.linked")
			for i, fam := range extApps {
				callIf(i > 0, func() { cardDivider() })
				rel := resolveEngineRelease(st.selectedRelease[fam.ID], fam.ReleasesForPlatform(host, false))
				b := pickEngineBuildForPlatform(st, fam.ID, rel, host)
				wL, lL, inst, u := trf("downloads.engines.open_website_label", "id", fam.ID), trf("downloads.engines.link_label", "id", fam.ID), v.isEngineFamilyInstalled(fam.ID), b.PrimaryURL()
				wF, lF := v.act(func() { v.openDownloadURL(fam.Name, u) }), v.act(func() { v.openLocalEngineWizard(fam.ID) })
				v.renderCatalogEngineRow(catalogEngineRowSpec{key: "downloads-ext-" + fam.ID, showRec: rec[fam.ID], fam: fam, statusBadges: func() { dlCatBadge(inst, "cat-ext-status-"+fam.ID, lk, dlSS, bw) }, metaLine: func() { captionNum(engineCatalogMeta(fam, rel, b)) }, actions: dlDo(func() { outlineIconButton(remixicon.ExternalLink, wL).OnClick(wF) }, func() { outlineIconButton(remixicon.Link, lL).OnClick(lF) })})
			}
		}
		callIf(len(extApps) > 0, func() {
			vStack(t.Space.Rel.Tight, dlDo(func() { heading(tr("downloads.engines.external_apps"), 2) }, func() { design.ApplyMaterial(ui.Column().Style(cP), design.MaterialCard).Children(extRows) }))
		})
		othRows := func() {
			for i, fam := range otherPlat {
				callIf(i > 0, func() { cardDivider() })
				rel := resolveEngineRelease(st.selectedRelease[fam.ID], fam.Releases)
				plat := cmp.Or(orDefault(rel.Platforms(), nil), "any")
				b := orDefault(rel.BuildsForPlatform(plat), nil)
				setIf(&b, b.ID == "", rel.Builds[0])
				mTxt := joinParts(nonEmptyStrings(core.ModelFormatLabel(fam.ModelFormat), enginePlatformSummary(rel)))
				v.renderCatalogEngineRow(catalogEngineRowSpec{key: "downloads-other-engine-" + fam.ID, selected: st.engineDrawerOpen && st.engineDrawerFamilyID == fam.ID, fam: fam, openLabel: trf("downloads.engines.versions_urls_label", "id", fam.ID), onOpen: v.act(func() { st.openEngineDrawer(fam.ID, rel.ID, plat, b.ID) }), metaLine: func() { mutedCaption(mTxt) }})
			}
		}
		oLbl, oFn := trf("downloads.engines.other_platform_fold", "count", strconv.Itoa(len(otherPlat))), func() { vStack(0, othRows) }
		callIf(len(otherPlat) > 0, func() { design.FoldKeyed("downloads-other-platform-engines", oLbl, oFn) })
		urlSig := bindSignal(&st.customEngineURL, false)
		submit := v.act(func() {
			st.customEngineURL = urlSig.Peek()
			trm := trim(st.customEngineURL)
			fn := func() (dlTask, *core.ApiError) { return v.service.CreateEngineDownload(trm, "") }
			callIf(!v.busy && trm != "" && downloadURLError(trm) == "", func() { v.dlTaskToast("downloads.toast.queued", fn) })
		})
		custBody := dlDo(func() {
			monoFieldWithSubmit(tr("downloads.engines.custom_url_label"), "", "", downloadURLError(st.customEngineURL), &st.customEngineURL, submit)
		}, func() {
			ui.Dynamic(func() {
				st.customEngineURL = urlSig.Get()
				trm, dL := trim(st.customEngineURL), tr("downloads.engines.download_verify")
				dis := v.busy || trm == "" || downloadURLError(trm) != ""
				dialogActionsRow(func() { primaryButton(dL).Disabled(dis).OnClick(submit) })
			})
		})
		design.FoldKeyed("downloads-custom-engine-url", tr("downloads.engines.custom_url_fold"), func() { vStack(t.Space.Rel.Tight, custBody) })
	}).Key("downloads-engines-tab")
}
func (v *viewState) dlDrawerOpen(isRem bool, rKey, lKey, title string, valid bool, locFlag *bool, onRemClose func()) (*ui.Signal[bool], bool) {
	if !isRem {
		setIf(locFlag, !valid, false)
		sig := bindSignal(locFlag, true)
		callIf(!*locFlag, func() { drawerSig(sig, drawerOptions{Key: lKey, Label: title, Title: title}, nil) })
		return sig, *locFlag
	}
	mk := func() *ui.Signal[bool] { return ui.NewSignal(valid).OwnedWrite() }
	st := pageWindowState("remote-drawer:"+rKey, func() remoteDrawerState { return remoteDrawerState{openSig: mk(), lastSynced: valid} })
	if st == nil {
		return mk(), true
	}
	callIf(st.openSig == nil, func() { st.openSig, st.lastSynced = mk(), valid })
	st.gen++
	myGen := st.gen
	st.onClose, st.lastSynced = onRemClose, valid
	ui.OnCleanup(func() { callIf(st.gen == myGen, func() { st.onClose = nil }) })
	callIf(st.openSig.Peek() != valid, func() { st.openSig.Set(valid) })
	onChg := func(next bool) { st.lastSynced = next; callIf(!next, v.act(st.onClose)) }
	watchChanges(st.openSig.Get, func(next, _ bool) { callIf(next != st.lastSynced, func() { onChg(next) }) })
	return st.openSig, true
}
func syncDrawerSelect(k, cur string, on func(string)) *string {
	p := pageWindowState(k, func() string { return cur })
	*p = cur
	sig := bindSignal(p, true, on)
	callIf(sig.Peek() != cur, func() { sig.Set(cur) })
	return p
}
func (v *viewState) dlURLWell(k, title, sz, u, sha, mID, mTip, cpA, opA, opTip, shaRev string, bold, trc, more, shaEn, showSHA, trans bool, cpU, cpS, opU func()) {
	t := design.TokensOf()
	col := ui.Column().Key(k).Style(dlFM, s.Gap(pick(trans, t.Space.Rel.Tight, t.Space.Rel.Atomic)), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))
	callIf(trans, func() { col.Style(sizeHeightTransition()) })
	fs, fg2, cL, mOpts := s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary), tr("common.copy_url"), moreMenuOptions{ID: mID, Tooltip: mTip, Items: []moreMenuItem{{Label: tr("downloads.action.copy_sha256"), Icon: remixicon.Copy, Disabled: !shaEn, OnClick: cpS}, {Label: opTip, Icon: remixicon.ExternalLink, OnClick: opU}}}
	sIt, sOp, cpF, opF := []dlFG{{Label: "SHA-256", Value: sha, Monospace: true, SingleLine: true, Copyable: true}}, factGridOptions{MaxCols: 1}, v.act(cpU), v.act(opU)
	tB := dlDo(func() { balancedText(title).Style(s.FontWeight(s.Bold)) }, func() { callIf(sz != "", func() { captionNum(sz).Style(dlSingle) }) })
	tM := dlDo(func() { truncTextMiddle(title, t.Type.Body, 600, t.Color.FgPrimary, false).Style(dlGrow, dlMin0) }, func() { callIf(sz != "", func() { captionNum(sz).Style(dlNoSh, dlSingle) }) })
	tips := dlDo(func() { cardGhostIconButton(remixicon.Copy, cL).Label(cpA).OnClick(cpF) }, func() { callIf(more, func() { moreMenuButton(mOpts) }) }, func() { dlIconBtn(!more, cardGhostIconButton, remixicon.ExternalLink, opTip, opA, false, opF) })
	at, hB, hM := t.Space.Rel.Atomic, func() { hWrapCenter(t.Space.Rel.Atomic, tB).Style(dlGrow, dlMin0) }, func() { ndRow("", t.Space.Rel.Atomic, tM, dlGrow) }
	hdr := dlDo(func() { ndIf(bold, hB, hM) }, func() { tooltipRow(at, tips) })
	shaFn := func() { factGrid(sIt, sOp) }
	rF, cF := func() { dlRev(shaRev, showSHA, shaFn) }, func() { callIf(showSHA, shaFn) }
	uF, uM := func() { ndTipTxt(u, u, t.Type.Caption, t.Color.FgSecondary, true).Selectable() }, func() { ui.Text(u).Style(dlMin0, fs, fg2).Selectable() }
	cardInsetWell(col).Children(dlDo(func() { fillRow(t.Space.Rel.Tight, hdr) }, func() { ndIf(trc, uF, uM) }, func() { ndIf(shaRev != "", rF, cF) }))
}
func (v *viewState) renderEngineDetailDrawer(isRem bool, node ndSnap) {
	nd, dTitle := &v.nodes, tr("downloads.engine_drawer.title")
	isSt := func(r dlRel) bool { return r.Channel == core.ReleaseStable || r.Channel == core.ReleaseLatest }
	filt := func(rs []dlRel, on bool) []dlRel { return dlNE(pick(on, keepWhere(rs, isSt), rs), rs) }
	clearRem := dlDo(func() { nd.remoteEngineDetails, nd.remoteEngineUpgradeExplicit = "", false }, func() { nd.remoteEngineUpgradePath = "" })
	fam, st, host, rID := dlFam{}, pick(isRem, v.remoteEngineUI(), v.ensureDownloadsUI()), pick(isRem, nodeTargetPlatform(node), v.downloadsHostPlatform()), nd.remoteEngineDetails
	isF := func(c dlFam) bool { return c.ID == rID }
	callIf(isRem && rID != "", func() { fam, _ = findOne(v.remoteEngineFamilies(node), isF) })
	callIf(!isRem && st.engineDrawerOpen, func() {
		f, ok := v.engineCatalogRegistry().FamilyByID(st.engineDrawerFamilyID)
		setIf(&fam, ok && len(f.Releases) > 0, f)
	})
	openSig, show := v.dlDrawerOpen(isRem, "remote-engine-detail-drawer", "downloads-engine-detail-drawer", dTitle, fam.ID != "", &st.engineDrawerOpen, clearRem)
	callIf(show, func() {
		hasSt, hasNonSt := dlAny(fam.Releases, isSt), dlAny(fam.Releases, func(r dlRel) bool { return !isSt(r) })
		rels, rel, plats, actPlat, builds, b := ([]dlRel)(nil), dlRel{}, ([]string)(nil), "", ([]dlBld)(nil), dlBld{}
		callIf(fam.ID != "" && len(fam.Releases) > 0, func() {
			rels = filt(fam.Releases, st.drawerStableOnly && (isRem || hasSt))
			ndIf(isRem, func() {
				rel, plats, actPlat = resolveEngineReleaseForInstall(st.selectedRelease[fam.ID], rels, host), []string{host}, host
				builds, b = rel.BuildsForPlatform(host), pickEngineBuildForPlatformPref(st, fam.ID, rel, host, nodePrefersCUDA(node))
			}, func() {
				rel = resolveEngineRelease(st.selectedRelease[fam.ID], rels)
				plats = rel.Platforms()
				cand, ok := findOne([]string{st.selectedPlatform[fam.ID], host, "any"}, func(c string) bool { return c != "" && slices.Contains(plats, c) })
				actPlat = pick(ok, cand, orDefault(plats, nil))
				builds = rel.BuildsForPlatform(actPlat)
				b = pickEngineBuildForIDPref(st.selectedBuild[fam.ID], builds, actPlat == host && v.localPrefersCUDA())
			})
		})
		hpURL, relURL, priURL := core.EngineFamilyHomepageURL(fam.ID, "", rel.Version, rel.Distribution), cmp.Or(rel.ReleaseURL, fam.ReleasesURL, fam.HomepageURL), b.PrimaryURL()
		_, hwDetail := v.engineHardwareIncompat(isRem, node, fam.ID, host)
		opts := drawerOptions{Key: pick(isRem, "remote-engine-detail-drawer", "downloads-engine-detail-drawer"), Label: dTitle, Title: fam.Name, Subtitle: joinParts(nonEmptyStrings(core.ModelFormatLabel(fam.ModelFormat), rel.Version, pick(isRem, core.PlatformLabel(host), ""))), ID: fam.ID, CopyableID: true, ScrollKey: pick(isRem, "remote-engine-drawer-scroll", "downloads-engine-drawer-scroll"), Width: currentTheme().Space(145)}
		callIf(fam.ID != "", func() {
			rTip, cTip, rOn := tr("downloads.engine_drawer.open_release_page"), tr("common.copy_url"), !isRem && relURL != "" && relURL != priURL && relURL != hpURL
			rFn, cFn := v.act(func() { v.openDownloadURL(fam.Name+" "+rel.Version, relURL) }), v.act(pick(isRem, func() { v.copyNodeText(priURL) }, func() { v.copyDownloadText(tr("downloads.engine_drawer.section.urls"), priURL) }))
			opts.HeaderToolsKey, opts.HeaderTools = [3]string{hpURL, pick(isRem, "", relURL), priURL}, dlDo(func() { v.catalogHomepageBtn(fam, rel) }, func() { dlIconBtn(rOn, cardGhostIconButton, remixicon.ExternalLink, rTip, "", false, rFn) }, func() { dlIconBtn(priURL != "", cardGhostIconButton, remixicon.Copy, cTip, "", false, cFn) })
			opts.Footer = pick(isRem, func() {
				button(tr("common.close")).OnClick(v.act(clearRem))
				inst := remoteEngineBuildInstallable(b, host) && hwDetail == ""
				req, tgt, isUpg := remoteEngineRequestForTarget(node, fam, rel, b, nd.remoteEngineUpgradeExplicit, nd.remoteEngineUpgradePath)
				morphingLabelButton("remote-engine-drawer-cta", design.ButtonPrimary, design.SizeMD, pick(inst, remoteEngineActionLabel(isUpg), pick(b.AcquireMode == core.EngineAcquireManagedSetup, tr("nodes.lib.cli_setup_badge"), core.AcquireModeLabel(b.AcquireMode)))).Disabled(!inst || !node.Online || v.busy || remoteEngineExactBuildInstalled(node, fam, rel, b) || remoteDownloadInFlight(node, req.Title, req.SourceURL)).OnClick(v.act(func() { callIf(inst, func() { v.requestNodeDownloadWithTarget(node, req, tgt, nil) }) }))
			}, func() {
				regL, regA, regF := tr("common.action.register_local_engine"), trf("downloads.engine_drawer.register_local_label", "id", fam.ID), v.act(func() { st.engineDrawerOpen = false; v.openLocalEngineWizard(fam.ID) })
				dlKeyed(fam.SupportsWizard, "engine-drawer-register-btn", siblingPositionTransition(), func() { dlActBtn(true, outlineButton, regL, regA, false, regF) })
				kind, active, run := v.startLocalEngineDownload(fam, rel, b, host)
				callIf(kind != "", func() {
					isLk, isIn := kind == "link", !active && kind != "link" && v.isCatalogEngineBuildInstalled(fam.ID, rel, b, host)
					vr, lbl := pick(isLk, design.ButtonOutline, pick(isIn, design.ButtonSecondary, design.ButtonPrimary)), tr(pick(isLk, "downloads.action.open_download_page", pick(active, pick(kind == "download", "downloads.action.downloading", "downloads.action.installing"), pick(isIn, "downloads.starter.cta.ready", "downloads.engine_drawer.install_version"))))
					aria, dis := trf(pick(isLk, "downloads.action.open_download_page_label", "downloads.engine_drawer.install_version_label"), "id", fam.ID), !isLk && (active || isIn || v.busy)
					onC := pick(isLk, v.act(run), pick(active || isIn, (func())(nil), v.act(func() { setIf(&st.engineDrawerOpen, kind == "install", false); run() })))
					mk := func() dlEl { return morphingLabelButton("engine-drawer-primary-cta", vr, design.SizeMD, lbl) }
					keyedWrap("engine-drawer-primary-cta-wrap", siblingPositionTransition(), func() { dlBtn(true, mk, aria, dis, onC) })
				})
			})
		})
		drawerSig(openSig, opts, func(panel dlEl) {
			callIf(isRem, func() { panel.Key("remote-engine-drawer") })
			t, fid := design.TokensOf(), fam.ID
			desc, dSt := pick(isRem, func(x string) dlEl { return ui.Text(x) }, prettyText), s.Of(s.FontSize(t.Type.Body), s.TextColor(t.Color.FgSecondary))
			callIf(fam.Description != "", func() { desc(fam.Description).Style(dSt) })
			dSel := func(rk, fk, sk, nk, cur string, on bool, os []ndOpt, fn func(string)) {
				dlRev(rk+fid, on, func() {
					sP := syncDrawerSelect(sk+fid, cur, fn)
					studioSelectField(studioSelectFieldSpec[string]{Key: fk + fid, Name: tr(nk), Selected: sP, Options: os})
				})
			}
			vStack(t.Space.Rel.Tight, func() {
				onSt := func(next bool) {
					nr := resolveEngineRelease(st.selectedRelease[fid], filt(fam.Releases, next))
					callIf(nr.ID != st.selectedRelease[fid], func() { st.selectedRelease[fid], st.selectedBuild[fid] = nr.ID, "" })
				}
				dlRev("engine-drawer-stable-"+fid, hasSt && hasNonSt, dlDo(func() { bindSignal(&st.drawerStableOnly, true, onSt) }, func() { studioSwitch(&st.drawerStableOnly, tr("downloads.engine_drawer.stable_only")) }))
				relOpts := mapTo(rels, func(c dlRel) ndOpt { return ndOpt{Value: c.ID, Label: engineReleaseOptionLabel(c)} })
				dSel("engine-drawer-ver-field-", "downloads-drawer-ver-", "downloads-drawer-ver-sel-", "downloads.engine_drawer.select_version", rel.ID, len(rels) > 1, relOpts, func(next string) { st.selectedRelease[fid], st.selectedBuild[fid] = next, "" })
				dlRev("engine-drawer-plat-field-"+fid, len(plats) > 1, func() {
					osI := func(p string) func() { return func() { renderBrandOSIcon(p, 14, t.Color.FgPrimary) } }
					pOpts := mapTo(plats, func(p string) richSelectOption[string] {
						return richSelectOption[string]{Value: p, Label: core.PlatformLabel(p), Leading: osI(p)}
					})
					richSelectField("downloads-drawer-plat-"+fid, tr("downloads.engine_drawer.select_platform"), "", syncDrawerSelect("downloads-drawer-plat-sel-"+fid, actPlat, func(next string) { st.selectedPlatform[fid], st.selectedBuild[fid] = next, "" }), pOpts)
				})
				varOpts := mapTo(builds, func(c dlBld) ndOpt {
					l := cmp.Or(c.Variant, c.ID)
					setIf(&l, c.Variant != "" && core.ComputeBackendClass(l) == "gpu" && !dlHas(dlLow(l), "gpu"), "GPU · "+l)
					return ndOpt{Value: c.ID, Label: l}
				})
				dSel("engine-drawer-variant-ctrl-", "downloads-drawer-variant-", "downloads-drawer-variant-sel-", "downloads.engine_drawer.select_variant", b.ID, len(builds) > 1, varOpts, func(next string) { st.selectedBuild[fid] = next })
				chSt := pick(isSt(rel), dlSS, pick(rel.Channel == core.ReleasePreRelease, dlSW, dlSN))
				svg, _ := resolveBrandBackendIcon(b.Variant)
				factGridWell(dlFacts(dlFG{Label: tr("downloads.engine_drawer.field.channel"), ValueNode: func() { dlSoft(core.ChannelLabel(rel.Channel), chSt) }}, dlFG{Label: tr("downloads.engine_drawer.field.distribution"), Value: core.DistributionLabel(rel.Distribution)}, dlFG{Label: tr("downloads.engine_drawer.field.platform"), Value: core.PlatformLabel(b.Platform), Leading: func() { renderBrandOSIcon(b.Platform, 14, t.Color.FgPrimary) }, Subtext: pick(len(rel.Platforms()) > 1, enginePlatformSummary(rel), "")}, dlF(b.Variant != "", dlFG{Label: tr("downloads.engine_drawer.field.variant"), Value: b.Variant, Leading: pick(svg != nil, func() { renderBrandBackendIcon(b.Variant, 14, t.Color.FgPrimary) }, (func())(nil))}), dlFG{Label: tr("downloads.engine_drawer.field.acquire_mode"), Value: core.AcquireModeLabel(b.AcquireMode)}, dlF(b.TotalBytes() > 0, dlFG{Label: tr("downloads.engine_drawer.field.total_size"), Value: catalogHumanSize(b.TotalBytes()), Monospace: true})), factGridOptions{MaxCols: 3, MinColWidth: 152})
				compactNoticeReveal("engine-drawer-platform-mismatch-"+fid, b.Platform != "any" && b.Platform != host, 0, dlSW, trf("downloads.engine_drawer.platform_mismatch", "platform", core.PlatformLabel(host)))
				compactNoticeReveal("engine-drawer-hardware-mismatch-"+fid, hwDetail != "" && (b.Platform == "any" || b.Platform == host), 0, dlSW, trf("downloads.engine_drawer.hardware_mismatch", "requirement", hwDetail))
			})
			artGrid := func() {
				for i, art := range b.Artifacts {
					tl, sha, is := cmp.Or(art.Label, art.Filename), trim(art.SHA256), strconv.Itoa(i)
					v.dlURLWell(dlFmt("downloads-art-%s-%d", b.ID, i), tl, pick(art.Bytes > 0, catalogHumanSize(art.Bytes), ""), art.URL, sha, dlFmt("eng-art-more-%s-%d", b.ID, i), tr("common.more")+" · "+tl, trf("downloads.engine_drawer.copy_url_label", "buildId", b.ID, "index", is), trf("downloads.engine_drawer.open_link_label", "buildId", b.ID, "index", is), tr("downloads.engine_drawer.btn.open_link"), "", false, true, sha != "", true, art.Role != "release_page" && sha != "", false, func() { v.copyDownloadText(tr("downloads.engine_drawer.section.urls"), art.URL) }, func() { v.copyDownloadText("SHA-256", sha) }, func() { v.openDownloadURL(tl, art.URL) })
				}
			}
			vStack(t.Space.Rel.Tight, func() {
				heading(tr(pick(len(b.Artifacts) == 1 && b.Artifacts[0].Role == "release_page", "downloads.engine_drawer.section.urls", "downloads.engine_drawer.section.files")), 3)
				h := ui.Box().Style(dlFM)
				gSt := s.Of(dlFM, s.Columns(s.Repeat(pick(len(b.Artifacts) > 1, responsiveColumns(h, 240, 2), 1), s.Fr(1))), s.Gap(t.Space.Rel.Tight))
				h.Children(func() { ui.Box().Style(gSt).Children(artGrid) })
			}).Key("engine-drawer-artifacts-" + b.ID).Style(sizeHeightTransition())
			note, cmd := trim(b.Note), trim(b.InstallCommand)
			callIf(isRem && cmd != "", func() {
				root := pick(strings.HasPrefix(host, "windows/"), `$HOME\.inferyard\node\workspace\engines`, `$HOME/.inferyard/node/workspace/engines`)
				r, ok := findOne(nodeAssetScan(node).Roots, func(r inferyard.ScannedRoot) bool { return r.Kind == "engines" && trim(r.Path) != "" })
				setIf(&root, ok, strings.TrimRight(trim(r.Path), `\/`))
				tgt := root + pick(strings.HasPrefix(host, "windows/") || dlHas(root, `\`), `\`, "/") + "polystrata"
				setIf(&tgt, strings.ContainsAny(tgt, " \t$()"), `"`+tgt+`"`)
				ph, hit := findOne([]string{`--out .\polystrata`, `--out ./polystrata`}, func(p string) bool { return dlHas(cmd, p) })
				setIf(&cmd, hit, strings.Replace(cmd, ph, "--out "+tgt, 1))
			})
			cmdFn := func() { v.copyCmdWell(cmd, "downloads.action.copy_cmd", "downloads.copy_subject.install_cmd") }
			collapseReveal("engine-drawer-instructions", note != "" || cmd != "", t.Space.Rel.Tight, dlDo(func() { heading(tr("downloads.engine_drawer.section.instructions"), 3); dlMutedIf(note != "", note) }, func() { callIf(cmd != "", cmdFn) }))
		})
	})
}
func modelSourceSegmented(lbl string, src *string, mirLbl string, on func(string)) {
	callIf(on != nil && src != nil, func() { bindSignal(src, true, on) })
	sL, os := tr("downloads.models.source_label"), []ndOpt{{Value: core.DownloadSourceModelScope, Label: cmp.Or(mirLbl, "ModelScope")}, {Value: core.DownloadSourceHuggingFace, Label: "Hugging Face"}}
	hWrapCenter(design.TokensOf().Space.Rel.Tight, dlDo(func() { secondaryCaption(sL).Style(dlNoSh, dlSingle).Role(ui.RoleNone) }, func() { segmentedControl(lbl, src, os) })).Style(dlMaxW, dlMin0)
}
func (v *viewState) renderModelDetailDrawer(isRem bool, node ndSnap, assets inferyard.AssetScan) {
	st, nd, dTitle := v.ensureDownloadsUI(), &v.nodes, tr("downloads.model_drawer.title")
	entry, ok := core.CatalogEntryByID(pick(isRem, nd.remoteModelDetails, st.modelDrawerID))
	openSig, show := v.dlDrawerOpen(isRem, "remote-model-detail-drawer", "downloads-model-detail-drawer", dTitle, ok && entry.Kind == core.CatalogModel, &st.modelDrawerOpen, func() { nd.remoteModelDetails = "" })
	callIf(show, func() {
		local, plat, title := !isRem, pick(isRem, nodeTargetPlatform(node), v.downloadsHostPlatform()), modelCatalogTitle(entry)
		dKey, src, isStrata := pick(isRem, "remote-model-detail-drawer", "downloads-model-detail-drawer"), pick(isRem, &nd.remoteModelSource, &st.modelSource), local && entry.Format == "strata_pack"
		actURL, actSrcLbl := modelCatalogSource(entry, *src)
		verTxt, repoURL := cmp.Or(core.PinnedSourceRevision(actURL), entry.Revision, tr("downloads.model_drawer.auto_resolve")), cmp.Or(modelCatalogRepoURL(actURL), pick(local, trim(entry.HomepageURL), ""))
		cpURL, cpSHA := pick(isRem, v.copyNodeText, func(u string) { v.copyDownloadText(tr("downloads.engine_drawer.section.urls"), u) }), pick(isRem, v.copyNodeText, func(h string) { v.copyDownloadText("SHA-256", h) })
		rTip, cTip, rOn, cOn := tr("downloads.model_drawer.open_repo"), tr("common.copy_url"), repoURL != "" && repoURL != actURL, !isStrata && actURL != ""
		rFn, cFn := v.act(func() { v.openDownloadURL(title, repoURL) }), v.act(func() { cpURL(actURL) })
		ft := dlDo(func() {
			dlActBtn(isRem, button, tr("common.close"), "", false, func() { callIf(openSig != nil, func() { openSig.Set(false) }) })
		}, pick(isRem, func() {
			inst := remoteModelInstalled(assets, title) || remoteModelInstalled(assets, remoteModelURLTitle(entry.URL))
			onR := v.act(dlDo(func() { nd.remoteModelDetails = "" }, func() { v.requestModelDownload(remoteCatalogEntryDownloadIntent(node, entry, nd.remoteModelSource)) }))
			dlActBtn(entry.Platform == "any" || entry.Platform == plat, primaryButton, tr("nodes.lib.download_to_node"), "", !node.Online || v.busy || inst || remoteDownloadInFlight(node, title, actURL), onR)
		}, func() {
			dl, onL := v.isModelEntryDownloading(entry), v.act(dlDo(func() { st.modelDrawerOpen = false }, func() { v.requestModelDownload(localCatalogEntryDownloadIntent(entry, st.modelSource, actURL)) }))
			vr, lb := pick(dl, design.ButtonSecondary, design.ButtonPrimary), tr(pick(dl, "downloads.action.downloading", "downloads.model_drawer.download_this"))
			dlBtn(true, func() dlEl { return morphingLabelButton("model-drawer-download-cta", vr, design.SizeMD, lb) }, trf("downloads.model_drawer.download_this_label", "id", entry.ID), dl || v.busy, pick(!dl, onL, (func())(nil)))
		}))
		hTools := dlDo(func() { dlIconBtn(rOn, cardGhostIconButton, remixicon.Globe, rTip, "", false, rFn) }, func() { dlIconBtn(cOn, cardGhostIconButton, remixicon.Copy, cTip, "", false, cFn) })
		ident := resolveCatalogEntryIdentity(entry)
		drawerSig(openSig, drawerOptions{Key: dKey, Label: dTitle, Title: cmp.Or(title, dTitle), Subtitle: pick(local, cmp.Or(ident.Org, entry.Publisher), ""), ID: entry.ID, CopyableID: true, ScrollKey: pick(isRem, "remote-model-drawer-scroll", "downloads-model-drawer-scroll"), Width: currentTheme().Space(145), HeaderToolsKey: [2]string{repoURL, pick(isStrata, "", actURL)}, Footer: ft, HeaderTools: hTools}, func(dlEl) {
			t := design.TokensOf()
			mirL, onSrc, srcL := pick(isRem, remoteDownloadSourceLabel(core.DownloadSourceModelScope), modelCatalogMirrorLabel(entry)), pick(isRem, (func(string))(nil), st.setDirectModelSource), tr("downloads.model_drawer.source_label")
			hfW, hfM := entry.Kind == core.CatalogModel && entry.Format != "strata_pack" && trim(entry.MirrorURL) == "" && isHuggingFaceURL(entry.URL), tr("downloads.model_drawer.hf_only_notice")
			ndIf(entry.MirrorURL != "" || isStrata, func() { modelSourceSegmented(srcL, src, mirL, onSrc) }, func() { dlWarn(hfW, hfM) })
			dlMutedIf(local && entry.Summary != "", entry.Summary)
			baseVal := ""
			if ident.Derived != nil {
				baseVal = ident.Derived.ModelName
			}
			factGridWell(dlFacts(dlF(ident.Org != "", dlFG{Label: tr("downloads.model_drawer.field.publisher"), Value: ident.Org, Leading: func() { renderBrandModelIcon(ident.Org, 14) }}), dlF(ident.Derived != nil, dlFG{Label: tr("downloads.model_drawer.field.base_model"), Value: baseVal, Leading: func() { renderBaseModelIcon(*ident.Derived, 14) }}), dlFG{Label: tr("downloads.model_drawer.field.format"), Value: core.ModelFormatLabel(modelCatalogFormat(entry))}, dlF(local && entry.Parameters != "", dlFG{Label: tr("downloads.model_drawer.field.parameters"), Value: entry.Parameters, Monospace: true}), dlF(local && entry.Quantization != "", dlFG{Label: tr("downloads.model_drawer.field.quantization"), Value: entry.Quantization}), dlFG{Label: tr("downloads.model_drawer.field.engines"), Value: modelCatalogEngineLabel(entry)}, dlFG{Label: tr("downloads.model_drawer.field.platform"), Value: core.PlatformLabel(entry.Platform), Leading: func() { renderBrandOSIcon(entry.Platform, 14, t.Color.FgPrimary) }}, dlF(entry.Bytes > 0, dlFG{Label: tr("downloads.model_drawer.field.file_size"), Value: catalogHumanSize(entry.Bytes), Monospace: true}), dlF(local && entry.MinRAMBytes > 0, dlFG{Label: tr("downloads.model_drawer.field.recommended_ram"), Value: formatDownloadBytes(entry.MinRAMBytes), Monospace: true}), dlF(local && entry.RecommendedContext > 0, dlFG{Label: tr("downloads.model_drawer.field.recommended_context"), Value: starterContextShort(entry.RecommendedContext), Monospace: true}), dlFG{Label: tr("downloads.model_drawer.field.version"), Value: verTxt, Monospace: local, SingleLine: true, Copyable: local && verTxt != "" && verTxt != tr("downloads.model_drawer.auto_resolve")}), factGridOptions{MaxCols: 3, MinColWidth: 152})
			dlWarn(local && entry.Platform != "any" && entry.Platform != plat, trf("downloads.model_drawer.platform_mismatch", "platform", core.PlatformLabel(entry.Platform)))
			ndIf(isStrata, func() {
				isP := func(e dlEng) bool { return e.Family == "polystrata" && trim(e.Path) != "" }
				eng, ok := findFirstMatch(v.registry.Engines, func(e dlEng) bool { return isP(e) && v.eligibility(e.Name).State == core.EngineCheckEligible }, isP)
				p := trim(eng.Path)
				cliP := pick(ok, pick(strings.ContainsAny(p, " \t"), dlFmt("%q", p), p), "./polystrata/installation.json")
				heading(tr("downloads.model_drawer.cli_acquire"), 3)
				v.copyCmdWell(dlFmt("inferyard model acquire-polystrata --installation %s --family %s --model %s --context %d --model-source %s", cliP, entry.PolystrataFamily, entry.PolystrataModel, entry.RecommendedContext, *src), "downloads.action.copy_cmd", "downloads.copy_subject.install_cmd")
			}, func() {
				heading(tr("downloads.engine_drawer.section.urls"), 3)
				hasSHA := !(entry.MirrorURL != "" && *src == core.DownloadSourceModelScope) && actURL == entry.URL && entry.SHA256 != ""
				v.dlURLWell(dKey+"-source-inset-"+entry.ID, actSrcLbl, pick(local && entry.Bytes > 0, catalogHumanSize(entry.Bytes), ""), actURL, entry.SHA256, dKey+"-source-more-"+entry.ID, tr("common.more")+" · "+entry.ID, trf("downloads.model_drawer.copy_url_label", "id", entry.ID), trf("downloads.model_drawer.open_link_label", "id", entry.ID), tr("downloads.action.open_link"), dKey+"-sha-"+entry.ID, true, false, isRem || entry.SHA256 != "", hasSHA, hasSHA, true, func() { cpURL(actURL) }, func() { cpSHA(entry.SHA256) }, func() { v.openDownloadURL(title, actURL) })
			})
		})
	})
}
func dlStrataText(m dlMod) string {
	return dlLow(m.Name + " " + pick(len(m.CoveredPaths) > 0, strings.Join(m.CoveredPaths, " "), m.Path))
}
func modelTaskMatchesEntry(t dlTask, e core.CatalogEntry) bool {
	w := "polystrata://" + trim(e.PolystrataFamily) + "/" + trim(e.PolystrataModel)
	return pick(e.Format == "strata_pack", (t.Kind == "polystrata_model" && dlEq(trim(t.SourceUrl), w)) || (t.Kind == "polystrata" && dlAct(t.State) && t.RequestedSourceUrl != "" && dlEq(trim(t.RequestedSourceUrl), w)), t.Kind == "model" && dlAny([]string{t.SourceUrl, t.RequestedSourceUrl}, func(x string) bool { return x != "" && (x == e.URL || (e.MirrorURL != "" && x == e.MirrorURL)) }))
}
func modelAssetMatchesOutDir(assetPath, outDir string) bool {
	a, d := filepath.Clean(trim(assetPath)), filepath.Clean(trim(outDir))
	rel, err := filepath.Rel(d, a)
	return a != "" && d != "" && a != "." && d != "." && err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)))
}
func (v *viewState) isModelEntryDownloaded(e core.CatalogEntry) bool {
	if e.Format == "strata_pack" {
		_, ok := v.dlFindStrataModel(v.registry, lowerTrim(e.PolystrataFamily), lowerTrim(e.PolystrataModel), true, func(t dlTask, _ dlMod) bool { return modelTaskMatchesEntry(t, e) })
		return ok
	}
	ms, mOK := v.registry.Models, modelAssetMatchesOutDir
	hasM := func(d string) bool { return dlAny(ms, func(m dlMod) bool { return m.Available && mOK(m.Path, d) }) }
	return dlAny(v.downloads, func(t dlTask) bool { return t.State == "done" && modelTaskMatchesEntry(t, e) && hasM(t.OutDir) })
}
func (v *viewState) isModelEntryDownloading(e core.CatalogEntry) bool {
	inW := v.downloadTaskInCurrentWorkspace
	return dlAny(v.downloads, func(t dlTask) bool { return dlAct(t.State) && modelTaskMatchesEntry(t, e) && inW(t) })
}
func modelCatalogMirrorLabel(e core.CatalogEntry) string { return cmp.Or(e.MirrorLabel, "ModelScope") }
func modelCatalogSource(e core.CatalogEntry, src string) (string, string) {
	mir := e.Format != "strata_pack" && src == "modelscope" && e.MirrorURL != ""
	return pick(e.Format == "strata_pack", e.HomepageURL, pick(mir, e.MirrorURL, e.URL)), pick(e.Format == "strata_pack", pick(src == "modelscope", "ModelScope", "Hugging Face"), pick(mir, modelCatalogMirrorLabel(e), "Hugging Face"))
}
func modelCatalogTitle(e core.CatalogEntry) string {
	title, tS, zh, en := e.Title, dlTrimSfx, l10n.LanguageZhHans, l10n.LanguageEn
	trK := func(k string) { title = tS(tS(tS(title, dlTR(k)), l10n.T(zh, k)), l10n.T(en, k)) }
	dlEach([]string{"downloads.model.title_suffix.gguf", "downloads.model.title_suffix.directory", "downloads.model.title_suffix.ninfer"}, trK)
	return tS(tS(title, " (Directory Model)"), " (NInfer Container)")
}
func modelCatalogFormat(e core.CatalogEntry) string {
	return pick(e.Format == "directory" || e.Format == "ninfer" || e.Format == "strata_pack", e.Format, "gguf")
}
func modelCatalogEngineLabel(e core.CatalogEntry) string {
	if e.Family == "llama-cpp" && hasAnySubstring(dlLow(e.URL), "ptq1_0", "pq2_0") {
		return dlTR("downloads.engine.label.llama_prismml")
	}
	backend := pick(e.Platform == "darwin/arm64", "metal", "")
	return cmp.Or(engine.BackendDisplayName(e.Family, backend), engineFamilyTitle(e.Family, e.Family))
}
func modelCatalogRepoURL(raw string) string {
	uP, err := url.Parse(raw)
	u := derefOr(uP)
	ps := strings.Split(strings.TrimPrefix(u.Path, "/"), "/")
	isMS := dlEq(u.Host, "modelscope.cn") && len(ps) >= 3 && ps[0] == "models"
	return pick(err != nil || u.Scheme == "" || u.Host == "", "", pick(isMS, u.Scheme+"://"+u.Host+"/models/"+strings.Join(ps[1:min(3, len(ps))], "/"), pick(len(ps) >= 2, u.Scheme+"://"+u.Host+"/"+strings.Join(ps[:min(2, len(ps))], "/"), "")))
}
func downloadErrorCauseCopy(code string, direct bool) (string, bool) {
	msg, ok := humanKnown(code)
	return pick(direct && code == "connection_error", dlTR("downloads.error.connection_error_direct"), msg), (direct && code == "connection_error") || ok
}
func resolveDownloadErrorHeadline(e *core.ApiError, blockers []preflightBlockerItem, bCodes map[string]bool, stage string, direct bool) (string, bool) {
	if e == nil {
		return "", false
	}
	if e.Code == "cli_blocked" && len(blockers) > 0 && stage == "preflight" {
		return human("polystrata_preflight_blocked"), true
	}
	cLine := func(raw string) string {
		v := trim(raw)
		l, ok := downloadErrorCauseCopy(v, direct)
		return pick(v != "" && v != e.Code && !bCodes[v] && ok, trim(l), "")
	}
	if hit, ok := findOne(pick(e.Code == "cli_blocked", append(slices.Clone(e.Limitations), stringDetail(e.Details, "failure_cause")), nil), func(r string) bool { return cLine(r) != "" }); ok {
		return cLine(hit), true
	}
	return pick(direct && e.Code == "connection_error", func() (string, bool) { return dlTR("downloads.error.connection_error_direct"), true }, func() (string, bool) { return resolveErrorHeadline(e) })()
}
func buildPreflightBlockerIndex(blockers []preflightBlockerItem) (codes, lines map[string]bool) {
	codes, lines = map[string]bool{}, map[string]bool{}
	dlEach(blockers, func(b preflightBlockerItem) {
		callIf(b.code != "", func() { codes[b.code] = true })
		dlEach([]string{trim(preflightBlockerBaseText(b)), trim(formatPreflightBlockerText(b))}, func(x string) { callIf(x != "", func() { lines[x] = true }) })
	})
	return codes, lines
}
func collectDownloadErrorLines(e *core.ApiError, headline string, bCodes, bLines map[string]bool, direct bool) []string {
	seen, out := map[string]bool{}, []string{}
	add := func(l string) { callIf(l != "" && !seen[l], func() { seen[l] = true; out = append(out, l) }) }
	add(headline)
	if e != nil && (e.Code == "model_context_unsupported" || slices.Contains(e.Limitations, "model_context_unsupported")) {
		req, okR := detailInt64(e.Details, "requested_context_size")
		maxC, okM := detailInt64(e.Details, "max_context_size")
		add(pick(okR && okM && req > 0 && maxC > 0, dlTRf("err.model_context_unsupported_detail", "requested", strconv.FormatInt(req, 10), "max", strconv.FormatInt(maxC, 10)), ""))
	}
	dlEach(e.Limitations, func(raw string) {
		v := trim(raw)
		line, ok := downloadErrorCauseCopy(v, direct)
		callIf(v != "" && v != e.Code && !bCodes[v] && ok && !bLines[trim(line)], func() { add(trim(line)) })
	})
	c := trim(stringDetail(e.Details, "failure_cause"))
	callIf(c != "" && !bCodes[c], func() {
		line, ok := downloadErrorCauseCopy(c, direct)
		setIf(&line, !ok, human(c))
		callIf(!bLines[trim(line)], func() { add(trim(line)) })
	})
	return out
}
func (v *viewState) renderDownloadPreflightBlockers(blockers []preflightBlockerItem, shown map[string]bool) {
	seen, idx, sdC := map[string]bool{}, 0, design.StateScale(design.StateDanger).Fg
	for _, it := range blockers {
		txt := trim(formatPreflightBlockerText(it))
		dedup := txt + "\x00" + it.fixCommand
		if txt == "" || seen[dedup] || (it.fixCommand == "" && shown[txt]) {
			continue
		}
		seen[dedup], shown[txt], idx = true, true, idx+1
		i, cpF, bL, bA := idx-1, func(cmd string) { v.copyDownloadText(tr("downloads.copy_subject.fix_cmd"), cmd) }, tr("downloads.error.copy_fix_cmd"), trf("downloads.error.copy_fix_cmd_label", "index", strconv.Itoa(idx-1))
		ui.Column().Key(dlFmt("download-blocker-%d-%s", i, it.code)).Style(dlFill, s.Gap(design.TokensOf().Space.Rel.Atomic)).Children(dlDo(func() { dlCapIf(true, txt, sdC) }, func() {
			callIf(it.fixCommand != "", func() {
				renderStudioCommandStrip(studioCommandStripOptions{
					Key:       dlFmt("dl-fix-%d-%s", i, it.code),
					Command:   it.fixCommand,
					Lang:      "sh",
					CopyLabel: bL,
					CopyAria:  bA,
					OnCopy:    cpF,
				})
			})
		}))
	}
}
func renderDownloadErrorSnippets(e *core.ApiError, matched bool, shown map[string]bool) {
	show, det, fs, extra, fT := func(c, x string) {
		callIf(x != "" && !shown[x], func() {
			if c == "" && !strings.Contains(x, "\n") {
				diagnosticCalloutLine(x, dlSD)
			} else {
				renderDownloadLogSnippet(c, x)
			}
			shown[x] = true
		})
	}, trim(stringDetail(e.Details, "detail")), stringDetail(e.Details, "failure_stage"), map[string]any{}, tr("common.error.details")
	setIf(&det, det == "" && matched && !isBoilerplateErrorMessage(e.Code, e.Message, e.Details), trim(e.Message))
	dlEach([][2]string{{"", det}, {tr("services.exited.log_tail"), trim(stringDetail(e.Details, "log_tail"))}, {tr("downloads.error.output_tail"), cmp.Or(trim(stringDetail(e.Details, "output_tail")), trim(stringDetail(e.Details, "output")))}}, func(p [2]string) { show(p[0], p[1]) })
	for k, val := range e.Details {
		sv, isStr := val.(string)
		isR := k == "reason" && isStr && sv != ""
		rk, rv := pick(isR, dlTR("downloads.error.reason_key"), k), pick(isR, any(cmp.Or(conflictReasonLabel(sv), human(sv))), val)
		callIf(!dlSkipErrorDetailKeys[k] && !(k == "stage" && fs != "" && isStr && sv == fs), func() { extra[rk] = rv })
	}
	fB := func() { kvview("kv-error-details", extra) }
	callIf(len(e.Details) > 0 && len(extra) > 0, func() { design.FoldKeyed("dl-error-details-"+e.Code, fT, fB) })
}
func hfHostKind(raw string) (orig, hf bool) {
	uP, err := url.Parse(trim(raw))
	u := derefOr(uP)
	h, ok := dlLow(dlTrimSfx(u.Hostname(), ".")), err == nil && u.Host != ""
	orig = ok && (h == "huggingface.co" || strings.HasSuffix(h, ".huggingface.co") || h == "hf.co" || strings.HasSuffix(h, ".hf.co"))
	return orig, ok && (orig || h == provisioning.HFMirrorHost || provisioning.PlatformForHost(u.Host) == "huggingface")
}
func effectiveHFMirrorMode(st core.SettingsResponse) hfMirrorMode {
	byS := st.Effective.UseHFMirror || derefOr(st.Settings.UseHFMirror) || st.Effective.HFEndpointSource == core.HFEndpointSourceMirrorSetting || st.Effective.HFEndpointSource == core.HFEndpointSourceDefaultMirror
	ep := trim(st.Effective.EffectiveHFEndpoint)
	orig, _ := hfHostKind(ep)
	u, err := url.Parse(ep)
	return pick(byS, hfMirrorBySetting, pick(st.Effective.HFEndpointSource == core.HFEndpointSourceEnv && ep != "" && !orig && err == nil && u.Hostname() != "", hfMirrorByEnv, hfMirrorOff))
}
func isHFMirrorURL(raw string) bool    { orig, hf := hfHostKind(raw); return !orig && hf }
func isHuggingFaceURL(raw string) bool { _, hf := hfHostKind(raw); return hf }
func isHuggingFaceOnlyVariant(v inferyard.ModelCatalogVariant) bool {
	return v.Format != "strata_pack" && trim(v.MirrorURL) == "" && isHuggingFaceURL(v.URL)
}
func lookupCatalogModelEntry(urls ...string) (out core.CatalogEntry, found bool) {
	var cands []string
	dlEach(urls, func(raw string) {
		cands = append(cands, raw)
		u, err := url.Parse(trim(raw))
		callIf(isHFMirrorURL(raw) && err == nil, func() { u.Host = "huggingface.co"; cands = append(cands, u.String()) })
	})
	u, ok := findOne(cands, func(raw string) bool { _, ok := core.CatalogEntryByURL(raw); return ok })
	callIf(ok, func() { out, found = core.CatalogEntryByURL(u) })
	return out, found
}
func modelDownloadSourceState(t core.DownloadTask) (fromHF, hfOnly, hasMS bool) {
	if t.Kind != "model" || (!isHuggingFaceURL(t.SourceUrl) && !isHuggingFaceURL(t.RequestedSourceUrl)) {
		return false, false, false
	}
	e, ok := lookupCatalogModelEntry(t.SourceUrl, t.RequestedSourceUrl)
	hasMir := ok && (e.Format == "strata_pack" || trim(e.MirrorURL) != "")
	return true, ok && !hasMir, hasMir
}
func isModelNetworkFailure(e *core.ApiError) bool {
	isNet := func(x string) bool { x = trim(x); return x == "network_timeout" || x == "connection_error" }
	return e != nil && (isNet(stringDetail(e.Details, "failure_cause")) || isNet(e.Code) || dlAny(e.Limitations, isNet) || hasAnySubstring(dlLow(e.Message+" "+stringDetail(e.Details, "detail")), "network_timeout", "connection_error"))
}
func modelDownloadSourceHint(t core.DownloadTask, proxy bool, mm hfMirrorMode) string {
	fromHF, hfOnly, hasMir := modelDownloadSourceState(t)
	return pick(t.Kind != "model" || t.State != "failed" || !isModelNetworkFailure(t.Error) || !fromHF, "", dlTR(pick(mm == hfMirrorBySetting, pick(hfOnly, "downloads.model.hf_only_mirror_active_hint", pick(hasMir, "downloads.model.hf_mirror_active_ms_hint", "downloads.model.hf_mirror_active_hint")), pick(mm == hfMirrorByEnv, pick(hfOnly, "downloads.model.hf_only_mirror_env_hint", pick(hasMir, "downloads.model.hf_mirror_env_ms_hint", "downloads.model.hf_mirror_env_hint")), pick(hfOnly, pick(proxy, "downloads.model.hf_only_proxy_hint.configured", "downloads.model.hf_only_proxy_hint.unconfigured"), pick(hasMir, "downloads.model.hf_mirror_hint", pick(proxy, "downloads.model.hf_proxy_hint.configured", "downloads.model.hf_proxy_hint.unconfigured")))))))
}
func renderHuggingFaceOnlyBadge() {
	design.Tooltip(smBadge(tr("models.catalog.hf_only_badge"), dlSW, badgeOutline), tr("models.catalog.hf_only_tooltip"))
}
func (v *viewState) modelMirrorFallbackNotice(t dlTask) {
	callIf((t.Kind == "model" || t.Kind == "polystrata" || t.Kind == "polystrata_model") && t.State == "done" && t.Result != nil && t.Result.MirrorFallback, func() {
		code := cmp.Or(trim(t.Result.MirrorFallbackCause), "-")
		k := "downloads.model.mirror_fallback_cause." + code
		hint := trf("downloads.model.mirror_fallback_hint", "cause", pick(code != "-" && tr(k) != k, tr(k), code))
		dlRev("model-mirror-fallback-"+t.TaskId, hint != "", func() {
			ui.Column().Key("model-mirror-fallback-"+t.TaskId).Style(dlFill, s.Gap(design.TokensOf().Space.Rel.Atomic)).Children(func() { secondaryCaption(hint) })
		})
	})
}
func (v *viewState) dlSettingsHint(pfx, id, hint, btnK, ariaK string, fn func()) {
	b := dlDo(func() { secondaryCaption(hint) }, func() { outlineButton(tr(btnK)).Label(trf(ariaK, "taskId", id)).OnClick(fn) })
	dlRev(pfx+"-reveal-"+id, hint != "", func() {
		ui.Column().Key(pfx+"-"+id).Style(dlFill, s.Gap(design.TokensOf().Space.Rel.Atomic)).Children(b)
	})
}
func (v *viewState) modelDownloadErrorHint(t core.DownloadTask) downloadErrorHint {
	mm := effectiveHFMirrorMode(v.settings)
	hint := modelDownloadSourceHint(t, emptyTrim(v.settings.Settings.DownloadProxy) != "", mm)
	if hint == "" {
		return downloadErrorHint{}
	}
	btnK := pick(mm != hfMirrorOff, "downloads.model.hf_mirror_active.action", "downloads.polystrata.proxy_hint.action")
	ariaK := pick(mm != hfMirrorOff, "downloads.model.hf_mirror_active.action_label", "downloads.polystrata.proxy_hint.action_label")
	return downloadErrorHint{text: hint, actionLabel: tr(btnK), ariaLabel: trf(ariaK, "taskId", t.TaskId), onAction: v.openNetworkSettings}
}
func (v *viewState) polystrataProxyErrorHint(task core.DownloadTask) downloadErrorHint {
	if task.Kind != "polystrata" || task.State != "failed" || task.Error == nil {
		return downloadErrorHint{}
	}
	st, ca, lims := stringDetail(task.Error.Details, "failure_stage"), stringDetail(task.Error.Details, "failure_cause"), task.Error.Limitations
	inR := task.Stage == "downloading_runtime" || st == "downloading_runtime" || st == "download_open" || st == "download_body" || slices.Contains(lims, "engine_acquire_incomplete")
	if !inR || (ca != "connection_error" && ca != "network_timeout") {
		return downloadErrorHint{}
	}
	hint := dlTR(pick(emptyTrim(v.settings.Settings.DownloadProxy) != "", "downloads.polystrata.proxy_hint.configured", "downloads.polystrata.proxy_hint.unconfigured"))
	if hint == "" {
		return downloadErrorHint{}
	}
	return downloadErrorHint{text: hint, actionLabel: tr("downloads.polystrata.proxy_hint.action"), ariaLabel: trf("downloads.polystrata.proxy_hint.action_label", "taskId", task.TaskId), onAction: v.act(v.openNetworkSettings)}
}
func (v *viewState) modelDownloadSourceGuidance(t core.DownloadTask) {
	v.modelMirrorFallbackNotice(t)
	if t.Error != nil {
		return
	}
	mm := effectiveHFMirrorMode(v.settings)
	v.dlSettingsHint("model-source-guidance", t.TaskId, modelDownloadSourceHint(t, emptyTrim(v.settings.Settings.DownloadProxy) != "", mm), pick(mm != hfMirrorOff, "downloads.model.hf_mirror_active.action", "downloads.polystrata.proxy_hint.action"), pick(mm != hfMirrorOff, "downloads.model.hf_mirror_active.action_label", "downloads.polystrata.proxy_hint.action_label"), v.openNetworkSettings)
}
func starterOptions(rec core.StarterRecommendation) (opts []starterOption) {
	pushIf(&opts, rec.Status != "blocked" && trim(rec.Engine) != "" && trim(rec.ModelID) != "", starterOption{Engine: rec.Engine, Backend: rec.Backend, ModelID: rec.ModelID, ModelTitle: rec.ModelTitle, Family: rec.Family, Size: rec.Size, EngineCore: rec.EngineCore, ModelFormat: rec.ModelFormat, FitLevel: rec.FitLevel, Tier: rec.Tier, RecommendedContext: rec.RecommendedContext, EstimatedDownloadBytes: rec.EstimatedDownloadBytes, EstimatedRAMBytes: rec.EstimatedRAMBytes, Benchmark: rec.Benchmark, RecommendedArgs: slices.Clone(rec.RecommendedArgs)})
	dlEach(rec.Alternatives, func(alt starterOption) {
		alt.RecommendedArgs = slices.Clone(alt.RecommendedArgs)
		pushIf(&opts, trim(alt.Engine) != "" && trim(alt.ModelID) != "", alt)
	})
	for i := range opts {
		t := trim(opts[i].Tier)
		setIf(&opts[i].Tier, t != "best" && t != "balanced" && t != "lightweight" && t != "fallback", pick(i == 0, "best", pick(opts[i].Engine == "llama-cpp", "fallback", pick(emptyText(opts[i].EngineCore) == "strata-poly", "lightweight", "balanced"))))
	}
	return opts
}
func starterEngineLabel(e string) string { return engineFamilyTitle(e, e) }
func starterContextShort(c int64) string {
	return pick(c <= 0, "—", pick(c%1024 == 0, dlFmt("%dK", c/1024), dlFmt("%d", c)))
}
func (v *viewState) starterHardwareSummary(rec core.StarterRecommendation) string {
	parts, hasUni := []string(nil), rec.GPU != nil && derefOr(rec.GPU.UnifiedMemoryBytes) > 0
	if rec.GPU != nil && trim(rec.GPU.Name) != "" {
		b := cmp.Or(derefOr(rec.GPU.VRAMBytes), derefOr(rec.GPU.UnifiedMemoryBytes))
		gt := trim(rec.GPU.Name) + pick(b > 0, " · "+formatDownloadBytes(b), "")
		parts = append(parts, pick(hasUni, dlTRf("downloads.starter.hw.unified_memory", "gpu", gt), gt))
	}
	vB := func(x any) string {
		n, ok := x.(json.Number)
		_, e := n.Int64()
		return pick(ok && e == nil, deviceBytes(n), "")
	}
	if snap, err := parseDeviceSnapshot(v.device.Snapshot); err == nil && snap != nil {
		hw := snap.object("hardware")
		_, hasMD := hw["models_disk_free_bytes"]
		mem, disk := vB(hw["memory_total_bytes"]), vB(hw["disk_free_bytes"])
		pushIf(&parts, !hasUni && mem != "", dlTRf("downloads.starter.hw.memory", "size", mem))
		pushIf(&parts, rec.DiskFreeBytes == nil && !hasMD && hw.object("missing")["models_disk_free_bytes"] == nil && disk != "", dlTRf("downloads.starter.hw.disk_free", "size", disk))
	}
	pushIf(&parts, derefOr(rec.DiskFreeBytes) > 0, dlTRf("downloads.starter.hw.disk_free", "size", formatDownloadBytes(derefOr(rec.DiskFreeBytes))))
	return joinParts(parts)
}
func (v *viewState) renderStarterInstalledCTAs(chosen starterOption) {
	svc, running, reg, loc := core.EngineState{}, false, v.activeRegistry(), !v.remoteView()
	if m, ok := v.matchStarterModelIn(reg, chosen, loc, true); ok {
		eng, _ := v.matchStarterEngineIn(reg, chosen, loc, true)
		svc, running = v.findRunningServiceByModelEngine(m.Name, eng.Name)
		callIf(!running, func() { svc, running = v.findRunningServiceByModelEngine(m.Name, "") })
	}
	v.renderInstalledServiceActions(svc, running, func(cfg bool) {
		m, hm := v.matchStarterModelIn(v.activeRegistry(), chosen, !v.remoteView(), true)
		e, he := v.matchStarterEngineIn(v.activeRegistry(), chosen, !v.remoteView(), true)
		ndIf(!hm || !he, v.openServiceParamsDrawerForNew, func() { v.launchStarterPair(chosen, m, e, cfg) })
	})
}
func (v *viewState) renderInstalledServiceActions(svc core.EngineState, running bool, launch func(bool)) {
	ndIf(running, func() {
		u, ok := serviceLocalURL(svc)
		openU, uL := v.act(func() { v.openServiceUsageDrawer(u, v.serviceModelTitle(svc), serviceEngineTitle(svc)) }), tr("common.usage_examples")
		dlBtn(ok, func() dlEl {
			return morphingLabelButton("starter-secondary-cta", design.ButtonOutline, design.SizeMD, uL)
		}, "", false, openU)
		morphingLabelButton("starter-primary-cta", design.ButtonPrimary, design.SizeMD, tr("overview.rec.action.view_service")).OnClick(v.act(func() { v.navigateTo("services", "") }))
	}, func() {
		can := !v.busy && (!v.remoteView() || v.activeNodeOnline())
		morphingLabelButton("starter-secondary-cta", design.ButtonOutline, design.SizeMD, tr("overview.rec.action.configure_run")).Disabled(!can).OnClick(v.act(func() { launch(true) }))
		morphingLabelButton("starter-primary-cta", design.ButtonPrimary, design.SizeMD, tr("overview.rec.action.run_now")).Disabled(!can).OnClick(v.act(func() { launch(false) }))
	})
}
func (v *viewState) starterContext(opt starterOption, m core.ModelAsset) int64 {
	ctx := cmp.Or(opt.RecommendedContext, v.recommendedStandaloneContext(m), int64(8192))
	return pick(derefOr(m.ContextLength) > 0 && ctx > derefOr(m.ContextLength), derefOr(m.ContextLength), ctx)
}
func (v *viewState) launchStarterPair(opt starterOption, m core.ModelAsset, e core.EngineAsset, cfg bool) {
	ctx, ex := v.starterContext(opt, m), slices.Clone(opt.RecommendedArgs)
	pre, req := core.ServicePreset{Model: m.Name, Engine: e.Name, ContextSize: ctx, ExtraArgs: ex}, core.StandaloneStartRequest{Model: m.Name, Engine: e.Name, ContextSize: ctx, ExtraArgs: ex}
	if !cfg && v.isModelEngineServiceRunning(m.Name, e.Name) {
		v.navigateTo("services", "")
		return
	}
	if cfg || !v.startFitsMemoryBudget(req, m) {
		v.openServiceParamsDrawerForPreset(pre)
		return
	}
	v.launchOrRestartService(req, "")
}
func normalizeMatchToken(raw string) string {
	return strings.Map(func(r rune) rune { return pick((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'), r, -1) }, lowerTrim(raw))
}
func strataAssetMatches(hay, fam, sz string) bool {
	nh, nf, ns := normalizeMatchToken(hay), normalizeMatchToken(fam), normalizeMatchToken(sz)
	return fam != "" && sz != "" && ((dlHas(hay, fam) && dlHas(hay, sz)) || (nf != "" && ns != "" && dlHas(nh, nf) && dlHas(nh, ns)))
}
func (v *viewState) dlFindStrataModel(reg core.Registry, fam, sz string, chkDL bool, match func(dlTask, dlMod) bool) (dlMod, bool) {
	avail, mP := map[string]dlMod{}, func(t dlTask) string { return dlCleanPtr(t.ModelConfigPath) }
	if m, ok := findOne(reg.Models, func(m dlMod) bool {
		callIf(m.Available && m.Format == "strata_pack" && cleanMatchPath(m.Path) != "", func() { avail[cleanMatchPath(m.Path)] = m })
		return m.Available && m.Format == "strata_pack" && strataAssetMatches(dlStrataText(m), fam, sz)
	}); ok {
		return m, true
	}
	t, ok := findOne(pick(chkDL && len(avail) > 0, v.downloads, nil), func(t dlTask) bool { a, ok := avail[mP(t)]; return t.State == "done" && ok && match(t, a) })
	return pick(ok, avail[mP(t)], dlMod{}), ok
}
func (v *viewState) matchStarterEngineIn(reg core.Registry, opt starterOption, chkLoc, matchNP bool) (dlEng, bool) {
	wantB, mHay := lowerTrim(opt.Backend), dlLow(opt.ModelID+" "+opt.ModelTitle)
	drv, drvOK := engine.Lookup(opt.Engine)
	dir := drvOK && drv.Meta().PrimaryFormat != engine.ModelFormatGGUF
	return findOne(orderEnginesWithinTracks(reg.Engines), func(e dlEng) bool {
		if dir {
			return (e.Family == opt.Engine || (matchNP && dlHas(dlLow(e.Name+" "+e.Path), opt.Engine))) && !(opt.Engine == "vllm" && wantB == "metal" && core.NormalizeComputeBackend(e.Backend) == "cpu") && !(opt.Engine == "mlx-lm" && engines.ModelNeedsMLXVLMByMeta(opt.ModelID, opt.ModelTitle, "") && core.EngineNeedsMLXVLMRepair(e))
		}
		nh := dlLow(pick(matchNP, e.Name+" "+e.Path, e.Name))
		if (e.Family != "llama-cpp" && !(e.Family == "" && dlHas(nh, "llama"))) || (hasAnySubstring(mHay, "ptq1_0", "pq2_0", "ptq1", "pq2") && core.IsNonPrismLlamaEngine(e)) {
			return false
		}
		chk, ok := v.checks.Engines[e.Name]
		hasModes := ok && chk.State == core.EngineCheckEligible && (trim(chk.Mode) != "" || len(chk.Modes) > 0)
		locBad := chkLoc && starterLlamaEngineBlocked(mHay, e, chk, ok)
		return !locBad && pick(chkLoc && (wantB == "" || wantB == "cpu"), true, pick(chkLoc && hasModes, dlEq(trim(chk.Mode), wantB) || chk.Modes[wantB], wantB != "cuda" || dlHas(dlLow(e.Name+" "+e.Path), "cuda")))
	})
}
func (v *viewState) matchPolystrataStarterModel(reg core.Registry, opt starterOption, chkDL bool) (core.ModelAsset, bool) {
	fam, sz, seen, nt := lowerTrim(emptyText(opt.Family)), lowerTrim(emptyText(opt.Size)), map[string]bool{}, normalizeMatchToken
	return v.dlFindStrataModel(reg, fam, sz, chkDL, func(t dlTask, a dlMod) bool {
		cfg := dlCleanPtr(t.ModelConfigPath)
		if (t.Kind != "polystrata" && t.Kind != "polystrata_model") || seen[cfg] {
			return false
		}
		seen[cfg] = true
		hay, nw, nh := dlStrataText(a), nt(sz), nt(dlStrataText(a))
		hasO := func(o string) bool { return o != sz && (dlHas(hay, o) || (nt(o) != "" && dlHas(nh, nt(o)))) }
		return strataAssetMatches(dlLow(t.DisplayName), fam, sz) && !(sz != "" && !dlHas(hay, sz) && (nw == "" || !dlHas(nh, nw)) && dlAny(polystrataKnownQuantSizes, hasO))
	})
}
func starterRepoParts(u *url.URL) (string, string) {
	v, p0, p1 := derefOr(u), "", ""
	ps := strings.Split(strings.Trim(v.Path, "/"), "/")
	callIf(dlHas(dlLow(v.Host), "modelscope") && len(ps) >= 3 && dlEq(ps[0], "models"), func() { ps = ps[1:] })
	callIf(u != nil && len(ps) >= 2, func() { p0, p1 = ps[0], ps[1] })
	ok := p0 != "" && p1 != ""
	return pick(ok, dlLow(p0+"/"+p1), ""), pick(ok, normalizeMatchToken(p1), "")
}
func matchDirectoryStarterByRepo(reg core.Registry, u *url.URL) (core.ModelAsset, bool) {
	want, tok := starterRepoParts(u)
	return findOne(pick(want != "" && tok != "", reg.Models, nil), func(m dlMod) bool {
		p, err := url.Parse(trim(m.SourceURL))
		got, _ := starterRepoParts(pick(err == nil, p, (*url.URL)(nil)))
		return m.Available && m.Format == "directory" && ((got != "" && got == want) || (got == "" && dlHas(normalizeMatchToken(m.Name+" "+m.Path), tok)))
	})
}
func matchSingleFileStarterByBase(reg core.Registry, u *url.URL) (core.ModelAsset, bool) {
	base, rpb := lowerTrim(path.Base(u.Path)), remotePathBase
	okB := strings.HasSuffix(base, ".gguf") || strings.HasSuffix(base, ".ninfer")
	return findOne(pick(okB, reg.Models, nil), func(m dlMod) bool { return m.Available && (dlEq(trim(m.Name), base) || dlEq(rpb(trim(m.Path)), base)) })
}
func (v *viewState) matchStarterModelIn(reg core.Registry, opt starterOption, chkDL, fuzzy bool) (dlMod, bool) {
	if opt.Engine == "polystrata" {
		return v.matchPolystrataStarterModel(reg, opt, chkDL)
	}
	if e, ok := core.CatalogEntryByID(opt.ModelID); ok {
		caps, _ := engine.CapabilitiesOf(opt.Engine)
		isDir := opt.ModelFormat == "directory" || caps.DirectoryModel
		if u, err := url.Parse(trim(e.URL)); err != nil {
			if !fuzzy && isDir {
				return dlMod{}, false
			}
		} else if isDir {
			return matchDirectoryStarterByRepo(reg, u)
		} else if m, hit := matchSingleFileStarterByBase(reg, u); hit {
			return m, true
		}
	}
	want := normalizeMatchToken(dlTrimSfx(dlTrimSfx(dlLow(cmp.Or(trim(opt.ModelTitle), opt.ModelID)), " (gguf)"), ".gguf"))
	return findOne(pick(fuzzy && want != "", reg.Models, nil), func(m dlMod) bool {
		mn := normalizeMatchToken(dlTrimSfx(dlLow(m.Name), ".gguf"))
		return m.Available && (mn == want || dlHas(mn, want))
	})
}
func (v *viewState) isStarterOptionInstalled(opt starterOption) bool {
	_, eOK := v.matchStarterEngineIn(v.registry, opt, true, false)
	e, ok := core.CatalogEntryByID(opt.ModelID)
	_, mOK := v.matchStarterModelIn(v.registry, opt, true, false)
	return eOK && ((opt.Engine != "polystrata" && ok && v.isModelEntryDownloaded(e)) || mOK)
}
func starterNinferEngineIDForGPU(g *core.StarterRecommendationGPU) string {
	gv := derefOr(g)
	cc, nm := trim(gv.ComputeCap), lowerTrim(gv.Name)
	return pick(g == nil, "", cmp.Or(pick(strings.HasPrefix(cc, "12.") || dlHas(nm, "rtx 50"), "engine-ninfer-win-cuda-rtx50-x64", ""), pick(cc == "8.9" || hasAnySubstring(nm, "rtx 40", "l40", " l4"), "engine-ninfer-win-cuda-rtx40-x64", ""), pick(cc == "8.6" || cc == "8.0" || hasAnySubstring(nm, "rtx 30", "a10"), "engine-ninfer-win-cuda-rtx30-x64", ""), pick(cc == "7.5" || hasAnySubstring(nm, "rtx 20", "gtx 16", "t4"), "engine-ninfer-win-cuda-rtx20-x64", "")))
}
func (v *viewState) switchToLocalNode() {
	rem, loc := v.nodes.setActiveNodeFn != nil || v.service != nil, func() { v.nodes.activeID = core.LocalNodeID; v.resetTargetTransientSelections() }
	callIf(v.remoteView(), func() { ndIf(rem, func() { v.selectViewNode(core.LocalNodeID) }, loc) })
}
func (v *viewState) matchRegisteredEngineForTask(t dlTask) (dlEng, bool) {
	wi, we, od, on, dn := dlCleanPtr(t.InstallationPath), dlCleanPtr(t.EnginePath), cleanMatchPath(t.OutDir), trim(t.OutName), trim(t.DisplayName)
	er, cm, eq := pick(emptyTrim(v.settings.Effective.WorkspaceRoot) != "", cleanMatchPath(filepath.Join(emptyTrim(v.settings.Effective.WorkspaceRoot), "engines")), ""), cleanMatchPath, func(a, b string) bool { return b != "" && a == b }
	callIf(v.service != nil && v.service.BoundPaths() != nil, func() { er = cm(v.service.BoundPaths().Engines) })
	p1 := func(e dlEng) bool { p := cm(e.Path); return p != "" && (eq(p, wi) || eq(p, we)) }
	e, ok := findFirstMatch(v.registry.Engines, p1, func(e dlEng) bool { return od != "" && od != er && pathEqualsOrContains(od, cm(e.Path)) }, func(e dlEng) bool { return eq(e.Name, on) || eq(e.Name, dn) })
	return pick(ok, v.localEngineAssetForCompat(e), dlEng{}), ok
}
func (v *viewState) resolveLocalEngineForTask(t dlTask) (dlEng, bool) {
	if eng, ok := v.matchRegisteredEngineForTask(t); ok {
		return eng, true
	}
	eng, ok := catalogEngineAssetForTask(v.engineCatalogRegistry().Families(), t.RequestedSourceUrl, t.SourceUrl)
	ep, ip, nm := dlCleanPtr(t.EnginePath), dlCleanPtr(t.InstallationPath), cmp.Or(trim(t.DisplayName), trim(t.OutName))
	setIf(&eng, !ok, inferEngineAssetFromText(t.Kind, nm, trim(t.SourceUrl+" "+t.RequestedSourceUrl)))
	setIf(&eng.Name, ok, cmp.Or(nm, eng.Name))
	eng.Path = cmp.Or(ep, ip, pick(ok, t.SourceUrl, eng.Path))
	eng.Family = cmp.Or(normalizeCatalogEngineFamily(core.EngineFamilyKey(eng.Family, eng.Name)), eng.Family)
	setIf(&eng.Backend, eng.Backend == "" && eng.Family != "", core.DetectEngineBackend(core.EngineBackendQuery{Family: eng.Family, EnginePath: eng.Path, Name: eng.Name, Distribution: eng.Distribution, Platform: v.downloadsHostPlatform()}))
	return eng, false
}
func (v *viewState) matchRegisteredModelForTask(t dlTask) (dlMod, bool) {
	cfg, su, ru, od, fn, on := dlCleanPtr(t.ModelConfigPath), trim(t.SourceUrl), trim(t.RequestedSourceUrl), cleanMatchPath(t.OutDir), emptyTrim(t.FileName), trim(t.OutName)
	mr, wf, eq, bn := dlCleanPtr(v.settings.Effective.ModelsRoot), pick(od != "" && fn != "", cleanMatchPath(filepath.Join(od, fn)), ""), func(a, b string) bool { return b != "" && a == b }, filepath.Base
	byURL := func(m dlMod) bool { return m.SourceURL != "" && (eq(m.SourceURL, su) || eq(m.SourceURL, ru)) }
	byDir := func(m dlMod) bool {
		p := cleanMatchPath(m.Path)
		return od != "" && od != mr && (p == od || (pathEqualsOrContains(od, p) && (fn == "" || bn(p) == fn)))
	}
	byNm := func(m dlMod) bool { return eq(m.Name, on) || (fn != "" && (m.Name == fn || bn(m.Path) == fn)) }
	return findFirstMatch(keepWhere(v.registry.Models, func(m dlMod) bool { return m.Available }), func(m dlMod) bool { return cfg != "" && cleanMatchPath(m.Path) == cfg }, byURL, func(m dlMod) bool { return wf != "" && cleanMatchPath(m.Path) == wf }, byDir, byNm)
}
func inferModelAssetFromTask(t dlTask) dlMod {
	fn := emptyTrim(t.FileName)
	base := cmp.Or(fn, trim(t.OutName), trim(t.DisplayName))
	m := dlMod{Name: base, Path: cmp.Or(dlCleanPtr(t.ModelConfigPath), cleanMatchPath(t.OutDir)), SourceURL: cmp.Or(trim(t.SourceUrl), trim(t.RequestedSourceUrl)), Available: true}
	if t.Kind == "polystrata_model" {
		m.Format, m.PackFamily = "strata_pack", inferyard.PolystrataFamily
		return m
	}
	if u, ok := findOne([]string{trim(t.SourceUrl), trim(t.RequestedSourceUrl)}, func(u string) bool { e, ok := core.CatalogEntryByURL(u); return ok && e.Kind == core.CatalogModel }); ok {
		e, _ := core.CatalogEntryByURL(u)
		q, arch := lowerTrim(e.Quantization), lowerTrim(e.Architecture)
		m.Format, m.Name = e.Format, strings.Join(nonEmptyStrings(e.ID, e.Title, e.Quantization, base), " ")
		setIf(&m.PackFamily, e.Format == "strata_pack", cmp.Or(e.Family, inferyard.PolystrataFamily))
		setIf(&m.QuantFormat, e.Format == "directory", pick(q == "pytorch_bin", "pytorch_bin", pick(q == "hf_quant" || dlHas(q, "awq") || dlHas(q, "gptq"), "hf_quant", pick(e.Family == "mlx-lm" || e.Family == "omlx" || e.Publisher == "mlx-community" || q == "mlx", "mlx", catalogEntryQuantFormat(e, e.Format)))))
		setIf(&m.Architecture, e.Format == "gguf", cmp.Or(catalogArchMap[arch], arch))
		return m
	}
	hay, uHay := dlLow(strings.Join(nonEmptyStrings(fn, t.OutName, t.DisplayName, t.SourceUrl, t.RequestedSourceUrl), " ")), dlLow(t.SourceUrl+" "+t.RequestedSourceUrl)
	isDir := !dlHas(hay, ".gguf") && !dlHas(hay, ".ninfer") && (hasAnySubstring(uHay, "/tree/", "/files/") || hasAnySubstring(hay, "mlx", "safetensors"))
	m.Format = pick(dlHas(hay, ".gguf"), "gguf", pick(dlHas(hay, ".ninfer"), "ninfer", pick(isDir, "directory", "gguf")))
	setIf(&m.QuantFormat, isDir, pick(hasAnySubstring(hay, "awq", "gptq"), "hf_quant", pick(dlHas(hay, "mlx"), "mlx", "")))
	return m
}
func (v *viewState) resolveLocalCompatibleEngineForModelTask(t dlTask, m dlMod) (dlEng, bool) {
	okE := func(e dlEng) bool {
		el := v.eligibility(e.Name)
		return e.Name != "" && pick(v.checks.Supported, el.State == core.EngineCheckEligible, el.State != core.EngineCheckIneligible) && compatibleBenchmarkEngine(m, v.localEngineAssetForCompat(e))
	}
	wi, cm, originEng := dlCleanPtr(t.InstallationPath), cleanMatchPath, v.downloadOriginEngineForTaskID(t.TaskId)
	p1 := func(e dlEng) bool { return t.Kind == "polystrata_model" && wi != "" && cm(e.Path) == wi && okE(e) }
	pOrigin := func(e dlEng) bool { return originEng != "" && e.Name == originEng && okE(e) }
	e, ok := findFirstMatch(v.registry.Engines, p1, pOrigin, func(e dlEng) bool { return v.engine != "" && e.Name == v.engine && okE(e) })
	callIf(!ok, func() { e, ok = findOne(orderEnginesWithinTracks(v.registry.Engines), okE) })
	return e, ok
}
func (v *viewState) downloadCompletionActionFor(t dlTask) dlCA {
	if t.Kind == "engine_update" {
		return dlCA{}
	}
	kGB, kNG := "downloads.polystrata.go_benchmark", "notif.action.go_benchmark"
	kSM, kNS := "common.action.start_model", "notif.action.start_model"
	mkA := func(m downloadCompletionMode, ck, nk string, fn func()) dlCA { return dlCA{m, ck, nk, fn} }
	onB := func(k taskSelectionKind) func() { return func() { v.openLocalBenchmarkForTask(t, k) } }
	goB := func(k taskSelectionKind) dlCA { return mkA(completionGoBenchmark, kGB, kNG, onB(k)) }
	origin := v.effectiveDownloadOrigin(t)
	if core.IsEngineDownloadKind(t.Kind) {
		eng, reg := v.resolveLocalEngineForTask(t)
		ce := v.localEngineAssetForCompat(eng)
		hasC := dlAny(v.registry.Models, func(m dlMod) bool { return m.Available && compatibleBenchmarkEngine(m, ce) })
		useB := !(reg && v.eligibility(eng.Name).State == core.EngineCheckIneligible) && ((t.Kind == "polystrata" && emptyTrim(t.ModelConfigPath) != "") || hasC)
		goMod := func() {
			v.switchToLocalNode()
			e, r := v.resolveLocalEngineForTask(t)
			callIf(!r && v.service != nil, func() { go v.refresh(true) })
			v.browseModels(v.engineCatalogFamilyFor(e, true), pick(r, e.Name, ""))
		}
		if !useB {
			return mkA(completionDownloadModels, "downloads.action.download_compatible_models", "downloads.action.download_compatible_models", func() { v.dlLeaveTo("models", goMod) })
		}
		if origin == downloadOriginBenchmark {
			return goB(taskSelectionKindEngine)
		}
		if t.Kind == "polystrata" && emptyTrim(t.ModelConfigPath) != "" {
			return mkA(completionStartModel, kSM, kNS, func() { v.startModelForDownloadTask(t) })
		}
		goInst := func() {
			v.switchToLocalNode()
			e, r := v.resolveLocalEngineForTask(t)
			v.browseInstalledModels(v.engineCatalogFamilyFor(e, true), pick(r, e.Name, ""))
		}
		return mkA(completionViewInstalled, "downloads.action.view_installed", "downloads.action.view_installed", func() { v.dlLeaveTo("models", goInst) })
	}
	m, ok := v.matchRegisteredModelForTask(t)
	setIf(&m, !ok, inferModelAssetFromTask(t))
	_, okE := v.resolveLocalCompatibleEngineForModelTask(t, m)
	goI := func() { v.switchToLocalNode(); v.openInstalledModelForTask(t) }
	if !okE {
		return mkA(completionViewInstalled, "downloads.action.view_installed", "downloads.action.view_installed", func() { v.dlLeaveTo("models", goI) })
	}
	if origin == downloadOriginBenchmark {
		return goB(taskSelectionKindModel)
	}
	return mkA(completionStartModel, kSM, kNS, func() { v.startModelForDownloadTask(t) })
}
func (v *viewState) renderDownloadCompletionAction(t core.DownloadTask) {
	a := v.downloadCompletionActionFor(t)
	dlActBtn(a.mode != completionNone && a.cardLabelKey != "" && a.onClick != nil, button, tr(a.cardLabelKey), "", v.busy, v.act(a.onClick))
}
func (v *viewState) pushDownloadDoneNotification(key string, t core.DownloadTask) {
	act := v.downloadCompletionActionFor(t)
	callIf(act.mode != completionNone, func() {
		isEng, nm := core.IsEngineDownloadKind(t.Kind), cmp.Or(trim(t.DisplayName), trim(t.OutName))
		kl := dlTR(pick(isEng, "common.engine", "common.model"))
		tgt, isP, lbl := pick(nm != "", dlTRf("desktop.notif.download.target", "kind", kl, "name", nm), kl), t.Kind == "polystrata", cmp.Or(trim(t.DisplayName), "PolyStrata")
		title, body := pick(isP, dlTR("desktop.notif.download.polystrata.done.title"), dlTRf("desktop.notif.download.done.title", "kind", kl)), ""
		switch {
		case isP && act.mode == completionGoBenchmark:
			body = dlTRf("notif.download.polystrata.done.body", "label", lbl)
		case isP && act.mode == completionStartModel:
			body = dlTRf("notif.download.model_done_ready.body", "target", lbl)
		case isP && act.mode == completionViewInstalled:
			body = dlTRf("notif.download.engine_done_ready.body", "target", lbl)
		case isP:
			body = dlTRf("notif.download.engine_done_need_models.body", "target", lbl)
		case act.mode == completionDownloadModels:
			body = dlTRf("notif.download.engine_done_need_models.body", "target", tgt)
		case act.mode == completionStartModel:
			body = dlTRf("notif.download.model_done_ready.body", "target", tgt)
		case act.mode == completionViewInstalled:
			body = dlTRf(pick(isEng, "notif.download.engine_done_ready.body", "notif.download.model_done_installed.body"), "target", tgt)
		default:
			body = dlTRf("notif.download.done.body", "target", tgt)
		}
		v.pushActionNotification(key, title, body, dlSS, false, dlTR(act.notifLabelKey), act.onClick)
	})
}
func (v *viewState) openLocalBenchmarkForTask(t core.DownloadTask, k taskSelectionKind) {
	v.dlLeaveTo("benchmarks", func() {
		v.clearModelsReturn()
		v.switchToLocalNode()
		callIf(!v.roundWorkActive() && v.running() == nil, func() {
			v.clearBenchmark()
			callIf(v.agentBench != nil, dlDo(func() { v.agentBench.current, v.agentBench.opened, v.agentBench.selected = nil, nil, false }, func() { v.agentBench.sweep, v.agentBench.typeTab, v.agentBench.typeTabSeen = false, 0, 0 }))
			v.task.stage, v.focusedRun, v.resumeSource, v.failure = "prepare_candidate", "", nil, nil
			v.detailMu.Lock()
			v.requestedDetail = ""
			v.detailMu.Unlock()
			_, done := v.applyTaskBenchmarkSelection(t, k)
			v.recordCandidateSelection()
			v.skipAutoModelAdopt, v.pendingTaskSelection = !done, pick(!done, &pendingTaskBenchmarkSelection{task: t, kind: k, initialEngine: v.engine, initialModel: v.model}, (*pendingTaskBenchmarkSelection)(nil))
			callIf(!done && v.service != nil, func() { go v.refresh(true) })
		})
		v.benchFlowOpen, v.benchmarksTab = true, benchmarksTabTasks
		v.navigateToNow("benchmarks", "")
	})
}
func (v *viewState) applyPendingTaskBenchmarkSelection(prevE, prevM, prevEP, prevMP string) bool {
	p := v.pendingTaskSelection
	if p == nil || v.remoteView() || v.running() != nil {
		return false
	}
	if prevE != p.initialEngine || prevM != p.initialModel {
		v.skipAutoModelAdopt, v.pendingTaskSelection = false, nil
		return false
	}
	applied, done := v.applyTaskBenchmarkSelection(p.task, p.kind)
	if done {
		v.skipAutoModelAdopt, v.pendingTaskSelection = false, nil
		callIf(applied, v.recordCandidateSelection)
		return applied
	}
	callIf(!applied, dlDo(func() { v.reconcileSelectedEngine(prevEP); v.reconcileSelectedModel(prevMP) }, func() { setIf(&v.model, v.engine == "", "") }))
	v.recordCandidateSelection()
	p.initialEngine, p.initialModel = v.engine, v.model
	return true
}
func (v *viewState) applyTaskBenchmarkSelection(t dlTask, k taskSelectionKind) (bool, bool) {
	if v.running() != nil {
		return false, false
	}
	if k == taskSelectionKindModel {
		m, found := v.matchRegisteredModelForTask(t)
		e, ok := v.resolveLocalCompatibleEngineForModelTask(t, pick(found, m, inferModelAssetFromTask(t)))
		callIf(ok, func() { v.engine, v.model = e.Name, pick(found, m.Name, "") })
		return ok, found
	}
	eng, hit := v.matchRegisteredEngineForTask(t)
	callIf(!hit && t.Kind == "polystrata" && dlCleanPtr(t.InstallationPath) == "" && dlCleanPtr(t.EnginePath) == "" && cleanMatchPath(t.OutDir) == "" && trim(t.OutName) == "", func() {
		pf, el, eg, in := inferyard.PolystrataFamily, v.eligibility, core.EngineCheckEligible, core.EngineCheckIneligible
		e, ok := findFirstMatch(v.registry.Engines, func(e dlEng) bool { return e.Family == pf && el(e.Name).State == eg }, func(e dlEng) bool { return e.Family == pf && el(e.Name).State != in })
		callIf(ok, func() { eng, hit = v.localEngineAssetForCompat(e), true })
	})
	if !hit || v.eligibility(eng.Name).State == core.EngineCheckIneligible {
		return false, hit
	}
	v.engine = eng.Name
	ce := v.localEngineAssetForCompat(eng)
	if wm := dlCleanPtr(t.ModelConfigPath); wm != "" {
		m, ok := findOne(v.registry.Models, func(m dlMod) bool { return m.Available && cleanMatchPath(m.Path) == wm })
		v.model = pick(ok && compatibleBenchmarkEngine(m, ce), m.Name, "")
		return true, ok
	}
	compat := keepWhere(v.registry.Models, func(m dlMod) bool { return m.Available && compatibleBenchmarkEngine(m, ce) })
	v.model = pick(len(compat) == 1, orDefault(compat, nil).Name, pick(v.model != "" && dlAny(compat, func(m dlMod) bool { return m.Name == v.model }), v.model, ""))
	return true, true
}
func trim(x string) string                { return strings.TrimSpace(x) }
func emptyTrim(p *string) string          { return strings.TrimSpace(emptyText(p)) }
func lowerTrim(x string) string           { return dlLow(strings.TrimSpace(x)) }
func clampUnit(v float64) float64         { return math.Max(0, math.Min(1, v)) }
func stateCol(k design.StateKind) s.Color { return design.TokensOf().State.ForKind(k) }
func (v *viewState) act(fn func()) func() { return func() { callIf(fn != nil, fn); v.notify() } }
func derefOr[T any](p *T) (z T)           { callIf(p != nil, func() { z = *p }); return z }
func pushIf[T any](d *[]T, ok bool, v T)  { callIf(ok, func() { *d = append(*d, v) }) }
func setIf[T any](d *T, ok bool, v T)     { callIf(ok, func() { *d = v }) }
func cleanMatchPath(p string) string      { return pick(trim(p) != "", filepath.Clean(trim(p)), "") }
func keyedWrap(k string, tr s.Attr, fn func()) ui.Element {
	return ui.Box().Key(k).Style(dlNoSh, tr).Children(fn)
}
func findOne[T any](xs []T, fn func(T) bool) (z T, ok bool) {
	i := slices.IndexFunc(xs, fn)
	callIf(i >= 0, func() { z, ok = xs[i], true })
	return
}
func findFirstMatch[T any](xs []T, ps ...func(T) bool) (z T, ok bool) {
	for _, p := range ps {
		if x, hit := findOne(xs, p); hit {
			return x, true
		}
	}
	return z, false
}
func orDefault[T any](xs []T, fn func(T) bool) (z T) {
	i := -1
	callIf(fn != nil, func() { i = slices.IndexFunc(xs, fn) })
	callIf(len(xs) > 0, func() { z = xs[max(0, i)] })
	return z
}
func keepWhere[T any](xs []T, fn func(T) bool) (o []T) {
	dlEach(xs, func(x T) { pushIf(&o, fn(x), x) })
	return
}
func mapTo[T, U any](xs []T, fn func(T) U) []U {
	out := make([]U, len(xs))
	for i, x := range xs {
		out[i] = fn(x)
	}
	return out
}
func countWhere[T any](xs []T, fn func(T) bool) (n int) {
	dlEach(xs, func(x T) { callIf(fn(x), func() { n++ }) })
	return
}
func hoverPressFg(c s.Color) []s.Attr {
	return []s.Attr{s.GroupHover(s.TextColor(c)), s.GroupPressed(s.TextColor(c))}
}
func mutedCaption(x string) ui.Element {
	t := design.TokensOf()
	return prettyText(x).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary))
}
func centerBox(w, h float32, fn func()) ui.Element {
	return ui.Box().Style(s.Width(w), s.Height(h), dlNoSh, dlCtr).Children(fn)
}
func decorIcon(ic func() *ui.SVG, sz float32, col s.Color) ui.Element {
	return design.Icon(ic).Style(s.Width(sz), s.Height(sz), dlNoSh, s.TextColor(col)).Role(ui.RoleNone)
}
func tooltipRow(g float32, fn func()) ui.Element {
	return design.TooltipGroup(ui.Row().Style(dlNoSh, s.Align(s.Center), s.Gap(g)), fn)
}
func insetColumn(k string, fn func()) ui.Element {
	t := design.TokensOf()
	return design.ApplyMaterial(ui.Column().Key(k).Style(dlFill, s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.NestedY)), design.MaterialInset).Children(fn)
}
func (v *viewState) copyCmdWell(cmd, tipK, subj string) {
	t, tip, sb := design.TokensOf(), tr(tipK), tr(subj)
	onC := v.act(func() { v.copyDownloadText(sb, cmd) })
	cardInsetWell(ui.Row().Style(dlFill, s.Align(s.Center), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(dlDo(func() { ui.Text(cmd).Style(dlGrow, dlMin0, s.FontSize(t.Type.Caption)).Selectable() }, func() { cardGhostIconButton(remixicon.Copy, tip).OnClick(onC) }))
}
func isGuidedInstallTask(t core.DownloadTask) bool {
	return t.Kind == "polystrata" || t.Kind == "polystrata_model" || t.Kind == core.ManagedStrataInstallMode || t.Kind == "engine_update" || core.IsManagedEngineInstallTask(t)
}
func polystrataTaskPhaseKeys(t dlTask) []string {
	return pick(t.Kind == "engine" || t.Kind == "engine_update", mapTo(pick(t.Kind == "engine", core.ManagedEngineInstallStages, core.VenvEngineUpdateStages), func(x string) string { return "downloads.stage." + x }), pick(t.Kind == "polystrata_model", polystrataModelPhaseLabelKeys, polystrataPhaseLabelKeys))
}
func polystrataStageIndex(kind, stage string) (int, bool) {
	if kind == "engine" || kind == "engine_update" {
		i := pick(kind == "engine_update" && stage == "upgrading", 1, slices.Index(pick(kind == "engine", core.ManagedEngineInstallStages, core.VenvEngineUpdateStages), stage))
		return i, i >= 0
	}
	i, ok := pick(kind == "polystrata_model", polystrataModelStageMap, polystrataStageMap)[stage]
	return i, ok
}
func polystrataPhaseIndex(t dlTask) int {
	n := len(polystrataTaskPhaseKeys(t))
	idx, ok := polystrataStageIndex(t.Kind, t.Stage)
	stepOK := t.Step != nil && (t.StepTotal == nil || *t.StepTotal == n) && *t.Step >= 1 && *t.Step <= n
	return pick(t.State == "done", n, pick(stepOK, derefOr(t.Step)-1, pick(ok, idx, pick(t.Step != nil && derefOr(t.Step) > 0, min(max(derefOr(t.Step)-1, 0), n-1), 0))))
}
func downloadFailureStageLabel(stage string) string {
	return pick(downloadFailureStageKeys[stage] != "", dlTR(downloadFailureStageKeys[stage]), cmp.Or(downloadStageLabel(stage), stage))
}
func blockerBytesPtr(v any) *int64 {
	ptr := func(x int64) *int64 { return pick(x >= 0, &x, (*int64)(nil)) }
	n64, ok64 := v.(int64)
	ni, oki := v.(int)
	jn, okj := v.(json.Number)
	p, e1 := jn.Int64()
	f, ok := v.(float64)
	callIf(okj, func() { nf, e := jn.Float64(); f, ok = nf, e == nil })
	return pick(ok64 || oki || (okj && e1 == nil && p >= 0), ptr(pick(ok64, n64, pick(oki, int64(ni), p))), pick(ok && !math.IsNaN(f) && !math.IsInf(f, 0) && f >= 0 && f <= math.MaxInt64, ptr(int64(f)), (*int64)(nil)))
}
func extractPreflightBlockers(details map[string]any) (out []preflightBlockerItem) {
	add := func(m map[string]any) {
		msg, code := trim(stringDetail(m, "message")), trim(stringDetail(m, "code"))
		pushIf(&out, msg != "" || code != "", preflightBlockerItem{code: code, message: msg, fixCommand: trim(stringDetail(m, "fix_command")), requiredBytes: blockerBytesPtr(m["required_bytes"]), freeBytes: blockerBytesPtr(m["free_bytes"])})
	}
	if list, ok := details["blockers"].([]map[string]any); ok {
		dlEach(list, add)
	} else if list, ok := details["blockers"].([]any); ok {
		dlEach(list, func(it any) { m, ok := it.(map[string]any); callIf(ok, func() { add(m) }) })
	}
	return out
}
func preflightBlockerBaseText(it preflightBlockerItem) string {
	msg, ok := humanKnown(it.code)
	lbl := deviceLabel(it.code)
	return cmp.Or(pick(it.code != "" && ok, msg, ""), pick(it.code != "" && lbl != it.code, lbl, ""), it.message, it.code)
}
func formatPreflightBlockerText(it preflightBlockerItem) string {
	base := trim(preflightBlockerBaseText(it))
	p := dlTrimSfx(dlTrimSfx(base, "."), l10n.T(l10n.LanguageZhHans, "downloads.punctuation.period"))
	return pick(it.requiredBytes == nil && it.freeBytes == nil, base, pick(it.freeBytes != nil && it.requiredBytes != nil, dlTRf("downloads.blocker.disk_free_and_required", "prefix", p, "free", formatDownloadBytes(derefOr(it.freeBytes)), "required", formatDownloadBytes(derefOr(it.requiredBytes))), pick(it.requiredBytes != nil, dlTRf("downloads.blocker.disk_required", "prefix", p, "required", formatDownloadBytes(derefOr(it.requiredBytes))), dlTRf("downloads.blocker.disk_free", "prefix", p, "free", formatDownloadBytes(derefOr(it.freeBytes))))))
}
func polystrataTaskKindLabel(k string) string {
	return tr(cmp.Or(polystrataTaskKindKeys[k], "downloads.polystrata.task_kind"))
}
func downloadLogTailKey(id, lp string) string {
	return pick(trim(lp) != "", "download:"+id+"\x00"+trim(lp), "")
}
func (v *viewState) readDownloadLogSnippet(id, lp string) (sn string) {
	k := downloadLogTailKey(id, lp)
	callIf(k != "", func() { sn, _, _ = v.cachedLogTail(k, func() (string, error) { return readLogTail(lp, 4096), nil }) })
	return sn
}
func (v *viewState) polystrataInstallLogSection(id, lp string, run bool) {
	t, open, fol := design.TokensOf(), pageWindowState("polystrata-log-open-"+id, func() bool { return false }), pageWindowState("polystrata-log-follow-"+id, newStreamFollowState)
	at, cy, fg1, fg2, fg3 := t.Space.Rel.Atomic, t.Space.Inset.ControlY, t.Color.FgPrimary, t.Color.FgSecondary, t.Color.FgTertiary
	tSt, ic, tLbl := append([]s.Attr{s.FontWeight(500), s.FontSize(t.Type.Caption), s.TextColor(fg2), dlSingle}, hoverPressFg(fg1)...), pick(*open, remixicon.ChevronDown, remixicon.ChevronRight), tr("downloads.polystrata.log.title")
	togC, togL := dlDo(func() { decorIcon(ic, 13, fg2).Style(hoverPressFg(fg1)...) }, func() { ui.Text(tLbl).Style(tSt...) }), tr(pick(*open, "downloads.polystrata.log.hide", "downloads.polystrata.log.view"))
	togOn := v.act(func() { *open = !*open; callIf(*open, fol.jumpToLatest) })
	logBody := func() {
		sn := v.readDownloadLogSnippet(id, lp)
		buf := v.streams.Sync("log-polystrata-"+id, sn, run)
		st, lb, sz := buf.Streaming() || !buf.Settled(), filepath.Base(lp), t.Type.ShellLabel
		dlDo(func() { fol.sync(st) }, func() { fol.watchScroll(func() bool { return st }) })()
		headBg, bodyBg, bdrCol := studioCodeSurfaceColors(false)
		cpOn := func(text string) { v.copyDownloadText(tr("downloads.copy_subject.install_log"), text) }
		hdrC := dlDo(func() { decorIcon(remixicon.Code, 13, fg3) }, func() { ndTipTxt(lb, lp, sz, fg2, true, dlGrow, s.Font("monospace")) }, func() {
			callIf(sn != "", func() {
				renderStudioCodeCopyButton("polystrata-log-"+id, tr("common.copy"), tr("downloads.polystrata.log.copy_label"), sn, cpOn)
			})
		})
		logBox := func() {
			lh := ui.Column().Key("polystrata-log-host-"+id).Style(dlFill, s.Height(168)).Busy(st)
			lh.Children(func() {
				sc := ui.ScrollView().Key("polystrata-log-scroll-"+id).TrackScroll(fol.scrollState()).Scrollbars(false).Style(dlFill, dlGrow, s.MinHeight(0))
				emT, logFont := tr("downloads.polystrata.log.empty"), ui.Font{Family: "monospace", Size: t.Type.ShellLabel, Lang: uiLang()}
				sc.Children(func() {
					ui.Box().Style(dlFill, s.Padding(t.Space.Inset.NestedY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(dlDo(func() { dlCapIf(sn == "", emT, fg3) }, func() {
						callIf(sn != "", func() {
							renderStudioStreamCode("polystrata-log-"+id, buf.VisibleText(), "log", logFont, 1.55, fg1, false, buf)
						})
					}))
				})
				design.RenderOverlayScrollbars(lh, sc, design.OverlayScrollbarOptions{Key: "polystrata-log-" + id, Scroll: fol.scrollState(), Vertical: true, HitZoneWidth: scrollbarGutter, SurfaceColor: bodyBg})
				ui.Show(fol.showJumpButton, func() { renderJumpToLatestPill("jump-polystrata-log-"+id, fol.jumpToLatest) })
			})
		}
		box := ndCol("", t.Space.Scale.Zero, dlDo(func() {
			fillRow(t.Space.Rel.Tight, hdrC).Style(s.MinHeight(t.Control.MD), s.Background(headBg), s.Padding(cy, t.Space.Inset.NestedY, cy, t.Space.Inset.NestedX))
		}, func() { cardDivider() }, logBox), s.Radius(t.Radius.Inset), s.Overflow(s.Clip), s.Background(bodyBg))
		if currentPreferences().HighContrast {
			design.ApplyBorderOverlay(box, 1.5, bdrCol, t.Radius.Inset)
		} else {
			box.Style(border1(bdrCol))
		}
	}
	togK, togSt, togCh := "polystrata-log-toggle-"+id, s.Of(s.AlignSelf(s.Start), s.MinHeight(t.Control.XS), s.Padding(cy, cy, cy, 0)), func() { hCenter(at, togC) }
	ndCol("polystrata-live-log-"+id, at, dlDo(func() { ui.ButtonBase().Key(togK).Style(togSt).Group().Label(togL).OnClick(togOn).Children(togCh) }, func() { dlRev("polystrata-live-log-body-"+id, *open, logBody) }))
}
func (c *cancellingDownloadsState) set(id string, active bool) {
	callIf(c != nil && id != "", func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		ndIf(active, func() { setMap(&c.ids, id, true) }, func() { delete(c.ids, id) })
	})
}
func (c *cancellingDownloadsState) has(id string) bool {
	if c == nil || id == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ids[id]
}
func cancellingDownloadsStore() *cancellingDownloadsState {
	return pageWindowState("pages.cancelling_downloads", func() cancellingDownloadsState { return cancellingDownloadsState{ids: map[string]bool{}} })
}

const downloadTaskStackWidth float32 = 548

func downloadTaskLead(dotKey, kind, hint, stage, state string, spin bool, prog float64, name string, titleSize float32) {
	t := design.TokensOf()
	ui.Row().Style(dlMin0, dlMaxW, s.Shrink(1), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
		renderDownloadIconAndDot(dotKey, kind, hint, stage, state, spin, prog)
		truncTextMiddle(name, titleSize, 700, t.Color.FgPrimary, false).Style(s.Shrink(1), dlMaxW)
	})
}

func downloadTaskHeaderRow(key string, stackW float32, left, right func()) {
	t := design.TokensOf()
	g := t.Space.Rel
	row := ui.Row().Key(key).Style(dlFM, s.Align(s.Center), s.Gap(g.Group))
	stk := compactForWidth(containerWidth(row, 0), stackW)
	callIf(stk, func() { row.Style(s.Direction(s.Vertical), s.Align(s.Stretch), s.Gap(g.Tight)) })
	leftAttrs := []s.Attr{dlMin0, s.Align(s.Center), s.Gap(g.Tight), pick(stk, s.Of(dlFill, s.Wrap(true)), dlGrow)}
	rightAttrs := []s.Attr{s.Align(s.Center), s.Gap(g.Tight), s.MinHeight(t.Control.MD), s.Justify(s.End), pick(stk, s.Of(dlFM, s.Wrap(true)), dlNoSh)}
	row.Children(func() {
		ui.Row().Style(leftAttrs...).Children(left)
		design.TooltipGroup(ui.Row().Style(rightAttrs...), right)
	})
}

func (v *viewState) polystrataDownloadTaskCard(task core.DownloadTask) {
	c, t, name, loc, id := ui.Current(), design.TokensOf(), downloadDisplayName(task), design.ContextLocale(), task.TaskId
	ti, run, cs := t.Space.Rel.Tight, !terminal(task.State) || (v.pendingDestructive.kind == string(destructiveCancelDownload) && v.pendingDestructive.id == id), cancellingDownloadsStore()
	callIf(terminal(task.State), func() { cs.set(id, false) })
	cancelling, lp, hasTot := !terminal(task.State) && cs.has(id), emptyTrim(task.LogPath), derefOr(task.TotalBytes) > 0
	ov, hasP := task.OverallPercent != nil, task.OverallPercent != nil || task.Percent != nil
	pR, pL := clampUnit(pick(ov, derefOr(task.OverallPercent), derefOr(task.Percent))/100), tr(pick(!ov && hasTot, "downloads.progress.download_label", "downloads.progress.install_label"))
	ratio, barLbl := pick(hasP, pR, pick(hasTot, progressValue(task.DownloadedBytes, task.TotalBytes), -1.0)), pick(hasP, pL, tr(pick(hasTot, "downloads.progress.download_label", "common.task.download_activity")))
	stW := dotBadgeMinWidth(c.Theme().Rem(.86), 2*ti+2, tr("downloads.badge.installing"), tr("downloads.badge.installed"), stateLabelFor(loc, "cancelling"), stateLabelFor(loc, "failed"), stateLabelFor(loc, "cancelled"))
	pLbls := mapTo(polystrataTaskPhaseKeys(task), tr)
	ui.Column().Key(id).Label(name).Style(dlFill, s.Gap(ti), s.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
		downloadTaskHeaderRow("dl-hdr-"+id, downloadTaskStackWidth, func() {
			dlKind := pick(task.Kind == "polystrata_model", "model", "engine")
			dlHint := resolveDownloadTaskOrgHint(dlKind, name, task.SourceUrl, task.RequestedSourceUrl)
			downloadTaskLead("dl-dots-"+id, dlKind, dlHint, task.Stage, task.State, run, ratio, name, t.Type.Caption)
			smBadge(polystrataTaskKindLabel(task.Kind), dlSN, badgeOutline)
			bs := pick(cancelling, "cancelling", task.State)
			smBadge(pick(bs == "done", dlTR("downloads.badge.installed"), pick(bs == "cancelling" || bs == "failed" || bs == "cancelled", stateLabel(bs), dlTR("downloads.badge.installing"))), pick(bs == "done", dlSS, pick(bs == "cancelling", dlSW, pick(bs == "failed" || bs == "cancelled", downloadStateKind(bs), dlSA))), badgeSoft).Style(s.MinWidth(stW))
		}, func() {
			cOpt := destructiveOption{kind: destructiveCancelDownload, id: id, label: tr("downloads.polystrata.cancel_install"), confirmLabel: tr("downloads.polystrata.cancel_install_confirm"), dismissLabel: tr("downloads.polystrata.resume_install"), prompt: tr("downloads.polystrata.cancel_install_prompt"), disabled: v.busy || cancelling}
			cMsg := dlTR("downloads.polystrata.toast.cancel_requested")
			onCancel := v.act(dlDo(func() { cs.set(id, true) }, func() {
				v.workDownload(func() (string, *core.ApiError) {
					_, e := v.service.CancelDownload(id)
					callIf(e != nil, func() { cs.set(id, false) })
					return cMsg, e
				})
			}))
			doneActs := func() {
				callIf(task.State == "done", func() { v.renderDownloadCompletionAction(task) })
				cn, dl, rK := task.State == "cancelled", tr("downloads.action.dismiss"), pick(task.State == "cancelled", "downloads.polystrata.toast.resumed", "downloads.polystrata.toast.retried")
				retryMeta := v.downloadOriginMetaForTaskID(id)
				if retryMeta.origin == downloadOriginUnknown {
					retryMeta = v.currentDownloadOriginMeta()
				}
				onR := v.act(func() {
					v.dlTaskToastWithOrigin(rK, retryMeta, func() (dlTask, *core.ApiError) { return v.service.RetryDownload(id) })
				})
				dlActBtn((task.State == "failed" || cn) && task.Kind != "engine_update", button, tr(pick(cn, "downloads.polystrata.resume_install", "downloads.polystrata.retry_install")), "", v.busy || v.downloadRetryActive(task), onR)
				dlIconBtn(task.State == "done" || task.State == "failed" || cn, outlineIconButton, remixicon.X, dl, dl+" · "+name, false, v.act(func() { v.dismissDownloadTask(task) }))
			}
			ndIf(run, func() { v.destructiveDialog(cOpt, onCancel) }, doneActs)
		})
		collapseReveal("polystrata-running-"+id, run, ti, func() {
			phaseProgress(phaseProgressOptions{Labels: pLbls, Current: polystrataPhaseIndex(task), RowLabel: tr("downloads.polystrata.phase_row_label")})
			bps, rem := derefOr(task.BytesPerSecond), float64(max(0, derefOr(task.TotalBytes)-task.DownloadedBytes))
			bp := nonEmptyStrings(pick(hasTot, formatDownloadBytes(task.DownloadedBytes)+" / "+formatDownloadBytes(derefOr(task.TotalBytes)), pick(task.DownloadedBytes > 0, formatDownloadBytes(task.DownloadedBytes), "")), pick(bps > 0 && (hasTot || task.DownloadedBytes > 0), formatRate(bps), ""), pick(bps > 0 && hasTot && task.DownloadedBytes < derefOr(task.TotalBytes), trf("downloads.eta.remaining", "eta", formatDownloadETA(rem/max(bps, 1))), ""))
			hRow(0, func() {
				attrs, tipTxt, st := []s.Attr{s.FontSize(t.Type.ShellLabel), dlTN, s.TextColor(t.Color.FgSecondary), dlMin0}, func(el dlEl, s string) { design.TooltipIfTruncated(el, s, s, t.Type.ShellLabel, false) }, strings.Join(bp, " · ")
				ndIf(st != "", func() { tipTxt(ui.Text(st).Style(attrs...), st) }, func() {
					eK, fE := "common.elapsed.running", formatDownloadETA
					sig, ini := liveElapsedSignal(safeCurrentContext(), cmp.Or(task.StageStartedAt, task.StartedAt), func(d time.Duration) string { return l10n.Tf(loc, eK, "duration", fE(max(1, d.Seconds()))) }, nil)
					ndIf(sig != nil, func() { tipTxt(ui.Textf("%s", sig).Style(attrs...), ini) }, func() { callIf(ini != "", func() { tipTxt(ui.Text(ini).Style(attrs...), ini) }) })
				})
			}).Style(dlMin0, s.MinHeight(shellLabelLineHeight()))
			progressBar(ratio, barLbl).Style(s.Height(4))
			live, lSz, fg3 := emptyTrim(task.Detail), t.Type.ShellDetail, t.Color.FgTertiary
			for ls, i := strings.Split(pick(live == "", v.readDownloadLogSnippet(id, lp), ""), "\n"), 0; live == "" && i < len(ls); i++ {
				live = trim(ls[len(ls)-1-i])
			}
			hRow(0, func() { callIf(live != "", func() { ndTipTxt(live, live, lSz, fg3, false, s.Font("monospace")) }) }).Style(dlMin0, s.MinHeight(shellLabelLineHeight()))
		})
		dlRev("polystrata-failed-phase-"+id, !run && task.State == "failed", func() {
			fi, idx, ok := min(polystrataPhaseIndex(task), len(pLbls)-1), 0, false
			callIf(task.Error != nil, func() { idx, ok = polystrataStageIndex(task.Kind, stringDetail(task.Error.Details, "failure_stage")) })
			phaseProgress(phaseProgressOptions{Labels: pLbls, Current: pick(ok, idx, fi), Failed: true, RowLabel: tr("downloads.polystrata.phase_row_label")})
		})
		dlRev("polystrata-error-"+id, task.Error != nil, func() {
			err, k := v.downloadErrorForTask(task)
			v.downloadErrorViewWithOptions(err, false, false, k, v.polystrataProxyErrorHint(task))
		})
		dlRev("polystrata-log-"+id, lp != "" && (run || task.State == "failed") && v.readDownloadLogSnippet(id, lp) != "", func() { v.polystrataInstallLogSection(id, lp, run) })
		v.modelMirrorFallbackNotice(task)
	})
}
