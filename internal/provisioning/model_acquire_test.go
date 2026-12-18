package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/internal/catalog"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

type rewriteHostRT struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt *rewriteHostRT) RoundTrip(req *http.Request) (*http.Response, error) {
	cloned := req.Clone(req.Context())
	cloned.URL.Scheme = rt.target.Scheme
	cloned.URL.Host = rt.target.Host
	return rt.base.RoundTrip(cloned)
}

func newMockClientForServer(t *testing.T, srv *httptest.Server) *HTTPClient {
	t.Helper()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	c, err := NewHTTPClientWithTransport("", 15*time.Second, &rewriteHostRT{target: u, base: srv.Client().Transport})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRewriteModelScopeLegacyURLAndResolve(t *testing.T) {
	rev := strings.Repeat("a", 40)
	legacy := "https://modelscope.cn/api/v1/models/Qwen/Qwen3-0.6B-GGUF/repo?Revision=master&FilePath=sub/model%201.gguf"
	gotLegacy := RewriteModelScopeLegacyURL(legacy)
	wantLegacy := "https://modelscope.cn/Qwen/Qwen3-0.6B-GGUF/blob/master/sub/model%201.gguf"
	if gotLegacy != wantLegacy {
		t.Fatalf("RewriteModelScopeLegacyURL = %q, want %q", gotLegacy, wantLegacy)
	}
	if unchanged := RewriteModelScopeLegacyURL("https://huggingface.co/org/repo/blob/main/m.gguf"); unchanged != "https://huggingface.co/org/repo/blob/main/m.gguf" {
		t.Fatalf("unexpected rewrite of HF URL: %q", unchanged)
	}

	// Real HTTPS server via HF_ENDPOINT tests ResolveModelURL over TLS sockets.
	hfSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/org/repo/revision/main":
			_, _ = fmt.Fprintf(w, `{"sha":"%s"}`, rev)
		case "/org/repo/resolve/" + rev + "/tiny.gguf":
			w.Header().Set("Content-Length", "4096")
			w.WriteHeader(http.StatusOK)
		case "/api/models/org/dir-repo/tree/" + rev:
			_, _ = w.Write([]byte(`[{"type":"file","path":"config.json","size":12},{"type":"file","path":"tokenizer.json","size":24},{"type":"file","path":"model.safetensors","size":100},{"type":"file","path":"README.md","size":5}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer hfSrv.Close()
	t.Setenv("HF_ENDPOINT", hfSrv.URL)
	hfClient, err := NewHTTPClientWithTransport("", 10*time.Second, hfSrv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}

	res, err := ResolveModelURL(context.Background(), ModelResolveOptions{
		URL: "https://huggingface.co/org/repo/blob/main/tiny.gguf", Client: hfClient,
	})
	if err != nil {
		t.Fatalf("ResolveModelURL HF GGUF failed: %v", err)
	}
	if res["definition"] != "model-resolve.v1" || res["revision"] != rev || res["bytes"] != int64(4096) || res["already_pinned"] != false {
		t.Fatalf("unexpected HF resolve result: %+v", res)
	}
	if _, hasKind := res["kind"]; hasKind {
		t.Fatalf("file resolve must omit kind key, got %+v", res)
	}

	dirRes, err := ResolveModelURL(context.Background(), ModelResolveOptions{
		URL: "https://huggingface.co/org/dir-repo/tree/" + rev, Client: hfClient,
	})
	if err != nil {
		t.Fatalf("ResolveModelURL HF dir failed: %v", err)
	}
	assets, _ := dirRes["directory_assets"].(map[string]int64)
	if dirRes["kind"] != "directory" || dirRes["already_pinned"] != true || dirRes["bytes"] != int64(141) || len(assets) != 3 {
		t.Fatalf("unexpected HF dir resolve: %+v", dirRes)
	}
}

func TestAcquireSingleGGUFNinferAndUnpinned(t *testing.T) {
	rev := strings.Repeat("b", 40)
	ggufData := distinctPayload(128 * 1024)
	ninferData := []byte("NINFER\x00\x03mock-ninfer-payload")

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/models/org/repo/revision/main":
			_, _ = fmt.Fprintf(w, `{"sha":"%s"}`, rev)
		case "/org/repo/resolve/" + rev + "/tiny.gguf":
			w.Header().Set("Content-Length", strconv.Itoa(len(ggufData)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(ggufData)
			}
		case "/org/repo/resolve/" + rev + "/model.ninfer":
			w.Header().Set("Content-Length", strconv.Itoa(len(ninferData)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(ninferData)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	t.Setenv("HF_ENDPOINT", srv.URL)
	client, _ := NewHTTPClientWithTransport("", 10*time.Second, srv.Client().Transport)

	outGGUF := filepath.Join(t.TempDir(), "single-gguf")
	var progressBuf bytes.Buffer
	got, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source: "https://huggingface.co/org/repo/resolve/main/tiny.gguf", OutDir: outGGUF,
		ProgressStream: &progressBuf, Client: client,
	})
	if err != nil {
		t.Fatalf("AcquireModel unpinned GGUF failed: %v", err)
	}
	if got["bytes"] != int64(len(ggufData)) || got["sha256"] != testSHA256(ggufData) {
		t.Fatalf("unexpected single GGUF result: %+v", got)
	}
	rawSrc, err := os.ReadFile(filepath.Join(outGGUF, "source.json"))
	if err != nil {
		t.Fatalf("missing source.json: %v", err)
	}
	var srcDoc map[string]any
	_ = json.Unmarshal(rawSrc, &srcDoc)
	if srcDoc["definition"] != ModelSourceDefinitionV3 || srcDoc["revision"] != rev || srcDoc["sha256"] != testSHA256(ggufData) {
		t.Fatalf("unexpected source.json: %+v", srcDoc)
	}
	if !strings.Contains(progressBuf.String(), `"event":"transfer.progress"`) {
		t.Fatalf("expected progress JSONL events, got %q", progressBuf.String())
	}

	// Single .ninfer acquire + kind mismatch rejection.
	outNF := filepath.Join(t.TempDir(), "single-ninfer")
	nfGot, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source: fmt.Sprintf("https://huggingface.co/org/repo/blob/%s/model.ninfer", rev),
		OutDir: outNF, Kind: "ninfer", Client: client,
	})
	if err != nil || nfGot["sha256"] != testSHA256(ninferData) {
		t.Fatalf("AcquireModel .ninfer failed: got=%+v err=%v", nfGot, err)
	}
	if _, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source: fmt.Sprintf("https://huggingface.co/org/repo/blob/%s/tiny.gguf", rev),
		OutDir: filepath.Join(t.TempDir(), "wrong-kind"), Kind: "ninfer", Client: client,
	}); err == nil {
		t.Fatal("expected invalid_model_source for kind=ninfer with .gguf URL")
	}
}

func TestAcquireShardedGGUF(t *testing.T) {
	rev := strings.Repeat("c", 40)
	s1 := distinctPayload(70 * 1024)
	s2 := distinctPayload(50 * 1024)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var data []byte
		switch r.URL.Path {
		case "/org/split/resolve/" + rev + "/Q4/Demo-00001-of-00002.gguf":
			data = s1
		case "/org/split/resolve/" + rev + "/Q4/Demo-00002-of-00002.gguf":
			data = s2
		default:
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	}))
	defer srv.Close()
	t.Setenv("HF_ENDPOINT", srv.URL)
	client, _ := NewHTTPClientWithTransport("", 10*time.Second, srv.Client().Transport)

	outDir := filepath.Join(t.TempDir(), "sharded")
	res, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source: fmt.Sprintf("https://huggingface.co/org/split/blob/%s/Q4/Demo-00002-of-00002.gguf", rev),
		OutDir: outDir, Client: client,
	})
	if err != nil {
		t.Fatalf("AcquireModel sharded GGUF failed: %v", err)
	}
	if res["kind"] != "gguf" || res["bytes"] != int64(len(s1)+len(s2)) || !strings.HasSuffix(res["model"].(string), "Demo-00001-of-00002.gguf") {
		t.Fatalf("unexpected sharded result: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(outDir, "model-assets.json")); !os.IsNotExist(err) {
		t.Fatalf("model-assets.json must not be written, got err=%v", err)
	}
	wantEntries := []map[string]any{
		{"path": "Demo-00001-of-00002.gguf", "sha256": testSHA256(s1), "size": int64(len(s1))},
		{"path": "Demo-00002-of-00002.gguf", "sha256": testSHA256(s2), "size": int64(len(s2))},
	}
	wantDigest, _ := canonicaljson.Digest(wantEntries, true)
	if res["sha256"] != wantDigest {
		t.Fatalf("bundle sha256 mismatch: got %v want %s", res["sha256"], wantDigest)
	}
	rawSrc, _ := os.ReadFile(filepath.Join(outDir, "source.json"))
	var srcDoc map[string]any
	_ = json.Unmarshal(rawSrc, &srcDoc)
	if srcDoc["kind"] != "gguf_sharded" || srcDoc["path"] != "Q4/Demo-00001-of-00002.gguf" || srcDoc["sha256"] != wantDigest {
		t.Fatalf("unexpected sharded source.json: %+v", srcDoc)
	}
}

func TestAcquireDirectoryModelValidationAndResume(t *testing.T) {
	rev := strings.Repeat("d", 40)
	files := map[string][]byte{
		"config.json":           []byte(`{"model_type":"qwen3"}` + "\n"),
		"tokenizer_config.json": []byte(`{"chat_template":"{{ messages }}"}` + "\n"),
		"model.safetensors":     append([]byte("SAFETENSORS_"), distinctPayload(32*1024)...),
	}
	var failWeights atomic.Bool
	failWeights.Store(true)

	msSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/incomplete/repo/files"):
			_, _ = w.Write([]byte(`{"Success":true,"Data":{"Files":[{"Type":"blob","Path":"config.json","Size":10}]}}`))
		case strings.HasSuffix(r.URL.Path, "/escape/repo/files"):
			_, _ = w.Write([]byte(`{"Success":true,"Data":{"Files":[{"Type":"blob","Path":"../escape.safetensors","Size":10}]}}`))
		case strings.HasSuffix(r.URL.Path, "/good/repo/files"):
			list := make([]map[string]any, 0, len(files))
			for rel, body := range files {
				list = append(list, map[string]any{"Type": "blob", "Path": rel, "Size": len(body), "Sha256": testSHA256(body)})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"Success": true, "Data": map[string]any{"Files": list}})
		case strings.HasSuffix(r.URL.Path, "/good/repo"):
			fp := r.URL.Query().Get("FilePath")
			body, ok := files[fp]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			if fp == "model.safetensors" && failWeights.Load() {
				w.Header().Set("Content-Length", strconv.Itoa(len(body)))
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(body[:1024])
				return // truncated stream forces resume
			}
			if rng := r.Header.Get("Range"); rng != "" {
				start, end, _ := parseTestRange(rng, len(body))
				chunk := body[start : end+1]
				w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(body)))
				w.Header().Set("Content-Length", strconv.Itoa(len(chunk)))
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(chunk)
				return
			}
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(body)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer msSrv.Close()
	msClient := newMockClientForServer(t, msSrv)

	// Incomplete directory & traversal rejection.
	for _, tc := range []struct{ repo, wantCause string }{
		{"org/incomplete", "incomplete_model_directory"},
		{"org/escape", "invalid_directory_entry"},
	} {
		_, err := AcquireModel(context.Background(), ModelAcquireOptions{
			Source: fmt.Sprintf("https://modelscope.cn/%s/tree/%s", tc.repo, rev),
			OutDir: filepath.Join(t.TempDir(), tc.wantCause), Client: msClient,
		})
		var prep *PreparationError
		if !errors.As(err, &prep) || prep.Details["failure_cause"] != tc.wantCause {
			t.Fatalf("%s: expected cause %s, got %v", tc.repo, tc.wantCause, err)
		}
	}

	// Resumable ModelScope directory acquire with SHA-256 verification.
	outDir := filepath.Join(t.TempDir(), "ms-dir")
	treeURL := fmt.Sprintf("https://modelscope.cn/org/good/tree/%s", rev)
	if _, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source: treeURL, OutDir: outDir, Resume: true, Client: msClient,
	}); err == nil {
		t.Fatal("expected first truncated attempt to fail")
	}
	failWeights.Store(false)
	res, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source: treeURL, OutDir: outDir, Resume: true, Client: msClient,
	})
	if err != nil {
		t.Fatalf("resumed directory acquire failed: %v", err)
	}
	if res["kind"] != "directory" || res["files"] != 3 {
		t.Fatalf("unexpected directory acquire result: %+v", res)
	}
	for rel, want := range files {
		got, err := os.ReadFile(filepath.Join(outDir, rel))
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("file %s mismatch (err=%v)", rel, err)
		}
	}
}

func TestCatalogArtifactIDResolutionAndPolystrataRejection(t *testing.T) {
	doc, _, _, err := catalog.LoadBestCatalog()
	if err != nil || doc == nil {
		t.Fatalf("LoadBestCatalog failed: %v", err)
	}
	var directArtID, msArtID, psArtID string
	for _, m := range doc.Models {
		for _, a := range m.Artifacts {
			hfURL, _, msURL, _ := catalog.ArtifactURLs(a)
			if directArtID == "" && hfURL != "" {
				directArtID = a.ID
			}
			if msArtID == "" && msURL != "" {
				msArtID = a.ID
			}
			if psArtID == "" && hfURL == "" && msURL == "" && a.Sources.Polystrata != nil && a.Sources.Polystrata.Family != "" {
				psArtID = a.ID
			}
		}
	}
	if directArtID != "" {
		u, err := ResolveCatalogArtifactURL(directArtID, "huggingface")
		if err != nil || !strings.HasPrefix(u, "https://huggingface.co/") {
			t.Fatalf("HF catalog lookup %s -> %q, %v", directArtID, u, err)
		}
	}
	if msArtID != "" {
		u, err := ResolveCatalogArtifactURL(msArtID, "modelscope")
		if err != nil || !strings.HasPrefix(u, "https://modelscope.cn/") {
			t.Fatalf("ModelScope catalog lookup %s -> %q, %v", msArtID, u, err)
		}
	}
	if psArtID != "" {
		_, err := AcquireModel(context.Background(), ModelAcquireOptions{
			Source: psArtID, OutDir: filepath.Join(t.TempDir(), "ps"),
		})
		var ce *evidence.ContractError
		if !errors.As(err, &ce) || ce.Field != "model_source" || !strings.Contains(ce.Reason, "acquire-polystrata") {
			t.Fatalf("expected ContractError(model_source) for PolyStrata artifact %s, got %v", psArtID, err)
		}
	}
}
