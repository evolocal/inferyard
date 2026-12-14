package engines

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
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
	brewOMLXScript := writeTestFile(
		t,
		filepath.Join(tmp, "brew", "bin", "omlx"),
		[]byte("#!"+omlxPyRes+"\nfrom omlx.cli import main\n"),
		0o755,
	)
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
		home:     home,
		cwd:      cwd,
		system:   sys,
		getenv:   func(string) string { return "" },
		lookPath: func(string) string { return "" },
		stdLlama: nil,
		stdOMLX:  nil,
	}
	details, err := detectLocalEngines(context.Background(), []string{
		llamaLink,
		mlxVenv,
		brewOMLXScript,
		filepath.Join(tmp, "Applications", "oMLX.app"),
		deferredScript,
		polyRoot,
		strataRoot,
	}, env)
	if err != nil {
		t.Fatalf("detectLocalEngines: %v", err)
	}

	if details["definition"] != detectDefinition {
		t.Fatalf("unexpected definition: %v", details["definition"])
	}
	if details["model_requests_sent"] != 0 {
		t.Fatalf("unexpected model_requests_sent: %v", details["model_requests_sent"])
	}
	cands, ok := details["candidates"].([]map[string]any)
	if !ok {
		t.Fatalf("candidates has unexpected type %T", details["candidates"])
	}

	// Verify sorted by (family, executable) and extra keys strictly scoped to strata/polystrata.
	byFamily := map[string][]map[string]any{}
	for i, c := range cands {
		fam := c["family"].(string)
		byFamily[fam] = append(byFamily[fam], c)
		if i > 0 {
			pf := cands[i-1]["family"].(string)
			pe := cands[i-1]["executable"].(string)
			ce := c["executable"].(string)
			if pf > fam || (pf == fam && pe > ce) {
				t.Fatalf("candidates not sorted at %d: (%s,%s) before (%s,%s)", i, pf, pe, fam, ce)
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
	if runtime.GOOS != "windows" {
		roots := byFamily["llama-cpp"][0]["runtime_roots"].([]string)
		if len(roots) != 2 {
			t.Fatalf("expected cellar bin+lib runtime_roots, got %v", roots)
		}
	}
	if len(byFamily["mlx-lm"]) != 1 {
		t.Fatalf("expected 1 mlx-lm candidate, got %d", len(byFamily["mlx-lm"]))
	}
	if len(byFamily["vllm"]) != 1 {
		t.Fatalf("expected 1 vllm candidate, got %d", len(byFamily["vllm"]))
	}
	// Expect 4 omlx: venv python (deduped from brew script), homeShim, appCLI, deferredScript fallback.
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
	strataCfgs := byFamily["strata"][0]["model_configs"].([]string)
	if len(strataCfgs) != 1 || strataCfgs[0] != cfgRes {
		t.Fatalf("unexpected strata model_configs: %v (want [%s])", strataCfgs, cfgRes)
	}
}
