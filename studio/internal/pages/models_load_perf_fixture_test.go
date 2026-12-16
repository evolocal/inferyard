package pages

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

type modelsPerfWorkspace struct {
	root          string
	modelsRoot    string
	enginesRoot   string
	settingsPath  string
	hostStatePath string
	deviceJSON    json.RawMessage
	remoteNode    core.NodeSnapshot
	wantModels    int
}

func buildModelsPerfWorkspace(tb testing.TB) *modelsPerfWorkspace {
	tb.Helper()
	root := tb.TempDir()
	modelsRoot := filepath.Join(root, "models")
	enginesRoot := filepath.Join(root, "engines")
	for _, dir := range []string{
		filepath.Join(root, "bundles"),
		modelsRoot,
		enginesRoot,
	} {
		mustMkdirPerf(tb, dir)
	}
	settingsPath := filepath.Join(root, "settings.json")
	hostStatePath := filepath.Join(root, "host-state.json")
	mustWritePerfJSON(tb, settingsPath, core.UserSettings{WorkspaceRoot: &root})

	ggufSpecs := []struct {
		file, name, arch, sourceURL string
		ctxLen, blocks, fileType    uint32
	}{
		{"Qwen3-32B-Q4_K_M.gguf", "Qwen3-32B-Q4_K_M", "qwen3", "https://huggingface.co/Qwen/Qwen3-32B-GGUF", 40960, 64, 15},
		{"Qwen3-14B-Q4_K_M.gguf", "Qwen3-14B-Q4_K_M", "qwen3", "https://huggingface.co/Qwen/Qwen3-14B-GGUF", 40960, 40, 15},
		{"Qwen3-8B-Q4_K_M.gguf", "Qwen3-8B-Q4_K_M", "qwen3", "https://huggingface.co/Qwen/Qwen3-8B-GGUF", 40960, 36, 15},
		{"Qwen3-4B-Q4_K_M.gguf", "Qwen3-4B-Q4_K_M", "qwen3", "https://huggingface.co/Qwen/Qwen3-4B-GGUF", 40960, 36, 15},
		{"Qwen2.5-Coder-32B-Q4_K_M.gguf", "Qwen2.5-Coder-32B", "qwen2", "https://huggingface.co/Qwen/Qwen2.5-Coder-32B-Instruct-GGUF", 131072, 64, 15},
		{"DeepSeek-R1-Distill-Qwen-32B-Q4_K_M.gguf", "DeepSeek-R1-32B", "qwen2", "https://huggingface.co/bartowski/DeepSeek-R1-Distill-Qwen-32B-GGUF", 131072, 64, 15},
		{"Llama-3.3-70B-Instruct-Q4_K_M.gguf", "Llama-3.3-70B", "llama", "https://huggingface.co/bartowski/Llama-3.3-70B-Instruct-GGUF", 131072, 80, 15},
		{"Gemma-3-27B-IT-Q4_K_M.gguf", "Gemma-3-27B", "gemma3", "https://huggingface.co/bartowski/google_gemma-3-27b-it-GGUF", 131072, 62, 15},
		{"Mistral-Small-24B-Q4_K_M.gguf", "Mistral-Small-24B", "llama", "https://huggingface.co/bartowski/Mistral-Small-24B-Instruct-2501-GGUF", 32768, 40, 15},
		{"Phi-4-14B-Q4_K_M.gguf", "Phi-4-14B", "phi3", "https://huggingface.co/bartowski/phi-4-GGUF", 16384, 40, 15},
		{"GLM-4-32B-Q4_K_M.gguf", "GLM-4-32B", "glm4", "https://huggingface.co/bartowski/THUDM_GLM-4-32B-0414-GGUF", 32768, 61, 15},
		{"Qwen3-30B-A3B-Q4_K_M.gguf", "Qwen3-30B-A3B", "qwen3moe", "https://huggingface.co/Qwen/Qwen3-30B-A3B-GGUF", 40960, 48, 15},
	}
	vocab := make([]string, 20000)
	for i := range vocab {
		vocab[i] = fmt.Sprintf("tok_%06d", i)
	}
	for _, spec := range ggufSpecs {
		dir := filepath.Join(modelsRoot, spec.name)
		mustMkdirPerf(tb, dir)
		raw := buildPerfGGUF(spec.name, spec.arch, spec.ctxLen, spec.blocks, spec.fileType, vocab)
		if err := os.WriteFile(filepath.Join(dir, spec.file), raw, 0o644); err != nil {
			tb.Fatalf("write gguf %s: %v", spec.file, err)
		}
		mustWritePerfJSON(tb, filepath.Join(dir, "source.json"), map[string]any{
			"source_url": spec.sourceURL,
			"file_name":  spec.file,
		})
	}

	mlxSpecs := []struct {
		dir, modelType, sourceURL string
		maxPos                    int
	}{
		{"Qwen3-32B-MLX-4bit", "qwen3", "https://huggingface.co/mlx-community/Qwen3-32B-4bit", 40960},
		{"Qwen3-14B-MLX-4bit", "qwen3", "https://huggingface.co/mlx-community/Qwen3-14B-4bit", 40960},
		{"Qwen3-8B-MLX-4bit", "qwen3", "https://huggingface.co/mlx-community/Qwen3-8B-4bit", 40960},
		{"Gemma-3-27B-MLX-4bit", "gemma3", "https://huggingface.co/mlx-community/gemma-3-27b-it-4bit", 131072},
	}
	for _, spec := range mlxSpecs {
		dir := filepath.Join(modelsRoot, spec.dir)
		mustMkdirPerf(tb, dir)
		mustWritePerfJSON(tb, filepath.Join(dir, "config.json"), map[string]any{
			"model_type":              spec.modelType,
			"max_position_embeddings": spec.maxPos,
			"quantization":            map[string]any{"bits": 4, "group_size": 64},
		})
		mustWritePerfJSON(tb, filepath.Join(dir, "tokenizer_config.json"), map[string]any{
			"chat_template": "{{ messages }}",
		})
		if err := os.WriteFile(filepath.Join(dir, "model.safetensors"), make([]byte, 4096), 0o644); err != nil {
			tb.Fatalf("write safetensors %s: %v", spec.dir, err)
		}
		mustWritePerfJSON(tb, filepath.Join(dir, "source.json"), map[string]any{"source_url": spec.sourceURL})
	}

	populatePerfEngines(tb, enginesRoot)

	deviceJSON := json.RawMessage(`{"hardware":{"platform":"Darwin","architecture":"arm64","apple_silicon":true,"cpu":"Apple M4 Max","logical_cpus":16,"memory_total_bytes":68719476736,"memory_available_bytes":51539607552,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M4 Max","memory_total_bytes":51539607552,"unified_memory":true}]}}}`)

	return &modelsPerfWorkspace{
		root:          root,
		modelsRoot:    modelsRoot,
		enginesRoot:   enginesRoot,
		settingsPath:  settingsPath,
		hostStatePath: hostStatePath,
		deviceJSON:    deviceJSON,
		remoteNode:    buildPerfRemoteNode(deviceJSON),
		wantModels:    len(ggufSpecs) + len(mlxSpecs),
	}
}

func populatePerfEngines(tb testing.TB, enginesRoot string) {
	tb.Helper()
	llamaDir := filepath.Join(enginesRoot, "llama-cpp-b5200")
	mustMkdirPerf(tb, llamaDir)
	if err := os.WriteFile(filepath.Join(llamaDir, "llama-server"), []byte("#!/bin/sh\necho b5200\n"), 0o755); err != nil {
		tb.Fatal(err)
	}
	mustWritePerfJSON(tb, filepath.Join(llamaDir, "runtime-receipt.json"), map[string]any{
		"engine": "llama-cpp", "version": "b5200", "backend": "metal",
	})
	mlxBin := filepath.Join(enginesRoot, "mlx-lm-0.25", "venv", "bin")
	mlxSite := filepath.Join(enginesRoot, "mlx-lm-0.25", "venv", "lib", "python3.12", "site-packages")
	mustMkdirPerf(tb, mlxBin)
	mustMkdirPerf(tb, filepath.Join(mlxSite, "mlx_lm-0.25.2.dist-info"))
	mustMkdirPerf(tb, filepath.Join(mlxSite, "mlx_vlm-0.1.24.dist-info"))
	if err := os.WriteFile(filepath.Join(mlxBin, "mlx_lm.server"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mlxSite, "mlx_lm-0.25.2.dist-info", "METADATA"), []byte("Metadata-Version: 2.1\nName: mlx-lm\nVersion: 0.25.2\n"), 0o644); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(mlxSite, "mlx_vlm-0.1.24.dist-info", "METADATA"), []byte("Metadata-Version: 2.1\nName: mlx-vlm\nVersion: 0.1.24\n"), 0o644); err != nil {
		tb.Fatal(err)
	}
	vllmBin := filepath.Join(enginesRoot, "vllm-metal", "venv", "bin")
	vllmSite := filepath.Join(enginesRoot, "vllm-metal", "venv", "lib", "python3.12", "site-packages")
	mustMkdirPerf(tb, vllmBin)
	mustMkdirPerf(tb, filepath.Join(vllmSite, "vllm_metal-0.2.0.dist-info"))
	if err := os.WriteFile(filepath.Join(vllmBin, "vllm"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(vllmSite, "vllm_metal-0.2.0.dist-info", "METADATA"), []byte("Metadata-Version: 2.1\nName: vllm-metal\nVersion: 0.2.0\n"), 0o644); err != nil {
		tb.Fatal(err)
	}
}

func buildPerfRemoteNode(deviceJSON json.RawMessage) core.NodeSnapshot {
	models := make([]inferyard.ScannedModel, 0, 12)
	arch := "qwen3"
	for i := range 12 {
		size := int64((i + 4) * (1 << 30))
		ctxLen := int64(40960)
		models = append(models, inferyard.ScannedModel{
			Name:          fmt.Sprintf("Qwen3-%dB-Q4_K_M", (i%4+1)*8),
			Format:        "gguf",
			Architecture:  &arch,
			Path:          fmt.Sprintf("/remote/models/qwen3-%02d.gguf", i+1),
			SizeBytes:     &size,
			ContextLength: &ctxLen,
			Available:     true,
		})
	}
	managed := true
	engines := []inferyard.ScannedEngine{
		{Family: "llama-cpp", Version: "b5200", Backend: "metal", Path: "/remote/engines/llama-server", Managed: &managed},
		{Family: "mlx-lm", Version: "0.25.2", Backend: "metal", Path: "/remote/engines/mlx_lm.server", Managed: &managed},
		{Family: "vllm-metal", Version: "0.2.0", Backend: "metal", Path: "/remote/engines/vllm", Managed: &managed},
	}
	freeB := int64(200 << 30)
	totalB := int64(80 << 30)
	scan := inferyard.AssetScan{
		Definition:      inferyard.AssetScanDefinition,
		Models:          models,
		Engines:         engines,
		Roots:           []inferyard.ScannedRoot{{Path: "/remote/models", Kind: "models", DiskUsageBytes: totalB, DiskFreeBytes: &freeB}},
		TotalModelBytes: &totalB,
	}
	raw, _ := json.Marshal(scan)
	nowStr := time.Now().UTC().Format(time.RFC3339)
	return core.NodeSnapshot{
		Record: core.NodeRecord{
			NodeID:      "node-mac-studio",
			DisplayName: "Mac Studio M4 Max",
			Hostname:    "mac-studio.local",
			OS:          "darwin",
			Arch:        "arm64",
			Platform:    "Darwin",
		},
		Online: true,
		DeviceSnapshot: core.DeviceResponse{
			CapturedAt: &nowStr,
			Snapshot:   deviceJSON,
		},
		AssetsSnapshot: core.AssetsState{
			CapturedAt: &nowStr,
			Snapshot:   raw,
			Parsed:     &scan,
		},
	}
}

func buildPerfGGUF(name, arch string, ctxLen, blocks, fileType uint32, vocab []string) []byte {
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(blocks*4+10))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(6))
	writeGGUFStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	writeKVStr := func(k, v string) {
		writeGGUFStr(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
		writeGGUFStr(v)
	}
	writeKVU32 := func(k string, v uint32) {
		writeGGUFStr(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
		_ = binary.Write(&buf, binary.LittleEndian, v)
	}
	writeKVStr("general.name", name)
	writeKVStr("general.architecture", arch)
	writeKVU32("general.file_type", fileType)
	writeKVU32(arch+".context_length", ctxLen)
	writeKVU32(arch+".block_count", blocks)
	writeGGUFStr("tokenizer.ggml.tokens")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(9))
	_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(vocab)))
	for _, tok := range vocab {
		writeGGUFStr(tok)
	}
	return buf.Bytes()
}

func (w *modelsPerfWorkspace) newService(tb testing.TB) (*core.Service, func()) {
	tb.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	svc, err := core.New(ctx, core.Options{SettingsPath: w.settingsPath, HostStatePath: w.hostStatePath})
	if err != nil {
		cancel()
		tb.Fatalf("core.New: %v", err)
	}
	return svc, func() {
		cancel()
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = svc.Shutdown(shutCtx)
	}
}

func waitModelsServiceFirstUsable(svc *core.Service) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if len(svc.Device().Snapshot) > 0 && !svc.Assets().AssetsRefreshing {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func waitModelsServiceSettled(svc *core.Service) {
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !svc.Device().Refreshing && !svc.Assets().AssetsRefreshing {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (w *modelsPerfWorkspace) newViewState(ctx context.Context, svc *core.Service, tab int, remote bool) *viewState {
	s := &viewState{
		ctx: ctx, service: svc,
		navigationViewState: navigationViewState{selected: "models"},
		servicesViewState:   servicesViewState{discovering: true, discoveryLoaded: true},
		assetsViewState:     assetsViewState{modelsTab: tab},
		benchmarksViewState: benchmarksViewState{denied: map[string]bool{}, speed: &speedWorkspace{context: inferyard.ContextSpeed64K}},
		updateWindow:        func(fn func()) { fn() },
	}
	if svc != nil {
		s.bindNodeReadAPI(svc)
	}
	if remote {
		s.nodes.snapshots = []core.NodeSnapshot{w.remoteNode}
		s.nodes.activeID = w.remoteNode.Record.NodeID
	}
	return s
}

func TestModelsLoadPerfFixtureValidity(t *testing.T) {
	ws := buildModelsPerfWorkspace(t)
	svc, cleanup := ws.newService(t)
	defer cleanup()
	waitModelsServiceSettled(svc)

	reg := svc.Registry()
	if len(reg.Models) != ws.wantModels {
		t.Fatalf("Registry models = %d, want %d (err=%+v)", len(reg.Models), ws.wantModels, reg.ModelError)
	}
	for _, tc := range []struct {
		name   string
		tab    int
		remote bool
	}{
		{"recommended_local", modelsTabRecommended, false},
		{"installed_local", modelsTabInstalled, false},
		{"downloadable_local", modelsTabDownloadable, false},
		{"recommended_remote", modelsTabRecommended, true},
		{"downloadable_remote", modelsTabDownloadable, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			subCtx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := ws.newViewState(subCtx, svc, tc.tab, tc.remote)
			s.bootstrap()
			s.refreshMask(refreshAll)
			s.modelsTab = tc.tab
			if len(s.device.Snapshot) == 0 {
				s.device.Snapshot = ws.deviceJSON
			}
			if tc.remote {
				s.nodes.snapshots = []core.NodeSnapshot{ws.remoteNode}
				s.nodes.activeID = ws.remoteNode.Record.NodeID
			}
			tt := renderThemed(s.view, 1280, 900)
			tt.Frame()
			if !s.loaded {
				t.Fatalf("%s did not load", tc.name)
			}
		})
	}
}
