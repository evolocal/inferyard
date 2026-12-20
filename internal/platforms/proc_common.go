package platforms

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

const (
	maxWorkerTreeNodes      = 10000
	workerTreeRetryAttempts = 3
	workerTreeRetrySleep    = 50 * time.Millisecond
)

type (
	// LiveProcessSnapshot captures a point-in-time read-only snapshot of a live process.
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

func preflightErr(code string) error { return &evidence.PreflightError{Code: code} }
func sha256Hex(raw []byte) string    { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }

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

func HashFileCached(ctx context.Context, path string) (string, error) {
	id, err := config.HashFileCached(ctx, path, "")
	return id.SHA256, err
}

// VerifyTCPListenerOwner verifies that every TCP LISTEN socket matching (host, port) belongs to rootPID (or same-user descendant when allowChildren).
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
	ownerPID, err := verifyTCPListenerOwnerPlatform(targetAddr, port, rootPID, collectAllowedListenerPIDs(rootPID, allowChildren))
	if err != nil {
		return 0, "", err
	}
	if afterTicks, err := ProcessStartTicks(rootPID); err != nil || afterTicks != beforeTicks {
		return 0, "", preflightErr("service_process_identity_changed")
	}
	return ownerPID, fmt.Sprintf("tcp://%s:%d/pid:%d", targetAddr.String(), port, ownerPID), nil
}

// ObserveWorkerTree inspects live descendant processes of rootPID and returns sorted binding.json workers[] rows.
func ObserveWorkerTree(rootPID int) ([]map[string]any, error) {
	if rootPID <= 0 {
		return nil, os.ErrNotExist
	}
	for attempt := 0; ; attempt++ {
		rows, err := observeWorkerTreeOnce(rootPID)
		var pe *evidence.PreflightError
		retryable := errors.Is(err, os.ErrNotExist) || (errors.As(err, &pe) &&
			(pe.Code == "local_engine_worker_tree_changed" || pe.Code == "service_process_unavailable" ||
				pe.Code == "service_identity_unreadable" || pe.Code == "service_process_identity_changed"))
		if err == nil || attempt+1 >= workerTreeRetryAttempts || !retryable {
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
		if err != nil || addr.Zone() != "" {
			return netip.Addr{}, errors.New("invalid listener ip address")
		}
		return addr, nil
	}
	addrs, err := net.LookupHost("localhost")
	if err != nil || len(addrs) == 0 {
		return netip.Addr{}, errors.New("localhost resolution failed")
	}
	sort.Strings(addrs)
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
	if rootMatched {
		return rootPID, nil
	}
	return minPID, nil
}

func collectAllowedListenerPIDs(rootPID int, allowChildren bool) map[int]struct{} {
	allowed := map[int]struct{}{rootPID: {}}
	if !allowChildren {
		return allowed
	}
	treeSnap, _ := snapshotProcTreePlatform()
	visited := map[int]struct{}{rootPID: {}}
	for q := []int{rootPID}; len(q) > 0 && len(visited) < maxWorkerTreeNodes; q = q[1:] {
		children, _ := treeSnap.directChildren(q[0])
		for child := range children {
			if _, seen := visited[child]; !seen {
				visited[child], q = struct{}{}, append(q, child)
				if isSameUserPIDPlatform(child) {
					allowed[child] = struct{}{}
				}
			}
		}
	}
	return allowed
}

func readWorkerNode(pid int, treeSnap *procTreeSnapshot) (observedWorkerState, error) {
	snap, err := InspectLiveProcess(pid)
	if err != nil {
		return observedWorkerState{}, err
	}
	ppid, pErr := treeSnap.parentPID(pid)
	kids, kErr := treeSnap.directChildren(pid)
	if pErr != nil || kErr != nil {
		return observedWorkerState{}, preflightErr("local_engine_worker_tree_changed")
	}
	return observedWorkerState{ppid, snap, kids}, nil
}

func observeWorkerTreeOnce(rootPID int) ([]map[string]any, error) {
	rootTicks, err := ProcessStartTicks(rootPID)
	if err != nil {
		return nil, err
	}
	treeSnap, err := snapshotProcTreePlatform()
	if err != nil {
		return nil, err
	}
	first, err := treeSnap.directChildren(rootPID)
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
			return nil, preflightErr("local_engine_worker_tree_changed")
		}
		node, err := readWorkerNode(child, treeSnap)
		if err != nil {
			return nil, err
		}
		if !node.snap.SameUser {
			return nil, preflightErr("local_engine_service_user_mismatch")
		}
		if node.parent != parent {
			return nil, preflightErr("local_engine_worker_tree_changed")
		}
		if isEphemeralTelemetryProbePlatform(parent, rootPID, node.snap, node.children) {
			ignored[child] = struct{}{}
			continue
		}
		states[child] = node
		for grand := range node.children {
			pending = append(pending, [2]int{grand, child})
		}
		exeSHA, err := HashFileCached(context.Background(), node.snap.Executable)
		if err != nil {
			return nil, err
		}
		rows = append(rows, map[string]any{
			"pid": child, "parent_pid": parent, "start_ticks": node.snap.StartTicks, "executable_sha256": exeSHA,
			"argv_sha256": sha256Hex([]byte(strings.Join(node.snap.Argv, "\x00") + "\x00")), "cwd_sha256": sha256Hex([]byte(node.snap.CWD)),
		})
	}
	afterTicks, tErr := ProcessStartTicks(rootPID)
	verifySnap, vErr := snapshotProcTreePlatform()
	if tErr != nil || vErr != nil || afterTicks != rootTicks {
		return nil, preflightErr("local_engine_worker_tree_changed")
	}
	curKids, cErr := verifySnap.directChildren(rootPID)
	if cErr != nil {
		return nil, preflightErr("local_engine_worker_tree_changed")
	}
	for extra := range curKids {
		if _, existed := first[extra]; !existed {
			if node, nErr := readWorkerNode(extra, verifySnap); nErr == nil && isEphemeralTelemetryProbePlatform(node.parent, rootPID, node.snap, node.children) {
				ignored[extra] = struct{}{}
			}
		}
	}
	if !intSetEqualIgnoring(curKids, first, ignored) {
		return nil, preflightErr("local_engine_worker_tree_changed")
	}
	for child, st := range states {
		if cur, err := readWorkerNode(child, verifySnap); err != nil || cur.parent != st.parent ||
			cur.snap.PID != st.snap.PID || cur.snap.StartTicks != st.snap.StartTicks || cur.snap.Executable != st.snap.Executable ||
			cur.snap.CWD != st.snap.CWD || cur.snap.SameUser != st.snap.SameUser || !slices.Equal(cur.snap.Argv, st.snap.Argv) ||
			!intSetEqualIgnoring(cur.children, st.children, nil) {
			return nil, preflightErr("local_engine_worker_tree_changed")
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["pid"].(int) < rows[j]["pid"].(int) })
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

func finalizeLiveProcess(rawExe, rawCWD string, argv []string) (string, string, error) {
	if len(argv) == 0 || !filepath.IsAbs(rawExe) || !filepath.IsAbs(rawCWD) || slices.ContainsFunc(argv, func(s string) bool { return strings.IndexByte(s, 0) >= 0 }) {
		return "", "", preflightErr("service_identity_unreadable")
	}
	exe, err1 := evidence.ResolvePathStrict(rawExe)
	cwd, err2 := evidence.ResolvePathStrict(rawCWD)
	if err1 != nil {
		return "", "", err1
	}
	if err2 != nil {
		return "", "", err2
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return "", "", preflightErr("service_identity_unreadable")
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
	if errP != nil || errT != nil {
		return parsedProcStat{}, false
	}
	out := parsedProcStat{comm: strings.TrimSpace(text[openIdx+1 : closeIdx]), state: fields[0], ppid: ppid, startTicks: ticks}
	if u, errU := strconv.ParseInt(fields[11], 10, 64); errU == nil && u >= 0 {
		if s, errS := strconv.ParseInt(fields[12], 10, 64); errS == nil && s >= 0 {
			out.utime, out.stime, out.hasCPU = u, s, true
		}
	}
	if len(fields) > 21 {
		if r, errR := strconv.ParseInt(fields[21], 10, 64); errR == nil && r > 0 {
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
	nul := bytes.IndexByte(raw[4:], 0)
	if nul < 0 {
		return 0, 0, errors.New("procargs2_missing_exec_path")
	}
	for pos = 4 + nul; pos < len(raw) && raw[pos] == 0; pos++ {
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
	if len(args) == 0 {
		return nil, errors.New("procargs2_empty_args")
	}
	return args, nil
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

func parseProcEnviron(raw []byte, key string) (string, bool) {
	var foundVal string
	found := false
	for _, entry := range bytes.Split(raw, []byte{0}) {
		if eq := bytes.IndexByte(entry, '='); eq > 0 && string(entry[:eq]) == key {
			foundVal, found = string(entry[eq+1:]), true
		}
	}
	return foundVal, found
}

func parseUTF16EnvBlock(u16 []uint16, key string) (string, bool) {
	var foundVal string
	found := false
	for pos := 0; pos < len(u16) && u16[pos] != 0; {
		end := pos
		for end < len(u16) && u16[end] != 0 {
			end++
		}
		if entry := string(utf16.Decode(u16[pos:end])); len(entry) > 0 && entry[0] != '=' {
			if k, v, ok := strings.Cut(entry, "="); ok && strings.EqualFold(k, key) {
				foundVal, found = v, true
			}
		}
		pos = end + 1
	}
	return foundVal, found
}
