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
	"testing/synctest"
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

	if _, err := DialTunnelV1(context.Background(), h.hub.Addr(), h.clientTLSConfig(&cert), "bad\nstream"); err == nil {
		t.Fatal("expected invalid stream ID error")
	}
	badConn, badReader := h.dialTLS(t, &cert)
	_, _ = io.WriteString(badConn, HandshakeTunnelPrefix+"unknown\n")
	_ = badConn.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := readWireLine(badReader, 32); err == nil {
		t.Fatal("unknown tunnel stream accepted")
	}
	occ, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	defer occ.Close()
	occPort := occ.Addr().(*net.TCPAddr).Port
	h.hub.cfg.TunnelPortMin = occPort
	h.hub.cfg.TunnelPortMax = occPort
	if _, err := h.hub.OpenTunnel(context.Background(), OpenTunnelRequest{
		NodeID: paired.NodeID, ServiceID: "svc-test", RemotePort: echoPort,
	}); !errors.Is(err, ErrTunnelPortExhaust) {
		t.Fatalf("expected ErrTunnelPortExhaust, got %v", err)
	}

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

	wantResp := bytes.Repeat([]byte("RESP_CHUNK_0123456789_ABCDEF!\n"), 2048)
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

func TestTunnelConnectWaitTimeoutMatchesRouteKind(t *testing.T) {
	newSyntheticHubAndTunnel := func(routeKind string) (*hub, *controlV2Peer, *nodeTunnel) {
		h := &hub{
			ctx:            context.Background(),
			peers:          map[string]*controlV2Peer{},
			pendingStreams: map[string]*pendingTunnelStream{},
		}
		peer := &controlV2Peer{
			hub:    h,
			nodeID: "node-route-test",
			highTx: make(chan ControlV2Frame, 4),
			done:   make(chan struct{}),
			info:   NodePeerInfo{NodeID: "node-route-test", RouteKind: routeKind},
		}
		h.peers[peer.nodeID] = peer
		tun := &nodeTunnel{
			hub:   h,
			info:  TunnelInfo{TunnelID: "tun-1", NodeID: peer.nodeID, ServiceID: "svc-1", RemotePort: 8080},
			done:  make(chan struct{}),
			conns: map[net.Conn]struct{}{},
		}
		return h, peer, tun
	}

	t.Run("tailscale_route_waits_past_15s_and_relays", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h, peer, tun := newSyntheticHubAndTunnel(RouteKindTailscale)
			clientEnd, localEnd := net.Pipe()
			defer clientEnd.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				tun.handleLocal(localEnd)
			}()

			frame := <-peer.highTx
			if frame.Type != ControlV2FrameOpenTunnel || frame.StreamID == "" {
				t.Fatalf("unexpected control frame: %+v", frame)
			}
			time.Sleep(16 * time.Second)

			h.mu.RLock()
			pending := h.pendingStreams[frame.StreamID]
			h.mu.RUnlock()
			if pending == nil {
				t.Fatalf("tailscale pending stream %q expired before 16s", frame.StreamID)
			}
			remoteEnd, peerEnd := net.Pipe()
			if !pending.deliver(remoteEnd) {
				t.Fatal("tailscale pending stream rejected delivery at 16s")
			}
			go func() {
				_, _ = io.WriteString(peerEnd, "tsnet-hub-ok")
				_ = peerEnd.Close()
			}()
			got, err := io.ReadAll(clientEnd)
			if err != nil || string(got) != "tsnet-hub-ok" {
				t.Fatalf("relay over 16s tailscale tunnel got %q err=%v", string(got), err)
			}
			<-done
		})
	})

	t.Run("lan_route_keeps_15s_timeout_and_closes_late_conn", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h, peer, tun := newSyntheticHubAndTunnel(RouteKindLAN)
			clientEnd, localEnd := net.Pipe()
			defer clientEnd.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				tun.handleLocal(localEnd)
			}()

			frame := <-peer.highTx
			h.mu.RLock()
			pending := h.pendingStreams[frame.StreamID]
			h.mu.RUnlock()
			if pending == nil {
				t.Fatalf("missing pending stream %q", frame.StreamID)
			}

			time.Sleep(peerWriteTimeout + 100*time.Millisecond)
			<-done

			h.mu.RLock()
			stillTracked := h.pendingStreams[frame.StreamID] != nil
			h.mu.RUnlock()
			if stillTracked {
				t.Fatalf("LAN pending stream %q was not removed after 15s timeout", frame.StreamID)
			}
			lateA, lateB := net.Pipe()
			defer lateB.Close()
			if pending.deliver(lateA) {
				t.Fatal("late LAN stream unexpectedly accepted after timeout")
			}
			if _, err := lateB.Read(make([]byte, 1)); err == nil {
				t.Fatal("late LAN stream connection was not closed")
			}
		})
	})

	t.Run("tailscale_route_cancels_promptly_on_tunnel_close", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			h, peer, tun := newSyntheticHubAndTunnel(RouteKindTailscale)
			clientEnd, localEnd := net.Pipe()
			defer clientEnd.Close()
			done := make(chan struct{})
			go func() {
				defer close(done)
				tun.handleLocal(localEnd)
			}()

			frame := <-peer.highTx
			time.Sleep(time.Second)
			started := time.Now()
			close(tun.done)
			<-done
			if elapsed := time.Since(started); elapsed > time.Second {
				t.Fatalf("tailscale handleLocal did not exit promptly on cancel: %v", elapsed)
			}
			h.mu.RLock()
			stillTracked := h.pendingStreams[frame.StreamID] != nil
			h.mu.RUnlock()
			if stillTracked {
				t.Fatalf("pending stream %q leaked after tunnel cancel", frame.StreamID)
			}
		})
	})
}
