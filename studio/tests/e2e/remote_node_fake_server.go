package e2e

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/remote"
)

var (
	loopbackAgentPortCounter atomic.Int32
	sharedInferyarddOnce     sync.Once
	sharedInferyarddDir      string
	sharedInferyarddPath     string
	sharedInferyarddErr      error
)

func inferyarddBinName() string {
	if runtime.GOOS == "windows" {
		return "inferyardd.exe"
	}
	return "inferyardd"
}

func sharedInferyarddBinary(t *testing.T) string {
	t.Helper()
	sharedInferyarddOnce.Do(func() {
		dir, err := os.MkdirTemp("", "inferyard-e2e-bin-*")
		if err != nil {
			sharedInferyarddErr = fmt.Errorf("mkdir temp inferyardd dir: %w", err)
			return
		}
		sharedInferyarddDir = dir
		binPath := filepath.Join(dir, inferyarddBinName())
		cmd := exec.Command("go", "build", "-o", binPath, "./cmd/inferyardd")
		cmd.Dir = filepath.Join(repoRoot(t), "studio")
		cmd.Env = withEnvOverride(os.Environ(), "CGO_ENABLED", "0")
		if out, err := cmd.CombinedOutput(); err != nil {
			sharedInferyarddErr = fmt.Errorf("go build inferyardd: %v\n%s", err, string(out))
			return
		}
		sharedInferyarddPath = binPath
	})
	if sharedInferyarddErr != nil {
		t.Fatal(sharedInferyarddErr)
	}
	return sharedInferyarddPath
}

func cleanupSharedInferyarddBinary() {
	if sharedInferyarddDir != "" {
		_ = os.RemoveAll(sharedInferyarddDir)
	}
}

func nextLoopbackAgentPortStart() int {
	return 52100 + (int(loopbackAgentPortCounter.Add(1)-1)%90)*100
}

type loopbackRemoteEnv struct {
	env          *Env
	svc          *core.Service
	hub          remote.Hub
	stateDir     string
	agentDir     string
	nodeID       string
	agentOut     *syncBuffer
	stopAgent    func()
	agentStopped bool
}

func setupLoopbackHub(t *testing.T, cliVersion string, extra ...func(*remote.HubConfig)) (*Env, *core.Service, remote.Hub, string, string) {
	t.Helper()
	env := NewEnv(t, "")
	root := evalPath(t.TempDir())
	hubDir, stateDir, agentHostDir := filepath.Join(root, "hub"), filepath.Join(root, "agent-state"), filepath.Join(root, "agent-host")
	if err := os.MkdirAll(agentHostDir, 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := remote.HubConfig{
		DataDir: hubDir, ListenAddr: "127.0.0.1:0", UDPJoinAddr: "127.0.0.1:0",
		CandidateHosts: []string{"127.0.0.1"}, CLIVersion: cliVersion,
	}
	for _, fn := range extra {
		fn(&cfg)
	}
	hub, err := remote.NewHub(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	env.Options.RemoteHub = hub
	return env, newTestService(t, env, 15*time.Second, false), hub, stateDir, agentHostDir
}

func startPairedLoopbackNode(t *testing.T, displayName string) *loopbackRemoteEnv {
	t.Helper()
	env, svc, hub, stateDir, agentHostDir := setupLoopbackHub(t, core.Version)
	updateSettings(t, svc, map[string]any{"workspace_root": env.Workspace})
	nodeID := pairLoopbackNode(t, svc, hub, stateDir, displayName)
	agentCmd, cancelAgent, agentOut := startLoopbackNodeAgent(t, stateDir, hub.Addr(), agentHostDir)
	re := &loopbackRemoteEnv{env: env, svc: svc, hub: hub, stateDir: stateDir, agentDir: agentHostDir, nodeID: nodeID, agentOut: agentOut}
	re.stopAgent = func() {
		if !re.agentStopped {
			re.agentStopped = true
			cancelAgent()
			_ = agentCmd.Wait()
		}
	}
	t.Cleanup(re.stopAgent)
	waitNodeOnline(t, svc, nodeID, agentOut)
	return re
}

func stageRemoteFakeModel(t *testing.T, stateDir, filename, displayName string, ctxLen uint32) string {
	t.Helper()
	modelPath := filepath.Join(stateDir, "workspace", "models", filename)
	if err := os.MkdirAll(filepath.Dir(modelPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(modelPath, fakeGGUFNamed(displayName, ctxLen), 0o600); err != nil {
		t.Fatal(err)
	}
	return modelPath
}

func stageRemoteFakeEngine(t *testing.T, stateDir, dirName, release, sourceURL string) (string, string) {
	t.Helper()
	testBin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(stateDir, "workspace", "engines", dirName)
	exe := filepath.Join(dir, llamaServerBinaryName())
	copyExecutableFile(t, testBin, exe)
	writeJSONFile(t, filepath.Join(dir, "engine-prepare.json"), map[string]any{
		"family": "llama-cpp", "engine_release": release, "engine": exe, "source_url": sourceURL,
	})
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
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if pending := pendingFn(); len(pending) > 0 {
			pairReq = pending[0]
			break
		}
	}
	if pairReq.RequestID == "" {
		t.Fatalf("pairing request timeout; join out=%s", string(joinOut))
	}
	nodeID, err := approveFn(pairReq.RequestID)
	if err != nil {
		t.Fatalf("approve pairing: %v", err)
	}
	if err := <-joinDone; err != nil {
		t.Fatalf("inferyardd %s failed: %v\n%s", strings.Join(joinArgs, " "), err, string(joinOut))
	}
	return nodeID
}

func pairLoopbackNode(t *testing.T, svc *core.Service, hub remote.Hub, stateDir, displayName string) string {
	t.Helper()
	session, apiErr := svc.StartNodePairing(context.Background(), remote.PairingSessionOptions{})
	if apiErr != nil {
		t.Fatalf("StartNodePairing: %+v", apiErr)
	}
	_, udpPort, err := net.SplitHostPort(hub.(interface{ UDPAddr() string }).UDPAddr())
	if err != nil {
		t.Fatal(err)
	}
	return runJoinAndApprove(
		t, sharedInferyarddBinary(t),
		[]string{"node", "join", session.FormattedCode, "--discover-port", udpPort, "--state-dir", stateDir, "--no-autostart"},
		svc.PendingPairingRequests,
		func(reqID string) (string, error) {
			creds, decErr := svc.DecideNodePairing(remote.PairingDecision{RequestID: reqID, Option: remote.PairingApprove, DisplayName: displayName})
			if decErr != nil {
				return "", fmt.Errorf("%+v", decErr)
			}
			return creds.NodeID, nil
		},
	)
}

func startLoopbackNodeAgent(t *testing.T, stateDir, hubAddr, agentHostDir string) (*exec.Cmd, context.CancelFunc, *syncBuffer) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, sharedInferyarddBinary(t), "node", "connect", "--state-dir", stateDir, "--hub", hubAddr)
	if runtime.GOOS != "windows" {
		cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
		cmd.WaitDelay = 3 * time.Second
	}
	cmd.Env = withEnvOverride(withEnvOverride(withEnvOverride(os.Environ(), "INFERYARD_HOST_LOCK_DIR", agentHostDir), "INFERYARD_E2E_NODE_FAKE", "1"), "INFERYARD_SERVICE_PORT_START", strconv.Itoa(nextLoopbackAgentPortStart()))
	out := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start inferyardd node connect: %v", err)
	}
	return cmd, cancel, out
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.Write(p) }
func (b *syncBuffer) String() string              { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

func waitNodeOnline(t *testing.T, svc *core.Service, nodeID string, agentOut *syncBuffer) {
	t.Helper()
	waitUntil(t, 15*time.Second, 50*time.Millisecond, "node "+nodeID+" online;\n"+agentOut.String(), func() bool {
		snap, err := svc.Node(nodeID)
		return err == nil && snap.Online
	})
}

func waitNodeOffline(t *testing.T, svc *core.Service, nodeID string) {
	t.Helper()
	waitUntil(t, 10*time.Second, 50*time.Millisecond, "node "+nodeID+" offline", func() bool {
		snap, err := svc.Node(nodeID)
		return err == nil && !snap.Online
	})
}

func waitRemoteDownloadDone(t *testing.T, svc *core.Service, nodeID, taskID string, agentOut *syncBuffer) {
	t.Helper()
	waitUntil(t, 20*time.Second, 50*time.Millisecond, "download "+taskID+"\nagent:\n"+agentOut.String(), func() bool {
		if snap, err := svc.Node(nodeID); err == nil {
			for _, dl := range snap.Downloads {
				if dl.TaskID == taskID {
					if dl.State == "done" {
						return true
					}
					if dl.State == "failed" || dl.State == "cancelled" {
						t.Fatalf("download %s ended in %s: %+v\nagent:\n%s", taskID, dl.State, dl.Error, agentOut.String())
					}
				}
			}
		}
		return false
	})
}

func waitRemoteServiceRunning(t *testing.T, svc *core.Service, nodeID, serviceID string, agentOut *syncBuffer) core.EngineState {
	t.Helper()
	var found core.EngineState
	waitUntil(t, 20*time.Second, 50*time.Millisecond, "remote service "+serviceID+" running\nagent:\n"+agentOut.String(), func() bool {
		if snap, err := svc.Node(nodeID); err == nil {
			for _, st := range snap.Services {
				if st.ServiceID == serviceID || serviceID == "" {
					if st.State == "running" {
						found = st
						return true
					}
					if st.State == "failed" {
						t.Fatalf("remote service %s failed: %+v\nagent:\n%s", serviceID, st.Error, agentOut.String())
					}
				}
			}
		}
		return false
	})
	return found
}

func waitRemoteJobDone(t *testing.T, svc *core.Service, nodeID, jobID string, agentOut *syncBuffer) {
	t.Helper()
	waitUntil(t, 45*time.Second, 100*time.Millisecond, "remote job "+jobID+"\nagent:\n"+agentOut.String(), func() bool {
		if snap, err := svc.Node(nodeID); err == nil {
			for _, job := range snap.Jobs {
				if job.Task.TaskId == jobID {
					if job.Task.State == "done" {
						return true
					}
					if job.Task.State == "failed" || job.Task.State == "cancelled" {
						t.Fatalf("remote job %s ended in %s: err=%+v exit=%+v\nagent:\n%s", jobID, job.Task.State, job.Task.Error, job.Task.Exit, agentOut.String())
					}
				}
			}
		}
		return false
	})
}

func waitAutoSyncedRemoteReport(t *testing.T, svc *core.Service, nodeID string, agentOut *syncBuffer) core.UnifiedReportSummary {
	t.Helper()
	var found core.UnifiedReportSummary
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
	return found
}
