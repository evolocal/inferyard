package community

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/store"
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

func TestSplashAutoTuneLaunchConfigProjectionAndDeepLink(t *testing.T) {
	ctx := int64(16384)
	splashArgs := []string{
		"serve", "--model", "local/qwen", "--model-dir", "/Users/alice/models/qwen.gguf",
		"--max-context", "16384", "--kv-format", "bf16", "--disable-ane",
	}
	splashTuning := map[string]any{
		"source":       "splash_auto",
		"answer_class": "placement",
		"mode":         "quick",
		"gain_pct":     18.4,
	}

	// 1. Direct BuildLaunchConfigFromRunEngineWithTuning + SanitizeLaunchConfig validation.
	lc := BuildLaunchConfigFromRunEngineWithTuning("splash", nil, splashArgs, "", &ctx, splashTuning)
	if lc == nil || lc.Tuning == nil {
		t.Fatalf("expected non-nil Splash LaunchConfig with Tuning, got %+v", lc)
	}
	if !slices.Equal(lc.StartupArgs, []string{"--kv-format", "bf16", "--disable-ane"}) {
		t.Fatalf("StartupArgs = %v", lc.StartupArgs)
	}
	if lc.Tuning.Source != "splash_auto" || lc.Tuning.AnswerClass != "placement" || lc.Tuning.Mode != "quick" || lc.Tuning.GainPct == nil || *lc.Tuning.GainPct != 18.4 {
		t.Fatalf("unexpected Splash Tuning: %+v", lc.Tuning)
	}
	if reSan := SanitizeLaunchConfig(lc); reSan == nil || reSan.Tuning == nil || reSan.Tuning.Source != "splash_auto" || *reSan.Tuning.GainPct != 18.4 {
		t.Fatalf("SanitizeLaunchConfig dropped Splash tuning: %+v", reSan)
	}

	// Invalid source or out-of-range gain_pct is sanitized cleanly.
	lcBadSrc := BuildLaunchConfigFromRunEngineWithTuning("splash", nil, splashArgs, "", &ctx, map[string]any{"source": "bogus", "gain_pct": 12.0})
	if lcBadSrc == nil || lcBadSrc.Tuning != nil {
		t.Fatalf("expected invalid source tuning to be dropped, got %+v", lcBadSrc)
	}
	lcBadGain := BuildLaunchConfigFromRunEngineWithTuning("splash", nil, splashArgs, "", &ctx, map[string]any{"source": "splash_auto", "gain_pct": 99999.0})
	if lcBadGain == nil || lcBadGain.Tuning == nil || lcBadGain.Tuning.Source != "splash_auto" || lcBadGain.Tuning.GainPct != nil {
		t.Fatalf("expected out-of-range gain_pct to be stripped while keeping valid source, got %+v", lcBadGain)
	}

	// 2. Sealed ProjectRunDir projection for a Splash run with engine.tuning.
	tmp := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))
	runDir := filepath.Join(tmp, "run-splash-tuned")
	writeTestSealedRun(t, runDir, testSealedRunOpts{
		artifactID:  "Qwen3-8B-Q4_K_M.gguf",
		bundleLabel: "zh-core-v3 · 3.1.0",
		complete:    true,
		inputsDoc: map[string]any{
			"documents": map[string]any{
				"config": map[string]any{
					"payload": map[string]any{
						"conditions": map[string]any{"context_size": int64(16384)},
						"engine": map[string]any{
							"family":       "splash",
							"backend":      "metal",
							"startup_args": splashArgs,
							"tuning":       splashTuning,
						},
					},
				},
			},
		},
		runExtra: map[string]any{
			"profile": map[string]any{
				"engine":  map[string]any{"family": "splash", "backend": "metal"},
				"machine": map[string]any{"gpu": "Apple M4 Max", "memory_total_bytes": int64(64) << 30},
			},
		},
	})
	sub, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectRunDir(splash tuned): %v", err)
	}
	if sub.LaunchConfig == nil || sub.LaunchConfig.Tuning == nil ||
		sub.LaunchConfig.Tuning.Source != "splash_auto" ||
		sub.LaunchConfig.Tuning.AnswerClass != "placement" ||
		sub.LaunchConfig.Tuning.Mode != "quick" ||
		sub.LaunchConfig.Tuning.GainPct == nil || *sub.LaunchConfig.Tuning.GainPct != 18.4 {
		t.Fatalf("unexpected projected splash launch_config: %+v", sub.LaunchConfig)
	}
	if !slices.Equal(sub.LaunchConfig.StartupArgs, []string{"--kv-format", "bf16", "--disable-ane"}) {
		t.Fatalf("projected splash StartupArgs = %v", sub.LaunchConfig.StartupArgs)
	}

	// 3. Sealed ProjectStoreRun projection from WorkspaceDB with Splash engine.tuning.
	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()
	cfgJSON := `{
		"model": {"display_name": "Qwen3-8B-Q4_K_M", "artifact_id": "Qwen3-8B-Q4_K_M.gguf"},
		"engine": {
			"adapter": "local_openai_v1", "family": "splash", "backend": "metal",
			"startup_args": ["serve", "--model", "local/qwen", "--model-dir", "/Users/alice/qwen.gguf", "--max-context", "16384", "--kv-format", "bf16", "--disable-ane"],
			"tuning": {"source": "splash_auto", "answer_class": "placement", "mode": "quick", "gain_pct": 18.4}
		},
		"conditions": {"context_size": 16384},
		"generation": {"reasoning_mode": "off"}
	}`
	if err := wdb.BeginRun(context.Background(), store.RunRecord{
		RunID: "db-splash-tuned", RunPath: "db://runs/db-splash-tuned",
		BundleID: "zh-smoke-v3", BundleVersion: "3.0.0", ModelName: "Qwen3-8B-Q4_K_M",
		EngineFamily: "splash", Backend: "metal", ContextSize: 16384, TotalCases: 1,
		ConfigSnapshotJSON: cfgJSON, EnvSnapshotJSON: `{"gpu_model": "Apple M4 Max", "memory_total_bytes": 68719476736}`,
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	decodeTPS, latP50 := 82.0, 14.5
	if _, err := wdb.SealRun(context.Background(), store.RunSealParams{
		RunID: "db-splash-tuned", Status: "complete", Completeness: "complete", StopReason: "plan_finished",
		ScorerVersion: "phase2.v3", BundleVersion: "3.0.0", PassedCases: 1, ValidCases: 1, TotalCases: 1,
		DecodeTPS: &decodeTPS, LatencyP50MS: &latP50, CategoryScoresJSON: `{"math":{"passed":1,"total":1,"pass_rate":1}}`,
		ConfigSnapshotJSON: cfgJSON, EnvSnapshotJSON: `{"gpu_model": "Apple M4 Max", "memory_total_bytes": 68719476736}`,
	}); err != nil {
		t.Fatalf("SealRun: %v", err)
	}
	dbSub, err := ProjectStoreRun(context.Background(), wdb, "db-splash-tuned", ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun(splash tuned): %v", err)
	}
	if dbSub.LaunchConfig == nil || dbSub.LaunchConfig.Tuning == nil ||
		dbSub.LaunchConfig.Tuning.Source != "splash_auto" || dbSub.LaunchConfig.Tuning.AnswerClass != "placement" ||
		dbSub.LaunchConfig.Tuning.Mode != "quick" || dbSub.LaunchConfig.Tuning.GainPct == nil || *dbSub.LaunchConfig.Tuning.GainPct != 18.4 {
		t.Fatalf("unexpected store-projected splash launch_config: %+v", dbSub.LaunchConfig)
	}

	// 4. Deep link round-trip with splash_auto.
	rawURL := BuildLaunchDeepLink(DeepLinkLaunchTarget{
		ArtifactID: "qwen3-8b-q4-k-m", Engine: "splash", ContextSize: 16384,
		ExtraArgs: []string{"--kv-format", "bf16", "--disable-ane"},
		Tuning:    &LaunchTuning{Source: "splash_auto", AnswerClass: "placement", Mode: "quick"},
	})
	parsed, err := ParseLaunchDeepLink(rawURL)
	if err != nil || parsed.Tuning == nil || parsed.Tuning.Source != "splash_auto" || parsed.Tuning.AnswerClass != "placement" || parsed.Tuning.Mode != "quick" {
		t.Fatalf("ParseLaunchDeepLink(splash_auto) = %+v err=%v", parsed, err)
	}
}

func TestMultiEngineAutoTuneLaunchConfigProjectionAndDeepLink(t *testing.T) {
	ctx := int64(16384)
	tmp := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))

	wantNGL := 99
	wantThreads := 8
	for _, tc := range []struct {
		name            string
		engine          string
		backend         string
		gpu             string
		artifactID      string
		startupArgs     []string
		wantStartupArgs []string
		wantGPULayers   *int
		wantThreads     *int
		source          string
		answerClass     string
		mode            string
		gainPct         float64
	}{
		{
			name:            "llama_cpp_auto",
			engine:          "llama-cpp",
			backend:         "metal",
			gpu:             "Apple M4 Max",
			artifactID:      "Qwen3-8B-Q4_K_M.gguf",
			startupArgs:     []string{"-m", "/Users/alice/models/qwen.gguf", "-c", "16384", "-ngl", "99", "-t", "8", "-fa", "on", "--host", "127.0.0.1", "--port", "48857"},
			wantStartupArgs: []string{"-fa", "on"},
			wantGPULayers:   &wantNGL,
			wantThreads:     &wantThreads,
			source:          "llama_cpp_auto",
			answerClass:     "exact",
			mode:            "thorough",
			gainPct:         11.5,
		},
		{
			name:            "mlx_lm_auto",
			engine:          "mlx-lm",
			backend:         "metal",
			gpu:             "Apple M4 Max",
			artifactID:      "Qwen3-8B-4bit",
			startupArgs:     []string{"/Users/alice/.inferyard/mlx_server.py", "--model", "/Users/alice/models/qwen3-8b-4bit", "--max-model-len", "16384", "--prefill-step-size", "1024", "--kv-bits", "8", "--host", "127.0.0.1", "--port", "48857"},
			wantStartupArgs: []string{"--prefill-step-size", "1024", "--kv-bits", "8"},
			source:          "mlx_lm_auto",
			answerClass:     "quality",
			mode:            "quick",
			gainPct:         14.2,
		},
		{
			name:            "vllm_auto",
			engine:          "vllm",
			backend:         "cuda",
			gpu:             "RTX 4090",
			artifactID:      "Qwen3-8B-FP8",
			startupArgs:     []string{"-m", "vllm.entrypoints.openai.api_server", "--model", "/Users/alice/models/qwen3-8b", "--max-model-len", "16384", "--gpu-memory-utilization", "0.85", "--kv-cache-dtype", "fp8", "--host", "127.0.0.1", "--port", "48857"},
			wantStartupArgs: []string{"--gpu-memory-utilization", "0.85", "--kv-cache-dtype", "fp8"},
			source:          "vllm_auto",
			answerClass:     "quality",
			mode:            "thorough",
			gainPct:         22.8,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tuningMap := map[string]any{
				"source":       tc.source,
				"answer_class": tc.answerClass,
				"mode":         tc.mode,
				"gain_pct":     tc.gainPct,
			}

			// 1. Direct BuildLaunchConfigFromRunEngineWithTuning + SanitizeLaunchConfig.
			lc := BuildLaunchConfigFromRunEngineWithTuning(tc.engine, nil, tc.startupArgs, "", &ctx, tuningMap)
			if lc == nil || lc.Tuning == nil {
				t.Fatalf("expected non-nil LaunchConfig with Tuning, got %+v", lc)
			}
			if !slices.Equal(lc.StartupArgs, tc.wantStartupArgs) {
				t.Fatalf("StartupArgs = %v, want %v", lc.StartupArgs, tc.wantStartupArgs)
			}
			if tc.wantGPULayers != nil && (lc.GPULayers == nil || *lc.GPULayers != *tc.wantGPULayers) {
				t.Fatalf("GPULayers = %v, want %d", lc.GPULayers, *tc.wantGPULayers)
			}
			if tc.wantThreads != nil && (lc.Threads == nil || *lc.Threads != *tc.wantThreads) {
				t.Fatalf("Threads = %v, want %d", lc.Threads, *tc.wantThreads)
			}
			if lc.Tuning.Source != tc.source || lc.Tuning.AnswerClass != tc.answerClass || lc.Tuning.Mode != tc.mode || lc.Tuning.GainPct == nil || *lc.Tuning.GainPct != tc.gainPct {
				t.Fatalf("unexpected Tuning: %+v", lc.Tuning)
			}
			reSan := SanitizeLaunchConfig(lc)
			if reSan == nil || reSan.Tuning == nil || reSan.Tuning.Source != tc.source || reSan.Tuning.AnswerClass != tc.answerClass || reSan.Tuning.Mode != tc.mode || reSan.Tuning.GainPct == nil || *reSan.Tuning.GainPct != tc.gainPct {
				t.Fatalf("SanitizeLaunchConfig altered tuning: %+v", reSan)
			}
			if !slices.Equal(reSan.StartupArgs, tc.wantStartupArgs) {
				t.Fatalf("SanitizeLaunchConfig StartupArgs = %v, want %v", reSan.StartupArgs, tc.wantStartupArgs)
			}

			// 2. Sealed ProjectRunDir projection.
			runDir := filepath.Join(tmp, "run-"+tc.name)
			writeTestSealedRun(t, runDir, testSealedRunOpts{
				artifactID:  tc.artifactID,
				bundleLabel: "zh-core-v3 · 3.1.0",
				complete:    true,
				inputsDoc: map[string]any{
					"documents": map[string]any{
						"config": map[string]any{
							"payload": map[string]any{
								"conditions": map[string]any{"context_size": ctx},
								"engine": map[string]any{
									"family":       tc.engine,
									"backend":      tc.backend,
									"startup_args": tc.startupArgs,
									"tuning":       tuningMap,
								},
							},
						},
					},
				},
				runExtra: map[string]any{
					"profile": map[string]any{
						"engine":  map[string]any{"family": tc.engine, "backend": tc.backend},
						"machine": map[string]any{"gpu": tc.gpu, "memory_total_bytes": int64(64) << 30},
					},
				},
			})
			sub, err := ProjectRunDir(runDir, ProjectOptions{Visibility: "public"})
			if err != nil {
				t.Fatalf("ProjectRunDir(%s): %v", tc.name, err)
			}
			if sub.LaunchConfig == nil || sub.LaunchConfig.Tuning == nil ||
				sub.LaunchConfig.Tuning.Source != tc.source ||
				sub.LaunchConfig.Tuning.AnswerClass != tc.answerClass ||
				sub.LaunchConfig.Tuning.Mode != tc.mode ||
				sub.LaunchConfig.Tuning.GainPct == nil || *sub.LaunchConfig.Tuning.GainPct != tc.gainPct {
				t.Fatalf("unexpected projected launch_config: %+v", sub.LaunchConfig)
			}
			if !slices.Equal(sub.LaunchConfig.StartupArgs, tc.wantStartupArgs) {
				t.Fatalf("projected StartupArgs = %v, want %v", sub.LaunchConfig.StartupArgs, tc.wantStartupArgs)
			}
			if tc.wantGPULayers != nil && (sub.LaunchConfig.GPULayers == nil || *sub.LaunchConfig.GPULayers != *tc.wantGPULayers) {
				t.Fatalf("projected GPULayers = %v, want %d", sub.LaunchConfig.GPULayers, *tc.wantGPULayers)
			}
			if tc.wantThreads != nil && (sub.LaunchConfig.Threads == nil || *sub.LaunchConfig.Threads != *tc.wantThreads) {
				t.Fatalf("projected Threads = %v, want %d", sub.LaunchConfig.Threads, *tc.wantThreads)
			}

			// 3. Deep link round-trip.
			rawURL := BuildLaunchDeepLink(DeepLinkLaunchTarget{
				ArtifactID:  tc.artifactID,
				Engine:      tc.engine,
				ContextSize: ctx,
				GPULayers:   tc.wantGPULayers,
				Threads:     tc.wantThreads,
				ExtraArgs:   tc.wantStartupArgs,
				Tuning:      &LaunchTuning{Source: tc.source, AnswerClass: tc.answerClass, Mode: tc.mode},
			})
			parsed, err := ParseLaunchDeepLink(rawURL)
			if err != nil {
				t.Fatalf("ParseLaunchDeepLink(%q): %v", rawURL, err)
			}
			if parsed.Engine != tc.engine || parsed.ContextSize != ctx || !slices.Equal(parsed.ExtraArgs, tc.wantStartupArgs) {
				t.Fatalf("unexpected deep link target: %+v", parsed)
			}
			if tc.wantGPULayers != nil && (parsed.GPULayers == nil || *parsed.GPULayers != *tc.wantGPULayers) {
				t.Fatalf("deep link GPULayers = %v, want %d", parsed.GPULayers, *tc.wantGPULayers)
			}
			if tc.wantThreads != nil && (parsed.Threads == nil || *parsed.Threads != *tc.wantThreads) {
				t.Fatalf("deep link Threads = %v, want %d", parsed.Threads, *tc.wantThreads)
			}
			if parsed.Tuning == nil || parsed.Tuning.Source != tc.source || parsed.Tuning.AnswerClass != tc.answerClass || parsed.Tuning.Mode != tc.mode {
				t.Fatalf("unexpected deep link tuning: %+v", parsed.Tuning)
			}
		})
	}
}
