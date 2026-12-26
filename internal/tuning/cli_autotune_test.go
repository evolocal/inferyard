package tuning

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func cliArmNames(arms []AutoTunePlanArm) []string {
	out := make([]string, 0, len(arms))
	for _, a := range arms {
		out = append(out, a.Name)
	}
	return out
}

func cliSkipReason(skipped []AutoTunePlanSkipped, name string) string {
	for _, s := range skipped {
		if s.Name == name {
			return s.Reason
		}
	}
	return ""
}

func TestCLITuneRegistryAndGoalRejection(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)

	if _, err := PlanCLITune(context.Background(), CLITuneRequest{Family: "omlx", ModelPath: "/tmp/m"}); err == nil {
		t.Fatal("expected PlanCLITune(omlx) to return error")
	}
	if _, err := PlanCLITune(context.Background(), CLITuneRequest{Family: "nonexistent", ModelPath: "/tmp/m"}); err == nil {
		t.Fatal("expected PlanCLITune(nonexistent) to return error")
	}

	cases := []struct {
		family string
		facts  any
	}{
		{"llama-cpp", &LlamaModelFacts{ModelPath: "/m.gguf", ModelName: "M", Backend: "cuda", System: "Linux", NumCPU: 8, TotalRAMBytes: 32 * GiB}},
		{"llama.cpp", &LlamaModelFacts{ModelPath: "/m.gguf", ModelName: "M", Backend: "metal", System: "Darwin", NumCPU: 8, TotalRAMBytes: 32 * GiB}},
		{"mlx-lm", &MLXModelFacts{ModelPath: "/m", ModelName: "M", TotalRAMBytes: 32 * GiB}},
		{"mlx", &MLXModelFacts{ModelPath: "/m", ModelName: "M", TotalRAMBytes: 32 * GiB}},
		{"vllm", &VLLMModelFacts{ModelPath: "/m", ModelName: "M", Backend: "cuda", System: "Linux", TotalRAMBytes: 32 * GiB}},
		{"vllm-metal", &VLLMModelFacts{ModelPath: "/m", ModelName: "M", Backend: "metal", System: "Darwin", TotalRAMBytes: 32 * GiB}},
	}

	for _, tc := range cases {
		for _, badGoal := range []string{"room:10240", "room:512", "balanced"} {
			if _, err := PlanCLITune(context.Background(), CLITuneRequest{
				Family:        tc.family,
				ModelPath:     "/tmp/model",
				FactsOverride: tc.facts,
				Options:       AutoTuneOptions{Goal: badGoal},
			}); err == nil {
				t.Errorf("PlanCLITune(%s, %q): expected error, got nil", tc.family, badGoal)
			}
			res, err := RunCLITune(context.Background(), CLITuneRequest{
				Family:        tc.family,
				ModelPath:     "/tmp/model",
				FactsOverride: tc.facts,
				Options:       AutoTuneOptions{Goal: badGoal},
				ProbeFn: func(_ context.Context, _ CLITuneRequest, _ string, _ map[string]any, _ int) (CLITuneProbeResult, error) {
					t.Fatalf("ProbeFn must not run for invalid goal %q (%s)", badGoal, tc.family)
					return CLITuneProbeResult{}, nil
				},
			}, nil)
			if err == nil || res.Outcome != "failed" {
				t.Errorf("RunCLITune(%s, %q): got res=%+v err=%v, want failed+err", tc.family, badGoal, res, err)
			}
		}
	}
}

func TestLlamaInspectPlanSanitizeAndThoroughRun(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)

	// 1. InspectLlamaModelFacts follows symlinks across split GGUF parts.
	tmp := t.TempDir()
	blobs := filepath.Join(tmp, "blobs")
	if err := os.MkdirAll(blobs, 0o755); err != nil {
		t.Fatal(err)
	}
	raw1 := buildTestGGUF(t, []testGGUFKV{
		{"general.name", 8, "Llama-3-8B"},
		{"general.architecture", 8, "llama"},
	})
	blob1 := filepath.Join(blobs, "part1.bin")
	blob2 := filepath.Join(blobs, "part2.bin")
	if err := os.WriteFile(blob1, raw1, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blob2, make([]byte, 8192), 0o644); err != nil {
		t.Fatal(err)
	}
	link1 := filepath.Join(tmp, "Llama3-Q4-00001-of-00002.gguf")
	link2 := filepath.Join(tmp, "Llama3-Q4-00002-of-00002.gguf")
	if err := os.Symlink(blob1, link1); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
	} else {
		if err := os.Symlink(blob2, link2); err != nil {
			t.Fatal(err)
		}
		facts, err := InspectLlamaModelFacts(link1, "cuda", "Linux", []string{"-md", "/models/draft.gguf"})
		if err != nil {
			t.Fatalf("InspectLlamaModelFacts: %v", err)
		}
		if facts.ModelName != "Llama-3-8B" || facts.Arch != "llama" || facts.Backend != "cuda" || !facts.HasDraftModel {
			t.Fatalf("unexpected llama facts: %+v", facts)
		}
		if wantSize := int64(len(raw1)) + 8192; facts.ModelSizeBytes != wantSize {
			t.Fatalf("ModelSizeBytes = %d, want %d", facts.ModelSizeBytes, wantSize)
		}
	}

	// 2. PlanCLITune thorough + quick + room + CPU/low-RAM constraints.
	gpuFacts := LlamaModelFacts{
		ModelPath:      "/models/llama3-8b.gguf",
		ModelName:      "Llama-3-8B",
		Arch:           "llama",
		ModelSizeBytes: 5 * GiB,
		Backend:        "cuda",
		System:         "Linux",
		NumCPU:         12,
		TotalRAMBytes:  64 * GiB,
	}
	thoroughPlan, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "llama-cpp",
		ModelPath:     gpuFacts.ModelPath,
		FactsOverride: &gpuFacts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowLossy: true},
	})
	if err != nil || !thoroughPlan.Supported {
		t.Fatalf("llama thoroughPlan failed: plan=%+v err=%v", thoroughPlan, err)
	}
	wantAll := []string{"flash_attn_on", "batch_2048", "ubatch_1024", "threads_perf", "no_mmap", "kv_q8_0", "kv_q4_0"}
	if !slices.Equal(cliArmNames(thoroughPlan.Try), wantAll) {
		t.Fatalf("llama thorough arms = %v, want %v", cliArmNames(thoroughPlan.Try), wantAll)
	}
	for _, arm := range thoroughPlan.Try {
		if arm.Name == "threads_perf" && arm.Value != "6" {
			t.Fatalf("threads_perf value = %v, want 6 for 12 CPUs", arm.Value)
		}
	}

	quickPlan, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "llama-cpp",
		ModelPath:     gpuFacts.ModelPath,
		FactsOverride: &gpuFacts,
		Options:       AutoTuneOptions{Mode: "quick", Goal: "speed", AllowLossy: true},
	})
	if err != nil || len(quickPlan.Try) != cliQuickMaxArms {
		t.Fatalf("llama quickPlan len = %d (%v), err=%v", len(quickPlan.Try), cliArmNames(quickPlan.Try), err)
	}

	cpuLowRAM := LlamaModelFacts{
		ModelPath:      "/models/big.gguf",
		ModelName:      "Big-70B",
		ModelSizeBytes: 28 * GiB,
		Backend:        "cpu",
		System:         "Linux",
		NumCPU:         2,
		TotalRAMBytes:  32 * GiB, // < 28 + 12 GiB
	}
	cpuPlan, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "llama-cpp",
		ModelPath:     cpuLowRAM.ModelPath,
		FactsOverride: &cpuLowRAM,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowLossy: false},
	})
	if err != nil {
		t.Fatalf("cpuPlan: %v", err)
	}
	if !slices.Equal(cliArmNames(cpuPlan.Try), []string{"flash_attn_on", "batch_2048"}) {
		t.Fatalf("cpuPlan arms = %v, want [flash_attn_on batch_2048]", cliArmNames(cpuPlan.Try))
	}
	if got := cliSkipReason(cpuPlan.Skipped, "ubatch_1024"); got != "GPU prefill micro-batch optimization" {
		t.Fatalf("ubatch_1024 skip = %q", got)
	}
	if got := cliSkipReason(cpuPlan.Skipped, "threads_perf"); got != "few CPU cores" {
		t.Fatalf("threads_perf skip = %q", got)
	}
	if got := cliSkipReason(cpuPlan.Skipped, "no_mmap"); got != "insufficient RAM to preload full model" {
		t.Fatalf("no_mmap skip = %q", got)
	}
	if got := cliSkipReason(cpuPlan.Skipped, "kv_q8_0"); got != "requires Allow quantized tuning" {
		t.Fatalf("kv_q8_0 skip = %q", got)
	}

	roomPlan, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "llama-cpp",
		ModelPath:     gpuFacts.ModelPath,
		FactsOverride: &gpuFacts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "room", AllowLossy: true},
	})
	if err != nil {
		t.Fatalf("roomPlan: %v", err)
	}
	if !slices.Equal(cliArmNames(roomPlan.Try), []string{"flash_attn_on", "threads_perf", "kv_q8_0", "kv_q4_0"}) {
		t.Fatalf("roomPlan arms = %v", cliArmNames(roomPlan.Try))
	}

	// 3. SanitizeLlamaTuneOverlay accepts short/long flags and rejects forbidden flags/paths.
	goodOv, err := SanitizeLlamaTuneOverlay(AutoTuneOverlay{
		Source:      "llama_cpp_auto",
		AnswerClass: "quality",
		Args:        map[string]any{"-fa": "on", "-ctk": "q8_0", "-ctv": "q8_0", "-b": "2048", "--no-mmap": true},
	})
	if err != nil || goodOv.Args["-fa"] != "on" || goodOv.Args["-ctk"] != "q8_0" {
		t.Fatalf("valid llama overlay rejected: %+v err=%v", goodOv, err)
	}
	for _, bad := range []AutoTuneOverlay{
		{Source: "splash_auto"},
		{Args: map[string]any{"-m": "model.gguf"}},
		{Args: map[string]any{"--model": "model.gguf"}},
		{Args: map[string]any{"-c": 8192}},
		{Args: map[string]any{"--ctx-size": 8192}},
		{Args: map[string]any{"--host": "0.0.0.0"}},
		{Args: map[string]any{"--port": 8080}},
		{Args: map[string]any{"--alias": "x"}},
		{Args: map[string]any{"--api-key": "secret"}},
		{Args: map[string]any{"--ssl-key-file": "k"}},
		{Args: map[string]any{"--ssl-cert-file": "c"}},
		{Args: map[string]any{"--log-file": "log"}},
		{Args: map[string]any{"-md": "draft"}},
		{Args: map[string]any{"--model-draft": "draft"}},
		{Args: map[string]any{"--ple": "x"}},
		{Args: map[string]any{"--metrics": true}},
		{Args: map[string]any{"--no-context-shift": true}},
		{Args: map[string]any{"-np": 2}},
		{Args: map[string]any{"--parallel": 2}},
		{Args: map[string]any{"-fa": "/etc/passwd"}},
	} {
		if _, err := SanitizeLlamaTuneOverlay(bad); err == nil {
			t.Errorf("expected SanitizeLlamaTuneOverlay to reject %+v", bad)
		}
	}

	// 4. Thorough RunCLITune combines multi-flag kv_q8_0 + batch_2048 cleanly and runs ABBA.
	var seenCalls []string
	res, err := RunCLITune(context.Background(), CLITuneRequest{
		Family:        "llama-cpp",
		ModelPath:     gpuFacts.ModelPath,
		FactsOverride: &gpuFacts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowLossy: true},
		ProbeFn: func(_ context.Context, _ CLITuneRequest, armName string, armArgs map[string]any, _ int) (CLITuneProbeResult, error) {
			seenCalls = append(seenCalls, armName)
			switch armName {
			case "baseline", "abba_base_1", "abba_base_2":
				return CLITuneProbeResult{DecodeTokS: 60.0, DecodeSamples: []float64{59.8, 60.0, 60.2}, PeakMemoryMiB: 8000}, nil
			case "flash_attn_on":
				return CLITuneProbeResult{DecodeTokS: 63.0, DecodeSamples: []float64{62.8, 63.0, 63.2}, PeakMemoryMiB: 7800}, nil
			case "batch_2048":
				return CLITuneProbeResult{DecodeTokS: 64.0, DecodeSamples: []float64{63.8, 64.0, 64.2}, PeakMemoryMiB: 8100}, nil
			case "kv_q8_0":
				if armArgs["-fa"] != "on" || armArgs["-ctk"] != "q8_0" || armArgs["-ctv"] != "q8_0" {
					t.Fatalf("kv_q8_0 missing coordinated flags: %+v", armArgs)
				}
				return CLITuneProbeResult{DecodeTokS: 68.0, DecodeSamples: []float64{67.8, 68.0, 68.2}, PeakMemoryMiB: 7200}, nil
			case "combination", "abba_cand_1", "abba_cand_2":
				if armArgs["-fa"] == "on" && armArgs["-ctk"] == "q8_0" && armArgs["-ctv"] == "q8_0" && armArgs["-b"] == "2048" {
					return CLITuneProbeResult{DecodeTokS: 72.0, DecodeSamples: []float64{71.8, 72.0, 72.2}, PeakMemoryMiB: 7300}, nil
				}
				return CLITuneProbeResult{DecodeTokS: 68.0, PeakMemoryMiB: 7200}, nil
			default:
				return CLITuneProbeResult{DecodeTokS: 60.1, PeakMemoryMiB: 8000}, nil
			}
		},
	}, nil)
	if err != nil {
		t.Fatalf("RunCLITune(llama-cpp): %v", err)
	}
	if res.Outcome != "tuned" || res.Overlay.Source != "llama_cpp_auto" || res.AnswerClass != "quality" {
		t.Fatalf("unexpected llama thorough result: %+v", res)
	}
	if res.Overlay.Args["-fa"] != "on" || res.Overlay.Args["-ctk"] != "q8_0" || res.Overlay.Args["-ctv"] != "q8_0" || res.Overlay.Args["-b"] != "2048" {
		t.Fatalf("expected combined llama args, got %+v", res.Overlay.Args)
	}
	if !slices.Contains(seenCalls, "combination") {
		t.Fatalf("expected combination probe, calls=%v", seenCalls)
	}

	// 5. All-arms-failed and ABBA error propagation.
	allFail, allErr := RunCLITune(context.Background(), CLITuneRequest{
		Family:        "llama-cpp",
		ModelPath:     gpuFacts.ModelPath,
		FactsOverride: &gpuFacts,
		Options:       AutoTuneOptions{Mode: "quick", Goal: "speed"},
		ProbeFn: func(_ context.Context, _ CLITuneRequest, armName string, _ map[string]any, _ int) (CLITuneProbeResult, error) {
			if armName == "baseline" {
				return CLITuneProbeResult{DecodeTokS: 60.0}, nil
			}
			return CLITuneProbeResult{}, errors.New("probe crash")
		},
	}, nil)
	if allErr == nil || allFail.Outcome != "failed" || allFail.ErrorCode != "llama_cpp_tune_all_arms_failed" {
		t.Fatalf("all-arms-failed mismatch: res=%+v err=%v", allFail, allErr)
	}

	abbaFail, abbaErr := RunCLITune(context.Background(), CLITuneRequest{
		Family:        "llama-cpp",
		ModelPath:     gpuFacts.ModelPath,
		FactsOverride: &gpuFacts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed"},
		ProbeFn: func(_ context.Context, _ CLITuneRequest, armName string, armArgs map[string]any, _ int) (CLITuneProbeResult, error) {
			if armName == "abba_cand_2" {
				return CLITuneProbeResult{}, errors.New("abba failed")
			}
			if len(armArgs) == 0 {
				return CLITuneProbeResult{DecodeTokS: 60.0}, nil
			}
			return CLITuneProbeResult{DecodeTokS: 68.0}, nil
		},
	}, nil)
	if abbaErr == nil || abbaFail.Outcome != "failed" || abbaFail.ErrorCode != "llama_cpp_tune_confirmation_failed" {
		t.Fatalf("abba-fail mismatch: res=%+v err=%v", abbaFail, abbaErr)
	}
}

func TestMLXInspectPlanSanitize(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)

	// 1. InspectMLXModelFacts follows symlinks and detects recurrent/hybrid state.
	tmp := t.TempDir()
	blobs := filepath.Join(tmp, "blobs")
	mlxDir := filepath.Join(tmp, "Qwen3.5-Hybrid-4bit")
	if err := os.MkdirAll(blobs, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mlxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mlxDir, "config.json"), []byte(`{
		"model_type": "qwen3_5",
		"layer_types": ["linear_attention", "full_attention"]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sfBlob := filepath.Join(blobs, "weights.bin")
	if err := os.WriteFile(sfBlob, make([]byte, 16384), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sfBlob, filepath.Join(mlxDir, "model.safetensors")); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
	} else {
		facts, err := InspectMLXModelFacts(mlxDir)
		if err != nil {
			t.Fatalf("InspectMLXModelFacts: %v", err)
		}
		if !facts.HasRecurrentState || facts.ModelSizeBytes != 16384 || facts.Arch != "qwen3_5" {
			t.Fatalf("unexpected MLX facts: %+v", facts)
		}
	}

	// 2. PlanCLITune dense model: thorough includes all 7 arms, quick defers g32 + delayed, context clamped to 32768.
	dense := MLXModelFacts{
		ModelPath:      "/models/Llama-3-8B-4bit",
		ModelName:      "Llama-3-8B-4bit",
		Arch:           "llama",
		ModelSizeBytes: 5 * GiB,
		TotalRAMBytes:  32 * GiB,
	}
	thorough, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "mlx-lm",
		ModelPath:     dense.ModelPath,
		ContextSize:   65536,
		FactsOverride: &dense,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowLossy: true},
	})
	if err != nil || !thorough.Supported {
		t.Fatalf("mlx thorough plan failed: %+v err=%v", thorough, err)
	}
	wantAll := []string{"prefill_step_512", "prefill_step_2048", "prefill_step_4096", "kv_bits_8", "kv_bits_4", "kv_bits_8_g32", "kv_bits_8_delayed"}
	if !slices.Equal(cliArmNames(thorough.Try), wantAll) {
		t.Fatalf("mlx thorough arms = %v, want %v", cliArmNames(thorough.Try), wantAll)
	}
	if effCtx, _ := thorough.RawPlan["effective_context"].(int); effCtx != 32768 {
		t.Fatalf("effective_context = %v, want 32768 clamp", thorough.RawPlan["effective_context"])
	}

	quick, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "mlx-lm",
		ModelPath:     dense.ModelPath,
		FactsOverride: &dense,
		Options:       AutoTuneOptions{Mode: "quick", Goal: "speed", AllowLossy: true},
	})
	if err != nil || len(quick.Try) != cliQuickMaxArms {
		t.Fatalf("mlx quick plan len = %d (%v), err=%v", len(quick.Try), cliArmNames(quick.Try), err)
	}
	if cliSkipReason(quick.Skipped, "kv_bits_8_g32") == "" || cliSkipReason(quick.Skipped, "kv_bits_8_delayed") == "" {
		t.Fatalf("expected thorough-priority KV arms deferred in quick mode: skipped=%+v", quick.Skipped)
	}

	// 3. Recurrent/hybrid model skips all --kv-bits arms even with AllowLossy=true.
	hybrid := dense
	hybrid.HasRecurrentState = true
	hybridPlan, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "mlx-lm",
		ModelPath:     hybrid.ModelPath,
		FactsOverride: &hybrid,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowLossy: true},
	})
	if err != nil {
		t.Fatalf("hybridPlan: %v", err)
	}
	if !slices.Equal(cliArmNames(hybridPlan.Try), []string{"prefill_step_512", "prefill_step_2048", "prefill_step_4096"}) {
		t.Fatalf("hybridPlan arms = %v", cliArmNames(hybridPlan.Try))
	}
	if got := cliSkipReason(hybridPlan.Skipped, "kv_bits_8"); got != "recurrent/hybrid cache does not support --kv-bits" {
		t.Fatalf("hybrid kv_bits_8 skip = %q", got)
	}

	// 4. Room goal skips 2048/4096 prefill arms.
	roomPlan, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "mlx-lm",
		ModelPath:     dense.ModelPath,
		FactsOverride: &dense,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "room", AllowLossy: true},
	})
	if err != nil {
		t.Fatalf("mlx roomPlan: %v", err)
	}
	if slices.Contains(cliArmNames(roomPlan.Try), "prefill_step_2048") || slices.Contains(cliArmNames(roomPlan.Try), "prefill_step_4096") {
		t.Fatalf("mlx roomPlan included high prefill step arms: %v", cliArmNames(roomPlan.Try))
	}

	// 5. SanitizeMLXTuneOverlay enforces strict 5-flag formal MLX whitelist.
	if _, err := SanitizeMLXTuneOverlay(AutoTuneOverlay{
		Source: "mlx_lm_auto",
		Args:   map[string]any{"--kv-bits": "8", "--kv-group-size": "64", "--prefill-step-size": "2048"},
	}); err != nil {
		t.Fatalf("valid MLX overlay rejected: %v", err)
	}
	for _, bad := range []AutoTuneOverlay{
		{Source: "vllm_auto"},
		{Args: map[string]any{"--model": "foo"}},
		{Args: map[string]any{"--kv-bits": "6"}},
		{Args: map[string]any{"--kv-group-size": "64"}},
		{Args: map[string]any{"--kv-bits": "8", "--max-kv-size": "4096"}},
		{Args: map[string]any{"--prefill-step-size": true}},
		{Args: map[string]any{"--unknown-flag": "1"}},
	} {
		if _, err := SanitizeMLXTuneOverlay(bad); err == nil {
			t.Errorf("expected SanitizeMLXTuneOverlay to reject %+v", bad)
		}
	}
}

func TestVLLMInspectPlanSanitize(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)

	// 1. CUDA speed + AllowLossy: thorough has 6 arms, quick caps at 5 deferring gpu_mem_95.
	cudaFacts := VLLMModelFacts{
		ModelPath:      "/models/Qwen3-8B",
		ModelName:      "Qwen3-8B",
		Arch:           "qwen3",
		ModelSizeBytes: 5 * GiB,
		Backend:        "cuda",
		System:         "Linux",
		TotalRAMBytes:  64 * GiB,
		GPUVRAMBytes:   24 * GiB,
	}
	thorough, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "vllm",
		ModelPath:     cudaFacts.ModelPath,
		FactsOverride: &cudaFacts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowLossy: true},
	})
	if err != nil || !thorough.Supported {
		t.Fatalf("vllm thorough plan failed: %+v err=%v", thorough, err)
	}
	wantAll := []string{"gpu_mem_85", "gpu_mem_90", "gpu_mem_95", "chunked_prefill", "max_batched_8192", "kv_fp8"}
	if !slices.Equal(cliArmNames(thorough.Try), wantAll) {
		t.Fatalf("vllm thorough arms = %v, want %v", cliArmNames(thorough.Try), wantAll)
	}
	if got := cliSkipReason(thorough.Skipped, "gpu_mem_30"); got != "low VRAM cap (goal is speed)" {
		t.Fatalf("gpu_mem_30 skip = %q", got)
	}

	quick, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "vllm",
		ModelPath:     cudaFacts.ModelPath,
		FactsOverride: &cudaFacts,
		Options:       AutoTuneOptions{Mode: "quick", Goal: "speed", AllowLossy: true},
	})
	if err != nil || len(quick.Try) != cliQuickMaxArms {
		t.Fatalf("vllm quick plan len = %d (%v), err=%v", len(quick.Try), cliArmNames(quick.Try), err)
	}
	if cliSkipReason(quick.Skipped, "gpu_mem_95") != "quick mode budget (select Thorough to test)" {
		t.Fatalf("expected gpu_mem_95 deferred in quick mode: %+v", quick.Skipped)
	}

	// 2. Room goal: small model fits under 30% VRAM (5/24 = 20.8% < 27%), big model skips gpu_mem_30 (8/24 = 33% >= 27%).
	roomSmall, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "vllm",
		ModelPath:     cudaFacts.ModelPath,
		FactsOverride: &cudaFacts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "room", AllowLossy: true},
	})
	if err != nil {
		t.Fatalf("roomSmall: %v", err)
	}
	if !slices.Equal(cliArmNames(roomSmall.Try), []string{"gpu_mem_30", "chunked_prefill", "kv_fp8"}) {
		t.Fatalf("roomSmall arms = %v, want [gpu_mem_30 chunked_prefill kv_fp8]", cliArmNames(roomSmall.Try))
	}

	bigModel := cudaFacts
	bigModel.ModelSizeBytes = 8 * GiB
	roomBig, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "vllm",
		ModelPath:     bigModel.ModelPath,
		FactsOverride: &bigModel,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "room", AllowLossy: true},
	})
	if err != nil {
		t.Fatalf("roomBig: %v", err)
	}
	if slices.Contains(cliArmNames(roomBig.Try), "gpu_mem_30") {
		t.Fatalf("roomBig should skip gpu_mem_30: %v", cliArmNames(roomBig.Try))
	}
	if got := cliSkipReason(roomBig.Skipped, "gpu_mem_30"); got != "model exceeds 30% GPU VRAM budget" {
		t.Fatalf("roomBig gpu_mem_30 skip = %q", got)
	}

	// 3. Metal backend skips CUDA-only arms; CPU backend skips all GPU arms.
	metalFacts := VLLMModelFacts{ModelPath: "/m", ModelName: "M", Backend: "metal", System: "Darwin"}
	metalPlan, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "vllm",
		ModelPath:     metalFacts.ModelPath,
		FactsOverride: &metalFacts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowLossy: true},
	})
	if err != nil {
		t.Fatalf("metalPlan: %v", err)
	}
	if !slices.Equal(cliArmNames(metalPlan.Try), []string{"gpu_mem_85", "gpu_mem_90", "gpu_mem_95"}) {
		t.Fatalf("metalPlan arms = %v", cliArmNames(metalPlan.Try))
	}
	if got := cliSkipReason(metalPlan.Skipped, "kv_fp8"); got != "requires CUDA GPU" {
		t.Fatalf("metal kv_fp8 skip = %q", got)
	}

	cpuFacts := VLLMModelFacts{ModelPath: "/m", ModelName: "M", Backend: "cpu", System: "Linux"}
	cpuPlan, err := PlanCLITune(context.Background(), CLITuneRequest{
		Family:        "vllm",
		ModelPath:     cpuFacts.ModelPath,
		FactsOverride: &cpuFacts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowLossy: true},
	})
	if err != nil || len(cpuPlan.Try) != 0 {
		t.Fatalf("cpuPlan should have 0 eligible arms, got %v err=%v", cliArmNames(cpuPlan.Try), err)
	}

	// 4. SanitizeVLLMTuneOverlay rejects forbidden flags and paths.
	if _, err := SanitizeVLLMTuneOverlay(AutoTuneOverlay{
		Source: "vllm_auto",
		Args:   map[string]any{"--gpu-memory-utilization": "0.90", "--enable-chunked-prefill": true, "--kv-cache-dtype": "fp8"},
	}); err != nil {
		t.Fatalf("valid vllm overlay rejected: %v", err)
	}
	for _, bad := range []AutoTuneOverlay{
		{Source: "llama_cpp_auto"},
		{Args: map[string]any{"--model": "m"}},
		{Args: map[string]any{"--max-model-len": 8192}},
		{Args: map[string]any{"--served-model-name": "m"}},
		{Args: map[string]any{"--host": "0.0.0.0"}},
		{Args: map[string]any{"--port": 8000}},
		{Args: map[string]any{"--api-key": "k"}},
		{Args: map[string]any{"--ssl-keyfile": "k"}},
		{Args: map[string]any{"--ssl-certfile": "c"}},
		{Args: map[string]any{"--uds": "sock"}},
		{Args: map[string]any{"--max-num-seqs": 4}},
		{Args: map[string]any{"--kv-cache-dtype": "/tmp/fp8"}},
	} {
		if _, err := SanitizeVLLMTuneOverlay(bad); err == nil {
			t.Errorf("expected SanitizeVLLMTuneOverlay to reject %+v", bad)
		}
	}
}

func TestSendOpenAIProbeRequestSSEAndStrictMLXBody(t *testing.T) {
	// 1. Strict formal MLX SSE body validation + reasoning/content + keepalive + trailing usage chunk.
	var receivedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &receivedBody)
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte(": generation pending\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(15 * time.Millisecond)
		// Empty role-only delta must not mark first token.
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(15 * time.Millisecond)
		// First non-empty token (reasoning_content).
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"think\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(25 * time.Millisecond)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\" answer\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":21}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer srv.Close()

	decTokS, pmtTokS, err := sendOpenAIProbeRequest(context.Background(), srv.Client(), srv.URL, openAIProbeOptions{
		Model:               "test-mlx",
		Prompt:              "hello",
		MaxTokens:           32,
		Stream:              true,
		StrictFormalMLXBody: true,
	})
	if err != nil {
		t.Fatalf("sendOpenAIProbeRequest(strict MLX SSE): %v", err)
	}
	if decTokS <= 0 || pmtTokS <= 0 {
		t.Fatalf("expected positive decode & prompt tok/s, got dec=%v pmt=%v", decTokS, pmtTokS)
	}
	// Verify EXACT 6-key formal MLX body (no seed, no cache_prompt).
	if len(receivedBody) != 6 {
		t.Fatalf("expected exact 6 keys in formal MLX body, got %+v", receivedBody)
	}
	if _, hasSeed := receivedBody["seed"]; hasSeed {
		t.Fatalf("formal MLX body must NOT include seed: %+v", receivedBody)
	}
	if _, hasCache := receivedBody["cache_prompt"]; hasCache {
		t.Fatalf("formal MLX body must NOT include cache_prompt: %+v", receivedBody)
	}

	// 2. SSE fallback when usage is omitted (counts non-empty chunks).
	noUsageSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n"))
		time.Sleep(10 * time.Millisecond)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"b\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"c\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer noUsageSrv.Close()
	decFallback, _, err := sendOpenAIProbeRequest(context.Background(), noUsageSrv.Client(), noUsageSrv.URL, openAIProbeOptions{
		Model:     "m",
		Prompt:    "hi",
		MaxTokens: 16,
		Stream:    true,
	})
	if err != nil || decFallback <= 0 {
		t.Fatalf("SSE chunk fallback failed: dec=%v err=%v", decFallback, err)
	}
}

func TestDefaultProbesEndToEndFakeServers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub requires /bin/sh and python3")
	}
	py, err := lookPython3()
	if err != nil {
		t.Skip("python3 not available for fake server tests")
	}

	// 1. Fake llama-server E2E: verifies /health, cache_prompt=false, alias flag dedup (--flash-attn -> -fa), timings parsing.
	t.Run("llama-cpp", func(t *testing.T) {
		tmp := t.TempDir()
		modelPath := filepath.Join(tmp, "demo.gguf")
		if err := os.WriteFile(modelPath, buildTestGGUF(t, []testGGUFKV{
			{"general.name", 8, "Demo-8B"},
			{"general.architecture", 8, "llama"},
		}), 0o644); err != nil {
			t.Fatal(err)
		}
		stubPy := filepath.Join(tmp, "fake_llama.py")
		pyCode := `
import http.server, json, sys
args = sys.argv[1:]
port = int(args[args.index("--port") + 1])
fa_count = args.count("-fa") + args.count("--flash-attn")
assert fa_count <= 1, f"duplicate flash-attn flags: {args}"
fa_on = "-fa" in args and args[args.index("-fa") + 1] == "on"
decode_tps = 78.0 if fa_on else 60.0

class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        if self.path == "/health":
            self.send_response(200); self.end_headers(); self.wfile.write(b'{"status":"ok"}'); return
        self.send_response(404); self.end_headers()
    def do_POST(self):
        ln = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(ln).decode())
        assert body.get("cache_prompt") is False, f"expected cache_prompt=false, got {body}"
        resp = json.dumps({
            "choices": [{"index": 0, "message": {"role": "assistant", "content": "ok"}}],
            "timings": {"predicted_per_second": decode_tps, "prompt_per_second": 450.0},
        }).encode()
        self.send_response(200); self.send_header("Content-Type", "application/json"); self.end_headers(); self.wfile.write(resp)

http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
`
		if err := os.WriteFile(stubPy, []byte(pyCode), 0o644); err != nil {
			t.Fatal(err)
		}
		bin := writeExecutableFile(t, filepath.Join(tmp, "llama-server"), fmt.Sprintf("#!/bin/sh\nexec %q %q \"$@\"\n", py, stubPy))
		facts := LlamaModelFacts{ModelPath: modelPath, ModelName: "Demo-8B", Arch: "llama", Backend: "cpu", System: "Linux", NumCPU: 2}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res, err := RunCLITune(ctx, CLITuneRequest{
			Family:        "llama-cpp",
			Executable:    bin,
			WorkingDir:    tmp,
			ModelPath:     modelPath,
			ServedModel:   "demo-8b",
			ContextSize:   4096,
			Backend:       "cpu",
			System:        "Linux",
			BaseExtraArgs: []string{"--flash-attn", "off"},
			Options:       AutoTuneOptions{Mode: "quick", Goal: "speed", BootTimeoutSeconds: 15},
			FactsOverride: &facts,
		}, nil)
		if err != nil {
			t.Fatalf("RunCLITune(llama-cpp real probe): %v", err)
		}
		if res.Outcome != "tuned" || res.Overlay.Source != "llama_cpp_auto" || res.Overlay.Args["-fa"] != "on" {
			t.Fatalf("unexpected llama E2E result: %+v", res)
		}
	})

	// 2. Fake formal mlx_server.py E2E: verifies materialized script path, context clamp 32768, /v1/models only, strict 6-key SSE body, exit-2 arm skip.
	t.Run("mlx-lm", func(t *testing.T) {
		tmp := t.TempDir()
		modelDir := filepath.Join(tmp, "Demo-MLX")
		if err := os.MkdirAll(modelDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(modelDir, "config.json"), []byte(`{"model_type":"llama"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		stubPy := filepath.Join(tmp, "fake_mlx_py.py")
		pyCode := `
import http.server, json, os, sys, time
args = sys.argv[1:]
script = args[0]
assert script.endswith("local_engine/mlx_server.py") and os.path.isfile(script), f"missing materialized mlx_server.py: {script}"
max_len = int(args[args.index("--max-model-len") + 1])
assert max_len == 32768, f"expected clamped max_model_len=32768, got {max_len}"
port = int(args[args.index("--port") + 1])
pstep = int(args[args.index("--prefill-step-size") + 1]) if "--prefill-step-size" in args else 1024
if pstep == 4096:
    sys.stderr.write("unsupported_mlx_tuning_param:prefill_step_size=4096\n")
    sys.exit(2)
delay = 0.015 if pstep == 2048 else 0.045

class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        if self.path == "/v1/models":
            self.send_response(200); self.send_header("Content-Type", "application/json"); self.end_headers()
            self.wfile.write(b'{"object":"list","data":[{"id":"demo-mlx"}]}'); return
        self.send_response(404); self.end_headers()
    def do_POST(self):
        ln = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(ln).decode())
        assert set(body.keys()) == {"model", "messages", "max_tokens", "temperature", "stream", "stream_options"}, f"bad formal MLX body: {body}"
        assert body["temperature"] == 0 and body["stream"] is True and body["stream_options"] == {"include_usage": True}
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        self.wfile.write(b": generation pending\n\n"); self.wfile.flush()
        self.wfile.write(b'data: {"choices":[{"index":0,"delta":{"content":"hi"}}]}\n\n'); self.wfile.flush()
        time.sleep(delay)
        self.wfile.write(b'data: {"choices":[{"index":0,"delta":{"content":" there"}}]}\n\n'); self.wfile.flush()
        self.wfile.write(b'data: {"choices":[],"usage":{"prompt_tokens":32,"completion_tokens":16}}\n\n')
        self.wfile.write(b'data: [DONE]\n\n'); self.wfile.flush()

http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
`
		if err := os.WriteFile(stubPy, []byte(pyCode), 0o644); err != nil {
			t.Fatal(err)
		}
		fakePy := writeExecutableFile(t, filepath.Join(tmp, "python"), fmt.Sprintf("#!/bin/sh\nexec %q %q \"$@\"\n", py, stubPy))
		facts := MLXModelFacts{ModelPath: modelDir, ModelName: "Demo-MLX", Arch: "llama"}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res, err := RunCLITune(ctx, CLITuneRequest{
			Family:        "mlx-lm",
			Executable:    fakePy,
			WorkingDir:    tmp,
			ModelPath:     modelDir,
			ServedModel:   "demo-mlx",
			ContextSize:   65536, // must clamp to 32768
			StateDir:      filepath.Join(tmp, "state"),
			Options:       AutoTuneOptions{Mode: "quick", Goal: "speed", BootTimeoutSeconds: 15},
			FactsOverride: &facts,
		}, nil)
		if err != nil {
			t.Fatalf("RunCLITune(mlx-lm real probe): %v", err)
		}
		if res.Outcome != "tuned" || res.Overlay.Source != "mlx_lm_auto" || res.Overlay.Args["--prefill-step-size"] != "2048" {
			t.Fatalf("unexpected mlx-lm E2E result: %+v", res)
		}
	})

	// 3. Fake vLLM SSE server E2E: verifies VLLM_NO_USAGE_STATS=1, VLLM_HOST_IP=127.0.0.1, dedup --gpu-memory-utilization, SSE streaming.
	t.Run("vllm", func(t *testing.T) {
		tmp := t.TempDir()
		modelDir := filepath.Join(tmp, "Demo-vLLM")
		if err := os.MkdirAll(modelDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(modelDir, "config.json"), []byte(`{"model_type":"llama"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		stubPy := filepath.Join(tmp, "fake_vllm.py")
		pyCode := `
import http.server, json, os, sys, time
args = sys.argv[1:]
assert os.environ.get("VLLM_NO_USAGE_STATS") == "1"
assert os.environ.get("VLLM_HOST_IP") == "127.0.0.1"
assert os.environ.get("HF_HUB_OFFLINE") == "1"
assert args[:2] == ["-m", "vllm.entrypoints.openai.api_server"], f"bad argv: {args}"
assert args.count("--gpu-memory-utilization") == 1, f"duplicate gpu util: {args}"
port = int(args[args.index("--port") + 1])
util = args[args.index("--gpu-memory-utilization") + 1]
delay = 0.012 if util == "0.90" else 0.045

class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        if self.path == "/health":
            self.send_response(200); self.end_headers(); self.wfile.write(b"ok"); return
        self.send_response(404); self.end_headers()
    def do_POST(self):
        ln = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(ln).decode())
        assert body.get("stream") is True and body.get("stream_options") == {"include_usage": True}
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        self.wfile.write(b'data: {"choices":[{"index":0,"delta":{"content":"tok1"}}]}\n\n'); self.wfile.flush()
        time.sleep(delay)
        self.wfile.write(b'data: {"choices":[{"index":0,"delta":{"content":"tok2"}}]}\n\n'); self.wfile.flush()
        self.wfile.write(b'data: {"choices":[],"usage":{"prompt_tokens":40,"completion_tokens":20}}\n\n')
        self.wfile.write(b'data: [DONE]\n\n'); self.wfile.flush()

http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
`
		if err := os.WriteFile(stubPy, []byte(pyCode), 0o644); err != nil {
			t.Fatal(err)
		}
		fakePy := writeExecutableFile(t, filepath.Join(tmp, "python"), fmt.Sprintf("#!/bin/sh\nexec %q %q \"$@\"\n", py, stubPy))
		facts := VLLMModelFacts{ModelPath: modelDir, ModelName: "Demo-vLLM", Arch: "llama", Backend: "metal", System: "Darwin"}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		res, err := RunCLITune(ctx, CLITuneRequest{
			Family:        "vllm",
			Executable:    fakePy,
			WorkingDir:    tmp,
			ModelPath:     modelDir,
			ServedModel:   "demo-vllm",
			ContextSize:   4096,
			Backend:       "metal",
			System:        "Darwin",
			Options:       AutoTuneOptions{Mode: "quick", Goal: "speed", BootTimeoutSeconds: 15},
			FactsOverride: &facts,
		}, nil)
		if err != nil {
			t.Fatalf("RunCLITune(vllm real probe): %v", err)
		}
		if res.Outcome != "tuned" || res.Overlay.Source != "vllm_auto" || res.Overlay.Args["--gpu-memory-utilization"] != "0.90" {
			t.Fatalf("unexpected vllm E2E result: %+v", res)
		}
	})
}

func TestMergeCLIFlagsAliasesAndNegativeNumbers(t *testing.T) {
	base := []string{"-m", "/m.gguf", "-ngl", "99", "-c", "8192", "--flash-attn", "off"}
	merged := mergeCLIFlags(base, []string{"--n-gpu-layers", "-1", "--batch-size", "1024"}, map[string]any{
		"-fa":       "on",
		"-b":        "2048",
		"--no-mmap": true,
	}, llamaBoolFlags, llamaFlagAliasGroups)
	joined := strings.Join(merged, " ")
	if strings.Contains(joined, "--flash-attn") || strings.Count(joined, "-fa") != 1 || !strings.Contains(joined, "-fa on") {
		t.Fatalf("flash-attn alias dedup failed: %v", merged)
	}
	if strings.Contains(joined, "--batch-size") || strings.Count(joined, "-b") != 1 || !strings.Contains(joined, "-b 2048") {
		t.Fatalf("batch-size alias dedup failed: %v", merged)
	}
	if !strings.Contains(joined, "--n-gpu-layers -1") || strings.Contains(joined, "-ngl") {
		t.Fatalf("negative value + alias dedup failed: %v", merged)
	}
	if !slices.Contains(merged, "--no-mmap") {
		t.Fatalf("missing --no-mmap: %v", merged)
	}
}

func TestSanitizeVLLMTuneOverlayMaxBatchedTokensAndCredentials(t *testing.T) {
	ov, err := SanitizeVLLMTuneOverlay(AutoTuneOverlay{
		Source: "vllm_auto",
		Args: map[string]any{
			"--max-num-batched-tokens": "8192",
			"--gpu-memory-utilization": "0.90",
		},
	})
	if err != nil {
		t.Fatalf("expected --max-num-batched-tokens to be preserved, got error: %v", err)
	}
	if ov.Args["--max-num-batched-tokens"] != "8192" {
		t.Fatalf("--max-num-batched-tokens = %v, want 8192", ov.Args["--max-num-batched-tokens"])
	}

	for _, credFlag := range []string{"--api-token", "--hf-token", "--token", "--auth-token", "--api-key", "--secret", "--password"} {
		if _, err := SanitizeVLLMTuneOverlay(AutoTuneOverlay{
			Source: "vllm_auto",
			Args:   map[string]any{credFlag: "secret-val"},
		}); err == nil {
			t.Errorf("expected SanitizeVLLMTuneOverlay to reject credential flag %q", credFlag)
		}
	}
}

func TestParseSSEProbeStreamRejectsTruncatedAndErrorStreams(t *testing.T) {
	// 1. Truncated SSE stream (EOF before [DONE]) must be rejected.
	truncSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"fast\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":32,\"completion_tokens\":8}}\n\n"))
	}))
	defer truncSrv.Close()

	if dec, pmt, err := sendOpenAIProbeRequest(context.Background(), truncSrv.Client(), truncSrv.URL, openAIProbeOptions{
		Model:     "m",
		Prompt:    "hi",
		MaxTokens: 16,
		Stream:    true,
	}); err == nil || !strings.Contains(err.Error(), "[DONE]") {
		t.Fatalf("truncated SSE stream: got dec=%v pmt=%v err=%v, want [DONE] error", dec, pmt, err)
	}

	// 2. SSE stream containing an "error" chunk must be rejected even if [DONE] follows.
	for _, tc := range []struct {
		name    string
		payload string
	}{
		{
			name:    "object_error_before_done",
			payload: "data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\ndata: {\"error\":{\"message\":\"OOM\",\"code\":500}}\n\ndata: [DONE]\n\n",
		},
		{
			name:    "string_error",
			payload: "data: {\"error\":\"backend crashed\"}\n\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(tc.payload))
			}))
			defer errSrv.Close()

			if dec, pmt, err := sendOpenAIProbeRequest(context.Background(), errSrv.Client(), errSrv.URL, openAIProbeOptions{
				Model:     "m",
				Prompt:    "hi",
				MaxTokens: 16,
				Stream:    true,
			}); err == nil || !strings.Contains(err.Error(), "error") {
				t.Fatalf("error SSE stream (%s): got dec=%v pmt=%v err=%v, want error", tc.name, dec, pmt, err)
			}
		})
	}

	// 3. Normal SSE stream ending with [DONE] accurately measures TTFT-derived promptTokS and decodeTokS.
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		time.Sleep(25 * time.Millisecond)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"tok1\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"tok2\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":50,\"completion_tokens\":11}}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer okSrv.Close()

	decTokS, pmtTokS, err := sendOpenAIProbeRequest(context.Background(), okSrv.Client(), okSrv.URL, openAIProbeOptions{
		Model:     "m",
		Prompt:    "hi",
		MaxTokens: 16,
		Stream:    true,
	})
	if err != nil {
		t.Fatalf("normal SSE stream failed: %v", err)
	}
	if decTokS <= 0 || decTokS > 500 {
		t.Fatalf("unexpected decode tok/s for 10 tokens over ~50ms: %v", decTokS)
	}
	if pmtTokS <= 0 || pmtTokS > 5000 {
		t.Fatalf("unexpected prompt tok/s for 50 tokens over ~25ms TTFT: %v", pmtTokS)
	}

	// 4. End-to-end RunCLITune must NOT accept a truncated or erroring SSE candidate as winner.
	streamMode := ""
	candSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		switch streamMode {
		case "truncated":
			// Emits 1 token immediately and closes without [DONE].
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"x\"}}]}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			return
		case "error":
			_, _ = w.Write([]byte("data: {\"error\":{\"message\":\"kv cache crash\"}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		case "slower":
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(45 * time.Millisecond)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"b\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":40,\"completion_tokens\":11}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		default: // baseline
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"a\"}}]}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			time.Sleep(25 * time.Millisecond)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"b\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: {\"choices\":[],\"usage\":{\"prompt_tokens\":40,\"completion_tokens\":11}}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}
	}))
	defer candSrv.Close()

	facts := MLXModelFacts{ModelPath: "/models/demo-mlx", ModelName: "Demo-MLX", Arch: "llama"}
	res, err := RunCLITune(context.Background(), CLITuneRequest{
		Family:        "mlx-lm",
		ModelPath:     facts.ModelPath,
		FactsOverride: &facts,
		Options:       AutoTuneOptions{Mode: "quick", Goal: "speed"},
		ProbeFn: func(ctx context.Context, _ CLITuneRequest, armName string, _ map[string]any, _ int) (CLITuneProbeResult, error) {
			switch armName {
			case "prefill_step_512":
				streamMode = "truncated"
			case "prefill_step_2048":
				streamMode = "error"
			case "prefill_step_4096":
				streamMode = "slower"
			default:
				streamMode = "baseline"
			}
			d, p, pErr := sendOpenAIProbeRequest(ctx, candSrv.Client(), candSrv.URL, openAIProbeOptions{
				Model:     "demo-mlx",
				Prompt:    "hi",
				MaxTokens: 16,
				Stream:    true,
			})
			if pErr != nil {
				return CLITuneProbeResult{}, pErr
			}
			return CLITuneProbeResult{DecodeTokS: d, PromptTokS: p, DecodeSamples: []float64{d}}, nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("RunCLITune with broken candidate streams failed: %v", err)
	}
	if res.Outcome != "no_gain" || len(res.Overlay.Args) != 0 {
		t.Fatalf("broken SSE candidate must not win: outcome=%q overlay=%+v", res.Outcome, res.Overlay)
	}
}

func TestRunCLITuneThoroughBudgetExpiryDoesNotClaimConfirmed(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)
	probeCalls := 0
	abbaCalled := false
	req := CLITuneRequest{
		Family:    "llama.cpp",
		ModelPath: "/tmp/dummy-7b-q4_k_m.gguf",
		FactsOverride: &LlamaModelFacts{
			ModelPath:     "/tmp/dummy-7b-q4_k_m.gguf",
			ModelName:     "Llama-3-8B",
			Backend:       "metal",
			System:        "Darwin",
			NumCPU:        8,
			TotalRAMBytes: 32 * GiB,
		},
		Options: AutoTuneOptions{
			Mode:    "thorough",
			Goal:    "speed",
			Use:     "chat",
			Minutes: 0.0005, // 30ms budget
		},
		ProbeFn: func(_ context.Context, _ CLITuneRequest, armName string, _ map[string]any, _ int) (CLITuneProbeResult, error) {
			probeCalls++
			if strings.HasPrefix(armName, "abba_") {
				abbaCalled = true
			}
			if probeCalls == 1 {
				return CLITuneProbeResult{DecodeTokS: 50.0, DecodeSamples: []float64{50.0, 50.0}}, nil
			}
			time.Sleep(50 * time.Millisecond)
			return CLITuneProbeResult{DecodeTokS: 75.0, DecodeSamples: []float64{75.0, 75.0}}, nil
		},
	}

	res, err := RunCLITune(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("RunCLITune returned unexpected error: %v", err)
	}
	if abbaCalled {
		t.Fatal("expected ABBA to be skipped after budget expiry")
	}
	if res.Outcome == "tuned" || len(res.Overlay.Args) != 0 {
		t.Fatalf("thorough mode must not emit unconfirmed tuned overlay on budget expiry: outcome=%q overlay=%+v", res.Outcome, res.Overlay)
	}
	if res.Outcome != "no_gain" || res.ErrorCode != "budget_exhausted_before_confirmation" || res.RawResult["budget_exhausted"] != true {
		t.Fatalf("unexpected thorough budget-expiry result: %+v", res)
	}
	if res.GainPct == nil || *res.GainPct != 0 {
		t.Fatalf("expected non-nil zero GainPct on unconfirmed no_gain, got %v", res.GainPct)
	}
}
