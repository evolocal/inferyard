package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func makeFakeStrataCLILayout(t *testing.T, stubBody string) (instFile, modelCfg string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell stub requires /bin/sh")
	}
	tmp := t.TempDir()
	root := filepath.Join(tmp, "strata-v0.2.30")
	termDir := filepath.Join(root, "terminal", "0.2.30")
	writeTestFile(t, filepath.Join(termDir, "serve", "server.py"), []byte("# stub\n"), 0o644)
	writeTestFile(t, filepath.Join(termDir, "setup.py"), []byte("# stub\n"), 0o644)
	writeTestFile(t, filepath.Join(termDir, "strata.py"), []byte("# stub\n"), 0o644)
	writeTestFile(t, filepath.Join(root, ".venv", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o644)
	strataBin := filepath.Join(root, "terminal", "engine", "strata")
	writeTestFile(t, strataBin, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	pyExe := filepath.Join(root, ".venv", "bin", "python")
	writeTestFile(t, pyExe, []byte("#!/bin/sh\nset -eu\n"+stubBody+"\n"), 0o755)

	rootReal, _ := filepath.EvalSymlinks(root)
	termReal, _ := filepath.EvalSymlinks(termDir)
	binReal, _ := filepath.EvalSymlinks(strataBin)
	pyReal := filepath.Join(rootReal, ".venv", "bin", "python")

	instFile = filepath.Join(rootReal, "installation.json")
	writeJSONFile(t, instFile, map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            "strata",
		"executable":        pyReal,
		"working_directory": rootReal,
		"runtime_roots":     []string{filepath.Join(rootReal, "terminal", "engine"), filepath.Join(termReal, "serve")},
		"environment":       map[string]any{},
	})

	packDir := filepath.Join(tmp, "pack")
	writeJSONFile(t, filepath.Join(packDir, "config.json"), map[string]any{"max_position_embeddings": 32768})
	writeJSONFile(t, filepath.Join(packDir, "tokenizer_config.json"), map[string]any{"chat_template": "ok"})
	modelCfg = filepath.Join(packDir, "strata-qwen4.json")
	writeJSONFile(t, modelCfg, map[string]any{
		"exe":        binReal,
		"cwd":        rootReal,
		"model_name": "Qwen4-35B-A3B",
		"args":       []string{"--pack", packDir, "--max-context", "16384", "--prefill", "4096"},
	})
	return instFile, modelCfg
}

func TestTuneStrataHelpAndFlagValidation(t *testing.T) {
	code, out, _ := captureStdio(t, func() int { return run([]string{"--help"}) })
	want(t, code == 0 && strings.Contains(out, "tune"), "root --help missing tune: code=%d out=%s", code, out)

	code, out, _ = captureStdio(t, func() int { return run([]string{"tune", "--help"}) })
	want(t, code == 0 && strings.Contains(out, "usage: inferyard tune <strata|splash|llama-cpp|mlx-lm|vllm>"), "tune --help: code=%d out=%s", code, out)

	code, out, _ = captureStdio(t, func() int { return run([]string{"tune", "strata", "--help"}) })
	want(t, code == 0 && strings.Contains(out, "usage: inferyard tune strata") && strings.Contains(out, "-plan"), "tune strata --help: code=%d out=%s", code, out)

	for _, bad := range [][]string{
		{"tune", "strata", "--model", "/tmp/m.json", "--goal", "bogus"},
		{"tune", "strata", "--model", "/tmp/m.json", "--leave-ram", "99"},
		{"tune", "strata", "--model", "/tmp/m.json", "--concurrency", "12"},
		{"tune", "strata", "--model", "/tmp/m.json", "--minutes", "-1"},
	} {
		c, _, _ := captureStdio(t, func() int { return run(bad) })
		want(t, c == exitBlocked, "expected blocked for %v, got %d", bad, c)
	}
}

func TestTuneStrataPlanAndMaterializeRun(t *testing.T) {
	instUnsup, modelUnsup := makeFakeStrataCLILayout(t, `
printf '{"ok":false,"error":{"code":"no_tuning_needed","message":"Hy4-Flash needs no tuning on Apple Metal"}}\n'
exit 1
`)
	code, out, errOut := captureStdio(t, func() int {
		return run([]string{"tune", "strata", "--engine-dir", instUnsup, "--model", modelUnsup, "--plan"})
	})
	want(t, code == 0 && strings.Contains(out, "not applicable") && strings.Contains(out, "Apple Metal"),
		"unsupported plan: code=%d out=%q err=%q", code, out, errOut)

	inst, modelCfg := makeFakeStrataCLILayout(t, `
is_plan=0
status_file=""
while [ $# -gt 0 ]; do
  case "$1" in
    --plan) is_plan=1; shift ;;
    --status-file) status_file="$2"; shift 2 ;;
    *) shift ;;
  esac
done
if [ "$is_plan" -eq 1 ]; then
  printf '{"ok":true,"plan":{"model":"Qwen4-35B-A3B","mode":"quick","goal":"speed","use":"chat","estimated_minutes":3.5,"try":[{"name":"kv_grow","knob":"--kv-grow","value":true,"answer_class":"exact"}]}}\n'
  exit 0
fi
if [ -n "$status_file" ]; then
  printf '{"phase":"evaluating","step":1,"total_steps":2,"elapsed_seconds":15,"current_arm":"kv_grow","best_gain_pct":12.0}\n' > "$status_file"
fi
printf '{"ok":true,"result":{"gain_pct":15.4,"pairs":4,"faster_pairs":4,"base":{"decode_tok_s":30.0},"chosen":{"decode_tok_s":34.62},"answers":{"class":"exact","notice":"Identical outputs"},"settings":{"args":{"--kv-grow":true,"--prefill":8192},"env":{"STRATA_CUDA_GRAPHS":"1"},"per_request":{"draft_len":4}}}}\n'
`)

	code, planOut, errOut := captureStdio(t, func() int {
		return run([]string{"tune", "strata", "--engine-dir", inst, "--model", modelCfg, "--plan", "--json"})
	})
	want(t, code == 0, "plan json failed: code=%d err=%s out=%s", code, errOut, planOut)
	planEnv := decodeJSONEnv(t, planOut)
	want(t, planEnv["status"] == "planned", "plan status = %v", planEnv["status"])

	outCfg := filepath.Join(t.TempDir(), "strata-tuned-qwen4.json")
	code, runOut, errOut := captureStdio(t, func() int {
		return run([]string{"tune", "strata", "--engine-dir", inst, "--model", modelCfg, "--out", outCfg})
	})
	want(t, code == 0, "tune run failed: code=%d err=%s out=%s", code, errOut, runOut)
	want(t, strings.Contains(runOut, "30.00 -> 34.62 tok/s") && strings.Contains(runOut, outCfg) && strings.Contains(runOut, "--results ./results") && strings.Contains(runOut, "inferyard submit --run"),
		"human summary missing key details:\n%s", runOut)

	raw, err := os.ReadFile(outCfg)
	noErr(t, err)
	var doc map[string]any
	noErr(t, json.Unmarshal(raw, &doc))
	prov, _ := doc["inferyard_tuning"].(map[string]any)
	want(t, prov != nil && prov["source"] == "strata_auto" && prov["answer_class"] == "exact", "missing provenance: %+v", doc)
	envMap, _ := doc["env"].(map[string]any)
	want(t, envMap["STRATA_CUDA_GRAPHS"] == "1", "missing env override: %+v", envMap)

	instDef, modelDef := makeFakeStrataCLILayout(t, `printf '{"ok":true,"result":{"outcome":"default_confirmed","settings":{}}}\n'`)
	code, defOut, defErr := captureStdio(t, func() int {
		return run([]string{"tune", "strata", "--engine-dir", instDef, "--model", modelDef, "--context", "8192"})
	})
	want(t, code == 0 && strings.Contains(defOut, modelDef) && !strings.Contains(defOut, "inferyard-tune-base-"),
		"default_confirmed next-step should reference persistent model path: code=%d out=%s err=%s", code, defOut, defErr)

	instLean, modelLean := makeFakeStrataCLILayout(t, `printf '{"ok":true,"result":{"outcome":"leaning","code":"abba_baseline_drift","gain_pct":8.5,"settings":{"args":{"--kv-grow":true}}}}\n'`)
	leanOutCfg := filepath.Join(t.TempDir(), "should-not-exist.json")
	code, leanOut, leanErr := captureStdio(t, func() int {
		return run([]string{"tune", "strata", "--engine-dir", instLean, "--model", modelLean, "--context", "8192", "--out", leanOutCfg, "--json"})
	})
	want(t, code == 0 && strings.Contains(leanOut, `"status":"leaning"`), "leaning strata run failed: code=%d err=%s out=%s", code, leanErr, leanOut)
	_, statErr := os.Stat(leanOutCfg)
	want(t, os.IsNotExist(statErr), "leaning strata run must not materialize tuned config: err=%v", statErr)
}
