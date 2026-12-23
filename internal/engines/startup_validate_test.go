package engines

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

func mustSymlinkOrSkip(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(link), err)
	}
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink unsupported on windows runner: %v", err)
		}
		t.Fatalf("symlink %s -> %s: %v", link, target, err)
	}
}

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

	modelsDir := filepath.Join(tmp, "models")
	ggufFile, err := evidence.ResolvePathStrict(writeTestFile(t, filepath.Join(modelsDir, "qwen.gguf"), []byte("gguf-a"), 0o644))
	if err != nil {
		t.Fatal(err)
	}
	otherGGUF, err := evidence.ResolvePathStrict(writeTestFile(t, filepath.Join(modelsDir, "other.gguf"), []byte("gguf-b"), 0o644))
	if err != nil {
		t.Fatal(err)
	}
	splitPart1, err := evidence.ResolvePathStrict(writeTestFile(t, filepath.Join(modelsDir, "model-00001-of-00002.gguf"), []byte("part1"), 0o644))
	if err != nil {
		t.Fatal(err)
	}
	splitPart2, err := evidence.ResolvePathStrict(writeTestFile(t, filepath.Join(modelsDir, "model-00002-of-00002.gguf"), []byte("part2"), 0o644))
	if err != nil {
		t.Fatal(err)
	}
	otherSplitPart2, err := evidence.ResolvePathStrict(writeTestFile(t, filepath.Join(modelsDir, "other-00002-of-00002.gguf"), []byte("other2"), 0o644))
	if err != nil {
		t.Fatal(err)
	}
	mlxDirRaw := filepath.Join(modelsDir, "qwen-mlx")
	mlxShard, err := evidence.ResolvePathStrict(writeTestFile(t, filepath.Join(mlxDirRaw, "model-00001-of-00002.safetensors"), []byte("mlx-a"), 0o644))
	if err != nil {
		t.Fatal(err)
	}
	mlxDir, err := evidence.ResolvePathStrict(mlxDirRaw)
	if err != nil {
		t.Fatal(err)
	}
	otherMLXDirRaw := filepath.Join(modelsDir, "other-mlx")
	otherMLXShard, err := evidence.ResolvePathStrict(writeTestFile(t, filepath.Join(otherMLXDirRaw, "model-00001-of-00002.safetensors"), []byte("mlx-b"), 0o644))
	if err != nil {
		t.Fatal(err)
	}
	otherMLXDir, err := evidence.ResolvePathStrict(otherMLXDirRaw)
	if err != nil {
		t.Fatal(err)
	}

	makeBase := func(modelPath string) StartupValidationInput {
		return StartupValidationInput{
			Family: "splash", ExpectedExecutable: wrapper, ExpectedCWD: workDir, DeclarationCWD: workDir,
			StartupArgs: []string{"serve", "--model", "local/qwen", "--model-dir", modelPath, "--max-context", "8192", "--host", "127.0.0.1", "--port", "48857"},
			ModelPath:   modelPath, ContextSize: 8192,
			Executable: bundledPy, CWD: workDir,
		}
	}
	base := makeBase(ggufFile)
	missingPrepared := filepath.Join(tmp, "prepared-missing")

	// 1. First-stage exec: python3 -s -u <root>/install/launcher.py serve ...
	stage1 := base
	stage1.Argv = append([]string{bundledPy, "-s", "-u", launcher}, base.StartupArgs...)
	if err := ValidateLocalStartup(stage1); err != nil {
		t.Fatalf("splash stage1 launcher argv failed: %v", err)
	}

	// 2. Unrelated executable must still be rejected.
	badExe := stage1
	badExe.Executable = unrelatedSh
	assertPreflightCode(t, ValidateLocalStartup(badExe), "local_engine_executable_mismatch")

	// 3. InspectBundledServeRuntimeExec parses stage-2 metadata & safe extra args,
	// ignores stage-1 launcher argv, requires an absolute positional <prepared_dir>,
	// and rejects credentials / outside-root --binary.
	if _, isBundled, err := InspectBundledServeRuntimeExec("splash", wrapper, stage1.Argv); err != nil || isBundled {
		t.Fatalf("stage1 should not match bundled stage-2 exec: isBundled=%v err=%v", isBundled, err)
	}
	richPrepared := filepath.Join(tmp, "prepared-rich")
	richArgv := []string{
		bundledPy, "-B", "-s", "-P", "-m", "server.server", richPrepared,
		"--model", "local/qwen", "--served-model-name", "qwen-alias", "--announce-served-name",
		"--binary", coreBinRes, "--host", "127.0.0.1", "--port", "48857", "--max-context", "8192",
		"--no-webui", "--kv-format", "int8", "--weights=original", "--max-concurrent-requests", "2", "--disable-ane",
	}
	info, isBundled, err := InspectBundledServeRuntimeExec("splash", wrapper, richArgv)
	if err != nil || !isBundled {
		t.Fatalf("InspectBundledServeRuntimeExec(richArgv) = (%+v, %v, %v)", info, isBundled, err)
	}
	wantExtra := []string{"--kv-format", "int8", "--weights=original", "--max-concurrent-requests", "2", "--disable-ane"}
	if info.PreparedDir != richPrepared || info.Model != "local/qwen" || info.ServedModelName != "qwen-alias" ||
		!info.HasPort || info.Port != 48857 || !info.HasMaxContext || info.MaxContext != "8192" ||
		!slices.Equal(info.ExtraArgs, wantExtra) {
		t.Fatalf("unexpected BundledServeRuntimeInfo: %+v", info)
	}

	for _, badPrepArgv := range [][]string{
		{bundledPy, "-B", "-s", "-P", "-m", "server.server"},
		{bundledPy, "-B", "-s", "-P", "-m", "server.server", "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"},
		{bundledPy, "-B", "-s", "-P", "-m", "server.server", "relative/prepared", "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"},
	} {
		_, _, prepErr := InspectBundledServeRuntimeExec("splash", wrapper, badPrepArgv)
		assertPreflightCode(t, prepErr, "local_engine_startup_mismatch")
		badPrep := base
		badPrep.Argv = badPrepArgv
		assertPreflightCode(t, ValidateLocalStartup(badPrep), "local_engine_startup_mismatch")
	}

	// Stage-2 with embedded credentials must be rejected by both helpers.
	credStage2 := base
	credStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", missingPrepared, "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857", "--api-key", "secret"}
	_, _, credErr := InspectBundledServeRuntimeExec("splash", wrapper, credStage2.Argv)
	assertPreflightCode(t, credErr, "engine_credentials_forbidden")
	assertPreflightCode(t, ValidateLocalStartup(credStage2), "engine_credentials_forbidden")

	// Stage-2 with --binary outside runtime root must be rejected.
	outsideBin := writeTestFile(t, filepath.Join(tmp, "evil", "splash"), []byte("evil"), 0o755)
	badBinStage2 := base
	badBinStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", missingPrepared, "--model", "local/qwen", "--binary", outsideBin, "--port", "48857"}
	_, _, badBinErr := InspectBundledServeRuntimeExec("splash", wrapper, badBinStage2.Argv)
	assertPreflightCode(t, badBinErr, "local_engine_startup_mismatch")
	assertPreflightCode(t, ValidateLocalStartup(badBinStage2), "local_engine_startup_mismatch")

	// Stage-2 with missing <prepared_dir> or empty <prepared_dir>/target/ must fail closed.
	missingStage2 := base
	missingStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", missingPrepared, "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"}
	assertPreflightCode(t, ValidateLocalStartup(missingStage2), "local_engine_model_argument_mismatch")

	emptyPrepared := filepath.Join(tmp, "prepared-empty")
	if err := os.MkdirAll(filepath.Join(emptyPrepared, "target"), 0o755); err != nil {
		t.Fatal(err)
	}
	emptyStage2 := base
	emptyStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", emptyPrepared, "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"}
	assertPreflightCode(t, ValidateLocalStartup(emptyStage2), "local_engine_model_argument_mismatch")

	// Direct directory passthrough (no target/ dir) passes only for the exact same MLX directory.
	mlxDirect := makeBase(mlxDir)
	mlxDirect.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", mlxDir, "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"}
	if err := ValidateLocalStartup(mlxDirect); err != nil {
		t.Fatalf("splash stage2 direct MLX dir passthrough failed: %v", err)
	}
	mlxDirectOther := makeBase(mlxDir)
	mlxDirectOther.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", otherMLXDir, "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"}
	assertPreflightCode(t, ValidateLocalStartup(mlxDirectOther), "local_engine_model_argument_mismatch")

	// 4. Symlink-backed <prepared>/target/ identity verification (GGUF, split GGUF, MLX dir, tamper guards).
	t.Run("stage2_prepared_target_symlinks", func(t *testing.T) {
		prepGGUF := filepath.Join(tmp, "prepared-gguf")
		mustSymlinkOrSkip(t, ggufFile, filepath.Join(prepGGUF, "target", "qwen.gguf"))

		stage2 := base
		stage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", prepGGUF, "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"}
		if err := ValidateLocalStartup(stage2); err != nil {
			t.Fatalf("splash stage2 matching GGUF failed: %v", err)
		}

		// Mismatched --port with valid prepared dir must be rejected as startup mismatch.
		badPortStage2 := stage2
		badPortStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", prepGGUF, "--model", "local/qwen", "--binary", coreBinRes, "--port", "49999"}
		assertPreflightCode(t, ValidateLocalStartup(badPortStage2), "local_engine_startup_mismatch")

		// Links to a different GGUF in the same directory must fail.
		prepOtherGGUF := filepath.Join(tmp, "prepared-other-gguf")
		mustSymlinkOrSkip(t, otherGGUF, filepath.Join(prepOtherGGUF, "target", "other.gguf"))
		otherGGUFStage2 := base
		otherGGUFStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", prepOtherGGUF, "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"}
		assertPreflightCode(t, ValidateLocalStartup(otherGGUFStage2), "local_engine_model_argument_mismatch")

		// Two unrelated non-split GGUFs in target/ must fail closed.
		prepTwoUnrelated := filepath.Join(tmp, "prepared-two-unrelated")
		mustSymlinkOrSkip(t, ggufFile, filepath.Join(prepTwoUnrelated, "target", "qwen.gguf"))
		mustSymlinkOrSkip(t, otherGGUF, filepath.Join(prepTwoUnrelated, "target", "other.gguf"))
		twoUnrelatedStage2 := base
		twoUnrelatedStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", prepTwoUnrelated, "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"}
		assertPreflightCode(t, ValidateLocalStartup(twoUnrelatedStage2), "local_engine_model_argument_mismatch")

		// Split GGUF (matching prefix & total) passes; mixed split prefixes fail.
		prepSplit := filepath.Join(tmp, "prepared-split")
		mustSymlinkOrSkip(t, splitPart1, filepath.Join(prepSplit, "target", filepath.Base(splitPart1)))
		mustSymlinkOrSkip(t, splitPart2, filepath.Join(prepSplit, "target", filepath.Base(splitPart2)))
		splitStage2 := makeBase(splitPart1)
		splitStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", prepSplit, "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"}
		if err := ValidateLocalStartup(splitStage2); err != nil {
			t.Fatalf("splash stage2 split GGUF failed: %v", err)
		}

		prepBadSplit := filepath.Join(tmp, "prepared-bad-split")
		mustSymlinkOrSkip(t, splitPart1, filepath.Join(prepBadSplit, "target", filepath.Base(splitPart1)))
		mustSymlinkOrSkip(t, otherSplitPart2, filepath.Join(prepBadSplit, "target", filepath.Base(otherSplitPart2)))
		badSplitStage2 := makeBase(splitPart1)
		badSplitStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", prepBadSplit, "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"}
		assertPreflightCode(t, ValidateLocalStartup(badSplitStage2), "local_engine_model_argument_mismatch")

		// MLX directory model: matching safetensors passes; different MLX dir fails.
		prepMLX := filepath.Join(tmp, "prepared-mlx")
		mustSymlinkOrSkip(t, mlxShard, filepath.Join(prepMLX, "target", filepath.Base(mlxShard)))
		mlxStage2 := makeBase(mlxDir)
		mlxStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", prepMLX, "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"}
		if err := ValidateLocalStartup(mlxStage2); err != nil {
			t.Fatalf("splash stage2 MLX dir failed: %v", err)
		}

		prepOtherMLX := filepath.Join(tmp, "prepared-other-mlx")
		mustSymlinkOrSkip(t, otherMLXShard, filepath.Join(prepOtherMLX, "target", filepath.Base(otherMLXShard)))
		otherMLXStage2 := makeBase(mlxDir)
		otherMLXStage2.Argv = []string{bundledPy, "-B", "-s", "-P", "-m", "server.server", prepOtherMLX, "--model", "local/qwen", "--binary", coreBinRes, "--port", "48857"}
		assertPreflightCode(t, ValidateLocalStartup(otherMLXStage2), "local_engine_model_argument_mismatch")
	})
}
