package pages

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestModelCountUsesAvailableModelsAcrossSidebarOverviewAndInstalled(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	eng := core.EngineAsset{Name: "llama.cpp · b13712", Family: "llama-cpp", Backend: "metal", Version: "b13712", Path: "/engines/llama"}
	availA := core.ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(5) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Qwen3-8B-Q4_K_M.gguf"}
	availB := core.ModelAsset{Name: "Gemma-4-E4B-IT-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(int64(4) << 30), ContextLength: ptr(int64(32768)), Path: "/models/Gemma-4-E4B-IT-Q4_K_M.gguf"}
	aux := core.ModelAsset{Name: "Qwen3-8B-MTP-BF16.gguf", Format: "gguf", Available: false, Reason: "auxiliary_gguf_not_standalone", SizeBytes: ptr(int64(1) << 30), Path: "/models/Qwen3-8B-MTP-BF16.gguf"}
	models := []core.ModelAsset{availA, availB, aux}

	ov := newLOCA24TestState("overview", []core.EngineAsset{eng}, models, c2Snap64G22Free)
	tt := rdRenderShell(t, ov, 1740, 1100, false)
	requireRole(t, tt, ui.RoleButton, tr("nav.models")+" · 2")
	requireNoRole(t, tt, ui.RoleButton, tr("nav.models")+" · 3")
	mdl2 := trf("overview.hw.models_count", "count", 2)
	requireTexts(t, tt, mdl2, mdl2+" · "+trf("overview.hw.engines_count", "count", 1))
	requireNoTexts(t, tt, trf("overview.hw.models_count", "count", 3), trf("models.overview.installed_count", "count", 3))

	inst := newLOCA24TestState("models", []core.EngineAsset{eng}, models, c2Snap64G22Free)
	inst.markModelsTabManual(modelsTabInstalled)
	itt := renderThemed(inst.view, 1280, 2200)
	defer itt.Close()
	foldLbl := trf("models.installed.fold.unavailable", "count", 1)
	requireTexts(t, itt, availA.Name, availB.Name, foldLbl)
	requireNoTexts(t, itt, aux.Name)

	onlyAux := newLOCA24TestState("overview", []core.EngineAsset{eng}, []core.ModelAsset{aux}, c2Snap64G22Free)
	att := rdRenderShell(t, onlyAux, 1740, 1100, false)
	requireNoRole(t, att, ui.RoleButton, tr("nav.models")+" · 1")
	requireNoTexts(t, att, trf("overview.hw.models_count", "count", 1), trf("models.overview.installed_count", "count", 1))
	requireTexts(t, att, tr("models.overview.no_models_short"))
	instOnlyAux := newLOCA24TestState("models", []core.EngineAsset{eng}, []core.ModelAsset{aux}, c2Snap64G22Free)
	instOnlyAux.markModelsTabManual(modelsTabInstalled)
	iat := renderThemed(instOnlyAux.view, 1280, 2200)
	defer iat.Close()
	requireTexts(t, iat, aux.Name)
	requireNoTexts(t, iat, trf("models.installed.fold.unavailable", "count", 1))
}
