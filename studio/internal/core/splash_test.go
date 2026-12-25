package core

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"inferyard/internal/enginecatalog"
)

func TestSplashCatalogEntryAndHardwareGating(t *testing.T) {
	t.Cleanup(SetTestHostDarwinHardware(func() (string, string) { return "26.4", "Apple M3 Max" }))
	_, splashRel, ok := enginecatalog.Embedded().Track("splash")
	if !ok || splashRel.Version == "" {
		t.Fatalf("expected embedded verified splash release, got ok=%v rel=%+v", ok, splashRel)
	}

	entry, ok := CatalogEntryByID("engine-splash-macos-arm64")
	if !ok {
		t.Fatal("expected Splash catalog entry engine-splash-macos-arm64")
	}
	if entry.Family != "splash" || !entry.Downloadable() || entry.Reason != "" {
		t.Fatalf("expected Splash entry downloadable on M3/macOS 26.4, got %+v", entry)
	}
	wantSubstr := "/incoai/splash/releases/download/" + splashRel.Version + "/splash-" + splashRel.Version + "-arm64-macos26.tar.gz"
	if !strings.Contains(entry.URL, wantSubstr) {
		t.Fatalf("unexpected Splash catalog URL: %q (want substring %q)", entry.URL, wantSubstr)
	}

	fam, ok := DefaultEngineCatalog().FamilyByID("splash")
	if !ok {
		t.Fatal("expected splash family in DefaultEngineCatalog()")
	}
	if fam.Name != "Splash" || fam.ModelFormat != "gguf_mlx" || ModelFormatLabel(fam.ModelFormat) != "GGUF / MLX" {
		t.Fatalf("unexpected Splash family metadata: %+v", fam)
	}
	if len(fam.Releases) == 0 || len(fam.Releases[0].Builds) == 0 {
		t.Fatalf("expected Splash release & build in catalog: %+v", fam)
	}
	b := fam.Releases[0].Builds[0]
	if b.AcquireMode != EngineAcquireDirect || b.Platform != "darwin/arm64" || b.InstallCommand != "brew install incoai/tap/splash" || b.Note == "" {
		t.Fatalf("unexpected Splash build spec: %+v", b)
	}

	// Verified feed mapping includes splash track.
	rem := verifiedCatalogToRemoteReleases(enginecatalog.Embedded(), "darwin/arm64", "", time.Now().UTC())
	spRem, ok := rem["splash"]
	if !ok || spRem.Family != "splash" || spRem.Version != splashRel.Version || len(spRem.Assets) == 0 {
		t.Fatalf("unexpected verifiedCatalogToRemoteReleases splash entry: %+v ok=%v (want version %q)", spRem, ok, splashRel.Version)
	}

	// Hardware gating: Apple M2 rejected even on macOS 26.4.
	restoreM2 := SetTestHostDarwinHardware(func() (string, string) { return "26.4", "Apple M2 Max" })
	defer restoreM2()
	entryM2, _ := CatalogEntryByID("engine-splash-macos-arm64")
	if entryM2.Downloadable() || !strings.Contains(entryM2.Reason, "Apple M3+") {
		t.Fatalf("expected Splash rejected on Apple M2, got downloadable=%v reason=%q", entryM2.Downloadable(), entryM2.Reason)
	}

	// Hardware gating: macOS 15.4 rejected even on Apple M4.
	restoreOS := SetTestHostDarwinHardware(func() (string, string) { return "15.4", "Apple M4 Pro" })
	defer restoreOS()
	entryOldOS, _ := CatalogEntryByID("engine-splash-macos-arm64")
	if entryOldOS.Downloadable() || !strings.Contains(entryOldOS.Reason, "macOS 26.4+") {
		t.Fatalf("expected Splash rejected on macOS 15.4, got downloadable=%v reason=%q", entryOldOS.Downloadable(), entryOldOS.Reason)
	}
}

func TestSplashCompatibilityAndSnapshotHardwareGating(t *testing.T) {
	t.Cleanup(SetTestHostDarwinHardware(func() (string, string) { return "26.4", "Apple M3 Pro" }))

	splashEng := EngineAsset{Name: "Splash · 1.9.1", Family: "splash", Backend: "metal", Version: "1.9.1"}
	llamaEng := EngineAsset{Name: "llama.cpp · b13642", Family: "llama-cpp", Backend: "metal", Version: "b13642"}
	ggufModel := ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Available: true}
	qwen4Model := ModelAsset{Name: "Qwen4-35B-A3B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen4exp", Available: true}
	mlxDir := ModelAsset{Name: "Qwen3-8B-4bit", Format: "directory", QuantFormat: "mlx", Available: true}
	hfQuantDir := ModelAsset{Name: "Model-AWQ", Format: "directory", QuantFormat: "hf_quant", Available: true}
	strataPack := ModelAsset{Name: "PolyStrata-Pack", Format: "strata_pack", PackFamily: "polystrata", Available: true}

	if !CompatibleStandaloneEngine(ggufModel, splashEng) || !CompatibleStandaloneEngine(qwen4Model, splashEng) || !CompatibleStandaloneEngine(mlxDir, splashEng) {
		t.Fatal("expected Splash compatible with GGUF, Qwen4 GGUF, and MLX directory on M3 / macOS 26.4")
	}
	if CompatibleStandaloneEngine(hfQuantDir, splashEng) || CompatibleStandaloneEngine(strataPack, splashEng) {
		t.Fatal("expected Splash incompatible with hf_quant directory and strata_pack")
	}

	ranked := RankedModelEngines(ggufModel, []EngineAsset{splashEng, llamaEng}, ModelEvidenceSummary{})
	if len(ranked) != 2 || !slices.ContainsFunc(ranked, func(e EngineAsset) bool { return e.Family == "splash" }) {
		t.Fatalf("expected Splash ranked for GGUF on compatible M3 host, got %+v", ranked)
	}

	// Snapshot-based gating works independently of local host hardware.
	m2Snap := json.RawMessage(`{"hardware":{"platform":"Darwin","os_version":"26.4","cpu_model":"Apple M2 Pro"}}`)
	m3Snap := json.RawMessage(`{"hardware":{"platform":"Darwin","os_version":"26.4","cpu_model":"Apple M3 Max"}}`)
	oldMacSnap := json.RawMessage(`{"hardware":{"platform":"Darwin","os_version":"15.4","cpu_model":"Apple M4 Max"}}`)
	if CompatibleStandaloneEngineForSnapshot(ggufModel, splashEng, m2Snap) {
		t.Fatal("expected M2 snapshot rejected for Splash")
	}
	if CompatibleStandaloneEngineForSnapshot(ggufModel, splashEng, oldMacSnap) {
		t.Fatal("expected macOS 15.4 snapshot rejected for Splash")
	}
	if !CompatibleStandaloneEngineForSnapshot(mlxDir, splashEng, m3Snap) {
		t.Fatal("expected M3 + macOS 26.4 snapshot accepted for Splash MLX directory")
	}

	// Local M2 host rejects Splash in CompatibleStandaloneEngine and RankedModelEngines.
	restoreM2 := SetTestHostDarwinHardware(func() (string, string) { return "26.4", "Apple M2" })
	defer restoreM2()
	if CompatibleStandaloneEngine(ggufModel, splashEng) || CompatibleStandaloneEngine(mlxDir, splashEng) {
		t.Fatal("expected M2 host to reject Splash")
	}
	rankedM2 := RankedModelEngines(ggufModel, []EngineAsset{splashEng, llamaEng}, ModelEvidenceSummary{})
	if len(rankedM2) != 1 || rankedM2[0].Family != "llama-cpp" {
		t.Fatalf("expected Splash excluded on M2 host, got %+v", rankedM2)
	}
}

func TestSplashVersionExtractionUpdateEvalAndDiscovery(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)

	// 1. Bare binary discovery skips internal engine/splash payload and sets family=splash.
	splashDir := filepath.Join(ws, "engines", "splash-1.9.1")
	rootBin := filepath.Join(splashDir, "splash")
	nestedBin := filepath.Join(splashDir, "engine", "splash")
	mustWriteFile(t, rootBin, []byte("#!/bin/sh\necho 'Splash 1.9.1'\n"), 0o755)
	mustWriteFile(t, nestedBin, []byte("#!/bin/sh\necho 'Splash 1.9.1'\n"), 0o755)
	mustWriteFile(t, filepath.Join(splashDir, "release.json"), []byte(`{"version":"1.9.1"}`), 0o600)

	scanned := scanEngineBinaries(filepath.Join(ws, "engines"))
	if len(scanned) != 1 {
		t.Fatalf("expected 1 Splash binary discovered (skipping internal engine/splash), got %d: %+v", len(scanned), scanned)
	}
	nameEntries(scanned, true)
	if scanned[0].family != "splash" || scanned[0].engine.Family != "splash" || scanned[0].engine.Name != "Splash · 1.9.1" {
		t.Fatalf("unexpected discovered Splash entry: %+v", scanned[0])
	}

	// 2. extractInstalledVersion reads release.json (no probe) and probes `splash --version` ("Splash 1.9.1").
	if got := s.extractInstalledVersion(t.Context(), scanned[0], "splash", false); got != "1.9.1" {
		t.Fatalf("extractInstalledVersion(release.json) = %q, want 1.9.1", got)
	}
	if runtime.GOOS != "windows" {
		probeDir := t.TempDir()
		probeBin := filepath.Join(probeDir, "splash")
		mustWriteFile(t, probeBin, []byte("#!/bin/sh\necho 'Splash 1.9.1'\n"), 0o755)
		probeEntry := registryEntry{path: probeBin, family: "splash", engine: EngineAsset{Name: "Splash", Family: "splash"}}
		if got := s.extractInstalledVersion(t.Context(), probeEntry, "splash", true); got != "1.9.1" {
			t.Fatalf("extractInstalledVersion(probe --version) = %q, want 1.9.1", got)
		}
	}

	// 3. managedBinaryReceipt infers family=splash from incoai/splash URL.
	_, splashRel, ok := enginecatalog.Embedded().Track("splash")
	if !ok || splashRel.Version == "" || len(splashRel.Builds) == 0 || len(splashRel.Builds[0].Artifacts) == 0 {
		t.Fatalf("expected embedded verified splash artifact, got ok=%v rel=%+v", ok, splashRel)
	}
	spURL := splashRel.Builds[0].Artifacts[0].URL
	rec := managedBinaryReceipt(spURL)
	if rec.Family != "splash" || rec.Version != splashRel.Version || rec.BuildID != "engine-splash-macos-arm64" {
		t.Fatalf("unexpected managedBinaryReceipt for Splash: %+v (want version %q)", rec, splashRel.Version)
	}

	// 4. evaluateEngineUpdates returns EngineUpdateActionDownload for managed Splash and brew upgrade hint for Homebrew Splash.
	const testSHA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	eval := evaluateEngineUpdates(engineUpdateEvalInput{
		platform: "darwin/arm64",
		engines: []registryEntry{
			{engine: EngineAsset{Name: "Splash · 1.8.0", Family: "splash"}, family: "splash", path: rootBin},
			{engine: EngineAsset{Name: "Splash · brew", Family: "splash"}, family: "splash", path: "/opt/homebrew/bin/splash"},
		},
		versionByName: map[string]string{"Splash · 1.8.0": "1.8.0", "Splash · brew": "1.8.0"},
		remote: map[string]remoteEngineRelease{
			"splash": {
				Key: "splash", Family: "splash", Distribution: "incoai", Version: "1.9.2",
				ReleaseURL: "https://github.com/incoai/splash/releases/tag/1.9.2",
				Assets: []remoteReleaseAsset{{
					Name:   "splash-1.9.2-arm64-macos26.tar.gz",
					URL:    "https://github.com/incoai/splash/releases/download/1.9.2/splash-1.9.2-arm64-macos26.tar.gz",
					Bytes:  12345678,
					SHA256: testSHA,
				}},
			},
		},
	})
	managedUpd := eval["Splash · 1.8.0"]
	if !managedUpd.HasUpdate || managedUpd.Action != EngineUpdateActionDownload || managedUpd.ArchiveSHA256 != testSHA || !strings.Contains(managedUpd.DownloadURL, "splash-1.9.2-arm64-macos26.tar.gz") {
		t.Fatalf("unexpected managed Splash update info: %+v", managedUpd)
	}
	brewUpd := eval["Splash · brew"]
	if !brewUpd.HasUpdate || brewUpd.Action != EngineUpdateActionDrawer || brewUpd.HintCommand != "brew upgrade splash" {
		t.Fatalf("unexpected Homebrew Splash update info: %+v", brewUpd)
	}
}

func TestSplashRunParamsKVFactorAndSweep(t *testing.T) {
	req := StandaloneStartRequest{
		Model:       "Qwen3-8B-Q4_K_M.gguf",
		Engine:      "Splash · 1.9.1",
		ContextSize: 16384,
		ExtraArgs: []string{
			"--kv-format", "int8",
			"--state-format", "fp32",
			"--weights", "original",
			"--activations", "auto",
			"--verify-rows", "all",
			"--max-concurrent-requests", "64",
			"--max-memory", "32G",
			"--disable-ane",
			"--language-only",
		},
	}
	p := ParseDrawerRunParams("splash", req)
	if p.SplashKVFormat != "int8" || p.SplashStateFormat != "fp32" || p.SplashWeights != "original" ||
		p.SplashActivations != "auto" || p.SplashVerifyRows != "all" || p.SplashMaxConc != "64" ||
		p.SplashMaxMemory != "32G" || p.SplashDisableANE != "on" || p.SplashLanguageOnly != "on" || len(p.ExtraArgs) != 0 {
		t.Fatalf("unexpected ParseDrawerRunParams(splash): %+v", p)
	}
	composed := p.ComposeExtraArgs("splash")
	for _, want := range []string{"--kv-format", "int8", "--state-format", "fp32", "--weights", "original", "--activations", "auto", "--verify-rows", "all", "--max-concurrent-requests", "64", "--max-memory", "32G", "--disable-ane", "--language-only"} {
		if !slices.Contains(composed, want) {
			t.Fatalf("composed Splash args %v missing %q", composed, want)
		}
	}

	// Alternate valid Splash 1.9.1 values parse into drawer fields cleanly.
	pAlt := ParseDrawerRunParams("splash", StandaloneStartRequest{
		ExtraArgs: []string{
			"--kv-format", "nvfp4",
			"--state-format", "bf16",
			"--weights", "auto",
			"--activations", "bf16",
			"--verify-rows", "auto",
			"--max-concurrent-requests", "32",
			"--max-memory", "64G",
		},
	})
	if pAlt.SplashKVFormat != "nvfp4" || pAlt.SplashStateFormat != "bf16" || pAlt.SplashWeights != "auto" ||
		pAlt.SplashActivations != "bf16" || pAlt.SplashVerifyRows != "auto" || pAlt.SplashMaxConc != "32" ||
		pAlt.SplashMaxMemory != "64G" || len(pAlt.ExtraArgs) != 0 {
		t.Fatalf("unexpected alternate ParseDrawerRunParams(splash): %+v", pAlt)
	}
	if pMuse := ParseDrawerRunParams("splash", StandaloneStartRequest{ExtraArgs: []string{"--kv-format", "q4_gs32_zpf16"}}); pMuse.SplashKVFormat != "q4_gs32_zpf16" || len(pMuse.ExtraArgs) != 0 {
		t.Fatalf("expected q4_gs32_zpf16 parsed into SplashKVFormat, got %+v", pMuse)
	}

	// Legacy invalid values are NOT accepted into Splash drawer fields.
	pBad := ParseDrawerRunParams("splash", StandaloneStartRequest{
		ExtraArgs: []string{"--kv-format", "q8_0", "--state-format", "f32", "--activations", "fp16", "--verify-rows", "16", "--max-memory", "32g"},
	})
	if pBad.SplashKVFormat != "" || pBad.SplashStateFormat != "" || pBad.SplashActivations != "" || pBad.SplashVerifyRows != "" || pBad.SplashMaxMemory != "" {
		t.Fatalf("expected invalid Splash CLI values left out of drawer fields, got %+v", pBad)
	}

	// Tier presets use real Splash 1.9.1 CLI values and round-trip through InferRunParamsTier.
	memTier := RunParams{}.WithTier("splash", RunParamsTierMemory)
	if memTier.SplashKVFormat != "int8" || memTier.SplashStateFormat != "bf16" || memTier.SplashMaxConc != "1" || InferRunParamsTier("splash", memTier) != RunParamsTierMemory {
		t.Fatalf("unexpected splash memory tier: %+v", memTier)
	}
	tpTier := RunParams{}.WithTier("splash", RunParamsTierThroughput)
	if tpTier.SplashKVFormat != "int8" || tpTier.SplashMaxConc != "4" || InferRunParamsTier("splash", tpTier) != RunParamsTierThroughput {
		t.Fatalf("unexpected splash throughput tier: %+v", tpTier)
	}

	// Splash defaults to int8 KV format when --kv-format is omitted.
	if got := ExtraArgsKVFactor("splash", nil); got != 0.55 {
		t.Fatalf("ExtraArgsKVFactor(splash, nil) = %v, want 0.55", got)
	}
	if got := ExtraArgsKVFactor("splash", []string{"--kv-format", "int8"}); got != 0.55 {
		t.Fatalf("ExtraArgsKVFactor(int8) = %v, want 0.55", got)
	}
	if got := ExtraArgsKVFactor("splash", []string{"--kv-format", "nvfp4"}); got != 0.32 {
		t.Fatalf("ExtraArgsKVFactor(nvfp4) = %v, want 0.32", got)
	}
	if got := ExtraArgsKVFactor("splash", []string{"--kv-format", "q4_gs32_zpf16"}); got != 0.32 {
		t.Fatalf("ExtraArgsKVFactor(q4_gs32_zpf16) = %v, want 0.32", got)
	}
	if got := ExtraArgsKVFactor("splash", []string{"--kv-format", "bf16"}); got != 1.0 {
		t.Fatalf("ExtraArgsKVFactor(bf16) = %v, want 1.0", got)
	}

	// Sweep validator matches real Splash 1.9.1 enums and concurrency cap [1, 64].
	for _, tc := range []struct {
		field RunParamField
		val   string
		want  bool
	}{
		{RunParamSplashKVFormat, "int8", true},
		{RunParamSplashKVFormat, "bf16", true},
		{RunParamSplashKVFormat, "nvfp4", true},
		{RunParamSplashKVFormat, "q4_gs32_zpf16", true},
		{RunParamSplashKVFormat, "q8_0", false},
		{RunParamSplashStateFormat, "fp32", true},
		{RunParamSplashStateFormat, "bf16", true},
		{RunParamSplashStateFormat, "f32", false},
		{RunParamSplashWeights, "original", true},
		{RunParamSplashWeights, "auto", true},
		{RunParamSplashWeights, "q8_0", false},
		{RunParamSplashActivations, "auto", true},
		{RunParamSplashActivations, "bf16", true},
		{RunParamSplashActivations, "fp16", false},
		{RunParamSplashVerifyRows, "auto", true},
		{RunParamSplashVerifyRows, "all", true},
		{RunParamSplashVerifyRows, "16", false},
		{RunParamSplashMaxConc, "1", true},
		{RunParamSplashMaxConc, "64", true},
		{RunParamSplashMaxConc, "65", false},
		{RunParamSplashMaxConc, "0", false},
		{RunParamOMLXMaxConc, "128", true},
	} {
		if got := ValidSweepValue(tc.field, tc.val); got != tc.want {
			t.Errorf("ValidSweepValue(%q, %q) = %v, want %v", tc.field, tc.val, got, tc.want)
		}
	}

	items, apiErr := BuildSweepItems("splash", StandaloneStartRequest{Model: req.Model, Engine: req.Engine, ContextSize: 8192}, []SweepAxis{
		{Field: RunParamSplashKVFormat, Values: []string{"int8", "bf16", "nvfp4", "q4_gs32_zpf16"}},
		{Field: RunParamSplashMaxConc, Values: []string{"1", "64"}},
	}, nil)
	if apiErr != nil || len(items) != 8 {
		t.Fatalf("BuildSweepItems(splash) = len %d err=%+v", len(items), apiErr)
	}
	for _, it := range items {
		if it.Status != SweepItemPending {
			t.Fatalf("expected pending Splash sweep item, got %+v", it)
		}
	}
	if _, badErr := BuildSweepItems("splash", StandaloneStartRequest{Model: req.Model, Engine: req.Engine, ContextSize: 8192}, []SweepAxis{
		{Field: RunParamSplashMaxConc, Values: []string{"65"}},
	}, nil); badErr == nil {
		t.Fatal("expected BuildSweepItems(splash) to reject max-concurrent-requests=65")
	}
}
