package core

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/engine"
	"inferyard/internal/engine/drivers/all"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/core/version"
	"inferyard/studio/internal/inferyard"
)

func TestEngineCatalogAndDriverUpgradeContractConsistency(t *testing.T) {
	cat := DefaultEngineCatalog()
	for _, drv := range all.Drivers() {
		id := drv.ID()
		t.Run(id, func(t *testing.T) {
			fam, ok := cat.FamilyByID(id)
			if !ok || len(fam.Releases) == 0 {
				t.Fatalf("DefaultEngineCatalog missing family or releases for driver %q", id)
			}
			if norm := version.NormalizeCatalogFamilyID(id, drv.Meta().DisplayName); norm != id {
				t.Fatalf("NormalizeCatalogFamilyID(%q) = %q, want %q", id, norm, id)
			}
			if got := engineUpdateDisplayTitle(id, ""); got != drv.Meta().DisplayName {
				t.Fatalf("engineUpdateDisplayTitle(%q) = %q, want %q", id, got, drv.Meta().DisplayName)
			}
			upd := drv.(engine.UpdateStrategyProvider).UpdateSpec()
			if got := venvPackageInstallName(id); got != upd.VenvPackage {
				t.Fatalf("venvPackageInstallName(%q) = %q, want %q", id, got, upd.VenvPackage)
			}
			seen := map[string]engineCheckUpstreamTarget{}
			addEngineUpstreamTarget(seen, id, "", upd.UpgradePlatforms[0], "12")
			if len(seen) == 0 {
				t.Fatalf("addEngineUpstreamTarget registered no target for driver %q on %s", id, upd.UpgradePlatforms[0])
			}
		})
	}
}

func TestAllSevenEnginesUpgradeEvaluationMatrix(t *testing.T) {
	shaStrata := strings.Repeat("1", 64)
	shaPoly := strings.Repeat("2", 64)

	srv := newMockReleaseAPIServer(t, map[string]any{
		"/repos/ggml-org/llama.cpp/releases/latest": map[string]any{
			"tag_name": "b13500",
			"html_url": "https://github.com/ggml-org/llama.cpp/releases/tag/b13500",
			"assets": []map[string]any{{
				"name":                 "llama-b13500-bin-macos-arm64.tar.gz",
				"browser_download_url": "https://github.com/ggml-org/llama.cpp/releases/download/b13500/llama-b13500-bin-macos-arm64.tar.gz",
				"size":                 2048,
			}},
		},
		"/repos/Niko1221/Strata/releases/latest": map[string]any{
			"tag_name": "v0.2.28",
			"html_url": "https://github.com/Niko1221/Strata/releases/tag/v0.2.28",
			"assets": []map[string]any{{
				"name":                 "strata-control-0.1.76-macos-arm64.tar.gz",
				"browser_download_url": "https://github.com/Niko1221/Strata/releases/download/v0.2.28/strata-control-0.1.76-macos-arm64.tar.gz",
				"size":                 4096,
				"digest":               "sha256:" + shaStrata,
			}},
		},
		"/repos/simplexai-labs/PolyStrata/releases/latest": map[string]any{
			"tag_name": "v0.2.22-poly.1",
			"html_url": "https://github.com/simplexai-labs/PolyStrata/releases/tag/v0.2.22-poly.1",
			"assets": []map[string]any{{
				"name":                 "strata-poly-macos-arm64-abcdef1234567890.tar.gz",
				"browser_download_url": "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.22-poly.1/strata-poly-macos-arm64-abcdef1234567890.tar.gz",
				"size":                 4096,
				"digest":               "sha256:" + shaPoly,
			}},
		},
		"/repos/kvmem/kvmem/releases/latest": map[string]any{
			"tag_name": "v0.20.0",
			"html_url": "https://github.com/kvmem/kvmem/releases/tag/v0.20.0",
			"assets": []map[string]any{{
				"name":                 "kvmem-v0.20.0-windows-x64-nvidia-rtx40.zip",
				"browser_download_url": "https://github.com/kvmem/kvmem/releases/download/v0.20.0/kvmem-v0.20.0-windows-x64-nvidia-rtx40.zip",
				"size":                 4096,
			}},
		},
		"/pypi/vllm/json":   map[string]any{"info": map[string]any{"version": "0.32.0"}},
		"/pypi/mlx-lm/json": map[string]any{"info": map[string]any{"version": "0.33.0"}},
		"/repos/jundot/omlx/releases": []map[string]any{{
			"tag_name":   "v0.8.8",
			"html_url":   "https://github.com/jundot/omlx/releases/tag/v0.8.8",
			"draft":      false,
			"prerelease": false,
			"assets": []map[string]any{
				{
					"name":                 "omlx-0.8.8-cp313-cp313-macosx_15_0_universal2.whl",
					"browser_download_url": "https://github.com/jundot/omlx/releases/download/v0.8.8/omlx-0.8.8-cp313-cp313-macosx_15_0_universal2.whl",
					"size":                 4096,
				},
				{
					"name":                 "omlx-0.8.8-cp312-cp312-macosx_15_0_universal2.whl",
					"browser_download_url": "https://github.com/jundot/omlx/releases/download/v0.8.8/omlx-0.8.8-cp312-cp312-macosx_15_0_universal2.whl",
					"size":                 4096,
				},
			},
		}},
	})

	fetchAll := func(platform string, targets []engineCheckUpstreamTarget) map[string]remoteEngineRelease {
		t.Helper()
		m := newEngineUpdateManager(nil, EngineUpdateOptions{
			HTTPClient: srv.Client(), GitHubAPIBase: srv.URL, PyPIAPIBase: srv.URL,
			Platform: platform, AllowInsecureHTTP: true,
		})
		out := map[string]remoteEngineRelease{}
		for _, tgt := range targets {
			rel, err := m.fetchUpstreamRelease(context.Background(), srv.Client(), tgt)
			if err != nil {
				t.Fatalf("fetchUpstreamRelease(%s/%s) failed: %v", tgt.family, platform, err)
			}
			out[tgt.key] = rel
		}
		return out
	}

	darwinRemote := fetchAll("darwin/arm64", []engineCheckUpstreamTarget{
		{key: "llama-cpp:ggml-org", family: "llama-cpp", distribution: "ggml-org", platform: "darwin/arm64"},
		{key: "strata", family: "strata", distribution: "Niko1221", platform: "darwin/arm64"},
		{key: "polystrata", family: "polystrata", distribution: "simplexai-labs", platform: "darwin/arm64"},
		{key: "mlx-lm", family: "mlx-lm", distribution: "PyPI", platform: "darwin/arm64"},
		{key: "omlx:darwin/arm64:cp313", family: "omlx", distribution: "GitHub", platform: "darwin/arm64", pyMinor: "13"},
	})
	linuxRemote := fetchAll("linux/amd64", []engineCheckUpstreamTarget{
		{key: "vllm:pypi", family: "vllm", distribution: "PyPI", platform: "linux/amd64"},
	})
	winRemote := fetchAll("windows/amd64", []engineCheckUpstreamTarget{
		{key: "ninfer", family: "ninfer", distribution: "KVMem", platform: "windows/amd64"},
	})

	tmp := t.TempDir()
	mlxInst, _, _ := setupVenvEngineFixture(t, filepath.Join(tmp, "mlx"), "mlx-lm", "mlx-lm", "mlx_lm-0.32.2.dist-info", "0.32.2")
	vllmInst, _, _ := setupVenvEngineFixture(t, filepath.Join(tmp, "vllm"), "vllm", "vllm", "vllm-0.31.0.dist-info", "0.31.0")
	omlxDir := filepath.Join(tmp, "omlx313")
	omlxPy := filepath.Join(omlxDir, "venv", "bin", "python3")
	if runtime.GOOS == "windows" {
		omlxPy = filepath.Join(omlxDir, "venv", "Scripts", "python.exe")
	}
	mustWriteFile(t, omlxPy, []byte("#!/bin/sh\n"), 0o700)
	mustWriteFile(t, filepath.Join(omlxDir, "venv", "lib", "python3.13", "site-packages", "omlx-0.8.5.dist-info", "METADATA"), []byte("Name: omlx\nVersion: 0.8.5\n"), 0o600)
	omlxInst := filepath.Join(omlxDir, "installation.json")
	mustWriteJSON(t, omlxInst, map[string]any{"definition": "local-engine-installation.v1", "family": "omlx", "executable": omlxPy}, 0o600)

	cases := []struct {
		name       string
		platform   string
		entry      registryEntry
		installed  string
		remote     map[string]remoteEngineRelease
		wantUpdate bool
		wantLatest string
		wantAction EngineUpdateAction
		wantSHA    string
	}{
		{
			name: "llama-cpp-upstream", platform: "darwin/arm64",
			entry: registryEntry{path: "/opt/llama-server", family: "llama-cpp", engine: EngineAsset{Name: "llama-upstream", Family: "llama-cpp"}},
			installed: "b12973", remote: darwinRemote, wantUpdate: true, wantLatest: "b13500", wantAction: EngineUpdateActionDownload,
		},
		{
			name: "strata-managed", platform: "darwin/arm64",
			entry: registryEntry{path: "/opt/strata/installation.json", installation: "/opt/strata/installation.json", family: "strata", engine: EngineAsset{Name: "Strata · v0.2.26", Family: "strata"}},
			installed: "v0.2.26", remote: darwinRemote, wantUpdate: true, wantLatest: "v0.2.28", wantAction: EngineUpdateActionManaged, wantSHA: shaStrata,
		},
		{
			name: "polystrata-managed", platform: "darwin/arm64",
			entry: registryEntry{path: "/opt/poly/installation.json", installation: "/opt/poly/installation.json", family: "polystrata", engine: EngineAsset{Name: "PolyStrata · v0.2.20-poly.5", Family: "polystrata"}},
			installed: "v0.2.20-poly.5", remote: darwinRemote, wantUpdate: true, wantLatest: "v0.2.22-poly.1", wantAction: EngineUpdateActionManaged, wantSHA: shaPoly,
		},
		{
			name: "mlx-lm-venv", platform: "darwin/arm64",
			entry: registryEntry{path: mlxInst, rawPath: mlxInst, installation: mlxInst, family: "mlx-lm", engine: EngineAsset{Name: "mlx-lm · 0.32.2", Family: "mlx-lm"}},
			installed: "0.32.2", remote: darwinRemote, wantUpdate: true, wantLatest: "0.33.0", wantAction: EngineUpdateActionVenv,
		},
		{
			name: "omlx-cp313-isolated-from-vllm-cp312", platform: "darwin/arm64",
			entry: registryEntry{path: omlxInst, rawPath: omlxInst, installation: omlxInst, family: "omlx", engine: EngineAsset{Name: "oMLX · 0.8.5", Family: "omlx"}},
			installed: "0.8.5", remote: darwinRemote, wantUpdate: true, wantLatest: "0.8.8", wantAction: EngineUpdateActionVenv,
		},
		{
			name: "vllm-linux-venv", platform: "linux/amd64",
			entry: registryEntry{path: vllmInst, rawPath: vllmInst, installation: vllmInst, family: "vllm", engine: EngineAsset{Name: "vLLM · 0.31.0", Family: "vllm"}},
			installed: "0.31.0", remote: linuxRemote, wantUpdate: true, wantLatest: "0.32.0", wantAction: EngineUpdateActionVenv,
		},
		{
			name: "ninfer-windows-catalog-up-to-date", platform: "windows/amd64",
			entry: registryEntry{path: `C:\engines\ninfer\ninfer-kvmem-server.exe`, family: "ninfer", engine: EngineAsset{Name: "NInfer · 0.19.ninfer1", Family: "ninfer"}},
			installed: "0.19.ninfer1", remote: nil, wantUpdate: false, wantLatest: "0.19.ninfer1", wantAction: EngineUpdateActionNone,
		},
		{
			name: "ninfer-windows-remote-update", platform: "windows/amd64",
			entry: registryEntry{path: `C:\engines\ninfer\ninfer-kvmem-server.exe`, family: "ninfer", engine: EngineAsset{Name: "NInfer · 0.19.ninfer1", Family: "ninfer"}},
			installed: "0.19.ninfer1", remote: winRemote, wantUpdate: true, wantLatest: "v0.20.0", wantAction: EngineUpdateActionDrawer,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			updates := evaluateEngineUpdates(engineUpdateEvalInput{
				engines:            []registryEntry{tc.entry},
				versionByName:      map[string]string{tc.entry.engine.Name: tc.installed},
				checks:             EngineCheckOverview{Engines: map[string]EngineEligibility{tc.entry.engine.Name: {State: EngineCheckEligible, Family: tc.entry.family}}},
				remote:             tc.remote,
				platform:           tc.platform,
				defaultVLLMPyMinor: "12",
				defaultPyMinors:    map[string]string{"vllm": "12", "omlx": "13"},
			})
			info, ok := updates[tc.entry.engine.Name]
			if !ok {
				t.Fatalf("engine %q missing from evaluateEngineUpdates output", tc.entry.engine.Name)
			}
			if info.HasUpdate != tc.wantUpdate || info.LatestVersion != tc.wantLatest || info.Action != tc.wantAction {
				t.Fatalf("got HasUpdate=%v Latest=%q Action=%q, want HasUpdate=%v Latest=%q Action=%q (full=%+v)",
					info.HasUpdate, info.LatestVersion, info.Action, tc.wantUpdate, tc.wantLatest, tc.wantAction, info)
			}
			if tc.wantSHA != "" && info.ArchiveSHA256 != tc.wantSHA && info.PrebuiltSHA256 != tc.wantSHA {
				t.Fatalf("expected sha %q in ArchiveSHA256=%q or PrebuiltSHA256=%q", tc.wantSHA, info.ArchiveSHA256, info.PrebuiltSHA256)
			}
			if tc.name == "omlx-cp313-isolated-from-vllm-cp312" && (len(info.WheelURLs) != 1 || !strings.Contains(info.WheelURLs[0], "cp313")) {
				t.Fatalf("expected oMLX cp313 wheel independent of vLLM cp312, got %v", info.WheelURLs)
			}
		})
	}
}

func seedManagedRuntimeInstall(t *testing.T, root, family, versionTag, dataDir string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "serve"), 0o755); err != nil {
		t.Fatal(err)
	}
	py := filepath.Join(root, "venv", "bin", "python3")
	if runtime.GOOS == "windows" {
		py = filepath.Join(root, "venv", "Scripts", "python.exe")
	}
	mustWriteFile(t, py, []byte("#!/bin/sh\n"), 0o755)
	mustWriteFile(t, filepath.Join(root, "serve", "server.py"), []byte("# "+family+"\n"), 0o644)
	inst := filepath.Join(root, "installation.json")
	mustWriteJSON(t, inst, map[string]any{
		"definition":        "local-engine-installation.v1",
		"family":            family,
		"executable":        py,
		"working_directory": root,
		"data_dir":          dataDir,
		"version":           versionTag,
	}, 0o600)
	return inst
}

func TestStrataAndPolystrataUpgradesExecuteIndependently(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX executable stubs")
	}
	shaStrata := strings.Repeat("a", 64)
	shaPoly := strings.Repeat("b", 64)
	strataURL := "https://github.com/Niko1221/Strata/releases/download/v0.2.28/strata-control-0.1.76-macos-arm64.tar.gz"
	polyPrebuiltURL := "https://github.com/simplexai-labs/PolyStrata/releases/download/v0.2.22-poly.1/strata-poly-macos-arm64-abcdef1234567890.tar.gz"

	srv := newMockReleaseAPIServer(t, map[string]any{
		"/repos/Niko1221/Strata/releases/latest": map[string]any{
			"tag_name": "v0.2.28",
			"html_url": "https://github.com/Niko1221/Strata/releases/tag/v0.2.28",
			"assets":   []map[string]any{{"name": "strata-control-0.1.76-macos-arm64.tar.gz", "browser_download_url": strataURL, "size": 2048, "digest": "sha256:" + shaStrata}},
		},
		"/repos/simplexai-labs/PolyStrata/releases/latest": map[string]any{
			"tag_name": "v0.2.22-poly.1",
			"html_url": "https://github.com/simplexai-labs/PolyStrata/releases/tag/v0.2.22-poly.1",
			"assets":   []map[string]any{{"name": "strata-poly-macos-arm64-abcdef1234567890.tar.gz", "browser_download_url": polyPrebuiltURL, "size": 2048, "digest": "sha256:" + shaPoly}},
		},
	})

	ws := t.TempDir()
	strataData := filepath.Join(ws, "strata-data")
	polyData := filepath.Join(ws, "polystrata-data")
	strataOldDir := filepath.Join(ws, "engines", "strata-v0.2.26")
	polyOldDir := filepath.Join(ws, "engines", "polystrata-v0.2.20-poly.5")
	strataInst := seedManagedRuntimeInstall(t, strataOldDir, "strata", "v0.2.26", strataData)
	polyInst := seedManagedRuntimeInstall(t, polyOldDir, "polystrata", "v0.2.20-poly.5", polyData)

	var gotStrataOpts provisioning.StrataPrepareOptions
	t.Cleanup(SetTestPrepareStrata(func(_ context.Context, opts provisioning.StrataPrepareOptions) (map[string]any, error) {
		gotStrataOpts = opts
		newInst := seedManagedRuntimeInstall(t, opts.OutDir, "strata", "v0.2.28", opts.DataDir)
		return map[string]any{"installation_path": newInst}, nil
	}))
	var gotPolyOpts provisioning.PolystrataPrepareOptions
	t.Cleanup(SetTestPreparePolystrata(func(_ context.Context, opts provisioning.PolystrataPrepareOptions) (map[string]any, error) {
		gotPolyOpts = opts
		newInst := seedManagedRuntimeInstall(t, opts.OutDir, "polystrata", "v0.2.22-poly.1", opts.DataDir)
		return map[string]any{"installation_path": newInst}, nil
	}))
	t.Cleanup(SetTestCheckEngine(func(_ context.Context, opts engines.CheckOptions) (*engines.CheckExecution, error) {
		fam := "strata"
		if strings.Contains(strings.ToLower(filepath.Base(filepath.Dir(opts.InstallationPath))), "polystrata") {
			fam = "polystrata"
		}
		return &engines.CheckExecution{
			ExitCode: inferyard.ExitComplete, Status: "checked", Completeness: "complete", Limitations: []string{},
			Result: &engines.EngineCheck{
				Eligible: true, Family: ptr(fam), VerificationScope: "installation_runtime_closure_only",
				Modes: &engines.EngineCheckModes{Metal: true},
			},
		}, nil
	}))

	svc := newTestService(t, Options{
		EngineUpdate: EngineUpdateOptions{
			HTTPClient: srv.Client(), GitHubAPIBase: srv.URL, CachePath: filepath.Join(t.TempDir(), "cache.json"),
			Platform: "darwin/arm64", AllowInsecureHTTP: true,
		},
	})
	configureTestService(svc, ws, strataInst, polyInst)
	_, apiErr := svc.CheckEngineUpdates(context.Background())
	mustAPI(t, apiErr)

	var strataName, polyName string
	for _, e := range svc.Registry().Engines {
		switch e.Family {
		case "strata":
			strataName = e.Name
		case "polystrata":
			polyName = e.Name
		}
	}
	if strataName == "" || polyName == "" {
		t.Fatalf("expected both strata and polystrata registered, got %+v", svc.Registry().Engines)
	}

	// Simulate PolyStrata actively running while upgrading official Strata.
	addTestRunningService(t, svc, "svc-poly", &engineEntry{
		cmd:   &exec.Cmd{Path: filepath.Join(polyOldDir, "venv", "bin", "python3")},
		state: EngineState{State: "running", EngineName: polyName},
	})

	strataTask, apiErr := svc.UpdateEngine(strataName)
	mustAPI(t, apiErr)
	if strataTask.Kind != ManagedStrataInstallMode {
		t.Fatalf("strata upgrade task kind = %q, want %q", strataTask.Kind, ManagedStrataInstallMode)
	}
	doneStrata := waitDownloadState(t, svc, func(d DownloadTask) bool { return d.TaskId == strataTask.TaskId && (d.State == "done" || d.State == "failed") })
	if doneStrata.State != "done" {
		t.Fatalf("strata upgrade failed: %+v", doneStrata)
	}
	if gotStrataOpts.TerminalSource != strataURL || gotStrataOpts.ExpectedSHA256 != shaStrata || gotStrataOpts.DataDir != strataData {
		t.Fatalf("unexpected strata prepare opts: %+v", gotStrataOpts)
	}
	// Sibling PolyStrata dir must remain untouched.
	mustExist(t, polyOldDir)

	// Now stop PolyStrata service and upgrade PolyStrata while Strata is untouched.
	svc.mu.Lock()
	delete(svc.services, "svc-poly")
	svc.mu.Unlock()

	polyTask, apiErr := svc.UpdateEngine(polyName)
	mustAPI(t, apiErr)
	if polyTask.Kind != "polystrata" {
		t.Fatalf("polystrata upgrade task kind = %q, want polystrata", polyTask.Kind)
	}
	donePoly := waitDownloadState(t, svc, func(d DownloadTask) bool { return d.TaskId == polyTask.TaskId && (d.State == "done" || d.State == "failed") })
	if donePoly.State != "done" {
		t.Fatalf("polystrata upgrade failed: %+v", donePoly)
	}
	if gotPolyOpts.PrebuiltSource != polyPrebuiltURL || gotPolyOpts.PrebuiltExpectedSHA256 != shaPoly || gotPolyOpts.DataDir != polyData {
		t.Fatalf("unexpected polystrata prepare opts: %+v", gotPolyOpts)
	}
	mustExist(t, strataTask.OutDir)
}

func TestVLLMOMLXAndNinferUpgradeExecution(t *testing.T) {
	t.Run("vllm_linux_venv_upgrade", func(t *testing.T) {
		dir := t.TempDir()
		vllmInst, _, siteDir := setupVenvEngineFixture(t, filepath.Join(dir, "vllm-venv"), "vllm", "vllm", "vllm-0.30.0.dist-info", "0.30.0")
		var gotArgs []string
		doneCh := make(chan struct{})
		svc := newTestService(t, Options{
			SettingsPath: filepath.Join(dir, "settings.json"),
			EngineUpdate: EngineUpdateOptions{
				Platform: "linux/amd64",
				ExecUpgrade: func(_ context.Context, _ string, args ...string) (CommandOutput, error) {
					gotArgs = append([]string(nil), args...)
					mustWriteFile(t, filepath.Join(siteDir, "METADATA"), []byte("Name: vllm\nVersion: 0.31.0\n"), 0o644)
					close(doneCh)
					return CommandOutput{ExitCode: 0}, nil
				},
			},
		})
		configureTestService(svc, "", vllmInst)
		engName := svc.Registry().Engines[0].Name
		task, apiErr := svc.UpdateEngine(engName)
		mustAPI(t, apiErr)
		waitChan(t, doneCh, "vllm venv upgrade timed out")
		if !slices.Contains(gotArgs, "vllm==0.31.0") {
			t.Fatalf("expected vllm==0.31.0 in pip args, got %v", gotArgs)
		}
		done := waitDownloadState(t, svc, func(d DownloadTask) bool { return d.TaskId == task.TaskId && d.State == "done" })
		if done.State != "done" {
			t.Fatalf("vllm upgrade state = %q, want done", done.State)
		}
	})

	t.Run("omlx_darwin_venv_upgrade", func(t *testing.T) {
		dir := t.TempDir()
		omlxInst, _, siteDir := setupVenvEngineFixture(t, filepath.Join(dir, "omlx-venv"), "omlx", "omlx", "omlx-0.8.4.dist-info", "0.8.4")
		wheelURL := "https://github.com/jundot/omlx/releases/download/v0.8.6/omlx-0.8.6-cp312-cp312-macosx_15_0_universal2.whl"
		srv := newMockReleaseAPIServer(t, map[string]any{
			"/repos/jundot/omlx/releases": []map[string]any{{
				"tag_name": "v0.8.6", "html_url": "https://github.com/jundot/omlx/releases/tag/v0.8.6",
				"assets": []map[string]any{{"name": "omlx-0.8.6-cp312-cp312-macosx_15_0_universal2.whl", "browser_download_url": wheelURL, "size": 1024}},
			}},
		})
		var gotArgs []string
		doneCh := make(chan struct{})
		svc := newTestService(t, Options{
			SettingsPath: filepath.Join(dir, "settings.json"),
			EngineUpdate: EngineUpdateOptions{
				HTTPClient: srv.Client(), GitHubAPIBase: srv.URL, CachePath: filepath.Join(t.TempDir(), "omlx-cache.json"),
				Platform: "darwin/arm64", AllowInsecureHTTP: true,
				ExecUpgrade: func(_ context.Context, _ string, args ...string) (CommandOutput, error) {
					gotArgs = append([]string(nil), args...)
					mustWriteFile(t, filepath.Join(siteDir, "METADATA"), []byte("Name: omlx\nVersion: 0.8.6\n"), 0o644)
					close(doneCh)
					return CommandOutput{ExitCode: 0}, nil
				},
			},
		})
		configureTestService(svc, "", omlxInst)
		_, apiErr := svc.CheckEngineUpdates(context.Background())
		mustAPI(t, apiErr)
		engName := svc.Registry().Engines[0].Name
		task, apiErr := svc.UpdateEngine(engName)
		mustAPI(t, apiErr)
		waitChan(t, doneCh, "omlx venv upgrade timed out")
		if !slices.Contains(gotArgs, wheelURL) {
			t.Fatalf("expected wheel URL %q in pip args, got %v", wheelURL, gotArgs)
		}
		waitDownloadState(t, svc, func(d DownloadTask) bool { return d.TaskId == task.TaskId && d.State == "done" })
	})

	t.Run("ninfer_remote_update_returns_safe_manual_action", func(t *testing.T) {
		ws := t.TempDir()
		ninferDir := filepath.Join(ws, "engines", "ninfer-0.19.ninfer1")
		binName := "ninfer-kvmem-server"
		if runtime.GOOS == "windows" {
			binName = "ninfer-kvmem-server.exe"
		}
		ninferBin := filepath.Join(ninferDir, binName)
		mustWriteFile(t, ninferBin, []byte("#!/bin/sh\n"), 0o755)
		mustWriteFile(t, filepath.Join(ninferDir, "engine-prepare.json"), []byte(`{"source_url":"https://github.com/kvmem/kvmem/releases/download/v0.19.1/kvmem-v0.19.1-windows-x64-nvidia-rtx40.zip"}`), 0o600)
		ninferInst := filepath.Join(ninferDir, "installation.json")
		mustWriteJSON(t, ninferInst, map[string]any{
			"definition": "local-engine-installation.v1",
			"family":     "ninfer",
			"executable": ninferBin,
			"version":    "0.19.ninfer1",
		}, 0o600)
		srv := newMockReleaseAPIServer(t, map[string]any{
			"/repos/kvmem/kvmem/releases/latest": map[string]any{
				"tag_name": "v0.20.0", "html_url": "https://github.com/kvmem/kvmem/releases/tag/v0.20.0",
			},
		})
		svc := newTestService(t, Options{
			EngineUpdate: EngineUpdateOptions{
				HTTPClient: srv.Client(), GitHubAPIBase: srv.URL, CachePath: filepath.Join(t.TempDir(), "ninfer-cache.json"),
				Platform: "windows/amd64", AllowInsecureHTTP: true,
			},
		})
		configureTestService(svc, ws, ninferInst)
		if len(svc.Registry().Engines) != 1 {
			t.Fatalf("expected 1 ninfer engine registered, got %d", len(svc.Registry().Engines))
		}
		engName := svc.Registry().Engines[0].Name
		status, apiErr := svc.CheckEngineUpdates(context.Background())
		mustAPI(t, apiErr)
		info, ok := status.Updates[engName]
		if !ok || !info.HasUpdate || info.LatestVersion != "v0.20.0" || info.Action != EngineUpdateActionDrawer {
			t.Fatalf("unexpected ninfer update status: ok=%v info=%+v", ok, info)
		}
		if _, err := svc.UpdateEngine(engName); err == nil || err.Code != "engine_update_manual_required" {
			t.Fatalf("expected engine_update_manual_required for ninfer, got %+v", err)
		}
	})
}
