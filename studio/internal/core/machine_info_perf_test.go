package core

import (
	"context"
	"inferyard/studio/internal/remote"
	"sync/atomic"
	"testing"
	"time"
)

func TestFormatNodeHardwareSummaryNestedAndCached(t *testing.T) {
	got := FormatNodeHardwareSummary("", benchNestedDeviceSnapshot)
	want := "Apple M4 Max · 64GB RAM"
	if got != want {
		t.Fatalf("FormatNodeHardwareSummary(nested) = %q, want %q", got, want)
	}
	if again := FormatNodeHardwareSummary("", benchNestedDeviceSnapshot); again != want {
		t.Fatalf("cached FormatNodeHardwareSummary = %q, want %q", again, want)
	}
}

func TestParseStarterRecommendationCacheIsolation(t *testing.T) {
	rec1, ok := ParseStarterRecommendation(benchNestedDeviceSnapshot)
	if !ok || rec1.ModelID != "model-qwen3-32b" || len(rec1.Notes) != 1 || rec1.GPU == nil {
		t.Fatalf("unexpected first parse: ok=%v rec=%+v", ok, rec1)
	}
	// Mutating returned slices/pointers must not poison cached entry.
	rec1.Notes[0] = "mutated"
	rec1.GPU.Name = "mutated"
	rec1.Alternatives[0].ModelID = "mutated"

	rec2, ok := ParseStarterRecommendation(benchNestedDeviceSnapshot)
	if !ok {
		t.Fatal("expected second parse ok")
	}
	if rec2.Notes[0] != "benchmark_hardware_fit" || rec2.GPU.Name != "Apple M4 Max" || rec2.Alternatives[0].ModelID != "model-qwen3-8b" {
		t.Fatalf("cached starter recommendation was mutated: %+v", rec2)
	}
}

func TestSyncPeerRuntimeAndResyncNodesParallel(t *testing.T) {
	const rtt = 35 * time.Millisecond
	svc, _, ids, cleanup := setupRemoteBenchHub(t, 3, rtt)
	defer cleanup()

	start := time.Now()
	if err := svc.nodes.syncPeerRuntime(ids[0]); err != nil {
		t.Fatalf("syncPeerRuntime: %+v", err)
	}
	singleDur := time.Since(start)
	// Parallel syncPeerRuntime overlaps all 6 RPCs in ~1 RTT.
	// Serial would take >= 5 * rtt (175ms).
	if singleDur >= 3*rtt {
		t.Fatalf("syncPeerRuntime took %v, expected parallel execution (< %v)", singleDur, 3*rtt)
	}

	startAll := time.Now()
	svc.nodes.resyncNodes("")
	allDur := time.Since(startAll)
	// 3 nodes in parallel must finish far faster than 3x serial.
	if allDur >= 4*rtt {
		t.Fatalf("resyncNodes(3 nodes) took %v, expected parallel fan-out (< %v)", allDur, 4*rtt)
	}
	for _, id := range ids {
		snap, err := svc.Node(id)
		if err != nil || len(snap.DeviceSnapshot.Snapshot) == 0 {
			t.Fatalf("node %s missing device snapshot after resync: err=%+v", id, err)
		}
	}
}

func TestSyncNodeLibraryConcurrentDoneDownloadTriggersFollowUpScan(t *testing.T) {
	svc, hub, ids, cleanup := setupRemoteBenchHub(t, 1, 0)
	defer cleanup()

	nodeID := ids[0]
	peer := hub.peers[nodeID]
	var assetsCalls atomic.Int32
	peer.responses[remote.MethodNodeDownloadList] = map[string]any{
		"downloads": []map[string]any{
			{"task_id": "dl-done-1", "state": "done", "kind": "model"},
		},
	}
	// Make assets.scan return before download.list so assetsScanSeq bumps first,
	// deterministically exercising the concurrent follow-up refresh path.
	peer.beforeCall = func(callCtx context.Context, method string) error {
		switch method {
		case remote.MethodNodeAssetsScan:
			assetsCalls.Add(1)
		case remote.MethodNodeDownloadList:
			timer := time.NewTimer(25 * time.Millisecond)
			defer timer.Stop()
			select {
			case <-callCtx.Done():
				return callCtx.Err()
			case <-timer.C:
			}
		}
		return nil
	}

	if _, apiErr := svc.ProbeNode(context.Background(), nodeID); apiErr != nil {
		t.Fatalf("ProbeNode: %+v", apiErr)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		snap, err := svc.Node(nodeID)
		if err == nil && assetsCalls.Load() >= 2 && len(snap.AssetsSnapshot.Snapshot) > 0 {
			for _, dl := range snap.Downloads {
				if dl.TaskID == "dl-done-1" && dl.State == "done" {
					return
				}
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	snap, _ := svc.Node(nodeID)
	t.Fatalf("timed out waiting for follow-up scan to publish completed download: assetsCalls=%d downloads=%+v", assetsCalls.Load(), snap.Downloads)
}
