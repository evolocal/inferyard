package remotenode

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/internal/provisioning"
	"inferyard/studio/internal/remote"
)

func sha256HexBytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func waitDownloadRecord(t *testing.T, mgr *DownloadManager, taskID string, doneCh <-chan struct{}) DownloadRecord {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		for _, rec := range mgr.List() {
			if rec.TaskID == taskID && rec.FinishedAt != nil {
				return rec
			}
		}
		select {
		case <-doneCh:
		case <-time.After(20 * time.Millisecond):
		}
	}
	t.Fatalf("download task %s did not finish in time", taskID)
	return DownloadRecord{}
}

func TestDownloadManagerModelWithCompanionAndPrimarySHA256(t *testing.T) {
	t.Setenv("HF_ENDPOINT", "")
	rev := strings.Repeat("d", 40)
	compRev := strings.Repeat("e", 40)
	mainPayload := []byte("GGUF-main-model-weights-payload")
	plePayload := []byte("GGUF-ple-table-weights-payload-extra")
	mainSHA := sha256HexBytes(mainPayload)
	pleSHA := sha256HexBytes(plePayload)

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/org/main-repo/resolve/" + rev + "/main.gguf":
			w.Header().Set("Content-Length", strconv.Itoa(len(mainPayload)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(mainPayload)
			}
		case "/org/ple-repo/resolve/" + compRev + "/ple.gguf":
			w.Header().Set("Content-Length", strconv.Itoa(len(plePayload)))
			w.WriteHeader(http.StatusOK)
			if r.Method != http.MethodHead {
				_, _ = w.Write(plePayload)
			}
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := provisioning.NewHTTPClientWithTransport("", 10*time.Second, srv.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}

	stateDir := t.TempDir()
	wsDir := defaultWorkspaceDir(stateDir)
	if err := os.MkdirAll(wsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	doneCh := make(chan struct{}, 8)
	mgr := newDownloadManager(stateDir, NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir}), nil, func(frame remote.ControlV2Frame) {
		if frame.Event == remote.EventDownloadUpdated {
			select {
			case doneCh <- struct{}{}:
			default:
			}
		}
	}, "", &sync.Mutex{})
	mgr.httpClient = client
	defer mgr.Close()

	companions := []any{
		map[string]any{
			"role":            "ple",
			"filename":        "ple.gguf",
			"source_url":      "https://huggingface.co/org/ple-repo/blob/" + compRev + "/ple.gguf",
			"expected_size":   int64(len(plePayload)),
			"expected_sha256": pleSHA,
		},
	}

	// 1. Matching primary expected_sha256 succeeds and persists both files + source.json companions.
	rec, rpcErr := mgr.Start(map[string]any{
		"kind":            "model",
		"title":           "fable-remote",
		"source":          "huggingface",
		"source_url":      "https://huggingface.co/org/main-repo/blob/" + rev + "/main.gguf",
		"out_name":        "fable-ok",
		"hf_endpoint":     srv.URL,
		"expected_sha256": mainSHA,
		"companions":      companions,
	})
	if rpcErr != nil {
		t.Fatalf("Start failed: %+v", rpcErr)
	}
	finalOK := waitDownloadRecord(t, mgr, rec.TaskID, doneCh)
	if finalOK.State != "done" || finalOK.DownloadedBytes != int64(len(mainPayload)+len(plePayload)) {
		t.Fatalf("unexpected final ok record: %+v", finalOK)
	}
	outDir := filepath.Join(wsDir, "models", "fable-ok")
	if got, err := os.ReadFile(filepath.Join(outDir, "main.gguf")); err != nil || string(got) != string(mainPayload) {
		t.Fatalf("main.gguf mismatch: err=%v got=%q", err, string(got))
	}
	if got, err := os.ReadFile(filepath.Join(outDir, "ple.gguf")); err != nil || string(got) != string(plePayload) {
		t.Fatalf("ple.gguf mismatch: err=%v got=%q", err, string(got))
	}
	rawSource, err := os.ReadFile(filepath.Join(outDir, "source.json"))
	if err != nil {
		t.Fatalf("read source.json: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(rawSource, &doc); err != nil {
		t.Fatalf("parse source.json: %v", err)
	}
	if doc["primary_sha256"] != mainSHA {
		t.Fatalf("source.json primary_sha256 = %v, want %s", doc["primary_sha256"], mainSHA)
	}
	compList, _ := doc["companions"].([]any)
	if len(compList) != 1 {
		t.Fatalf("source.json companions len = %d, want 1", len(compList))
	}

	// 2. Mismatched expected_sha256 fails with checksum_mismatch.
	recBad, rpcErr := mgr.Start(map[string]any{
		"kind":            "model",
		"title":           "fable-bad-sha",
		"source":          "huggingface",
		"source_url":      "https://huggingface.co/org/main-repo/blob/" + rev + "/main.gguf",
		"out_name":        "fable-bad-sha",
		"hf_endpoint":     srv.URL,
		"expected_sha256": strings.Repeat("0", 64),
		"companions":      companions,
	})
	if rpcErr != nil {
		t.Fatalf("Start bad-sha failed: %+v", rpcErr)
	}
	finalBad := waitDownloadRecord(t, mgr, recBad.TaskID, doneCh)
	if finalBad.State != "failed" || stringField(finalBad.Error, "code") != "checksum_mismatch" {
		t.Fatalf("expected checksum_mismatch failure, got %+v", finalBad)
	}

	// 3. Malformed companions payload fails with invalid_model_source.
	recInvalid, rpcErr := mgr.Start(map[string]any{
		"kind":        "model",
		"title":       "fable-invalid-comp",
		"source":      "huggingface",
		"source_url":  "https://huggingface.co/org/main-repo/blob/" + rev + "/main.gguf",
		"out_name":    "fable-invalid-comp",
		"hf_endpoint": srv.URL,
		"companions":  "not-a-list",
	})
	if rpcErr != nil {
		t.Fatalf("Start invalid-comp failed: %+v", rpcErr)
	}
	finalInvalid := waitDownloadRecord(t, mgr, recInvalid.TaskID, doneCh)
	if finalInvalid.State != "failed" || stringField(finalInvalid.Error, "code") != "invalid_model_source" {
		t.Fatalf("expected invalid_model_source failure, got %+v", finalInvalid)
	}
}
