package enginecatalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"inferyard/internal/embedded"
)

func mutateEmbeddedFeed(t *testing.T, mutate func(doc map[string]any)) []byte {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(embedded.VerifiedEnginesJSON(), &doc); err != nil {
		t.Fatalf("unmarshal embedded verified.json: %v", err)
	}
	mutate(doc)
	out, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal mutated verified.json: %v", err)
	}
	return out
}

func TestRefreshRemoteUpdate304ReloadAndCompatibilityFallback(t *testing.T) {
	t.Cleanup(func() { SetLive(nil) })

	payload := mutateEmbeddedFeed(t, func(doc map[string]any) {
		doc["generated_at"] = "2026-12-30T18:00:00Z"
		enginesMap := doc["engines"].(map[string]any)
		splash := enginesMap["splash"].(map[string]any)
		rels := splash["releases"].([]any)
		rel0 := rels[0].(map[string]any)
		rel0["version"] = "9.9.9"
		rel0["min_inferyard_version"] = "99.0.0"
	})
	sum := sha256.Sum256(payload)
	wantSHA := hex.EncodeToString(sum[:])

	var sawIfNoneMatch string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawIfNoneMatch = r.Header.Get("If-None-Match")
		if sawIfNoneMatch == `"etag-v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"etag-v1"`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	res := RefreshRemote(context.Background(), RefreshFeedOptions{
		URL:            srv.URL + "/engines/verified.json",
		CacheDir:       cacheDir,
		ExpectedSHA256: wantSHA,
		CurrentVersion: "0.0.79",
		Client:         srv.Client(),
	})
	if res.Status != "updated" || res.SHA256 != wantSHA || res.ETag != `"etag-v1"` {
		t.Fatalf("unexpected refresh result: %+v", res)
	}
	_, embSplash := Embedded().MustTrack("splash")
	_, actSplash := Active().MustTrack("splash")
	if actSplash.Version != embSplash.Version {
		t.Fatalf("expected incompatible splash track to fall back to embedded %q, got %q", embSplash.Version, actSplash.Version)
	}
	if Active().GeneratedAt != "2026-12-30T18:00:00Z" {
		t.Fatalf("expected live catalog generated_at updated, got %q", Active().GeneratedAt)
	}

	res304 := RefreshRemote(context.Background(), RefreshFeedOptions{
		URL:            srv.URL + "/engines/verified.json",
		CacheDir:       cacheDir,
		ExpectedSHA256: wantSHA,
		CurrentVersion: "0.0.79",
		Client:         srv.Client(),
	})
	if res304.Status != "not_modified" || sawIfNoneMatch != `"etag-v1"` {
		t.Fatalf("expected 304 not_modified with If-None-Match, got %+v (header=%q)", res304, sawIfNoneMatch)
	}

	SetLive(nil)
	loaded, cachePath, ok := LoadCachedFeed(FeedLoadOptions{
		URL:            srv.URL + "/engines/verified.json",
		CacheDir:       cacheDir,
		CurrentVersion: "0.0.79",
	})
	if !ok || loaded == nil || cachePath != filepath.Join(cacheDir, feedCacheFileName) {
		t.Fatalf("expected LoadCachedFeed to succeed, ok=%v path=%q", ok, cachePath)
	}
	if Active().GeneratedAt != "2026-12-30T18:00:00Z" {
		t.Fatalf("expected Active() to reflect disk cache, got %q", Active().GeneratedAt)
	}
}

func TestRefreshRemoteRejectsBadSHAInvalidJSONAndDisallowedURL(t *testing.T) {
	t.Cleanup(func() { SetLive(nil) })

	badURL := RefreshRemote(context.Background(), RefreshFeedOptions{
		URL:      "http://example.com/engines/verified.json",
		CacheDir: t.TempDir(),
	})
	if badURL.Status != "rejected" || badURL.Error != "invalid_feed_url" {
		t.Fatalf("expected insecure non-loopback URL rejected, got %+v", badURL)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/bad-json":
			_, _ = w.Write([]byte(`{"schema_version":1,"engines":{}}`))
		default:
			_, _ = w.Write(embedded.VerifiedEnginesJSON())
		}
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	mismatch := RefreshRemote(context.Background(), RefreshFeedOptions{
		URL:            srv.URL + "/ok",
		CacheDir:       cacheDir,
		ExpectedSHA256: "0000000000000000000000000000000000000000000000000000000000000000",
		Client:         srv.Client(),
	})
	if mismatch.Status != "rejected" || mismatch.Error != "sha256_mismatch" {
		t.Fatalf("expected sha256_mismatch rejection, got %+v", mismatch)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, feedCacheFileName)); !os.IsNotExist(err) {
		t.Fatalf("expected rejected feed not to be cached")
	}

	invalid := RefreshRemote(context.Background(), RefreshFeedOptions{
		URL:      srv.URL + "/bad-json",
		CacheDir: cacheDir,
		Client:   srv.Client(),
	})
	if invalid.Status != "rejected" {
		t.Fatalf("expected schema-invalid feed rejected, got %+v", invalid)
	}

	disabled := RefreshRemote(context.Background(), RefreshFeedOptions{
		URL:      "off",
		CacheDir: cacheDir,
	})
	if disabled.Status != "disabled" {
		t.Fatalf("expected disabled status, got %+v", disabled)
	}
}

func TestMinInferYardVersionSatisfied(t *testing.T) {
	cases := []struct {
		cur, req string
		want     bool
	}{
		{"0.0.79", "", true},
		{"0.0.79", "0.0.79", true},
		{"0.0.80", "0.0.79", true},
		{"v0.0.79", "0.0.80", false},
		{"0.0.79-rc1", "0.0.79", false},
		{"0.0.79", "0.0.79-rc1", true},
		{"0.0.79", "9.1", false},
		{"0.0.79", "9.1.0rc1", false},
		{"0.1.0-rc.2", "0.1.0-rc.10", false},
		{"0.1.0-rc.10", "0.1.0-rc.2", true},
		{"0.1.0-alpha.1", "0.1.0-beta.1", false},
		{"0.0.79", "0.0.79.post1", false},
		{"0.0.79.post1", "0.0.79", true},
		{"dev", "0.0.79", false},
		{"0.0.79", "not-semver", true},
	}
	for _, tc := range cases {
		if got := MinInferYardVersionSatisfied(tc.cur, tc.req); got != tc.want {
			t.Errorf("MinInferYardVersionSatisfied(%q, %q) = %v, want %v", tc.cur, tc.req, got, tc.want)
		}
	}
}

func TestRefreshRemoteRedactsQueryCredentialsInOutputMetaAndErrors(t *testing.T) {
	t.Cleanup(func() { SetLive(nil) })

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(embedded.VerifiedEnginesJSON())
	}))
	defer srv.Close()

	cacheDir := t.TempDir()
	secret := "super-secret-query-token"
	feedURL := srv.URL + "/engines/verified.json?token=" + secret
	res := RefreshRemote(context.Background(), RefreshFeedOptions{
		URL:      feedURL,
		CacheDir: cacheDir,
		Client:   srv.Client(),
	})
	if res.Status != "updated" {
		t.Fatalf("expected updated, got %+v", res)
	}
	if res.URL != srv.URL+"/engines/verified.json" {
		t.Fatalf("expected sanitized URL without query, got %q", res.URL)
	}
	metaRaw, err := os.ReadFile(filepath.Join(cacheDir, feedMetaFileName))
	if err != nil {
		t.Fatalf("read meta: %v", err)
	}
	if bytes.Contains(metaRaw, []byte(secret)) {
		t.Fatalf("cache metadata leaked query secret: %s", string(metaRaw))
	}

	if _, _, ok := LoadCachedFeed(FeedLoadOptions{URL: srv.URL + "/engines/verified.json?token=other", CacheDir: cacheDir}); ok {
		t.Fatalf("expected different query token URL not to reuse cached source")
	}
	if _, _, ok := LoadCachedFeed(FeedLoadOptions{URL: feedURL, CacheDir: cacheDir}); !ok {
		t.Fatalf("expected exact same source URL to load from cache via url_sha256")
	}

	failRes := RefreshRemote(context.Background(), RefreshFeedOptions{
		URL:      "http://127.0.0.1:1/feed?token=" + secret,
		CacheDir: cacheDir,
	})
	if failRes.Status != "offline_fallback" || bytes.Contains([]byte(failRes.URL+" "+failRes.Error), []byte(secret)) {
		t.Fatalf("expected sanitized offline error without secret, got %+v", failRes)
	}

	for _, bad := range []string{
		"//user:" + secret + "@example.invalid/feed",
		"https://user:" + secret + "@example.invalid:badport/feed",
	} {
		rej := RefreshRemote(context.Background(), RefreshFeedOptions{
			URL:      bad,
			CacheDir: cacheDir,
		})
		if rej.Status != "rejected" || bytes.Contains([]byte(rej.URL+" "+rej.Error), []byte(secret)) {
			t.Fatalf("expected sanitized rejected result for %q, got %+v", bad, rej)
		}
	}

	var sawReferer string
	dst := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawReferer = r.Referer()
		_, _ = w.Write(embedded.VerifiedEnginesJSON())
	}))
	defer dst.Close()
	src := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dst.URL+"/engines/verified.json", http.StatusFound)
	}))
	defer src.Close()
	redirRes := RefreshRemote(context.Background(), RefreshFeedOptions{
		URL:      src.URL + "/engines/verified.json?token=" + secret,
		CacheDir: t.TempDir(),
		Client:   src.Client(),
	})
	if redirRes.Status != "updated" {
		t.Fatalf("expected cross-origin TLS redirect to succeed, got %+v", redirRes)
	}
	if sawReferer != "" {
		t.Fatalf("cross-origin redirect leaked Referer header: %q", sawReferer)
	}
}
