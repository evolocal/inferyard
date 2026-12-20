package core

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"inferyard/internal/evidence"
	"inferyard/studio/internal/localnode"
)

func TestW4EParseSHA256SumsAndOverflow(t *testing.T) {
	sumA := strings.Repeat("a", 64)
	sumB := strings.Repeat("b", 64)
	if _, ok := parseSHA256Sums(sumA+"  app.bin\n"+sumB+"  ./app.bin\n", "app.bin"); ok {
		t.Fatal("expected conflicting duplicate SHA256SUMS entries rejected")
	}
	if got, ok := parseSHA256Sums(sumA+"  app.bin\n"+sumA+"  *./app.bin\n", "app.bin"); !ok || got != sumA {
		t.Fatalf("expected identical duplicate SHA256SUMS entries accepted, got (%q, %v)", got, ok)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(strings.Repeat("x", (1<<20)+16)))
	}))
	defer srv.Close()

	s := newLinuxUpdateSvc(t, srv.URL+"/latest")
	_, err := s.updater.fetchExpectedChecksumFromURL(context.Background(), srv.Client(), srv.URL+"/SHA256SUMS", "app.bin", "1.0.0")
	if err == nil || !strings.Contains(err.Error(), "verify") {
		var ce *updateCheckError
		if !errors.As(err, &ce) || ce.code != "update_verify_failed" {
			t.Fatalf("expected update_verify_failed on oversized SHA256SUMS, got %v", err)
		}
	}
}

func TestW4EUpdateURLPolicyFallbackBudgetAndStickyChecksum(t *testing.T) {
	if validateUpdateURL("http://updates.evolocal.ai/latest.json", true) {
		t.Fatal("non-loopback HTTP must be rejected even when allowInsecureHTTP is true")
	}
	if validateUpdateURL("https://evil.example.com/latest.json", true) {
		t.Fatal("untrusted HTTPS host must be rejected")
	}
	if validateUpdateURL("http://[::1]:8080/latest.json", true) {
		t.Fatal("unconfigured loopback host must be rejected by default allowlist")
	}
	if !isLoopbackUpdateURL("http://[::1]:18080/latest.json") {
		t.Fatal("expected IPv6 loopback URL recognized")
	}
	if !newUpdateManager(nil, UpdateOptions{APIURL: "http://[::1]:8080/latest.json"}).validateURL("http://[::1]:8080/latest.json") {
		t.Fatal("configured loopback IPv6 HTTP should be allowed")
	}

	// Untrusted explicit fallback host must be rejected even on default manifest.
	assetName := "inferyard-studio-v0.10.0-linux-amd64.tar.gz"
	mgr := newUpdateManager(nil, UpdateOptions{APIURL: defaultUpdateAPIURL})
	if got := mgr.resolveFallbackDownloadURL(defaultUpdateAPIURL, "v0.10.0", assetName, "https://github.com/evolocal/inferyard/releases/download/v0.10.0/"+assetName, "https://evil.example.com/"+assetName); got != "" {
		t.Fatalf("expected untrusted fallback host rejected, got %q", got)
	}

	// Primary timeout must leave an independent timeout budget for fallback.
	var fbHit atomic.Bool
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/primary":
			select {
			case <-r.Context().Done():
			case <-time.After(2 * time.Second):
			}
		case "/fallback":
			fbHit.Store(true)
			_ = json.NewEncoder(w).Encode(githubReleasePayload{
				TagName: "v0.10.0",
				HTMLURL: srv.URL + "/releases/v0.10.0",
				Assets: []githubReleaseAsset{
					{Name: assetName, BrowserDownloadURL: srv.URL + "/asset", Size: 10},
					{Name: "SHA256SUMS", BrowserDownloadURL: srv.URL + "/SHA256SUMS", Size: 64},
				},
			})
		}
	}))
	defer srv.Close()

	s := newLinuxUpdateSvc(t, srv.URL+"/primary", func(o *UpdateOptions) {
		o.FallbackAPIURL = srv.URL + "/fallback"
		o.CheckTimeout = 120 * time.Millisecond
		o.DisableAutoDownload = true
	})
	st, err := s.CheckForUpdate(context.Background())
	if err != nil || !fbHit.Load() || st.Release == nil || st.Release.Version != "0.10.0" {
		t.Fatalf("expected fallback to succeed with independent timeout, hit=%v st=%+v err=%v", fbHit.Load(), st, err)
	}

	// Sticky checksumsFromFallback: transient refresh failure must keep it false; success sets it true.
	var attempts atomic.Int32
	goodSum := sha256Hex([]byte("ok"))
	sumSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte(goodSum + "  " + assetName + "\n"))
	}))
	defer sumSrv.Close()

	s2 := newLinuxUpdateSvc(t, sumSrv.URL+"/latest", func(o *UpdateOptions) {
		o.DisableAutoDownload = true
	})
	sess := updateDownloadSession{
		opCtx:      context.Background(),
		currentVer: "0.9.9",
		rel: UpdateRelease{
			AssetName:            assetName,
			ChecksumsURL:         sumSrv.URL + "/primary/SHA256SUMS",
			FallbackChecksumsURL: sumSrv.URL + "/fallback/SHA256SUMS",
		},
	}
	fromFallback := false
	gotHex, changed, cancelErr := s2.updater.refreshFallbackChecksum(sess, "", "stale", "test-1", &fromFallback)
	if cancelErr != nil || changed || gotHex != "stale" || fromFallback {
		t.Fatalf("transient refresh failure must not flip fromFallback: hex=%q changed=%v err=%v fromFB=%v", gotHex, changed, cancelErr, fromFallback)
	}
	gotHex, changed, cancelErr = s2.updater.refreshFallbackChecksum(sess, "", "stale", "test-2", &fromFallback)
	if cancelErr != nil || !changed || gotHex != goodSum || !fromFallback {
		t.Fatalf("successful refresh should update checksum and flip fromFallback: hex=%q changed=%v err=%v fromFB=%v", gotHex, changed, cancelErr, fromFallback)
	}
}

func TestW4EEngineUpdateRedirectsAndCacheLoadSerialization(t *testing.T) {
	// Downgrade redirects to http:// must be rejected.
	var m engineUpdateManager
	httpDowngrade := &http.Client{
		Transport: updateEnvRoundTripper(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"http://github.com/org/repo/releases/tag/v1.0.0"}},
				Body:       http.NoBody,
			}, nil
		}),
	}
	if _, _, err := m.resolveGitHubLatestTagViaWeb(context.Background(), httpDowngrade, "org/repo"); err == nil {
		t.Fatal("expected http downgrade rejected in resolveGitHubLatestTagViaWeb")
	}
	httpAssetDowngrade := &http.Client{
		Transport: updateEnvRoundTripper(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"http://objects.githubusercontent.com/file.tar.gz"}},
				Body:       http.NoBody,
			}, nil
		}),
	}
	if _, ok := probeGitHubReleaseAssetHEAD(context.Background(), httpAssetDowngrade, "https://github.com/org/repo/releases/download/v1.0.0/file.tar.gz"); ok {
		t.Fatal("expected http downgrade rejected in probeGitHubReleaseAssetHEAD")
	}

	// fallbackGitHubReleaseViaWeb must URL-escape tags.
	var seenProbeURL atomic.Value
	escapeClient := &http.Client{
		Transport: updateEnvRoundTripper(func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/releases/latest") {
				return &http.Response{
					StatusCode: http.StatusFound,
					Header:     http.Header{"Location": []string{"https://github.com/ggml-org/llama.cpp/releases/tag/v1 2"}},
					Body:       http.NoBody,
				}, nil
			}
			seenProbeURL.Store(req.URL.RawPath)
			if seenProbeURL.Load() == "" {
				seenProbeURL.Store(req.URL.String())
			}
			return &http.Response{StatusCode: http.StatusNotFound, Header: make(http.Header), Body: http.NoBody}, nil
		}),
	}
	rel, err := m.fallbackGitHubReleaseViaWeb(context.Background(), escapeClient, githubReleaseTarget{
		key: "k", family: "llama-cpp", repo: "ggml-org/llama.cpp", platform: "darwin/arm64",
	})
	if err != nil {
		t.Fatalf("fallbackGitHubReleaseViaWeb error: %v", err)
	}
	if !strings.Contains(rel.ReleaseURL, "v1%202") {
		t.Fatalf("expected escaped ReleaseURL, got %q", rel.ReleaseURL)
	}
	if got, _ := seenProbeURL.Load().(string); !strings.Contains(got, "v1%202") {
		t.Fatalf("expected escaped tag in HEAD probe URL, got %q", got)
	}

	// Concurrent loadCacheOnce callers must all see the loaded cache entry.
	cacheFile := filepath.Join(t.TempDir(), "engine-update-cache.json")
	doc := engineUpdateDiskCache{
		Version: 1,
		Entries: map[string]remoteEngineRelease{
			"llama-cpp": {Key: "llama-cpp", Family: "llama-cpp", Version: "b9000", FetchedAt: time.Now()},
		},
	}
	raw, _ := json.Marshal(doc)
	mustWriteFile(t, cacheFile, raw, 0o600)
	mgr := &engineUpdateManager{
		opts:   EngineUpdateOptions{CachePath: cacheFile},
		remote: map[string]remoteEngineRelease{},
	}
	var wg sync.WaitGroup
	errs := make(chan string, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			mgr.loadCacheOnce()
			mgr.mu.Lock()
			_, ok := mgr.remote["llama-cpp"]
			mgr.mu.Unlock()
			if !ok {
				errs <- "loadCacheOnce returned before cache entry was visible"
			}
		}()
	}
	wg.Wait()
	close(errs)
	for msg := range errs {
		t.Fatal(msg)
	}
}

func TestW4EMergeLocalOwnedServicesPreservesRichMetadata(t *testing.T) {
	existing := []EngineState{{
		ServiceID:   "svc-1",
		Endpoint:    "http://127.0.0.1:8080",
		Port:        8080,
		Model:       "/models/qwen.gguf",
		ServedModel: "qwen",
		State:       "running",
	}}
	owned := []localnode.ServiceRecord{{
		ServiceID: "svc-1",
		State:     localnode.ServiceStateRunning,
		PID:       1234,
		Cmd:       "/usr/bin/llama-server",
	}}
	merged := mergeLocalOwnedServices(existing, owned)
	if len(merged) != 1 {
		t.Fatalf("expected 1 merged service, got %d", len(merged))
	}
	got := merged[0]
	if got.Pid != 1234 || got.Endpoint != "http://127.0.0.1:8080" || got.Port != 8080 || got.Model != "/models/qwen.gguf" || got.ServedModel != "qwen" {
		t.Fatalf("rich metadata not preserved: %+v", got)
	}
}

func TestW4ECleanRemoteReportCacheValidatesTargetAndLock(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	svc := newRestartableTestService(t, filepath.Join(base, "settings.json"), filepath.Join(base, "host.json"), ws)
	root, apiErr := svc.remoteReportsRoot()
	mustAPI(t, apiErr)
	outside := filepath.Join(base, "outside")
	mustMkdir(t, root, outside)
	requireSymlink(t, outside, filepath.Join(root, "node-a"))

	// Closing service must reject before touching anything.
	svc.mu.Lock()
	svc.closing = true
	svc.mu.Unlock()
	if _, err := svc.CleanRemoteReportCache("node-a"); err == nil || err.Code != "service_closing" {
		t.Fatalf("expected service_closing, got %+v", err)
	}
	svc.mu.Lock()
	svc.closing = false
	svc.mu.Unlock()

	if _, err := svc.CleanRemoteReportCache("node-a"); err == nil || err.Code != "io_error" {
		t.Fatalf("expected io_error for symlink target, got %+v", err)
	}
	mustExist(t, outside)
}

func TestW4EAggregateUTF8DedupAndTotalFloor(t *testing.T) {
	raw := []byte(`{"documents":{"selection":{"payload":{"case_ids":["c1","c1","c2"]}}}}`)
	a := newAggregate(raw)
	if a.Progress.Total == nil || *a.Progress.Total != 2 || len(a.Progress.Cases) != 2 {
		t.Fatalf("expected deduplicated selection of 2 cases, got total=%v len=%d", a.Progress.Total, len(a.Progress.Cases))
	}
	prefix := strings.Repeat("a", maxLiveCaseResponseBytes-2)
	multibyte := "中" // 3 bytes in UTF-8
	a.events([]evidence.Record{
		{Seq: 1, EventType: "request_started", Raw: []byte(`{"request_id":"r1","data":{"case_id":"c1"}}`)},
		{Seq: 2, EventType: "content", Raw: []byte(`{"request_id":"r1","data":{"text":"` + prefix + `"}}`)},
		{Seq: 3, EventType: "content", Raw: []byte(`{"request_id":"r1","data":{"text":"` + multibyte + `"}}`)},
		{Seq: 4, EventType: "request_started", Raw: []byte(`{"request_id":"r2","data":{"case_id":"c2"}}`)},
		{Seq: 5, EventType: "request_finished", Raw: []byte(`{"request_id":"r2","data":{"execution_state":"completed"}}`)},
		{Seq: 6, EventType: "request_started", Raw: []byte(`{"request_id":"r3","data":{"case_id":"c3"}}`)},
		{Seq: 7, EventType: "request_finished", Raw: []byte(`{"request_id":"r3","data":{"execution_state":"completed"}}`)},
		{Seq: 8, EventType: "request_finished", Raw: []byte(`{"request_id":"r1","data":{"execution_state":"completed"}}`)},
	})
	resp := a.Progress.Cases[0].Response
	if resp == nil || !utf8.ValidString(*resp) {
		t.Fatalf("expected valid UTF-8 streaming content, got %v", resp)
	}
	if a.Progress.Total == nil || *a.Progress.Total < a.Progress.Done || a.Progress.Done != 3 {
		t.Fatalf("expected Total >= Done (3), got total=%v done=%d", a.Progress.Total, a.Progress.Done)
	}
}

func TestW4EStrataOutputAndProgressMergeGuards(t *testing.T) {
	s := newNoCLIW3aService(t, t.TempDir())
	_, root, apiErr := s.prepareDownloadEnv(ManagedStrataInstallMode)
	mustAPI(t, apiErr)
	prevDir := filepath.Join(root, "strata-prev")
	mustMkdir(t, prevDir)
	mustWriteFile(t, filepath.Join(prevDir, "runtime.zip.part"), []byte("partial"), 0o600)

	s.mu.Lock()
	outName, outDir, resume, outErr := s.resolveStrataOutputLocked(root, StrataSetupRequest{DisplayVersion: "1.0.0"}, &downloadRetrySpec{
		prevOutName: "strata-prev",
		prevOutDir:  prevDir,
	})
	s.mu.Unlock()
	mustAPI(t, outErr)
	if !resume || outName != "strata-prev" || outDir != prevDir {
		t.Fatalf("expected resume reusing strata-prev, got name=%q dir=%q resume=%v", outName, outDir, resume)
	}

	s.mu.Lock()
	_, _, resumeMismatch, _ := s.resolveStrataOutputLocked(root, StrataSetupRequest{DisplayVersion: "1.0.0"}, &downloadRetrySpec{
		prevOutName: "other-name",
		prevOutDir:  prevDir,
	})
	s.mu.Unlock()
	if resumeMismatch {
		t.Fatal("mismatched prevOutName must not resume prevDir")
	}

	// Non-downloading entry must ignore progress updates.
	d := &downloadEntry{Task: DownloadTask{TaskId: "t1", State: "done", DownloadedBytes: 100}}
	bytes200 := int64(200)
	s.applyTransferProgress(d, transferProgressLine{Stage: "downloading", DownloadedBytes: &bytes200})
	if d.Task.DownloadedBytes != 100 || d.Task.Stage != "" {
		t.Fatalf("terminal download mutated by late progress: %+v", d.Task)
	}
}

func TestW4EReceiptCacheStampsPreReadGeneration(t *testing.T) {
	dir := t.TempDir()
	gen := manifestCacheGen.Load()
	entry := cachedManagedReceipt{manifestGen: gen}
	manifestCacheGen.Add(1)
	if managedReceiptCacheMatches(entry, "", dir, manifestCacheGen.Load()) {
		t.Fatal("expected pre-read generation mismatch to invalidate cached receipt")
	}
}
