package remotenode

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"sync"
	"time"

	"inferyard/studio/internal/remote"
)

type tunnelTracker struct {
	log                    *slog.Logger
	receipts               *ReceiptStore
	tlsConfig              *tls.Config
	dialTimeout            time.Duration
	mu                     sync.Mutex
	closed                 bool
	conns                  map[net.Conn]struct{}
	portActive, portOpened map[int]int
	wg                     sync.WaitGroup
}

func (t *tunnelTracker) portStats(port int) (int, int) {
	if t == nil || port <= 0 {
		return 0, 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.portActive[port], t.portOpened[port]
}

func (t *tunnelTracker) handleOpen(ctx context.Context, dialFn dialFunc, hubAddr string, frame remote.ControlV2Frame) {
	if frame.StreamID == "" || !t.receipts.AllowsTunnelPort(frame.TargetPort, frame.ServiceID) {
		t.logger().Warn("remotenode_tunnel_rejected",
			"stream_id", frame.StreamID,
			"service_id", frame.ServiceID,
			"target_port", frame.TargetPort,
		)
		return
	}
	withLock(&t.mu, func() {
		if t.closed {
			return
		}
		t.wg.Go(func() {
			log := t.logger()
			defer recoverAgentGoroutine(log, "tunnel_relay", "stream_id", frame.StreamID, "target_port", frame.TargetPort)
			dialCtx, cancel := context.WithTimeout(ctx, t.dialTimeout)
			defer cancel()
			localConn, err := (&net.Dialer{Timeout: t.dialTimeout}).DialContext(dialCtx, "tcp", fmt.Sprintf("127.0.0.1:%d", frame.TargetPort))
			if err != nil {
				log.Warn("remotenode_tunnel_dial_failed", "stage", "local", "stream_id", frame.StreamID, "target_port", frame.TargetPort, "error", err)
				return
			}
			defer closeTunnelConn(log, localConn, frame.StreamID, "local")
			hubConn, err := remote.DialTunnelV1WithDialer(dialCtx, dialFn, hubAddr, t.tlsConfig, frame.StreamID)
			if err != nil {
				log.Warn("remotenode_tunnel_dial_failed", "stage", "hub", "stream_id", frame.StreamID, "hub_addr", hubAddr, "target_port", frame.TargetPort, "error", err)
				return
			}
			defer closeTunnelConn(log, hubConn, frame.StreamID, "hub")
			if !withLockVal(&t.mu, func() bool {
				if t.closed {
					return false
				}
				t.conns[localConn], t.conns[hubConn] = struct{}{}, struct{}{}
				t.portActive[frame.TargetPort]++
				t.portOpened[frame.TargetPort]++
				return true
			}) {
				return
			}
			defer withLock(&t.mu, func() {
				delete(t.conns, localConn)
				delete(t.conns, hubConn)
				if t.portActive[frame.TargetPort]--; t.portActive[frame.TargetPort] <= 0 {
					delete(t.portActive, frame.TargetPort)
				}
			})
			var cpWG sync.WaitGroup
			cp := func(direction string, dst, src net.Conn) {
				defer recoverAgentGoroutine(log, "tunnel_copy", "stream_id", frame.StreamID, "direction", direction)
				if _, cpErr := io.Copy(dst, src); cpErr != nil && !errors.Is(cpErr, net.ErrClosed) && !errors.Is(cpErr, io.EOF) {
					log.Debug("remotenode_tunnel_copy_ended", "stream_id", frame.StreamID, "direction", direction, "error", cpErr)
				}
				closeTunnelConn(log, localConn, frame.StreamID, "local")
				closeTunnelConn(log, hubConn, frame.StreamID, "hub")
			}
			cpWG.Go(func() { cp("local_to_hub", hubConn, localConn) })
			cpWG.Go(func() { cp("hub_to_local", localConn, hubConn) })
			cpWG.Wait()
		})
	})
}

func (t *tunnelTracker) closeAll() {
	log := t.logger()
	withLock(&t.mu, func() {
		t.closed = true
		for c := range t.conns {
			closeTunnelConn(log, c, "", "close_all")
		}
	})
	t.wg.Wait()
}

func closeTunnelConn(log *slog.Logger, conn net.Conn, streamID, side string) {
	if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		log.Debug("remotenode_tunnel_close_failed", "stream_id", streamID, "side", side, "error", err)
	}
}
