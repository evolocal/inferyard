package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/remote"
)

func TestResolveStateDirAndStrictCAVerification(t *testing.T) {
	customDir := t.TempDir()
	t.Setenv(StateDirEnvVar, customDir)
	gotEnv, err := ResolveStateDir("")
	if err != nil || gotEnv != filepath.Clean(customDir) {
		t.Fatalf("ResolveStateDir(\"\") = %q (err=%v), want %q", gotEnv, err, customDir)
	}
	explicitDir := t.TempDir()
	gotExplicit, err := ResolveStateDir(explicitDir)
	if err != nil || gotExplicit != filepath.Clean(explicitDir) {
		t.Fatalf("ResolveStateDir(explicit) = %q (err=%v), want %q", gotExplicit, err, explicitDir)
	}
	relResolved, err := ResolveStateDir(filepath.Join(".", "relative-node-state"))
	if err != nil || !filepath.IsAbs(relResolved) {
		t.Fatalf("expected absolute stateDir for relative input, got %q (err=%v)", relResolved, err)
	}

	// Verify strict CA validation rejects a Hub signed by an unrelated CA.
	h1 := startPairedHubHarness(t)
	h2 := startPairedHubHarness(t)
	creds, err := LoadCredentials(h1.stateDir)
	if err != nil {
		t.Fatalf("LoadCredentials: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, err := remote.DialControlV2(ctx, h2.hubAddr, creds.TLSConfig)
	if err == nil {
		_ = conn.Close()
		t.Fatal("expected TLS verification failure when dialing Hub with foreign CA")
	}
}

func TestAgentDirectRPCsCancelAndTunnel(t *testing.T) {
	h := startPairedHubHarness(t)
	echoProc := startStandaloneEchoProc(t)
	writePythonServiceReceipt(t, h.stateDir, "svc-live", echoProc.pid, echoProc.startTicks, echoProc.port, "running")
	// Stale receipt with mismatched start_ticks must not be adopted or stopped.
	writePythonServiceReceipt(t, h.stateDir, "svc-stale", echoProc.pid, echoProc.startTicks+999, echoProc.port, "running")

	slowStarted := make(chan string, 1)
	var slowCancelObserved atomic.Bool
	agent, err := NewAgent(AgentOptions{
		StateDir:       h.stateDir,
		CLIVersion:     "0.0.45",
		InitialBackoff: 20 * time.Millisecond,
		CustomRPCHandler: func(ctx context.Context, method string, _ json.RawMessage) (any, *remote.RPCError) {
			if method != "test.slow" {
				return nil, &remote.RPCError{Code: "method_not_found", Message: method}
			}
			select {
			case slowStarted <- "started":
			default:
			}
			<-ctx.Done()
			slowCancelObserved.Store(true)
			return nil, &remote.RPCError{Code: "cancelled", Message: "request cancelled"}
		},
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}

	agentCtx, cancelAgent := context.WithCancel(context.Background())
	var agentErr error
	agentDone := make(chan struct{})
	go func() {
		defer close(agentDone)
		agentErr = agent.Run(agentCtx)
	}()
	t.Cleanup(func() {
		cancelAgent()
		<-agentDone
	})

	waitHubEvent(t, h.events, remote.HubEventPeerConnected)
	peer, ok := h.hub.Peer(h.nodeID)
	if !ok {
		t.Fatal("expected connected peer on Hub")
	}
	v2Peer, ok := peer.(remote.ControlV2Peer)
	if !ok || v2Peer.ProtocolVersion() != remote.ProtocolVersionV2 {
		t.Fatalf("expected ControlV2Peer v2, got %T", peer)
	}
	if gotTransport := v2Peer.Info().Transport; gotTransport != "mtls" {
		t.Fatalf("expected peer Info.Transport == \"mtls\", got %q", gotTransport)
	}

	// 1. node.ping reports protocol_version=2 and verified-only adopted_services.
	var pingRes struct {
		OK              bool                        `json:"ok"`
		NodeID          string                      `json:"node_id"`
		CLIVersion      string                      `json:"cli_version"`
		ProtocolVersion int                         `json:"protocol_version"`
		AdoptedServices []remote.AdoptedServiceInfo `json:"adopted_services"`
	}
	if err := v2Peer.Call(context.Background(), remote.MethodNodePing, map[string]any{}, &pingRes); err != nil {
		t.Fatalf("node.ping: %v", err)
	}
	if !pingRes.OK || pingRes.NodeID != h.nodeID || pingRes.ProtocolVersion != 2 || pingRes.CLIVersion != "0.0.45" {
		t.Fatalf("unexpected node.ping response: %+v", pingRes)
	}
	if len(pingRes.AdoptedServices) != 1 || pingRes.AdoptedServices[0].ServiceID != "svc-live" || pingRes.AdoptedServices[0].PID != echoProc.pid {
		t.Fatalf("expected only svc-live adopted, got %+v", pingRes.AdoptedServices)
	}

	// 2. service.list returns svc-live running and svc-stale exited.
	var listRes struct {
		Services []ServiceRecord `json:"services"`
	}
	if err := v2Peer.Call(context.Background(), remote.MethodServiceList, map[string]any{}, &listRes); err != nil {
		t.Fatalf("service.list: %v", err)
	}
	if len(listRes.Services) != 2 {
		t.Fatalf("expected 2 service records, got %+v", listRes.Services)
	}
	statuses := map[string]string{}
	for _, svc := range listRes.Services {
		statuses[svc.ServiceID] = svc.Status
	}
	if statuses["svc-live"] != "running" || statuses["svc-stale"] != "exited" {
		t.Fatalf("unexpected service statuses: %+v", statuses)
	}

	// 3. rpc_cancel cancels an in-flight RPC to terminal state cancelled.
	const cancelReqID = "req-cancel-1"
	callErrCh := make(chan error, 1)
	go func() {
		var ignored map[string]any
		callErrCh <- v2Peer.CallWithID(context.Background(), cancelReqID, "test.slow", map[string]any{}, &ignored)
	}()
	select {
	case <-slowStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for slow RPC to start")
	}
	termState, err := v2Peer.Cancel(context.Background(), cancelReqID)
	if err != nil {
		t.Fatalf("v2Peer.Cancel: %v", err)
	}
	if termState != remote.RPCStateCancelled || !slowCancelObserved.Load() {
		t.Fatalf("expected terminal cancelled & handler cancellation; state=%q observed=%v", termState, slowCancelObserved.Load())
	}
	if callErr := <-callErrCh; callErr == nil {
		t.Fatal("expected cancelled RPC call to return error")
	}

	// 4. OpenTunnel streams real TCP bytes to the adopted standalone listener.
	tunInfo, err := h.hub.OpenTunnel(context.Background(), remote.OpenTunnelRequest{
		NodeID:     h.nodeID,
		ServiceID:  "svc-live",
		RemotePort: echoProc.port,
	})
	if err != nil {
		t.Fatalf("OpenTunnel: %v", err)
	}
	t.Cleanup(func() { _ = h.hub.CloseTunnel(tunInfo.TunnelID) })
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", tunInfo.LocalPort), 3*time.Second)
	if err != nil {
		t.Fatalf("dial local tunnel: %v", err)
	}
	defer func() { _ = conn.Close() }()
	assertEchoRoundTrip(t, conn, []byte("hello-control-v2-tunnel"))

	// Unauthorized port must be rejected by AllowsTunnelPort.
	if agent.AllowsTunnelPort(echoProc.port, "svc-stale") || agent.AllowsTunnelPort(echoProc.port+1, "svc-live") {
		t.Fatal("expected unauthorized service/port tunnel check to return false")
	}

	// 5. service.stop fails closed on mismatched start_ticks without killing echoProc.
	var stopIgnored map[string]any
	stopErr := v2Peer.Call(context.Background(), remote.MethodServiceStop, map[string]any{"service_id": "svc-stale"}, &stopIgnored)
	var rpcErr *remote.RPCError
	if !errors.As(stopErr, &rpcErr) || rpcErr.Code != "process_identity_mismatch" {
		t.Fatalf("expected process_identity_mismatch RPCError, got %v", stopErr)
	}
	if !echoProc.isAlive() {
		t.Fatal("standalone echo process must remain alive after mismatched stop attempt")
	}

	// 6. Shutting down agent must NOT kill adopted standalone service.
	cancelAgent()
	<-agentDone
	if agentErr != nil {
		t.Fatalf("agent.Run shutdown error: %v", agentErr)
	}
	if !echoProc.isAlive() {
		t.Fatal("adopted standalone service was killed when agent exited")
	}
}

func TestReceiptStoreStopServiceVerifiedAndFailClosed(t *testing.T) {
	stateDir := t.TempDir()
	proc := startStandaloneEchoProc(t)
	writePythonServiceReceipt(t, stateDir, "svc-real", proc.pid, proc.startTicks, proc.port, "running")
	writePythonServiceReceipt(t, stateDir, "svc-wrong-ticks", proc.pid, proc.startTicks+12345, proc.port, "running")

	store := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, AllowedPorts: []int{19999}})
	if !store.AllowsTunnelPort(19999, "") || store.AllowsTunnelPort(19998, "") {
		t.Fatal("expected AllowedPorts allowlist to match only configured port")
	}

	failClosedStore := NewReceiptStore(ReceiptStoreOptions{
		StateDir: stateDir,
		Ops:      proctree.Ops{ReadTicks: func(int64) (int64, error) { return 0, os.ErrPermission }},
	})
	if len(failClosedStore.AdoptedServices()) != 0 || failClosedStore.AllowsTunnelPort(proc.port, "svc-real") {
		t.Fatal("expected unreadable process ticks to fail closed")
	}

	if _, err := store.StopService(context.Background(), "svc-wrong-ticks", 2*time.Second); !errors.Is(err, ErrProcessIdentityMismatch) {
		t.Fatalf("expected ErrProcessIdentityMismatch, got %v", err)
	}
	if !proc.isAlive() {
		t.Fatal("process must stay alive when start_ticks mismatched")
	}

	stopped, err := store.StopService(context.Background(), "svc-real", 3*time.Second)
	if err != nil {
		t.Fatalf("StopService(svc-real): %v", err)
	}
	if stopped.Status != "stopped" || stopped.State != "stopped" || proc.isAlive() {
		t.Fatalf("expected verified service stopped, got %+v alive=%v", stopped, proc.isAlive())
	}
	raw, err := os.ReadFile(filepath.Join(stateDir, "services", "svc-real", "receipt.json"))
	if err != nil {
		t.Fatalf("read updated receipt: %v", err)
	}
	var persisted map[string]any
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatalf("decode updated receipt: %v", err)
	}
	if persisted["status"] != "stopped" || persisted["model_name"] != "TestModel" {
		t.Fatalf("expected receipt updated preserving existing fields, got %+v", persisted)
	}
}
