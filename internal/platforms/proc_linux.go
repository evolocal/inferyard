//go:build linux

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
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

const (
	linuxATClkTck            = 17
	linuxInterferenceMaxPIDs = 4096
)

var loadLinuxClkTck = sync.OnceValue(func() int64 {
	if raw, err := os.ReadFile("/proc/self/auxv"); err == nil {
		word := int(unsafe.Sizeof(uintptr(0)))
		for off := 0; off+2*word <= len(raw); off += 2 * word {
			var tag, val uint64
			if word == 8 {
				tag, val = binary.NativeEndian.Uint64(raw[off:off+8]), binary.NativeEndian.Uint64(raw[off+8:off+16])
			} else {
				tag, val = uint64(binary.NativeEndian.Uint32(raw[off:off+4])), uint64(binary.NativeEndian.Uint32(raw[off+4:off+8]))
			}
			if tag == 0 {
				break
			}
			if tag == linuxATClkTck && val > 0 {
				return int64(val)
			}
		}
	}
	return 100
})

func linuxReadProcStat(pid int) (parsedProcStat, error) {
	if pid <= 0 {
		return parsedProcStat{}, os.ErrNotExist
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return parsedProcStat{}, err
	}
	st, ok := parseLinuxProcStatBytes(raw)
	if !ok || st.startTicks <= 0 {
		return parsedProcStat{}, errors.New("invalid_proc_stat")
	}
	if st.state == "Z" || st.state == "X" {
		return parsedProcStat{}, os.ErrNotExist
	}
	return st, nil
}

func processStartTicksPlatform(pid int) (int64, error) {
	st, err := linuxReadProcStat(pid)
	return st.startTicks, err
}

func processParentPIDPlatform(pid int) (int, error) {
	st, err := linuxReadProcStat(pid)
	return st.ppid, err
}

func linuxReadRealUID(pid int) (int, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "Uid:") {
			if f := strings.Fields(line[4:]); len(f) >= 1 {
				return strconv.Atoi(f[0])
			}
		}
	}
	return 0, errors.New("proc_status_uid_missing")
}

func inspectLiveProcessPlatform(pid int) (LiveProcessSnapshot, error) {
	st, err := linuxReadProcStat(pid)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	ruid, err := linuxReadRealUID(pid)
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
	rawCWD, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", pid))
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	exe, cwd, err := finalizeLiveProcess(rawExe, rawCWD, argv)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	if after, err := linuxReadProcStat(pid); err != nil || after.startTicks != st.startTicks {
		return LiveProcessSnapshot{}, preflightErr("service_process_identity_changed")
	}
	return LiveProcessSnapshot{PID: pid, StartTicks: st.startTicks, Executable: exe, Argv: argv, CWD: cwd, UID: &ruid, SameUser: ruid == os.Getuid()}, nil
}

// ReadProcessEnvVar inspects one live process environment variable on Linux via /proc/<pid>/environ.
func ReadProcessEnvVar(pid int, key string) (string, bool, error) {
	if pid <= 0 {
		return "", false, os.ErrNotExist
	}
	if key == "" || strings.ContainsAny(key, "=\x00") {
		return "", false, os.ErrInvalid
	}
	before, err := ProcessStartTicks(pid)
	if err != nil {
		return "", false, err
	}
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		return "", false, err
	}
	val, ok := parseProcEnviron(raw, key)
	if after, err := ProcessStartTicks(pid); err != nil || after != before {
		return "", false, preflightErr("service_process_identity_changed")
	}
	return val, ok, nil
}

type procTreeSnapshot struct {
	ppids    map[int]int
	children map[int]map[int]struct{}
}

func listLinuxProcPIDs() ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	pids := make([]int, 0, len(entries))
	for _, ent := range entries {
		if isAllASCIIDigits(ent.Name()) {
			if pid, err := strconv.Atoi(ent.Name()); err == nil && pid > 0 {
				pids = append(pids, pid)
			}
		}
	}
	return pids, nil
}

func snapshotProcTreePlatform() (*procTreeSnapshot, error) {
	pids, err := listLinuxProcPIDs()
	if err != nil {
		return nil, err
	}
	ppids, children := make(map[int]int, len(pids)), make(map[int]map[int]struct{})
	for _, pid := range pids {
		if st, err := linuxReadProcStat(pid); err == nil {
			ppids[pid] = st.ppid
			if st.ppid > 0 && pid != st.ppid {
				if children[st.ppid] == nil {
					children[st.ppid] = make(map[int]struct{})
				}
				children[st.ppid][pid] = struct{}{}
			}
		}
	}
	return &procTreeSnapshot{ppids: ppids, children: children}, nil
}

func (s *procTreeSnapshot) directChildren(pid int) (map[int]struct{}, error) {
	if s == nil {
		var err error
		if s, err = snapshotProcTreePlatform(); err != nil {
			return nil, err
		}
	}
	if _, ok := s.ppids[pid]; !ok {
		return nil, os.ErrNotExist
	}
	out := make(map[int]struct{}, len(s.children[pid]))
	for k := range s.children[pid] {
		out[k] = struct{}{}
	}
	return out, nil
}

func (s *procTreeSnapshot) parentPID(pid int) (int, error) {
	if s == nil {
		return processParentPIDPlatform(pid)
	}
	if ppid, ok := s.ppids[pid]; ok {
		return ppid, nil
	}
	return 0, os.ErrNotExist
}

func isSameUserPIDPlatform(pid int) bool {
	ruid, err := linuxReadRealUID(pid)
	return err == nil && ruid == os.Getuid()
}

func isEphemeralTelemetryProbePlatform(int, int, LiveProcessSnapshot, map[int]struct{}) bool {
	return false
}

func fileDeviceInodePlatform(path string) (uint64, uint64, bool) {
	if info, err := os.Stat(path); err == nil {
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
			return uint64(st.Dev), uint64(st.Ino), true
		}
	}
	return 0, 0, false
}

func isSystemDaemonPathPlatform(exe string) bool {
	if exe == "" {
		return true
	}
	for _, pref := range []string{"/usr/libexec/", "/lib/systemd/", "/usr/lib/systemd/", "/sbin/", "/usr/sbin/"} {
		if strings.HasPrefix(exe, pref) {
			return true
		}
	}
	return false
}

func sampleProcessesPlatform(ctx context.Context, withArgv bool) ([]rawProcSample, error) {
	pids, err := listLinuxProcPIDs()
	if err != nil {
		return nil, err
	}
	clkTck, pageSize, myUID := max(loadLinuxClkTck(), 1), max(int64(os.Getpagesize()), 1), uint32(os.Getuid())
	out := make([]rawProcSample, 0, min(len(pids), linuxInterferenceMaxPIDs))
	for _, pid := range pids {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if len(out) >= linuxInterferenceMaxPIDs || pid <= 1 {
			continue
		}
		pidDir := fmt.Sprintf("/proc/%d", pid)
		rawStat, err := os.ReadFile(pidDir + "/stat")
		if err != nil {
			continue
		}
		st, ok := parseLinuxProcStatBytes(rawStat)
		if !ok || st.state == "Z" || st.state == "X" {
			continue
		}
		var rssBytes int64
		if st.hasRSS && st.rssPages <= math.MaxInt64/pageSize {
			rssBytes = st.rssPages * pageSize
		}
		exe, sameUser := "", false
		if withArgv || st.startTicks <= 0 {
			exe, _ = os.Readlink(pidDir + "/exe")
			exe = strings.TrimSuffix(exe, " (deleted)")
			if info, sErr := os.Stat(pidDir); sErr == nil {
				if sysSt, ok := info.Sys().(*syscall.Stat_t); ok {
					sameUser = sysSt.Uid == myUID
				}
			}
		}
		sample := rawProcSample{
			PID: pid, PPID: st.ppid, StartTicks: st.startTicks, Name: st.comm,
			Executable: exe, RSSBytes: rssBytes, SystemPath: isSystemDaemonPathPlatform(exe), SameUser: sameUser,
		}
		if st.hasCPU {
			if total := st.utime + st.stime; total <= math.MaxInt64/1_000_000_000 {
				sample.CPUTimeNS = total * 1_000_000_000 / clkTck
			} else {
				sample.CPUTimeNS = int64(float64(total) / float64(clkTck) * 1e9)
			}
			sample.HasCPU = true
		}
		if withArgv && isScriptInterpreter(sample.Name, sample.Executable) {
			if rawCmd, cErr := os.ReadFile(pidDir + "/cmdline"); cErr == nil && len(rawCmd) > 0 {
				for _, p := range bytes.Split(rawCmd, []byte{0}) {
					if len(p) > 0 {
						sample.Argv = append(sample.Argv, string(p))
					}
				}
			}
		}
		out = append(out, sample)
	}
	return out, nil
}

// --- Native live sampler helpers on Linux ---

func readNativeBootID() (string, error)            { return BootID() }
func readNativeClockTicksPerSecond() (int64, bool) { hz := loadLinuxClkTck(); return hz, hz > 0 }
func readNativePageSize() (int64, bool)            { ps := int64(os.Getpagesize()); return ps, ps > 0 }
func readNativeProcessCPU(pid int, startTicks int64) (procCPUCounters, string) {
	return readProcCPUFrom("/proc", pid, startTicks)
}
func readNativeSingleRSS(pid int, startTicks int64) (int64, string, bool, bool) {
	v, r := readProcSingleRSSFrom("/proc", pid, startTicks)
	return v, r, false, false
}
func readNativeMemAvailable() (int64, string) {
	if v, err := readProcMemAvailableFrom("/proc"); err == nil {
		return v, ""
	}
	return 0, "sensor_unavailable"
}
func readNativeHostCPU() ([]int64, string) {
	if vals, err := readProcHostCPUFrom("/proc"); err == nil {
		return vals, ""
	}
	return nil, "source_unavailable"
}
func readNativeSwap(_ int64) (map[string]int64, string) {
	if vals, err := readProcSwapFrom("/proc"); err == nil {
		return vals, ""
	}
	return nil, "source_unavailable"
}

func listRecursiveChildPIDs(rootPID int) ([]int, error) {
	if rootPID <= 0 {
		return nil, os.ErrNotExist
	}
	snap, err := snapshotProcTreePlatform()
	if err != nil {
		return nil, err
	}
	seen, out := map[int]struct{}{rootPID: {}}, make([]int, 0)
	for q := []int{rootPID}; len(q) > 0 && len(seen) < maxWorkerTreeNodes; q = q[1:] {
		for k := range snap.children[q[0]] {
			if _, ok := seen[k]; k > 0 && !ok {
				seen[k], out, q = struct{}{}, append(out, k), append(q, k)
			}
		}
	}
	return out, nil
}

func newPlatformSensors(collectorID, sysRoot string) samplerSensors {
	if collectorID == "linux-resource.v2" {
		s := NewLinuxSensors(sysRoot, 256)
		return samplerSensors{metadata: s.Metadata, collect: s.Collect}
	}
	return noopSamplerSensors()
}

// --- Linux TCP socket & listener ownership ---

func parseLinuxHexEndpoint(token string, ipv6 bool) (netip.Addr, int, bool) {
	ipHex, portHex, ok := strings.Cut(token, ":")
	if !ok || strings.Contains(portHex, ":") {
		return netip.Addr{}, 0, false
	}
	p64, err := strconv.ParseUint(portHex, 16, 16)
	if err != nil || p64 == 0 {
		return netip.Addr{}, 0, false
	}
	addr, err := decodeLinuxSocketAddress(ipHex, ipv6)
	return addr, int(p64), err == nil
}

func linuxPIDOwnedSocketInodes(pid int) (map[string]struct{}, error) {
	fdDir := fmt.Sprintf("/proc/%d/fd", pid)
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return nil, err
	}
	owned := make(map[string]struct{})
	for _, ent := range entries {
		if target, err := os.Readlink(filepath.Join(fdDir, ent.Name())); err == nil && strings.HasPrefix(target, "socket:[") && strings.HasSuffix(target, "]") {
			owned[target[8:len(target)-1]] = struct{}{}
		}
	}
	return owned, nil
}

func readLinuxTCPTables(netDir string) (map[string]TCPSocket, error) {
	byInode, readable := map[string]TCPSocket{}, 0
	for i, name := range []string{"tcp", "tcp6"} {
		raw, err := os.ReadFile(filepath.Join(netDir, name))
		if err != nil {
			continue
		}
		readable++
		for _, line := range strings.Split(string(raw), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) < 10 || (f[3] != "01" && f[3] != "0A") {
				continue
			}
			laddr, lport, okL := parseLinuxHexEndpoint(f[1], i == 1)
			if !okL {
				continue
			}
			if f[3] == "0A" {
				byInode[f[9]] = TCPSocket{State: TCPSocketListen, LocalIP: laddr, LocalPort: lport}
			} else if raddr, rport, okR := parseLinuxHexEndpoint(f[2], i == 1); okR {
				byInode[f[9]] = TCPSocket{State: TCPSocketEstablished, LocalIP: laddr, LocalPort: lport, RemoteIP: raddr, RemotePort: rport}
			}
		}
	}
	if readable == 0 {
		return nil, errors.New("proc tcp table unreadable")
	}
	return byInode, nil
}

func matchLinuxPIDSockets(pid int, byInode map[string]TCPSocket) []TCPSocket {
	owned, err := linuxPIDOwnedSocketInodes(pid)
	if err != nil {
		return nil
	}
	var out []TCPSocket
	for inode := range owned {
		if s, ok := byInode[inode]; ok {
			s.PID = pid
			out = append(out, s)
		}
	}
	return out
}

// ListProcessTreeTCPSockets lists LISTEN and ESTABLISHED TCP sockets held by pids via /proc.
func ListProcessTreeTCPSockets(pids []int) ([]TCPSocket, error) {
	byInode, err := readLinuxTCPTables("/proc/net")
	if err != nil {
		return nil, err
	}
	var out []TCPSocket
	for _, pid := range pids {
		if pid > 0 {
			out = append(out, matchLinuxPIDSockets(pid, byInode)...)
		}
	}
	return out, nil
}

// FindLoopbackTCPClientOwners locates local processes owning loopback TCP client sockets connecting to port.
func FindLoopbackTCPClientOwners(port int, clientPorts, excludePIDs map[int]bool) ([]LoopbackClientOwner, bool) {
	if port <= 0 || len(clientPorts) == 0 {
		return nil, false
	}
	byInode, err := readLinuxTCPTables("/proc/net")
	if err != nil {
		return nil, false
	}
	want := map[string]TCPSocket{}
	for inode, s := range byInode {
		if s.State == TCPSocketEstablished && s.RemotePort == port && IsLoopbackAddr(s.RemoteIP) && clientPorts[s.LocalPort] {
			want[inode] = s
		}
	}
	pids, err := listLinuxProcPIDs()
	if len(want) == 0 || err != nil {
		return nil, false
	}
	var owners []LoopbackClientOwner
	for _, pid := range pids {
		if excludePIDs[pid] {
			continue
		}
		matched := matchLinuxPIDSockets(pid, want)
		if len(matched) == 0 {
			continue
		}
		comm, _ := readTrimmedFile(fmt.Sprintf("/proc/%d/comm", pid))
		for _, s := range matched {
			owners = append(owners, LoopbackClientOwner{PID: pid, Command: comm, LocalIP: s.LocalIP, LocalPort: s.LocalPort, RemoteIP: s.RemoteIP, RemotePort: s.RemotePort})
			for inode, ws := range want {
				if ws.LocalPort == s.LocalPort && ws.RemotePort == s.RemotePort && ws.LocalIP == s.LocalIP && ws.RemoteIP == s.RemoteIP {
					delete(want, inode)
					break
				}
			}
		}
		if len(want) == 0 {
			break
		}
	}
	return owners, len(want) == 0 && len(owners) > 0
}

func verifyTCPListenerOwnerPlatform(targetAddr netip.Addr, port, rootPID int, allowed map[int]struct{}) (int, error) {
	netDir := fmt.Sprintf("/proc/%d/net", rootPID)
	if _, err := os.Stat(netDir); err != nil {
		netDir = "/proc/net"
	}
	byInode, err := readLinuxTCPTables(netDir)
	if err != nil {
		return 0, preflightErr("local_engine_listener_unverifiable")
	}
	inodes := map[string]struct{}{}
	for inode, s := range byInode {
		if s.State == TCPSocketListen && s.LocalPort == port && listenerAddrMatches(s.LocalIP, targetAddr) {
			inodes[inode] = struct{}{}
		}
	}
	if len(inodes) == 0 {
		return 0, preflightErr("local_engine_listener_mismatch")
	}
	covered, matched := make(map[string]struct{}, len(inodes)), []tcpListenerMatch(nil)
	for pid := range allowed {
		if owned, err := linuxPIDOwnedSocketInodes(pid); err == nil {
			for inode := range inodes {
				if _, ok := owned[inode]; ok {
					covered[inode], matched = struct{}{}, append(matched, tcpListenerMatch{pid, true})
				}
			}
		}
	}
	if len(covered) != len(inodes) {
		return 0, preflightErr("local_engine_listener_mismatch")
	}
	if pids, err := listLinuxProcPIDs(); err == nil {
		for _, otherPID := range pids {
			if _, ok := allowed[otherPID]; !ok {
				if owned, err := linuxPIDOwnedSocketInodes(otherPID); err == nil {
					for inode := range inodes {
						if _, ok := owned[inode]; ok {
							return 0, preflightErr("local_engine_listener_mismatch")
						}
					}
				}
			}
		}
	}
	return selectTCPListenerOwner(rootPID, allowed, matched)
}

func collectListenersPlatform(ctx context.Context) ([]listenerProcess, map[string]struct{}, error) {
	sockets, lims, readable := map[string]listenerEndpoint{}, map[string]struct{}{}, 0
	for i, name := range []string{"tcp", "tcp6"} {
		if raw, err := os.ReadFile("/proc/net/" + name); err != nil {
			if !os.IsNotExist(err) || i == 0 {
				lims["listener_table_incomplete"] = struct{}{}
			}
		} else if parseLinuxTCPTable(raw, i == 1, sockets, lims) {
			readable++
		}
	}
	if readable == 0 {
		return nil, nil, &discoveryError{code: "listener_enumeration_failed"}
	}
	if len(sockets) == 0 {
		return nil, lims, nil
	}
	pids, err := listLinuxProcPIDs()
	if err != nil {
		return nil, nil, &discoveryError{code: "listener_enumeration_failed"}
	}
	sort.Ints(pids)

	var procs []listenerProcess
	owned := map[string]bool{}
	for _, pid := range pids {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		ticks, err1 := ProcessStartTicks(pid)
		pidInodes, err2 := linuxPIDOwnedSocketInodes(pid)
		if err1 != nil || err2 != nil {
			lims["listener_ownership_incomplete"] = struct{}{}
			continue
		}
		var inodes []string
		var eps []listenerEndpoint
		for ino := range pidInodes {
			if ep, ok := sockets[ino]; ok {
				inodes, eps = append(inodes, ino), append(eps, ep)
			}
		}
		if len(eps) == 0 {
			continue
		}
		exe, err := ProcessExecutable(pid)
		if err != nil {
			lims["listener_ownership_incomplete"] = struct{}{}
			continue
		}
		name := executableBaseName(exe)
		if after, err := ProcessStartTicks(pid); err != nil {
			lims["listener_ownership_incomplete"] = struct{}{}
		} else if name == "" || ticks <= 0 || after != ticks {
			lims["process_identity_unavailable"] = struct{}{}
		} else {
			procs = append(procs, buildListenerProcess(pid, name, ticks, eps, exe))
			for _, ino := range inodes {
				owned[ino] = true
			}
		}
	}
	for inode := range sockets {
		if !owned[inode] {
			lims["listener_ownership_incomplete"] = struct{}{}
			break
		}
	}
	return procs, lims, nil
}
