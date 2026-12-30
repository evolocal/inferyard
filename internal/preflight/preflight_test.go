package preflight

import (
	"slices"
	"testing"

	"inferyard/internal/catalog"
	"inferyard/internal/modelguard"
)

func i64p(v int64) *int64 { return &v }

func testMac32GB() catalog.HardwareProfile {
	return catalog.HardwareProfile{
		Platform:      "Darwin",
		Backend:       "metal",
		OSVersion:     "15.4",
		RAMTotalBytes: 32 * catalog.GiB,
		VRAMBytes:     24 * catalog.GiB,
		DiskFreeBytes: i64p(120 * catalog.GiB),
		GPULabel:      "Apple M4 Pro",
	}
}

func TestEvaluateReadyAndKVBreakdown(t *testing.T) {
	v := Evaluate(TargetSpec{
		ModelBytes:   8 * catalog.GiB,
		Format:       "gguf",
		EngineFamily: "llama-cpp",
		Mode:         ModeEval,
		ContextSize:  8192,
	}, HardwareSnapshot{Profile: testMac32GB()})
	if v.Level != LevelReady || v.Blocked() || !v.CanOverride || v.PrimaryReason != "" {
		t.Fatalf("expected ready verdict, got %+v", v)
	}
	if v.Breakdown.WeightsBytes <= 0 || v.Breakdown.KVBytes <= 0 || v.Breakdown.EstimatedMemBytes != v.Breakdown.WeightsBytes+v.Breakdown.KVBytes {
		t.Fatalf("unexpected breakdown: %+v", v.Breakdown)
	}
	if v.Breakdown.AssumedContextSize != 8192 || v.Breakdown.RecommendedContextSize != 8192 || !v.Breakdown.DiskOK {
		t.Fatalf("unexpected context/disk breakdown: %+v", v.Breakdown)
	}
}

func TestEvaluateHardBlocksNeverOverridden(t *testing.T) {
	t.Run("non_overridable_security", func(t *testing.T) {
		v := Evaluate(TargetSpec{
			ModelBytes:     4 * catalog.GiB,
			Mode:           ModeDownload,
			OverrideMemory: true,
			OverrideUnsafe: true,
			Security: &modelguard.Report{
				Verdict:     modelguard.VerdictBlock,
				CanOverride: false,
				Findings:    []modelguard.Finding{{Code: "advisory", Severity: modelguard.VerdictBlock, AdvisoryID: "ADV-1"}},
			},
		}, HardwareSnapshot{Profile: testMac32GB()})
		if v.Level != LevelHardBlock || v.CanOverride || v.PrimaryReason != ReasonSecurityBlocked || v.HasAction(ActionForceOverride) {
			t.Fatalf("expected hard_block for non-overridable security, got %+v", v)
		}
	})

	t.Run("insufficient_disk", func(t *testing.T) {
		hw := testMac32GB()
		hw.DiskFreeBytes = i64p(5 * catalog.GiB)
		v := Evaluate(TargetSpec{
			ModelBytes:     10 * catalog.GiB,
			Mode:           ModeDownload,
			OverrideMemory: true,
			Alternatives: []VariantAlternative{
				{ID: "q2", Label: "Q2_K", Bytes: 2 * catalog.GiB, Fit: "optimal", DiskOK: true},
			},
		}, HardwareSnapshot{Profile: hw})
		if v.Level != LevelHardBlock || v.CanOverride || v.PrimaryReason != ReasonInsufficientDisk || v.Breakdown.DiskOK {
			t.Fatalf("expected hard_block for insufficient disk, got %+v", v)
		}
		if !v.HasAction(ActionSwitchVariant) || v.HasAction(ActionForceOverride) {
			t.Fatalf("expected switch_variant without force_override, got %+v", v.Actions)
		}
	})

	t.Run("incompatible_platform", func(t *testing.T) {
		linuxHW := catalog.HardwareProfile{
			Platform:      "Linux",
			Backend:       "cuda",
			RAMTotalBytes: 64 * catalog.GiB,
			VRAMBytes:     24 * catalog.GiB,
			DiskFreeBytes: i64p(200 * catalog.GiB),
		}
		v := Evaluate(TargetSpec{
			ModelBytes:     4 * catalog.GiB,
			EngineFamily:   "mlx-lm",
			Format:         "mlx",
			Mode:           ModeRun,
			OverrideMemory: true,
		}, HardwareSnapshot{Profile: linuxHW})
		if v.Level != LevelHardBlock || v.CanOverride || v.PrimaryReason != ReasonPlatformUnsupported {
			t.Fatalf("expected hard_block for mlx on Linux, got %+v", v)
		}
	})

	t.Run("memory_override_does_not_bypass_hard_block", func(t *testing.T) {
		hw := testMac32GB()
		hw.DiskFreeBytes = i64p(1 * catalog.GiB)
		v := Evaluate(TargetSpec{
			ModelBytes:     40 * catalog.GiB,
			Mode:           ModeEval,
			OverrideMemory: true,
		}, HardwareSnapshot{Profile: hw})
		if v.Level != LevelHardBlock || v.CanOverride || v.MemoryOverridden {
			t.Fatalf("hard_block must win over memory_override, got %+v", v)
		}
	})
}

func TestEvaluateMemorySoftBlockActionsAndOverride(t *testing.T) {
	spec := TargetSpec{
		ModelBytes:   28 * catalog.GiB,
		Format:       "gguf",
		EngineFamily: "llama-cpp",
		Mode:         ModeEval,
		ContextSize:  8192,
		Alternatives: []VariantAlternative{
			{ID: "q4", Label: "Q4_K_M", Quantization: "Q4_K_M", Bytes: 12 * catalog.GiB, Fit: "fits", DiskOK: true},
			{ID: "q8", Label: "Q8_0", Quantization: "Q8_0", Bytes: 24 * catalog.GiB, Fit: "wont_fit", DiskOK: true},
		},
	}
	hw := HardwareSnapshot{
		Profile: testMac32GB(),
		RemoteAlternatives: []RemoteAlternative{
			{
				NodeID:   "node-64g",
				NodeName: "Mac Studio 64G",
				Hardware: catalog.HardwareProfile{
					Platform:      "Darwin",
					Backend:       "metal",
					RAMTotalBytes: 64 * catalog.GiB,
					VRAMBytes:     48 * catalog.GiB,
					DiskFreeBytes: i64p(200 * catalog.GiB),
				},
			},
		},
	}

	v := Evaluate(spec, hw)
	if v.Level != LevelSoftBlock || !v.CanOverride || v.PrimaryReason != ReasonInsufficientMemory || v.MemoryOverridden {
		t.Fatalf("expected soft_block insufficient_memory, got %+v", v)
	}
	for _, kind := range []ActionKind{ActionSwitchVariant, ActionSwitchNode, ActionDownloadOnly, ActionForceOverride} {
		if !v.HasAction(kind) {
			t.Fatalf("expected action %s in %+v", kind, v.Actions)
		}
	}
	for _, a := range v.Actions {
		if a.Kind == ActionSwitchVariant && a.VariantID != "q4" {
			t.Fatalf("expected only fitting q4 variant action, got %+v", a)
		}
		if a.Kind == ActionSwitchNode && a.NodeID != "node-64g" {
			t.Fatalf("expected remote node-64g action, got %+v", a)
		}
	}

	spec.OverrideMemory = true
	ov := Evaluate(spec, hw)
	if ov.Level != LevelWarn || !ov.MemoryOverridden || ov.Blocked() {
		t.Fatalf("expected OverrideMemory to downgrade soft_block to warn with MemoryOverridden=true, got %+v", ov)
	}
}

func TestEvaluateContextTooLargeAndLiveMemoryWarn(t *testing.T) {
	t.Run("context_too_large_suggests_lower_context", func(t *testing.T) {
		qwen32B := catalog.ModelKVArch{BlockCount: 64, KVHeadCount: 8, HeadDim: 128}
		v := Evaluate(TargetSpec{
			ModelBytes:   16 * catalog.GiB,
			KVArch:       qwen32B,
			Format:       "gguf",
			EngineFamily: "llama-cpp",
			Mode:         ModeRun,
			ContextSize:  65536,
		}, HardwareSnapshot{Profile: testMac32GB()})
		if v.Level != LevelWarn || v.PrimaryReason != ReasonContextTooLarge {
			t.Fatalf("expected warn context_too_large, got %+v", v)
		}
		if !v.HasAction(ActionLowerContext) || v.Breakdown.RecommendedContextSize >= 65536 || v.Breakdown.RecommendedContextSize < DefaultMinContext {
			t.Fatalf("expected lower_context recommendation, got breakdown=%+v actions=%+v", v.Breakdown, v.Actions)
		}
	})

	t.Run("live_memory_insufficient_suggests_stop_services", func(t *testing.T) {
		v := Evaluate(TargetSpec{
			ModelBytes:   10 * catalog.GiB,
			Format:       "gguf",
			EngineFamily: "llama-cpp",
			Mode:         ModeRun,
			ContextSize:  8192,
		}, HardwareSnapshot{
			Profile:               testMac32GB(),
			LiveFreeBytes:         i64p(6 * catalog.GiB),
			ManagedUsedBytes:      10 * catalog.GiB,
			ReclaimableBytes:      10 * catalog.GiB,
			ReclaimableServiceIDs: []string{"svc-1", "svc-2"},
		})
		if v.Level != LevelWarn || v.PrimaryReason != ReasonInsufficientLiveMemory {
			t.Fatalf("expected warn insufficient_live_memory, got %+v", v)
		}
		if !v.HasAction(ActionStopServices) {
			t.Fatalf("expected stop_services action, got %+v", v.Actions)
		}
	})
}

func TestEvaluateOverridableSecurityNotBypassedByMemoryOverride(t *testing.T) {
	v := Evaluate(TargetSpec{
		ModelBytes:     28 * catalog.GiB,
		Mode:           ModeEval,
		OverrideMemory: true,
		OverrideUnsafe: false,
		Security: &modelguard.Report{
			Verdict:     modelguard.VerdictBlock,
			CanOverride: true,
			Findings:    []modelguard.Finding{{Code: "unsafe_python", Severity: modelguard.VerdictBlock}},
		},
	}, HardwareSnapshot{Profile: testMac32GB()})
	if v.Level != LevelSoftBlock || v.PrimaryReason != ReasonSecurityBlocked || v.SecurityOverridden {
		t.Fatalf("OverrideMemory must not bypass overridable security block, got %+v", v)
	}
}

func TestEvaluateContextTooLargeWithOverrideMemoryAndLivePressure(t *testing.T) {
	qwen32B := catalog.ModelKVArch{BlockCount: 64, KVHeadCount: 8, HeadDim: 128}
	v := Evaluate(TargetSpec{
		ModelBytes:     16 * catalog.GiB,
		KVArch:         qwen32B,
		Format:         "gguf",
		EngineFamily:   "llama-cpp",
		Mode:           ModeRun,
		ContextSize:    65536,
		OverrideMemory: true,
	}, HardwareSnapshot{
		Profile:               testMac32GB(),
		LiveFreeBytes:         i64p(8 * catalog.GiB),
		ReclaimableBytes:      6 * catalog.GiB,
		ReclaimableServiceIDs: []string{"svc-1"},
	})
	if v.Level != LevelWarn || !v.MemoryOverridden || !slices.Contains(v.Reasons, ReasonMemoryOverridden) || !slices.Contains(v.Reasons, ReasonContextTooLarge) || !slices.Contains(v.Reasons, ReasonInsufficientLiveMemory) {
		t.Fatalf("unexpected context-too-large override verdict: %+v", v)
	}
	if !v.HasAction(ActionLowerContext) || !v.HasAction(ActionStopServices) {
		t.Fatalf("expected lower_context and stop_services actions, got %+v", v.Actions)
	}
}
