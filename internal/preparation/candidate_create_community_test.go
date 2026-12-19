package preparation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
)

func TestCandidateCreateCommunityContextSpeedAndWindowsReceipt(t *testing.T) {
	tmp := t.TempDir()
	gguf := candTestGGUFWithTemplate(t, filepath.Join(tmp, "qwen3-64k.gguf"), "Qwen3-64K", 131072)
	llamaExe := candTestLlamaBin(t, filepath.Join(tmp, "llama"))
	results := filepath.Join(tmp, "results")

	mockDarwinHW := func(_ context.Context, diskPath string) (map[string]any, error) {
		return map[string]any{
			"platform": "Darwin", "apple_silicon": true, "logical_cpus": int64(8),
			"memory_available_bytes": int64(32 * 1024 * 1024 * 1024),
			"disk_free_bytes":        int64(100 * 1024 * 1024 * 1024), "disk_path": diskPath,
			"gpu": map[string]any{"devices": []any{map[string]any{"name": "Apple M3", "metal_supported": true}}},
		}, nil
	}
	mockVer := func(_ context.Context, _ string, _ time.Duration) (string, string, error) {
		return "version: 10743 (adfffbe41)\n", "", nil
	}

	// Darwin arm64 direct context-speed candidate (Studio context_speed.go shape).
	csOut := filepath.Join(tmp, "cand-cs")
	csRes, err := CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536),
		Model: gguf, Engine: llamaExe, Bundle: "zh-context-speed",
		Results: results, Out: csOut,
		System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: mockDarwinHW, VersionProbe: mockVer,
	})
	if err != nil {
		t.Fatalf("CreateCommunityCandidate context-speed failed: %v", err)
	}
	desc := csRes["description"].(map[string]any)
	if desc["definition"] != "engine-description.v1" {
		t.Fatalf("expected engine-description.v1, got %v", desc["definition"])
	}
	if _, err := os.Stat(filepath.Join(csOut, "engine-sha256.json")); err != nil {
		t.Fatalf("expected engine-sha256.json on Darwin: %v", err)
	}
	cfg, err := config.LoadConfig(filepath.Join(csOut, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig context-speed: %v", err)
	}
	if cfg["conditions"].(map[string]any)["context_size"] != int64(65536) ||
		cfg["generation"].(map[string]any)["max_tokens"] != int64(256) ||
		cfg["generation"].(map[string]any)["reasoning_mode"] != "off" {
		t.Fatalf("unexpected context-speed config: cond=%+v gen=%+v", cfg["conditions"], cfg["generation"])
	}

	// Context-speed rejects reasoning on and insufficient model context_length.
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536), ReasoningMode: "on",
		Model: gguf, Engine: llamaExe, Bundle: "zh-context-speed",
		Results: results, Out: filepath.Join(tmp, "cand-cs-on"),
		System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: mockDarwinHW, VersionProbe: mockVer,
	})
	candRequirePrepReason(t, err, "invalid_input")

	smallGGUF := candTestGGUFWithTemplate(t, filepath.Join(tmp, "small.gguf"), "Small", 8192)
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536),
		Model: smallGGUF, Engine: llamaExe, Bundle: "zh-context-speed",
		Results: results, Out: filepath.Join(tmp, "cand-cs-small"),
		System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: mockDarwinHW, VersionProbe: mockVer,
	})
	candRequirePrepReason(t, err, "model_context_unsupported")

	// Windows x64 community candidate with --runtime-receipt.
	recPath := makeTestRuntimeReceipt(t, filepath.Join(tmp, "win-rt"), "prism-b10743-adfffbe-win-cpu-x64")
	winOut := filepath.Join(tmp, "cand-win")
	winRes, err := CreateCommunityCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536),
		Model: gguf, RuntimeReceipt: recPath, Bundle: "zh-context-speed",
		Results: results, Out: winOut,
		System: "Windows", Arch: "x64",
		VersionProbe: mockVer,
		HardwareProbe: func(_ context.Context, diskPath string) (map[string]any, error) {
			return map[string]any{
				"platform": "Windows", "logical_cpus": int64(8),
				"memory_available_bytes": int64(32 * 1024 * 1024 * 1024),
				"disk_free_bytes":        int64(100 * 1024 * 1024 * 1024), "disk_path": diskPath,
				"gpu": map[string]any{"devices": []any{}},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("CreateCommunityCandidate Windows receipt failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(winOut, "engine-sha256.json")); !os.IsNotExist(err) {
		t.Fatalf("Windows candidate should reference receipt manifest, not write local engine-sha256.json")
	}
	rawPrep, err := os.ReadFile(filepath.Join(winOut, "preparation.json"))
	if err != nil {
		t.Fatalf("read win preparation.json: %v", err)
	}
	parsedPrep, err := canonicaljson.ParseStrict(rawPrep)
	if err != nil {
		t.Fatalf("parse win preparation.json: %v", err)
	}
	if parsedPrep.(map[string]any)["kind"] != "config_candidate.v1" || winRes["mode"] != "cpu" {
		t.Fatalf("unexpected win prep/result: %+v", winRes)
	}
}

func TestCandidateCreateCommunityWorkspaceAndModelSourceParity(t *testing.T) {
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		t.Skip("community workspace parity requires Darwin/arm64")
	}
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "ws")
	if _, err := provisioning.InitWorkspace(context.Background(), provisioning.InitWorkspaceOptions{
		OutDir: ws, Bundles: []string{"zh-smoke"},
	}); err != nil {
		t.Fatalf("InitWorkspace: %v", err)
	}
	gguf := candTestGGUFWithTemplate(t, filepath.Join(tmp, "models", "qwen3-ws.gguf"), "Qwen3-WS", 32768)
	ggufID, err := config.HashFile(context.Background(), gguf, "")
	if err != nil {
		t.Fatalf("HashFile gguf: %v", err)
	}
	mockDarwinHW := func(_ context.Context, diskPath string) (map[string]any, error) {
		return map[string]any{
			"platform": "Darwin", "apple_silicon": true, "logical_cpus": int64(8),
			"memory_available_bytes": int64(32 * 1024 * 1024 * 1024),
			"disk_free_bytes":        int64(100 * 1024 * 1024 * 1024), "disk_path": diskPath,
			"gpu": map[string]any{"devices": []any{map[string]any{"name": "Apple M3", "metal_supported": true}}},
		}, nil
	}
	hw, err := mockDarwinHW(context.Background(), ws)
	if err != nil {
		t.Fatalf("mockDarwinHW: %v", err)
	}
	models, err := platforms.DiscoverModels(context.Background(), nil, gguf)
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	rec := platforms.Recommend(hw, models, false)
	if rec["status"] != "recommended" {
		t.Fatalf("expected deterministic preflight recommended, got %+v", rec)
	}
	writeJSONFixture(t, filepath.Join(ws, "preflight", "run-1", "device-preflight.json"), map[string]any{
		"kind":           platforms.PreflightKind,
		"hardware":       hw,
		"models":         models,
		"recommendation": rec,
		"platform_capabilities": map[string]any{
			"device_inspection": true, "live_single_run": true, "live_experiments": true, "metal_backend_verified": false,
		},
	})
	srcRecord := writeJSONFixture(t, filepath.Join(tmp, "source.json"), map[string]any{
		"definition":   provisioning.ModelSourceDefinitionV3,
		"parser":       provisioning.ModelSourceParser,
		"platform":     "huggingface",
		"repository":   "Qwen/Qwen3-Test",
		"revision":     "0123456789abcdef0123456789abcdef01234567",
		"path":         "qwen3-ws.gguf",
		"bytes":        ggufID.Size,
		"sha256":       ggufID.SHA256,
		"retrieved_at": "2026-01-02T03:04:05Z",
	})
	llamaExe := candTestLlamaBin(t, filepath.Join(tmp, "engines", "ws-llama"))
	candVerifyCreateContract(t, "community-workspace-source", CreateCandidateOptions{
		Workspace:         ws,
		Bundle:            "zh-smoke",
		Engine:            llamaExe,
		Out:               filepath.Join(ws, "candidates", "ws-cand"),
		ModelSourceRecord: srcRecord,
		Port:              IntPtr(48929),
		EnvSnapshot:       candStubEnv,
		HardwareProbe:     mockDarwinHW,
	}, false)

	// Tampered model-source size rejected with model_source_metadata_mismatch.
	badSrc := writeJSONFixture(t, filepath.Join(tmp, "bad-source.json"), map[string]any{
		"definition":   provisioning.ModelSourceDefinitionV3,
		"parser":       provisioning.ModelSourceParser,
		"platform":     "huggingface",
		"repository":   "Qwen/Qwen3-Test",
		"revision":     "0123456789abcdef0123456789abcdef01234567",
		"path":         "qwen3-ws.gguf",
		"bytes":        ggufID.Size + 1,
		"sha256":       ggufID.SHA256,
		"retrieved_at": "2026-01-02T03:04:05Z",
	})
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Workspace:         ws,
		Bundle:            "zh-smoke",
		Engine:            llamaExe,
		Out:               filepath.Join(ws, "candidates", "ws-bad"),
		ModelSourceRecord: badSrc,
		EnvSnapshot:       candStubEnv,
		HardwareProbe:     mockDarwinHW,
	})
	candRequirePrepReason(t, err, "model_source_metadata_mismatch")
}

func TestCandidateCreateCommunityContextSpeedBlocksTightMemoryAt64K(t *testing.T) {
	tmp := t.TempDir()
	gguf := writeTestGGUF(t, filepath.Join(tmp, "llama-1b.gguf"), 64,
		ggufKV{"general.name", "Llama-3.2-1B-Instruct"},
		ggufKV{"general.architecture", "llama"},
		ggufKV{"general.file_type", uint32(15)},
		ggufKV{"llama.context_length", uint32(131072)},
		ggufKV{"llama.block_count", uint32(16)},
		ggufKV{"llama.attention.head_count", uint32(32)},
		ggufKV{"llama.attention.head_count_kv", uint32(8)},
		ggufKV{"llama.attention.key_length", uint32(64)},
		ggufKV{"tokenizer.chat_template", "{% for m in messages %}{{ m.content }}{% endfor %}"},
	)
	// Sparse-extend to ~770 MiB (real Llama-3.2-1B-Q4_K_M size): 8K needs ~1.37 GiB, 64K needs ~3.12 GiB.
	if err := os.Truncate(gguf, 807_694_464); err != nil {
		t.Fatalf("Truncate sparse gguf: %v", err)
	}
	llamaExe := candTestLlamaBin(t, filepath.Join(tmp, "llama"))
	results := filepath.Join(tmp, "results")

	hwWithAvail := func(avail int64) func(context.Context, string) (map[string]any, error) {
		return func(_ context.Context, diskPath string) (map[string]any, error) {
			return map[string]any{
				"platform": "Darwin", "apple_silicon": true, "logical_cpus": int64(8),
				"memory_total_bytes":     int64(8 * platforms.GIB),
				"memory_available_bytes": avail,
				"disk_free_bytes":        int64(100 * platforms.GIB), "disk_path": diskPath,
				"gpu": map[string]any{"devices": []any{map[string]any{"name": "Apple M2", "metal_supported": true}}},
			}, nil
		}
	}
	mockVer := func(_ context.Context, _ string, _ time.Duration) (string, string, error) {
		return "version: 10743 (adfffbe41)\n", "", nil
	}

	// 2.50 GiB available fits 8K default preflight, but MUST be blocked when creating a 64K context-speed candidate.
	tightAvail := 25 * platforms.GIB / 10
	models, err := platforms.DiscoverModels(context.Background(), nil, gguf)
	if err != nil {
		t.Fatalf("DiscoverModels: %v", err)
	}
	hwTight, _ := hwWithAvail(tightAvail)(context.Background(), results)
	if rec8k := platforms.Recommend(hwTight, models, false); rec8k["status"] != "recommended" {
		t.Fatalf("expected 8K default recommendation to fit 2.50 GiB, got %+v", rec8k)
	}
	if rec64k := platforms.RecommendWithContext(hwTight, models, false, 65536); rec64k["status"] != "blocked" || rec64k["reason"] != "insufficient_host_memory" {
		t.Fatalf("expected 64K recommendation to block at 2.50 GiB, got %+v", rec64k)
	}
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536),
		Model: gguf, Engine: llamaExe, Bundle: "zh-context-speed",
		Results: results, Out: filepath.Join(tmp, "cand-64k-tight"),
		System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: hwWithAvail(tightAvail), VersionProbe: mockVer,
	})
	candRequirePrepReason(t, err, "insufficient_host_memory")

	// With sufficient headroom (4.50 GiB > 3.12 GiB), 64K recommendation succeeds.
	roomyAvail := 45 * platforms.GIB / 10
	hwRoomy, _ := hwWithAvail(roomyAvail)(context.Background(), results)
	if rec64kOK := platforms.RecommendWithContext(hwRoomy, models, false, 65536); rec64kOK["status"] != "recommended" {
		t.Fatalf("expected 64K recommendation to fit 4.50 GiB, got %+v", rec64kOK)
	}

	writePreflight := func(name string, hw map[string]any, ms []map[string]any) string {
		rec := platforms.Recommend(hw, ms, false)
		return writeJSONFixture(t, filepath.Join(tmp, name), map[string]any{
			"details": map[string]any{
				"hardware":       hw,
				"models":         ms,
				"recommendation": rec,
			},
		})
	}

	// Preflight file path on Darwin Metal propagates insufficient_host_memory (not generic device_preflight_blocked).
	darwinTightPreflight := writePreflight("darwin-tight-preflight.json", hwTight, models)
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536),
		Preflight: darwinTightPreflight, Engine: llamaExe, Bundle: "zh-context-speed",
		Results: results, Out: filepath.Join(tmp, "cand-64k-preflight-darwin-tight"),
		System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: hwWithAvail(tightAvail), VersionProbe: mockVer,
	})
	candRequirePrepReason(t, err, "insufficient_host_memory")

	// Darwin fresh re-check (4.50 GiB in preflight, 2.50 GiB live) also propagates insufficient_host_memory.
	darwinRoomyPreflight := writePreflight("darwin-roomy-preflight.json", hwRoomy, models)
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536),
		Preflight: darwinRoomyPreflight, Engine: llamaExe, Bundle: "zh-context-speed",
		Results: results, Out: filepath.Join(tmp, "cand-64k-preflight-darwin-fresh-drop"),
		System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: hwWithAvail(tightAvail), VersionProbe: mockVer,
	})
	candRequirePrepReason(t, err, "insufficient_host_memory")

	// With 4.50 GiB both in preflight and live, 64K candidate creation succeeds with valid config.
	roomyOut := filepath.Join(tmp, "cand-64k-preflight-darwin-ok")
	if _, err := CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536),
		Preflight: darwinRoomyPreflight, Engine: llamaExe, Bundle: "zh-context-speed",
		Results: results, Out: roomyOut,
		System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: hwWithAvail(roomyAvail), VersionProbe: mockVer,
	}); err != nil {
		t.Fatalf("expected 64K roomy preflight candidate to succeed, got %v", err)
	}
	roomyCfg, err := config.LoadConfig(filepath.Join(roomyOut, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig roomy 64K: %v", err)
	}
	if roomyCfg["conditions"].(map[string]any)["context_size"] != int64(65536) {
		t.Fatalf("expected context_size 65536, got %+v", roomyCfg["conditions"])
	}

	// Windows CUDA preflight file path on tight 2.50 GiB RAM propagates insufficient_host_memory.
	winReceipt := makeTestRuntimeReceipt(t, filepath.Join(tmp, "win-cuda-rt"), "prism-b10743-adfffbe-win-cuda-12.4-x64")
	winHWTight := map[string]any{
		"platform": "Windows", "logical_cpus": int64(8),
		"memory_total_bytes":     int64(16 * platforms.GIB),
		"memory_available_bytes": tightAvail,
		"disk_free_bytes":        int64(100 * platforms.GIB), "disk_path": results,
		"gpu": map[string]any{"devices": []any{map[string]any{
			"index": int64(0), "vendor": "nvidia", "name": "RTX 4070",
			"memory_total_bytes": int64(12 * platforms.GIB),
			"memory_free_bytes":  int64(10 * platforms.GIB),
		}}},
	}
	winTightPreflight := writePreflight("win-tight-preflight.json", winHWTight, models)
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536),
		Preflight: winTightPreflight, RuntimeReceipt: winReceipt, Bundle: "zh-context-speed",
		Results: results, Out: filepath.Join(tmp, "cand-64k-preflight-win-tight"),
		System: "Windows", Arch: "x64",
		EnvSnapshot: candStubEnv, VersionProbe: mockVer,
	})
	candRequirePrepReason(t, err, "insufficient_host_memory")

	// Model context capacity check MUST run before target-context memory estimation:
	// an 8K-max model requesting 64K under tight 2.50 GiB RAM returns model_context_unsupported with details.
	gguf8K := writeTestGGUF(t, filepath.Join(tmp, "smol-8k.gguf"), 64,
		ggufKV{"general.name", "SmolLM2-135M"},
		ggufKV{"general.architecture", "llama"},
		ggufKV{"general.file_type", uint32(15)},
		ggufKV{"llama.context_length", uint32(8192)},
		ggufKV{"llama.block_count", uint32(30)},
		ggufKV{"llama.attention.head_count", uint32(9)},
		ggufKV{"llama.attention.head_count_kv", uint32(3)},
		ggufKV{"llama.attention.key_length", uint32(64)},
		ggufKV{"tokenizer.chat_template", "{% for m in messages %}{{ m.content }}{% endfor %}"},
	)
	if err := os.Truncate(gguf8K, 105_454_144); err != nil {
		t.Fatalf("Truncate 8K gguf: %v", err)
	}
	models8K, err := platforms.DiscoverModels(context.Background(), nil, gguf8K)
	if err != nil {
		t.Fatalf("DiscoverModels 8K: %v", err)
	}
	assertModelCtxUnsupported := func(label string, gotErr error) {
		t.Helper()
		var pe *provisioning.PreparationError
		if !errors.As(gotErr, &pe) || pe.Reason != "model_context_unsupported" {
			t.Fatalf("%s: expected model_context_unsupported, got %v", label, gotErr)
		}
		if pe.Details["max_context_size"] != int64(8192) || pe.Details["requested_context_size"] != int64(65536) {
			t.Fatalf("%s: expected max=8192 requested=65536, got details=%+v", label, pe.Details)
		}
	}
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536),
		Model: gguf8K, Engine: llamaExe, Bundle: "zh-context-speed",
		Results: results, Out: filepath.Join(tmp, "cand-8k-model-64k-direct"),
		System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: hwWithAvail(tightAvail), VersionProbe: mockVer,
	})
	assertModelCtxUnsupported("direct --model", err)

	preflight8K := writePreflight("darwin-8k-tight-preflight.json", hwTight, models8K)
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(65536),
		Preflight: preflight8K, Engine: llamaExe, Bundle: "zh-context-speed",
		Results: results, Out: filepath.Join(tmp, "cand-8k-model-64k-preflight"),
		System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: hwWithAvail(tightAvail), VersionProbe: mockVer,
	})
	assertModelCtxUnsupported("--preflight", err)

	// Unsupported context-speed tier returns context_unsupported before memory preflight.
	_, err = CreateCandidate(context.Background(), CreateCandidateOptions{
		Profile: "context-speed", ContextSize: IntPtr(12345),
		Model: gguf, Engine: llamaExe, Bundle: "zh-context-speed",
		Results: results, Out: filepath.Join(tmp, "cand-invalid-tier"),
		System: "Darwin", Arch: "arm64",
		EnvSnapshot: candStubEnv, HardwareProbe: hwWithAvail(tightAvail), VersionProbe: mockVer,
	})
	candRequirePrepReason(t, err, "context_unsupported")
}

func TestCandidateCreateLocalStrataLiveAdoption(t *testing.T) {
	tmp := t.TempDir()
	strataRoot := filepath.Join(tmp, "strata-v0.2.26")
	strataPy, strataExe, termDir := makeStrataVersionedLayout(t, strataRoot, hostTestSystem())
	strataRootReal, _ := evidence.ResolvePathStrict(strataRoot)
	strataPyReal, _ := evidence.ResolvePathStrict(strataPy)
	strataExeReal, _ := evidence.ResolvePathStrict(strataExe)
	termDirReal, _ := evidence.ResolvePathStrict(termDir)
	strataInst := writeTestInstallation(
		t, filepath.Join(strataRoot, "installation.json"), "strata", strataPy, strataRootReal,
		[]string{filepath.Join(strataRootReal, "terminal", "engine"), filepath.Join(termDirReal, "serve")},
		"", nil,
	)
	packDir := filepath.Join(tmp, "pack")
	packDirReal, _ := evidence.ResolvePath(packDir)
	writeJSONFixture(t, filepath.Join(packDir, "config.json"), map[string]any{"max_position_embeddings": 16384})
	writeJSONFixture(t, filepath.Join(packDir, "tokenizer_config.json"), map[string]any{"chat_template": "ok"})
	liveCfg := writeJSONFixture(t, filepath.Join(packDir, "strata-live.json"), map[string]any{
		"exe": strataExeReal, "cwd": strataRootReal, "model_name": "Strata-Live",
		"args": []string{"--pack", packDirReal, "--max-context", "12288"},
	})
	liveCfgReal, _ := evidence.ResolvePathStrict(liveCfg)
	serverPy := filepath.Join(termDirReal, "serve", "server.py")
	out := filepath.Join(tmp, "cand-strata-adopt")
	_, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: strataInst, Model: liveCfgReal, Results: filepath.Join(tmp, "results"),
		Bundle: "zh-smoke", Out: out, ServicePID: IntPtr(5151), EnvSnapshot: candStubEnv,
		ProcessProbe: func(pid int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{
				PID: pid, Executable: strataPyReal, CWD: strataRootReal, SameUser: true,
				Argv: []string{strataPyReal, serverPy, "--engine", "strata", "--config", liveCfgReal, "--host", "127.0.0.1", "--port", "48857"},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("Strata live adoption failed: %v", err)
	}
	cfg, err := config.LoadConfig(filepath.Join(out, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig strata adopted: %v", err)
	}
	if cfg["conditions"].(map[string]any)["context_size"] != int64(12288) ||
		cfg["engine"].(map[string]any)["served_model"] != "Strata-Live" {
		t.Fatalf("unexpected strata adopted config: cond=%+v eng=%+v", cfg["conditions"], cfg["engine"])
	}

	// Mismatched model asset in live --config rejected with local_engine_model_argument_mismatch.
	otherPack := filepath.Join(tmp, "other-pack")
	writeJSONFixture(t, filepath.Join(otherPack, "tokenizer_config.json"), map[string]any{"chat_template": "ok"})
	otherCfg := writeJSONFixture(t, filepath.Join(otherPack, "strata-other.json"), map[string]any{
		"exe": strataExeReal, "cwd": strataRootReal, "model_name": "Other",
		"args": []string{"--pack", otherPack, "--max-context", "8192"},
	})
	_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: strataInst, Model: liveCfg, Results: filepath.Join(tmp, "results"),
		Bundle: "zh-smoke", Out: filepath.Join(tmp, "cand-strata-bad"), ServicePID: IntPtr(5152),
		ProcessProbe: func(pid int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{
				PID: pid, Executable: strataPyReal, CWD: strataRootReal, SameUser: true,
				Argv: []string{strataPyReal, serverPy, "--engine", "strata", "--config", otherCfg},
			}, nil
		},
	})
	candRequirePrepReason(t, err, "local_engine_model_argument_mismatch")
}
