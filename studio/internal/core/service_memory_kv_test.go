package core

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/catalog"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/inferyard"
)

func writeKVTestGGUF(t *testing.T, path string, arch string, blocks, kvHeads, keyLen, valLen uint32) {
	t.Helper()
	var buf bytes.Buffer
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	writeKVStr := func(k, v string) {
		writeStr(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
		writeStr(v)
	}
	writeKVU32 := func(k string, v uint32) {
		writeStr(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
		_ = binary.Write(&buf, binary.LittleEndian, v)
	}
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(64))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(8))
	writeKVStr("general.name", "Qwen3-32B")
	writeKVStr("general.architecture", arch)
	writeKVU32(arch+".context_length", 32768)
	writeKVU32(arch+".block_count", blocks)
	writeKVU32(arch+".attention.head_count_kv", kvHeads)
	writeKVU32(arch+".attention.key_length", keyLen)
	writeKVU32(arch+".attention.value_length", valLen)
	writeKVStr("tokenizer.chat_template", "{{ messages }}")
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, buf.Bytes(), 0o600))
}

func TestKVArchEndToEndScanRegistryBudgetAndRemoteSweep(t *testing.T) {
	const gib = int64(1 << 30)
	dir := t.TempDir()
	modelsRoot := filepath.Join(dir, "models")

	// Real GGUF + real HF/MLX directory scanned via platforms.ScanAssets -> ParseAssetScan.
	ggufPath := filepath.Join(modelsRoot, "qwen3-32b.gguf")
	writeKVTestGGUF(t, ggufPath, "qwen3", 64, 8, 128, 128)
	mlxDir := filepath.Join(modelsRoot, "qwen3-32b-mlx")
	must(t, os.MkdirAll(mlxDir, 0o755))
	cfgRaw, err := json.Marshal(map[string]any{
		"model_type":          "qwen3",
		"num_hidden_layers":   64,
		"num_key_value_heads": 8,
		"head_dim":            128,
		"quantization":        map[string]any{"bits": 4, "group_size": 64},
	})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(mlxDir, "config.json"), cfgRaw, 0o600))
	must(t, os.WriteFile(filepath.Join(mlxDir, "tokenizer.json"), []byte(`{}`), 0o600))
	must(t, os.WriteFile(filepath.Join(mlxDir, "chat_template.jinja"), []byte("{{ messages }}"), 0o600))
	must(t, os.WriteFile(filepath.Join(mlxDir, "model.safetensors"), []byte("WEIGHTS"), 0o600))

	execRes, err := platforms.ScanAssets(context.Background(), platforms.ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	if err != nil || execRes.ExitCode != 0 {
		t.Fatalf("ScanAssets: res=%+v err=%v", execRes, err)
	}
	raw, err := canonicaljson.MarshalCompact(execRes.Details)
	must(t, err)
	parsed, err := inferyard.ParseAssetScan(raw)
	if err != nil {
		t.Fatalf("ParseAssetScan on real ScanAssets output failed: %v", err)
	}
	if len(parsed.Models) != 2 {
		t.Fatalf("expected 2 scanned models, got %d", len(parsed.Models))
	}
	for _, sm := range parsed.Models {
		if sm.BlockCount == nil || *sm.BlockCount != 64 ||
			sm.HeadCountKV == nil || *sm.HeadCountKV != 8 ||
			sm.HeadDim == nil || *sm.HeadDim != 128 {
			t.Fatalf("scanned model %s missing KV arch: %+v", sm.Path, sm)
		}
	}

	// Verify cloneRegistry deep-copies KV arch pointers so mutating returned Registry does not corrupt cache.
	regIn := Registry{
		Models: []ModelAsset{{
			Name: "m", BlockCount: ptr(int64(64)), HeadCountKV: ptr(int64(8)), HeadDim: ptr(int64(128)), KVElementsPerToken: ptr(int64(131072)),
		}},
	}
	regCloned := cloneRegistry(regIn)
	*regCloned.Models[0].BlockCount = 999
	*regCloned.Models[0].HeadCountKV = 999
	*regCloned.Models[0].HeadDim = 999
	*regCloned.Models[0].KVElementsPerToken = 999
	if *regIn.Models[0].BlockCount != 64 || *regIn.Models[0].HeadCountKV != 8 || *regIn.Models[0].HeadDim != 128 || *regIn.Models[0].KVElementsPerToken != 131072 {
		t.Fatalf("cloneRegistry aliased KV arch pointers: %+v", regIn.Models[0])
	}

	// Local service memory budget uses exact KV arch formula + mlx-lm --kv-bits factor.
	svc := newTestService(t, Options{SettingsPath: filepath.Join(dir, "settings.json")})
	svc.mu.Lock()
	svc.device = DeviceResponse{Snapshot: appleHWJSON(64, 48)}
	svc.mu.Unlock()

	modelSize := 20 * gib
	regData := registryData{
		models: []registryEntry{
			{
				path: "/models/qwen3-32b-mlx",
				model: ModelAsset{
					Name: "qwen3-32b-mlx", Format: "directory", SizeBytes: ptr(modelSize), Available: true,
					BlockCount: ptr(int64(64)), HeadCountKV: ptr(int64(8)), HeadDim: ptr(int64(128)),
				},
			},
			{
				path:  "/models/legacy.gguf",
				model: ModelAsset{Name: "legacy.gguf", Format: "gguf", SizeBytes: ptr(modelSize), Available: true},
			},
		},
		engines: []registryEntry{
			{path: "/engines/mlx", family: "mlx-lm", engine: EngineAsset{Name: "mlx-lm", Family: "mlx-lm"}},
			{path: "/engines/llama", family: "llama-cpp", engine: EngineAsset{Name: "llama-cpp", Family: "llama-cpp"}},
		},
	}

	svc.mu.Lock()
	// 20 GiB * 1.15 = 23.00 GiB weights; 64*8*128*32768*4 bytes = 8.00 GiB KV -> 31.00 GiB total.
	fp16Budget := svc.checkServiceMemoryBudgetWithArgsLocked("qwen3-32b-mlx", "mlx-lm", 32768, nil, nil, regData)
	// With mlx-lm --kv-bits 4 (0.28) -> 23.00 + 2.24 = 25.24 GiB total.
	kv4Budget := svc.checkServiceMemoryBudgetWithArgsLocked("qwen3-32b-mlx", "mlx-lm", 32768, nil, []string{"--kv-bits", "4"}, regData)
	// Legacy model without KV arch falls back to heuristic: 23.00 + (32768/8192)*(20*0.08) = 23.00 + 6.40 = 29.40 GiB.
	legacyBudget := svc.checkServiceMemoryBudgetWithArgsLocked("legacy.gguf", "llama-cpp", 32768, nil, nil, regData)
	svc.mu.Unlock()

	if fp16Budget.EstimatedGB != 31.0 {
		t.Fatalf("exact FP16 budget = %.2f, want 31.00", fp16Budget.EstimatedGB)
	}
	if kv4Budget.EstimatedGB != 25.24 {
		t.Fatalf("exact mlx-lm --kv-bits 4 budget = %.2f, want 25.24", kv4Budget.EstimatedGB)
	}
	if legacyBudget.EstimatedGB != 29.4 {
		t.Fatalf("legacy fallback budget = %.2f, want 29.40", legacyBudget.EstimatedGB)
	}

	// Remote node ProjectNodeRegistry + nodeSweepBudget propagate and use KV arch.
	snap := NodeSnapshot{
		Record: NodeRecord{NodeID: "node-1", Platform: "linux/amd64", ModelsRoot: "/remote/models"},
		Online: true,
		DeviceSnapshot: DeviceResponse{
			Snapshot: appleHWJSON(64, 48),
		},
		AssetsSnapshot: AssetsState{
			Parsed: &inferyard.AssetScan{
				Definition: inferyard.AssetScanDefinition,
				Models: []inferyard.ScannedModel{{
					Path: "/remote/models/qwen3-32b-mlx", Name: "qwen3-32b-mlx", Format: "directory",
					SizeBytes: ptr(modelSize), Available: true,
					BlockCount: ptr(int64(64)), HeadCountKV: ptr(int64(8)), HeadDim: ptr(int64(128)),
				}},
				Engines: []inferyard.ScannedEngine{{
					Path: "/remote/vllm/installation.json", Family: "vllm", ModifiedNs: 1,
				}},
			},
		},
	}
	remoteReg := ProjectNodeRegistry(snap)
	if len(remoteReg.Models) != 1 || remoteReg.Models[0].BlockCount == nil || *remoteReg.Models[0].BlockCount != 64 {
		t.Fatalf("ProjectNodeRegistry dropped KV arch: %+v", remoteReg.Models)
	}
	src := sweepPlanSource{platform: "linux/amd64", engines: remoteReg.Engines, models: remoteReg.Models}
	sweepBudget := nodeSweepBudget(snap.DeviceSnapshot.Snapshot, nil, src, StandaloneStartRequest{
		Model: "qwen3-32b-mlx", Engine: remoteReg.Engines[0].Name, ContextSize: 32768,
	})
	if !sweepBudget.Known || sweepBudget.EstimatedGB != 31.0 {
		t.Fatalf("nodeSweepBudget exact KV = %+v, want EstimatedGB=31.00", sweepBudget)
	}
}

func TestSweepEngineRunnableVLLMLinuxSupport(t *testing.T) {
	cases := []struct {
		family   string
		platform string
		want     bool
	}{
		{family: "vllm", platform: "darwin/arm64", want: true},
		{family: "vllm", platform: "linux/amd64", want: true},
		{family: "vllm", platform: "windows/amd64", want: false},
		{family: "vllm", platform: "linux/arm64", want: false},
		{family: "vllm", platform: "", want: true},
		{family: "mlx-lm", platform: "linux/amd64", want: false},
		{family: "mlx-lm", platform: "darwin/arm64", want: true},
		{family: "llama-cpp", platform: "windows/amd64", want: true},
	}
	for _, tc := range cases {
		if got := sweepEngineRunnable(tc.family, tc.platform); got != tc.want {
			t.Fatalf("sweepEngineRunnable(%q, %q) = %v, want %v", tc.family, tc.platform, got, tc.want)
		}
	}
}

func writeHybridKVTestGGUF(t *testing.T, path, arch string, blocks uint32, kvHeads []uint32, keyLen, valLen uint32) {
	t.Helper()
	var buf bytes.Buffer
	writeStr := func(s string) {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(s)))
		buf.WriteString(s)
	}
	writeKVStr := func(k, v string) {
		writeStr(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
		writeStr(v)
	}
	writeKVU32 := func(k string, v uint32) {
		writeStr(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
		_ = binary.Write(&buf, binary.LittleEndian, v)
	}
	writeKVU32Arr := func(k string, vs []uint32) {
		writeStr(k)
		_ = binary.Write(&buf, binary.LittleEndian, uint32(9))
		_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(vs)))
		for _, v := range vs {
			_ = binary.Write(&buf, binary.LittleEndian, v)
		}
	}
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(48))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(8))
	writeKVStr("general.name", "Qwen3.5-0.8B")
	writeKVStr("general.architecture", arch)
	writeKVU32(arch+".context_length", 32768)
	writeKVU32(arch+".block_count", blocks)
	writeKVU32Arr(arch+".attention.head_count_kv", kvHeads)
	writeKVU32(arch+".attention.key_length", keyLen)
	writeKVU32(arch+".attention.value_length", valLen)
	writeKVStr("tokenizer.chat_template", "{{ messages }}")
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	must(t, os.WriteFile(path, buf.Bytes(), 0o600))
}

func TestHybridAttentionQwen35ExactKVEndToEnd(t *testing.T) {
	dir := t.TempDir()
	modelsRoot := filepath.Join(dir, "models")

	// 1. GGUF: 24 layers, 6 active full-attention layers with 2 KV heads (rest 0), head_dim=256.
	kvHeads := make([]uint32, 24)
	layerTypes := make([]string, 24)
	for i := range 24 {
		if (i+1)%4 == 0 {
			kvHeads[i] = 2
			layerTypes[i] = "full_attention"
		} else {
			layerTypes[i] = "linear_attention"
		}
	}
	writeHybridKVTestGGUF(t, filepath.Join(modelsRoot, "qwen35-0.8b.gguf"), "qwen35", 24, kvHeads, 256, 256)

	// 2. HF/MLX directory: text_config.layer_types with 6 full_attention + 18 linear_attention, head_dim=256.
	hfDir := filepath.Join(modelsRoot, "qwen35-0.8b-mlx")
	must(t, os.MkdirAll(hfDir, 0o755))
	cfgRaw, err := json.Marshal(map[string]any{
		"model_type": "qwen3_5",
		"text_config": map[string]any{
			"num_hidden_layers":   24,
			"num_attention_heads": 8,
			"num_key_value_heads": 2,
			"head_dim":            256,
			"layer_types":         layerTypes,
		},
	})
	must(t, err)
	must(t, os.WriteFile(filepath.Join(hfDir, "config.json"), cfgRaw, 0o600))
	must(t, os.WriteFile(filepath.Join(hfDir, "tokenizer.json"), []byte(`{}`), 0o600))
	must(t, os.WriteFile(filepath.Join(hfDir, "chat_template.jinja"), []byte("{{ messages }}"), 0o600))
	must(t, os.WriteFile(filepath.Join(hfDir, "model.safetensors"), []byte("WEIGHTS"), 0o600))

	execRes, err := platforms.ScanAssets(context.Background(), platforms.ScanAssetsOptions{ModelsRoots: []string{modelsRoot}})
	if err != nil || execRes.ExitCode != 0 {
		t.Fatalf("ScanAssets failed: res=%+v err=%v", execRes, err)
	}
	raw, err := canonicaljson.MarshalCompact(execRes.Details)
	must(t, err)
	parsed, err := inferyard.ParseAssetScan(raw)
	if err != nil {
		t.Fatalf("ParseAssetScan failed: %v", err)
	}
	if len(parsed.Models) != 2 {
		t.Fatalf("expected 2 models, got %d", len(parsed.Models))
	}
	const wantElems int64 = 6 * 2 * (256 + 256) // 6144 elements/token -> 0.375 GiB exact at ctx=32768 FP16
	for _, sm := range parsed.Models {
		if sm.BlockCount == nil || *sm.BlockCount != 24 ||
			sm.HeadCountKV == nil || *sm.HeadCountKV != 2 ||
			sm.HeadDim == nil || *sm.HeadDim != 256 ||
			sm.KVElementsPerToken == nil || *sm.KVElementsPerToken != wantElems {
			t.Fatalf("model %s unexpected hybrid KV arch: %+v", sm.Path, sm)
		}
		exactGB := float64(*sm.KVElementsPerToken) * 32768.0 * 2.0 / float64(catalog.GiB)
		if math.Abs(exactGB-0.375) > 1e-9 {
			t.Fatalf("model %s exact 32K FP16 KV = %v GiB, want 0.375", sm.Path, exactGB)
		}
		asset := ModelAsset{
			BlockCount: sm.BlockCount, HeadCountKV: sm.HeadCountKV,
			HeadDim: sm.HeadDim, KVElementsPerToken: sm.KVElementsPerToken,
		}
		_, kv32k := catalog.EstimateModelWeightsAndKVGBWithArch(0.8, 32768, 1.0, asset.KVArch())
		if kv32k != 0.38 {
			t.Fatalf("model %s EstimateModelWeightsAndKVGBWithArch(32K) = %.2f GiB, want 0.38 (rounded from 0.375)", sm.Path, kv32k)
		}
		_, kv64k := catalog.EstimateModelWeightsAndKVGBWithArch(0.8, 65536, 1.0, asset.KVArch())
		if kv64k != 0.75 {
			t.Fatalf("model %s EstimateModelWeightsAndKVGBWithArch(64K) = %.2f GiB, want 0.75", sm.Path, kv64k)
		}
	}
}
