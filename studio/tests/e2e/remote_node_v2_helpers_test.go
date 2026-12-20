package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/remote"
	"inferyard/studio/internal/remotenode"
)

func serveRemoteNodeEchoServer() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(1)
	}
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-sigCh
		_ = ln.Close()
		os.Exit(0)
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	ready, _ := json.Marshal(map[string]any{"port": port, "pid": os.Getpid()})
	_, _ = fmt.Fprintln(os.Stdout, string(ready))
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) {
			defer func() { _ = c.Close() }()
			_, _ = io.Copy(c, c)
		}(conn)
	}
}

type remoteNodeEchoProc struct {
	pid        int64
	startTicks int64
	port       int
}

func (p *remoteNodeEchoProc) isAlive() bool {
	same, err := (proctree.Ops{}).SameProcess(proctree.Identity{PID: p.pid, StartTicks: p.startTicks})
	return err == nil && same
}

type managedSubproc struct {
	cmd     *exec.Cmd
	cancel  context.CancelFunc
	exited  chan struct{}
	exitErr error
	out     *syncBuffer
}

func buildRealInferyardd(t *testing.T, outDir, targetVersion string) string {
	t.Helper()
	binPath := filepath.Join(outDir, inferyarddBinName())
	cmd := exec.Command("go", "build", "-ldflags", "-X main.version="+targetVersion, "-o", binPath, "./cmd/inferyardd")
	cmd.Dir = filepath.Join(repoRoot(t), "studio")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build inferyardd failed: %v\n%s", err, string(out))
	}
	return binPath
}

func startManagedSubprocess(t *testing.T, env []string, argv ...string) *managedSubproc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if len(env) > 0 {
		cmd.Env = env
	}
	out := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start subprocess %v: %v", argv, err)
	}
	proc := &managedSubproc{cmd: cmd, cancel: cancel, exited: make(chan struct{}), out: out}
	go func() {
		defer close(proc.exited)
		proc.exitErr = cmd.Wait()
	}()
	t.Cleanup(func() {
		select {
		case <-proc.exited:
			return
		default:
		}
		cancel()
		select {
		case <-proc.exited:
		case <-time.After(5 * time.Second):
			_ = cmd.Process.Kill()
			<-proc.exited
		}
	})
	return proc
}

func startRemoteNodeEchoServer(t *testing.T) *remoteNodeEchoProc {
	t.Helper()
	testBin, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test binary: %v", err)
	}
	cmd := exec.Command(testBin)
	cmd.Env = withEnvOverride(os.Environ(), "INFERYARD_E2E_ECHO", "1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("echo stdout pipe: %v", err)
	}
	out := &syncBuffer{}
	cmd.Stderr = out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start echo subprocess: %v", err)
	}
	exited := make(chan struct{})
	var exitErr error
	go func() { defer close(exited); exitErr = cmd.Wait() }()
	t.Cleanup(func() {
		select {
		case <-exited:
			return
		default:
		}
		_ = cmd.Process.Kill()
		<-exited
	})
	lineCh := make(chan string, 1)
	go func() {
		if sc := bufio.NewScanner(stdout); sc.Scan() {
			lineCh <- strings.TrimSpace(sc.Text())
		}
	}()
	var ready struct {
		Port int   `json:"port"`
		PID  int64 `json:"pid"`
	}
	select {
	case line := <-lineCh:
		if err := json.Unmarshal([]byte(line), &ready); err != nil || ready.Port <= 0 || ready.PID <= 0 {
			t.Fatalf("invalid echo ready line %q: err=%v stderr=%s", line, err, out.String())
		}
	case <-exited:
		t.Fatalf("echo subprocess exited early: %v\n%s", exitErr, out.String())
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for echo server;\n%s", out.String())
	}
	ticks, err := proctree.StartTicks(ready.PID)
	if err != nil || ticks <= 0 {
		t.Fatalf("proctree.StartTicks(%d): ticks=%d err=%v", ready.PID, ticks, err)
	}
	return &remoteNodeEchoProc{pid: ready.PID, startTicks: ticks, port: ready.Port}
}

func writeRemoteNodeServiceReceipt(t *testing.T, stateDir, serviceID string, pid, startTicks int64, port int) {
	t.Helper()
	dir := filepath.Join(stateDir, "services", serviceID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir service dir: %v", err)
	}
	logPath := filepath.Join(dir, "engine.log")
	if err := os.WriteFile(logPath, nil, 0o600); err != nil {
		t.Fatalf("create engine.log: %v", err)
	}
	ep := fmt.Sprintf("http://127.0.0.1:%d", port)
	writeJSONFile(t, filepath.Join(dir, "receipt.json"), map[string]any{
		"service_id": serviceID, "status": "running", "state": "running",
		"pid": pid, "start_ticks": startTicks, "port": port, "requested_port": 0,
		"log_path": logPath, "started_at": time.Now().UTC().Format(time.RFC3339),
		"finished_at": nil, "endpoint_url": ep, "endpoint": ep,
		"model": "remote-v2-model.gguf", "model_name": "RemoteTestModel",
		"engine": "llama-cpp", "engine_name": "llama.cpp", "engine_path": "llama-server",
		"family": "llama-cpp", "adapter": "llama_cpp", "context_size": 4096,
		"lan_access": false, "gpu_layers": nil, "threads": nil, "extra_args": []string{},
		"command": "llama-server", "ready_timeout": 180.0, "served_model": "remote-v2-echo",
		"memory_bytes": nil, "exit_code": nil, "crashed": false, "forced_termination_reason": nil,
	})
}

func pairRemoteNodeIntoStateDir(t *testing.T, svc *core.Service, hub remote.Hub, stateDir string) string {
	t.Helper()
	session, apiErr := svc.StartNodePairing(context.Background(), remote.PairingSessionOptions{})
	if apiErr != nil {
		t.Fatalf("StartNodePairing: %+v", apiErr)
	}
	conn, err := tls.Dial("tcp", hub.Addr(), &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("dial pairing TLS: %v", err)
	}
	defer func() { _ = conn.Close() }()
	hello, _ := json.Marshal(map[string]any{
		"code": session.Code, "hostname": "remote-v2-node", "os": runtime.GOOS,
		"arch": runtime.GOARCH, "platform": runtime.GOOS + "/" + runtime.GOARCH, "cli_version": "0.0.46",
	})
	if _, err := io.WriteString(conn, remote.HandshakePairPrefix+"\n"+string(hello)+"\n"); err != nil {
		t.Fatalf("write pairing hello: %v", err)
	}
	var reqID string
	waitUntil(t, 5*time.Second, 20*time.Millisecond, "pending pairing request", func() bool {
		if reqs := svc.PendingPairingRequests(); len(reqs) > 0 {
			reqID = reqs[0].RequestID
			return true
		}
		return false
	})
	if _, apiErr := svc.DecideNodePairing(remote.PairingDecision{
		RequestID: reqID, Option: remote.PairingApprove, DisplayName: "Remote Test Node",
	}); apiErr != nil {
		t.Fatalf("DecideNodePairing: %+v", apiErr)
	}
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	if err != nil {
		t.Fatalf("read pairing response: %v", err)
	}
	var resp struct {
		OK            bool   `json:"ok"`
		NodeID        string `json:"node_id"`
		CACertPEM     string `json:"ca_cert_pem"`
		ClientCertPEM string `json:"client_cert_pem"`
		ClientKeyPEM  string `json:"client_key_pem"`
	}
	if err := json.Unmarshal(line, &resp); err != nil || !resp.OK || resp.NodeID == "" {
		t.Fatalf("pairing failed: %s (err=%v)", string(line), err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir custom state dir: %v", err)
	}
	writeJSONFile(t, filepath.Join(stateDir, "agent_config.json"), map[string]any{
		"schema_version": 1, "node_id": resp.NodeID, "display_name": "Remote Test Node",
		"hub_addrs": []string{hub.Addr()}, "ca_sha256": hub.CASha256(),
		"ca_file": "ca.pem", "client_cert_file": "client.pem", "client_key_file": "client.key",
		"autostart_mode": "none", "allowed_tunnel_ports": []int{},
	})
	for name, content := range map[string]string{
		"ca.pem": resp.CACertPEM, "client.pem": resp.ClientCertPEM, "client.key": resp.ClientKeyPEM,
	} {
		if err := os.WriteFile(filepath.Join(stateDir, name), []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	return resp.NodeID
}

func terminateVerifiedPID(pid, ticks int64, grace time.Duration) bool {
	if same, err := (proctree.Ops{}).SameProcess(proctree.Identity{PID: pid, StartTicks: ticks}); err != nil || !same {
		return true
	}
	_ = proctree.SignalPID(pid, syscall.SIGTERM)
	for deadline := time.Now().Add(grace); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		if same, err := (proctree.Ops{}).SameProcess(proctree.Identity{PID: pid, StartTicks: ticks}); err != nil || !same {
			return true
		}
	}
	_ = proctree.SignalPID(pid, os.Kill)
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(25 * time.Millisecond) {
		if same, err := (proctree.Ops{}).SameProcess(proctree.Identity{PID: pid, StartTicks: ticks}); err != nil || !same {
			return true
		}
	}
	return false
}

func assertRemoteNodeEcho(t *testing.T, conn net.Conn, payload []byte) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()
	writeErr := make(chan error, 1)
	go func() { _, err := conn.Write(payload); writeErr <- err }()
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("read echoed payload %q: %v", string(payload), err)
	}
	if err := <-writeErr; err != nil {
		t.Fatalf("write echo payload %q: %v", string(payload), err)
	}
	if !bytes.Equal(buf, payload) {
		t.Fatalf("echo mismatch: got %q want %q", string(buf), string(payload))
	}
}

func verifyV2AdoptedPingAndServices(t *testing.T, peer remote.NodePeer, wantServiceID string, wantPID, wantTicks int64) {
	t.Helper()
	var ping struct {
		OK              bool                        `json:"ok"`
		ProtocolVersion int                         `json:"protocol_version"`
		AdoptedServices []remote.AdoptedServiceInfo `json:"adopted_services"`
	}
	if err := peer.Call(context.Background(), remote.MethodNodePing, map[string]any{}, &ping); err != nil {
		t.Fatalf("v2 node.ping failed: %v", err)
	}
	if !ping.OK || ping.ProtocolVersion != remote.ProtocolVersionV2 {
		t.Fatalf("unexpected v2 node.ping response: %+v", ping)
	}
	matched := false
	for _, s := range ping.AdoptedServices {
		if s.ServiceID == wantServiceID && s.PID == wantPID && s.StartTicks == wantTicks {
			matched = true
		}
	}
	if !matched {
		t.Fatalf("v2 node.ping missing %s (pid=%d ticks=%d): %+v", wantServiceID, wantPID, wantTicks, ping.AdoptedServices)
	}
	var listResp struct {
		Services []remotenode.ServiceRecord `json:"services"`
	}
	if err := peer.Call(context.Background(), remote.MethodServiceList, map[string]any{}, &listResp); err != nil {
		t.Fatalf("v2 service.list failed: %v", err)
	}
	for _, s := range listResp.Services {
		if s.ServiceID == wantServiceID && s.Status == "running" && s.PID == wantPID && s.StartTicks == wantTicks {
			return
		}
	}
	t.Fatalf("v2 service.list missing live %s (pid=%d ticks=%d): %+v", wantServiceID, wantPID, wantTicks, listResp.Services)
}
