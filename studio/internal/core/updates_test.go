package core

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/embedded"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/provisioning"
)

func buildTestTarGz(t *testing.T, entries []struct {
	name, link string
	body       []byte
	typeflag   byte
}) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "release.tar.gz")
	f, err := os.Create(p)
	must(t, err)
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		tf := e.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		must(t, tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o755, Size: int64(len(e.body)), Typeflag: tf, Linkname: e.link}))
		if len(e.body) > 0 {
			_, err = tw.Write(e.body)
			must(t, err)
		}
	}
	must(t, tw.Close())
	must(t, gz.Close())
	must(t, f.Close())
	return p
}

func TestAppSelfUpdateCheckRangeDownloadTarGuardsAndApply(t *testing.T) {
	payload := []byte(strings.Repeat("inferyard-binary-payload-", 128))
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])
	assetName := "inferyard-studio-v9.9.9-linux-amd64.tar.gz"

	var rangeCalls atomic.Int32
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/primary":
			http.Error(w, "upstream down", http.StatusServiceUnavailable)
		case "/api/fallback":
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"tag_name":"v9.9.9","html_url":"https://example.com/rel","assets":[
				{"name":%q,"browser_download_url":%q,"size":%d},
				{"name":"SHA256SUMS","browser_download_url":%q,"size":100}
			]}`, assetName, srv.URL+"/dl/"+assetName, len(payload), srv.URL+"/dl/SHA256SUMS")
		case "/dl/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%s  %s\n", hexSum, assetName)
		case "/dl/" + assetName:
			if rng := r.Header.Get("Range"); strings.HasPrefix(rng, "bytes=") {
				rangeCalls.Add(1)
				var start int
				_, _ = fmt.Sscanf(rng, "bytes=%d-", &start)
				if start >= len(payload) {
					w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
					return
				}
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(payload)-1, len(payload)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[start:])
				return
			}
			_, _ = w.Write(payload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	var appliedPlan platformApplyPlan
	s := newTestService(t, initTestWorkspace(t), func(o *Options) {
		o.Update = UpdateOptions{
			APIURL: srv.URL + "/api/primary", FallbackAPIURL: srv.URL + "/api/fallback",
			CurrentVersion: "0.0.1", GOOS: "linux", GOARCH: "amd64",
			StagingRoot: t.TempDir(), AllowInsecureHTTP: true, DisableAutoDownload: true,
			HTTPClient: srv.Client(),
			InspectTarget: func() updateInstallTarget {
				return updateInstallTarget{ExePath: "/usr/local/bin/inferyard-studio", InstallDir: "/usr/local/bin", CanSelfUpdate: true}
			},
			ApplyFunc: func(_ context.Context, p platformApplyPlan) error { appliedPlan = p; return nil },
		}
	})

	// Check falls back from failing primary API to fallback API.
	st, err := s.CheckForUpdate(t.Context())
	if err != nil || st.State != UpdateAvailable || st.Release == nil || st.Release.Version != "9.9.9" {
		t.Fatalf("CheckForUpdate: %+v err=%v", st, err)
	}

	// Pre-seed staged dir with partial file to verify stdlib HTTP Range resume (206) + SHA256SUMS verification.
	stagingDir := filepath.Join(s.updater.opts.StagingRoot, "update-v9.9.9-1")
	mustWriteFile(t, filepath.Join(stagingDir, assetName+".part"), payload[:64], 0o600)
	s.updater.mu.Lock()
	s.updater.stagedDir = stagingDir
	s.updater.mu.Unlock()
	dlSt, err := s.updater.downloadUpdateWithSeq(t.Context(), true, 0)
	if err != nil || dlSt.State != UpdateReadyToApply || rangeCalls.Load() == 0 {
		t.Fatalf("downloadUpdateWithSeq: %+v err=%v rangeCalls=%d", dlSt, err, rangeCalls.Load())
	}

	// ApplyUpdate triggers ApplyFunc with verified staged artifact.
	apSt, err := s.ApplyUpdate(t.Context(), false)
	if err != nil || apSt.State != UpdateApplying || appliedPlan.TargetVersion != "9.9.9" {
		t.Fatalf("ApplyUpdate: %+v err=%v plan=%+v", apSt, err, appliedPlan)
	}

	// extractUpdateTarGz rejects path traversal and symlink escapes, accepts clean binary.
	slipTar := buildTestTarGz(t, []struct {
		name, link string
		body       []byte
		typeflag   byte
	}{{name: "../escape", body: []byte("bad")}})
	if _, err := extractUpdateTarGz(slipTar, t.TempDir()); err == nil {
		t.Fatal("expected tar-slip rejected")
	}
	symTar := buildTestTarGz(t, []struct {
		name, link string
		body       []byte
		typeflag   byte
	}{{name: "badlink", link: "/etc/passwd", typeflag: tar.TypeSymlink}})
	if _, err := extractUpdateTarGz(symTar, t.TempDir()); err == nil {
		t.Fatal("expected symlink escape rejected")
	}
	goodTar := buildTestTarGz(t, []struct {
		name, link string
		body       []byte
		typeflag   byte
	}{{name: "inferyard-studio", body: []byte("#!/bin/sh\n")}})
	if root, err := extractUpdateTarGz(goodTar, t.TempDir()); err != nil {
		t.Fatalf("expected clean tar extraction, got err=%v", err)
	} else if _, statErr := os.Stat(filepath.Join(root, "inferyard-studio")); statErr != nil {
		t.Fatalf("expected extracted binary present in %q: %v", root, statErr)
	}
}

func TestAppSelfUpdateFallback404PreservesPrimaryError(t *testing.T) {
	primary500 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream 500 boom", http.StatusInternalServerError)
	}))
	defer primary500.Close()

	fallback404 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer fallback404.Close()

	staging := t.TempDir()
	stagedFile := filepath.Join(staging, "staged.dmg")
	mustWriteFile(t, stagedFile, []byte("staged-binary"), 0o600)

	um := newUpdateManager(&Service{Bus: NewEventBus()}, UpdateOptions{
		APIURL:            primary500.URL + "/latest.json",
		FallbackAPIURL:    fallback404.URL + "/latest",
		CurrentVersion:    "1.0.0",
		StagingRoot:       staging,
		AllowInsecureHTTP: true,
		CheckTimeout:      2 * time.Second,
	})
	um.stagedDir = staging
	um.stagedArtifact = stagedFile
	um.stagedSHA256 = "abc"
	um.state.State = UpdateAvailable

	st, err := um.checkForUpdate(context.Background(), true)
	if err == nil || st.State != UpdateError {
		t.Fatalf("expected UpdateError when primary=500 and fallback=404, got state=%q err=%v", st.State, err)
	}
	if _, statErr := os.Stat(stagedFile); statErr != nil {
		t.Fatalf("staged artifact should be preserved on failed update check: %v", statErr)
	}

	// Primary=404 and Fallback=404 remains a valid up-to-date result.
	umOK := newUpdateManager(&Service{Bus: NewEventBus()}, UpdateOptions{
		APIURL:            fallback404.URL + "/primary",
		FallbackAPIURL:    fallback404.URL + "/fallback",
		CurrentVersion:    "1.0.0",
		StagingRoot:       t.TempDir(),
		AllowInsecureHTTP: true,
		CheckTimeout:      2 * time.Second,
	})
	stOK, errOK := umOK.checkForUpdate(context.Background(), true)
	if errOK != nil || stOK.State != UpdateUpToDate {
		t.Fatalf("expected UpdateUpToDate when both primary and fallback return 404, got state=%q err=%v", stOK.State, errOK)
	}
}

func TestEngineUpdatesVersionCompareAssetMatchingAndVenvUpgrade(t *testing.T) {
	if c, ok := CompareEngineVersions("b8500", "b9100"); !ok || c >= 0 {
		t.Fatalf("expected b8500 < b9100, got c=%d ok=%v", c, ok)
	}
	if c, ok := CompareEngineVersions("0.24.0", "0.24.0"); !ok || c != 0 {
		t.Fatalf("expected equal semver, got c=%d ok=%v", c, ok)
	}

	// llama.cpp release asset matching (CPU vs CUDA).
	llamaAssets := []remoteReleaseAsset{
		{Name: "llama-b9100-bin-ubuntu-x64.tar.gz", URL: "https://example.com/cpu.tar.gz"},
		{Name: "llama-b9100-bin-win-cuda-12.4-x64.zip", URL: "https://example.com/cuda.zip"},
	}
	if got, ok := matchLlamaReleaseAsset(llamaAssets, "linux/amd64", false); !ok || !strings.Contains(got.Name, "ubuntu-x64") {
		t.Fatalf("unexpected linux cpu llama asset: %+v ok=%v", got, ok)
	}
	if got, ok := matchLlamaReleaseAsset(llamaAssets, "windows/amd64", true); !ok || !strings.Contains(got.Name, "cuda") {
		t.Fatalf("unexpected win cuda llama asset: %+v ok=%v", got, ok)
	}

	// macOS wheel matching prefers matching Python minor version (pyMinor passed as "12" for 3.12).
	wheels := []remoteReleaseAsset{
		{Name: "vllm_metal-0.2.0-cp311-cp311-macosx_14_0_arm64.whl", URL: "https://example.com/cp311.whl"},
		{Name: "vllm_metal-0.2.0-cp312-cp312-macosx_14_0_arm64.whl", URL: "https://example.com/cp312.whl"},
	}
	if got, ok := matchMacOSWheel(wheels, "vllm_metal-", ".whl", "12", false); !ok || !strings.Contains(got.Name, "cp312") {
		t.Fatalf("unexpected macOS wheel match: %+v ok=%v", got, ok)
	}

	// evaluateEngineUpdates flags outdated llama-cpp and up-to-date llama-cpp-new.
	eval := evaluateEngineUpdates(engineUpdateEvalInput{
		platform: "darwin/arm64",
		engines: []registryEntry{
			{engine: EngineAsset{Name: "llama-cpp", Family: "llama-cpp"}, family: "llama-cpp", path: "/engines/llama/llama-server"},
			{engine: EngineAsset{Name: "llama-cpp-new", Family: "llama-cpp"}, family: "llama-cpp", path: "/engines/llama-new/llama-server"},
		},
		versionByName: map[string]string{"llama-cpp": "b8500", "llama-cpp-new": "b99999"},
		remote: map[string]remoteEngineRelease{
			"llama-cpp": {Key: "llama-cpp", Family: "llama-cpp", Version: "b9200", Assets: []remoteReleaseAsset{{Name: "llama-b9200-bin-macos-arm64.tar.gz", URL: "https://example.com/mac.tar.gz"}}},
		},
	})
	if !eval["llama-cpp"].HasUpdate || !eval["llama-cpp"].LatestInstalled || eval["llama-cpp-new"].HasUpdate {
		t.Fatalf("unexpected evaluateEngineUpdates result: %+v", eval)
	}
}

func mutateEmbeddedVerifiedJSON(t *testing.T, mutate func(doc map[string]any)) []byte {
	t.Helper()
	var doc map[string]any
	must(t, json.Unmarshal(embedded.VerifiedEnginesJSON(), &doc))
	mutate(doc)
	raw, err := json.Marshal(doc)
	must(t, err)
	return raw
}

func setReleaseField(t *testing.T, doc map[string]any, famID, track string, fn func(rel map[string]any)) {
	t.Helper()
	enginesMap := doc["engines"].(map[string]any)
	fam := enginesMap[famID].(map[string]any)
	rels := fam["releases"].([]any)
	for _, r := range rels {
		rel := r.(map[string]any)
		if rel["track"] == track {
			fn(rel)
			return
		}
	}
	t.Fatalf("track %q not found in family %q", track, famID)
}

func setupTestLlamaEngine(t *testing.T, ws, dirName, sourceURL string) string {
	t.Helper()
	exe := filepath.Join(ws, "engines", dirName, "llama-server")
	mustWriteFile(t, exe, []byte("#!/bin/sh\n"), 0o755)
	if sourceURL != "" {
		mustWriteFile(t, filepath.Join(filepath.Dir(exe), "engine-prepare.json"),
			[]byte(fmt.Sprintf(`{"source_url":%q}`, sourceURL)), 0o600)
	}
	return exe
}

func setupTestMLXVenvEngine(t *testing.T, ws, dirName, ver string) string {
	t.Helper()
	root := filepath.Join(ws, "engines", dirName)
	venv := filepath.Join(root, "venv")
	py := filepath.Join(venv, "bin", "python")
	mustWriteFile(t, py, []byte("#!/bin/sh\n"), 0o755)
	mustWriteFile(t, filepath.Join(venv, "lib", "python3.12", "site-packages", "mlx_lm-"+ver+".dist-info", "METADATA"),
		[]byte("Name: mlx-lm\nVersion: "+ver+"\n"), 0o600)
	inst := filepath.Join(root, "installation.json")
	instRaw, err := json.Marshal(map[string]any{
		"schema_version": 3, "definition": "local-engine-installation.v1",
		"family": "mlx-lm", "version": ver, "executable": py,
		"working_directory": root, "runtime_roots": []string{venv}, "environment": map[string]string{},
	})
	must(t, err)
	mustWriteFile(t, inst, instRaw, 0o600)
	recRaw, err := json.Marshal(map[string]any{
		"definition": "inferyard-managed-engine.v1", "family": "mlx-lm",
		"version": ver, "install_mode": "managed_venv", "installed_at": "2026-12-03T04:00:00Z",
	})
	must(t, err)
	mustWriteFile(t, filepath.Join(root, ".inferyard-managed-engine.json"), recRaw, 0o600)
	return inst
}

func findEngineUpdateByFamily(t *testing.T, updates map[string]EngineUpdateInfo, fam string) (string, EngineUpdateInfo) {
	t.Helper()
	for k, u := range updates {
		if u.Family == fam {
			return k, u
		}
	}
	t.Fatalf("engine update for family %q not found in %+v", fam, updates)
	return "", EngineUpdateInfo{}
}

func TestVerifiedFeedDefaultGateHotUpdateChecksumAndCUDARuntimes(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })

	const (
		newLlamaVer = "b13500"
		newCUDAHash = "1111111111111111111111111111111111111111111111111111111111111111"
		newMacHash  = "2222222222222222222222222222222222222222222222222222222222222222"
		newMLXVer   = "0.33.0"
		newMLXHash  = "3333333333333333333333333333333333333333333333333333333333333333"
	)
	newCUDAURL := "https://github.com/ggml-org/llama.cpp/releases/download/b13500/llama-b13500-bin-ubuntu-cuda-12.8-x64.tar.gz"
	newMacURL := "https://github.com/ggml-org/llama.cpp/releases/download/b13500/llama-b13500-bin-macos-arm64.tar.gz"

	upgradedRaw := mutateEmbeddedVerifiedJSON(t, func(doc map[string]any) {
		doc["generated_at"] = "2026-12-23T01:00:00Z"
		setReleaseField(t, doc, "llama-cpp", "llama-cpp-upstream", func(rel map[string]any) {
			rel["id"] = "llama-cpp-upstream-" + newLlamaVer
			rel["version"] = newLlamaVer
			rel["revision"] = newLlamaVer + "-deadbeef0"
			rel["release_url"] = "https://github.com/ggml-org/llama.cpp/releases/tag/" + newLlamaVer
			for _, bRaw := range rel["builds"].([]any) {
				b := bRaw.(map[string]any)
				arts := b["artifacts"].([]any)
				if len(arts) == 0 {
					continue
				}
				a := arts[0].(map[string]any)
				a["release_id"] = "llama-cpp-upstream-" + newLlamaVer
				a["version"] = newLlamaVer
				switch b["id"] {
				case "engine-upstream-b12973-linux-cuda-x64":
					b["id"] = "engine-upstream-b13500-linux-cuda-x64"
					a["id"] = "engine-upstream-b13500-linux-cuda-x64"
					a["filename"] = "llama-b13500-bin-ubuntu-cuda-12.8-x64.tar.gz"
					a["url"] = newCUDAURL
					a["sha256"] = newCUDAHash
				case "engine-upstream-b12973-macos-arm64":
					b["id"] = "engine-upstream-b13500-macos-arm64"
					a["id"] = "engine-upstream-b13500-macos-arm64"
					a["filename"] = "llama-b13500-bin-macos-arm64.tar.gz"
					a["url"] = newMacURL
					a["sha256"] = newMacHash
				}
			}
		})
		setReleaseField(t, doc, "mlx-lm", "mlx-lm", func(rel map[string]any) {
			rel["id"] = "mlx-lm-" + newMLXVer
			rel["version"] = newMLXVer
			rel["revision"] = newMLXVer
			rel["release_url"] = "https://pypi.org/project/mlx-lm/" + newMLXVer + "/"
			b := rel["builds"].([]any)[0].(map[string]any)
			a := b["artifacts"].([]any)[0].(map[string]any)
			a["release_id"] = "mlx-lm-" + newMLXVer
			a["version"] = newMLXVer
			a["filename"] = "mlx_lm-0.33.0-py3-none-any.whl"
			a["url"] = "https://files.pythonhosted.org/packages/aa/bb/mlx_lm-0.33.0-py3-none-any.whl"
			a["sha256"] = newMLXHash
		})
	})

	var upstreamHits atomic.Int32
	trapSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		http.Error(w, "upstream must not be called", http.StatusForbidden)
	}))
	defer trapSrv.Close()

	var feedHits, notModHits atomic.Int32
	feedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		feedHits.Add(1)
		if r.Header.Get("If-None-Match") == `"etag-b13500"` {
			notModHits.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"etag-b13500"`)
		_, _ = w.Write(upgradedRaw)
	}))
	defer feedSrv.Close()

	ws := initTestWorkspace(t)
	setupTestLlamaEngine(t, ws, "llama-cpp-b12973-cuda", "https://github.com/ggml-org/llama.cpp/releases/download/b12973/llama-b12973-bin-ubuntu-cuda-12.8-x64.tar.gz")
	setupTestMLXVenvEngine(t, ws, "mlx-lm-0.32.2", "0.32.2")

	s := newTestService(t, ws, func(o *Options) {
		o.EngineUpdate = EngineUpdateOptions{
			Platform:               "linux/amd64",
			GitHubAPIBase:          trapSrv.URL,
			PyPIAPIBase:            trapSrv.URL,
			VerifiedFeedURL:        feedSrv.URL + "/engines/verified.json",
			CurrentAppVersion:      "0.0.69",
			CachePath:              filepath.Join(t.TempDir(), "verified-feed-cache.json"),
			DisableBackgroundCheck: true,
			HTTPClient:             feedSrv.Client(),
		}
	})

	st, apiErr := s.CheckEngineUpdates(t.Context())
	if apiErr != nil || st.State != EngineUpdateCheckReady {
		t.Fatalf("CheckEngineUpdates failed: st=%+v err=%+v", st, apiErr)
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("default verified-feed mode hit unverified upstream %d times", upstreamHits.Load())
	}
	if feedHits.Load() != 1 {
		t.Fatalf("expected 1 verified feed fetch, got %d", feedHits.Load())
	}

	// Verify active catalog was hot-updated.
	_, liveLlama, ok := enginecatalog.Active().Track("llama-cpp-upstream")
	if !ok || liveLlama.Version != newLlamaVer {
		t.Fatalf("expected active llama-cpp-upstream %s, got ok=%v ver=%q", newLlamaVer, ok, liveLlama.Version)
	}
	_, liveMLX, ok := enginecatalog.Active().Track("mlx-lm")
	if !ok || liveMLX.Version != newMLXVer {
		t.Fatalf("expected active mlx-lm %s, got ok=%v ver=%q", newMLXVer, ok, liveMLX.Version)
	}

	// Verify CheckEngineUpdates detected updates for llama-cpp (CUDA) and mlx-lm.
	llamaName, llamaUpd := findEngineUpdateByFamily(t, st.Updates, "llama-cpp")
	if !llamaUpd.HasUpdate || llamaUpd.LatestVersion != newLlamaVer || llamaUpd.Source != verifiedFeedSource ||
		llamaUpd.DownloadURL != newCUDAURL || llamaUpd.ArchiveSHA256 != newCUDAHash || llamaUpd.Action != EngineUpdateActionDownload {
		t.Fatalf("unexpected llama-cpp CUDA update info: %+v", llamaUpd)
	}
	_, mlxUpd := findEngineUpdateByFamily(t, st.Updates, "mlx-lm")
	if !mlxUpd.HasUpdate || mlxUpd.LatestVersion != newMLXVer || mlxUpd.Source != verifiedFeedSource {
		t.Fatalf("unexpected mlx-lm update info: %+v", mlxUpd)
	}

	// Verify downloads.go resolves exact ExpectedSHA256 and 2 Linux CUDA RuntimeSources via hot-updated catalog & UpdateEngine.
	gotSHA, gotProfile, gotRuntimes := resolveEnginePrepareOptions(newCUDAURL, llamaUpd.ArchiveSHA256)
	if gotSHA != newCUDAHash || gotProfile != "" || len(gotRuntimes) != 2 {
		t.Fatalf("resolveEnginePrepareOptions mismatch: sha=%q profile=%q runtimes=%+v", gotSHA, gotProfile, gotRuntimes)
	}
	for _, rt := range gotRuntimes {
		if !isHex64(rt.ExpectedSHA256) || rt.URL == "" {
			t.Fatalf("expected non-empty CUDA runtime URL and SHA256, got %+v", rt)
		}
	}

	prepCh := make(chan provisioning.EnginePrepareOptions, 1)
	origPrepare := prepareEngine
	prepareEngine = func(_ context.Context, opts provisioning.EnginePrepareOptions) (map[string]any, error) {
		prepCh <- opts
		fakeBin := filepath.Join(opts.OutDir, "llama-server")
		mustWriteFile(t, fakeBin, []byte("#!/bin/sh\n"), 0o755)
		return map[string]any{"engine": fakeBin, "bytes": int64(1234), "sha256": newCUDAHash}, nil
	}
	t.Cleanup(func() { prepareEngine = origPrepare })

	dlTask, dlErr := s.UpdateEngine(llamaName)
	if dlErr != nil {
		t.Fatalf("UpdateEngine(%s) failed: %+v", llamaName, dlErr)
	}
	select {
	case gotOpts := <-prepCh:
		if gotOpts.Source != newCUDAURL || gotOpts.ExpectedSHA256 != newCUDAHash || len(gotOpts.RuntimeSources) != 2 {
			t.Fatalf("UpdateEngine prepareEngine opts mismatch: %+v", gotOpts)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for prepareEngine")
	}
	pollUntilCond(t, 5*time.Second, func() bool {
		for _, d := range s.Downloads() {
			if d.TaskId == dlTask.TaskId && d.State == "done" {
				return true
			}
		}
		return false
	})

	// Second manual check uses ETag / If-None-Match -> 304 Not Modified without losing active catalog.
	st2, apiErr2 := s.CheckEngineUpdates(t.Context())
	if apiErr2 != nil || st2.State != EngineUpdateCheckReady || notModHits.Load() != 1 {
		t.Fatalf("expected 304 ETag revalidation, got st=%+v err=%+v notMod=%d", st2, apiErr2, notModHits.Load())
	}
	if upstreamHits.Load() != 0 {
		t.Fatalf("default mode must never call GitHub/PyPI, got %d hits", upstreamHits.Load())
	}
}

func TestVerifiedFeedMinInferYardVersionFilterAndAllEngineMapping(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })

	// 1) Verify all 7 families & platform variants map with Source="verified_feed".
	emb := enginecatalog.Embedded()
	now := time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC)
	macRem := verifiedCatalogToRemoteReleases(emb, "darwin/arm64", "0.0.73", now)
	for _, key := range []string{"llama-cpp:ggml-org", "llama-cpp:PrismML", "mlx-lm", "vllm:darwin/arm64:cp312", "vllm:pypi", "omlx:darwin/arm64:cp312", "polystrata", "strata", "ninfer"} {
		rel, ok := macRem[key]
		if !ok || rel.Source != verifiedFeedSource || rel.Version == "" {
			t.Fatalf("missing or invalid verified mapping for %q: ok=%v rel=%+v", key, ok, rel)
		}
	}
	_, unixPrism := emb.MustTrack("llama-cpp-prism")
	if macRem["llama-cpp:PrismML"].Version != unixPrism.Version {
		t.Fatalf("expected unix prism track %q on darwin/arm64, got %+v", unixPrism.Version, macRem["llama-cpp:PrismML"])
	}
	if len(macRem["vllm:darwin/arm64:cp312"].WheelURLs) != 2 || len(macRem["vllm:pypi"].Packages) == 0 {
		t.Fatalf("expected vllm dual wheels + linux packages, got mac=%+v linux=%+v", macRem["vllm:darwin/arm64:cp312"], macRem["vllm:pypi"])
	}
	if len(macRem["omlx:darwin/arm64:cp312"].WheelURLs) != 1 || macRem["polystrata"].DownloadURL == "" || len(macRem["strata"].Assets) < 3 || len(macRem["ninfer"].Assets) < 4 {
		t.Fatalf("unexpected omlx/polystrata/strata/ninfer verified mappings")
	}
	winRem := verifiedCatalogToRemoteReleases(emb, "windows/amd64", "0.0.73", now)
	_, winPrism := emb.MustTrack("llama-cpp-prism-win")
	if winRem["llama-cpp:PrismML"].Version != winPrism.Version {
		t.Fatalf("expected windows prism track %q on windows/amd64, got %+v", winPrism.Version, winRem["llama-cpp:PrismML"])
	}
	if oldRem := verifiedCatalogToRemoteReleases(emb, "windows/amd64", "0.0.72", now); hasKey(oldRem, "ninfer") {
		t.Fatalf("expected ninfer (.7z.001) gated above 0.0.72, got %+v", oldRem["ninfer"])
	}

	// 2) Release with min_inferyard_version > CurrentAppVersion must be filtered out and never prompted.
	incompatRaw := mutateEmbeddedVerifiedJSON(t, func(doc map[string]any) {
		setReleaseField(t, doc, "llama-cpp", "llama-cpp-upstream", func(rel map[string]any) {
			rel["id"] = "llama-cpp-upstream-b14000"
			rel["version"] = "b14000"
			rel["min_inferyard_version"] = "9.9.9"
		})
		setReleaseField(t, doc, "mlx-lm", "mlx-lm", func(rel map[string]any) {
			rel["id"] = "mlx-lm-0.99.0"
			rel["version"] = "0.99.0"
			rel["min_inferyard_version"] = "9.9.9"
		})
	})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(incompatRaw)
	}))
	defer srv.Close()

	ws := initTestWorkspace(t)
	_, embUp := emb.MustTrack("llama-cpp-upstream")
	setupTestLlamaEngine(t, ws, "llama-cpp-"+embUp.Version, fmt.Sprintf("https://github.com/ggml-org/llama.cpp/releases/download/%s/llama-%s-bin-macos-arm64.tar.gz", embUp.Version, embUp.Version))
	_, embMLX := emb.MustTrack("mlx-lm")
	setupTestMLXVenvEngine(t, ws, "mlx-lm-"+embMLX.Version, embMLX.Version)
	// Add mlx-vlm and tiktoken metadata so mlx-lm has no missing-component repair flag.
	site := filepath.Join(ws, "engines", "mlx-lm-"+embMLX.Version, "venv", "lib", "python3.12", "site-packages")
	mustWriteFile(t, filepath.Join(site, "mlx_vlm-"+provisioning.MLXVLMVersion+".dist-info", "METADATA"), []byte("Name: mlx-vlm\nVersion: "+provisioning.MLXVLMVersion+"\n"), 0o600)
	mustWriteFile(t, filepath.Join(site, "tiktoken-0.9.0.dist-info", "METADATA"), []byte("Name: tiktoken\nVersion: 0.9.0\n"), 0o600)

	s := newTestService(t, ws, func(o *Options) {
		o.EngineUpdate = EngineUpdateOptions{
			Platform:               "darwin/arm64",
			VerifiedFeedURL:        srv.URL + "/engines/verified.json",
			CurrentAppVersion:      "0.0.69",
			CachePath:              filepath.Join(t.TempDir(), "incompat-cache.json"),
			DisableBackgroundCheck: true,
			HTTPClient:             srv.Client(),
		}
	})

	st, apiErr := s.CheckEngineUpdates(t.Context())
	if apiErr != nil || st.State != EngineUpdateCheckReady {
		t.Fatalf("CheckEngineUpdates failed: st=%+v err=%+v", st, apiErr)
	}
	if _, u := findEngineUpdateByFamily(t, st.Updates, "llama-cpp"); u.HasUpdate || u.LatestVersion == "b14000" {
		t.Fatalf("expected incompatible llama-cpp b14000 filtered out, got %+v", u)
	}
	if _, u := findEngineUpdateByFamily(t, st.Updates, "mlx-lm"); u.HasUpdate || u.LatestVersion == "0.99.0" {
		t.Fatalf("expected incompatible mlx-lm 0.99.0 filtered out, got %+v", u)
	}
}

func TestVerifiedFeedInvalidPayloadRejectedAndDisabledMode(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })

	validRaw := mutateEmbeddedVerifiedJSON(t, func(doc map[string]any) {
		setReleaseField(t, doc, "llama-cpp", "llama-cpp-upstream", func(rel map[string]any) {
			rel["id"] = "llama-cpp-upstream-b13400"
			rel["version"] = "b13400"
		})
	})

	var mode atomic.Int32 // 0=valid, 1=bad-schema, 2=malformed-json
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 0:
			_, _ = w.Write(validRaw)
		case 1:
			_, _ = w.Write([]byte(`{"schema_version":999,"generated_at":"2026-12-22T03:00:00Z","mirror_base":"https://updates.evolocal.ai","shared_runtimes":{},"engines":{}}`))
		default:
			_, _ = w.Write([]byte(`{not-valid-json`))
		}
	}))
	defer srv.Close()

	curTime := time.Date(2026, 12, 22, 4, 0, 0, 0, time.UTC)
	s := newTestService(t, initTestWorkspace(t), func(o *Options) {
		o.EngineUpdate = EngineUpdateOptions{
			Platform:               "darwin/arm64",
			VerifiedFeedURL:        srv.URL + "/engines/verified.json",
			CachePath:              filepath.Join(t.TempDir(), "corrupt-cache.json"),
			CacheTTL:               time.Hour,
			Now:                    func() time.Time { return curTime },
			DisableBackgroundCheck: true,
			HTTPClient:             srv.Client(),
		}
	})
	if st, err := s.CheckEngineUpdates(t.Context()); err != nil || st.State != EngineUpdateCheckReady {
		t.Fatalf("initial valid feed check failed: st=%+v err=%+v", st, err)
	}
	if _, rel, ok := enginecatalog.Active().Track("llama-cpp-upstream"); !ok || rel.Version != "b13400" {
		t.Fatalf("expected active b13400 before corruption test, got %q", rel.Version)
	}

	// Bad schema must fail manual check and preserve b13400 in enginecatalog.Active().
	mode.Store(1)
	if st, err := s.CheckEngineUpdates(t.Context()); err == nil || st.State != EngineUpdateCheckError {
		t.Fatalf("expected invalid schema rejected on manual check, got st=%+v err=%+v", st, err)
	}
	if _, rel, ok := enginecatalog.Active().Track("llama-cpp-upstream"); !ok || rel.Version != "b13400" {
		t.Fatalf("invalid schema polluted active catalog: %q", rel.Version)
	}

	// Advance clock past CacheTTL: malformed JSON on background check silently degrades and preserves b13400.
	mode.Store(2)
	curTime = curTime.Add(2 * time.Hour)
	if st, err := s.checkEngineUpdatesInternal(t.Context(), false); err != nil || st.State != EngineUpdateCheckIdle {
		t.Fatalf("expected silent background degrade on corrupt JSON, got st=%+v err=%+v", st, err)
	}
	if _, rel, ok := enginecatalog.Active().Track("llama-cpp-upstream"); !ok || rel.Version != "b13400" {
		t.Fatalf("corrupt JSON polluted active catalog: %q", rel.Version)
	}

	// VerifiedFeedURL="off" makes zero network requests and uses compile-time embedded catalog.
	hitsBefore := hits.Load()
	sOff := newTestService(t, initTestWorkspace(t), func(o *Options) {
		o.EngineUpdate = EngineUpdateOptions{
			Platform:               "darwin/arm64",
			VerifiedFeedURL:        "off",
			DisableBackgroundCheck: true,
			HTTPClient:             srv.Client(),
		}
	})
	if st, err := sOff.CheckEngineUpdates(t.Context()); err != nil || st.State != EngineUpdateCheckReady {
		t.Fatalf("VerifiedFeedURL=off check failed: st=%+v err=%+v", st, err)
	}
	if hits.Load() != hitsBefore {
		t.Fatalf("VerifiedFeedURL=off must not make network calls")
	}
	_, embUpstream := enginecatalog.Embedded().MustTrack("llama-cpp-upstream")
	if _, rel, ok := enginecatalog.Active().Track("llama-cpp-upstream"); !ok || rel.Version != embUpstream.Version {
		t.Fatalf("expected embedded %q when feed disabled, got %q", embUpstream.Version, rel.Version)
	}
}

func TestAllowUnverifiedUpstreamOptInLegacyProbe(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })

	var ghHits, pypiHits atomic.Int32
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/repos/ggml-org/llama.cpp/releases/latest":
			ghHits.Add(1)
			_, _ = w.Write([]byte(`{"tag_name":"b13999","html_url":"https://github.com/ggml-org/llama.cpp/releases/tag/b13999","assets":[{"name":"llama-b13999-bin-macos-arm64.tar.gz","browser_download_url":"https://github.com/ggml-org/llama.cpp/releases/download/b13999/llama-b13999-bin-macos-arm64.tar.gz","size":1000}]}`))
		case "/pypi/mlx-lm/json":
			pypiHits.Add(1)
			_, _ = w.Write([]byte(`{"info":{"version":"0.35.0"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upSrv.Close()

	ws := initTestWorkspace(t)
	setupTestLlamaEngine(t, ws, "llama-cpp-b12973", "https://github.com/ggml-org/llama.cpp/releases/download/b12973/llama-b12973-bin-macos-arm64.tar.gz")
	setupTestMLXVenvEngine(t, ws, "mlx-lm-0.32.2", "0.32.2")

	s := newTestService(t, ws, func(o *Options) {
		o.EngineUpdate = EngineUpdateOptions{
			Platform:                "darwin/arm64",
			GitHubAPIBase:           upSrv.URL,
			PyPIAPIBase:             upSrv.URL,
			AllowUnverifiedUpstream: true,
			CachePath:               filepath.Join(t.TempDir(), "legacy-cache.json"),
			DisableBackgroundCheck:  true,
			HTTPClient:              upSrv.Client(),
		}
	})

	st, apiErr := s.CheckEngineUpdates(t.Context())
	if apiErr != nil || st.State != EngineUpdateCheckReady {
		t.Fatalf("legacy unverified CheckEngineUpdates failed: st=%+v err=%+v", st, apiErr)
	}
	if ghHits.Load() == 0 || pypiHits.Load() == 0 {
		t.Fatalf("expected legacy GitHub and PyPI probes, got gh=%d pypi=%d", ghHits.Load(), pypiHits.Load())
	}
	if _, u := findEngineUpdateByFamily(t, st.Updates, "llama-cpp"); !u.HasUpdate || u.LatestVersion != "b13999" || u.Source != "remote" {
		t.Fatalf("unexpected legacy llama-cpp update: %+v", u)
	}
	if _, u := findEngineUpdateByFamily(t, st.Updates, "mlx-lm"); !u.HasUpdate || u.LatestVersion != "0.35.0" || u.Source != "remote" {
		t.Fatalf("unexpected legacy mlx-lm update: %+v", u)
	}
}

func TestAllowUnverifiedUpstreamPartialFailureSurfacesError(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })

	var ghMode, pypiMode atomic.Int32 // 0=200, 1=502
	pypiMode.Store(1)
	var ghHits, pypiHits atomic.Int32
	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/ggml-org/llama.cpp/releases/latest":
			ghHits.Add(1)
			if ghMode.Load() != 0 {
				http.Error(w, "github 502", http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"tag_name":"b13999","html_url":"https://github.com/ggml-org/llama.cpp/releases/tag/b13999","assets":[{"name":"llama-b13999-bin-macos-arm64.tar.gz","browser_download_url":"https://github.com/ggml-org/llama.cpp/releases/download/b13999/llama-b13999-bin-macos-arm64.tar.gz","size":1000}]}`))
		case "/pypi/mlx-lm/json":
			pypiHits.Add(1)
			if pypiMode.Load() != 0 {
				http.Error(w, "pypi 502 bad gateway", http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"info":{"version":"0.35.0"}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upSrv.Close()

	ws := initTestWorkspace(t)
	setupTestLlamaEngine(t, ws, "llama-cpp-b12973", "https://github.com/ggml-org/llama.cpp/releases/download/b12973/llama-b12973-bin-macos-arm64.tar.gz")
	setupTestMLXVenvEngine(t, ws, "mlx-lm-0.32.2", "0.32.2")

	s := newTestService(t, ws, func(o *Options) {
		o.EngineUpdate = EngineUpdateOptions{
			Platform:                "darwin/arm64",
			GitHubAPIBase:           upSrv.URL,
			PyPIAPIBase:             upSrv.URL,
			AllowUnverifiedUpstream: true,
			CachePath:               filepath.Join(t.TempDir(), "partial-cache.json"),
			DisableBackgroundCheck:  true,
			HTTPClient:              upSrv.Client(),
		}
	})

	// Partial failure (llama-cpp=200, mlx-lm=502): must surface error while preserving successful merge.
	st, apiErr := s.CheckEngineUpdates(t.Context())
	if ghHits.Load() == 0 || pypiHits.Load() == 0 {
		t.Fatalf("expected both upstreams queried, got gh=%d pypi=%d", ghHits.Load(), pypiHits.Load())
	}
	if apiErr == nil || apiErr.Code != "engine_update_check_failed" {
		t.Fatalf("expected engine_update_check_failed on partial failure, got err=%+v st=%+v", apiErr, st)
	}
	if st.State != EngineUpdateCheckError || st.Error == nil || st.CheckedAt != nil {
		t.Fatalf("expected error state with non-nil Error and nil CheckedAt, got st=%+v", st)
	}
	if cause, _ := apiErr.Details["cause"].(string); !strings.Contains(cause, "502") {
		t.Fatalf("expected partial failure cause to surface upstream error, got details=%+v", apiErr.Details)
	}
	if _, u := findEngineUpdateByFamily(t, st.Updates, "llama-cpp"); !u.HasUpdate || u.LatestVersion != "b13999" {
		t.Fatalf("expected successful llama-cpp target still merged on partial failure, got %+v", u)
	}

	// Background partial failure degrades silently to idle (does not return API error).
	bgSt, bgErr := s.checkEngineUpdatesInternal(t.Context(), false)
	if bgErr != nil || bgSt.State != EngineUpdateCheckIdle {
		t.Fatalf("expected background partial failure to degrade to idle, got st=%+v err=%+v", bgSt, bgErr)
	}

	// Full failure (both 502) remains EngineUpdateCheckError on manual check.
	ghMode.Store(1)
	if stAll, errAll := s.CheckEngineUpdates(t.Context()); errAll == nil || stAll.State != EngineUpdateCheckError {
		t.Fatalf("expected full failure to return error state, got st=%+v err=%+v", stAll, errAll)
	}

	// Full recovery (both 200) clears error and transitions to ready.
	ghMode.Store(0)
	pypiMode.Store(0)
	stOK, errOK := s.CheckEngineUpdates(t.Context())
	if errOK != nil || stOK.State != EngineUpdateCheckReady || stOK.Error != nil || stOK.CheckedAt == nil {
		t.Fatalf("expected clean ready state after recovery, got st=%+v err=%+v", stOK, errOK)
	}
	if _, u := findEngineUpdateByFamily(t, stOK.Updates, "mlx-lm"); !u.HasUpdate || u.LatestVersion != "0.35.0" {
		t.Fatalf("expected mlx-lm update after recovery, got %+v", u)
	}
}
