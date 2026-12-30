package config

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"testing"

	"inferyard/internal/evidence"
)

func TestValidateExtendedTuningProvenanceAndRoundTrip(t *testing.T) {
	cfg := sampleLocalDirectoryConfig("vllm", "cuda")
	cfg["engine"].(map[string]any)["startup_args"] = []any{
		"-m", "vllm.entrypoints.openai.api_server", "--model", "/tmp/model", "--max-model-len", "8192",
		"--gpu-memory-utilization", "0.85", "--kv-cache-dtype", "fp8",
	}
	cfg["engine"].(map[string]any)["tuning"] = map[string]any{
		"source":                 "vllm_auto",
		"answer_class":           "quality",
		"mode":                   "thorough",
		"gain_pct":               22.8,
		"base_tps":               74.5,
		"tuned_tps":              91.49,
		"changed_args":           []any{"--gpu-memory-utilization", "--kv-cache-dtype"},
		"changed_env":            []any{"VLLM_USE_V1"},
		"changed_request_params": []any{"draft_len", "fast_path"},
	}
	if err := ValidateRuntimeConfig(cfg); err != nil {
		t.Fatalf("ValidateRuntimeConfig(valid extended tuning): %v", err)
	}
	rendered, err := RenderTOML(cfg)
	if err != nil {
		t.Fatalf("RenderTOML: %v", err)
	}
	decoded, err := ParseTOML([]byte(rendered), "config", "decode")
	if err != nil {
		t.Fatalf("ParseTOML: %v", err)
	}
	if err := ValidateRuntimeConfig(decoded); err != nil {
		t.Fatalf("ValidateRuntimeConfig(round-tripped): %v", err)
	}

	legacy := deepCopyMap(cfg)
	legacy["engine"].(map[string]any)["tuning"] = map[string]any{
		"source": "vllm_auto", "answer_class": "exact", "mode": "quick", "gain_pct": 5.0,
	}
	if err := ValidateRuntimeConfig(legacy); err != nil {
		t.Fatalf("ValidateRuntimeConfig(legacy): %v", err)
	}
}

func TestValidateExtendedTuningProvenanceRejections(t *testing.T) {
	mkCfg := func(tuning map[string]any) map[string]any {
		cfg := sampleLocalDirectoryConfig("mlx-lm", "metal")
		cfg["engine"].(map[string]any)["startup_args"] = []any{"/tmp/mlx.py", "--model", "/tmp/m", "--max-model-len", "8192"}
		cfg["engine"].(map[string]any)["tuning"] = tuning
		return cfg
	}

	tooManyArgs := make([]any, 17)
	for i := range 17 {
		tooManyArgs[i] = fmt.Sprintf("--opt-%02d", i)
	}
	tooManyEnv := make([]any, 9)
	for i := range 9 {
		tooManyEnv[i] = fmt.Sprintf("ENV_VAR_%02d", i)
	}
	tooManyReq := make([]any, 9)
	for i := range 9 {
		tooManyReq[i] = fmt.Sprintf("req_param_%02d", i)
	}

	cases := []struct {
		name      string
		tuning    map[string]any
		wantField string
	}{
		{"base_tps_zero", map[string]any{"source": "mlx_lm_auto", "base_tps": 0.0}, "config.engine.tuning.base_tps"},
		{"base_tps_negative", map[string]any{"source": "mlx_lm_auto", "base_tps": -1.5}, "config.engine.tuning.base_tps"},
		{"base_tps_over_max", map[string]any{"source": "mlx_lm_auto", "base_tps": 100000.1}, "config.engine.tuning.base_tps"},
		{"base_tps_nan", map[string]any{"source": "mlx_lm_auto", "base_tps": math.NaN()}, "config.engine.tuning.base_tps"},
		{"base_tps_string", map[string]any{"source": "mlx_lm_auto", "base_tps": "50"}, "config.engine.tuning.base_tps"},
		{"tuned_tps_zero", map[string]any{"source": "mlx_lm_auto", "tuned_tps": 0.0}, "config.engine.tuning.tuned_tps"},
		{"tuned_tps_inf", map[string]any{"source": "mlx_lm_auto", "tuned_tps": math.Inf(1)}, "config.engine.tuning.tuned_tps"},
		{"tuned_tps_over_max", map[string]any{"source": "mlx_lm_auto", "tuned_tps": 100001.0}, "config.engine.tuning.tuned_tps"},
		{"changed_args_non_array", map[string]any{"source": "mlx_lm_auto", "changed_args": "--kv-bits"}, "config.engine.tuning.changed_args"},
		{"changed_args_too_many", map[string]any{"source": "mlx_lm_auto", "changed_args": tooManyArgs}, "config.engine.tuning.changed_args"},
		{"changed_args_duplicate", map[string]any{"source": "mlx_lm_auto", "changed_args": []any{"--kv-bits", "--kv-bits"}}, "config.engine.tuning.changed_args"},
		{"changed_args_with_value", map[string]any{"source": "mlx_lm_auto", "changed_args": []any{"--kv-bits=8"}}, "config.engine.tuning.changed_args[0]"},
		{"changed_args_no_dash", map[string]any{"source": "mlx_lm_auto", "changed_args": []any{"kv-bits"}}, "config.engine.tuning.changed_args[0]"},
		{"changed_args_port", map[string]any{"source": "mlx_lm_auto", "changed_args": []any{"--port"}}, "config.engine.tuning.changed_args[0]"},
		{"changed_args_short_host", map[string]any{"source": "mlx_lm_auto", "changed_args": []any{"-H"}}, "config.engine.tuning.changed_args[0]"},
		{"changed_args_ctx", map[string]any{"source": "mlx_lm_auto", "changed_args": []any{"--max-model-len"}}, "config.engine.tuning.changed_args[0]"},
		{"changed_args_cred_flag", map[string]any{"source": "mlx_lm_auto", "changed_args": []any{"--api-key"}}, "config.engine.tuning.changed_args[0]"},
		{"changed_args_short_cred", map[string]any{"source": "mlx_lm_auto", "changed_args": []any{"-k"}}, "config.engine.tuning.changed_args[0]"},
		{"changed_args_secret_word", map[string]any{"source": "mlx_lm_auto", "changed_args": []any{"--custom-bearer"}}, "config.engine.tuning.changed_args[0]"},
		{"changed_args_token_word", map[string]any{"source": "mlx_lm_auto", "changed_args": []any{"--max-num-batched-tokens"}}, "config.engine.tuning.changed_args[0]"},
		{"changed_env_too_many", map[string]any{"source": "mlx_lm_auto", "changed_env": tooManyEnv}, "config.engine.tuning.changed_env"},
		{"changed_env_duplicate", map[string]any{"source": "mlx_lm_auto", "changed_env": []any{"FOO_BAR", "FOO_BAR"}}, "config.engine.tuning.changed_env"},
		{"changed_env_lowercase", map[string]any{"source": "mlx_lm_auto", "changed_env": []any{"foo_bar"}}, "config.engine.tuning.changed_env[0]"},
		{"changed_env_secret", map[string]any{"source": "mlx_lm_auto", "changed_env": []any{"OPENAI_API_KEY"}}, "config.engine.tuning.changed_env[0]"},
		{"changed_env_loader", map[string]any{"source": "mlx_lm_auto", "changed_env": []any{"DYLD_INSERT_LIBRARIES"}}, "config.engine.tuning.changed_env[0]"},
		{"changed_req_too_many", map[string]any{"source": "mlx_lm_auto", "changed_request_params": tooManyReq}, "config.engine.tuning.changed_request_params"},
		{"changed_req_duplicate", map[string]any{"source": "mlx_lm_auto", "changed_request_params": []any{"draft_len", "draft_len"}}, "config.engine.tuning.changed_request_params"},
		{"changed_req_upper", map[string]any{"source": "mlx_lm_auto", "changed_request_params": []any{"DraftLen"}}, "config.engine.tuning.changed_request_params[0]"},
		{"changed_req_secret", map[string]any{"source": "mlx_lm_auto", "changed_request_params": []any{"auth_header"}}, "config.engine.tuning.changed_request_params[0]"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := mkCfg(tc.tuning)
			if err := ValidateRuntimeConfig(cfg); err == nil {
				t.Fatalf("ValidateRuntimeConfig(%s) succeeded, want error", tc.name)
			}
			var ce *evidence.ContractError
			if err := validateTuning(cfg["engine"].(map[string]any)); !errors.As(err, &ce) || ce.Field != tc.wantField {
				t.Fatalf("validateTuning(%s) err = %v, want ContractError on %q", tc.name, err, tc.wantField)
			}
		})
	}
}

func TestSanitizeTuningChangedKeyHelpers(t *testing.T) {
	gotArgs := SanitizeTuningChangedArgs([]string{
		" --kv-grow ", "-fa", "--kv-grow", "--port", "-p", "--host", "-H", "-h", "-c", "--ctx-size",
		"--context-length", "--max-model-len", "--max-context", "--max-ctx", "--api-key", "-k", "-hft", "--secret-opt",
		"--kv=q8_0", "no-dash", "--cache-type-k", "--tokenizer",
	})
	if !slices.Equal(gotArgs, []string{"--kv-grow", "-fa", "--cache-type-k", "--tokenizer"}) {
		t.Fatalf("SanitizeTuningChangedArgs = %v", gotArgs)
	}
	gotEnv := SanitizeTuningChangedEnv([]string{"STRATA_CUDA_GRAPHS", "STRATA_CUDA_GRAPHS", "TOKENIZERS_PARALLELISM", "TOKENIZER_API_KEY", "HF_TOKEN", "LD_PRELOAD", "bad_env", "GGML_FAST"})
	if !slices.Equal(gotEnv, []string{"STRATA_CUDA_GRAPHS", "TOKENIZERS_PARALLELISM", "GGML_FAST"}) {
		t.Fatalf("SanitizeTuningChangedEnv = %v", gotEnv)
	}
	gotReq := SanitizeTuningChangedRequestParams([]string{"draft_len", "draft_len", "tokenizer_mode", "api_key", "BadKey", "fast_path"})
	if !slices.Equal(gotReq, []string{"draft_len", "tokenizer_mode", "fast_path"}) {
		t.Fatalf("SanitizeTuningChangedRequestParams = %v", gotReq)
	}
	if IsValidTuningChangedArg("-h") || IsSecretTuningKey("TOKENIZERS_PARALLELISM") || !IsSecretTuningKey("TOKENIZER_API_KEY") {
		t.Fatal("tuning provenance -h / TOKENIZER parity mismatch")
	}
}
