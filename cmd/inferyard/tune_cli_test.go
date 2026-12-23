package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/tuning"
)

func makeFakePythonVenvLayout(t *testing.T, family, siteMarkerRel string) (venvDir, pyBin, instFile, modelDir string) {
	t.Helper()
	tmp := t.TempDir()
	venvDir = filepath.Join(tmp, family+"-venv")
	writeTestFile(t, filepath.Join(venvDir, "pyvenv.cfg"), []byte("home = /usr/bin\nversion = 3.12.0\n"), 0o644)
	if runtime.GOOS == "windows" {
		pyBin = filepath.Join(venvDir, "Scripts", "python.exe")
		writeTestFile(t, pyBin, []byte("stub"), 0o755)
		writeTestFile(t, filepath.Join(venvDir, "Lib", "site-packages", filepath.FromSlash(siteMarkerRel)), []byte("# stub\n"), 0o644)
	} else {
		pyBin = filepath.Join(venvDir, "bin", "python")
		writeTestFile(t, pyBin, []byte("#!/bin/sh\nexit 0\n"), 0o755)
		writeTestFile(t, filepath.Join(venvDir, "lib", "python3.12", "site-packages", filepath.FromSlash(siteMarkerRel)), []byte("# stub\n"), 0o644)
	}
	venvReal, err := filepath.EvalSymlinks(venvDir)
	if err != nil {
		venvReal = venvDir
	}
	pyReal := pyBin
	if r, rErr := filepath.EvalSymlinks(pyBin); rErr == nil {
		pyReal = r
	}
	instFile = filepath.Join(venvReal, "installation.json")
	writeJSONFile(t, instFile, map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            family,
		"executable":        pyReal,
		"working_directory": venvReal,
		"runtime_roots":     []string{venvReal},
		"environment":       map[string]any{},
	})

	modelDir = filepath.Join(tmp, "Demo-Model")
	writeJSONFile(t, filepath.Join(modelDir, "config.json"), map[string]any{
		"model_type": "llama",
	})
	writeTestFile(t, filepath.Join(modelDir, "model.safetensors"), make([]byte, 4096), 0o644)
	return venvReal, pyReal, instFile, modelDir
}

func makeFakeLlamaCLILayout(t *testing.T) (binDir, llamaBin, instFile, modelFile string) {
	t.Helper()
	tmp := t.TempDir()
	binDir = filepath.Join(tmp, "llama-cpp-b5000")
	name := "llama-server"
	if runtime.GOOS == "windows" {
		name = "llama-server.exe"
	}
	llamaBin = filepath.Join(binDir, name)
	writeTestFile(t, llamaBin, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	dirReal, err := filepath.EvalSymlinks(binDir)
	if err != nil {
		dirReal = binDir
	}
	binReal := filepath.Join(dirReal, name)

	instFile = filepath.Join(dirReal, "installation.json")
	writeJSONFile(t, instFile, map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            "llama-cpp",
		"executable":        binReal,
		"working_directory": dirReal,
		"runtime_roots":     []string{dirReal},
		"environment":       map[string]any{},
	})

	modelFile = filepath.Join(tmp, "demo-8b.gguf")
	writeTestFile(t, modelFile, []byte("GGUF"), 0o644)
	return dirReal, binReal, instFile, modelFile
}

func TestTuneCLIHelpAndGoalValidation(t *testing.T) {
	code, out, _ := captureStdio(t, func() int { return run([]string{"tune", "--help"}) })
	want(t, code == 0 && strings.Contains(out, "usage: inferyard tune <strata|splash|llama-cpp|mlx-lm|vllm>"), "tune --help: code=%d out=%s", code, out)

	_, _, _, llamaModel := makeFakeLlamaCLILayout(t)
	_, _, _, mlxModel := makeFakePythonVenvLayout(t, "mlx-lm", "mlx_lm/__init__.py")
	_, _, _, vllmModel := makeFakePythonVenvLayout(t, "vllm", "vllm/entrypoints/openai/api_server.py")

	for _, tc := range []struct {
		fam, model string
	}{
		{"llama-cpp", llamaModel},
		{"mlx-lm", mlxModel},
		{"vllm", vllmModel},
	} {
		t.Run(tc.fam, func(t *testing.T) {
			c, helpOut, _ := captureStdio(t, func() int { return run([]string{"tune", tc.fam, "--help"}) })
			want(t, c == 0 && strings.Contains(helpOut, "usage: inferyard tune "+tc.fam), "help missing usage: code=%d out=%s", c, helpOut)
			for _, flag := range []string{"-plan", "-mode", "-goal", "-use", "-allow-lossy", "-minutes", "-boot-timeout", "-out", "-json", "-engine", "-installation"} {
				want(t, strings.Contains(helpOut, flag), "tune %s --help missing %q: %s", tc.fam, flag, helpOut)
			}
			want(t, !strings.Contains(helpOut, "-allow-small-differences"), "tune %s --help should not expose -allow-small-differences: %s", tc.fam, helpOut)

			for _, bad := range [][]string{
				{"tune", tc.fam, "--model", tc.model, "--goal", "room:10240"},
				{"tune", tc.fam, "--model", tc.model, "--goal", "bogus"},
				{"tune", tc.fam, "--model", tc.model, "--mode", "ultra"},
				{"tune", tc.fam, "--model", tc.model, "--use", "image"},
				{"tune", tc.fam, "--model", tc.model, "--context", "0"},
				{"tune", tc.fam, "--model", tc.model, "--minutes", "-1"},
				{"tune", tc.fam, "--model", tc.model, "--boot-timeout", "-5"},
				{"tune", tc.fam, "--model", tc.model, "--engine", "/tmp/a", "--installation", "/tmp/b"},
				{"tune", tc.fam, "--model", filepath.Join(t.TempDir(), "missing"), "--plan"},
			} {
				bc, _, _ := captureStdio(t, func() int { return run(bad) })
				want(t, bc == exitBlocked, "expected blocked for %v, got %d", bad, bc)
			}
		})
	}
}

func TestTuneCLIPlanRunAndOutArtifactForAllEngines(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)

	llamaDir, llamaBin, llamaInst, llamaModel := makeFakeLlamaCLILayout(t)
	mlxVenv, mlxPy, mlxInst, mlxModel := makeFakePythonVenvLayout(t, "mlx-lm", "mlx_lm/__init__.py")
	vllmVenv, vllmPy, vllmInst, vllmModel := makeFakePythonVenvLayout(t, "vllm", "vllm/entrypoints/openai/api_server.py")

	origPlan := cliTunePlanFn
	origRun := cliTuneRunFn
	t.Cleanup(func() {
		cliTunePlanFn = origPlan
		cliTuneRunFn = origRun
	})

	cases := []struct {
		family      string
		sourceID    string
		displayName string
		instFile    string
		engineDir   string
		expectedExe string
		modelPath   string
		facts       any
		winArgs     map[string]any
		wantCLI     []string
	}{
		{
			family:      "llama-cpp",
			sourceID:    "llama_cpp_auto",
			displayName: "llama.cpp",
			instFile:    llamaInst,
			engineDir:   llamaDir,
			expectedExe: llamaBin,
			modelPath:   llamaModel,
			facts:       &tuning.LlamaModelFacts{ModelPath: llamaModel, ModelName: "Demo-8B", Arch: "llama", ModelSizeBytes: 5 * GiB, Backend: "cuda", System: "Linux", NumCPU: 12, TotalRAMBytes: 64 * GiB},
			winArgs:     map[string]any{"-fa": "on", "-b": "2048"},
			wantCLI:     []string{"-b", "2048", "-fa", "on"},
		},
		{
			family:      "mlx-lm",
			sourceID:    "mlx_lm_auto",
			displayName: "mlx-lm",
			instFile:    mlxInst,
			engineDir:   mlxVenv,
			expectedExe: mlxPy,
			modelPath:   mlxModel,
			facts:       &tuning.MLXModelFacts{ModelPath: mlxModel, ModelName: "Demo-MLX", Arch: "llama", ModelSizeBytes: 5 * GiB, TotalRAMBytes: 32 * GiB},
			winArgs:     map[string]any{"--prefill-step-size": "2048", "--kv-bits": "8", "--kv-group-size": "64"},
			wantCLI:     []string{"--kv-bits", "8", "--kv-group-size", "64", "--prefill-step-size", "2048"},
		},
		{
			family:      "vllm",
			sourceID:    "vllm_auto",
			displayName: "vLLM",
			instFile:    vllmInst,
			engineDir:   vllmVenv,
			expectedExe: vllmPy,
			modelPath:   vllmModel,
			facts:       &tuning.VLLMModelFacts{ModelPath: vllmModel, ModelName: "Demo-vLLM", Arch: "llama", ModelSizeBytes: 5 * GiB, Backend: "cuda", System: "Linux", TotalRAMBytes: 64 * GiB, GPUVRAMBytes: 24 * GiB},
			winArgs:     map[string]any{"--gpu-memory-utilization": "0.90", "--enable-chunked-prefill": true},
			wantCLI:     []string{"--enable-chunked-prefill", "--gpu-memory-utilization", "0.90"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.family, func(t *testing.T) {
			var capturedPlan tuning.CLITuneRequest
			cliTunePlanFn = func(ctx context.Context, req tuning.CLITuneRequest) (tuning.AutoTunePlan, error) {
				capturedPlan = req
				req.FactsOverride = tc.facts
				return tuning.PlanCLITune(ctx, req)
			}

			// 1. --plan --json via --installation
			code, planOut, errOut := captureStdio(t, func() int {
				return run([]string{
					"tune", tc.family,
					"--installation", tc.instFile,
					"--model", tc.modelPath,
					"--context", "16384",
					"--mode", "thorough",
					"--goal", "speed",
					"--use", "coding",
					"--allow-lossy",
					"--plan", "--json",
				})
			})
			want(t, code == 0, "%s plan json failed: code=%d err=%s out=%s", tc.family, code, errOut, planOut)
			env := decodeJSONEnv(t, planOut)
			want(t, env["status"] == "planned", "%s plan status = %v", tc.family, env["status"])
			want(t, capturedPlan.Family == tc.family && capturedPlan.Executable == tc.expectedExe &&
				capturedPlan.ContextSize == 16384 && capturedPlan.Options.Mode == "thorough" &&
				capturedPlan.Options.Use == "coding" && capturedPlan.Options.AllowLossy,
				"%s captured plan req mismatch: %+v", tc.family, capturedPlan)

			det, _ := env["details"].(map[string]any)
			planObj, _ := det["plan"].(map[string]any)
			tryRaw, _ := planObj["try"].([]any)
			want(t, len(tryRaw) >= 5, "%s expected multiple planned arms, got %d (%+v)", tc.family, len(tryRaw), planObj)

			// 2. --engine-dir resolution without installation.json (symlinked binary dir for llama-cpp; real venv detection via engines.Detect for mlx-lm/vllm).
			engineDirTarget := tc.engineDir
			switch tc.family {
			case "llama-cpp":
				cleanDir := t.TempDir()
				writeTestFile(t, filepath.Join(cleanDir, filepath.Base(tc.expectedExe)), []byte("#!/bin/sh\n"), 0o755)
				if runtime.GOOS != "windows" {
					symDir := filepath.Join(t.TempDir(), "llama-link")
					noErr(t, os.Symlink(cleanDir, symDir))
					engineDirTarget = symDir
				} else {
					engineDirTarget = cleanDir
				}
			case "mlx-lm":
				pureVenv, _, pureInst, _ := makeFakePythonVenvLayout(t, "mlx-lm", "mlx_lm/__init__.py")
				noErr(t, os.Remove(pureInst))
				engineDirTarget = pureVenv
			case "vllm":
				pureVenv, _, pureInst, _ := makeFakePythonVenvLayout(t, "vllm", "vllm/entrypoints/openai/api_server.py")
				noErr(t, os.Remove(pureInst))
				engineDirTarget = pureVenv
			}
			code, humanPlan, errOut := captureStdio(t, func() int {
				return run([]string{"tune", tc.family, "--engine-dir", engineDirTarget, "--model", tc.modelPath, "--plan"})
			})
			want(t, code == 0 && strings.Contains(humanPlan, tc.displayName+" Auto-Tune Plan:"),
				"%s human plan mismatch: code=%d out=%q err=%q", tc.family, code, humanPlan, errOut)
			want(t, capturedPlan.Executable != "", "%s --engine-dir failed to resolve executable", tc.family)

			// 3. Full run with --out and --json
			cliTuneRunFn = func(_ context.Context, req tuning.CLITuneRequest, onProgress func(tuning.AutoTuneProgress)) (tuning.AutoTuneResult, error) {
				if onProgress != nil {
					onProgress(tuning.AutoTuneProgress{Phase: "evaluating", Step: 1, TotalSteps: 2, CurrentArm: "arm1"})
				}
				gain, base, chosen := 15.0, 50.0, 57.5
				ov := tuning.AutoTuneOverlay{
					Source:           tc.sourceID,
					AnswerClass:      "exact",
					Mode:             req.Options.Mode,
					Use:              req.Options.Use,
					Goal:             req.Options.Goal,
					GainPct:          &gain,
					BaseDecodeTokS:   &base,
					ChosenDecodeTokS: &chosen,
					Pairs:            4,
					FasterPairs:      4,
					Args:             tc.winArgs,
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

			outFile := filepath.Join(t.TempDir(), tc.family+"-tuned.json")
			code, runOut, errOut := captureStdio(t, func() int {
				return run([]string{
					"tune", tc.family,
					"--engine-dir", tc.engineDir,
					"--model", tc.modelPath,
					"--boot-timeout", "90",
					"--minutes", "5",
					"--out", outFile,
					"--json",
				})
			})
			want(t, code == 0, "%s run json failed: code=%d err=%s out=%s", tc.family, code, errOut, runOut)
			runEnv := decodeJSONEnv(t, runOut)
			want(t, runEnv["status"] == "tuned", "%s run status = %v", tc.family, runEnv["status"])
			runDet, _ := runEnv["details"].(map[string]any)
			gotCLI := stringSliceFromAny(runDet["cli_args"])
			want(t, slices.Equal(gotCLI, tc.wantCLI), "%s cli_args = %v, want %v", tc.family, gotCLI, tc.wantCLI)

			raw, err := os.ReadFile(outFile)
			noErr(t, err)
			var artifact map[string]any
			noErr(t, json.Unmarshal(raw, &artifact))
			want(t, artifact["source"] == tc.sourceID && artifact["outcome"] == "tuned" && artifact["engine"] == tc.family,
				"%s artifact mismatch: %+v", tc.family, artifact)

			// 4. Human run output prints summary and valid flags without invalid `inferyard config create --extra-arg`.
			code, humanRun, errOut := captureStdio(t, func() int {
				return run([]string{"tune", tc.family, "--installation", tc.instFile, "--model", tc.modelPath})
			})
			want(t, code == 0, "%s human run failed: code=%d err=%s out=%s", tc.family, code, errOut, humanRun)
			want(t, strings.Contains(humanRun, tc.displayName+" Auto-Tune Summary") && strings.Contains(humanRun, strings.Join(tc.wantCLI, " ")),
				"%s human run missing summary/flags: %q", tc.family, humanRun)
			want(t, !strings.Contains(humanRun, "--extra-arg") && !strings.Contains(humanRun, "inferyard config create"),
				"%s human run emitted invalid config create command: %q", tc.family, humanRun)

			// 5. Run error propagates non-zero exitError cleanly.
			cliTuneRunFn = func(_ context.Context, _ tuning.CLITuneRequest, _ func(tuning.AutoTuneProgress)) (tuning.AutoTuneResult, error) {
				return tuning.AutoTuneResult{Outcome: "failed", ErrorCode: "all_arms_failed"}, errors.New("all arms failed")
			}
			failCode, failOut, _ := captureStdio(t, func() int {
				return run([]string{"tune", tc.family, "--installation", tc.instFile, "--model", tc.modelPath, "--json"})
			})
			want(t, failCode == exitError, "%s expected exitError on run failure, got %d (%s)", tc.family, failCode, failOut)
		})
	}
}

func TestTuneCLIClampsContextSizeByTuningSpec(t *testing.T) {
	const GiB = int64(1024 * 1024 * 1024)

	_, _, mlxInst, mlxModel := makeFakePythonVenvLayout(t, "mlx-lm", "mlx_lm/__init__.py")
	_, _, llamaInst, llamaModel := makeFakeLlamaCLILayout(t)

	origPlan := cliTunePlanFn
	origRun := cliTuneRunFn
	t.Cleanup(func() {
		cliTunePlanFn = origPlan
		cliTuneRunFn = origRun
	})

	cases := []struct {
		family    string
		sourceID  string
		instFile  string
		modelPath string
		facts     any
		wantCtx   int
	}{
		{
			family:    "mlx-lm",
			sourceID:  "mlx_lm_auto",
			instFile:  mlxInst,
			modelPath: mlxModel,
			facts:     &tuning.MLXModelFacts{ModelPath: mlxModel, ModelName: "Demo-MLX", Arch: "llama", ModelSizeBytes: 5 * GiB, TotalRAMBytes: 32 * GiB},
			wantCtx:   32768,
		},
		{
			family:    "llama-cpp",
			sourceID:  "llama_cpp_auto",
			instFile:  llamaInst,
			modelPath: llamaModel,
			facts:     &tuning.LlamaModelFacts{ModelPath: llamaModel, ModelName: "Demo-8B", Arch: "llama", ModelSizeBytes: 5 * GiB, Backend: "cuda", System: "Linux", NumCPU: 12, TotalRAMBytes: 64 * GiB},
			wantCtx:   65536,
		},
	}

	for _, tc := range cases {
		t.Run(tc.family, func(t *testing.T) {
			var capturedPlanCtx, capturedRunCtx int
			cliTunePlanFn = func(ctx context.Context, req tuning.CLITuneRequest) (tuning.AutoTunePlan, error) {
				capturedPlanCtx = req.ContextSize
				req.FactsOverride = tc.facts
				return tuning.PlanCLITune(ctx, req)
			}
			cliTuneRunFn = func(_ context.Context, req tuning.CLITuneRequest, _ func(tuning.AutoTuneProgress)) (tuning.AutoTuneResult, error) {
				capturedRunCtx = req.ContextSize
				return tuning.AutoTuneResult{
					Outcome:   "no_gain",
					Supported: true,
					Overlay:   tuning.AutoTuneOverlay{Source: tc.sourceID},
				}, nil
			}

			code, planOut, errOut := captureStdio(t, func() int {
				return run([]string{
					"tune", tc.family,
					"--installation", tc.instFile,
					"--model", tc.modelPath,
					"--context", "65536",
					"--plan", "--json",
				})
			})
			want(t, code == 0, "%s plan json failed: code=%d err=%s out=%s", tc.family, code, errOut, planOut)
			want(t, capturedPlanCtx == tc.wantCtx, "%s captured plan ContextSize = %d, want %d", tc.family, capturedPlanCtx, tc.wantCtx)
			planEnv := decodeJSONEnv(t, planOut)
			planDet, _ := planEnv["details"].(map[string]any)
			want(t, int(planDet["context_size"].(float64)) == tc.wantCtx, "%s plan JSON context_size = %v, want %d", tc.family, planDet["context_size"], tc.wantCtx)

			outFile := filepath.Join(t.TempDir(), tc.family+"-ctx.json")
			code, runOut, errOut := captureStdio(t, func() int {
				return run([]string{
					"tune", tc.family,
					"--installation", tc.instFile,
					"--model", tc.modelPath,
					"--context", "65536",
					"--out", outFile,
					"--json",
				})
			})
			want(t, code == 0, "%s run json failed: code=%d err=%s out=%s", tc.family, code, errOut, runOut)
			want(t, capturedRunCtx == tc.wantCtx, "%s captured run ContextSize = %d, want %d", tc.family, capturedRunCtx, tc.wantCtx)
			runEnv := decodeJSONEnv(t, runOut)
			runDet, _ := runEnv["details"].(map[string]any)
			want(t, int(runDet["context_size"].(float64)) == tc.wantCtx, "%s run JSON context_size = %v, want %d", tc.family, runDet["context_size"], tc.wantCtx)

			raw, err := os.ReadFile(outFile)
			noErr(t, err)
			var artifact map[string]any
			noErr(t, json.Unmarshal(raw, &artifact))
			want(t, int(artifact["context_size"].(float64)) == tc.wantCtx, "%s artifact context_size = %v, want %d", tc.family, artifact["context_size"], tc.wantCtx)
		})
	}
}
