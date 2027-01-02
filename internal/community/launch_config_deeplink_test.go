package community

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
)

func buildLaunchDeepLink(target DeepLinkLaunchTarget) string {
	q := url.Values{}
	if id := strings.TrimSpace(target.ArtifactID); id != "" {
		q.Set("artifact_id", id)
	}
	if title := strings.TrimSpace(target.Title); title != "" {
		q.Set("title", title)
	}
	if eng := strings.ToLower(strings.TrimSpace(target.Engine)); eng != "" {
		q.Set("engine", eng)
	}
	if target.ContextSize > 0 {
		q.Set("context_size", strconv.FormatInt(target.ContextSize, 10))
	}
	if target.GPULayers != nil {
		q.Set("gpu_layers", strconv.Itoa(*target.GPULayers))
	}
	if target.Threads != nil {
		q.Set("threads", strconv.Itoa(*target.Threads))
	}
	if target.Formal {
		q.Set("formal", "1")
	}
	if target.MemoryOverride {
		q.Set("memory_override", "1")
	}
	for _, arg := range target.ExtraArgs {
		if trimmed := strings.TrimSpace(arg); trimmed != "" {
			q.Add("arg", trimmed)
		}
	}
	appendDeepLinkTuningFields(q, target)
	return "inferyard://launch?" + q.Encode()
}

func needsDeepLinkStringPrefix(s string) bool {
	return s == "true" || s == "false" || strings.HasPrefix(s, deepLinkStringPrefix) ||
		deepLinkIntRe.MatchString(s) || deepLinkFloatRe.MatchString(s)
}

func appendDeepLinkTuningFields(q url.Values, target DeepLinkLaunchTarget) {
	if env := sanitizeLaunchEnv(target.Env); len(env) > 0 {
		keys := make([]string, 0, len(env))
		for k := range env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			q.Add("env", k+"="+env[k])
		}
	}
	if reqs := sanitizeLaunchRequestParams(target.RequestParams); len(reqs) > 0 {
		keys := make([]string, 0, len(reqs))
		for k := range reqs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			encoded := fmt.Sprint(reqs[k])
			if s, ok := reqs[k].(string); ok && needsDeepLinkStringPrefix(s) {
				encoded = deepLinkStringPrefix + s
			}
			q.Add("req_param", k+"="+encoded)
		}
	}
	if tune := sanitizeLaunchTuning(target.Tuning); tune != nil {
		q.Set("tune_source", tune.Source)
		if tune.AnswerClass != "" {
			q.Set("tune_class", tune.AnswerClass)
		}
		if tune.Mode != "" {
			q.Set("tune_mode", tune.Mode)
		}
	}
}

func TestUnifiedLaunchScannerCredentialsAndSafeTokenFlags(t *testing.T) {
	for _, badCmd := range [][]string{
		{"llama-server", "--api-key", "plainsecret"},
		{"llama-server", "--hf-token=hf_1234567890abcdef"},
		{"llama-server", "--endpoint=https://alice:pass@example.com/v1"},
		{"llama-server", "--custom-secret", "val"},
	} {
		if got := SanitizeLaunchCommand(badCmd); got != nil {
			t.Fatalf("SanitizeLaunchCommand(%v) = %v, want nil", badCmd, got)
		}
	}

	san := SanitizeLaunchConfig(&LaunchConfig{
		StartupArgs: []string{
			"--api-key", "plainsecret",
			"--hf-token=hf_1234567890abcdef",
			"--custom-auth", "tok",
			"sk-1234567890abcdef1234",
			"--weights", "sk-1234567890abcdef1234",
			"--weights=hf_1234567890abcdef",
			"--max-tokens", "2048",
			"--tokenizer-mode", "auto",
		},
	})
	wantArgs := []string{"--max-tokens", "2048", "--tokenizer-mode", "auto"}
	if san == nil || !slices.Equal(san.StartupArgs, wantArgs) {
		t.Fatalf("SanitizeLaunchConfig(credentials) = %+v, want %v", san, wantArgs)
	}

	cliCfg := BuildLaunchConfigFromRunEngineWithTuning(
		"llama-cpp",
		nil,
		[]string{"-m", "/tmp/model.gguf", "--api-key", "plainsecret", "--foo=sk-1234567890abcdef1234", "--max-tokens", "1024", "-fa", "on"},
		"",
		nil,
		nil,
	)
	if cliCfg == nil || !slices.Equal(cliCfg.StartupArgs, []string{"--max-tokens", "1024", "-fa", "on"}) {
		t.Fatalf("BuildLaunchConfigFromRunEngineWithTuning(credentials) = %+v", cliCfg)
	}
	for _, tok := range cliCfg.Command {
		if strings.Contains(tok, "secret") || strings.Contains(tok, "api-key") {
			t.Fatalf("credential leaked into synthesized Command: %v", cliCfg.Command)
		}
	}
}

func TestUnifiedLaunchScannerDanglingLocalPathsAndRuntimeConfig(t *testing.T) {
	cmd := SanitizeLaunchCommand([]string{
		"/opt/llama-server",
		"--flash-attn",
		"--serve-record", "/tmp/rec.json",
		"-md=/tmp/draft.gguf",
		"--ple-gguf", "/tmp/ple.gguf",
		"--chat-template-file",
	})
	if !slices.Equal(cmd, []string{"llama-server", "--flash-attn"}) {
		t.Fatalf("SanitizeLaunchCommand(dangling) = %v, want [llama-server --flash-attn]", cmd)
	}

	san := SanitizeLaunchConfig(&LaunchConfig{
		StartupArgs: []string{
			"--flash-attn",
			"--serve-record", "/tmp/rec.json",
			"-md=/tmp/draft.gguf",
			"--paged-ssd-cache-dir", "/tmp/cache",
			"--tokenizer=./local-tok",
			"--chat-template-file",
		},
	})
	if san == nil || !slices.Equal(san.StartupArgs, []string{"--flash-attn"}) {
		t.Fatalf("SanitizeLaunchConfig(dangling) = %+v, want [--flash-attn]", san)
	}

	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "strata-runtime.json")
	if err := os.WriteFile(cfgPath, []byte(`{
		"exe": "component:strata-q4-lite",
		"args": ["--pack", "/Users/alice/pack", "--max-context", "16384", "--prefill", "4096"]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	lc := BuildLaunchConfigFromRunEngineWithTuning(
		"strata",
		[]string{"/opt/venv/bin/python", "/opt/strata/serve/server.py", "--engine", "strata", "--config", cfgPath},
		[]string{"/opt/strata/serve/server.py", "--engine", "strata", "--extra-dir=./local-secret", "--api-key", "secretval", "--parallel", "2"},
		"",
		nil,
		nil,
	)
	if lc == nil {
		t.Fatal("expected non-nil strata launch config")
	}
	wantCmd := []string{"python", "serve/server.py", "--engine", "strata", "--config", "<config>", "--parallel", "2"}
	if !slices.Equal(lc.Command, wantCmd) {
		t.Fatalf("strata Command = %v, want %v", lc.Command, wantCmd)
	}
	if lc.ContextSize == nil || *lc.ContextSize != 16384 {
		t.Fatalf("strata ContextSize = %v, want 16384", lc.ContextSize)
	}
	if !slices.Equal(lc.StartupArgs, []string{"--prefill", "4096"}) {
		t.Fatalf("strata StartupArgs = %v, want [--prefill 4096]", lc.StartupArgs)
	}
}

func TestUnifiedLaunchScannerWeightsAndCapBoundary(t *testing.T) {
	cmdPath := SanitizeLaunchCommand([]string{"splash", "serve", "--weights", "/tmp/w.safetensors", "--weights=./local.gguf", "--kv-format", "bf16"})
	wantCmdPath := []string{"splash", "serve", "--weights", "<model>", "--weights=<model>", "--kv-format", "bf16"}
	if !slices.Equal(cmdPath, wantCmdPath) {
		t.Fatalf("SanitizeLaunchCommand(--weights path) = %v, want %v", cmdPath, wantCmdPath)
	}
	cmdMode := SanitizeLaunchCommand([]string{"splash", "serve", "--weights", "auto", "--weights=original"})
	wantCmdMode := []string{"splash", "serve", "--weights", "auto", "--weights=original"}
	if !slices.Equal(cmdMode, wantCmdMode) {
		t.Fatalf("SanitizeLaunchCommand(--weights mode) = %v, want %v", cmdMode, wantCmdMode)
	}

	san := SanitizeLaunchConfig(&LaunchConfig{
		StartupArgs: []string{"--weights=", "--weights", "", "--weights", "auto", "--weights=original", "--weights"},
	})
	if san == nil || !slices.Equal(san.StartupArgs, []string{"--weights", "auto", "--weights=original"}) {
		t.Fatalf("SanitizeLaunchConfig(--weights edge) = %+v, want [--weights auto --weights=original]", san)
	}

	atCap := make([]string, 0, MaxLaunchStartupArgs+2)
	for i := range MaxLaunchStartupArgs - 1 {
		atCap = append(atCap, fmt.Sprintf("--flag-%02d", i))
	}
	atCap = append(atCap, "--weights", "auto")
	capped := SanitizeLaunchConfig(&LaunchConfig{StartupArgs: atCap})
	if capped == nil || len(capped.StartupArgs) != MaxLaunchStartupArgs-1 {
		t.Fatalf("expected pair exceeding MaxLaunchStartupArgs to be dropped intact, got len=%d args=%v", len(capped.StartupArgs), capped.StartupArgs)
	}
	if slices.Contains(capped.StartupArgs, "--weights") {
		t.Fatalf("dangling --weights leaked at cap boundary: %v", capped.StartupArgs)
	}
}

func TestUnifiedLaunchScannerGPULayersAndThreadsConsistency(t *testing.T) {
	ngl, threads := 99, 8
	dedup := SanitizeLaunchConfig(&LaunchConfig{
		GPULayers: &ngl,
		Threads:   &threads,
		StartupArgs: []string{
			"-c", "8192",
			"-ngl", "32",
			"--n-gpu-layers=10",
			"--gpu-layers", "5",
			"-t", "4",
			"--threads=2",
			"-fa", "on",
		},
	})
	if dedup == nil || dedup.GPULayers == nil || *dedup.GPULayers != 99 || dedup.Threads == nil || *dedup.Threads != 8 {
		t.Fatalf("unexpected structured GPULayers/Threads: %+v", dedup)
	}
	if !slices.Equal(dedup.StartupArgs, []string{"-fa", "on"}) {
		t.Fatalf("conflicting gpuLayer/thread flags leaked into StartupArgs: %v", dedup.StartupArgs)
	}

	preserved := SanitizeLaunchConfig(&LaunchConfig{
		StartupArgs: []string{"-c", "8192", "-ngl", "99", "-t", "8", "-fa", "on"},
	})
	if preserved == nil || !slices.Equal(preserved.StartupArgs, []string{"-ngl", "99", "-t", "8", "-fa", "on"}) {
		t.Fatalf("expected -ngl/-t preserved when structured fields are nil, got %+v", preserved)
	}

	built := BuildLaunchConfigFromRunEngineWithTuning(
		"llama-cpp",
		nil,
		[]string{"-c", "0", "--ctx-size", "16384", "--max-context", "32768", "-ngl", "32", "--n-gpu-layers=-1", "-t", "bad", "--threads=6", "-fa", "on"},
		"",
		nil,
		nil,
	)
	if built == nil {
		t.Fatal("expected non-nil built launch config")
	}
	if built.ContextSize == nil || *built.ContextSize != 16384 {
		t.Fatalf("ContextSize = %v, want 16384", built.ContextSize)
	}
	if built.GPULayers == nil || *built.GPULayers != -1 {
		t.Fatalf("GPULayers = %v, want -1", built.GPULayers)
	}
	if built.Threads == nil || *built.Threads != 6 {
		t.Fatalf("Threads = %v, want 6", built.Threads)
	}
	if !slices.Equal(built.StartupArgs, []string{"-fa", "on"}) {
		t.Fatalf("StartupArgs = %v, want [-fa on]", built.StartupArgs)
	}
}
