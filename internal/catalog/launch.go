package catalog

import (
	"math"
	"strconv"
	"strings"
)

const (
	HostMemoryFraction = .75
	GPUMemoryFraction  = .90
)

func IsFP8CacheDtype(v string) bool {
	return v == "fp8" || v == "fp8_e4m3" || v == "fp8_e5m2"
}

func roundMemoryGB(v float64) float64 {
	if v <= 0 {
		return 0
	}
	return math.Round(v*100) / 100
}

type ModelKVArch struct {
	BlockCount         int64
	KVHeadCount        int64
	HeadDim            int64
	KVElementsPerToken int64
}

func (a ModelKVArch) Complete() bool {
	return a.KVElementsPerToken > 0 || (a.BlockCount > 0 && a.KVHeadCount > 0 && a.HeadDim > 0)
}

func EstimateModelWeightsAndKVGBWithArch(modelGB float64, contextSize int64, kvFactor float64, arch ModelKVArch) (weightsGB, kvGB float64) {
	if modelGB <= 0 {
		return 0, 0
	}
	if kvFactor <= 0 {
		kvFactor = 1.0
	}
	weights := roundMemoryGB(modelGB * 1.15)
	if arch.Complete() && contextSize > 0 {
		var kvElems float64
		if arch.KVElementsPerToken > 0 {
			kvElems = float64(arch.KVElementsPerToken)
		} else {
			// 2 = K and V tensors.
			kvElems = 2.0 * float64(arch.BlockCount) * float64(arch.KVHeadCount) * float64(arch.HeadDim)
		}
		// 2.0 = FP16/BF16 baseline bytes per element.
		kvBytes := kvElems * float64(contextSize) * 2.0 * kvFactor
		return weights, roundMemoryGB(kvBytes / float64(GiB))
	}
	if contextSize <= 0 {
		contextSize = 4096
	}
	kv := roundMemoryGB((float64(contextSize) / 8192.0) * max(modelGB*0.08, 0.25) * kvFactor)
	return weights, kv
}

func EstimateModelMemoryWithArch(sizeBytes, contextSize int64, kvFactor float64, arch ModelKVArch) (weightsGB, kvGB, totalGB float64, ok bool) {
	if sizeBytes <= 0 {
		return 0, 0, 0, false
	}
	weights, kv := EstimateModelWeightsAndKVGBWithArch(float64(sizeBytes)/float64(GiB), contextSize, kvFactor, arch)
	return weights, kv, roundMemoryGB(max(0.1, weights+kv)), true
}

func EstimateModelWeightsAndKVGB(sizeBytes, contextSize int64, kvFactor float64) (weightsGB, kvGB, totalGB float64, ok bool) {
	return EstimateModelMemoryWithArch(sizeBytes, contextSize, kvFactor, ModelKVArch{})
}

func ExtraArgsKVFactor(family string, extraArgs []string) float64 {
	readFlag := func(names ...string) string {
		val := ""
		for i := 0; i < len(extraArgs); i++ {
			tok := extraArgs[i]
			for _, n := range names {
				if tok == n && i+1 < len(extraArgs) {
					val = extraArgs[i+1]
					i++
					break
				}
				if after, ok := strings.CutPrefix(tok, n+"="); ok {
					val = after
					break
				}
			}
		}
		return strings.TrimSpace(val)
	}
	switch strings.TrimSpace(family) {
	case "", "llama-cpp":
		factorFor := func(t string) float64 {
			switch strings.ToLower(t) {
			case "q8_0":
				return 0.55
			case "q4_0", "q4_1", "iq4_nl":
				return 0.32
			default:
				return 1.0
			}
		}
		factor := (factorFor(readFlag("-ctk", "--cache-type-k")) + factorFor(readFlag("-ctv", "--cache-type-v"))) / 2.0
		if np, err := strconv.Atoi(readFlag("-np", "--parallel")); err == nil && np > 1 {
			factor *= 1.0 + min(float64(np-1), 7.0)*0.22
		}
		return factor
	case "vllm":
		if IsFP8CacheDtype(strings.ToLower(readFlag("--kv-cache-dtype"))) {
			return 0.55
		}
	case "mlx-lm":
		switch readFlag("--kv-bits") {
		case "4":
			return 0.28
		case "8":
			return 0.55
		}
	}
	return 1.0
}

// HardwareFit excludes the snapshot's launch estimate. Studio reapplies that
// budget using scanned weights and the services running on the selected node.
func (v RecommendedVariant) HardwareFit() FitResult {
	if v.profileFit != nil {
		return *v.profileFit
	}
	return v.Fit
}

func WithLaunchBudget(fit FitResult, estimatedGB, remainingGB float64, known bool) FitResult {
	if estimatedGB <= 0 || fit.Level == FitIncompatible {
		return fit
	}
	fit.MemUsedBytes = int64(estimatedGB * float64(GiB))
	if known {
		fit.MemCapBytes = int64(remainingGB * float64(GiB))
	}
	fit.MemRatio = memRatio(fit.MemUsedBytes, fit.MemCapBytes)
	if known && estimatedGB > remainingGB {
		fit.Level, fit.ReasonCode = FitIncompatible, "launch_memory"
	} else if fit.MemRatio >= .85 && fit.Level != FitHybrid {
		fit.Level, fit.ReasonCode = FitTight, "tight_memory"
	}
	return fit
}

// Packs already include runtime overhead in the resident memory estimate.
func (v RecommendedVariant) EstimatedLaunchGB() float64 {
	fit := v.HardwareFit()
	if fit.Level == FitHybrid {
		resident := float64(fit.MemUsedBytes) / float64(GiB)
		if v.profileContext > 0 && v.RecommendedContext > v.profileContext {
			// The profile includes the original cache. Only add the increase.
			_, base, _, _ := EstimateModelWeightsAndKVGB(fit.MemUsedBytes, v.profileContext, 1)
			_, target, _, _ := EstimateModelWeightsAndKVGB(fit.MemUsedBytes, v.RecommendedContext, 1)
			resident = roundMemoryGB(resident + target - base)
		}
		return resident
	}
	_, _, total, _ := EstimateModelWeightsAndKVGB(v.DownloadBytes, v.RecommendedContext, ExtraArgsKVFactor(v.Engine, v.RecommendedArgs))
	return total
}

func (fit FitResult) UsesVRAMBudget() bool {
	return fit.Level != FitHybrid && (fit.Backend == "cuda" || fit.Backend == "hip")
}

func (v RecommendedVariant) WithHardwareBudget(hw HardwareProfile) RecommendedVariant {
	fit := v.HardwareFit()
	if fit.Level == FitIncompatible {
		return v
	}
	pool := memoryPool(hw.RAMTotalBytes, hw.RAMAvailableBytes, true, hw.Backend == "metal" || hw.Backend == "cpu")
	if fit.UsesVRAMBudget() {
		pool = memoryPool(hw.VRAMBytes, hw.VRAMAvailableBytes, false, false)
	}
	v.profileFit = &fit
	v.Fit = WithLaunchBudget(fit, v.EstimatedLaunchGB(), pool.AvailableGB, pool.Known)
	return v
}
