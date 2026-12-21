package platforms

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

const (
	memDefaultMaxProcesses                             = 4096
	memDefaultDeadline                                 = 5 * time.Second
	memMacOSIdentitySource, memMacOSRSSSource          = "psutil:macos:raw_kernel_starttime:microseconds", "psutil:Process.memory_info:rss_bytes"
	memMacOSMemTotalSource, memMacOSMemAvailSource     = "psutil:virtual_memory:total_bytes", "psutil:virtual_memory:available_bytes"
	memWindowsIdentitySource                           = "GetProcessTimes:creation_FILETIME_100ns_since_1601"
	memWindowsRSSSource, memWindowsPrivateSource       = "psutil:Windows:WorkingSetSize:bytes", "psutil:Windows:PrivateUsage:bytes"
	memWindowsMemTotalSource, memWindowsMemAvailSource = "GlobalMemoryStatusEx:ullTotalPhys", "GlobalMemoryStatusEx:ullAvailPhys"
)

var (
	errMemUnsupported        = errors.New("unsupported_platform")
	memBaseLimitations       = []string{"rss_sum_is_not_releasable_memory", "application_membership_may_be_incomplete", "embedded_or_unrecognized_agents_cannot_be_identified", "review_requires_user_check_of_work_tasks_and_connections", "snapshot_is_not_atomic_or_authorization_to_close"}
	memWindowsLimitations    = []string{"private_commit_is_not_resident_or_reclaimable_memory", "executable_groups_do_not_prove_application_ownership", "windows_unknown_groups_never_recommend_termination"}
	memMacOSSystemPrefixes   = []string{"/System/", "/usr/bin/", "/usr/sbin/", "/usr/libexec/", "/sbin/", "/bin/"}
	memProtectedApps         = stringSet("lody", "cursor", "visual studio code", "terminal", "iterm", "iterm2", "warp", "lm studio", "omlx", "raycast", "clash verge", "uuremote", "rustdesk", "anydesk", "teamviewer", "magpie", "kimi", "kimicu", "grok bot")
	memProtectedBinaries     = stringSet("codex", "claude", "lody", "llama-server", "ollama", "omlx", "sshd", "ssh", "mosh")
	memWindowsProtectedParts = stringSet(".lody", ".codex", ".claude", "windows defender", "windows defender advanced threat protection")
	memWindowsProtectedNames = stringSet("system", "registry", "secure system", "memory compression", "smss.exe", "csrss.exe", "wininit.exe", "winlogon.exe", "services.exe", "svchost.exe", "lsass.exe", "lsaiso.exe", "msmpeng.exe", "nissrv.exe", "mssense.exe", "securityhealthservice.exe", "securityhealthsystray.exe", "sgrmbroker.exe", "senseir.exe", "sensece.exe", "codex.exe", "claude.exe", "lody.exe", "cursor.exe", "code.exe", "dimagent.exe", "kimi.exe", "kimicu.exe", "grokbot.exe", "llama-server.exe", "ollama.exe", "lm studio.exe", "ssh.exe", "sshd.exe", "mosh.exe", "powershell.exe", "pwsh.exe", "cmd.exe", "windowsterminal.exe", "conhost.exe", "openconsole.exe", "rustdesk.exe", "anydesk.exe", "teamviewer.exe", "uuremote.exe")
	memRequiredFields        = stringSet("schema_version", "kind", "platform", "captured_at", "collection_ns", "memory_total", "memory_available", "coverage", "budget", "protected_requests", "processes", "groups", "limitations")
)

type (
	MemoryCheckOptions struct {
		ProtectPIDs []int
		OutDir      string
		Deadline    time.Duration
	}
	MemoryCheckExecution struct {
		ExitCode                          int
		Status, Completeness, EvidenceDir string
		Limitations                       []string
		Details                           map[string]any
	}
	MemReading struct {
		Value         *int64  `json:"value"`
		Source        string  `json:"source"`
		MissingReason *string `json:"missing_reason"`
	}
	memBundleInfo struct {
		Key  string `json:"key"`
		Name string `json:"name"`
		Path string `json:"path"`
	}
	memRawRow struct {
		PID                         int            `json:"pid"`
		StartIdentity               *int64         `json:"start_identity"`
		ParentPID                   int            `json:"parent_pid"`
		ParentStartIdentity         *int64         `json:"parent_start_identity"`
		ParentIdentityMissingReason *string        `json:"parent_identity_missing_reason"`
		Name                        string         `json:"name"`
		UID                         *int           `json:"uid,omitempty"`
		Owner                       *string        `json:"owner,omitempty"`
		Session                     *int           `json:"session,omitempty"`
		OwnershipMissingReason      *string        `json:"ownership_missing_reason,omitempty"`
		Executable                  *string        `json:"executable"`
		Bundle                      *memBundleInfo `json:"bundle,omitempty"`
		Image                       *memBundleInfo `json:"image,omitempty"`
		RSS                         MemReading     `json:"rss"`
		PrivateCommit               *MemReading    `json:"private_commit,omitempty"`
		MissingReason               *string        `json:"missing_reason"`
	}
	memSnapshot struct {
		TotalPIDs, CallerPID, CollectorPID int
		MemoryTotal, MemoryAvailable       MemReading
		CallerOwner, SystemRoot            *string
		CallerSession                      *int
		TruncationReason                   *string
		CollectionNS                       int64
		Rows                               []memRawRow
	}
)

func strPtr(s string) *string                      { return &s }
func intPtr(v int) *int                            { return &v }
func int64Ptr(v int64) *int64                      { return &v }
func memReadingPtr(r MemReading) *MemReading       { return &r }
func memReadingVal(v int64, src string) MemReading { return MemReading{Value: &v, Source: src} }
func memReadingErr(src, r string) MemReading       { return MemReading{Source: src, MissingReason: &r} }
func memReadingMap(r MemReading) map[string]any {
	return map[string]any{"value": ptrVal(r.Value), "source": r.Source, "missing_reason": ptrVal(r.MissingReason)}
}
func memCollectSnapshotLoop(ctx context.Context, started time.Time, pids []int, maxProcesses int, snap *memSnapshot, observe func(int) memRawRow) *memSnapshot {
	snap.TotalPIDs = len(pids)
	limit := len(pids)
	if limit > maxProcesses {
		limit, snap.TruncationReason = maxProcesses, strPtr("process_limit")
	}
	snap.Rows = make([]memRawRow, 0, limit)
	for _, pid := range pids[:limit] {
		if ctx != nil && ctx.Err() != nil {
			snap.TruncationReason = strPtr("deadline")
			break
		}
		snap.Rows = append(snap.Rows, observe(pid))
	}
	snap.CollectionNS = max(time.Since(started).Nanoseconds(), 0)
	return snap
}
func memParentIdentity(pid int, startFn func(int) (int64, error)) (*int64, *string) {
	if pid <= 0 {
		return nil, nil
	}
	if start, err := startFn(pid); err == nil && start > 0 {
		return &start, nil
	}
	return nil, strPtr("parent_identity_unavailable")
}
func memReconcileParent(row *memRawRow, finalPID int, startFn func(int) (int64, error), checkAfterChild bool) {
	finalStart, finalReason := memParentIdentity(finalPID, startFn)
	if finalPID != row.ParentPID || (finalStart != nil && row.ParentStartIdentity != nil && (*finalStart != *row.ParentStartIdentity || (checkAfterChild && row.StartIdentity != nil && *finalStart > *row.StartIdentity))) {
		row.ParentPID, row.ParentStartIdentity, row.ParentIdentityMissingReason = finalPID, nil, strPtr("parent_identity_changed")
	} else if row.ParentIdentityMissingReason != nil || finalReason != nil {
		row.ParentStartIdentity = nil
		if row.ParentIdentityMissingReason == nil {
			row.ParentIdentityMissingReason = finalReason
		}
	}
}
func RunSampleMemoryWorker(w io.Writer, maxProcesses int) int {
	signal.Ignore(os.Interrupt)
	if w == nil {
		w = os.Stdout
	}
	if !memPlatformSupported() {
		_ = memEmitLine(w, "error", nil)
		return 2
	}
	snap, err := memCollectPlatformSnapshot(context.Background(), posOr(maxProcesses, memDefaultMaxProcesses))
	if err != nil {
		_ = memEmitLine(w, "error", nil)
		return 1
	}
	host := map[string]any{"total_pids": snap.TotalPIDs, "memory_total": snap.MemoryTotal, "memory_available": snap.MemoryAvailable}
	if memPlatformIsWindows() {
		host["caller_owner"], host["caller_session"], host["collector_pid"], host["system_root"] = snap.CallerOwner, snap.CallerSession, snap.CollectorPID, snap.SystemRoot
	}
	if memEmitLine(w, "host", host) != nil {
		return 1
	}
	if slices.ContainsFunc(snap.Rows, func(row memRawRow) bool { return memEmitLine(w, "process", row) != nil }) {
		return 1
	}
	return pick(memEmitLine(w, "done", ptrVal(snap.TruncationReason)) == nil, 0, 1)
}
func memEmitLine(w io.Writer, tag string, payload any) error {
	raw, err := json.Marshal([]any{tag, payload})
	if err != nil {
		return err
	}
	var out bytes.Buffer
	out.Grow(len(raw) + 16)
	for _, r := range string(raw) {
		if r < 0x80 {
			out.WriteByte(byte(r))
		} else if r <= 0xFFFF {
			_, _ = fmt.Fprintf(&out, `\u%04x`, r)
		} else {
			r1, r2 := utf16.EncodeRune(r)
			_, _ = fmt.Fprintf(&out, `\u%04x\u%04x`, r1, r2)
		}
	}
	out.WriteByte('\n')
	if _, err := w.Write(out.Bytes()); err != nil {
		return err
	}
	if f, ok := w.(interface{ Flush() error }); ok {
		return f.Flush()
	}
	return nil
}
func RunMemoryCheck(ctx context.Context, opts MemoryCheckOptions) (*MemoryCheckExecution, error) {
	if !memPlatformSupported() {
		return &MemoryCheckExecution{ExitCode: 2, Status: "blocked", Completeness: "incomplete", Limitations: []string{"unsupported_platform"}}, nil
	}
	if slices.ContainsFunc(opts.ProtectPIDs, func(pid int) bool { return pid <= 0 }) {
		return nil, &evidence.ContractError{Field: "protect_pids", Reason: "PID must be a positive integer"}
	}
	deadline := posOr(opts.Deadline, memDefaultDeadline)
	runCtx, cancel := context.WithTimeout(ctxOrBg(ctx), deadline)
	defer cancel()
	ioErr := &MemoryCheckExecution{ExitCode: 4, Status: "error", Completeness: "incomplete", Limitations: []string{"io_error"}}
	snap, err := memCollectPlatformSnapshot(runCtx, memDefaultMaxProcesses)
	if err != nil {
		return ioErr, nil
	}
	details, complete, limits, err := memBuildReport(snap, opts.ProtectPIDs, memPlatformIsWindows(), os.Getuid(), max(int(math.Ceil(deadline.Seconds())), 1), memDefaultMaxProcesses)
	if err != nil {
		return nil, err
	}
	if opts.OutDir != "" {
		if _, err := os.Lstat(opts.OutDir); err == nil || !os.IsNotExist(err) {
			return ioErr, nil
		}
		if raw, mErr := canonicaljson.MarshalCompact(details); mErr != nil || os.MkdirAll(filepath.Dir(opts.OutDir), 0o755) != nil || os.Mkdir(opts.OutDir, 0o700) != nil || evidence.AtomicBytes(filepath.Join(opts.OutDir, "memory-check.json"), raw) != nil {
			return ioErr, nil
		}
	}
	return pick(complete, &MemoryCheckExecution{0, "inspected", "complete", opts.OutDir, limits, details}, &MemoryCheckExecution{3, "partial", "incomplete", opts.OutDir, limits, details}), nil
}
func memParentVerified(row, parent *memRawRow, monotonic bool) bool {
	return parent != nil && row.ParentIdentityMissingReason == nil && row.StartIdentity != nil && parent.StartIdentity != nil && row.ParentStartIdentity != nil && *row.ParentStartIdentity == *parent.StartIdentity && (!monotonic || *parent.StartIdentity <= *row.StartIdentity)
}
func memAncestors(pid int, rows map[int]*memRawRow, monotonic bool) map[int]struct{} {
	seen := map[int]struct{}{}
	for row := rows[pid]; row != nil; row = rows[pid] {
		if _, dup := seen[pid]; dup {
			break
		}
		seen[pid] = struct{}{}
		parent := rows[row.ParentPID]
		if !memParentVerified(row, parent, monotonic) {
			break
		}
		pid = parent.PID
	}
	return seen
}
func memSanitizeName(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
			if b.Len() >= 128 {
				break
			}
		}
	}
	return firstNonBlankText(b.String(), "unavailable")
}
func memSumMaps(members []map[string]any, field string) (int64, any, bool) {
	var known int64
	complete := true
	for _, m := range members {
		if r := asMap(m[field]); r == nil || r["value"] == nil {
			complete = false
		} else {
			known += asInt64Default(r["value"], 0)
		}
	}
	return known, pick[any](complete, known, nil), complete
}
func memBuildReport(snap *memSnapshot, protectPIDs []int, isWin bool, uid, deadlineSec, maxProcs int) (map[string]any, bool, []string, error) {
	rows := make(map[int]*memRawRow, len(snap.Rows))
	for i := range snap.Rows {
		cp := snap.Rows[i]
		rows[cp.PID] = &cp
	}
	sortedPIDs := slices.Sorted(maps.Keys(rows))
	if isWin {
		for _, pid := range sortedPIDs {
			row := rows[pid]
			if p := rows[row.ParentPID]; p != nil && row.ParentStartIdentity != nil && p.StartIdentity != nil && *row.ParentStartIdentity != *p.StartIdentity {
				row.ParentStartIdentity, row.ParentIdentityMissingReason = nil, strPtr("parent_identity_changed")
			}
		}
	}
	protected := map[int]string{}
	for _, cpid := range []int{snap.CallerPID, snap.CollectorPID} {
		if cpid > 0 && (cpid == snap.CallerPID || isWin) {
			for pid := range memAncestors(cpid, rows, isWin) {
				protected[pid] = "collector_or_caller_ancestor"
			}
		}
	}
	pSorted := slices.Clone(protectPIDs)
	slices.Sort(pSorted)
	reqs, allReqVerified := make([]any, 0, len(pSorted)), true
	for _, pid := range slices.Compact(pSorted) {
		if row := rows[pid]; row != nil && row.StartIdentity != nil && (isWin || row.MissingReason == nil) {
			protected[pid], reqs = "declared_protection", append(reqs, map[string]any{"pid": int64(pid), "start_identity": *row.StartIdentity, "status": "verified", "reason": nil})
		} else {
			allReqVerified, reqs = false, append(reqs, map[string]any{"pid": int64(pid), "start_identity": nil, "status": "unavailable", "reason": "protection_identity_unavailable"})
		}
	}
	for _, pid := range sortedPIDs {
		r := pick(isWin, memWinProtectedReason(rows[pid], snap), memMacOSProtectedReason(rows[pid], uid))
		if r != "" && (protected[pid] == "" || (isWin && protected[pid] == "collector_or_caller_ancestor" && r != "system_process")) {
			protected[pid] = r
		}
	}
	excluded, srcProt := stringSet("", "collector_or_caller_ancestor", "system_process", "other_account"), protected
	if isWin {
		delete(excluded, "other_account")
		srcProt = maps.Clone(protected)
	}
	for _, pid := range sortedPIDs {
		if protected[pid] == "" {
			for a := range memAncestors(pid, rows, isWin) {
				if a != pid && !excluded[srcProt[a]] {
					protected[pid] = "protected_descendant"
					break
				}
			}
		}
	}
	incomplete := snap.TruncationReason != nil || !allReqVerified
	assignments, macSources := map[int]*memBundleInfo{}, map[int]string{}
	if !isWin {
		nativeBundles := map[int]*memBundleInfo{}
		for _, pid := range sortedPIDs {
			if row := rows[pid]; row.MissingReason != nil && *row.MissingReason != "process_exited" && protected[pid] == "" && (row.UID == nil || *row.UID == uid) {
				incomplete = true
			}
			if b := rows[pid].Bundle; b != nil {
				assignments[pid], macSources[pid], nativeBundles[pid] = b, "verified_bundle", b
			}
		}
		for _, pid := range sortedPIDs {
			bundles := map[string]*memBundleInfo{}
			for p := range memAncestors(pid, rows, false) {
				if p != pid && nativeBundles[p] != nil {
					bundles[nativeBundles[p].Key] = nativeBundles[p]
				}
			}
			if own := assignments[pid]; len(bundles) > 1 || (own != nil && len(bundles) > 0 && bundles[own.Key] == nil) {
				delete(assignments, pid)
				delete(macSources, pid)
			} else if own == nil && len(bundles) == 1 && rows[pid].MissingReason == nil {
				for _, b := range bundles {
					assignments[pid], macSources[pid] = b, "verified_bundle_and_parent"
				}
			}
		}
	}
	procs, grouped, missing := make([]any, 0, len(sortedPIDs)), map[string][]map[string]any{}, 0
	for _, pid := range sortedPIDs {
		row := rows[pid]
		var gidAny any
		var oReason *string
		dname, idSrc, status, code := row.Name, memMacOSIdentitySource, "unknown", "application_or_dependency_unverified"
		pub := map[string]any{"pid": int64(pid), "start_identity": ptrVal(row.StartIdentity), "parent_pid": int64(row.ParentPID), "parent_start_identity": ptrVal(row.ParentStartIdentity), "parent_identity_missing_reason": ptrVal(row.ParentIdentityMissingReason), "rss": memReadingMap(row.RSS), "missing_reason": ptrVal(row.MissingReason)}
		if isWin {
			idSrc, code, oReason = memWindowsIdentitySource, "application_ownership_unverified", row.OwnershipMissingReason
			rel := "unknown"
			if row.Owner != nil && snap.CallerOwner != nil {
				rel = pick(*row.Owner == *snap.CallerOwner, "same_account", "other_account")
			} else if oReason == nil {
				oReason = strPtr("caller_ownership_unavailable")
			}
			pub["ownership"] = map[string]any{"relation": rel, "session_id": ptrVal(row.Session), "missing_reason": ptrVal(oReason)}
			if row.PrivateCommit != nil {
				pub["private_commit"] = memReadingMap(*row.PrivateCommit)
			}
			if row.Image != nil && rel != "unknown" && oReason == nil {
				gidAny = "exe-" + sha256Hex([]byte(fmt.Sprintf("%s:%s:%d", row.Image.Key, *row.Owner, int(asInt64Default(ptrVal(row.Session), 0)))))[:24]
			}
		} else if b := assignments[pid]; b != nil {
			gidAny, dname = "app-"+sha256Hex([]byte(b.Key))[:24], b.Name
		}
		switch {
		case protected[pid] != "":
			status, code = "protected", protected[pid]
		case row.MissingReason != nil:
			code = *row.MissingReason
		case isWin && oReason != nil:
			code = *oReason
		case row.ParentIdentityMissingReason != nil:
			code = *row.ParentIdentityMissingReason
		case !isWin && incomplete:
			code = "incomplete_protection_checks"
		case !isWin && gidAny != nil && row.UID != nil && *row.UID == uid:
			status, code = "review", "verified_application_requires_user_review"
		}
		if row.MissingReason != nil || row.ParentIdentityMissingReason != nil || (isWin && (oReason != nil || (row.PrivateCommit != nil && row.PrivateCommit.MissingReason != nil))) {
			missing++
		}
		pub["identity_source"], pub["display_name"], pub["group_id"], pub["decision"] = idSrc, memSanitizeName(dname), gidAny, map[string]any{"status": status, "reasons": []any{map[string]any{"code": code, "pid": int64(pid)}}}
		procs = append(procs, pub)
		if gid, ok := gidAny.(string); ok {
			grouped[gid] = append(grouped[gid], pub)
		}
	}
	toAny := func(xs []int) []any { return mapSlice(xs, func(v int) any { return int64(v) }) }
	groups := make([]any, 0, len(grouped))
	for gid, members := range grouped {
		mSet, mPIDs, hasProt, hasUnk := make(map[int]struct{}, len(members)), make([]int, 0, len(members)), false, false
		for _, m := range members {
			p, st := int(m["pid"].(int64)), asString(asMap(m["decision"])["status"])
			mSet[p], mPIDs, hasProt, hasUnk = struct{}{}, append(mPIDs, p), hasProt || st == "protected", hasUnk || st == "unknown"
		}
		slices.Sort(mPIDs)
		rootPIDs, gsrc := []int{}, pick(isWin, "verified_executable_owner_session", "verified_bundle")
		for _, m := range members {
			p, pp := int(m["pid"].(int64)), int(m["parent_pid"].(int64))
			_, inG := mSet[pp]
			rootPIDs = appendIf(rootPIDs, !inG || (isWin && !memParentVerified(rows[p], rows[pp], true)), p)
			gsrc = pick(!isWin && macSources[p] != "verified_bundle", "verified_bundle_and_parent", gsrc)
		}
		slices.Sort(rootPIDs)
		status, reasons := pick(hasProt, "protected", pick(hasUnk || isWin, "unknown", "review")), []any{}
		for _, m := range members {
			if dec := asMap(m["decision"]); asString(dec["status"]) == status {
				reasons = append(reasons, dec["reasons"].([]any)...)
			}
		}
		rssK, rssT, rssC := memSumMaps(members, "rss")
		gm := map[string]any{"group_id": gid, "display_name": members[0]["display_name"], "member_pids": toAny(mPIDs), "root_pids": toAny(rootPIDs), "grouping_source": gsrc, "decision": map[string]any{"status": status, "reasons": reasons}, "rss_known_bytes": rssK, "rss_total_bytes": rssT, "rss_complete": rssC}
		if isWin {
			gm["private_commit_known_bytes"], gm["private_commit_total_bytes"], gm["private_commit_complete"] = memSumMaps(members, "private_commit")
		}
		groups = append(groups, gm)
	}
	slices.SortFunc(groups, func(a, b any) int {
		ga, gb := a.(map[string]any), b.(map[string]any)
		return cmp.Or(cmp.Compare(gb["rss_known_bytes"].(int64), ga["rss_known_bytes"].(int64)), cmp.Compare(ga["group_id"].(string), gb["group_id"].(string)))
	})
	unobserved := snap.TotalPIDs - len(procs)
	complete := missing == 0 && unobserved == 0 && snap.TruncationReason == nil && allReqVerified && snap.MemoryTotal.Value != nil && snap.MemoryAvailable.Value != nil
	kind, plat, limits := "memory_check.v1", "Darwin", slices.Clone(memBaseLimitations)
	if isWin {
		kind, plat, limits = "memory_check.windows.v1", "Windows", append(limits, memWindowsLimitations...)
	}
	return map[string]any{"schema_version": evidence.SchemaVersion, "kind": kind, "platform": plat, "captured_at": nowISO(), "collection_ns": max(snap.CollectionNS, 0), "memory_total": memReadingMap(snap.MemoryTotal), "memory_available": memReadingMap(snap.MemoryAvailable), "coverage": map[string]any{"total_pids": int64(snap.TotalPIDs), "observed": int64(len(procs)), "missing": int64(missing), "unobserved": int64(unobserved), "complete": complete, "truncation_reason": ptrVal(snap.TruncationReason)}, "budget": map[string]any{"deadline_seconds": int64(deadlineSec), "max_processes": int64(maxProcs)}, "protected_requests": reqs, "processes": procs, "groups": groups, "limitations": limits}, complete, limits, nil
}
func memMacOSProtectedReason(row *memRawRow, uid int) string {
	if row.PID == 0 {
		return "system_process"
	}
	if row.UID != nil && *row.UID != uid {
		return "other_account"
	}
	if row.Executable != nil && *row.Executable != "" {
		exe := *row.Executable
		parts := strings.FieldsFunc(exe, func(r rune) bool { return r == '/' })
		norm := pick(strings.HasPrefix(exe, "/"), "/"+strings.Join(parts, "/"), strings.Join(parts, "/"))
		if slices.ContainsFunc(memMacOSSystemPrefixes, func(p string) bool { return strings.HasPrefix(norm, p) }) {
			return "system_process"
		}
		if slices.Contains(parts, ".lody") || (len(parts) > 0 && memProtectedBinaries[strings.ToLower(parts[len(parts)-1])]) {
			return "agent_or_service"
		}
	}
	return pick(row.Bundle != nil && memProtectedApps[strings.ToLower(row.Bundle.Name)], "agent_service_or_connection_application", "")
}
func memWinProtectedReason(row *memRawRow, snap *memSnapshot) string {
	if row.PID == 0 || row.PID == 4 {
		return "system_process"
	}
	if row.Session != nil && *row.Session == 0 {
		return "service_session"
	}
	if row.Owner != nil && snap.CallerOwner != nil {
		if *row.Owner != *snap.CallerOwner {
			return "other_account"
		}
		if (row.Session == nil) != (snap.CallerSession == nil) || (row.Session != nil && *row.Session != *snap.CallerSession) {
			return "other_session"
		}
	}
	exe := asString(ptrVal(row.Executable))
	parts := strings.FieldsFunc(strings.ReplaceAll(exe, "/", `\`), func(r rune) bool { return r == '\\' })
	base := ""
	if len(parts) > 0 && !strings.HasSuffix(parts[len(parts)-1], ":") {
		base = parts[len(parts)-1]
	}
	if memWindowsProtectedNames[strings.ToLower(row.Name)] || memWindowsProtectedNames[strings.ToLower(base)] || slices.ContainsFunc(parts, func(p string) bool { return memWindowsProtectedParts[strings.ToLower(p)] }) {
		return "agent_security_service_or_connection"
	}
	if snap.SystemRoot != nil && exe != "" && *snap.SystemRoot != "" {
		pn, rn := strings.ReplaceAll(exe, "/", `\`), strings.ReplaceAll(*snap.SystemRoot, "/", `\`)
		if rp := strings.FieldsFunc(rn, func(r rune) bool { return r == '\\' }); strings.HasPrefix(pn, `\\`) == strings.HasPrefix(rn, `\\`) && len(rp) > 0 && len(parts) >= len(rp) && slices.EqualFunc(parts[:len(rp)], rp, strings.EqualFold) {
			return "system_process"
		}
	}
	return ""
}
func ValidateMemoryCheckResult(doc map[string]any) error {
	if doc == nil {
		return &evidence.ContractError{Field: "memory_check", Reason: "expected object"}
	}
	for k := range doc {
		if !memRequiredFields[k] {
			return &evidence.ContractError{Field: k, Reason: "unexpected property"}
		}
	}
	for k := range memRequiredFields {
		if _, ok := doc[k]; !ok {
			return &evidence.ContractError{Field: k, Reason: "missing required property"}
		}
	}
	kind, plat := asString(doc["kind"]), asString(doc["platform"])
	isWin := kind == "memory_check.windows.v1"
	if (isWin && plat != "Windows") || (!isWin && (kind != "memory_check.v1" || plat != "Darwin")) {
		return &evidence.ContractError{Field: "kind", Reason: "invalid kind/platform combination"}
	}
	for _, field := range []string{"memory_total", "memory_available"} {
		if r := asMap(doc[field]); r == nil || asString(r["source"]) == "" || (r["value"] == nil) != (r["missing_reason"] != nil) {
			return &evidence.ContractError{Field: field, Reason: "invalid memory reading"}
		}
	}
	procs, seenPIDs := asMapSlice(doc["processes"]), map[int]bool{}
	for _, p := range procs {
		pid, ok := strictInt(p["pid"])
		dec := asMap(p["decision"])
		if !ok || pid < 0 || seenPIDs[int(pid)] || dec == nil || (isWin && asString(dec["status"]) == "review") {
			return &evidence.ContractError{Field: "processes", Reason: "invalid process entry"}
		}
		seenPIDs[int(pid)] = true
	}
	cov := asMap(doc["coverage"])
	obs, okO := strictInt(cov["observed"])
	tot, okT := strictInt(cov["total_pids"])
	unobs, okU := strictInt(cov["unobserved"])
	if cov == nil || !okO || !okT || !okU || int(obs) != len(procs) || unobs != tot-obs {
		return &evidence.ContractError{Field: "coverage", Reason: "inconsistent coverage counts"}
	}
	return nil
}
func structToMap(v any) (map[string]any, error) {
	var err error
	raw := tryGet(&err, func() ([]byte, error) { return json.Marshal(v) })
	parsed := tryGet(&err, func() (any, error) { return canonicaljson.ParseStrict(raw) })
	if err != nil {
		return nil, err
	}
	var norm func(any) any
	norm = func(x any) any {
		switch t := x.(type) {
		case json.Number:
			if n, ok := strictInt(t); ok {
				return n
			}
		case map[string]any:
			for k, val := range t {
				t[k] = norm(val)
			}
		case []any:
			for i, item := range t {
				t[i] = norm(item)
			}
		}
		return x
	}
	return asMap(norm(parsed)), nil
}
