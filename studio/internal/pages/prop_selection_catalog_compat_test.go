package pages

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/engine"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"pgregory.net/rapid"
)

type pre11EngineCatalogProvider struct {
	fam core.EngineFamilyCatalog
}

func (p pre11EngineCatalogProvider) FamilyID() string               { return p.fam.ID }
func (p pre11EngineCatalogProvider) Catalog() core.EngineFamilyCatalog { return p.fam }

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
			fmtStr := pick(eng == "llama-cpp", "gguf", pick(eng == "polystrata", "strata_pack", "directory"))
			v := inferyard.ModelCatalogVariant{ID: fmt.Sprintf("v-%d", i), Engine: eng, Format: fmtStr, DownloadBytes: 2 << 30, URL: "https://example.com/m"}
			fams = append(fams, inferyard.ModelCatalogFamily{ID: fmt.Sprintf("f-%d", i), Title: fmt.Sprintf("Model %d", i), BestVariant: v, Variants: []inferyard.ModelCatalogVariant{v}})
		}
		snap := inferyard.ModelCatalogSnapshot{Families: fams}
		s := readyState("models")
		got := s.catalogEngineFilterFamilies(core.LocalNodeID, snap, active)

		prevIdx := -1
		for _, f := range got {
			idx := slices.Index(catalogEngineFilterOrder, f)
			if idx <= prevIdx {
				rt.Fatalf("catalogEngineFilterFamilies order broken: %v", got)
			}
			prevIdx = idx
		}
		for _, f := range catalogEngineFilterOrder {
			cnt := s.supportedModelsCount(core.LocalNodeID, snap, f, "")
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

		zeroFam := rapid.SampledFrom([]string{"strata", "ninfer"}).Draw(rt, "zeroFam")
		s.selected = "engines"
		s.ensureModelCatalogUI().snapshots = map[string]inferyard.ModelCatalogSnapshot{core.LocalNodeID: snap}
		tt := renderThemed(func() {
			ui.Row().Style(style.Width(400), style.Padding(8)).Children(func() {
				s.renderSupportedModelsButton(engineFamilyGroup{FamilyID: zeroFam, Title: zeroFam}, zeroFam)
			})
		}, 480, 140)
		defer tt.Close()
		settleFrames(tt)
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

func TestPropCatalogFamilyOrderStabilityAndScopeReset(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		allIDs := []string{"a", "b", "c", "d", "e"}
		steps := rapid.IntRange(2, 6).Draw(rt, "steps")

		s := readyState("models")
		s.registry.Engines = []core.EngineAsset{{Name: "llama-1", Family: "llama-cpp", Backend: "cpu"}}
		s.checks = eligibleChecks(s.registry.Engines...)
		st := s.ensureModelCatalogUI()
		st.snapshots = map[string]inferyard.ModelCatalogSnapshot{}
		dl := s.ensureDownloadsUI()

		tt := renderThemed(func() {
			s.renderLocalUnifiedModelCatalog(dl)
		}, 960, 900)
		defer tt.Close()

		var prevScope bool
		var prevOrder []string
		for step := range steps {
			onlyCompat := rapid.Bool().Draw(rt, fmt.Sprintf("onlyCompat_%d", step))
			ids := rapid.SliceOfDistinct(rapid.SampledFrom(allIDs), func(x string) string { return x }).Draw(rt, fmt.Sprintf("ids_%d", step))
			if len(ids) < 2 {
				ids = []string{"a", "b"}
			}
			fams := make([]inferyard.ModelCatalogFamily, len(ids))
			for i, id := range ids {
				v := inferyard.ModelCatalogVariant{
					ID: fmt.Sprintf("v-%s-%d", id, step), Engine: "llama-cpp", Format: "gguf",
					DownloadBytes: 2 << 30, URL: "https://example.com/" + id + ".gguf",
					Fit: catalog.FitResult{Level: catalog.FitOptimal, Backend: "cpu"},
				}
				fams[i] = inferyard.ModelCatalogFamily{
					ID: id, Title: fmt.Sprintf("FamToken_%s_%d", id, step), CurationTier: "verified",
					BestVariant: v, Variants: []inferyard.ModelCatalogVariant{v},
				}
			}
			st.onlyCompatible = onlyCompat
			st.snapshots["local"] = inferyard.ModelCatalogSnapshot{Families: fams}
			settleFrames(tt)

			var gotIDs []string
			seen := map[string]bool{}
			for _, node := range tt.AccessAll() {
				for _, id := range ids {
					tok := fmt.Sprintf("FamToken_%s_%d", id, step)
					if !seen[id] && strings.Contains(node.Name, tok) {
						seen[id] = true
						gotIDs = append(gotIDs, id)
					}
				}
			}
			if len(gotIDs) != len(ids) {
				rt.Fatalf("step %d rendered %d/%d families with latest payload: got=%v want=%v", step, len(gotIDs), len(ids), gotIDs, ids)
			}
			if step > 0 && onlyCompat == prevScope {
				for i := 0; i < len(prevOrder); i++ {
					for j := i + 1; j < len(prevOrder); j++ {
						ai := slices.Index(gotIDs, prevOrder[i])
						aj := slices.Index(gotIDs, prevOrder[j])
						if ai >= 0 && aj >= 0 && ai > aj {
							rt.Fatalf("mid-browse card drift under same scope: (%s,%s) inverted %v -> %v",
								prevOrder[i], prevOrder[j], prevOrder, gotIDs)
						}
					}
				}
			}
			if step > 0 && onlyCompat != prevScope {
				if !slices.Equal(gotIDs, ids) {
					rt.Fatalf("scope change did not adopt fresh order: got=%v want=%v", gotIDs, ids)
				}
			}
			prevScope = onlyCompat
			prevOrder = gotIDs
		}

		nItems := rapid.IntRange(0, 30).Draw(rt, "nItems")
		page := rapid.IntRange(-5, 20).Draw(rt, "page")
		pageSize := rapid.IntRange(-2, 10).Draw(rt, "pageSize")
		items := make([]int, nItems)
		sub, curPage, totalPages := paginateSlice(items, &page, pageSize)
		effSize := pageSize
		if effSize <= 0 {
			effSize = 50
		}
		if curPage != page || page < 0 || page >= totalPages || totalPages < 1 {
			rt.Fatalf("paginateSlice bad page clamp: page=%d curPage=%d totalPages=%d", page, curPage, totalPages)
		}
		if len(sub) > effSize {
			rt.Fatalf("paginateSlice returned %d items > pageSize %d", len(sub), effSize)
		}
	})
}

func TestPropModelEngineCompatibilityAndStarterMatchInvariants(t *testing.T) {
	formats := []string{"gguf", "directory", "strata_pack", "ninfer", ""}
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

		if eng.Family == "llama-cpp" && (m.Format == "directory" || m.Format == "strata_pack" || m.Format == "ninfer") && benchOK {
			rt.Fatalf("llama-cpp accepted %q model", m.Format)
		}
		if (eng.Family == "vllm" || eng.Family == "mlx-lm" || eng.Family == "omlx") && (m.Format == "strata_pack" || m.Format == "gguf" || m.Format == "ninfer") && benchOK {
			rt.Fatalf("directory engine %q accepted %q model", eng.Family, m.Format)
		}
		if eng.Family == "strata" && m.Format == "gguf" && benchOK {
			rt.Fatalf("strata accepted regular gguf model %+v", m)
		}
		if eng.Family == "ninfer" && m.Format != "ninfer" && benchOK {
			rt.Fatalf("ninfer falsely accepted non-ninfer model %q", m.Format)
		}
		if eng.Family != "" && eng.Family != "llama-cpp" && eng.Family != "strata" {
			caps, known := engine.CapabilitiesOf(eng.Family)
			wantBench := (!known || caps.SupportsFormalBenchmark) && core.CompatibleStandaloneEngine(m, eng)
			if benchOK != wantBench {
				rt.Fatalf("managed family %q benchOK=%v != want=%v", eng.Family, benchOK, wantBench)
			}
		}
		if standaloneOK != core.CompatibleStandaloneEngine(m, s.engineAssetForCompat(eng)) {
			rt.Fatalf("compatibleStandaloneEngine disagreed with core.CompatibleStandaloneEngine")
		}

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

func TestPropEngineBuildCUDAPreferenceAndMultiVariantVisibility(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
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

		plats := rapid.SliceOfDistinct(
			rapid.SampledFrom([]string{"darwin/arm64", "linux/amd64", "windows/amd64", "any"}),
			func(x string) string { return x },
		).Draw(rt, "plats")
		if len(plats) == 0 {
			plats = []string{"linux/amd64"}
		}
		if idx := slices.Index(plats, "any"); idx >= 0 && idx < len(plats)-1 {
			plats = append(append(plats[:idx], plats[idx+1:]...), "any")
		}
		saved := rapid.SampledFrom([]string{"", "darwin/arm64", "linux/amd64", "unknown"}).Draw(rt, "saved")
		host := rapid.SampledFrom([]string{"", "linux/amd64", "windows/amd64", "unknown"}).Draw(rt, "host")
		effHost := pick(host != "", host, core.CurrentPlatform())
		wantPlat := plats[0]
		switch {
		case saved != "" && slices.Contains(plats, saved):
			wantPlat = saved
		case effHost != "" && slices.Contains(plats, effHost):
			wantPlat = effHost
		case slices.Contains(plats, "any"):
			wantPlat = "any"
		}
		platBuilds := make([]core.EnginePlatformBuild, len(plats))
		for i, p := range plats {
			platBuilds[i] = core.EnginePlatformBuild{
				ID: fmt.Sprintf("pb-%d", i), Platform: p, Variant: "var-" + p,
				AcquireMode: core.EngineAcquireDirect, Artifacts: []core.EngineArtifact{{URL: fmt.Sprintf("https://ex/%d.tgz", i)}},
			}
		}
		platFam := core.EngineFamilyCatalog{
			ID: "llama-cpp", Name: "llama.cpp", ModelFormat: "gguf",
			Releases: []core.EngineRelease{{ID: "b5000", Version: "b5000", Channel: core.ReleaseStable, Builds: platBuilds}},
		}
		sPlat := readyState("engines")
		sPlat.engineCatalog = core.NewEngineCatalogRegistry(pre11EngineCatalogProvider{fam: platFam})
		dlPlat := sPlat.ensureDownloadsUI()
		dlPlat.hostPlatform, dlPlat.engineDrawerOpen, dlPlat.engineDrawerFamilyID = host, true, "llama-cpp"
		dlPlat.selectedPlatform["llama-cpp"] = saved
		ttPlat := renderThemed(func() { sPlat.renderEngineDetailDrawer(false, core.NodeSnapshot{}) }, 760, 720)
		settleFrames(ttPlat)
		hasWantVariant := ttPlat.HasText("var-" + wantPlat)
		ttPlat.Close()
		if !hasWantVariant {
			rt.Fatalf("engine detail drawer platform precedence failed for saved=%q host=%q (eff=%q) plats=%v want=%q", saved, host, effHost, plats, wantPlat)
		}

		s := readyState("engines")
		s.registry.Engines = []core.EngineAsset{{Name: "llama-cpu", Family: "llama-cpp", Version: "b5000", Distribution: "cpu"}}
		rel := core.EngineRelease{
			ID: "b5000", Version: "b5000", Channel: core.ReleaseStable,
			Builds: []core.EnginePlatformBuild{
				{ID: "cpu", Platform: "linux/amd64", Variant: "cpu", AcquireMode: core.EngineAcquireDirect, Artifacts: []core.EngineArtifact{{URL: "https://ex/cpu.tgz"}}},
				{ID: "cuda", Platform: "linux/amd64", Variant: "cuda", AcquireMode: core.EngineAcquireDirect, Artifacts: []core.EngineArtifact{{URL: "https://ex/cuda.tgz"}}},
			},
		}
		fam := core.EngineFamilyCatalog{ID: "llama-cpp", Name: "LlamaVisToken", ModelFormat: "gguf", Releases: []core.EngineRelease{rel}}
		s.engineCatalog = core.NewEngineCatalogRegistry(pre11EngineCatalogProvider{fam: fam})
		s.ensureDownloadsUI().hostPlatform = "linux/amd64"
		ttVis := renderThemed(func() { s.downloadsEnginesTab() }, 800, 600)
		settleFrames(ttVis)
		visible := ttVis.HasText("LlamaVisToken")
		ttVis.Close()
		if !visible {
			rt.Fatalf("downloadsEnginesTab hid llama-cpp while CUDA variant not installed")
		}

		vendor := rapid.SampledFrom([]string{"NVIDIA", "AMD", "Apple", ""}).Draw(rt, "vendor")
		gpuName := rapid.SampledFrom([]string{"RTX 4090", "Radeon RX 7900", "Apple M4"}).Draw(rt, "gpuName")
		rawSnap, _ := json.Marshal(map[string]any{"hardware": map[string]any{"gpu": map[string]any{"devices": []any{map[string]any{"vendor": vendor, "name": gpuName}}}}})
		wantNV := vendor == "NVIDIA" || strings.Contains(strings.ToLower(gpuName), "rtx")
		if got := dlSnapHasNVIDIA(rawSnap); got != wantNV {
			rt.Fatalf("dlSnapHasNVIDIA(%q, %q)=%v want=%v", vendor, gpuName, got, wantNV)
		}
	})
}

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
		s.registry = core.Registry{Engines: []core.EngineAsset{engA, engMLX}, Models: []core.ModelAsset{modGGUF, modDir, modUnavail, modStrata}}
		s.checks = core.EngineCheckOverview{Supported: true, Engines: map[string]core.EngineEligibility{
			"llama-a": {State: eligA, Family: "llama-cpp"},
			"mlx-1":   {State: eligMLX, Family: "mlx-lm"},
		}}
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
		e1, m1 := s.engine, s.model
		s.reconcileCandidateSelection()
		if s.engine != e1 || s.model != m1 {
			rt.Fatalf("reconcileCandidateSelection not idempotent: (%q,%q) -> (%q,%q)", e1, m1, s.engine, s.model)
		}

		s2 := newRegistryState("benchmarks", []core.EngineAsset{engA, engB}, []core.ModelAsset{modGGUF, modStrata})
		gotEng, gotMod := s2.resolveHistoryRerunSelection(core.RunSummary{EngineFamily: ptr("llama-cpp")})
		if gotEng != "" || gotMod != "" {
			rt.Fatalf("ambiguous family peers returned (%q,%q), want (\"\",\"\")", gotEng, gotMod)
		}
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
		baseDir := filepath.Join("m", "s")
		if !pathEqualsOrContains(baseDir, filepath.Join(baseDir, "weights.bin")) ||
			pathEqualsOrContains(baseDir, filepath.Join("m", "s2", "weights.bin")) {
			rt.Fatalf("pathEqualsOrContains boundary failure")
		}
	})
}

func TestPropCatalogEngineReleaseInstalledVersionNormalization(t *testing.T) {
	normVer := func(raw string) string { return strings.TrimPrefix(strings.ToLower(strings.TrimSpace(raw)), "v") }
	rapid.Check(t, func(rt *rapid.T) {
		fam := rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "vllm", "omlx"}).Draw(rt, "fam")
		otherFam := rapid.SampledFrom([]string{"llama-cpp", "mlx-lm", "vllm", "omlx"}).Draw(rt, "otherFam")
		relVer := rapid.SampledFrom([]string{"", "b5000", "v0.24.0", "0.8.5"}).Draw(rt, "relVer")
		installedVer := rapid.SampledFrom([]string{"b5000", "B5000", "v0.24.0", "0.24.0", "  v0.8.5 ", "9.9.9"}).Draw(rt, "instVer")
		elState := rapid.SampledFrom([]string{core.EngineCheckEligible, core.EngineCheckIneligible, ""}).Draw(rt, "elState")

		bld := core.EnginePlatformBuild{ID: "cpu", Platform: "linux/amd64", Variant: "cpu"}
		rel := core.EngineRelease{Version: relVer, Builds: []core.EnginePlatformBuild{bld}}

		sEmpty := readyState("engines")
		if sEmpty.isCatalogEngineBuildInstalled(fam, rel, bld, "linux/amd64") {
			rt.Fatalf("empty registry reported %q installed", fam)
		}

		if otherFam != fam {
			sOther := readyState("engines")
			sOther.registry.Engines = []core.EngineAsset{{Name: "other-eng", Family: otherFam, Version: relVer}}
			if sOther.isCatalogEngineBuildInstalled(fam, rel, bld, "linux/amd64") {
				rt.Fatalf("cross-family match: %q matched %q", otherFam, fam)
			}
		}

		s := readyState("engines")
		s.registry.Engines = []core.EngineAsset{{Name: "eng-x", Family: fam, Version: installedVer}}
		got := s.isCatalogEngineBuildInstalled(fam, rel, bld, "linux/amd64")
		wantNorm := normVer(relVer)
		instNorm := normVer(installedVer)
		want := wantNorm == "" || wantNorm == instNorm
		if got != want {
			rt.Fatalf("isCatalogEngineBuildInstalled(%q, rel=%q, inst=%q)=%v want=%v", fam, relVer, installedVer, got, want)
		}

		sEl := readyState("engines")
		sEl.registry.Engines = []core.EngineAsset{{Name: "eng-el", Family: fam, Version: "0.0.1"}}
		sEl.checks = core.EngineCheckOverview{
			Supported: true,
			Engines:   map[string]core.EngineEligibility{"eng-el": {State: elState, Release: "v1.2.3"}},
		}
		elRel := core.EngineRelease{Version: "1.2.3", Builds: []core.EnginePlatformBuild{bld}}
		gotEl := sEl.isCatalogEngineBuildInstalled(fam, elRel, bld, "linux/amd64")
		if gotEl != (elState == core.EngineCheckEligible) {
			rt.Fatalf("el.Release with state=%q returned %v want %v", elState, gotEl, elState == core.EngineCheckEligible)
		}
	})
}
