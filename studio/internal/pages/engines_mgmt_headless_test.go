package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func meTempDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	realDir, err := filepath.EvalSymlinks(d)
	return cmp.Or(pick(err == nil, realDir, ""), d)
}

func writeFixtureJSON(t *testing.T, path string, doc any) {
	t.Helper()
	raw, _ := json.Marshal(doc)
	writeTestFile(t, path, raw)
}

func setupManagedMLXVenvFixture(t *testing.T, root, ver string) string {
	t.Helper()
	venvDir := filepath.Join(root, "venv")
	pyPath := filepath.Join(venvDir, "bin", "python")
	writeTestFile(t, pyPath, []byte("#!/bin/sh\n"))
	_ = os.Chmod(pyPath, 0o755)
	siteDir := filepath.Join(venvDir, "lib", "python3.12", "site-packages")
	writeTestFile(t, filepath.Join(siteDir, "mlx_lm-"+ver+".dist-info", "METADATA"), []byte("Name: mlx-lm\nVersion: "+ver+"\n"))
	instPath := filepath.Join(root, "installation.json")
	writeFixtureJSON(t, instPath, map[string]any{
		"schema_version": 3, "definition": "local-engine-installation.v1", "family": "mlx-lm", "version": ver,
		"executable": pyPath, "working_directory": root, "runtime_roots": []string{venvDir}, "environment": map[string]string{},
	})
	writeFixtureJSON(t, filepath.Join(root, ".inferyard-managed-engine.json"), map[string]any{
		"definition": "inferyard-managed-engine.v1", "family": "mlx-lm", "version": ver, "install_mode": "managed_venv", "installed_at": "2026-12-03T04:00:00Z",
	})
	return instPath
}

func setupLinkedExternalEngineFixture(t *testing.T, root, family, exeName string) string {
	t.Helper()
	exe := filepath.Join(root, exeName)
	writeTestFile(t, exe, []byte("#!/bin/sh\n"))
	_ = os.Chmod(exe, 0o755)
	instPath := filepath.Join(root, family+"-linked.json")
	writeFixtureJSON(t, instPath, map[string]any{
		"schema_version": 3, "definition": "local-engine-installation.v1", "family": family,
		"executable": exe, "working_directory": root, "runtime_roots": []string{root}, "environment": map[string]string{},
	})
	return instPath
}

func stubEligibleCheckEngine(t *testing.T) {
	t.Helper()
	t.Cleanup(core.SetTestCheckEngine(func(_ context.Context, _ engines.CheckOptions) (*engines.CheckExecution, error) {
		return &engines.CheckExecution{
			ExitCode: 0, Status: "checked", Completeness: "complete", Limitations: []string{},
			Details: map[string]any{
				"definition": "local-engine-check.v2", "eligible": true, "reason": nil, "family": "vllm",
				"declaration_sha256":  "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
				"verification_scope":  "installation_runtime_closure_only",
				"model_requests_sent": 0, "ready_to_run": false,
			},
		}, nil
	}))
}

func bindWorkRefreshFromService(s *viewState, svc *core.Service) {
	s.workRefreshHook = func(_ refreshMask) {
		s.updateView(func() {
			s.settings, s.registry = svc.Settings(), svc.Registry()
			s.checks = eligibleChecks(s.registry.Engines...)
		})
	}
}

func TestEnginesMgmtHeadless(t *testing.T) {
	t.Run("multi_version_groups_overflow_set_default_drawer_and_unlink_undo", func(t *testing.T) {
		stubEligibleCheckEngine(t)
		dir, extDir := meTempDir(t), meTempDir(t)
		oldInst := setupManagedMLXVenvFixture(t, filepath.Join(dir, "engines", "mlx-lm-0.31.1"), "0.31.1")
		setupManagedMLXVenvFixture(t, filepath.Join(dir, "engines", "mlx-lm-0.32.2"), "0.32.2")
		linkedInst := setupLinkedExternalEngineFixture(t, filepath.Join(extDir, "vllm"), "vllm", "python")

		svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir, EngineInstallations: []string{linkedInst}})
		reg := svc.Registry()
		var oldEng, linkedEng core.EngineAsset
		for _, e := range reg.Engines {
			if e.Path == oldInst {
				oldEng = e
			} else if e.Path == linkedInst {
				linkedEng = e
			}
		}
		if oldEng.Name == "" || linkedEng.Name == "" || linkedEng.Managed {
			t.Fatalf("expected mlx-lm 0.31.1 and un-managed linked vllm, got %+v", reg.Engines)
		}

		s := newRegistryState("engines", reg.Engines, reg.Models)
		s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
		s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
		s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
		// Seed update on oldEng so Set Default appears inside engineOverflowMenuItems.
		s.engineUpdates = map[string]core.EngineUpdateInfo{
			oldEng.Name: {Engine: oldEng.Name, Family: "mlx-lm", InstalledVersion: "0.31.1", LatestVersion: "0.33.0", HasUpdate: true},
		}
		updates := makeUpdatesChan(s)
		bindWorkRefreshFromService(s, svc)
		tt := renderThemed(s.view, 1280, 2200)
		defer tt.Close()

		// 1. Overflow menu -> Install Other Version opens engine drawer (both group header & single-row engineOverflowMenuItems).
		meOpenOverflow(t, tt, l10n.TR("common.more")+" · "+linkedEng.Name, l10n.TR("models.engine.action.install_other_version"))
		if !s.ensureDownloadsUI().engineDrawerOpen || s.ensureDownloadsUI().engineDrawerFamilyID != "vllm" {
			t.Fatalf("expected vllm drawer open, got open=%v fam=%q", s.ensureDownloadsUI().engineDrawerOpen, s.ensureDownloadsUI().engineDrawerFamilyID)
		}
		s.ensureDownloadsUI().engineDrawerOpen = false
		meNotifySettle(s, tt)

		// 2. Expand multi-version group, open old version overflow -> Set Default.
		expandLbl := l10n.TRf("models.engine.expand_versions_label", "name", "mlx-lm", "count", "2")
		collapseLbl := l10n.TRf("models.engine.collapse_versions_label", "name", "mlx-lm", "count", "2")
		meClickSettle(t, tt, expandLbl)
		requireRole(t, tt, ui.RoleButton, collapseLbl)
		requireTexts(t, tt, "0.31.1", "0.32.2")

		meOpenOverflow(t, tt, l10n.TR("common.more")+" · "+oldEng.Name, l10n.TR("models.engine.action.set_default"))
		drainNodeUpdates(t, updates, "set default engine", func() bool {
			return !s.busy && slices.ContainsFunc(s.registry.Engines, func(e core.EngineAsset) bool { return e.Name == oldEng.Name && e.IsDefault })
		})
		if !slices.ContainsFunc(svc.Registry().Engines, func(e core.EngineAsset) bool { return e.Name == oldEng.Name && e.IsDefault }) {
			t.Fatalf("expected %s persisted as default: %+v", oldEng.Name, svc.Registry().Engines)
		}

		// 3. Collapse group, then Unlink external local engine -> Undo toast -> Undo restores.
		meClickSettle(t, tt, collapseLbl)
		requireRole(t, tt, ui.RoleButton, expandLbl)

		meOpenOverflow(t, tt, l10n.TR("common.more")+" · "+linkedEng.Name, l10n.TRf("models.action.unlink_engine_label", "name", linkedEng.Name))
		drainNodeUpdates(t, updates, "unlink local engine", func() bool { return !s.busy && !slices.Contains(s.settings.Settings.EngineInstallations, linkedInst) })
		tt.Frame()
		settleMotion(tt)
		requireTexts(t, tt, l10n.TR("engine.local.toast.removed"), l10n.TR("engine.local.toast.undo"))
		if slices.Contains(svc.Settings().Settings.EngineInstallations, linkedInst) {
			t.Fatalf("expected %s removed from EngineInstallations", linkedInst)
		}
		click(t, tt, l10n.TR("engine.local.toast.undo"))
		drainNodeUpdates(t, updates, "undo unlink restores engine", func() bool { return !s.busy && slices.Contains(s.settings.Settings.EngineInstallations, linkedInst) })
		if !slices.Contains(svc.Settings().Settings.EngineInstallations, linkedInst) {
			t.Fatalf("expected Undo to restore %s in EngineInstallations", linkedInst)
		}
	})

	t.Run("cleanup_old_versions_and_delete_engine_local_and_remote", func(t *testing.T) {
		dir := meTempDir(t)
		oldDir, newDir := filepath.Join(dir, "engines", "mlx-lm-0.31.1"), filepath.Join(dir, "engines", "mlx-lm-0.32.2")
		setupManagedMLXVenvFixture(t, oldDir, "0.31.1")
		newInst := setupManagedMLXVenvFixture(t, newDir, "0.32.2")

		svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir})
		if _, apiErr := svc.SetDefaultEngine("mlx-lm · 0.32.2"); apiErr != nil {
			t.Fatalf("SetDefaultEngine failed: %+v", apiErr)
		}
		reg := svc.Registry()
		var newEng core.EngineAsset
		for _, e := range reg.Engines {
			if e.Path == newInst {
				newEng = e
			}
		}
		if len(reg.Engines) != 2 || newEng.Name == "" {
			t.Fatalf("expected 2 managed mlx-lm engines, got %+v", reg.Engines)
		}

		s := newRegistryState("engines", reg.Engines, reg.Models)
		s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
		s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
		updates := makeUpdatesChan(s)
		bindWorkRefreshFromService(s, svc)
		tt := renderThemed(s.view, 1280, 2200)
		defer tt.Close()

		// 1. Cleanup Old Versions dialog: cancel preserves old dir, confirm deletes it.
		meClickSettle(t, tt, l10n.TRf("models.engine.expand_versions_label", "name", "mlx-lm", "count", "2"))
		cleanupBtn := l10n.TRf("models.engine.action.cleanup_old_label", "name", "mlx-lm", "count", "1")
		openCleanup := func() {
			t.Helper()
			click(t, tt, cleanupBtn)
			drainNodeUpdates(t, updates, "cleanup inspect", func() bool { tt.Frame(); return tt.HasText(l10n.TR("models.engine.cleanup.confirm_button")) })
			settleMotion(tt)
		}
		openCleanup()
		requireTexts(t, tt, "mlx-lm · 0.31.1")
		meClick(t, tt, l10n.TR("common.cancel"))
		if _, err := os.Stat(oldDir); err != nil {
			t.Fatalf("cancel must preserve old version dir: %v", err)
		}
		openCleanup()
		click(t, tt, l10n.TR("models.engine.cleanup.confirm_button"))
		drainNodeUpdates(t, updates, "cleanup old versions done", func() bool { return !s.busy && len(s.registry.Engines) == 1 })
		if _, err := os.Stat(oldDir); !os.IsNotExist(err) {
			t.Fatalf("expected old managed venv deleted, stat=%v", err)
		} else if _, err := os.Stat(newDir); err != nil {
			t.Fatalf("expected newest managed venv kept, stat=%v", err)
		}

		// 2. Local delete engine confirm dialog (managed_venv_engine scope): cancel then confirm.
		tt.Frame()
		settleMotion(tt)
		delInfo, apiErr := svc.InspectDeleteAsset("engine", newEng.Name)
		if apiErr != nil || delInfo.Scope != "managed_venv_engine" {
			t.Fatalf("expected managed_venv_engine scope, got %+v err=%+v", delInfo, apiErr)
		}
		openLocalDel := func() {
			t.Helper()
			meOpenOverflow(t, tt, l10n.TR("common.more")+" · "+newEng.Name, l10n.TRf("models.action.delete_label", "name", newEng.Name))
			drainNodeUpdates(t, updates, "local engine delete inspect", func() bool { tt.Frame(); return tt.HasText(l10n.TR("models.delete.confirm_button")) })
			settleMotion(tt)
		}
		openLocalDel()
		requireTexts(t, tt, assetDeleteConfirmMessage(pendingAssetDelete{name: newEng.Name, path: delInfo.TargetPath, scope: delInfo.Scope, reclaimableBytes: delInfo.ReclaimableBytes}))
		meClick(t, tt, l10n.TR("common.cancel"))
		if _, err := os.Stat(newDir); err != nil {
			t.Fatalf("cancel must keep local engine dir: %v", err)
		}
		openLocalDel()
		meClick(t, tt, l10n.TR("models.delete.confirm_button"))
		if _, err := os.Stat(newDir); !os.IsNotExist(err) || len(s.registry.Engines) != 0 {
			t.Fatalf("expected local engine deleted: stat=%v engines=%+v", err, s.registry.Engines)
		}

		// 3. Remote delete engine confirm dialog: cancel then confirm.
		rs := seedHeadlessNodesState("engines", false)
		rsUpdates := makeUpdatesChan(rs)
		var delNode, delTarget, delKind string
		rs.nodes.deleteAssetFn = func(_ context.Context, nodeID, target, kind string) *core.ApiError {
			delNode, delTarget, delKind = nodeID, target, kind
			return nil
		}
		rtt := renderThemed(rs.view, 1280, 1800)
		defer rtt.Close()

		const remoteEngName, remoteEngPath = "llama-cpp · b8500-cuda", `D:\InferYard\workspace\engines\llama-cpp-b8500\llama-server.exe`
		meOpenOverflow(t, rtt, l10n.TR("common.more")+" · "+remoteEngName, l10n.TR("nodes.lib.delete_remote_asset"))
		requireTexts(t, rtt, l10n.TR("models.delete.dialog_title"), remoteEngPath)
		meClick(t, rtt, l10n.TR("common.cancel"))
		if delNode != "" {
			t.Fatalf("remote delete cancel must not invoke deleteAssetFn: %q %q %q", delNode, delTarget, delKind)
		}
		meOpenOverflow(t, rtt, l10n.TR("common.more")+" · "+remoteEngName, l10n.TR("nodes.lib.delete_remote_asset"))
		click(t, rtt, l10n.TR("models.delete.confirm_button"))
		drainNodeUpdates(t, rsUpdates, "remote engine delete confirmed", func() bool { return !rs.busy && delNode != "" })
		if delNode != testWinNodeID || delTarget != remoteEngPath || delKind != "engine" {
			t.Fatalf("unexpected remote delete call: node=%q target=%q kind=%q", delNode, delTarget, delKind)
		}
	})
}

func TestEnginesLocalWizardHeadless(t *testing.T) {
	stubEligibleCheckEngine(t)
	dir := meTempDir(t)
	detectedWD, detectedDataDir := filepath.Join(dir, "polystrata-src"), filepath.Join(dir, "polystrata-data")
	detectedExe := filepath.Join(detectedWD, "serve", "server.py")
	writeTestFile(t, detectedExe, []byte("print('ps')\n"))
	manualManifest := setupLinkedExternalEngineFixture(t, filepath.Join(dir, "manual-vllm"), "vllm", "python")

	t.Cleanup(core.SetTestDetectLocalEngines(func(_ context.Context, _ engines.DetectOptions) (*engines.DetectExecution, error) {
		return &engines.DetectExecution{
			ExitCode: 0, Status: "detected", Completeness: "complete",
			Result: &engines.EngineDetectResult{Candidates: []engines.DetectedEngine{{
				Family: "polystrata", Executable: detectedExe, WorkingDirectory: detectedWD,
				RuntimeRoots: []string{detectedWD}, DataDir: ptr(detectedDataDir), Label: "PolyStrata (detected)",
			}}},
		}, nil
	}))
	var mu sync.Mutex
	var gotInitOpts engines.InitInstallationOptions
	t.Cleanup(core.SetTestInitEngineInstallation(func(_ context.Context, opts engines.InitInstallationOptions) (*engines.InitInstallationExecution, error) {
		mu.Lock()
		gotInitOpts = opts
		mu.Unlock()
		writeFixtureJSON(t, opts.OutPath, map[string]any{
			"schema_version": 3, "definition": "local-engine-installation.v1", "family": opts.Family,
			"executable": opts.Executable, "working_directory": opts.WorkingDirectory,
			"data_dir": opts.DataDir, "runtime_roots": opts.RuntimeRoots, "environment": map[string]string{},
		})
		return &engines.InitInstallationExecution{
			ExitCode: 0, Status: "prepared", Completeness: "complete",
			Result: &engines.InitInstallationResult{Definition: "local-engine-init.v1", Out: opts.OutPath, Family: opts.Family, Verified: true},
		}, nil
	}))

	svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir})
	s := readyState("engines")
	s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
	s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
	updates := makeUpdatesChan(s)
	bindWorkRefreshFromService(s, svc)
	tt := renderThemed(s.view, 1280, 2400)
	defer tt.Close()

	// 1. Open Register Local Engine wizard & switch family to PolyStrata (shows dataDir field).
	meClickSettle(t, tt, l10n.TR("common.action.register_local_engine"))
	mePickSelect(t, tt, l10n.TR("engine.wizard.family_label"), "PolyStrata")
	execLabel, submitLabel := l10n.TR("engine.wizard.exec.polystrata_label"), l10n.TR("engine.wizard.submit_accessible")
	requireTexts(t, tt, execLabel, l10n.TR("engine.wizard.polystrata_data_dir"))

	// 2. Relative path validation error disables submit; Detect + apply enables & submits.
	meSetField(t, tt, execLabel, "relative/polystrata")
	meNotifySettle(s, tt)
	requireTexts(t, tt, l10n.TR("common.validation.abs_path"))
	if !requireRole(t, tt, ui.RoleButton, submitLabel).Disabled {
		t.Fatal("expected wizard submit disabled for relative path")
	}
	click(t, tt, l10n.TR("engine.wizard.detect_button"))
	drainNodeUpdates(t, updates, "detect candidates", func() bool { tt.Frame(); return tt.HasText("PolyStrata (detected)") })
	settleMotion(tt)
	meClick(t, tt, "PolyStrata (detected)")
	if requireRole(t, tt, ui.RoleButton, submitLabel).Disabled {
		t.Fatal("expected wizard submit enabled after candidate selection")
	}
	click(t, tt, submitLabel)
	drainNodeUpdates(t, updates, "wizard submit", func() bool { return !s.busy && len(s.settings.Settings.EngineInstallations) == 1 })
	mu.Lock()
	initCopy := gotInitOpts
	mu.Unlock()
	if initCopy.Family != "polystrata" || initCopy.Executable != detectedExe || initCopy.DataDir != detectedDataDir {
		t.Fatalf("unexpected wizard InitInstallation options: %+v", initCopy)
	}

	// 3. Expand JSON manifest import fold: invalid path disabled, valid manifest path registers.
	meClickSettle(t, tt, l10n.TR("engine.local.import_fold"))
	jsonLabel, importBtn := l10n.TR("engine.local.json_path_label"), l10n.TR("engine.local.import_register")
	meSetField(t, tt, jsonLabel, "not-abs.json")
	meNotifySettle(s, tt)
	requireTexts(t, tt, l10n.TR("common.validation.abs_path"))
	if !requireRole(t, tt, ui.RoleButton, importBtn).Disabled {
		t.Fatal("expected JSON import disabled for relative path")
	}
	meSetField(t, tt, jsonLabel, manualManifest)
	meNotifySettle(s, tt)
	if requireRole(t, tt, ui.RoleButton, importBtn).Disabled {
		t.Fatal("expected JSON import enabled for absolute manifest")
	}
	click(t, tt, importBtn)
	drainNodeUpdates(t, updates, "json manifest import", func() bool {
		return !s.busy && slices.Contains(s.settings.Settings.EngineInstallations, manualManifest)
	})
	if !slices.Contains(svc.Settings().Settings.EngineInstallations, manualManifest) {
		t.Fatalf("expected %q persisted in EngineInstallations", manualManifest)
	}
}

func TestEnginesDrawerHeadless(t *testing.T) {
	t.Run("install_drawer_stable_selectors_mismatch_and_copy", func(t *testing.T) {
		s := readyState("engines")
		s.device.Snapshot = json.RawMessage(testAppleSiliconSnapshot)
		st := s.ensureDownloadsUI()
		st.hostPlatform = "darwin/arm64"

		llamaFam, ok := core.DefaultEngineCatalog().FamilyByID("llama-cpp")
		if !ok {
			t.Fatal("missing llama-cpp family in DefaultEngineCatalog")
		}
		var prismRel core.EngineRelease
		var cudaBuild core.EnginePlatformBuild
		for _, r := range llamaFam.Releases {
			if r.ID == "llama-cpp-prism-b12232" {
				prismRel = r
			}
		}
		for _, b := range prismRel.Builds {
			if b.ID == "engine-linux-cuda-x64" {
				cudaBuild = b
			}
		}
		if prismRel.ID == "" || cudaBuild.ID == "" || len(cudaBuild.Artifacts) == 0 || cudaBuild.Artifacts[0].SHA256 == "" {
			t.Fatalf("missing prism b12232 linux cuda build with SHA256: rel=%+v build=%+v", prismRel, cudaBuild)
		}

		tt := renderThemed(s.view, 1280, 2200)
		defer tt.Close()

		// Open llama-cpp install drawer & toggle Stable only switch on/off.
		meClickSettle(t, tt, l10n.TRf("downloads.engines.versions_urls_label", "id", "llama-cpp"))
		if !st.engineDrawerOpen || st.engineDrawerFamilyID != "llama-cpp" {
			t.Fatalf("expected llama-cpp drawer open, got open=%v fam=%q", st.engineDrawerOpen, st.engineDrawerFamilyID)
		}
		meClickRole(t, tt, ui.RoleSwitch, l10n.TR("downloads.engine_drawer.stable_only"))
		settleMotion(tt)
		if !st.drawerStableOnly || st.selectedRelease["llama-cpp"] == "llama-cpp-upstream-b12973" {
			t.Fatalf("expected Stable only enabled and snapshot deselected: stable=%v rel=%q", st.drawerStableOnly, st.selectedRelease["llama-cpp"])
		}
		meClickRole(t, tt, ui.RoleSwitch, l10n.TR("downloads.engine_drawer.stable_only"))
		settleMotion(tt)
		if st.drawerStableOnly {
			t.Fatal("expected Stable only toggled off")
		}

		// Switch Version -> PrismML b12232, Platform -> Linux x64 (mismatch warning), Backend -> CUDA 12.8.
		mePickSelect(t, tt, l10n.TR("downloads.engine_drawer.select_version"), engineReleaseOptionLabel(prismRel))
		mePickSelect(t, tt, l10n.TR("downloads.engine_drawer.select_platform"), core.PlatformLabel("linux/amd64"))
		requireTexts(t, tt, l10n.TRf("downloads.engine_drawer.platform_mismatch", "platform", core.PlatformLabel("darwin/arm64")))
		mePickSelect(t, tt, l10n.TR("downloads.engine_drawer.select_variant"), "GPU · CUDA 12.8")
		if st.selectedRelease["llama-cpp"] != prismRel.ID || st.selectedPlatform["llama-cpp"] != "linux/amd64" || st.selectedBuild["llama-cpp"] != cudaBuild.ID {
			t.Fatalf("unexpected drawer selection: rel=%q plat=%q build=%q", st.selectedRelease["llama-cpp"], st.selectedPlatform["llama-cpp"], st.selectedBuild["llama-cpp"])
		}

		// Copy URL & Copy SHA-256 checksum on primary artifact.
		art := cudaBuild.Artifacts[0]
		meClick(t, tt, l10n.TRf("downloads.engine_drawer.copy_url_label", "buildId", cudaBuild.ID, "index", "0"))
		if tt.Clipboard() != art.URL {
			t.Fatalf("expected artifact URL %q copied, got %q", art.URL, tt.Clipboard())
		}
		meOpenOverflow(t, tt, l10n.TR("common.more")+" · "+cmp.Or(art.Label, art.Filename), l10n.TR("downloads.action.copy_sha256"))
		if tt.Clipboard() != strings.TrimSpace(art.SHA256) {
			t.Fatalf("expected SHA256 %q copied, got %q", art.SHA256, tt.Clipboard())
		}
	})

	t.Run("custom_engine_https_url_fold", func(t *testing.T) {
		const testSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		var mu sync.Mutex
		var preparedSources []string
		t.Cleanup(core.SetTestPrepareEngine(func(_ context.Context, opts provisioning.EnginePrepareOptions) (map[string]any, error) {
			mu.Lock()
			preparedSources = append(preparedSources, opts.Source)
			mu.Unlock()
			exe := filepath.Join(opts.OutDir, "llama-server")
			writeTestFile(t, exe, []byte("#!/bin/sh\n"))
			return map[string]any{"engine": exe, "bytes": int64(8), "sha256": testSHA}, nil
		}))
		svc, _ := newTestService(t, core.UserSettings{})
		s := readyState("engines")
		s.ctx, s.service, s.settings = t.Context(), svc, svc.Settings()
		s.ensureDownloadsUI().hostPlatform = "darwin/arm64"
		updates := makeUpdatesChan(s)
		tt := renderThemed(s.view, 1280, 2200)
		defer tt.Close()

		meClickSettle(t, tt, l10n.TR("downloads.engines.custom_url_fold"))
		urlLabel, dlBtn := l10n.TR("downloads.engines.custom_url_label"), l10n.TR("downloads.engines.download_verify")

		meSetField(t, tt, urlLabel, "http://insecure.example.com/llama.tar.gz")
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		requireTexts(t, tt, l10n.TR("downloads.validation.https_url"))
		if !requireRole(t, tt, ui.RoleButton, dlBtn).Disabled {
			t.Fatal("expected Download & Verify disabled for HTTP URL")
		}

		const validURL = "https://example.com/releases/llama-b12973-bin-macos-arm64.tar.gz"
		meSetField(t, tt, urlLabel, validURL)
		meNotifySettle(s, tt)
		requireNoTexts(t, tt, l10n.TR("downloads.validation.https_url"))
		if requireRole(t, tt, ui.RoleButton, dlBtn).Disabled {
			t.Fatal("expected Download & Verify enabled for valid HTTPS URL")
		}
		click(t, tt, dlBtn)
		drainWindowBusy(t, s, updates)
		waitCoreDownloadDone(t, svc, "engine")
		mu.Lock()
		got := slices.Clone(preparedSources)
		mu.Unlock()
		if !slices.Contains(got, validURL) {
			t.Fatalf("expected prepareEngine called with %q, got %v", validURL, got)
		}
	})
}
