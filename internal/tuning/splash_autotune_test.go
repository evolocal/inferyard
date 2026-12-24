package tuning

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type testGGUFKV struct {
	key  string
	kind uint32
	val  any
}

func buildTestGGUF(t *testing.T, kvs []testGGUFKV) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(8)) // non-zero tensors
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	for _, kv := range kvs {
		writeStr(kv.key)
		_ = binary.Write(&buf, binary.LittleEndian, kv.kind)
		switch kv.kind {
		case 4:
			_ = binary.Write(&buf, binary.LittleEndian, kv.val.(uint32))
		case 7:
			b := uint8(0)
			if kv.val.(bool) {
				b = 1
			}
			_ = binary.Write(&buf, binary.LittleEndian, b)
		case 8:
			writeStr(kv.val.(string))
		default:
			t.Fatalf("unsupported kind %d", kv.kind)
		}
	}
	return buf.Bytes()
}

func withFakeSplashHardware(t *testing.T, gen int, ramBytes int64) {
	t.Helper()
	orig := detectSplashHostHardware
	detectSplashHostHardware = func() (int, int64) { return gen, ramBytes }
	t.Cleanup(func() { detectSplashHostHardware = orig })
}

func TestOverlayArgsToCLI(t *testing.T) {
	got := OverlayArgsToCLI(map[string]any{
		"--kv-format":   "bf16",
		"--disable-ane": true,
		"--skip-false":  false,
		"--skip-nil":    nil,
		"--prefill":     int64(8192),
		"--gpu-share":   0.75,
		"--empty":       "   ",
	})
	want := []string{
		"--disable-ane",
		"--gpu-share", "0.75",
		"--kv-format", "bf16",
		"--prefill", "8192",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("OverlayArgsToCLI = %v, want %v", got, want)
	}
	if empty := OverlayArgsToCLI(nil); len(empty) != 0 {
		t.Fatalf("OverlayArgsToCLI(nil) = %v, want empty", empty)
	}
}

func TestInspectSplashModelFactsGGUFAndMLX(t *testing.T) {
	withFakeSplashHardware(t, 5, 64*1024*1024*1024)
	tmp := t.TempDir()

	// 1. Split Qwen4-35B-A3B GGUF with expert_count, ssm, ple metadata.
	part1 := filepath.Join(tmp, "Qwen4-35B-A3B-Q4_K_M-00001-of-00002.gguf")
	part2 := filepath.Join(tmp, "Qwen4-35B-A3B-Q4_K_M-00002-of-00002.gguf")
	raw1 := buildTestGGUF(t, []testGGUFKV{
		{"general.name", 8, "Qwen4-35B-A3B"},
		{"general.architecture", 8, "qwen4"},
		{"qwen4.expert_count", 4, uint32(128)},
		{"qwen4.ssm.state_size", 4, uint32(16)},
		{"qwen4.ple.embedding_length", 4, uint32(256)},
	})
	if err := os.WriteFile(part1, raw1, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(part2, make([]byte, 4096), 0o644); err != nil {
		t.Fatal(err)
	}

	facts, err := InspectSplashModelFacts(part1, []string{"--draft-model", "/models/draft.gguf"})
	if err != nil {
		t.Fatalf("InspectSplashModelFacts(qwen4 gguf): %v", err)
	}
	if facts.Format != "gguf" || facts.Arch != "qwen4" || facts.ModelName != "Qwen4-35B-A3B" {
		t.Fatalf("unexpected basic facts: %+v", facts)
	}
	if facts.ModelSizeBytes != int64(len(raw1))+4096 {
		t.Fatalf("ModelSizeBytes = %d, want %d", facts.ModelSizeBytes, int64(len(raw1))+4096)
	}
	if !facts.IsMoE || !facts.HasRecurrentState || !facts.HasPLETable || !facts.IsQwen4 || !facts.DefaultActBF16 || !facts.HasDraftModel || facts.HasVision {
		t.Fatalf("unexpected qwen4 traits: %+v", facts)
	}
	if facts.AppleSiliconGen != 5 || facts.TotalRAMBytes != 64*1024*1024*1024 {
		t.Fatalf("unexpected hardware facts: %+v", facts)
	}

	// 2. MLX multimodal directory with nested text_config, linear attention, and safetensors weights.
	mlxDir := filepath.Join(tmp, "Qwen3.5-VL-9B-4bit")
	if err := os.MkdirAll(mlxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfgDoc := map[string]any{
		"model_type":    "qwen3_5_vl",
		"vision_config": map[string]any{"depth": 24},
		"text_config": map[string]any{
			"model_type":           "qwen3_5_text",
			"linear_num_key_heads": 16,
			"layer_types":          []string{"linear_attention", "full_attention"},
		},
	}
	cfgBytes, _ := json.Marshal(cfgDoc)
	if err := os.WriteFile(filepath.Join(mlxDir, "config.json"), cfgBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mlxDir, "model-00001.safetensors"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mlxDir, "model-00002.safetensors"), make([]byte, 3072), 0o644); err != nil {
		t.Fatal(err)
	}

	mlxFacts, err := InspectSplashModelFacts(mlxDir, nil)
	if err != nil {
		t.Fatalf("InspectSplashModelFacts(mlx): %v", err)
	}
	if mlxFacts.Format != "directory" || !mlxFacts.HasVision || !mlxFacts.HasRecurrentState || mlxFacts.IsMoE || mlxFacts.ModelSizeBytes != 5120 {
		t.Fatalf("unexpected MLX facts: %+v", mlxFacts)
	}
}

func TestPlanSplashTuneModelAndGoalAwareness(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)

	armNames := func(arms []AutoTunePlanArm) []string {
		out := make([]string, 0, len(arms))
		for _, a := range arms {
			out = append(out, a.Name)
		}
		return out
	}
	skipReason := func(skipped []AutoTunePlanSkipped, name string) string {
		for _, s := range skipped {
			if s.Name == name {
				return s.Reason
			}
		}
		return ""
	}

	// 1. Dense pure-attention text model on M4 (gen=4), speed goal, default flags (no small diffs / no lossy).
	denseM4 := SplashModelFacts{
		ModelPath:       "/models/llama3-8b.gguf",
		Format:          "gguf",
		ModelName:       "Llama-3-8B",
		Arch:            "llama",
		ModelSizeBytes:  5 * GiB,
		AppleSiliconGen: 4,
		TotalRAMBytes:   32 * GiB,
	}
	plan1, err := PlanSplashTune(context.Background(), SplashTuneRequest{
		ModelPath:     denseM4.ModelPath,
		FactsOverride: &denseM4,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed", Use: "chat"},
	})
	if err != nil || !plan1.Supported {
		t.Fatalf("plan1 failed: plan=%+v err=%v", plan1, err)
	}
	if !slices.Equal(armNames(plan1.Try), []string{"kv_bf16"}) {
		t.Fatalf("dense M4 default arms = %v, want [kv_bf16]", armNames(plan1.Try))
	}
	if got := skipReason(plan1.Skipped, "disable_ane"); got != "requires Allow small differences" {
		t.Fatalf("disable_ane skip = %q", got)
	}
	if got := skipReason(plan1.Skipped, "activations_bf16"); got != "requires Apple Silicon M5+" {
		t.Fatalf("activations_bf16 skip = %q", got)
	}
	if got := skipReason(plan1.Skipped, "weights_auto"); got != "requires Allow quantized tuning" {
		t.Fatalf("weights_auto skip = %q", got)
	}
	if got := skipReason(plan1.Skipped, "expert_memory_off"); got != "dense model (no routed experts)" {
		t.Fatalf("expert_memory_off skip = %q", got)
	}

	// 2. Qwen4-35B-A3B on M5 Pro 64GiB with AllowSmallDifferences + AllowLossy:
	//    thorough tests all eligible arms; quick caps at 5 arms and explains quick budget skips.
	qwen4M5 := SplashModelFacts{
		ModelPath:         "/models/Qwen4-35B-A3B.gguf",
		Format:            "gguf",
		ModelName:         "Qwen4-35B-A3B",
		Arch:              "qwen4",
		ModelSizeBytes:    20 * GiB,
		IsMoE:             true,
		HasRecurrentState: true,
		HasPLETable:       true,
		IsQwen4:           true,
		DefaultActBF16:    true,
		AppleSiliconGen:   5,
		TotalRAMBytes:     64 * GiB,
	}
	thoroughPlan, err := PlanSplashTune(context.Background(), SplashTuneRequest{
		ModelPath:     qwen4M5.ModelPath,
		FactsOverride: &qwen4M5,
		Options: AutoTuneOptions{
			Mode:                  "thorough",
			Goal:                  "speed",
			Use:                   "coding",
			AllowSmallDifferences: true,
			AllowLossy:            true,
		},
	})
	if err != nil || !thoroughPlan.Supported {
		t.Fatalf("thoroughPlan failed: %+v err=%v", thoroughPlan, err)
	}
	wantThorough := []string{
		"kv_bf16", "ple_memory_off", "ple_file_cache_on",
		"expert_memory_off", "expert_file_cache_on",
		"activations_auto", "state_format_bf16", "weights_auto", "kv_nvfp4",
	}
	if !slices.Equal(armNames(thoroughPlan.Try), wantThorough) {
		t.Fatalf("qwen4 thorough arms = %v, want %v", armNames(thoroughPlan.Try), wantThorough)
	}
	if got := skipReason(thoroughPlan.Skipped, "disable_ane"); got != "MoE model (ANE prefill only applies to dense FFN)" {
		t.Fatalf("qwen4 disable_ane skip = %q", got)
	}
	if got := skipReason(thoroughPlan.Skipped, "activations_bf16"); got != "already model default (bf16)" {
		t.Fatalf("qwen4 activations_bf16 skip = %q", got)
	}

	quickPlan, err := PlanSplashTune(context.Background(), SplashTuneRequest{
		ModelPath:     qwen4M5.ModelPath,
		FactsOverride: &qwen4M5,
		Options: AutoTuneOptions{
			Mode:                  "quick",
			Goal:                  "speed",
			Use:                   "chat",
			AllowSmallDifferences: true,
			AllowLossy:            true,
		},
	})
	if err != nil {
		t.Fatalf("quickPlan: %v", err)
	}
	if len(quickPlan.Try) != splashQuickMaxArms {
		t.Fatalf("quick mode arm count = %d (%v), want %d", len(quickPlan.Try), armNames(quickPlan.Try), splashQuickMaxArms)
	}
	budgetSkips := 0
	for _, sk := range quickPlan.Skipped {
		if sk.Reason == "quick mode budget (select Thorough to test)" {
			budgetSkips++
		}
	}
	if budgetSkips != len(wantThorough)-splashQuickMaxArms {
		t.Fatalf("expected %d quick mode budget skips, got %d", len(wantThorough)-splashQuickMaxArms, budgetSkips)
	}

	// 3. Low RAM + room goal skips memory-heavy arms; --mmproj blocks language_only; --draft-model enables verify_rows_all; Muse Glimmer enables kv_q4_muse.
	museLowRAM := SplashModelFacts{
		ModelPath:       "/models/Muse-Glimmer-VL.gguf",
		Format:          "gguf",
		ModelName:       "Muse-Glimmer",
		ModelSizeBytes:  28 * GiB,
		IsMoE:           true,
		HasPLETable:     true,
		HasVision:       true,
		IsMuseGlimmer:   true,
		DefaultActBF16:  true,
		AppleSiliconGen: 5,
		TotalRAMBytes:   32 * GiB, // < 28 + 12 GiB
	}
	roomPlan, err := PlanSplashTune(context.Background(), SplashTuneRequest{
		ModelPath:     museLowRAM.ModelPath,
		BaseExtraArgs: []string{"--mmproj", "/models/mmproj.gguf", "--draft-model", "/models/draft.gguf"},
		FactsOverride: &museLowRAM,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "room", AllowLossy: true},
	})
	if err != nil {
		t.Fatalf("roomPlan: %v", err)
	}
	gotRoom := armNames(roomPlan.Try)
	if !slices.Contains(gotRoom, "verify_rows_all") || !slices.Contains(gotRoom, "kv_q4_muse") || !slices.Contains(gotRoom, "weights_auto") {
		t.Fatalf("roomPlan missing expected arms: %v", gotRoom)
	}
	if slices.Contains(gotRoom, "kv_bf16") || slices.Contains(gotRoom, "ple_memory_off") || slices.Contains(gotRoom, "expert_memory_off") || slices.Contains(gotRoom, "language_only") {
		t.Fatalf("roomPlan included forbidden arms: %v", gotRoom)
	}
	if got := skipReason(roomPlan.Skipped, "language_only"); got != "conflicts with --mmproj" {
		t.Fatalf("language_only skip = %q, want conflicts with --mmproj", got)
	}
	if got := skipReason(roomPlan.Skipped, "kv_bf16"); got != "increases KV memory (goal is save RAM)" {
		t.Fatalf("kv_bf16 skip = %q", got)
	}
}

func TestSanitizeSplashTuneOverlay(t *testing.T) {
	gain := 9.5
	good, err := SanitizeSplashTuneOverlay(AutoTuneOverlay{
		Source:      "splash_auto",
		AnswerClass: "exact",
		Mode:        "quick",
		Use:         "chat",
		Goal:        "speed",
		GainPct:     &gain,
		Args: map[string]any{
			"--kv-format":   "bf16",
			"--disable-ane": true,
		},
	})
	if err != nil || good.Source != "splash_auto" || good.Args["--kv-format"] != "bf16" {
		t.Fatalf("valid splash overlay rejected: %+v err=%v", good, err)
	}

	badCases := []struct {
		name string
		ov   AutoTuneOverlay
	}{
		{"wrong_source", AutoTuneOverlay{Source: "strata_auto"}},
		{"forbidden_host", AutoTuneOverlay{Args: map[string]any{"--host": "0.0.0.0"}}},
		{"forbidden_port", AutoTuneOverlay{Args: map[string]any{"--port": 8080}}},
		{"forbidden_model", AutoTuneOverlay{Args: map[string]any{"--model": "local/m"}}},
		{"forbidden_model_dir", AutoTuneOverlay{Args: map[string]any{"--model-dir": "models"}}},
		{"forbidden_served_name", AutoTuneOverlay{Args: map[string]any{"--served-model-name": "foo"}}},
		{"forbidden_api_key", AutoTuneOverlay{Args: map[string]any{"--api-key": "abc"}}},
		{"path_in_arg_val", AutoTuneOverlay{Args: map[string]any{"--kv-format": "/etc/passwd"}}},
		{"tilde_in_arg_val", AutoTuneOverlay{Args: map[string]any{"--kv-format": "~/secret"}}},
		{"traversal_in_arg_val", AutoTuneOverlay{Args: map[string]any{"--kv-format": ".."}}},
		{"secret_val", AutoTuneOverlay{Args: map[string]any{"--kv-format": "sk-secret123"}}},
	}
	for _, tc := range badCases {
		if _, err := SanitizeSplashTuneOverlay(tc.ov); err == nil {
			t.Errorf("%s: expected SanitizeSplashTuneOverlay error", tc.name)
		}
	}
}

func TestRunSplashTuneThoroughComboABBAAndArmResilience(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)
	facts := SplashModelFacts{
		ModelPath:       "/models/Qwen4-35B-A3B.gguf",
		Format:          "gguf",
		ModelName:       "Qwen4-35B-A3B",
		Arch:            "qwen4",
		ModelSizeBytes:  18 * GiB,
		IsMoE:           true,
		HasPLETable:     true,
		IsQwen4:         true,
		DefaultActBF16:  true,
		AppleSiliconGen: 5,
		TotalRAMBytes:   64 * GiB,
	}

	var calls []string
	probe := func(_ context.Context, _ SplashTuneRequest, armName string, armArgs map[string]any, _ int) (SplashProbeResult, error) {
		calls = append(calls, armName)
		switch armName {
		case "baseline", "abba_base_1", "abba_base_2":
			return SplashProbeResult{DecodeTokS: 50.0, PromptTokS: 400.0, DecodeSamples: []float64{49.8, 50.0, 50.2}, PromptSamples: []float64{398, 400, 402}, PeakMemoryMiB: 24000}, nil
		case "kv_bf16":
			return SplashProbeResult{DecodeTokS: 54.0, PromptTokS: 410.0, DecodeSamples: []float64{53.8, 54.0, 54.2}, PromptSamples: []float64{408, 410, 412}, PeakMemoryMiB: 25000}, nil
		case "ple_memory_off":
			// Simulate arm crash/rejection — must NOT abort the whole run.
			return SplashProbeResult{}, errors.New("splash rejected --ple-memory off")
		case "expert_memory_off":
			return SplashProbeResult{DecodeTokS: 55.0, PromptTokS: 420.0, DecodeSamples: []float64{54.8, 55.0, 55.2}, PromptSamples: []float64{418, 420, 422}, PeakMemoryMiB: 26000}, nil
		case "combination", "abba_cand_1", "abba_cand_2":
			// Verify combination merged both non-conflicting winners (--kv-format bf16 and --expert-memory off).
			if armArgs["--kv-format"] == "bf16" && armArgs["--expert-memory"] == "off" {
				return SplashProbeResult{DecodeTokS: 60.0, PromptTokS: 460.0, DecodeSamples: []float64{59.7, 60.0, 60.3}, PromptSamples: []float64{458, 460, 462}, PeakMemoryMiB: 26200}, nil
			}
			return SplashProbeResult{DecodeTokS: 55.0, PromptTokS: 420.0, PeakMemoryMiB: 26000}, nil
		default:
			return SplashProbeResult{DecodeTokS: 50.2, PromptTokS: 400.0, PeakMemoryMiB: 24000}, nil
		}
	}

	var mu sync.Mutex
	var progress []AutoTuneProgress
	res, err := RunSplashTune(context.Background(), SplashTuneRequest{
		ModelPath:     facts.ModelPath,
		FactsOverride: &facts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed", Use: "chat"},
		ProbeFn:       probe,
	}, func(p AutoTuneProgress) {
		mu.Lock()
		progress = append(progress, p)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("RunSplashTune: %v", err)
	}
	if res.Outcome != "tuned" || !res.Supported || res.Overlay.Source != "splash_auto" || res.AnswerClass != "exact" || res.AnswerNotice != "" {
		t.Fatalf("unexpected thorough result: %+v", res)
	}
	if res.Overlay.Args["--kv-format"] != "bf16" || res.Overlay.Args["--expert-memory"] != "off" {
		t.Fatalf("expected combined args, got %+v", res.Overlay.Args)
	}
	if res.Pairs != 6 || res.FasterPairs != 6 {
		t.Fatalf("expected 6/6 ABBA pairs, got %d/%d", res.FasterPairs, res.Pairs)
	}
	if res.BaseDecodeTokS == nil || *res.BaseDecodeTokS != 50.0 || res.ChosenDecodeTokS == nil || *res.ChosenDecodeTokS != 60.0 {
		t.Fatalf("unexpected ABBA decode speeds: base=%v chosen=%v", res.BaseDecodeTokS, res.ChosenDecodeTokS)
	}
	if res.GainPct == nil || *res.GainPct < 19.5 || *res.GainPct > 20.5 {
		t.Fatalf("unexpected gain_pct: %v", res.GainPct)
	}
	// Verify ABBA sequence ran in exact A-B-B-A order at the tail of calls.
	if len(calls) < 5 || !slices.Equal(calls[len(calls)-4:], []string{"abba_base_1", "abba_cand_1", "abba_cand_2", "abba_base_2"}) {
		t.Fatalf("expected ABBA tail sequence, got calls=%v", calls)
	}
	if !slices.Contains(calls, "combination") {
		t.Fatalf("expected combination probe in calls=%v", calls)
	}
	mu.Lock()
	gotProg := len(progress)
	mu.Unlock()
	if gotProg < 4 {
		t.Fatalf("expected streaming progress events, got %d", gotProg)
	}
}

func TestRunSplashTuneRoomGoalCodingNoGainAndCancellation(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)
	facts := SplashModelFacts{
		ModelPath:       "/models/Qwen4-35B-A3B.gguf",
		Format:          "gguf",
		ModelName:       "Qwen4-35B-A3B",
		Arch:            "qwen4",
		ModelSizeBytes:  18 * GiB,
		IsMoE:           true,
		IsQwen4:         true,
		DefaultActBF16:  true,
		AppleSiliconGen: 5,
		TotalRAMBytes:   64 * GiB,
	}

	// 1. Room goal prefers >=3% RAM saver even with slight (-2%) decode slowdown (>=95% floor) in thorough ABBA.
	roomRes, err := RunSplashTune(context.Background(), SplashTuneRequest{
		ModelPath:     facts.ModelPath,
		FactsOverride: &facts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "room", AllowLossy: true},
		ProbeFn: func(_ context.Context, _ SplashTuneRequest, armName string, armArgs map[string]any, _ int) (SplashProbeResult, error) {
			if armArgs["--kv-format"] == "nvfp4" {
				return SplashProbeResult{DecodeTokS: 49.0, PeakMemoryMiB: 18000}, nil // 25% RAM saved, 98% speed
			}
			if armName == "weights_auto" {
				return SplashProbeResult{DecodeTokS: 54.0, PeakMemoryMiB: 23800}, nil // faster, but <3% RAM saved
			}
			return SplashProbeResult{DecodeTokS: 50.0, PeakMemoryMiB: 24000}, nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("roomRes: %v", err)
	}
	if roomRes.Outcome != "tuned" || roomRes.Overlay.Args["--kv-format"] != "nvfp4" || roomRes.AnswerClass != "quality" || roomRes.AnswerNotice == "" {
		t.Fatalf("unexpected room goal result: %+v", roomRes)
	}

	// 2. Coding mode uses 0.75*decode + 0.25*prompt normalized composite while reporting true decode tok/s.
	dense := SplashModelFacts{
		ModelPath:       "/models/dense.gguf",
		Format:          "gguf",
		ModelName:       "Dense-8B",
		AppleSiliconGen: 4,
		TotalRAMBytes:   32 * GiB,
	}
	codingRes, err := RunSplashTune(context.Background(), SplashTuneRequest{
		ModelPath:     dense.ModelPath,
		FactsOverride: &dense,
		Options:       AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "coding"},
		ProbeFn: func(_ context.Context, _ SplashTuneRequest, armName string, _ map[string]any, _ int) (SplashProbeResult, error) {
			if armName == "kv_bf16" {
				// Decode is +1% (alone < 1.5%), but prompt is +40% -> composite = 0.75*1.01 + 0.25*1.40 - 1 = +10.75%.
				return SplashProbeResult{DecodeTokS: 50.5, PromptTokS: 700.0}, nil
			}
			return SplashProbeResult{DecodeTokS: 50.0, PromptTokS: 500.0}, nil
		},
	}, nil)
	if err != nil {
		t.Fatalf("codingRes: %v", err)
	}
	if codingRes.Outcome != "tuned" || codingRes.BaseDecodeTokS == nil || *codingRes.BaseDecodeTokS != 50.0 || codingRes.ChosenDecodeTokS == nil || *codingRes.ChosenDecodeTokS != 50.5 {
		t.Fatalf("unexpected coding result: %+v", codingRes)
	}

	// 3. Gain < 1.5% -> no_gain.
	noGainRes, err := RunSplashTune(context.Background(), SplashTuneRequest{
		ModelPath:     dense.ModelPath,
		FactsOverride: &dense,
		Options:       AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "chat"},
		ProbeFn: func(_ context.Context, _ SplashTuneRequest, armName string, _ map[string]any, _ int) (SplashProbeResult, error) {
			if armName == "kv_bf16" {
				return SplashProbeResult{DecodeTokS: 50.5}, nil // +1.0% < 1.5%
			}
			return SplashProbeResult{DecodeTokS: 50.0}, nil
		},
	}, nil)
	if err != nil || noGainRes.Outcome != "no_gain" || len(noGainRes.Overlay.Args) != 0 {
		t.Fatalf("expected no_gain with empty args, got res=%+v err=%v", noGainRes, err)
	}

	// 4. Baseline failure aborts with Outcome=failed and non-nil error.
	failRes, failErr := RunSplashTune(context.Background(), SplashTuneRequest{
		ModelPath:     dense.ModelPath,
		FactsOverride: &dense,
		ProbeFn: func(_ context.Context, _ SplashTuneRequest, _ string, _ map[string]any, _ int) (SplashProbeResult, error) {
			return SplashProbeResult{}, errors.New("boom")
		},
	}, nil)
	if failErr == nil || failRes.Outcome != "failed" {
		t.Fatalf("expected baseline failure, got res=%+v err=%v", failRes, failErr)
	}

	// 5. Context cancellation returns Outcome=cancelled and err=nil.
	ctx, cancel := context.WithCancel(context.Background())
	cancelRes, cancelErr := RunSplashTune(ctx, SplashTuneRequest{
		ModelPath:     dense.ModelPath,
		FactsOverride: &dense,
		ProbeFn: func(_ context.Context, _ SplashTuneRequest, armName string, _ map[string]any, _ int) (SplashProbeResult, error) {
			if armName == "baseline" {
				cancel()
			}
			return SplashProbeResult{DecodeTokS: 50.0}, nil
		},
	}, nil)
	if cancelErr != nil || cancelRes.Outcome != "cancelled" {
		t.Fatalf("expected Outcome=cancelled err=nil, got res=%+v err=%v", cancelRes, cancelErr)
	}
}

func TestDefaultSplashProbeEndToEndFakeServer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub requires /bin/sh and python3")
	}
	py, err := lookPython3()
	if err != nil {
		t.Skip("python3 not available for fake Splash HTTP server test")
	}
	tmp := t.TempDir()
	modelPath := filepath.Join(tmp, "demo.gguf")
	if err := os.WriteFile(modelPath, buildTestGGUF(t, []testGGUFKV{
		{"general.name", 8, "Demo-8B"},
		{"general.architecture", 8, "llama"},
	}), 0o644); err != nil {
		t.Fatal(err)
	}

	stubPy := filepath.Join(tmp, "fake_splash.py")
	pyCode := `
import http.server, json, os, sys
args = sys.argv[1:]
assert os.environ.get("HF_HUB_OFFLINE") == "1", "missing HF_HUB_OFFLINE"
assert os.environ.get("SPLASH_NO_TELEMETRY") == "1", "missing SPLASH_NO_TELEMETRY"
port = int(args[args.index("--port") + 1])
kv_bf16 = "--kv-format" in args and args[args.index("--kv-format") + 1] == "bf16"
decode_tps = 72.0 if kv_bf16 else 60.0

class H(http.server.BaseHTTPRequestHandler):
    def log_message(self, *a): pass
    def do_GET(self):
        if self.path == "/ready":
            self.send_response(200); self.end_headers(); self.wfile.write(b"ok"); return
        if self.path == "/status":
            body = json.dumps({"ready": True, "memory": {"resident_bytes": 1024 * 1024 * 4096}}).encode()
            self.send_response(200); self.send_header("Content-Type", "application/json"); self.end_headers(); self.wfile.write(body); return
        if self.path == "/metrics":
            self.send_response(200); self.end_headers(); self.wfile.write(b"splash_ready 1\nsplash_memory_bytes 4294967296\n"); return
        self.send_response(404); self.end_headers()
    def do_POST(self):
        ln = int(self.headers.get("Content-Length", "0"))
        _ = self.rfile.read(ln)
        body = json.dumps({
            "choices": [{"index": 0, "message": {"role": "assistant", "content": "ok"}}],
            "timings": {"predicted_per_second": decode_tps, "prompt_per_second": 500.0, "predicted_n": 64, "predicted_ms": 1000.0},
        }).encode()
        self.send_response(200); self.send_header("Content-Type", "application/json"); self.end_headers(); self.wfile.write(body)

http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
`
	if err := os.WriteFile(stubPy, []byte(pyCode), 0o644); err != nil {
		t.Fatal(err)
	}
	splashBin := writeExecutableFile(t, filepath.Join(tmp, "splash"), fmt.Sprintf("#!/bin/sh\nexec %q %q \"$@\"\n", py, stubPy))

	dense := SplashModelFacts{
		ModelPath:       modelPath,
		Format:          "gguf",
		ModelName:       "Demo-8B",
		Arch:            "llama",
		AppleSiliconGen: 4,
		TotalRAMBytes:   32 * 1024 * 1024 * 1024,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := RunSplashTune(ctx, SplashTuneRequest{
		Executable:    splashBin,
		WorkingDir:    tmp,
		ModelPath:     modelPath,
		ServedModel:   "demo-8b",
		ContextSize:   4096,
		BaseExtraArgs: []string{"--kv-format", "int8"},
		Options:       AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "chat", BootTimeoutSeconds: 15},
		FactsOverride: &dense,
	}, nil)
	if err != nil {
		t.Fatalf("RunSplashTune(real defaultSplashProbe): %v", err)
	}
	if res.Outcome != "tuned" || res.Overlay.Args["--kv-format"] != "bf16" {
		t.Fatalf("unexpected end-to-end probe result: %+v", res)
	}
	if res.BaseDecodeTokS == nil || *res.BaseDecodeTokS != 60.0 || res.ChosenDecodeTokS == nil || *res.ChosenDecodeTokS != 72.0 {
		t.Fatalf("unexpected throughput: base=%v chosen=%v", res.BaseDecodeTokS, res.ChosenDecodeTokS)
	}
	if gotMem, _ := res.RawResult["chosen_peak_memory_mib"].(float64); gotMem < 4095 || gotMem > 4097 {
		t.Fatalf("expected 4096 MiB peak memory, got %v", res.RawResult["chosen_peak_memory_mib"])
	}
}

func lookPython3() (string, error) {
	for _, cand := range []string{"python3", "python"} {
		if isUsableExecutable(cand) {
			return cand, nil
		}
	}
	return "", errors.New("python3 not found")
}

func TestMergeSplashCLIArgsDeduplicatesFlags(t *testing.T) {
	base := []string{"serve", "--model", "local/m", "--model-dir", "/m.gguf", "--max-context", "8192", "--host", "127.0.0.1", "--port", "9999"}
	merged := mergeSplashCLIArgs(base, []string{"--kv-format", "int8", "--disable-ane"}, map[string]any{
		"--kv-format": "bf16",
		"--weights":   "auto",
	})
	joined := strings.Join(merged, " ")
	if strings.Count(joined, "--kv-format") != 1 || !strings.Contains(joined, "--kv-format bf16") {
		t.Fatalf("expected deduplicated --kv-format bf16, got %v", merged)
	}
	if !slices.Contains(merged, "--disable-ane") || !slices.Contains(merged, "--weights") {
		t.Fatalf("missing expected flags in %v", merged)
	}
}

func TestParseSplashRealMemoryEndpoints(t *testing.T) {
	// Real Splash 1.9.1 /status payload: memory_actual.peak_bytes must take precedence over disk.used_bytes.
	statusJSON := []byte(`{
		"ready": true,
		"disk": {"used_bytes": 34359738368, "capacity_bytes": 68719476736},
		"kv": {"allocated_bytes": 536870912},
		"memory_actual": {"current_bytes": 19327352832, "peak_bytes": 21474836480}
	}`)
	if got := parseSplashStatusMemoryMiB(statusJSON); got < 20479 || got > 20481 {
		t.Fatalf("parseSplashStatusMemoryMiB = %v, want 20480 MiB", got)
	}

	// Real Splash 1.9.1 /metrics payload: splash_memory_peak_bytes takes precedence over current_bytes.
	metricsText := "# HELP splash_info Splash runtime metrics.\n" +
		"splash_disk_used_bytes 34359738368\n" +
		"splash_memory_current_bytes 19327352832\n" +
		"splash_memory_peak_bytes 21474836480\n"
	if got := parseSplashMetricsMemoryMiB(metricsText); got < 20479 || got > 20481 {
		t.Fatalf("parseSplashMetricsMemoryMiB = %v, want 20480 MiB", got)
	}
}

func TestSplashGoalValidationRejectsNumericRoom(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)
	facts := SplashModelFacts{
		ModelPath:       "/models/dense.gguf",
		Format:          "gguf",
		ModelName:       "Dense-8B",
		AppleSiliconGen: 4,
		TotalRAMBytes:   32 * GiB,
	}

	for _, badGoal := range []string{"room:10240", "room:2048", "balanced"} {
		if _, err := PlanSplashTune(context.Background(), SplashTuneRequest{
			ModelPath:     facts.ModelPath,
			FactsOverride: &facts,
			Options:       AutoTuneOptions{Goal: badGoal},
		}); err == nil {
			t.Errorf("PlanSplashTune(%q): expected error, got nil", badGoal)
		}
		res, err := RunSplashTune(context.Background(), SplashTuneRequest{
			ModelPath:     facts.ModelPath,
			FactsOverride: &facts,
			Options:       AutoTuneOptions{Goal: badGoal},
			ProbeFn: func(_ context.Context, _ SplashTuneRequest, _ string, _ map[string]any, _ int) (SplashProbeResult, error) {
				t.Fatalf("ProbeFn must not run for invalid goal %q", badGoal)
				return SplashProbeResult{}, nil
			},
		}, nil)
		if err == nil || res.Outcome != "failed" {
			t.Errorf("RunSplashTune(%q): expected failed+err, got res=%+v err=%v", badGoal, res, err)
		}
	}

	for _, okGoal := range []string{"", "speed", "room", "ROOM"} {
		plan, err := PlanSplashTune(context.Background(), SplashTuneRequest{
			ModelPath:     facts.ModelPath,
			FactsOverride: &facts,
			Options:       AutoTuneOptions{Goal: okGoal},
		})
		if err != nil || !plan.Supported {
			t.Errorf("PlanSplashTune(%q): unexpected plan=%+v err=%v", okGoal, plan, err)
		}
	}
}

func TestRunSplashTunePropagatesABBAAndAllArmsFailure(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)
	facts := SplashModelFacts{
		ModelPath:       "/models/Qwen4-35B-A3B.gguf",
		Format:          "gguf",
		ModelName:       "Qwen4-35B-A3B",
		Arch:            "qwen4",
		ModelSizeBytes:  18 * GiB,
		IsMoE:           true,
		HasPLETable:     true,
		IsQwen4:         true,
		DefaultActBF16:  true,
		AppleSiliconGen: 5,
		TotalRAMBytes:   64 * GiB,
	}

	// 1. All candidate arms fail -> Outcome="failed" + splash_tune_all_arms_failed + non-nil error.
	allFailRes, allFailErr := RunSplashTune(context.Background(), SplashTuneRequest{
		ModelPath:     facts.ModelPath,
		FactsOverride: &facts,
		Options:       AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "chat"},
		ProbeFn: func(_ context.Context, _ SplashTuneRequest, armName string, _ map[string]any, _ int) (SplashProbeResult, error) {
			if armName == "baseline" {
				return SplashProbeResult{DecodeTokS: 50.0, PeakMemoryMiB: 20000}, nil
			}
			return SplashProbeResult{}, errors.New("probe timeout")
		},
	}, nil)
	if allFailErr == nil || allFailRes.Outcome != "failed" || allFailRes.ErrorCode != "splash_tune_all_arms_failed" {
		t.Fatalf("all-arms-failed: got res=%+v err=%v", allFailRes, allFailErr)
	}

	// 2. Partial arm failure with remaining arms returning no gain -> still tolerates single-arm failure and returns no_gain.
	partialRes, partialErr := RunSplashTune(context.Background(), SplashTuneRequest{
		ModelPath:     facts.ModelPath,
		FactsOverride: &facts,
		Options:       AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "chat"},
		ProbeFn: func(_ context.Context, _ SplashTuneRequest, armName string, _ map[string]any, _ int) (SplashProbeResult, error) {
			if armName == "ple_memory_off" {
				return SplashProbeResult{}, errors.New("arm crash")
			}
			return SplashProbeResult{DecodeTokS: 50.0, PeakMemoryMiB: 20000}, nil
		},
	}, nil)
	if partialErr != nil || partialRes.Outcome != "no_gain" {
		t.Fatalf("partial-arm-failure no_gain: got res=%+v err=%v", partialRes, partialErr)
	}

	// 3. Thorough ABBA confirmation probe error -> Outcome="failed" + splash_tune_confirmation_failed + non-nil error (NOT tuned!).
	abbaFailRes, abbaFailErr := RunSplashTune(context.Background(), SplashTuneRequest{
		ModelPath:     facts.ModelPath,
		FactsOverride: &facts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed", Use: "chat"},
		ProbeFn: func(_ context.Context, _ SplashTuneRequest, armName string, armArgs map[string]any, _ int) (SplashProbeResult, error) {
			if armName == "abba_cand_2" {
				return SplashProbeResult{}, errors.New("abba probe timeout")
			}
			if len(armArgs) == 0 {
				return SplashProbeResult{DecodeTokS: 50.0, PeakMemoryMiB: 20000}, nil
			}
			return SplashProbeResult{DecodeTokS: 58.0, PeakMemoryMiB: 20000}, nil
		},
	}, nil)
	if abbaFailErr == nil || abbaFailRes.Outcome != "failed" || abbaFailRes.ErrorCode != "splash_tune_confirmation_failed" {
		t.Fatalf("abba-failure: got res=%+v err=%v", abbaFailRes, abbaFailErr)
	}

	// 4. Context cancellation during ABBA still returns Outcome="cancelled" and err=nil.
	ctx, cancel := context.WithCancel(context.Background())
	abbaCancelRes, abbaCancelErr := RunSplashTune(ctx, SplashTuneRequest{
		ModelPath:     facts.ModelPath,
		FactsOverride: &facts,
		Options:       AutoTuneOptions{Mode: "thorough", Goal: "speed", Use: "chat"},
		ProbeFn: func(_ context.Context, _ SplashTuneRequest, armName string, armArgs map[string]any, _ int) (SplashProbeResult, error) {
			if armName == "abba_cand_1" {
				cancel()
				return SplashProbeResult{}, context.Canceled
			}
			if len(armArgs) == 0 {
				return SplashProbeResult{DecodeTokS: 50.0, PeakMemoryMiB: 20000}, nil
			}
			return SplashProbeResult{DecodeTokS: 58.0, PeakMemoryMiB: 20000}, nil
		},
	}, nil)
	if abbaCancelErr != nil || abbaCancelRes.Outcome != "cancelled" {
		t.Fatalf("abba-cancel: got res=%+v err=%v", abbaCancelRes, abbaCancelErr)
	}
}

func TestInspectSplashModelFactsFollowsSymlinks(t *testing.T) {
	withFakeSplashHardware(t, 4, 16*1024*1024*1024)
	tmp := t.TempDir()
	blobsDir := filepath.Join(tmp, "blobs")
	if err := os.MkdirAll(blobsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Symlinked safetensors blob inside MLX snapshot directory (HF Hub layout).
	mlxDir := filepath.Join(tmp, "snapshot-moe")
	if err := os.MkdirAll(mlxDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mlxDir, "config.json"), []byte(`{"model_type":"qwen3_moe","num_local_experts":64}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sfBlob := filepath.Join(blobsDir, "sha256-weight")
	const sfTargetSize = int64(6) << 30 // 6 GiB sparse file
	sfFile, err := os.Create(sfBlob)
	if err != nil {
		t.Fatal(err)
	}
	if err := sfFile.Truncate(sfTargetSize); err != nil {
		_ = sfFile.Close()
		t.Fatal(err)
	}
	_ = sfFile.Close()
	if err := os.Symlink(sfBlob, filepath.Join(mlxDir, "model.safetensors")); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation unavailable on Windows: %v", err)
		}
		t.Fatal(err)
	}

	mlxFacts, err := InspectSplashModelFacts(mlxDir, nil)
	if err != nil {
		t.Fatalf("InspectSplashModelFacts(symlinked mlx): %v", err)
	}
	if mlxFacts.ModelSizeBytes != sfTargetSize {
		t.Fatalf("symlinked MLX ModelSizeBytes = %d, want %d", mlxFacts.ModelSizeBytes, sfTargetSize)
	}

	// 2. Symlinked split GGUF parts.
	ggufDir := filepath.Join(tmp, "gguf-links")
	if err := os.MkdirAll(ggufDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw1 := buildTestGGUF(t, []testGGUFKV{
		{"general.name", 8, "Symlink-Split"},
		{"general.architecture", 8, "llama"},
	})
	part1Blob := filepath.Join(blobsDir, "part1.bin")
	part2Blob := filepath.Join(blobsDir, "part2.bin")
	if err := os.WriteFile(part1Blob, raw1, 0o644); err != nil {
		t.Fatal(err)
	}
	const part2Size = int64(8192)
	if err := os.WriteFile(part2Blob, make([]byte, part2Size), 0o644); err != nil {
		t.Fatal(err)
	}
	link1 := filepath.Join(ggufDir, "Model-Q4-00001-of-00002.gguf")
	link2 := filepath.Join(ggufDir, "Model-Q4-00002-of-00002.gguf")
	if err := os.Symlink(part1Blob, link1); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(part2Blob, link2); err != nil {
		t.Fatal(err)
	}

	ggufFacts, err := InspectSplashModelFacts(link1, nil)
	if err != nil {
		t.Fatalf("InspectSplashModelFacts(symlinked split gguf): %v", err)
	}
	wantGGUFSize := int64(len(raw1)) + part2Size
	if ggufFacts.ModelSizeBytes != wantGGUFSize {
		t.Fatalf("symlinked split GGUF ModelSizeBytes = %d, want %d", ggufFacts.ModelSizeBytes, wantGGUFSize)
	}
}

func buildTestGGUFWithTensors(t *testing.T, kvs []testGGUFKV, tensorNames []string) []byte {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(tensorNames)))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	for _, kv := range kvs {
		writeStr(kv.key)
		_ = binary.Write(&buf, binary.LittleEndian, kv.kind)
		switch kv.kind {
		case 4:
			_ = binary.Write(&buf, binary.LittleEndian, kv.val.(uint32))
		case 7:
			b := uint8(0)
			if kv.val.(bool) {
				b = 1
			}
			_ = binary.Write(&buf, binary.LittleEndian, b)
		case 8:
			writeStr(kv.val.(string))
		default:
			t.Fatalf("unsupported kind %d", kv.kind)
		}
	}
	for i, name := range tensorNames {
		writeStr(name)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(4))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(0))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(i*16))
	}
	return buf.Bytes()
}

func TestInspectSplashModelFactsDefaultDraftCache(t *testing.T) {
	withFakeSplashHardware(t, 5, 64*1024*1024*1024)
	tmp := t.TempDir()
	shard1 := filepath.Join(tmp, "Qwen4-35B-A3B-UD-IQ4_XS-00001-of-00002.gguf")
	shard2 := filepath.Join(tmp, "Qwen4-35B-A3B-UD-IQ4_XS-00002-of-00002.gguf")
	raw1 := buildTestGGUFWithTensors(t, []testGGUFKV{
		{"general.name", 8, "Qwen4-35B-A3B"},
		{"general.architecture", 8, "qwen4exp"},
		{"split.no", 4, uint32(0)},
		{"split.count", 4, uint32(2)},
		{"qwen4exp.expert_count", 4, uint32(256)},
		{"qwen4exp.ssm.state_size", 4, uint32(16)},
		{"qwen4exp.ple.embedding_length", 4, uint32(256)},
	}, []string{"token_embd.weight"})
	raw2 := buildTestGGUFWithTensors(t, []testGGUFKV{
		{"general.architecture", 8, "qwen4exp"},
		{"split.no", 4, uint32(1)},
		{"split.count", 4, uint32(2)},
	}, []string{SplashPLETensorName})
	if err := os.WriteFile(shard1, raw1, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(shard2, raw2, 0o644); err != nil {
		t.Fatal(err)
	}

	const rev = "c5a9152602aa9af9165e518f1df3aa09688217fe"
	checkPlan := func(t *testing.T, extraArgs []string, want bool) {
		t.Helper()
		facts, err := InspectSplashModelFacts(shard1, extraArgs)
		if err != nil {
			t.Fatalf("InspectSplashModelFacts: %v", err)
		}
		if facts.Arch != "qwen4exp" || !facts.IsQwen4 || !facts.HasPLETable {
			t.Fatalf("unexpected qwen4exp facts: %+v", facts)
		}
		plan, err := PlanSplashTune(context.Background(), SplashTuneRequest{
			ModelPath: shard1, BaseExtraArgs: extraArgs, FactsOverride: &facts,
			Options: AutoTuneOptions{Mode: "thorough", Goal: "speed", Use: "chat"},
		})
		if err != nil {
			t.Fatalf("PlanSplashTune: %v", err)
		}
		hasArm := false
		for _, arm := range plan.Try {
			if arm.Name == "verify_rows_all" {
				hasArm = true
			}
		}
		if facts.HasDraftModel != want || hasArm != want {
			t.Fatalf("draft detection mismatch: HasDraftModel=%t verify_rows_all=%t want=%t facts=%+v", facts.HasDraftModel, hasArm, want, facts)
		}
	}

	for _, tc := range []struct {
		name      string
		setup     func(t *testing.T)
		extraArgs []string
		want      bool
	}{
		{"normal", func(t *testing.T) {
			writeTestDraftSnapshot(t, os.Getenv("HF_HUB_CACHE"), SplashDefaultDraftRepo, rev, true)
		}, nil, true},
		{"unreferenced", func(t *testing.T) {
			writeTestDraftSnapshot(t, os.Getenv("HF_HUB_CACHE"), SplashDefaultDraftRepo, rev, false)
		}, nil, false},
		{"override", func(t *testing.T) {
			writeTestDraftSnapshot(t, filepath.Join(os.Getenv("HF_HOME"), "hub"), SplashDefaultDraftRepo, rev, true)
		}, nil, false},
		{"former", func(t *testing.T) {
			writeTestDraftSnapshot(t, os.Getenv("HF_HUB_CACHE"), splashQwen4DraftRepos[1], rev, true)
		}, nil, true},
		{"online", func(t *testing.T) {
			t.Setenv("HF_HUB_OFFLINE", "0")
		}, nil, false},
		{"explicit", func(t *testing.T) {}, []string{"--draft-model", "/models/draft.gguf"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateSplashHubEnv(t)
			tc.setup(t)
			checkPlan(t, tc.extraArgs, tc.want)
		})
	}
}

func isolateSplashHubEnv(t *testing.T) {
	t.Helper()
	envRoot := t.TempDir()
	for _, key := range []string{"HOME", "HF_HOME", "HF_HUB_CACHE", "HUGGINGFACE_HUB_CACHE", "XDG_CACHE_HOME"} {
		t.Setenv(key, filepath.Join(envRoot, key))
	}
	t.Setenv("HF_HUB_OFFLINE", "1")
}

func writeTestDraftSnapshot(t *testing.T, root, repo, rev string, ref bool) {
	t.Helper()
	base := filepath.Join(root, "models--"+strings.ReplaceAll(repo, "/", "--"))
	snap := filepath.Join(base, "snapshots", rev)
	if err := os.MkdirAll(snap, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"config.json": `{"model_type":"qwen4"}`, "model.safetensors": "weights"} {
		if err := os.WriteFile(filepath.Join(snap, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if ref {
		if err := os.MkdirAll(filepath.Join(base, "refs"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, "refs", "main"), []byte(rev), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSplashDefaultDraftAvailableInstallationEnv(t *testing.T) {
	isolateSplashHubEnv(t)
	installRoot := filepath.Join(t.TempDir(), "installed-hub")
	writeTestDraftSnapshot(t, installRoot, SplashDefaultDraftRepo, "c5a9152602aa9af9165e518f1df3aa09688217fe", true)
	if SplashDefaultDraftAvailable(nil) {
		t.Fatal("process env cache root is empty; installation env should be required")
	}
	if !SplashDefaultDraftAvailable(map[string]string{"HF_HUB_CACHE": installRoot}) {
		t.Fatal("installation env HF_HUB_CACHE snapshot should be detected")
	}
}

func TestSplashNamedTraitsDoNotClaimMissingPLEAndPlanRejects(t *testing.T) {
	withFakeSplashHardware(t, 5, 64*1024*1024*1024)
	isolateSplashHubEnv(t)
	tmp := t.TempDir()
	model := filepath.Join(tmp, "Qwen4-35B-A3B-Fable-5-Coding-Distilled-GGUF-Q4_K_M.gguf")
	raw := buildTestGGUFWithTensors(t, []testGGUFKV{
		{"general.name", 8, "Qwen4-35B-A3B-Fable-5"},
		{"general.architecture", 8, "qwen4exp"},
		{"qwen4exp.expert_count", 4, uint32(256)},
		{"qwen4exp.ple.embedding_length", 4, uint32(256)},
	}, []string{"token_embd.weight"})
	if err := os.WriteFile(model, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	facts, err := InspectSplashModelFacts(model, nil)
	if err != nil {
		t.Fatalf("InspectSplashModelFacts: %v", err)
	}
	if facts.HasPLETable {
		t.Fatalf("expected missing PLE tensor to keep HasPLETable=false, got %+v", facts)
	}
	direct := SplashModelFacts{ModelPath: model, ModelName: "Qwen4-35B-A3B-Fable-5", Arch: "qwen4exp", pleTensorChecked: true, pleTensorPresent: false}
	applySplashNamedModelTraits(&direct)
	if direct.HasPLETable || !direct.IsQwen4 || !direct.HasRecurrentState || !direct.IsMoE {
		t.Fatalf("applySplashNamedModelTraits overrode verified missing PLE: %+v", direct)
	}
	_, err = PlanSplashTune(context.Background(), SplashTuneRequest{
		ModelPath: model, FactsOverride: &facts,
		Options: AutoTuneOptions{Mode: "quick", Goal: "speed", Use: "chat"},
	})
	if err == nil || !strings.Contains(err.Error(), SplashPLETensorName) || !strings.Contains(err.Error(), "llama.cpp") {
		t.Fatalf("expected actionable missing-PLE preflight error, got %v", err)
	}
}
