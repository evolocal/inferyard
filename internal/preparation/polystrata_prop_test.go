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

func TestPropPolystrataPackMatchRankingAndLibDirsBoundary(t *testing.T) {
	baseTmp := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		caseDir := filepath.Join(baseTmp, "ps_"+strconv.Itoa(seq))
		instRoot := filepath.Join(caseDir, "inst")
		dataDir := filepath.Join(caseDir, "data")
		packsDir := filepath.Join(dataDir, "packs")
		unmatchedDataDir := filepath.Join(caseDir, "unmatched_data")
		unmatchedPacksDir := filepath.Join(unmatchedDataDir, "packs")
		modelsDir := filepath.Join(caseDir, "models")
		for _, d := range []string{instRoot, packsDir, unmatchedPacksDir, modelsDir} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				rt.Fatalf("mkdir %s: %v", d, err)
			}
		}

		core := rapid.StringMatching(`[a-z]{3,6}[0-9]{1,2}`).Draw(rt, "coreStem")
		sub := rapid.StringMatching(`[a-z]{3,5}`).Draw(rt, "subToken")
		family := rapid.StringMatching(`[a-z]{3,5}`).Draw(rt, "family")
		shortTok := rapid.StringMatching(`[a-z]{1,2}`).Draw(rt, "shortTok")
		modelStem := core + "_" + sub + "_" + shortTok

		exactName := strings.ToUpper(core) + "-" + sub + "-" + shortTok
		suffixName := family + "-" + core + "_" + sub + "_" + shortTok
		substrName := core
		unrelName := "zzzunrelated999"

		modelFile := filepath.Join(modelsDir, modelStem+".gguf")
		if err := os.WriteFile(modelFile, []byte("gguf"), 0o644); err != nil {
			rt.Fatalf("write model: %v", err)
		}

		for _, badName := range []string{shortTok, unrelName} {
			badTokDir := filepath.Join(unmatchedPacksDir, badName, "tokenizer")
			if err := os.MkdirAll(badTokDir, 0o755); err != nil {
				rt.Fatalf("mkdir bad tok: %v", err)
			}
			if err := os.WriteFile(filepath.Join(badTokDir, "vocab.json"), []byte(`{}`), 0o644); err != nil {
				rt.Fatalf("write bad vocab: %v", err)
			}
		}
		unmatchedInst := map[string]any{
			"working_directory": instRoot,
			"data_dir":          unmatchedDataDir,
		}
		if gotUnmatched := discoverPolystrataTokenizerDir(unmatchedInst, modelFile); gotUnmatched != "" {
			rt.Fatalf("unrelated/short packs (%q, %q) matched %q -> %q, want empty", shortTok, unrelName, modelStem, gotUnmatched)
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
			if err := os.Symlink(realTok, filepath.Join(symPack, "tokenizer")); err != nil {
				rt.Fatalf("symlink tokenizer: %v", err)
			}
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

		oldExe := filepath.Join(oldRoot, "engine-poly", "strata-poly")
		if err := os.MkdirAll(filepath.Dir(oldExe), 0o755); err != nil {
			rt.Fatalf("mkdir oldExe dir: %v", err)
		}
		if err := os.WriteFile(oldExe, []byte("#!/bin/sh\n"), 0o755); err != nil {
			rt.Fatalf("write oldExe: %v", err)
		}

		modelPath := writeTestGGUF(t, filepath.Join(caseDir, "m.gguf"), 12,
			ggufKV{"general.name", "Gemma4-Test"},
			ggufKV{"general.architecture", "gemma4"},
			ggufKV{"gemma4.context_length", uint32(16384)},
		)

		hasInRootExe := rapid.Bool().Draw(rt, "hasInRootExe")
		includeInstInRuntimeRoots := rapid.Bool().Draw(rt, "includeInstInRuntimeRoots")
		exeFromOldRoot := rapid.Bool().Draw(rt, "exeFromOldRoot")
		cwdOutside := rapid.Bool().Draw(rt, "cwdOutside")
		ctxMismatch := rapid.Bool().Draw(rt, "ctxMismatch")
		servedMismatch := rapid.Bool().Draw(rt, "servedMismatch")
		visionOutside := rapid.Bool().Draw(rt, "visionOutside")

		newExe := filepath.Join(instRoot, "engine-poly", "strata-poly")
		if hasInRootExe {
			if err := os.MkdirAll(filepath.Dir(newExe), 0o755); err != nil {
				rt.Fatalf("mkdir newExe dir: %v", err)
			}
			if err := os.WriteFile(newExe, []byte("#!/bin/sh\n"), 0o755); err != nil {
				rt.Fatalf("write newExe: %v", err)
			}
			if err := os.WriteFile(filepath.Join(filepath.Dir(newExe), "strata-vision"), []byte("#!/bin/sh\n"), 0o755); err != nil {
				rt.Fatalf("write newVision: %v", err)
			}
		}

		resolvedInst, err := evidence.ResolvePathStrict(instRoot)
		if err != nil {
			rt.Fatalf("resolve instRoot: %v", err)
		}
		var rtRoots []string
		var instRoots []any
		if includeInstInRuntimeRoots {
			rtRoots = []string{resolvedInst}
			instRoots = []any{instRoot}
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
			"args":       []any{"--model", modelPath, "--max-context", "4096"},
		}
		if visionOutside {
			oldVision := filepath.Join(oldRoot, "engine-poly", "strata-vision")
			if err := os.WriteFile(oldVision, []byte("#!/bin/sh\n"), 0o755); err != nil {
				rt.Fatalf("write oldVision: %v", err)
			}
			payload["vision"] = map[string]any{
				"exe":   oldVision,
				"model": modelPath,
			}
		}

		cfgPath := filepath.Join(caseDir, "strata-test.json")
		cfgBytes, err := json.Marshal(payload)
		if err != nil {
			rt.Fatalf("marshal payload: %v", err)
		}
		if err := os.WriteFile(cfgPath, cfgBytes, 0o644); err != nil {
			rt.Fatalf("write cfg: %v", err)
		}

		reqCtx := 4096
		if ctxMismatch {
			reqCtx = 8192
		}
		reqServed := "orig-model"
		if servedMismatch {
			reqServed = "new-served"
		}

		inst := map[string]any{
			"family":            "polystrata",
			"working_directory": instRoot,
			"runtime_roots":     instRoots,
		}
		res, rErr := ResolvePolystrataModel(PolystrataResolveOptions{
			Installation:  inst,
			ModelInput:    cfgPath,
			OutDir:        outDir,
			ContextSize:   IntPtr(reqCtx),
			ServedModel:   reqServed,
			System:        "Linux",
			IncludeVision: BoolPtr(true),
		})

		if !hasInRootExe || !includeInstInRuntimeRoots {
			var pe *provisioning.PreparationError
			if !errors.As(rErr, &pe) || pe.Reason != "local_engine_polystrata_engine_missing" {
				rt.Fatalf("expected fail-closed local_engine_polystrata_engine_missing (hasInRoot=%v inRoots=%v), got res=%+v err=%v",
					hasInRootExe, includeInstInRuntimeRoots, res, rErr)
			}
			return
		}
		if rErr != nil {
			rt.Fatalf("ResolvePolystrataModel failed: %v", rErr)
		}

		expectDerived := exeFromOldRoot || cwdOutside || ctxMismatch || servedMismatch || visionOutside
		if expectDerived {
			if res.DerivedConfig == nil || res.ConfigPath != filepath.Join(outDir, "strata-candidate.json") {
				rt.Fatalf("expected derived config (exeFromOld=%v cwdOut=%v ctx=%v served=%v vis=%v), got derived=%v path=%q",
					exeFromOldRoot, cwdOutside, ctxMismatch, servedMismatch, visionOutside, res.DerivedConfig, res.ConfigPath)
			}
			if res.DerivedConfig["cwd"] != resolvedInst {
				rt.Fatalf("derived[cwd] = %v, want %q", res.DerivedConfig["cwd"], resolvedInst)
			}
			dExe, _ := res.DerivedConfig["exe"].(string)
			if !inRoots(dExe, rtRoots) {
				rt.Fatalf("derived[exe] = %q escaped runtime_roots %v", dExe, rtRoots)
			}
			if visionOutside {
				vis, _ := res.DerivedConfig["vision"].(map[string]any)
				vExe, _ := vis["exe"].(string)
				if !inRoots(vExe, rtRoots) {
					rt.Fatalf("derived[vision][exe] = %q escaped runtime_roots %v", vExe, rtRoots)
				}
			}
		} else if res.DerivedConfig != nil {
			rt.Fatalf("expected no derived config when all fields match, got %+v", res.DerivedConfig)
		}
	})
}
