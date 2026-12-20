package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/remote"
)

type linuxRealRun struct {
	t               *testing.T
	svc             *core.Service
	hub             remote.Hub
	workspace       string
	nodeID          string
	modelsRoot      string
	hasNvidiaGPU    bool
	gpu             remoteGPUProfile
	minHeavyVRAMMiB int64
	lowVRAMGPU      bool
	evidence        map[string]any
	dir             string
	failures        []string
}

func requireLinuxE2E(t *testing.T) {
	t.Helper()
	if strings.TrimSpace(os.Getenv("INFERYARD_LINUX_E2E")) != "1" {
		t.Skip("set INFERYARD_LINUX_E2E=1 to drive a real Linux node through the remote lifecycle")
	}
}

func TestRemoteNodeLinuxReal(t *testing.T) {
	requireLinuxE2E(t)
	if strings.TrimSpace(os.Getenv("INFERYARD_LINUX_E2E_FULL")) == "1" && strings.TrimSpace(os.Getenv("INFERYARD_LINUX_UPGRADE_TARGET")) == "" {
		t.Fatal("INFERYARD_LINUX_UPGRADE_TARGET is required when INFERYARD_LINUX_E2E_FULL=1")
	}
	port := strings.TrimSpace(os.Getenv("INFERYARD_LINUX_HUB_PORT"))
	if port == "" {
		port = "48870"
	}
	dir := strings.TrimSpace(os.Getenv("INFERYARD_LINUX_EVIDENCE_DIR"))
	if dir == "" {
		dir = t.TempDir()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	env := NewEnv(t, "")
	isolatedHome := filepath.Join(filepath.Dir(env.Settings), "home")
	if err := os.MkdirAll(isolatedHome, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", isolatedHome)
	if err := os.MkdirAll(env.Workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	writeJSONFile(t, env.Settings, map[string]string{
		"workspace_root": env.Workspace,
	})

	hubDir := filepath.Join(t.TempDir(), "hub")
	if root := strings.TrimSpace(os.Getenv("INFERYARD_E2E_ROOT")); root != "" {
		hubDir = filepath.Join(root, "hub")
	}
	hub, err := remote.NewHub(remote.HubConfig{
		DataDir: hubDir, ListenAddr: ":" + port, UDPJoinAddr: ":" + port, CLIVersion: core.Version,
	})
	if err != nil {
		t.Fatal(err)
	}
	env.Options.RemoteHub = hub
	svc := newTestService(t, env, 10*time.Second, false)
	effective := svc.Settings().Effective
	if effective.WorkspaceRoot == nil || filepath.Clean(*effective.WorkspaceRoot) != filepath.Clean(env.Workspace) {
		t.Fatalf("isolated workspace_root did not take effect: got %v want %q", effective.WorkspaceRoot, env.Workspace)
	}

	minHeavyVRAMMiB := parseMinHeavyVRAMMiB("INFERYARD_LINUX_MIN_HEAVY_VRAM_MIB", defaultMinHeavyVRAMMiB)
	run := &linuxRealRun{
		t: t, svc: svc, hub: hub, workspace: env.Workspace, dir: dir,
		minHeavyVRAMMiB: minHeavyVRAMMiB,
		evidence: map[string]any{
			"hub_version":        core.Version,
			"hub_workspace":      env.Workspace,
			"min_heavy_vram_mib": minHeavyVRAMMiB,
		},
		failures: []string{},
	}
	defer run.writeEvidence()
	run.pair(port)
	run.device()
	run.cancelEngineInstall()
	run.installEngines()
	run.lifecycle()
	if len(run.failures) > 0 {
		t.Fatalf("linux real lifecycle failures:\n%s", strings.Join(run.failures, "\n"))
	}
}

func (r *linuxRealRun) record(stage string, value any) {
	r.evidence[stage] = value
	raw, _ := json.Marshal(value)
	r.t.Logf("E2E_STAGE:%s:%s", stage, raw)
}

func (r *linuxRealRun) fail(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	r.failures = append(r.failures, msg)
	r.t.Log("E2E_FAIL: " + msg)
}

func (r *linuxRealRun) fatal(format string, args ...any) {
	r.fail(format, args...)
	r.t.FailNow()
}

func (r *linuxRealRun) writeEvidence() {
	r.evidence["failures"] = r.failures
	raw, err := json.MarshalIndent(r.evidence, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(r.dir, "evidence.json"), append(raw, '\n'), 0o600)
	}
	if err != nil {
		r.t.Errorf("write evidence: %v", err)
	}
}

func (r *linuxRealRun) pair(port string) {
	t := r.t
	timeout := parseEnvDuration("INFERYARD_LINUX_JOIN_TIMEOUT", 20*time.Minute)
	for _, node := range r.svc.Nodes() {
		if node.Record.NodeID != core.LocalNodeID && !node.Record.Revoked && node.Record.Platform == "linux/amd64" {
			cachedRoot := strings.TrimSpace(node.Record.ModelsRoot)
			if r.fullMode() && cachedRoot != "" && !r.isIsolatedPath(cachedRoot) {
				continue
			}
			r.nodeID = node.Record.NodeID
			r.waitOnline(time.Now().Add(timeout), timeout)
			return
		}
	}
	session, apiErr := r.svc.StartNodePairing(context.Background(), remote.PairingSessionOptions{TTL: 30 * time.Minute})
	if apiErr != nil {
		r.fatal("StartNodePairing: %+v", apiErr)
	}
	var hubs []string
	for _, cand := range session.Candidates {
		if ip := net.ParseIP(cand.Host); ip != nil && ip.To4() != nil && !ip.IsLoopback() && !isFakeIPv4(ip) {
			hubs = append(hubs, net.JoinHostPort(cand.Host, port))
		}
	}
	ready := map[string]any{"code": session.Code, "ca_sha256": session.CASha256, "hubs": hubs, "expires_at": session.ExpiresAt}
	raw, _ := json.MarshalIndent(ready, "", "  ")
	if err := os.WriteFile(filepath.Join(r.dir, "ready.json"), append(raw, '\n'), 0o600); err != nil {
		r.fatal("write ready.json: %v", err)
	}
	t.Logf("E2E_READY:%s", raw)

	deadline := time.Now().Add(timeout)
	var request remote.PairingRequest
	for request.RequestID == "" && time.Now().Before(deadline) {
		if pending := r.svc.PendingPairingRequests(); len(pending) > 0 {
			request = pending[0]
		}
		time.Sleep(200 * time.Millisecond)
	}
	if request.RequestID == "" {
		r.fatal("no pairing request within %s", timeout)
	}
	r.record("pairing_request", request)
	if request.Platform != "linux/amd64" {
		r.fatal("pairing request from %s (%s), want linux/amd64", request.Hostname, request.Platform)
	}
	creds, apiErr := r.svc.DecideNodePairing(remote.PairingDecision{
		RequestID: request.RequestID, Option: remote.PairingApprove, DisplayName: "Linux-Real-E2E",
	})
	if apiErr != nil {
		r.fatal("DecideNodePairing: %+v", apiErr)
	}
	r.nodeID = creds.NodeID
	r.waitOnline(deadline, timeout)
}

func (r *linuxRealRun) waitOnline(deadline time.Time, timeout time.Duration) {
	for time.Now().Before(deadline) {
		if snap, err := r.svc.Node(r.nodeID); err == nil && snap.Online {
			r.record("node_record", snap.Record)
			if snap.Record.Platform != "linux/amd64" {
				r.fatal("node platform %q, want linux/amd64", snap.Record.Platform)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			roots, apiErr := r.svc.GetNodeModelRoots(ctx, r.nodeID)
			cancel()
			r.record("model_roots", map[string]any{"roots": roots, "error": apiErr})
			r.modelsRoot = strings.TrimSpace(roots.PrimaryRoot)
			if r.fullMode() {
				if apiErr != nil {
					r.fatal("GetNodeModelRoots failed: %+v", apiErr)
				}
				if !r.isIsolatedPath(r.modelsRoot) {
					r.fatal("node %s live primary model root %q is outside isolated prefix %q", r.nodeID, r.modelsRoot, r.isolatedPrefix())
				}
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	r.fatal("node %s did not come online within %s", r.nodeID, timeout)
}

func (r *linuxRealRun) device() {
	ctx := context.Background()
	device, apiErr := r.svc.RefreshNodeDevice(ctx, r.nodeID)
	var snapshotRaw json.RawMessage
	if apiErr != nil {
		r.fail("RefreshNodeDevice: %+v", apiErr)
		if snap, err := r.svc.Node(r.nodeID); err == nil {
			snapshotRaw = snap.Record.CachedDeviceSnapshot
		}
	} else {
		snapshotRaw = device.Snapshot
		r.record("device_snapshot", json.RawMessage(device.Snapshot))
	}
	r.gpu = parseDeviceGPUProfile(snapshotRaw)
	r.hasNvidiaGPU = r.gpu.HasNvidiaGPU
	r.lowVRAMGPU = isLowVRAMGPU(r.gpu, r.minHeavyVRAMMiB)
	r.evidence["low_vram_gpu"] = r.lowVRAMGPU
	r.evidence["gpu_vram_mib"] = r.gpu.TotalVRAMMiB
	r.evidence["min_heavy_vram_mib"] = r.minHeavyVRAMMiB
	r.record("gpu_vram_gate", map[string]any{
		"has_nvidia_gpu":     r.gpu.HasNvidiaGPU,
		"nvidia_gpu_name":    r.gpu.NvidiaGPUName,
		"compute_capability": r.gpu.ComputeCapability,
		"total_vram_bytes":   r.gpu.TotalVRAMBytes,
		"gpu_vram_mib":       r.gpu.TotalVRAMMiB,
		"min_heavy_vram_mib": r.minHeavyVRAMMiB,
		"low_vram_gpu":       r.lowVRAMGPU,
	})
	r.recordAssets("assets_initial")
}

func (r *linuxRealRun) recordAssets(stage string) core.Registry {
	if _, apiErr := r.svc.RefreshNodeAssets(context.Background(), r.nodeID); apiErr != nil {
		r.fail("RefreshNodeAssets(%s): %+v", stage, apiErr)
	}
	snap, err := r.svc.Node(r.nodeID)
	if err != nil {
		r.fail("Node(%s): %v", stage, err)
		return core.Registry{}
	}
	reg := core.ProjectNodeRegistry(snap)
	r.record(stage, map[string]any{"engines": reg.Engines, "models": reg.Models})
	return reg
}
