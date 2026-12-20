package platforms

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func TestMemoryWorkerHelperProcess(t *testing.T) {
	mode := os.Getenv("GO_WANT_MEMORY_WORKER")
	if mode == "" {
		return
	}
	writePIDFile := func() {
		if pidFile := os.Getenv("GO_MEMORY_PID_FILE"); pidFile != "" {
			tmp := pidFile + ".tmp"
			if err := os.WriteFile(tmp, []byte(strconv.Itoa(os.Getpid())), 0o600); err == nil {
				_ = os.Rename(tmp, pidFile)
			}
		}
	}
	switch mode {
	case "real":
		writePIDFile()
		maxProcs := 0
		if raw := os.Getenv("GO_MEMORY_MAX_PROCS"); raw != "" {
			maxProcs, _ = strconv.Atoi(raw)
		}
		os.Exit(RunSampleMemoryWorker(os.Stdout, maxProcs))
	case "hang":
		memTestIgnoreAllTermSignals()
		writePIDFile()
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "hang_after_host":
		memTestIgnoreAllTermSignals()
		host, proc := memTestHangAfterHostLines()
		_ = memEmitLine(os.Stdout, "host", host)
		_ = memEmitLine(os.Stdout, "process", proc)
		writePIDFile()
		time.Sleep(30 * time.Second)
		os.Exit(0)
	case "error":
		writePIDFile()
		_ = memEmitLine(os.Stdout, "error", nil)
		os.Exit(1)
	case "eof":
		writePIDFile()
		os.Exit(1)
	default:
		writePIDFile()
		os.Exit(2)
	}
}

func memTestHangAfterHostLines() (map[string]any, map[string]any) {
	if runtime.GOOS == "windows" {
		return map[string]any{
				"total_pids":       10,
				"memory_total":     memReading(int64(16*1024*1024*1024), memWindowsMemTotalSource, nil),
				"memory_available": memReading(int64(8*1024*1024*1024), memWindowsMemAvailSource, nil),
				"caller_owner":     nil,
				"caller_session":   nil,
				"collector_pid":    os.Getpid(),
				"system_root":      `C:\Windows`,
			},
			memTestWinRow(100, 0, int64(1000), nil, "worker.exe", nil, nil, `C:\Tools\worker.exe`, nil, 4096, 2048)
	}
	return map[string]any{
		"memory_total":     memReading(int64(16*1024*1024*1024), memMacOSMemTotalSource, nil),
		"memory_available": memReading(int64(8*1024*1024*1024), memMacOSMemAvailSource, nil),
		"total_pids":       10,
	}, map[string]any{
		"pid": 100, "start_identity": int64(1000), "parent_pid": 0,
		"parent_start_identity": nil, "parent_identity_missing_reason": nil,
		"name": "worker", "uid": os.Getuid(), "executable": "/usr/local/bin/worker",
		"bundle": nil, "rss": memReading(int64(4096), memMacOSRSSSource, nil),
		"missing_reason": nil,
	}
}

func memTestHelperOpts(deadline time.Duration) MemoryCheckOptions {
	return MemoryCheckOptions{
		Executable: os.Args[0],
		WorkerArgs: []string{"-test.run=^TestMemoryWorkerHelperProcess$"},
		Deadline:   deadline,
	}
}

func TestMemoryCheckRealMacOS(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("real macOS sampler test only runs on darwin")
	}
	t.Setenv("GO_WANT_MEMORY_WORKER", "real")
	outDir := filepath.Join(t.TempDir(), "mem-out")
	opts := memTestHelperOpts(5 * time.Second)
	opts.ProtectPIDs = []int{os.Getpid()}
	opts.OutDir = outDir

	exec, err := RunMemoryCheck(context.Background(), opts)
	if err != nil {
		t.Fatalf("RunMemoryCheck returned error: %v", err)
	}
	if exec.ExitCode != 0 && exec.ExitCode != 3 {
		t.Fatalf("unexpected exit code %d (status=%s limits=%v)", exec.ExitCode, exec.Status, exec.Limitations)
	}
	if err := ValidateMemoryCheckResult(exec.Details); err != nil {
		t.Fatalf("ValidateMemoryCheckResult failed: %v", err)
	}
	if exec.EvidenceDir != outDir {
		t.Fatalf("EvidenceDir = %q, want %q", exec.EvidenceDir, outDir)
	}
	reqs := memAsMapSlice(exec.Details["protected_requests"])
	if len(reqs) != 1 || reqs[0]["status"] != "verified" {
		t.Fatalf("expected current PID verified in protected_requests, got %+v", reqs)
	}
	foundSelf := false
	for _, p := range memAsMapSlice(exec.Details["processes"]) {
		if pid, ok := memStrictInt(p["pid"]); ok && int(pid) == os.Getpid() {
			foundSelf = true
			dec, _ := p["decision"].(map[string]any)
			if dec["status"] != "protected" {
				t.Fatalf("expected current PID protected, got %+v", dec)
			}
		}
	}
	if !foundSelf {
		t.Fatalf("current pid %d not found in processes", os.Getpid())
	}

	raw, err := os.ReadFile(filepath.Join(outDir, "memory-check.json"))
	if err != nil {
		t.Fatalf("read memory-check.json: %v", err)
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		t.Fatalf("parse memory-check.json: %v", err)
	}
	doc, ok := parsed.(map[string]any)
	if !ok {
		t.Fatalf("expected JSON object")
	}
	if err := ValidateMemoryCheckResult(doc); err != nil {
		t.Fatalf("round-tripped memory-check.json failed validation: %v", err)
	}

	// Existing OutDir must be rejected with exit 4 (io_error).
	dupExec, err := RunMemoryCheck(context.Background(), opts)
	if err != nil {
		t.Fatalf("existing outDir returned Go err instead of exit 4: %v", err)
	}
	if dupExec.ExitCode != 4 || dupExec.Status != "error" || len(dupExec.Limitations) == 0 || dupExec.Limitations[0] != "io_error" {
		t.Fatalf("expected exit 4 io_error on existing dir, got %+v", dupExec)
	}

	// Invalid --protect-pid (<= 0) returns *evidence.ContractError.
	for _, bad := range []int{0, -7} {
		badOpts := opts
		badOpts.OutDir = ""
		badOpts.ProtectPIDs = []int{bad}
		_, err := RunMemoryCheck(context.Background(), badOpts)
		var ce *evidence.ContractError
		if !errors.As(err, &ce) || ce.Field != "protect_pids" {
			t.Fatalf("protect_pid=%d: expected ContractError(protect_pids), got %v", bad, err)
		}
	}
}

func TestMemoryCheckHardKillDeadline(t *testing.T) {
	if !memPlatformSupported() {
		t.Skip("subprocess deadline test requires supported platform")
	}
	cases := []struct {
		name           string
		mode           string
		cancelOnReady  bool
		wantObserved   int64
		wantUnobserved int64
		wantNullHost   bool
	}{
		{name: "hang_no_host", mode: "hang", wantObserved: 0, wantUnobserved: 0, wantNullHost: true},
		{name: "hang_after_host", mode: "hang_after_host", wantObserved: 1, wantUnobserved: 9, wantNullHost: false},
		{name: "ctx_cancel", mode: "hang", cancelOnReady: true, wantObserved: 0, wantUnobserved: 0, wantNullHost: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "child.pid")
			t.Setenv("GO_WANT_MEMORY_WORKER", tc.mode)
			t.Setenv("GO_MEMORY_PID_FILE", pidFile)

			ctx := context.Background()
			var cancel context.CancelFunc
			deadline := 200 * time.Millisecond
			if runtime.GOOS == "windows" {
				// Windows cold-spawning the test binary under parallel `go test ./...` load
				// can exceed 200ms before the helper writes host/process records.
				deadline = 1500 * time.Millisecond
			}
			maxElapsed := deadline + 2*time.Second
			cancelAtCh := make(chan time.Time, 1)
			stopWait := make(chan struct{})
			defer close(stopWait)
			if tc.cancelOnReady {
				ctx, cancel = context.WithCancel(ctx)
				defer cancel()
				deadline = 10 * time.Second
				go func() {
					waitDeadline := time.NewTimer(5 * time.Second)
					defer waitDeadline.Stop()
					ticker := time.NewTicker(10 * time.Millisecond)
					defer ticker.Stop()
					for {
						if raw, err := os.ReadFile(pidFile); err == nil && len(strings.TrimSpace(string(raw))) > 0 {
							cancelAtCh <- time.Now()
							cancel()
							return
						}
						select {
						case <-stopWait:
							return
						case <-waitDeadline.C:
							cancelAtCh <- time.Now()
							cancel()
							return
						case <-ticker.C:
						}
					}
				}()
			}

			start := time.Now()
			exec, err := RunMemoryCheck(ctx, memTestHelperOpts(deadline))
			if err != nil {
				t.Fatalf("RunMemoryCheck returned error: %v", err)
			}
			if tc.cancelOnReady {
				var cancelAt time.Time
				select {
				case cancelAt = <-cancelAtCh:
				default:
					cancelAt = start
				}
				if teardown := time.Since(cancelAt); teardown >= 2*time.Second {
					t.Fatalf("expected fast cancel teardown (<2s), took %v", teardown)
				}
			} else if elapsed := time.Since(start); elapsed >= maxElapsed {
				t.Fatalf("expected fast deadline teardown (<%v), took %v", maxElapsed, elapsed)
			}
			if exec.ExitCode != 3 || exec.Status != "partial" || exec.Completeness != "incomplete" {
				t.Fatalf("expected exit 3 partial/incomplete, got %+v", exec)
			}
			if err := ValidateMemoryCheckResult(exec.Details); err != nil {
				t.Fatalf("ValidateMemoryCheckResult failed: %v", err)
			}
			cov, _ := exec.Details["coverage"].(map[string]any)
			if cov["truncation_reason"] != "deadline" {
				t.Fatalf("truncation_reason = %v, want deadline", cov["truncation_reason"])
			}
			if obs, _ := memStrictInt(cov["observed"]); obs != tc.wantObserved {
				t.Fatalf("observed = %d, want %d", obs, tc.wantObserved)
			}
			if unobs, _ := memStrictInt(cov["unobserved"]); unobs != tc.wantUnobserved {
				t.Fatalf("unobserved = %d, want %d", unobs, tc.wantUnobserved)
			}
			memTotal, _ := exec.Details["memory_total"].(map[string]any)
			if tc.wantNullHost && (memTotal["value"] != nil || memTotal["missing_reason"] != "deadline") {
				t.Fatalf("expected fallback host deadline reading, got %+v", memTotal)
			}
			pidRaw, err := os.ReadFile(pidFile)
			if err != nil {
				t.Fatalf("child did not write pid file: %v", err)
			}
			childPID, err := strconv.Atoi(strings.TrimSpace(string(pidRaw)))
			if err != nil || childPID <= 0 {
				t.Fatalf("invalid child pid %q", string(pidRaw))
			}
			memTestAssertProcessDead(t, childPID)
		})
	}
}
