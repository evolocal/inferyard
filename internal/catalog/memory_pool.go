package catalog

import "encoding/json"

// MemoryPool describes the launch budget before subtracting live services.
type MemoryPool struct {
	TotalGB, AvailableGB, CapGB, SnapshotFreeGB float64
	HasSnapshotFree, Unified, UsingHostPool     bool
	Known                                       bool
}

func memoryPool(total int64, free *int64, host, unified bool) MemoryPool {
	fraction := GPUMemoryFraction
	if host {
		fraction = HostMemoryFraction
	}
	if total <= 0 {
		if free == nil || *free < 0 {
			return MemoryPool{}
		}
		total, fraction = *free, 1
	}
	gb := float64(total) / float64(GiB)
	capGB := roundMemoryGB(gb * fraction)
	pool := MemoryPool{TotalGB: roundMemoryGB(gb), CapGB: capGB, AvailableGB: capGB, UsingHostPool: host, Unified: unified, Known: true}
	if free != nil && *free >= 0 {
		pool.HasSnapshotFree = true
		pool.SnapshotFreeGB = roundMemoryGB(float64(*free) / float64(GiB))
		pool.AvailableGB = min(pool.SnapshotFreeGB, capGB)
	}
	return pool
}

type memorySnapshot struct {
	AppleSilicon bool   `json:"apple_silicon"`
	Total        int64  `json:"memory_total_bytes"`
	Available    *int64 `json:"memory_available_bytes"`
	GPU          struct {
		Devices []struct {
			Kind  string `json:"memory_kind"`
			Total int64  `json:"memory_total_bytes"`
			Free  *int64 `json:"memory_free_bytes"`
		} `json:"devices"`
	} `json:"gpu"`
}

func (hw memorySnapshot) discretePool() MemoryPool {
	if hw.AppleSilicon {
		return MemoryPool{}
	}
	var total, free int64
	var available *int64
	for _, d := range hw.GPU.Devices {
		if d.Kind == "shared_host" {
			continue
		}
		total += max(0, d.Total)
		if d.Free != nil && *d.Free >= 0 {
			free += *d.Free
			available = &free
		}
	}
	if total <= 0 {
		return MemoryPool{}
	}
	return memoryPool(total, available, false, false)
}

// LaunchMemoryPools returns the host and default service pools. A unified
// memory machine uses the host pool for both.
func LaunchMemoryPools(snapshot []byte) (host, primary MemoryPool) {
	var doc struct {
		memorySnapshot
		Hardware *memorySnapshot `json:"hardware"`
	}
	if json.Unmarshal(snapshot, &doc) != nil {
		return MemoryPool{}, MemoryPool{}
	}
	hw := doc.memorySnapshot
	if doc.Hardware != nil {
		hw = *doc.Hardware
	}
	gpu := hw.discretePool()
	host = memoryPool(hw.Total, hw.Available, true, !gpu.Known)
	if gpu.Known {
		return host, gpu
	}
	return host, host
}
