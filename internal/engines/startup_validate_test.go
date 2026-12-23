package engines

import (
	"errors"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

func assertPreflightCode(t *testing.T, err error, want string) {
	t.Helper()
	var pe *evidence.PreflightError
	if !errors.As(err, &pe) || pe.Code != want {
		t.Fatalf("err = %v, want PreflightError(%q)", err, want)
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

func TestStartupValidateSplashArgsAndWrapperProcess(t *testing.T) {
	mDir, mGGUF := "/models/qwen-mlx", "/models/qwen.gguf"

	// Valid Splash arguments for both GGUF and MLX directory models.
	for _, tc := range []struct {
		model string
		ctx   int
		args  []string
	}{
		{mGGUF, 8192, []string{"serve", "--model", "local/qwen", "--model-dir", mGGUF, "--max-context", "8192", "--host", "127.0.0.1", "--port", "48857"}},
		{mDir, 16384, []string{"serve", "--model", "Qwen/Qwen3-8B", "--model-dir=" + mDir, "--max-context=16384"}},
	} {
		if err := ValidateLocalArguments("splash", tc.args, tc.model, tc.ctx, ""); err != nil {
			t.Fatalf("valid splash args %v failed: %v", tc.args, err)
		}
	}

	// Invalid Splash arguments: missing serve subcommand, mismatched context, mismatched model-dir, forbidden credentials.
	for _, tc := range []struct {
		want string
		args []string
	}{
		{"local_engine_entrypoint_mismatch", []string{"--model", "local/qwen", "--model-dir", mGGUF, "--max-context", "8192"}},
		{"local_engine_context_argument_mismatch", []string{"serve", "--model", "local/qwen", "--model-dir", mGGUF, "--max-context", "4096"}},
		{"local_engine_model_argument_mismatch", []string{"serve", "--model", "local/qwen", "--model-dir", "/models/other.gguf", "--max-context", "8192"}},
		{"engine_credentials_forbidden", []string{"serve", "--model", "local/qwen", "--model-dir", mGGUF, "--api-key", "secret"}},
	} {
		assertPreflightCode(t, ValidateLocalArguments("splash", tc.args, mGGUF, 8192, ""), tc.want)
	}

	// ValidateLocalStartup with packaged Splash wrapper -> bundled python/bin/python3.
	tmp := t.TempDir()
	root := filepath.Join(tmp, "splash-1.9.1")
	wrapper := writeTestFile(t, filepath.Join(root, "splash"), []byte("#!/bin/sh\n"), 0o755)
	bundledPy := writeTestFile(t, filepath.Join(root, "python", "bin", "python3"), []byte("#!/bin/sh\n"), 0o755)
	launcher := writeTestFile(t, filepath.Join(root, "install", "launcher.py"), []byte("# launcher\n"), 0o644)
	coreBin := writeTestFile(t, filepath.Join(root, "engine", "splash"), []byte("bin"), 0o755)
	unrelatedSh := writeTestFile(t, filepath.Join(tmp, "other", "sh"), []byte("#!/bin/sh\n"), 0o755)
	workDir, err := evidence.ResolvePath(root)
	if err != nil {
		t.Fatal(err)
	}
	coreBinRes, _ := evidence.ResolvePath(coreBin)

	startupArgs := []string{"serve", "--model", "local/qwen", "--model-dir", mGGUF, "--max-context", "8192", "--host", "127.0.0.1", "--port", "48857"}
	base := StartupValidationInput{
		Family: "splash", ExpectedExecutable: wrapper, ExpectedCWD: workDir, DeclarationCWD: workDir,
		StartupArgs: startupArgs, ModelPath: mGGUF, ContextSize: 8192,
		Executable: bundledPy, CWD: workDir,
	}

	// 1. First-stage exec: python3 -s -u <root>/install/launcher.py serve ...
	stage1 := base
	stage1.Argv = append([]string{bundledPy, "-s", "-u", launcher}, startupArgs...)
	if err := ValidateLocalStartup(stage1); err != nil {
		t.Fatalf("splash stage1 launcher argv failed: %v", err)
	}

	// 2. Second-stage exec: python3 -B -s -P -m server.server <prepared_dir> --model local/qwen --binary <root>/engine/splash ...
	stage2 := base
	stage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", "/tmp/prepared", "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"}
	if err := ValidateLocalStartup(stage2); err != nil {
		t.Fatalf("splash stage2 server.server argv failed: %v", err)
	}

	// 3. Unrelated executable must still be rejected.
	badExe := stage1
	badExe.Executable = unrelatedSh
	assertPreflightCode(t, ValidateLocalStartup(badExe), "local_engine_executable_mismatch")

	// 4. InspectBundledServeRuntimeExec parses stage-2 metadata & safe extra args,
	// ignores stage-1 launcher argv, and rejects credentials / outside-root --binary.
	if _, isBundled, err := InspectBundledServeRuntimeExec("splash", wrapper, stage1.Argv); err != nil || isBundled {
		t.Fatalf("stage1 should not match bundled stage-2 exec: isBundled=%v err=%v", isBundled, err)
	}
	richArgv := []string{
		bundledPy, "-B", "-s", "-P", "-m", "server.server", "/tmp/prepared",
		"--model", "local/qwen", "--served-model-name", "qwen-alias", "--announce-served-name",
		"--binary", coreBinRes, "--host", "127.0.0.1", "--port", "48857", "--max-context", "8192",
		"--no-webui", "--kv-format", "q8_0", "--weights=bf16", "--max-concurrent-requests", "2", "--disable-ane",
	}
	info, isBundled, err := InspectBundledServeRuntimeExec("splash", wrapper, richArgv)
	if err != nil || !isBundled {
		t.Fatalf("InspectBundledServeRuntimeExec(richArgv) = (%+v, %v, %v)", info, isBundled, err)
	}
	wantExtra := []string{"--kv-format", "q8_0", "--weights=bf16", "--max-concurrent-requests", "2", "--disable-ane"}
	if info.Model != "local/qwen" || info.ServedModelName != "qwen-alias" || !info.HasPort || info.Port != 48857 ||
		!info.HasMaxContext || info.MaxContext != "8192" || !slices.Equal(info.ExtraArgs, wantExtra) {
		t.Fatalf("unexpected BundledServeRuntimeInfo: %+v", info)
	}

	// Stage-2 with embedded credentials must be rejected by both helpers.
	credStage2 := stage2
	credStage2.Argv = append(slices.Clone(stage2.Argv), "--api-key", "secret")
	_, _, credErr := InspectBundledServeRuntimeExec("splash", wrapper, credStage2.Argv)
	assertPreflightCode(t, credErr, "engine_credentials_forbidden")
	assertPreflightCode(t, ValidateLocalStartup(credStage2), "engine_credentials_forbidden")

	// Stage-2 with --binary outside runtime root must be rejected.
	outsideBin := writeTestFile(t, filepath.Join(tmp, "evil", "splash"), []byte("evil"), 0o755)
	badBinStage2 := stage2
	badBinStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", "/tmp/prepared", "--model", "local/qwen", "--binary", outsideBin, "--port", "48857"}
	_, _, badBinErr := InspectBundledServeRuntimeExec("splash", wrapper, badBinStage2.Argv)
	assertPreflightCode(t, badBinErr, "local_engine_startup_mismatch")
	assertPreflightCode(t, ValidateLocalStartup(badBinStage2), "local_engine_startup_mismatch")

	// Stage-2 with mismatched --port must be rejected by ValidateLocalStartup.
	badPortStage2 := stage2
	badPortStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", "/tmp/prepared", "--model", "local/qwen", "--binary", coreBinRes, "--port", "49999"}
	assertPreflightCode(t, ValidateLocalStartup(badPortStage2), "local_engine_startup_mismatch")
}
