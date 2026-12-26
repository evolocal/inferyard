package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	want(t, ok, "unable to locate caller path")
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func assertNoForbiddenDeps(t *testing.T, label string, targets, forbidden []string, grouped bool) {
	t.Helper()
	root, batches := repoRoot(t), [][]string{targets}
	if !grouped {
		batches = nil
		for _, tgt := range targets {
			batches = append(batches, []string{tgt})
		}
	}
	for _, args := range batches {
		cmd := exec.Command("go", append([]string{"list", "-deps"}, args...)...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		want(t, err == nil, "go list -deps %v failed: %v\n%s", args, err, out)
		for _, dep := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			for _, bad := range forbidden {
				if dep == bad || strings.HasPrefix(dep, bad+"/") {
					t.Errorf("%s %v transitively imports forbidden dependency %s", label, args, dep)
				}
			}
		}
	}
}

func TestHeadlessBinariesDoNotDependOnMyGoOrGUI(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	assertNoForbiddenDeps(t, "headless target", []string{
		"./cmd/inferyard", "./studio/cmd/inferyardd", "./studio/internal/l10n", "./studio/internal/core",
		"./internal/bundles", "./internal/catalog", "./internal/cleanup", "./internal/clientconnect", "./internal/config", "./internal/community",
		"./internal/contracts/...", "./internal/evidence", "./internal/engine", "./internal/engines", "./internal/extensions", "./internal/hostlock",
		"./internal/matrix", "./internal/modelguard", "./internal/platforms", "./internal/analysis", "./internal/preparation", "./internal/progress",
		"./internal/provisioning", "./internal/redaction", "./internal/reporting", "./internal/adapters",
		"./internal/runtime", "./internal/scoring", "./internal/embedded",
	}, []string{"github.com/egoist/mygo", "inferyard/studio/internal/pages", "inferyard/studio/internal/design", "inferyard/studio/internal/desktop"}, false)
}

func TestRootInternalAndCLIDoNotDependOnStudio(t *testing.T) {
	assertNoForbiddenDeps(t, "root CLI/internal", []string{"./cmd/inferyard", "./internal/..."}, []string{"inferyard/studio", "github.com/egoist/mygo"}, true)
}

func TestEngineContractDoesNotImportHighLevel(t *testing.T) {
	assertNoForbiddenDeps(t, "engine contract target", []string{"./internal/engine"}, []string{
		"inferyard/internal/engines", "inferyard/internal/extensions", "inferyard/internal/config", "inferyard/internal/evidence",
		"inferyard/internal/provisioning", "inferyard/internal/preparation", "inferyard/internal/supervisor",
		"inferyard/internal/adapters", "inferyard/internal/runtime", "inferyard/internal/matrix", "inferyard/studio",
	}, false)
}

func TestExtensionsDirectImportsAreStdlibOnly(t *testing.T) {
	allowedInternal := map[string]bool{
		"inferyard/internal/agentbench":          true,
		"inferyard/internal/bundles":             true,
		"inferyard/internal/clientconnect":       true,
		"inferyard/internal/engine":              true,
		"inferyard/internal/supervisor":          true,
		"inferyard/internal/supervisor/proctree": true,
		"inferyard/internal/tuning":              true,
	}
	cmd := exec.Command("go", "list", "-f", `{{join .Imports "\n"}}`, "./internal/extensions")
	cmd.Dir = repoRoot(t)
	out, err := cmd.CombinedOutput()
	want(t, err == nil, "go list ./internal/extensions failed: %v\n%s", err, out)
	for _, imp := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		imp = strings.TrimSpace(imp)
		if imp == "" || allowedInternal[imp] {
			continue
		}
		first, _, _ := strings.Cut(imp, "/")
		if strings.Contains(first, ".") || strings.HasPrefix(imp, "inferyard/") {
			t.Errorf("internal/extensions must only directly import Go stdlib or approved core seams; forbidden import %q", imp)
		}
	}
}

func TestNoCrossEnginePredicatesInOrchestration(t *testing.T) {
	root := repoRoot(t)
	forbidden := []string{"IsStrataServerFamily", "supervisor.IsStrataFamily", "supervisor.UnloadStrata", "FindPolystrataEngineBinaries", "ValidatePolystrataLayout"}
	strataTokens := []string{"strataTerminalArtifact", "matchStrataTerminalAsset", "newerStrataAsset"}
	for _, relDir := range []string{"studio/internal", "internal/matrix", "internal/config", "internal/provisioning", "internal/preparation"} {
		dir := filepath.Join(root, filepath.FromSlash(relDir))
		noErr(t, filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return walkErr
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			content, rel := string(raw), ""
			rel, _ = filepath.Rel(root, path)
			for _, tok := range forbidden {
				if strings.Contains(content, tok) {
					t.Errorf("file %s uses removed legacy cross-engine helper %q", rel, tok)
				}
			}
			if strings.HasPrefix(filepath.Base(path), "polystrata_") {
				for _, tok := range strataTokens {
					if strings.Contains(content, tok) {
						t.Errorf("polystrata file %s must not contain Strata update helper %q", rel, tok)
					}
				}
			}
			return nil
		}))
	}
}
