package provisioning

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var testRangeHeaderRE = regexp.MustCompile(`^bytes=(\d+)-(\d*)$`)

func distinctPayload(size int) []byte {
	b := make([]byte, size)
	for i := range b {
		b[i] = byte(((i * 31) ^ (i >> 8) ^ ((i >> 15) * 13) ^ 0x5A) & 0xFF)
	}
	return b
}

func testSHA256(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func parseTestRange(raw string, total int) (int, int, bool) {
	m := testRangeHeaderRE.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) != 3 {
		return 0, 0, false
	}
	start, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, 0, false
	}
	end := total - 1
	if m[2] != "" {
		e, err := strconv.Atoi(m[2])
		if err != nil {
			return 0, 0, false
		}
		end = min(e, total-1)
	}
	return start, end, true
}

func writeRangeChunk(w http.ResponseWriter, payload []byte, start, end int, etag string) {
	chunk := payload[start : end+1]
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
	w.Header().Set("Content-Length", strconv.Itoa(len(chunk)))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(chunk)
}

func TestParallelRangeTransfer10MiBAndOutOfOrder(t *testing.T) {
	// >= 10 MiB payload exercises default 4 MiB x 6 sliding-window Range concurrency.
	payload := distinctPayload(10*1024*1024 + 131072)
	wantSHA := testSHA256(payload)
	var rangeCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end, ok := parseTestRange(r.Header.Get("Range"), len(payload))
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		rangeCalls.Add(1)
		if start == int(DefaultChunkBytes) {
			time.Sleep(25 * time.Millisecond) // force out-of-order chunk arrival
		}
		writeRangeChunk(w, payload, start, end, `"v1"`)
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "model.gguf.part")
	var progressBuf bytes.Buffer
	var cbEvents []TransferProgress
	emitter := NewProgressEmitter(&progressBuf, func(ev TransferProgress) { cbEvents = append(cbEvents, ev) })
	emitter.SetMinInterval(0)

	res, err := DownloadFile(context.Background(), DownloadFileOptions{
		URL: srv.URL + "/model.gguf", DestPath: dest, ExpectedSHA256: wantSHA,
		Emitter: emitter, Timeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("DownloadFile failed: %v", err)
	}
	if res.Bytes != int64(len(payload)) || res.SHA256 != wantSHA || res.ETag != `"v1"` {
		t.Fatalf("unexpected result: %+v", res)
	}
	if rangeCalls.Load() != 3 {
		t.Fatalf("expected 3 x 4MiB range calls for 10.125MiB payload, got %d", rangeCalls.Load())
	}
	if got, err := os.ReadFile(dest); err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("downloaded bytes mismatch (err=%v len=%d)", err, len(got))
	}
	if len(cbEvents) == 0 || progressBuf.Len() == 0 {
		t.Fatal("expected progress events on both callback and NDJSON stream")
	}
}

func TestParallelRangeETagChangeFallbackAndGzipRejection(t *testing.T) {
	v1 := distinctPayload(256 * 1024)
	v2 := bytes.Repeat([]byte("UPDATED-V2-DATA!"), 16*1024)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		if rng := r.Header.Get("Range"); rng != "" {
			start, end, _ := parseTestRange(rng, len(v1))
			if n == 1 {
				writeRangeChunk(w, v1, start, end, `"v1"`)
				return
			}
			writeRangeChunk(w, v2, start, end, `"v2"`)
			return
		}
		w.Header().Set("ETag", `"v2"`)
		w.Header().Set("Content-Length", strconv.Itoa(len(v2)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(v2)
	}))
	defer srv.Close()

	res, err := DownloadFile(context.Background(), DownloadFileOptions{
		URL: srv.URL + "/file.bin", DestPath: filepath.Join(t.TempDir(), "etag.part"),
		ExpectedSHA256: testSHA256(v2), ChunkBytes: 64 * 1024, Concurrency: 3, Timeout: 10 * time.Second,
	})
	if err != nil || res.SHA256 != testSHA256(v2) {
		t.Fatalf("expected clean ETag fallback to v2: res=%+v err=%v", res, err)
	}

	gzipSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("not-identity"))
	}))
	defer gzipSrv.Close()
	_, err = DownloadFile(context.Background(), DownloadFileOptions{
		URL: gzipSrv.URL, DestPath: filepath.Join(t.TempDir(), "gz.part"), Timeout: 5 * time.Second,
	})
	var prep *PreparationError
	if !errors.As(err, &prep) || prep.Details["failure_cause"] != "unexpected_content_encoding" {
		t.Fatalf("expected unexpected_content_encoding, got %v", err)
	}
}

func TestCrossOriginAuthStripRedirectRefreshAndTransient503(t *testing.T) {
	payload := distinctPayload(300 * 1024)
	wantSHA := testSHA256(payload)
	var mu sync.Mutex
	var leakedAuth bool
	var cdnHits, originHits, chunk1Fails int

	cdnSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cdnHits++
		if r.Header.Get("Authorization") != "" {
			leakedAuth = true
		}
		mu.Unlock()
		start, end, ok := parseTestRange(r.Header.Get("Range"), len(payload))
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("sig") == "v1" && start >= 200*1024 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if start == 100*1024 {
			mu.Lock()
			chunk1Fails++
			attempt := chunk1Fails
			mu.Unlock()
			if attempt <= 2 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		}
		writeRangeChunk(w, payload, start, end, "")
	}))
	defer cdnSrv.Close()

	originSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer secret-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		originHits++
		n := originHits
		mu.Unlock()
		if n == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		sig := "v1"
		if n >= 3 {
			sig = "v2"
		}
		http.Redirect(w, r, cdnSrv.URL+"/blob?sig="+sig, http.StatusFound)
	}))
	defer originSrv.Close()

	res, err := DownloadFile(context.Background(), DownloadFileOptions{
		URL: originSrv.URL + "/model.gguf", DestPath: filepath.Join(t.TempDir(), "auth.part"),
		Token: "secret-token", ExpectedSHA256: wantSHA,
		ChunkBytes: 100 * 1024, Concurrency: 3, Timeout: 15 * time.Second,
	})
	if err != nil {
		t.Fatalf("transfer with redirect refresh + 503 retry failed: %v", err)
	}
	if res.SHA256 != wantSHA || leakedAuth || originHits != 3 || cdnHits < 4 {
		t.Fatalf("unexpected auth/redirect state: sha=%s leaked=%v originHits=%d cdnHits=%d", res.SHA256, leakedAuth, originHits, cdnHits)
	}
}

func TestResume416PartPreservationAndChecksumCleanup(t *testing.T) {
	payload := distinctPayload(192 * 1024)
	wantSHA := testSHA256(payload)
	var failChunk1 atomic.Bool
	failChunk1.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end, ok := parseTestRange(r.Header.Get("Range"), len(payload))
		if !ok {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if start >= len(payload) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(payload)))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if failChunk1.Load() && start >= 64*1024 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeRangeChunk(w, payload, start, end, "")
	}))
	defer srv.Close()

	noResumePart := filepath.Join(t.TempDir(), "clean.part")
	if _, err := DownloadFile(context.Background(), DownloadFileOptions{
		URL: srv.URL, DestPath: noResumePart, Resume: false, ChunkBytes: 64 * 1024, Concurrency: 3, Timeout: 10 * time.Second,
	}); err == nil {
		t.Fatal("expected failure on missing chunk")
	}
	if _, err := os.Stat(noResumePart); !os.IsNotExist(err) {
		t.Fatalf("expected .part deleted when resume=false, stat err=%v", err)
	}

	resumePart := filepath.Join(t.TempDir(), "resumable.part")
	if _, err := DownloadFile(context.Background(), DownloadFileOptions{
		URL: srv.URL, DestPath: resumePart, Resume: true, ChunkBytes: 64 * 1024, Concurrency: 3, Timeout: 10 * time.Second,
	}); err == nil {
		t.Fatal("expected initial resume failure")
	}
	if partial, err := os.ReadFile(resumePart); err != nil || len(partial) != 64*1024 || !bytes.Equal(partial, payload[:64*1024]) {
		t.Fatalf("expected 64KiB contiguous prefix preserved, got len=%d err=%v", len(partial), err)
	}
	failChunk1.Store(false)
	res, err := DownloadFile(context.Background(), DownloadFileOptions{
		URL: srv.URL, DestPath: resumePart, Resume: true, ExpectedSHA256: wantSHA,
		ChunkBytes: 64 * 1024, Concurrency: 3, Timeout: 10 * time.Second,
	})
	if err != nil || res.SHA256 != wantSHA {
		t.Fatalf("resumed download failed: res=%+v err=%v", res, err)
	}

	res416, err := DownloadFile(context.Background(), DownloadFileOptions{
		URL: srv.URL, DestPath: resumePart, Resume: true, ChunkBytes: 64 * 1024, Concurrency: 3, Timeout: 10 * time.Second,
	})
	if err != nil || res416.Bytes != int64(len(payload)) || res416.SHA256 != wantSHA {
		t.Fatalf("expected 416 already-complete success, got res=%+v err=%v", res416, err)
	}

	badPart := filepath.Join(t.TempDir(), "badsha.part")
	_, err = DownloadFile(context.Background(), DownloadFileOptions{
		URL: srv.URL, DestPath: badPart, Resume: true, ExpectedSHA256: strings.Repeat("0", 64),
		ChunkBytes: 64 * 1024, Concurrency: 2, Timeout: 10 * time.Second,
	})
	var prep *PreparationError
	if !errors.As(err, &prep) || prep.Reason != "checksum_mismatch" {
		t.Fatalf("expected checksum_mismatch, got %v", err)
	}
	if _, statErr := os.Stat(badPart); !os.IsNotExist(statErr) {
		t.Fatalf("expected corrupt .part deleted on checksum mismatch, stat err=%v", statErr)
	}
}

func TestProxyValidationBypassSubprocessAndOutputDir(t *testing.T) {
	if got, err := ValidateProxyOrigin("HTTP://127.0.0.1:7890/"); err != nil || got != "http://127.0.0.1:7890" {
		t.Fatalf("ValidateProxyOrigin valid case failed: got=%q err=%v", got, err)
	}
	for _, bad := range []string{"", "socks5://127.0.0.1:1080", "http://u:p@127.0.0.1:8080", "http://127.0.0.1:8080/pac", "http://127.0.0.1:70000"} {
		if _, err := ValidateProxyOrigin(bad); err == nil {
			t.Fatalf("expected invalid_proxy_origin for %q", bad)
		}
	}
	if got := parseWindowsProxyServer("http=127.0.0.1:7890;https=127.0.0.1:7891;ftp=127.0.0.1:21"); got != "http://127.0.0.1:7891" {
		t.Fatalf("parseWindowsProxyServer got %q", got)
	}
	scutilRaw := "<dictionary> {\n  ExceptionsList : <array> {\n    0 : 192.168.0.0/16\n    1 : *.example.test\n    2 : huggingface.co\n    3 : 127.*\n  }\n  HTTPSEnable : 1\n  HTTPSProxy : 127.0.0.1\n  HTTPSPort : 7897\n}\n"
	if orig, ex := parseDarwinScutilProxy(scutilRaw); orig != "http://127.0.0.1:7897" || len(ex) != 4 {
		t.Fatalf("parseDarwinScutilProxy got orig=%q ex=%v", orig, ex)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	liveProxy := "http://" + ln.Addr().String()
	deps := systemProxyResolverDeps{
		getenv:    func(string) string { return "" },
		osReader:  func() (string, []string, bool) { return liveProxy, []string{"192.168.0.0/16", "*.example.test", "huggingface.co", "127.*"}, true },
		reachable: isProxyReachable,
	}
	for _, tc := range []struct{ u, want string }{
		{"https://192.168.42.7/a", ""}, {"https://127.0.1.5/a", ""}, {"https://api.example.test/v1", ""},
		{"https://huggingface.co/m.gguf", ""}, {"https://cdn.huggingface.co/m.gguf", liveProxy}, {"https://203.0.113.5/a", liveProxy},
	} {
		if got, err := resolveEffectiveProxyWithDeps("", tc.u, deps); err != nil || got != tc.want {
			t.Fatalf("resolveEffectiveProxy(%s) = %q, %v; want %q", tc.u, got, err, tc.want)
		}
	}

	cleanedEnv, err := ApplySubprocessProxyEnv([]string{"PATH=/bin", "HTTPS_PROXY=http://dead:1", "all_proxy=socks5://dead:2"}, liveProxy, "")
	if err != nil || strings.Contains(strings.Join(cleanedEnv, "\n"), "dead") || !strings.Contains(strings.Join(cleanedEnv, "\n"), "HTTPS_PROXY="+liveProxy) {
		t.Fatalf("ApplySubprocessProxyEnv got %v err=%v", cleanedEnv, err)
	}
	if got := SanitizeURL("https://u:pw@host.test:8443/p?token=abc#frag"); got != "https://host.test:8443/p" {
		t.Fatalf("SanitizeURL got %q", got)
	}

	base := t.TempDir()
	realA := filepath.Join(base, "a", "b")
	_ = os.MkdirAll(realA, 0o755)
	if runtime.GOOS != "windows" {
		link := filepath.Join(base, "link_b")
		if err := os.Symlink(realA, link); err == nil {
			out, err := OpenOutputDirectory(link+string(os.PathSeparator)+".."+string(os.PathSeparator)+"out1", false, nil)
			if err != nil {
				t.Fatalf("OpenOutputDirectory symlink/.. failed: %v", err)
			}
			wantParent, _ := filepath.EvalSymlinks(filepath.Join(base, "a"))
			if filepath.Dir(out) != wantParent {
				t.Fatalf("expected symlink/.. resolved into %s, got %s", wantParent, out)
			}
		}
	}
	resDir := filepath.Join(base, "partial")
	_ = os.MkdirAll(resDir, 0o755)
	_ = os.WriteFile(filepath.Join(resDir, "unexpected.txt"), []byte("x"), 0o600)
	if _, err := OpenOutputDirectory(resDir, true, map[string]bool{"m.gguf.part": true}); err == nil {
		t.Fatal("expected output_exists for unexpected file in resume dir")
	}
	staged, target := filepath.Join(base, "staged"), filepath.Join(base, "published")
	_ = os.MkdirAll(staged, 0o755)
	if err := PublishStagedDirectory(staged, target); err != nil {
		t.Fatalf("PublishStagedDirectory failed: %v", err)
	}
}
