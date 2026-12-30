//go:build windows

package catalog

import (
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

func detectLocalHardwarePlatform(diskPath string) HardwareProfile {
	hw := HardwareProfile{Platform: "Windows", Backend: "cpu", LogicalCPUs: runtime.NumCPU()}
	var ms struct {
		Length, MemoryLoad                                                   uint32
		TotalPhys, AvailPhys, TotalPage, AvailPage, TotalVirt, AvailVirt, Ex uint64
	}
	ms.Length = uint32(unsafe.Sizeof(ms))
	if r, _, _ := windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx").Call(uintptr(unsafe.Pointer(&ms))); r != 0 {
		avail := int64(ms.AvailPhys)
		hw.RAMTotalBytes, hw.RAMAvailableBytes = int64(ms.TotalPhys), &avail
	}
	if p, err := windows.UTF16PtrFromString(diskPath); err == nil {
		var freeBytes, totalBytes, totalFreeBytes uint64
		if windows.GetDiskFreeSpaceEx(p, &freeBytes, &totalBytes, &totalFreeBytes) == nil {
			free := int64(freeBytes)
			hw.DiskFreeBytes = &free
		}
	}
	if vram, name, ok := probeNVIDIAGPU(); ok {
		hw.Backend, hw.VRAMBytes, hw.GPULabel = "cuda", vram, name
	}
	return hw
}
