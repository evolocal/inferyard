package pages

import (
	"cmp"
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const t2TestSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func t2Assert(t *testing.T, cond bool, format string, args ...any) {
	t.Helper()
	if !cond {
		t.Fatalf(format, args...)
	}
}

func t2Exists(path string) bool { _, err := os.Stat(path); return err == nil }

func t2WaitCh(t *testing.T, ch <-chan struct{}, d time.Duration, desc string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(d):
		t.Fatalf("timed out waiting for %s", desc)
	}
}

func t2RealTempDir(t *testing.T) string {
	d := t.TempDir()
	r, err := filepath.EvalSymlinks(d)
	return cmp.Or(pick(err == nil, r, ""), d)
}

func t2WriteJSON(t *testing.T, path string, doc any) {
	t.Helper()
	raw, _ := json.Marshal(doc)
	writeTestFile(t, path, raw)
}

func t2SetupMLXVenv(t *testing.T, root, ver, vlmVer string, managed bool) string {
	t.Helper()
	venv, py := filepath.Join(root, "venv"), filepath.Join(root, "venv", "bin", "python")
	writeTestFile(t, py, []byte("#!/bin/sh\n"))
	_ = os.Chmod(py, 0o755)
	site := filepath.Join(venv, "lib", "python3.12", "site-packages")
	writeTestFile(t, filepath.Join(site, "mlx_lm-"+ver+".dist-info", "METADATA"), []byte("Name: mlx-lm\nVersion: "+ver+"\n"))
	if vlmVer != "" {
		writeTestFile(t, filepath.Join(site, "mlx_vlm-"+vlmVer+".dist-info", "METADATA"), []byte("Name: mlx-vlm\nVersion: "+vlmVer+"\n"))
	}
	inst := filepath.Join(root, "installation.json")
	t2WriteJSON(t, inst, map[string]any{"schema_version": 3, "definition": "local-engine-installation.v1", "family": "mlx-lm", "version": ver, "executable": py, "working_directory": root, "runtime_roots": []string{venv}, "environment": map[string]string{}})
	if managed {
		t2WriteJSON(t, filepath.Join(root, ".inferyard-managed-engine.json"), map[string]any{"definition": "inferyard-managed-engine.v1", "family": "mlx-lm", "version": ver, "install_mode": "managed_venv", "installed_at": "2026-12-03T04:00:00Z"})
	}
	return inst
}

func t2LinkedEngine(t *testing.T, root, family, exeName string) string {
	t.Helper()
	exe, inst := filepath.Join(root, exeName), filepath.Join(root, family+"-linked.json")
	writeTestFile(t, exe, []byte("#!/bin/sh\n"))
	_ = os.Chmod(exe, 0o755)
	t2WriteJSON(t, inst, map[string]any{"schema_version": 3, "definition": "local-engine-installation.v1", "family": family, "executable": exe, "working_directory": root, "runtime_roots": []string{root}, "environment": map[string]string{}})
	return inst
}

func t2StubEligibleCheck(t *testing.T, family string) {
	t.Helper()
	t.Cleanup(core.SetTestCheckEngine(func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error) {
		return &engines.CheckExecution{ExitCode: 0, Status: "checked", Completeness: "complete", Limitations: []string{}, Details: map[string]any{"definition": "local-engine-check.v2", "eligible": true, "reason": nil, "family": family, "declaration_sha256": t2TestSHA, "verification_scope": "installation_runtime_closure_only", "model_requests_sent": 0, "ready_to_run": false}}, nil
	}))
}

func t2BindRefresh(s *viewState, svc *core.Service) chan func() {
	ch := make(chan func(), 32)
	s.updateWindow = func(fn func()) { ch <- fn }
	if svc != nil {
		s.workRefreshHook = func(refreshMask) {
			s.updateView(func() {
				s.settings, s.registry = svc.Settings(), svc.Registry()
				s.checks = eligibleChecks(s.registry.Engines...)
			})
		}
	}
	return ch
}

func t2PickSelect(t *testing.T, tt *ui.Tester, trig, opt string) {
	t.Helper()
	clickMatchedRole(t, tt, ui.RolePopUpButton, trig, true)
	settleMotion(tt)
	clickMatchedRole(t, tt, ui.RoleListItem, opt, true)
	settleFrames(tt)
}

func t2OpenOverflow(t *testing.T, tt *ui.Tester, trig, item string) {
	t.Helper()
	overlayClickSettle(t, tt, trig)
	clickMatchedRole(t, tt, ui.RoleMenuItem, item, true)
	settleFrames(tt)
}

func t2CloseFloat(t *testing.T, desc string, got, want, tol float32) {
	t.Helper()
	t2Assert(t, math.Abs(float64(got-want)) <= float64(tol), "%s: got %.2f, want %.2f (tol=%.2f)", desc, got, want, tol)
}

func TestEnginesMgmtHeadless(t *testing.T) {
	t.Run("groups_default_unlink_undo_cleanup_and_local_delete", func(t *testing.T) {
		t2StubEligibleCheck(t, "vllm")
		dir, extDir := t2RealTempDir(t), t2RealTempDir(t)
		oldDir, newDir := filepath.Join(dir, "engines", "mlx-lm-0.31.1"), filepath.Join(dir, "engines", "mlx-lm-0.32.2")
		oldInst, newInst := t2SetupMLXVenv(t, oldDir, "0.31.1", "", true), t2SetupMLXVenv(t, newDir, "0.32.2", "", true)
		linkedInst := t2LinkedEngine(t, filepath.Join(extDir, "vllm"), "vllm", "python")
		svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir, EngineInstallations: []string{linkedInst}})
		reg := svc.Registry()
		byPath := func(p string) core.EngineAsset {
			i := slices.IndexFunc(reg.Engines, func(e core.EngineAsset) bool { return e.Path == p })
			t2Assert(t, i >= 0, "missing engine %q", p)
			return reg.Engines[i]
		}
		oldEng, newEng, linkedEng := byPath(oldInst), byPath(newInst), byPath(linkedInst)
		t2Assert(t, !linkedEng.Managed, "unmanaged linked engine")

		s := newRegistryState("engines", reg.Engines, reg.Models)
		s.ctx, s.service, s.settings, s.device.Snapshot, s.ensureDownloadsUI().hostPlatform = t.Context(), svc, svc.Settings(), json.RawMessage(testAppleSiliconSnapshot), "darwin/arm64"
		s.engineUpdates = map[string]core.EngineUpdateInfo{oldEng.Name: {Engine: oldEng.Name, Family: "mlx-lm", InstalledVersion: "0.31.1", LatestVersion: "0.33.0", HasUpdate: true}}
		updates, tt := t2BindRefresh(s, svc), renderThemed(s.view, 1280, 2200)
		defer tt.Close()

		t2OpenOverflow(t, tt, tr("common.more")+" · "+linkedEng.Name, tr("models.engine.action.install_other_version"))
		t2Assert(t, s.ensureDownloadsUI().engineDrawerOpen && s.ensureDownloadsUI().engineDrawerFamilyID == "vllm", "vllm drawer")
		s.ensureDownloadsUI().engineDrawerOpen = false
		settleFrames(tt)

		expLbl, colLbl := trf("models.engine.expand_versions_label", "name", "mlx-lm", "count", "2"), trf("models.engine.collapse_versions_label", "name", "mlx-lm", "count", "2")
		overlayClickSettle(t, tt, expLbl)
		requireRole(t, tt, ui.RoleButton, colLbl)
		requireTexts(t, tt, "0.31.1", "0.32.2")
		t2OpenOverflow(t, tt, tr("common.more")+" · "+oldEng.Name, tr("models.engine.action.set_default"))
		drainNodeUpdates(t, updates, "set default", func() bool {
			return !s.busy && slices.ContainsFunc(s.registry.Engines, func(e core.EngineAsset) bool { return e.Name == oldEng.Name && e.IsDefault })
		})
		t2Assert(t, slices.ContainsFunc(svc.Registry().Engines, func(e core.EngineAsset) bool { return e.Name == oldEng.Name && e.IsDefault }), "default persisted")
		_, errDef := svc.SetDefaultEngine(newEng.Name)
		t2Assert(t, errDef == nil, "SetDefaultEngine: %+v", errDef)
		s.registry, s.checks = svc.Registry(), eligibleChecks(svc.Registry().Engines...)
		settleFrames(tt)

		overlayClickSettle(t, tt, colLbl)
		requireRole(t, tt, ui.RoleButton, expLbl)
		t2OpenOverflow(t, tt, tr("common.more")+" · "+linkedEng.Name, trf("models.action.unlink_engine_label", "name", linkedEng.Name))
		drainNodeUpdates(t, updates, "unlink", func() bool { return !s.busy && !slices.Contains(s.settings.Settings.EngineInstallations, linkedInst) })
		settleFrames(tt)
		requireTexts(t, tt, tr("engine.local.toast.removed"), tr("engine.local.toast.undo"))
		click(t, tt, tr("engine.local.toast.undo"))
		drainNodeUpdates(t, updates, "undo unlink", func() bool { return !s.busy && slices.Contains(s.settings.Settings.EngineInstallations, linkedInst) })

		overlayClickSettle(t, tt, expLbl)
		delInfo, apiErr := svc.InspectDeleteAsset("engine", newEng.Name)
		t2Assert(t, apiErr == nil && delInfo.Scope == "managed_venv_engine", "managed_venv_engine scope")
		checkDel := func(open func(), confirmBtn, wantText, targetDir, engName string, async bool) {
			openWait := func() {
				open()
				drainNodeUpdates(t, updates, "inspect", func() bool { tt.Frame(); return tt.HasText(confirmBtn) })
				settleMotion(tt)
			}
			openWait()
			requireTexts(t, tt, wantText)
			overlayClickSettle(t, tt, tr("common.cancel"))
			t2Assert(t, t2Exists(targetDir), "cancel keeps %s", targetDir)
			openWait()
			if async {
				click(t, tt, confirmBtn)
				drainNodeUpdates(t, updates, "confirm", func() bool {
					return !s.busy && !slices.ContainsFunc(s.registry.Engines, func(e core.EngineAsset) bool { return e.Name == engName })
				})
			} else {
				overlayClickSettle(t, tt, confirmBtn)
			}
			t2Assert(t, !t2Exists(targetDir), "%s deleted", targetDir)
			settleFrames(tt)
		}
		checkDel(func() { click(t, tt, trf("models.engine.action.cleanup_old_label", "name", "mlx-lm", "count", "1")) }, tr("models.engine.cleanup.confirm_button"), oldEng.Name, oldDir, oldEng.Name, true)
		checkDel(func() {
			t2OpenOverflow(t, tt, tr("common.more")+" · "+newEng.Name, trf("models.action.delete_label", "name", newEng.Name))
		}, tr("models.delete.confirm_button"), assetDeleteConfirmMessage(pendingAssetDelete{name: newEng.Name, path: delInfo.TargetPath, scope: delInfo.Scope, reclaimableBytes: delInfo.ReclaimableBytes}), newDir, newEng.Name, false)
	})

	t.Run("remote_delete_engine_confirm_and_cancel", func(t *testing.T) {
		rs := seedHeadlessNodesState("engines", false)
		rsUp := t2BindRefresh(rs, nil)
		var dNode, dTarget, dKind string
		rs.nodes.deleteAssetFn = func(_ context.Context, n, tgt, k string) *core.ApiError {
			dNode, dTarget, dKind = n, tgt, k
			return nil
		}
		rtt := renderThemed(rs.view, 1280, 1800)
		defer rtt.Close()
		const name, path = "llama-cpp · b8500-cuda", `D:\InferYard\workspace\engines\llama-cpp-b8500\llama-server.exe`
		t2OpenOverflow(t, rtt, tr("common.more")+" · "+name, tr("nodes.lib.delete_remote_asset"))
		requireTexts(t, rtt, tr("models.delete.dialog_title"), path)
		overlayClickSettle(t, rtt, tr("common.cancel"))
		t2Assert(t, dNode == "", "cancel must not delete")
		t2OpenOverflow(t, rtt, tr("common.more")+" · "+name, tr("nodes.lib.delete_remote_asset"))
		click(t, rtt, tr("models.delete.confirm_button"))
		drainNodeUpdates(t, rsUp, "remote delete", func() bool { return !rs.busy && dNode != "" })
		t2Assert(t, dNode == testWinNodeID && dTarget == path && dKind == "engine", "remote delete mismatch")
	})
}

func TestEnginesLocalWizardAndDrawerHeadless(t *testing.T) {
	t.Run("local_wizard_polystrata_detect_and_json_import", func(t *testing.T) {
		t2StubEligibleCheck(t, "vllm")
		dir := t2RealTempDir(t)
		wd, dataDir := filepath.Join(dir, "polystrata-src"), filepath.Join(dir, "polystrata-data")
		exe := filepath.Join(wd, "serve", "server.py")
		writeTestFile(t, exe, []byte("print('ps')\n"))
		manualManifest := t2LinkedEngine(t, filepath.Join(dir, "manual-vllm"), "vllm", "python")
		t.Cleanup(core.SetTestDetectLocalEngines(func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error) {
			return &engines.DetectExecution{ExitCode: 0, Status: "detected", Completeness: "complete", Result: &engines.EngineDetectResult{Candidates: []engines.DetectedEngine{{Family: "polystrata", Executable: exe, WorkingDirectory: wd, RuntimeRoots: []string{wd}, DataDir: ptr(dataDir), Label: "PolyStrata (detected)"}}}}, nil
		}))
		initCh := make(chan engines.InitInstallationOptions, 1)
		t.Cleanup(core.SetTestInitEngineInstallation(func(_ context.Context, o engines.InitInstallationOptions) (*engines.InitInstallationExecution, error) {
			initCh <- o
			t2WriteJSON(t, o.OutPath, map[string]any{"schema_version": 3, "definition": "local-engine-installation.v1", "family": o.Family, "executable": o.Executable, "working_directory": o.WorkingDirectory, "data_dir": o.DataDir, "runtime_roots": o.RuntimeRoots, "environment": map[string]string{}})
			return &engines.InitInstallationExecution{ExitCode: 0, Status: "prepared", Completeness: "complete", Result: &engines.InitInstallationResult{Definition: "local-engine-init.v1", Out: o.OutPath, Family: o.Family, Verified: true}}, nil
		}))
		svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir})
		s := readyState("engines")
		s.ctx, s.service, s.settings, s.ensureDownloadsUI().hostPlatform = t.Context(), svc, svc.Settings(), "darwin/arm64"
		updates, tt := t2BindRefresh(s, svc), renderThemed(s.view, 1280, 2400)
		defer tt.Close()

		overlayClickSettle(t, tt, tr("common.action.register_local_engine"))
		t2PickSelect(t, tt, tr("engine.wizard.family_label"), "PolyStrata")
		execLbl, submitLbl := tr("engine.wizard.exec.polystrata_label"), tr("engine.wizard.submit_accessible")
		requireTexts(t, tt, execLbl, tr("engine.wizard.polystrata_data_dir"))
		replaceTextBoxInput(t, tt, execLbl, "relative/polystrata", true)
		requireTexts(t, tt, tr("common.validation.abs_path"))
		t2Assert(t, requireRole(t, tt, ui.RoleButton, submitLbl).Disabled, "submit disabled")
		click(t, tt, tr("engine.wizard.detect_button"))
		drainNodeUpdates(t, updates, "detect", func() bool { tt.Frame(); return tt.HasText("PolyStrata (detected)") })
		overlayClickSettle(t, tt, "PolyStrata (detected)")
		click(t, tt, submitLbl)
		drainNodeUpdates(t, updates, "wizard submit", func() bool { return !s.busy && len(s.settings.Settings.EngineInstallations) == 1 })
		got := <-initCh
		t2Assert(t, got.Family == "polystrata" && got.Executable == exe && got.DataDir == dataDir, "init opts: %+v", got)

		overlayClickSettle(t, tt, tr("engine.local.import_fold"))
		jsonLbl, importBtn := tr("engine.local.json_path_label"), tr("engine.local.import_register")
		replaceTextBoxInput(t, tt, jsonLbl, "not-abs.json", true)
		requireTexts(t, tt, tr("common.validation.abs_path"))
		t2Assert(t, requireRole(t, tt, ui.RoleButton, importBtn).Disabled, "JSON import disabled")
		replaceTextBoxInput(t, tt, jsonLbl, manualManifest, true)
		click(t, tt, importBtn)
		drainNodeUpdates(t, updates, "json import", func() bool {
			return !s.busy && slices.Contains(s.settings.Settings.EngineInstallations, manualManifest)
		})
	})

	t.Run("install_drawer_selectors_copy_and_custom_https_fold", func(t *testing.T) {
		prepCh := make(chan string, 2)
		t.Cleanup(core.SetTestPrepareEngine(func(_ context.Context, o provisioning.EnginePrepareOptions) (map[string]any, error) {
			prepCh <- o.Source
			exe := filepath.Join(o.OutDir, "llama-server")
			writeTestFile(t, exe, []byte("#!/bin/sh\n"))
			return map[string]any{"engine": exe, "bytes": int64(8), "sha256": t2TestSHA}, nil
		}))
		svc, _ := newTestService(t, core.UserSettings{})
		s := readyState("engines")
		s.ctx, s.service, s.settings, s.device.Snapshot = t.Context(), svc, svc.Settings(), json.RawMessage(testAppleSiliconSnapshot)
		st := s.ensureDownloadsUI()
		st.hostPlatform = "darwin/arm64"
		updates := t2BindRefresh(s, nil)
		fam, _ := core.DefaultEngineCatalog().FamilyByID("llama-cpp")
		upstreamRel := fam.Releases[slices.IndexFunc(fam.Releases, func(r core.EngineRelease) bool { return r.Distribution == "ggml-org" && r.Channel == "snapshot" })]
		prismRel := fam.Releases[slices.IndexFunc(fam.Releases, func(r core.EngineRelease) bool {
			return r.Distribution == "PrismML" && slices.ContainsFunc(r.Builds, func(b core.EnginePlatformBuild) bool { return b.ID == "engine-linux-cuda-x64" })
		})]
		cudaBuild := prismRel.Builds[slices.IndexFunc(prismRel.Builds, func(b core.EnginePlatformBuild) bool { return b.ID == "engine-linux-cuda-x64" })]
		tt := renderThemed(s.view, 1280, 2200)
		defer tt.Close()

		overlayClickSettle(t, tt, tr("downloads.engines.custom_url_fold"))
		urlLbl, dlBtn := tr("downloads.engines.custom_url_label"), tr("downloads.engines.download_verify")
		replaceTextBoxInput(t, tt, urlLbl, "http://insecure.example.com/llama.tar.gz", true)
		tt.Key(0, ui.KeyEnter)
		tt.Frame()
		requireTexts(t, tt, tr("downloads.validation.https_url"))
		t2Assert(t, requireRole(t, tt, ui.RoleButton, dlBtn).Disabled, "HTTP URL disabled")
		const validURL = "https://example.com/releases/llama-b12973-bin-macos-arm64.tar.gz"
		replaceTextBoxInput(t, tt, urlLbl, validURL, true)
		requireNoTexts(t, tt, tr("downloads.validation.https_url"))
		click(t, tt, dlBtn)
		drainNodeUpdates(t, updates, "custom engine", func() bool { return !s.busy })
		t2WaitDownloadDone(t, svc, "engine")
		t2Assert(t, <-prepCh == validURL, "prepareEngine source")

		overlayClickSettle(t, tt, trf("downloads.engines.versions_urls_label", "id", "llama-cpp"))
		clickMatchedRole(t, tt, ui.RoleSwitch, tr("downloads.engine_drawer.stable_only"), true)
		settleMotion(tt)
		t2Assert(t, st.drawerStableOnly && st.selectedRelease["llama-cpp"] != upstreamRel.ID, "stable only")
		clickMatchedRole(t, tt, ui.RoleSwitch, tr("downloads.engine_drawer.stable_only"), true)
		settleMotion(tt)
		t2PickSelect(t, tt, tr("downloads.engine_drawer.select_version"), engineReleaseOptionLabel(prismRel))
		t2PickSelect(t, tt, tr("downloads.engine_drawer.select_platform"), core.PlatformLabel("linux/amd64"))
		requireTexts(t, tt, trf("downloads.engine_drawer.platform_mismatch", "platform", core.PlatformLabel("darwin/arm64")))
		t2PickSelect(t, tt, tr("downloads.engine_drawer.select_variant"), "GPU · CUDA 12.8")
		t2Assert(t, st.selectedRelease["llama-cpp"] == prismRel.ID && st.selectedPlatform["llama-cpp"] == "linux/amd64" && st.selectedBuild["llama-cpp"] == cudaBuild.ID, "drawer selection")
		art := cudaBuild.Artifacts[0]
		copyLbl, moreLbl := trf("downloads.engine_drawer.copy_url_label", "buildId", cudaBuild.ID, "index", "0"), tr("common.more")+" · "+cmp.Or(art.Label, art.Filename)
		overlayClickSettle(t, tt, copyLbl)
		t2Assert(t, tt.Clipboard() == art.URL, "URL copy")
		t2OpenOverflow(t, tt, moreLbl, tr("downloads.action.copy_sha256"))
		t2Assert(t, tt.Clipboard() == strings.TrimSpace(art.SHA256), "SHA256 copy")
		cp, mr := requireRole(t, tt, ui.RoleButton, copyLbl).Bounds, requireRole(t, tt, ui.RoleButton, moreLbl).Bounds
		t2CloseFloat(t, "artifact more H", mr.H, cp.H, 0.5)
		t2CloseFloat(t, "artifact more Y", mr.Y+mr.H/2, cp.Y+cp.H/2, 0.5)
	})
}

func TestEngineUpdateProgressAndBanner(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	step2, step3, stepTotal := 2, 3, len(core.VenvEngineUpdateStages)
	const title = "mlx-lm · 0.31.1 -> 0.32.2"
	s := &viewState{downloads: []core.DownloadTask{{TaskId: "u0", Kind: "engine_update", DisplayName: title, OutName: "o", State: "downloading", Stage: "installing_packages", Step: &step2, StepTotal: &stepTotal, Percent: ptr(50.0), OverallPercent: ptr(45.0), Detail: ptr("Downloaded mlx-lm (2/4)"), StartedAt: "2026-12-15T10:00:00Z"}}}
	tt := renderThemed(func() { s.downloadsView(downloadsScopeAll) }, 960, 720)
	requireTexts(t, tt, title, tr("downloads.kind.engine_update"), tr("downloads.stage.preparing_uv"), tr("downloads.stage.installing_packages"), tr("downloads.stage.verifying_installation"), "Downloaded mlx-lm (2/4)", tr("downloads.polystrata.cancel_install"))
	t2CloseFloat(t, "progress", float32(requireRole(t, tt, ui.RoleProgress, tr("downloads.progress.install_label")).Now), 0.45, 0.01)

	s.downloads = []core.DownloadTask{{TaskId: "u1", Kind: "engine_update", DisplayName: "mlx-lm · done", OutName: "d", State: "done"}, {TaskId: "u2", Kind: "engine_update", DisplayName: "mlx-lm · failed", OutName: "f", State: "failed", Step: &step2, StepTotal: &stepTotal, Error: &core.ApiError{Code: "engine_upgrade_failed", Message: "fail"}}, {TaskId: "u3", Kind: "engine_update", DisplayName: "mlx-lm · cancelled", OutName: "c", State: "cancelled", Step: &step2, StepTotal: &stepTotal}}
	settleFrames(tt)
	requireNoTexts(t, tt, tr("downloads.polystrata.go_benchmark"), tr("downloads.polystrata.retry_install"), tr("downloads.polystrata.resume_install"))
	for _, nm := range []string{"mlx-lm · done", "mlx-lm · failed", "mlx-lm · cancelled"} {
		requireRole(t, tt, ui.RoleButton, tr("downloads.action.dismiss")+" · "+nm)
	}
	wantB, badB := trf("downloads.banner.installing_engine_pct", "names", title, "percent", "85"), trf("downloads.banner.installing_engine_pct", "names", title, "percent", "100")
	for _, tc := range []struct {
		name, stage string
		step        *int
		pct         *float64
	}{{"installing", "installing_packages", &step2, ptr(100.0)}, {"verifying", "verifying_installation", &step3, nil}} {
		s.downloads = []core.DownloadTask{{TaskId: "u-" + tc.name, Kind: "engine_update", DisplayName: title, OutName: "o", State: "downloading", Stage: tc.stage, Step: tc.step, StepTotal: &stepTotal, Percent: tc.pct, OverallPercent: ptr(85.0), StartedAt: "2026-12-15T10:00:00Z"}}
		settleFrames(tt)
		t2CloseFloat(t, tc.name+" progress", float32(requireRole(t, tt, ui.RoleProgress, tr("downloads.progress.install_label")).Now), 0.85, 0.01)
		tb := renderThemed(func() { s.renderActiveEngineInstallsBanner() }, 960, 200)
		requireTexts(t, tb, wantB)
		requireNoTexts(t, tb, badB)
	}
}

func TestDownloadCancelDialogSurvivesRebuilds(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	for _, tc := range []struct {
		name, page, cancelKey, confirmKey, promptKey string
		polystrata                                   bool
	}{
		{"polystrata", "engines", "downloads.polystrata.cancel_install", "downloads.polystrata.cancel_install_confirm", "downloads.polystrata.cancel_install_prompt", true},
		{"model", "models", "common.action.cancel_download", "downloads.action.cancel_confirm", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered, ctxCancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			closeRel := sync.OnceFunc(func() { close(release) })
			t.Cleanup(closeRel)
			block := func(ctx context.Context) (map[string]any, error) {
				close(entered)
				<-ctx.Done()
				close(ctxCancelled)
				<-release
				return nil, ctx.Err()
			}
			dir := t2RealTempDir(t)
			svc, _ := newTestService(t, core.UserSettings{WorkspaceRoot: &dir})
			var task core.DownloadTask
			var apiErr *core.ApiError
			if tc.polystrata {
				t.Cleanup(core.SetTestPreparePolystrata(func(ctx context.Context, o provisioning.PolystrataPrepareOptions) (map[string]any, error) {
					if o.Emitter != nil {
						o.Emitter.Emit("downloading_runtime", 55_380_000, ptr(int64(55_380_000)), ptr(2), ptr(4), ptr(100.0), "extracting PolyStrata runtime", true)
					}
					return block(ctx)
				}))
				task, apiErr = svc.CreatePolystrataSetup(core.PolystrataSetupRequest{EngineOnly: true, DisplayVersion: "v0.2.20-poly.16"})
			} else {
				t.Cleanup(core.SetTestAcquireModel(func(ctx context.Context, _ provisioning.ModelAcquireOptions) (map[string]any, error) {
					return block(ctx)
				}))
				task, apiErr = svc.CreateModelDownload(core.CreateDownloadRequest{SourceUrl: "https://huggingface.co/Qwen/Qwen3-0.6B-GGUF/blob/0123456789abcdef0123456789abcdef01234567/Qwen3-0.6B-Q8_0.gguf", OutName: "qwen-cancel-test"}, "")
			}
			t2Assert(t, apiErr == nil, "start: %+v", apiErr)
			t2WaitCh(t, entered, 5*time.Second, "start")
			s := readyState(tc.page)
			s.ctx, s.service, s.downloads = t.Context(), svc, svc.Downloads()
			pending, tt := t2BindRefresh(s, nil), renderThemed(s.view, 1120, 820)
			settleFrames(tt)
			overlayClickSettle(t, tt, tr(tc.cancelKey))
			requireTexts(t, tt, pick(tc.promptKey != "", []string{tr(tc.confirmKey), tr(tc.promptKey)}, []string{tr(tc.confirmKey)})...)
			for range 3 {
				s.downloads[0].DownloadedBytes += 4096
				settleFrames(tt)
			}
			requireTexts(t, tt, tr(tc.confirmKey))
			overlayClickSettle(t, tt, tr(tc.confirmKey))
			t2WaitCh(t, ctxCancelled, 3*time.Second, "cancel ctx")
			drainUpdates(t, pending, 1)
			settleFrames(tt)
			requireTexts(t, tt, tr("common.state.cancelling"))
			t2Assert(t, requireRole(t, tt, ui.RoleButton, tr(tc.cancelKey)).Disabled, "cancel disabled")
			closeRel()
			for dl := time.Now().Add(5 * time.Second); time.Now().Before(dl) && !slices.ContainsFunc(svc.Downloads(), func(d core.DownloadTask) bool { return d.TaskId == task.TaskId && d.State == "cancelled" }); time.Sleep(20 * time.Millisecond) {
			}
			s.downloads = svc.Downloads()
			settleFrames(tt)
			requireTexts(t, tt, tr("common.state.cancelled"))
		})
	}
}

func TestEngineVersionsAndDrawerAlignment(t *testing.T) {
	engs := []core.EngineAsset{{Name: "llama-cpp · b13171", Family: "llama-cpp", Version: "b13171", Backend: "metal", Managed: true, IsDefault: true, Deletable: true, Path: "/w/engines/b13171/installation.json"}, {Name: "llama-cpp-1.1.0", Family: "llama-cpp", Version: "llama-cpp-1.1.0", Backend: "metal", Kind: "local_installation", Path: "/ext/1.1.0/installation.json"}, {Name: "llama-cpp-prism · b12368", Family: "llama-cpp", Version: "prism-b12368", Distribution: "prismml", Backend: "metal", Managed: true, IsDefault: true, Deletable: true, Path: "/w/engines/b12368/installation.json"}, {Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Version: "0.32.2", Backend: "metal", Managed: true, IsDefault: true, Deletable: true, Path: "/w/engines/mlx/installation.json"}}
	for _, lang := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
		t.Run("sub_rows_"+lang, func(t *testing.T) {
			t.Cleanup(l10n.SetTestLocale(lang))
			s := newRegistryState("engines", engs, nil)
			s.ctx, s.device.Snapshot, s.ensureDownloadsUI().hostPlatform = t.Context(), json.RawMessage(testAppleSiliconSnapshot), "darwin/arm64"
			s.engineUpdates = map[string]core.EngineUpdateInfo{"llama-cpp · b13171": {Engine: "llama-cpp · b13171", Family: "llama-cpp", InstalledVersion: "b13171", LatestVersion: "b13435", HasUpdate: true, Action: core.EngineUpdateActionDownload}, "llama-cpp-1.1.0": {Engine: "llama-cpp-1.1.0", Family: "llama-cpp", InstalledVersion: "1.1.0", LatestVersion: "b13435", HasUpdate: true, HintCommand: "brew upgrade llama.cpp"}}
			tt := renderThemed(s.view, 1100, 800)
			defer tt.Close()
			settleFrames(tt)
			overlayClickSettle(t, tt, trf("models.engine.expand_versions_label", "name", "llama.cpp", "count", "3"))
			hdrTitle, hdrSup := requireFind(t, tt, "llama.cpp"), requireRole(t, tt, ui.RoleButton, trf("models.engine.action.supported_models_label", "name", "llama.cpp")).Bounds
			for _, lbl := range []string{"mlx-lm", "b13171", "llama-cpp-1.1.0", "b12368"} {
				t2CloseFloat(t, lbl+" X", requireFind(t, tt, lbl).X, hdrTitle.X, 0.5)
			}
			for _, nm := range []string{"llama-cpp · b13171", "llama-cpp-1.1.0", "llama-cpp-prism · b12368", "mlx-lm"} {
				r := requireRole(t, tt, ui.RoleButton, trf("models.engine.action.supported_models_label", "name", nm)).Bounds
				t2CloseFloat(t, nm+" rightX", r.X+r.W, hdrSup.X+hdrSup.W, 0.5)
				t2CloseFloat(t, nm+" height", r.H, hdrSup.H, 0.5)
				if nm == "llama-cpp · b13171" || nm == "llama-cpp-1.1.0" {
					upd := requireRole(t, tt, ui.RoleButton, trf("models.engine.action.update_label", "name", nm)).Bounds
					t2CloseFloat(t, nm+" upd Y", upd.Y+upd.H/2, r.Y+r.H/2, 0.5)
				}
			}
			hdrMore, subMore := requireRole(t, tt, ui.RoleButton, tr("common.more")+" · llama.cpp").Bounds, requireRole(t, tt, ui.RoleButton, tr("common.more")+" · llama-cpp · b13171").Bounds
			t2CloseFloat(t, "sub1 more rightX", subMore.X+subMore.W, hdrMore.X+hdrMore.W, 0.5)
			if lang == l10n.LanguageZhHans {
				s.ensureDownloadsUI().engineDrawerFamilyID, s.ensureDownloadsUI().engineDrawerOpen = "llama-cpp", true
				settleFrames(tt)
				chLbl, plLbl, all := requireFind(t, tt, tr("downloads.engine_drawer.field.channel")), requireFind(t, tt, tr("downloads.engine_drawer.field.platform")), tt.AccessAll()
				below := func(txt string, minY float32) ui.Rect {
					i := slices.IndexFunc(all, func(n ui.AccessInfo) bool {
						return n.Role == ui.RoleText && n.Name == txt && n.Bounds.W > 0 && n.Bounds.Y >= minY
					})
					t2Assert(t, i >= 0, "missing %q", txt)
					return all[i].Bounds
				}
				ch, dist, plat := below(core.ChannelLabel(core.ReleaseStable), chLbl.Y), below(core.DistributionLabel("ggml-org"), chLbl.Y), below(core.PlatformLabel("darwin/arm64"), plLbl.Y)
				t2CloseFloat(t, "channel vs dist", ch.Y+ch.H/2, dist.Y+dist.H/2, 2.0)
				t2CloseFloat(t, "channel vs plat", ch.Y+ch.H/2, plat.Y+plat.H/2, 2.0)
			}
		})
	}
}

func TestStrataFeedReplayedErrorAndPhaseDisplay(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	if idx, ok := polystrataStageIndex(core.ManagedStrataInstallMode, "downloading_runtime"); !ok || idx != 1 {
		t.Fatalf("expected downloading_runtime at step index 1, got idx=%d ok=%v", idx, ok)
	}
	const rawDetail = "feed sequence is 143, the accepted one is 159; refusing a replayed feed"
	step2, stepTotal := 2, 4
	s := &viewState{downloads: []core.DownloadTask{{
		TaskId: "strata-fail-1", Kind: core.ManagedStrataInstallMode, DisplayName: "Strata · v0.2.26",
		OutName: "strata-v0.2.26", State: "failed", Stage: "downloading_runtime", Step: &step2, StepTotal: &stepTotal,
		Error: &core.ApiError{
			Code:        "cli_blocked",
			Limitations: []string{"strata_feed_replayed"},
			Details: map[string]any{
				"failure_stage": "downloading_runtime",
				"failure_cause": "strata_feed_replayed",
				"detail":        rawDetail,
			},
		},
	}}}
	tt := renderThemed(func() { s.downloadsView(downloadsScopeAll) }, 960, 720)
	requireTexts(t, tt, tr("err.strata_feed_replayed"), rawDetail)
	requireNoTexts(t, tt, "strata_feed_replayed", "strata_feed_signature_invalid")
}
