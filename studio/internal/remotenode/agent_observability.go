package remotenode

import (
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"inferyard/internal/logging"
	"inferyard/studio/internal/remote"
)

const defaultSlowRPCThreshold = 5 * time.Second

func newAgentLogger(opt *slog.Logger, nodeID string) *slog.Logger {
	l := opt
	if l == nil {
		l = logging.Component("remotenode")
	}
	if nodeID != "" {
		l = l.With("node_id", nodeID)
	}
	return l
}

func (a *Agent) logger() *slog.Logger {
	if a != nil && a.log != nil {
		return a.log
	}
	l := logging.Component("remotenode")
	if a != nil && a.creds != nil && a.creds.Config.NodeID != "" {
		return l.With("node_id", a.creds.Config.NodeID)
	}
	return l
}

func (t *tunnelTracker) logger() *slog.Logger {
	if t != nil && t.log != nil {
		return t.log
	}
	return logging.Component("remotenode")
}

func (m *DownloadManager) logger() *slog.Logger {
	if m != nil && m.log != nil {
		return m.log
	}
	return logging.Component("remotenode")
}

func (w *connWriter) logger() *slog.Logger {
	if w != nil && w.log != nil {
		return w.log
	}
	return logging.Component("remotenode")
}

// recoverAgentGoroutine MUST be invoked directly via defer so recover() catches
// unexpected panics inside background goroutines instead of crashing inferyardd.
func recoverAgentGoroutine(l *slog.Logger, goroutine string, attrs ...any) {
	r := recover()
	if r == nil {
		return
	}
	if l == nil {
		l = logging.Component("remotenode")
	}
	fields := make([]any, 0, len(attrs)+6)
	fields = append(fields,
		"goroutine", goroutine,
		"panic", fmt.Sprintf("%v", r),
		"stack", string(debug.Stack()),
	)
	fields = append(fields, attrs...)
	l.Error("remotenode_goroutine_panic", fields...)
}

func spawnStoppableLogged(l *slog.Logger, name string, fn func(stop <-chan struct{})) func() {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		defer recoverAgentGoroutine(l, name)
		fn(stop)
	}()
	var once sync.Once
	return func() { once.Do(func() { close(stop); <-done }) }
}

func catchRPCLogged[T any](l *slog.Logger, rpcID, method string, fn func() T) (v T, err *remote.RPCError) {
	return catchRPCLoggedWithThreshold(l, rpcID, method, defaultSlowRPCThreshold, fn)
}

func catchRPCLoggedWithThreshold[T any](l *slog.Logger, rpcID, method string, slowThreshold time.Duration, fn func() T) (v T, err *remote.RPCError) {
	if l == nil {
		l = logging.Component("remotenode")
	}
	started := time.Now()
	defer func() {
		elapsed := time.Since(started)
		elapsedMS := elapsed.Milliseconds()
		r := recover()
		if r == nil {
			if method != "" && slowThreshold > 0 && elapsed >= slowThreshold {
				l.Warn("remotenode_rpc_slow",
					"rpc_id", rpcID,
					"method", method,
					"elapsed_ms", elapsedMS,
				)
			}
			return
		}
		if b, ok := r.(bail); ok {
			if re, isRPC := errors.AsType[*remote.RPCError](b.err); isRPC {
				if method != "" {
					if re.Code == "cancelled" {
						l.Debug("remotenode_rpc_cancelled",
							"rpc_id", rpcID,
							"method", method,
							"elapsed_ms", elapsedMS,
						)
					} else {
						attrs := []any{
							"rpc_id", rpcID,
							"method", method,
							"code", re.Code,
							"error", re.Message,
							"elapsed_ms", elapsedMS,
						}
						if re.Code == "operation_failed" || re.Code == "internal_error" {
							l.Error("remotenode_rpc_failed", attrs...)
						} else {
							l.Warn("remotenode_rpc_rejected", attrs...)
						}
					}
				}
				err = re
				return
			}
			l.Error("remotenode_rpc_failed",
				"rpc_id", rpcID,
				"method", method,
				"error", b.err,
				"elapsed_ms", elapsedMS,
			)
			err = rpcErrFailed(b.err.Error())
			return
		}
		l.Error("remotenode_rpc_panic",
			"rpc_id", rpcID,
			"method", method,
			"panic", fmt.Sprintf("%v", r),
			"stack", string(debug.Stack()),
			"elapsed_ms", elapsedMS,
		)
		err = rpcErrFailed("internal panic")
	}()
	return fn(), nil
}
