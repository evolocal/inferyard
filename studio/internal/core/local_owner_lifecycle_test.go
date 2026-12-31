package core

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"inferyard/studio/internal/localnode"
)

func TestLocalOwnerBridgeMetadataAndReconnectAcrossDaemonRestart(t *testing.T) {
	ctx := context.Background()
	stateDir, err := os.MkdirTemp("", "ln-core-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(stateDir) })

	d1, err := localnode.Start(localnode.Config{
		StateDir:          stateDir,
		Version:           "0.9.0",
		AdoptPollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := connectLocalOwner(ctx, &localnode.DialConfig{
		StateDir:        stateDir,
		SocketPath:      d1.SocketPath(),
		ExpectedVersion: "9.9.9",
	}); !errors.Is(err, localnode.ErrVersionMismatch) {
		_ = d1.Close()
		t.Fatalf("expected ErrVersionMismatch on connectLocalOwner, got %v", err)
	}

	bridge, err := connectLocalOwner(ctx, &localnode.DialConfig{
		StateDir:           stateDir,
		SocketPath:         d1.SocketPath(),
		ClientID:           "studio-bridge-1",
		ClientKind:         localnode.ClientKindStudio,
		ExpectedVersion:    "0.9.0",
		MinProtocolVersion: localnode.CurrentProtocolVersion,
	})
	if err != nil {
		_ = d1.Close()
		t.Fatalf("connectLocalOwner: %v", err)
	}
	svc := &Service{ctx: ctx, localOwner: bridge}

	merged := mergeLocalOwnedServices(nil, []localnode.ServiceRecord{
		{
			ServiceID: "svc-meta",
			Cmd:       "/usr/bin/llama-server",
			Args:      []string{"--port", "18080"},
			PID:       1234,
			State:     localnode.ServiceStateRunning,
			Endpoint:  "http://127.0.0.1:18080",
			Port:      18080,
			Model:     "qwen3-8b",
			Engine:    "llama-cpp",
			LogFile:   filepath.Join(stateDir, "svc.log"),
			ExtraArgs: []string{"--ctx-size", "4096"},
			Origin:    EngineOriginStandalone,
		},
	})
	if len(merged) != 1 {
		_ = d1.Close()
		t.Fatalf("expected 1 merged service, got %+v", merged)
	}
	got := merged[0]
	if got.Endpoint != "http://127.0.0.1:18080" || got.Port != 18080 || got.Model != "qwen3-8b" ||
		got.Family != "llama-cpp" || got.LogPath != filepath.Join(stateDir, "svc.log") ||
		!slices.Equal(got.ExtraArgs, []string{"--ctx-size", "4096"}) {
		_ = d1.Close()
		t.Fatalf("mergeLocalOwnedServices dropped daemon metadata: %+v", got)
	}

	if err := d1.Close(); err != nil {
		t.Fatal(err)
	}
	d2, err := localnode.Start(localnode.Config{
		StateDir:          stateDir,
		Version:           "0.9.0",
		AdoptPollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("restart daemon: %v", err)
	}
	defer func() { _ = d2.Close() }()

	if _, apiErr := svc.StopLocalOwnedService(ctx, "nonexistent-svc"); apiErr == nil || apiErr.Code != "not_found" {
		t.Fatalf("expected reconnect + not_found after daemon restart, got %+v", apiErr)
	}
	if err := d2.Close(); err != nil {
		t.Fatal(err)
	}
	d3, err := localnode.Start(localnode.Config{
		StateDir:          stateDir,
		Version:           "9.9.9-incompatible",
		AdoptPollInterval: 50 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("start mismatched daemon: %v", err)
	}
	defer func() { _ = d3.Close() }()
	for attempt := range 2 {
		if err := bridge.syncBusIfChanged(ctx, nil); err == nil {
			t.Fatalf("attempt %d: expected version mismatch error from syncBusIfChanged, got nil", attempt)
		}
		var slice NodeRuntimeSlice
		if err := svc.mergeLocalOwnerIntoSlice(&slice); err == nil {
			t.Fatalf("attempt %d: expected version mismatch error from mergeLocalOwnerIntoSlice, got nil", attempt)
		}
	}
	if err := bridge.disconnect(ctx, false); err != nil {
		t.Fatalf("disconnect after closed previous client failed: %v", err)
	}
}
