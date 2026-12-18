//go:build windows

package platforms

import (
	"os"
	"runtime"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"inferyard/internal/evidence"
)

type windowsNVMLClient struct {
	mu      sync.Mutex
	abi     nvmlProcessABI
	devices []uintptr
	getProc *windows.LazyProc
}

func nvmlWindowsCandidates() []string {
	cands := []string{"nvml.dll"}
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	progFiles := os.Getenv("ProgramFiles")
	if progFiles == "" {
		progFiles = `C:\Program Files`
	}
	cands = append(cands,
		evidence.JoinRaw(evidence.JoinRaw(sysRoot, "System32"), "nvml.dll"),
		evidence.JoinRaw(evidence.JoinRaw(evidence.JoinRaw(progFiles, "NVIDIA Corporation"), "NVSMI"), "nvml.dll"),
	)
	return cands
}

var loadWindowsNVML = sync.OnceValue(func() *windowsNVMLClient {
	var dll *windows.LazyDLL
	for _, cand := range nvmlWindowsCandidates() {
		d := windows.NewLazyDLL(cand)
		if err := d.Load(); err == nil {
			dll = d
			break
		}
	}
	if dll == nil {
		return nil
	}

	findProc := func(names ...string) (*windows.LazyProc, string) {
		for _, n := range names {
			p := dll.NewProc(n)
			if err := p.Find(); err == nil {
				return p, n
			}
		}
		return nil, ""
	}

	initProc, _ := findProc("nvmlInit_v2", "nvmlInit")
	countProc, _ := findProc("nvmlDeviceGetCount_v2", "nvmlDeviceGetCount")
	handleProc, _ := findProc("nvmlDeviceGetHandleByIndex_v2", "nvmlDeviceGetHandleByIndex")
	compProc, compName := findProc(
		"nvmlDeviceGetComputeRunningProcesses_v3",
		"nvmlDeviceGetComputeRunningProcesses_v2",
		"nvmlDeviceGetComputeRunningProcesses",
	)
	if initProc == nil || countProc == nil || handleProc == nil || compProc == nil {
		return nil
	}

	r1, _, _ := initProc.Call()
	if uint32(r1) != nvmlSuccess {
		return nil
	}
	var count uint32
	r1, _, _ = countProc.Call(uintptr(unsafe.Pointer(&count)))
	runtime.KeepAlive(&count)
	if uint32(r1) != nvmlSuccess || count == 0 || count > 256 {
		return nil
	}
	devices := make([]uintptr, 0, count)
	for i := uint32(0); i < count; i++ {
		var dev uintptr
		r1, _, _ = handleProc.Call(uintptr(i), uintptr(unsafe.Pointer(&dev)))
		runtime.KeepAlive(&dev)
		if uint32(r1) != nvmlSuccess || dev == 0 {
			return nil
		}
		devices = append(devices, dev)
	}

	abi := nvmlProcABIV1
	switch compName {
	case "nvmlDeviceGetComputeRunningProcesses_v3":
		abi = nvmlProcABIV3
	case "nvmlDeviceGetComputeRunningProcesses_v2":
		abi = nvmlProcABIV2
	}
	return &windowsNVMLClient{
		abi:     abi,
		devices: devices,
		getProc: compProc,
	}
})

func nvmlAvailablePlatform() bool {
	return loadWindowsNVML() != nil
}

func queryNVMLComputeProcessesPlatform() ([]nvmlComputeProc, bool) {
	client := loadWindowsNVML()
	if client == nil {
		return nil, false
	}
	client.mu.Lock()
	defer client.mu.Unlock()

	var all []nvmlComputeProc
	for _, dev := range client.devices {
		procs, ok := client.queryDeviceLocked(dev)
		if !ok {
			return nil, false
		}
		all = append(all, procs...)
	}
	return all, true
}

func (c *windowsNVMLClient) queryDeviceLocked(dev uintptr) ([]nvmlComputeProc, bool) {
	capacity := uint32(nvmlInitialProcCapacity)
	for attempt := 0; attempt < nvmlMaxGrowAttempts; attempt++ {
		if capacity > nvmlMaxProcCapacity {
			return nil, false
		}
		count := capacity
		var ret uint32
		switch c.abi {
		case nvmlProcABIV3, nvmlProcABIV2:
			buf := make([]nvmlProcessInfoV2, capacity)
			r1, _, _ := c.getProc.Call(dev, uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&buf[0])))
			runtime.KeepAlive(&count)
			runtime.KeepAlive(buf)
			ret = uint32(r1)
			if ret == nvmlSuccess {
				if count > capacity {
					count = capacity
				}
				return decodeNVMLProcessInfoV2(buf[:count]), true
			}
		case nvmlProcABIV1:
			buf := make([]nvmlProcessInfoV1, capacity)
			r1, _, _ := c.getProc.Call(dev, uintptr(unsafe.Pointer(&count)), uintptr(unsafe.Pointer(&buf[0])))
			runtime.KeepAlive(&count)
			runtime.KeepAlive(buf)
			ret = uint32(r1)
			if ret == nvmlSuccess {
				if count > capacity {
					count = capacity
				}
				return decodeNVMLProcessInfoV1(buf[:count]), true
			}
		default:
			return nil, false
		}
		if ret != nvmlErrorInsufficientSize {
			return nil, false
		}
		next := count
		if next <= capacity {
			next = capacity * 2
		}
		if next > nvmlMaxProcCapacity {
			return nil, false
		}
		capacity = next
	}
	return nil, false
}
