package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/agentbench"
	iyconfig "inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/localnode"
)

func writeStep3D2LocalCandidate(t *testing.T, ws, candDir, exePath string, port int, env map[string]string) string {
	t.Helper()
	exeID, err := iyconfig.HashFile(context.Background(), exePath, "")
	must(t, err)
	modelPath := filepath.Join(ws, "models", "step3d2-fixture.gguf")
	if _, statErr := os.Stat(modelPath); statErr != nil {
		mustWriteFile(t, modelPath, buildCoreTestGGUF("qwen3"), 0o600)
	}
	tplBytes := []byte("{{ messages[0].content }}")
	tplPath := filepath.Join(candDir, "chat.jinja")
	mustWriteFile(t, tplPath, tplBytes, 0o600)
	tplSHA := evidence.SHA256Bytes(tplBytes)
	bundlePath := filepath.Join(candDir, "fixture-bundle.json")
	bundleVersion := writeTestV3Bundle(t, bundlePath, "step3d2")
	envDoc := make(map[string]any, len(env))
	for k, v := range env {
		envDoc[k] = v
	}
	rtDoc := map[string]any{
		"schema_version": int64(3), "definition": iyconfig.LocalRuntimeDefinition,
		"installation": map[string]any{
			"schema_version": int64(3), "definition": iyconfig.LocalInstallationDefinition,
			"family": "llama-cpp", "executable": exePath, "working_directory": ws,
			"runtime_roots": []any{ws, filepath.Dir(exePath)}, "environment": envDoc,
		},
		"python": nil, "unresolved_libraries": []any{},
		"roots": []any{map[string]any{
			"path": exePath,
			"entries": []any{map[string]any{
				"path": filepath.Base(exePath), "sha256": exeID.SHA256, "size": exeID.Size, "symlink": nil,
			}},
		}},
	}
	rtBytes, err := canonicaljson.MarshalCompact(rtDoc)
	must(t, err)
	rtPath := filepath.Join(candDir, "runtime.json")
	mustWriteFile(t, rtPath, rtBytes, 0o600)
	rtSHA := evidence.SHA256Bytes(rtBytes)
	var envLines strings.Builder
	for k, v := range env {
		_, _ = fmt.Fprintf(&envLines, "%s = %s\n", k, strconv.Quote(v))
	}
	tomlBody := fmt.Sprintf(`schema_version = 3
definition = "local-engine-config.v1"
[device]
id = "DEV-STEP3D2"
client_position = "same_host_native"
[model]
display_name = "Step3D2 Fixture"
repo = "fixture/step3d2"
revision = "v1"
kind = "gguf"
local_path = %s
packing = "Q4_K_M"
template_path = %s
template_sha256 = %s
[engine]
adapter = "local_openai_v1"
family = "llama-cpp"
backend = "cpu"
installation_path = %s
installation_sha256 = %s
startup_args = ["--host", "127.0.0.1", "--port", %s]
working_directory = %s
served_model = "qwen3.gguf"
[engine.environment]
%s[endpoint]
url = "http://127.0.0.1:%d"
server_pid = 12345
process_start_ticks = 67890
[bundle]
path = %s
version = %s
[generation]
temperature = 0
max_tokens = 256
reasoning_mode = "off"
[conditions]
context_size = 4096
cache_policy = "unknown"
ac_online = true
profile = "balanced"
governor = "unknown"
epp = "unknown"
model_loaded = true
background_load = "idle"
[safety]
interval_seconds = 1.0
check_environment = false
[output]
root = "results"
`, strconv.Quote(modelPath), strconv.Quote(tplPath), strconv.Quote(tplSHA),
		strconv.Quote(rtPath), strconv.Quote(rtSHA), strconv.Quote(strconv.Itoa(port)),
		strconv.Quote(ws), envLines.String(), port, strconv.Quote(bundlePath), strconv.Quote(bundleVersion))
	mustWriteFile(t, filepath.Join(candDir, "candidate.toml"), []byte(tomlBody), 0o600)
	if _, err := iyconfig.DescribeCandidate(context.Background(), filepath.Join(candDir, "candidate.toml"), iyconfig.DescribeOptions{}); err != nil {
		t.Fatalf("DescribeCandidate fixture invalid: %v", err)
	}
	return candDir
}

func startStep3D2Ready(t *testing.T, ctx context.Context, s *Service, candDir string) EngineState {
	t.Helper()
	st, apiErr := s.StartEngine(candDir)
	if apiErr != nil {
		t.Fatalf("StartEngine: %+v", apiErr)
	}
	ready, waitErr := s.awaitSingleEngineReady(ctx, st, true)
	if waitErr != nil || ready.State != "running" {
		t.Fatalf("awaitSingleEngineReady: st=%+v err=%+v", ready, waitErr)
	}
	return ready
}

func TestStep3D2PrimaryLifecycleReuseHandoffAndStops(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	stateDir, d := startParityDaemon(t, localnode.ProcessOps{})
	ws := initTestWorkspace(t)
	mustWriteFile(t, filepath.Join(ws, "models", "step3d2-fixture.gguf"), buildCoreTestGGUF("qwen3"), 0o600)
	mustWriteFile(t, filepath.Join(ws, "engines", "llama-cpp", pickStr(runtime.GOOS == "windows", "llama-server.exe", "llama-server")), []byte("#!/bin/sh\n"), 0o755)
	s := newTestService(t, ws, func(o *Options) { o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-step3d2-life") })
	s.postSetupWG.Wait()
	bin, err := os.Executable()
	must(t, err)
	standPort := freeLocalPort(t)
	standStartup := Startup{
		Kind: "direct_process", Path: bin, Args: []string{"--host", "127.0.0.1", "--port", strconv.Itoa(standPort)},
		WorkingDirectory: ws, Environment: map[string]string{"ENGINE_HELPER": "1"},
		Family: "llama-cpp", EngineName: "llama-cpp", ModelPath: filepath.Join(ws, "models", "stand.gguf"),
		ModelName: "stand.gguf", Local: true, Endpoint: fmt.Sprintf("http://127.0.0.1:%d", standPort),
		ContextSize: 4096, ServiceID: "svc-step3d2-stand",
	}
	if _, apiErr := s.startManagedServiceLocked(standStartup, "stand-llama", "svc-step3d2-stand", 0, ws); apiErr != nil {
		t.Fatalf("start standalone: %+v", apiErr)
	}
	pollUntilCond(t, 5*time.Second, func() bool { cur, ok := s.ManagedService("svc-step3d2-stand"); return ok && cur.State == "running" })
	port := freeLocalPort(t)
	candDir := writeStep3D2LocalCandidate(t, ws, filepath.Join(ws, "candidates", "c-primary"), bin, port, map[string]string{"ENGINE_HELPER": "1"})
	ready := startStep3D2Ready(t, ctx, s, candDir)
	if ready.Pid <= 0 || ready.StartTicks <= 0 || ready.Port != port {
		t.Fatalf("unexpected ready state: %+v", ready)
	}
	rec, found, err := d.Store().GetService(ctx, primaryEngineServiceKey)
	if err != nil || !found || rec.Retention != localnode.RetentionStopWithOwner || rec.Origin != EngineOriginBenchmark {
		t.Fatalf("expected daemon __primary__ RetentionStopWithOwner/benchmark, found=%v rec=%+v err=%v", found, rec, err)
	}
	for _, svc := range s.ManagedServices() {
		if svc.ServiceID == primaryEngineServiceKey {
			t.Fatalf("primary leaked into ManagedServices: %+v", svc)
		}
	}
	eng := s.Engine()
	if eng.State != "running" || eng.Pid != ready.Pid || eng.StartTicks != ready.StartTicks {
		t.Fatalf("Engine() mismatch: got %+v want pid=%d ticks=%d", eng, ready.Pid, ready.StartTicks)
	}
	t.Cleanup(SetTestDetectAgentDrivers(func(context.Context) []agentbench.DriverInfo {
		return []agentbench.DriverInfo{{ID: "dima", DisplayName: "Dima", Available: true, Version: "0.14.2"}}
	}))
	reg := s.registry()
	if len(reg.models) == 0 || len(reg.engines) == 0 {
		t.Fatalf("expected scanned test model/engine for StartAgentBench guard: models=%d engines=%d", len(reg.models), len(reg.engines))
	}
	if _, abErr := s.StartAgentBench(StartAgentBenchRequest{Model: reg.models[0].model.Name, Engine: reg.engines[0].engine.Name, AgentID: "dima"}); abErr == nil || abErr.Code != "conflict" || abErr.Details["reason"] != "engine_active" {
		t.Fatalf("StartAgentBench must reject active daemon primary with conflict/engine_active, got %+v", abErr)
	}

	desc, dErr := s.DescribeCandidate(ctx, candDir)
	if dErr != nil {
		t.Fatalf("DescribeCandidate: %+v", dErr)
	}
	run1 := &runEntry{Task: RunTask{TaskId: "r-group-1", State: "done"}, local: &candidateRunState{group: "grp-1", description: desc, bound: &ready}}
	run2 := &runEntry{Task: RunTask{TaskId: "r-group-2", State: "starting"}, local: &candidateRunState{group: "grp-1", description: desc}}
	s.withLock(func() { s.runs = append(s.runs, run1, run2) })
	reused, ok := s.reusableGroupEngine(run2, desc)
	if !ok || reused.Pid != ready.Pid || reused.StartTicks != ready.StartTicks {
		t.Fatalf("reusableGroupEngine failed for daemon primary: ok=%v reused=%+v", ok, reused)
	}

	if err := s.StopPrimaryEngineAndWait(ctx); err == nil || err.Code != "run_active" {
		t.Fatalf("expected StopPrimaryEngineAndWait blocked by active run, got %+v", err)
	}
	if err := s.stopEngineForHandoff(ctx); err != nil {
		t.Fatalf("stopEngineForHandoff must stop daemon primary even while run is active: %+v", err)
	}
	if cur := s.Engine(); cur.Pid == ready.Pid && cur.State == "running" {
		t.Fatalf("daemon primary still running after stopEngineForHandoff: %+v", cur)
	}
	if stand, ok := s.ManagedService("svc-step3d2-stand"); !ok || stand.State != "running" {
		t.Fatalf("standalone service should remain running after handoff: ok=%v st=%+v", ok, stand)
	}

	s.withLock(func() { s.runs = nil })
	startStep3D2Ready(t, ctx, s, candDir)
	abRun := &runEntry{Task: RunTask{TaskId: "ab-r1", Kind: "agent_bench", State: "running"}, commandActive: true}
	otherRun := &runEntry{Task: RunTask{TaskId: "other-r1", Kind: "run", State: "running"}, commandActive: true}
	s.withLock(func() { s.runs = []*runEntry{abRun, otherRun} })
	s.stopAgentBenchEngine(abRun)
	if !withMu(&s.mu, s.localOwnerPrimaryActiveLocked) {
		t.Fatal("stopAgentBenchEngine must remain blocked while another run has commandActive=true")
	}
	s.withLock(func() { abRun.commandActive, otherRun.commandActive = true, false })
	s.stopAgentBenchEngine(abRun)
	if withMu(&s.mu, s.localOwnerPrimaryActiveLocked) || withMu(&s.mu, func() bool { return abRun.commandActive }) {
		t.Fatal("stopAgentBenchEngine failed to clear own commandActive and stop daemon primary")
	}
	s.withLock(func() { s.runs = nil })
	startStep3D2Ready(t, ctx, s, candDir)
	if err := s.StopPrimaryEngineAndWait(ctx); err != nil {
		t.Fatalf("StopPrimaryEngineAndWait: %+v", err)
	}
	if withMu(&s.mu, s.localOwnerPrimaryActiveLocked) {
		t.Fatal("daemon primary still active after StopPrimaryEngineAndWait")
	}
	if stand, ok := s.ManagedService("svc-step3d2-stand"); !ok || stand.State != "running" {
		t.Fatalf("StopPrimaryEngineAndWait must not stop standalone: ok=%v st=%+v", ok, stand)
	}
	startStep3D2Ready(t, ctx, s, candDir)
	if _, stopErr := s.StopEngine(); stopErr != nil {
		t.Fatalf("StopEngine (primary priority): %+v", stopErr)
	}
	if withMu(&s.mu, s.localOwnerPrimaryActiveLocked) {
		t.Fatal("StopEngine did not stop daemon primary first")
	}
	if stand, ok := s.ManagedService("svc-step3d2-stand"); !ok || stand.State != "running" {
		t.Fatalf("first StopEngine should stop primary before standalone: ok=%v st=%+v", ok, stand)
	}
	if _, stopErr := s.StopEngine(); stopErr != nil {
		t.Fatalf("StopEngine (standalone fallback): %+v", stopErr)
	}
	if _, ok := s.ManagedService("svc-step3d2-stand"); ok {
		t.Fatal("second StopEngine did not stop standalone fallback")
	}
}

func TestStep3D2AwaitSingleEngineReadyWakeAndClassifiedFailures(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	bin, err := os.Executable()
	must(t, err)

	t.Run("ready_wake_on_engine_state", func(t *testing.T) {
		stateDir, d := startParityDaemon(t, localnode.ProcessOps{})
		ws := initTestWorkspace(t)
		s := newTestService(t, ws, func(o *Options) {
			o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-step3d2-wake")
		})
		port := freeLocalPort(t)
		candDir := writeStep3D2LocalCandidate(t, ws, filepath.Join(ws, "candidates", "c-wake"), bin, port, map[string]string{
			"ENGINE_HELPER": "1", "ENGINE_HELPER_DELAY_MS": "150",
		})
		subCh, unsub, cur := s.SubscribeRuntime()
		defer unsub()
		st, apiErr := s.StartEngine(candDir)
		if apiErr != nil {
			t.Fatalf("StartEngine: %+v", apiErr)
		}
		ready, waitErr := s.awaitSingleEngineReady(ctx, st, true)
		if waitErr != nil || ready.State != "running" {
			t.Fatalf("awaitSingleEngineReady: st=%+v err=%+v", ready, waitErr)
		}
		waitBusEvent(t, s, subCh, &cur, "engine.state", func(ev Event) bool {
			return strings.Contains(string(ev.Data), `"running"`)
		}, 3*time.Second)
		if err := s.StopPrimaryEngineAndWait(ctx); err != nil {
			t.Fatalf("StopPrimaryEngineAndWait: %+v", err)
		}
	})

	t.Run("classified_oom", func(t *testing.T) {
		stateDir, d := startParityDaemon(t, localnode.ProcessOps{})
		ws := initTestWorkspace(t)
		s := newTestService(t, ws, func(o *Options) { o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-step3d2-oom") })
		candDir := writeStep3D2LocalCandidate(t, ws, filepath.Join(ws, "candidates", "c-oom"), bin, freeLocalPort(t), map[string]string{
			"ENGINE_HELPER": "1", "ENGINE_HELPER_EXIT": "1", "ENGINE_HELPER_CRASH_LOG": "CUDA out of memory while allocating kv cache\n",
		})
		st, apiErr := s.StartEngine(candDir)
		if apiErr != nil {
			t.Fatalf("StartEngine: %+v", apiErr)
		}
		if failed, waitErr := s.awaitSingleEngineReady(ctx, st, true); waitErr == nil || waitErr.Code != "engine_oom" {
			t.Fatalf("expected engine_oom, got st=%+v err=%+v", failed, waitErr)
		}
		if cur := s.Engine(); cur.State != "failed" || cur.Error == nil || cur.Error.Code != "engine_oom" || len(s.ExitedServiceNotices()) != 0 {
			t.Fatalf("unexpected OOM state=%+v notices=%+v", cur, s.ExitedServiceNotices())
		}
	})

	t.Run("classified_timeout", func(t *testing.T) {
		stateDir, d := startParityDaemon(t, localnode.ProcessOps{})
		ws := initTestWorkspace(t)
		s := newTestService(t, ws, func(o *Options) {
			o.EngineStartTimeout = 250 * time.Millisecond
			o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-step3d2-timeout")
		})
		candDir := writeStep3D2LocalCandidate(t, ws, filepath.Join(ws, "candidates", "c-to"), bin, freeLocalPort(t), map[string]string{
			"ENGINE_HELPER": "1", "ENGINE_HELPER_NOREADY": "1",
		})
		st, apiErr := s.StartEngine(candDir)
		if apiErr != nil {
			t.Fatalf("StartEngine: %+v", apiErr)
		}
		if failed, waitErr := s.awaitSingleEngineReady(ctx, st, true); waitErr == nil || waitErr.Code != "engine_start_timeout" {
			t.Fatalf("expected engine_start_timeout, got st=%+v err=%+v", failed, waitErr)
		}
		if cur := s.Engine(); cur.State != "failed" || cur.Error == nil || cur.Error.Code != "engine_start_timeout" || len(s.ExitedServiceNotices()) != 0 {
			t.Fatalf("unexpected timeout state=%+v notices=%+v", cur, s.ExitedServiceNotices())
		}
	})
}

func TestStep3D2DaemonPrimaryOrphanStopDiscardAndCleanupGuard(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	var blockPID atomic.Int64
	stateDir, d := startParityDaemon(t, localnode.ProcessOps{
		ReadTicks: func(pid int64) (int64, error) {
			if blockPID.Load() == pid {
				return 0, os.ErrPermission
			}
			return proctree.StartTicks(pid)
		},
	})
	ws := initTestWorkspace(t)
	s := newTestService(t, ws, func(o *Options) {
		o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-step3d2-orphan")
	})
	bin, err := os.Executable()
	must(t, err)

	port := freeLocalPort(t)
	candDir := writeStep3D2LocalCandidate(t, ws, filepath.Join(ws, "candidates", "c-orphan"), bin, port, map[string]string{"ENGINE_HELPER": "1"})
	st, apiErr := s.StartEngine(candDir)
	if apiErr != nil {
		t.Fatalf("StartEngine: %+v", apiErr)
	}
	ready, waitErr := s.awaitSingleEngineReady(ctx, st, true)
	if waitErr != nil || ready.State != "running" {
		t.Fatalf("awaitSingleEngineReady: st=%+v err=%+v", ready, waitErr)
	}

	blockPID.Store(ready.Pid)
	if err := s.StopPrimaryEngineAndWait(ctx); err == nil {
		t.Fatal("expected identity_unverified stop error")
	}
	blockPID.Store(0)

	if cur := s.Engine(); cur.State != "orphaned" || cur.Error == nil || cur.Error.Code != localnode.ErrIdentityUnverified.Error() {
		t.Fatalf("expected Engine() orphaned/identity_unverified, got %+v", cur)
	}
	if _, cleanErr := s.withCleanupLock(func() ([]string, *ApiError) { return nil, nil }); cleanErr == nil || cleanErr.Code != "run_active" {
		t.Fatalf("expected withCleanupLock blocked by daemon orphan, got %+v", cleanErr)
	}
	if stopped, stopErr := s.StopOrphanEngine(); stopErr != nil || stopped.State != "stopped" {
		t.Fatalf("StopOrphanEngine failed after identity restored: st=%+v err=%+v", stopped, stopErr)
	}
	if cur := s.Engine(); cur.State != "stopped" {
		t.Fatalf("expected stopped after StopOrphanEngine, got %+v", cur)
	}

	nowTS := time.Now().UTC().Format(time.RFC3339Nano)
	must(t, d.Store().UpsertService(ctx, localnode.ServiceRecord{
		ServiceID: primaryEngineServiceKey, OwnerClientID: "studio-step3d2-orphan", OwnerKind: localnode.ClientKindStudio,
		Cmd: "/bin/sleep", Args: []string{"60"}, PID: 987654, StartTicks: 77,
		Retention: localnode.RetentionStopWithOwner, State: localnode.ServiceStateIdentityUnverified,
		Endpoint: "http://127.0.0.1:19991", Model: "orphan.gguf", Engine: "llama-cpp", Port: 19991,
		Origin: EngineOriginBenchmark, CreatedAt: nowTS, UpdatedAt: nowTS,
	}))
	if _, err := s.localOwner.refreshServices(ctx); err != nil {
		t.Fatalf("refreshServices: %+v", err)
	}
	if discarded, discErr := s.DiscardOrphanRecord(); discErr != nil || discarded.State != "stopped" {
		t.Fatalf("DiscardOrphanRecord failed on daemon primary orphan: st=%+v err=%+v", discarded, discErr)
	}
	if _, found, err := d.Store().GetService(ctx, primaryEngineServiceKey); err != nil || found {
		t.Fatalf("expected discarded primary removed from daemon store, found=%v err=%v", found, err)
	}
	if _, repeatErr := s.DiscardOrphanRecord(); repeatErr == nil || repeatErr.Code != "conflict" || repeatErr.Details["reason"] != "no_orphan_record" {
		t.Fatalf("expected conflict/no_orphan_record when no orphan remains, got %+v", repeatErr)
	}
	if stNoop, noopErr := s.StopOrphanEngine(); noopErr != nil || stNoop.State != "stopped" {
		t.Fatalf("expected StopOrphanEngine noop stopped, got st=%+v err=%+v", stNoop, noopErr)
	}
}

func TestStep3D2SweepDelegationAndNilLocalNodeFallback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	bin, err := os.Executable()
	must(t, err)

	t.Run("sweep_delegation_and_stop", func(t *testing.T) {
		stateDir, d := startParityDaemon(t, localnode.ProcessOps{})
		ws := initTestWorkspace(t)
		s := newTestService(t, ws, func(o *Options) {
			o.LocalNode = dialParityCfg(stateDir, d.SocketPath(), "studio-step3d2-sweep")
		})
		swPort := freeLocalPort(t)
		swStartup := Startup{
			Kind: "direct_process", Path: bin, Args: []string{"--host", "127.0.0.1", "--port", strconv.Itoa(swPort)},
			WorkingDirectory: ws, Environment: map[string]string{"ENGINE_HELPER": "1"},
			Family: "llama-cpp", EngineName: "llama-cpp", ModelPath: filepath.Join(ws, "models", "sw.gguf"),
			ModelName: "sw.gguf", Local: true, Endpoint: fmt.Sprintf("http://127.0.0.1:%d", swPort),
			ContextSize: 4096, ServiceID: "svc-step3d2-sw", SweepID: "sw-step3d2",
		}
		if _, apiErr := s.startManagedServiceLocked(swStartup, "sw-llama", "svc-step3d2-sw", 0, ws); apiErr != nil {
			t.Fatalf("startManagedServiceLocked(sweep): %+v", apiErr)
		}
		rec, found, err := d.Store().GetService(ctx, "svc-step3d2-sw")
		if err != nil || !found || rec.Retention != localnode.RetentionStopWithOwner {
			t.Fatalf("expected sweep delegated with RetentionStopWithOwner, found=%v rec=%+v err=%v", found, rec, err)
		}
		s.withLock(func() { s.activeSweep, s.activeSweepNode = "sw-step3d2", LocalNodeID })
		if err := s.stopManagedServiceAndWait(ctx, "svc-step3d2-sw", "sw-step3d2"); err != nil {
			t.Fatalf("stopManagedServiceAndWait(sweep): %+v", err)
		}
		s.withLock(func() { s.activeSweep, s.activeSweepNode = "", "" })
		if _, ok := s.ManagedService("svc-step3d2-sw"); ok {
			t.Fatal("sweep service survived stopManagedServiceAndWait")
		}
		t.Setenv("ENGINE_HELPER", "1")
		nlPort := freeLocalPort(t)
		nlStartup := Startup{
			Kind: "direct_process", Path: bin, Args: []string{"--host", "127.0.0.1", "--port", strconv.Itoa(nlPort)},
			Family: "llama-cpp", EngineName: "llama-cpp", ModelName: "nl.gguf", Local: false,
			Endpoint: fmt.Sprintf("http://127.0.0.1:%d", nlPort), ServiceID: "svc-step3d2-nonlocal", SweepID: "sw-nl",
		}
		if _, apiErr := s.startManagedServiceLocked(nlStartup, "nl-llama", "svc-step3d2-nonlocal", 0, ws); apiErr != nil {
			t.Fatalf("startManagedServiceLocked(!Local): %+v", apiErr)
		}
		if rec, found, err := d.Store().GetService(ctx, "svc-step3d2-nonlocal"); err != nil || found {
			t.Fatalf("!Local managed service must fall back in-process, daemon found=%v rec=%+v err=%v", found, rec, err)
		}
		if err := s.stopManagedServiceAndWait(ctx, "svc-step3d2-nonlocal", "sw-nl"); err != nil {
			t.Fatalf("stopManagedServiceAndWait(!Local): %+v", err)
		}
	})

	t.Run("nil_local_node_fallback", func(t *testing.T) {
		ws := initTestWorkspace(t)
		s := newTestService(t, ws)
		port := freePort(t)
		candDir := writeStep3D2LocalCandidate(t, ws, filepath.Join(ws, "candidates", "c-fallback"), bin, port, map[string]string{"ENGINE_HELPER": "1"})
		st, apiErr := s.StartEngine(candDir)
		if apiErr != nil {
			t.Fatalf("StartEngine fallback: %+v", apiErr)
		}
		ready, waitErr := s.awaitSingleEngineReady(ctx, st, true)
		if waitErr != nil || ready.State != "running" {
			t.Fatalf("awaitSingleEngineReady fallback: st=%+v err=%+v", ready, waitErr)
		}
		desc, dErr := s.DescribeCandidate(ctx, candDir)
		if dErr != nil {
			t.Fatalf("DescribeCandidate fallback: %+v", dErr)
		}
		run1 := &runEntry{Task: RunTask{TaskId: "fb-1", State: "done"}, local: &candidateRunState{group: "g-fb", description: desc, bound: &ready}}
		run2 := &runEntry{Task: RunTask{TaskId: "fb-2", State: "starting"}, local: &candidateRunState{group: "g-fb", description: desc}}
		s.withLock(func() { s.runs = append(s.runs, run1, run2) })
		if reused, ok := s.reusableGroupEngine(run2, desc); !ok || reused.Pid != ready.Pid {
			t.Fatalf("reusableGroupEngine fallback failed: ok=%v st=%+v", ok, reused)
		}
		if err := s.stopEngineForHandoff(ctx); err != nil {
			t.Fatalf("stopEngineForHandoff fallback: %+v", err)
		}
		s.withLock(func() { s.runs = nil })
		if stNoop, err := s.StopOrphanEngine(); err != nil || stNoop.State != "stopped" {
			t.Fatalf("StopOrphanEngine fallback: st=%+v err=%+v", stNoop, err)
		}
		if _, err := s.DiscardOrphanRecord(); err == nil || err.Code != "conflict" || err.Details["reason"] != "no_orphan_record" {
			t.Fatalf("DiscardOrphanRecord fallback: %+v", err)
		}
	})
}
