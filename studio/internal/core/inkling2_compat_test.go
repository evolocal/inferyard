package core

import (
	"slices"
	"strings"
	"testing"

	"inferyard/internal/catalog"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/provisioning"
)

func TestInkling2LlamaCompatibility(t *testing.T) {
	restore := SetTestHostDarwinHardware(func() (string, string) { return "26.4", "Apple M5 Pro" })
	defer restore()

	muse := ModelAsset{
		Name:         "Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf",
		Format:       "gguf",
		Architecture: "muse-glimmer",
		TokenizerPre: "inkling2",
		Available:    true,
	}
	inklingOnlyTok := ModelAsset{
		Name:         "Custom-Model.gguf",
		Format:       "gguf",
		Architecture: "custom-arch",
		TokenizerPre: "inkling2",
		Available:    true,
	}
	prismB12368 := EngineAsset{
		Name:         "llama.cpp · PrismML · b12368",
		Family:       "llama-cpp",
		Version:      "prism-b12368-cefef7c",
		Distribution: "PrismML",
		Backend:      "metal",
	}
	prismB12397 := EngineAsset{
		Name:         "llama.cpp · PrismML · b12397",
		Family:       "llama-cpp",
		Version:      "prism-b12397-30256a2",
		Distribution: "PrismML",
		Backend:      "metal",
	}
	prismFuture := EngineAsset{
		Name:         "llama.cpp · PrismML · b13999",
		Family:       "llama-cpp",
		Version:      "b13999",
		Distribution: "PrismML",
		Backend:      "metal",
	}
	oldUpstream := EngineAsset{
		Name:         "llama.cpp · b12368",
		Family:       "llama-cpp",
		Version:      "b12368",
		Distribution: "ggml-org",
		Backend:      "metal",
	}
	homebrew110 := EngineAsset{
		Name:         "llama.cpp · 1.1.0",
		Family:       "llama-cpp",
		Version:      "1.1.0 (build 12774)",
		Distribution: "ggml-org",
		Backend:      "metal",
	}
	upstreamB13722 := EngineAsset{
		Name:         "llama.cpp · b13722",
		Family:       "llama-cpp",
		Version:      "b13722",
		Distribution: "ggml-org",
		Backend:      "metal",
	}
	splashEng := EngineAsset{Name: "Splash · 1.9.2", Family: "splash", Backend: "metal"}

	for _, bad := range []EngineAsset{prismB12368, prismB12397, prismFuture, oldUpstream} {
		if CompatibleStandaloneEngine(muse, bad) {
			t.Fatalf("expected %q to be incompatible with Muse-Glimmer-1.5", bad.Name)
		}
		if CompatibleStandaloneEngine(inklingOnlyTok, bad) {
			t.Fatalf("expected %q to be incompatible with inkling2 pre-tokenizer GGUF", bad.Name)
		}
	}
	for _, good := range []EngineAsset{homebrew110, upstreamB13722, splashEng} {
		if !CompatibleStandaloneEngine(muse, good) {
			t.Fatalf("expected %q to be compatible with Muse-Glimmer-1.5", good.Name)
		}
	}
	if !CompatibleStandaloneEngine(inklingOnlyTok, upstreamB13722) {
		t.Fatal("expected upstream b13722 to support inkling2 pre-tokenizer GGUF")
	}

	// Prism-only quantization keeps routing to PrismML first.
	ft := int64(141)
	prismQuant := ModelAsset{Name: "Muse-Glimmer-PTQ1_0.gguf", Format: "gguf", FileType: &ft, Available: true}
	if !CompatibleStandaloneEngine(prismQuant, prismB12397) || CompatibleStandaloneEngine(prismQuant, upstreamB13722) {
		t.Fatal("expected Prism-only quantization to remain exclusive to PrismML")
	}
}

func TestDefaultEnginePrefersOfficialLlamaOverPrism(t *testing.T) {
	capAt := "2026-12-27T01:25:00Z"
	prism := EngineAsset{
		Name:         "llama.cpp · PrismML · b12397",
		Family:       "llama-cpp",
		Version:      "prism-b12397-30256a2",
		Distribution: "PrismML",
		IsDefault:    true,
	}
	official := EngineAsset{
		Name:         "llama.cpp · b13722",
		Family:       "llama-cpp",
		Version:      "b13722",
		Distribution: "ggml-org",
		IsDefault:    true,
	}

	if got := defaultRegistryEngineName([]EngineAsset{prism, official}); got != official.Name {
		t.Fatalf("defaultRegistryEngineName = %q, want %q", got, official.Name)
	}
	if got := defaultRegistryEngineName([]EngineAsset{prism}); got != prism.Name {
		t.Fatalf("defaultRegistryEngineName prism-only = %q, want %q", got, prism.Name)
	}

	qwen3 := ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen3", Available: true, SizeBytes: ptr(int64(5 * catalog.GiB))}
	sel := SelectDefaultRunnableModel([]ModelAsset{qwen3}, []EngineAsset{prism, official}, DefaultModelSelectOptions{
		Snapshot:   testMac64Snapshot(32),
		CapturedAt: &capAt,
	})
	if !sel.Found || sel.Engine.Name != official.Name {
		t.Fatalf("expected official llama.cpp ahead of PrismML, got %+v", sel.Engine.Name)
	}
}

func TestSummarizeLogTailLinesPreservesRootCause(t *testing.T) {
	raw := strings.Join([]string{
		"0.03.790.522 I srv  llama_server: initializing ...",
		"0.03.790.529 I cmn  common_param: common_params_print_info: verbosity = 3 (adjust with the `-lv N` CLI arg)",
		"0.03.790.847 W srv  server_setup: security: no API key is set and CORS allows all origins (see https://github.com/ggml-org/llama.cpp/pull/25655)",
		"0.03.792.390 I srv    load_model: loading model '/Users/xd/.inferyard/models/model-muse-glimmer-1.5-30b-ud-q4kxl/Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf'",
		"0.03.880.343 E llama_model_load: error loading model: error loading model vocabulary: unknown pre-tokenizer type: 'inkling2'",
		"0.03.880.347 E llama_model_load_from_file_impl: failed to load model",
		"0.03.880.349 E cmn  common_init_: failed to load model '/Users/xd/.inferyard/models/model-muse-glimmer-1.5-30b-ud-q4kxl/Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf'",
		"0.03.880.350 E srv    load_model: failed to load model, '/Users/xd/.inferyard/models/model-muse-glimmer-1.5-30b-ud-q4kxl/Muse-Glimmer-1.5-30B-UD-Q4_K_XL.gguf'",
		"0.03.880.351 I srv    operator(): operator(): cleaning up before exit...",
		"0.03.880.574 E srv  server_run_i: exiting due to model loading error",
	}, "\n")

	for _, maxLines := range []int{8, exitNoticeLogTailLines} {
		lines := summarizeLogTailLines(raw, maxLines)
		joined := strings.Join(lines, "\n")
		if !strings.Contains(joined, "unknown pre-tokenizer type: 'inkling2'") {
			t.Fatalf("maxLines=%d lost root cause line: %q", maxLines, joined)
		}
		if strings.Contains(joined, "...ma_model_load_from_file_impl") {
			t.Fatalf("maxLines=%d mid-line truncated output: %q", maxLines, joined)
		}
		if len(joined) > maxLogTailSummaryBytes {
			t.Fatalf("maxLines=%d exceeded budget: %d > %d", maxLines, len(joined), maxLogTailSummaryBytes)
		}
	}

	// Oversized trailing line is individually capped so earlier error lines still fit.
	huge := strings.Repeat("x", maxErrorDetailBytes*3)
	over := "first real error: bad vocab\n" + huge
	lines := summarizeLogTailLines(over, 8)
	if len(lines) != 2 || lines[0] != "first real error: bad vocab" || len(lines[1]) > maxErrorDetailBytes {
		t.Fatalf("unexpected oversized-line summary: %#v", lines)
	}
}

func TestBundledCatalogGGUFVerifiedLlamaMatrix(t *testing.T) {
	restore := SetTestHostDarwinHardware(func() (string, string) { return "26.4", "Apple M5 Pro" })
	defer restore()

	repo, _ := BundledCatalogData()
	if repo == nil || len(repo.Models) == 0 {
		t.Fatal("expected bundled model catalog")
	}
	emb := enginecatalog.Embedded()
	_, upRel := emb.MustTrack("llama-cpp-upstream")
	_, prismRel := emb.MustTrack("llama-cpp-prism")

	upstream := EngineAsset{
		Name:         "llama.cpp · " + upRel.Version,
		Family:       "llama-cpp",
		Version:      upRel.Version,
		Distribution: upRel.Distribution,
		Backend:      "metal",
		IsDefault:    true,
	}
	prism := EngineAsset{
		Name:         "llama.cpp · PrismML · " + prismRel.Version,
		Family:       "llama-cpp",
		Version:      prismRel.Version,
		Distribution: prismRel.Distribution,
		Backend:      "metal",
		IsDefault:    true,
	}
	// Put PrismML first to simulate a more recently installed PrismML fork.
	bothEngines := []EngineAsset{prism, upstream}
	capAt := "2026-12-27T01:25:00Z"
	snap := testMac64Snapshot(64)

	ggufChecked := 0
	for _, fam := range repo.Models {
		for _, art := range fam.Artifacts {
			if art.Format != "gguf" {
				continue
			}
			hasLlamaProfile := slices.ContainsFunc(art.Profiles, func(p catalog.RawProfile) bool {
				return p.Engine == "llama-cpp"
			})
			if !hasLlamaProfile {
				continue
			}
			ggufChecked++

			sizeBytes := art.DownloadBytes
			if sizeBytes <= 0 {
				sizeBytes = 4 * catalog.GiB
			}
			m := ModelAsset{
				Name:         strings.Join([]string{art.ID, art.Title.En, art.Quantization}, " "),
				Format:       art.Format,
				Architecture: strings.ToLower(fam.Architecture),
				SizeBytes:    &sizeBytes,
				Available:    true,
			}

			if IsPrismOnlyGGUF(m) {
				if !CompatibleStandaloneEngine(m, prism) || CompatibleStandaloneEngine(m, upstream) {
					t.Errorf("%s: Prism-only GGUF must match PrismML (%s) only, not upstream (%s)", art.ID, prism.Version, upstream.Version)
				}
				ranked := RankedModelEngines(m, bothEngines, ModelEvidenceSummary{})
				if len(ranked) != 1 || ranked[0].Name != prism.Name {
					t.Errorf("%s: RankedModelEngines = %+v, want only %q", art.ID, ranked, prism.Name)
				}
				auto := provisioning.ResolveAutoInstallEngine(provisioning.AutoEngineResolveRequest{
					Format: "gguf", CatalogID: art.ID, Name: art.Title.En + " " + art.Quantization,
					Architecture: fam.Architecture, GOOS: "darwin", GOARCH: "arm64",
				})
				if !auto.RequiresPrism || auto.Build.Distribution != prismRel.Distribution {
					t.Errorf("%s: ResolveAutoInstallEngine expected PrismML, got %+v", art.ID, auto)
				}
				continue
			}

			if !CompatibleStandaloneEngine(m, upstream) {
				t.Errorf("%s (arch=%q): expected verified upstream %s to be compatible", art.ID, fam.Architecture, upstream.Version)
			}
			if (IsQwen4GGUF(m) || IsInkling2LlamaGGUF(m)) && CompatibleStandaloneEngine(m, prism) {
				t.Errorf("%s (arch=%q): verified PrismML %s must be rejected", art.ID, fam.Architecture, prism.Version)
			}

			ranked := RankedModelEngines(m, bothEngines, ModelEvidenceSummary{})
			if len(ranked) == 0 || ranked[0].Name != upstream.Name {
				t.Errorf("%s: RankedModelEngines with PrismML first picked %+v, want %q first", art.ID, ranked, upstream.Name)
			}
			sel := SelectDefaultRunnableModel([]ModelAsset{m}, bothEngines, DefaultModelSelectOptions{
				Snapshot:   snap,
				CapturedAt: &capAt,
			})
			if !sel.Found || sel.Engine.Name != upstream.Name {
				t.Errorf("%s: SelectDefaultRunnableModel with PrismML first picked %q, want %q", art.ID, sel.Engine.Name, upstream.Name)
			}

			auto := provisioning.ResolveAutoInstallEngine(provisioning.AutoEngineResolveRequest{
				Format: "gguf", CatalogID: art.ID, Name: art.Title.En + " " + art.Quantization,
				Architecture: fam.Architecture, GOOS: "darwin", GOARCH: "arm64",
			})
			if auto.RequiresPrism || auto.Build.Distribution != upRel.Distribution {
				t.Errorf("%s: ResolveAutoInstallEngine expected upstream %q, got %+v", art.ID, upRel.Distribution, auto)
			}
			if IsQwen4GGUF(m) || IsInkling2LlamaGGUF(m) {
				winAuto := provisioning.ResolveAutoInstallEngine(provisioning.AutoEngineResolveRequest{
					Format: "gguf", CatalogID: art.ID, Name: art.Title.En + " " + art.Quantization,
					Architecture: fam.Architecture, GOOS: "windows", GOARCH: "amd64",
				})
				if winAuto.Build.Distribution == prismRel.Distribution {
					t.Errorf("%s: windows/amd64 must not fall back to PrismML, got %+v", art.ID, winAuto)
				}
			}
		}
	}
	if ggufChecked == 0 {
		t.Fatal("expected at least one bundled GGUF model with llama-cpp profile")
	}
}
