package transfer

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestDownloadSkipsSHA256WhenExpectedEmptyAndStreamsWhenRequired(t *testing.T) {
	payload, wantSHA := makePayload(96 * 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveRangePayload(w, r, payload, `"etag-optsha"`)
	}))
	defer srv.Close()

	// Multi-chunk range download without ExpectedSHA256 skips full-file re-read hashing.
	destNoSHA := filepath.Join(t.TempDir(), "nosha.bin")
	resNoSHA, err := Download(context.Background(), DownloadRequest{
		URL:         srv.URL + "/file.bin",
		DestPath:    destNoSHA,
		ChunkBytes:  32 * 1024,
		Concurrency: 3,
		Client:      srv.Client(),
	})
	if err != nil {
		t.Fatalf("Download without ExpectedSHA256 failed: %v", err)
	}
	if resNoSHA.TotalBytes != int64(len(payload)) || resNoSHA.SHA256 != "" {
		t.Fatalf("expected empty SHA256 when ExpectedSHA256 unset, got %+v", resNoSHA)
	}
	gotBytes, err := os.ReadFile(destNoSHA)
	if err != nil || len(gotBytes) != len(payload) {
		t.Fatalf("dest bytes mismatch: len=%d err=%v", len(gotBytes), err)
	}

	// Single-chunk range download with ExpectedSHA256 computes SHA-256 inline.
	destInline := filepath.Join(t.TempDir(), "inline.bin")
	resInline, err := Download(context.Background(), DownloadRequest{
		URL:            srv.URL + "/file.bin",
		DestPath:       destInline,
		ExpectedSHA256: wantSHA,
		ChunkBytes:     128 * 1024,
		Concurrency:    3,
		Client:         srv.Client(),
	})
	if err != nil {
		t.Fatalf("single-chunk Download with ExpectedSHA256 failed: %v", err)
	}
	if resInline.SHA256 != wantSHA || resInline.TotalBytes != int64(len(payload)) {
		t.Fatalf("unexpected inline SHA result: %+v", resInline)
	}
}
