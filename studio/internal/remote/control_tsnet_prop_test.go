package remote

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"pgregory.net/rapid"
)

func propValidTSNetLabel(s string) bool {
	if s == "" || len(s) > tsnetMaxHostnameLen || strings.HasPrefix(s, "-") || strings.HasSuffix(s, "-") || strings.Contains(s, "--") {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
			return false
		}
	}
	return true
}

func newPropSyntheticTunnel(routeKind string) (*hub, *controlV2Peer, *nodeTunnel) {
	h := &hub{
		ctx:            context.Background(),
		peers:          map[string]*controlV2Peer{},
		pendingStreams: map[string]*pendingTunnelStream{},
	}
	peer := &controlV2Peer{
		hub:    h,
		nodeID: "node-prop",
		highTx: make(chan ControlV2Frame, 4),
		done:   make(chan struct{}),
		info:   NodePeerInfo{NodeID: "node-prop", RouteKind: routeKind},
	}
	h.peers[peer.nodeID] = peer
	tun := &nodeTunnel{
		hub:   h,
		info:  TunnelInfo{TunnelID: "tun-prop", NodeID: peer.nodeID, ServiceID: "svc-prop", RemotePort: 8080},
		done:  make(chan struct{}),
		conns: map[net.Conn]struct{}{},
	}
	return h, peer, tun
}

func TestPropG80DefaultHubTSNetHostnamePreservesCASuffix(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		raw := rapid.String().Draw(rt, "raw")
		fb := rapid.SampledFrom([]string{"inferyard-hub", "fallback", "node-1"}).Draw(rt, "fallback")
		san := SanitizeTSNetHostname(raw, fb)
		hasASCIIAlnum := false
		for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				hasASCIIAlnum = true
				break
			}
		}
		if !hasASCIIAlnum {
			if san != fb {
				rt.Fatalf("SanitizeTSNetHostname(%q, %q) = %q, want fallback %q", raw, fb, san, fb)
			}
		} else if !propValidTSNetLabel(san) || SanitizeTSNetHostname(san, fb) != san {
			rt.Fatalf("SanitizeTSNetHostname(%q) = %q invalid or non-idempotent", raw, san)
		}

		hostLen := rapid.IntRange(0, 100).Draw(rt, "hostLen")
		alphabet := "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.!@ "
		hostChars := make([]byte, hostLen)
		for i := range hostLen {
			hostChars[i] = alphabet[rapid.IntRange(0, len(alphabet)-1).Draw(rt, fmt.Sprintf("hc%d", i))]
		}
		rawHost := string(hostChars)
		if rapid.Bool().Draw(rt, "dotLocal") {
			rawHost += ".local"
		}
		var caSHA string
		switch rapid.IntRange(0, 3).Draw(rt, "caMode") {
		case 0:
			caSHA = ""
		case 1:
			caSHA = rapid.StringMatching(`[0-9a-fA-F]{6,64}`).Draw(rt, "hexCA")
		case 2:
			caSHA = "  " + rapid.StringMatching(`[0-9a-fA-F]{6,16}`).Draw(rt, "wsHexCA") + "\t"
		default:
			caSHA = rapid.StringN(0, 20, 20).Draw(rt, "arbCA")
		}
		got := defaultHubTSNetHostnameForHost(rawHost, caSHA)
		if !propValidTSNetLabel(got) || !strings.HasPrefix(got, tsnetDefaultHubHostPrefix) {
			rt.Fatalf("defaultHubTSNetHostnameForHost(%q, %q) = %q invalid", rawHost, caSHA, got)
		}
		if cleaned := strings.ToLower(strings.TrimSpace(caSHA)); len(cleaned) >= 6 {
			wantSuffix := SanitizeTSNetHostname(cleaned[:6], "")
			if wantSuffix != "" && !strings.HasSuffix(got, "-"+wantSuffix) {
				rt.Fatalf("defaultHubTSNetHostnameForHost(%q, %q) = %q lost suffix %q", rawHost, caSHA, got, wantSuffix)
			}
		}
	})
}

func TestPropB84549dHubCloseBeforeStartNoPanic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cfg := HubConfig{
			DataDir:        t.TempDir(),
			ListenAddr:     "127.0.0.1:0",
			CLIVersion:     rapid.StringMatching(`[0-9]+\.[0-9]+\.[0-9]+`).Draw(rt, "ver"),
			CandidateHosts: rapid.SliceOfN(rapid.SampledFrom([]string{"127.0.0.1", "localhost", "10.0.0.1"}), 0, 3).Draw(rt, "hosts"),
		}
		if rapid.Bool().Draw(rt, "withHTTP") {
			cfg.HTTPJoinAddr = "127.0.0.1:0"
		}
		if rapid.Bool().Draw(rt, "withUDP") {
			cfg.UDPJoinAddr = "127.0.0.1:0"
		}
		h, err := NewHub(cfg)
		if err != nil {
			rt.Fatalf("NewHub: %v", err)
		}
		for i := range rapid.IntRange(1, 4).Draw(rt, "repeats") {
			if err := h.Close(); err != nil {
				rt.Fatalf("Close #%d returned %v", i+1, err)
			}
		}
	})
}

func TestPropB84549dSaturatedHighTxCancelOrShutdown(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		capSize := rapid.IntRange(2, 16).Draw(rt, "capSize")
		reqID := "req-" + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "reqID")
		drainTransient := rapid.Bool().Draw(rt, "drainTransient")
		ctxTimeout := time.Duration(rapid.IntRange(10, 40).Draw(rt, "ctxMs")) * time.Millisecond
		drainAfter := time.Duration(rapid.IntRange(5, 50).Draw(rt, "drainMs")) * time.Millisecond

		synctest.Test(t, func(st *testing.T) {
			h := &hub{
				ctx:            context.Background(),
				peers:          map[string]*controlV2Peer{},
				pendingStreams: map[string]*pendingTunnelStream{},
			}
			p := &controlV2Peer{
				hub:              h,
				nodeID:           "node-prop",
				highTx:           make(chan ControlV2Frame, capSize),
				inProgress:       map[string]ControlV2Frame{},
				inProgressNotify: make(chan struct{}, 1),
				rpcCalls:         map[string]*rpcCallEntry{},
				rpcStates:        map[string]RPCTerminalState{},
				pendingPings:     map[string]chan struct{}{},
				done:             make(chan struct{}),
			}
			h.peers[p.nodeID] = p
			for range capSize - 1 {
				p.highTx <- ControlV2Frame{Type: ControlV2FramePing}
			}

			var drainerWG sync.WaitGroup
			if drainTransient {
				drainerWG.Go(func() {
					time.Sleep(ctxTimeout + drainAfter)
					<-p.highTx
				})
			}

			ctx, cancel := context.WithTimeout(context.Background(), ctxTimeout)
			defer cancel()
			callErr := p.CallWithID(ctx, reqID, MethodNodePing, nil, nil)
			drainerWG.Wait()

			if !errors.Is(callErr, context.DeadlineExceeded) {
				st.Fatalf("CallWithID err = %v, want DeadlineExceeded", callErr)
			}
			if !drainTransient {
				if p.Connected() {
					st.Fatalf("stalled peer stayed connected when RPCCancel could not be enqueued")
				}
				if state, ok := p.RequestState(reqID); !ok || state != RPCStateCancelled {
					st.Fatalf("RequestState(%q) = (%q, %v), want (%q, true)", reqID, state, ok, RPCStateCancelled)
				}
				return
			}
			if !p.Connected() {
				st.Fatalf("peer shut down despite highTx draining within cancel window")
			}
			sawCancel := false
			for len(p.highTx) > 0 {
				if f := <-p.highTx; f.Type == ControlV2FrameRPCCancel && f.RequestID == reqID {
					sawCancel = true
				}
			}
			if !sawCancel {
				st.Fatalf("expected ControlV2FrameRPCCancel for %q after transient drain", reqID)
			}
		})
	})
}

func dialLoopbackTCPPair(t *testing.T, ln net.Listener) (*net.TCPConn, *net.TCPConn) {
	t.Helper()
	acceptCh := make(chan net.Conn, 1)
	acceptErrCh := make(chan error, 1)
	go func() {
		if c, err := ln.Accept(); err != nil {
			acceptErrCh <- err
		} else {
			acceptCh <- c
		}
	}()
	client, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial loopback: %v", err)
	}
	select {
	case err := <-acceptErrCh:
		_ = client.Close()
		t.Fatalf("accept loopback: %v", err)
	case server := <-acceptCh:
		return client.(*net.TCPConn), server.(*net.TCPConn)
	}
	return nil, nil
}

func TestPropB84549eHubTunnelHalfCloseAndStop(t *testing.T) {
	localLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer localLn.Close()
	backendLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer backendLn.Close()

	rapid.Check(t, func(rt *rapid.T) {
		reqBytes := rapid.SliceOfN(rapid.Byte(), 1, 2048).Draw(rt, "reqBytes")
		respBytes := rapid.SliceOfN(rapid.Byte(), 1, 4096).Draw(rt, "respBytes")
		wrapPeek := rapid.Bool().Draw(rt, "wrapPeek")
		stopMidway := rapid.Bool().Draw(rt, "stopMidway")

		clientTCP, localTCP := dialLoopbackTCPPair(t, localLn)
		remoteTCP, backendTCP := dialLoopbackTCPPair(t, backendLn)
		defer clientTCP.Close()
		defer backendTCP.Close()

		h, peer, tun := newPropSyntheticTunnel(RouteKindLAN)
		handleDone := make(chan struct{})
		go func() {
			defer close(handleDone)
			tun.handleLocal(localTCP)
		}()

		frame := <-peer.highTx
		h.mu.RLock()
		pending := h.pendingStreams[frame.StreamID]
		h.mu.RUnlock()
		if pending == nil {
			rt.Fatalf("missing pending stream %q", frame.StreamID)
		}
		var deliverConn net.Conn = remoteTCP
		if wrapPeek {
			deliverConn = &peekConn{Conn: remoteTCP, reader: bufio.NewReader(remoteTCP)}
		}
		if !pending.deliver(deliverConn) {
			rt.Fatalf("pending.deliver returned false")
		}

		backendSawEOF := make(chan []byte, 1)
		releaseBackend := make(chan struct{})
		backendDone := make(chan struct{})
		go func() {
			defer close(backendDone)
			defer backendTCP.Close()
			gotReq, _ := io.ReadAll(backendTCP)
			backendSawEOF <- gotReq
			<-releaseBackend
			if !stopMidway {
				_, _ = backendTCP.Write(respBytes)
			}
		}()

		if _, err := clientTCP.Write(reqBytes); err != nil {
			close(releaseBackend)
			rt.Fatalf("client write: %v", err)
		}
		if err := clientTCP.CloseWrite(); err != nil {
			close(releaseBackend)
			rt.Fatalf("client CloseWrite: %v", err)
		}

		var gotReq []byte
		select {
		case gotReq = <-backendSawEOF:
		case <-time.After(3 * time.Second):
			close(releaseBackend)
			rt.Fatalf("backend timed out waiting for client half-close EOF")
		}
		if !bytes.Equal(gotReq, reqBytes) {
			close(releaseBackend)
			rt.Fatalf("request mismatch: got %d want %d", len(gotReq), len(reqBytes))
		}
		if stopMidway {
			close(tun.done)
			select {
			case <-handleDone:
			case <-time.After(2 * time.Second):
				close(releaseBackend)
				rt.Fatalf("handleLocal hung after tunnel stop while half-closed")
			}
			close(releaseBackend)
			<-backendDone
			return
		}

		time.Sleep(4 * time.Millisecond)
		if active := tun.active.Load(); active != 1 {
			close(releaseBackend)
			rt.Fatalf("half-closed tunnel closed prematurely: active=%d want 1", active)
		}
		close(releaseBackend)

		_ = clientTCP.SetReadDeadline(time.Now().Add(3 * time.Second))
		gotResp, err := io.ReadAll(clientTCP)
		<-backendDone
		<-handleDone
		if err != nil || !bytes.Equal(gotResp, respBytes) {
			rt.Fatalf("response truncated after client half-close: len=%d want=%d err=%v", len(gotResp), len(respBytes), err)
		}
	})
}

func TestPropG23HubTunnelConnectWaitTimeoutByRouteKind(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		isTS := rapid.Bool().Draw(rt, "isTailscale")
		routeKind := RouteKindTailscale
		if !isTS {
			routeKind = rapid.SampledFrom([]string{RouteKindLAN, RouteKindDirect, "", "custom-" + rapid.StringMatching(`[a-z0-9]{1,8}`).Draw(rt, "rk")}).Draw(rt, "nonTSKind")
		}
		testDeliver := rapid.Bool().Draw(rt, "testDeliver")
		payload := rapid.SliceOfN(rapid.Byte(), 1, 128).Draw(rt, "payload")

		var waitDelay time.Duration
		switch {
		case isTS && testDeliver:
			waitDelay = time.Duration(rapid.IntRange(16, 34).Draw(rt, "tsDeliverSec")) * time.Second
		case isTS:
			waitDelay = time.Duration(rapid.IntRange(36, 40).Draw(rt, "tsExpireSec")) * time.Second
		case testDeliver:
			waitDelay = time.Duration(rapid.IntRange(1, 14).Draw(rt, "lanDeliverSec")) * time.Second
		default:
			waitDelay = time.Duration(rapid.IntRange(16, 22).Draw(rt, "lanExpireSec")) * time.Second
		}

		synctest.Test(t, func(st *testing.T) {
			h, peer, tun := newPropSyntheticTunnel(routeKind)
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
				st.Fatalf("missing pending stream %q", frame.StreamID)
			}
			time.Sleep(waitDelay)

			if testDeliver {
				h.mu.RLock()
				stillOpen := h.pendingStreams[frame.StreamID] != nil
				h.mu.RUnlock()
				if !stillOpen {
					st.Fatalf("route=%q pending stream expired before %v", routeKind, waitDelay)
				}
				remoteEnd, peerEnd := net.Pipe()
				if !pending.deliver(remoteEnd) {
					_ = peerEnd.Close()
					st.Fatalf("route=%q rejected delivery at %v", routeKind, waitDelay)
				}
				go func() {
					_, _ = peerEnd.Write(payload)
					_ = peerEnd.Close()
				}()
				got, err := io.ReadAll(clientEnd)
				<-done
				if err != nil || !bytes.Equal(got, payload) {
					st.Fatalf("route=%q relay mismatch at %v: len=%d want=%d err=%v", routeKind, waitDelay, len(got), len(payload), err)
				}
				return
			}

			<-done
			h.mu.RLock()
			stillTracked := h.pendingStreams[frame.StreamID] != nil
			h.mu.RUnlock()
			if stillTracked {
				st.Fatalf("route=%q pending stream was not evicted after %v", routeKind, waitDelay)
			}
			lateA, lateB := net.Pipe()
			defer lateB.Close()
			if pending.deliver(lateA) {
				st.Fatalf("route=%q accepted late stream after %v timeout", routeKind, waitDelay)
			}
			if _, err := lateB.Read(make([]byte, 1)); err == nil {
				st.Fatalf("route=%q did not close rejected late conn", routeKind)
			}
		})
	})
}
