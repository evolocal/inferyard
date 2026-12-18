//go:build linux

package platforms

import (
	"sync"
	"unsafe"

	"github.com/ebitengine/purego"
)

type linuxNVMLClient struct {
	mu      sync.Mutex
	abi     nvmlProcessABI
	devices []uintptr
	getV1   func(device uintptr, infoCount *uint32, infos *nvmlProcessInfoV1) uint32
	getV2   func(device uintptr, infoCount *uint32, infos *nvmlProcessInfoV2) uint32
}

var loadLinuxNVML = sync.OnceValue(func() *linuxNVMLClient {
	var handle uintptr
	var err error
	for _, name := range []string{"libnvidia-ml.so.1", "libnvidia-ml.so"} {
		handle, err = purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err == nil && handle != 0 {
			break
		}
	}
	if handle == 0 {
		return nil
	}

	lookupSym := func(names ...string) (uintptr, string) {
		for _, n := range names {
			if sym, sErr := purego.Dlsym(handle, n); sErr == nil && sym != 0 {
				return sym, n
			}
		}
		return 0, ""
	}

	initSym, _ := lookupSym("nvmlInit_v2", "nvmlInit")
	countSym, _ := lookupSym("nvmlDeviceGetCount_v2", "nvmlDeviceGetCount")
	handleSym, _ := lookupSym("nvmlDeviceGetHandleByIndex_v2", "nvmlDeviceGetHandleByIndex")
	procSym, procName := lookupSym(
		"nvmlDeviceGetComputeRunningProcesses_v3",
		"nvmlDeviceGetComputeRunningProcesses_v2",
		"nvmlDeviceGetComputeRunningProcesses",
	)
	if initSym == 0 || countSym == 0 || handleSym == 0 || procSym == 0 {
		return nil
	}

	var (
		initFn      func() uint32
		getCountFn  func(count *uint32) uint32
		getHandleFn func(index uint32, device *uintptr) uint32
	)
	purego.RegisterFunc(&initFn, initSym)
	purego.RegisterFunc(&getCountFn, countSym)
	purego.RegisterFunc(&getHandleFn, handleSym)

	if initFn() != nvmlSuccess {
		return nil
	}
	var count uint32
	if getCountFn(&count) != nvmlSuccess || count == 0 || count > 256 {
		return nil
	}
	devices := make([]uintptr, 0, count)
	for i := uint32(0); i < count; i++ {
		var dev uintptr
		if getHandleFn(i, &dev) != nvmlSuccess || dev == 0 {
			return nil
		}
		devices = append(devices, dev)
	}

	client := &linuxNVMLClient{devices: devices}
	switch procName {
	case "nvmlDeviceGetComputeRunningProcesses_v3":
		client.abi = nvmlProcABIV3
		purego.RegisterFunc(&client.getV2, procSym)
	case "nvmlDeviceGetComputeRunningProcesses_v2":
		client.abi = nvmlProcABIV2
		purego.RegisterFunc(&client.getV2, procSym)
	default:
		client.abi = nvmlProcABIV1
		purego.RegisterFunc(&client.getV1, procSym)
	}
	return client
})

func nvmlAvailablePlatform() bool {
	return loadLinuxNVML() != nil
}

func queryNVMLComputeProcessesPlatform() ([]nvmlComputeProc, bool) {
	client := loadLinuxNVML()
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

func (c *linuxNVMLClient) queryDeviceLocked(dev uintptr) ([]nvmlComputeProc, bool) {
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
			ret = c.getV2(dev, &count, (*nvmlProcessInfoV2)(unsafe.Pointer(&buf[0])))
			if ret == nvmlSuccess {
				if count > capacity {
					count = capacity
				}
				return decodeNVMLProcessInfoV2(buf[:count]), true
			}
		case nvmlProcABIV1:
			buf := make([]nvmlProcessInfoV1, capacity)
			ret = c.getV1(dev, &count, (*nvmlProcessInfoV1)(unsafe.Pointer(&buf[0])))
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
