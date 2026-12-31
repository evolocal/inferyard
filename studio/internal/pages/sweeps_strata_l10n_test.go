package pages

import (
	"context"
	"testing"

	"inferyard/internal/tuning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestAllBuiltinAutoTunePlansHaveLocalizedArmsAndSkipReasons(t *testing.T) {
	const giB = int64(1) << 30
	llamaMetalRich := &tuning.LlamaModelFacts{
		ModelPath: "/models/qwen3-8b.gguf", ModelName: "Qwen3-8B", Arch: "qwen3",
		ModelSizeBytes: 5 * giB, Backend: "metal", System: "Darwin", NumCPU: 8, TotalRAMBytes: 64 * giB,
	}
	llamaCPUSmall := &tuning.LlamaModelFacts{
		ModelPath: "/models/qwen3-8b.gguf", ModelName: "Qwen3-8B", Arch: "qwen3",
		ModelSizeBytes: 5 * giB, Backend: "cpu", System: "Linux", NumCPU: 2, TotalRAMBytes: 8 * giB,
	}
	mlxStd := &tuning.MLXModelFacts{
		ModelPath: "/models/qwen3-8b-mlx", ModelName: "Qwen3-8B-MLX", Arch: "qwen3",
		ModelSizeBytes: 5 * giB, HasRecurrentState: false, TotalRAMBytes: 64 * giB,
	}
	mlxRecurrent := &tuning.MLXModelFacts{
		ModelPath: "/models/qwen3-next-mlx", ModelName: "Qwen3-Next-MLX", Arch: "qwen3_next",
		ModelSizeBytes: 12 * giB, HasRecurrentState: true, TotalRAMBytes: 64 * giB,
	}
	vllmCUDARich := &tuning.VLLMModelFacts{
		ModelPath: "/models/qwen3-8b-hf", ModelName: "Qwen3-8B-HF", Arch: "qwen3",
		ModelSizeBytes: 8 * giB, Backend: "cuda", System: "Linux", TotalRAMBytes: 128 * giB, GPUVRAMBytes: 80 * giB,
	}
	vllmCUDATight := &tuning.VLLMModelFacts{
		ModelPath: "/models/qwen3-14b-hf", ModelName: "Qwen3-14B-HF", Arch: "qwen3",
		ModelSizeBytes: 16 * giB, Backend: "cuda", System: "Linux", TotalRAMBytes: 64 * giB, GPUVRAMBytes: 24 * giB,
	}
	vllmCPU := &tuning.VLLMModelFacts{
		ModelPath: "/models/qwen3-8b-hf", ModelName: "Qwen3-8B-HF", Arch: "qwen3",
		ModelSizeBytes: 8 * giB, Backend: "cpu", System: "Linux", TotalRAMBytes: 64 * giB,
	}
	splashQwen4M5 := &tuning.SplashModelFacts{
		ModelPath: "/models/qwen4.gguf", Format: "gguf", ModelName: "Qwen4-35B-A3B", Arch: "qwen4exp",
		ModelSizeBytes: 20 * giB, IsMoE: true, HasRecurrentState: true, HasPLETable: true, HasVision: true,
		IsQwen4: true, DefaultActBF16: true, HasDraftModel: false, AppleSiliconGen: 5, TotalRAMBytes: 128 * giB,
	}
	splashQwen4M4Tight := &tuning.SplashModelFacts{
		ModelPath: "/models/qwen4.gguf", Format: "gguf", ModelName: "Qwen4-35B-A3B", Arch: "qwen4exp",
		ModelSizeBytes: 10 * giB, IsMoE: true, HasRecurrentState: true, HasPLETable: true, HasVision: false,
		IsQwen4: true, DefaultActBF16: true, HasDraftModel: false, AppleSiliconGen: 4, TotalRAMBytes: 16 * giB,
	}
	splashDenseM4 := &tuning.SplashModelFacts{
		ModelPath: "/models/dense-vl.gguf", Format: "gguf", ModelName: "Dense-8B-VL", Arch: "qwen3",
		ModelSizeBytes: 6 * giB, IsMoE: false, HasRecurrentState: false, HasPLETable: false, HasVision: true,
		DefaultActBF16: false, HasDraftModel: true, AppleSiliconGen: 4, TotalRAMBytes: 16 * giB,
	}
	splashMuseM5 := &tuning.SplashModelFacts{
		ModelPath: "/models/muse.gguf", Format: "gguf", ModelName: "Muse-Glimmer", Arch: "muse",
		ModelSizeBytes: 8 * giB, IsMoE: false, HasRecurrentState: false, HasPLETable: false, HasVision: false,
		IsMuseGlimmer: true, DefaultActBF16: false, HasDraftModel: false, AppleSiliconGen: 5, TotalRAMBytes: 64 * giB,
	}

	cases := []struct {
		name string
		req  tuning.CLITuneRequest
	}{
		{"llama_metal_quick_speed_lossless", tuning.CLITuneRequest{Family: "llama-cpp", FactsOverride: llamaMetalRich, Options: tuning.AutoTuneOptions{Mode: "quick", Goal: "speed"}}},
		{"llama_metal_quick_speed_lossy", tuning.CLITuneRequest{Family: "llama-cpp", FactsOverride: llamaMetalRich, Options: tuning.AutoTuneOptions{Mode: "quick", Goal: "speed", AllowLossy: true}}},
		{"llama_metal_thorough_speed_lossy", tuning.CLITuneRequest{Family: "llama-cpp", FactsOverride: llamaMetalRich, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowLossy: true}}},
		{"llama_metal_thorough_room_lossless", tuning.CLITuneRequest{Family: "llama-cpp", FactsOverride: llamaMetalRich, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "room"}}},
		{"llama_metal_thorough_room_lossy", tuning.CLITuneRequest{Family: "llama-cpp", FactsOverride: llamaMetalRich, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "room", AllowLossy: true}}},
		{"llama_cpu_thorough_speed", tuning.CLITuneRequest{Family: "llama-cpp", FactsOverride: llamaCPUSmall, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed"}}},
		{"llama_cpu_thorough_room", tuning.CLITuneRequest{Family: "llama-cpp", FactsOverride: llamaCPUSmall, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "room"}}},

		{"mlx_std_quick_speed_lossless", tuning.CLITuneRequest{Family: "mlx-lm", FactsOverride: mlxStd, Options: tuning.AutoTuneOptions{Mode: "quick", Goal: "speed"}}},
		{"mlx_std_quick_speed_lossy", tuning.CLITuneRequest{Family: "mlx-lm", FactsOverride: mlxStd, Options: tuning.AutoTuneOptions{Mode: "quick", Goal: "speed", AllowLossy: true}}},
		{"mlx_std_thorough_speed_lossy", tuning.CLITuneRequest{Family: "mlx-lm", FactsOverride: mlxStd, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowLossy: true}}},
		{"mlx_std_thorough_room_lossless", tuning.CLITuneRequest{Family: "mlx-lm", FactsOverride: mlxStd, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "room"}}},
		{"mlx_std_thorough_room_lossy", tuning.CLITuneRequest{Family: "mlx-lm", FactsOverride: mlxStd, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "room", AllowLossy: true}}},
		{"mlx_recurrent_thorough_speed_lossy", tuning.CLITuneRequest{Family: "mlx-lm", FactsOverride: mlxRecurrent, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowLossy: true}}},

		{"vllm_cuda_quick_speed_lossy", tuning.CLITuneRequest{Family: "vllm", FactsOverride: vllmCUDARich, Options: tuning.AutoTuneOptions{Mode: "quick", Goal: "speed", AllowLossy: true}}},
		{"vllm_cuda_thorough_speed_lossless", tuning.CLITuneRequest{Family: "vllm", FactsOverride: vllmCUDARich, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed"}}},
		{"vllm_cuda_thorough_speed_lossy", tuning.CLITuneRequest{Family: "vllm", FactsOverride: vllmCUDARich, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowLossy: true}}},
		{"vllm_cuda_thorough_room_lossless", tuning.CLITuneRequest{Family: "vllm", FactsOverride: vllmCUDARich, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "room"}}},
		{"vllm_cuda_thorough_room_lossy", tuning.CLITuneRequest{Family: "vllm", FactsOverride: vllmCUDARich, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "room", AllowLossy: true}}},
		{"vllm_cuda_tight_room", tuning.CLITuneRequest{Family: "vllm", FactsOverride: vllmCUDATight, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "room"}}},
		{"vllm_cpu_speed", tuning.CLITuneRequest{Family: "vllm", FactsOverride: vllmCPU, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed"}}},
		{"vllm_cpu_room", tuning.CLITuneRequest{Family: "vllm", FactsOverride: vllmCPU, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "room"}}},

		{"splash_qwen4_m5_quick_speed_strict", tuning.CLITuneRequest{Family: "splash", FactsOverride: splashQwen4M5, Options: tuning.AutoTuneOptions{Mode: "quick", Goal: "speed"}}},
		{"splash_qwen4_m5_quick_speed_all", tuning.CLITuneRequest{Family: "splash", FactsOverride: splashQwen4M5, Options: tuning.AutoTuneOptions{Mode: "quick", Goal: "speed", AllowSmallDifferences: true, AllowLossy: true}}},
		{"splash_qwen4_m5_thorough_speed_all", tuning.CLITuneRequest{Family: "splash", FactsOverride: splashQwen4M5, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowSmallDifferences: true, AllowLossy: true}}},
		{"splash_qwen4_m5_thorough_room_strict", tuning.CLITuneRequest{Family: "splash", FactsOverride: splashQwen4M5, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "room"}}},
		{"splash_qwen4_m5_thorough_room_all", tuning.CLITuneRequest{Family: "splash", FactsOverride: splashQwen4M5, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "room", AllowSmallDifferences: true, AllowLossy: true}}},
		{"splash_qwen4_m4_tight_speed", tuning.CLITuneRequest{Family: "splash", FactsOverride: splashQwen4M4Tight, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowSmallDifferences: true}}},
		{"splash_dense_m4_mmproj_strict", tuning.CLITuneRequest{Family: "splash", FactsOverride: splashDenseM4, BaseExtraArgs: []string{"--mmproj", "/models/mmproj.gguf"}, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed"}}},
		{"splash_dense_m4_mmproj_all", tuning.CLITuneRequest{Family: "splash", FactsOverride: splashDenseM4, BaseExtraArgs: []string{"--mmproj", "/models/mmproj.gguf"}, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowSmallDifferences: true, AllowLossy: true}}},
		{"splash_dense_m4_room_all", tuning.CLITuneRequest{Family: "splash", FactsOverride: splashDenseM4, BaseExtraArgs: []string{"--mmproj", "/models/mmproj.gguf"}, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "room", AllowSmallDifferences: true, AllowLossy: true}}},
		{"splash_muse_m5_strict", tuning.CLITuneRequest{Family: "splash", FactsOverride: splashMuseM5, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed"}}},
		{"splash_muse_m5_all", tuning.CLITuneRequest{Family: "splash", FactsOverride: splashMuseM5, Options: tuning.AutoTuneOptions{Mode: "thorough", Goal: "speed", AllowSmallDifferences: true, AllowLossy: true}}},
	}

	seenTryArms := map[string]bool{}
	seenSkipReasons := map[string]bool{}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := tuning.PlanCLITune(context.Background(), tc.req)
			if err != nil {
				t.Fatalf("PlanCLITune failed: %v", err)
			}
			if !plan.Supported {
				t.Fatalf("expected supported plan, got unsupported: %q", plan.UnsupportedReason)
			}

			restoreZh := l10n.SetTestLocale(l10n.LanguageZhHans)
			for _, arm := range plan.Try {
				seenTryArms[arm.Name] = true
				lbl := localizedAutoTuneArmLabel(arm)
				if lbl == "" || lbl == arm.Name || lbl == arm.Description || !containsCJK(lbl) {
					t.Errorf("zh-Hans arm %q label=%q (desc=%q) not properly localized", arm.Name, lbl, arm.Description)
				}
			}
			for _, sk := range plan.Skipped {
				seenSkipReasons[sk.Reason] = true
				name := localizedAutoTuneArmName(sk.Name)
				reason := localizedAutoTuneSkipReason(sk.Reason)
				if name == "" || name == sk.Name || !containsCJK(name) {
					t.Errorf("zh-Hans skipped arm %q name=%q not properly localized", sk.Name, name)
				}
				if reason == "" || reason == sk.Reason || !containsCJK(reason) {
					t.Errorf("zh-Hans skipped arm %q reason=%q (raw=%q) not properly localized", sk.Name, reason, sk.Reason)
				}
			}
			restoreZh()

			restoreEn := l10n.SetTestLocale(l10n.LanguageEn)
			for _, arm := range plan.Try {
				lbl := localizedAutoTuneArmLabel(arm)
				if lbl == "" || lbl == arm.Name {
					t.Errorf("en arm %q label=%q should be non-empty and not equal raw name", arm.Name, lbl)
				}
			}
			for _, sk := range plan.Skipped {
				name := localizedAutoTuneArmName(sk.Name)
				reason := localizedAutoTuneSkipReason(sk.Reason)
				if name == "" || reason == "" {
					t.Errorf("en skipped arm %q produced empty name=%q or reason=%q", sk.Name, name, reason)
				}
			}
			restoreEn()
		})
	}

	if len(seenTryArms) < 30 {
		t.Errorf("expected comprehensive coverage of built-in arms across all 4 engines, only saw %d: %v", len(seenTryArms), seenTryArms)
	}
	if len(seenSkipReasons) < 25 {
		t.Errorf("expected comprehensive coverage of built-in skip reasons, only saw %d", len(seenSkipReasons))
	}

	t.Run("all_static_l10n_table_keys_exist_in_en_and_zh_hans", func(t *testing.T) {
		checkMap := func(label string, m map[string]string) {
			for raw, key := range m {
				for _, lang := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
					if !l10n.HasMessage(lang, key) {
						t.Errorf("%s[%q] -> missing %s key %q", label, raw, lang, key)
					}
				}
			}
		}
		checkMap("autoTuneSkipReasonKeys", autoTuneSkipReasonKeys)
		checkMap("autoTuneProgressExactKeys", autoTuneProgressExactKeys)
		checkMap("autoTuneProgressPhaseKeys", autoTuneProgressPhaseKeys)
		for _, extraKey := range []string{
			"sweep.strata.arm.threads_perf",
			"sweep.strata.arm.threads_perf_val",
			"sweep.strata.skip.no_draft_model_default_missing",
			"sweep.strata.progress.baseline_speed",
			"sweep.strata.progress.testing_combination",
			"sweep.strata.progress.testing_arm",
			"sweep.strata.progress.combination_result",
			"sweep.strata.progress.arm_result",
			"sweep.strata.progress.tuned_summary",
			"sweep.strata.result.leaning_thermal",
			"sweep.strata.result.leaning_thermal_desc",
		} {
			for _, lang := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
				if !l10n.HasMessage(lang, extraKey) {
					t.Errorf("missing %s key %q", lang, extraKey)
				}
			}
		}
	})
}

func TestAutoTunePlanPreviewAndProgressLocalizedInZhHansHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	newLlamaState := func() (*viewState, core.EngineAsset, core.ModelAsset) {
		eng := core.EngineAsset{Name: "llama.cpp · b5000", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama/llama-server"}
		mod := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-8B-Q4_K_M.gguf"}
		s := t3SweepState(eng, mod)
		s.ready.Workspace.Initialized = true
		s.progress = &inferyard.WorkspaceProgress{}
		return s, eng, mod
	}

	t.Run("llama_cpp_real_plan_preview_and_skipped_fold_in_zh_hans", func(t *testing.T) {
		s, _, mod := newLlamaState()
		var lastPlan tuning.AutoTunePlan
		s.strataTuneState().planFn = func(ctx context.Context, _, _ string, ctxSize int64, opts tuning.AutoTuneOptions) (tuning.AutoTunePlan, *core.ApiError) {
			p, err := tuning.PlanCLITune(ctx, tuning.CLITuneRequest{
				Family:      "llama-cpp",
				ModelPath:   mod.Path,
				ServedModel: mod.Name,
				ContextSize: int(ctxSize),
				Options:     opts,
				FactsOverride: &tuning.LlamaModelFacts{
					ModelPath:      mod.Path,
					ModelName:      mod.Name,
					Arch:           "qwen3",
					ModelSizeBytes: 5 << 30,
					Backend:        "metal",
					System:         "Darwin",
					NumCPU:         8,
					TotalRAMBytes:  64 << 30,
				},
			})
			if err != nil {
				return tuning.AutoTunePlan{}, &core.ApiError{Code: "internal_error", Message: err.Error()}
			}
			lastPlan = p
			return p, nil
		}

		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1600)
		requireTexts(t, tt,
			tr("sweep.strata.arm.flash_attn_on"),
			tr("sweep.strata.arm.batch_2048"),
			tr("sweep.strata.arm.ubatch_1024"),
			"CPU 线程数 4",
			tr("sweep.strata.arm.no_mmap"),
			trf("sweep.strata.plan.skipped", "count", len(lastPlan.Skipped)),
		)
		for _, arm := range lastPlan.Try {
			if arm.Description != "" {
				requireNoTexts(t, tt, arm.Description)
			}
		}

		click(t, tt, trf("sweep.strata.plan.skipped", "count", len(lastPlan.Skipped)))
		bumpTestTester(tt)
		settleFrames(tt)
		requireTexts(t, tt,
			tr("sweep.strata.arm.kv_q8_0"),
			tr("sweep.strata.arm.kv_q4_0"),
			tr("sweep.strata.skip.requires_allow_lossy"),
		)
		for _, sk := range lastPlan.Skipped {
			requireNoTexts(t, tt, sk.Reason)
		}
	})

	t.Run("unsupported_plan_and_result_localize_known_error_codes_in_zh_hans", func(t *testing.T) {
		unsupportedCases := []struct {
			code    string
			raw     string
			wantKey string
		}{
			{"local_engine_requires_darwin_arm64", "Splash requires Apple Silicon macOS (darwin/arm64)", "err.local.requires_darwin_arm64"},
			{"local_engine_platform_unsupported", "engine family unsupported on this platform", "err.local.family_unsupported"},
			{"platform_unsupported", "platform unsupported for this engine", "err.unsupported_platform"},
		}
		for _, tc := range unsupportedCases {
			s, eng, mod := newLlamaState()
			s.strataTuneState().planFn = func(context.Context, string, string, int64, tuning.AutoTuneOptions) (tuning.AutoTunePlan, *core.ApiError) {
				return tuning.AutoTunePlan{Supported: false, ErrorCode: tc.code, UnsupportedReason: tc.raw}, nil
			}
			tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1400)
			requireTexts(t, tt, tr("sweep.strata.plan.ineligible"), tr(tc.wantKey))
			requireNoTexts(t, tt, tc.raw)

			s.strataTuneState().job = &core.StrataAutoTuneJob{
				ID: "job-unsup-" + tc.code, Family: "llama-cpp", State: core.StrataTuneStateDone,
				Engine: eng.Name, Model: mod.Name, ContextSize: 8192,
				Result: &tuning.AutoTuneResult{Supported: false, Outcome: "unsupported", ErrorCode: tc.code, Message: tc.raw},
			}
			bumpTestTester(tt)
			settleFrames(tt)
			requireTexts(t, tt, tr("sweep.strata.result.unsupported"), tr(tc.wantKey))
			requireNoTexts(t, tt, tc.raw)
		}
	})

	t.Run("running_progress_messages_localized_in_zh_hans", func(t *testing.T) {
		s, eng, mod := newLlamaState()
		st := s.strataTuneState()
		st.job = &core.StrataAutoTuneJob{
			ID: "job-zh-prog", Family: "llama-cpp", State: core.StrataTuneStateRunning,
			Engine: eng.Name, Model: mod.Name, ContextSize: 8192,
			Progress: tuning.AutoTuneProgress{Step: 1, TotalSteps: 6, Message: "measuring baseline performance"},
		}
		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1200)

		steps := []struct {
			prog   tuning.AutoTuneProgress
			want   string
			forbid string
		}{
			{
				prog:   tuning.AutoTuneProgress{Step: 1, TotalSteps: 6, Phase: "baseline", CurrentArm: "baseline", Message: "measuring baseline performance"},
				want:   tr("sweep.strata.progress.measuring_baseline"),
				forbid: "measuring baseline performance",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 1, TotalSteps: 6, Phase: "baseline", CurrentArm: "baseline", Message: "baseline 42.50 tok/s"},
				want:   trf("sweep.strata.progress.baseline_speed", "speed", "42.50"),
				forbid: "baseline 42.50 tok/s",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 2, TotalSteps: 6, Phase: "evaluating", CurrentArm: "flash_attn_on", Message: "testing flash_attn_on"},
				want:   trf("sweep.strata.progress.testing_arm", "arm", tr("sweep.strata.arm.flash_attn_on")),
				forbid: "testing flash_attn_on",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 2, TotalSteps: 6, Phase: "evaluating", CurrentArm: "flash_attn_on", Message: "flash_attn_on: 48.10 tok/s (+13.2%)"},
				want:   trf("sweep.strata.progress.arm_result", "arm", tr("sweep.strata.arm.flash_attn_on"), "speed", "48.10", "gain", "+13.2%"),
				forbid: "flash_attn_on: 48.10 tok/s (+13.2%)",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 3, TotalSteps: 6, Phase: "combining", CurrentArm: "combination", Message: "testing combination of 2 winning arms"},
				want:   trf("sweep.strata.progress.testing_combination", "count", "2"),
				forbid: "testing combination of 2 winning arms",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 4, TotalSteps: 6, Phase: "confirming", CurrentArm: "combination", Message: "running paired ABBA confirmation"},
				want:   tr("sweep.strata.progress.confirming_abba"),
				forbid: "running paired ABBA confirmation",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 4, TotalSteps: 6, Phase: "confirming", CurrentArm: "combination", Message: "waiting for thermal washout between ABBA blocks"},
				want:   tr("sweep.strata.progress.abba_washout"),
				forbid: "waiting for thermal washout between ABBA blocks",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 6, TotalSteps: 6, Phase: "done", CurrentArm: "combination", Message: "ABBA thermal carryover or throttling exceeded limit; downgraded to leaning"},
				want:   tr("sweep.strata.progress.abba_thermal_carryover"),
				forbid: "ABBA thermal carryover or throttling exceeded limit; downgraded to leaning",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 3, TotalSteps: 6, Phase: "evaluating", CurrentArm: "no_mmap", Message: "arm skipped (probe failed)"},
				want:   tr("sweep.strata.progress.arm_probe_failed"),
				forbid: "arm skipped (probe failed)",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 3, TotalSteps: 6, Phase: "evaluating", CurrentArm: "no_mmap", Message: "arm skipped (invalid throughput)"},
				want:   tr("sweep.strata.progress.arm_invalid_throughput"),
				forbid: "arm skipped (invalid throughput)",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 4, TotalSteps: 6, Phase: "combining", CurrentArm: "combination", Message: "combination failed; keeping best single arm"},
				want:   tr("sweep.strata.progress.combination_failed"),
				forbid: "combination failed; keeping best single arm",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 4, TotalSteps: 6, Phase: "combining", CurrentArm: "combination", Message: "combination: 50.00 tok/s (+17.6%)"},
				want:   trf("sweep.strata.progress.combination_result", "speed", "50.00", "gain", "+17.6%"),
				forbid: "combination: 50.00 tok/s (+17.6%)",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 6, TotalSteps: 6, Phase: "done", CurrentArm: "combination", Message: "tuned +17.6% (42.50 -> 50.00 tok/s)"},
				want:   trf("sweep.strata.progress.tuned_summary", "gain", "+17.6%", "base", "42.50", "tuned", "50.00"),
				forbid: "tuned +17.6% (42.50 -> 50.00 tok/s)",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 6, TotalSteps: 6, Phase: "done", CurrentArm: "kv_nvfp4", Message: "tuned -2.0% (50.00 -> 49.00 tok/s)"},
				want:   trf("sweep.strata.progress.tuned_summary", "gain", "-2.0%", "base", "50.00", "tuned", "49.00"),
				forbid: "提速",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 2, TotalSteps: 6, Phase: "evaluating", CurrentArm: "prefill", Message: "Testing prefill"},
				want:   trf("sweep.strata.progress.testing_arm", "arm", "prefill"),
				forbid: "Testing prefill",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 2, TotalSteps: 6, Phase: "evaluating", CurrentArm: "flash_attn_on"},
				want:   tr("sweep.strata.arm.flash_attn_on"),
				forbid: "flash_attn_on",
			},
			{
				prog:   tuning.AutoTuneProgress{Step: 2, TotalSteps: 6, Phase: "evaluating"},
				want:   tr("sweep.strata.progress.phase_evaluating"),
				forbid: "evaluating",
			},
		}

		for _, step := range steps {
			st.job.Progress = step.prog
			bumpTestTester(tt)
			settleFrames(tt)
			requireTexts(t, tt, step.want)
			if step.forbid != "" {
				requireNoTexts(t, tt, step.forbid)
			}
		}
	})

	t.Run("external_unknown_arms_and_skip_reasons_fallback_gracefully", func(t *testing.T) {
		s, _, _ := newStrataSweepTestState()
		est := 6.0
		s.strataTuneState().planFn = func(context.Context, string, string, int64, tuning.StrataTuneOptions) (tuning.StrataTunePlan, *core.ApiError) {
			return tuning.StrataTunePlan{
				Supported: true, EstimatedMinutes: &est,
				Try: []tuning.StrataTunePlanArm{
					{Name: "kv_resident_64k", Description: "Keep 64K KV cache resident", Knob: "--kv-resident", Value: "64k", AnswerClass: "exact"},
					{Name: "kv_resident_bare", Knob: "--kv-bare", AnswerClass: "exact"},
				},
				Skipped: []tuning.StrataTunePlanSkipped{
					{Name: "kv_resident_64k", Reason: "unsupported custom device topology"},
				},
			}, nil
		}

		tt := t3Render(t, func() { _ = s.sweepSelection() }, 1200, 1400)
		requireTexts(t, tt, "Keep 64K KV cache resident", "kv_resident_bare", trf("sweep.strata.plan.skipped", "count", 1))

		click(t, tt, trf("sweep.strata.plan.skipped", "count", 1))
		bumpTestTester(tt)
		settleFrames(tt)
		requireTexts(t, tt, "kv_resident_64k", "unsupported custom device topology")

		if got := localizedAutoTuneProgressDetail(tuning.StrataTuneProgress{Message: "probing custom external stage"}); got != "probing custom external stage" {
			t.Errorf("expected unknown progress message preserved verbatim, got %q", got)
		}
		if got := localizedAutoTuneArmName("FLASH_ATTN_ON"); got != tr("sweep.strata.arm.flash_attn_on") {
			t.Errorf("expected case-insensitive arm lookup, got %q", got)
		}
		if got := localizedAutoTuneArmName("threads_perf_val"); got != "threads_perf_val" {
			t.Errorf("expected internal template key threads_perf_val not matched directly, got %q", got)
		}
	})

	t.Run("swp_value_summary_localizes_auto_original_all_in_zh_hans", func(t *testing.T) {
		summaryCases := []struct {
			field core.RunParamField
			raw   string
			want  string
		}{
			{core.RunParamKVCacheDtype, "auto", l10n.T(l10n.LanguageZhHans, "services.params.splash_opt_auto")},
			{core.RunParamKVCacheDtype, "fp8", "fp8"},
			{core.RunParamSplashWeights, "original", l10n.T(l10n.LanguageZhHans, "services.params.splash_opt_original")},
			{core.RunParamSplashWeights, "auto", l10n.T(l10n.LanguageZhHans, "services.params.splash_opt_auto")},
			{core.RunParamSplashActivations, "auto", l10n.T(l10n.LanguageZhHans, "services.params.splash_opt_auto")},
			{core.RunParamSplashActivations, "bf16", "bf16"},
			{core.RunParamSplashVerifyRows, "auto", l10n.T(l10n.LanguageZhHans, "services.params.splash_opt_auto")},
			{core.RunParamSplashVerifyRows, "all", l10n.T(l10n.LanguageZhHans, "services.params.splash_opt_all")},
		}
		for _, tc := range summaryCases {
			got := swpValueSummary(l10n.LanguageZhHans, tc.field, tc.raw)
			if got != tc.want {
				t.Errorf("swpValueSummary(zh-Hans, %q, %q) = %q, want %q", tc.field, tc.raw, got, tc.want)
			}
			if tc.raw == "auto" || tc.raw == "original" || tc.raw == "all" {
				if !containsCJK(got) {
					t.Errorf("expected zh-Hans summary for %q=%q to contain CJK, got %q", tc.field, tc.raw, got)
				}
			}
		}
	})
}
