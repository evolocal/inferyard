package core

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/localnode"
)

func TestCoreLocalOwnerDelegationHelper(_ *testing.T) {
	if os.Getenv("INFERYARD_CORE_LOCALOWNER_HELPER") != "1" {
		return
	}
	fmt.Println("localowner_helper_stdout_ok")
	if addr := os.Getenv("INFERYARD_CORE_LOCALOWNER_HTTP_ADDR"); addr != "" {
		if gate := os.Getenv("INFERYARD_CORE_LOCALOWNER_GATE_FILE"); gate != "" {
			for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if _, err := os.Stat(gate); err == nil {
					break
				}
			}
		}
		mux := http.NewServeMux()
		mux.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		})
		if sm := os.Getenv("INFERYARD_CORE_LOCALOWNER_SERVED_MODEL"); sm != "" {
			mux.HandleFunc("/v1/models", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"object":"list","data":[{"id":%q,"context_length":4096}]}`, sm)
			})
		}
		srv := &http.Server{Addr: addr, Handler: mux}
		go func() { _ = srv.ListenAndServe() }()
	}
	time.Sleep(30 * time.Second)
}

func freeLocalPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestLocalOwnerDelegationStartQueryLogsGatewayOrphanAndStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	stateDir, err := os.MkdirTemp("", "ln-core-deleg-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })

	d, err := localnode.Start(localnode.Config{
		StateDir:          stateDir,
		Version:           "0.9.0",
		AdoptPollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("localnode.Start: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	ws := initTestWorkspace(t)
	svc := newTestService(t, ws, func(o *Options) {
		o.LocalNode = &localnode.DialConfig{
			StateDir:           stateDir,
			SocketPath:         d.SocketPath(),
			ClientID:           "studio-deleg-1",
			ClientKind:         localnode.ClientKindStudio,
			ExpectedVersion:    "0.9.0",
			MinProtocolVersion: localnode.CurrentProtocolVersion,
		}
	})

	port := freeLocalPort(t)
	startup := Startup{
		Kind:              "direct_process",
		Path:              os.Args[0],
		Args:              []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		WorkingDirectory:  ws,
		Environment:       map[string]string{"INFERYARD_CORE_LOCALOWNER_HELPER": "1"},
		Family:            "llama-cpp",
		EngineName:        "llama.cpp",
		ModelPath:         filepath.Join(ws, "models", "qwen3-8b.gguf"),
		ModelName:         "qwen3-8b.gguf",
		ServedModel:       "qwen3-8b",
		Local:             true,
		Endpoint:          fmt.Sprintf("http://127.0.0.1:%d", port),
		ContextSize:       32768,
		EstimatedMemoryGB: 6.5,
		ServiceID:         "svc-deleg-1",
	}

	st, apiErr := svc.startManagedServiceLocked(startup, "qwen3-llama-32768", "svc-deleg-1", 0, ws)
	if apiErr != nil {
		t.Fatalf("startManagedServiceLocked via localOwner: %+v", apiErr)
	}
	if st.Pid <= 0 || st.Port != port || st.ModelName != "qwen3-8b.gguf" || st.ServedModel != "qwen3-8b" || st.ContextSize != 32768 {
		t.Fatalf("unexpected delegated EngineState: %+v", st)
	}

	managed := svc.ManagedServices()
	if len(managed) != 1 || managed[0].ServiceID != "svc-deleg-1" || managed[0].Pid != st.Pid {
		t.Fatalf("ManagedServices missing delegated service: %+v", managed)
	}
	gotOne, ok := svc.ManagedService("svc-deleg-1")
	if !ok || gotOne.ModelName != "qwen3-8b.gguf" || gotOne.LogPath != st.LogPath {
		t.Fatalf("ManagedService mismatch: ok=%v got=%+v", ok, gotOne)
	}
	occupied := withMu(&svc.mu, svc.occupiedPortsLocked)
	if !occupied[port] || !withMu(&svc.mu, func() bool { return svc.activePortInUseLocked(port) }) {
		t.Fatalf("occupiedPortsLocked/activePortInUseLocked missed daemon port %d: %+v", port, occupied)
	}

	deadline := time.Now().Add(5 * time.Second)
	var logLines []string
	for time.Now().Before(deadline) {
		lines, lErr := svc.ServiceLogTail("svc-deleg-1", 20)
		if lErr == nil && strings.Contains(strings.Join(lines, "\n"), "localowner_helper_stdout_ok") {
			logLines = lines
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if len(logLines) == 0 {
		t.Fatalf("ServiceLogTail did not observe delegated helper stdout")
	}

	extCli, err := localnode.Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatalf("Dial extCli: %v", err)
	}
	defer func() { _ = extCli.Close() }()
	if _, err := extCli.RegisterClient(ctx, "cli-ext-1", localnode.ClientKindCLI); err != nil {
		t.Fatalf("RegisterClient extCli: %v", err)
	}
	extPort := freeLocalPort(t)
	if _, err := extCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-cli-ext",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		Env:       []string{"INFERYARD_CORE_LOCALOWNER_HELPER=1"},
		Retention: localnode.RetentionKeepOnExit,
		Endpoint:  fmt.Sprintf("http://127.0.0.1:%d", extPort),
		Port:      extPort,
		Model:     "external-qwen.gguf",
		Engine:    "llama-cpp",
		Origin:    EngineOriginStandalone,
	}); err != nil {
		t.Fatalf("extCli.StartService: %v", err)
	}

	if gotExt, found := svc.ManagedService("svc-cli-ext"); !found || gotExt.Port != extPort || gotExt.ModelName != "external-qwen.gguf" {
		t.Fatalf("ManagedService did not pick up CLI-started daemon service: found=%v got=%+v", found, gotExt)
	}

	nowTS := time.Now().UTC().Format(time.RFC3339Nano)
	if err := d.Store().UpsertService(ctx, localnode.ServiceRecord{
		ServiceID:     "svc-unverified",
		OwnerClientID: "cli-ext-1",
		OwnerKind:     localnode.ClientKindCLI,
		Cmd:           "/bin/sleep",
		Args:          []string{"60"},
		PID:           888888,
		StartTicks:    42,
		Retention:     localnode.RetentionKeepOnExit,
		State:         localnode.ServiceStateIdentityUnverified,
		Endpoint:      "http://127.0.0.1:19999",
		Model:         "orphan-model.gguf",
		Engine:        "llama-cpp",
		Port:          19999,
		Origin:        EngineOriginStandalone,
		CreatedAt:     nowTS,
		UpdatedAt:     nowTS,
	}); err != nil {
		t.Fatalf("UpsertService unverified: %v", err)
	}
	if _, err := svc.localOwner.refreshServices(ctx); err != nil {
		t.Fatalf("refreshServices: %+v", err)
	}
	orphanSt, foundOrphan := svc.ManagedService("svc-unverified")
	if !foundOrphan || orphanSt.State != "orphaned" || orphanSt.Error == nil || orphanSt.Error.Code != localnode.ErrIdentityUnverified.Error() {
		t.Fatalf("expected identity_unverified surfaced as orphaned: found=%v got=%+v", foundOrphan, orphanSt)
	}

	if _, stopErr := svc.StopManagedService("svc-deleg-1"); stopErr != nil {
		t.Fatalf("StopManagedService(svc-deleg-1): %+v", stopErr)
	}
	if _, still := svc.ManagedService("svc-deleg-1"); still {
		t.Fatalf("svc-deleg-1 still present after StopManagedService")
	}

	if stopErr := svc.StopActiveServicesAndWait(ctx); stopErr != nil {
		t.Fatalf("StopActiveServicesAndWait: %+v", stopErr)
	}
	if _, still := svc.ManagedService("svc-cli-ext"); still {
		t.Fatalf("svc-cli-ext still present after StopActiveServicesAndWait")
	}
}

func TestLocalOwnerDelegationReadinessGuardsPortDeltaAndOrphanStop(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	stateDir, err := os.MkdirTemp("", "ln-core-r2-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })

	var blockPID atomic.Int64
	d, err := localnode.Start(localnode.Config{
		StateDir:          stateDir,
		Version:           "0.9.0",
		AdoptPollInterval: 50 * time.Millisecond,
		ProcessOps: localnode.ProcessOps{
			ReadTicks: func(pid int64) (int64, error) {
				if blockPID.Load() == pid {
					return 0, os.ErrPermission
				}
				return proctree.StartTicks(pid)
			},
		},
	})
	if err != nil {
		t.Fatalf("localnode.Start: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })

	ws := initTestWorkspace(t)
	modelPath := filepath.Join(ws, "models", "Qwen3-8B-Q4_K_M.gguf")
	gguf := buildCoreTestGGUF("qwen3")
	gguf[16] = 3
	key := "qwen3.context_length"
	gguf = binary.LittleEndian.AppendUint64(gguf, uint64(len(key)))
	gguf = append(gguf, key...)
	gguf = binary.LittleEndian.AppendUint32(gguf, 4)
	gguf = binary.LittleEndian.AppendUint32(gguf, 32768)
	mustWriteFile(t, modelPath, gguf, 0o600)

	svc := newTestService(t, ws, func(o *Options) {
		o.LocalNode = &localnode.DialConfig{
			StateDir:           stateDir,
			SocketPath:         d.SocketPath(),
			ClientID:           "studio-r2-1",
			ClientKind:         localnode.ClientKindStudio,
			ExpectedVersion:    "0.9.0",
			MinProtocolVersion: localnode.CurrentProtocolVersion,
		}
	})
	svc.postSetupWG.Wait()

	port := freeLocalPort(t)
	baseStartup := Startup{
		Kind:              "direct_process",
		Path:              os.Args[0],
		Args:              []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		WorkingDirectory:  ws,
		Environment:       map[string]string{"INFERYARD_CORE_LOCALOWNER_HELPER": "1"},
		Family:            "llama-cpp",
		EngineName:        "llama.cpp",
		ModelPath:         modelPath,
		ModelName:         "Qwen3-8B-Q4_K_M.gguf",
		ServedModel:       "qwen3-8b",
		Local:             true,
		Endpoint:          fmt.Sprintf("http://127.0.0.1:%d", port),
		ContextSize:       8192,
		EstimatedMemoryGB: 1.5,
		ServiceID:         "svc-r2-unready",
	}

	st, apiErr := svc.startManagedServiceLocked(baseStartup, "qwen3-llama-8192", "svc-r2-unready", 0, ws)
	if apiErr != nil {
		t.Fatalf("startManagedServiceLocked(unready): %+v", apiErr)
	}
	if st.State != "starting" {
		t.Fatalf("unready delegated service must start in starting state, got %q", st.State)
	}
	peer := newTestService(t, ws, func(o *Options) {
		o.LocalNode = &localnode.DialConfig{
			StateDir:           stateDir,
			SocketPath:         d.SocketPath(),
			ClientID:           "studio-r2-peer",
			ClientKind:         localnode.ClientKindStudio,
			ExpectedVersion:    "0.9.0",
			MinProtocolVersion: localnode.CurrentProtocolVersion,
		}
	})
	peer.postSetupWG.Wait()
	if peerSt, ok := peer.ManagedService(st.ServiceID); !ok || peerSt.State != "starting" {
		t.Fatalf("peer client must observe starting state before listener is ready: ok=%v st=%+v", ok, peerSt)
	}
	for _, r := range peer.GatewayRoutes() {
		if r.ServiceID == st.ServiceID {
			t.Fatalf("peer client published gateway route before listener became ready: %+v", r)
		}
	}
	for _, r := range svc.GatewayRoutes() {
		if r.ServiceID == st.ServiceID {
			t.Fatalf("gateway route published before listener became ready: %+v", r)
		}
	}
	if mem := svc.CurrentServiceMemorySummary(); mem.UsedGB <= 0 {
		t.Fatalf("CurrentServiceMemorySummary missed active daemon service: %+v", mem)
	}
	preview, pErr := svc.InspectDeleteAsset("model", "Qwen3-8B-Q4_K_M.gguf")
	if pErr != nil {
		t.Fatalf("InspectDeleteAsset: %+v", pErr)
	}
	if delErr := svc.DeleteManagedAssetVerified("model", "Qwen3-8B-Q4_K_M.gguf", preview.TargetPath, preview.Fingerprint); delErr == nil || delErr.Code != "conflict" || delErr.Details["reason"] != "workspace_busy" {
		t.Fatalf("expected conflict/workspace_busy while delegated service active, got %+v", delErr)
	}
	if _, statErr := os.Stat(modelPath); statErr != nil {
		t.Fatalf("model file deleted despite active delegated service: %v", statErr)
	}
	if err := svc.StopManagedServiceAndWait(ctx, st.ServiceID); err != nil {
		t.Fatalf("StopManagedServiceAndWait(unready): %+v", err)
	}

	readyStartup := baseStartup
	readyStartup.ServiceID = "svc-r2-ready"
	readyStartup.ServedModel = "Qwen3-8B-Q4_K_M"
	readyStartup.ContextSize = 8192
	readyStartup.Environment = map[string]string{
		"INFERYARD_CORE_LOCALOWNER_HELPER":       "1",
		"INFERYARD_CORE_LOCALOWNER_HTTP_ADDR":    fmt.Sprintf("127.0.0.1:%d", port),
		"INFERYARD_CORE_LOCALOWNER_SERVED_MODEL": "actual-served-id",
	}
	stReady, apiErr := svc.startManagedServiceLocked(readyStartup, "qwen3-llama-8192", "svc-r2-ready", 0, ws)
	if apiErr != nil {
		t.Fatalf("restart on same port failed: %+v", apiErr)
	}
	deadline := time.Now().Add(5 * time.Second)
	var readyRoute GatewayRoute
	for time.Now().Before(deadline) {
		for _, r := range svc.GatewayRoutes() {
			if r.ServiceID == stReady.ServiceID {
				readyRoute = r
			}
		}
		if readyRoute.ServiceID != "" {
			break
		}
		time.Sleep(40 * time.Millisecond)
	}
	if readyRoute.ServiceID == "" || readyRoute.UpstreamModel != "actual-served-id" || readyRoute.ContextWindow != 4096 {
		t.Fatalf("ready delegated service missing observed metadata: %+v", readyRoute)
	}
	var peerRoute GatewayRoute
	for _, r := range peer.GatewayRoutes() {
		if r.ServiceID == stReady.ServiceID {
			peerRoute = r
		}
	}
	if peerRoute.ServiceID == "" || peerRoute.UpstreamModel != "actual-served-id" || peerRoute.ContextWindow != 4096 {
		t.Fatalf("peer client did not observe gateway route metadata: %+v", peerRoute)
	}

	_, cur, rErr := svc.ReadNodeRuntime(LocalNodeID)
	if rErr != nil {
		t.Fatalf("ReadNodeRuntime: %v", rErr)
	}
	extCli, err := localnode.Dial(ctx, d.SocketPath())
	if err != nil {
		t.Fatalf("Dial extCli: %v", err)
	}
	defer func() { _ = extCli.Close() }()
	if _, err := extCli.RegisterClient(ctx, "cli-r2-ext", localnode.ClientKindCLI); err != nil {
		t.Fatalf("RegisterClient: %v", err)
	}
	extRec, err := extCli.StartService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-r2-ext",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestCoreLocalOwnerDelegationHelper$"},
		Env:       []string{"INFERYARD_CORE_LOCALOWNER_HELPER=1"},
		Retention: localnode.RetentionKeepOnExit,
		Origin:    EngineOriginStandalone,
	})
	if err != nil {
		t.Fatalf("extCli.StartService: %v", err)
	}
	if _, ok := svc.ManagedService("svc-r2-ext"); !ok {
		t.Fatalf("ManagedService did not see svc-r2-ext")
	}
	delta, dErr := svc.PollRuntimeDelta(LocalNodeID, cur)
	if dErr != nil || !delta.Changed {
		t.Fatalf("PollRuntimeDelta swallowed change after ManagedService: delta=%+v err=%v", delta, dErr)
	}

	blockPID.Store(extRec.PID)
	_, stopUnvErr := extCli.StopService(ctx, "svc-r2-ext")
	blockPID.Store(0)
	if stopUnvErr == nil {
		t.Fatalf("expected identity_unverified stop error")
	}
	if gotOrph, ok := svc.ManagedService("svc-r2-ext"); !ok || gotOrph.State != "orphaned" {
		t.Fatalf("expected orphaned state, got ok=%v st=%+v", ok, gotOrph)
	}
	if _, orphErr := svc.StopOrphanService("svc-r2-ext"); orphErr != nil {
		t.Fatalf("StopOrphanService failed after identity restored: %+v", orphErr)
	}
	if err := svc.StopActiveServicesAndWait(ctx); err != nil {
		t.Fatalf("final StopActiveServicesAndWait: %+v", err)
	}

	gateFile := filepath.Join(stateDir, "ready.gate")
	keepPort := freeLocalPort(t)
	cliSvc := newTestService(t, ws, func(o *Options) {
		o.LocalNode = &localnode.DialConfig{
			StateDir:           stateDir,
			SocketPath:         d.SocketPath(),
			ClientID:           "cli-r3-keep",
			ClientKind:         localnode.ClientKindCLI,
			ExpectedVersion:    "0.9.0",
			MinProtocolVersion: localnode.CurrentProtocolVersion,
		}
	})
	cliSvc.postSetupWG.Wait()
	keepStartup := baseStartup
	keepStartup.ServiceID = "svc-r3-keep"
	keepStartup.Endpoint = fmt.Sprintf("http://127.0.0.1:%d", keepPort)
	keepStartup.Environment = map[string]string{
		"INFERYARD_CORE_LOCALOWNER_HELPER":    "1",
		"INFERYARD_CORE_LOCALOWNER_HTTP_ADDR": fmt.Sprintf("127.0.0.1:%d", keepPort),
		"INFERYARD_CORE_LOCALOWNER_GATE_FILE": gateFile,
	}
	if keepSt, kErr := cliSvc.startManagedServiceLocked(keepStartup, "qwen3-llama-8192", "svc-r3-keep", 0, ws); kErr != nil || keepSt.State != "starting" {
		t.Fatalf("start svc-r3-keep: st=%+v err=%+v", keepSt, kErr)
	}
	if err := cliSvc.ShutdownWithOptions(ctx, false); err != nil {
		t.Fatalf("cliSvc keep shutdown: %v", err)
	}
	if err := os.WriteFile(gateFile, []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}
	keepPublished := false
	for dl := time.Now().Add(5 * time.Second); time.Now().Before(dl); time.Sleep(40 * time.Millisecond) {
		for _, r := range peer.GatewayRoutes() {
			if r.ServiceID == "svc-r3-keep" {
				keepPublished = true
			}
		}
		if keepPublished {
			break
		}
	}
	if !keepPublished {
		cur, ok := peer.ManagedService("svc-r3-keep")
		t.Fatalf("peer never saw svc-r3-keep ready after launcher keep-exit: ok=%v st=%+v", ok, cur)
	}
	if err := peer.StopManagedServiceAndWait(ctx, "svc-r3-keep"); err != nil {
		t.Fatalf("peer stop svc-r3-keep: %+v", err)
	}
}
