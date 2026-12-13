package remotenode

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
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/remote"
)

const (
	echoHelperEnv  = "INFERYARD_REMOTENODE_ECHO_HELPER"
	sleepHelperEnv = "INFERYARD_REMOTENODE_SLEEP_HELPER"
)

func TestMain(m *testing.M) {
	if os.Getenv(echoHelperEnv) == "1" {
		runEchoHelperProcess()
		os.Exit(0)
	}
	if os.Getenv(sleepHelperEnv) == "1" {
		time.Sleep(30 * time.Second)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runEchoHelperProcess() {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		os.Exit(2)
	}
	defer func() { _ = ln.Close() }()
	port := ln.Addr().(*net.TCPAddr).Port
	_, _ = fmt.Fprintf(os.Stdout, "%d\n", port)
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

type standaloneEchoProc struct {
	cmd        *exec.Cmd
	pid        int64
	startTicks int64
	port       int
	exited     chan struct{}
	exitErr    error
}

func startStandaloneEchoProc(t *testing.T) *standaloneEchoProc {
	t.Helper()
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), echoHelperEnv+"=1")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start echo helper: %v", err)
	}
	proc := &standaloneEchoProc{cmd: cmd, exited: make(chan struct{})}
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
		_ = cmd.Process.Kill()
		<-proc.exited
	})

	lineCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		if sc.Scan() {
			lineCh <- strings.TrimSpace(sc.Text())
		}
	}()
	var port int
	select {
	case raw := <-lineCh:
		var parseErr error
		port, parseErr = strconv.Atoi(raw)
		if parseErr != nil || port <= 0 {
			t.Fatalf("invalid helper port %q: %v", raw, parseErr)
		}
	case <-proc.exited:
		t.Fatalf("echo helper exited early: %v", proc.exitErr)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for echo helper port")
	}

	pid := int64(cmd.Process.Pid)
	ticks, err := proctree.StartTicks(pid)
	if err != nil || ticks <= 0 {
		t.Fatalf("StartTicks(%d): ticks=%d err=%v", pid, ticks, err)
	}
	proc.pid = pid
	proc.startTicks = ticks
	proc.port = port
	return proc
}

func (p *standaloneEchoProc) isAlive() bool {
	same, err := (proctree.Ops{}).SameProcess(proctree.Identity{PID: p.pid, StartTicks: p.startTicks})
	return err == nil && same
}

func writePythonServiceReceipt(t *testing.T, stateDir, serviceID string, pid, startTicks int64, port int, status string) {
	t.Helper()
	dir := filepath.Join(stateDir, "services", serviceID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatalf("mkdir service dir: %v", err)
	}
	endpoint := fmt.Sprintf("http://127.0.0.1:%d", port)
	receipt := map[string]any{
		"service_id":                serviceID,
		"status":                    status,
		"state":                     status,
		"pid":                       pid,
		"start_ticks":               startTicks,
		"port":                      port,
		"requested_port":            0,
		"log_path":                  filepath.Join(dir, "engine.log"),
		"started_at":                time.Now().UTC().Format(time.RFC3339),
		"finished_at":               nil,
		"endpoint_url":              endpoint,
		"endpoint":                  endpoint,
		"model":                     "test-model.gguf",
		"model_name":                "TestModel",
		"engine":                    "llama.cpp",
		"engine_name":               "llama.cpp",
		"family":                    "llama.cpp",
		"served_model":              "test-model",
		"crashed":                   false,
		"forced_termination_reason": nil,
	}
	raw, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		t.Fatalf("marshal receipt: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "receipt.json"), append(raw, '\n'), 0o600); err != nil {
		t.Fatalf("write receipt: %v", err)
	}
}

type pairedHubHarness struct {
	hub      remote.Hub
	events   <-chan remote.HubEvent
	stateDir string
	nodeID   string
	caPEM    string
	certPEM  string
	keyPEM   string
	hubAddr  string
}

func startPairedHubHarness(t *testing.T) *pairedHubHarness {
	t.Helper()
	hub, err := remote.NewHub(remote.HubConfig{
		DataDir:        t.TempDir(),
		ListenAddr:     "127.0.0.1:0",
		TunnelPortMin:  18200,
		TunnelPortMax:  18299,
		CandidateHosts: []string{"127.0.0.1"},
	})
	if err != nil {
		t.Fatalf("NewHub: %v", err)
	}
	if err := hub.Start(context.Background()); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Close() })

	events, unsub := hub.SubscribeEvents()
	t.Cleanup(unsub)

	stateDir := t.TempDir()
	paired := pairNodeIntoStateDir(t, hub, events, stateDir)
	paired.events = events
	return paired
}

func pairNodeIntoStateDir(t *testing.T, hub remote.Hub, events <-chan remote.HubEvent, stateDir string) *pairedHubHarness {
	t.Helper()
	session, err := hub.StartPairingSession(context.Background(), remote.PairingSessionOptions{TTL: time.Minute})
	if err != nil {
		t.Fatalf("StartPairingSession: %v", err)
	}

	conn, err := tls.Dial("tcp", hub.Addr(), &tls.Config{
		MinVersion:         tls.VersionTLS13,
		InsecureSkipVerify: true,
	})
	if err != nil {
		t.Fatalf("dial pairing: %v", err)
	}
	defer func() { _ = conn.Close() }()

	hello, _ := json.Marshal(map[string]any{
		"code":        session.Code,
		"hostname":    "test-node",
		"os":          "darwin",
		"arch":        "arm64",
		"platform":    "darwin/arm64",
		"cli_version": "0.0.45",
	})
	if _, err := io.WriteString(conn, remote.HandshakePairPrefix+"\n"+string(hello)+"\n"); err != nil {
		t.Fatalf("write pair hello: %v", err)
	}

	reqEv := waitHubEvent(t, events, remote.HubEventPairingRequested)
	if reqEv.Pairing == nil {
		t.Fatal("pairing requested event missing payload")
	}
	if _, err := hub.DecidePairing(remote.PairingDecision{
		RequestID:   reqEv.Pairing.RequestID,
		Option:      remote.PairingApprove,
		DisplayName: "Test Node",
	}); err != nil {
		t.Fatalf("DecidePairing: %v", err)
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
	if err := json.Unmarshal(line, &resp); err != nil || !resp.OK {
		t.Fatalf("unexpected pairing response: %s (err=%v)", string(line), err)
	}

	writePythonNodeCredentials(t, stateDir, resp.NodeID, hub.Addr(), hub.CASha256(), resp.CACertPEM, resp.ClientCertPEM, resp.ClientKeyPEM, nil)
	return &pairedHubHarness{
		hub:      hub,
		stateDir: stateDir,
		nodeID:   resp.NodeID,
		caPEM:    resp.CACertPEM,
		certPEM:  resp.ClientCertPEM,
		keyPEM:   resp.ClientKeyPEM,
		hubAddr:  hub.Addr(),
	}
}

func writePythonNodeCredentials(
	t *testing.T, stateDir, nodeID, hubAddr, caSHA, caPEM, certPEM, keyPEM string, allowedPorts []int,
) {
	t.Helper()
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir stateDir: %v", err)
	}
	if allowedPorts == nil {
		allowedPorts = []int{}
	}
	cfg := map[string]any{
		"schema_version":       1,
		"node_id":              nodeID,
		"display_name":         "Test Node",
		"hub_addrs":            []string{hubAddr},
		"ca_sha256":            caSHA,
		"ca_file":              "ca.pem",
		"client_cert_file":     "client.pem",
		"client_key_file":      "client.key",
		"autostart_mode":       "none",
		"allowed_tunnel_ports": allowedPorts,
	}
	rawCfg, _ := json.MarshalIndent(cfg, "", "  ")
	for name, content := range map[string][]byte{
		"agent_config.json": append(rawCfg, '\n'),
		"ca.pem":            []byte(caPEM),
		"client.pem":        []byte(certPEM),
		"client.key":        []byte(keyPEM),
	} {
		if err := os.WriteFile(filepath.Join(stateDir, name), content, 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
}

func waitHubEvent(t *testing.T, events <-chan remote.HubEvent, want remote.HubEventType) remote.HubEvent {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case ev := <-events:
			if ev.Type == want {
				return ev
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for hub event %q", want)
		}
	}
}

func assertEchoRoundTrip(t *testing.T, conn net.Conn, payload []byte) {
	t.Helper()
	_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
	defer func() { _ = conn.SetDeadline(time.Time{}) }()
	errCh := make(chan error, 1)
	go func() {
		_, err := conn.Write(payload)
		errCh <- err
	}()
	buf := make([]byte, len(payload))
	if _, err := io.ReadFull(conn, buf); err != nil {
		t.Fatalf("read echo payload: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("write echo payload: %v", err)
	}
	if !bytes.Equal(buf, payload) {
		t.Fatalf("echo mismatch: got %q want %q", string(buf), string(payload))
	}
}
