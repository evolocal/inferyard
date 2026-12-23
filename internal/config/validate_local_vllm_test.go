package config

import (
	"errors"
	"math"
	"strings"
	"testing"

	"inferyard/internal/evidence"
)

func sampleLocalDirectoryConfig(family, backend string) map[string]any {
	h := strings.Repeat("b", 64)
	args := []any{"-m", "vllm.entrypoints.openai.api_server", "--model", "/tmp/model", "--max-model-len", "8192"}
	if family == "mlx-lm" {
		args = []any{"/tmp/formal_mlx.py", "--model", "/tmp/model", "--max-model-len", "8192"}
	}
	defaults := ConfigDefaults()
	outputSec, execSec, telSec := deepCopyMap(defaults["output"]), deepCopyMap(defaults["execution"]), deepCopyMap(defaults["telemetry"])
	outputSec["root"], outputSec["min_available_memory_bytes"] = "/tmp/results", int64(256<<20)
	execSec["timeout_seconds"], execSec["idle_wait_seconds"], telSec["service_rss_required"] = int64(600), int64(30), true
	return map[string]any{
		"schema_version": int64(SchemaVersion), "definition": LocalConfigDefinition,
		"device": map[string]any{"id": "LAB-LINUX-001", "client_position": "same_host_native"},
		"bundle": map[string]any{"path": "/tmp/bundle.json", "version": "2026.04"},
		"model": map[string]any{
			"display_name": "Qwen3-8B", "repo": "local", "revision": "local", "kind": "directory",
			"local_path": "/tmp/model", "packing": "directory", "template_path": "/tmp/chat.jinja", "template_sha256": h,
		},
		"engine": map[string]any{
			"adapter": LocalAdapter, "family": family, "backend": backend,
			"installation_path": "/tmp/installation.json", "installation_sha256": h,
			"startup_args": args, "working_directory": "/tmp/venv", "environment": map[string]any{}, "served_model": "inferyard-local-model",
		},
		"endpoint":   map[string]any{"url": "http://127.0.0.1:48857", "server_pid": int64(1), "process_start_ticks": int64(1)},
		"generation": map[string]any{"temperature": int64(0), "max_tokens": int64(512)},
		"conditions": map[string]any{
			"context_size": int64(8192), "cache_policy": "unknown", "ac_online": true, "profile": "unknown",
			"governor": "unknown", "epp": "unknown", "allow_unknown_environment": true, "model_loaded": true, "background_load": "idle",
		},
		"safety": map[string]any{"interval_seconds": int64(1), "check_environment": false},
		"output": outputSec, "execution": execSec, "telemetry": telSec, "evidence": deepCopyMap(defaults["evidence"]),
	}
}

func TestCheckFamilyPlatformAndLocalVLLMMatrix(t *testing.T) {
	for _, tc := range []struct{ family, sys, arch, wantCode string }{
		{"vllm", "Darwin", "arm64", ""}, {"vllm", "Linux", "x64", ""},
		{"vllm", "Windows", "x64", "local_engine_platform_unsupported"}, {"vllm", "Linux", "arm64", "local_engine_platform_unsupported"},
		{"mlx-lm", "Darwin", "arm64", ""}, {"mlx-lm", "Linux", "x64", "local_engine_requires_darwin_arm64"},
		{"omlx", "Linux", "x64", "local_engine_requires_darwin_arm64"},
		{"llama-cpp", "Linux", "x64", ""}, {"llama-cpp", "Windows", "x64", ""}, {"strata", "Windows", "x64", ""},
	} {
		_, _, err := checkFamilyPlatformFor(tc.family, tc.sys, tc.arch)
		var pf *evidence.PreflightError
		if (tc.wantCode == "" && err != nil) || (tc.wantCode != "" && (!errors.As(err, &pf) || pf.Code != tc.wantCode)) {
			t.Fatalf("checkFamilyPlatformFor(%q,%q,%q) err=%v want=%q", tc.family, tc.sys, tc.arch, err, tc.wantCode)
		}
	}
	for _, backend := range []string{"metal", "cuda", "cpu"} {
		if err := ValidateRuntimeConfig(sampleLocalDirectoryConfig("vllm", backend)); err != nil {
			t.Fatalf("vllm/%s failed: %v", backend, err)
		}
	}
	var ce *evidence.ContractError
	if err := ValidateRuntimeConfig(sampleLocalDirectoryConfig("vllm", "hip")); !errors.As(err, &ce) || ce.Field != "config.engine.backend" {
		t.Fatalf("vllm/hip err = %v", err)
	}
	if err := ValidateRuntimeConfig(sampleLocalDirectoryConfig("mlx-lm", "cuda")); !errors.As(err, &ce) || ce.Field != "config.engine.backend" {
		t.Fatalf("mlx-lm/cuda err = %v", err)
	}
	cfg := sampleLocalDirectoryConfig("vllm", "metal")
	cfg["output"].(map[string]any)["min_available_memory_bytes"] = int64(256<<20) - 1
	if ValidateRuntimeConfig(cfg) == nil {
		t.Fatal("min_available_memory_bytes below 256MiB should fail")
	}
}

func TestValidateLabManifestBoundsAndSchemaParity(t *testing.T) {
	h := strings.Repeat("a", 64)
	var ce *evidence.ContractError
	for _, pair := range [][2]any{{int64(1<<63 - 1), int64(10)}, {uint64(1 << 63), int64(1)}, {int64(-1), int64(1)}, {int64(40 << 30), int64(40 << 30)}} {
		eng := map[string]any{"asset_manifest": []any{
			map[string]any{"path": `C:\m\a.gguf`, "role": "model", "bytes": pair[0], "sha256": h},
			map[string]any{"path": `C:\b\e.exe`, "role": "engine", "bytes": pair[1], "sha256": h},
		}}
		if err := validateLabAssetManifest("kvmem", eng, map[string]any{}); !errors.As(err, &ce) || ce.Reason != "manifest exceeds resource bounds" {
			t.Fatalf("pair %v err = %v", pair, err)
		}
	}
	ninferCfg := sampleLocalDirectoryConfig("ninfer", "cuda")
	ninferCfg["model"].(map[string]any)["kind"], ninferCfg["model"].(map[string]any)["local_path"] = "ninfer", "/tmp/model.ninfer"
	if err := ValidateRuntimeConfig(ninferCfg); err != nil {
		t.Fatalf("local ninfer cuda/.ninfer failed: %v", err)
	}
	ninferCfg["engine"].(map[string]any)["backend"] = "hip"
	if err := ValidateRuntimeConfig(ninferCfg); !errors.As(err, &ce) || ce.Field != "config.engine.backend" {
		t.Fatalf("local ninfer hip err = %v", err)
	}
	badPP := sampleLocalDirectoryConfig("mlx-lm", "metal")
	badPP["conditions"].(map[string]any)["macos_power_policy"] = map[string]any{"source": "macos.iokit.power-policy.v1", "ac_online": true, "low_power_mode": int64(0), "power_mode": "unsupported", "power_mode_supported": true}
	if validateConfigSchema("config", badPP) == nil {
		t.Fatal("inconsistent macos_power_policy should fail schema")
	}
	legacy, err := LoadConfig(validFixturePath(t))
	if err != nil {
		t.Fatal(err)
	}
	legacy["model"].(map[string]any)["kind"] = "ninfer"
	if validateConfigSchema("config_input", legacy) == nil {
		t.Fatal("legacy adapter kind=ninfer should fail schema")
	}
	legacy["model"].(map[string]any)["bytes"], legacy["model"].(map[string]any)["sha256"] = int64(1024), h
	legacy["engine"].(map[string]any)["adapter"], legacy["engine"].(map[string]any)["backend"], legacy["engine"].(map[string]any)["working_directory"] = "ninfer", "cuda", `C:\lab`
	legacy["engine"].(map[string]any)["asset_manifest"] = []any{map[string]any{"path": `C:\m\a.ninfer`, "role": "model", "bytes": int64(68719476736), "sha256": h}}
	if err := validateConfigSchema("config", legacy); err != nil {
		t.Fatalf("lab ninfer 64GiB max failed: %v", err)
	}
	legacy["engine"].(map[string]any)["asset_manifest"].([]any)[0].(map[string]any)["bytes"] = int64(68719476737)
	if validateConfigSchema("config", legacy) == nil {
		t.Fatal("lab ninfer above 64GiB should fail")
	}
}

func TestSplashHardwareOSGateAndRuntimeConfig(t *testing.T) {
	// Hardware / OS platform gate tests.
	for _, tc := range []struct {
		sys, arch, osVer, cpuBrand, wantCode string
	}{
		{"Linux", "x64", "", "", "local_engine_requires_darwin_arm64"},
		{"Windows", "x64", "", "", "local_engine_requires_darwin_arm64"},
		{"Darwin", "arm64", "26.4", "Apple M1 Max", "local_engine_apple_silicon_gen_unsupported"},
		{"Darwin", "arm64", "26.4", "Apple M2 Ultra", "local_engine_apple_silicon_gen_unsupported"},
		{"Darwin", "arm64", "26.3", "Apple M3", "local_engine_macos_version_unsupported"},
		{"Darwin", "arm64", "15.4", "Apple M4 Pro", "local_engine_macos_version_unsupported"},
		{"Darwin", "arm64", "26.4", "Apple M3", ""},
		{"Darwin", "arm64", "27.2.1", "Apple M5 Pro", ""},
	} {
		_, _, err := checkFamilyPlatformWithHost("splash", tc.sys, tc.arch, tc.osVer, tc.cpuBrand)
		var pf *evidence.PreflightError
		if tc.wantCode == "" {
			if err != nil {
				t.Fatalf("checkFamilyPlatformWithHost(splash, %q, %q, %q, %q) unexpected err: %v",
					tc.sys, tc.arch, tc.osVer, tc.cpuBrand, err)
			}
		} else if !errors.As(err, &pf) || pf.Code != tc.wantCode {
			t.Fatalf("checkFamilyPlatformWithHost(splash, %q, %q, %q, %q) err=%v, want %q",
				tc.sys, tc.arch, tc.osVer, tc.cpuBrand, err, tc.wantCode)
		}
	}

	// Runtime config validation: splash + metal + directory AND splash + metal + gguf are both valid.
	splashDirCfg := sampleLocalDirectoryConfig("splash", "metal")
	splashDirCfg["engine"].(map[string]any)["startup_args"] = []any{"serve", "--model", "local/qwen", "--model-dir", "/tmp/model", "--max-context", "8192"}
	if err := ValidateRuntimeConfig(splashDirCfg); err != nil {
		t.Fatalf("splash/metal/directory failed: %v", err)
	}

	splashGGUFCfg := sampleLocalDirectoryConfig("splash", "metal")
	splashGGUFCfg["model"].(map[string]any)["kind"] = "gguf"
	splashGGUFCfg["model"].(map[string]any)["local_path"] = "/tmp/model.gguf"
	splashGGUFCfg["model"].(map[string]any)["packing"] = "single_file"
	splashGGUFCfg["engine"].(map[string]any)["startup_args"] = []any{"serve", "--model", "local/qwen", "--model-dir", "/tmp/model.gguf", "--max-context", "8192"}
	if err := ValidateRuntimeConfig(splashGGUFCfg); err != nil {
		t.Fatalf("splash/metal/gguf failed: %v", err)
	}

	// Non-metal backend and unsupported model kind must be rejected.
	var ce *evidence.ContractError
	if err := ValidateRuntimeConfig(sampleLocalDirectoryConfig("splash", "cuda")); !errors.As(err, &ce) || ce.Field != "config.engine.backend" {
		t.Fatalf("splash/cuda err = %v, want config.engine.backend ContractError", err)
	}
	badKind := sampleLocalDirectoryConfig("splash", "metal")
	badKind["model"].(map[string]any)["kind"] = "ninfer"
	if err := ValidateRuntimeConfig(badKind); err == nil {
		t.Fatal("splash/metal/ninfer should fail schema validation")
	}
}

func TestValidateTuningAutoTuneProvenance(t *testing.T) {
	splashCfg := func(tuning map[string]any) map[string]any {
		cfg := sampleLocalDirectoryConfig("splash", "metal")
		cfg["engine"].(map[string]any)["startup_args"] = []any{
			"serve", "--model", "local/qwen", "--model-dir", "/tmp/model", "--max-context", "8192", "--kv-format", "bf16",
		}
		cfg["engine"].(map[string]any)["tuning"] = tuning
		return cfg
	}

	// Valid Splash auto-tune provenance (float and boundary int/float gain_pct).
	for _, validTuning := range []map[string]any{
		{"source": "splash_auto", "answer_class": "placement", "mode": "quick", "gain_pct": 18.4},
		{"source": "splash_auto", "answer_class": "exact", "mode": "thorough", "gain_pct": int64(0)},
		{"source": "manual", "answer_class": "quality", "gain_pct": -100.0},
		{"source": "inferyard_sweep", "answer_class": "nonrepeatable", "mode": "quick", "gain_pct": 10000.0},
	} {
		cfg := splashCfg(validTuning)
		if err := ValidateRuntimeConfig(cfg); err != nil {
			t.Fatalf("ValidateRuntimeConfig(splash tuning=%v) failed: %v", validTuning, err)
		}
		rendered, err := RenderTOML(cfg)
		if err != nil {
			t.Fatalf("RenderTOML(splash tuning=%v) failed: %v", validTuning, err)
		}
		decoded, err := ParseTOML([]byte(rendered), "config", "decode")
		if err != nil {
			t.Fatalf("ParseTOML(splash tuning=%v) failed: %v", validTuning, err)
		}
		if err := ValidateRuntimeConfig(decoded); err != nil {
			t.Fatalf("ValidateRuntimeConfig(round-tripped splash tuning=%v) failed: %v", validTuning, err)
		}
	}

	// llama-cpp preserves existing startup_args cross-check and prompt_cache alongside provenance keys.
	llamaCfg := sampleLocalDirectoryConfig("llama-cpp", "metal")
	llamaCfg["model"].(map[string]any)["kind"] = "gguf"
	llamaCfg["model"].(map[string]any)["local_path"] = "/tmp/model.gguf"
	llamaCfg["engine"].(map[string]any)["startup_args"] = []any{
		"-m", "/tmp/model.gguf", "-fa", "on", "-b", "2048", "-ub", "512", "-ctk", "q8_0", "-ctv", "q8_0", "-ngl", "99", "-c", "8192",
	}
	llamaCfg["engine"].(map[string]any)["tuning"] = map[string]any{
		"prompt_cache": "disabled", "flash_attention": "on",
		"source": "inferyard_sweep", "answer_class": "exact", "mode": "thorough", "gain_pct": 6.2,
	}
	if err := ValidateRuntimeConfig(llamaCfg); err != nil {
		t.Fatalf("llama-cpp tuning + provenance failed: %v", err)
	}
	llamaAutoCfg := deepCopyMap(llamaCfg)
	llamaAutoCfg["engine"].(map[string]any)["tuning"] = map[string]any{
		"prompt_cache":    "disabled",
		"flash_attention": "on",
		"batch_size":      "2048",
		"ubatch_size":     "512",
		"kv_cache_type_k": "q8_0",
		"kv_cache_type_v": "q8_0",
		"gpu_layers":      "99",
		"source":          "llama_cpp_auto",
		"answer_class":    "quality",
		"mode":            "thorough",
		"gain_pct":        12.5,
	}
	if err := ValidateRuntimeConfig(llamaAutoCfg); err != nil {
		t.Fatalf("llama-cpp llama_cpp_auto + prompt_cache + llamaTuningKeys failed: %v", err)
	}
	if rendered, err := RenderTOML(llamaAutoCfg); err != nil {
		t.Fatalf("RenderTOML(llama_cpp_auto) failed: %v", err)
	} else if decoded, err := ParseTOML([]byte(rendered), "config", "decode"); err != nil {
		t.Fatalf("ParseTOML(llama_cpp_auto) failed: %v", err)
	} else if err := ValidateRuntimeConfig(decoded); err != nil {
		t.Fatalf("ValidateRuntimeConfig(round-tripped llama_cpp_auto) failed: %v", err)
	}
	llamaBad := deepCopyMap(llamaAutoCfg)
	llamaBad["engine"].(map[string]any)["tuning"].(map[string]any)["flash_attention"] = "off"
	var ce *evidence.ContractError
	if err := ValidateRuntimeConfig(llamaBad); !errors.As(err, &ce) || ce.Field != "config.engine.tuning.flash_attention" {
		t.Fatalf("llama-cpp mismatched flash_attention err = %v, want flash_attention ContractError", err)
	}

	// mlx-lm and vllm auto-tune provenance (with TOML round-trip).
	mlxCfg := sampleLocalDirectoryConfig("mlx-lm", "metal")
	mlxCfg["engine"].(map[string]any)["startup_args"] = []any{
		"/tmp/formal_mlx.py", "--model", "/tmp/model", "--max-model-len", "8192", "--prefill-step-size", "1024", "--kv-bits", "8",
	}
	mlxCfg["engine"].(map[string]any)["tuning"] = map[string]any{
		"source": "mlx_lm_auto", "answer_class": "quality", "mode": "quick", "gain_pct": 14.2,
	}
	vllmCfg := sampleLocalDirectoryConfig("vllm", "cuda")
	vllmCfg["engine"].(map[string]any)["startup_args"] = []any{
		"-m", "vllm.entrypoints.openai.api_server", "--model", "/tmp/model", "--max-model-len", "8192", "--gpu-memory-utilization", "0.85", "--kv-cache-dtype", "fp8",
	}
	vllmCfg["engine"].(map[string]any)["tuning"] = map[string]any{
		"source": "vllm_auto", "answer_class": "quality", "mode": "thorough", "gain_pct": 22.8,
	}
	for _, tc := range []struct {
		name string
		cfg  map[string]any
	}{
		{"mlx_lm_auto", mlxCfg},
		{"vllm_auto", vllmCfg},
	} {
		if err := ValidateRuntimeConfig(tc.cfg); err != nil {
			t.Fatalf("ValidateRuntimeConfig(%s) failed: %v", tc.name, err)
		}
		rendered, err := RenderTOML(tc.cfg)
		if err != nil {
			t.Fatalf("RenderTOML(%s) failed: %v", tc.name, err)
		}
		decoded, err := ParseTOML([]byte(rendered), "config", "decode")
		if err != nil {
			t.Fatalf("ParseTOML(%s) failed: %v", tc.name, err)
		}
		if err := ValidateRuntimeConfig(decoded); err != nil {
			t.Fatalf("ValidateRuntimeConfig(round-tripped %s) failed: %v", tc.name, err)
		}
	}

	// Invalid provenance values must fail both full runtime validation and direct validateTuning.
	for _, tc := range []struct {
		name      string
		tuning    map[string]any
		wantField string
	}{
		{"invalid_source", map[string]any{"source": "bogus"}, "config.engine.tuning.source"},
		{"non_string_source", map[string]any{"source": int64(1)}, "config.engine.tuning.source"},
		{"invalid_answer_class", map[string]any{"source": "splash_auto", "answer_class": "lossy"}, "config.engine.tuning.answer_class"},
		{"invalid_mode", map[string]any{"source": "splash_auto", "mode": "fast"}, "config.engine.tuning.mode"},
		{"gain_below_min", map[string]any{"source": "splash_auto", "gain_pct": -100.1}, "config.engine.tuning.gain_pct"},
		{"gain_above_max", map[string]any{"source": "splash_auto", "gain_pct": 10000.1}, "config.engine.tuning.gain_pct"},
		{"gain_nan", map[string]any{"source": "splash_auto", "gain_pct": math.NaN()}, "config.engine.tuning.gain_pct"},
		{"gain_inf", map[string]any{"source": "splash_auto", "gain_pct": math.Inf(1)}, "config.engine.tuning.gain_pct"},
		{"gain_string", map[string]any{"source": "splash_auto", "gain_pct": "18.4"}, "config.engine.tuning.gain_pct"},
		{"splash_prompt_cache", map[string]any{"prompt_cache": "disabled"}, "config.engine.tuning.prompt_cache"},
		{"splash_llama_key", map[string]any{"flash_attention": "on"}, "config.engine.tuning"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := splashCfg(tc.tuning)
			if err := ValidateRuntimeConfig(cfg); err == nil {
				t.Fatalf("ValidateRuntimeConfig(%s) succeeded, want error", tc.name)
			}
			var gotCE *evidence.ContractError
			if err := validateTuning(cfg["engine"].(map[string]any)); !errors.As(err, &gotCE) || gotCE.Field != tc.wantField {
				t.Fatalf("validateTuning(%s) err = %v, want ContractError on %q", tc.name, err, tc.wantField)
			}
		})
	}

	// Engine without TuningSpec or AutoTuneSpec support rejects provenance.
	ninferCfg := sampleLocalDirectoryConfig("ninfer", "cuda")
	ninferCfg["model"].(map[string]any)["kind"], ninferCfg["model"].(map[string]any)["local_path"] = "ninfer", "/tmp/model.ninfer"
	ninferCfg["engine"].(map[string]any)["tuning"] = map[string]any{"source": "manual"}
	if err := validateTuning(ninferCfg["engine"].(map[string]any)); !errors.As(err, &ce) || ce.Field != "config.engine.tuning" {
		t.Fatalf("ninfer provenance err = %v, want config.engine.tuning ContractError", err)
	}
}
