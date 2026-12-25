package remotenode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/logging"
	"inferyard/studio/internal/remote"
)

func newTestJSONLogger(t *testing.T, buf *bytes.Buffer) *slog.Logger {
	t.Helper()
	logger, closer, err := logging.New(logging.Config{
		Component: "remotenode",
		Level:     slog.LevelDebug,
		Format:    logging.FormatJSON,
		Writer:    buf,
	})
	if err != nil {
		t.Fatalf("logging.New: %v", err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	return logger
}

func decodeJSONLogLines(t *testing.T, buf *bytes.Buffer) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("unmarshal log line %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

func assertNumericFieldNonNeg(t *testing.T, rec map[string]any, key string) float64 {
	t.Helper()
	v, ok := rec[key].(float64)
	if !ok || v < 0 {
		t.Fatalf("expected non-negative numeric %q in %+v", key, rec)
	}
	return v
}

func TestCatchRPCLoggedRecoversUnexpectedPanicAndLogsStack(t *testing.T) {
	var buf bytes.Buffer
	logger := newTestJSONLogger(t, &buf)

	_, rpcErr := catchRPCLogged(logger, "req-panic-1", "node.test_panic", func() any {
		panic("nil pointer boom with sk-secret12345678")
	})
	if rpcErr == nil || rpcErr.Code != "operation_failed" {
		t.Fatalf("expected operation_failed RPC error, got %+v", rpcErr)
	}
	raw := buf.String()
	if strings.Contains(raw, "sk-secret12345678") {
		t.Fatalf("secret leaked in panic log: %s", raw)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("unmarshal panic log: %v (%s)", err, raw)
	}
	if rec["msg"] != "remotenode_rpc_panic" || rec["rpc_id"] != "req-panic-1" || rec["method"] != "node.test_panic" {
		t.Fatalf("unexpected panic log record: %+v", rec)
	}
	assertNumericFieldNonNeg(t, rec, "elapsed_ms")
	stack, _ := rec["stack"].(string)
	if !strings.Contains(stack, "TestCatchRPCLoggedRecoversUnexpectedPanicAndLogsStack") {
		t.Fatalf("expected stack trace in panic log, got %q", stack)
	}
}

func TestCatchRPCLoggedLogsRawErrorBeforeWrapping(t *testing.T) {
	var buf bytes.Buffer
	logger := newTestJSONLogger(t, &buf)

	_, rpcErr := catchRPCLogged(logger, "req-err-1", "service.start", func() any {
		check(errors.New("disk full while opening Bearer secret-tok-42"))
		return nil
	})
	if rpcErr == nil || rpcErr.Code != "operation_failed" {
		t.Fatalf("expected operation_failed RPC error, got %+v", rpcErr)
	}
	raw := buf.String()
	if strings.Contains(raw, "secret-tok-42") {
		t.Fatalf("secret leaked in RPC error log: %s", raw)
	}
	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("unmarshal log: %v (%s)", err, raw)
	}
	if rec["msg"] != "remotenode_rpc_failed" || rec["rpc_id"] != "req-err-1" || rec["method"] != "service.start" {
		t.Fatalf("unexpected error log record: %+v", rec)
	}
	assertNumericFieldNonNeg(t, rec, "elapsed_ms")
}

func TestRecoverAgentGoroutineLogsPanic(t *testing.T) {
	var buf bytes.Buffer
	logger := newTestJSONLogger(t, &buf)

	done := make(chan struct{})
	go func() {
		defer close(done)
		defer recoverAgentGoroutine(logger, "unit_bg_worker", "stream_id", "s-1")
		panic("unexpected worker crash")
	}()
	<-done

	var rec map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(buf.Bytes()), &rec); err != nil {
		t.Fatalf("unmarshal goroutine panic log: %v (%s)", err, buf.String())
	}
	if rec["msg"] != "remotenode_goroutine_panic" || rec["goroutine"] != "unit_bg_worker" || rec["stream_id"] != "s-1" {
		t.Fatalf("unexpected goroutine panic record: %+v", rec)
	}
	if stack, _ := rec["stack"].(string); stack == "" {
		t.Fatalf("expected non-empty stack trace: %+v", rec)
	}
}

func TestCatchRPCLoggedElapsedMSForRejectedFailedAndSlow(t *testing.T) {
	var buf bytes.Buffer
	logger := newAgentLogger(newTestJSONLogger(t, &buf), "node-obs-42")

	// 1. Rejected RPC logs Warn with elapsed_ms and node_id.
	_, rpcErr := catchRPCLogged(logger, "req-rej-1", "node.workspace_set", func() any {
		assertRPC(false, "invalid_params", "bad path")
		return nil
	})
	if rpcErr == nil || rpcErr.Code != "invalid_params" {
		t.Fatalf("expected invalid_params, got %+v", rpcErr)
	}

	// 2. Slow successful RPC logs Warn with elapsed_ms >= threshold.
	val, rpcErr := catchRPCLoggedWithThreshold(logger, "req-slow-1", "node.assets_scan", 15*time.Millisecond, func() string {
		time.Sleep(25 * time.Millisecond)
		return "ok"
	})
	if rpcErr != nil || val != "ok" {
		t.Fatalf("unexpected slow RPC outcome: val=%q err=%+v", val, rpcErr)
	}

	// 3. Fast successful RPC emits no slow/error record.
	val, rpcErr = catchRPCLoggedWithThreshold(logger, "req-fast-1", "node.ping", 5*time.Second, func() string {
		return "pong"
	})
	if rpcErr != nil || val != "pong" {
		t.Fatalf("unexpected fast RPC outcome: val=%q err=%+v", val, rpcErr)
	}

	recs := decodeJSONLogLines(t, &buf)
	if len(recs) != 2 {
		t.Fatalf("expected 2 log records (rejected + slow), got %d: %+v", len(recs), recs)
	}
	rej := recs[0]
	if rej["msg"] != "remotenode_rpc_rejected" || rej["rpc_id"] != "req-rej-1" || rej["method"] != "node.workspace_set" || rej["node_id"] != "node-obs-42" || rej["code"] != "invalid_params" {
		t.Fatalf("unexpected rejected record: %+v", rej)
	}
	assertNumericFieldNonNeg(t, rej, "elapsed_ms")

	slow := recs[1]
	if slow["msg"] != "remotenode_rpc_slow" || slow["rpc_id"] != "req-slow-1" || slow["method"] != "node.assets_scan" || slow["node_id"] != "node-obs-42" {
		t.Fatalf("unexpected slow record: %+v", slow)
	}
	if ms := assertNumericFieldNonNeg(t, slow, "elapsed_ms"); ms < 15 {
		t.Fatalf("expected slow elapsed_ms >= 15, got %v", ms)
	}
}

func TestAgentInvokeRPCWithIDLogsNodeIDAndLatency(t *testing.T) {
	hub := startTestHub(t)
	stateDir := t.TempDir()
	joined := pairTestNode(t, hub, stateDir)

	var buf bytes.Buffer
	logger := newTestJSONLogger(t, &buf)
	agent, err := NewAgent(AgentOptions{
		StateDir: stateDir,
		Logger:   logger,
		CustomRPCHandler: func(_ context.Context, method string, _ json.RawMessage) (any, *remote.RPCError) {
			if method == "custom.slow" {
				time.Sleep(25 * time.Millisecond)
				return map[string]any{"done": true}, nil
			}
			return nil, rpcErr("method_not_found", "unknown")
		},
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	defer agent.Close()
	agent.rpcSlowThreshold = 15 * time.Millisecond

	if out, rpcErr := agent.invokeRPCWithID(t.Context(), "rpc-slow-e2e", "custom.slow", []byte(`{}`)); rpcErr != nil || out == nil {
		t.Fatalf("custom.slow failed: out=%+v err=%+v", out, rpcErr)
	}
	if _, rpcErr := agent.invokeRPCWithID(t.Context(), "rpc-missing-e2e", "no.such.method", []byte(`{}`)); rpcErr == nil || rpcErr.Code != "method_not_found" {
		t.Fatalf("expected method_not_found, got %+v", rpcErr)
	}
	// Missing request_id in dispatcher logs structured rejection with node_id without panicking.
	disp := &rpcDispatcher{agent: agent, baseCtx: t.Context(), inflight: map[string]*inflightRPC{}}
	disp.dispatch(remote.ControlV2Frame{Type: remote.ControlV2FrameRPCReq, Method: "node.ping"})

	var sawSlow, sawMissingMethod, sawMissingReqID bool
	for _, rec := range decodeJSONLogLines(t, &buf) {
		switch rec["msg"] {
		case "remotenode_rpc_slow":
			if rec["rpc_id"] == "rpc-slow-e2e" && rec["method"] == "custom.slow" && rec["node_id"] == joined.NodeID {
				if assertNumericFieldNonNeg(t, rec, "elapsed_ms") >= 15 {
					sawSlow = true
				}
			}
		case "remotenode_rpc_rejected":
			if rec["rpc_id"] == "rpc-missing-e2e" && rec["method"] == "no.such.method" && rec["node_id"] == joined.NodeID && rec["code"] == "method_not_found" {
				assertNumericFieldNonNeg(t, rec, "elapsed_ms")
				sawMissingMethod = true
			}
			if rec["rpc_id"] == "" && rec["method"] == "node.ping" && rec["node_id"] == joined.NodeID && rec["code"] == "invalid_request" {
				assertNumericFieldNonNeg(t, rec, "elapsed_ms")
				sawMissingReqID = true
			}
		}
	}
	if !sawSlow || !sawMissingMethod || !sawMissingReqID {
		t.Fatalf("missing expected RPC logs (slow=%v missingMethod=%v missingReqID=%v): %s", sawSlow, sawMissingMethod, sawMissingReqID, buf.String())
	}
}

func TestSplitModulesTunnelRejectionAndDownloadPanicRecovery(t *testing.T) {
	// 1. Tunnel tracker (agent_tunnel.go) logs Warn on rejected port with node_id.
	var tunBuf bytes.Buffer
	tunLog := newAgentLogger(newTestJSONLogger(t, &tunBuf), "node-tun-1")
	stateDir := t.TempDir()
	dbRef := &agentDBRef{stateDir: stateDir}
	defer dbRef.Close()
	receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, DBRef: dbRef})
	tracker := &tunnelTracker{
		log: tunLog, receipts: receipts,
		conns: map[net.Conn]struct{}{}, portActive: map[int]int{}, portOpened: map[int]int{},
	}
	tracker.handleOpen(t.Context(), nil, "127.0.0.1:9999", remote.ControlV2Frame{
		Type: remote.ControlV2FrameOpenTunnel, StreamID: "stream-blocked", ServiceID: "svc-x", TargetPort: 54321,
	})
	if active, opened := tracker.portStats(54321); active != 0 || opened != 0 {
		t.Fatalf("expected 0 tunnel stats for blocked port, got active=%d opened=%d", active, opened)
	}
	tunRecs := decodeJSONLogLines(t, &tunBuf)
	if len(tunRecs) != 1 || tunRecs[0]["msg"] != "remotenode_tunnel_rejected" || tunRecs[0]["node_id"] != "node-tun-1" || tunRecs[0]["stream_id"] != "stream-blocked" {
		t.Fatalf("unexpected tunnel rejection log: %+v", tunRecs)
	}

	// 2. Download worker panic (agent_downloads.go) is recovered, logged, and transitions task to failed.
	var dlBuf bytes.Buffer
	dlLog := newAgentLogger(newTestJSONLogger(t, &dlBuf), "node-dl-1")
	var eventCalls atomic.Int32
	terminalCh := make(chan DownloadRecord, 1)
	dm := &DownloadManager{
		stateDir: stateDir, log: dlLog, receipts: receipts,
		downloads: map[string]*downloadTask{},
		onEvent: func(f remote.ControlV2Frame) {
			if eventCalls.Add(1) == 1 {
				panic("simulated download event callback crash")
			}
			var payload struct {
				Download DownloadRecord `json:"download"`
			}
			if json.Unmarshal(f.Data, &payload) == nil && payload.Download.FinishedAt != nil {
				select {
				case terminalCh <- payload.Download:
				default:
				}
			}
		},
	}
	defer dm.Close()

	rec, rpcErr := dm.Start(map[string]any{
		"task_id": "dl-panic-1", "kind": "engine", "title": "llama",
		"source": "github", "source_url": "https://example.invalid/llama.zip",
		"family": "llama-cpp", "release_id": "b1",
	})
	if rpcErr != nil || rec.TaskID != "dl-panic-1" {
		t.Fatalf("DownloadManager.Start: rec=%+v err=%+v", rec, rpcErr)
	}
	select {
	case term := <-terminalCh:
		if term.State != "failed" || term.FinishedAt == nil {
			t.Fatalf("expected failed terminal download record after panic, got %+v", term)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for recovered download task to reach terminal state")
	}
	dm.Close()
	if dm.HasActive() {
		t.Fatalf("expected no active downloads after worker panic recovery")
	}
	var sawPanic bool
	for _, logRec := range decodeJSONLogLines(t, &dlBuf) {
		if logRec["msg"] == "remotenode_goroutine_panic" && logRec["goroutine"] == "download_worker" && logRec["task_id"] == "dl-panic-1" && logRec["node_id"] == "node-dl-1" {
			sawPanic = true
		}
	}
	if !sawPanic {
		t.Fatalf("expected download_worker goroutine panic log, got: %s", dlBuf.String())
	}
}

func TestSplitModulesPathsAndBailHelpers(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "ws")
	modelFile := filepath.Join(ws, "models", "qwen", "model.gguf")
	if owner := owningWorkspace(modelFile, []string{ws}); owner != ws {
		t.Fatalf("owningWorkspace mismatch: got %q want %q", owner, ws)
	}
	if !isPathStrictlyWithin(modelFile, ws) || isPathStrictlyWithin(ws, ws) {
		t.Fatalf("isPathStrictlyWithin contract broken")
	}
	if !pathsOverlap(ws, modelFile) || !pathsOverlap(modelFile, ws) {
		t.Fatalf("pathsOverlap contract broken")
	}
	if doc, rpcErr := decodeRPCParamsObject(nil); rpcErr != nil || len(doc) != 0 {
		t.Fatalf("decodeRPCParamsObject(nil): doc=%+v err=%+v", doc, rpcErr)
	}
	if _, rpcErr := decodeRPCParamsObject([]byte(`["not-an-object"]`)); rpcErr == nil || rpcErr.Code != "invalid_params" {
		t.Fatalf("expected invalid_params for array params, got %+v", rpcErr)
	}
	// Unmarshalable event payload must not panic or deliver a broken frame.
	called := false
	emitControlEvent(func(remote.ControlV2Frame) { called = true }, "test.broken", map[string]any{"bad": make(chan int)})
	if called {
		t.Fatalf("expected emitControlEvent to skip unmarshalable payload")
	}
}
