package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
)

func captureModelCLI(t *testing.T, args []string) (int, map[string]any, string, string) {
	t.Helper()
	oldOut, oldErr := os.Stdout, os.Stderr
	outR, outW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	errR, errW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout, os.Stderr = outW, errW
	defer func() { os.Stdout, os.Stderr = oldOut, oldErr }()

	var outBuf, errBuf bytes.Buffer
	outDone, errDone := make(chan struct{}), make(chan struct{})
	go func() { _, _ = io.Copy(&outBuf, outR); close(outDone) }()
	go func() { _, _ = io.Copy(&errBuf, errR); close(errDone) }()

	code := runModelAcquire(args)
	_ = outW.Close()
	_ = errW.Close()
	<-outDone
	<-errDone
	_ = outR.Close()
	_ = errR.Close()

	stdoutStr, stderrStr := outBuf.String(), errBuf.String()
	lines := strings.Split(strings.TrimSpace(stdoutStr), "\n")
	if len(lines) != 1 || lines[0] == "" {
		t.Fatalf("expected single canonical JSON line on stdout, got %q (stderr=%q)", stdoutStr, stderrStr)
	}
	var doc map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &doc); err != nil {
		t.Fatalf("invalid stdout JSON: %v\nstdout=%s\nstderr=%s", err, stdoutStr, stderrStr)
	}
	return code, doc, stdoutStr, stderrStr
}

func resetModelAcquireHooks(t *testing.T) {
	t.Helper()
	pAcq, pDet, pInit := modelAcquireFn, modelAcquireDetectEngines, modelAcquireInitInstallation
	pPrep, pVenv := modelAcquirePrepareEngine, modelAcquirePrepareManagedVenv
	pPoly, pStrata := modelAcquirePreparePolystrata, modelAcquirePrepareStrata
	pHW, pTTY, pIn := modelAcquireDetectHardware, modelAcquireIsTTY, modelAcquirePromptReader
	t.Cleanup(func() {
		modelAcquireFn, modelAcquireDetectEngines, modelAcquireInitInstallation = pAcq, pDet, pInit
		modelAcquirePrepareEngine, modelAcquirePrepareManagedVenv = pPrep, pVenv
		modelAcquirePreparePolystrata, modelAcquirePrepareStrata = pPoly, pStrata
		modelAcquireDetectHardware, modelAcquireIsTTY, modelAcquirePromptReader = pHW, pTTY, pIn
	})
}

func makeFakeManagedMLXVenv(t *testing.T, dir string, withVLM bool) {
	t.Helper()
	pyPath := filepath.Join(dir, "venv", "bin", "python3")
	if err := os.MkdirAll(filepath.Dir(pyPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pyPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "venv", "pyvenv.cfg"), []byte("version = 3.12.7\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	siteDir := filepath.Join(dir, "venv", "lib", "python3.12", "site-packages")
	lmMeta := filepath.Join(siteDir, "mlx_lm-0.32.2.dist-info", "METADATA")
	if err := os.MkdirAll(filepath.Dir(lmMeta), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lmMeta, []byte("Name: mlx-lm\nVersion: 0.32.2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if withVLM {
		vlmMeta := filepath.Join(siteDir, "mlx_vlm-0.8.4.dist-info", "METADATA")
		if err := os.MkdirAll(filepath.Dir(vlmMeta), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(vlmMeta, []byte("Name: mlx-vlm\nVersion: 0.8.4\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	inst := map[string]any{
		"family": "mlx-lm", "executable": pyPath, "working_directory": dir,
		"runtime_roots": []string{filepath.Join(dir, "venv")},
	}
	raw, _ := json.Marshal(inst)
	if err := os.WriteFile(filepath.Join(dir, "installation.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestModelAcquireWithoutWithEngineUnchanged(t *testing.T) {
	resetModelAcquireHooks(t)
	detectCalled := false
	modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
		detectCalled = true
		return nil, nil
	}
	modelAcquireFn = func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		return map[string]any{"out": opts.OutDir, "model": filepath.Join(opts.OutDir, "m.gguf")}, nil
	}
	outDir := filepath.Join(t.TempDir(), "m")
	code, doc, _, _ := captureModelCLI(t, []string{"--source", "model-qwen4-35b-a3b-q4km", "--out", outDir})
	if code != exitOK || detectCalled {
		t.Fatalf("code=%d detectCalled=%v doc=%+v", code, detectCalled, doc)
	}
	details := doc["details"].(map[string]any)
	if _, hasEngine := details["engine"]; hasEngine {
		t.Fatalf("default acquire must not include details.engine: %+v", details)
	}
}

func TestModelAcquireWithEngineAlreadyInstalled(t *testing.T) {
	resetModelAcquireHooks(t)
	tmp := t.TempDir()
	readyMLXDir := filepath.Join(tmp, "engines", "mlx-lm-0.32.2")
	makeFakeManagedMLXVenv(t, readyMLXDir, true)

	modelAcquireDetectHardware = func(string) modelAcquireHardware {
		return modelAcquireHardware{GOOS: "darwin", GOARCH: "arm64", HasMetal: true}
	}
	modelAcquireIsTTY = func() bool { return false }
	modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
		return &engines.DetectExecution{Details: map[string]any{
			"candidates": []map[string]any{{
				"family": "mlx-lm", "executable": filepath.Join(readyMLXDir, "venv", "bin", "python3"),
				"working_directory": readyMLXDir, "runtime_roots": []string{filepath.Join(readyMLXDir, "venv")},
			}},
		}}, nil
	}
	modelAcquirePrepareManagedVenv = func(context.Context, provisioning.ManagedVenvOptions) (map[string]any, error) {
		t.Fatal("PrepareManagedVenv must not run when mlx-lm + mlx-vlm already satisfied")
		return nil, nil
	}
	modelAcquireFn = func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		return map[string]any{"out": opts.OutDir, "model": opts.OutDir}, nil
	}

	outDir := filepath.Join(tmp, "qwen4-mlx")
	code, doc, _, _ := captureModelCLI(t, []string{"--source", "model-qwen4-35b-a3b-mlx-4bit", "--out", outDir, "--with-engine"})
	if code != exitOK {
		t.Fatalf("expected exitOK, got %d doc=%+v", code, doc)
	}
	eng := doc["details"].(map[string]any)["engine"].(map[string]any)
	if eng["status"] != "already_installed" || eng["family"] != "mlx-lm" || eng["mlx_vlm_version"] != "0.8.4" {
		t.Fatalf("unexpected engine details: %+v", eng)
	}
}

func TestModelAcquireWithEngineNonTTYRequiresYes(t *testing.T) {
	resetModelAcquireHooks(t)
	tmp := t.TempDir()
	modelAcquireDetectHardware = func(string) modelAcquireHardware {
		return modelAcquireHardware{GOOS: "darwin", GOARCH: "arm64", HasMetal: true}
	}
	modelAcquireIsTTY = func() bool { return false }
	modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
		return &engines.DetectExecution{Details: map[string]any{"candidates": []map[string]any{}}}, nil
	}
	modelAcquireFn = func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error) {
		t.Fatal("AcquireModel must not run when non-TTY confirmation is required")
		return nil, nil
	}

	outDir := filepath.Join(tmp, "qwen4")
	code, doc, _, _ := captureModelCLI(t, []string{"--source", "model-qwen4-35b-a3b-q4km", "--out", outDir, "--with-engine"})
	if code != exitBlocked || doc["status"] != "blocked" {
		t.Fatalf("expected exitBlocked, got %d doc=%+v", code, doc)
	}
	lims := doc["limitations"].([]any)
	if len(lims) != 1 || lims[0] != "engine_install_confirmation_required" {
		t.Fatalf("unexpected limitations: %+v", lims)
	}
	eng := doc["details"].(map[string]any)["engine"].(map[string]any)
	if eng["action"] != "install" || eng["family"] != "llama-cpp" || eng["version"] != provisioning.UpstreamLlamaB12973Version {
		t.Fatalf("unexpected planned engine action: %+v", eng)
	}
}

func TestModelAcquireWithEngineYesDirectInstallAndInit(t *testing.T) {
	resetModelAcquireHooks(t)
	tmp := t.TempDir()
	customEngineOut := filepath.Join(tmp, "custom-llama")

	modelAcquireDetectHardware = func(string) modelAcquireHardware {
		return modelAcquireHardware{GOOS: "darwin", GOARCH: "arm64", HasMetal: true}
	}
	modelAcquireIsTTY = func() bool { return false }
	modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
		// Older PrismML build must NOT satisfy Qwen4 GGUF!
		return &engines.DetectExecution{Details: map[string]any{
			"candidates": []map[string]any{{
				"family": "llama-cpp", "executable": "/engines/llama-cpp-prism-b12232/llama-server",
				"version": "prism-b12232-f702476",
			}},
		}}, nil
	}
	var gotPrepOpts provisioning.EnginePrepareOptions
	var initCalled bool
	modelAcquirePrepareEngine = func(_ context.Context, opts provisioning.EnginePrepareOptions) (map[string]any, error) {
		gotPrepOpts = opts
		return map[string]any{"out": opts.OutDir, "engine": filepath.Join(opts.OutDir, "llama-server")}, nil
	}
	modelAcquireInitInstallation = func(_ context.Context, opts engines.InitInstallationOptions) (*engines.InitInstallationExecution, error) {
		initCalled = true
		if opts.Family != "llama-cpp" || opts.OutPath != filepath.Join(customEngineOut, "installation.json") {
			t.Errorf("unexpected InitInstallation opts: %+v", opts)
		}
		return &engines.InitInstallationExecution{ExitCode: 0}, nil
	}
	modelAcquireFn = func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
		return map[string]any{"out": opts.OutDir, "model": filepath.Join(opts.OutDir, "qwen4.gguf")}, nil
	}

	outDir := filepath.Join(tmp, "models", "qwen4")
	code, doc, _, _ := captureModelCLI(t, []string{
		"--source", "model-qwen4-35b-a3b-q4km", "--out", outDir,
		"--with-engine", "--engine-out", customEngineOut, "--yes",
	})
	if code != exitOK || !initCalled || gotPrepOpts.OutDir != customEngineOut || !strings.Contains(gotPrepOpts.Source, "b12973") {
		t.Fatalf("code=%d initCalled=%v prep=%+v doc=%+v", code, initCalled, gotPrepOpts, doc)
	}
	eng := doc["details"].(map[string]any)["engine"].(map[string]any)
	if eng["status"] != "installed" || eng["family"] != "llama-cpp" || eng["out_dir"] != customEngineOut {
		t.Fatalf("unexpected engine result: %+v", eng)
	}
}

func TestModelAcquireWithEngineYesManagedVenvAndRepair(t *testing.T) {
	t.Run("fresh mlx-lm install includes mlx-vlm", func(t *testing.T) {
		resetModelAcquireHooks(t)
		tmp := t.TempDir()
		modelAcquireDetectHardware = func(string) modelAcquireHardware {
			return modelAcquireHardware{GOOS: "darwin", GOARCH: "arm64", HasMetal: true}
		}
		modelAcquireIsTTY = func() bool { return false }
		modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
			return &engines.DetectExecution{Details: map[string]any{"candidates": []map[string]any{}}}, nil
		}
		var gotVenv provisioning.ManagedVenvOptions
		modelAcquirePrepareManagedVenv = func(_ context.Context, opts provisioning.ManagedVenvOptions) (map[string]any, error) {
			gotVenv = opts
			return map[string]any{"out": opts.OutDir, "installation_path": filepath.Join(opts.OutDir, "installation.json")}, nil
		}
		modelAcquireFn = func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
			return map[string]any{"out": opts.OutDir, "model": opts.OutDir}, nil
		}

		outDir := filepath.Join(tmp, "qwen4-mlx")
		code, doc, _, _ := captureModelCLI(t, []string{"--source", "model-qwen4-35b-a3b-mlx-4bit", "--out", outDir, "--with-engine", "-y"})
		wantDir := filepath.Join(tmp, "engines", "mlx-lm-"+provisioning.MLXLMVersion)
		if code != exitOK || gotVenv.Upgrade || gotVenv.OutDir != wantDir ||
			!slices.Contains(gotVenv.WheelURLs, provisioning.MLXVLMWheelURL) ||
			!slices.Equal(gotVenv.Packages, provisioning.ManagedVenvInstallPackages("mlx-lm")) {
			t.Fatalf("code=%d gotVenv=%+v doc=%+v", code, gotVenv, doc)
		}
		eng := doc["details"].(map[string]any)["engine"].(map[string]any)
		if eng["status"] != "installed" || eng["family"] != "mlx-lm" {
			t.Fatalf("unexpected engine result: %+v", eng)
		}
	})

	t.Run("in-place mlx-vlm repair on existing managed mlx-lm venv", func(t *testing.T) {
		resetModelAcquireHooks(t)
		tmp := t.TempDir()
		existingMLXDir := filepath.Join(tmp, "engines", "mlx-lm-0.32.2")
		makeFakeManagedMLXVenv(t, existingMLXDir, false)

		modelAcquireDetectHardware = func(string) modelAcquireHardware {
			return modelAcquireHardware{GOOS: "darwin", GOARCH: "arm64", HasMetal: true}
		}
		modelAcquireIsTTY = func() bool { return false }
		modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
			return &engines.DetectExecution{Details: map[string]any{
				"candidates": []map[string]any{{
					"family": "mlx-lm", "executable": filepath.Join(existingMLXDir, "venv", "bin", "python3"),
					"working_directory": existingMLXDir, "runtime_roots": []string{filepath.Join(existingMLXDir, "venv")},
				}},
			}}, nil
		}
		var gotVenv provisioning.ManagedVenvOptions
		modelAcquirePrepareManagedVenv = func(_ context.Context, opts provisioning.ManagedVenvOptions) (map[string]any, error) {
			gotVenv = opts
			return map[string]any{"out": opts.OutDir, "installation_path": filepath.Join(opts.OutDir, "installation.json")}, nil
		}
		modelAcquireFn = func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
			return map[string]any{"out": opts.OutDir, "model": opts.OutDir}, nil
		}

		outDir := filepath.Join(tmp, "qwen4-mlx")
		code, doc, _, _ := captureModelCLI(t, []string{"--source", "model-qwen4-35b-a3b-mlx-4bit", "--out", outDir, "--with-engine", "--yes"})
		if code != exitOK || !gotVenv.Upgrade || gotVenv.OutDir != existingMLXDir ||
			!slices.Equal(gotVenv.WheelURLs, provisioning.MLXVLMRepairWheelURLs()) ||
			!slices.Equal(gotVenv.Packages, provisioning.MLXVLMRepairPackages()) {
			t.Fatalf("code=%d gotVenv=%+v doc=%+v", code, gotVenv, doc)
		}
		eng := doc["details"].(map[string]any)["engine"].(map[string]any)
		if eng["status"] != "repaired" || eng["action"] != "repair_mlx_vlm" || eng["mlx_vlm_version"] != provisioning.MLXVLMVersion {
			t.Fatalf("unexpected repair details: %+v", eng)
		}
	})
}

func TestModelAcquireWithEngineTTYPromptAndManualOnly(t *testing.T) {
	t.Run("TTY decline skips engine install but downloads model", func(t *testing.T) {
		resetModelAcquireHooks(t)
		tmp := t.TempDir()
		modelAcquireDetectHardware = func(string) modelAcquireHardware {
			return modelAcquireHardware{GOOS: "darwin", GOARCH: "arm64", HasMetal: true}
		}
		modelAcquireIsTTY = func() bool { return true }
		modelAcquirePromptReader = strings.NewReader("n\n")
		modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
			return &engines.DetectExecution{Details: map[string]any{"candidates": []map[string]any{}}}, nil
		}
		modelAcquirePrepareEngine = func(context.Context, provisioning.EnginePrepareOptions) (map[string]any, error) {
			t.Fatal("PrepareEngine must not run when user declines")
			return nil, nil
		}
		modelAcquireFn = func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
			return map[string]any{"out": opts.OutDir, "model": filepath.Join(opts.OutDir, "m.gguf")}, nil
		}

		outDir := filepath.Join(tmp, "qwen4")
		code, doc, stdoutStr, stderrStr := captureModelCLI(t, []string{"--source", "model-qwen4-35b-a3b-q4km", "--out", outDir, "--with-engine"})
		if code != exitOK || strings.Contains(stdoutStr, "[y/N]") || !strings.Contains(stderrStr, "[y/N]") {
			t.Fatalf("prompt must go to stderr only: code=%d stdout=%q stderr=%q", code, stdoutStr, stderrStr)
		}
		eng := doc["details"].(map[string]any)["engine"].(map[string]any)
		if eng["status"] != "skipped_by_user" || eng["family"] != "llama-cpp" {
			t.Fatalf("unexpected engine status: %+v", eng)
		}
	})

	t.Run("TTY accept installs engine then downloads model", func(t *testing.T) {
		resetModelAcquireHooks(t)
		tmp := t.TempDir()
		modelAcquireDetectHardware = func(string) modelAcquireHardware {
			return modelAcquireHardware{GOOS: "darwin", GOARCH: "arm64", HasMetal: true}
		}
		modelAcquireIsTTY = func() bool { return true }
		modelAcquirePromptReader = strings.NewReader("yes\n")
		modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
			return &engines.DetectExecution{Details: map[string]any{"candidates": []map[string]any{}}}, nil
		}
		prepCalled := false
		modelAcquirePrepareEngine = func(_ context.Context, opts provisioning.EnginePrepareOptions) (map[string]any, error) {
			prepCalled = true
			return map[string]any{"out": opts.OutDir, "engine": filepath.Join(opts.OutDir, "llama-server")}, nil
		}
		modelAcquireInitInstallation = func(context.Context, engines.InitInstallationOptions) (*engines.InitInstallationExecution, error) {
			return &engines.InitInstallationExecution{ExitCode: 0}, nil
		}
		modelAcquireFn = func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
			return map[string]any{"out": opts.OutDir, "model": filepath.Join(opts.OutDir, "m.gguf")}, nil
		}

		outDir := filepath.Join(tmp, "qwen4")
		code, doc, _, stderrStr := captureModelCLI(t, []string{"--source", "model-qwen4-35b-a3b-q4km", "--out", outDir, "--with-engine"})
		if code != exitOK || !prepCalled || !strings.Contains(stderrStr, "[y/N]") {
			t.Fatalf("code=%d prepCalled=%v stderr=%q doc=%+v", code, prepCalled, stderrStr, doc)
		}
		eng := doc["details"].(map[string]any)["engine"].(map[string]any)
		if eng["status"] != "installed" {
			t.Fatalf("unexpected engine status: %+v", eng)
		}
	})

	t.Run("manual-only platform (Windows Qwen4 GGUF)", func(t *testing.T) {
		resetModelAcquireHooks(t)
		tmp := t.TempDir()
		modelAcquireDetectHardware = func(string) modelAcquireHardware {
			return modelAcquireHardware{GOOS: "windows", GOARCH: "amd64", HasCUDA: true}
		}
		modelAcquireIsTTY = func() bool { return false }
		modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
			return &engines.DetectExecution{Details: map[string]any{"candidates": []map[string]any{}}}, nil
		}
		modelAcquireFn = func(_ context.Context, opts provisioning.ModelAcquireOptions) (map[string]any, error) {
			return map[string]any{"out": opts.OutDir, "model": filepath.Join(opts.OutDir, "qwen4.gguf")}, nil
		}

		outDir := filepath.Join(tmp, "qwen4-win")
		codeBlock, docBlock, _, errBlock := captureModelCLI(t, []string{"--source", "model-qwen4-35b-a3b-q4km", "--out", outDir, "--with-engine"})
		if codeBlock != exitBlocked || !strings.Contains(errBlock, "manual engine setup required") {
			t.Fatalf("expected blocked without --yes: code=%d err=%q doc=%+v", codeBlock, errBlock, docBlock)
		}

		codeYes, docYes, _, errYes := captureModelCLI(t, []string{"--source", "model-qwen4-35b-a3b-q4km", "--out", outDir, "--with-engine", "--yes"})
		if codeYes != exitOK || !strings.Contains(errYes, "manual engine setup required") {
			t.Fatalf("expected exitOK with --yes: code=%d err=%q doc=%+v", codeYes, errYes, docYes)
		}
		eng := docYes["details"].(map[string]any)["engine"].(map[string]any)
		if eng["status"] != "manual_required" || eng["family"] != "llama-cpp" {
			t.Fatalf("unexpected manual_required details: %+v", eng)
		}
	})
}

func TestDefaultModelAcquireIsTTYRejectsDevNullAndPipe(t *testing.T) {
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer devNull.Close()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pr.Close(); _ = pw.Close() }()
	if isTerminalFile(devNull) || isTerminalFile(pr) {
		t.Fatalf("expected non-TTY for %s and pipe read end", os.DevNull)
	}

	resetModelAcquireHooks(t)
	oldStdin := os.Stdin
	os.Stdin = devNull
	t.Cleanup(func() { os.Stdin = oldStdin })
	modelAcquireIsTTY, modelAcquirePromptReader = defaultModelAcquireIsTTY, devNull
	modelAcquireDetectHardware = func(string) modelAcquireHardware {
		return modelAcquireHardware{GOOS: "darwin", GOARCH: "arm64", HasMetal: true}
	}
	modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
		return &engines.DetectExecution{Details: map[string]any{"candidates": []map[string]any{}}}, nil
	}
	modelAcquireFn = func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error) {
		t.Fatal("AcquireModel must not run when stdin is /dev/null without --yes")
		return nil, nil
	}
	code, doc, _, _ := captureModelCLI(t, []string{"--source", "model-qwen4-35b-a3b-q4km", "--out", filepath.Join(t.TempDir(), "qwen4-devnull"), "--with-engine"})
	if lims, _ := doc["limitations"].([]any); code != exitBlocked || doc["status"] != "blocked" || len(lims) != 1 || lims[0] != "engine_install_confirmation_required" {
		t.Fatalf("expected exitBlocked engine_install_confirmation_required for /dev/null stdin, got code=%d doc=%+v", code, doc)
	}
}

func forbidEngineAndAcquire(t *testing.T, ctxMsg string) {
	t.Helper()
	modelAcquireDetectEngines = func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
		t.Fatalf("DetectEngines must not run: %s", ctxMsg)
		return nil, nil
	}
	modelAcquirePrepareEngine = func(context.Context, provisioning.EnginePrepareOptions) (map[string]any, error) {
		t.Fatalf("PrepareEngine must not run: %s", ctxMsg)
		return nil, nil
	}
	modelAcquirePrepareStrata = func(context.Context, provisioning.StrataPrepareOptions) (map[string]any, error) {
		t.Fatalf("PrepareStrata must not run: %s", ctxMsg)
		return nil, nil
	}
	modelAcquirePreparePolystrata = func(context.Context, provisioning.PolystrataPrepareOptions) (map[string]any, error) {
		t.Fatalf("PreparePolystrata must not run: %s", ctxMsg)
		return nil, nil
	}
	modelAcquireFn = func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error) {
		t.Fatalf("AcquireModel must not run: %s", ctxMsg)
		return nil, nil
	}
}

func TestModelAcquireWithEnginePreflightRunsBeforeEngineInstall(t *testing.T) {
	t.Run("existing out dir fails with output_exists before engine install", func(t *testing.T) {
		resetModelAcquireHooks(t)
		forbidEngineAndAcquire(t, "output_exists preflight")
		code, doc, _, _ := captureModelCLI(t, []string{"--source", "model-qwen4-35b-a3b-q4km", "--out", t.TempDir(), "--with-engine", "-y"})
		if lims, _ := doc["limitations"].([]any); code != exitBlocked || doc["status"] != "blocked" || len(lims) != 1 || lims[0] != "output_exists" {
			t.Fatalf("expected exitBlocked output_exists, got code=%d doc=%+v", code, doc)
		}
	})

	t.Run("polystrata catalog id fails before engine prompt or install", func(t *testing.T) {
		resetModelAcquireHooks(t)
		forbidEngineAndAcquire(t, "PolyStrata-only catalog ID")
		code, doc, _, stderrStr := captureModelCLI(t, []string{"--source", "polystrata-qwen38-iq3-s", "--out", filepath.Join(t.TempDir(), "ps-out"), "--with-engine"})
		details, _ := doc["details"].(map[string]any)
		reason, _ := details["reason"].(string)
		if code != exitBlocked || doc["status"] != "blocked" || details["field"] != "model_source" ||
			!strings.Contains(reason, "acquire-polystrata") || strings.Contains(stderrStr, "[y/N]") {
			t.Fatalf("expected PolyStrata ContractError before prompt/install: code=%d doc=%+v stderr=%q", code, doc, stderrStr)
		}
	})
}
