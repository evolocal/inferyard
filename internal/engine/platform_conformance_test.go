package engine

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func assertAllDriversPlatformConformance(t *testing.T, drivers []Driver) {
	t.Helper()
	platformTargets := []struct {
		osKey   string
		system  string
		backend string
	}{
		{osKey: "darwin", system: "Darwin", backend: "metal"},
		{osKey: "linux", system: "Linux", backend: "cuda"},
		{osKey: "linux", system: "Linux", backend: "cpu"},
		{osKey: "windows", system: "Windows", backend: "cuda"},
	}
	coveredPairs := map[string]int{}
	for _, drv := range drivers {
		id := drv.ID()
		meta := drv.Meta()
		hw := drv.(HardwareSpecProvider).HardwareSpec()
		builder := drv.(LaunchArgBuilder)
		parser := drv.(StartupEvidenceParser)
		supportedCount := 0
		for _, target := range platformTargets {
			pairKey := target.osKey + "/" + target.backend
			supported := slices.Contains(meta.Platforms[target.osKey], target.backend)
			if hw.AppleSiliconOnly && supported && (target.osKey != "darwin" || target.backend != "metal") {
				t.Fatalf("driver %q declares AppleSiliconOnly but supports %s", id, pairKey)
			}
			if !supported {
				continue
			}
			supportedCount++
			coveredPairs[pairKey]++
			t.Run(fmt.Sprintf("matrix/%s/%s_%s", id, target.osKey, target.backend), func(t *testing.T) {
				assertPlatformLaunchConformance(t, id, drv, builder, parser, target.system, target.backend)
			})
		}
		if supportedCount == 0 {
			t.Fatalf("driver %q did not match any canonical OS/backend target in %+v", id, meta.Platforms)
		}
	}
	for _, target := range platformTargets {
		pairKey := target.osKey + "/" + target.backend
		if coveredPairs[pairKey] == 0 {
			t.Fatalf("no builtin driver covered canonical target %s", pairKey)
		}
	}
}

func assertPlatformLaunchConformance(
	t *testing.T,
	id string,
	drv Driver,
	builder LaunchArgBuilder,
	parser StartupEvidenceParser,
	system, backend string,
) {
	t.Helper()
	tmpDir := t.TempDir()
	cfgPath := ""
	if drv.Capabilities().RequiresRuntimeConfig {
		cfgPath = filepath.Join(tmpDir, "strata-model.json")
		raw := fmt.Sprintf(`{"exe":"/opt/bin/strata","args":["--max-context","16384","--parallel","2"],"backend":%q,"context":16384}`, backend)
		if err := os.WriteFile(cfgPath, []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := builder.BuildLaunchArgs(LaunchArgRequest{
			Executable:  "/opt/engines/" + id + "/bin/server",
			ModelPath:   filepath.Join(tmpDir, "model.gguf"),
			ServedModel: "test-model",
			ContextSize: 16384,
			NetworkArgs: []string{"--host", "127.0.0.1", "--port", "48857"},
			System:      system,
			Backend:     backend,
			Standalone:  true,
		}); err == nil {
			t.Fatalf("driver %q (%s/%s) expected error when RuntimeConfig is empty", id, system, backend)
		}
	}

	for _, standalone := range []bool{true, false} {
		mode := "formal"
		if standalone {
			mode = "standalone"
		}
		req := LaunchArgRequest{
			Executable:       "/opt/engines/" + id + "/bin/server",
			WorkingDirectory: tmpDir,
			ModelPath:        filepath.Join(tmpDir, "model.gguf"),
			ServedModel:      "test-model",
			ContextSize:      16384,
			NetworkArgs:      []string{"--host", "127.0.0.1", "--port", "48857"},
			System:           system,
			Backend:          backend,
			Standalone:       standalone,
			RuntimeConfig:    cfgPath,
			ServerScriptPath: filepath.Join(tmpDir, "serve", "server.py"),
		}
		args, err := builder.BuildLaunchArgs(req)
		if err != nil {
			t.Fatalf("driver %q (%s/%s %s) BuildLaunchArgs error: %v", id, system, backend, mode, err)
		}
		if !slices.Contains(args, "--host") || !slices.Contains(args, "48857") {
			t.Fatalf("driver %q (%s/%s %s) missing network args: %v", id, system, backend, mode, args)
		}
		assertDriverPlatformArgs(t, id, system, backend, standalone, args)

		requested := parser.ExtractRequestedParams(RequestedParamsInput{
			EngineConfig: map[string]any{"family": id, "polystrata_config_path": cfgPath},
			Args:         args,
			ExpectedCtx:  16384,
			HasCtx:       true,
		})
		if id != "omlx" && requested["context_size"] != "16384" {
			t.Fatalf("driver %q (%s/%s %s) context_size = %q, want 16384 (all=%+v)", id, system, backend, mode, requested["context_size"], requested)
		}
		if (id == "strata" || id == "polystrata") && requested["backend"] != strings.ToLower(backend) {
			t.Fatalf("driver %q (%s/%s %s) backend = %q, want %q", id, system, backend, mode, requested["backend"], backend)
		}
	}
}

func assertDriverPlatformArgs(t *testing.T, id, system, backend string, standalone bool, args []string) {
	t.Helper()
	switch id {
	case "llama-cpp":
		wantNGL := "99"
		if backend == "cpu" {
			wantNGL = "0"
		} else if standalone && system != "Darwin" {
			wantNGL = "auto"
		}
		idx := slices.Index(args, "-ngl")
		if idx < 0 || idx+1 >= len(args) || args[idx+1] != wantNGL {
			t.Fatalf("llama-cpp (%s/%s standalone=%v) -ngl mismatch: %v want %q", system, backend, standalone, args, wantNGL)
		}
		if standalone && !slices.Contains(args, "--jinja") {
			t.Fatalf("llama-cpp standalone missing --jinja: %v", args)
		}
		if !standalone && !slices.Contains(args, "--no-context-shift") {
			t.Fatalf("llama-cpp formal missing --no-context-shift: %v", args)
		}
	case "vllm":
		hasEager := slices.Contains(args, "--enforce-eager")
		wantEager := system == "Darwin" || backend == "cpu"
		if hasEager != wantEager {
			t.Fatalf("vllm (%s/%s) --enforce-eager=%v want %v: %v", system, backend, hasEager, wantEager, args)
		}
		wantUtil := "0.40"
		if standalone && backend != "cpu" {
			wantUtil = "0.85"
		}
		idx := slices.Index(args, "--gpu-memory-utilization")
		if idx < 0 || idx+1 >= len(args) || args[idx+1] != wantUtil {
			t.Fatalf("vllm (%s/%s standalone=%v) gpu util mismatch: %v want %q", system, backend, standalone, args, wantUtil)
		}
	case "ninfer":
		if !slices.Contains(args, "--max-context") || !slices.Contains(args, "--kv-dtype") {
			t.Fatalf("ninfer (%s/%s) missing required flags: %v", system, backend, args)
		}
	case "omlx":
		if !standalone && (!slices.Contains(args, "--headless") || !slices.Contains(args, "--no-cache")) {
			t.Fatalf("omlx formal missing --headless/--no-cache: %v", args)
		}
	case "splash":
		if !slices.Contains(args, "--strict-thinking") {
			t.Fatalf("splash (standalone=%v) missing --strict-thinking: %v", standalone, args)
		}
		if !standalone && !slices.Contains(args, "--no-webui") {
			t.Fatalf("splash formal missing --no-webui: %v", args)
		}
	}
}
