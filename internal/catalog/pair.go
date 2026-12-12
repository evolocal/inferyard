package catalog

import (
	"cmp"
	"slices"
	"strings"
)

// UsableForRecommendation requires an explicit thinking-on result. Missing
// run settings cannot confirm how a historical score or speed was measured.
func (ev *RawEvidence) UsableForRecommendation() bool {
	return ev != nil && ev.ReasoningMode == RecommendationReasoningMode && IsValidEvidenceEntry(*ev)
}

func (ev *RawEvidence) hasCodingScore() bool {
	return ev != nil && ev.CodingPassed != nil && ev.CodingTotal != nil && *ev.CodingTotal > 0 && *ev.CodingPassed >= 0 && *ev.CodingPassed <= *ev.CodingTotal
}

func (ev *RawEvidence) matches(engine, backend string) bool {
	if ev == nil {
		return false
	}
	key := func(s string) string { return cmp.Or(normalizeEvidenceEngine(s), s) }
	return key(engine) == key(ev.Engine) && slices.Contains(ev.Backends, backend)
}

func (ev *RawEvidence) matchesDevice(device string) bool {
	device = strings.ToLower(strings.TrimSpace(device))
	device = strings.TrimPrefix(device, "nvidia geforce ")
	return device != "" && strings.Contains(strings.ToLower(ev.HardwareLabel), device)
}

func betterEvidence(a, b *RawEvidence, device string, context int64) bool {
	if b == nil {
		return true
	}
	for _, pair := range [][2]bool{
		{a.Suite == "zh-core", b.Suite == "zh-core"},
		{a.context() == context, b.context() == context},
		{a.matchesDevice(device), b.matchesDevice(device)},
	} {
		if pair[0] != pair[1] {
			return pair[0]
		}
	}
	return a.MeasuredAt > b.MeasuredAt
}

func (v RecommendedVariant) measurementFor(engine, backend string, context int64) *RawEvidence {
	if len(v.measurements) == 0 {
		// A decoded CLI snapshot only includes the selected measurement.
		ev := v.Evidence
		if !ev.UsableForRecommendation() {
			return nil
		}
		selected := *ev
		selected.Engine = cmp.Or(selected.Engine, v.Engine)
		if len(selected.Backends) == 0 {
			selected.Backends = []string{v.Fit.Backend}
		}
		if selected.matches(engine, backend) {
			return ev
		}
		return nil
	}
	var best *RawEvidence
	for i := range v.measurements {
		ev := &v.measurements[i]
		if ev.UsableForRecommendation() && ev.matches(engine, backend) && betterEvidence(ev, best, v.device, context) {
			best = ev
		}
	}
	return best
}

func (ev *RawEvidence) referenceOnly(device string, context int64) bool {
	if ev == nil {
		return false
	}
	if device != "" && ev.HardwareLabel != "" && !ev.matchesDevice(device) {
		return true
	}
	return context > 0 && ev.context() != context && (ev.context() > 0 || context >= LongContext)
}

// ForRun selects the measurement for the exact artifact, engine and backend.
func (v RecommendedVariant) ForRun(engine, backend string, context int64) RecommendedVariant {
	backend = cmp.Or(backend, v.Fit.Backend)
	if engine != v.Engine || backend != v.Fit.Backend {
		v.RecommendedArgs = nil
	}
	ev := v.measurementFor(engine, backend, context)
	v.Engine, v.RecommendedContext, v.Fit.Backend = engine, context, backend
	v.Evidence = ev
	v.ReferenceOnly = ev.referenceOnly(v.device, context)
	v.CurationTier = curationTierFromVerified(ev != nil)
	return v
}

func (v RecommendedVariant) DirectoryQuant() string {
	quant := strings.ToLower(v.Quantization)
	switch {
	case quant == "pytorch_bin":
		return "pytorch_bin"
	case quant == "hf_quant", strings.Contains(quant, "awq"), strings.Contains(quant, "gptq"):
		return "hf_quant"
	case v.Engine == "mlx-lm", v.Engine == "omlx", v.Publisher == "mlx-community", quant == "mlx":
		return "mlx"
	}
	return ""
}

func DirectoryEngineCompatible(quant, engine string, metal bool) bool {
	switch engine {
	case "mlx-lm", "omlx":
		return quant != "hf_quant" && quant != "pytorch_bin"
	case "vllm":
		return quant != "mlx" || metal
	}
	return false
}

func (v RecommendedVariant) forEngine(engine string, hw HardwareProfile) (RecommendedVariant, bool) {
	if engine == "all" || engine == v.Engine || engine == "strata" && v.Engine == "strata-poly" {
		return v, true
	}
	if engine == "polystrata" && (v.Engine == "strata" || v.Engine == "strata-poly") {
		v.Engine = engine
		return v, true
	}
	if v.Format != "directory" || !DirectoryEngineCompatible(v.DirectoryQuant(), engine, v.Fit.Backend == "metal") {
		return v, false
	}
	ctx := defaultRecommendedContext
	if v.RecommendedContext >= LongContext {
		ctx = v.RecommendedContext
	}
	return v.ForRun(engine, v.Fit.Backend, ctx).WithHardwareBudget(hw), true
}
