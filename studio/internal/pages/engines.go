package pages

import (
	"cmp"
	"fmt"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

// Engine family metadata, compatibility & local registration.
var (
	engineFamilyTitles = map[string]string{"llama-cpp": "llama.cpp", "polystrata": "PolyStrata", "strata": "Strata", "mlx-lm": "mlx-lm", "omlx": "oMLX", "vllm": "vLLM", "ninfer": "NInfer"}
	engineStateKinds   = map[string]design.StateKind{"running": design.StateSuccess, "starting": design.StateActive, "stopping": design.StateActive, "failed": design.StateDanger, "orphaned": design.StateWarning}
	pep440CandRe       = regexp.MustCompile(`(?i)^(v?\d+\.\d+(?:\.\d+)?)(a|b|rc)(\d+)$`)
)

func engTrackKey(e core.EngineAsset) string {
	return cmp.Or(trim(e.TrackKey), core.EngineDefaultTrackKey(e))
}
func engineFamilyTitle(family, adapter string) string {
	return cmp.Or(engineFamilyTitles[family], pick(adapter == "prism_llama_server_v1" || adapter == "llama_cpp_b11146_v1", "llama.cpp", adapter))
}
func formatContextTokens(n int64) string {
	return pick(n <= 0, "", pick(n >= 1024 && n%1024 == 0, fmt.Sprintf("%dK", n/1024), groupedInt(n)))
}
func engineStateKind(state string) design.StateKind {
	if k, ok := engineStateKinds[state]; ok {
		return k
	}
	return design.StateNeutral
}
func validLoopbackURL(raw string) (string, bool) {
	ok := raw != "" && isLoopbackURL(raw)
	return pick(ok, raw, ""), ok
}
func webUIInfoForURL(state core.EngineState, u string, ok bool) (string, bool, string) {
	if !ok {
		return "", false, ""
	}
	if state.WebUIDisabled || state.Family == "mlx-lm" {
		return u, false, l10n.TR(pick(state.WebUIDisabled, "engine.webui.disabled", "engine.webui.api_only"))
	}
	return pick(state.Family == "omlx", strings.TrimRight(u, "/")+"/admin", u), state.State == "running", ""
}
func engineWebUIInfo(state core.EngineState) (string, bool, string) {
	u, ok := validLoopbackURL(state.Endpoint)
	return webUIInfoForURL(state, u, ok)
}
func isGGUFLikeModel(m core.ModelAsset) bool {
	return m.Format != "directory" && m.Format != "strata_pack" && m.Format != "ninfer"
}
func compatibleBenchmarkEngine(model core.ModelAsset, eng core.EngineAsset) bool {
	if core.IsPrismOnlyGGUF(model) {
		return isGGUFLikeModel(model) && (eng.Family == "" || eng.Family == "llama-cpp") && !core.IsNonPrismLlamaEngine(eng)
	}
	if core.IsQwen4GGUF(model) {
		return pick(eng.Family == inferyard.StrataFamily, core.CompatibleStrataQwen4GGUF(model, eng), isGGUFLikeModel(model) && (eng == (core.EngineAsset{}) || core.SupportsQwen4LlamaEngine(eng)))
	}
	if eng.Family == "" || eng.Family == "llama-cpp" {
		return isGGUFLikeModel(model)
	}
	return eng.Family != "ninfer" && core.CompatibleStandaloneEngine(model, eng)
}
func (s *viewState) findEngineAsset(name string) (core.EngineAsset, bool) {
	if s == nil || name == "" {
		return core.EngineAsset{}, false
	}
	return findOne(s.activeRegistry().Engines, func(e core.EngineAsset) bool { return e.Name == name })
}
func (s *viewState) selectedEngineAsset() *core.EngineAsset {
	if i := slices.IndexFunc(s.registry.Engines, func(e core.EngineAsset) bool { return e.Name == s.engine }); i >= 0 {
		return &s.registry.Engines[i]
	}
	return nil
}
func (s *viewState) localEngine() *core.EngineAsset {
	e := s.selectedEngineAsset()
	return pick(e != nil && e.Kind == "local_installation", e, (*core.EngineAsset)(nil))
}
func (s *viewState) selectedEnginePath() string {
	return pick(s.selectedEngineAsset() != nil, cleanMatchPath(derefOr(s.selectedEngineAsset()).Path), "")
}
func (s *viewState) skipsLegacyDevicePreflight() bool { return len(s.registry.Engines) > 0 }
func (s *viewState) recordCandidateSelection() {
	callIf(s != nil, func() { s.lastCandidateEngine, s.lastCandidateInit = s.engine, true })
}
func (s *viewState) reconcileSelectedEngine(prevEnginePath string) bool {
	if s.engine == "" || s.selectedEngineAsset() != nil {
		return false
	}
	if e, ok := findOne(s.registry.Engines, func(e core.EngineAsset) bool { return prevEnginePath != "" && cleanMatchPath(e.Path) == prevEnginePath }); ok {
		s.engine = e.Name
		return false
	}
	s.engine, s.model = "", ""
	return true
}
func (s *viewState) localCandidateRequest(bundles []string, reused *core.EngineState) *core.LocalCandidateRequest {
	if s.selectedEngineAsset() == nil {
		return nil
	}
	req := &core.LocalCandidateRequest{ModelName: s.model, EngineName: s.engine, Bundles: bundles, ReasoningMode: s.effectiveReasoningMode()}
	callIf(reused != nil && reused.Pid > 0 && reused.Endpoint != "", func() { req.ServicePID, req.Endpoint = reused.Pid, reused.Endpoint })
	return req
}
func (s *viewState) engineAssetForCompat(eng core.EngineAsset) core.EngineAsset {
	if s == nil || s.remoteView() || eng.Name == "" {
		return eng
	}
	el := s.eligibility(eng.Name)
	setIf(&eng.Family, el.State == core.EngineCheckEligible, cmp.Or(eng.Family, el.Family))
	setIf(&eng.Backend, el.State == core.EngineCheckEligible, cmp.Or(core.BackendFromEligibility(el), eng.Backend))
	return core.EngineWithVerifiedVersion(eng, el)
}
func (s *viewState) isBenchmarkEngineUsable(engName string) bool {
	if s == nil || engName == "" {
		return false
	}
	if s.remoteView() {
		_, ok := s.findEngineAsset(engName)
		return ok
	}
	el := s.eligibility(engName)
	return pick(s.checks.Supported, el.State == core.EngineCheckEligible, el.State != core.EngineCheckIneligible)
}
func (s *viewState) compatibleStandaloneEngine(m core.ModelAsset, e core.EngineAsset) bool {
	return core.CompatibleStandaloneEngine(m, s.engineAssetForCompat(e))
}
func (s *viewState) compatibleBenchmarkEngineForView(m core.ModelAsset, e core.EngineAsset) bool {
	return compatibleBenchmarkEngine(m, s.engineAssetForCompat(e))
}
func (s *viewState) compatibleModel(model core.ModelAsset) bool {
	eng, ok := s.findEngineAsset(s.engine)
	return pick(ok, s.compatibleBenchmarkEngineForView(model, eng), compatibleBenchmarkEngine(model, core.EngineAsset{}))
}
func (s *viewState) hasSelectedUsableEngine() bool {
	_, ok := s.findEngineAsset(s.engine)
	return s != nil && s.engine != "" && ok && s.isBenchmarkEngineUsable(s.engine)
}
func (s *viewState) compatibleModelsForSelectedEngine() []core.ModelAsset {
	if !s.hasSelectedUsableEngine() {
		return nil
	}
	return keepWhere(s.activeRegistry().Models, func(m core.ModelAsset) bool { return m.Available && s.compatibleModel(m) })
}
func (s *viewState) resolveCompatibleEngineForModel(modelName string) string {
	model, ok := s.findModelAsset(modelName)
	if s == nil || modelName == "" || !ok || !model.Available {
		return ""
	}
	if eng, exists := s.findEngineAsset(s.engine); exists && s.isBenchmarkEngineUsable(eng.Name) && s.compatibleBenchmarkEngineForView(model, eng) {
		return eng.Name
	}
	eng, _ := findOne(orderEnginesWithinTracks(s.activeRegistry().Engines), func(e core.EngineAsset) bool {
		return s.isBenchmarkEngineUsable(e.Name) && s.compatibleBenchmarkEngineForView(model, e)
	})
	return eng.Name
}
func (s *viewState) reconcileCandidateSelection() {
	if s == nil {
		return
	}
	_, hasEng := s.findEngineAsset(s.engine)
	setIf(&s.engine, !hasEng, "")
	if !s.hasSelectedUsableEngine() && (s.engine == "" || s.eligibility(s.engine).State == core.EngineCheckIneligible) {
		s.model = ""
		return
	}
	if s.hasSelectedUsableEngine() && s.lastCandidateInit && s.engine != s.lastCandidateEngine {
		compat := s.compatibleModelsForSelectedEngine()
		setIf(&s.model, s.model != "" && !slices.ContainsFunc(compat, func(m core.ModelAsset) bool { return m.Name == s.model }), "")
		callIf(s.model == "" && !s.skipAutoModelAdopt && len(compat) == 1, func() { s.model = compat[0].Name })
		return
	}
	m, ok := s.findModelAsset(s.model)
	setIf(&s.model, s.model != "" && (!ok || !m.Available || !s.compatibleModel(m)), "")
}
func pathEqualsOrContains(dirOrFile, target string) bool {
	return dirOrFile != "" && target != "" && (target == dirOrFile || strings.HasPrefix(target, dirOrFile+string(filepath.Separator)))
}
func (s *viewState) resolveHistoryRerunSelection(r core.RunSummary) (string, string) {
	if s == nil {
		return "", ""
	}
	wp, wm, ws := cleanMatchPath(emptyText(r.ModelPath)), emptyTrim(r.ModelName), emptyTrim(r.ServedModel)
	avail := keepWhere(s.registry.Models, func(m core.ModelAsset) bool { return m.Available })
	matched, hasMatched := findFirstMatch(avail,
		func(m core.ModelAsset) bool { return wp != "" && m.Path != "" && cleanMatchPath(m.Path) == wp },
		func(m core.ModelAsset) bool {
			return (wm != "" && (m.Name == wm || (m.Path != "" && filepath.Base(m.Path) == wm))) || (ws != "" && m.Name == ws)
		},
		func(m core.ModelAsset) bool {
			return wp != "" && m.Format == "strata_pack" && slices.ContainsFunc(m.CoveredPaths, func(cp string) bool { return pathEqualsOrContains(wp, cleanMatchPath(cp)) })
		})
	pair := func(eng core.EngineAsset) (string, string) {
		return eng.Name, pick(hasMatched && s.compatibleBenchmarkEngineForView(matched, eng), matched.Name, "")
	}
	usable := keepWhere(orderEnginesWithinTracks(s.registry.Engines), func(e core.EngineAsset) bool { return s.isBenchmarkEngineUsable(e.Name) })
	if wantFam := emptyTrim(r.EngineFamily); wantFam != "" {
		fam := keepWhere(usable, func(e core.EngineAsset) bool { return e.Family == wantFam })
		if len(fam) == 1 {
			return pair(fam[0])
		}
		if compat := keepWhere(fam, func(e core.EngineAsset) bool { return hasMatched && s.compatibleBenchmarkEngineForView(matched, e) }); len(compat) > 0 {
			return pair(orDefault(compat, func(e core.EngineAsset) bool { return e.IsDefault }))
		}
		if e, ok := findOne(fam, func(e core.EngineAsset) bool { return e.IsDefault }); ok {
			return pair(e)
		}
		return "", ""
	}
	if wantEng := emptyTrim(r.Engine); wantEng != "" {
		if e, ok := findOne(usable, func(e core.EngineAsset) bool {
			return e.Name == wantEng || e.Family == wantEng || (e.Path != "" && filepath.Base(e.Path) == filepath.Base(wantEng)) ||
				((wantEng == "prism_llama_server_v1" || strings.HasPrefix(wantEng, "llama_cpp_")) && (e.Family == "" || e.Family == "llama-cpp"))
		}); ok {
			return pair(e)
		}
	}
	if compat := keepWhere(usable, func(e core.EngineAsset) bool { return hasMatched && s.compatibleBenchmarkEngineForView(matched, e) }); len(compat) > 0 {
		if e, ok := findOne(compat, func(e core.EngineAsset) bool { return e.IsDefault }); ok || len(compat) == 1 {
			return pick(ok, e, compat[0]).Name, matched.Name
		}
	}
	return "", ""
}
func modelLabel(m core.ModelAsset) string {
	return pick(m.Format == "directory", l10n.TRf("models.label.directory", "name", m.Name), pick(m.Format == "gguf", m.Name+" · GGUF", pick(m.Format == "strata_pack", m.Name+" · PolyStrata", m.Name)))
}
func (s *viewState) hasUncheckedRegistryEngine() bool {
	return s.checks.Supported && slices.ContainsFunc(s.registry.Engines, func(e core.EngineAsset) bool { _, ok := s.checks.Engines[e.Name]; return !ok })
}
func (s *viewState) firstIneligibleEngine() (string, core.EngineEligibility, bool) {
	if e, ok := findOne(s.registry.Engines, func(e core.EngineAsset) bool { return s.eligibility(e.Name).State == core.EngineCheckIneligible }); ok {
		return e.Name, s.eligibility(e.Name), true
	}
	return "", core.EngineEligibility{}, false
}
func (s *viewState) localSelectionError() string {
	if s.engine == "" {
		return ""
	}
	if slices.ContainsFunc(s.registry.Models, func(m core.ModelAsset) bool { return m.Name == s.model && !s.compatibleModel(m) }) {
		return l10n.TR("engine.local.error.format_mismatch")
	}
	return pick(s.localEngine() != nil && s.eligibility(s.localEngine().Name).State != core.EngineCheckEligible, l10n.TR("engine.local.error.wait_verification"), "")
}
func (s *viewState) currentRoundTask(bundle string) *core.RunTask {
	if s.task.bindings == nil {
		return nil
	}
	id := ""
	for taskID, name := range s.task.bindings.localTasks {
		setIf(&id, name == bundle, taskID)
	}
	if i := slices.IndexFunc(s.tasks, func(t core.RunTask) bool { return id != "" && t.TaskId == id }); i >= 0 {
		return &s.tasks[i]
	}
	return nil
}
func (s *viewState) localSelectionView() {
	s.benchmarkReasoningView()
	reason := s.localSelectionError()
	compactNoticeReveal("local-selection-error", reason != "", design.TokensOf().Space.Rel.Atomic, design.StateWarning, reason)
}
func (s *viewState) localEngineRegistrationView() {
	t := design.TokensOf()
	s.localEngineWizardView()
	design.Fold(tr("engine.local.import_fold"), func() {
		design.Fold(tr("engine.local.schema_fold"), func() { ui.Text(tr("engine.local.schema_desc")) })
		validatedPathField(s, tr("engine.local.json_path_label"), "", s.browseError(browseInstallation.key, pathError(s.installationPath)), &s.installationPath, browseInstallation, nil)
		dialogActionsRow(func() {
			primaryActionButton(tr("engine.local.import_register"), s.actionBusy("install-register")).Disabled(s.busy || s.installationPath == "" || pathError(s.installationPath) != "").OnClick(func() { s.changeInstallation("register", s.installationPath) })
		})
	})
	collapseReveal("engine-installations-list", len(s.settings.Settings.EngineInstallations) > 0, t.Space.Rel.Atomic, func() {
		design.ApplyMaterial(ui.Column().Key("engine-installations-box").Style(style.Width(style.Fill), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle), style.Padding(t.Space.Inset.ControlY), style.Gap(t.Space.Rel.Atomic)), design.MaterialSunken).Children(func() {
			staggerColumn("local-engines-installations-list", t.Space.Rel.Atomic, func(items *design.StaggerList) {
				for i, p := range s.settings.Settings.EngineInstallations {
					items.Item("inst-"+p, func() {
						callIf(i > 0, func() { cardDivider() })
						fillRow(t.Space.Rel.Tight, func() {
							decorIcon(remixicon.FileText, 15, t.Color.FgSecondary)
							design.TooltipIfTruncated(ui.Text(p).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle().Selectable(), p, p, currentTheme().FontSize, false)
							outlineIconButton(remixicon.Unlink, tr("engine.local.remove_registration")).Style(style.AlignSelf(style.Center), style.NoShrink(true)).Disabled(s.busy).OnClick(func() { s.removeInstallationWithUndo(p) })
						}).Style(style.Padding(t.Space.Inset.ControlY))
					})
				}
			})
		})
	})
}
func (s *viewState) removeInstallationWithUndo(p string) {
	callIf(s.service != nil, func() {
		s.workAs("install-remove-"+p, func() (string, *core.ApiError) {
			_, err := s.service.RemoveEngineInstallation(p)
			callIf(err == nil, func() {
				s.updateViewIfActive(func() {
					s.enqueueActionToast("undo-remove-installation", l10n.TR("engine.local.toast.removed"), l10n.TR("engine.local.toast.undo"), l10n.TR("engine.local.toast.restored"), 6*time.Second, func() { s.changeInstallation("register", p) })
				})
			})
			return "", err
		})
	})
}
func (s *viewState) changeInstallation(action, p string) {
	s.workAs(pick(action == "remove", "install-remove-"+p, "install-"+action), func() (string, *core.ApiError) {
		switch action {
		case "register":
			_, err := s.service.RegisterEngineInstallation(s.ctx, p)
			return l10n.TR("engine.local.toast.registered"), err
		case "remove":
			_, err := s.service.RemoveEngineInstallation(p)
			return l10n.TR("engine.local.toast.removed"), err
		case "recheck":
			s.service.InvalidateEngineChecks()
			return l10n.TR("engine.local.toast.recheck_started"), nil
		}
		return l10n.TR("engine.local.toast.updated"), core.Err("invalid_request")
	})
}

// Engine sorting, updates & managed lifecycle.
func normalizeEngineVerForSort(v string) string {
	v, _, _ = strings.Cut(trim(v), "+")
	if m := pep440CandRe.FindStringSubmatch(trim(v)); m != nil {
		return m[1] + "-" + strings.ToLower(m[2]) + "." + m[3]
	}
	return trim(v)
}
func engineSortLess(a, b core.EngineAsset) bool {
	if a.IsDefault != b.IsDefault {
		return a.IsDefault
	}
	va, vb := normalizeEngineVerForSort(a.Version), normalizeEngineVerForSort(b.Version)
	if c, ok := core.CompareEngineVersions(va, vb); ok && c != 0 {
		return c > 0
	}
	if ba, pa, ha := strings.Cut(va, "-"); ha {
		if bb, pb, hb := strings.Cut(vb, "-"); hb && ba == bb {
			for sa, sb, i := strings.Split(strings.ToLower(pa), "."), strings.Split(strings.ToLower(pb), "."), 0; i < len(sa) && i < len(sb); i++ {
				if sa[i] != sb[i] {
					na, ea := strconv.Atoi(sa[i])
					nb, eb := strconv.Atoi(sb[i])
					return pick(ea == nil && eb == nil, na > nb, pick(ea == nil || eb == nil, eb == nil, sa[i] > sb[i]))
				}
			}
		}
	}
	aCopy, bCopy := a, b
	aCopy.Version, bCopy.Version = va, vb
	return core.CompareEnginePreference(aCopy, bCopy, "", "") < 0
}
func orderEnginesWithinTracks(engines []core.EngineAsset) []core.EngineAsset {
	if len(engines) <= 1 {
		return slices.Clone(engines)
	}
	var order []string
	buckets := map[string][]core.EngineAsset{}
	for _, eng := range engines {
		track := engTrackKey(eng)
		pushIf(&order, buckets[track] == nil, track)
		buckets[track] = append(buckets[track], eng)
	}
	out := make([]core.EngineAsset, 0, len(engines))
	for _, track := range order {
		list := buckets[track]
		sort.SliceStable(list, func(i, j int) bool { return engineSortLess(list[i], list[j]) })
		out = append(out, list...)
	}
	return out
}
func (s *viewState) applyEngineUpdatesStatus(status core.EngineUpdatesStatus, _ bool) {
	s.engineUpdateStatus = status
	setIf(&s.engineUpdates, status.Updates != nil, status.Updates)
}
func (s *viewState) activeEngineUpdatesStatus() core.EngineUpdatesStatus {
	if !s.remoteView() {
		return s.engineUpdateStatus
	}
	id := s.activeNode().Record.NodeID
	if s.service != nil {
		return s.service.NodeEngineUpdates(id)
	}
	if st, ok := s.nodes.engineUpdates[id]; ok {
		return st
	}
	return core.EngineUpdatesStatus{State: core.EngineUpdateCheckIdle, Updates: map[string]core.EngineUpdateInfo{}}
}
func (s *viewState) activeEngineUpdateMap() map[string]core.EngineUpdateInfo {
	return pick(s.remoteView(), s.activeEngineUpdatesStatus().Updates, s.engineUpdates)
}
func (s *viewState) activeEngineUpdateTaskActive(eng core.EngineAsset, upd core.EngineUpdateInfo) bool {
	if !s.remoteView() {
		return slices.ContainsFunc(s.downloads, func(task core.DownloadTask) bool {
			return task.State == "downloading" && ((task.Kind == "engine_update" && task.OutName == eng.Name) ||
				(task.Kind == "engine" && upd.DownloadURL != "" && task.SourceUrl == upd.DownloadURL) || (task.Kind == "polystrata" && upd.Family == "polystrata"))
		})
	}
	node, fam := s.activeNode(), trim(eng.Family)
	targets, wantTitle := s.nodes.engineUpdateTargets[node.Record.NodeID], trim(upd.Family+" "+upd.LatestVersion)
	sameFam := pick(upd.Action == core.EngineUpdateActionVenv && fam != "", countWhere(s.activeRegistry().Engines, func(o core.EngineAsset) bool { return strings.EqualFold(trim(o.Family), fam) }), 0)
	return slices.ContainsFunc(node.Downloads, func(dl core.RemoteDownloadTask) bool {
		if terminal(dl.State) || dl.Kind != "engine" {
			return false
		}
		if owner, tracked := targets[dl.TaskID]; tracked {
			return owner == eng.Name
		}
		return pick(upd.DownloadURL != "", strings.EqualFold(dl.SourceURL, upd.DownloadURL), (upd.Action != core.EngineUpdateActionVenv || sameFam <= 1) && wantTitle != "" && strings.EqualFold(trim(dl.Title), wantTitle))
	})
}
func (s *viewState) startRemoteEngineUpdateByName(node core.NodeSnapshot, engName string) {
	id := node.Record.NodeID
	if !node.Online || id == "" || trim(engName) == "" {
		return
	}
	if s.nodes.updateEngineFn == nil && s.service != nil {
		if req, err := s.service.BuildNodeEngineUpdateRequest(id, engName); err != nil {
			s.submissionFailed(err)
		} else {
			s.requestNodeDownloadWithTarget(node, req, engName, nil)
		}
		return
	}
	callIf(s.nodes.updateEngineFn != nil, func() {
		s.runRemoteSnap("update-node-engine", "", false, func() (string, *core.ApiError, func()) {
			task, err := s.nodes.updateEngineFn(s.nodeContext(), id, engName)
			return l10n.TRf("models.engine.toast.update_started", "name", engName), err, func() {
				callIf(task.TaskID != "", func() { setNestedMap(&s.nodes.engineUpdateTargets, id, task.TaskID, engName) })
			}
		})
	})
}
func (s *viewState) updateActiveEngine(eng core.EngineAsset, upd core.EngineUpdateInfo) {
	if s.remoteView() {
		s.startRemoteEngineUpdateByName(s.activeNode(), eng.Name)
		return
	}
	fn := s.engineUpdateRunFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.UpdateEngine })
	callIf(fn != nil, func() {
		key := pick(upd.IsComponentRepairOnly(), "models.engine.toast.repair_started", "models.engine.toast.update_started")
		s.workDownload(func() (string, *core.ApiError) { _, err := fn(eng.Name); return l10n.TRf(key, "name", eng.Name), err })
	})
}
func (s *viewState) renderEngineUpdateCheckButton() {
	isRemote := s.remoteView()
	checking := pick(isRemote, s.nodes.engineUpdatesChecking[s.activeNodeID()] || s.activeEngineUpdatesStatus().State == core.EngineUpdateCheckChecking,
		s.engineUpdateStatus.State == core.EngineUpdateCheckChecking || s.actionBusy("check-engine-updates"))
	refreshIconButton(tr("models.engine.action.check_updates"), checking).Disabled(s.busy || checking || !s.activeNodeOnline()).OnClick(func() {
		var run func() (core.EngineUpdatesStatus, *core.ApiError)
		var onDone func(core.EngineUpdatesStatus, *core.ApiError)
		if !isRemote {
			fn := s.engineUpdateCheckFn
			callIf(fn == nil && s.service != nil, func() { fn = s.service.CheckEngineUpdates })
			callIf(fn != nil, func() {
				run = func() (core.EngineUpdatesStatus, *core.ApiError) { return fn(s.nodeContext()) }
				onDone = func(st core.EngineUpdatesStatus, err *core.ApiError) {
					callIf(err == nil, func() { s.applyEngineUpdatesStatus(st, true) })
				}
			})
		} else if node, fn := s.activeNode(), s.nodes.checkEngineUpdatesFn; node.Online && node.Record.NodeID != "" {
			callIf(fn == nil && s.service != nil, func() { fn = s.service.CheckNodeEngineUpdates })
			callIf(fn != nil, func() {
				id := node.Record.NodeID
				setMap(&s.nodes.engineUpdatesChecking, id, true)
				run = func() (core.EngineUpdatesStatus, *core.ApiError) { return fn(s.nodeContext(), id) }
				onDone = func(st core.EngineUpdatesStatus, _ *core.ApiError) {
					delete(s.nodes.engineUpdatesChecking, id)
					setMap(&s.nodes.engineUpdates, id, st)
				}
			})
		}
		callIf(run != nil, func() {
			s.workAs(pick(isRemote, "check-node-engine-updates", "check-engine-updates"), func() (string, *core.ApiError) {
				st, err := run()
				s.updateView(func() { onDone(st, err) })
				return pick(st.UpdatableCount > 0, l10n.TRf("models.engine.toast.check_found", "count", st.UpdatableCount), l10n.TR("models.engine.toast.check_up_to_date")), err
			})
		})
	})
}
func (s *viewState) openEngineWebUI(rawURL string) {
	if u, ok := validLoopbackURL(rawURL); ok {
		ui.Current().OpenURLThen(u, func(err error) {
			callIf(err != nil, func() { s.enqueueErrorToast(l10n.TR("engine.toast.webui_open_failed")) })
		})
	}
}
func (s *viewState) copyEngineEndpoint(rawURL string) {
	if u, ok := validLoopbackURL(rawURL); ok {
		s.copyToClipboardKeys(u, "engine.toast.endpoint_copied", "engine.toast.endpoint_copy_failed")
	}
}
func (s *viewState) openEngineCardLog(logPath string) { s.openEngineLogFile(logPath) }
func sameCandidatePath(a, b string) bool {
	a, b = trim(a), trim(b)
	return a != "" && b != "" && filepath.Clean(core.CandidateFile(a)) == filepath.Clean(core.CandidateFile(b))
}
func (s *viewState) managedEngineCandidate() string {
	if s.task.start.candidate != "" {
		return pick(s.candidateInvalid && sameCandidatePath(s.task.start.candidate, s.candidate), "", s.task.start.candidate)
	}
	return pick(s.candidateInvalid, "", s.candidate)
}
func (s *viewState) canStartManagedEngine() bool {
	st := s.engineState.State
	return (st == "" || st == "stopped" || st == "failed") && !s.busy && !s.newTaskPending && !s.queueActivity().active() && s.managedEngineCandidate() != ""
}
func orphanRecordRecoverable(state core.EngineState) bool {
	return state.State == "orphaned" && state.Error != nil && (state.Error.Code == "engine_owner_invalid" || state.Error.Code == "service_identity_unreadable" || state.Error.Code == "engine_owner_remove_failed")
}
func (s *viewState) startManagedEngine() {
	if !s.canStartManagedEngine() {
		return
	}
	candidate, toastID := s.managedEngineCandidate(), "start-managed-engine"
	s.engineStartToastID = toastID
	s.enqueueProgressToast(toastID, l10n.TR("engine.toast.starting"))
	s.guideWorkAs("start-engine", func() (string, *core.ApiError) {
		state, e := s.service.StartEngine(candidate)
		if e != nil {
			s.engineStartToastID = ""
			s.failProgressToast(toastID, l10n.TR("engine.toast.start_failed"))
			return "", e
		}
		callIf(state.State == "running", func() {
			s.engineStartToastID = ""
			s.resolveProgressToast(toastID, l10n.TR("common.engine_ready"), "", nil)
		})
		return "", nil
	})
}
func (s *viewState) stopOrphanButton() {
	disabled := s.busy || s.running() != nil
	s.destructiveDialog(destructiveOption{kind: destructiveStopOrphan, label: tr("engine.orphan.stop"), confirmLabel: tr("engine.orphan.stop_confirm"), prompt: tr("engine.orphan.stop_prompt"), disabled: disabled}, func() {
		s.work(func() (string, *core.ApiError) {
			st, e := s.service.StopOrphanEngine()
			return l10n.TR(pick(st.State == "stopped", "engine.orphan.stopped_cleared", "engine.orphan.stop_requested")), e
		})
	})
	collapseReveal("engine-orphan-discard", orphanRecordRecoverable(s.engineState), design.TokensOf().Space.Rel.Atomic, func() {
		s.destructiveDialog(destructiveOption{kind: destructiveDiscardOrphan, label: tr("engine.orphan.discard"), confirmLabel: tr("engine.orphan.discard_confirm"), prompt: tr("engine.orphan.discard_prompt"), disabled: disabled}, func() {
			s.work(func() (string, *core.ApiError) {
				_, e := s.service.DiscardOrphanRecord()
				return l10n.TR("engine.orphan.discarded"), e
			})
		})
	})
}

// Engine groups, cleanup & installed engine rows.
type engineFamilyGroup struct {
	FamilyID, Title, CatalogFamilyID              string
	Primary                                       core.EngineAsset
	Engines                                       []core.EngineAsset
	Variants                                      []string
	UpdateCount, UnavailableCount, CleanableCount int
	HasPrimaryUpdate                              bool
	DefaultNames, DuplicateVer                    map[string]bool
}
type pendingEngineCleanup struct {
	seq                  uint64
	open, inspecting     bool
	familyID, familyName string
	plan                 core.OldEngineCleanupPlan
}

func hasActionableEngineUpdate(updateMap map[string]core.EngineUpdateInfo, name string) bool {
	upd, ok := updateMap[name]
	return ok && upd.HasUpdate && !upd.LatestInstalled && (upd.IsComponentRepairOnly() || trim(upd.LatestVersion) != "")
}
func (s *viewState) groupInstalledEngines(st enginesTabState) []engineFamilyGroup {
	ordered := slices.Clone(st.reg.Engines)
	trackOf := func(e core.EngineAsset) string {
		return cmp.Or(lowerTrim(e.Family), lowerTrim(e.Name)) + pick(core.IsPrismLlamaEngine(e.Name, e.Version, e.Distribution), ":prism", "") + pick(trim(e.Backend) != "", ":"+lowerTrim(e.Backend), "")
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := ordered[i], ordered[j]
		if fa, fb := core.EngineFamilyKey(a.Family, a.Name), core.EngineFamilyKey(b.Family, b.Name); fa != fb {
			return fa < fb
		}
		if pa, pb := core.IsPrismLlamaEngine(a.Name, a.Version, a.Distribution), core.IsPrismLlamaEngine(b.Name, b.Version, b.Distribution); pa != pb {
			return !pa
		}
		if ta, tb := trackOf(a), trackOf(b); ta != tb {
			return ta < tb
		}
		return engineSortLess(a, b)
	})
	byFamily, updateMap, stateByName := map[string][]core.EngineAsset{}, s.activeEngineUpdateMap(), map[string]string{}
	for _, eng := range ordered {
		famID := core.EngineFamilyKey(eng.Family, eng.Name)
		byFamily[famID] = append(byFamily[famID], eng)
		callIf(!st.isRemote, func() { stateByName[eng.Name] = s.eligibility(eng.Name).State })
	}
	platform, groups := pick(st.isRemote, nodeTargetPlatform(st.node), s.downloadsHostPlatform()), make([]engineFamilyGroup, 0, len(byFamily))
	for famID, list := range byFamily {
		defaults, covered, verCounts, dupVer, updTargets, unavail := map[string]bool{}, map[string]bool{}, map[string]int{}, map[string]bool{}, map[string]struct{}{}, 0
		for _, onlyDef := range []bool{true, false} {
			for _, eng := range list {
				tk := engTrackKey(eng)
				callIf((onlyDef && eng.IsDefault) || (!onlyDef && !covered[tk]), func() { defaults[eng.Name], covered[tk] = true, true })
			}
		}
		primary, _ := findFirstMatch(list, func(e core.EngineAsset) bool { return engTrackKey(e) == famID && defaults[e.Name] }, func(e core.EngineAsset) bool { return defaults[e.Name] }, func(core.EngineAsset) bool { return true })
		var variants []string
		for _, eng := range list {
			v, ver := core.EngineVariantLabel(eng), core.EngineDisplayVersion(eng)
			pushIf(&variants, v != "" && !slices.Contains(variants, v), v)
			verCounts[ver]++
			callIf(verCounts[ver] > 1, func() { dupVer[ver] = true })
			callIf(hasActionableEngineUpdate(updateMap, eng.Name), func() {
				upd := updateMap[eng.Name]
				updTargets[pick(upd.Action == core.EngineUpdateActionVenv, "venv:"+eng.Name, engTrackKey(eng)+":"+trim(upd.LatestVersion))] = struct{}{}
			})
			callIf(!st.isRemote && stateByName[eng.Name] == core.EngineCheckIneligible, func() { unavail++ })
		}
		sort.Strings(variants)
		fam, famOK := s.engineCatalogRegistry().FamilyByID(famID)
		groups = append(groups, engineFamilyGroup{FamilyID: famID, Title: engineFamilyTitle(famID, list[0].Name), Primary: primary, Engines: list, Variants: variants, UpdateCount: len(updTargets), HasPrimaryUpdate: hasActionableEngineUpdate(updateMap, primary.Name), UnavailableCount: unavail, CleanableCount: pick(!st.isRemote && len(list) > 1, len(core.CleanupCandidateEngines(famID, list, stateByName)), 0), CatalogFamilyID: pick(famOK && !fam.ExternalApp && len(fam.ReleasesForPlatform(platform, false)) > 0, fam.ID, ""), DefaultNames: defaults, DuplicateVer: dupVer})
	}
	sort.SliceStable(groups, func(i, j int) bool {
		li, lj := strings.ToLower(groups[i].Title), strings.ToLower(groups[j].Title)
		return pick(li != lj, li < lj, groups[i].FamilyID < groups[j].FamilyID)
	})
	return groups
}
func (s *viewState) openEngineInstallDrawer(famID string, isRemote bool) {
	if famID == "" {
		return
	}
	if isRemote {
		s.nodes.remoteEngineUpgradeExplicit, s.nodes.remoteEngineUpgradePath, s.nodes.remoteEngineDetails = true, "", famID
		return
	}
	st := s.ensureDownloadsUI()
	st.engineDrawerFamilyID, st.engineDrawerOpen = famID, true
}
func (s *viewState) setDefaultEngineAction(eng core.EngineAsset) {
	fn := s.setDefaultEngineFn
	callIf(fn == nil && s.service != nil, func() { fn = s.service.SetDefaultEngine })
	callIf(!s.busy && eng.Name != "" && fn != nil, func() {
		targetTrack := engTrackKey(eng)
		s.work(func() (string, *core.ApiError) {
			if _, err := fn(eng.Name); err != nil {
				return "", err
			}
			s.updateView(func() {
				cur, ok := s.findEngineAsset(s.engine)
				setIf(&s.engine, ok && engTrackKey(cur) == targetTrack, eng.Name)
			})
			return l10n.TRf("models.engine.toast.default_updated", "name", eng.Name), nil
		})
	})
}
func (s *viewState) openEngineCleanupConfirm(pending *pendingEngineCleanup, familyID, familyName string) {
	pending.seq++
	seq := pending.seq
	if s.service == nil {
		return
	}
	finish := func(plan core.OldEngineCleanupPlan, err *core.ApiError, originPage string) {
		*pending = pendingEngineCleanup{seq: seq}
		switch {
		case err != nil && originPage != "":
			s.submissionFailedOnPage(originPage, err)
		case err != nil:
			s.submissionFailed(err)
		case len(plan.Items) == 0:
			s.enqueueStatusToast(l10n.TR("models.engine.cleanup.empty"))
		default:
			*pending = pendingEngineCleanup{seq: seq, open: true, familyID: familyID, familyName: familyName, plan: plan}
		}
	}
	if s.isHeadlessNodeView() {
		plan, err := s.service.InspectOldEngineCleanup(familyID)
		finish(plan, err, "")
		return
	}
	*pending = pendingEngineCleanup{seq: seq, inspecting: true, familyID: familyID, familyName: familyName}
	originPage, svc := s.selected, s.service
	go func() {
		plan, err := svc.InspectOldEngineCleanup(familyID)
		s.runOnUI(func() {
			callIf(pending.seq == seq && pending.inspecting, func() { pending.inspecting = false; finish(plan, err, originPage) })
		})
	}()
}
func (s *viewState) engineCleanupDialog(pending *pendingEngineCleanup) {
	reset := func() { *pending = pendingEngineCleanup{seq: pending.seq} }
	callIf(!pending.open && !pending.inspecting, reset)
	sizeClause := pick(pending.plan.HasSizedItems, l10n.TRf("models.delete.clause.size", "size", compactAssetBytes(pending.plan.TotalBytes)), "")
	lines := mapTo(pending.plan.Items, func(it core.OldEngineCleanupItem) string {
		return "• " + it.Name + pick(it.ReclaimableBytes != nil, " ("+compactAssetBytes(derefOr(it.ReclaimableBytes))+")", "")
	})
	msg, title := l10n.TRf("models.engine.cleanup.message", "family", pending.familyName, "count", len(pending.plan.Items), "sizeClause", sizeClause, "items", strings.Join(lines, "\n")), tr("models.engine.cleanup.dialog_title")
	confirmAlertDialog(&pending.open, title, title, msg, tr("models.engine.cleanup.confirm_button"), "", true, s.act(func() {
		items := pending.plan.Items
		reset()
		callIf(s.service != nil && len(items) > 0, func() {
			s.work(func() (string, *core.ApiError) {
				deleted, err := s.service.CleanupOldEngines(items)
				return l10n.TRf("models.engine.cleanup.toast_done", "count", deleted), err
			})
		})
	}), s.act(reset))
}
func (s *viewState) engineMetaSubtitleParts(eng core.EngineAsset, isRemote, isDefault, showDisambiguator bool, extraMeta ...string) []string {
	parts := nonEmptyStrings(core.EngineDisplayVersion(eng), core.EngineVariantLabel(eng), trim(core.ComputeBackendLabel(s.engineComputeBackend(eng))),
		pick(isDefault, l10n.TR("models.engine.badge.default"), ""), l10n.TR(pick(eng.Managed, "models.engine.badge.managed", "common.badge.linked")))
	if isRemote {
		return append(appendNonEmpty(parts, trim(eng.Path)), keepWhere(mapTo(extraMeta, trim), func(v string) bool { return v != "" })...)
	}
	return appendNonEmpty(parts, s.engineCleanSubtitle(eng, showDisambiguator, extraMeta...))
}
func (s *viewState) engineCleanSubtitle(eng core.EngineAsset, showDisambiguator bool, extraMeta ...string) string {
	parts := append(nonEmptyStrings(trim(eng.Source), pick(showDisambiguator, core.EngineDisambiguatorLabel(eng), "")), keepWhere(mapTo(extraMeta, trim), func(v string) bool { return v != "" })...)
	el, detail := s.eligibility(eng.Name), ""
	switch el.State {
	case core.EngineCheckEligible:
	case core.EngineCheckChecking:
		detail = l10n.TR("engine.detail.checking")
	case core.EngineCheckIneligible:
		detail = pick(el.Release != "", l10n.TRf("engine.detail.ineligible_release", "reason", human(el.Reason), "release", el.Release), l10n.TRf("common.unavailable_reason", "reason", human(el.Reason)))
	default:
		detail = pick(!s.checks.Supported, l10n.TR("engine.detail.unverified_cli_old"),
			joinParts(appendNonEmpty([]string{pick(el.Reason != "", l10n.TRf("engine.detail.unverified_reason", "reason", human(el.Reason)), l10n.TR("engine.badge.unknown"))}, el.Detail)))
	}
	parts = appendNonEmpty(parts, detail)
	return pick(len(parts) == 0 && eng.Family != "", eng.Family, joinParts(parts))
}
func (s *viewState) engineOverflowMenuItems(st enginesTabState, group engineFamilyGroup, eng core.EngineAsset, includeInstallMore, includeSetDefault bool) (items []moreMenuItem) {
	pushIf(&items, includeInstallMore && group.CatalogFamilyID != "", moreMenuItem{Label: tr("models.engine.action.install_other_version"), Icon: remixicon.Plus, Disabled: s.busy || (st.isRemote && !st.node.Online), OnClick: func() { s.openEngineInstallDrawer(group.CatalogFamilyID, st.isRemote) }})
	pushIf(&items, includeSetDefault && !st.isRemote && s.eligibility(eng.Name).State != core.EngineCheckIneligible, moreMenuItem{Label: tr("models.engine.action.set_default"), Icon: remixicon.Star, Disabled: s.busy, OnClick: func() { s.setDefaultEngineAction(eng) }})
	hp := core.EngineFamilyHomepageURL(eng.Family, eng.Name, eng.Version, eng.Distribution)
	pushIf(&items, hp != "", moreMenuItem{Label: trf("models.engine.action.homepage_label", "name", eng.Name), Icon: remixicon.Globe, OnClick: func() { s.openDownloadURL(eng.Name, hp) }})
	pushIf(&items, !st.isRemote && eng.Path != "", moreMenuItem{Label: tr("models.card.open_dir_action"), Icon: remixicon.FolderOpen, Disabled: s.busy, OnClick: func() { s.revealAsset("engine", eng.Name) }})
	pushIf(&items, !st.isRemote && eng.Kind == "local_installation" && !eng.Managed, moreMenuItem{Label: trf("models.action.unlink_engine_label", "name", eng.Name), Icon: remixicon.Unlink, Disabled: s.busy, DividerBefore: len(items) > 0, OnClick: func() { s.removeInstallationWithUndo(eng.Path) }})
	pushIf(&items, eng.Deletable && st.isRemote, moreMenuItem{Label: tr("nodes.lib.delete_remote_asset"), Icon: remixicon.Trash, Danger: true, Disabled: !st.node.Online || s.busy, DividerBefore: len(items) > 0, OnClick: func() {
		s.openRemoteDeleteConfirm(st.pending, st.node.Record.NodeID, "engine", eng.Name, eng.Path, eng.DeletePath, nil)
	}})
	pushIf(&items, eng.Deletable && !st.isRemote, moreMenuItem{Label: trf("models.action.delete_label", "name", eng.Name), Icon: remixicon.Trash, Danger: true, Disabled: s.busy || st.pending.inspecting, DividerBefore: len(items) > 0, OnClick: func() {
		s.openDeleteConfirm(st.pending, assetDeleteTarget{kind: "engine", name: eng.Name, path: eng.Path, family: eng.Family})
	}})
	return items
}

const engineRowIconSize float32 = 34

func (s *viewState) renderInstalledEngineGroupsList(st enginesTabState) {
	t, groups, nodeID := design.TokensOf(), s.groupInstalledEngines(st), st.node.Record.NodeID
	renderSub := func(parts []string) {
		if text := joinParts(parts); text != "" {
			truncTextMiddle(text, t.Type.Caption, 400, t.Color.FgSecondary, true).Style(style.Width(style.Fill))
		}
	}
	renderRow := func(key string, group engineFamilyGroup, sub bool, details, actions func()) {
		row := ui.Row().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(pick(sub, t.Space.Inset.NestedY, t.Space.Inset.NestedX), pick(sub, float32(0), t.Card.PaddingX)))
		stacked := compactForWidth(containerWidth(row, 0), 690)
		callIf(stacked, func() {
			row.Style(style.Direction(style.Vertical), style.Align(style.Stretch), style.Gap(t.Space.Rel.Tight))
		})
		row.Children(func() {
			info := ui.Row().Style(style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Group))
			callIf(!stacked, func() { info.Style(style.Grow(1)) })
			info.Children(func() {
				callIf(!sub, func() { engineIconBox(group.Title+" "+group.FamilyID, engineRowIconSize, t.Radius.Control) })
				ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition()).Children(details)
			})
			actRow := ui.Row().Style(style.NoShrink(true), style.Align(style.Center), style.Justify(style.End), style.Gap(t.Space.Rel.Tight))
			callIf(stacked, func() { actRow.Style(style.Wrap(true), style.MaxWidth(style.Percent(100))) })
			design.TooltipGroup(actRow, actions)
		})
	}
	renderBadges := func(eng core.EngineAsset, withUpdate bool) {
		callIf(!st.isRemote, func() {
			lbl, kind := s.engineBadgeState(eng)
			inlineBadge(lbl, kind, badgeOptions{Style: badgeDot, Size: design.SizeSM}).Style(style.MinWidth(engineEligibilityBadgeMinWidth()))
		})
		callIf(withUpdate, func() { s.renderEngineUpdateBadge(eng) })
	}
	hasUpd := func(eng core.EngineAsset) bool { return hasActionableEngineUpdate(s.activeEngineUpdateMap(), eng.Name) }
	renderLeaf := func(group engineFamilyGroup, eng core.EngineAsset, sub bool) {
		isDef, dispVer := group.DefaultNames[eng.Name], core.EngineDisplayVersion(eng)
		title := pick(sub, cmp.Or(dispVer, core.EngineDisambiguatorLabel(eng), tr("models.engine.version_unknown")), group.Title)
		key := pick(st.isRemote, pick(sub, "remote-sub-eng-", "remote-inst-eng-")+eng.Path, pick(sub, "local-sub-eng-", "local-inst-eng-")+eng.Name)
		renderRow(key, group, sub, func() {
			hWrapCenter(t.Space.Rel.Tight, func() {
				el := truncTextMiddle(title, t.Type.Body, pick(sub, 600, 700), t.Color.FgPrimary, sub).Style(style.MaxWidth(style.Percent(100)))
				callIf(sub && trim(eng.Version) != "" && trim(eng.Version) != title, func() { design.TooltipVisual(el, trim(eng.Version)) })
				renderBadges(eng, true)
			}).Style(style.MinWidth(0))
			subParts := s.engineMetaSubtitleParts(eng, st.isRemote, sub && isDef, sub && group.DuplicateVer[dispVer])
			callIf(sub && len(subParts) > 0 && dispVer != "" && subParts[0] == dispVer, func() { subParts = subParts[1:] })
			renderSub(subParts)
		}, func() {
			engUpd, canDef := hasUpd(eng), sub && !st.isRemote && !isDef && s.eligibility(eng.Name).State != core.EngineCheckIneligible
			if engUpd {
				s.renderEngineUpdateAction(eng)
			} else if canDef {
				outlineIconButton(remixicon.Star, tr("models.engine.action.set_default")).Label(trf("models.engine.action.set_default_label", "name", eng.Name)).Disabled(s.busy).OnClick(func() { s.setDefaultEngineAction(eng) })
			}
			s.renderSupportedModelsButton(group, pick(sub, eng.Name, ""))
			moreMenuButton(moreMenuOptions{ID: pick(sub, "eng-sub-", "eng-single-") + key, Tooltip: tr("common.more") + " · " + eng.Name, Items: s.engineOverflowMenuItems(st, group, eng, !sub, canDef && engUpd)})
		})
	}
	design.ApplyMaterial(ui.Column().Style(style.MinWidth(0), style.Width(style.Fill), style.Padding(t.Space.Inset.ControlY, 0), style.Gap(0)), design.MaterialCard).Children(func() {
		staggerColumn("library-installed-engines-list", 0, func(items *design.StaggerList) {
			for i, grp := range groups {
				idx, group := i, grp
				items.Item("inst-eng-grp-"+pick(st.isRemote, "remote-"+nodeID+"-"+group.FamilyID, "local-"+group.FamilyID), func() {
					callIf(idx > 0, func() { cardDivider() })
					if len(group.Engines) == 1 {
						renderLeaf(group, group.Engines[0], false)
						return
					}
					expanded, primary := st.expandedGroups[group.FamilyID], group.Primary
					ui.Column().Key("eng-grp-col-"+group.FamilyID).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0)).Children(func() {
						renderRow("eng-grp-hdr-"+group.FamilyID, group, false, func() {
							hWrapCenter(t.Space.Rel.Tight, func() {
								truncTextMiddle(group.Title, t.Type.Body, 700, t.Color.FgPrimary, false).Style(style.MaxWidth(style.Percent(100)))
								if !expanded {
									renderBadges(primary, false)
									switch {
									case group.HasPrimaryUpdate && group.UpdateCount > 1:
										dispVer := displayEngineUpdateVersion(primary, s.activeEngineUpdateMap()[primary.Name].LatestVersion)
										design.TooltipVisual(smBadge(trf("models.engine.update_available_more", "version", dispVer, "more", strconv.Itoa(group.UpdateCount-1)), design.StateInfo, badgeSoft), trf("models.engine.summary.updates_available", "count", group.UpdateCount))
									case group.HasPrimaryUpdate:
										s.renderEngineUpdateBadge(primary)
									case group.UpdateCount > 0:
										smBadge(trf("models.engine.summary.updates_available", "count", group.UpdateCount), design.StateInfo, badgeSoft)
									case !st.isRemote && group.UnavailableCount > 0 && s.eligibility(primary.Name).State != core.EngineCheckIneligible:
										smBadge(trf("models.engine.summary.unavailable_count", "count", group.UnavailableCount), design.StateDanger, badgeSoft)
									}
								}
							}).Style(style.MinWidth(0))
							ver := core.EngineDisplayVersion(primary)
							if expanded {
								renderSub(nonEmptyStrings(pick(ver != "", trf("models.engine.expanded_summary", "count", strconv.Itoa(len(group.Engines)), "version", ver), trf("models.engine.expanded_summary_plain", "count", strconv.Itoa(len(group.Engines)))), strings.Join(group.Variants, " / ")))
							} else {
								extra := nonEmptyStrings(pick(len(group.Variants) > 0, trf("models.engine.summary.with_variant", "variants", strings.Join(group.Variants, " / ")), ""),
									pick(!st.isRemote && group.CleanableCount > 0, trf("models.engine.cleanup.subtitle_hint", "count", group.CleanableCount), ""))
								renderSub(s.engineMetaSubtitleParts(primary, st.isRemote, false, group.DuplicateVer[ver], extra...))
							}
						}, func() {
							callIf(!expanded && hasUpd(primary), func() { s.renderEngineUpdateAction(primary) })
							cntStr := strconv.Itoa(len(group.Engines))
							sizedIconLabelButton(design.ButtonSecondary, design.SizeMD, buttonIconTrailing, pick(expanded, remixicon.ChevronUp, remixicon.ChevronDown), trf("models.engine.versions_count", "count", cntStr)).Style(style.AlignSelf(style.Center)).Label(trf(pick(expanded, "models.engine.collapse_versions_label", "models.engine.expand_versions_label"), "name", group.Title, "count", cntStr)).OnClick(s.act(func() { st.expandedGroups[group.FamilyID] = !expanded }))
							s.renderSupportedModelsButton(group, "")
							var menuItems []moreMenuItem
							pushIf(&menuItems, group.CatalogFamilyID != "", moreMenuItem{Label: tr("models.engine.action.install_other_version"), Icon: remixicon.Plus, Disabled: s.busy || (st.isRemote && !st.node.Online), OnClick: func() { s.openEngineInstallDrawer(group.CatalogFamilyID, st.isRemote) }})
							hp := core.EngineFamilyHomepageURL(primary.Family, primary.Name, primary.Version, primary.Distribution)
							pushIf(&menuItems, hp != "", moreMenuItem{Label: trf("models.engine.action.homepage_label", "name", primary.Name), Icon: remixicon.Globe, OnClick: func() { s.openDownloadURL(primary.Name, hp) }})
							moreMenuButton(moreMenuOptions{ID: "eng-grp-more-" + group.FamilyID, Tooltip: tr("common.more") + " · " + group.Title, Items: menuItems})
						})
						collapseReveal("eng-grp-versions-"+pick(st.isRemote, nodeID+"-", "local-")+group.FamilyID, expanded, 0, func() {
							cardDivider()
							ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Background(t.Color.Sunken), style.PaddingStart(t.Card.PaddingX+engineRowIconSize+t.Space.Rel.Group), style.PaddingEnd(t.Card.PaddingX), style.PaddingY(t.Space.Inset.ControlY), sizeHeightTransition()).Children(func() {
								collapseReveal("eng-grp-cleanup-"+group.FamilyID, !st.isRemote && group.CleanableCount > 0, 0, func() {
									ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, 0)).Children(func() {
										secondaryCaption(trf("models.engine.cleanup.bar_summary", "count", group.CleanableCount)).Style(style.Grow(1), style.MinWidth(0))
										cStr := strconv.Itoa(group.CleanableCount)
										tactileLabeledButton(labeledActionQuietDanger, remixicon.Trash, trf("models.engine.action.cleanup_old", "count", cStr)).Style(style.AlignSelf(style.Center)).Label(trf("models.engine.action.cleanup_old_label", "name", group.Title, "count", cStr)).Disabled(s.busy || st.cleanupPending.inspecting).OnClick(s.act(func() { s.openEngineCleanupConfirm(st.cleanupPending, group.FamilyID, group.Title) }))
									})
									cardDivider()
								})
								for si, engCopy := range group.Engines {
									eng := engCopy
									ui.Column().Key("eng-sub-item-"+pick(st.isRemote, eng.Path, eng.Name)).Style(style.Width(style.Fill), style.Gap(0), siblingPositionTransition()).Children(func() { callIf(si > 0, func() { cardDivider() }); renderLeaf(group, eng, true) })
								}
							})
						})
					})
				})
			}
		})
	})
}

// Engine status card & controls.
type engineHeaderActionOptions struct {
	statusText, actionLabel, action, tooltip string
	kind                                     design.StateKind
	busy, disabled                           bool
}

func engineStatusPillMinWidth() float32 {
	c, t, loc := ui.Current(), design.TokensOf(), design.ContextLocale()
	var maxW float32
	for _, s := range []string{stateLabelFor(loc, "stopped"), stateLabelFor(loc, "starting"), stateLabelFor(loc, "running"), stateLabelFor(loc, "stopping"), stateLabelFor(loc, "failed"), stateLabelFor(loc, "orphaned"), tr("common.start"), tr("common.stop"), tr("common.retry")} {
		maxW = max(maxW, c.ShapeText(s, style.Of(style.FontSize(t.Type.Caption), style.FontWeight(700)), 0).Width)
	}
	return max(float32(86), float32(math.Ceil(float64(maxW+12+t.Space.Rel.Atomic+t.Space.Inset.ControlX+t.Space.Inset.ControlCompact+4))))
}
func engineHeaderActionButton(opts engineHeaderActionOptions) ui.Element {
	return design.WithDisabledTooltip(opts.tooltip, func() ui.Element {
		c, t, scale := ui.Current(), design.TokensOf(), design.StateScale(opts.kind)
		actionText, hoveredSig, pressedSig := tr(pick(opts.action == "stop", "common.stop", pick(opts.kind == design.StateDanger, "common.retry", "common.start"))), ui.NewSignal(false), ui.NewSignal(false)
		b := ui.ButtonBase().Group().Style(style.MinWidth(engineStatusPillMinWidth()), style.MinHeight(t.Control.SM), style.Padding(0, t.Space.Inset.ControlX, 0, t.Space.Inset.ControlCompact), style.Radius(t.Radius.Full)).Label(opts.actionLabel).Disabled(opts.disabled)
		callIf(!opts.disabled, func() { b.OnHover(hoveredSig.Set); b.OnPress(pressedSig.Set) })
		showSpinner := pick(opts.action == "start", delayedVisible(b, "engine-start-spinner", opts.busy), opts.busy)
		var fg, iconFg, hoverFg style.Color
		if opts.disabled {
			if opts.action == "stop" && !c.Preferences().HighContrast {
				fg, iconFg = scale.Fg.Alpha(.58), scale.Solid.Alpha(.55)
				b.Style(style.Background(scale.SubtleBg), style.BorderWidth(1), style.BorderColor(scale.Solid.Alpha(.16)), style.TextColor(fg))
			} else {
				fg, iconFg = t.Color.FgDisabled, t.Color.FgDisabled
				b.Style(style.Background(t.Color.Sunken), style.TextColor(fg))
				callIf(c.Preferences().HighContrast, func() { design.ApplyBorderOverlay(b, 1.5, t.Color.BorderSubtle, t.Radius.Full) })
				callIf(!c.Preferences().HighContrast, func() { b.Style(style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle)) })
			}
			hoverFg = fg
		} else {
			dark, bp := c.Theme().Dark, design.PaletteFor(c.Theme().Dark).Buttons
			solidTok := func(k design.StateKind) design.TactileVariantTokens {
				rest := firstColor(bp.EngineRunning, t.Color.Success.Solid)
				hov, prs := rest, firstColor(bp.EngineRunningPressed, rest.Mix(style.RGB(0, 0, 0), .14))
				if k == design.StateDanger {
					rest = firstColor(bp.DangerSolid, t.Color.Danger.Solid)
					hov, prs = firstColor(bp.DangerSolidHover, rest), firstColor(bp.DangerSolidPressed, rest)
				} else if k == design.StateActive {
					rest = t.Color.Active.Solid
					hov, prs = rest.Mix(t.Color.FgPrimary, .08), rest.Mix(style.RGB(0, 0, 0), .12)
				}
				return design.TactileSolidVariantTokens(rest, hov, prs, solidContrastFg(rest), dark)
			}
			hTok, vt := solidTok(pick(opts.action == "stop", design.StateDanger, design.StateSuccess)), design.TactileSecondaryTokens(dark)
			setIf(&vt, opts.action == "stop", solidTok(opts.kind))
			setIf(&vt, opts.action != "stop" && opts.kind == design.StateDanger, design.TactileLightTintedTokens(scale.SubtleBg, scale.SubtleBg, scale.SubtleBg, scale.Border, scale.Border, scale.Border, scale.Fg, dark))
			vt.Hover, vt.Pressed = hTok.Hover, hTok.Pressed
			fg, _, _, _ = applyTactileButtonMaterial(b, vt, design.TactileButtonMetricsFor(design.SizeMD))
			b.Style(style.Radius(t.Radius.Full), style.FocusVisible(style.Background(vt.Hover.FaceFrom), style.TextColor(vt.Hover.Label)))
			iconFg, hoverFg = pick(opts.action != "stop" && opts.kind != design.StateDanger, t.Color.Success.Fg, fg), vt.Hover.Label
		}
		b.Children(func() {
			hCenter(t.Space.Rel.Atomic, func() {
				centerBox(12, 12, func() {
					switch {
					case showSpinner:
						design.DotLoader(dots.PatternSpinner, 12, iconFg, trf("engine.action.in_progress", "action", opts.actionLabel))
					case opts.action == "stop" && opts.disabled:
						ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.Background(iconFg))
					case opts.action == "stop":
						ui.Box().Style(style.Width(8), style.Height(8), style.Radius(2), style.Background(iconFg), style.GroupHover(style.Background(hoverFg)), style.GroupPressed(style.Background(hoverFg)))
					default:
						el := design.Icon(remixicon.Play).Style(style.Width(11), style.Height(11), style.TextColor(iconFg))
						callIf(!opts.disabled, func() { el.Style(hoverPressFg(hoverFg)...) })
					}
				})
				txt := ui.Text(func() string {
					return pick(!opts.disabled && (hoveredSig.Get() || pressedSig.Get() || b.FocusVisible()), actionText, opts.statusText)
				}).Style(style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(fg), style.SingleLine(true))
				callIf(!opts.disabled, func() { txt.Style(hoverPressFg(hoverFg)...) })
			}).Style(style.Justify(style.Center))
		})
		return b
	})
}
func (s *viewState) engineStatusPanel(runActive bool, close func()) {
	t, st := design.TokensOf(), s.engineState
	family, adapter, execName, modelRaw, ctxSize, candRaw := st.Family, st.Adapter, displayName(st.Executable), st.Model, st.ContextSize, st.Candidate
	isActive := st.State == "starting" || st.State == "running" || st.State == "stopping"
	isIdle := !isActive && st.State != "orphaned"
	if !engineLocked(st.State) && st.State != "orphaned" {
		pending := s.managedEngineCandidate()
		candRaw = cmp.Or(candRaw, pending)
		if (s.startup.Family != "" || s.startup.Adapter != "" || s.startup.Path != "" || s.startup.ModelPath != "" || s.startup.ContextSize > 0) && (s.candidate == "" || pending == "" || s.candidate == pending) {
			family, adapter, modelRaw = cmp.Or(family, s.startup.Family), cmp.Or(adapter, s.startup.Adapter), cmp.Or(modelRaw, s.startup.ModelPath)
			setIf(&execName, execName == "" && s.startup.Path != "", displayName(s.startup.Path))
			setIf(&ctxSize, ctxSize <= 0, s.startup.ContextSize)
		}
		family, modelRaw = cmp.Or(family, derefOr(s.selectedEngineAsset()).Family), cmp.Or(modelRaw, s.model)
	}
	famTitle := engineFamilyTitle(family, adapter)
	engParts := nonEmptyStrings(famTitle, pick(execName != "" && execName != famTitle, execName, ""))
	pushIf(&engParts, len(engParts) == 0 && !engineLocked(st.State) && st.State != "orphaned" && s.engine != "", s.engine)
	var items []factGridItem
	pushIf(&items, len(engParts) > 0, factGridItem{Label: l10n.TR("common.engine"), Value: strings.Join(engParts, " · ")})
	pushIf(&items, displayName(modelRaw) != "", factGridItem{Label: l10n.TR("common.model"), Value: displayName(modelRaw)})
	ctxStr := formatContextTokens(ctxSize)
	pushIf(&items, ctxStr != "" && st.Pid > 0, factGridItem{Label: l10n.TR("common.params"), Value: l10n.TRf("engine.info.context_pid", "context", ctxStr, "pid", fmt.Sprintf("%d", st.Pid)), Monospace: true})
	pushIf(&items, ctxStr != "" && st.Pid <= 0, factGridItem{Label: l10n.TR("common.context"), Value: ctxStr, Monospace: true})
	pushIf(&items, ctxStr == "" && st.Pid > 0, factGridItem{Label: l10n.TR("engine.info.process"), Value: fmt.Sprintf("PID %d", st.Pid), Monospace: true})
	pushIf(&items, st.Origin == core.EngineOriginStandalone, factGridItem{Label: l10n.TR("common.source"), Value: engineOriginLabel(st.Origin)})
	pushIf(&items, st.Origin != core.EngineOriginStandalone && candRaw != "", factGridItem{Label: l10n.TR("engine.info.config"), Value: displayName(candRaw)})
	label := cmp.Or(st.State, "stopped")
	kind, statusText := engineStateKind(label), stateLabel(label)
	scale := design.StateScale(kind)
	var action *engineHeaderActionOptions
	var onClick func()
	switch {
	case isActive:
		stopDis := !s.stopEnabled(true, runActive)
		action = &engineHeaderActionOptions{statusText: statusText, actionLabel: tr("shell.header.stop_engine.label"), kind: kind, action: "stop", busy: st.State == "stopping", disabled: stopDis, tooltip: tr(pick(!stopDis, "engine.tooltip.click_stop", pick(runActive, "engine.tooltip.stop_busy_run", "engine.tooltip.stopping")))}
		onClick = s.act(func() {
			s.pendingDestructive = s.destructiveRequestFor(destructiveOption{kind: destructiveStopEngine, id: "header"})
			close()
		})
	case st.State == "orphaned":
	case st.Origin == core.EngineOriginStandalone:
		isRetry, target, ok := st.State == "failed", core.ModelAsset{}, false
		target, ok = s.headerStandaloneModel()
		prep, blockReason := ok && s.standalone.isPreparing(target.Name), s.standaloneStartBlockReason()
		action = &engineHeaderActionOptions{statusText: statusText, actionLabel: tr(pick(isRetry, "common.retry", "engine.action.start")), kind: kind, action: "start", busy: prep, disabled: blockReason != "" || s.serveProbing || s.busy || prep, tooltip: cmp.Or(blockReason, tr("engine.tooltip.click_start"))}
		onClick = s.act(func() { s.openStandaloneFromHeader(isRetry); close() })
	default:
		startDis := !s.canStartManagedEngine()
		action = &engineHeaderActionOptions{statusText: statusText, actionLabel: tr("engine.action.start"), kind: kind, action: "start", busy: s.actionBusy("start-engine"), disabled: startDis, tooltip: tr(pick(s.managedEngineCandidate() == "", "engine.tooltip.need_candidate", pick(startDis, "engine.tooltip.cannot_start", "engine.tooltip.click_start")))}
		onClick = s.act(s.startManagedEngine)
	}
	openLogBtn := func() {
		outlineIconButton(remixicon.FileText, tr("common.action.open_log")).OnClick(func() { s.openEngineCardLog(st.LogPath) })
	}
	ui.Column().Key("engine-status-panel").Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
		hCenter(t.Space.Rel.Tight, func() {
			centerBox(30, 30, func() { decorIcon(remixicon.Server, 15, scale.Fg) }).Style(style.Radius(t.Radius.Control), style.Background(scale.SubtleBg), style.BorderWidth(1), style.BorderColor(pick(currentPreferences().HighContrast, scale.Border, scale.Solid.Alpha(.16))))
			heading(tr("engine.card.title"), 3).Style(style.Grow(1), style.MinWidth(0))
			if action != nil {
				btn := engineHeaderActionButton(*action)
				callIf(onClick != nil, func() { btn.OnClick(onClick) })
			} else {
				hCenter(t.Space.Rel.Atomic, func() {
					statusDot(6, kind)
					ui.Text(statusText).Style(style.FontSize(t.Type.Caption), style.TextColor(scale.Fg), style.SingleLine(true))
				}).Style(style.MinWidth(engineStatusPillMinWidth()), style.MinHeight(t.Control.SM), style.Justify(style.Center), style.Padding(0, t.Space.Inset.ControlCompact), style.Radius(t.Radius.Full), style.Background(scale.SubtleBg), style.BorderWidth(1), style.BorderColor(pick(currentPreferences().HighContrast, scale.Border, scale.Solid.Alpha(.18)))).Label(statusText)
			}
		}).Key("engine-card-header").Style(style.Width(style.Fill), siblingPositionTransition())
		collapseReveal("engine-status-kv", len(items) > 0, t.Space.Rel.Atomic, func() {
			var kvTr style.Attr
			if design.MotionAnimated() {
				k := design.MotionAccordion
				kvTr = ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: max(k.Dur(k.Tokens().Duration), time.Millisecond), Ease: design.MotionEaseOut}, Height: true, Position: true})
			}
			well := cardInsetWell(ui.Column().Key("engine-status-kv-box").Style(style.Width(style.Fill), style.MinWidth(0), style.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface), kvTr))
			well.Children(func() {
				withContainerWidthHint(max(float32(160), containerWidth(well, 0)-t.Space.Inset.Surface*2), func() { factGrid(items, factGridOptions{MaxCols: 2, MinColWidth: 132}) })
			})
		})
		collapseReveal("engine-status-endpoint", st.Endpoint != "", t.Space.Rel.Atomic, func() {
			uiURL, canOpen, disabledReason := engineWebUIInfo(st)
			validURL, hasLoopback := validLoopbackURL(st.Endpoint)
			rowMinH := max(t.Control.SM, max(captionLineHeight(), shellLabelLineHeight()+t.Space.Rel.Atomic)+t.Space.Inset.NestedY)
			hRow(t.Space.Rel.Atomic, func() {
				if canOpen {
					linkBtn := ui.ButtonBase().Key("engine-ep-link").Style(style.Grow(1), style.MinWidth(0), style.MinHeight(rowMinH), style.Align(style.Center), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(design.ConcentricRadius(t.Radius.Inset, t.Space.Inset.ControlY)), style.Cursor(style.CursorPointer)).Label(tr("common.action.open_web_ui"))
					applyHoverPressBg(linkBtn, style.Transparent, t.Color.Info.SubtleBg, t.Color.SurfacePressed, false).Children(func() {
						hRow(t.Space.Rel.Tight, func() {
							decorIcon(remixicon.Globe, 14, t.Color.Info.Fg)
							ui.Text(uiURL).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.Info.Fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
							hShrink(t.Space.Rel.Atomic, func() {
								ui.Text(tr("common.action.open_web_ui")).Style(style.FontSize(t.Type.ShellLabel), style.FontWeight(style.Bold), style.TextColor(t.Color.Info.Fg), style.SingleLine(true))
								decorIcon(remixicon.ArrowUpRight, 12, t.Color.Info.Fg)
							}).Key("engine-ep-webui-pill").Style(style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), style.Radius(t.Radius.XS), style.Background(t.Color.Info.SubtleBg), collapseTransition())
						})
					})
					design.Tooltip(linkBtn, tr("engine.tooltip.open_webui")+"\n"+uiURL)
					linkBtn.OnClick(func() { s.openEngineWebUI(uiURL) })
				} else {
					ep := loopbackEndpoint(st.Endpoint)
					epRow := ui.Row().Key("engine-ep-plain").Style(style.Grow(1), style.MinWidth(0), style.MinHeight(rowMinH), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY)).Children(func() {
						decorIcon(remixicon.Globe, 14, t.Color.FgTertiary)
						captionNum(ep).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle().Selectable()
						callIf(disabledReason != "", func() {
							ui.Text(disabledReason).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.SingleLine(true), style.NoShrink(true))
						})
					})
					design.Tooltip(epRow, ep+pick(disabledReason != "", "\n"+disabledReason, ""))
				}
				callIf(hasLoopback, func() {
					ui.Box().Style(style.Width(1), style.Height(16), style.Background(t.Color.BorderSubtle))
					iconButton(remixicon.Copy, tr("engine.action.copy_endpoint"), design.IconButtonCompact).OnClick(func() { s.copyEngineEndpoint(validURL) })
				})
			}).Key("engine-endpoint-bar").Style(style.MinHeight(rowMinH+t.Space.Inset.NestedY+2), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Inset), style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault))
		})
		collapseReveal("engine-status-progress", st.State == "starting" || st.State == "stopping", t.Space.Rel.Atomic, func() { progressBar(-1, tr("engine.status.transitioning")) })
		collapseReveal("engine-status-active-log", isActive && st.Origin == core.EngineOriginStandalone && st.LogPath != "", t.Space.Rel.Atomic, openLogBtn)
		collapseReveal("engine-status-run-active", isActive && runActive, t.Space.Rel.Atomic, func() { secondaryCaption(tr("engine.notice.stop_after_run")) })
		collapseReveal("engine-status-orphaned", st.State == "orphaned", t.Space.Rel.Group, func() {
			noticeBanner(noticeBannerOptions{Key: "engine-status-orphan-notice", Kind: design.StateWarning, Size: bannerCompact, Message: tr("engine.notice.orphan_unconfirmed"), NoTransition: true})
			button(tr("notif.action.resolve")).Style(style.Width(style.Fill)).OnClick(s.act(func() { s.navigateTo("services", ""); close() }))
		})
		collapseReveal("engine-status-error", isIdle && st.Error != nil, t.Space.Rel.Atomic, func() { errorRecoveryBannerInReveal(st.Error, nil) })
		collapseReveal("engine-status-failed-log", isIdle && st.State == "failed" && st.LogPath != "", t.Space.Rel.Atomic, openLogBtn)
		collapseReveal("engine-status-need-candidate", isIdle && s.managedEngineCandidate() == "" && st.Origin != core.EngineOriginStandalone, t.Space.Rel.Tight, func() {
			secondaryCaption(tr("engine.notice.need_candidate"))
			button(tr("services.empty.go_benchmarks")).Style(style.Width(style.Fill)).OnClick(s.act(func() { s.openBenchmarksFlow(); close() }))
		})
	})
}
