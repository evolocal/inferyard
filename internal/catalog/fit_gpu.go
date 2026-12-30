package catalog

import (
	"cmp"
	"strings"
)

type discreteGPUChoice struct {
	backend    string
	vram       int64
	label      string
	free       *int64
	computeCap string
}

func discreteGPURank(backend string) int {
	switch backend {
	case "cuda":
		return 3
	case "hip":
		return 2
	case "generic":
		return 1
	default:
		return 0
	}
}

func betterDiscreteGPU(a, b discreteGPUChoice) bool {
	if ra, rb := discreteGPURank(a.backend), discreteGPURank(b.backend); ra != rb {
		return ra > rb
	}
	if a.vram != b.vram {
		return a.vram > b.vram
	}
	if (a.free != nil) != (b.free != nil) {
		return a.free != nil
	}
	if a.free != nil && b.free != nil && *a.free != *b.free {
		return *a.free > *b.free
	}
	return a.label < b.label
}

func detectDiscreteGPU(devices []map[string]any) (string, int64, string, *int64, string, int, int64) {
	var best discreteGPUChoice
	found := false
	var eligibleCount int
	var totalVRAM int64
	for _, dev := range devices {
		if strings.EqualFold(strings.TrimSpace(asString(dev["memory_kind"])), "shared_host") {
			continue
		}
		vram, ok := validBytes(dev["memory_total_bytes"])
		if !ok || vram <= 0 {
			continue
		}
		var cand discreteGPUChoice
		switch strings.ToLower(strings.TrimSpace(asString(dev["vendor"]))) {
		case "nvidia":
			if !isEligibleNVIDIA(dev) {
				continue
			}
			cand = discreteGPUChoice{
				backend:    "cuda",
				vram:       vram,
				label:      cmp.Or(strings.TrimSpace(asString(dev["name"])), "NVIDIA GPU"),
				free:       firstNonnegInt(dev["memory_free_bytes"]),
				computeCap: strings.TrimSpace(asString(dev["compute_capability"])),
			}
		case "amd":
			cand = discreteGPUChoice{
				backend: "hip",
				vram:    vram,
				label:   cmp.Or(strings.TrimSpace(asString(dev["name"])), "AMD GPU"),
				free:    firstNonnegInt(dev["memory_free_bytes"]),
			}
		default:
			continue
		}
		eligibleCount++
		totalVRAM += vram
		if !found || betterDiscreteGPU(cand, best) {
			best, found = cand, true
		}
	}
	if !found {
		return "cpu", 0, "", nil, "", 0, 0
	}
	return best.backend, best.vram, best.label, best.free, best.computeCap, eligibleCount, totalVRAM
}

func selectLaunchPoolGPU(devices []memorySnapshotGPU) (int64, *int64, bool) {
	var best discreteGPUChoice
	found := false
	for _, d := range devices {
		if strings.EqualFold(strings.TrimSpace(d.Kind), "shared_host") || d.Total <= 0 {
			continue
		}
		var freePtr *int64
		if d.Free != nil && *d.Free >= 0 {
			v := *d.Free
			freePtr = &v
		}
		vendor := strings.ToLower(strings.TrimSpace(d.Vendor))
		backend := ""
		switch vendor {
		case "nvidia":
			if d.ComputeCapability != "" && !isEligibleNVIDIA(map[string]any{"compute_capability": d.ComputeCapability}) {
				continue
			}
			backend = "cuda"
		case "amd":
			backend = "hip"
		case "":
			backend = "generic"
		default:
			continue
		}
		cand := discreteGPUChoice{
			backend: backend,
			vram:    d.Total,
			label:   strings.TrimSpace(d.Name),
			free:    freePtr,
		}
		if !found || betterDiscreteGPU(cand, best) {
			best, found = cand, true
		}
	}
	if !found {
		return 0, nil, false
	}
	return best.vram, best.free, true
}
