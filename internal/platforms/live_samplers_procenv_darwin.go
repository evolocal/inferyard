//go:build darwin

package platforms

import (
	"encoding/binary"
	"errors"
	"math"
	"math/bits"
	"os"
	"strings"
	"sync"
	"syscall"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

const (
	darwinHostCPULoadInfo int32 = 3
	darwinSCClkTck        int32 = 3
)

type darwinMachTimebaseInfo struct {
	Numer uint32
	Denom uint32
}

type darwinCPUFuncs struct {
	hostStatistics   func(host uint32, flavor int32, info unsafe.Pointer, count *uint32) int32
	machTimebaseInfo func(info unsafe.Pointer) int32
	sysconf          func(name int32) int64
}

var loadDarwinCPUFuncs = sync.OnceValues(func() (darwinCPUFuncs, error) {
	handle, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
	if err != nil {
		return darwinCPUFuncs{}, err
	}
	var fn darwinCPUFuncs
	purego.RegisterLibFunc(&fn.hostStatistics, handle, "host_statistics")
	purego.RegisterLibFunc(&fn.machTimebaseInfo, handle, "mach_timebase_info")
	purego.RegisterLibFunc(&fn.sysconf, handle, "sysconf")
	return fn, nil
})

var loadDarwinTimebase = sync.OnceValues(func() (darwinMachTimebaseInfo, error) {
	fn, err := loadDarwinCPUFuncs()
	if err != nil {
		return darwinMachTimebaseInfo{}, err
	}
	var tb darwinMachTimebaseInfo
	if fn.machTimebaseInfo(unsafe.Pointer(&tb)) != 0 || tb.Numer == 0 || tb.Denom == 0 {
		return darwinMachTimebaseInfo{}, errors.New("mach_timebase_unavailable")
	}
	return tb, nil
})

var loadDarwinClkTck = sync.OnceValues(func() (int64, error) {
	fn, err := loadDarwinCPUFuncs()
	if err != nil {
		return 0, err
	}
	hz := fn.sysconf(darwinSCClkTck)
	if hz <= 0 {
		return 0, errors.New("clk_tck_unavailable")
	}
	return hz, nil
})

// ReadProcessEnvVar inspects one live process environment variable on macOS via KERN_PROCARGS2.
func ReadProcessEnvVar(pid int, key string) (string, bool, error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return "", false, os.ErrNotExist
	}
	if key == "" || strings.ContainsAny(key, "=\x00") {
		return "", false, os.ErrInvalid
	}
	before, err := ProcessStartTicks(pid)
	if err != nil {
		return "", false, err
	}
	raw, err := readDarwinProcArgs2Raw(pid)
	if err != nil {
		return "", false, err
	}
	val, ok, err := parseKernProcArgs2Env(raw, key)
	if err != nil {
		return "", false, err
	}
	after, err := ProcessStartTicks(pid)
	if err != nil || after != before {
		return "", false, preflightErr("service_process_identity_changed")
	}
	return val, ok, nil
}

func readDarwinProcArgs2Raw(pid int) ([]byte, error) {
	if raw, err := unix.SysctlRaw("kern.procargs2", pid); err == nil && len(raw) >= 4 {
		return raw, nil
	}
	fn, err := loadDarwinLibSystem()
	if err != nil {
		return nil, err
	}
	argMax := darwinDefaultArgMax
	if v, ok := cachedSysctlIntDarwin("kern.argmax"); ok && v >= 4096 && v <= 4*1024*1024 {
		argMax = int(v)
	}
	mib := [3]int32{darwinCTLKern, darwinKernProcArgs2, int32(pid)}
	buf := make([]byte, argMax)
	size := uintptr(len(buf))
	if fn.sysctl(&mib[0], 3, unsafe.Pointer(&buf[0]), &size, nil, 0) != 0 || size < 4 {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return nil, os.ErrNotExist
		}
		return nil, os.ErrPermission
	}
	return buf[:size], nil
}

func readNativeBootID() (string, error) { return BootID() }

func readNativeClockTicksPerSecond() (int64, bool) { return MacOSTicksPerSecond, true }

func readNativePageSize() (int64, bool) {
	ps := int64(os.Getpagesize())
	return ps, ps > 0
}

func readNativeMemAvailable() (int64, string) {
	avail, ok := VMAvailableBytes()
	if !ok || avail < 0 {
		return 0, "sensor_unavailable"
	}
	return avail, ""
}

func readNativeSingleRSS(pid int, startTicks int64) (int64, string, bool, bool) {
	t1, err := StartTicks(pid)
	if err != nil {
		return 0, "source_unavailable", errors.Is(err, os.ErrPermission), errors.Is(err, os.ErrNotExist)
	}
	if t1 != startTicks {
		return 0, "source_changed", false, false
	}
	rss, err := ProcessRSS(pid)
	if err != nil {
		return 0, "source_unavailable", errors.Is(err, os.ErrPermission), errors.Is(err, os.ErrNotExist)
	}
	if rss > math.MaxInt64 {
		return 0, "sensor_unavailable", false, false
	}
	t2, err := StartTicks(pid)
	if err != nil {
		return 0, "source_unavailable", errors.Is(err, os.ErrPermission), errors.Is(err, os.ErrNotExist)
	}
	if t2 != startTicks {
		return 0, "source_changed", false, false
	}
	return int64(rss), "", false, false
}

func machTicksToMicros(ticks uint64, tb darwinMachTimebaseInfo) (int64, bool) {
	hi, lo := bits.Mul64(ticks, uint64(tb.Numer))
	denom := uint64(tb.Denom) * 1000
	if denom == 0 || hi >= denom {
		return 0, false
	}
	us, _ := bits.Div64(hi, lo, denom)
	if us > math.MaxInt64 {
		return 0, false
	}
	return int64(us), true
}

func readNativeProcessCPU(pid int, startTicks int64) (procCPUCounters, string) {
	t1, err := StartTicks(pid)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return procCPUCounters{}, "permission_denied"
		}
		return procCPUCounters{}, "source_unavailable"
	}
	if t1 != startTicks {
		return procCPUCounters{}, "source_changed"
	}
	fn, err := loadDarwinLibproc()
	if err != nil {
		return procCPUCounters{}, "source_unavailable"
	}
	tb, err := loadDarwinTimebase()
	if err != nil {
		return procCPUCounters{}, "source_unavailable"
	}
	var taskBuf [darwinProcTaskInfoSize]byte
	if fn.pidinfo(int32(pid), darwinProcPIDTaskInfo, 0, unsafe.Pointer(&taskBuf[0]), darwinProcTaskInfoSize) != darwinProcTaskInfoSize {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return procCPUCounters{}, "source_unavailable"
		}
		return procCPUCounters{}, "permission_denied"
	}
	rawUser := binary.LittleEndian.Uint64(taskBuf[16:24])
	rawSys := binary.LittleEndian.Uint64(taskBuf[24:32])
	userUS, okU := machTicksToMicros(rawUser, tb)
	sysUS, okS := machTicksToMicros(rawSys, tb)
	if !okU || !okS {
		return procCPUCounters{}, "invalid_counter"
	}
	t2, err := StartTicks(pid)
	if err != nil {
		return procCPUCounters{}, "source_unavailable"
	}
	if t2 != startTicks {
		return procCPUCounters{}, "source_changed"
	}
	return procCPUCounters{userTicks: userUS, systemTicks: sysUS}, ""
}

func darwinHostTicksToMicros(ticks uint32, clkTck int64) (int64, bool) {
	if clkTck <= 0 {
		return 0, false
	}
	hi, lo := bits.Mul64(uint64(ticks), uint64(MacOSTicksPerSecond))
	denom := uint64(clkTck)
	if hi >= denom {
		return 0, false
	}
	us, _ := bits.Div64(hi, lo, denom)
	if us > math.MaxInt64 {
		return 0, false
	}
	return int64(us), true
}

func readNativeHostCPU() ([]int64, string) {
	sysFn, err := loadDarwinLibSystem()
	if err != nil {
		return nil, "source_unavailable"
	}
	cpuFn, err := loadDarwinCPUFuncs()
	if err != nil {
		return nil, "source_unavailable"
	}
	clkTck, err := loadDarwinClkTck()
	if err != nil || clkTck <= 0 {
		return nil, "source_unavailable"
	}
	hostPort := sysFn.machHostSelf()
	if hostPort == 0 {
		return nil, "source_unavailable"
	}
	defer sysFn.machPortDeallocate(sysFn.taskSelfTrap(), hostPort)

	var ticks [4]uint32
	count := uint32(len(ticks))
	if cpuFn.hostStatistics(hostPort, darwinHostCPULoadInfo, unsafe.Pointer(&ticks[0]), &count) != 0 || count < 4 {
		return nil, "source_unavailable"
	}
	// XNU CPU_STATE order: USER=0, SYSTEM=1, IDLE=2, NICE=3.
	// External CPU schema expects: [user, nice, system, idle] in microseconds.
	order := [4]uint32{ticks[0], ticks[3], ticks[1], ticks[2]}
	out := make([]int64, 4)
	for i, t := range order {
		us, ok := darwinHostTicksToMicros(t, clkTck)
		if !ok {
			return nil, "invalid_counter"
		}
		out[i] = us
	}
	return out, ""
}

func readNativeSwap(expectedPageSize int64) (map[string]int64, string) {
	snap := SwapSnapshot()
	ps, ok := strictInt(snap["page_size_bytes"])
	if !ok || ps != expectedPageSize {
		return nil, "counter_scale_changed"
	}
	src := asMap(snap["source"])
	if asString(src["pswpin"]) != darwinSwapInSource || asString(src["pswpout"]) != darwinSwapOutSource {
		return nil, "source_changed"
	}
	out := map[string]int64{}
	for _, key := range []string{"pswpin", "pswpout"} {
		if snap[key] == nil {
			continue
		}
		v, okV := strictInt(snap[key])
		if !okV || v < 0 {
			out[key] = -1
		} else {
			out[key] = v
		}
	}
	return out, ""
}

func listRecursiveChildPIDs(rootPID int) ([]int, error) {
	if rootPID <= 0 {
		return nil, os.ErrNotExist
	}
	seen := map[int]struct{}{rootPID: {}}
	out := make([]int, 0)
	for queue := []int{rootPID}; len(queue) > 0 && len(seen) < maxWorkerTreeNodes; queue = queue[1:] {
		kids, err := ListChildPIDs(queue[0])
		if err != nil {
			continue
		}
		for _, k := range kids {
			if k <= 0 {
				continue
			}
			if _, ok := seen[k]; !ok {
				seen[k] = struct{}{}
				out = append(out, k)
				queue = append(queue, k)
			}
		}
	}
	return out, nil
}

func newPlatformSensors(collectorID, _ string) liveSensors {
	if collectorID == "macos-resource.v1" {
		return NewMacOSSensors()
	}
	return newNoopLinuxSensors()
}
