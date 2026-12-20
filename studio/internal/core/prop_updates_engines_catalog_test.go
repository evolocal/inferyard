package core

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/inferyard"

	"pgregory.net/rapid"
)

type propRoundTripFunc func(*http.Request) (*http.Response, error)

func (f propRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestPropReceiptCachePrereadManifestGen covers INF-696-studio-core-08.
func TestPropReceiptCachePrereadManifestGen(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		enginesRoot := filepath.Join(root, "engines")
		engDir := filepath.Join(enginesRoot, "llama-test")
		mustMkdir(t, engDir)

		v1 := fmt.Sprintf("b%d", rapid.IntRange(1000, 4999).Draw(rt, "v1"))
		v2 := fmt.Sprintf("b%d", rapid.IntRange(5000, 9999).Draw(rt, "v2"))
		rec1 := managedEngineReceipt{
			Definition:  managedEngineDefinition,
			Family:      "llama-cpp",
			Version:     v1,
			InstallMode: "direct_download",
		}
		if err := writeManagedEngineReceipt(engDir, rec1); err != nil {
			rt.Fatalf("writeManagedEngineReceipt v1: %v", err)
		}

		// Prime cache at current generation.
		got1, ok1 := readManagedEngineReceiptCached(engDir)
		if !ok1 || got1.Version != v1 {
			rt.Fatalf("first read = (%+v, %v), want version %q", got1, ok1, v1)
		}
		cleanDir := filepath.Clean(engDir)
		managedReceiptCacheMu.RLock()
		stampedGen1 := managedReceiptCache[cleanDir].manifestGen
		managedReceiptCacheMu.RUnlock()

		// Advance manifestCacheGen + write v2 (preserving dir mtime if needed).
		bumps := rapid.IntRange(1, 5).Draw(rt, "bumps")
		for i := 0; i < bumps; i++ {
			manifestCacheGen.Add(1)
		}
		rec2 := rec1
		rec2.Version = v2
		if err := writeManagedEngineReceipt(engDir, rec2); err != nil {
			rt.Fatalf("writeManagedEngineReceipt v2: %v", err)
		}

		// Subsequent lookup at the newer generation MUST NOT serve stale v1 from cache.
		got2, ok2 := readManagedEngineReceiptCached(engDir)
		if !ok2 || got2.Version != v2 {
			rt.Fatalf("post-bump read = (%+v, %v), want fresh version %q", got2, ok2, v2)
		}
		managedReceiptCacheMu.RLock()
		stampedGen2 := managedReceiptCache[cleanDir].manifestGen
		managedReceiptCacheMu.RUnlock()
		if stampedGen2 <= stampedGen1 {
			rt.Fatalf("cached manifestGen did not advance: %d <= %d", stampedGen2, stampedGen1)
		}
	})
}

// TestPropEngineUpdateLoadCacheOnceConcurrent covers INF-696-studio-core-09.
func TestPropEngineUpdateLoadCacheOnceConcurrent(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nEntries := rapid.IntRange(1, 8).Draw(rt, "nEntries")
		nWaiters := rapid.IntRange(2, 16).Draw(rt, "nWaiters")

		cachePath := filepath.Join(t.TempDir(), "engine-updates.json")
		doc := engineUpdateDiskCache{
			Version: 1,
			Entries: make(map[string]remoteEngineRelease, nEntries),
		}
		nowUTC := time.Now().UTC().Truncate(time.Second)
		for i := 0; i < nEntries; i++ {
			key := fmt.Sprintf("eng-%d", i)
			doc.Entries[key] = remoteEngineRelease{
				Key:       key,
				Family:    "llama-cpp",
				Version:   fmt.Sprintf("b%d", 1000+i),
				FetchedAt: nowUTC,
			}
		}
		raw, err := json.Marshal(doc)
		if err != nil {
			rt.Fatalf("marshal cache: %v", err)
		}
		mustWriteFile(t, cachePath, raw, 0o600)

		mgr := &engineUpdateManager{
			opts:   EngineUpdateOptions{CachePath: cachePath},
			remote: map[string]remoteEngineRelease{},
		}

		start := make(chan struct{})
		var wg sync.WaitGroup
		errs := make(chan string, nWaiters)
		for i := 0; i < nWaiters; i++ {
			wg.Go(func() {
				<-start
				mgr.loadCacheOnce()
				mgr.mu.Lock()
				loaded := mgr.cacheLoaded
				count := len(mgr.remote)
				allMatch := count == nEntries
				if allMatch {
					for k, want := range doc.Entries {
						if got, ok := mgr.remote[k]; !ok || got.Version != want.Version {
							allMatch = false
							break
						}
					}
				}
				mgr.mu.Unlock()
				if !loaded || !allMatch {
					errs <- fmt.Sprintf("waiter observed loaded=%v count=%d/%d", loaded, count, nEntries)
				}
			})
		}
		close(start)
		wg.Wait()
		close(errs)
		for msg := range errs {
			rt.Fatal(msg)
		}
	})
}

// TestPropEngineUpdateGitHubRedirectsAndTagEscaping covers INF-696-studio-core-10.
func TestPropEngineUpdateGitHubRedirectsAndTagEscaping(t *testing.T) {
	schemes := []string{"https", "http", "ftp"}
	hosts := []string{"github.com", "objects.githubusercontent.com", "evil.example", "github.com.evil.example"}
	specialTags := []string{"b1234", "v1.2.3+build", "v1.2.3#frag", "v1.2.3?q=1", "v1.2%203", "v1.2 3"}

	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom(schemes).Draw(rt, "scheme")
		host := rapid.SampledFrom(hosts).Draw(rt, "host")
		hops := rapid.IntRange(1, 7).Draw(rt, "hops")
		tag := rapid.SampledFrom(specialTags).Draw(rt, "tag")

		mgr := &engineUpdateManager{
			opts:   EngineUpdateOptions{Platform: "darwin/arm64"},
			remote: map[string]remoteEngineRelease{},
		}

		// 1. resolveGitHubLatestTagViaWeb: MUST only follow https://github.com redirects (<=4 hops) and escape tag.
		hopCount := 0
		tagClient := &http.Client{
			Transport: propRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				hopCount++
				loc := fmt.Sprintf("%s://%s/ggml-org/llama.cpp/releases/latest?hop=%d", scheme, host, hopCount)
				if hopCount >= hops {
					loc = fmt.Sprintf("%s://%s/ggml-org/llama.cpp/releases/tag/%s", scheme, host, url.PathEscape(tag))
				}
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{loc}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			}),
		}
		gotTag, gotHTML, tagErr := mgr.resolveGitHubLatestTagViaWeb(context.Background(), tagClient, "ggml-org/llama.cpp")
		wantTagOK := scheme == "https" && host == "github.com" && hops <= 4
		if wantTagOK {
			if tagErr != nil {
				rt.Fatalf("expected valid https github.com redirect (%d hops) to succeed, got err=%v", hops, tagErr)
			}
			wantEsc := "https://github.com/ggml-org/llama.cpp/releases/tag/" + url.PathEscape(gotTag)
			if gotHTML != wantEsc {
				rt.Fatalf("resolved HTML URL = %q, want %q", gotHTML, wantEsc)
			}
		} else if tagErr == nil {
			rt.Fatalf("resolveGitHubLatestTagViaWeb accepted disallowed redirect (scheme=%s host=%s hops=%d) -> tag=%q", scheme, host, hops, gotTag)
		}

		// 2. probeGitHubReleaseAssetHEAD: MUST refuse non-HTTPS and untrusted hosts.
		probeHops := 0
		probeClient := &http.Client{
			Transport: propRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				probeHops++
				if probeHops <= hops && probeHops == 1 {
					loc := fmt.Sprintf("%s://%s/asset/file.tar.gz", scheme, host)
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": []string{loc}},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    req,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Length": []string{"4096"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			}),
		}
		size, ok := probeGitHubReleaseAssetHEAD(context.Background(), probeClient, "https://github.com/ggml-org/llama.cpp/releases/download/b1/a.tar.gz")
		wantProbeOK := scheme == "https" && (host == "github.com" || strings.HasSuffix(host, ".githubusercontent.com"))
		if ok != wantProbeOK {
			rt.Fatalf("probeGitHubReleaseAssetHEAD(scheme=%s host=%s) = (%d, %v), want ok=%v", scheme, host, size, ok, wantProbeOK)
		}

		// 3. fallbackGitHubReleaseViaWeb escapes special tag in constructed download URLs.
		var seenDownloadPath string
		fbClient := &http.Client{
			Transport: propRoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if strings.HasSuffix(req.URL.Path, "/releases/latest") {
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": []string{"https://github.com/ggml-org/llama.cpp/releases/tag/" + url.PathEscape(tag)}},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    req,
					}, nil
				}
				seenDownloadPath = req.URL.EscapedPath()
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Length": []string{"1234"}},
					Body:       io.NopCloser(strings.NewReader("")),
					Request:    req,
				}, nil
			}),
		}
		rel, fbErr := mgr.fallbackGitHubReleaseViaWeb(context.Background(), fbClient, githubReleaseTarget{
			key: "llama-cpp:ggml-org", family: "llama-cpp", dist: "ggml-org",
			repo: "ggml-org/llama.cpp", platform: "darwin/arm64",
		})
		if fbErr != nil {
			rt.Fatalf("fallbackGitHubReleaseViaWeb failed: %v", fbErr)
		}
		if len(rel.Assets) != 1 || !strings.Contains(seenDownloadPath, "/releases/download/"+url.PathEscape(rel.Version)+"/") {
			rt.Fatalf("fallbackGitHubReleaseViaWeb did not PathEscape tag %q in download URL path %q", rel.Version, seenDownloadPath)
		}
	})
}

// TestPropStudioUpdaterURLHostLoopbackPolicy covers INF-696-studio-core-14.
func TestPropStudioUpdaterURLHostLoopbackPolicy(t *testing.T) {
	schemes := []string{"https", "http", "ftp", "file"}
	hosts := []string{
		"updates.evolocal.ai", "api.github.com", "github.com",
		"objects.githubusercontent.com", "127.0.0.1", "localhost", "[::1]",
		"127.0.0.1.evil.example", "evil.example", "updates.evolocal.ai.evil.example",
	}

	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom(schemes).Draw(rt, "scheme")
		host := rapid.SampledFrom(hosts).Draw(rt, "host")
		allowInsecure := rapid.Bool().Draw(rt, "allowInsecure")
		withUserInfo := rapid.Bool().Draw(rt, "withUserInfo")
		withBadChar := rapid.Bool().Draw(rt, "withBadChar")
		withPort := rapid.Bool().Draw(rt, "withPort")

		rawHost := host
		if withPort {
			rawHost += ":8443"
		}
		userPrefix := ""
		if withUserInfo {
			userPrefix = "user:pass@"
		}
		rawURL := fmt.Sprintf("%s://%s%s/latest.json", scheme, userPrefix, rawHost)
		if withBadChar {
			rawURL += rapid.SampledFrom([]string{" ", "\t", "\n", "\r", "\x00"}).Draw(rt, "badChar") + "x"
		}

		allowedHosts := buildUpdateAllowedHosts("http://127.0.0.1:9999/latest.json", "http://[::1]:9999/latest.json", "http://localhost:9999/latest.json")
		um := &updateManager{
			opts:         UpdateOptions{AllowInsecureHTTP: allowInsecure},
			allowedHosts: allowedHosts,
		}

		got := validateUpdateURLWithHosts(rawURL, allowInsecure, allowedHosts)
		gotMgr := um.validateURL(rawURL)
		if got != gotMgr {
			rt.Fatalf("validateUpdateURLWithHosts != updateManager.validateURL for %q", rawURL)
		}

		bareHost := strings.Trim(host, "[]")
		isLoopback := bareHost == "127.0.0.1" || bareHost == "localhost" || bareHost == "::1"
		if isLoopbackUpdateHost(bareHost) != isLoopback {
			rt.Fatalf("isLoopbackUpdateHost(%q) = %v, want %v", bareHost, isLoopbackUpdateHost(bareHost), isLoopback)
		}

		inAllowlist := allowedHosts[strings.ToLower(bareHost)]
		schemeOK := scheme == "https" || (scheme == "http" && allowInsecure && isLoopback)
		want := !withBadChar && !withUserInfo && inAllowlist && schemeOK
		if got != want {
			rt.Fatalf("validateUpdateURLWithHosts(%q, allowInsecure=%v) = %v, want %v", rawURL, allowInsecure, got, want)
		}

		// Verify isLoopbackUpdateURL explicitly accepts IPv6 [::1], IPv4 127.0.0.1, localhost on http.
		wantLoopbackURL := !withBadChar && !withUserInfo && scheme == "http" && isLoopback
		if !withBadChar {
			if gotLoop := isLoopbackUpdateURL(rawURL); gotLoop != wantLoopbackURL {
				rt.Fatalf("isLoopbackUpdateURL(%q) = %v, want %v", rawURL, gotLoop, wantLoopbackURL)
			}
		}
	})
}

// TestPropStudioParseSHA256SumsAndBodyLimit covers INF-696-studio-core-15.
func TestPropStudioParseSHA256SumsAndBodyLimit(t *testing.T) {
	t.Run("parse_sha256sums_conflict_detection", func(t *testing.T) {
		hexChars := "0123456789abcdefABCDEF"
		genHex64 := func(rt *rapid.T, label string) string {
			b := make([]byte, 64)
			for i := range b {
				b[i] = hexChars[rapid.IntRange(0, len(hexChars)-1).Draw(rt, fmt.Sprintf("%s_%d", label, i))]
			}
			return string(b)
		}

		rapid.Check(t, func(rt *rapid.T) {
			targetName := "inferyard-studio-v1.2.3-darwin-arm64.dmg"
			numTargetEntries := rapid.IntRange(0, 4).Draw(rt, "numTarget")
			conflict := numTargetEntries >= 2 && rapid.Bool().Draw(rt, "conflict")

			firstHex := genHex64(rt, "firstHex")
			otherHex := genHex64(rt, "otherHex")
			if strings.EqualFold(firstHex, otherHex) {
				if strings.HasPrefix(strings.ToLower(otherHex), "a") {
					otherHex = "b" + otherHex[1:]
				} else {
					otherHex = "a" + otherHex[1:]
				}
			}

			lines := []string{
				"",
				"# comment line",
				strings.Repeat("c", 64) + "  other-file.zip",
				"not-a-valid-hex  " + targetName,
			}
			for i := 0; i < numTargetEntries; i++ {
				digest := firstHex
				if conflict && i == numTargetEntries-1 {
					digest = otherHex
				}
				prefix := rapid.SampledFrom([]string{"", "*", "./", "*./"}).Draw(rt, fmt.Sprintf("pref_%d", i))
				sep := rapid.SampledFrom([]string{" ", "  ", "\t"}).Draw(rt, fmt.Sprintf("sep_%d", i))
				lines = append(lines, digest+sep+prefix+targetName)
			}
			perm := rapid.Permutation(lines).Draw(rt, "perm")
			doc := strings.Join(perm, "\n")

			got, ok := parseSHA256Sums(doc, targetName)
			wantOK := numTargetEntries >= 1 && !conflict
			if ok != wantOK {
				rt.Fatalf("parseSHA256Sums(n=%d conflict=%v) = (%q, %v), want ok=%v", numTargetEntries, conflict, got, ok, wantOK)
			}
			if wantOK && got != strings.ToLower(firstHex) {
				rt.Fatalf("parseSHA256Sums = %q, want lowercase %q", got, strings.ToLower(firstHex))
			}
		})
	})

	t.Run("fetch_expected_checksum_rejects_over_1mib", func(t *testing.T) {
		const oneMiB = 1 << 20
		targetName := "inferyard-studio-v1.0.0-linux-amd64.tar.gz"
		validHex := strings.Repeat("a", 64)
		var serveBytes atomic.Int64

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			sz := serveBytes.Load()
			line := validHex + "  " + targetName + "\n"
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(line))
			rem := sz - int64(len(line))
			if rem > 0 {
				pad := bytes.Repeat([]byte("#"), int(rem))
				_, _ = w.Write(pad)
			}
		}))
		defer srv.Close()

		um := newUpdateManager(nil, UpdateOptions{
			APIURL:            srv.URL + "/latest.json",
			AllowInsecureHTTP: true,
			HTTPClient:        srv.Client(),
		})

		rapid.Check(t, func(rt *rapid.T) {
			over := rapid.Bool().Draw(rt, "overLimit")
			var sz int64
			if over {
				sz = int64(oneMiB) + int64(rapid.IntRange(1, 4096).Draw(rt, "extra"))
			} else {
				sz = int64(rapid.IntRange(200, 4096).Draw(rt, "under"))
			}
			serveBytes.Store(sz)
			got, err := um.fetchExpectedChecksumFromURL(context.Background(), srv.Client(), srv.URL+"/SHA256SUMS", targetName, "1.0.0")
			if over {
				if err == nil {
					rt.Fatalf("expected >1MiB SHA256SUMS (%d bytes) to be rejected, got %q", sz, got)
				}
			} else if err != nil || got != validHex {
				rt.Fatalf("valid SHA256SUMS (%d bytes) failed: got=%q err=%v", sz, got, err)
			}
		})
	})
}

// TestPropStudioUpdaterFallbackTimeoutStickyFlagAndMetaCleanup covers INF-696-studio-core-16.
func TestPropStudioUpdaterFallbackTimeoutStickyFlagAndMetaCleanup(t *testing.T) {
	t.Parallel()
	t.Run("independent_fallback_timeout_on_primary_timeout", func(t *testing.T) {
		var primaryMode atomic.Int32 // 0=timeout, 1=http500
		var fallbackFail atomic.Bool
		releasePayload := func(ver string) map[string]any {
			return map[string]any{
				"tag_name": "v" + ver,
				"name":     "v" + ver,
				"html_url": "https://github.com/evolocal/inferyard/releases/tag/v" + ver,
				"assets":   []any{},
			}
		}
		primarySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if primaryMode.Load() == 0 {
				// Block until request context times out.
				<-r.Context().Done()
				return
			}
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer primarySrv.Close()
		fallbackSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if fallbackFail.Load() {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			_ = json.NewEncoder(w).Encode(releasePayload("9.9.9"))
		}))
		defer fallbackSrv.Close()

		rapid.Check(t, func(rt *rapid.T) {
			pMode := rapid.Int32Range(0, 1).Draw(rt, "primaryMode")
			fbFail := rapid.Bool().Draw(rt, "fbFail")
			primaryMode.Store(pMode)
			fallbackFail.Store(fbFail)

			um := newUpdateManager(nil, UpdateOptions{
				APIURL:            primarySrv.URL + "/latest.json",
				FallbackAPIURL:    fallbackSrv.URL + "/latest.json",
				CurrentVersion:    "1.0.0",
				CheckTimeout:      35 * time.Millisecond,
				AllowInsecureHTTP: true,
			})
			rel, newer, err := um.fetchLatestRelease(context.Background(), "1.0.0", "")
			if fbFail {
				if err == nil {
					rt.Fatalf("expected error when both primary and fallback fail")
				}
				return
			}
			if err != nil || !newer || rel.Version != "9.9.9" {
				rt.Fatalf("fallback failed after primary failure (mode=%d): rel=%+v newer=%v err=%v", pMode, rel, newer, err)
			}
		})
	})

	t.Run("refresh_fallback_checksum_sticky_flag_and_meta_cleanup", func(t *testing.T) {
		assetName := "inferyard-studio-v2.0.0-linux-amd64.tar.gz"
		goodPayload := []byte("valid-update-binary-payload-v2")
		goodSumBytes := sha256.Sum256(goodPayload)
		goodHex := hex.EncodeToString(goodSumBytes[:])
		badHex := strings.Repeat("b", 64)

		var fbChecksumsStatus atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/primary-asset":
				_, _ = w.Write([]byte("corrupt-primary-bytes"))
			case "/fallback-asset":
				_, _ = w.Write(goodPayload)
			case "/fallback-sums":
				if st := fbChecksumsStatus.Load(); st != http.StatusOK {
					w.WriteHeader(int(st))
					return
				}
				_, _ = fmt.Fprintf(w, "%s  %s\n", goodHex, assetName)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		rapid.Check(t, func(rt *rapid.T) {
			fbOK := rapid.Bool().Draw(rt, "fbOK")
			if fbOK {
				fbChecksumsStatus.Store(http.StatusOK)
			} else {
				fbChecksumsStatus.Store(http.StatusInternalServerError)
			}

			dir := t.TempDir()
			um := newUpdateManager(nil, UpdateOptions{
				APIURL:            srv.URL + "/latest.json",
				AllowInsecureHTTP: true,
				HTTPClient:        srv.Client(),
			})
			sess := updateDownloadSession{
				seq: 1, opCtx: context.Background(), currentVer: "1.0.0",
				stagingDir: dir,
				partPath:   filepath.Join(dir, assetName+".part"),
				final:      filepath.Join(dir, assetName),
				rel: UpdateRelease{
					Version:              "2.0.0",
					AssetName:            assetName,
					AssetURL:             srv.URL + "/primary-asset",
					FallbackAssetURL:     srv.URL + "/fallback-asset",
					ChecksumsURL:         srv.URL + "/primary-sums",
					FallbackChecksumsURL: srv.URL + "/fallback-sums",
				},
			}

			// 1. refreshFallbackChecksum sets *checksumsFromFallback=true ONLY when fallback succeeds.
			fromFB := false
			gotHex, changed, err := um.refreshFallbackChecksum(sess, "", badHex, "test", &fromFB)
			if err != nil {
				rt.Fatalf("refreshFallbackChecksum unexpected cancel err: %v", err)
			}
			if fbOK {
				if !fromFB || !changed || gotHex != goodHex {
					rt.Fatalf("fbOK=true: got=(%q, changed=%v, fromFB=%v), want (%q, true, true)", gotHex, changed, fromFB, goodHex)
				}
			} else {
				if fromFB || changed || gotHex != badHex {
					rt.Fatalf("fbOK=false: sticky flag mutated! got=(%q, changed=%v, fromFB=%v)", gotHex, changed, fromFB)
				}
			}

			// 2. transferUpdateArtifact removes stale .part and .part.meta on fallback retry after mismatch.
			fbChecksumsStatus.Store(http.StatusOK)
			mustWriteFile(t, sess.partPath, []byte("stale-part"), 0o600)
			mustWriteFile(t, sess.partPath+".meta", []byte(`{"url":"stale"}`), 0o600)
			res, verifiedHex, dlErr := um.transferUpdateArtifact(sess, "", badHex, false)
			if dlErr != nil || verifiedHex != goodHex || res.TotalBytes != int64(len(goodPayload)) {
				rt.Fatalf("transferUpdateArtifact fallback recovery failed: res=%+v hex=%q err=%v", res, verifiedHex, dlErr)
			}
			if _, err := os.Stat(sess.partPath + ".meta"); !os.IsNotExist(err) {
				rt.Fatalf("stale .part.meta survived fallback recovery")
			}
		})
	})
}

// TestPropStudioUpdaterStagingDirSeqIsolation covers INF-696-studio-core-17.
func TestPropStudioUpdaterStagingDirSeqIsolation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := t.TempDir()
		ver := rapid.SampledFrom([]string{"1.2.3", "2.0.0-rc.1", "v3.1.4+meta/slash", "  ", "0.0.40"}).Draw(rt, "ver")
		seq1 := rapid.Uint64Range(1, 50).Draw(rt, "seq1")
		seq2 := seq1 + rapid.Uint64Range(1, 50).Draw(rt, "seqDelta")

		dir1 := updateStagingDirPath(base, ver, seq1)
		dir2 := updateStagingDirPath(base, ver, seq2)
		if dir1 == dir2 {
			rt.Fatalf("distinct seqs (%d, %d) produced identical staging dir %q", seq1, seq2, dir1)
		}
		if !isUpdateStagingDirForVersion(base, dir1, ver) || !isUpdateStagingDirForVersion(base, dir2, ver) {
			rt.Fatalf("isUpdateStagingDirForVersion rejected generated staging dir for ver=%q", ver)
		}
		if isUpdateStagingDirForVersion(base, dir1, ver+"-other") {
			rt.Fatalf("isUpdateStagingDirForVersion matched wrong version")
		}

		um := newUpdateManager(nil, UpdateOptions{StagingRoot: base, CurrentVersion: "1.0.0"})
		um.mu.Lock()
		um.opSeq = seq1
		um.mu.Unlock()
		sess1 := updateDownloadSession{
			seq: seq1, opCtx: context.Background(), rel: UpdateRelease{Version: ver, AssetName: "a.tar.gz"},
		}
		if err := um.prepareUpdateStagingDir(&sess1); err != nil {
			rt.Fatalf("prepareUpdateStagingDir seq1: %v", err)
		}

		// Start newer session seq2 (either reusing dir1 or in fresh dir2).
		shareDir := rapid.Bool().Draw(rt, "shareDir")
		um.mu.Lock()
		um.opSeq = seq2
		um.mu.Unlock()
		sess2 := updateDownloadSession{
			seq: seq2, opCtx: context.Background(), rel: UpdateRelease{Version: ver, AssetName: "a.tar.gz"},
		}
		if shareDir {
			sess2.stagingDir = sess1.stagingDir
		}
		if err := um.prepareUpdateStagingDir(&sess2); err != nil {
			rt.Fatalf("prepareUpdateStagingDir seq2: %v", err)
		}
		activeMarker := filepath.Join(sess2.stagingDir, "active.part")
		mustWriteFile(t, activeMarker, []byte("in-flight"), 0o600)

		// Calling finishDownload or failDownload on stale seq1 MUST NEVER delete sess2.stagingDir / m.stagedDir.
		if rapid.Bool().Draw(rt, "callFinish") {
			_, _ = um.finishDownload(sess1, 100, strings.Repeat("a", 64))
		} else {
			_, _ = um.failDownload(sess1, true, errors.New("stale failure"))
		}

		if _, err := os.Stat(activeMarker); err != nil {
			rt.Fatalf("stale seq1 deleted active seq2 staging file (shareDir=%v): %v", shareDir, err)
		}
		if !shareDir {
			if _, err := os.Stat(sess1.stagingDir); !os.IsNotExist(err) {
				rt.Fatalf("stale seq1 distinct dir %s was not cleaned up", sess1.stagingDir)
			}
		}
	})
}

func writeSyntheticTarGzWithHeader(t *testing.T, path string, hdr *tar.Header, body []byte) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	// Write a raw tar header so we can craft arbitrary Size values (negative, >maxUpdateTarBytes, near int64 overflow)
	// without allocating gigabytes of payload.
	if hdr.Size < 0 || hdr.Size > int64(len(body)) {
		var rawHdr [512]byte
		copy(rawHdr[0:100], hdr.Name)
		copy(rawHdr[100:108], "0000644\x00")
		copy(rawHdr[108:116], "0000000\x00")
		copy(rawHdr[116:124], "0000000\x00")
		// GNU base-256 encoding supports arbitrary signed 64-bit sizes including negative and MaxInt64!
		if hdr.Size < 0 {
			for i := 124; i < 136; i++ {
				rawHdr[i] = 0xff
			}
			v := uint64(hdr.Size)
			for i := 135; i >= 128; i-- {
				rawHdr[i] = byte(v & 0xff)
				v >>= 8
			}
		} else {
			rawHdr[124] = 0x80
			v := uint64(hdr.Size)
			for i := 135; i >= 128; i-- {
				rawHdr[i] = byte(v & 0xff)
				v >>= 8
			}
		}
		copy(rawHdr[136:148], "00000000000\x00")
		rawHdr[156] = hdr.Typeflag
		copy(rawHdr[257:263], "ustar\x00")
		copy(rawHdr[263:265], "00")
		for i := 148; i < 156; i++ {
			rawHdr[i] = ' '
		}
		var sum int64
		for _, b := range rawHdr {
			sum += int64(b)
		}
		copy(rawHdr[148:156], fmt.Sprintf("%06o\x00 ", sum))
		_, _ = gz.Write(rawHdr[:])
		if len(body) > 0 {
			_, _ = gz.Write(body)
		}
		// Two zero blocks end tar stream.
		_, _ = gz.Write(make([]byte, 1024))
		_ = gz.Close()
		mustWriteFile(t, path, buf.Bytes(), 0o600)
		return
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatalf("write tar header: %v", err)
	}
	if len(body) > 0 {
		if _, err := tw.Write(body); err != nil {
			t.Fatalf("write tar body: %v", err)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	mustWriteFile(t, path, buf.Bytes(), 0o600)
}

// TestPropStudioUpdateTarOverflowAndLinuxRollback covers INF-696-studio-core-18.
func TestPropStudioUpdateTarOverflowAndLinuxRollback(t *testing.T) {
	t.Parallel()
	t.Run("extract_tar_rejects_negative_oversize_and_overflow", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			dir := t.TempDir()
			archPath := filepath.Join(dir, "bad.tar.gz")
			badSize := rapid.SampledFrom([]int64{
				-1,
				-1024,
				maxUpdateTarBytes + 1,
				maxUpdateTarBytes + 1024*1024,
				math.MaxInt64 - 10,
				math.MaxInt64,
			}).Draw(rt, "badSize")

			writeSyntheticTarGzWithHeader(t, archPath, &tar.Header{
				Name:     "inferyard-studio",
				Typeflag: tar.TypeReg,
				Size:     badSize,
				Mode:     0o755,
			}, []byte("tiny"))

			dest := filepath.Join(dir, "out")
			if root, err := extractUpdateTarGz(archPath, dest); err == nil {
				rt.Fatalf("extractUpdateTarGz accepted dangerous size %d -> %q", badSize, root)
			}
		})
	})

	t.Run("apply_linux_extracted_atomic_rollback", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			dir := t.TempDir()
			extractDir := filepath.Join(dir, "extracted")
			targetDir := filepath.Join(dir, "install")
			mustMkdir(t, extractDir, targetDir)

			origStudio := rapid.SliceOfN(rapid.Byte(), 16, 128).Draw(rt, "origStudio")
			newStudio := rapid.SliceOfN(rapid.Byte(), 16, 128).Draw(rt, "newStudio")
			newCLI := rapid.SliceOfN(rapid.Byte(), 16, 128).Draw(rt, "newCLI")
			if bytes.Equal(origStudio, newStudio) {
				newStudio = append(newStudio, 'X')
			}

			studioDst := filepath.Join(targetDir, "inferyard-studio")
			cliDst := filepath.Join(targetDir, "inferyard")
			mustWriteFile(t, studioDst, origStudio, 0o755)
			// Turn second target (inferyard) into a non-empty directory so os.Rename(file, dir) deterministically fails!
			mustMkdir(t, cliDst)
			mustWriteFile(t, filepath.Join(cliDst, "blocker"), []byte("block"), 0o600)

			mustWriteFile(t, filepath.Join(extractDir, "inferyard-studio"), newStudio, 0o755)
			mustWriteFile(t, filepath.Join(extractDir, "inferyard"), newCLI, 0o755)

			err := applyLinuxExtracted(extractDir, studioDst)
			if err == nil {
				rt.Fatalf("expected applyLinuxExtracted to fail when second target is a directory")
			}

			// First binary MUST be rolled back to its exact original bytes!
			afterStudio, readErr := os.ReadFile(studioDst)
			if readErr != nil || !bytes.Equal(afterStudio, origStudio) {
				rt.Fatalf("first binary not rolled back: readErr=%v equal=%v", readErr, bytes.Equal(afterStudio, origStudio))
			}

			// No .update-* temp or backup files may remain.
			entries, err := os.ReadDir(targetDir)
			if err != nil {
				rt.Fatalf("readdir targetDir: %v", err)
			}
			for _, e := range entries {
				if strings.Contains(e.Name(), ".update-") {
					rt.Fatalf("leftover temp/backup file after rollback: %s", e.Name())
				}
			}
		})
	})
}

// TestPropLocalMLXMissingTiktokenFlagsUpdate covers INF-SBE-47d10575-04.
func TestPropLocalMLXMissingTiktokenFlagsUpdate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		venvRoot := filepath.Join(root, "mlx-venv")
		binDir := filepath.Join(venvRoot, "bin")
		siteDir := filepath.Join(venvRoot, "lib", "python3.12", "site-packages")
		if runtime.GOOS == "windows" {
			binDir = filepath.Join(venvRoot, "Scripts")
			siteDir = filepath.Join(venvRoot, "Lib", "site-packages")
		}
		mustMkdir(t, binDir, siteDir)
		pyName := "python3"
		if runtime.GOOS == "windows" {
			pyName = "python.exe"
		}
		pyPath := filepath.Join(binDir, pyName)
		mustWriteFile(t, pyPath, []byte("#!/bin/sh\n"), 0o755)

		hasTiktoken := rapid.Bool().Draw(rt, "hasTiktoken")
		hasVLM := rapid.Bool().Draw(rt, "hasVLM")
		remoteNode := rapid.Bool().Draw(rt, "remoteNode")

		if hasTiktoken {
			dist := filepath.Join(siteDir, "tiktoken-0.9.0.dist-info")
			mustMkdir(t, dist)
			mustWriteFile(t, filepath.Join(dist, "METADATA"), []byte("Name: tiktoken\nVersion: 0.9.0\n"), 0o600)
		}
		if hasVLM {
			dist := filepath.Join(siteDir, "mlx_vlm-0.3.12.dist-info")
			mustMkdir(t, dist)
			mustWriteFile(t, filepath.Join(dist, "METADATA"), []byte("Name: mlx-vlm\nVersion: 0.3.12\n"), 0o600)
		}

		entry := registryEntry{
			path:   pyPath,
			family: "mlx-lm",
			engine: EngineAsset{Name: "mlx-test", Family: "mlx-lm", Path: pyPath, InstallMode: "managed_venv", Deletable: true},
		}

		gotMissing := localMLXEntryMissingTiktoken(entry)
		if gotMissing != !hasTiktoken {
			rt.Fatalf("localMLXEntryMissingTiktoken(hasTiktoken=%v) = %v, want %v", hasTiktoken, gotMissing, !hasTiktoken)
		}

		ec := engineUpdateEvalContext{
			input: engineUpdateEvalInput{remoteNode: remoteNode, platform: CurrentPlatform()},
		}
		cand := engineEvalCandidate{name: "mlx-test", familyID: "mlx-lm", entry: entry, hasEntry: true}
		info := EngineUpdateInfo{Engine: "mlx-test", Family: "mlx-lm"}
		ec.populateMLXLMBaseline(&cand, &info)

		hasTiktokenFlag := slices.Contains(info.MissingComponents, "tiktoken")
		wantTiktokenFlag := !remoteNode && !hasTiktoken
		if hasTiktokenFlag != wantTiktokenFlag {
			rt.Fatalf("populateMLXLMBaseline(remote=%v, hasTiktoken=%v) MissingComponents=%v, want tiktoken=%v",
				remoteNode, hasTiktoken, info.MissingComponents, wantTiktokenFlag)
		}
		if wantTiktokenFlag && !info.HasUpdate {
			rt.Fatalf("expected HasUpdate=true when local mlx-lm lacks tiktoken")
		}

		// cachedMLXPlanValid invalidates formal plan when model requires tiktoken and venv lacks it.
		modelDir := filepath.Join(root, "model-tok")
		mustMkdir(t, modelDir)
		mustWriteFile(t, filepath.Join(modelDir, "tiktoken.model"), []byte("tok"), 0o600)
		scriptPath := filepath.Join(root, "formal_mlx_server.py")
		mustWriteFile(t, scriptPath, []byte("# formal\n"), 0o600)
		plan := inferyard.ServePlan{
			ModelPath:   modelDir,
			ContextSize: 4096,
			Argv:        []string{pyPath, scriptPath, "--model", modelDir, "--max-model-len", "4096"},
		}
		if !hasTiktoken && cachedMLXPlanValid(plan, true) {
			rt.Fatalf("cachedMLXPlanValid unexpectedly accepted formal plan with missing tiktoken")
		}
	})
}

// TestPropUVParsingCompatibilityAndPolystrataFallback covers INF-SBE-60a20943-01 and INF-SBE-5ff915e7-02.
func TestPropUVParsingCompatibilityAndPolystrataFallback(t *testing.T) {
	t.Run("parse_uv_version", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			maj := rapid.IntRange(0, 5).Draw(rt, "maj")
			minV := rapid.IntRange(0, 30).Draw(rt, "min")
			pat := rapid.IntRange(0, 30).Draw(rt, "pat")
			exe := rapid.SampledFrom([]string{"uv", "UV", "uv.exe", "UV.EXE", "pip", "python"}).Draw(rt, "exe")
			buildSuffix := rapid.SampledFrom([]string{"", "+abc123", " (deadbeef 2026-11-24)"}).Draw(rt, "suffix")
			raw := fmt.Sprintf("  %s %d.%d.%d%s  ", exe, maj, minV, pat, buildSuffix)

			ver, ok := parseUVVersion(raw)
			wantOK := strings.EqualFold(exe, "uv") || strings.EqualFold(exe, "uv.exe")
			if ok != wantOK {
				rt.Fatalf("parseUVVersion(%q) = (%+v, %v), want ok=%v", raw, ver, ok, wantOK)
			}
			if wantOK && (ver.Major != maj || ver.Minor != minV || ver.Patch != pat) {
				rt.Fatalf("parseUVVersion(%q) = %+v, want %d.%d.%d", raw, ver, maj, minV, pat)
			}
		})
	})

	t.Run("find_compatible_working_and_polystrata_uv", func(t *testing.T) {
		origLookPath, origStat, origOut := installLookPath, installStat, installCommandOutput
		origFindUV, origDlUV := managedEngineFindUV, managedEngineDownloadUV
		t.Cleanup(func() {
			installLookPath, installStat, installCommandOutput = origLookPath, origStat, origOut
			managedEngineFindUV, managedEngineDownloadUV = origFindUV, origDlUV
			clearUVVersionCache()
		})

		rapid.Check(t, func(rt *rapid.T) {
			clearUVVersionCache()
			root := t.TempDir()
			pathDir := filepath.Join(root, "pathbin")
			toolsDir := filepath.Join(root, "tools")
			mustMkdir(t, pathDir, toolsDir)
			t.Setenv("PATH", pathDir)

			// Candidate 0 = PATH uv, Candidate 1 = toolsDir uv.
			c0 := filepath.Join(pathDir, uvBinaryName())
			c1 := filepath.Join(toolsDir, uvBinaryName())
			mustWriteFile(t, c0, []byte("0"), 0o755)
			mustWriteFile(t, c1, []byte("1"), 0o755)

			state0 := rapid.SampledFrom([]string{"broken", "old", "compat"}).Draw(rt, "state0")
			state1 := rapid.SampledFrom([]string{"broken", "old", "compat"}).Draw(rt, "state1")
			allowDownload := rapid.Bool().Draw(rt, "allowDownload")
			dlSucceeds := rapid.Bool().Draw(rt, "dlSucceeds")

			stateByPath := map[string]string{c0: state0, c1: state1}
			installLookPath = func(string) (string, error) { return c0, nil }
			installStat = func(p string) (os.FileInfo, error) {
				if _, ok := stateByPath[p]; ok {
					return os.Stat(p)
				}
				return nil, os.ErrNotExist
			}
			installCommandOutput = func(_ context.Context, path string, _ ...string) ([]byte, error) {
				switch stateByPath[path] {
				case "old":
					return []byte("uv 0.5.0"), nil
				case "compat":
					return []byte("uv " + uvRelease), nil
				default:
					return nil, errors.New("broken shim")
				}
			}

			// 1. findCompatibleUV selects FIRST candidate >= uvRelease and tracks sawIncompatible.
			gotCompat, sawIncompat := findCompatibleUV(context.Background(), toolsDir)
			switch {
			case state0 == "compat":
				if gotCompat != c0 || sawIncompat {
					rt.Fatalf("state0=compat: got=(%q, %v), want (%q, false)", gotCompat, sawIncompat, c0)
				}
			case state1 == "compat":
				if gotCompat != c1 || !sawIncompat {
					rt.Fatalf("state0=%s state1=compat: got=(%q, %v), want (%q, true)", state0, gotCompat, sawIncompat, c1)
				}
			default:
				if gotCompat != "" || !sawIncompat {
					rt.Fatalf("no compat (%s,%s): got=(%q, %v), want (\"\", true)", state0, state1, gotCompat, sawIncompat)
				}
			}

			// 2. findWorkingUV skips broken shims and picks first parseable version.
			gotWork, sawBroken := findWorkingUV(context.Background(), toolsDir)
			switch {
			case state0 != "broken":
				if gotWork != c0 || sawBroken {
					rt.Fatalf("findWorkingUV(%s,%s) = (%q, %v), want (%q, false)", state0, state1, gotWork, sawBroken, c0)
				}
			case state1 != "broken":
				if gotWork != c1 || !sawBroken {
					rt.Fatalf("findWorkingUV(%s,%s) = (%q, %v), want (%q, true)", state0, state1, gotWork, sawBroken, c1)
				}
			default:
				if gotWork != "" || !sawBroken {
					rt.Fatalf("findWorkingUV(broken,broken) = (%q, %v), want (\"\", true)", gotWork, sawBroken)
				}
			}

			// 3. findOrDownloadPolystrataUV and polystrataUVDir precedence.
			dlPath := filepath.Join(toolsDir, "downloaded-uv")
			dlCalled := false
			managedEngineFindUV = findCompatibleUV
			managedEngineDownloadUV = func(_ context.Context, _ string) (string, *ApiError) {
				dlCalled = true
				if dlSucceeds {
					return dlPath, nil
				}
				return "", Err("internal_error")
			}

			svc := &Service{settingsPath: filepath.Join(root, "settings.json")}
			resolved, resIncompat := svc.findOrDownloadPolystrataUV(context.Background(), toolsDir, allowDownload)
			switch {
			case gotCompat != "":
				if resolved != gotCompat || dlCalled {
					rt.Fatalf("compatible UV should win without download: resolved=%q dlCalled=%v", resolved, dlCalled)
				}
			case allowDownload && dlSucceeds:
				if resolved != dlPath || !dlCalled {
					rt.Fatalf("expected downloaded UV %q, got %q (dlCalled=%v)", dlPath, resolved, dlCalled)
				}
			case gotWork != "":
				if resolved != gotWork {
					rt.Fatalf("expected fallback to older working UV %q, got %q", gotWork, resolved)
				}
			default:
				if resolved != "" {
					rt.Fatalf("expected empty resolved UV, got %q", resolved)
				}
			}

			// polystrataUVDir MUST NOT return "" when sawIncompatible==true and a valid UV resolved,
			// even if uvDir is already in PATH!
			if resolved != "" && resIncompat {
				t.Setenv("PATH", filepath.Dir(resolved))
				if dir := svc.polystrataUVDir(context.Background(), allowDownload); dir == "" {
					rt.Fatalf("polystrataUVDir returned \"\" despite sawIncompatible=true for %q", resolved)
				}
			}
		})
	})
}

// TestPropUVCNMirrorEnvFallbackPrecedence covers INF-SBE-79226995-01.
func TestPropUVCNMirrorEnvFallbackPrecedence(t *testing.T) {
	uvIndexKeys := []string{"UV_DEFAULT_INDEX", "UV_INDEX_URL", "UV_INDEX", "UV_EXTRA_INDEX_URL"}

	rapid.Check(t, func(rt *rapid.T) {
		source := rapid.SampledFrom([]string{DownloadSourceModelScope, DownloadSourceHuggingFace, "", "auto"}).Draw(rt, "source")
		explicitProxy := rapid.SampledFrom([]string{"", "   ", "http://127.0.0.1:7890"}).Draw(rt, "proxy")
		mirrorIndex := "https://mirror.example/simple/"

		env := []string{"PATH=/usr/bin", "HOME=/tmp/home"}
		userHasIndex := false
		userHasStrategy := false

		for _, k := range uvIndexKeys {
			mode := rapid.SampledFrom([]string{"absent", "empty", "spaces", "value"}).Draw(rt, "mode_"+k)
			keyCase := k
			if rapid.Bool().Draw(rt, "lower_"+k) {
				keyCase = strings.ToLower(k)
			}
			switch mode {
			case "empty":
				env = append(env, keyCase+"=")
			case "spaces":
				env = append(env, keyCase+"=   ")
			case "value":
				env = append(env, keyCase+"=https://custom.pypi/simple/")
				userHasIndex = true
			}
		}
		stratMode := rapid.SampledFrom([]string{"absent", "empty", "value"}).Draw(rt, "stratMode")
		switch stratMode {
		case "empty":
			env = append(env, "UV_INDEX_STRATEGY=")
		case "value":
			env = append(env, "UV_INDEX_STRATEGY=first-index")
			userHasStrategy = true
		}

		orig := slices.Clone(env)
		out := applyInstallMirrorEnvWithIndex(env, source, explicitProxy, mirrorIndex)

		shouldSkip := NormalizeInstallMirrorSource(source) != DownloadSourceModelScope ||
			strings.TrimSpace(explicitProxy) != "" || userHasIndex
		if shouldSkip {
			if !reflect.DeepEqual(out, orig) {
				rt.Fatalf("expected env unchanged when skipped (source=%q proxy=%q userIndex=%v):\ngot=%v\nwant=%v",
					source, explicitProxy, userHasIndex, out, orig)
			}
			return
		}

		// No empty UV_INDEX= or UV_INDEX_STRATEGY= remains; UV_INDEX=<mirrorIndex> is present.
		var gotIndex, gotStrat []string
		for _, entry := range out {
			k, v, ok := strings.Cut(entry, "=")
			if !ok {
				continue
			}
			if strings.EqualFold(k, "UV_INDEX") {
				if strings.TrimSpace(v) == "" {
					rt.Fatalf("empty UV_INDEX entry remained: %q", entry)
				}
				gotIndex = append(gotIndex, v)
			}
			if strings.EqualFold(k, "UV_INDEX_STRATEGY") {
				if strings.TrimSpace(v) == "" {
					rt.Fatalf("empty UV_INDEX_STRATEGY entry remained: %q", entry)
				}
				gotStrat = append(gotStrat, v)
			}
		}
		if len(gotIndex) != 1 || gotIndex[0] != mirrorIndex {
			rt.Fatalf("UV_INDEX values = %v, want [%q]", gotIndex, mirrorIndex)
		}
		if userHasStrategy {
			if len(gotStrat) != 1 || gotStrat[0] != "first-index" {
				rt.Fatalf("user UV_INDEX_STRATEGY not preserved without duplication: %v", gotStrat)
			}
		} else if len(gotStrat) != 1 || gotStrat[0] != cnPyPIIndexStrategy {
			rt.Fatalf("UV_INDEX_STRATEGY = %v, want [%q]", gotStrat, cnPyPIIndexStrategy)
		}
		// Unrelated entries stay intact in order.
		if out[0] != "PATH=/usr/bin" || out[1] != "HOME=/tmp/home" {
			rt.Fatalf("unrelated env entries disturbed: %v", out)
		}
	})
}

// TestPropUpdateBackgroundRetryBackoffAndCancelSuppression covers INF-SBE-e28b3f5f-02.
func TestPropUpdateBackgroundRetryBackoffAndCancelSuppression(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		checkInterval := time.Duration(rapid.IntRange(-5, 600).Draw(rt, "checkInterval")) * time.Second
		checkRetry := time.Duration(rapid.IntRange(0, 600).Draw(rt, "checkRetry")) * time.Second
		autoBase := time.Duration(rapid.IntRange(0, 120).Draw(rt, "autoBase")) * time.Second
		disableAuto := rapid.Bool().Draw(rt, "disableAuto")
		v1 := "1.2." + strconv.Itoa(rapid.IntRange(1, 20).Draw(rt, "v1"))
		v2 := "1.2." + strconv.Itoa(rapid.IntRange(21, 40).Draw(rt, "v2"))
		seq := rapid.Uint64Range(1, 100).Draw(rt, "seq")

		um := &updateManager{
			opts: UpdateOptions{
				CheckInterval:          checkInterval,
				CheckRetryDelay:        checkRetry,
				AutoDownloadRetryDelay: autoBase,
				DisableAutoDownload:    disableAuto,
			},
			userCancelledVersion: v1,
			state: UpdateState{
				Seq:           seq,
				State:         UpdateAvailable,
				CanSelfUpdate: true,
				Release: &UpdateRelease{
					Version:      v1,
					AssetURL:     "https://github.com/a/b",
					ChecksumsURL: "https://github.com/a/sums",
				},
			},
		}

		// 1. userCancelledVersion == release.Version suppresses auto-download and retry,
		//    while distinct newer version V2 != V1 is permitted (when not disabled).
		if um.shouldAutoDownload(um.state) {
			rt.Fatalf("shouldAutoDownload allowed cancelled version %s", v1)
		}
		if um.canContinueAutoDownloadRetry(v1, seq) {
			rt.Fatalf("canContinueAutoDownloadRetry allowed cancelled version %s", v1)
		}
		um.state.Release = &UpdateRelease{Version: v2, AssetURL: "https://github.com/a/b", ChecksumsURL: "https://github.com/a/sums"}
		if um.shouldAutoDownload(um.state) != !disableAuto {
			rt.Fatalf("shouldAutoDownload(v2=%s, disabled=%v) = %v, want %v", v2, disableAuto, um.shouldAutoDownload(um.state), !disableAuto)
		}
		if um.canContinueAutoDownloadRetry(v2, seq) != !disableAuto {
			rt.Fatalf("canContinueAutoDownloadRetry(v2=%s, disabled=%v) mismatch", v2, disableAuto)
		}

		// 2. autoDownloadRetryDelay: non-negative, monotonically non-decreasing, capped at base << 6.
		prevDelay := time.Duration(-1)
		for attempt := 0; attempt <= 20; attempt++ {
			d := um.autoDownloadRetryDelay(attempt)
			if d < 0 || d < prevDelay || d > autoBase<<6 {
				rt.Fatalf("autoDownloadRetryDelay(%d) = %v invalid (prev=%v cap=%v)", attempt, d, prevDelay, autoBase<<6)
			}
			prevDelay = d
		}

		// 3. nextBackgroundCheckDelay rules.
		errKind := rapid.SampledFrom([]string{"nil", "canceled", "other"}).Draw(rt, "errKind")
		var checkErr error
		switch errKind {
		case "canceled":
			checkErr = context.Canceled
		case "other":
			checkErr = errors.New("net fail")
		}
		gotNext := um.nextBackgroundCheckDelay(checkErr)
		var wantNext time.Duration
		switch {
		case checkInterval < 0:
			wantNext = 0
		case errKind == "other" && checkRetry > 0 && (checkInterval == 0 || checkRetry < checkInterval):
			wantNext = checkRetry
		default:
			wantNext = checkInterval
		}
		if gotNext != wantNext {
			rt.Fatalf("nextBackgroundCheckDelay(interval=%v retry=%v err=%s) = %v, want %v",
				checkInterval, checkRetry, errKind, gotNext, wantNext)
		}

		// 4. isRetryableAutoDownloadError allowlist.
		if isRetryableAutoDownloadError(nil) || isRetryableAutoDownloadError(context.Canceled) {
			rt.Fatalf("nil or context.Canceled should never be retryable")
		}
		code := rapid.SampledFrom([]string{"update_download_failed", "update_verify_failed", "update_busy", "update_invalid_url", "update_checksum_mismatch"}).Draw(rt, "errCode")
		wantRetryable := code == "update_download_failed" || code == "update_verify_failed"
		if got := isRetryableAutoDownloadError(&updateCheckError{code: code}); got != wantRetryable {
			rt.Fatalf("isRetryableAutoDownloadError(%q) = %v, want %v", code, got, wantRetryable)
		}
		if !isRetryableAutoDownloadError(errors.New("generic network error")) {
			rt.Fatalf("generic error should be retryable")
		}
	})
}

// TestPropRegistryDropsOnlyDeclaredBareBinaries covers INF-SBE-a1dad1b1-02.
func TestPropRegistryDropsOnlyDeclaredBareBinaries(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		declExe := filepath.Join(root, "eng-a", "llama-server")
		otherExe := filepath.Join(root, "eng-b", "llama-server")
		mustMkdir(t, filepath.Dir(declExe), filepath.Dir(otherExe))
		mustWriteFile(t, declExe, []byte("a"), 0o755)
		mustWriteFile(t, otherExe, []byte("b"), 0o755)

		instPath := filepath.Join(root, "eng-a", "installation.json")
		relOrAbs := declExe
		if rapid.Bool().Draw(rt, "useRelExe") {
			relOrAbs = "llama-server"
		}
		mustWriteJSON(t, instPath, map[string]any{
			"family": "llama-cpp", "executable": relOrAbs,
		}, 0o600)
		badInst := filepath.Join(root, "bad-installation.json")
		mustWriteFile(t, badInst, []byte("{not-json"), 0o600)

		// installationModified returns non-zero for existing files and zero for missing.
		if installationModified(instPath).IsZero() {
			rt.Fatalf("installationModified returned zero for existing file %s", instPath)
		}
		if !installationModified(filepath.Join(root, "missing.json")).IsZero() {
			rt.Fatalf("installationModified returned non-zero for missing file")
		}

		canonDecl := cleanOrCanonical(declExe)
		canonOther := cleanOrCanonical(otherExe)
		execs := installationExecutables([]string{instPath, badInst})
		if len(execs) != 1 || !sameFileOrPath(execs[0], canonDecl) {
			rt.Fatalf("installationExecutables = %v, want [%s]", execs, canonDecl)
		}

		entries := []registryEntry{
			{path: canonDecl}, // bare declared -> MUST drop
			{path: canonDecl, receipt: filepath.Join(root, "r.json")}, // receipted -> MUST keep
			{path: canonDecl, installation: instPath},                 // installation -> MUST keep
			{path: canonOther},                                        // bare undeclared -> MUST keep
		}
		perm := rapid.Permutation(entries).Draw(rt, "perm")
		once := dropInstalledBareBinaries(perm, []string{instPath, badInst})
		twice := dropInstalledBareBinaries(once, []string{instPath, badInst})
		if !reflect.DeepEqual(once, twice) {
			rt.Fatalf("dropInstalledBareBinaries is not idempotent")
		}
		if len(once) != 3 {
			rt.Fatalf("expected 3 kept entries, got %d: %+v", len(once), once)
		}
		for _, e := range once {
			if e.installation == "" && e.receipt == "" && sameFileOrPath(e.path, canonDecl) {
				rt.Fatalf("bare entry for declared executable was not dropped")
			}
		}
	})
}

// TestPropLlamaCppReadableLabelCanonicalization covers INF-SBE-f19fffb4-01.
func TestPropLlamaCppReadableLabelCanonicalization(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		prefix := rapid.SampledFrom([]string{"", "llama-cpp-", "llama-", "upstream-", "llama-cpp-upstream-", "LLAMA-CPP-"}).Draw(rt, "prefix")
		isPrism := rapid.Bool().Draw(rt, "isPrism")
		build := rapid.OneOf(
			rapid.Map(rapid.IntRange(100, 99999), func(n int) string { return fmt.Sprintf("b%d", n) }),
			rapid.Map(rapid.IntRange(1, 9), func(n int) string { return fmt.Sprintf("v%d.2.3", n) }),
		).Draw(rt, "build")
		withSHA := rapid.Bool().Draw(rt, "withSHA")
		withNum := rapid.Bool().Draw(rt, "withNum")
		upper := rapid.Bool().Draw(rt, "upper")

		folder := prefix
		if isPrism {
			folder += "prism-"
		}
		folder += build
		if withSHA {
			folder += "-f702476a"
		}
		if withNum {
			folder += "-" + strconv.Itoa(rapid.IntRange(2, 9).Draw(rt, "collNum"))
		}
		if upper {
			folder = strings.ToUpper(folder)
		}
		folder = "  " + folder + "  "

		got, ok := llamaCppReadableLabel(folder)
		want := "llama.cpp · " + strings.ToLower(build)
		if isPrism {
			want = "llama.cpp · PrismML · " + strings.ToLower(build)
		}
		if !ok || got != want {
			rt.Fatalf("llamaCppReadableLabel(%q) = (%q, %v), want (%q, true)", folder, got, ok, want)
		}

		// Non-matching strings MUST return ("", false).
		bad := rapid.SampledFrom([]string{"", "random-engine", "vllm-0.8.0", "llama-server", "mlx-lm-1.0"}).Draw(rt, "bad")
		if badGot, badOK := llamaCppReadableLabel(bad); badOK || badGot != "" {
			rt.Fatalf("llamaCppReadableLabel(%q) = (%q, %v), want (\"\", false)", bad, badGot, badOK)
		}

		// isLlamaServerBinary matches llama-server[.exe] in any casing and rejects others.
		bin := rapid.SampledFrom([]string{"llama-server", "LLAMA-SERVER", "llama-server.exe", "Llama-Server.EXE", "vllm", "llama-cli"}).Draw(rt, "bin")
		wantBin := strings.EqualFold(bin, "llama-server") || strings.EqualFold(bin, "llama-server.exe")
		if isLlamaServerBinary(bin) != wantBin {
			rt.Fatalf("isLlamaServerBinary(%q) = %v, want %v", bin, isLlamaServerBinary(bin), wantBin)
		}

		// llamaCppInstallationDisplayName handles bin/ parent layout cleanly.
		dir := filepath.Join(t.TempDir(), strings.TrimSpace(folder), "bin")
		if gotDN := llamaCppInstallationDisplayName(filepath.Join(dir, "installation.json"), "", "", dir); gotDN != want {
			rt.Fatalf("llamaCppInstallationDisplayName(bin layout %q) = %q, want %q", dir, gotDN, want)
		}
	})
}

// TestPropPinnedSourceRevisionAndCatalogPinning covers INF-SBE-c8a30a27-01.
func TestPropPinnedSourceRevisionAndCatalogPinning(t *testing.T) {
	// 1. Every built-in CatalogModel entry with a non-empty URL or MirrorURL MUST be commit-pinned.
	for _, entry := range Catalog() {
		if entry.Kind != CatalogModel {
			continue
		}
		if strings.TrimSpace(entry.URL) != "" && PinnedSourceRevision(entry.URL) == "" {
			t.Fatalf("catalog model %q has unpinned URL %q", entry.ID, entry.URL)
		}
		if strings.TrimSpace(entry.MirrorURL) != "" && PinnedSourceRevision(entry.MirrorURL) == "" {
			t.Fatalf("catalog model %q has unpinned MirrorURL %q", entry.ID, entry.MirrorURL)
		}
	}

	// 2. Fuzz PinnedSourceRevision / validSource / validDirectorySource.
	hex40 := strings.Repeat("a1b2c3d4", 5)
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"https", "http"}).Draw(rt, "scheme")
		host := rapid.SampledFrom([]string{"huggingface.co", "modelscope.cn", "evil.example"}).Draw(rt, "host")
		mode := rapid.SampledFrom([]string{"blob", "tree", "resolve"}).Draw(rt, "mode")
		ref := rapid.SampledFrom([]string{hex40, "main", "master", "deadbeef"}).Draw(rt, "ref")
		file := rapid.SampledFrom([]string{"model.gguf", "model.ninfer", "subdir", "file.bin", ""}).Draw(rt, "file")
		badExtra := rapid.SampledFrom([]string{"", "?download=true", "#frag", "/../escape"}).Draw(rt, "badExtra")
		withUser := rapid.Bool().Draw(rt, "withUser")

		userPart := ""
		if withUser {
			userPart = "u:p@"
		}
		u := fmt.Sprintf("%s://%s%s/org/repo/%s/%s", scheme, userPart, host, mode, ref)
		if file != "" {
			u += "/" + file
		}
		u += badExtra

		gotRev := PinnedSourceRevision(u)
		isValid := validSource(u) || validDirectorySource(u)
		if isValid {
			if gotRev != ref || len(gotRev) != 40 {
				rt.Fatalf("valid URL %q returned revision %q, want %q", u, gotRev, ref)
			}
		} else if gotRev != "" {
			rt.Fatalf("invalid URL %q returned non-empty revision %q", u, gotRev)
		}
		if (scheme != "https" || host == "evil.example" || mode == "resolve" || ref != hex40 || badExtra != "" || withUser) && gotRev != "" {
			rt.Fatalf("unpinned/disallowed URL %q unexpectedly returned revision %q", u, gotRev)
		}
	})
}

// TestPropCatalogMultiRuntimeArchivesAndNodeFill covers INF-SBE-27d79b49-01.
func TestPropCatalogMultiRuntimeArchivesAndNodeFill(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. AllRuntimeArchives defensive copy & legacy fallback.
		nRT := rapid.IntRange(0, 4).Draw(rt, "nRT")
		hasLegacy := rapid.Bool().Draw(rt, "hasLegacy")
		entry := CatalogEntry{}
		if nRT > 0 {
			entry.RuntimeArchives = make([]CatalogRuntimeArchive, nRT)
			for i := 0; i < nRT; i++ {
				entry.RuntimeArchives[i] = CatalogRuntimeArchive{
					URL:    fmt.Sprintf("https://github.com/org/repo/releases/download/v1/rt-%d.tar.gz", i),
					Bytes:  int64(100 + i*50),
					SHA256: strings.Repeat(fmt.Sprintf("%x", i+1), 64)[:64],
				}
			}
		}
		if hasLegacy {
			entry.RuntimeURL = "https://github.com/org/repo/releases/download/v1/legacy.zip"
			entry.RuntimeBytes = 777
			entry.RuntimeSHA256 = strings.Repeat("e", 64)
		}

		got := entry.AllRuntimeArchives()
		switch {
		case nRT > 0:
			if len(got) != nRT {
				rt.Fatalf("AllRuntimeArchives len = %d, want %d", len(got), nRT)
			}
			// Mutate returned copy and verify original slice is untouched.
			got[0].URL = "mutated"
			if entry.RuntimeArchives[0].URL == "mutated" {
				rt.Fatalf("AllRuntimeArchives did not return a defensive copy")
			}
		case hasLegacy:
			if len(got) != 1 || got[0].URL != entry.RuntimeURL || got[0].Bytes != entry.RuntimeBytes {
				rt.Fatalf("legacy fallback mismatch: %+v", got)
			}
		default:
			if got != nil {
				rt.Fatalf("expected nil AllRuntimeArchives, got %+v", got)
			}
		}
	})

	// 2. catalogTotalBytes equals entry.Bytes + sum(max(0, rt.Bytes)) for every downloadable catalog entry.
	for _, entry := range Catalog() {
		if !entry.Downloadable() || entry.Bytes <= 0 || entry.URL == "" {
			continue
		}
		want := entry.Bytes
		for _, rtArch := range entry.AllRuntimeArchives() {
			if rtArch.Bytes > 0 {
				want += rtArch.Bytes
			}
		}
		got := catalogTotalBytes(entry.URL)
		if got == nil || *got != want {
			t.Fatalf("catalogTotalBytes(%q) = %v, want %d", entry.URL, got, want)
		}
	}

	// 3. fillNodeEngineDownload preserves every runtime artifact across all DefaultEngineCatalog builds.
	for _, fam := range DefaultEngineCatalog().Families() {
		for _, rel := range fam.Releases {
			for _, build := range rel.Builds {
				if build.Platform == "" || (!build.CanDirectDownloadOn(build.Platform) && !build.CanManagedVenvInstallOn(build.Platform)) {
					continue
				}
				plat := build.Platform
				nm := &NodeManager{
					records: map[string]NodeRecord{"node-rt": {NodeID: "node-rt", Platform: plat}},
				}
				req := NodeDownloadStartRequest{Kind: "engine", Family: fam.ID, ReleaseID: rel.ID, BuildID: build.ID}
				if err := nm.fillNodeEngineDownload("node-rt", &req); err != nil {
					t.Fatalf("fillNodeEngineDownload(%s/%s/%s/%s) failed: %+v", fam.ID, rel.ID, build.ID, plat, err)
				}
				var wantRT []EngineArtifact
				for _, art := range build.Artifacts {
					if art.Role == "runtime" && art.URL != "" {
						wantRT = append(wantRT, art)
					}
				}
				switch len(wantRT) {
				case 0:
					if req.RuntimeSourceURL != "" || len(req.RuntimeSources) != 0 {
						t.Fatalf("unexpected runtime sources for %s/%s", fam.ID, build.ID)
					}
				case 1:
					if req.RuntimeSourceURL != wantRT[0].URL || req.RuntimeExpectedSHA256 != wantRT[0].SHA256 {
						t.Fatalf("single runtime mismatch for %s/%s: got (%q,%q)", fam.ID, build.ID, req.RuntimeSourceURL, req.RuntimeExpectedSHA256)
					}
				default:
					if len(req.RuntimeSources) != len(wantRT) {
						t.Fatalf("multi-runtime count = %d, want %d for %s/%s", len(req.RuntimeSources), len(wantRT), fam.ID, build.ID)
					}
					for i, art := range wantRT {
						if req.RuntimeSources[i].SourceURL != art.URL || req.RuntimeSources[i].ExpectedSHA256 != art.SHA256 {
							t.Fatalf("multi-runtime[%d] mismatch for %s/%s", i, fam.ID, build.ID)
						}
					}
				}
			}
		}
	}
}

// TestPropPolystrataUpgradeCleanupOverlapAndDependents covers INF-SBE-155a471c-01.
func TestPropPolystrataUpgradeCleanupOverlapAndDependents(t *testing.T) {
	t.Parallel()
	t.Run("cleanup_replaced_managed_install_overlap_guard", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			root := t.TempDir()
			oldDir := filepath.Join(root, "ps-old")
			subDir := filepath.Join(oldDir, "nested")
			sibDir := filepath.Join(root, "ps-new")
			mustMkdir(t, subDir, sibDir)

			symToOld := filepath.Join(root, "ps-link")
			if err := os.Symlink(oldDir, symToOld); err != nil {
				rt.Fatalf("symlink oldDir: %v", err)
			}

			relation := rapid.SampledFrom([]string{"equal", "descendant", "ancestor", "symlink_alias", "disjoint"}).Draw(rt, "relation")
			var newInstPath string
			switch relation {
			case "equal":
				newInstPath = filepath.Join(oldDir, "installation.json")
			case "descendant":
				newInstPath = filepath.Join(subDir, "installation.json")
			case "ancestor":
				newInstPath = filepath.Join(root, "installation.json")
			case "symlink_alias":
				newInstPath = filepath.Join(symToOld, "installation.json")
			case "disjoint":
				newInstPath = filepath.Join(sibDir, "installation.json")
			}
			mustWriteFile(t, newInstPath, []byte("{}"), 0o600)

			svc := &Service{}
			canonOld, _ := canonical(oldDir)
			called := 0
			svc.cleanupReplacedManagedInstallEngine(&replacedEngineTarget{name: "old", dir: canonOld}, newInstPath, func(*replacedEngineTarget) {
				called++
			})
			wantCalled := 0
			if relation == "disjoint" {
				wantCalled = 1
			}
			if called != wantCalled {
				rt.Fatalf("cleanupReplacedManagedInstallEngine(%s) called=%d, want %d", relation, called, wantCalled)
			}
		})
	})

	t.Run("polystrata_external_dependents_shared_data_dir_vs_install_ref", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			ws := t.TempDir()
			enginesRoot := filepath.Join(ws, "engines")
			dataDir := filepath.Join(ws, "models", "polystrata-data")
			oldDir := filepath.Join(enginesRoot, "polystrata-old")
			newDir := filepath.Join(enginesRoot, "polystrata-new")
			mustMkdir(t, oldDir, newDir, dataDir)

			oldExe := filepath.Join(oldDir, "strata")
			newExe := filepath.Join(newDir, "strata")
			mustWriteFile(t, oldExe, []byte("old"), 0o755)
			mustWriteFile(t, newExe, []byte("new"), 0o755)

			sharedWeight := filepath.Join(dataDir, "shared.gguf")
			localWeight := filepath.Join(oldDir, "local.gguf")
			mustWriteFile(t, sharedWeight, []byte("shared"), 0o600)
			mustWriteFile(t, localWeight, []byte("local"), 0o600)

			oldInst := filepath.Join(oldDir, "installation.json")
			newInst := filepath.Join(newDir, "installation.json")
			mustWriteJSON(t, oldInst, map[string]any{
				"family": "polystrata", "executable": oldExe, "working_directory": oldDir, "data_dir": dataDir,
			}, 0o600)
			mustWriteJSON(t, newInst, map[string]any{
				"family": "polystrata", "executable": newExe, "working_directory": newDir, "data_dir": dataDir,
			}, 0o600)

			depMode := rapid.SampledFrom([]string{"clean_shared_data", "refs_old_install_weight"}).Draw(rt, "depMode")
			weightTarget := sharedWeight
			if depMode == "refs_old_install_weight" {
				weightTarget = localWeight
			}
			mustWriteJSON(t, filepath.Join(dataDir, "strata-model.json"), map[string]any{
				"exe":  oldExe, // surviving config may still mention oldExe while weights live in shared dataDir
				"args": []string{"--model", weightTarget},
			}, 0o600)

			u := UserSettings{WorkspaceRoot: ptr(ws), EngineInstallations: []string{oldInst, newInst}}
			known := allKnownEngineInstallations(u, enginesRoot)
			if len(known) < 2 {
				rt.Fatalf("allKnownEngineInstallations missed installs: %v", known)
			}
			canonOldInst, _ := canonical(oldInst)
			canonOldDir, _ := canonical(oldDir)
			hasDep := polystrataInstallHasExternalDependents(u, nil, enginesRoot, canonOldInst, canonOldDir, nil)
			wantDep := depMode == "refs_old_install_weight"
			if hasDep != wantDep {
				rt.Fatalf("polystrataInstallHasExternalDependents(%s) = %v, want %v", depMode, hasDep, wantDep)
			}
		})
	})
}

// TestPropMacOSEngineAssetAndVLLMWheelPrecedence covers INF-SBE-2bcdc481-02 and INF-SUI1-06ef5ab9-42.
func TestPropMacOSEngineAssetAndVLLMWheelPrecedence(t *testing.T) {
	t.Run("llama_asset_and_archive_presence", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			hasRegular := rapid.Bool().Draw(rt, "hasRegular")
			hasKleidiai := rapid.Bool().Draw(rt, "hasKleidiai")
			assets := []remoteReleaseAsset{
				{Name: "SHA256SUMS.txt", URL: "https://github.com/a/SHA256SUMS.txt"},
				{Name: "llama-b1000-xcframework.zip", URL: "https://github.com/a/xc.zip"},
				{Name: "llama-b1000-bin-ubuntu-x64.tar.gz", URL: "https://github.com/a/lin.tar.gz"},
			}
			if hasRegular {
				assets = append(assets, remoteReleaseAsset{Name: "llama-b1000-bin-macos-arm64.tar.gz", URL: "https://github.com/a/reg.tar.gz"})
			}
			if hasKleidiai {
				assets = append(assets, remoteReleaseAsset{Name: "llama-b1000-bin-macos-arm64-kleidiai.tar.gz", URL: "https://github.com/a/klei.tar.gz"})
			}
			perm := rapid.Permutation(assets).Draw(rt, "perm")

			if !hasArchiveReleaseAsset(perm) {
				rt.Fatalf("hasArchiveReleaseAsset returned false despite archive entries")
			}
			if hasArchiveReleaseAsset([]remoteReleaseAsset{{Name: "SHA256SUMS.txt"}, {Name: "notes.md"}}) {
				rt.Fatalf("hasArchiveReleaseAsset returned true for non-archives")
			}

			got, ok := matchLlamaReleaseAsset(perm, "darwin/arm64", false)
			switch {
			case hasRegular:
				if !ok || strings.Contains(strings.ToLower(got.Name), "kleidiai") {
					rt.Fatalf("expected non-kleidiai macos-arm64 archive, got (%+v, %v)", got, ok)
				}
			case hasKleidiai:
				if !ok || !strings.Contains(strings.ToLower(got.Name), "kleidiai") {
					rt.Fatalf("expected kleidiai fallback when no regular archive exists, got (%+v, %v)", got, ok)
				}
			default:
				if ok {
					rt.Fatalf("expected no darwin/arm64 match, got %+v", got)
				}
			}
		})
	})

	t.Run("darwin_vllm_tag_normalization_parity", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			// INF-SUI1-06ef5ab9-42: normalizedTagVersion(t) == normalizedTagVersion(alternateTagForm(t))
			// across leading "", "v", "V" prefixes.
			verCore := fmt.Sprintf("%d.%d.%d", rapid.IntRange(0, 3).Draw(rt, "maj"), rapid.IntRange(0, 20).Draw(rt, "min"), rapid.IntRange(0, 20).Draw(rt, "pat"))
			tagPrefix := rapid.SampledFrom([]string{"", "v", "V"}).Draw(rt, "tagPrefix")
			tag := tagPrefix + verCore
			alt := alternateTagForm(tag)
			if normalizedTagVersion(tag) != normalizedTagVersion(alt) {
				rt.Fatalf("normalizedTagVersion(%q)=%q != normalizedTagVersion(%q)=%q", tag, normalizedTagVersion(tag), alt, normalizedTagVersion(alt))
			}
			if tagPrefix != "V" && alternateTagForm(alt) != tag {
				rt.Fatalf("alternateTagForm not an involution on %q -> %q -> %q", tag, alt, alternateTagForm(alt))
			}
		})
	})

	t.Run("darwin_vllm_paired_wheel_matching", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			verCore := fmt.Sprintf("%d.%d.%d", rapid.IntRange(0, 3).Draw(rt, "maj"), rapid.IntRange(0, 20).Draw(rt, "min"), rapid.IntRange(0, 20).Draw(rt, "pat"))
			tagPrefix := rapid.SampledFrom([]string{"", "v"}).Draw(rt, "tagPrefix")
			tag := tagPrefix + verCore
			alt := alternateTagForm(tag)
			if normalizedTagVersion(tag) != normalizedTagVersion(alt) || alternateTagForm(alt) != tag {
				rt.Fatalf("tag normalization/involution failed on %q <-> %q", tag, alt)
			}

			// 2. matchMacOSVLLMWheel exact cp3X precedence over compatible abi3, rejecting incompatible abi3 (>pyMinor).
			pyMinor := rapid.SampledFrom([]string{"12", "13"}).Draw(rt, "pyMinor")
			hasExactCore := rapid.Bool().Draw(rt, "hasExactCore")
			hasCompatABI3Core := rapid.Bool().Draw(rt, "hasCompatABI3Core")
			hasExactMetal := rapid.Bool().Draw(rt, "hasExactMetal")
			hasCompatABI3Metal := rapid.Bool().Draw(rt, "hasCompatABI3Metal")
			versionsMatch := rapid.Bool().Draw(rt, "versionsMatch")

			coreAssets := []remoteReleaseAsset{
				{Name: fmt.Sprintf("vllm-%s-cp314-abi3-macosx_11_0_arm64.whl", verCore), URL: "https://github.com/too-new-abi3"},
				{Name: fmt.Sprintf("vllm-%s-cp3%s-cp3%s-manylinux_2_17_x86_64.whl", verCore, pyMinor, pyMinor), URL: "https://github.com/linux"},
			}
			if hasCompatABI3Core {
				coreAssets = append(coreAssets, remoteReleaseAsset{Name: fmt.Sprintf("vllm-%s-cp38-abi3-macosx_11_0_arm64.whl", verCore), URL: "https://github.com/core-abi3"})
			}
			if hasExactCore {
				coreAssets = append(coreAssets, remoteReleaseAsset{Name: fmt.Sprintf("vllm-%s-cp3%s-cp3%s-macosx_11_0_arm64.whl", verCore, pyMinor, pyMinor), URL: "https://github.com/core-exact"})
			}

			metalAssets := []remoteReleaseAsset{
				{Name: fmt.Sprintf("vllm_metal-%s-cp315-abi3-macosx_15_0_arm64.whl", verCore), URL: "https://github.com/metal-too-new"},
			}
			if hasCompatABI3Metal {
				metalAssets = append(metalAssets, remoteReleaseAsset{Name: fmt.Sprintf("vllm_metal-%s-cp38-abi3-macosx_15_0_arm64.whl", verCore), URL: "https://github.com/metal-abi3"})
			}
			if hasExactMetal {
				metalAssets = append(metalAssets, remoteReleaseAsset{Name: fmt.Sprintf("vllm_metal-%s-cp3%s-cp3%s-macosx_15_0_arm64.whl", verCore, pyMinor, pyMinor), URL: "https://github.com/metal-exact"})
			}

			corePerm := rapid.Permutation(coreAssets).Draw(rt, "corePerm")
			metalPerm := rapid.Permutation(metalAssets).Draw(rt, "metalPerm")

			gotCore, okCore := matchMacOSVLLMWheel(corePerm, false, pyMinor)
			switch {
			case hasExactCore:
				if !okCore || gotCore.URL != "https://github.com/core-exact" {
					rt.Fatalf("expected exact cp3%s core wheel, got (%+v, %v)", pyMinor, gotCore, okCore)
				}
			case hasCompatABI3Core:
				if !okCore || gotCore.URL != "https://github.com/core-abi3" {
					rt.Fatalf("expected abi3 core wheel fallback, got (%+v, %v)", gotCore, okCore)
				}
			default:
				if okCore {
					rt.Fatalf("unexpected core wheel match: %+v", gotCore)
				}
			}

			metalTag := alternateTagForm(tag)
			if !versionsMatch {
				metalTag = "v99.99.99"
			}
			matched, okMatched := buildMatchedDarwinVLLMRelease(
				remoteEngineRelease{Version: tag, Assets: corePerm},
				remoteEngineRelease{Version: metalTag, Assets: metalPerm},
				pyMinor,
			)
			wantMatched := versionsMatch && (hasExactCore || hasCompatABI3Core) && (hasExactMetal || hasCompatABI3Metal)
			if okMatched != wantMatched {
				rt.Fatalf("buildMatchedDarwinVLLMRelease = %v, want %v", okMatched, wantMatched)
			}
			if wantMatched && (len(matched.WheelURLs) != 2 || matched.Distribution != "GitHub") {
				rt.Fatalf("matched release invalid: %+v", matched)
			}
		})
	})
}

// TestPropPolystrataReceiptVersionAndTerminalVenvSymlinkGuard covers INF-SBE-937289a4-01.
func TestPropPolystrataReceiptVersionAndTerminalVenvSymlinkGuard(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		installDir := filepath.Join(root, "ps-install")
		resultsRoot := filepath.Join(root, "results")
		mustMkdir(t, installDir, resultsRoot)

		// 1. .inferyard-runtime.json receipt precedence over stripped BUILD.json.
		tag := fmt.Sprintf("v0.%d.%d-poly.%d",
			rapid.IntRange(2, 9).Draw(rt, "min"),
			rapid.IntRange(1, 30).Draw(rt, "pat"),
			rapid.IntRange(1, 9).Draw(rt, "poly"),
		)
		receiptMode := rapid.SampledFrom([]string{"valid", "wrong_def", "non_semver", "symlink"}).Draw(rt, "receiptMode")

		// Always write a stripped BUILD.json that would otherwise mask -poly.N.
		mustWriteJSON(t, filepath.Join(installDir, "BUILD.json"), map[string]any{"version": "0.2.20"}, 0o600)
		receiptPath := filepath.Join(installDir, ".inferyard-runtime.json")
		switch receiptMode {
		case "valid":
			mustWriteJSON(t, receiptPath, map[string]any{
				"definition": polystrataRuntimeDefinition,
				"source":     "https://github.com/simplexai-labs/PolyStrata/archive/refs/tags/" + tag + ".tar.gz",
			}, 0o600)
		case "wrong_def":
			mustWriteJSON(t, receiptPath, map[string]any{
				"definition": "wrong.v1",
				"source":     "https://github.com/simplexai-labs/PolyStrata/archive/refs/tags/" + tag + ".tar.gz",
			}, 0o600)
		case "non_semver":
			mustWriteJSON(t, receiptPath, map[string]any{
				"definition": polystrataRuntimeDefinition,
				"source":     "https://github.com/simplexai-labs/PolyStrata/archive/refs/tags/not-a-version.tar.gz",
			}, 0o600)
		case "symlink":
			realReceipt := filepath.Join(root, "ext-receipt.json")
			mustWriteJSON(t, realReceipt, map[string]any{
				"definition": polystrataRuntimeDefinition,
				"source":     "https://github.com/simplexai-labs/PolyStrata/archive/refs/tags/" + tag + ".tar.gz",
			}, 0o600)
			if err := os.Symlink(realReceipt, receiptPath); err != nil {
				rt.Fatalf("symlink receipt: %v", err)
			}
		}

		gotReceipt := readPolystrataReceiptVersion(installDir)
		instPath := filepath.Join(installDir, "installation.json")
		mustWriteJSON(t, instPath, map[string]any{
			"family": "polystrata", "working_directory": installDir, "executable": filepath.Join(installDir, "strata"),
		}, 0o600)
		gotInstVer := readInstallationVersion(instPath)

		if receiptMode == "valid" {
			if gotReceipt != tag || gotInstVer != tag {
				rt.Fatalf("valid receipt masked: receipt=%q inst=%q want=%q", gotReceipt, gotInstVer, tag)
			}
		} else if gotReceipt != "" {
			rt.Fatalf("invalid receipt (%s) unexpectedly returned %q", receiptMode, gotReceipt)
		}

		// 2. isAllowedPolystrataVenvSymlink for .venv/bin and terminal/.venv/bin.
		useTerminal := rapid.Bool().Draw(rt, "useTerminal")
		venvLinkMode := rapid.SampledFrom([]string{"valid_python", "sealed_target", "results_target", "symlink_parent"}).Draw(rt, "venvLinkMode")

		canonInstall, _ := canonical(installDir)
		pyReal := filepath.Join(root, "python3.12")
		mustWriteFile(t, pyReal, []byte("#!/bin/sh\n"), 0o755)
		sealedTarget := filepath.Join(root, "manifest.json")
		mustWriteFile(t, sealedTarget, []byte("{}"), 0o600)
		resultsPy := filepath.Join(resultsRoot, "python3.12")
		mustWriteFile(t, resultsPy, []byte("#!/bin/sh\n"), 0o755)

		venvDir := filepath.Join(canonInstall, ".venv")
		if useTerminal {
			termDir := filepath.Join(canonInstall, "terminal")
			if venvLinkMode == "symlink_parent" {
				realTerm := filepath.Join(root, "real-term")
				mustMkdir(t, filepath.Join(realTerm, ".venv", "bin"))
				mustWriteFile(t, filepath.Join(realTerm, ".venv", "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o600)
				if err := os.Symlink(realTerm, termDir); err != nil {
					rt.Fatalf("symlink terminal: %v", err)
				}
				venvDir = filepath.Join(termDir, ".venv")
			} else {
				mustMkdir(t, termDir)
				venvDir = filepath.Join(termDir, ".venv")
			}
		} else if venvLinkMode == "symlink_parent" {
			realVenv := filepath.Join(root, "real-venv")
			mustMkdir(t, filepath.Join(realVenv, "bin"))
			mustWriteFile(t, filepath.Join(realVenv, "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o600)
			if err := os.Symlink(realVenv, venvDir); err != nil {
				rt.Fatalf("symlink venv: %v", err)
			}
		}

		binDir := filepath.Join(venvDir, "bin")
		if venvLinkMode != "symlink_parent" {
			mustMkdir(t, binDir)
			mustWriteFile(t, filepath.Join(venvDir, "pyvenv.cfg"), []byte("home = /usr/bin\n"), 0o600)
		}
		linkPath := filepath.Join(binDir, "python3")
		linkTarget := pyReal
		switch venvLinkMode {
		case "sealed_target":
			linkTarget = sealedTarget
		case "results_target":
			linkTarget = resultsPy
		}
		if err := os.Symlink(linkTarget, linkPath); err != nil {
			rt.Fatalf("symlink python3: %v", err)
		}

		gotAllowed := isAllowedPolystrataVenvSymlink(canonInstall, linkPath, &resultsRoot)
		wantAllowed := venvLinkMode == "valid_python"
		if gotAllowed != wantAllowed {
			rt.Fatalf("isAllowedPolystrataVenvSymlink(term=%v mode=%s) = %v, want %v", useTerminal, venvLinkMode, gotAllowed, wantAllowed)
		}
	})
}

// TestPropCatalogDisplayNameDisambiguation covers INF-SBE-44a89bfa-01.
func TestPropCatalogDisplayNameDisambiguation(t *testing.T) {
	entries := Catalog()
	if len(entries) == 0 {
		t.Fatal("Catalog() returned empty slice")
	}

	// Exhaustive uniqueness check across all real Catalog() entries.
	type kindTitle struct {
		kind  CatalogKind
		title string
	}
	byKT := map[kindTitle][]CatalogEntry{}
	for _, e := range entries {
		kt := kindTitle{e.Kind, e.Title}
		byKT[kt] = append(byKT[kt], e)
	}
	for kt, group := range byKT {
		if len(group) <= 1 {
			continue
		}
		seenPlat := map[string]bool{}
		seenDisplay := map[string]bool{}
		for _, e := range group {
			if seenPlat[e.Platform] {
				t.Fatalf("duplicate platform %q for shared catalog title %+v", e.Platform, kt)
			}
			seenPlat[e.Platform] = true
			dn := e.DisplayName()
			if seenDisplay[dn] {
				t.Fatalf("duplicate DisplayName %q for shared catalog title %+v", dn, kt)
			}
			seenDisplay[dn] = true
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		e := rapid.SampledFrom(entries).Draw(rt, "entry")
		dn := e.DisplayName()
		label := PlatformLabel(e.Platform)
		if e.SharesTitle() {
			want := e.Title + " · " + label
			if dn != want {
				rt.Fatalf("SharesTitle=true DisplayName() = %q, want %q", dn, want)
			}
		} else if dn != e.Title {
			rt.Fatalf("SharesTitle=false DisplayName() = %q, want %q", dn, e.Title)
		}
		if label != "" && strings.Contains(dn, " · "+label+" · "+label) {
			rt.Fatalf("DisplayName() duplicated platform label: %q", dn)
		}

		// PlatformLabel formatting check over synthetic os/arch strings.
		osName := rapid.SampledFrom([]string{"darwin", "linux", "windows", "any", "freebsd"}).Draw(rt, "os")
		arch := rapid.SampledFrom([]string{"arm64", "amd64", "riscv64"}).Draw(rt, "arch")
		plat := osName + "/" + arch
		if osName == "any" {
			plat = "any"
		}
		pl := PlatformLabel(plat)
		if pl == "" {
			rt.Fatalf("PlatformLabel(%q) returned empty string", plat)
		}
		if osName == "darwin" && !strings.HasPrefix(pl, "macOS ") {
			rt.Fatalf("PlatformLabel(%q) = %q, want macOS prefix", plat, pl)
		}
		if osName != "any" && arch == "amd64" && !strings.HasSuffix(pl, " x64") {
			rt.Fatalf("PlatformLabel(%q) = %q, want x64 suffix", plat, pl)
		}
	})
}

// TestPropEngineReceiptResolutionAndCandidateArgs covers INF-SBE-8f7f10fe-01.
func TestPropEngineReceiptResolutionAndCandidateArgs(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		binDir := filepath.Join(root, "engine", "bin")
		mustMkdir(t, binDir)
		engBin := filepath.Join(binDir, "llama-server")
		mustWriteFile(t, engBin, []byte("bin"), 0o755)

		siblingMode := rapid.SampledFrom([]string{"absent", "file", "dir"}).Draw(rt, "siblingMode")
		parentMode := rapid.SampledFrom([]string{"absent", "file", "dir"}).Draw(rt, "parentMode")
		sibPath := filepath.Join(binDir, "runtime-receipt.json")
		parPath := filepath.Join(filepath.Dir(binDir), "runtime-receipt.json")

		switch siblingMode {
		case "file":
			mustWriteFile(t, sibPath, []byte(`{}`), 0o600)
		case "dir":
			mustMkdir(t, sibPath)
		}
		switch parentMode {
		case "file":
			mustWriteFile(t, parPath, []byte(`{}`), 0o600)
		case "dir":
			mustMkdir(t, parPath)
		}

		gotReceipt := engineReceipt(engBin)
		switch {
		case siblingMode == "file":
			want, _ := canonical(sibPath)
			if gotReceipt != want {
				rt.Fatalf("expected sibling receipt %q, got %q", want, gotReceipt)
			}
		case parentMode == "file":
			want, _ := canonical(parPath)
			if gotReceipt != want {
				rt.Fatalf("expected parent receipt %q, got %q", want, gotReceipt)
			}
		default:
			if gotReceipt != "" {
				rt.Fatalf("expected empty receipt, got %q", gotReceipt)
			}
		}

		// candidateEngineArgs platform flag switching & opposite-flag stripping.
		platform := rapid.SampledFrom([]string{"windows", "darwin", "linux"}).Draw(rt, "platform")
		hasReceipt := rapid.Bool().Draw(rt, "hasReceipt")
		ws := filepath.Join(root, "ws")
		candDir := filepath.Join(ws, "engines", "cand-eng")
		mustMkdir(t, candDir)
		candBin := filepath.Join(candDir, "llama-server")
		mustWriteFile(t, candBin, []byte("#!/bin/sh\n"), 0o755)
		if hasReceipt {
			mustWriteFile(t, filepath.Join(candDir, "runtime-receipt.json"), []byte(`{"mode":"cpu"}`), 0o600)
		}
		svc := &Service{
			Bus:           NewEventBus(),
			settings:      UserSettings{WorkspaceRoot: ptr(ws)},
			registryRootsFn: func(w string) []string { return []string{filepath.Join(w, "engines")} },
		}
		reg := svc.registry()
		if len(reg.engines) != 1 {
			rt.Fatalf("expected 1 engine in registry, got %d", len(reg.engines))
		}
		engName := reg.engines[0].engine.Name
		inArgs := []string{"--other", "val", "--engine", "/old/bin", "--runtime-receipt", "/old/receipt.json", "--extra", "1"}

		outArgs, apiErr := svc.candidateEngineArgs(inArgs, engName, platform)
		if platform == "windows" && !hasReceipt {
			if apiErr == nil || apiErr.Code != "runtime_receipt_missing" {
				rt.Fatalf("windows without receipt returned (%v, %+v), want runtime_receipt_missing", outArgs, apiErr)
			}
			return
		}
		if apiErr != nil {
			rt.Fatalf("candidateEngineArgs(%s, hasReceipt=%v) unexpected err: %+v", platform, hasReceipt, apiErr)
		}
		if platform == "windows" {
			if slices.Contains(outArgs, "--engine") || !slices.Contains(outArgs, "--runtime-receipt") {
				rt.Fatalf("windows args invalid: %v", outArgs)
			}
		} else {
			if slices.Contains(outArgs, "--runtime-receipt") || !slices.Contains(outArgs, "--engine") {
				rt.Fatalf("unix args invalid: %v", outArgs)
			}
		}
	})
}

// TestPropEngineCheckKeySymlinkLibsAndReceiptChanges covers INF-SBE-8f7f10fe-02.
func TestPropEngineCheckKeySymlinkLibsAndReceiptChanges(t *testing.T) {
	libExt := map[string]string{"windows": ".dll", "linux": ".so"}[runtime.GOOS]
	if libExt == "" {
		libExt = ".dylib"
	}

	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		engDir := filepath.Join(root, "eng")
		mustMkdir(t, engDir)
		engBin := filepath.Join(engDir, "llama-server")
		mustWriteFile(t, engBin, []byte("bin"), 0o755)
		modTime := time.Date(2026, 10, 15, 0, 0, 0, 0, time.UTC)
		receiptPath := filepath.Join(engDir, "runtime-receipt.json")

		// Determinism on unchanged directory.
		fp0 := libraryFingerprint(engBin)
		if fp0 != libraryFingerprint(engBin) {
			rt.Fatalf("libraryFingerprint non-deterministic on unchanged dir")
		}

		// Adding a symlinked shared library changes libraryFingerprint.
		targetA := filepath.Join(root, "liba-real"+libExt)
		targetB := filepath.Join(root, "libb-real"+libExt)
		mustWriteFile(t, targetA, []byte("libA-content"), 0o600)
		mustWriteFile(t, targetB, []byte("libB-different-size"), 0o600)
		symLib := filepath.Join(engDir, "libggml"+libExt)
		if err := os.Symlink(targetA, symLib); err != nil {
			rt.Fatalf("symlink lib: %v", err)
		}
		fp1 := libraryFingerprint(engBin)
		if fp1 == fp0 {
			rt.Fatalf("adding symlinked shared library did not change libraryFingerprint")
		}

		// Retargeting the symlink changes libraryFingerprint.
		_ = os.Remove(symLib)
		if err := os.Symlink(targetB, symLib); err != nil {
			rt.Fatalf("retarget symlink lib: %v", err)
		}
		fp2 := libraryFingerprint(engBin)
		if fp2 == fp1 {
			rt.Fatalf("retargeting symlinked shared library did not change libraryFingerprint")
		}

		// Mutating target size changes libraryFingerprint.
		extra := rapid.SliceOfN(rapid.Byte(), 5, 32).Draw(rt, "extra")
		mustWriteFile(t, targetB, append([]byte("libB-different-size"), extra...), 0o600)
		fp3 := libraryFingerprint(engBin)
		if fp3 == fp2 {
			rt.Fatalf("mutating symlink target size did not change libraryFingerprint")
		}

		// Making the symlink dangling changes libraryFingerprint.
		_ = os.Remove(targetB)
		fp4 := libraryFingerprint(engBin)
		if fp4 == fp3 {
			rt.Fatalf("dangling symlink did not change libraryFingerprint")
		}

		// engineCheckKey sensitivity to receipt missing -> present -> mutated.
		kMissing := engineCheckKey(engBin, receiptPath, modTime)
		mustWriteFile(t, receiptPath, []byte(`{"mode":"cpu"}`), 0o600)
		kPresent := engineCheckKey(engBin, receiptPath, modTime)
		mustWriteFile(t, receiptPath, []byte(`{"mode":"cuda","extra":true}`), 0o600)
		kMutated := engineCheckKey(engBin, receiptPath, modTime)

		if kMissing == kPresent || kPresent == kMutated || kMissing == kMutated {
			rt.Fatalf("engineCheckKey failed to distinguish receipt states:\nmissing=%s\npresent=%s\nmutated=%s",
				kMissing, kPresent, kMutated)
		}
	})
}
