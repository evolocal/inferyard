package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

type enginesPerfWorkspace struct {
	*perfWorkspace
	wantLocalEngines  int
	wantRemoteEngines int
	remoteNodeID      string
}

func buildEnginesPerfWorkspace(tb testing.TB) *enginesPerfWorkspace {
	tb.Helper()
	base := buildPerfWorkspace(tb)
	ws := &enginesPerfWorkspace{
		perfWorkspace:     base,
		wantLocalEngines:  8,
		wantRemoteEngines: 6,
		remoteNodeID:      base.remoteNodeID,
	}
	ws.populateEnginesAndModels(tb)
	ws.populateRemoteNodesStore(tb)
	return ws
}

func (w *enginesPerfWorkspace) populateEnginesAndModels(tb testing.TB) {
	tb.Helper()
	enginesRoot := filepath.Join(w.root, "engines")
	modelsRoot := filepath.Join(w.root, "models")
	manifest := map[string]any{
		"definition": "inferyard-engines-manifest.v1",
		"updated_at": "2026-12-16T08:00:00Z",
		"engines":    map[string]any{},
	}
	manifestEngines := manifest["engines"].(map[string]any)
	var registered []string

	// 1. Two managed llama.cpp installations with realistic shared libraries.
	libPayload := make([]byte, 256*1024)
	for i := range libPayload {
		libPayload[i] = byte((i*31 + 17) & 0xff)
	}
	for idx, ver := range []string{"b8500", "b8600"} {
		dirName := "llama-cpp-" + ver
		dir := filepath.Join(enginesRoot, dirName)
		binPath := filepath.Join(dir, "llama-server")
		if runtime.GOOS == "windows" {
			binPath += ".exe"
		}
		script := fmt.Sprintf("#!/bin/sh\necho \"version: %s (1234567)\"\n", ver[1:])
		mustWritePerfExec(tb, binPath, []byte(script))
		ext := ".dylib"
		if runtime.GOOS == "linux" {
			ext = ".so"
		} else if runtime.GOOS == "windows" {
			ext = ".dll"
		}
		for _, lib := range []string{"libllama", "libggml", "libggml-base", "libggml-cpu", "libggml-metal"} {
			mustWritePerfFile(tb, filepath.Join(dir, lib+ext), libPayload)
		}
		srcURL := fmt.Sprintf("https://github.com/ggml-org/llama.cpp/releases/download/%s/llama-%s-bin-macos-arm64.tar.gz", ver, ver)
		mustWritePerfJSON(tb, filepath.Join(dir, "engine-prepare.json"), map[string]any{
			"family": "llama-cpp", "version": ver, "source_url": srcURL,
			"engine": "llama-server", "out": dir, "retrieved_at": fmt.Sprintf("2026-12-1%dT08:00:00Z", idx+1),
		})
		manifestEngines[dirName] = map[string]any{
			"definition": "inferyard-managed-engine.v1", "family": "llama-cpp", "version": ver,
			"release_id": ver, "install_mode": "binary", "source_url": srcURL,
			"installed_at": fmt.Sprintf("2026-12-1%dT08:00:00Z", idx+1),
		}
	}

	// 2. Managed Python venv engines with realistic site-packages (.dist-info) density.
	venvSpecs := []struct {
		dirName, family, ver string
		extraPkgs            map[string]string
		fillerCount          int
	}{
		{
			dirName: "mlx-lm-0.30.0", family: "mlx-lm", ver: "0.30.0",
			extraPkgs:   map[string]string{"mlx_lm": "0.30.0", "mlx_vlm": "0.1.22", "tiktoken": "0.9.0", "mlx": "0.24.0"},
			fillerCount: 140,
		},
		{
			dirName: "mlx-lm-0.31.1", family: "mlx-lm", ver: "0.31.1",
			extraPkgs:   map[string]string{"mlx_lm": "0.31.1", "mlx_vlm": "0.1.24", "tiktoken": "0.9.0", "mlx": "0.25.0"},
			fillerCount: 140,
		},
		{
			dirName: "vllm-0.8.2", family: "vllm", ver: "0.8.2",
			extraPkgs:   map[string]string{"vllm": "0.8.2", "vllm_metal": "0.1.0", "torch": "2.6.0", "transformers": "4.50.0"},
			fillerCount: 160,
		},
		{
			dirName: "omlx-0.2.5", family: "omlx", ver: "0.2.5",
			extraPkgs:   map[string]string{"omlx": "0.2.5", "mlx_lm": "0.31.1", "uvicorn": "0.34.0"},
			fillerCount: 120,
		},
	}
	for idx, spec := range venvSpecs {
		dir := filepath.Join(enginesRoot, spec.dirName)
		venvDir := filepath.Join(dir, "venv")
		pyPath := filepath.Join(venvDir, "bin", "python3")
		sitePkg := filepath.Join(venvDir, "lib", "python3.12", "site-packages")
		if runtime.GOOS == "windows" {
			pyPath = filepath.Join(venvDir, "Scripts", "python.exe")
			sitePkg = filepath.Join(venvDir, "Lib", "site-packages")
		}
		mustWritePerfExec(tb, pyPath, []byte("#!/bin/sh\necho Python 3.12.8\n"))
		populateSitePackages(tb, sitePkg, spec.extraPkgs, spec.fillerCount)
		instPath := filepath.Join(dir, "installation.json")
		mustWritePerfJSON(tb, instPath, map[string]any{
			"schema_version": 3, "definition": "local-engine-installation.v1",
			"family": spec.family, "version": spec.ver,
			"executable": filepath.ToSlash(pyPath), "working_directory": filepath.ToSlash(dir),
			"runtime_roots": []string{filepath.ToSlash(venvDir)}, "environment": map[string]string{},
		})
		registered = append(registered, instPath)
		manifestEngines[spec.dirName] = map[string]any{
			"definition": "inferyard-managed-engine.v1", "family": spec.family, "version": spec.ver,
			"install_mode": "managed_venv", "installed_at": fmt.Sprintf("2026-12-1%dT09:00:00Z", idx+1),
		}
	}

	// 3. Two managed PolyStrata installations with runtime receipts and model configs.
	for idx, ver := range []string{"0.4.0", "0.5.0"} {
		dirName := "polystrata-" + ver
		dir := filepath.Join(enginesRoot, dirName)
		binPath := filepath.Join(dir, "bin", "polystrata")
		if runtime.GOOS == "windows" {
			binPath += ".exe"
		}
		mustWritePerfExec(tb, binPath, []byte("#!/bin/sh\necho polystrata\n"))
		dataDir := filepath.Join(modelsRoot, "polystrata-data-"+ver)
		mustMkdirPerf(tb, dataDir)
		mustWritePerfJSON(tb, filepath.Join(dir, ".inferyard-runtime.json"), map[string]any{
			"definition": "polystrata-runtime.v1", "version": ver,
			"archive_sha256": fmt.Sprintf("%064x", idx+1), "backend": "metal",
		})
		instPath := filepath.Join(dir, "installation.json")
		mustWritePerfJSON(tb, instPath, map[string]any{
			"schema_version": 3, "definition": "local-engine-installation.v1",
			"family": "polystrata", "version": ver,
			"executable": filepath.ToSlash(binPath), "working_directory": filepath.ToSlash(dir),
			"data_dir": filepath.ToSlash(dataDir), "environment": map[string]string{},
		})
		registered = append(registered, instPath)
		manifestEngines[dirName] = map[string]any{
			"definition": "inferyard-managed-engine.v1", "family": "polystrata", "version": ver,
			"install_mode": "polystrata", "installed_at": fmt.Sprintf("2026-12-1%dT10:00:00Z", idx+1),
		}
		for m := range 2 {
			shardDir := filepath.Join(dataDir, fmt.Sprintf("qwen3-%d", m+1))
			shardFile := filepath.Join(shardDir, "weights.bin")
			mustWritePerfFile(tb, shardFile, []byte("shard-bytes"))
			mustWritePerfJSON(tb, filepath.Join(dataDir, fmt.Sprintf("strata-qwen3-%s-%d.json", ver, m+1)), map[string]any{
				"model_name": fmt.Sprintf("Qwen3-32B-Strata-%s-%d", ver, m+1),
				"exe":        filepath.ToSlash(binPath),
				"args":       []string{"--weights", filepath.ToSlash(shardFile)},
			})
		}
	}

	mustWritePerfJSON(tb, filepath.Join(enginesRoot, "engines.manifest.json"), manifest)

	// 4. Local models with source receipts and symlinks so symlink/receipt paths do real work.
	for i := range 8 {
		modelDir := filepath.Join(modelsRoot, fmt.Sprintf("qwen3-model-%02d", i+1))
		ggufPath := filepath.Join(modelDir, fmt.Sprintf("Qwen3-%dB-Q4_K_M.gguf", (i+1)*4))
		mustWritePerfFile(tb, ggufPath, []byte("GGUF\x03\x00\x00\x00"))
		mustWritePerfJSON(tb, filepath.Join(modelDir, "source.json"), map[string]any{
			"platform": "huggingface", "repository": fmt.Sprintf("Qwen/Qwen3-%dB-GGUF", (i+1)*4),
		})
	}
	if runtime.GOOS != "windows" {
		linkTarget := filepath.Join(modelsRoot, "qwen3-model-01", "Qwen3-4B-Q4_K_M.gguf")
		_ = os.Symlink(linkTarget, filepath.Join(modelsRoot, "latest-qwen3.gguf"))
	}

	// Update settings with registered installations.
	mustWritePerfJSON(tb, w.settingsPath, core.UserSettings{
		WorkspaceRoot:       &w.root,
		EngineInstallations: registered,
	})
}

func populateSitePackages(tb testing.TB, sitePkg string, extra map[string]string, fillerCount int) {
	tb.Helper()
	mustMkdirPerf(tb, sitePkg)
	writeDist := func(pkg, ver string) {
		metaPath := filepath.Join(sitePkg, fmt.Sprintf("%s-%s.dist-info", pkg, ver), "METADATA")
		mustWritePerfFile(tb, metaPath, []byte(fmt.Sprintf("Metadata-Version: 2.1\nName: %s\nVersion: %s\n", pkg, ver)))
	}
	for pkg, ver := range extra {
		writeDist(pkg, ver)
	}
	for i := range fillerCount {
		writeDist(fmt.Sprintf("pkg_dep_%03d", i+1), fmt.Sprintf("1.%d.0", i%10))
	}
}

func (w *enginesPerfWorkspace) populateRemoteNodesStore(tb testing.TB) {
	tb.Helper()
	remoteDevice := json.RawMessage(`{"hardware":{"os":"linux","arch":"amd64","cpu_model":"AMD Ryzen 9 9950X","logical_cpus":32,"memory_total_bytes":137438953472,"gpu":{"vendor":"nvidia","backend":"cuda","devices":[{"name":"NVIDIA GeForce RTX 5090","memory_total_bytes":34359738368}]}}}`)
	remoteEngines := []inferyard.ScannedEngine{
		{Path: "/opt/inferyard/engines/llama-cpp-b8500/llama-server", Family: "llama-cpp", Version: "b8500", Distribution: "b8500-cuda", Backend: "cuda", InstallMode: "binary", Managed: ptr(true), Deletable: ptr(true)},
		{Path: "/opt/inferyard/engines/llama-cpp-b8600/llama-server", Family: "llama-cpp", Version: "b8600", Distribution: "b8600-cuda", Backend: "cuda", InstallMode: "binary", Managed: ptr(true), Deletable: ptr(true)},
		{Path: "/opt/inferyard/engines/vllm-0.8.2/installation.json", Family: "vllm", Version: "0.8.2", Backend: "cuda", InstallMode: "managed_venv", Managed: ptr(true), Deletable: ptr(true)},
		{Path: "/opt/inferyard/engines/vllm-0.8.5/installation.json", Family: "vllm", Version: "0.8.5", Backend: "cuda", InstallMode: "managed_venv", Managed: ptr(true), Deletable: ptr(true)},
		{Path: "/opt/inferyard/engines/polystrata-0.4.0/installation.json", Family: "polystrata", Version: "0.4.0", Backend: "cuda", InstallMode: "polystrata", Managed: ptr(true), Deletable: ptr(true)},
		{Path: "/opt/inferyard/engines/polystrata-0.5.0/installation.json", Family: "polystrata", Version: "0.5.0", Backend: "cuda", InstallMode: "polystrata", Managed: ptr(true), Deletable: ptr(true)},
	}
	remoteModels := make([]inferyard.ScannedModel, 6)
	for i := range remoteModels {
		remoteModels[i] = inferyard.ScannedModel{
			Name: fmt.Sprintf("Qwen3-%dB-Q4_K_M", (i+1)*7), Format: "gguf", Available: true,
			SizeBytes: ptr(int64(8<<30) + int64(i)<<30), ContextLength: ptr(int64(131072)),
			Path: fmt.Sprintf("/opt/inferyard/models/Qwen3-%dB-Q4_K_M.gguf", (i+1)*7),
		}
	}
	remoteAssets := testNodeAssetsJSON("/opt/inferyard/models", remoteModels, remoteEngines)
	captured := "2026-12-16T08:00:00Z"
	store := map[string]any{
		"version": 1,
		"nodes": []core.NodeRecord{{
			NodeID: w.remoteNodeID, DisplayName: "Linux RTX 5090", Hostname: "gpu-01",
			Transport: core.NodeTransportMTLS, OS: "linux", Arch: "amd64", Platform: "linux/amd64",
			CachedDeviceSnapshot: remoteDevice, CachedDeviceCapturedAt: &captured,
			CachedAssetsSnapshot: remoteAssets, CachedAssetsCapturedAt: &captured,
		}},
	}
	mustWritePerfJSON(tb, filepath.Join(filepath.Dir(w.settingsPath), "nodes.json"), store)
}

func mustWritePerfExec(tb testing.TB, path string, data []byte) {
	tb.Helper()
	mustMkdirPerf(tb, filepath.Dir(path))
	if err := os.WriteFile(path, data, 0o755); err != nil {
		tb.Fatalf("write exec %s: %v", path, err)
	}
}

func TestEnginesLoadPerfFixtureValidity(t *testing.T) {
	ws := buildEnginesPerfWorkspace(t)
	svc, cleanup := ws.newService(t)
	defer cleanup()
	waitWarmServiceSettled(svc)

	reg := svc.Registry()
	if len(reg.Engines) != ws.wantLocalEngines {
		t.Fatalf("Registry().Engines = %d, want %d: %+v", len(reg.Engines), ws.wantLocalEngines, reg.Engines)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := ws.newViewState(ctx, svc, "engines")
	var viewMu sync.Mutex
	s.updateWindow = func(fn func()) {
		viewMu.Lock()
		defer viewMu.Unlock()
		fn()
	}
	s.bootstrap()
	s.refreshMask(refreshAll)
	viewMu.Lock()
	loaded, hydrating, localCount := s.loaded, s.hydrating, len(s.registry.Engines)
	viewMu.Unlock()
	if !loaded || hydrating || localCount != ws.wantLocalEngines {
		t.Fatalf("engines page load incomplete: loaded=%v hydrating=%v engines=%d", loaded, hydrating, localCount)
	}
	viewMu.Lock()
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	// Also verify remote node view renders all remote engines.
	s.nodes.activeID = ws.remoteNodeID
	remoteReg := s.activeRegistry()
	viewMu.Unlock()
	if len(remoteReg.Engines) != ws.wantRemoteEngines {
		t.Fatalf("remote activeRegistry().Engines = %d, want %d", len(remoteReg.Engines), ws.wantRemoteEngines)
	}
	viewMu.Lock()
	tt.Frame()
	viewMu.Unlock()
}
