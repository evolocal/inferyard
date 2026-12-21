//go:build darwin

package platforms

import (
	"bytes"
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"math"
	"math/bits"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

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
	darwinProcBasic struct {
		ruid, uid, ppid int
		ticks, startUs  int64
		name            string
		sameUser        bool
	}
	darwinTaskStats  struct{ rss, userMach, sysMach uint64 }
	procTreeSnapshot struct{}
)

var (
	darwinSystemPrefixes = []string{"/System/", "/usr/libexec/", "/usr/sbin/", "/sbin/", "/bin/"}
	loadDarwinLibproc    = sync.OnceValues(func() (fn darwinLibprocFuncs, err error) {
		err = darwinLoadLib("/usr/lib/libproc.dylib", []darwinSymBinding{{&fn.pidinfo, "proc_pidinfo"}, {&fn.pidfdinfo, "proc_pidfdinfo"}, {&fn.pidpath, "proc_pidpath"}, {&fn.listallpids, "proc_listallpids"}, {&fn.listchildpids, "proc_listchildpids"}})
		return
	})
	loadDarwinTimebase = sync.OnceValues(func() (darwinMachTimebaseInfo, error) {
		fn, err := loadDarwinLibSystem()
		var tb darwinMachTimebaseInfo
		if err != nil || fn.machTimebaseInfo(unsafe.Pointer(&tb)) != 0 || tb.Numer == 0 || tb.Denom == 0 {
			return darwinMachTimebaseInfo{}, errors.New("mach_timebase_unavailable")
		}
		return tb, nil
	})
	loadDarwinClkTck = sync.OnceValues(func() (int64, error) {
		if fn, err := loadDarwinLibSystem(); err == nil {
			if hz := fn.sysconf(darwinSCClkTck); hz > 0 {
				return hz, nil
			}
		}
		return 0, errors.New("clk_tck_unavailable")
	})
)

func darwinValidPID(pid int) bool { return pid > 0 && pid <= math.MaxInt32 }
func darwinCString(raw []byte) string {
	s, _, _ := bytes.Cut(raw, []byte{0})
	return strings.TrimSpace(string(s))
}
func darwinPIDAccessErr(pid int) error {
	return pick(syscall.Kill(pid, 0) == syscall.ESRCH, os.ErrNotExist, os.ErrPermission)
}
func darwinWithErrno(sysFn darwinLibSystemFuncs, call func() int32) (int32, syscall.Errno) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	*sysFn.errnoPtr() = 0
	return call(), syscall.Errno(*sysFn.errnoPtr())
}
func darwinReadBasic(pid int, fallbackSysctl bool) (darwinProcBasic, error) {
	if !darwinValidPID(pid) {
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
		return darwinProcBasic{int(bsd.RUID), int(bsd.UID), int(bsd.PPID), int64(math.RoundToEven((float64(bsd.Seconds) + float64(bsd.Microseconds)/1e6) * 1e6)), int64(bsd.Seconds)*1_000_000 + int64(bsd.Microseconds), firstNonBlankText(darwinCString(bsd.Name[:]), darwinCString(bsd.Comm[:])), os.Geteuid() == cur && int(bsd.UID) == cur && int(bsd.RUID) == cur && int(bsd.SVUID) == cur}, nil
	}
	if !fallbackSysctl {
		return darwinProcBasic{}, darwinPIDAccessErr(pid)
	}
	kp, kErr := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if kErr != nil || kp == nil {
		if errors.Is(kErr, unix.ESRCH) || errors.Is(kErr, unix.ENOENT) || errors.Is(kErr, unix.EINVAL) {
			return darwinProcBasic{}, os.ErrNotExist
		}
		return darwinProcBasic{}, pick(errors.Is(kErr, unix.EPERM) || errors.Is(kErr, unix.EACCES), os.ErrPermission, errors.New("identity_or_query_unavailable"))
	}
	if kp.Proc.P_stat == darwinSZOMB {
		return darwinProcBasic{}, os.ErrNotExist
	}
	startUs := kp.Proc.P_starttime.Sec*1_000_000 + int64(kp.Proc.P_starttime.Usec)
	return darwinProcBasic{int(kp.Eproc.Pcred.P_ruid), int(kp.Eproc.Pcred.P_ruid), int(kp.Eproc.Ppid), startUs, startUs, darwinCString(kp.Proc.P_comm[:]), false}, nil
}
func darwinReadTaskInfo(pid int) (rss, userMach, sysMach uint64, err error) {
	if !darwinValidPID(pid) {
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
func ProcessExecutable(pid int) (string, error) { p, _, err := darwinPIDPath(pid); return p, err }
func darwinPIDPath(pid int) (string, syscall.Errno, error) {
	if !darwinValidPID(pid) {
		return "", 0, os.ErrNotExist
	}
	fn, e1 := loadDarwinLibproc()
	sysFn, e2 := loadDarwinLibSystem()
	if cmp.Or(e1, e2) != nil {
		return "", 0, errors.New("darwin_libproc_unavailable")
	}
	var buf [darwinProcPIDPathMaxSize]byte
	n, eno := darwinWithErrno(sysFn, func() int32 { return fn.pidpath(int32(pid), unsafe.Pointer(&buf[0]), darwinProcPIDPathMaxSize) })
	if n > 0 {
		return string(buf[:min(int(n), len(buf))]), 0, nil
	}
	return "", eno, darwinPIDAccessErr(pid)
}
func darwinSysctlProcArgs2(pid int) ([]byte, error) {
	if raw, err := unix.SysctlRaw("kern.procargs2", pid); err == nil && len(raw) >= 4 {
		return raw, nil
	}
	return nil, darwinPIDAccessErr(pid)
}
func ProcessArguments(pid int) ([]string, error) {
	before, e1 := StartTicks(pid)
	raw, e2 := darwinSysctlProcArgs2(pid)
	if err := cmp.Or(e1, e2); err != nil {
		return nil, err
	}
	if after, err := StartTicks(pid); err != nil || after != before {
		return nil, preflightErr("service_process_identity_changed")
	}
	return parseKernProcArgs2(raw)
}
func readProcessEnvVarPlatform(pid int, key string) (string, bool, error) {
	raw, err := darwinSysctlProcArgs2(pid)
	if err != nil {
		return "", false, err
	}
	return parseKernProcArgs2Env(raw, key)
}
func darwinGrowPIDList(initCap, maxCap int, acceptAtMax, includeZero, dedupe bool, errName string, call func(unsafe.Pointer, int32) int32) ([]int, error) {
	for capPIDs := initCap; capPIDs <= maxCap; capPIDs *= 2 {
		buf := make([]int32, capPIDs)
		got := int(call(unsafe.Pointer(&buf[0]), int32(len(buf)*4)))
		if got < 0 {
			return nil, errors.New(errName)
		}
		if got < capPIDs || (acceptAtMax && capPIDs == maxCap) {
			seen, out := make(map[int]struct{}, got), make([]int, 0, got)
			for _, raw := range buf[:min(got, len(buf))] {
				if p := int(raw); p > 0 || (includeZero && p == 0) {
					if !dedupe {
						out = append(out, p)
					} else if _, dup := seen[p]; !dup {
						seen[p], out = struct{}{}, append(out, p)
					}
				}
			}
			return out, nil
		}
	}
	return nil, errors.New(errName)
}
func listDarwinPIDs(includeZero bool) ([]int, error) {
	fn, err := loadDarwinLibproc()
	if err != nil {
		return nil, err
	}
	return darwinGrowPIDList(max(int(fn.listallpids(nil, 0))+64, 128), 262144, true, includeZero, true, "proc_listallpids_failed", fn.listallpids)
}
func ListAllPIDs() ([]int, error) { return listDarwinPIDs(false) }
func ListChildPIDs(ppid int) ([]int, error) {
	if !darwinValidPID(ppid) {
		return nil, os.ErrNotExist
	}
	fn, err := loadDarwinLibproc()
	if err != nil {
		return nil, err
	}
	return darwinGrowPIDList(128, 65536, false, false, false, "proc_listchildpids_failed", func(buf unsafe.Pointer, sz int32) int32 {
		return fn.listchildpids(int32(ppid), buf, sz)
	})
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
	if !darwinValidPID(pid) || inode == 0 {
		return false, os.ErrInvalid
	}
	fn, err := loadDarwinLibproc()
	if err != nil {
		return false, err
	}
	var buf [darwinRegionPathInfoSize]byte
	for addr, sawAny := uint64(0), false; ; sawAny = true {
		if fn.pidinfo(int32(pid), darwinProcPIDRegionPath, addr, unsafe.Pointer(&buf[0]), darwinRegionPathInfoSize) <= 0 {
			return false, pick(sawAny, error(nil), errors.New("proc_region_unreadable"))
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
	info, e1 := darwinReadBasic(pid, false)
	rawExe, e2 := ProcessExecutable(pid)
	argv, e3 := ProcessArguments(pid)
	fn, e4 := loadDarwinLibproc()
	if err := cmp.Or(e1, e2, e3, e4); err != nil {
		return LiveProcessSnapshot{}, err
	}
	var vbuf [darwinProcVNodePathInfoSize]byte
	if fn.pidinfo(int32(pid), darwinProcPIDVNodePathInfo, 0, unsafe.Pointer(&vbuf[0]), darwinProcVNodePathInfoSize) != darwinProcVNodePathInfoSize {
		return LiveProcessSnapshot{}, darwinPIDAccessErr(pid)
	}
	raw, _, _ := bytes.Cut(vbuf[darwinOffsetPVICDirPath:darwinOffsetPVICDirPath+darwinMaxPathLen], []byte{0})
	if len(raw) == 0 {
		return LiveProcessSnapshot{}, preflightErr("service_identity_unreadable")
	}
	exe, cwd, err := finishLiveProcessSnapshot(pid, info.ticks, rawExe, string(raw), argv, StartTicks)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	return LiveProcessSnapshot{PID: pid, StartTicks: info.ticks, Executable: exe, Argv: argv, CWD: cwd, UID: &info.ruid, SameUser: info.sameUser}, nil
}
func parseDarwinInsiAddr(buf []byte, off4, off6 int) (netip.Addr, bool) {
	fam, vf := int32(binary.LittleEndian.Uint32(buf[darwinOffSOIFamily:darwinOffSOIFamily+4])), buf[darwinOffInsiVFlag]
	if fam == darwinAFInet && (vf == 0 || vf&darwinIniIPv4 != 0) || (fam == darwinAFInet6 && vf&darwinIniIPv6 == 0 && vf&darwinIniIPv4 != 0) {
		return netip.AddrFrom4([4]byte(buf[off4 : off4+4])), true
	}
	if fam == darwinAFInet6 && vf&darwinIniIPv6 != 0 {
		return netip.AddrFrom16([16]byte(buf[off6 : off6+16])), true
	}
	return netip.Addr{}, false
}
func darwinPIDTCPSockets(pid int) ([]TCPSocket, bool) {
	fn, e1 := loadDarwinLibproc()
	sysFn, e2 := loadDarwinLibSystem()
	if cmp.Or(e1, e2) != nil || !darwinValidPID(pid) {
		return nil, true
	}
	callFD := func(buf unsafe.Pointer, sz int32) (int32, syscall.Errno) {
		return darwinWithErrno(sysFn, func() int32 { return fn.pidinfo(int32(pid), darwinProcPIDListFDs, 0, buf, sz) })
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
		n, fdErr := darwinWithErrno(sysFn, func() int32 {
			return fn.pidfdinfo(int32(pid), fd.FD, darwinProcPIDFDSocketInfo, unsafe.Pointer(&buf[0]), darwinSocketFDInfoSize)
		})
		if n != darwinSocketFDInfoSize {
			if n <= 0 && (fdErr == syscall.EPERM || fdErr == syscall.EACCES || fdErr == syscall.ESRCH) {
				return nil, true
			}
			continue
		}
		stRaw := int32(binary.LittleEndian.Uint32(buf[darwinOffTCPSIState : darwinOffTCPSIState+4]))
		if int32(binary.LittleEndian.Uint32(buf[darwinOffSOIKind:darwinOffSOIKind+4])) != darwinSockInfoTCP || (stRaw != darwinTCPStateListen && stRaw != darwinTCPStateEstablished) {
			continue
		}
		lport := int(binary.BigEndian.Uint16(buf[darwinOffInsiLPort : darwinOffInsiLPort+2]))
		localIP, okL := parseDarwinInsiAddr(buf[:], darwinOffInsiLAddr4, darwinOffInsiLAddr6)
		if lport < 1 || lport > 65535 || !okL {
			continue
		}
		if stRaw == darwinTCPStateListen {
			out = append(out, TCPSocket{PID: pid, State: TCPSocketListen, LocalIP: localIP, LocalPort: lport})
		} else if fport := int(binary.BigEndian.Uint16(buf[darwinOffInsiFPort : darwinOffInsiFPort+2])); fport >= 1 && fport <= 65535 {
			if remoteIP, okR := parseDarwinInsiAddr(buf[:], darwinOffInsiFAddr4, darwinOffInsiFAddr6); okR {
				out = append(out, TCPSocket{pid, TCPSocketEstablished, localIP, remoteIP, lport, fport})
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
		socks, _ := darwinPIDTCPSockets(pid)
		out = append(out, socks...)
	}
	return out, nil
}
func FindLoopbackTCPClientOwners(port int, clientPorts, excludePIDs map[int]bool) ([]LoopbackClientOwner, bool) {
	allPIDs, err := ListAllPIDs()
	if port <= 0 || len(clientPorts) == 0 || err != nil {
		return nil, false
	}
	remaining, owners := maps.Clone(clientPorts), []LoopbackClientOwner(nil)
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
	lims, procs := map[string]struct{}{}, []listenerProcess(nil)
	for _, pid := range pids {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if !darwinValidPID(pid) {
			continue
		}
		ticks, err := StartTicks(pid)
		socks, incomplete := darwinPIDTCPSockets(pid)
		if err != nil || incomplete {
			lims["listener_ownership_incomplete"] = struct{}{}
			continue
		}
		listeners := loopbackListenersFromSockets(socks)
		if len(listeners) == 0 {
			continue
		}
		if exe, eno, err := darwinPIDPath(pid); err != nil {
			lims[pick(!errors.Is(err, os.ErrNotExist) && eno == syscall.ENOENT, "process_identity_unavailable", "listener_ownership_incomplete")] = struct{}{}
		} else if proc, ok := verifyListenerProcess(pid, listeners, ticks, exe, StartTicks, lims); ok {
			procs = append(procs, proc)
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
		if darwinValidPID(candPID) {
			socks, failed := darwinPIDTCPSockets(candPID)
			anyErr, matched = anyErr || failed, append(matched, matchTCPListenerSockets(socks, targetAddr, port)...)
		}
	}
	if len(matched) == 0 && anyErr {
		return 0, preflightErr("local_engine_listener_unverifiable")
	}
	return selectTCPListenerOwner(rootPID, allowed, matched)
}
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
		slices.Equal(snap.Argv[1:], []string{"-l", "-w0", "-r", "-c", "IOAccelerator"})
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
	return exe != "" && !strings.HasPrefix(exe, "/System/Applications/") && !strings.HasPrefix(exe, "/System/Cryptexes/App/") &&
		slices.ContainsFunc(darwinSystemPrefixes, func(p string) bool { return strings.HasPrefix(exe, p) })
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
	a, ok := VMAvailableBytes()
	return pick(ok && a >= 0, a, int64(0)), pick(ok && a >= 0, "", "sensor_unavailable")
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
func darwinReadTaskInfoStable(pid int, startTicks int64) (darwinTaskStats, string, error) {
	return readWithStableTicks(pid, startTicks, StartTicks, func() (darwinTaskStats, error) {
		r, u, s, err := darwinReadTaskInfo(pid)
		return darwinTaskStats{r, u, s}, err
	})
}
func readNativeSingleRSS(pid int, startTicks int64) (int64, string, bool, bool) {
	st, reason, err := darwinReadTaskInfoStable(pid, startTicks)
	if reason != "" {
		return 0, reason, errors.Is(err, os.ErrPermission), errors.Is(err, os.ErrNotExist)
	}
	return pick(st.rss <= math.MaxInt64, int64(st.rss), int64(0)), pick(st.rss <= math.MaxInt64, "", "sensor_unavailable"), false, false
}
func readNativeProcessCPU(pid int, startTicks int64) (procCPUCounters, string) {
	tb, err := loadDarwinTimebase()
	if err != nil {
		return procCPUCounters{}, "source_unavailable"
	}
	st, reason, err := darwinReadTaskInfoStable(pid, startTicks)
	if reason != "" {
		return procCPUCounters{}, pick(reason == "source_unavailable" && errors.Is(err, os.ErrPermission), "permission_denied", reason)
	}
	userUS, okU := machTicksToMicros(st.userMach, tb)
	sysUS, okS := machTicksToMicros(st.sysMach, tb)
	return pick(okU && okS, procCPUCounters{userUS, sysUS}, procCPUCounters{}), pick(okU && okS, "", "invalid_counter")
}
func readNativeHostCPU() ([]int64, string) {
	sysFn, e1 := loadDarwinLibSystem()
	clkTck, e2 := loadDarwinClkTck()
	if cmp.Or(e1, e2) != nil || clkTck <= 0 {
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
			v, ok := strictInt(snap[key])
			out[key] = pick(ok && v >= 0, v, int64(-1))
		}
	}
	return out, ""
}
func listRecursiveChildPIDs(rootPID int) ([]int, error) {
	if rootPID <= 0 {
		return nil, os.ErrNotExist
	}
	return bfsChildPIDs(rootPID, func(pid int) []int { kids, _ := ListChildPIDs(pid); return kids }), nil
}
func newPlatformSensors(collectorID, _ string) samplerSensors {
	if collectorID == "macos-resource.v1" {
		s := NewMacOSSensors()
		return samplerSensors{s.Metadata, s.Collect, s.Close}
	}
	return noopSamplerSensors()
}
func darwinBundleIdentity(executable string) *memBundleInfo {
	var err error
	if executable == "" {
		return nil
	}
	resolved := tryGet(&err, func() (string, error) { return filepath.EvalSymlinks(executable) })
	resolved = tryGet(&err, func() (string, error) { return filepath.Abs(resolved) })
	if err != nil {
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
	plistPath := filepath.Join(outermost, "Contents", "Info.plist")
	info, e0 := os.Stat(plistPath)
	raw, e1 := os.ReadFile(plistPath)
	cf, e2 := loadDarwinCFIOKit()
	if outermost == "" || cmp.Or(e0, e1, e2) != nil || info.Size() <= 0 || info.Size() > darwinMaxPlistBytes || len(raw) == 0 {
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
	var st unix.Stat_t
	if val, ok := cfDictSection(cf, plist, "CFBundlePackageType"); !ok || val == 0 || cf.cfGetTypeID(val) != cf.cfStringGetTypeID() {
		return nil
	} else if s, ok := cfReadCString(cf, val, true); !ok || s != "APPL" || unix.Stat(outermost, &st) != nil {
		return nil
	}
	return &memBundleInfo{fmt.Sprintf("%s:%d:%d", outermost, st.Dev, st.Ino), strings.TrimSuffix(filepath.Base(outermost), ".app"), outermost}
}
func darwinMemErrCode(err error) string {
	return pick(errors.Is(err, os.ErrNotExist), "process_exited", pick(errors.Is(err, os.ErrPermission), "access_denied", "identity_or_query_unavailable"))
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
	startFn := func(pid int) (int64, error) {
		b, err := darwinReadBasic(pid, true)
		ok := err == nil && b.startUs > 0
		return pick(ok, b.startUs, int64(0)), pick(ok, error(nil), errors.New("unavailable"))
	}
	return memCollectSnapshotLoop(ctx, started, pids, maxProcesses, &memSnapshot{MemoryTotal: total, MemoryAvailable: avail, CallerPID: os.Getpid()}, func(pid int) memRawRow {
		row := memRawRow{PID: pid, Name: "unavailable", RSS: memReadingErr(memMacOSRSSSource, "unavailable")}
		fail := func(reason string) memRawRow {
			row.MissingReason, row.RSS, row.Bundle, row.StartIdentity, row.ParentStartIdentity, row.ParentIdentityMissingReason = strPtr(reason), memReadingErr(memMacOSRSSSource, reason), nil, nil, nil, nil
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
		row.UID, row.StartIdentity, row.ParentPID, row.Name = intPtr(b.ruid), int64Ptr(b.startUs), b.ppid, cmp.Or(b.name, row.Name)
		exe, e1 := ProcessExecutable(pid)
		rss, _, _, e2 := darwinReadTaskInfo(pid)
		if err := cmp.Or(e1, e2); err != nil {
			return fail(darwinMemErrCode(err))
		}
		row.Executable = strPtr(exe)
		if base := filepath.Base(exe); b.name == "" || (len(b.name) >= 15 && strings.HasPrefix(base, b.name)) {
			row.Name = base
		}
		row.ParentStartIdentity, row.ParentIdentityMissingReason = memParentIdentity(b.ppid, startFn)
		if rss > math.MaxInt64 {
			return fail("identity_or_query_unavailable")
		}
		row.RSS, row.Bundle = memReadingVal(int64(rss), memMacOSRSSSource), darwinBundleIdentity(exe)
		if after, err := darwinReadBasic(pid, true); err != nil {
			return fail(darwinMemErrCode(err))
		} else {
			memReconcileParent(&row, after.ppid, startFn, false)
			if after.startUs != b.startUs || after.ruid != b.ruid {
				return fail("identity_changed")
			}
		}
		return row
	}), nil
}
