package extensions

import (
	"context"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"
	"time"

	"inferyard/internal/evidence"
)

func TestIndependentGuardLifecycleUnsafeAndKillEscalation(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("POSIX/macOS independent guard subprocess test")
	}
	cfg := map[string]any{
		"conditions": map[string]any{
			"ac_online": true, "profile": "balanced", "governor": "powersave", "epp": "balance_performance",
		},
		"output": map[string]any{
			"root": t.TempDir(), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024),
		},
	}
	policy := map[string]any{
		"interval_seconds":         0.05,
		"max_external_cpu_percent": int64(20),
		"check_environment":        true,
	}

	t.Run("safe_worker_records_samples_and_closes_cleanly", func(t *testing.T) {
		outFile := filepath.Join(t.TempDir(), "guardian.jsonl")
		g, err := NewIndependentGuard(outFile, cfg, policy, GuardOptions{
			CommandFactory: testGuardCommandFactory("mock_ok"),
			BootIDFn:       func() (string, error) { return "boot-guard-test", nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Start(context.Background()); err != nil {
			t.Fatalf("guard.Start: %v", err)
		}
		if g.PID() == os.Getpid() || g.Stopped() || g.Unsafe() {
			t.Fatalf("unexpected guard state after start: pid=%d stopped=%v unsafe=%v", g.PID(), g.Stopped(), g.Unsafe())
		}
		time.Sleep(60 * time.Millisecond)
		if err := g.Close(); err != nil {
			t.Fatalf("guard.Close: %v", err)
		}
		ev, err := g.Evidence()
		if err != nil {
			t.Fatalf("guard.Evidence: %v", err)
		}
		samples, _ := strictMapSlice(ev["samples"])
		if len(samples) < 2 {
			t.Fatalf("expected >= 2 guard samples, got %d", len(samples))
		}
		if ev["clock_id"] != "boot-guard-test:CLOCK_MONOTONIC" {
			t.Fatalf("unexpected clock_id: %v", ev["clock_id"])
		}
	})

	t.Run("unsafe_worker_sets_unsafe_and_closes_stop_channel", func(t *testing.T) {
		outFile := filepath.Join(t.TempDir(), "guardian-unsafe.jsonl")
		g, err := NewIndependentGuard(outFile, cfg, policy, GuardOptions{
			CommandFactory: testGuardCommandFactory("mock_unsafe"),
			BootIDFn:       func() (string, error) { return "boot-guard-test", nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Start(context.Background()); err != nil {
			t.Fatalf("guard.Start: %v", err)
		}
		select {
		case <-g.StopCh():
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for StopCh on unsafe worker")
		}
		if !g.Unsafe() || !g.Stopped() {
			t.Fatalf("expected unsafe=true stopped=true, got unsafe=%v stopped=%v", g.Unsafe(), g.Stopped())
		}
		_ = g.Close()
	})

	t.Run("hung_worker_escalates_to_kill", func(t *testing.T) {
		outFile := filepath.Join(t.TempDir(), "guardian-hang.jsonl")
		g, err := NewIndependentGuard(outFile, cfg, policy, GuardOptions{
			CommandFactory:   testGuardCommandFactory("mock_hang"),
			BootIDFn:         func() (string, error) { return "boot-guard-test", nil },
			GracefulTimeout:  80 * time.Millisecond,
			TerminateTimeout: 80 * time.Millisecond,
			KillTimeout:      1 * time.Second,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Start(context.Background()); err != nil {
			t.Fatalf("guard.Start: %v", err)
		}
		err = g.Close()
		if !evidence.IsEvidenceCode(err, "independent_guard_did_not_stop_cleanly") {
			t.Fatalf("expected independent_guard_did_not_stop_cleanly, got %v", err)
		}
		if g.Alive() {
			t.Fatal("hung guard process must be dead after kill escalation")
		}
	})

	t.Run("nonzero_worker_exit_reports_incomplete_evidence", func(t *testing.T) {
		outFile := filepath.Join(t.TempDir(), "guardian-nz.jsonl")
		g, err := NewIndependentGuard(outFile, cfg, policy, GuardOptions{
			CommandFactory: testGuardCommandFactory("mock_exit_nonzero"),
			BootIDFn:       func() (string, error) { return "boot-guard-test", nil },
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Start(context.Background()); err != nil {
			t.Fatalf("guard.Start: %v", err)
		}
		select {
		case <-g.StopCh():
		case <-time.After(3 * time.Second):
			t.Fatal("expected guard to stop on nonzero exit")
		}
		if err := g.Close(); err != nil {
			t.Fatalf("guard.Close on already-exited worker: %v", err)
		}
		if _, err := g.Evidence(); !evidence.IsEvidenceCode(err, "independent_guard_evidence_incomplete") {
			t.Fatalf("expected independent_guard_evidence_incomplete from Evidence(), got %v", err)
		}
	})

	t.Run("real_worker_runs_on_host", func(t *testing.T) {
		outFile := filepath.Join(t.TempDir(), "guardian-real.jsonl")
		realCfg := map[string]any{
			"conditions": map[string]any{"allow_unknown_environment": true},
			"output":     map[string]any{"root": t.TempDir(), "min_disk_bytes": int64(1), "min_available_memory_bytes": int64(1)},
		}
		realPol := map[string]any{
			"interval_seconds":  0.05,
			"check_environment": false,
		}
		g, err := NewIndependentGuard(outFile, realCfg, realPol, GuardOptions{
			CommandFactory: testGuardCommandFactory("real"),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := g.Start(context.Background()); err != nil {
			t.Fatalf("real guard.Start: %v", err)
		}
		if err := g.Close(); err != nil {
			t.Fatalf("real guard.Close: %v", err)
		}
		ev, err := g.Evidence()
		if err != nil {
			t.Fatalf("real guard.Evidence: %v", err)
		}
		samples, _ := strictMapSlice(ev["samples"])
		if len(samples) < 2 {
			t.Fatalf("expected >= 2 real guard samples, got %d", len(samples))
		}
	})
}
