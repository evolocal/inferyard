package main

import (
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
