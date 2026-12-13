package engines

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/embedded"
	"inferyard/internal/evidence"
)

func assertPreflightCode(t *testing.T, err error, want string) {
	t.Helper()
	var pe *evidence.PreflightError
	if !errors.As(err, &pe) || pe.Code != want {
		t.Fatalf("err = %v, want PreflightError(%q)", err, want)
	}
}

func TestStartupValidateLocalStartupAndSymlinkCWD(t *testing.T) {
	tmp := t.TempDir()
	realDir := filepath.Join(tmp, "real")
	subDir := filepath.Join(realDir, "sub")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bin := writeTestFile(t, filepath.Join(realDir, "llama-server"), []byte("#!/bin/sh\n"), 0o755)
	model := writeTestFile(t, filepath.Join(realDir, "m.gguf"), []byte("GGUF"), 0o644)
	resolvedReal, err := evidence.ResolvePath(realDir)
	if err != nil {
		t.Fatal(err)
	}
	resolvedModel, err := evidence.ResolvePath(model)
	if err != nil {
		t.Fatal(err)
	}

	args := []string{"-m", resolvedModel, "-c", "8192"}
	base := StartupValidationInput{
		Family: "llama-cpp", ExpectedExecutable: bin, ExpectedCWD: resolvedReal, DeclarationCWD: resolvedReal,
		StartupArgs: args, ModelPath: resolvedModel, ContextSize: 8192,
		Executable: bin, Argv: append([]string{bin}, args...), CWD: resolvedReal,
	}
	if err := ValidateLocalStartup(base); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	badDecl := base
	badDecl.DeclarationCWD = filepath.Join(tmp, "other")
	assertPreflightCode(t, ValidateLocalStartup(badDecl), "local_engine_startup_mismatch")

	// Symlink traversal: link/.. resolves to realDir, never lexically to tmp.
	link := filepath.Join(tmp, "link")
	if err := os.Symlink(subDir, link); err == nil {
		symIn := base
		symIn.DeclarationCWD = ""
		symIn.ExpectedCWD = link + string(os.PathSeparator) + ".."
		if err := ValidateLocalStartup(symIn); err != nil {
			t.Fatalf("symlink/.. failed: %v", err)
		}
		symIn.CWD = tmp
		assertPreflightCode(t, ValidateLocalStartup(symIn), "local_engine_startup_mismatch")
	}

	// Strata allows runtime CWD outside installation DeclarationCWD.
	root, runCWD := filepath.Join(tmp, "strata-v0.2.26"), filepath.Join(tmp, "runtime")
	srvPy := filepath.Join(root, "terminal", "0.1.74", "serve", "server.py")
	py := filepath.Join(root, "terminal", "0.1.74", "python", "bin", "python")
	cfg := filepath.Join(tmp, "strata-qwen4.json")
	sArgs := []string{srvPy, "--config", cfg, "--engine", "strata"}
	err = ValidateLocalStartup(StartupValidationInput{
		Family: "strata", ExpectedExecutable: py, ExpectedCWD: runCWD, DeclarationCWD: root,
		StartupArgs: sArgs, PolystrataConfigPath: cfg,
		Executable: py, Argv: append([]string{py}, sArgs...), CWD: runCWD,
	})
	if err != nil {
		t.Fatalf("strata runtime CWD failed: %v", err)
	}
}

func TestStartupValidateExecutableAndVenvBasePython(t *testing.T) {
	tmp := t.TempDir()
	baseHome := filepath.Join(tmp, "pyhome")
	baseName := "python3"
	if runtime.GOOS == "windows" {
		baseName = "python.exe"
	}
	realBase := writeTestFile(t, filepath.Join(baseHome, "custom-rt"), []byte("#!/bin/sh\n"), 0o755)
	if err := os.Symlink(realBase, filepath.Join(baseHome, baseName)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	venv := filepath.Join(tmp, "venv")
	writeTestFile(t, filepath.Join(venv, "pyvenv.cfg"), []byte("home = "+baseHome+"\n"), 0o644)
	declBin := writeTestFile(t, filepath.Join(venv, "bin", "shim-entry"), []byte("#!/bin/sh\n"), 0o755)
	if !ExecutableMatches("vllm", realBase, declBin) {
		t.Fatalf("expected venvBasePython match")
	}
	shim := writeTestFile(t, filepath.Join(tmp, "app", "omlx-cli"), []byte("#!/bin/sh\n"), 0o755)
	py3 := writeTestFile(t, filepath.Join(tmp, "sys", "python3.12"), []byte("#!/bin/sh\n"), 0o755)
	sh := writeTestFile(t, filepath.Join(tmp, "sys", "sh"), []byte("#!/bin/sh\n"), 0o755)
	if !ExecutableMatches("omlx", py3, shim) || ExecutableMatches("omlx", sh, shim) || ExecutableMatches("llama-cpp", py3, shim) {
		t.Fatalf("executable match rules violated")
	}
}

func TestStartupValidateMLXRemappingAndLegacyBootstrap(t *testing.T) {
	tmp := t.TempDir()
	mat, err := embedded.MaterializeMLX(filepath.Join(tmp, "state"))
	if err != nil {
		t.Fatal(err)
	}
	py := writeTestFile(t, filepath.Join(tmp, "venv", "bin", "python"), []byte("#!/bin/sh\n"), 0o755)
	workDir, err := evidence.ResolvePath(filepath.Join(tmp, "venv"))
	if err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(workDir, "qwen-mlx")
	tail := []string{"--model", model, "--max-model-len", "8192"}
	legFormal := "/opt/pkg/inferyard/data/local_engine/mlx_server.py"
	legBoot := "/opt/pkg/inferyard/data/local_engine/bootstrap.py"
	oldGo := "/old/state/runtime-scripts/mlx/" + strings.Repeat("a", 64) + "/local_engine/mlx_server.py"
	diag := "/opt/pkg/inferyard/data/engine_fit/mlx_server.py"

	cases := []struct {
		name     string
		declHead []string
		liveHead []string
		mat      *embedded.MLXMaterialized
		wantErr  string
	}{
		{"legacy_boot_to_go", []string{legBoot, "mlx-lm"}, []string{py, mat.FormalPath}, &mat, ""},
		{"legacy_py_to_go", []string{legFormal}, []string{py, mat.FormalPath}, &mat, ""},
		{"go_to_legacy_py", []string{mat.FormalPath}, []string{py, legFormal}, &mat, ""},
		{"old_go_hash_nil_mat", []string{oldGo}, []string{py, mat.FormalPath}, nil, ""},
		{"formal_vs_diag", []string{legFormal}, []string{py, diag}, &mat, "local_engine_startup_mismatch"},
		{"custom_script_mismatch", []string{"/custom/a.py"}, []string{py, "/custom/b.py"}, &mat, "local_engine_startup_mismatch"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateLocalStartup(StartupValidationInput{
				Family: "mlx-lm", ExpectedExecutable: py, ExpectedCWD: workDir, DeclarationCWD: workDir,
				StartupArgs: append(slices.Clone(tc.declHead), tail...), ModelPath: model, ContextSize: 8192,
				Executable: py, Argv: append(slices.Clone(tc.liveHead), tail...), CWD: workDir, MaterializedMLX: tc.mat,
			})
			if tc.wantErr == "" && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tc.wantErr != "" {
				assertPreflightCode(t, err, tc.wantErr)
			}
		})
	}
	gotVLLM := NormalizeLegacyStartupArgs("vllm", []string{"-u", legBoot, "vllm", "--model", model}, nil)
	if !slices.Equal(gotVLLM, []string{"-m", "vllm.entrypoints.openai.api_server", "--model", model}) {
		t.Fatalf("vllm normalized = %v", gotVLLM)
	}
}

func TestStartupValidateOMLXNormalizationAndSetproctitle(t *testing.T) {
	tmp := t.TempDir()
	shim := writeTestFile(t, filepath.Join(tmp, "app", "omlx-cli"), []byte("#!/bin/sh\n"), 0o755)
	py := writeTestFile(t, filepath.Join(tmp, "sys", "python3"), []byte("#!/bin/sh\n"), 0o755)
	sh := writeTestFile(t, filepath.Join(tmp, "sys", "sh"), []byte("#!/bin/sh\n"), 0o755)
	workDir, err := evidence.ResolvePath(filepath.Dir(shim))
	if err != nil {
		t.Fatal(err)
	}
	model := filepath.Join(workDir, "Qwen3-4B-MLX")
	base := StartupValidationInput{
		Family: "omlx", ExpectedExecutable: shim, ExpectedCWD: workDir, DeclarationCWD: workDir,
		StartupArgs: []string{"serve", "--model-dir", model, "--headless"},
		ModelPath:   model, ContextSize: 4096, Executable: py, CWD: workDir,
	}
	darwinTitle := append([]string{"omlx-server"}, make([]string, 15)...)
	for _, argv := range [][]string{
		{"omlx-server"},
		darwinTitle,
		{py, "-m", "omlx.cli", "serve", "--model-dir", model, "--headless"},
		{py, "-u", "-m", "omlx", "serve", "--model-dir", model, "--headless"},
		{py, shim, "serve", "--model-dir", model, "--headless"},
	} {
		in := base
		in.Argv = argv
		if err := ValidateLocalStartup(in); err != nil {
			t.Fatalf("argv %q failed: %v", argv, err)
		}
	}
	adopt := base
	adopt.Argv, adopt.RejectOMLXRewrittenArgv = darwinTitle, true
	assertPreflightCode(t, ValidateLocalStartup(adopt), "local_engine_startup_mismatch")

	extra := base
	extra.Argv = []string{"omlx-server", "--unexpected"}
	assertPreflightCode(t, ValidateLocalStartup(extra), "local_engine_startup_mismatch")

	badExe := base
	badExe.Argv, badExe.Executable = darwinTitle, sh
	assertPreflightCode(t, ValidateLocalStartup(badExe), "local_engine_executable_mismatch")

	badCWD := base
	badCWD.Argv, badCWD.CWD = darwinTitle, tmp
	assertPreflightCode(t, ValidateLocalStartup(badCWD), "local_engine_startup_mismatch")
}

func TestStartupValidateArgumentsFamiliesAndCredentials(t *testing.T) {
	m, g, c := "/models/qwen", "/models/q.gguf", "/opt/strata/c.json"
	valid := []struct {
		fam, model, cfg string
		ctx             int
		args            []string
	}{
		{"llama-cpp", g, "", 8192, []string{"-m", g, "-c", "8192"}},
		{"llama-cpp", g, "", 8192, []string{"--model=" + g, "--ctx-size=8192"}},
		{"llama-cpp", `C:\Models\Q.gguf`, "", 4096, []string{"-m", "c:/models/q.gguf"}},
		{"mlx-lm", m, "", 4096, []string{"-u", "-m", "mlx_lm.server", "--model", m, "--max-model-len", "4096"}},
		{"mlx-lm", m, "", 4096, []string{"-u", "-m", "mlx_vlm.server", "--model", m, "--max-model-len", "4096"}},
		{"mlx-lm", m, "", 4096, []string{"-m", "mlx_vlm.server", "--model", m}},
		{"vllm", m, "", 4096, []string{"-m", "vllm.entrypoints.openai.api_server", "--model", m, "--max-model-len", "4096"}},
		{"vllm", m, "", 4096, []string{"/opt/bin/vllm", "serve", m, "--max-model-len", "4096"}},
		{"omlx", m, "", 4096, []string{"-m", "omlx.cli", "serve", "--model-dir", m}},
		{"polystrata", "", c, 4096, []string{"/opt/ps/serve/server.py", "--config", c}},
		{"strata", "", c, 4096, []string{"/opt/strata/serve/server.py", "--config", c, "--engine", "strata"}},
		{"strata", "", `C:\S\c.json`, 4096, []string{`C:\S\serve\server.py`, "--config", "c:/s/c.json"}},
	}
	for _, tc := range valid {
		if err := ValidateLocalArguments(tc.fam, tc.args, tc.model, tc.ctx, tc.cfg); err != nil {
			t.Fatalf("valid %s %v failed: %v", tc.fam, tc.args, err)
		}
	}

	invalid := []struct {
		fam, model, cfg, want string
		ctx                   int
		args                  []string
	}{
		{"llama-cpp", g, "", "engine_credentials_forbidden", 8192, []string{"-m", g, "--api-key", "sec"}},
		{"omlx", m, "", "engine_credentials_forbidden", 4096, []string{"serve", "--model-dir", m, "--hf-token=x"}},
		{"vllm", m, "", "engine_credentials_forbidden", 4096, []string{"/bin/vllm", "serve", m, "sk-123"}},
		{"mlx-lm", m, "", "engine_credentials_forbidden", 4096, []string{"-m", "mlx_lm", "--model", m, "--u=https://a:b@127.0.0.1"}},
		{"mlx-lm", m, "", "engine_credentials_forbidden", 4096, []string{"-m", "mlx_vlm.server", "--model", m, "--api-key", "sec"}},
		{"mlx-lm", m, "", "local_engine_entrypoint_mismatch", 4096, []string{"-m", "mlx_vlm.other", "--model", m}},
		{"llama-cpp", g, "", "local_engine_context_argument_mismatch", 8192, []string{"-m", g, "-c", "4096"}},
		{"llama-cpp", g, "", "local_engine_context_argument_mismatch", 8192, []string{"-m", g, "-c="}},
		{"llama-cpp", g, "", "local_engine_startup_parameter_ambiguous", 8192, []string{"-m", g, "-c", "8192", "--ctx-size", "8192"}},
		{"llama-cpp", g, "", "local_engine_startup_parameter_ambiguous", 8192, []string{"-m", g, "-c"}},
		{"mlx-lm", m, "", "engine_fit_model_argument_ambiguous", 4096, []string{"-m", "mlx_lm", "--model", m, "--max-model-len", "0"}},
		{"llama-cpp", g, "", "local_engine_model_argument_mismatch", 8192, []string{"-m", "/models/../models/q.gguf"}},
		{"strata", "", c, "local_engine_entrypoint_mismatch", 4096, []string{"/opt/s/server.py", "--config", c, "--engine", "bad"}},
		{"strata", "", c, "local_engine_entrypoint_mismatch", 4096, []string{"/opt/s/server.py\\", "--config", c}},
		{"unknown", m, "", "local_engine_direct_family_invalid", 4096, []string{"--model", m}},
	}
	for _, tc := range invalid {
		assertPreflightCode(t, ValidateLocalArguments(tc.fam, tc.args, tc.model, tc.ctx, tc.cfg), tc.want)
	}
	if runtime.GOOS != "windows" {
		assertPreflightCode(t, ValidateLocalArguments("vllm", []string{`foo\vllm`, "serve", m}, m, 4096, ""), "local_engine_entrypoint_mismatch")
	}
}

func TestStartupValidateOfflineEndpointAndLegacyArgs(t *testing.T) {
	for _, u := range []string{"http://127.0.0.1:8080", "https://127.0.0.1:8443/", "http://localhost:8080", "http://[::1]:8080"} {
		if !IsLoopbackEndpoint(u) || ValidateOfflineEndpoint(u) != nil {
			t.Fatalf("expected valid loopback %q", u)
		}
	}
	for _, u := range []string{
		"", "http://0.0.0.0:8080", "http://192.168.1.2:8080", "http://example.com:8080",
		"http://u:p@127.0.0.1:8080", "http://127.0.0.1:8080/v1", "http://127.0.0.1:8080?x=1",
		"http://127.0.0.1:8080#f", "http://127.0.0.1:0", "ws://127.0.0.1:8080", " http://127.0.0.1:8080",
	} {
		var ce *evidence.ContractError
		if IsLoopbackEndpoint(u) || !errors.As(ValidateOfflineEndpoint(u), &ce) || ce.Field != "config.endpoint.url" {
			t.Fatalf("expected ContractError for %q", u)
		}
	}

	exp := []string{"-m", "/m.gguf", "--host", "0.0.0.0", "--port=1111"}
	live := []string{"/bin/llama-server", "-m", "/m.gguf", "--api-key", "sec", "--host", "127.0.0.1", "--hf-token=x", "--port=8080"}
	if err := MatchLegacyStartupArgs(exp, live, "127.0.0.1", 8080); err != nil {
		t.Fatalf("expected legacy match, got %v", err)
	}
	var pe *config.PreparationError
	if err := MatchLegacyStartupArgs(exp, append(live, "--extra"), "127.0.0.1", 8080); !errors.As(err, &pe) || pe.Reason != "startup_arguments_mismatch" {
		t.Fatalf("mismatch err = %v", err)
	}
	if err := MatchLegacyStartupArgs(nil, nil, "127.0.0.1", 8080); !errors.As(err, &pe) || pe.Reason != "startup_arguments_mismatch" {
		t.Fatalf("empty live err = %v", err)
	}
}

func TestStartupValidateCanonicalHashesAndPolystrataReconcile(t *testing.T) {
	sumHex := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	if CanonicalArgvSHA256([]string{"/bin/e", "--a", "b"}) != sumHex([]byte("/bin/e\x00--a\x00b\x00")) ||
		CanonicalArgvSHA256(nil) != sumHex([]byte{0}) ||
		CanonicalPathSHA256("/opt/eng") != sumHex([]byte("/opt/eng")) {
		t.Fatalf("canonical hash mismatch")
	}

	tmp := t.TempDir()
	raw := []byte(`{"model_name":"qwen4"}`)
	sha := sumHex(raw)
	orig, _ := evidence.ResolvePath(writeTestFile(t, filepath.Join(tmp, "orig.json"), raw, 0o644))
	sib, _ := evidence.ResolvePath(writeTestFile(t, filepath.Join(tmp, "sib.json"), raw, 0o644))
	srv := filepath.Join(tmp, "server.py")
	args, live := []string{srv, "--config", orig}, []string{"/bin/python", srv, "--config", sib}
	if uArgs, uPath, ok := ReconcilePolystrataSiblingConfig("polystrata", args, orig, sha, live); !ok || uPath != sib || uArgs[2] != sib {
		t.Fatalf("expected reconcile, got ok=%v path=%q args=%v", ok, uPath, uArgs)
	}
	if _, _, ok := ReconcilePolystrataSiblingConfig("polystrata", args, orig, strings.Repeat("0", 64), live); ok {
		t.Fatalf("expected tampered hash refusal")
	}
	sym := filepath.Join(tmp, "sym.json")
	if err := os.Symlink(sib, sym); err == nil {
		if _, _, ok := ReconcilePolystrataSiblingConfig("polystrata", args, orig, sha, []string{"/bin/python", srv, "--config", sym}); ok {
			t.Fatalf("expected symlink sibling refusal")
		}
	}
}
