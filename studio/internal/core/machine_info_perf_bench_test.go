package core

import (
	"context"
	"encoding/json"
	"fmt"
	"inferyard/studio/internal/remote"
	"path/filepath"
	"testing"
	"time"
)

func setupRemoteBenchHub(tb testing.TB, count int, rpcLatency time.Duration) (*Service, *mockRemoteHub, []string, func()) {
	tb.Helper()
	root := tb.TempDir()
	settingsPath := filepath.Join(root, "settings.json")
	hub := newMockRemoteHub()
	ctx, cancel := context.WithCancel(context.Background())
	svc, err := New(ctx, Options{SettingsPath: settingsPath, RemoteHub: hub})
	if err != nil {
		cancel()
		tb.Fatalf("core.New: %v", err)
	}
	deviceSnap := map[string]any{
		"kind": "device_preflight.v1",
		"hardware": map[string]any{
			"platform":               "Linux",
			"architecture":           "x86_64",
			"cpu_model":              "AMD EPYC 9654",
			"logical_cpus":           32,
			"memory_total_bytes":     int64(128) << 30,
			"memory_available_bytes": int64(96) << 30,
			"gpu": map[string]any{
				"status": "observed",
				"devices": []map[string]any{
					{"vendor": "nvidia", "name": "NVIDIA RTX 4090", "memory_total_bytes": int64(24) << 30},
				},
			},
		},
		"models":                []any{},
		"recommendation":        map[string]any{"status": "blocked", "reason": "no_local_model"},
		"platform_capabilities": map[string]any{},
	}
	assetsSnap := map[string]any{
		"definition":          "asset-scan.v1",
		"roots":               []any{},
		"models":              []any{},
		"engines":             []any{},
		"model_requests_sent": 0,
	}
	ids := make([]string, 0, count)
	for i := range count {
		nodeID := fmt.Sprintf("node-bench-%02d", i+1)
		ids = append(ids, nodeID)
		peer := newMockNodePeer(nodeID, "linux/amd64")
		peer.beforeCall = func(callCtx context.Context, _ string) error {
			if rpcLatency <= 0 {
				return nil
			}
			timer := time.NewTimer(rpcLatency)
			defer timer.Stop()
			select {
			case <-callCtx.Done():
				return callCtx.Err()
			case <-timer.C:
				return nil
			}
		}
		peer.responses[remote.MethodServiceList] = map[string]any{"services": []any{}}
		peer.responses[remote.MethodJobList] = map[string]any{"jobs": []any{}}
		peer.responses[remote.MethodNodeDownloadList] = map[string]any{"downloads": []any{}}
		peer.responses[remote.MethodNodeModelRootsGet] = map[string]any{
			"primary_root":   "/data/models",
			"extra_roots":    []string{},
			"workspace_root": "/data/workspace",
		}
		peer.responses[remote.MethodNodeDeviceCheck] = map[string]any{"snapshot": deviceSnap}
		peer.responses[remote.MethodNodeAssetsScan] = map[string]any{"snapshot": assetsSnap}
		peer.responses[remote.MethodNodePing] = map[string]any{"ok": true, "cli_version": "1.2.3"}
		hub.peers[nodeID] = peer
		svc.nodes.mu.Lock()
		svc.nodes.records[nodeID] = NodeRecord{
			NodeID: nodeID, DisplayName: nodeID, Hostname: nodeID + "-host",
			OS: "linux", Arch: "amd64", Platform: "linux/amd64", Transport: NodeTransportMTLS,
		}
		svc.nodes.runtimes[nodeID] = &RemoteNodeRuntime{NodeID: nodeID, Online: true}
		svc.nodes.mu.Unlock()
	}
	cleanup := func() {
		cancel()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = svc.Shutdown(shutCtx)
	}
	return svc, hub, ids, cleanup
}

func BenchmarkRemotePeerSyncSingleNode(b *testing.B) {
	svc, _, ids, cleanup := setupRemoteBenchHub(b, 1, 25*time.Millisecond)
	defer cleanup()
	nodeID := ids[0]
	b.ResetTimer()
	for b.Loop() {
		if err := svc.nodes.syncPeerRuntime(nodeID); err != nil {
			b.Fatalf("syncPeerRuntime failed: %+v", err)
		}
		snap, err := svc.Node(nodeID)
		if err != nil || len(snap.DeviceSnapshot.Snapshot) == 0 {
			b.Fatalf("expected remote device snapshot, err=%+v", err)
		}
	}
}

func BenchmarkRemoteResyncThreeNodes(b *testing.B) {
	svc, _, ids, cleanup := setupRemoteBenchHub(b, 3, 20*time.Millisecond)
	defer cleanup()
	b.ResetTimer()
	for b.Loop() {
		svc.nodes.resyncNodes("")
		for _, id := range ids {
			snap, err := svc.Node(id)
			if err != nil || len(snap.DeviceSnapshot.Snapshot) == 0 || len(snap.AssetsSnapshot.Snapshot) == 0 {
				b.Fatalf("node %s missing snapshot after resync: err=%+v", id, err)
			}
		}
	}
}

var benchNestedDeviceSnapshot = json.RawMessage(`{
	"kind": "device_preflight.v1",
	"hardware": {
		"platform": "Darwin",
		"architecture": "arm64",
		"apple_silicon": true,
		"cpu_model": "Apple M4 Max",
		"logical_cpus": 16,
		"memory_total_bytes": 68719476736,
		"memory_available_bytes": 51539607552,
		"gpu": {
			"status": "observed",
			"devices": [{"vendor": "apple", "name": "Apple M4 Max", "cores": 40, "metal_supported": true}]
		}
	},
	"starter_recommendation": {
		"definition": "starter-recommendation.v1",
		"status": "recommended",
		"engine": "mlx-lm",
		"backend": "metal",
		"model_id": "model-qwen3-32b",
		"model_title": "Qwen3 32B",
		"model_format": "directory",
		"fit_level": "optimal",
		"recommended_context": 32768,
		"estimated_download_bytes": 18000000000,
		"estimated_ram_bytes": 22000000000,
		"notes": ["benchmark_hardware_fit"],
		"gpu": {"name": "Apple M4 Max", "vendor": "apple"},
		"alternatives": [
			{"engine": "llama-cpp", "backend": "metal", "model_id": "model-qwen3-8b", "model_title": "Qwen3 8B", "model_format": "gguf", "fit_level": "optimal", "recommended_context": 32768, "estimated_download_bytes": 5000000000, "estimated_ram_bytes": 7000000000}
		]
	}
}`)

func BenchmarkFormatNodeHardwareSummary(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if s := FormatNodeHardwareSummary("", benchNestedDeviceSnapshot); s == "" {
			// On baseline without nested hardware support, fallback decode happens in pages.
			_ = s
		}
	}
}

func BenchmarkParseStarterRecommendation(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		rec, ok := ParseStarterRecommendation(benchNestedDeviceSnapshot)
		if !ok || rec.ModelID != "model-qwen3-32b" {
			b.Fatalf("ParseStarterRecommendation failed: ok=%v rec=%+v", ok, rec)
		}
	}
}
