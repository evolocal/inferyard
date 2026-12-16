package engines

import (
	"testing"

	"inferyard/internal/evidence"
)

func TestValidateFormalMLXExtraArgsValid(t *testing.T) {
	validCases := [][]string{
		{"--kv-bits", "4"},
		{"--kv-bits=8", "--kv-group-size", "64", "--quantized-kv-start", "0"},
		{"--prefill-step-size=2048", "--max-kv-size", "4096"},
	}
	for _, tc := range validCases {
		if err := ValidateFormalMLXExtraArgs(tc); err != nil {
			t.Fatalf("ValidateFormalMLXExtraArgs(%v) unexpected err = %v", tc, err)
		}
	}
}

func TestValidateFormalMLXExtraArgsRejectsInvalid(t *testing.T) {
	invalidCases := [][]string{
		{"--kv-bits", "3"},
		{"--kv-bits", "16"},
		{"--kv-group-size", "0"},
		{"--quantized-kv-start", "-1"},
		{"--prefill-step-size", "0"},
		{"--max-kv-size", "-5"},
		{"--kv-bits"},
		{"--kv-bits", "4", "--kv-bits", "8"},
		{"--kv-group-size", "64"},
		{"--quantized-kv-start", "0"},
		{"--kv-bits", "4", "--max-kv-size", "4096"},
		{"--kv-bits", "8", "--max-kv-size", "4096", "--quantized-kv-start", "0"},
		{"--draft-model", "/tmp/draft"},
		{"--unknown-flag", "1"},
	}
	for _, tc := range invalidCases {
		err := ValidateFormalMLXExtraArgs(tc)
		if err == nil {
			t.Fatalf("ValidateFormalMLXExtraArgs(%v) = nil, want error", tc)
		}
		pe, ok := err.(*evidence.PreflightError)
		if !ok || pe.Code != "mlx_lm_extra_args_unsupported" {
			t.Fatalf("ValidateFormalMLXExtraArgs(%v) err = %v, want mlx_lm_extra_args_unsupported", tc, err)
		}
	}
}

func TestValidateFormalMLXStartupFlagsIgnoresStandardFlags(t *testing.T) {
	args := []string{
		"/tmp/mlx_server.py", "--model", "/tmp/model", "--max-model-len", "8192",
		"--served-model-name", "qwen", "--host", "127.0.0.1", "--port", "48000",
		"--kv-bits", "4", "--prefill-step-size", "1024",
	}
	if err := ValidateFormalMLXStartupFlags(args); err != nil {
		t.Fatalf("ValidateFormalMLXStartupFlags valid args err = %v", err)
	}
	bad := append(append([]string(nil), args...), "--kv-bits", "8")
	if err := ValidateFormalMLXStartupFlags(bad); err == nil {
		t.Fatalf("ValidateFormalMLXStartupFlags duplicate --kv-bits = nil, want error")
	}
	conflict := append(append([]string(nil), args...), "--max-kv-size", "4096")
	if err := ValidateFormalMLXStartupFlags(conflict); err == nil {
		t.Fatalf("ValidateFormalMLXStartupFlags --kv-bits + --max-kv-size = nil, want error")
	}
}
