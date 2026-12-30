//go:build windows

package catalog

import (
	"os"
	"runtime"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func detectWindowsCPUModel() string {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\CentralProcessor\0`, registry.QUERY_VALUE)
	if err == nil {
		defer k.Close()
		if name, _, err := k.GetStringValue("ProcessorNameString"); err == nil && strings.TrimSpace(name) != "" {
			return strings.TrimSpace(name)
		}
	}
	return strings.TrimSpace(os.Getenv("PROCESSOR_IDENTIFIER"))
}

func detectLocalHardwarePlatform(diskPath string) HardwareProfile {
	cpuModel := detectWindowsCPUModel()
	hw := HardwareProfile{Platform: "Windows", Backend: "cpu", CPUModel: cpuModel, cpuLabel: cpuModel, LogicalCPUs: runtime.NumCPU()}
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
	if vram, name, capStr, gpuCount, totalVRAM, ok := probeNVIDIAGPU(); ok {
		hw.Backend, hw.VRAMBytes, hw.GPULabel = "cuda", vram, name
		hw.ComputeCapability, hw.MultiGPUCount, hw.TotalVRAMBytes = capStr, gpuCount, totalVRAM
	}
	return hw
}
