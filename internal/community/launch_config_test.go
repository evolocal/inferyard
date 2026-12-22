package community

import (
	"slices"
	"testing"
)

func TestSanitizeLaunchCommandRedactsPathsAndCredentials(t *testing.T) {
	got := SanitizeLaunchCommand([]string{
		"/Users/alice/.inferyard/engines/llama-server",
		"-m", "/Users/alice/models/qwen3-8b-q4.gguf",
		"--host", "127.0.0.1",
		"--port", "8080",
		"--ctx-size", "8192",
		"-fa", "on",
		"--paged-ssd-cache-dir", "/tmp/cache",
	})
	want := []string{"llama-server", "-m", "<model>", "--ctx-size", "8192", "-fa", "on"}
	if !slices.Equal(got, want) {
		t.Fatalf("SanitizeLaunchCommand() = %v, want %v", got, want)
	}

	if cred := SanitizeLaunchCommand([]string{"llama-server", "--api-key", "sk-secret"}); cred != nil {
		t.Fatalf("expected credential command to be rejected, got %v", cred)
	}
}

func TestBuildLaunchConfigFromStartupArgs(t *testing.T) {
	ctx := int64(16384)
	cfg := BuildLaunchConfigFromStartupArgs("llama-cpp", nil, []string{"--n-gpu-layers", "99", "--threads", "8", "-fa", "on", "-ctk", "q8_0"}, &ctx)
	if cfg == nil {
		t.Fatal("expected non-nil launch config")
	}
	if cfg.ContextSize == nil || *cfg.ContextSize != 16384 {
		t.Fatalf("unexpected context size: %v", cfg.ContextSize)
	}
	if cfg.GPULayers == nil || *cfg.GPULayers != 99 {
		t.Fatalf("unexpected gpu layers: %v", cfg.GPULayers)
	}
	if cfg.Threads == nil || *cfg.Threads != 8 {
		t.Fatalf("unexpected threads: %v", cfg.Threads)
	}
	if !slices.Equal(cfg.StartupArgs, []string{"-fa", "on", "-ctk", "q8_0"}) {
		t.Fatalf("unexpected startup args: %v", cfg.StartupArgs)
	}
	if len(cfg.Command) == 0 || cfg.Command[0] != "llama-server" {
		t.Fatalf("unexpected synthesized command: %v", cfg.Command)
	}
}

func TestLaunchDeepLinkRoundTripAndValidation(t *testing.T) {
	ngl := 99
	threads := 8
	raw := BuildLaunchDeepLink(DeepLinkLaunchTarget{
		ArtifactID:  "qwen3-8b-q4-k-m",
		Title:       "Qwen3 8B",
		Engine:      "llama-cpp",
		ContextSize: 8192,
		GPULayers:   &ngl,
		Threads:     &threads,
		ExtraArgs:   []string{"-fa", "on"},
		Formal:      true,
	})
	parsed, err := ParseLaunchDeepLink(raw)
	if err != nil {
		t.Fatalf("ParseLaunchDeepLink(%q) error = %v", raw, err)
	}
	if parsed.ArtifactID != "qwen3-8b-q4-k-m" || parsed.Engine != "llama-cpp" || parsed.ContextSize != 8192 || !parsed.Formal {
		t.Fatalf("unexpected parsed target: %+v", parsed)
	}
	if parsed.GPULayers == nil || *parsed.GPULayers != 99 || parsed.Threads == nil || *parsed.Threads != 8 {
		t.Fatalf("unexpected numeric fields: %+v", parsed)
	}
	if !slices.Equal(parsed.ExtraArgs, []string{"-fa", "on"}) {
		t.Fatalf("unexpected extra args: %v", parsed.ExtraArgs)
	}

	if _, err := ParseLaunchDeepLink("https://evil.example/launch?artifact_id=a"); err == nil {
		t.Fatal("expected non-inferyard scheme to fail")
	}
	if _, err := ParseLaunchDeepLink("inferyard://launch?artifact_id=a&arg=--api-key&arg=sk-123"); err == nil {
		t.Fatal("expected credential arg in deeplink to fail")
	}
}
