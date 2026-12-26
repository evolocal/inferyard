package remote

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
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

func TestTunnelHalfClosePreservesFullResponse(t *testing.T) {
	h := startTestHub(t)
	paired, cert := approvePairing(t, h)

	wantResp := bytes.Repeat([]byte("RESP_CHUNK_0123456789_ABCDEF!\n"), 2048) // 61,440 bytes
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				if _, err := io.ReadAll(conn); err != nil {
					return
				}
				time.Sleep(15 * time.Millisecond)
				_, _ = conn.Write(wantResp)
			}(c)
		}
	}()
	backendPort := ln.Addr().(*net.TCPAddr).Port

	v2 := startV2TestNode(t, h, cert, ControlV2Hello{
		NodePeerInfo:    NodePeerInfo{NodeID: paired.NodeID, Hostname: "gpu-node", Platform: "linux/amd64"},
		ProtocolVersion: ProtocolVersionV2,
	}, ln.Addr().String())
	defer v2.close()
	h.waitEvent(t, HubEventPeerConnected)

	info, err := h.hub.OpenTunnel(context.Background(), OpenTunnelRequest{
		NodeID: paired.NodeID, ServiceID: "svc-halfclose", RemotePort: backendPort,
	})
	must(t, err)
	defer h.hub.CloseTunnel(info.TunnelID)

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Go(func() {
			rawConn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", info.LocalPort))
			if err != nil {
				t.Errorf("dial tunnel: %v", err)
				return
			}
			tcpConn := rawConn.(*net.TCPConn)
			defer tcpConn.Close()

			if _, err := tcpConn.Write([]byte("GET /v1/models HTTP/1.0\r\n\r\n")); err != nil {
				t.Errorf("write request: %v", err)
				return
			}
			if err := tcpConn.CloseWrite(); err != nil {
				t.Errorf("CloseWrite: %v", err)
				return
			}
			_ = tcpConn.SetReadDeadline(time.Now().Add(3 * time.Second))
			gotResp, err := io.ReadAll(tcpConn)
			if err != nil {
				t.Errorf("ReadAll: %v", err)
				return
			}
			if !bytes.Equal(gotResp, wantResp) {
				t.Errorf("response mismatch: got %d bytes, want %d bytes", len(gotResp), len(wantResp))
			}
		})
	}
	wg.Wait()
}

func TestTunnelHalfCloseShutdownAndPipeFallback(t *testing.T) {
	// 1. Non-CloseWrite connection (net.Pipe) must not deadlock when one side hits EOF.
	a1, a2 := net.Pipe()
	b1, b2 := net.Pipe()
	defer a1.Close()
	defer b2.Close()
	relayDone := make(chan struct{})
	go func() {
		defer close(relayDone)
		relayTunnelConns(a2, b1, nil, nil)
	}()
	go func() {
		_, _ = io.WriteString(a1, "hello")
		_ = a1.Close()
	}()
	got, err := io.ReadAll(b2)
	must(t, err)
	if string(got) != "hello" {
		t.Fatalf("pipe relay got %q, want hello", got)
	}
	select {
	case <-relayDone:
	case <-time.After(2 * time.Second):
		t.Fatal("relayTunnelConns deadlocked on net.Pipe EOF")
	}

	// 2. Closing a tunnel while a client connection is half-closed and waiting must exit promptly.
	h := startTestHub(t)
	paired, cert := approvePairing(t, h)
	backendAccepted := make(chan struct{}, 1)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.ReadAll(conn)
				select {
				case backendAccepted <- struct{}{}:
				default:
				}
				// Hold backend open until tunnel teardown closes it.
				time.Sleep(5 * time.Second)
			}(c)
		}
	}()
	v2 := startV2TestNode(t, h, cert, ControlV2Hello{
		NodePeerInfo:    NodePeerInfo{NodeID: paired.NodeID, Hostname: "gpu-node", Platform: "linux/amd64"},
		ProtocolVersion: ProtocolVersionV2,
	}, ln.Addr().String())
	defer v2.close()
	h.waitEvent(t, HubEventPeerConnected)

	info, err := h.hub.OpenTunnel(context.Background(), OpenTunnelRequest{
		NodeID: paired.NodeID, ServiceID: "svc-shutdown", RemotePort: ln.Addr().(*net.TCPAddr).Port,
	})
	must(t, err)
	rawConn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", info.LocalPort))
	must(t, err)
	tcpConn := rawConn.(*net.TCPConn)
	defer tcpConn.Close()
	_, err = tcpConn.Write([]byte("ping"))
	must(t, err)
	must(t, tcpConn.CloseWrite())
	select {
	case <-backendAccepted:
	case <-time.After(2 * time.Second):
		t.Fatal("backend never observed half-close EOF")
	}

	closeDone := make(chan error, 1)
	go func() { closeDone <- h.hub.CloseTunnel(info.TunnelID) }()
	select {
	case err := <-closeDone:
		must(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("CloseTunnel hung while half-closed connection was active")
	}
}
