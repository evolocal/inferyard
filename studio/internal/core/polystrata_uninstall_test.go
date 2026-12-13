package core

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestDeleteManagedPolystrataEngineVenvExternalAndSafetyGuards(t *testing.T) {
	_, base := isolatedHomeAndBase(t)
	ws := filepath.Join(base, "ws")
	modelsRoot, resultsRoot := filepath.Join(ws, "models"), filepath.Join(ws, "results")
	dataDir := filepath.Join(modelsRoot, "polystrata-data")
	mustMkdir(t, ws, modelsRoot, resultsRoot, dataDir)
	mustWriteFile(t, filepath.Join(dataDir, "models", "kept.bin"), []byte("kept"), 0o600)
	mustWriteFile(t, filepath.Join(resultsRoot, "run-1", "manifest.json"), []byte("{}"), 0o644)

	managedDir := filepath.Join(ws, "engines", "polystrata-managed")
	managedInst := setupPolystrataInstallFixture(t, managedDir, dataDir, "v0.1.45-poly.10", true)
	hostPython := filepath.Join(base, "uv-python", "bin", "python3.12")
	mustWriteFile(t, hostPython, []byte("#!/bin/sh\n"), 0o755)
	mustWriteFile(t, filepath.Join(managedDir, ".venv", "pyvenv.cfg"), []byte("home = "+filepath.ToSlash(base)+"\n"), 0o644)
	if runtime.GOOS != "windows" {
		mustMkdir(t, filepath.Join(managedDir, ".venv", "bin"))
		must(t, os.Symlink(hostPython, filepath.Join(managedDir, ".venv", "bin", "python3")))
	}
	extInst := setupPolystrataInstallFixture(t, filepath.Join(base, "external-ps"), dataDir, "v0.1.44-ext", true)
	noReceiptInst := setupPolystrataInstallFixture(t, filepath.Join(ws, "engines", "polystrata-noreceipt"), dataDir, "v0.1.43-nr", false)

	s := testService(t)
	configureTestService(s, ws, managedInst, extInst, noReceiptInst)
	s.checkMu.Lock()
	s.checks[managedInst] = engineCheckEntry{key: installationKey(managedInst), verified: true, result: EngineEligibility{State: EngineCheckEligible, Family: "polystrata"}}
	s.checkNames = []engineCheckTarget{{name: "PolyStrata · v0.1.45-poly.10", path: managedInst, key: installationKey(managedInst)}}
	s.checkMu.Unlock()

	names := map[string]string{}
	wantDel := map[string]bool{managedInst: true, extInst: false, noReceiptInst: false}
	for _, e := range s.Registry().Engines {
		if want, ok := wantDel[e.Path]; ok {
			names[e.Path] = e.Name
			if e.Deletable != want {
				t.Fatalf("engine %s Deletable=%v, want %v: %+v", e.Path, e.Deletable, want, e)
			}
		}
	}
	if len(names) != 3 {
		t.Fatalf("missing engines in registry: %+v", s.Registry().Engines)
	}

	info, err := s.InspectDeleteAsset("engine", names[managedInst])
	mustAPI(t, err)
	if info.Scope != "polystrata_engine" || info.ReclaimableBytes == nil || *info.ReclaimableBytes < 2048 || !info.KeepsModelData {
		t.Fatalf("unexpected InspectDeleteAsset result: %+v", info)
	}
	if _, err := s.InspectDeleteAsset("engine", names[extInst]); err == nil || err.Code != "asset_not_deletable" {
		t.Fatalf("expected asset_not_deletable for external PolyStrata, got %+v", err)
	}

	mustAPI(t, s.DeleteManagedAsset("engine", names[managedInst]))
	wait(t, func() bool { return !s.Registry().Refreshing })
	mustNotExist(t, managedDir)
	mustExist(t, hostPython)
	mustExist(t, filepath.Join(resultsRoot, "run-1", "manifest.json"))
	insts := s.Settings().Settings.EngineInstallations
	if slices.Contains(insts, managedInst) || !slices.Contains(insts, extInst) || !slices.Contains(insts, noReceiptInst) {
		t.Fatalf("unexpected EngineInstallations after uninstall: %+v", insts)
	}
	if _, exists := s.EngineChecks().Engines[names[managedInst]]; exists {
		t.Fatalf("uninstalled engine should be removed from EngineChecks: %+v", s.EngineChecks().Engines)
	}
	for _, blocked := range []string{names[extInst], names[noReceiptInst]} {
		if err := s.DeleteManagedAsset("engine", blocked); err == nil || err.Code != "asset_not_deletable" {
			t.Fatalf("expected asset_not_deletable deleting %s, got %+v", blocked, err)
		}
	}
}

func TestDeleteManagedPolystrataEngineRejectsEscapingSymlinkAndEvidence(t *testing.T) {
	_, base := isolatedHomeAndBase(t)
	ws := filepath.Join(base, "ws")
	dataDir := filepath.Join(ws, "models", "polystrata-data")
	mustMkdir(t, ws, dataDir)

	evidenceDir := filepath.Join(ws, "engines", "polystrata-ev")
	evInst := setupPolystrataInstallFixture(t, evidenceDir, dataDir, "v0.1.45-ev", true)
	mustWriteFile(t, filepath.Join(evidenceDir, "manifest.json"), []byte("{}"), 0o644)

	installs := []string{evInst}
	var escapeInst, outsideSecret string
	if runtime.GOOS != "windows" {
		outsideSecret = filepath.Join(base, "outside-secret.txt")
		mustWriteFile(t, outsideSecret, []byte("keep"), 0o644)
		escapeDir := filepath.Join(ws, "engines", "polystrata-esc")
		escapeInst = setupPolystrataInstallFixture(t, escapeDir, dataDir, "v0.1.45-esc", true)
		must(t, os.Symlink(outsideSecret, filepath.Join(escapeDir, "bad-link.dylib")))

		realTarget := filepath.Join(base, "real-linked-ps")
		setupPolystrataInstallFixture(t, realTarget, dataDir, "v0.1.45-lnk", true)
		linkedDir := filepath.Join(ws, "engines", "polystrata-link")
		must(t, os.Symlink(realTarget, linkedDir))
		installs = append(installs, escapeInst, filepath.Join(linkedDir, "installation.json"))
	}

	s := testService(t)
	configureTestService(s, ws, installs...)
	for _, e := range s.Registry().Engines {
		switch e.Path {
		case evInst:
			if err := s.DeleteManagedAsset("engine", e.Name); err == nil || err.Code != "asset_not_deletable" {
				t.Fatalf("expected asset_not_deletable for sealed evidence, got %+v", err)
			}
			mustExist(t, evInst)
		case escapeInst:
			if runtime.GOOS != "windows" {
				if err := s.DeleteManagedAsset("engine", e.Name); err == nil || err.Code != "asset_not_deletable" {
					t.Fatalf("expected asset_not_deletable for escaping symlink, got %+v", err)
				}
				mustExist(t, outsideSecret)
			}
		default:
			if runtime.GOOS != "windows" && strings.Contains(e.Name, "v0.1.45-lnk") && e.Deletable {
				t.Fatalf("symlinked install dir must not be Deletable: %+v", e)
			}
		}
	}
}

func TestDeleteManagedPolystrataModelsSharedExternalAndBusyGuards(t *testing.T) {
	_, base := isolatedHomeAndBase(t)
	ws := filepath.Join(base, "ws")
	modelsRoot := filepath.Join(ws, "models")
	dataDir := filepath.Join(modelsRoot, "polystrata-data")
	mustMkdir(t, ws, dataDir)
	psDir := filepath.Join(ws, "engines", "polystrata-main")
	psInst := setupPolystrataInstallFixture(t, psDir, dataDir, "v0.1.45-poly.10", true)

	packExclDir := filepath.Join(dataDir, "packs", "excl")
	mustWriteFile(t, filepath.Join(packExclDir, "weights.bin"), bytes.Repeat([]byte("a"), 120), 0o600)
	cfgExclPack := writeStrataConfigFixture(t, filepath.Join(dataDir, "models", "excl", "strata-excl-pack.json"), "Excl Pack", []string{"--pack", packExclDir})

	shard1 := filepath.Join(dataDir, "models", "split-excl", "m-00001-of-00002.gguf")
	shard2 := filepath.Join(dataDir, "models", "split-excl", "m-00002-of-00002.gguf")
	mustWriteFile(t, shard1, bytes.Repeat([]byte("s"), 150), 0o600)
	mustWriteFile(t, shard2, bytes.Repeat([]byte("s"), 250), 0o600)
	cfgSplitExcl := writeStrataConfigFixture(t, filepath.Join(psDir, "strata-split-excl.json"), "Split Excl", []string{"--model", shard1})
	cfgBroken := writeStrataConfigFixture(t, filepath.Join(dataDir, "models", "broken", "strata-broken.json"), "Broken Pack", []string{"--model", filepath.Join(dataDir, "models", "broken", "missing.gguf")})

	sharedPackDir := filepath.Join(dataDir, "packs", "shared-pack")
	sharedPackFile := filepath.Join(sharedPackDir, "weights.gguf")
	mustWriteFile(t, sharedPackFile, bytes.Repeat([]byte("p"), 512), 0o600)
	cfgSharedPackA := writeStrataConfigFixture(t, filepath.Join(dataDir, "models", "sa", "strata-shared-a.json"), "Shared Pack A", []string{"--pack", sharedPackDir})
	cfgSharedPackB := writeStrataConfigFixture(t, filepath.Join(dataDir, "models", "sb", "strata-shared-b.json"), "Shared File B", []string{"--model", sharedPackFile})

	shShard1 := filepath.Join(dataDir, "models", "split-shared", "sh-00001-of-00002.gguf")
	shShard2 := filepath.Join(dataDir, "models", "split-shared", "sh-00002-of-00002.gguf")
	mustWriteFile(t, shShard1, bytes.Repeat([]byte("1"), 300), 0o600)
	mustWriteFile(t, shShard2, bytes.Repeat([]byte("2"), 300), 0o600)
	cfgSplitShA := writeStrataConfigFixture(t, filepath.Join(psDir, "strata-sh-a.json"), "Split Shared A", []string{"--model", shShard1})
	cfgSplitShB := writeStrataConfigFixture(t, filepath.Join(psDir, "strata-sh-b.json"), "Split Shared B", []string{"--model", shShard2})

	extModelInRoot, extModelOutside := filepath.Join(modelsRoot, "shared-in-root.gguf"), filepath.Join(base, "outside.gguf")
	mustWriteFile(t, extModelInRoot, bytes.Repeat([]byte("x"), 64), 0o600)
	mustWriteFile(t, extModelOutside, bytes.Repeat([]byte("y"), 64), 0o600)
	cfgExternal := writeStrataConfigFixture(t, filepath.Join(psDir, "strata-ext.json"), "External Refs", []string{"--model", extModelInRoot, "--mmproj", extModelOutside})

	s := testService(t)
	configureTestService(s, ws, psInst)
	findModel := func(cfgPath string) ModelAsset {
		t.Helper()
		for _, m := range s.Registry().Models {
			if m.Path == cfgPath {
				return m
			}
		}
		t.Fatalf("missing strata_pack model for %s", cfgPath)
		return ModelAsset{}
	}

	for _, busy := range []struct {
		kind, name string
		set        func()
	}{
		{"model", findModel(cfgExclPack).Name, func() { s.downloads = []*downloadEntry{{Task: DownloadTask{TaskId: "dl-1", State: "downloading"}}} }},
		{"engine", s.Registry().Engines[0].Name, func() { s.downloads = nil; s.engine = &engineEntry{state: EngineState{State: "running"}} }},
		{"model", findModel(cfgExclPack).Name, func() { s.engine = nil; s.runs = []*runEntry{{Task: RunTask{TaskId: "run-1", State: "running"}}} }},
	} {
		s.mu.Lock()
		busy.set()
		s.mu.Unlock()
		if err := s.DeleteManagedAsset(busy.kind, busy.name); err == nil || err.Details["reason"] != "workspace_busy" {
			t.Fatalf("expected workspace_busy for %s %s, got %+v", busy.kind, busy.name, err)
		}
	}
	s.mu.Lock()
	s.runs = nil
	s.mu.Unlock()

	for _, cfg := range []string{cfgExclPack, cfgSplitExcl, cfgBroken} {
		m := findModel(cfg)
		if !m.Deletable {
			t.Fatalf("managed strata_pack %s should be Deletable", cfg)
		}
		mustAPI(t, s.DeleteManagedAsset("model", m.Name))
		wait(t, func() bool { return !s.Registry().Refreshing })
	}
	for _, p := range []string{packExclDir, cfgExclPack, shard1, shard2, filepath.Dir(shard1), cfgSplitExcl, cfgBroken, filepath.Dir(cfgBroken)} {
		mustNotExist(t, p)
	}
	for _, p := range []string{dataDir, filepath.Join(dataDir, "models"), filepath.Join(dataDir, "packs")} {
		mustExist(t, p)
	}

	for _, shared := range []struct {
		cfgA, cfgB, keepFile string
		deleteB              bool
	}{
		{cfgSharedPackA, cfgSharedPackB, sharedPackFile, true},
		{cfgSplitShA, cfgSplitShB, shShard1, false},
	} {
		st, err := os.Stat(shared.cfgA)
		must(t, err)
		info, apiErr := s.InspectDeleteAsset("model", findModel(shared.cfgA).Name)
		if apiErr != nil || !info.PreservedShared || *info.ReclaimableBytes != st.Size() {
			t.Fatalf("expected PreservedShared (size %d), got %+v err=%+v", st.Size(), info, apiErr)
		}
		mustAPI(t, s.DeleteManagedAsset("model", findModel(shared.cfgA).Name))
		mustExist(t, shared.keepFile)
		if shared.deleteB {
			mustAPI(t, s.DeleteManagedAsset("model", findModel(shared.cfgB).Name))
			mustNotExist(t, shared.keepFile)
		} else if bModel := findModel(shared.cfgB); !bModel.Available {
			t.Fatalf("Config B must remain available while sharing shard 2: %+v", bModel)
		}
	}

	extModel := findModel(cfgExternal)
	extInfo, err := s.InspectDeleteAsset("model", extModel.Name)
	if err != nil || extInfo.Scope != "polystrata_model_config_only" || !extInfo.PreservedExternal {
		t.Fatalf("unexpected external-ref InspectDeleteAsset result: %+v err=%+v", extInfo, err)
	}
	mustAPI(t, s.DeleteManagedAsset("model", extModel.Name))
	mustNotExist(t, cfgExternal)
	mustExist(t, extModelInRoot)
	mustExist(t, extModelOutside)
}

func TestDeleteManagedPolystrataEngineBundledBenchSamplesAndEvidenceGuards(t *testing.T) {
	_, base := isolatedHomeAndBase(t)
	ws := filepath.Join(base, "ws")
	dataDir := filepath.Join(ws, "models", "polystrata-data")
	mustMkdir(t, ws, dataDir)

	// 1. Managed PolyStrata with upstream docs/bench-results samples (events.jsonl + prompts/manifest.json + >64KiB log) is deletable.
	sampleDir := filepath.Join(ws, "engines", "polystrata-v0.2.20-poly.13")
	sampleInst := setupPolystrataV0220InstallFixture(t, sampleDir, dataDir, "0.2.20", polystrataDefaultSourceURL, polystrataDefaultSourceSHA256)
	mustWriteFile(t, filepath.Join(sampleDir, "docs", "bench-results", "2026-10-09-community-gfx1151-ud-iq4xs-0.1.41", "raw", "events.jsonl"),
		[]byte("{\"timestamp\":\"2026-10-09T01:02:03Z\",\"phase\":\"prefill\",\"event\":\"done\"}\n"), 0o644)
	mustWriteFile(t, filepath.Join(sampleDir, "docs", "bench-results", "2026-12-08-community-radeon-780m", "prompts", "manifest.json"),
		[]byte(`[{"id":"p1","file":"01.txt","tokens":128},{"id":"p2","file":"02.txt","tokens":256}]`), 0o644)
	mustWriteFile(t, filepath.Join(sampleDir, "bench", "results", "2026-12-10-community", "manifest.json"),
		[]byte(`{"model":"qwen3.8","prompts":2}`), 0o644)
	largeLogLine := []byte("{\"timestamp\":\"2026-12-08T00:00:00Z\",\"phase\":\"decode\",\"event\":\"token\",\"tps\":42.5}\n")
	mustWriteFile(t, filepath.Join(sampleDir, "terminal", "bench", "results", "large-sample", "events.jsonl"),
		bytes.Repeat(largeLogLine, 1200), 0o644)

	s := testService(t)
	configureTestService(s, ws, sampleInst)
	var sampleName string
	for _, e := range s.Registry().Engines {
		if e.Path == sampleInst {
			sampleName = e.Name
			if !e.Deletable {
				t.Fatalf("managed PolyStrata with upstream bench samples should be Deletable: %+v", e)
			}
		}
	}
	if sampleName == "" {
		t.Fatalf("missing sample PolyStrata in registry: %+v", s.Registry().Engines)
	}
	delInfo, apiErr := s.InspectDeleteAsset("engine", sampleName)
	mustAPI(t, apiErr)
	mustAPI(t, s.DeleteManagedAssetVerified("engine", sampleName, delInfo.TargetPath, delInfo.Fingerprint))
	mustNotExist(t, sampleDir)

	// 2. Genuine InferYard sealed evidence or forbidden markers must still fail with asset_not_deletable.
	rejectCases := []struct {
		name       string
		archiveSHA string
		relPath    string
		content    string
	}{
		{"root-manifest", polystrataDefaultSourceSHA256, "manifest.json", `[{"id":"p1"}]`},
		{"outside-prefix-manifest", polystrataDefaultSourceSHA256, "terminal/manifest.json", `[{"id":"p1"}]`},
		{"studio-json-under-docs", polystrataDefaultSourceSHA256, "docs/bench-results/run/studio.json", `{"runs":[]}`},
		{"run-result-under-docs", polystrataDefaultSourceSHA256, "docs/bench-results/run/run-result.json", `{"ok":true}`},
		{"inferyard-manifest-schema-version", polystrataDefaultSourceSHA256, "docs/bench-results/run/manifest.json", `{"schema_version":3,"run_id":"r1"}`},
		{"inferyard-manifest-benchmark-id", polystrataDefaultSourceSHA256, "docs/bench-results/run/manifest.json", `{"benchmark_id":"zh-core"}`},
		{"inferyard-manifest-bundle-id", polystrataDefaultSourceSHA256, "docs/bench-results/run/manifest.json", `{"bundle_id":"zh-core"}`},
		{"empty-object-manifest", polystrataDefaultSourceSHA256, "docs/bench-results/run/manifest.json", `{}`},
		{"invalid-json-manifest", polystrataDefaultSourceSHA256, "docs/bench-results/run/manifest.json", `not-json`},
		{"inferyard-events-event-type", polystrataDefaultSourceSHA256, "docs/bench-results/run/events.jsonl", "{\"event_type\":\"case_started\",\"run_id\":\"r1\"}\n"},
		{"inferyard-events-line2", polystrataDefaultSourceSHA256, "docs/bench-results/run/events.jsonl", "{\"phase\":\"init\"}\n{\"schema_version\":3}\n"},
		{"invalid-events-first-line", polystrataDefaultSourceSHA256, "docs/bench-results/run/events.jsonl", "plain text line\n"},
		{"missing-archive-sha", "", "docs/bench-results/run/prompts/manifest.json", `[{"id":"p1"}]`},
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(ws, "engines", "polystrata-reject-"+tc.name)
			inst := setupPolystrataV0220InstallFixture(t, dir, dataDir, "0.2.20", polystrataDefaultSourceURL, tc.archiveSHA)
			mustWriteFile(t, filepath.Join(dir, filepath.FromSlash(tc.relPath)), []byte(tc.content), 0o644)
			svc := testService(t)
			configureTestService(svc, ws, inst)
			engName := svc.Registry().Engines[0].Name
			if _, err := svc.InspectDeleteAsset("engine", engName); err == nil || err.Code != "asset_not_deletable" {
				t.Fatalf("%s: InspectDeleteAsset err = %+v, want asset_not_deletable", tc.name, err)
			}
			if err := svc.DeleteManagedAsset("engine", engName); err == nil || err.Code != "asset_not_deletable" {
				t.Fatalf("%s: DeleteManagedAsset err = %+v, want asset_not_deletable", tc.name, err)
			}
			mustExist(t, dir)
		})
	}
}
