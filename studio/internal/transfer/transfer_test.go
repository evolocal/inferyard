package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func makePayload(size int) ([]byte, string) {
	buf := make([]byte, size)
	for i := range buf {
		buf[i] = byte((i*31 + 17) & 0xff)
	}
	sum := sha256.Sum256(buf)
	return buf, hex.EncodeToString(sum[:])
}

func parseRequestRange(h string, total int64) (start, end int64, ok bool) {
	if !strings.HasPrefix(h, "bytes=") {
		return 0, 0, false
	}
	parts := strings.SplitN(strings.TrimPrefix(h, "bytes="), "-", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	s, err1 := strconv.ParseInt(parts[0], 10, 64)
	if err1 != nil || s < 0 {
		return 0, 0, false
	}
	if parts[1] == "" {
		return s, total - 1, true
	}
	e, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err2 != nil || e < s {
		return 0, 0, false
	}
	if e >= total {
		e = total - 1
	}
	return s, e, true
}

func serveRangePayload(w http.ResponseWriter, r *http.Request, data []byte, etag string) {
	total := int64(len(data))
	if etag != "" {
		w.Header().Set("ETag", etag)
	}
	rangeHdr := r.Header.Get("Range")
	if rangeHdr == "" {
		w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(data)
		return
	}
	start, end, ok := parseRequestRange(rangeHdr, total)
	if !ok || start >= total {
		w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	slice := data[start : end+1]
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
	w.Header().Set("Content-Length", strconv.FormatInt(int64(len(slice)), 10))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write(slice)
}

func TestDownloadMidTransferCutTruncatesHolesAndResumesCleanly(t *testing.T) {
	payload, wantSHA := makePayload(128 * 1024)
	var failChunk2 atomic.Bool
	failChunk2.Store(true)
	var minResumeStart atomic.Int64
	minResumeStart.Store(1 << 30)
	var secondPhase atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, _, ok := parseRequestRange(r.Header.Get("Range"), int64(len(payload)))
		if ok && secondPhase.Load() {
			for {
				cur := minResumeStart.Load()
				if start >= cur || minResumeStart.CompareAndSwap(cur, start) {
					break
				}
			}
		}
		if failChunk2.Load() && start == 64*1024 {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		serveRangePayload(w, r, payload, `"etag-cut"`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "cut.bin")
	part := dest + ".part"

	_, err := Download(context.Background(), DownloadRequest{
		URL:         srv.URL + "/cut.bin",
		DestPath:    dest,
		PartPath:    part,
		ChunkBytes:  32 * 1024,
		Concurrency: 4,
		Resume:      true,
		Client:      srv.Client(),
	})
	if err == nil {
		t.Fatal("expected first download to fail on forbidden chunk 2")
	}
	st, statErr := os.Stat(part)
	if statErr != nil || st.Size() > 64*1024 {
		t.Fatalf("expected hole-free .part <= 64KiB, got size=%d err=%v", st.Size(), statErr)
	}
	if st.Size() == 0 {
		t.Fatal("expected partial progress preserved in .part")
	}
	savedSize := st.Size()

	failChunk2.Store(false)
	secondPhase.Store(true)
	res, err := Download(context.Background(), DownloadRequest{
		URL:            srv.URL + "/cut.bin",
		DestPath:       dest,
		PartPath:       part,
		ExpectedSHA256: wantSHA,
		ChunkBytes:     32 * 1024,
		Concurrency:    4,
		Resume:         true,
		Client:         srv.Client(),
	})
	if err != nil {
		t.Fatalf("second resume Download failed: %v", err)
	}
	if !res.Resumed || res.SHA256 != wantSHA {
		t.Fatalf("unexpected resumed result: %+v", res)
	}
	if got := minResumeStart.Load(); got < savedSize {
		t.Fatalf("resume re-fetched below saved offset: start=%d < saved=%d", got, savedSize)
	}
	if _, err := os.Stat(partMetaPath(part)); !os.IsNotExist(err) {
		t.Fatalf("expected .meta sidecar removed after promotion, err=%v", err)
	}
}

func TestDownloadIgnoresUntrackedSparsePartOn416(t *testing.T) {
	payload, _ := makePayload(64 * 1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		serveRangePayload(w, r, payload, `"etag-sparse"`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "sparse.bin")
	part := dest + ".part"
	// Simulate crash after preallocating a full-size zero-filled file with no .meta sidecar.
	if err := os.WriteFile(part, make([]byte, len(payload)), 0o600); err != nil {
		t.Fatal(err)
	}

	res, err := Download(context.Background(), DownloadRequest{
		URL:         srv.URL + "/sparse.bin",
		DestPath:    dest,
		PartPath:    part,
		ChunkBytes:  32 * 1024,
		Concurrency: 2,
		Resume:      true,
		Client:      srv.Client(),
	})
	if err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	if res.Resumed {
		t.Fatal("must not treat untracked sparse .part as resumed")
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != string(payload) {
		t.Fatalf("dest content corrupted (sparse zero file promoted?): len=%d err=%v", len(got), err)
	}
}

func TestDownloadTruncatesSparseTailUsingMetaAndSendsIfRange(t *testing.T) {
	payload, wantSHA := makePayload(128 * 1024)
	var seenRange, seenIfRange atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenRange.Store(r.Header.Get("Range"))
		seenIfRange.Store(r.Header.Get("If-Range"))
		serveRangePayload(w, r, payload, `"etag-v1"`)
	}))
	defer srv.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "tail.bin")
	part := dest + ".part"
	buf := make([]byte, len(payload))
	copy(buf[:32*1024], payload[:32*1024])
	if err := os.WriteFile(part, buf, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := savePartMeta(part, partMeta{
		ContiguousBytes: 32 * 1024,
		TotalBytes:      int64(len(payload)),
		ETag:            `"etag-v1"`,
		IfRange:         `"etag-v1"`,
		ExpectedSHA256:  wantSHA,
	}); err != nil {
		t.Fatal(err)
	}

	res, err := Download(context.Background(), DownloadRequest{
		URL:            srv.URL + "/tail.bin",
		DestPath:       dest,
		PartPath:       part,
		ExpectedSHA256: wantSHA,
		ChunkBytes:     128 * 1024,
		Concurrency:    1,
		Resume:         true,
		Client:         srv.Client(),
	})
	if err != nil || !res.Resumed || res.SHA256 != wantSHA {
		t.Fatalf("resume with meta failed: res=%+v err=%v", res, err)
	}
	if got, _ := seenRange.Load().(string); !strings.HasPrefix(got, "bytes=32768-") {
		t.Fatalf("expected Range starting at contiguous offset 32768, got %q", got)
	}
	if got, _ := seenIfRange.Load().(string); got != `"etag-v1"` {
		t.Fatalf("expected If-Range %q, got %q", `"etag-v1"`, got)
	}
}

func TestDownloadResumeETagMismatchAndMissingChunkETag(t *testing.T) {
	t.Run("resume_206_etag_mismatch_restarts_from_zero", func(t *testing.T) {
		payloadV1, _ := makePayload(64 * 1024)
		payloadV2 := append([]byte(nil), payloadV1...)
		payloadV2[0] ^= 0xff
		payloadV2[40000] ^= 0xaa

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Deliberately ignore If-Range and serve v2 as 206.
			serveRangePayload(w, r, payloadV2, `"etag-v2"`)
		}))
		defer srv.Close()

		dir := t.TempDir()
		dest := filepath.Join(dir, "v.bin")
		part := dest + ".part"
		if err := os.WriteFile(part, payloadV1[:32*1024], 0o600); err != nil {
			t.Fatal(err)
		}
		if err := savePartMeta(part, partMeta{
			ContiguousBytes: 32 * 1024,
			TotalBytes:      int64(len(payloadV1)),
			ETag:            `"etag-v1"`,
			IfRange:         `"etag-v1"`,
		}); err != nil {
			t.Fatal(err)
		}

		res, err := Download(context.Background(), DownloadRequest{
			URL:         srv.URL + "/v.bin",
			DestPath:    dest,
			PartPath:    part,
			ChunkBytes:  32 * 1024,
			Concurrency: 2,
			Resume:      true,
			Client:      srv.Client(),
		})
		if err != nil {
			t.Fatalf("Download failed: %v", err)
		}
		if res.Resumed {
			t.Fatal("expected restart from byte 0 on ETag mismatch")
		}
		got, err := os.ReadFile(dest)
		if err != nil || string(got) != string(payloadV2) {
			t.Fatalf("expected clean v2 payload without v1 splice, err=%v len=%d", err, len(got))
		}
	})

	t.Run("resume_416_etag_mismatch_restarts_from_zero", func(t *testing.T) {
		payloadV1, _ := makePayload(64 * 1024)
		payloadV2 := append([]byte(nil), payloadV1...)
		payloadV2[5] ^= 0xff

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			serveRangePayload(w, r, payloadV2, `"etag-v2"`)
		}))
		defer srv.Close()

		dir := t.TempDir()
		dest := filepath.Join(dir, "v416.bin")
		part := dest + ".part"
		if err := os.WriteFile(part, payloadV1, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := savePartMeta(part, partMeta{
			ContiguousBytes: int64(len(payloadV1)),
			TotalBytes:      int64(len(payloadV1)),
			ETag:            `"etag-v1"`,
			IfRange:         `"etag-v1"`,
		}); err != nil {
			t.Fatal(err)
		}

		res, err := Download(context.Background(), DownloadRequest{
			URL:         srv.URL + "/v416.bin",
			DestPath:    dest,
			PartPath:    part,
			ChunkBytes:  32 * 1024,
			Concurrency: 2,
			Resume:      true,
			Client:      srv.Client(),
		})
		if err != nil || res.Resumed {
			t.Fatalf("expected clean restart on 416 ETag mismatch, res=%+v err=%v", res, err)
		}
		got, err := os.ReadFile(dest)
		if err != nil || string(got) != string(payloadV2) {
			t.Fatalf("expected clean v2 payload, err=%v len=%d", err, len(got))
		}
	})

	t.Run("missing_etag_on_subsequent_chunk_fails_closed", func(t *testing.T) {
		payload, _ := makePayload(64 * 1024)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start, _, _ := parseRequestRange(r.Header.Get("Range"), int64(len(payload)))
			etag := `"etag-strong"`
			if start >= 32*1024 {
				etag = ""
			}
			serveRangePayload(w, r, payload, etag)
		}))
		defer srv.Close()

		dir := t.TempDir()
		_, err := Download(context.Background(), DownloadRequest{
			URL:         srv.URL + "/drop-etag.bin",
			DestPath:    filepath.Join(dir, "drop-etag.bin"),
			ChunkBytes:  32 * 1024,
			Concurrency: 2,
			Client:      srv.Client(),
		})
		if err == nil || !strings.Contains(err.Error(), "etag missing") {
			t.Fatalf("expected missing ETag rejection on chunk 1, got %v", err)
		}
	})
}
