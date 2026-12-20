package pages

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"pgregory.net/rapid"
)

// INF-SUI1-c7611ebd-19: zero-model engines excluded from catalog filter (unless active) and Supported Models CTA disabled.
func TestPropZeroModelEngineFilterExclusionAndDisabledCTA(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		active := rapid.SampledFrom(append([]string{"all"}, catalogEngineFilterOrder...)).Draw(rt, "active")
		covered := rapid.SliceOfDistinct(
			rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "vllm", "polystrata", "omlx"}),
			func(x string) string { return x },
		).Draw(rt, "covered")
		if len(covered) == 0 {
			covered = []string{"llama-cpp"}
		}

		var fams []inferyard.ModelCatalogFamily
		for i, eng := range covered {
			fmtStr := "directory"
			if eng == "llama-cpp" {
				fmtStr = "gguf"
			} else if eng == "polystrata" {
				fmtStr = "strata_pack"
			}
			v := inferyard.ModelCatalogVariant{
				ID:            fmt.Sprintf("v-%d", i),
				Engine:        eng,
				Format:        fmtStr,
				DownloadBytes: 2 << 30,
				URL:           "https://example.com/m",
			}
			fams = append(fams, inferyard.ModelCatalogFamily{
				ID:          fmt.Sprintf("f-%d", i),
				Title:       fmt.Sprintf("Model %d", i),
				BestVariant: v,
				Variants:    []inferyard.ModelCatalogVariant{v},
			})
		}
		snap := inferyard.ModelCatalogSnapshot{Families: fams}
		s := readyState("models")
		got := s.catalogEngineFilterFamilies(core.LocalNodeID, snap, active)

		// Relative order of catalogEngineFilterOrder must be preserved.
		prevIdx := -1
		for _, f := range got {
			idx := slices.Index(catalogEngineFilterOrder, f)
			if idx <= prevIdx {
				rt.Fatalf("catalogEngineFilterFamilies order broken: %v", got)
			}
			prevIdx = idx
		}
		// Every family with 0 supported models != active must be excluded; active (if in order) must be retained.
		for _, f := range catalogEngineFilterOrder {
			cnt := s.cachedSupportedModelsCount(core.LocalNodeID, snap, f, "")
			present := slices.Contains(got, f)
			if f == active && !present {
				rt.Fatalf("active filter %q excluded from %v", active, got)
			}
			if f != active && cnt == 0 && present {
				rt.Fatalf("zero-model engine %q wrongly included in %v", f, got)
			}
			if cnt > 0 && !present {
				rt.Fatalf("non-zero engine %q (%d models) wrongly excluded from %v", f, cnt, got)
			}
		}

		// Zero-model engine (strata) renders disabled Supported Models button with non-empty tooltip.
		zeroFam := rapid.SampledFrom([]string{"strata", "ninfer"}).Draw(rt, "zeroFam")
		s.selected = "engines"
		s.ensureModelCatalogUI().snapshots = map[string]inferyard.ModelCatalogSnapshot{core.LocalNodeID: snap}
		var tip string
		tt := renderThemed(func() {
			tip = supportedModelsEmptyTooltip(zeroFam)
			ui.Row().Style(style.Width(400), style.Padding(8)).Children(func() {
				s.renderSupportedModelsButton(engineFamilyGroup{FamilyID: zeroFam, Title: zeroFam}, zeroFam)
			})
		}, 480, 140)
		defer tt.Close()
		settleFrames(tt)
		if strings.TrimSpace(tip) == "" {
			rt.Fatalf("empty supportedModelsEmptyTooltip(%q)", zeroFam)
		}
		wantAria := trf("models.engine.action.supported_models_label", "name", zeroFam)
		btn, ok := tt.AccessByRole(ui.RoleButton, wantAria)
		if !ok || !btn.Disabled {
			rt.Fatalf("zero-model engine %q Supported Models button ok=%v disabled=%v", zeroFam, ok, btn.Disabled)
		}
		tt.ClickAt(btn.Bounds.Center())
		tt.Frame()
		if canonicalPageID(s.selected) != "engines" {
			rt.Fatalf("clicking disabled Supported Models button navigated to %q", s.selected)
		}
	})
}

// INF-SUI1-705ebf2b-31: stabilizeCatalogFamilyOrder prevents mid-browse drift and resets on scope change; paginateModelSlice clamps bounds.
func TestPropCatalogFamilyOrderStabilityAndScopeReset(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		st := &catalogDisplayOrderState{}
		allIDs := []string{"a", "b", "c", "d", "e", "f"}
		steps := rapid.IntRange(2, 8).Draw(rt, "steps")
		var prevScope string
		var prevOrder []string

		for step := range steps {
			scope := rapid.SampledFrom([]string{"scope-1", "scope-2"}).Draw(rt, fmt.Sprintf("scope_%d", step))
			ids := rapid.SliceOfDistinct(rapid.SampledFrom(allIDs), func(x string) string { return x }).Draw(rt, fmt.Sprintf("ids_%d", step))
			fams := make([]inferyard.ModelCatalogFamily, len(ids))
			for i, id := range ids {
				fams[i] = inferyard.ModelCatalogFamily{ID: id, Title: fmt.Sprintf("%s-%d", id, step)}
			}
			got := stabilizeCatalogFamilyOrder(st, scope, fams)

			// 1. Exact permutation with latest payloads.
			if len(got) != len(fams) {
				rt.Fatalf("step %d len=%d want=%d", step, len(got), len(fams))
			}
			gotIDs := make([]string, len(got))
			seen := map[string]bool{}
			for i, fam := range got {
				if seen[fam.ID] {
					rt.Fatalf("duplicate family ID %q", fam.ID)
				}
				seen[fam.ID] = true
				gotIDs[i] = fam.ID
				wantTitle := fmt.Sprintf("%s-%d", fam.ID, step)
				if fam.Title != wantTitle {
					rt.Fatalf("stale payload for %q: got %q want %q", fam.ID, fam.Title, wantTitle)
				}
			}

			// 2. Unchanged scope preserves relative order of shared pairs.
			if step > 0 && scope == prevScope && len(prevOrder) > 1 && len(gotIDs) > 1 {
				for i := 0; i < len(prevOrder); i++ {
					for j := i + 1; j < len(prevOrder); j++ {
						ai := slices.Index(gotIDs, prevOrder[i])
						aj := slices.Index(gotIDs, prevOrder[j])
						if ai >= 0 && aj >= 0 && ai > aj {
							rt.Fatalf("mid-browse card drift under scope %q: (%s,%s) inverted %v -> %v",
								scope, prevOrder[i], prevOrder[j], prevOrder, gotIDs)
						}
					}
				}
			}

			// 3. Scope change adopts fresh input order.
			if step > 0 && scope != prevScope && len(fams) > 1 {
				for i, id := range ids {
					if gotIDs[i] != id {
						rt.Fatalf("scope change %q->%q did not adopt fresh order: got=%v want=%v", prevScope, scope, gotIDs, ids)
					}
				}
			}
			if len(fams) > 1 {
				prevScope = scope
				prevOrder = gotIDs
			}
		}

		// 4. paginateModelSlice clamping.
		nItems := rapid.IntRange(0, 30).Draw(rt, "nItems")
		page := rapid.IntRange(-5, 20).Draw(rt, "page")
		pageSize := rapid.IntRange(-2, 10).Draw(rt, "pageSize")
		items := make([]int, nItems)
		sub, curPage, totalPages := paginateModelSlice(items, &page, pageSize)
		effSize := pageSize
		if effSize <= 0 {
			effSize = 4
		}
		if curPage != page || page < 0 || (totalPages > 0 && page >= totalPages) || (totalPages == 0 && page != 0) {
			rt.Fatalf("paginateModelSlice bad page clamp: page=%d curPage=%d totalPages=%d", page, curPage, totalPages)
		}
		if len(sub) > effSize {
			rt.Fatalf("paginateModelSlice returned %d items > pageSize %d", len(sub), effSize)
		}
	})
}

// INF-SUI1-c8880e0b-46: model-engine compatibility matrix & starter installed detection.
func TestPropModelEngineCompatibilityAndStarterMatchInvariants(t *testing.T) {
	formats := []string{"gguf", "directory", "strata_pack", ""}
	families := []string{"llama-cpp", "mlx-lm", "omlx", "polystrata", "strata", "vllm", "ninfer", ""}
	backends := []string{"metal", "cuda", "cpu", "vulkan", "rocm", ""}
	kinds := []string{"local_installation", "binary", ""}

	rapid.Check(t, func(rt *rapid.T) {
		m := core.ModelAsset{
			Name:         rapid.SampledFrom([]string{"qwen3-8b.gguf", "gemma-dir", "strata-model", ""}).Draw(rt, "mName"),
			Format:       rapid.SampledFrom(formats).Draw(rt, "mFmt"),
			Architecture: rapid.SampledFrom([]string{"", "qwen2", "llama"}).Draw(rt, "mArch"),
			Available:    rapid.Bool().Draw(rt, "mAvail"),
		}
		eng := core.EngineAsset{
			Name:    rapid.SampledFrom([]string{"eng-1", "llama-server", ""}).Draw(rt, "eName"),
			Family:  rapid.SampledFrom(families).Draw(rt, "eFam"),
			Backend: rapid.SampledFrom(backends).Draw(rt, "eBack"),
			Kind:    rapid.SampledFrom(kinds).Draw(rt, "eKind"),
		}

		benchOK := compatibleBenchmarkEngine(m, eng)
		s := readyState("models")
		s.registry = core.Registry{Engines: []core.EngineAsset{eng}, Models: []core.ModelAsset{m}}
		standaloneOK := s.compatibleStandaloneEngine(m, eng)

		if eng.Family == "llama-cpp" && (m.Format == "directory" || m.Format == "strata_pack") && benchOK {
			rt.Fatalf("llama-cpp accepted %q model", m.Format)
		}
		if (eng.Family == "vllm" || eng.Family == "mlx-lm" || eng.Family == "omlx") && (m.Format == "strata_pack" || m.Format == "gguf") && benchOK {
			rt.Fatalf("directory engine %q accepted %q model", eng.Family, m.Format)
		}
		if eng.Family == "strata" && m.Format == "gguf" && benchOK {
			rt.Fatalf("strata accepted regular gguf model %+v", m)
		}
		if eng.Family == "ninfer" && benchOK {
			rt.Fatalf("ninfer falsely accepted benchmark model")
		}
		if eng.Family != "" && eng.Family != "llama-cpp" && eng.Family != "ninfer" && eng.Family != "strata" {
			if benchOK != core.CompatibleStandaloneEngine(m, eng) {
				rt.Fatalf("managed family %q benchOK=%v != core.CompatibleStandaloneEngine=%v", eng.Family, benchOK, standaloneOK)
			}
		}
		if standaloneOK != core.CompatibleStandaloneEngine(m, s.engineAssetForCompat(eng)) {
			rt.Fatalf("compatibleStandaloneEngine disagreed with core.CompatibleStandaloneEngine")
		}

		// isStarterOptionInstalled returns false when no available matching model or no matching engine exists.
		emptyState := readyState("overview")
		opt := starterOption{Engine: "llama-cpp", ModelID: "qwen3-8b", ModelTitle: "Qwen3 8B"}
		if emptyState.isStarterOptionInstalled(opt) {
			rt.Fatalf("isStarterOptionInstalled=true on empty registry")
		}
		emptyState.registry.Engines = []core.EngineAsset{{Name: "llama", Family: "llama-cpp"}}
		emptyState.registry.Models = []core.ModelAsset{{Name: "qwen3-8b.gguf", Format: "gguf", Available: false}}
		if emptyState.isStarterOptionInstalled(opt) {
			rt.Fatalf("isStarterOptionInstalled=true when model Available=false")
		}
	})
}

// INF-SUI1-bed83283-81: CUDA build preference, platform precedence, multi-variant local catalog visibility, NVIDIA GPU detection.
func TestPropEngineBuildCUDAPreferenceAndMultiVariantVisibility(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. pickEngineBuildForIDPref: exact wantID wins; else preferCUDA picks CUDA build when present.
		nBuilds := rapid.IntRange(1, 5).Draw(rt, "nBuilds")
		builds := make([]core.EnginePlatformBuild, nBuilds)
		hasCUDA := false
		for i := range nBuilds {
			variant := rapid.SampledFrom([]string{"cpu", "cuda-12.4", "vulkan", "metal"}).Draw(rt, fmt.Sprintf("var_%d", i))
			if strings.Contains(variant, "cuda") {
				hasCUDA = true
			}
			builds[i] = core.EnginePlatformBuild{ID: fmt.Sprintf("b-%d", i), Platform: "linux/amd64", Variant: variant}
		}
		wantMatch := rapid.Bool().Draw(rt, "wantMatch")
		preferCUDA := rapid.Bool().Draw(rt, "preferCUDA")
		wantID := "missing-id"
		if wantMatch {
			wantID = builds[rapid.IntRange(0, nBuilds-1).Draw(rt, "matchIdx")].ID
		}
		picked := pickEngineBuildForIDPref(wantID, builds, preferCUDA)
		if wantMatch {
			if picked.ID != wantID {
				rt.Fatalf("wantID=%q matched build ignored, got %q", wantID, picked.ID)
			}
		} else if preferCUDA && hasCUDA && !isCUDAEngineBuild(picked) {
			rt.Fatalf("preferCUDA=true failed to pick CUDA build, got %+v", picked)
		}

		// 2. resolveEnginePlatform precedence: saved > host > "any" > platforms[0].
		plats := rapid.SliceOfDistinct(
			rapid.SampledFrom([]string{"darwin/arm64", "linux/amd64", "windows/amd64", "any"}),
			func(x string) string { return x },
		).Draw(rt, "plats")
		if len(plats) == 0 {
			plats = []string{"linux/amd64"}
		}
		saved := rapid.SampledFrom([]string{"", "darwin/arm64", "linux/amd64", "unknown"}).Draw(rt, "saved")
		host := rapid.SampledFrom([]string{"", "linux/amd64", "windows/amd64", "unknown"}).Draw(rt, "host")
		gotPlat := resolveEnginePlatform(saved, host, plats)
		if !slices.Contains(plats, gotPlat) {
			rt.Fatalf("resolveEnginePlatform returned %q not in %v", gotPlat, plats)
		}
		wantPlat := plats[0]
		switch {
		case saved != "" && slices.Contains(plats, saved):
			wantPlat = saved
		case host != "" && slices.Contains(plats, host):
			wantPlat = host
		case slices.Contains(plats, "any"):
			wantPlat = "any"
		}
		if gotPlat != wantPlat {
			rt.Fatalf("resolveEnginePlatform(%q,%q,%v)=%q want=%q", saved, host, plats, gotPlat, wantPlat)
		}

		// 3. shouldShowLocalCatalogFamily stays true when another platform variant isn't installed yet.
		s := readyState("engines")
		s.registry.Engines = []core.EngineAsset{{Name: "llama-cpu", Family: "llama-cpp", Version: "b5000", Distribution: "cpu"}}
		rel := core.EngineRelease{
			ID: "b5000", Version: "b5000",
			Builds: []core.EnginePlatformBuild{
				{ID: "cpu", Platform: "linux/amd64", Variant: "cpu", AcquireMode: core.EngineAcquireDirect, Artifacts: []core.EngineArtifact{{URL: "https://ex/cpu.tgz"}}},
				{ID: "cuda", Platform: "linux/amd64", Variant: "cuda", AcquireMode: core.EngineAcquireDirect, Artifacts: []core.EngineArtifact{{URL: "https://ex/cuda.tgz"}}},
			},
		}
		fam := core.EngineFamilyCatalog{ID: "llama-cpp", Releases: []core.EngineRelease{rel}}
		if !s.shouldShowLocalCatalogFamily(s.ensureDownloadsUI(), fam, []core.EngineRelease{rel}, "linux/amd64") {
			rt.Fatalf("shouldShowLocalCatalogFamily hid llama-cpp while CUDA variant not installed")
		}

		// 4. hardwareHasNVIDIAGPU detects NVIDIA vendor/name.
		vendor := rapid.SampledFrom([]string{"NVIDIA", "AMD", "Apple", ""}).Draw(rt, "vendor")
		gpuName := rapid.SampledFrom([]string{"RTX 4090", "Radeon RX 7900", "Apple M4"}).Draw(rt, "gpuName")
		hw := deviceObject{"gpu": map[string]any{"devices": []any{map[string]any{"vendor": vendor, "name": gpuName}}}}
		wantNV := vendor == "NVIDIA" || strings.Contains(strings.ToLower(gpuName), "rtx")
		if got := hardwareHasNVIDIAGPU(hw); got != wantNV {
			rt.Fatalf("hardwareHasNVIDIAGPU(%q, %q)=%v want=%v", vendor, gpuName, got, wantNV)
		}
	})
}

// INF-SUI1-39e90b89-86: reconcileCandidateSelection idempotence, engine-before-model clearing, history rerun disambiguation, CoveredPaths.
func TestPropCandidateSelectionReconciliationAndHistoryRerunDisambiguation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		engA := core.EngineAsset{Name: "llama-a", Family: "llama-cpp"}
		engB := core.EngineAsset{Name: "llama-b", Family: "llama-cpp"}
		engMLX := core.EngineAsset{Name: "mlx-1", Family: "mlx-lm"}
		modGGUF := core.ModelAsset{Name: "m-gguf", Format: "gguf", Available: true, Path: "/m/a.gguf"}
		modDir := core.ModelAsset{Name: "m-dir", Format: "directory", Available: true, Path: "/m/dir"}
		modUnavail := core.ModelAsset{Name: "m-dead", Format: "gguf", Available: false, Path: "/m/dead.gguf"}
		modStrata := core.ModelAsset{Name: "m-strata", Format: "strata_pack", Available: true, Path: "/m/s", CoveredPaths: []string{"/m/s/weights.bin"}}

		eligA := rapid.SampledFrom([]string{core.EngineCheckEligible, core.EngineCheckIneligible}).Draw(rt, "eligA")
		eligMLX := rapid.SampledFrom([]string{core.EngineCheckEligible, core.EngineCheckIneligible}).Draw(rt, "eligMLX")
		initEng := rapid.SampledFrom([]string{"", "llama-a", "mlx-1", "ghost-eng"}).Draw(rt, "initEng")
		initMod := rapid.SampledFrom([]string{"", "m-gguf", "m-dir", "m-dead", "ghost-mod"}).Draw(rt, "initMod")

		s := readyState("benchmarks")
		s.registry = core.Registry{
			Engines: []core.EngineAsset{engA, engMLX},
			Models:  []core.ModelAsset{modGGUF, modDir, modUnavail, modStrata},
		}
		s.checks = core.EngineCheckOverview{
			Supported: true,
			Engines: map[string]core.EngineEligibility{
				"llama-a": {State: eligA, Family: "llama-cpp"},
				"mlx-1":   {State: eligMLX, Family: "mlx-lm"},
			},
		}
		s.engine, s.model = initEng, initMod

		s.reconcileCandidateSelection()
		if (s.engine == "" || s.eligibility(s.engine).State == core.EngineCheckIneligible) && s.model != "" {
			rt.Fatalf("model %q remained selected with empty/ineligible engine %q", s.model, s.engine)
		}
		if s.model != "" {
			m, ok := s.findModelAsset(s.model)
			if !ok || !m.Available || !s.compatibleModel(m) {
				rt.Fatalf("reconcileCandidateSelection left invalid/incompatible model %q for engine %q", s.model, s.engine)
			}
		}
		// Idempotence.
		e1, m1 := s.engine, s.model
		s.reconcileCandidateSelection()
		if s.engine != e1 || s.model != m1 {
			rt.Fatalf("reconcileCandidateSelection not idempotent: (%q,%q) -> (%q,%q)", e1, m1, s.engine, s.model)
		}

		// History rerun disambiguation: two peer engines in same family with no default & no model -> ambiguous -> "".
		s2 := newRegistryState("benchmarks", []core.EngineAsset{engA, engB}, []core.ModelAsset{modGGUF, modStrata})
		gotEng, gotMod := s2.resolveHistoryRerunSelection(core.RunSummary{EngineFamily: ptr("llama-cpp")})
		if gotEng != "" || gotMod != "" {
			rt.Fatalf("ambiguous family peers returned (%q,%q), want (\"\",\"\")", gotEng, gotMod)
		}
		// When both eng and mod returned, usable + compatible must hold.
		s3 := newRegistryState("benchmarks", []core.EngineAsset{engA, engMLX}, []core.ModelAsset{modGGUF, modDir, modStrata})
		sum := rapid.SampledFrom([]core.RunSummary{
			{EngineFamily: ptr("llama-cpp"), ModelPath: ptr("/m/a.gguf")},
			{EngineFamily: ptr("mlx-lm"), ModelName: ptr("m-dir")},
			{Engine: ptr("prism_llama_server_v1"), ModelPath: ptr("/m/a.gguf")},
		}).Draw(rt, "runSum")
		rEng, rMod := s3.resolveHistoryRerunSelection(sum)
		if rEng != "" && rMod != "" {
			ea, okE := s3.findEngineAsset(rEng)
			ma, okM := s3.findModelAsset(rMod)
			if !okE || !okM || !s3.isBenchmarkEngineUsable(rEng) || !compatibleBenchmarkEngine(ma, ea) {
				rt.Fatalf("resolveHistoryRerunSelection returned unusable/incompatible (%q,%q)", rEng, rMod)
			}
		}
		// pathEqualsOrContains matches exact path and subpaths, rejects sibling prefixes.
		baseDir := filepath.Join("m", "s")
		if !pathEqualsOrContains(baseDir, filepath.Join(baseDir, "weights.bin")) ||
			pathEqualsOrContains(baseDir, filepath.Join("m", "s2", "weights.bin")) {
			rt.Fatalf("pathEqualsOrContains boundary failure")
		}
	})
}

// INF-SUI1-75b32c3c-89: isCatalogEngineReleaseInstalled version normalization, eligibility guard, and family isolation.
func TestPropCatalogEngineReleaseInstalledVersionNormalization(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		fam := rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "vllm", "omlx"}).Draw(rt, "fam")
		otherFam := rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "vllm", "omlx"}).Draw(rt, "otherFam")
		relVer := rapid.SampledFrom([]string{"", "b5000", "v0.24.0", "0.8.5"}).Draw(rt, "relVer")
		installedVer := rapid.SampledFrom([]string{"b5000", "B5000", "v0.24.0", "0.24.0", "  v0.8.5 ", "9.9.9"}).Draw(rt, "instVer")
		elState := rapid.SampledFrom([]string{core.EngineCheckEligible, core.EngineCheckIneligible, ""}).Draw(rt, "elState")

		// 1. Empty registry -> always false.
		sEmpty := readyState("engines")
		if sEmpty.isCatalogEngineReleaseInstalled(fam, core.EngineRelease{Version: relVer}) {
			rt.Fatalf("empty registry reported %q installed", fam)
		}

		// 2. Different family never cross-matches.
		if otherFam != fam {
			sOther := readyState("engines")
			sOther.registry.Engines = []core.EngineAsset{{Name: "other-eng", Family: otherFam, Version: relVer}}
			if sOther.isCatalogEngineReleaseInstalled(fam, core.EngineRelease{Version: relVer}) {
				rt.Fatalf("cross-family match: %q matched %q", otherFam, fam)
			}
		}

		// 3. Same family: empty relVer -> true; normalized version match -> true; el.Release trusted ONLY when Eligible.
		s := readyState("engines")
		s.registry.Engines = []core.EngineAsset{{Name: "eng-x", Family: fam, Version: installedVer}}
		got := s.isCatalogEngineReleaseInstalled(fam, core.EngineRelease{Version: relVer})
		wantNorm := normalizeCatalogEngineVersion(relVer)
		instNorm := normalizeCatalogEngineVersion(installedVer)
		want := wantNorm == "" || wantNorm == instNorm
		if got != want {
			rt.Fatalf("isCatalogEngineReleaseInstalled(%q, rel=%q, inst=%q)=%v want=%v", fam, relVer, installedVer, got, want)
		}

		// Eligibility Release field trusted ONLY when State == EngineCheckEligible.
		sEl := readyState("engines")
		sEl.registry.Engines = []core.EngineAsset{{Name: "eng-el", Family: fam, Version: "0.0.1"}}
		sEl.checks = core.EngineCheckOverview{
			Supported: true,
			Engines:   map[string]core.EngineEligibility{"eng-el": {State: elState, Release: "v1.2.3"}},
		}
		gotEl := sEl.isCatalogEngineReleaseInstalled(fam, core.EngineRelease{Version: "1.2.3"})
		if gotEl != (elState == core.EngineCheckEligible) {
			rt.Fatalf("el.Release with state=%q returned %v want %v", elState, gotEl, elState == core.EngineCheckEligible)
		}
	})
}
