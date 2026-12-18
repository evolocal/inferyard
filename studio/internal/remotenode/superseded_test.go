package remotenode

import (
	"context"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
)

func TestPeerSupersededCleanExitWithoutReconnectFight(t *testing.T) {
	h := startPairedHubHarness(t)
	echoProc := startStandaloneEchoProc(t)
	writePythonServiceReceipt(t, h.stateDir, "svc-echo", echoProc.pid, echoProc.startTicks, echoProc.port, "running")

	// Start initial direct v2 agent for nodeID.
	directAgent, err := NewAgent(AgentOptions{
		StateDir:       h.stateDir,
		CLIVersion:     "0.0.45-managed",
		InitialBackoff: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewAgent direct: %v", err)
	}
	directCtx, cancelDirect := context.WithCancel(context.Background())
	directDone := make(chan error, 1)
	directExited := make(chan struct{})
	go func() {
		defer close(directExited)
		directDone <- directAgent.Run(directCtx)
	}()
	t.Cleanup(func() { cancelDirect(); <-directExited })
	waitDirectVersion(t, h.hub, h.nodeID, "0.0.45-managed")

	// Start replacement direct v2 agent connecting for the same nodeID.
	replacementAgent, err := NewAgent(AgentOptions{
		StateDir:       h.stateDir,
		CLIVersion:     "0.0.46-managed",
		InitialBackoff: 15 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewAgent replacement: %v", err)
	}
	replCtx, cancelRepl := context.WithCancel(context.Background())
	replDone := make(chan struct{})
	go func() {
		defer close(replDone)
		_ = replacementAgent.Run(replCtx)
	}()
	t.Cleanup(func() {
		cancelRepl()
		<-replDone
	})

	// Superseded direct agent must receive peer.superseded and exit nil cleanly without reconnect-fighting.
	select {
	case runErr := <-directDone:
		if runErr != nil {
			t.Fatalf("expected superseded direct Agent.Run to exit nil, got %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for superseded direct agent to exit")
	}

	waitDirectVersion(t, h.hub, h.nodeID, "0.0.46-managed")
	time.Sleep(200 * time.Millisecond)
	peer, ok := h.hub.Peer(h.nodeID)
	if !ok || !peer.Connected() {
		t.Fatal("expected replacement direct peer to remain stably connected")
	}
	var pingRes map[string]any
	if err := peer.Call(context.Background(), remote.MethodNodePing, map[string]any{}, &pingRes); err != nil {
		t.Fatalf("replacement peer node.ping failed: %v", err)
	}
	if pingRes["cli_version"] != "0.0.46-managed" {
		t.Fatalf("expected replacement peer to hold control connection, got ping=%+v", pingRes)
	}
	if !echoProc.isAlive() {
		t.Fatal("standalone echo service died during peer supersession")
	}
}

func waitDirectVersion(t *testing.T, hub remote.Hub, nodeID, wantVersion string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if peer, ok := hub.Peer(nodeID); ok && peer.Connected() && peer.Info().CLIVersion == wantVersion {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for direct peer version %q", wantVersion)
}
