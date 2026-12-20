package transfer

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"pgregory.net/rapid"
)

// TestPropVerifyExpectedSHARequiresMatchingMirrorSHA covers INF-696-studio-transfer-01:
// verifyExpectedSHA never accepts an empty mirrorSHA even when primarySHA matches expectedSHA,
// and enforces exact case-insensitive SHA-256 truth table.
func TestPropVerifyExpectedSHARequiresMatchingMirrorSHA(t *testing.T) {
	hex64Gen := rapid.StringMatching(`[0-9a-f]{64}`)

	randomizeCase := func(rt *rapid.T, label, s string) string {
		if s == "" {
			return ""
		}
		switch rapid.IntRange(0, 2).Draw(rt, label+"_case") {
		case 0:
			return strings.ToLower(s)
		case 1:
			return strings.ToUpper(s)
		default:
			return strings.ToUpper(s[:16]) + strings.ToLower(s[16:])
		}
	}

	rapid.Check(t, func(rt *rapid.T) {
		expected := hex64Gen.Draw(rt, "expected")
		other := hex64Gen.Filter(func(s string) bool { return !strings.EqualFold(s, expected) }).Draw(rt, "other")

		pickSHA := func(name string) string {
			switch rapid.IntRange(0, 2).Draw(rt, name) {
			case 0:
				return ""
			case 1:
				return randomizeCase(rt, name, expected)
			default:
				return randomizeCase(rt, name, other)
			}
		}

		primarySHA := pickSHA("primary")
		mirrorSHA := pickSHA("mirror")
		expectedMixed := randomizeCase(rt, "expected", expected)

		got := verifyExpectedSHA(primarySHA, mirrorSHA, expectedMixed)

		var want string
		switch {
		case primarySHA == "" && mirrorSHA == "":
			want = "checksum_unverified"
		case mirrorSHA == "":
			want = "missing_mirror_sha256"
		case !hashesEqual(mirrorSHA, expectedMixed):
			want = "checksum_mismatch"
		case primarySHA != "" && !hashesEqual(primarySHA, expectedMixed):
			want = "checksum_mismatch"
		default:
			want = ""
		}

		if got != want {
			rt.Fatalf("verifyExpectedSHA(primary=%q, mirror=%q, expected=%q) = %q, want %q",
				primarySHA, mirrorSHA, expectedMixed, got, want)
		}
	})
}

// TestPropPartMetaRoundtripAndResolveInitialOffset covers INF-696-studio-transfer-02:
// partMeta serialization roundtrips valid non-negative records, rejects negative/corrupt/oversized meta,
// isStrongETag and isTruncateFileIOError classify accurately, and resolveInitialOffset resets untracked/mismatched
// files and truncates sparse tails down to exact ContiguousBytes.
func TestPropPartMetaRoundtripAndResolveInitialOffset(t *testing.T) {
	baseDir := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		partPath := filepath.Join(baseDir, fmt.Sprintf("item-%d.part", seq))

		// 1. isStrongETag classification.
		etagVal := rapid.SampledFrom([]string{
			"", "   ", `"abc123"`, ` "v1" `, `W/"abc"`, `w/"abc"`, `  W/"weak" `, `"strong-W/"`,
		}).Draw(rt, "etagSample")
		trimmedETag := strings.TrimSpace(etagVal)
		wantStrong := trimmedETag != "" && !strings.HasPrefix(trimmedETag, "W/") && !strings.HasPrefix(trimmedETag, "w/")
		if got := isStrongETag(etagVal); got != wantStrong {
			rt.Fatalf("isStrongETag(%q) = %v, want %v", etagVal, got, wantStrong)
		}

		// 2. isTruncateFileIOError classification.
		op := rapid.SampledFrom([]string{"truncate", "open", "write", "sync", "rename"}).Draw(rt, "ioOp")
		fioErr := &FileIOError{Op: op, Err: errors.New("boom")}
		wrapped := errors.Join(errors.New("outer"), fmt.Errorf("wrap: %w", fioErr))
		if got := isTruncateFileIOError(wrapped); got != (op == "truncate") {
			rt.Fatalf("isTruncateFileIOError(op=%q) = %v, want %v", op, got, op == "truncate")
		}

		// 3. savePartMeta / loadPartMeta roundtrip & rejection of negative/oversized/corrupt metadata.
		contig := rapid.Int64Range(0, 1<<20).Draw(rt, "contig")
		total := rapid.Int64Range(0, 1<<20).Draw(rt, "total")
		meta := partMeta{
			ContiguousBytes: contig,
			TotalBytes:      total,
			ETag:            rapid.SampledFrom([]string{"", `"etag-1"`, `W/"weak-1"`}).Draw(rt, "mETag"),
			IfRange:         rapid.SampledFrom([]string{"", `"etag-1"`, "Wed, 21 Oct 2015 07:28:00 GMT"}).Draw(rt, "mIfRange"),
			ExpectedSHA256:  rapid.SampledFrom([]string{"", strings.Repeat("a", 64)}).Draw(rt, "mSHA"),
		}
		if err := savePartMeta(partPath, meta); err != nil {
			rt.Fatalf("savePartMeta: %v", err)
		}
		loaded, ok := loadPartMeta(partPath)
		if !ok || loaded != meta {
			rt.Fatalf("loadPartMeta roundtrip failed: ok=%v got=%+v want=%+v", ok, loaded, meta)
		}

		// Negative ContiguousBytes or TotalBytes must fail loadPartMeta.
		badMetaPath := filepath.Join(baseDir, fmt.Sprintf("bad-%d.part", seq))
		negKind := rapid.IntRange(0, 3).Draw(rt, "negKind")
		switch negKind {
		case 0:
			_ = os.WriteFile(partMetaPath(badMetaPath), []byte(`{"contiguous_bytes":-1,"total_bytes":10}`), 0o600)
		case 1:
			_ = os.WriteFile(partMetaPath(badMetaPath), []byte(`{"contiguous_bytes":10,"total_bytes":-5}`), 0o600)
		case 2:
			_ = os.WriteFile(partMetaPath(badMetaPath), []byte(`{not-json`), 0o600)
		default:
			// Oversized > 16KiB metadata must be rejected.
			oversized := `{"contiguous_bytes":1,"etag":"` + strings.Repeat("x", maxPartMetaBytes+32) + `"}`
			_ = os.WriteFile(partMetaPath(badMetaPath), []byte(oversized), 0o600)
		}
		if _, ok := loadPartMeta(badMetaPath); ok {
			rt.Fatalf("loadPartMeta accepted invalid metadata kind=%d", negKind)
		}

		// 4. resolveInitialOffset sparse truncation and mismatch reset.
		rPart := filepath.Join(baseDir, fmt.Sprintf("resolve-%d.part", seq))
		fileSize := rapid.Int64Range(1, 4096).Draw(rt, "fileSize")
		if err := os.WriteFile(rPart, bytes.Repeat([]byte("A"), int(fileSize)), 0o600); err != nil {
			rt.Fatalf("write part: %v", err)
		}
		hasMetaFile := rapid.Bool().Draw(rt, "hasMetaFile")
		metaContig := rapid.Int64Range(-10, 5000).Draw(rt, "metaContig")
		metaTotal := rapid.SampledFrom([]int64{0, fileSize, fileSize + 100}).Draw(rt, "metaTotal")
		metaSHA := rapid.SampledFrom([]string{"", strings.Repeat("1", 64), strings.Repeat("2", 64)}).Draw(rt, "metaSHA")
		expectedSize := rapid.SampledFrom([]int64{0, fileSize, fileSize + 100, fileSize + 200}).Draw(rt, "expectedSize")
		expectedSHA := rapid.SampledFrom([]string{"", strings.Repeat("1", 64), strings.Repeat("3", 64)}).Draw(rt, "expectedSHA")

		if hasMetaFile {
			_ = savePartMeta(rPart, partMeta{
				ContiguousBytes: metaContig,
				TotalBytes:      metaTotal,
				ExpectedSHA256:  metaSHA,
			})
		}

		offset, gotMeta, gotValid, err := resolveInitialOffset(rPart, true, expectedSize, expectedSHA)
		if err != nil {
			rt.Fatalf("resolveInitialOffset error: %v", err)
		}

		metaOK := hasMetaFile && metaContig > 0 && metaContig <= fileSize &&
			!(expectedSize > 0 && (metaContig > expectedSize || (metaTotal > 0 && metaTotal != expectedSize))) &&
			!(expectedSHA != "" && metaSHA != "" && metaSHA != expectedSHA)

		st, statErr := os.Stat(rPart)
		if statErr != nil {
			rt.Fatalf("stat after resolveInitialOffset: %v", statErr)
		}

		if !metaOK {
			if offset != 0 || gotValid || st.Size() != 0 {
				rt.Fatalf("expected reset to 0 on invalid/mismatched meta, got offset=%d valid=%v size=%d", offset, gotValid, st.Size())
			}
			if _, err := os.Stat(partMetaPath(rPart)); !errors.Is(err, os.ErrNotExist) {
				rt.Fatalf("expected .part.meta removed on reset, stat err=%v", err)
			}
		} else {
			if offset != metaContig || !gotValid || gotMeta.ContiguousBytes != metaContig {
				rt.Fatalf("expected resume at %d, got offset=%d valid=%v meta=%+v", metaContig, offset, gotValid, gotMeta)
			}
			if st.Size() != metaContig {
				rt.Fatalf("sparse tail not truncated: file size=%d want=%d (orig=%d)", st.Size(), metaContig, fileSize)
			}
		}
	})
}

// TestPropTransferResume416AndChunkETagDrift covers INF-696-studio-transfer-02:
// Resumable downloads handle 206/416 ETag and size mismatches safely, never promote untracked/mismatched 416 files,
// reject mid-transfer chunk ETag drift with ErrInvalidContentRange, and produce exact payload bytes while removing .part.meta.
func TestPropTransferResume416AndChunkETagDrift(t *testing.T) {
	var handlerMu sync.RWMutex
	var currentHandler http.HandlerFunc
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlerMu.RLock()
		h := currentHandler
		handlerMu.RUnlock()
		h(w, r)
	}))
	defer srv.Close()

	setHandler := func(h http.HandlerFunc) {
		handlerMu.Lock()
		currentHandler = h
		handlerMu.Unlock()
	}

	baseDir := t.TempDir()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		// 1. Direct windowRunner.validateChunkHeaders strong/weak ETag invariant.
		expectedETag := rapid.SampledFrom([]string{`"strong-1"`, `W/"weak-1"`}).Draw(rt, "chunkExpETag")
		respETag := rapid.SampledFrom([]string{"", expectedETag, `"changed-2"`, `W/"weak-2"`}).Draw(rt, "chunkRespETag")
		runner := &windowRunner{cfg: windowConfig{sourceURL: srv.URL, totalBytes: 100, expectedETag: expectedETag}}
		resp := &http.Response{
			StatusCode: http.StatusPartialContent,
			Header: http.Header{
				"Content-Range": []string{"bytes 10-19/100"},
			},
		}
		if respETag != "" {
			resp.Header.Set("ETag", respETag)
		}
		vErr := runner.validateChunkHeaders(resp, chunkJob{index: 1, start: 10, end: 19})
		wantChunkErr := (isStrongETag(expectedETag) && (respETag == "" || respETag != expectedETag)) ||
			(!isStrongETag(expectedETag) && respETag != "" && respETag != expectedETag)
		if wantChunkErr {
			if !errors.Is(vErr, ErrInvalidContentRange) {
				rt.Fatalf("validateChunkHeaders(exp=%q, got=%q) err=%v, want ErrInvalidContentRange", expectedETag, respETag, vErr)
			}
		} else if vErr != nil {
			rt.Fatalf("validateChunkHeaders(exp=%q, got=%q) unexpected err=%v", expectedETag, respETag, vErr)
		}

		// 2. End-to-end range Download scenarios over local httptest.Server.
		chunkSize := int64(rapid.IntRange(64, 256).Draw(rt, "chunkSize"))
		payloadLen := int(chunkSize)*rapid.IntRange(2, 4).Draw(rt, "chunks") + rapid.IntRange(1, 31).Draw(rt, "rem")
		seedByte := byte(rapid.IntRange(1, 250).Draw(rt, "seedByte"))
		payload := make([]byte, payloadLen)
		for i := range payload {
			payload[i] = byte((int(seedByte) + i*31) % 251)
		}
		sum := sha256.Sum256(payload)
		payloadSHA := hex.EncodeToString(sum[:])

		serverETag := fmt.Sprintf(`"etag-%d"`, seq)
		destPath := filepath.Join(baseDir, fmt.Sprintf("dl-%d.bin", seq))
		partPath := destPath + ".part"

		scenario := rapid.IntRange(0, 5).Draw(rt, "scenario")
		reqExpectedSHA := payloadSHA
		var sawIfRange string
		switch scenario {
		case 0:
			// Resume from valid partial prefix with matching ETag -> succeeds, sends If-Range, and cleans up .part.meta.
			prefixLen := int(chunkSize)
			if err := os.WriteFile(partPath, payload[:prefixLen], 0o600); err != nil {
				rt.Fatalf("write part: %v", err)
			}
			if err := savePartMeta(partPath, partMeta{
				ContiguousBytes: int64(prefixLen),
				TotalBytes:      int64(payloadLen),
				ETag:            serverETag,
				IfRange:         serverETag,
				ExpectedSHA256:  payloadSHA,
			}); err != nil {
				rt.Fatalf("savePartMeta: %v", err)
			}
			setHandler(propServeRangePayload(payload, serverETag, 0, &sawIfRange))

		case 1:
			// Untracked sparse .part file of exact payloadLen (no .part.meta) -> must NOT promote via 416; must restart and download real payload.
			corrupt := bytes.Repeat([]byte{0}, payloadLen)
			if err := os.WriteFile(partPath, corrupt, 0o600); err != nil {
				rt.Fatalf("write sparse part: %v", err)
			}
			setHandler(propServeRangePayload(payload, serverETag, 0, &sawIfRange))

		case 2:
			// Tracked .part file at full size (triggers 416) with STALE ETag (or missing 416 ETag without expectedSHA) -> must restart from 0 and produce new server payload.
			stale := bytes.Repeat([]byte{0xFF}, payloadLen)
			if err := os.WriteFile(partPath, stale, 0o600); err != nil {
				rt.Fatalf("write stale part: %v", err)
			}
			omit416ETag := rapid.Bool().Draw(rt, "omit416ETag")
			if omit416ETag {
				reqExpectedSHA = ""
			}
			if err := savePartMeta(partPath, partMeta{
				ContiguousBytes: int64(payloadLen),
				TotalBytes:      int64(payloadLen),
				ETag:            `"stale-etag"`,
				IfRange:         `"stale-etag"`,
			}); err != nil {
				rt.Fatalf("savePartMeta: %v", err)
			}
			driftMode := 0
			if omit416ETag {
				driftMode = 3
			}
			setHandler(propServeRangePayload(payload, serverETag, driftMode, &sawIfRange))

		case 3:
			// Resume with ETag mismatch on 206 -> restarts cleanly from 0 and downloads exact payload.
			stalePrefix := bytes.Repeat([]byte{0xEE}, int(chunkSize))
			if err := os.WriteFile(partPath, stalePrefix, 0o600); err != nil {
				rt.Fatalf("write stale prefix: %v", err)
			}
			if err := savePartMeta(partPath, partMeta{
				ContiguousBytes: chunkSize,
				TotalBytes:      int64(payloadLen),
				ETag:            `"old-etag"`,
				IfRange:         `"old-etag"`,
			}); err != nil {
				rt.Fatalf("savePartMeta: %v", err)
			}
			setHandler(propServeRangePayload(payload, serverETag, 0, &sawIfRange))

		case 4:
			// Mid-transfer chunk ETag drift (changed or missing on chunk >= 1) -> MUST fail with ErrInvalidContentRange and NOT create destPath.
			driftMode := rapid.SampledFrom([]int{1, 2}).Draw(rt, "driftMode")
			setHandler(propServeRangePayload(payload, serverETag, driftMode, &sawIfRange))

		default:
			// Valid tracked full .part file matching server ETag -> 416 promotes cleanly and removes .part.meta.
			if err := os.WriteFile(partPath, payload, 0o600); err != nil {
				rt.Fatalf("write full part: %v", err)
			}
			if err := savePartMeta(partPath, partMeta{
				ContiguousBytes: int64(payloadLen),
				TotalBytes:      int64(payloadLen),
				ETag:            serverETag,
				IfRange:         serverETag,
				ExpectedSHA256:  payloadSHA,
			}); err != nil {
				rt.Fatalf("savePartMeta: %v", err)
			}
			setHandler(propServeRangePayload(payload, serverETag, 0, &sawIfRange))
		}

		res, dlErr := Download(context.Background(), DownloadRequest{
			URL:            srv.URL + "/blob",
			DestPath:       destPath,
			PartPath:       partPath,
			ExpectedSHA256: reqExpectedSHA,
			ExpectedSize:   int64(payloadLen),
			ChunkBytes:     chunkSize,
			Concurrency:    2,
			Resume:         true,
			Client:         srv.Client(),
		})

		if scenario == 4 {
			if !errors.Is(dlErr, ErrInvalidContentRange) {
				rt.Fatalf("scenario 4 (mid-transfer ETag drift) err=%v, want ErrInvalidContentRange", dlErr)
			}
			if _, err := os.Stat(destPath); !errors.Is(err, os.ErrNotExist) {
				rt.Fatalf("scenario 4 created destPath despite ETag drift")
			}
			return
		}

		if dlErr != nil {
			rt.Fatalf("scenario %d Download failed: %v", scenario, dlErr)
		}
		if scenario == 0 && sawIfRange != serverETag {
			rt.Fatalf("scenario 0 expected If-Range=%q on resume, saw %q", serverETag, sawIfRange)
		}
		if scenario == 5 && !res.Resumed {
			rt.Fatalf("scenario 5 expected Resumed=true on valid 416 promotion")
		}
		if res.TotalBytes != int64(payloadLen) {
			rt.Fatalf("scenario %d TotalBytes=%d, want %d", scenario, res.TotalBytes, payloadLen)
		}
		gotBytes, err := os.ReadFile(destPath)
		if err != nil {
			rt.Fatalf("read destPath: %v", err)
		}
		if !bytes.Equal(gotBytes, payload) {
			rt.Fatalf("scenario %d dest bytes mismatch server payload", scenario)
		}
		if _, err := os.Stat(partMetaPath(partPath)); !errors.Is(err, os.ErrNotExist) {
			rt.Fatalf("scenario %d left .part.meta behind after successful Download", scenario)
		}
	})
}

// driftMode: 0=normal, 1=change ETag on chunk>0, 2=omit ETag on chunk>0, 3=omit ETag on 416
func propServeRangePayload(payload []byte, etag string, driftMode int, firstIfRange *string) http.HandlerFunc {
	var mu sync.Mutex
	return func(w http.ResponseWriter, r *http.Request) {
		if ir := r.Header.Get("If-Range"); ir != "" && firstIfRange != nil {
			mu.Lock()
			if *firstIfRange == "" {
				*firstIfRange = ir
			}
			mu.Unlock()
		}
		total := int64(len(payload))
		rangeHdr := r.Header.Get("Range")
		if rangeHdr == "" {
			w.Header().Set("ETag", etag)
			w.Header().Set("Content-Length", strconv.FormatInt(total, 10))
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
			return
		}
		var start, end int64
		if _, err := fmt.Sscanf(rangeHdr, "bytes=%d-%d", &start, &end); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if start >= total {
			if driftMode != 3 {
				w.Header().Set("ETag", etag)
			}
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", total))
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		if end >= total {
			end = total - 1
		}
		chunkETag := etag
		if start > 0 {
			switch driftMode {
			case 1:
				chunkETag = `"drifted-mid-transfer"`
			case 2:
				chunkETag = ""
			}
		}
		if chunkETag != "" {
			w.Header().Set("ETag", chunkETag)
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, total))
		w.Header().Set("Content-Length", strconv.FormatInt(end-start+1, 10))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
	}
}
