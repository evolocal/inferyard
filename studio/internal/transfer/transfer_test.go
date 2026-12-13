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
}
