package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"inferyard/internal/engines"
	"inferyard/internal/preparation"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
)

func buildTestStrataInstallation(t *testing.T, root, instFilename, version string) (instPath, workDir, strataBin string) {
	t.Helper()
	root = cleanOrCanonical(root)
	workDir = filepath.Join(root, "strata-v0.2.46")
	termDir := filepath.Join(workDir, "terminal")
	serveDir := filepath.Join(termDir, "serve")
	engDir := filepath.Join(termDir, "engine")
	venvBin := filepath.Join(workDir, ".venv", pickStr(runtime.GOOS == "windows", "Scripts", "bin"))
	for _, dir := range []string{serveDir, engDir, venvBin, filepath.Join(workDir, "install")} {
		must(t, os.MkdirAll(dir, 0o755))
	}
	mustWriteFile(t, filepath.Join(serveDir, "server.py"), []byte("# server\n"), 0o644)
	mustWriteFile(t, filepath.Join(termDir, "setup.py"), []byte("# setup\n"), 0o644)
	pyName := pickStr(runtime.GOOS == "windows", "python.exe", "python")
	binName := pickStr(runtime.GOOS == "windows", "strata.exe", "strata")
	pyExe := filepath.Join(venvBin, pyName)
	strataBin = filepath.Join(engDir, binName)
	mustWriteFile(t, pyExe, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	mustWriteFile(t, strataBin, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	instPath = filepath.Join(root, instFilename)
	raw, err := json.Marshal(map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            "strata",
		"version":           version,
		"executable":        pyExe,
		"working_directory": workDir,
		"runtime_roots":     []string{engDir, serveDir},
		"environment":       map[string]any{},
	})
	must(t, err)
	mustWriteFile(t, instPath, raw, 0o644)
	return instPath, workDir, strataBin
}

func TestStrataScanLaunchParityContract(t *testing.T) {
	tmp := t.TempDir()
	instPath, workDir, strataBin := buildTestStrataInstallation(t, tmp, "installation.json", "v0.2.46")
	instMap, err := engines.ReadInstallation(instPath)
	must(t, err)

	makePack := func(name string) (ggufPath, densePath, packDir, plePath string) {
		dir := filepath.Join(workDir, "terminal", "models", name)
		packDir = filepath.Join(dir, "pack")
		must(t, os.MkdirAll(packDir, 0o755))
		ggufPath = filepath.Join(dir, "trunk40.gguf")
		densePath = filepath.Join(dir, "dense.gguf")
		plePath = filepath.Join(dir, "ple.gguf")
		mustWriteFile(t, ggufPath, buildCoreTestGGUF("qwen4exp"), 0o644)
		mustWriteFile(t, densePath, []byte("dense"), 0o644)
		mustWriteFile(t, plePath, []byte("ple"), 0o644)
		return ggufPath, densePath, packDir, plePath
	}

	_, _, _, _ = makePack("valid-rel")
	validRelCfg := filepath.Join(workDir, "install", "strata-valid-rel.json")
	rawValidRel, _ := json.Marshal(map[string]any{
		"arch":       "qwen4exp_q4_lite",
		"model_name": "qwen4-35b-a3b-balanced",
		"exe":        strataBin,
		"cwd":        "terminal",
		"qwen4_mtp":  "",
		"qwen4_loop": false,
		"args": []string{
			"--native", filepath.Join("models", "valid-rel", "trunk40.gguf"),
			"--native-dense-gguf", filepath.Join("models", "valid-rel", "dense.gguf"),
			"--pack", filepath.Join("models", "valid-rel", "pack"),
			"--ple-gguf", filepath.Join("models", "valid-rel", "ple.gguf"),
			"--max-context", "8192",
		},
	})
	mustWriteFile(t, validRelCfg, rawValidRel, 0o644)

	cfgWeightsDir := filepath.Join(workDir, "install", "weights")
	cfgPackDir := filepath.Join(cfgWeightsDir, "pack")
	must(t, os.MkdirAll(cfgPackDir, 0o755))
	mustWriteFile(t, filepath.Join(cfgWeightsDir, "trunk40.gguf"), buildCoreTestGGUF("qwen4exp"), 0o644)
	mustWriteFile(t, filepath.Join(cfgWeightsDir, "dense.gguf"), []byte("dense"), 0o644)
	mustWriteFile(t, filepath.Join(cfgWeightsDir, "ple.gguf"), []byte("ple"), 0o644)
	validCfgCwd := filepath.Join(workDir, "install", "strata-valid-cfg-cwd.json")
	rawValidCfgCwd, _ := json.Marshal(map[string]any{
		"arch":       "qwen4exp_q4_lite",
		"model_name": "qwen4-35b-a3b-balanced",
		"exe":        strataBin,
		"cwd":        "weights",
		"args": []string{
			"--native", "trunk40.gguf",
			"--native-dense-gguf", "dense.gguf",
			"--pack", "pack",
			"--ple-gguf", "ple.gguf",
			"--max-context", "8192",
		},
	})
	mustWriteFile(t, validCfgCwd, rawValidCfgCwd, 0o644)

	ggufB, _, packB, pleB := makePack("broken-no-dense")
	brokenNoDenseCfg := filepath.Join(workDir, "install", "strata-broken-no-dense.json")
	rawBrokenNoDense, _ := json.Marshal(map[string]any{
		"arch":       "qwen4exp_q4_lite",
		"model_name": "qwen4-35b-a3b-balanced",
		"exe":        strataBin,
		"cwd":        workDir,
		"args": []string{
			"--native", ggufB,
			"--pack", packB,
			"--ple-gguf", pleB,
			"--max-context", "8192",
		},
	})
	mustWriteFile(t, brokenNoDenseCfg, rawBrokenNoDense, 0o644)

	ggufC, denseC, packC, pleC := makePack("broken-mtp")
	brokenMTPCfg := filepath.Join(workDir, "install", "strata-broken-mtp.json")
	rawBrokenMTP, _ := json.Marshal(map[string]any{
		"arch":       "qwen4exp_q4_lite",
		"model_name": "qwen4-35b-a3b-balanced",
		"exe":        strataBin,
		"cwd":        workDir,
		"qwen4_mtp":  filepath.Join(tmp, "missing-mtp.gguf"),
		"args": []string{
			"--native", ggufC,
			"--native-dense-gguf", denseC,
			"--pack", packC,
			"--ple-gguf", pleC,
			"--max-context", "8192",
		},
	})
	mustWriteFile(t, brokenMTPCfg, rawBrokenMTP, 0o644)

	scanned, _ := scanPolystrataModelConfigs([]string{instPath}, nil)
	byPath := map[string]registryEntry{}
	for _, ent := range scanned {
		byPath[ent.path] = ent
	}

	wantAvail := map[string]bool{
		cleanOrCanonical(validRelCfg):      true,
		cleanOrCanonical(validCfgCwd):      true,
		cleanOrCanonical(brokenNoDenseCfg): false,
		cleanOrCanonical(brokenMTPCfg):     false,
	}
	for cfgPath, expectedAvail := range wantAvail {
		ent, ok := byPath[cfgPath]
		if !ok {
			t.Fatalf("scanPolystrataModelConfigs missed %s", cfgPath)
		}
		outDir := t.TempDir()
		_, resolveErr := preparation.ResolvePolystrataModel(preparation.PolystrataResolveOptions{
			Installation: instMap,
			ModelInput:   cfgPath,
			OutDir:       outDir,
		})
		launchOK := resolveErr == nil
		if ent.model.Available != launchOK {
			t.Errorf("scan/launch parity mismatch for %s: scan Available=%v (reason=%q), launch err=%v", filepath.Base(cfgPath), ent.model.Available, ent.model.Reason, resolveErr)
		}
		if ent.model.Available != expectedAvail {
			t.Errorf("unexpected availability for %s: got %v, want %v (launchErr=%v)", filepath.Base(cfgPath), ent.model.Available, expectedAvail, resolveErr)
		}
	}
}

func TestStrataExternalInstallationDisplayNameAndGlimmerCompat(t *testing.T) {
	tmp := t.TempDir()
	instPath, _, _ := buildTestStrataInstallation(t, tmp, "strata-python.json", "v0.2.46")
	entries := installationEntries([]string{instPath})
	if len(entries) != 1 {
		t.Fatalf("installationEntries count = %d, want 1", len(entries))
	}
	nameEntries(entries, true)
	if got := entries[0].engine.Name; got != "Strata · v0.2.46" {
		t.Fatalf("external strata installation display name = %q, want %q", got, "Strata · v0.2.46")
	}

	strataEng := EngineAsset{Name: "Strata · v0.2.46", Family: inferyard.StrataFamily, Backend: "cuda"}
	polyEng := EngineAsset{Name: "PolyStrata · v0.2.20", Family: inferyard.PolystrataFamily, Backend: "cuda"}
	glimmer := ModelAsset{Name: "Muse-Glimmer-Q4.gguf", Format: "gguf", Architecture: "muse-glimmer", Available: true}
	if !CompatibleStandaloneEngine(glimmer, strataEng) {
		t.Fatal("strata must be compatible with muse-glimmer GGUF in parity with preparation.ResolveStrataModel")
	}
	strataPack := ModelAsset{Name: "qwen4-35b-a3b-balanced", Format: "strata_pack", PackFamily: inferyard.StrataFamily, Available: true}
	polyPack := ModelAsset{Name: "polystrata-qwen38-iq3-s", Format: "strata_pack", PackFamily: inferyard.PolystrataFamily, Available: true}
	if !CompatibleStandaloneEngine(strataPack, strataEng) || CompatibleStandaloneEngine(strataPack, polyEng) {
		t.Fatal("strata_pack with PackFamily=strata must match only strata")
	}
	if !CompatibleStandaloneEngine(polyPack, polyEng) || CompatibleStandaloneEngine(polyPack, strataEng) {
		t.Fatal("strata_pack with PackFamily=polystrata must match only polystrata")
	}
}

func TestURLEvalEngineIsolationAndManagedSetupContract(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	s.mu.Lock()
	s.downloads = append(s.downloads, &downloadEntry{Task: DownloadTask{
		TaskId:      "poly-active",
		Kind:        "polystrata",
		DisplayName: "PolyStrata · v0.2.20-poly.19",
		State:       "downloading",
	}})
	s.mu.Unlock()

	if tk, ok := s.activeEngineDownloadForFamily(inferyard.PolystrataFamily); !ok || tk.TaskId != "poly-active" {
		t.Fatalf("activeEngineDownloadForFamily(polystrata) = (%+v, %v), want poly-active", tk, ok)
	}
	if tk, ok := s.activeEngineDownloadForFamily(inferyard.StrataFamily); ok {
		t.Fatalf("activeEngineDownloadForFamily(strata) must not match polystrata task: got %+v", tk)
	}

	s.mu.Lock()
	s.downloads = append(s.downloads, &downloadEntry{Task: DownloadTask{
		TaskId:      "strata-active",
		Kind:        ManagedStrataInstallMode,
		DisplayName: "Strata · v0.2.46",
		State:       "downloading",
	}})
	s.mu.Unlock()
	if tk, ok := s.activeEngineDownloadForFamily(inferyard.StrataFamily); !ok || tk.TaskId != "strata-active" {
		t.Fatalf("activeEngineDownloadForFamily(strata) = (%+v, %v), want strata-active", tk, ok)
	}

	ws2 := initTestWorkspace(t)
	s2 := newTestService(t, ws2)
	calledPolySetup := false
	t.Cleanup(SetTestPreparePolystrata(func(_ context.Context, opts provisioning.PolystrataPrepareOptions) (map[string]any, error) {
		calledPolySetup = true
		instPath := filepath.Join(opts.OutDir, "installation.json")
		must(t, os.MkdirAll(opts.OutDir, 0o755))
		mustWriteFile(t, instPath, []byte(`{"family":"polystrata"}`), 0o644)
		return map[string]any{"installation_path": instPath}, nil
	}))
	t.Cleanup(SetTestCheckEngine(func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error) {
		return &engines.CheckExecution{ExitCode: 0, Details: map[string]any{"eligible": true, "family": "polystrata"}}, nil
	}))
	_, _, apiErr := s2.ensureLocalURLEvalEngine(t.Context(), "task-poly", ws2, "", inferyard.PolystrataFamily)
	if !calledPolySetup {
		t.Fatalf("ensureLocalURLEvalEngine(polystrata) did not invoke managed PolyStrata setup (err=%+v)", apiErr)
	}
}
