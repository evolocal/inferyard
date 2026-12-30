package remote

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	DefaultTSNetDialTimeout    = 30 * time.Second
	tsnetTunnelControlOverhead = 5 * time.Second
)

func tunnelConnectWaitTimeout(routeKind string) time.Duration {
	if routeKind == RouteKindTailscale {
		return DefaultTSNetDialTimeout + tsnetTunnelControlOverhead
	}
	return peerWriteTimeout
}

type pendingTunnelStream struct {
	nodeID string
	ready  chan net.Conn
	done   chan struct{}
	mu     sync.Mutex
	closed bool
}

func (p *pendingTunnelStream) deliver(conn net.Conn) bool {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		_ = conn.Close()
		return false
	}
	p.closed = true
	p.ready <- conn
	p.mu.Unlock()
	return true
}

func (p *pendingTunnelStream) close() {
	p.mu.Lock()
	if !p.closed {
		p.closed = true
		close(p.done)
	}
	p.mu.Unlock()
	select {
	case late := <-p.ready:
		_ = late.Close()
	default:
	}
}

type nodeTunnel struct {
	hub       *hub
	info      TunnelInfo
	listener  net.Listener
	done      chan struct{}
	closeOnce sync.Once
	wg        sync.WaitGroup
	mu        sync.Mutex
	closed    bool
	conns     map[net.Conn]struct{}
	active    atomic.Int64
}

func (h *hub) OpenTunnel(ctx context.Context, req OpenTunnelRequest) (TunnelInfo, error) {
	if ctx != nil && ctx.Err() != nil {
		return TunnelInfo{}, ctx.Err()
	}
	if req.RemotePort < 1 || req.RemotePort > 65535 || req.ServiceID == "" {
		return TunnelInfo{}, fmt.Errorf("invalid tunnel request")
	}
	if _, ok := h.Peer(req.NodeID); !ok {
		return TunnelInfo{}, ErrPeerOffline
	}
	ln, err := h.listenTunnelPort(req.LocalPort)
	if err != nil {
		return TunnelInfo{}, err
	}
	tunnelID, err := randomID("tunnel-")
	if err != nil {
		_ = ln.Close()
		return TunnelInfo{}, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	tunnel := &nodeTunnel{
		hub: h, listener: ln, done: make(chan struct{}), conns: map[net.Conn]struct{}{},
		info: TunnelInfo{
			TunnelID: tunnelID, NodeID: req.NodeID, NodeName: req.NodeName, ServiceID: req.ServiceID,
			ModelName: req.ModelName, EngineName: req.EngineName, LocalPort: port,
			LocalURL: fmt.Sprintf("http://127.0.0.1:%d/v1", port), RemotePort: req.RemotePort, CreatedAt: time.Now(),
		},
	}
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		_ = ln.Close()
		return TunnelInfo{}, ErrPeerOffline
	}
	h.tunnels[tunnelID] = tunnel
	h.mu.Unlock()
	tunnel.wg.Go(func() {
		for {
			conn, err := tunnel.listener.Accept()
			if err != nil {
				return
			}
			tunnel.wg.Go(func() { tunnel.handleLocal(conn) })
		}
	})
	info := tunnel.info
	h.events.emit(HubEvent{Type: HubEventTunnelOpened, NodeID: req.NodeID, Tunnel: &info})
	return info, nil
}

func (h *hub) listenTunnelPort(localPort int) (net.Listener, error) {
	if localPort != 0 {
		if localPort < 1 || localPort > 65535 {
			return nil, fmt.Errorf("invalid local tunnel port")
		}
		return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", localPort))
	}
	for port := h.cfg.TunnelPortMin; port <= h.cfg.TunnelPortMax; port++ {
		if ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			return ln, nil
		}
	}
	return nil, ErrTunnelPortExhaust
}

func (h *hub) CloseTunnel(tunnelID string) error {
	h.mu.Lock()
	tunnel := h.tunnels[tunnelID]
	delete(h.tunnels, tunnelID)
	h.mu.Unlock()
	if tunnel == nil {
		return ErrTunnelNotFound
	}
	return tunnel.close()
}

func (h *hub) Tunnels() []TunnelInfo {
	h.mu.RLock()
	infos := make([]TunnelInfo, 0, len(h.tunnels))
	for _, t := range h.tunnels {
		info := t.info
		info.ActiveConns = t.active.Load()
		infos = append(infos, info)
	}
	h.mu.RUnlock()
	slices.SortFunc(infos, func(a, b TunnelInfo) int { return a.CreatedAt.Compare(b.CreatedAt) })
	return infos
}

func (t *nodeTunnel) handleLocal(local net.Conn) {
	defer local.Close()
	streamID, err := randomID("stream-")
	if err != nil {
		return
	}
	pending := &pendingTunnelStream{nodeID: t.info.NodeID, ready: make(chan net.Conn, 1), done: make(chan struct{})}
	t.hub.mu.Lock()
	if t.hub.closed {
		t.hub.mu.Unlock()
		return
	}
	t.hub.pendingStreams[streamID] = pending
	t.hub.mu.Unlock()
	defer func() {
		t.hub.mu.Lock()
		if t.hub.pendingStreams[streamID] == pending {
			delete(t.hub.pendingStreams, streamID)
		}
		t.hub.mu.Unlock()
		pending.close()
	}()
	peer, ok := t.hub.Peer(t.info.NodeID)
	opener, ok2 := peer.(*controlV2Peer)
	if !ok || !ok2 || opener.enqueueHigh(nil, ControlV2Frame{Type: ControlV2FrameOpenTunnel, StreamID: streamID, TargetPort: t.info.RemotePort, ServiceID: t.info.ServiceID}) != nil {
		return
	}
	var remote net.Conn
	timer := time.NewTimer(tunnelConnectWaitTimeout(opener.Info().RouteKind))
	select {
	case remote = <-pending.ready:
	case <-pending.done:
	case <-t.done:
	case <-t.hub.context().Done():
	case <-timer.C:
	}
	timer.Stop()
	if remote == nil {
		return
	}
	defer remote.Close()
	t.mu.Lock()
	if t.closed {
		t.mu.Unlock()
		return
	}
	t.conns[local], t.conns[remote] = struct{}{}, struct{}{}
	t.mu.Unlock()
	t.active.Add(1)
	defer func() {
		t.mu.Lock()
		delete(t.conns, local)
		delete(t.conns, remote)
		t.mu.Unlock()
		t.active.Add(-1)
	}()
	relayTunnelConns(local, remote, t.done, t.hub.context().Done())
}

func closeWriteConn(conn net.Conn) bool {
	if pc, ok := conn.(*peekConn); ok {
		conn = pc.Conn
	}
	cw, ok := conn.(interface{ CloseWrite() error })
	if !ok {
		return false
	}
	return cw.CloseWrite() == nil
}

func relayTunnelConns(a, b net.Conn, stopA, stopB <-chan struct{}) {
	var closeOnce sync.Once
	closeBoth := func() {
		closeOnce.Do(func() {
			_ = a.Close()
			_ = b.Close()
		})
	}
	isStopped := func() bool {
		select {
		case <-stopA:
			return true
		case <-stopB:
			return true
		default:
			return false
		}
	}
	copyDir := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)
		if err != nil || isStopped() || !closeWriteConn(dst) {
			closeBoth()
		}
	}
	done := make(chan struct{}, 2)
	go func() { copyDir(b, a); done <- struct{}{} }()
	go func() { copyDir(a, b); done <- struct{}{} }()
	watchA, watchB := stopA, stopB
	for remaining := 2; remaining > 0; {
		select {
		case <-done:
			remaining--
		case <-watchA:
			closeBoth()
			watchA = nil
		case <-watchB:
			closeBoth()
			watchB = nil
		}
	}
	closeBoth()
}

func (h *hub) handleTunnelStream(conn *tls.Conn, reader *bufio.Reader, streamID string) {
	nodeID, err := h.authenticatedNode(conn)
	if err != nil || !validTokenID(streamID) {
		_ = conn.Close()
		return
	}
	h.mu.Lock()
	pending := h.pendingStreams[streamID]
	if pending != nil && pending.nodeID == nodeID {
		delete(h.pendingStreams, streamID)
	} else {
		pending = nil
	}
	h.mu.Unlock()
	if pending == nil {
		_ = conn.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})
	pending.deliver(&peekConn{Conn: conn, reader: reader})
}

func (t *nodeTunnel) close() error {
	t.closeOnce.Do(func() {
		close(t.done)
		_ = t.listener.Close()
		t.mu.Lock()
		t.closed = true
		for conn := range t.conns {
			_ = conn.Close()
		}
		t.mu.Unlock()
		info := t.info
		info.ActiveConns = t.active.Load()
		t.hub.events.emit(HubEvent{Type: HubEventTunnelClosed, NodeID: t.info.NodeID, Tunnel: &info})
	})
	t.wg.Wait()
	return nil
}
