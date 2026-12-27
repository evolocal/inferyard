package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"inferyard/internal/enginecatalog"
	"inferyard/internal/provisioning"
)

func canonicalTempDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(d); err == nil {
		return filepath.Clean(resolved)
	}
	return filepath.Clean(d)
}

func setupBoundUpdatePaths(t *testing.T, withReadOnly bool) (*BoundPaths, string, string) {
	t.Helper()
	base := canonicalTempDir(t)
	ws := filepath.Join(base, "workspace")
	results := filepath.Join(ws, "results")
	models := filepath.Join(ws, "models")
	engDir := filepath.Join(ws, "engines")
	settingsPath := filepath.Join(base, "settings.json")
	for _, dir := range []string{ws, results, models, engDir} {
		must(t, os.MkdirAll(dir, 0o755))
	}
	mustWriteFile(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1","schema_version":1}`), 0o600)
	paths := &BoundPaths{
		Workspace: ws,
		Results:   results,
		Models:    models,
		Engines:   engDir,
		Settings:  settingsPath,
	}
	roEngDir := ""
	if withReadOnly {
		roEngDir = filepath.Join(base, "ro-engines")
		must(t, os.MkdirAll(roEngDir, 0o755))
		paths.ReadOnlyEngines = []string{roEngDir}
	}
	return paths, engDir, roEngDir
}

func setupVenvEngineFixture(t *testing.T, root, dirName, family, pkgName, ver, pyMinor string, managed bool, extraDists map[string]string) string {
	t.Helper()
	engRoot := filepath.Join(root, dirName)
	venv := filepath.Join(engRoot, "venv")
	py := filepath.Join(venv, "bin", "python")
	if runtime.GOOS == "windows" {
		py = filepath.Join(venv, "Scripts", "python.exe")
	}
	mustWriteFile(t, py, []byte("#!/bin/sh\n"), 0o755)
	site := filepath.Join(venv, "lib", "python3."+pyMinor, "site-packages")
	writeDist := func(name, version string) {
		distDir := strings.ReplaceAll(strings.ToLower(name), "-", "_") + "-" + version + ".dist-info"
		mustWriteFile(t, filepath.Join(site, distDir, "METADATA"), []byte("Name: "+name+"\nVersion: "+version+"\n"), 0o600)
	}
	writeDist(pkgName, ver)
	for name, version := range extraDists {
		writeDist(name, version)
	}
	inst := filepath.Join(engRoot, "installation.json")
	instRaw, err := json.Marshal(map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            family,
		"version":           ver,
		"executable":        py,
		"working_directory": engRoot,
		"runtime_roots":     []string{venv},
		"environment":       map[string]string{},
	})
	must(t, err)
	mustWriteFile(t, inst, instRaw, 0o600)
	if managed {
		recRaw, err := json.Marshal(map[string]any{
			"definition":   "inferyard-managed-engine.v1",
			"family":       family,
			"version":      ver,
			"install_mode": "managed_venv",
			"installed_at": "2026-12-03T04:00:00Z",
		})
		must(t, err)
		mustWriteFile(t, filepath.Join(engRoot, ".inferyard-managed-engine.json"), recRaw, 0o600)
	}
	return inst
}

func newBoundUpdateService(t *testing.T, paths *BoundPaths, extraInstalls []string, platform string) *Service {
	t.Helper()
	doc := map[string]any{"workspace_root": paths.Workspace}
	if len(extraInstalls) > 0 {
		doc["engine_installations"] = extraInstalls
	}
	raw, err := json.Marshal(doc)
	must(t, err)
	mustWriteFile(t, paths.Settings, raw, 0o600)
	s, err := New(t.Context(), Options{
		Paths:              paths,
		EngineStartTimeout: 3 * time.Second,
		Update:             UpdateOptions{DisableAutoDownload: true},
		EngineUpdate: EngineUpdateOptions{
			Platform:               platform,
			VerifiedFeedURL:        "off",
			DisableBackgroundCheck: true,
		},
	})
	must(t, err)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := s.Shutdown(ctx); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	return s
}

func findEngineByInstallPath(t *testing.T, reg Registry, instPath string) EngineAsset {
	t.Helper()
	want, err := canonical(instPath)
	must(t, err)
	for _, e := range reg.Engines {
		if got, err := canonical(e.Path); err == nil && got == want {
			return e
		}
	}
	t.Fatalf("engine for installation %q not found in %+v", instPath, reg.Engines)
	return EngineAsset{}
}

func TestEngineUpdatesSideBySideOMLXReadOnlyAndManagedVenv(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })
	_, omlxRel := enginecatalog.Embedded().MustTrack("omlx")
	latestVer := omlxRel.Version
	const oldVer = "0.8.7"

	t.Run("read_only_old_suppressed_by_writable_latest", func(t *testing.T) {
		paths, engDir, roEngDir := setupBoundUpdatePaths(t, true)
		oldInst := setupVenvEngineFixture(t, roEngDir, "omlx-"+oldVer, "omlx", "omlx", oldVer, "12", true, nil)
		newInst := setupVenvEngineFixture(t, engDir, "omlx-"+latestVer, "omlx", "omlx", latestVer, "12", true, nil)
		s := newBoundUpdateService(t, paths, nil, "darwin/arm64")

		reg := s.Registry()
		oldEng := findEngineByInstallPath(t, reg, oldInst)
		newEng := findEngineByInstallPath(t, reg, newInst)
		updates := s.EngineUpdates()
		st := s.EngineUpdateStatus()

		oldUpd := updates[oldEng.Name]
		newUpd := updates[newEng.Name]
		if !oldUpd.HasUpdate || !oldUpd.LatestInstalled || oldUpd.Action != EngineUpdateActionNone || oldUpd.CanOneClickUpdate() {
			t.Fatalf("expected read-only old oMLX suppressed, got %+v", oldUpd)
		}
		if newUpd.HasUpdate || newUpd.LatestInstalled || newUpd.Action != EngineUpdateActionNone {
			t.Fatalf("expected writable latest oMLX up to date, got %+v", newUpd)
		}
		if st.UpdatableCount != 0 {
			t.Fatalf("expected UpdatableCount=0, got %d (updates=%+v)", st.UpdatableCount, st.Updates)
		}
		if _, apiErr := s.UpdateEngine(oldEng.Name); apiErr == nil || apiErr.Code != "engine_up_to_date" {
			t.Fatalf("expected engine_up_to_date on suppressed read-only oMLX, got %+v", apiErr)
		}
	})

	t.Run("read_only_old_alone_uses_drawer_action", func(t *testing.T) {
		paths, _, roEngDir := setupBoundUpdatePaths(t, true)
		oldInst := setupVenvEngineFixture(t, roEngDir, "omlx-"+oldVer, "omlx", "omlx", oldVer, "12", true, nil)
		s := newBoundUpdateService(t, paths, nil, "darwin/arm64")

		oldEng := findEngineByInstallPath(t, s.Registry(), oldInst)
		st := s.EngineUpdateStatus()
		oldUpd := st.Updates[oldEng.Name]
		if !oldUpd.HasUpdate || oldUpd.LatestInstalled || oldUpd.Action != EngineUpdateActionDrawer || oldUpd.CanOneClickUpdate() {
			t.Fatalf("expected lone read-only old oMLX to use drawer action, got %+v", oldUpd)
		}
		if st.UpdatableCount != 1 {
			t.Fatalf("expected UpdatableCount=1, got %d", st.UpdatableCount)
		}
		if _, apiErr := s.UpdateEngine(oldEng.Name); apiErr == nil || apiErr.Code != "engine_update_manual_required" {
			t.Fatalf("expected engine_update_manual_required for lone read-only oMLX, got %+v", apiErr)
		}
	})

	t.Run("writable_managed_old_suppressed_by_writable_managed_latest", func(t *testing.T) {
		paths, engDir, _ := setupBoundUpdatePaths(t, false)
		oldInst := setupVenvEngineFixture(t, engDir, "omlx-"+oldVer, "omlx", "omlx", oldVer, "12", true, nil)
		newInst := setupVenvEngineFixture(t, engDir, "omlx-"+latestVer, "omlx", "omlx", latestVer, "12", true, nil)
		s := newBoundUpdateService(t, paths, nil, "darwin/arm64")

		reg := s.Registry()
		oldEng := findEngineByInstallPath(t, reg, oldInst)
		newEng := findEngineByInstallPath(t, reg, newInst)
		if !oldEng.Managed || !newEng.Managed {
			t.Fatalf("expected both writable oMLX installations managed, got old=%v new=%v", oldEng.Managed, newEng.Managed)
		}
		st := s.EngineUpdateStatus()
		oldUpd := st.Updates[oldEng.Name]
		newUpd := st.Updates[newEng.Name]
		if !oldUpd.HasUpdate || !oldUpd.LatestInstalled || oldUpd.Action != EngineUpdateActionNone {
			t.Fatalf("expected writable managed old oMLX suppressed, got %+v", oldUpd)
		}
		if newUpd.HasUpdate || newUpd.Action != EngineUpdateActionNone {
			t.Fatalf("expected writable managed latest oMLX up to date, got %+v", newUpd)
		}
		if st.UpdatableCount != 0 {
			t.Fatalf("expected UpdatableCount=0, got %d", st.UpdatableCount)
		}
		if _, apiErr := s.UpdateEngine(oldEng.Name); apiErr == nil || apiErr.Code != "engine_up_to_date" {
			t.Fatalf("expected engine_up_to_date on suppressed managed oMLX, got %+v", apiErr)
		}
	})

	t.Run("catalog_only_py313_old_suppressed_by_py312_latest", func(t *testing.T) {
		paths, engDir, roEngDir := setupBoundUpdatePaths(t, true)
		oldInst := setupVenvEngineFixture(t, roEngDir, "omlx-"+oldVer+"-py313", "omlx", "omlx", oldVer, "13", true, nil)
		newInst := setupVenvEngineFixture(t, engDir, "omlx-"+latestVer+"-py312", "omlx", "omlx", latestVer, "12", true, nil)
		s := newBoundUpdateService(t, paths, nil, "darwin/arm64")

		reg := s.Registry()
		oldEng := findEngineByInstallPath(t, reg, oldInst)
		newEng := findEngineByInstallPath(t, reg, newInst)
		st := s.EngineUpdateStatus()
		oldUpd := st.Updates[oldEng.Name]
		newUpd := st.Updates[newEng.Name]
		if oldUpd.Source != "catalog" || oldUpd.Distribution != "GitHub" {
			t.Fatalf("expected py313 old oMLX catalog source with GitHub distribution, got %+v", oldUpd)
		}
		if !oldUpd.HasUpdate || !oldUpd.LatestInstalled || oldUpd.Action != EngineUpdateActionNone {
			t.Fatalf("expected py313 old oMLX suppressed by py312 latest, got %+v", oldUpd)
		}
		if newUpd.HasUpdate || newUpd.Action != EngineUpdateActionNone {
			t.Fatalf("expected py312 latest oMLX up to date, got %+v", newUpd)
		}
		if st.UpdatableCount != 0 {
			t.Fatalf("expected UpdatableCount=0, got %d", st.UpdatableCount)
		}
	})

	t.Run("unmanaged_linked_writable_old_not_suppressed", func(t *testing.T) {
		paths, engDir, _ := setupBoundUpdatePaths(t, false)
		extDir := canonicalTempDir(t)
		linkedInst := setupVenvEngineFixture(t, extDir, "omlx-"+oldVer+"-linked", "omlx", "omlx", oldVer, "12", false, nil)
		newInst := setupVenvEngineFixture(t, engDir, "omlx-"+latestVer, "omlx", "omlx", latestVer, "12", true, nil)
		s := newBoundUpdateService(t, paths, []string{linkedInst}, "darwin/arm64")

		reg := s.Registry()
		linkedEng := findEngineByInstallPath(t, reg, linkedInst)
		newEng := findEngineByInstallPath(t, reg, newInst)
		if linkedEng.Managed || !newEng.Managed {
			t.Fatalf("expected linked unmanaged and workspace managed, got linked=%v new=%v", linkedEng.Managed, newEng.Managed)
		}
		st := s.EngineUpdateStatus()
		linkedUpd := st.Updates[linkedEng.Name]
		if !linkedUpd.HasUpdate || linkedUpd.LatestInstalled || linkedUpd.Action != EngineUpdateActionVenv || !linkedUpd.CanOneClickUpdate() {
			t.Fatalf("expected user-linked writable oMLX to remain actionable venv update, got %+v", linkedUpd)
		}
		if st.UpdatableCount != 1 {
			t.Fatalf("expected UpdatableCount=1, got %d", st.UpdatableCount)
		}
	})
}

func TestEngineUpdatesSideBySideMLXLMRepairAndManagedSuppression(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })
	_, mlxRel := enginecatalog.Embedded().MustTrack("mlx-lm")
	latestVer := mlxRel.Version
	const oldVer = "0.31.0"
	healthyExtras := map[string]string{
		"mlx-vlm":  provisioning.MLXVLMVersion,
		"tiktoken": "0.9.0",
	}

	t.Run("managed_old_suppressed_and_unmanaged_linked_kept", func(t *testing.T) {
		paths, engDir, _ := setupBoundUpdatePaths(t, false)
		extDir := canonicalTempDir(t)
		managedOldInst := setupVenvEngineFixture(t, engDir, "mlx-lm-"+oldVer, "mlx-lm", "mlx-lm", oldVer, "12", true, healthyExtras)
		managedNewInst := setupVenvEngineFixture(t, engDir, "mlx-lm-"+latestVer, "mlx-lm", "mlx-lm", latestVer, "12", true, healthyExtras)
		linkedOldInst := setupVenvEngineFixture(t, extDir, "mlx-lm-"+oldVer+"-linked", "mlx-lm", "mlx-lm", oldVer, "12", false, healthyExtras)
		s := newBoundUpdateService(t, paths, []string{linkedOldInst}, "darwin/arm64")

		reg := s.Registry()
		managedOld := findEngineByInstallPath(t, reg, managedOldInst)
		managedNew := findEngineByInstallPath(t, reg, managedNewInst)
		linkedOld := findEngineByInstallPath(t, reg, linkedOldInst)
		st := s.EngineUpdateStatus()

		if u := st.Updates[managedOld.Name]; !u.HasUpdate || !u.LatestInstalled || u.Action != EngineUpdateActionNone {
			t.Fatalf("expected managed old mlx-lm suppressed, got %+v", u)
		}
		if u := st.Updates[managedNew.Name]; u.HasUpdate || u.Action != EngineUpdateActionNone {
			t.Fatalf("expected healthy latest mlx-lm up to date, got %+v", u)
		}
		if u := st.Updates[linkedOld.Name]; !u.HasUpdate || u.LatestInstalled || u.Action != EngineUpdateActionVenv {
			t.Fatalf("expected unmanaged linked old mlx-lm actionable, got %+v", u)
		}
		if st.UpdatableCount != 1 {
			t.Fatalf("expected UpdatableCount=1, got %d", st.UpdatableCount)
		}
	})

	t.Run("writable_component_repair_not_suppressed_by_healthy_latest", func(t *testing.T) {
		paths, engDir, _ := setupBoundUpdatePaths(t, false)
		brokenInst := setupVenvEngineFixture(t, engDir, "mlx-lm-broken", "mlx-lm", "mlx-lm", latestVer, "12", true, map[string]string{"tiktoken": "0.9.0"})
		healthyInst := setupVenvEngineFixture(t, engDir, "mlx-lm-healthy", "mlx-lm", "mlx-lm", latestVer, "12", true, healthyExtras)
		s := newBoundUpdateService(t, paths, nil, "darwin/arm64")

		reg := s.Registry()
		brokenEng := findEngineByInstallPath(t, reg, brokenInst)
		healthyEng := findEngineByInstallPath(t, reg, healthyInst)
		st := s.EngineUpdateStatus()

		brokenUpd := st.Updates[brokenEng.Name]
		if !brokenUpd.HasUpdate || brokenUpd.LatestInstalled || brokenUpd.Action != EngineUpdateActionVenv || !brokenUpd.IsComponentRepairOnly() {
			t.Fatalf("expected writable mlx-lm missing mlx-vlm to keep repair action, got %+v", brokenUpd)
		}
		if u := st.Updates[healthyEng.Name]; u.HasUpdate || u.Action != EngineUpdateActionNone {
			t.Fatalf("expected healthy latest mlx-lm up to date, got %+v", u)
		}
		if st.UpdatableCount != 1 {
			t.Fatalf("expected UpdatableCount=1 for component repair, got %d", st.UpdatableCount)
		}
	})

	t.Run("read_only_missing_mlx_vlm_does_not_advertise_repair", func(t *testing.T) {
		paths, _, roEngDir := setupBoundUpdatePaths(t, true)
		roInst := setupVenvEngineFixture(t, roEngDir, "mlx-lm-ro", "mlx-lm", "mlx-lm", latestVer, "12", true, map[string]string{"tiktoken": "0.9.0"})
		s := newBoundUpdateService(t, paths, nil, "darwin/arm64")

		roEng := findEngineByInstallPath(t, s.Registry(), roInst)
		st := s.EngineUpdateStatus()
		roUpd := st.Updates[roEng.Name]
		if roUpd.HasUpdate || roUpd.Action != EngineUpdateActionNone || roUpd.IsComponentRepairOnly() {
			t.Fatalf("expected read-only mlx-lm at latest not to advertise in-place repair, got %+v", roUpd)
		}
		if st.UpdatableCount != 0 {
			t.Fatalf("expected UpdatableCount=0, got %d", st.UpdatableCount)
		}
	})

	t.Run("incomplete_read_only_latest_missing_tiktoken_does_not_suppress_writable_old", func(t *testing.T) {
		paths, engDir, roEngDir := setupBoundUpdatePaths(t, true)
		oldInst := setupVenvEngineFixture(t, engDir, "mlx-lm-"+oldVer, "mlx-lm", "mlx-lm", oldVer, "12", true, healthyExtras)
		roInst := setupVenvEngineFixture(t, roEngDir, "mlx-lm-"+latestVer+"-ro", "mlx-lm", "mlx-lm", latestVer, "12", true, map[string]string{"mlx-vlm": provisioning.MLXVLMVersion})
		s := newBoundUpdateService(t, paths, nil, "darwin/arm64")

		reg := s.Registry()
		oldEng := findEngineByInstallPath(t, reg, oldInst)
		roEng := findEngineByInstallPath(t, reg, roInst)
		st := s.EngineUpdateStatus()
		roUpd := st.Updates[roEng.Name]
		oldUpd := st.Updates[oldEng.Name]
		if roUpd.HasUpdate || roUpd.Action != EngineUpdateActionNone || len(roUpd.MissingComponents) != 1 || roUpd.MissingComponents[0] != "tiktoken" {
			t.Fatalf("expected read-only mlx-lm missing tiktoken reported without in-place repair, got %+v", roUpd)
		}
		if !oldUpd.HasUpdate || oldUpd.LatestInstalled || oldUpd.Action != EngineUpdateActionVenv || !oldUpd.CanOneClickUpdate() {
			t.Fatalf("expected writable old mlx-lm to remain actionable when read-only latest lacks tiktoken, got %+v", oldUpd)
		}
		if st.UpdatableCount != 1 {
			t.Fatalf("expected UpdatableCount=1, got %d", st.UpdatableCount)
		}
	})
}

func TestEngineUpdatesCoverageKeyMultiDistributionAndVariantIsolation(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })
	_, upRel := enginecatalog.Embedded().MustTrack("llama-cpp-upstream")
	_, prismRel := enginecatalog.Embedded().MustTrack("llama-cpp-prism")
	remMac := verifiedCatalogToRemoteReleases(enginecatalog.Embedded(), "darwin/arm64", "0.0.99", time.Now().UTC())
	remLinux := verifiedCatalogToRemoteReleases(enginecatalog.Embedded(), "linux/amd64", "0.0.99", time.Now().UTC())

	t.Run("ggml_org_and_prismml_do_not_cross_suppress", func(t *testing.T) {
		eval := evaluateEngineUpdates(engineUpdateEvalInput{
			platform: "darwin/arm64",
			engines: []registryEntry{
				{engine: EngineAsset{Name: "llama-cpp-up", Family: "llama-cpp", Managed: true}, family: "llama-cpp", path: "/engines/llama-cpp-up/llama-server"},
				{engine: EngineAsset{Name: "llama-cpp-prism-old", Family: "llama-cpp", Distribution: "PrismML", Managed: true}, family: "llama-cpp", path: "/engines/llama-cpp-prism-old/llama-server"},
			},
			versionByName: map[string]string{"llama-cpp-up": upRel.Version, "llama-cpp-prism-old": "prism-b10000"},
			remote:        remMac,
		})
		if eval["llama-cpp-up"].HasUpdate {
			t.Fatalf("expected ggml-org latest up to date, got %+v", eval["llama-cpp-up"])
		}
		if u := eval["llama-cpp-prism-old"]; !u.HasUpdate || u.LatestInstalled || u.Action != EngineUpdateActionDownload {
			t.Fatalf("expected PrismML old NOT suppressed by ggml-org latest, got %+v", u)
		}
		if got := countUpdatableEngineTargets(eval); got != 1 {
			t.Fatalf("expected UpdatableCount=1, got %d", got)
		}
	})

	t.Run("cuda_and_cpu_variants_do_not_cross_suppress", func(t *testing.T) {
		eval := evaluateEngineUpdates(engineUpdateEvalInput{
			platform: "linux/amd64",
			engines: []registryEntry{
				{engine: EngineAsset{Name: "llama-cpp-cuda", Family: "llama-cpp", Managed: true}, family: "llama-cpp", displayName: "llama-cpp cuda", path: "/engines/llama-cuda/llama-server"},
				{engine: EngineAsset{Name: "llama-cpp-cpu-old", Family: "llama-cpp", Managed: true}, family: "llama-cpp", displayName: "llama-cpp cpu", path: "/engines/llama-cpu-old/llama-server"},
			},
			versionByName: map[string]string{"llama-cpp-cuda": upRel.Version, "llama-cpp-cpu-old": "b8500"},
			remote:        remLinux,
		})
		if eval["llama-cpp-cuda"].HasUpdate {
			t.Fatalf("expected CUDA latest up to date, got %+v", eval["llama-cpp-cuda"])
		}
		if u := eval["llama-cpp-cpu-old"]; !u.HasUpdate || u.LatestInstalled || u.Action != EngineUpdateActionDownload {
			t.Fatalf("expected CPU old NOT suppressed by CUDA latest, got %+v", u)
		}
		if got := countUpdatableEngineTargets(eval); got != 1 {
			t.Fatalf("expected UpdatableCount=1, got %d", got)
		}

		sameVariant := evaluateEngineUpdates(engineUpdateEvalInput{
			platform: "linux/amd64",
			engines: []registryEntry{
				{engine: EngineAsset{Name: "llama-cpp-cpu-new", Family: "llama-cpp", Managed: true}, family: "llama-cpp", displayName: "llama-cpp cpu", path: "/engines/llama-cpu-new/llama-server"},
				{engine: EngineAsset{Name: "llama-cpp-cpu-old", Family: "llama-cpp", Managed: true}, family: "llama-cpp", displayName: "llama-cpp cpu", path: "/engines/llama-cpu-old/llama-server"},
			},
			versionByName: map[string]string{"llama-cpp-cpu-new": upRel.Version, "llama-cpp-cpu-old": "b8500"},
			remote:        remLinux,
		})
		if u := sameVariant["llama-cpp-cpu-old"]; !u.HasUpdate || !u.LatestInstalled || u.Action != EngineUpdateActionNone {
			t.Fatalf("expected same-variant CPU old suppressed, got %+v", u)
		}
		if got := countUpdatableEngineTargets(sameVariant); got != 0 {
			t.Fatalf("expected UpdatableCount=0 for same variant, got %d", got)
		}
	})

	t.Run("prismml_latest_does_not_suppress_ggml_org_old_and_suppressed_count_zero", func(t *testing.T) {
		eval := evaluateEngineUpdates(engineUpdateEvalInput{
			platform: "darwin/arm64",
			engines: []registryEntry{
				{engine: EngineAsset{Name: "llama-cpp-prism-new", Family: "llama-cpp", Distribution: "PrismML", Managed: true}, family: "llama-cpp", path: "/engines/llama-cpp-prism-new/llama-server"},
				{engine: EngineAsset{Name: "llama-cpp-up-old", Family: "llama-cpp", Managed: true}, family: "llama-cpp", path: "/engines/llama-cpp-up-old/llama-server"},
			},
			versionByName: map[string]string{"llama-cpp-prism-new": prismRel.Version, "llama-cpp-up-old": "b8500"},
			remote:        remMac,
		})
		if eval["llama-cpp-prism-new"].HasUpdate {
			t.Fatalf("expected PrismML latest up to date, got %+v", eval["llama-cpp-prism-new"])
		}
		if u := eval["llama-cpp-up-old"]; !u.HasUpdate || u.LatestInstalled || u.Action != EngineUpdateActionDownload {
			t.Fatalf("expected ggml-org old NOT suppressed by PrismML latest, got %+v", u)
		}
		if got := countUpdatableEngineTargets(eval); got != 1 {
			t.Fatalf("expected UpdatableCount=1, got %d", got)
		}

		suppressed := map[string]EngineUpdateInfo{
			"omlx-old": {Engine: "omlx-old", Family: "omlx", InstalledVersion: "0.8.7", LatestVersion: "0.8.9", HasUpdate: true, LatestInstalled: true, Action: EngineUpdateActionVenv},
		}
		if got := countUpdatableEngineTargets(suppressed); got != 0 {
			t.Fatalf("expected suppressed LatestInstalled entry not to count as updatable, got %d", got)
		}
	})
}
