//go:build linux

package catalog

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

func detectLocalHardwarePlatform(diskPath string) HardwareProfile {
	hw := HardwareProfile{Platform: "Linux", Backend: "cpu"}
	if raw, err := os.ReadFile("/proc/meminfo"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			f := strings.Fields(line)
			if len(f) < 2 {
				continue
			}
			kib, err := strconv.ParseInt(f[1], 10, 64)
			if err != nil || kib < 0 {
				continue
			}
			if f[0] == "MemTotal:" {
				hw.RAMTotalBytes = kib * 1024
			} else if f[0] == "MemAvailable:" {
				avail := kib * 1024
				hw.RAMAvailableBytes = &avail
			}
		}
	}
	var st unix.Statfs_t
	if err := unix.Statfs(diskPath, &st); err == nil {
		if free := int64(st.Bavail) * int64(st.Bsize); free >= 0 {
			hw.DiskFreeBytes = &free
		}
	}
	if vram, name, ok := probeNVIDIAGPU(); ok {
		hw.Backend, hw.VRAMBytes, hw.GPULabel = "cuda", vram, name
		return hw
	}
	if matches, err := filepath.Glob("/sys/class/drm/card*/device/mem_info_vram_total"); err == nil {
		var best int64
		for _, p := range matches {
			vb, err := os.ReadFile(filepath.Join(filepath.Dir(p), "vendor"))
			if err != nil || !strings.EqualFold(strings.TrimSpace(string(vb)), "0x1002") {
				continue
			}
			if raw, err := os.ReadFile(p); err == nil {
				if v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && v > best {
					best = v
				}
			}
		}
		if best > 0 {
			hw.Backend, hw.VRAMBytes, hw.GPULabel = "hip", best, "AMD GPU"
		}
	}
	return hw
}
