package platforms

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/catalog"
	"inferyard/internal/evidence"
)

func writeTestGGUF(t *testing.T, path string, kvs map[string]any, tensors uint64) {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, tensors)
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	writeStr := func(s string) { _ = binary.Write(&buf, binary.LittleEndian, uint64(len(s))); buf.WriteString(s) }
	for k, v := range kvs {
		writeStr(k)
		switch val := v.(type) {
		case string:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
			writeStr(val)
		case uint16:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(2))
			_ = binary.Write(&buf, binary.LittleEndian, val)
		case uint32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(4))
			_ = binary.Write(&buf, binary.LittleEndian, val)
		case int32:
			_ = binary.Write(&buf, binary.LittleEndian, uint32(5))
			_ = binary.Write(&buf, binary.LittleEndian, val)
		default:
			t.Fatalf("unsupported gguf test value type %T for key %q", v, k)
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func testHW(platform string, ramGiB, diskGiB int64, gpu map[string]any, arch string, extra map[string]any) map[string]any {
	devs := []map[string]any{}
	if gpu != nil {
		devs = append(devs, gpu)
	}
	hw := map[string]any{
		"platform": platform, "architecture": arch, "memory_total_bytes": ramGiB * GIB,
		"disk_free_bytes": diskGiB * GIB, "gpu": map[string]any{"devices": devs},
	}
	for k, v := range extra {
		hw[k] = v
	}
	return hw
}

func darwinM5Pro64G() map[string]any {
	return testHW("Darwin", 64, 200, map[string]any{"name": "Apple M5 Pro", "vendor": "apple", "metal_supported": true, "memory_kind": "shared_host"}, "arm64", map[string]any{
		"apple_silicon": true, "os_version": "26.4", "cpu_model": "Apple M5 Pro",
		"logical_cpus": int64(18), "memory_available_bytes": 52 * GIB, "xcode_clt_installed": false,
	})
}

func windowsRTX5090() map[string]any {
	return testHW("Windows", 128, 500, map[string]any{"name": "NVIDIA GeForce RTX 5090", "vendor": "nvidia", "memory_total_bytes": 32 * GIB, "driver_version": "595.79", "compute_capability": "12.0"}, "x64", map[string]any{
		"cpu_model": "AMD Ryzen 9 9950X", "logical_cpus": int64(32), "memory_available_bytes": 110 * GIB,
		"page_file_total_bytes": 32 * GIB, "cpu_features": map[string]any{"avx2": true, "avx512": true},
	})
}

func TestDeviceCheckOutDirMultiRootAndCancel(t *testing.T) {
	tmp := t.TempDir()
	emptyModels := filepath.Join(tmp, "empty-models")
	if err := os.Mkdir(emptyModels, 0o755); err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(tmp, "out-blocked")
	execRes, err := InspectDevice(context.Background(), InspectDeviceOptions{ModelsRoots: []string{emptyModels}, OutDir: outDir})
	if err != nil || execRes.ExitCode != 2 || execRes.Status != "blocked" || !slices.Equal(execRes.Limitations, []string{"no_local_model"}) {
		t.Fatalf("unexpected blocked execRes=%+v err=%v", execRes, err)
	}
	raw, err := os.ReadFile(evidence.JoinRaw(outDir, "device-preflight.json"))
	var doc map[string]any
	if err != nil || json.Unmarshal(raw, &doc) != nil || asString(doc["kind"]) != PreflightKind {
		t.Fatalf("invalid preflight json: err=%v doc=%+v", err, doc)
	}
	dupRes, dupErr := InspectDevice(context.Background(), InspectDeviceOptions{NoModelsRoots: true, OutDir: outDir})
	if !errors.Is(dupErr, os.ErrExist) || dupRes == nil || dupRes.ExitCode != 4 || !slices.Contains(dupRes.Limitations, "io_error") {
		t.Fatalf("expected exit 4 io_error for existing OutDir, got res=%+v err=%v", dupRes, dupErr)
	}
	// Multi-root different devices -> multiple_models_roots_unselected.
	hw := map[string]any{"platform": "Linux", "memory_total_bytes": 16 * GIB, "disk_free_bytes": 100 * GIB, "sources": map[string]any{}, "missing": map[string]any{}}
	r1, r2 := filepath.Join(tmp, "r1"), filepath.Join(tmp, "r2")
	_ = os.Mkdir(r1, 0o755)
	_ = os.Mkdir(r2, 0o755)
	devCall := uint64(10)
	attachModelsDisk(hw, []string{r1, r2}, "", "", func(string) (any, string) { return 50 * GIB, "" }, func(string) (uint64, bool) { devCall++; return devCall, true })
	if blockedStarter := RecommendStarter(hw, nil); hw["models_disk_free_bytes"] != nil || blockedStarter["status"] != "blocked" ||
		!slices.Contains(asStringSlice(blockedStarter["notes"]), "multiple_models_roots_unselected") {
		t.Fatalf("expected unselected multi-root disk block, hw=%+v starter=%+v", hw, blockedStarter)
	}
	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := InspectDevice(cCtx, InspectDeviceOptions{NoModelsRoots: true}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from InspectDevice, got %v", err)
	}
	if _, err := DiscoverModels(cCtx, []string{tmp}, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from DiscoverModels, got %v", err)
	}
}

func TestDeviceRecommendAndNVIDIAParser(t *testing.T) {
	model := map[string]any{"path": "/m/test.gguf", "name": "Test", "size_bytes": 2 * GIB, "context_length": int64(16384), "status": "available", "chat_template_available": true}
	if rec := Recommend(darwinM5Pro64G(), []map[string]any{model}, false); rec["status"] != "recommended" || asString(asMap(rec["selected"])["mode"]) != "metal" {
		t.Fatalf("expected metal recommendation: %+v", rec)
	}
	noChat := map[string]any{"path": "/m/nc.gguf", "name": "NC", "size_bytes": GIB, "status": "available", "chat_template_available": false}
	if rec := Recommend(darwinM5Pro64G(), []map[string]any{noChat}, false); rec["status"] != "blocked" || rec["reason"] != "chat_template_unavailable" {
		t.Fatalf("expected chat_template_unavailable: %+v", rec)
	}
	incA := map[string]any{"path": "/m/a-00001-of-00002.gguf", "status": "unavailable", "reason": "split_gguf_incomplete"}
	corruptB := map[string]any{"path": "/m/bad.gguf", "status": "unavailable", "reason": "invalid_or_unreadable_gguf"}
	if rec := Recommend(darwinM5Pro64G(), []map[string]any{incA}, false); rec["reason"] != "split_gguf_incomplete" {
		t.Fatalf("expected split_gguf_incomplete: %+v", rec)
	}
	if rec := Recommend(darwinM5Pro64G(), []map[string]any{incA, corruptB}, false); rec["reason"] != "invalid_or_unreadable_gguf" {
		t.Fatalf("expected invalid_or_unreadable_gguf: %+v", rec)
	}
	lowDiskHW := darwinM5Pro64G()
	lowDiskHW["disk_free_bytes"] = GIB
	if rec := Recommend(lowDiskHW, []map[string]any{model}, false); rec["reason"] != "insufficient_output_disk" {
		t.Fatalf("expected insufficient_output_disk: %+v", rec)
	}
	// Tight 8GB Apple Silicon with KV-arch metadata.
	smol := map[string]any{"path": "/m/s.gguf", "name": "Smol", "status": "available", "size_bytes": int64(105454144), "context_length": int64(8192), "block_count": int64(30), "head_count_kv": int64(3), "head_dim": int64(64), "kv_elements_per_token": int64(11520)}
	hw8G := func(avail int64) map[string]any {
		hw := darwinM5Pro64G()
		hw["memory_total_bytes"], hw["memory_available_bytes"] = int64(8*GIB), avail
		return hw
	}
	if rec := Recommend(hw8G(70*GIB/100), []map[string]any{smol}, false); rec["status"] != "recommended" || asInt64Default(asMap(rec["selected"])["min_available_memory_bytes"], 0) != MinAvailableMemoryBytes {
		t.Fatalf("expected small model fit on 8GB Mac: %+v", rec)
	}
	if rec := Recommend(hw8G(45*GIB/100), []map[string]any{smol}, false); rec["status"] != "blocked" {
		t.Fatalf("expected block at 0.45 GiB free: %+v", rec)
	}
	// 16 GiB Windows RTX 4060 with ~6.55 GiB free: reserve must leave >= 2 GiB headroom for server + CUDA runtime.
	win16G := testHW("Windows", 16, 100, map[string]any{
		"index": int64(0), "name": "NVIDIA GeForce RTX 4060 Laptop GPU", "vendor": "nvidia",
		"memory_total_bytes": 8 * GIB, "memory_free_bytes": 6 * GIB,
	}, "x64", map[string]any{"logical_cpus": int64(16), "memory_available_bytes": int64(655 * GIB / 100)})
	if rec := Recommend(win16G, []map[string]any{smol}, false); rec["status"] != "recommended" || asString(asMap(rec["selected"])["mode"]) != "cuda" {
		t.Fatalf("expected cuda recommendation on 16GB Windows laptop: %+v", rec)
	} else if reserve := asInt64Default(asMap(rec["selected"])["min_available_memory_bytes"], 0); reserve < 4*GIB || (655*GIB/100)-reserve < 2*GIB {
		t.Fatalf("unexpected 16GB Windows memory reserve=%d (avail=%d)", reserve, 655*GIB/100)
	}
	rows, err := ParseNVIDIARows("0, NVIDIA GeForce RTX 4060, 595.79, 8188, 7500, 12, 42, [N/A], 8.9\n", true)
	if err != nil || len(rows) != 1 || rows[0]["compute_capability"] != "8.9" || asMap(rows[0]["missing"])["power_w"] != "not_reported" {
		t.Fatalf("unexpected nvidia parse err=%v rows=%+v", err, rows)
	}
	if _, err := ParseNVIDIARows("bad,row\n", false); err == nil {
		t.Fatal("expected error for malformed nvidia-smi output")
	}
}

func TestDeviceModelDiskAndStarterCatalog(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	modelsDir := t.TempDir()
	ggufPath := filepath.Join(modelsDir, "sample.gguf")
	writeTestGGUF(t, ggufPath, map[string]any{"general.name": "Sample", "general.architecture": "llama", "llama.context_length": uint32(8192), "general.file_type": uint32(15), "tokenizer.chat_template": "{{ messages }}"}, 16)
	execRes, err := InspectDevice(context.Background(), InspectDeviceOptions{ModelPath: ggufPath})
	if err != nil {
		t.Fatalf("InspectDevice failed: %v", err)
	}
	hw := asMap(execRes.Details["hardware"])
	if asString(hw["models_disk_path"]) != ExistingAncestor(ggufPath) || asInt64Default(hw["models_disk_free_bytes"], 0) <= 0 {
		t.Fatalf("unexpected models disk: %+v", hw)
	}
	if ValidateDevicePreflightDetails(execRes.Details) != nil {
		t.Fatal("ValidateDevicePreflightDetails failed on InspectDevice output")
	}
	// Windows dir-only query path helper.
	info, statErr := os.Stat(ggufPath)
	q := windowsDiskFreeQueryPath(ggufPath, statErr == nil && info.IsDir(), statErr, filepath.Dir, filepath.VolumeName)
	if qInfo, err := os.Stat(q); err != nil || !qInfo.IsDir() {
		t.Fatalf("windowsDiskFreeQueryPath did not resolve to dir: %q err=%v", q, err)
	}
	// Starter matches catalog & blocks on insufficient VRAM / disk.
	cat, ev, _, err := catalog.LoadBestCatalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []map[string]any{darwinM5Pro64G(), windowsRTX5090(), testHW("Linux", 16, 80, nil, "x64", nil)} {
		raw, _ := json.Marshal(h)
		snap := catalog.RecommendCatalog(cat, ev, catalog.ExtractHardwareProfile(raw), catalog.RecommendOptions{})
		rec := RecommendStarter(h, nil)
		if p := snap.Spotlight.Primary; p == nil || p.ArtifactID != rec["model_id"] {
			t.Errorf("%s catalog=%+v starter=%v", h["platform"], p, rec["model_id"])
		}
	}
	rtx := windowsRTX5090()
	gpu := rtx["gpu"].(map[string]any)["devices"].([]map[string]any)[0]
	// Steady-state recommendation does not block on transient zero free VRAM when total VRAM is 32 GiB.
	rtx["disk_free_bytes"], gpu["memory_free_bytes"] = 500*GIB, int64(0)
	if rec := RecommendStarter(rtx, nil); rec["status"] != "recommended" {
		t.Fatalf("expected steady-state recommendation despite transient free VRAM=0, got %+v", rec)
	}
	// Truly insufficient total VRAM blocks with insufficient_vram.
	gpu["memory_total_bytes"], gpu["memory_free_bytes"] = int64(64*1024*1024), int64(64*1024*1024)
	if rec := RecommendStarter(rtx, nil); rec["status"] != "blocked" || rec["reason"] != "insufficient_vram" {
		t.Fatalf("expected insufficient_vram, got %+v", rec)
	}
	rtx["disk_free_bytes"] = int64(0)
	if rec := RecommendStarter(rtx, nil); rec["status"] != "blocked" || rec["reason"] != "insufficient_disk_space" {
		t.Fatalf("expected insufficient_disk_space, got %+v", rec)
	}
	// PolyStrata accelerator filtering + decimal GB fit check.
	if accs, notes := CollectPolystrataAccelerators(map[string]any{"platform": "Darwin", "apple_silicon": false}); len(accs) != 0 || !slices.Contains(notes, "apple_silicon_required") {
		t.Fatalf("expected apple_silicon_required: %v %v", accs, notes)
	}
	vram8 := 8 * GIB
	flint := map[string]any{"arena_bytes": int64(18_810_000_000), "vram_beside_gib": 4.0}
	needGB := polyRAMNeedGB(flint, &vram8)
	if got := PolystrataFitLevel("cuda", "strata-poly", 30*GIB, nil, int64(needGB*1e9), 200*GIB, 30*GIB, nil, &vram8, 7*GIB, 4.0, &needGB); got != "fits" {
		t.Fatalf("30 GiB RAM fit = %q, want fits", got)
	}
	if got := PolystrataFitLevel("cuda", "strata-poly", 24*GIB, nil, int64(needGB*1e9), 200*GIB, 30*GIB, nil, &vram8, 7*GIB, 4.0, &needGB); got != "tight" {
		t.Fatalf("24 GiB RAM fit = %q, want tight", got)
	}
}

func TestSplashHardwareSupportAndProcessInterference(t *testing.T) {
	if aiRuntimeByName["splash"] != "Splash" {
		t.Fatalf("aiRuntimeByName[splash] = %q, want Splash", aiRuntimeByName["splash"])
	}

	// M5 Pro on macOS 26.4 -> supported.
	if reason, ok := CheckEngineHardwareSupport("splash", darwinM5Pro64G()); !ok || reason != "" {
		t.Fatalf("expected M5 Pro / macOS 26.4 supported, got reason=%q ok=%v", reason, ok)
	}

	// M2 on macOS 26.4 -> apple_silicon_gen_unsupported.
	m2 := darwinM5Pro64G()
	m2["cpu_model"] = "Apple M2 Max"
	m2["gpu"] = map[string]any{"devices": []map[string]any{{"name": "Apple M2 Max", "vendor": "apple", "metal_supported": true}}}
	if reason, ok := CheckEngineHardwareSupport("splash", m2); ok || reason != "apple_silicon_gen_unsupported" {
		t.Fatalf("expected M2 apple_silicon_gen_unsupported, got reason=%q ok=%v", reason, ok)
	}

	// M3 on macOS 26.3 -> macos_version_unsupported.
	oldOS := darwinM5Pro64G()
	oldOS["os_version"] = "26.3"
	if reason, ok := CheckEngineHardwareSupport("splash", oldOS); ok || reason != "macos_version_unsupported" {
		t.Fatalf("expected macOS 26.3 macos_version_unsupported, got reason=%q ok=%v", reason, ok)
	}

	// Windows RTX 5090 -> apple_silicon_required.
	if reason, ok := CheckEngineHardwareSupport("splash", windowsRTX5090()); ok || reason != "apple_silicon_required" {
		t.Fatalf("expected Windows apple_silicon_required, got reason=%q ok=%v", reason, ok)
	}
}
