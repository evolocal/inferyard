package preflight

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"inferyard/internal/catalog"
	"inferyard/internal/engine"
)

var contextStepDownTiers = []int64{262144, 204800, 131072, 65536, 32768, 16384, 8192, 4096, 2048}

func estimateBreakdown(modelBytes, contextSize int64, kvFactor float64, arch catalog.ModelKVArch) (weightsBytes, kvBytes, totalBytes int64) {
	if modelBytes <= 0 {
		return 0, 0, 0
	}
	w, kv, tot := catalog.EstimateWeightsAndKVBytes(modelBytes, contextSize, kvFactor, arch)
	if tot > 0 {
		return w, kv, tot
	}
	fallback := catalog.EstimateMemoryBytes(modelBytes)
	kvOnly := catalog.EstimateKVBytes(modelBytes, contextSize, kvFactor, arch)
	return fallback, kvOnly, fallback + kvOnly
}

func resolveHardwareCapBytes(spec TargetSpec, hw catalog.HardwareProfile) (poolCap, hostCap int64, isDiscreteGPU bool) {
	if hw.RAMTotalBytes > 0 {
		hostCap = int64(float64(hw.RAMTotalBytes) * catalog.HostMemoryFraction)
	}
	if spec.GPULayers != nil && *spec.GPULayers == 0 {
		return hostCap, hostCap, false
	}
	backend := strings.ToLower(strings.TrimSpace(hw.Backend))
	switch backend {
	case "metal":
		if hw.VRAMBytes > 0 {
			return hw.VRAMBytes, hostCap, false
		}
		return hostCap, hostCap, false
	case "cuda", "hip", "rocm":
		if hw.VRAMBytes > 0 {
			return int64(float64(hw.VRAMBytes) * catalog.VRAMFraction), hostCap, true
		}
		return hostCap, hostCap, false
	default:
		return hostCap, hostCap, false
	}
}

func resolveLiveFreeBytes(hw HardwareSnapshot, useVRAM bool) *int64 {
	if hw.LiveFreeBytes != nil && *hw.LiveFreeBytes >= 0 {
		v := *hw.LiveFreeBytes
		return &v
	}
	if useVRAM {
		if hw.Profile.VRAMAvailableBytes != nil && *hw.Profile.VRAMAvailableBytes >= 0 {
			v := *hw.Profile.VRAMAvailableBytes
			return &v
		}
		return nil
	}
	if hw.Profile.RAMAvailableBytes != nil && *hw.Profile.RAMAvailableBytes >= 0 {
		v := *hw.Profile.RAMAvailableBytes
		return &v
	}
	return nil
}

func supportsHostOffload(spec TargetSpec) bool {
	fmtLow := strings.ToLower(strings.TrimSpace(spec.Format))
	if fmtLow == string(engine.ModelFormatGGUF) || fmtLow == string(engine.ModelFormatNInfer) {
		return true
	}
	if drv, ok := engine.Lookup(spec.EngineFamily); ok {
		pf := drv.Meta().PrimaryFormat
		return pf == engine.ModelFormatGGUF || pf == engine.ModelFormatNInfer
	}
	return false
}

func checkPlatformCompatibility(spec TargetSpec, hw catalog.HardwareProfile) string {
	sys := strings.TrimSpace(hw.Platform)
	backend := strings.ToLower(strings.TrimSpace(hw.Backend))
	if fam := strings.TrimSpace(spec.EngineFamily); fam != "" {
		if hwSpec, ok := engine.HardwareOf(fam); ok && hwSpec.AppleSiliconOnly {
			if sys != "" && !strings.EqualFold(sys, "Darwin") {
				return ReasonPlatformUnsupported
			}
			if backend != "" && backend != "metal" {
				return ReasonBackendUnsupported
			}
			if reason, _ := hwSpec.DarwinHardwareIncompatReason(hw.OSVersion, hw.GPULabel, false); reason != "" {
				return ReasonPlatformUnsupported
			}
		}
	}
	if strings.EqualFold(strings.TrimSpace(spec.Format), "mlx") {
		if sys != "" && !strings.EqualFold(sys, "Darwin") {
			return ReasonPlatformUnsupported
		}
		if backend != "" && backend != "metal" {
			return ReasonBackendUnsupported
		}
	}
	allowedMap := spec.AllowedPlatforms
	if len(allowedMap) == 0 && strings.TrimSpace(spec.Platform) != "" {
		allowedMap = inferAllowedPlatforms(spec.Platform)
	}
	if len(allowedMap) > 0 && sys != "" {
		var allowed []string
		for k, v := range allowedMap {
			if strings.EqualFold(k, sys) {
				allowed = v
				break
			}
		}
		if len(allowed) == 0 {
			return ReasonPlatformUnsupported
		}
		if backend != "" && !backendMatchesAllowed(backend, allowed) && !slices.Contains(allowed, "cpu") {
			return ReasonBackendUnsupported
		}
	}
	return ""
}

func inferAllowedPlatforms(plat string) map[string][]string {
	low := strings.ToLower(strings.TrimSpace(plat))
	switch {
	case strings.HasPrefix(low, "darwin"), strings.HasPrefix(low, "macos"):
		return map[string][]string{"Darwin": {"metal"}}
	case strings.HasPrefix(low, "linux"):
		return map[string][]string{"Linux": {"cuda", "hip", "rocm", "cpu"}}
	case strings.HasPrefix(low, "windows"):
		return map[string][]string{"Windows": {"cuda", "hip", "rocm", "cpu"}}
	default:
		return nil
	}
}

func backendMatchesAllowed(backend string, allowed []string) bool {
	return slices.ContainsFunc(allowed, func(a string) bool {
		al := strings.ToLower(strings.TrimSpace(a))
		return al == backend || (al == "rocm" && backend == "hip") || (al == "hip" && backend == "rocm")
	})
}

func findBestFittingContext(assumedCtx, minCtx, budgetBytes int64, estAt func(int64) int64) int64 {
	if budgetBytes <= 0 {
		return minCtx
	}
	for _, tier := range contextStepDownTiers {
		if tier >= assumedCtx || tier < minCtx {
			continue
		}
		if estAt(tier) <= budgetBytes {
			return tier
		}
	}
	if minCtx < assumedCtx && estAt(minCtx) <= budgetBytes {
		return minCtx
	}
	return minCtx
}

func buildVariantActions(spec TargetSpec, hw catalog.HardwareProfile, assumedCtx int64, kvFactor float64, capBytes int64, requireDiskFit bool) []Action {
	if len(spec.Alternatives) == 0 {
		return nil
	}
	var out []Action
	for _, alt := range spec.Alternatives {
		if strings.TrimSpace(alt.ID) == "" {
			continue
		}
		if requireDiskFit && !alt.DiskOK {
			continue
		}
		if !alt.DiskOK && hw.DiskFreeBytes != nil && alt.Bytes > 0 && *hw.DiskFreeBytes < catalog.DefaultMinDiskBytes(alt.Bytes) {
			continue
		}
		fitLow := strings.ToLower(strings.TrimSpace(alt.Fit))
		if fitLow == "wont_fit" || fitLow == "incompatible" {
			continue
		}
		if capBytes > 0 && alt.Bytes > 0 {
			_, _, altEst := estimateBreakdown(alt.Bytes, assumedCtx, kvFactor, catalog.ModelKVArch{})
			if altEst > capBytes {
				continue
			}
		}
		label := cmp.Or(strings.TrimSpace(alt.Label), strings.TrimSpace(alt.Quantization), alt.ID)
		out = append(out, Action{
			Kind:      ActionSwitchVariant,
			Label:     "Switch to " + label,
			Detail:    fmt.Sprintf("Variant %s fits this host", label),
			VariantID: alt.ID,
		})
		if len(out) >= 2 {
			break
		}
	}
	return out
}

func buildRemoteNodeActions(spec TargetSpec, hw HardwareSnapshot, assumedCtx int64, kvFactor float64) []Action {
	if len(hw.RemoteAlternatives) == 0 {
		return nil
	}
	var out []Action
	for _, node := range hw.RemoteAlternatives {
		if strings.TrimSpace(node.NodeID) == "" {
			continue
		}
		if checkPlatformCompatibility(spec, node.Hardware) != "" {
			continue
		}
		minDisk := spec.MinDiskBytes
		if minDisk <= 0 && spec.ModelBytes > 0 {
			minDisk = catalog.DefaultMinDiskBytes(spec.ModelBytes)
		}
		if !spec.Installed && node.Hardware.DiskFreeBytes != nil && minDisk > 0 && *node.Hardware.DiskFreeBytes < minDisk {
			continue
		}
		poolCap, hostCap, isDiscrete := resolveHardwareCapBytes(spec, node.Hardware)
		effCap := poolCap
		_, _, estBytes := estimateBreakdown(spec.ModelBytes, assumedCtx, kvFactor, spec.KVArch)
		if isDiscrete && supportsHostOffload(spec) && estBytes > poolCap && hostCap >= estBytes {
			effCap = hostCap
		}
		if effCap > 0 && estBytes > effCap {
			continue
		}
		if node.LiveFreeBytes != nil && *node.LiveFreeBytes >= 0 && estBytes > *node.LiveFreeBytes {
			continue
		}
		name := cmp.Or(strings.TrimSpace(node.NodeName), node.NodeID)
		out = append(out, Action{
			Kind:     ActionSwitchNode,
			Label:    "Run on " + name,
			Detail:   fmt.Sprintf("Remote node %s has sufficient resources", name),
			NodeID:   node.NodeID,
			NodeName: name,
		})
		if len(out) >= 2 {
			break
		}
	}
	return out
}

func dedupeActions(in []Action) []Action {
	if len(in) == 0 {
		return []Action{}
	}
	out := make([]Action, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, a := range in {
		key := fmt.Sprintf("%s|%s|%d|%s", a.Kind, a.VariantID, a.ContextSize, a.NodeID)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, a)
	}
	return out
}

func filterOutForceOverride(in []Action) []Action {
	out := make([]Action, 0, len(in))
	for _, a := range in {
		if a.Kind != ActionForceOverride {
			out = append(out, a)
		}
	}
	return out
}
