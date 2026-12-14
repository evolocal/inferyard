//go:build darwin

package platforms

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// Verified against MacOSX.sdk <sys/proc_info.h> on arm64 and x86_64:
// PROC_PIDVNODEPATHINFO=9, sizeof=2352, offsetof(pvi_cdir.vip_path)=152, len=1024.
const (
	darwinProcPIDVNodePathInfo  int32 = 9
	darwinProcVNodePathInfoSize int32 = 2352
	darwinOffsetPVICDirPath           = 152
	darwinMaxPathLen                  = 1024
	darwinLsofTimeout                 = 2 * time.Second
)

type darwinRawListener struct {
	addr netip.Addr
	port int
}

func processStartTicksPlatform(pid int) (int64, error) { return StartTicks(pid) }

func darwinReadBSDInfo(pid int) (darwinProcBSDInfo, int64, bool, error) {
	if pid <= 0 || pid > math.MaxInt32 {
		return darwinProcBSDInfo{}, 0, false, os.ErrNotExist
	}
	fn, err := loadDarwinLibproc()
	if err != nil {
		return darwinProcBSDInfo{}, 0, false, err
	}
	var info darwinProcBSDInfo
	size := int32(unsafe.Sizeof(info))
	if fn.pidinfo(int32(pid), darwinProcPIDTBSDInfo, 0, unsafe.Pointer(&info), size) != size {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return darwinProcBSDInfo{}, 0, false, os.ErrNotExist
		}
		return darwinProcBSDInfo{}, 0, false, os.ErrPermission
	}
	if info.Status == 5 { // SZOMB
		return darwinProcBSDInfo{}, 0, false, os.ErrNotExist
	}
	ticks := int64(math.RoundToEven((float64(info.Seconds) + float64(info.Microseconds)/1e6) * 1e6))
	cur := os.Getuid()
	same := os.Geteuid() == cur && int(info.UID) == cur && int(info.RUID) == cur && int(info.SVUID) == cur
	return info, ticks, same, nil
}

func darwinProcessCWD(pid int) (string, error) {
	fn, err := loadDarwinLibproc()
	if err != nil {
		return "", err
	}
	var buf [darwinProcVNodePathInfoSize]byte
	if fn.pidinfo(int32(pid), darwinProcPIDVNodePathInfo, 0, unsafe.Pointer(&buf[0]), darwinProcVNodePathInfoSize) != darwinProcVNodePathInfoSize {
		if syscall.Kill(pid, 0) == syscall.ESRCH {
			return "", os.ErrNotExist
		}
		return "", os.ErrPermission
	}
	raw := buf[darwinOffsetPVICDirPath : darwinOffsetPVICDirPath+darwinMaxPathLen]
	if nul := bytes.IndexByte(raw, 0); nul >= 0 {
		raw = raw[:nul]
	}
	if len(raw) == 0 {
		return "", preflightErr("service_identity_unreadable")
	}
	return string(raw), nil
}

func inspectLiveProcessPlatform(pid int) (LiveProcessSnapshot, error) {
	info, beforeTicks, sameUser, err := darwinReadBSDInfo(pid)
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
	rawCWD, err := darwinProcessCWD(pid)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	exe, cwd, err := finalizeLiveProcess(rawExe, rawCWD, argv)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	if afterTicks, err := StartTicks(pid); err != nil || afterTicks != beforeTicks {
		return LiveProcessSnapshot{}, preflightErr("service_process_identity_changed")
	}
	ruid := int(info.RUID)
	return LiveProcessSnapshot{
		PID: pid, StartTicks: beforeTicks, Executable: exe, Argv: argv, CWD: cwd, UID: &ruid, SameUser: sameUser,
	}, nil
}

func parseDarwinSocketFDAddrPort(buf []byte) (netip.Addr, int, bool) {
	if len(buf) < int(darwinSDSocketFDInfoSize) {
		return netip.Addr{}, 0, false
	}
	if int32(binary.LittleEndian.Uint32(buf[darwinSDOffsetSOIKind:darwinSDOffsetSOIKind+4])) != darwinSDSockInfoTCP ||
		int32(binary.LittleEndian.Uint32(buf[darwinSDOffsetTCPSIState:darwinSDOffsetTCPSIState+4])) != darwinSDTCPStateListen {
		return netip.Addr{}, 0, false
	}
	port := int(binary.BigEndian.Uint16(buf[darwinSDOffsetInsiLPort : darwinSDOffsetInsiLPort+2]))
	if port < 1 || port > 65535 {
		return netip.Addr{}, 0, false
	}
	soiFamily := int32(binary.LittleEndian.Uint32(buf[darwinSDOffsetSOIFamily : darwinSDOffsetSOIFamily+4]))
	vflag := buf[darwinSDOffsetInsiVFlag]
	switch soiFamily {
	case darwinSDAFInet:
		if vflag != 0 && vflag&darwinSDIniIPv4 == 0 {
			return netip.Addr{}, 0, false
		}
		var b4 [4]byte
		copy(b4[:], buf[darwinSDOffsetInsiLAddr4:darwinSDOffsetInsiLAddr4+4])
		return netip.AddrFrom4(b4), port, true
	case darwinSDAFInet6:
		if vflag&darwinSDIniIPv6 != 0 {
			var b16 [16]byte
			copy(b16[:], buf[darwinSDOffsetInsiLAddr6:darwinSDOffsetInsiLAddr6+16])
			return netip.AddrFrom16(b16), port, true
		}
		if vflag&darwinSDIniIPv4 != 0 {
			var b4 [4]byte
			copy(b4[:], buf[darwinSDOffsetInsiLAddr4:darwinSDOffsetInsiLAddr4+4])
			return netip.AddrFrom4(b4), port, true
		}
	}
	return netip.Addr{}, 0, false
}

func darwinPIDRawTCPListeners(pid int, fn darwinLibprocFuncs, sdFn darwinServiceDiscoveryFuncs) ([]darwinRawListener, bool) {
	capBytes, eno := callDarwinPIDInfo(fn, sdFn, int32(pid), darwinSDProcPIDListFDs, nil, 0)
	if capBytes <= 0 {
		return nil, eno != 0
	}
	var fds []darwinProcFDInfo
	var got int32
	for attempt, capCount := 0, max(int(capBytes)/darwinSDProcFDInfoSize, 1)+16; attempt < 3; attempt, capCount = attempt+1, capCount*2 {
		fds = make([]darwinProcFDInfo, capCount)
		got, eno = callDarwinPIDInfo(fn, sdFn, int32(pid), darwinSDProcPIDListFDs, unsafe.Pointer(&fds[0]), int32(len(fds)*darwinSDProcFDInfoSize))
		if got <= 0 {
			return nil, eno != 0
		}
		if int(got) < len(fds)*darwinSDProcFDInfoSize {
			break
		}
	}
	var listeners []darwinRawListener
	var sockBuf [darwinSDSocketFDInfoSize]byte
	for i := 0; i < min(int(got)/darwinSDProcFDInfoSize, len(fds)); i++ {
		if fds[i].FDType != darwinSDProxFDTypeSocket {
			continue
		}
		n, fdErr := callDarwinPIDFDInfo(sdFn, int32(pid), fds[i].FD, unsafe.Pointer(&sockBuf[0]), darwinSDSocketFDInfoSize)
		if n != darwinSDSocketFDInfoSize {
			if n <= 0 && (fdErr == syscall.EPERM || fdErr == syscall.EACCES || fdErr == syscall.ESRCH) {
				return nil, true
			}
			continue
		}
		if addr, port, ok := parseDarwinSocketFDAddrPort(sockBuf[:]); ok {
			listeners = append(listeners, darwinRawListener{addr: addr, port: port})
		}
	}
	return listeners, false
}

func verifyTCPListenerOwnerPlatform(targetAddr netip.Addr, port int, rootPID int, allowed map[int]struct{}) (int, error) {
	matched, ok := darwinNativeTCPListenerMatches(targetAddr, port, allowed)
	if !ok || len(matched) == 0 {
		lsofMatches, lsofErr := lsofTCPListenerMatches(targetAddr, port)
		if lsofErr == nil && (len(lsofMatches) > 0 || !ok) {
			matched = lsofMatches
		} else if !ok {
			return 0, preflightErr("local_engine_listener_unverifiable")
		}
	}
	return selectTCPListenerOwner(rootPID, allowed, matched)
}

func darwinNativeTCPListenerMatches(targetAddr netip.Addr, port int, allowed map[int]struct{}) ([]tcpListenerMatch, bool) {
	fn, err := loadDarwinLibproc()
	if err != nil {
		return nil, false
	}
	sdFn, err := loadDarwinServiceDiscovery()
	if err != nil {
		return nil, false
	}
	pids, err := ListUIDPIDs(os.Getuid())
	if err != nil {
		if pids, err = ListAllPIDs(); err != nil {
			return nil, false
		}
	}
	seen := make(map[int]struct{}, len(pids)+len(allowed))
	for pid := range allowed {
		seen[pid] = struct{}{}
	}
	for _, pid := range pids {
		if pid > 0 && pid <= math.MaxInt32 {
			seen[pid] = struct{}{}
		}
	}
	var matched []tcpListenerMatch
	for candPID := range seen {
		listeners, _ := darwinPIDRawTCPListeners(candPID, fn, sdFn)
		for _, item := range listeners {
			if item.port == port && listenerAddrMatches(item.addr, targetAddr) {
				matched = append(matched, tcpListenerMatch{PID: candPID, HasPID: true})
			}
		}
	}
	return matched, true
}

func lsofTCPListenerMatches(targetAddr netip.Addr, port int) ([]tcpListenerMatch, error) {
	ctx, cancel := context.WithTimeout(context.Background(), darwinLsofTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-a", fmt.Sprintf("-iTCP:%d", port), "-sTCP:LISTEN", "-F0pftPnT")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || strings.TrimSpace(stdout.String()) != "" {
			return nil, err
		}
	}
	if strings.TrimSpace(stderr.String()) != "" {
		return nil, errors.New("lsof_stderr_nonempty")
	}
	records, err := parseLsofRecords(stdout.String())
	if err != nil {
		return nil, err
	}
	var matched []tcpListenerMatch
	for _, rec := range records {
		if lsofRecordMatches(rec, targetAddr, port) {
			pid, pErr := strconv.Atoi(rec["p"])
			matched = append(matched, tcpListenerMatch{PID: pid, HasPID: pErr == nil && pid > 0})
		}
	}
	return matched, nil
}

func parseLsofRecords(output string) ([]map[string]string, error) {
	var records []map[string]string
	var cur map[string]string
	owner := ""
	for _, field := range strings.Split(output, "\x00") {
		field = strings.TrimLeft(field, "\n")
		if field == "" {
			continue
		}
		key, val := field[:1], field[1:]
		if (key == "p" || key == "f") && cur != nil {
			records = append(records, cur)
			cur = nil
		}
		switch key {
		case "p":
			if pid, err := strconv.Atoi(val); err != nil || pid < 1 {
				return nil, errors.New("lsof_invalid_pid")
			}
			owner = val
		case "f":
			if owner == "" || val == "" {
				return nil, errors.New("lsof_invalid_fd")
			}
			cur = map[string]string{"p": owner, "f": val}
		default:
			if cur == nil {
				return nil, errors.New("lsof_orphan_field")
			}
			if key != "T" || strings.HasPrefix(val, "ST=") {
				cur[key] = val
			}
		}
	}
	if cur != nil {
		records = append(records, cur)
	}
	return records, nil
}

func lsofRecordMatches(rec map[string]string, targetAddr netip.Addr, port int) bool {
	if rec["P"] != "TCP" || rec["T"] != "ST=LISTEN" {
		return false
	}
	name := rec["n"]
	sep := strings.LastIndexByte(name, ':')
	if sep < 0 {
		return false
	}
	if p, err := strconv.Atoi(name[sep+1:]); err != nil || p != port {
		return false
	}
	host := strings.TrimSuffix(strings.TrimPrefix(name[:sep], "["), "]")
	var local netip.Addr
	if host == "*" {
		if rec["t"] == "IPv6" {
			local = netip.IPv6Unspecified()
		} else {
			local = netip.IPv4Unspecified()
		}
	} else if parsed, pErr := netip.ParseAddr(host); pErr == nil {
		local = parsed
	} else {
		return false
	}
	return listenerAddrMatches(local, targetAddr)
}

type procTreeSnapshot struct{}

func snapshotProcTreePlatform() (*procTreeSnapshot, error) { return nil, nil }

func (*procTreeSnapshot) directChildren(pid int) (map[int]struct{}, error) {
	return listDirectChildrenPlatform(pid)
}

func (*procTreeSnapshot) parentPID(pid int) (int, error) {
	return processParentPIDPlatform(pid)
}

func listDirectChildrenPlatform(pid int) (map[int]struct{}, error) {
	if _, _, _, err := darwinReadBSDInfo(pid); err != nil {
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

func processParentPIDPlatform(pid int) (int, error) {
	info, _, _, err := darwinReadBSDInfo(pid)
	if err != nil {
		return 0, err
	}
	return int(info.PPID), nil
}

func isSameUserPIDPlatform(pid int) bool {
	_, _, sameUser, err := darwinReadBSDInfo(pid)
	return err == nil && sameUser
}

func isEphemeralTelemetryProbePlatform(parent, rootPID int, snap LiveProcessSnapshot, children map[int]struct{}) bool {
	return parent == rootPID && len(children) == 0 && snap.Executable == "/usr/sbin/ioreg" &&
		len(snap.Argv) == 6 && (snap.Argv[0] == "ioreg" || snap.Argv[0] == "/usr/sbin/ioreg") &&
		snap.Argv[1] == "-l" && snap.Argv[2] == "-w0" && snap.Argv[3] == "-r" &&
		snap.Argv[4] == "-c" && snap.Argv[5] == "IOAccelerator"
}

func fileDeviceInodePlatform(path string) (uint64, uint64, bool) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, 0, false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, 0, false
	}
	return uint64(uint32(st.Dev)), st.Ino, true
}
