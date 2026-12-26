package platforms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func TestMemoryCheckRealAndWorkerJSONL(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("real macOS memory-check test only runs on darwin")
	}
	outDir := filepath.Join(t.TempDir(), "mem-out")
	exec, err := RunMemoryCheck(context.Background(), MemoryCheckOptions{ProtectPIDs: []int{os.Getpid()}, OutDir: outDir, Deadline: 5 * time.Second})
	if err != nil || (exec.ExitCode != 0 && exec.ExitCode != 3) || ValidateMemoryCheckResult(exec.Details) != nil {
		t.Fatalf("RunMemoryCheck failed: exec=%+v err=%v", exec, err)
	}
	if reqs := asMapSlice(exec.Details["protected_requests"]); len(reqs) != 1 || reqs[0]["status"] != "verified" {
		t.Fatalf("expected self PID verified, got %+v", reqs)
	}
	raw, err := os.ReadFile(filepath.Join(outDir, "memory-check.json"))
	if parsed, pErr := canonicaljson.ParseStrict(raw); err != nil || pErr != nil || ValidateMemoryCheckResult(parsed.(map[string]any)) != nil {
		t.Fatalf("on-disk memory-check.json invalid: err=%v pErr=%v", err, pErr)
	}
	if dup, err := RunMemoryCheck(context.Background(), MemoryCheckOptions{OutDir: outDir}); err != nil || dup.ExitCode != 4 {
		t.Fatalf("existing dir should exit 4, got %+v err=%v", dup, err)
	}
	var ce *evidence.ContractError
	if _, err := RunMemoryCheck(context.Background(), MemoryCheckOptions{ProtectPIDs: []int{0}}); !errors.As(err, &ce) || ce.Field != "protect_pids" {
		t.Fatalf("expected ContractError(protect_pids), got %v", err)
	}
	var buf bytes.Buffer
	if code := RunSampleMemoryWorker(&buf, 4); code != 0 {
		t.Fatalf("RunSampleMemoryWorker exit=%d", code)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	var first, last []any
	if len(lines) < 2 || json.Unmarshal([]byte(lines[0]), &first) != nil || first[0] != "host" || json.Unmarshal([]byte(lines[len(lines)-1]), &last) != nil || last[0] != "done" {
		t.Fatalf("unexpected worker JSONL: %q", buf.String())
	}
}

func TestMemoryCheckMacOSAndWindowsProjections(t *testing.T) {
	appBundle := &memBundleInfo{Key: "/Applications/Foo.app:1:42", Name: "Foo", Path: "/Applications/Foo.app"}
	protBundle := &memBundleInfo{Key: "/Applications/Cursor.app:1:99", Name: "Cursor", Path: "/Applications/Cursor.app"}
	snap := &memSnapshot{
		CallerPID: 10, CollectionNS: 12345, TotalPIDs: 6,
		MemoryTotal: memReadingVal(16<<30, memMacOSMemTotalSource), MemoryAvailable: memReadingVal(8<<30, memMacOSMemAvailSource),
		Rows: []memRawRow{
			{PID: 10, ParentPID: 0, UID: intPtr(501), StartIdentity: int64Ptr(100), Name: "inferyard", Executable: strPtr("/usr/local/bin/inferyard"), RSS: memReadingVal(1000, memMacOSRSSSource)},
			{PID: 20, ParentPID: 0, UID: intPtr(501), StartIdentity: int64Ptr(200), Name: "Foo", Executable: strPtr("/Applications/Foo.app/Contents/MacOS/Foo"), Bundle: appBundle, RSS: memReadingVal(5000, memMacOSRSSSource)},
			{PID: 21, ParentPID: 20, UID: intPtr(501), StartIdentity: int64Ptr(210), ParentStartIdentity: int64Ptr(200), Name: "foo-helper", Executable: strPtr("/tmp/foo-helper"), RSS: memReadingVal(3000, memMacOSRSSSource)},
			{PID: 30, ParentPID: 0, UID: intPtr(501), StartIdentity: int64Ptr(300), Name: "Cursor", Executable: strPtr("/Applications/Cursor.app/Contents/MacOS/Cursor"), Bundle: protBundle, RSS: memReadingVal(4000, memMacOSRSSSource)},
			{PID: 31, ParentPID: 30, UID: intPtr(501), StartIdentity: int64Ptr(310), ParentStartIdentity: int64Ptr(300), Name: "cursor-child", Executable: strPtr("/tmp/node"), RSS: memReadingVal(2000, memMacOSRSSSource)},
			{PID: 40, ParentPID: 0, UID: intPtr(0), StartIdentity: int64Ptr(400), Name: "daemon", Executable: strPtr("/usr/libexec/daemon"), RSS: memReadingVal(500, memMacOSRSSSource)},
		},
	}
	doc, complete, _, err := memBuildReport(snap, []int{10}, false, 501, 5, 4096)
	if err != nil || ValidateMemoryCheckResult(doc) != nil || !complete {
		t.Fatalf("macOS projection invalid: complete=%v err=%v", complete, err)
	}
	byPID := map[int64]string{}
	for _, p := range asMapSlice(doc["processes"]) {
		byPID[asInt64Default(p["pid"], 0)] = asString(asMap(p["decision"])["status"])
	}
	if byPID[21] != "review" || byPID[31] != "protected" || byPID[40] != "protected" {
		t.Fatalf("unexpected macOS decisions: %+v", byPID)
	}

	img := &memBundleInfo{Key: `c:\apps\demo.exe:1:77`, Name: "demo.exe", Path: `C:\Apps\demo.exe`}
	wSnap := &memSnapshot{
		CallerPID: 50, CollectorPID: 51, CallerOwner: strPtr("010500"), CallerSession: intPtr(1),
		SystemRoot: strPtr(`C:\Windows`), CollectionNS: 500, TotalPIDs: 3,
		MemoryTotal: memReadingVal(32<<30, memWindowsMemTotalSource), MemoryAvailable: memReadingVal(16<<30, memWindowsMemAvailSource),
		Rows: []memRawRow{
			{PID: 4, Name: "System", MissingReason: strPtr("system_identity_unavailable"), OwnershipMissingReason: strPtr("ownership_or_session_unavailable"), RSS: memReadingErr(memWindowsRSSSource, "system_identity_unavailable"), PrivateCommit: memReadingPtr(memReadingErr(memWindowsPrivateSource, "system_identity_unavailable"))},
			{PID: 60, ParentPID: 0, StartIdentity: int64Ptr(200), Name: "demo.exe", Owner: strPtr("010500"), Session: intPtr(1), Executable: strPtr(`C:\Apps\demo.exe`), Image: img, RSS: memReadingVal(4096, memWindowsRSSSource), PrivateCommit: memReadingPtr(memReadingVal(2048, memWindowsPrivateSource))},
			{PID: 61, ParentPID: 60, StartIdentity: int64Ptr(210), ParentStartIdentity: int64Ptr(999), Name: "demo.exe", Owner: strPtr("010500"), Session: intPtr(1), Executable: strPtr(`C:\Apps\demo.exe`), Image: img, RSS: memReadingVal(1024, memWindowsRSSSource), PrivateCommit: memReadingPtr(memReadingVal(512, memWindowsPrivateSource))},
		},
	}
	wDoc, _, _, err := memBuildReport(wSnap, nil, true, 0, 5, 4096)
	if err != nil || ValidateMemoryCheckResult(wDoc) != nil {
		t.Fatalf("windows projection invalid: %v", err)
	}
	groups := asMapSlice(wDoc["groups"])
	if len(groups) != 1 || asString(asMap(groups[0]["decision"])["status"]) != "unknown" || len(groups[0]["root_pids"].([]any)) != 2 {
		t.Fatalf("unexpected windows groups: %+v", groups)
	}
	asMapSlice(wDoc["processes"])[1]["decision"] = map[string]any{"status": "review", "reasons": []any{}}
	if ValidateMemoryCheckResult(wDoc) == nil {
		t.Fatal("expected ValidateMemoryCheckResult to reject windows review")
	}
	asMapSlice(wDoc["processes"])[1]["decision"] = map[string]any{"status": "unknown", "reasons": []any{}}
	wDoc["extra"] = 1
	if ValidateMemoryCheckResult(wDoc) == nil {
		t.Fatal("expected ValidateMemoryCheckResult to reject unexpected key")
	}
}

func TestMemoryCheckProtectedListsExcludeInternalPersonalTools(t *testing.T) {
	for _, removedApp := range []string{"lody", "clash verge", "uuremote", "magpie", "kimi", "kimicu", "grok bot"} {
		row := &memRawRow{PID: 100, UID: intPtr(501), Bundle: &memBundleInfo{Key: removedApp, Name: removedApp}}
		if reason := memMacOSProtectedReason(row, 501); reason != "" {
			t.Errorf("macOS app %q should not be protected, got %q", removedApp, reason)
		}
	}
	for _, removedExe := range []string{"/Users/dev/.lody/bin/worker", "/usr/local/bin/lody"} {
		row := &memRawRow{PID: 101, UID: intPtr(501), Executable: strPtr(removedExe)}
		if reason := memMacOSProtectedReason(row, 501); reason != "" {
			t.Errorf("macOS exe %q should not be protected, got %q", removedExe, reason)
		}
	}

	snap := &memSnapshot{CallerOwner: strPtr("S-1"), CallerSession: intPtr(1), SystemRoot: strPtr(`C:\Windows`)}
	for _, removedWin := range []string{"lody.exe", "dimagent.exe", "uuremote.exe", "kimi.exe", "kimicu.exe", "grokbot.exe"} {
		row := &memRawRow{PID: 200, Owner: strPtr("S-1"), Session: intPtr(1), Name: removedWin, Executable: strPtr(`C:\Apps\` + removedWin)}
		if reason := memWinProtectedReason(row, snap); reason != "" {
			t.Errorf("Windows proc %q should not be protected, got %q", removedWin, reason)
		}
	}
	dotLodyRow := &memRawRow{PID: 201, Owner: strPtr("S-1"), Session: intPtr(1), Name: "worker.exe", Executable: strPtr(`C:\Users\dev\.lody\worker.exe`)}
	if reason := memWinProtectedReason(dotLodyRow, snap); reason != "" {
		t.Errorf("Windows .lody path should not be protected, got %q", reason)
	}

	if memMacOSProtectedReason(&memRawRow{PID: 300, UID: intPtr(501), Executable: strPtr("/usr/local/bin/llama-server")}, 501) == "" {
		t.Error("expected llama-server to remain protected on macOS")
	}
	if memWinProtectedReason(&memRawRow{PID: 301, Owner: strPtr("S-1"), Session: intPtr(1), Name: "code.exe", Executable: strPtr(`C:\Apps\code.exe`)}, snap) == "" {
		t.Error("expected code.exe to remain protected on Windows")
	}
}
