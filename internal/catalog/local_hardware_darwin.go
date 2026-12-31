//go:build darwin

package catalog

import (
	"cmp"
	"runtime"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

func detectLocalHardwarePlatform(diskPath string) HardwareProfile {
	hw := HardwareProfile{Platform: "Darwin", Backend: "cpu"}
	if mem, err := unix.SysctlUint64("hw.memsize"); err == nil && mem > 0 {
		hw.RAMTotalBytes = int64(mem)
	}
	var st unix.Statfs_t
	if unix.Statfs(diskPath, &st) == nil {
		if free := int64(st.Bavail) * int64(st.Bsize); free >= 0 {
			hw.DiskFreeBytes = &free
		}
	}
	osVer, _ := unix.Sysctl("kern.osproductversion")
	brand, _ := unix.Sysctl("machdep.cpu.brand_string")
	hw.OSVersion = strings.TrimSpace(osVer)
	hw.cpuLabel = strings.TrimSpace(brand)
	hw.CPUModel = hw.cpuLabel
	hw.LogicalCPUs = runtime.NumCPU()
	isArm64 := runtime.GOARCH == "arm64"
	if !isArm64 {
		v, err := unix.SysctlUint32("hw.optional.arm64")
		isArm64 = err == nil && v == 1
	}
	hw.AppleSilicon = isArm64
	if ver := parseVersion(osVer, 3); isArm64 && (ver == nil || slices.Compare(ver, []int{MinMacOSMetalMajor, MinMacOSMetalMinor}) >= 0) {
		hw.Backend, hw.VRAMBytes, hw.GPULabel = "metal", int64(float64(hw.RAMTotalBytes)*0.75), cmp.Or(strings.TrimSpace(brand), "Apple Silicon")
	}
	return hw
}
