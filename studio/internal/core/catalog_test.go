package core

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
)

func TestCatalogModelURLsArePinned(t *testing.T) {
	for _, entry := range Catalog() {
		if entry.Kind != CatalogModel {
			continue
		}
		if entry.Format == "strata_pack" {
			if entry.PolystrataFamily == "" || entry.PolystrataModel == "" || !entry.Downloadable() {
				t.Errorf("invalid strata_pack catalog model %s: %+v", entry.ID, entry)
			}
		} else {
			urls := []string{entry.URL}
			if entry.MirrorURL != "" {
				urls = append(urls, entry.MirrorURL)
			}
			for _, raw := range urls {
				if (entry.Format == "directory" && !validDirectorySource(raw)) || (entry.Format != "directory" && !validSource(raw)) {
					t.Errorf("catalog model %s URL is not pinned: %s", entry.ID, raw)
				}
				if PinnedSourceRevision(raw) == "" {
					t.Errorf("PinnedSourceRevision(%s) = empty", raw)
				}
				if got, ok := CatalogEntryByURL(raw); !ok || got.ID != entry.ID {
					t.Errorf("CatalogEntryByURL(%s) = (%q, %v), want %q", raw, got.ID, ok, entry.ID)
				}
				if entry.Bytes > 0 {
					if total := catalogTotalBytes(raw); total == nil || *total != entry.Bytes {
						t.Errorf("catalogTotalBytes(%s) = %v, want %d", raw, total, entry.Bytes)
					}
				}
			}
		}
		if entry.Publisher == "" || entry.Parameters == "" || entry.Quantization == "" || entry.Summary == "" || entry.MinRAMBytes <= 0 || entry.RecommendedContext <= 0 {
			t.Errorf("catalog model %s missing metadata/specs: %+v", entry.ID, entry)
		}
	}
}

func TestReadModelSourceReceiptURL(t *testing.T) {
	dir := t.TempDir()
	ggufDir, mlxDir := filepath.Join(dir, "qwen4b"), filepath.Join(dir, "qwen-mlx")
	mustWriteFile(t, filepath.Join(ggufDir, "source.json"), []byte(`{"platform":"modelscope","repository":"Qwen/Qwen3-4B-GGUF"}`), 0o600)
	mustWriteFile(t, filepath.Join(mlxDir, "source.json"), []byte(`{"platform":"huggingface","repository":"mlx-community/Qwen3-0.6B-4bit"}`), 0o600)
	for _, tc := range []struct{ path, fmt, want string }{
		{filepath.Join(ggufDir, "Qwen3-4B-Q4_K_M.gguf"), "gguf", "https://modelscope.cn/models/Qwen/Qwen3-4B-GGUF"},
		{mlxDir, "directory", "https://huggingface.co/mlx-community/Qwen3-0.6B-4bit"},
		{filepath.Join(dir, "local-only.gguf"), "gguf", ""},
	} {
		if got := readModelSourceReceiptURL(tc.path, tc.fmt); got != tc.want {
			t.Fatalf("readModelSourceReceiptURL(%q, %q) = %q, want %q", tc.path, tc.fmt, got, tc.want)
		}
	}
}

func TestParseStarterRecommendationPreservesBenchmarkAndArgs(t *testing.T) {
	snapshot := json.RawMessage(`{"starter_recommendation":{
		"definition":"starter-recommendation.v1","status":"recommended","engine":"llama-cpp","backend":"cuda",
		"model_id":"model-qwen3-8b-q4km","model_title":"Qwen3-8B-Q4_K_M (GGUF)","model_format":"gguf",
		"fit_level":"fits","tier":"best","recommended_context":16384,"estimated_download_bytes":5027783488,"estimated_ram_bytes":10737418240,
		"recommended_args":["-fa","on","-ctk","q8_0","-ctv","q8_0","--no-mmap"],"reason":"benchmark_hardware_fit",
		"benchmark":{"suite":"zh-core","reasoning_mode":"on","passed":98,"total":120,"pass_rate":0.817,"speed_tps":48.44,"speed_metric":"decode_tps","peak_mem_bytes":6012954214,"hardware_label":"RTX 4060 8GB"},
		"alternatives":[{"engine":"ninfer","backend":"cuda","model_id":"model-qwen3.5-4b-ninfer","model_title":"Qwen3.5-4B-MTP (NInfer)","model_format":"ninfer","fit_level":"fits","tier":"lightweight","recommended_context":8192,"estimated_download_bytes":3641012992,"estimated_ram_bytes":8589934592,"recommended_args":["--kv-dtype","int8","--spec","mtp"],"benchmark":{"suite":"zh-core","reasoning_mode":"on","passed":94,"total":120,"pass_rate":0.783,"speed_tps":131.6,"speed_metric":"decode_tps"}}]}}`)
	rec, ok := ParseStarterRecommendation(snapshot)
	if !ok || rec.Benchmark == nil || rec.Benchmark.Passed != 98 || rec.Benchmark.Total != 120 || rec.Benchmark.SpeedMetric != "decode_tps" ||
		len(rec.RecommendedArgs) != 7 || rec.RecommendedArgs[0] != "-fa" ||
		len(rec.Alternatives) != 1 || rec.Alternatives[0].Engine != "ninfer" || rec.Alternatives[0].Benchmark == nil || rec.Alternatives[0].Benchmark.SpeedTPS != 131.6 {
		t.Fatalf("unexpected ParseStarterRecommendation: ok=%v rec=%+v", ok, rec)
	}
}

func TestCatalogIncludesBenchmarkedModelsAndNInferCompatibility(t *testing.T) {
	for _, id := range []string{
		"model-qwen3.6-35b-a3b-mlx-8bit", "model-qwen3.8-27b-mlx-4bit", "model-qwen3.6-35b-a3b-mlx-4bit",
		"model-qwen3-next-80b-a3b-mlx-4bit", "model-gpt-oss-20b-mxfp4-q8", "model-qwen3.5-9b-mlx-4bit",
		"model-bonsai-2.5-27b-ptq1-ninfer", "model-qwen3.5-9b-ninfer", "model-qwen3.5-4b-ninfer",
		"model-qwen4-35b-a3b-q4km", "model-qwen4-35b-a3b-ud-q6kxl", "model-glm-5.3-flash-152e-iq2xxs",
		"model-qwen3-8b-q4km", "model-qwen3.5-9b-ud-q4kxl", "model-lfm2-8b-a1b-ud-q4kxl",
		"model-lfm2-8b-a1b-q4km", "model-gemma4-26b-a4b-ud-q4km", "model-qwen3.6-35b-a3b-ud-q4kxl", "model-qwen3-1.7b-q4km",
	} {
		if _, ok := CatalogEntryByID(id); !ok {
			t.Errorf("missing catalog model %q", id)
		}
	}
	if !CompatibleStandaloneEngine(ModelAsset{Format: "ninfer"}, EngineAsset{Family: "ninfer"}) ||
		CompatibleStandaloneEngine(ModelAsset{Format: "gguf"}, EngineAsset{Family: "ninfer"}) ||
		!CompatibleStandaloneEngine(ModelAsset{Format: "directory"}, EngineAsset{Family: "vllm"}) {
		t.Fatal("unexpected engine/model compatibility")
	}
	staticRec := StaticFallbackStarterRecommendation()
	if staticRec.Backend != "cpu" || staticRec.Benchmark != nil ||
		len(staticRec.Alternatives) == 0 || staticRec.Alternatives[0].Benchmark != nil {
		t.Fatalf("unexpected static fallback recommendation: %+v", staticRec)
	}
}

func TestUpstreamLlamaB12973CatalogAndQwen4Compatibility(t *testing.T) {
	fam, ok := DefaultEngineCatalog().FamilyByID("llama-cpp")
	if !ok {
		t.Fatal("missing llama-cpp family")
	}
	idx := slices.IndexFunc(fam.Releases, func(r EngineRelease) bool { return r.ID == "llama-cpp-upstream-b12973" })
	if idx < 0 || fam.Releases[idx].Distribution != "ggml-org" || fam.Releases[idx].Version != "b12973" || !fam.Releases[idx].Recommended {
		t.Fatalf("unexpected llama-cpp-upstream-b12973 release: %+v", fam.Releases)
	}
	b12973 := fam.Releases[idx]
	for _, want := range []struct {
		id, platform string
		mode         EngineAcquireMode
	}{
		{"engine-upstream-b12973-macos-arm64", "darwin/arm64", EngineAcquireDirect},
		{"engine-upstream-b12973-macos-x64", "darwin/amd64", EngineAcquireManualArchive},
		{"engine-upstream-b12973-linux-x64", "linux/amd64", EngineAcquireDirect},
		{"engine-upstream-b12973-linux-cuda-x64", "linux/amd64", EngineAcquireDirect},
		{"engine-upstream-b12973-linux-arm64", "linux/arm64", EngineAcquireManualArchive},
		{"engine-upstream-b12973-win-x64", "windows/amd64", EngineAcquireManualArchive},
	} {
		if !slices.ContainsFunc(b12973.Builds, func(b EnginePlatformBuild) bool {
			return b.ID == want.id && b.Platform == want.platform && b.AcquireMode == want.mode
		}) {
			t.Errorf("missing expected b12973 build %+v", want)
		}
	}
	for _, manualID := range []string{"engine-upstream-b12973-macos-x64", "engine-upstream-b12973-win-x64"} {
		if entry, ok := CatalogEntryByID(manualID); !ok || entry.Downloadable() {
			t.Errorf("manual archive engine %s must not be direct-downloadable: %+v", manualID, entry)
		}
	}
	if got := CatalogEngineForPlatform("darwin", "arm64"); got != "engine-macos-arm64" {
		t.Fatalf("CatalogEngineForPlatform(darwin/arm64) = %q", got)
	}

	qwen4Q4 := ModelAsset{Name: "Qwen4 35B A3B", Path: "/models/qwen4-35b-a3b-q4km/Qwen4-35B-A3B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen4exp", Available: true}
	qwen4Q6 := ModelAsset{Name: "Qwen4-35B-A3B", Path: "/models/qwen4-35b-a3b-ud-q6kxl/Qwen4-35B-A3B-UD-Q6_K_XL-00001-of-00002.gguf", Format: "gguf", Architecture: "qwen4exp", Available: true}
	qwen4Renamed := ModelAsset{Name: "assistant.gguf", Path: "/Users/me/Models/assistant.gguf", Format: "gguf", Architecture: "qwen4exp", Available: true}
	qwen38Strata := ModelAsset{Name: "Qwen3.8-Flash-Next GSQ-RCO", Path: "/models/polystrata-data/models/Q2_0/Qwen3.8-Flash-Next-GSQ-RCO-Q2_0-00001-of-00002.gguf", Format: "strata_pack", Architecture: "qwen4exp", Available: true}
	if !IsQwen4GGUF(qwen4Q4) || !IsQwen4GGUF(qwen4Q6) || !IsQwen4GGUF(qwen4Renamed) || IsQwen4GGUF(qwen38Strata) {
		t.Fatal("IsQwen4GGUF classification mismatch")
	}
	enriched := EngineWithVerifiedVersion(EngineAsset{Name: "custom · llama-server", Family: "llama-cpp", Path: "/usr/local/bin/llama-server"}, EngineEligibility{State: EngineCheckEligible, Release: "b12973-59b716523"})
	if !CompatibleStandaloneEngine(qwen4Renamed, enriched) || CompatibleStandaloneEngine(qwen4Renamed, EngineAsset{Name: "llama-cpp-prism-b12232", Family: "llama-cpp", Version: "prism-b12232-f702476"}) {
		t.Fatal("renamed Qwen4 compatibility check failed")
	}
	for _, eng := range []EngineAsset{
		{Name: "llama-cpp-upstream-b12973 · llama-server", Family: "llama-cpp", Version: "b12973", Distribution: "ggml-org"},
		{Name: "llama-server", Family: "llama-cpp", Version: "version: 1.1.0-dev (build 12973, commit 59b716523)"},
		{Name: "llama-server", Family: "llama-cpp", Path: "/engines/llama-cpp-upstream-b12969/llama-server"},
		{Name: "llama-server", Family: "llama-cpp", Version: "v1.2.0", Distribution: "ggml-org"},
	} {
		if !CompatibleStandaloneEngine(qwen4Q4, eng) {
			t.Errorf("expected Qwen4 GGUF to accept %+v", eng)
		}
	}
	for _, eng := range []EngineAsset{
		{Name: "llama-cpp-prism-b12232-f702476 · llama-server", Family: "llama-cpp", Version: "prism-b12232-f702476", Distribution: "PrismML"},
		{Name: "llama-server · b11146", Family: "llama-cpp", Version: "b11146", Distribution: "ggml-org"},
		{Name: "llama-cpp-upstream-1.1.0", Family: "llama-cpp", Path: "/engines/llama-cpp-upstream-1.1.0/installation.json"},
		{Name: "llama-server", Family: "llama-cpp", Version: "v1.0.0", Distribution: "ggml-org"},
		{Name: "PolyStrata · v0.2.20-poly.9", Family: "polystrata", Version: "0.2.20-poly.9"},
		{Name: "mlx-lm · 0.32.2", Family: "mlx-lm", Version: "0.32.2"},
		{Name: "oMLX · 0.8.5", Family: "omlx", Version: "0.8.5"},
	} {
		if CompatibleStandaloneEngine(qwen4Q4, eng) {
			t.Errorf("expected Qwen4 GGUF to reject %+v", eng)
		}
	}
}

func TestEngineFamilyHomepageURL(t *testing.T) {
	for _, tc := range []struct {
		name, family, engine, version, dist, want string
	}{
		{"upstream llama.cpp", "llama-cpp", "llama.cpp · b12973", "b12973", "ggml-org", "https://github.com/ggml-org/llama.cpp"},
		{"prism fork by version", "llama-cpp", "llama.cpp · PrismML · b12232", "prism-b12232-f702476", "", "https://github.com/PrismML-Eng/llama.cpp"},
		{"prism fork by name", "", "llama-cpp-prism · llama-server", "", "", "https://github.com/PrismML-Eng/llama.cpp"},
		{"prism fork by distribution", "llama-cpp", "llama.cpp · b10743", "b10743", "PrismML", "https://github.com/PrismML-Eng/llama.cpp"},
		{"polystrata", "polystrata", "PolyStrata", "v0.2.20-poly.5", "", "https://github.com/simplexai-labs/PolyStrata"},
		{"mlx-lm", "mlx-lm", "mlx-lm", "0.32.2", "", "https://github.com/ml-explore/mlx-lm"},
		{"omlx", "omlx", "oMLX", "0.8.5", "", "https://github.com/jundot/omlx"},
		{"omlx by name", "", "oMLX · 0.8.5", "", "", "https://github.com/jundot/omlx"},
		{"ninfer by family id", "ninfer", "NInfer", "0.19.ninfer1", "KVMem", "https://github.com/kvmem/kvmem"},
		{"unknown family", "not-an-engine", "custom", "", "", ""},
	} {
		if got := EngineFamilyHomepageURL(tc.family, tc.engine, tc.version, tc.dist); got != tc.want {
			t.Fatalf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestEngineHomepageURLMatchesCatalogReleaseDistribution(t *testing.T) {
	catalog := DefaultEngineCatalog()
	fam, ok := catalog.FamilyByID("llama-cpp")
	if !ok {
		t.Fatal("llama-cpp family missing")
	}
	for _, rel := range fam.Releases {
		want := "https://github.com/ggml-org/llama.cpp"
		if IsPrismLlamaEngine("", rel.Version, rel.Distribution) {
			want = "https://github.com/PrismML-Eng/llama.cpp"
		}
		if got := engineHomepageURL(catalog, fam.ID, "", rel.Version, rel.Distribution); got != want {
			t.Fatalf("release %s: homepage = %q, want %q", rel.Version, got, want)
		}
	}
}

func TestOMLXCatalogAndCompatibility(t *testing.T) {
	entry, ok := CatalogEntryByID("engine-omlx")
	if !ok || entry.Family != "omlx" || entry.Revision != "0.8.5" || entry.Platform != "darwin/arm64" ||
		entry.Bytes != 41764404 || entry.SHA256 != "97b89298d279ee1cad8b501cea2da539cce828d95f7faace339030a921a907cf" {
		t.Fatalf("unexpected engine-omlx catalog entry: ok=%v entry=%+v", ok, entry)
	}
	if _, ok := CatalogEntryByID("engine-lmstudio"); ok {
		t.Fatal("engine-lmstudio must be removed from catalog")
	}
	catalog := DefaultEngineCatalog()
	if _, ok := catalog.FamilyByID("lmstudio"); ok {
		t.Fatal("lmstudio family must be removed from DefaultEngineCatalog")
	}
	fam, ok := catalog.FamilyByID("omlx")
	if !ok || fam.Name != "oMLX" || fam.ModelFormat != "directory" || fam.HomepageURL != "https://github.com/jundot/omlx" || len(fam.Releases) != 1 {
		t.Fatalf("unexpected omlx family catalog: ok=%v fam=%+v", ok, fam)
	}
	rel := fam.Releases[0]
	if rel.ID != "omlx-0.8.5" || rel.Version != "0.8.5" || len(rel.Builds) != 1 ||
		rel.Builds[0].AcquireMode != EngineAcquireManagedVenv || rel.Builds[0].ManagedSpec == nil ||
		rel.Builds[0].ManagedSpec.Python != "3.12" || len(rel.Builds[0].ManagedSpec.WheelURLs) != 1 ||
		rel.Builds[0].ManagedSpec.WheelURLs[0] != entry.URL {
		t.Fatalf("unexpected omlx release/build: %+v", rel)
	}
	omlxEng := EngineAsset{Name: "oMLX · 0.8.5", Family: "omlx"}
	if got := DetectEngineBackend(EngineBackendQuery{Family: "omlx", Name: "oMLX"}); got != "metal" {
		t.Fatalf("DetectEngineBackend(omlx) = %q, want metal", got)
	}
	if !CompatibleStandaloneEngine(ModelAsset{Format: "directory", QuantFormat: "mlx"}, omlxEng) ||
		!CompatibleStandaloneEngine(ModelAsset{Format: "directory"}, omlxEng) ||
		CompatibleStandaloneEngine(ModelAsset{Format: "directory", QuantFormat: "hf_quant"}, omlxEng) ||
		CompatibleStandaloneEngine(ModelAsset{Format: "directory", QuantFormat: "pytorch_bin"}, omlxEng) ||
		CompatibleStandaloneEngine(ModelAsset{Format: "gguf"}, omlxEng) ||
		CompatibleStandaloneEngine(ModelAsset{Format: "ninfer"}, omlxEng) {
		t.Fatal("unexpected oMLX compatibility matrix")
	}
}

func TestStarterDropsDisabledAndUnconfirmedMeasurements(t *testing.T) {
	snapshot := json.RawMessage(`{"starter_recommendation":{
        "definition":"starter-recommendation.v1","status":"recommended","engine":"llama-cpp","model_id":"a",
        "benchmark":{"reasoning_mode":"off","passed":119,"total":120,"speed_tps":150},
        "alternatives":[{"model_id":"b","benchmark":{"passed":120,"total":120,"speed_tps":155}},
        {"model_id":"c","benchmark":{"reasoning_mode":"on","passed":96,"total":120,"speed_tps":39}}]}}`)
	rec, ok := ParseStarterRecommendation(snapshot)
	if !ok || rec.Benchmark != nil || len(rec.Alternatives) != 2 || rec.Alternatives[0].Benchmark != nil || rec.Alternatives[1].Benchmark == nil {
		t.Fatal("disabled or unknown measurements in a cached starter snapshot")
	}
}
