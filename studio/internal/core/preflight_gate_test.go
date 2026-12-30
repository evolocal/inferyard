package core

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"inferyard/internal/catalog"
	"inferyard/internal/modelguard"
	"inferyard/internal/preflight"
	"inferyard/studio/internal/inferyard"
)

func testMacSnapshotGB(totalGB, freeGB float64) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{
		"hardware": map[string]any{
			"platform":               "Darwin",
			"os_version":             "15.4",
			"apple_silicon":          true,
			"memory_total_bytes":     int64(totalGB * float64(catalog.GiB)),
			"memory_available_bytes": int64(freeGB * float64(catalog.GiB)),
			"gpu": map[string]any{
				"devices": []map[string]any{{"vendor": "Apple", "name": "Apple M4", "metal_supported": true}},
			},
		},
	})
	return raw
}

func testLinuxCUDASnapshotGB(ramGB, vramGB, diskFreeGB float64) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{
		"hardware": map[string]any{
			"platform":               "Linux",
			"memory_total_bytes":     int64(ramGB * float64(catalog.GiB)),
			"memory_available_bytes": int64(ramGB * 0.85 * float64(catalog.GiB)),
			"models_disk_free_bytes": int64(diskFreeGB * float64(catalog.GiB)),
			"gpu": map[string]any{
				"devices": []map[string]any{{
					"vendor":             "NVIDIA",
					"name":               "NVIDIA RTX 5090",
					"memory_total_bytes": int64(vramGB * float64(catalog.GiB)),
					"memory_free_bytes":  int64(vramGB * 0.9 * float64(catalog.GiB)),
				}},
			},
		},
	})
	return raw
}

func TestEvaluateURLEvalVerdictHardBlocksCannotBeOverridden(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	s.withLock(func() {
		s.deviceGeneration++
		s.device.Snapshot = testMacSnapshotGB(64, 48)
	})
	t.Cleanup(SetTestLocalDiskFreeBytes(func(string) *int64 { return ptr(int64(500 * catalog.GiB)) }))

	advisory := modelguard.Report{
		Verdict: modelguard.VerdictBlock, CanOverride: false,
		Findings: []modelguard.Finding{{Code: "advisory_blocked_repo", Severity: modelguard.VerdictBlock, AdvisoryID: "ADV-1"}},
	}
	ins := testInspectResult(advisory)
	v := s.EvaluateURLEvalVerdict(LocalNodeID, ins, ins.Variants[0], "eval", 8192, true, true)
	if v.Level != preflight.LevelHardBlock || v.CanOverride || v.PrimaryReason != preflight.ReasonSecurityBlocked {
		t.Fatalf("advisory block must stay hard_block even with overrides, got %+v", v)
	}

	insDisk := testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true})
	insDisk.Variants[0].Bytes = 20 * catalog.GiB
	insDisk.Variants[0].DiskOK = false
	vDisk := s.EvaluateURLEvalVerdict(LocalNodeID, insDisk, insDisk.Variants[0], "download", 8192, true, true)
	if vDisk.Level != preflight.LevelHardBlock || vDisk.CanOverride || vDisk.PrimaryReason != preflight.ReasonInsufficientDisk {
		t.Fatalf("insufficient disk must be hard_block even with forceMemory=true, got %+v", vDisk)
	}

	s.withLock(func() {
		s.deviceGeneration++
		s.device.Snapshot = testLinuxCUDASnapshotGB(64, 32, 500)
	})
	insMLX := testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true})
	insMLX.Variants[0].Kind = "directory"
	insMLX.Variants[0].EngineFamily = "mlx-lm"
	insMLX.Engine.Family = "mlx-lm"
	vPlat := s.EvaluateURLEvalVerdict(LocalNodeID, insMLX, insMLX.Variants[0], "run", 8192, true, true)
	if vPlat.Level != preflight.LevelHardBlock || vPlat.CanOverride || vPlat.PrimaryReason != preflight.ReasonPlatformUnsupported {
		t.Fatalf("mlx-lm on Linux must be hard_block platform_unsupported, got %+v", vPlat)
	}
}

func TestEvaluateURLEvalVerdictSoftBlockAlternativesAndRemoteNode(t *testing.T) {
	s := newTestService(t, initTestWorkspace(t))
	s.withLock(func() {
		s.deviceGeneration++
		s.device.Snapshot = testMacSnapshotGB(16, 12)
	})
	t.Cleanup(SetTestLocalDiskFreeBytes(func(string) *int64 { return ptr(int64(500 * catalog.GiB)) }))

	remoteRec := NodeRecord{NodeID: "gpu-big", DisplayName: "Big Rig"}
	s.nodes.mu.Lock()
	s.nodes.records[remoteRec.NodeID] = remoteRec
	s.nodes.runtimes[remoteRec.NodeID] = &RemoteNodeRuntime{
		NodeID: remoteRec.NodeID,
		NodeSnapshot: NodeSnapshot{
			Record:         remoteRec,
			Online:         true,
			DeviceSnapshot: DeviceResponse{Snapshot: testLinuxCUDASnapshotGB(128, 96, 500)},
		},
	}
	s.nodes.mu.Unlock()

	ins := testInspectResult(modelguard.Report{Verdict: modelguard.VerdictPass, CanOverride: true})
	ins.Variants = []inferyard.ModelInspectVariant{
		{
			ID: "q8-huge", Label: "Q8_0", Quantization: "Q8_0", Kind: "gguf", Filename: "huge-q8.gguf",
			PinnedURL: testURLEvalPinnedURL(), Bytes: 40 * catalog.GiB, DiskOK: true, Fit: "wont_fit", EngineFamily: "llama-cpp",
		},
		{
			ID: "q4-small", Label: "Q4_K_M", Quantization: "Q4_K_M", Kind: "gguf", Filename: "small-q4.gguf",
			PinnedURL: testURLEvalPinnedURL(), Bytes: 4 * catalog.GiB, DiskOK: true, Fit: "optimal", EngineFamily: "llama-cpp",
		},
	}

	v := s.EvaluateURLEvalVerdict(LocalNodeID, ins, ins.Variants[0], "eval", 8192, false, false)
	if v.Level != preflight.LevelSoftBlock || !v.CanOverride || v.PrimaryReason != preflight.ReasonInsufficientMemory {
		t.Fatalf("expected soft_block insufficient_memory, got %+v", v)
	}
	if !v.HasAction(preflight.ActionSwitchVariant) {
		t.Fatalf("expected switch_variant action for smaller quant, got actions=%+v", v.Actions)
	}
	if !v.HasAction(preflight.ActionSwitchNode) {
		t.Fatalf("expected switch_node action for Big Rig remote node, got actions=%+v", v.Actions)
	}
	if !v.HasAction(preflight.ActionDownloadOnly) || !v.HasAction(preflight.ActionForceOverride) {
		t.Fatalf("expected download_only and force_override actions, got %+v", v.Actions)
	}

	vOverride := s.EvaluateURLEvalVerdict(LocalNodeID, ins, ins.Variants[0], "eval", 8192, false, true)
	if vOverride.Blocked() || vOverride.Level != preflight.LevelWarn || !vOverride.MemoryOverridden {
		t.Fatalf("expected forceMemory override to produce warn with MemoryOverridden=true, got %+v", vOverride)
	}
}

func TestCheckCandidateMemoryBudgetGatesAndOverrides(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	hugePath := filepath.Join(ws, "models", "huge-70b.gguf")
	engPath := filepath.Join(ws, "engines", "llama-server")
	mustWriteFile(t, hugePath, []byte("x"), 0o600)
	mustWriteFile(t, engPath, []byte("x"), 0o755)
	capAt := now()
	s.withLock(func() {
		s.deviceGeneration++
		s.assetsGen++
		s.device.Snapshot = testMacSnapshotGB(16, 10)
		s.device.CapturedAt = &capAt
		s.assets.Parsed = &inferyard.AssetScan{
			Models: []inferyard.ScannedModel{{
				Path: hugePath, Name: "huge-70b.gguf", Format: "gguf",
				SizeBytes: ptr(int64(36 * catalog.GiB)), Available: true,
			}},
			Engines: []inferyard.ScannedEngine{{
				Path: engPath, Family: "llama-cpp", Version: "b13735",
			}},
		}
	})

	assess, apiErr := s.CheckCandidateMemoryBudget(LocalNodeID, "huge-70b.gguf", "llama-cpp", 8192, false)
	if apiErr == nil || apiErr.Code != "insufficient_memory" {
		t.Fatalf("expected insufficient_memory, got assess=%+v err=%+v", assess, apiErr)
	}
	if apiErr.Details["required_gb"] == nil || apiErr.Details["remaining_gb"] == nil {
		t.Fatalf("expected required_gb and remaining_gb details, got %+v", apiErr.Details)
	}

	assessOv, apiErrOv := s.CheckCandidateMemoryBudget(LocalNodeID, "huge-70b.gguf", "llama-cpp", 8192, true)
	if apiErrOv != nil || !assessOv.Budget.Known {
		t.Fatalf("forceMemory=true must pass candidate budget gate, got assess=%+v err=%+v", assessOv, apiErrOv)
	}

	s.withLock(func() { s.device.Snapshot = nil })
	assessUnk, apiErrUnk := s.CheckCandidateMemoryBudget(LocalNodeID, "huge-70b.gguf", "llama-cpp", 8192, false)
	if apiErrUnk != nil || assessUnk.Budget.Known {
		t.Fatalf("unknown hardware snapshot must not false-block, got assess=%+v err=%+v", assessUnk, apiErrUnk)
	}
}
