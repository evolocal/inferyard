package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestUpdateDownloadRejectsUntrustedRedirect(t *testing.T) {
	payload := []byte("update-payload")
	wantSHA := sha256Hex(payload)
	assetName := "inferyard-studio-v0.10.0-linux-amd64.tar.gz"
	var redirectHit atomic.Bool

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest":
			_ = json.NewEncoder(w).Encode(githubReleasePayload{
				TagName: "v0.10.0", HTMLURL: srv.URL + "/releases/v0.10.0",
				Assets: []githubReleaseAsset{
					{Name: assetName, BrowserDownloadURL: srv.URL + "/asset", Size: int64(len(payload))},
					{Name: "SHA256SUMS", BrowserDownloadURL: srv.URL + "/SHA256SUMS", Size: 128},
				},
			})
		case "/SHA256SUMS":
			_, _ = w.Write([]byte(wantSHA + "  " + assetName + "\n"))
		case "/asset":
			redirectHit.Store(true)
			// validateUpdateURL rejects URLs containing userinfo credentials even when AllowInsecureHTTP is true.
			http.Redirect(w, r, "http://evil:secret@127.0.0.1:1/asset", http.StatusFound)
		}
	}))
	defer srv.Close()

	stagingRoot := filepath.Join(t.TempDir(), "staging-redir")
	s := newLinuxUpdateSvc(t, srv.URL+"/latest", func(o *UpdateOptions) {
		o.StagingRoot, o.DisableAutoDownload = stagingRoot, true
	})
	_, err := s.CheckForUpdate(context.Background())
	must(t, err)

	st, err := s.updater.downloadUpdate(context.Background(), true)
	if err == nil || !redirectHit.Load() || st.State != UpdateError || st.ErrorCode != "update_invalid_url" {
		t.Fatalf("expected untrusted redirect rejected with update_invalid_url, got state=%+v err=%v hit=%v", st, err, redirectHit.Load())
	}
	if entries, _ := os.ReadDir(stagingRoot); len(entries) != 0 {
		t.Fatalf("expected staging dir removed after untrusted redirect, got %v", entries)
	}
}

type mirrorUpdateHarness struct {
	srv                   *httptest.Server
	assetName             string
	goodPayload           []byte
	badPayload            []byte
	wantSHA               string
	primaryChecksumsURL   string
	primaryChecksumsMode  atomic.Value // "ok", "404", "500", "stale", "block"
	primaryAssetMode      atomic.Value // "ok", "404", "500", "corrupt", "partial_eof", "block"
	primaryChecksumsHits  atomic.Int32
	fallbackChecksumsHits atomic.Int32
	primaryAssetHits      atomic.Int32
	fallbackAssetHits     atomic.Int32

	firstPrimarySumsStarted  chan struct{}
	firstPrimarySumsOnce     sync.Once
	firstPrimaryAssetStarted chan struct{}
	firstPrimaryAssetOnce    sync.Once

	rangeMu          sync.Mutex
	fallbackRanges   []string
	staleChecksumHex string
}

func newMirrorUpdateHarness(t *testing.T) *mirrorUpdateHarness {
	t.Helper()
	good := bytes.Repeat([]byte("inferyard-studio-release-payload-"), 1024)
	bad := append([]byte(nil), good...)
	bad[17] ^= 0xff

	h := &mirrorUpdateHarness{
		assetName:                "inferyard-studio-v0.10.0-linux-amd64.tar.gz",
		goodPayload:              good,
		badPayload:               bad,
		wantSHA:                  sha256Hex(good),
		staleChecksumHex:         sha256Hex([]byte("stale-release-artifact")),
		firstPrimarySumsStarted:  make(chan struct{}),
		firstPrimaryAssetStarted: make(chan struct{}),
	}
	h.primaryChecksumsMode.Store("ok")
	h.primaryAssetMode.Store("ok")

	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/latest.json":
			primarySumsURL := h.primaryChecksumsURL
			if primarySumsURL == "" {
				primarySumsURL = h.srv.URL + "/r2/SHA256SUMS"
			}
			_ = json.NewEncoder(w).Encode(githubReleasePayload{
				TagName: "v0.10.0",
				HTMLURL: h.srv.URL + "/releases/v0.10.0",
				Assets: []githubReleaseAsset{
					{
						Name:                h.assetName,
						BrowserDownloadURL:  h.srv.URL + "/r2/" + h.assetName,
						FallbackDownloadURL: h.srv.URL + "/gh/" + h.assetName,
						Size:                int64(len(h.goodPayload)),
					},
					{
						Name:                "SHA256SUMS",
						BrowserDownloadURL:  primarySumsURL,
						FallbackDownloadURL: h.srv.URL + "/gh/SHA256SUMS",
						Size:                128,
					},
				},
			})
		case "/r2/SHA256SUMS":
			h.primaryChecksumsHits.Add(1)
			h.firstPrimarySumsOnce.Do(func() { close(h.firstPrimarySumsStarted) })
			switch h.primaryChecksumsMode.Load().(string) {
			case "404":
				w.WriteHeader(http.StatusNotFound)
			case "500":
				w.WriteHeader(http.StatusInternalServerError)
			case "stale":
				_, _ = w.Write([]byte(h.staleChecksumHex + "  " + h.assetName + "\n"))
			case "block":
				<-r.Context().Done()
			default:
				_, _ = w.Write([]byte(h.wantSHA + "  " + h.assetName + "\n"))
			}
		case "/gh/SHA256SUMS":
			h.fallbackChecksumsHits.Add(1)
			_, _ = w.Write([]byte(h.wantSHA + "  " + h.assetName + "\n"))
		case "/r2/" + h.assetName:
			h.primaryAssetHits.Add(1)
			h.firstPrimaryAssetOnce.Do(func() { close(h.firstPrimaryAssetStarted) })
			switch h.primaryAssetMode.Load().(string) {
			case "404":
				w.WriteHeader(http.StatusNotFound)
			case "500":
				w.WriteHeader(http.StatusInternalServerError)
			case "corrupt":
				http.ServeContent(w, r, h.assetName, time.Unix(0, 0), bytes.NewReader(h.badPayload))
			case "partial_eof":
				// Stream a truncated response with corrupt prefix bytes to create a dirty .part file.
				w.Header().Set("Content-Length", strconv.Itoa(len(h.goodPayload)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(bytes.Repeat([]byte("Z"), 1024))
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
			case "block":
				w.Header().Set("Content-Length", strconv.Itoa(len(h.goodPayload)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(h.goodPayload[:1024])
				if f, ok := w.(http.Flusher); ok {
					f.Flush()
				}
				<-r.Context().Done()
			default:
				http.ServeContent(w, r, h.assetName, time.Unix(0, 0), bytes.NewReader(h.goodPayload))
			}
		case "/gh/" + h.assetName:
			h.fallbackAssetHits.Add(1)
			h.rangeMu.Lock()
			h.fallbackRanges = append(h.fallbackRanges, r.Header.Get("Range"))
			h.rangeMu.Unlock()
			http.ServeContent(w, r, h.assetName, time.Unix(0, 0), bytes.NewReader(h.goodPayload))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func assertStagedArtifactValid(t *testing.T, s *Service, wantPayload []byte, wantSHA string) {
	t.Helper()
	s.updater.mu.Lock()
	artifactPath := s.updater.stagedArtifact
	stagedSHA := s.updater.stagedSHA256
	stagingDir := s.updater.stagedDir
	s.updater.mu.Unlock()
	if stagedSHA != wantSHA {
		t.Fatalf("stagedSHA256 = %q, want %q", stagedSHA, wantSHA)
	}
	gotBytes, err := os.ReadFile(artifactPath)
	must(t, err)
	if !bytes.Equal(gotBytes, wantPayload) {
		t.Fatalf("staged artifact bytes mismatch: len=%d, want %d", len(gotBytes), len(wantPayload))
	}
	if _, err := os.Stat(filepath.Join(stagingDir, filepath.Base(artifactPath)+".part")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected no leftover .part file after completion, err=%v", err)
	}
}

func TestUpdateDownloadPrimarySucceedsWithoutFallback(t *testing.T) {
	h := newMirrorUpdateHarness(t)
	s := newLinuxUpdateSvc(t, h.srv.URL+"/latest.json", func(o *UpdateOptions) {
		o.DisableAutoDownload = true
	})

	st, err := s.CheckForUpdate(context.Background())
	must(t, err)
	if st.Release == nil || st.Release.FallbackAssetURL != h.srv.URL+"/gh/"+h.assetName || st.Release.FallbackChecksumsURL != h.srv.URL+"/gh/SHA256SUMS" {
		t.Fatalf("expected fallback URLs populated on release, got %+v", st.Release)
	}

	st, err = s.updater.downloadUpdate(context.Background(), true)
	if err != nil || st.State != UpdateReadyToApply || st.DownloadedBytes != int64(len(h.goodPayload)) {
		t.Fatalf("primary download failed: state=%+v err=%v", st, err)
	}
	assertStagedArtifactValid(t, s, h.goodPayload, h.wantSHA)
	if h.primaryChecksumsHits.Load() != 1 || h.primaryAssetHits.Load() < 1 {
		t.Fatalf("expected primary hits, got sums=%d asset=%d", h.primaryChecksumsHits.Load(), h.primaryAssetHits.Load())
	}
	if h.fallbackChecksumsHits.Load() != 0 || h.fallbackAssetHits.Load() != 0 {
		t.Fatalf("expected zero fallback hits, got sums=%d asset=%d", h.fallbackChecksumsHits.Load(), h.fallbackAssetHits.Load())
	}
}

func TestUpdateDownloadChecksumsFallback(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mode    string
		deadURL bool
	}{
		{name: "primary_404", mode: "404"},
		{name: "primary_500", mode: "500"},
		{name: "primary_network_error", deadURL: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMirrorUpdateHarness(t)
			if tc.deadURL {
				dead := httptest.NewServer(http.NotFoundHandler())
				h.primaryChecksumsURL = dead.URL + "/SHA256SUMS"
				dead.Close()
			} else {
				h.primaryChecksumsMode.Store(tc.mode)
			}

			s := newLinuxUpdateSvc(t, h.srv.URL+"/latest.json", func(o *UpdateOptions) {
				o.DisableAutoDownload = true
			})
			_, err := s.CheckForUpdate(context.Background())
			must(t, err)

			st, err := s.updater.downloadUpdate(context.Background(), true)
			if err != nil || st.State != UpdateReadyToApply || st.DownloadedBytes != int64(len(h.goodPayload)) {
				t.Fatalf("download after checksums fallback failed: state=%+v err=%v", st, err)
			}
			assertStagedArtifactValid(t, s, h.goodPayload, h.wantSHA)
			if h.fallbackChecksumsHits.Load() != 1 {
				t.Fatalf("fallbackChecksumsHits = %d, want 1", h.fallbackChecksumsHits.Load())
			}
			if h.fallbackAssetHits.Load() != 0 {
				t.Fatalf("expected primary asset used without asset fallback, fallbackAssetHits=%d", h.fallbackAssetHits.Load())
			}
		})
	}
}

func TestUpdateDownloadAssetFallbackAndPartCleanup(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string
	}{
		{name: "primary_404", mode: "404"},
		{name: "primary_500", mode: "500"},
		{name: "primary_partial_eof", mode: "partial_eof"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMirrorUpdateHarness(t)
			h.primaryAssetMode.Store(tc.mode)

			s := newLinuxUpdateSvc(t, h.srv.URL+"/latest.json", func(o *UpdateOptions) {
				o.DisableAutoDownload = true
			})
			_, err := s.CheckForUpdate(context.Background())
			must(t, err)

			st, err := s.updater.downloadUpdate(context.Background(), true)
			if err != nil || st.State != UpdateReadyToApply || st.DownloadedBytes != int64(len(h.goodPayload)) {
				t.Fatalf("download after asset fallback failed: state=%+v err=%v", st, err)
			}
			assertStagedArtifactValid(t, s, h.goodPayload, h.wantSHA)
			if h.fallbackAssetHits.Load() < 1 {
				t.Fatalf("expected fallback asset hit, got %d", h.fallbackAssetHits.Load())
			}
			if h.fallbackChecksumsHits.Load() != 0 {
				t.Fatalf("expected no extra fallback checksums fetch on HTTP/EOF fallback, got %d", h.fallbackChecksumsHits.Load())
			}
			if tc.mode == "partial_eof" {
				h.rangeMu.Lock()
				ranges := append([]string(nil), h.fallbackRanges...)
				h.rangeMu.Unlock()
				if len(ranges) == 0 || !strings.HasPrefix(ranges[0], "bytes=0-") {
					t.Fatalf("expected fallback to restart from byte 0 after removing dirty .part, got ranges=%v", ranges)
				}
			}
		})
	}
}

func TestUpdateDownloadCorruptedPrimaryFallsBackAndRefreshesChecksums(t *testing.T) {
	for _, tc := range []struct {
		name       string
		sumsMode   string
		assetMode  string
		wantFBHits int32
	}{
		{name: "corrupted_primary_asset", sumsMode: "ok", assetMode: "corrupt", wantFBHits: 1},
		{name: "stale_primary_checksums_with_ok_asset", sumsMode: "stale", assetMode: "ok", wantFBHits: 1},
		{name: "stale_primary_checksums_with_primary_404", sumsMode: "stale", assetMode: "404", wantFBHits: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMirrorUpdateHarness(t)
			h.primaryChecksumsMode.Store(tc.sumsMode)
			h.primaryAssetMode.Store(tc.assetMode)

			s := newLinuxUpdateSvc(t, h.srv.URL+"/latest.json", func(o *UpdateOptions) {
				o.DisableAutoDownload = true
			})
			_, err := s.CheckForUpdate(context.Background())
			must(t, err)

			st, err := s.updater.downloadUpdate(context.Background(), true)
			if err != nil || st.State != UpdateReadyToApply || st.DownloadedBytes != int64(len(h.goodPayload)) {
				t.Fatalf("corrupted primary fallback failed: state=%+v err=%v", st, err)
			}
			assertStagedArtifactValid(t, s, h.goodPayload, h.wantSHA)
			if h.fallbackChecksumsHits.Load() != tc.wantFBHits {
				t.Fatalf("fallbackChecksumsHits = %d, want %d", h.fallbackChecksumsHits.Load(), tc.wantFBHits)
			}
			if h.fallbackAssetHits.Load() < 1 {
				t.Fatalf("expected fallback asset download, got %d hits", h.fallbackAssetHits.Load())
			}
		})
	}
}

func TestUpdateDownloadCancelDuringPrimaryDoesNotFallback(t *testing.T) {
	t.Run("cancel_during_primary_asset", func(t *testing.T) {
		h := newMirrorUpdateHarness(t)
		h.primaryAssetMode.Store("block")

		stagingRoot := filepath.Join(t.TempDir(), "staging-cancel-asset")
		s := newLinuxUpdateSvc(t, h.srv.URL+"/latest.json", func(o *UpdateOptions) {
			o.StagingRoot, o.DisableAutoDownload = stagingRoot, true
		})
		_, err := s.CheckForUpdate(context.Background())
		must(t, err)

		done := make(chan error, 1)
		go func() {
			_, dlErr := s.updater.downloadUpdate(context.Background(), true)
			done <- dlErr
		}()
		<-h.firstPrimaryAssetStarted
		cancelled := s.CancelUpdate()
		dlErr := <-done
		if cancelled.State != UpdateAvailable {
			t.Fatalf("expected available state after cancel, got %+v", cancelled)
		}
		if !errors.Is(dlErr, context.Canceled) {
			t.Fatalf("expected context.Canceled from downloadUpdate, got %v", dlErr)
		}
		if h.fallbackAssetHits.Load() != 0 || h.fallbackChecksumsHits.Load() != 0 {
			t.Fatalf("cancel must not trigger fallback, got asset=%d sums=%d", h.fallbackAssetHits.Load(), h.fallbackChecksumsHits.Load())
		}
		if entries, _ := os.ReadDir(stagingRoot); len(entries) != 0 {
			t.Fatalf("expected staging dir cleaned after cancel, got %v", entries)
		}
	})

	t.Run("cancel_during_primary_checksums", func(t *testing.T) {
		h := newMirrorUpdateHarness(t)
		h.primaryChecksumsMode.Store("block")

		stagingRoot := filepath.Join(t.TempDir(), "staging-cancel-sums")
		s := newLinuxUpdateSvc(t, h.srv.URL+"/latest.json", func(o *UpdateOptions) {
			o.StagingRoot, o.DisableAutoDownload = stagingRoot, true
		})
		_, err := s.CheckForUpdate(context.Background())
		must(t, err)

		done := make(chan error, 1)
		go func() {
			_, dlErr := s.updater.downloadUpdate(context.Background(), true)
			done <- dlErr
		}()
		<-h.firstPrimarySumsStarted
		cancelled := s.CancelUpdate()
		dlErr := <-done
		if cancelled.State != UpdateAvailable {
			t.Fatalf("expected available state after cancel, got %+v", cancelled)
		}
		if !errors.Is(dlErr, context.Canceled) {
			t.Fatalf("expected context.Canceled from downloadUpdate, got %v", dlErr)
		}
		if h.fallbackChecksumsHits.Load() != 0 || h.fallbackAssetHits.Load() != 0 {
			t.Fatalf("cancel must not trigger fallback, got sums=%d asset=%d", h.fallbackChecksumsHits.Load(), h.fallbackAssetHits.Load())
		}
		if entries, _ := os.ReadDir(stagingRoot); len(entries) != 0 {
			t.Fatalf("expected staging dir cleaned after cancel, got %v", entries)
		}
	})
}

func TestUpdateManifestFallbackURLResolutionAndSynthesis(t *testing.T) {
	assetName := "inferyard-studio-v0.10.0-linux-amd64.tar.gz"
	r2AssetURL := "https://updates.evolocal.ai/releases/v0.10.0/" + assetName
	r2SumsURL := "https://updates.evolocal.ai/releases/v0.10.0/SHA256SUMS"
	ghAssetURL := "https://github.com/evolocal/inferyard/releases/download/v0.10.0/" + assetName
	ghSumsURL := "https://github.com/evolocal/inferyard/releases/download/v0.10.0/SHA256SUMS"
	customFallbackAsset := "https://release-assets.githubusercontent.com/releases/v0.10.0/" + assetName
	customFallbackSums := "https://objects.githubusercontent.com/releases/v0.10.0/SHA256SUMS"

	jsonResponse := func(status int, payload githubReleasePayload) *http.Response {
		raw, err := json.Marshal(payload)
		must(t, err)
		return &http.Response{
			StatusCode: status,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(bytes.NewReader(raw)),
		}
	}

	t.Run("default_manifest_synthesizes_github_fallback_for_r2_urls", func(t *testing.T) {
		client := &http.Client{
			Transport: updateEnvRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != defaultUpdateAPIURL {
					t.Fatalf("unexpected request URL: %s", req.URL)
				}
				return jsonResponse(http.StatusOK, githubReleasePayload{
					TagName: "v0.10.0",
					HTMLURL: "https://github.com/evolocal/inferyard/releases/tag/v0.10.0",
					Assets: []githubReleaseAsset{
						{Name: assetName, BrowserDownloadURL: r2AssetURL, Size: 1024},
						{Name: "SHA256SUMS", BrowserDownloadURL: r2SumsURL, Size: 128},
					},
				}), nil
			}),
		}
		t.Setenv("INFERYARD_APP_UPDATE_URL", "")
		s := newTestService(t, Options{Update: UpdateOptions{
			CurrentVersion: "0.9.9", GOOS: "linux", GOARCH: "amd64",
			StagingRoot: filepath.Join(t.TempDir(), "staging"), CheckTimeout: 5 * time.Second,
			DisableAutoDownload: true, HTTPClient: client,
			InspectTarget: func() updateInstallTarget {
				return updateInstallTarget{CanSelfUpdate: true, ExePath: "/opt/inferyard/inferyard-studio"}
			},
		}})

		st, err := s.CheckForUpdate(context.Background())
		must(t, err)
		if st.Release == nil || st.Release.AssetURL != r2AssetURL || st.Release.ChecksumsURL != r2SumsURL {
			t.Fatalf("unexpected primary URLs: %+v", st.Release)
		}
		if st.Release.FallbackAssetURL != ghAssetURL || st.Release.FallbackChecksumsURL != ghSumsURL {
			t.Fatalf("expected synthesized GitHub fallback URLs, got asset=%q sums=%q", st.Release.FallbackAssetURL, st.Release.FallbackChecksumsURL)
		}
	})

	t.Run("default_manifest_skips_synthesis_when_already_github", func(t *testing.T) {
		client := &http.Client{
			Transport: updateEnvRoundTripper(func(req *http.Request) (*http.Response, error) {
				return jsonResponse(http.StatusOK, githubReleasePayload{
					TagName: "v0.10.0",
					HTMLURL: "https://github.com/evolocal/inferyard/releases/tag/v0.10.0",
					Assets: []githubReleaseAsset{
						{Name: assetName, BrowserDownloadURL: ghAssetURL, Size: 1024},
						{Name: "SHA256SUMS", BrowserDownloadURL: ghSumsURL, Size: 128},
					},
				}), nil
			}),
		}
		t.Setenv("INFERYARD_APP_UPDATE_URL", "")
		s := newTestService(t, Options{Update: UpdateOptions{
			CurrentVersion: "0.9.9", GOOS: "linux", GOARCH: "amd64",
			StagingRoot: filepath.Join(t.TempDir(), "staging"), CheckTimeout: 5 * time.Second,
			DisableAutoDownload: true, HTTPClient: client,
			InspectTarget: func() updateInstallTarget {
				return updateInstallTarget{CanSelfUpdate: true, ExePath: "/opt/inferyard/inferyard-studio"}
			},
		}})

		st, err := s.CheckForUpdate(context.Background())
		must(t, err)
		if st.Release == nil || st.Release.FallbackAssetURL != "" || st.Release.FallbackChecksumsURL != "" {
			t.Fatalf("expected no duplicate fallback when already pointing at GitHub, got %+v", st.Release)
		}
	})

	t.Run("default_manifest_prefers_explicit_valid_fallback_and_rejects_invalid", func(t *testing.T) {
		client := &http.Client{
			Transport: updateEnvRoundTripper(func(req *http.Request) (*http.Response, error) {
				return jsonResponse(http.StatusOK, githubReleasePayload{
					TagName: "v0.10.0",
					HTMLURL: "https://github.com/evolocal/inferyard/releases/tag/v0.10.0",
					Assets: []githubReleaseAsset{
						{Name: assetName, BrowserDownloadURL: r2AssetURL, FallbackDownloadURL: customFallbackAsset, Size: 1024},
						{Name: "SHA256SUMS", BrowserDownloadURL: r2SumsURL, FallbackDownloadURL: "http://insecure.example.com/SHA256SUMS", Size: 128},
					},
				}), nil
			}),
		}
		t.Setenv("INFERYARD_APP_UPDATE_URL", "")
		s := newTestService(t, Options{Update: UpdateOptions{
			CurrentVersion: "0.9.9", GOOS: "linux", GOARCH: "amd64",
			StagingRoot: filepath.Join(t.TempDir(), "staging"), CheckTimeout: 5 * time.Second,
			DisableAutoDownload: true, HTTPClient: client,
			InspectTarget: func() updateInstallTarget {
				return updateInstallTarget{CanSelfUpdate: true, ExePath: "/opt/inferyard/inferyard-studio"}
			},
		}})

		st, err := s.CheckForUpdate(context.Background())
		must(t, err)
		if st.Release == nil || st.Release.FallbackAssetURL != customFallbackAsset {
			t.Fatalf("expected explicit fallback asset URL %q, got %+v", customFallbackAsset, st.Release)
		}
		if st.Release.FallbackChecksumsURL != "" {
			t.Fatalf("expected insecure explicit fallback checksums URL rejected, got %q", st.Release.FallbackChecksumsURL)
		}
	})

	t.Run("custom_api_url_does_not_synthesize_github_fallback", func(t *testing.T) {
		customAPI := "https://custom.example.com/latest.json"
		client := &http.Client{
			Transport: updateEnvRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.URL.String() != customAPI {
					t.Fatalf("unexpected request URL: %s", req.URL)
				}
				return jsonResponse(http.StatusOK, githubReleasePayload{
					TagName: "v0.10.0",
					HTMLURL: "https://custom.example.com/releases/v0.10.0",
					Assets: []githubReleaseAsset{
						{Name: assetName, BrowserDownloadURL: r2AssetURL, Size: 1024},
						{Name: "SHA256SUMS", BrowserDownloadURL: r2SumsURL, Size: 128},
					},
				}), nil
			}),
		}
		s := newTestService(t, Options{Update: UpdateOptions{
			APIURL: customAPI, CurrentVersion: "0.9.9", GOOS: "linux", GOARCH: "amd64",
			StagingRoot: filepath.Join(t.TempDir(), "staging"), CheckTimeout: 5 * time.Second,
			DisableAutoDownload: true, HTTPClient: client,
			InspectTarget: func() updateInstallTarget {
				return updateInstallTarget{CanSelfUpdate: true, ExePath: "/opt/inferyard/inferyard-studio"}
			},
		}})

		st, err := s.CheckForUpdate(context.Background())
		must(t, err)
		if st.Release == nil || st.Release.FallbackAssetURL != "" || st.Release.FallbackChecksumsURL != "" {
			t.Fatalf("custom APIURL must not synthesize GitHub fallback URLs, got %+v", st.Release)
		}
	})

	t.Run("custom_api_url_accepts_explicit_fallback_when_distinct", func(t *testing.T) {
		customAPI := "https://custom.example.com/latest.json"
		client := &http.Client{
			Transport: updateEnvRoundTripper(func(req *http.Request) (*http.Response, error) {
				return jsonResponse(http.StatusOK, githubReleasePayload{
					TagName: "v0.10.0",
					HTMLURL: "https://custom.example.com/releases/v0.10.0",
					Assets: []githubReleaseAsset{
						{Name: assetName, BrowserDownloadURL: r2AssetURL, FallbackDownloadURL: r2AssetURL, Size: 1024},
						{Name: "SHA256SUMS", BrowserDownloadURL: r2SumsURL, FallbackDownloadURL: customFallbackSums, Size: 128},
					},
				}), nil
			}),
		}
		s := newTestService(t, Options{Update: UpdateOptions{
			APIURL: customAPI, CurrentVersion: "0.9.9", GOOS: "linux", GOARCH: "amd64",
			StagingRoot: filepath.Join(t.TempDir(), "staging"), CheckTimeout: 5 * time.Second,
			DisableAutoDownload: true, HTTPClient: client,
			InspectTarget: func() updateInstallTarget {
				return updateInstallTarget{CanSelfUpdate: true, ExePath: "/opt/inferyard/inferyard-studio"}
			},
		}})

		st, err := s.CheckForUpdate(context.Background())
		must(t, err)
		if st.Release == nil || st.Release.FallbackAssetURL != "" {
			t.Fatalf("expected identical fallback asset URL ignored, got %+v", st.Release)
		}
		if st.Release.FallbackChecksumsURL != customFallbackSums {
			t.Fatalf("expected distinct explicit fallback checksums URL %q, got %q", customFallbackSums, st.Release.FallbackChecksumsURL)
		}
	})

	t.Run("fallback_github_api_does_not_synthesize_fallback_urls", func(t *testing.T) {
		client := &http.Client{
			Transport: updateEnvRoundTripper(func(req *http.Request) (*http.Response, error) {
				switch req.URL.String() {
				case defaultUpdateAPIURL:
					return jsonResponse(http.StatusServiceUnavailable, githubReleasePayload{}), nil
				case defaultFallbackUpdateAPIURL:
					return jsonResponse(http.StatusOK, githubReleasePayload{
						TagName: "v0.10.0",
						HTMLURL: "https://github.com/evolocal/inferyard/releases/tag/v0.10.0",
						Assets: []githubReleaseAsset{
							{Name: assetName, BrowserDownloadURL: r2AssetURL, Size: 1024},
							{Name: "SHA256SUMS", BrowserDownloadURL: r2SumsURL, Size: 128},
						},
					}), nil
				default:
					t.Fatalf("unexpected request URL: %s", req.URL)
					return nil, nil
				}
			}),
		}
		t.Setenv("INFERYARD_APP_UPDATE_URL", "")
		s := newTestService(t, Options{Update: UpdateOptions{
			CurrentVersion: "0.9.9", GOOS: "linux", GOARCH: "amd64",
			StagingRoot: filepath.Join(t.TempDir(), "staging"), CheckTimeout: 5 * time.Second,
			DisableAutoDownload: true, HTTPClient: client,
			InspectTarget: func() updateInstallTarget {
				return updateInstallTarget{CanSelfUpdate: true, ExePath: "/opt/inferyard/inferyard-studio"}
			},
		}})

		st, err := s.CheckForUpdate(context.Background())
		must(t, err)
		if st.Release == nil || st.Release.FallbackAssetURL != "" || st.Release.FallbackChecksumsURL != "" {
			t.Fatalf("fallback API response must not synthesize fallback URLs, got %+v", st.Release)
		}
	})

	if got := defaultGitHubReleaseDownloadURL("v0.10.0/rc 1", "studio file.dmg"); got != "https://github.com/evolocal/inferyard/releases/download/v0.10.0%2Frc%201/studio%20file.dmg" {
		t.Fatalf("defaultGitHubReleaseDownloadURL escaping mismatch: %q", got)
	}
}

func TestUpdateDownloadStaleSessionCannotDeleteNewerStagingDir(t *testing.T) {
	stagingRoot := filepath.Join(t.TempDir(), "staging")
	s := newLinuxUpdateSvc(t, "http://127.0.0.1:1/latest", func(o *UpdateOptions) {
		o.StagingRoot, o.DisableAutoDownload = stagingRoot, true
	})
	m := s.updater
	rel := UpdateRelease{
		Version:      "0.10.0",
		AssetName:    "studio.tar.gz",
		AssetURL:     "http://127.0.0.1:1/studio.tar.gz",
		ChecksumsURL: "http://127.0.0.1:1/SHA256SUMS",
	}

	m.mu.Lock()
	m.state.State = UpdateAvailable
	m.state.Release = &rel
	m.mu.Unlock()

	sess1, _, err, ok := m.beginDownload(context.Background(), true, 0)
	if !ok || err != nil {
		t.Fatalf("beginDownload sess1 failed: ok=%v err=%v", ok, err)
	}
	must(t, m.prepareUpdateStagingDir(&sess1))
	m.cancelUpdate()

	sess3, _, err, ok := m.beginDownload(context.Background(), true, 0)
	if !ok || err != nil {
		t.Fatalf("beginDownload sess3 failed: ok=%v err=%v", ok, err)
	}
	must(t, m.prepareUpdateStagingDir(&sess3))
	if sess1.stagingDir == sess3.stagingDir {
		t.Fatalf("expected distinct staging dirs per session, both got %s", sess1.stagingDir)
	}
	sentinel := filepath.Join(sess3.stagingDir, "studio.tar.gz.part")
	mustWriteFile(t, sentinel, []byte("in-progress"), 0o600)

	// Stale session calls failDownload / finishDownload / prepareUpdateStagingDir must never touch sess3.
	if err := m.prepareUpdateStagingDir(&sess1); !errors.Is(err, context.Canceled) {
		t.Fatalf("stale prepareUpdateStagingDir err = %v, want context.Canceled", err)
	}
	_, _ = m.failDownload(sess1, true, newUpdateErr("update_checksum_mismatch", "core.update.err.download_checksum_mismatch"))
	_, _ = m.finishDownload(sess1, 11, strings.Repeat("a", 64))

	got, readErr := os.ReadFile(sentinel)
	if readErr != nil || string(got) != "in-progress" {
		t.Fatalf("stale session deleted or altered newer staging dir: err=%v got=%q", readErr, got)
	}
	if !isUpdateStagingDirForVersion(stagingRoot, sess3.stagingDir, "0.10.0") {
		t.Fatalf("expected %s recognized for version 0.10.0", sess3.stagingDir)
	}
	if isUpdateStagingDirForVersion(stagingRoot, filepath.Join(stagingRoot, "update-v0.10.0-beta-1"), "0.10.0") {
		t.Fatal("version slug prefix must not falsely match prerelease dir")
	}
}
