package platforms

import (
	"encoding/json"

	"inferyard/internal/catalog"
)

func recommendedPreflightContext(
	hardware map[string]any,
	model map[string]any,
	size int64,
	arch catalog.ModelKVArch,
	targetContext int64,
	availVal int64,
	hasAvail bool,
	metal map[string]any,
	gpus []map[string]any,
) int64 {
	if targetContext > 0 {
		return targetContext
	}
	modelMaxCtx := posOr(asInt64Default(model["context_length"], 0), int64(4096))
	var budgetGB float64
	budgetKnown := false
	if len(hardware) > 0 {
		if raw, err := json.Marshal(hardware); err == nil {
			_, pool := catalog.LaunchMemoryPools(raw)
			if pool.Known {
				budgetKnown = true
				if pool.CapGB > 0 {
					budgetGB = pool.CapGB
				} else if pool.AvailableGB > 0 {
					budgetGB = pool.AvailableGB
				}
			}
		}
	}
	if !budgetKnown && hasAvail {
		budgetKnown = true
		if availVal > MinAvailableMemoryBytes {
			budgetBytes := availVal - MinAvailableMemoryBytes
			if metal == nil && len(gpus) > 0 {
				if gpuFree := asInt64Default(gpus[0]["memory_free_bytes"], 0); gpuFree > 0 && gpuFree >= int64(float64(size)*1.2)+GPUReserve {
					budgetBytes = min(budgetBytes, gpuFree)
				}
			}
			budgetGB = float64(budgetBytes) / float64(GIB)
		}
	}
	return catalog.SelectDefaultContext(modelMaxCtx, budgetGB, budgetKnown, func(ctx int64) (float64, bool) {
		_, _, totalGB, ok := catalog.EstimateModelMemoryWithArch(size, ctx, 1.0, arch)
		return totalGB, ok
	})
}
