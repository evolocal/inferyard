package pages

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"inferyard/internal/preparation"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const (
	recentServicesCollapseThreshold = 5
	recentServicesDefaultVisible    = 4
)

type recentServiceEntry struct {
	preset         core.ServicePreset
	modelAvailable bool
	siblingRunning bool
	runningSvc     core.EngineState
	budget         core.ServiceMemoryBudget
	memBlocked     bool
	family         string
	ctxSize        int64
}

func recentPresetKey(p core.ServicePreset) core.ServicePresetKey {
	return core.ServicePresetKey{
		Model:      strings.TrimSpace(p.Model),
		Engine:     strings.TrimSpace(p.Engine),
		PresetName: strings.TrimSpace(p.PresetName),
	}
}

func recentPresetUniqueID(p core.ServicePreset) string {
	k := recentPresetKey(p)
	return k.Model + "\x00" + k.Engine + "\x00" + k.PresetName
}

func recentPresetDisplayTitle(model string) string {
	trimmed := strings.TrimSpace(model)
	if len(trimmed) > 5 && strings.EqualFold(trimmed[len(trimmed)-5:], ".gguf") {
		if base := strings.TrimSpace(trimmed[:len(trimmed)-5]); base != "" {
			return base
		}
	}
	return trimmed
}

func (s *viewState) resolvedRunningPresetName(st core.EngineState, model, engine string) string {
	if name := strings.TrimSpace(st.PresetName); name != "" {
		return name
	}
	for _, p := range s.lookupServicePresets(model, engine) {
		if name := strings.TrimSpace(p.PresetName); name != "" && presetMatchesServiceState(p, st, st.RequestedPort) {
			return name
		}
	}
	return ""
}

func (s *viewState) presetRunningStatus(preset core.ServicePreset) (exactRunning, siblingRunning bool, runningSvc core.EngineState) {
	st, ok := s.findRunningServiceByModelEngine(preset.Model, preset.Engine)
	if !ok {
		return false, false, core.EngineState{}
	}
	exact := s.resolvedRunningPresetName(st, preset.Model, preset.Engine) == strings.TrimSpace(preset.PresetName)
	return exact, !exact, st
}

func (s *viewState) isPresetRunning(preset core.ServicePreset) bool {
	exact, _, _ := s.presetRunningStatus(preset)
	return exact
}

func (s *viewState) visibleRecentServiceEntries() (entries []recentServiceEntry, unavailableKeys []core.ServicePresetKey) {
	raw := s.activeRecentServices()
	if len(raw) == 0 {
		return nil, nil
	}
	entries = make([]recentServiceEntry, 0, len(raw))
	for _, preset := range raw {
		exact, sibling, runningSvc := s.presetRunningStatus(preset)
		if exact {
			continue
		}
		modelAsset, foundModel := s.findModelAsset(preset.Model)
		modelAvailable := foundModel && modelAsset.Available
		ctxSize, family := defaultServiceContextSize(preset.ContextSize), s.serviceParamsEngineFamily(preset.Engine)
		var budget core.ServiceMemoryBudget
		var memBlocked bool
		if modelAvailable {
			budget, _, _ = s.estimateLocalMemoryBudgetWithFactor(preset.Model, preset.Engine, ctxSize, preset.GPULayers, core.ExtraArgsKVFactor(family, preset.ExtraArgs))
			memBlocked = budget.Known && !budget.Enough
		} else {
			unavailableKeys = append(unavailableKeys, recentPresetKey(preset))
		}
		entries = append(entries, recentServiceEntry{
			preset: preset, modelAvailable: modelAvailable, siblingRunning: sibling,
			runningSvc: runningSvc, budget: budget, memBlocked: memBlocked, family: family, ctxSize: ctxSize,
		})
	}
	return entries, unavailableKeys
}

func (s *viewState) hasVisibleRecentServices() bool {
	for _, preset := range s.activeRecentServices() {
		if !s.isPresetRunning(preset) {
			return true
		}
	}
	return false
}

func (s *viewState) recentServicesExpandedForActiveNode() bool {
	return s.recentServicesExpanded[s.activeNodeID()]
}

func (s *viewState) setRecentServicesExpandedForActiveNode(expanded bool) {
	setMap(&s.recentServicesExpanded, s.activeNodeID(), expanded)
}

func (s *viewState) isRecentPresetSelected(preset core.ServicePreset) bool {
	return s.serviceParams.open &&
		s.serviceParams.mode == serviceParamsModePreset &&
		s.serviceParams.model == preset.Model &&
		s.serviceParams.engine == preset.Engine &&
		strings.TrimSpace(s.serviceParams.presetChoice) == strings.TrimSpace(preset.PresetName)
}

func appendTuningChip(chips *[]string, v string) {
	if v != "" && len(*chips) < 2 {
		*chips = append(*chips, v)
	}
}

func vllmPresetTuningChips(p core.RunParams) []string {
	var chips []string
	if p.KVCacheDtype != "" {
		appendTuningChip(&chips, trf("services.recent.chip.kv", "value", p.KVCacheDtype))
	}
	if p.TensorParallel != "" && p.TensorParallel != "1" {
		appendTuningChip(&chips, trf("services.recent.chip.tp", "count", p.TensorParallel))
	}
	if p.MaxNumSeqs != "" {
		appendTuningChip(&chips, trf("services.recent.chip.parallel", "count", p.MaxNumSeqs))
	}
	return chips
}

func omlxPresetTuningChips(p core.RunParams) []string {
	var chips []string
	if p.OMLXMemGuard != "" {
		appendTuningChip(&chips, trf("services.recent.chip.mem_guard", "value", p.OMLXMemGuard))
	}
	if p.OMLXMaxConc != "" && p.OMLXMaxConc != "1" {
		appendTuningChip(&chips, trf("services.recent.chip.parallel", "count", p.OMLXMaxConc))
	}
	if p.OMLXHotCache != "" {
		appendTuningChip(&chips, trf("services.recent.chip.hot_cache", "value", p.OMLXHotCache))
	}
	if p.OMLXNoCache == "on" {
		appendTuningChip(&chips, tr("services.recent.chip.no_cache"))
	}
	return chips
}

func llamaPresetTuningChips(p core.RunParams, preset core.ServicePreset) []string {
	var chips []string
	if p.KVCacheType != "" && p.KVCacheType != "f16" {
		appendTuningChip(&chips, trf("services.recent.chip.kv", "value", p.KVCacheType))
	}
	if p.ParallelSlots != "" && p.ParallelSlots != "1" {
		appendTuningChip(&chips, trf("services.recent.chip.parallel", "count", p.ParallelSlots))
	}
	if preset.GPULayers != nil && *preset.GPULayers >= 0 {
		appendTuningChip(&chips, pick(*preset.GPULayers == 0, tr("services.recent.chip.cpu_only"), trf("services.recent.chip.gpu_layers", "count", fmt.Sprintf("%d", *preset.GPULayers))))
	}
	if p.FlashAttn == "on" {
		appendTuningChip(&chips, tr("common.flash_attn"))
	}
	return chips
}

func (s *viewState) recentPresetTuningChips(family string, preset core.ServicePreset) []string {
	p := core.ParseDrawerRunParams(family, core.StandaloneStartRequest{ExtraArgs: preset.ExtraArgs})
	switch strings.TrimSpace(family) {
	case "vllm":
		return vllmPresetTuningChips(p)
	case "mlx-lm":
		if p.MaxTokens != "" {
			return []string{trf("services.recent.chip.max_tokens", "count", p.MaxTokens)}
		}
		return nil
	case "omlx":
		return omlxPresetTuningChips(p)
	default:
		return llamaPresetTuningChips(p, preset)
	}
}

func (s *viewState) formatRecentStartedAgo(raw string, compact bool) (string, string) {
	ts, ok := parseUIMemoryTimestamp(raw)
	if !ok {
		return "", ""
	}
	full, now := formatTimestampShort(raw), s.currentTime()
	diff := max(0, now.Sub(ts))
	switch {
	case diff < time.Minute:
		return tr("nodes.time.just_now"), full
	case diff < time.Hour:
		mins := max(1, int(diff.Minutes()))
		return pick(compact, fmt.Sprintf("%dm", mins), trf("common.time.minutes_ago", "count", mins)), full
	case diff < 24*time.Hour:
		hours := max(1, int(diff.Hours()))
		return pick(compact, fmt.Sprintf("%dh", hours), trf("common.time.hours_ago", "count", hours)), full
	case diff < 48*time.Hour:
		return pick(compact, "1d", tr("services.recent.time.yesterday")), full
	case diff < 30*24*time.Hour:
		days := max(2, int(diff.Hours()/24))
		return pick(compact, fmt.Sprintf("%dd", days), trf("nodes.time.days_ago", "count", days)), full
	default:
		localTS := ts.In(now.Location())
		return localTS.Format(pick(localTS.Year() == now.Year(), "01/02", "2006/01/02")), full
	}
}

func (s *viewState) recentLaunchDisabledReason(entry recentServiceEntry, canLaunchBase, preparing bool) string {
	switch {
	case preparing:
		return tr("services.recent.disabled.preparing")
	case entry.memBlocked:
		return trf("services.recent.disabled.memory_insufficient",
			"est", fmt.Sprintf("%.1f", entry.budget.EstimatedGB),
			"remaining", fmt.Sprintf("%.1f", entry.budget.RemainingGB))
	case s.remoteView() && !s.activeNodeOnline():
		return tr("services.recent.disabled.node_offline")
	case !canLaunchBase:
		return tr("services.recent.disabled.unavailable")
	default:
		return ""
	}
}

func (s *viewState) startRequestFromPreset(preset core.ServicePreset) core.StandaloneStartRequest {
	formal := preset.Formal && s.serviceParamsEngineFamily(preset.Engine) == "mlx-lm"
	extraArgs := append([]string(nil), preset.ExtraArgs...)
	if formal {
		extraArgs = preparation.StripFormalMLXStandaloneArgs(extraArgs)
	}
	return core.StandaloneStartRequest{
		PresetName: strings.TrimSpace(preset.PresetName), Model: preset.Model, Engine: preset.Engine,
		ContextSize: defaultServiceContextSize(preset.ContextSize), Port: preset.Port, LANAccess: preset.LANAccess,
		GPULayers: cloneIntPtrUI(preset.GPULayers), Threads: cloneIntPtrUI(preset.Threads),
		ExtraArgs: extraArgs, Formal: formal,
	}
}

func (s *viewState) startFromPresetWithRestart(preset core.ServicePreset, restartServiceID string) {
	s.launchOrRestartService(s.startRequestFromPreset(preset), restartServiceID)
}

func (s *viewState) requestDeleteRecentPreset(preset core.ServicePreset) {
	if strings.TrimSpace(preset.PresetName) == "" {
		s.deleteRecentPresetNow(preset)
		return
	}
	cp := preset
	s.pendingDeletePreset = &cp
	s.pendingDestructive = destructiveRequest{kind: string(destructiveDeletePreset), id: recentPresetUniqueID(preset)}
}

func (s *viewState) deletePresetDialog() {
	if destructiveKind(s.pendingDestructive.kind) != destructiveDeletePreset || s.pendingDeletePreset == nil {
		if destructiveKind(s.pendingDestructive.kind) != destructiveDeletePreset {
			s.pendingDeletePreset = nil
		}
		return
	}
	preset := *s.pendingDeletePreset
	s.destructiveDialogModal(destructiveOption{
		kind: destructiveDeletePreset, id: recentPresetUniqueID(preset),
		label: tr("services.recent.delete_preset.title"), confirmLabel: tr("services.recent.delete_preset.confirm"),
		prompt: trf("services.recent.delete_preset.prompt", "name", strings.TrimSpace(preset.PresetName), "model", recentPresetDisplayTitle(preset.Model)),
	}, func() {
		s.pendingDeletePreset = nil
		s.deleteRecentPresetNow(preset)
		s.notify()
	})
}

func (s *viewState) finishDeletedPresets(keys []core.ServicePresetKey, toast string) {
	for _, k := range keys {
		s.clearDrawerIfMatchingDeletedPreset(k)
	}
	if toast != "" {
		s.enqueueStatusToast(toast)
	}
}

func (s *viewState) deleteRecentPresetNow(preset core.ServicePreset) {
	nodeID, key := s.activeNodeID(), recentPresetKey(preset)
	toast := l10n.TR(pick(key.PresetName != "", "services.recent.toast.preset_deleted", "services.recent.toast.removed"))
	keys := []core.ServicePresetKey{key}
	if s.service == nil {
		s.removeActiveRecentPresetsLocal(keys)
		s.finishDeletedPresets(keys, toast)
		return
	}
	if err := s.service.DeleteNodeServicePreset(nodeID, key.Model, key.Engine, key.PresetName); err != nil {
		var apiErr *core.ApiError
		if errors.As(err, &apiErr) && apiErr != nil {
			s.failure, s.failurePage = apiErr, s.selected
		}
		s.enqueueErrorToast(l10n.TR("services.recent.toast.remove_failed"))
		return
	}
	s.refreshActiveRecentServicesCache()
	s.bumpServiceSnapshotSeq()
	s.finishDeletedPresets(keys, toast)
}

func (s *viewState) pruneUnavailableRecentPresets(keys []core.ServicePresetKey) {
	if len(keys) == 0 {
		return
	}
	nodeID := s.activeNodeID()
	pruneToast := func(n int) string {
		return pick(n > 0, l10n.TRf("services.recent.toast.pruned_unavailable", "count", n), "")
	}
	if s.service == nil {
		s.finishDeletedPresets(keys, pruneToast(s.removeActiveRecentPresetsLocal(keys)))
		return
	}
	removed, err := s.service.DeleteNodeServicePresets(nodeID, keys)
	if err != nil {
		s.enqueueErrorToast(l10n.TR("services.recent.toast.remove_failed"))
		return
	}
	s.refreshActiveRecentServicesCache()
	s.bumpServiceSnapshotSeq()
	s.finishDeletedPresets(keys, pruneToast(removed))
}

func (s *viewState) clearDrawerIfMatchingDeletedPreset(key core.ServicePresetKey) {
	if s.serviceParams.open && s.serviceParams.mode == serviceParamsModePreset &&
		strings.TrimSpace(s.serviceParams.model) == key.Model &&
		strings.TrimSpace(s.serviceParams.engine) == key.Engine &&
		strings.TrimSpace(s.serviceParams.presetChoice) == key.PresetName {
		s.serviceParams.open = false
	}
}
