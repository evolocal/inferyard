package core

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/embedded"
	"inferyard/internal/enginecatalog"
	"inferyard/internal/provisioning"
)

func TestVerifiedFeedCompatibilityGatePreservesLiveCatalogAndRejectsMissingTrack(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })

	const (
		goodVer  = "b13450"
		goodHash = "4444444444444444444444444444444444444444444444444444444444444444"
		badVer   = "b19999"
		badHash  = "5555555555555555555555555555555555555555555555555555555555555555"
	)
	goodURL := "https://github.com/ggml-org/llama.cpp/releases/download/" + goodVer + "/llama-" + goodVer + "-bin-macos-arm64.tar.gz"
	badURL := "https://github.com/ggml-org/llama.cpp/releases/download/" + badVer + "/llama-" + badVer + "-bin-macos-arm64.tar.gz"

	buildFeed := func(ver, url, sha, minAppVer string, dropPolystrata bool) []byte {
		return mutateEmbeddedVerifiedJSON(t, func(doc map[string]any) {
			setReleaseField(t, doc, "llama-cpp", "llama-cpp-upstream", func(rel map[string]any) {
				rel["id"] = "llama-cpp-upstream-" + ver
				rel["version"] = ver
				rel["min_inferyard_version"] = minAppVer
				for _, bRaw := range rel["builds"].([]any) {
					b := bRaw.(map[string]any)
					if b["id"] == "engine-upstream-b12973-macos-arm64" {
						a := b["artifacts"].([]any)[0].(map[string]any)
						a["version"] = ver
						a["url"] = url
						a["sha256"] = sha
					}
				}
			})
			if dropPolystrata {
				delete(doc["engines"].(map[string]any), "polystrata")
			}
		})
	}

	goodFeed := buildFeed(goodVer, goodURL, goodHash, "0.0.1", false)
	incompatFeed := buildFeed(badVer, badURL, badHash, "9.9.9", false)
	missingTrackFeed := buildFeed(badVer, badURL, badHash, "0.0.1", true)

	var stage atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch stage.Load() {
		case 0:
			_, _ = w.Write(goodFeed)
		case 1:
			_, _ = w.Write(incompatFeed)
		default:
			_, _ = w.Write(missingTrackFeed)
		}
	}))
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "verified-compat-cache.json")
	curTime := time.Date(2026, 12, 23, 2, 0, 0, 0, time.UTC)
	newSvc := func() *Service {
		return newTestService(t, initTestWorkspace(t), func(o *Options) {
			o.EngineUpdate = EngineUpdateOptions{
				Platform:               "darwin/arm64",
				VerifiedFeedURL:        srv.URL + "/engines/verified.json",
				CachePath:              cachePath,
				CacheTTL:               time.Hour,
				DisableBackgroundCheck: true,
				HTTPClient:             srv.Client(),
				Now:                    func() time.Time { return curTime },
			}
		})
	}

	s := newSvc()
	if st, err := s.CheckEngineUpdates(t.Context()); err != nil || st.State != EngineUpdateCheckReady {
		t.Fatalf("compatible feed failed: st=%+v err=%+v", st, err)
	}
	if _, ok := CatalogEntryByURL(goodURL); !ok {
		t.Fatalf("expected compatible URL %q in live catalog", goodURL)
	}

	stage.Store(1)
	curTime = curTime.Add(2 * time.Hour)
	if st, err := s.CheckEngineUpdates(t.Context()); err != nil || st.State != EngineUpdateCheckReady {
		t.Fatalf("incompatible feed check failed: st=%+v err=%+v", st, err)
	}
	if _, ok := CatalogEntryByURL(badURL); ok {
		t.Fatalf("incompatible URL %q must not be downloadable", badURL)
	}
	if _, ok := CatalogEntryByURL(goodURL); !ok {
		t.Fatalf("expected previous compatible URL %q preserved in live catalog", goodURL)
	}

	stage.Store(2)
	curTime = curTime.Add(2 * time.Hour)
	if st, err := s.CheckEngineUpdates(t.Context()); err == nil || st.State != EngineUpdateCheckError {
		t.Fatalf("expected missing required track rejected, got st=%+v err=%+v", st, err)
	}
	if cat := DefaultEngineCatalog(); len(cat.Families()) == 0 {
		t.Fatal("DefaultEngineCatalog returned empty catalog after rejected feed")
	}

	enginecatalog.SetLive(nil)
	cacheDoc := verifiedEngineFeedCacheDoc{
		Version: 1, FeedURL: srv.URL + "/engines/verified.json",
		FetchedAt: curTime, Payload: json.RawMessage(incompatFeed),
	}
	rawCache, err := json.Marshal(cacheDoc)
	must(t, err)
	mustWriteFile(t, cachePath, rawCache, 0o600)
	_ = newSvc()
	if _, ok := CatalogEntryByURL(badURL); ok {
		t.Fatalf("cached incompatible URL %q must not leak into live catalog", badURL)
	}
}

func TestVerifiedCatalogBuildTitlesMatchReleaseVersion(t *testing.T) {
	_, up := enginecatalog.Embedded().MustTrack("llama-cpp-upstream")
	fam, ok := DefaultEngineCatalog().FamilyByID("llama-cpp")
	if !ok {
		t.Fatal("missing llama-cpp family in DefaultEngineCatalog")
	}
	verRe := regexp.MustCompile(`\bb[0-9]+\b`)
	checked := 0
	for _, rel := range fam.ReleasesForPlatform("darwin/arm64", false) {
		if rel.ID != up.ID {
			continue
		}
		for _, b := range rel.BuildsForPlatform("darwin/arm64") {
			if !b.CanDirectDownloadOn("darwin/arm64") || !validEngineSource(b.PrimaryURL()) {
				continue
			}
			checked++
			name := ResolveDownloadDisplayName("engine", b.PrimaryURL())
			if gotVer := verRe.FindString(name); gotVer != "" && gotVer != up.Version {
				t.Fatalf("stale release version in download display name: release=%s name=%q", up.Version, name)
			}
		}
	}
	if checked == 0 {
		t.Fatal("expected at least one direct-download llama-cpp-upstream build")
	}
}

func TestReadPolystrataReceiptVersionIgnoresEmptyPinnedCommit(t *testing.T) {
	writeReceipt := func(dir, source string) {
		t.Helper()
		raw, err := json.Marshal(strataRuntimeReceipt{
			Definition:    provisioning.PolystrataRuntimeReceiptDef,
			Source:        source,
			ArchiveSHA256: "7618eb62d56daec9b3d4d41155d5e5c1f90f0b3278616e3cc18a38d87c753dbf",
		})
		must(t, err)
		mustWriteFile(t, filepath.Join(dir, ".inferyard-runtime.json"), raw, 0o600)
	}

	oldCommitDir := t.TempDir()
	writeReceipt(oldCommitDir, "https://github.com/simplexai-labs/PolyStrata/archive/d62dfacbe185dfbb447e79c5fb1091ae189afc64.tar.gz")
	if got := readPolystrataReceiptVersion(oldCommitDir); got != "" {
		t.Fatalf("old commit receipt must not match latest tag when pinned commit is empty, got %q", got)
	}

	oldTagDir := t.TempDir()
	writeReceipt(oldTagDir, "https://github.com/simplexai-labs/PolyStrata/archive/refs/tags/v0.2.20-poly.5.tar.gz")
	if got := readPolystrataReceiptVersion(oldTagDir); got != "v0.2.20-poly.5" {
		t.Fatalf("expected historical tag version v0.2.20-poly.5, got %q", got)
	}

	curDir := t.TempDir()
	writeReceipt(curDir, polystrataDefaultSourceURL)
	if got := readPolystrataReceiptVersion(curDir); got != polystrataPinnedTag {
		t.Fatalf("expected current default source URL to match %q, got %q", polystrataPinnedTag, got)
	}
}

func TestVerifiedFeedRedactsCredentialsInCacheRedirectAndErrors(t *testing.T) {
	t.Cleanup(func() { enginecatalog.SetLive(nil) })

	const secret = "studio-feed-secret-token"
	var mode atomic.Int32
	var lastIfNoneMatch atomic.Value
	lastIfNoneMatch.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inm := r.Header.Get("If-None-Match")
		lastIfNoneMatch.Store(inm)
		if mode.Load() == 1 {
			http.Redirect(w, r, "http://evil.invalid/verified.json?token="+secret, http.StatusFound)
			return
		}
		if inm == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write(embedded.VerifiedEnginesJSON())
	}))
	defer srv.Close()

	cachePath := filepath.Join(t.TempDir(), "verified-secret-cache.json")
	curTime := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC)
	feedURL := srv.URL + "/engines/verified.json?token=" + secret
	svc := newTestService(t, initTestWorkspace(t), func(o *Options) {
		o.EngineUpdate = EngineUpdateOptions{
			Platform:               "darwin/arm64",
			VerifiedFeedURL:        feedURL,
			CachePath:              cachePath,
			CacheTTL:               time.Hour,
			DisableBackgroundCheck: true,
			HTTPClient:             srv.Client(),
			Now:                    func() time.Time { return curTime },
		}
	})
	if st, err := svc.CheckEngineUpdates(t.Context()); err != nil || st.State != EngineUpdateCheckReady {
		t.Fatalf("CheckEngineUpdates failed: st=%+v err=%+v", st, err)
	}
	rawCache, err := os.ReadFile(cachePath)
	if err != nil {
		t.Fatalf("read cache: %v", err)
	}
	if bytes.Contains(rawCache, []byte(secret)) {
		t.Fatalf("cache file leaked query secret: %s", string(rawCache))
	}
	if !bytes.Contains(rawCache, []byte(`"feed_url_sha256"`)) {
		t.Fatalf("cache file missing feed_url_sha256: %s", string(rawCache))
	}

	sameSvc := newTestService(t, initTestWorkspace(t), func(o *Options) {
		o.EngineUpdate = EngineUpdateOptions{
			Platform:               "darwin/arm64",
			VerifiedFeedURL:        feedURL,
			CachePath:              cachePath,
			CacheTTL:               time.Hour,
			DisableBackgroundCheck: true,
			HTTPClient:             srv.Client(),
			Now:                    func() time.Time { return curTime },
		}
	})
	if st, err := sameSvc.CheckEngineUpdates(t.Context()); err != nil || st.State != EngineUpdateCheckReady {
		t.Fatalf("sameSvc CheckEngineUpdates failed: st=%+v err=%+v", st, err)
	}
	if got := lastIfNoneMatch.Load().(string); got != `"v1"` {
		t.Fatalf("expected same source URL to send cached ETag via feed_url_sha256, got If-None-Match=%q", got)
	}
	rawAfter304, err := os.ReadFile(cachePath)
	if err != nil || bytes.Contains(rawAfter304, []byte(secret)) {
		t.Fatalf("304 cache rewrite leaked secret or failed: err=%v", err)
	}

	otherSvc := newTestService(t, initTestWorkspace(t), func(o *Options) {
		o.EngineUpdate = EngineUpdateOptions{
			Platform:               "darwin/arm64",
			VerifiedFeedURL:        srv.URL + "/engines/verified.json?token=different",
			CachePath:              cachePath,
			CacheTTL:               time.Hour,
			DisableBackgroundCheck: true,
			HTTPClient:             srv.Client(),
			Now:                    func() time.Time { return curTime },
		}
	})
	if st, err := otherSvc.CheckEngineUpdates(t.Context()); err != nil || st.State != EngineUpdateCheckReady {
		t.Fatalf("otherSvc CheckEngineUpdates failed: st=%+v err=%+v", st, err)
	}
	if got := lastIfNoneMatch.Load().(string); got != "" {
		t.Fatalf("different query token URL must not reuse cached ETag, got If-None-Match=%q", got)
	}

	mode.Store(1)
	curTime = curTime.Add(2 * time.Hour)
	if _, err := svc.CheckEngineUpdates(t.Context()); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("redirect error must reject without leaking secret: err=%v", err)
	}
	if internalErr, _ := svc.engineUpdater.refreshVerifiedFeed(t.Context(), curTime, true); internalErr == nil || strings.Contains(internalErr.Error(), secret) {
		t.Fatalf("internal redirect error must redact secret: err=%v", internalErr)
	}

	badSvc := newTestService(t, initTestWorkspace(t), func(o *Options) {
		o.EngineUpdate = EngineUpdateOptions{
			Platform:               "darwin/arm64",
			VerifiedFeedURL:        "https://user:" + secret + "@example.invalid/verified.json",
			CachePath:              filepath.Join(t.TempDir(), "bad.json"),
			CacheTTL:               time.Hour,
			DisableBackgroundCheck: true,
			HTTPClient:             srv.Client(),
			Now:                    func() time.Time { return curTime },
		}
	})
	if _, err := badSvc.CheckEngineUpdates(t.Context()); err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("invalid feed URL error must redact userinfo secret: err=%v", err)
	}
	if internalErr, _ := badSvc.engineUpdater.refreshVerifiedFeed(t.Context(), curTime, true); internalErr == nil || strings.Contains(internalErr.Error(), secret) {
		t.Fatalf("internal invalid feed URL error must redact userinfo secret: err=%v", internalErr)
	}

	var sawReferer string
	dstTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawReferer = r.Referer()
		_, _ = w.Write(embedded.VerifiedEnginesJSON())
	}))
	defer dstTLS.Close()
	srcTLS := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dstTLS.URL+"/engines/verified.json", http.StatusFound)
	}))
	defer srcTLS.Close()
	tlsSvc := newTestService(t, initTestWorkspace(t), func(o *Options) {
		o.EngineUpdate = EngineUpdateOptions{
			Platform:               "darwin/arm64",
			VerifiedFeedURL:        srcTLS.URL + "/engines/verified.json?token=" + secret,
			CachePath:              filepath.Join(t.TempDir(), "tls.json"),
			CacheTTL:               time.Hour,
			DisableBackgroundCheck: true,
			HTTPClient:             srcTLS.Client(),
			Now:                    func() time.Time { return curTime },
		}
	})
	if st, err := tlsSvc.CheckEngineUpdates(t.Context()); err != nil || st.State != EngineUpdateCheckReady {
		t.Fatalf("cross-origin TLS redirect failed: st=%+v err=%+v", st, err)
	}
	if sawReferer != "" {
		t.Fatalf("Studio cross-origin redirect leaked Referer header: %q", sawReferer)
	}
}
