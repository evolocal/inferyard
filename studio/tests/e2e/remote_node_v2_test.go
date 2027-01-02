package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
	"inferyard/studio/internal/remotenode"
)

var loopbackAgentPortCounter atomic.Int32

func sharedInferyarddBinary(t *testing.T) string {
	t.Helper()
	return sharedInferyardd.build(t, filepath.Join(repoRoot(t), "studio"), "./cmd/inferyardd", "inferyardd")
}

func buildRealInferyardd(t *testing.T, outDir, targetVersion string) string {
	t.Helper()
	binPath := filepath.Join(outDir, exeName("inferyardd"))
	cmd := exec.Command("go", "build", "-ldflags", "-X main.version="+targetVersion, "-o", binPath, "./cmd/inferyardd")
	cmd.Dir = filepath.Join(repoRoot(t), "studio")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build inferyardd failed: %v\n%s", err, string(out))
	}
	return binPath
}

type managedSubproc struct {
	cmd      *exec.Cmd
	cancel   context.CancelFunc
	exited   chan struct{}
	out      *syncBuffer
	stopOnce sync.Once
}

func (p *managedSubproc) stop() {
	p.stopOnce.Do(func() {
		select {
		case <-p.exited:
			return
		default:
			p.cancel()
			select {
			case <-p.exited:
			case <-time.After(5 * time.Second):
				_ = p.cmd.Process.Kill()
				<-p.exited
			}
		}
	})
}

func startManagedSubprocess(t *testing.T, env []string, sigterm bool, argv ...string) *managedSubproc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if len(env) > 0 {
		cmd.Env = env
	}
	if sigterm && runtime.GOOS != "windows" {
		cmd.Cancel, cmd.WaitDelay = func() error { return cmd.Process.Signal(syscall.SIGTERM) }, 3*time.Second
	}
	out := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start subprocess %v: %v", argv, err)
	}
	proc := &managedSubproc{cmd: cmd, cancel: cancel, exited: make(chan struct{}), out: out}
	go func() { defer close(proc.exited); _ = cmd.Wait() }()
	t.Cleanup(proc.stop)
	return proc
}

type loopbackRemoteEnv struct {
	env       *Env
	svc       *core.Service
	hub       remote.Hub
	stateDir  string
	nodeID    string
	agentOut  *syncBuffer
	stopAgent func()
}

func setupLoopbackHub(t *testing.T, cliVersion string) (*Env, *core.Service, remote.Hub, string, string) {
	t.Helper()
	env, root := NewEnv(t, ""), evalPath(t.TempDir())
	hubDir, stateDir, agentHostDir := filepath.Join(root, "hub"), filepath.Join(root, "agent-state"), filepath.Join(root, "agent-host")
	mustOK(t, os.MkdirAll(agentHostDir, 0o700), "mkdir agentHostDir")
	hub, err := remote.NewHub(remote.HubConfig{DataDir: hubDir, ListenAddr: "127.0.0.1:0", UDPJoinAddr: "127.0.0.1:0", CandidateHosts: []string{"127.0.0.1"}, CLIVersion: cliVersion})
	mustOK(t, err, "NewHub")
	mustOK(t, hub.Start(context.Background()), "hub.Start")
	env.Options.RemoteHub = hub
	return env, newTestService(t, env, 15*time.Second, false), hub, stateDir, agentHostDir
}

func startLoopbackNodeAgent(t *testing.T, stateDir, hubAddr, agentHostDir string) *managedSubproc {
	t.Helper()
	portStart := 52100 + (int(loopbackAgentPortCounter.Add(1)-1)%90)*100
	agentBinDir := filepath.Join(t.TempDir(), "agent-bin")
	stageFakeDimaBinary(t, agentBinDir)
	agentPath := agentBinDir + string(os.PathListSeparator) + os.Getenv("PATH")
	env := withEnv(os.Environ(), "PATH", agentPath, "INFERYARD_HOST_LOCK_DIR", agentHostDir, "INFERYARD_E2E_NODE_FAKE", "1", "INFERYARD_SERVICE_PORT_START", strconv.Itoa(portStart))
	return startManagedSubprocess(t, env, true, sharedInferyarddBinary(t), "node", "connect", "--state-dir", stateDir, "--hub", hubAddr)
}

func startPairedLoopbackNode(t *testing.T, displayName string) *loopbackRemoteEnv {
	t.Helper()
	env, svc, hub, stateDir, agentHostDir := setupLoopbackHub(t, core.Version)
	updateSettings(t, svc, map[string]any{"workspace_root": env.Workspace})
	nodeID := pairLoopbackNode(t, svc, hub, stateDir, displayName, nil)
	proc := startLoopbackNodeAgent(t, stateDir, hub.Addr(), agentHostDir)
	waitNodeOnline(t, svc, nodeID, proc.out)
	return &loopbackRemoteEnv{env: env, svc: svc, hub: hub, stateDir: stateDir, nodeID: nodeID, agentOut: proc.out, stopAgent: proc.stop}
}

func stageRemoteFakeModel(t *testing.T, stateDir, filename, displayName string, ctxLen uint32) string {
	t.Helper()
	p := filepath.Join(stateDir, "workspace", "models", filename)
	writeFile(t, p, fakeGGUFNamed(displayName, ctxLen), 0o600)
	return p
}

func stageRemoteFakeEngine(t *testing.T, stateDir, dirName, release, sourceURL string) (string, string) {
	t.Helper()
	testBin, err := os.Executable()
	mustOK(t, err, "os.Executable")
	dir := filepath.Join(stateDir, "workspace", "engines", dirName)
	exe := filepath.Join(dir, exeName("llama-server"))
	copyExecutableFile(t, testBin, exe)
	writeJSONFile(t, filepath.Join(dir, "engine-prepare.json"), map[string]any{"family": "llama-cpp", "engine_release": release, "engine": exe, "source_url": sourceURL})
	return dir, exe
}

func runJoinAndApprove(t *testing.T, binPath string, joinArgs []string, pendingFn func() []remote.PairingRequest, approveFn func(string) (string, error)) string {
	t.Helper()
	joinDone := make(chan error, 1)
	var joinOut []byte
	go func() {
		var err error
		joinOut, err = exec.Command(binPath, joinArgs...).CombinedOutput()
		joinDone <- err
	}()
	var pairReq remote.PairingRequest
	poll(15*time.Second, 50*time.Millisecond, func() bool {
		if pending := pendingFn(); len(pending) > 0 {
			pairReq = pending[0]
			return true
		}
		return false
	})
	require(t, pairReq.RequestID != "", "pairing request timeout; join out=%s", string(joinOut))
	nodeID, err := approveFn(pairReq.RequestID)
	mustOK(t, err, "approve pairing")
	if err := <-joinDone; err != nil {
		t.Fatalf("inferyardd %s failed: %v\n%s", strings.Join(joinArgs, " "), err, string(joinOut))
	}
	return nodeID
}

func pairLoopbackNode(t *testing.T, svc *core.Service, hub remote.Hub, stateDir, displayName string, onSession func(remote.PairingSession)) string {
	t.Helper()
	session, apiErr := svc.StartNodePairing(context.Background(), remote.PairingSessionOptions{})
	mustAPI(t, apiErr, "StartNodePairing")
	if onSession != nil {
		onSession(session)
	}
	udpProvider, ok := hub.(interface{ UDPAddr() string })
	require(t, ok && udpProvider.UDPAddr() != "", "expected active UDP discovery listener")
	_, udpPort, err := net.SplitHostPort(udpProvider.UDPAddr())
	mustOK(t, err, "split udp addr")
	return runJoinAndApprove(t, sharedInferyarddBinary(t), []string{"node", "join", session.FormattedCode, "--discover-port", udpPort, "--state-dir", stateDir, "--no-autostart"}, svc.PendingPairingRequests,
		func(reqID string) (string, error) {
			creds, decErr := svc.DecideNodePairing(remote.PairingDecision{RequestID: reqID, Option: remote.PairingApprove, DisplayName: displayName})
			if decErr != nil {
				return "", fmt.Errorf("%+v", decErr)
			}
			return creds.NodeID, nil
		})
}

func waitNode(t *testing.T, svc *core.Service, nodeID string, timeout, interval time.Duration, desc string, pred func(core.NodeSnapshot) bool) {
	t.Helper()
	waitUntil(t, timeout, interval, desc, func() bool { snap, err := svc.Node(nodeID); return err == nil && pred(snap) })
}
func waitNodeOnline(t *testing.T, svc *core.Service, nodeID string, agentOut *syncBuffer) {
	t.Helper()
	waitNode(t, svc, nodeID, 15*time.Second, 50*time.Millisecond, "node "+nodeID+" online;\n"+agentOut.String(), func(s core.NodeSnapshot) bool { return s.Online })
}
func waitNodeOffline(t *testing.T, svc *core.Service, nodeID string) {
	t.Helper()
	waitNode(t, svc, nodeID, 10*time.Second, 50*time.Millisecond, "node "+nodeID+" offline", func(s core.NodeSnapshot) bool { return !s.Online })
}
func waitNodeV2Version(t *testing.T, svc *core.Service, nodeID, wantVersion string) {
	t.Helper()
	waitNode(t, svc, nodeID, 10*time.Second, 25*time.Millisecond, "Control v2 "+wantVersion, func(s core.NodeSnapshot) bool {
		return s.Online && s.ProtocolVersion == remote.ProtocolVersionV2 && s.Record.CLIVersion == wantVersion
	})
}
func waitRemoteDownloadDone(t *testing.T, svc *core.Service, nodeID, taskID string, agentOut *syncBuffer) {
	t.Helper()
	waitNode(t, svc, nodeID, 20*time.Second, 50*time.Millisecond, "download "+taskID+"\nagent:\n"+agentOut.String(), func(s core.NodeSnapshot) bool {
		for _, dl := range s.Downloads {
			if dl.TaskID == taskID {
				require(t, dl.State != "failed" && dl.State != "cancelled", "download %s ended %s: %+v\nagent:\n%s", taskID, dl.State, dl.Error, agentOut.String())
				return dl.State == "done"
			}
		}
		return false
	})
}
func waitRemoteServiceRunning(t *testing.T, svc *core.Service, nodeID, serviceID string, agentOut *syncBuffer) (found core.EngineState) {
	t.Helper()
	waitNode(t, svc, nodeID, 20*time.Second, 50*time.Millisecond, "remote service "+serviceID+"\nagent:\n"+agentOut.String(), func(s core.NodeSnapshot) bool {
		for _, st := range s.Services {
			if st.ServiceID == serviceID || serviceID == "" {
				require(t, st.State != "failed", "remote service %s failed: %+v\nagent:\n%s", serviceID, st.Error, agentOut.String())
				if st.State == "running" {
					found = st
					return true
				}
			}
		}
		return false
	})
	return
}
func waitRemoteJobDone(t *testing.T, svc *core.Service, nodeID, jobID string, agentOut *syncBuffer) {
	t.Helper()
	waitNode(t, svc, nodeID, 45*time.Second, 100*time.Millisecond, "remote job "+jobID+"\nagent:\n"+agentOut.String(), func(s core.NodeSnapshot) bool {
		for _, job := range s.Jobs {
			if job.Task.TaskId == jobID {
				require(t, job.Task.State != "failed" && job.Task.State != "cancelled", "remote job %s ended %s: err=%+v exit=%+v\nagent:\n%s", jobID, job.Task.State, job.Task.Error, job.Task.Exit, agentOut.String())
				return job.Task.State == "done"
			}
		}
		return false
	})
}
func waitAutoSyncedRemoteReport(t *testing.T, svc *core.Service, nodeID string, agentOut *syncBuffer) (found core.UnifiedReportSummary) {
	t.Helper()
	waitUntil(t, 20*time.Second, 100*time.Millisecond, "auto-synced remote report\nagent:\n"+agentOut.String(), func() bool {
		if reports, err := svc.AllReports(); err == nil {
			for _, rep := range reports {
				if rep.IsRemote && rep.NodeID == nodeID {
					found = rep
					return true
				}
			}
		}
		return false
	})
	return
}

func serveRemoteNodeEchoServer() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(1)
	}
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() { <-sigCh; _ = ln.Close(); os.Exit(0) }()
	_, _ = fmt.Fprintln(os.Stdout, string(mustJSON(map[string]any{"port": ln.Addr().(*net.TCPAddr).Port, "pid": os.Getpid()})))
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func(c net.Conn) { defer func() { _ = c.Close() }(); _, _ = io.Copy(c, c) }(conn)
	}
}

type remoteNodeEchoProc struct {
	pid, startTicks int64
	port            int
}

func (p *remoteNodeEchoProc) isAlive() bool {
	same, err := (proctree.Ops{}).SameProcess(proctree.Identity{PID: p.pid, StartTicks: p.startTicks})
	return err == nil && same
}

func startRemoteNodeEchoServer(t *testing.T) *remoteNodeEchoProc {
	t.Helper()
	testBin, err := os.Executable()
	mustOK(t, err, "os.Executable")
	cmd := exec.Command(testBin)
	cmd.Env = withEnv(os.Environ(), "INFERYARD_E2E_ECHO", "1")
	stdout, err := cmd.StdoutPipe()
	mustOK(t, err, "echo stdout pipe")
	out := &syncBuffer{}
	cmd.Stderr = out
	mustOK(t, cmd.Start(), "start echo")
	exited := make(chan struct{})
	var exitErr error
	go func() { defer close(exited); exitErr = cmd.Wait() }()
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			_ = cmd.Process.Kill()
			<-exited
		}
	})
	lineCh := make(chan string, 1)
	go func() {
		if sc := bufio.NewScanner(stdout); sc.Scan() {
			lineCh <- strings.TrimSpace(sc.Text())
		}
	}()
	var ready struct {
		Port int
		PID  int64
	}
	select {
	case line := <-lineCh:
		require(t, json.Unmarshal([]byte(line), &ready) == nil && ready.Port > 0 && ready.PID > 0, "invalid echo ready line %q: %s", line, out.String())
	case <-exited:
		t.Fatalf("echo exited early: %v\n%s", exitErr, out.String())
	case <-time.After(10 * time.Second):
		t.Fatalf("echo ready timeout;\n%s", out.String())
	}
	ticks, err := proctree.StartTicks(ready.PID)
	require(t, err == nil && ticks > 0, "proctree.StartTicks(%d): %d %v", ready.PID, ticks, err)
	return &remoteNodeEchoProc{pid: ready.PID, startTicks: ticks, port: ready.Port}
}

func pairRemoteNodeIntoStateDir(t *testing.T, svc *core.Service, hub remote.Hub, stateDir string) string {
	t.Helper()
	session, apiErr := svc.StartNodePairing(context.Background(), remote.PairingSessionOptions{})
	mustAPI(t, apiErr, "StartNodePairing")
	conn, err := tls.Dial("tcp", hub.Addr(), &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true})
	mustOK(t, err, "dial pairing TLS")
	defer func() { _ = conn.Close() }()
	hello := mustJSON(map[string]any{"code": session.Code, "hostname": "remote-v2-node", "os": runtime.GOOS, "arch": runtime.GOARCH, "platform": runtime.GOOS + "/" + runtime.GOARCH, "cli_version": "0.0.46"})
	_, err = io.WriteString(conn, remote.HandshakePairPrefix+"\n"+string(hello)+"\n")
	mustOK(t, err, "write pairing hello")
	var reqID string
	waitUntil(t, 5*time.Second, 20*time.Millisecond, "pending pairing request", func() bool {
		if reqs := svc.PendingPairingRequests(); len(reqs) > 0 {
			reqID = reqs[0].RequestID
			return true
		}
		return false
	})
	_, apiErr = svc.DecideNodePairing(remote.PairingDecision{RequestID: reqID, Option: remote.PairingApprove, DisplayName: "Remote Test Node"})
	mustAPI(t, apiErr, "DecideNodePairing")
	line, err := bufio.NewReader(conn).ReadBytes('\n')
	mustOK(t, err, "read pairing response")
	var resp struct {
		OK            bool   `json:"ok"`
		NodeID        string `json:"node_id"`
		CACertPEM     string `json:"ca_cert_pem"`
		ClientCertPEM string `json:"client_cert_pem"`
		ClientKeyPEM  string `json:"client_key_pem"`
	}
	require(t, json.Unmarshal(line, &resp) == nil && resp.OK && resp.NodeID != "", "pairing failed: %s", string(line))
	writeJSONFile(t, filepath.Join(stateDir, "agent_config.json"), map[string]any{
		"schema_version": 1, "node_id": resp.NodeID, "display_name": "Remote Test Node", "hub_addrs": []string{hub.Addr()}, "ca_sha256": hub.CASha256(),
		"ca_file": "ca.pem", "client_cert_file": "client.pem", "client_key_file": "client.key", "autostart_mode": "none", "allowed_tunnel_ports": []int{},
	})
	for name, content := range map[string]string{"ca.pem": resp.CACertPEM, "client.pem": resp.ClientCertPEM, "client.key": resp.ClientKeyPEM} {
		writeFile(t, filepath.Join(stateDir, name), []byte(content), 0o600)
	}
	return resp.NodeID
}

func terminateVerifiedPID(pid, ticks int64, grace time.Duration) bool {
	gone := func() bool {
		same, err := (proctree.Ops{}).SameProcess(proctree.Identity{PID: pid, StartTicks: ticks})
		return err != nil || !same
	}
	if gone() {
		return true
	}
	for _, step := range []struct {
		sig  os.Signal
		wait time.Duration
	}{{syscall.SIGTERM, grace}, {os.Kill, 3 * time.Second}} {
		_ = proctree.SignalPID(pid, step.sig)
		if poll(step.wait, 25*time.Millisecond, gone) {
			return true
		}
	}
	return false
}

func openAndDialTunnel(t *testing.T, svc *core.Service, nodeID, serviceID string, remotePort int) (remote.TunnelInfo, net.Conn) {
	t.Helper()
	tun, apiErr := svc.OpenNodeTunnel(context.Background(), remote.OpenTunnelRequest{NodeID: nodeID, ServiceID: serviceID, RemotePort: remotePort})
	mustAPI(t, apiErr, "OpenNodeTunnel")
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", tun.LocalPort), 5*time.Second)
	mustOK(t, err, "dial tunnel port %d", tun.LocalPort)
	return tun, conn
}

func assertRemoteNodeEcho(t *testing.T, conn net.Conn, payload []byte) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()
	writeErr := make(chan error, 1)
	go func() { _, err := conn.Write(payload); writeErr <- err }()
	buf := make([]byte, len(payload))
	_, rErr := io.ReadFull(conn, buf)
	mustOK(t, rErr, "read echo %q", string(payload))
	mustOK(t, <-writeErr, "write echo %q", string(payload))
	require(t, bytes.Equal(buf, payload), "echo mismatch: got %q want %q", string(buf), string(payload))
}

func assertV2PeerAdopted(t *testing.T, hub remote.Hub, nodeID, wantVer, wantSvc string, wantPID, wantTicks int64) {
	t.Helper()
	peer, ok := hub.Peer(nodeID)
	v2Peer, isV2 := peer.(remote.ControlV2Peer)
	require(t, ok && peer.Connected() && isV2 && v2Peer.ProtocolVersion() == remote.ProtocolVersionV2 && (wantVer == "" || v2Peer.Info().CLIVersion == wantVer), "unexpected v2 peer: %T", peer)
	var ping struct {
		OK              bool                        `json:"ok"`
		ProtocolVersion int                         `json:"protocol_version"`
		AdoptedServices []remote.AdoptedServiceInfo `json:"adopted_services"`
	}
	mustOK(t, v2Peer.Call(context.Background(), remote.MethodNodePing, map[string]any{}, &ping), "v2 node.ping")
	require(t, ping.OK && ping.ProtocolVersion == remote.ProtocolVersionV2, "unexpected v2 ping: %+v", ping)
	matched := false
	for _, s := range ping.AdoptedServices {
		matched = matched || (s.ServiceID == wantSvc && s.PID == wantPID && s.StartTicks == wantTicks)
	}
	require(t, matched, "v2 ping missing %s (pid=%d ticks=%d): %+v", wantSvc, wantPID, wantTicks, ping.AdoptedServices)
	var listResp struct{ Services []remotenode.ServiceRecord }
	mustOK(t, v2Peer.Call(context.Background(), remote.MethodServiceList, map[string]any{}, &listResp), "v2 service.list")
	for _, s := range listResp.Services {
		if s.ServiceID == wantSvc && s.Status == "running" && s.PID == wantPID && s.StartTicks == wantTicks {
			return
		}
	}
	t.Fatalf("v2 service.list missing live %s (pid=%d ticks=%d): %+v", wantSvc, wantPID, wantTicks, listResp.Services)
}

func assertNonTimeoutErr(t *testing.T, desc string, err error) {
	t.Helper()
	var netErr net.Error
	require(t, err != nil && !(errors.As(err, &netErr) && netErr.Timeout()), "expected %s closed (non-timeout), got err=%v", desc, err)
}

type v2UpgradeHarness struct {
	svc                      *core.Service
	hub                      remote.Hub
	stateDir, builtBin, node string
	echo                     *remoteNodeEchoProc
}

func setupV2UpgradeHarness(t *testing.T, targetVersion string) *v2UpgradeHarness {
	t.Helper()
	prev := core.Version
	core.Version = targetVersion
	t.Cleanup(func() { core.Version = prev })
	_, svc, hub, _, _ := setupLoopbackHub(t, targetVersion)
	root := evalPath(t.TempDir())
	stateDir, binDir := filepath.Join(root, "node-state"), filepath.Join(root, "bin")
	mustOK(t, os.MkdirAll(binDir, 0o700), "mkdir binDir")
	builtBin, echo := buildRealInferyardd(t, binDir, targetVersion), startRemoteNodeEchoServer(t)
	nodeID := pairRemoteNodeIntoStateDir(t, svc, hub, stateDir)
	logPath, ep, ctxSize := filepath.Join(stateDir, "services", "svc-llama", "engine.log"), fmt.Sprintf("http://127.0.0.1:%d", echo.port), 4096
	writeFile(t, logPath, nil, 0o600)
	mustOK(t, remotenode.NewReceiptStore(remotenode.ReceiptStoreOptions{StateDir: stateDir}).UpsertService(remotenode.ServiceRecord{
		ServiceID: "svc-llama", Status: "running", State: "running", PID: echo.pid, StartTicks: echo.startTicks, Port: echo.port, LogPath: logPath,
		StartedAt: time.Now().UTC().Format(time.RFC3339), EndpointURL: ep, Endpoint: ep, Model: "remote-v2-model.gguf", ModelName: "RemoteTestModel",
		Engine: "llama-cpp", EngineName: "llama.cpp", EnginePath: "llama-server", Family: "llama-cpp", Adapter: "llama_cpp",
		ContextSize: &ctxSize, ExtraArgs: []string{}, Command: json.RawMessage(`"llama-server"`), ReadyTimeout: 180.0, ServedModel: "remote-v2-echo",
	}), "UpsertService")
	return &v2UpgradeHarness{svc: svc, hub: hub, stateDir: stateDir, builtBin: builtBin, echo: echo, node: nodeID}
}

func TestRemoteNodeV2UpgradeEndToEnd(t *testing.T) {
	const oldVersion, targetVersion = "0.0.50", "1.2.4"
	h := setupV2UpgradeHarness(t, targetVersion)
	binBytes, err := os.ReadFile(h.builtBin)
	mustOK(t, err, "read compiled inferyardd")
	binSum := sha256.Sum256(binBytes)
	assetName := exeName(fmt.Sprintf("inferyardd-v%s-%s-%s", targetVersion, runtime.GOOS, runtime.GOARCH))
	baseURL := fmt.Sprintf("https://github.com/evolocal/inferyard/releases/download/v%s", targetVersion)
	sumsURL, binURL, sumsBody := baseURL+"/SHA256SUMS", baseURL+"/"+assetName, []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(binSum[:]), assetName))

	fetchMap := map[string][]byte{sumsURL: sumsBody, binURL: binBytes}
	oldAgent, err := remotenode.NewAgent(remotenode.AgentOptions{
		StateDir: h.stateDir, CLIVersion: oldVersion, InitialBackoff: 20 * time.Millisecond, UpgradeSkipHostRefresh: true,
		UpgradeFetcher: func(_ context.Context, rawURL, _ string) ([]byte, error) {
			if body, ok := fetchMap[rawURL]; ok {
				return body, nil
			}
			return nil, fmt.Errorf("unexpected upgrade fetch URL: %s", rawURL)
		},
	})
	mustOK(t, err, "NewAgent(old)")
	oldCtx, cancelOld := context.WithCancel(context.Background())
	oldDone := make(chan error, 1)
	go func() { oldDone <- oldAgent.Run(oldCtx) }()
	t.Cleanup(func() {
		cancelOld()
		select {
		case <-oldDone:
		case <-time.After(5 * time.Second):
		}
		if pid, ticks := oldAgent.LastUpgradedProcess(); pid > 0 {
			if ticks <= 0 {
				ticks, _ = proctree.StartTicks(pid)
			}
			if ticks > 0 {
				terminateVerifiedPID(pid, ticks, 5*time.Second)
			}
		}
		_ = h.hub.RevokeNode(h.node)
	})
	waitNodeV2Version(t, h.svc, h.node, oldVersion)

	tun, preConn := openAndDialTunnel(t, h.svc, h.node, "svc-llama", h.echo.port)
	var preOnce atomic.Bool
	closePre := func() {
		if preOnce.CompareAndSwap(false, true) {
			_ = preConn.Close()
		}
	}
	t.Cleanup(closePre)
	assertRemoteNodeEcho(t, preConn, []byte("pre-v2-upgrade-stream"))

	record, apiErr := h.svc.UpgradeNode(context.Background(), h.node)
	require(t, apiErr == nil && record.CLIVersion == targetVersion, "UpgradeNode = (%+v, %+v)", record, apiErr)
	assertRemoteNodeEcho(t, preConn, []byte("during-v2-upgrade-drain-stream"))
	postConn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", tun.LocalPort), 5*time.Second)
	mustOK(t, err, "dial postConn")
	defer func() { _ = postConn.Close() }()
	assertRemoteNodeEcho(t, postConn, []byte("post-v2-upgrade-new-stream"))

	closePre()
	select {
	case runErr := <-oldDone:
		mustOK(t, runErr, "expected superseded old agent to exit nil")
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for superseded old agent to exit")
	}
	require(t, h.echo.isAlive(), "echo service did not stay alive")
	assertRemoteNodeEcho(t, postConn, []byte("post-old-exit-new-inferyardd-stream"))
	assertV2PeerAdopted(t, h.hub, h.node, targetVersion, "svc-llama", h.echo.pid, h.echo.startTicks)
	newPID, newTicks := oldAgent.LastUpgradedProcess()
	same, err := (proctree.Ops{}).SameProcess(proctree.Identity{PID: newPID, StartTicks: newTicks})
	require(t, newPID > 0 && newTicks > 0 && err == nil && same, "upgraded inferyardd not alive: pid=%d ticks=%d same=%v err=%v", newPID, newTicks, same, err)
	info, err := os.Lstat(filepath.Join(h.stateDir, "runtime", targetVersion, exeName("inferyardd")))
	require(t, err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular(), "expected regular staged binary")
}

func startReleased0046V2Peer(t *testing.T, stateDir, hubAddr string) (done chan struct{}, superseded *atomic.Bool) {
	t.Helper()
	creds, err := remotenode.LoadCredentials(stateDir)
	mustOK(t, err, "LoadCredentials")
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelDial()
	conn, err := remote.DialControlV2(dialCtx, hubAddr, creds.TLSConfig)
	mustOK(t, err, "DialControlV2(v0.0.46)")
	helloBytes := mustJSON(remote.ControlV2Hello{
		NodePeerInfo:    remote.NodePeerInfo{NodeID: creds.Config.NodeID, Hostname: "released-v0046-node", OS: runtime.GOOS, Arch: runtime.GOARCH, Platform: runtime.GOOS + "/" + runtime.GOARCH, CLIVersion: "0.0.46", Transport: "mtls"},
		ProtocolVersion: remote.ProtocolVersionV2,
	})
	if err := remote.WriteControlV2Frame(conn, remote.ControlV2Frame{Type: remote.ControlV2FrameHello, Data: helloBytes}); err != nil {
		_ = conn.Close()
		t.Fatalf("write v0.0.46 hello: %v", err)
	}
	done, superseded = make(chan struct{}), &atomic.Bool{}
	go func() {
		defer close(done)
		defer func() { _ = conn.Close() }()
		for reader := bufio.NewReader(conn); ; {
			frame, readErr := remote.ReadControlV2Frame(reader)
			if readErr != nil {
				return
			}
			switch frame.Type {
			case remote.ControlV2FramePing:
				_ = remote.WriteControlV2Frame(conn, remote.ControlV2Frame{Type: remote.ControlV2FramePong, RequestID: frame.RequestID, Data: frame.Data})
			case remote.ControlV2FrameEvent:
				if frame.Event == remote.EventPeerSuperseded {
					superseded.Store(true)
					return
				}
			case remote.ControlV2FrameRPCReq:
				resp := remote.ControlV2Frame{Type: remote.ControlV2FrameRPCResp, RequestID: frame.RequestID, TerminalState: remote.RPCStateCompleted, Result: json.RawMessage(`{}`)}
				if frame.Method == remote.MethodNodeCLIUpgrade {
					resp.TerminalState, resp.Result, resp.Error = remote.RPCStateFailed, nil, &remote.RPCError{Code: "method_not_found", Message: "unsupported RPC method: node.cli_upgrade"}
				} else if frame.Method == remote.MethodNodePing {
					resp.Result = mustJSON(map[string]any{"ok": true, "node_id": creds.Config.NodeID, "cli_version": "0.0.46", "protocol_version": remote.ProtocolVersionV2})
				}
				_ = remote.WriteControlV2Frame(conn, resp)
			}
		}
	}()
	t.Cleanup(func() {
		_ = conn.Close()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
		}
	})
	return done, superseded
}

func TestRemoteNodeV2Released0046ManualTransition(t *testing.T) {
	const oldVersion, targetVersion = "0.0.46", "1.2.4"
	h := setupV2UpgradeHarness(t, targetVersion)
	t.Cleanup(func() { _ = h.hub.RevokeNode(h.node) })

	oldDone, superseded := startReleased0046V2Peer(t, h.stateDir, h.hub.Addr())
	waitNodeV2Version(t, h.svc, h.node, oldVersion)

	_, apiErr := h.svc.UpgradeNode(context.Background(), h.node)
	wantManual := core.NodeManualInstallOnlyCommandForOS(targetVersion, runtime.GOOS)
	require(t, apiErr != nil && apiErr.Code == "cli_upgrade_unsupported" && apiErr.Details["manual_command"] == wantManual &&
		apiErr.Details["state_dir_unknown"] == true && apiErr.Details["reason"] == "legacy_agent", "UpgradeNode(v0.0.46) = %+v", apiErr)

	newProc := startManagedSubprocess(t, nil, false, h.builtBin, "node", "connect", "--state-dir", h.stateDir)
	select {
	case <-oldDone:
		require(t, superseded.Load(), "expected v0.0.46 peer superseded")
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for v0.0.46 peer superseded;\nnew inferyardd:\n%s", newProc.out.String())
	}
	waitNodeV2Version(t, h.svc, h.node, targetVersion)
	require(t, h.echo.isAlive(), "echo service did not survive")
	assertV2PeerAdopted(t, h.hub, h.node, targetVersion, "svc-llama", h.echo.pid, h.echo.startTicks)
	_, conn := openAndDialTunnel(t, h.svc, h.node, "svc-llama", h.echo.port)
	defer func() { _ = conn.Close() }()
	assertRemoteNodeEcho(t, conn, []byte("post-v0046-manual-transition"))
}

func TestRemoteNodeV2RevokeDisconnectsAgentAndKeepsServiceAlive(t *testing.T) {
	h := setupV2UpgradeHarness(t, "1.2.4")
	agentProc := startManagedSubprocess(t, nil, false, h.builtBin, "node", "connect", "--state-dir", h.stateDir)
	waitNodeOnline(t, h.svc, h.node, agentProc.out)
	assertV2PeerAdopted(t, h.hub, h.node, "", "svc-llama", h.echo.pid, h.echo.startTicks)

	tun, revokeConn := openAndDialTunnel(t, h.svc, h.node, "svc-llama", h.echo.port)
	defer func() { _ = revokeConn.Close() }()
	assertRemoteNodeEcho(t, revokeConn, []byte("before-revoke-via-real-v2"))

	mustAPI(t, h.svc.RemoveNodeWithOptions(h.node, core.NodeRemoveOptions{}), "RemoveNodeWithOptions")
	waitUntil(t, 5*time.Second, 25*time.Millisecond, "revoked v2 peer disconnected", func() bool { _, online := h.hub.Peer(h.node); return !online })
	for _, info := range h.hub.Tunnels() {
		require(t, info.NodeID != h.node, "active tunnel remained after revoke: %+v", info)
	}
	_ = revokeConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, readErr := revokeConn.Read(make([]byte, 16))
	require(t, n == 0, "expected 0 bytes from revoked conn, got %d", n)
	assertNonTimeoutErr(t, "revokeConn", readErr)
	if dialConn, dialErr := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", tun.LocalPort), 500*time.Millisecond); dialErr == nil {
		_ = dialConn.Close()
		t.Fatalf("expected tunnel port %d closed after RevokeNode", tun.LocalPort)
	}

	creds, err := remotenode.LoadCredentials(h.stateDir)
	mustOK(t, err, "LoadCredentials")
	dialCtx, cancelDial := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancelDial()
	if conn, dialErr := remote.DialControlV2(dialCtx, h.hub.Addr(), creds.TLSConfig); dialErr == nil {
		defer func() { _ = conn.Close() }()
		_ = remote.WriteControlV2Frame(conn, remote.ControlV2Frame{Type: remote.ControlV2FrameHello, Data: mustJSON(remote.ControlV2Hello{NodePeerInfo: remote.NodePeerInfo{NodeID: h.node}, ProtocolVersion: remote.ProtocolVersionV2})})
		_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
		_, rErr := remote.ReadControlV2Frame(conn)
		assertNonTimeoutErr(t, "revoked v2 reconnect", rErr)
	}
	_, online := h.hub.Peer(h.node)
	require(t, !online && h.echo.isAlive(), "revoked peer re-registered=%t or echo died=%t", online, !h.echo.isAlive())
}

func TestRemoteNodeGoHubPythonAgentLoopback(t *testing.T) {
	allowParallel(t)
	_, svc, hub, stateDir, agentHostDir := setupLoopbackHub(t, "0.0.24")
	nodeID := pairLoopbackNode(t, svc, hub, stateDir, "Loopback-Py-Node", func(s remote.PairingSession) { verifyJoinScripts(t, hub.HTTPJoinAddr(), s.Code) })

	sseServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		for _, chunk := range []string{"data: hello\n\n", "data: world\n\n"} {
			_, _ = io.WriteString(w, chunk)
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	defer sseServer.Close()
	parsedSSE, _ := url.Parse(sseServer.URL)
	ssePort, _ := strconv.Atoi(parsedSSE.Port())
	cfgPath := filepath.Join(stateDir, "agent_config.json")
	rawCfg, err := os.ReadFile(cfgPath)
	mustOK(t, err, "read agent_config.json")
	var cfg map[string]any
	mustOK(t, json.Unmarshal(rawCfg, &cfg), "parse agent_config.json")
	cfg["allowed_tunnel_ports"] = []int{ssePort}
	writeJSONFile(t, cfgPath, cfg)

	agentProc := startLoopbackNodeAgent(t, stateDir, hub.Addr(), agentHostDir)
	waitNodeOnline(t, svc, nodeID, agentProc.out)
	snap, _ := svc.Node(nodeID)
	require(t, snap.ProtocolVersion == remote.ProtocolVersionV2 && strings.Contains(snap.Record.Platform, "/"), "unexpected loopback node: %+v", snap.Record)
	devResp, apiErr := svc.RefreshNodeDevice(context.Background(), nodeID)
	require(t, apiErr == nil && len(devResp.Snapshot) > 0, "RefreshNodeDevice failed: resp=%+v err=%#v\nagent:\n%s", devResp, apiErr, agentProc.out.String())
	tunnel, apiErr := svc.OpenNodeTunnel(context.Background(), remote.OpenTunnelRequest{NodeID: nodeID, ServiceID: "sse-test-svc", RemotePort: ssePort})
	mustAPI(t, apiErr, "OpenNodeTunnel")
	tunnelResp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/v1/chat/completions", tunnel.LocalPort))
	mustOK(t, err, "GET via tunnel")
	defer tunnelResp.Body.Close()
	var lines []string
	for sc := bufio.NewScanner(tunnelResp.Body); sc.Scan(); {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			lines = append(lines, line)
		}
	}
	require(t, strings.Join(lines, "|") == "data: hello|data: world", "unexpected tunneled SSE: %q", strings.Join(lines, "|"))

	fbHub, err := remote.NewHub(remote.HubConfig{DataDir: filepath.Join(t.TempDir(), "hub-no-udp"), ListenAddr: "127.0.0.1:0", UDPJoinAddr: "127.0.0.1:99999", CandidateHosts: []string{"127.0.0.1"}, CLIVersion: "0.0.24"})
	mustOK(t, err, "NewHub fallback")
	mustOK(t, fbHub.Start(context.Background()), "fbHub.Start")
	defer func() { _ = fbHub.Close() }()
	fbSession, err := fbHub.StartPairingSession(context.Background(), remote.PairingSessionOptions{})
	mustOK(t, err, "fbHub.StartPairingSession")
	require(t, strings.Contains(fbSession.CLICommand, "--hub "+fbHub.Addr()), "expected --hub %s in %q", fbHub.Addr(), fbSession.CLICommand)
	runJoinAndApprove(t, sharedInferyarddBinary(t), []string{"node", "join", fbSession.FormattedCode, "--hub", fbHub.Addr(), "--state-dir", filepath.Join(t.TempDir(), "fb-agent-state"), "--no-autostart"}, fbHub.PendingPairingRequests,
		func(reqID string) (string, error) {
			creds, decErr := fbHub.DecidePairing(remote.PairingDecision{RequestID: reqID, Option: remote.PairingApprove, DisplayName: "Fallback-Node"})
			return creds.NodeID, decErr
		})
}

func verifyJoinScripts(t *testing.T, httpJoinAddr, code string) {
	t.Helper()
	joinURL := fmt.Sprintf("http://%s/%s", httpJoinAddr, code)
	status, unixScript := httpGetBody(t, joinURL)
	require(t, status == http.StatusOK && strings.Contains(string(unixScript), code), "unexpected unix join script: status=%d", status)
	psReq, _ := http.NewRequest(http.MethodGet, joinURL, nil)
	psReq.Header.Set("User-Agent", "WindowsPowerShell/5.1")
	winResp, err := http.DefaultClient.Do(psReq)
	require(t, err == nil && winResp.StatusCode == http.StatusOK, "GET /%s (PowerShell UA) failed: %v", code, err)
	winScript, err := io.ReadAll(winResp.Body)
	_ = winResp.Body.Close()
	require(t, err == nil && strings.Contains(string(winScript), code), "unexpected windows join script: %v", err)
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = strings.NewReader(string(unixScript))
	if runtime.GOOS == "windows" {
		cmd = exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "[void][scriptblock]::Create([Console]::In.ReadToEnd())")
		cmd.Stdin = strings.NewReader(string(winScript))
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("join script syntax check failed: %v\n%s", err, string(out))
	}
}

func TestRemoteNodeUnifiedUXLifecycle(t *testing.T) {
	allowParallel(t)
	ctx := context.Background()
	re := startPairedLoopbackNode(t, "Unified-UX-Node")
	svc, nodeID, agentOut := re.svc, re.nodeID, re.agentOut

	stageRemoteFakeModel(t, re.stateDir, "Fake-Qwen3.gguf", DisplayName, 131072)
	oldDir, oldExe := stageRemoteFakeEngine(t, re.stateDir, "llama-cpp-b8500", "b8500", "https://github.com/ggml-org/llama.cpp/releases/download/b8500/llama.tar.gz")
	newURL := "https://github.com/ggml-org/llama.cpp/releases/download/b9000/llama.tar.gz"
	_, newExe := stageRemoteFakeEngine(t, re.stateDir, "llama-cpp-b9000", "b9000", newURL)

	_, apiErr := svc.RefreshNodeAssets(ctx, nodeID)
	mustAPI(t, apiErr, "RefreshNodeAssets\nagent:\n%s", agentOut.String())
	snap, _ := svc.Node(nodeID)
	reg := core.ProjectNodeRegistry(snap)
	require(t, len(reg.Models) == 1 && reg.Models[0].Name == DisplayName, "unexpected projected models: %+v", reg.Models)

	dlTask, apiErr := svc.StartNodeDownload(ctx, nodeID, core.NodeDownloadStartRequest{
		Kind: "engine", Title: "llama-cpp b9000", Source: "github", SourceURL: newURL,
		Family: "llama-cpp", ReleaseID: "b9000", OutName: "llama-cpp-b9000", Upgrade: true, ReplacePath: oldExe,
	})
	mustAPI(t, apiErr, "StartNodeDownload upgrade\nagent:\n%s", agentOut.String())
	waitRemoteDownloadDone(t, svc, nodeID, dlTask.TaskID, agentOut)
	_, statErr := os.Stat(oldDir)
	require(t, os.IsNotExist(statErr), "expected replaced engine dir %s cleaned up", oldDir)
	waitNode(t, svc, nodeID, 10*time.Second, 50*time.Millisecond, "post-upgrade assets refresh (llama-cpp · b9000)\nagent:\n"+agentOut.String(), func(s core.NodeSnapshot) bool {
		proj := core.ProjectNodeRegistry(s)
		return len(proj.Engines) == 1 && proj.Engines[0].Name == "llama-cpp · b9000"
	})
	snap, _ = svc.Node(nodeID)
	reg = core.ProjectNodeRegistry(snap)
	require(t, len(reg.Engines) == 1 && reg.Engines[0].Name == "llama-cpp · b9000", "expected llama-cpp · b9000: %+v", reg.Engines)

	startedSvc, apiErr := svc.StartTargetService(ctx, nodeID, core.StandaloneStartRequest{Model: DisplayName, Engine: "llama-cpp · b9000", ContextSize: 8192, Port: freePortInt(t)})
	mustAPI(t, apiErr, "StartTargetService\nagent:\n%s", agentOut.String())
	runningSvc := waitRemoteServiceRunning(t, svc, nodeID, startedSvc.ServiceID, agentOut)
	require(t, runningSvc.Port > 0 && runningSvc.ServedModel != "", "expected port/served_model: %+v", runningSvc)
	_, guardErr := svc.StartNodeDownload(ctx, nodeID, core.NodeDownloadStartRequest{
		Kind: "engine", Title: "llama-cpp b9100", Source: "github", SourceURL: "https://github.com/ggml-org/llama.cpp/releases/download/b9100/llama.tar.gz",
		Family: "llama-cpp", ReleaseID: "b9100", OutName: "llama-cpp-b9100", Upgrade: true, ReplacePath: newExe,
	})
	require(t, guardErr != nil, "expected engine upgrade while service running to fail with service_active")
	_, apiErr = svc.TargetServiceLogs(ctx, nodeID, runningSvc.ServiceID, 100)
	mustAPI(t, apiErr, "TargetServiceLogs")
	mustAPI(t, svc.StopTargetServiceAndWait(ctx, nodeID, runningSvc.ServiceID), "StopTargetServiceAndWait")
	snapAfter, _ := svc.Node(nodeID)
	for _, st := range snapAfter.Services {
		require(t, st.State != "starting" && st.State != "running" && st.State != "stopping", "expected no active services: %+v", snapAfter.Services)
	}

	candTask, apiErr := svc.StartNodeCandidateBenchmark(ctx, nodeID, core.RemoteCandidateBenchmarkRequest{ModelName: DisplayName, EngineName: "llama-cpp · b9000", Bundles: []string{"zh-svg-pelican"}})
	mustAPI(t, apiErr, "StartNodeCandidateBenchmark\nagent:\n%s", agentOut.String())
	waitRemoteJobDone(t, svc, nodeID, candTask.TaskId, agentOut)
	detail, dErr := svc.NodeRunDetail(nodeID, candTask.TaskId)
	require(t, dErr == nil && detail.Task.State == "done", "NodeRunDetail: %+v err=%+v", detail, dErr)
	syncedReport := waitAutoSyncedRemoteReport(t, svc, nodeID, agentOut)
	require(t, syncedReport.IsRemote && syncedReport.VerifiedFromRaw, "expected VerifiedFromRaw remote report: %+v", syncedReport)
	doc, rErr := svc.RemoteReportIndex(nodeID, syncedReport.ReportId)
	require(t, rErr == nil && doc != nil && len(doc.Runs) == 1, "RemoteReportIndex: %+v err=%+v", doc, rErr)

	remDrivers, dErr := svc.DetectNodeAgentDrivers(ctx, nodeID)
	mustAPI(t, dErr, "DetectNodeAgentDrivers\nagent:\n%s", agentOut.String())
	hasDima := false
	for _, d := range remDrivers {
		if d.ID == "dima" && d.Available {
			hasDima = true
			break
		}
	}
	require(t, hasDima, "expected remote dima driver available: %+v", remDrivers)

	abTask, apiErr := svc.StartNodeAgentBench(ctx, nodeID, core.StartAgentBenchRequest{Model: DisplayName, Engine: "llama-cpp · b9000", AgentID: "dima", Context: inferyard.AgentInteractionTier128K})
	mustAPI(t, apiErr, "StartNodeAgentBench\nagent:\n%s", agentOut.String())
	waitRemoteJobDone(t, svc, nodeID, abTask.TaskId, agentOut)
	abRes, abErr := svc.ReadNodeAgentBench(ctx, nodeID, abTask.TaskId)
	require(t, abErr == nil && abRes.ReadState == agentbench.ReadStateReadable && abRes.Metrics != nil && abRes.Metrics.PrimaryTurns >= 1, "ReadNodeAgentBench online: %+v err=%+v", abRes, abErr)

	re.stopAgent()
	waitNodeOffline(t, svc, nodeID)
	offlineAB, abErr := svc.ReadNodeAgentBench(ctx, nodeID, abTask.TaskId)
	require(t, abErr == nil && offlineAB.ReadState == agentbench.ReadStateReadable && offlineAB.Metrics != nil && offlineAB.Metrics.PrimaryTurns >= 1, "ReadNodeAgentBench offline: %+v err=%+v", offlineAB, abErr)
	offlineDoc, rErr := svc.RemoteReportIndex(nodeID, syncedReport.ReportId)
	require(t, rErr == nil && offlineDoc != nil, "RemoteReportIndex offline: %+v err=%+v", offlineDoc, rErr)
}
