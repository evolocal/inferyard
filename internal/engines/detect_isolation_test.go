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

	// 1. Both roots simultaneously via distinct env vars must resolve strictly to their own family.
	envVars := map[string]string{
		"STRATA_ROOT":     strataRoot,
		"POLYSTRATA_ROOT": polyRoot,
	}
	details, err := detectLocalEngines(context.Background(), nil, detectEnv{
		home:     home,
		cwd:      cwd,
		system:   sys,
		getenv:   func(k string) string { return envVars[k] },
		lookPath: func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("detectLocalEngines failed: %v", err)
	}
	cands, _ := details["candidates"].([]map[string]any)
	byFamily := map[string]map[string]any{}
	for _, c := range cands {
		fam, _ := c["family"].(string)
		byFamily[fam] = c
	}
	if len(byFamily) != 2 || byFamily["strata"] == nil || byFamily["polystrata"] == nil {
		t.Fatalf("expected isolated strata and polystrata candidates, got %+v", cands)
	}
	if roots, _ := byFamily["strata"]["runtime_roots"].([]string); len(roots) == 0 {
		t.Fatalf("expected non-empty strata runtime_roots")
	} else {
		for _, r := range roots {
			if strings.Contains(r, "engine-poly") || strings.Contains(r, "build-metal") {
				t.Fatalf("strata runtime_roots leaked polystrata path: %s", r)
			}
		}
	}
	if roots, _ := byFamily["polystrata"]["runtime_roots"].([]string); len(roots) == 0 {
		t.Fatalf("expected non-empty polystrata runtime_roots")
	} else {
		for _, r := range roots {
			if strings.Contains(r, "q4_lite") || strings.Contains(r, "strata_control") {
				t.Fatalf("polystrata runtime_roots leaked strata path: %s", r)
			}
		}
	}

	// 2. Setting POLYSTRATA_ROOT to a Strata Terminal dir must NOT misclassify it as polystrata.
	crossVars := map[string]string{
		"POLYSTRATA_ROOT": strataRoot,
	}
	crossDetails, err := detectLocalEngines(context.Background(), nil, detectEnv{
		home:     home,
		cwd:      cwd,
		system:   sys,
		getenv:   func(k string) string { return crossVars[k] },
		lookPath: func(string) string { return "" },
	})
	if err != nil {
		t.Fatalf("detectLocalEngines cross check failed: %v", err)
	}
	for _, c := range crossDetails["candidates"].([]map[string]any) {
		if c["family"] == "polystrata" {
			t.Fatalf("Strata Terminal directory under POLYSTRATA_ROOT must not be detected as polystrata: %+v", c)
		}
	}
}
