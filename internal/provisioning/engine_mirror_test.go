package provisioning

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func withTestTier2Seed(t *testing.T, seed tier2AssetSeed) {
	t.Helper()
	orig := tier2MirrorRegistry
	tier2MirrorRegistry = buildTier2MirrorIndex(append(append([]tier2AssetSeed(nil), orig.seeds...), seed))
	t.Cleanup(func() { tier2MirrorRegistry = orig })
}

func startMirrorTestServers(t *testing.T, r2Fn, upFn http.HandlerFunc, role, filename string, payload []byte) (string, string) {
	t.Helper()
	r2Srv := httptest.NewServer(r2Fn)
	t.Cleanup(r2Srv.Close)
	upSrv := httptest.NewServer(upFn)
	t.Cleanup(upSrv.Close)
	sha := sha256HexBytes(payload)
	upURL := upSrv.URL + "/" + filename
	withTestTier2Seed(t, tier2AssetSeed{
		id: "test-" + role + "-" + t.Name(), family: "llama-cpp", releaseID: "test", platform: "linux/amd64",
		role: role, filename: filename, upstreamURL: upURL, sha256: sha, bytes: int64(len(payload)),
	})
	t.Setenv(EngineMirrorBaseEnvVar, r2Srv.URL)
	return upURL, sha
}

func TestEngineMirrorTier2Manifest(t *testing.T) {
	manifest := BuildTier2MirrorManifest("")
	if manifest.SchemaVersion != 1 || manifest.Tier != "tier2" || manifest.MirrorBase != DefaultEngineMirrorBase {
		t.Fatalf("unexpected manifest header: %+v", manifest)
	}
	if len(manifest.Assets) != 29 || manifest.Retired == nil || len(manifest.Retired) != 0 {
		t.Fatalf("unexpected asset/retired counts: assets=%d retired=%#v", len(manifest.Assets), manifest.Retired)
	}
	if manifest.TotalBytes <= 0 || manifest.TotalBytes >= 3_000_000_000 {
		t.Fatalf("total_bytes = %d, want (0, 3_000_000_000)", manifest.TotalBytes)
	}

	seenID, seenSHA, seenURL, seenKey := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	familyCounts := map[string]int{}
	var sumBytes int64
	for _, a := range manifest.Assets {
		if a.ID == "" || a.Family == "" || a.ReleaseID == "" || a.Platform == "" || a.Role == "" || a.Filename == "" {
			t.Fatalf("incomplete asset metadata: %+v", a)
		}
		if a.Family == "ninfer" || strings.Contains(strings.ToLower(a.ID+a.UpstreamURL), "ninfer") || strings.Contains(strings.ToLower(a.UpstreamURL), "kvmem") {
			t.Fatalf("ninfer must be excluded from Tier 2: %+v", a)
		}
		if !engineSHA256RE.MatchString(a.SHA256) || a.Bytes <= 0 {
			t.Fatalf("invalid sha256 or bytes on %s: sha=%q bytes=%d", a.ID, a.SHA256, a.Bytes)
		}
		if seenID[a.ID] || seenSHA[a.SHA256] || seenURL[a.UpstreamURL] || seenKey[a.R2Key] {
			t.Fatalf("duplicate field on %+v", a)
		}
		seenID[a.ID], seenSHA[a.SHA256], seenURL[a.UpstreamURL], seenKey[a.R2Key] = true, true, true, true
		wantKey := "engines/blobs/" + a.SHA256 + "/" + a.Filename
		if a.R2Key != wantKey || a.R2URL != DefaultEngineMirrorBase+"/"+wantKey {
			t.Fatalf("unexpected R2 key/url for %s: key=%q url=%q", a.ID, a.R2Key, a.R2URL)
		}
		sumBytes += a.Bytes
		familyCounts[a.Family]++
	}
	if sumBytes != manifest.TotalBytes {
		t.Fatalf("total_bytes=%d sum=%d", manifest.TotalBytes, sumBytes)
	}
	for fam, want := range map[string]int{"llama-cpp": 16, "mlx-lm": 3, "vllm": 2, "omlx": 1, "strata": 3, "polystrata": 4} {
		if familyCounts[fam] != want {
			t.Fatalf("family %s count = %d, want %d", fam, familyCounts[fam], want)
		}
	}

	raw, err := json.Marshal(manifest)
	if err != nil || !strings.Contains(string(raw), `"retired":[]`) {
		t.Fatalf("manifest JSON invalid or missing retired:[]: err=%v", err)
	}
	custom := BuildTier2MirrorManifest("https://mirror.example.com/")
	if custom.MirrorBase != "https://mirror.example.com" || !strings.HasPrefix(custom.Assets[0].R2URL, "https://mirror.example.com/engines/blobs/") {
		t.Fatalf("custom mirror base not normalized: base=%q url=%q", custom.MirrorBase, custom.Assets[0].R2URL)
	}
	for _, wURL := range []string{MLXLMWheelURL, MLXRuntimeWheelURL, MLXVLMWheelURL, VLLMDarwinWheelURL, VLLMMetalWheelURL, OMLXWheelURL} {
		if sha, sz, ok := LookupTier2WheelSHA256(wURL); !ok || !engineSHA256RE.MatchString(sha) || sz <= 0 {
			t.Fatalf("LookupTier2WheelSHA256(%q) = (%q, %d, %v)", wURL, sha, sz, ok)
		}
	}
	if _, _, ok := LookupTier2WheelSHA256(LinuxCUDA128CudartURL); ok {
		t.Fatalf("CUDA runtime wheel should not match managed-venv wheel lookup")
	}
	if _, _, ok := LookupTier2WheelSHA256("https://example.invalid/unknown.whl"); ok {
		t.Fatalf("unknown wheel should not match")
	}
}

func TestEngineMirrorResolveURL(t *testing.T) {
	winCUDA := prismLlamaDirect["windows/amd64:cuda"]
	wantPath := "/engines/blobs/" + winCUDA.sha256 + "/" + pinnedWinArchives["cuda"].name

	t.Setenv(EngineMirrorBaseEnvVar, "")
	if got, ok := ResolveEngineMirrorURL(winCUDA.url, winCUDA.sha256); !ok || got != DefaultEngineMirrorBase+wantPath {
		t.Fatalf("default base: got (%q, %v)", got, ok)
	}
	if got, ok := ResolveEngineMirrorURL(winCUDA.url, strings.ToUpper(winCUDA.sha256)); !ok || got != DefaultEngineMirrorBase+wantPath {
		t.Fatalf("uppercase sha: got (%q, %v)", got, ok)
	}
	for _, base := range []string{"https://cdn.example.com/", "http://127.0.0.1:9001", "http://localhost:9002/", "http://[::1]:9003"} {
		t.Setenv(EngineMirrorBaseEnvVar, base)
		want := strings.TrimRight(base, "/") + wantPath
		if got, ok := ResolveEngineMirrorURL(winCUDA.url, winCUDA.sha256); !ok || got != want {
			t.Fatalf("base %q: got (%q, %v), want %q", base, got, ok, want)
		}
	}
	for _, bad := range []string{
		"off", "OFF", "disabled", "none", "http://updates.evolocal.ai", "http://127.0.0.1.evil.com",
		"https://user:pass@updates.evolocal.ai", "https://updates.evolocal.ai?token=1",
		"https://updates.evolocal.ai#frag", "https://updates.evolocal.ai/../escape", "ftp://updates.evolocal.ai",
	} {
		t.Setenv(EngineMirrorBaseEnvVar, bad)
		if got, ok := ResolveEngineMirrorURL(winCUDA.url, winCUDA.sha256); ok || got != "" {
			t.Fatalf("base %q should not resolve, got (%q, %v)", bad, got, ok)
		}
	}
	t.Setenv(EngineMirrorBaseEnvVar, "")
	ninfer := ninferWinCUDADirect["40"]
	for _, tc := range [][2]string{
		{ninfer.url, ninfer.sha256},
		{"https://example.invalid/custom.tar.gz", winCUDA.sha256},
		{winCUDA.url, strings.Repeat("0", 64)},
		{winCUDA.url, ""},
	} {
		if got, ok := ResolveEngineMirrorURL(tc[0], tc[1]); ok || got != "" {
			t.Fatalf("pair %v must not resolve: (%q, %v)", tc, got, ok)
		}
	}
}

func TestDownloadFileEngineMirrorPrimaryAndFallback(t *testing.T) {
	payload := []byte("verified-tier2-engine-archive-payload-for-r2-mirror-testing-0123456789")
	filename := "test-engine-tier2.tar.gz"
	wantMirrorPath := "/engines/blobs/" + sha256HexBytes(payload) + "/" + filename

	t.Run("R2 primary hit skips upstream", func(t *testing.T) {
		var r2Hits, upHits atomic.Int32
		upURL, sha := startMirrorTestServers(t,
			func(w http.ResponseWriter, r *http.Request) {
				r2Hits.Add(1)
				if r.URL.Path != wantMirrorPath {
					http.NotFound(w, r)
					return
				}
				_, _ = w.Write(payload)
			},
			func(w http.ResponseWriter, _ *http.Request) { upHits.Add(1); _, _ = w.Write(payload) },
			"engine", filename, payload,
		)
		dest := filepath.Join(t.TempDir(), filename+".part")
		res, err := DownloadFile(context.Background(), DownloadFileOptions{URL: upURL, DestPath: dest, ExpectedSHA256: sha, Timeout: 10 * time.Second})
		if err != nil || res.SHA256 != sha || r2Hits.Load() == 0 || upHits.Load() != 0 {
			t.Fatalf("unexpected R2 hit result: res=%+v err=%v r2=%d up=%d", res, err, r2Hits.Load(), upHits.Load())
		}
		if got, _ := os.ReadFile(dest); string(got) != string(payload) {
			t.Fatalf("downloaded content mismatch")
		}
	})

	t.Run("R2 404 falls back cleanly to upstream", func(t *testing.T) {
		var r2Hits, upHits atomic.Int32
		upURL, sha := startMirrorTestServers(t,
			func(w http.ResponseWriter, r *http.Request) { r2Hits.Add(1); http.NotFound(w, r) },
			func(w http.ResponseWriter, _ *http.Request) { upHits.Add(1); _, _ = w.Write(payload) },
			"engine", filename, payload,
		)
		res, err := DownloadFile(context.Background(), DownloadFileOptions{URL: upURL, DestPath: filepath.Join(t.TempDir(), filename+".part"), ExpectedSHA256: sha, Timeout: 10 * time.Second})
		if err != nil || res.SHA256 != sha || r2Hits.Load() != 1 || upHits.Load() == 0 {
			t.Fatalf("unexpected 404 fallback: res=%+v err=%v r2=%d up=%d", res, err, r2Hits.Load(), upHits.Load())
		}
	})

	t.Run("R2 corrupted bytes clears part and falls back cleanly", func(t *testing.T) {
		var sawNonZeroRange atomic.Bool
		corrupt := []byte(strings.Repeat("X", len(payload)))
		upURL, sha := startMirrorTestServers(t,
			func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(corrupt) },
			func(w http.ResponseWriter, r *http.Request) {
				if rng := r.Header.Get("Range"); rng != "" && !strings.HasPrefix(rng, "bytes=0-") {
					sawNonZeroRange.Store(true)
				}
				_, _ = w.Write(payload)
			},
			"engine", filename, payload,
		)
		dest := filepath.Join(t.TempDir(), filename+".part")
		res, err := DownloadFile(context.Background(), DownloadFileOptions{URL: upURL, DestPath: dest, ExpectedSHA256: sha, Resume: true, Timeout: 10 * time.Second})
		if err != nil || res.SHA256 != sha || sawNonZeroRange.Load() {
			t.Fatalf("corrupt fallback failed: res=%+v err=%v sawNonZeroRange=%v", res, err, sawNonZeroRange.Load())
		}
		if got, _ := os.ReadFile(dest); string(got) != string(payload) {
			t.Fatalf("file content mismatch after corrupt fallback")
		}
	})

	t.Run("parent context canceled does not fall back", func(t *testing.T) {
		var upHits atomic.Int32
		entered := make(chan struct{})
		upURL, sha := startMirrorTestServers(t,
			func(_ http.ResponseWriter, r *http.Request) {
				select {
				case <-entered:
				default:
					close(entered)
				}
				<-r.Context().Done()
			},
			func(w http.ResponseWriter, _ *http.Request) { upHits.Add(1); _, _ = w.Write(payload) },
			"engine", filename, payload,
		)
		ctx, cancel := context.WithCancel(context.Background())
		go func() { <-entered; cancel() }()
		_, err := DownloadFile(ctx, DownloadFileOptions{URL: upURL, DestPath: filepath.Join(t.TempDir(), filename+".part"), ExpectedSHA256: sha, Timeout: 10 * time.Second})
		if !errors.Is(err, context.Canceled) || upHits.Load() != 0 {
			t.Fatalf("expected context.Canceled with 0 upstream hits, got err=%v upHits=%d", err, upHits.Load())
		}
	})

	t.Run("local disk IO error does not fall back", func(t *testing.T) {
		var upHits atomic.Int32
		upURL, sha := startMirrorTestServers(t,
			func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(payload) },
			func(w http.ResponseWriter, _ *http.Request) { upHits.Add(1); _, _ = w.Write(payload) },
			"engine", filename, payload,
		)
		badDest := filepath.Join(t.TempDir(), "missing-parent", filename+".part")
		_, err := DownloadFile(context.Background(), DownloadFileOptions{URL: upURL, DestPath: badDest, ExpectedSHA256: sha, Timeout: 10 * time.Second})
		assertPrepReason(t, err, "io_error")
		if upHits.Load() != 0 {
			t.Fatalf("disk error must not fall back to upstream, got %d hits", upHits.Load())
		}
	})
}

func TestStagePinnedWheelsR2AndFallback(t *testing.T) {
	wheelBytes := []byte("PK\x03\x04fake-verified-wheel-content-for-stage-pinned-wheels")
	wheelName := "mlx_lm-0.32.2-py3-none-any.whl"
	wantMirrorPath := "/engines/blobs/" + sha256HexBytes(wheelBytes) + "/" + wheelName

	t.Run("R2 hit fallback and tamper rejection", func(t *testing.T) {
		var r2Mode, upMode, upHits atomic.Int32
		upURL, _ := startMirrorTestServers(t,
			func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != wantMirrorPath || r2Mode.Load() == 1 {
					http.NotFound(w, r)
					return
				}
				if r2Mode.Load() == 2 {
					_, _ = w.Write([]byte(strings.Repeat("Z", len(wheelBytes))))
					return
				}
				_, _ = w.Write(wheelBytes)
			},
			func(w http.ResponseWriter, _ *http.Request) {
				upHits.Add(1)
				if upMode.Load() == 1 {
					_, _ = w.Write([]byte(strings.Repeat("Y", len(wheelBytes))))
					return
				}
				_, _ = w.Write(wheelBytes)
			},
			"wheel", wheelName, wheelBytes,
		)

		stage1 := t.TempDir()
		staged, err := StagePinnedWheels(context.Background(), []string{upURL, "https://example.invalid/custom.whl", "tiktoken"}, stage1, StagePinnedWheelsOptions{Timeout: 10 * time.Second})
		wantLocal := filepath.Join(stage1, wheelName)
		if err != nil || len(staged) != 3 || staged[0] != wantLocal || staged[1] != "https://example.invalid/custom.whl" || staged[2] != "tiktoken" || upHits.Load() != 0 {
			t.Fatalf("R2 hit failed: staged=%v err=%v upHits=%d", staged, err, upHits.Load())
		}
		if got, err := os.ReadFile(wantLocal); err != nil || string(got) != string(wheelBytes) {
			t.Fatalf("staged wheel content mismatch: err=%v", err)
		}

		r2Mode.Store(1)
		stage2 := t.TempDir()
		staged2, err := StagePinnedWheels(context.Background(), []string{upURL}, stage2, StagePinnedWheelsOptions{Timeout: 10 * time.Second})
		if err != nil || len(staged2) != 1 || staged2[0] != filepath.Join(stage2, wheelName) || upHits.Load() == 0 {
			t.Fatalf("fallback failed: staged=%v err=%v upHits=%d", staged2, err, upHits.Load())
		}

		r2Mode.Store(2)
		upMode.Store(1)
		_, err = StagePinnedWheels(context.Background(), []string{upURL}, t.TempDir(), StagePinnedWheelsOptions{Timeout: 10 * time.Second})
		assertPrepReason(t, err, engineChecksumMismatch)
		if IsWheelStageNetworkError(context.Background(), err) {
			t.Fatalf("checksum mismatch must NOT be treated as a network error")
		}
	})

	t.Run("PrepareManagedVenv stages local wheel and preserves canonical receipt URL", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("shell fake uv script runs on Unix")
		}
		r2Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != wantMirrorPath {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(wheelBytes)
		}))
		defer r2Srv.Close()
		upURL := "https://example.invalid/packages/" + wheelName
		withTestTier2Seed(t, tier2AssetSeed{
			id: "test-wheel-venv", family: "mlx-lm", releaseID: "mlx-lm-test", platform: "darwin/arm64",
			role: "wheel", filename: wheelName, upstreamURL: upURL, sha256: sha256HexBytes(wheelBytes), bytes: int64(len(wheelBytes)),
		})
		t.Setenv(EngineMirrorBaseEnvVar, r2Srv.URL)

		argsLog := filepath.Join(t.TempDir(), "uv-args.txt")
		uvPath := writeFakeUVScript(t, `
echo "$*" >> "`+argsLog+`"
if [ "$1" = "venv" ]; then
  mkdir -p "$4/bin" "$4/lib/python3.12/site-packages"
  printf '#!/bin/sh\nexit 0\n' > "$4/bin/python3"
  chmod +x "$4/bin/python3"
  printf 'version = 3.12.7\n' > "$4/pyvenv.cfg"
  exit 0
fi
py=""
while [ $# -gt 0 ]; do
  if [ "$1" = "--python" ]; then py="$2"; shift 2; continue; fi
  if [ -f "$1" ]; then
    venv_dir="$(dirname "$(dirname "$py")")"
    mkdir -p "$venv_dir/lib/python3.12/site-packages/mlx_lm-0.32.2.dist-info"
    printf 'Name: mlx-lm\nVersion: 0.32.2\n' > "$venv_dir/lib/python3.12/site-packages/mlx_lm-0.32.2.dist-info/METADATA"
  fi
  shift
done
exit 0`)

		dest := filepath.Join(t.TempDir(), "mlx-lm-staged")
		if _, err := PrepareManagedVenv(context.Background(), ManagedVenvOptions{OutDir: dest, Family: "mlx-lm", WheelURLs: []string{upURL}, UVPath: uvPath}); err != nil {
			t.Fatalf("PrepareManagedVenv failed: %v", err)
		}
		logged, _ := os.ReadFile(argsLog)
		if strings.Contains(string(logged), upURL) || !strings.Contains(string(logged), wheelName) {
			t.Fatalf("expected local staged wheel path in uv args, got: %s", string(logged))
		}
		if rcpt := ReadManagedEngineReceipt(dest); rcpt == nil || rcpt["source_url"] != upURL {
			t.Fatalf("expected canonical upstream URL in receipt, got: %+v", rcpt)
		}
	})
}
