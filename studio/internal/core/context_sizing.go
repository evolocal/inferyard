package core

import (
	"encoding/json"

	"inferyard/internal/catalog"
)

const DefaultStandaloneContext = catalog.DefaultStandaloneContext

func standaloneContextBudgetGB(snapshot json.RawMessage, gpuLayers *int) (float64, bool) {
	hw := parseHardwareMemoryBudget(snapshot, isCPUOnlyGPULayers(gpuLayers))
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
