package core

import (
	"context"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestUpdateEngineCleansReplacedManagedBinaryDirAndPreservesActiveOrExternal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows binary update requires catalog runtime profile")
	}
	const prismURL = "https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b12232-f702476/llama-prism-b12232-bin-macos-arm64.tar.gz"
	const oldPrepJSON = `{"source_url":"https://github.com/PrismML-Eng/llama.cpp/releases/download/prism-b10743-adfffbe/llama-prism-b10743-bin-macos-arm64.tar.gz"}`

	srv := newMockReleaseAPIServer(t, map[string]any{
		"/repos/PrismML-Eng/llama.cpp/releases/latest": map[string]any{
			"tag_name": "prism-b12232-f702476", "html_url": "https://github.com/PrismML-Eng/llama.cpp/releases/tag/prism-b12232-f702476",
			"assets": []map[string]any{{"name": "llama-prism-b12232-bin-macos-arm64.tar.gz", "browser_download_url": prismURL, "size": 1024}},
		},
	})
	t.Cleanup(SetTestCheckEngine(func(_ context.Context, _ engines.CheckOptions) (*engines.CheckExecution, error) {
		return &engines.CheckExecution{
			ExitCode: inferyard.ExitComplete, Status: "checked", Completeness: "complete", Limitations: []string{},
			Details: map[string]any{
				"eligible": true, "reason": nil, "reported_version": "12232", "expected_release": "prism-b12232-f702476",
				"modes": map[string]any{"cpu": true, "metal": true}, "mode": nil,
			},
		}, nil
	}))
	t.Cleanup(SetTestPrepareEngine(func(_ context.Context, opts provisioning.EnginePrepareOptions) (map[string]any, error) {
		newBin := filepath.Join(opts.OutDir, "llama-server")
		mustWriteFile(t, newBin, []byte("#!/bin/sh\n"), 0o755)
		return map[string]any{"engine": newBin, "bytes": int64(1024), "sha256": strings.Repeat("b", 64)}, nil
	}))
	newUpdateSvc := func(wsDir string, extraRoots []string) *Service {
		t.Helper()
		svc := newTestService(t, Options{
			EngineUpdate: EngineUpdateOptions{
				HTTPClient: srv.Client(), GitHubAPIBase: srv.URL, CachePath: filepath.Join(t.TempDir(), "update-cache.json"),
				Platform: "darwin/arm64", AllowInsecureHTTP: true,
			},
		})
		if len(extraRoots) > 0 {
			svc.setRegistryRoots(func(ws string) []string { return append([]string{filepath.Join(ws, "engines")}, extraRoots...) })
		}
		configureTestService(svc, wsDir)
		return svc
	}
	seedOldBin := func(dir string) string {
		bin := filepath.Join(dir, "llama-server")
		mustWriteFile(t, bin, []byte("#!/bin/sh\n"), 0o755)
		mustWriteFile(t, filepath.Join(dir, "engine-prepare.json"), []byte(oldPrepJSON), 0o600)
		return bin
	}

	ws1 := t.TempDir()
	oldDir := filepath.Join(ws1, "engines", "llama-cpp-prism-b10743")
	oldBin := seedOldBin(oldDir)
	svc1 := newUpdateSvc(ws1, nil)
	canonOldBin, _ := canonical(oldBin)
	oldEngName := svc1.Registry().Engines[0].Name
	svc1.checkMu.Lock()
	svc1.checks[canonOldBin] = engineCheckEntry{key: "old", verified: true, result: EngineEligibility{State: EngineCheckEligible, Family: "llama-cpp", Release: "prism-b10743-adfffbe"}}
	svc1.checkMu.Unlock()
	_, apiErr := svc1.CheckEngineUpdates(context.Background())
	mustAPI(t, apiErr)
	task1, apiErr := svc1.UpdateEngine(oldEngName)
	mustAPI(t, apiErr)
	if task1.OutName != "llama-cpp-prism-b12232-f702476" {
		t.Fatalf("OutName = %q, want llama-cpp-prism-b12232-f702476", task1.OutName)
	}
	done1 := waitDownloadState(t, svc1, func(d DownloadTask) bool { return d.State == "done" || d.State == "failed" })
	if done1.State != "done" {
		t.Fatalf("update download failed: %+v", done1)
	}
	mustNotExist(t, oldDir)
	svc1.checkMu.Lock()
	_, oldCheckStillCached := svc1.checks[canonOldBin]
	svc1.checkMu.Unlock()
	if oldCheckStillCached {
		t.Fatal("expected old engine check cache entry removed after cleanup")
	}
	if receipt, ok := readManagedEngineReceipt(task1.OutDir); !ok || receipt.Version != "prism-b12232-f702476" || receipt.Family != "llama-cpp" {
		t.Fatalf("unexpected new binary receipt: ok=%v receipt=%+v", ok, receipt)
	}

	ws2 := t.TempDir()
	activeOldDir := filepath.Join(ws2, "engines", "llama-cpp-prism-b10743")
	activeOldBin := seedOldBin(activeOldDir)
	svc2 := newUpdateSvc(ws2, nil)
	activeName := svc2.Registry().Engines[0].Name
	_, apiErr = svc2.CheckEngineUpdates(context.Background())
	mustAPI(t, apiErr)
	addTestRunningService(t, svc2, "svc-active", &engineEntry{cmd: &exec.Cmd{Path: activeOldBin}, state: EngineState{State: "running", EngineName: activeName, Executable: activeOldBin}})
	_, apiErr = svc2.UpdateEngine(activeName)
	mustAPI(t, apiErr)
	waitDownloadState(t, svc2, func(d DownloadTask) bool { return d.State == "done" })
	mustExist(t, activeOldDir)

	ws3, extRoot := t.TempDir(), t.TempDir()
	extOldDir := filepath.Join(extRoot, "llama-prism-ext")
	seedOldBin(extOldDir)
	svc3 := newUpdateSvc(ws3, []string{extRoot})
	extName := svc3.Registry().Engines[0].Name
	_, apiErr = svc3.CheckEngineUpdates(context.Background())
	mustAPI(t, apiErr)
	_, apiErr = svc3.UpdateEngine(extName)
	mustAPI(t, apiErr)
	waitDownloadState(t, svc3, func(d DownloadTask) bool { return d.State == "done" })
	mustExist(t, extOldDir)
}

func TestUpdateEngineVenvInUseGuardAndExecution(t *testing.T) {
	dir := t.TempDir()
	mlxInst, pyPath, siteDir := setupVenvEngineFixture(t, filepath.Join(dir, "mlx-venv"), "mlx-lm", "mlx-lm", "mlx_lm-0.31.0.dist-info", "0.31.0")
	var gotArgs []string
	doneCh := make(chan struct{})
	svc := newTestService(t, Options{
		SettingsPath: filepath.Join(dir, "settings.json"),
		EngineUpdate: EngineUpdateOptions{
			Platform: "darwin/arm64",
			ExecUpgrade: func(_ context.Context, _ string, args ...string) (CommandOutput, error) {
				gotArgs = append([]string(nil), args...)
				mustWriteFile(t, filepath.Join(siteDir, "METADATA"), []byte("Name: mlx-lm\nVersion: 0.32.2\n"), 0o644)
				vlmDist := filepath.Join(filepath.Dir(siteDir), "mlx_vlm-0.8.4.dist-info", "METADATA")
				mustWriteFile(t, vlmDist, []byte("Name: mlx-vlm\nVersion: 0.8.4\n"), 0o644)
				tiktokenDist := filepath.Join(filepath.Dir(siteDir), "tiktoken-0.9.0.dist-info", "METADATA")
				mustWriteFile(t, tiktokenDist, []byte("Name: tiktoken\nVersion: 0.9.0\n"), 0o644)
				close(doneCh)
				return CommandOutput{ExitCode: 0}, nil
			},
		},
	})
	configureTestService(svc, "", mlxInst)
	reg := svc.Registry()
	if len(reg.Engines) != 1 {
		t.Fatalf("expected 1 registered engine, got %d", len(reg.Engines))
	}
	engName := reg.Engines[0].Name

	svc.mu.Lock()
	svc.engine = &engineEntry{cmd: &exec.Cmd{Path: pyPath}, state: EngineState{State: "running", Executable: filepath.Base(pyPath)}}
	svc.mu.Unlock()
	if _, err := svc.UpdateEngine(engName); err == nil || err.Code != "engine_in_use" {
		t.Fatalf("expected engine_in_use for legacy candidate engine, got %+v", err)
	}
	svc.mu.Lock()
	svc.engine = nil
	svc.services["svc-mlx"] = &engineEntry{cmd: &exec.Cmd{Path: pyPath}, state: EngineState{State: "running", EngineName: engName, Executable: filepath.Base(pyPath)}}
	svc.mu.Unlock()
	if _, err := svc.UpdateEngine(engName); err == nil || err.Code != "engine_in_use" {
		t.Fatalf("expected engine_in_use for active service, got %+v", err)
	}
	svc.mu.Lock()
	delete(svc.services, "svc-mlx")
	svc.mu.Unlock()

	task, apiErr := svc.UpdateEngine(engName)
	if apiErr != nil || task.Kind != "engine_update" || task.State != "downloading" {
		t.Fatalf("unexpected task: %+v err=%+v", task, apiErr)
	}
	waitChan(t, doneCh, "timed out waiting for venv upgrade execution")
	if !slices.Contains(gotArgs, "mlx-lm==0.32.2") || !slices.Contains(gotArgs, "mlx-vlm>="+engines.MinMLXVLMVersion) || !slices.Contains(gotArgs, "tiktoken") {
		t.Fatalf("expected pip specs mlx-lm==0.32.2, mlx-vlm>=%s, and tiktoken, got %v", engines.MinMLXVLMVersion, gotArgs)
	}
	waitDownloadState(t, svc, func(d DownloadTask) bool { return d.State == "done" })
	if updates := svc.EngineUpdates(); updates[engName].HasUpdate || len(updates[engName].MissingComponents) != 0 {
		t.Fatalf("expected mlx-lm up to date with mlx-vlm after upgrade, got %+v", updates[engName])
	}
}

func TestMatchingCatalogReleaseIDFiltersByPlatform(t *testing.T) {
	fam, ok := DefaultEngineCatalog().FamilyByID("llama-cpp")
	if !ok {
		t.Fatal("expected llama-cpp family")
	}
	for _, tc := range []struct{ ver, platform, want string }{
		{"prism-b12232-f702476", "darwin/arm64", "llama-cpp-prism-b12232"},
		{"prism-b12232-f702476", "windows/amd64", ""},
		{"prism-b10743-adfffbe", "windows/amd64", "llama-cpp-prism-b10743"},
	} {
		if got := matchingCatalogReleaseID(fam, tc.ver, tc.platform); got != tc.want {
			t.Fatalf("matchingCatalogReleaseID(%q, %q) = %q, want %q", tc.ver, tc.platform, got, tc.want)
		}
	}
}

func TestWindowsNodePrismUpstreamReleaseLeavesCatalogReleaseIDEmptyWhenUnbundled(t *testing.T) {
	srv := newMockReleaseAPIServer(t, map[string]any{
		"/repos/PrismML-Eng/llama.cpp/releases/latest": map[string]any{
			"tag_name": "prism-b12232-f702476", "html_url": "https://github.com/PrismML-Eng/llama.cpp/releases/tag/prism-b12232-f702476",
			"assets": []map[string]any{{"name": "llama-prism-b12232-f702476-bin-win-cpu-x64.zip", "browser_download_url": "https://example.invalid/dl/llama-prism-b12232-f702476-bin-win-cpu-x64.zip", "size": 19000000}},
		},
	})
	svc, _, _, _ := newTestNodeEnv(t, "node-win", "windows/amd64", func(p *mockNodePeer) {
		p.responses[remote.MethodNodeAssetsScan] = nodeScanPayload(nil, []map[string]any{{
			"path":   `C:\Users\tester\.inferyard\node\workspace\engines\llama-cpp-prism-b10743-cpu\engine\llama-server.exe`,
			"family": "llama-cpp", "version": "prism-b10743-adfffbe", "distribution": "prism-b10743-adfffbe-cpu",
			"install_mode": "binary", "managed": true, "deletable": true, "modified_ns": 100,
		}})
	})
	waitForRemoteNodeState(t, svc, "node-win", func(s NodeSnapshot) bool {
		return s.AssetsSnapshot.Parsed != nil && len(s.AssetsSnapshot.Parsed.Engines) == 1
	})
	svc.engineUpdater.opts.GitHubAPIBase, svc.engineUpdater.opts.AllowInsecureHTTP = srv.URL, true

	status, apiErr := svc.CheckNodeEngineUpdates(context.Background(), "node-win")
	if apiErr != nil || len(status.Updates) == 0 {
		t.Fatalf("CheckNodeEngineUpdates = %+v err=%+v", status, apiErr)
	}
	for _, info := range status.Updates {
		if !info.HasUpdate || info.ReleaseID != "" || info.Action != EngineUpdateActionDrawer || info.ReleaseURL != "https://github.com/PrismML-Eng/llama.cpp/releases/tag/prism-b12232-f702476" {
			t.Fatalf("unexpected Windows unbundled prism update info: %+v", info)
		}
	}
}

func TestMLXLMProviderIncludesMLXVLM(t *testing.T) {
	fam, ok := DefaultEngineCatalog().FamilyByID("mlx-lm")
	if !ok || len(fam.Releases) != 1 || fam.Releases[0].ID != "mlx-lm-0.32.2" {
		t.Fatalf("unexpected mlx-lm catalog family: ok=%v fam=%+v", ok, fam)
	}
	build := fam.Releases[0].Builds[0]
	if build.ID != "engine-mlx-lm-macos-arm64" || build.ManagedSpec == nil {
		t.Fatalf("unexpected mlx-lm build: %+v", build)
	}
	if !slices.Equal(build.ManagedSpec.WheelURLs, provisioning.ManagedVenvInstallWheelURLs("mlx-lm")) {
		t.Fatalf("mlx-lm WheelURLs = %v, want %v", build.ManagedSpec.WheelURLs, provisioning.ManagedVenvInstallWheelURLs("mlx-lm"))
	}
	if !slices.Equal(build.ManagedSpec.Packages, provisioning.ManagedVenvInstallPackages("mlx-lm")) {
		t.Fatalf("mlx-lm Packages = %v, want %v", build.ManagedSpec.Packages, provisioning.ManagedVenvInstallPackages("mlx-lm"))
	}
	if !slices.ContainsFunc(build.Artifacts, func(a EngineArtifact) bool {
		return a.URL == provisioning.MLXVLMWheelURL && a.SHA256 == provisioning.MLXVLMWheelSHA256 && a.Version == provisioning.MLXVLMVersion
	}) {
		t.Fatalf("expected runtime-mlx-vlm artifact in mlxLMProvider, got %+v", build.Artifacts)
	}
	if !strings.Contains(build.InstallCommand, "mlx-vlm=="+provisioning.MLXVLMVersion) || !strings.Contains(build.InstallCommand, "tiktoken") {
		t.Fatalf("expected mlx-vlm and tiktoken in InstallCommand, got %q", build.InstallCommand)
	}
}

func TestEngineNeedsMLXVLMRepairAndLocalRepairExecution(t *testing.T) {
	dir := t.TempDir()
	mlxInst, pyPath, siteDir := setupVenvEngineFixture(t, filepath.Join(dir, "mlx-venv"), "mlx-lm", "mlx-lm", "mlx_lm-0.32.2.dist-info", "0.32.2")
	var gotArgs []string
	doneCh := make(chan struct{})
	svc := newTestService(t, Options{
		SettingsPath: filepath.Join(dir, "settings.json"),
		EngineUpdate: EngineUpdateOptions{
			Platform: "darwin/arm64",
			ExecUpgrade: func(_ context.Context, _ string, args ...string) (CommandOutput, error) {
				gotArgs = append([]string(nil), args...)
				vlmDist := filepath.Join(filepath.Dir(siteDir), "mlx_vlm-0.8.4.dist-info", "METADATA")
				mustWriteFile(t, vlmDist, []byte("Name: mlx-vlm\nVersion: 0.8.4\n"), 0o644)
				tiktokenDist := filepath.Join(filepath.Dir(siteDir), "tiktoken-0.9.0.dist-info", "METADATA")
				mustWriteFile(t, tiktokenDist, []byte("Name: tiktoken\nVersion: 0.9.0\n"), 0o644)
				close(doneCh)
				return CommandOutput{ExitCode: 0}, nil
			},
		},
	})
	configureTestService(svc, "", mlxInst)

	reg := svc.Registry()
	if len(reg.Engines) != 1 {
		t.Fatalf("expected 1 engine, got %d", len(reg.Engines))
	}
	eng := reg.Engines[0]
	if !EngineNeedsMLXVLMRepair(eng) || EngineHasMLXVLM(eng) {
		t.Fatalf("expected mlx-lm engine without mlx-vlm to need repair: %+v", eng)
	}
	if EngineNeedsMLXVLMRepair(EngineAsset{Family: "llama-cpp"}) {
		t.Fatal("llama-cpp must not need mlx-vlm repair")
	}
	if EngineNeedsMLXVLMRepair(EngineAsset{Family: "mlx-lm", MLXVLMVersion: "0.8.4"}) {
		t.Fatal("mlx-lm with mlx-vlm 0.8.4 must not need repair")
	}
	if !EngineNeedsMLXVLMRepair(EngineAsset{Family: "mlx-lm", MLXVLMVersion: "0.8.3"}) {
		t.Fatal("mlx-lm with mlx-vlm 0.8.3 must need repair")
	}
	if updates := svc.EngineUpdates(); !slices.Contains(updates[eng.Name].MissingComponents, "mlx-vlm") {
		t.Fatalf("expected MissingComponents=[mlx-vlm], got %+v", updates[eng.Name])
	}

	svc.mu.Lock()
	svc.services["svc-mlx"] = &engineEntry{cmd: &exec.Cmd{Path: pyPath}, state: EngineState{State: "running", EngineName: eng.Name, Executable: pyPath}}
	svc.mu.Unlock()
	if _, err := svc.RepairMLXVLM(eng.Name); err == nil || err.Code != "engine_in_use" {
		t.Fatalf("expected engine_in_use during active service, got %+v", err)
	}
	svc.mu.Lock()
	delete(svc.services, "svc-mlx")
	svc.mu.Unlock()

	task, apiErr := svc.RepairMLXVLM(eng.Name)
	if apiErr != nil || task.Kind != "engine_update" || task.State != "downloading" {
		t.Fatalf("RepairMLXVLM unexpected task=%+v err=%+v", task, apiErr)
	}
	waitChan(t, doneCh, "timed out waiting for mlx-vlm repair execution")
	if !slices.Contains(gotArgs, provisioning.MLXVLMWheelURL) || !slices.Contains(gotArgs, "tiktoken") {
		t.Fatalf("expected mlx-vlm wheel URL and tiktoken in repair args, got %v", gotArgs)
	}
	waitDownloadState(t, svc, func(d DownloadTask) bool { return d.State == "done" })

	regAfter := svc.Registry()
	if got := regAfter.Engines[0].MLXVLMVersion; got != "0.8.4" || EngineNeedsMLXVLMRepair(regAfter.Engines[0]) {
		t.Fatalf("expected mlx-vlm 0.8.4 populated after repair, got %+v", regAfter.Engines[0])
	}
	bareSamePath := EngineAsset{Family: "mlx-lm", Path: mlxInst}
	if got := EngineMLXVLMVersion(bareSamePath); got != "" {
		t.Fatalf("EngineMLXVLMVersion must not probe local host FS, got %q", got)
	}
	if got := DetectLocalEngineMLXVLMVersion(bareSamePath); got != "0.8.4" {
		t.Fatalf("DetectLocalEngineMLXVLMVersion = %q, want 0.8.4", got)
	}
	if _, err := svc.RepairMLXVLM(eng.Name); err == nil || err.Code != "engine_up_to_date" {
		t.Fatalf("expected engine_up_to_date after repair, got %+v", err)
	}
}

func TestRemoteNodeMLXVLMProjectionUpdateAndRepairRequest(t *testing.T) {
	srv := newMockReleaseAPIServer(t, map[string]any{
		"/pypi/mlx-lm/json": map[string]any{"info": map[string]any{"version": "0.33.0"}},
	})
	svc, _, peer, _ := newTestNodeEnv(t, "node-mac-vlm", "darwin/arm64", func(p *mockNodePeer) {
		p.responses[remote.MethodNodeAssetsScan] = nodeScanPayload(nil, []map[string]any{
			{
				"path": "/Users/mac/engines/mlx-lm-0.32.2/installation.json",
				"family": "mlx-lm", "version": "0.32.2", "install_mode": "managed_venv",
				"managed": true, "deletable": true, "modified_ns": 100,
				"packages": map[string]any{"mlx-lm": "0.32.2"},
			},
			{
				"path": "/Users/mac/engines/mlx-lm-ready/installation.json",
				"family": "mlx-lm", "version": "0.32.2", "install_mode": "managed_venv",
				"managed": true, "deletable": true, "modified_ns": 90,
				"packages": map[string]any{"mlx-lm": "0.32.2", "mlx-vlm": "0.8.4"},
			},
		})
		p.responses[remote.MethodNodeDownloadStart] = map[string]any{"task_id": "dl-vlm", "kind": "engine", "title": "repair", "state": "queued"}
	})
	waitForRemoteNodeState(t, svc, "node-mac-vlm", func(s NodeSnapshot) bool {
		return s.AssetsSnapshot.Parsed != nil && len(s.AssetsSnapshot.Parsed.Engines) == 2
	})
	svc.engineUpdater.opts.PyPIAPIBase, svc.engineUpdater.opts.AllowInsecureHTTP = srv.URL, true

	reg, apiErr := svc.NodeRegistry("node-mac-vlm")
	mustAPI(t, apiErr)
	if len(reg.Engines) != 2 {
		t.Fatalf("expected 2 remote engines, got %+v", reg.Engines)
	}
	missingEng, readyEng := reg.Engines[0], reg.Engines[1]
	if !EngineNeedsMLXVLMRepair(missingEng) || EngineNeedsMLXVLMRepair(readyEng) || readyEng.MLXVLMVersion != "0.8.4" {
		t.Fatalf("unexpected remote mlx-vlm projection: missing=%+v ready=%+v", missingEng, readyEng)
	}

	repairReq, apiErr := svc.BuildNodeEngineMLXVLMRepairRequest("node-mac-vlm", missingEng.Name)
	mustAPI(t, apiErr)
	if !repairReq.Upgrade || repairReq.InstallMode != "managed_venv" || repairReq.ReplacePath != missingEng.Path ||
		!slices.Equal(repairReq.WheelURLs, provisioning.MLXVLMRepairWheelURLs()) ||
		!slices.Equal(repairReq.Packages, provisioning.MLXVLMRepairPackages()) {
		t.Fatalf("unexpected remote repair request: %+v", repairReq)
	}
	_, apiErr = svc.StartNodeDownload(context.Background(), "node-mac-vlm", repairReq)
	mustAPI(t, apiErr)
	if p := nodeRPCParams[NodeDownloadStartRequest](t, peer, remote.MethodNodeDownloadStart); !p.Upgrade ||
		!slices.Equal(p.WheelURLs, provisioning.MLXVLMRepairWheelURLs()) ||
		!slices.Equal(p.Packages, provisioning.MLXVLMRepairPackages()) {
		t.Fatalf("unexpected wire repair params: %+v", p)
	}
	if _, err := svc.BuildNodeEngineMLXVLMRepairRequest("node-mac-vlm", readyEng.Name); err == nil || err.Code != "engine_up_to_date" {
		t.Fatalf("expected engine_up_to_date for ready remote mlx-lm, got %+v", err)
	}

	status, apiErr := svc.CheckNodeEngineUpdates(context.Background(), "node-mac-vlm")
	mustAPI(t, apiErr)
	if !slices.Contains(status.Updates[missingEng.Name].MissingComponents, "mlx-vlm") || len(status.Updates[readyEng.Name].MissingComponents) != 0 {
		t.Fatalf("unexpected remote MissingComponents: %+v", status.Updates)
	}
	updReq, apiErr := svc.BuildNodeEngineUpdateRequest("node-mac-vlm", missingEng.Name)
	mustAPI(t, apiErr)
	if !slices.Equal(updReq.Packages, []string{"mlx-lm==0.33.0", "mlx-vlm>=" + engines.MinMLXVLMVersion, "tiktoken"}) {
		t.Fatalf("expected remote mlx-lm update to include mlx-vlm and tiktoken, got %+v", updReq)
	}
}

func TestRepairMLXTiktokenExecutionAndUpToDate(t *testing.T) {
	dir := t.TempDir()
	mlxInst, _, siteDir := setupVenvEngineFixture(t, filepath.Join(dir, "mlx-venv"), "mlx-lm", "mlx-lm", "mlx_lm-0.32.2.dist-info", "0.32.2")
	mustWriteFile(t, filepath.Join(filepath.Dir(siteDir), "mlx_vlm-0.8.4.dist-info", "METADATA"), []byte("Name: mlx-vlm\nVersion: 0.8.4\n"), 0o644)

	var gotArgs []string
	doneCh := make(chan struct{})
	svc := newTestService(t, Options{
		SettingsPath: filepath.Join(dir, "settings.json"),
		EngineUpdate: EngineUpdateOptions{
			Platform: "darwin/arm64",
			ExecUpgrade: func(_ context.Context, _ string, args ...string) (CommandOutput, error) {
				gotArgs = append([]string(nil), args...)
				mustWriteFile(t, filepath.Join(filepath.Dir(siteDir), "tiktoken-0.9.0.dist-info", "METADATA"), []byte("Name: tiktoken\nVersion: 0.9.0\n"), 0o644)
				close(doneCh)
				return CommandOutput{ExitCode: 0}, nil
			},
		},
	})
	configureTestService(svc, "", mlxInst)

	eng := svc.Registry().Engines[0]
	task, apiErr := svc.RepairMLXTiktoken(eng.Name)
	if apiErr != nil || task.Kind != "engine_update" || task.State != "downloading" {
		t.Fatalf("RepairMLXTiktoken unexpected task=%+v err=%+v", task, apiErr)
	}
	waitChan(t, doneCh, "timed out waiting for tiktoken repair execution")
	if !slices.Contains(gotArgs, "tiktoken") {
		t.Fatalf("expected tiktoken in repair args, got %v", gotArgs)
	}
	waitDownloadState(t, svc, func(d DownloadTask) bool { return d.State == "done" })

	if _, err := svc.RepairMLXTiktoken(eng.Name); err == nil || err.Code != "engine_up_to_date" {
		t.Fatalf("expected engine_up_to_date after tiktoken repair, got %+v", err)
	}
}

func TestUpdateEngineRepairsMissingTiktokenOnLatestMLXLM(t *testing.T) {
	dir := t.TempDir()
	mlxInst, _, siteDir := setupVenvEngineFixture(t, filepath.Join(dir, "mlx-venv"), "mlx-lm", "mlx-lm", "mlx_lm-0.32.2.dist-info", "0.32.2")
	mustWriteFile(t, filepath.Join(filepath.Dir(siteDir), "mlx_vlm-0.8.4.dist-info", "METADATA"), []byte("Name: mlx-vlm\nVersion: 0.8.4\n"), 0o644)

	var gotArgs []string
	doneCh := make(chan struct{})
	svc := newTestService(t, Options{
		SettingsPath: filepath.Join(dir, "settings.json"),
		EngineUpdate: EngineUpdateOptions{
			Platform: "darwin/arm64",
			ExecUpgrade: func(_ context.Context, _ string, args ...string) (CommandOutput, error) {
				gotArgs = append([]string(nil), args...)
				mustWriteFile(t, filepath.Join(filepath.Dir(siteDir), "tiktoken-0.9.0.dist-info", "METADATA"), []byte("Name: tiktoken\nVersion: 0.9.0\n"), 0o644)
				close(doneCh)
				return CommandOutput{ExitCode: 0}, nil
			},
		},
	})
	configureTestService(svc, "", mlxInst)

	eng := svc.Registry().Engines[0]
	info := svc.EngineUpdates()[eng.Name]
	if !info.HasUpdate || info.LatestInstalled || info.Action != EngineUpdateActionVenv || !info.CanOneClickUpdate() {
		t.Fatalf("expected actionable venv update for missing tiktoken, got %+v", info)
	}
	if !slices.Contains(info.MissingComponents, "tiktoken") || slices.Contains(info.MissingComponents, "mlx-vlm") {
		t.Fatalf("expected MissingComponents=[tiktoken], got %+v", info.MissingComponents)
	}
	if st := svc.EngineUpdateStatus(); st.UpdatableCount != 1 {
		t.Fatalf("UpdatableCount = %d, want 1", st.UpdatableCount)
	}

	task, apiErr := svc.UpdateEngine(eng.Name)
	if apiErr != nil || task.Kind != "engine_update" || task.State != "downloading" {
		t.Fatalf("UpdateEngine unexpected task=%+v err=%+v", task, apiErr)
	}
	waitChan(t, doneCh, "timed out waiting for UpdateEngine tiktoken repair")
	if !slices.Contains(gotArgs, "tiktoken") {
		t.Fatalf("expected tiktoken in UpdateEngine repair args, got %v", gotArgs)
	}
	waitDownloadState(t, svc, func(d DownloadTask) bool { return d.State == "done" })

	after := svc.EngineUpdates()[eng.Name]
	if after.HasUpdate || len(after.MissingComponents) != 0 {
		t.Fatalf("expected mlx-lm up to date after tiktoken repair, got %+v", after)
	}
	if _, err := svc.UpdateEngine(eng.Name); err == nil || err.Code != "engine_up_to_date" {
		t.Fatalf("expected engine_up_to_date after tiktoken repair, got %+v", err)
	}
}
