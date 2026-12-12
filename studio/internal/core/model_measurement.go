package core

import (
	"cmp"
	"path/filepath"

	"inferyard/internal/catalog"
)

func localMeasurement(run ReportRun, engine string, inputs cachedRunInputs) *catalog.RawEvidence {
	dash := run.Dashboard
	q, tp := dash.Quality, dash.Throughput
	suite, version := catalog.EvidenceSuiteVersion(run.Facets.BundleLabel)
	ev := &catalog.RawEvidence{
		Engine: engine, Backends: []string{NormalizeComputeBackend(run.Profile.Engine.Backend)},
		Suite: cmp.Or(suite, run.Facets.BundleLabel), BundleVersion: version, ReasoningMode: inputs.reasoningMode,
		ContextSize: run.ContextSize, HardwareLabel: str(run.Profile.Machine.CPU),
		SpeedTPS: tp.OutputTokensPerSecond, SpeedMetric: ptr("output_tps"),
		OutputTPS: tp.OutputTokensPerSecond, DecodeTPS: tp.DecodeTokensPerSecond,
		SourceRunID: run.Source.RunID,
	}
	if validReportSpeed(ev.DecodeTPS) {
		ev.SpeedTPS, ev.SpeedMetric = ev.DecodeTPS, ptr("decode_tps")
	}
	if ev.ContextSize == nil && inputs.contextSize > 0 {
		ev.ContextSize = ptr(inputs.contextSize)
	}
	if q.Numerator != nil && q.Denominator != nil {
		ev.Passed, ev.Total = ptr(int(*q.Numerator)), ptr(int(*q.Denominator))
		if *q.Denominator > 0 {
			ev.PassRate = ptr(float64(*q.Numerator) / float64(*q.Denominator))
		}
	}
	for _, c := range dash.Categories {
		if c.ID == "coding" && c.Rate.Numerator != nil && c.Rate.Denominator != nil {
			ev.CodingPassed, ev.CodingTotal = ptr(int(*c.Rate.Numerator)), ptr(int(*c.Rate.Denominator))
		}
	}
	if n := dash.SampledPeakRSSBytes; n != nil {
		ev.PeakMemBytes = ptr(int64(*n))
	}
	return ev
}

func (ev ModelEvidenceSummary) AtContext(context int64) ModelEvidenceSummary {
	ev.targetContext = context
	return ev
}

func (r EngineSpeedRecord) matchesBuild(engine EngineAsset, targetContext int64) bool {
	if r.binaryPath != "" && engine.Path != "" && filepath.Clean(engine.Path) != filepath.Clean(r.binaryPath) {
		return false
	}
	m := r.Measurement
	if m == nil {
		return targetContext < catalog.LongContext
	}
	if backend := NormalizeComputeBackend(engine.Backend); backend != "" && len(m.Backends) > 0 && m.Backends[0] != backend {
		return false
	}
	if m.ContextSize == nil {
		return targetContext < catalog.LongContext
	}
	return targetContext <= 0 || *m.ContextSize == targetContext
}

func (r EngineSpeedRecord) preferredRun(other EngineSpeedRecord) bool {
	if other.Engine == "" {
		return true
	}
	core := r.Measurement != nil && r.Measurement.Suite == "zh-core"
	otherCore := other.Measurement != nil && other.Measurement.Suite == "zh-core"
	if core != otherCore {
		return core
	}
	return r.CreatedAt > other.CreatedAt
}

// RecommendationRecord prefers the latest matching core run and decode speed.
// The history view retains the best output speed across installations.
func (ev ModelEvidenceSummary) RecommendationRecord(engine EngineAsset) EngineSpeedRecord {
	family := NormalizeEvidenceEngineKey(engine.Family)
	var chosen EngineSpeedRecord
	consider := func(r EngineSpeedRecord) {
		if !validReportSpeed(&r.TokensPerSecond) || NormalizeEvidenceEngineKey(r.Engine) != family {
			return
		}
		if !r.matchesBuild(engine, ev.targetContext) {
			return
		}
		if r.preferredRun(chosen) {
			chosen = r
		}
	}
	if len(ev.samples) > 0 {
		for _, r := range ev.samples {
			consider(r)
		}
	} else {
		if ev.Best != nil {
			consider(*ev.Best)
		}
		for _, r := range ev.ByEngine {
			consider(r)
		}
	}
	if m := chosen.Measurement; m != nil && validReportSpeed(m.SpeedTPS) {
		chosen.TokensPerSecond = *m.SpeedTPS
	}
	return chosen
}

func (r EngineSpeedRecord) rankingMeasurement() *catalog.RawEvidence {
	if r.Measurement != nil || r.TokensPerSecond <= 0 {
		return r.Measurement
	}
	return &catalog.RawEvidence{SpeedTPS: &r.TokensPerSecond, OutputTPS: &r.TokensPerSecond}
}
