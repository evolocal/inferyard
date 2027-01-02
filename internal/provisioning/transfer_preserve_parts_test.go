package provisioning

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type interruptedBody struct {
	data []byte
	pos  int
}

func (b *interruptedBody) Read(p []byte) (int, error) {
	if b.pos >= len(b.data) {
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(p, b.data[b.pos:])
	b.pos += n
	return n, nil
}

func (b *interruptedBody) Close() error { return nil }

func TestAcquireModelPreservesPartFileOnFirstAttemptTransferInterruption(t *testing.T) {
	rev := strings.Repeat("a", 40)
	pinnedURL := "https://huggingface.co/org/repo/blob/" + rev + "/partial-model.gguf"
	partialPayload := []byte("GGUF" + strings.Repeat("z", 16384))

	hc := newMockClient(t, func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header: http.Header{
				"Content-Length": {"65536"},
				"Accept-Ranges":  {"bytes"},
			},
			Body:    &interruptedBody{data: partialPayload},
			Request: r,
		}, nil
	})

	outDir := filepath.Join(t.TempDir(), "first-attempt-cut")
	_, err := AcquireModel(context.Background(), ModelAcquireOptions{
		Source:        pinnedURL,
		OutDir:        outDir,
		Kind:          "gguf",
		RequirePinned: true,
		Resume:        false,
		Client:        hc,
	})
	if err == nil {
		t.Fatal("expected interrupted first-attempt download to fail")
	}

	partPath := filepath.Join(outDir, "partial-model.gguf.part")
	st, statErr := os.Stat(partPath)
	if statErr != nil {
		t.Fatalf("expected .part file preserved for retry resume after transient interruption, got stat err=%v (download err=%v)", statErr, err)
	}
	if st.Size() < int64(len(partialPayload)) {
		t.Fatalf("expected preserved .part size >= %d, got %d", len(partialPayload), st.Size())
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("unexpected context cancellation: %v", err)
	}
}
