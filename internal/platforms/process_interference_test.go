package platforms

import (
	"context"
	"errors"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestAnalyzeProcessInterferenceGroupingExclusionsAndThresholds(t *testing.T) {
	wallNS := int64(200 * time.Millisecond)
	selfPID, ancPID := os.Getpid(), 4000
	pass1 := []rawProcSample{
		{PID: selfPID, PPID: ancPID, StartTicks: 10, Name: "inferyard", Executable: "/usr/local/bin/inferyard", SameUser: true},
		{PID: ancPID, PPID: 1, StartTicks: 20, Name: "Lody", Executable: "/Applications/Lody.app/Contents/MacOS/Lody", RSSBytes: 3 * GIB, SameUser: true},
		{PID: 11, StartTicks: 101, Name: "WindowServer", Executable: "/System/Library/PrivateFrameworks/SkyLight.framework/WindowServer", RSSBytes: 6 * GIB, SystemPath: true},
		{PID: 13, StartTicks: 103, Name: "mds_stores", Executable: "/System/Library/Frameworks/CoreServices.framework/mds_stores", RSSBytes: 3 * GIB, SystemPath: true},
		{PID: 14, StartTicks: 104, Name: "corespotlightd", Executable: "/System/Library/Frameworks/CoreServices.framework/corespotlightd", RSSBytes: 120 * MIB, CPUTimeNS: 1_000_000, HasCPU: true, SystemPath: true, SameUser: true},
		{PID: 20, StartTicks: 200, Name: "python3", Executable: "/opt/venv/bin/python3", Argv: []string{"python3", "-m", "mlx_lm.server"}, RSSBytes: 256 * MIB, SameUser: true},
		{PID: 21, StartTicks: 201, Name: "python3", Executable: "/opt/venv/bin/python3", Argv: []string{"python3", "-m", "pytest", "test_vllm.py"}, RSSBytes: 80 * MIB, SameUser: true},
		{PID: 22, PPID: 1000, StartTicks: 202, Name: "python3", Executable: "/usr/bin/python3", Argv: []string{"python3", "client.py", "--provider", "ollama"}, RSSBytes: 40 * MIB, SameUser: true},
		{PID: 30, PPID: 1, StartTicks: 300, Name: "Ollama", Executable: "/Applications/Ollama.app/Contents/MacOS/Ollama", RSSBytes: 200 * MIB, SameUser: false},
		{PID: 31, PPID: 30, StartTicks: 301, Name: "ollama-runner", Executable: "/usr/local/bin/ollama-runner", RSSBytes: 4 * GIB, SameUser: false},
		{PID: 40, PPID: 1, StartTicks: 400, Name: "Google Chrome", Executable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", RSSBytes: 900 * MIB, SameUser: true},
		{PID: 41, PPID: 40, StartTicks: 401, Name: "Google Chrome Helper", Executable: "/Applications/Google Chrome.app/Contents/Frameworks/Google Chrome Framework.framework/Helpers/Google Chrome Helper.app/Contents/MacOS/Google Chrome Helper", RSSBytes: 1500 * MIB, SameUser: true},
		{PID: 50, StartTicks: 500, Name: "blender", Executable: "/usr/bin/blender", RSSBytes: 400 * MIB, SameUser: true},
		{PID: 60, StartTicks: 600, Name: "shortcmd", Executable: "/usr/local/bin/shortcmd", RSSBytes: 50 * MIB, CPUTimeNS: 0, HasCPU: true},
		{PID: 70, StartTicks: 700, Name: "llama-server", Executable: "/usr/local/bin/llama-server", RSSBytes: 4 * GIB},
	}
	pass2 := append([]rawProcSample(nil), pass1...)
	pass2[4].CPUTimeNS += int64(280 * time.Millisecond)
	pass2[13].StartTicks = 999
	pass2[13].CPUTimeNS += int64(500 * time.Millisecond)

	report := analyzeProcessInterference(pass1, pass2, wallNS, map[int]int64{31: 6 * GIB, 50: 2 * GIB}, ProcessInterferenceOptions{
		TotalMemoryBytes: 32 * GIB, AvailableMemoryBytes: 20 * GIB, LogicalCPUs: 10, ExcludePIDs: []int{70},
	}, 200*time.Millisecond)
	procs := asMapSlice(report["processes"])
	if report["status"] != "ok" || len(procs) != 6 || procs[0]["name"] != "Ollama" || procs[1]["name"] != "mlx-lm" || procs[2]["name"] != "Blender" {
		t.Fatalf("unexpected interference order/count: %+v", procs)
	}
	byName := map[string]map[string]any{}
	for _, p := range procs {
		byName[asString(p["name"])] = p
	}
	if chrome := byName["Google Chrome"]; chrome == nil || chrome["closable"] != true || chrome["process_count"] != 2 || len(asMapSlice(chrome["targets"])) != 1 {
		t.Fatalf("unexpected Chrome group: %+v", chrome)
	}
	if byName["Lody"]["closable"] != false || byName["Ollama"]["closable"] != false || byName["corespotlightd"]["closable"] != false {
		t.Fatalf("unsafe closable flags: Lody=%v Ollama=%v spot=%v", byName["Lody"], byName["Ollama"], byName["corespotlightd"])
	}
	for _, forbidden := range []string{"inferyard", "WindowServer", "mds_stores", "shortcmd", "llama.cpp", "python3"} {
		if _, found := byName[forbidden]; found {
			t.Fatalf("unexpected excluded process %q", forbidden)
		}
	}
	// Adaptive memory threshold & top-8 cap.
	edge := []rawProcSample{{PID: 100, StartTicks: 1, Name: "Edge", Executable: "/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge", RSSBytes: 700 * MIB}}
	if len(asMapSlice(analyzeProcessInterference(edge, edge, wallNS, nil, ProcessInterferenceOptions{TotalMemoryBytes: 16 * GIB, AvailableMemoryBytes: 10 * GIB, LogicalCPUs: 8}, 200*time.Millisecond)["processes"])) != 0 {
		t.Fatal("expected 0 matches under normal memory headroom")
	}
	if len(asMapSlice(analyzeProcessInterference(edge, edge, wallNS, nil, ProcessInterferenceOptions{TotalMemoryBytes: 16 * GIB, AvailableMemoryBytes: 3 * GIB, LogicalCPUs: 8}, 200*time.Millisecond)["processes"])) != 1 {
		t.Fatal("expected 1 match under tight memory")
	}
	many := make([]rawProcSample, 12)
	for i := range 12 {
		many[i] = rawProcSample{PID: 200 + i, StartTicks: int64(200 + i), Name: fmt.Sprintf("heavy-%02d", i), Executable: fmt.Sprintf("/usr/local/bin/heavy-%02d", i), RSSBytes: int64(2+i) * GIB}
	}
	if capped := analyzeProcessInterference(many, many, wallNS, nil, ProcessInterferenceOptions{TotalMemoryBytes: 32 * GIB, LogicalCPUs: 8}, 200*time.Millisecond); len(asMapSlice(capped["processes"])) != processInterferenceMaxItems || capped["truncated"] != true {
		t.Fatalf("expected truncated top-8: %+v", capped)
	}
	// macOS Python.app scripts stay isolated per PID tree.
	const pyApp = "/Library/Frameworks/Python.framework/Versions/3.12/Resources/Python.app/Contents/MacOS/Python"
	pySamples := []rawProcSample{
		{PID: 3029, PPID: 1000, StartTicks: 301, Name: "Python", Executable: pyApp, Argv: []string{pyApp, "-m", "mlx_lm.server"}, RSSBytes: 200 * MIB, SameUser: true},
		{PID: 3030, PPID: 1000, StartTicks: 302, Name: "Python", Executable: pyApp, Argv: []string{pyApp, "backup.py"}, RSSBytes: 10 * MIB, SameUser: true},
	}
	pyRep := asMapSlice(analyzeProcessInterference(pySamples, pySamples, wallNS, nil, ProcessInterferenceOptions{TotalMemoryBytes: 32 * GIB, AvailableMemoryBytes: 20 * GIB, LogicalCPUs: 8}, 200*time.Millisecond)["processes"])
	if len(pyRep) != 1 || pyRep[0]["group_key"] != "ai:mlx-lm:3029" || len(asMapSlice(pyRep[0]["targets"])) != 1 {
		t.Fatalf("expected isolated mlx-lm tree: %+v", pyRep)
	}
	if parsed := parseNVIDIAComputeAppsByPID("100, 1024\n100, 512\n200, 2048\nbad\n"); parsed[100] != 1536*MIB || parsed[200] != 2048*MIB {
		t.Fatalf("unexpected GPU PID parse: %+v", parsed)
	}
	if slices.Contains([]string{"darwin", "linux", "windows"}, runtime.GOOS) {
		if res := InspectProcessInterference(context.Background(), ProcessInterferenceOptions{SampleWindow: 20 * time.Millisecond, TotalMemoryBytes: 16 * GIB}); res["status"] != "ok" {
			t.Fatalf("real host smoke failed: %+v", res)
		}
	}
}

func TestCloseInterferenceProcessesAndUnavailableFallback(t *testing.T) {
	prevS, prevG, prevI, prevT, prevP, prevC, prevW, prevPoll := sampleProcessesPlatformFunc, sampleGPUComputeAppsFunc, inspectLiveForCloseFunc, startTicksForCloseFunc, parentPIDForCloseFunc, gracefulClosePIDFunc, closeWaitTimeout, closePollInterval
	t.Cleanup(func() {
		sampleProcessesPlatformFunc, sampleGPUComputeAppsFunc = prevS, prevG
		inspectLiveForCloseFunc, startTicksForCloseFunc, parentPIDForCloseFunc, gracefulClosePIDFunc = prevI, prevT, prevP, prevC
		closeWaitTimeout, closePollInterval = prevW, prevPoll
	})
	sampleProcessesPlatformFunc = func(context.Context, bool) ([]rawProcSample, error) { return nil, errors.New("denied") }
	sampleGPUComputeAppsFunc = func(context.Context) map[int]int64 { return nil }
	if res := InspectProcessInterference(context.Background(), ProcessInterferenceOptions{SampleWindow: 5 * time.Millisecond}); res["status"] != "unavailable" {
		t.Fatalf("expected unavailable fallback, got %+v", res)
	}

	closeWaitTimeout, closePollInterval = 30*time.Millisecond, 10*time.Millisecond
	parentPIDForCloseFunc = func(int) (int, error) { return 1, nil }

	var exited atomic.Bool
	var signals atomic.Int32
	inspectLiveForCloseFunc = func(pid int) (LiveProcessSnapshot, error) {
		return LiveProcessSnapshot{PID: pid, StartTicks: 9001, Executable: "/Applications/Ollama.app/Contents/MacOS/Ollama", SameUser: true}, nil
	}
	startTicksForCloseFunc = func(int) (int64, error) {
		if exited.Load() {
			return 0, os.ErrNotExist
		}
		return 9001, nil
	}
	gracefulClosePIDFunc = func(int) error { signals.Add(1); exited.Store(true); return nil }

	if res, err := CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{Name: "Ollama", Targets: []ProcessCloseTarget{{8001, 9001}}}); err != nil || res.Status != "closed" || signals.Load() != 1 {
		t.Fatalf("expected closed: %+v err=%v", res, err)
	}
	exited.Store(false)
	gracefulClosePIDFunc = func(int) error { return nil }
	if res, err := CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{Name: "Edge", Targets: []ProcessCloseTarget{{8002, 9001}}}); err != nil || res.Status != "requested" || len(res.StillRunningPIDs) != 1 {
		t.Fatalf("expected requested on timeout: %+v err=%v", res, err)
	}
	signals.Store(0)
	gracefulClosePIDFunc = func(int) error { signals.Add(1); return nil }
	inspectLiveForCloseFunc = func(pid int) (LiveProcessSnapshot, error) {
		return LiveProcessSnapshot{PID: pid, StartTicks: 99999, Executable: "/usr/local/bin/ollama", SameUser: true}, nil
	}
	if res, _ := CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{Targets: []ProcessCloseTarget{{8003, 9001}}}); res.Status != "blocked" || res.SkippedReasons[8003] != "identity_changed" || signals.Load() != 0 {
		t.Fatalf("expected identity_changed block: %+v", res)
	}
	inspectLiveForCloseFunc = func(pid int) (LiveProcessSnapshot, error) {
		return LiveProcessSnapshot{PID: pid, StartTicks: 9001, Executable: "/usr/local/bin/ollama", SameUser: false}, nil
	}
	if res, _ := CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{Targets: []ProcessCloseTarget{{8004, 9001}}}); res.Status != "blocked" || res.SkippedReasons[8004] != "other_user" || signals.Load() != 0 {
		t.Fatalf("expected other_user block: %+v", res)
	}
	inspectLiveForCloseFunc = func(pid int) (LiveProcessSnapshot, error) {
		if pid == 8010 {
			return LiveProcessSnapshot{}, os.ErrNotExist
		}
		return LiveProcessSnapshot{}, os.ErrPermission
	}
	if res, _ := CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{Targets: []ProcessCloseTarget{{8010, 9001}, {8011, 9002}}}); res.Status != "blocked" || res.SkippedReasons[8011] != "permission_denied" {
		t.Fatalf("expected blocked on partial permission_denied: %+v", res)
	}
	inspectLiveForCloseFunc = func(pid int) (LiveProcessSnapshot, error) {
		return LiveProcessSnapshot{PID: pid, StartTicks: 9001, Executable: "/usr/local/bin/app", SameUser: true}, nil
	}
	exited.Store(false)
	startTicksForCloseFunc = func(pid int) (int64, error) {
		if pid == 8020 && exited.Load() {
			return 0, os.ErrNotExist
		}
		return 9001, nil
	}
	gracefulClosePIDFunc = func(pid int) error {
		if pid == 8020 {
			exited.Store(true)
			return nil
		}
		return errGracefulCloseUnavailable
	}
	if res, _ := CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{Targets: []ProcessCloseTarget{{8020, 9001}, {8021, 9001}}}); res.Status != "requested" || res.SkippedReasons[8021] != "graceful_close_unavailable" {
		t.Fatalf("expected requested + graceful_close_unavailable: %+v", res)
	}
}
