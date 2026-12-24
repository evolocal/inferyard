package community

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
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

	lc := BuildLaunchConfigFromRunEngine("strata", nil, []string{"/opt/strata/serve/server.py", "--engine", "strata", "--config", tunedCfg}, tunedCfg, nil)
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

	// Compat with base_tps / tuned_tps keys in inferyard_tuning.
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
	lcCompat := BuildLaunchConfigFromRunEngine("strata", nil, []string{"/opt/strata/serve/server.py", "--engine", "strata", "--config", compatCfg}, compatCfg, nil)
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

	// ProjectStoreRun preserves all 5 new fields from ConfigSnapshotJSON.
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

	got := sanitizeLaunchTuning(&LaunchTuning{
		Source:               "vllm_auto",
		BaseTPS:              &zero,
		TunedTPS:             &over,
		GainPct:              &nanVal,
		ChangedArgs:          manyArgs,
		ChangedEnv:           manyEnv,
		ChangedRequestParams: manyReq,
	})
	if got == nil || got.BaseTPS != nil || got.TunedTPS != nil || got.GainPct != nil {
		t.Fatalf("expected invalid numeric bounds to be stripped, got %+v", got)
	}
	if len(got.ChangedArgs) != 16 || len(got.ChangedEnv) != 8 || len(got.ChangedRequestParams) != 8 {
		t.Fatalf("unexpected caps: args=%d env=%d req=%d", len(got.ChangedArgs), len(got.ChangedEnv), len(got.ChangedRequestParams))
	}
	if gotNeg := sanitizeLaunchTuning(&LaunchTuning{Source: "vllm_auto", BaseTPS: &neg}); gotNeg.BaseTPS != nil {
		t.Fatalf("negative BaseTPS must be stripped: %+v", gotNeg)
	}

	// Legacy tuning without the 5 new fields omits them cleanly in JSON.
	gain := 12.5
	legacy := sanitizeLaunchTuning(&LaunchTuning{Source: "manual", AnswerClass: "exact", GainPct: &gain})
	raw, err := json.Marshal(legacy)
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
