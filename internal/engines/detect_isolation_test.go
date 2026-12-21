package engines

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDetectStrataAndPolystrataAreIsolated(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	cwd := filepath.Join(tmp, "cwd")
	_ = os.MkdirAll(home, 0o755)
	_ = os.MkdirAll(cwd, 0o755)

	strataRoot := filepath.Join(tmp, "strata-v0.2.26")
	makeTestStrataLayout(t, strataRoot)
	polyRoot := filepath.Join(tmp, "polystrata-install")
	makeTestPolystrataLayout(t, polyRoot)
	sys, _ := currentPlatform()

	// 1. Both roots simultaneously via distinct env vars resolve strictly to their own family.
	envVars := map[string]string{"STRATA_ROOT": strataRoot, "POLYSTRATA_ROOT": polyRoot}
	res, err := detectLocalEngines(context.Background(), nil, detectEnv{
		home: home, cwd: cwd, system: sys,
		getenv: func(k string) string { return envVars[k] }, lookPath: func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("detectLocalEngines failed: %v", err)
	}
	byFamily := map[string]DetectedEngine{}
	for _, c := range res.Candidates {
		byFamily[c.Family] = c
	}
	if len(byFamily) != 2 {
		t.Fatalf("expected isolated strata and polystrata candidates, got %+v", res.Candidates)
	}
	for _, r := range byFamily["strata"].RuntimeRoots {
		if strings.Contains(r, "engine-poly") || strings.Contains(r, "build-metal") {
			t.Fatalf("strata runtime_roots leaked polystrata path: %s", r)
		}
	}
	for _, r := range byFamily["polystrata"].RuntimeRoots {
		if strings.Contains(r, "q4_lite") || strings.Contains(r, "strata_control") {
			t.Fatalf("polystrata runtime_roots leaked strata path: %s", r)
		}
	}

	// 2. Setting POLYSTRATA_ROOT to a Strata Terminal dir must NOT misclassify it as polystrata.
	crossVars := map[string]string{"POLYSTRATA_ROOT": strataRoot}
	crossRes, err := detectLocalEngines(context.Background(), nil, detectEnv{
		home: home, cwd: cwd, system: sys,
		getenv: func(k string) string { return crossVars[k] }, lookPath: func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("detectLocalEngines cross check failed: %v", err)
	}
	for _, c := range crossRes.Candidates {
		if c.Family == "polystrata" {
			t.Fatalf("Strata Terminal directory under POLYSTRATA_ROOT must not be detected as polystrata: %+v", c)
		}
	}
}
