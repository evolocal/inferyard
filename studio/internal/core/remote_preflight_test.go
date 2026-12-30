package core

import (
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/modelguard"
	"inferyard/internal/provisioning"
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
	calls := slices.Clone(peer.calls)
	peer.mu.Unlock()
	if slices.Contains(calls, remote.MethodNodeDownloadStart) {
		t.Fatalf("expected no node.download_start RPC when remote disk preflight rejects, got %v", calls)
	}
}

func TestRemoteServiceAndCandidateBenchmarkMemoryGateAndOverride(t *testing.T) {
	s, peer, _ := setupFakeRemoteMemoryNode(t, 16, 200, 30)
	var paramsMu sync.Mutex
	var seenSvcParams map[string]any
	var seenJobParams map[string]any
	peer.mu.Lock()
	peer.handlers[remote.MethodServiceStart] = func(p any) (any, error) {
		raw, _ := json.Marshal(p)
		var decoded map[string]any
		_ = json.Unmarshal(raw, &decoded)
		paramsMu.Lock()
		seenSvcParams = decoded
		paramsMu.Unlock()
		return map[string]any{"service_id": "svc-remote-1", "status": "starting", "port": 48857, "endpoint_url": "http://127.0.0.1:48857"}, nil
	}
	peer.handlers[remote.MethodJobStart] = func(p any) (any, error) {
		raw, _ := json.Marshal(p)
		var decoded map[string]any
		_ = json.Unmarshal(raw, &decoded)
		paramsMu.Lock()
		seenJobParams = decoded
		paramsMu.Unlock()
		return map[string]any{"job_id": "job-remote-1", "status": "starting"}, nil
	}
	peer.mu.Unlock()

	if _, err := s.StartTargetService(t.Context(), "node-mem", StandaloneStartRequest{
		Model: "big.gguf", Engine: "llama-cpp · b13735", ContextSize: 8192,
	}); err == nil || err.Code != "insufficient_memory" {
		t.Fatalf("expected remote service start blocked by insufficient_memory, got %+v", err)
	}
	peer.mu.Lock()
	calls := slices.Clone(peer.calls)
	peer.mu.Unlock()
	if slices.Contains(calls, remote.MethodServiceStart) {
		t.Fatalf("expected no service.start RPC on remote service memory rejection, got %v", calls)
	}

	if _, err := s.StartTargetService(t.Context(), "node-mem", StandaloneStartRequest{
		Model: "big.gguf", Engine: "llama-cpp · b13735", ContextSize: 8192, ForceMemoryOverride: true,
	}); err != nil {
		t.Fatalf("remote service start with ForceMemoryOverride=true failed: %+v", err)
	}
	paramsMu.Lock()
	svcOverride := seenSvcParams["force_memory_override"]
	paramsMu.Unlock()
	if svcOverride != true {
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
	paramsMu.Lock()
	jobOverride := seenJobParams["force_memory_override"]
	paramsMu.Unlock()
	if jobOverride != true {
		t.Fatalf("expected force_memory_override=true forwarded in candidate job RPC params, got %+v", seenJobParams)
	}

	if _, err := s.StartNodeCandidateBenchmark(t.Context(), "node-mem", RemoteCandidateBenchmarkRequest{
		ModelName: "big.gguf", EngineName: "llama-cpp · b13735", Bundles: []string{"zh-core"}, ReuseServiceID: "svc-remote-1",
	}); err != nil {
		t.Fatalf("reusing existing remote service must bypass memory gate, got %+v", err)
	}
}

func TestRemoteCandidateBenchmarkUsesSuiteDefaultContext(t *testing.T) {
	s, _, _ := setupFakeRemoteMemoryNode(t, 16, 200, 9)
	if _, err := s.StartNodeCandidateBenchmark(t.Context(), "node-mem", RemoteCandidateBenchmarkRequest{
		ModelName: "big.gguf", EngineName: "llama-cpp · b13735", Bundles: []string{"zh-core"},
	}); err != nil {
		t.Fatalf("9GiB zh-core default context (8192) should pass on 16GiB host, got %+v", err)
	}
	if _, err := s.StartNodeCandidateBenchmark(t.Context(), "node-mem", RemoteCandidateBenchmarkRequest{
		ModelName: "big.gguf", EngineName: "llama-cpp · b13735", Bundles: []string{"zh-core"}, ContextSize: 32768,
	}); err == nil || err.Code != "insufficient_memory" {
		t.Fatalf("explicit 32768 context must be blocked by insufficient_memory, got %+v", err)
	}
	if _, err := s.StartNodeCandidateBenchmark(t.Context(), "node-mem", RemoteCandidateBenchmarkRequest{
		ModelName: "big.gguf", EngineName: "llama-cpp · b13735", Bundles: []string{"zh-os-ops"},
	}); err == nil || err.Code != "insufficient_memory" {
		t.Fatalf("zh-os-ops default context (32768) must be blocked by insufficient_memory on 16GiB host, got %+v", err)
	}
	if _, err := s.StartNodeCandidateBenchmark(t.Context(), "node-mem", RemoteCandidateBenchmarkRequest{
		ModelName: "big.gguf", EngineName: "llama-cpp · b13735", Bundles: []string{"zh-os-ops"}, ForceMemoryOverride: true,
	}); err != nil {
		t.Fatalf("zh-os-ops with ForceMemoryOverride=true must pass, got %+v", err)
	}
	if _, err := s.StartNodeCandidateBenchmark(t.Context(), "node-mem", RemoteCandidateBenchmarkRequest{
		ModelName: "big.gguf", EngineName: "llama-cpp · b13735", Bundles: []string{"zh-os-ops"}, ReuseServiceID: "svc-remote-1",
	}); err != nil {
		t.Fatalf("zh-os-ops reusing service must bypass memory gate, got %+v", err)
	}
}

func TestRemoteURLEvalRunTracksServiceReadinessAndOOMExit(t *testing.T) {
	t.Run("oom_before_ready_marks_failed", func(t *testing.T) {
		s, peer, hub := setupFakeRemoteMemoryNode(t, 16, 200, 4)
		stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
			r := testInspectResult(modelguard.Report{})
			r.Variants[0].Bytes = 4 << 30
			return r, nil
		})
		peer.mu.Lock()
		peer.handlers[remote.MethodNodeDownloadStart] = func(any) (any, error) {
			return RemoteDownloadTask{TaskID: "dl-remote-oom", Kind: "model", State: "done", OutPath: "/models/big.gguf"}, nil
		}
		peer.mu.Unlock()

		res, err := s.StartURLEval(t.Context(), URLEvalRequest{SourceURL: testURLEvalPinnedURL(), Mode: "run", NodeID: "node-mem"})
		if err != nil {
			t.Fatalf("StartURLEval: %+v", err)
		}
		id := res.DownloadTask.TaskId
		pollUntilCond(t, 5*time.Second, func() bool {
			n, _ := s.Node("node-mem")
			j, _ := s.URLEvalJob(id)
			return len(n.Services) > 0 && n.Services[0].State == "starting" && j.Stage == "starting_service" && j.ServiceID == "svc-remote-1"
		})
		hub.emit(remote.HubEvent{
			Type:      remote.HubEventPeerEvent,
			NodeID:    "node-mem",
			EventName: remote.EventServiceExited,
			Payload:   json.RawMessage(`{"service_id":"svc-remote-1","crashed":true,"status":"exited","exit_code":137,"error":"engine_oom","exit_hint":"oom","model_name":"big.gguf","engine_name":"llama-cpp","log_tail":["CUDA out of memory"]}`),
		})
		pollUntilCond(t, 5*time.Second, func() bool {
			j, ok := s.URLEvalJob(id)
			return ok && isTerminalURLEvalStage(j.Stage)
		})
		j, _ := s.URLEvalJob(id)
		if j.Stage != "failed" || j.Error == nil || j.Error.Code != "engine_oom" || j.Error.Details["exit_hint"] != ExitHintOOM || j.Error.Details["log_tail"] != "CUDA out of memory" {
			t.Fatalf("expected failed engine_oom with exit_hint and log_tail, got job=%+v err=%+v", j, j.Error)
		}
	})

	t.Run("running_transition_marks_done", func(t *testing.T) {
		s, peer, hub := setupFakeRemoteMemoryNode(t, 16, 200, 4)
		stubURLEvalInspect(t, func(provisioning.ModelInspectOptions) (inferyard.ModelInspectResult, error) {
			r := testInspectResult(modelguard.Report{})
			r.Variants[0].Bytes = 4 << 30
			return r, nil
		})
		peer.mu.Lock()
		peer.handlers[remote.MethodNodeDownloadStart] = func(any) (any, error) {
			return RemoteDownloadTask{TaskID: "dl-remote-ok", Kind: "model", State: "done", OutPath: "/models/big.gguf"}, nil
		}
		peer.mu.Unlock()

		res, err := s.StartURLEval(t.Context(), URLEvalRequest{SourceURL: testURLEvalPinnedURL(), Mode: "run", NodeID: "node-mem"})
		if err != nil {
			t.Fatalf("StartURLEval: %+v", err)
		}
		id := res.DownloadTask.TaskId
		pollUntilCond(t, 5*time.Second, func() bool {
			j, ok := s.URLEvalJob(id)
			return ok && j.Stage == "starting_service" && j.ServiceID == "svc-remote-1"
		})
		hub.emit(remote.HubEvent{
			Type:      remote.HubEventPeerEvent,
			NodeID:    "node-mem",
			EventName: remote.EventServiceUpdated,
			Payload:   json.RawMessage(`{"service_id":"svc-remote-1","status":"running","port":48857,"endpoint_url":"http://127.0.0.1:48857"}`),
		})
		pollUntilCond(t, 5*time.Second, func() bool {
			j, ok := s.URLEvalJob(id)
			return ok && isTerminalURLEvalStage(j.Stage)
		})
		j, _ := s.URLEvalJob(id)
		if j.Stage != "done" || j.Error != nil {
			t.Fatalf("expected done without error after running transition, got job=%+v err=%+v", j, j.Error)
		}
	})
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
