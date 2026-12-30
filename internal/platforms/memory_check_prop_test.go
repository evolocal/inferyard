package platforms

import (
	"slices"
	"sort"
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

func propMemMacRow(pid, ppid, uid int, start, pstart *int64, name, exe string, bundle *memBundleInfo, rss int64) memRawRow {
	return memRawRow{
		PID:                 pid,
		ParentPID:           ppid,
		UID:                 intPtr(uid),
		StartIdentity:       start,
		ParentStartIdentity: pstart,
		Name:                name,
		Executable:          strPtr(exe),
		Bundle:              bundle,
		RSS:                 memReadingVal(rss, memMacOSRSSSource),
	}
}

func propMemWinRow(pid, ppid int, start, pstart *int64, name, owner string, session int, exe string, img *memBundleInfo, rss, priv int64) memRawRow {
	return memRawRow{
		PID:                 pid,
		ParentPID:           ppid,
		StartIdentity:       start,
		ParentStartIdentity: pstart,
		Name:                name,
		Owner:               strPtr(owner),
		Session:             intPtr(session),
		Executable:          strPtr(exe),
		Image:               img,
		RSS:                 memReadingVal(rss, memWindowsRSSSource),
		PrivateCommit:       memReadingPtr(memReadingVal(priv, memWindowsPrivateSource)),
	}
}

func propMemStrictNatSlice(v any) ([]int, bool) {
	items, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]int, 0, len(items))
	for _, it := range items {
		n, okInt := strictInt(it)
		if !okInt || n < 0 {
			return nil, false
		}
		out = append(out, int(n))
	}
	return out, true
}

func TestPropMacOSMemoryCheckPreservesChildOnParentIdentityLoss(t *testing.T) {
	const uid = 501
	appBundle := &memBundleInfo{Key: "/Applications/Demo.app:1:42", Name: "Demo", Path: "/Applications/Demo.app"}

	rapid.Check(t, func(rt *rapid.T) {
		nChildren := rapid.IntRange(1, 6).Draw(rt, "nChildren")
		rows := []memRawRow{
			propMemMacRow(10, 0, uid, int64Ptr(100), nil, "inferyard", "/usr/local/bin/inferyard", nil, 1000),
			propMemMacRow(20, 0, uid, int64Ptr(200), nil, "Demo", "/Applications/Demo.app/Contents/MacOS/Demo", appBundle, 5000),
		}

		type childExpect struct {
			pid        int
			start      int64
			rss        int64
			parentMiss string
			hasOwnBund bool
		}
		expected := make([]childExpect, 0, nChildren)
		wantMissingCount := 0

		for i := 0; i < nChildren; i++ {
			pid := 100 + i
			start := int64(300 + i*10)
			rss := rapid.Int64Range(1024, 1<<24).Draw(rt, "rss_"+strconv.Itoa(i))
			missReason := rapid.SampledFrom([]string{
				"", "parent_identity_unavailable", "parent_identity_changed",
			}).Draw(rt, "parentMiss_"+strconv.Itoa(i))
			hasOwnBundle := rapid.Bool().Draw(rt, "ownBundle_"+strconv.Itoa(i))

			var bund *memBundleInfo
			if hasOwnBundle {
				bund = appBundle
			}
			var pstart *int64 = int64Ptr(200)
			if missReason != "" {
				pstart = nil
				wantMissingCount++
			}
			row := propMemMacRow(pid, 20, uid, int64Ptr(start), pstart, "child_"+strconv.Itoa(i), "/tmp/child", bund, rss)
			if missReason != "" {
				row.ParentIdentityMissingReason = strPtr(missReason)
			}
			rows = append(rows, row)
			expected = append(expected, childExpect{
				pid:        pid,
				start:      start,
				rss:        rss,
				parentMiss: missReason,
				hasOwnBund: hasOwnBundle,
			})
		}

		snap := &memSnapshot{
			CallerPID:       10,
			CollectionNS:    500,
			TotalPIDs:       len(rows),
			MemoryTotal:     memReadingVal(16<<30, memMacOSMemTotalSource),
			MemoryAvailable: memReadingVal(8<<30, memMacOSMemAvailSource),
			Rows:            rows,
		}

		rep, complete, _, err := memBuildReport(snap, []int{10}, false, uid, 5, 4096)
		if err != nil {
			rt.Fatalf("memBuildReport failed: %v", err)
		}
		if err := ValidateMemoryCheckResult(rep); err != nil {
			rt.Fatalf("ValidateMemoryCheckResult failed: %v", err)
		}
		if complete != (wantMissingCount == 0) {
			rt.Fatalf("complete=%v, want %v (wantMissingCount=%d)", complete, wantMissingCount == 0, wantMissingCount)
		}

		cov := asMap(rep["coverage"])
		if missGot, _ := strictInt(cov["missing"]); int(missGot) != wantMissingCount {
			rt.Fatalf("coverage.missing=%d, want %d", missGot, wantMissingCount)
		}

		byPID := map[int]map[string]any{}
		for _, p := range asMapSlice(rep["processes"]) {
			pid, _ := strictInt(p["pid"])
			byPID[int(pid)] = p
		}
		for _, ex := range expected {
			p := byPID[ex.pid]
			if p == nil {
				rt.Fatalf("missing child pid %d", ex.pid)
			}
			if ex.parentMiss == "" {
				continue
			}
			if s, ok := strictInt(p["start_identity"]); !ok || s != ex.start {
				rt.Fatalf("pid %d start_identity=%v, want preserved %d", ex.pid, p["start_identity"], ex.start)
			}
			rssObj := asMap(p["rss"])
			if r, ok := strictInt(rssObj["value"]); !ok || r != ex.rss {
				rt.Fatalf("pid %d rss=%v, want preserved %d", ex.pid, rssObj, ex.rss)
			}
			if p["missing_reason"] != nil {
				rt.Fatalf("pid %d missing_reason=%v, want nil when only parent identity failed", ex.pid, p["missing_reason"])
			}
			if p["parent_start_identity"] != nil {
				rt.Fatalf("pid %d retained parent_start_identity=%v despite %s", ex.pid, p["parent_start_identity"], ex.parentMiss)
			}
			if p["parent_identity_missing_reason"] != ex.parentMiss {
				rt.Fatalf("pid %d parent_identity_missing_reason=%v, want %q", ex.pid, p["parent_identity_missing_reason"], ex.parentMiss)
			}
			dec := asMap(p["decision"])
			if dec["status"] == "review" {
				rt.Fatalf("pid %d with %s wrongly got decision=review", ex.pid, ex.parentMiss)
			}
			if !ex.hasOwnBund && p["group_id"] != nil {
				rt.Fatalf("pid %d without own bundle inherited parent group %v despite %s", ex.pid, p["group_id"], ex.parentMiss)
			}
		}

		mutation := rapid.SampledFrom([]string{
			"unexpected_key", "missing_key", "duplicate_pid", "coverage_mismatch", "broken_mem_reading",
		}).Draw(rt, "mutation")
		switch mutation {
		case "unexpected_key":
			rep["extra"] = true
		case "missing_key":
			delete(rep, "limitations")
		case "duplicate_pid":
			procs := rep["processes"].([]any)
			rep["processes"] = append(procs, procs[0])
		case "coverage_mismatch":
			cov["observed"] = int64(len(rows) + 1)
		case "broken_mem_reading":
			asMap(rep["memory_total"])["missing_reason"] = "bogus"
		}
		if err := ValidateMemoryCheckResult(rep); err == nil {
			rt.Fatalf("ValidateMemoryCheckResult accepted illegal mutation %q", mutation)
		}
	})
}

func TestPropWindowsMemoryCheckParentGenerationAndRootPIDsContract(t *testing.T) {
	img := &memBundleInfo{Key: `c:\apps\demo.exe:1:77`, Name: "demo.exe", Path: `C:\Apps\demo.exe`}

	rapid.Check(t, func(rt *rapid.T) {
		rs := rapid.Int64Range(1, 1000).Draw(rt, "rs")
		ps := rapid.Int64Range(1, 1000).Draw(rt, "ps")
		rps := rapid.OneOf(rapid.Just(ps), rapid.Int64Range(1, 1000)).Draw(rt, "rps")
		hasRowStart := rapid.Bool().Draw(rt, "hasRowStart")
		hasParent := rapid.Bool().Draw(rt, "hasParent")
		hasPMiss := rapid.Bool().Draw(rt, "hasPMiss")

		testRow := &memRawRow{ParentStartIdentity: int64Ptr(rps)}
		if hasRowStart {
			testRow.StartIdentity = int64Ptr(rs)
		}
		if hasPMiss {
			testRow.ParentIdentityMissingReason = strPtr("parent_identity_changed")
		}
		var testParent *memRawRow
		if hasParent {
			testParent = &memRawRow{StartIdentity: int64Ptr(ps)}
		}
		wantVerified := hasParent && hasRowStart && !hasPMiss && rps == ps && ps <= rs
		if got := memParentVerified(testRow, testParent, true); got != wantVerified {
			rt.Fatalf("memParentVerified(rs=%d ps=%d rps=%d hasR=%v hasP=%v pMiss=%v) = %v, want %v",
				rs, ps, rps, hasRowStart, hasParent, hasPMiss, got, wantVerified)
		}

		reconcileRow := propMemWinRow(70, 60, int64Ptr(200), int64Ptr(150), "demo.exe", "010500", 1, `C:\Apps\demo.exe`, img, 4096, 2048)
		obsParentStart := rapid.Int64Range(100, 300).Draw(rt, "obsParentStart")
		memReconcileParent(&reconcileRow, 60, func(int) (int64, error) { return obsParentStart, nil }, true)
		if obsParentStart != 150 || obsParentStart > 200 {
			if reconcileRow.ParentStartIdentity != nil || reconcileRow.ParentIdentityMissingReason == nil || *reconcileRow.ParentIdentityMissingReason != "parent_identity_changed" {
				rt.Fatalf("memReconcileParent(obs=%d vs pstart=150 child=200) did not clear parent identity: %+v", obsParentStart, reconcileRow)
			}
		}

		parentStart := rapid.Int64Range(100, 500).Draw(rt, "parentStart")
		nKids := rapid.IntRange(1, 5).Draw(rt, "nKids")
		rows := []memRawRow{
			propMemWinRow(50, 0, int64Ptr(50), nil, "inferyard.exe", "010500", 1, `C:\Tools\inferyard.exe`, nil, 2048, 1024),
			propMemWinRow(60, 0, int64Ptr(parentStart), nil, "demo.exe", "010500", 1, `C:\Apps\demo.exe`, img, 8192, 4096),
		}

		wantRoots := []int{60}
		conflictedPIDs := map[int]int64{}
		for i := 0; i < nKids; i++ {
			pid := 61 + i
			childStart := parentStart + int64(10+i*10)
			caseKind := rapid.SampledFrom([]string{"verified", "reused_mismatch", "missing_parent"}).Draw(rt, "kid_"+strconv.Itoa(i))
			rss := rapid.Int64Range(1024, 1<<20).Draw(rt, "krss_"+strconv.Itoa(i))
			priv := rapid.Int64Range(512, 1<<20).Draw(rt, "kpriv_"+strconv.Itoa(i))

			switch caseKind {
			case "verified":
				rows = append(rows, propMemWinRow(pid, 60, int64Ptr(childStart), int64Ptr(parentStart), "demo.exe", "010500", 1, `C:\Apps\demo.exe`, img, rss, priv))
			case "reused_mismatch":
				staleParentStart := parentStart - rapid.Int64Range(1, 50).Draw(rt, "staleDelta_"+strconv.Itoa(i))
				rows = append(rows, propMemWinRow(pid, 60, int64Ptr(childStart), int64Ptr(staleParentStart), "demo.exe", "010500", 1, `C:\Apps\demo.exe`, img, rss, priv))
				wantRoots = append(wantRoots, pid)
				conflictedPIDs[pid] = childStart
			case "missing_parent":
				r := propMemWinRow(pid, 60, int64Ptr(childStart), nil, "demo.exe", "010500", 1, `C:\Apps\demo.exe`, img, rss, priv)
				r.ParentIdentityMissingReason = strPtr("parent_identity_unavailable")
				rows = append(rows, r)
				wantRoots = append(wantRoots, pid)
			}
		}
		sort.Ints(wantRoots)

		snap := &memSnapshot{
			CallerPID:       50,
			CollectorPID:    50,
			CallerOwner:     strPtr("010500"),
			CallerSession:   intPtr(1),
			SystemRoot:      strPtr(`C:\Windows`),
			CollectionNS:    500,
			TotalPIDs:       len(rows),
			MemoryTotal:     memReadingVal(32<<30, memWindowsMemTotalSource),
			MemoryAvailable: memReadingVal(16<<30, memWindowsMemAvailSource),
			Rows:            rows,
		}

		rep, _, _, err := memBuildReport(snap, []int{50}, true, 0, 5, 4096)
		if err != nil {
			rt.Fatalf("memBuildReport(windows) failed: %v", err)
		}
		if err := ValidateMemoryCheckResult(rep); err != nil {
			rt.Fatalf("ValidateMemoryCheckResult(windows) failed: %v", err)
		}

		groups := asMapSlice(rep["groups"])
		if len(groups) != 1 {
			rt.Fatalf("expected 1 demo.exe group, got %d", len(groups))
		}
		gotRoots, okRoots := propMemStrictNatSlice(groups[0]["root_pids"])
		if !okRoots || !slices.Equal(gotRoots, wantRoots) {
			rt.Fatalf("group root_pids=%v (ok=%v), want %v", gotRoots, okRoots, wantRoots)
		}

		byPID := map[int]map[string]any{}
		for _, p := range asMapSlice(rep["processes"]) {
			pid, _ := strictInt(p["pid"])
			byPID[int(pid)] = p
			if dec := asMap(p["decision"]); dec["status"] == "review" {
				rt.Fatalf("windows pid %d wrongly received review decision", pid)
			}
		}
		for pid, wantStart := range conflictedPIDs {
			p := byPID[pid]
			if p["parent_start_identity"] != nil || p["parent_identity_missing_reason"] != "parent_identity_changed" {
				rt.Fatalf("conflicted pid %d did not clear parent_start_identity: %+v", pid, p)
			}
			if s, ok := strictInt(p["start_identity"]); !ok || s != wantStart {
				rt.Fatalf("conflicted pid %d lost own start_identity: got %v, want %d", pid, p["start_identity"], wantStart)
			}
		}

		mutKind := rapid.SampledFrom([]string{
			"windows_review", "unexpected_key", "duplicate_pid", "coverage_mismatch",
		}).Draw(rt, "winMutation")
		switch mutKind {
		case "windows_review":
			byPID[60]["decision"] = map[string]any{"status": "review", "reasons": []any{}}
		case "unexpected_key":
			rep["extra"] = 1
		case "duplicate_pid":
			procs := rep["processes"].([]any)
			rep["processes"] = append(procs, procs[0])
		case "coverage_mismatch":
			asMap(rep["coverage"])["unobserved"] = int64(99)
		}
		if err := ValidateMemoryCheckResult(rep); err == nil {
			rt.Fatalf("ValidateMemoryCheckResult accepted illegal Windows mutation %q", mutKind)
		}
	})
}
