//go:build darwin

package catalog

import (
	"runtime"
	"strings"

	"golang.org/x/sys/unix"
)

func detectLocalHardwarePlatform(diskPath string) HardwareProfile {
	hw := HardwareProfile{Platform: "Darwin", Backend: "cpu"}
	if mem, err := unix.SysctlUint64("hw.memsize"); err == nil && mem > 0 {
		hw.RAMTotalBytes = int64(mem)
	}
	var st unix.Statfs_t
	if err := unix.Statfs(diskPath, &st); err == nil {
		if free := int64(st.Bavail) * int64(st.Bsize); free >= 0 {
			hw.DiskFreeBytes = &free
		}
	}
	osVer, _ := unix.Sysctl("kern.osproductversion")
	brand, _ := unix.Sysctl("machdep.cpu.brand_string")
	isArm64 := runtime.GOARCH == "arm64"
	if !isArm64 {
		v, err := unix.SysctlUint32("hw.optional.arm64")
		isArm64 = err == nil && v == 1
	}
	verTuple := parseVersion(osVer, 3)
	if isArm64 && (verTuple == nil || compareVersionTuple(verTuple, []int{MinMacOSMetalMajor, MinMacOSMetalMinor}) >= 0) {
		hw.Backend = "metal"
		hw.VRAMBytes = int64(float64(hw.RAMTotalBytes) * 0.75)
		hw.GPULabel = firstNonEmpty(strings.TrimSpace(brand), "Apple Silicon")
	}
	return hw
}
