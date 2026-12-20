package platforms

import (
	"math"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/catalog"
)

// Bug ID: INF-696-platforms-02
// Property: polystrata_ram_fit_uses_decimal_gb_and_is_monotonic
func TestPropPolystrataRAMFitDecimalGBAndMonotonicity(t *testing.T) {
	fitRank := func(level string) int {
		if level == "fits" {
			return 2
		}
		return 1
	}

	rapid.Check(t, func(rt *rapid.T) {
		backend := rapid.SampledFrom([]string{"cuda", "hip"}).Draw(rt, "backend")
		arenaGB := rapid.Float64Range(20, 400).Draw(rt, "arenaGB")
		besideGiB := float64(12)
		vram := int64(24) * GIB
		minVRAM := int64(12) * GIB
		diskFree := int64(500) * GIB

		model := map[string]any{
			"id":              "poly-test",
			"title":           "Poly Test",
			"family":          "qwen",
			"size":            "32b",
			"engine_core":     "strata-poly",
			"model_format":    "strata_pack",
			"arena_bytes":     int64(arenaGB * 1e9),
			"download_bytes":  int64(10 * GIB),
			"min_vram_bytes":  minVRAM,
			"vram_beside_gib": besideGiB,
		}
		needGB := polyRAMNeedGB(model, &vram)
		acc := AcceleratorCandidate{
			Backend: backend,
			GPU:     map[string]any{"vendor": "nvidia", "name": "TestGPU", "vram_bytes": vram},
		}

		// 1. GiB-vs-GB admission band: [ceil((needGB - tol)*1e9), floor((needGB - tol)*GIB))
		// and [ceil(needGB*1e9), floor(needGB*GIB)) MUST pass RAM admission!
		minAdmitBytes := int64(math.Ceil((needGB - polyRAMToleranceGB) * 1e9))
		for float64(minAdmitBytes)/1e9 < needGB-polyRAMToleranceGB {
			minAdmitBytes++
		}
		oldGiBMin := int64(math.Floor((needGB - polyRAMToleranceGB) * float64(GIB)))
		if oldGiBMin > minAdmitBytes {
			bandRAM := rapid.Int64Range(minAdmitBytes, oldGiBMin).Draw(rt, "admitBandRAM")
			hw := catalog.HardwareProfile{
				Platform:      "Linux",
				Backend:       backend,
				VRAMBytes:     vram,
				RAMTotalBytes: bandRAM,
				DiskFreeBytes: &diskFree,
			}
			item, reason := polystrataStarterItem(model, hw, acc, nil)
			if reason != "" || item == nil {
				rt.Fatalf("decimal GB admission band rejected: ram=%d needGB=%.4f tol=%.1f reason=%q",
					bandRAM, needGB, polyRAMToleranceGB, reason)
			}
		}

		// Also check [ceil(needGB*1e9), floor(needGB*GIB)) specifically.
		exactGBMin := int64(math.Ceil(needGB * 1e9))
		for float64(exactGBMin)/1e9 < needGB {
			exactGBMin++
		}
		exactGiBMax := int64(math.Floor(needGB * float64(GIB)))
		if exactGiBMax > exactGBMin {
			bandRAM := rapid.Int64Range(exactGBMin, exactGiBMax).Draw(rt, "exactBandRAM")
			hw := catalog.HardwareProfile{
				Platform:      "Linux",
				Backend:       backend,
				VRAMBytes:     vram,
				RAMTotalBytes: bandRAM,
				DiskFreeBytes: &diskFree,
			}
			item, reason := polystrataStarterItem(model, hw, acc, nil)
			if reason != "" || item == nil {
				rt.Fatalf("[needGB*1e9, needGB*GIB) rejected: ram=%d needGB=%.4f reason=%q", bandRAM, needGB, reason)
			}
		}

		// Below decimal threshold must reject with insufficient_ram.
		belowRAM := int64(math.Floor((needGB-polyRAMToleranceGB)*1e9)) - 1024
		if belowRAM > 0 {
			hw := catalog.HardwareProfile{
				Platform:      "Linux",
				Backend:       backend,
				VRAMBytes:     vram,
				RAMTotalBytes: belowRAM,
				DiskFreeBytes: &diskFree,
			}
			if _, reason := polystrataStarterItem(model, hw, acc, nil); reason != "insufficient_ram" {
				rt.Fatalf("below threshold ram=%d needGB=%.4f got reason=%q, want insufficient_ram", belowRAM, needGB, reason)
			}
		}

		// 2. PolystrataFitLevel tight threshold triggers iff RAMTotalBytes/1e9 < needGB+2.0
		// (when VRAM, disk, and RAMAvailable are ample), and is monotonically non-decreasing.
		estRAM := estimatedRAMBytes(model, backend, &vram)
		needDisk := int64(20) * GIB
		ramAvail := int64(500) * GIB
		tightBorder := (needGB + 2.0) * 1e9
		ramLow := int64(math.Floor(tightBorder)) - rapid.Int64Range(1024, 1_000_000).Draw(rt, "deltaLow")
		ramHigh := int64(math.Ceil(tightBorder)) + rapid.Int64Range(1024, 1_000_000).Draw(rt, "deltaHigh")

		lvlLow := PolystrataFitLevel(backend, "strata-poly", ramLow, &ramAvail, estRAM, diskFree, needDisk, nil, &vram, minVRAM, besideGiB, &needGB)
		lvlHigh := PolystrataFitLevel(backend, "strata-poly", ramHigh, &ramAvail, estRAM, diskFree, needDisk, nil, &vram, minVRAM, besideGiB, &needGB)
		if lvlLow != "tight" {
			rt.Fatalf("ramLow=%d (< %.0f) got fit=%q, want tight", ramLow, tightBorder, lvlLow)
		}
		if lvlHigh != "fits" {
			rt.Fatalf("ramHigh=%d (>= %.0f) got fit=%q, want fits", ramHigh, tightBorder, lvlHigh)
		}

		// Check arbitrary ordered pair (r1 <= r2) for monotonicity.
		r1 := rapid.Int64Range(1*GIB, 600*GIB).Draw(rt, "r1")
		r2 := rapid.Int64Range(r1, 600*GIB).Draw(rt, "r2")
		f1 := PolystrataFitLevel(backend, "strata-poly", r1, &ramAvail, estRAM, diskFree, needDisk, nil, &vram, minVRAM, besideGiB, &needGB)
		f2 := PolystrataFitLevel(backend, "strata-poly", r2, &ramAvail, estRAM, diskFree, needDisk, nil, &vram, minVRAM, besideGiB, &needGB)
		if fitRank(f2) < fitRank(f1) {
			rt.Fatalf("PolystrataFitLevel non-monotonic: r1=%d->%s, r2=%d->%s", r1, f1, r2, f2)
		}
	})
}

// Bug ID: INF-CORE-ba472387-01
// Property: polystrata_disk_sizing_monotonicity_and_total_additivity
func TestPropPolystrataDiskSizingMonotonicityAndAdditivity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		format := rapid.SampledFrom([]string{"strata_pack", "gguf"}).Draw(rt, "format")
		sys := rapid.SampledFrom([]string{"Darwin", "Linux", "Windows"}).Draw(rt, "system")
		hasGGUFPath := rapid.Bool().Draw(rt, "hasGGUFPath")
		avxKind := rapid.SampledFrom([]string{"nil", "false", "true"}).Draw(rt, "avxKind")
		var avx512 *bool
		switch avxKind {
		case "false":
			v := false
			avx512 = &v
		case "true":
			v := true
			avx512 = &v
		}

		dl1 := rapid.Int64Range(0, 100*GIB).Draw(rt, "dl1")
		dl2 := rapid.Int64Range(dl1, 100*GIB).Draw(rt, "dl2")
		arena1 := rapid.Int64Range(0, 100*GIB).Draw(rt, "arena1")
		arena2 := rapid.Int64Range(arena1, 100*GIB).Draw(rt, "arena2")
		macPack1 := rapid.Int64Range(0, 100*GIB).Draw(rt, "macPack1")
		macPack2 := rapid.Int64Range(macPack1, 100*GIB).Draw(rt, "macPack2")
		conv1 := rapid.Int64Range(0, 100*GIB).Draw(rt, "conv1")
		conv2 := rapid.Int64Range(conv1, 100*GIB).Draw(rt, "conv2")
		draft1 := rapid.Int64Range(0, 10*GIB).Draw(rt, "draft1")
		draft2 := rapid.Int64Range(draft1, 10*GIB).Draw(rt, "draft2")
		runtimeBytes := rapid.Int64Range(0, 10*GIB).Draw(rt, "runtimeBytes")

		entry1 := map[string]any{
			"model_format":            format,
			"download_bytes":          dl1,
			"arena_bytes":             arena1,
			"mac_pack_bytes":          macPack1,
			"avx512_conversion_bytes": conv1,
			"gguf_sources":            map[string]any{"draft_bytes": draft1},
		}
		entry2 := map[string]any{
			"model_format":            format,
			"download_bytes":          dl2,
			"arena_bytes":             arena2,
			"mac_pack_bytes":          macPack2,
			"avx512_conversion_bytes": conv2,
			"gguf_sources":            map[string]any{"draft_bytes": draft2},
		}

		// 1. Exact total additivity.
		m1 := PolystrataModelDiskBytes(entry1, sys, hasGGUFPath, avx512)
		tot1 := PolystrataTotalDiskBytes(entry1, sys, hasGGUFPath, avx512, runtimeBytes)
		if tot1 != m1+runtimeBytes {
			rt.Fatalf("PolystrataTotalDiskBytes=%d != model(%d)+runtime(%d)", tot1, m1, runtimeBytes)
		}

		// 2. hasGGUFPath floor >= GGUFWorkDiskBytes.
		if hasGGUFPath && m1 < GGUFWorkDiskBytes {
			rt.Fatalf("hasGGUFPath=true model disk %d < GGUFWorkDiskBytes %d", m1, GGUFWorkDiskBytes)
		}

		// 3. Monotonicity across download, pack/arena, avx512 conversion, and draft bytes.
		m2 := PolystrataModelDiskBytes(entry2, sys, hasGGUFPath, avx512)
		if m2 < m1 {
			rt.Fatalf("non-monotonic disk sizing: m1=%d > m2=%d", m1, m2)
		}

		// 4. On non-Darwin strata_pack entries, avx512=true >= avx512=false and nil.
		if sys != "Darwin" && format == "strata_pack" {
			tVal, fVal := true, false
			pTrue := strataPackBytes(entry1, sys, &tVal)
			pFalse := strataPackBytes(entry1, sys, &fVal)
			pNil := strataPackBytes(entry1, sys, nil)
			if pTrue < pFalse || pTrue < pNil {
				rt.Fatalf("strataPackBytes avx512=true (%d) < false (%d) or nil (%d)", pTrue, pFalse, pNil)
			}
			dTrue := PolystrataModelDiskBytes(entry1, sys, hasGGUFPath, &tVal)
			dFalse := PolystrataModelDiskBytes(entry1, sys, hasGGUFPath, &fVal)
			if dTrue < dFalse {
				rt.Fatalf("PolystrataModelDiskBytes avx512=true (%d) < false (%d)", dTrue, dFalse)
			}
		}

		// Explicit min_disk_bytes overrides when hasGGUFPath == false.
		if !hasGGUFPath {
			explicitMin := rapid.Int64Range(1*GIB, 200*GIB).Draw(rt, "explicitMin")
			entry1["min_disk_bytes"] = explicitMin
			if got := PolystrataModelDiskBytes(entry1, sys, false, avx512); got != explicitMin {
				rt.Fatalf("explicit min_disk_bytes=%d ignored, got %d", explicitMin, got)
			}
		}
	})
}

// Bug ID: INF-CORE-c0f29f31-01
// Property: device_recommend_min_available_memory_256mib_floor
func TestPropDeviceRecommendMinAvailableMemory256MiBFloor(t *testing.T) {
	if MinAvailableMemoryBytes != 256*MIB {
		t.Fatalf("MinAvailableMemoryBytes = %d, want %d (256 MiB)", MinAvailableMemoryBytes, 256*MIB)
	}

	rapid.Check(t, func(rt *rapid.T) {
		size := rapid.Int64Range(64*MIB, 8*GIB).Draw(rt, "modelSize")
		modelLoaded := rapid.Bool().Draw(rt, "modelLoaded")
		platform := rapid.SampledFrom([]string{"Darwin", "Linux", "Windows"}).Draw(rt, "platform")

		model := map[string]any{
			"path":                    "/models/m.gguf",
			"name":                    "m",
			"status":                  "available",
			"chat_template_available": true,
			"size_bytes":              size,
			"context_length":          int64(8192),
		}
		startup := estimateRecommendStartupBytes(model, size, 8192)

		// Draw avail1 <= avail2, emphasizing the critical [startup+256MiB, startup+1GiB) band.
		bandMode := rapid.SampledFrom([]string{"critical_256m_to_1g", "general"}).Draw(rt, "bandMode")
		var avail1, avail2 int64
		if bandMode == "critical_256m_to_1g" {
			avail1 = rapid.Int64Range(startup+MinAvailableMemoryBytes, startup+GIB-1).Draw(rt, "availBand")
			avail2 = rapid.Int64Range(avail1, startup+16*GIB).Draw(rt, "availHigh")
		} else {
			avail1 = rapid.Int64Range(0, 64*GIB).Draw(rt, "avail1")
			avail2 = rapid.Int64Range(avail1, 64*GIB).Draw(rt, "avail2")
		}

		makeHW := func(avail int64) map[string]any {
			return map[string]any{
				"platform":               platform,
				"apple_silicon":          platform == "Darwin",
				"logical_cpus":           int64(8),
				"memory_available_bytes": avail,
				"disk_free_bytes":        int64(20) * GIB,
				"gpu":                    map[string]any{"devices": []map[string]any{}},
			}
		}

		rec1 := RecommendWithContext(makeHW(avail1), []map[string]any{model}, modelLoaded, 0)
		rec2 := RecommendWithContext(makeHW(avail2), []map[string]any{model}, modelLoaded, 0)
		c1 := rec1["candidates"].([]map[string]any)[0]
		c2 := rec2["candidates"].([]map[string]any)[0]

		res1 := asInt64Default(c1["min_available_memory_bytes"], -1)
		res2 := asInt64Default(c2["min_available_memory_bytes"], -1)

		// 1. Clamp bounds [256 MiB, 8 GiB].
		if res1 < MinAvailableMemoryBytes || res1 > 8*GIB {
			rt.Fatalf("res1=%d outside [256MiB, 8GiB] for avail1=%d startup=%d", res1, avail1, startup)
		}
		if res2 < MinAvailableMemoryBytes || res2 > 8*GIB {
			rt.Fatalf("res2=%d outside [256MiB, 8GiB] for avail2=%d startup=%d", res2, avail2, startup)
		}

		// 2. When avail >= startup + 256 MiB (including < startup + 1 GiB), candidate is recommended.
		if avail1 >= startup+MinAvailableMemoryBytes {
			if rec1["status"] != "recommended" || c1["mode"] == "blocked" {
				rt.Fatalf("avail=%d >= startup(%d)+256MiB wrongly blocked: rec=%+v", avail1, startup, rec1)
			}
		}

		// 3. Monotonicity of min_available_memory_bytes in available host memory.
		if res2 < res1 {
			rt.Fatalf("reserve non-monotonic: avail1=%d->%d > avail2=%d->%d", avail1, res1, avail2, res2)
		}
	})
}

// Bug ID: INF-CORE-99da7568-01
// Property: model_aware_startup_memory_monotonicity_and_context_check
func TestPropModelAwareStartupMemoryMonotonicity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		size1 := rapid.Int64Range(128*MIB, 16*GIB).Draw(rt, "size1")
		size2 := rapid.Int64Range(size1, 32*GIB).Draw(rt, "size2")
		bc := rapid.Int64Range(4, 64).Draw(rt, "blockCount")
		kvHeads := rapid.Int64Range(1, 16).Draw(rt, "kvHeads")
		headDim := rapid.SampledFrom([]int64{64, 128, 256}).Draw(rt, "headDim")
		useElems := rapid.Bool().Draw(rt, "useElems")

		model := map[string]any{
			"path":                    "/models/m.gguf",
			"name":                    "m",
			"status":                  "available",
			"chat_template_available": true,
			"size_bytes":              size1,
			"context_length":          rapid.Int64Range(2048, 131072).Draw(rt, "ctxLen"),
			"block_count":             bc,
			"head_count_kv":           kvHeads,
			"head_dim":                headDim,
		}
		if useElems {
			model["kv_elements_per_token"] = bc * kvHeads * 2 * headDim
		}

		ctx1 := rapid.Int64Range(512, 131072).Draw(rt, "ctx1")
		ctx2 := rapid.Int64Range(ctx1, 262144).Draw(rt, "ctx2")

		// 1. Lower bound >= size and monotonicity in both size and ctx.
		s11 := estimateRecommendStartupBytes(model, size1, ctx1)
		s12 := estimateRecommendStartupBytes(model, size1, ctx2)
		s21 := estimateRecommendStartupBytes(model, size2, ctx1)
		if s11 < size1 || s21 < size2 {
			rt.Fatalf("startup estimate below model size: s11=%d size1=%d s21=%d size2=%d", s11, size1, s21, size2)
		}
		if s12 < s11 {
			rt.Fatalf("startup estimate non-monotonic in ctx: ctx1=%d->%d > ctx2=%d->%d", ctx1, s11, ctx2, s12)
		}
		if s21 < s11 {
			rt.Fatalf("startup estimate non-monotonic in size: size1=%d->%d > size2=%d->%d", size1, s11, size2, s21)
		}

		// 2. When targetContext > 0, RecommendWithContext yields
		// estimated_gpu_memory_bytes >= estimated_startup_memory_bytes and context_size == targetContext.
		hw := map[string]any{
			"platform":               "Linux",
			"logical_cpus":           int64(8),
			"memory_available_bytes": int64(128) * GIB,
			"disk_free_bytes":        int64(100) * GIB,
			"gpu":                    map[string]any{"devices": []map[string]any{}},
		}
		rec := RecommendWithContext(hw, []map[string]any{model}, false, ctx2)
		cand := rec["candidates"].([]map[string]any)[0]
		if asInt64Default(cand["context_size"], -1) != ctx2 {
			rt.Fatalf("candidate context_size=%v, want %d", cand["context_size"], ctx2)
		}
		gpuEst := asInt64Default(cand["estimated_gpu_memory_bytes"], -1)
		if gpuEst < s12 {
			rt.Fatalf("estimated_gpu_memory_bytes=%d < startup=%d at targetContext=%d", gpuEst, s12, ctx2)
		}
	})
}
