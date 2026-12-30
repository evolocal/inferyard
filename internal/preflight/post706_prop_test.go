package preflight

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/catalog"
	"inferyard/internal/modelguard"
	"pgregory.net/rapid"
)

func drawHardwareProfile(t *rapid.T, prefix string) catalog.HardwareProfile {
	platform := rapid.SampledFrom([]string{"Darwin", "Linux", "Windows"}).Draw(t, prefix+"_plat")
	var backend string
	if platform == "Darwin" {
		backend = rapid.SampledFrom([]string{"metal", "cpu"}).Draw(t, prefix+"_be")
	} else {
		backend = rapid.SampledFrom([]string{"cuda", "hip", "rocm", "cpu"}).Draw(t, prefix+"_be")
	}
	ramGiB := rapid.Int64Range(8, 128).Draw(t, prefix+"_ram")
	vramGiB := rapid.Int64Range(0, 64).Draw(t, prefix+"_vram")
	var diskFree *int64
	if rapid.Bool().Draw(t, prefix+"_has_disk") {
		d := rapid.Int64Range(0, 500).Draw(t, prefix+"_disk") * catalog.GiB
		diskFree = &d
	}
	return catalog.HardwareProfile{
		Platform:      platform,
		Backend:       backend,
		OSVersion:     "15.4",
		RAMTotalBytes: ramGiB * catalog.GiB,
		VRAMBytes:     vramGiB * catalog.GiB,
		DiskFreeBytes: diskFree,
		GPULabel:      "Apple M4 Pro",
	}
}

func TestPropG13HardBlocksNeverOverriddenByFlags(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		hw := HardwareSnapshot{Profile: drawHardwareProfile(t, "hw")}
		modelGiB := rapid.Int64Range(2, 96).Draw(t, "model_gib")
		spec := TargetSpec{
			ModelBytes:     modelGiB * catalog.GiB,
			Mode:           rapid.SampledFrom([]ActionMode{ModeDownload, ModeRun, ModeEval}).Draw(t, "mode"),
			ContextSize:    rapid.SampledFrom([]int64{4096, 8192, 32768}).Draw(t, "ctx"),
			OverrideMemory: rapid.Bool().Draw(t, "override_mem"),
			OverrideUnsafe: rapid.Bool().Draw(t, "override_unsafe"),
		}
		if rapid.Bool().Draw(t, "force_both_overrides") {
			spec.OverrideMemory = true
			spec.OverrideUnsafe = true
		}

		hardKind := rapid.IntRange(0, 2).Draw(t, "hard_kind")
		var wantReason string
		switch hardKind {
		case 0:
			spec.Security = &modelguard.Report{
				Verdict:     modelguard.VerdictBlock,
				CanOverride: false,
				Findings:    []modelguard.Finding{{Code: "advisory", Severity: modelguard.VerdictBlock, AdvisoryID: "ADV-PROP"}},
			}
			wantReason = ReasonSecurityBlocked
		case 1:
			spec.Format = "mlx"
			spec.EngineFamily = "mlx-lm"
			hw.Profile.Platform = rapid.SampledFrom([]string{"Linux", "Windows"}).Draw(t, "non_darwin")
			hw.Profile.Backend = rapid.SampledFrom([]string{"cuda", "rocm", "cpu"}).Draw(t, "non_metal")
			wantReason = ReasonPlatformUnsupported
		default:
			spec.Installed = false
			minDisk := catalog.DefaultMinDiskBytes(spec.ModelBytes)
			shortDisk := rapid.Int64Range(0, max(int64(0), minDisk-1)).Draw(t, "short_disk")
			hw.Profile.DiskFreeBytes = &shortDisk
			wantReason = ReasonInsufficientDisk
		}

		v := Evaluate(spec, hw)
		if v.Level != LevelHardBlock {
			t.Fatalf("hardKind=%d overrideMem=%v overrideUnsafe=%v => level=%s reasons=%v, want hard_block", hardKind, spec.OverrideMemory, spec.OverrideUnsafe, v.Level, v.Reasons)
		}
		if !v.Blocked() || v.CanOverride || v.MemoryOverridden {
			t.Fatalf("hard_block invariant violated: blocked=%v canOverride=%v memOverridden=%v", v.Blocked(), v.CanOverride, v.MemoryOverridden)
		}
		if v.HasAction(ActionForceOverride) {
			t.Fatalf("hard_block must never expose force_override action: %+v", v.Actions)
		}
		if !slices.Contains(v.Reasons, wantReason) {
			t.Fatalf("expected reason %q in %v", wantReason, v.Reasons)
		}
		if hardKind == 0 && v.SecurityOverridden {
			t.Fatalf("non-overridable security block must never set SecurityOverridden=true")
		}
	})
}

func TestPropG13MemorySoftBlockOverrideAndSecurityIsolation(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		ramGiB := rapid.Int64Range(8, 32).Draw(t, "ram_gib")
		vramGiB := rapid.Int64Range(8, ramGiB).Draw(t, "vram_gib")
		diskFree := int64(500) * catalog.GiB
		hw := HardwareSnapshot{
			Profile: catalog.HardwareProfile{
				Platform:      "Darwin",
				Backend:       "metal",
				OSVersion:     "15.4",
				RAMTotalBytes: ramGiB * catalog.GiB,
				VRAMBytes:     vramGiB * catalog.GiB,
				DiskFreeBytes: &diskFree,
				GPULabel:      "Apple M4 Pro",
			},
		}

		modelGiB := ramGiB + rapid.Int64Range(8, 64).Draw(t, "extra_gib")
		mode := rapid.SampledFrom([]ActionMode{ModeDownload, ModeRun, ModeEval}).Draw(t, "mode")
		overrideMem := rapid.Bool().Draw(t, "override_mem")
		overrideUnsafe := rapid.Bool().Draw(t, "override_unsafe")
		secKind := rapid.IntRange(0, 2).Draw(t, "sec_kind")

		var sec *modelguard.Report
		switch secKind {
		case 1:
			sec = &modelguard.Report{
				Verdict:     modelguard.VerdictWarn,
				CanOverride: true,
				Findings:    []modelguard.Finding{{Code: "warn_finding", Severity: modelguard.VerdictWarn}},
			}
		case 2:
			sec = &modelguard.Report{
				Verdict:     modelguard.VerdictBlock,
				CanOverride: true,
				Findings:    []modelguard.Finding{{Code: "unsafe_python", Severity: modelguard.VerdictBlock}},
			}
		}

		v := Evaluate(TargetSpec{
			ModelBytes:     modelGiB * catalog.GiB,
			Format:         "gguf",
			EngineFamily:   "llama-cpp",
			Mode:           mode,
			ContextSize:    8192,
			Security:       sec,
			OverrideMemory: overrideMem,
			OverrideUnsafe: overrideUnsafe,
		}, hw)

		if secKind == 2 && !overrideUnsafe {
			if v.Level != LevelSoftBlock || !v.CanOverride || v.PrimaryReason != ReasonSecurityBlocked || v.SecurityOverridden || v.MemoryOverridden {
				t.Fatalf("overridable security block leaked past OverrideMemory=%v: %+v", overrideMem, v)
			}
			return
		}

		if secKind == 2 && overrideUnsafe && !v.SecurityOverridden {
			t.Fatalf("expected SecurityOverridden=true when OverrideUnsafe=true: %+v", v)
		}

		if !overrideMem {
			if v.Level != LevelSoftBlock || !v.CanOverride || v.PrimaryReason != ReasonInsufficientMemory || v.MemoryOverridden {
				t.Fatalf("expected soft_block insufficient_memory, got %+v", v)
			}
			if !v.HasAction(ActionForceOverride) {
				t.Fatalf("memory soft_block must offer force_override: %+v", v.Actions)
			}
		} else {
			if v.Level != LevelWarn || v.Blocked() || !v.MemoryOverridden {
				t.Fatalf("OverrideMemory=true must downgrade memory soft_block to warn: %+v", v)
			}
			if v.HasAction(ActionForceOverride) {
				t.Fatalf("overridden memory verdict must not still offer force_override: %+v", v.Actions)
			}
			if !slices.Contains(v.Reasons, ReasonMemoryOverridden) {
				t.Fatalf("expected %q in reasons %v", ReasonMemoryOverridden, v.Reasons)
			}
		}

		wantDL := mode == ModeEval || mode == ModeDownload
		if v.HasAction(ActionDownloadOnly) != wantDL {
			t.Fatalf("mode=%s HasAction(download_only)=%v want %v", mode, v.HasAction(ActionDownloadOnly), wantDL)
		}
	})
}

func TestPropG13ActionsBoundedDeduplicatedAndBreakdownConsistent(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		prof := drawHardwareProfile(t, "local")
		var liveFree *int64
		if rapid.Bool().Draw(t, "has_live") {
			lf := rapid.Int64Range(0, 64).Draw(t, "live_gib") * catalog.GiB
			liveFree = &lf
		}
		nRemote := rapid.IntRange(0, 6).Draw(t, "n_remote")
		remotes := make([]RemoteAlternative, nRemote)
		for i := range nRemote {
			nodeID := rapid.SampledFrom([]string{"", "node-a", "node-b", "node-c", "node-d", "node-a"}).Draw(t, "node_id")
			remotes[i] = RemoteAlternative{
				NodeID:   nodeID,
				NodeName: "Node " + nodeID,
				Hardware: drawHardwareProfile(t, fmt.Sprintf("rem_%d", i)),
			}
		}
		hw := HardwareSnapshot{
			Profile:               prof,
			LiveFreeBytes:         liveFree,
			ManagedUsedBytes:      rapid.Int64Range(0, 32).Draw(t, "managed") * catalog.GiB,
			ReclaimableBytes:      rapid.Int64Range(0, 32).Draw(t, "reclaim") * catalog.GiB,
			ReclaimableServiceIDs: rapid.SliceOfN(rapid.SampledFrom([]string{"svc-1", "svc-2"}), 0, 2).Draw(t, "svcs"),
			RemoteAlternatives:    remotes,
		}

		nAlts := rapid.IntRange(0, 8).Draw(t, "n_alts")
		alts := make([]VariantAlternative, nAlts)
		altByID := map[string]VariantAlternative{}
		for i := range nAlts {
			id := rapid.SampledFrom([]string{"", "v1", "v2", "v3", "v4", "v1"}).Draw(t, "alt_id")
			altBytes := rapid.Int64Range(1, 80).Draw(t, "alt_gib") * catalog.GiB
			altDiskOK := prof.DiskFreeBytes == nil || *prof.DiskFreeBytes >= catalog.DefaultMinDiskBytes(altBytes)
			alt := VariantAlternative{
				ID:     id,
				Label:  id,
				Bytes:  altBytes,
				Fit:    rapid.SampledFrom([]string{"optimal", "fits", "tight", "wont_fit", "incompatible", ""}).Draw(t, "alt_fit"),
				DiskOK: altDiskOK,
			}
			alts[i] = alt
			if id != "" {
				if _, exists := altByID[id]; !exists {
					altByID[id] = alt
				}
			}
		}

		ctxSize := rapid.SampledFrom([]int64{0, 2048, 4096, 8192, 32768, 65536, 131072}).Draw(t, "ctx_size")
		minCtxIn := rapid.SampledFrom([]int64{0, 2048, 4096, 8192}).Draw(t, "min_ctx")
		maxCtxIn := rapid.SampledFrom([]int64{0, 8192, 32768, 131072}).Draw(t, "max_ctx")
		spec := TargetSpec{
			ModelBytes:     rapid.Int64Range(0, 96).Draw(t, "model_gib") * catalog.GiB,
			Format:         rapid.SampledFrom([]string{"gguf", "mlx", "ninfer", ""}).Draw(t, "fmt"),
			EngineFamily:   rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "vllm", ""}).Draw(t, "fam"),
			Mode:           rapid.SampledFrom([]ActionMode{"", ModeDownload, ModeRun, ModeEval}).Draw(t, "mode"),
			ContextSize:    ctxSize,
			MinContextSize: minCtxIn,
			MaxContext:     maxCtxIn,
			Installed:      rapid.Bool().Draw(t, "installed"),
			Alternatives:   alts,
			OverrideMemory: rapid.Bool().Draw(t, "ov_mem"),
			OverrideUnsafe: rapid.Bool().Draw(t, "ov_unsafe"),
		}
		if rapid.Bool().Draw(t, "has_sec") {
			spec.Security = &modelguard.Report{
				Verdict:     rapid.SampledFrom([]modelguard.Verdict{modelguard.VerdictPass, modelguard.VerdictWarn, modelguard.VerdictBlock}).Draw(t, "sec_v"),
				CanOverride: rapid.Bool().Draw(t, "sec_can_ov"),
			}
		}

		v := Evaluate(spec, hw)

		switch v.Level {
		case LevelReady, LevelWarn, LevelSoftBlock, LevelHardBlock:
		default:
			t.Fatalf("invalid verdict level %q", v.Level)
		}
		if v.Level == LevelReady {
			if v.PrimaryReason != "" || len(v.Reasons) != 0 {
				t.Fatalf("ready verdict must have empty reasons, got primary=%q reasons=%v", v.PrimaryReason, v.Reasons)
			}
		} else {
			if v.PrimaryReason == "" || !slices.Contains(v.Reasons, v.PrimaryReason) {
				t.Fatalf("non-ready verdict primary=%q not in reasons=%v", v.PrimaryReason, v.Reasons)
			}
		}

		seenReasons := map[string]bool{}
		for _, r := range v.Reasons {
			if seenReasons[r] {
				t.Fatalf("duplicate reason %q in %v", r, v.Reasons)
			}
			seenReasons[r] = true
		}

		seenActions := map[string]bool{}
		variantActions := 0
		nodeActions := 0
		for _, a := range v.Actions {
			key := fmt.Sprintf("%s|%s|%d|%s", a.Kind, a.VariantID, a.ContextSize, a.NodeID)
			if seenActions[key] {
				t.Fatalf("duplicate action key %q in %+v", key, v.Actions)
			}
			seenActions[key] = true
			switch a.Kind {
			case ActionSwitchVariant:
				variantActions++
				if strings.TrimSpace(a.VariantID) == "" {
					t.Fatalf("blank VariantID in switch_variant action: %+v", a)
				}
			case ActionSwitchNode:
				nodeActions++
				if strings.TrimSpace(a.NodeID) == "" {
					t.Fatalf("blank NodeID in switch_node action: %+v", a)
				}
			case ActionLowerContext:
				if a.ContextSize != v.Breakdown.RecommendedContextSize || a.ContextSize >= v.Breakdown.AssumedContextSize {
					t.Fatalf("invalid lower_context action %+v for breakdown %+v", a, v.Breakdown)
				}
			case ActionForceOverride:
				if v.Level == LevelHardBlock || v.MemoryOverridden {
					t.Fatalf("force_override illegal on level=%s memOverridden=%v", v.Level, v.MemoryOverridden)
				}
			}
		}
		if variantActions > 2 {
			t.Fatalf("switch_variant actions exceeded cap 2: got %d (%+v)", variantActions, v.Actions)
		}
		if nodeActions > 2 {
			t.Fatalf("switch_node actions exceeded cap 2: got %d (%+v)", nodeActions, v.Actions)
		}

		if spec.ModelBytes > 0 {
			if v.Breakdown.EstimatedMemBytes != v.Breakdown.WeightsBytes+v.Breakdown.KVBytes || v.Breakdown.EstimatedMemBytes <= 0 {
				t.Fatalf("inconsistent memory breakdown: %+v", v.Breakdown)
			}
		}
		if v.Breakdown.RecommendedContextSize > v.Breakdown.AssumedContextSize || v.Breakdown.RecommendedContextSize <= 0 {
			t.Fatalf("recommended context out of bounds: %+v", v.Breakdown)
		}
	})
}
