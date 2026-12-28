package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/enginecatalog"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
)

func failHook[A, R any](t *testing.T, msg string) func(context.Context, A) (R, error) {
	return func(context.Context, A) (R, error) { t.Fatal(msg); var z R; return z, nil }
}

func resetModelAcquireHooks(t *testing.T) {
	t.Helper()
	pAcq, pDet, pInit, pPrep, pVenv, pPoly, pStrata, pHW, pTTY, pIn := modelAcquireFn, modelAcquireDetectEngines, modelAcquireInitInstallation, modelAcquirePrepareEngine, modelAcquirePrepareManagedVenv, modelAcquirePreparePolystrata, modelAcquirePrepareStrata, modelAcquireDetectHardware, modelAcquireIsTTY, modelAcquirePromptReader
	t.Cleanup(func() {
		modelAcquireFn, modelAcquireDetectEngines, modelAcquireInitInstallation, modelAcquirePrepareEngine, modelAcquirePrepareManagedVenv, modelAcquirePreparePolystrata, modelAcquirePrepareStrata, modelAcquireDetectHardware, modelAcquireIsTTY, modelAcquirePromptReader = pAcq, pDet, pInit, pPrep, pVenv, pPoly, pStrata, pHW, pTTY, pIn
	})
}

func makeFakeManagedMLXVenv(t *testing.T, dir string, withVLM bool) []M {
	t.Helper()
	pyPath := filepath.Join(dir, "venv", pick(runtime.GOOS == "windows", filepath.Join("Scripts", "python.exe"), filepath.Join("bin", "python3")))
	writeTestFile(t, pyPath, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	writeTestFile(t, filepath.Join(dir, "venv", "pyvenv.cfg"), []byte("version = 3.12.7\n"), 0o644)
	site := filepath.Join(dir, "venv", "lib", "python3.12", "site-packages")
	writeTestFile(t, filepath.Join(site, "mlx_lm-0.32.2.dist-info", "METADATA"), []byte("Name: mlx-lm\nVersion: 0.32.2\n"), 0o644)
	if withVLM {
		writeTestFile(t, filepath.Join(site, "mlx_vlm-0.8.4.dist-info", "METADATA"), []byte("Name: mlx-vlm\nVersion: 0.8.4\n"), 0o644)
	}
	cand := M{"family": "mlx-lm", "executable": pyPath, "working_directory": dir, "runtime_roots": []string{filepath.Join(dir, "venv")}}
	writeJSONFile(t, filepath.Join(dir, "installation.json"), cand)
	return []M{cand}
}

func captureModelCLI(t *testing.T, args ...string) (int, M, string, string) {
	t.Helper()
	code, outStr, errStr := captureStdio(t, func() int { return runModelAcquire(args) })
	lines := strings.Split(strings.TrimSpace(outStr), "\n")
	want(t, len(lines) == 1 && lines[0] != "", "expected 1 JSON line, got %q (stderr=%q)", outStr, errStr)
	return code, decodeJSONEnv(t, outStr), outStr, errStr
}

func stubMacAcquireEnv(t *testing.T, cands []M) {
	t.Helper()
	resetModelAcquireHooks(t)
	modelAcquireDetectHardware = func(string) modelAcquireHardware {
		return modelAcquireHardware{GOOS: "darwin", GOARCH: "arm64", HasMetal: true}
	}
	modelAcquireIsTTY = func() bool { return false }
	modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
		return &engines.DetectExecution{Details: M{"candidates": cands}}, nil
	}
	modelAcquireFn = func(_ context.Context, o provisioning.ModelAcquireOptions) (M, error) {
		return M{"out": o.OutDir, "model": o.OutDir}, nil
	}
}

func TestModelAcquireWithEngineLifecycle(t *testing.T) {
	tmp := t.TempDir()
	engOf := func(d M) M { return d["details"].(M)["engine"].(M) }
	acq := func(src, out string, extra ...string) (int, M, string, string) {
		return captureModelCLI(t, append([]string{"--source", src, "--out", out, "--with-engine"}, extra...)...)
	}

	stubMacAcquireEnv(t, makeFakeManagedMLXVenv(t, filepath.Join(tmp, "engines", "mlx-lm-0.32.2"), true))
	modelAcquirePrepareManagedVenv = failHook[provisioning.ManagedVenvOptions, M](t, "must not prepare venv")
	c, d, _, _ := acq("model-qwen4-35b-a3b-mlx-4bit", filepath.Join(tmp, "m1"))
	want(t, c == exitOK && engOf(d)["status"] == "already_installed" && engOf(d)["mlx_vlm_version"] == "0.8.4", "already: %d %+v", c, d)

	customOut := filepath.Join(tmp, "custom-llama")
	stubMacAcquireEnv(t, []M{{"family": "llama-cpp", "executable": "/e/llama-server", "version": "prism-b12232-f702476"}})
	var gotPrep provisioning.EnginePrepareOptions
	initOK := false
	modelAcquirePrepareEngine = func(_ context.Context, o provisioning.EnginePrepareOptions) (M, error) {
		gotPrep = o
		return M{"out": o.OutDir, "engine": filepath.Join(o.OutDir, "llama-server")}, nil
	}
	modelAcquireInitInstallation = func(_ context.Context, o engines.InitInstallationOptions) (*engines.InitInstallationExecution, error) {
		initOK = o.Family == "llama-cpp" && o.OutPath == filepath.Join(customOut, "installation.json")
		return &engines.InitInstallationExecution{}, nil
	}
	_, upstreamRel := enginecatalog.Embedded().MustTrack("llama-cpp-upstream")
	c, d, _, _ = acq("model-qwen4-35b-a3b-q4km", filepath.Join(tmp, "models", "q4"), "--engine-out", customOut, "--yes")
	want(t, c == exitOK && initOK && gotPrep.OutDir == customOut && strings.Contains(gotPrep.Source, upstreamRel.Version) && engOf(d)["status"] == "installed", "direct: %d %+v", c, d)

	var gotVenv provisioning.ManagedVenvOptions
	recVenv := func(_ context.Context, o provisioning.ManagedVenvOptions) (M, error) {
		gotVenv = o
		return M{"out": o.OutDir, "installation_path": filepath.Join(o.OutDir, "installation.json")}, nil
	}
	tmpFresh, tmpRep := t.TempDir(), t.TempDir()
	stubMacAcquireEnv(t, nil)
	modelAcquirePrepareManagedVenv = recVenv
	c, d, _, _ = acq("model-qwen4-35b-a3b-mlx-4bit", filepath.Join(tmpFresh, "m2"), "-y")
	want(t, c == exitOK && !gotVenv.Upgrade && gotVenv.OutDir == filepath.Join(tmpFresh, "engines", "mlx-lm-"+provisioning.MLXLMVersion) && slices.Contains(gotVenv.WheelURLs, provisioning.MLXVLMWheelURL) && slices.Equal(gotVenv.Packages, provisioning.ManagedVenvInstallPackages("mlx-lm")) && engOf(d)["status"] == "installed", "fresh: %d %+v", c, gotVenv)
	existing := filepath.Join(tmpRep, "engines", "mlx-lm-repair")
	stubMacAcquireEnv(t, makeFakeManagedMLXVenv(t, existing, false))
	modelAcquirePrepareManagedVenv = recVenv
	c, d, _, _ = acq("model-qwen4-35b-a3b-mlx-4bit", filepath.Join(tmpRep, "m3"), "--yes")
	want(t, c == exitOK && gotVenv.Upgrade && gotVenv.OutDir == existing && slices.Equal(gotVenv.WheelURLs, provisioning.MLXVLMRepairWheelURLs()) && slices.Equal(gotVenv.Packages, provisioning.MLXVLMRepairPackages()) && engOf(d)["status"] == "repaired" && engOf(d)["action"] == "repair_mlx_vlm", "repair: %d %+v", c, gotVenv)

	stubMacAcquireEnv(t, nil)
	modelAcquireIsTTY, modelAcquirePromptReader, modelAcquirePrepareEngine = func() bool { return true }, strings.NewReader("n\n"), failHook[provisioning.EnginePrepareOptions, M](t, "declined")
	c, d, outS, errS := acq("model-qwen4-35b-a3b-q4km", filepath.Join(tmp, "q1"))
	want(t, c == exitOK && !strings.Contains(outS, "[y/N]") && strings.Contains(errS, "[y/N]") && engOf(d)["status"] == "skipped_by_user", "decline: %d %+v", c, d)
	stubMacAcquireEnv(t, nil)
	modelAcquireIsTTY, modelAcquirePromptReader = func() bool { return true }, strings.NewReader("yes\n")
	prepCalled := false
	modelAcquirePrepareEngine = func(_ context.Context, o provisioning.EnginePrepareOptions) (M, error) {
		prepCalled = true
		return M{"out": o.OutDir, "engine": filepath.Join(o.OutDir, "llama-server")}, nil
	}
	modelAcquireInitInstallation = func(context.Context, engines.InitInstallationOptions) (*engines.InitInstallationExecution, error) {
		return &engines.InitInstallationExecution{}, nil
	}
	c, d, _, errS = acq("model-qwen4-35b-a3b-q4km", filepath.Join(tmp, "q2"))
	want(t, c == exitOK && prepCalled && strings.Contains(errS, "[y/N]") && engOf(d)["status"] == "installed", "accept: %d %+v", c, d)
	stubMacAcquireEnv(t, nil)
	modelAcquireDetectHardware = func(string) modelAcquireHardware {
		return modelAcquireHardware{GOOS: "windows", GOARCH: "amd64", HasCUDA: true}
	}
	c, _, _, errS = acq("model-qwen4-35b-a3b-q4km", filepath.Join(tmp, "qw"))
	want(t, c == exitBlocked && strings.Contains(errS, "manual engine setup required"), "manual no-yes: %d %q", c, errS)
	c, d, _, errS = acq("model-qwen4-35b-a3b-q4km", filepath.Join(tmp, "qw"), "--yes")
	want(t, c == exitOK && strings.Contains(errS, "manual engine setup required") && engOf(d)["status"] == "manual_required", "manual yes: %d %+v", c, d)
	devNull := must(os.Open(os.DevNull))(t)
	defer devNull.Close()
	pr, pw, _ := os.Pipe()
	defer func() { _ = pr.Close(); _ = pw.Close() }()
	want(t, !isTerminalFile(devNull) && !isTerminalFile(pr), "devNull/pipe must not be TTY")
	stubMacAcquireEnv(t, nil)
	oldStdin := os.Stdin
	os.Stdin = devNull
	t.Cleanup(func() { os.Stdin = oldStdin })
	modelAcquireIsTTY, modelAcquirePromptReader, modelAcquireFn = defaultModelAcquireIsTTY, devNull, failHook[provisioning.ModelAcquireOptions, M](t, "must not acquire")
	c, d, _, _ = acq("model-qwen4-35b-a3b-q4km", filepath.Join(tmp, "qdn"))
	want(t, c == exitBlocked && stringSliceFromAny(d["limitations"])[0] == "engine_install_confirmation_required", "devnull: %d %+v", c, d)
}

func TestModelAcquireWithEnginePreflightAndResume(t *testing.T) {
	resetModelAcquireHooks(t)
	modelAcquireDetectEngines = failHook[engines.DetectOptions, *engines.DetectExecution](t, "DetectEngines ran")
	modelAcquirePrepareEngine = failHook[provisioning.EnginePrepareOptions, M](t, "PrepareEngine ran")
	modelAcquirePrepareStrata = failHook[provisioning.StrataPrepareOptions, M](t, "PrepareStrata ran")
	modelAcquirePreparePolystrata = failHook[provisioning.PolystrataPrepareOptions, M](t, "PreparePolystrata ran")
	modelAcquireFn = failHook[provisioning.ModelAcquireOptions, M](t, "AcquireModel ran")
	c, d, _, _ := captureModelCLI(t, "--source", "model-qwen4-35b-a3b-q4km", "--out", t.TempDir(), "--with-engine", "-y")
	want(t, c == exitBlocked && stringSliceFromAny(d["limitations"])[0] == "output_exists", "existing: %d %+v", c, d)
	c, d, _, e := captureModelCLI(t, "--source", "polystrata-qwen38-iq3-s", "--out", filepath.Join(t.TempDir(), "ps"), "--with-engine")
	want(t, c == exitBlocked && d["details"].(M)["field"] == "model_source" && strings.Contains(stringField(d["details"].(M), "reason"), "acquire-polystrata") && !strings.Contains(e, "[y/N]"), "polystrata: %d %+v", c, d)
	for _, src := range []string{"model-qwen4-35b-a3b-q4km", "model-qwen4-35b-a3b-mlx-4bit"} {
		dir := filepath.Join(t.TempDir(), src)
		writeTestFile(t, filepath.Join(dir, "source.json"), []byte(`{"status":"prepared"}`), 0o644)
		c, d, _, _ := captureModelCLI(t, "--source", src, "--out", dir, "--resume", "--with-engine", "-y")
		want(t, c == exitBlocked && stringSliceFromAny(d["limitations"])[0] == "output_exists", "resume %s: %d %+v", src, c, d)
	}
	stubMacAcquireEnv(t, []M{{"family": "llama-cpp", "executable": "/opt/llama-server", "version": "b12973"}})
	calls := 0
	modelAcquireFn = func(context.Context, provisioning.ModelAcquireOptions) (M, error) {
		calls++
		return M{"status": "prepared"}, nil
	}
	partDir := filepath.Join(t.TempDir(), "partial")
	writeTestFile(t, filepath.Join(partDir, "Qwen4-35B-A3B-Q4_K_M.gguf.part"), []byte("partial"), 0o644)
	c, d, _, _ = captureModelCLI(t, "--source", "model-qwen4-35b-a3b-q4km", "--out", partDir, "--resume", "--with-engine", "-y")
	want(t, c == exitOK && calls == 1, "partial resume: %d calls=%d %+v", c, calls, d)
}

func TestModelAcquireAutoResolveAndRequirePinned(t *testing.T) {
	tmp := t.TempDir()
	const unpinned = "https://huggingface.co/org/repo/blob/main/m.gguf"
	resetModelAcquireHooks(t)
	var gotOpts provisioning.ModelAcquireOptions
	modelAcquireFn = func(_ context.Context, o provisioning.ModelAcquireOptions) (M, error) {
		gotOpts = o
		if err := provisioning.PreflightModelAcquire(o); err != nil {
			return nil, err
		}
		return M{"out": o.OutDir, "model": o.OutDir}, nil
	}
	c, _, _, _ := captureModelCLI(t, "--source", unpinned, "--out", filepath.Join(tmp, "auto"))
	want(t, c == exitOK && !gotOpts.RequirePinned && gotOpts.Source == unpinned, "default auto-resolve: code=%d opts=%+v", c, gotOpts)

	modelAcquireFn = provisioning.AcquireModel
	c, d, _, _ := captureModelCLI(t, "--source", unpinned, "--out", filepath.Join(tmp, "pinned"), "--require-pinned")
	want(t, c == 2 && d["status"] == "blocked" && stringSliceFromAny(d["limitations"])[0] == "invalid_model_source", "require-pinned: code=%d doc=%+v", c, d)

	stubMacAcquireEnv(t, []M{{"family": "llama-cpp", "executable": "/e/llama-server", "version": "b12973"}})
	modelAcquireFn = func(_ context.Context, o provisioning.ModelAcquireOptions) (M, error) {
		gotOpts = o
		if err := provisioning.PreflightModelAcquire(o); err != nil {
			return nil, err
		}
		return M{"out": o.OutDir, "model": o.OutDir}, nil
	}
	c, d, _, _ = captureModelCLI(t, "--source", unpinned, "--out", filepath.Join(tmp, "auto-eng"), "--with-engine")
	want(t, c == exitOK && !gotOpts.RequirePinned && gotOpts.Source == unpinned && d["details"].(M)["engine"].(M)["status"] == "already_installed", "with-engine auto-resolve: code=%d opts=%+v doc=%+v", c, gotOpts, d)
}
