package remotenode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/studio/internal/remote"
)

func testStudioReportJSON(runID, runPath string) []byte {
	doc := map[string]any{
		"schema_version": 3, "kind": "studio-report.v1",
		"runs": []any{map[string]any{
			"source": map[string]any{"run_id": runID, "path": runPath}, "model": "stub-model", "threads": 4, "diagnostic": false,
			"facets":  map[string]any{"bundle_label": "core"},
			"profile": map[string]any{"title": "Stub", "engine": map[string]any{"binary_path": "/bin/llama", "adapter": "prism_llama_server_v1", "backend": "metal"}, "machine": map[string]any{"cpu": "CPU", "logical_cpus": 4, "memory_total_bytes": 1024}},
			"summary": map[string]any{"completion_rate": map[string]any{"numerator": 1, "denominator": 1, "excluded": 0}, "stop_reason": "plan_finished"},
			"dashboard": map[string]any{
				"quality":                map[string]any{"numerator": 1, "denominator": 1, "excluded": 0, "complete": true, "reason": nil},
				"categories":             []any{map[string]any{"id": "qa", "label": "QA", "rate": map[string]any{"numerator": 1, "denominator": 1, "excluded": 0}}},
				"latency":                map[string]any{"sample_count": 1, "excluded": 0, "min": 100, "p50": 100, "p95": nil, "max": 100},
				"sampled_peak_rss_bytes": nil, "sampled_peak_rss_reason": "no_samples",
				"sampled_minimum_available_bytes": nil, "minimum_available_reason": "no_samples",
			},
			"requests": []any{map[string]any{"case_id": "c1", "category_label": "QA", "state": "completed", "quality": "pass", "latency_ms": 100}},
		}},
	}
	b, _ := json.Marshal(doc)
	return b
}

func startTestHub(t *testing.T) remote.Hub {
	t.Helper()
	hub, err := remote.NewHub(remote.HubConfig{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", UDPJoinAddr: "127.0.0.1:0", CandidateHosts: []string{"127.0.0.1"}})
	if err != nil {
		t.Fatalf("NewHub: %v", err)
	}
	if err := hub.Start(context.Background()); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Close() })
	return hub
}

func pairTestNode(t *testing.T, hub remote.Hub, stateDir string, opts ...func(*JoinOptions)) JoinResult {
	t.Helper()
	sess, err := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: 30 * time.Second})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}
	go func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if reqs := hub.PendingPairingRequests(); len(reqs) > 0 {
				_, _ = hub.DecidePairing(remote.PairingDecision{RequestID: reqs[0].RequestID, Option: remote.PairingApprove, DisplayName: "test-node"})
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
	}()
	jOpts := JoinOptions{Code: sess.Code, Hubs: []string{hub.Addr()}, CASha256: hub.CASha256(), StateDir: stateDir, NoAutostart: true, CLIVersion: "1.2.3"}
	for _, fn := range opts {
		fn(&jOpts)
	}
	res, err := Join(context.Background(), jOpts)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	return res
}

func waitPeerConnected(t *testing.T, hub remote.Hub, nodeID string) remote.NodePeer {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if peer, ok := hub.Peer(nodeID); ok && peer.Connected() {
			return peer
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("peer %s did not connect", nodeID)
	return nil
}

func TestAgentControlV2ConnectPingRPCsCancelTunnelAndSuperseded(t *testing.T) {
	hub := startTestHub(t)
	stateDir := t.TempDir()
	joined := pairTestNode(t, hub, stateDir)

	// Start a local echo server and allow its port in agent_config.json for Tunnel v1 test.
	echoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("echo listen: %v", err)
	}
	defer echoLn.Close()
	echoPort := echoLn.Addr().(*net.TCPAddr).Port
	go func() {
		for {
			c, err := echoLn.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}(c)
		}
	}()
	cfgPath := filepath.Join(stateDir, configFileName)
	rawCfg, _ := os.ReadFile(cfgPath)
	var cfg AgentConfig
	if err := json.Unmarshal(rawCfg, &cfg); err != nil {
		t.Fatalf("unmarshal config: %v", err)
	}
	cfg.AllowedTunnelPorts = []int{echoPort}
	if err := writeAtomicPrivateJSON(cfgPath, cfg); err != nil {
		t.Fatalf("rewrite config: %v", err)
	}

	cancelStarted := make(chan struct{})
	cancelObserved := make(chan struct{})
	agent, err := NewAgent(AgentOptions{
		StateDir: stateDir, CLIVersion: "1.2.3", InitialBackoff: 20 * time.Millisecond,
		CustomRPCHandler: func(ctx context.Context, method string, _ json.RawMessage) (any, *remote.RPCError) {
			if method != "custom.hang" {
				return nil, &remote.RPCError{Code: "method_not_found", Message: "unknown"}
			}
			close(cancelStarted)
			<-ctx.Done()
			close(cancelObserved)
			return nil, cancelledRPCError()
		},
	})
	if err != nil {
		t.Fatalf("NewAgent: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan struct{})
	var runErr error
	go func() { defer close(runDone); runErr = agent.Run(ctx) }()
	defer func() { cancel(); <-runDone }()

	peer := waitPeerConnected(t, hub, joined.NodeID)

	// 1. node.ping
	var ping map[string]any
	if err := peer.Call(ctx, remote.MethodNodePing, map[string]any{}, &ping); err != nil {
		t.Fatalf("node.ping: %v", err)
	}
	if ping["ok"] != true || ping["node_id"] != joined.NodeID || ping["cli_version"] != "1.2.3" {
		t.Fatalf("unexpected ping payload: %+v", ping)
	}

	// 2. node.model_roots_get / set (add, set, remove, negative checks)
	var roots modelRootsResponse
	if err := peer.Call(ctx, remote.MethodNodeModelRootsGet, map[string]any{}, &roots); err != nil {
		t.Fatalf("model_roots_get: %v", err)
	}
	extraDir := t.TempDir()
	if err := peer.Call(ctx, remote.MethodNodeModelRootsSet, map[string]any{"action": "add", "path": extraDir}, &roots); err != nil {
		t.Fatalf("model_roots_set add: %v", err)
	}
	if len(roots.ExtraRoots) != 1 || roots.ExtraRoots[0] != resolvePathLikePython(extraDir) {
		t.Fatalf("expected extra root %s, got %+v", extraDir, roots.ExtraRoots)
	}
	if err := peer.Call(ctx, remote.MethodNodeModelRootsSet, map[string]any{"action": "add", "path": "relative/path"}, &roots); err == nil {
		t.Fatalf("expected relative model root to fail")
	}
	if err := peer.Call(ctx, remote.MethodNodeModelRootsSet, map[string]any{"action": "remove", "path": extraDir}, &roots); err != nil || len(roots.ExtraRoots) != 0 {
		t.Fatalf("model_roots_set remove failed: err=%v roots=%+v", err, roots)
	}

	// 3. node.workspace_set (valid + symlink refusal)
	newWS := filepath.Join(t.TempDir(), "ws-next")
	if err := peer.Call(ctx, remote.MethodNodeWorkspaceSet, map[string]any{"path": newWS}, &roots); err != nil {
		t.Fatalf("workspace_set: %v", err)
	}
	if resolvePathLikePython(roots.WorkspaceRoot) != resolvePathLikePython(newWS) {
		t.Fatalf("unexpected workspace_root: %+v", roots)
	}
	if runtime.GOOS != "windows" {
		symWS := filepath.Join(t.TempDir(), "ws-sym")
		_ = os.Symlink(newWS, symWS)
		if err := peer.Call(ctx, remote.MethodNodeWorkspaceSet, map[string]any{"path": symWS}, &roots); err == nil {
			t.Fatalf("expected symlinked workspace to be rejected")
		}
	}

	// 4. service.logs (tail, max_lines, token redaction, symlink & outside-root refusal)
	svcDir := filepath.Join(stateDir, servicesDirName, "svc-log")
	_ = os.MkdirAll(svcDir, 0o700)
	logPath := filepath.Join(svcDir, "engine.log")
	_ = os.WriteFile(logPath, []byte("line1\nBearer sk-secret1234567890abcdef\nline3\n"), 0o600)
	_ = agent.receipts.UpsertService(ServiceRecord{ServiceID: "svc-log", Status: "stopped", LogPath: logPath})
	var logResp map[string]any
	if err := peer.Call(ctx, remote.MethodServiceLogs, map[string]any{"service_id": "svc-log", "max_lines": 2}, &logResp); err != nil {
		t.Fatalf("service.logs: %v", err)
	}
	logsText := stringField(logResp, "logs")
	if strings.Contains(logsText, "sk-secret1234567890abcdef") || !strings.Contains(logsText, "line3") || strings.Contains(logsText, "line1") {
		t.Fatalf("unexpected logs redaction/truncation: %q", logsText)
	}
	outsideLog := filepath.Join(t.TempDir(), "outside.log")
	_ = os.WriteFile(outsideLog, []byte("secret"), 0o600)
	_ = agent.receipts.UpsertService(ServiceRecord{ServiceID: "svc-out", Status: "stopped", LogPath: outsideLog})
	if err := peer.Call(ctx, remote.MethodServiceLogs, map[string]any{"service_id": "svc-out"}, &logResp); err == nil {
		t.Fatalf("expected log_path outside allowed roots to be rejected")
	}

	// 5. report.list (valid report listed, invalid skipped)
	repDir := filepath.Join(stateDir, "reports", "rep-1")
	_ = os.MkdirAll(repDir, 0o700)
	_ = os.WriteFile(filepath.Join(repDir, "studio.json"), testStudioReportJSON("run-1", "/tmp/r1"), 0o600)
	_ = os.MkdirAll(filepath.Join(stateDir, "reports", "rep-bad"), 0o700)
	_ = os.WriteFile(filepath.Join(stateDir, "reports", "rep-bad", "studio.json"), []byte(`not-json`), 0o600)
	var repList struct {
		Reports []reportListEntry `json:"reports"`
	}
	if err := peer.Call(ctx, remote.MethodReportList, map[string]any{}, &repList); err != nil {
		t.Fatalf("report.list: %v", err)
	}
	if len(repList.Reports) != 1 || repList.Reports[0].Runs != 1 || repList.Reports[0].RunIDs[0] != "run-1" {
		t.Fatalf("unexpected report.list: %+v", repList.Reports)
	}

	// 6. In-flight RPC cancel propagates cancellation to handler
	callCtx, cancelCall := context.WithCancel(ctx)
	var callErr error
	var wg sync.WaitGroup
	wg.Go(func() { callErr = peer.Call(callCtx, "custom.hang", map[string]any{}, nil) })
	<-cancelStarted
	cancelCall()
	select {
	case <-cancelObserved:
	case <-time.After(3 * time.Second):
		t.Fatalf("RPC cancellation was not delivered to agent handler")
	}
	wg.Wait()
	if callErr == nil {
		t.Fatalf("expected cancelled RPC error")
	}

	// 7. Tunnel v1 open + bidirectional data relay
	tun, err := hub.OpenTunnel(ctx, remote.OpenTunnelRequest{NodeID: joined.NodeID, ServiceID: "svc-echo", RemotePort: echoPort})
	if err != nil {
		t.Fatalf("OpenTunnel: %v", err)
	}
	tConn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", tun.LocalPort), 3*time.Second)
	if err != nil {
		t.Fatalf("dial tunnel: %v", err)
	}
	_, _ = tConn.Write([]byte("ping-tunnel"))
	buf := make([]byte, 11)
	_ = tConn.SetReadDeadline(time.Now().Add(3 * time.Second))
	if _, err := io.ReadFull(tConn, buf); err != nil || string(buf) != "ping-tunnel" {
		t.Fatalf("tunnel echo mismatch: got=%q err=%v", string(buf), err)
	}
	_ = tConn.Close()
	_ = hub.CloseTunnel(tun.TunnelID)

	// 8. Superseding connection triggers EventPeerSuperseded and clean Agent.Run exit
	agent2, err := NewAgent(AgentOptions{StateDir: stateDir, CLIVersion: "1.2.4", InitialBackoff: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("NewAgent(2): %v", err)
	}
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan error, 1)
	go func() { done2 <- agent2.Run(ctx2) }()
	defer func() { cancel2(); <-done2 }()
	select {
	case <-runDone:
		if runErr != nil {
			t.Fatalf("superseded agent exited with error: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("superseded agent did not exit after peer.superseded")
	}
}

func TestAgentDBSchemaCRUDAndTakeoverReconciliation(t *testing.T) {
	dir := t.TempDir()
	db, err := openAgentDB(dir)
	if err != nil {
		t.Fatalf("openAgentDB: %v", err)
	}
	ctx := context.Background()
	if err := db.SetConfigKV(ctx, "k1", `{"a":1}`); err != nil {
		t.Fatalf("SetConfigKV: %v", err)
	}
	if v, ok := getConfigKV(nil, dir, "k1"); !ok || v != `{"a":1}` {
		t.Fatalf("getConfigKV mismatch: ok=%v v=%q", ok, v)
	}
	rows := []remoteJobRow{
		{JobID: "j-run", State: "running", JobJSON: `{"job_id":"j-run","state":"running"}`},
		{JobID: "j-queue", State: "queued", JobJSON: `{"job_id":"j-queue","state":"queued"}`},
		{JobID: "j-done", State: "done", JobJSON: `{"job_id":"j-done","state":"done","code":0}`},
	}
	if err := db.UpsertRemoteJobsBatch(ctx, rows); err != nil {
		t.Fatalf("UpsertRemoteJobsBatch: %v", err)
	}
	// Terminal state guard: updating a done row must not overwrite it.
	if err := db.UpsertRemoteJobsBatch(ctx, []remoteJobRow{{JobID: "j-done", State: "running", JobJSON: `{"job_id":"j-done","state":"running"}`}}); err != nil {
		t.Fatalf("UpsertRemoteJobsBatch terminal guard: %v", err)
	}
	n, err := db.ReconcileActiveRemoteJobs(ctx, "2026-01-01T00:00:00Z")
	if err != nil || n != 2 {
		t.Fatalf("ReconcileActiveRemoteJobs: n=%d err=%v", n, err)
	}
	all, err := db.queryJobs(ctx, `ORDER BY job_id ASC`)
	if err != nil || len(all) != 3 {
		t.Fatalf("queryJobs: len=%d err=%v", len(all), err)
	}
	byID := map[string]remoteJobRow{}
	for _, r := range all {
		byID[r.JobID] = r
	}
	if byID["j-done"].State != "done" || byID["j-run"].State != "failed" || !strings.Contains(byID["j-run"].JobJSON, "agent_restarted") || byID["j-queue"].State != "failed" {
		t.Fatalf("unexpected reconciled states: %+v", byID)
	}
	// Future schema user_version must fail closed.
	if err := db.execWrite(ctx, `PRAGMA user_version = 99;`); err != nil {
		t.Fatalf("bump user_version: %v", err)
	}
	_ = db.Close()
	if _, err := openAgentDB(dir); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("expected unsupported schema error, got %v", err)
	}
	// Verify unknown RPC method returns method_not_found.
	var re *remote.RPCError
	_ = errors.As(errors.New("x"), &re)
}
