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
	if !ok {
		t.Fatal("unable to locate caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func TestHeadlessBinariesDoNotDependOnMyGoOrGUI(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	root := repoRoot(t)
	targets := []string{
		"./cmd/inferyard",
		"./studio/cmd/inferyardd",
		"./studio/internal/l10n",
		"./studio/internal/core",
		"./internal/bundles",
		"./internal/catalogue",
		"./internal/catalog",
		"./internal/cleanup",
		"./internal/config",
		"./internal/community",
		"./internal/contracts/...",
		"./internal/evidence",
		"./internal/engine",
		"./internal/engine/drivers/...",
		"./internal/enginekit/...",
		"./internal/engines",
		"./internal/hostlock",
		"./internal/matrix",
		"./internal/platforms",
		"./internal/analysis",
		"./internal/preparation",
		"./internal/progress",
		"./internal/provisioning",
		"./internal/redaction",
		"./internal/reporting",
		"./internal/adapters",
		"./internal/runtime",
		"./internal/scoring",
		"./internal/embedded",
	}
	forbidden := []string{
		"github.com/egoist/mygo",
		"inferyard/studio/internal/pages",
		"inferyard/studio/internal/design",
		"inferyard/studio/internal/desktop",
		"inferyard/studio/internal/mygol10n",
	}
	for _, target := range targets {
		cmd := exec.Command("go", "list", "-deps", target)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go list -deps %s failed: %v\n%s", target, err, out)
		}
		for _, dep := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			for _, bad := range forbidden {
				if dep == bad || strings.HasPrefix(dep, bad+"/") {
					t.Errorf("headless target %s transitively imports forbidden GUI dependency %s", target, dep)
				}
			}
		}
	}
}

func TestRootInternalAndCLIDoNotDependOnStudio(t *testing.T) {
	root := repoRoot(t)
	forbidden := []string{
		"inferyard/studio",
		"github.com/egoist/mygo",
	}
	cmd := exec.Command("go", "list", "-deps", "./cmd/inferyard", "./internal/...")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps ./cmd/inferyard ./internal/... failed: %v\n%s", err, out)
	}
	for _, dep := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		for _, bad := range forbidden {
			if dep == bad || strings.HasPrefix(dep, bad+"/") {
				t.Errorf("root CLI/internal transitively imports forbidden dependency %s", dep)
			}
		}
	}
}

func TestEngineDriversAreMutuallyIsolated(t *testing.T) {
	root := repoRoot(t)
	driversDir := filepath.Join(root, "internal", "engine", "drivers")
	entries, err := os.ReadDir(driversDir)
	if err != nil {
		t.Fatalf("read drivers dir: %v", err)
	}
	var driverNames []string
	for _, entry := range entries {
		if !entry.IsDir() || entry.Name() == "all" {
			continue
		}
		driverNames = append(driverNames, entry.Name())
	}
	if len(driverNames) == 0 {
		t.Fatal("expected at least one engine driver under internal/engine/drivers")
	}

	const driverPrefix = "inferyard/internal/engine/drivers/"
	for _, self := range driverNames {
		target := "./internal/engine/drivers/" + self + "/..."
		cmd := exec.Command("go", "list", "-deps", target)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go list -deps %s failed: %v\n%s", target, err, out)
		}
		selfPrefix := driverPrefix + self
		for _, dep := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			if !strings.HasPrefix(dep, driverPrefix) {
				continue
			}
			if dep == selfPrefix || strings.HasPrefix(dep, selfPrefix+"/") {
				continue
			}
			t.Errorf("engine driver %q transitively imports sibling/aggregator driver package %s", self, dep)
		}
	}
}

func TestEngineContractDoesNotImportDriversOrHighLevel(t *testing.T) {
	root := repoRoot(t)
	targets := []string{
		"./internal/engine",
		"./internal/enginekit/...",
	}
	forbidden := []string{
		"inferyard/internal/engine/drivers",
		"inferyard/internal/engines",
		"inferyard/internal/config",
		"inferyard/internal/evidence",
		"inferyard/internal/provisioning",
		"inferyard/internal/preparation",
		"inferyard/internal/supervisor",
		"inferyard/internal/adapters",
		"inferyard/internal/runtime",
		"inferyard/internal/matrix",
		"inferyard/studio",
	}
	for _, target := range targets {
		cmd := exec.Command("go", "list", "-deps", target)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("go list -deps %s failed: %v\n%s", target, err, out)
		}
		for _, dep := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			for _, bad := range forbidden {
				if dep == bad || strings.HasPrefix(dep, bad+"/") {
					t.Errorf("engine contract target %s transitively imports forbidden package %s", target, dep)
				}
			}
		}
	}
}

func TestNoCrossEnginePredicatesInOrchestration(t *testing.T) {
	root := repoRoot(t)
	scanRoots := []string{
		filepath.Join(root, "studio", "internal"),
		filepath.Join(root, "internal", "matrix"),
		filepath.Join(root, "internal", "config"),
		filepath.Join(root, "internal", "provisioning"),
		filepath.Join(root, "internal", "preparation"),
	}
	forbiddenTokens := []string{
		"IsStrataServerFamily",
		"supervisor.IsStrataFamily",
		"supervisor.UnloadStrata",
		"FindPolystrataEngineBinaries",
		"ValidatePolystrataLayout",
	}
	for _, dir := range scanRoots {
		err := filepath.WalkDir(dir, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			raw, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}
			content := string(raw)
			for _, tok := range forbiddenTokens {
				if strings.Contains(content, tok) {
					rel, _ := filepath.Rel(root, path)
					t.Errorf("file %s uses removed legacy cross-engine helper %q; use engine driver/family-specific APIs instead", rel, tok)
				}
			}
			if strings.HasPrefix(filepath.Base(path), "polystrata_") {
				for _, strataTok := range []string{"strataTerminalArtifact", "matchStrataTerminalAsset", "newerStrataAsset"} {
					if strings.Contains(content, strataTok) {
						rel, _ := filepath.Rel(root, path)
						t.Errorf("polystrata file %s must not contain Strata update helper %q", rel, strataTok)
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s failed: %v", dir, err)
		}
	}
}
