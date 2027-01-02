package community

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/store"
)

func TestStrataTuningExtendedFieldsProjectionAndCompat(t *testing.T) {
	tmp := t.TempDir()
	tunedCfg := filepath.Join(tmp, "strata-tuned.json")
	if err := os.WriteFile(tunedCfg, []byte(`{
		"exe": "component:strata-q4-lite",
		"args": ["--pack", "/Users/alice/pack", "--max-context", "32768", "--prefill", "8192", "--kv", "q8_0", "--kv-grow"],
		"env": {"STRATA_CUDA_GRAPHS": "1"},
		"sampling": {"strata_tune": {"draft_len": 4, "fast_path": true}},
		"inferyard_tuning": {
			"source": "strata_auto",
			"answer_class": "placement",
			"mode": "thorough",
			"gain_pct": 21.5,
			"base_decode_tok_s": 60.0,
			"chosen_decode_tok_s": 72.9,
			"args": {"--kv-grow": true, "--prefill": 8192, "--kv": "q8_0"},
			"env": {"STRATA_CUDA_GRAPHS": "1"},
			"per_request": {"draft_len": 4, "fast_path": true}
		}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}

	lc := BuildLaunchConfigFromRunEngineWithTuning("strata", nil, []string{"/opt/strata/serve/server.py", "--engine", "strata", "--config", tunedCfg}, tunedCfg, nil, nil)
	if lc == nil || lc.Tuning == nil {
		t.Fatalf("expected LaunchConfig with Tuning, got %+v", lc)
	}
	if lc.Tuning.BaseTPS == nil || *lc.Tuning.BaseTPS != 60.0 || lc.Tuning.TunedTPS == nil || *lc.Tuning.TunedTPS != 72.9 {
		t.Fatalf("unexpected BaseTPS/TunedTPS: %+v", lc.Tuning)
	}
	if !slices.Equal(lc.Tuning.ChangedArgs, []string{"--kv", "--kv-grow", "--prefill"}) {
		t.Fatalf("ChangedArgs = %v", lc.Tuning.ChangedArgs)
	}
	if !slices.Equal(lc.Tuning.ChangedEnv, []string{"STRATA_CUDA_GRAPHS"}) {
		t.Fatalf("ChangedEnv = %v", lc.Tuning.ChangedEnv)
	}
	if !slices.Equal(lc.Tuning.ChangedRequestParams, []string{"draft_len", "fast_path"}) {
		t.Fatalf("ChangedRequestParams = %v", lc.Tuning.ChangedRequestParams)
	}

	compatCfg := filepath.Join(tmp, "strata-compat.json")
	if err := os.WriteFile(compatCfg, []byte(`{
		"exe": "component:strata-q4-lite",
		"args": ["--pack", "/Users/alice/pack", "--max-context", "16384", "--prefill", "8192"],
		"inferyard_tuning": {
			"source": "strata_auto",
			"base_tps": 45.25,
			"tuned_tps": 55.5,
			"args": {"--prefill": 8192}
		}
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	lcCompat := BuildLaunchConfigFromRunEngineWithTuning("strata", nil, []string{"/opt/strata/serve/server.py", "--engine", "strata", "--config", compatCfg}, compatCfg, nil, nil)
	if lcCompat == nil || lcCompat.Tuning == nil || lcCompat.Tuning.BaseTPS == nil || *lcCompat.Tuning.BaseTPS != 45.25 || lcCompat.Tuning.TunedTPS == nil || *lcCompat.Tuning.TunedTPS != 55.5 {
		t.Fatalf("compat base_tps/tuned_tps failed: %+v", lcCompat)
	}
}

func TestCLIEngineExtendedTuningProjectionRunDirAndStore(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", filepath.Join(tmp, "empty-cache"))
	ctx := int64(16384)
	tuningMap := map[string]any{
		"source":                 "llama_cpp_auto",
		"answer_class":           "exact",
		"mode":                   "thorough",
		"gain_pct":               15.0,
		"base_tps":               80.0,
		"tuned_tps":              92.0,
		"changed_args":           []any{"-fa", "--cache-type-k", "--api-key", "--port", "-fa"},
		"changed_env":            []any{"GGML_METAL_FUSION", "OPENAI_API_KEY"},
		"changed_request_params": []any{"draft_len", "secret_token"},
	}

	lc := BuildLaunchConfigFromRunEngineWithTuning("llama-cpp", nil, []string{"-m", "/tmp/m.gguf", "-c", "16384", "-fa", "on", "--cache-type-k", "q8_0"}, "", &ctx, tuningMap)
	if lc == nil || lc.Tuning == nil {
		t.Fatalf("expected LaunchConfig with Tuning, got %+v", lc)
	}
	if lc.Tuning.BaseTPS == nil || *lc.Tuning.BaseTPS != 80.0 || lc.Tuning.TunedTPS == nil || *lc.Tuning.TunedTPS != 92.0 {
		t.Fatalf("unexpected TPS: %+v", lc.Tuning)
	}
	if !slices.Equal(lc.Tuning.ChangedArgs, []string{"-fa", "--cache-type-k"}) {
		t.Fatalf("ChangedArgs = %v", lc.Tuning.ChangedArgs)
	}
	if !slices.Equal(lc.Tuning.ChangedEnv, []string{"GGML_METAL_FUSION"}) {
		t.Fatalf("ChangedEnv = %v", lc.Tuning.ChangedEnv)
	}
	if !slices.Equal(lc.Tuning.ChangedRequestParams, []string{"draft_len"}) {
		t.Fatalf("ChangedRequestParams = %v", lc.Tuning.ChangedRequestParams)
	}

	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()
	cfgJSON := `{
		"model": {"display_name": "Qwen3-8B-Q4_K_M", "artifact_id": "Qwen3-8B-Q4_K_M.gguf"},
		"engine": {
			"adapter": "local_openai_v1", "family": "llama-cpp", "backend": "metal",
			"startup_args": ["-m", "/tmp/q.gguf", "-c", "16384", "-fa", "on", "--cache-type-k", "q8_0"],
			"tuning": {
				"source": "llama_cpp_auto", "answer_class": "exact", "mode": "thorough",
				"gain_pct": 15.0, "base_tps": 80.0, "tuned_tps": 92.0,
				"changed_args": ["-fa", "--cache-type-k"],
				"changed_env": ["GGML_METAL_FUSION"],
				"changed_request_params": ["draft_len"]
			}
		},
		"conditions": {"context_size": 16384},
		"generation": {"reasoning_mode": "off"}
	}`
	if err := wdb.BeginRun(context.Background(), store.RunRecord{
		RunID: "db-llama-ext", RunPath: "db://runs/db-llama-ext",
		BundleID: "zh-smoke-v3", BundleVersion: "3.0.0", ModelName: "Qwen3-8B-Q4_K_M",
		EngineFamily: "llama-cpp", Backend: "metal", ContextSize: 16384, TotalCases: 1,
		ConfigSnapshotJSON: cfgJSON, EnvSnapshotJSON: `{"gpu_model": "Apple M4 Max", "memory_total_bytes": 68719476736}`,
	}); err != nil {
		t.Fatalf("BeginRun: %v", err)
	}
	decodeTPS, latP50 := 92.0, 12.0
	if _, err := wdb.SealRun(context.Background(), store.RunSealParams{
		RunID: "db-llama-ext", Status: "complete", Completeness: "complete", StopReason: "plan_finished",
		ScorerVersion: "phase2.v3", BundleVersion: "3.0.0", PassedCases: 1, ValidCases: 1, TotalCases: 1,
		DecodeTPS: &decodeTPS, LatencyP50MS: &latP50, CategoryScoresJSON: `{"math":{"passed":1,"total":1,"pass_rate":1}}`,
		ConfigSnapshotJSON: cfgJSON, EnvSnapshotJSON: `{"gpu_model": "Apple M4 Max", "memory_total_bytes": 68719476736}`,
	}); err != nil {
		t.Fatalf("SealRun: %v", err)
	}
	sub, err := ProjectStoreRun(context.Background(), wdb, "db-llama-ext", ProjectOptions{Visibility: "public"})
	if err != nil {
		t.Fatalf("ProjectStoreRun: %v", err)
	}
	if sub.LaunchConfig == nil || sub.LaunchConfig.Tuning == nil ||
		sub.LaunchConfig.Tuning.BaseTPS == nil || *sub.LaunchConfig.Tuning.BaseTPS != 80.0 ||
		sub.LaunchConfig.Tuning.TunedTPS == nil || *sub.LaunchConfig.Tuning.TunedTPS != 92.0 ||
		!slices.Equal(sub.LaunchConfig.Tuning.ChangedArgs, []string{"-fa", "--cache-type-k"}) ||
		!slices.Equal(sub.LaunchConfig.Tuning.ChangedEnv, []string{"GGML_METAL_FUSION"}) ||
		!slices.Equal(sub.LaunchConfig.Tuning.ChangedRequestParams, []string{"draft_len"}) {
		t.Fatalf("unexpected store-projected tuning: %+v", sub.LaunchConfig)
	}
}

func TestSanitizeLaunchTuningSecurityCapsAndLegacyCompat(t *testing.T) {
	zero, neg, over, nanVal := 0.0, -5.0, 100001.0, math.NaN()
	manyArgs := make([]string, 0, 20)
	for i := range 20 {
		manyArgs = append(manyArgs, fmt.Sprintf("--flag-%02d", i))
	}
	manyArgs = append([]string{"--api-key", "-k", "-H", "--port", "--max-model-len", "--foo-secret", "--flag-00"}, manyArgs...)

	manyEnv := make([]string, 0, 12)
	for i := range 12 {
		manyEnv = append(manyEnv, fmt.Sprintf("SAFE_ENV_%02d", i))
	}
	manyEnv = append([]string{"OPENAI_API_KEY", "DYLD_LIBRARY_PATH", "lower_bad"}, manyEnv...)

	manyReq := make([]string, 0, 12)
	for i := range 12 {
		manyReq = append(manyReq, fmt.Sprintf("safe_req_%02d", i))
	}
	manyReq = append([]string{"auth_token", "BadUpper"}, manyReq...)

	gotCfg := SanitizeLaunchConfig(&LaunchConfig{
		Tuning: &LaunchTuning{
			Source:               "vllm_auto",
			BaseTPS:              &zero,
			TunedTPS:             &over,
			GainPct:              &nanVal,
			ChangedArgs:          manyArgs,
			ChangedEnv:           manyEnv,
			ChangedRequestParams: manyReq,
		},
	})
	if gotCfg == nil || gotCfg.Tuning == nil || gotCfg.Tuning.BaseTPS != nil || gotCfg.Tuning.TunedTPS != nil || gotCfg.Tuning.GainPct != nil {
		t.Fatalf("expected invalid numeric bounds to be stripped, got %+v", gotCfg)
	}
	got := gotCfg.Tuning
	if len(got.ChangedArgs) != 16 || len(got.ChangedEnv) != 8 || len(got.ChangedRequestParams) != 8 {
		t.Fatalf("unexpected caps: args=%d env=%d req=%d", len(got.ChangedArgs), len(got.ChangedEnv), len(got.ChangedRequestParams))
	}
	if gotNeg := SanitizeLaunchConfig(&LaunchConfig{Tuning: &LaunchTuning{Source: "vllm_auto", BaseTPS: &neg}}); gotNeg == nil || gotNeg.Tuning == nil || gotNeg.Tuning.BaseTPS != nil {
		t.Fatalf("negative BaseTPS must be stripped: %+v", gotNeg)
	}

	gain := 12.5
	legacyCfg := SanitizeLaunchConfig(&LaunchConfig{Tuning: &LaunchTuning{Source: "manual", AnswerClass: "exact", GainPct: &gain}})
	if legacyCfg == nil || legacyCfg.Tuning == nil {
		t.Fatalf("expected non-nil legacy tuning, got %+v", legacyCfg)
	}
	raw, err := json.Marshal(legacyCfg.Tuning)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"base_tps", "tuned_tps", "changed_args", "changed_env", "changed_request_params"} {
		if _, exists := m[k]; exists {
			t.Fatalf("legacy tuning JSON should omit %q, got %s", k, string(raw))
		}
	}
}

func TestLaunchConfigHostFlagRelativePathTokenizerAndCredentialParity(t *testing.T) {
	gotCmd := SanitizeLaunchCommand([]string{
		"/opt/bin/llama-server",
		"-H", "0.0.0.0",
		"-h", "127.0.0.1",
		"-H=192.168.1.2",
		"-m", "./local/model.gguf",
		"--extra", "../relative/path",
		"-fa", "on",
	})
	wantCmd := []string{"llama-server", "-m", "<model>", "--extra", "<model>", "-fa", "on"}
	if !slices.Equal(gotCmd, wantCmd) {
		t.Fatalf("SanitizeLaunchCommand() = %v, want %v", gotCmd, wantCmd)
	}

	built := BuildLaunchConfigFromStartupArgs("llama-cpp", nil, []string{
		"-H", "127.0.0.1", "-h=127.0.0.1", "./rel-arg", "../parent-arg", "-fa", "on",
	}, nil)
	if built == nil || !slices.Equal(built.StartupArgs, []string{"-fa", "on"}) {
		t.Fatalf("BuildLaunchConfigFromStartupArgs() = %+v, want [-fa on]", built)
	}

	san := SanitizeLaunchConfig(&LaunchConfig{
		StartupArgs: []string{"-H", "127.0.0.1", "-h", "127.0.0.1", "./local.bin", "../other", "--kv-grow"},
		Env: map[string]string{
			"TOKENIZERS_PARALLELISM": "false",
			"TOKENIZER_MODE":         "auto",
			"TOKENIZER_API_KEY":      "not-allowed",
			"SAFE_BASE64":            "eyJhbGciOiJIUzI1NiJ9",
			"REL_DOT":                "./local-dir",
			"REL_PARENT":             "../parent-dir",
			"LEAK_GHP":               "ghp_1234567890abcdef",
			"LEAK_GHPAT":             "github_pat_1234567890",
			"LEAK_HF":                "hf_1234567890abcdef",
			"LEAK_SBPUB":             "sb_publishable_12345678",
			"LEAK_SBSEC":             "sb_secret_12345678",
			"LEAK_TSKEY":             "tskey-auth-12345678",
			"LEAK_AWS":               "AKIAIOSFODNN7EXAMPLE",
			"LEAK_BEARER":            "Bearer supersecret123",
			"LEAK_JWT":               "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.sig12345",
		},
		RequestParams: map[string]any{
			"tokenizer_mode": "fast",
			"safe_mode":      "balanced",
			"leak_hf":        "hf_1234567890abcdef",
			"leak_sb":        "sb_secret_12345678",
			"leak_jwt":       "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.sig12345",
			"rel_path":       "./relative",
		},
	})
	if san == nil {
		t.Fatal("expected non-nil sanitized LaunchConfig")
	}
	if !slices.Equal(san.StartupArgs, []string{"--kv-grow"}) {
		t.Fatalf("StartupArgs = %v, want [--kv-grow]", san.StartupArgs)
	}
	if len(san.Env) != 3 || san.Env["TOKENIZERS_PARALLELISM"] != "false" || san.Env["TOKENIZER_MODE"] != "auto" || san.Env["SAFE_BASE64"] != "eyJhbGciOiJIUzI1NiJ9" {
		t.Fatalf("unexpected sanitized Env: %+v", san.Env)
	}
	if len(san.RequestParams) != 2 || san.RequestParams["tokenizer_mode"] != "fast" || san.RequestParams["safe_mode"] != "balanced" {
		t.Fatalf("unexpected sanitized RequestParams: %+v", san.RequestParams)
	}

	inlineCfg := BuildLaunchConfigFromStartupArgs(
		"vllm",
		[]string{"python3", "-m", "vllm.entrypoints.openai.api_server", "--model=/opt/models/demo", "--tokenizer=./local-tokenizer", "--extra=../secret-dir", "--enforce-eager"},
		[]string{"--model=/opt/models/demo", "--tokenizer=./local-tokenizer", "--extra=../secret-dir", "--enforce-eager"},
		nil,
	)
	if inlineCfg == nil {
		t.Fatal("expected non-nil inlineCfg")
	}
	if !slices.Equal(inlineCfg.StartupArgs, []string{"--enforce-eager"}) {
		t.Fatalf("inlineCfg.StartupArgs = %v, want [--enforce-eager]", inlineCfg.StartupArgs)
	}
	for _, tok := range inlineCfg.Command {
		if strings.Contains(tok, "./local-tokenizer") || strings.Contains(tok, "../secret-dir") {
			t.Fatalf("inline local path leaked into Command: %v", inlineCfg.Command)
		}
	}
	if !slices.Contains(inlineCfg.Command, "--model=<model>") || !slices.Contains(inlineCfg.Command, "--enforce-eager") {
		t.Fatalf("expected placeholder and safe flag in Command: %v", inlineCfg.Command)
	}
}

func TestSanitizeLaunchStripsDanglingLocalPathFlags(t *testing.T) {
	dropFlags := []string{
		"--serve-record", "-md", "--model-draft", "--draft-model",
		"--ple", "--ple-gguf", "--chat-template", "--chat-template-file",
	}
	for _, flag := range dropFlags {
		for _, useEq := range []bool{false, true} {
			name := fmt.Sprintf("%s_eq_%v", flag, useEq)
			t.Run(name, func(t *testing.T) {
				tag := "leak_token_99"
				pathVal := "/var/tmp/" + tag + ".gguf"
				argv := []string{"/usr/local/bin/llama-server", "--flash-attn"}
				if useEq {
					argv = append(argv, flag+"="+pathVal)
				} else {
					argv = append(argv, flag, pathVal)
				}
				argv = append(argv, "-ngl", "99")

				cmdOut := SanitizeLaunchCommand(argv)
				cfgOut := SanitizeLaunchConfig(&LaunchConfig{Command: argv, StartupArgs: argv[1:]})
				if cfgOut == nil {
					t.Fatalf("SanitizeLaunchConfig returned nil for %s", name)
				}
				for _, toks := range [][]string{cmdOut, cfgOut.Command, cfgOut.StartupArgs} {
					for _, tok := range toks {
						key, _, _ := strings.Cut(tok, "=")
						if strings.EqualFold(key, flag) || strings.Contains(tok, tag) {
							t.Fatalf("dangling flag %q or path leaked into %v", flag, toks)
						}
					}
					if !slices.Contains(toks, "--flash-attn") {
						t.Fatalf("benign --flash-attn stripped from %v", toks)
					}
				}
			})
		}
	}
}

func TestLaunchConfigCredentialTokenFlagsDeepLinkMemoryOverrideAndScalarSafety(t *testing.T) {
	if cmd := SanitizeLaunchCommand([]string{"llama-server", "--custom-secret", "abc"}); cmd != nil {
		t.Fatalf("SanitizeLaunchCommand leaked --custom-secret: %v", cmd)
	}
	if cmd := SanitizeLaunchCommand([]string{"llama-server", "--num-speculative-tokens", "4", "--max-tokens-per-request", "2048"}); cmd == nil {
		t.Fatal("SanitizeLaunchCommand rejected safe token count flags")
	}
	san := SanitizeLaunchConfig(&LaunchConfig{
		StartupArgs: []string{
			"--max-context", "8192",
			"--max-ctx=8192",
			"--secret", "topsecret",
			"--access-token=tok",
			"chat.jinja",
			"chat.jinja2",
			"tmpl.j2",
			"qwen.ninfer",
			"--num-speculative-tokens", "4",
			"--max-tokens-per-request", "2048",
		},
	})
	wantArgs := []string{"--num-speculative-tokens", "4", "--max-tokens-per-request", "2048"}
	if san == nil || !slices.Equal(san.StartupArgs, wantArgs) {
		t.Fatalf("SanitizeLaunchConfig() = %+v, want %v", san, wantArgs)
	}

	target := DeepLinkLaunchTarget{
		ArtifactID:     "qwen3-8b",
		Engine:         "llama-cpp",
		ContextSize:    16384,
		MemoryOverride: true,
		RequestParams: map[string]any{
			"code":   "007",
			"flag":   "true",
			"numstr": "42",
			"lit":    "str:hello",
			"temp":   0.25,
			"top_k":  int64(40),
			"fast":   true,
		},
	}
	raw := buildLaunchDeepLink(target)
	if !strings.Contains(raw, "memory_override=1") {
		t.Fatalf("buildLaunchDeepLink missing memory_override=1: %q", raw)
	}
	parsed, err := ParseLaunchDeepLink(raw)
	if err != nil {
		t.Fatalf("ParseLaunchDeepLink(%q): %v", raw, err)
	}
	if !parsed.MemoryOverride {
		t.Fatal("expected parsed.MemoryOverride=true")
	}
	if cfg := SanitizeLaunchConfig(&LaunchConfig{
		ContextSize:    &parsed.ContextSize,
		MemoryOverride: parsed.MemoryOverride,
		RequestParams:  parsed.RequestParams,
	}); cfg == nil || !cfg.MemoryOverride || cfg.ContextSize == nil || *cfg.ContextSize != 16384 {
		t.Fatalf("expected sanitized LaunchConfig.MemoryOverride=true and ContextSize=16384, got %+v", cfg)
	}
	if parsed.RequestParams["code"] != "007" || parsed.RequestParams["flag"] != "true" || parsed.RequestParams["numstr"] != "42" || parsed.RequestParams["lit"] != "str:hello" {
		t.Fatalf("destructive coercion occurred in RequestParams: %#v", parsed.RequestParams)
	}
	if parsed.RequestParams["temp"] != 0.25 || parsed.RequestParams["top_k"] != int64(40) || parsed.RequestParams["fast"] != true {
		t.Fatalf("numeric/bool RequestParams altered: %#v", parsed.RequestParams)
	}
	parsedTrue, err := ParseLaunchDeepLink("inferyard://launch?artifact_id=a&memory_override=true&req_param=hex=0x1p2&req_param=sep=1_000&req_param=plus=%2B1")
	if err != nil || !parsedTrue.MemoryOverride || parsedTrue.RequestParams["hex"] != "0x1p2" || parsedTrue.RequestParams["sep"] != "1_000" || parsedTrue.RequestParams["plus"] != "+1" {
		t.Fatalf("unexpected parse for memory_override=true and non-canonical strings: %+v err=%v", parsedTrue, err)
	}
}
