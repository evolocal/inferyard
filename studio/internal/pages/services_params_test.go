package pages

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestServiceParamsEngineFirstCascadeTiersRoundTripAndNamedPresets(t *testing.T) {
	maxCtx, size9G := ptr(int64(131072)), ptr(int64(9<<30))
	s := newRegistryState("services",
		[]core.EngineAsset{
			{Name: "llama.cpp · Metal", Family: "llama-cpp", Distribution: "PrismML", Path: "/engines/llama-server"},
			{Name: "mlx-lm · 0.32", Family: "mlx-lm", Kind: "local_installation", Path: "/engines/mlx.json"},
			{Name: "vLLM · 0.8", Family: "vllm", Kind: "local_installation", Path: "/engines/vllm.json"},
			{Name: "PolyStrata · 0.2", Family: "polystrata", Kind: "local_installation", Path: "/engines/poly.json"},
		},
		[]core.ModelAsset{
			{Name: "Qwen3-14B.gguf", Format: "gguf", Available: true, Architecture: "unsupported_poly", SizeBytes: size9G, ContextLength: maxCtx, Path: "/models/Qwen3-14B.gguf"},
			{Name: "Qwen2.5-7B-Instruct", Format: "directory", Available: true, Architecture: "qwen2", SizeBytes: size9G, ContextLength: maxCtx, Path: "/models/Qwen2.5-7B-Instruct"},
		},
	)

	s.model = "Qwen3-14B.gguf"
	s.openServiceParamsDrawerForNew()
	if engOpts := s.availableStandaloneEngineOptions(); len(engOpts) != 4 || s.serviceParams.engine != "llama.cpp · Metal" || s.serviceParams.model != "Qwen3-14B.gguf" {
		t.Fatalf("unexpected initial selection: opts=%+v params=%+v", engOpts, s.serviceParams)
	}

	tt := testUI(s.view, 1280, 1400)
	tt.Frame()
	s.serviceParams.engine = "mlx-lm · 0.32"
	tt.Frame()
	if s.serviceParams.model != "Qwen2.5-7B-Instruct" {
		t.Fatalf("expected auto-switch to directory model, got %q", s.serviceParams.model)
	}
	s.serviceParams.engine = "PolyStrata · 0.2"
	tt.Frame()
	if s.serviceParams.model != "" {
		t.Fatalf("expected empty model for incompatible engine, got %q", s.serviceParams.model)
	}
	requireTexts(t, tt, l10n.TR("common.action.open_models"))
	settleMotion(tt)
	click(t, tt, l10n.TR("common.action.open_models"))
	tt.Frame()
	if s.selected != "models" {
		t.Fatalf("expected Go to Models to land on models, got %q", s.selected)
	}

	s.selected = "services"
	s.openServiceParamsDrawerForPreset(core.ServicePreset{Model: "Qwen3-14B.gguf", Engine: "llama.cpp · Metal", ContextSize: 16384, ExtraArgs: []string{"-fa", "auto", "-ctk", "q8_0"}})
	if s.serviceParams.flashAttn || s.serviceParams.kvCacheType != "" || s.serviceParams.extraArgsText != "-fa auto -ctk q8_0" {
		t.Fatalf("expected non-dropdown llama flags preserved verbatim, got %+v", s.serviceParams)
	}
	s.openServiceParamsDrawerForPreset(core.ServicePreset{Model: "Qwen2.5-7B-Instruct", Engine: "vLLM · 0.8", ContextSize: 32768, ExtraArgs: []string{"--gpu-memory-utilization", "0.80", "--kv-cache-dtype", "fp8", "--max-num-seqs", "256", "--enforce-eager"}})
	if s.serviceParams.vllmMemUtil != "" || s.serviceParams.extraArgsText != "--gpu-memory-utilization 0.80 --enforce-eager" {
		t.Fatalf("expected 0.80 preserved in extraArgsText, got %+v", s.serviceParams)
	}

	vllmModel, hasVLLMModel := s.findModelAsset("Qwen2.5-7B-Instruct")
	winVLLMModel := vllmModel
	winVLLMModel.Path = `C:\models\Qwen2.5-7B-Instruct`
	vllmReq, vllmErr := s.parseServiceParamsRequest(winVLLMModel, hasVLLMModel)
	if vllmErr != "" {
		t.Fatalf("unexpected vLLM parse error: %q", vllmErr)
	}
	if cmd := s.buildServiceParamsCommandPreview(winVLLMModel, hasVLLMModel, vllmReq); !strings.Contains(cmd, "--served-model-name Qwen2.5-7B-Instruct") || strings.Count(cmd, "--gpu-memory-utilization") != 1 || !strings.Contains(cmd, "--gpu-memory-utilization 0.80") {
		t.Fatalf("unexpected vLLM Windows preview: %q", cmd)
	}
	s.applyServiceParamsTier(serviceParamsTierBalanced)
	if s.serviceParams.extraArgsText != "--enforce-eager" {
		t.Fatalf("Balanced tier left stale gpu-memory-utilization: %q", s.serviceParams.extraArgsText)
	}
	s.serviceParams.vllmTP = "4"
	s.resetServiceParamsToDefault()
	if s.serviceParams.vllmTP != "" || s.serviceParams.vllmMemUtil != "" || s.serviceParams.vllmMaxSeqs != "" {
		t.Fatalf("reset defaults did not clear vLLM overrides: %+v", s.serviceParams)
	}
	s.serviceParams.engine, s.serviceParams.model = "vLLM · 0.8", "Qwen2.5-7B-Instruct"
	s.setServiceContextValue(vllmModel, hasVLLMModel, 32768)
	defReq, defErr := s.parseServiceParamsRequest(vllmModel, hasVLLMModel)
	if defErr != "" {
		t.Fatalf("unexpected default vLLM parse error: %q", defErr)
	}
	if defCmd := s.buildServiceParamsCommandPreview(vllmModel, hasVLLMModel, defReq); strings.Count(defCmd, "--gpu-memory-utilization") != 1 || !strings.Contains(defCmd, "--gpu-memory-utilization 0.40") {
		t.Fatalf("expected default preview with --gpu-memory-utilization 0.40 once, got %q", defCmd)
	}

	s.openServiceParamsDrawerForNew()
	s.serviceParams.engine, s.serviceParams.model = "llama.cpp · Metal", "Qwen3-14B.gguf"
	tt.Frame()
	_, _, kvFP16 := s.estimateLocalMemoryBudgetWithFactor(s.serviceParams.model, s.serviceParams.engine, 65536, nil, s.serviceParamsKVFactor())
	s.applyServiceParamsTier(serviceParamsTierMemory)
	_, _, kvQ8 := s.estimateLocalMemoryBudgetWithFactor(s.serviceParams.model, s.serviceParams.engine, 65536, nil, s.serviceParamsKVFactor())
	if !(kvQ8 < kvFP16) {
		t.Fatalf("expected Q8_0 KV factor to lower estimate: q8=%v fp16=%v", kvQ8, kvFP16)
	}

	modelAsset, hasModel := s.findModelAsset(s.serviceParams.model)
	for _, bad := range []string{"--port 9000", "-c 4096", "--max-model-len 8192"} {
		s.serviceParams.extraArgsText = bad
		if _, errMsg := s.parseServiceParamsRequest(modelAsset, hasModel); errMsg == "" {
			t.Fatalf("expected %q rejected by form validation", bad)
		}
	}
	s.serviceParams.extraArgsText = `--chat-template-file 'C:\models\chat.jinja' -ngl 20`
	if conflicts := s.detectServiceExtraArgsConflicts(s.serviceParams.extraArgsText); len(conflicts) != 1 {
		t.Fatalf("expected 1 conflict for -ngl override, got %v", conflicts)
	}
	req, errMsg := s.parseServiceParamsRequest(modelAsset, hasModel)
	if errMsg != "" || !slices.Contains(req.ExtraArgs, "-ctk") || !slices.Contains(req.ExtraArgs, `C:\models\chat.jinja`) {
		t.Fatalf("unexpected parsed req: err=%q req=%+v", errMsg, req)
	}
	s.populateServiceParamsFromPreset(core.ServicePreset{Model: req.Model, Engine: req.Engine, ContextSize: req.ContextSize, ExtraArgs: req.ExtraArgs})
	req2, errMsg2 := s.parseServiceParamsRequest(modelAsset, hasModel)
	if errMsg2 != "" || !slices.Contains(req2.ExtraArgs, `C:\models\chat.jinja`) {
		t.Fatalf("Windows backslash path lost on 2nd round-trip: err=%q extra=%v", errMsg2, req2.ExtraArgs)
	}
	if cmd := s.buildServiceParamsCommandPreview(modelAsset, hasModel, req2); !strings.Contains(cmd, "-ctk q8_0") || !strings.Contains(cmd, "<auto-port>") {
		t.Fatalf("unexpected command preview: %q", cmd)
	}

	s.upsertRecentServiceLocal(core.ServicePreset{Model: "Qwen3-14B.gguf", Engine: "llama.cpp · Metal", ContextSize: 8192})
	if !s.saveServicePresetWithName(req2, "64K Q8") {
		t.Fatal("expected named preset save to succeed")
	}
	s.applyServiceParamsTier(serviceParamsTierThroughput)
	if s.serviceParams.presetChoice != "64K Q8" {
		t.Fatalf("presetChoice lost across tier switch: %q", s.serviceParams.presetChoice)
	}
	svc := runningStandaloneSvc("", "Qwen3-14B.gguf", "llama.cpp · Metal", "llama-cpp", req2.ContextSize, 0)
	svc.PresetName, svc.ExtraArgs = "64K Q8", req2.ExtraArgs
	s.openServiceParamsDrawerForService(svc)
	if s.serviceParams.presetChoice != "64K Q8" {
		t.Fatalf("running service did not retain presetChoice: %q", s.serviceParams.presetChoice)
	}
	s.openServiceParamsDrawerFromExitNotice(core.ServiceExitNotice{Model: "Qwen3-14B.gguf", Engine: "llama.cpp · Metal", ContextSize: req2.ContextSize, ExtraArgs: req2.ExtraArgs})
	if s.serviceParams.presetChoice != "64K Q8" {
		t.Fatalf("exit notice did not retain presetChoice: %q", s.serviceParams.presetChoice)
	}
	s.openServiceParamsDrawerForPreset(core.ServicePreset{PresetName: "64K Q8", Model: "Qwen3-14B.gguf", Engine: "llama.cpp · Metal", ContextSize: 65536})
	s.serviceParams.engine = "mlx-lm · 0.32"
	tt.Frame()
	if s.serviceParams.engine == "mlx-lm · 0.32" {
		t.Fatalf("preset mode allowed incompatible MLX-LM engine for GGUF: %q", s.serviceParams.engine)
	}
}

func newRecentServicesTestState() *viewState {
	size6G, size20G, maxCtx := ptr(int64(6<<30)), ptr(int64(20<<30)), ptr(int64(131072))
	s := newRegistryState("overview",
		[]core.EngineAsset{
			{Name: "llama.cpp · Metal", Family: "llama-cpp", Path: "/engines/llama-server"},
			{Name: "mlx-lm · 0.32", Family: "mlx-lm", Path: "/engines/mlx.json"},
		},
		[]core.ModelAsset{
			{Name: "Qwen3-14B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: size6G, ContextLength: maxCtx, Path: "/models/Qwen3-14B-Q4_K_M.gguf"},
			{Name: "Qwen3-14B-MLX-4bit", Format: "directory", Available: true, SizeBytes: size6G, ContextLength: maxCtx, Path: "/models/Qwen3-14B-MLX-4bit"},
			{Name: "DeepSeek-R1-32B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: size20G, ContextLength: maxCtx, Path: "/models/DeepSeek-R1-32B-Q4_K_M.gguf"},
			{Name: "Gemma-3-12B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: size6G, ContextLength: maxCtx, Path: "/models/Gemma-3-12B-Q4_K_M.gguf"},
			{Name: "Phi-4-Mini-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: size6G, ContextLength: maxCtx, Path: "/models/Phi-4-Mini-Q4_K_M.gguf"},
			{Name: "Mistral-7B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: size6G, ContextLength: maxCtx, Path: "/models/Mistral-7B-Q4_K_M.gguf"},
		},
	)
	s.device = core.DeviceResponse{Snapshot: []byte(`{"hardware":{"apple_silicon":true,"memory_total_bytes":25769803776,"memory_available_bytes":17179869184}}`)}
	return s
}

func TestRecentServicesMetadataSiblingPresetAndMissingPrune(t *testing.T) {
	s := newRecentServicesTestState()
	svc := runningStandaloneSvc("", "Qwen3-14B-Q4_K_M.gguf", "llama.cpp · Metal", "llama-cpp", 16384, 48857)
	svc.Endpoint = "http://127.0.0.1:48857"
	s.managedServices, s.engineState = []core.EngineState{svc}, svc
	now := time.Now().UTC()
	s.recentServices = []core.ServicePreset{
		{Model: "Qwen3-14B-Q4_K_M.gguf", Engine: "llama.cpp · Metal", ContextSize: 16384, LastStartedAt: now.Add(-30 * time.Minute).Format(time.RFC3339)},
		{PresetName: "LongCtx-Q8", Model: "Qwen3-14B-Q4_K_M.gguf", Engine: "llama.cpp · Metal", ContextSize: 65536, GPULayers: ptr(-1), ExtraArgs: []string{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0"}, LastStartedAt: now.Add(-2 * time.Hour).Format(time.RFC3339)},
		{Model: "DeepSeek-R1-32B-Q4_K_M.gguf", Engine: "llama.cpp · Metal", ContextSize: 32768, LastStartedAt: now.Add(-26 * time.Hour).Format(time.RFC3339)},
		{Model: "Removed-Old-Model.gguf", Engine: "llama.cpp · Metal", ContextSize: 8192, LastStartedAt: now.Add(-10 * 24 * time.Hour).Format(time.RFC3339)},
	}

	tt := testUI(s.view, 1280, 1400)
	tt.Frame()
	requireTexts(t, tt,
		"LongCtx-Q8", l10n.TRf("services.recent.chip.kv", "value", "q8_0"), l10n.TR("common.flash_attn"),
		l10n.TR("services.recent.sibling_running"), l10n.TR("services.recent.badge.model_missing"),
		l10n.TRf("services.recent.action.prune_unavailable", "count", 1), l10n.TR("services.recent.time.yesterday"),
	)
	requireFind(t, tt, l10n.TR("services.recent.action.switch_restart")+" · Qwen3-14B-Q4_K_M.gguf")
	if _, ok := tt.Find(l10n.TR("common.start") + " · Removed-Old-Model.gguf"); ok {
		t.Fatal("missing model row should not expose Start button")
	}

	click(t, tt, l10n.TR("common.params")+" · Qwen3-14B-Q4_K_M.gguf · LongCtx-Q8")
	tt.Frame()
	if !s.serviceParams.open || s.serviceParams.mode != serviceParamsModePreset || s.serviceParams.presetChoice != "LongCtx-Q8" {
		t.Fatalf("clicking recent row did not open preset params drawer: %+v", s.serviceParams)
	}
	s.serviceParams.open = false
	tt.Frame()

	click(t, tt, l10n.TRf("services.recent.action.prune_unavailable", "count", 1))
	tt.Frame()
	if len(s.recentServices) != 3 {
		t.Fatalf("expected 3 remaining after prune, got %+v", s.recentServices)
	}
	requireNoTexts(t, tt, l10n.TR("services.recent.badge.model_missing"))

	click(t, tt, l10n.TR("services.recent.action.remove")+" · DeepSeek-R1-32B-Q4_K_M.gguf")
	tt.Frame()
	if len(s.recentServices) != 2 || s.pendingDeletePreset != nil {
		t.Fatalf("expected auto history removed without modal: len=%d pending=%+v", len(s.recentServices), s.pendingDeletePreset)
	}

	click(t, tt, l10n.TR("services.recent.action.delete_preset")+" · Qwen3-14B-Q4_K_M.gguf · LongCtx-Q8")
	tt.Frame()
	settleMotion(tt)
	if s.pendingDeletePreset == nil {
		t.Fatal("expected named preset delete confirmation dialog")
	}
	requireTexts(t, tt, l10n.TR("services.recent.delete_preset.title"))
	click(t, tt, l10n.TR("services.recent.delete_preset.confirm"))
	tt.Frame()
	if len(s.recentServices) != 1 || s.pendingDeletePreset != nil {
		t.Fatalf("expected named preset deleted: remaining=%+v pending=%+v", s.recentServices, s.pendingDeletePreset)
	}
}

func TestRecentServicesCollapseThresholdRule(t *testing.T) {
	s := newRecentServicesTestState()
	for i, m := range []string{"Qwen3-14B-Q4_K_M.gguf", "Qwen3-14B-MLX-4bit", "Gemma-3-12B-Q4_K_M.gguf", "Phi-4-Mini-Q4_K_M.gguf", "Mistral-7B-Q4_K_M.gguf"} {
		eng := "llama.cpp · Metal"
		if m == "Qwen3-14B-MLX-4bit" {
			eng = "mlx-lm · 0.32"
		}
		s.recentServices = append(s.recentServices, core.ServicePreset{
			Model: m, Engine: eng, ContextSize: 8192,
			LastStartedAt: time.Date(2026, 12, 3, 9-i, 0, 0, 0, time.UTC).Format(time.RFC3339),
		})
	}
	tt := testUI(s.view, 1280, 1400)
	tt.Frame()
	requireNoTexts(t, tt, l10n.TRf("services.recent.action.expand_more", "count", 1))
	requireTexts(t, tt, "Mistral-7B-Q4_K_M")

	s.recentServices = append(s.recentServices, core.ServicePreset{Model: "DeepSeek-R1-32B-Q4_K_M.gguf", Engine: "llama.cpp · Metal", ContextSize: 8192, LastStartedAt: "2026-12-01T01:00:00Z"})
	tt.Frame()
	expandLabel := l10n.TRf("services.recent.action.expand_more", "count", 2)
	requireTexts(t, tt, expandLabel)
	requireNoTexts(t, tt, "DeepSeek-R1-32B-Q4_K_M")
	click(t, tt, expandLabel)
	tt.Frame()
	requireTexts(t, tt, "DeepSeek-R1-32B-Q4_K_M", l10n.TR("services.recent.action.collapse"))

	// Recent services must not be duplicated on the Services page.
	s.navigateTo("services", "")
	tt.Frame()
	requireNoTexts(t, tt, l10n.TR("services.section.recent"))

	// Overview shows the spotlight heading; Models page uses the Recommended tab without repeating that heading.
	spotHeading := l10n.TRf("models.catalog.spot.heading", "target", l10n.TR("models.catalog.local_target"))
	s.navigateTo("overview", "")
	tt.Frame()
	requireTexts(t, tt, spotHeading)
	s.navigateTo("models", "")
	tt.Frame()
	requireTexts(t, tt, l10n.TR("models.tab.recommended"), l10n.TR("models.catalog.spot.primary_badge"))
	requireNoTexts(t, tt, spotHeading)
	click(t, tt, l10n.TR("models.tab.installed"))
	tt.Frame()
	requireNoTexts(t, tt, spotHeading)
	click(t, tt, l10n.TR("models.tab.downloadable"))
	tt.Frame()
	requireNoTexts(t, tt, spotHeading)
}

func TestServiceParamsMLXVLMCommandPreview(t *testing.T) {
	tmp := t.TempDir()
	qwen4Dir := filepath.Join(tmp, "Qwen4-27B-MLX-4bit")
	if err := os.MkdirAll(qwen4Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(qwen4Dir, "config.json"), []byte(`{"model_type":"qwen4_moe"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	qwen3Dir := filepath.Join(tmp, "Qwen3-4B-MLX-4bit")
	if err := os.MkdirAll(qwen3Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(qwen3Dir, "config.json"), []byte(`{"model_type":"qwen3"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	maxCtx, size9G := ptr(int64(131072)), ptr(int64(9<<30))
	s := newRegistryState("services",
		[]core.EngineAsset{
			{Name: "mlx-lm · 0.32", Family: "mlx-lm", Kind: "local_installation", Path: filepath.Join(tmp, "engines", "mlx-lm", "installation.json")},
		},
		[]core.ModelAsset{
			{Name: "Qwen4-27B-MLX-4bit", Format: "directory", Available: true, Architecture: "qwen4_moe", SizeBytes: size9G, ContextLength: maxCtx, Path: qwen4Dir},
			{Name: "Qwen3-4B-MLX-4bit", Format: "directory", Available: true, Architecture: "qwen3", SizeBytes: size9G, ContextLength: maxCtx, Path: qwen3Dir},
			{Name: "Remote-Qwen4-MLX", Format: "directory", Available: true, Architecture: "qwen4_moe", SizeBytes: size9G, ContextLength: maxCtx, Path: "/remote/nonexistent/Qwen4-27B"},
			{Name: "Remote-Qwen2.5-MLX", Format: "directory", Available: true, Architecture: "qwen2", SizeBytes: size9G, ContextLength: maxCtx, Path: "/remote/nonexistent/Qwen2.5-7B"},
		},
	)
	s.serviceParams.engine = "mlx-lm · 0.32"

	for _, tc := range []struct {
		modelName  string
		wantModule string
	}{
		{"Qwen4-27B-MLX-4bit", "mlx_vlm.server"},
		{"Qwen3-4B-MLX-4bit", "mlx_lm.server"},
		{"Remote-Qwen4-MLX", "mlx_vlm.server"},
		{"Remote-Qwen2.5-MLX", "mlx_lm.server"},
	} {
		s.serviceParams.model = tc.modelName
		m, ok := s.findModelAsset(tc.modelName)
		if !ok {
			t.Fatalf("missing test model %q", tc.modelName)
		}
		req := core.StandaloneStartRequest{Model: tc.modelName, Engine: "mlx-lm · 0.32", ContextSize: 8192}
		cmd := s.buildServiceParamsCommandPreview(m, true, req)
		if !strings.Contains(cmd, "-m "+tc.wantModule) {
			t.Fatalf("preview for %s = %q, want -m %s", tc.modelName, cmd, tc.wantModule)
		}
	}
}
