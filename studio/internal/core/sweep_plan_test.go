package core

import (
	"slices"
	"testing"
)

func TestPlanSweepExcludesOverBudgetCombos(t *testing.T) {
	const gib = int64(1 << 30)
	s, _, engine := setupMultiServiceTestEnv(t, map[string]int64{"big.gguf": 10 * gib}, appleHWJSON(16, 15))
	plan, apiErr := s.PlanSweep(SweepPlanRequest{
		Base: StandaloneStartRequest{Model: "big.gguf", Engine: engine, ContextSize: 4096},
		Axes: []SweepAxis{{Field: SweepAxisContextSize, Values: []string{"4096", "32768"}}},
	})
	if apiErr != nil || plan.Family != "llama-cpp" || len(plan.Items) != 2 {
		t.Fatalf("plan %+v err %v", plan, apiErr)
	}
	if small := plan.Items[0]; small.Status != SweepItemPending || small.EstimatedGB == nil || *small.EstimatedGB > *small.AvailableGB {
		t.Fatalf("small %+v", small)
	}
	if large := plan.Items[1]; large.Status != SweepItemExcluded || large.Reason != SweepExcludeMemoryExceeded || *large.EstimatedGB <= *large.AvailableGB {
		t.Fatalf("large %+v", large)
	}
	if _, err := s.PlanSweep(SweepPlanRequest{Base: StandaloneStartRequest{Model: "missing", Engine: engine, ContextSize: 4096}}); err == nil || err.Code != "not_found" {
		t.Fatalf("missing model: %v", err)
	}
}

func TestSweepAxesForFamilyAndLlamaUBatchExclusion(t *testing.T) {
	wantLlama := []RunParamField{
		SweepAxisContextSize, RunParamGPULayers, RunParamThreads, RunParamFlashAttn, RunParamKVCacheType,
		RunParamBatchSize, RunParamUBatchSize, RunParamSpecDraftMax,
	}
	if got := SweepAxesForFamily("llama-cpp"); !slices.Equal(got, wantLlama) {
		t.Fatalf("SweepAxesForFamily(llama-cpp) = %v, want %v", got, wantLlama)
	}
	wantMLX := []RunParamField{
		SweepAxisContextSize, RunParamMLXKVBits, RunParamMLXKVGroupSize,
		RunParamMLXQuantizedKVStart, RunParamMLXPrefillStepSize, RunParamMLXMaxKVSize,
	}
	if got := SweepAxesForFamily("mlx-lm"); !slices.Equal(got, wantMLX) {
		t.Fatalf("SweepAxesForFamily(mlx-lm) = %v, want %v", got, wantMLX)
	}

	// Swept batch_size x ubatch_size excludes ubatch > batch with ubatch_exceeds_batch.
	items, apiErr := BuildSweepItems("llama-cpp",
		StandaloneStartRequest{Model: "m.gguf", Engine: "llama.cpp", ContextSize: 8192},
		[]SweepAxis{
			{Field: RunParamBatchSize, Values: []string{"512", "1024"}},
			{Field: RunParamUBatchSize, Values: []string{"512", "1024"}},
			{Field: RunParamSpecDraftMax, Values: []string{"4"}},
		},
		nil,
	)
	if apiErr != nil || len(items) != 4 {
		t.Fatalf("BuildSweepItems llama = %+v err=%v", items, apiErr)
	}
	for _, it := range items {
		if it.Request.Formal {
			t.Fatalf("llama-cpp item must keep Formal=false: %+v", it)
		}
	}
	// Index 1: batch=512, ubatch=1024 -> excluded.
	if items[1].Status != SweepItemExcluded || items[1].Reason != SweepExcludeUBatchExceedsBatch {
		t.Fatalf("expected ubatch_exceeds_batch for b=512 ub=1024, got %+v", items[1])
	}
	for _, okIdx := range []int{0, 2, 3} {
		if items[okIdx].Status != SweepItemPending {
			t.Fatalf("item %d expected pending, got %+v", okIdx, items[okIdx])
		}
	}

	// Base ExtraArgs --batch-size 512 + swept ubatch_size=1024 is also caught.
	baseItems, apiErr := BuildSweepItems("llama-cpp",
		StandaloneStartRequest{Model: "m.gguf", Engine: "llama.cpp", ContextSize: 8192, ExtraArgs: []string{"--batch-size", "512"}},
		[]SweepAxis{{Field: RunParamUBatchSize, Values: []string{"256", "1024"}}},
		nil,
	)
	if apiErr != nil || baseItems[0].Status != SweepItemPending || baseItems[1].Reason != SweepExcludeUBatchExceedsBatch {
		t.Fatalf("base -b + swept -ub unexpected: %+v err=%v", baseItems, apiErr)
	}
}

func TestSweepMLXKVBitsOffBaselineFormalAndExclusions(t *testing.T) {
	ctx128K := int64(131072)
	// 1. mlx_kv_bits="off" clears base --kv-bits and sets Formal=true.
	items, apiErr := BuildSweepItems("mlx-lm",
		StandaloneStartRequest{Model: "qwen-mlx", Engine: "mlx-lm", ContextSize: 8192, ExtraArgs: []string{"--kv-bits", "8"}},
		[]SweepAxis{{Field: RunParamMLXKVBits, Values: []string{"off", "8", "4"}}},
		&ctx128K,
	)
	if apiErr != nil || len(items) != 3 {
		t.Fatalf("BuildSweepItems mlx kv_bits = %+v err=%v", items, apiErr)
	}
	for _, it := range items {
		if !it.Request.Formal {
			t.Fatalf("mlx-lm item must set Formal=true: %+v", it)
		}
	}
	if items[0].Status != SweepItemPending || slices.Contains(items[0].Request.ExtraArgs, "--kv-bits") || items[0].Params.MLXKVBits != "" {
		t.Fatalf("mlx_kv_bits=off must clear --kv-bits: %+v", items[0])
	}
	if !slices.Equal(items[1].Request.ExtraArgs, []string{"--kv-bits", "8"}) || !slices.Equal(items[2].Request.ExtraArgs, []string{"--kv-bits", "4"}) {
		t.Fatalf("unexpected quantized kv_bits args: %v / %v", items[1].Request.ExtraArgs, items[2].Request.ExtraArgs)
	}

	// 2. mlx_context_limit intercepts > 32768 even when model limit is 131072.
	ctxItems, apiErr := BuildSweepItems("mlx-lm",
		StandaloneStartRequest{Model: "qwen-mlx", Engine: "mlx-lm", ContextSize: 8192},
		[]SweepAxis{{Field: SweepAxisContextSize, Values: []string{"32768", "65536"}}},
		&ctx128K,
	)
	if apiErr != nil || ctxItems[0].Status != SweepItemPending || ctxItems[1].Status != SweepItemExcluded || ctxItems[1].Reason != SweepExcludeMLXContextLimit {
		t.Fatalf("mlx_context_limit check failed: %+v err=%v", ctxItems, apiErr)
	}

	// 3. mlx_kv_requires_bits excludes kv-group-size / quantized-kv-start when kv-bits is off/absent.
	depItems, apiErr := BuildSweepItems("mlx-lm",
		StandaloneStartRequest{Model: "qwen-mlx", Engine: "mlx-lm", ContextSize: 8192},
		[]SweepAxis{
			{Field: RunParamMLXKVBits, Values: []string{"off", "8"}},
			{Field: RunParamMLXKVGroupSize, Values: []string{"64"}},
		},
		&ctx128K,
	)
	if apiErr != nil || depItems[0].Status != SweepItemExcluded || depItems[0].Reason != SweepExcludeMLXKVRequiresBits || depItems[1].Status != SweepItemPending {
		t.Fatalf("mlx_kv_requires_bits (group-size) failed: %+v err=%v", depItems, apiErr)
	}
	startItems, apiErr := BuildSweepItems("mlx-lm",
		StandaloneStartRequest{Model: "qwen-mlx", Engine: "mlx-lm", ContextSize: 8192},
		[]SweepAxis{{Field: RunParamMLXQuantizedKVStart, Values: []string{"0"}}},
		&ctx128K,
	)
	if apiErr != nil || startItems[0].Status != SweepItemExcluded || startItems[0].Reason != SweepExcludeMLXKVRequiresBits {
		t.Fatalf("mlx_kv_requires_bits (quantized-kv-start=0) failed: %+v err=%v", startItems, apiErr)
	}

	// 4. mlx_kv_max_conflict excludes --kv-bits + --max-kv-size, while off + --max-kv-size stays pending.
	maxItems, apiErr := BuildSweepItems("mlx-lm",
		StandaloneStartRequest{Model: "qwen-mlx", Engine: "mlx-lm", ContextSize: 8192},
		[]SweepAxis{
			{Field: RunParamMLXKVBits, Values: []string{"off", "4"}},
			{Field: RunParamMLXMaxKVSize, Values: []string{"4096"}},
		},
		&ctx128K,
	)
	if apiErr != nil || maxItems[0].Status != SweepItemPending || maxItems[1].Status != SweepItemExcluded || maxItems[1].Reason != SweepExcludeMLXKVMaxConflict {
		t.Fatalf("mlx_kv_max_conflict failed: %+v err=%v", maxItems, apiErr)
	}

	// 5. BuildSweepCombos sets Formal=true for mlx-lm and excludes ctx > 32768 with mlx_context_limit.
	engines := []EngineAsset{{Name: "mlx-lm", Family: "mlx-lm"}, {Name: "llama.cpp", Family: "llama-cpp"}}
	models := []ModelAsset{
		{Name: "qwen-mlx", Format: "directory", QuantFormat: "mlx", ContextLength: &ctx128K},
		{Name: "qwen.gguf", Format: "gguf", ContextLength: &ctx128K},
	}
	combo32 := BuildSweepCombos(SweepComboRequest{ContextSize: 32768}, engines, models)
	if !combo32.Items[0].Request.Formal || combo32.Items[0].Status != SweepItemPending {
		t.Fatalf("combo mlx-lm 32K unexpected: %+v", combo32.Items[0])
	}
	if combo32.Items[3].Request.Formal || combo32.Items[3].Status != SweepItemPending {
		t.Fatalf("combo llama-cpp 32K unexpected: %+v", combo32.Items[3])
	}
	combo64 := BuildSweepCombos(SweepComboRequest{ContextSize: 65536}, engines, models)
	if !combo64.Items[0].Request.Formal || combo64.Items[0].Status != SweepItemExcluded || combo64.Items[0].Reason != SweepExcludeMLXContextLimit {
		t.Fatalf("combo mlx-lm 64K expected mlx_context_limit, got %+v", combo64.Items[0])
	}
}
