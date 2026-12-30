package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"pgregory.net/rapid"

	"inferyard/internal/catalog"
	"inferyard/internal/embedded"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

type propFataler interface{ Fatalf(string, ...any) }

func propWriteFile(t propFataler, p string, data []byte, perm os.FileMode) {
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(p), err)
	}
	if err := os.WriteFile(p, data, perm); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}

func propMacSnapshot(totalGB, freeGB float64) json.RawMessage {
	raw, _ := json.Marshal(map[string]any{
		"hardware": map[string]any{
			"platform": "Darwin", "os_version": "15.4", "apple_silicon": true,
			"memory_total_bytes":     int64(totalGB * float64(catalog.GiB)),
			"memory_available_bytes": int64(freeGB * float64(catalog.GiB)),
			"gpu":                    map[string]any{"devices": []map[string]any{{"vendor": "Apple", "name": "Apple M4", "metal_supported": true}}},
		},
	})
	return raw
}

func TestPropG40Inkling2CompatDefaultEngineAndLogTail(t *testing.T) {
	t.Cleanup(SetTestHostDarwinHardware(func() (string, string) { return "26.4", "Apple M5 Pro" }))
	capAt := "2026-12-27T01:25:00Z"

	rapid.Check(t, func(rt *rapid.T) {
		lowBuild := rapid.IntRange(8000, 12773).Draw(rt, "low_build")
		okBuild := rapid.IntRange(12774, 18000).Draw(rt, "ok_build")
		q4Low := rapid.IntRange(8000, 12968).Draw(rt, "q4_low")
		q4OK := rapid.IntRange(12969, 18000).Draw(rt, "q4_ok")

		if SupportsQwen4LlamaVersion(fmt.Sprintf("b%d", q4Low)) || !SupportsQwen4LlamaVersion(fmt.Sprintf("b%d", q4OK)) {
			rt.Fatalf("SupportsQwen4LlamaVersion monotonicity failed for low=%d ok=%d", q4Low, q4OK)
		}

		museName := rapid.SampledFrom([]string{"Muse-Glimmer-1.5-Q4_K_M.gguf", "inkling2-custom.gguf", "test-inkling-2-q8.gguf"}).Draw(rt, "muse_name")
		muse := ModelAsset{Name: museName, Format: "gguf", Architecture: "muse-glimmer", Available: true}
		prismEng := EngineAsset{Name: fmt.Sprintf("llama.cpp · PrismML · b%d", okBuild), Family: "llama-cpp", Version: fmt.Sprintf("prism-b%d-abcdef1", okBuild), Distribution: "PrismML", Backend: "metal", IsDefault: true}
		oldOfficial := EngineAsset{Name: fmt.Sprintf("llama.cpp · b%d", lowBuild), Family: "llama-cpp", Version: fmt.Sprintf("b%d", lowBuild), Distribution: "ggml-org", Backend: "metal"}
		newOfficial := EngineAsset{Name: fmt.Sprintf("llama.cpp · b%d", okBuild), Family: "llama-cpp", Version: fmt.Sprintf("b%d", okBuild), Distribution: "ggml-org", Backend: "metal", IsDefault: true}
		if CompatibleStandaloneEngine(muse, prismEng) || CompatibleStandaloneEngine(muse, oldOfficial) || !CompatibleStandaloneEngine(muse, newOfficial) {
			rt.Fatalf("Inkling2 compat mismatch for muse=%q low=%d ok=%d", muse.Name, lowBuild, okBuild)
		}

		stdModel := ModelAsset{Name: "Qwen3-8B-Q4_K_M.gguf", Format: "gguf", Architecture: "qwen3", Available: true, SizeBytes: ptr(int64(5 * catalog.GiB))}
		sel := SelectDefaultRunnableModel([]ModelAsset{stdModel}, []EngineAsset{prismEng, newOfficial}, DefaultModelSelectOptions{Snapshot: propMacSnapshot(64, 48), CapturedAt: &capAt})
		if !sel.Found || sel.Engine.Name != newOfficial.Name {
			rt.Fatalf("official llama.cpp must rank ahead of PrismML, got %q", sel.Engine.Name)
		}

		rootCause := "E llama_model_load: unknown pre-tokenizer type: " + rapid.StringMatching(`[a-z0-9]{4,10}`).Draw(rt, "rc_tok")
		noiseN := rapid.IntRange(2, 5).Draw(rt, "noise_n")
		lines := []string{"I srv init", rootCause}
		for i := range noiseN {
			lines = append(lines, fmt.Sprintf("E srv cleanup_%d: %s", i, strings.Repeat("n", rapid.IntRange(40, 120).Draw(rt, fmt.Sprintf("nlen_%d", i)))))
		}
		maxLines := rapid.IntRange(noiseN+2, exitNoticeLogTailLines).Draw(rt, "max_lines")
		kept := summarizeLogTailLines(strings.Join(lines, "\n"), maxLines)
		joined := strings.Join(kept, "\n")
		if len(kept) > maxLines || len(joined) > 2048 || !utf8.ValidString(joined) || !strings.Contains(joined, rootCause) {
			rt.Fatalf("summarizeLogTailLines failed: len=%d bytes=%d joined=%q", len(kept), len(joined), joined)
		}
	})
}

func TestPropG56NodeUpgradeErrorContextAndNonMutation(t *testing.T) {
	ws := initTestWorkspace(t)
	hub := newFakeRemoteHub()
	var failCode, failMsg string
	peer := &fakeNodePeer{
		id: "node-prop", connected: true,
		info: remote.NodePeerInfo{NodeID: "node-prop", Hostname: "box", OS: "linux", Arch: "amd64", Platform: "linux/amd64", CLIVersion: "v0.0.40"},
		handlers: map[string]func(any) (any, error){
			remote.MethodNodeCLIUpgrade: func(any) (any, error) { return nil, &remote.RPCError{Code: failCode, Message: failMsg} },
		},
	}
	hub.peers["node-prop"] = peer
	s := newTestService(t, ws, func(o *Options) { o.RemoteHub = hub })
	if _, apiErr := s.DecideNodePairing(remote.PairingDecision{RequestID: "r1", Option: remote.PairingApprove, DisplayName: "Box"}); apiErr != nil {
		t.Fatalf("DecideNodePairing: %+v", apiErr)
	}
	s.nodes.mu.Lock()
	s.nodes.records["node-prop"] = NodeRecord{NodeID: "node-prop", DisplayName: "Box", OS: "linux", Platform: "linux/amd64", CLIVersion: "v0.0.40"}
	s.nodes.runtimes["node-prop"] = &RemoteNodeRuntime{NodeID: "node-prop", NodeSnapshot: NodeSnapshot{Record: s.nodes.records["node-prop"], Online: true}}
	s.nodes.mu.Unlock()

	origVer := Version
	t.Cleanup(func() { Version = origVer })

	rapid.Check(t, func(rt *rapid.T) {
		remVer := fmt.Sprintf("0.0.%d", rapid.IntRange(10, 80).Draw(rt, "rem_ver"))
		targetVer := fmt.Sprintf("0.0.%d", rapid.IntRange(81, 150).Draw(rt, "tgt_ver"))
		osName := rapid.SampledFrom([]string{"linux", "darwin", "windows"}).Draw(rt, "os")
		plat := osName + "/amd64"
		Version = targetVer
		failCode = rapid.SampledFrom([]string{"cli_upgrade_failed", "cli_upgrade_unsupported", "method_not_found"}).Draw(rt, "fail_code")
		failMsg = "err-" + rapid.StringMatching(`[a-z]{4,8}`).Draw(rt, "fail_msg")

		peer.mu.Lock()
		peer.info.CLIVersion, peer.info.OS, peer.info.Platform = "v"+remVer, osName, plat
		peer.mu.Unlock()
		s.nodes.mu.Lock()
		rec := NodeRecord{NodeID: "node-prop", DisplayName: "Box", OS: osName, Platform: plat, CLIVersion: "v" + remVer}
		s.nodes.records["node-prop"], s.nodes.runtimes["node-prop"].Record = rec, rec
		s.nodes.mu.Unlock()

		_, apiErr := s.UpgradeNode(context.Background(), "node-prop")
		if apiErr == nil || apiErr.Details["remote_cli_version"] != remVer || apiErr.Details["target_version"] != targetVer || apiErr.Details["remote_os"] != osName || apiErr.Details["remote_platform"] != plat {
			rt.Fatalf("UpgradeNode missing context: err=%+v", apiErr)
		}
	})
}

func TestPropG56WithNodeUpgradeContextNonMutation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		remVer := fmt.Sprintf("0.0.%d", rapid.IntRange(10, 80).Draw(rt, "rem_ver"))
		targetVer := fmt.Sprintf("0.0.%d", rapid.IntRange(81, 150).Draw(rt, "tgt_ver"))
		osName := rapid.SampledFrom([]string{"linux", "darwin", "windows"}).Draw(rt, "os")
		plat := osName + "/amd64"
		origDetails := map[string]any{"existing": "keep"}
		baseErr := &ApiError{Code: "cli_upgrade_failed", Details: origDetails}
		snap := NodeSnapshot{Record: NodeRecord{CLIVersion: "  v" + remVer + "  ", OS: osName, Platform: plat}}
		wrapped := withNodeUpgradeContext(baseErr, snap, targetVer)
		if wrapped == nil || wrapped.Details["existing"] != "keep" || wrapped.Details["remote_cli_version"] != remVer || wrapped.Details["target_version"] != targetVer || len(origDetails) != 1 {
			rt.Fatalf("withNodeUpgradeContext failed/mutated: wrapped=%+v orig=%+v", wrapped, origDetails)
		}
		if withNodeUpgradeContext(nil, snap, targetVer) != nil {
			rt.Fatal("withNodeUpgradeContext(nil) != nil")
		}
	})
}

func TestPropG69StrataTerminalArtifactTracksPromotedRelease(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })
	_, embeddedRel := enginecatalog.Embedded().MustTrack("strata")
	platform := CurrentPlatform()
	if _, ok := embeddedRel.FindBuild(platform, ""); !ok {
		platform = "linux/amd64"
	}

	rapid.Check(t, func(rt *rapid.T) {
		relMinor := rapid.IntRange(10, 99).Draw(rt, "rel_minor")
		artMinor := rapid.IntRange(1, 9).Draw(rt, "art_minor")
		promoted, staleArtVer := fmt.Sprintf("v9.%d.0", relMinor), fmt.Sprintf("0.%d.1", artMinor)
		wantSHA := strings.Repeat(fmt.Sprintf("%x", relMinor%16), 64)

		var doc map[string]any
		_ = json.Unmarshal(embedded.VerifiedEnginesJSON(), &doc)
		strataFam := doc["engines"].(map[string]any)["strata"].(map[string]any)
		for _, r := range strataFam["releases"].([]any) {
			rel := r.(map[string]any)
			if rel["track"] != "strata" {
				continue
			}
			rel["version"] = promoted
			for _, bRaw := range rel["builds"].([]any) {
				b := bRaw.(map[string]any)
				if b["platform"] == platform {
					art := b["artifacts"].([]any)[0].(map[string]any)
					art["version"], art["sha256"] = staleArtVer, wantSHA
				}
			}
		}
		raw, _ := json.Marshal(doc)
		live, err := enginecatalog.Parse(raw)
		if err != nil {
			rt.Fatalf("enginecatalog.Parse: %v", err)
		}
		enginecatalog.SetLive(live)
		if got, ok := strataTerminalArtifact(platform); !ok || got.Version != promoted || got.SHA256 != wantSHA {
			rt.Fatalf("strataTerminalArtifact = (%+v, %v), want ver=%q sha=%q", got, ok, promoted, wantSHA)
		}
	})
}

func TestPropG74PolystrataReceiptVersionEmptyPinnedCommit(t *testing.T) {
	origCommit := provisioning.PolystrataPinnedCommit
	t.Cleanup(func() { provisioning.PolystrataPinnedCommit = origCommit })
	dir := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		provisioning.PolystrataPinnedCommit = ""
		commitHex := rapid.StringMatching(`[0-9a-f]{40}`).Draw(rt, "commit_hex")
		subDir := filepath.Join(dir, "c-"+commitHex[:8])
		raw, _ := json.Marshal(strataRuntimeReceipt{Definition: provisioning.PolystrataRuntimeReceiptDef, Source: "https://github.com/simplexai-labs/PolyStrata/archive/" + commitHex + ".tar.gz", ArchiveSHA256: strings.Repeat("a", 64)})
		propWriteFile(rt, filepath.Join(subDir, ".inferyard-runtime.json"), raw, 0o600)
		if got := readPolystrataReceiptVersion(subDir); got != "" {
			rt.Fatalf("empty PolystrataPinnedCommit matched %q as %q", commitHex, got)
		}

		tagVer := fmt.Sprintf("v0.2.%d-poly.%d", rapid.IntRange(1, 50).Draw(rt, "tag_pat"), rapid.IntRange(1, 20).Draw(rt, "poly_n"))
		tagDir := filepath.Join(dir, "t-"+tagVer)
		tagRaw, _ := json.Marshal(strataRuntimeReceipt{Definition: provisioning.PolystrataRuntimeReceiptDef, Source: "https://github.com/simplexai-labs/PolyStrata/archive/refs/tags/" + tagVer + ".tar.gz", ArchiveSHA256: strings.Repeat("b", 64)})
		propWriteFile(rt, filepath.Join(tagDir, ".inferyard-runtime.json"), tagRaw, 0o600)
		if gotTag := readPolystrataReceiptVersion(tagDir); gotTag != tagVer {
			rt.Fatalf("tag receipt = %q, want %q", gotTag, tagVer)
		}

		curDir := filepath.Join(dir, "cur")
		curRaw, _ := json.Marshal(strataRuntimeReceipt{Definition: provisioning.PolystrataRuntimeReceiptDef, Source: polystrataDefaultSourceURL, ArchiveSHA256: strings.Repeat("c", 64)})
		propWriteFile(rt, filepath.Join(curDir, ".inferyard-runtime.json"), curRaw, 0o600)
		if gotCur := readPolystrataReceiptVersion(curDir); gotCur != polystrataPinnedTag {
			rt.Fatalf("default source receipt = %q, want %q", gotCur, polystrataPinnedTag)
		}
	})
}

func TestPropG75CatalogURLMatchesFileBoundaries(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		owner := rapid.StringMatching(`[a-zA-Z0-9]{2,8}`).Draw(rt, "owner")
		repo := rapid.StringMatching(`[a-zA-Z0-9-]{3,10}`).Draw(rt, "repo")
		fileA := rapid.StringMatching(`[a-zA-Z0-9_-]{3,10}`).Draw(rt, "file_a") + ".gguf"
		fileB := fileA + rapid.SampledFrom([]string{".bak", ".part", "-v2.gguf"}).Draw(rt, "ext_sfx")
		rev := rapid.StringMatching(`[0-9a-f]{40}`).Draw(rt, "rev")

		pinnedFile := fmt.Sprintf("https://huggingface.co/%s/%s/resolve/%s/%s", owner, repo, rev, fileA)
		sameMain := fmt.Sprintf("https://hf-mirror.com/%s/%s/blob/main/%s", strings.ToUpper(owner), strings.ToUpper(repo), fileA)
		prefixCollide := fmt.Sprintf("https://huggingface.co/%s/%s/resolve/main/%s", owner, repo, fileB)
		dirURL := fmt.Sprintf("https://huggingface.co/%s/%s/tree/main", owner, repo)
		pinnedDir := fmt.Sprintf("https://huggingface.co/%s/%s/tree/%s", owner, repo, rev)
		rootDir := fmt.Sprintf("https://huggingface.co/%s/%s", owner, repo)

		if !CatalogURLMatches(pinnedFile, "", "gguf", sameMain) || CatalogURLMatches(pinnedFile, "", "gguf", prefixCollide) || CatalogURLMatches(pinnedFile, "", "gguf", dirURL) {
			rt.Fatalf("file URL matching failed for %q", pinnedFile)
		}
		if !CatalogURLMatches(pinnedDir, "", "directory", rootDir) || CatalogURLMatches(pinnedDir, "", "directory", pinnedFile) {
			rt.Fatalf("dir URL matching failed for %q", pinnedDir)
		}
	})
}

func TestPropG75CalibratedServiceMemoryBudget(t *testing.T) {
	ad6, hasAD6 := CatalogEntryByID("model-qwen4-35b-a3b-uncensored-mlx-ad-6bit")
	if !hasAD6 {
		t.Skip("AD-6bit catalog entry unavailable")
	}
	rapid.Check(t, func(rt *rapid.T) {
		freeGB := float64(rapid.IntRange(48, 60).Draw(rt, "free_gb"))
		m6 := ModelAsset{Name: ad6.ID, Format: "directory", QuantFormat: "mlx", Available: true, SizeBytes: ptr(ad6.Bytes), SourceURL: ad6.URL}
		svc := &Service{}
		svc.device.Snapshot = propMacSnapshot(64, freeGB)
		reg := registryData{
			engines: []registryEntry{{engine: EngineAsset{Name: "mlx-lm", Family: "mlx-lm"}, family: "mlx-lm"}},
			models:  []registryEntry{{path: "/models/" + m6.Name, model: m6}},
		}
		b := svc.checkServiceMemoryBudgetWithArgsLocked(m6.Name, "mlx-lm", 8192, nil, nil, reg)
		_, _, heur, _ := catalog.EstimateModelWeightsAndKVGB(ad6.Bytes, 8192, 1.0)
		if !b.Known || b.EstimatedGB != 46.0 || b.EstimatedGB > heur+1e-6 {
			rt.Fatalf("calibrated budget mismatch: got=%+v heur=%.2f", b, heur)
		}
	})
}

func TestPropG76IsResumableStrataDirGuards(t *testing.T) {
	baseDir := t.TempDir()
	trial := 0
	rapid.Check(t, func(rt *rapid.T) {
		trial++
		ver := fmt.Sprintf("v0.2.%d", rapid.IntRange(20, 99).Draw(rt, "ver"))
		sha := strings.Repeat(fmt.Sprintf("%x", rapid.IntRange(1, 15).Draw(rt, "hex")), 64)
		url := fmt.Sprintf("https://github.com/Niko1221/Strata/releases/download/%s/strata-control-0.1.74-macos-arm64.tar.gz", ver)
		feed := fmt.Sprintf("https://github.com/Niko1221/Strata/releases/download/%s", ver)
		req := StrataSetupRequest{DisplayVersion: ver, TerminalURL: url, TerminalSHA256: sha, FeedURL: feed}

		root := filepath.Join(baseDir, fmt.Sprintf("t%d", trial))
		target := filepath.Join(root, "strata-"+ver)
		propWriteFile(rt, filepath.Join(target, "terminal", "0.1.74", "serve", "server.py"), []byte("# serve"), 0o644)
		raw, _ := json.Marshal(strataRuntimeReceipt{Definition: "strata-runtime.v1", Source: url, ArchiveSHA256: sha, Feed: feed, ReleaseVersion: ver, TerminalVersion: "0.1.74"})
		propWriteFile(rt, filepath.Join(target, ".inferyard-runtime.json"), raw, 0o600)

		otherSHA := pickStr(sha == strings.Repeat("0", 64), strings.Repeat("1", 64), strings.Repeat("0", 64))
		if !isResumableStrataDir(target, UserSettings{}, req) ||
			isResumableStrataDir(target, UserSettings{EngineInstallations: []string{filepath.Join(target, "installation.json")}}, req) ||
			isResumableStrataDir(target, UserSettings{}, StrataSetupRequest{TerminalURL: url, TerminalSHA256: otherSHA, FeedURL: feed}) ||
			isResumableStrataDir(target, UserSettings{}, StrataSetupRequest{TerminalURL: url + ".x", TerminalSHA256: sha, FeedURL: feed}) ||
			isResumableStrataDir(target, UserSettings{}, StrataSetupRequest{TerminalURL: url, TerminalSHA256: sha, FeedURL: feed + "/x"}) {
			rt.Fatalf("isResumableStrataDir predicate failed for %q", target)
		}
		topLink := target + "-link"
		if err := os.Symlink(target, topLink); err == nil && isResumableStrataDir(topLink, UserSettings{}, req) {
			rt.Fatalf("top-level symlink %q must not be resumable", topLink)
		}
		propWriteFile(rt, filepath.Join(target, "installation.json"), []byte(`{}`), 0o600)
		if isResumableStrataDir(target, UserSettings{}, req) {
			rt.Fatal("installed dir with installation.json must not be resumable")
		}
		_ = os.Remove(filepath.Join(target, "installation.json"))
		srvPy := filepath.Join(target, "terminal", "0.1.74", "serve", "server.py")
		outsidePy := filepath.Join(root, "outside.py")
		propWriteFile(rt, outsidePy, []byte("# outside"), 0o644)
		_ = os.Remove(srvPy)
		if err := os.Symlink(outsidePy, srvPy); err == nil && isResumableStrataDir(target, UserSettings{}, req) {
			rt.Fatal("symlinked server.py must not be resumable")
		}
		termDir := filepath.Join(target, "terminal", "0.1.74")
		outsideTerm := filepath.Join(root, "outside-term")
		propWriteFile(rt, filepath.Join(outsideTerm, "serve", "server.py"), []byte("# outside"), 0o644)
		_ = os.RemoveAll(termDir)
		if err := os.Symlink(outsideTerm, termDir); err == nil && isResumableStrataDir(target, UserSettings{}, req) {
			rt.Fatal("symlinked terminal dir must not be resumable")
		}
	})
}

func TestPropG76StrataRetryReusesPartialDir(t *testing.T) {
	ws := initTestWorkspace(t)
	s := newTestService(t, ws)
	req := StrataSetupRequest{
		DisplayVersion: "v0.2.88",
		TerminalURL:    "https://github.com/Niko1221/Strata/releases/download/v0.2.88/strata-control-0.1.74-macos-arm64.tar.gz",
		TerminalSHA256: strings.Repeat("d", 64),
		FeedURL:        "https://github.com/Niko1221/Strata/releases/download/v0.2.88",
	}
	var calls []provisioning.StrataPrepareOptions
	t.Cleanup(swapHook(&prepareStrata, func(_ context.Context, opts provisioning.StrataPrepareOptions) (map[string]any, error) {
		calls = append(calls, opts)
		propWriteFile(t, filepath.Join(opts.OutDir, "terminal", "0.1.74", "serve", "server.py"), []byte("# serve"), 0o644)
		receipt := fmt.Sprintf(`{"definition":"strata-runtime.v1","source":%q,"archive_sha256":%q,"feed":%q,"release_version":"v0.2.88","terminal_version":"0.1.74"}`, req.TerminalURL, req.TerminalSHA256, req.FeedURL)
		propWriteFile(t, filepath.Join(opts.OutDir, ".inferyard-runtime.json"), []byte(receipt), 0o600)
		return nil, provisioning.NewPrepError("strata_engine_install_failed", 2, nil)
	}))
	waitFailed := func(id string) DownloadTask {
		var got DownloadTask
		pollUntilCond(t, 5*time.Second, func() bool {
			for _, d := range s.Downloads() {
				if d.TaskId == id && d.State == "failed" {
					got = d
					return true
				}
			}
			return false
		})
		return got
	}
	t1, apiErr := s.CreateStrataSetup(req, nil)
	if apiErr != nil {
		t.Fatalf("CreateStrataSetup: %+v", apiErr)
	}
	f1 := waitFailed(t1.TaskId)
	t2, apiErr := s.RetryDownload(t1.TaskId)
	if apiErr != nil {
		t.Fatalf("RetryDownload: %+v", apiErr)
	}
	f2 := waitFailed(t2.TaskId)
	if f2.OutName != f1.OutName || f2.OutDir != f1.OutDir || len(calls) != 2 || !calls[1].Resume {
		t.Fatalf("retry did not reuse partial strata dir: f1=%+v f2=%+v calls=%+v", f1, f2, calls)
	}
}
