package preparation

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"inferyard/internal/evidence"
	"inferyard/internal/provisioning"
)

// Bug ID: INF-CORE-8d42eb15-01
// Property: polystrata_pack_match_ranking_and_lib_dirs_boundary
func TestPropPolystrataPackMatchRankingAndLibDirsBoundary(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		caseDir := filepath.Join(baseTmp, "ps_"+strconv.Itoa(seq))
		instRoot := filepath.Join(caseDir, "inst")
		dataDir := filepath.Join(caseDir, "data")
		packsDir := filepath.Join(dataDir, "packs")
		modelsDir := filepath.Join(caseDir, "models")
		for _, d := range []string{instRoot, packsDir, modelsDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				rt.Fatalf("mkdir %s: %v", d, err)
			}
		}

		// 1. Pure packMatchRank invariants.
		core := rapid.StringMatching(`[a-z]{3,6}[0-9]{1,2}`).Draw(rt, "coreStem")
		sub := rapid.StringMatching(`[a-z]{3,5}`).Draw(rt, "subToken")
		family := rapid.StringMatching(`[a-z]{3,5}`).Draw(rt, "family")
		shortTok := rapid.StringMatching(`[a-z]{1,2}`).Draw(rt, "shortTok")
		modelStem := core + "_" + sub + "_" + shortTok

		exactName := strings.ToUpper(core) + "-" + sub + "-" + shortTok
		suffixName := family + "-" + core + "_" + sub + "_" + shortTok
		substrName := core
		unrelName := "zzzunrelated999"

		rExact, okExact := packMatchRank(exactName, modelStem)
		rSuffix, okSuffix := packMatchRank(suffixName, modelStem)
		rSubstr, okSubstr := packMatchRank(substrName, modelStem)
		_, okShort := packMatchRank(shortTok, modelStem)
		_, okUnrel := packMatchRank(unrelName, modelStem)

		if !okExact || rExact != 0 {
			rt.Fatalf("exact/slug-equal %q vs %q: got (%d, %v), want (0, true)", exactName, modelStem, rExact, okExact)
		}
		if !okSuffix || rSuffix != 1 {
			rt.Fatalf("family-prefixed suffix %q vs %q: got (%d, %v), want (1, true)", suffixName, modelStem, rSuffix, okSuffix)
		}
		if !okSubstr || rSubstr != 2 {
			rt.Fatalf("len>=3 substring %q vs %q: got (%d, %v), want (2, true)", substrName, modelStem, rSubstr, okSubstr)
		}
		if okShort {
			rt.Fatalf("short slug (<3) %q should not match %q as substring", shortTok, modelStem)
		}
		if okUnrel {
			rt.Fatalf("unrelated %q should not match %q", unrelName, modelStem)
		}
		if !(rExact < rSuffix && rSuffix < rSubstr) {
			rt.Fatalf("rank ordering violated: exact=%d suffix=%d substr=%d", rExact, rSuffix, rSubstr)
		}

		// 2. discoverPolystrataTokenizerDir picks minimum (rank, -len(slug), resolvedPath)
		// and ignores symlinked pack/tokenizer dirs.
		modelFile := filepath.Join(modelsDir, modelStem+".gguf")
		if err := os.WriteFile(modelFile, []byte("gguf"), 0o644); err != nil {
			rt.Fatalf("write model: %v", err)
		}

		type candSpec struct {
			name string
			rank int
		}
		pool := []candSpec{
			{exactName, 0},
			{suffixName, 1},
			{substrName, 2},
			{core + "-" + sub, 2},
		}
		// Pick a non-empty subset and shuffle creation order.
		var chosen []candSpec
		for i, c := range pool {
			if rapid.Bool().Draw(rt, "includePack_"+strconv.Itoa(i)) {
				chosen = append(chosen, c)
			}
		}
		if len(chosen) == 0 {
			chosen = append(chosen, pool[1])
		}
		perm := rapid.Permutation(chosen).Draw(rt, "packOrder")

		type expectedCand struct {
			rank     int
			negLen   int
			resolved string
		}
		var validExpected []expectedCand
		for _, c := range perm {
			tokDir := filepath.Join(packsDir, c.name, "tokenizer")
			if err := os.MkdirAll(tokDir, 0o755); err != nil {
				rt.Fatalf("mkdir tok: %v", err)
			}
			if err := os.WriteFile(filepath.Join(tokDir, "vocab.json"), []byte(`{}`), 0o644); err != nil {
				rt.Fatalf("write vocab: %v", err)
			}
			res, err := evidence.ResolvePathStrict(tokDir)
			if err != nil {
				rt.Fatalf("resolve tok: %v", err)
			}
			validExpected = append(validExpected, expectedCand{
				rank:     c.rank,
				negLen:   -len(slugName(c.name)),
				resolved: res,
			})
		}

		// Inject a symlinked pack with rank-0 name if not already present (must be ignored!).
		if runtime.GOOS != "windows" {
			realTok := filepath.Join(caseDir, "external_tok")
			if err := os.MkdirAll(realTok, 0o755); err != nil {
				rt.Fatalf("mkdir external_tok: %v", err)
			}
			if err := os.WriteFile(filepath.Join(realTok, "vocab.json"), []byte(`{}`), 0o644); err != nil {
				rt.Fatalf("write ext vocab: %v", err)
			}
			symPack := filepath.Join(packsDir, "sym-"+modelStem)
			if err := os.MkdirAll(symPack, 0o755); err != nil {
				rt.Fatalf("mkdir symPack: %v", err)
			}
			// Symlinked tokenizer dir inside a real pack dir -> must be ignored.
			if err := os.Symlink(realTok, filepath.Join(symPack, "tokenizer")); err != nil {
				rt.Fatalf("symlink tokenizer: %v", err)
			}
			// Symlinked pack dir itself with exact stem -> must be ignored if name not taken.
			extPack := filepath.Join(caseDir, "external_pack")
			if err := os.MkdirAll(filepath.Join(extPack, "tokenizer"), 0o755); err != nil {
				rt.Fatalf("mkdir extPack: %v", err)
			}
			if err := os.WriteFile(filepath.Join(extPack, "tokenizer", "vocab.json"), []byte(`{}`), 0o644); err != nil {
				rt.Fatalf("write extPack vocab: %v", err)
			}
			symPackLink := filepath.Join(packsDir, modelStem)
			if _, statErr := os.Lstat(symPackLink); os.IsNotExist(statErr) {
				if err := os.Symlink(extPack, symPackLink); err != nil {
					rt.Fatalf("symlink pack: %v", err)
				}
			}
		}

		sort.Slice(validExpected, func(i, j int) bool {
			if validExpected[i].rank != validExpected[j].rank {
				return validExpected[i].rank < validExpected[j].rank
			}
			if validExpected[i].negLen != validExpected[j].negLen {
				return validExpected[i].negLen < validExpected[j].negLen
			}
			return validExpected[i].resolved < validExpected[j].resolved
		})

		inst := map[string]any{
			"working_directory": instRoot,
			"data_dir":          dataDir,
		}
		gotTok := discoverPolystrataTokenizerDir(inst, modelFile)
		if gotTok != validExpected[0].resolved {
			rt.Fatalf("discoverPolystrataTokenizerDir got %q, want %q", gotTok, validExpected[0].resolved)
		}

		// 3. discoverPolystrataLibDirs includes cuda_dirs iff backend in {"", "cuda"},
		// rejects symlinks, and emits zero duplicate paths.
		exeDir := filepath.Join(instRoot, "engine-poly")
		libA := filepath.Join(exeDir, "libs_a")
		cudaA := filepath.Join(exeDir, "cuda_a")
		extReal := filepath.Join(caseDir, "ext_libs")
		for _, d := range []string{exeDir, libA, cudaA, extReal} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				rt.Fatalf("mkdir %s: %v", d, err)
			}
		}
		libEntries := []any{"libs_a", "libs_a", "./libs_a"}
		cudaEntries := []any{"cuda_a", "cuda_a"}
		if runtime.GOOS != "windows" {
			symLib := filepath.Join(exeDir, "sym_lib")
			symCuda := filepath.Join(exeDir, "sym_cuda")
			if err := os.Symlink(extReal, symLib); err != nil {
				rt.Fatalf("symlink lib: %v", err)
			}
			if err := os.Symlink(extReal, symCuda); err != nil {
				rt.Fatalf("symlink cuda: %v", err)
			}
			libEntries = append(libEntries, "sym_lib")
			cudaEntries = append(cudaEntries, "sym_cuda")
		}
		buildRaw, err := json.Marshal(map[string]any{
			"backend":   "cuda",
			"lib_dirs":  libEntries,
			"cuda_dirs": cudaEntries,
		})
		if err != nil {
			rt.Fatalf("marshal BUILD.json: %v", err)
		}
		if err := os.WriteFile(filepath.Join(exeDir, "BUILD.json"), buildRaw, 0o644); err != nil {
			rt.Fatalf("write BUILD.json: %v", err)
		}

		targetExe := filepath.Join(exeDir, "strata-poly")
		if err := os.WriteFile(targetExe, []byte("bin"), 0o755); err != nil {
			rt.Fatalf("write targetExe: %v", err)
		}
		backend := rapid.SampledFrom([]string{"", "cuda", "hip", "cpu"}).Draw(rt, "backend")
		gotLibs := discoverPolystrataLibDirs(inst, targetExe, "Linux", backend)

		// Check zero duplicates.
		seen := map[string]bool{}
		for _, p := range gotLibs {
			if seen[p] {
				rt.Fatalf("duplicate lib dir %q in %v", p, gotLibs)
			}
			seen[p] = true
		}

		resLibA, _ := evidence.ResolvePathStrict(libA)
		resCudaA, _ := evidence.ResolvePathStrict(cudaA)
		resExt, _ := evidence.ResolvePathStrict(extReal)
		if !slices.Contains(gotLibs, resLibA) {
			rt.Fatalf("expected lib_dirs %q in %v", resLibA, gotLibs)
		}
		if slices.Contains(gotLibs, resExt) {
			rt.Fatalf("symlinked lib dir %q leaked into %v", resExt, gotLibs)
		}
		wantCuda := backend == "" || backend == "cuda"
		if slices.Contains(gotLibs, resCudaA) != wantCuda {
			rt.Fatalf("backend=%q: contains cuda_dirs=%v, want %v (got=%v)", backend, slices.Contains(gotLibs, resCudaA), wantCuda, gotLibs)
		}
	})
}

// Bug ID: INF-SUI2-62c06158-06
// Property: polystrata_cross_install_rebind_root_confinement
func TestPropPolystrataCrossInstallRebindRootConfinement(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		caseDir := filepath.Join(baseTmp, "rb_"+strconv.Itoa(seq))
		instRoot := filepath.Join(caseDir, "new_install")
		oldRoot := filepath.Join(caseDir, "old_install")
		outDir := filepath.Join(caseDir, "out")
		for _, d := range []string{instRoot, oldRoot, outDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				rt.Fatalf("mkdir %s: %v", d, err)
			}
		}

		// Create an out-of-root executable in old_install.
		oldExe := filepath.Join(oldRoot, "engine-poly", "strata-poly")
		if err := os.MkdirAll(filepath.Dir(oldExe), 0o755); err != nil {
			rt.Fatalf("mkdir oldExe dir: %v", err)
		}
		if err := os.WriteFile(oldExe, []byte("#!/bin/sh\n"), 0o755); err != nil {
			rt.Fatalf("write oldExe: %v", err)
		}

		hasInRootExe := rapid.Bool().Draw(rt, "hasInRootExe")
		includeInstInRuntimeRoots := rapid.Bool().Draw(rt, "includeInstInRuntimeRoots")
		exeFromOldRoot := rapid.Bool().Draw(rt, "exeFromOldRoot")
		cwdOutside := rapid.Bool().Draw(rt, "cwdOutside")
		ctxMismatch := rapid.Bool().Draw(rt, "ctxMismatch")
		servedMismatch := rapid.Bool().Draw(rt, "servedMismatch")

		newExe := filepath.Join(instRoot, "engine-poly", "strata-poly")
		if hasInRootExe {
			if err := os.MkdirAll(filepath.Dir(newExe), 0o755); err != nil {
				rt.Fatalf("mkdir newExe dir: %v", err)
			}
			if err := os.WriteFile(newExe, []byte("#!/bin/sh\n"), 0o755); err != nil {
				rt.Fatalf("write newExe: %v", err)
			}
		}

		resolvedInst, err := evidence.ResolvePathStrict(instRoot)
		if err != nil {
			rt.Fatalf("resolve instRoot: %v", err)
		}
		var rtRoots []string
		if includeInstInRuntimeRoots {
			rtRoots = []string{resolvedInst}
		}

		payloadExe := newExe
		if exeFromOldRoot || !hasInRootExe {
			payloadExe = oldExe
		}
		payloadCwd := resolvedInst
		if cwdOutside {
			payloadCwd = oldRoot
		}
		payload := map[string]any{
			"exe":        payloadExe,
			"cwd":        payloadCwd,
			"model_name": "orig-model",
			"args":       []any{"--model", filepath.Join(caseDir, "m.gguf"), "--max-context", "4096"},
		}

		// 1. resolveTargetExe confinement: NEVER resolves outside runtime_roots.
		rctx := rebindCtx{
			instRoot:     resolvedInst,
			runtimeRoots: rtRoots,
			origBases:    []string{oldRoot, resolvedInst},
			system:       "Linux",
		}
		gotExe, exeRebound, exeErr := resolveTargetExe(payload, rctx, true, "polystrata")
		if !hasInRootExe || !includeInstInRuntimeRoots {
			var pe *provisioning.PreparationError
			if !errors.As(exeErr, &pe) || pe.Reason != "local_engine_polystrata_engine_missing" {
				rt.Fatalf("expected fail-closed local_engine_polystrata_engine_missing (hasInRoot=%v inRoots=%v), got exe=%q err=%v",
					hasInRootExe, includeInstInRuntimeRoots, gotExe, exeErr)
			}
		} else {
			if exeErr != nil {
				rt.Fatalf("unexpected resolveTargetExe error: %v", exeErr)
			}
			if !inRoots(gotExe, rtRoots) {
				rt.Fatalf("resolveTargetExe escaped runtime_roots: got %q not in %v", gotExe, rtRoots)
			}
			if exeRebound != exeFromOldRoot {
				rt.Fatalf("exeRebound = %v, want %v", exeRebound, exeFromOldRoot)
			}
		}

		// 2. needsDerivedConfig triggers on any single rebind/mismatch condition.
		origCtx := 4096
		reqCtx := 4096
		if ctxMismatch {
			reqCtx = 8192
		}
		reqServed := "orig-model"
		if servedMismatch {
			reqServed = "new-served"
		}
		visionRebound := rapid.Bool().Draw(rt, "visionRebound")
		epRebound := rapid.Bool().Draw(rt, "epRebound")
		simExeRebound := rapid.Bool().Draw(rt, "simExeRebound")
		params := rebindParams{
			modelAsset:     filepath.Join(caseDir, "m.gguf"),
			modelFlag:      "--model",
			existingCtx:    &origCtx,
			resolvedCtx:    reqCtx,
			contextSize:    &reqCtx,
			jsonModelName:  "orig-model",
			resolvedServed: reqServed,
			servedModel:    reqServed,
			isPoly:         true,
			includeVision:  true,
		}
		gotNeeds := needsDerivedConfig(payload, rctx, simExeRebound, visionRebound, false, epRebound, nil, params)
		wantNeeds := simExeRebound || visionRebound || epRebound || cwdOutside || ctxMismatch || servedMismatch
		if gotNeeds != wantNeeds {
			rt.Fatalf("needsDerivedConfig = %v, want %v (exe=%v vis=%v ep=%v cwdOut=%v ctx=%v served=%v)",
				gotNeeds, wantNeeds, simExeRebound, visionRebound, epRebound, cwdOutside, ctxMismatch, servedMismatch)
		}

		// 3. Full rebindOrKeepPolystrataConfig verifies derived["cwd"] and exe confinement.
		if hasInRootExe && includeInstInRuntimeRoots {
			inst := map[string]any{
				"working_directory": instRoot,
				"runtime_roots":     []any{instRoot},
			}
			derivedPath, derived, resolvedExe, rErr := rebindOrKeepPolystrataConfig(
				payload, inst, outDir, []string{oldRoot, resolvedInst}, "Linux", params,
			)
			if rErr != nil {
				rt.Fatalf("rebindOrKeepPolystrataConfig failed: %v", rErr)
			}
			if !inRoots(resolvedExe, rtRoots) {
				rt.Fatalf("resolvedExe %q outside runtime_roots %v", resolvedExe, rtRoots)
			}
			expectDerived := exeFromOldRoot || cwdOutside || ctxMismatch || servedMismatch
			if expectDerived {
				if derived == nil || derivedPath == "" {
					rt.Fatalf("expected derived config (exeFromOld=%v cwdOut=%v ctx=%v served=%v), got nil",
						exeFromOldRoot, cwdOutside, ctxMismatch, servedMismatch)
				}
				if derived["cwd"] != resolvedInst {
					rt.Fatalf("derived[cwd] = %v, want %q", derived["cwd"], resolvedInst)
				}
				dExe, _ := derived["exe"].(string)
				if !inRoots(dExe, rtRoots) {
					rt.Fatalf("derived[exe] = %q escaped runtime_roots %v", dExe, rtRoots)
				}
			} else if derived != nil {
				rt.Fatalf("expected no derived config when all fields match, got %+v", derived)
			}
		}
	})
}
