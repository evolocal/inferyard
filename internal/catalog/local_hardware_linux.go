//go:build linux

package catalog

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func detectLocalHardwarePlatform(diskPath string) HardwareProfile {
	hw := HardwareProfile{Platform: "Linux", Backend: "cpu", LogicalCPUs: runtime.NumCPU()}
	if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		gotModel, gotFlags := false, false
		for line := range strings.SplitSeq(string(raw), "\n") {
			k, v, ok := strings.Cut(line, ":")
			if !ok {
				continue
			}
			key := strings.TrimSpace(k)
			if !gotModel && key == "model name" {
				hw.CPUModel = strings.TrimSpace(v)
				hw.cpuLabel = hw.CPUModel
				gotModel = true
			} else if !gotFlags && key == "flags" {
				hasAVX2, hasAVX512 := false, false
				for f := range strings.FieldsSeq(v) {
					if f == "avx2" {
						hasAVX2 = true
					} else if f == "avx512f" {
						hasAVX512 = true
					}
				}
				hw.AVX2, hw.AVX512, gotFlags = &hasAVX2, &hasAVX512, true
			}
			if gotModel && gotFlags {
				break
			}
		}
	}
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		for line := range strings.SplitSeq(string(raw), "\n") {
			if f := strings.Fields(line); len(f) >= 2 {
				if kib, err := strconv.ParseInt(f[1], 10, 64); err == nil && kib >= 0 {
					if f[0] == "MemTotal:" {
						hw.RAMTotalBytes = kib * 1024
					} else if f[0] == "MemAvailable:" {
						avail := kib * 1024
						hw.RAMAvailableBytes = &avail
					}
				}
			}
		}
	}
	var st unix.Statfs_t
	if unix.Statfs(diskPath, &st) == nil {
		if free := int64(st.Bavail) * int64(st.Bsize); free >= 0 {
			hw.DiskFreeBytes = &free
		}
	}
	if vram, name, capStr, gpuCount, totalVRAM, ok := probeNVIDIAGPU(); ok {
		hw.Backend, hw.VRAMBytes, hw.GPULabel = "cuda", vram, name
		hw.ComputeCapability, hw.MultiGPUCount, hw.TotalVRAMBytes = capStr, gpuCount, totalVRAM
		return hw
	}
	var best, totalAMD int64
	var amdCount int
	matches, _ := filepath.Glob("/sys/class/drm/card*/device/mem_info_vram_total")
	for _, p := range matches {
		if vb, err := os.ReadFile(filepath.Join(filepath.Dir(p), "vendor")); err == nil && strings.EqualFold(strings.TrimSpace(string(vb)), "0x1002") {
			if raw, err := os.ReadFile(p); err == nil {
				if v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && v > 0 {
					amdCount++
					totalAMD += v
					if v > best {
						best = v
					}
				}
			}
		}
	}
	if best > 0 {
		hw.Backend, hw.VRAMBytes, hw.GPULabel = "hip", best, "AMD GPU"
		if amdCount > 1 {
			hw.MultiGPUCount, hw.TotalVRAMBytes = amdCount, totalAMD
		}
	}
	return hw
}
