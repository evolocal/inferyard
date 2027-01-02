package pages

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/engines"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestVisionErrorLocalizationAndMLXVLMVersionSync(t *testing.T) {
	for _, loc := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
		restore := l10n.SetTestLocale(loc)
		mmMsg, ok := humanKnown("mmproj_companion_missing")
		if !ok || mmMsg == "" || mmMsg == "mmproj_companion_missing" || !strings.Contains(strings.ToLower(mmMsg), "mmproj") {
			restore()
			t.Fatalf("loc=%s humanKnown(mmproj_companion_missing) = (%q, %v)", loc, mmMsg, ok)
		}
		vlmMsg, okV := humanKnown("mlx_vlm_required")
		if !okV || !strings.Contains(vlmMsg, engines.MinMLXVLMVersion) {
			restore()
			t.Fatalf("loc=%s mlx_vlm_required=%q must contain MinMLXVLMVersion=%q", loc, vlmMsg, engines.MinMLXVLMVersion)
		}
		restore()
	}
}

func newVisionPreflightBenchState(t *testing.T, eng core.EngineAsset, model core.ModelAsset) *viewState {
	t.Helper()
	s := newRegistryState("benchmarks", []core.EngineAsset{eng}, []core.ModelAsset{model})
	s.ctx = t.Context()
	s.engine = eng.Name
	s.model = model.Name
	s.checks = eligibleChecks(eng)
	s.progress = &inferyard.WorkspaceProgress{
		NextAction: "prepare_candidate",
		Bundles: []inferyard.BundleProgress{
			{Bundle: inferyard.DefaultBundleCore, Phase: "candidate_missing"},
			{Bundle: inferyard.DefaultBundleVision, Phase: "candidate_missing"},
		},
	}
	s.selectedBundles = map[string]bool{
		inferyard.DefaultBundleCore:   true,
		inferyard.DefaultBundleVision: true,
	}
	return s
}

func TestVisionPreflightTextOnlyModelBlockedAndUncheckRecovery(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	eng := core.EngineAsset{Name: "llama.cpp · Metal", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	model := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen3", Available: true, Path: "/models/Qwen3-8B-Q4_K_M.gguf"}
	s := newVisionPreflightBenchState(t, eng, model)

	tt := renderThemed(s.reactiveSection(s.candidateFields), 1120, 1200)
	defer tt.Close()
	settleFrames(tt)

	if !s.benchmarkVisionBlocked(s.checkedBundles()) {
		t.Fatal("expected text-only model to be blocked for zh-vision")
	}
	if s.canStartLocalBenchmark(s.checkedBundles()) {
		t.Fatal("expected canStartLocalBenchmark=false when zh-vision is blocked")
	}
	startBtn := requireRole(t, tt, ui.RoleButton, tr("dashboard.candidate.start"))
	if !startBtn.Disabled {
		t.Fatal("expected Start Benchmark button disabled when zh-vision is blocked")
	}
	requireTexts(t, tt, tr("dashboard.vision_preflight.title"), tr("dashboard.vision_preflight.action.uncheck"))

	click(t, tt, tr("dashboard.vision_preflight.action.uncheck"))
	settleFrames(tt)
	if s.selectedBundles[inferyard.DefaultBundleVision] {
		t.Fatal("expected clicking uncheck button to uncheck zh-vision")
	}
	if s.benchmarkVisionBlocked(s.checkedBundles()) {
		t.Fatal("expected benchmark unblocked after unchecking zh-vision")
	}
	startBtnAfter := requireRole(t, tt, ui.RoleButton, tr("dashboard.candidate.start"))
	if startBtnAfter.Disabled {
		t.Fatal("expected Start Benchmark button enabled after unchecking zh-vision")
	}
}

func TestVisionPreflightMissingMMProjBlocked(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	dir := t.TempDir()
	ggufPath := filepath.Join(dir, "Qwen3-VL-8B-Q4_K_M.gguf")
	writeTestFile(t, ggufPath, []byte("GGUF"))
	writeTestFile(t, filepath.Join(dir, "source.json"), []byte(`{"definition":"remote_model_source.v3","path":"Qwen3-VL-8B-Q4_K_M.gguf","companions":[{"role":"mmproj","path":"mmproj-Qwen3-VL-8B.gguf"}]}`))

	eng := core.EngineAsset{Name: "llama.cpp · Metal", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	model := core.ModelAsset{Name: "Qwen3-VL-8B-Q4_K_M.gguf", Format: "gguf", Available: true, Path: ggufPath}
	s := newVisionPreflightBenchState(t, eng, model)

	tt := renderThemed(s.reactiveSection(s.candidateFields), 1120, 1200)
	defer tt.Close()
	settleFrames(tt)

	if !s.benchmarkVisionBlocked(s.checkedBundles()) {
		t.Fatal("expected missing mmproj companion to block zh-vision")
	}
	requireTexts(t, tt, tr("dashboard.vision_preflight.missing_mmproj"))
	startBtn := requireRole(t, tt, ui.RoleButton, tr("dashboard.candidate.start"))
	if !startBtn.Disabled {
		t.Fatal("expected Start Benchmark disabled when mmproj is missing")
	}

	reasonModel := core.ModelAsset{Name: "CustomVision-Q4.gguf", Format: "gguf", Reason: "mmproj_companion_missing", Available: true}
	sReason := newVisionPreflightBenchState(t, eng, reasonModel)
	if !sReason.benchmarkVisionBlocked(sReason.checkedBundles()) {
		t.Fatal("expected Reason=mmproj_companion_missing to block zh-vision")
	}
}

func TestVisionPreflightMLXLMMissingVLMBlockedWithRepair(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	modelDir := t.TempDir()
	writeTestFile(t, filepath.Join(modelDir, "config.json"), []byte(`{"model_type":"qwen2_5_vl","vision_config":{"depth":24}}`))

	eng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", InstallMode: "managed_venv", Managed: true, Backend: "metal", Path: ""}
	model := core.ModelAsset{Name: "Qwen2.5-VL-7B-MLX", Format: "directory", QuantFormat: "mlx", Available: true, Path: modelDir}
	s := newVisionPreflightBenchState(t, eng, model)
	updates := make(chan func(), 8)
	s.updateWindow = func(fn func()) { updates <- fn }

	var repaired atomic.Int32
	s.ensureDownloadsUI().execHooks = &modelDownloadExecHooks{
		repairMLXVLM: func(name string) (core.DownloadTask, *core.ApiError) {
			if name == eng.Name {
				repaired.Add(1)
			}
			return core.DownloadTask{TaskId: "repair-1"}, nil
		},
	}

	tt := renderThemed(s.reactiveSection(s.candidateFields), 1120, 1200)
	defer tt.Close()
	settleFrames(tt)

	if !s.benchmarkVisionBlocked(s.checkedBundles()) {
		t.Fatal("expected mlx-lm without mlx-vlm to block zh-vision")
	}
	requireTexts(t, tt, tr("dashboard.vision_preflight.action.repair_mlx_vlm"))
	click(t, tt, tr("dashboard.vision_preflight.action.repair_mlx_vlm"))
	for s.busy {
		select {
		case fn := <-updates:
			fn()
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for repair mlx-vlm action")
		}
	}
	if repaired.Load() != 1 {
		t.Fatalf("expected repairMLXVLM called once, got %d", repaired.Load())
	}
}

func TestVisionPreflightSplashLanguageOnlyBlockedWithRemove(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	dir := t.TempDir()
	ggufPath := filepath.Join(dir, "Qwen3-VL-8B-Q4_K_M.gguf")
	mmPath := filepath.Join(dir, "mmproj-Qwen3-VL-8B.gguf")
	writeTestFile(t, ggufPath, []byte("GGUF"))
	writeTestFile(t, mmPath, []byte("GGUF"))
	writeTestFile(t, filepath.Join(dir, "source.json"), []byte(`{"definition":"remote_model_source.v3","path":"Qwen3-VL-8B-Q4_K_M.gguf","companions":[{"role":"mmproj","path":"mmproj-Qwen3-VL-8B.gguf"}]}`))

	eng := core.EngineAsset{Name: "Splash · 1.9.2", Family: "splash", Backend: "metal", Path: "/engines/splash"}
	model := core.ModelAsset{Name: "Qwen3-VL-8B-Q4_K_M.gguf", Format: "gguf", Available: true, Path: ggufPath}
	s := newVisionPreflightBenchState(t, eng, model)
	s.recentServices = []core.ServicePreset{{
		PresetName: "coding",
		Model:      model.Name,
		Engine:     eng.Name,
		ExtraArgs:  []string{"--kv-format", "bf16", "--language-only"},
	}}
	if s.benchmarkVisionBlocked(s.checkedBundles()) {
		t.Fatal("unrelated saved preset with --language-only must NOT block fresh benchmark")
	}

	s.serviceParams.open = true
	s.serviceParams.model = model.Name
	s.serviceParams.engine = eng.Name
	s.serviceParams.splashLanguageOnly = true
	s.serviceParams.extraArgsText = "--kv-format bf16 --language-only"

	tt := renderThemed(s.reactiveSection(s.candidateFields), 1120, 1200)
	defer tt.Close()
	settleFrames(tt)

	if !s.benchmarkVisionBlocked(s.checkedBundles()) {
		t.Fatal("expected open Splash draft with --language-only to block zh-vision")
	}
	requireTexts(t, tt, tr("dashboard.vision_preflight.splash_language_only"), tr("dashboard.vision_preflight.action.remove_language_only"))
	click(t, tt, tr("dashboard.vision_preflight.action.remove_language_only"))
	settleFrames(tt)
	if s.benchmarkVisionBlocked(s.checkedBundles()) {
		t.Fatal("expected Splash unblocked after removing --language-only from active draft")
	}
	if !slices.Contains(s.recentServices[0].ExtraArgs, "--language-only") {
		t.Fatal("unrelated saved preset must remain untouched")
	}
	startBtn := requireRole(t, tt, ui.RoleButton, tr("dashboard.candidate.start"))
	if startBtn.Disabled {
		t.Fatal("expected Start Benchmark enabled after removing --language-only")
	}
}

func TestVisionPreflightValidVisionModelPassesUnblocked(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	modelDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(modelDir, "config.json"), []byte(`{"model_type":"qwen2_5_vl","vision_config":{"depth":24}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	eng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", MLXVLMVersion: engines.MinMLXVLMVersion, Managed: true}
	model := core.ModelAsset{Name: "Qwen2.5-VL-7B-MLX", Format: "directory", QuantFormat: "mlx", Available: true, Path: modelDir}
	s := newVisionPreflightBenchState(t, eng, model)

	tt := renderThemed(s.reactiveSection(s.candidateFields), 1120, 1200)
	defer tt.Close()
	settleFrames(tt)

	if s.benchmarkVisionBlocked(s.checkedBundles()) {
		t.Fatal("expected valid vision model + mlx-vlm to pass zh-vision preflight unblocked")
	}
	requireNoTexts(t, tt, tr("dashboard.vision_preflight.title"))
	startBtn := requireRole(t, tt, ui.RoleButton, tr("dashboard.candidate.start"))
	if startBtn.Disabled {
		t.Fatal("expected Start Benchmark enabled for valid vision model")
	}

	customEng := core.EngineAsset{Name: "llama.cpp · Metal", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	customModel := core.ModelAsset{Name: "my-custom-experimental-model.gguf", Format: "gguf", Available: true, Path: "/nonexistent/custom.gguf"}
	sCustom := newVisionPreflightBenchState(t, customEng, customModel)
	if sCustom.benchmarkVisionBlocked(sCustom.checkedBundles()) {
		t.Fatal("expected unknown custom model without text-only metadata NOT to false-positive block zh-vision")
	}

	unknownDir := t.TempDir()
	writeTestFile(t, filepath.Join(unknownDir, "config.json"), []byte(`{"model_type":"custom_v2","architectures":["CustomForConditionalGeneration"]}`))
	sUnknownDir := newVisionPreflightBenchState(t, eng, core.ModelAsset{Name: "custom-mlx", Format: "directory", QuantFormat: "mlx", Available: true, Path: unknownDir})
	if sUnknownDir.benchmarkVisionBlocked(sUnknownDir.checkedBundles()) {
		t.Fatal("expected unknown directory model_type NOT to be misclassified as text-only")
	}

	siblingDir := t.TempDir()
	textGGUF := filepath.Join(siblingDir, "Qwen3-8B-Q4_K_M.gguf")
	writeTestFile(t, textGGUF, []byte("GGUF"))
	writeTestFile(t, filepath.Join(siblingDir, "mmproj-LLaVA.gguf"), []byte("GGUF"))
	sSibling := newVisionPreflightBenchState(t, customEng, core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Architecture: "qwen3", Format: "gguf", Path: textGGUF, Available: true})
	if !sSibling.benchmarkVisionBlocked(sSibling.checkedBundles()) {
		t.Fatal("expected unrelated sibling mmproj NOT to bypass qwen3 text-only gate")
	}
}
