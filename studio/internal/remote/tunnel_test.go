package remote

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func TestTunnelBidirectionalStreamGuardsAndClose(t *testing.T) {
	h := startTestHub(t)
	paired, cert := approvePairing(t, h)
	echoAddr, echoPort := startEchoServer(t)
	v2 := startV2TestNode(t, h, cert, ControlV2Hello{
		NodePeerInfo:    NodePeerInfo{NodeID: paired.NodeID, Hostname: "gpu-node", Platform: "linux/amd64"},
		ProtocolVersion: ProtocolVersionV2,
	}, echoAddr)
	defer v2.close()
	h.waitEvent(t, HubEventPeerConnected)

	info, err := h.hub.OpenTunnel(context.Background(), OpenTunnelRequest{
		NodeID: paired.NodeID, ServiceID: "svc-test", RemotePort: echoPort,
	})
	must(t, err)
	conn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", info.LocalPort))
	must(t, err)
	payload := make([]byte, 512*1024+137)
	for i := range payload {
		payload[i] = byte(i*31 + 7)
	}
	wErr := make(chan error, 1)
	go func() { _, err := conn.Write(payload); wErr <- err }()
	got := make([]byte, len(payload))
	_, err = io.ReadFull(conn, got)
	must(t, err)
	must(t, <-wErr)
	if sha256.Sum256(got) != sha256.Sum256(payload) {
		t.Fatal("tunnel payload corrupted")
	}
	must(t, h.hub.CloseTunnel(info.TunnelID))
	_ = conn.Close()
	h.waitEvent(t, HubEventTunnelClosed)
	if err := h.hub.CloseTunnel(info.TunnelID); !errors.Is(err, ErrTunnelNotFound) {
		t.Fatalf("second close err = %v", err)
	}

	// Unknown stream rejected; invalid streamID rejected by DialTunnelV1; port exhaustion reported.
	if _, err := DialTunnelV1(context.Background(), h.hub.Addr(), h.clientTLSConfig(&cert), "bad\nstream"); err == nil {
		t.Fatal("expected invalid stream ID error")
	}
	badConn, badReader := h.dialTLS(t, &cert)
	_, _ = io.WriteString(badConn, HandshakeTunnelPrefix+"unknown\n")
	_ = badConn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := readWireLine(badReader, 32); err == nil {
		t.Fatal("unknown tunnel stream accepted")
	}
	occ, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", DefaultTunnelMin))
	must(t, err)
	defer occ.Close()
	h.hub.cfg.TunnelPortMax = DefaultTunnelMin
	if _, err := h.hub.OpenTunnel(context.Background(), OpenTunnelRequest{
		NodeID: paired.NodeID, ServiceID: "svc-test", RemotePort: echoPort,
	}); !errors.Is(err, ErrTunnelPortExhaust) {
		t.Fatalf("expected ErrTunnelPortExhaust, got %v", err)
	}

	// Late delivery after close immediately closes conn.
	p := &pendingTunnelStream{nodeID: "n1", ready: make(chan net.Conn, 1), done: make(chan struct{})}
	p.close()
	c1, c2 := net.Pipe()
	defer c2.Close()
	if p.deliver(c1) {
		t.Fatal("deliver succeeded after close")
	}
	if _, err := c2.Read(make([]byte, 1)); err == nil {
		t.Fatal("late conn was not closed")
	}
}
