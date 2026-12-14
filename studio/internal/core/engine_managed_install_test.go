package core

import (
	"path/filepath"
	"slices"
	"testing"
)

func createManagedPython(t *testing.T, venvDir string) {
	t.Helper()
	mustWriteFile(t, managedEnginePython(venvDir), []byte("python"), 0o755)
}

func writeManagedReceiptFixture(t *testing.T, dir, family, version, mode, sourceURL string) {
	t.Helper()
	mustWriteJSON(t, filepath.Join(dir, managedEngineReceiptName), managedEngineReceipt{
		Definition: managedEngineDefinition, Family: family, Version: version, InstallMode: mode, SourceURL: sourceURL, InstalledAt: "2026-12-03T04:00:00Z",
	}, 0o600)
}

func TestManagedVenvRegistryInspectAndDelete(t *testing.T) {
	_, workspace := isolatedHomeAndBase(t)
	s := testService(t)
	installDir := filepath.Join(workspace, "engines", "mlx-lm-0.32.2")
	createManagedPython(t, filepath.Join(installDir, "venv"))
	installationPath := writeTestInstallation(t, installDir, "mlx-lm", map[string]any{"executable": "python", "environment": map[string]string{}})
	writeManagedReceiptFixture(t, installDir, "mlx-lm", "0.32.2", managedEngineVenvInstallMode, "")

	externalPath := writeTestInstallation(t, filepath.Join(workspace, "external"), "mlx-lm", map[string]any{"executable": "python", "environment": map[string]string{}})
	discoveredDir := filepath.Join(workspace, "engines", "mlx-lm-discovered")
	discoveredPath := writeTestInstallation(t, discoveredDir, "mlx-lm", map[string]any{"executable": "python", "environment": map[string]string{}})
	writeManagedReceiptFixture(t, discoveredDir, "mlx-lm", "0.32.2", managedEngineVenvInstallMode, "")
	configureTestService(s, workspace, installationPath, externalPath)

	var managed *EngineAsset
	discovered := false
	for _, eng := range s.Registry().Engines {
		switch eng.Path {
		case discoveredPath:
			discovered = eng.Managed && eng.Deletable
		case installationPath:
			cp := eng
			managed = &cp
		case externalPath:
			if eng.Managed || eng.Deletable || eng.InstallMode != "external" {
				t.Fatalf("external engine marked managed: %+v", eng)
			}
		}
	}
	if !discovered || managed == nil || !managed.Managed || !managed.Deletable || managed.InstallMode != managedEngineVenvInstallMode || managed.Version != "0.32.2" {
		t.Fatalf("unexpected managed/discovered registry: discovered=%v managed=%+v", discovered, managed)
	}
	info, apiErr := s.InspectDeleteAsset("engine", managed.Name)
	if apiErr != nil || info.Scope != "managed_venv_engine" || info.TargetPath != installDir || info.ReclaimableBytes == nil {
		t.Fatalf("inspect = %+v, %+v", info, apiErr)
	}
	mustAPI(t, s.DeleteManagedAssetVerified("engine", managed.Name, info.TargetPath, info.Fingerprint))
	mustNotExist(t, installDir)
	if rem := s.userSettings().EngineInstallations; slices.Contains(rem, installationPath) || !slices.Contains(rem, externalPath) {
		t.Fatalf("unexpected registrations after delete: %+v", rem)
	}
}

func TestManagedVenvDeleteBlockedByExternalWizardDependent(t *testing.T) {
	_, workspace := isolatedHomeAndBase(t)
	s := testService(t)
	installDir := filepath.Join(workspace, "engines", "mlx-lm-0.32.2")
	venvDir := filepath.Join(installDir, "venv")
	createManagedPython(t, venvDir)
	extra := map[string]any{"executable": filepath.ToSlash(managedEnginePython(venvDir)), "runtime_roots": []string{filepath.ToSlash(venvDir)}, "environment": map[string]string{}}
	instPath := writeTestInstallation(t, installDir, "mlx-lm", extra)
	writeManagedReceiptFixture(t, installDir, "mlx-lm", "0.32.2", managedEngineVenvInstallMode, "")
	wizardInst := filepath.Join(workspace, "engine-installations", "mlx-lm-venv.json")
	mustWriteJSON(t, wizardInst, map[string]any{
		"schema_version": 3, "definition": "local-engine-installation.v1", "family": "mlx-lm",
		"executable": extra["executable"], "working_directory": filepath.ToSlash(installDir),
		"runtime_roots": extra["runtime_roots"], "environment": map[string]string{},
	}, 0o600)
	configureTestService(s, workspace, instPath, wizardInst)

	var managed *EngineAsset
	for _, eng := range s.Registry().Engines {
		if eng.Path == instPath {
			cp := eng
			managed = &cp
			break
		}
	}
	if managed == nil || managed.Deletable {
		t.Fatalf("expected non-deletable managed venv, got %+v", managed)
	}
	if _, err := s.InspectDeleteAsset("engine", managed.Name); err == nil || err.Code != "asset_not_deletable" {
		t.Fatalf("expected asset_not_deletable, got %+v", err)
	}
}
