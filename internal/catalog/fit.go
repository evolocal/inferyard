package catalog

import (
	"math"
	"slices"
	"sort"
	"strings"
)

// EstimateMemoryBytes returns the default runtime memory estimate for downloadBytes.
func EstimateMemoryBytes(downloadBytes int64) int64 {
	return int64(float64(downloadBytes)*1.2) + GiB
}

// DefaultMinDiskBytes returns the default disk requirement for downloadBytes.
func DefaultMinDiskBytes(downloadBytes int64) int64 {
	return int64(float64(downloadBytes)*1.15) + GiB
}

type fitContext struct {
	system    string
	backend   string
	ramTotal  int64
	vramBytes int64
	diskFree  *int64
	estMem    int64
	minRAM    int64
	minDisk   int64
	minVRAM   int64
	maxVRAM   int64
	capBytes  int64
	ratio     float64
	isHybrid  bool
}

func (c fitContext) result(level FitTier, reasonCode string, reasonBytes *int64, reasonText string) FitResult {
	return FitResult{
		Level:        level,
		Backend:      c.backend,
		ReasonCode:   reasonCode,
		ReasonBytes:  reasonBytes,
		ReasonText:   reasonText,
		MemUsedBytes: c.estMem,
		MemCapBytes:  c.capBytes,
		MemRatio:     c.ratio,
	}
}

func memRatio(estMem, capBytes int64) float64 {
	if capBytes <= 0 {
		return 1.0
	}
	ratio := float64(estMem) / float64(capBytes)
	if ratio > 1.0 {
		ratio = 1.0
	}
	return math.RoundToEven(ratio*1000) / 1000
}

func buildFitContext(art RawArtifact, profile RawProfile, hw HardwareProfile) fitContext {
	backend := hw.Backend
	if backend == "" {
		backend = "cpu"
	}
	engine := profile.Engine
	if engine == "" {
		engine = "llama-cpp"
	}
	isHybrid := engine == "strata" || engine == "strata-poly"
	estMem := profile.EstimatedMemBytes
	if estMem == 0 {
		estMem = EstimateMemoryBytes(art.DownloadBytes)
	}
	minRAM := profile.MinRAMBytes
	if minRAM == 0 {
		minRAM = estMem
	}
	minDisk := profile.MinDiskBytes
	if minDisk == 0 {
		minDisk = DefaultMinDiskBytes(art.DownloadBytes)
	}
	capBytes := hw.VRAMBytes
	if isHybrid || backend == "cpu" {
		capBytes = hw.RAMTotalBytes
	}
	var minVRAM, maxVRAM int64
	if profile.MinVRAMBytes != nil {
		minVRAM = *profile.MinVRAMBytes
	}
	if profile.MaxVRAMBytes != nil {
		maxVRAM = *profile.MaxVRAMBytes
	}
	return fitContext{
		system:    hw.Platform,
		backend:   backend,
		ramTotal:  hw.RAMTotalBytes,
		vramBytes: hw.VRAMBytes,
		diskFree:  hw.DiskFreeBytes,
		estMem:    estMem,
		minRAM:    minRAM,
		minDisk:   minDisk,
		minVRAM:   minVRAM,
		maxVRAM:   maxVRAM,
		capBytes:  capBytes,
		ratio:     memRatio(estMem, capBytes),
		isHybrid:  isHybrid,
	}
}

func inferDefaultPlatforms(artPlatform string) map[string][]string {
	plat := strings.ToLower(strings.TrimSpace(artPlatform))
	switch {
	case strings.HasPrefix(plat, "darwin"):
		return map[string][]string{"Darwin": {"metal"}}
	case strings.HasPrefix(plat, "linux"):
		return map[string][]string{"Linux": {"cuda", "rocm", "cpu"}}
	case strings.HasPrefix(plat, "windows"):
		return map[string][]string{"Windows": {"cuda", "rocm", "cpu"}}
	default:
		return nil
	}
}

func applyPlatformGate(art RawArtifact, profile RawProfile, ctx fitContext) (fitContext, *FitResult) {
	platforms := profile.Platforms
	if len(platforms) == 0 {
		platforms = inferDefaultPlatforms(art.Platform)
		if len(platforms) == 0 {
			return ctx, nil
		}
	}
	allowed := platforms[ctx.system]
	if len(allowed) == 0 {
		keys := make([]string, 0, len(platforms))
		for k := range platforms {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		res := ctx.result(FitIncompatible, "platform_unsupported", nil, strings.Join(keys, "/"))
		return ctx, &res
	}
	if slices.Contains(allowed, ctx.backend) {
		return ctx, nil
	}
	if slices.Contains(allowed, "cpu") && !ctx.isHybrid {
		ctx.backend = "cpu"
		ctx.capBytes = ctx.ramTotal
		ctx.ratio = memRatio(ctx.estMem, ctx.ramTotal)
		return ctx, nil
	}
	res := ctx.result(FitIncompatible, "backend_unsupported", nil, strings.Join(allowed, "/"))
	return ctx, &res
}

func evaluateHybridFit(profile RawProfile, ctx fitContext) FitResult {
	var sizing PolystrataSizing
	if profile.PolystrataSizing != nil {
		sizing = *profile.PolystrataSizing
	}
	if ctx.system == "Darwin" {
		macRes := sizing.MacResidentBytes
		if macRes == 0 {
			macRes = ctx.estMem
		}
		factor := 0.70
		if ctx.ramTotal < 64*GiB {
			factor = 0.75
		}
		macBudget := int64(float64(ctx.ramTotal) * factor)
		if ctx.ramTotal <= 0 || macRes > macBudget {
			need := int64(float64(macRes) / 0.70)
			return ctx.result(FitIncompatible, "insufficient_ram", &need, "")
		}
		return ctx.result(FitHybrid, "hybrid_offload", nil, "")
	}
	needVRAM := ctx.minVRAM
	needRAM := sizing.RAMNeededBytes
	if needRAM == 0 {
		needRAM = ctx.minRAM
	}
	if needVRAM > 0 && ctx.vramBytes+VRAMTolerance < needVRAM {
		return ctx.result(FitIncompatible, "insufficient_vram", &needVRAM, "")
	}
	if ctx.ramTotal > 0 && ctx.ramTotal+HybridPCExtraRAMTolerance < needRAM {
		return ctx.result(FitIncompatible, "insufficient_ram", &needRAM, "")
	}
	return ctx.result(FitHybrid, "hybrid_offload", nil, "")
}

func scoreGPUHeadroomTier(capBytes, estMem int64) (FitTier, string) {
	if capBytes >= int64(float64(estMem)*1.35) {
		return FitOptimal, "optimal_headroom"
	}
	if capBytes >= int64(float64(estMem)*1.05) {
		return FitFits, "fits_recommended_context"
	}
	if capBytes >= int64(float64(estMem)*0.90) {
		return FitTight, "tight_memory"
	}
	return FitIncompatible, "insufficient_vram"
}

func scoreCPUHeadroomTier(capBytes, estMem int64) (FitTier, string) {
	if capBytes >= int64(float64(estMem)*1.4) {
		return FitFits, "cpu_runs"
	}
	return FitTight, "tight_memory"
}

func evaluateStandardFit(ctx fitContext) FitResult {
	if ctx.minVRAM > 0 && ctx.backend != "cpu" && ctx.vramBytes+VRAMTolerance < ctx.minVRAM {
		need := ctx.minVRAM
		return ctx.result(FitIncompatible, "insufficient_vram", &need, "")
	}
	if ctx.ramTotal > 0 && ctx.ramTotal < ctx.minRAM {
		need := ctx.minRAM
		return ctx.result(FitIncompatible, "insufficient_ram", &need, "")
	}
	if ctx.maxVRAM > 0 && ctx.vramBytes > ctx.maxVRAM {
		return ctx.result(FitFits, "smaller_tier_available", nil, "")
	}
	if ctx.backend == "cpu" {
		tier, reason := scoreCPUHeadroomTier(ctx.capBytes, ctx.estMem)
		return ctx.result(tier, reason, nil, "")
	}
	tier, reason := scoreGPUHeadroomTier(ctx.capBytes, ctx.estMem)
	if tier == FitIncompatible {
		need := max(ctx.estMem, ctx.minVRAM)
		return ctx.result(tier, reason, &need, "")
	}
	return ctx.result(tier, reason, nil, "")
}

// EvaluateArtifactFit computes the unified 5-tier fit result matching fit.py:evaluate_artifact_fit.
func EvaluateArtifactFit(art RawArtifact, profile RawProfile, hw HardwareProfile) FitResult {
	ctx := buildFitContext(art, profile, hw)
	gated, rejected := applyPlatformGate(art, profile, ctx)
	if rejected != nil {
		return *rejected
	}
	if gated.diskFree != nil && *gated.diskFree < gated.minDisk {
		need := gated.minDisk
		return gated.result(FitIncompatible, "insufficient_disk", &need, "")
	}
	if gated.isHybrid {
		// The resident estimate uses host RAM. The selected card still needs
		// enough free VRAM for the part that must stay on the GPU.
		if free := hw.VRAMAvailableBytes; free != nil && *free >= 0 {
			gated.vramBytes = min(gated.vramBytes, *free)
		}
		return evaluateHybridFit(profile, gated)
	}
	return evaluateStandardFit(gated)
}

func profileArgsForBackend(profile RawProfile, backend string) []string {
	if backend == "cpu" {
		return copyStringsOrEmpty(profile.CPURecommendedArgs)
	}
	if profile.RecommendedArgsBackends != nil && !slices.Contains(profile.RecommendedArgsBackends, backend) {
		return []string{}
	}
	return copyStringsOrEmpty(profile.RecommendedArgs)
}

func fitRank(level FitTier) int {
	switch level {
	case FitOptimal:
		return 4
	case FitFits:
		return 3
	case FitTight, FitHybrid:
		return 2
	default:
		return 0
	}
}

func copyStringsOrEmpty(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	out := make([]string, len(in))
	copy(out, in)
	return out
}
