package preparation

import (
	"context"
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
