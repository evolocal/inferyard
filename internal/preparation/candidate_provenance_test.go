package preparation

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

func TestApplyAutoTuneProvenanceExtendedFieldsAndSanitization(t *testing.T) {
	gain, baseTPS, tunedTPS := 19.5, 84.2, 100.62
	engSec := map[string]any{"tuning": map[string]any{"prompt_cache": "disabled"}}
	applyAutoTuneProvenance(engSec, &tuning.AutoTuneOverlay{
		Source:           "llama_cpp_auto",
		AnswerClass:      "exact",
		Mode:             "thorough",
		GainPct:          &gain,
		BaseDecodeTokS:   &baseTPS,
		ChosenDecodeTokS: &tunedTPS,
		Args: map[string]any{
			"-fa":                      "on",
			"--cache-type-k":           "q8_0",
			"-ngl":                     "99",
			"--port":                   "8080",
			"-H":                       "0.0.0.0",
			"--api-key":                "sk-123",
			"--max-num-batched-tokens": 8192,
			"cache-type-k":             "q8_0",
		},
		Env: map[string]string{
			"GGML_METAL_FUSION":     "1",
			"CUDA_GRAPH_ENABLE":     "1",
			"OPENAI_API_KEY":        "sk-secret",
			"DYLD_INSERT_LIBRARIES": "/tmp/x.dylib",
			"bad_lower":             "1",
		},
		PerRequest: map[string]any{
			"draft_len":    4,
			"fast_path":    true,
			"secret_token": "leak",
			"BadUpper":     1,
		},
	})
	tune := engSec["tuning"].(map[string]any)
	if tune["prompt_cache"] != "disabled" || tune["base_tps"] != baseTPS || tune["tuned_tps"] != tunedTPS {
		t.Fatalf("unexpected tuning provenance scalar fields: %+v", tune)
	}
	gotArgs, _ := stringSliceFromAny(tune["changed_args"])
	if !slices.Equal(gotArgs, []string{"--cache-type-k", "-fa", "-ngl"}) {
		t.Fatalf("changed_args = %v, want [--cache-type-k -fa -ngl]", gotArgs)
	}
	gotEnv, _ := stringSliceFromAny(tune["changed_env"])
	if !slices.Equal(gotEnv, []string{"CUDA_GRAPH_ENABLE", "GGML_METAL_FUSION"}) {
		t.Fatalf("changed_env = %v, want [CUDA_GRAPH_ENABLE GGML_METAL_FUSION]", gotEnv)
	}
	gotReq, _ := stringSliceFromAny(tune["changed_request_params"])
	if !slices.Equal(gotReq, []string{"draft_len", "fast_path"}) {
		t.Fatalf("changed_request_params = %v, want [draft_len fast_path]", gotReq)
	}

	// Out-of-range / NaN speeds are omitted; caps (16 args, 8 env, 8 req params) are enforced.
	zero, over, nanVal := 0.0, 100001.0, math.NaN()
	manyArgs := make(map[string]any, 20)
	for i := range 20 {
		manyArgs[fmt.Sprintf("--opt-%02d", i)] = i
	}
	manyEnv := make(map[string]string, 12)
	for i := range 12 {
		manyEnv[fmt.Sprintf("ENV_OPT_%02d", i)] = "1"
	}
	manyReq := make(map[string]any, 12)
	for i := range 12 {
		manyReq[fmt.Sprintf("param_%02d", i)] = i
	}
	capped := map[string]any{}
	applyAutoTuneProvenance(capped, &tuning.AutoTuneOverlay{
		Source: "vllm_auto", BaseDecodeTokS: &zero, ChosenDecodeTokS: &over, GainPct: &nanVal,
		Args: manyArgs, Env: manyEnv, PerRequest: manyReq,
	})
	capTune := capped["tuning"].(map[string]any)
	if _, ok := capTune["base_tps"]; ok {
		t.Fatalf("zero base_tps must be omitted: %+v", capTune)
	}
	if _, ok := capTune["tuned_tps"]; ok {
		t.Fatalf("over-max tuned_tps must be omitted: %+v", capTune)
	}
	if a, _ := stringSliceFromAny(capTune["changed_args"]); len(a) != 16 {
		t.Fatalf("changed_args len = %d, want 16", len(a))
	}
	if e, _ := stringSliceFromAny(capTune["changed_env"]); len(e) != 8 {
		t.Fatalf("changed_env len = %d, want 8", len(e))
	}
	if r, _ := stringSliceFromAny(capTune["changed_request_params"]); len(r) != 8 {
		t.Fatalf("changed_request_params len = %d, want 8", len(r))
	}
}

func TestCandBuildLocalConfigExtendedTuningProvenanceRoundTrip(t *testing.T) {
	tmp := t.TempDir()
	results := filepath.Join(tmp, "results")
	gguf := candTestGGUFWithTemplate(t, filepath.Join(tmp, "qwen3.gguf"), "Qwen3-Prov", 32768)
	_, bndRaw, bndDoc, err := candResolveRegisteredBundle("zh-smoke")
	if err != nil {
		t.Fatalf("resolve zh-smoke: %v", err)
	}
	if _, err := bundles.ValidateBundleBytes(bndRaw); err != nil {
		t.Fatal(err)
	}
	bndPath := filepath.Join(tmp, "zh-smoke.json")
	if err := os.WriteFile(bndPath, bndRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	inst := map[string]any{
		"schema_version": int64(SchemaVersion), "definition": "local-engine-installation.v1", "family": "splash",
		"executable": filepath.Join(tmp, "splash"), "working_directory": tmp, "runtime_roots": []any{tmp}, "environment": map[string]any{},
	}
	outDir := filepath.Join(tmp, "splash-prov")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	gain, baseTPS, tunedTPS := 18.4, 92.5, 109.52
	cfg, _, _, err := candBuildLocalConfig(
		&candBatchContext{
			opts: CreateCandidateOptions{
				AutoTune: &tuning.AutoTuneOverlay{
					Source: "splash_auto", AnswerClass: "placement", Mode: "quick",
					GainPct: &gain, BaseDecodeTokS: &baseTPS, ChosenDecodeTokS: &tunedTPS,
					Args:       map[string]any{"--kv-format": "bf16", "--disable-ane": true},
					Env:        map[string]string{"SPLASH_METAL_FAST": "1"},
					PerRequest: map[string]any{"draft_len": 2},
				},
			},
			family: "splash", system: "Darwin", results: results, port: 48857,
			environment: map[string]any{}, installation: inst, runtime: map[string]any{"installation": inst},
		},
		candBundleTarget{resolvedPath: bndPath, bundle: bndDoc, out: outDir},
		candPreparedLaunch{
			model: gguf, cwd: tmp, context: 8192, served: "local/qwen3", backend: "metal",
			args: []string{"serve", "--model", "local/qwen3", "--model-dir", gguf, "--max-context", "8192", "--kv-format", "bf16", "--disable-ane", "--host", "127.0.0.1", "--port", "48857"},
		},
		"Qwen3-Splash", evidence.SHA256Bytes([]byte("tpl")),
	)
	if err != nil {
		t.Fatalf("candBuildLocalConfig: %v", err)
	}
	candPath := filepath.Join(outDir, "candidate.toml")
	if err := config.WriteVerifiedTOML(candPath, cfg); err != nil {
		t.Fatalf("WriteVerifiedTOML: %v", err)
	}
	loaded, err := config.LoadConfig(candPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	if err := config.ValidateRuntimeConfig(loaded); err != nil {
		t.Fatalf("ValidateRuntimeConfig(reloaded): %v", err)
	}
	gotTune := loaded["engine"].(map[string]any)["tuning"].(map[string]any)
	if gotTune["base_tps"] != baseTPS || gotTune["tuned_tps"] != tunedTPS {
		t.Fatalf("unexpected base/tuned tps after round-trip: %+v", gotTune)
	}
	if gotArgs, _ := stringSliceFromAny(gotTune["changed_args"]); !slices.Equal(gotArgs, []string{"--disable-ane", "--kv-format"}) {
		t.Fatalf("changed_args = %v", gotArgs)
	}
	if gotEnv, _ := stringSliceFromAny(gotTune["changed_env"]); !slices.Equal(gotEnv, []string{"SPLASH_METAL_FAST"}) {
		t.Fatalf("changed_env = %v", gotEnv)
	}
	if gotReq, _ := stringSliceFromAny(gotTune["changed_request_params"]); !slices.Equal(gotReq, []string{"draft_len"}) {
		t.Fatalf("changed_request_params = %v", gotReq)
	}
}
