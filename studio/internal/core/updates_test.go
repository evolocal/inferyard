package core

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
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
