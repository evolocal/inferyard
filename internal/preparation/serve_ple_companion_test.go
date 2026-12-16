package preparation

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestPrepareServePlanInjectsAndValidatesPLECompanion(t *testing.T) {
	tmp := t.TempDir()
	modelDir := filepath.Join(tmp, "model-fable5")
	mainPath := writeTestGGUF(t, filepath.Join(modelDir, "Fable-Q4_K_M.gguf"), 911,
		ggufKV{"general.name", "Fable-5-Coding"},
		ggufKV{"general.architecture", "qwen4exp"},
		ggufKV{"qwen4exp.block_count", uint32(41)},
		ggufKV{"qwen4exp.context_length", uint32(1048576)},
		ggufKV{"tokenizer.chat_template", "{{ messages }}"},
	)
	plePath := writeTestGGUF(t, filepath.Join(modelDir, "Qwen4-PLE-Q8_0.gguf"), 1,
		ggufKV{"general.architecture", "qwen4exp"},
		ggufKV{"qwen4exp.block_count", uint32(41)},
	)
	srcRaw, _ := json.Marshal(map[string]any{
		"definition": "remote_model_source.v3",
		"path":       "Fable-Q4_K_M.gguf",
		"companions": []map[string]any{
			{"role": "ple", "path": "Qwen4-PLE-Q8_0.gguf"},
		},
	})
	writeBytes(t, filepath.Join(modelDir, "source.json"), srcRaw, 0o644)

	exe := writeBytes(t, filepath.Join(tmp, "bin", "llama-server"), []byte("bin"), 0o755)
	writeBytes(t, filepath.Join(tmp, "bin", "libggml-base.dylib"), []byte("d"), 0o644)
	writeBytes(t, filepath.Join(tmp, "bin", "libggml-metal.dylib"), []byte("d"), 0o644)

	resolvedPLE, _ := filepath.EvalSymlinks(plePath)
	if resolvedPLE == "" {
		resolvedPLE = plePath
	}

	// 1. Community llama-cpp serve plan injects --ple <resolvedPLE>.
	plan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: mainPath, EnginePath: exe, ContextSize: 32768,
		OutDir: filepath.Join(tmp, "out-comm"), System: "Darwin", DarwinNoMetal: BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("PrepareServePlan community with PLE failed: %v", err)
	}
	argv, _ := plan["argv"].([]string)
	idx := slices.Index(argv, "--ple")
	if idx < 0 || idx+1 >= len(argv) || argv[idx+1] != resolvedPLE {
		t.Fatalf("community argv missing --ple %q: %v", resolvedPLE, argv)
	}

	// 2. Local installation llama-cpp serve plan also injects --ple <resolvedPLE>.
	instPath := filepath.Join(tmp, "inst", "installation.json")
	instRaw, _ := json.Marshal(map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            "llama-cpp",
		"executable":        exe,
		"working_directory": filepath.Dir(exe),
		"environment":       map[string]string{},
	})
	writeBytes(t, instPath, instRaw, 0o600)
	localPlan, err := PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: mainPath, InstallationPath: instPath, ContextSize: 32768,
		OutDir: filepath.Join(tmp, "out-local"), System: "Darwin", DarwinNoMetal: BoolPtr(false),
	})
	if err != nil {
		t.Fatalf("PrepareServePlan installation with PLE failed: %v", err)
	}
	localArgv, _ := localPlan["argv"].([]string)
	lidx := slices.Index(localArgv, "--ple")
	if lidx < 0 || lidx+1 >= len(localArgv) || localArgv[lidx+1] != resolvedPLE {
		t.Fatalf("local installation argv missing --ple %q: %v", resolvedPLE, localArgv)
	}

	// 3. Explicit --ple override via MergeExtraServiceFlags replaces auto-injected --ple without duplicating.
	merged := MergeExtraServiceFlags("llama-cpp", localArgv[1:], []string{"--ple", "/custom/override-ple.gguf"})
	pleCount := 0
	for i, tok := range merged {
		if tok == "--ple" {
			pleCount++
			if i+1 >= len(merged) || merged[i+1] != "/custom/override-ple.gguf" {
				t.Fatalf("unexpected merged --ple value in %v", merged)
			}
		}
	}
	if pleCount != 1 {
		t.Fatalf("expected exactly 1 --ple flag after override, got %d in %v", pleCount, merged)
	}

	// 4. Missing declared PLE companion blocks PrepareServePlan with ple_companion_missing.
	if err := os.Remove(plePath); err != nil {
		t.Fatal(err)
	}
	_, err = PrepareServePlan(context.Background(), ServePrepareOptions{
		ModelPath: mainPath, EnginePath: exe, ContextSize: 32768,
		OutDir: filepath.Join(tmp, "out-missing"), System: "Darwin", DarwinNoMetal: BoolPtr(false),
	})
	assertPrepReason(t, err, "ple_companion_missing")
}
