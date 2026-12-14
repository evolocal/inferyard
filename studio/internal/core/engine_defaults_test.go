package core

import (
	"os"
	"path/filepath"
	"testing"
)

func TestApplyDefaultEngineFlagsAndCleanupCandidates(t *testing.T) {
	engines := []EngineAsset{
		{Name: "Strata · v0.2.26", Family: "strata", Version: "v0.2.26", Path: "/ws/engines/strata-v0.2.26/installation.json", Managed: true, Deletable: true},
		{Name: "Strata · v0.2.29", Family: "strata", Version: "v0.2.29", Path: "/ws/engines/strata-v0.2.29/installation.json", Managed: true, Deletable: true},
		{Name: "Strata · v0.2.28", Family: "strata", Version: "v0.2.28", Path: "/ws/engines/strata-v0.2.28/installation.json", Managed: true, Deletable: true},
		{Name: "llama.cpp · b13056", Family: "llama-cpp", Version: "b13056", Distribution: "ggml-org", Path: "/ws/engines/llama-b13056/llama-server", Managed: true, Deletable: true},
		{Name: "llama.cpp · PrismML · b12303", Family: "llama-cpp", Version: "prism-b12303-ba8becb", Distribution: "PrismML", Path: "/ws/engines/llama-prism-b12303/llama-server", Managed: true, Deletable: true},
		{Name: "llama.cpp", Family: "llama-cpp", Version: "b12900", Distribution: "ggml-org", Path: "/ext/llama.json", Managed: false, Deletable: false},
	}

	// Auto-defaults pick newest per track independently (strata, llama-cpp, llama-cpp:prism).
	ApplyDefaultEngineFlags(engines, nil, nil)
	if !engines[1].IsDefault || engines[0].IsDefault || engines[2].IsDefault {
		t.Fatalf("expected Strata v0.2.29 auto-default, got %+v", engines[:3])
	}
	if !engines[3].IsDefault || !engines[4].IsDefault || engines[5].IsDefault {
		t.Fatalf("expected separate llama-cpp and llama-cpp:prism defaults, got %+v", engines[3:])
	}

	// Explicit pin overrides strata to v0.2.28 while keeping v0.2.29 protected as newest during cleanup.
	ApplyDefaultEngineFlags(engines, map[string]string{"strata": "/ws/engines/strata-v0.2.28/installation.json"}, nil)
	if !engines[2].IsDefault || engines[1].IsDefault {
		t.Fatalf("expected pinned Strata v0.2.28 default, got %+v", engines[:3])
	}
	cands := CleanupCandidateEngines("strata", engines, nil)
	if len(cands) != 1 || cands[0].Name != "Strata · v0.2.26" {
		t.Fatalf("cleanup candidates with pinned v0.2.28 = %+v, want only v0.2.26", cands)
	}

	// Non-managed external llama.cpp must never appear in cleanup candidates.
	llamaCands := CleanupCandidateEngines("llama-cpp", engines, nil)
	if len(llamaCands) != 0 {
		t.Fatalf("expected 0 llama-cpp cleanup candidates, got %+v", llamaCands)
	}

	// Same-version managed directories prefer the dir matching current version as default and sort cleanup newest-first.
	sameVer := []EngineAsset{
		{Name: "mlx-lm · 0.32.2 · mlx-lm-0.31.1", Family: "mlx-lm", Version: "0.32.2", Path: "/ws/engines/mlx-lm-0.31.1/installation.json", Managed: true, Deletable: true},
		{Name: "mlx-lm · 0.32.2 · mlx-lm-0.32.2", Family: "mlx-lm", Version: "0.32.2", Path: "/ws/engines/mlx-lm-0.32.2/installation.json", Managed: true, Deletable: true},
	}
	ApplyDefaultEngineFlags(sameVer, nil, nil)
	if !sameVer[1].IsDefault || sameVer[0].IsDefault {
		t.Fatalf("expected mlx-lm-0.32.2 matching dir as default, got %+v", sameVer)
	}
	mlxCands := CleanupCandidateEngines("mlx-lm", sameVer, nil)
	if len(mlxCands) != 1 || mlxCands[0].Name != sameVer[0].Name {
		t.Fatalf("expected old mlx-lm-0.31.1 as cleanup candidate, got %+v", mlxCands)
	}

	// Multi-old-version cleanup candidates sort descending by version (v0.2.28 before v0.2.26).
	ApplyDefaultEngineFlags(engines, nil, nil)
	strataCands := CleanupCandidateEngines("strata", engines, nil)
	if len(strataCands) != 2 || strataCands[0].Name != "Strata · v0.2.28" || strataCands[1].Name != "Strata · v0.2.26" {
		t.Fatalf("expected Strata cleanup candidates sorted [v0.2.28, v0.2.26], got %+v", strataCands)
	}
}

func TestServiceSetDefaultEngineAndInspectCleanupOldEngines(t *testing.T) {
	_, ws := isolatedHomeAndBase(t)
	wsEngines := filepath.Join(ws, "engines")
	mkManagedVenv := func(dirName, ver string) string {
		dir := filepath.Join(wsEngines, dirName)
		venvDir := filepath.Join(dir, "venv")
		createManagedPython(t, venvDir)
		py := managedEnginePython(venvDir)
		inst := writeTestInstallation(t, dir, "mlx-lm", map[string]any{
			"version": ver, "executable": py, "runtime_roots": []string{venvDir}, "environment": map[string]string{},
		})
		writeManagedReceiptFixture(t, dir, "mlx-lm", ver, managedEngineVenvInstallMode, "")
		return inst
	}
	oldInst := mkManagedVenv("mlx-lm-0.31.1", "0.31.1")
	newInst := mkManagedVenv("mlx-lm-0.32.2", "0.32.2")

	svc := testService(t)
	configureTestService(svc, ws)
	reg := svc.Registry()
	if len(reg.Engines) != 2 {
		t.Fatalf("expected 2 managed mlx-lm engines, got %+v", reg.Engines)
	}
	// Verify managed installations inside workspace report workspace source rather than local_installation.
	for _, eng := range reg.Engines {
		if !eng.Managed {
			t.Fatalf("expected managed engine, got %+v", eng)
		}
		if eng.Source == "" {
			t.Fatalf("expected non-empty source on %+v", eng)
		}
	}

	// Pin older version as default and verify persistence.
	if _, apiErr := svc.SetDefaultEngine("mlx-lm · 0.31.1"); apiErr != nil {
		t.Fatalf("SetDefaultEngine failed: %+v", apiErr)
	}
	reg = svc.Registry()
	var oldDefault, newDefault bool
	for _, eng := range reg.Engines {
		if sameFileOrPath(eng.Path, oldInst) {
			oldDefault = eng.IsDefault
		}
		if sameFileOrPath(eng.Path, newInst) {
			newDefault = eng.IsDefault
		}
	}
	if !oldDefault || newDefault {
		t.Fatalf("expected 0.31.1 pinned default, got old=%v new=%v (%+v)", oldDefault, newDefault, reg.Engines)
	}

	// Switch default to newest version, then inspect & execute old-version cleanup.
	if _, apiErr := svc.SetDefaultEngine("mlx-lm · 0.32.2"); apiErr != nil {
		t.Fatalf("SetDefaultEngine(0.32.2) failed: %+v", apiErr)
	}
	plan, apiErr := svc.InspectOldEngineCleanup("mlx-lm")
	if apiErr != nil {
		t.Fatalf("InspectOldEngineCleanup failed: %+v", apiErr)
	}
	if len(plan.Items) != 1 || plan.Items[0].Name != "mlx-lm · 0.31.1" {
		t.Fatalf("unexpected cleanup plan: %+v", plan)
	}
	deleted, apiErr := svc.CleanupOldEngines(plan.Items)
	if apiErr != nil || deleted != 1 {
		t.Fatalf("CleanupOldEngines = (%d, %+v), want (1, nil)", deleted, apiErr)
	}
	if _, err := os.Stat(filepath.Dir(oldInst)); !os.IsNotExist(err) {
		t.Fatalf("expected old managed venv dir deleted, stat err=%v", err)
	}
	if _, err := os.Stat(newInst); err != nil {
		t.Fatalf("expected newest managed venv kept, stat err=%v", err)
	}
}

func TestCleanupOldEnginesRevalidatesNewlyVerifiedDefault(t *testing.T) {
	_, ws := isolatedHomeAndBase(t)
	wsEngines := filepath.Join(ws, "engines")
	mkManagedVenv := func(dirName, ver string) string {
		dir := filepath.Join(wsEngines, dirName)
		venvDir := filepath.Join(dir, "venv")
		createManagedPython(t, venvDir)
		py := managedEnginePython(venvDir)
		inst := writeTestInstallation(t, dir, "mlx-lm", map[string]any{
			"version": ver, "executable": py, "runtime_roots": []string{venvDir}, "environment": map[string]string{},
		})
		writeManagedReceiptFixture(t, dir, "mlx-lm", ver, managedEngineVenvInstallMode, "")
		return inst
	}
	oldInst := mkManagedVenv("mlx-lm-0.31.1", "0.31.1")
	newInst := mkManagedVenv("mlx-lm-0.32.2", "0.32.2")

	svc := testService(t)
	configureTestService(svc, ws)

	// Simulate 0.31.1 verified while 0.32.2 is still unverified when preview opens.
	svc.checkMu.Lock()
	svc.checks[cleanOrCanonical(oldInst)] = engineCheckEntry{
		verified: true,
		result:   EngineEligibility{State: EngineCheckEligible, Family: "mlx-lm", Version: "0.31.1"},
	}
	svc.checkMu.Unlock()

	plan, apiErr := svc.InspectOldEngineCleanup("mlx-lm")
	if apiErr != nil || len(plan.Items) != 1 || !sameFileOrPath(plan.Items[0].Path, newInst) {
		t.Fatalf("expected preview to list unverified 0.32.2 before verification completes, got plan=%+v err=%+v", plan, apiErr)
	}

	// Verification finishes for 0.32.2 while the confirmation modal is open -> 0.32.2 becomes default.
	svc.checkMu.Lock()
	svc.checks[cleanOrCanonical(newInst)] = engineCheckEntry{
		verified: true,
		result:   EngineEligibility{State: EngineCheckEligible, Family: "mlx-lm", Version: "0.32.2"},
	}
	svc.checkMu.Unlock()

	deleted, apiErr := svc.CleanupOldEngines(plan.Items)
	if deleted != 0 || apiErr == nil {
		t.Fatalf("expected stale cleanup plan refused without deleting new default, got deleted=%d err=%+v", deleted, apiErr)
	}
	if _, err := os.Stat(newInst); err != nil {
		t.Fatalf("expected newly verified default 0.32.2 preserved on disk, stat err=%v", err)
	}
}
