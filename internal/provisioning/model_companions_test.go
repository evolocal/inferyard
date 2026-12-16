package provisioning

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
