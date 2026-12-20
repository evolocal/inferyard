package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type updateEnvRoundTripper func(*http.Request) (*http.Response, error)

func (f updateEnvRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAppUpdateEnvLoopbackAllowsHTTPAndSkipsGitHubFallback(t *testing.T) {
	var status atomic.Int32
	status.Store(http.StatusOK)
	var hits atomic.Int32

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/latest.json" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		hits.Add(1)
		if code := int(status.Load()); code != http.StatusOK {
			w.WriteHeader(code)
			return
		}
		_ = json.NewEncoder(w).Encode(githubReleasePayload{
			TagName: "v0.10.0",
			HTMLURL: srv.URL + "/releases/v0.10.0",
			Assets: []githubReleaseAsset{
				{Name: "inferyard-studio-v0.10.0-linux-amd64.tar.gz", BrowserDownloadURL: srv.URL + "/asset", Size: 128},
				{Name: "SHA256SUMS", BrowserDownloadURL: srv.URL + "/SHA256SUMS", Size: 64},
			},
		})
	}))
	defer srv.Close()

	var nonLoopbackHosts atomic.Int32
	guardedClient := &http.Client{
		Transport: updateEnvRoundTripper(func(req *http.Request) (*http.Response, error) {
			if req.URL.Hostname() != "127.0.0.1" {
				nonLoopbackHosts.Add(1)
				return nil, fmt.Errorf("unexpected external request to %s", req.URL)
			}
			return srv.Client().Transport.RoundTrip(req)
		}),
	}

	t.Setenv("INFERYARD_APP_UPDATE_URL", "  "+srv.URL+"/latest.json  ")
	s := newTestService(t, Options{Update: UpdateOptions{
		CurrentVersion:      "0.9.9",
		GOOS:                "linux",
		GOARCH:              "amd64",
		StagingRoot:         filepath.Join(t.TempDir(), "staging"),
		CheckTimeout:        5 * time.Second,
		DisableAutoDownload: true,
		HTTPClient:          guardedClient,
		InspectTarget: func() updateInstallTarget {
			return updateInstallTarget{CanSelfUpdate: true, ExePath: "/opt/inferyard/inferyard-studio"}
		},
	}})

	if s.updater.opts.APIURL != srv.URL+"/latest.json" {
		t.Fatalf("APIURL = %q, want %q", s.updater.opts.APIURL, srv.URL+"/latest.json")
	}
	if s.updater.opts.FallbackAPIURL != "" {
		t.Fatalf("FallbackAPIURL = %q, want empty (no GitHub fallback)", s.updater.opts.FallbackAPIURL)
	}
	if !s.updater.opts.AllowInsecureHTTP {
		t.Fatal("expected AllowInsecureHTTP=true for loopback INFERYARD_APP_UPDATE_URL")
	}

	st, err := s.CheckForUpdate(context.Background())
	if err != nil || st.State != UpdateAvailable || st.Release == nil || st.Release.Version != "0.10.0" {
		t.Fatalf("loopback env check failed: state=%+v err=%v", st, err)
	}
	if st.Release.AssetURL != srv.URL+"/asset" || st.Release.ChecksumsURL != srv.URL+"/SHA256SUMS" {
		t.Fatalf("expected loopback HTTP asset/checksum URLs preserved, got %+v", st.Release)
	}
	if st.Release.FallbackAssetURL != "" || st.Release.FallbackChecksumsURL != "" {
		t.Fatalf("expected no synthesized fallback URLs for loopback APIURL, got %+v", st.Release)
	}
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1", hits.Load())
	}

	// Failing local endpoint must return an error without falling back to GitHub.
	status.Store(http.StatusServiceUnavailable)
	st, err = s.CheckForUpdate(context.Background())
	if err == nil || st.State != UpdateError || st.ErrorCode != "update_check_failed" {
		t.Fatalf("expected update_check_failed without fallback, got state=%+v err=%v", st, err)
	}
	if hits.Load() != 2 || nonLoopbackHosts.Load() != 0 {
		t.Fatalf("hits=%d nonLoopbackHosts=%d, want 2 and 0", hits.Load(), nonLoopbackHosts.Load())
	}

	// http://localhost:<port> also opts into AllowInsecureHTTP without setting FallbackAPIURL.
	t.Setenv("INFERYARD_APP_UPDATE_URL", "http://localhost:18080/latest.json")
	localMgr := newUpdateManager(nil, UpdateOptions{})
	if localMgr.opts.APIURL != "http://localhost:18080/latest.json" || localMgr.opts.FallbackAPIURL != "" || !localMgr.opts.AllowInsecureHTTP {
		t.Fatalf("unexpected localhost manager opts: %+v", localMgr.opts)
	}
}

func TestAppUpdateEnvRejectsInsecureNonLoopbackHTTP(t *testing.T) {
	var networkAttempts atomic.Int32
	blockedClient := &http.Client{
		Transport: updateEnvRoundTripper(func(req *http.Request) (*http.Response, error) {
			networkAttempts.Add(1)
			return nil, fmt.Errorf("unexpected network request to %s", req.URL)
		}),
	}

	for _, rawURL := range []string{
		"http://example.com/latest.json",
		"http://127.0.0.1.example.com/latest.json",
		"http://localhost.example.com/latest.json",
	} {
		t.Run(rawURL, func(t *testing.T) {
			t.Setenv("INFERYARD_APP_UPDATE_URL", rawURL)
			s := newTestService(t, Options{Update: UpdateOptions{
				CurrentVersion:      "0.9.9",
				StagingRoot:         filepath.Join(t.TempDir(), "staging"),
				CheckTimeout:        5 * time.Second,
				DisableAutoDownload: true,
				HTTPClient:          blockedClient,
			}})

			if s.updater.opts.APIURL != rawURL {
				t.Fatalf("APIURL = %q, want %q", s.updater.opts.APIURL, rawURL)
			}
			if s.updater.opts.FallbackAPIURL != "" {
				t.Fatalf("FallbackAPIURL = %q, want empty", s.updater.opts.FallbackAPIURL)
			}
			if s.updater.opts.AllowInsecureHTTP {
				t.Fatalf("expected AllowInsecureHTTP=false for %q", rawURL)
			}

			st, err := s.CheckForUpdate(context.Background())
			var ce *updateCheckError
			if !errors.As(err, &ce) || ce.code != "update_invalid_url" || st.State != UpdateError || st.ErrorCode != "update_invalid_url" {
				t.Fatalf("expected update_invalid_url rejection for %q, got state=%+v err=%v", rawURL, st, err)
			}
		})
	}
	if networkAttempts.Load() != 0 {
		t.Fatalf("expected zero network attempts for rejected insecure URLs, got %d", networkAttempts.Load())
	}
}

func TestAppUpdateEnvExplicitAPIURLPrecedence(t *testing.T) {
	var envHits, explicitHits atomic.Int32

	envSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		envHits.Add(1)
		_ = json.NewEncoder(w).Encode(githubReleasePayload{TagName: "v0.99.0"})
	}))
	defer envSrv.Close()

	explicitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		explicitHits.Add(1)
		_ = json.NewEncoder(w).Encode(githubReleasePayload{TagName: "v0.10.0"})
	}))
	defer explicitSrv.Close()

	t.Setenv("INFERYARD_APP_UPDATE_URL", envSrv.URL+"/latest.json")
	s := newTestService(t, Options{Update: UpdateOptions{
		APIURL:              explicitSrv.URL + "/latest.json",
		CurrentVersion:      "0.9.9",
		GOOS:                "linux",
		GOARCH:              "amd64",
		StagingRoot:         filepath.Join(t.TempDir(), "staging"),
		CheckTimeout:        5 * time.Second,
		DisableAutoDownload: true,
		InspectTarget: func() updateInstallTarget {
			return updateInstallTarget{CanSelfUpdate: true, ExePath: "/opt/inferyard/inferyard-studio"}
		},
	}})

	if s.updater.opts.APIURL != explicitSrv.URL+"/latest.json" {
		t.Fatalf("APIURL = %q, want explicit %q", s.updater.opts.APIURL, explicitSrv.URL+"/latest.json")
	}
	if !s.updater.opts.AllowInsecureHTTP {
		t.Fatal("expected AllowInsecureHTTP=true for explicit loopback APIURL")
	}

	st, err := s.CheckForUpdate(context.Background())
	if err != nil || st.State != UpdateAvailable || st.Release == nil || st.Release.Version != "0.10.0" {
		t.Fatalf("explicit APIURL check failed: state=%+v err=%v", st, err)
	}
	if explicitHits.Load() != 1 || envHits.Load() != 0 {
		t.Fatalf("explicitHits=%d envHits=%d, want 1 and 0", explicitHits.Load(), envHits.Load())
	}

	// Explicit HTTPS APIURL keeps AllowInsecureHTTP=false even when env holds a loopback HTTP URL.
	httpsMgr := newUpdateManager(nil, UpdateOptions{APIURL: "https://updates.example.com/latest.json"})
	if httpsMgr.opts.APIURL != "https://updates.example.com/latest.json" || httpsMgr.opts.AllowInsecureHTTP || httpsMgr.opts.FallbackAPIURL != "" {
		t.Fatalf("unexpected explicit HTTPS manager opts: %+v", httpsMgr.opts)
	}

	// Blank env preserves default primary + GitHub fallback + HTTPS enforcement.
	t.Setenv("INFERYARD_APP_UPDATE_URL", "   ")
	defaultMgr := newUpdateManager(nil, UpdateOptions{})
	if defaultMgr.opts.APIURL != defaultUpdateAPIURL || defaultMgr.opts.FallbackAPIURL != defaultFallbackUpdateAPIURL || defaultMgr.opts.AllowInsecureHTTP {
		t.Fatalf("unexpected default manager opts: %+v", defaultMgr.opts)
	}
}
