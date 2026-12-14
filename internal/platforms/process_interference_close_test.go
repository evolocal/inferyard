package platforms

import (
	"context"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestAnalyzeProcessInterferenceClosableTargetsAndSafety(t *testing.T) {
	wallNS := int64(200 * time.Millisecond)
	selfPID := os.Getpid()
	ancestorPID := 4000
	pass1 := []rawProcSample{
		{PID: selfPID, PPID: ancestorPID, StartTicks: 10, Name: "inferyard", Executable: "/usr/local/bin/inferyard", SameUser: true},
		// Parent launcher app: ancestor of selfPID -> must NOT be closable.
		{PID: ancestorPID, PPID: 1, StartTicks: 20, Name: "Lody", Executable: "/Applications/Lody.app/Contents/MacOS/Lody", RSSBytes: 3 * GIB, SameUser: true},
		{PID: 4001, PPID: ancestorPID, StartTicks: 21, Name: "Lody Helper", Executable: "/Applications/Lody.app/Contents/Frameworks/Lody Helper.app/Contents/MacOS/Lody Helper", RSSBytes: 1 * GIB, SameUser: true},
		// Closable multi-process Chrome: root PID 5000 + helper PID 5001 -> only root 5000 in targets.
		{PID: 5000, PPID: 1, StartTicks: 50000, Name: "Google Chrome", Executable: "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome", RSSBytes: 1 * GIB, SameUser: true},
		{PID: 5001, PPID: 5000, StartTicks: 50001, Name: "Google Chrome Helper", Executable: "/Applications/Google Chrome.app/Contents/Frameworks/Google Chrome Framework.framework/Helpers/Google Chrome Helper.app/Contents/MacOS/Google Chrome Helper", RSSBytes: 2 * GIB, SameUser: true},
		// Other user app -> not closable.
		{PID: 6000, PPID: 1, StartTicks: 60000, Name: "ollama", Executable: "/usr/local/bin/ollama", RSSBytes: 512 * MIB, SameUser: false},
		// System daemon burning CPU -> not closable.
		{PID: 7000, PPID: 1, StartTicks: 70000, Name: "corespotlightd", Executable: "/System/Library/Frameworks/CoreServices.framework/corespotlightd", RSSBytes: 100 * MIB, CPUTimeNS: 0, HasCPU: true, SystemPath: true, SameUser: true},
	}
	pass2 := make([]rawProcSample, len(pass1))
	copy(pass2, pass1)
	pass2[len(pass2)-1].CPUTimeNS = int64(280 * time.Millisecond)

	report := analyzeProcessInterference(pass1, pass2, wallNS, nil, ProcessInterferenceOptions{
		TotalMemoryBytes:     16 * GIB,
		AvailableMemoryBytes: 3 * GIB,
		LogicalCPUs:          10,
	}, 200*time.Millisecond)

	byName := map[string]map[string]any{}
	for _, p := range asMapSlice(report["processes"]) {
		byName[asString(p["name"])] = p
	}

	chrome := byName["Google Chrome"]
	if chrome == nil || chrome["closable"] != true {
		t.Fatalf("expected Google Chrome closable=true, got %+v", chrome)
	}
	targets := asMapSlice(chrome["targets"])
	if len(targets) != 1 || targets[0]["pid"] != 5000 || targets[0]["start_ticks"] != int64(50000) {
		t.Fatalf("expected single root target {5000, 50000}, got %+v", targets)
	}

	if lody := byName["Lody"]; lody == nil || lody["closable"] != false {
		t.Fatalf("expected ancestor app Lody closable=false, got %+v", lody)
	}
	if ollama := byName["Ollama"]; ollama == nil || ollama["closable"] != false {
		t.Fatalf("expected other-user Ollama closable=false, got %+v", ollama)
	}
	if spot := byName["corespotlightd"]; spot == nil || spot["closable"] != false {
		t.Fatalf("expected system daemon corespotlightd closable=false, got %+v", spot)
	}
}

func TestCloseInterferenceProcessesIdentityAndSafetyGuards(t *testing.T) {
	prevInspect := inspectLiveForCloseFunc
	prevTicks := startTicksForCloseFunc
	prevParent := parentPIDForCloseFunc
	prevClose := gracefulClosePIDFunc
	prevTimeout := closeWaitTimeout
	prevPoll := closePollInterval
	t.Cleanup(func() {
		inspectLiveForCloseFunc = prevInspect
		startTicksForCloseFunc = prevTicks
		parentPIDForCloseFunc = prevParent
		gracefulClosePIDFunc = prevClose
		closeWaitTimeout = prevTimeout
		closePollInterval = prevPoll
	})

	closeWaitTimeout = 40 * time.Millisecond
	closePollInterval = 10 * time.Millisecond
	parentPIDForCloseFunc = func(int) (int, error) { return 1, nil }

	// 1. Happy path: verified target exits after SIGTERM -> "closed".
	var exited atomic.Bool
	var signaledCount atomic.Int32
	inspectLiveForCloseFunc = func(pid int) (LiveProcessSnapshot, error) {
		return LiveProcessSnapshot{PID: pid, StartTicks: 9001, Executable: "/Applications/Ollama.app/Contents/MacOS/Ollama", SameUser: true}, nil
	}
	startTicksForCloseFunc = func(pid int) (int64, error) {
		if exited.Load() {
			return 0, os.ErrNotExist
		}
		return 9001, nil
	}
	gracefulClosePIDFunc = func(pid int) error {
		signaledCount.Add(1)
		exited.Store(true)
		return nil
	}

	res, err := CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{
		Name:    "Ollama",
		Targets: []ProcessCloseTarget{{PID: 8001, StartTicks: 9001}},
	})
	if err != nil || res.Status != "closed" || len(res.ClosedPIDs) != 1 || signaledCount.Load() != 1 {
		t.Fatalf("expected closed result with 1 signal, got res=%+v err=%v signals=%d", res, err, signaledCount.Load())
	}

	// 2. Graceful timeout: app stays open (e.g. unsaved prompt) -> "requested".
	exited.Store(false)
	gracefulClosePIDFunc = func(int) error { return nil }
	res, err = CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{
		Name:    "Edge",
		Targets: []ProcessCloseTarget{{PID: 8002, StartTicks: 9001}},
	})
	if err != nil || res.Status != "requested" || len(res.StillRunningPIDs) != 1 {
		t.Fatalf("expected requested result when app stays running, got res=%+v err=%v", res, err)
	}

	// 3. Recycled PID (start_ticks mismatch) -> blocked, NEVER signaled.
	signaledCount.Store(0)
	gracefulClosePIDFunc = func(int) error { signaledCount.Add(1); return nil }
	inspectLiveForCloseFunc = func(pid int) (LiveProcessSnapshot, error) {
		return LiveProcessSnapshot{PID: pid, StartTicks: 99999, Executable: "/Applications/Ollama.app/Contents/MacOS/Ollama", SameUser: true}, nil
	}
	res, err = CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{
		Name:    "Ollama",
		Targets: []ProcessCloseTarget{{PID: 8003, StartTicks: 9001}},
	})
	if err != nil || res.Status != "blocked" || res.SkippedReasons[8003] != "identity_changed" || signaledCount.Load() != 0 {
		t.Fatalf("expected identity_changed block with 0 signals, got res=%+v err=%v signals=%d", res, err, signaledCount.Load())
	}

	// 4. Other-user process -> blocked, NEVER signaled.
	inspectLiveForCloseFunc = func(pid int) (LiveProcessSnapshot, error) {
		return LiveProcessSnapshot{PID: pid, StartTicks: 9001, Executable: "/usr/local/bin/ollama", SameUser: false}, nil
	}
	res, err = CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{
		Name:    "Ollama",
		Targets: []ProcessCloseTarget{{PID: 8004, StartTicks: 9001}},
	})
	if err != nil || res.Status != "blocked" || res.SkippedReasons[8004] != "other_user" || signaledCount.Load() != 0 {
		t.Fatalf("expected other_user block with 0 signals, got res=%+v err=%v signals=%d", res, err, signaledCount.Load())
	}

	// 5. Already exited -> "already_exited".
	inspectLiveForCloseFunc = func(int) (LiveProcessSnapshot, error) { return LiveProcessSnapshot{}, os.ErrNotExist }
	res, err = CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{
		Name:    "Ollama",
		Targets: []ProcessCloseTarget{{PID: 8005, StartTicks: 9001}},
	})
	if err != nil || res.Status != "already_exited" || len(res.ClosedPIDs) != 1 {
		t.Fatalf("expected already_exited, got res=%+v err=%v", res, err)
	}

	// 6. Partial failure (one already exited, one permission denied) -> must NOT report "closed".
	inspectLiveForCloseFunc = func(pid int) (LiveProcessSnapshot, error) {
		if pid == 8010 {
			return LiveProcessSnapshot{}, os.ErrNotExist
		}
		return LiveProcessSnapshot{}, os.ErrPermission
	}
	res, err = CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{
		Name: "App",
		Targets: []ProcessCloseTarget{
			{PID: 8010, StartTicks: 9001},
			{PID: 8011, StartTicks: 9002},
		},
	})
	if err != nil || res.Status != "blocked" || res.SkippedReasons[8011] != "permission_denied" {
		t.Fatalf("expected blocked on partial already-exited + permission_denied, got res=%+v err=%v", res, err)
	}

	// 7. Partial failure (one signaled & exited, one graceful_close_unavailable) -> must NOT report "closed".
	inspectLiveForCloseFunc = func(pid int) (LiveProcessSnapshot, error) {
		return LiveProcessSnapshot{PID: pid, StartTicks: 9001, Executable: "/usr/local/bin/app", SameUser: true}, nil
	}
	startTicksForCloseFunc = func(pid int) (int64, error) {
		if pid == 8020 && exited.Load() {
			return 0, os.ErrNotExist
		}
		return 9001, nil
	}
	exited.Store(false)
	gracefulClosePIDFunc = func(pid int) error {
		if pid == 8020 {
			exited.Store(true)
			return nil
		}
		return errGracefulCloseUnavailable
	}
	res, err = CloseInterferenceProcesses(context.Background(), ProcessCloseRequest{
		Name: "App",
		Targets: []ProcessCloseTarget{
			{PID: 8020, StartTicks: 9001},
			{PID: 8021, StartTicks: 9001},
		},
	})
	if err != nil || res.Status != "requested" || res.SkippedReasons[8021] != "graceful_close_unavailable" {
		t.Fatalf("expected requested + skipped reason on partial close failure, got res=%+v err=%v", res, err)
	}
}
