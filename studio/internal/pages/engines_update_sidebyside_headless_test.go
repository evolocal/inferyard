package pages

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func sideBySideSetupOMLXVenv(t *testing.T, root, dirName, ver string, managed bool) string {
	t.Helper()
	engRoot := filepath.Join(root, dirName)
	venv := filepath.Join(engRoot, "venv")
	py := filepath.Join(venv, "bin", "python")
	if runtime.GOOS == "windows" {
		py = filepath.Join(venv, "Scripts", "python.exe")
	}
	writeTestFile(t, py, []byte("#!/bin/sh\n"))
	_ = os.Chmod(py, 0o755)
	site := filepath.Join(venv, "lib", "python3.12", "site-packages")
	writeTestFile(t, filepath.Join(site, "omlx-"+ver+".dist-info", "METADATA"), []byte("Name: omlx\nVersion: "+ver+"\n"))
	inst := filepath.Join(engRoot, "installation.json")
	t2WriteJSON(t, inst, map[string]any{
		"schema_version":    3,
		"definition":        "local-engine-installation.v1",
		"family":            "omlx",
		"version":           ver,
		"executable":        py,
		"working_directory": engRoot,
		"runtime_roots":     []string{venv},
		"environment":       map[string]string{},
	})
	if managed {
		t2WriteJSON(t, filepath.Join(engRoot, ".inferyard-managed-engine.json"), map[string]any{
			"definition":   "inferyard-managed-engine.v1",
			"family":       "omlx",
			"version":      ver,
			"install_mode": "managed_venv",
			"installed_at": "2026-12-03T04:00:00Z",
		})
	}
	return inst
}

func sideBySideNewBoundService(t *testing.T, withReadOnly bool, setup func(engDir, roEngDir string) []string) *core.Service {
	t.Helper()
	base := t2RealTempDir(t)
	ws := filepath.Join(base, "workspace")
	results := filepath.Join(ws, "results")
	models := filepath.Join(ws, "models")
	engDir := filepath.Join(ws, "engines")
	settingsPath := filepath.Join(base, "settings.json")
	for _, dir := range []string{ws, results, models, engDir} {
		t2Assert(t, os.MkdirAll(dir, 0o755) == nil, "mkdir %s", dir)
	}
	writeTestFile(t, filepath.Join(ws, "preparation.json"), []byte(`{"kind":"community_init.v1","schema_version":1}`))
	paths := &core.BoundPaths{
		Workspace: ws,
		Results:   results,
		Models:    models,
		Engines:   engDir,
		Settings:  settingsPath,
	}
	roEngDir := ""
	if withReadOnly {
		roEngDir = filepath.Join(base, "ro-engines")
		t2Assert(t, os.MkdirAll(roEngDir, 0o755) == nil, "mkdir %s", roEngDir)
		paths.ReadOnlyEngines = []string{roEngDir}
	}
	extraInstalls := setup(engDir, roEngDir)
	doc := map[string]any{"workspace_root": ws}
	if len(extraInstalls) > 0 {
		doc["engine_installations"] = extraInstalls
	}
	t2WriteJSON(t, settingsPath, doc)
	ctx, cancel := context.WithCancel(context.Background())
	svc, err := core.New(ctx, core.Options{
		Paths:         paths,
		HostStatePath: filepath.Join(base, "host.json"),
		Update:        core.UpdateOptions{DisableAutoDownload: true},
		EngineUpdate: core.EngineUpdateOptions{
			Platform:               "darwin/arm64",
			VerifiedFeedURL:        "off",
			DisableBackgroundCheck: true,
		},
	})
	t2Assert(t, err == nil, "core.New: %v", err)
	t.Cleanup(func() {
		cancel()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer shutCancel()
		_ = svc.Shutdown(shutCtx)
	})
	return svc
}

func sideBySideEngineByPath(t *testing.T, reg core.Registry, instPath string) core.EngineAsset {
	t.Helper()
	want, err := filepath.EvalSymlinks(instPath)
	if err != nil {
		want = filepath.Clean(instPath)
	}
	idx := slices.IndexFunc(reg.Engines, func(e core.EngineAsset) bool {
		got, gerr := filepath.EvalSymlinks(e.Path)
		if gerr != nil {
			got = filepath.Clean(e.Path)
		}
		return got == want
	})
	t2Assert(t, idx >= 0, "missing engine for %q in %+v", instPath, reg.Engines)
	return reg.Engines[idx]
}

func sideBySideEnginesView(t *testing.T, svc *core.Service) (*viewState, core.Registry, core.EngineUpdatesStatus) {
	t.Helper()
	reg := svc.Registry()
	status := svc.EngineUpdateStatus()
	s := newRegistryState("engines", reg.Engines, reg.Models)
	s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
	s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	s.applyEngineUpdatesStatus(status, false)
	return s, reg, status
}

func TestEnginesSideBySideOMLXUpdateUIHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	fam, ok := core.DefaultEngineCatalog().FamilyByID("omlx")
	t2Assert(t, ok && len(fam.Releases) > 0, "missing omlx catalog release")
	latestVer := fam.Releases[0].Version
	const oldVer = "0.8.7"
	badgeText := trf("models.engine.update_available", "version", latestVer)

	t.Run("read_only_old_and_writable_latest_hides_badge_and_action", func(t *testing.T) {
		var oldInst, newInst string
		svc := sideBySideNewBoundService(t, true, func(engDir, roEngDir string) []string {
			oldInst = sideBySideSetupOMLXVenv(t, roEngDir, "omlx-"+oldVer, oldVer, true)
			newInst = sideBySideSetupOMLXVenv(t, engDir, "omlx-"+latestVer, latestVer, true)
			return nil
		})
		s, reg, status := sideBySideEnginesView(t, svc)
		oldEng := sideBySideEngineByPath(t, reg, oldInst)
		newEng := sideBySideEngineByPath(t, reg, newInst)
		t2Assert(t, status.UpdatableCount == 0, "expected UpdatableCount=0, got %d (updates=%+v)", status.UpdatableCount, status.Updates)

		tt := renderThemed(s.view, 1280, 2000)
		defer tt.Close()
		settleFrames(tt)
		requireNoTexts(t, tt, badgeText, trf("models.engine.summary.updates_available", "count", 1))

		overlayClickSettle(t, tt, trf("models.engine.expand_versions_label", "name", "oMLX", "count", "2"))
		requireTexts(t, tt, oldVer, latestVer)
		requireNoTexts(t, tt, badgeText)
		requireNoRole(t, tt, ui.RoleButton, trf("models.engine.action.update_label", "name", oldEng.Name))
		requireNoRole(t, tt, ui.RoleButton, trf("models.engine.action.update_label", "name", newEng.Name))
		t2Assert(t, !s.ensureDownloadsUI().engineDrawerOpen, "engine install drawer must remain closed")
	})

	t.Run("read_only_old_alone_shows_badge_and_opens_drawer", func(t *testing.T) {
		var oldInst string
		svc := sideBySideNewBoundService(t, true, func(_, roEngDir string) []string {
			oldInst = sideBySideSetupOMLXVenv(t, roEngDir, "omlx-"+oldVer, oldVer, true)
			return nil
		})
		s, reg, status := sideBySideEnginesView(t, svc)
		oldEng := sideBySideEngineByPath(t, reg, oldInst)
		t2Assert(t, status.UpdatableCount == 1, "expected UpdatableCount=1, got %d", status.UpdatableCount)

		tt := renderThemed(s.view, 1280, 2000)
		defer tt.Close()
		settleFrames(tt)
		requireTexts(t, tt, badgeText)
		updBtn := trf("models.engine.action.update_label", "name", oldEng.Name)
		requireRole(t, tt, ui.RoleButton, updBtn)
		overlayClickSettle(t, tt, updBtn)
		t2Assert(t, s.ensureDownloadsUI().engineDrawerOpen && s.ensureDownloadsUI().engineDrawerFamilyID == "omlx", "expected omlx install drawer opened")
	})

	t.Run("writable_sidebyside_managed_hides_badge_and_action", func(t *testing.T) {
		var oldInst, newInst string
		svc := sideBySideNewBoundService(t, false, func(engDir, _ string) []string {
			oldInst = sideBySideSetupOMLXVenv(t, engDir, "omlx-"+oldVer, oldVer, true)
			newInst = sideBySideSetupOMLXVenv(t, engDir, "omlx-"+latestVer, latestVer, true)
			return nil
		})
		s, reg, status := sideBySideEnginesView(t, svc)
		oldEng := sideBySideEngineByPath(t, reg, oldInst)
		newEng := sideBySideEngineByPath(t, reg, newInst)
		t2Assert(t, status.UpdatableCount == 0, "expected UpdatableCount=0, got %d", status.UpdatableCount)

		tt := renderThemed(s.view, 1280, 2000)
		defer tt.Close()
		settleFrames(tt)
		overlayClickSettle(t, tt, trf("models.engine.expand_versions_label", "name", "oMLX", "count", "2"))
		requireTexts(t, tt, oldVer, latestVer)
		requireNoTexts(t, tt, badgeText)
		requireNoRole(t, tt, ui.RoleButton, trf("models.engine.action.update_label", "name", oldEng.Name))
		requireNoRole(t, tt, ui.RoleButton, trf("models.engine.action.update_label", "name", newEng.Name))
		t2Assert(t, !s.ensureDownloadsUI().engineDrawerOpen, "engine install drawer must remain closed")
	})

	t.Run("unmanaged_linked_writable_old_keeps_update_button", func(t *testing.T) {
		var linkedInst string
		extDir := t2RealTempDir(t)
		svc := sideBySideNewBoundService(t, false, func(engDir, _ string) []string {
			linkedInst = sideBySideSetupOMLXVenv(t, extDir, "omlx-"+oldVer+"-linked", oldVer, false)
			sideBySideSetupOMLXVenv(t, engDir, "omlx-"+latestVer, latestVer, true)
			return []string{linkedInst}
		})
		s, reg, status := sideBySideEnginesView(t, svc)
		linkedEng := sideBySideEngineByPath(t, reg, linkedInst)
		t2Assert(t, status.UpdatableCount == 1, "expected UpdatableCount=1, got %d", status.UpdatableCount)

		tt := renderThemed(s.view, 1280, 2000)
		defer tt.Close()
		settleFrames(tt)
		overlayClickSettle(t, tt, trf("models.engine.expand_versions_label", "name", "oMLX", "count", "2"))
		requireTexts(t, tt, oldVer, latestVer, badgeText)
		requireRole(t, tt, ui.RoleButton, trf("models.engine.action.update_label", "name", linkedEng.Name))
	})
}
