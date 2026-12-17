package core

import (
	"inferyard/internal/catalog"
	"math"
	"slices"
	"strconv"
	"strings"
)

func SweepAxesForFamily(family string) []RunParamField {
	switch {
	case isLlamaFamily(family):
		return []RunParamField{
			SweepAxisContextSize, RunParamGPULayers, RunParamThreads, RunParamFlashAttn, RunParamKVCacheType,
			RunParamBatchSize, RunParamUBatchSize, RunParamSpecDraftMax,
		}
	case family == "vllm":
		return []RunParamField{SweepAxisContextSize, RunParamGPUMemoryUtil, RunParamKVCacheDtype}
	case family == "mlx-lm":
		return []RunParamField{
			SweepAxisContextSize, RunParamMLXKVBits, RunParamMLXKVGroupSize,
			RunParamMLXQuantizedKVStart, RunParamMLXPrefillStepSize, RunParamMLXMaxKVSize,
		}
	case family == "omlx":
		return []RunParamField{SweepAxisContextSize, RunParamOMLXMaxConc, RunParamOMLXMemGuard}
	}
	return nil
}

func SweepValueKey(field RunParamField, v string) string {
	if field == RunParamGPUMemoryUtil {
		f, _ := strconv.ParseFloat(v, 64)
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return strconv.FormatInt(n, 10)
	}
	return v
}

func isFloatCacheType(v string) bool { return v == "f32" || v == "f16" || v == "bf16" }

func syncLeftoverGPULayers(p *RunParams) {
	spans := collectRunParamSpans(p.ExtraArgs, []runParamSpec{gpuLayerSpec})[gpuLayerSpec.key]
	for i := len(spans) - 1; i >= 0; i-- {
		if !spans[i].valid {
			continue
		}
		if n, err := strconv.Atoi(spans[i].val); err == nil && n >= -1 {
			p.GPULayers = &n
		} else {
			p.GPULayers = nil
		}
		return
	}
}

func lastFlagValue(args []string, spec runParamSpec) (string, bool) {
	return effectiveRunParamValue(collectRunParamSpans(args, []runParamSpec{spec})[spec.key])
}

func isDecimalFloatLiteral(v string) bool {
	if v == "" || strings.TrimSpace(v) != v {
		return false
	}
	for _, r := range v {
		if !((r >= '0' && r <= '9') || r == '.' || r == '+' || r == '-' || r == 'e' || r == 'E') {
			return false
		}
	}
	return true
}

func isPositiveIntString(v string) bool {
	n, err := strconv.Atoi(v)
	return err == nil && n > 0
}

func isNonNegativeIntString(v string) bool {
	n, err := strconv.Atoi(v)
	return err == nil && n >= 0
}

var sweepValueValidators = map[RunParamField]func(string) bool{
	SweepAxisContextSize: func(v string) bool { n, err := strconv.ParseInt(v, 10, 64); return err == nil && n > 0 },
	RunParamGPULayers:    func(v string) bool { n, err := strconv.Atoi(v); return err == nil && n >= -1 },
	RunParamThreads:      isPositiveIntString,
	RunParamFlashAttn:    func(v string) bool { return v == "on" || v == "off" },
	RunParamKVCacheType:  func(v string) bool { return v == "f16" || v == "q8_0" || v == "q4_0" },
	RunParamBatchSize:    isPositiveIntString,
	RunParamUBatchSize:   isPositiveIntString,
	RunParamSpecDraftMax: isPositiveIntString,
	RunParamGPUMemoryUtil: func(v string) bool {
		if !isDecimalFloatLiteral(v) {
			return false
		}
		f, err := strconv.ParseFloat(v, 64)
		return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) && f > 0 && f <= 1
	},
	RunParamKVCacheDtype:        func(v string) bool { return v == "auto" || catalog.IsFP8CacheDtype(v) },
	RunParamMLXKVBits:           func(v string) bool { return v == "off" || v == "8" || v == "4" },
	RunParamMLXKVGroupSize:      isPositiveIntString,
	RunParamMLXQuantizedKVStart: isNonNegativeIntString,
	RunParamMLXPrefillStepSize:  isPositiveIntString,
	RunParamMLXMaxKVSize:        isPositiveIntString,
	RunParamOMLXMaxConc:         func(v string) bool { n, err := strconv.Atoi(v); return err == nil && n > 0 && n <= 128 },
	RunParamOMLXMemGuard:        func(v string) bool { return v == "safe" || v == "balanced" || v == "aggressive" },
}

func ValidSweepValue(field RunParamField, v string) bool {
	fn, ok := sweepValueValidators[field]
	return ok && fn(v)
}

func setSweepValue(p *RunParams, field RunParamField, v string) {
	switch field {
	case SweepAxisContextSize:
		p.ContextSize, _ = strconv.ParseInt(v, 10, 64)
	case RunParamGPULayers:
		n, _ := strconv.Atoi(v)
		p.GPULayers = &n
	case RunParamThreads:
		n, _ := strconv.Atoi(v)
		p.Threads = &n
	case RunParamFlashAttn:
		p.FlashAttn = v
	case RunParamKVCacheType:
		p.KVCacheType = v
	case RunParamBatchSize:
		p.BatchSize = v
	case RunParamUBatchSize:
		p.UBatchSize = v
	case RunParamSpecDraftMax:
		p.SpecDraftMax = v
	case RunParamGPUMemoryUtil:
		p.GPUMemoryUtil = v
	case RunParamKVCacheDtype:
		p.KVCacheDtype = v
	case RunParamMLXKVBits:
		if v == "off" {
			p.MLXKVBits = ""
		} else {
			p.MLXKVBits = v
		}
	case RunParamMLXKVGroupSize:
		p.MLXKVGroupSize = v
	case RunParamMLXQuantizedKVStart:
		p.MLXQuantizedKVStart = v
	case RunParamMLXPrefillStepSize:
		p.MLXPrefillStepSize = v
	case RunParamMLXMaxKVSize:
		p.MLXMaxKVSize = v
	case RunParamOMLXMaxConc:
		p.OMLXMaxConc = v
	case RunParamOMLXMemGuard:
		p.OMLXMemGuard = v
	}
}

func validateSweepAxes(family string, axes []SweepAxis) (int, *ApiError) {
	allowed := SweepAxesForFamily(family)
	if len(allowed) == 0 {
		return 0, Err("sweep_engine_unsupported")
	}
	if len(axes) == 0 {
		return 0, Err("invalid_input")
	}
	total, seen := 1, map[RunParamField]bool{}
	for _, axis := range axes {
		if !slices.Contains(allowed, axis.Field) || seen[axis.Field] || len(axis.Values) == 0 {
			return 0, Err("invalid_input")
		}
		seen[axis.Field] = true
		uniq := map[string]bool{}
		for _, v := range axis.Values {
			key := SweepValueKey(axis.Field, v)
			if !ValidSweepValue(axis.Field, v) || uniq[key] {
				return 0, Err("invalid_input")
			}
			uniq[key] = true
		}
		if total *= len(axis.Values); total > SweepMaxItems {
			return 0, Err("sweep_too_large")
		}
	}
	return total, nil
}

func ubatchExceedsBatch(args []string) bool {
	bRaw, bOK := lastFlagValue(args, batchSizeSpec)
	ubRaw, ubOK := lastFlagValue(args, ubatchSizeSpec)
	if !bOK || !ubOK {
		return false
	}
	b, errB := strconv.Atoi(bRaw)
	ub, errUB := strconv.Atoi(ubRaw)
	return errB == nil && errUB == nil && b > 0 && ub > 0 && ub > b
}

func sweepItemExcludeReason(family string, p RunParams, extraArgs []string, contextLimit *int64) string {
	switch {
	case isLlamaFamily(family):
		cacheV, _ := lastFlagValue(extraArgs, cacheVSpec)
		flash, _ := lastFlagValue(extraArgs, flashAttnSpec)
		if cacheV != "" && !isFloatCacheType(cacheV) && flash == "off" {
			return SweepExcludeInvalidCombo
		}
		if ubatchExceedsBatch(extraArgs) {
			return SweepExcludeUBatchExceedsBatch
		}
	case family == "mlx-lm":
		_, hasKVBits := lastFlagValue(extraArgs, mlxKVBitsSpec)
		_, hasGroupSize := lastFlagValue(extraArgs, mlxKVGroupSizeSpec)
		_, hasKVStart := lastFlagValue(extraArgs, mlxQuantizedKVStartSpec)
		_, hasMaxKV := lastFlagValue(extraArgs, mlxMaxKVSizeSpec)
		if (hasGroupSize || hasKVStart) && !hasKVBits {
			return SweepExcludeMLXKVRequiresBits
		}
		if hasKVBits && hasMaxKV {
			return SweepExcludeMLXKVMaxConflict
		}
	}
	if contextLimit != nil && *contextLimit > 0 && p.ContextSize > *contextLimit {
		return SweepExcludeContextLimit
	}
	if family == "mlx-lm" && p.ContextSize > SweepMLXMaxContextSize {
		return SweepExcludeMLXContextLimit
	}
	return ""
}
