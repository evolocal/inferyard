package pages

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

const (
	testWinNodeID   = "node-win-4090"
	testCloudNodeID = "node-linux-h100"
	testROCmNodeID  = "node-linux-rocm"
)

func testNodeDeviceJSON(osName, arch, cpu string, memGB int64, gpuName string, gpuGB int64, gpuCount int) json.RawMessage {
	devs := make([]map[string]any, gpuCount)
	for i := range gpuCount {
		devs[i] = map[string]any{"vendor": "NVIDIA", "name": gpuName, "compute_capability": "8.9", "memory_total_bytes": gpuGB << 30}
	}
	raw, _ := json.Marshal(map[string]any{
		"hardware": map[string]any{
			"os": osName, "arch": arch, "cpu_model": cpu, "logical_cpus": 16,
			"memory_total_bytes": memGB << 30,
			"gpu":                map[string]any{"vendor": "nvidia", "backend": "cuda", "devices": devs},
		},
		"starter_recommendation": map[string]any{
			"definition": "starter-recommendation.v1", "status": "recommended",
			"engine": "llama-cpp", "model_id": "model-qwen3-4b-q4km", "model_title": "Qwen3-4B", "model_format": "gguf",
		},
	})
	return raw
}

func testNodeAssetsJSON(root string, models []inferyard.ScannedModel, engines []inferyard.ScannedEngine) json.RawMessage {
	if models == nil {
		models = []inferyard.ScannedModel{}
	}
	if engines == nil {
		engines = []inferyard.ScannedEngine{}
	}
	raw, _ := json.Marshal(map[string]any{
		"definition": "asset-scan.v1", "models": models, "engines": engines, "model_requests_sent": 0,
		"roots": []map[string]any{{"path": root, "kind": "models", "disk_usage_bytes": 4096, "disk_free_bytes": int64(400) << 30}},
	})
	return raw
}

func seedHeadlessNodesState(page string, fourNodes bool) *viewState {
	now := time.Now()
	winSeen, cloudSeen := now.Add(-20*time.Second), now.Add(-2*time.Hour)
	local := core.NodeSnapshot{
		Record:         core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: "Mac M3 Max", Hostname: "mac-m3", OS: "darwin", Arch: "arm64", Platform: "darwin/arm64", CLIVersion: core.Version, HardwareSummary: "macOS · M3 Max 48GB", Transport: core.NodeTransportLocal},
		Online:         true,
		DeviceSnapshot: core.DeviceResponse{Snapshot: json.RawMessage(testAppleSiliconSnapshot)},
	}
	win := core.NodeSnapshot{
		Record:         core.NodeRecord{NodeID: testWinNodeID, DisplayName: "Win-RTX4090", Hostname: "DESKTOP-RTX4090", OS: "windows", Arch: "amd64", Platform: "windows/amd64", CLIVersion: core.Version, HardwareSummary: "Windows 11 · RTX 4090 24GB", Transport: core.NodeTransportMTLS, LastSeenAt: &winSeen, NetworkHint: "LAN", LastRemoteAddr: "192.168.1.42:48860"},
		Online:         true,
		LatencyMS:      ptr(6),
		DeviceSnapshot: core.DeviceResponse{Snapshot: testNodeDeviceJSON("windows", "amd64", "Ryzen 9", 64, "NVIDIA GeForce RTX 4090", 24, 1)},
		AssetsSnapshot: core.AssetsState{Snapshot: testNodeAssetsJSON(`D:\InferYard\workspace\models`,
			[]inferyard.ScannedModel{{Name: "Qwen3-14B-Q4_K_M", Format: "gguf", Available: true, SizeBytes: ptr(int64(9 << 30)), ContextLength: ptr(int64(131072)), Path: `D:\InferYard\workspace\models\Qwen3-14B-Q4_K_M.gguf`}},
			[]inferyard.ScannedEngine{
				{Path: `D:\InferYard\workspace\engines\llama-cpp-b8500\llama-server.exe`, Family: "llama-cpp", Version: "b8500", Distribution: "b8500-cuda", InstallMode: "binary", Managed: ptr(true), Deletable: ptr(true)},
			},
		)},
		Services: []core.EngineState{{
			ServiceID: "qwen-win", State: "running", ModelName: "Qwen3-32B-Q4_K_M", EngineName: "PolyStrata (CUDA)",
			Port: 48857, Endpoint: "http://127.0.0.1:48857", ServedModel: "Qwen3-32B-Q4_K_M", RuntimeMemoryGB: ptr(19.4),
		}},
	}
	cloud := core.NodeSnapshot{
		Record:         core.NodeRecord{NodeID: testCloudNodeID, DisplayName: "Lab-H100", Hostname: "gpu-node-h100", OS: "linux", Arch: "amd64", Platform: "linux/amd64", CLIVersion: core.Version, HardwareSummary: "Ubuntu 24.04 · 2× H100 80GB", Transport: core.NodeTransportMTLS, LastSeenAt: &cloudSeen, NetworkHint: "Tailscale", LastRemoteAddr: "100.84.1.18:48860"},
		Online:         false,
		DeviceSnapshot: core.DeviceResponse{Snapshot: testNodeDeviceJSON("linux", "amd64", "EPYC 9354", 256, "NVIDIA H100 PCIe", 80, 2)},
	}
	snaps := []core.NodeSnapshot{local, win, cloud}
	if fourNodes {
		seenROCm := now.Add(-2 * time.Minute)
		snaps = append(snaps, core.NodeSnapshot{
			Record:         core.NodeRecord{NodeID: testROCmNodeID, DisplayName: "DevBox-ROCm", Hostname: "rocm-box", OS: "linux", Arch: "amd64", Platform: "linux/amd64", CLIVersion: "0.0.19", HardwareSummary: "Ubuntu 24.04 · RX 7900 XTX 24GB", Transport: core.NodeTransportSSH, LastSeenAt: &seenROCm},
			Online:         true,
			LatencyMS:      ptr(24),
			DeviceSnapshot: core.DeviceResponse{Snapshot: testNodeDeviceJSON("linux", "amd64", "Ryzen 7", 64, "RX 7900 XTX", 24, 1)},
		})
	}
	s := readyState(page)
	s.nodes.snapshots = snaps
	s.nodes.activeID = testWinNodeID
	s.nodes.reportsLoaded = true
	s.nodes.setActiveNodeFn = func(string) *core.ApiError { return nil }
	s.nodes.renameNodeFn = func(id, name string) (core.NodeRecord, *core.ApiError) {
		s.updateViewIfActive(func() {
			for i := range s.nodes.snapshots {
				if s.nodes.snapshots[i].Record.NodeID == id {
					s.nodes.snapshots[i].Record.DisplayName = name
					break
				}
			}
		})
		return core.NodeRecord{NodeID: id, DisplayName: name}, nil
	}
	return s
}

func drainNodeUpdates(t *testing.T, updates <-chan func(), desc string, pred func() bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for !pred() {
		select {
		case fn := <-updates:
			fn()
		case <-deadline:
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

func TestNodesHeadlessPairingTunnelsLogsCompareAndConfig(t *testing.T) {
	s := seedHeadlessNodesState("overview", false)
	s.nodes.activeID = core.LocalNodeID
	now := time.Now()
	cands := []remote.PairingCandidate{
		{Host: "192.168.1.25", Network: "LAN", UnixCommand: "curl -fsSL http://192.168.1.25:48860/839204 | sh", WindowsCommand: "irm http://192.168.1.25:48860/839204 | iex"},
		{Host: "100.84.1.2", Network: "Tailscale", UnixCommand: "curl -fsSL http://100.84.1.2:48860/839204 | sh", WindowsCommand: "irm http://100.84.1.2:48860/839204 | iex"},
	}
	s.nodes.addOpen, s.nodes.pairMode = true, 0
	s.nodes.pairing = &remote.PairingSession{
		Code: "839204", FormattedCode: "839-204", CLICommand: "inferyardd node join 839-204",
		Candidates: cands, UnixCommand: cands[0].UnixCommand, WindowsCommand: cands[0].WindowsCommand,
		CreatedAt: now, ExpiresAt: now.Add(5 * time.Minute),
	}

	tt := renderThemed(s.view, 1200, 2200)
	requireTexts(t, tt, "inferyardd node join 839-204")
	click(t, tt, l10n.TR("nodes.pairing.copy"))
	tt.Frame()
	if s.nodes.copiedCommand != "inferyardd node join 839-204" || tt.Clipboard() != "inferyardd node join 839-204" {
		t.Fatalf("expected copied CLI command, copiedCommand=%q clipboard=%q", s.nodes.copiedCommand, tt.Clipboard())
	}

	// Install script OS toggle: curl <-> irm.
	s.nodes.pairMode = 1
	s.notify()
	tt.Frame()
	settleMotion(tt)
	requireTexts(t, tt, "curl -fsSL http://192.168.1.25:48860/839204 | sh", l10n.TR("common.lan")+" · 192.168.1.25")
	click(t, tt, "Windows")
	tt.Frame()
	if s.nodes.pairOS != 1 || !tt.HasText("irm http://192.168.1.25:48860/839204 | iex") {
		t.Fatalf("switching pairing OS to Windows failed: os=%d", s.nodes.pairOS)
	}

	// Pairing confirm: explicit PairingApprove + custom display name.
	var gotDecision remote.PairingDecision
	s.nodes.decidePairingFn = func(d remote.PairingDecision) (core.NodeRecord, *core.ApiError) {
		gotDecision = d
		return core.NodeRecord{NodeID: testWinNodeID, DisplayName: d.DisplayName}, nil
	}
	s.nodes.pairingRequests = []remote.PairingRequest{{
		RequestID: "pair-1", Code: "839204", FormattedCode: "839-204", Hostname: "Win-RTX4090",
		OS: "windows", Arch: "amd64", Platform: "windows/amd64", HardwareSummary: "RTX 4090 24GB",
		SourceIP: "192.168.1.42", SourceHint: "LAN", Options: []remote.PairingOption{remote.PairingApprove, remote.PairingReject},
	}}
	s.nodes.approveRequestID, s.nodes.approveDisplayName = "pair-1", "Custom-4090"
	s.notify()
	tt.Frame()
	click(t, tt, l10n.TR("nodes.pairing.approve"))
	tt.Frame()
	if gotDecision.Option != remote.PairingApprove || gotDecision.DisplayName != "Custom-4090" || s.nodes.activeID != testWinNodeID || s.nodes.addOpen {
		t.Fatalf("pairing approve mismatch: decision=%+v active=%q open=%v", gotDecision, s.nodes.activeID, s.nodes.addOpen)
	}

	// Remote services, tunnels, remote logs drawer, and close tunnel.
	s.selected = "services"
	s.nodes.tunnels = []remote.TunnelInfo{
		{TunnelID: "tunnel-win", NodeID: testWinNodeID, NodeName: "Win-RTX4090", ServiceID: "qwen-win", ModelName: "Qwen3-32B-Q4_K_M", LocalPort: 18001, LocalURL: "http://127.0.0.1:18001/v1", RemotePort: 48857},
		{TunnelID: "tunnel-cloud", NodeID: testCloudNodeID, NodeName: "Lab-H100", ServiceID: "qwen-cloud", ModelName: "Qwen3-32B-Q4_K_M", LocalPort: 18002, LocalURL: "http://127.0.0.1:18002/v1", RemotePort: 48858},
	}
	s.nodes.fetchRemoteServiceLogs = func(nodeID, svcID string) (string, *core.ApiError) {
		return "remote logs for " + nodeID + "/" + svcID, nil
	}
	s.nodes.closeTunnelFn = func(id string) *core.ApiError {
		s.nodes.tunnels = slices.DeleteFunc(s.nodes.tunnels, func(t remote.TunnelInfo) bool { return t.TunnelID == id })
		return nil
	}
	updates := make(chan func(), 16)
	s.updateWindow = func(fn func()) { updates <- fn }
	s.notify()
	tt.Frame()
	requireTexts(t, tt, "http://127.0.0.1:18001/v1")
	click(t, tt, l10n.TR("common.more"))
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("services.card.action.log"))
	drainNodeUpdates(t, updates, "remote logs loaded", func() bool { return strings.Contains(s.nodes.logText, "remote logs for") })
	tt.Frame()
	requireTexts(t, tt, "remote logs for "+testWinNodeID+"/qwen-win")
	s.nodes.logOpen = false
	s.selectViewNode(core.LocalNodeID)
	s.selectViewNode(testWinNodeID)
	s.closeTunnel("tunnel-cloud")
	drainNodeUpdates(t, updates, "close tunnel", func() bool { return !s.busy && len(s.nodes.tunnels) == 1 })

	// Cross-machine report comparison: timings, model names, no retired rows, back closes compare.
	s.selected, s.nodes.compareOpen = "reports", true
	qual := core.ReportCompareMetrics{Passed: ptr(int64(104)), Valid: ptr(int64(120)), Rate: ptr(104.0 / 120.0)}
	s.nodes.comparison = &core.ReportComparison{
		LeftRef: "local-rep", RightRef: "remote://" + testWinNodeID + "/win-rep",
		LeftQuality: qual, RightQuality: qual,
		Runs: []core.ReportCompareRun{{
			LeftRunID: "r1", RightRunID: "r2", Model: "Qwen3-32B-Q4_K_M", LeftModel: "Qwen3-32B-Q4_K_M", RightModel: "Qwen3-32B-Q8_0",
			Left:         &core.ReportCompareMetrics{LatencyP50Ms: ptr(980.0), OutputTokensPerSecond: ptr(31.2), PeakMemoryBytes: ptr(20.1 * float64(1<<30))},
			Right:        &core.ReportCompareMetrics{LatencyP50Ms: ptr(420.0), OutputTokensPerSecond: ptr(68.4), PeakMemoryBytes: ptr(19.4 * float64(1<<30))},
			SpeedupRatio: ptr(68.4 / 31.2),
		}},
		Cases: []core.ReportCompareCase{{CaseID: "zh-core-001", Left: &core.ReportRequest{CaseID: "zh-core-001", Quality: ptr("pass")}}},
	}
	s.notify()
	tt.Frame()
	requireTexts(t, tt, compareMissing, "980.0 ms", "31.2 tok/s", "Qwen3-32B-Q8_0")
	requireNoTexts(t, tt, "峰值工作集", "峰值温度", "TTFT")
	click(t, tt, l10n.TR("reports.detail.back"))
	tt.Frame()
	if s.nodes.compareOpen {
		t.Fatal("expected back button to exit cross-machine report comparison")
	}

	// Node config drawer rename offline node.
	s.selected = "overview"
	s.openNodeConfig(testCloudNodeID)
	s.notify()
	tt.Frame()
	settleMotion(tt)
	s.nodes.configNameDraft = "Cloud-A100-Renamed"
	s.notify()
	tt.Frame()
	click(t, tt, l10n.TR("nodes.config.rename_save"))
	drainNodeUpdates(t, updates, "offline node renamed", func() bool {
		cloud, ok := s.findNode(testCloudNodeID)
		return !s.busy && ok && cloud.Record.DisplayName == "Cloud-A100-Renamed"
	})
}
