package core

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/internal/preflight"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func bytesToRoundGB(b int64) float64 {
	if b <= 0 {
		return 0
	}
	return roundMemoryGB(float64(b) / float64(catalog.GiB))
}

func insufficientMemoryAPIError(assess DualLayerMemoryAssessment) *ApiError {
	b := assess.Budget
	return &ApiError{
		Code: "insufficient_memory",
		Message: l10n.TRf("core.engine.err.insufficient_memory",
			"required", fmt.Sprintf("%.1f", b.EstimatedGB),
			"remaining", fmt.Sprintf("%.1f", b.RemainingGB),
		),
		Details: map[string]any{
			"required_gb":    b.EstimatedGB,
			"estimated_gb":   b.EstimatedGB,
			"remaining_gb":   b.RemainingGB,
			"available_gb":   b.AvailableGB,
			"used_gb":        b.UsedGB,
			"cap_gb":         assess.Hardware.CapGB,
			"hardware_fit":   string(assess.Hardware.Status),
			"live_status":    string(assess.Live.Status),
			"reclaimable_gb": assess.Live.ReclaimableGB,
		},
	}
}

func standaloneMemoryGateError(req StandaloneStartRequest, budget ServiceMemoryBudget) *ApiError {
	if !budget.Known || budget.Enough {
		return nil
	}
	if req.ForceMemoryOverride {
		coreLog().Warn("standalone_memory_override",
			"model", req.Model,
			"engine", req.Engine,
			"context_size", req.ContextSize,
			"required_gb", budget.EstimatedGB,
			"remaining_gb", budget.RemainingGB,
		)
		return nil
	}
	return &ApiError{
		Code: "insufficient_memory",
		Message: l10n.TRf("core.engine.err.insufficient_memory",
			"required", fmt.Sprintf("%.1f", budget.EstimatedGB),
			"remaining", fmt.Sprintf("%.1f", budget.RemainingGB),
		),
		Details: map[string]any{
			"required_gb":  budget.EstimatedGB,
			"remaining_gb": budget.RemainingGB,
			"available_gb": budget.AvailableGB,
			"used_gb":      budget.UsedGB,
		},
	}
}

func (s *Service) localHardwarePreflightSnapshot() preflight.HardwareSnapshot {
	dev := s.Device()
	reg := s.registry()
	profile := catalog.ExtractHardwareProfile(dev.Snapshot)
	if profile.DiskFreeBytes == nil {
		if free := s.localModelDiskFreeBytes(); free != nil {
			profile.DiskFreeBytes = ptr(*free)
		}
	}
	hwPool := cachedHardwareMemoryBudget(dev.Snapshot, false)
	var usedGB, refGB float64
	var reclaimIDs []string
	s.withLock(func() {
		usedGB, refGB, _ = s.activeServicesMemoryForPoolLocked(reg, hwPool, "", devicePoolCapturedAt(dev, hwPool))
		reclaimIDs = s.reclaimableServiceIDsForPoolLocked(hwPool, "")
	})
	return buildPreflightHWSnapshot(profile, hwPool, usedGB, refGB, reclaimIDs)
}

func remoteNodeHardwarePreflightSnapshot(snap NodeSnapshot) preflight.HardwareSnapshot {
	profile := catalog.ExtractHardwareProfile(snap.DeviceSnapshot.Snapshot)
	if profile.DiskFreeBytes == nil {
		if reg := ProjectNodeRegistry(snap); reg.DiskFreeBytes != nil {
			profile.DiskFreeBytes = ptr(*reg.DiskFreeBytes)
		}
	}
	hwPool := cachedHardwareMemoryBudget(snap.DeviceSnapshot.Snapshot, false)
	usedGB, refGB, _, reclaimIDs := activeServicesSliceMemoryForPool(snap.Services, hwPool, "", devicePoolCapturedAt(snap.DeviceSnapshot, hwPool))
	return buildPreflightHWSnapshot(profile, hwPool, usedGB, refGB, reclaimIDs)
}

func buildPreflightHWSnapshot(profile catalog.HardwareProfile, hwPool catalog.MemoryPool, usedGB, refGB float64, reclaimIDs []string) preflight.HardwareSnapshot {
	out := preflight.HardwareSnapshot{
		Profile:               profile,
		ReclaimableServiceIDs: slices.Clone(reclaimIDs),
	}
	if !hwPool.Known {
		return out
	}
	availAfterStopGB := effectiveAvailableMemoryGB(hwPool, refGB, 0)
	remNowGB := roundMemoryGB(max(0, availAfterStopGB-usedGB))
	reclaimableGB := roundMemoryGB(max(0, availAfterStopGB-remNowGB))
	liveBytes := int64(math.Round(remNowGB * float64(catalog.GiB)))
	out.LiveFreeBytes = &liveBytes
	out.ManagedUsedBytes = int64(math.Round(usedGB * float64(catalog.GiB)))
	out.ReclaimableBytes = int64(math.Round(reclaimableGB * float64(catalog.GiB)))
	return out
}

func (s *Service) collectRemotePreflightAlternatives(excludeNodeID string) []preflight.RemoteAlternative {
	canonExclude := CanonicalNodeID(excludeNodeID)
	var alts []preflight.RemoteAlternative
	if canonExclude != LocalNodeID {
		localHW := s.localHardwarePreflightSnapshot()
		if localHW.Profile.RAMTotalBytes > 0 || localHW.Profile.VRAMBytes > 0 {
			alts = append(alts, preflight.RemoteAlternative{
				NodeID:        LocalNodeID,
				NodeName:      cmp.Or(s.localNodeName(), LocalNodeID),
				Hardware:      localHW.Profile,
				LiveFreeBytes: cloneValPtr(localHW.LiveFreeBytes),
			})
		}
	}
	if s.nodes == nil {
		return alts
	}
	for _, snap := range s.Nodes() {
		id := CanonicalNodeID(snap.Record.NodeID)
		if id == LocalNodeID || id == canonExclude || !snap.Online {
			continue
		}
		hw := remoteNodeHardwarePreflightSnapshot(snap)
		if hw.Profile.RAMTotalBytes <= 0 && hw.Profile.VRAMBytes <= 0 {
			continue
		}
		alts = append(alts, preflight.RemoteAlternative{
			NodeID:        snap.Record.NodeID,
			NodeName:      cmp.Or(strings.TrimSpace(snap.Record.DisplayName), strings.TrimSpace(snap.Record.Hostname), snap.Record.NodeID),
			Hardware:      hw.Profile,
			LiveFreeBytes: cloneValPtr(hw.LiveFreeBytes),
		})
	}
	return alts
}

func normalizePreflightActionMode(raw string) preflight.ActionMode {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "download":
		return preflight.ModeDownload
	case "run":
		return preflight.ModeRun
	default:
		return preflight.ModeEval
	}
}

func (s *Service) EvaluateURLEvalVerdict(
	nodeID string,
	ins inferyard.ModelInspectResult,
	variant inferyard.ModelInspectVariant,
	mode string,
	contextSize int,
	allowUnsafe, forceMemory bool,
) preflight.Verdict {
	canonNode := CanonicalNodeID(nodeID)
	actionMode := normalizePreflightActionMode(mode)
	var hw preflight.HardwareSnapshot
	if canonNode == LocalNodeID {
		hw = s.localHardwarePreflightSnapshot()
	} else if snap, err := s.Node(canonNode); err == nil {
		hw = remoteNodeHardwarePreflightSnapshot(snap)
	}
	hw.RemoteAlternatives = s.collectRemotePreflightAlternatives(canonNode)

	alts := make([]preflight.VariantAlternative, 0, len(ins.Variants))
	for _, alt := range ins.Variants {
		if alt.ID == variant.ID {
			continue
		}
		alts = append(alts, preflight.VariantAlternative{
			ID:                alt.ID,
			Label:             alt.Label,
			Quantization:      alt.Quantization,
			Bytes:             alt.Bytes,
			EstimatedMemBytes: alt.EstimatedMemBytes,
			Fit:               alt.Fit,
			DiskOK:            alt.DiskOK,
		})
	}

	ctxSize := int64(contextSize)
	if ctxSize <= 0 && variant.AssumedContextSize > 0 {
		ctxSize = int64(variant.AssumedContextSize)
	}
	spec := preflight.TargetSpec{
		ModelBytes:     variant.Bytes,
		Format:         variant.Kind,
		EngineFamily:   cmp.Or(strings.TrimSpace(variant.EngineFamily), strings.TrimSpace(ins.Engine.Family)),
		Mode:           actionMode,
		ContextSize:    ctxSize,
		MinDiskBytes:   variant.MinDiskBytes,
		Alternatives:   alts,
		OverrideUnsafe: allowUnsafe,
		OverrideMemory: forceMemory,
	}
	if ins.Security.Verdict != "" || len(ins.Security.Findings) > 0 || ins.Security.Blocked() {
		sec := ins.Security
		spec.Security = &sec
	}
	if !variant.DiskOK {
		zero := int64(0)
		hw.Profile.DiskFreeBytes = &zero
		if spec.MinDiskBytes <= 0 {
			spec.MinDiskBytes = max(catalog.DefaultMinDiskBytes(variant.Bytes), int64(1))
		}
	}

	verdict := preflight.Evaluate(spec, hw)
	if verdict.Breakdown.HardwareCapBytes == 0 && strings.EqualFold(strings.TrimSpace(variant.Fit), "wont_fit") && verdict.Level != preflight.LevelHardBlock {
		applyUnknownHardwareWontFitFallback(&verdict, ins, variant, actionMode, forceMemory)
	}
	return verdict
}

func applyUnknownHardwareWontFitFallback(v *preflight.Verdict, ins inferyard.ModelInspectResult, variant inferyard.ModelInspectVariant, mode preflight.ActionMode, forceMemory bool) {
	if v.Level == preflight.LevelSoftBlock && v.PrimaryReason == preflight.ReasonSecurityBlocked {
		return
	}
	for _, alt := range ins.Variants {
		if alt.ID == variant.ID || !alt.DiskOK {
			continue
		}
		fitLow := strings.ToLower(strings.TrimSpace(alt.Fit))
		if fitLow == "wont_fit" || fitLow == "incompatible" {
			continue
		}
		label := cmp.Or(strings.TrimSpace(alt.Label), strings.TrimSpace(alt.Quantization), alt.ID)
		v.Actions = append(v.Actions, preflight.Action{
			Kind:      preflight.ActionSwitchVariant,
			Label:     "Switch to " + label,
			VariantID: alt.ID,
		})
	}
	if forceMemory {
		v.Level = preflight.LevelWarn
		v.MemoryOverridden = true
		v.PrimaryReason = preflight.ReasonMemoryOverridden
		if !slices.Contains(v.Reasons, preflight.ReasonMemoryOverridden) {
			v.Reasons = append(v.Reasons, preflight.ReasonMemoryOverridden)
		}
		if !slices.Contains(v.Reasons, preflight.ReasonInsufficientMemory) {
			v.Reasons = append(v.Reasons, preflight.ReasonInsufficientMemory)
		}
		return
	}
	v.Level = preflight.LevelSoftBlock
	v.CanOverride = true
	v.PrimaryReason = preflight.ReasonInsufficientMemory
	if !slices.Contains(v.Reasons, preflight.ReasonInsufficientMemory) {
		v.Reasons = append(v.Reasons, preflight.ReasonInsufficientMemory)
	}
	if variant.DiskOK && (mode == preflight.ModeEval || mode == preflight.ModeDownload) {
		v.Actions = append(v.Actions, preflight.Action{Kind: preflight.ActionDownloadOnly, Label: "Download only"})
	}
	v.Actions = append(v.Actions, preflight.Action{Kind: preflight.ActionForceOverride, Label: "Force override"})
}

func (s *Service) assessRemoteTargetMemory(nodeID, modelName, engineName string, contextSize int64, gpuLayers *int, extraArgs []string) (DualLayerMemoryAssessment, *ApiError) {
	nd, err := s.sweepNodeData(nodeID, false)
	if err != nil {
		return DualLayerMemoryAssessment{}, err
	}
	wm, we := strings.TrimSpace(modelName), strings.TrimSpace(engineName)
	mIdx := slices.IndexFunc(nd.models, func(m ModelAsset) bool { return m.Name == wm || m.Path == wm })
	if mIdx < 0 {
		return DualLayerMemoryAssessment{}, nil
	}
	fam := "llama-cpp"
	if eIdx := slices.IndexFunc(nd.engines, func(e EngineAsset) bool { return e.Name == we || e.Path == we }); eIdx >= 0 {
		fam = cmp.Or(nd.engines[eIdx].Family, "llama-cpp")
	}
	excludeID := pickStr(wm != "" && we != "", ServiceIDFor(nd.models[mIdx].Name, we), "")
	hw := cachedHardwareMemoryBudget(nd.dev.Snapshot, isCPUOnlyGPULayers(gpuLayers))
	return AssessDualLayerMemory(nd.dev.Snapshot, devicePoolCapturedAt(nd.dev, hw), nd.services, nd.models[mIdx], fam, contextSize, gpuLayers, extraArgs, excludeID), nil
}

func (s *Service) checkMemoryBudgetGate(nodeID, modelName, engineName string, contextSize int64, gpuLayers *int, extraArgs []string, forceMemory, allowAfterStop bool) (DualLayerMemoryAssessment, *ApiError) {
	canonNode := CanonicalNodeID(nodeID)
	effCtx := cmp.Or(contextSize, DefaultStandaloneContext)
	var assess DualLayerMemoryAssessment
	if canonNode == LocalNodeID {
		assess = s.AssessServiceMemory(StandaloneStartRequest{
			Model: modelName, Engine: engineName, ContextSize: effCtx, GPULayers: gpuLayers, ExtraArgs: extraArgs,
		})
	} else {
		var err *ApiError
		assess, err = s.assessRemoteTargetMemory(canonNode, modelName, engineName, effCtx, gpuLayers, extraArgs)
		if err != nil {
			return DualLayerMemoryAssessment{}, err
		}
	}
	if !assess.Budget.Known {
		return assess, nil
	}
	blocked := !assess.Budget.Enough
	if allowAfterStop && assess.Hardware.Fits && assess.Live.RunnableAfterStop {
		blocked = false
	}
	if !blocked {
		return assess, nil
	}
	if forceMemory {
		coreLog().Warn("memory_budget_override",
			"node_id", canonNode,
			"model", modelName,
			"engine", engineName,
			"context_size", effCtx,
			"required_gb", assess.Budget.EstimatedGB,
			"remaining_gb", assess.Budget.RemainingGB,
			"cap_gb", assess.Hardware.CapGB,
		)
		return assess, nil
	}
	return assess, insufficientMemoryAPIError(assess)
}

func (s *Service) CheckCandidateMemoryBudget(nodeID, modelName, engineName string, contextSize int, forceMemory bool) (DualLayerMemoryAssessment, *ApiError) {
	return s.checkMemoryBudgetGate(nodeID, modelName, engineName, cmp.Or(int64(contextSize), int64(8192)), nil, nil, forceMemory, false)
}

func (s *Service) checkCandidateDescriptionMemoryGate(desc inferyard.CandidateDescription, forceMemory, allowAfterStop bool) *ApiError {
	modelRef := strings.TrimSpace(desc.Assets.Model.Path)
	engRef := strings.TrimSpace(desc.Family)
	if desc.Assets.Installation != nil && strings.TrimSpace(desc.Assets.Installation.Path) != "" {
		engRef = strings.TrimSpace(desc.Assets.Installation.Path)
	} else if len(desc.Launch.Argv) > 0 && strings.TrimSpace(desc.Launch.Argv[0]) != "" {
		engRef = strings.TrimSpace(desc.Launch.Argv[0])
	}
	ctxSize := cmp.Or(desc.Conditions.ContextSize, int64(8192))
	_, err := s.checkMemoryBudgetGate(LocalNodeID, modelRef, engRef, ctxSize, nil, desc.Launch.Argv, forceMemory, allowAfterStop)
	return err
}
