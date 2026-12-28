package provisioning

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/enginecatalog"
)

type tarSpec struct {
	name, body, link string
	typeflag         byte
	mode             int64
}

func sha256Hex(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func writeTestTarGz(t *testing.T, p string, entries []tarSpec) string {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	gz, tw := gzip.NewWriter(f), (*tar.Writer)(nil)
	tw = tar.NewWriter(gz)
	for _, e := range entries {
		tf, mode := e.typeflag, e.mode
		if tf == 0 {
			tf = tar.TypeReg
		}
		if mode == 0 {
			mode = 0o644
		}
		hdr := &tar.Header{Name: e.name, Mode: mode, Size: int64(len(e.body)), Typeflag: tf, Linkname: e.link}
		if tf != tar.TypeReg {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if tf == tar.TypeReg && len(e.body) > 0 {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := firstNonNilErr(tw.Close(), firstNonNilErr(gz.Close(), f.Close())); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeTestZip(t *testing.T, p string, files map[string]string, execFiles map[string]bool) string {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range files {
		hdr := &zip.FileHeader{Name: name, Method: zip.Deflate}
		if execFiles[name] {
			hdr.ExternalAttrs = (zipModeReg | 0o755) << 16
		}
		w, err := zw.CreateHeader(hdr)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := firstNonNilErr(zw.Close(), f.Close()); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeMinimalGGUF(t *testing.T, p, arch, chatTpl string) string {
	t.Helper()
	var buf bytes.Buffer
	buf.WriteString("GGUF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(3))
	_ = binary.Write(&buf, binary.LittleEndian, uint64(1))
	kvs := [][2]string{{"general.architecture", arch}}
	if chatTpl != "" {
		kvs = append(kvs, [2]string{"tokenizer.chat_template", chatTpl})
	}
	_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kvs)))
	for _, kv := range kvs {
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kv[0])))
		buf.WriteString(kv[0])
		_ = binary.Write(&buf, binary.LittleEndian, uint32(8))
		_ = binary.Write(&buf, binary.LittleEndian, uint64(len(kv[1])))
		buf.WriteString(kv[1])
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

type rtFunc func(*http.Request) (*http.Response, error)

func (f rtFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newMockClient(t *testing.T, fn func(*http.Request) (*http.Response, error)) *HTTPClient {
	t.Helper()
	hc, err := NewHTTPClientWithTransport("", 10*time.Second, rtFunc(fn))
	if err != nil {
		t.Fatal(err)
	}
	return hc
}

func httpResp(req *http.Request, code int, body string, hdrs map[string]string) *http.Response {
	h := make(http.Header, len(hdrs))
	for k, v := range hdrs {
		h.Set(k, v)
	}
	return &http.Response{StatusCode: code, Header: h, Body: io.NopCloser(strings.NewReader(body)), Request: req}
}

func requirePrepReason(t *testing.T, err error, want string) *PreparationError {
	t.Helper()
	pe, ok := errors.AsType[*PreparationError](err)
	if !ok || pe.Reason != want {
		t.Fatalf("got err=%v, want PreparationError(%q)", err, want)
	}
	return pe
}

func TestSafeArchiveAndExtractionSecurity(t *testing.T) {
	for _, tc := range []struct {
		name string
		dir  bool
		ok   bool
	}{
		{"a/b.txt", false, true}, {"dir/", true, true}, {"../evil", false, false}, {"/abs", false, false},
		{"C:foo", false, false}, {"a\\b", false, false}, {"a/\x00b", false, false}, {"CON.txt", false, false},
		{"dir/NUL", false, false}, {"trail.", false, false}, {"trail ", false, false},
	} {
		if _, err := SafeArchiveMember(tc.name, tc.dir); (err == nil) != tc.ok {
			t.Errorf("SafeArchiveMember(%q,%v) err=%v wantOK=%v", tc.name, tc.dir, err, tc.ok)
		}
	}
	dir := t.TempDir()
	goodTar := writeTestTarGz(t, filepath.Join(dir, "ok.tar.gz"), []tarSpec{
		{name: "pkg/bin/llama-server", body: "elf", mode: 0o755},
		{name: "pkg/bin/alias", typeflag: tar.TypeLink, link: "pkg/bin/llama-server"},
		{name: "pkg/bin/sym", typeflag: tar.TypeSymlink, link: "llama-server"},
	})
	out := filepath.Join(dir, "out-ok")
	if err := extractArchive(context.Background(), goodTar, out, "tar_gz", archiveExtractOpts{stripRoot: func(n []string) string { return stripSingleRootDir(n) }}); err != nil {
		t.Fatalf("extract good tar: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(out, "bin", "alias")); err != nil || string(b) != "elf" {
		t.Fatalf("hardlink content=%q err=%v", b, err)
	}
	for name, specs := range map[string][]tarSpec{
		"traversal": {{name: "../escape", body: "x"}},
		"symescape": {{name: "sub/link", typeflag: tar.TypeSymlink, link: "../../etc/passwd"}},
		"hardmiss":  {{name: "a", typeflag: tar.TypeLink, link: "missing"}},
		"casecol":   {{name: "Foo", body: "1"}, {name: "foo", body: "2"}},
		"reserved":  {{name: "engine-prepare.json", body: "{}"}},
	} {
		ap := writeTestTarGz(t, filepath.Join(dir, name+".tar.gz"), specs)
		err := extractArchive(context.Background(), ap, filepath.Join(dir, "out-"+name), "tar_gz", archiveExtractOpts{isReserved: func(s string) bool { return engineReservedBasenames[foldCase(s)] }})
		requirePrepReason(t, err, "unsafe_archive_entry")
	}
	if rel, err := selectEngineBinary([]string{"bin/llama-server.exe", "bin/llama-server"}); err != nil || (runtime.GOOS == "windows") != strings.HasSuffix(rel, ".exe") {
		t.Fatalf("selectEngineBinary=%q err=%v", rel, err)
	}
	requirePrepReason(t, func() error { _, e := selectEngineBinary([]string{"readme.txt"}); return e }(), "engine_binary_missing")
}

func TestDownloadParallelResumeSecurityAndRetry(t *testing.T) {
	payload := bytes.Repeat([]byte("0123456789abcdef"), 1024)
	wantSHA := sha256Hex(payload)
	var etagFlip, failChunk atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/gzip" {
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write([]byte("compressed"))
			return
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
			return
		}
		rng := r.Header.Get("Range")
		if rng == "" {
			w.Header().Set("ETag", `"v2"`)
			w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
			_, _ = w.Write(payload)
			return
		}
		var s, e int64
		if n, _ := fmt.Sscanf(rng, "bytes=%d-%d", &s, &e); n == 1 {
			e = int64(len(payload) - 1)
		}
		if s >= int64(len(payload)) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(payload)))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		e = min(e, int64(len(payload)-1))
		if failChunk.Load() && s == 4096 {
			time.Sleep(15 * time.Millisecond)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if etagFlip.Load() && s > 0 {
			w.Header().Set("ETag", `"v2"`)
			w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
			_, _ = w.Write(payload)
			return
		}
		if s == 4096 {
			time.Sleep(15 * time.Millisecond)
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", s, e, len(payload)))
		w.Header().Set("Content-Length", fmt.Sprint(e-s+1))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[s : e+1])
	}))
	defer srv.Close()
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			w.WriteHeader(403)
			return
		}
		_, _ = w.Write([]byte("clean"))
	}))
	defer otherSrv.Close()

	dir := t.TempDir()
	res, err := downloadFile(context.Background(), downloadFileOpts{URL: srv.URL + "/f", DestPath: filepath.Join(dir, "p.bin"), ExpectedSHA256: wantSHA, ChunkBytes: 4096, Concurrency: 4})
	if err != nil || res.Bytes != int64(len(payload)) || res.SHA256 != wantSHA {
		t.Fatalf("parallel: res=%+v err=%v", res, err)
	}
	etagFlip.Store(true)
	res, err = downloadFile(context.Background(), downloadFileOpts{URL: srv.URL + "/f", DestPath: filepath.Join(dir, "e.bin"), ExpectedSHA256: wantSHA, ChunkBytes: 4096, Concurrency: 4})
	etagFlip.Store(false)
	if err != nil || res.SHA256 != wantSHA {
		t.Fatalf("etag fallback: res=%+v err=%v", res, err)
	}
	failChunk.Store(true)
	part := filepath.Join(dir, "r.part")
	if _, err = downloadFile(context.Background(), downloadFileOpts{URL: srv.URL + "/f", DestPath: part, Resume: true, ChunkBytes: 4096, Concurrency: 3, MaxChunkRetries: ptr(0)}); err == nil {
		t.Fatal("expected partial failure")
	}
	if st, err := os.Stat(part); err != nil || st.Size() != 4096 {
		t.Fatalf("expected contiguous truncation to 4096, got %v err=%v", st, err)
	}
	failChunk.Store(false)
	if res, err = downloadFile(context.Background(), downloadFileOpts{URL: srv.URL + "/f", DestPath: part, Resume: true, ExpectedSHA256: wantSHA, ChunkBytes: 4096, Concurrency: 3}); err != nil || res.SHA256 != wantSHA {
		t.Fatalf("resume: %+v err=%v", res, err)
	}
	if res, err = downloadFile(context.Background(), downloadFileOpts{URL: srv.URL + "/f", DestPath: part, Resume: true, ExpectedSHA256: wantSHA, ChunkBytes: 4096, Concurrency: 2}); err != nil || res.SHA256 != wantSHA {
		t.Fatalf("416 resume: %+v err=%v", res, err)
	}
	requirePrepReason(t, func() error {
		_, e := downloadFile(context.Background(), downloadFileOpts{URL: srv.URL + "/gzip", DestPath: filepath.Join(dir, "g.bin")})
		return e
	}(), "download_incomplete")
	if _, err := downloadFile(context.Background(), downloadFileOpts{URL: srv.URL + "/redirect?to=" + otherSrv.URL, DestPath: filepath.Join(dir, "a.bin"), Token: "secret"}); err != nil {
		t.Fatalf("cross-origin auth strip: %v", err)
	}
	origRename, origSleep, origTrans := renamePathFn, retrySleepFn, isTransientRenameErrFn
	t.Cleanup(func() { renamePathFn, retrySleepFn, isTransientRenameErrFn = origRename, origSleep, origTrans })
	attempts := 0
	renamePathFn, retrySleepFn, isTransientRenameErrFn = func(_, _ string) error {
		attempts++
		if attempts < 3 {
			return errors.New("sharing violation")
		}
		return nil
	}, func(time.Duration) {}, func(err error) bool { return err != nil }
	if err := renamePathWithRetry("a", "b", false); err != nil || attempts != 3 {
		t.Fatalf("rename retry attempts=%d err=%v", attempts, err)
	}
	origPlat := requirePlatformFn
	t.Cleanup(func() { requirePlatformFn = origPlat })
	requirePlatformFn = func(...PlatformPair) (PlatformPair, error) { return PlatformPair{"Windows", "x64"}, nil }
	requirePrepReason(t, func() error {
		_, e := PrepareRuntime(context.Background(), RuntimePrepareOptions{Profile: "bogus", OutDir: filepath.Join(dir, "rt1")})
		return e
	}(), "unsupported_runtime_profile")
	requirePrepReason(t, func() error {
		_, e := PrepareRuntime(context.Background(), RuntimePrepareOptions{Profile: pinnedWinRelease + "-win-cuda-12.4-x64", Archive: "a.zip", OutDir: filepath.Join(dir, "rt2")})
		return e
	}(), "runtime_archive_required")
}

func TestHFMirrorFallbackProbeAndScrub(t *testing.T) {
	rev := strings.Repeat("a", 40)
	body := "GGUF-model-bytes"
	wantSHA := sha256Hex([]byte(body))
	var hits []string
	var mirrorCode int
	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		hits = append(hits, r.URL.Host+r.URL.Path)
		if r.URL.Host == HFMirrorHost {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("mirror must not receive HF token")
			}
			if mirrorCode == -1 {
				return nil, context.DeadlineExceeded
			}
			return httpResp(r, mirrorCode, "err", nil), nil
		}
		if r.URL.Host == "huggingface.co" {
			return httpResp(r, 200, body, map[string]string{"Content-Length": "16"}), nil
		}
		return httpResp(r, 404, "no", nil), nil
	})
	for _, code := range []int{404, 401, 503, -1} {
		hits, mirrorCode = nil, code
		out := filepath.Join(t.TempDir(), "out")
		res, err := AcquireModel(context.Background(), ModelAcquireOptions{
			Source: "https://huggingface.co/org/repo/blob/" + rev + "/m.gguf", OutDir: out,
			HFEndpoint: "https://" + HFMirrorHost, RequirePinned: true, Client: hc,
		})
		if err != nil || res["mirror_fallback"] != true || res["sha256"] != wantSHA {
			t.Fatalf("code=%d res=%v err=%v", code, res, err)
		}
		if len(hits) < 2 || !strings.HasPrefix(hits[0], HFMirrorHost) || !strings.HasPrefix(hits[len(hits)-1], "huggingface.co") {
			t.Fatalf("unexpected hit sequence for code=%d: %v", code, hits)
		}
	}
	customHits := 0
	customHC := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		customHits++
		return httpResp(r, 503, "down", nil), nil
	})
	if _, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source: "https://huggingface.co/org/repo/blob/" + rev + "/m.gguf", OutDir: filepath.Join(t.TempDir(), "c"),
		HFEndpoint: "https://custom.mirror.example", RequirePinned: true, Client: customHC,
	}); err == nil || customHits == 0 {
		t.Fatalf("expected custom mirror error without fallback, hits=%d err=%v", customHits, err)
	}
	for _, tc := range []struct {
		code       int
		ct, body   string
		wantStatus string
	}{
		{200, "application/json", `{"sha":"abc"}`, HFMirrorProbeActive},
		{200, "text/html", "<html>portal</html>", HFMirrorProbeUnreachable},
		{503, "text/plain", "down", HFMirrorProbeUnreachable},
	} {
		pHC := newMockClient(t, func(r *http.Request) (*http.Response, error) {
			return httpResp(r, tc.code, tc.body, map[string]string{"Content-Type": tc.ct}), nil
		})
		got := ProbeHFMirror(context.Background(), HFMirrorProbeOptions{Client: pHC, Timeout: time.Second})
		if got.Status != tc.wantStatus {
			t.Fatalf("probe(%d,%s)=%+v want %s", tc.code, tc.ct, got, tc.wantStatus)
		}
	}
	env := map[string]string{"hf_token": "tok", "HF_HUB_TOKEN": "tok2", "HUGGING_FACE_HUB_TOKEN": "tok3", "HF_TOKEN_PATH": "/p", "KEEP": "1"}
	ScrubHFCredentialEnv(env)
	if env["KEEP"] != "1" || env[HFImplicitTokenDisableKey] != "1" || env["hf_token"] != "" || env["HF_HUB_TOKEN"] != "" {
		t.Fatalf("scrubbed env=%v", env)
	}
}

func TestProxyValidationBypassAndOSParsers(t *testing.T) {
	for _, tc := range []struct {
		raw, want string
		ok        bool
	}{
		{"http://127.0.0.1:7890", "http://127.0.0.1:7890", true},
		{"HTTPS://PROXY.EXAMPLE:8443/", "https://proxy.example:8443", true},
		{"http://[::1]:8080", "http://[::1]:8080", true},
		{"http://user:pass@127.0.0.1:7890", "", false},
		{"socks5://127.0.0.1:1080", "", false},
		{"http://127.0.0.1:99999", "", false},
		{"http://127.0.0.1/path", "", false},
	} {
		got, err := ValidateProxyOrigin(tc.raw)
		if (err == nil) != tc.ok || (tc.ok && got != tc.want) {
			t.Errorf("ValidateProxyOrigin(%q)=(%q,%v) want (%q,%v)", tc.raw, got, err, tc.want, tc.ok)
		}
	}
	m := &proxyBypassMatcher{}
	m.addTokens([]string{"<local>", "10.0.0.0/8", "*.corp.internal", ".suffix.io", "api.example.com:8443", "192.168.*"}, false)
	for _, tc := range []struct {
		u    string
		want bool
	}{
		{"https://localhost/a", true}, {"http://10.1.2.3/x", true}, {"https://a.corp.internal/", true},
		{"https://corp.internal/", false}, {"https://x.suffix.io/", true}, {"https://api.example.com:8443/", true},
		{"https://api.example.com:443/", false}, {"http://192.168.1.5/", true}, {"https://huggingface.co/", false},
	} {
		pu, _ := url.Parse(tc.u)
		if got := m.matchesURL(pu); got != tc.want {
			t.Errorf("matchesURL(%q)=%v want %v", tc.u, got, tc.want)
		}
	}
	scutil := "<dictionary> {\n  HTTPEnable : 1\n  HTTPProxy : 127.0.0.1\n  HTTPPort : 7890\n  HTTPSEnable : 1\n  HTTPSProxy : 127.0.0.1\n  HTTPSPort : 7891\n  ExceptionsList : <array> {\n    0 : *.local\n    1 : 169.254/16\n  }\n}\n"
	if orig, byp := parseDarwinScutilProxy(scutil); orig != "http://127.0.0.1:7891" || len(byp) != 2 {
		t.Fatalf("parseDarwinScutilProxy=(%q,%v)", orig, byp)
	}
	if got := parseWindowsProxyServer("http=127.0.0.1:8080;https=127.0.0.1:8443"); got != "http://127.0.0.1:8443" {
		t.Fatalf("parseWindowsProxyServer=%q", got)
	}
	if got := mergeNoProxy("a.com,B.com", "b.com,c.com", "d.com"); got != "a.com,B.com,c.com,d.com" {
		t.Fatalf("mergeNoProxy=%q", got)
	}
	if got := mergeNoProxy("a.com", "*", "b.com"); got != "*" {
		t.Fatalf("mergeNoProxy wildcard=%q", got)
	}
	env, err := applySubprocessProxyEnv([]string{"PATH=/bin", "HTTP_PROXY=http://old:1"}, "http://127.0.0.1:7890", "")
	if err != nil || !strings.Contains(strings.Join(env, "\n"), "HTTPS_PROXY=http://127.0.0.1:7890") || strings.Contains(strings.Join(env, "\n"), "old:1") {
		t.Fatalf("applySubprocessProxyEnv=%v err=%v", env, err)
	}
	partDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(partDir, "m.gguf.part"), []byte("CORRUPT"), 0o600)
	if err := preflightModelAcquireOutDir(partDir, true, "m.gguf"); err != nil {
		t.Fatalf("preflight resume part dir: %v", err)
	}
}

func TestModelParsingResolutionAndAcquisition(t *testing.T) {
	rev := strings.Repeat("b", 40)
	if rw := RewriteModelScopeLegacyURL("https://modelscope.cn/api/v1/models/org/repo/repo?Revision=master&FilePath=a/b.gguf"); rw != "https://modelscope.cn/org/repo/blob/master/a/b.gguf" {
		t.Fatalf("RewriteModelScopeLegacyURL=%q", rw)
	}
	src, err := ParseSource("https://huggingface.co/org/repo/blob/" + rev + "/q4.gguf")
	if err != nil || src.Platform != "huggingface" || src.Repository != "org/repo" || src.Path != "q4.gguf" {
		t.Fatalf("ParseSource=%+v err=%v", src, err)
	}
	if _, err := ParseSource("https://huggingface.co/org/repo/blob/main/q4.gguf"); err == nil {
		t.Fatal("expected unpinned ParseSource to fail")
	}
	for _, tc := range []struct {
		u, kind, wantPlat, wantKind string
	}{
		{"https://huggingface.co/org/repo/blob/main/m.gguf?download=true", "auto", "huggingface", "gguf"},
		{"https://modelscope.cn/models/org/repo/files", "auto", "modelscope", "directory"},
		{"https://huggingface.co/org/repo/blob/main/m.ninfer", "auto", "huggingface", "ninfer"},
	} {
		got, err := ParseResolvableSource(tc.u, tc.kind)
		if err != nil || got.Platform != tc.wantPlat || got.Kind != tc.wantKind {
			t.Errorf("ParseResolvableSource(%q)=(%+v,%v)", tc.u, got, err)
		}
	}

	files := map[string]string{
		"/org/repo/resolve/" + rev + "/m.gguf":                           "SINGLE-GGUF",
		"/org/repo/resolve/" + rev + "/sh-00001-of-00002.gguf":           "SHARD-1",
		"/org/repo/resolve/" + rev + "/sh-00002-of-00002.gguf":           "SHARD-2",
		"/org/repo/resolve/" + rev + "/config.json":                      `{"model_type":"llama"}`,
		"/org/repo/resolve/" + rev + "/tokenizer.json":                   `{}`,
		"/org/repo/resolve/" + rev + "/model.safetensors":                "WEIGHTS",
		"/api/v1/models/org/repo/repo?FilePath=ple.gguf&Revision=" + rev: "COMPANION-PLE",
	}
	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/models/org/repo/revision/main":
			return httpResp(r, 200, `{"sha":"`+rev+`"}`, nil), nil
		case "/api/models/org/repo/tree/" + rev:
			return httpResp(r, 200, `[{"type":"file","path":"config.json","size":22},{"type":"file","path":"tokenizer.json","size":2},{"type":"file","path":"model.safetensors","size":7}]`, nil), nil
		}
		key := r.URL.Path
		if r.URL.Host == "modelscope.cn" {
			if r.Header.Get("Authorization") != "" {
				t.Errorf("cross-platform companion leaked HF token to modelscope")
			}
			key = r.URL.Path + "?" + r.URL.Query().Encode()
		}
		if body, ok := files[key]; ok {
			h := map[string]string{"Content-Length": string(rune('0' + len(body)))}
			if len(body) >= 10 {
				h["Content-Length"] = json.Number(strings.TrimSpace(string([]byte{byte('0' + len(body)/10), byte('0' + len(body)%10)}))).String()
			}
			if r.Method == http.MethodHead {
				return httpResp(r, 200, "", h), nil
			}
			return httpResp(r, 200, body, h), nil
		}
		return httpResp(r, 404, "missing", nil), nil
	})
	t.Setenv("TEST_HF_TOK", "hf_secret")

	resolved, err := ResolveModelURLTyped(context.Background(), ModelResolveOptions{
		URL: "https://huggingface.co/org/repo/blob/main/m.gguf", Client: hc, TokenEnv: "TEST_HF_TOK",
	})
	if err != nil || resolved.Revision != rev || resolved.Bytes == nil || *resolved.Bytes != 11 {
		t.Fatalf("ResolveModelURLTyped=%+v err=%v", resolved, err)
	}
	dirRes, err := ResolveModelURLTyped(context.Background(), ModelResolveOptions{
		URL: "https://huggingface.co/org/repo", Kind: "directory", Client: hc,
	})
	if err != nil || dirRes.Kind != "directory" || dirRes.Bytes == nil || *dirRes.Bytes != 31 {
		t.Fatalf("ResolveModelURLTyped(dir)=%+v err=%v", dirRes, err)
	}
	compOut := filepath.Join(t.TempDir(), "bundle")
	res, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source: "https://huggingface.co/org/repo/blob/" + rev + "/m.gguf", OutDir: compOut,
		TokenEnv: "TEST_HF_TOK", Client: hc, RequirePinned: true,
		Companions: []ModelCompanionSpec{{Role: "ple", SourceURL: "https://modelscope.cn/org/repo/blob/" + rev + "/ple.gguf"}},
	})
	if err != nil || res["primary_sha256"] != sha256Hex([]byte("SINGLE-GGUF")) {
		t.Fatalf("companion acquire=%v err=%v", res, err)
	}
	if b, err := os.ReadFile(filepath.Join(compOut, "ple.gguf")); err != nil || string(b) != "COMPANION-PLE" {
		t.Fatalf("companion file=%q err=%v", b, err)
	}
	shardOut := filepath.Join(t.TempDir(), "sharded")
	res, err = AcquireModel(context.Background(), ModelAcquireOptions{
		Source: "https://huggingface.co/org/repo/blob/" + rev + "/sh-00001-of-00002.gguf", OutDir: shardOut, Client: hc, RequirePinned: true,
	})
	if err != nil || res["bytes"] != int64(14) {
		t.Fatalf("sharded acquire=%v err=%v", res, err)
	}
	dirOut := filepath.Join(t.TempDir(), "dirmodel")
	res, err = AcquireModel(context.Background(), ModelAcquireOptions{
		Source: "https://huggingface.co/org/repo/tree/" + rev, OutDir: dirOut, Kind: "directory", Client: hc, RequirePinned: true,
	})
	if err != nil || res["files"] != 3 {
		t.Fatalf("dir acquire=%v err=%v", res, err)
	}
	badOut := filepath.Join(t.TempDir(), "bad")
	requirePrepReason(t, func() error {
		_, e := AcquireModel(context.Background(), ModelAcquireOptions{
			Source: "https://huggingface.co/org/repo/blob/" + rev + "/m.gguf", OutDir: badOut,
			ExpectedSHA256: strings.Repeat("0", 64), Client: hc, RequirePinned: true,
		})
		return e
	}(), "checksum_mismatch")
	if ents, _ := os.ReadDir(badOut); len(ents) != 0 {
		t.Fatalf("expected rollback cleanup on checksum mismatch, left %v", ents)
	}
}

func TestAutoEngineCatalogAndTier2Mirror(t *testing.T) {
	for _, tc := range []struct {
		req      AutoEngineResolveRequest
		wantFam  string
		wantMode AutoEngineInstallMode
		wantID   string
	}{
		{AutoEngineResolveRequest{Format: "gguf", GOOS: "darwin", GOARCH: "arm64"}, "llama-cpp", AutoEngineInstallDirect, "engine-upstream-b12973-macos-arm64"},
		{AutoEngineResolveRequest{Format: "gguf", Name: "foo-PTQ1_0.gguf", GOOS: "linux", GOARCH: "amd64", HasCUDA: true}, "llama-cpp", AutoEngineInstallDirect, "engine-linux-cuda-x64"},
		{AutoEngineResolveRequest{Format: "gguf", Architecture: "qwen4_moe", GOOS: "windows", GOARCH: "amd64"}, "llama-cpp", AutoEngineInstallManual, ""},
		{AutoEngineResolveRequest{Format: "directory", GOOS: "darwin", GOARCH: "arm64", Architecture: "qwen3_vl"}, "mlx-lm", AutoEngineInstallManagedVenv, "engine-mlx-lm-macos-arm64"},
		{AutoEngineResolveRequest{Format: "directory", PreferredEngine: "omlx", GOOS: "darwin", GOARCH: "arm64"}, "omlx", AutoEngineInstallManagedVenv, "engine-omlx-macos-arm64"},
		{AutoEngineResolveRequest{Format: "directory", PreferredEngine: "vllm", GOOS: "linux", GOARCH: "amd64", HasCUDA: true}, "vllm", AutoEngineInstallManagedVenv, "engine-vllm-linux-x64"},
		{AutoEngineResolveRequest{Format: "ninfer", GOOS: "windows", GOARCH: "amd64", GPUName: "NVIDIA GeForce RTX 4090"}, "ninfer", AutoEngineInstallDirect, "engine-ninfer-win-cuda-rtx40-x64"},
		{AutoEngineResolveRequest{Format: "strata_pack", GOOS: "darwin", GOARCH: "arm64"}, "polystrata", AutoEngineInstallManagedSetup, "engine-polystrata-macos-arm64"},
		{AutoEngineResolveRequest{Format: "strata_pack", PreferredEngine: "strata", GOOS: "linux", GOARCH: "amd64"}, "strata", AutoEngineInstallManagedSetup, "engine-strata-linux-amd64"},
	} {
		got := ResolveAutoInstallEngine(tc.req)
		if got.Family != tc.wantFam || got.Build.InstallMode != tc.wantMode || got.Build.BuildID != tc.wantID {
			t.Errorf("ResolveAutoInstallEngine(%+v) = fam=%q mode=%q id=%q", tc.req, got.Family, got.Build.InstallMode, got.Build.BuildID)
		}
	}
	if !LlamaVersionSupportsQwen4("b12973") || LlamaVersionSupportsQwen4("prism-b12232") || !LlamaVersionSupportsQwen4("v1.2.0") {
		t.Fatal("LlamaVersionSupportsQwen4 mismatch")
	}
	manifest := BuildTier2MirrorManifest("")
	if wantCount := len(enginecatalog.Embedded().Tier2Artifacts()); len(manifest.Assets) != wantCount || manifest.TotalBytes <= 0 || manifest.MirrorBase != DefaultEngineMirrorBase {
		t.Fatalf("manifest count=%d want=%d total=%d base=%q", len(manifest.Assets), wantCount, manifest.TotalBytes, manifest.MirrorBase)
	}
	if _, ok := ValidateEngineMirrorBase("https://updates.evolocal.ai/"); !ok {
		t.Fatal("expected valid mirror base")
	}
	if _, ok := ValidateEngineMirrorBase("http://evil.example/x"); ok {
		t.Fatal("non-loopback http mirror base must be rejected")
	}
	specs, err := NormalizeRuntimeSpecs(map[string]any{"source_url": prismLinuxCUDAURL})
	if err != nil || len(specs) != 2 {
		t.Fatalf("linux CUDA default runtime specs=%v err=%v", specs, err)
	}
	parts, err := ExpectedEnginePartNames(map[string]any{"source_url": prismLinuxCUDAURL})
	if err != nil || len(parts) != 3 {
		t.Fatalf("ExpectedEnginePartNames=%v err=%v", parts, err)
	}

	t.Setenv(EngineMirrorBaseEnvVar, "https://r2.test.local")
	origReg := tier2MirrorRegistry
	t.Cleanup(func() { tier2MirrorRegistry = origReg })
	wheelBytes := []byte("wheel-payload")
	wheelSHA := sha256Hex(wheelBytes)
	upURL := "https://files.pythonhosted.org/packages/test/mlx_lm-0.32.2-py3-none-any.whl"
	tier2MirrorRegistry = buildTier2MirrorIndex([]tier2AssetSeed{{
		id: "w1", family: "mlx-lm", releaseID: "r1", platform: "darwin/arm64", role: "wheel",
		filename: "mlx_lm-0.32.2-py3-none-any.whl", upstreamURL: upURL, sha256: wheelSHA, bytes: int64(len(wheelBytes)),
	}})
	var hosts []string
	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host)
		if r.URL.Host == "r2.test.local" {
			return httpResp(r, 503, "r2 down", nil), nil
		}
		return httpResp(r, 200, string(wheelBytes), map[string]string{"Content-Length": fmt.Sprint(len(wheelBytes))}), nil
	})
	staged, err := StagePinnedWheels(context.Background(), []string{upURL, upURL}, filepath.Join(t.TempDir(), "whl"), StagePinnedWheelsOptions{Client: hc})
	if err != nil || len(staged) != 2 || staged[0] != staged[1] || len(hosts) < 2 || hosts[0] != "r2.test.local" || hosts[len(hosts)-1] != "files.pythonhosted.org" {
		t.Fatalf("StagePinnedWheels staged=%v hosts=%v err=%v", staged, hosts, err)
	}
}

func TestAcquireAndPrepareEngineWithCUDARuntimeAndNInfer(t *testing.T) {
	dir := t.TempDir()
	binName := "llama-server"
	if runtime.GOOS == "windows" {
		binName = "llama-server.exe"
	}
	engTar := writeTestTarGz(t, filepath.Join(dir, "eng.tar.gz"), []tarSpec{{name: "bin/" + binName, body: "ELF", mode: 0o755}})
	rtTar := writeTestTarGz(t, filepath.Join(dir, "cuda.tar.gz"), []tarSpec{
		{name: "lib/libcublas.so.12", body: "SO12", mode: 0o755},
		{name: "lib/libcublas.so", typeflag: tar.TypeSymlink, link: "libcublas.so.12"},
	})
	ninferZip := writeTestZip(t, filepath.Join(dir, "ninfer.zip"), map[string]string{
		"ninfer-serve": "BIN", "runtime/cuda/cudart64_13.dll": "DLL",
	}, map[string]bool{"ninfer-serve": true})
	engBytes, _ := os.ReadFile(engTar)
	rtBytes, _ := os.ReadFile(rtTar)
	niBytes, _ := os.ReadFile(ninferZip)

	blobs := map[string][]byte{"/llama.tar.gz": engBytes, "/cuda.tar.gz": rtBytes, "/ninfer.zip": niBytes}
	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		if b, ok := blobs[r.URL.Path]; ok {
			return httpResp(r, 200, string(b), map[string]string{"Content-Length": fmt.Sprint(len(b))}), nil
		}
		return httpResp(r, 404, "no", nil), nil
	})

	acqOut := filepath.Join(dir, "acq")
	if res, err := AcquireEngine(context.Background(), EngineAcquireOptions{Source: "https://dl.example/llama.tar.gz", OutDir: acqOut, Client: hc}); err != nil || res["sha256"] != sha256Hex(engBytes) {
		t.Fatalf("AcquireEngine=%v err=%v", res, err)
	}
	prepOut := filepath.Join(dir, "prep")
	res, err := PrepareEngine(context.Background(), EnginePrepareOptions{
		Source: "https://dl.example/llama.tar.gz", OutDir: prepOut, Client: hc,
		RuntimeSources: []RuntimeSourceSpec{{URL: "https://dl.example/cuda.tar.gz", ExpectedSHA256: sha256Hex(rtBytes)}},
	})
	if err != nil || !strings.HasSuffix(res["engine"].(string), binName) {
		t.Fatalf("PrepareEngine(cuda)=%v err=%v", res, err)
	}
	if _, err := os.Lstat(filepath.Join(prepOut, "bin", "libcublas.so")); err != nil {
		t.Fatalf("expected runtime symlink libcublas.so: %v", err)
	}
	if rcpt := ReadManagedEngineReceipt(prepOut); rcpt == nil || rcpt["family"] != "llama-cpp" {
		t.Fatalf("managed receipt=%v", rcpt)
	}
	niOut := filepath.Join(dir, "ninfer")
	if _, err := PrepareEngine(context.Background(), EnginePrepareOptions{Source: "https://dl.example/ninfer.zip", OutDir: niOut, Client: hc}); err != nil {
		t.Fatalf("PrepareEngine(ninfer)=%v", err)
	}
	niOutReal, _ := filepath.EvalSymlinks(niOut)
	inst := readJSONMap(filepath.Join(niOut, "installation.json"), false)
	if inst == nil || inst["family"] != "ninfer" || !strings.HasPrefix(inst["executable"].(string), niOutReal) {
		t.Fatalf("ninfer installation.json=%v", inst)
	}
}

func TestModelURLNormalizationAndHelpers(t *testing.T) {
	rev := strings.Repeat("c", 40)
	for _, tc := range []struct{ u, kind, wantPlat, wantKind, wantRepo, wantRef, wantPath string }{
		{"https://huggingface.co/org/repo/blob/main/m.gguf/", "auto", "huggingface", "gguf", "org/repo", "main", "m.gguf"},
		{"https://hf.co/org/repo/blob/main/m.gguf", "auto", "huggingface", "gguf", "org/repo", "main", "m.gguf"},
		{"https://www.huggingface.co/org/repo/blob/main/m.gguf", "auto", "huggingface", "gguf", "org/repo", "main", "m.gguf"},
		{"https://www.hf-mirror.com/org/repo/blob/main/m.gguf?download=true", "auto", "huggingface", "gguf", "org/repo", "main", "m.gguf"},
		{"https://www.hf.co/org/repo", "auto", "huggingface", "directory", "org/repo", "main", ""},
		{"https://hf.co/org/repo/", "auto", "huggingface", "directory", "org/repo", "main", ""},
		{"https://www.huggingface.co/org/repo", "auto", "huggingface", "directory", "org/repo", "main", ""},
		{"https://www.modelscope.cn/models/org/repo", "auto", "modelscope", "directory", "org/repo", "master", ""},
		{"https://www.modelscope.cn/models/org/repo/", "auto", "modelscope", "directory", "org/repo", "master", ""},
		{"https://modelscope.cn/models/org/repo/", "auto", "modelscope", "directory", "org/repo", "master", ""},
		{"https://modelscope.cn/models/org/repo/summary", "auto", "modelscope", "directory", "org/repo", "master", ""},
		{"https://www.modelscope.cn/models/org/repo/files", "auto", "modelscope", "directory", "org/repo", "master", ""},
		{"https://www.modelscope.cn/models/org/repo/file/view/main/m.gguf", "auto", "modelscope", "gguf", "org/repo", "main", "m.gguf"},
		{"https://www.modelscope.cn/models/org/repo/blob/main/m.gguf", "auto", "modelscope", "gguf", "org/repo", "main", "m.gguf"},
		{"https://modelscope.cn/models/org/repo/resolve/main/m.gguf", "auto", "modelscope", "gguf", "org/repo", "main", "m.gguf"},
		{"https://modelscope.cn/models/org/repo/tree/main/", "auto", "modelscope", "directory", "org/repo", "main", ""},
	} {
		got, err := ParseResolvableSource(tc.u, tc.kind)
		if err != nil || got.Platform != tc.wantPlat || got.Kind != tc.wantKind || got.Repository != tc.wantRepo || got.Ref != tc.wantRef || got.Path != tc.wantPath {
			t.Errorf("ParseResolvableSource(%q)=(%+v,%v) want platform=%s kind=%s repo=%s ref=%s path=%s", tc.u, got, err, tc.wantPlat, tc.wantKind, tc.wantRepo, tc.wantRef, tc.wantPath)
		}
	}

	for _, bad := range []string{
		"https://www.huggingface.co/org/repo/blob/" + rev + "/m.gguf",
		"https://hf.co/org/repo/blob/" + rev + "/m.gguf",
		"https://www.hf-mirror.com/org/repo/blob/" + rev + "/m.gguf",
		"https://www.modelscope.cn/org/repo/blob/" + rev + "/m.gguf",
		"https://huggingface.co/org/repo/blob/" + rev + "/m.gguf?download=true",
	} {
		if _, err := ParseSource(bad); err == nil {
			t.Errorf("ParseSource(%q) expected strict pinned URL rejection", bad)
		}
	}

	pinnedFile, pinnedDir := "https://huggingface.co/org/repo/blob/"+rev+"/m.gguf", "https://modelscope.cn/org/repo/tree/"+rev
	if !IsPinnedModelURL(pinnedFile) || IsPinnedModelURL("https://huggingface.co/org/repo/blob/main/m.gguf") || IsPinnedModelURL("https://huggingface.co/org/repo/blob/"+rev+"/README.md") {
		t.Fatalf("IsPinnedModelURL mismatch for %q", pinnedFile)
	}
	if !IsPinnedDirectoryURL(pinnedDir) || IsPinnedDirectoryURL(pinnedFile) || IsPinnedDirectoryURL("https://modelscope.cn/org/repo/tree/main") {
		t.Fatalf("IsPinnedDirectoryURL mismatch for %q", pinnedDir)
	}
	if PinnedModelRevision(pinnedFile) != rev || PinnedModelRevision(pinnedDir) != rev || PinnedModelRevision("https://huggingface.co/org/repo/blob/"+strings.ToUpper(rev)+"/m.gguf") != rev || PinnedModelRevision("https://huggingface.co/org/repo/blob/main/m.gguf") != "" {
		t.Fatalf("PinnedModelRevision mismatch")
	}
	if !IsResolvableModelURL("https://www.huggingface.co/org/repo/") || !IsResolvableModelURL("https://modelscope.cn/api/v1/models/org/repo/repo?Revision=master&FilePath=a/b.gguf") || IsResolvableModelURL("http://huggingface.co/org/repo") || IsResolvableModelURL("https://example.com/org/repo") {
		t.Fatalf("IsResolvableModelURL mismatch")
	}
	if !IsSupportedModelURL(pinnedFile) || !IsSupportedModelURL("https://hf.co/org/repo") || !IsSupportedModelURL("https://www.modelscope.cn/models/org/repo/files") || IsSupportedModelURL("https://example.com/org/repo") {
		t.Fatalf("IsSupportedModelURL mismatch")
	}

	body := "GGUF-DATA"
	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/api/models/org/repo/revision/main":
			return httpResp(r, 200, `{"sha":"`+rev+`"}`, nil), nil
		case "/api/models/org/repo/tree/" + rev:
			return httpResp(r, 200, `[{"type":"file","path":"config.json","size":22},{"type":"file","path":"tokenizer.json","size":2},{"type":"file","path":"model.safetensors","size":7}]`, nil), nil
		case "/org/repo/resolve/" + rev + "/m.gguf", "/api/v1/models/org/repo/repo":
			if r.Method == http.MethodHead {
				return httpResp(r, 200, "", map[string]string{"Content-Length": fmt.Sprint(len(body))}), nil
			}
			return httpResp(r, 200, body, map[string]string{"Content-Length": fmt.Sprint(len(body))}), nil
		}
		return httpResp(r, 404, "missing", nil), nil
	})
	for _, tc := range []struct {
		u, kind, hfEndpoint, wantPinned, wantDownload string
	}{
		{"https://hf.co/org/repo/blob/main/m.gguf/", "auto", "", "https://huggingface.co/org/repo/blob/" + rev + "/m.gguf", "https://huggingface.co/org/repo/resolve/" + rev + "/m.gguf"},
		{"https://www.huggingface.co/org/repo", "directory", "", "https://huggingface.co/org/repo/tree/" + rev, "https://huggingface.co/org/repo/tree/" + rev},
		{"https://www.hf-mirror.com/org/repo/blob/main/m.gguf", "auto", "https://" + HFMirrorHost, "https://huggingface.co/org/repo/blob/" + rev + "/m.gguf", "https://" + HFMirrorHost + "/org/repo/resolve/" + rev + "/m.gguf"},
		{"https://www.modelscope.cn/models/org/repo/blob/" + rev + "/m.gguf", "auto", "", "https://modelscope.cn/org/repo/blob/" + rev + "/m.gguf", "https://modelscope.cn/api/v1/models/org/repo/repo?Revision=" + rev + "&FilePath=m.gguf"},
	} {
		res, err := ResolveModelURLTyped(context.Background(), ModelResolveOptions{URL: tc.u, Kind: tc.kind, HFEndpoint: tc.hfEndpoint, Client: hc})
		if err != nil || res.PinnedURL != tc.wantPinned || res.DownloadURL != tc.wantDownload || res.Revision != rev {
			t.Errorf("ResolveModelURLTyped(%q)=(%+v,%v) want pinned=%q download=%q", tc.u, res, err, tc.wantPinned, tc.wantDownload)
		}
	}
}
