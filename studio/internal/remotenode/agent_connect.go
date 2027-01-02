package remotenode

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"runtime"
	"sync"
	"time"

	"inferyard/internal/logging"
	"inferyard/studio/internal/remote"
)

func (a *Agent) closeTSNet() {
	a.tsnetMu.Lock()
	sess := a.tsnetSess
	a.tsnetSess = nil
	a.tsnetMu.Unlock()
	if sess != nil {
		if err := sess.Close(); err != nil {
			a.logger().Warn("remotenode_tsnet_close_failed", "error", err)
		}
	}
}

func (a *Agent) ensureTSNet(ctx context.Context) *nodeTSNetSession {
	if a.tsnetCfg == nil || !a.tsnetCfg.Enabled || len(a.tsnetCfg.HubAddrs) == 0 {
		return nil
	}
	a.tsnetMu.Lock()
	if a.tsnetSess != nil {
		sess := a.tsnetSess
		a.tsnetMu.Unlock()
		return sess
	}
	a.tsnetMu.Unlock()
	a.logger().Info("remotenode_tsnet_starting", "control_url", a.tsnetCfg.ControlURL)
	sess, err := startNodeTSNet(ctx, a.creds.StateDir, "", a.tsnetCfg.ControlURL, a.opts.TSNetFactory, nil)
	if err != nil {
		a.logger().Warn("remotenode_tsnet_start_failed", "control_url", a.tsnetCfg.ControlURL, "error", err)
		return nil
	}
	a.tsnetMu.Lock()
	if a.tsnetSess != nil {
		existing := a.tsnetSess
		a.tsnetMu.Unlock()
		if closeErr := sess.Close(); closeErr != nil {
			a.logger().Debug("remotenode_tsnet_duplicate_close_failed", "error", closeErr)
		}
		return existing
	}
	a.tsnetSess = sess
	a.tsnetMu.Unlock()
	a.logger().Info("remotenode_tsnet_started", "control_url", a.tsnetCfg.ControlURL)
	return sess
}

func (a *Agent) connectAndServeDirect(ctx context.Context) bool {
	var conn *tls.Conn
	var hubAddr string
	var activeDialFn dialFunc
	log := a.logger()
	hasTSNetFallback := a.tsnetCfg != nil && a.tsnetCfg.Enabled && len(a.tsnetCfg.HubAddrs) > 0
	for _, addr := range a.hubAddrs {
		if ctx.Err() != nil {
			return false
		}
		dialCtx := ctx
		var cancel context.CancelFunc
		if hasTSNetFallback {
			dialCtx, cancel = context.WithTimeout(ctx, directFallbackDialTimeout)
		}
		c, err := remote.DialControlV2(dialCtx, addr, a.creds.TLSConfig)
		if cancel != nil {
			cancel()
		}
		if err == nil {
			conn, hubAddr = c, addr
			break
		}
		if isTLSCertRevokedAlert(err) {
			a.markCertRevoked(addr, err.Error())
			return false
		}
		if ctx.Err() == nil {
			log.Warn("remotenode_dial_failed", "hub_addr", addr, "transport", "direct", "has_tsnet_fallback", hasTSNetFallback, "error", err)
		}
	}
	if conn == nil && hasTSNetFallback {
		if tsSess := a.ensureTSNet(ctx); tsSess != nil {
			tsBudget := timeoutsForTransport(true)
			waitCtx, cancelWait := context.WithTimeout(ctx, tsBudget.waitConnected)
			waitErr := tsSess.WaitConnected(waitCtx)
			cancelWait()
			if waitErr != nil {
				log.Warn("remotenode_tsnet_wait_failed", "error", waitErr)
			} else {
				for _, addr := range a.tsnetCfg.HubAddrs {
					if ctx.Err() != nil {
						return false
					}
					dialCtx, cancelDial := context.WithTimeout(ctx, tsBudget.controlDial)
					c, err := remote.DialControlV2WithDialer(dialCtx, tsSess.Dial, addr, a.creds.TLSConfig)
					cancelDial()
					if err == nil {
						conn, hubAddr, activeDialFn = c, addr, tsSess.Dial
						break
					}
					if isTLSCertRevokedAlert(err) {
						a.markCertRevoked(addr, err.Error())
						return false
					}
					if ctx.Err() == nil {
						log.Warn("remotenode_dial_failed", "hub_addr", addr, "transport", "tsnet", "error", err)
					}
				}
			}
		}
	}
	if conn == nil {
		if ctx.Err() == nil {
			log.Warn("remotenode_connect_exhausted", "direct_hubs", len(a.hubAddrs), "tsnet_enabled", hasTSNetFallback)
		}
		return false
	}
	transport := pick(activeDialFn != nil, "tsnet", "direct")
	writer := &connWriter{log: log, conn: conn, writeTimeout: durationOr(a.opts.WriteTimeout, defaultWriteTimeout)}
	reader := bufio.NewReaderSize(conn, 64*1024)
	hostname, hostErr := os.Hostname()
	if hostErr != nil {
		log.Debug("remotenode_hostname_lookup_failed", "error", hostErr)
	}
	helloData, err := json.Marshal(remote.ControlV2Hello{
		NodePeerInfo: remote.NodePeerInfo{
			NodeID: a.creds.Config.NodeID, Hostname: hostname, OS: runtime.GOOS, Arch: runtime.GOARCH,
			Platform: runtime.GOOS + "/" + runtime.GOARCH, CLIVersion: a.cliVersion(), Transport: "mtls", AutostartInstalled: a.autostartInstalled(),
		},
		ProtocolVersion: remote.ProtocolVersionV2,
	})
	if err != nil {
		log.Error("remotenode_hello_failed", "hub_addr", hubAddr, "transport", transport, "stage", "marshal", "error", err)
		if cErr := conn.Close(); cErr != nil && !errors.Is(cErr, net.ErrClosed) {
			log.Debug("remotenode_conn_close_failed", "hub_addr", hubAddr, "stage", "hello_marshal", "error", cErr)
		}
		return false
	}
	if wErr := writer.writeFrame(remote.ControlV2Frame{Type: remote.ControlV2FrameHello, Data: helloData}); wErr != nil {
		_ = conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
		if frame, rErr := remote.ReadControlV2Frame(reader); rErr == nil && isCertRevokedFrame(frame) {
			a.markCertRevoked(hubAddr, frame.Reason)
		} else {
			log.Error("remotenode_hello_failed", "hub_addr", hubAddr, "transport", transport, "stage", "write", "error", wErr)
		}
		if cErr := conn.Close(); cErr != nil && !errors.Is(cErr, net.ErrClosed) {
			log.Debug("remotenode_conn_close_failed", "hub_addr", hubAddr, "stage", "hello_write", "error", cErr)
		}
		return false
	}
	log.Info("remotenode_session_connected", "hub_addr", hubAddr, "transport", transport, "cli_version", a.cliVersion())
	sessionCtx, cancelSession := context.WithCancel(ctx)
	stopWatch := watchContextCloseConnLogged(log, sessionCtx, conn)
	dispatcher := &rpcDispatcher{agent: a, writer: writer, baseCtx: sessionCtx, inflight: map[string]*inflightRPC{}}
	stopEvents := spawnStoppableLogged(log, "event_writer", func(stop <-chan struct{}) {
		for {
			select {
			case <-stop:
				return
			case <-sessionCtx.Done():
				return
			case frame := <-a.eventCh:
				if sessionCtx.Err() != nil {
					return
				}
				if wErr := writer.writeFrame(frame); wErr != nil {
					if sessionCtx.Err() == nil {
						log.Warn("remotenode_event_write_failed", "hub_addr", hubAddr, "event", frame.Event, "error", wErr)
					}
					return
				}
			}
		}
	})
	defer func() {
		cancelSession()
		stopWatch()
		if cErr := conn.Close(); cErr != nil && !errors.Is(cErr, net.ErrClosed) {
			log.Debug("remotenode_conn_close_failed", "hub_addr", hubAddr, "stage", "session_cleanup", "error", cErr)
		}
		stopEvents()
		dispatcher.closeAll()
	}()
	if a.jobs != nil && withLockVal(&a.jobs.mu, func() bool { return a.jobs.running || len(a.jobs.queue) > 0 }) {
		a.jobsReconciled.Store(true)
	} else if a.jobsReconciled.CompareAndSwap(false, true) && agentDBFileExists(a.creds.StateDir) {
		now := nowRFC3339()
		if _, dbErr := readDB(a.dbRef, a.creds.StateDir, func(dbCtx context.Context, db *agentDB) (int, error) { return db.ReconcileActiveRemoteJobs(dbCtx, now) }); dbErr != nil {
			log.Warn("remotenode_reconcile_jobs_failed", "error", dbErr)
		}
	}
	if a.opts.OnConnected != nil {
		a.opts.OnConnected(hubAddr)
	}
	for readTimeout := durationOr(a.opts.ReadTimeout, defaultReadTimeout); sessionCtx.Err() == nil && !a.superseded.Load() && !a.revoked.Load(); {
		if dErr := conn.SetReadDeadline(time.Now().Add(readTimeout)); dErr != nil && sessionCtx.Err() == nil && !errors.Is(dErr, net.ErrClosed) {
			log.Debug("remotenode_set_read_deadline_failed", "hub_addr", hubAddr, "error", dErr)
		}
		frame, err := remote.ReadControlV2Frame(reader)
		if err != nil {
			log.Warn("remotenode_session_disconnected",
				"hub_addr", hubAddr,
				"transport", transport,
				"superseded", a.superseded.Load(),
				"revoked", a.revoked.Load(),
				"ctx_canceled", sessionCtx.Err() != nil,
				"error", err,
			)
			return true
		}
		switch frame.Type {
		case remote.ControlV2FramePing:
			if pErr := writer.writeFrame(remote.ControlV2Frame{Type: remote.ControlV2FramePong, RequestID: frame.RequestID, Data: frame.Data}); pErr != nil && sessionCtx.Err() == nil {
				log.Warn("remotenode_pong_write_failed", "hub_addr", hubAddr, "error", pErr)
			}
		case remote.ControlV2FrameRPCReq:
			dispatcher.dispatch(frame)
		case remote.ControlV2FrameRPCCancel:
			dispatcher.cancel(frame.RequestID)
		case remote.ControlV2FrameOpenTunnel:
			a.tunnels.handleOpen(ctx, activeDialFn, hubAddr, frame)
		case remote.ControlV2FrameEvent:
			if frame.Event == remote.EventPeerSuperseded {
				log.Info("remotenode_peer_superseded", "hub_addr", hubAddr)
				a.superseded.Store(true)
			} else if isCertRevokedFrame(frame) {
				a.markCertRevoked(hubAddr, frame.Reason)
				return false
			}
		}
	}
	return !a.revoked.Load()
}

func isCertRevokedFrame(frame remote.ControlV2Frame) bool {
	return frame.Type == remote.ControlV2FrameEvent && (frame.Event == remote.EventNodeCertRevoked || frame.Reason == remote.NodeErrorCertRevoked)
}

func (a *Agent) markCertRevoked(hubAddr, detail string) {
	if a.revoked.Swap(true) {
		return
	}
	a.logger().Error("remotenode_cert_revoked",
		"reason", remote.NodeErrorCertRevoked,
		"hub_addr", hubAddr,
		"state_dir", a.creds.StateDir,
		"detail", detail,
		"action", "node certificate revoked; re-pair with 'inferyardd node join <CODE>'",
	)
}

func durationOr(v, fallback time.Duration) time.Duration { return pick(v > 0, v, fallback) }

type connWriter struct {
	mu           sync.Mutex
	log          *slog.Logger
	conn         *tls.Conn
	writeTimeout time.Duration
}

func (w *connWriter) writeFrame(frame remote.ControlV2Frame) error {
	return withLockVal(&w.mu, func() error {
		if dErr := w.conn.SetWriteDeadline(time.Now().Add(w.writeTimeout)); dErr != nil && !errors.Is(dErr, net.ErrClosed) {
			w.logger().Debug("remotenode_set_write_deadline_failed", "frame_type", frame.Type, "error", dErr)
		}
		err := remote.WriteControlV2Frame(w.conn, frame)
		if cErr := w.conn.SetWriteDeadline(time.Time{}); cErr != nil && err == nil && !errors.Is(cErr, net.ErrClosed) {
			w.logger().Debug("remotenode_clear_write_deadline_failed", "frame_type", frame.Type, "error", cErr)
		}
		return err
	})
}

func watchContextCloseConn(ctx context.Context, conn *tls.Conn) func() {
	return watchContextCloseConnLogged(logging.Component("remotenode"), ctx, conn)
}

func watchContextCloseConnLogged(l *slog.Logger, ctx context.Context, conn *tls.Conn) func() {
	return spawnStoppableLogged(l, "conn_ctx_watcher", func(stop <-chan struct{}) {
		select {
		case <-ctx.Done():
			if err := conn.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
				if l == nil {
					l = logging.Component("remotenode")
				}
				l.Debug("remotenode_ctx_conn_close_failed", "error", err)
			}
		case <-stop:
		}
	})
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
