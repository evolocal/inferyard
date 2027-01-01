package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type propUERoundTripFunc func(*http.Request) (*http.Response, error)

func (f propUERoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func propUEMkdir(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func propUEWriteJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, path, raw, 0o600)
}

func TestPropEngineUpdateLoadCacheOnceConcurrent(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		nEntries := rapid.IntRange(1, 8).Draw(rt, "nEntries")
		nWaiters := rapid.IntRange(2, 16).Draw(rt, "nWaiters")

		cachePath := filepath.Join(t.TempDir(), "engine-updates.json")
		doc := engineUpdateCacheDoc{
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
		propUEWriteJSON(t, cachePath, doc)

		mgr := &engineUpdateManager{
			opts:   EngineUpdateOptions{CachePath: cachePath, AllowUnverifiedUpstream: true},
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

func TestPropEngineUpdateGitHubRedirectsAndTagEscaping(t *testing.T) {
	schemes := []string{"https", "http", "ftp"}
	hosts := []string{"updates.evolocal.ai", "127.0.0.1", "localhost", "evil.example"}
	specialTags := []string{"0.1.0+build.1", "0.2.3+cu124", "0.1.0-rc.1+meta", "0.5.0+abc-9"}

	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom(schemes).Draw(rt, "scheme")
		host := rapid.SampledFrom(hosts).Draw(rt, "host")
		allowInsecure := rapid.Bool().Draw(rt, "allowInsecure")
		hops := rapid.IntRange(1, 12).Draw(rt, "hops")
		tag := rapid.SampledFrom(specialTags).Draw(rt, "tag")

		mgr := &engineUpdateManager{
			opts: EngineUpdateOptions{
				GitHubAPIBase:     "https://api.github.com",
				Platform:          "darwin/arm64",
				AllowInsecureHTTP: allowInsecure,
			},
			remote: map[string]remoteEngineRelease{},
		}

		hopCount := 0
		redirClient := &http.Client{
			Transport: propUERoundTripFunc(func(req *http.Request) (*http.Response, error) {
				hopCount++
				if hopCount <= hops {
					loc := fmt.Sprintf("%s://%s/feed/step-%d.json", scheme, host, hopCount)
					return &http.Response{
						StatusCode: http.StatusFound,
						Header:     http.Header{"Location": []string{loc}},
						Body:       io.NopCloser(strings.NewReader("")),
						Request:    req,
					}, nil
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"ETag": []string{`"v1"`}},
					Body:       io.NopCloser(strings.NewReader(`{"ok":true}`)),
					Request:    req,
				}, nil
			}),
		}

		isLoopback := host == "127.0.0.1" || host == "localhost"
		wantRedirectOK := (scheme == "https" || (allowInsecure && scheme == "http" && isLoopback)) && hops <= 9
		status, _, _, redirErr := mgr.httpGetVerifiedFeed(context.Background(), redirClient, "https://updates.evolocal.ai/engines.json", "")
		if wantRedirectOK {
			if redirErr != nil || status != http.StatusOK {
				rt.Fatalf("expected valid redirect (scheme=%s host=%s insecure=%v hops=%d) to succeed, got status=%d err=%v",
					scheme, host, allowInsecure, hops, status, redirErr)
			}
		} else if redirErr == nil {
			rt.Fatalf("httpGetVerifiedFeed accepted disallowed redirect (scheme=%s host=%s insecure=%v hops=%d)",
				scheme, host, allowInsecure, hops)
		}

		var tagReqEscapedPath string
		tagClient := &http.Client{
			Transport: propUERoundTripFunc(func(req *http.Request) (*http.Response, error) {
				switch {
				case strings.HasSuffix(req.URL.Path, "/vllm-project/vllm/releases/latest"):
					body, _ := json.Marshal(githubReleasePayload{TagName: "v9.9.9"})
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
				case strings.Contains(req.URL.Path, "/releases/latest"):
					body, _ := json.Marshal(githubReleasePayload{TagName: "v" + tag})
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
				case strings.Contains(req.URL.Path, "/releases/tags/"):
					if tagReqEscapedPath == "" {
						tagReqEscapedPath = req.URL.EscapedPath()
					}
					return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
				default:
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("[]")), Request: req}, nil
				}
			}),
		}
		_, _ = mgr.fetchUpstreamRelease(context.Background(), tagClient, engineCheckUpstreamTarget{
			key: "vllm:darwin/arm64:py312", family: "vllm", platform: "darwin/arm64", pyMinor: "12",
		})
		wantEsc := "/repos/vllm-project/vllm/releases/tags/" + url.PathEscape("v"+tag)
		if tagReqEscapedPath != wantEsc {
			rt.Fatalf("tag fetch escaped path = %q, want %q", tagReqEscapedPath, wantEsc)
		}
	})
}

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

		allowedHosts := make(map[string]bool, len(defaultTrustedUpdateHosts)+3)
		for k, v := range defaultTrustedUpdateHosts {
			allowedHosts[k] = v
		}
		allowedHosts["127.0.0.1"] = true
		allowedHosts["::1"] = true
		allowedHosts["localhost"] = true

		um := &updateManager{
			opts:         UpdateOptions{AllowInsecureHTTP: allowInsecure},
			allowedHosts: allowedHosts,
		}

		got := um.validateURL(rawURL)
		bareHost := strings.Trim(host, "[]")
		isLoopback := bareHost == "127.0.0.1" || bareHost == "localhost" || bareHost == "::1"
		inAllowlist := allowedHosts[strings.ToLower(bareHost)]
		schemeOK := scheme == "https" || (scheme == "http" && allowInsecure && isLoopback)
		want := !withBadChar && !withUserInfo && inAllowlist && schemeOK
		if got != want {
			rt.Fatalf("validateURL(%q, allowInsecure=%v) = %v, want %v", rawURL, allowInsecure, got, want)
		}

		if !withBadChar && !withUserInfo && scheme == "http" {
			autoMgr := newUpdateManager(nil, UpdateOptions{APIURL: rawURL})
			if autoMgr.opts.AllowInsecureHTTP != isLoopback {
				rt.Fatalf("newUpdateManager(%q).AllowInsecureHTTP = %v, want %v", rawURL, autoMgr.opts.AllowInsecureHTTP, isLoopback)
			}
		}
	})
}

func TestPropStudioDownloadUpdateSHA256SumsAndBodyLimit(t *testing.T) {
	t.Run("sha256sums_conflict_detection", func(t *testing.T) {
		targetName := "inferyard-studio-v1.2.3-darwin-arm64.dmg"
		payload := []byte("valid-update-binary-v1.2.3")
		goodSum := sha256.Sum256(payload)
		goodHex := hex.EncodeToString(goodSum[:])
		altHex := strings.Repeat("b", 64)
		if strings.EqualFold(goodHex, altHex) {
			altHex = strings.Repeat("c", 64)
		}

		var sumsBody atomic.Value
		sumsBody.Store("")
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/SHA256SUMS":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(sumsBody.Load().(string)))
			case "/asset":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(payload)
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		rapid.Check(t, func(rt *rapid.T) {
			numTargetEntries := rapid.IntRange(0, 4).Draw(rt, "numTarget")
			conflict := numTargetEntries >= 2 && rapid.Bool().Draw(rt, "conflict")
			upperFirst := rapid.Bool().Draw(rt, "upperFirst")

			firstHex := goodHex
			if upperFirst {
				firstHex = strings.ToUpper(firstHex)
			}
			lines := []string{
				"",
				"# comment line",
				strings.Repeat("d", 64) + "  other-file.zip",
				"not-a-valid-hex  " + targetName,
			}
			for i := 0; i < numTargetEntries; i++ {
				digest := firstHex
				if conflict && i == numTargetEntries-1 {
					digest = altHex
				}
				prefix := rapid.SampledFrom([]string{"", "*", "./", "*./"}).Draw(rt, fmt.Sprintf("pref_%d", i))
				sep := rapid.SampledFrom([]string{" ", "  ", "\t"}).Draw(rt, fmt.Sprintf("sep_%d", i))
				lines = append(lines, digest+sep+prefix+targetName)
			}
			perm := rapid.Permutation(lines).Draw(rt, "perm")
			sumsBody.Store(strings.Join(perm, "\n"))

			um := newUpdateManager(nil, UpdateOptions{
				APIURL:            srv.URL + "/latest.json",
				StagingRoot:       t.TempDir(),
				AllowInsecureHTTP: true,
				HTTPClient:        srv.Client(),
			})
			um.state.State = UpdateAvailable
			um.state.Release = &UpdateRelease{
				Version:      "1.2.3",
				AssetName:    targetName,
				AssetURL:     srv.URL + "/asset",
				ChecksumsURL: srv.URL + "/SHA256SUMS",
			}

			st, err := um.downloadUpdateWithSeq(context.Background(), true, 0)
			wantOK := numTargetEntries >= 1 && !conflict
			if wantOK {
				if err != nil || st.State != UpdateReadyToApply || um.stagedSHA256 != goodHex {
					rt.Fatalf("valid SHA256SUMS (n=%d) failed: state=%s sha=%q err=%v", numTargetEntries, st.State, um.stagedSHA256, err)
				}
			} else if err == nil || st.ErrorCode != "update_checksum_missing" {
				rt.Fatalf("invalid/conflicting SHA256SUMS (n=%d conflict=%v) accepted: state=%s code=%q err=%v",
					numTargetEntries, conflict, st.State, st.ErrorCode, err)
			}
		})
	})

	t.Run("download_update_checksum_rejects_over_1mib", func(t *testing.T) {
		const oneMiB = 1 << 20
		targetName := "inferyard-studio-v1.0.0-linux-amd64.tar.gz"
		payload := []byte("ok-binary")
		validSum := sha256.Sum256(payload)
		validHex := hex.EncodeToString(validSum[:])
		var serveBytes atomic.Int64

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/asset" {
				_, _ = w.Write(payload)
				return
			}
			sz := serveBytes.Load()
			line := validHex + "  " + targetName + "\n"
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(line))
			rem := sz - int64(len(line))
			if rem > 0 {
				_, _ = w.Write(bytes.Repeat([]byte("#"), int(rem)))
			}
		}))
		defer srv.Close()

		rapid.Check(t, func(rt *rapid.T) {
			over := rapid.Bool().Draw(rt, "overLimit")
			var sz int64
			if over {
				sz = int64(oneMiB) + int64(rapid.IntRange(1, 4096).Draw(rt, "extra"))
			} else {
				sz = int64(rapid.IntRange(200, 4096).Draw(rt, "under"))
			}
			serveBytes.Store(sz)

			um := newUpdateManager(nil, UpdateOptions{
				APIURL:            srv.URL + "/latest.json",
				StagingRoot:       t.TempDir(),
				AllowInsecureHTTP: true,
				HTTPClient:        srv.Client(),
			})
			um.state.State = UpdateAvailable
			um.state.Release = &UpdateRelease{
				Version:      "1.0.0",
				AssetName:    targetName,
				AssetURL:     srv.URL + "/asset",
				ChecksumsURL: srv.URL + "/SHA256SUMS",
			}

			st, err := um.downloadUpdateWithSeq(context.Background(), true, 0)
			if over {
				if err == nil || st.ErrorCode != "update_verify_failed" {
					rt.Fatalf("expected >1MiB SHA256SUMS (%d bytes) rejected with update_verify_failed, got state=%s code=%q err=%v", sz, st.State, st.ErrorCode, err)
				}
			} else if err != nil || st.State != UpdateReadyToApply || um.stagedSHA256 != validHex {
				rt.Fatalf("valid SHA256SUMS (%d bytes) failed: state=%s sha=%q err=%v", sz, st.State, um.stagedSHA256, err)
			}
		})
	})
}
