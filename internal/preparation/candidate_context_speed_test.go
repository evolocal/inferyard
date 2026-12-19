package preparation

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/config"
)

func writeContextSpeedTestGGUF(t *testing.T, p string, ctxLen uint32) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	writeStr := func(buf *bytes.Buffer, s string) {
		_ = binary.Write(buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	kvs := [][2]any{
		{"general.name", "Fake-Speed-GGUF"},
		{"general.architecture", "llama"},
		{"general.file_type", uint32(15)},
		{"llama.context_length", ctxLen},
		{"tokenizer.chat_template", "{{ messages }}"},
	}
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(12))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	for _, kv := range kvs {
		writeStr(&buf, kv[0].(string))
		switch v := kv[1].(type) {
		case string:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
			writeStr(&buf, v)
		case uint32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		}
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func countOptionOccurrences(args []string, names ...string) int {
	n := 0
	for _, a := range args {
		opt, _, _ := strings.Cut(a, "=")
		if slices.Contains(names, opt) {
			n++
		}
	}
	return n
}

func TestMergeAndValidateContextSpeedStartupArgs(t *testing.T) {
	baseArgs := []string{
		"-m", "/models/m.gguf",
		"-ngl", "99",
		"-t", "6",
		"-tb", "6",
		"-c", "65536",
		"-np", "1",
		"--host", "127.0.0.1",
		"--port", "48857",
		"--reasoning", "off",
		"--jinja",
		"--chat-template-kwargs", `{"enable_thinking":false}`,
		"--no-cache-prompt",
		"--no-cache-idle-slots",
		"--cache-ram", "0",
		"--slots",
	}

	merged, err := MergeContextSpeedStartupArgs(
		baseArgs,
		IntPtr(40),
		[]string{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-b", "1024", "-ub", "512", "--threads", "8", "--no-mmap", "--jinja"},
	)
	if err != nil {
		t.Fatalf("MergeContextSpeedStartupArgs: %v", err)
	}
	if countOptionOccurrences(merged, "--alias", "-a") != 0 {
		t.Fatalf("must never inject --alias, got %v", merged)
	}
	for _, check := range []struct {
		names []string
		want  string
	}{
		{[]string{"-ngl", "--gpu-layers", "--n-gpu-layers"}, "40"},
		{[]string{"-t", "--threads"}, "8"},
		{[]string{"-fa", "--flash-attn"}, "on"},
		{[]string{"-ctk", "--cache-type-k"}, "q8_0"},
		{[]string{"-ctv", "--cache-type-v"}, "q8_0"},
		{[]string{"-b", "--batch-size"}, "1024"},
		{[]string{"-ub", "--ubatch-size"}, "512"},
	} {
		if cnt := countOptionOccurrences(merged, check.names...); cnt != 1 {
			t.Fatalf("expected exactly 1 occurrence of %v, got %d in %v", check.names, cnt, merged)
		}
		if got, ok := startupOptionValue(merged, check.names); !ok || got != check.want {
			t.Fatalf("option %v = %q (ok=%v), want %q", check.names, got, ok, check.want)
		}
	}
	if countOptionOccurrences(merged, "--jinja") != 1 || countOptionOccurrences(merged, "--no-mmap") != 1 {
		t.Fatalf("boolean flags duplicated or missing in %v", merged)
	}
	if err := ValidateContextSpeedStartupArgs(merged, 65536, "metal"); err != nil {
		t.Fatalf("ValidateContextSpeedStartupArgs failed: %v", err)
	}

	// Alias inline overrides & gpu_layers=-1 mapping.
	mergedAlias, err := MergeContextSpeedStartupArgs(
		baseArgs,
		IntPtr(-1),
		[]string{"--flash-attn=on", "--cache-type-k=q8_0", "--cache-type-v=q8_0", "--batch-size=2048"},
	)
	if err != nil {
		t.Fatalf("MergeContextSpeedStartupArgs alias: %v", err)
	}
	if got, _ := startupOptionValue(mergedAlias, []string{"-ngl"}); got != "999" {
		t.Fatalf("expected gpu_layers=-1 -> -ngl 999, got %q", got)
	}
	if err := ValidateContextSpeedStartupArgs(mergedAlias, 65536, "metal"); err != nil {
		t.Fatalf("ValidateContextSpeedStartupArgs alias failed: %v", err)
	}
}

func TestValidateContextSpeedVariantArgsRejectsInvalidAndDuplicates(t *testing.T) {
	validCases := [][]string{
		{},
		{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-b", "1024"},
		{"--batch-size=1024", "--ubatch-size=512", "--no-mmap", "--mlock", "--metrics"},
		{"--device", "CUDA0", "--log-verbosity", "4"},
		{"-ngl", "0", "-t", "4", "-tb", "8"},
	}
	for _, args := range validCases {
		if err := ValidateContextSpeedVariantArgs(args); err != nil {
			t.Fatalf("expected valid variant args %v, got err=%v", args, err)
		}
	}

	invalidCases := []struct {
		name string
		args []string
	}{
		{"alias", []string{"--alias", "foo"}},
		{"reasoning_on", []string{"--reasoning", "on"}},
		{"reasoning_off", []string{"--reasoning", "off"}},
		{"parallel", []string{"-np", "2"}},
		{"ctx_size", []string{"-c", "65536"}},
		{"model", []string{"-m", "/other.gguf"}},
		{"cache_ram", []string{"--cache-ram", "1024"}},
		{"non_whitelist", []string{"--spec-type", "draft-mtp"}},
		{"short_lv_not_whitelisted", []string{"-lv", "4"}},
		{"bad_log_verbosity", []string{"--log-verbosity", "3"}},
		{"dup_valued", []string{"-fa", "on", "-fa", "off"}},
		{"dup_alias", []string{"-b", "512", "--batch-size", "1024"}},
		{"dup_bool", []string{"--no-mmap", "--no-mmap"}},
		{"missing_value", []string{"-b"}},
		{"flag_as_value", []string{"-b", "--no-mmap"}},
		{"bad_cuda_device", []string{"--device", "GPU0"}},
		{"cpu_with_cuda_device", []string{"-ngl", "0", "--device", "CUDA0"}},
		{"bad_ple_ext", []string{"--ple", "/tmp/bad.bin"}},
		{"zero_threads", []string{"-t", "0"}},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateContextSpeedVariantArgs(tc.args); err == nil {
				t.Fatalf("expected error for %s (%v), got nil", tc.name, tc.args)
			}
		})
	}
}

func TestCreateContextSpeedCandidatePlatformsAndMerging(t *testing.T) {
	tmp := t.TempDir()
	modelPath := writeContextSpeedTestGGUF(t, filepath.Join(tmp, "models", "test-262k.gguf"), 262144)
	smallModel := writeContextSpeedTestGGUF(t, filepath.Join(tmp, "models", "small-32k.gguf"), 32768)

	fakeVer := func(context.Context, string, time.Duration) (string, string, error) {
		return "version: 13171 (abcdef1)", "", nil
	}
	fakeEnv := func(context.Context) (map[string]any, error) {
		return map[string]any{"profile": "balanced", "ac_online": true, "governor": "powersave"}, nil
	}
	fakeHW := func(context.Context, string) (map[string]any, error) {
		return map[string]any{
			"platform": "Darwin", "logical_cpus": int64(12),
			"memory_total_bytes": int64(64) << 30, "mem_available_bytes": int64(48) << 30,
		}, nil
	}

	t.Run("darwin arm64 metal merges extra_args without alias", func(t *testing.T) {
		binDir := filepath.Join(tmp, "eng-mac")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		binPath := filepath.Join(binDir, "llama-server")
		if err := os.WriteFile(binPath, []byte("fake-mac-bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(binDir, "libggml-metal.dylib"), []byte("fake-metal"), 0o644); err != nil {
			t.Fatal(err)
		}

		res, err := CreateContextSpeedCandidate(context.Background(), ContextSpeedCandidateOptions{
			EnginePath:    binPath,
			ModelPath:     modelPath,
			ContextSize:   65536,
			Port:          48860,
			OutDir:        filepath.Join(tmp, "out-mac"),
			ResultsDir:    filepath.Join(tmp, "res-mac"),
			ExtraArgs:     []string{"-fa", "on", "-ctk", "q8_0", "-ctv", "q8_0", "-b", "1024", "-t", "8"},
			System:        "Darwin",
			Arch:          "arm64",
			DarwinNoMetal: BoolPtr(false),
			EnvSnapshot:   fakeEnv,
			HardwareProbe: fakeHW,
			VersionProbe:  fakeVer,
		})
		if err != nil {
			t.Fatalf("CreateContextSpeedCandidate darwin: %v", err)
		}
		if res.Backend != "metal" {
			t.Fatalf("expected metal backend, got %q", res.Backend)
		}
		if countOptionOccurrences(res.StartupArgs, "--alias", "-a") != 0 {
			t.Fatalf("unexpected --alias in %v", res.StartupArgs)
		}
		loaded, err := config.LoadConfigWithBundle(res.CandidatePath)
		if err != nil {
			t.Fatalf("LoadConfigWithBundle: %v", err)
		}
		eng := loaded.Config["engine"].(map[string]any)
		if eng["adapter"] != PrismLlamaServerAdapter || eng["release"] != "b13171-abcdef1" {
			t.Fatalf("unexpected engine config: %+v", eng)
		}
		cond := loaded.Config["conditions"].(map[string]any)
		if cond["threads"] != int64(8) || cond["context_size"] != int64(65536) {
			t.Fatalf("expected reconciled threads=8 & ctx=65536, got %+v", cond)
		}
	})

	t.Run("darwin arm64 without metal falls back to cpu backend", func(t *testing.T) {
		binDir := filepath.Join(tmp, "eng-mac-vm")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		binPath := filepath.Join(binDir, "llama-server")
		if err := os.WriteFile(binPath, []byte("fake-mac-bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(binDir, "libggml-metal.dylib"), []byte("fake-metal"), 0o644); err != nil {
			t.Fatal(err)
		}

		res, err := CreateContextSpeedCandidate(context.Background(), ContextSpeedCandidateOptions{
			EnginePath:    binPath,
			ModelPath:     modelPath,
			ContextSize:   65536,
			Port:          48860,
			OutDir:        filepath.Join(tmp, "out-mac-vm"),
			ResultsDir:    filepath.Join(tmp, "res-mac-vm"),
			System:        "Darwin",
			Arch:          "arm64",
			DarwinNoMetal: BoolPtr(true),
			EnvSnapshot:   fakeEnv,
			HardwareProbe: fakeHW,
			VersionProbe:  fakeVer,
		})
		if err != nil {
			t.Fatalf("CreateContextSpeedCandidate darwin without metal: %v", err)
		}
		if res.Backend != "cpu" {
			t.Fatalf("expected cpu backend when DarwinNoMetal=true, got %q", res.Backend)
		}
	})

	t.Run("linux x64 gpu_layers=0 reconciles cpu backend and strips auto --device", func(t *testing.T) {
		binDir := filepath.Join(tmp, "eng-linux")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		binPath := filepath.Join(binDir, "llama-server")
		if err := os.WriteFile(binPath, []byte("fake-linux-bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		instPath := filepath.Join(binDir, "installation.json")
		rawInst, _ := json.Marshal(map[string]any{"family": "llama-cpp", "executable": binPath})
		if err := os.WriteFile(instPath, rawInst, 0o644); err != nil {
			t.Fatal(err)
		}

		res, err := CreateContextSpeedCandidate(context.Background(), ContextSpeedCandidateOptions{
			EnginePath:  instPath,
			ModelPath:   modelPath,
			ContextSize: 131072,
			Port:        48861,
			OutDir:      filepath.Join(tmp, "out-linux"),
			ResultsDir:  filepath.Join(tmp, "res-linux"),
			GPULayers:   IntPtr(0),
			ExtraArgs:   []string{"--no-mmap"},
			System:      "Linux",
			Arch:        "x64",
			EnvSnapshot: fakeEnv,
			NVIDIAProbe: func(context.Context) map[string]any { return map[string]any{"status": "observed"} },
			VersionProbe: fakeVer,
		})
		if err != nil {
			t.Fatalf("CreateContextSpeedCandidate linux: %v", err)
		}
		if res.Backend != "cpu" {
			t.Fatalf("expected gpu_layers=0 to reconcile backend=cpu, got %q", res.Backend)
		}
		if countOptionOccurrences(res.StartupArgs, "--device") != 0 {
			t.Fatalf("expected auto --device stripped for cpu backend, got %v", res.StartupArgs)
		}
		if err := ValidateContextSpeedStartupArgs(res.StartupArgs, 131072, res.Backend); err != nil {
			t.Fatalf("ValidateContextSpeedStartupArgs linux: %v", err)
		}
	})

	t.Run("windows x64 and model capacity rejection", func(t *testing.T) {
		binDir := filepath.Join(tmp, "eng-win")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		binPath := filepath.Join(binDir, "llama-server.exe")
		if err := os.WriteFile(binPath, []byte("fake-win-bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		res, err := CreateContextSpeedCandidate(context.Background(), ContextSpeedCandidateOptions{
			EnginePath:   binPath,
			ModelPath:    modelPath,
			ContextSize:  262144,
			Port:         48862,
			OutDir:       filepath.Join(tmp, "out-win"),
			ResultsDir:   filepath.Join(tmp, "res-win"),
			ExtraArgs:    []string{"-b", "2048", "--no-mmap"},
			System:       "Windows",
			Arch:         "x64",
			EnvSnapshot:  fakeEnv,
			NVIDIAProbe:  func(context.Context) map[string]any { return map[string]any{"status": "unavailable"} },
			VersionProbe: fakeVer,
		})
		if err != nil {
			t.Fatalf("CreateContextSpeedCandidate windows: %v", err)
		}
		if res.Backend != "cpu" {
			t.Fatalf("expected cpu fallback on windows without nvidia, got %q", res.Backend)
		}

		if _, err := CreateContextSpeedCandidate(context.Background(), ContextSpeedCandidateOptions{
			EnginePath:   binPath,
			ModelPath:    smallModel,
			ContextSize:  65536,
			Port:         48863,
			OutDir:       filepath.Join(tmp, "out-small"),
			ResultsDir:   filepath.Join(tmp, "res-small"),
			System:       "Windows",
			Arch:         "x64",
			EnvSnapshot:  fakeEnv,
			NVIDIAProbe:  func(context.Context) map[string]any { return map[string]any{"status": "unavailable"} },
			VersionProbe: fakeVer,
		}); err == nil {
			t.Fatal("expected model_context_unsupported for 32K model on 64K context-speed")
		}
	})
}
