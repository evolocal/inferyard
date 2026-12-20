package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/remote"
)

type remotePlatformConfig struct {
	name, platform, displayName                                      string
	enableEnv, fullEnv, upgradeTargetEnv, upgradeMissEnv, hubPortEnv string
	defaultHubPort, evidenceDirEnv, joinTimeoutEnv, engineTimeoutEnv string
	minVRAMEnv, isolatedPfxEnv, defaultIsoPfx                        string
	isWindows                                                        bool
}

var (
	linuxPlatformConfig = remotePlatformConfig{
		name: "linux", platform: "linux/amd64", displayName: "Linux-Real-E2E",
		enableEnv: "INFERYARD_LINUX_E2E", fullEnv: "INFERYARD_LINUX_E2E_FULL",
		upgradeTargetEnv: "INFERYARD_LINUX_UPGRADE_TARGET", upgradeMissEnv: "INFERYARD_LINUX_UPGRADE_MISSING",
		hubPortEnv: "INFERYARD_LINUX_HUB_PORT", defaultHubPort: "48870",
		evidenceDirEnv: "INFERYARD_LINUX_EVIDENCE_DIR", joinTimeoutEnv: "INFERYARD_LINUX_JOIN_TIMEOUT",
		engineTimeoutEnv: "INFERYARD_LINUX_ENGINE_TIMEOUT", minVRAMEnv: "INFERYARD_LINUX_MIN_HEAVY_VRAM_MIB",
		isolatedPfxEnv: "INFERYARD_LINUX_ISOLATED_PREFIX", defaultIsoPfx: "/tmp/inferyard-e2e/",
	}
	windowsPlatformConfig = remotePlatformConfig{
		name: "windows", platform: "windows/amd64", displayName: "Windows-Real-E2E",
		enableEnv: "INFERYARD_WINDOWS_E2E", fullEnv: "INFERYARD_WINDOWS_E2E_FULL",
		upgradeTargetEnv: "INFERYARD_WINDOWS_UPGRADE_TARGET", upgradeMissEnv: "INFERYARD_WINDOWS_UPGRADE_MISSING",
		hubPortEnv: "INFERYARD_WINDOWS_HUB_PORT", defaultHubPort: "48871",
		evidenceDirEnv: "INFERYARD_WINDOWS_EVIDENCE_DIR", joinTimeoutEnv: "INFERYARD_WINDOWS_JOIN_TIMEOUT",
		engineTimeoutEnv: "INFERYARD_WINDOWS_ENGINE_TIMEOUT", minVRAMEnv: "INFERYARD_WINDOWS_MIN_HEAVY_VRAM_MIB",
		isolatedPfxEnv: "INFERYARD_WINDOWS_ISOLATED_PREFIX", defaultIsoPfx: defaultWindowsIsolatedPrefix,
		isWindows: true,
	}
)

type remoteRealRun struct {
	t               *testing.T
	cfg             remotePlatformConfig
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

func TestRemoteNodeLinuxReal(t *testing.T)   { runRemoteNodeReal(t, linuxPlatformConfig) }
func TestRemoteNodeWindowsReal(t *testing.T) { runRemoteNodeReal(t, windowsPlatformConfig) }

func runRemoteNodeReal(t *testing.T, cfg remotePlatformConfig) {
	if strings.TrimSpace(os.Getenv(cfg.enableEnv)) != "1" {
		t.Skipf("set %s=1 to drive a real %s node through the remote lifecycle", cfg.enableEnv, cfg.name)
	}
	if strings.TrimSpace(os.Getenv(cfg.fullEnv)) == "1" && strings.TrimSpace(os.Getenv(cfg.upgradeTargetEnv)) == "" {
		t.Fatalf("%s is required when %s=1", cfg.upgradeTargetEnv, cfg.fullEnv)
	}
	port := strings.TrimSpace(os.Getenv(cfg.hubPortEnv))
	if port == "" {
		port = cfg.defaultHubPort
	}
	dir := strings.TrimSpace(os.Getenv(cfg.evidenceDirEnv))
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
	writeJSONFile(t, env.Settings, map[string]string{"workspace_root": env.Workspace})

	hubDir := filepath.Join(t.TempDir(), "hub")
	if root := strings.TrimSpace(os.Getenv("INFERYARD_E2E_ROOT")); root != "" {
		hubDir = filepath.Join(root, "hub")
	}
	hub, err := remote.NewHub(remote.HubConfig{DataDir: hubDir, ListenAddr: ":" + port, UDPJoinAddr: ":" + port, CLIVersion: core.Version})
	if err != nil {
		t.Fatal(err)
	}
	env.Options.RemoteHub = hub
	svc := newTestService(t, env, 10*time.Second, false)
	if eff := svc.Settings().Effective; eff.WorkspaceRoot == nil || filepath.Clean(*eff.WorkspaceRoot) != filepath.Clean(env.Workspace) {
		t.Fatalf("isolated workspace_root did not take effect: got %v want %q", eff.WorkspaceRoot, env.Workspace)
	}

	minVRAM := parseMinHeavyVRAMMiB(cfg.minVRAMEnv, defaultMinHeavyVRAMMiB)
	ev := map[string]any{"hub_version": core.Version, "hub_workspace": env.Workspace, "min_heavy_vram_mib": minVRAM}
	if cfg.isWindows {
		ev["target_platform"] = cfg.platform
	}
	run := &remoteRealRun{
		t: t, cfg: cfg, svc: svc, hub: hub, workspace: env.Workspace, dir: dir,
		minHeavyVRAMMiB: minVRAM, evidence: ev, failures: []string{},
	}
	defer run.writeEvidence()
	run.pair(port)
	run.device()
	run.cancelEngineInstall()
	run.installEngines()
	run.lifecycle()
	if len(run.failures) > 0 {
		t.Fatalf("%s real lifecycle failures:\n%s", cfg.name, strings.Join(run.failures, "\n"))
	}
}

func (r *remoteRealRun) record(stage string, value any) {
	r.evidence[stage] = value
	raw, _ := json.Marshal(value)
	r.t.Logf("E2E_STAGE:%s:%s", stage, raw)
}

func (r *remoteRealRun) fail(format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	r.failures = append(r.failures, msg)
	r.t.Log("E2E_FAIL: " + msg)
}

func (r *remoteRealRun) fatal(format string, args ...any) { r.fail(format, args...); r.t.FailNow() }

func (r *remoteRealRun) writeEvidence() {
	r.evidence["failures"] = r.failures
	raw, err := json.MarshalIndent(r.evidence, "", "  ")
	if err == nil {
		err = os.WriteFile(filepath.Join(r.dir, "evidence.json"), append(raw, '\n'), 0o600)
	}
	if err != nil {
		r.t.Errorf("write evidence: %v", err)
	}
}

func (r *remoteRealRun) pair(port string) {
	timeout := parseEnvDuration(r.cfg.joinTimeoutEnv, 20*time.Minute)
	for _, node := range r.svc.Nodes() {
		if node.Record.NodeID != core.LocalNodeID && !node.Record.Revoked && node.Record.Platform == r.cfg.platform {
			if cached := strings.TrimSpace(node.Record.ModelsRoot); r.fullMode() && cached != "" && !r.isIsolatedPath(cached) {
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
	var extraLog string
	if r.cfg.isWindows {
		cmds := formatWindowsJoinCommands(session.Code, session.FormattedCode, session.CASha256, port, hubs, r.isolatedPrefix())
		ready["formatted_code"], ready["isolated_prefix"], ready["state_dir_expr"] = session.FormattedCode, r.isolatedPrefix(), cmds.StateDirExpr
		ready["powershell_join_command"], ready["powershell_connect_command"], ready["powershell_instructions"] = cmds.JoinCommand, cmds.ConnectCommand, cmds.Instructions
		extraLog = "\n" + cmds.Instructions
	}
	raw, _ := json.MarshalIndent(ready, "", "  ")
	if err := os.WriteFile(filepath.Join(r.dir, "ready.json"), append(raw, '\n'), 0o600); err != nil {
		r.fatal("write ready.json: %v", err)
	}
	r.t.Logf("E2E_READY:%s%s", raw, extraLog)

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
	if request.Platform != r.cfg.platform {
		r.fatal("pairing request from %s (%s), want %s", request.Hostname, request.Platform, r.cfg.platform)
	}
	creds, apiErr := r.svc.DecideNodePairing(remote.PairingDecision{
		RequestID: request.RequestID, Option: remote.PairingApprove, DisplayName: r.cfg.displayName,
	})
	if apiErr != nil {
		r.fatal("DecideNodePairing: %+v", apiErr)
	}
	r.nodeID = creds.NodeID
	r.waitOnline(deadline, timeout)
}

func (r *remoteRealRun) waitOnline(deadline time.Time, timeout time.Duration) {
	for time.Now().Before(deadline) {
		if snap, err := r.svc.Node(r.nodeID); err == nil && snap.Online {
			r.record("node_record", snap.Record)
			if snap.Record.Platform != r.cfg.platform {
				r.fatal("node platform %q, want %s", snap.Record.Platform, r.cfg.platform)
			}
			if r.cfg.isWindows && snap.Record.AutostartInstalled != nil && *snap.Record.AutostartInstalled && r.fullMode() {
				r.fatal("node %s reports autostart_installed=true; isolated Windows E2E requires --no-autostart", r.nodeID)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			roots, apiErr := r.svc.GetNodeModelRoots(ctx, r.nodeID)
			cancel()
			r.record("model_roots", map[string]any{"roots": roots, "error": apiErr})
			r.modelsRoot = strings.TrimSpace(roots.PrimaryRoot)
			ws := strings.TrimSpace(roots.WorkspaceRoot)
			if r.cfg.isWindows {
				for lbl, p := range map[string]string{"primary model root": r.modelsRoot, "workspace root": ws} {
					if norm, ok := normalizeWindowsDrivePath(p); p != "" && ok && isForbiddenWindowsHostPath(norm) {
						r.fatal("node %s live %s %q points inside forbidden Windows host directory", r.nodeID, lbl, p)
					}
				}
			}
			if r.fullMode() {
				if apiErr != nil {
					r.fatal("GetNodeModelRoots failed: %+v", apiErr)
				}
				if !r.isIsolatedPath(r.modelsRoot) {
					r.fatal("node %s live primary model root %q is outside isolated prefix %q", r.nodeID, r.modelsRoot, r.isolatedPrefix())
				}
				if r.cfg.isWindows && ws != "" && !r.isIsolatedPath(ws) {
					r.fatal("node %s live workspace root %q is outside isolated prefix %q", r.nodeID, ws, r.isolatedPrefix())
				}
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	r.fatal("node %s did not come online within %s", r.nodeID, timeout)
}

func (r *remoteRealRun) device() {
	device, apiErr := r.svc.RefreshNodeDevice(context.Background(), r.nodeID)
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
	r.evidence["low_vram_gpu"], r.evidence["gpu_vram_mib"], r.evidence["min_heavy_vram_mib"] = r.lowVRAMGPU, r.gpu.TotalVRAMMiB, r.minHeavyVRAMMiB
	r.record("gpu_vram_gate", map[string]any{
		"has_nvidia_gpu": r.gpu.HasNvidiaGPU, "nvidia_gpu_name": r.gpu.NvidiaGPUName,
		"compute_capability": r.gpu.ComputeCapability, "total_vram_bytes": r.gpu.TotalVRAMBytes,
		"gpu_vram_mib": r.gpu.TotalVRAMMiB, "min_heavy_vram_mib": r.minHeavyVRAMMiB, "low_vram_gpu": r.lowVRAMGPU,
	})
	r.recordAssets("assets_initial")
}

func (r *remoteRealRun) recordAssets(stage string) core.Registry {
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

type windowsJoinCommands struct {
	StateDirExpr   string `json:"state_dir_expr"`
	JoinCommand    string `json:"join_command"`
	ConnectCommand string `json:"connect_command"`
	Instructions   string `json:"instructions"`
}

func formatWindowsJoinCommands(code, formattedCode, caSHA256, port string, hubs []string, isolatedPrefix string) windowsJoinCommands {
	displayCode := strings.TrimSpace(formattedCode)
	if displayCode == "" {
		displayCode = strings.TrimSpace(code)
	}
	prefix := strings.TrimSpace(isolatedPrefix)
	if prefix == "" {
		prefix = defaultWindowsIsolatedPrefix
	}
	stateDirExpr := `$StateDir = Join-Path $env:TEMP "inferyard-e2e\node-state"`
	if _, ok := normalizeWindowsDrivePath(prefix); ok {
		stateDirExpr = fmt.Sprintf(`$StateDir = "%s"`, windowsPathJoin(prefix, "node-state"))
	} else {
		lower := strings.ToLower(strings.ReplaceAll(prefix, `\`, "/"))
		for _, envPrefix := range []string{"%temp%/", "%tmp%/"} {
			if strings.HasPrefix(lower, envPrefix) {
				if rel := strings.Trim(strings.ReplaceAll(prefix[len(envPrefix):], "/", `\`), `\`); rel != "" {
					stateDirExpr = fmt.Sprintf(`$StateDir = Join-Path $env:TEMP "%s"`, windowsPathJoin(rel, "node-state"))
				}
				break
			}
		}
	}
	joinParts := []string{"inferyardd.exe", "node", "join", displayCode}
	if len(hubs) > 0 {
		for _, h := range hubs {
			if trimmed := strings.TrimSpace(h); trimmed != "" {
				joinParts = append(joinParts, "--hub", trimmed)
			}
		}
	} else if trimmedPort := strings.TrimSpace(port); trimmedPort != "" {
		joinParts = append(joinParts, "--discover-port", trimmedPort)
	}
	if sha := strings.TrimSpace(caSHA256); sha != "" {
		joinParts = append(joinParts, "--ca-sha256", sha)
	}
	joinParts = append(joinParts, "--state-dir", `"$StateDir"`, "--no-autostart")
	joinCmd, connectCmd := strings.Join(joinParts, " "), `inferyardd.exe node connect --state-dir "$StateDir"`
	instructions := strings.Join([]string{
		"=== WINDOWS REAL E2E HUB READY ===",
		"WARNING: Keep --no-autostart so HKCU\\Software\\Microsoft\\CurrentVersion\\Run\\InferYardAgent login autostart is NOT written.",
		"WARNING: Keep --state-dir isolated under %TEMP%\\inferyard-e2e\\; NEVER use %USERPROFILE%\\.inferyard or %LOCALAPPDATA%\\InferYard.",
		"Run in Windows PowerShell on the target windows/amd64 machine:",
		"  0) " + stateDirExpr, "  1) " + joinCmd, "  2) " + connectCmd,
		"==================================",
	}, "\n")
	return windowsJoinCommands{StateDirExpr: stateDirExpr, JoinCommand: joinCmd, ConnectCommand: connectCmd, Instructions: instructions}
}

func (r *remoteRealRun) fullMode() bool { return strings.TrimSpace(os.Getenv(r.cfg.fullEnv)) == "1" }
func (r *remoteRealRun) target() string { return strings.TrimSpace(os.Getenv(r.cfg.upgradeTargetEnv)) }

func (r *remoteRealRun) isolatedPrefix() string {
	prefix := strings.TrimSpace(os.Getenv(r.cfg.isolatedPfxEnv))
	if prefix == "" {
		prefix = r.cfg.defaultIsoPfx
	}
	if !r.cfg.isWindows && !strings.HasSuffix(prefix, "/") {
		prefix += "/"
	}
	return prefix
}

func (r *remoteRealRun) isIsolatedPath(p string) bool {
	if r.cfg.isWindows {
		return isWindowsIsolatedPath(p, r.isolatedPrefix())
	}
	cleaned, prefix := path.Clean(strings.TrimSpace(p)), r.isolatedPrefix()
	return cleaned == strings.TrimSuffix(prefix, "/") || strings.HasPrefix(cleaned+"/", prefix)
}

func TestRemoteNodeVRAMGatingDecision(t *testing.T) {
	gpu2G := parseDeviceGPUProfile(json.RawMessage(`{"hardware":{"gpu":{"status":"observed","devices":[{"index":0,"vendor":"nvidia","name":"NVIDIA GeForce MX150","compute_capability":"6.1","memory_total_bytes":2147483648}]}}}`))
	if !gpu2G.HasNvidiaGPU || gpu2G.TotalVRAMMiB != 2048 || !isLowVRAMGPU(gpu2G, defaultMinHeavyVRAMMiB) || isLowVRAMGPU(gpu2G, 0) {
		t.Fatalf("unexpected 2 GiB GPU gating: %+v", gpu2G)
	}
	vllmBuild := core.EnginePlatformBuild{ID: "engine-vllm-linux-x64", Platform: "linux/amd64", Variant: "CUDA", AcquireMode: core.EngineAcquireManagedVenv, ManagedSpec: &core.EngineManagedVenvSpec{Python: "3.12", Packages: []string{"vllm==0.31.0"}}}
	llamaCUDA := core.EnginePlatformBuild{ID: "engine-linux-cuda-x64", Platform: "linux/amd64", Variant: "CUDA 12.8", AcquireMode: core.EngineAcquireDirect}
	llamaCPU := core.EnginePlatformBuild{ID: "engine-linux-x64", Platform: "linux/amd64", Variant: "CPU", AcquireMode: core.EngineAcquireDirect}
	if d := decideRemoteEngineInstall("vllm", "vllm-0.31.0", vllmBuild, "linux/amd64", gpu2G, 8192); d.Install || !d.SkippedLowVRAM {
		t.Fatalf("2 GiB Linux must VRAM-gate vLLM: %+v", d)
	}
	if d := decideRemoteEngineInstall("llama-cpp", "llama-cpp-prism-b12232", llamaCUDA, "linux/amd64", gpu2G, 8192); !d.Install || !strings.HasSuffix(d.OutName, "-cuda") {
		t.Fatalf("2 GiB Linux must install llama-cpp CUDA: %+v", d)
	}
	if d := decideRemoteEngineInstall("llama-cpp", "llama-cpp-prism-b12232", llamaCPU, "linux/amd64", gpu2G, 8192); !d.Install || !strings.HasSuffix(d.OutName, "-cpu") {
		t.Fatalf("2 GiB Linux must install llama-cpp CPU: %+v", d)
	}
	if d := decideRemoteEngineInstall("vllm", "vllm-0.31.0", vllmBuild, "linux/amd64", gpu2G, 0); !d.Install {
		t.Fatalf("threshold=0 must disable VRAM gating: %+v", d)
	}
	rtx16G := parseDeviceGPUProfile(json.RawMessage(`{"hardware":{"gpu":{"devices":[{"vendor":"nvidia","name":"NVIDIA GeForce RTX 4080","compute_capability":"8.9","memory_total_bytes":17179869184}]}}}`))
	if rtx16G.TotalVRAMMiB != 16384 || isLowVRAMGPU(rtx16G, 8192) || !decideRemoteEngineInstall("vllm", "vllm-0.31.0", vllmBuild, "linux/amd64", rtx16G, 8192).Install {
		t.Fatalf("16 GiB GPU must allow vLLM: %+v", rtx16G)
	}
	for envVal, want := range map[string]int64{"0": 0, "4096": 4096, "bad": defaultMinHeavyVRAMMiB} {
		t.Setenv("INFERYARD_LINUX_MIN_HEAVY_VRAM_MIB", envVal)
		if got := parseMinHeavyVRAMMiB("INFERYARD_LINUX_MIN_HEAVY_VRAM_MIB", defaultMinHeavyVRAMMiB); got != want {
			t.Fatalf("parseMinHeavyVRAMMiB(%q) = %d, want %d", envVal, got, want)
		}
	}
	engs := []core.EngineAsset{{Name: "llama-cpp · cpu", Family: "llama-cpp", Distribution: "b1-cpu"}, {Name: "llama-cpp · cuda", Family: "llama-cpp", Distribution: "b1-cuda"}}
	if name, ngl, cuda := selectLifecycleLlamaEngine(engs, true); !cuda || name != engs[1].Name || ngl == nil || *ngl != 999 {
		t.Fatalf("NVIDIA must select CUDA -ngl 999")
	}
	if name, ngl, cuda := selectLifecycleLlamaEngine(engs, false); cuda || name != engs[0].Name || ngl != nil {
		t.Fatalf("CPU-only must select CPU engine")
	}
}

func TestRemoteNodeWindowsIsolatedPaths(t *testing.T) {
	for _, tc := range []struct {
		p, pfx string
		want   bool
	}{
		{`C:\Users\Alice\AppData\Local\Temp\inferyard-e2e\node-state\workspace\models`, "", true},
		{`c:/Users/ALICE~1/AppData/Local/Temp/INFERYARD-E2E/engines/llama-cpp`, `%TEMP%\inferyard-e2e\`, true},
		{`D:\work\inferyard-e2e\models\SmolLM2.gguf`, `d:\WORK\inferyard-e2e\`, true},
		{`E:\scratch\inferyard-e2e\engines`, `inferyard-e2e`, true},
		{`C:\Users\Alice\.inferyard\models`, "", false},
		{`C:\Users\Alice\AppData\Local\InferYard\models`, `C:\Users\Alice\AppData\Local\InferYard`, false},
		{`C:\Users\Alice\AppData\Local\Temp\inferyard-e2e-evil\models`, "", false},
		{`C:\Users\Alice\AppData\Local\Temp\inferyard-e2e\..\..\.inferyard\models`, "", false},
		{`/tmp/inferyard-e2e/models`, "", false},
	} {
		if got := isWindowsIsolatedPath(tc.p, tc.pfx); got != tc.want {
			t.Fatalf("isWindowsIsolatedPath(%q, %q) = %t, want %t", tc.p, tc.pfx, got, tc.want)
		}
	}
	if windowsPathBase(`C:\Temp\a\`) != "a" || windowsPathDir(`C:\Temp\a`) != `C:\Temp` || windowsPathJoin(`C:\Temp`, "e", "x") != `C:\Temp\e\x` || !windowsPathWithin(`c:/temp/a/b.exe`, `C:\Temp\a`) {
		t.Fatal("windows path helpers mismatch")
	}
}

func TestRemoteNodeWindowsJoinCommands(t *testing.T) {
	cmds := formatWindowsJoinCommands("123456", "123-456", "abcdef0123", "48871", []string{"192.168.1.10:48871"}, "")
	for _, want := range []string{`$StateDir = Join-Path $env:TEMP "inferyard-e2e\node-state"`, `inferyardd.exe node join 123-456 --hub 192.168.1.10:48871 --ca-sha256 abcdef0123 --state-dir "$StateDir" --no-autostart`, `inferyardd.exe node connect --state-dir "$StateDir"`, "InferYardAgent"} {
		if !strings.Contains(cmds.Instructions, want) {
			t.Fatalf("missing %q in:\n%s", want, cmds.Instructions)
		}
	}
	fb := formatWindowsJoinCommands("654321", "654-321", "", "48871", nil, `D:\e2e\inferyard-e2e\`)
	if !strings.Contains(fb.StateDirExpr, `D:\e2e\inferyard-e2e\node-state`) || !strings.Contains(fb.JoinCommand, "--discover-port 48871") {
		t.Fatalf("unexpected fallback cmds: %+v", fb)
	}
}

func TestRemoteNodeWindowsEngineSelection(t *testing.T) {
	llamaCPU := core.EnginePlatformBuild{ID: "engine-windows-x64", Platform: "windows/amd64", Variant: "CPU", AcquireMode: core.EngineAcquireDirect}
	llamaCUDA := core.EnginePlatformBuild{ID: "engine-windows-cuda-x64", Platform: "windows/amd64", Variant: "CUDA 12.4", AcquireMode: core.EngineAcquireDirect}
	ninfer40 := core.EnginePlatformBuild{ID: "engine-ninfer-win-cuda-rtx40-x64", Platform: "windows/amd64", Variant: "CUDA 13.2 · RTX 40", AcquireMode: core.EngineAcquireDirect}
	ninfer50 := core.EnginePlatformBuild{ID: "engine-ninfer-win-cuda-rtx50-x64", Platform: "windows/amd64", Variant: "CUDA 13.2 · RTX 50", AcquireMode: core.EngineAcquireDirect}
	ninfer20 := core.EnginePlatformBuild{ID: "engine-ninfer-win-cuda-rtx20-x64", Platform: "windows/amd64", Variant: "CUDA 13.2 · RTX 20", AcquireMode: core.EngineAcquireDirect}
	if !decideRemoteEngineInstall("llama-cpp", "b1", llamaCPU, "windows/amd64", remoteGPUProfile{}, 8192).Install || !decideRemoteEngineInstall("llama-cpp", "b1", llamaCUDA, "windows/amd64", remoteGPUProfile{}, 8192).SkippedNoNvidiaGPU || !decideRemoteEngineInstall("ninfer", "n1", ninfer40, "windows/amd64", remoteGPUProfile{}, 8192).SkippedNoNvidiaGPU {
		t.Fatal("CPU-only Windows selection failed")
	}
	lowV := remoteGPUProfile{HasNvidiaGPU: true, ComputeCapability: "8.6", TotalVRAMMiB: 4096}
	if !decideRemoteEngineInstall("llama-cpp", "b1", llamaCUDA, "windows/amd64", lowV, 8192).Install || !decideRemoteEngineInstall("ninfer", "n1", ninfer20, "windows/amd64", lowV, 8192).SkippedLowVRAM {
		t.Fatal("low-VRAM Windows selection failed")
	}
	rtx4090 := remoteGPUProfile{HasNvidiaGPU: true, ComputeCapability: "8.9", TotalVRAMMiB: 24576}
	if !decideRemoteEngineInstall("ninfer", "n1", ninfer40, "windows/amd64", rtx4090, 8192).Install || !decideRemoteEngineInstall("ninfer", "n1", ninfer50, "windows/amd64", rtx4090, 8192).SkippedUnsupportedArch {
		t.Fatal("RTX 4090 ninfer arch selection failed")
	}
	rtx4060 := remoteGPUProfile{HasNvidiaGPU: true, ComputeCapability: "8.9", TotalVRAMMiB: 8188}
	if isLowVRAMGPU(rtx4060, defaultMinHeavyVRAMMiB) || !decideRemoteEngineInstall("ninfer", "n1", ninfer40, "windows/amd64", rtx4060, defaultMinHeavyVRAMMiB).Install {
		t.Fatal("RTX 4060 8188 MiB must pass default VRAM gate")
	}
}
