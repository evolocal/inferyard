package core

import (
	"context"
	"inferyard/studio/internal/remote"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestNodeStoreHasNoSecretsAndFiltersCorruption(t *testing.T) {
	hub := newMockRemoteHub()
	hub.paired = remote.PairedNodeCredentials{
		NodeID: "node-a", DisplayName: "Node A", Hostname: "host-a", Platform: "linux/amd64",
		PairedAt: time.Now().UTC(), CertSerial: "serial-secret", CertFingerprint: "fingerprint-only",
	}
	svc, _ := newNodeTestService(t, hub)
	_, apiErr := svc.DecideNodePairing(remote.PairingDecision{RequestID: "req", Option: remote.PairingApprove})
	mustAPI(t, apiErr)
	dbPath := filepath.Join(filepath.Dir(svc.settingsPath), StudioDBFileName)
	raw, err := os.ReadFile(dbPath)
	must(t, err)
	for _, secret := range []string{"serial-secret", "fingerprint-only"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("studio.db contains credential field %q", secret)
		}
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(dbPath); err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("studio.db mode = %v, err=%v", info.Mode(), err)
		}
	}
	path := filepath.Join(filepath.Dir(svc.settingsPath), "nodes.json")
	mustWriteFile(t, path, []byte(`{"version":1,"nodes":[{"node_id":"../bad","transport":"mtls"},{"node_id":"node-ok","transport":"mtls"},{"node_id":"node-legacy-ssh","transport":"ssh_reverse","ssh_command_safe":"ssh gpu@example.test"}]}`), 0o600)
	if records, name, err := loadNodeStore(path); err != nil || name != "" || len(records) != 2 || records["node-ok"].NodeID != "node-ok" || records["node-legacy-ssh"].SSHCommandSafe != "ssh gpu@example.test" {
		t.Fatalf("corrupt records not filtered or legacy ssh_reverse not preserved: records=%+v err=%v", records, err)
	}
	mustWriteFile(t, path, []byte(`not-json`), 0o600)
	if records, _, err := loadNodeStore(path); err != nil || len(records) != 0 {
		t.Fatalf("malformed store must not fail startup: records=%+v err=%v", records, err)
	}
}

func TestNodeOperationsIgnoreActiveViewAndPreserveOpaquePath(t *testing.T) {
	ctx := context.Background()
	hub := newMockRemoteHub()
	peerA, peerB := newMockNodePeer("node-a", "windows/amd64"), newMockNodePeer("node-b", "windows/amd64")
	hub.peers[peerA.info.NodeID], hub.peers[peerB.info.NodeID] = peerA, peerB
	for _, peer := range []*mockNodePeer{peerA, peerB} {
		peer.responses[remote.MethodServiceStart] = map[string]any{"service": map[string]any{"service_id": "same-service", "state": "running"}}
		peer.responses[remote.MethodServiceStop] = map[string]any{"service": map[string]any{"service_id": "same-service", "state": "stopping"}}
	}
	svc, _ := newNodeTestService(t, hub)
	req := StandaloneStartRequest{Model: `C:\Models\Qwen3.gguf`, Engine: "llama.cpp", ContextSize: 4096}
	_, apiErr := svc.StartTargetService(ctx, "node-a", req)
	mustAPI(t, apiErr)
	mustAPI(t, svc.SetActiveViewNodeID("node-b"))
	_, apiErr = svc.StartTargetService(ctx, "node-b", req)
	mustAPI(t, apiErr)
	_, apiErr = svc.StopNodeService(ctx, "node-a", "same-service")
	mustAPI(t, apiErr)
	if len(peerA.methodCalls(remote.MethodServiceStop)) != 1 || len(peerB.methodCalls(remote.MethodServiceStop)) != 0 {
		t.Fatalf("stop routed by active view: A=%+v B=%+v", peerA.calls, peerB.calls)
	}
	if params := nodeRPCParams[map[string]any](t, peerA, remote.MethodServiceStart); params["model"] != req.Model {
		t.Fatalf("opaque Windows path changed: %+v", params)
	}
	stateA, _ := svc.Node("node-a")
	stateB, _ := svc.Node("node-b")
	if len(stateA.Services) != 1 || len(stateB.Services) != 1 || stateA.Services[0].State != "stopping" || stateB.Services[0].State != "running" {
		t.Fatalf("same-name services not isolated: A=%+v B=%+v", stateA.Services, stateB.Services)
	}

	peerB.mu.Lock()
	beforeCalls := len(peerB.calls)
	peerB.mu.Unlock()
	must(t, svc.Shutdown(ctx))
	peerB.mu.Lock()
	afterCalls, closeCount := len(peerB.calls), peerB.closeCount
	peerB.mu.Unlock()
	if hub.closeCount != 1 || afterCalls != beforeCalls || closeCount != 0 {
		t.Fatalf("shutdown touched remote workloads: hub closes=%d extra calls=%d peer closes=%d", hub.closeCount, afterCalls-beforeCalls, closeCount)
	}
}
