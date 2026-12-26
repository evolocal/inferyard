package catalog

const (
	DefaultStandaloneContext  = int64(32768)
	MinDefaultContextPreset   = int64(8192)
	ampleContextHeadroomRatio = 0.80
	midContextHeadroomRatio   = 0.90
)

var (
	DefaultContextPresets   = []int64{131072, 65536, 32768, 16384, 8192}
	unknownMaxModelPresets  = []int64{32768, 16384, 8192}
	allStepDownContextTiers = []int64{262144, 204800, 131072, 65536, 32768, 16384, 8192}
)

func ClampStandaloneContextFallback(modelMaxContext int64) int64 {
	if modelMaxContext > 0 {
		return min(DefaultStandaloneContext, modelMaxContext)
	}
	return DefaultStandaloneContext
}

func minDefaultContextForModel(modelMaxContext int64) int64 {
	if modelMaxContext > 0 {
		return min(MinDefaultContextPreset, modelMaxContext)
	}
	return MinDefaultContextPreset
}

func presetMemoryLimit(preset int64, budgetGB float64) float64 {
	switch {
	case preset >= 131072:
		return budgetGB*ampleContextHeadroomRatio + 1e-6
	case preset >= 65536:
		return budgetGB*midContextHeadroomRatio + 1e-6
	default:
		return budgetGB + 1e-6
	}
}

func SelectDefaultContext(
	modelMaxContext int64,
	budgetGB float64,
	budgetKnown bool,
	estimateGB func(ctx int64) (float64, bool),
) int64 {
	if !budgetKnown || estimateGB == nil {
		return ClampStandaloneContextFallback(modelMaxContext)
	}
	if modelMaxContext > 0 && modelMaxContext < MinDefaultContextPreset {
		return modelMaxContext
	}
	if budgetGB <= 0 {
		return minDefaultContextForModel(modelMaxContext)
	}
	presets := DefaultContextPresets
	if modelMaxContext <= 0 {
		presets = unknownMaxModelPresets
	}
	anyOK := false
	for _, preset := range presets {
		if modelMaxContext > 0 && preset > modelMaxContext {
			continue
		}
		est, ok := estimateGB(preset)
		if !ok || est <= 0 {
			continue
		}
		anyOK = true
		if est <= presetMemoryLimit(preset, budgetGB) {
			return preset
		}
	}
	if !anyOK {
		return ClampStandaloneContextFallback(modelMaxContext)
	}
	return minDefaultContextForModel(modelMaxContext)
}

func ClampContextToBudget(
	modelMaxContext int64,
	targetContext int64,
	budgetGB float64,
	budgetKnown bool,
	estimateGB func(ctx int64) (float64, bool),
) int64 {
	if targetContext <= 0 {
		targetContext = DefaultStandaloneContext
	}
	if modelMaxContext > 0 && targetContext > modelMaxContext {
		targetContext = modelMaxContext
	}
	if !budgetKnown || budgetGB <= 0 || estimateGB == nil {
		return targetContext
	}
	if est, ok := estimateGB(targetContext); !ok || est <= 0 || est <= budgetGB+1e-6 {
		return targetContext
	}
	for _, preset := range allStepDownContextTiers {
		if preset >= targetContext || (modelMaxContext > 0 && preset > modelMaxContext) {
			continue
		}
		if est, ok := estimateGB(preset); ok && est > 0 && est <= budgetGB+1e-6 {
			return preset
		}
	}
	return min(targetContext, minDefaultContextForModel(modelMaxContext))
}
