package engine

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestLlamaCppStandaloneAndFormalBuildLaunchArgs(t *testing.T) {
	builder, ok := drvAsLaunchArgBuilder("llama-cpp")
	if !ok {
		t.Fatal("llama-cpp does not implement LaunchArgBuilder")
	}

	stdArgs, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   "/models/qwen3.gguf",
		ServedModel: "qwen3-8b",
		ContextSize: 32768,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "8080"},
		System:      "Darwin",
		Backend:     "metal",
		Standalone:  true,
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs(standalone): %v", err)
	}
	wantStd := []string{
		"-m", "/models/qwen3.gguf", "-ngl", "99", "-c", "32768",
		"-np", "1", "-fa", "on", "--cache-reuse", "256", "--jinja", "--metrics",
		"--alias", "qwen3-8b", "--host", "127.0.0.1", "--port", "8080",
	}
	if !slices.Equal(stdArgs, wantStd) {
		t.Fatalf("llama-cpp standalone args = %v, want %v", stdArgs, wantStd)
	}

	formalArgs, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   "/models/qwen3.gguf",
		ServedModel: "qwen3-8b",
		ContextSize: 8192,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "48857"},
		System:      "Darwin",
		Backend:     "metal",
		Standalone:  false,
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs(formal): %v", err)
	}
	wantFormal := []string{
		"-m", "/models/qwen3.gguf", "-ngl", "99", "-c", "8192",
		"-np", "1", "--metrics", "--no-context-shift",
		"--alias", "qwen3-8b", "--host", "127.0.0.1", "--port", "48857",
	}
	if !slices.Equal(formalArgs, wantFormal) {
		t.Fatalf("llama-cpp formal args = %v, want %v", formalArgs, wantFormal)
	}
}

func TestMLXLMStandaloneAndFormalBuildLaunchArgs(t *testing.T) {
	builder, ok := drvAsLaunchArgBuilder("mlx-lm")
	if !ok {
		t.Fatal("mlx-lm does not implement LaunchArgBuilder")
	}

	for _, tc := range []struct {
		ctx  int
		want int
	}{
		{0, 8192},
		{2048, 2048},
		{4096, 4096},
		{8192, 4096},
		{16384, 4096},
		{32768, 8192},
		{65536, 16384},
		{131072, 16384},
	} {
		if got := StandaloneMLXMaxTokens(tc.ctx); got != tc.want {
			t.Fatalf("StandaloneMLXMaxTokens(%d) = %d, want %d", tc.ctx, got, tc.want)
		}
	}

	lmArgs, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   "/models/qwen3-mlx",
		ContextSize: 65536,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "8080"},
		Standalone:  true,
		UseMLXVLM:   false,
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs(mlx_lm): %v", err)
	}
	wantLM := []string{
		"-m", "mlx_lm.server", "--model", "/models/qwen3-mlx",
		"--max-tokens", "16384", "--temp", "0.6",
		"--host", "127.0.0.1", "--port", "8080",
	}
	if !slices.Equal(lmArgs, wantLM) {
		t.Fatalf("mlx_lm standalone args = %v, want %v", lmArgs, wantLM)
	}

	vlmArgs, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   "/models/qwen4-mlx",
		ContextSize: 32768,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "8080"},
		Standalone:  true,
		UseMLXVLM:   true,
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs(mlx_vlm): %v", err)
	}
	wantVLM := []string{
		"-m", "mlx_vlm.server", "--model", "/models/qwen4-mlx",
		"--max-tokens", "8192",
		"--host", "127.0.0.1", "--port", "8080",
	}
	if !slices.Equal(vlmArgs, wantVLM) {
		t.Fatalf("mlx_vlm standalone args = %v, want %v", vlmArgs, wantVLM)
	}

	formalArgs, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:        "/models/qwen3-mlx",
		ServedModel:      "qwen3-mlx",
		ContextSize:      8192,
		ServerScriptPath: "/state/mlx_server.py",
		NetworkArgs:      []string{"--host", "127.0.0.1", "--port", "48857"},
		Standalone:       false,
	})
	if err != nil {
		t.Fatalf("BuildLaunchArgs(formal): %v", err)
	}
	if slices.Contains(formalArgs, "--max-tokens") || slices.Contains(formalArgs, "--temp") {
		t.Fatalf("formal mlx args must not include standalone flags: %v", formalArgs)
	}
}

func TestVLLMStandaloneAndFormalBuildLaunchArgs(t *testing.T) {
	builder, ok := drvAsLaunchArgBuilder("vllm")
	if !ok {
		t.Fatal("vllm does not implement LaunchArgBuilder")
	}
	tmp := t.TempDir()
	qwenDir := filepath.Join(tmp, "qwen3")
	llama3Dir := filepath.Join(tmp, "llama3")
	unknownDir := filepath.Join(tmp, "unknown")
	for dir, cfg := range map[string]string{
		qwenDir:    `{"model_type":"qwen3"}`,
		llama3Dir:  `{"model_type":"llama","vocab_size":128256}`,
		unknownDir: `{"model_type":"custom_arch_xyz"}`,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	qwenArgs, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   qwenDir,
		ServedModel: "qwen3",
		ContextSize: 32768,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "8000"},
		System:      "Linux",
		Backend:     "cuda",
		Standalone:  true,
	})
	if err != nil {
		t.Fatalf("vllm standalone qwen3: %v", err)
	}
	wantQwen := []string{
		"-m", "vllm.entrypoints.openai.api_server", "--model", qwenDir,
		"--max-model-len", "32768", "--gpu-memory-utilization", "0.85",
		"--enable-auto-tool-choice", "--tool-call-parser", "hermes",
		"--served-model-name", "qwen3", "--host", "127.0.0.1", "--port", "8000",
	}
	if !slices.Equal(qwenArgs, wantQwen) {
		t.Fatalf("vllm standalone qwen3 args = %v, want %v", qwenArgs, wantQwen)
	}

	if got := InferVLLMToolCallParser(llama3Dir); got != "llama3_json" {
		t.Fatalf("InferVLLMToolCallParser(llama3) = %q, want llama3_json", got)
	}

	unkArgs, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   unknownDir,
		ServedModel: "unk",
		ContextSize: 32768,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "8000"},
		System:      "Linux",
		Backend:     "cuda",
		Standalone:  true,
	})
	if err != nil {
		t.Fatalf("vllm standalone unknown: %v", err)
	}
	if slices.Contains(unkArgs, "--enable-auto-tool-choice") || slices.Contains(unkArgs, "--tool-call-parser") {
		t.Fatalf("vllm unknown arch must not emit tool call parser: %v", unkArgs)
	}

	cpuArgs, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   qwenDir,
		ServedModel: "qwen3",
		ContextSize: 8192,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "8000"},
		System:      "Linux",
		Backend:     "cpu",
		Standalone:  true,
	})
	if err != nil {
		t.Fatalf("vllm standalone cpu: %v", err)
	}
	if idx := slices.Index(cpuArgs, "--gpu-memory-utilization"); idx < 0 || cpuArgs[idx+1] != "0.40" {
		t.Fatalf("vllm cpu should keep 0.40 gpu-memory-utilization: %v", cpuArgs)
	}

	formalArgs, err := builder.BuildLaunchArgs(LaunchArgRequest{
		ModelPath:   qwenDir,
		ServedModel: "qwen3",
		ContextSize: 8192,
		NetworkArgs: []string{"--host", "127.0.0.1", "--port", "48857"},
		System:      "Linux",
		Backend:     "cuda",
		Standalone:  false,
	})
	if err != nil {
		t.Fatalf("vllm formal: %v", err)
	}
	if idx := slices.Index(formalArgs, "--gpu-memory-utilization"); idx < 0 || formalArgs[idx+1] != "0.40" || slices.Contains(formalArgs, "--enable-auto-tool-choice") {
		t.Fatalf("vllm formal args changed unexpectedly: %v", formalArgs)
	}
}

func TestVLLMDarwinSingleRegionMetalGPUMemoryUtilization(t *testing.T) {
	builder, ok := drvAsLaunchArgBuilder("vllm")
	if !ok {
		t.Fatal("vllm does not implement LaunchArgBuilder")
	}
	tmp := t.TempDir()
	writeModel := func(name, cfg string) string {
		dir := filepath.Join(tmp, name)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		return dir
	}

	tinyGemma4 := writeModel("tiny-gemma4-vl", `{"model_type":"gemma4","text_config":{"layer_types":["sliding_attention","sliding_attention","sliding_attention","full_attention"],"num_hidden_layers":4,"num_kv_shared_layers":0}}`)
	gemma4MultiRegion := writeModel("gemma4-multi", `{"model_type":"gemma4","text_config":{"layer_types":["sliding_attention","sliding_attention","full_attention","sliding_attention","sliding_attention","full_attention"],"num_hidden_layers":6,"num_kv_shared_layers":0}}`)
	gemma4SharedCoprime := writeModel("gemma4-shared-coprime", `{"model_type":"gemma4","text_config":{"layer_types":["sliding_attention","sliding_attention","sliding_attention","full_attention","sliding_attention","full_attention"],"num_hidden_layers":6,"num_kv_shared_layers":2}}`)
	gemma3CoprimePattern := writeModel("gemma3-4b", `{"model_type":"gemma3","text_config":{"num_hidden_layers":34,"sliding_window_pattern":6}}`)
	gemma3MultiPattern := writeModel("gemma3-1b", `{"model_type":"gemma3","text_config":{"num_hidden_layers":26,"_sliding_window_pattern":6}}`)
	oneLayerUniform := writeModel("one-layer", `{"model_type":"qwen3","num_hidden_layers":1}`)
	multiLayerUniform := writeModel("multi-layer", `{"model_type":"qwen3","num_hidden_layers":4}`)

	cases := []struct {
		name       string
		system     string
		backend    string
		modelPath  string
		standalone bool
		want       string
	}{
		{"darwin_default_backend_coprime_hybrid", "Darwin", "", tinyGemma4, true, "0.70"},
		{"darwin_metal_coprime_hybrid", "Darwin", "metal", tinyGemma4, true, "0.70"},
		{"linux_cuda_coprime_hybrid", "Linux", "cuda", tinyGemma4, true, "0.85"},
		{"darwin_cpu_coprime_hybrid", "Darwin", "cpu", tinyGemma4, true, "0.40"},
		{"darwin_formal_coprime_hybrid", "Darwin", "metal", tinyGemma4, false, "0.40"},
		{"darwin_metal_multi_region_hybrid", "Darwin", "metal", gemma4MultiRegion, true, "0.85"},
		{"darwin_metal_kv_shared_coprime", "Darwin", "metal", gemma4SharedCoprime, true, "0.70"},
		{"darwin_metal_sw_pattern_coprime", "Darwin", "metal", gemma3CoprimePattern, true, "0.70"},
		{"darwin_metal_sw_pattern_multi_region", "Darwin", "metal", gemma3MultiPattern, true, "0.85"},
		{"darwin_metal_one_layer_uniform", "Darwin", "metal", oneLayerUniform, true, "0.70"},
		{"darwin_metal_multi_layer_uniform", "Darwin", "metal", multiLayerUniform, true, "0.85"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := DefaultVLLMGPUMemoryUtilization(tc.system, tc.backend, tc.modelPath, tc.standalone); got != tc.want {
				t.Fatalf("DefaultVLLMGPUMemoryUtilization(%q, %q, %q, %v) = %q, want %q", tc.system, tc.backend, tc.name, tc.standalone, got, tc.want)
			}
			args, err := builder.BuildLaunchArgs(LaunchArgRequest{
				ModelPath:   tc.modelPath,
				ServedModel: tc.name,
				ContextSize: 16384,
				NetworkArgs: []string{"--host", "127.0.0.1", "--port", "8000"},
				System:      tc.system,
				Backend:     tc.backend,
				Standalone:  tc.standalone,
			})
			if err != nil {
				t.Fatalf("BuildLaunchArgs: %v", err)
			}
			idx := slices.Index(args, "--gpu-memory-utilization")
			if idx < 0 || idx+1 >= len(args) || args[idx+1] != tc.want {
				t.Fatalf("args = %v, want --gpu-memory-utilization %s", args, tc.want)
			}
		})
	}
}
