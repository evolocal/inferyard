//go:build linux

package platforms

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode/utf8"
)

type linuxProcStat struct {
	state      string
	ppid       int
	startTicks int64
}

func processStartTicksPlatform(pid int) (int64, error) {
	st, err := linuxReadProcStatFrom("/proc", pid)
	if err != nil {
		return 0, err
	}
	return st.startTicks, nil
}

func linuxReadProcStatFrom(procRoot string, pid int) (linuxProcStat, error) {
	if pid <= 0 {
		return linuxProcStat{}, os.ErrNotExist
	}
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "stat"))
	if err != nil {
		return linuxProcStat{}, err
	}
	text := string(raw)
	idx := strings.LastIndexByte(text, ')')
	if idx < 0 || idx+1 >= len(text) {
		return linuxProcStat{}, errors.New("invalid_proc_stat")
	}
	fields := strings.Fields(text[idx+1:])
	if len(fields) <= 19 {
		return linuxProcStat{}, errors.New("invalid_proc_stat")
	}
	if fields[0] == "Z" || fields[0] == "X" {
		return linuxProcStat{}, os.ErrNotExist
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return linuxProcStat{}, errors.New("invalid_proc_stat")
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil || ticks <= 0 {
		return linuxProcStat{}, errors.New("invalid_proc_stat")
	}
	return linuxProcStat{state: fields[0], ppid: ppid, startTicks: ticks}, nil
}

func linuxReadRealUIDFrom(procRoot string, pid int) (int, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "status"))
	if err != nil {
		return 0, err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if !strings.HasPrefix(line, "Uid:") {
			continue
		}
		if fields := strings.Fields(line[len("Uid:"):]); len(fields) >= 1 {
			return strconv.Atoi(fields[0])
		}
	}
	return 0, errors.New("proc_status_uid_missing")
}

func linuxReadCmdlineFrom(procRoot string, pid int) ([]string, error) {
	raw, err := os.ReadFile(filepath.Join(procRoot, strconv.Itoa(pid), "cmdline"))
	if err != nil {
		return nil, err
	}
	raw = bytes.TrimSuffix(raw, []byte{0})
	if len(raw) == 0 {
		return nil, preflightErr("service_identity_unreadable")
	}
	parts := bytes.Split(raw, []byte{0})
	args := make([]string, len(parts))
	for i, part := range parts {
		args[i] = string(part)
	}
	return args, nil
}

func inspectLiveProcessPlatform(pid int) (LiveProcessSnapshot, error) {
	st, err := linuxReadProcStatFrom("/proc", pid)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	ruid, err := linuxReadRealUIDFrom("/proc", pid)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	rawExe, err := ProcessExecutable(pid)
	if err != nil {
		return LiveProcessSnapshot{}, err
	}
	argv, err := linuxReadCmdlineFrom("/proc", pid)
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
	if after, err := linuxReadProcStatFrom("/proc", pid); err != nil || after.startTicks != st.startTicks {
		return LiveProcessSnapshot{}, preflightErr("service_process_identity_changed")
	}
	return LiveProcessSnapshot{
		PID: pid, StartTicks: st.startTicks, Executable: exe, Argv: argv,
		CWD: cwd, UID: &ruid, SameUser: ruid == os.Getuid(),
	}, nil
}

func readLinuxMatchingListenInodes(netDir string, targetAddr netip.Addr, port int) (map[string]struct{}, error) {
	inodes := make(map[string]struct{})
	readable := 0
	for _, tbl := range []struct {
		name string
		ipv6 bool
	}{{"tcp", false}, {"tcp6", true}} {
		raw, err := os.ReadFile(filepath.Join(netDir, tbl.name))
		if err != nil {
			if os.IsNotExist(err) && tbl.ipv6 && targetAddr.Is4() {
				continue
			}
			return nil, preflightErr("local_engine_listener_unverifiable")
		}
		if !utf8.Valid(raw) {
			return nil, preflightErr("local_engine_listener_unverifiable")
		}
		readable++
		lines := strings.Split(strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r"), "\n")
		for _, line := range lines[1:] {
			fields := strings.Fields(line)
			if len(fields) < 10 || fields[3] != "0A" {
				continue
			}
			encoded, portHex, ok := strings.Cut(fields[1], ":")
			if !ok || strings.Contains(portHex, ":") {
				continue
			}
			addr, aErr := decodeLinuxSocketAddress(encoded, tbl.ipv6)
			p, pErr := strconv.ParseUint(portHex, 16, 32)
			if aErr == nil && pErr == nil && int(p) == port && listenerAddrMatches(addr, targetAddr) {
				inodes[fields[9]] = struct{}{}
			}
		}
	}
	if readable == 0 {
		return nil, preflightErr("local_engine_listener_unverifiable")
	}
	return inodes, nil
}

func linuxPIDOwnedSocketInodes(procRoot string, pid int) (map[string]struct{}, error) {
	fdDir := filepath.Join(procRoot, strconv.Itoa(pid), "fd")
	entries, err := os.ReadDir(fdDir)
	if err != nil {
		return nil, err
	}
	owned := make(map[string]struct{})
	for _, ent := range entries {
		target, linkErr := os.Readlink(filepath.Join(fdDir, ent.Name()))
		if linkErr == nil && strings.HasPrefix(target, "socket:[") && strings.HasSuffix(target, "]") {
			owned[target[len("socket:["):len(target)-1]] = struct{}{}
		}
	}
	return owned, nil
}

func verifyLinuxListenerFromProc(
	procRoot string, targetAddr netip.Addr, port int, rootPID int, allowed map[int]struct{},
) (int, error) {
	netDir := filepath.Join(procRoot, strconv.Itoa(rootPID), "net")
	if _, err := os.Stat(netDir); err != nil {
		netDir = filepath.Join(procRoot, "net")
	}
	inodes, err := readLinuxMatchingListenInodes(netDir, targetAddr, port)
	if err != nil {
		return 0, err
	}
	if len(inodes) == 0 {
		return 0, preflightErr("local_engine_listener_mismatch")
	}
	covered := make(map[string]struct{}, len(inodes))
	var matched []tcpListenerMatch
	for pid := range allowed {
		owned, oErr := linuxPIDOwnedSocketInodes(procRoot, pid)
		if oErr != nil {
			continue
		}
		for inode := range inodes {
			if _, ok := owned[inode]; ok {
				covered[inode] = struct{}{}
				matched = append(matched, tcpListenerMatch{PID: pid, HasPID: true})
			}
		}
	}
	if len(covered) != len(inodes) {
		return 0, preflightErr("local_engine_listener_mismatch")
	}
	if entries, rErr := os.ReadDir(procRoot); rErr == nil {
		for _, ent := range entries {
			if !isAllASCIIDigits(ent.Name()) {
				continue
			}
			otherPID, aErr := strconv.Atoi(ent.Name())
			if aErr != nil || otherPID <= 0 {
				continue
			}
			if _, ok := allowed[otherPID]; ok {
				continue
			}
			owned, oErr := linuxPIDOwnedSocketInodes(procRoot, otherPID)
			if oErr != nil {
				continue
			}
			for inode := range inodes {
				if _, ok := owned[inode]; ok {
					return 0, preflightErr("local_engine_listener_mismatch")
				}
			}
		}
	}
	return selectTCPListenerOwner(rootPID, allowed, matched)
}

func verifyTCPListenerOwnerPlatform(targetAddr netip.Addr, port int, rootPID int, allowed map[int]struct{}) (int, error) {
	return verifyLinuxListenerFromProc("/proc", targetAddr, port, rootPID, allowed)
}

type procTreeSnapshot struct {
	ppids    map[int]int
	children map[int]map[int]struct{}
}

func snapshotProcTreePlatform() (*procTreeSnapshot, error) {
	return linuxSnapshotProcTreeFrom("/proc")
}

func linuxSnapshotProcTreeFrom(procRoot string) (*procTreeSnapshot, error) {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil, err
	}
	ppids := make(map[int]int, len(entries))
	children := make(map[int]map[int]struct{})
	for _, ent := range entries {
		if !isAllASCIIDigits(ent.Name()) {
			continue
		}
		candPID, aErr := strconv.Atoi(ent.Name())
		if aErr != nil || candPID <= 0 {
			continue
		}
		st, sErr := linuxReadProcStatFrom(procRoot, candPID)
		if sErr != nil {
			continue
		}
		ppids[candPID] = st.ppid
		if st.ppid > 0 && candPID != st.ppid {
			kids := children[st.ppid]
			if kids == nil {
				kids = make(map[int]struct{})
				children[st.ppid] = kids
			}
			kids[candPID] = struct{}{}
		}
	}
	return &procTreeSnapshot{ppids: ppids, children: children}, nil
}

func (s *procTreeSnapshot) directChildren(pid int) (map[int]struct{}, error) {
	if s == nil {
		return listDirectChildrenPlatform(pid)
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
	ppid, ok := s.ppids[pid]
	if !ok {
		return 0, os.ErrNotExist
	}
	return ppid, nil
}

func listDirectChildrenPlatform(pid int) (map[int]struct{}, error) {
	if _, err := linuxReadProcStatFrom("/proc", pid); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	out := make(map[int]struct{})
	for _, ent := range entries {
		if !isAllASCIIDigits(ent.Name()) {
			continue
		}
		candPID, aErr := strconv.Atoi(ent.Name())
		if aErr != nil || candPID <= 0 || candPID == pid {
			continue
		}
		if st, sErr := linuxReadProcStatFrom("/proc", candPID); sErr == nil && st.ppid == pid {
			out[candPID] = struct{}{}
		}
	}
	return out, nil
}

func processParentPIDPlatform(pid int) (int, error) {
	st, err := linuxReadProcStatFrom("/proc", pid)
	if err != nil {
		return 0, err
	}
	return st.ppid, nil
}

func isSameUserPIDPlatform(pid int) bool {
	ruid, err := linuxReadRealUIDFrom("/proc", pid)
	return err == nil && ruid == os.Getuid()
}

func isEphemeralTelemetryProbePlatform(int, int, LiveProcessSnapshot, map[int]struct{}) bool {
	return false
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
	return uint64(st.Dev), uint64(st.Ino), true
}
