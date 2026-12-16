package preparation

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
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

func TestCandidateCreateConsumesAcquiredPLEBundleAndContextSpeed(t *testing.T) {
	tmp := t.TempDir()
	// Build minimal valid GGUF payloads so provisioning.AcquireModel produces an authentic v3 gguf_bundle.
	stageDir := filepath.Join(tmp, "stage")
	mainStage := writeTestGGUF(t, filepath.Join(stageDir, "Fable-Q4_K_M.gguf"), 911,
		ggufKV{"general.name", "Fable-5-Coding"},
		ggufKV{"general.architecture", "qwen4exp"},
		ggufKV{"qwen4exp.block_count", uint32(41)},
		ggufKV{"qwen4exp.context_length", uint32(131072)},
		ggufKV{"tokenizer.chat_template", "{{ messages }}"},
	)
	pleStage := writeTestGGUF(t, filepath.Join(stageDir, "Qwen4-PLE-Q8_0.gguf"), 1,
		ggufKV{"general.architecture", "qwen4exp"},
		ggufKV{"qwen4exp.block_count", uint32(41)},
	)
	mainBytes, err := os.ReadFile(mainStage)
	if err != nil {
		t.Fatal(err)
	}
	pleBytes, err := os.ReadFile(pleStage)
	if err != nil {
		t.Fatal(err)
	}
	shaHex := func(b []byte) string {
		s := sha256.Sum256(b)
		return hex.EncodeToString(s[:])
	}
	revMain := strings.Repeat("a", 40)
	revPLE := strings.Repeat("b", 40)
	pleSize := int64(len(pleBytes))
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/fable/resolve/" + revMain + "/Fable-Q4_K_M.gguf":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(mainBytes)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(mainBytes)
			}
		case "/org/ple/resolve/" + revPLE + "/Qwen4-PLE-Q8_0.gguf":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(pleBytes)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(pleBytes)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := provisioning.NewHTTPClientWithTransport("", 10*time.Second, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	modelOut := filepath.Join(tmp, "acquired-fable")
	acq, err := provisioning.AcquireModel(context.Background(), provisioning.ModelAcquireOptions{
		Source:         fmt.Sprintf("https://huggingface.co/org/fable/blob/%s/Fable-Q4_K_M.gguf", revMain),
		OutDir:         modelOut,
		RequirePinned:  true,
		ExpectedSHA256: shaHex(mainBytes),
		Companions: []provisioning.ModelCompanionSpec{{
			Role:           "ple",
			Filename:       "Qwen4-PLE-Q8_0.gguf",
			SourceURL:      fmt.Sprintf("https://huggingface.co/org/ple/blob/%s/Qwen4-PLE-Q8_0.gguf", revPLE),
			ExpectedSize:   &pleSize,
			ExpectedSHA256: shaHex(pleBytes),
		}},
		HFEndpoint: srv.URL,
		Client:     client,
	})
	if err != nil {
		t.Fatalf("AcquireModel bundle failed: %v", err)
	}
	modelPath, _ := acq["model"].(string)
	sourceRecord, _ := acq["source_record"].(string)
	llamaExe := candTestLlamaBin(t, filepath.Join(tmp, "llama"))
	results := filepath.Join(tmp, "results")

	mockDarwinHW := func(_ context.Context, diskPath string) (map[string]any, error) {
		return map[string]any{
			"platform": "Darwin", "apple_silicon": true, "logical_cpus": int64(12),
			"memory_available_bytes": int64(64 * 1024 * 1024 * 1024),
			"disk_free_bytes":        int64(200 * 1024 * 1024 * 1024), "disk_path": diskPath,
			"gpu": map[string]any{"devices": []any{map[string]any{"name": "Apple M5 Pro", "metal_supported": true}}},
		}, nil
	}
	mockVer := func(_ context.Context, _ string, _ time.Duration) (string, string, error) {
		return "version: 13171 (deadbeef)\n", "", nil
	}

	// 1. Standard zh-smoke community candidate accepts acquired gguf_bundle source_record.
	smokeOut := filepath.Join(tmp, "cand-smoke")
	if _, err := CreateCommunityCandidate(context.Background(), CreateCandidateOptions{
		Model: modelPath, ModelSourceRecord: sourceRecord, Engine: llamaExe, Bundle: "zh-smoke",
		Results: results, Out: smokeOut, System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: mockDarwinHW, VersionProbe: mockVer,
	}); err != nil {
		t.Fatalf("CreateCommunityCandidate zh-smoke with gguf_bundle source_record failed: %v", err)
	}

	// 2. Context-speed candidate accepts acquired gguf_bundle source_record AND auto-injected --ple.
	csOut := filepath.Join(tmp, "cand-cs")
	if _, err := CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536),
		Model: modelPath, ModelSourceRecord: sourceRecord, Engine: llamaExe, Bundle: "zh-context-speed",
		Results: results, Out: csOut, System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: mockDarwinHW, VersionProbe: mockVer,
	}); err != nil {
		t.Fatalf("CreateCandidate context-speed with gguf_bundle + --ple failed: %v", err)
	}
	csCfg, err := config.LoadConfig(filepath.Join(csOut, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig context-speed: %v", err)
	}
	rawArgs, _ := csCfg["engine"].(map[string]any)["startup_args"].([]any)
	var startupArgs []string
	for _, a := range rawArgs {
		if s, ok := a.(string); ok {
			startupArgs = append(startupArgs, s)
		}
	}
	resolvedPLE := config.ResolveModelCompanions(modelPath).PLEPaths[0]
	pleIdx := slices.Index(startupArgs, "--ple")
	if pleIdx < 0 || pleIdx+1 >= len(startupArgs) || startupArgs[pleIdx+1] != resolvedPLE {
		t.Fatalf("context-speed startup_args missing --ple %q: %v", resolvedPLE, startupArgs)
	}

	bundleDoc, err := candLoadLocalBundle(filepath.Join(csOut, "zh-context-speed.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Valid untampered context-speed config with --ple passes candVerifyContextSpeedExperiment.
	if err := candVerifyContextSpeedExperiment(csCfg, bundleDoc); err != nil {
		t.Fatalf("valid context-speed config with --ple failed: %v", err)
	}
	// 3. Context-speed rejects tampered --ple path pointing at an undeclared file.
	bogusPLE := filepath.Join(tmp, "bogus.gguf")
	writeBytes(t, bogusPLE, pleBytes, 0o644)
	tamperedArgs := make([]any, len(rawArgs))
	copy(tamperedArgs, rawArgs)
	tamperedArgs[pleIdx+1] = bogusPLE
	csCfg["engine"].(map[string]any)["startup_args"] = tamperedArgs
	var ce *evidence.ContractError
	if err := candVerifyContextSpeedExperiment(csCfg, bundleDoc); !errors.As(err, &ce) || ce.Reason != "startup_recipe_mismatch" {
		t.Fatalf("tampered --ple expected startup_recipe_mismatch, got %v", err)
	}

	// 4. Tampered gguf_bundle source.json is rejected with model_source_metadata_mismatch.
	rawSrc, err := os.ReadFile(sourceRecord)
	if err != nil {
		t.Fatal(err)
	}
	var srcDoc map[string]any
	if err := json.Unmarshal(rawSrc, &srcDoc); err != nil {
		t.Fatal(err)
	}
	srcDoc["bytes"] = int64(1)
	badSrcBytes, _ := json.Marshal(srcDoc)
	badSrcPath := filepath.Join(tmp, "bad-source.json")
	writeBytes(t, badSrcPath, badSrcBytes, 0o644)
	_, err = CreateCommunityCandidate(context.Background(), CreateCandidateOptions{
		Model: modelPath, ModelSourceRecord: badSrcPath, Engine: llamaExe, Bundle: "zh-smoke",
		Results: results, Out: filepath.Join(tmp, "cand-bad-src"), System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: mockDarwinHW, VersionProbe: mockVer,
	})
	assertPrepReason(t, err, "model_source_metadata_mismatch")
}
