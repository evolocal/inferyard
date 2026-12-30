package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"inferyard/internal/bundles"
	"inferyard/internal/catalog"
	"inferyard/internal/hostlock"
	"inferyard/internal/modelguard"
	"inferyard/internal/platforms"
	"inferyard/internal/preflight"
	"inferyard/studio/internal/inferyard"
)

func TestPropG07SweepMemoryReclaimEventsAndBusWake(t *testing.T) {
	relevant := []string{"engine.state", "services.state", "service.exited", "services.memory", "device.updated", "node.updated", "node.service.updated", "node.service.exited"}
	unrelated := []string{"chat.updated", "download.progress", "run.progress", "sweep.updated", "settings.updated"}

	rapid.Check(t, func(rt *rapid.T) {
		incDevMem := rapid.Bool().Draw(rt, "inc_dev")
		relEv := rapid.SampledFrom(relevant).Draw(rt, "rel_ev")
		unrelEv := rapid.SampledFrom(unrelated).Draw(rt, "unrel_ev")
		if !isSweepMemoryReclaimEvent(relEv, incDevMem) || isSweepMemoryReclaimEvent(unrelEv, incDevMem) || isSweepMemoryReclaimEvent("device.memory", incDevMem) != incDevMem {
			rt.Fatalf("isSweepMemoryReclaimEvent mismatch for rel=%q unrel=%q inc=%v", relEv, unrelEv, incDevMem)
		}

		s := &Service{Bus: NewEventBus()}
		_, unsub, cursor := s.Bus.Subscribe()
		defer unsub()
		for i := range rapid.IntRange(1, 5).Draw(rt, "n_unrel") {
			_ = s.Bus.Publish(unrelated[i%len(unrelated)], map[string]any{"i": i})
		}
		if s.consumeSweepMemoryReclaimEvents(&cursor, incDevMem) {
			rt.Fatal("unrelated events triggered reclaim wakeup")
		}
		_ = s.Bus.Publish("device.memory", map[string]any{"self": true})
		if s.consumeSweepMemoryReclaimEvents(&cursor, incDevMem) != incDevMem {
			rt.Fatalf("device.memory consume mismatch for inc=%v", incDevMem)
		}
		_ = s.Bus.Publish(relEv, map[string]any{"ok": true})
		if !s.consumeSweepMemoryReclaimEvents(&cursor, false) || s.consumeSweepMemoryReclaimEvents(&cursor, true) {
			rt.Fatalf("relevant event %q wakeup or cursor advance failed", relEv)
		}
		for i := range 300 {
			_ = s.Bus.Publish(unrelEv, map[string]any{"flood": i})
		}
		var staleCursor uint64 = 1
		if !s.consumeSweepMemoryReclaimEvents(&staleCursor, false) {
			rt.Fatal("truncated ring cursor must trigger conservative wakeup")
		}
	})
}

func TestPropG18EngineFailureAndURLEvalPreflightHardBlocks(t *testing.T) {
	dir := t.TempDir()
	s := newTestService(t, initTestWorkspace(t))
	t.Cleanup(SetTestLocalDiskFreeBytes(func(string) *int64 { return ptr(int64(500 * catalog.GiB)) }))
	origMemFn := sampleHostAvailableMemoryBytesFunc
	t.Cleanup(func() { sampleHostAvailableMemoryBytesFunc = origMemFn })

	rapid.Check(t, func(rt *rapid.T) {
		lowMem := rapid.Bool().Draw(rt, "low_mem")
		if lowMem {
			sampleHostAvailableMemoryBytesFunc = func() (int64, bool) { return platforms.MinAvailableMemoryBytes / 2, true }
		} else {
			sampleHostAvailableMemoryBytesFunc = func() (int64, bool) { return int64(16 * catalog.GiB), true }
		}

		lp := filepath.Join(dir, "trial.log")
		switch rapid.IntRange(0, 3).Draw(rt, "fail_mode") {
		case 0:
			propWriteFile(rt, lp, []byte("boot\n"), 0o600)
			if e := classifyEngineMonitorFailure(137, "", lp, "", false, false); e.Code != "engine_oom" || e.Details["exit_hint"] != ExitHintOOM {
				rt.Fatalf("exit 137 must classify engine_oom: %+v", e)
			}
		case 1:
			oomLine := rapid.SampledFrom([]string{"RuntimeError: CUDA out of memory", "kIOGPUCommandBufferErrorOutOfMemory while encoding Metal buffer", "ValueError: No available memory for the cache blocks"}).Draw(rt, "oom_line")
			propWriteFile(rt, lp, []byte("boot\n"+oomLine+"\n"), 0o600)
			if e := classifyEngineMonitorFailure(1, "", lp, "", false, false); e.Code != "engine_oom" || e.Details["exit_hint"] != ExitHintOOM {
				rt.Fatalf("OOM log %q must classify engine_oom: %+v", oomLine, e)
			}
		case 2:
			detail := rapid.StringMatching(`[a-z0-9]{4,16}`).Draw(rt, "preload")
			propWriteFile(rt, lp, []byte("load\n"), 0o600)
			if e := classifyEngineMonitorFailure(0, "", lp, detail, false, false); e.Code != "model_preload_failed" || e.Details["preload_failures"] != detail {
				rt.Fatalf("preload mismatch: %+v", e)
			}
		default:
			propWriteFile(rt, lp, []byte("start\n"), 0o600)
			e := classifyEngineMonitorFailure(0, "", lp, "", true, false)
			gotLow := e.Details["exit_hint"] == ExitHintOOM && e.Details["low_memory_pressure"] == true
			if e.Code != "engine_start_timeout" || gotLow != lowMem {
				rt.Fatalf("lowMem=%v timeout mismatch: %+v", lowMem, e)
			}
		}

		allowUnsafe, forceMem := rapid.Bool().Draw(rt, "allow_unsafe"), rapid.Bool().Draw(rt, "force_mem")
		actMode := rapid.SampledFrom([]string{"eval", "download", "run"}).Draw(rt, "act_mode")
		blockKind := rapid.IntRange(0, 2).Draw(rt, "hard_block")
		s.withLock(func() {
			s.deviceGeneration++
			if blockKind == 2 {
				rawLinux, _ := json.Marshal(map[string]any{"hardware": map[string]any{"platform": "Linux", "memory_total_bytes": int64(64 * catalog.GiB), "memory_available_bytes": int64(50 * catalog.GiB)}})
				s.device.Snapshot = rawLinux
			} else {
				s.device.Snapshot = propMacSnapshot(64, 48)
			}
		})
		ins := inferyard.ModelInspectResult{
			Engine:   inferyard.ModelInspectEngine{Family: "llama-cpp"},
			Security: modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true},
			Variants: []inferyard.ModelInspectVariant{{ID: "v1", Label: "Q4", Kind: "gguf", Bytes: 8 * catalog.GiB, DiskOK: true, Fit: "optimal", EngineFamily: "llama-cpp"}},
		}
		wantReason := preflight.ReasonSecurityBlocked
		switch blockKind {
		case 0:
			ins.Security = modelguard.Report{Verdict: modelguard.VerdictBlock, CanOverride: false, Findings: []modelguard.Finding{{Code: "advisory_blocked_repo", Severity: modelguard.VerdictBlock, AdvisoryID: "ADV-1"}}}
		case 1:
			ins.Variants[0].DiskOK, wantReason = false, preflight.ReasonInsufficientDisk
		default:
			ins.Variants[0].Kind, ins.Variants[0].EngineFamily, ins.Engine.Family, wantReason = "directory", "mlx-lm", "mlx-lm", preflight.ReasonPlatformUnsupported
		}
		if v := s.EvaluateURLEvalVerdict(LocalNodeID, ins, ins.Variants[0], actMode, 8192, allowUnsafe, forceMem); v.Level != preflight.LevelHardBlock || v.CanOverride || v.PrimaryReason != wantReason {
			rt.Fatalf("hard block kind=%d overridable/wrong: %+v", blockKind, v)
		}
	})
}

func TestPropG27CleanWorkspaceMapsHostStateDirty(t *testing.T) {
	ws := initTestWorkspace(t)
	lockDir := t.TempDir()
	t.Setenv("INFERYARD_HOST_LOCK_DIR", lockDir)
	s := newTestService(t, ws)
	lockPath := filepath.Join(lockDir, hostlock.LockFileName)
	statePath := filepath.Join(lockDir, hostlock.StateFileName)

	rapid.Check(t, func(rt *rapid.T) {
		_ = os.Remove(statePath)
		runID := "dirty-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "run_id")
		lk, err := hostlock.Acquire(lockPath, statePath)
		if err != nil {
			rt.Fatalf("Acquire: %v", err)
		}
		if _, err := lk.MarkDirty(runID, "http://127.0.0.1:8080", rapid.Int64Range(100, 99999).Draw(rt, "pid"), rapid.Int64Range(1, 999999).Draw(rt, "ticks"), "req-1", "run"); err != nil {
			_ = lk.Release()
			rt.Fatalf("MarkDirty: %v", err)
		}
		if err := lk.Release(); err != nil {
			rt.Fatalf("Release: %v", err)
		}
		if _, apiErr := s.CleanWorkspaceArtifacts(); apiErr == nil || apiErr.Code != "host_lock_dirty" {
			rt.Fatalf("dirty run %q: got %+v, want host_lock_dirty", runID, apiErr)
		}
	})
}

func TestPropG37ConcurrentDeviceRefreshPreservesHostMemory(t *testing.T) {
	var availGiB, liveAvailGiB atomic.Int64
	var gate atomic.Pointer[chan struct{}]
	entered := make(chan struct{}, 8)
	t.Cleanup(SetTestInspectDevice(func(ctx context.Context, _ platforms.InspectDeviceOptions) (*platforms.DeviceCheckExecution, error) {
		if ch := gate.Load(); ch != nil {
			entered <- struct{}{}
			select {
			case <-*ch:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		return &platforms.DeviceCheckExecution{
			ExitCode: 0, Status: "inspected", Completeness: "complete", Limitations: []string{},
			Details: map[string]any{
				"kind": platforms.PreflightKind, "models": []any{}, "recommendation": map[string]any{}, "platform_capabilities": map[string]any{},
				"hardware": map[string]any{"os": "darwin", "arch": "arm64", "cpu_model": "Apple M4", "logical_cpus": 10, "apple_silicon": true, "memory_total_bytes": int64(64) << 30, "memory_available_bytes": availGiB.Load() << 30},
			},
		}, nil
	}))
	t.Cleanup(SetTestHostAvailableMemoryBytes(func() (int64, bool) { return liveAvailGiB.Load() << 30, true }))

	availGiB.Store(32)
	liveAvailGiB.Store(6)
	s := newTestService(t, initTestWorkspace(t))
	waitIdle := func() DeviceResponse {
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			if dev := s.Device(); !dev.Refreshing && len(dev.Snapshot) > 0 {
				return dev
			}
		}
		t.Fatal("timed out waiting for device idle")
		return DeviceResponse{}
	}
	waitIdle()

	rapid.Check(t, func(rt *rapid.T) {
		staleFree := int64(rapid.IntRange(20, 50).Draw(rt, "stale_gb"))
		freshFree := int64(rapid.IntRange(2, 18).Draw(rt, "fresh_gb"))
		availGiB.Store(staleFree)
		liveAvailGiB.Store(freshFree)
		release := make(chan struct{})
		gate.Store(&release)
		if err := s.RefreshDevice(); err != nil {
			rt.Fatalf("RefreshDevice: %+v", err)
		}
		select {
		case <-entered:
		case <-time.After(3 * time.Second):
			rt.Fatal("timed out waiting for inspectDevice")
		}
		if !s.RefreshHostMemorySnapshot() {
			rt.Fatal("RefreshHostMemorySnapshot returned false")
		}
		close(release)
		gate.Store(nil)
		dev := waitIdle()
		hw := cachedHardwareMemoryBudget(dev.Snapshot, false)
		if hw.SnapshotFreeGB < float64(freshFree)-0.2 || hw.SnapshotFreeGB > float64(freshFree)+0.2 || dev.HostMemoryCapturedAt == nil {
			rt.Fatalf("clobbered fresh %d GiB with stale %d GiB: free=%.2f capAt=%v", freshFree, staleFree, hw.SnapshotFreeGB, dev.HostMemoryCapturedAt)
		}
	})
}

func TestPropG37PatchAndMergeSnapshotHostMemory(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		total := rapid.Int64Range(1<<30, 256<<30).Draw(rt, "total")
		nested := rapid.Bool().Draw(rt, "nested")
		tag := rapid.StringMatching(`[a-z0-9]{2,10}`).Draw(rt, "tag")
		inner := map[string]any{"memory_total_bytes": total, "memory_available_bytes": total / 2, "tag": tag}
		base := inner
		if nested {
			base = map[string]any{"hardware": inner, "top": tag}
		}
		raw, _ := json.Marshal(base)

		validAvail := rapid.Int64Range(0, total).Draw(rt, "avail")
		patched, ok := patchSnapshotHostAvailableMemory(raw, validAvail)
		if !ok {
			rt.Fatalf("patch failed for avail=%d <= total=%d", validAvail, total)
		}
		var doc map[string]any
		_ = json.Unmarshal(patched, &doc)
		target := doc
		if nested {
			if doc["top"] != tag {
				rt.Fatalf("top sibling lost: %+v", doc)
			}
			target = doc["hardware"].(map[string]any)
		}
		if target["tag"] != tag || int64(target["memory_available_bytes"].(float64)) != validAvail {
			rt.Fatalf("patched mismatch: %+v", target)
		}
		if _, okOver := patchSnapshotHostAvailableMemory(raw, total+rapid.Int64Range(1, 1<<30).Draw(rt, "over")); okOver {
			rt.Fatal("avail > total accepted")
		}
		if _, okBad := patchSnapshotHostAvailableMemory(json.RawMessage(`{bad`), validAvail); okBad {
			rt.Fatal("invalid JSON accepted")
		}
		ts := "2026-12-27T00:00:00Z"
		preserve := rapid.Bool().Draw(rt, "preserve")
		merged, mergedAt := mergeDeviceRefreshSnapshot(raw, preserve, validAvail, &ts)
		if preserve && (mergedAt == nil || *mergedAt != ts || !bytes.Equal(merged, patched)) {
			rt.Fatalf("preserve=true mismatch: at=%v", mergedAt)
		}
		if !preserve && (mergedAt != nil || !bytes.Equal(merged, raw)) {
			rt.Fatal("preserve=false mutated snapshot or kept capturedAt")
		}
	})
}

func TestPropG45SelectDefaultModelScalesContextAbove8K(t *testing.T) {
	capAt := "2026-12-27T00:00:00Z"
	rapid.Check(t, func(rt *rapid.T) {
		m := ModelAsset{
			Name: "small-8b.gguf", Format: "gguf", Available: true,
			SizeBytes:     ptr(int64(rapid.IntRange(3, 6).Draw(rt, "sz_gb")) * catalog.GiB),
			ContextLength: ptr(int64(131072)), BlockCount: ptr(int64(32)), HeadCountKV: ptr(int64(8)), HeadDim: ptr(int64(128)),
		}
		sel := SelectDefaultModelForEngine([]ModelAsset{m}, EngineAsset{Name: "llama-cpp", Family: "llama-cpp", IsDefault: true}, DefaultModelSelectOptions{
			Snapshot: propMacSnapshot(64, 56), CapturedAt: &capAt,
		})
		_, _, est8k, _ := EstimateModelAssetMemory(m, "llama-cpp", 8192, 1.0)
		if !sel.Found || sel.Assessment.Hardware.EstimatedGB <= est8k {
			rt.Fatalf("default context must scale above 8192 on 64 GiB Mac (est=%.2f vs 8k=%.2f)", sel.Assessment.Hardware.EstimatedGB, est8k)
		}
	})
}

func TestPropG45ContextSizingAndAgentReadiness(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := ModelAsset{
			Name: "small-8b.gguf", Format: "gguf", Available: true,
			SizeBytes:     ptr(int64(rapid.IntRange(3, 6).Draw(rt, "sz_gb")) * catalog.GiB),
			ContextLength: ptr(int64(131072)), BlockCount: ptr(int64(32)), HeadCountKV: ptr(int64(8)), HeadDim: ptr(int64(128)),
		}
		smallB := float64(rapid.IntRange(8, 24).Draw(rt, "small_b"))
		largeB := smallB + float64(rapid.IntRange(16, 64).Draw(rt, "delta_b"))
		mMax := rapid.SampledFrom([]int64{4096, 8192, 32768, 65536, 131072}).Draw(rt, "mmax")
		m.ContextLength = ptr(mMax)
		ctxS := RecommendStandaloneContext(propMacSnapshot(smallB, smallB*0.8), m, "llama-cpp", nil, nil)
		ctxL := RecommendStandaloneContext(propMacSnapshot(largeB, largeB*0.8), m, "llama-cpp", nil, nil)
		if ctxS <= 0 || ctxL <= 0 || ctxS > mMax || ctxL > mMax || ctxL < ctxS {
			rt.Fatalf("RecommendStandaloneContext violated bounds/monotonicity: s=%d l=%d max=%d", ctxS, ctxL, mMax)
		}
		target := rapid.SampledFrom([]int64{0, 4096, 16384, 65536, 262144}).Draw(rt, "target")
		if c := ClampContextToMemoryBudget(propMacSnapshot(smallB, smallB*0.8), m, "llama-cpp", target, nil, nil); c <= 0 || c > mMax {
			rt.Fatalf("ClampContextToMemoryBudget out of bounds: %d max=%d", c, mMax)
		}

		lowTok := rapid.Int64Range(1, MinAgentMaxOutputTokens-1).Draw(rt, "low_tok")
		smallCtx := rapid.Int64Range(512, MinAgentContextWindow-1).Draw(rt, "small_ctx")
		if r := AssessAgentReadiness("llama-cpp", 32768, 131072, true, nil); r.Ready || r.Reason != AgentReasonFormalMode {
			rt.Fatalf("formal mode ready: %+v", r)
		}
		if r := AssessAgentReadiness("llama-cpp", 32768, 131072, false, []string{"--no-jinja"}); r.Ready || r.Reason != AgentReasonToolCallingOff {
			rt.Fatalf("--no-jinja ready: %+v", r)
		}
		if r := AssessAgentReadiness("vllm", 32768, 131072, false, []string{"--disable-auto-tool-choice"}); r.Ready || r.Reason != AgentReasonToolCallingOff {
			rt.Fatalf("vllm no-auto-tool ready: %+v", r)
		}
		if r := AssessAgentReadiness("mlx-lm", 32768, 131072, false, []string{"--max-tokens", fmt.Sprintf("%d", lowTok)}); r.Ready || r.Reason != AgentReasonLowMaxTokens {
			rt.Fatalf("low max_tokens ready: %+v", r)
		}
		if r := AssessAgentReadiness("llama-cpp", smallCtx, 131072, false, nil); r.Ready || r.Reason != AgentReasonContextTooSmall {
			rt.Fatalf("smallCtx ready: %+v", r)
		}
		if r := AssessAgentReadiness("llama-cpp", MinAgentContextWindow, 131072, false, nil); !r.Ready || r.Reason != "" {
			rt.Fatalf("valid llama-cpp not ready: %+v", r)
		}
	})
}

type propLocalSweepTarget struct {
	*fakeSweepTarget
	errs  []*ApiError
	calls int
	local bool
}

func (p *propLocalSweepTarget) sweepTargetLocal() bool { return p.local }

func (p *propLocalSweepTarget) StartService(_ context.Context, _ string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	p.calls++
	if p.calls <= len(p.errs) && p.errs[p.calls-1] != nil {
		return EngineState{}, nil, p.errs[p.calls-1]
	}
	return EngineState{ServiceID: "svc-prop", State: "running", ModelName: req.Model, EngineName: req.Engine, Endpoint: "http://127.0.0.1:18080"}, []string{"llama-server"}, nil
}

func TestPropG64SweepRunItemStagesSmokeAndRetriesMemory(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	smokePath := filepath.Join(ws, "bundles", SweepSmokeBundle+".json")
	wantSmoke, err := bundles.BundleBytes(SweepSmokeBundle)
	if err != nil {
		t.Fatalf("BundleBytes: %v", err)
	}
	baseReq := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	rec := &SweepRecord{
		SchemaVersion: sweepSchemaVersion, ID: "sweep-prop-g64-run", NodeID: LocalNodeID, State: SweepStateRunning,
		CreatedAt: now(), UpdatedAt: now(), Family: "llama-cpp", Bundle: "zh-core", Base: baseReq,
		Hardware: SweepHardware{Hardware: json.RawMessage(`{"cpu":"test"}`)}, SmokeEnabled: true, SmokeMinPassRate: 0.8,
		Items: []SweepItem{{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemPending, Request: baseReq}}},
	}
	_ = os.Remove(smokePath)
	_ = s.saveSweep(rec)
	tgt := &propLocalSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true, smokePassRate: 0.95, runPassRate: 0.92, decodeTPS: 50}, errs: []*ApiError{{Code: "insufficient_memory", Message: "oom"}, nil}, local: true}
	go func() {
		time.Sleep(15 * time.Millisecond)
		_ = s.Bus.Publish("engine.state", map[string]any{"state": "stopped"})
	}()
	if out := s.runSweepItem(context.Background(), tgt, rec, 0); out != sweepItemNext || rec.Items[0].Status != SweepItemDone || tgt.calls != 2 {
		t.Fatalf("expected done after memory reclaim retry: out=%v item=%+v calls=%d", out, rec.Items[0], tgt.calls)
	}
	if gotSmoke, rErr := os.ReadFile(smokePath); rErr != nil || !bytes.Equal(gotSmoke, wantSmoke) {
		t.Fatalf("smoke bundle not materialized by local sweep: err=%v", rErr)
	}
}

func TestPropG64SweepSmokeBundleAndMemoryReclaimGuards(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	smokePath := filepath.Join(ws, "bundles", SweepSmokeBundle+".json")

	rapid.Check(t, func(rt *rapid.T) {
		origTO, origPoll, origNow, origWait := sweepMemoryReclaimTimeout, sweepMemoryReclaimPoll, sweepMemoryReclaimNow, sweepMemoryReclaimWait
		simNow := time.Unix(1000, 0)
		sweepMemoryReclaimTimeout, sweepMemoryReclaimPoll = 10*time.Second, time.Second
		sweepMemoryReclaimNow = func() time.Time { return simNow }
		sweepMemoryReclaimWait = func(ctx context.Context, d time.Duration) bool {
			if ctx.Err() != nil {
				return false
			}
			simNow = simNow.Add(d)
			return true
		}
		defer func() {
			sweepMemoryReclaimTimeout, sweepMemoryReclaimPoll, sweepMemoryReclaimNow, sweepMemoryReclaimWait = origTO, origPoll, origNow, origWait
		}()

		nFails := rapid.IntRange(1, 3).Draw(rt, "n_fails")
		errs := make([]*ApiError, nFails+1)
		for i := range nFails {
			errs[i] = &ApiError{Code: "insufficient_memory", Message: "oom"}
		}
		baseReq := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
		tgt := &propLocalSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true}, errs: errs, local: true}
		if _, _, apiErr := s.startSweepServiceWithMemoryWait(context.Background(), tgt, "sw-r", baseReq); apiErr != nil || tgt.calls != nFails+1 {
			rt.Fatalf("expected retry success after %d fails: err=%+v calls=%d", nFails, apiErr, tgt.calls)
		}

		custom := []byte(fmt.Sprintf(`{"custom":%q}`, rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "custom")))
		propWriteFile(rt, smokePath, custom, 0o644)
		if apiErr := s.ensureSweepSmokeBundle(); apiErr != nil {
			rt.Fatalf("ensureSweepSmokeBundle(existing): %+v", apiErr)
		}
		if preserved, _ := os.ReadFile(smokePath); !bytes.Equal(preserved, custom) {
			rt.Fatal("custom smoke bundle overwritten")
		}

		cancelCtx, cancel := context.WithCancel(context.Background())
		sweepMemoryReclaimWait = func(context.Context, time.Duration) bool { cancel(); return false }
		cancelRec := &SweepRecord{
			SchemaVersion: sweepSchemaVersion, ID: "sweep-prop-cancel", NodeID: LocalNodeID, State: SweepStateRunning,
			CreatedAt: now(), UpdatedAt: now(), Family: "llama-cpp", Bundle: "zh-core", Base: baseReq,
			Hardware: SweepHardware{Hardware: json.RawMessage(`{"cpu":"test"}`)},
			Items:    []SweepItem{{SweepPlanItem: SweepPlanItem{Index: 0, Status: SweepItemPending, Request: baseReq}}},
		}
		_ = s.saveSweep(cancelRec)
		cancelTgt := &propLocalSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true}, errs: []*ApiError{{Code: "insufficient_memory"}}, local: true}
		if cOut := s.runSweepItem(cancelCtx, cancelTgt, cancelRec, 0); cOut != sweepItemCancelled || cancelRec.Items[0].Status == SweepItemFailed || cancelRec.Items[0].Error != nil {
			rt.Fatalf("cancelled memory wait marked failed: out=%v item=%+v", cOut, cancelRec.Items[0])
		}
	})

	symWS := initTestWorkspace(t)
	_ = os.RemoveAll(filepath.Join(symWS, "bundles"))
	if err := os.Symlink(t.TempDir(), filepath.Join(symWS, "bundles")); err == nil {
		if apiErr := newTestService(t, symWS).ensureSweepSmokeBundle(); apiErr == nil || apiErr.Code != "invalid_input" {
			t.Fatalf("symlinked bundles dir must return invalid_input: %+v", apiErr)
		}
	}
}
