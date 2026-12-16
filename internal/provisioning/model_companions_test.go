package provisioning

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"inferyard/internal/catalog"
	"inferyard/internal/config"
)

func TestAcquireModelWithPLECompanionAndResolve(t *testing.T) {
	revMain := strings.Repeat("a", 40)
	revPLE := strings.Repeat("b", 40)
	mainBody := []byte("fable-main-gguf-payload")
	pleBody := []byte("fable-ple-engram-table-payload")
	pleSize := int64(len(pleBody))
	pleSHA := testSHA256(pleBody)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/fable/resolve/" + revMain + "/Fable-Q4_K_M.gguf":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(mainBody)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(mainBody)
			}
		case "/org/ple/resolve/" + revPLE + "/Qwen4-PLE-Q8_0.gguf":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(pleBody)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(pleBody)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := newMockClientForServer(t, srv)

	outDir := filepath.Join(t.TempDir(), "fable-out")
	res, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:        fmt.Sprintf("https://huggingface.co/org/fable/blob/%s/Fable-Q4_K_M.gguf", revMain),
		OutDir:        outDir,
		RequirePinned: true,
		Companions: []ModelCompanionSpec{{
			Role:           "ple",
			Filename:       "Qwen4-PLE-Q8_0.gguf",
			SourceURL:      fmt.Sprintf("https://huggingface.co/org/ple/blob/%s/Qwen4-PLE-Q8_0.gguf", revPLE),
			ExpectedSize:   &pleSize,
			ExpectedSHA256: pleSHA,
		}},
		Client: client,
	})
	if err != nil {
		t.Fatalf("AcquireModel with PLE companion failed: %v", err)
	}
	if res["bytes"] != int64(len(mainBody)+len(pleBody)) {
		t.Fatalf("combined bytes = %v, want %d", res["bytes"], len(mainBody)+len(pleBody))
	}
	if res["primary_sha256"] != testSHA256(mainBody) {
		t.Fatalf("primary_sha256 = %v, want %s", res["primary_sha256"], testSHA256(mainBody))
	}
	modelPath, _ := res["model"].(string)
	if !strings.HasSuffix(modelPath, "Fable-Q4_K_M.gguf") {
		t.Fatalf("unexpected model path: %q", modelPath)
	}

	// On-disk resolution via config.ResolveModelCompanions must find the downloaded PLE file.
	resolved := config.ResolveModelCompanions(modelPath)
	if resolved.HasMissingPLE() || len(resolved.PLEPaths) != 1 || filepath.Base(resolved.PLEPaths[0]) != "Qwen4-PLE-Q8_0.gguf" {
		t.Fatalf("ResolveModelCompanions = %+v, want 1 PLE path", resolved)
	}

	// Bad companion checksum must fail cleanly without leaving source.json.
	badOut := filepath.Join(t.TempDir(), "bad-sha")
	_, err = AcquireModel(context.Background(), ModelAcquireOptions{
		Source:        fmt.Sprintf("https://huggingface.co/org/fable/blob/%s/Fable-Q4_K_M.gguf", revMain),
		OutDir:        badOut,
		RequirePinned: true,
		Companions: []ModelCompanionSpec{{
			Role:           "ple",
			Filename:       "Qwen4-PLE-Q8_0.gguf",
			SourceURL:      fmt.Sprintf("https://huggingface.co/org/ple/blob/%s/Qwen4-PLE-Q8_0.gguf", revPLE),
			ExpectedSHA256: strings.Repeat("0", 64),
		}},
		Client: client,
	})
	var prepErr *PreparationError
	if !errors.As(err, &prepErr) || prepErr.Reason != "checksum_mismatch" {
		t.Fatalf("expected checksum_mismatch on bad companion sha, got %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(badOut, "source.json")); !os.IsNotExist(statErr) {
		t.Fatalf("source.json should not exist after checksum failure")
	}
}

func TestAcquireShardedGGUFWithCompanionShardOverride(t *testing.T) {
	rev := strings.Repeat("d", 40)
	s1Body := []byte("gsq-rco-shard-1-weights")
	ngramBody := []byte("shared-ngram-q8-table")
	ngramSHA := testSHA256(ngramBody)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ista/gsq/resolve/" + rev + "/GSQ-IQ3_S-00001-of-00002.gguf":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(s1Body)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(s1Body)
			}
		case "/ista/gsq/resolve/" + rev + "/ngram/Qwen4-ngram-Q8_0.gguf":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(ngramBody)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(ngramBody)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := newMockClientForServer(t, srv)

	outDir := filepath.Join(t.TempDir(), "gsq-out")
	res, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:        fmt.Sprintf("https://huggingface.co/ista/gsq/blob/%s/GSQ-IQ3_S-00001-of-00002.gguf", rev),
		OutDir:        outDir,
		RequirePinned: true,
		Companions: []ModelCompanionSpec{{
			Role:           "ple",
			Filename:       "GSQ-IQ3_S-00002-of-00002.gguf",
			SourceURL:      fmt.Sprintf("https://huggingface.co/ista/gsq/blob/%s/ngram/Qwen4-ngram-Q8_0.gguf", rev),
			ExpectedSHA256: ngramSHA,
		}},
		Client: client,
	})
	if err != nil {
		t.Fatalf("AcquireModel sharded with companion override failed: %v", err)
	}
	if res["bytes"] != int64(len(s1Body)+len(ngramBody)) {
		t.Fatalf("combined bytes = %v, want %d", res["bytes"], len(s1Body)+len(ngramBody))
	}
	gotS2, err := os.ReadFile(filepath.Join(outDir, "GSQ-IQ3_S-00002-of-00002.gguf"))
	if err != nil || string(gotS2) != string(ngramBody) {
		t.Fatalf("shard 2 file mismatch: err=%v body=%q", err, string(gotS2))
	}
	rawSrc, err := os.ReadFile(filepath.Join(outDir, "source.json"))
	if err != nil {
		t.Fatalf("read source.json: %v", err)
	}
	var srcDoc map[string]any
	if err := json.Unmarshal(rawSrc, &srcDoc); err != nil {
		t.Fatalf("parse source.json: %v", err)
	}
	if srcDoc["kind"] != "gguf_sharded" || srcDoc["primary_sha256"] != testSHA256(s1Body) {
		t.Fatalf("unexpected sharded source.json: %+v", srcDoc)
	}
	// Shard-2 companion must not produce redundant --ple args.
	resolved := config.ResolveModelCompanions(filepath.Join(outDir, "GSQ-IQ3_S-00001-of-00002.gguf"))
	if len(resolved.PresentPaths) != 1 || len(resolved.PLEPaths) != 0 || resolved.HasMissingPLE() {
		t.Fatalf("sharded companion resolved unexpectedly: %+v", resolved)
	}
}

func TestPreflightModelAcquireRejectsInvalidCompanionSpecs(t *testing.T) {
	rev := strings.Repeat("e", 40)
	primary := fmt.Sprintf("https://huggingface.co/org/repo/blob/%s/Main.gguf", rev)
	cases := []struct {
		name string
		comp ModelCompanionSpec
	}{
		{"bad role", ModelCompanionSpec{Role: "unknown", SourceURL: fmt.Sprintf("https://huggingface.co/org/ple/blob/%s/PLE.gguf", rev)}},
		{"traversal filename", ModelCompanionSpec{Role: "ple", Filename: "../PLE.gguf", SourceURL: fmt.Sprintf("https://huggingface.co/org/ple/blob/%s/PLE.gguf", rev)}},
		{"colliding filename", ModelCompanionSpec{Role: "ple", Filename: "Main.gguf", SourceURL: fmt.Sprintf("https://huggingface.co/org/ple/blob/%s/PLE.gguf", rev)}},
		{"unpinned companion", ModelCompanionSpec{Role: "ple", SourceURL: "https://huggingface.co/org/ple/blob/main/PLE.gguf"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := PreflightModelAcquire(ModelAcquireOptions{
				Source:        primary,
				OutDir:        filepath.Join(t.TempDir(), "out"),
				RequirePinned: true,
				Companions:    []ModelCompanionSpec{tc.comp},
			})
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return fn(req) }

func bytesHTTPResponse(req *http.Request, status int, body []byte) *http.Response {
	hdr := make(http.Header)
	hdr.Set("Content-Length", fmt.Sprintf("%d", len(body)))
	return &http.Response{
		StatusCode:    status,
		Header:        hdr,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func TestAcquireModelCompanionCredentialIsolationAndPlatformSelection(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	t.Setenv("INFERYARD_BUNDLED_CATALOG_PATH", "")
	t.Setenv("TEST_HF_COMPANION_TOKEN", "hf-secret-token")
	revMain := strings.Repeat("a", 40)
	revPLE := strings.Repeat("b", 40)
	mainBody := []byte("hf-primary-model-bytes")
	pleBody := []byte("ms-companion-ple-bytes")

	var mu sync.Mutex
	var hfAuth, msAuth, msHits int
	client, err := NewHTTPClientWithTransport("", defaultTransferTimeout, roundTripFunc(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		authPresent := r.Header.Get("Authorization") != ""
		switch r.URL.Host {
		case "huggingface.co":
			if authPresent {
				hfAuth++
			}
			if strings.HasSuffix(r.URL.Path, "/Main.gguf") {
				if r.Method == http.MethodHead {
					return bytesHTTPResponse(r, http.StatusOK, nil), nil
				}
				return bytesHTTPResponse(r, http.StatusOK, mainBody), nil
			}
			if strings.HasSuffix(r.URL.Path, "/PLE.gguf") {
				if r.Method == http.MethodHead {
					return bytesHTTPResponse(r, http.StatusOK, nil), nil
				}
				return bytesHTTPResponse(r, http.StatusOK, pleBody), nil
			}
		case "modelscope.cn":
			msHits++
			if authPresent {
				msAuth++
			}
			if r.Method == http.MethodHead {
				return bytesHTTPResponse(r, http.StatusOK, nil), nil
			}
			return bytesHTTPResponse(r, http.StatusOK, pleBody), nil
		}
		return bytesHTTPResponse(r, http.StatusNotFound, nil), nil
	}))
	if err != nil {
		t.Fatal(err)
	}

	// 1. Explicit cross-platform companion (HF primary + ModelScope companion) must NEVER receive primary HF token.
	out1 := filepath.Join(t.TempDir(), "cross-origin")
	_, err = AcquireModel(context.Background(), ModelAcquireOptions{
		Source:         fmt.Sprintf("https://huggingface.co/org/main/blob/%s/Main.gguf", revMain),
		OutDir:         out1,
		TokenEnv:       "TEST_HF_COMPANION_TOKEN",
		RequirePinned:  true,
		ExpectedSHA256: testSHA256(mainBody),
		Companions: []ModelCompanionSpec{{
			Role:           "ple",
			Filename:       "PLE.gguf",
			SourceURL:      fmt.Sprintf("https://modelscope.cn/org/ple/blob/%s/PLE.gguf", revPLE),
			ExpectedSHA256: testSHA256(pleBody),
		}},
		Client: client,
	})
	if err != nil {
		t.Fatalf("cross-platform companion acquire failed: %v", err)
	}
	if hfAuth == 0 {
		t.Fatal("expected primary HF request to include auth token")
	}
	if msHits == 0 || msAuth != 0 {
		t.Fatalf("cross-platform ModelScope companion must not receive HF token: msHits=%d msAuth=%d", msHits, msAuth)
	}

	// 2. Explicit HF catalog URL paired with Mirror="modelscope" must keep companion on HF (no cross-origin switch).
	doc, _, err := catalog.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	fable, ok := catalog.FindArtifactByIDOrURL(doc, "model-qwen4-35b-a3b-fable5-coding-q4km")
	if !ok {
		t.Fatal("Fable artifact not found in embedded catalog")
	}
	hfURL, _, _, _ := catalog.ArtifactURLs(*fable)
	pre, err := preflightModelAcquire(ModelAcquireOptions{
		Source:        hfURL,
		Mirror:        "modelscope",
		OutDir:        filepath.Join(t.TempDir(), "explicit-hf"),
		RequirePinned: true,
	})
	if err != nil {
		t.Fatalf("preflight explicit HF URL with modelscope mirror failed: %v", err)
	}
	if len(pre.companions) != 1 || pre.companions[0].source.Platform != "huggingface" {
		t.Fatalf("explicit HF URL should resolve HF companion, got %+v", pre.companions)
	}
}

func TestAcquireModelEnforcesPrimarySHA256OnFreshAndResume(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	t.Setenv("INFERYARD_BUNDLED_CATALOG_PATH", "")
	revMain := strings.Repeat("1", 40)
	revPLE := strings.Repeat("2", 40)
	goodMain := []byte("real-primary-gguf-payload-012345")
	badMain := []byte("FAKE-primary-gguf-payload-012345")
	pleBody := []byte("real-ple-companion-payload-67890")
	pleSize := int64(len(pleBody))
	wantMainSHA := testSHA256(goodMain)
	wantPLESHA := testSHA256(pleBody)

	failPLEOnce := true
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/fable/resolve/" + revMain + "/Main.gguf":
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(badMain)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(badMain)
			}
		case "/org/ple/resolve/" + revPLE + "/PLE.gguf":
			if failPLEOnce && r.Method != http.MethodHead {
				failPLEOnce = false
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Length", fmt.Sprintf("%d", len(pleBody)))
			if r.Method != http.MethodHead {
				_, _ = w.Write(pleBody)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	compSpec := []ModelCompanionSpec{{
		Role:           "ple",
		Filename:       "PLE.gguf",
		SourceURL:      fmt.Sprintf("https://huggingface.co/org/ple/blob/%s/PLE.gguf", revPLE),
		ExpectedSize:   &pleSize,
		ExpectedSHA256: wantPLESHA,
	}}
	primaryURL := fmt.Sprintf("https://huggingface.co/org/fable/blob/%s/Main.gguf", revMain)

	// 1. Fresh download with tampered primary fails with checksum_mismatch and does not publish.
	outFresh := filepath.Join(t.TempDir(), "fresh-bad")
	_, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:         primaryURL,
		OutDir:         outFresh,
		RequirePinned:  true,
		ExpectedSHA256: wantMainSHA,
		Companions:     compSpec,
		HFEndpoint:     srv.URL,
		Client:         newMockClientForServer(t, srv),
	})
	var prep *PreparationError
	if !errors.As(err, &prep) || prep.Reason != "checksum_mismatch" {
		t.Fatalf("fresh bad primary: got err=%v, want checksum_mismatch", err)
	}
	if _, statErr := os.Stat(filepath.Join(outFresh, "Main.gguf")); !os.IsNotExist(statErr) {
		t.Fatalf("bad primary must not be published, statErr=%v", statErr)
	}

	// 2. Resume after companion interruption with corrupted primary .part on disk also fails with checksum_mismatch.
	outResume := filepath.Join(t.TempDir(), "resume-bad")
	if err := os.MkdirAll(outResume, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outResume, "Main.gguf.part"), badMain, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = AcquireModel(context.Background(), ModelAcquireOptions{
		Source:         primaryURL,
		OutDir:         outResume,
		Resume:         true,
		RequirePinned:  true,
		ExpectedSHA256: wantMainSHA,
		Companions:     compSpec,
		HFEndpoint:     srv.URL,
		Client:         newMockClientForServer(t, srv),
	})
	if !errors.As(err, &prep) || prep.Reason != "checksum_mismatch" {
		t.Fatalf("resume bad primary: got err=%v, want checksum_mismatch", err)
	}
	if _, statErr := os.Stat(filepath.Join(outResume, "Main.gguf")); !os.IsNotExist(statErr) {
		t.Fatalf("resumed bad primary must not be published, statErr=%v", statErr)
	}

	// 3. Catalog lookup populates primaryExpectedSHA256 automatically for Fable (HF, ModelScope, and ID).
	doc, _, err := catalog.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	fable, ok := catalog.FindArtifactByIDOrURL(doc, "model-qwen4-35b-a3b-fable5-coding-q4km")
	if !ok || fable.SHA256 == "" {
		t.Fatal("Fable artifact or SHA256 missing from embedded catalog")
	}
	_, _, msURL, _ := catalog.ArtifactURLs(*fable)
	for _, src := range []string{"model-qwen4-35b-a3b-fable5-coding-q4km", msURL} {
		pre, err := preflightModelAcquire(ModelAcquireOptions{
			Source: src,
			OutDir: filepath.Join(t.TempDir(), "preflight-sha"),
		})
		if err != nil {
			t.Fatalf("preflight(%s) failed: %v", src, err)
		}
		if pre.primaryExpectedSHA256 != fable.SHA256 {
			t.Fatalf("preflight(%s) primaryExpectedSHA256=%q, want %q", src, pre.primaryExpectedSHA256, fable.SHA256)
		}
	}
}

func TestFindCatalogArtifactMatchesHFMirrorPinnedURLs(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	t.Setenv("INFERYARD_BUNDLED_CATALOG_PATH", "")
	doc, _, err := catalog.LoadEmbedded()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{
		"model-qwen4-35b-a3b-fable5-coding-q4km",
		"model-qwen4-35b-a3b-gsq-rco-iq3s",
	} {
		art, ok := catalog.FindArtifactByIDOrURL(doc, id)
		if !ok || len(art.CompanionFiles) == 0 {
			t.Fatalf("expected catalog artifact %s with companions", id)
		}
		hfURL, _, _, _ := catalog.ArtifactURLs(*art)
		mirrorBlobURL := strings.Replace(hfURL, "https://huggingface.co/", "https://hf-mirror.com/", 1)
		mirrorResolveURL := strings.Replace(mirrorBlobURL, "/blob/", "/resolve/", 1)
		for _, candidate := range []string{mirrorBlobURL, mirrorResolveURL} {
			matched, ok := FindCatalogArtifactByURLOrID(doc, candidate, "")
			if !ok || matched.ID != id {
				t.Fatalf("FindCatalogArtifactByURLOrID(%q) = (%+v, %v), want %s", candidate, matched, ok, id)
			}
			comps := ResolveCatalogCompanions(doc, candidate, "")
			if len(comps) != len(art.CompanionFiles) {
				t.Fatalf("ResolveCatalogCompanions(%q) len = %d, want %d", candidate, len(comps), len(art.CompanionFiles))
			}
		}
		pre, err := preflightModelAcquire(ModelAcquireOptions{
			Source:        mirrorBlobURL,
			OutDir:        filepath.Join(t.TempDir(), "mirror-"+id),
			RequirePinned: true,
		})
		if err != nil {
			t.Fatalf("preflightModelAcquire(%q) failed: %v", mirrorBlobURL, err)
		}
		if len(pre.companions) != len(art.CompanionFiles) {
			t.Fatalf("preflight(%q) companions=%d, want %d", mirrorBlobURL, len(pre.companions), len(art.CompanionFiles))
		}
	}
}
