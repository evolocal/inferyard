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
		for line := range strings.SplitSeq(string(raw), "\n") {
			if k, v, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(k) == "model name" {
				hw.CPUModel = strings.TrimSpace(v)
				hw.cpuLabel = hw.CPUModel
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
	if vram, name, ok := probeNVIDIAGPU(); ok {
		hw.Backend, hw.VRAMBytes, hw.GPULabel = "cuda", vram, name
		return hw
	}
	var best int64
	matches, _ := filepath.Glob("/sys/class/drm/card*/device/mem_info_vram_total")
	for _, p := range matches {
		if vb, err := os.ReadFile(filepath.Join(filepath.Dir(p), "vendor")); err == nil && strings.EqualFold(strings.TrimSpace(string(vb)), "0x1002") {
			if raw, err := os.ReadFile(p); err == nil {
				if v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && v > best {
					best = v
				}
			}
		}
	}
	if best > 0 {
		hw.Backend, hw.VRAMBytes, hw.GPULabel = "hip", best, "AMD GPU"
	}
	return hw
}
