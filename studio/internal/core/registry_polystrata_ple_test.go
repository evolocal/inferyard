package core

import (
	"bytes"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestStrataPleGGUFDoesNotExpandSplitShardsAndHidesMTPSubdirs(t *testing.T) {
	_, base := isolatedHomeAndBase(t)
	ws := filepath.Join(base, "ws")
	modelsRoot := filepath.Join(ws, "models")
	strataData := filepath.Join(modelsRoot, "Strata-data")
	qwenDir := filepath.Join(strataData, "models", "qwen4-35b-a3b")
	packDir := filepath.Join(strataData, "packs", "ud-iq4-xs")

	shard1 := filepath.Join(qwenDir, "Qwen4-35B-A3B-UD-Q4_K_XL-00001-of-00002.gguf")
	shard2 := filepath.Join(qwenDir, "Qwen4-35B-A3B-UD-Q4_K_XL-00002-of-00002.gguf")
	mtpInStrata := filepath.Join(qwenDir, "mtp-bf16", "mtp-q8_0.gguf")
	standaloneMTP := filepath.Join(modelsRoot, "qwen4-35b-a3b-mtp-q8", "mtp-Qwen4-35B-A3B-Q8_0.gguf")
	outsideMTPPrefix := filepath.Join(modelsRoot, "mtp-q8", "mtp-Qwen.gguf")

	mustWriteFile(t, filepath.Join(packDir, "weights.bin"), bytes.Repeat([]byte("p"), 1000), 0o600)
	mustWriteFile(t, shard1, bytes.Repeat([]byte("1"), 2000), 0o600)
	mustWriteFile(t, shard2, bytes.Repeat([]byte("2"), 500), 0o600)
	mustWriteFile(t, mtpInStrata, bytes.Repeat([]byte("m"), 128), 0o600)
	mustWriteFile(t, standaloneMTP, bytes.Repeat([]byte("s"), 128), 0o600)
	mustWriteFile(t, outsideMTPPrefix, bytes.Repeat([]byte("x"), 128), 0o600)

	strataDir := filepath.Join(ws, "engines", "strata-v0.2.26")
	strataExe := filepath.Join(strataDir, "strata")
	mustWriteFile(t, strataExe, []byte("#!/bin/sh\nexit 0\n"), 0o755)
	strataInst := filepath.Join(strataDir, "installation.json")
	mustWriteJSON(t, strataInst, map[string]any{
		"family": "strata", "version": "v0.2.26", "executable": strataExe,
		"working_directory": strataDir, "data_dir": strataData,
	}, 0o600)

	cfgPath := writeStrataConfigFixture(t, filepath.Join(qwenDir, "strata-qwen4-35b-a3b-ud-iq4_xs.json"),
		"Qwen4-35B-A3B-UD-IQ4_XS", []string{"--pack", packDir, "--ple-gguf", shard2})

	// 1. validatePolystrataAssets & resolvePolystrataConfigRefs must NOT pull shard1 for --ple-gguf/--embd-gguf/--mmproj.
	for _, flag := range []string{"--ple-gguf", "--embd-gguf", "--mmproj"} {
		files, _, ok := validatePolystrataAssets(extractPolystrataAssetRefs([]string{"--pack", packDir, flag, shard2}, nil), qwenDir, []string{qwenDir, strataData})
		if !ok {
			t.Fatalf("%s: expected validatePolystrataAssets ok", flag)
		}
		canonS1, _ := canonical(shard1)
		canonS2, _ := canonical(shard2)
		if slices.ContainsFunc(files, func(f assetFileSize) bool { return sameFileOrPath(f.path, canonS1) }) {
			t.Fatalf("%s must not expand sibling shard1: %+v", flag, files)
		}
		if !slices.ContainsFunc(files, func(f assetFileSize) bool { return sameFileOrPath(f.path, canonS2) }) {
			t.Fatalf("%s must include exact shard2: %+v", flag, files)
		}
	}
	// Multi-shard model flags (--native / --model) MUST continue expanding sibling shards.
	nativeFiles, _, nativeOK := validatePolystrataAssets(extractPolystrataAssetRefs([]string{"--native", shard1}, nil), qwenDir, []string{qwenDir, strataData})
	if !nativeOK || len(nativeFiles) != 2 {
		t.Fatalf("--native must expand both split shards, got ok=%v files=%+v", nativeOK, nativeFiles)
	}

	// 2. Protected & lenient config ref resolution must only cover shard2, not shard1.
	protFiles, _, protOK := resolvePolystrataConfigRefsProtected(cfgPath, strataDir, strataData)
	canonS1, _ := canonical(shard1)
	canonS2, _ := canonical(shard2)
	if !protOK || slices.ContainsFunc(protFiles, func(f assetFileSize) bool { return sameFileOrPath(f.path, canonS1) }) ||
		!slices.ContainsFunc(protFiles, func(f assetFileSize) bool { return sameFileOrPath(f.path, canonS2) }) {
		t.Fatalf("protected refs for --ple-gguf must only include shard2, got ok=%v files=%+v", protOK, protFiles)
	}

	// Broken --ple-gguf ref must not pull shard1 into broken split shard cleanup.
	brokenCfg := writeStrataConfigFixture(t, filepath.Join(qwenDir, "strata-broken-ple.json"),
		"Broken PLE", []string{"--ple-gguf", filepath.Join(qwenDir, "Qwen4-35B-A3B-UD-Q4_K_XL-00003-of-00002.gguf")})
	brokenFiles, _ := resolvePolystrataConfigRefsLenient(brokenCfg, strataDir, strataData)
	if len(brokenFiles) != 0 {
		t.Fatalf("missing --ple-gguf must not collect sibling shards, got %+v", brokenFiles)
	}
	_ = os.Remove(brokenCfg)

	// 3. Full Registry integration: standalone UD-Q4_K_XL stays visible, Strata pack size is 1500 (not 3500),
	// Strata-data mtp-bf16/mtp-q8_0.gguf is hidden, and standalone qwen4-35b-a3b-mtp-q8/mtp-*.gguf stays visible.
	s := testService(t)
	configureTestService(s, ws, strataInst)
	s.mu.Lock()
	s.assets.Parsed = &inferyard.AssetScan{
		Definition: inferyard.AssetScanDefinition,
		Models: []inferyard.ScannedModel{
			{Path: shard1, Name: "Qwen4-35B-A3B-UD-Q4_K_XL", Format: "gguf", SizeBytes: ptr(int64(2500)), Available: true},
			{Path: mtpInStrata, Name: "mtp-q8_0", Format: "gguf", SizeBytes: ptr(int64(128)), Available: false, Reason: ptr("auxiliary_gguf_not_standalone")},
			{Path: standaloneMTP, Name: "mtp-Qwen4-35B-A3B-Q8_0", Format: "gguf", SizeBytes: ptr(int64(128)), Available: false, Reason: ptr("auxiliary_gguf_not_standalone")},
			{Path: outsideMTPPrefix, Name: "mtp-Qwen", Format: "gguf", SizeBytes: ptr(int64(128)), Available: false, Reason: ptr("auxiliary_gguf_not_standalone")},
		},
		Engines: []inferyard.ScannedEngine{},
	}
	s.mu.Unlock()

	reg := s.Registry()
	byPath := map[string]ModelAsset{}
	for _, m := range reg.Models {
		byPath[m.Path] = m
	}
	canonCfg, _ := canonical(cfgPath)
	canonMTPStrata, _ := canonical(mtpInStrata)
	canonMTPStandalone, _ := canonical(standaloneMTP)
	canonMTPOutsidePrefix, _ := canonical(outsideMTPPrefix)

	packModel, hasPack := byPath[canonCfg]
	if !hasPack || !packModel.Available || packModel.SizeBytes == nil || *packModel.SizeBytes != 1500 {
		t.Fatalf("expected available Strata pack with SizeBytes=1500 (pack+shard2 only), got %+v", packModel)
	}
	if slices.Contains(packModel.CoveredPaths, canonS1) {
		t.Fatalf("Strata pack CoveredPaths must not include shard1: %+v", packModel.CoveredPaths)
	}
	if _, hasStandaloneGGUF := byPath[canonS1]; !hasStandaloneGGUF {
		t.Fatalf("standalone UD-Q4_K_XL GGUF must not be hidden by --ple-gguf shard2: %+v", reg.Models)
	}
	if _, leaked := byPath[canonMTPStrata]; leaked {
		t.Fatalf("Strata-data mtp-bf16/mtp-q8_0.gguf must be hidden from Registry: %+v", reg.Models)
	}
	if _, kept := byPath[canonMTPStandalone]; !kept {
		t.Fatalf("standalone top-level qwen4-35b-a3b-mtp-q8/mtp-*.gguf must NOT be hidden: %+v", reg.Models)
	}
	if _, kept := byPath[canonMTPOutsidePrefix]; !kept {
		t.Fatalf("outside-Strata mtp-q8/mtp-Qwen.gguf must NOT be hidden: %+v", reg.Models)
	}
	// TotalModelBytes: standalone GGUF (2000+500) + standalone MTP (128) + outside mtp-q8 (128) + Strata pack unique files (1000; shard2 already counted) = 3756.
	if reg.TotalModelBytes != 3756 {
		t.Fatalf("TotalModelBytes = %d, want 3756", reg.TotalModelBytes)
	}
}
