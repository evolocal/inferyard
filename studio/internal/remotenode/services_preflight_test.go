package remotenode

import (
	"context"
	"net"
	"os"
	"strconv"
	"testing"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/preparation"
	"inferyard/internal/supervisor"
	"inferyard/studio/internal/remote"
)

func TestRemoteHostMemoryGateAndParamsValidation(t *testing.T) {
	origHW, origSize := remoteHardwareProfileFn, remoteModelSizeBytesFn
	t.Cleanup(func() {
		remoteHardwareProfileFn = origHW
		remoteModelSizeBytesFn = origSize
	})
	avail := int64(10 * catalog.GiB)
	remoteHardwareProfileFn = func() catalog.HardwareProfile {
		return catalog.HardwareProfile{
			Platform:          "Darwin",
			Backend:           "metal",
			RAMTotalBytes:     16 * catalog.GiB,
			VRAMBytes:         12 * catalog.GiB,
			RAMAvailableBytes: &avail,
		}
	}
	remoteModelSizeBytesFn = func(p string) int64 {
		switch p {
		case "/models/huge.gguf":
			return 24 * catalog.GiB
		case "/models/mid7g.gguf":
			return 7 * catalog.GiB
		default:
			return 0
		}
	}

	rpcErr := checkRemoteHostMemoryGate("/models/huge.gguf", "llama-cpp", 8192, nil, nil, nil, false)
	if rpcErr == nil || rpcErr.Code != "insufficient_memory" || rpcErr.Details["required_gb"] == nil || rpcErr.Details["remaining_gb"] == nil {
		t.Fatalf("expected insufficient_memory RPC error with details, got %+v", rpcErr)
	}
	if ovErr := checkRemoteHostMemoryGate("/models/huge.gguf", "llama-cpp", 8192, nil, nil, nil, true); ovErr != nil {
		t.Fatalf("expected force_memory_override=true allowed, got %+v", ovErr)
	}
	if unkErr := checkRemoteHostMemoryGate("/models/missing.gguf", "llama-cpp", 8192, nil, nil, nil, false); unkErr != nil {
		t.Fatalf("unknown model size must not false-block, got %+v", unkErr)
	}

	parsed, pErr := parseServiceStartParams(map[string]any{"force_memory_override": true})
	if pErr != nil || !parsed.forceMemoryOverride {
		t.Fatalf("parseServiceStartParams force_memory_override failed: parsed=%+v err=%+v", parsed, pErr)
	}
	if _, badErr := parseServiceStartParams(map[string]any{"force_memory_override": "yes"}); badErr == nil {
		t.Fatal("expected non-bool force_memory_override rejected")
	}

	spec, cErr := validateCandidateRunParams(map[string]any{
		"model_path": "/models/huge.gguf", "engine_path": "/engines/llama", "bundles": []any{"zh-core"}, "force_memory_override": true,
	})
	if cErr != nil || !spec.ForceMemoryOverride {
		t.Fatalf("validateCandidateRunParams force_memory_override failed: spec=%+v err=%+v", spec, cErr)
	}

	jm := &JobManager{}
	if gateErr := jm.checkCandidateMemory(candidateRunSpec{ModelPath: "/models/huge.gguf", EngineFamily: "llama-cpp"}); gateErr == nil || gateErr.Code != "insufficient_memory" {
		t.Fatalf("expected JobManager.checkCandidateMemory to reject huge model, got %+v", gateErr)
	}
	if gateErr := jm.checkCandidateMemory(candidateRunSpec{ModelPath: "/models/huge.gguf", EngineFamily: "llama-cpp", ReuseServiceID: "svc-1"}); gateErr != nil {
		t.Fatalf("expected reuse_service_id to bypass memory gate, got %+v", gateErr)
	}
	if gateErr := jm.checkCandidateMemory(candidateRunSpec{ModelPath: "/models/mid7g.gguf", EngineFamily: "llama-cpp", Bundles: []string{"zh-core"}}); gateErr != nil {
		t.Fatalf("7GiB zh-core default context (8192) should pass on 16GiB/10GiB-avail host: %+v", gateErr)
	}
	if gateErr := jm.checkCandidateMemory(candidateRunSpec{ModelPath: "/models/mid7g.gguf", EngineFamily: "llama-cpp", Bundles: []string{"zh-os-ops"}}); gateErr == nil || gateErr.Code != "insufficient_memory" {
		t.Fatalf("7GiB zh-os-ops default context (32768) should reject with insufficient_memory, got %+v", gateErr)
	}
	ctx32k := 32768
	if gateErr := jm.checkCandidateMemory(candidateRunSpec{ModelPath: "/models/mid7g.gguf", EngineFamily: "llama-cpp", Bundles: []string{"zh-core"}, ContextSize: &ctx32k}); gateErr == nil || gateErr.Code != "insufficient_memory" {
		t.Fatalf("explicit 32768 context on zh-core should reject with insufficient_memory, got %+v", gateErr)
	}

	origDisk := remoteDiskFreeBytesFn
	t.Cleanup(func() { remoteDiskFreeBytesFn = origDisk })
	remoteDiskFreeBytesFn = func(string) (int64, error) { return 2 * catalog.GiB, nil }
	if dErr := checkRemoteDownloadDiskSpace(t.TempDir(), 10*catalog.GiB); dErr == nil || dErr.Code != "insufficient_disk_space" {
		t.Fatalf("expected insufficient_disk_space, got %+v", dErr)
	}

	if got := effectiveRemoteReadyTimeout(5*time.Second, true, "/models/huge.gguf"); got != 5*time.Second {
		t.Fatalf("explicit ready timeout must be preserved, got %v", got)
	}
	if got := effectiveRemoteReadyTimeout(0, false, "/models/huge.gguf"); got != supervisor.RecommendedReadyTimeout(24*catalog.GiB) {
		t.Fatalf("dynamic ready timeout = %v, want %v", got, supervisor.RecommendedReadyTimeout(24*catalog.GiB))
	}
}

func TestRemoteServiceOOMCrashClassifiedAsEngineOOM(t *testing.T) {
	stateDir := t.TempDir()
	probeLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate isolated service port base: %v", err)
	}
	portStart := min(probeLn.Addr().(*net.TCPAddr).Port, 65000)
	_ = probeLn.Close()
	t.Setenv("INFERYARD_SERVICE_PORT_START", strconv.Itoa(portStart))
	dbRef := &agentDBRef{stateDir: stateDir}
	defer dbRef.Close()
	receipts := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir, DBRef: dbRef})
	mgr := &ServiceManager{
		stateDir: stateDir, receipts: receipts,
		onEvent:       func(remote.ControlV2Frame) {},
		reservedPorts: map[int]struct{}{}, managed: map[string]*managedService{}, adopted: map[string]context.CancelFunc{},
	}
	defer mgr.Close()

	parsed := parsedServiceStart{serviceID: "svc-oom", readyTimeout: 5 * time.Second, explicitReadyTimeout: true, extraArgs: []string{}}
	svcDir, port, rpcErr := mgr.reserveServiceSlot(parsed)
	if rpcErr != nil {
		t.Fatalf("reserveServiceSlot: %+v", rpcErr)
	}
	plan := servicePlanResult{
		ServePlan: preparation.ServePlan{
			Argv:        []string{os.Args[0], "-test.run=^TestHelperProcess$"},
			Endpoint:    loopbackPortEndpoint(port),
			Environment: map[string]string{"INFERYARD_TEST_HELPER_MODE": "oom"},
			Family:      "vllm",
		},
		Engine: "vllm", EnginePath: os.Args[0],
	}
	if _, rpcErr := mgr.launchPreparedService(parsed, map[string]any{"model_name": "big"}, svcDir, port, plan); rpcErr != nil {
		t.Fatalf("launchPreparedService: %+v", rpcErr)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cur, err := receipts.GetService("svc-oom"); err == nil && cur.Status == "exited" && cur.Crashed {
			if cur.Error != "engine_oom" || cur.ExitHint != "oom" || len(cur.LogTail) == 0 {
				t.Fatalf("expected engine_oom + exit_hint=oom + log_tail, got %+v", cur)
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	cur, err := receipts.GetService("svc-oom")
	t.Fatalf("service did not exit as OOM in time: %+v err=%v", cur, err)
}
