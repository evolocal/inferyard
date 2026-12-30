package catalog

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestPropLongContextQualityAndWindow(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		total := rapid.IntRange(20, 120).Draw(t, "total")
		lowPassed := rapid.IntRange(0, (total-1)/2).Draw(t, "lowPassed")
		minQual := (total + 1) / 2
		highPassed := rapid.IntRange(min(total, minQual+TieQuestions+2), total).Draw(t, "highPassed")
		midMax := highPassed - TieQuestions - 1
		if midMax < minQual {
			t.Skip("no room for mid candidate outside tie window")
		}
		midPassed := rapid.IntRange(minQual, midMax).Draw(t, "midPassed")
		nearPassed := rapid.IntRange(max(minQual, highPassed-TieQuestions), highPassed).Draw(t, "nearPassed")

		slowTPS := rapid.Float64Range(10, 40).Draw(t, "slowTPS")
		fastTPS := slowTPS + rapid.Float64Range(5, 100).Draw(t, "fastDelta")
		mem := int64(8) * GiB
		longCtx := int64(LongContext)
		shortCtx := int64(8192)
		metric := "decode_tps"

		makeCand := func(passed int, tps float64, ctx int64) Candidate {
			p, tot, sp, dec, m, c := passed, total, tps, tps, mem, ctx
			rate := float64(p) / float64(tot)
			return Candidate{
				Fit: FitResult{Level: FitFits, Backend: "metal", MemUsedBytes: m},
				Evidence: &RawEvidence{
					Engine:        "llama-cpp",
					Backends:      []string{"metal"},
					Suite:         "zh-core",
					ReasoningMode: RecommendationReasoningMode,
					BundleVersion: "3.0.0",
					ScorerVersion: "phase2.v3",
					Passed:        &p,
					Total:         &tot,
					PassRate:      &rate,
					SpeedTPS:      &sp,
					SpeedMetric:   &metric,
					DecodeTPS:     &dec,
					PeakMemBytes:  &m,
					ContextSize:   &c,
					HardwareLabel: "Apple M4 Max 64GB",
				},
			}
		}

		lowCand := makeCand(lowPassed, fastTPS*2, longCtx)
		midCand := makeCand(midPassed, fastTPS, longCtx)
		highCand := makeCand(highPassed, slowTPS, longCtx)
		nearCand := makeCand(nearPassed, fastTPS, longCtx)
		shortCand := makeCand(highPassed, fastTPS, shortCtx)

		lowRank := rankCandidate(0, lowCand, "long_context")
		highRank := rankCandidate(1, highCand, "long_context")
		midRank := rankCandidate(2, midCand, "long_context")
		nearRank := rankCandidate(3, nearCand, "long_context")
		shortRank := rankCandidate(4, shortCand, "long_context")

		if lowRank.qualified {
			t.Fatalf("long_context qualified low accuracy %d/%d", lowPassed, total)
		}
		if !highRank.qualified || !midRank.qualified {
			t.Fatalf("long_context rejected qualified accuracy high=%d/%d mid=%d/%d", highPassed, total, midPassed, total)
		}
		if midRank.inWindow(highRank, "long_context") {
			t.Fatalf("mid candidate %d/%d entered tie window of %d/%d", midPassed, total, highPassed, total)
		}
		if !nearRank.inWindow(highRank, "long_context") {
			t.Fatalf("near candidate %d/%d missed tie window of %d/%d", nearPassed, total, highPassed, total)
		}
		if shortRank.inWindow(shortRank, "long_context") {
			t.Fatalf("non-atContext candidate unexpectedly entered long_context window")
		}

		orderLow := RankCandidates([]Candidate{lowCand, highCand}, "long_context")
		if orderLow[0] != 1 {
			t.Fatalf("unqualified faster candidate beat qualified candidate: order=%v", orderLow)
		}
		orderMid := RankCandidates([]Candidate{midCand, highCand}, "long_context")
		if orderMid[0] != 1 {
			t.Fatalf("outside-window faster candidate %d/%d beat %d/%d: order=%v", midPassed, total, highPassed, total, orderMid)
		}
		orderNear := RankCandidates([]Candidate{highCand, nearCand}, "long_context")
		if orderNear[0] != 1 {
			t.Fatalf("faster in-window candidate %d/%d lost to slower %d/%d: order=%v", nearPassed, total, highPassed, total, orderNear)
		}
	})
}

func TestPropFitPlatformHipRocmAndMemoryFraction(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		plat := rapid.SampledFrom([]string{"linux", "linux-amd64", "Linux-x86_64", "windows", "windows-x64", "Windows"}).Draw(t, "plat")
		inferred := inferDefaultPlatforms(plat)
		osKey := "Linux"
		if strings.HasPrefix(strings.ToLower(plat), "windows") {
			osKey = "Windows"
		}
		allowed := inferred[osKey]
		if !slices.Contains(allowed, "hip") || !slices.Contains(allowed, "rocm") {
			t.Fatalf("inferDefaultPlatforms(%q)[%s] = %v, want both hip and rocm", plat, osKey, allowed)
		}

		profBackend := rapid.SampledFrom([]string{"hip", "rocm"}).Draw(t, "profBackend")
		hwBackend := rapid.SampledFrom([]string{"hip", "rocm"}).Draw(t, "hwBackend")
		art := RawArtifact{DownloadBytes: 4 * GiB}
		prof := RawProfile{
			Engine:    "llama-cpp",
			Platforms: map[string][]string{osKey: {profBackend, "cpu"}},
		}
		hw := HardwareProfile{
			Platform:      osKey,
			Backend:       hwBackend,
			RAMTotalBytes: 64 * GiB,
			VRAMBytes:     24 * GiB,
		}
		gated, rejected := applyPlatformGate(art, prof, buildFitContext(art, prof, hw))
		if rejected != nil {
			t.Fatalf("applyPlatformGate rejected compatible %s/%s: %+v", profBackend, hwBackend, rejected)
		}
		if gated.backend != hwBackend {
			t.Fatalf("applyPlatformGate downgraded %s to %s against profile %s", hwBackend, gated.backend, profBackend)
		}

		ramGB := rapid.Int64Range(64, 512).Draw(t, "ramGB")
		ramBytes := ramGB * GiB
		maxAllowed := int64(float64(ramBytes) * HostMemoryFraction)
		oldCap := int64(float64(ramBytes) * 0.70)
		inGap := rapid.Int64Range(oldCap+1, maxAllowed).Draw(t, "inGap")
		aboveCap := maxAllowed + rapid.Int64Range(1, 4*GiB).Draw(t, "over")

		ctxIn := fitContext{system: "Darwin", backend: "metal", ramTotal: ramBytes, estMem: inGap, isHybrid: true}
		resIn := evaluateHybridFit(RawProfile{PolystrataSizing: &PolystrataSizing{MacResidentBytes: inGap}}, ctxIn)
		if resIn.Level != FitHybrid {
			t.Fatalf("Darwin hybrid fit rejected macRes=%d <= HostMemoryFraction*ram=%d: %+v", inGap, maxAllowed, resIn)
		}

		ctxOver := fitContext{system: "Darwin", backend: "metal", ramTotal: ramBytes, estMem: aboveCap, isHybrid: true}
		resOver := evaluateHybridFit(RawProfile{PolystrataSizing: &PolystrataSizing{MacResidentBytes: aboveCap}}, ctxOver)
		wantNeed := int64(float64(aboveCap) / HostMemoryFraction)
		if resOver.Level != FitIncompatible || resOver.ReasonCode != "insufficient_ram" || resOver.ReasonBytes == nil || *resOver.ReasonBytes != wantNeed {
			t.Fatalf("Darwin hybrid over-cap = %+v, want insufficient_ram need=%d", resOver, wantNeed)
		}

		tier := rapid.SampledFrom([]FitTier{FitOptimal, FitFits, FitTight, FitHybrid, FitIncompatible}).Draw(t, "tier")
		b := rapid.SampledFrom([]string{"cuda", "hip", "rocm", "metal", "cpu"}).Draw(t, "backend")
		gotVRAM := FitResult{Level: tier, Backend: b}.UsesVRAMBudget()
		wantVRAM := tier != FitHybrid && (b == "cuda" || b == "hip" || b == "rocm")
		if gotVRAM != wantVRAM {
			t.Fatalf("FitResult{%s,%s}.UsesVRAMBudget() = %v, want %v", tier, b, gotVRAM, wantVRAM)
		}
	})
}

func TestPropDefaultContextAndBudgetClamp(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		hasMax := rapid.Bool().Draw(t, "hasMax")
		modelMax := int64(0)
		if hasMax {
			modelMax = rapid.Int64Range(2048, 262144).Draw(t, "modelMax")
		}
		budget1 := rapid.Float64Range(-4, 128).Draw(t, "budget1")
		budget2 := budget1 + rapid.Float64Range(0, 128).Draw(t, "budgetDelta")
		budgetKnown := rapid.Bool().Draw(t, "budgetKnown")
		baseGB := rapid.Float64Range(1, 32).Draw(t, "baseGB")
		kvPer8K := rapid.Float64Range(0.2, 8).Draw(t, "kvPer8K")
		estFn := func(ctx int64) (float64, bool) {
			if ctx <= 0 {
				return 0, false
			}
			return baseGB + kvPer8K*(float64(ctx)/8192.0), true
		}

		sel1 := SelectDefaultContext(modelMax, budget1, budgetKnown, estFn)
		sel2 := SelectDefaultContext(modelMax, budget2, budgetKnown, estFn)
		if sel1 <= 0 || sel2 <= 0 {
			t.Fatalf("SelectDefaultContext returned non-positive: sel1=%d sel2=%d", sel1, sel2)
		}
		if modelMax > 0 && (sel1 > modelMax || sel2 > modelMax) {
			t.Fatalf("SelectDefaultContext exceeded modelMax=%d: sel1=%d sel2=%d", modelMax, sel1, sel2)
		}
		if sel1 > sel2 {
			t.Fatalf("SelectDefaultContext not monotonic in budget: b1=%.2f->%d b2=%.2f->%d", budget1, sel1, budget2, sel2)
		}
		if budgetKnown && budget1 > 0 && (modelMax <= 0 || modelMax >= MinDefaultContextPreset) && sel1 > MinDefaultContextPreset {
			est, _ := estFn(sel1)
			if est > presetMemoryLimit(sel1, budget1) {
				t.Fatalf("SelectDefaultContext=%d est=%.3f exceeded preset limit %.3f", sel1, est, presetMemoryLimit(sel1, budget1))
			}
		}

		target := rapid.Int64Range(-4096, 300000).Draw(t, "target")
		c1 := ClampContextToBudget(modelMax, target, budget1, budgetKnown, estFn)
		c2 := ClampContextToBudget(modelMax, target, budget2, budgetKnown, estFn)
		effTarget := target
		if effTarget <= 0 {
			effTarget = DefaultStandaloneContext
		}
		if modelMax > 0 && effTarget > modelMax {
			effTarget = modelMax
		}
		if c1 <= 0 || c2 <= 0 || c1 > effTarget || c2 > effTarget {
			t.Fatalf("ClampContextToBudget bounds violated: effTarget=%d c1=%d c2=%d", effTarget, c1, c2)
		}
		if modelMax > 0 && (c1 > modelMax || c2 > modelMax) {
			t.Fatalf("ClampContextToBudget exceeded modelMax=%d: c1=%d c2=%d", modelMax, c1, c2)
		}
		if budgetKnown && budget1 > 0 && c1 > c2 {
			t.Fatalf("ClampContextToBudget not monotonic: b1=%.2f->%d b2=%.2f->%d", budget1, c1, budget2, c2)
		}
		if budgetKnown && budget1 > 0 && c1 > minDefaultContextForModel(modelMax) {
			est, _ := estFn(c1)
			if est > budget1+1e-6 {
				t.Fatalf("ClampContextToBudget=%d est=%.3f exceeded budget=%.3f", c1, est, budget1)
			}
		}
	})
}

func TestPropEvidenceSchemaBuiltInEnginesIncludingSplash(t *testing.T) {
	sch, err := compiledEvidenceSchema()
	if err != nil {
		t.Fatalf("compiledEvidenceSchema: %v", err)
	}
	validEngines := []string{"splash", "llama-cpp", "mlx-lm", "vllm", "omlx", "ninfer", "strata", "strata-poly"}
	validBackends := []string{"metal", "cuda", "hip", "cpu"}

	rapid.Check(t, func(t *rapid.T) {
		eng := "splash"
		if rapid.Bool().Draw(t, "otherEngine") {
			eng = rapid.SampledFrom(validEngines).Draw(t, "engine")
		}
		backend := rapid.SampledFrom(validBackends).Draw(t, "backend")
		total := rapid.IntRange(1, 200).Draw(t, "total")
		passed := rapid.IntRange(0, total).Draw(t, "passed")
		tps := rapid.Float64Range(0.5, 500).Draw(t, "tps")
		mem := rapid.Int64Range(1, 256).Draw(t, "memGB") * GiB

		doc := map[string]any{
			"schema_version": 1,
			"definition":     "model-evidence.v1",
			"artifact_id":    "test-art-" + rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(t, "artSuffix"),
			"entries": []any{
				map[string]any{
					"engine":         eng,
					"backends":       []any{backend},
					"suite":          "zh-core",
					"bundle_version": "3.0.0",
					"scorer_version": "phase2.v3",
					"passed":         passed,
					"total":          total,
					"pass_rate":      float64(passed) / float64(total),
					"speed_tps":      tps,
					"speed_metric":   "decode_tps",
					"peak_mem_bytes": mem,
					"hardware_label": "Apple M4 Max 64GB",
				},
			},
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			t.Fatalf("marshal doc: %v", err)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var decoded any
		if err := dec.Decode(&decoded); err != nil {
			t.Fatalf("decode doc: %v", err)
		}
		if err := sch.Validate(decoded); err != nil {
			t.Fatalf("evidence schema rejected valid engine %q: %v", eng, err)
		}

		badEng := "unknown-" + rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(t, "badEng")
		doc["entries"].([]any)[0].(map[string]any)["engine"] = badEng
		badRaw, _ := json.Marshal(doc)
		decBad := json.NewDecoder(bytes.NewReader(badRaw))
		decBad.UseNumber()
		var badDecoded any
		_ = decBad.Decode(&badDecoded)
		if err := sch.Validate(badDecoded); err == nil {
			t.Fatalf("evidence schema accepted invalid engine %q", badEng)
		}
	})
}

func TestPropSpotlightDedupBaseModelGroup(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		baseCount := rapid.IntRange(2, 5).Draw(t, "baseCount")
		suffixes := []string{"mlx", "gguf", "fp8", "32k", "instruct"}
		intentPool := []string{"coding", "fast", "quality", "general"}
		tierPool := []FitTier{FitOptimal, FitFits, FitTight, FitHybrid}

		bases := make([]string, baseCount)
		for i := range baseCount {
			bases[i] = "model" + string(rune('a'+i)) + "-" + rapid.StringMatching(`[1-9]b`).Draw(t, "size")
		}
		var families []RecommendedModel
		for _, base := range bases {
			tier := rapid.SampledFrom(tierPool).Draw(t, "baseTier")
			intent := rapid.SampledFrom(intentPool).Draw(t, "baseIntent")
			families = append(families, RecommendedModel{
				ID:          base,
				Intents:     []string{intent},
				BestVariant: RecommendedVariant{ID: base + "-q4", Fit: FitResult{Level: tier}},
			})
			sibCount := rapid.IntRange(1, 3).Draw(t, "sibCount")
			for j := range sibCount {
				sibID := base + "-" + suffixes[j]
				sibTier := rapid.SampledFrom(tierPool).Draw(t, "sibTier")
				sibIntent := rapid.SampledFrom(intentPool).Draw(t, "sibIntent")
				families = append(families, RecommendedModel{
					ID:          sibID,
					Intents:     []string{sibIntent},
					BestVariant: RecommendedVariant{ID: sibID + "-q4", Fit: FitResult{Level: sibTier}},
				})
			}
		}

		spot := BuildSpotlight(families)
		if spot.Primary == nil {
			t.Fatalf("BuildSpotlight returned nil Primary for %d compatible families", len(families))
		}
		if len(spot.SidePicks) > 3 {
			t.Fatalf("BuildSpotlight returned %d side picks, max 3", len(spot.SidePicks))
		}

		knownIDs := make(map[string]bool, len(families))
		for _, f := range families {
			knownIDs[f.ID] = true
		}
		groupOf := func(id string) string {
			best := id
			for other := range knownIDs {
				if len(other) < len(best) && strings.HasPrefix(id, other+"-") {
					best = other
				}
			}
			return best
		}

		seenGroups := map[string]string{groupOf(spot.Primary.FamilyID): spot.Primary.FamilyID}
		for _, sp := range spot.SidePicks {
			g := groupOf(sp.FamilyID)
			if prev, dup := seenGroups[g]; dup {
				t.Fatalf("BuildSpotlight duplicated base group %q via %q and %q", g, prev, sp.FamilyID)
			}
			seenGroups[g] = sp.FamilyID
		}
	})
}

func TestPropCalibratedMemoryCapAndInstalledFit(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		dlGB := rapid.Int64Range(1, 64).Draw(t, "dlGB")
		dlBytes := dlGB * GiB
		baseCtx := rapid.SampledFrom([]int64{4096, 8192, 16384, 32768}).Draw(t, "baseCtx")
		targetCtx := rapid.SampledFrom([]int64{4096, 8192, 16384, 32768, 65536}).Draw(t, "targetCtx")
		baseKV := rapid.SampledFrom([]float64{0.32, 0.55, 1.0}).Draw(t, "baseKV")
		targetKV := rapid.SampledFrom([]float64{0.32, 0.55, 1.0}).Draw(t, "targetKV")

		_, _, heurBaseTotal, _ := EstimateModelWeightsAndKVGB(dlBytes, baseCtx, baseKV)
		outlierBytes := int64(math.Ceil((heurBaseTotal+0.5)*float64(GiB))) + GiB
		if _, _, _, ok := EstimateCalibratedModelMemoryGB(dlBytes, outlierBytes, baseCtx, targetCtx, baseKV, targetKV); ok {
			t.Fatalf("outlier calibratedMem=%d exceeded heuristicBase=%.2fGB yet returned ok=true", outlierBytes, heurBaseTotal)
		}

		tooSmall := rapid.Int64Range(0, dlBytes-1).Draw(t, "tooSmall")
		if _, _, _, ok := EstimateCalibratedModelMemoryGB(dlBytes, tooSmall, baseCtx, targetCtx, baseKV, targetKV); ok {
			t.Fatalf("calibratedMem=%d < downloadBytes=%d returned ok=true", tooSmall, dlBytes)
		}

		maxValid := int64(math.Floor(heurBaseTotal * float64(GiB)))
		if maxValid >= dlBytes {
			validCal := rapid.Int64Range(dlBytes, maxValid).Draw(t, "validCal")
			wGB, kvGB, totGB, ok := EstimateCalibratedModelMemoryGB(dlBytes, validCal, baseCtx, targetCtx, baseKV, targetKV)
			if !ok {
				t.Fatalf("valid calibratedMem=%d in [%d,%d] returned ok=false", validCal, dlBytes, maxValid)
			}
			minGB := roundMemoryGB(float64(dlBytes) / float64(GiB))
			if wGB < 0 || kvGB < 0 || totGB < minGB || math.Abs((wGB+kvGB)-totGB) > 0.02 {
				t.Fatalf("invalid calibrated split weights=%.2f kv=%.2f total=%.2f minGB=%.2f", wGB, kvGB, totGB, minGB)
			}
		}

		smallDisk := int64(100 << 20)
		hw := HardwareProfile{
			Platform:      "Darwin",
			Backend:       "metal",
			RAMTotalBytes: 64 * GiB,
			VRAMBytes:     48 * GiB,
			DiskFreeBytes: &smallDisk,
		}
		art := RawArtifact{ID: "art-disk", Format: "gguf", DownloadBytes: 4 * GiB}
		prof := RawProfile{Engine: "llama-cpp"}
		v := evaluateVariant(art, prof, nil, hw, "all")
		if v.HardwareFit().ReasonCode != "insufficient_disk" {
			t.Fatalf("expected insufficient_disk when uninstalled, got %+v", v.HardwareFit())
		}
		if v.HardwareFitForInstalled(true).Level == FitIncompatible {
			t.Fatalf("installed variant failed disk check: %+v", v.HardwareFitForInstalled(true))
		}
		if v.HardwareFitForInstalled(false) != v.HardwareFit() {
			t.Fatalf("uninstalled HardwareFitForInstalled diverged from HardwareFit")
		}
	})
}
