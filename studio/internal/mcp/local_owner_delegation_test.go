package mcp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/localnode"
)

func TestMCPLocalOwnerHelper(_ *testing.T) {
	if os.Getenv("INFERYARD_MCP_LOCALOWNER_HELPER") != "1" {
		return
	}
	time.Sleep(30 * time.Second)
}

func TestMCPServiceToolsDelegateThroughCoreLocalOwner(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	stateDir, err := os.MkdirTemp("", "ln-mcp-deleg-*")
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

	dir := t.TempDir()
	svc, err := core.New(ctx, core.Options{
		SettingsPath:  filepath.Join(dir, "settings.json"),
		HostStatePath: filepath.Join(dir, "host.json"),
		LocalNode: &localnode.DialConfig{
			StateDir:           stateDir,
			SocketPath:         d.SocketPath(),
			ClientID:           "mcp-deleg-1",
			ClientKind:         localnode.ClientKindCLI,
			ExpectedVersion:    "0.9.0",
			MinProtocolVersion: localnode.CurrentProtocolVersion,
		},
	})
	if err != nil {
		t.Fatalf("core.New: %v", err)
	}
	t.Cleanup(func() { _ = svc.Shutdown(context.Background()) })

	if _, apiErr := svc.StartLocalOwnedService(ctx, localnode.StartServiceParams{
		ServiceID: "svc-mcp-1",
		Cmd:       os.Args[0],
		Args:      []string{"-test.run=^TestMCPLocalOwnerHelper$"},
		Env:       []string{"INFERYARD_MCP_LOCALOWNER_HELPER=1"},
		Retention: localnode.RetentionKeepOnExit,
		Endpoint:  "http://127.0.0.1:18191",
		Port:      18191,
		Model:     "mcp-demo.gguf",
		Engine:    "llama-cpp",
		Origin:    core.EngineOriginStandalone,
	}); apiErr != nil {
		t.Fatalf("StartLocalOwnedService: %+v", apiErr)
	}

	h := NewHandler(svc)
	listed, isErr := callTool(t, h, "services_list", M{})
	if isErr {
		t.Fatalf("services_list error: %+v", listed)
	}
	svcsRaw, _ := listed["services"].([]any)
	if len(svcsRaw) != 1 {
		t.Fatalf("services_list expected 1 daemon service, got %+v", listed)
	}
	got, isErr := callTool(t, h, "service_get", M{"service_id": "svc-mcp-1"})
	if isErr || got["service_id"] != "svc-mcp-1" {
		t.Fatalf("service_get unexpected payload: isErr=%v got=%+v", isErr, got)
	}

	stopRes, isErr := callTool(t, h, "service_stop", M{"service_id": "svc-mcp-1", "wait": true})
	if isErr {
		t.Fatalf("service_stop error: %+v", stopRes)
	}
	listedAfter, isErr := callTool(t, h, "services_list", M{})
	if isErr {
		t.Fatalf("services_list after stop error: %+v", listedAfter)
	}
	if svcsAfter, _ := listedAfter["services"].([]any); len(svcsAfter) != 0 {
		t.Fatalf("expected 0 services after service_stop, got %+v", listedAfter)
	}

	for i := range 2 {
		if _, apiErr := svc.StartLocalOwnedService(ctx, localnode.StartServiceParams{
			ServiceID: fmt.Sprintf("svc-mcp-all-%d", i),
			Cmd:       os.Args[0],
			Args:      []string{"-test.run=^TestMCPLocalOwnerHelper$"},
			Env:       []string{"INFERYARD_MCP_LOCALOWNER_HELPER=1"},
			Retention: localnode.RetentionKeepOnExit,
			Endpoint:  fmt.Sprintf("http://127.0.0.1:%d", 18192+i),
			Port:      18192 + i,
			Model:     "mcp-demo.gguf",
			Engine:    "llama-cpp",
			Origin:    core.EngineOriginStandalone,
		}); apiErr != nil {
			t.Fatalf("StartLocalOwnedService(%d): %+v", i, apiErr)
		}
	}
	stopAllRes, isErr := callTool(t, h, "services_stop_all", M{"confirm": true})
	if isErr {
		t.Fatalf("services_stop_all error: %+v", stopAllRes)
	}
	listedFinal, isErr := callTool(t, h, "services_list", M{})
	if isErr {
		t.Fatalf("services_list after stop_all error: %+v", listedFinal)
	}
	if svcsFinal, _ := listedFinal["services"].([]any); len(svcsFinal) != 0 {
		t.Fatalf("expected 0 services after services_stop_all, got %+v", listedFinal)
	}

	if err := d.Close(); err != nil {
		t.Fatalf("close daemon: %v", err)
	}
	if _, isErr := callTool(t, h, "services_list", M{}); !isErr {
		t.Fatalf("services_list must fail when localOwner daemon is offline")
	}
	if _, isErr := callTool(t, h, "service_get", M{"service_id": "svc-mcp-1"}); !isErr {
		t.Fatalf("service_get must fail when localOwner daemon is offline")
	}
	if _, isErr := callTool(t, h, "service_stop", M{"service_id": "svc-mcp-1", "wait": true}); !isErr {
		t.Fatalf("service_stop(wait=true) must fail when localOwner daemon is offline")
	}
}
