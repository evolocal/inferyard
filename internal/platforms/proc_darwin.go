//go:build darwin

package platforms

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

const (
	darwinProcPIDListFDs, darwinProcPIDTBSDInfo, darwinProcPIDFDSocketInfo, darwinProcPIDTaskInfo int32  = 1, 3, 3, 4
	darwinProcPIDRegionPath, darwinProcPIDVNodePathInfo                                           int32  = 8, 9
	darwinProcTaskInfoSize, darwinRegionPathInfoSize, darwinProcVNodePathInfoSize                 int32  = 96, 1272, 2352
	darwinOffsetPVICDirPath, darwinMaxPathLen, darwinSZOMB, darwinInterferenceMaxPIDs                    = 152, 1024, 5, 4096
	darwinProcPIDPathMaxSize, darwinFDTypeSocket                                                  uint32 = 4096, 2
	darwinHostCPULoadInfo, darwinSCClkTck, darwinSockInfoTCP                                      int32  = 3, 3, 2
	darwinTCPStateListen, darwinTCPStateEstablished, darwinAFInet, darwinAFInet6                  int32  = 1, 4, 2, 30
	darwinIniIPv4, darwinIniIPv6                                                                  uint8  = 0x1, 0x2
	darwinProcFDInfoSize, darwinMaxPlistBytes                                                            = 8, 1 << 20
	darwinSocketFDInfoSize                                                                        int32  = 792
	darwinOffSOIFamily, darwinOffSOIKind, darwinOffInsiFPort, darwinOffInsiLPort                         = 184, 256, 264, 268
	darwinOffInsiVFlag, darwinOffInsiFAddr6, darwinOffInsiFAddr4                                         = 288, 296, 308
	darwinOffInsiLAddr6, darwinOffInsiLAddr4, darwinOffTCPSIState                                        = 312, 324, 344
)

type (
	darwinLibprocFuncs struct {
		pidinfo       func(pid, flavor int32, arg uint64, buf unsafe.Pointer, size int32) int32
		pidfdinfo     func(pid, fd, flavor int32, buf unsafe.Pointer, size int32) int32
		pidpath       func(pid int32, buf unsafe.Pointer, bufsize uint32) int32
		listallpids   func(buf unsafe.Pointer, bufsize int32) int32
		listchildpids func(ppid int32, buf unsafe.Pointer, bufsize int32) int32
	}
	darwinProcBSDInfo struct {
		Flags, Status, ExitStatus, PID, PPID, UID, GID, RUID, RGID, SVUID, SVGID, Reserved uint32
		Comm                                                                               [16]byte
		Name                                                                               [32]byte
		Files, PGID, JobCount, Device, TPGID                                               uint32
		Nice                                                                               int32
		Seconds, Microseconds                                                              uint64
	}
	darwinMachTimebaseInfo struct{ Numer, Denom uint32 }
	darwinProcFDInfo       struct {
		FD     int32
		FDType uint32
	}
	procTreeSnapshot struct{}
)

var (
	loadDarwinLibproc = sync.OnceValues(func() (darwinLibprocFuncs, error) {
		h, err := purego.Dlopen("/usr/lib/libproc.dylib", purego.RTLD_NOW|purego.RTLD_LOCAL)
		if err != nil {
			return darwinLibprocFuncs{}, err
		}
		var fn darwinLibprocFuncs
		purego.RegisterLibFunc(&fn.pidinfo, h, "proc_pidinfo")
		purego.RegisterLibFunc(&fn.pidfdinfo, h, "proc_pidfdinfo")
		purego.RegisterLibFunc(&fn.pidpath, h, "proc_pidpath")
		purego.RegisterLibFunc(&fn.listallpids, h, "proc_listallpids")
		purego.RegisterLibFunc(&fn.listchildpids, h, "proc_listchildpids")
		return fn, nil
	})
	loadDarwinTimebase = sync.OnceValues(func() (darwinMachTimebaseInfo, error) {
		fn, err := loadDarwinLibSystem()
		if err != nil {
			return darwinMachTimebaseInfo{}, err
		}
		var tb darwinMachTimebaseInfo
		if fn.machTimebaseInfo(unsafe.Pointer(&tb)) != 0 || tb.Numer == 0 || tb.Denom == 0 {
			return darwinMachTimebaseInfo{}, errors.New("mach_timebase_unavailable")
		}
		return tb, nil
	})
	loadDarwinClkTck = sync.OnceValues(func() (int64, error) {
		fn, err := loadDarwinLibSystem()
		if err != nil {
			return 0, err
		}
		if hz := fn.sysconf(darwinSCClkTck); hz > 0 {
			return hz, nil
		}
		return 0, errors.New("clk_tck_unavailable")
	})
)

func darwinCString(raw []byte) string {
	if idx := bytes.IndexByte(raw, 0); idx >= 0 {
		raw = raw[:idx]
	}
	return strings.TrimSpace(string(raw))
}

func darwinPIDAccessErr(pid int) error {
	if syscall.Kill(pid, 0) == syscall.ESRCH {
		return os.ErrNotExist
	}
	return os.ErrPermission
}

type darwinProcBasic struct {
	ruid, uid, ppid int
	ticks, startUs  int64
	name            string
	sameUser        bool
}

func darwinReadBasic(pid int, fallbackSysctl bool) (darwinProcBasic, error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return darwinProcBasic{}, os.ErrNotExist
	}
	fn, err := loadDarwinLibproc()
	if err != nil {
		return darwinProcBasic{}, err
	}
	var bsd darwinProcBSDInfo
	if size := int32(unsafe.Sizeof(bsd)); fn.pidinfo(int32(pid), darwinProcPIDTBSDInfo, 0, unsafe.Pointer(&bsd), size) == size {
		if bsd.Status == darwinSZOMB {
			return darwinProcBasic{}, os.ErrNotExist
		}
		cur := os.Getuid()
		return darwinProcBasic{
			ruid: int(bsd.RUID), uid: int(bsd.UID), ppid: int(bsd.PPID),
			ticks:    int64(math.RoundToEven((float64(bsd.Seconds) + float64(bsd.Microseconds)/1e6) * 1e6)),
			startUs:  int64(bsd.Seconds)*1_000_000 + int64(bsd.Microseconds),
			name:     firstNonBlankText(darwinCString(bsd.Name[:]), darwinCString(bsd.Comm[:])),
			sameUser: os.Geteuid() == cur && int(bsd.UID) == cur && int(bsd.RUID) == cur && int(bsd.SVUID) == cur,
		}, nil
	}
	if !fallbackSysctl {
		return darwinProcBasic{}, darwinPIDAccessErr(pid)
	}
	kp, kErr := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if kErr != nil || kp == nil {
		if errors.Is(kErr, unix.ESRCH) || errors.Is(kErr, unix.ENOENT) || errors.Is(kErr, unix.EINVAL) {
			return darwinProcBasic{}, os.ErrNotExist
		}
		if errors.Is(kErr, unix.EPERM) || errors.Is(kErr, unix.EACCES) {
			return darwinProcBasic{}, os.ErrPermission
		}
		return darwinProcBasic{}, errors.New("identity_or_query_unavailable")
	}
	if kp.Proc.P_stat == darwinSZOMB {
		return darwinProcBasic{}, os.ErrNotExist
	}
	startUs := kp.Proc.P_starttime.Sec*1_000_000 + int64(kp.Proc.P_starttime.Usec)
	return darwinProcBasic{ruid: int(kp.Eproc.Pcred.P_ruid), uid: int(kp.Eproc.Pcred.P_ruid), ppid: int(kp.Eproc.Ppid), ticks: startUs, startUs: startUs, name: darwinCString(kp.Proc.P_comm[:])}, nil
}

func darwinReadTaskInfo(pid int) (rss, userMach, sysMach uint64, err error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return 0, 0, 0, os.ErrNotExist
	}
	fn, err := loadDarwinLibproc()
	if err != nil {
		return 0, 0, 0, err
	}
	var b [darwinProcTaskInfoSize]byte
	if fn.pidinfo(int32(pid), darwinProcPIDTaskInfo, 0, unsafe.Pointer(&b[0]), darwinProcTaskInfoSize) != darwinProcTaskInfoSize {
		return 0, 0, 0, darwinPIDAccessErr(pid)
	}
	return binary.LittleEndian.Uint64(b[8:16]), binary.LittleEndian.Uint64(b[16:24]), binary.LittleEndian.Uint64(b[24:32]), nil
}

func StartTicks(pid int) (int64, error)                { b, err := darwinReadBasic(pid, false); return b.ticks, err }
func processStartTicksPlatform(pid int) (int64, error) { return StartTicks(pid) }
func processParentPIDPlatform(pid int) (int, error) {
	b, err := darwinReadBasic(pid, false)
	return b.ppid, err
}
func isSameUserPIDPlatform(pid int) bool {
	b, err := darwinReadBasic(pid, false)
	return err == nil && b.sameUser
}

func darwinPIDPath(pid int) (string, syscall.Errno, error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return "", 0, os.ErrNotExist
	}
	fn, err1 := loadDarwinLibproc()
	sysFn, err2 := loadDarwinLibSystem()
	if err1 != nil || err2 != nil {
		return "", 0, errors.New("darwin_libproc_unavailable")
	}
	var buf [darwinProcPIDPathMaxSize]byte
	runtime.LockOSThread()
	*sysFn.errnoPtr() = 0
	n, eno := fn.pidpath(int32(pid), unsafe.Pointer(&buf[0]), darwinProcPIDPathMaxSize), syscall.Errno(*sysFn.errnoPtr())
	runtime.UnlockOSThread()
	if n > 0 {
		return string(buf[:min(int(n), len(buf))]), 0, nil
	}
	return "", eno, darwinPIDAccessErr(pid)
}

func ProcessExecutable(pid int) (string, error) {
	p, _, err := darwinPIDPath(pid)
	return p, err
}

func darwinReadProcArgs2Stable(pid int) ([]byte, error) {
	before, err := StartTicks(pid)
	if err != nil {
		return nil, err
	}
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil || len(raw) < 4 {
		return nil, darwinPIDAccessErr(pid)
	}
	if after, err := StartTicks(pid); err != nil || after != before {
		return nil, preflightErr("service_process_identity_changed")
	}
	return raw, nil
}

func ProcessArguments(pid int) ([]string, error) {
	raw, err := darwinReadProcArgs2Stable(pid)
	if err != nil {
		return nil, err
	}
	return parseKernProcArgs2(raw)
}

func ReadProcessEnvVar(pid int, key string) (string, bool, error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return "", false, os.ErrNotExist
	}
	if key == "" || strings.ContainsAny(key, "=\x00") {
		return "", false, os.ErrInvalid
	}
	raw, err := darwinReadProcArgs2Stable(pid)
	if err != nil {
		return "", false, err
	}
	return parseKernProcArgs2Env(raw, key)
}

func listDarwinPIDs(includeZero bool) ([]int, error) {
	fn, err := loadDarwinLibproc()
	if err != nil {
		return nil, err
	}
	for capPIDs := max(int(fn.listallpids(nil, 0))+64, 128); capPIDs <= 262144; capPIDs *= 2 {
		buf := make([]int32, capPIDs)
		got := int(fn.listallpids(unsafe.Pointer(&buf[0]), int32(len(buf)*4)))
		if got < 0 {
			return nil, errors.New("proc_listallpids_failed")
		}
		if got < capPIDs || capPIDs == 262144 {
			seen, pids := make(map[int]struct{}, got), make([]int, 0, got)
			for _, raw := range buf[:min(got, len(buf))] {
				if p := int(raw); p > 0 || (includeZero && p == 0) {
					if _, dup := seen[p]; !dup {
						seen[p], pids = struct{}{}, append(pids, p)
					}
				}
			}
			return pids, nil
		}
	}
	return nil, errors.New("proc_listallpids_failed")
}

func ListAllPIDs() ([]int, error) { return listDarwinPIDs(false) }

func ListChildPIDs(ppid int) ([]int, error) {
	if ppid <= 0 || ppid > math.MaxInt32 {
		return nil, os.ErrNotExist
	}
	fn, err := loadDarwinLibproc()
	if err != nil {
		return nil, err
	}
	for capacity := 128; capacity <= 65536; capacity *= 2 {
		buf := make([]int32, capacity)
		count := fn.listchildpids(int32(ppid), unsafe.Pointer(&buf[0]), int32(len(buf)*4))
		if count < 0 {
			return nil, errors.New("proc_listchildpids_failed")
		}
		if int(count) < capacity {
			out := make([]int, 0, count)
			for _, p := range buf[:count] {
				if p > 0 {
					out = append(out, int(p))
				}
			}
			return out, nil
		}
	}
	return nil, errors.New("proc_listchildpids_overflow")
}

func ProcessTreeRSSBytesNative(pids []int) (int64, bool, bool) {
	if len(pids) == 0 {
		return 0, false, true
	}
	if _, err := loadDarwinLibproc(); err != nil {
		return 0, false, false
	}
	var total uint64
	measured := false
	for _, pid := range pids {
		if rss, _, _, err := darwinReadTaskInfo(pid); err == nil && rss <= math.MaxInt64 && total <= uint64(math.MaxInt64)-rss {
			total, measured = total+rss, true
		}
	}
	return int64(total), measured, true
}

func HasMappedInode(pid int, device uint32, inode uint64) (bool, error) {
	if pid <= 0 || pid > math.MaxInt32 || inode == 0 {
		return false, os.ErrInvalid
	}
	fn, err := loadDarwinLibproc()
	if err != nil {
		return false, err
	}
	var buf [darwinRegionPathInfoSize]byte
	for addr, sawAny := uint64(0), false; ; sawAny = true {
		if fn.pidinfo(int32(pid), darwinProcPIDRegionPath, addr, unsafe.Pointer(&buf[0]), darwinRegionPathInfoSize) <= 0 {
			if sawAny {
				return false, nil
			}
			return false, errors.New("proc_region_unreadable")
		}
		if binary.LittleEndian.Uint64(buf[104:112]) == inode && binary.LittleEndian.Uint32(buf[96:100]) == device {
			return true, nil
		}
		if next := binary.LittleEndian.Uint64(buf[80:88]) + binary.LittleEndian.Uint64(buf[88:96]); next <= addr {
			return false, nil
		} else {
			addr = next
		}
	}
}

func inspectLiveProcessPlatform(pid int) (LiveProcessSnapshot, error) {
	info, err := darwinReadBasic(pid, false)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	rawExe, err := ProcessExecutable(pid)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	argv, err := ProcessArguments(pid)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	fn, err := loadDarwinLibproc()
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	var vbuf [darwinProcVNodePathInfoSize]byte
	if fn.pidinfo(int32(pid), darwinProcPIDVNodePathInfo, 0, unsafe.Pointer(&vbuf[0]), darwinProcVNodePathInfoSize) != darwinProcVNodePathInfoSize {
		return LiveProcessSnapshot{}, darwinPIDAccessErr(pid)
	}
	raw := vbuf[darwinOffsetPVICDirPath : darwinOffsetPVICDirPath+darwinMaxPathLen]
	if nul := bytes.IndexByte(raw, 0); nul >= 0 {
		raw = raw[:nul]
	}
	if len(raw) == 0 {
		return LiveProcessSnapshot{}, preflightErr("service_identity_unreadable")
	}
	exe, cwd, err := finalizeLiveProcess(rawExe, string(raw), argv)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	if afterTicks, err := StartTicks(pid); err != nil || afterTicks != info.ticks {
		return LiveProcessSnapshot{}, preflightErr("service_process_identity_changed")
	}
	return LiveProcessSnapshot{PID: pid, StartTicks: info.ticks, Executable: exe, Argv: argv, CWD: cwd, UID: &info.ruid, SameUser: info.sameUser}, nil
}

// --- TCP socket enumeration & listener verification on macOS ---

func parseDarwinInsiAddr(buf []byte, off4, off6 int) (netip.Addr, bool) {
	fam, vf := int32(binary.LittleEndian.Uint32(buf[darwinOffSOIFamily:darwinOffSOIFamily+4])), buf[darwinOffInsiVFlag]
	if fam == darwinAFInet && (vf == 0 || vf&darwinIniIPv4 != 0) {
		return netip.AddrFrom4([4]byte(buf[off4 : off4+4])), true
	}
	if fam == darwinAFInet6 {
		if vf&darwinIniIPv6 != 0 {
			return netip.AddrFrom16([16]byte(buf[off6 : off6+16])), true
		}
		if vf&darwinIniIPv4 != 0 {
			return netip.AddrFrom4([4]byte(buf[off4 : off4+4])), true
		}
	}
	return netip.Addr{}, false
}

func darwinPIDTCPSockets(pid int) ([]TCPSocket, bool) {
	fn, err1 := loadDarwinLibproc()
	sysFn, err2 := loadDarwinLibSystem()
	if err1 != nil || err2 != nil || pid <= 0 || pid > math.MaxInt32 {
		return nil, true
	}
	callFD := func(buf unsafe.Pointer, sz int32) (int32, syscall.Errno) {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		*sysFn.errnoPtr() = 0
		return fn.pidinfo(int32(pid), darwinProcPIDListFDs, 0, buf, sz), syscall.Errno(*sysFn.errnoPtr())
	}
	capBytes, eno := callFD(nil, 0)
	if capBytes <= 0 {
		return nil, eno != 0
	}
	var fds []darwinProcFDInfo
	var got int32
	for attempt, capCnt := 0, max(int(capBytes)/darwinProcFDInfoSize, 1)+16; attempt < 3; attempt, capCnt = attempt+1, capCnt*2 {
		fds = make([]darwinProcFDInfo, capCnt)
		if got, eno = callFD(unsafe.Pointer(&fds[0]), int32(len(fds)*darwinProcFDInfoSize)); got <= 0 {
			return nil, eno != 0
		}
		if int(got) < len(fds)*darwinProcFDInfoSize {
			break
		}
	}
	var out []TCPSocket
	var buf [darwinSocketFDInfoSize]byte
	for _, fd := range fds[:min(int(got)/darwinProcFDInfoSize, len(fds))] {
		if fd.FDType != darwinFDTypeSocket {
			continue
		}
		runtime.LockOSThread()
		*sysFn.errnoPtr() = 0
		n, fdErr := fn.pidfdinfo(int32(pid), fd.FD, darwinProcPIDFDSocketInfo, unsafe.Pointer(&buf[0]), darwinSocketFDInfoSize), syscall.Errno(*sysFn.errnoPtr())
		runtime.UnlockOSThread()
		if n != darwinSocketFDInfoSize {
			if n <= 0 && (fdErr == syscall.EPERM || fdErr == syscall.EACCES || fdErr == syscall.ESRCH) {
				return nil, true
			}
			continue
		}
		if int32(binary.LittleEndian.Uint32(buf[darwinOffSOIKind:darwinOffSOIKind+4])) != darwinSockInfoTCP {
			continue
		}
		var state TCPSocketState
		switch int32(binary.LittleEndian.Uint32(buf[darwinOffTCPSIState : darwinOffTCPSIState+4])) {
		case darwinTCPStateListen:
			state = TCPSocketListen
		case darwinTCPStateEstablished:
			state = TCPSocketEstablished
		default:
			continue
		}
		lport := int(binary.BigEndian.Uint16(buf[darwinOffInsiLPort : darwinOffInsiLPort+2]))
		localIP, okL := parseDarwinInsiAddr(buf[:], darwinOffInsiLAddr4, darwinOffInsiLAddr6)
		if lport < 1 || lport > 65535 || !okL {
			continue
		}
		if state == TCPSocketListen {
			out = append(out, TCPSocket{PID: pid, State: state, LocalIP: localIP, LocalPort: lport})
		} else if fport := int(binary.BigEndian.Uint16(buf[darwinOffInsiFPort : darwinOffInsiFPort+2])); fport >= 1 && fport <= 65535 {
			if remoteIP, okR := parseDarwinInsiAddr(buf[:], darwinOffInsiFAddr4, darwinOffInsiFAddr6); okR {
				out = append(out, TCPSocket{pid, state, localIP, remoteIP, lport, fport})
			}
		}
	}
	return out, false
}

func ListProcessTreeTCPSockets(pids []int) ([]TCPSocket, error) {
	if _, err := loadDarwinLibproc(); err != nil {
		return nil, err
	}
	var out []TCPSocket
	for _, pid := range pids {
		if socks, _ := darwinPIDTCPSockets(pid); len(socks) > 0 {
			out = append(out, socks...)
		}
	}
	return out, nil
}

func FindLoopbackTCPClientOwners(port int, clientPorts, excludePIDs map[int]bool) ([]LoopbackClientOwner, bool) {
	if port <= 0 || len(clientPorts) == 0 {
		return nil, false
	}
	allPIDs, err := ListAllPIDs()
	if err != nil {
		return nil, false
	}
	remaining := make(map[int]bool, len(clientPorts))
	for p := range clientPorts {
		remaining[p] = true
	}
	var owners []LoopbackClientOwner
	for _, pid := range allPIDs {
		if pid <= 0 || excludePIDs[pid] {
			continue
		}
		socks, _ := darwinPIDTCPSockets(pid)
		cmdName := ""
		for _, s := range socks {
			if s.State != TCPSocketEstablished || s.RemotePort != port || !IsLoopbackAddr(s.RemoteIP) || !clientPorts[s.LocalPort] {
				continue
			}
			if cmdName == "" {
				if b, err := darwinReadBasic(pid, false); err == nil {
					cmdName = b.name
				}
			}
			owners = append(owners, LoopbackClientOwner{pid, cmdName, s.LocalIP, s.RemoteIP, s.LocalPort, s.RemotePort})
			delete(remaining, s.LocalPort)
		}
		if len(remaining) == 0 {
			break
		}
	}
	return owners, len(remaining) == 0 && len(owners) > 0
}

func collectListenersPlatform(ctx context.Context) ([]listenerProcess, map[string]struct{}, error) {
	pids, err := ListAllPIDs()
	if err != nil {
		return nil, nil, &discoveryError{code: "listener_enumeration_failed"}
	}
	lims := map[string]struct{}{}
	var procs []listenerProcess
	for _, pid := range pids {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if pid <= 0 || pid > math.MaxInt32 {
			continue
		}
		ticks, err := StartTicks(pid)
		socks, incomplete := darwinPIDTCPSockets(pid)
		if err != nil || incomplete {
			lims["listener_ownership_incomplete"] = struct{}{}
			continue
		}
		var listeners []listenerEndpoint
		for _, s := range socks {
			if s.State == TCPSocketListen {
				if host, ok := loopbackHostAddr(s.LocalIP); ok {
					listeners = append(listeners, listenerEndpoint{host, s.LocalPort})
				}
			}
		}
		if len(listeners) == 0 {
			continue
		}
		exe, eno, err := darwinPIDPath(pid)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) && eno == syscall.ENOENT {
				lims["process_identity_unavailable"] = struct{}{}
			} else {
				lims["listener_ownership_incomplete"] = struct{}{}
			}
			continue
		}
		if name := executableBaseName(exe); name == "" || ticks <= 0 {
			lims["process_identity_unavailable"] = struct{}{}
		} else if after, err := StartTicks(pid); err != nil {
			lims["listener_ownership_incomplete"] = struct{}{}
		} else if after != ticks {
			lims["process_identity_unavailable"] = struct{}{}
		} else {
			procs = append(procs, buildListenerProcess(pid, name, ticks, listeners, exe))
		}
	}
	return procs, lims, nil
}

func verifyTCPListenerOwnerPlatform(targetAddr netip.Addr, port, rootPID int, allowed map[int]struct{}) (int, error) {
	if _, err := loadDarwinLibproc(); err != nil {
		return 0, preflightErr("local_engine_listener_unverifiable")
	}
	var matched []tcpListenerMatch
	anyErr := false
	for candPID := range allowed {
		if candPID > 0 && candPID <= math.MaxInt32 {
			socks, failed := darwinPIDTCPSockets(candPID)
			anyErr = anyErr || failed
			for _, s := range socks {
				if s.State == TCPSocketListen && s.LocalPort == port && listenerAddrMatches(s.LocalIP, targetAddr) {
					matched = append(matched, tcpListenerMatch{candPID, true})
				}
			}
		}
	}
	if len(matched) == 0 && anyErr {
		return 0, preflightErr("local_engine_listener_unverifiable")
	}
	return selectTCPListenerOwner(rootPID, allowed, matched)
}

// --- Process tree, interference, live sampler & memory check on macOS ---

func snapshotProcTreePlatform() (*procTreeSnapshot, error) { return nil, nil }
func (*procTreeSnapshot) parentPID(pid int) (int, error)   { return processParentPIDPlatform(pid) }
func (*procTreeSnapshot) directChildren(pid int) (map[int]struct{}, error) {
	if _, err := darwinReadBasic(pid, false); err != nil {
		return nil, err
	}
	kids, err := ListChildPIDs(pid)
	if err != nil {
		return nil, err
	}
	out := make(map[int]struct{}, len(kids))
	for _, k := range kids {
		if _, dup := out[k]; k <= 0 || dup {
			return nil, preflightErr("local_engine_worker_tree_changed")
		}
		out[k] = struct{}{}
	}
	return out, nil
}

func isEphemeralTelemetryProbePlatform(parent, rootPID int, snap LiveProcessSnapshot, children map[int]struct{}) bool {
	return parent == rootPID && len(children) == 0 && snap.Executable == "/usr/sbin/ioreg" &&
		len(snap.Argv) == 6 && (snap.Argv[0] == "ioreg" || snap.Argv[0] == "/usr/sbin/ioreg") &&
		snap.Argv[1] == "-l" && snap.Argv[2] == "-w0" && snap.Argv[3] == "-r" && snap.Argv[4] == "-c" && snap.Argv[5] == "IOAccelerator"
}

func fileDeviceInodePlatform(path string) (uint64, uint64, bool) {
	if info, err := os.Stat(path); err == nil {
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
			return uint64(uint32(st.Dev)), st.Ino, true
		}
	}
	return 0, 0, false
}

func isSystemDaemonPathPlatform(exe string) bool {
	if exe == "" || strings.HasPrefix(exe, "/System/Applications/") || strings.HasPrefix(exe, "/System/Cryptexes/App/") {
		return false
	}
	for _, pref := range []string{"/System/", "/usr/libexec/", "/usr/sbin/", "/sbin/", "/bin/"} {
		if strings.HasPrefix(exe, pref) {
			return true
		}
	}
	return false
}

func sampleProcessesPlatform(ctx context.Context, withArgv bool) ([]rawProcSample, error) {
	pids, err := ListAllPIDs()
	if err != nil {
		return nil, err
	}
	tb, tbErr := loadDarwinTimebase()
	myUID, limit := os.Getuid(), min(len(pids), darwinInterferenceMaxPIDs)
	out := make([]rawProcSample, 0, limit)
	for _, pid := range pids[:limit] {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if pid <= 1 || pid > math.MaxInt32 {
			continue
		}
		b, err := darwinReadBasic(pid, false)
		if err != nil {
			continue
		}
		exe := ""
		if withArgv || b.ticks <= 0 {
			exe, _ = ProcessExecutable(pid)
		}
		sample := rawProcSample{PID: pid, PPID: b.ppid, StartTicks: b.ticks, Name: b.name, Executable: exe, SystemPath: isSystemDaemonPathPlatform(exe), SameUser: b.uid == myUID}
		if rss, rawUser, rawSys, tErr := darwinReadTaskInfo(pid); tErr == nil {
			if rss <= math.MaxInt64 {
				sample.RSSBytes = int64(rss)
			}
			if tbErr == nil {
				userUS, okU := machTicksToMicros(rawUser, tb)
				sysUS, okS := machTicksToMicros(rawSys, tb)
				if okU && okS && userUS >= 0 && sysUS >= 0 && userUS <= math.MaxInt64/1000-sysUS {
					sample.CPUTimeNS, sample.HasCPU = (userUS+sysUS)*1000, true
				}
			}
		}
		if withArgv && isScriptInterpreter(sample.Name, sample.Executable) {
			sample.Argv, _ = ProcessArguments(pid)
		}
		out = append(out, sample)
	}
	return out, nil
}

func readNativeBootID() (string, error)            { return BootID() }
func readNativeClockTicksPerSecond() (int64, bool) { return MacOSTicksPerSecond, true }
func readNativePageSize() (int64, bool)            { ps := int64(os.Getpagesize()); return ps, ps > 0 }
func memPlatformSupported() bool                   { return true }
func memPlatformIsWindows() bool                   { return false }

func readNativeMemAvailable() (int64, string) {
	if avail, ok := VMAvailableBytes(); ok && avail >= 0 {
		return avail, ""
	}
	return 0, "sensor_unavailable"
}

func mulDivInt64(a, b, denom uint64) (int64, bool) {
	hi, lo := bits.Mul64(a, b)
	if denom == 0 || hi >= denom {
		return 0, false
	}
	q, _ := bits.Div64(hi, lo, denom)
	return int64(q), q <= math.MaxInt64
}

func machTicksToMicros(ticks uint64, tb darwinMachTimebaseInfo) (int64, bool) {
	return mulDivInt64(ticks, uint64(tb.Numer), uint64(tb.Denom)*1000)
}

func darwinHostTicksToMicros(ticks uint32, clkTck int64) (int64, bool) {
	if clkTck <= 0 {
		return 0, false
	}
	return mulDivInt64(uint64(ticks), uint64(MacOSTicksPerSecond), uint64(clkTck))
}

func darwinReadTaskInfoStable(pid int, startTicks int64) (rss, u, s uint64, reason string, err error) {
	if t1, err := StartTicks(pid); err != nil {
		return 0, 0, 0, "source_unavailable", err
	} else if t1 != startTicks {
		return 0, 0, 0, "source_changed", nil
	}
	if rss, u, s, err = darwinReadTaskInfo(pid); err != nil {
		return 0, 0, 0, "source_unavailable", err
	}
	if t2, err := StartTicks(pid); err != nil {
		return 0, 0, 0, "source_unavailable", err
	} else if t2 != startTicks {
		return 0, 0, 0, "source_changed", nil
	}
	return rss, u, s, "", nil
}

func readNativeSingleRSS(pid int, startTicks int64) (int64, string, bool, bool) {
	rss, _, _, reason, err := darwinReadTaskInfoStable(pid, startTicks)
	if reason != "" {
		return 0, reason, errors.Is(err, os.ErrPermission), errors.Is(err, os.ErrNotExist)
	}
	if rss > math.MaxInt64 {
		return 0, "sensor_unavailable", false, false
	}
	return int64(rss), "", false, false
}

func readNativeProcessCPU(pid int, startTicks int64) (procCPUCounters, string) {
	tb, err := loadDarwinTimebase()
	if err != nil {
		return procCPUCounters{}, "source_unavailable"
	}
	_, rawUser, rawSys, reason, err := darwinReadTaskInfoStable(pid, startTicks)
	if reason != "" {
		if reason == "source_unavailable" && errors.Is(err, os.ErrPermission) {
			return procCPUCounters{}, "permission_denied"
		}
		return procCPUCounters{}, reason
	}
	userUS, okU := machTicksToMicros(rawUser, tb)
	sysUS, okS := machTicksToMicros(rawSys, tb)
	if !okU || !okS {
		return procCPUCounters{}, "invalid_counter"
	}
	return procCPUCounters{userUS, sysUS}, ""
}

func readNativeHostCPU() ([]int64, string) {
	sysFn, err1 := loadDarwinLibSystem()
	clkTck, err2 := loadDarwinClkTck()
	if err1 != nil || err2 != nil || clkTck <= 0 {
		return nil, "source_unavailable"
	}
	hostPort := sysFn.machHostSelf()
	if hostPort == 0 {
		return nil, "source_unavailable"
	}
	defer sysFn.machPortDeallocate(sysFn.taskSelfTrap(), hostPort)
	var ticks [4]uint32
	count := uint32(len(ticks))
	if sysFn.hostStatistics(hostPort, darwinHostCPULoadInfo, unsafe.Pointer(&ticks[0]), &count) != 0 || count < 4 {
		return nil, "source_unavailable"
	}
	out := make([]int64, 4)
	for i, t := range [4]uint32{ticks[0], ticks[3], ticks[1], ticks[2]} {
		if us, ok := darwinHostTicksToMicros(t, clkTck); ok {
			out[i] = us
		} else {
			return nil, "invalid_counter"
		}
	}
	return out, ""
}

func readNativeSwap(expectedPageSize int64) (map[string]int64, string) {
	snap := SwapSnapshot()
	if ps, ok := strictInt(snap["page_size_bytes"]); !ok || ps != expectedPageSize {
		return nil, "counter_scale_changed"
	}
	src := asMap(snap["source"])
	if asString(src["pswpin"]) != darwinSwapInSource || asString(src["pswpout"]) != darwinSwapOutSource {
		return nil, "source_changed"
	}
	out := map[string]int64{}
	for _, key := range []string{"pswpin", "pswpout"} {
		if snap[key] != nil {
			if v, ok := strictInt(snap[key]); !ok || v < 0 {
				out[key] = -1
			} else {
				out[key] = v
			}
		}
	}
	return out, ""
}

func listRecursiveChildPIDs(rootPID int) ([]int, error) {
	if rootPID <= 0 {
		return nil, os.ErrNotExist
	}
	seen, out := map[int]struct{}{rootPID: {}}, []int{}
	for q := []int{rootPID}; len(q) > 0 && len(seen) < maxWorkerTreeNodes; q = q[1:] {
		kids, _ := ListChildPIDs(q[0])
		for _, k := range kids {
			if k > 0 {
				if _, ok := seen[k]; !ok {
					seen[k], out, q = struct{}{}, append(out, k), append(q, k)
				}
			}
		}
	}
	return out, nil
}

func newPlatformSensors(collectorID, _ string) samplerSensors {
	if collectorID == "macos-resource.v1" {
		s := NewMacOSSensors()
		return samplerSensors{s.Metadata, s.Collect, s.Close}
	}
	return noopSamplerSensors()
}

func darwinBundleIdentity(executable string) *memBundleInfo {
	resolved, err := filepath.EvalSymlinks(executable)
	if executable == "" || err != nil {
		return nil
	}
	if resolved, err = filepath.Abs(resolved); err != nil {
		return nil
	}
	var outermost string
	for cur := filepath.Dir(resolved); ; {
		if strings.HasSuffix(cur, ".app") {
			outermost = cur
		}
		if parent := filepath.Dir(cur); parent == cur {
			break
		} else {
			cur = parent
		}
	}
	if outermost == "" {
		return nil
	}
	plistPath := filepath.Join(outermost, "Contents", "Info.plist")
	if info, err := os.Stat(plistPath); err != nil || info.Size() <= 0 || info.Size() > darwinMaxPlistBytes {
		return nil
	}
	raw, err := os.ReadFile(plistPath)
	cf, cfErr := loadDarwinCFIOKit()
	if err != nil || len(raw) == 0 || cfErr != nil {
		return nil
	}
	cfData := cf.cfDataCreate(0, &raw[0], int64(len(raw)))
	runtime.KeepAlive(raw)
	if cfData == 0 {
		return nil
	}
	defer cf.cfRelease(cfData)
	plist := cf.cfPlistCreate(0, cfData, 0, 0, 0)
	if plist == 0 {
		return nil
	}
	defer cf.cfRelease(plist)
	if val, ok := cfDictSection(cf, plist, "CFBundlePackageType"); !ok || val == 0 || cf.cfGetTypeID(val) != cf.cfStringGetTypeID() {
		return nil
	} else if s, ok := cfReadCString(cf, val, true); !ok || s != "APPL" {
		return nil
	}
	var st unix.Stat_t
	if unix.Stat(outermost, &st) != nil {
		return nil
	}
	return &memBundleInfo{fmt.Sprintf("%s:%d:%d", outermost, st.Dev, st.Ino), strings.TrimSuffix(filepath.Base(outermost), ".app"), outermost}
}

func darwinMemErrCode(err error) string {
	if errors.Is(err, os.ErrNotExist) {
		return "process_exited"
	}
	if errors.Is(err, os.ErrPermission) {
		return "access_denied"
	}
	return "identity_or_query_unavailable"
}

func memCollectPlatformSnapshot(ctx context.Context, maxProcesses int) (*memSnapshot, error) {
	started := time.Now()
	pids, err := listDarwinPIDs(true)
	if err != nil {
		return nil, err
	}
	total, avail := memReadingErr(memMacOSMemTotalSource, "host_memory_unavailable"), memReadingErr(memMacOSMemAvailSource, "host_memory_unavailable")
	if v, err := unix.SysctlUint64("hw.memsize"); err == nil && v <= math.MaxInt64 {
		total = memReadingVal(int64(v), memMacOSMemTotalSource)
	}
	if v, ok := VMAvailableBytes(); ok {
		avail = memReadingVal(v, memMacOSMemAvailSource)
	}
	snap := &memSnapshot{TotalPIDs: len(pids), MemoryTotal: total, MemoryAvailable: avail, CallerPID: os.Getpid()}
	limit := len(pids)
	if limit > maxProcesses {
		limit, snap.TruncationReason = maxProcesses, strPtr("process_limit")
	}
	startFn := func(pid int) (int64, error) {
		b, err := darwinReadBasic(pid, true)
		if err != nil || b.startUs <= 0 {
			return 0, errors.New("unavailable")
		}
		return b.startUs, nil
	}
	snap.Rows = make([]memRawRow, 0, limit)
	for _, pid := range pids[:limit] {
		if ctx != nil && ctx.Err() != nil {
			snap.TruncationReason = strPtr("deadline")
			break
		}
		snap.Rows = append(snap.Rows, darwinObserveMemPID(pid, startFn))
	}
	snap.CollectionNS = max(time.Since(started).Nanoseconds(), 0)
	return snap, nil
}

func darwinObserveMemPID(pid int, startFn func(int) (int64, error)) memRawRow {
	row := memRawRow{PID: pid, Name: "unavailable", RSS: memReadingErr(memMacOSRSSSource, "unavailable")}
	fail := func(reason string) memRawRow {
		row.MissingReason, row.RSS = strPtr(reason), memReadingErr(memMacOSRSSSource, reason)
		row.Bundle, row.StartIdentity, row.ParentStartIdentity, row.ParentIdentityMissingReason = nil, nil, nil, nil
		return row
	}
	if pid <= 0 {
		return fail("identity_or_query_unavailable")
	}
	b, err := darwinReadBasic(pid, true)
	if err != nil {
		return fail(darwinMemErrCode(err))
	}
	if b.startUs <= 0 {
		return fail("identity_or_query_unavailable")
	}
	row.UID, row.StartIdentity, row.ParentPID = intPtr(b.ruid), int64Ptr(b.startUs), b.ppid
	if b.name != "" {
		row.Name = b.name
	}
	exe, err := ProcessExecutable(pid)
	if err != nil {
		return fail(darwinMemErrCode(err))
	}
	row.Executable = strPtr(exe)
	if base := filepath.Base(exe); b.name == "" || (len(b.name) >= 15 && strings.HasPrefix(base, b.name)) {
		row.Name = base
	}
	row.ParentStartIdentity, row.ParentIdentityMissingReason = memParentIdentity(b.ppid, startFn)
	rss, _, _, tErr := darwinReadTaskInfo(pid)
	if tErr != nil {
		return fail(darwinMemErrCode(tErr))
	}
	if rss > math.MaxInt64 {
		return fail("identity_or_query_unavailable")
	}
	row.RSS, row.Bundle = memReadingVal(int64(rss), memMacOSRSSSource), darwinBundleIdentity(exe)
	after, err := darwinReadBasic(pid, true)
	if err != nil {
		return fail(darwinMemErrCode(err))
	}
	memReconcileParent(&row, after.ppid, startFn, false)
	if after.startUs != b.startUs || after.ruid != b.ruid {
		return fail("identity_changed")
	}
	return row
}
