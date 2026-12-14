package platforms

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

const (
	maxWorkerTreeNodes      = 10000
	workerTreeRetryAttempts = 3
	workerTreeRetrySleep    = 50 * time.Millisecond
)

// LiveProcessSnapshot captures a point-in-time read-only snapshot of a live process.
type LiveProcessSnapshot struct {
	PID        int
	StartTicks int64
	Executable string
	Argv       []string
	CWD        string
	UID        *int
	Username   string
	SameUser   bool
}

type (
	tcpListenerMatch struct {
		PID    int
		HasPID bool
	}
	observedWorkerState struct {
		parent   int
		snap     LiveProcessSnapshot
		children map[int]struct{}
	}
)

func preflightErr(code string) error { return &evidence.PreflightError{Code: code} }

// ProcessStartTicks returns the OS-native process start identifier matching Python process_start_ticks(pid).
func ProcessStartTicks(pid int) (int64, error) {
	if pid <= 0 {
		return 0, os.ErrNotExist
	}
	return processStartTicksPlatform(pid)
}

// InspectLiveProcess returns live executable, argv, cwd, start_ticks, and same-user ownership for pid.
func InspectLiveProcess(pid int) (LiveProcessSnapshot, error) {
	if pid <= 0 {
		return LiveProcessSnapshot{}, os.ErrNotExist
	}
	return inspectLiveProcessPlatform(pid)
}

// VerifyTCPListenerOwner verifies that every TCP LISTEN socket matching (host, port)
// belongs to rootPID (or a same-user descendant when allowChildren is true).
// Returns ownerPID and listenerIdentity formatted as "tcp://<addr>:<port>/pid:<owner_pid>".
func VerifyTCPListenerOwner(host string, port int, rootPID int, allowChildren bool) (int, string, error) {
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
		if err == nil || attempt+1 >= workerTreeRetryAttempts || !isRetryableWorkerTreeErr(err) {
			return rows, err
		}
		if _, aliveErr := ProcessStartTicks(rootPID); aliveErr != nil {
			return nil, err
		}
		time.Sleep(workerTreeRetrySleep)
	}
}

// FileDeviceInode returns the OS device and inode identifiers for path, following symlinks.
func FileDeviceInode(path string) (uint64, uint64, bool) {
	if path == "" {
		return 0, 0, false
	}
	return fileDeviceInodePlatform(path)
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
		return (local.Is4() && (local == target || local.IsUnspecified())) ||
			(local.Is6() && local.IsUnspecified())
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
		children, err := treeSnap.directChildren(q[0])
		if err != nil {
			continue
		}
		for child := range children {
			if _, seen := visited[child]; !seen {
				visited[child] = struct{}{}
				q = append(q, child)
				if isSameUserPIDPlatform(child) {
					allowed[child] = struct{}{}
				}
			}
		}
	}
	return allowed
}

func isRetryableWorkerTreeErr(err error) bool {
	var pe *evidence.PreflightError
	return errors.Is(err, os.ErrNotExist) || (errors.As(err, &pe) && (pe.Code == "local_engine_worker_tree_changed" ||
		pe.Code == "service_process_unavailable" || pe.Code == "service_identity_unreadable" ||
		pe.Code == "service_process_identity_changed"))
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
	return observedWorkerState{parent: ppid, snap: snap, children: kids}, nil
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
	states, ignored, rows := map[int]observedWorkerState{}, map[int]struct{}{}, make([]map[string]any, 0)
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
		exeSHA, err := hashFileCached(node.snap.Executable)
		if err != nil {
			return nil, err
		}
		rows = append(rows, map[string]any{
			"pid": child, "parent_pid": parent, "start_ticks": node.snap.StartTicks, "executable_sha256": exeSHA,
			"argv_sha256": sha256Hex([]byte(strings.Join(node.snap.Argv, "\x00") + "\x00")),
			"cwd_sha256":  sha256Hex([]byte(node.snap.CWD)),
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
			!sameLiveSnapshot(cur.snap, st.snap) || !intSetEqualIgnoring(cur.children, st.children, nil) {
			return nil, preflightErr("local_engine_worker_tree_changed")
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["pid"].(int) < rows[j]["pid"].(int) })
	return rows, nil
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func sameLiveSnapshot(a, b LiveProcessSnapshot) bool {
	return a.PID == b.PID && a.StartTicks == b.StartTicks && a.Executable == b.Executable &&
		a.CWD == b.CWD && a.SameUser == b.SameUser && slices.Equal(a.Argv, b.Argv)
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
	exe, err := evidence.ResolvePathStrict(rawExe)
	if err != nil {
		return "", "", err
	}
	cwd, err := evidence.ResolvePathStrict(rawCWD)
	if err != nil {
		return "", "", err
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		return "", "", preflightErr("service_identity_unreadable")
	}
	return exe, cwd, nil
}

// HashFileCached returns the stat-validated SHA-256 hex digest of path,
// reusing the shared (resolvedPath, dev, ino, size, mtimeNS) cache in internal/config
// while preserving full TOCTOU and cancellation checks on cache miss.
func HashFileCached(ctx context.Context, path string) (string, error) {
	id, err := config.HashFileCached(ctx, path, "")
	if err != nil {
		return "", err
	}
	return id.SHA256, nil
}

func hashFileCached(path string) (string, error) {
	return HashFileCached(context.Background(), path)
}
