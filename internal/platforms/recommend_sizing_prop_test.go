package platforms

import (
	"math"
	"slices"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/catalog"
)

func propRecommendStartupBytes(model map[string]any, size, ctxSize int64) int64 {
	arch := catalog.ModelKVArch{
		BlockCount:         asInt64Default(model["block_count"], 0),
		KVHeadCount:        asInt64Default(model["head_count_kv"], 0),
		HeadDim:            asInt64Default(model["head_dim"], 0),
		KVElementsPerToken: asInt64Default(model["kv_elements_per_token"], 0),
	}
	if _, _, totalGB, ok := catalog.EstimateModelMemoryWithArch(size, ctxSize, 1.0, arch); ok {
		return max(size, int64(totalGB*float64(GIB)))
	}
	return max(size, 256*MIB)
}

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
			"platforms":       map[string][]string{"Linux": {backend}},
		}
		needGB := polyRAMNeedGB(model, &vram)
		acc := AcceleratorCandidate{
			Backend: backend,
			GPU:     map[string]any{"vendor": "nvidia", "name": "TestGPU", "vram_bytes": vram},
		}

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
			fitting, rejects := evaluatePolystrata(nil, []map[string]any{model}, []AcceleratorCandidate{acc}, hw)
			if len(fitting) != 1 || len(rejects) != 0 {
				rt.Fatalf("decimal GB admission band rejected: ram=%d needGB=%.4f tol=%.1f fitting=%d rejects=%v",
					bandRAM, needGB, polyRAMToleranceGB, len(fitting), rejects)
			}
		}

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
			fitting, rejects := evaluatePolystrata(nil, []map[string]any{model}, []AcceleratorCandidate{acc}, hw)
			if len(fitting) != 1 || len(rejects) != 0 {
				rt.Fatalf("[needGB*1e9, needGB*GIB) rejected: ram=%d needGB=%.4f fitting=%d rejects=%v",
					bandRAM, needGB, len(fitting), rejects)
			}
		}

		belowRAM := int64(math.Floor((needGB-polyRAMToleranceGB)*1e9)) - 1024
		if belowRAM > 0 {
			hw := catalog.HardwareProfile{
				Platform:      "Linux",
				Backend:       backend,
				VRAMBytes:     vram,
				RAMTotalBytes: belowRAM,
				DiskFreeBytes: &diskFree,
			}
			fitting, rejects := evaluatePolystrata(nil, []map[string]any{model}, []AcceleratorCandidate{acc}, hw)
			if len(fitting) != 0 || !slices.Contains(rejects, "insufficient_ram") {
				rt.Fatalf("below threshold ram=%d needGB=%.4f got fitting=%d rejects=%v, want insufficient_ram",
					belowRAM, needGB, len(fitting), rejects)
			}
		}

		estRAM := int64(needGB * 1e9)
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

		r1 := rapid.Int64Range(1*GIB, 600*GIB).Draw(rt, "r1")
		r2 := rapid.Int64Range(r1, 600*GIB).Draw(rt, "r2")
		f1 := PolystrataFitLevel(backend, "strata-poly", r1, &ramAvail, estRAM, diskFree, needDisk, nil, &vram, minVRAM, besideGiB, &needGB)
		f2 := PolystrataFitLevel(backend, "strata-poly", r2, &ramAvail, estRAM, diskFree, needDisk, nil, &vram, minVRAM, besideGiB, &needGB)
		if fitRank(f2) < fitRank(f1) {
			rt.Fatalf("PolystrataFitLevel non-monotonic: r1=%d->%s, r2=%d->%s", r1, f1, r2, f2)
		}
	})
}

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

		m1 := PolystrataModelDiskBytes(entry1, sys, hasGGUFPath, avx512)
		tot1 := PolystrataTotalDiskBytes(entry1, sys, hasGGUFPath, avx512, runtimeBytes)
		if tot1 != m1+runtimeBytes {
			rt.Fatalf("PolystrataTotalDiskBytes=%d != model(%d)+runtime(%d)", tot1, m1, runtimeBytes)
		}

		if hasGGUFPath && m1 < GGUFWorkDiskBytes {
			rt.Fatalf("hasGGUFPath=true model disk %d < GGUFWorkDiskBytes %d", m1, GGUFWorkDiskBytes)
		}

		m2 := PolystrataModelDiskBytes(entry2, sys, hasGGUFPath, avx512)
		if m2 < m1 {
			rt.Fatalf("non-monotonic disk sizing: m1=%d > m2=%d", m1, m2)
		}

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

		if !hasGGUFPath {
			explicitMin := rapid.Int64Range(1*GIB, 200*GIB).Draw(rt, "explicitMin")
			entry1["min_disk_bytes"] = explicitMin
			if got := PolystrataModelDiskBytes(entry1, sys, false, avx512); got != explicitMin {
				rt.Fatalf("explicit min_disk_bytes=%d ignored, got %d", explicitMin, got)
			}
		}
	})
}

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
		startup := propRecommendStartupBytes(model, size, 8192)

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

		rec1 := RecommendWithContext(makeHW(avail1), []map[string]any{model}, modelLoaded, 8192)
		rec2 := RecommendWithContext(makeHW(avail2), []map[string]any{model}, modelLoaded, 8192)
		c1 := rec1["candidates"].([]map[string]any)[0]
		c2 := rec2["candidates"].([]map[string]any)[0]

		res1 := asInt64Default(c1["min_available_memory_bytes"], -1)
		res2 := asInt64Default(c2["min_available_memory_bytes"], -1)

		if res1 < MinAvailableMemoryBytes || res1 > 8*GIB {
			rt.Fatalf("res1=%d outside [256MiB, 8GiB] for avail1=%d startup=%d", res1, avail1, startup)
		}
		if res2 < MinAvailableMemoryBytes || res2 > 8*GIB {
			rt.Fatalf("res2=%d outside [256MiB, 8GiB] for avail2=%d startup=%d", res2, avail2, startup)
		}

		if avail1 >= startup+MinAvailableMemoryBytes {
			if rec1["status"] != "recommended" || c1["mode"] == "blocked" {
				rt.Fatalf("avail=%d >= startup(%d)+256MiB wrongly blocked: rec=%+v", avail1, startup, rec1)
			}
		}

		if res2 < res1 {
			rt.Fatalf("reserve non-monotonic: avail1=%d->%d > avail2=%d->%d", avail1, res1, avail2, res2)
		}

		recAuto := RecommendWithContext(makeHW(avail1), []map[string]any{model}, modelLoaded, 0)
		cAuto := recAuto["candidates"].([]map[string]any)[0]
		resAuto := asInt64Default(cAuto["min_available_memory_bytes"], -1)
		if resAuto < MinAvailableMemoryBytes || resAuto > 8*GIB {
			rt.Fatalf("auto-ctx res=%d outside [256MiB, 8GiB] for avail1=%d", resAuto, avail1)
		}
		if avail1 >= startup+MinAvailableMemoryBytes {
			if recAuto["status"] != "recommended" || cAuto["mode"] == "blocked" {
				rt.Fatalf("auto-ctx avail=%d >= startup(%d)+256MiB wrongly blocked: rec=%+v", avail1, startup, recAuto)
			}
		}
	})
}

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

		s11 := propRecommendStartupBytes(model, size1, ctx1)
		s12 := propRecommendStartupBytes(model, size1, ctx2)
		s21 := propRecommendStartupBytes(model, size2, ctx1)
		if s11 < size1 || s21 < size2 {
			rt.Fatalf("startup estimate below model size: s11=%d size1=%d s21=%d size2=%d", s11, size1, s21, size2)
		}
		if s12 < s11 {
			rt.Fatalf("startup estimate non-monotonic in ctx: ctx1=%d->%d > ctx2=%d->%d", ctx1, s11, ctx2, s12)
		}
		if s21 < s11 {
			rt.Fatalf("startup estimate non-monotonic in size: size1=%d->%d > size2=%d->%d", size1, s11, size2, s12)
		}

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

		hwTight := map[string]any{
			"platform":               "Linux",
			"logical_cpus":           int64(8),
			"memory_available_bytes": s12 + MinAvailableMemoryBytes,
			"disk_free_bytes":        int64(100) * GIB,
			"gpu":                    map[string]any{"devices": []map[string]any{}},
		}
		recTight := RecommendWithContext(hwTight, []map[string]any{model}, false, ctx2)
		if recTight["status"] != "recommended" {
			rt.Fatalf("avail=startup(%d)+256MiB should recommend, got %+v", s12, recTight)
		}
		hwUnder := map[string]any{
			"platform":               "Linux",
			"logical_cpus":           int64(8),
			"memory_available_bytes": s12 + MinAvailableMemoryBytes - 1,
			"disk_free_bytes":        int64(100) * GIB,
			"gpu":                    map[string]any{"devices": []map[string]any{}},
		}
		recUnder := RecommendWithContext(hwUnder, []map[string]any{model}, false, ctx2)
		if recUnder["status"] != "blocked" {
			rt.Fatalf("avail=startup(%d)+256MiB-1 should block, got %+v", s12, recUnder)
		}
	})
}
