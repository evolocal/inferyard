package preparation

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestSanitizeExtraArgs(t *testing.T) {
	cleaned, err := SanitizeExtraArgs([]string{" --flash-attn ", "-b", "512"})
	if err != nil || !slices.Equal(cleaned, []string{"--flash-attn", "-b", "512"}) {
		t.Fatalf("SanitizeExtraArgs valid = %v, %v", cleaned, err)
	}

	for _, badHost := range [][]string{
		{"--host", "0.0.0.0"},
		{"--host", "::1"},
		{"--host", "localhost"},
		{"-H=0.0.0.0"},
		{"--host"},
	} {
		if _, err := SanitizeExtraArgs(badHost); err == nil || err.Error() != "engine_host_not_loopback" {
			t.Fatalf("SanitizeExtraArgs(%v) err = %v, want engine_host_not_loopback", badHost, err)
		}
	}
	// Allowed with LANAccess=true.
	if got, err := SanitizeExtraArgsWithLAN([]string{"--host", "0.0.0.0"}, true); err != nil || len(got) != 2 {
		t.Fatalf("SanitizeExtraArgsWithLAN(true) = %v, %v", got, err)
	}

	for _, badCred := range [][]string{
		{"--api-key=secret"},
		{"--hf-token", "hf_123"},
		{"-hft", "hf_123"},
		{"--password", "pw"},
		{"--proxy=http://user:pass@example.com:8080"},
		{"sk-live-1234"},
	} {
		if _, err := SanitizeExtraArgs(badCred); err == nil || err.Error() != "engine_credentials_forbidden" {
			t.Fatalf("SanitizeExtraArgs(%v) err = %v, want engine_credentials_forbidden", badCred, err)
		}
	}

	for _, badArg := range [][]string{
		{"--port", "9999"},
		{"-c", "4096"},
		{"--max-model-len=8192"},
		{""},
		{"  "},
		{"foo\nbar"},
		make([]string, 33),
	} {
		if _, err := SanitizeExtraArgs(badArg); err == nil || err.Error() != "invalid_extra_args" {
			t.Fatalf("SanitizeExtraArgs(%v) err = %v, want invalid_extra_args", badArg, err)
		}
	}

	if DisplayCommand([]string{"llama-server", "--api-key=secret"}) != nil {
		t.Fatal("DisplayCommand should return nil for credential args")
	}
	if got := DisplayCommand([]string{"llama-server", "--metrics"}); !slices.Equal(got, []string{"llama-server", "--metrics"}) {
		t.Fatalf("DisplayCommand clean = %v", got)
	}
}

func TestApplyServiceParamsLlamaAndPolystrataAndMerge(t *testing.T) {
	tmp := t.TempDir()

	// 1. llama-cpp with gpu_layers, threads, extra_args, and lan_access.
	basePlan := map[string]any{
		"family":   "llama-cpp",
		"endpoint": "http://127.0.0.1:48857",
		"argv":     []any{"llama-server", "--host", "127.0.0.1", "-ngl", "0", "-t", "4"},
	}
	applied, err := ApplyServiceParams(basePlan, tmp, ServiceApplyParams{
		LANAccess: true,
		GPULayers: IntPtr(-1),
		Threads:   IntPtr(8),
		ExtraArgs: []string{"--flash-attn"},
	})
	if err != nil {
		t.Fatalf("ApplyServiceParams llama-cpp: %v", err)
	}
	if applied["endpoint"] != "http://0.0.0.0:48857" {
		t.Fatalf("endpoint = %v, want http://0.0.0.0:48857", applied["endpoint"])
	}
	argv := applied["argv"].([]string)
	if idx := slices.Index(argv, "--host"); idx < 0 || argv[idx+1] != "0.0.0.0" {
		t.Fatalf("expected --host 0.0.0.0 in %v", argv)
	}
	if idx := slices.Index(argv, "--n-gpu-layers"); idx < 0 || argv[idx+1] != "-1" {
		t.Fatalf("expected --n-gpu-layers -1 in %v", argv)
	}
	if idx := slices.Index(argv, "--threads"); idx < 0 || argv[idx+1] != "8" {
		t.Fatalf("expected --threads 8 in %v", argv)
	}
	if !slices.Contains(argv, "--flash-attn") {
		t.Fatalf("expected --flash-attn in %v", argv)
	}

	// 2. polystrata and strata lan_access rewrite polystrata-lan-config.json and --host.
	for _, fam := range []string{"polystrata", "strata"} {
		famDir := filepath.Join(tmp, "lan-"+fam)
		if err := os.MkdirAll(famDir, 0o755); err != nil {
			t.Fatal(err)
		}
		psCfg := writeJSONFixture(t, filepath.Join(famDir, "strata-serve.json"), map[string]any{
			"exe": "/bin/strata-poly", "model_name": "m", "host": "127.0.0.1",
		})
		psPlan := map[string]any{
			"family":   fam,
			"endpoint": "http://127.0.0.1:48858",
			"argv":     []string{"/venv/bin/python", "/poly/serve/server.py", "--engine", "strata", "--config", psCfg, "--host", "127.0.0.1", "--port", "48858"},
		}
		psApplied, err := ApplyServiceParams(psPlan, famDir, ServiceApplyParams{LANAccess: true})
		if err != nil {
			t.Fatalf("ApplyServiceParams %s: %v", fam, err)
		}
		if psApplied["endpoint"] != "http://0.0.0.0:48858" {
			t.Fatalf("%s endpoint = %v", fam, psApplied["endpoint"])
		}
		psArgv := psApplied["argv"].([]string)
		cfgIdx := slices.Index(psArgv, "--config")
		wantLAN := filepath.Join(famDir, "polystrata-lan-config.json")
		if cfgIdx < 0 || psArgv[cfgIdx+1] != wantLAN {
			t.Fatalf("%s expected --config %s in %v", fam, wantLAN, psArgv)
		}
		rawLAN, err := os.ReadFile(wantLAN)
		if err != nil {
			t.Fatalf("%s read %s: %v", fam, wantLAN, err)
		}
		var lanDoc map[string]any
		if err := json.Unmarshal(rawLAN, &lanDoc); err != nil || lanDoc["host"] != "0.0.0.0" {
			t.Fatalf("%s unexpected lan config: %s err=%v", fam, string(rawLAN), err)
		}
		if hIdx := slices.Index(psArgv, "--host"); hIdx < 0 || psArgv[hIdx+1] != "0.0.0.0" {
			t.Fatalf("%s expected --host 0.0.0.0 in %v", fam, psArgv)
		}
	}

	// 3. omlx bare --no-cache must not consume following flag.
	merged := MergeExtraServiceFlags(
		"omlx",
		[]string{"omlx", "serve", "--model-dir", "/models/qwen"},
		[]string{"--no-cache", "--memory-guard-gb", "32", "--hot-cache-max-size=16GB"},
	)
	wantMerged := []string{
		"omlx", "serve", "--model-dir", "/models/qwen",
		"--memory-guard-gb", "32", "--hot-cache-max-size", "16GB", "--no-cache",
	}
	if !slices.Equal(merged, wantMerged) {
		t.Fatalf("MergeExtraServiceFlags omlx = %v, want %v", merged, wantMerged)
	}

	// 4. PrepareServicePlan resolves directory containing llama-server binary.
	engDir := filepath.Join(tmp, "prepared-engine")
	writeBytes(t, filepath.Join(engDir, "engine", "llama-server"), []byte("bin"), 0o755)
	model := writeTestGGUF(t, filepath.Join(tmp, "m.gguf"), 12,
		ggufKV{"general.name", "M"},
		ggufKV{"general.architecture", "qwen3"},
		ggufKV{"qwen3.context_length", uint32(16384)},
		ggufKV{"qwen3.block_count", uint32(8)},
	)
	svcDir := filepath.Join(tmp, "svc-1")
	_ = os.MkdirAll(svcDir, 0o755)
	svcPlan, err := PrepareServicePlan(context.Background(), map[string]any{
		"model_path": model, "engine_path": engDir, "context_size": 4096,
	}, svcDir, 49001)
	if err != nil {
		t.Fatalf("PrepareServicePlan: %v", err)
	}
	if svcPlan["endpoint"] != "http://127.0.0.1:49001" || svcPlan["family"] != "llama-cpp" {
		t.Fatalf("unexpected PrepareServicePlan result: %+v", svcPlan)
	}
}
