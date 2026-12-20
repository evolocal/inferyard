package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
	"strconv"
	"strings"
	"time"
)

const standaloneCustomContext = "custom"

var standaloneContextPresets = []int64{4096, 8192, 16384, 32768, 65536, 131072}

type standaloneAttempt struct {
	engine  string
	context int64
}

type standaloneRepairTarget struct {
	nodeID string
	model  string
	engine string
}

type standaloneServeState struct {
	drawerOpen                                          bool
	modelName, engineName, contextPreset, customContext string
	preparing                                           map[string]bool
	preparingByNode                                     map[string]map[string]bool
	preparingNode                                       string
	lastModel                                           string
	lastParams                                          map[string]standaloneAttempt
	lastErrors                                          map[string]*core.ApiError
	lastErrorTargets                                    map[string]standaloneRepairTarget
	bannerRepairTarget                                  standaloneRepairTarget
	dismissedSvcErrors                                  map[string]string
	switchConfirm, switchPrefill, benchmarkConfirm      bool
	switchModel                                         string
	switchAction, benchmarkAction                       func()
}

func canonicalPreparingNode(nodeID string) string {
	return cmp.Or(strings.TrimSpace(nodeID), core.LocalNodeID)
}

func (st *standaloneServeState) activePreparingNode() string {
	return canonicalPreparingNode(st.preparingNode)
}

func (st *standaloneServeState) syncPreparingView(nodeID string) {
	nodeID = canonicalPreparingNode(nodeID)
	st.preparingNode = nodeID
	if src := st.preparingByNode[nodeID]; len(src) > 0 {
		cp := make(map[string]bool, len(src))
		for model, active := range src {
			if active {
				cp[model] = true
			}
		}
		st.preparing = cp
		return
	}
	st.preparing = nil
}

func (st *standaloneServeState) isPreparing(model string) bool {
	return model != "" && st.preparing[model]
}

func (st *standaloneServeState) isPreparingForNode(nodeID, model string) bool {
	if model == "" {
		return false
	}
	nodeID = canonicalPreparingNode(nodeID)
	if byModel := st.preparingByNode[nodeID]; byModel != nil {
		return byModel[model]
	}
	return nodeID == st.activePreparingNode() && st.preparing[model]
}

func (st *standaloneServeState) setPreparingForNode(nodeID, model string, active bool, activeNodeID string) {
	if model == "" {
		return
	}
	nodeID = canonicalPreparingNode(nodeID)
	activeNode := canonicalPreparingNode(activeNodeID)
	if nodeID == activeNode && st.activePreparingNode() != activeNode {
		st.syncPreparingView(activeNode)
	}
	if active {
		if st.preparingByNode == nil {
			st.preparingByNode = make(map[string]map[string]bool)
		}
		byModel := st.preparingByNode[nodeID]
		if byModel == nil {
			byModel = make(map[string]bool)
			st.preparingByNode[nodeID] = byModel
		}
		byModel[model] = true
		if nodeID == activeNode {
			setMap(&st.preparing, model, true)
			delete(st.dismissedSvcErrors, model)
		}
		return
	}
	if byModel := st.preparingByNode[nodeID]; byModel != nil {
		delete(byModel, model)
		if len(byModel) == 0 {
			delete(st.preparingByNode, nodeID)
		}
	}
	if nodeID == activeNode {
		delete(st.preparing, model)
	}
}

func (st *standaloneServeState) clearPreparingForNode(nodeID, activeNodeID string) {
	nodeID = canonicalPreparingNode(nodeID)
	delete(st.preparingByNode, nodeID)
	if nodeID == canonicalPreparingNode(activeNodeID) {
		st.preparingNode = nodeID
		st.preparing = nil
	}
}

func (st *standaloneServeState) setPreparing(model string, active bool) {
	nodeID := st.activePreparingNode()
	st.setPreparingForNode(nodeID, model, active, nodeID)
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
	setMap(&st.lastErrorTargets, model, standaloneRepairTarget{
		nodeID: cmp.Or(strings.TrimSpace(nodeID), core.LocalNodeID),
		model:  model,
		engine: strings.TrimSpace(engine),
	})
}

func (st *standaloneServeState) setLastError(model string, err *core.ApiError) {
	if model == "" {
		return
	}
	if err == nil {
		delete(st.lastErrors, model)
		delete(st.lastErrorTargets, model)
		return
	}
	st.setLastErrorForTarget(model, core.LocalNodeID, st.lastParams[model].engine, err)
}

func (st *standaloneServeState) resetNodeScopedState() {
	st.lastModel = ""
	st.lastParams = nil
	st.lastErrors = nil
	st.lastErrorTargets = nil
	st.bannerRepairTarget = standaloneRepairTarget{}
	st.dismissedSvcErrors = nil
}

func engineOriginLabel(origin string) string {
	switch origin {
	case core.EngineOriginStandalone:
		return l10n.TR("engine.origin.standalone")
	case core.EngineOriginContextSpeed:
		return l10n.TR("common.context_speed")
	default:
		return l10n.TR("workspace.benchmark")
	}
}

func (s *viewState) checkedStandaloneEngines(engines []core.EngineAsset) (ready, pending []core.EngineAsset) {
	for _, eng := range engines {
		eng = s.engineAssetForCompat(eng)
		if eng.Name != "" && s.isStandaloneEngineUsable(eng) {
			ready = append(ready, eng)
		} else if s.eligibility(eng.Name).State != core.EngineCheckIneligible {
			pending = append(pending, eng)
		}
	}
	return ready, pending
}

func (s *viewState) modelEngineEvidence(model core.ModelAsset) core.ModelEvidenceSummary {
	if s.remoteView() {
		return core.ModelEvidenceSummary{}
	}
	evidence, ok := s.modelEvidenceFor(model.Name)
	if !ok {
		return evidence
	}
	return evidence.AtContext(s.recommendedStandaloneContext(model))
}

func (s *viewState) standaloneEngineOptions(model core.ModelAsset) []design.NativeSelectOption[string] {
	return s.standaloneEngineOptionsFor(model, s.modelEngineEvidence(model))
}

func (s *viewState) standaloneEngineOptionsFor(model core.ModelAsset, evidence core.ModelEvidenceSummary) []design.NativeSelectOption[string] {
	ready, _ := s.checkedStandaloneEngines(s.activeRegistry().Engines)
	engines := core.RankedModelEngines(model, ready, evidence)
	options := make([]design.NativeSelectOption[string], 0, len(engines))
	for _, eng := range engines {
		options = append(options, design.NativeSelectOption[string]{
			Value: eng.Name, Label: computeBackendChoiceLabel(eng.Name, s.engineComputeBackend(eng)),
		})
	}
	return options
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
		if f, err := v.Float64(); err == nil {
			return int64(f), true
		}
	case float64:
		return int64(v), true
	case int64:
		return v, true
	}
	return 0, false
}

func (s *viewState) recommendedStandaloneContext(model core.ModelAsset) int64 {
	var rec int64
	if model.Path != "" {
		if snap, err := parseDeviceSnapshot(s.activeDevice().Snapshot); err == nil && snap != nil {
			if sel, ok := snap.object("recommendation")["selected"].(map[string]any); ok {
				if selPath, _ := sel["model_path"].(string); selPath != "" && cleanMatchPath(selPath) == cleanMatchPath(model.Path) {
					if v, ok := snapshotInt64(sel["context_size"]); ok && v > 0 {
						rec = v
					}
				}
			}
		}
	}
	rec = cmp.Or(rec, int64(8192))
	if model.ContextLength != nil && *model.ContextLength > 0 && rec > *model.ContextLength {
		rec = *model.ContextLength
	}
	return rec
}

func standaloneContextOptions(model core.ModelAsset) []design.NativeSelectOption[string] {
	options := []design.NativeSelectOption[string]{}
	for _, v := range standaloneContextPresets {
		if model.ContextLength != nil && *model.ContextLength > 0 && v > *model.ContextLength {
			continue
		}
		options = append(options, design.NativeSelectOption[string]{Value: strconv.FormatInt(v, 10), Label: formatContextTokens(v)})
	}
	return append(options, design.NativeSelectOption[string]{Value: standaloneCustomContext, Label: l10n.TR("common.custom")})
}

func (s *viewState) standaloneMemoryShortfall(model core.ModelAsset) string {
	memBytes := model.EffectiveMemoryBytes()
	if memBytes == nil || *memBytes <= 0 {
		return ""
	}
	snap, err := parseDeviceSnapshot(s.activeDevice().Snapshot)
	if err != nil || snap == nil {
		return ""
	}
	avail, ok := snapshotInt64(snap.object("hardware")["memory_available_bytes"])
	if !ok || avail <= 0 || *memBytes <= avail {
		return ""
	}
	return l10n.TRf("models.serve.drawer.insufficient_memory", "avail", fmt.Sprintf("%.1f GiB", float64(avail)/(1<<30)), "size", fmt.Sprintf("%.1f GiB", float64(*memBytes)/(1<<30)))
}

func (s *viewState) findModelAsset(name string) (core.ModelAsset, bool) {
	for _, m := range s.activeRegistry().Models {
		if m.Name == name {
			return m, true
		}
	}
	return core.ModelAsset{}, false
}

func standaloneServiceMatchesModel(st core.EngineState, m core.ModelAsset) bool {
	if st.Origin != core.EngineOriginStandalone {
		return false
	}
	return (m.Name != "" && st.ModelName == m.Name) ||
		(m.Name != "" && st.EngineName != "" && st.ServiceID != "" && st.ServiceID == core.ServiceIDFor(m.Name, st.EngineName)) ||
		(m.Path != "" && st.Model != "" && cleanMatchPath(st.Model) == cleanMatchPath(m.Path)) ||
		(m.Name != "" && st.Model == m.Name)
}

func (s *viewState) standaloneRowState(m core.ModelAsset) (state string, svc core.EngineState, endpoint string, logPath string, canWebUI bool) {
	if s.standalone.isPreparing(m.Name) {
		return "preparing", core.EngineState{}, "", "", false
	}
	for _, st := range s.effectiveManagedServices() {
		if !standaloneServiceMatchesModel(st, m) {
			continue
		}
		if st.State == "starting" || st.State == "running" || st.State == "stopping" {
			ep, _ := serviceEndpointDisplay(st)
			_, ok, _ := serviceWebUIInfo(st)
			return st.State, st, ep, st.LogPath, ok
		}
	}
	if standaloneServiceMatchesModel(s.engineState, m) && s.engineState.State == "failed" && !s.standalone.isSvcErrorDismissed(m.Name, s.engineState) {
		return "failed", s.engineState, "", s.engineState.LogPath, false
	}
	if s.standalone.lastErrors[m.Name] != nil {
		return "failed", core.EngineState{}, "", "", false
	}
	return "", core.EngineState{}, "", "", false
}

func (s *viewState) standaloneStartBlockReason() string {
	switch {
	case s.environmentMissing():
		if s.ready.CLI.Status == "outdated" && s.ready.Workspace.Initialized && s.ready.Results.Exists && s.ready.Models.Exists {
			return l10n.TR("models.serve.blocked.cli_outdated")
		}
		return l10n.TR("models.serve.blocked.env_missing")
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
	options, rec := s.standaloneEngineOptions(model), s.recommendedStandaloneContext(model)
	attempt, hasAttempt := s.standalone.lastParams[model.Name]
	fitsLimit := func(v int64) bool {
		return model.ContextLength == nil || *model.ContextLength <= 0 || v <= *model.ContextLength
	}
	if prefillLast && hasAttempt && attempt.context > 0 && fitsLimit(attempt.context) {
		rec = attempt.context
	}
	preset := standaloneCustomContext
	for _, v := range standaloneContextPresets {
		if v == rec && fitsLimit(v) {
			preset = strconv.FormatInt(v, 10)
			break
		}
	}
	selectedEngine := s.selectedModelEngine(model, options)
	if prefillLast && hasAttempt && attempt.engine != "" && hasSelectOption(options, attempt.engine) {
		selectedEngine = attempt.engine
	}
	s.standalone.drawerOpen, s.standalone.modelName, s.standalone.engineName = true, model.Name, selectedEngine
	s.standalone.contextPreset, s.standalone.customContext = preset, strconv.FormatInt(rec, 10)
}

func (s *viewState) headerStandaloneModel() (core.ModelAsset, bool) {
	if s.engineState.Model != "" {
		want := cleanMatchPath(s.engineState.Model)
		for _, m := range s.registry.Models {
			if m.Available && m.Path != "" && cleanMatchPath(m.Path) == want {
				return m, true
			}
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
		if hasTarget {
			s.requestStandaloneStart(target, prefillLast)
		}
	}
	if !s.guardLeaveSettings("models", openNow) {
		openNow()
	}
}

func (s *viewState) requestStandaloneStart(model core.ModelAsset, prefillLast bool) {
	if s.standaloneStartBlockReason() != "" || s.serveProbing || s.standalone.isPreparing(model.Name) {
		return
	}
	if rowState, _, _, _, _ := s.standaloneRowState(model); rowState == "preparing" || rowState == "starting" || rowState == "running" || rowState == "stopping" {
		return
	}
	s.openStandaloneDrawer(model, prefillLast)
}

func (s *viewState) resolvedStandaloneContext(model core.ModelAsset) (int64, string) {
	raw := pick(s.standalone.contextPreset == standaloneCustomContext, strings.TrimSpace(s.standalone.customContext), s.standalone.contextPreset)
	val, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || val <= 0 || (model.ContextLength != nil && *model.ContextLength > 0 && val > *model.ContextLength) {
		if model.ContextLength != nil && *model.ContextLength > 0 {
			return 0, l10n.TRf("models.serve.drawer.context_invalid", "limit", strconv.FormatInt(*model.ContextLength, 10))
		}
		return 0, l10n.TR("models.serve.drawer.context_invalid_nolimit")
	}
	return val, ""
}

func (s *viewState) launchStandalone(modelName, engineName string, contextSize int64) {
	s.launchStandaloneRequest(core.StandaloneStartRequest{Model: modelName, Engine: engineName, ContextSize: contextSize})
}

func (s *viewState) stopStandaloneService() {
	if s.service == nil {
		return
	}
	s.workWithRefresh(refreshCore, func() (string, *core.ApiError) {
		state, apiErr := s.service.StopEngine()
		if apiErr == nil {
			s.updateViewIfActive(func() { s.engineState = state })
		}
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
		parentCtx := s.ctx
		if parentCtx == nil {
			parentCtx = context.Background()
		}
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
			if after != nil {
				after()
			}
		})
	}()
}
