package preparation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"inferyard/internal/config"
)

func setupStrataGlimmerInstall(t *testing.T, system, marker string) (string, map[string]any, string) {
	t.Helper()
	root := t.TempDir()
	suffix := ""
	if system == "Windows" {
		suffix = ".exe"
	}
	serveDir := filepath.Join(root, "terminal", "0.1.100", "serve")
	if err := os.MkdirAll(serveDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(serveDir, "server.py"), []byte("# serve\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "terminal", "0.1.100", "setup.py"), []byte("# setup\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	glimmerDir := filepath.Join(root, "components", "shapes", "glimmer", "engine", "0.1.99"+marker)
	if err := os.MkdirAll(glimmerDir, 0o755); err != nil {
		t.Fatal(err)
	}
	glimmerBin := filepath.Join(glimmerDir, "strata-glimmer"+suffix)
	if err := os.WriteFile(glimmerBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pyBin := filepath.Join(root, "python3"+suffix)
	if err := os.WriteFile(pyBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	inst := map[string]any{
		"family":            "strata",
		"working_directory": realRoot,
		"executable":        pyBin,
		"runtime_roots":     append([]string{filepath.Join(realRoot, "terminal", "0.1.100", "serve")}, config.StrataEngineDirs(realRoot, system)...),
	}
	return realRoot, inst, glimmerBin
}

func TestResolveDirectStrataGlimmerGGUFWithSiblingTokenizer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX executable bits fixture")
	}
	root, inst, glimmerBin := setupStrataGlimmerInstall(t, "Darwin", "-macos-arm64-metal")
	if dirs := config.GlimmerEngineDirs(root, "Darwin"); len(dirs) != 1 {
		t.Fatalf("GlimmerEngineDirs = %v, want 1 dir", dirs)
	}
	if bins := config.FindStrataEngineBinaries(root, "Darwin", "metal"); bins["strata_glimmer"] == "" {
		t.Fatalf("FindStrataEngineBinaries missing strata_glimmer: %v", bins)
	}
	envInst := config.WithStrataComponentsEnvironment(inst)
	envMap, _ := envInst["environment"].(map[string]any)
	if envMap["STRATA_COMPONENTS_DIR"] != filepath.Join(root, "components") {
		t.Fatalf("STRATA_COMPONENTS_DIR = %v", envMap["STRATA_COMPONENTS_DIR"])
	}

	modelDir := t.TempDir()
	ggufPath := writeTestGGUF(t, filepath.Join(modelDir, "inferyard-tiny-muse-glimmer-q8_0.gguf"), 12,
		ggufKV{"general.architecture", "muse-glimmer"},
		ggufKV{"general.name", "inferyard-tiny-muse-glimmer"},
	)
	tokDir := filepath.Join(modelDir, "strata-tokenizer")
	if err := os.MkdirAll(tokDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tokDir, "vocab.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	ctxSize := 2048
	res, err := ResolveStrataModel(PolystrataResolveOptions{
		Installation: inst,
		ModelInput:   ggufPath,
		OutDir:       outDir,
		ContextSize:  &ctxSize,
		System:       "Darwin",
	})
	if err != nil {
		t.Fatalf("ResolveStrataModel(muse-glimmer GGUF) failed: %v", err)
	}
	if res.DerivedConfig["arch"] != "muse-glimmer" || res.DerivedConfig["exe"] != "component:strata-glimmer" {
		t.Fatalf("unexpected derived config: %v", res.DerivedConfig)
	}
	if wantTok, _ := filepath.EvalSymlinks(tokDir); res.FallbackTokenizer != wantTok {
		t.Fatalf("FallbackTokenizer = %q, want %q", res.FallbackTokenizer, wantTok)
	}

	cfgPath := filepath.Join(modelDir, "strata-glimmer.json")
	rawCfg, _ := json.Marshal(map[string]any{
		"arch":       "muse-glimmer",
		"exe":        "component:strata-glimmer",
		"model_name": "tiny-glimmer",
		"tokenizer":  tokDir,
		"args":       []string{"--model", ggufPath, "--max-context", "2048"},
	})
	if err := os.WriteFile(cfgPath, rawCfg, 0o644); err != nil {
		t.Fatal(err)
	}
	resJSON, err := ResolveStrataModel(PolystrataResolveOptions{
		Installation: inst,
		ModelInput:   cfgPath,
		OutDir:       outDir,
		System:       "Darwin",
	})
	if err != nil {
		t.Fatalf("ResolveStrataModel(strata-glimmer.json) failed: %v", err)
	}
	if resJSON.DerivedConfig["exe"] != "component:strata-glimmer" {
		t.Fatalf("expected logical component exe preserved, got %v (bin=%s)", resJSON.DerivedConfig["exe"], glimmerBin)
	}

	museCfgPath := filepath.Join(modelDir, "strata-muse.json")
	rawMuseCfg, _ := json.Marshal(map[string]any{
		"arch":       "muse-glimmer",
		"exe":        "component:strata-muse",
		"model_name": "tiny-muse",
		"tokenizer":  tokDir,
		"args":       []string{"--model", ggufPath, "--max-context", "2048"},
	})
	if err := os.WriteFile(museCfgPath, rawMuseCfg, 0o644); err != nil {
		t.Fatal(err)
	}
	resMuse, err := ResolveStrataModel(PolystrataResolveOptions{
		Installation: inst,
		ModelInput:   museCfgPath,
		OutDir:       outDir,
		System:       "Darwin",
	})
	if err != nil {
		t.Fatalf("ResolveStrataModel(strata-muse.json) failed: %v", err)
	}
	if resMuse.DerivedConfig["exe"] != "component:strata-glimmer" {
		t.Fatalf("expected component:strata-muse normalized to component:strata-glimmer, got %v", resMuse.DerivedConfig["exe"])
	}
}
