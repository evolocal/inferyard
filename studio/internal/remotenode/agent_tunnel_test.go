package remotenode

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
)

func TestAgentTunnelHalfClosePreservesFullResponse(t *testing.T) {
	hub := startTestHub(t)
	stateDir := t.TempDir()
	joined := pairTestNode(t, hub, stateDir)

	const numConns = 4
	wantResp := bytes.Repeat([]byte("AGENT_TUNNEL_RESPONSE_012345!\n"), 2048)
	backendSawEOF := make(chan struct{}, numConns)
	releaseResp := make(chan struct{})
	var releaseOnce sync.Once
	unlockResp := func() { releaseOnce.Do(func() { close(releaseResp) }) }
	defer unlockResp()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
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
				backendSawEOF <- struct{}{}
				<-releaseResp
				_, _ = conn.Write(wantResp)
			}(c)
		}
	}()
	backendPort := ln.Addr().(*net.TCPAddr).Port

	agent, err := NewAgent(AgentOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	if agent.receipts.allowedPorts == nil {
		agent.receipts.allowedPorts = map[int]struct{}{}
	}
	agent.receipts.allowedPorts[backendPort] = struct{}{}

	agentCtx, agentCancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() { doneCh <- agent.Run(agentCtx) }()
	defer func() {
		agentCancel()
		<-doneCh
	}()

	_ = waitPeerConnected(t, hub, joined.NodeID)

	ti, err := hub.OpenTunnel(context.Background(), remote.OpenTunnelRequest{
		NodeID:     joined.NodeID,
		ServiceID:  "svc-halfclose",
		RemotePort: backendPort,
	})
	if err != nil {
		t.Fatalf("OpenTunnel: %v", err)
	}
	defer hub.CloseTunnel(ti.TunnelID)

	var wg sync.WaitGroup
	for i := 0; i < numConns; i++ {
		wg.Go(func() {
			rawConn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", ti.LocalPort))
			if err != nil {
				t.Errorf("dial tunnel: %v", err)
				return
			}
			tcpConn := rawConn.(*net.TCPConn)
			defer tcpConn.Close()

			if _, err := tcpConn.Write([]byte("GET / HTTP/1.0\r\n\r\n")); err != nil {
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
				t.Errorf("end-to-end tunnel response mismatch: got %d bytes, want %d bytes", len(gotResp), len(wantResp))
			}
		})
	}
	for i := 0; i < numConns; i++ {
		select {
		case <-backendSawEOF:
		case <-time.After(3 * time.Second):
			unlockResp()
			wg.Wait()
			t.Fatalf("timed out waiting for backend EOF %d/%d", i+1, numConns)
		}
	}
	if active, _ := agent.tunnels.portStats(backendPort); active != numConns {
		unlockResp()
		wg.Wait()
		t.Fatalf("half-closed tunnels closed prematurely before response: active=%d want=%d", active, numConns)
	}
	unlockResp()
	wg.Wait()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		active, opened := agent.tunnels.portStats(backendPort)
		if active == 0 && opened == 4 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	active, opened := agent.tunnels.portStats(backendPort)
	t.Fatalf("tunnel stats not drained cleanly: active=%d opened=%d", active, opened)
}

func TestAgentTunnelCancelWhileHalfClosedDoesNotHang(t *testing.T) {
	hub := startTestHub(t)
	stateDir := t.TempDir()
	joined := pairTestNode(t, hub, stateDir)

	backendSawEOF := make(chan struct{}, 1)
	releaseBackend := make(chan struct{})
	var backendWG sync.WaitGroup
	defer func() {
		close(releaseBackend)
		backendWG.Wait()
	}()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			backendWG.Add(1)
			go func(conn net.Conn) {
				defer backendWG.Done()
				defer conn.Close()
				_, _ = io.ReadAll(conn)
				select {
				case backendSawEOF <- struct{}{}:
				default:
				}
				<-releaseBackend
			}(c)
		}
	}()
	backendPort := ln.Addr().(*net.TCPAddr).Port

	agent, err := NewAgent(AgentOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	if agent.receipts.allowedPorts == nil {
		agent.receipts.allowedPorts = map[int]struct{}{}
	}
	agent.receipts.allowedPorts[backendPort] = struct{}{}

	agentCtx, agentCancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() { doneCh <- agent.Run(agentCtx) }()

	_ = waitPeerConnected(t, hub, joined.NodeID)

	ti, err := hub.OpenTunnel(context.Background(), remote.OpenTunnelRequest{
		NodeID:     joined.NodeID,
		ServiceID:  "svc-cancel",
		RemotePort: backendPort,
	})
	if err != nil {
		agentCancel()
		<-doneCh
		t.Fatalf("OpenTunnel: %v", err)
	}
	defer hub.CloseTunnel(ti.TunnelID)

	rawConn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", ti.LocalPort))
	if err != nil {
		agentCancel()
		<-doneCh
		t.Fatal(err)
	}
	tcpConn := rawConn.(*net.TCPConn)
	defer tcpConn.Close()

	if _, err := tcpConn.Write([]byte("ping")); err != nil {
		agentCancel()
		<-doneCh
		t.Fatal(err)
	}
	if err := tcpConn.CloseWrite(); err != nil {
		agentCancel()
		<-doneCh
		t.Fatal(err)
	}

	select {
	case <-backendSawEOF:
	case <-time.After(2 * time.Second):
		agentCancel()
		<-doneCh
		t.Fatal("backend never observed half-close EOF")
	}

	agentCancel()
	select {
	case err := <-doneCh:
		if err != nil {
			t.Fatalf("Agent.Run returned error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Agent.Run hung on cancel while half-closed tunnel connection was active")
	}
}

func TestAgentTunnelServerHalfCloseAllowsClientAck(t *testing.T) {
	hub := startTestHub(t)
	stateDir := t.TempDir()
	joined := pairTestNode(t, hub, stateDir)

	wantResp := bytes.Repeat([]byte("SERVER_FIRST_HALF_CLOSE_DATA!\n"), 2048)
	wantAck := []byte("CLIENT_ACK_AFTER_SERVER_EOF")
	gotAckCh := make(chan []byte, 1)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				tcp := conn.(*net.TCPConn)
				if _, err := tcp.Write(wantResp); err != nil {
					return
				}
				if err := tcp.CloseWrite(); err != nil {
					return
				}
				ack, _ := io.ReadAll(tcp)
				select {
				case gotAckCh <- ack:
				default:
				}
			}(c)
		}
	}()
	backendPort := ln.Addr().(*net.TCPAddr).Port

	agent, err := NewAgent(AgentOptions{StateDir: stateDir})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	if agent.receipts.allowedPorts == nil {
		agent.receipts.allowedPorts = map[int]struct{}{}
	}
	agent.receipts.allowedPorts[backendPort] = struct{}{}

	agentCtx, agentCancel := context.WithCancel(context.Background())
	doneCh := make(chan error, 1)
	go func() { doneCh <- agent.Run(agentCtx) }()
	defer func() {
		agentCancel()
		<-doneCh
	}()

	_ = waitPeerConnected(t, hub, joined.NodeID)

	ti, err := hub.OpenTunnel(context.Background(), remote.OpenTunnelRequest{
		NodeID:     joined.NodeID,
		ServiceID:  "svc-reverse-halfclose",
		RemotePort: backendPort,
	})
	if err != nil {
		t.Fatalf("OpenTunnel: %v", err)
	}
	defer hub.CloseTunnel(ti.TunnelID)

	rawConn, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", ti.LocalPort))
	if err != nil {
		t.Fatal(err)
	}
	tcpConn := rawConn.(*net.TCPConn)
	defer tcpConn.Close()

	_ = tcpConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	gotResp, err := io.ReadAll(tcpConn)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(gotResp, wantResp) {
		t.Fatalf("server response mismatch: got %d bytes, want %d bytes", len(gotResp), len(wantResp))
	}
	if _, err := tcpConn.Write(wantAck); err != nil {
		t.Fatalf("write client ack after server EOF: %v", err)
	}
	if err := tcpConn.CloseWrite(); err != nil {
		t.Fatalf("client CloseWrite: %v", err)
	}

	select {
	case gotAck := <-gotAckCh:
		if !bytes.Equal(gotAck, wantAck) {
			t.Fatalf("backend ack mismatch: got %q, want %q", gotAck, wantAck)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("backend timed out waiting for client ack after server half-close")
	}
}
