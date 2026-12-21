package platforms

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

const (
	maxWorkerTreeNodes, workerTreeRetryAttempts = 10000, 3
	workerTreeRetrySleep                        = 50 * time.Millisecond
)

type (
	LiveProcessSnapshot struct {
		PID             int
		StartTicks      int64
		Executable, CWD string
		Argv            []string
		UID             *int
		Username        string
		SameUser        bool
	}
	rawProcSample struct {
		PID, PPID                    int
		StartTicks                   int64
		Name, Executable             string
		Argv                         []string
		RSSBytes, CPUTimeNS          int64
		HasCPU, SystemPath, SameUser bool
	}
	tcpListenerMatch struct {
		PID    int
		HasPID bool
	}
	observedWorkerState struct {
		parent   int
		snap     LiveProcessSnapshot
		children map[int]struct{}
	}
	parsedProcStat struct {
		comm, state                        string
		ppid                               int
		utime, stime, startTicks, rssPages int64
		hasCPU, hasRSS                     bool
	}
)

var workerTreeRetryCodes = stringSet("local_engine_worker_tree_changed", "service_process_unavailable", "service_identity_unreadable", "service_process_identity_changed")

func preflightErr(code string) error { return &evidence.PreflightError{Code: code} }
func sha256Hex(raw []byte) string    { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }
func HashFileCached(ctx context.Context, p string) (string, error) {
	id, err := config.HashFileCached(ctx, p, "")
	return id.SHA256, err
}
func statDeviceID(path string) (uint64, bool) {
	dev, _, ok := fileDeviceInodePlatform(path)
	return dev, ok
}
func ProcessStartTicks(pid int) (int64, error) {
	if pid <= 0 {
		return 0, os.ErrNotExist
	}
	return processStartTicksPlatform(pid)
}
func InspectLiveProcess(pid int) (LiveProcessSnapshot, error) {
	if pid <= 0 {
		return LiveProcessSnapshot{}, os.ErrNotExist
	}
	return inspectLiveProcessPlatform(pid)
}
func FileDeviceInode(path string) (uint64, uint64, bool) {
	if path == "" {
		return 0, 0, false
	}
	return fileDeviceInodePlatform(path)
}
func ReadProcessEnvVar(pid int, key string) (string, bool, error) {
	if pid <= 0 {
		return "", false, os.ErrNotExist
	}
	if key == "" || strings.ContainsAny(key, "=\x00") {
		return "", false, os.ErrInvalid
	}
	before, e1 := ProcessStartTicks(pid)
	val, ok, e2 := readProcessEnvVarPlatform(pid, key)
	if err := cmp.Or(e1, e2); err != nil {
		return "", false, err
	}
	if after, err := ProcessStartTicks(pid); err != nil || after != before {
		return "", false, preflightErr("service_process_identity_changed")
	}
	return val, ok, nil
}
func readWithStableTicks[T any](pid int, want int64, ticksFn func(int) (int64, error), readFn func() (T, error)) (T, string, error) {
	var zero T
	check := func() (string, error) {
		if t, err := ticksFn(pid); err != nil {
			return "source_unavailable", err
		} else if t != want {
			return "source_changed", nil
		}
		return "", nil
	}
	if reason, err := check(); reason != "" {
		return zero, reason, err
	}
	val, err := readFn()
	if err != nil {
		return zero, "source_unavailable", err
	}
	if reason, err := check(); reason != "" {
		return zero, reason, err
	}
	return val, "", nil
}
func bfsChildPIDs(rootPID int, nextFn func(int) []int) []int {
	seen, out := map[int]struct{}{rootPID: {}}, []int{}
	for q := []int{rootPID}; len(q) > 0 && len(seen) < maxWorkerTreeNodes; q = q[1:] {
		for _, k := range nextFn(q[0]) {
			if _, ok := seen[k]; k > 0 && !ok {
				seen[k], out, q = struct{}{}, append(out, k), append(q, k)
			}
		}
	}
	return out
}
func traceAncestors(startPID int, parentOf func(int) (int, bool)) map[int]bool {
	anc := map[int]bool{}
	for pid := startPID; pid > 1 && !anc[pid] && len(anc) < 64; {
		anc[pid] = true
		if ppid, ok := parentOf(pid); !ok || ppid <= 1 || ppid == pid {
			break
		} else {
			pid = ppid
		}
	}
	return anc
}
func verifyListenerProcess(pid int, listeners []listenerEndpoint, ticks int64, exe string, ticksAfter func(int) (int64, error), lims map[string]struct{}) (listenerProcess, bool) {
	if after, err := ticksAfter(pid); err != nil {
		lims["listener_ownership_incomplete"] = struct{}{}
	} else if name := executableBaseName(exe); name == "" || ticks <= 0 || after != ticks {
		lims["process_identity_unavailable"] = struct{}{}
	} else {
		return buildListenerProcess(pid, name, ticks, listeners, exe), true
	}
	return listenerProcess{}, false
}
func loopbackListenersFromSockets(socks []TCPSocket) (out []listenerEndpoint) {
	for _, s := range socks {
		if s.State == TCPSocketListen {
			if host, ok := loopbackHostAddr(s.LocalIP); ok {
				out = append(out, listenerEndpoint{host, s.LocalPort})
			}
		}
	}
	return
}
func matchTCPListenerSockets(socks []TCPSocket, targetAddr netip.Addr, port int) (out []tcpListenerMatch) {
	for _, s := range socks {
		if s.State == TCPSocketListen && s.LocalPort == port && listenerAddrMatches(s.LocalIP, targetAddr) {
			out = append(out, tcpListenerMatch{s.PID, s.PID > 0})
		}
	}
	return
}
func VerifyTCPListenerOwner(host string, port, rootPID int, allowChildren bool) (int, string, error) {
	if rootPID <= 0 {
		return 0, "", os.ErrNotExist
	}
	targetAddr, err := parseListenerTargetAddr(host)
	if port < 1 || port > 65535 || err != nil {
		return 0, "", preflightErr("local_engine_listener_mismatch")
	}
	beforeTicks, err := ProcessStartTicks(rootPID)
	if err != nil {
		return 0, "", err
	}
	allowed := map[int]struct{}{rootPID: {}}
	if allowChildren {
		treeSnap, _ := snapshotProcTreePlatform()
		for _, child := range bfsChildPIDs(rootPID, func(pid int) []int { kids, _ := treeSnap.directChildren(pid); return slices.Collect(maps.Keys(kids)) }) {
			if isSameUserPIDPlatform(child) {
				allowed[child] = struct{}{}
			}
		}
	}
	ownerPID, err := verifyTCPListenerOwnerPlatform(targetAddr, port, rootPID, allowed)
	if err != nil {
		return 0, "", err
	}
	if afterTicks, err := ProcessStartTicks(rootPID); err != nil || afterTicks != beforeTicks {
		return 0, "", preflightErr("service_process_identity_changed")
	}
	return ownerPID, fmt.Sprintf("tcp://%s:%d/pid:%d", targetAddr.String(), port, ownerPID), nil
}
func ObserveWorkerTree(rootPID int) ([]map[string]any, error) {
	if rootPID <= 0 {
		return nil, os.ErrNotExist
	}
	for attempt := 0; ; attempt++ {
		rows, err := observeWorkerTreeOnce(rootPID)
		var pe *evidence.PreflightError
		if err == nil || attempt+1 >= workerTreeRetryAttempts || (!errors.Is(err, os.ErrNotExist) && !(errors.As(err, &pe) && workerTreeRetryCodes[pe.Code])) {
			return rows, err
		}
		if _, aliveErr := ProcessStartTicks(rootPID); aliveErr != nil {
			return nil, err
		}
		time.Sleep(workerTreeRetrySleep)
	}
}
func parseListenerTargetAddr(host string) (netip.Addr, error) {
	cleaned := strings.TrimSuffix(strings.TrimPrefix(host, "["), "]")
	if !strings.EqualFold(cleaned, "localhost") {
		addr, err := netip.ParseAddr(cleaned)
		return addr, pick(err == nil && addr.Zone() == "", error(nil), errors.New("invalid listener ip address"))
	}
	addrs, err := net.LookupHost("localhost")
	if err != nil || len(addrs) == 0 {
		return netip.Addr{}, errors.New("localhost resolution failed")
	}
	slices.Sort(addrs)
	var first netip.Addr
	for _, raw := range addrs {
		ip, pErr := netip.ParseAddr(raw)
		if pErr != nil || ip.Zone() != "" || !ip.IsLoopback() {
			return netip.Addr{}, errors.New("localhost resolved outside loopback")
		}
		if ip.String() == "127.0.0.1" {
			return ip, nil
		}
		if !first.IsValid() {
			first = ip
		}
	}
	return first, nil
}
func listenerAddrMatches(local, target netip.Addr) bool {
	if !local.IsValid() || !target.IsValid() {
		return false
	}
	local, target = local.WithZone(""), target.WithZone("")
	if local.Is4In6() {
		local = local.Unmap()
	}
	if target.Is4() {
		return (local.Is4() && (local == target || local.IsUnspecified())) || (local.Is6() && local.IsUnspecified())
	}
	return local.Is6() && (local == target || local.IsUnspecified())
}
func selectTCPListenerOwner(rootPID int, allowed map[int]struct{}, matched []tcpListenerMatch) (int, error) {
	if len(matched) == 0 {
		return 0, preflightErr("local_engine_listener_mismatch")
	}
	rootMatched, minPID := false, 0
	for _, m := range matched {
		if _, ok := allowed[m.PID]; !m.HasPID || m.PID <= 0 || !ok {
			return 0, preflightErr("local_engine_listener_mismatch")
		}
		rootMatched = rootMatched || m.PID == rootPID
		if minPID == 0 || m.PID < minPID {
			minPID = m.PID
		}
	}
	return pick(rootMatched, rootPID, minPID), nil
}
func readWorkerNode(pid int, treeSnap *procTreeSnapshot) (observedWorkerState, error) {
	snap, err := InspectLiveProcess(pid)
	if err != nil {
		return observedWorkerState{}, err
	}
	ppid, pErr := treeSnap.parentPID(pid)
	kids, kErr := treeSnap.directChildren(pid)
	if cmp.Or(pErr, kErr) != nil {
		return observedWorkerState{}, preflightErr("local_engine_worker_tree_changed")
	}
	return observedWorkerState{ppid, snap, kids}, nil
}
func observeWorkerTreeOnce(rootPID int) ([]map[string]any, error) {
	changedErr, err := preflightErr("local_engine_worker_tree_changed"), error(nil)
	rootTicks := tryGet(&err, func() (int64, error) { return ProcessStartTicks(rootPID) })
	treeSnap := tryGet(&err, snapshotProcTreePlatform)
	first := tryGet(&err, func() (map[int]struct{}, error) { return treeSnap.directChildren(rootPID) })
	if err != nil {
		return nil, err
	}
	pending := make([][2]int, 0, len(first))
	for child := range first {
		pending = append(pending, [2]int{child, rootPID})
	}
	states, ignored, rows := map[int]observedWorkerState{}, map[int]struct{}{}, []map[string]any{}
	for len(pending) > 0 {
		child, parent := pending[len(pending)-1][0], pending[len(pending)-1][1]
		pending = pending[:len(pending)-1]
		_, dup := states[child]
		_, skip := ignored[child]
		if child == rootPID || dup || skip || len(states) >= maxWorkerTreeNodes {
			return nil, changedErr
		}
		if node, err := readWorkerNode(child, treeSnap); err != nil {
			return nil, err
		} else if !node.snap.SameUser {
			return nil, preflightErr("local_engine_service_user_mismatch")
		} else if node.parent != parent {
			return nil, changedErr
		} else if isEphemeralTelemetryProbePlatform(parent, rootPID, node.snap, node.children) {
			ignored[child] = struct{}{}
		} else if exeSHA, err := HashFileCached(context.Background(), node.snap.Executable); err != nil {
			return nil, err
		} else {
			states[child] = node
			for grand := range node.children {
				pending = append(pending, [2]int{grand, child})
			}
			rows = append(rows, map[string]any{"pid": child, "parent_pid": parent, "start_ticks": node.snap.StartTicks, "executable_sha256": exeSHA, "argv_sha256": sha256Hex([]byte(strings.Join(node.snap.Argv, "\x00") + "\x00")), "cwd_sha256": sha256Hex([]byte(node.snap.CWD))})
		}
	}
	afterTicks, tErr := ProcessStartTicks(rootPID)
	verifySnap, vErr := snapshotProcTreePlatform()
	curKids, cErr := verifySnap.directChildren(rootPID)
	if cmp.Or(tErr, vErr, cErr) != nil || afterTicks != rootTicks {
		return nil, changedErr
	}
	for extra := range curKids {
		if _, existed := first[extra]; !existed {
			if node, nErr := readWorkerNode(extra, verifySnap); nErr == nil && isEphemeralTelemetryProbePlatform(node.parent, rootPID, node.snap, node.children) {
				ignored[extra] = struct{}{}
			}
		}
	}
	if !intSetEqualIgnoring(curKids, first, ignored) {
		return nil, changedErr
	}
	for child, st := range states {
		if cur, err := readWorkerNode(child, verifySnap); err != nil || cur.parent != st.parent ||
			cur.snap.PID != st.snap.PID || cur.snap.StartTicks != st.snap.StartTicks || cur.snap.Executable != st.snap.Executable ||
			cur.snap.CWD != st.snap.CWD || cur.snap.SameUser != st.snap.SameUser || !slices.Equal(cur.snap.Argv, st.snap.Argv) ||
			!intSetEqualIgnoring(cur.children, st.children, nil) {
			return nil, changedErr
		}
	}
	slices.SortFunc(rows, func(a, b map[string]any) int { return cmp.Compare(a["pid"].(int), b["pid"].(int)) })
	return rows, nil
}
func intSetEqualIgnoring(a, b, ignore map[int]struct{}) bool {
	for _, pair := range [2][2]map[int]struct{}{{a, b}, {b, a}} {
		for k := range pair[0] {
			_, skip := ignore[k]
			if _, ok := pair[1][k]; !skip && !ok {
				return false
			}
		}
	}
	return true
}
func finishLiveProcessSnapshot(pid int, before int64, rawExe, rawCWD string, argv []string, ticksFn func(int) (int64, error)) (string, string, error) {
	if len(argv) == 0 || !filepath.IsAbs(rawExe) || !filepath.IsAbs(rawCWD) || slices.ContainsFunc(argv, func(s string) bool { return strings.IndexByte(s, 0) >= 0 }) {
		return "", "", preflightErr("service_identity_unreadable")
	}
	exe, e1 := evidence.ResolvePathStrict(rawExe)
	cwd, e2 := evidence.ResolvePathStrict(rawCWD)
	if err := cmp.Or(e1, e2); err != nil {
		return "", "", err
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return "", "", preflightErr("service_identity_unreadable")
	}
	if after, err := ticksFn(pid); err != nil || after != before {
		return "", "", preflightErr("service_process_identity_changed")
	}
	return exe, cwd, nil
}
func parseLinuxProcStatBytes(raw []byte) (parsedProcStat, bool) {
	text := string(raw)
	openIdx, closeIdx := strings.IndexByte(text, '('), strings.LastIndexByte(text, ')')
	if openIdx < 0 || closeIdx <= openIdx || closeIdx+1 >= len(text) {
		return parsedProcStat{}, false
	}
	fields := strings.Fields(text[closeIdx+1:])
	if len(fields) <= 19 {
		return parsedProcStat{}, false
	}
	ppid, errP := strconv.Atoi(fields[1])
	ticks, errT := strconv.ParseInt(fields[19], 10, 64)
	if cmp.Or(errP, errT) != nil {
		return parsedProcStat{}, false
	}
	out := parsedProcStat{comm: strings.TrimSpace(text[openIdx+1 : closeIdx]), state: fields[0], ppid: ppid, startTicks: ticks}
	if u, e1 := strconv.ParseInt(fields[11], 10, 64); e1 == nil && u >= 0 {
		if s, e2 := strconv.ParseInt(fields[12], 10, 64); e2 == nil && s >= 0 {
			out.utime, out.stime, out.hasCPU = u, s, true
		}
	}
	if len(fields) > 21 {
		if r, err := strconv.ParseInt(fields[21], 10, 64); err == nil && r > 0 {
			out.rssPages, out.hasRSS = r, true
		}
	}
	return out, true
}
func parseKernProcArgs2Header(raw []byte) (argc, pos int, err error) {
	if len(raw) < 4 {
		return 0, 0, errors.New("procargs2_truncated")
	}
	if argc = int(binary.LittleEndian.Uint32(raw[:4])); argc <= 0 || argc > 65536 {
		return 0, 0, errors.New("procargs2_invalid_argc")
	}
	if nul := bytes.IndexByte(raw[4:], 0); nul < 0 {
		return 0, 0, errors.New("procargs2_missing_exec_path")
	} else {
		for pos = 4 + nul; pos < len(raw) && raw[pos] == 0; pos++ {
		}
	}
	return argc, pos, nil
}
func parseKernProcArgs2(raw []byte) ([]string, error) {
	argc, pos, err := parseKernProcArgs2Header(raw)
	if err != nil {
		return nil, err
	}
	args := make([]string, 0, argc)
	for len(args) < argc && pos < len(raw) {
		if end := bytes.IndexByte(raw[pos:], 0); end < 0 {
			args = append(args, string(raw[pos:]))
			break
		} else {
			args, pos = append(args, string(raw[pos:pos+end])), pos+end+1
		}
	}
	return args, pick(len(args) > 0, error(nil), errors.New("procargs2_empty_args"))
}
func parseKernProcArgs2Env(raw []byte, key string) (string, bool, error) {
	argc, pos, err := parseKernProcArgs2Header(raw)
	if err != nil {
		return "", false, err
	}
	for range argc {
		if pos >= len(raw) {
			return "", false, errors.New("procargs2_truncated_argv")
		}
		if end := bytes.IndexByte(raw[pos:], 0); end < 0 {
			return "", false, nil
		} else {
			pos += end + 1
		}
	}
	if end := bytes.Index(raw[pos:], []byte{0, 0}); end >= 0 {
		raw = raw[pos : pos+end+1]
	} else {
		raw = raw[pos:]
	}
	if len(raw) > 0 && raw[0] == 0 {
		return "", false, nil
	}
	val, ok := parseProcEnviron(raw, key)
	return val, ok, nil
}
func parseProcEnviron(raw []byte, key string) (val string, found bool) {
	for _, entry := range bytes.Split(raw, []byte{0}) {
		if eq := bytes.IndexByte(entry, '='); eq > 0 && string(entry[:eq]) == key {
			val, found = string(entry[eq+1:]), true
		}
	}
	return
}
func parseUTF16EnvBlock(u16 []uint16, key string) (val string, found bool) {
	for pos := 0; pos < len(u16) && u16[pos] != 0; {
		end := pos
		for end < len(u16) && u16[end] != 0 {
			end++
		}
		if entry := string(utf16.Decode(u16[pos:end])); len(entry) > 0 && entry[0] != '=' {
			if k, v, ok := strings.Cut(entry, "="); ok && strings.EqualFold(k, key) {
				val, found = v, true
			}
		}
		pos = end + 1
	}
	return
}
