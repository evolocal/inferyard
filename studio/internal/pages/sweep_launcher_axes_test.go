package pages

import (
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func setupSweepLauncherTestState(engine core.EngineAsset, model core.ModelAsset) *viewState {
	s := newRegistryState("benchmarks", []core.EngineAsset{engine}, []core.ModelAsset{model})
	s.speed = &speedWorkspace{sweep: true}
	s.engine, s.model = engine.Name, model.Name
	s.sweepState().mode = sweepModeParams
	return s
}

func TestSweepLauncherMLXLMAxesAndExcludeReasons(t *testing.T) {
	eng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Kind: "local_installation", Backend: "metal", Path: "/engines/mlx-lm/installation.json"}
	model := core.ModelAsset{Name: "Qwen3-8B-MLX", Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(131072)), Path: "/models/Qwen3-8B-MLX"}

	for _, loc := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(loc, func(t *testing.T) {
			restore := l10n.SetTestLocale(loc)
			defer restore()

			s := setupSweepLauncherTestState(eng, model)
			l := s.sweepState()
			// Pick combinations triggering mlx_context_limit, mlx_kv_requires_bits, and mlx_kv_max_conflict.
			l.values[core.SweepAxisContextSize] = map[string]bool{"65536": true}
			l.values[core.RunParamMLXKVBits] = map[string]bool{"off": true, "8": true}
			l.values[core.RunParamMLXKVGroupSize] = map[string]bool{"64": true}
			l.values[core.RunParamMLXMaxKVSize] = map[string]bool{"4096": true}

			tt := renderThemed(func() { _ = s.sweepSelection() }, 1280, 1800)
			settleFrames(tt)

			requireTexts(t, tt,
				l10n.T(loc, "sweep.axis.mlx_kv_bits"),
				l10n.T(loc, "sweep.axis.mlx_kv_group_size"),
				l10n.T(loc, "sweep.axis.mlx_quantized_kv_start"),
				l10n.T(loc, "sweep.axis.mlx_prefill_step_size"),
				l10n.T(loc, "sweep.axis.mlx_max_kv_size"),
				l10n.T(loc, "sweep.value.off")+" (FP16)",
				"8-bit",
				"4-bit",
				l10n.T(loc, "sweep.exclude.mlx_kv_requires_bits"),
				l10n.T(loc, "sweep.exclude.mlx_kv_max_conflict"),
			)

			// Verify mlx_context_limit renders cleanly when only context=65536 is selected.
			l.values = map[core.RunParamField]map[string]bool{
				core.SweepAxisContextSize: {"65536": true},
			}
			l.planKey = ""
			s.notify()
			settleFrames(tt)
			requireTexts(t, tt, l10n.T(loc, "sweep.exclude.mlx_context_limit"))

			// Verify sweepValueSummaryFor formats mlx_kv_bits cleanly.
			if got := sweepValueSummaryFor(core.RunParamMLXKVBits, "off"); got != l10n.T(loc, "sweep.value.off")+" (FP16)" {
				t.Fatalf("sweepValueSummaryFor(mlx_kv_bits, off) = %q", got)
			}
			if got := sweepValueSummaryFor(core.RunParamMLXKVBits, "8"); got != "8-bit" {
				t.Fatalf("sweepValueSummaryFor(mlx_kv_bits, 8) = %q", got)
			}
		})
	}
}

func TestSweepLauncherLlamaNewAxesAndUBatchExclude(t *testing.T) {
	eng := core.EngineAsset{Name: "llama.cpp · Metal", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	model := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5 << 30)), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-8B-Q4_K_M.gguf"}

	for _, loc := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run(loc, func(t *testing.T) {
			restore := l10n.SetTestLocale(loc)
			defer restore()

			s := setupSweepLauncherTestState(eng, model)
			l := s.sweepState()
			l.values[core.RunParamBatchSize] = map[string]bool{"512": true}
			l.values[core.RunParamUBatchSize] = map[string]bool{"1024": true}
			l.values[core.RunParamSpecDraftMax] = map[string]bool{"4": true}

			tt := renderThemed(func() { _ = s.sweepSelection() }, 1280, 1800)
			settleFrames(tt)

			requireTexts(t, tt,
				l10n.T(loc, "sweep.axis.batch_size"),
				l10n.T(loc, "sweep.axis.ubatch_size"),
				l10n.T(loc, "sweep.axis.spec_draft_n_max"),
				l10n.T(loc, "sweep.exclude.ubatch_exceeds_batch"),
			)

			// Numeric axis predicates match spec: mlx_kv_bits is discrete, the other 7 new axes are numeric.
			if isNumericSweepAxis(core.RunParamMLXKVBits) {
				t.Fatal("mlx_kv_bits must not be a numeric free-text axis")
			}
			for _, numField := range []core.RunParamField{
				core.RunParamBatchSize, core.RunParamUBatchSize, core.RunParamSpecDraftMax,
				core.RunParamMLXKVGroupSize, core.RunParamMLXQuantizedKVStart, core.RunParamMLXPrefillStepSize, core.RunParamMLXMaxKVSize,
			} {
				if !isNumericSweepAxis(numField) || sweepCustomPlaceholder(numField) == "" {
					t.Fatalf("expected numeric axis + placeholder for %s", numField)
				}
			}
		})
	}
}
