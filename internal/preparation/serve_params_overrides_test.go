package preparation

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
)

func TestMergeExtraServiceFlagsStandaloneOverrides(t *testing.T) {
	llamaBase := []string{
		"/bin/llama-server", "-m", "/m.gguf", "-ngl", "99", "-c", "32768",
		"-np", "1", "-fa", "on", "--cache-reuse", "256", "--jinja", "--metrics",
		"--alias", "qwen", "--host", "127.0.0.1", "--port", "8080",
	}

	m1 := MergeExtraServiceFlags("llama-cpp", llamaBase, []string{"--cache-reuse", "0", "-fa", "off", "-np", "4", "--no-jinja"})
	if slices.Contains(m1, "256") || slices.Contains(m1, "--jinja") {
		t.Fatalf("llama overrides did not replace defaults: %v", m1)
	}
	if idx := slices.Index(m1, "--cache-reuse"); idx < 0 || m1[idx+1] != "0" {
		t.Fatalf("--cache-reuse override failed: %v", m1)
	}
	if idx := slices.Index(m1, "-fa"); idx < 0 || m1[idx+1] != "off" {
		t.Fatalf("-fa override failed: %v", m1)
	}
	if idx := slices.Index(m1, "-np"); idx < 0 || m1[idx+1] != "4" {
		t.Fatalf("-np override failed: %v", m1)
	}
	if !slices.Contains(m1, "--no-jinja") {
		t.Fatalf("--no-jinja missing: %v", m1)
	}

	mBare := MergeExtraServiceFlags("llama-cpp", llamaBase, []string{"--flash-attn", "--jinja"})
	faCount, jinjaCount := 0, 0
	for _, tok := range mBare {
		if tok == "-fa" || tok == "--flash-attn" {
			faCount++
		}
		if tok == "--jinja" || tok == "--no-jinja" {
			jinjaCount++
		}
	}
	if faCount != 1 || jinjaCount != 1 {
		t.Fatalf("duplicate flags after bare toggle override: fa=%d jinja=%d argv=%v", faCount, jinjaCount, mBare)
	}

	splashBase := []string{"/bin/splash", "serve", "--model", "local/q", "--model-dir", "/m.gguf", "--max-context", "32768", "--strict-thinking", "auto", "--host", "127.0.0.1", "--port", "8000"}
	sOff := MergeExtraServiceFlags("splash", splashBase, []string{"--strict-thinking", "off"})
	if idx := slices.Index(sOff, "--strict-thinking"); idx < 0 || sOff[idx+1] != "off" || slices.Contains(sOff, "auto") {
		t.Fatalf("splash --strict-thinking off override failed: %v", sOff)
	}
	sBare := MergeExtraServiceFlags("splash", splashBase, []string{"--strict-thinking"})
	if idx := slices.Index(sBare, "--strict-thinking"); idx < 0 || sBare[idx+1] != "on" || slices.Contains(sBare, "auto") {
		t.Fatalf("splash bare --strict-thinking override failed: %v", sBare)
	}

	mlxBase := []string{"/venv/bin/python", "-m", "mlx_lm.server", "--model", "/m", "--max-tokens", "8192", "--temp", "0.6", "--host", "127.0.0.1", "--port", "8080"}
	mlxOver := MergeExtraServiceFlags("mlx-lm", mlxBase, []string{"--temp", "0.2", "--max-tokens=16384"})
	if idx := slices.Index(mlxOver, "--temp"); idx < 0 || mlxOver[idx+1] != "0.2" || slices.Contains(mlxOver, "0.6") {
		t.Fatalf("mlx-lm --temp override failed: %v", mlxOver)
	}
	if idx := slices.Index(mlxOver, "--max-tokens"); idx < 0 || mlxOver[idx+1] != "16384" || slices.Contains(mlxOver, "8192") {
		t.Fatalf("mlx-lm --max-tokens override failed: %v", mlxOver)
	}

	vllmBase := []string{"/venv/bin/python", "-m", "vllm.entrypoints.openai.api_server", "--model", "/m", "--gpu-memory-utilization", "0.85", "--enable-auto-tool-choice", "--tool-call-parser", "hermes"}
	vllmOver := MergeExtraServiceFlags("vllm", vllmBase, []string{"--gpu-memory-utilization", "0.90", "--tool-call-parser", "qwen3_coder", "--disable-auto-tool-choice"})
	if idx := slices.Index(vllmOver, "--gpu-memory-utilization"); idx < 0 || vllmOver[idx+1] != "0.90" {
		t.Fatalf("vllm gpu-memory-utilization override failed: %v", vllmOver)
	}
	if idx := slices.Index(vllmOver, "--tool-call-parser"); idx < 0 || vllmOver[idx+1] != "qwen3_coder" || slices.Contains(vllmOver, "hermes") {
		t.Fatalf("vllm tool-call-parser override failed: %v", vllmOver)
	}
	if !slices.Contains(vllmOver, "--disable-auto-tool-choice") || slices.Contains(vllmOver, "--enable-auto-tool-choice") {
		t.Fatalf("vllm tool-choice toggle override failed: %v", vllmOver)
	}
}

func TestCommunityLlamaServePlanIncludesStandaloneAgentFlags(t *testing.T) {
	tmp := t.TempDir()
	gguf := writeTestGGUF(t, filepath.Join(tmp, "qwen3.gguf"), 12,
		ggufKV{"general.name", "Qwen3-Agent"}, ggufKV{"general.architecture", "qwen3"},
		ggufKV{"qwen3.context_length", uint32(131072)}, ggufKV{"qwen3.block_count", uint32(8)},
	)
	exe := candTestLlamaBin(t, filepath.Join(tmp, "bin"))
	plan, err := PrepareServePlanTyped(context.Background(), ServePrepareOptions{
		ModelPath: gguf, EnginePath: exe, ContextSize: 32768, Port: IntPtr(48940),
		System: "Darwin", DarwinNoMetal: BoolPtr(false), SkipWritePlan: true,
	})
	if err != nil {
		t.Fatalf("PrepareServePlanTyped: %v", err)
	}
	for _, pair := range [][2]string{{"-np", "1"}, {"-fa", "on"}, {"--cache-reuse", "256"}} {
		idx := slices.Index(plan.Argv, pair[0])
		if idx < 0 || idx+1 >= len(plan.Argv) || plan.Argv[idx+1] != pair[1] {
			t.Fatalf("community llama-cpp missing %v in %v", pair, plan.Argv)
		}
	}
	if !slices.Contains(plan.Argv, "--jinja") {
		t.Fatalf("community llama-cpp missing --jinja in %v", plan.Argv)
	}
}

func TestDirectStrataQwen4StandaloneAllowsThinkingFormalKeepsOff(t *testing.T) {
	stdCfg := buildDirectStrataQwen4Config("/term", "/prep/pack", "/prep/trunk40.gguf", "/m/ple.gguf", "/prep", 48857, true)
	if _, hasThinking := stdCfg["thinking"]; hasThinking {
		t.Fatalf("standalone strata qwen4 config should not hardcode thinking: %+v", stdCfg)
	}
	if _, hasEffort := stdCfg["effort"]; hasEffort {
		t.Fatalf("standalone strata qwen4 config should not hardcode effort: %+v", stdCfg)
	}
	formalCfg := buildDirectStrataQwen4Config("/term", "/prep/pack", "/prep/trunk40.gguf", "/m/ple.gguf", "/prep", 48857, false)
	if formalCfg["thinking"] != "off" || formalCfg["effort"] != "off" {
		t.Fatalf("formal strata qwen4 config should preserve deterministic off defaults: %+v", formalCfg)
	}
}
