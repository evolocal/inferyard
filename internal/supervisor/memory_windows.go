//go:build windows

package supervisor

import (
	"context"
	"syscall"
	"unsafe"
)

const winProcessQueryLimitedInformation = 0x1000

var (
	psapiDLL                = syscall.NewLazyDLL("psapi.dll")
	procGetProcessMemInfo   = psapiDLL.NewProc("GetProcessMemoryInfo")
	kernel32DLL             = syscall.NewLazyDLL("kernel32.dll")
	procOpenProcessMemQuery = kernel32DLL.NewProc("OpenProcess")
)

type winProcessMemoryCounters struct {
	CB                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

func samplePIDsRSSBytesPlatform(_ context.Context, pids []int) (int64, bool) {
	var total int64
	measured := false
	for _, pid := range pids {
		h, _, _ := procOpenProcessMemQuery.Call(winProcessQueryLimitedInformation, 0, uintptr(pid))
		if h == 0 {
			continue
		}
		var counters winProcessMemoryCounters
		counters.CB = uint32(unsafe.Sizeof(counters))
		r1, _, _ := procGetProcessMemInfo.Call(h, uintptr(unsafe.Pointer(&counters)), uintptr(counters.CB))
		_ = syscall.CloseHandle(syscall.Handle(h))
		if r1 != 0 {
			total += int64(counters.WorkingSetSize)
			measured = true
		}
	}
	return total, measured
}
