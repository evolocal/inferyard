package preparation

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSanitizeExtraArgsContextFlagsLoopbackHostsAndPrepareServicePlanErrors(t *testing.T) {
	for _, forbidden := range [][]string{
		{"--max-context", "8192"},
		{"--max-context=8192"},
		{"--max-ctx", "8192"},
		{"--max-ctx=8192"},
	} {
		if _, err := SanitizeExtraArgs(forbidden); err == nil || err.Error() != "invalid_extra_args" {
			t.Fatalf("SanitizeExtraArgs(%v) err = %v, want invalid_extra_args", forbidden, err)
		}
	}

	for _, loopback := range [][]string{
		{"--host", "127.0.0.1"},
		{"--host", "localhost"},
		{"--host", "::1"},
		{"--host=[::1]"},
		{"-H", "localhost"},
		{"-H=::1"},
	} {
		got, err := SanitizeExtraArgs(loopback)
		if err != nil || !slices.Equal(got, loopback) {
			t.Fatalf("SanitizeExtraArgs(%v) = (%v, %v), want allowed loopback", loopback, got, err)
		}
	}

	for _, nonLoopback := range [][]string{
		{"--host", "0.0.0.0"},
		{"--host", "192.168.1.5"},
		{"-H=::"},
	} {
		if _, err := SanitizeExtraArgs(nonLoopback); err == nil || err.Error() != "engine_host_not_loopback" {
			t.Fatalf("SanitizeExtraArgs(%v) err = %v, want engine_host_not_loopback", nonLoopback, err)
		}
	}

	tmp := t.TempDir()
	engDir := filepath.Join(tmp, "prep-eng")
	writeBytes(t, filepath.Join(engDir, "engine", "llama-server"), []byte("bin"), 0o755)
	model := writeTestGGUF(t, filepath.Join(tmp, "m.gguf"), 12,
		ggufKV{"general.name", "M"},
		ggufKV{"general.architecture", "qwen3"},
		ggufKV{"qwen3.context_length", uint32(16384)},
	)
	svcDir := filepath.Join(tmp, "svc")
	_ = os.MkdirAll(svcDir, 0o755)

	for _, badExtra := range []any{
		[]string{"--api-key", "sk-secret"},
		[]string{"--max-context", "4096"},
		[]string{"--host", "0.0.0.0"},
		"not-a-slice",
	} {
		if _, err := PrepareServicePlanTyped(context.Background(), map[string]any{
			"model_path":   model,
			"engine_path":  engDir,
			"context_size": 4096,
			"extra_args":   badExtra,
		}, svcDir, 49010); err == nil {
			t.Fatalf("PrepareServicePlanTyped swallowed invalid extra_args %#v", badExtra)
		}
	}
}
