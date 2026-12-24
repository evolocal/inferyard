package engines

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"testing"
)

func TestDetectStandaloneVenvsOMLXPolystrataAndStrata(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	cwd := filepath.Join(tmp, "cwd")
	_ = os.MkdirAll(home, 0o755)
	_ = os.MkdirAll(cwd, 0o755)

	// 1. llama-cpp symlink with sibling lib directory
	cellarLlama := writeTestFile(t, filepath.Join(tmp, "cellar", "bin", "llama-server"), []byte("bin"), 0o755)
	_ = os.MkdirAll(filepath.Join(tmp, "cellar", "lib"), 0o755)
	llamaLink := filepath.Join(tmp, "brew", "bin", "llama-server")
	_ = os.MkdirAll(filepath.Dir(llamaLink), 0o755)
	if runtime.GOOS != "windows" {
		if err := os.Symlink(cellarLlama, llamaLink); err != nil {
			t.Fatalf("symlink llama: %v", err)
		}
	} else {
		llamaLink = cellarLlama
	}

	// 2. mlx-lm & vllm venvs
	mlxVenv := filepath.Join(tmp, "venvs", "mlx-env")
	makeTestVenv(t, mlxVenv, "mlx-lm")
	vllmVenv := filepath.Join(home, ".venvs", "vllm-env")
	makeTestVenv(t, vllmVenv, "vllm")

	// 3. oMLX: Homebrew shebang script deduplicated to venv, standalone shim, and .app bundle
	omlxLibexec := filepath.Join(tmp, "brew", "opt", "omlx", "libexec")
	omlxPy := makeTestVenv(t, omlxLibexec, "omlx")
	omlxPyRes, _ := safeResolve(omlxPy)
	brewOMLXScript := writeTestFile(t, filepath.Join(tmp, "brew", "bin", "omlx"), []byte("#!"+omlxPyRes+"\nfrom omlx.cli import main\n"), 0o755)
	homeShim := writeTestFile(t, filepath.Join(home, ".omlx", "bin", "omlx"), []byte("#!/bin/sh\n"), 0o755)
	appCLI := writeTestFile(t, filepath.Join(tmp, "Applications", "oMLX.app", "Contents", "MacOS", "omlx-cli"), []byte("macho"), 0o755)

	// 4. Deferred oMLX fallback when venv lacks omlx package
	emptyVenv := filepath.Join(tmp, "empty-venv")
	emptyPy := makeTestVenv(t, emptyVenv, "")
	emptyPyRes, _ := safeResolve(emptyPy)
	deferredScript := writeTestFile(t, filepath.Join(tmp, "deferred", "omlx"), []byte("#!"+emptyPyRes+"\n"), 0o755)

	// 5. PolyStrata and versioned Strata
	polyRoot := filepath.Join(tmp, "polystrata-dev")
	makeTestPolystrataLayout(t, polyRoot)
	strataRoot := filepath.Join(tmp, "strata-v0.2.26")
	makeTestStrataLayout(t, strataRoot)
	cfgFile := writeTestFile(t, filepath.Join(strataRoot, "install", "strata-qwen4.json"), []byte(`{}`), 0o644)
	cfgRes, _ := safeResolve(cfgFile)

	sys, _ := currentPlatform()
	env := detectEnv{
		home: home, cwd: cwd, system: sys,
		getenv: func(string) string { return "" }, lookPath: func(string) string { return "" },
	}
	res, err := detectLocalEngines(context.Background(), []string{
		llamaLink, mlxVenv, brewOMLXScript, filepath.Join(tmp, "Applications", "oMLX.app"),
		deferredScript, polyRoot, strataRoot,
	}, env)
	if err != nil {
		t.Fatalf("detectLocalEngines: %v", err)
	}
	details := res.toDetails()
	if details["definition"] != detectDefinition || details["model_requests_sent"] != 0 {
		t.Fatalf("unexpected details header: %v", details)
	}
	cands, ok := details["candidates"].([]map[string]any)
	if !ok {
		t.Fatalf("candidates has unexpected type %T", details["candidates"])
	}

	byFamily := map[string][]map[string]any{}
	for i, c := range cands {
		fam := c["family"].(string)
		byFamily[fam] = append(byFamily[fam], c)
		if i > 0 {
			pf, pe, ce := cands[i-1]["family"].(string), cands[i-1]["executable"].(string), c["executable"].(string)
			if pf > fam || (pf == fam && pe > ce) {
				t.Fatalf("candidates not sorted at %d", i)
			}
		}
		_, hasDataDir := c["data_dir"]
		_, hasVersion := c["version"]
		_, hasModelCfgs := c["model_configs"]
		if isStrataFamily(fam) {
			if !hasDataDir || !hasVersion || !hasModelCfgs {
				t.Fatalf("%s candidate missing strata extra keys: %v", fam, c)
			}
		} else if hasDataDir || hasVersion || hasModelCfgs {
			t.Fatalf("non-strata family %s must not include strata extra keys: %v", fam, c)
		}
	}

	if len(byFamily["llama-cpp"]) != 1 {
		t.Fatalf("expected 1 llama-cpp candidate, got %d", len(byFamily["llama-cpp"]))
	}
	if runtime.GOOS != "windows" && len(byFamily["llama-cpp"][0]["runtime_roots"].([]string)) != 2 {
		t.Fatalf("expected cellar bin+lib runtime_roots, got %v", byFamily["llama-cpp"][0]["runtime_roots"])
	}
	if len(byFamily["mlx-lm"]) != 1 || len(byFamily["vllm"]) != 1 {
		t.Fatalf("expected 1 mlx-lm and 1 vllm candidate, got mlx=%d vllm=%d", len(byFamily["mlx-lm"]), len(byFamily["vllm"]))
	}
	if len(byFamily["omlx"]) != 4 {
		t.Fatalf("expected 4 omlx candidates, got %d: %v", len(byFamily["omlx"]), byFamily["omlx"])
	}
	homeShimRes, _ := safeResolve(homeShim)
	appCLIRes, _ := safeResolve(appCLI)
	brewScriptRes, _ := safeResolve(brewOMLXScript)
	omlxExes := map[string]bool{}
	for _, c := range byFamily["omlx"] {
		omlxExes[c["executable"].(string)] = true
	}
	if !omlxExes[homeShimRes] || !omlxExes[appCLIRes] || omlxExes[brewScriptRes] {
		t.Fatalf("unexpected omlx executables: %v", omlxExes)
	}
	if len(byFamily["polystrata"]) != 1 || byFamily["polystrata"][0]["version"] != "v0.9.1" {
		t.Fatalf("unexpected polystrata candidate: %v", byFamily["polystrata"])
	}
	if len(byFamily["strata"]) != 1 || byFamily["strata"][0]["version"] != "v0.2.26" {
		t.Fatalf("unexpected strata candidate: %v", byFamily["strata"])
	}
	if strataCfgs := byFamily["strata"][0]["model_configs"].([]string); len(strataCfgs) != 1 || strataCfgs[0] != cfgRes {
		t.Fatalf("unexpected strata model_configs: %v (want [%s])", strataCfgs, cfgRes)
	}
}

func TestDetectSplashAndSkipInternalEngineBinary(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	cwd := filepath.Join(tmp, "cwd")
	_ = os.MkdirAll(home, 0o755)
	_ = os.MkdirAll(cwd, 0o755)

	// Packaged Splash root with wrapper + internal engine/splash + install/launcher.py.
	splashRoot := filepath.Join(tmp, "splash-1.9.1")
	splashWrapper := writeTestFile(t, filepath.Join(splashRoot, "splash"), []byte("#!/bin/sh\n"), 0o755)
	writeTestFile(t, filepath.Join(splashRoot, "install", "launcher.py"), []byte("# launcher\n"), 0o644)
	internalBin := writeTestFile(t, filepath.Join(splashRoot, "engine", "splash"), []byte("macho"), 0o755)

	// Direct Homebrew-style splash binary discovered via lookPath on Darwin.
	brewSplash := writeTestFile(t, filepath.Join(tmp, "brew", "bin", "splash"), []byte("#!/bin/sh\n"), 0o755)

	env := detectEnv{
		home: home, cwd: cwd, system: "Darwin",
		getenv: func(string) string { return "" },
		lookPath: func(name string) string {
			if name == "splash" {
				return brewSplash
			}
			return ""
		},
	}
	res, err := detectLocalEngines(context.Background(), []string{splashRoot, internalBin}, env)
	if err != nil {
		t.Fatalf("detectLocalEngines(splash): %v", err)
	}
	cands := res.toDetails()["candidates"].([]map[string]any)
	var splashExes, llamaExes []string
	for _, c := range cands {
		switch c["family"].(string) {
		case "splash":
			splashExes = append(splashExes, c["executable"].(string))
		case "llama-cpp":
			llamaExes = append(llamaExes, c["executable"].(string))
		}
	}
	if len(llamaExes) != 0 {
		t.Fatalf("splash binary must NOT be classified as llama-cpp, got %v", llamaExes)
	}
	wantWrapper, _ := safeResolve(splashWrapper)
	wantBrew, _ := safeResolve(brewSplash)
	wantInternal, _ := safeResolve(internalBin)
	gotSet := map[string]bool{}
	for _, exe := range splashExes {
		gotSet[exe] = true
	}
	if !gotSet[wantWrapper] || !gotSet[wantBrew] || gotSet[wantInternal] {
		t.Fatalf("unexpected splash candidates: got=%v wantWrapper=%q wantBrew=%q mustExclude=%q",
			splashExes, wantWrapper, wantBrew, wantInternal)
	}
}

func TestDetectStudioManagedWorkspaceEngineRoots(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	cwd := filepath.Join(tmp, "cwd")
	_ = os.MkdirAll(home, 0o755)
	_ = os.MkdirAll(cwd, 0o755)
	if wd, err := os.Getwd(); err == nil {
		t.Cleanup(func() { _ = os.Chdir(wd) })
	}
	if err := os.Chdir(cwd); err != nil {
		t.Fatalf("chdir cwd: %v", err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(tmp, "xdg-config"))
	t.Setenv("AppData", filepath.Join(tmp, "appdata"))
	t.Setenv("PATH", "")

	// 1. Studio-managed engine under ~/.inferyard/engines (configured workspace_root=~/.inferyard).
	defaultRoot := filepath.Join(home, ".inferyard", "engines")
	defaultSplash := writeTestFile(t, filepath.Join(defaultRoot, "splash-1.9.1", "splash"), []byte("#!/bin/sh\n"), 0o755)
	writeTestFile(t, filepath.Join(defaultRoot, "splash-1.9.1", "install", "launcher.py"), []byte("# launcher\n"), 0o644)
	writeTestFile(t, filepath.Join(defaultRoot, "splash-1.9.1", ".inferyard-managed-engine.json"), []byte(`{"definition":"inferyard-managed-engine.v1","family":"splash"}`), 0o644)
	internalBin := writeTestFile(t, filepath.Join(defaultRoot, "splash-1.9.1", "engine", "splash"), []byte("macho"), 0o755)

	res, err := Detect(context.Background(), DetectOptions{})
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	wantDefault, _ := safeResolve(defaultSplash)
	wantInternal, _ := safeResolve(internalBin)
	gotExes := map[string]bool{}
	for _, c := range res.Result.Candidates {
		if c.Family == "splash" {
			gotExes[c.Executable] = true
		}
	}
	if !gotExes[wantDefault] {
		t.Fatalf("expected Studio-managed splash %q, got %v", wantDefault, res.Result.Candidates)
	}
	if gotExes[wantInternal] {
		t.Fatalf("internal splash helper %q must not be detected", wantInternal)
	}

	// 2. Studio settings workspace_root points to a custom workspace root.
	cfgDir, err := os.UserConfigDir()
	if err != nil {
		t.Fatalf("UserConfigDir: %v", err)
	}
	customWS := filepath.Join(tmp, "custom-workspace")
	customSplash := writeTestFile(t, filepath.Join(customWS, "engines", "splash", "splash"), []byte("#!/bin/sh\n"), 0o755)
	settingsPath := filepath.Join(cfgDir, "InferYard Studio", "settings.json")
	writeTestFile(t, settingsPath, []byte(`{"workspace_root":`+strconv.Quote(customWS)+`}`), 0o644)

	customRes, err := Detect(context.Background(), DetectOptions{})
	if err != nil {
		t.Fatalf("Detect(custom workspace): %v", err)
	}
	wantCustom, _ := safeResolve(customSplash)
	foundCustom := false
	for _, c := range customRes.Result.Candidates {
		if c.Family == "splash" && c.Executable == wantCustom {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Fatalf("expected splash from custom workspace_root %q, got %v", wantCustom, customRes.Result.Candidates)
	}
}

func TestDetectWorkspaceEnginePriority(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	cwd := filepath.Join(tmp, "cwd")
	cfgDir := filepath.Join(tmp, "cfg")
	_ = os.MkdirAll(home, 0o755)
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(cfgDir, 0o755)

	createWorkspaceSplash := func(workspaceRoot string) string {
		p := writeTestFile(t, filepath.Join(workspaceRoot, "engines", "splash", "splash"), []byte("#!/bin/sh\n"), 0o755)
		writeTestFile(t, filepath.Join(workspaceRoot, "engines", "splash", "install", "launcher.py"), []byte("# launcher\n"), 0o644)
		resolved, _ := safeResolve(p)
		return resolved
	}

	defaultSplash := createWorkspaceSplash(filepath.Join(home, ".inferyard"))
	// Name custom/default dirs so the lexicographic path sort would put default first if
	// workspace engines were mixed directly into extraPaths.
	customWS := filepath.Join(tmp, "zz-custom-workspace")
	customSplash := createWorkspaceSplash(customWS)
	writeTestFile(t, filepath.Join(cfgDir, "InferYard Studio", "settings.json"),
		[]byte(`{"workspace_root":`+strconv.Quote(customWS)+`}`), 0o644)

	pathDir := filepath.Join(tmp, "zzz-path-bin")
	pathSplash := writeTestFile(t, filepath.Join(pathDir, "splash"), []byte("#!/bin/sh\n"), 0o755)
	wantPath, _ := safeResolve(pathSplash)

	env := detectEnv{
		home: home, cwd: cwd, system: "Darwin",
		getenv: func(string) string { return "" },
		lookPath: func(name string) string {
			if name == "splash" {
				return pathSplash
			}
			return ""
		},
		workspaceEngineLayers: defaultWorkspaceEngineLayers(home, cfgDir),
	}
	res, err := detectLocalEngines(context.Background(), nil, env)
	if err != nil {
		t.Fatalf("detectLocalEngines: %v", err)
	}
	var gotOrder []string
	for _, c := range res.Candidates {
		if c.Family == "splash" {
			gotOrder = append(gotOrder, c.Executable)
		}
	}
	wantOrder := []string{wantPath, customSplash, defaultSplash}
	if len(gotOrder) != len(wantOrder) {
		t.Fatalf("splash candidate order = %v, want %v", gotOrder, wantOrder)
	}
	for i := range wantOrder {
		if gotOrder[i] != wantOrder[i] {
			t.Fatalf("splash candidate order = %v, want PATH > custom workspace_root > default: %v", gotOrder, wantOrder)
		}
	}
}
