package core

import (
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strings"
)

const (
	DefaultModelReasonRunnableNow       = "runnable_now"
	DefaultModelReasonRunnableAfterStop = "runnable_after_stop"
	DefaultModelReasonUnknownMemory     = "unknown_memory"
	DefaultModelReasonHardwareFits      = "hardware_fits"
	DefaultModelReasonFallback          = "fallback"
	defaultSelectModelContext           = DefaultStandaloneContext
)

type DefaultModelSelectOptions struct {
	PreferredModel  string
	PreferredEngine string
	ContextSize     int64
	Snapshot        json.RawMessage
	CapturedAt      *string
	ActiveServices  []EngineState
	ExtraArgs       []string
	GPULayers       *int
	Compatible      func(ModelAsset, EngineAsset) bool
}

type DefaultModelSelection struct {
	Model      ModelAsset                `json:"model"`
	Engine     EngineAsset               `json:"engine"`
	Found      bool                      `json:"found"`
	Assessment DualLayerMemoryAssessment `json:"assessment"`
	Reason     string                    `json:"reason,omitempty"`
}

type defaultModelCandidate struct {
	model     ModelAsset
	assess    DualLayerMemoryAssessment
	tier      int
	reason    string
	preferred bool
	running   bool
	fitSub    int
	order     int
}

func defaultModelContextFor(m ModelAsset, eng EngineAsset, opts DefaultModelSelectOptions) int64 {
	if opts.ContextSize > 0 {
		return opts.ContextSize
	}
	hw := cachedHardwareMemoryBudget(opts.Snapshot, isCPUOnlyGPULayers(opts.GPULayers))
	if !hw.Known {
		return RecommendStandaloneContext(opts.Snapshot, m, eng.Family, opts.GPULayers, opts.ExtraArgs)
	}
	exclID := pickStr(m.Name != "" && eng.Name != "", ServiceIDFor(m.Name, eng.Name), "")
	used, ref, excl, _ := activeServicesSliceMemoryForPool(opts.ActiveServices, hw, exclID, opts.CapturedAt)
	availAfterStop := effectiveAvailableMemoryGB(hw, ref, excl)
	remNow := roundMemoryGB(max(0, availAfterStop-used))
	return RecommendStandaloneContextForBudget(opts.Snapshot, remNow, true, m, eng.Family, opts.GPULayers, opts.ExtraArgs)
}

func liveLaunchTierRank(a DualLayerMemoryAssessment) (int, string) {
	switch a.Live.Status {
	case LiveLaunchRunnableNow:
		return 0, DefaultModelReasonRunnableNow
	case LiveLaunchRunnableAfterStop:
		return 1, DefaultModelReasonRunnableAfterStop
	case LiveLaunchUnknown:
		return 2, DefaultModelReasonUnknownMemory
	case LiveLaunchExceedsLiveFree:
		return 3, DefaultModelReasonHardwareFits
	default:
		return 4, DefaultModelReasonFallback
	}
}

func hardwareFitSubRank(status HardwareFitStatus) int {
	switch status {
	case HardwareFitOptimal:
		return 0
	case HardwareFitFits:
		return 1
	case HardwareFitTight:
		return 2
	case HardwareFitUnknown:
		return 3
	default:
		return 4
	}
}

func isModelActivelyRunningOnEngine(services []EngineState, modelName, engineName string) bool {
	for _, st := range services {
		if st.State != "running" && st.State != "starting" {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(st.ModelName), strings.TrimSpace(modelName)) &&
			(engineName == "" || strings.EqualFold(strings.TrimSpace(st.EngineName), strings.TrimSpace(engineName))) {
			return true
		}
	}
	return false
}

func compareDefaultModelCandidate(a, b defaultModelCandidate) int {
	if a.tier != b.tier {
		return cmp.Compare(a.tier, b.tier)
	}
	if a.preferred != b.preferred {
		return pick(a.preferred, -1, 1)
	}
	if a.running != b.running {
		return pick(a.running, -1, 1)
	}
	if a.fitSub != b.fitSub {
		return cmp.Compare(a.fitSub, b.fitSub)
	}
	if a.tier == 4 && a.assess.Hardware.Known && b.assess.Hardware.Known && a.assess.Hardware.EstimatedGB != b.assess.Hardware.EstimatedGB {
		return cmp.Compare(a.assess.Hardware.EstimatedGB, b.assess.Hardware.EstimatedGB)
	}
	return cmp.Compare(a.order, b.order)
}

func SelectDefaultModelForEngine(models []ModelAsset, eng EngineAsset, opts DefaultModelSelectOptions) DefaultModelSelection {
	compat := opts.Compatible
	if compat == nil {
		compat = func(m ModelAsset, e EngineAsset) bool {
			return CompatibleStandaloneEngineForSnapshot(m, e, opts.Snapshot)
		}
	}
	prefModel := strings.TrimSpace(opts.PreferredModel)
	var cands []defaultModelCandidate
	for idx, m := range models {
		if !m.Available || !compat(m, eng) {
			continue
		}
		ctxSize := defaultModelContextFor(m, eng, opts)
		exclID := pickStr(m.Name != "" && eng.Name != "", ServiceIDFor(m.Name, eng.Name), "")
		assess := AssessDualLayerMemory(opts.Snapshot, opts.CapturedAt, opts.ActiveServices, m, eng.Family, ctxSize, opts.GPULayers, opts.ExtraArgs, exclID)
		tier, reason := liveLaunchTierRank(assess)
		cands = append(cands, defaultModelCandidate{
			model:     m,
			assess:    assess,
			tier:      tier,
			reason:    reason,
			preferred: prefModel != "" && m.Name == prefModel,
			running:   isModelActivelyRunningOnEngine(opts.ActiveServices, m.Name, eng.Name),
			fitSub:    hardwareFitSubRank(assess.Hardware.Status),
			order:     idx,
		})
	}
	if len(cands) == 0 {
		return DefaultModelSelection{}
	}
	best := cands[0]
	for _, c := range cands[1:] {
		if compareDefaultModelCandidate(c, best) < 0 {
			best = c
		}
	}
	return DefaultModelSelection{
		Model:      best.model,
		Engine:     eng,
		Found:      true,
		Assessment: best.assess,
		Reason:     best.reason,
	}
}

func SelectDefaultRunnableModel(models []ModelAsset, engines []EngineAsset, opts DefaultModelSelectOptions) DefaultModelSelection {
	prefEng := strings.TrimSpace(opts.PreferredEngine)
	var best DefaultModelSelection
	bestTier, bestPrefEng, bestDefEng, bestNonPrism := math.MaxInt, false, false, false
	for _, eng := range engines {
		sel := SelectDefaultModelForEngine(models, eng, opts)
		if !sel.Found {
			continue
		}
		tier, _ := liveLaunchTierRank(sel.Assessment)
		isPref := prefEng != "" && eng.Name == prefEng
		isDef := eng.IsDefault
		isNonPrism := !IsPrismLlamaEngine(eng.Name, eng.Version, eng.Distribution) || IsPrismOnlyGGUF(sel.Model)
		better := !best.Found ||
			tier < bestTier ||
			(tier == bestTier && isPref && !bestPrefEng) ||
			(tier == bestTier && isPref == bestPrefEng && isDef && !bestDefEng) ||
			(tier == bestTier && isPref == bestPrefEng && isDef == bestDefEng && isNonPrism && !bestNonPrism)
		if better {
			best, bestTier, bestPrefEng, bestDefEng, bestNonPrism = sel, tier, isPref, isDef, isNonPrism
		}
	}
	return best
}

func (s *Service) SelectDefaultModel(engineName string, contextSize int64) DefaultModelSelection {
	reg := s.Registry()
	dev := s.Device()
	svcs := s.ManagedServices()
	hw := cachedHardwareMemoryBudget(dev.Snapshot, false)
	opts := DefaultModelSelectOptions{
		PreferredEngine: strings.TrimSpace(engineName),
		ContextSize:     contextSize,
		Snapshot:        dev.Snapshot,
		CapturedAt:      devicePoolCapturedAt(dev, hw),
		ActiveServices:  svcs,
	}
	if target := strings.TrimSpace(engineName); target != "" {
		if i := slices.IndexFunc(reg.Engines, func(e EngineAsset) bool { return e.Name == target }); i >= 0 {
			return SelectDefaultModelForEngine(reg.Models, reg.Engines[i], opts)
		}
		return DefaultModelSelection{}
	}
	return SelectDefaultRunnableModel(reg.Models, reg.Engines, opts)
}

func (s *Service) SelectDefaultModelOn(nodeID, engineName string, contextSize int64) (DefaultModelSelection, *ApiError) {
	if isLocalNode(nodeID) {
		return s.SelectDefaultModel(engineName, contextSize), nil
	}
	nd, err := s.sweepNodeData(nodeID, false)
	if err != nil {
		return DefaultModelSelection{}, err
	}
	hw := cachedHardwareMemoryBudget(nd.dev.Snapshot, false)
	opts := DefaultModelSelectOptions{
		PreferredEngine: strings.TrimSpace(engineName),
		ContextSize:     contextSize,
		Snapshot:        nd.dev.Snapshot,
		CapturedAt:      devicePoolCapturedAt(nd.dev, hw),
		ActiveServices:  nd.services,
	}
	if target := strings.TrimSpace(engineName); target != "" {
		if i := slices.IndexFunc(nd.engines, func(e EngineAsset) bool { return e.Name == target }); i >= 0 {
			return SelectDefaultModelForEngine(nd.models, nd.engines[i], opts), nil
		}
		return DefaultModelSelection{}, nil
	}
	return SelectDefaultRunnableModel(nd.models, nd.engines, opts), nil
}

func defaultRegistryEngineName(engines []EngineAsset) string {
	if len(engines) == 0 {
		return ""
	}
	if idx := slices.IndexFunc(engines, func(eng EngineAsset) bool {
		return eng.IsDefault && !IsPrismLlamaEngine(eng.Name, eng.Version, eng.Distribution)
	}); idx >= 0 {
		return engines[idx].Name
	}
	return engines[max(0, slices.IndexFunc(engines, func(eng EngineAsset) bool { return eng.IsDefault }))].Name
}
