package remotenode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/studio/internal/remote"
)

type inflightRPC struct {
	cancel    context.CancelFunc
	cancelled atomic.Bool
}

type rpcDispatcher struct {
	agent    *Agent
	writer   *connWriter
	baseCtx  context.Context
	mu       sync.Mutex
	closed   bool
	inflight map[string]*inflightRPC
	wg       sync.WaitGroup
}

func (d *rpcDispatcher) dispatch(frame remote.ControlV2Frame) {
	log := d.agent.logger()
	if frame.RequestID == "" {
		log.Warn("remotenode_rpc_rejected", "rpc_id", "", "method", frame.Method, "code", "invalid_request", "error", "request_id is required", "elapsed_ms", int64(0))
		return
	}
	if frame.Method == "" {
		log.Warn("remotenode_rpc_rejected", "rpc_id", frame.RequestID, "method", "", "code", "invalid_request", "error", "RPC method is required", "elapsed_ms", int64(0))
		d.sendError(frame.RequestID, remote.RPCStateFailed, rpcErr("invalid_request", "RPC method is required"))
		return
	}
	rpcCtx, cancel := context.WithCancel(d.baseCtx)
	entry := &inflightRPC{cancel: cancel}
	if !withLockVal(&d.mu, func() bool {
		if _, dup := d.inflight[frame.RequestID]; d.closed || dup {
			return false
		}
		d.inflight[frame.RequestID] = entry
		return true
	}) {
		cancel()
		log.Warn("remotenode_rpc_rejected", "rpc_id", frame.RequestID, "method", frame.Method, "code", "duplicate_request_id", "error", "request_id already active", "elapsed_ms", int64(0))
		d.sendError(frame.RequestID, remote.RPCStateFailed, rpcErr("duplicate_request_id", "request_id already active"))
		return
	}
	d.wg.Go(func() {
		defer recoverAgentGoroutine(log, "rpc_dispatch", "rpc_id", frame.RequestID, "method", frame.Method)
		defer func() {
			withLock(&d.mu, func() {
				if d.inflight[frame.RequestID] == entry {
					delete(d.inflight, frame.RequestID)
				}
			})
			entry.cancel()
		}()
		started := time.Now()
		res, err := d.agent.invokeRPCWithID(rpcCtx, frame.RequestID, frame.Method, frame.Params)
		elapsedMS := time.Since(started).Milliseconds()
		if entry.cancelled.Load() || errors.Is(rpcCtx.Err(), context.Canceled) {
			log.Debug("remotenode_rpc_cancelled", "rpc_id", frame.RequestID, "method", frame.Method, "elapsed_ms", elapsedMS)
			d.sendError(frame.RequestID, remote.RPCStateCancelled, cancelledRPCError())
			return
		}
		if err != nil {
			d.sendError(frame.RequestID, pick(err.Code == "cancelled", remote.RPCStateCancelled, remote.RPCStateFailed), err)
			return
		}
		if rawRes, mErr := json.Marshal(res); mErr != nil {
			log.Error("remotenode_rpc_marshal_failed", "rpc_id", frame.RequestID, "method", frame.Method, "elapsed_ms", elapsedMS, "error", mErr)
			d.sendError(frame.RequestID, remote.RPCStateFailed, rpcErr("internal_error", fmt.Sprintf("marshal RPC result: %v", mErr)))
		} else if wErr := d.writer.writeFrame(remote.ControlV2Frame{Type: remote.ControlV2FrameRPCResp, RequestID: frame.RequestID, TerminalState: remote.RPCStateCompleted, Result: rawRes}); wErr != nil && d.baseCtx.Err() == nil {
			log.Warn("remotenode_rpc_write_failed", "rpc_id", frame.RequestID, "method", frame.Method, "elapsed_ms", elapsedMS, "error", wErr)
		}
	})
}

func (d *rpcDispatcher) cancel(requestID string) {
	if entry := withLockVal(&d.mu, func() *inflightRPC { return d.inflight[requestID] }); entry != nil {
		entry.cancelled.Store(true)
		entry.cancel()
	}
}

func (d *rpcDispatcher) closeAll() {
	withLock(&d.mu, func() {
		d.closed = true
		for _, entry := range d.inflight {
			entry.cancel()
		}
	})
	d.wg.Wait()
}

func (d *rpcDispatcher) sendError(requestID string, state remote.RPCTerminalState, err *remote.RPCError) {
	if wErr := d.writer.writeFrame(remote.ControlV2Frame{Type: remote.ControlV2FrameRPCResp, RequestID: requestID, TerminalState: state, Error: err}); wErr != nil && d.baseCtx.Err() == nil {
		d.agent.logger().Warn("remotenode_rpc_error_write_failed", "rpc_id", requestID, "error", wErr)
	}
}

func (a *Agent) invokeRPC(ctx context.Context, method string, rawParams json.RawMessage) (any, *remote.RPCError) {
	return a.invokeRPCWithID(ctx, "", method, rawParams)
}

func (a *Agent) invokeRPCWithID(ctx context.Context, requestID, method string, rawParams json.RawMessage) (any, *remote.RPCError) {
	return catchRPCLoggedWithThreshold(a.logger(), requestID, method, a.slowRPCThreshold(), func() any {
		switch method {
		case remote.MethodNodePing:
			return map[string]any{"ok": true, "node_id": a.creds.Config.NodeID, "cli_version": a.cliVersion(), "protocol_version": remote.ProtocolVersionV2, "autostart_installed": a.autostartInstalled(), "adopted_services": a.receipts.AdoptedServices()}
		case remote.MethodNodeAssetDelete, remote.MethodWorkspaceClean:
			return mustRPC(a.handleAssetOrWorkspaceClean(rawParams, method == remote.MethodNodeAssetDelete))
		case remote.MethodNodeCLIUpgrade:
			return mustRPC(a.handleNodeCLIUpgrade(ctx, rawParams))
		case remote.MethodReportExport:
			return mustRPC(a.handleReportExport(ctx, rawParams))
		}
		reqJobID := func(p map[string]any) string {
			s, ok := p["job_id"].(string)
			assertRPC(ok && s != "", "", "job_id is required")
			return s
		}
		if fn, ok := map[string]func(map[string]any) any{
			remote.MethodNodeModelRootsGet: func(map[string]any) any { return mustRPC(a.modelRootsResp()) },
			remote.MethodNodeModelRootsSet: a.handleModelRootsSet,
			remote.MethodNodeWorkspaceSet:  a.handleWorkspaceSet,
			remote.MethodNodeDeviceCheck:   func(p map[string]any) any { return a.handleDeviceCheck(ctx, p) },
			remote.MethodNodeAssetsScan:    func(p map[string]any) any { return a.handleAssetsScan(ctx, p) },
			remote.MethodNodeDownloadStart: func(p map[string]any) any {
				return a.reqPrepGuard(&a.downloadsPreparing, func() any { return mustRPC(a.downloads.Start(p)) })
			},
			remote.MethodNodeDownloadList:   func(map[string]any) any { return map[string]any{"downloads": a.downloads.List()} },
			remote.MethodNodeDownloadCancel: func(p map[string]any) any { return mustRPC(a.downloads.Cancel(stringField(p, "task_id"))) },
			remote.MethodServiceList:        func(map[string]any) any { return map[string]any{"services": a.services.List()} },
			remote.MethodServiceStart: func(p map[string]any) any {
				return a.reqPrepGuard(nil, func() any { return mustRPC(a.services.Start(ctx, p)) })
			},
			remote.MethodServiceStop: func(p map[string]any) any { return a.handleServiceStop(ctx, p) },
			remote.MethodServiceLogs: a.handleServiceLogs,
			remote.MethodJobList:     func(map[string]any) any { return map[string]any{"jobs": a.jobs.List()} },
			remote.MethodJobStart: func(p map[string]any) any {
				return a.reqPrepGuard(&a.jobsPreparing, func() any { return mustRPC(a.jobs.Start(ctx, p)) })
			},
			remote.MethodJobCancel:   func(p map[string]any) any { return mustRPC(a.jobs.Cancel(p)) },
			remote.MethodReportList:  func(map[string]any) any { return a.handleReportList() },
			remote.MethodJobProgress: func(p map[string]any) any { return mustRPC(a.jobs.Progress(reqJobID(p))) },
			remote.MethodAgentBenchDrivers: func(map[string]any) any {
				a.reloadExtensions()
				return map[string]any{"drivers": agentbench.DetectDrivers(ctx)}
			},
			remote.MethodAgentBenchStart: func(p map[string]any) any {
				a.reloadExtensions()
				params := cloneMapShallow(p)
				params["action"] = "agent_bench"
				return a.reqPrepGuard(&a.jobsPreparing, func() any { return mustRPC(a.jobs.Start(ctx, params)) })
			},
			remote.MethodAgentBenchRead: func(p map[string]any) any { return mustRPC(a.jobs.AgentBenchResult(reqJobID(p))) },
		}[method]; ok {
			return fn(mustRPC(decodeRPCParamsObject(rawParams)))
		}
		if a.opts.CustomRPCHandler != nil {
			return mustRPC(a.opts.CustomRPCHandler(ctx, method, rawParams))
		}
		checkRPC(rpcErr("method_not_found", "unsupported RPC method: "+method))
		return nil
	})
}

func decodeRPCParamsObject(raw json.RawMessage) (map[string]any, *remote.RPCError) {
	if trimmed := bytes.TrimSpace(raw); len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]any{}, nil
	} else if doc, err := decodeJSONObject(trimmed); err != nil {
		return nil, rpcErrInvalid("RPC params must be an object")
	} else {
		return doc, nil
	}
}
