package core

import (
	"testing"

	"inferyard/internal/catalog"
)

func TestRecommendStandaloneContextAndTierMinimums(t *testing.T) {
	if RunParamsTierMinContext(RunParamsTierBalanced) != 32768 {
		t.Fatalf("balanced min context = %d, want 32768", RunParamsTierMinContext(RunParamsTierBalanced))
	}
	if RunParamsTierMinContext(RunParamsTierThroughput) != 32768 {
		t.Fatalf("throughput min context = %d, want 32768", RunParamsTierMinContext(RunParamsTierThroughput))
	}
	if RunParamsTierMinContext(RunParamsTierMemory) != 16384 {
		t.Fatalf("memory min context = %d, want 16384", RunParamsTierMinContext(RunParamsTierMemory))
	}

	qwen8B := ModelAsset{
		Name:          "Qwen3-8B-Q4_K_M.gguf",
		Format:        "gguf",
		Available:     true,
		SizeBytes:     ptr(int64(5 * catalog.GiB)),
		ContextLength: ptr(int64(131072)),
	}
	snap64 := testMac64Snapshot(45)
	if got := RecommendStandaloneContext(snap64, qwen8B, "llama-cpp", nil, nil); got != 131072 {
		t.Fatalf("64G Mac 8B model context = %d, want 131072", got)
	}
	if got := RecommendStandaloneContext(nil, qwen8B, "llama-cpp", nil, nil); got != 32768 {
		t.Fatalf("unknown memory 131K model context = %d, want 32768", got)
	}
	smallCtx := qwen8B
	smallCtx.ContextLength = ptr(int64(16384))
	if got := RecommendStandaloneContext(nil, smallCtx, "llama-cpp", nil, nil); got != 16384 {
		t.Fatalf("unknown memory 16K model context = %d, want 16384", got)
	}
	noMaxCtx := qwen8B
	noMaxCtx.ContextLength = nil
	if got := RecommendStandaloneContext(snap64, noMaxCtx, "llama-cpp", nil, nil); got != 32768 {
		t.Fatalf("unknown model max context = %d, want 32768", got)
	}

	tightSnap := testMacSnapshot(16, 12)
	qwen14B := ModelAsset{
		Name:          "Qwen3-14B-Q4_K_M.gguf",
		Format:        "gguf",
		Available:     true,
		SizeBytes:     ptr(int64(9126805504)),
		ContextLength: ptr(int64(131072)),
	}
	if got := RecommendStandaloneContext(tightSnap, qwen14B, "llama-cpp", nil, nil); got != 16384 {
		t.Fatalf("16G Mac (12GiB cap) 14B model context = %d, want 16384", got)
	}
	if got := ClampContextToMemoryBudget(tightSnap, qwen14B, "llama-cpp", 32768, nil, []string{"-ctk", "q8_0", "-ctv", "q8_0", "-np", "4"}); got != 16384 {
		t.Fatalf("ClampContextToMemoryBudget tight throughput = %d, want 16384", got)
	}

	volatileMac64 := testMac64Snapshot(35)
	qwen35B := ModelAsset{
		Name:          "Qwen4-35B-A3B-UD-Q4_K_XL-00001-of-00002.gguf",
		Format:        "gguf",
		Available:     true,
		SizeBytes:     ptr(int64(36239364384)),
		ContextLength: ptr(int64(1048576)),
		BlockCount:    ptr(int64(41)),
		HeadCountKV:   ptr(int64(2)),
		HeadDim:       ptr(int64(256)),
	}
	if got := RecommendStandaloneContext(volatileMac64, qwen35B, "splash", nil, nil); got < 65536 {
		t.Fatalf("64G Mac volatile 35G live-free Qwen4-35B on splash = %d, want >= 65536", got)
	}
	if got := RecommendStandaloneContext(volatileMac64, qwen35B, "llama-cpp", nil, nil); got < 32768 {
		t.Fatalf("64G Mac volatile 35G live-free Qwen4-35B on llama-cpp = %d, want >= 32768", got)
	}
}

func testMacSnapshot(totalGiB, freeGiB float64) []byte {
	return []byte(`{"hardware":{"platform":"Darwin","os_version":"15.4","apple_silicon":true,"memory_total_bytes":` +
		itoa64(int64(totalGiB*float64(catalog.GiB))) + `,"memory_available_bytes":` +
		itoa64(int64(freeGiB*float64(catalog.GiB))) + `,"gpu":{"devices":[{"vendor":"Apple","name":"Apple M4","metal_supported":true}]}}}`)
}

func itoa64(v int64) string {
	if v == 0 {
		return "0"
	}
	var buf [32]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	return string(buf[i:])
}
