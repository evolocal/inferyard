package community

import (
	"slices"
	"testing"
)

func TestMMProjSanitizationPreservesPlaceholder(t *testing.T) {
	gotSpace := SanitizeLaunchCommand([]string{
		"/Users/alice/.inferyard/engines/llama-server",
		"-m", "/Users/alice/models/qwen3-vl-8b.gguf",
		"--mmproj", "/Users/alice/models/mmproj-f16.gguf",
		"--ctx-size", "16384",
	})
	wantSpace := []string{"llama-server", "-m", "<model>", "--mmproj", "<mmproj>", "--ctx-size", "16384"}
	if !slices.Equal(gotSpace, wantSpace) {
		t.Fatalf("SanitizeLaunchCommand(space mmproj) = %v, want %v", gotSpace, wantSpace)
	}

	gotEq := SanitizeLaunchCommand([]string{
		"/usr/local/bin/llama-server",
		"--model=/tmp/qwen-vl.gguf",
		"--mmproj=/tmp/mmproj.gguf",
	})
	wantEq := []string{"llama-server", "--model=<model>", "--mmproj=<mmproj>"}
	if !slices.Equal(gotEq, wantEq) {
		t.Fatalf("SanitizeLaunchCommand(eq mmproj) = %v, want %v", gotEq, wantEq)
	}

	gotPreserved := SanitizeLaunchCommand([]string{
		"llama-server",
		"-m", "<model>",
		"--mmproj", "<mmproj>",
		"-fa", "on",
	})
	wantPreserved := []string{"llama-server", "-m", "<model>", "--mmproj", "<mmproj>", "-fa", "on"}
	if !slices.Equal(gotPreserved, wantPreserved) {
		t.Fatalf("SanitizeLaunchCommand(preserved mmproj) = %v, want %v", gotPreserved, wantPreserved)
	}

	cfg := SanitizeLaunchConfig(&LaunchConfig{
		Command:     []string{"llama-server", "--mmproj", "/Users/alice/models/mmproj-f16.gguf"},
		StartupArgs: []string{"--mmproj", "/Users/alice/models/mmproj-f16.gguf", "-fa", "on"},
	})
	if cfg == nil {
		t.Fatal("expected non-nil sanitized LaunchConfig")
	}
	if !slices.Equal(cfg.Command, []string{"llama-server", "--mmproj", "<mmproj>"}) {
		t.Fatalf("cfg.Command = %v, want [llama-server --mmproj <mmproj>]", cfg.Command)
	}
	if !slices.Equal(cfg.StartupArgs, []string{"--mmproj", "<mmproj>", "-fa", "on"}) {
		t.Fatalf("cfg.StartupArgs = %v, want [--mmproj <mmproj> -fa on]", cfg.StartupArgs)
	}

	cfgEq := SanitizeLaunchConfig(&LaunchConfig{
		StartupArgs: []string{"--mmproj=/tmp/mmproj.gguf", "--mmproj", "<mmproj>"},
	})
	if cfgEq == nil || !slices.Equal(cfgEq.StartupArgs, []string{"--mmproj=<mmproj>", "--mmproj", "<mmproj>"}) {
		t.Fatalf("cfgEq.StartupArgs = %+v", cfgEq)
	}

	ctx := int64(16384)
	built := BuildLaunchConfigFromStartupArgs("llama-cpp", nil, []string{
		"-m", "/Users/alice/models/qwen-vl.gguf",
		"--mmproj", "/Users/alice/models/mmproj-bf16.gguf",
		"-fa", "on",
	}, &ctx)
	if built == nil || !slices.Equal(built.StartupArgs, []string{"--mmproj", "<mmproj>", "-fa", "on"}) {
		t.Fatalf("BuildLaunchConfigFromStartupArgs(mmproj) = %+v", built)
	}
}

func TestBenchmarkDeepLinkRoundTripAndValidation(t *testing.T) {
	raw := FormatBenchmarkDeepLink(DeepLinkBenchmarkTarget{
		ArtifactID:     "model-qwen3-8b-q4",
		Title:          "Qwen3 8B",
		Engine:         "llama-cpp",
		Suite:          "zh-os-ops",
		ReasoningMode:  "on",
		ContextSize:    32768,
		MemoryOverride: true,
	})
	parsed, err := ParseBenchmarkDeepLink(raw)
	if err != nil {
		t.Fatalf("ParseBenchmarkDeepLink(%q) error = %v", raw, err)
	}
	if parsed.ArtifactID != "model-qwen3-8b-q4" || parsed.Title != "Qwen3 8B" || parsed.Engine != "llama-cpp" ||
		parsed.Suite != "zh-os-ops" || parsed.ReasoningMode != "on" || parsed.ContextSize != 32768 || !parsed.MemoryOverride {
		t.Fatalf("unexpected parsed benchmark target: %+v", parsed)
	}

	for _, badURL := range []string{
		"https://evil.example/benchmark?artifact_id=a",
		"inferyard://launch?artifact_id=a",
		"inferyard://benchmark?title=MissingID",
		"inferyard://benchmark?artifact_id=../etc/passwd",
		"inferyard://benchmark?artifact_id=a&suite=zh/core",
		"inferyard://benchmark?artifact_id=a&suite=ZH%20CORE",
		"inferyard://benchmark?artifact_id=a&reasoning_mode=auto",
		"inferyard://benchmark?artifact_id=a&context_size=0",
		"inferyard://benchmark?artifact_id=a&context_size=99999999",
		"inferyard://benchmark?artifact_id=sk-secret1234567890",
		"inferyard://benchmark?artifact_id=a&api_key=sk-1234567890",
		"inferyard://benchmark?artifact_id=a&title=bad\nline",
	} {
		if _, err := ParseBenchmarkDeepLink(badURL); err == nil {
			t.Errorf("expected error for invalid benchmark deep link %q", badURL)
		}
	}
}
