package runtime

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
		map[string]any{"conditions": conditions}, nil,
		SafetyOptions{
			Policy:        map[string]any{"interval_seconds": 1.0, "check_environment": true, "max_external_cpu_percent": nil},
			Sensors:       sensors,
			EnvironmentFn: func(context.Context) (map[string]any, error) { return deepCopyAny(env).(map[string]any), nil },
		},
	)
	if err := guard.Check(context.Background(), "boundary"); err != nil {
		t.Fatalf("high thermal should record without stopping: %v", err)
	}
	if samples := asMapSlice(guard.Last()["temperature_samples"]); len(samples) != 1 || samples[0]["value"] != int64(115) {
		t.Fatalf("unexpected temperature samples: %#v", samples)
	}
	sensors.val = nil
	if err := guard.Check(context.Background(), "boundary"); err != nil {
		t.Fatalf("nil thermal should record without stopping: %v", err)
	}
	env["ac_online"] = false
	assertPreflightCode(t, guard.Check(context.Background(), "boundary"), "environment_safety_condition_changed")

	adm := EnvironmentAdmission(conditions, env, false, map[string]any{"required_fields": []string{"governor"}})
	if len(adm["blockers"].([]string)) != 0 || adm["policy_source"] != "plan" {
		t.Fatalf("unexpected v2 admission: %#v", adm)
	}
	if diag := EnvironmentAdmission(conditions, env, true, nil); len(diag["blockers"].([]string)) != 0 {
		t.Fatalf("diagnostic admission must clear blockers: %#v", diag)
	}
}

func TestSafetyGuardReusesStartupEnvConstants(t *testing.T) {
	journal := openMinimalTestJournal(t, "", "safety-envconsts", "", nil)
	cfg := map[string]any{
		"conditions": map[string]any{"ac_online": true, "governor": "powersave", "profile": "balanced", "epp": "balance_performance"},
		"output":     map[string]any{"min_disk_bytes": int64(1), "min_available_memory_bytes": int64(1)},
	}
	startEnv := map[string]any{
		"platform": "Linux", "ac_online": true, "governor": "powersave",
		"profile": "balanced", "epp": "balance_performance",
		"cpu_count": int64(16), "cpu_model": "synthetic-cpu",
		"mem_total_bytes": int64(64 * 1024 * 1024 * 1024), "mem_available_bytes": int64(32 * 1024 * 1024 * 1024),
	}
	var receivedConsts []map[string]any
	sg := NewSafetyGuard(cfg, journal, SafetyOptions{
		Policy: map[string]any{"check_environment": true}, StartEnvironment: startEnv,
		DiskPath:   t.TempDir(),
		DiskFreeFn: func(string) (int64, error) { return 10 * 1024 * 1024 * 1024, nil },
		EnvironmentWithConst: func(_ context.Context, consts map[string]any) (map[string]any, error) {
			receivedConsts = append(receivedConsts, consts)
			return map[string]any{
				"platform": "Linux", "ac_online": true, "governor": "powersave",
				"profile": "balanced", "epp": "balance_performance",
				"mem_available_bytes": int64(32 * 1024 * 1024 * 1024),
			}, nil
		},
	})
	for i := 0; i < 3; i++ {
		if err := sg.Check(context.Background(), "boundary"); err != nil {
			t.Fatalf("Check #%d: %v", i, err)
		}
	}
	if len(receivedConsts) != 3 {
		t.Fatalf("EnvironmentWithConst called %d times, want 3", len(receivedConsts))
	}
	for i, c := range receivedConsts {
		if c == nil || c["cpu_model"] != "synthetic-cpu" {
			t.Fatalf("call %d did not reuse startup envConsts: %+v", i, c)
		}
	}
}

func TestSafetyDiskMemoryExternalCPUAndPstateJournalTrace(t *testing.T) {
	journal := openMinimalTestJournal(t, "", "run-safety-trace", "", nil)
	sysRoot := t.TempDir()
	pstateFile := filepath.Join(sysRoot, "devices", "system", "cpu", "intel_pstate", "no_turbo")
	_ = os.MkdirAll(filepath.Dir(pstateFile), 0o755)
	_ = os.WriteFile(pstateFile, []byte("1\n"), 0o644)

	var tick atomic.Int64
	tick.Store(1_000_000_000)
	diskFree, memAvail, extCalls, extVal := int64(10_000), int64(20_000), 0, 12.0

	guard := NewSafetyGuard(
		map[string]any{"conditions": map[string]any{}}, journal,
		SafetyOptions{
			Policy:         map[string]any{"interval_seconds": 0.25, "check_environment": false, "max_external_cpu_percent": 50.0, "intel_pstate_no_turbo": int64(1)},
			Budget:         map[string]any{"min_disk_bytes": int64(5_000), "min_available_memory_bytes": int64(10_000)},
			SysRoot:        sysRoot,
			Sensors:        &stubTempSensors{val: int64(42)},
			DiskFreeFn:     func(string) (int64, error) { return diskFree, nil },
			MemAvailableFn: func(context.Context) (int64, error) { return memAvail, nil },
			ExternalCPUFn: func() (float64, bool, error) {
				extCalls++
				if extCalls == 1 {
					return 0, false, nil
				}
				return extVal, true, nil
			},
			ClockNS: func() int64 { return tick.Add(50_000_000) },
		},
	)
	if err := guard.Check(context.Background(), "boundary"); err != nil || extCalls != 1 || guard.Last()["external_cpu_percent"] != nil {
		t.Fatalf("first boundary check failed: err=%v calls=%d last=%#v", err, extCalls, guard.Last())
	}
	if err := guard.Check(context.Background(), "boundary"); err != nil || extCalls != 1 {
		t.Fatalf("second boundary check should not re-sample external CPU: err=%v calls=%d", err, extCalls)
	}
	if err := guard.Check(context.Background(), "periodic"); err != nil || extCalls != 2 || guard.Last()["external_cpu_percent"] != 12.0 {
		t.Fatalf("periodic check failed: err=%v calls=%d last=%#v", err, extCalls, guard.Last())
	}
	extVal = 75.5
	assertPreflightCode(t, guard.Check(context.Background(), "periodic"), "external_cpu_safety_threshold_reached")
	if guard.Last()["external_cpu_percent"] != 75.5 {
		t.Fatalf("expected observation recorded on threshold trip: %#v", guard.Last())
	}
	extVal = 10.0
	_ = os.WriteFile(pstateFile, []byte("0\n"), 0o644)
	assertPreflightCode(t, guard.Check(context.Background(), "periodic"), "intel_pstate_safety_condition_changed")
	_ = os.WriteFile(pstateFile, []byte("1\n"), 0o644)

	diskFree = 100
	assertPreflightCode(t, guard.Check(context.Background(), "periodic"), "disk_safety_budget_reached")
	if guard.Last() != nil {
		t.Fatalf("expected nil Last() when disk budget fails before readings: %#v", guard.Last())
	}
	diskFree, memAvail = 10_000, 100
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
	if rows[2]["trigger"] != "periodic" || rows[2]["periodic_start_gap_ns"] != nil || rows[3]["periodic_start_gap_ns"] == nil {
		t.Fatalf("unexpected periodic gap rows: row2=%#v row3=%#v", rows[2], rows[3])
	}
	errObj := asMap(rows[5]["error"])
	if rows[5]["observation"] != nil || errObj["type"] != "PreflightError" || errObj["reason"] != "disk_safety_budget_reached" {
		t.Fatalf("disk failure row schema mismatch: %#v", rows[5])
	}
}

func TestSafetyMonitorAsyncTripAndRaceCleanStop(t *testing.T) {
	journal := openMinimalTestJournal(t, "", "run-safety-mon", "", nil)
	var checks, tripCount atomic.Int32
	tripCh := make(chan error, 4)

	guard := NewSafetyGuard(
		map[string]any{"conditions": map[string]any{}}, journal,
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
	guard.Stop()
	wg.Wait()
	if tripCount.Load() != 1 {
		t.Fatalf("expected exactly one onTrip callback, got %d", tripCount.Load())
	}

	tripCh2 := make(chan error, 1)
	mon := NewSafetyMonitor(5*time.Millisecond, func(context.Context) error { return errors.New("sensor io boom") }, func(err error) { tripCh2 <- err })
	mon.Start(context.Background())
	select {
	case err := <-tripCh2:
		assertPreflightCode(t, err, "runtime_safety_check_failed")
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for runtime_safety_check_failed")
	}
	mon.Stop()

	var cancelTrips atomic.Int32
	cCtx, cCancel := context.WithCancel(context.Background())
	mon2 := NewSafetyMonitor(50*time.Millisecond, func(context.Context) error { return nil }, func(error) { cancelTrips.Add(1) })
	mon2.Start(cCtx)
	cCancel()
	mon2.Stop()
	if cancelTrips.Load() != 0 {
		t.Fatalf("context cancel must not trip monitor, got %d", cancelTrips.Load())
	}
}
