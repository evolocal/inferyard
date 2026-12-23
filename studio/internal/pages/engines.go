package pages

import (
	"cmp"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	sy "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/engine"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const engineRowIconSize float32 = 34

var (
	engineStateKinds = map[string]design.StateKind{"running": svcSS, "starting": svcSA, "stopping": svcSA, "failed": svcSD, "orphaned": svcSW}
	pep440CandRe     = regexp.MustCompile(`(?i)^(v?\d+\.\d+(?:\.\d+)?)(a|b|rc)(\d+)$`)
)

type (
	engineFamilyGroup struct {
		FamilyID, Title, CatalogFamilyID              string
		Primary                                       core.EngineAsset
		Engines                                       []core.EngineAsset
		Variants                                      []string
		UpdateCount, UnavailableCount, CleanableCount int
		HasPrimaryUpdate                              bool
		DefaultNames, DuplicateVer                    map[string]bool
	}
	pendingEngineCleanup struct {
		seq                  uint64
		open, inspecting     bool
		familyID, familyName string
		plan                 core.OldEngineCleanupPlan
	}
	engineHeaderActionOptions struct {
		statusText, actionLabel, action, tooltip string
		kind                                     design.StateKind
		busy, disabled                           bool
	}
)

func engTrackKey(e svcEA) string                 { return cmp.Or(trim(e.TrackKey), core.EngineDefaultTrackKey(e)) }
func engineStateKind(st string) design.StateKind { return engineStateKinds[st] }
func engineFamilyTitle(f, a string) string {
	if d, ok := engine.Lookup(f); ok {
		return d.Meta().DisplayName
	}
	return pick(a == "prism_llama_server_v1" || a == "llama_cpp_b11146_v1", engine.DisplayName("llama-cpp"), a)
}
func formatContextTokens(n int64) string {
	return pick(n <= 0, "", pick(n >= 1024 && n%1024 == 0, svcFmt("%dK", n/1024), groupedInt(n)))
}
func validLoopbackURL(r string) (string, bool) {
	ok := r != "" && isLoopbackURL(r)
	return pick(ok, r, ""), ok
}
func engineWebUIInfo(st svcES) (string, bool, string) {
	u, ok := validLoopbackURL(st.Endpoint)
	return webUIInfoForURL(st, u, ok)
}
func webUIInfoForURL(st core.EngineState, u string, ok bool) (string, bool, string) {
	caps, known := engine.CapabilitiesOf(st.Family)
	apiOnly := known && !caps.SupportsWebUI
	off := !ok || st.WebUIDisabled || apiOnly
	webURL := u
	if !off && known {
		webURL = engine.WebUIURL(st.Family, u, st.WebUIDisabled)
	}
	return pick(off, pick(ok, u, ""), webURL), !off && st.State == "running", pick(off && ok, l10n.TR(pick(st.WebUIDisabled, "engine.webui.disabled", "engine.webui.api_only")), "")
}
func compatibleBenchmarkEngine(m core.ModelAsset, e core.EngineAsset) bool {
	g := m.Format != "directory" && m.Format != "strata_pack" && m.Format != "ninfer"
	caps, known := engine.CapabilitiesOf(e.Family)
	if core.IsPrismOnlyGGUF(m) {
		return g && (e.Family == "" || e.Family == "llama-cpp") && !core.IsNonPrismLlamaEngine(e)
	}
	if core.IsQwen4GGUF(m) {
		if e.Family == inferyard.StrataFamily {
			return core.CompatibleStrataQwen4GGUF(m, e)
		}
		if e == (svcEA{}) || e.Family == "" || e.Family == "llama-cpp" {
			return g && (e == (svcEA{}) || core.SupportsQwen4LlamaEngine(e))
		}
		return (!known || caps.SupportsFormalBenchmark) && core.CompatibleStandaloneEngine(m, e)
	}
	return pick(e.Family == "" || e.Family == "llama-cpp", g, (!known || caps.SupportsFormalBenchmark) && core.CompatibleStandaloneEngine(m, e))
}
func (s *viewState) findEngineAsset(n string) (core.EngineAsset, bool) {
	if s != nil && n != "" {
		return findOne(s.activeRegistry().Engines, func(e svcEA) bool { return e.Name == n })
	}
	return svcEA{}, false
}
func (s *viewState) selectedEngineAsset() *core.EngineAsset {
	if i := slices.IndexFunc(s.registry.Engines, func(e svcEA) bool { return e.Name == s.engine }); i >= 0 {
		return &s.registry.Engines[i]
	}
	return nil
}
func (s *viewState) localEngine() *core.EngineAsset {
	e := s.selectedEngineAsset()
	return pick(e != nil && e.Kind == "local_installation", e, (*svcEA)(nil))
}
func (s *viewState) selectedEnginePath() string {
	return pick(s.selectedEngineAsset() != nil, cleanMatchPath(derefOr(s.selectedEngineAsset()).Path), "")
}
func (s *viewState) skipsLegacyDevicePreflight() bool { return len(s.registry.Engines) > 0 }
func (s *viewState) recordCandidateSelection() {
	callIf(s != nil, func() { s.lastCandidateEngine, s.lastCandidateInit = s.engine, true })
}
func (s *viewState) reconcileSelectedEngine(prev string) bool {
	if s.engine == "" || s.selectedEngineAsset() != nil {
		return false
	}
	e, ok := findOne(s.registry.Engines, func(e svcEA) bool { return prev != "" && cleanMatchPath(e.Path) == prev })
	s.engine, s.model = pick(ok, e.Name, ""), pick(ok, s.model, "")
	return !ok
}
func (s *viewState) localCandidateRequest(bs []string, reused *core.EngineState) *core.LocalCandidateRequest {
	if s.selectedEngineAsset() == nil {
		return nil
	}
	r := &core.LocalCandidateRequest{ModelName: s.model, EngineName: s.engine, Bundles: bs, ReasoningMode: s.effectiveReasoningMode()}
	callIf(reused != nil && reused.Pid > 0 && reused.Endpoint != "", func() { r.ServicePID, r.Endpoint = reused.Pid, reused.Endpoint })
	return r
}
func (s *viewState) engineAssetForCompat(e core.EngineAsset) core.EngineAsset {
	if s == nil || s.remoteView() || e.Name == "" {
		return e
	}
	el := s.eligibility(e.Name)
	setIf(&e.Family, el.State == core.EngineCheckEligible, cmp.Or(e.Family, el.Family))
	setIf(&e.Backend, el.State == core.EngineCheckEligible, cmp.Or(core.BackendFromEligibility(el), e.Backend))
	return core.EngineWithVerifiedVersion(e, el)
}
func (s *viewState) isBenchmarkEngineUsable(n string) bool {
	if s == nil || n == "" {
		return false
	}
	_, ok := s.findEngineAsset(n)
	el := s.eligibility(n)
	return pick(s.remoteView(), ok, pick(s.checks.Supported, el.State == core.EngineCheckEligible, el.State != core.EngineCheckIneligible))
}
func (s *viewState) compatibleStandaloneEngine(m svcMA, e svcEA) bool {
	eng := s.engineAssetForCompat(e)
	if s.remoteView() {
		return core.CompatibleStandaloneEngineForSnapshot(m, eng, s.activeNode().DeviceSnapshot.Snapshot)
	}
	if len(s.device.Snapshot) > 0 && !core.CompatibleStandaloneEngineForSnapshot(m, eng, s.device.Snapshot) {
		return false
	}
	return core.CompatibleStandaloneEngine(m, eng)
}
func (s *viewState) compatibleBenchmarkEngineForView(m core.ModelAsset, e core.EngineAsset) bool {
	return compatibleBenchmarkEngine(m, s.engineAssetForCompat(e))
}
func (s *viewState) compatibleModel(m core.ModelAsset) bool {
	e, ok := s.findEngineAsset(s.engine)
	return pick(ok, s.compatibleBenchmarkEngineForView(m, e), compatibleBenchmarkEngine(m, svcEA{}))
}
func (s *viewState) hasSelectedUsableEngine() bool {
	_, ok := s.findEngineAsset(s.engine)
	return s != nil && s.engine != "" && ok && s.isBenchmarkEngineUsable(s.engine)
}
func (s *viewState) compatibleModelsForSelectedEngine() []core.ModelAsset {
	return pick(!s.hasSelectedUsableEngine(), ([]svcMA)(nil), keepWhere(s.activeRegistry().Models, func(m svcMA) bool { return m.Available && s.compatibleModel(m) }))
}
func (s *viewState) resolveCompatibleEngineForModel(mn string) string {
	m, ok := s.findModelAsset(mn)
	if s == nil || mn == "" || !ok || !m.Available {
		return ""
	}
	u := func(e svcEA) bool {
		return s.isBenchmarkEngineUsable(e.Name) && s.compatibleBenchmarkEngineForView(m, e)
	}
	e, ex := s.findEngineAsset(s.engine)
	f, _ := findOne(orderEnginesWithinTracks(s.activeRegistry().Engines), u)
	return pick(ex && u(e), e.Name, f.Name)
}
func (s *viewState) reconcileCandidateSelection() {
	if s == nil {
		return
	}
	_, hasE := s.findEngineAsset(s.engine)
	setIf(&s.engine, !hasE, "")
	if !s.hasSelectedUsableEngine() && (s.engine == "" || s.eligibility(s.engine).State == core.EngineCheckIneligible) {
		s.model = ""
	} else if s.hasSelectedUsableEngine() && s.lastCandidateInit && s.engine != s.lastCandidateEngine {
		c := s.compatibleModelsForSelectedEngine()
		setIf(&s.model, s.model != "" && !slices.ContainsFunc(c, func(m svcMA) bool { return m.Name == s.model }), "")
		setIf(&s.model, s.model == "" && !s.skipAutoModelAdopt && len(c) == 1, orDefault(c, nil).Name)
	} else if m, ok := s.findModelAsset(s.model); s.model != "" && (!ok || !m.Available || !s.compatibleModel(m)) {
		s.model = ""
	}
}
func pathEqualsOrContains(d, t string) bool {
	return d != "" && t != "" && (t == d || strings.HasPrefix(t, d+string(filepath.Separator)))
}
func (s *viewState) resolveHistoryRerunSelection(r core.RunSummary) (string, string) {
	if s == nil {
		return "", ""
	}
	wp, wm, ws, wf, we := cleanMatchPath(emptyText(r.ModelPath)), emptyTrim(r.ModelName), emptyTrim(r.ServedModel), emptyTrim(r.EngineFamily), emptyTrim(r.Engine)
	m, hasM := findFirstMatch(keepWhere(s.registry.Models, func(x svcMA) bool { return x.Available }),
		func(x svcMA) bool { return wp != "" && x.Path != "" && cleanMatchPath(x.Path) == wp },
		func(x svcMA) bool {
			return (wm != "" && (x.Name == wm || (x.Path != "" && filepath.Base(x.Path) == wm))) || (ws != "" && x.Name == ws)
		},
		func(x svcMA) bool {
			return wp != "" && x.Format == "strata_pack" && slices.ContainsFunc(x.CoveredPaths, func(cp string) bool { return pathEqualsOrContains(wp, cleanMatchPath(cp)) })
		})
	comp, isDef := func(e svcEA) bool { return hasM && s.compatibleBenchmarkEngineForView(m, e) }, func(e svcEA) bool { return e.IsDefault }
	usable, ch, ok := keepWhere(orderEnginesWithinTracks(s.registry.Engines), func(e svcEA) bool { return s.isBenchmarkEngineUsable(e.Name) }), svcEA{}, false
	if wf != "" {
		fam := keepWhere(usable, func(e svcEA) bool { return e.Family == wf })
		c := keepWhere(fam, comp)
		d, dOK := findOne(fam, isDef)
		ch, ok = pick(len(fam) == 1, orDefault(fam, nil), pick(len(c) > 0, orDefault(c, isDef), d)), len(fam) == 1 || len(c) > 0 || dOK
	} else {
		isL, wb := we == "prism_llama_server_v1" || strings.HasPrefix(we, "llama_cpp_"), filepath.Base(we)
		ch, ok = findOne(usable, func(e svcEA) bool {
			return we != "" && (e.Name == we || e.Family == we || (e.Path != "" && filepath.Base(e.Path) == wb) || (isL && (e.Family == "" || e.Family == "llama-cpp")))
		})
		if c := keepWhere(usable, comp); !ok && len(c) > 0 {
			e, dOK := findOne(c, isDef)
			ch, ok = pick(dOK, e, c[0]), dOK || len(c) == 1
		}
	}
	return pick(ok, ch.Name, ""), pick(ok && comp(ch), m.Name, "")
}
func modelLabel(m core.ModelAsset) string {
	return pick(m.Format == "directory", l10n.TRf("models.label.directory", "name", m.Name), pick(m.Format == "gguf", m.Name+" · GGUF", pick(m.Format == "strata_pack", m.Name+" · PolyStrata", m.Name)))
}
func (s *viewState) hasUncheckedRegistryEngine() bool {
	return s.checks.Supported && slices.ContainsFunc(s.registry.Engines, func(e svcEA) bool { _, ok := s.checks.Engines[e.Name]; return !ok })
}
func (s *viewState) firstIneligibleEngine() (string, core.EngineEligibility, bool) {
	e, ok := findOne(s.registry.Engines, func(e svcEA) bool { return s.eligibility(e.Name).State == core.EngineCheckIneligible })
	return pick(ok, e.Name, ""), pick(ok, s.eligibility(e.Name), core.EngineEligibility{}), ok
}
func (s *viewState) localSelectionError() string {
	le := s.localEngine()
	bad := slices.ContainsFunc(s.registry.Models, func(m svcMA) bool { return m.Name == s.model && !s.compatibleModel(m) })
	return pick(s.engine == "", "", pick(bad, l10n.TR("engine.local.error.format_mismatch"), pick(le != nil && s.eligibility(le.Name).State != core.EngineCheckEligible, l10n.TR("engine.local.error.wait_verification"), "")))
}
func (s *viewState) currentRoundTask(b string) *core.RunTask {
	if s.task.bindings == nil {
		return nil
	}
	m := s.task.bindings.localTasks
	i := slices.IndexFunc(s.tasks, func(t core.RunTask) bool { n, ok := m[t.TaskId]; return t.TaskId != "" && ok && n == b })
	return pick(i >= 0, func() *core.RunTask { return &s.tasks[i] }, func() *core.RunTask { return nil })()
}
func (s *viewState) localSelectionView() {
	s.benchmarkReasoningView()
	r := s.localSelectionError()
	compactNoticeReveal("local-selection-error", r != "", design.TokensOf().Space.Rel.Atomic, svcSW, r)
}
func (s *viewState) localEngineRegistrationView() {
	t := design.TokensOf()
	g, in, c, sz, tt, stA, uA := t.Space.Rel, t.Space.Inset, t.Color, currentTheme().FontSize, design.TooltipIfTruncated, sy.Of(svcGrow0, svc1L), sy.Of(sy.AlignSelf(sy.Center), svcNoShr)
	s.localEngineWizardView()
	sd, rmL, regL, regB, regD, regA := tr("engine.local.schema_desc"), tr("engine.local.remove_registration"), tr("engine.local.import_register"), s.actionBusy("install-register"), s.busy || s.installationPath == "" || pathError(s.installationPath) != "", func() { s.changeInstallation("register", s.installationPath) }
	design.Fold(tr("engine.local.import_fold"), func() {
		design.Fold(tr("engine.local.schema_fold"), func() { ui.Text(sd) })
		validatedPathField(s, tr("engine.local.json_path_label"), "", s.browseError(browseInstallation.key, pathError(s.installationPath)), &s.installationPath, browseInstallation, nil)
		dialogActionsRow(func() { primaryActionButton(regL, regB).Disabled(regD).OnClick(regA) })
	})
	icF, pad := func() { decorIcon(remixicon.FileText, 15, c.FgSecondary) }, sy.Padding(in.ControlY)
	svcRev("engine-installations-list", len(s.settings.Settings.EngineInstallations) > 0, func() {
		sunkenColumn(in.ControlY, in.ControlY, g.Atomic, func() {
			staggerColumn("local-engines-installations-list", g.Atomic, func(items *design.StaggerList) {
				for i, p := range s.settings.Settings.EngineInstallations {
					rm := func() { s.removeInstallationWithUndo(p) }
					rowFn := svcDo(icF, func() { tt(ui.Text(p).Style(stA).TruncateMiddle().Selectable(), p, p, sz, false) }, func() { outlineIconButton(remixicon.Unlink, rmL).Style(uA).Disabled(s.busy).OnClick(rm) })
					items.Item("inst-"+p, svcDo(func() { svcDiv(i > 0) }, func() { fillRow(g.Tight, rowFn).Style(pad) }))
				}
			})
		}).Key("engine-installations-box").Style(sy.BorderWidth(1), sy.BorderColor(c.BorderSubtle))
	})
}
func (s *viewState) removeInstallationWithUndo(p string) {
	if s.service == nil {
		return
	}
	s.workAs("install-remove-"+p, func() (string, *core.ApiError) {
		_, err := s.service.RemoveEngineInstallation(p)
		k1, k2, k3, reg := l10n.TR("engine.local.toast.removed"), l10n.TR("engine.local.toast.undo"), l10n.TR("engine.local.toast.restored"), func() { s.changeInstallation("register", p) }
		toast := func() { s.enqueueActionToast("undo-remove-installation", k1, k2, k3, 6*time.Second, reg) }
		callIf(err == nil, func() { s.updateViewIfActive(toast) })
		return "", err
	})
}
func (s *viewState) changeInstallation(act, p string) {
	s.workAs(pick(act == "remove", "install-remove-"+p, "install-"+act), func() (string, *core.ApiError) {
		msg, e, reg, rm, rc := l10n.TR("engine.local.toast.updated"), core.Err("invalid_request"), l10n.TR("engine.local.toast.registered"), l10n.TR("engine.local.toast.removed"), l10n.TR("engine.local.toast.recheck_started")
		callIf(act == "register", func() { _, e = s.service.RegisterEngineInstallation(s.ctx, p); msg = reg })
		callIf(act == "remove", func() { _, e = s.service.RemoveEngineInstallation(p); msg = rm })
		callIf(act == "recheck", func() { s.service.InvalidateEngineChecks(); msg, e = rc, nil })
		return msg, e
	})
}
func engNormVer(v string) string {
	v, _, _ = strings.Cut(trim(v), "+")
	m := pep440CandRe.FindStringSubmatch(trim(v))
	return pick(m != nil, func() string { return m[1] + "-" + strings.ToLower(m[2]) + "." + m[3] }, func() string { return trim(v) })()
}
func engineSortLess(a, b svcEA) bool {
	if a.IsDefault != b.IsDefault {
		return a.IsDefault
	}
	va, vb := engNormVer(a.Version), engNormVer(b.Version)
	if c, ok := core.CompareEngineVersions(va, vb); ok && c != 0 {
		return c > 0
	}
	ba, pa, ha := strings.Cut(va, "-")
	if bb, pb, hb := strings.Cut(vb, "-"); ha && hb && ba == bb {
		for sa, sb, i := strings.Split(strings.ToLower(pa), "."), strings.Split(strings.ToLower(pb), "."), 0; i < len(sa) && i < len(sb); i++ {
			if sa[i] != sb[i] {
				na, ea := strconv.Atoi(sa[i])
				nb, eb := strconv.Atoi(sb[i])
				return pick(ea == nil && eb == nil, na > nb, pick(ea == nil || eb == nil, eb == nil, sa[i] > sb[i]))
			}
		}
	}
	a.Version, b.Version = va, vb
	return core.CompareEnginePreference(a, b, "", "") < 0
}
func orderEnginesWithinTracks(engines []core.EngineAsset) []core.EngineAsset {
	if len(engines) <= 1 {
		return slices.Clone(engines)
	}
	order, buckets, out := []string{}, map[string][]svcEA{}, make([]svcEA, 0, len(engines))
	for _, e := range engines {
		tk := engTrackKey(e)
		pushIf(&order, buckets[tk] == nil, tk)
		buckets[tk] = append(buckets[tk], e)
	}
	for _, tk := range order {
		sort.SliceStable(buckets[tk], func(i, j int) bool { return engineSortLess(buckets[tk][i], buckets[tk][j]) })
		out = append(out, buckets[tk]...)
	}
	return out
}
func (s *viewState) applyEngineUpdatesStatus(st core.EngineUpdatesStatus, _ bool) {
	s.engineUpdateStatus = st
	setIf(&s.engineUpdates, st.Updates != nil, st.Updates)
}
func (s *viewState) activeEngineUpdatesStatus() svcUS {
	if !s.remoteView() {
		return s.engineUpdateStatus
	}
	id := s.activeNode().Record.NodeID
	st, ok := s.nodes.engineUpdates[id]
	return pick(s.service != nil, func() svcUS { return s.service.NodeEngineUpdates(id) }, func() svcUS {
		return pick(ok, st, svcUS{State: core.EngineUpdateCheckIdle, Updates: map[string]core.EngineUpdateInfo{}})
	})()
}
func (s *viewState) activeEngineUpdateMap() map[string]core.EngineUpdateInfo {
	return pick(s.remoteView(), s.activeEngineUpdatesStatus().Updates, s.engineUpdates)
}
func (s *viewState) activeEngineUpdateTaskActive(eng core.EngineAsset, upd core.EngineUpdateInfo) bool {
	if !s.remoteView() {
		return slices.ContainsFunc(s.downloads, func(t core.DownloadTask) bool {
			return t.State == "downloading" && ((t.Kind == "engine_update" && t.OutName == eng.Name) || (t.Kind == "engine" && upd.DownloadURL != "" && t.SourceUrl == upd.DownloadURL) || (t.Kind == "polystrata" && upd.Family == "polystrata"))
		})
	}
	node, fam := s.activeNode(), trim(eng.Family)
	tgs, want := s.nodes.engineUpdateTargets[node.Record.NodeID], trim(upd.Family+" "+upd.LatestVersion)
	sameF := pick(upd.Action == core.EngineUpdateActionVenv && fam != "", countWhere(s.activeRegistry().Engines, func(o svcEA) bool { return strings.EqualFold(trim(o.Family), fam) }), 0)
	return slices.ContainsFunc(node.Downloads, func(dl core.RemoteDownloadTask) bool {
		owner, hasO := tgs[dl.TaskID]
		return !terminal(dl.State) && dl.Kind == "engine" && pick(hasO, owner == eng.Name, pick(upd.DownloadURL != "", strings.EqualFold(dl.SourceURL, upd.DownloadURL), (upd.Action != core.EngineUpdateActionVenv || sameF <= 1) && want != "" && strings.EqualFold(trim(dl.Title), want)))
	})
}
func (s *viewState) startRemoteEngineUpdateByName(node core.NodeSnapshot, en string) {
	if id := node.Record.NodeID; !node.Online || id == "" || trim(en) == "" {
		return
	} else if s.nodes.updateEngineFn == nil && s.service != nil {
		req, err := s.service.BuildNodeEngineUpdateRequest(id, en)
		svcIf(err != nil, func() { s.submissionFailed(err) }, func() { s.requestNodeDownloadWithTarget(node, req, en, nil) })
	} else if s.nodes.updateEngineFn != nil {
		s.runRemoteSnap("update-node-engine", "", false, func() (string, *core.ApiError, func()) {
			task, err := s.nodes.updateEngineFn(s.nodeContext(), id, en)
			return l10n.TRf("models.engine.toast.update_started", "name", en), err, svcFn(task.TaskID != "", func() { setNestedMap(&s.nodes.engineUpdateTargets, id, task.TaskID, en) })
		})
	}
}
func (s *viewState) updateActiveEngine(eng core.EngineAsset, upd core.EngineUpdateInfo) {
	if s.remoteView() {
		s.startRemoteEngineUpdateByName(s.activeNode(), eng.Name)
		return
	}
	fn := s.engineUpdateRunFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.UpdateEngine })
	callIf(fn != nil, func() {
		k := pick(upd.IsComponentRepairOnly(), "models.engine.toast.repair_started", "models.engine.toast.update_started")
		s.workDownload(func() (string, *core.ApiError) { _, err := fn(eng.Name); return l10n.TRf(k, "name", eng.Name), err })
	})
}
func (s *viewState) renderEngineUpdateCheckButton() {
	rem, node := s.remoteView(), s.activeNode()
	id, chk := node.Record.NodeID, pick(rem, s.nodes.engineUpdatesChecking[s.activeNodeID()] || s.activeEngineUpdatesStatus().State == core.EngineUpdateCheckChecking, s.engineUpdateStatus.State == core.EngineUpdateCheckChecking || s.actionBusy("check-engine-updates"))
	refreshIconButton(tr("models.engine.action.check_updates"), chk).Disabled(s.busy || chk || !s.activeNodeOnline()).OnClick(func() {
		locFn, remFn := s.engineUpdateCheckFn, s.nodes.checkEngineUpdatesFn
		callIf(locFn == nil && s.service != nil, func() { locFn = s.service.CheckEngineUpdates })
		callIf(remFn == nil && s.service != nil, func() { remFn = s.service.CheckNodeEngineUpdates })
		if (!rem && locFn == nil) || (rem && (!node.Online || id == "" || remFn == nil)) {
			return
		}
		callIf(rem, func() { setMap(&s.nodes.engineUpdatesChecking, id, true) })
		s.workAs(pick(rem, "check-node-engine-updates", "check-engine-updates"), func() (string, *core.ApiError) {
			st, err := pick(rem, func() (svcUS, *core.ApiError) { return remFn(s.nodeContext(), id) }, func() (svcUS, *core.ApiError) { return locFn(s.nodeContext()) })()
			s.updateView(func() {
				callIf(!rem && err == nil, func() { s.applyEngineUpdatesStatus(st, true) })
				callIf(rem, func() { delete(s.nodes.engineUpdatesChecking, id); setMap(&s.nodes.engineUpdates, id, st) })
			})
			return pick(st.UpdatableCount > 0, l10n.TRf("models.engine.toast.check_found", "count", st.UpdatableCount), l10n.TR("models.engine.toast.check_up_to_date")), err
		})
	})
}
func (s *viewState) openEngineWebUI(raw string) {
	u, ok := validLoopbackURL(raw)
	fail := func() { s.enqueueErrorToast(l10n.TR("engine.toast.webui_open_failed")) }
	callIf(ok, func() { ui.Current().OpenURLThen(u, func(err error) { callIf(err != nil, fail) }) })
}
func (s *viewState) copyEngineEndpoint(raw string) {
	u, ok := validLoopbackURL(raw)
	callIf(ok, func() { s.copyToClipboardKeys(u, "engine.toast.endpoint_copied", "engine.toast.endpoint_copy_failed") })
}
func (s *viewState) openEngineCardLog(lp string) { s.openEngineLogFile(lp) }
func sameCandidatePath(a, b string) bool {
	a, b = trim(a), trim(b)
	return a != "" && b != "" && filepath.Clean(core.CandidateFile(a)) == filepath.Clean(core.CandidateFile(b))
}
func (s *viewState) managedEngineCandidate() string {
	return pick(s.task.start.candidate != "", pick(s.candidateInvalid && sameCandidatePath(s.task.start.candidate, s.candidate), "", s.task.start.candidate), pick(s.candidateInvalid, "", s.candidate))
}
func (s *viewState) canStartManagedEngine() bool {
	st := s.engineState.State
	return (st == "" || st == "stopped" || st == "failed") && !s.busy && !s.newTaskPending && !s.queueActivity().active() && s.managedEngineCandidate() != ""
}
func orphanRecordRecoverable(st svcES) bool {
	return st.State == "orphaned" && st.Error != nil && (st.Error.Code == "engine_owner_invalid" || st.Error.Code == "service_identity_unreadable" || st.Error.Code == "engine_owner_remove_failed")
}
func (s *viewState) startManagedEngine() {
	if !s.canStartManagedEngine() {
		return
	}
	cand, tid := s.managedEngineCandidate(), "start-managed-engine"
	s.engineStartToastID = tid
	s.enqueueProgressToast(tid, l10n.TR("engine.toast.starting"))
	s.guideWorkAs("start-engine", func() (string, *core.ApiError) {
		st, e := s.service.StartEngine(cand)
		setIf(&s.engineStartToastID, e != nil || st.State == "running", "")
		callIf(e != nil, func() { s.failProgressToast(tid, l10n.TR("engine.toast.start_failed")) })
		callIf(e == nil && st.State == "running", func() { s.resolveProgressToast(tid, l10n.TR("common.engine_ready"), "", nil) })
		return "", e
	})
}
func (s *viewState) stopOrphanButton() {
	dis := s.busy || s.running() != nil
	run := func(disc bool) func() {
		w := func() (string, *core.ApiError) {
			st, e := pick(disc, s.service.DiscardOrphanRecord, s.service.StopOrphanEngine)()
			return l10n.TR(pick(disc, "engine.orphan.discarded", pick(st.State == "stopped", "engine.orphan.stopped_cleared", "engine.orphan.stop_requested"))), e
		}
		return func() { s.work(w) }
	}
	svcDestr(s, true, destructiveStopOrphan, "", "engine.orphan.stop", "engine.orphan.stop_confirm", "engine.orphan.stop_prompt", dis, run(false))
	dcO, dcF := destructiveOption{kind: destructiveDiscardOrphan, disabled: dis, label: tr("engine.orphan.discard"), confirmLabel: tr("engine.orphan.discard_confirm"), prompt: tr("engine.orphan.discard_prompt")}, run(true)
	svcRev("engine-orphan-discard", orphanRecordRecoverable(s.engineState), func() { s.destructiveDialog(dcO, dcF) })
}
func hasActionableEngineUpdate(m map[string]core.EngineUpdateInfo, n string) bool {
	u, ok := m[n]
	return ok && u.HasUpdate && !u.LatestInstalled && (u.IsComponentRepairOnly() || trim(u.LatestVersion) != "")
}
func (s *viewState) engGroupInstalled(st enginesTabState) []engineFamilyGroup {
	ordered := slices.Clone(st.reg.Engines)
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		fa, fb, pa, pb := core.EngineFamilyKey(a.Family, a.Name), core.EngineFamilyKey(b.Family, b.Name), core.IsPrismLlamaEngine(a.Name, a.Version, a.Distribution), core.IsPrismLlamaEngine(b.Name, b.Version, b.Distribution)
		ta, tb := cmp.Or(lowerTrim(a.Family), lowerTrim(a.Name))+pick(pa, ":prism", "")+pick(trim(a.Backend) != "", ":"+lowerTrim(a.Backend), ""), cmp.Or(lowerTrim(b.Family), lowerTrim(b.Name))+pick(pb, ":prism", "")+pick(trim(b.Backend) != "", ":"+lowerTrim(b.Backend), "")
		return pick(fa != fb, fa < fb, pick(pa != pb, !pa, pick(ta != tb, ta < tb, engineSortLess(a, b))))
	})
	byFam, updMap, stByName, plat := map[string][]svcEA{}, s.activeEngineUpdateMap(), map[string]string{}, pick(st.isRemote, nodeTargetPlatform(st.node), s.downloadsHostPlatform())
	for _, e := range ordered {
		fid := core.EngineFamilyKey(e.Family, e.Name)
		byFam[fid] = append(byFam[fid], e)
		callIf(!st.isRemote, func() { stByName[e.Name] = s.eligibility(e.Name).State })
	}
	groups := make([]engineFamilyGroup, 0, len(byFam))
	for fid, list := range byFam {
		defs, cov, vCnt, dupV, updT, unavail, vars := map[string]bool{}, map[string]bool{}, map[string]int{}, map[string]bool{}, map[string]bool{}, 0, []string(nil)
		for _, onlyD := range [2]bool{true, false} {
			for _, e := range list {
				tk := engTrackKey(e)
				callIf((onlyD && e.IsDefault) || (!onlyD && !cov[tk]), func() { defs[e.Name], cov[tk] = true, true })
			}
		}
		prim, _ := findFirstMatch(list, func(e svcEA) bool { return engTrackKey(e) == fid && defs[e.Name] }, func(e svcEA) bool { return defs[e.Name] }, func(svcEA) bool { return true })
		for _, e := range list {
			v, ver, u := core.EngineVariantLabel(e), core.EngineDisplayVersion(e), updMap[e.Name]
			uk := pick(u.Action == core.EngineUpdateActionVenv, "venv:"+e.Name, engTrackKey(e)+":"+trim(u.LatestVersion))
			pushIf(&vars, v != "" && !slices.Contains(vars, v), v)
			vCnt[ver]++
			callIf(vCnt[ver] > 1, func() { dupV[ver] = true })
			callIf(hasActionableEngineUpdate(updMap, e.Name), func() { updT[uk] = true })
			callIf(!st.isRemote && stByName[e.Name] == core.EngineCheckIneligible, func() { unavail++ })
		}
		sort.Strings(vars)
		fam, fOK := s.engineCatalogRegistry().FamilyByID(fid)
		groups = append(groups, engineFamilyGroup{fid, engineFamilyTitle(fid, list[0].Name), pick(fOK && !fam.ExternalApp && len(fam.ReleasesForPlatform(plat, false)) > 0, fam.ID, ""), prim, list, vars, len(updT), unavail, pick(!st.isRemote && len(list) > 1, len(core.CleanupCandidateEngines(fid, list, stByName)), 0), hasActionableEngineUpdate(updMap, prim.Name), defs, dupV})
	}
	slices.SortStableFunc(groups, func(a, b engineFamilyGroup) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title)), cmp.Compare(a.FamilyID, b.FamilyID))
	})
	return groups
}
func (s *viewState) openEngineInstallDrawer(fid string, rem bool) {
	if fid == "" {
		return
	} else if rem {
		s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath, s.nodes.remoteEngineDetails = true, "", fid
	} else {
		st := s.ensureDownloadsUI()
		st.engineDrawerFamilyID, st.engineDrawerOpen = fid, true
	}
}
func (s *viewState) setDefaultEngineAction(eng core.EngineAsset) {
	fn := pick(s.setDefaultEngineFn != nil, s.setDefaultEngineFn, pick(s.service != nil, func(n string) (core.SettingsResponse, *core.ApiError) { return s.service.SetDefaultEngine(n) }, nil))
	if s.busy || eng.Name == "" || fn == nil {
		return
	}
	tk := engTrackKey(eng)
	upd := func() { c, ok := s.findEngineAsset(s.engine); setIf(&s.engine, ok && engTrackKey(c) == tk, eng.Name) }
	s.work(func() (string, *core.ApiError) {
		_, err := fn(eng.Name)
		callIf(err == nil, func() { s.updateView(upd) })
		return pick(err != nil, "", l10n.TRf("models.engine.toast.default_updated", "name", eng.Name)), err
	})
}
func (s *viewState) engCleanupConfirm(p *pendingEngineCleanup, fid, fName string) {
	p.seq++
	if s.service == nil {
		return
	}
	seq, orig, svc := p.seq, s.selected, s.service
	fin := func(plan core.OldEngineCleanupPlan, err *core.ApiError, pg string) {
		*p = pendingEngineCleanup{seq: seq}
		callIf(err != nil, pick(pg != "", func() { s.submissionFailedOnPage(pg, err) }, func() { s.submissionFailed(err) }))
		callIf(err == nil && len(plan.Items) == 0, func() { s.enqueueStatusToast(l10n.TR("models.engine.cleanup.empty")) })
		setIf(p, err == nil && len(plan.Items) > 0, pendingEngineCleanup{seq, true, false, fid, fName, plan})
	}
	if s.isHeadlessNodeView() {
		pl, err := svc.InspectOldEngineCleanup(fid)
		fin(pl, err, "")
		return
	}
	*p = pendingEngineCleanup{seq: seq, inspecting: true, familyID: fid, familyName: fName}
	go func() {
		pl, err := svc.InspectOldEngineCleanup(fid)
		s.runOnUI(func() { callIf(p.seq == seq && p.inspecting, func() { p.inspecting = false; fin(pl, err, orig) }) })
	}()
}
func (s *viewState) engineCleanupDialog(p *pendingEngineCleanup) {
	reset := func() { *p = pendingEngineCleanup{seq: p.seq} }
	callIf(!p.open && !p.inspecting, reset)
	sz, title, its := pick(p.plan.HasSizedItems, l10n.TRf("models.delete.clause.size", "size", compactAssetBytes(p.plan.TotalBytes)), ""), tr("models.engine.cleanup.dialog_title"), p.plan.Items
	ls := mapTo(its, func(it core.OldEngineCleanupItem) string {
		return "• " + it.Name + pick(it.ReclaimableBytes != nil, " ("+compactAssetBytes(derefOr(it.ReclaimableBytes))+")", "")
	})
	msg := l10n.TRf("models.engine.cleanup.message", "family", p.familyName, "count", len(its), "sizeClause", sz, "items", strings.Join(ls, "\n"))
	run := func() (string, *core.ApiError) {
		d, e := s.service.CleanupOldEngines(its)
		return l10n.TRf("models.engine.cleanup.toast_done", "count", d), e
	}
	confirmAlertDialog(&p.open, title, title, msg, tr("models.engine.cleanup.confirm_button"), "", true, s.act(func() { reset(); callIf(s.service != nil && len(its) > 0, func() { s.work(run) }) }), s.act(reset))
}
func (s *viewState) engSubParts(e svcEA, rem, isDef, disamb bool, extra ...string) []string {
	ps, ex := nonEmptyStrings(core.EngineDisplayVersion(e), core.EngineVariantLabel(e), trim(core.ComputeBackendLabel(s.engineComputeBackend(e))), pick(isDef, l10n.TR("models.engine.badge.default"), ""), l10n.TR(pick(e.Managed, "models.engine.badge.managed", "common.badge.linked"))), keepWhere(mapTo(extra, trim), func(v string) bool { return v != "" })
	if rem {
		return append(appendNonEmpty(ps, trim(e.Path)), ex...)
	}
	el := s.eligibility(e.Name)
	det := pick(el.State == core.EngineCheckEligible, "", pick(el.State == core.EngineCheckChecking, l10n.TR("engine.detail.checking"), pick(el.State == core.EngineCheckIneligible, pick(el.Release != "", l10n.TRf("engine.detail.ineligible_release", "reason", human(el.Reason), "release", el.Release), l10n.TRf("common.unavailable_reason", "reason", human(el.Reason))), pick(!s.checks.Supported, l10n.TR("engine.detail.unverified_cli_old"), joinParts(appendNonEmpty([]string{pick(el.Reason != "", l10n.TRf("engine.detail.unverified_reason", "reason", human(el.Reason)), l10n.TR("engine.badge.unknown"))}, el.Detail))))))
	cp := appendNonEmpty(append(nonEmptyStrings(trim(e.Source), pick(disamb, core.EngineDisambiguatorLabel(e), "")), ex...), det)
	return appendNonEmpty(ps, pick(len(cp) == 0 && e.Family != "", e.Family, joinParts(cp)))
}
func (s *viewState) engOverflowItems(st enginesTabState, g engineFamilyGroup, e svcEA, incInst, incDef, hdrOnly bool) (items []moreMenuItem) {
	add := func(on bool, l string, ic func() *ui.SVG, dis, dng, div bool, f func()) {
		pushIf(&items, on, moreMenuItem{Label: l, Icon: ic, Danger: dng, Disabled: dis, DividerBefore: div && len(items) > 0, OnClick: f})
	}
	hp, nid := core.EngineFamilyHomepageURL(e.Family, e.Name, e.Version, e.Distribution), st.node.Record.NodeID
	add(incInst && g.CatalogFamilyID != "", tr("models.engine.action.install_other_version"), remixicon.Plus, s.busy || (st.isRemote && !st.node.Online), false, false, func() { s.openEngineInstallDrawer(g.CatalogFamilyID, st.isRemote) })
	add(!hdrOnly && incDef && !st.isRemote && s.eligibility(e.Name).State != core.EngineCheckIneligible, tr("models.engine.action.set_default"), remixicon.Star, s.busy, false, false, func() { s.setDefaultEngineAction(e) })
	add(hp != "", trf("models.engine.action.homepage_label", "name", e.Name), remixicon.Globe, false, false, false, func() { s.openDownloadURL(e.Name, hp) })
	callIf(!hdrOnly, func() {
		delT := assetDeleteTarget{kind: "engine", name: e.Name, path: e.Path, family: e.Family}
		add(!st.isRemote && e.Path != "", tr("models.card.open_dir_action"), remixicon.FolderOpen, s.busy, false, false, func() { s.revealAsset("engine", e.Name) })
		add(!st.isRemote && e.Kind == "local_installation" && !e.Managed, trf("models.action.unlink_engine_label", "name", e.Name), remixicon.Unlink, s.busy, false, true, func() { s.removeInstallationWithUndo(e.Path) })
		add(e.Deletable && st.isRemote, tr("nodes.lib.delete_remote_asset"), remixicon.Trash, !st.node.Online || s.busy, true, true, func() { s.openRemoteDeleteConfirm(st.pending, nid, "engine", e.Name, e.Path, e.DeletePath, nil) })
		add(e.Deletable && !st.isRemote, trf("models.action.delete_label", "name", e.Name), remixicon.Trash, s.busy || st.pending.inspecting, true, true, func() { s.openDeleteConfirm(st.pending, delT) })
	})
	return
}
func (s *viewState) renderInstalledEngineGroupsList(st enginesTabState) {
	t := design.TokensOf()
	g, in, c, ty, groups, nid, eW, bOpt, mPre, stI, bs, md, bt := t.Space.Rel, t.Space.Inset, t.Color, t.Type, s.engGroupInstalled(st), st.node.Record.NodeID, sy.MinWidth(engineEligibilityBadgeMinWidth()), badgeOptions{Style: badgeDot, Size: design.SizeSM}, tr("common.more")+" · ", remixicon.Star, design.ButtonSecondary, design.SizeMD, buttonIconTrailing
	rSub := func(ps []string) {
		txt := joinParts(ps)
		callIf(txt != "", func() { truncTextMiddle(txt, ty.Caption, 400, c.FgSecondary, true).Style(svcWFill) })
	}
	rRow := func(k string, grp engineFamilyGroup, sub bool, det, acts func()) {
		row := ui.Row().Key(k).Style(svcFill0, sy.Align(sy.Center), sy.Gap(g.Group), sy.Padding(pick(sub, in.NestedY, in.NestedX), pick(sub, float32(0), t.Card.PaddingX)))
		stk := compactForWidth(containerWidth(row, 0), 690)
		callIf(stk, func() { row.Style(sy.Direction(sy.Vertical), sy.Align(sy.Stretch), sy.Gap(g.Tight)) })
		lA, rA, lFn := []sy.Attr{svcMin0, sy.Align(sy.Center), sy.Gap(g.Group), svcAttr(!stk, svcG1)}, []sy.Attr{svcNoShr, sy.Justify(sy.End), svcAttr(stk, sy.Of(sy.Wrap(true), svcMax100))}, svcDo(svcFn(!sub, func() { engineIconBox(grp.Title+" "+grp.FamilyID, engineRowIconSize, t.Radius.Control) }), func() { vGrow(g.Atomic, det).Style(sizeHeightTransition()) })
		row.Children(svcDo(func() { ui.Row().Style(lA...).Children(lFn) }, func() { svcTipRow(g.Tight, acts, rA...) }))
	}
	rBadges := func(e svcEA, wUpd bool) {
		callIf(!st.isRemote, func() { l, k := s.engineBadgeState(e); inlineBadge(l, k, bOpt).Style(eW) })
		callIf(wUpd, func() { s.renderEngineUpdateBadge(e) })
	}
	hasUpd := func(e svcEA) bool { return hasActionableEngineUpdate(s.activeEngineUpdateMap(), e.Name) }
	rLeaf := func(grp engineFamilyGroup, e svcEA, sub bool) {
		isDef, dv := grp.DefaultNames[e.Name], core.EngineDisplayVersion(e)
		title, key, sp := pick(sub, cmp.Or(dv, core.EngineDisambiguatorLabel(e), tr("models.engine.version_unknown")), grp.Title), pick(st.isRemote, pick(sub, "remote-sub-eng-", "remote-inst-eng-")+e.Path, pick(sub, "local-sub-eng-", "local-inst-eng-")+e.Name), s.engSubParts(e, st.isRemote, sub && isDef, sub && grp.DuplicateVer[dv])
		callIf(sub && len(sp) > 0 && dv != "" && sp[0] == dv, func() { sp = sp[1:] })
		upd, canD, sdL, sdA, sdF, subN := hasUpd(e), sub && !st.isRemote && !isDef && s.eligibility(e.Name).State != core.EngineCheckIneligible, tr("models.engine.action.set_default"), trf("models.engine.action.set_default_label", "name", e.Name), func() { s.setDefaultEngineAction(e) }, pick(sub, e.Name, "")
		mOpt := moreMenuOptions{ID: pick(sub, "eng-sub-", "eng-single-") + key, Tooltip: mPre + e.Name, Items: s.engOverflowItems(st, grp, e, !sub, canD && upd, false)}
		titFn := func() {
			el := truncTextMiddle(title, ty.Body, pick(sub, 600, 700), c.FgPrimary, sub).Style(svcMax100)
			callIf(sub && trim(e.Version) != "" && trim(e.Version) != title, func() { design.TooltipVisual(el, trim(e.Version)) })
		}
		acts := svcDo(svcFn(upd, func() { s.renderEngineUpdateAction(e) }), svcFn(!upd && canD, func() { outlineIconButton(stI, sdL).Label(sdA).Disabled(s.busy).OnClick(sdF) }), func() { s.renderSupportedModelsButton(grp, subN) }, func() { moreMenuButton(mOpt) })
		rRow(key, grp, sub, svcDo(func() { hWrapCenter(g.Tight, svcDo(titFn, func() { rBadges(e, true) })).Style(svcMin0) }, func() { rSub(sp) }), acts)
	}
	design.ApplyMaterial(ui.Column().Style(svcFill0, sy.Padding(in.ControlY, 0), sy.Gap(0)), design.MaterialCard).Children(func() {
		staggerColumn("library-installed-engines-list", 0, func(items *design.StaggerList) {
			cS, pN, qd, icT := sy.AlignSelf(sy.Center), sy.Padding(in.NestedY, 0), labeledActionQuietDanger, remixicon.Trash
			for i, grp := range groups {
				items.Item("inst-eng-grp-"+pick(st.isRemote, "remote-"+nid+"-"+grp.FamilyID, "local-"+grp.FamilyID), func() {
					svcDiv(i > 0)
					if len(grp.Engines) == 1 {
						rLeaf(grp, grp.Engines[0], false)
						return
					}
					exp, prim, cs, ver, vars := st.expandedGroups[grp.FamilyID], grp.Primary, strconv.Itoa(len(grp.Engines)), core.EngineDisplayVersion(grp.Primary), strings.Join(grp.Variants, " / ")
					subP := pick(exp, nonEmptyStrings(pick(ver != "", trf("models.engine.expanded_summary", "count", cs, "version", ver), trf("models.engine.expanded_summary_plain", "count", cs)), vars), s.engSubParts(prim, st.isRemote, false, grp.DuplicateVer[ver], nonEmptyStrings(pick(vars != "", trf("models.engine.summary.with_variant", "variants", vars), ""), pick(!st.isRemote && grp.CleanableCount > 0, trf("models.engine.cleanup.subtitle_hint", "count", grp.CleanableCount), ""))...))
					updS, uv, unavS, unavOn := trf("models.engine.summary.updates_available", "count", grp.UpdateCount), trf("models.engine.update_available_more", "version", displayEngineUpdateVersion(prim, s.activeEngineUpdateMap()[prim.Name].LatestVersion), "more", strconv.Itoa(grp.UpdateCount-1)), trf("models.engine.summary.unavailable_count", "count", grp.UnavailableCount), !grp.HasPrimaryUpdate && grp.UpdateCount == 0 && !st.isRemote && grp.UnavailableCount > 0 && s.eligibility(prim.Name).State != core.EngineCheckIneligible
					vIc, vLbl, vAria, onExp, mOpt := pick(exp, remixicon.ChevronUp, remixicon.ChevronDown), trf("models.engine.versions_count", "count", cs), trf(pick(exp, "models.engine.collapse_versions_label", "models.engine.expand_versions_label"), "name", grp.Title, "count", cs), s.act(func() { st.expandedGroups[grp.FamilyID] = !exp }), moreMenuOptions{ID: "eng-grp-more-" + grp.FamilyID, Tooltip: mPre + grp.Title, Items: s.engOverflowItems(st, grp, prim, true, false, true)}
					hdrB := svcDo(func() { truncTextMiddle(grp.Title, ty.Body, 700, c.FgPrimary, false).Style(svcMax100) }, svcFn(!exp, svcDo(func() { rBadges(prim, false) }, svcFn(grp.HasPrimaryUpdate && grp.UpdateCount > 1, func() { design.TooltipVisual(smBadge(uv, svcSI, badgeSoft), updS) }), svcFn(grp.HasPrimaryUpdate && grp.UpdateCount <= 1, func() { s.renderEngineUpdateBadge(prim) }), func() { svcBadge(!grp.HasPrimaryUpdate && grp.UpdateCount > 0, updS, svcSI, badgeSoft) }, func() { svcBadge(unavOn, unavS, svcSD, badgeSoft) })))
					vBtn := func() { sizedIconLabelButton(bs, md, bt, vIc, vLbl).Style(cS).Label(vAria).OnClick(onExp) }
					hActs := svcDo(svcFn(!exp && hasUpd(prim), func() { s.renderEngineUpdateAction(prim) }), vBtn, func() { s.renderSupportedModelsButton(grp, "") }, func() { moreMenuButton(mOpt) })
					svcCol("eng-grp-col-"+grp.FamilyID, 0, func() {
						rRow("eng-grp-hdr-"+grp.FamilyID, grp, false, svcDo(func() { hWrapCenter(g.Tight, hdrB).Style(svcMin0) }, func() { rSub(subP) }), hActs)
						collapseReveal("eng-grp-versions-"+pick(st.isRemote, nid+"-", "local-")+grp.FamilyID, exp, 0, func() {
							cardDivider()
							svcCol("", 0, func() {
								ccs, cDis := strconv.Itoa(grp.CleanableCount), s.busy || st.cleanupPending.inspecting
								cSum, cBtn, cAria, cA := trf("models.engine.cleanup.bar_summary", "count", grp.CleanableCount), trf("models.engine.action.cleanup_old", "count", ccs), trf("models.engine.action.cleanup_old_label", "name", grp.Title, "count", ccs), s.act(func() { s.engCleanupConfirm(st.cleanupPending, grp.FamilyID, grp.Title) })
								mkC := func() { tactileLabeledButton(qd, icT, cBtn).Style(cS).Label(cAria).Disabled(cDis).OnClick(cA) }
								collapseReveal("eng-grp-cleanup-"+grp.FamilyID, !st.isRemote && grp.CleanableCount > 0, 0, svcDo(func() { svcH(g.Tight, func() { secondaryCaption(cSum).Style(svcGrow0) }, mkC).Style(pN) }, func() { cardDivider() }))
								for si, e := range grp.Engines {
									ui.Column().Key("eng-sub-item-"+pick(st.isRemote, e.Path, e.Name)).Style(svcWFill, sy.Gap(0), siblingPositionTransition()).Children(func() { svcDiv(si > 0); rLeaf(grp, e, true) })
								}
							}, sy.Background(c.Sunken), sy.PaddingStart(t.Card.PaddingX+engineRowIconSize+g.Group), sy.PaddingEnd(t.Card.PaddingX), sy.PaddingY(in.ControlY), sizeHeightTransition())
						})
					})
				})
			}
		})
	})
}
func engPillMinW() float32 {
	t, loc := design.TokensOf(), design.ContextLocale()
	mw := svcMaxSampleW(0, t.Type.Caption, 700, false, stateLabelFor(loc, "stopped"), stateLabelFor(loc, "starting"), stateLabelFor(loc, "running"), stateLabelFor(loc, "stopping"), stateLabelFor(loc, "failed"), stateLabelFor(loc, "orphaned"), tr("common.start"), tr("common.stop"), tr("common.retry"))
	return max(float32(86), float32(math.Ceil(float64(mw+12+t.Space.Rel.Atomic+t.Space.Inset.ControlX+t.Space.Inset.ControlCompact+4))))
}
func engHeaderActBtn(o engineHeaderActionOptions) ui.Element {
	return design.WithDisabledTooltip(o.tooltip, func() ui.Element {
		t, cur, sc := design.TokensOf(), ui.Current(), design.StateScale(o.kind)
		g, in, c, ty, at, hs, ps := t.Space.Rel, t.Space.Inset, t.Color, t.Type, tr(pick(o.action == "stop", "common.stop", pick(o.kind == svcSD, "common.retry", "common.start"))), ui.NewSignal(false), ui.NewSignal(false)
		b := ui.ButtonBase().Group().Style(sy.MinWidth(engPillMinW()), sy.MinHeight(t.Control.SM), sy.Padding(0, in.ControlX, 0, in.ControlCompact), sy.Radius(t.Radius.Full)).Label(o.actionLabel).Disabled(o.disabled)
		callIf(!o.disabled, func() { b.OnHover(hs.Set); b.OnPress(ps.Set) })
		spin, fg, icFg, hFg := pick(o.action == "start", delayedVisible(b, "engine-start-spinner", o.busy), o.busy), sy.Color{}, sy.Color{}, sy.Color{}
		if o.disabled {
			hc, stStop := cur.Preferences().HighContrast, o.action == "stop" && !cur.Preferences().HighContrast
			fg, icFg, hFg = pick(stStop, sc.Fg.Alpha(.58), c.FgDisabled), pick(stStop, sc.Solid.Alpha(.55), c.FgDisabled), pick(stStop, sc.Fg.Alpha(.58), c.FgDisabled)
			b.Style(sy.Background(pick(stStop, sc.SubtleBg, c.Sunken)), sy.TextColor(fg), svcAttr(stStop || !hc, sy.Of(sy.BorderWidth(1), sy.BorderColor(pick(stStop, sc.Solid.Alpha(.16), c.BorderSubtle)))))
			callIf(!stStop && hc, func() { design.ApplyBorderOverlay(b, 1.5, c.BorderSubtle, t.Radius.Full) })
		} else {
			dark, bp := cur.Theme().Dark, design.PaletteFor(cur.Theme().Dark).Buttons
			sTok := func(k design.StateKind) design.TactileVariantTokens {
				rest := pick(k == svcSD, firstColor(bp.DangerSolid, c.Danger.Solid), pick(k == svcSA, c.Active.Solid, firstColor(bp.EngineRunning, c.Success.Solid)))
				return design.TactileSolidVariantTokens(rest, pick(k == svcSD, firstColor(bp.DangerSolidHover, rest), pick(k == svcSA, rest.Mix(c.FgPrimary, .08), rest)), pick(k == svcSD, firstColor(bp.DangerSolidPressed, rest), pick(k == svcSA, rest.Mix(sy.RGB(0, 0, 0), .12), firstColor(bp.EngineRunningPressed, rest.Mix(sy.RGB(0, 0, 0), .14)))), solidContrastFg(rest), dark)
			}
			hTok, vt := sTok(pick(o.action == "stop", svcSD, svcSS)), pick(o.action == "stop", sTok(o.kind), pick(o.kind == svcSD, design.TactileLightTintedTokens(sc.SubtleBg, sc.SubtleBg, sc.SubtleBg, sc.Border, sc.Border, sc.Border, sc.Fg, dark), design.TactileSecondaryTokens(dark)))
			vt.Hover, vt.Pressed = hTok.Hover, hTok.Pressed
			fg, _, _, _ = applyTactileButtonMaterial(b, vt, design.TactileButtonMetricsFor(design.SizeMD))
			b.Style(sy.Radius(t.Radius.Full), sy.FocusVisible(sy.Background(vt.Hover.FaceFrom), sy.TextColor(vt.Hover.Label)))
			icFg, hFg = pick(o.action != "stop" && o.kind != svcSD, c.Success.Fg, fg), vt.Hover.Label
		}
		hp, sz, rad := svcAttr(!o.disabled, sy.Of(hoverPressFg(hFg)...)), pick(o.disabled, float32(6), float32(8)), pick(o.disabled, t.Radius.Full, float32(2))
		bg, spL, plS := svcAttr(!o.disabled, sy.Of(sy.GroupHover(sy.Background(hFg)), sy.GroupPressed(sy.Background(hFg)))), trf("engine.action.in_progress", "action", o.actionLabel), sy.Of(sy.Width(11), sy.Height(11), sy.TextColor(icFg), hp)
		ico := pick(spin, func() { design.DotLoader(dots.PatternSpinner, 12, icFg, spL) }, pick(o.action == "stop", func() { svcBox("", nil, sy.Width(sz), sy.Height(sz), sy.Radius(rad), sy.Background(icFg), bg) }, func() { design.Icon(remixicon.Play).Style(plS) }))
		hov, tA := func() bool { return hs.Get() || ps.Get() || b.FocusVisible() }, sy.Of(sy.FontWeight(sy.Bold), sy.FontSize(ty.Caption), sy.TextColor(fg), svc1L, hp)
		txt := func() string { return pick(!o.disabled && hov(), at, o.statusText) }
		inFn := svcDo(func() { centerBox(12, 12, ico) }, func() { ui.Text(txt).Style(tA) })
		b.Children(func() { hCenter(g.Atomic, inFn).Style(sy.Justify(sy.Center)) })
		return b
	})
}
func (s *viewState) engineStatusPanel(runActive bool, close func()) {
	t, st := design.TokensOf(), s.engineState
	g, in, c, ty, isAct := t.Space.Rel, t.Space.Inset, t.Color, t.Type, engineLocked(st.State)
	fam, adp, execN, modR, ctxSz, candR, isIdle := st.Family, st.Adapter, displayName(st.Executable), st.Model, st.ContextSize, st.Candidate, !isAct && st.State != "orphaned"
	if isIdle {
		pend := s.managedEngineCandidate()
		candR = cmp.Or(candR, pend)
		if stp := s.startup; (stp.Family != "" || stp.Adapter != "" || stp.Path != "" || stp.ModelPath != "" || stp.ContextSize > 0) && (s.candidate == "" || pend == "" || s.candidate == pend) {
			fam, adp, modR, execN, ctxSz = cmp.Or(fam, stp.Family), cmp.Or(adp, stp.Adapter), cmp.Or(modR, stp.ModelPath), cmp.Or(execN, displayName(stp.Path)), pick(ctxSz <= 0, stp.ContextSize, ctxSz)
		}
		fam, modR = cmp.Or(fam, derefOr(s.selectedEngineAsset()).Family), cmp.Or(modR, s.model)
	}
	ft, cs := engineFamilyTitle(fam, adp), formatContextTokens(ctxSz)
	ep, items := nonEmptyStrings(ft, pick(execN != "" && execN != ft, execN, "")), []factGridItem(nil)
	pushIf(&ep, len(ep) == 0 && isIdle && s.engine != "", s.engine)
	addF := func(on bool, l, v string, m bool) { pushIf(&items, on, factGridItem{Label: l, Value: v, Monospace: m}) }
	addF(len(ep) > 0, l10n.TR("common.engine"), strings.Join(ep, " · "), false)
	addF(displayName(modR) != "", l10n.TR("common.model"), displayName(modR), false)
	addF(cs != "" || st.Pid > 0, pick(cs != "" && st.Pid > 0, l10n.TR("common.params"), pick(cs != "", l10n.TR("common.context"), l10n.TR("engine.info.process"))), pick(cs != "" && st.Pid > 0, l10n.TRf("engine.info.context_pid", "context", cs, "pid", svcFmt("%d", st.Pid)), pick(cs != "", cs, svcFmt("PID %d", st.Pid))), true)
	addF(st.Origin == core.EngineOriginStandalone || candR != "", pick(st.Origin == core.EngineOriginStandalone, l10n.TR("common.source"), l10n.TR("engine.info.config")), pick(st.Origin == core.EngineOriginStandalone, engineOriginLabel(st.Origin), displayName(candR)), false)
	lbl := cmp.Or(st.State, "stopped")
	kind, sTxt, hc, act, onClick := engineStateKind(lbl), stateLabel(lbl), currentPreferences().HighContrast, (*engineHeaderActionOptions)(nil), (func())(nil)
	sc, stopOpt, sd := design.StateScale(kind), destructiveOption{kind: destructiveStopEngine, id: "header"}, !pick(isAct, s.stopEnabled(true, runActive), s.canStartManagedEngine())
	if isAct {
		act, onClick = &engineHeaderActionOptions{sTxt, tr("shell.header.stop_engine.label"), "stop", tr(pick(!sd, "engine.tooltip.click_stop", pick(runActive, "engine.tooltip.stop_busy_run", "engine.tooltip.stopping"))), kind, st.State == "stopping", sd}, s.act(func() { s.pendingDestructive = s.destructiveRequestFor(stopOpt); close() })
	} else if st.State != "orphaned" && st.Origin == core.EngineOriginStandalone {
		tg, ok := s.headerStandaloneModel()
		rt, blk, pr := st.State == "failed", s.standaloneStartBlockReason(), ok && s.standalone.isPreparing(tg.Name)
		act, onClick = &engineHeaderActionOptions{sTxt, tr(pick(rt, "common.retry", "engine.action.start")), "start", cmp.Or(blk, tr("engine.tooltip.click_start")), kind, pr, blk != "" || s.serveProbing || s.busy || pr}, s.act(func() { s.openStandaloneFromHeader(rt); close() })
	} else if st.State != "orphaned" {
		act, onClick = &engineHeaderActionOptions{sTxt, tr("engine.action.start"), "start", tr(pick(s.managedEngineCandidate() == "", "engine.tooltip.need_candidate", pick(sd, "engine.tooltip.cannot_start", "engine.tooltip.click_start"))), kind, s.actionBusy("start-engine"), sd}, s.act(s.startManagedEngine)
	}
	olL, olF, hdrT := tr("common.action.open_log"), func() { s.openEngineCardLog(st.LogPath) }, tr("engine.card.title")
	logBtn := func() { outlineIconButton(remixicon.FileText, olL).OnClick(olF) }
	ui.Column().Key("engine-status-panel").Style(svcWFill, sy.Gap(g.Group), sizeHeightTransition()).Children(func() {
		pS, pC, icS := []sy.Attr{sy.MinWidth(engPillMinW()), sy.MinHeight(t.Control.SM), sy.Justify(sy.Center), sy.Padding(0, in.ControlCompact), sy.Radius(t.Radius.Full), sy.Background(sc.SubtleBg), sy.BorderWidth(1), sy.BorderColor(pick(hc, sc.Border, sc.Solid.Alpha(.18)))}, svcDo(func() { statusDot(6, kind) }, func() { svcTxt(sTxt, ty.Caption, sc.Fg, svc1L) }), []sy.Attr{sy.Radius(t.Radius.Control), sy.Background(sc.SubtleBg), sy.BorderWidth(1), sy.BorderColor(pick(hc, sc.Border, sc.Solid.Alpha(.16)))}
		actF, pillF := func() { btn := engHeaderActBtn(*act); callIf(onClick != nil, func() { btn.OnClick(onClick) }) }, func() { hCenter(g.Atomic, pC).Style(pS...).Label(sTxt) }
		hCenter(g.Tight, svcDo(func() { centerBox(30, 30, func() { decorIcon(remixicon.Server, 15, sc.Fg) }).Style(icS...) }, func() { heading(hdrT, 3).Style(svcGrow0) }, func() { svcIf(act != nil, actF, pillF) })).Key("engine-card-header").Style(svcWFill, siblingPositionTransition())
		svcRev("engine-status-kv", len(items) > 0, func() {
			k, fg := design.MotionAccordion, func() { factGrid(items, factGridOptions{MaxCols: 2, MinColWidth: 132}) }
			well := cardInsetWell(ui.Column().Key("engine-status-kv-box").Style(svcFill0, sy.Padding(in.NestedX, in.Surface), svcAttr(design.MotionAnimated(), ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: max(k.Dur(k.Tokens().Duration), time.Millisecond), Ease: design.MotionEaseOut}, Height: true, Position: true}))))
			well.Children(func() { withContainerWidthHint(max(float32(160), containerWidth(well, 0)-in.Surface*2), fg) })
		})
		svcRev("engine-status-endpoint", st.Endpoint != "", func() {
			vURL, hasL := validLoopbackURL(st.Endpoint)
			uiURL, canO, disR := webUIInfoForURL(st, vURL, hasL)
			rmh, cpL, cpA := max(t.Control.SM, max(captionLineHeight(), shellLabelLineHeight()+g.Atomic)+in.NestedY), tr("engine.action.copy_endpoint"), func() { s.copyEngineEndpoint(vURL) }
			epPad, openL, pA, ep, plG := sy.Of(svcGrow0, sy.MinHeight(rmh), sy.Align(sy.Center), sy.Padding(in.ControlY, in.NestedY)), tr("common.action.open_web_ui"), []sy.Attr{sy.Padding(in.MicroY, in.MicroX), sy.Radius(t.Radius.XS), sy.Background(c.Info.SubtleBg), collapseTransition()}, loopbackEndpoint(st.Endpoint), sy.Gap(g.Tight)
			pIn, plTip := svcDo(func() { svcTxt(openL, ty.ShellLabel, c.Info.Fg, sy.FontWeight(sy.Bold), svc1L) }, func() { decorIcon(remixicon.ArrowUpRight, 12, c.Info.Fg) }), ep+pick(disR != "", "\n"+disR, "")
			rIn := svcDo(func() { decorIcon(remixicon.Globe, 14, c.Info.Fg) }, func() { svcTxt(uiURL, ty.Caption, c.Info.Fg, svcTNum, svcGrow0, svc1L).TruncateMiddle() }, func() { hShrink(g.Atomic, pIn).Key("engine-ep-webui-pill").Style(pA...) })
			plIn := svcDo(func() { decorIcon(remixicon.Globe, 14, c.FgTertiary) }, func() { captionNum(ep).Style(svcGrow0, svc1L).TruncateMiddle().Selectable() }, svcFn(disR != "", func() { svcTxt(disR, ty.ShellLabel, c.FgTertiary, svc1L, svcNoShr) }))
			hRow(g.Atomic, func() {
				svcIf(canO, func() {
					lb := applyHoverPressBg(ui.ButtonBase().Key("engine-ep-link").Style(epPad, sy.Radius(design.ConcentricRadius(t.Radius.Inset, in.ControlY)), sy.Cursor(sy.CursorPointer)).Label(openL).OnClick(func() { s.openEngineWebUI(uiURL) }), sy.Transparent, c.Info.SubtleBg, c.SurfacePressed, false).Children(func() { hRow(g.Tight, rIn) })
					design.Tooltip(lb, tr("engine.tooltip.open_webui")+"\n"+uiURL)
				}, func() { design.Tooltip(ui.Row().Key("engine-ep-plain").Style(epPad, plG).Children(plIn), plTip) })
				callIf(hasL, svcDo(func() { svcBox("", nil, sy.Width(1), sy.Height(16), sy.Background(c.BorderSubtle)) }, func() { iconButton(remixicon.Copy, cpL, design.IconButtonCompact).OnClick(cpA) }))
			}).Key("engine-endpoint-bar").Style(sy.MinHeight(rmh+in.NestedY+2), sy.Padding(in.ControlY, in.NestedY), sy.Radius(t.Radius.Inset), sy.Background(c.Surface), sy.BorderWidth(1), sy.BorderColor(c.BorderDefault))
		})
		svcRev("engine-status-progress", st.State == "starting" || st.State == "stopping", func() { progressBar(-1, tr("engine.status.transitioning")) })
		svcRev("engine-status-active-log", isAct && st.Origin == core.EngineOriginStandalone && st.LogPath != "", logBtn)
		svcRev("engine-status-run-active", isAct && runActive, func() { secondaryCaption(tr("engine.notice.stop_after_run")) })
		orOpt, orL, orA, ncL, bmL, bmA := noticeBannerOptions{Key: "engine-status-orphan-notice", Kind: svcSW, Size: bannerCompact, Message: tr("engine.notice.orphan_unconfirmed"), NoTransition: true}, tr("notif.action.resolve"), s.act(func() { s.navigateTo("services", ""); close() }), tr("engine.notice.need_candidate"), tr("services.empty.go_benchmarks"), s.act(func() { s.openBenchmarksFlow(); close() })
		collapseReveal("engine-status-orphaned", st.State == "orphaned", g.Group, svcDo(func() { noticeBanner(orOpt) }, func() { button(orL).Style(svcWFill).OnClick(orA) }))
		svcRev("engine-status-error", isIdle && st.Error != nil, func() { errorRecoveryBannerInReveal(st.Error, nil) })
		svcRev("engine-status-failed-log", isIdle && st.State == "failed" && st.LogPath != "", logBtn)
		collapseReveal("engine-status-need-candidate", isIdle && s.managedEngineCandidate() == "" && st.Origin != core.EngineOriginStandalone, g.Tight, svcDo(func() { secondaryCaption(ncL) }, func() { button(bmL).Style(svcWFill).OnClick(bmA) }))
	})
}
