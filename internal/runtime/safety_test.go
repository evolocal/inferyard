package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/evidence"
)

type stubTempSensors struct {
	mu      sync.Mutex
	val     any
	collect func() []map[string]any
}

func (s *stubTempSensors) Metadata() map[string]any {
	return map[string]any{"sources": []map[string]any{{"metric_name": "temperature", "source": "stub:temp"}}}
}

func (s *stubTempSensors) Collect(string, any) []map[string]any {
	s.mu.Lock()
	fn, val := s.collect, s.val
	s.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return []map[string]any{{"value": val, "metric_name": "temperature"}}
}

func (s *stubTempSensors) Close() {}

func openSafetyTestJournal(t *testing.T, runID string) *evidence.TrialJournal {
	t.Helper()
	h := strings.Repeat("a", 64)
	j, err := evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		SkipSyncForTesting: true,
		OutputRoot: t.TempDir(),
		RunID:      runID,
		RunMeta: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "experiment_id": "exp-safe",
			"trial_id": "trial-safe", "kind": "run", "execution_mode": "single", "origin": "measured",
		},
		Plan: map[string]any{
			"schema_version": evidence.SchemaVersion, "plan_sha256": h,
			"experiment": map[string]any{"experiment_id": "exp-safe"},
		},
		Selection: map[string]any{
			"schema_version": evidence.SchemaVersion, "run_id": runID, "trial_id": "trial-safe",
			"case_ids": []string{"case-0"}, "scorer_sha256": h,
		},
		Config: map[string]any{
			"schema_version": evidence.SchemaVersion,
			"engine":         map[string]any{"adapter": "prism_llama_server_v1"},
			"model":          map[string]any{"display_name": "unit-model"},
			"generation":     map[string]any{"max_tokens": 16, "temperature": 0.0},
		},
		Bundle: map[string]any{
			"schema_version": evidence.SchemaVersion,
			"cases":          []any{map[string]any{"case_id": "case-0"}},
		},
	})
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	t.Cleanup(func() { _ = j.Close() })
	return j
}

func assertPreflightCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected PreflightError %q, got nil", want)
	}
	var pe *evidence.PreflightError
	if !errors.As(err, &pe) || pe.Code != want {
		t.Fatalf("expected PreflightError %q, got %T (%v)", want, err, err)
	}
}

func TestSafetyThermalAndEnvironmentAdmission(t *testing.T) {
	conditions := map[string]any{
		"ac_online": true, "governor": "powersave",
		"profile": "balanced", "epp": "balance_performance",
	}
	env := map[string]any{
		"platform": "Linux", "ac_online": true, "governor": "powersave",
		"profile": "balanced", "epp": "balance_performance",
	}
	sensors := &stubTempSensors{val: int64(115)}
	guard := NewSafetyGuard(
		map[string]any{"conditions": conditions},
		nil,
		SafetyOptions{
			Policy:        map[string]any{"interval_seconds": 1.0, "check_environment": true, "max_external_cpu_percent": nil},
			Sensors:       sensors,
			EnvironmentFn: func(context.Context) (map[string]any, error) { return deepCopyAny(env).(map[string]any), nil },
		},
	)
	if err := guard.Check(context.Background(), "boundary"); err != nil {
		t.Fatalf("high thermal should record without stopping: %v", err)
	}
	samples := asMapSlice(guard.Last()["temperature_samples"])
	if len(samples) != 1 || samples[0]["value"] != int64(115) {
		t.Fatalf("unexpected temperature samples: %#v", samples)
	}
	sensors.val = nil
	if err := guard.Check(context.Background(), "boundary"); err != nil {
		t.Fatalf("nil thermal should record without stopping: %v", err)
	}
	env["ac_online"] = false
	err := guard.Check(context.Background(), "boundary")
	assertPreflightCode(t, err, "environment_safety_condition_changed")

	// Explicit v2 admission policy that only requires governor lets ac_online pass.
	adm := EnvironmentAdmission(conditions, env, false, map[string]any{"required_fields": []string{"governor"}})
	if len(adm["blockers"].([]string)) != 0 || adm["policy_source"] != "plan" {
		t.Fatalf("unexpected v2 admission: %#v", adm)
	}
	diag := EnvironmentAdmission(conditions, env, true, nil)
	if len(diag["blockers"].([]string)) != 0 {
		t.Fatalf("diagnostic admission must clear blockers: %#v", diag)
	}
}

func TestSafetyDiskMemoryExternalCPUAndPstateJournalTrace(t *testing.T) {
	journal := openSafetyTestJournal(t, "run-safety-trace")
	sysRoot := t.TempDir()
	pstateFile := filepath.Join(sysRoot, "devices", "system", "cpu", "intel_pstate", "no_turbo")
	if err := os.MkdirAll(filepath.Dir(pstateFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pstateFile, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var tick atomic.Int64
	tick.Store(1_000_000_000)
	clock := func() int64 { return tick.Add(50_000_000) }
	diskFree := int64(10_000)
	memAvail := int64(20_000)
	extCalls := 0
	extVal := 12.0

	guard := NewSafetyGuard(
		map[string]any{"conditions": map[string]any{}},
		journal,
		SafetyOptions{
			Policy: map[string]any{
				"interval_seconds": 0.25, "check_environment": false,
				"max_external_cpu_percent": 50.0, "intel_pstate_no_turbo": int64(1),
			},
			Budget:         map[string]any{"min_disk_bytes": int64(5_000), "min_available_memory_bytes": int64(10_000)},
			SysRoot:        sysRoot,
			Sensors:        &stubTempSensors{val: int64(42)},
			DiskFreeFn:     func(string) (int64, error) { return diskFree, nil },
			MemAvailableFn: func(context.Context) (int64, error) { return memAvail, nil },
			ExternalCPUFn: func() (float64, bool, error) {
				extCalls++
				if extCalls == 1 {
					return 0, false, nil // baseline sample
				}
				return extVal, true, nil
			},
			ClockNS: clock,
		},
	)
	// 1. First boundary check takes baseline external CPU sample and passes.
	if err := guard.Check(context.Background(), "boundary"); err != nil {
		t.Fatalf("first boundary check failed: %v", err)
	}
	if extCalls != 1 || guard.Last()["external_cpu_percent"] != nil {
		t.Fatalf("expected baseline external CPU sample, calls=%d last=%#v", extCalls, guard.Last())
	}
	// 2. Second boundary check does not re-sample external CPU.
	if err := guard.Check(context.Background(), "boundary"); err != nil {
		t.Fatalf("second boundary check failed: %v", err)
	}
	if extCalls != 1 {
		t.Fatalf("boundary check after baseline should not re-sample external CPU, got %d", extCalls)
	}
	// 3. Periodic check samples external CPU and passes below threshold.
	if err := guard.Check(context.Background(), "periodic"); err != nil {
		t.Fatalf("periodic check failed: %v", err)
	}
	if extCalls != 2 || guard.Last()["external_cpu_percent"] != 12.0 {
		t.Fatalf("expected periodic external CPU 12.0, got %#v", guard.Last())
	}
	// 4. Exceeding external CPU threshold trips with observation retained.
	extVal = 75.5
	assertPreflightCode(t, guard.Check(context.Background(), "periodic"), "external_cpu_safety_threshold_reached")
	if guard.Last()["external_cpu_percent"] != 75.5 {
		t.Fatalf("expected observation recorded on threshold trip: %#v", guard.Last())
	}
	// 5. Intel pstate drift trips.
	extVal = 10.0
	if err := os.WriteFile(pstateFile, []byte("0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertPreflightCode(t, guard.Check(context.Background(), "periodic"), "intel_pstate_safety_condition_changed")
	if err := os.WriteFile(pstateFile, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 6. Disk budget breach records null observation.
	diskFree = 100
	assertPreflightCode(t, guard.Check(context.Background(), "periodic"), "disk_safety_budget_reached")
	if guard.Last() != nil {
		t.Fatalf("expected nil Last() when disk budget fails before readings, got %#v", guard.Last())
	}
	// 7. Memory budget breach records null observation.
	diskFree = 10_000
	memAvail = 100
	assertPreflightCode(t, guard.Check(context.Background(), "periodic"), "memory_safety_budget_reached")

	if err := journal.Flush(true); err != nil {
		t.Fatal(err)
	}
	rows, truncated, err := evidence.ReadJSONL(filepath.Join(journal.Dir(), "safety-checks.jsonl"), false)
	if err != nil || truncated || len(rows) != 7 {
		t.Fatalf("unexpected safety-checks.jsonl: len=%d trunc=%v err=%v", len(rows), truncated, err)
	}
	if rows[0]["definition"] != "safety_check_trace.v1" || rows[0]["trigger"] != "boundary" || rows[0]["outcome"] != "passed" {
		t.Fatalf("unexpected row 0: %#v", rows[0])
	}
	if rows[2]["trigger"] != "periodic" || rows[2]["periodic_start_gap_ns"] != nil {
		t.Fatalf("first periodic check must have nil periodic_start_gap_ns: %#v", rows[2])
	}
	if rows[3]["trigger"] != "periodic" || rows[3]["periodic_start_gap_ns"] == nil || rows[3]["outcome"] != "error" {
		t.Fatalf("second periodic check must record gap and error: %#v", rows[3])
	}
	errObj := asMap(rows[5]["error"])
	if rows[5]["observation"] != nil || errObj["type"] != "PreflightError" || errObj["reason"] != "disk_safety_budget_reached" {
		t.Fatalf("disk failure row schema mismatch: %#v", rows[5])
	}
}

func TestSafetyMonitorAsyncTripAndRaceCleanStop(t *testing.T) {
	journal := openSafetyTestJournal(t, "run-safety-mon")
	var checks atomic.Int32
	var tripCount atomic.Int32
	tripCh := make(chan error, 4)

	guard := NewSafetyGuard(
		map[string]any{"conditions": map[string]any{}},
		journal,
		SafetyOptions{
			Policy:  map[string]any{"interval_seconds": 0.005, "check_environment": false, "max_external_cpu_percent": nil},
			Sensors: &stubTempSensors{val: int64(50)},
			GuardFn: func(context.Context, bool) error {
				if checks.Add(1) >= 3 {
					return &evidence.PreflightError{Code: "disk_safety_budget_reached"}
				}
				return nil
			},
		},
	)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	guard.StartMonitor(ctx, func(err error) {
		tripCount.Add(1)
		tripCh <- err
	})

	// Concurrently exercise boundary checks and Last() reads under -race.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 5; i++ {
			_ = guard.Last()
			time.Sleep(time.Millisecond)
		}
	}()

	select {
	case err := <-tripCh:
		assertPreflightCode(t, err, "disk_safety_budget_reached")
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for monitor trip")
	}
	guard.Stop()
	guard.Stop() // idempotent
	wg.Wait()

	if tripCount.Load() != 1 {
		t.Fatalf("expected exactly one onTrip callback, got %d", tripCount.Load())
	}

	// Non-PreflightError is mapped to runtime_safety_check_failed.
	tripCh2 := make(chan error, 1)
	mon := NewSafetyMonitor(5*time.Millisecond, func(context.Context) error {
		return errors.New("sensor io boom")
	}, func(err error) {
		tripCh2 <- err
	})
	mon.Start(context.Background())
	select {
	case err := <-tripCh2:
		assertPreflightCode(t, err, "runtime_safety_check_failed")
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for runtime_safety_check_failed")
	}
	mon.Stop()

	// Context cancellation stops monitor without tripping.
	var cancelTrips atomic.Int32
	cCtx, cCancel := context.WithCancel(context.Background())
	mon2 := NewSafetyMonitor(50*time.Millisecond, func(context.Context) error { return nil }, func(error) {
		cancelTrips.Add(1)
	})
	mon2.Start(cCtx)
	cCancel()
	mon2.Stop()
	if cancelTrips.Load() != 0 {
		t.Fatalf("context cancel must not trip monitor, got %d", cancelTrips.Load())
	}
}
