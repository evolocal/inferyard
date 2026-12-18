package core

import (
	"context"
	"inferyard/internal/engines"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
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
	svc.setPrimaryEngineLocked(&engineEntry{cmd: &exec.Cmd{Path: pyPath}, state: EngineState{State: "running", Executable: filepath.Base(pyPath)}})
	svc.mu.Unlock()
	if _, err := svc.UpdateEngine(engName); err == nil || err.Code != "engine_in_use" {
		t.Fatalf("expected engine_in_use for legacy candidate engine, got %+v", err)
	}
	svc.mu.Lock()
	svc.setPrimaryEngineLocked(nil)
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
