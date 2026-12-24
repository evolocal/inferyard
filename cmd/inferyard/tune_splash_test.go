package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/tuning"
)

func makeFakeSplashCLILayout(t *testing.T) (instFile, splashBin, modelDir string) {
	t.Helper()
	tmp := t.TempDir()
	splashRoot := filepath.Join(tmp, "splash-1.9.1")
	splashBin = filepath.Join(splashRoot, "splash")
	writeTestFile(t, splashBin, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	writeTestFile(t, filepath.Join(splashRoot, "install", "launcher.py"), []byte("# stub\n"), 0o644)

	rootReal, _ := filepath.EvalSymlinks(splashRoot)
	binReal := filepath.Join(rootReal, "splash")

	instFile = filepath.Join(rootReal, "installation.json")
	writeJSONFile(t, instFile, map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            "splash",
		"executable":        binReal,
		"working_directory": rootReal,
		"runtime_roots":     []string{rootReal},
		"environment":       map[string]any{},
	})

	modelDir = filepath.Join(tmp, "Qwen4-35B-A3B-4bit")
	writeJSONFile(t, filepath.Join(modelDir, "config.json"), map[string]any{
		"model_type":        "qwen4",
		"num_local_experts": 128,
	})
	writeTestFile(t, filepath.Join(modelDir, "model.safetensors"), make([]byte, 4096), 0o644)
	return instFile, binReal, modelDir
}

func TestTuneSplashHelpAndFlagValidation(t *testing.T) {
	code, out, _ := captureStdio(t, func() int { return run([]string{"tune", "--help"}) })
	want(t, code == 0 && strings.Contains(out, "usage: inferyard tune <strata|splash|llama-cpp|mlx-lm|vllm>"), "tune --help: code=%d out=%s", code, out)

	code, out, _ = captureStdio(t, func() int { return run([]string{"tune", "splash", "--help"}) })
	for _, flag := range []string{"usage: inferyard tune splash", "-plan", "-mode", "-goal", "-use", "-allow-small-differences", "-allow-lossy", "-minutes", "-boot-timeout", "-out", "-json", "-engine", "-installation"} {
		want(t, code == 0 && strings.Contains(out, flag), "tune splash --help missing %q: code=%d out=%s", flag, code, out)
	}

	_, _, modelDir := makeFakeSplashCLILayout(t)
	for _, bad := range [][]string{
		{"tune", "splash", "--model", modelDir, "--goal", "bogus"},
		{"tune", "splash", "--model", modelDir, "--goal", "room:10240"},
		{"tune", "splash", "--model", modelDir, "--mode", "ultra"},
		{"tune", "splash", "--model", modelDir, "--use", "image"},
		{"tune", "splash", "--model", modelDir, "--context", "0"},
		{"tune", "splash", "--model", modelDir, "--minutes", "-1"},
		{"tune", "splash", "--model", modelDir, "--boot-timeout", "-5"},
		{"tune", "splash", "--model", modelDir, "--engine", "/tmp/a", "--installation", "/tmp/b"},
		{"tune", "splash", "--model", filepath.Join(t.TempDir(), "missing.gguf"), "--plan"},
	} {
		c, _, _ := captureStdio(t, func() int { return run(bad) })
		want(t, c == exitBlocked, "expected blocked for %v, got %d", bad, c)
	}
}

func TestTuneSplashPlanJSONAndRunWithStub(t *testing.T) {
	instFile, splashBin, modelDir := makeFakeSplashCLILayout(t)

	origPlan := splashTunePlanFn
	origRun := splashTuneRunFn
	t.Cleanup(func() {
		splashTunePlanFn = origPlan
		splashTuneRunFn = origRun
	})

	var capturedPlanReq tuning.SplashTuneRequest
	splashTunePlanFn = func(ctx context.Context, req tuning.SplashTuneRequest) (tuning.AutoTunePlan, error) {
		capturedPlanReq = req
		// Inject host facts so test is deterministic on any OS/CPU while running real PlanSplashTune logic!
		facts, err := tuning.InspectSplashModelFacts(req.ModelPath, req.BaseExtraArgs)
		if err != nil {
			return tuning.AutoTunePlan{}, err
		}
		facts.AppleSiliconGen = 5
		facts.TotalRAMBytes = 64 * 1024 * 1024 * 1024
		req.FactsOverride = &facts
		return tuning.PlanSplashTune(ctx, req)
	}

	// 1. --plan --json via --installation
	code, planOut, errOut := captureStdio(t, func() int {
		return run([]string{
			"tune", "splash",
			"--installation", instFile,
			"--model", modelDir,
			"--context", "16384",
			"--mode", "thorough",
			"--goal", "speed",
			"--use", "coding",
			"--allow-small-differences",
			"--allow-lossy",
			"--plan", "--json",
		})
	})
	want(t, code == 0, "plan json failed: code=%d err=%s out=%s", code, errOut, planOut)
	env := decodeJSONEnv(t, planOut)
	want(t, env["status"] == "planned", "status = %v, want planned", env["status"])
	want(t, capturedPlanReq.Executable == splashBin && capturedPlanReq.ContextSize == 16384 &&
		capturedPlanReq.Options.Mode == "thorough" && capturedPlanReq.Options.Use == "coding" &&
		capturedPlanReq.Options.AllowSmallDifferences && capturedPlanReq.Options.AllowLossy,
		"captured plan req mismatch: %+v", capturedPlanReq)
	det, _ := env["details"].(map[string]any)
	planObj, _ := det["plan"].(map[string]any)
	tryRaw, _ := planObj["try"].([]any)
	want(t, len(tryRaw) >= 5, "expected multiple planned Qwen4 arms, got %d (%+v)", len(tryRaw), planObj)

	// 2. --plan human output via --engine direct binary path
	code, humanPlan, errOut := captureStdio(t, func() int {
		return run([]string{"tune", "splash", "--engine", splashBin, "--model", modelDir, "--plan"})
	})
	want(t, code == 0 && strings.Contains(humanPlan, "Splash Auto-Tune Plan:") && strings.Contains(humanPlan, "kv_bf16"),
		"human plan mismatch: code=%d out=%q err=%q", code, humanPlan, errOut)

	// 3. Full run with --out and --json
	splashTuneRunFn = func(_ context.Context, req tuning.SplashTuneRequest, onProgress func(tuning.AutoTuneProgress)) (tuning.AutoTuneResult, error) {
		if onProgress != nil {
			onProgress(tuning.AutoTuneProgress{Phase: "evaluating", Step: 1, TotalSteps: 2, CurrentArm: "kv_bf16"})
		}
		gain, base, chosen := 18.0, 50.0, 59.0
		ov := tuning.AutoTuneOverlay{
			Source:           "splash_auto",
			AnswerClass:      "exact",
			Mode:             req.Options.Mode,
			Use:              req.Options.Use,
			Goal:             req.Options.Goal,
			GainPct:          &gain,
			BaseDecodeTokS:   &base,
			ChosenDecodeTokS: &chosen,
			Pairs:            4,
			FasterPairs:      4,
			Args:             map[string]any{"--kv-format": "bf16", "--expert-memory": "off"},
		}
		return tuning.AutoTuneResult{
			Outcome:          "tuned",
			Supported:        true,
			Overlay:          ov,
			GainPct:          &gain,
			BaseDecodeTokS:   &base,
			ChosenDecodeTokS: &chosen,
			Pairs:            4,
			FasterPairs:      4,
			AnswerClass:      "exact",
		}, nil
	}

	outFile := filepath.Join(t.TempDir(), "splash-tuned.json")
	code, runOut, errOut := captureStdio(t, func() int {
		return run([]string{
			"tune", "splash",
			"--engine-dir", filepath.Dir(splashBin),
			"--model", modelDir,
			"--boot-timeout", "90",
			"--minutes", "5",
			"--out", outFile,
			"--json",
		})
	})
	want(t, code == 0, "run json failed: code=%d err=%s out=%s", code, errOut, runOut)
	runEnv := decodeJSONEnv(t, runOut)
	want(t, runEnv["status"] == "tuned", "run status = %v, want tuned", runEnv["status"])
	runDet, _ := runEnv["details"].(map[string]any)
	cliArgs := stringSliceFromAny(runDet["cli_args"])
	want(t, slices.Equal(cliArgs, []string{"--expert-memory", "off", "--kv-format", "bf16"}), "cli_args = %v", cliArgs)

	raw, err := os.ReadFile(outFile)
	noErr(t, err)
	var artifact map[string]any
	noErr(t, json.Unmarshal(raw, &artifact))
	want(t, artifact["source"] == "splash_auto" && artifact["outcome"] == "tuned", "artifact = %+v", artifact)

	// 4. Full run human output prints summary and valid flags without invalid `inferyard config create --extra-arg`.
	code, humanRun, errOut := captureStdio(t, func() int {
		return run([]string{
			"tune", "splash",
			"--installation", instFile,
			"--model", modelDir,
		})
	})
	want(t, code == 0, "human run failed: code=%d err=%s out=%s", code, errOut, humanRun)
	want(t, strings.Contains(humanRun, "Splash Auto-Tune Summary") && strings.Contains(humanRun, "--kv-format bf16"),
		"human run missing summary/flags: %q", humanRun)
	want(t, !strings.Contains(humanRun, "--extra-arg") && !strings.Contains(humanRun, "inferyard config create"),
		"human run emitted invalid config create command: %q", humanRun)

	// Verify --engine-dir directory resolution (including through a symlink) and --draft-model forwarding.
	draftDir := t.TempDir()
	var gotDraftArgs []string
	var gotExe string
	splashTunePlanFn = func(_ context.Context, req tuning.SplashTuneRequest) (tuning.AutoTunePlan, error) {
		gotDraftArgs = append([]string(nil), req.BaseExtraArgs...)
		gotExe = req.Executable
		return tuning.AutoTunePlan{Supported: true, Mode: req.Options.Mode, Goal: req.Options.Goal, Use: req.Options.Use}, nil
	}
	dirWithoutInst := t.TempDir()
	directBin := filepath.Join(dirWithoutInst, "splash")
	noErr(t, os.WriteFile(directBin, []byte("#!/bin/sh\n"), 0o755))
	code, planOut2, errOut2 := captureStdio(t, func() int {
		return run([]string{
			"tune", "splash",
			"--engine-dir", dirWithoutInst,
			"--model", modelDir,
			"--draft-model", draftDir,
			"--plan", "--json",
		})
	})
	want(t, code == 0, "direct --engine-dir + --draft-model failed: code=%d err=%s out=%s", code, errOut2, planOut2)
	want(t, filepath.Base(gotExe) == "splash", "gotExe = %q, want splash wrapper", gotExe)
	want(t, slices.Equal(gotDraftArgs, []string{"--draft-model", draftDir}), "gotDraftArgs = %v", gotDraftArgs)
}

func TestTuneSplashAutoDetectsStudioManagedWorkspaceEngine(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	workspaceRoot := filepath.Join(home, ".inferyard")
	splashRoot := filepath.Join(workspaceRoot, "engines", "splash")
	splashBin := filepath.Join(splashRoot, "splash")
	writeTestFile(t, splashBin, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	writeTestFile(t, filepath.Join(splashRoot, "install", "launcher.py"), []byte("# stub\n"), 0o644)
	writeJSONFile(t, filepath.Join(splashRoot, ".inferyard-managed-engine.json"), map[string]any{
		"definition":   "inferyard-managed-engine.v1",
		"family":       "splash",
		"version":      "1.9.1",
		"install_mode": "binary",
	})
	modelDir := filepath.Join(tmp, "Qwen4-35B-A3B-4bit")
	writeJSONFile(t, filepath.Join(modelDir, "config.json"), map[string]any{"model_type": "qwen4", "num_local_experts": 128})
	writeTestFile(t, filepath.Join(modelDir, "model.safetensors"), make([]byte, 4096), 0o644)

	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, "xdg-config"))
	t.Setenv("AppData", filepath.Join(tmp, "appdata"))
	t.Setenv("PATH", "")

	origPlan, origRun := splashTunePlanFn, splashTuneRunFn
	t.Cleanup(func() {
		splashTunePlanFn = origPlan
		splashTuneRunFn = origRun
	})

	var planExe, runExe string
	splashTunePlanFn = func(_ context.Context, req tuning.SplashTuneRequest) (tuning.AutoTunePlan, error) {
		planExe = req.Executable
		return tuning.AutoTunePlan{Supported: true, Mode: req.Options.Mode, Goal: req.Options.Goal, Use: req.Options.Use}, nil
	}
	splashTuneRunFn = func(_ context.Context, req tuning.SplashTuneRequest, _ func(tuning.AutoTuneProgress)) (tuning.AutoTuneResult, error) {
		runExe = req.Executable
		return tuning.AutoTuneResult{Outcome: "no_gain", Supported: true, Overlay: tuning.AutoTuneOverlay{Source: "splash_auto"}}, nil
	}

	// --plan without explicit engine flags should resolve the Studio-managed engine.
	code, planOut, errOut := captureStdio(t, func() int {
		return run([]string{"tune", "splash", "--model", modelDir, "--plan", "--json"})
	})
	want(t, code == 0, "auto-detect plan failed: code=%d out=%s err=%s", code, planOut, errOut)
	// --mode quick without explicit engine flags previously failed with splash_engine_not_found.
	code, runOut, errOut := captureStdio(t, func() int {
		return run([]string{"tune", "splash", "--mode", "quick", "--model", modelDir, "--context", "8192", "--json"})
	})
	want(t, code == 0, "auto-detect run failed: code=%d out=%s err=%s", code, runOut, errOut)

	wantBin, err := filepath.EvalSymlinks(splashBin)
	if err != nil {
		wantBin = splashBin
	}
	want(t, planExe == wantBin, "plan executable = %q, want %q", planExe, wantBin)
	want(t, runExe == wantBin, "run executable = %q, want %q", runExe, wantBin)
}
