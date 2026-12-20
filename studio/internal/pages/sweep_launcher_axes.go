package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

type sweepAxisOption struct{ value, label string }

var sweepContextPresets = []int64{1024, 2048, 4096, 8192, 16384, 32768, 65536, 131072}

func collectSweepAxes(family string, values map[core.RunParamField]map[string]bool, custom map[core.RunParamField]string, model core.ModelAsset, hasModel bool) ([]core.SweepAxis, string) {
	var axes []core.SweepAxis
	for _, field := range core.SweepAxesForFamily(family) {
		seen := map[string]bool{}
		var picked []string
		add := func(v string) {
			if k := core.SweepValueKey(field, v); !seen[k] {
				seen[k] = true
				picked = append(picked, v)
			}
		}
		for _, opt := range sweepAxisOptions(field, model, hasModel) {
			if values[field][opt.value] {
				add(opt.value)
			}
		}
		if isNumericSweepAxis(field) {
			if raw := strings.TrimSpace(custom[field]); raw != "" {
				tokens, ok := parseSweepCustomValues(field, raw)
				if !ok {
					return nil, l10n.TRf("sweep.block.custom_axis", "axis", sweepAxisLabel(field))
				}
				for _, tok := range tokens {
					add(core.SweepValueKey(field, tok))
				}
			}
		}
		if len(picked) > 0 {
			axes = append(axes, core.SweepAxis{Field: field, Values: picked})
		}
	}
	return axes, ""
}

func isNumericSweepAxis(field core.RunParamField) bool {
	switch field {
	case core.SweepAxisContextSize,
		core.RunParamGPULayers,
		core.RunParamThreads,
		core.RunParamBatchSize,
		core.RunParamUBatchSize,
		core.RunParamSpecDraftMax,
		core.RunParamGPUMemoryUtil,
		core.RunParamMLXKVGroupSize,
		core.RunParamMLXQuantizedKVStart,
		core.RunParamMLXPrefillStepSize,
		core.RunParamMLXMaxKVSize,
		core.RunParamOMLXMaxConc:
		return true
	}
	return false
}

func parseSweepCustomValues(field core.RunParamField, raw string) ([]string, bool) {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '\uff0c' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	for _, tok := range parts {
		if !core.ValidSweepValue(field, tok) {
			return nil, false
		}
	}
	return parts, true
}

func sweepCustomPlaceholder(field core.RunParamField) string {
	switch field {
	case core.SweepAxisContextSize:
		return "2048, 6144"
	case core.RunParamGPULayers:
		return "24, 48"
	case core.RunParamThreads:
		return "1, 2"
	case core.RunParamBatchSize:
		return "256, 8192"
	case core.RunParamUBatchSize:
		return "128, 2048"
	case core.RunParamSpecDraftMax:
		return "6, 12"
	case core.RunParamGPUMemoryUtil:
		return "0.75, 0.80"
	case core.RunParamMLXKVGroupSize:
		return "32, 64"
	case core.RunParamMLXQuantizedKVStart:
		return "0, 1024"
	case core.RunParamMLXPrefillStepSize:
		return "512, 2048"
	case core.RunParamMLXMaxKVSize:
		return "4096, 16384"
	case core.RunParamOMLXMaxConc:
		return "2, 6"
	}
	return ""
}

func sweepAxisOptions(field core.RunParamField, model core.ModelAsset, hasModel bool) []sweepAxisOption {
	return sweepAxisOptionsFor(l10n.CurrentLocale(), field, model, hasModel)
}

func sweepAxisOptionsFor(loc string, field core.RunParamField, model core.ModelAsset, hasModel bool) []sweepAxisOption {
	switch field {
	case core.SweepAxisContextSize:
		return sweepContextOptions(model, hasModel)
	case core.RunParamGPULayers:
		return []sweepAxisOption{{"-1", l10n.T(loc, "services.params.gpu_all")}, {"0", l10n.T(loc, "services.params.gpu_cpu")}, {"16", "16"}, {"32", "32"}, {"64", "64"}}
	case core.RunParamThreads:
		if n := runtime.NumCPU(); n <= 1 {
			return []sweepAxisOption{{"1", "1"}}
		} else {
			half := strconv.Itoa(max(1, n/2))
			return []sweepAxisOption{{half, half}, {strconv.Itoa(n), strconv.Itoa(n)}}
		}
	case core.RunParamFlashAttn:
		return []sweepAxisOption{{"on", l10n.T(loc, "sweep.value.on")}, {"off", l10n.T(loc, "sweep.value.off")}}
	case core.RunParamKVCacheType:
		return []sweepAxisOption{{"f16", "f16"}, {"q8_0", "q8_0"}, {"q4_0", "q4_0"}}
	case core.RunParamBatchSize:
		return []sweepAxisOption{{"512", "512"}, {"1024", "1024"}, {"2048", "2048"}, {"4096", "4096"}}
	case core.RunParamUBatchSize:
		return []sweepAxisOption{{"256", "256"}, {"512", "512"}, {"1024", "1024"}}
	case core.RunParamSpecDraftMax:
		return []sweepAxisOption{{"1", "1"}, {"2", "2"}, {"4", "4"}, {"8", "8"}}
	case core.RunParamGPUMemoryUtil:
		return []sweepAxisOption{{"0.85", "85%"}, {"0.90", "90%"}, {"0.95", "95%"}}
	case core.RunParamKVCacheDtype:
		return []sweepAxisOption{{"auto", "auto"}, {"fp8", "fp8"}, {"fp8_e4m3", "fp8_e4m3"}, {"fp8_e5m2", "fp8_e5m2"}}
	case core.RunParamMLXKVBits:
		return []sweepAxisOption{{"off", l10n.T(loc, "sweep.value.off") + " (FP16)"}, {"8", "8-bit"}, {"4", "4-bit"}}
	case core.RunParamMLXKVGroupSize:
		return []sweepAxisOption{{"32", "32"}, {"64", "64"}, {"128", "128"}}
	case core.RunParamMLXQuantizedKVStart:
		return []sweepAxisOption{{"0", "0"}, {"512", "512"}, {"1024", "1024"}, {"2048", "2048"}}
	case core.RunParamMLXPrefillStepSize:
		return []sweepAxisOption{{"512", "512"}, {"1024", "1024"}, {"2048", "2048"}, {"4096", "4096"}}
	case core.RunParamMLXMaxKVSize:
		return []sweepAxisOption{{"4096", "4096"}, {"8192", "8192"}, {"16384", "16384"}}
	case core.RunParamOMLXMaxConc:
		return []sweepAxisOption{{"1", "1"}, {"4", "4"}, {"8", "8"}, {"16", "16"}}
	case core.RunParamOMLXMemGuard:
		return []sweepAxisOption{
			{"safe", l10n.T(loc, "services.params.omlx_mem_guard_safe")},
			{"balanced", l10n.T(loc, "services.params.omlx_mem_guard_balanced")},
			{"aggressive", l10n.T(loc, "services.params.omlx_mem_guard_aggressive")},
		}
	}
	return nil
}

func sweepContextOptions(model core.ModelAsset, hasModel bool) []sweepAxisOption {
	var limit int64
	if hasModel && model.ContextLength != nil && *model.ContextLength > 0 {
		limit = *model.ContextLength
	}
	var vals []int64
	for _, v := range sweepContextPresets {
		if limit == 0 || v <= limit {
			vals = append(vals, v)
		}
	}
	if limit > 0 {
		if !slices.Contains(vals, limit) {
			vals = append(vals, limit)
		}
		if len(vals) < 2 && limit/2 >= 256 && !slices.Contains(vals, limit/2) {
			vals = append(vals, limit/2)
		}
		slices.Sort(vals)
	}
	out := make([]sweepAxisOption, 0, len(vals))
	for _, v := range vals {
		out = append(out, sweepAxisOption{strconv.FormatInt(v, 10), formatContextTokens(v)})
	}
	return out
}

func sweepAxisLabelFor(field core.RunParamField) string {
	return l10n.T(design.ContextLocale(), "sweep.axis."+string(field))
}

func sweepAxisLabel(field core.RunParamField) string {
	return sweepAxisLabelFor(field)
}

func sweepExcludeLabelFor(reason string) string {
	return l10n.T(design.ContextLocale(), "sweep.exclude."+reason)
}

func sweepValueSummaryFor(field core.RunParamField, value string) string {
	loc := design.ContextLocale()
	switch field {
	case core.SweepAxisContextSize:
		if n, err := strconv.ParseInt(value, 10, 64); err == nil {
			return formatContextTokens(n)
		}
	case core.RunParamGPULayers:
		if value == "-1" {
			return l10n.T(loc, "services.params.gpu_all")
		} else if value == "0" {
			return l10n.T(loc, "services.params.gpu_cpu")
		}
	case core.RunParamFlashAttn:
		return l10n.T(loc, "sweep.value."+value)
	case core.RunParamMLXKVBits:
		if value == "off" {
			return l10n.T(loc, "sweep.value.off") + " (FP16)"
		}
		return value + "-bit"
	case core.RunParamOMLXMemGuard:
		if value == "safe" || value == "balanced" || value == "aggressive" {
			return l10n.T(loc, "services.params.omlx_mem_guard_"+value)
		}
	}
	return fmt.Sprint(value)
}
