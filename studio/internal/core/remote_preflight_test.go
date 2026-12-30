package core

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"inferyard/internal/catalog"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
)

func setupFakeRemoteMemoryNode(t *testing.T, ramGB, diskFreeGB float64, modelSizeGB int64) (*Service, *fakeNodePeer, *fakeRemoteHub) {
	t.Helper()
	hub := newFakeRemoteHub()
	peer := &fakeNodePeer{
		id: "node-mem", connected: true,
		info: remote.NodePeerInfo{NodeID: "node-mem", Hostname: "worker-1", OS: "linux", Arch: "amd64", Platform: "linux/amd64"},
		handlers: map[string]func(any) (any, error){
			remote.MethodServiceStart: func(params any) (any, error) {
				return map[string]any{"service_id": "svc-remote-1", "status": "starting", "port": 48857, "endpoint_url": "http://127.0.0.1:48857"}, nil
			},
			remote.MethodJobStart: func(params any) (any, error) {
				return map[string]any{"job_id": "job-remote-1", "status": "starting"}, nil
			},
			remote.MethodNodeDownloadStart: func(params any) (any, error) {
				return map[string]any{"task_id": "dl-remote-1", "kind": "model", "state": "queued"}, nil
			},
		},
	}
	hub.peers["node-mem"] = peer
	s := newTestService(t, initTestWorkspace(t), func(o *Options) { o.RemoteHub = hub })
	rec := NodeRecord{NodeID: "node-mem", DisplayName: "Worker 1", OS: "linux", Arch: "amd64", Platform: "linux/amd64"}
	scan := inferyard.AssetScan{
		Definition: inferyard.AssetScanDefinition,
		Roots:      []inferyard.ScannedRoot{{Path: "/models", Kind: "models", DiskFreeBytes: ptr(int64(diskFreeGB * float64(catalog.GiB)))}},
		Models:     []inferyard.ScannedModel{{Path: "/models/big.gguf", Name: "big.gguf", Format: "gguf", SizeBytes: ptr(modelSizeGB * catalog.GiB), Available: true}},
		Engines:    []inferyard.ScannedEngine{{Path: "/engines/llama-server", Family: "llama-cpp", Version: "b13735"}},
	}
	rawScan, _ := json.Marshal(scan)
	capAt := now()
	s.nodes.mu.Lock()
	s.nodes.records[rec.NodeID] = rec
	s.nodes.runtimes[rec.NodeID] = &RemoteNodeRuntime{
		NodeID: rec.NodeID,
		NodeSnapshot: NodeSnapshot{
			Record:         rec,
			Online:         true,
			DeviceSnapshot: DeviceResponse{Snapshot: testMacSnapshotGB(ramGB, ramGB*0.75), CapturedAt: &capAt},
			AssetsSnapshot: AssetsState{Snapshot: rawScan, Parsed: &scan},
		},
	}
	s.nodes.mu.Unlock()
	return s, peer, hub
}

func TestStartNodeDownloadDiskPreflightRejectsBeforeRPC(t *testing.T) {
	s, peer, _ := setupFakeRemoteMemoryNode(t, 64, 5, 4)
	_, apiErr := s.StartNodeDownload(t.Context(), "node-mem", NodeDownloadStartRequest{
		Kind: "model", Title: "big.gguf", SourceURL: testURLEvalPinnedURL(), TotalBytes: 20 * catalog.GiB,
	})
	if apiErr == nil || apiErr.Code != "insufficient_disk_space" {
		t.Fatalf("expected insufficient_disk_space, got %+v", apiErr)
	}
	peer.mu.Lock()
	calledDownload := slices.Contains(peer.calls, remote.MethodNodeDownloadStart)
	peer.mu.Unlock()
	if calledDownload {
		t.Fatalf("expected no node.download_start RPC when remote disk preflight rejects, got %v", peer.calls)
	}
}

func TestRemoteServiceAndCandidateBenchmarkMemoryGateAndOverride(t *testing.T) {
	s, peer, _ := setupFakeRemoteMemoryNode(t, 16, 200, 30)
	var seenSvcParams map[string]any
	var seenJobParams map[string]any
	peer.handlers[remote.MethodServiceStart] = func(p any) (any, error) {
		raw, _ := json.Marshal(p)
		_ = json.Unmarshal(raw, &seenSvcParams)
		return map[string]any{"service_id": "svc-remote-1", "status": "starting", "port": 48857, "endpoint_url": "http://127.0.0.1:48857"}, nil
	}
	peer.handlers[remote.MethodJobStart] = func(p any) (any, error) {
		raw, _ := json.Marshal(p)
		_ = json.Unmarshal(raw, &seenJobParams)
		return map[string]any{"job_id": "job-remote-1", "status": "starting"}, nil
	}

	if _, err := s.StartTargetService(t.Context(), "node-mem", StandaloneStartRequest{
		Model: "big.gguf", Engine: "llama-cpp · b13735", ContextSize: 8192,
	}); err == nil || err.Code != "insufficient_memory" {
		t.Fatalf("expected remote service start blocked by insufficient_memory, got %+v", err)
	}
	peer.mu.Lock()
	calledStart := slices.Contains(peer.calls, remote.MethodServiceStart)
	peer.mu.Unlock()
	if calledStart {
		t.Fatalf("expected no service.start RPC on remote service memory rejection, got %v", peer.calls)
	}

	if _, err := s.StartTargetService(t.Context(), "node-mem", StandaloneStartRequest{
		Model: "big.gguf", Engine: "llama-cpp · b13735", ContextSize: 8192, ForceMemoryOverride: true,
	}); err != nil {
		t.Fatalf("remote service start with ForceMemoryOverride=true failed: %+v", err)
	}
	if seenSvcParams["force_memory_override"] != true {
		t.Fatalf("expected force_memory_override=true forwarded in RPC params, got %+v", seenSvcParams)
	}

	if _, err := s.StartNodeCandidateBenchmark(t.Context(), "node-mem", RemoteCandidateBenchmarkRequest{
		ModelName: "big.gguf", EngineName: "llama-cpp · b13735", Bundles: []string{"zh-core"}, ContextSize: 8192,
	}); err == nil || err.Code != "insufficient_memory" {
		t.Fatalf("expected remote candidate benchmark blocked by insufficient_memory, got %+v", err)
	}

	if _, err := s.StartNodeCandidateBenchmark(t.Context(), "node-mem", RemoteCandidateBenchmarkRequest{
		ModelName: "big.gguf", EngineName: "llama-cpp · b13735", Bundles: []string{"zh-core"}, ContextSize: 8192, ForceMemoryOverride: true,
	}); err != nil {
		t.Fatalf("remote candidate benchmark with ForceMemoryOverride=true failed: %+v", err)
	}
	if seenJobParams["force_memory_override"] != true {
		t.Fatalf("expected force_memory_override=true forwarded in candidate job RPC params, got %+v", seenJobParams)
	}

	if _, err := s.StartNodeCandidateBenchmark(t.Context(), "node-mem", RemoteCandidateBenchmarkRequest{
		ModelName: "big.gguf", EngineName: "llama-cpp · b13735", Bundles: []string{"zh-core"}, ReuseServiceID: "svc-remote-1",
	}); err != nil {
		t.Fatalf("reusing existing remote service must bypass memory gate, got %+v", err)
	}
}

func TestDecodeRemoteServiceAndExitNoticeOOM(t *testing.T) {
	raw := json.RawMessage(`{"service_id":"svc-1","status":"exited","error":"engine_oom","exit_hint":"oom","log_tail":["CUDA out of memory"]}`)
	st, err := decodeRemoteService(raw)
	if err != nil || st.Error == nil || st.Error.Code != "engine_oom" || st.Error.Details["exit_hint"] != ExitHintOOM || st.Error.Details["log_tail"] != "CUDA out of memory" {
		t.Fatalf("decodeRemoteService OOM mismatch: st=%+v err=%v", st, err)
	}

	s, _, hub := setupFakeRemoteMemoryNode(t, 16, 200, 4)
	hub.emit(remote.HubEvent{
		Type:      remote.HubEventPeerEvent,
		NodeID:    "node-mem",
		EventName: remote.EventServiceExited,
		Payload:   json.RawMessage(`{"service_id":"svc-oom","crashed":true,"status":"exited","exit_code":137,"error":"engine_oom","exit_hint":"oom","model_name":"big.gguf","engine_name":"llama-cpp","log_tail":[]}`),
	})
	pollUntilCond(t, 5*time.Second, func() bool {
		snap, apiErr := s.Node("node-mem")
		return apiErr == nil && len(snap.ExitNotices) > 0
	})
	snap, _ := s.Node("node-mem")
	if snap.ExitNotices[0].Hint != ExitHintOOM {
		t.Fatalf("expected remote exit notice Hint=oom, got %+v", snap.ExitNotices[0])
	}
}
