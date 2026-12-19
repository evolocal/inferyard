package core

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	iyconfig "inferyard/internal/config"
	"inferyard/studio/internal/inferyard"
)

func newNoCLICandidateService(t *testing.T, workspace string) *Service {
	t.Helper()
	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	mustWriteFile(t, settingsPath, []byte(fmt.Sprintf(`{"workspace_root": %q}`, workspace)), 0o600)
	return newTestService(t, Options{SettingsPath: settingsPath})
}

func TestDescribeCandidateErrorsAndEviction(t *testing.T) {
	workspace, err := canonical(t.TempDir())
	must(t, err)
	s := newNoCLICandidateService(t, workspace)

	// Invalid credential arg produces cli_blocked + invalid_input without leaking secret.
	credDir := filepath.Join(workspace, "candidates", "cred")
	exe, err := os.Executable()
	must(t, err)
	writeLegacyCandidateConfig(t, credDir, exe, []string{"--host", "127.0.0.1", "--port", "48857", "--api-key=super-secret"})
	_, apiErr := s.DescribeCandidate(context.Background(), credDir)
	if apiErr == nil || apiErr.Code != "cli_blocked" || !slices.Equal(apiErr.Limitations, []string{"invalid_input"}) ||
		apiErr.Details["field"] == "" || apiErr.Details["reason"] == "" || strings.Contains(fmt.Sprint(apiErr.Details), "super-secret") {
		t.Fatalf("unexpected credential contract error: %+v", apiErr)
	}

	// Tampered installation.json triggers PreflightError -> cli_blocked + identity_hash_mismatch and evicts cache.
	if _, _, err := iyconfig.CheckFamilyPlatform("llama-cpp"); err == nil {
		assets := prepareLocalQueueAssets(t, workspace, "llama-cpp")
		bundlePath := filepath.Join(workspace, "bundles", "zh-core.json")
		writeTestV3Bundle(t, bundlePath, "zh-core-v3")
		localPath := filepath.Join(workspace, "candidates", "tampered", "candidate.toml")
		body := fmt.Sprintf(
			localCandidateTOMLTemplate,
			assets.modelKind, assets.modelPath, assets.templatePath, assets.tplSHA,
			"llama-cpp", assets.backend, assets.runtimePath, assets.runtimeSHA,
			"", formatTOMLStringSlice([]string{"--host", "127.0.0.1", "--port", "48857"}), assets.workDir,
			"http://127.0.0.1:48857", bundlePath, filepath.Join(workspace, "results"),
		)
		mustWriteFile(t, localPath, []byte(body), 0o600)
		_, firstErr := s.DescribeCandidate(context.Background(), localPath)
		mustAPI(t, firstErr)

		mustWriteFile(t, assets.runtimePath, []byte(`{"tampered":true}`), 0o600)
		_, tamperErr := s.DescribeCandidate(context.Background(), localPath)
		if tamperErr == nil || tamperErr.Code != "cli_blocked" || !slices.Equal(tamperErr.Limitations, []string{"identity_hash_mismatch"}) {
			t.Fatalf("expected cli_blocked/identity_hash_mismatch, got %+v", tamperErr)
		}
		s.caches.mu.Lock()
		_, stillCached := s.caches.candidates[localPath]
		s.caches.mu.Unlock()
		if stillCached {
			t.Fatal("expected failed DescribeCandidate to evict cached entry")
		}
	}
}

func TestStartupCachedEvictsWhenLocalEngineExecutableOrModelRemoved(t *testing.T) {
	if _, _, err := iyconfig.CheckFamilyPlatform("llama-cpp"); err != nil {
		t.Skipf("llama-cpp not supported on host: %v", err)
	}

	writeLocalCand := func(t *testing.T, workspace, name string, assets localQueueAssets) string {
		t.Helper()
		bundlePath := filepath.Join(workspace, "bundles", "zh-core.json")
		writeTestV3Bundle(t, bundlePath, "zh-core-v3")
		localPath := filepath.Join(workspace, "candidates", name, "candidate.toml")
		body := fmt.Sprintf(
			localCandidateTOMLTemplate,
			assets.modelKind, assets.modelPath, assets.templatePath, assets.tplSHA,
			"llama-cpp", assets.backend, assets.runtimePath, assets.runtimeSHA,
			"", formatTOMLStringSlice([]string{"--host", "127.0.0.1", "--port", "48857"}), assets.workDir,
			"http://127.0.0.1:48857", bundlePath, filepath.Join(workspace, "results"),
		)
		mustWriteFile(t, localPath, []byte(body), 0o600)
		return localPath
	}

	t.Run("missing_engine_executable", func(t *testing.T) {
		workspace, err := canonical(t.TempDir())
		must(t, err)
		s := newNoCLICandidateService(t, workspace)
		assets := prepareLocalQueueAssets(t, workspace, "llama-cpp")
		candPath := writeLocalCand(t, workspace, "stale-engine", assets)

		startup, apiErr := s.StartupCached(candPath)
		mustAPI(t, apiErr)
		if startup.Path == "" {
			t.Fatalf("expected non-empty startup executable path, got %+v", startup)
		}
		s.caches.mu.Lock()
		_, cached := s.caches.candidates[candPath]
		s.caches.mu.Unlock()
		if !cached {
			t.Fatal("expected StartupCached to populate candidate cache before engine removal")
		}

		// Removing the local engine executable must invalidate StartupCached immediately.
		must(t, os.Remove(startup.Path))
		_, staleErr := s.StartupCached(candPath)
		if staleErr == nil || staleErr.Code != "cli_blocked" || !slices.Equal(staleErr.Limitations, []string{"local_engine_locator_missing"}) {
			t.Fatalf("expected cli_blocked/local_engine_locator_missing after engine removal, got %+v", staleErr)
		}
	})

	t.Run("missing_model_file", func(t *testing.T) {
		workspace, err := canonical(t.TempDir())
		must(t, err)
		s := newNoCLICandidateService(t, workspace)
		assets := prepareLocalQueueAssets(t, workspace, "llama-cpp")
		candPath := writeLocalCand(t, workspace, "stale-model", assets)

		_, apiErr := s.StartupCached(candPath)
		mustAPI(t, apiErr)
		s.caches.mu.Lock()
		_, cached := s.caches.candidates[candPath]
		s.caches.mu.Unlock()
		if !cached {
			t.Fatal("expected StartupCached to populate candidate cache before model removal")
		}

		must(t, os.Remove(assets.modelPath))
		_, staleErr := s.StartupCached(candPath)
		if staleErr == nil || staleErr.Code != "cli_blocked" || !slices.Equal(staleErr.Limitations, []string{"local_engine_model_unreadable"}) {
			t.Fatalf("expected cli_blocked/local_engine_model_unreadable after model removal, got %+v", staleErr)
		}
	})
}

func TestIncompleteRunErrorPreservesExitDiagnostics(t *testing.T) {
	task := RunTask{
		State: "done",
		Exit: &RunExit{
			ExitCode:     3,
			CliStatus:    ptr("stopped"),
			Completeness: ptr("incomplete"),
			StopReason:   ptr("memory_safety_threshold_reached"),
			Limitations:  []string{"memory_safety_threshold_reached"},
		},
	}
	err := IncompleteRunError(task)
	if err == nil || err.Code != "run_incomplete" {
		t.Fatalf("expected run_incomplete error, got %+v", err)
	}
	if !slices.Equal(err.Limitations, []string{"memory_safety_threshold_reached"}) {
		t.Fatalf("expected limitations preserved, got %+v", err.Limitations)
	}
	if err.Details["stop_reason"] != "memory_safety_threshold_reached" ||
		err.Details["exit_code"] != int64(3) ||
		err.Details["cli_status"] != "stopped" ||
		err.Details["completeness"] != "incomplete" {
		t.Fatalf("expected exit diagnostics in Details, got %+v", err.Details)
	}
}

func writeCoreQwen4TestGGUF(t *testing.T, p, name string, blocks uint32, nMTP uint32, tensors []string) string {
	t.Helper()
	var buf bytes.Buffer
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	type kv struct {
		k string
		v any
	}
	kvs := []kv{
		{"general.name", name},
		{"general.architecture", "qwen4exp"},
		{"qwen4exp.block_count", blocks},
		{"qwen4exp.expert_count", uint32(256)},
		{"qwen4exp.context_length", uint32(131072)},
		{"tokenizer.chat_template", "{% for m in messages %}{{ m.content }}{% endfor %}"},
	}
	if nMTP > 0 {
		kvs = append(kvs, kv{"qwen4exp.nextn_predict_layers", nMTP})
	}
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(tensors)))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	for _, item := range kvs {
		writeStr(item.k)
		switch v := item.v.(type) {
		case string:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
			writeStr(v)
		case uint32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
			_ = binary.Write(&buf, binary.LittleEndian, v)
		}
	}
	for i, tn := range tensors {
		writeStr(tn)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(1))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(4096))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(12))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(i*4096))
	}
	mustWriteFile(t, p, buf.Bytes(), 0o644)
	return p
}

func TestPrepareLocalCandidatesStrataQwen4GGUFAndMismatchGuard(t *testing.T) {
	if runtime.GOOS == "windows" {
		// Still exercise the pure-Go mismatch guard on Windows.
		desc := inferyard.CandidateDescription{
			Family: inferyard.StrataFamily,
			Assets: inferyard.CandidateAssets{
				Model:        inferyard.CandidateModelAsset{Path: `C:\other\arbitrary.gguf`},
				Installation: &inferyard.CandidateInstallationAsset{DeclarationSHA256: "abc"},
			},
		}
		if preparedCandidateMatches(desc, inferyard.StrataFamily, `C:\models\qwen4.gguf`, "abc") {
			t.Fatal("preparedCandidateMatches must reject arbitrary GGUF path on Strata")
		}
		return
	}

	workspace, err := canonical(t.TempDir())
	must(t, err)
	modelsRoot := filepath.Join(workspace, "models")
	enginesRoot := filepath.Join(workspace, "engines")
	strataRoot := filepath.Join(enginesRoot, "strata-v0.2.34")
	dataDir := filepath.Join(modelsRoot, "Strata-data")
	termDir := filepath.Join(strataRoot, "terminal", "0.1.84")
	must(t, os.MkdirAll(dataDir, 0o755))

	mustWriteFile(t, filepath.Join(termDir, "serve", "server.py"), []byte("# server\n"), 0o644)
	mustWriteFile(t, filepath.Join(termDir, "setup.py"), []byte("# setup\n"), 0o644)
	mustWriteFile(t, filepath.Join(termDir, "tools", "qwen4_split_gguf.py"), []byte("# split\n"), 0o644)
	mustWriteFile(t, filepath.Join(termDir, "tools", "iq_pack.py"), []byte("# pack\n"), 0o644)
	mustWriteFile(t, filepath.Join(strataRoot, ".venv", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)

	engSub, engBackend := "0.1.84-linux-x86_64-cuda", "cuda"
	if runtime.GOOS == "darwin" {
		engSub, engBackend = "0.1.84-macos-arm64-metal", "metal"
	}
	q4Dir := filepath.Join(strataRoot, "components", "shapes", "q4_lite", "engine", engSub)
	mustWriteFile(t, filepath.Join(q4Dir, "strata"), []byte("#!/bin/sh\nexit 0\n"), 0o755)
	mustWriteFile(t, filepath.Join(q4Dir, "BUILD.json"), []byte(fmt.Sprintf(`{"backend":%q}`+"\n", engBackend)), 0o644)

	trunkTensors := make([]string, 48)
	for i := range trunkTensors {
		trunkTensors[i] = fmt.Sprintf("blk.%d.attn_q.weight", i)
	}
	trunkFixture := writeCoreQwen4TestGGUF(t, filepath.Join(workspace, "fixture-trunk40.gguf"), "Qwen4-35B-A3B", 40, 0, trunkTensors)
	stubPy := filepath.Join(strataRoot, ".venv", "bin", "python")
	mustWriteFile(t, stubPy, []byte(fmt.Sprintf(`#!/bin/sh
set -eu
script="$1"; shift; out=""
while [ $# -gt 0 ]; do
  case "$1" in
    --out) out="$2"; shift 2 ;;
    *) shift ;;
  esac
done
case "$(basename "$script")" in
  qwen4_split_gguf.py) cp %q "$out" ;;
  iq_pack.py)
    mkdir -p "$out/tokenizer"
    printf '0\n' > "$out/native_experts.txt"
    printf '{}\n' > "$out/tokenizer/vocab.json"
    ;;
esac
`, trunkFixture)), 0o755)

	instPath := filepath.Join(strataRoot, "installation.json")
	instDoc, err := json.MarshalIndent(map[string]any{
		"schema_version": 3, "definition": "local-engine-installation.v1", "family": "strata",
		"executable": stubPy, "working_directory": strataRoot, "data_dir": dataDir,
		"runtime_roots": []string{q4Dir, filepath.Join(strataRoot, ".venv"), termDir},
		"environment":   map[string]string{"STRATA_COMPONENTS_DIR": filepath.Join(strataRoot, "components")},
	}, "", "  ")
	must(t, err)
	mustWriteFile(t, instPath, instDoc, 0o600)

	srcTensors := append([]string{"token_embd.weight", "per_layer_token_embd.weight"}, trunkTensors...)
	srcPath := writeCoreQwen4TestGGUF(t, filepath.Join(modelsRoot, "qwen4-ok", "Qwen4-35B-A3B-Q4_K_M.gguf"), "Qwen4-35B-A3B-Q4_K_M", 41, 1, srcTensors)
	otherPath := writeCoreQwen4TestGGUF(t, filepath.Join(modelsRoot, "qwen4-other", "Qwen4-35B-A3B-Other.gguf"), "Qwen4-35B-A3B-Other", 41, 1, srcTensors)

	must(t, os.MkdirAll(filepath.Join(workspace, "candidates"), 0o755))
	must(t, os.MkdirAll(filepath.Join(workspace, "results"), 0o755))
	writeTestV3Bundle(t, filepath.Join(workspace, "bundles", "zh-smoke.json"), "zh-smoke")

	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	settingsDoc, err := json.Marshal(map[string]any{
		"workspace_root":       workspace,
		"engine_installations": []string{instPath},
	})
	must(t, err)
	mustWriteFile(t, settingsPath, settingsDoc, 0o600)

	s := newTestService(t, Options{SettingsPath: settingsPath})
	wait(t, func() bool { return !s.Assets().AssetsRefreshing })
	mustAPI(t, s.Assets().AssetsError)
	reg := s.Registry()
	var modelName, engineName string
	for _, m := range reg.Models {
		if m.Path == srcPath {
			modelName = m.Name
		}
	}
	for _, e := range reg.Engines {
		if e.Family == inferyard.StrataFamily {
			engineName = e.Name
		}
	}
	if modelName == "" || engineName == "" {
		t.Fatalf("expected scanned Qwen4 GGUF and Strata engine, got models=%+v engines=%+v", reg.Models, reg.Engines)
	}

	runs, apiErr := s.PrepareLocalCandidates(context.Background(), LocalCandidateRequest{
		ModelName:  modelName,
		EngineName: engineName,
		Bundles:    []string{"zh-smoke"},
	})
	mustAPI(t, apiErr)
	if len(runs) != 1 || runs[0].Description == nil || filepath.Base(runs[0].Description.Assets.Model.Path) != "trunk40.gguf" {
		t.Fatalf("expected prepared Strata trunk40.gguf candidate, got %+v", runs)
	}
	// Mismatched source GGUF or arbitrary non-trunk GGUF must still be rejected.
	desc := *runs[0].Description
	if preparedCandidateMatches(desc, inferyard.StrataFamily, otherPath, desc.Assets.Installation.DeclarationSHA256) {
		t.Fatal("preparedCandidateMatches must reject candidate trunk prepared from a different source GGUF")
	}
	tampered := desc
	tampered.Assets.Model.Path = otherPath
	if preparedCandidateMatches(tampered, inferyard.StrataFamily, srcPath, desc.Assets.Installation.DeclarationSHA256) {
		t.Fatal("preparedCandidateMatches must reject arbitrary non-trunk GGUF path")
	}
}
