package community

import (
	"os"
	"path/filepath"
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

	strataGot := SanitizeLaunchCommand([]string{
		"/Users/alice/.inferyard/engine/strata/.venv/bin/python",
		"/Users/alice/.inferyard/engine/strata/terminal/0.2.30/serve/server.py",
		"--engine", "strata",
		"--config", "/Users/alice/work/strata-tuned.json",
		"--host", "127.0.0.1",
		"--port", "48857",
	})
	strataWant := []string{"python", "serve/server.py", "--engine", "strata", "--config", "<config>"}
	if !slices.Equal(strataGot, strataWant) {
		t.Fatalf("SanitizeLaunchCommand(strata) = %v, want %v", strataGot, strataWant)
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

func TestStrataDefaultAndTunedLaunchConfigProjectionAndSanitization(t *testing.T) {
	tmp := t.TempDir()

	// 1. Strata default run (no inferyard_tuning)
	defCfg := filepath.Join(tmp, "strata-default.json")
	if err := os.WriteFile(defCfg, []byte(`{
		"exe": "component:strata-q4-lite",
		"args": ["--pack", "/Users/alice/pack", "--native", "/Users/alice/trunk40.gguf", "--ple-gguf", "/Users/alice/ple.gguf", "--max-context", "16384", "--prefill", "4096", "--spec", "2"]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	lcDef := BuildLaunchConfigFromRunEngine("strata", nil, []string{"/opt/strata/serve/server.py", "--engine", "strata", "--config", defCfg, "--parallel", "2"}, defCfg, nil)
	if lcDef == nil {
		t.Fatal("expected non-nil default strata launch config")
	}
	wantCmd := []string{"python", "serve/server.py", "--engine", "strata", "--config", "<config>", "--parallel", "2"}
	if !slices.Equal(lcDef.Command, wantCmd) {
		t.Fatalf("Command = %v, want %v", lcDef.Command, wantCmd)
	}
	if !slices.Equal(lcDef.StartupArgs, []string{"--prefill", "4096", "--spec", "2"}) {
		t.Fatalf("StartupArgs = %v, want [--prefill 4096 --spec 2]", lcDef.StartupArgs)
	}
	if lcDef.ContextSize == nil || *lcDef.ContextSize != 16384 || lcDef.Tuning != nil {
		t.Fatalf("unexpected ctx/tuning: ctx=%v tuning=%+v", lcDef.ContextSize, lcDef.Tuning)
	}

	// 2. Strata auto-tuned run (placement + env + per_request + secret filtering + local path redaction)
	tunedCfg := filepath.Join(tmp, "strata-tuned.json")
	if err := os.WriteFile(tunedCfg, []byte(`{
		"exe": "component:strata-q4-lite",
		"args": [
			"--pack", "/Users/alice/pack",
			"--native", "/Users/alice/trunk40.gguf",
			"--native-dense-gguf", "/Users/alice/trunk40.gguf",
			"--ple-gguf", "/Users/alice/ple.gguf",
			"--expert-profile", "/Users/alice/prof.bin",
			"--mtp", "/Users/alice/mtp.gguf",
			"--max-context", "32768",
			"--prefill", "8192",
			"--kv", "q8_0",
			"--kv-grow"
		],
		"env": {
			"STRATA_CUDA_GRAPHS": "1",
			"OPENAI_API_KEY": "sk-secret",
			"LOCAL_DIR": "/Users/alice/private"
		},
		"sampling": {
			"strata_tune": {
				"draft_len": 4,
				"fast_path": true,
				"secret_token": "leak"
			}
		},
		"inferyard_tuning": {
			"source": "strata_auto",
			"answer_class": "placement",
			"mode": "quick",
			"gain_pct": 16.5
		}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	lcTuned := BuildLaunchConfigFromRunEngine("strata", nil, []string{"/opt/strata/serve/server.py", "--engine", "strata", "--config", tunedCfg}, "", nil)
	if lcTuned == nil {
		t.Fatal("expected non-nil tuned strata launch config")
	}
	if !slices.Equal(lcTuned.StartupArgs, []string{"--prefill", "8192", "--kv", "q8_0", "--kv-grow"}) {
		t.Fatalf("StartupArgs = %v", lcTuned.StartupArgs)
	}
	if len(lcTuned.Env) != 1 || lcTuned.Env["STRATA_CUDA_GRAPHS"] != "1" {
		t.Fatalf("Env = %+v (secrets/paths must be filtered)", lcTuned.Env)
	}
	if len(lcTuned.RequestParams) != 2 || lcTuned.RequestParams["draft_len"] != int64(4) || lcTuned.RequestParams["fast_path"] != true {
		t.Fatalf("RequestParams = %+v", lcTuned.RequestParams)
	}
	if lcTuned.Tuning == nil || lcTuned.Tuning.Source != "strata_auto" || lcTuned.Tuning.AnswerClass != "placement" || lcTuned.Tuning.Mode != "quick" || lcTuned.Tuning.GainPct == nil || *lcTuned.Tuning.GainPct != 16.5 {
		t.Fatalf("Tuning = %+v", lcTuned.Tuning)
	}

	// 3. Sealed ProjectRunDir integration with polystrata_config_path.
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))
	runDir := filepath.Join(tmp, "run-strata-tuned")
	writeTestSealedRun(t, runDir, testSealedRunOpts{
		artifactID:  "Qwen4-35B-A3B",
		bundleLabel: "zh-core-v3 · 3.1.0",
		complete:    true,
		inputsDoc: map[string]any{
			"documents": map[string]any{
				"config": map[string]any{
					"payload": map[string]any{
						"engine": map[string]any{
							"family":                 "strata",
							"backend":                "cuda",
							"polystrata_config_path": tunedCfg,
							"startup_args":           []string{"/opt/strata/serve/server.py", "--engine", "strata", "--config", tunedCfg},
						},
					},
				},
			},
		},
		runExtra: map[string]any{
			"profile": map[string]any{
				"engine":  map[string]any{"family": "strata", "backend": "cuda"},
				"machine": map[string]any{"gpu": "RTX 4090", "memory_total_bytes": int64(64) << 30},
			},
		},
	})
	sub, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectRunDir(strata tuned): %v", err)
	}
	if sub.LaunchConfig == nil || sub.LaunchConfig.Tuning == nil || sub.LaunchConfig.Tuning.Source != "strata_auto" || sub.LaunchConfig.Env["STRATA_CUDA_GRAPHS"] != "1" {
		t.Fatalf("unexpected projected strata launch_config: %+v", sub.LaunchConfig)
	}
}

func TestLaunchDeepLinkRoundTripAndValidation(t *testing.T) {
	ngl := 99
	threads := 8
	raw := BuildLaunchDeepLink(DeepLinkLaunchTarget{
		ArtifactID:    "qwen3-8b-q4-k-m",
		Title:         "Qwen3 8B",
		Engine:        "strata",
		ContextSize:   8192,
		GPULayers:     &ngl,
		Threads:       &threads,
		ExtraArgs:     []string{"--kv-grow", "--prefill", "8192"},
		Formal:        true,
		Env:           map[string]string{"STRATA_CUDA_GRAPHS": "1"},
		RequestParams: map[string]any{"draft_len": int64(4), "fast_path": true, "mode": "balanced"},
		Tuning:        &LaunchTuning{Source: "strata_auto", AnswerClass: "exact", Mode: "quick"},
	})
	parsed, err := ParseLaunchDeepLink(raw)
	if err != nil {
		t.Fatalf("ParseLaunchDeepLink(%q) error = %v", raw, err)
	}
	if parsed.ArtifactID != "qwen3-8b-q4-k-m" || parsed.Engine != "strata" || parsed.ContextSize != 8192 || !parsed.Formal {
		t.Fatalf("unexpected parsed target: %+v", parsed)
	}
	if parsed.GPULayers == nil || *parsed.GPULayers != 99 || parsed.Threads == nil || *parsed.Threads != 8 {
		t.Fatalf("unexpected numeric fields: %+v", parsed)
	}
	if !slices.Equal(parsed.ExtraArgs, []string{"--kv-grow", "--prefill", "8192"}) {
		t.Fatalf("unexpected extra args: %v", parsed.ExtraArgs)
	}
	if parsed.Env["STRATA_CUDA_GRAPHS"] != "1" {
		t.Fatalf("unexpected env: %+v", parsed.Env)
	}
	if parsed.RequestParams["draft_len"] != int64(4) || parsed.RequestParams["fast_path"] != true || parsed.RequestParams["mode"] != "balanced" {
		t.Fatalf("unexpected req params: %+v", parsed.RequestParams)
	}
	if parsed.Tuning == nil || parsed.Tuning.Source != "strata_auto" || parsed.Tuning.AnswerClass != "exact" || parsed.Tuning.Mode != "quick" {
		t.Fatalf("unexpected tuning: %+v", parsed.Tuning)
	}

	for _, badURL := range []string{
		"https://evil.example/launch?artifact_id=a",
		"inferyard://launch?artifact_id=a&arg=--api-key&arg=sk-123",
		"inferyard://launch?artifact_id=a&env=OPENAI_API_KEY=sk-123",
		"inferyard://launch?artifact_id=a&env=STRATA_DIR=/Users/alice/secret",
		"inferyard://launch?artifact_id=a&req_param=BAD-KEY=1",
		"inferyard://launch?artifact_id=a&tune_source=bogus",
		"inferyard://launch?artifact_id=a&tune_source=strata_auto&tune_class=bogus",
	} {
		if _, err := ParseLaunchDeepLink(badURL); err == nil {
			t.Errorf("expected error for %q", badURL)
		}
	}
}

func TestSplashLaunchConfigRetainsWeightsModeAndDropsLocalPaths(t *testing.T) {
	ctx := int64(16384)

	// 1. BuildLaunchConfigFromStartupArgs retains --weights auto / original and drops local path flags.
	cfgAuto := BuildLaunchConfigFromStartupArgs("splash", nil, []string{
		"serve", "--model", "local/qwen", "--model-dir", "/Users/alice/models/qwen.gguf",
		"--max-context", "16384",
		"--kv-format", "bf16",
		"--weights", "auto",
		"--cache-dir", "/Users/alice/.cache/splash",
		"--chat-template-file", "/Users/alice/templates/chat.jinja",
		"--disable-ane",
	}, &ctx)
	if cfgAuto == nil {
		t.Fatal("expected non-nil splash launch config")
	}
	wantAuto := []string{"--kv-format", "bf16", "--weights", "auto", "--disable-ane"}
	if !slices.Equal(cfgAuto.StartupArgs, wantAuto) {
		t.Fatalf("StartupArgs(auto) = %v, want %v", cfgAuto.StartupArgs, wantAuto)
	}

	// 2. SanitizeLaunchConfig retains --weights original and strips --weights /local/path.safetensors.
	sanOrig := SanitizeLaunchConfig(&LaunchConfig{
		StartupArgs: []string{"--weights", "original", "--kv-format", "q8_0"},
	})
	if sanOrig == nil || !slices.Equal(sanOrig.StartupArgs, []string{"--weights", "original", "--kv-format", "q8_0"}) {
		t.Fatalf("SanitizeLaunchConfig(--weights original) = %+v", sanOrig)
	}
	sanPath := SanitizeLaunchConfig(&LaunchConfig{
		StartupArgs: []string{"--weights", "/Users/alice/weights.safetensors", "--weights=/tmp/other.gguf", "--kv-format", "bf16"},
	})
	if sanPath == nil || !slices.Equal(sanPath.StartupArgs, []string{"--kv-format", "bf16"}) {
		t.Fatalf("SanitizeLaunchConfig(--weights <path>) = %+v, want [--kv-format bf16]", sanPath)
	}
}
