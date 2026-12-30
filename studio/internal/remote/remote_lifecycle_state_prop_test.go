package remote

import (
	"context"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type propBlockingSpyConn struct {
	closed    atomic.Int32
	closeOnce sync.Once
	closedCh  chan struct{}
}

func newPropBlockingSpyConn() *propBlockingSpyConn {
	return &propBlockingSpyConn{closedCh: make(chan struct{})}
}

func (c *propBlockingSpyConn) Read([]byte) (int, error) {
	<-c.closedCh
	return 0, io.EOF
}

func (c *propBlockingSpyConn) Write(b []byte) (int, error) {
	select {
	case <-c.closedCh:
		return 0, net.ErrClosed
	default:
		return len(b), nil
	}
}

func (c *propBlockingSpyConn) Close() error {
	c.closed.Add(1)
	c.closeOnce.Do(func() { close(c.closedCh) })
	return nil
}

func (c *propBlockingSpyConn) LocalAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 1}
}

func (c *propBlockingSpyConn) RemoteAddr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 2}
}

func (c *propBlockingSpyConn) SetDeadline(time.Time) error      { return nil }
func (c *propBlockingSpyConn) SetReadDeadline(time.Time) error  { return nil }
func (c *propBlockingSpyConn) SetWriteDeadline(time.Time) error { return nil }

func TestPropTunnelStreamAndNodeTunnelCloseZeroConnLeak(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		numDelivers := rapid.IntRange(1, 4).Draw(rt, "numDelivers")
		numCloses := rapid.IntRange(1, 2).Draw(rt, "numCloses")
		consumeReady := rapid.Bool().Draw(rt, "consumeReady")

		p := &pendingTunnelStream{
			nodeID: "node-prop",
			ready:  make(chan net.Conn, 1),
			done:   make(chan struct{}),
		}
		conns := make([]*propSpyConn, numDelivers)
		accepted := make([]atomic.Bool, numDelivers)
		for i := range conns {
			conns[i] = &propSpyConn{}
		}

		var takenConn atomic.Pointer[propSpyConn]
		var wg sync.WaitGroup
		var consumerWG sync.WaitGroup
		stopConsumer := make(chan struct{})
		if consumeReady {
			consumerWG.Add(1)
			go func() {
				defer consumerWG.Done()
				select {
				case conn := <-p.ready:
					if sc, ok := conn.(*propSpyConn); ok {
						takenConn.Store(sc)
					}
				case <-p.done:
				case <-stopConsumer:
				}
			}()
		}
		for i := range numDelivers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				if p.deliver(conns[idx]) {
					accepted[idx].Store(true)
				}
			}(i)
		}
		for range numCloses {
			wg.Add(1)
			go func() {
				defer wg.Done()
				p.close()
			}()
		}
		wg.Wait()
		close(stopConsumer)
		consumerWG.Wait()
		p.close()

		winCount := 0
		var winner *propSpyConn
		for i, c := range conns {
			if accepted[i].Load() {
				winCount++
				winner = c
			} else if c.closed.Load() < 1 {
				rt.Fatalf("rejected deliver conn %d was leaked (not closed)", i)
			}
		}
		if winCount > 1 {
			rt.Fatalf("pendingTunnelStream accepted %d deliveries, want <= 1", winCount)
		}
		taken := takenConn.Load()
		if taken != nil {
			if taken != winner {
				rt.Fatalf("consumer received non-winner conn")
			}
		} else if winner != nil && winner.closed.Load() < 1 {
			rt.Fatalf("undrained delivered conn was leaked after close()")
		}

		numTrackers := rapid.IntRange(1, 4).Draw(rt, "numTrackers")
		h := &hub{
			ctx:            context.Background(),
			peers:          make(map[string]*controlV2Peer),
			pendingStreams: make(map[string]*pendingTunnelStream),
		}
		peer := &controlV2Peer{
			hub:    h,
			nodeID: "node-prop",
			highTx: make(chan ControlV2Frame, numTrackers+4),
			done:   make(chan struct{}),
			info:   NodePeerInfo{NodeID: "node-prop", RouteKind: RouteKindLAN},
		}
		h.peers[peer.nodeID] = peer
		tunnel := &nodeTunnel{
			hub:      h,
			info:     TunnelInfo{TunnelID: "tun-prop", NodeID: peer.nodeID, ServiceID: "svc-prop", RemotePort: 8080},
			listener: &propStubListener{},
			done:     make(chan struct{}),
			conns:    make(map[net.Conn]struct{}),
		}

		pairs := make([][2]*propBlockingSpyConn, numTrackers)
		for i := range pairs {
			pairs[i] = [2]*propBlockingSpyConn{newPropBlockingSpyConn(), newPropBlockingSpyConn()}
		}

		deliverStop := make(chan struct{})
		var deliverWG sync.WaitGroup
		deliverWG.Add(1)
		go func() {
			defer deliverWG.Done()
			nextIdx := 0
			for {
				select {
				case frame := <-peer.highTx:
					if nextIdx >= len(pairs) {
						continue
					}
					rem := pairs[nextIdx][1]
					nextIdx++
					h.mu.RLock()
					pend := h.pendingStreams[frame.StreamID]
					h.mu.RUnlock()
					if pend != nil {
						pend.deliver(rem)
					} else {
						_ = rem.Close()
					}
				case <-deliverStop:
					for nextIdx < len(pairs) {
						_ = pairs[nextIdx][1].Close()
						nextIdx++
					}
					return
				}
			}
		}()

		var twg sync.WaitGroup
		for i := range numTrackers {
			twg.Add(1)
			go func(idx int) {
				defer twg.Done()
				tunnel.handleLocal(pairs[idx][0])
			}(i)
		}
		for range numCloses {
			twg.Add(1)
			go func() {
				defer twg.Done()
				_ = tunnel.close()
			}()
		}
		twg.Wait()
		close(deliverStop)
		deliverWG.Wait()

		for i, pair := range pairs {
			if pair[0].closed.Load() < 1 || pair[1].closed.Load() < 1 {
				rt.Fatalf("nodeTunnel leaked conn pair %d after close: c0=%d c1=%d",
					i, pair[0].closed.Load(), pair[1].closed.Load())
			}
		}

		postLocal := newPropBlockingSpyConn()
		tunnel.handleLocal(postLocal)
		if postLocal.closed.Load() < 1 {
			rt.Fatalf("post-close handleLocal leaked local conn")
		}
	})
}

func TestPropHubCloseClosesAllTrackedPendingConns(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		h := &hub{
			pairRequests:   make(map[string]*pendingPairing),
			pendingConns:   make(map[net.Conn]struct{}),
			peers:          make(map[string]*controlV2Peer),
			tunnels:        make(map[string]*nodeTunnel),
			pendingStreams: make(map[string]*pendingTunnelStream),
		}

		n := rapid.IntRange(1, 10).Draw(rt, "nConns")
		conns := make([]*propSpyConn, n)
		tracked := make([]bool, n)
		for i := range conns {
			conns[i] = &propSpyConn{}
		}
		ops := rapid.IntRange(1, 20).Draw(rt, "ops")
		for step := range ops {
			idx := rapid.IntRange(0, n-1).Draw(rt, fmt.Sprintf("idx_%d", step))
			h.mu.Lock()
			if rapid.Bool().Draw(rt, fmt.Sprintf("track_%d", step)) {
				h.pendingConns[conns[idx]] = struct{}{}
				tracked[idx] = true
			} else {
				delete(h.pendingConns, conns[idx])
				tracked[idx] = false
			}
			h.mu.Unlock()
		}

		if err := h.Close(); err != nil {
			rt.Fatalf("hub.Close: %v", err)
		}

		for i, c := range conns {
			if tracked[i] && c.closed.Load() < 1 {
				rt.Fatalf("tracked pending conn %d was NOT closed by hub.Close()", i)
			}
			if !tracked[i] && c.closed.Load() != 0 {
				rt.Fatalf("untracked conn %d was unexpectedly closed by hub.Close()", i)
			}
		}
		h.mu.RLock()
		rem := len(h.pendingConns)
		h.mu.RUnlock()
		if rem != 0 {
			rt.Fatalf("hub.Close() left %d pendingConns tracked", rem)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		k := rapid.IntRange(1, 4).Draw(rt, "silentConns")
		v, err := NewHub(HubConfig{
			DataDir:        t.TempDir(),
			ListenAddr:     "127.0.0.1:0",
			CandidateHosts: []string{"127.0.0.1"},
		})
		if err != nil {
			rt.Fatalf("NewHub: %v", err)
		}
		h := v.(*hub)
		if err := h.Start(context.Background()); err != nil {
			rt.Fatalf("hub.Start: %v", err)
		}
		clients := make([]net.Conn, 0, k)
		for range k {
			c, dErr := net.DialTimeout("tcp", h.Addr(), 2*time.Second)
			if dErr != nil {
				_ = h.Close()
				rt.Fatalf("dial silent client: %v", dErr)
			}
			clients = append(clients, c)
		}
		defer func() {
			for _, c := range clients {
				_ = c.Close()
			}
		}()

		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			h.mu.RLock()
			cnt := len(h.pendingConns)
			h.mu.RUnlock()
			if cnt == k {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}

		closeDone := make(chan error, 1)
		go func() { closeDone <- h.Close() }()
		select {
		case cErr := <-closeDone:
			if cErr != nil {
				rt.Fatalf("hub.Close: %v", cErr)
			}
		case <-time.After(3 * time.Second):
			rt.Fatalf("hub.Close hung with %d silent pending connections", k)
		}

		for i, c := range clients {
			_ = c.SetReadDeadline(time.Now().Add(2 * time.Second))
			var b [1]byte
			if _, rErr := c.Read(b[:]); rErr == nil {
				rt.Fatalf("silent client %d was not closed by hub.Close()", i)
			}
		}
	})
}
