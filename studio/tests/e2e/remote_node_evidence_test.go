package e2e

import (
	"context"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/remote"
)

func newPairingService(t *testing.T, env *Env) *core.Service {
	t.Helper()
	svc, err := core.New(context.Background(), env.Options)
	mustOK(t, err, "core.New")
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		mustOK(t, svc.Shutdown(ctx), "shutdown pairing service")
	})
	return svc
}

func verifyLANPeer(t *testing.T, svc *core.Service, hub remote.Hub, pairReq remote.PairingRequest, nodeID string) {
	t.Helper()
	waitNode(t, svc, nodeID, parseEnvDuration("INFERYARD_LAN_AGENT_TIMEOUT", 60*time.Second), 150*time.Millisecond, "LAN peer online", func(s core.NodeSnapshot) bool { return s.Online })
	snap, _ := svc.Node(nodeID)
	require(t, strings.Contains(snap.Record.Platform, "/"), "expected os/arch platform, got %q", snap.Record.Platform)
	devResp, apiErr := svc.RefreshNodeDevice(context.Background(), nodeID)
	require(t, apiErr == nil && len(devResp.Snapshot) > 0, "cross-host RefreshNodeDevice failed: %+v %#v", devResp, apiErr)
	if evPath := strings.TrimSpace(os.Getenv("INFERYARD_LAN_EVIDENCE_FILE")); evPath != "" {
		peer, ok := hub.Peer(nodeID)
		require(t, ok && peer.Connected(), "LAN peer disconnected")
		srcIP := net.ParseIP(pairReq.SourceIP)
		require(t, srcIP != nil && !srcIP.IsLoopback(), "LAN evidence requires a remote peer")
		_, err := writeJSONIndentFile(evPath, map[string]any{
			"node_id": nodeID, "platform": snap.Record.Platform, "source_hint": pairReq.SourceHint,
			"route_kind": peer.Info().RouteKind, "device_rpc_ok": true, "snapshot_bytes": len(devResp.Snapshot),
		})
		mustOK(t, err, "write INFERYARD_LAN_EVIDENCE_FILE")
	}
}
