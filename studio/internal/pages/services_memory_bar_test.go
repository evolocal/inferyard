package pages

import (
	"testing"

	"inferyard/internal/catalog"
	"inferyard/studio/internal/core"
)

func TestServiceMemoryBarUsesExactModelKVArchAndMatchesCore(t *testing.T) {
	const gib = int64(1 << 30)
	sizeBytes := 8 * gib
	blocks, kvHeads, headDim := int64(32), int64(4), int64(128)
	model := core.ModelAsset{
		Name:        "exact-kv-8b.gguf",
		Format:      "gguf",
		SizeBytes:   &sizeBytes,
		BlockCount:  &blocks,
		HeadCountKV: &kvHeads,
		HeadDim:     &headDim,
		Available:   true,
	}

	// Reviewer counterexample: 8 GiB weights (9.20 GiB w/ 1.15x), 32 layers, 4 KV heads,
	// dim=128, ctx=32768 -> exact KV=2.00 GiB, total=11.20 GiB <= 11.50 GiB remaining (Enough=true).
	// Legacy heuristic would have computed KV=2.56 GiB, total=11.76 GiB and falsely blocked launch.
	s := readyState("services")
	s.registry.Models = []core.ModelAsset{model}
	s.registry.Engines = []core.EngineAsset{{Name: "llama-cpp", Family: "llama-cpp"}}
	s.device = core.DeviceResponse{Snapshot: nil}
	s.memorySummary = core.ServiceMemoryBudget{
		TotalGB:     16.0,
		AvailableGB: 11.5,
		RemainingGB: 11.5,
		Enough:      true,
		Known:       true,
	}

	budget, weightsGB, kvGB := s.estimateLocalMemoryBudgetWithFactor(model.Name, "llama-cpp", 32768, nil, 1.0)
	coreW, coreKV, coreTotal, coreOK := core.EstimateModelWeightsAndKVGBWithArch(sizeBytes, 32768, 1.0, model.KVArch())
	if !coreOK {
		t.Fatal("core.EstimateModelWeightsAndKVGBWithArch returned ok=false")
	}
	if !budget.Known || !budget.Enough {
		t.Fatalf("page budget = %+v, want Known=true Enough=true", budget)
	}
	if weightsGB != 9.20 || kvGB != 2.00 || budget.EstimatedGB != 11.20 {
		t.Fatalf("page budget = (weights=%.2f, kv=%.2f, est=%.2f), want (9.20, 2.00, 11.20)",
			weightsGB, kvGB, budget.EstimatedGB)
	}
	if weightsGB != coreW || kvGB != coreKV || budget.EstimatedGB != coreTotal {
		t.Fatalf("page vs core mismatch: page=(%.2f,%.2f,%.2f) core=(%.2f,%.2f,%.2f)",
			weightsGB, kvGB, budget.EstimatedGB, coreW, coreKV, coreTotal)
	}

	// launchOrRestartService pre-start memory gate must NOT fail with insufficient_memory.
	s.launchOrRestartService(core.StandaloneStartRequest{
		Model:       model.Name,
		Engine:      "llama-cpp",
		ContextSize: 32768,
	}, "")
	if s.failure != nil {
		t.Fatalf("launchOrRestartService unexpectedly blocked launch: %+v", s.failure)
	}

	// Hybrid model using KVElementsPerToken also propagates through modelMemoryBudget and activeLocalServicesMemoryForPool.
	elems := int64(6144)
	hybridSize := gib
	hybridBlocks, hybridKV, hybridDim := int64(24), int64(2), int64(256)
	hybrid := core.ModelAsset{
		Name:               "qwen35-0.8b.gguf",
		Format:             "gguf",
		SizeBytes:          &hybridSize,
		BlockCount:         &hybridBlocks,
		HeadCountKV:        &hybridKV,
		HeadDim:            &hybridDim,
		KVElementsPerToken: &elems,
		Available:          true,
	}
	s.registry.Models = append(s.registry.Models, hybrid)
	_, hKV, hTotal, _ := catalog.EstimateModelMemoryWithArch(hybridSize, 65536, 1.0, hybrid.KVArch())
	hBudget, _, hPageKV := s.estimateLocalMemoryBudgetWithFactor(hybrid.Name, "llama-cpp", 65536, nil, 1.0)
	if hPageKV != 0.75 || hPageKV != hKV || hBudget.EstimatedGB != hTotal {
		t.Fatalf("hybrid page budget = (kv=%.2f, est=%.2f), want (0.75, %.2f)", hPageKV, hBudget.EstimatedGB, hTotal)
	}
}
