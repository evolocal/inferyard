package pages

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/studio/internal/core"
)

func TestStandaloneContextPresetsSizingAndLegacyPresetUpgrade(t *testing.T) {
	if !slices.Contains(standaloneContextPresets, int64(204800)) || !slices.Contains(standaloneContextPresets, int64(262144)) {
		t.Fatalf("standaloneContextPresets missing 204800/262144: %v", standaloneContextPresets)
	}
	if got := defaultServiceContextSize(0); got != 32768 {
		t.Fatalf("defaultServiceContextSize(0) = %d, want 32768", got)
	}

	eng := core.EngineAsset{Name: "llama.cpp · b13526", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	model := core.ModelAsset{
		Name:          "Qwen3-8B-Q4_K_M.gguf",
		Format:        "gguf",
		Available:     true,
		SizeBytes:     ptr(int64(5 << 30)),
		ContextLength: ptr(int64(262144)),
		Path:          "/models/Qwen3-8B-Q4_K_M.gguf",
	}
	s := newRegistryState("models", []core.EngineAsset{eng}, []core.ModelAsset{model})
	s.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Darwin","apple_silicon":true,"memory_total_bytes":68719476736,"memory_available_bytes":51539607552,"gpu":{"devices":[{"name":"Apple M4 Max","vendor":"apple","metal_supported":true}]}}}`)

	if got := s.recommendedStandaloneContext(model); got != 131072 {
		t.Fatalf("recommendedStandaloneContext(64G Mac, 5GiB 256K model) = %d, want 131072", got)
	}

	s.recentServices = []core.ServicePreset{
		{Model: model.Name, Engine: eng.Name, ContextSize: 8192},
	}
	req := s.defaultStandaloneStartRequest(model, eng.Name)
	if req.ContextSize != 131072 {
		t.Fatalf("legacy unnamed 8192 preset should upgrade to 131072, got %d", req.ContextSize)
	}

	s.recentServices = []core.ServicePreset{
		{PresetName: "my-8k-preset", Model: model.Name, Engine: eng.Name, ContextSize: 8192},
	}
	namedReq := s.defaultStandaloneStartRequest(model, eng.Name)
	if namedReq.ContextSize != 8192 {
		t.Fatalf("explicit named 8192 preset must be preserved, got %d", namedReq.ContextSize)
	}

	s.recentServices = []core.ServicePreset{
		{Model: model.Name, Engine: eng.Name, ContextSize: 8192, ExtraArgs: []string{"--temp", "0.2"}},
	}
	customReq := s.defaultStandaloneStartRequest(model, eng.Name)
	if customReq.ContextSize != 8192 {
		t.Fatalf("unnamed preset with custom args must be preserved, got %d", customReq.ContextSize)
	}
}

func TestServiceParamsCommandPreviewsMatchStandaloneDefaults(t *testing.T) {
	llamaEng := core.EngineAsset{Name: "llama.cpp · b13526", Family: "llama-cpp", Backend: "metal", Path: "/engines/llama-server"}
	mlxEng := core.EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Backend: "metal", Kind: "local_installation", Path: "/engines/mlx/installation.json"}
	vllmEng := core.EngineAsset{Name: "vLLM · 0.31.0", Family: "vllm", Backend: "cuda", Kind: "local_installation", Path: "/engines/vllm/installation.json"}
	gguf := core.ModelAsset{Name: "Qwen3-8B.gguf", Format: "gguf", Available: true, Path: "/models/Qwen3-8B.gguf"}
	mlxDir := core.ModelAsset{Name: "Qwen3-8B-MLX", Format: "directory", QuantFormat: "mlx", Available: true, Path: "/models/Qwen3-8B-MLX"}
	hfDir := core.ModelAsset{Name: "Qwen3-8B-HF", Format: "directory", Available: true, Path: "/models/Qwen3-8B-HF"}

	s := newRegistryState("services", []core.EngineAsset{llamaEng, mlxEng, vllmEng}, []core.ModelAsset{gguf, mlxDir, hfDir})

	s.serviceParams = serviceParamsDrawerState{engine: llamaEng.Name, model: gguf.Name, portText: "8080", flashAttn: true}
	llamaPrev := s.buildServiceParamsCommandPreview(gguf, true, core.StandaloneStartRequest{ContextSize: 32768, Port: 8080})
	for _, want := range []string{"-c 32768", "-np 1", "-fa on", "--cache-reuse 256", "--jinja"} {
		if !strings.Contains(llamaPrev, want) {
			t.Fatalf("llama preview %q missing %q", llamaPrev, want)
		}
	}

	s.serviceParams = serviceParamsDrawerState{engine: mlxEng.Name, model: mlxDir.Name, portText: "8080"}
	mlxPrev := s.buildServiceParamsCommandPreview(mlxDir, true, core.StandaloneStartRequest{ContextSize: 65536, Port: 8080})
	for _, want := range []string{"--max-tokens 16384", "--temp 0.6"} {
		if !strings.Contains(mlxPrev, want) {
			t.Fatalf("mlx preview %q missing %q", mlxPrev, want)
		}
	}

	s.serviceParams = serviceParamsDrawerState{engine: vllmEng.Name, model: hfDir.Name, portText: "8000"}
	vllmPrev := s.buildServiceParamsCommandPreview(hfDir, true, core.StandaloneStartRequest{ContextSize: 32768, Port: 8000})
	if !strings.Contains(vllmPrev, "--gpu-memory-utilization 0.85") {
		t.Fatalf("vllm preview %q missing --gpu-memory-utilization 0.85", vllmPrev)
	}

	tinyDir := filepath.Join(t.TempDir(), "tiny-gemma4-vl-hf")
	if err := os.MkdirAll(tinyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tinyDir, "config.json"), []byte(`{"model_type":"gemma4","text_config":{"layer_types":["sliding_attention","sliding_attention","sliding_attention","full_attention"],"num_hidden_layers":4,"num_kv_shared_layers":0}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	vllmMetalEng := core.EngineAsset{Name: "vLLM · 0.31.0", Family: "vllm", Backend: "metal", Kind: "local_installation", Path: "/engines/vllm/installation.json"}
	tinyModel := core.ModelAsset{Name: "tiny-gemma4-vl-hf", Format: "directory", Available: true, Path: tinyDir}
	macState := newRegistryState("services", []core.EngineAsset{vllmMetalEng}, []core.ModelAsset{tinyModel})
	macState.nodes.activeID = core.LocalNodeID
	macState.nodes.snapshots = []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: core.LocalNodeID, Platform: "darwin/arm64"}, Online: true}}
	macState.serviceParams = serviceParamsDrawerState{engine: vllmMetalEng.Name, model: tinyModel.Name, portText: "8000"}
	macPrev := macState.buildServiceParamsCommandPreview(tinyModel, true, core.StandaloneStartRequest{ContextSize: 16384, Port: 8000})
	if !strings.Contains(macPrev, "--gpu-memory-utilization 0.70") {
		t.Fatalf("darwin metal coprime hybrid vllm preview %q missing --gpu-memory-utilization 0.70", macPrev)
	}
}
