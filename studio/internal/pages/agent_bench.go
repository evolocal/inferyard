package pages

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	st "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/agentbench"
	"inferyard/internal/community"
	"inferyard/internal/engine"
	"inferyard/internal/proxy"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	agentPreparing, agentStartingService, agentCalibrating, agentRunning, agentVerifying, agentDone agentStage = 0, 1, 2, 3, 4, 5
	agentCancelling, agentCancelled, agentFailed, agentQueued                                       agentStage = 6, 7, 8, 9
)

type (
	agentRes   = inferyard.AgentInteractionResult
	agentStage uint8
	agentTask  struct {
		nodeID, selectionModel, selectionEngine, id, model, engine, backend, startedAt, reason string
		agentID, agentVersion, scenario, reasoningMode, runDir                                 string
		context, currentTurn, primaryTurns, toolCallsCount, stoppedPhase                       int
		passedAssertions, totalAssertions                                                      int
		currentPromptTokens                                                                    int64
		lastCacheHitRate, lastTTFTMS, lastDecodeTPS                                            *float64
		stage                                                                                  agentStage
		result                                                                                 *agentRes
		turns                                                                                  []proxy.TurnRecord
		apiErr                                                                                 *bmErr
	}
	agentBenchWorkspace struct {
		selected, sweep, reading, driversLoading                 bool
		typeTab, typeTabSeen, context                            int
		agentID, driversNodeID                                   string
		driversLoaded, returnToBenchmarks                        bool
		drivers                                                  []inferyard.AgentDriverInfo
		readSeq, driversSeq                                      uint64
		current, opened                                          *agentTask
		history                                                  []*agentTask
		readError                                                string
		readErr                                                  *bmErr
		curveTable, turnsTable, assertionsTable, historyTable    pageTableState
	}
	agentConfigPanelSpec struct {
		noticeKey, reason   string
		maxCtx              *int64
		stopAction, onStart func()
		busy                bool
	}
)

var (
	agentStageKeys = [...]string{
		"agent_bench.stage.preparing",
		"agent_bench.stage.starting_service",
		"agent_bench.stage.calibrating",
		"agent_bench.stage.running",
		"agent_bench.stage.verifying",
		"agent_bench.stage.done",
		"agent_bench.stage.cancelling",
		"agent_bench.stage.cancelled",
		"agent_bench.stage.failed",
		"agent_bench.stage.queued",
	}
	agentStageWireNames = [...]string{
		"preparing", "starting_service", "calibrating", "running", "verifying",
		"done", "cancelling", "cancelled", "failed", "queued",
	}
	agentRunStates = [...]string{
		"starting", "starting", "running", "running", "running",
		"done", "cancelling", "cancelled", "failed", "starting",
	}
	agentPhaseIdx = [...]int{0, 1, 2, 3, 4, 5, 3, 3, 3, 0}
	agentStageK   = [...]bmKind{lbSAct, lbSAct, lbSAct, lbSAct, lbSAct, lbSSuc, lbSWarn, lbSWarn, lbSDng, lbSNeut}
)

func (r *agentTask) active() bool {
	return r.stage <= agentVerifying || r.stage == agentCancelling || r.stage == agentQueued
}

func (r *agentTask) label() string       { return l10n.TR(agentStageKeys[r.stage]) }
func agentBadgeKind(s agentStage) bmKind { return pick(s == agentCancelling, lbSAct, agentStageK[s]) }

func agentDriverLabel(id string) string {
	return agentDriverLabelFor(design.ContextLocale(), id)
}

func agentDriverLabelForDriver(d inferyard.AgentDriverInfo) string {
	switch strings.ToLower(strings.TrimSpace(d.ID)) {
	case "dima", "codex", "pi", "dsh":
		return agentDriverLabelFor(design.ContextLocale(), d.ID)
	default:
		return cmp.Or(strings.TrimSpace(d.DisplayName), strings.TrimSpace(d.ID), "—")
	}
}

func defaultAgentDriverID(drivers []inferyard.AgentDriverInfo) string {
	for _, d := range drivers {
		if d.Available && strings.TrimSpace(d.ID) != "" {
			return d.ID
		}
	}
	for _, d := range drivers {
		if strings.TrimSpace(d.ID) != "" {
			return d.ID
		}
	}
	if registered := agentbench.ListDrivers(); len(registered) > 0 {
		return registered[0].ID()
	}
	return "dima"
}

func registeredAgentDriverStubs() []inferyard.AgentDriverInfo {
	registered := agentbench.ListDrivers()
	out := make([]inferyard.AgentDriverInfo, 0, len(registered))
	for _, d := range registered {
		out = append(out, inferyard.AgentDriverInfo{
			ID:          d.ID(),
			DisplayName: d.DisplayName(),
		})
	}
	return out
}

func agentContextLabel(n int) string {
	return pick(n > 0, lbFmt("%gK", float64(n)/1024), "—")
}

func agentContextTierRampRange(tier int) string {
	switch tier {
	case inferyard.AgentInteractionTier128K:
		return "96K→122K"
	case inferyard.AgentInteractionTier256K:
		return "192K→244K"
	default:
		return "128K→192K"
	}
}

func isQuietAgentBenchSelectionReason(reason string) bool {
	return reason == l10n.TR("agent_bench.block.no_engine") || reason == l10n.TR("agent_bench.block.no_model")
}

func agentTurnRoleLabel(role proxy.TurnRole) string {
	switch strings.ToLower(strings.TrimSpace(string(role))) {
	case string(proxy.TurnRolePrimary):
		return tr("agent_bench.turns.role.primary")
	case string(proxy.TurnRoleAuxiliary):
		return tr("agent_bench.turns.role.auxiliary")
	case string(proxy.TurnRoleCompaction):
		return tr("agent_bench.turns.role.compaction")
	default:
		return cmp.Or(strings.TrimSpace(string(role)), "—")
	}
}

func formatAgentTTFTMS(ms *float64) string {
	if ms == nil {
		return "—"
	}
	v := *ms
	switch {
	case v >= 10000:
		return lbFmt("%.1f s", v/1000)
	case v >= 1000:
		return lbFmt("%.2f s", v/1000)
	default:
		return lbFmt("%.0f ms", v)
	}
}

func agentAssertionLabel(id string) string {
	switch strings.TrimSpace(id) {
	case "bug01_limits_fixed":
		return tr("agent_bench.assertion.bug01_limits_fixed")
	case "bug02_cache_key_stable":
		return tr("agent_bench.assertion.bug02_cache_key_stable")
	case "bug03_quota_guard_fixed":
		return tr("agent_bench.assertion.bug03_quota_guard_fixed")
	case "fix_summary_recorded":
		return tr("agent_bench.assertion.fix_summary_recorded")
	case "workspace_integrity":
		return tr("agent_bench.assertion.workspace_integrity")
	default:
		return cmp.Or(strings.TrimSpace(id), "—")
	}
}

func agentTokensKLabel(n int64) string {
	if n <= 0 {
		return "0K"
	}
	return lbFmt("%.0fK", float64(n)/1024)
}

func agentProtocolModeLabel(mode proxy.ProtocolMode) string {
	switch mode {
	case proxy.ProtocolModeNativeChat:
		return tr("agent_bench.protocol.native_chat")
	case proxy.ProtocolModeNativeResponses:
		return tr("agent_bench.protocol.native_responses")
	case proxy.ProtocolModeResponsesToChatBridge:
		return tr("agent_bench.protocol.responses_to_chat_bridge")
	default:
		return cmp.Or(string(mode), "—")
	}
}

func agentCompletionStatusLabel(status string) (string, bmKind) {
	switch status {
	case agentbench.CompletionStatusCompleted:
		return tr("agent_bench.status.completed"), lbSSuc
	case agentbench.CompletionStatusCancelled:
		return tr("agent_bench.status.cancelled"), lbSWarn
	case agentbench.CompletionStatusTimeout:
		return tr("agent_bench.status.timeout"), lbSWarn
	case agentbench.CompletionStatusContextOverflow:
		return tr("agent_bench.status.context_overflow"), lbSDng
	case agentbench.CompletionStatusToolProtocolError:
		return tr("agent_bench.status.tool_protocol_error"), lbSDng
	case agentbench.CompletionStatusTaskFailed:
		return tr("agent_bench.status.task_failed"), lbSDng
	case agentbench.CompletionStatusEngineError:
		return tr("agent_bench.status.engine_error"), lbSDng
	default:
		return cmp.Or(status, "—"), lbSNeut
	}
}

func (r *agentTask) toRunTask() bmTask {
	st, state, wire := r.startedAt, "running", ""
	emitIf(int(r.stage) < len(agentStageWireNames), func() { state, wire = agentRunStates[r.stage], agentStageWireNames[r.stage] })
	return bmTask{
		TaskId:        r.id,
		Kind:          "agent_bench",
		State:         state,
		Queued:        r.stage == agentQueued,
		ModelName:     r.model,
		EngineName:    r.engine,
		Backend:       r.backend,
		ReasoningMode: r.reasoningMode,
		StartedAt:     pick(st != "", &st, (*string)(nil)),
		RunPath:       pick(r.runDir != "", &r.runDir, (*string)(nil)),
		AgentBench: &core.AgentBenchTask{
			Model:               r.selectionModel,
			DisplayModel:        r.model,
			Engine:              r.selectionEngine,
			DisplayEngine:       r.engine,
			AgentID:             r.agentID,
			AgentVersion:        r.agentVersion,
			Scenario:            r.scenario,
			Context:             r.context,
			ReasoningMode:       r.reasoningMode,
			Stage:               wire,
			CurrentTurn:         r.currentTurn,
			PrimaryTurns:        r.primaryTurns,
			CurrentPromptTokens: r.currentPromptTokens,
			LastCacheHitRate:    r.lastCacheHitRate,
			LastTTFTMS:          r.lastTTFTMS,
			LastDecodeTPS:       r.lastDecodeTPS,
			ToolCallsCount:      r.toolCallsCount,
			PassedAssertions:    r.passedAssertions,
			TotalAssertions:     r.totalAssertions,
			RunDir:              r.runDir,
			Result:              r.result,
		},
	}
}

func (s *viewState) agentBenchCurrentFor(nid string) *agentTask {
	if s != nil && s.agentBench != nil && s.agentBench.current != nil && s.agentBench.current.nodeID == nid {
		return s.agentBench.current
	}
	return nil
}

func (s *viewState) localAgentBenchCurrent() *agentTask { return s.agentBenchCurrentFor("") }
func (s *viewState) activeAgentBenchCurrent() *agentTask {
	return s.agentBenchCurrentFor(pick(s.remoteView(), s.activeNodeID(), ""))
}

func (s *viewState) agentBenchTypeSwitch() bool {
	if s.agentBench == nil {
		return false
	}
	w, want := s.agentBench, pick(s.agentBench.sweep, 2, pick(s.agentBench.selected, 1, 0))
	upd := func() { w.selected, w.sweep, w.typeTabSeen = w.typeTab == 1, w.typeTab == 2, w.typeTab }
	lbDo(w.typeTabSeen != want, func() {
		w.typeTab, w.typeTabSeen = want, want
		emitIf(ui.Current() != nil, func() { ui.Current().Post(notifyActiveView) })
	}, func() { emitIf(w.typeTab != w.typeTabSeen, upd) })
	studioUnderlineTabs(&w.typeTab, tr("agent_bench.tab.standard"), tr("common.agent_interaction"), tr("sweep.tab"))
	return w.selected
}

func (s *viewState) refreshAgentDrivers(force bool) {
	w := s.ensureAgentBenchWorkspace()
	nid := pick(s.remoteView(), s.activeNodeID(), core.LocalNodeID)
	if !force && w.driversLoaded && w.driversNodeID == nid {
		return
	}
	if w.driversLoading && w.driversNodeID == nid && !force {
		return
	}
	var fetch func() []inferyard.AgentDriverInfo
	if s.remoteView() {
		fn := ndFn2E(s, s.nodes.detectAgentDriversFn, (*core.Service).DetectNodeAgentDrivers)
		if fn == nil {
			return
		}
		ctx := s.nodeContext()
		fetch = func() []inferyard.AgentDriverInfo {
			list, err := fn(ctx, nid)
			if err != nil {
				return nil
			}
			return list
		}
	} else {
		if s.service == nil {
			return
		}
		ctx, svc := s.ctx, s.service
		fetch = func() []inferyard.AgentDriverInfo {
			return svc.DetectAgentDrivers(ctx)
		}
	}
	apply := func(list []inferyard.AgentDriverInfo) {
		w.drivers = list
		w.driversLoaded = true
		w.driversLoading = false
		w.driversNodeID = nid
		if cur, ok := w.driverInfo(w.agentID); !ok || !cur.Available {
			w.agentID = defaultAgentDriverID(list)
		}
	}
	if s.win == nil && s.updateWindow == nil {
		apply(fetch())
		return
	}
	w.driversLoading, w.driversNodeID = true, nid
	w.driversSeq++
	seq := w.driversSeq
	go func() {
		list := fetch()
		s.updateView(func() {
			if w.driversSeq == seq {
				apply(list)
			}
		})
	}()
}

func (w *agentBenchWorkspace) driverInfo(id string) (inferyard.AgentDriverInfo, bool) {
	if w == nil {
		return inferyard.AgentDriverInfo{}, false
	}
	norm := strings.ToLower(strings.TrimSpace(id))
	for _, d := range w.drivers {
		if d.ID == norm {
			return d, true
		}
	}
	return inferyard.AgentDriverInfo{}, false
}

func (s *viewState) agentDriverAvailable(id string) bool {
	w := s.ensureAgentBenchWorkspace()
	if !w.driversLoaded {
		return true
	}
	if info, ok := w.driverInfo(id); ok {
		return info.Available
	}
	return false
}

func agentDriverSegmentedControl(name string, selected *string, options []design.NativeSelectOption[string]) ui.Element {
	if len(options) == 0 {
		return ui.Element{}
	}
	selSig := bindSignal(selected, true)
	indexFor := func(val string) int {
		return max(0, slices.IndexFunc(options, func(o design.NativeSelectOption[string]) bool { return o.Value == val }))
	}
	idx := indexFor(selSig.Peek())
	idxSig := ui.NewSignal(idx)
	watchChanges(selSig.Get, func(val, _ string) {
		if next := indexFor(val); idxSig.Peek() != next {
			idxSig.Set(next)
		}
	})
	watchChanges(idxSig.Get, func(i, _ int) {
		emitIf(i >= 0 && i < len(options) && !options[i].Disabled && selSig.Peek() != options[i].Value, func() { selSig.Set(options[i].Value) })
	})
	t := design.TokensOf()
	var trackEl, activeEl ui.Element
	_, _, itemRadius, segHeight, trackAttr := segmentedTrackMetrics()
	stripHost := horizontalFadeStrip("seg-agent-"+name, fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
		seg := ui.SegmentedBase(idxSig)
		trackEl = seg.Group
		seg.Group.Style(trackAttr).Label(name).Children(func() {
			for i, o := range options {
				segEl := seg.Segment()
				guardElementPress(segEl)
				numOpt := hasDigit(o.Label)
				boldW := cachedMeasureTextWidth(o.Label, t.Type.Body, 600, numOpt)
				minW := float32(math.Ceil(float64(boldW))) + 14 + t.Space.Rel.Atomic + t.Space.Inset.ControlX*2 + 2
				segEl.Style(noShrink, centerXY, st.MinWidth(minW), st.MinHeight(segHeight),
					st.Padding(0, t.Space.Inset.ControlX), st.Radius(itemRadius), st.FontWeight(500), st.TextColor(t.Color.FgSecondary), st.Checked(st.FontWeight(600), st.TextColor(t.Color.FgPrimary))).
					Label(o.Label).Disabled(o.Disabled)
				applySegmentedItemBg(segEl, i == idx, o.Disabled)
				opt := o
				segEl.Children(func() {
					hCenter(t.Space.Rel.Atomic, func() {
						renderAgentBrandIcon(opt.Value, 14, t.Color.FgPrimary)
						ui.Text(opt.Label).Style(st.SingleLine(true), styleIf(numOpt, st.FontFeatures("tnum")))
					})
				})
				emitIf(i == idx, func() { activeEl = segEl })
			}
		})
	})
	ensureSelectedVisible(stripHost, trackEl, activeEl, "seg-agent-last", idx)
	return stripHost
}

func (s *viewState) renderAgentBenchConfigPanel(spec agentConfigPanelSpec) {
	t, w := lbTok(), s.ensureAgentBenchWorkspace()
	s.refreshAgentDrivers(false)
	col, cs, rel := t.Color, t.Type.Caption, t.Space.Rel

	// Coding Agent selector (dynamic from detected or registered drivers) + live status badge + redetect button.
	drivers := w.drivers
	if len(drivers) == 0 {
		drivers = registeredAgentDriverStubs()
	}
	agentOpts := make([]design.NativeSelectOption[string], 0, len(drivers))
	for _, d := range drivers {
		if strings.TrimSpace(d.ID) == "" {
			continue
		}
		agentOpts = append(agentOpts, design.NativeSelectOption[string]{
			Value: d.ID,
			Label: agentDriverLabelForDriver(d),
		})
	}
	if len(agentOpts) > 0 && !slices.ContainsFunc(agentOpts, func(o design.NativeSelectOption[string]) bool { return o.Value == w.agentID }) {
		w.agentID = defaultAgentDriverID(drivers)
	}
	fieldWithOptionalStableHint(tr("agent_bench.select.agent_driver"), "", false, func() {
		vStack(rel.Atomic, func() {
			hWrapCenter(rel.Tight, func() {
				agentDriverSegmentedControl(tr("agent_bench.select.agent_driver"), &w.agentID, agentOpts)
				if info, ok := w.driverInfo(w.agentID); ok {
					if info.Available {
						smBadge(trf("agent_bench.agent.installed", "version", cmp.Or(info.Version, "ok")), lbSSuc, badgeSoft)
					} else {
						smBadge(tr("agent_bench.agent.missing"), lbSWarn, badgeSoft)
					}
				}
				refreshIconButton(tr("agent_bench.agent.refresh"), w.driversLoading).Disabled(w.driversLoading).OnClick(s.lbN(func() { s.refreshAgentDrivers(true) }))
			})
			if info, ok := w.driverInfo(w.agentID); w.driversLoaded && (!ok || !info.Available) {
				lbl := agentDriverLabel(w.agentID)
				if ok {
					lbl = agentDriverLabelForDriver(info)
				}
				compactNotice(lbSWarn, trf("agent_bench.agent.missing_hint", "agent", lbl))
			}
		})
	})

	// Context tier selector: 128K / 200K (Default) / 256K.
	agentContextTierField(&w.context, spec.maxCtx)

	spTxt := trf("agent_bench.select.spec_summary", "range", agentContextTierRampRange(w.context))
	hWrap(rel.Tight, func() {
		svgGlyph(remixicon.Code, 14, col.FgSecondary)
		prettyText(spTxt).Style(st.FontSize(cs), st.TextColor(col.FgSecondary), lbTnum)
	})

	showNotice := spec.stopAction != nil || (spec.reason != "" && !isQuietAgentBenchSelectionReason(spec.reason))
	collapseReveal(spec.noticeKey, showNotice, 0, func() { lbNotice(spec.noticeKey+"-notice", lbSWarn, spec.reason, spec.stopAction) })
	s.renderBenchmarkProcessInterference(spec.noticeKey+"-process-interference", true)
	stLbl := tr("agent_bench.action.start")
	lbRow(func() { primaryActionButton(stLbl, spec.busy).Disabled(spec.reason != "").OnClick(spec.onStart) }, lbFill, st.Justify(st.End), st.Align(st.Center))
}

func (s *viewState) agentBenchSelection() bool {
	if s.agentBench != nil && s.agentBench.selected {
		m, _ := s.findModelAsset(s.model)
		reason := s.agentBenchStartBlockReason()
		s.renderAgentBenchConfigPanel(agentConfigPanelSpec{
			noticeKey:  "agent-select-notice",
			maxCtx:     m.ContextLength,
			reason:     reason,
			stopAction: s.agentBenchConfigNoticeAction(reason),
			onStart:    s.lbN(s.startAgentBench),
		})
		return true
	}
	return false
}

func (s *viewState) engineSupportsAgentBench(engName string) bool {
	eng, ok := s.findEngineAsset(engName)
	if !ok {
		return false
	}
	fam := engine.CanonicalID(cmp.Or(eng.Family, pick(eng.Kind != "local_installation", "llama-cpp", "")))
	caps, has := engine.CapabilitiesOf(fam)
	return has && caps.SupportsAgentBench
}

func (s *viewState) agentBenchStartBlockReason() string {
	checks := [8]bool{
		s.environmentMissing(),
		!s.preflightReady(),
		s.newTaskPending,
		s.busy,
		s.running() != nil,
		s.engine == "",
		s.engineState.State == "orphaned",
		engineLocked(s.engineState.State) && !s.standaloneRunningForBenchmarkConflict(),
	}
	keys := [8]string{
		"agent_bench.block.env_missing",
		"agent_bench.block.preflight",
		"agent_bench.block.prev_task",
		"agent_bench.block.busy",
		"agent_bench.block.running",
		"agent_bench.block.no_engine",
		"agent_bench.block.orphaned",
		"agent_bench.block.engine_locked",
	}
	if i := slices.Index(checks[:], true); i >= 0 {
		return l10n.TR(keys[i])
	}
	if !s.engineSupportsAgentBench(s.engine) {
		return l10n.TR("agent_bench.block.engine_unsupported")
	}
	if e := s.eligibility(s.engine); s.checks.Supported && e.State != core.EngineCheckEligible {
		return pick(e.State == core.EngineCheckChecking, l10n.TR("agent_bench.block.checking"),
			pick(e.State == core.EngineCheckIneligible, l10n.TRf("agent_bench.block.ineligible", "reason", human(e.Reason)), l10n.TR("agent_bench.block.unverified")))
	}
	if len(s.compatibleModelsForSelectedEngine()) == 0 || s.model == "" {
		return l10n.TR(pick(s.model == "" && len(s.compatibleModelsForSelectedEngine()) > 0, "agent_bench.block.no_model", "dashboard.candidate.no_compatible_models_hint"))
	}
	m, ok := s.findModelAsset(s.model)
	if !ok || !m.Available || !s.compatibleModel(m) {
		return l10n.TR("engine.local.error.format_mismatch")
	}
	w := s.ensureAgentBenchWorkspace()
	if m.ContextLength != nil && *m.ContextLength > 0 && *m.ContextLength < int64(w.context) {
		return l10n.TRf("agent_bench.block.model_context_short", "max", lbFmt("%g", float64(*m.ContextLength)/1024), "target", w.context/1024)
	}
	if !s.agentDriverAvailable(w.agentID) {
		return l10n.TR("agent_bench.block.agent_missing")
	}
	return ""
}

func agentWorkflowSteps(current int, failed bool, r *agentTask) ([]design.WorkflowStepItem, string, design.StateKind) {
	stepText, stepKind := workflowStepMeta(current, 5, failed)
	var prepSum, runSum string
	if r != nil {
		prepSum = fmt.Sprintf("%s · %s", r.model, agentContextLabel(r.context))
		if r.currentTurn > 0 || r.primaryTurns > 0 {
			runSum = trf("agent_bench.live.turns", "turn", max(r.currentTurn, r.primaryTurns), "primary", r.primaryTurns)
		}
	}
	return []design.WorkflowStepItem{
		{Label: tr("agent_bench.step.prepare"), Summary: prepSum},
		{Label: tr("agent_bench.step.start_service")},
		{Label: tr("agent_bench.step.calibrate")},
		{Label: tr("agent_bench.step.run"), Summary: runSum},
		{Label: tr("agent_bench.step.verify")},
	}, stepText, stepKind
}

func (s *viewState) agentBenchTaskView() {
	t, r := lbTok(), s.agentBench.current
	rel, col := t.Space.Rel, t.Color
	cur := pick((r.stage == agentFailed || r.stage == agentCancelled) && r.stoppedPhase > 0, r.stoppedPhase-1, agentPhaseIdx[r.stage])
	steps, stepCnt, stepKind := agentWorkflowSteps(cur, r.stage == agentFailed, r)
	stepKind = pick(r.stage == agentCancelled, lbSWarn, stepKind)
	stKind := agentStageK[r.stage]
	stMinW := bmBadgeMinW(lbMap(agentStageKeys[:], tr)...)

	depthRatio := -1.0
	if r.context > 0 && r.currentPromptTokens > 0 {
		depthRatio = min(1.0, max(0.0, float64(r.currentPromptTokens)/float64(r.context)))
	}
	if r.stage == agentDone {
		depthRatio = 1.0
	}
	pct := 0
	if depthRatio >= 0 {
		pct = min(100, max(0, int(depthRatio*100)))
	}

	elapsedSig, elapsedStatic := (*ui.Signal[string])(nil), ""
	emitIf(r.active() && r.startedAt != "", func() { elapsedSig, elapsedStatic = s.taskElapsedSignal(r.startedAt, "· ") })

	cancelOpt := destructiveOption{
		kind: destructiveCancelRun, id: r.id,
		label: tr("agent_bench.cancel.label"), confirmLabel: tr("agent_bench.cancel.confirm"),
		prompt: tr("agent_bench.cancel.prompt"), disabled: !r.active() || r.stage == agentCancelling,
	}
	onCancel := s.lbN(func() {
		if w := s.agentBench; w != nil && w.current != nil {
			id, nid, msg := w.current.id, w.current.nodeID, l10n.TR("agent_bench.toast.cancel_requested")
			lbDo(nid != "", func() { s.cancelRemoteAgentBench(nid, id) }, func() { s.work(func() (string, *bmErr) { _, e := s.service.CancelRun(id); return msg, e }) })
		}
	})

	hdr := func() {
		hWrapCenter(rel.Group, func() {
			modelIconBox(s.modelIconHint(r.model), 36, t.Radius.Control)
			vGrow(rel.Atomic, func() {
				hWrapCenter(rel.Tight, func() {
					balancedText(lbFmt("%s · %s · %s", r.model, r.engine, agentContextLabel(r.context))).Style(st.FontWeight(st.Bold), st.FontSize(t.Type.Body), lbTnum, st.TextColor(col.FgPrimary), lbMin0)
					agentDriverBadge(r.agentID, agentDriverLabel(r.agentID), lbSInfo)
					computeBackendBadge(s.agentBenchTaskBackend(r))
					inlineBadge(tr(agentStageKeys[r.stage]), stKind, badgeOptions{Size: design.SizeSM, Style: pick(r.active(), badgeDot, badgeSoft), Live: r.active()}).Style(st.MinWidth(stMinW))
				})
				hWrapCenter(rel.Tight, func() {
					captionNum(joinNonEmptyParts(tr("common.agent_interaction"), r.scenario, r.id))
				})
			})
			smB, act := badgeOptions{Size: design.SizeSM}, s.dangerIconDestructiveAction
			hShrink(rel.Tight, func() { inlineBadge(stepCnt, stepKind, smB); act(remixicon.Square, cancelOpt, onCancel) })
		}).Key("agent-target-card")
	}

	body := func(embedBar bool) {
		stFg := t.State.ForKind(stKind)
		turnTxt := trf("agent_bench.live.turns", "turn", max(r.currentTurn, r.primaryTurns), "primary", r.primaryTurns)
		depthTxt := trf("agent_bench.live.depth", "current", agentTokensKLabel(r.currentPromptTokens), "target", agentContextLabel(r.context))
		hWrapCenter(rel.Tight, func() {
			emitIf(r.active() && r.stage != agentQueued, func() {
				centeredSlot(15, 15, func() {
					switch r.stage {
					case agentRunning:
						design.DotEqualizer("agent-run-eq-"+r.id, 15, col.Active.Solid, "")
					case agentCancelling:
						design.DotLoader(dots.PatternPulse, 14, col.Active.Solid, "")
					default:
						design.DotLoader(dots.PatternOrbit, 14, col.Active.Solid, "")
					}
				})
			})
			lbT(turnTxt, st.FontWeight(st.Bold), lbTnum, lbNoShr, lb1Line)
			tertiaryCaption("·").Style(lbNoShr, lb1Line)
			lbT(depthTxt, lbTnum, lbNoShr, lb1Line, st.TextColor(col.FgSecondary))
			elBox := pick(elapsedSig != nil, func() { captionNumSignal(elapsedSig).Style(lb1Line) }, func() { emitIf(elapsedStatic != "", func() { captionNum(elapsedStatic).Style(lb1Line) }) })
			lbBox(elBox, st.MinWidth(elapsedPillMinWidth()+tabularSampleWidth("· ", t.Type.Caption, 400)))
			emitIf(embedBar && depthRatio >= 0, func() {
				ui.Spacer()
				ui.Textf("%d%%", pct).Style(st.FontWeight(st.Bold), st.FontSize(t.Type.Section), lbTnum, st.TextColor(stFg), lb1Line)
			})
		}).Key("agent-elapsed-" + r.id)
		emitIf(embedBar, func() { progressBar(depthRatio, tr("agent_bench.task.progress_bar_label")) })

		// Live telemetry strip: cache hit rate, warm TTFT, decode tok/s, tool calls.
		var livePills []string
		if r.lastCacheHitRate != nil {
			livePills = append(livePills, trf("agent_bench.live.cache_hit", "pct", lbFmt("%.1f", *r.lastCacheHitRate*100)))
		}
		if r.lastTTFTMS != nil {
			livePills = append(livePills, trf("agent_bench.live.warm_ttft", "ms", lbFmt("%.0f", *r.lastTTFTMS)))
		}
		if r.lastDecodeTPS != nil {
			livePills = append(livePills, trf("agent_bench.live.decode", "tps", lbFmt("%.1f", *r.lastDecodeTPS)))
		}
		if r.toolCallsCount > 0 {
			livePills = append(livePills, trf("agent_bench.live.tool_calls", "count", r.toolCallsCount))
		}
		if len(livePills) > 0 {
			hWrapCenter(rel.Tight, func() {
				for _, txt := range livePills {
					smBadge(txt, lbSNeut, badgeOutline)
				}
			})
		}

		rsnSpec := errorRecoveryBannerSpec{customHeadline: r.reason, targetNodeID: r.nodeID, err: r.apiErr}
		collapseReveal("agent-reason-"+r.id, r.apiErr != nil || r.reason != "", 0, pick(r.apiErr != nil, func() { renderErrorRecoveryBanner(rsnSpec) }, func() { lbNotice("agent-reason-notice-"+r.id, lbSWarn, r.reason, nil) }))
		collapseReveal("agent-actions-"+r.id, !r.active(), rel.Group, func() {
			design.TooltipGroup(ui.Row().Style(lbFill, st.Justify(st.End), st.Wrap(true), st.Align(st.Center), st.Gap(rel.Tight)), func() {
				outlineIconButton(remixicon.RotateCw, tr("agent_bench.action.new_with_combo")).Disabled(s.busy).OnClick(s.lbN(func() { s.newAgentBenchTask(r) }))
				primaryIconButton(remixicon.Eye, tr("agent_bench.action.view_result")).OnClick(s.lbN(func() { s.openAgentBench(r.id) }))
			})
		})
	}

	pipelineCard(design.PipelineCardOptions{
		Key: "agent-task-card", Steps: steps, Current: cur, Failed: r.stage == agentFailed,
		RowLabel: tr("agent_bench.task.progress_card"), StepCount: stepCnt, StepKind: stepKind,
		Progress: design.WorkflowProgressInfo{
			Active: true, Static: !r.active() || r.stage == agentCancelling,
			Value: depthRatio, PercentLabel: pick(depthRatio >= 0, lbFmt("%d%%", pct), ""),
			AriaLabel: tr("agent_bench.task.progress_bar_label"),
		},
		Header: hdr, Body: body,
	})
}

func (s *viewState) newAgentBenchTask(r *agentTask) {
	eng, engOK := s.findEngineAsset(r.selectionEngine)
	mod, modOK := s.findModelAsset(r.selectionModel)
	if r.selectionModel == "" || r.selectionEngine == "" || !engOK || !s.isBenchmarkEngineUsable(eng.Name) || !modOK || !mod.Available || !s.compatibleBenchmarkEngineForView(mod, eng) {
		s.failure = &bmErr{Code: "agent_bench_assets_unavailable", Message: l10n.TR("agent_bench.error.assets_unavailable")}
	} else {
		s.newBenchmarkWithSelection(eng.Name, mod.Name)
		w := s.ensureAgentBenchWorkspace()
		w.selected, w.sweep, w.typeTab, w.typeTabSeen = true, false, 1, 1
		if inferyard.ValidAgentContextTier(r.context) {
			w.context = r.context
		}
		if r.agentID != "" {
			w.agentID = r.agentID
		}
	}
}

func (s *viewState) openNewAgentBench() {
	if s.remoteView() {
		if !s.activeNode().Online || s.busy {
			return
		}
		s.closeOpenedReport()
		s.openRemoteNewBenchmark()
		w := s.ensureAgentBenchWorkspace()
		w.selected, w.sweep, w.typeTab, w.typeTabSeen = true, false, 1, 1
		s.navigateTo("benchmarks", "")
		return
	}
	if s.newTaskEntryHint() != "" {
		return
	}
	s.closeOpenedReport()
	s.newBenchmark()
	w := s.ensureAgentBenchWorkspace()
	w.selected, w.sweep, w.typeTab, w.typeTabSeen = true, false, 1, 1
}

func (s *viewState) openAgentBench(id string) {
	if w := s.agentBench; w != nil {
		fromBenchmarks := canonicalPageID(s.selected) == "benchmarks" || (w.opened != nil && w.opened.id == id && w.returnToBenchmarks)
		i := lbIdx(w.history, func(r *agentTask) bool { return r != nil && r.id == id })
		sel := pick(i >= 0, func() *agentTask { return w.history[i] }, func() *agentTask {
			return pick(w.current != nil && w.current.id == id, w.current, (*agentTask)(nil))
		})()
		if sel != nil && sel.nodeID != "" {
			w.returnToBenchmarks = fromBenchmarks
			s.openRemoteAgentBenchTask(sel)
		} else if sel != nil && s.service != nil {
			w.returnToBenchmarks = fromBenchmarks
			s.closeOpenedReport()
			s.selected, s.reportsTab = "reports", reportsTabAgentBench
			ctx, svc, tid := s.ctx, s.service, sel.id
			s.loadAgentBenchTaskAsync(sel, func() (agentRes, []proxy.TurnRecord, *bmErr) {
				res, err := svc.ReadAgentBench(ctx, tid)
				if err != nil {
					return agentRes{}, nil, err
				}
				turns, _ := svc.ReadAgentBenchTurns(ctx, tid)
				return res, turns, nil
			})
		}
	}
}

func preserveAgentBenchResult(prev, next *agentTask) {
	if prev != nil && next != nil {
		emitIf(prev.result != nil && next.result == nil, func() { next.result, next.turns = prev.result, prev.turns })
	}
}

func (s *viewState) loadAgentBenchTaskAsync(sel *agentTask, fetch func() (agentRes, []proxy.TurnRecord, *bmErr)) {
	w, cp := s.ensureAgentBenchWorkspace(), *sel
	cp.result, cp.turns, w.opened, w.readError, w.readErr = nil, nil, &cp, "", nil
	apply := func(res agentRes, turns []proxy.TurnRecord, e *bmErr) {
		w.reading = false
		if e != nil {
			ec := *e
			w.readErr, w.readError = &ec, formatAgentBenchErrorText(e)
			return
		}
		resCopy := res
		cp.result, cp.turns, w.readErr = &resCopy, turns, nil
		if res.Model != nil && res.Model.DisplayName != "" {
			cp.model = res.Model.DisplayName
		}
		if res.Engine != nil {
			if disp := core.FormatAgentBenchEngineDisplay(res.Engine.Adapter, res.Engine.Release); disp != "" {
				rel := strings.TrimSpace(res.Engine.Release)
				if rel != "" && !strings.EqualFold(rel, "unknown") {
					cp.engine = disp
				} else if strings.TrimSpace(cp.engine) == "" || strings.EqualFold(strings.TrimSpace(cp.engine), "unknown") {
					cp.engine = disp
				}
			}
		}
		if res.Agent != nil {
			cp.agentID = cmp.Or(res.Agent.ID, cp.agentID)
			cp.agentVersion = cmp.Or(res.Agent.Version, cp.agentVersion)
		}
		if res.Scenario != nil {
			cp.scenario = cmp.Or(res.Scenario.ID, cp.scenario)
			if res.Scenario.ContextTier > 0 {
				cp.context = int(res.Scenario.ContextTier)
			}
		}
		if res.Verification != nil && res.Verification.TotalCount > 0 {
			cp.passedAssertions = res.Verification.PassedCount
			cp.totalAssertions = res.Verification.TotalCount
		}
		w.opened = &cp
	}
	if s.win == nil && s.updateWindow == nil {
		apply(fetch())
	} else {
		w.readSeq, w.reading = w.readSeq+1, true
		seq := w.readSeq
		go func() {
			res, turns, e := fetch()
			s.updateView(func() { emitIf(w.opened != nil && w.opened.id == cp.id && w.readSeq == seq, func() { apply(res, turns, e) }) })
		}()
	}
}

func (s *viewState) startAgentBench() {
	if w := s.agentBench; !s.remoteView() && w != nil && s.agentBenchStartBlockReason() == "" && inferyard.ValidAgentContextTier(w.context) && s.guardStandaloneForBenchmark(s.startAgentBench) {
		req := core.StartAgentBenchRequest{
			Model:         s.model,
			Engine:        s.engine,
			AgentID:       cmp.Or(w.agentID, defaultAgentDriverID(w.drivers)),
			Context:       w.context,
			Scenario:      inferyard.AgentInteractionDefaultScenario,
			ReasoningMode: "off",
			Repeats:       1,
		}
		set := func(at *agentTask) { s.agentBench.current, s.agentBench.opened, s.benchFlowOpen = at, nil, true }
		s.work(func() (string, *bmErr) {
			tk, e := s.service.StartAgentBench(req)
			emitIf(e == nil, func() { at := agentBenchFromTask(tk); s.updateViewIfActive(func() { set(at) }) })
			return "", e
		})
	}
}

func agentBenchFromTask(t bmTask) *agentTask {
	r := &agentTask{id: t.TaskId, stage: agentFailed}
	if v := t.AgentBench; v == nil {
		r.reason = l10n.TR("agent_bench.error.record_corrupted")
	} else {
		r.selectionModel, r.selectionEngine = v.Model, v.Engine
		r.model = cmp.Or(v.DisplayModel, v.Model, t.ModelName, l10n.TR("agent_bench.error.model_missing"))
		r.engine = cmp.Or(core.FormatAgentBenchEngineDisplay(v.Engine, v.DisplayEngine), core.FormatAgentBenchEngineDisplay(t.EngineFamily, t.EngineName), l10n.TR("agent_bench.error.engine_missing"))
		r.backend = core.NormalizeComputeBackend(t.Backend)
		r.startedAt = emptyText(t.StartedAt)
		r.agentID = cmp.Or(v.AgentID, defaultAgentDriverID(nil))
		r.agentVersion = v.AgentVersion
		r.scenario = cmp.Or(v.Scenario, inferyard.AgentInteractionDefaultScenario)
		r.context = v.Context
		r.reasoningMode = cmp.Or(v.ReasoningMode, t.ReasoningMode)
		r.runDir = cmp.Or(v.RunDir, emptyText(t.RunPath))
		r.currentTurn = v.CurrentTurn
		r.primaryTurns = v.PrimaryTurns
		r.currentPromptTokens = v.CurrentPromptTokens
		r.lastCacheHitRate = v.LastCacheHitRate
		r.lastTTFTMS = v.LastTTFTMS
		r.lastDecodeTPS = v.LastDecodeTPS
		r.toolCallsCount = v.ToolCallsCount
		r.passedAssertions = v.PassedAssertions
		r.totalAssertions = v.TotalAssertions
		r.result = v.Result
		idx := slices.Index(agentStageWireNames[:], v.Stage)
		emitIf(idx >= 0, func() { r.stage = agentStage(idx) })
		if t.State == "cancelling" {
			r.stage = agentCancelling
		} else if t.State == "failed" || t.State == "cancelled" {
			emitIf(r.stage <= agentVerifying || r.stage == agentQueued, func() { r.stoppedPhase = agentPhaseIdx[r.stage] + 1 })
			r.stage = pick(t.State == "failed", agentFailed, agentCancelled)
		} else if t.Queued {
			r.stage = agentQueued
		}
		emitIf(t.Error != nil, func() { ec := *t.Error; r.apiErr, r.reason = &ec, formatAgentBenchErrorText(t.Error) })
	}
	return r
}

func updateLocalAgentBenchCurrent(w *agentBenchWorkspace, next *agentTask) {
	emitIf(w.current != nil && w.current.nodeID == "" && w.current.id == next.id, func() {
		preserveAgentBenchResult(w.current, next)
		w.current = next
	})
}

func (s *viewState) syncAgentBenchTasks(tasks []bmTask) {
	w, local := s.ensureAgentBenchWorkspace(), []*agentTask(nil)
	for _, tk := range tasks {
		emitIf(tk.AgentBench != nil, func() {
			r := agentBenchFromTask(tk)
			updateLocalAgentBenchCurrent(w, r)
			local = append(local, r)
		})
	}
	w.history = append(local, retainSlice(w.history, func(ex *agentTask) bool { return ex != nil && ex.nodeID != "" })...)
}

func (s *viewState) syncLiveAgentBenchCurrent(tasks []bmTask) {
	if cur := s.localAgentBenchCurrent(); cur != nil {
		i := lbIdx(tasks, func(t bmTask) bool { return t.AgentBench != nil && t.TaskId == cur.id })
		emitIf(i >= 0, func() { updateLocalAgentBenchCurrent(s.agentBench, agentBenchFromTask(tasks[i])) })
	}
}

func agentIdentity(tk *agentTask) {
	t := lbTok()
	vStack(t.Space.Rel.Atomic, func() {
		truncTextMiddle(tk.model, t.Type.Body, 700, t.Color.FgPrimary, false)
		truncTextMiddle(tk.engine, t.Type.Caption, 400, t.Color.FgSecondary, false)
	}).Style(lbMin0)
}

func agentDriverCell(tk *agentTask) {
	t := lbTok()
	hCenter(t.Space.Rel.Tight, func() {
		centeredSlot(24, 24, func() { renderAgentBrandIcon(tk.agentID, 16, t.Color.FgPrimary) })
		vStack(t.Space.Rel.Atomic, func() {
			truncTextMiddle(agentDriverLabel(tk.agentID), t.Type.Body, 600, t.Color.FgPrimary, false)
			if ver := strings.TrimSpace(tk.agentVersion); ver != "" {
				truncTextMiddle(ver, t.Type.Caption, 400, t.Color.FgSecondary, true)
			}
		}).Style(lbMin0, st.Grow(1))
	}).Style(lbMin0)
}

func agentHistoryMetricsSummary(r *agentTask) string {
	if r == nil {
		return "—"
	}
	var passStr string
	var decPtr *float64
	if r.result != nil {
		if vf := r.result.Verification; vf != nil && vf.TotalCount > 0 {
			passStr = lbFmt("%d/%d", vf.PassedCount, vf.TotalCount)
		}
		if r.result.Metrics != nil && r.result.Metrics.DecodeTPSMedian != nil {
			decPtr = r.result.Metrics.DecodeTPSMedian
		}
	}
	if passStr == "" && r.totalAssertions > 0 {
		passStr = lbFmt("%d/%d", r.passedAssertions, r.totalAssertions)
	}
	if decPtr == nil {
		decPtr = r.lastDecodeTPS
	}
	var decStr string
	if decPtr != nil {
		decStr = lbFmt("%.1f tok/s", *decPtr)
	}
	return cmp.Or(joinNonEmptyParts(passStr, decStr), "—")
}

func (s *viewState) agentBenchHistoryView() {
	if s.agentBench != nil && len(s.agentBench.history) > 0 {
		w, t, rem := s.agentBench, lbTok(), ui.Current().Theme().Rem
		sel, selID := selectedRow(&w.historyTable, len(w.history)), ""
		cols := []ui.TableColumn{
			{Title: tr("common.col.model_engine"), MinWidth: rem(20)},
			{Title: tr("agent_bench.history.col_agent"), MinWidth: rem(15)},
			numericColumnOf(ui.TableColumn{Title: tr("common.context"), MinWidth: rem(6.5)}),
			numericColumnOf(ui.TableColumn{Title: tr("agent_bench.history.col_metrics"), MinWidth: rem(13)}),
			{Title: tr("common.status"), MinWidth: rem(10)},
		}
		emitIf(sel >= 0, func() { selID = w.history[sel].id })
		canNew := (!s.remoteView() && s.newTaskEntryHint() == "") || (s.remoteView() && s.activeNode().Online && !s.busy)
		onOpen := s.lbN(func() { emitIf(selID != "", func() { s.openAgentBench(selID) }) })
		headerActs := func() {
			hCenter(t.Space.Rel.Tight, func() {
				emitIf(canNew, func() {
					leadingIconButton(design.ButtonOutline, remixicon.Plus, tr("benchmarks.action.new")).OnClick(s.lbN(s.openNewAgentBench))
				})
				leadingIconButton(lbBPrim, remixicon.Eye, tr("agent_bench.action.view_result")).Disabled(sel < 0).OnClick(onOpen)
			})
		}
		reportSectionCard(remixicon.Code, tr("agent_bench.history.card_title"), headerActs, func() {
			selectableTable(&w.historyTable, func(i int) any { return w.history[i].id }, func(i int) string { return w.history[i].id })
			insetClipBox(func() {
				pageTable(&w.historyTable, tr("agent_bench.history.table_label"), cols, len(w.history), func(row, col int) {
					r := w.history[row]
					switch col {
					case 0:
						agentIdentity(r)
					case 1:
						agentDriverCell(r)
					case 2:
						lbT(agentContextLabel(r.context), lbTnum, lb1Line)
					case 3:
						metrics := agentHistoryMetricsSummary(r)
						lbT(metrics, lbTnum, lb1Line, styleIf(metrics == "—", st.TextColor(t.Color.FgTertiary)))
					case 4:
						lbl, k := tr(agentStageKeys[r.stage]), agentBadgeKind(r.stage)
						if r.stage == agentDone {
							capTxt(lbl, t.Color.Success.Fg, lb1Line).Label(lbl)
						} else {
							inlineBadge(lbl, k, badgeOptions{Size: design.SizeSM, Style: pick(r.active(), badgeDot, badgeSoft), Live: r.active()})
						}
					}
				}).Style(st.MaxHeight(rem(4) * 6))
			})
			i := selectedRow(&w.historyTable, len(w.history))
			emitIf(i >= 0 && w.historyTable.submitted, func() { s.openAgentBench(w.history[i].id) })
		})
	}
}

func fmtFloatPtr(v *float64, format string) string {
	if v == nil {
		return "—"
	}
	return lbFmt(format, *v)
}

func fmtBytesGiBPtr(v *int64) string {
	if v == nil || *v <= 0 {
		return "—"
	}
	return lbFmt("%.1f", float64(*v)/(1<<30))
}

func (s *viewState) renderAgentBenchCommunityShare(r *agentTask) {
	if r == nil || r.nodeID != "" || r.runDir == "" || r.result == nil || !r.result.Sealed || r.result.ManifestSHA256 == nil {
		return
	}
	manifest := strings.TrimSpace(*r.result.ManifestSHA256)
	if manifest == "" {
		return
	}
	runDir := r.runDir
	engName := r.engine
	if r.result.Engine != nil && r.result.Engine.Adapter != "" {
		engName = r.result.Engine.Adapter
	}
	backend := s.agentBenchTaskBackend(r)
	hw := s.shareCardHardwareForNode(r.nodeID)
	reasoning := cmp.Or(r.reasoningMode, "off")
	src := &shareSource{
		dir:      runDir,
		runID:    r.result.RunID,
		manifest: manifest,
		service:  s.service,
		projectFn: func(vis, note string) (community.SubmissionPayload, error) {
			return community.ProjectAgentInteractionRun(runDir, community.ProjectOptions{
				Visibility:    pick(vis == "anonymous", "anonymous", "public"),
				Note:          note,
				TruncateNote:  true,
				Engine:        engName,
				Backend:       backend,
				HardwareLabel: hw,
				ReasoningMode: reasoning,
			})
		},
	}
	s.renderCommunityShare(src)
}

func (s *viewState) agentBenchResultView() {
	t, w, r := lbTok(), s.agentBench, s.agentBench.opened
	rel, col := t.Space.Rel, t.Color
	stageLbl, stageKind := tr(agentStageKeys[r.stage]), agentBadgeKind(r.stage)
	if r.result != nil && r.result.Metrics != nil && r.result.Metrics.CompletionStatus != "" {
		stageLbl, stageKind = agentCompletionStatusLabel(r.result.Metrics.CompletionStatus)
	}
	hWrap(rel.Group, func() {
		modelIconBox(s.modelIconHint(r.model), 32, t.Radius.SM)
		vGrow(rel.Atomic, func() {
			truncTextMiddle(joinNonEmptyParts(r.model, r.engine, tr("common.agent_interaction")), t.Type.Body, 700, col.FgPrimary, false).Selectable()
			hCenter(rel.Atomic, func() {
				centeredSlot(14, 14, func() { renderAgentBrandIcon(r.agentID, 14, col.FgSecondary) })
				truncText(joinNonEmptyParts(joinNonEmptyParts(agentDriverLabel(r.agentID), r.agentVersion), r.id), t.Type.Caption, 400, col.FgSecondary, true)
			}).Style(lbMin0)
		})
		computeBackendBadge(s.agentBenchTaskBackend(r))
		lbSoft(stageLbl, stageKind)
	}).Style(lbFill, st.Align(st.Center), st.Padding(t.Space.Inset.NestedY, 0))

	lbCol(func() {
		if w.reading {
			host, ct, lt := ui.Column().Key("agent-result-loading-"+r.id).Style(lbFill, st.MinHeight(260)), tr("agent_bench.result.title"), tr("agent_bench.result.loading_label")
			emitIf(delayedVisible(host, "agent-read", true), func() { host.Children(func() { skeletonCard(ct, 3, lt) }) })
			return
		}
		if w.readError != "" || w.readErr != nil {
			rLbl, cLbl := tr("agent_bench.action.retry_read"), tr("dashboard.feedback.close")
			acts := func() {
				emitIf(r != nil && r.id != "", func() { refreshIconButton(rLbl, false).OnClick(s.lbN(func() { s.openAgentBench(r.id) })) })
				outlineIconButton(remixicon.X, cLbl).OnClick(s.lbN(func() { w.readError, w.readErr = "", nil }))
			}
			lbDo(w.readErr != nil, func() { errorRecoveryBanner(w.readErr, acts) }, func() { noticeBanner(noticeBannerOptions{Kind: lbSDng, Message: w.readError, Actions: acts}) })
			return
		}
		emitIf(r.stage == agentCancelled, func() { infoBanner(tr("agent_bench.result.cancelled_notice")) })
		res := r.result
		if res == nil || res.Metrics == nil {
			return
		}
		m := res.Metrics

		// 1. Top KPI strip: Cold Prefill, Warm Feel, Long-Ctx Decode, Task & Tools, Peak Memory.
		coldSub := ""
		if m.ColdTTFTS != nil {
			coldSub = trf("agent_bench.kpi.cold_ttft_sub", "seconds", lbFmt("%.1f", *m.ColdTTFTS))
		}
		warmSub := ""
		if m.CacheHitRate != nil {
			warmSub = trf("agent_bench.kpi.warm_cache_sub", "pct", lbFmt("%.1f", *m.CacheHitRate*100))
		}
		decodeSub := trf("agent_bench.kpi.primary_turns_sub", "count", m.PrimaryTurns)
		taskVal := "—"
		if res.Verification != nil && res.Verification.TotalCount > 0 {
			taskVal = lbFmt("%d / %d", res.Verification.PassedCount, res.Verification.TotalCount)
		}
		toolsSub := ""
		if m.ValidToolCallRate != nil {
			toolsSub = trf("agent_bench.kpi.tools_valid_sub", "pct", lbFmt("%.1f", *m.ValidToolCallRate*100))
		}
		var peakRSS, peakVRAM *int64
		if res.Resources != nil {
			peakRSS, peakVRAM = res.Resources.PeakRSSBytes, res.Resources.PeakVRAMBytes
		}
		vramSub := ""
		if peakVRAM != nil && *peakVRAM > 0 {
			vramSub = trf("agent_bench.kpi.vram_sub", "gib", fmtBytesGiBPtr(peakVRAM))
		}

		kpiStrip([]kpiStripItem{
			{Icon: remixicon.Gauge, Label: tr("agent_bench.kpi.cold_prefill"), Value: fmtFloatPtr(m.ColdPrefillTPS, "%.1f"), Unit: pick(m.ColdPrefillTPS != nil, "tok/s", ""), Sub: coldSub},
			{Icon: remixicon.Clock, Label: tr("agent_bench.kpi.warm_feel"), Value: fmtFloatPtr(m.WarmTTFTP50MS, "%.0f"), Unit: pick(m.WarmTTFTP50MS != nil, "ms", ""), Sub: warmSub},
			{Icon: remixicon.Activity, Label: tr("agent_bench.kpi.long_decode"), Value: fmtFloatPtr(m.DecodeTPSMedian, "%.1f"), Unit: pick(m.DecodeTPSMedian != nil, "tok/s", ""), Sub: decodeSub},
			{Icon: remixicon.CircleCheck, Label: tr("agent_bench.kpi.task_tools"), Value: taskVal, Sub: toolsSub},
			{Icon: remixicon.Cpu, Label: tr("agent_bench.kpi.peak_memory"), Value: fmtBytesGiBPtr(peakRSS), Unit: pick(peakRSS != nil && *peakRSS > 0, "GiB", ""), Sub: vramSub},
		})

		// 2. Run Overview metadata + Community Share.
		reportSectionCard(remixicon.Server, tr("agent_bench.meta.title"), nil, func() {
			depthStr := agentContextLabel(int(m.ContextTier))
			if m.ActualContextMinTokens != nil && m.ActualContextMaxTokens != nil {
				depthStr = lbFmt("%s → %s", agentTokensKLabel(*m.ActualContextMinTokens), agentTokensKLabel(*m.ActualContextMaxTokens))
			}
			prefixStr := "—"
			if m.AgentPrefixStability != nil {
				prefixStr = lbFmt("%.1f%%", *m.AgentPrefixStability*100)
			}
			timeSplit := "—"
			if m.WallTimeS != nil || m.ModelTimeS != nil || m.AgentOverheadS != nil {
				timeSplit = trf("agent_bench.meta.time_split_val",
					"wall", fmtFloatPtr(m.WallTimeS, "%.1f"),
					"model", fmtFloatPtr(m.ModelTimeS, "%.1f"),
					"overhead", fmtFloatPtr(m.AgentOverheadS, "%.1f"))
			}
			factGrid([]factGridItem{
				{Label: tr("agent_bench.meta.agent"), Value: joinNonEmptyParts(agentDriverLabel(m.AgentID), m.AgentVersion), Leading: func() { renderAgentBrandIcon(m.AgentID, 14, col.FgPrimary) }},
				{Label: tr("agent_bench.meta.protocol"), Value: agentProtocolModeLabel(m.ProtocolMode)},
				{Label: tr("agent_bench.meta.context_depth"), Value: depthStr, Monospace: true},
				{Label: tr("agent_bench.meta.prefix_stability"), Value: prefixStr, Monospace: true},
				{Label: tr("agent_bench.meta.compactions"), Value: fmt.Sprint(m.CompactionCount), Monospace: true},
				{Label: tr("agent_bench.meta.time_split"), Value: timeSplit, Monospace: true},
			}, factGridOptions{MaxCols: 3, MinColWidth: 160})
			s.renderAgentBenchCommunityShare(r)
		})

		// 3. Context Depth Curve table.
		if len(m.DecodeCurve) > 0 {
			rem := ui.Current().Theme().Rem
			reportSectionCard(remixicon.Gauge, tr("agent_bench.curve.title"), nil, func() {
				cols := []ui.TableColumn{
					{Title: tr("agent_bench.curve.col_bucket"), MinWidth: rem(10)},
					numericColumnOf(ui.TableColumn{Title: tr("agent_bench.curve.col_range"), MinWidth: rem(12)}),
					numericColumnOf(ui.TableColumn{Title: tr("agent_bench.curve.col_turns"), MinWidth: rem(6.5)}),
					numericColumnOf(ui.TableColumn{Title: tr("agent_bench.curve.col_decode"), MinWidth: rem(11)}),
					numericColumnOf(ui.TableColumn{Title: tr("agent_bench.curve.col_warm_ttft"), MinWidth: rem(11)}),
				}
				w.curveTable.unboundedVertical = true
				selectableTable(&w.curveTable, func(i int) any { return m.DecodeCurve[i].Bucket }, func(i int) string { return m.DecodeCurve[i].Bucket })
				insetClipBox(func() {
					pageTable(&w.curveTable, tr("agent_bench.curve.table_label"), cols, len(m.DecodeCurve), func(row, col int) {
						pt := m.DecodeCurve[row]
						val := [5]string{
							strings.ToUpper(pt.Bucket),
							lbFmt("%s–%s", agentTokensKLabel(pt.MinTokens), agentTokensKLabel(pt.MaxTokens)),
							fmt.Sprint(pt.Turns),
							fmtFloatPtr(pt.DecodeTPSMedian, "%.1f"),
							fmtFloatPtr(pt.WarmTTFTMedianMS, "%.0f"),
						}[col]
						lbT(val, lbTnum, lb1Line, styleIf(val == "—", st.TextColor(t.Color.FgTertiary)))
					}).Style(lbNoShr)
				})
			})
		}

		// 4. Collapsible Turn-by-Turn table.
		if len(r.turns) > 0 {
			rem := ui.Current().Theme().Rem
			design.FoldKeyed("agent-turns", trf("agent_bench.turns.fold", "count", len(r.turns)), func() {
				cols := []ui.TableColumn{
					numericColumnOf(ui.TableColumn{Title: tr("agent_bench.turns.col_index"), Width: rem(5.5)}),
					{Title: tr("agent_bench.turns.col_role"), MinWidth: rem(8)},
					numericColumnOf(ui.TableColumn{Title: tr("agent_bench.turns.col_prompt"), MinWidth: rem(10)}),
					numericColumnOf(ui.TableColumn{Title: tr("agent_bench.turns.col_cache"), MinWidth: rem(8)}),
					numericColumnOf(ui.TableColumn{Title: tr("agent_bench.turns.col_ttft"), MinWidth: rem(8.5)}),
					numericColumnOf(ui.TableColumn{Title: tr("agent_bench.turns.col_decode"), MinWidth: rem(9)}),
					numericColumnOf(ui.TableColumn{Title: tr("agent_bench.turns.col_tools"), MinWidth: rem(7)}),
				}
				w.turnsTable.unboundedVertical = true
				selectableTable(&w.turnsTable, func(i int) any { return r.turns[i].TurnIndex }, func(i int) string { return lbFmt("#%d", r.turns[i].TurnIndex) })
				insetClipBox(func() {
					pageTable(&w.turnsTable, tr("agent_bench.turns.table_label"), cols, len(r.turns), func(row, col int) {
						trRec := r.turns[row]
						promptStr, cacheStr := "—", "—"
						if trRec.PromptTokens != nil {
							promptStr = groupedInt(*trRec.PromptTokens)
							if *trRec.PromptTokens > 0 && trRec.CachedTokens != nil {
								cacheStr = lbFmt("%.0f%%", float64(*trRec.CachedTokens)/float64(*trRec.PromptTokens)*100)
							}
						}
						var decPtr *float64
						if trRec.EngineTimings != nil && trRec.EngineTimings.PredictedPerSecond != nil {
							decPtr = trRec.EngineTimings.PredictedPerSecond
						} else {
							decPtr = trRec.ClientDecodeTPS
						}
						toolsStr := "—"
						if trRec.ToolCallsCount > 0 {
							toolsStr = lbFmt("%d/%d", trRec.ToolCallsValidJSON, trRec.ToolCallsCount)
						}
						val := [7]string{
							lbFmt("#%d", trRec.TurnIndex),
							agentTurnRoleLabel(trRec.Role),
							promptStr,
							cacheStr,
							formatAgentTTFTMS(trRec.TTFTMS),
							fmtFloatPtr(decPtr, "%.1f"),
							toolsStr,
						}[col]
						lbT(val, lbTnum, lb1Line, styleIf(val == "—", st.TextColor(t.Color.FgTertiary)))
					}).Style(lbNoShr)
				})
			})
		}

		// 5. Collapsible Assertions table.
		if res.Verification != nil && len(res.Verification.Assertions) > 0 {
			vf := res.Verification
			rem := ui.Current().Theme().Rem
			design.FoldKeyed("agent-assertions", trf("agent_bench.assertions.fold", "passed", vf.PassedCount, "total", vf.TotalCount), func() {
				cols := []ui.TableColumn{
					{Title: tr("agent_bench.assertions.col_id"), MinWidth: rem(16)},
					{Title: tr("agent_bench.assertions.col_status"), Width: rem(8)},
					{Title: tr("agent_bench.assertions.col_message"), MinWidth: rem(20)},
				}
				w.assertionsTable.unboundedVertical = true
				selectableTable(&w.assertionsTable, func(i int) any { return vf.Assertions[i].ID }, func(i int) string { return vf.Assertions[i].ID })
				insetClipBox(func() {
					pageTable(&w.assertionsTable, tr("agent_bench.assertions.table_label"), cols, len(vf.Assertions), func(row, col int) {
						a := vf.Assertions[row]
						switch col {
						case 0:
							truncText(agentAssertionLabel(a.ID), t.Type.Body, 400, t.Color.FgPrimary, false)
						case 1:
							smBadge(tr(pick(a.Passed, "reports.quality.pass", "reports.quality.fail")), pick(a.Passed, lbSSuc, lbSDng), badgeSoft)
						case 2:
							if msg := strings.TrimSpace(a.Message); msg == "" {
								lbT("—", lb1Line, st.TextColor(t.Color.FgTertiary))
							} else {
								truncText(msg, t.Type.Body, 400, t.Color.FgPrimary, false)
							}
						}
					}).Style(lbNoShr)
				})
			})
		}
	}, fillMin0, st.MinHeight(260), st.Gap(rel.Section), sizeHeightTransition()).Key("agent-result-body-" + r.id)
}
