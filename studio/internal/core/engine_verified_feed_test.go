package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"sync/atomic"
	"testing"
	"time"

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
	// 1) Compatible feed loads b13450 into live catalog.
	if st, err := s.CheckEngineUpdates(t.Context()); err != nil || st.State != EngineUpdateCheckReady {
		t.Fatalf("compatible feed failed: st=%+v err=%+v", st, err)
	}
	if _, ok := CatalogEntryByURL(goodURL); !ok {
		t.Fatalf("expected compatible URL %q in live catalog", goodURL)
	}

	// 2) Incompatible min_inferyard_version=9.9.9 must not leak into CatalogEntryByURL and preserves b13450.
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

	// 3) Missing required track is rejected before SetLive; DefaultEngineCatalog never panics.
	stage.Store(2)
	curTime = curTime.Add(2 * time.Hour)
	if st, err := s.CheckEngineUpdates(t.Context()); err == nil || st.State != EngineUpdateCheckError {
		t.Fatalf("expected missing required track rejected, got st=%+v err=%+v", st, err)
	}
	if cat := DefaultEngineCatalog(); len(cat.Families()) == 0 {
		t.Fatal("DefaultEngineCatalog returned empty catalog after rejected feed")
	}

	// 4) Cold restart reading incompatible cached feed also filters before SetLive.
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
