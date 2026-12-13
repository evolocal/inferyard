package preparation

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

func TestCandidateCreateLocalLiveAdoptionAndSymlinkPath(t *testing.T) {
	tmp := t.TempDir()
	gguf := candTestGGUFWithTemplate(t, filepath.Join(tmp, "model.gguf"), "Qwen3-Adopt", 32768)
	ggufReal, _ := evidence.ResolvePathStrict(gguf)
	llamaDir := filepath.Join(tmp, "llama-bin")
	llamaExe := candTestLlamaBin(t, llamaDir)
	llamaReal, _ := evidence.ResolvePathStrict(llamaExe)
	instFile := writeTestInstallation(t, filepath.Join(llamaDir, "installation.json"), "llama-cpp", llamaExe, llamaDir, []string{llamaDir}, "", nil)
	altCWD := filepath.Join(tmp, "alt-cwd")
	_ = os.MkdirAll(altCWD, 0o755)
	altCWDReal, _ := evidence.ResolvePathStrict(altCWD)
	results := filepath.Join(tmp, "results")

	// Live adoption updates working_directory in frozen installation.json, adopts -c/-ngl/--alias.
	adoptOut := filepath.Join(tmp, "cand-adopt")
	_, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results,
		Bundle: "zh-smoke", Out: adoptOut, ServicePID: IntPtr(4242),
		EnvSnapshot: candStubEnv,
		ProcessProbe: func(pid int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{
				PID: pid, StartTicks: 100, Executable: llamaReal, CWD: altCWDReal, SameUser: true,
				Argv: []string{llamaReal, "-m", ggufReal, "-ngl", "0", "-c", "4096", "--alias", "live-model", "--host", "127.0.0.1", "--port", "48857"},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("CreateLocalCandidates live adoption failed: %v", err)
	}
	cfg, err := config.LoadConfig(filepath.Join(adoptOut, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig adopted: %v", err)
	}
	eng := cfg["engine"].(map[string]any)
	if eng["backend"] != "cpu" || eng["served_model"] != "live-model" || eng["working_directory"] != altCWDReal {
		t.Fatalf("unexpected adopted engine fields: %+v", eng)
	}
	if cfg["conditions"].(map[string]any)["context_size"] != int64(4096) {
		t.Fatalf("expected adopted context_size 4096, got %v", cfg["conditions"].(map[string]any)["context_size"])
	}

	// Wrong user or executable mismatch rejected.
	_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: instFile, Model: gguf, Results: results,
		Bundle: "zh-smoke", Out: filepath.Join(tmp, "cand-bad-user"), ServicePID: IntPtr(4243),
		ProcessProbe: func(pid int) (platforms.LiveProcessSnapshot, error) {
			return platforms.LiveProcessSnapshot{PID: pid, Executable: llamaReal, CWD: altCWDReal, SameUser: false, Argv: []string{llamaReal}}, nil
		},
	})
	candRequirePrepReason(t, err, "local_engine_service_unavailable")

	// oMLX rewritten argv setproctitle("omlx-server") + Darwin empty slots rejected.
	if runtime.GOOS == "darwin" && runtime.GOARCH == "arm64" {
		omlxDir := filepath.Join(tmp, "omlx-adopt")
		omlxExe := writeBytes(t, filepath.Join(omlxDir, "omlx"), []byte("#!/bin/sh\n"), 0o755)
		omlxReal, _ := evidence.ResolvePathStrict(omlxExe)
		omlxInst := writeTestInstallation(t, filepath.Join(omlxDir, "installation.json"), "omlx", omlxExe, omlxDir, []string{omlxDir}, "", nil)
		mlxModel := writeTestDirModel(t, filepath.Join(tmp, "omlx-m"), map[string]any{"max_position_embeddings": 16384}, nil)
		_, err = CreateLocalCandidates(context.Background(), CreateCandidateOptions{
			Installation: omlxInst, Model: mlxModel, Results: results,
			Bundle: "zh-smoke", Out: filepath.Join(tmp, "cand-omlx-rewritten"), ServicePID: IntPtr(9999),
			ProcessProbe: func(pid int) (platforms.LiveProcessSnapshot, error) {
				return platforms.LiveProcessSnapshot{
					PID: pid, Executable: omlxReal, CWD: omlxDir, SameUser: true,
					Argv: []string{"omlx-server", "", "", ""},
				}, nil
			},
		})
		candRequirePrepReason(t, err, "local_engine_startup_mismatch")
	}

	// Symlink/.. path preservation: out through symlink/.. resolves OS target parent, never lexically collapsed.
	targetBase := filepath.Join(tmp, "real-root", "sub")
	_ = os.MkdirAll(targetBase, 0o755)
	linkDir := filepath.Join(tmp, "link-sub")
	if err := os.Symlink(targetBase, linkDir); err == nil {
		rawOut := linkDir + string(os.PathSeparator) + ".." + string(os.PathSeparator) + "cand-via-sym"
		symRes, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
			Installation: instFile, Model: gguf, Results: results,
			Bundle: "zh-smoke", Out: rawOut, EnvSnapshot: candStubEnv,
		})
		if err != nil {
			t.Fatalf("symlink/.. create failed: %v", err)
		}
		wantDir, _ := evidence.ResolvePathStrict(filepath.Join(tmp, "real-root", "cand-via-sym"))
		if symRes["out"] != wantDir {
			t.Fatalf("symlink/.. collapsed lexically: got %v, want %v", symRes["out"], wantDir)
		}
	}
}

func TestCandidateCreateLocalStrataQwen4EffortPreserved(t *testing.T) {
	tmp := t.TempDir()
	strataRoot := filepath.Join(tmp, "strata-v0.2.26")
	strataPy, strataExe, termDir := makeStrataVersionedLayout(t, strataRoot, hostTestSystem())
	strataRootReal, _ := evidence.ResolvePathStrict(strataRoot)
	strataExeReal, _ := evidence.ResolvePathStrict(strataExe)
	termDirReal, _ := evidence.ResolvePathStrict(termDir)
	strataInst := writeTestInstallation(
		t, filepath.Join(strataRoot, "installation.json"), "strata", strataPy, strataRootReal,
		[]string{filepath.Join(strataRootReal, "terminal", "engine"), filepath.Join(termDirReal, "serve")},
		"", nil,
	)
	q4Dir := filepath.Join(tmp, "qwen4-compact")
	experts := writeBytes(t, filepath.Join(q4Dir, "Qwen4-35B-A3B-Compact.strata"), []byte("experts"), 0o644)
	ple := writeBytes(t, filepath.Join(q4Dir, "ple.gguf"), []byte("ple"), 0o644)
	writeJSONFixture(t, filepath.Join(q4Dir, "tokenizer_config.json"), map[string]any{"chat_template": "tpl"})
	q4Cfg := writeJSONFixture(t, filepath.Join(q4Dir, "strata-qwen4.json"), map[string]any{
		"exe": strataExeReal, "cwd": strataRootReal,
		"arch": "qwen4exp_q4_lite", "model_name": "qwen4-35b-a3b-compact",
		"tokenizer": q4Dir, "reasoning_effort": "off",
		"args": []string{"--model", experts, "--ple-gguf", ple, "--max-context", "8192"},
	})
	out := filepath.Join(tmp, "cand-q4")
	if _, err := CreateLocalCandidates(context.Background(), CreateCandidateOptions{
		Installation: strataInst, Model: q4Cfg, Results: filepath.Join(tmp, "results"),
		Bundle: "zh-smoke", Out: out, EnvSnapshot: candStubEnv,
	}); err != nil {
		t.Fatalf("CreateLocalCandidates Qwen4 failed: %v", err)
	}
	cfg, err := config.LoadConfig(filepath.Join(out, "candidate.toml"))
	if err != nil {
		t.Fatalf("LoadConfig qwen4: %v", err)
	}
	gen := cfg["generation"].(map[string]any)
	if _, hasMode := gen["reasoning_mode"]; hasMode {
		t.Fatalf("expected Qwen4 prepared reasoning_effort preserved (reasoning_mode omitted), got %+v", gen)
	}
	if gen["max_tokens"] != int64(512) {
		t.Fatalf("expected budget_mode=off max_tokens=512, got %v", gen["max_tokens"])
	}
}
