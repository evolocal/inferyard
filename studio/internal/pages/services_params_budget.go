package pages

import (
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
)

func (s *viewState) liveAvailableMemoryForContext(m core.ModelAsset, engineName string, gpuLayers *int) (float64, bool) {
	fh := gpuLayers != nil && *gpuLayers == 0
	hw := s.localHardwareMemoryBudget(fh)
	exclID := pick(trim(m.Name) != "" && trim(engineName) != "", core.ServiceIDFor(m.Name, engineName), "")
	if hw.Known {
		used, ref, excl := s.activeLocalServicesMemoryForPool(hw, exclID)
		avail := uiEffectiveAvailableMemoryGB(hw, ref, excl)
		return roundUIMemoryGB(max(0.0, avail-used)), true
	}
	if !s.remoteView() && !fh && s.memorySummary.Known {
		return s.memorySummary.RemainingGB, true
	}
	return 0, false
}

func (s *viewState) stepDownPresetContextToLiveBudget(ma core.ModelAsset, hm bool, eng string) {
	st := &s.serviceParams
	st.contextStepDownNotice = ""
	if !hm || trim(eng) == "" {
		return
	}
	fam := s.serviceParamsEngineFamily(eng)
	if !engineSupportsContextTuning(fam) {
		return
	}
	req, err := s.parseServiceParamsRequest(ma, hm)
	if err != "" || req.ContextSize <= 0 {
		return
	}
	liveFree, liveKnown := s.liveAvailableMemoryForContext(ma, eng, req.GPULayers)
	if !liveKnown || liveFree <= 0 {
		return
	}
	kvFactor := core.ExtraArgsKVFactor(fam, req.ExtraArgs)
	stepped, changed := core.StepDownContextToLiveBudget(
		derefOr(ma.ContextLength),
		req.ContextSize,
		liveFree,
		func(ctx int64) (float64, bool) {
			_, _, totalGB, ok := core.EstimateModelAssetMemory(ma, fam, ctx, kvFactor)
			return totalGB, ok
		},
	)
	if !changed {
		return
	}
	s.svcSetCtx(ma, hm, stepped)
	st.contextStepDownNotice = trf(
		"services.params.memory.context_stepped_down",
		"from", formatContextTokens(req.ContextSize),
		"to", formatContextTokens(stepped),
		"free", formatMemoryGiB(liveFree),
	)
}

func (s *viewState) renderServiceParamsContextStepDownNotice() {
	notice := trim(s.serviceParams.contextStepDownNotice)
	if notice == "" {
		return
	}
	compactNotice(design.StateInfo, notice)
}
