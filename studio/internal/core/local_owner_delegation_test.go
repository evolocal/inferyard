package core

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/localnode"
)

func TestCoreLocalOwnerDelegationHelper(_ *testing.T) {
	if os.Getenv("INFERYARD_CORE_LOCALOWNER_HELPER") != "1" {
		return
	}
	fmt.Println("localowner_helper_stdout_ok")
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
