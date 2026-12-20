package platforms

import (
	"slices"
	"sort"
	"strconv"
	"testing"

	"pgregory.net/rapid"
)

// Bug ID: INF-CORE-db2e82bd-01
// Property: macos_memory_check_preserves_child_on_parent_identity_loss
func TestPropMacOSMemoryCheckPreservesChildOnParentIdentityLoss(t *testing.T) {
	const uid = 501
	appBundle := map[string]any{"key": "/Applications/Demo.app:1:42", "name": "Demo", "path": "/Applications/Demo.app"}

	rapid.Check(t, func(rt *rapid.T) {
		nChildren := rapid.IntRange(1, 6).Draw(rt, "nChildren")
		rows := []map[string]any{
			memTestMacRow(10, 0, uid, int64(100), nil, "inferyard", "/usr/local/bin/inferyard", nil, 1000),
			memTestMacRow(20, 0, uid, int64(200), nil, "Demo", "/Applications/Demo.app/Contents/MacOS/Demo", appBundle, 5000),
		}

		type childExpect struct {
			pid         int
			start       int64
			rss         int64
			parentMiss  string
			hasOwnBund  bool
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

			var bund any
			if hasOwnBundle {
				bund = appBundle
			}
			var pstart any = int64(200)
			if missReason != "" {
				pstart = nil
				wantMissingCount++
			}
			row := memTestMacRow(pid, 20, uid, start, pstart, "child_"+strconv.Itoa(i), "/tmp/child", bund, rss)
			if missReason != "" {
				row["parent_identity_missing_reason"] = missReason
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

		snap := map[string]any{
			"caller_pid": 10, "collection_ns": int64(500), "total_pids": len(rows), "truncation_reason": nil,
			"memory_total":     memReading(int64(16<<30), memMacOSMemTotalSource, nil),
			"memory_available": memReading(int64(8<<30), memMacOSMemAvailSource, nil),
			"rows":             rows,
		}

		// 1. memProjectMacOS + memBuildMemoryReport preserves child start_identity and RSS,
		// marks decision != review, does not link child to parent edge, and passes ValidateMemoryCheckResult.
		rep, err := memBuildMemoryReport(snap, []int{10}, false, uid, 5, 4096)
		if err != nil {
			rt.Fatalf("memBuildMemoryReport failed: %v", err)
		}
		if err := ValidateMemoryCheckResult(rep); err != nil {
			rt.Fatalf("ValidateMemoryCheckResult failed: %v", err)
		}

		cov := rep["coverage"].(map[string]any)
		if missGot, _ := memStrictInt(cov["missing"]); int(missGot) != wantMissingCount {
			rt.Fatalf("coverage.missing=%d, want %d", missGot, wantMissingCount)
		}

		byPID := map[int]map[string]any{}
		for _, p := range memAsMapSlice(rep["processes"]) {
			pid, _ := memStrictInt(p["pid"])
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
			// Own start_identity and RSS must be preserved!
			if s, ok := memStrictInt(p["start_identity"]); !ok || s != ex.start {
				rt.Fatalf("pid %d start_identity=%v, want preserved %d", ex.pid, p["start_identity"], ex.start)
			}
			rssObj := p["rss"].(map[string]any)
			if r, ok := memStrictInt(rssObj["value"]); !ok || r != ex.rss {
				rt.Fatalf("pid %d rss=%v, want preserved %d", ex.pid, rssObj, ex.rss)
			}
			if p["missing_reason"] != nil {
				rt.Fatalf("pid %d missing_reason=%v, want nil when only parent identity failed", ex.pid, p["missing_reason"])
			}
			if p["parent_start_identity"] != nil {
				rt.Fatalf("pid %d retained parent_start_identity=%v despite %s", ex.pid, p["parent_start_identity"], ex.parentMiss)
			}
			dec := p["decision"].(map[string]any)
			if dec["status"] == "review" {
				rt.Fatalf("pid %d with %s wrongly got decision=review", ex.pid, ex.parentMiss)
			}
			if !ex.hasOwnBund && p["group_id"] != nil {
				rt.Fatalf("pid %d without own bundle inherited parent group %v despite %s", ex.pid, p["group_id"], ex.parentMiss)
			}
		}

		// 2. Contract validator rejects every parent-missing invariant violation.
		for _, ex := range expected {
			if ex.parentMiss == "" {
				continue
			}
			mutation := rapid.SampledFrom([]string{
				"coexist_parent_start", "nil_start", "coexist_missing_reason", "decision_review",
			}).Draw(rt, "mutation")
			p := byPID[ex.pid]
			switch mutation {
			case "coexist_parent_start":
				p["parent_start_identity"] = int64(200)
			case "nil_start":
				p["start_identity"] = nil
			case "coexist_missing_reason":
				p["missing_reason"] = "identity_changed"
			case "decision_review":
				p["decision"] = memDecision("review", "verified_application_requires_user_review", ex.pid)
			}
			if err := ValidateMemoryCheckResult(rep); err == nil {
				rt.Fatalf("ValidateMemoryCheckResult accepted illegal mutation %q on pid %d", mutation, ex.pid)
			}
			break
		}
	})
}

// Bug ID: INF-CORE-97871f52-01
// Property: windows_memory_check_parent_generation_and_root_pids_contract
func TestPropWindowsMemoryCheckParentGenerationAndRootPIDsContract(t *testing.T) {
	img := map[string]any{"key": `c:\apps\demo.exe:1:77`, "name": "demo.exe", "path": `C:\Apps\demo.exe`}

	rapid.Check(t, func(rt *rapid.T) {
		// 1. Pure memWindowsParentVerified contract over arbitrary start identities.
		rs := rapid.Int64Range(1, 1000).Draw(rt, "rs")
		ps := rapid.Int64Range(1, 1000).Draw(rt, "ps")
		rps := rapid.OneOf(rapid.Just(ps), rapid.Int64Range(1, 1000)).Draw(rt, "rps")
		hasRowStart := rapid.Bool().Draw(rt, "hasRowStart")
		hasParent := rapid.Bool().Draw(rt, "hasParent")
		hasPMiss := rapid.Bool().Draw(rt, "hasPMiss")

		testRow := map[string]any{
			"start_identity":                 nil,
			"parent_start_identity":          rps,
			"parent_identity_missing_reason": nil,
		}
		if hasRowStart {
			testRow["start_identity"] = rs
		}
		if hasPMiss {
			testRow["parent_identity_missing_reason"] = "parent_identity_changed"
		}
		var testParent map[string]any
		if hasParent {
			testParent = map[string]any{"start_identity": ps}
		}
		wantVerified := hasParent && hasRowStart && !hasPMiss && rps == ps && ps <= rs
		if got := memWindowsParentVerified(testRow, testParent); got != wantVerified {
			rt.Fatalf("memWindowsParentVerified(rs=%d ps=%d rps=%d hasR=%v hasP=%v pMiss=%v) = %v, want %v",
				rs, ps, rps, hasRowStart, hasParent, hasPMiss, got, wantVerified)
		}

		// Also verify memReconcileParent(..., checkAfterChild=true) rejects parent start > child start.
		reconcileRow := memTestWinRow(70, 60, int64(200), int64(150), "demo.exe", "010500", 1, `C:\Apps\demo.exe`, img, 4096, 2048)
		obsParentStart := rapid.Int64Range(100, 300).Draw(rt, "obsParentStart")
		memReconcileParent(reconcileRow, 60, func(int) (int64, error) { return obsParentStart, nil }, true)
		if obsParentStart != 150 || obsParentStart > 200 {
			if reconcileRow["parent_start_identity"] != nil || reconcileRow["parent_identity_missing_reason"] != "parent_identity_changed" {
				rt.Fatalf("memReconcileParent(obs=%d vs pstart=150 child=200) did not clear parent identity: %+v", obsParentStart, reconcileRow)
			}
		}

		// 2. memProjectWindows clears conflicting parent_start_identity, preserves child identity/RSS,
		// promotes unverified-parent group members to root_pids, and passes ValidateMemoryCheckResult.
		parentStart := rapid.Int64Range(100, 500).Draw(rt, "parentStart")
		nKids := rapid.IntRange(1, 5).Draw(rt, "nKids")
		rows := []map[string]any{
			memTestWinRow(50, 0, int64(50), nil, "inferyard.exe", "010500", 1, `C:\Tools\inferyard.exe`, nil, 2048, 1024),
			memTestWinRow(60, 0, parentStart, nil, "demo.exe", "010500", 1, `C:\Apps\demo.exe`, img, 8192, 4096),
		}

		wantRoots := []int{60}
		conflictedPIDs := map[int]int64{} // pid -> preserved child start
		verifiedChildPID := 0
		for i := 0; i < nKids; i++ {
			pid := 61 + i
			childStart := parentStart + int64(10+i*10)
			caseKind := rapid.SampledFrom([]string{"verified", "reused_mismatch", "missing_parent"}).Draw(rt, "kid_"+strconv.Itoa(i))
			rss := rapid.Int64Range(1024, 1<<20).Draw(rt, "krss_"+strconv.Itoa(i))
			priv := rapid.Int64Range(512, 1<<20).Draw(rt, "kpriv_"+strconv.Itoa(i))

			switch caseKind {
			case "verified":
				rows = append(rows, memTestWinRow(pid, 60, childStart, parentStart, "demo.exe", "010500", 1, `C:\Apps\demo.exe`, img, rss, priv))
				verifiedChildPID = pid
			case "reused_mismatch":
				// Child observed an older parent generation (< childStart, != current parentStart).
				staleParentStart := parentStart - rapid.Int64Range(1, 50).Draw(rt, "staleDelta_"+strconv.Itoa(i))
				rows = append(rows, memTestWinRow(pid, 60, childStart, staleParentStart, "demo.exe", "010500", 1, `C:\Apps\demo.exe`, img, rss, priv))
				wantRoots = append(wantRoots, pid)
				conflictedPIDs[pid] = childStart
			case "missing_parent":
				r := memTestWinRow(pid, 60, childStart, nil, "demo.exe", "010500", 1, `C:\Apps\demo.exe`, img, rss, priv)
				r["parent_identity_missing_reason"] = "parent_identity_unavailable"
				rows = append(rows, r)
				wantRoots = append(wantRoots, pid)
			}
		}
		sort.Ints(wantRoots)

		snap := map[string]any{
			"caller_pid": 50, "collector_pid": 50, "caller_owner": "010500", "caller_session": 1,
			"system_root": `C:\Windows`, "collection_ns": int64(500), "total_pids": len(rows), "truncation_reason": nil,
			"memory_total":     memReading(int64(32<<30), memWindowsMemTotalSource, nil),
			"memory_available": memReading(int64(16<<30), memWindowsMemAvailSource, nil),
			"rows":             rows,
		}

		rep, err := memBuildMemoryReport(snap, []int{50}, true, 0, 5, 4096)
		if err != nil {
			rt.Fatalf("memBuildMemoryReport(windows) failed: %v", err)
		}
		if err := ValidateMemoryCheckResult(rep); err != nil {
			rt.Fatalf("ValidateMemoryCheckResult(windows) failed: %v", err)
		}

		groups := memAsMapSlice(rep["groups"])
		if len(groups) != 1 {
			rt.Fatalf("expected 1 demo.exe group, got %d", len(groups))
		}
		gotRoots, _ := memStrictNatSlice(groups[0]["root_pids"])
		if !slices.Equal(gotRoots, wantRoots) {
			rt.Fatalf("group root_pids=%v, want %v", gotRoots, wantRoots)
		}

		byPID := map[int]map[string]any{}
		for _, p := range memAsMapSlice(rep["processes"]) {
			pid, _ := memStrictInt(p["pid"])
			byPID[int(pid)] = p
		}
		for pid, wantStart := range conflictedPIDs {
			p := byPID[pid]
			if p["parent_start_identity"] != nil || p["parent_identity_missing_reason"] != "parent_identity_changed" {
				rt.Fatalf("conflicted pid %d did not clear parent_start_identity: %+v", pid, p)
			}
			if s, ok := memStrictInt(p["start_identity"]); !ok || s != wantStart {
				rt.Fatalf("conflicted pid %d lost own start_identity: got %v, want %d", pid, p["start_identity"], wantStart)
			}
		}

		// 3. Contract validator rejects mutated Windows docs violating parent generation or root_pids.
		mutKind := rapid.SampledFrom([]string{
			"parent_after_child", "conflict_live_parent", "missing_parent_reason", "stale_roots",
		}).Draw(rt, "winMutation")
		switch mutKind {
		case "parent_after_child":
			if verifiedChildPID > 0 {
				p := byPID[verifiedChildPID]
				cs, _ := memStrictInt(p["start_identity"])
				p["parent_start_identity"] = cs + 100
				if err := ValidateMemoryCheckResult(rep); err == nil {
					rt.Fatalf("ValidateMemoryCheckResult accepted parent_start_identity > start_identity")
				}
			}
		case "conflict_live_parent":
			if verifiedChildPID > 0 {
				p := byPID[verifiedChildPID]
				p["parent_start_identity"] = parentStart - 1
				if err := ValidateMemoryCheckResult(rep); err == nil {
					rt.Fatalf("ValidateMemoryCheckResult accepted conflicting live parent_start_identity")
				}
			}
		case "missing_parent_reason":
			if len(conflictedPIDs) > 0 {
				for pid := range conflictedPIDs {
					byPID[pid]["parent_identity_missing_reason"] = nil
					break
				}
				if err := ValidateMemoryCheckResult(rep); err == nil {
					rt.Fatalf("ValidateMemoryCheckResult accepted nil parent_start_identity without parent_identity_missing_reason")
				}
			}
		case "stale_roots":
			if len(wantRoots) > 1 {
				groups[0]["root_pids"] = []int{60}
				if err := ValidateMemoryCheckResult(rep); err == nil {
					rt.Fatalf("ValidateMemoryCheckResult accepted stale root_pids missing unverified child")
				}
			}
		}
	})
}
