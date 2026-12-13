package platforms

import "testing"

func memTestMacRow(pid, ppid, uid int, start, pstart any, name, exe string, bundle any, rss int64) map[string]any {
	return map[string]any{
		"pid": pid, "start_identity": start, "parent_pid": ppid,
		"parent_start_identity": pstart, "parent_identity_missing_reason": nil,
		"name": name, "uid": uid, "executable": exe, "bundle": bundle,
		"rss": memReading(rss, memMacOSRSSSource, nil), "missing_reason": nil,
	}
}

func memTestWinRow(pid, ppid int, start, pstart any, name string, owner, sess any, exe string, img any, rss, priv int64) map[string]any {
	var ownerMiss any
	if owner == nil {
		ownerMiss = "ownership_or_session_unavailable"
	}
	return map[string]any{
		"pid": pid, "start_identity": start, "parent_pid": ppid,
		"parent_start_identity": pstart, "parent_identity_missing_reason": nil,
		"name": name, "owner": owner, "session": sess, "ownership_missing_reason": ownerMiss,
		"executable": exe, "image": img,
		"rss":            memReading(rss, memWindowsRSSSource, nil),
		"private_commit": memReading(priv, memWindowsPrivateSource, nil),
		"missing_reason": nil,
	}
}

func TestMemoryCheckMacOSDecisionsAndRaces(t *testing.T) {
	appBundle := map[string]any{"key": "/Applications/Foo.app:1:42", "name": "Foo", "path": "/Applications/Foo.app"}
	protBundle := map[string]any{"key": "/Applications/Cursor.app:1:99", "name": "Cursor", "path": "/Applications/Cursor.app"}
	snap := map[string]any{
		"caller_pid": 10, "collection_ns": int64(12345), "total_pids": 6, "truncation_reason": nil,
		"memory_total":     memReading(int64(16<<30), memMacOSMemTotalSource, nil),
		"memory_available": memReading(int64(8<<30), memMacOSMemAvailSource, nil),
		"rows": []map[string]any{
			memTestMacRow(10, 0, 501, int64(100), nil, "inferyard", "/usr/local/bin/inferyard", nil, 1000),
			memTestMacRow(20, 0, 501, int64(200), nil, "Foo", "/Applications/Foo.app/Contents/MacOS/Foo", appBundle, 5000),
			memTestMacRow(21, 20, 501, int64(210), int64(200), "foo-helper", "/tmp/foo-helper", nil, 3000),
			memTestMacRow(30, 0, 501, int64(300), nil, "Cursor", "/Applications/Cursor.app/Contents/MacOS/Cursor", protBundle, 4000),
			memTestMacRow(31, 30, 501, int64(310), int64(300), "cursor-child", "/tmp/node", nil, 2000),
			memTestMacRow(40, 0, 0, int64(400), nil, "daemon", "/usr/libexec/daemon", nil, 500),
		},
	}
	rep, err := memBuildMemoryReport(snap, []int{10}, false, 501, 5, 4096)
	if err != nil {
		t.Fatalf("memBuildMemoryReport failed: %v", err)
	}
	cov, _ := rep["coverage"].(map[string]any)
	if cov["complete"] != true {
		t.Fatalf("expected complete=true, got %+v", cov)
	}
	byPID := map[int]map[string]any{}
	for _, p := range memAsMapSlice(rep["processes"]) {
		pid, _ := memStrictInt(p["pid"])
		byPID[int(pid)] = p
	}
	if byPID[21]["decision"].(map[string]any)["status"] != "review" {
		t.Fatalf("expected inherited bundle child 21 review, got %+v", byPID[21])
	}
	if byPID[31]["decision"].(map[string]any)["status"] != "protected" {
		t.Fatalf("expected protected descendant 31 protected, got %+v", byPID[31])
	}
	if byPID[40]["decision"].(map[string]any)["status"] != "protected" {
		t.Fatalf("expected uid 0 process 40 protected, got %+v", byPID[40])
	}

	// Process limit truncation & identity_changed race force incomplete + unknown.
	snap["total_pids"] = 8
	snap["truncation_reason"] = "process_limit"
	rows := snap["rows"].([]map[string]any)
	rows[1]["missing_reason"] = "identity_changed"
	rows[1]["start_identity"] = nil
	rows[1]["bundle"] = nil
	rows[1]["rss"] = memReading(nil, memMacOSRSSSource, "identity_changed")

	rep2, err := memBuildMemoryReport(snap, []int{999}, false, 501, 5, 4096)
	if err != nil {
		t.Fatalf("truncated/race report failed validation: %v", err)
	}
	cov2 := rep2["coverage"].(map[string]any)
	if cov2["complete"] != false || cov2["unobserved"] != 2 || cov2["missing"] != 1 {
		t.Fatalf("unexpected truncated coverage: %+v", cov2)
	}
	for _, p := range memAsMapSlice(rep2["processes"]) {
		if pid, _ := memStrictInt(p["pid"]); pid == 20 {
			if p["decision"].(map[string]any)["status"] != "unknown" {
				t.Fatalf("expected identity_changed pid 20 unknown, got %+v", p["decision"])
			}
		}
	}
}

func TestMemoryCheckWindowsAndContractNegatives(t *testing.T) {
	img := map[string]any{"key": `c:\apps\demo.exe:1:77`, "name": "demo.exe", "path": `C:\Apps\demo.exe`}
	sysRow := memTestWinRow(4, 0, nil, nil, "System", nil, nil, "", nil, 0, 0)
	sysRow["missing_reason"] = "system_identity_unavailable"
	sysRow["rss"] = memReading(nil, memWindowsRSSSource, "system_identity_unavailable")
	sysRow["private_commit"] = memReading(nil, memWindowsPrivateSource, "system_identity_unavailable")

	snap := map[string]any{
		"caller_pid": 50, "collector_pid": 51, "caller_owner": "010500", "caller_session": 1,
		"system_root": `C:\Windows`, "collection_ns": int64(500), "total_pids": 4, "truncation_reason": nil,
		"memory_total":     memReading(int64(32<<30), memWindowsMemTotalSource, nil),
		"memory_available": memReading(int64(16<<30), memWindowsMemAvailSource, nil),
		"rows": []map[string]any{
			sysRow,
			memTestWinRow(50, 0, int64(100), nil, "inferyard.exe", "010500", 1, `C:\Tools\inferyard.exe`, nil, 2048, 1024),
			memTestWinRow(60, 0, int64(200), nil, "demo.exe", "010500", 1, `C:\Apps\demo.exe`, img, 4096, 2048),
			memTestWinRow(61, 60, int64(210), int64(999), "demo.exe", "010500", 1, `C:\Apps\demo.exe`, img, 1024, 512),
		},
	}
	rep, err := memBuildMemoryReport(snap, []int{50}, true, 0, 5, 4096)
	if err != nil {
		t.Fatalf("windows report failed validation: %v", err)
	}
	groups := memAsMapSlice(rep["groups"])
	if len(groups) != 1 || groups[0]["decision"].(map[string]any)["status"] != "unknown" {
		t.Fatalf("windows group must stay unknown (never review), got %+v", groups)
	}
	roots, _ := memStrictNatSlice(groups[0]["root_pids"])
	if len(roots) != 2 {
		t.Fatalf("expected both 60 and 61 as roots after parent_identity_changed, got %v", roots)
	}

	// Negative: Windows process claiming "review" must fail validation.
	procs := memAsMapSlice(rep["processes"])
	procs[2]["decision"] = memDecision("review", "bad", 60)
	if err := ValidateMemoryCheckResult(rep); err == nil {
		t.Fatalf("expected ValidateMemoryCheckResult to reject Windows review status")
	}

	// Negative: extra top-level property rejected.
	procs[2]["decision"] = memDecision("unknown", "application_ownership_unverified", 60)
	rep["unexpected"] = true
	if err := ValidateMemoryCheckResult(rep); err == nil {
		t.Fatalf("expected ValidateMemoryCheckResult to reject unexpected property")
	}
}
