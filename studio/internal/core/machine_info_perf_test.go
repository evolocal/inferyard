package core

import (
	"context"
	"errors"
	"inferyard/studio/internal/remote"
	"sync"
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
	svc, hub, ids, cleanup := setupRemoteBenchHub(t, 3, 0)
	defer cleanup()

	// Phase 1: prove syncPeerRuntime overlaps all 6 RPCs concurrently using a barrier
	// instead of fragile wall-clock thresholds that flake under CI CPU contention.
	const wantPeerRPCs = 6
	var (
		rpcMu      sync.Mutex
		rpcIn      int
		rpcPeak    int
		rpcSeen    = map[string]bool{}
		rpcRelease = make(chan struct{})
		rpcOnce    sync.Once
	)
	hub.peers[ids[0]].beforeCall = func(callCtx context.Context, method string) error {
		rpcMu.Lock()
		rpcIn++
		if rpcIn > rpcPeak {
			rpcPeak = rpcIn
		}
		rpcSeen[method] = true
		if len(rpcSeen) == wantPeerRPCs {
			rpcOnce.Do(func() { close(rpcRelease) })
		}
		rpcMu.Unlock()
		defer func() {
			rpcMu.Lock()
			rpcIn--
			rpcMu.Unlock()
		}()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-rpcRelease:
			return nil
		case <-callCtx.Done():
			return callCtx.Err()
		case <-timer.C:
			return errors.New("syncPeerRuntime did not overlap all 6 RPCs concurrently")
		}
	}
	if err := svc.nodes.syncPeerRuntime(ids[0]); err != nil {
		t.Fatalf("syncPeerRuntime: %+v", err)
	}
	rpcMu.Lock()
	gotRPCPeak, gotRPCSeen := rpcPeak, len(rpcSeen)
	rpcMu.Unlock()
	if gotRPCPeak < wantPeerRPCs || gotRPCSeen != wantPeerRPCs {
		t.Fatalf("syncPeerRuntime concurrency peak=%d distinct_rpcs=%d, want %d", gotRPCPeak, gotRPCSeen, wantPeerRPCs)
	}

	// Phase 2: prove resyncNodes fans out across all 3 nodes concurrently via a cross-node barrier.
	var (
		nodeMu      sync.Mutex
		nodesIn     int
		nodesPeak   int
		nodesSeen   = map[string]bool{}
		nodeRelease = make(chan struct{})
		nodeOnce    sync.Once
	)
	for _, id := range ids {
		nodeID := id
		hub.peers[nodeID].beforeCall = func(callCtx context.Context, method string) error {
			if method != remote.MethodNodeDeviceCheck {
				return nil
			}
			nodeMu.Lock()
			nodesIn++
			if nodesIn > nodesPeak {
				nodesPeak = nodesIn
			}
			nodesSeen[nodeID] = true
			if len(nodesSeen) == len(ids) {
				nodeOnce.Do(func() { close(nodeRelease) })
			}
			nodeMu.Unlock()
			defer func() {
				nodeMu.Lock()
				nodesIn--
				nodeMu.Unlock()
			}()
			timer := time.NewTimer(3 * time.Second)
			defer timer.Stop()
			select {
			case <-nodeRelease:
				return nil
			case <-callCtx.Done():
				return callCtx.Err()
			case <-timer.C:
				return errors.New("resyncNodes did not fan out across all 3 nodes concurrently")
			}
		}
	}
	svc.nodes.resyncNodes("")
	nodeMu.Lock()
	gotNodesPeak, gotNodesSeen := nodesPeak, len(nodesSeen)
	nodeMu.Unlock()
	if gotNodesPeak < len(ids) || gotNodesSeen != len(ids) {
		t.Fatalf("resyncNodes concurrency peak=%d distinct_nodes=%d, want %d", gotNodesPeak, gotNodesSeen, len(ids))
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
