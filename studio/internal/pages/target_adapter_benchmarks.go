package pages

import (
	"cmp"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/bundles"
	"inferyard/studio/internal/core"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func (s *viewState) activeBenchmarkTasks() []core.RunTask {
	if !s.remoteView() {
		return s.tasks
	}
	node := s.activeNode()
	if len(node.Jobs) == 0 {
		return nil
	}
	out := make([]core.RunTask, len(node.Jobs))
	for i, job := range node.Jobs {
		out[i] = job.Task
	}
	return out
}

func (s *viewState) activeTaskProgress(task core.RunTask) *core.RunProgress {
	if !s.remoteView() {
		if active := s.running(); active != nil && active.TaskId == task.TaskId {
			return s.runProgress
		}
		return nil
	}
	for _, job := range s.activeNode().Jobs {
		if job.Task.TaskId == task.TaskId {
			return job.Progress
		}
	}
	return nil
}

func (s *viewState) ensureSpeedWorkspace() *speedWorkspace {
	if s.speed == nil {
		s.speed = &speedWorkspace{context: inferyard.ContextSpeed64K}
	}
	if s.speed.context == 0 {
		s.speed.context = inferyard.ContextSpeed64K
	}
	return s.speed
}

func remoteWorkspaceBundles() []inferyard.BundleProgress {
	names, err := bundles.WorkspaceBundles()
	if err != nil || len(names) == 0 {
		names = []string{inferyard.DefaultBundleCore, inferyard.DefaultBundlePelican, inferyard.DefaultBundleOSOps}
	}
	out := make([]inferyard.BundleProgress, 0, len(names))
	for _, name := range names {
		item := inferyard.BundleProgress{Bundle: name}
		if entry := bundles.CatalogEntry(name); entry != nil {
			if raw, mErr := json.Marshal(entry["description"]); mErr == nil && string(raw) != "null" {
				item.Description = raw
			}
		}
		out = append(out, item)
	}
	return out
}

func (s *viewState) ensureRemoteDefaultBundlesFor(available []inferyard.BundleProgress) {
	if s.selectedBundles == nil {
		s.selectedBundles = defaultSelectedBundles(available)
	}
}

func (s *viewState) ensureRemoteDefaultBundles() {
	if s.selectedBundles == nil {
		s.selectedBundles = defaultSelectedBundles(remoteWorkspaceBundles())
	}
}

func (s *viewState) selectedBundleIDsFrom(available []inferyard.BundleProgress) []string {
	s.ensureRemoteDefaultBundlesFor(available)
	var out []string
	for _, b := range available {
		if s.selectedBundles[b.Bundle] {
			out = append(out, b.Bundle)
		}
	}
	return out
}

func (s *viewState) remoteSelectedBundleIDs() []string {
	return s.selectedBundleIDsFrom(remoteWorkspaceBundles())
}

func (s *viewState) openRemoteNewBenchmark() {
	w := s.ensureSpeedWorkspace()
	w.current, w.opened, w.selected, w.sweep, w.typeTab, w.typeTabSeen = nil, nil, false, false, 0, 0
	s.ensureRemoteDefaultBundles()
	reg := s.activeRegistry()
	if m, ok := s.findModelAsset(s.model); !ok || !m.Available {
		s.model = ""
		for _, cand := range reg.Models {
			if cand.Available {
				s.model = cand.Name
				break
			}
		}
	}
	if _, ok := s.findEngineAsset(s.engine); !ok {
		s.engine = ""
	}
	if s.model != "" {
		if eng := s.resolveCompatibleEngineForModel(s.model); eng != "" {
			s.engine = eng
		}
	}
	if s.engine == "" && len(reg.Engines) > 0 {
		s.engine = reg.Engines[0].Name
	}
	s.task.failure, s.detailID, s.benchFlowOpen, s.benchmarksTab = nil, "", true, benchmarksTabTasks
}

type remoteBenchmarkChoices struct {
	modelOpts     []components.NativeSelectOption[string]
	engineOpts    []components.NativeSelectOption[string]
	selectedModel core.ModelAsset
	hasModel      bool
}

func remoteBenchmarkModelOptions(reg core.Registry) []components.NativeSelectOption[string] {
	var modelOpts []components.NativeSelectOption[string]
	for _, m := range reg.Models {
		if m.Available {
			modelOpts = append(modelOpts, components.NativeSelectOption[string]{Value: m.Name, Label: modelLabel(m)})
		}
	}
	return modelOpts
}

func (s *viewState) remoteBenchmarkEngineOptions(c *ui.Context, reg core.Registry, selectedModel core.ModelAsset, hasModel, isSpeed bool) []components.NativeSelectOption[string] {
	var engineOpts []components.NativeSelectOption[string]
	for _, eng := range reg.Engines {
		if hasModel && !s.compatibleBenchmarkEngineForView(selectedModel, eng) {
			continue
		}
		label := computeBackendChoiceLabel(eng.Name, s.engineComputeBackend(eng))
		unsupportedLocal := isSpeed && eng.Kind == "local_installation"
		if unsupportedLocal {
			label += " · " + tr(c, "common.unavailable")
		}
		engineOpts = append(engineOpts, components.NativeSelectOption[string]{Value: eng.Name, Label: label, Disabled: unsupportedLocal})
	}
	return engineOpts
}

func (s *viewState) syncRemoteBenchmarkEngineSelection(reg core.Registry, choices remoteBenchmarkChoices, isSpeed bool) {
	if len(choices.engineOpts) == 0 {
		s.engine = ""
		return
	}
	if hasSelectOption(choices.engineOpts, s.engine) {
		return
	}
	s.engine = choices.engineOpts[0].Value
	if !isSpeed {
		return
	}
	for _, eng := range reg.Engines {
		if eng.Kind != "local_installation" && (!choices.hasModel || s.compatibleBenchmarkEngineForView(choices.selectedModel, eng)) {
			s.engine = eng.Name
			return
		}
	}
}

func (s *viewState) resolveRemoteBenchmarkChoices(c *ui.Context, reg core.Registry, isSpeed bool) (remoteBenchmarkChoices, bool) {
	modelOpts := remoteBenchmarkModelOptions(reg)
	if len(modelOpts) == 0 || len(reg.Engines) == 0 {
		return remoteBenchmarkChoices{}, false
	}
	if !hasSelectOption(modelOpts, s.model) {
		s.model = modelOpts[0].Value
	}
	selectedModel, hasModel := s.findModelAsset(s.model)
	engineOpts := s.remoteBenchmarkEngineOptions(c, reg, selectedModel, hasModel, isSpeed)
	choices := remoteBenchmarkChoices{
		modelOpts: modelOpts, engineOpts: engineOpts, selectedModel: selectedModel, hasModel: hasModel,
	}
	s.syncRemoteBenchmarkEngineSelection(reg, choices, isSpeed)
	return choices, true
}

func (s *viewState) remoteBenchmarkWorkflowMeta(c *ui.Context, w *speedWorkspace) (steps []workflowStepItem, rowLabel, stepCount string, stepKind stateKind) {
	rowLabel = tr(c, "dashboard.progress.row_label")
	switch {
	case w.sweep:
		rowLabel = tr(c, "sweep.tab")
	case w.selected:
		steps, stepCount, stepKind = speedWorkflowSteps(c, 0, false, nil)
		rowLabel = tr(c, "speed.task.progress_card")
	default:
		steps, _, _, stepCount, stepKind = s.benchmarkWorkflowSteps(c)
	}
	return steps, rowLabel, stepCount, stepKind
}

func (s *viewState) renderRemoteBenchmarkModelAndEngine(c *ui.Context, choices remoteBenchmarkChoices) {
	s.modelSelectField(c, "remote-benchmark-model-select", tr(c, "common.model"), s.activeModelMetadata(s.model), &s.model, choices.modelOpts)
	ui.Column(c.Key("remote-benchmark-engine-slot")).FillWidth().MinWidth(0).MinHeight(60).Transition(sizeHeightTransition(c)).Children(func() {
		if len(choices.engineOpts) == 0 {
			noticeBanner(c, noticeBannerOptions{Kind: stateWarning, Size: bannerCompact, Message: tr(c, "models.serve.drawer.no_engine")})
		} else {
			s.engineSelectField(c, "remote-benchmark-engine-select", tr(c, "common.engine"), "", &s.engine, choices.engineOpts)
		}
	})
}

func (s *viewState) renderRemoteBenchmarkWizardBody(c *ui.Context, node core.NodeSnapshot, w *speedWorkspace, choices remoteBenchmarkChoices) {
	if s.task.failure != nil && !w.sweep {
		errorView(c, s.task.failure)
	}
	if s.sweepModeSwitchWithParams(c, func() {
		s.renderRemoteBenchmarkModelAndEngine(c, choices)
		s.sweepSelection(c)
	}) {
		return
	}
	s.renderRemoteBenchmarkModelAndEngine(c, choices)
	if w.selected {
		s.renderRemoteSpeedConfigBody(c, node, choices.selectedModel, choices.hasModel)
	} else {
		s.renderRemoteStandardConfigBody(c, node, choices.selectedModel, choices.hasModel)
	}
}

func (s *viewState) remoteBenchmarkFlowView(c *ui.Context) {
	node := s.activeNode()
	nodeID := node.Record.NodeID
	w := s.ensureSpeedWorkspace()
	s.ensureRemoteDefaultBundles()

	collapseReveal(c, "remote-bench-offline-"+nodeID, !node.Online, 0, func() {
		s.libraryRemoteOfflineStrip(c, node)
	})

	if w.current != nil && w.current.nodeID == nodeID {
		s.syncRemoteSpeedCurrent(node)
		s.speedTaskView(c)
		return
	}

	choices, ok := s.resolveRemoteBenchmarkChoices(c, s.activeRegistry(), w.selected)
	if !ok {
		emptyGuideCard(c, emptyGuideOptions{
			Icon: remixicon.Box, Title: tr(c, "dashboard.assets.missing_title"),
			Description: tr(c, "dashboard.assets.missing_body"), Surface: emptyCard,
			Action: func() {
				primaryButton(c, tr(c, "overview.action.view_recommendations")).OnClick(func() { s.navigateTo("overview", "") })
			},
		})
		return
	}

	steps, rowLabel, stepCount, stepKind := s.remoteBenchmarkWorkflowMeta(c, w)
	pipelineCard(c, pipelineCardOptions{
		Key: "remote-benchmark-wizard-" + nodeID, ModeSwitch: func() { s.speedTypeSwitch(c) },
		Steps: steps, Current: 2, Failed: s.task.failure != nil, RowLabel: rowLabel, StepCount: stepCount, StepKind: stepKind,
		Body: func(_ bool) { s.renderRemoteBenchmarkWizardBody(c, node, w, choices) },
	})
}

func (s *viewState) activeModelMetadata(name string) string {
	for _, m := range s.activeRegistry().Models {
		if m.Name == name {
			return s.formatModelMetaAsset(m)
		}
	}
	return ""
}

func (s *viewState) formatModelMetaAsset(m core.ModelAsset) string {
	var parts []string
	if m.Architecture != "" {
		parts = append(parts, l10n.TRf("dashboard.model_meta.arch", "arch", m.Architecture))
	}
	if m.SizeBytes != nil {
		parts = append(parts, l10n.TRf("dashboard.model_meta.size_gib", "gib", formatGiB(*m.SizeBytes)))
	}
	return strings.Join(parts, " · ")
}

func formatGiB(bytes int64) string {
	intPart := int64(float64(bytes) / (1 << 30) * 10)
	frac := intPart % 10
	if frac < 0 {
		frac = -frac
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%d.%d", intPart/10, frac), "0"), ".")
}

func (s *viewState) renderRemoteStandardConfigBody(c *ui.Context, node core.NodeSnapshot, _ core.ModelAsset, hasModel bool) {
	available := remoteWorkspaceBundles()
	selectedBundles := s.selectedBundleIDsFrom(available)
	s.renderBundlePicker(c, "remote-bundle-", "remote-bundle-required-slot", available, false, len(selectedBundles))
	s.benchmarkReasoningView(c)
	canStart := node.Online && !s.busy && !remoteNodeHasActiveJob(node) && hasModel && s.engine != "" && len(selectedBundles) > 0
	s.renderBenchmarkProcessInterference(c, "remote-candidate-process-interference", true)
	cardDivider(c)
	dialogActionsRow(c, func() {
		primaryActionButton(c, tr(c, "dashboard.candidate.start"), s.actionBusy("start-remote-candidate")).
			Disabled(!canStart).OnClick(s.startRemoteCandidateBenchmark)
	})
}

func (s *viewState) remoteSpeedBlockReason(node core.NodeSnapshot, model core.ModelAsset, hasModel bool) string {
	switch {
	case !node.Online:
		return l10n.TR("nodes.remote.offline")
	case s.busy:
		return l10n.TR("speed.block.busy")
	case remoteNodeHasActiveJob(node):
		return l10n.TR("speed.block.running")
	case s.engine == "":
		return l10n.TR("speed.block.no_engine")
	}
	eng, ok := s.findEngineAsset(s.engine)
	switch {
	case !ok:
		return l10n.TR("speed.block.no_engine")
	case eng.Kind == "local_installation":
		return l10n.TR("speed.block.local_engine")
	case !hasModel || !model.Available:
		return l10n.TR("speed.error.model_missing")
	case model.ContextLength != nil && *model.ContextLength > 0 && int64(s.speed.context) > *model.ContextLength:
		return l10n.TR("core.context_speed.err.context_unsupported")
	}
	return ""
}

func (s *viewState) renderRemoteSpeedConfigBody(c *ui.Context, node core.NodeSnapshot, model core.ModelAsset, hasModel bool) {
	var maxCtx *int64
	if hasModel {
		maxCtx = model.ContextLength
	}
	s.renderSpeedConfigPanel(c, speedConfigPanelSpec{
		noticeKey: "remote-speed-block-reason",
		maxCtx:    maxCtx,
		reason:    s.remoteSpeedBlockReason(node, model, hasModel),
		busy:      s.actionBusy("start-remote-speed"),
		onStart:   s.startRemoteContextSpeed,
	})
}

func (s *viewState) remoteReusableServiceID(bundles []string) string {
	existing, ok := s.findRunningServiceByModelEngine(s.model, s.engine)
	if !ok || existing.State != "running" {
		return ""
	}
	eng, hasEng := s.findEngineAsset(s.engine)
	family := cmp.Or(existing.Family, eng.Family)
	if hasEng && family == "" && eng.Kind != "local_installation" {
		family = "llama-cpp"
	}
	effectiveCtx := existing.ContextSize
	if inferyard.IsStrataServerFamily(family) && effectiveCtx <= 0 {
		effectiveCtx = polystrataMinReusableContextSize
	}
	if effectiveCtx > 0 {
		modelAsset, hasModel := s.findModelAsset(s.model)
		floor := pick(inferyard.IsStrataServerFamily(family), polystrataMinReusableContextSize, defaultBenchmarkContextSize)
		if effectiveCtx < s.benchmarkDefaultContextForBundles(bundles, modelAsset, hasModel, floor) {
			return ""
		}
	}
	return existing.ServiceID
}

func (s *viewState) startRemoteCandidateBenchmark() {
	node := s.activeNode()
	nodeID := node.Record.NodeID
	bundles := s.remoteSelectedBundleIDs()
	if !node.Online || s.busy || nodeID == "" || s.model == "" || s.engine == "" || len(bundles) == 0 {
		return
	}
	reuseID := s.remoteReusableServiceID(bundles)
	req := core.RemoteCandidateBenchmarkRequest{
		ModelName: s.model, EngineName: s.engine, Bundles: bundles,
		ReasoningMode: s.effectiveReasoningMode(), ReuseServiceID: reuseID, InitialExclusivity: s.pendingExclusivity,
	}
	s.clearPendingExclusivity()
	startFn := s.nodes.startCandidateBenchmarkFn
	if startFn == nil && s.service != nil {
		startFn = s.service.StartNodeCandidateBenchmark
	}
	if startFn == nil {
		return
	}
	s.performRemoteActionForNode("start-remote-candidate", nodeID, func() (string, *core.ApiError) {
		task, err := startFn(s.nodeContext(), nodeID, req)
		if err != nil {
			s.updateView(func() {
				if s.activeNodeID() == nodeID {
					s.task.failure = err
				}
			})
			return "", err
		}
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateView(func() {
			s.applyNodeStateSnapshot(nodeSnap)
			if s.activeNodeID() != nodeID {
				return
			}
			s.task.failure, s.benchFlowOpen = nil, false
			if task.TaskId != "" {
				s.selectRemoteTask(task.TaskId)
			}
		})
		return l10n.TR("dashboard.toast.run_started"), nil
	})
}

func (s *viewState) startRemoteContextSpeed() {
	node, w := s.activeNode(), s.ensureSpeedWorkspace()
	nodeID := node.Record.NodeID
	if !node.Online || s.busy || nodeID == "" || s.model == "" || s.engine == "" {
		return
	}
	startFn := s.nodes.startContextSpeedFn
	if startFn == nil && s.service != nil {
		startFn = s.service.StartNodeContextSpeed
	}
	if startFn == nil {
		return
	}
	req := core.StartContextSpeedRequest{Model: s.model, Engine: s.engine, Context: w.context}
	s.performRemoteActionForNode("start-remote-speed", nodeID, func() (string, *core.ApiError) {
		task, err := startFn(s.nodeContext(), nodeID, req)
		if err != nil {
			return "", err
		}
		nodeSnap := s.captureNodeStateSnapshot(false)
		s.updateView(func() {
			s.applyNodeStateSnapshot(nodeSnap)
			if s.activeNodeID() != nodeID {
				return
			}
			cur := speedFromTask(task)
			cur.nodeID = nodeID
			w.current, w.opened, s.benchFlowOpen = cur, nil, true
		})
		return "", nil
	})
}
