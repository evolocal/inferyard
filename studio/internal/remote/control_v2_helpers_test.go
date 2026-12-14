package remote

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func startEchoServer(t *testing.T) (string, int) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()
	return ln.Addr().String(), ln.Addr().(*net.TCPAddr).Port
}

func (h *testHub) clientTLSConfig(cert tls.Certificate) *tls.Config {
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		RootCAs:      h.hub.ca.pool,
		ServerName:   "localhost",
		Certificates: []tls.Certificate{cert},
	}
}

func dialReverseTunnel(h *testHub, cert tls.Certificate, streamID, targetAddr string) {
	remoteSvc, err := net.Dial("tcp", targetAddr)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := DialTunnelV1(ctx, h.hub.Addr(), h.clientTLSConfig(cert), streamID)
	if err != nil {
		_ = remoteSvc.Close()
		return
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); _, _ = io.Copy(stream, remoteSvc) }()
	go func() { defer wg.Done(); _, _ = io.Copy(remoteSvc, stream) }()
	wg.Wait()
	_ = stream.Close()
	_ = remoteSvc.Close()
}

type v2TestNode struct {
	conn        *tls.Conn
	highTx      chan ControlV2Frame
	lowTx       chan ControlV2Frame
	slowStarted chan string
	done        chan struct{}
	stopOnce    sync.Once
	stopCh      chan struct{}
	tunnelCount atomic.Int64
	cancelCount atomic.Int64
	inflightMu  sync.Mutex
	inflightCxl map[string]context.CancelFunc
}

func startV2TestNode(t *testing.T, h *testHub, cert tls.Certificate, hello ControlV2Hello, echoAddr string) *v2TestNode {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := DialControlV2(ctx, h.hub.Addr(), h.clientTLSConfig(cert))
	must(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	helloData, err := json.Marshal(hello)
	must(t, err)
	must(t, WriteControlV2Frame(conn, ControlV2Frame{
		Type: ControlV2FrameHello,
		Data: helloData,
	}))
	node := &v2TestNode{
		conn:        conn,
		highTx:      make(chan ControlV2Frame, 256),
		lowTx:       make(chan ControlV2Frame, 512),
		slowStarted: make(chan string, 16),
		done:        make(chan struct{}),
		stopCh:      make(chan struct{}),
		inflightCxl: make(map[string]context.CancelFunc),
	}
	reader := bufio.NewReaderSize(conn, 64*1024)
	go node.writeLoop()
	go node.readLoop(h, cert, reader, echoAddr)
	return node
}

func (n *v2TestNode) sendHigh(frame ControlV2Frame) {
	select {
	case n.highTx <- frame:
	case <-n.stopCh:
	}
}

func (n *v2TestNode) sendLow(frame ControlV2Frame) bool {
	select {
	case n.lowTx <- frame:
		return true
	case <-n.stopCh:
		return false
	}
}

func (n *v2TestNode) writeLoop() {
	for {
		select {
		case <-n.stopCh:
			return
		case frame := <-n.highTx:
			if err := WriteControlV2Frame(n.conn, frame); err != nil {
				n.close()
				return
			}
			continue
		default:
		}
		select {
		case <-n.stopCh:
			return
		case frame := <-n.highTx:
			if err := WriteControlV2Frame(n.conn, frame); err != nil {
				n.close()
				return
			}
		case frame := <-n.lowTx:
			if err := WriteControlV2Frame(n.conn, frame); err != nil {
				n.close()
				return
			}
		}
	}
}

func (n *v2TestNode) readLoop(h *testHub, cert tls.Certificate, reader *bufio.Reader, echoAddr string) {
	defer func() {
		n.stopOnce.Do(func() { close(n.stopCh) })
		n.inflightMu.Lock()
		for id, cancel := range n.inflightCxl {
			cancel()
			delete(n.inflightCxl, id)
		}
		n.inflightMu.Unlock()
		close(n.done)
	}()
	for {
		frame, err := ReadControlV2Frame(reader)
		if err != nil {
			return
		}
		switch frame.Type {
		case ControlV2FramePing:
			n.sendHigh(ControlV2Frame{Type: ControlV2FramePong, RequestID: frame.RequestID, Data: frame.Data})
		case ControlV2FrameOpenTunnel:
			if echoAddr != "" && frame.StreamID != "" {
				n.tunnelCount.Add(1)
				go dialReverseTunnel(h, cert, frame.StreamID, echoAddr)
			}
		case ControlV2FrameRPCCancel:
			n.inflightMu.Lock()
			cancel := n.inflightCxl[frame.RequestID]
			n.inflightMu.Unlock()
			if cancel != nil {
				n.cancelCount.Add(1)
				cancel()
			}
		case ControlV2FrameRPCReq:
			n.handleRPC(frame)
		}
	}
}

func (n *v2TestNode) handleRPC(frame ControlV2Frame) {
	switch frame.Method {
	case "echo":
		n.sendHigh(ControlV2Frame{
			Type: ControlV2FrameRPCResp, RequestID: frame.RequestID,
			TerminalState: RPCStateCompleted, Result: frame.Params,
		})
	case "fail":
		n.sendHigh(ControlV2Frame{
			Type: ControlV2FrameRPCResp, RequestID: frame.RequestID,
			TerminalState: RPCStateFailed,
			Error:         &RPCError{Code: "bad_request", Message: "failed"},
		})
	case "slow_cancel":
		ctx, cancel := context.WithCancel(context.Background())
		n.inflightMu.Lock()
		n.inflightCxl[frame.RequestID] = cancel
		n.inflightMu.Unlock()
		select {
		case n.slowStarted <- frame.RequestID:
		default:
		}
		go func(reqID string) {
			defer func() {
				n.inflightMu.Lock()
				delete(n.inflightCxl, reqID)
				n.inflightMu.Unlock()
			}()
			select {
			case <-ctx.Done():
				n.sendHigh(ControlV2Frame{
					Type: ControlV2FrameRPCResp, RequestID: reqID, TerminalState: RPCStateCancelled,
					Error: &RPCError{Code: "cancelled", Message: "request cancelled"},
				})
			case <-n.stopCh:
			}
		}(frame.RequestID)
	}
}

func (n *v2TestNode) close() {
	n.stopOnce.Do(func() { close(n.stopCh) })
	_ = n.conn.Close()
}
