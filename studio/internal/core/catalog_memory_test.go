package core

import (
	"encoding/json"
	"testing"

	"inferyard/internal/catalog"
)

func TestCatalogURLMatchesCanonicalAndFileBoundary(t *testing.T) {
	pinnedDir := "https://huggingface.co/AtomicChat/Qwen4-35B-A3B-Uncensored-MLX-AD-3bit/tree/0123456789abcdef0123456789abcdef01234567"
	mainDir := "https://huggingface.co/AtomicChat/Qwen4-35B-A3B-Uncensored-MLX-AD-3bit/tree/main"
	rootDir := "https://huggingface.co/AtomicChat/Qwen4-35B-A3B-Uncensored-MLX-AD-3bit"
	otherDir := "https://huggingface.co/AtomicChat/Qwen4-35B-A3B-Uncensored-MLX-AD-2bit/tree/main"
	if !CatalogURLMatches(pinnedDir, "", "directory", mainDir) {
		t.Fatal("expected /tree/main to match pinned directory URL")
	}
	if !CatalogURLMatches(pinnedDir, "", "directory", rootDir) {
		t.Fatal("expected repo root URL to match pinned directory URL")
	}
	if CatalogURLMatches(pinnedDir, "", "directory", otherDir) {
		t.Fatal("distinct repo must not match")
	}

	pinnedFile := "https://huggingface.co/org/repo/resolve/0123456789abcdef0123456789abcdef01234567/model-Q4_K_M.gguf"
	sameFileMain := "https://huggingface.co/org/repo/blob/main/model-Q4_K_M.gguf"
	diffFileMain := "https://huggingface.co/org/repo/resolve/main/model-Q8_0.gguf"
	if !CatalogURLMatches(pinnedFile, "", "gguf", sameFileMain) {
		t.Fatal("expected same GGUF filename on main to match pinned file URL")
	}
	if CatalogURLMatches(pinnedFile, "", "gguf", diffFileMain) {
		t.Fatal("distinct GGUF file in the same repo must never match")
	}
	if CatalogURLMatches(pinnedFile, "", "gguf", "https://huggingface.co/org/repo/tree/main") {
		t.Fatal("directory URL must not match file artifact")
	}
}

func TestEstimateModelAssetMemoryMatchesCatalogCalibration(t *testing.T) {
	ad6, ok := CatalogEntryByID("model-qwen4-35b-a3b-uncensored-mlx-ad-6bit")
	if !ok {
		t.Fatal("missing AD-6bit in bundled catalog")
	}
	m6 := ModelAsset{
		Name: ad6.ID, Format: "directory", QuantFormat: "mlx", Available: true,
		SizeBytes: ptr(ad6.Bytes), SourceURL: ad6.URL,
	}
	_, _, tot8k, ok8k := EstimateModelAssetMemory(m6, "mlx-lm", 8192, 1.0)
	if !ok8k || tot8k != 46.0 {
		t.Fatalf("AD-6bit 8K calibrated total = (%.2f, %v), want (46.00, true)", tot8k, ok8k)
	}
	_, _, tot64k, ok64k := EstimateModelAssetMemory(m6, "mlx-lm", 65536, 1.0)
	if !ok64k || tot64k <= tot8k {
		t.Fatalf("AD-6bit 64K should increase with KV delta, got %.2f vs 8K %.2f", tot64k, tot8k)
	}
	_, _, totKV4, okKV4 := EstimateModelAssetMemory(m6, "mlx-lm", 65536, 0.28)
	if !okKV4 || totKV4 >= tot64k {
		t.Fatalf("AD-6bit 64K kv-bits=4 should reduce KV memory, got %.2f vs %.2f", totKV4, tot64k)
	}

	// RSS-underestimated AD-4bit must fall back to safe weight+KV estimation (>= download size).
	ad4, ok := CatalogEntryByID("model-qwen4-35b-a3b-uncensored-mlx-ad-4bit")
	if !ok {
		t.Fatal("missing AD-4bit in bundled catalog")
	}
	m4 := ModelAsset{
		Name: ad4.ID, Format: "directory", QuantFormat: "mlx", Available: true,
		SizeBytes: ptr(ad4.Bytes), SourceURL: ad4.URL,
	}
	_, _, tot4, ok4 := EstimateModelAssetMemory(m4, "mlx-lm", 8192, 1.0)
	if !ok4 || tot4 < float64(ad4.Bytes)/float64(catalog.GiB) {
		t.Fatalf("AD-4bit must fall back safely >= download size, got %.2f", tot4)
	}

	// Backend CheckServiceMemoryBudgetForRequest agrees with catalog calibration for AD-6bit on 64 GiB Mac.
	svc := &Service{}
	svc.device.Snapshot = json.RawMessage(`{"hardware":{"platform":"Darwin","os_version":"15.4","apple_silicon":true,"memory_total_bytes":68719476736,"memory_available_bytes":55834574848,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M5 Pro","metal_supported":true}]}}}`)
	reg := registryData{
		engines: []registryEntry{{engine: EngineAsset{Name: "mlx-lm", Family: "mlx-lm"}, family: "mlx-lm"}},
		models:  []registryEntry{{path: "/models/" + m6.Name, model: m6}},
	}
	b := svc.checkServiceMemoryBudgetWithArgsLocked(m6.Name, "mlx-lm", 8192, nil, nil, reg)
	if !b.Known || !b.Enough || b.EstimatedGB != 46.0 {
		t.Fatalf("backend AD-6bit budget = %+v, want Known=true Enough=true EstimatedGB=46.0", b)
	}

	// Remote node / scanned directory asset without SourceURL matches unambiguously by repo directory name.
	m6Remote := ModelAsset{
		Name: "Qwen4-35B-A3B-Uncensored-MLX-AD-6bit", Format: "directory", QuantFormat: "mlx",
		Available: true, SizeBytes: ptr(ad6.Bytes), Path: "/remote/models/Qwen4-35B-A3B-Uncensored-MLX-AD-6bit",
	}
	_, _, totRemote, okRemote := EstimateModelAssetMemory(m6Remote, "mlx-lm", 8192, 1.0)
	if !okRemote || totRemote != 46.0 {
		t.Fatalf("remote sourceless AD-6bit calibrated total = (%.2f, %v), want (46.00, true)", totRemote, okRemote)
	}

	// Legacy overestimated profile (e.g. Qwen3-14B Q4_K_M: 8.38 GiB file with 14.30 GiB static estimate)
	// must fall back to the weight+KV heuristic instead of inflating launch requirements.
	q14, ok := CatalogEntryByID("model-qwen3-14b-q4km")
	if !ok {
		t.Fatal("missing Qwen3-14B Q4_K_M in bundled catalog")
	}
	m14 := ModelAsset{Name: "Qwen3-14B-Q4_K_M.gguf", Format: "gguf", Available: true, SizeBytes: ptr(q14.Bytes)}
	_, _, tot14, ok14 := EstimateModelAssetMemory(m14, "llama-cpp", 8192, 1.0)
	_, _, heur14, _ := catalog.EstimateModelWeightsAndKVGB(q14.Bytes, 8192, 1.0)
	if !ok14 || tot14 != heur14 {
		t.Fatalf("overestimated Qwen3-14B profile = (%.2f, %v), want heuristic %.2f", tot14, ok14, heur14)
	}

	// Unknown model without SourceURL must fall back safely to generic weight+KV estimate.
	unknown := ModelAsset{
		Name: "Custom-Unknown-Model", Format: "directory", QuantFormat: "mlx",
		Available: true, SizeBytes: ptr(int64(10 * catalog.GiB)),
	}
	_, _, totUnk, okUnk := EstimateModelAssetMemory(unknown, "mlx-lm", 8192, 1.0)
	_, _, wantUnk, _ := catalog.EstimateModelWeightsAndKVGB(10*catalog.GiB, 8192, 1.0)
	if !okUnk || totUnk != wantUnk {
		t.Fatalf("unknown model estimate = (%.2f, %v), want (%.2f, true)", totUnk, okUnk, wantUnk)
	}
}
