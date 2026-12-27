package core

import (
	"encoding/json"

	"inferyard/internal/catalog"
)

const DefaultStandaloneContext = catalog.DefaultStandaloneContext

var (
	liveStepDownContextTiers = []int64{4096, 2048, 1024}
	allLiveStepDownTiers     = []int64{131072, 65536, 32768, 16384, 8192, 4096, 2048, 1024}
)

func standaloneContextBudgetGB(snapshot json.RawMessage, gpuLayers *int) (float64, bool) {
	hw := cachedHardwareMemoryBudget(snapshot, isCPUOnlyGPULayers(gpuLayers))
	if !hw.Known {
		return 0, false
	}
	if hw.CapGB > 0 {
		return hw.CapGB, true
	}
	if hw.AvailableGB > 0 {
		return hw.AvailableGB, true
	}
	return 0, true
}

func RecommendStandaloneContext(
	snapshot json.RawMessage,
	m ModelAsset,
	engineFamily string,
	gpuLayers *int,
	extraArgs []string,
) int64 {
	modelMax := int64Val(m.ContextLength)
	budgetGB, known := standaloneContextBudgetGB(snapshot, gpuLayers)
	kvFactor := ExtraArgsKVFactor(engineFamily, extraArgs)
	return catalog.SelectDefaultContext(modelMax, budgetGB, known, func(ctx int64) (float64, bool) {
		_, _, totalGB, ok := EstimateModelAssetMemory(m, engineFamily, ctx, kvFactor)
		return totalGB, ok
	})
}

func RecommendStandaloneContextForBudget(
	snapshot json.RawMessage,
	liveFreeGB float64,
	liveKnown bool,
	m ModelAsset,
	engineFamily string,
	gpuLayers *int,
	extraArgs []string,
) int64 {
	if !liveKnown {
		return RecommendStandaloneContext(snapshot, m, engineFamily, gpuLayers, extraArgs)
	}
	modelMax := int64Val(m.ContextLength)
	hwCapGB, hwKnown := standaloneContextBudgetGB(snapshot, gpuLayers)
	budgetGB := max(0.0, liveFreeGB)
	if hwKnown && hwCapGB > 0 {
		budgetGB = min(hwCapGB, budgetGB)
	}
	kvFactor := ExtraArgsKVFactor(engineFamily, extraArgs)
	estimate := func(ctx int64) (float64, bool) {
		_, _, totalGB, ok := EstimateModelAssetMemory(m, engineFamily, ctx, kvFactor)
		return totalGB, ok
	}
	if budgetGB <= 0 {
		return RecommendStandaloneContext(snapshot, m, engineFamily, gpuLayers, extraArgs)
	}
	stdCtx := catalog.SelectDefaultContext(modelMax, budgetGB, true, estimate)
	if est, ok := estimate(stdCtx); !ok || est <= 0 || est <= budgetGB+1e-6 {
		return stdCtx
	}
	for _, tier := range liveStepDownContextTiers {
		if modelMax > 0 && tier > modelMax {
			continue
		}
		if est, ok := estimate(tier); ok && est > 0 && est <= budgetGB+1e-6 {
			return tier
		}
	}
	if modelMax > 0 && modelMax < liveStepDownContextTiers[len(liveStepDownContextTiers)-1] {
		if est, ok := estimate(modelMax); ok && est > 0 && est <= budgetGB+1e-6 {
			return modelMax
		}
	}
	return RecommendStandaloneContext(snapshot, m, engineFamily, gpuLayers, extraArgs)
}

func StepDownContextToLiveBudget(
	modelMax int64,
	currentCtx int64,
	liveFreeGB float64,
	estimateGB func(ctx int64) (float64, bool),
) (int64, bool) {
	if liveFreeGB <= 0 || estimateGB == nil {
		return currentCtx, false
	}
	cur := currentCtx
	if cur <= 0 {
		cur = DefaultStandaloneContext
	}
	if est, ok := estimateGB(cur); !ok || est <= 0 || est <= liveFreeGB+1e-6 {
		return currentCtx, false
	}
	for _, tier := range allLiveStepDownTiers {
		if tier >= cur || (modelMax > 0 && tier > modelMax) {
			continue
		}
		if est, ok := estimateGB(tier); ok && est > 0 && est <= liveFreeGB+1e-6 {
			return tier, true
		}
	}
	return currentCtx, false
}

func ClampContextToMemoryBudget(
	snapshot json.RawMessage,
	m ModelAsset,
	engineFamily string,
	target int64,
	gpuLayers *int,
	extraArgs []string,
) int64 {
	modelMax := int64Val(m.ContextLength)
	budgetGB, known := standaloneContextBudgetGB(snapshot, gpuLayers)
	kvFactor := ExtraArgsKVFactor(engineFamily, extraArgs)
	return catalog.ClampContextToBudget(modelMax, target, budgetGB, known, func(ctx int64) (float64, bool) {
		_, _, totalGB, ok := EstimateModelAssetMemory(m, engineFamily, ctx, kvFactor)
		return totalGB, ok
	})
}
