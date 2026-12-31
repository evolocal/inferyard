package catalog

import (
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

type ModelTraits struct {
	TotalParamsB   float64
	ActiveParamsB  float64
	QuantBits      float64
	IsMoE          bool
	CommunityTuned bool
	CodingCapable  bool
	CodingFocused  bool
}

type ModelEvidenceCoverage struct {
	EngineCount   int
	HardwareCount int
	RunCount      int
	OtherTrackAvg float64
}

func computeFamilyEvidenceCoverage(fam RawModel, evidence map[string][]RawEvidence) ModelEvidenceCoverage {
	engines := map[string]bool{}
	hardwares := map[string]bool{}
	otherTrackBest := map[string]float64{}
	runs := 0
	for _, art := range fam.Artifacts {
		for i := range evidence[art.ID] {
			ev := &evidence[art.ID][i]
			if !ev.UsableForRecommendation() {
				continue
			}
			runs++
			if eng := strings.TrimSpace(normalizeEvidenceEngine(ev.Engine)); eng != "" {
				engines[eng] = true
			} else if raw := strings.ToLower(strings.TrimSpace(ev.Engine)); raw != "" {
				engines[raw] = true
			}
			if hw := strings.ToLower(strings.TrimSpace(ev.HardwareLabel)); hw != "" {
				hardwares[hw] = true
			}
			if ev.Suite != "" && ev.Suite != "zh-core" && ev.Passed != nil && ev.Total != nil && *ev.Total > 0 {
				rate := float64(*ev.Passed) / float64(*ev.Total)
				if prev, ok := otherTrackBest[ev.Suite]; !ok || rate > prev {
					otherTrackBest[ev.Suite] = rate
				}
			}
		}
	}
	otherAvg := -1.0
	if len(otherTrackBest) > 0 {
		sum := 0.0
		for _, r := range otherTrackBest {
			sum += r
		}
		otherAvg = sum / float64(len(otherTrackBest))
	}
	return ModelEvidenceCoverage{
		EngineCount:   len(engines),
		HardwareCount: len(hardwares),
		RunCount:      runs,
		OtherTrackAvg: otherAvg,
	}
}

func computeEvidenceConfidence(cov ModelEvidenceCoverage) float64 {
	if cov.RunCount <= 0 {
		return 1.0
	}
	var breadth float64
	if cov.EngineCount >= 2 {
		breadth = clampUnit(0.95 + 0.025*float64(min(cov.EngineCount-2, 1)) + 0.025*float64(min(max(0, cov.HardwareCount-1), 1)))
	} else {
		breadth = clampUnit(0.84 + 0.015*float64(min(max(0, cov.RunCount-1), 4)) + 0.03*float64(min(max(0, cov.HardwareCount-1), 1)))
	}
	crossFactor := 0.95
	if cov.OtherTrackAvg >= 0 {
		floor := 0.80
		if cov.EngineCount >= 2 {
			floor = 0.88
		}
		crossFactor = clampUnit(floor + (1.0-floor)*clampUnit((cov.OtherTrackAvg-0.50)/0.45))
	}
	return clampUnit(breadth * crossFactor)
}

var (
	reTotalParamsB  = regexp.MustCompile(`(?i)\b(\d+(?:\.\d+)?)\s*b\b`)
	reTotalParamsM  = regexp.MustCompile(`(?i)\b(\d+(?:\.\d+)?)\s*m\b`)
	reActiveParamsB = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])a(\d+(?:\.\d+)?)\s*b\b`)
	reActiveInParen = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*b\s+active\b`)
	reExpertsOnly   = regexp.MustCompile(`(?i)\b(\d+)\s*e\b`)
	reQuantBPW      = regexp.MustCompile(`(?i)(\d+(?:\.\d+)?)\s*bpw\b`)
)

func ParseParamsBillions(params string, capabilities []string) (totalB, activeB float64, isMoE bool) {
	raw := strings.TrimSpace(params)
	isMoE = slices.Contains(capabilities, "moe") || strings.Contains(strings.ToLower(raw), "moe")
	if m := reTotalParamsB.FindStringSubmatch(raw); len(m) >= 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil && v > 0 {
			totalB = v
		}
	} else if m := reTotalParamsM.FindStringSubmatch(raw); len(m) >= 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil && v > 0 {
			totalB = v / 1000.0
		}
	}
	if m := reActiveParamsB.FindStringSubmatch(raw); len(m) >= 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil && v > 0 {
			activeB = v
			isMoE = true
		}
	} else if m := reActiveInParen.FindStringSubmatch(raw); len(m) >= 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil && v > 0 {
			activeB = v
			isMoE = true
		}
	}
	if totalB <= 0 && reExpertsOnly.MatchString(raw) {
		isMoE = true
	}
	if activeB <= 0 && totalB > 0 {
		if isMoE {
			activeB = max(1.0, totalB*0.14)
		} else {
			activeB = totalB
		}
	}
	if totalB > 0 && activeB > totalB {
		activeB = totalB
	}
	if totalB > 0 && activeB < totalB*0.85 {
		isMoE = true
	}
	return totalB, activeB, isMoE
}

func ParseQuantBits(quant, artifactID string) float64 {
	q := strings.ToLower(strings.TrimSpace(quant))
	if q == "" {
		q = strings.ToLower(strings.TrimSpace(artifactID))
	}
	if m := reQuantBPW.FindStringSubmatch(q); len(m) >= 2 {
		if v, err := strconv.ParseFloat(m[1], 64); err == nil && v > 0 && v <= 32 {
			return v
		}
	}
	switch {
	case strings.Contains(q, "bf16"), strings.Contains(q, "fp16"), strings.Contains(q, "f16"):
		return 16.0
	case strings.Contains(q, "q8_0"), strings.Contains(q, "8bit"), strings.Contains(q, "8-bit"), strings.Contains(q, "fp8"), strings.Contains(q, "mxfp8"):
		return 8.0
	case strings.Contains(q, "q6_k"), strings.Contains(q, "6bit"), strings.Contains(q, "6-bit"), strings.Contains(q, "oq6"), strings.Contains(q, "ad-6bit"):
		return 6.5
	case strings.Contains(q, "q5_k"), strings.Contains(q, "5bit"), strings.Contains(q, "5-bit"), strings.Contains(q, "ad-5bit"):
		return 5.3
	case strings.Contains(q, "q4_k_xl"), strings.Contains(q, "ud-q4"):
		return 4.6
	case strings.Contains(q, "q4_k_m"), strings.Contains(q, "q4_k_s"), strings.Contains(q, "4bit"), strings.Contains(q, "4-bit"), strings.Contains(q, "oq4"), strings.Contains(q, "mxfp4"):
		return 4.4
	case strings.Contains(q, "iq4_xs"), strings.Contains(q, "iq4_nl"), strings.Contains(q, "iq4"):
		return 4.2
	case strings.Contains(q, "q3_k_xl"):
		return 3.8
	case strings.Contains(q, "q3_k_m"), strings.Contains(q, "q3_k_s"), strings.Contains(q, "3bit"), strings.Contains(q, "3-bit"), strings.Contains(q, "ad-3bit"):
		return 3.4
	case strings.Contains(q, "iq3_s"), strings.Contains(q, "iq3_m"):
		return 3.3
	case strings.Contains(q, "iq3_xxs"), strings.Contains(q, "iq3_xs"):
		return 3.1
	case strings.Contains(q, "q2_k_xl"), strings.Contains(q, "q2_k"), strings.Contains(q, "q2_0"):
		return 2.7
	case strings.Contains(q, "pq2"), strings.Contains(q, "iq2_s"), strings.Contains(q, "2bit"), strings.Contains(q, "2-bit"), strings.Contains(q, "ad-2bit"):
		return 2.3
	case strings.Contains(q, "iq2_xxs"), strings.Contains(q, "iq2_xs"):
		return 2.1
	case strings.Contains(q, "ptq1"), strings.Contains(q, "iq1"), strings.Contains(q, "1bit"), strings.Contains(q, "1.58"):
		return 1.5
	case strings.Contains(q, "ninfer"), strings.Contains(q, "trellis"):
		return 2.5
	default:
		return 0
	}
}

func classifyCodingTraits(id, title string, capabilities, intents []string) (capable, focused bool) {
	capable = slices.Contains(capabilities, "coding") || slices.Contains(intents, "coding")
	lower := strings.ToLower(id + " " + title)
	focused = strings.Contains(lower, "coding") || strings.Contains(lower, "coder") || strings.Contains(lower, "codestral")
	if focused {
		capable = true
	}
	return capable, focused
}

func ExtractModelTraits(fam RawModel, art RawArtifact) ModelTraits {
	totalB, activeB, isMoE := ParseParamsBillions(fam.Params, fam.Capabilities)
	quantBits := ParseQuantBits(art.Quantization, art.ID)
	if totalB <= 0 && art.DownloadBytes > 0 {
		bits := quantBits
		if bits <= 0 {
			bits = 4.5
		}
		bytesPerB := bits / 8.0
		totalB = (float64(art.DownloadBytes) / 1e9) / max(bytesPerB, 0.2)
		if isMoE {
			activeB = max(1.0, totalB*0.14)
		} else {
			activeB = totalB
		}
	}
	codingCap, codingFocus := classifyCodingTraits(fam.ID, fam.Title, fam.Capabilities, fam.Intents)
	return ModelTraits{
		TotalParamsB:   totalB,
		ActiveParamsB:  activeB,
		QuantBits:      quantBits,
		IsMoE:          isMoE,
		CommunityTuned: IsCommunityTunedCapabilities(fam.Capabilities),
		CodingCapable:  codingCap,
		CodingFocused:  codingFocus,
	}
}

func (t ModelTraits) ActiveWeightGB(downloadBytes int64) float64 {
	dlGB := float64(downloadBytes) / float64(GiB)
	if dlGB <= 0 {
		if t.ActiveParamsB > 0 {
			bits := t.QuantBits
			if bits <= 0 {
				bits = 4.5
			}
			return max(0.45, t.ActiveParamsB*(bits/8.0))
		}
		return 4.0
	}
	ratio := 1.0
	if t.IsMoE && t.TotalParamsB > 0 && t.ActiveParamsB > 0 {
		ratio = min(1.0, max(0.09, t.ActiveParamsB/t.TotalParamsB))
		ratio = min(1.0, ratio+0.06)
	}
	return max(0.45, dlGB*ratio)
}

func isGPUBackend(backend string) bool {
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "metal", "cuda", "hip", "rocm":
		return true
	default:
		return false
	}
}

func backendBandwidthEfficiency(backend string, fitLevel FitTier) float64 {
	if fitLevel == FitHybrid {
		return 0.24
	}
	switch strings.ToLower(strings.TrimSpace(backend)) {
	case "cpu":
		return 0.42
	case "metal":
		return 0.58
	default:
		return 0.54
	}
}

func EstimateDeviceSpeedTPS(
	hwCap DeviceCapability,
	traits ModelTraits,
	engineName string,
	fit FitResult,
	downloadBytes int64,
	ev *RawEvidence,
	referenceOnly bool,
) float64 {
	if ev != nil && positive(ev.SpeedTPS) && !referenceOnly {
		return *ev.SpeedTPS
	}
	if ev != nil && positive(ev.SpeedTPS) && hwCap.Known && hwCap.BandwidthGBs > 0 && fit.Level != FitHybrid {
		sameBackend := slices.Contains(ev.Backends, fit.Backend) ||
			(fit.Backend == "hip" && slices.Contains(ev.Backends, "rocm")) ||
			(fit.Backend == "rocm" && slices.Contains(ev.Backends, "hip"))
		crossGPU := !sameBackend && isGPUBackend(fit.Backend) && slices.ContainsFunc(ev.Backends, isGPUBackend)
		if (sameBackend || crossGPU) && ev.matchesEngine(engineName) {
			if refBW := EstimateReferenceBandwidthGBs(ev.HardwareLabel, ev.Backends); refBW > 0 {
				ratio := hwCap.BandwidthGBs / refBW
				exp := 0.82
				if crossGPU {
					exp = 0.78
				}
				scale := math.Pow(min(max(ratio, 0.15), 6.0), exp)
				return min(max(*ev.SpeedTPS*scale, 0.5), 450.0)
			}
		}
	}
	if !hwCap.Known || hwCap.BandwidthGBs <= 0 {
		if ev != nil && positive(ev.SpeedTPS) {
			return *ev.SpeedTPS
		}
		return 0
	}
	activeGB := traits.ActiveWeightGB(downloadBytes)
	effBW := hwCap.BandwidthGBs
	if fit.Level == FitHybrid {
		hostBW := estimateCPUBandwidth("", hwCap.LogicalCPUs, hwCap.HostRAMGB, hwCap.HasAVX512)
		effBW = min(hwCap.BandwidthGBs, hostBW*1.8+hwCap.BandwidthGBs*0.12)
	}
	eff := backendBandwidthEfficiency(fit.Backend, fit.Level)
	tps := (effBW * eff) / activeGB
	return min(max(tps, 0.5), 350.0)
}

func variantToCandidate(fam RecommendedModel, v RecommendedVariant) Candidate {
	traits := v.traits
	if traits.TotalParamsB == 0 && traits.QuantBits == 0 && (fam.Params != "" || v.Quantization != "" || len(fam.Capabilities) > 0) {
		totalB, activeB, isMoE := ParseParamsBillions(fam.Params, fam.Capabilities)
		codingCap, codingFocus := classifyCodingTraits(fam.ID, fam.Title, fam.Capabilities, fam.Intents)
		traits = ModelTraits{
			TotalParamsB: totalB, ActiveParamsB: activeB, QuantBits: ParseQuantBits(v.Quantization, v.ID),
			IsMoE: isMoE, CommunityTuned: IsCommunityTunedCapabilities(fam.Capabilities),
			CodingCapable: codingCap, CodingFocused: codingFocus,
		}
	}
	estGB := 0.0
	if v.Fit.MemUsedBytes > 0 {
		estGB = float64(v.Fit.MemUsedBytes) / float64(GiB)
	} else if v.DownloadBytes > 0 {
		estGB = v.EstimatedLaunchGB()
	}
	return Candidate{
		Fit:                v.Fit,
		Evidence:           v.Evidence,
		QualityPrior:       v.qualityPrior,
		Hardware:           v.hw,
		Traits:             traits,
		EvidenceCov:        v.evidenceCov,
		Engine:             v.Engine,
		DownloadBytes:      v.DownloadBytes,
		EstimatedMemGB:     estGB,
		RecommendedContext: v.RecommendedContext,
		Ready:              v.Ready,
		ReferenceOnly:      v.ReferenceOnly,
		QualityRank:        v.QualityRank,
		FeaturedRank:       fam.FeaturedRank,
	}
}
