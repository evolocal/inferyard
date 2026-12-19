package config

import (
	"errors"
	"strings"
	"testing"

	"inferyard/internal/evidence"
)

func TestCheckFamilyPlatformForVLLMMatrix(t *testing.T) {
	cases := []struct {
		family   string
		sys      string
		arch     string
		wantCode string
	}{
		{family: "vllm", sys: "Darwin", arch: "arm64"},
		{family: "vllm", sys: "Linux", arch: "x64"},
		{family: "vllm", sys: "Windows", arch: "x64", wantCode: "local_engine_platform_unsupported"},
		{family: "vllm", sys: "Linux", arch: "arm64", wantCode: "local_engine_platform_unsupported"},
		{family: "mlx-lm", sys: "Darwin", arch: "arm64"},
		{family: "mlx-lm", sys: "Linux", arch: "x64", wantCode: "local_engine_requires_darwin_arm64"},
		{family: "omlx", sys: "Linux", arch: "x64", wantCode: "local_engine_requires_darwin_arm64"},
		{family: "llama-cpp", sys: "Linux", arch: "x64"},
		{family: "llama-cpp", sys: "Windows", arch: "x64"},
		{family: "strata", sys: "Windows", arch: "x64"},
	}
	for _, tc := range cases {
		sys, arch, err := checkFamilyPlatformFor(tc.family, tc.sys, tc.arch)
		if tc.wantCode == "" {
			if err != nil || sys != tc.sys || arch != tc.arch {
				t.Fatalf("checkFamilyPlatformFor(%q,%q,%q) = (%q,%q,%v), want allowed", tc.family, tc.sys, tc.arch, sys, arch, err)
			}
			continue
		}
		var pf *evidence.PreflightError
		if !errors.As(err, &pf) || pf.Code != tc.wantCode {
			t.Fatalf("checkFamilyPlatformFor(%q,%q,%q) err = %v, want PreflightError(%q)", tc.family, tc.sys, tc.arch, err, tc.wantCode)
		}
	}
}

func sampleLocalDirectoryConfig(family, backend string) map[string]any {
	h := strings.Repeat("b", 64)
	args := []any{"-m", "vllm.entrypoints.openai.api_server", "--model", "/tmp/model", "--max-model-len", "8192"}
	if family == "mlx-lm" {
		args = []any{"/tmp/formal_mlx.py", "--model", "/tmp/model", "--max-model-len", "8192"}
	}
	defaults := ConfigDefaults()
	outputSec := deepCopyMap(defaults["output"])
	outputSec["root"] = "/tmp/results"
	outputSec["min_available_memory_bytes"] = int64(256 << 20)
	execSec := deepCopyMap(defaults["execution"])
	execSec["timeout_seconds"] = int64(600)
	execSec["idle_wait_seconds"] = int64(30)
	telSec := deepCopyMap(defaults["telemetry"])
	telSec["service_rss_required"] = true
	return map[string]any{
		"schema_version": int64(SchemaVersion),
		"definition":     LocalConfigDefinition,
		"device":         map[string]any{"id": "LAB-LINUX-001", "client_position": "same_host_native"},
		"bundle":         map[string]any{"path": "/tmp/bundle.json", "version": "2026.04"},
		"model": map[string]any{
			"display_name":    "Qwen3-8B",
			"repo":            "local",
			"revision":        "local",
			"kind":            "directory",
			"local_path":      "/tmp/model",
			"packing":         "directory",
			"template_path":   "/tmp/chat.jinja",
			"template_sha256": h,
		},
		"engine": map[string]any{
			"adapter":             LocalAdapter,
			"family":              family,
			"backend":             backend,
			"installation_path":   "/tmp/installation.json",
			"installation_sha256": h,
			"startup_args":        args,
			"working_directory":   "/tmp/venv",
			"environment":         map[string]any{},
			"served_model":        "inferyard-local-model",
		},
		"endpoint":   map[string]any{"url": "http://127.0.0.1:48857", "server_pid": int64(1), "process_start_ticks": int64(1)},
		"generation": map[string]any{"temperature": int64(0), "max_tokens": int64(512)},
		"conditions": map[string]any{
			"context_size":              int64(8192),
			"cache_policy":              "unknown",
			"ac_online":                 true,
			"profile":                   "unknown",
			"governor":                  "unknown",
			"epp":                       "unknown",
			"allow_unknown_environment": true,
			"model_loaded":              true,
			"background_load":           "idle",
		},
		"safety":    map[string]any{"interval_seconds": int64(1), "check_environment": false},
		"output":    outputSec,
		"execution": execSec,
		"telemetry": telSec,
		"evidence":  deepCopyMap(defaults["evidence"]),
	}
}

func TestValidateLocalConfigVLLMBackends(t *testing.T) {
	for _, backend := range []string{"metal", "cuda", "cpu"} {
		if err := ValidateRuntimeConfig(sampleLocalDirectoryConfig("vllm", backend)); err != nil {
			t.Fatalf("vllm backend=%q should be valid, got %v", backend, err)
		}
	}
	if err := ValidateRuntimeConfig(sampleLocalDirectoryConfig("vllm", "hip")); err == nil {
		t.Fatal("vllm backend=hip should be rejected")
	}
	for _, backend := range []string{"cuda", "cpu"} {
		var ce *evidence.ContractError
		err := ValidateRuntimeConfig(sampleLocalDirectoryConfig("mlx-lm", backend))
		if !errors.As(err, &ce) || ce.Field != "config.engine.backend" {
			t.Fatalf("mlx-lm backend=%q err = %v, want ContractError on config.engine.backend", backend, err)
		}
	}
	if err := ValidateRuntimeConfig(sampleLocalDirectoryConfig("mlx-lm", "metal")); err != nil {
		t.Fatalf("mlx-lm backend=metal should stay valid, got %v", err)
	}
}

func TestValidateMinAvailableMemoryBytesFloor(t *testing.T) {
	const floor = int64(256 << 20)
	cfg := sampleLocalDirectoryConfig("vllm", "metal")
	cfg["output"].(map[string]any)["min_available_memory_bytes"] = floor
	if err := ValidateRuntimeConfig(cfg); err != nil {
		t.Fatalf("min_available_memory_bytes=%d (256 MiB) should be valid, got %v", floor, err)
	}
	cfg["output"].(map[string]any)["min_available_memory_bytes"] = floor - 1
	if err := ValidateRuntimeConfig(cfg); err == nil {
		t.Fatalf("min_available_memory_bytes=%d (< 256 MiB) should be rejected", floor-1)
	}
}
