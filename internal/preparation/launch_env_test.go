package preparation

import (
	"slices"
	"testing"
)

func TestFastStartEnvDefaultsAndApply(t *testing.T) {
	llama := FastStartEnvDefaults("llama-cpp")
	if llama["LLAMA_ARG_FIT"] != "off" || len(llama) != 1 {
		t.Fatalf("llama-cpp defaults = %#v", llama)
	}
	for _, fam := range []string{"mlx-lm", "omlx", "polystrata", "strata", "polystrata-server", "  MLX-LM "} {
		got := FastStartEnvDefaults(fam)
		if got["HF_HUB_OFFLINE"] != "1" || got["TRANSFORMERS_OFFLINE"] != "1" || got["HF_HUB_DISABLE_TELEMETRY"] != "1" {
			t.Fatalf("FastStartEnvDefaults(%q) = %#v", fam, got)
		}
		if _, hasVLLM := got["VLLM_NO_USAGE_STATS"]; hasVLLM {
			t.Fatalf("FastStartEnvDefaults(%q) should not set VLLM_NO_USAGE_STATS", fam)
		}
	}
	vllm := FastStartEnvDefaults("vllm")
	if vllm["VLLM_NO_USAGE_STATS"] != "1" || vllm["HF_HUB_OFFLINE"] != "1" || vllm["TRANSFORMERS_OFFLINE"] != "1" || vllm["HF_HUB_DISABLE_TELEMETRY"] != "1" {
		t.Fatalf("vllm defaults = %#v", vllm)
	}
	for _, unknown := range []string{"", "   ", "ninfer", "custom"} {
		if got := FastStartEnvDefaults(unknown); got != nil {
			t.Fatalf("FastStartEnvDefaults(%q) = %#v, want nil", unknown, got)
		}
	}

	// Nil map allocation for known family; nil preserved for unknown family.
	if got := ApplyFastStartEnvDefaults("ninfer", nil); got != nil {
		t.Fatalf("ApplyFastStartEnvDefaults(ninfer, nil) = %#v, want nil", got)
	}
	allocated := ApplyFastStartEnvDefaults("llama-cpp", nil)
	if allocated["LLAMA_ARG_FIT"] != "off" {
		t.Fatalf("ApplyFastStartEnvDefaults(llama-cpp, nil) = %#v", allocated)
	}

	// Existing non-blank overrides win; blank values are filled.
	env := map[string]string{
		"HF_HUB_OFFLINE":       "0",
		"TRANSFORMERS_OFFLINE": "   ",
		"VLLM_NO_USAGE_STATS":  "0",
		"CUSTOM_KEY":           "keep",
	}
	applied := ApplyFastStartEnvDefaults("vllm", env)
	if applied["HF_HUB_OFFLINE"] != "0" {
		t.Fatalf("explicit HF_HUB_OFFLINE override overwritten: %#v", applied)
	}
	if applied["VLLM_NO_USAGE_STATS"] != "0" {
		t.Fatalf("explicit VLLM_NO_USAGE_STATS override overwritten: %#v", applied)
	}
	if applied["TRANSFORMERS_OFFLINE"] != "1" {
		t.Fatalf("blank TRANSFORMERS_OFFLINE should be filled: %#v", applied)
	}
	if applied["HF_HUB_DISABLE_TELEMETRY"] != "1" {
		t.Fatalf("missing HF_HUB_DISABLE_TELEMETRY should be filled: %#v", applied)
	}
	if applied["CUSTOM_KEY"] != "keep" {
		t.Fatalf("unrelated key mutated: %#v", applied)
	}

	// Windows case-insensitive matching must preserve lowercase explicit overrides
	// and fill blank mixed-case keys in place without duplicate conflicting entries.
	winMap := applyFastStartEnvDefaultsMode("vllm", map[string]string{
		"hf_hub_offline":       "0",
		"transformers_offline": "  ",
		"vllm_no_usage_stats":  "0",
	}, true)
	if winMap["hf_hub_offline"] != "0" {
		t.Fatalf("windows lowercase hf_hub_offline overwritten: %#v", winMap)
	}
	if _, dup := winMap["HF_HUB_OFFLINE"]; dup {
		t.Fatalf("windows duplicate HF_HUB_OFFLINE appended alongside hf_hub_offline: %#v", winMap)
	}
	if winMap["transformers_offline"] != "1" {
		t.Fatalf("windows blank transformers_offline should be filled in place: %#v", winMap)
	}
	if _, dup := winMap["TRANSFORMERS_OFFLINE"]; dup {
		t.Fatalf("windows duplicate TRANSFORMERS_OFFLINE appended: %#v", winMap)
	}
	if winMap["vllm_no_usage_stats"] != "0" {
		t.Fatalf("windows lowercase vllm_no_usage_stats overwritten: %#v", winMap)
	}
	if winMap["HF_HUB_DISABLE_TELEMETRY"] != "1" {
		t.Fatalf("windows missing HF_HUB_DISABLE_TELEMETRY should be added: %#v", winMap)
	}

	winSlice, changed := applyFastStartEnvSliceMode("llama-cpp", []string{"PATH=/bin", "llama_arg_fit=on"}, true)
	if changed || len(winSlice) != 2 {
		t.Fatalf("windows lowercase llama_arg_fit=on should not change env slice: changed=%v slice=%v", changed, winSlice)
	}
	winBlankSlice, changed := applyFastStartEnvSliceMode("llama-cpp", []string{"PATH=/bin", "llama_arg_fit=  "}, true)
	if !changed || len(winBlankSlice) != 2 || winBlankSlice[1] != "llama_arg_fit=off" {
		t.Fatalf("windows blank llama_arg_fit should fill in place: changed=%v slice=%v", changed, winBlankSlice)
	}
}

func TestBuildLocalLaunchSpecFastStartFlags(t *testing.T) {
	// vLLM on Darwin enables --enforce-eager for both standalone and formal runs.
	for _, standalone := range []bool{false, true} {
		spec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
			Installation: map[string]any{"family": "vllm", "executable": "/venv/bin/python3", "working_directory": "/venv"},
			ModelPath:    "/models/qwen",
			ServedModel:  "qwen",
			ContextSize:  4096,
			Port:         48857,
			System:       "Darwin",
			Backend:      "metal",
			Standalone:   standalone,
		})
		if err != nil {
			t.Fatalf("vllm Darwin standalone=%v: %v", standalone, err)
		}
		if !slices.Contains(spec.StartupArgs, "--enforce-eager") {
			t.Fatalf("expected --enforce-eager on Darwin (standalone=%v), got %v", standalone, spec.StartupArgs)
		}
	}

	// vLLM on Linux/Windows GPU keeps default without --enforce-eager; CPU keeps --enforce-eager.
	for _, sys := range []string{"Linux", "Windows"} {
		specGPU, err := BuildLocalLaunchSpec(LocalLaunchOptions{
			Installation: map[string]any{"family": "vllm", "executable": "/venv/bin/python3", "working_directory": "/venv"},
			ModelPath:    "/models/qwen",
			ServedModel:  "qwen",
			ContextSize:  4096,
			Port:         48857,
			System:       sys,
			Backend:      "cuda",
		})
		if err != nil {
			t.Fatalf("vllm %s cuda: %v", sys, err)
		}
		if slices.Contains(specGPU.StartupArgs, "--enforce-eager") {
			t.Fatalf("unexpected --enforce-eager on %s cuda: %v", sys, specGPU.StartupArgs)
		}
	}
	specCPU, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": "vllm", "executable": "/venv/bin/python3", "working_directory": "/venv"},
		ModelPath:    "/models/qwen",
		ServedModel:  "qwen",
		ContextSize:  4096,
		Port:         48857,
		System:       "Linux",
		Backend:      "cpu",
	})
	if err != nil {
		t.Fatalf("vllm Linux cpu: %v", err)
	}
	if !slices.Contains(specCPU.StartupArgs, "--enforce-eager") {
		t.Fatalf("expected --enforce-eager on Linux cpu: %v", specCPU.StartupArgs)
	}

	// oMLX includes --no-hf-cache when launched with explicit --model-dir.
	for _, tc := range []struct {
		exe        string
		standalone bool
	}{
		{"/opt/omlx/bin/omlx", true},
		{"/opt/omlx/bin/omlx", false},
		{"/opt/omlx/venv/bin/python3", false},
	} {
		spec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
			Installation: map[string]any{"family": "omlx", "executable": tc.exe, "working_directory": "/opt/omlx"},
			ModelPath:    "/models/mlx-qwen",
			ServedModel:  "qwen",
			ContextSize:  4096,
			Port:         48857,
			System:       "Darwin",
			Standalone:   tc.standalone,
		})
		if err != nil {
			t.Fatalf("omlx exe=%s standalone=%v: %v", tc.exe, tc.standalone, err)
		}
		if !slices.Contains(spec.StartupArgs, "--no-hf-cache") {
			t.Fatalf("expected --no-hf-cache in omlx args: %v", spec.StartupArgs)
		}
		mdIdx := slices.Index(spec.StartupArgs, "--model-dir")
		if mdIdx < 0 || mdIdx+1 >= len(spec.StartupArgs) || spec.StartupArgs[mdIdx+1] != "/models/mlx-qwen" {
			t.Fatalf("unexpected --model-dir position in omlx args: %v", spec.StartupArgs)
		}
	}

	// llama-cpp must NOT inject --fit into argv (handled via LLAMA_ARG_FIT env).
	llamaSpec, err := BuildLocalLaunchSpec(LocalLaunchOptions{
		Installation: map[string]any{"family": "llama-cpp", "executable": "/bin/llama-server", "working_directory": "/bin"},
		ModelPath:    "/models/qwen.gguf",
		ServedModel:  "qwen",
		ContextSize:  4096,
		Port:         48857,
		System:       "Darwin",
	})
	if err != nil {
		t.Fatalf("llama-cpp launch spec: %v", err)
	}
	if slices.Contains(llamaSpec.StartupArgs, "--fit") {
		t.Fatalf("llama-cpp argv must not contain --fit: %v", llamaSpec.StartupArgs)
	}
}
