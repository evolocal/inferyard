package core

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"inferyard/internal/bundles"
)

func saveTestSweep(t *testing.T, s *Service, rec *SweepRecord) {
	t.Helper()
	if err := s.saveSweep(rec); err != nil {
		t.Fatalf("saveSweep: %+v", err)
	}
}

func stubSweepMemoryReclaimClock(t *testing.T, timeout, poll time.Duration) *time.Time {
	t.Helper()
	origTimeout, origPoll, origNow, origWait := sweepMemoryReclaimTimeout, sweepMemoryReclaimPoll, sweepMemoryReclaimNow, sweepMemoryReclaimWait
	now := time.Unix(1000, 0)
	sweepMemoryReclaimTimeout, sweepMemoryReclaimPoll = timeout, poll
	sweepMemoryReclaimNow = func() time.Time { return now }
	sweepMemoryReclaimWait = func(ctx context.Context, d time.Duration) bool {
		if ctx.Err() != nil {
			return false
		}
		now = now.Add(d)
		return true
	}
	t.Cleanup(func() {
		sweepMemoryReclaimTimeout, sweepMemoryReclaimPoll, sweepMemoryReclaimNow, sweepMemoryReclaimWait = origTimeout, origPoll, origNow, origWait
	})
	return &now
}

type localSmokeSweepTarget struct {
	*fakeSweepTarget
	local bool
}

func (t *localSmokeSweepTarget) sweepTargetLocal() bool { return t.local }

type scriptedStartSweepTarget struct {
	*fakeSweepTarget
	errs    []*ApiError
	calls   int
	onStart func(call int)
}

func (f *scriptedStartSweepTarget) StartService(_ context.Context, _ string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	f.calls++
	if f.onStart != nil {
		f.onStart(f.calls)
	}
	if f.calls <= len(f.errs) && f.errs[f.calls-1] != nil {
		return EngineState{}, nil, f.errs[f.calls-1]
	}
	f.lastStartServiceReq = clone(req)
	return EngineState{ServiceID: "svc-sweep", State: "running", ModelName: req.Model, EngineName: req.Engine, Endpoint: "http://127.0.0.1:18080"}, []string{"llama-server"}, nil
}

func insufficientMemoryErr() *ApiError {
	return &ApiError{Code: "insufficient_memory", Message: "insufficient memory"}
}

func TestSweepEnsureSmokeBundleMaterializesOnDemand(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	target := filepath.Join(ws, "bundles", SweepSmokeBundle+".json")
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("expected zh-smoke.json to be absent before sweep, err=%v", err)
	}
	if err := s.ensureSweepSmokeBundle(); err != nil {
		t.Fatalf("ensureSweepSmokeBundle: %+v", err)
	}
	want, err := bundles.BundleBytes(SweepSmokeBundle)
	if err != nil {
		t.Fatalf("BundleBytes: %v", err)
	}
	got, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("materialized smoke bundle mismatch: err=%v len(got)=%d len(want)=%d", err, len(got), len(want))
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatalf("stat materialized smoke bundle: %v", err)
	}
	if runtime.GOOS == "windows" {
		if info.Mode().Perm()&0o200 == 0 {
			t.Fatalf("expected writable file mode on windows, got info=%+v", info)
		}
	} else if info.Mode().Perm() != 0o644 {
		t.Fatalf("expected mode 0644, got info=%+v err=%v", info, err)
	}

	custom := []byte(`{"custom":true}`)
	mustWriteFile(t, target, custom, 0o644)
	if err := s.ensureSweepSmokeBundle(); err != nil {
		t.Fatalf("ensureSweepSmokeBundle(existing): %+v", err)
	}
	if got, err := os.ReadFile(target); err != nil || !bytes.Equal(got, custom) {
		t.Fatalf("existing smoke bundle must be preserved, got=%q err=%v", got, err)
	}
}

func TestSweepRunItemMaterializesSmokeBundleForLocalTarget(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	baseReq := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	rec := &SweepRecord{
		SchemaVersion: sweepSchemaVersion, ID: "sweep-smoke-materialize", NodeID: LocalNodeID, State: SweepStateRunning,
		CreatedAt: now(), UpdatedAt: now(), Family: "llama-cpp", Bundle: "zh-core",
		Base: baseReq, Hardware: SweepHardware{Hardware: json.RawMessage(`{"cpu":"test"}`)},
		SmokeEnabled: true, SmokeMinPassRate: 0.8,
		Items: []SweepItem{{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemPending, Request: baseReq}}},
	}
	saveTestSweep(t, s, rec)
	tgt := &localSmokeSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true, smokePassRate: 0.95, runPassRate: 0.92, decodeTPS: 50}, local: true}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if out := s.runSweepItem(ctx, tgt, rec, 0); out != sweepItemNext || rec.Items[0].Status != SweepItemDone {
		t.Fatalf("expected done sweep item, out=%v item=%+v", out, rec.Items[0])
	}
	want, err := bundles.BundleBytes(SweepSmokeBundle)
	if err != nil {
		t.Fatalf("BundleBytes: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(ws, "bundles", SweepSmokeBundle+".json")); err != nil || !bytes.Equal(got, want) {
		t.Fatalf("smoke bundle was not materialized during local sweep stage: err=%v", err)
	}
}

func TestSweepStartServiceRetriesInsufficientMemory(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	req := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}

	t.Run("success after retries", func(t *testing.T) {
		stubSweepMemoryReclaimClock(t, 30*time.Second, 500*time.Millisecond)
		tgt := &scriptedStartSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true}, errs: []*ApiError{insufficientMemoryErr(), insufficientMemoryErr(), nil}}
		svc, command, err := s.startSweepServiceWithMemoryWait(context.Background(), tgt, "sweep-retry", req)
		if err != nil || svc.ServiceID != "svc-sweep" || len(command) == 0 || tgt.calls != 3 {
			t.Fatalf("expected success on third attempt, svc=%+v command=%v err=%+v calls=%d", svc, command, err, tgt.calls)
		}
	})

	t.Run("timeout returns insufficient_memory", func(t *testing.T) {
		stubSweepMemoryReclaimClock(t, 2*time.Second, time.Second)
		tgt := &scriptedStartSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true}, errs: []*ApiError{insufficientMemoryErr(), insufficientMemoryErr(), insufficientMemoryErr(), nil}}
		_, _, err := s.startSweepServiceWithMemoryWait(context.Background(), tgt, "sweep-timeout", req)
		if err == nil || err.Code != "insufficient_memory" || tgt.calls != 3 {
			t.Fatalf("expected insufficient_memory after bound, err=%+v calls=%d", err, tgt.calls)
		}
	})

	t.Run("ctx cancellation aborts wait", func(t *testing.T) {
		stubSweepMemoryReclaimClock(t, 30*time.Second, 500*time.Millisecond)
		ctx, cancel := context.WithCancel(context.Background())
		tgt := &scriptedStartSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true}, errs: []*ApiError{insufficientMemoryErr()}, onStart: func(int) { cancel() }}
		_, _, err := s.startSweepServiceWithMemoryWait(ctx, tgt, "sweep-cancel", req)
		if err == nil || err.Code != "cancelled" || tgt.calls != 1 {
			t.Fatalf("expected cancelled on first failed attempt, err=%+v calls=%d", err, tgt.calls)
		}
	})
}

func TestSweepRunItemWaitsForMemoryReclaim(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	baseReq := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}

	t.Run("candidate starts after transient insufficient_memory", func(t *testing.T) {
		stubSweepMemoryReclaimClock(t, 30*time.Second, 500*time.Millisecond)
		rec := &SweepRecord{
			SchemaVersion: sweepSchemaVersion, ID: "sweep-memory-retry", NodeID: LocalNodeID, State: SweepStateRunning,
			CreatedAt: now(), UpdatedAt: now(), Family: "llama-cpp", Bundle: "zh-core",
			Base: baseReq, Hardware: SweepHardware{Hardware: json.RawMessage(`{"cpu":"test"}`)},
			Items: []SweepItem{{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemPending, Request: baseReq}}},
		}
		saveTestSweep(t, s, rec)
		tgt := &scriptedStartSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true, runPassRate: 0.92, decodeTPS: 50}, errs: []*ApiError{insufficientMemoryErr(), insufficientMemoryErr(), nil}}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if out := s.runSweepItem(ctx, tgt, rec, 0); out != sweepItemNext || rec.Items[0].Status != SweepItemDone || tgt.calls != 3 {
			t.Fatalf("expected candidate done after retry, out=%v item=%+v calls=%d", out, rec.Items[0], tgt.calls)
		}
	})

	t.Run("cancellation during memory wait is not recorded as failed", func(t *testing.T) {
		stubSweepMemoryReclaimClock(t, 30*time.Second, 500*time.Millisecond)
		ctx, cancel := context.WithCancel(context.Background())
		sweepMemoryReclaimWait = func(context.Context, time.Duration) bool {
			cancel()
			return false
		}
		rec := &SweepRecord{
			SchemaVersion: sweepSchemaVersion, ID: "sweep-memory-cancel", NodeID: LocalNodeID, State: SweepStateRunning,
			CreatedAt: now(), UpdatedAt: now(), Family: "llama-cpp", Bundle: "zh-core",
			Base: baseReq, Hardware: SweepHardware{Hardware: json.RawMessage(`{"cpu":"test"}`)},
			Items: []SweepItem{{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemPending, Request: baseReq}}},
		}
		saveTestSweep(t, s, rec)
		tgt := &scriptedStartSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true}, errs: []*ApiError{insufficientMemoryErr()}}
		if out := s.runSweepItem(ctx, tgt, rec, 0); out != sweepItemCancelled || rec.Items[0].Status == SweepItemFailed || rec.Items[0].Error != nil || tgt.calls != 1 {
			t.Fatalf("expected cancelled without failed item, out=%v item=%+v calls=%d", out, rec.Items[0], tgt.calls)
		}
		saved, apiErr := s.readSweepByID(rec.ID)
		if apiErr != nil || saved.Items[0].Status == SweepItemFailed || saved.Items[0].Error != nil {
			t.Fatalf("persisted item must remain resumable, saved=%+v err=%+v", saved.Items[0], apiErr)
		}
	})

	t.Run("persistent insufficiency fails candidate", func(t *testing.T) {
		stubSweepMemoryReclaimClock(t, 2*time.Second, time.Second)
		rec := &SweepRecord{
			SchemaVersion: sweepSchemaVersion, ID: "sweep-memory-timeout", NodeID: LocalNodeID, State: SweepStateRunning,
			CreatedAt: now(), UpdatedAt: now(), Family: "llama-cpp", Bundle: "zh-core",
			Base: baseReq, Hardware: SweepHardware{Hardware: json.RawMessage(`{"cpu":"test"}`)},
			Items: []SweepItem{{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemPending, Request: baseReq}}},
		}
		saveTestSweep(t, s, rec)
		tgt := &scriptedStartSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true}, errs: []*ApiError{insufficientMemoryErr(), insufficientMemoryErr(), insufficientMemoryErr(), insufficientMemoryErr()}}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if out := s.runSweepItem(ctx, tgt, rec, 0); out != sweepItemNext || rec.Items[0].Status != SweepItemFailed || rec.Items[0].Error == nil || rec.Items[0].Error.Code != "insufficient_memory" || tgt.calls != 3 {
			t.Fatalf("expected insufficient_memory failure, out=%v item=%+v calls=%d", out, rec.Items[0], tgt.calls)
		}
	})
}
