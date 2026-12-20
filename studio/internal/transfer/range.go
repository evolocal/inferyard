package transfer

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/fileio"
)

// Progress reports cumulative download progress and transfer speed.
type Progress struct {
	Downloaded     int64
	Total          int64
	BytesPerSecond float64
}

// DownloadRequest configures a resumable, range-capable HTTP download.
type DownloadRequest struct {
	URL            string
	DestPath       string
	PartPath       string
	ExpectedSHA256 string
	ExpectedSize   int64
	ChunkBytes     int64
	Concurrency    int
	Resume         bool
	Client         *http.Client
	Headers        http.Header
	ValidateURL    func(string) error
	OnProgress     func(Progress)
}

// DownloadResult describes a completed and atomically promoted download.
type DownloadResult struct {
	DestPath   string
	TotalBytes int64
	SHA256     string
	Resumed    bool
	UsedRange  bool
}

type downloadPlan struct {
	url            string
	origin         urlOrigin
	destPath       string
	partPath       string
	expectedSHA    string
	expectedSize   int64
	chunkBytes     int64
	adaptiveChunk  bool
	concurrency    int
	resume         bool
	savedMeta      partMeta
	savedMetaValid bool
	client         *http.Client
	headers        http.Header
	onProgress     func(Progress)
}

// Download fetches req.URL into req.PartPath and atomically promotes it to req.DestPath.
func Download(ctx context.Context, req DownloadRequest) (DownloadResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	plan, err := preparePlan(req)
	if err != nil {
		return DownloadResult{}, err
	}
	offset, meta, hasMeta, err := resolveInitialOffset(plan.partPath, plan.resume, plan.expectedSize, plan.expectedSHA)
	if err != nil {
		return DownloadResult{}, err
	}
	plan.savedMeta, plan.savedMetaValid = meta, hasMeta
	return plan.execute(ctx, offset)
}

func preparePlan(req DownloadRequest) (downloadPlan, error) {
	if strings.TrimSpace(req.DestPath) == "" {
		return downloadPlan{}, errors.New("transfer: empty destination path")
	}
	parsed, err := validateTargetURL(req.URL, req.ValidateURL)
	if err != nil {
		return downloadPlan{}, err
	}
	partPath := req.PartPath
	if strings.TrimSpace(partPath) == "" {
		partPath = req.DestPath + ".part"
	}
	if err := ensureParentDirs(partPath, req.DestPath); err != nil {
		return downloadPlan{}, err
	}
	adaptiveChunk := req.ChunkBytes <= 0
	chunkBytes := req.ChunkBytes
	if chunkBytes <= 0 {
		if req.ExpectedSize >= largeChunkThreshold {
			chunkBytes = largeChunkBytes
		} else {
			chunkBytes = DefaultChunkBytes
		}
	}
	concurrency := req.Concurrency
	if concurrency <= 0 {
		concurrency = DefaultConcurrency
	}
	concurrency = min(max(concurrency, 1), MaxConcurrency)
	origin := originOf(parsed)
	return downloadPlan{
		url:           strings.TrimSpace(req.URL),
		origin:        origin,
		destPath:      req.DestPath,
		partPath:      partPath,
		expectedSHA:   strings.ToLower(strings.TrimSpace(req.ExpectedSHA256)),
		expectedSize:  req.ExpectedSize,
		chunkBytes:    chunkBytes,
		adaptiveChunk: adaptiveChunk,
		concurrency:   concurrency,
		resume:        req.Resume,
		client:        wrapClient(req.Client, origin, req.ValidateURL),
		headers:       cloneHeaders(req.Headers, false),
		onProgress:    req.OnProgress,
	}, nil
}

func ensureParentDirs(partPath, destPath string) error {
	if err := os.MkdirAll(filepath.Dir(partPath), 0o755); err != nil {
		return &FileIOError{Op: "mkdir", Err: err}
	}
	if filepath.Dir(destPath) != filepath.Dir(partPath) {
		if err := os.MkdirAll(filepath.Dir(destPath), 0o755); err != nil {
			return &FileIOError{Op: "mkdir", Err: err}
		}
	}
	return nil
}

func resolveInitialOffset(partPath string, resume bool, expectedSize int64, expectedSHA string) (int64, partMeta, bool, error) {
	if !resume {
		return 0, partMeta{}, false, nil
	}
	st, err := os.Stat(partPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			removePartMeta(partPath)
			return 0, partMeta{}, false, nil
		}
		return 0, partMeta{}, false, &FileIOError{Op: "stat", Err: err}
	}
	if !st.Mode().IsRegular() || st.Size() <= 0 {
		removePartMeta(partPath)
		return 0, partMeta{}, false, nil
	}
	meta, hasMeta := loadPartMeta(partPath)
	if !hasMeta || meta.ContiguousBytes <= 0 || meta.ContiguousBytes > st.Size() {
		if err := resetPartFile(partPath); err != nil {
			return 0, partMeta{}, false, err
		}
		return 0, partMeta{}, false, nil
	}
	if expectedSize > 0 && (meta.ContiguousBytes > expectedSize || (meta.TotalBytes > 0 && meta.TotalBytes != expectedSize)) {
		if err := resetPartFile(partPath); err != nil {
			return 0, partMeta{}, false, err
		}
		return 0, partMeta{}, false, nil
	}
	if expectedSHA != "" && meta.ExpectedSHA256 != "" && meta.ExpectedSHA256 != expectedSHA {
		if err := resetPartFile(partPath); err != nil {
			return 0, partMeta{}, false, err
		}
		return 0, partMeta{}, false, nil
	}
	if st.Size() > meta.ContiguousBytes {
		if err := os.Truncate(partPath, meta.ContiguousBytes); err != nil {
			return 0, partMeta{}, false, &FileIOError{Op: "truncate", Err: err}
		}
	}
	return meta.ContiguousBytes, meta, true, nil
}

func resetPartFile(partPath string) error {
	removePartMeta(partPath)
	if err := os.Truncate(partPath, 0); err != nil && !errors.Is(err, os.ErrNotExist) {
		return &FileIOError{Op: "truncate", Err: err}
	}
	return nil
}

func (p *downloadPlan) execute(ctx context.Context, offset int64) (DownloadResult, error) {
	restarted := false
	for {
		probeEnd := offset + p.chunkBytes - 1
		headers := cloneHeaders(p.headers, false)
		headers.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, probeEnd))
		if offset > 0 && p.savedMetaValid {
			ifRange := p.savedMeta.IfRange
			if ifRange == "" && isStrongETag(p.savedMeta.ETag) {
				ifRange = p.savedMeta.ETag
			}
			if ifRange != "" {
				headers.Set("If-Range", ifRange)
			}
		}

		resp, err := openWithRetry(ctx, p.client, http.MethodGet, p.url, headers)
		if err != nil {
			return DownloadResult{}, err
		}

		res, nextAction, err := p.dispatchProbe(ctx, resp, offset, probeEnd, restarted)
		if err != nil {
			return DownloadResult{}, err
		}
		switch nextAction {
		case probeDone:
			return res, nil
		case probeRestartZero:
			if err := resetPartFile(p.partPath); err != nil {
				return DownloadResult{}, err
			}
			p.savedMeta, p.savedMetaValid = partMeta{}, false
			offset, restarted = 0, true
		case probeFallbackSingle:
			return p.downloadSingleStream(ctx)
		}
	}
}

type probeAction int

const (
	probeDone probeAction = iota
	probeRestartZero
	probeFallbackSingle
)

func (p *downloadPlan) dispatchProbe(ctx context.Context, resp *http.Response, offset, probeEnd int64, restarted bool) (DownloadResult, probeAction, error) {
	switch resp.StatusCode {
	case http.StatusPartialContent:
		return p.handle206(ctx, resp, offset, probeEnd, restarted)
	case http.StatusRequestedRangeNotSatisfiable:
		return p.handle416(resp, offset, restarted)
	case http.StatusOK:
		res, err := p.stream200Response(ctx, resp)
		return res, probeDone, err
	case http.StatusBadRequest, http.StatusNotImplemented:
		_ = resp.Body.Close()
		return DownloadResult{}, probeFallbackSingle, nil
	default:
		status := resp.StatusCode
		_ = resp.Body.Close()
		return DownloadResult{}, probeDone, &HTTPStatusError{StatusCode: status, URL: p.url}
	}
}

func (p *downloadPlan) handle206(ctx context.Context, resp *http.Response, offset, probeEnd int64, restarted bool) (DownloadResult, probeAction, error) {
	if err := ensureIdentityEncoding(resp.Header); err != nil {
		_ = resp.Body.Close()
		return DownloadResult{}, probeDone, err
	}
	respEnd, total, hasTotal, ok := parseBoundedContentRange(resp.Header, offset, probeEnd)
	if !ok {
		_ = resp.Body.Close()
		if p.resume && offset > 0 && !restarted {
			return DownloadResult{}, probeRestartZero, nil
		}
		return DownloadResult{}, probeDone, ErrInvalidContentRange
	}
	if !hasTotal {
		_ = resp.Body.Close()
		return DownloadResult{}, probeFallbackSingle, nil
	}
	if p.expectedSize > 0 && total != p.expectedSize {
		_ = resp.Body.Close()
		return DownloadResult{}, probeDone, ErrSizeMismatch
	}
	if p.resume && offset > 0 && p.savedMetaValid {
		if p.savedMeta.TotalBytes > 0 && total != p.savedMeta.TotalBytes {
			_ = resp.Body.Close()
			return p.restartOrFail(restarted, ErrSizeMismatch)
		}
		if p.savedMeta.ETag != "" {
			respETag := strings.TrimSpace(resp.Header.Get("ETag"))
			if respETag != p.savedMeta.ETag {
				_ = resp.Body.Close()
				return p.restartOrFail(restarted, fmt.Errorf("%w: etag mismatch on resume", ErrInvalidContentRange))
			}
		}
	}
	res, err := p.runRangeTransfer(ctx, resp, offset, respEnd, total)
	return res, probeDone, err
}

func (p *downloadPlan) restartOrFail(restarted bool, err error) (DownloadResult, probeAction, error) {
	if !restarted {
		return DownloadResult{}, probeRestartZero, nil
	}
	return DownloadResult{}, probeDone, err
}

func (p *downloadPlan) runRangeTransfer(ctx context.Context, resp *http.Response, offset, firstEnd, total int64) (DownloadResult, error) {
	flags := os.O_CREATE | os.O_RDWR
	if offset == 0 {
		flags |= os.O_TRUNC
	}
	file, err := os.OpenFile(p.partPath, flags, 0o600)
	if err != nil {
		_ = resp.Body.Close()
		return DownloadResult{}, &FileIOError{Op: "open", Err: err}
	}

	chunkBytes := p.chunkBytes
	if p.adaptiveChunk && total >= largeChunkThreshold {
		chunkBytes = largeChunkBytes
	}
	etag, ifRange, _ := extractWindowMetadata(resp, p.url)
	progress := newProgressTracker(p.onProgress, offset, total)
	cfg := windowConfig{
		client:       p.client,
		sourceURL:    p.url,
		sourceOrigin: p.origin,
		baseHeaders:  p.headers,
		offset:       offset,
		firstEnd:     firstEnd,
		totalBytes:   total,
		chunkBytes:   chunkBytes,
		concurrency:  p.concurrency,
		computeSHA:   p.expectedSHA != "",
		progress:     progress,
		onStart: func(winETag, winIfRange string) error {
			etag, ifRange = winETag, winIfRange
			return savePartMeta(p.partPath, partMeta{
				ContiguousBytes: offset,
				TotalBytes:      total,
				ETag:            winETag,
				IfRange:         winIfRange,
				ExpectedSHA256:  p.expectedSHA,
			})
		},
	}
	written, shaHex, winErr := runParallelWindow(ctx, cfg, resp, file)
	if winErr != nil {
		syncErr := file.Sync()
		closeErr := file.Close()
		if syncErr == nil && closeErr == nil && !isTruncateFileIOError(winErr) && written >= 0 {
			_ = savePartMeta(p.partPath, partMeta{
				ContiguousBytes: written,
				TotalBytes:      total,
				ETag:            etag,
				IfRange:         ifRange,
				ExpectedSHA256:  p.expectedSHA,
			})
		}
		return DownloadResult{}, winErr
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return DownloadResult{}, &FileIOError{Op: "sync", Err: err}
	}
	if err := file.Close(); err != nil {
		return DownloadResult{}, &FileIOError{Op: "close", Err: err}
	}
	if written != total {
		return DownloadResult{}, ErrSizeMismatch
	}
	return p.finalize(total, shaHex, offset > 0, true, false)
}

func (p *downloadPlan) handle416(resp *http.Response, offset int64, restarted bool) (DownloadResult, probeAction, error) {
	total, ok := parseUnsatisfiedRangeTotal(resp.Header)
	respETag := strings.TrimSpace(resp.Header.Get("ETag"))
	_ = resp.Body.Close()
	if offset == 0 {
		return DownloadResult{}, probeFallbackSingle, nil
	}
	if p.resume && ok && offset == total && p.savedMetaValid && p.savedMeta.ContiguousBytes == total {
		if p.savedMeta.TotalBytes > 0 && p.savedMeta.TotalBytes != total {
			return p.restartOrFail(restarted, ErrSizeMismatch)
		}
		if p.expectedSize > 0 && total != p.expectedSize {
			return DownloadResult{}, probeDone, ErrSizeMismatch
		}
		if p.savedMeta.ETag != "" {
			if respETag != "" && respETag != p.savedMeta.ETag {
				return p.restartOrFail(restarted, fmt.Errorf("%w: etag mismatch on 416", ErrInvalidContentRange))
			}
			if respETag == "" && p.expectedSHA == "" {
				return p.restartOrFail(restarted, fmt.Errorf("%w: missing etag on 416", ErrInvalidContentRange))
			}
		}
		progress := newProgressTracker(p.onProgress, total, total)
		progress.report(total, true)
		res, err := p.finalize(total, "", true, true, true)
		return res, probeDone, err
	}
	if !restarted {
		return DownloadResult{}, probeRestartZero, nil
	}
	return DownloadResult{}, probeFallbackSingle, nil
}

func (p *downloadPlan) downloadSingleStream(ctx context.Context) (DownloadResult, error) {
	resp, err := openWithRetry(ctx, p.client, http.MethodGet, p.url, p.headers)
	if err != nil {
		return DownloadResult{}, err
	}
	if resp.StatusCode != http.StatusOK {
		status := resp.StatusCode
		_ = resp.Body.Close()
		return DownloadResult{}, &HTTPStatusError{StatusCode: status, URL: p.url}
	}
	return p.stream200Response(ctx, resp)
}

func (p *downloadPlan) stream200Response(ctx context.Context, resp *http.Response) (DownloadResult, error) {
	defer resp.Body.Close()
	if err := ensureIdentityEncoding(resp.Header); err != nil {
		return DownloadResult{}, err
	}
	expectedLen, hasLen := parseExactContentLength(resp.Header)
	if p.expectedSize > 0 && hasLen && expectedLen != p.expectedSize {
		return DownloadResult{}, ErrSizeMismatch
	}
	reportedTotal := expectedLen
	if !hasLen && p.expectedSize > 0 {
		reportedTotal = p.expectedSize
	}

	etag, ifRange, _ := extractWindowMetadata(resp, p.url)
	metaTotal := int64(0)
	if hasLen {
		metaTotal = expectedLen
	}
	file, err := os.OpenFile(p.partPath, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o600)
	if err != nil {
		return DownloadResult{}, &FileIOError{Op: "open", Err: err}
	}
	removePartMeta(p.partPath)
	written, sumHex, streamErr := copySingleStream(ctx, resp.Body, file, expectedLen, hasLen, p.expectedSHA != "", newProgressTracker(p.onProgress, 0, reportedTotal))
	if streamErr != nil {
		syncErr := file.Sync()
		closeErr := file.Close()
		if syncErr == nil && closeErr == nil && written > 0 {
			_ = savePartMeta(p.partPath, partMeta{
				ContiguousBytes: written,
				TotalBytes:      metaTotal,
				ETag:            etag,
				IfRange:         ifRange,
				ExpectedSHA256:  p.expectedSHA,
			})
		}
		return DownloadResult{}, streamErr
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return DownloadResult{}, &FileIOError{Op: "sync", Err: err}
	}
	if err := file.Close(); err != nil {
		return DownloadResult{}, &FileIOError{Op: "close", Err: err}
	}
	return p.finalize(written, sumHex, false, false, false)
}

func copySingleStream(ctx context.Context, body io.Reader, file *os.File, expectedLen int64, hasLen, computeSHA bool, progress *progressTracker) (int64, string, error) {
	progress.report(0, true)
	var hasher hash.Hash
	if computeSHA {
		hasher = sha256.New()
	}
	bp := ioSliceBufPool.Get().(*[]byte)
	defer ioSliceBufPool.Put(bp)
	buf := *bp
	var written int64
	for {
		if ctx.Err() != nil {
			return written, "", ctx.Err()
		}
		n, readErr := body.Read(buf)
		if n > 0 {
			nextWritten := written + int64(n)
			if hasLen && nextWritten > expectedLen {
				return written, "", ErrSizeMismatch
			}
			if _, wErr := file.Write(buf[:n]); wErr != nil {
				return written, "", &FileIOError{Op: "write", Err: wErr}
			}
			if hasher != nil {
				_, _ = hasher.Write(buf[:n])
			}
			written = nextWritten
			progress.report(written, false)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return written, "", readErr
		}
	}
	if hasLen && written != expectedLen {
		return written, "", io.ErrUnexpectedEOF
	}
	progress.report(written, true)
	if hasher == nil {
		return written, "", nil
	}
	return written, hex.EncodeToString(hasher.Sum(nil)), nil
}

func (p *downloadPlan) finalize(expectedBytes int64, precomputedSHA string, resumed, usedRange, needsSync bool) (DownloadResult, error) {
	st, err := os.Stat(p.partPath)
	if err != nil {
		return DownloadResult{}, &FileIOError{Op: "stat", Err: err}
	}
	if st.Size() != expectedBytes {
		return DownloadResult{}, ErrSizeMismatch
	}
	if p.expectedSize > 0 && st.Size() != p.expectedSize {
		return DownloadResult{}, ErrSizeMismatch
	}
	actualSHA := precomputedSHA
	if actualSHA == "" && p.expectedSHA != "" {
		actualSHA, err = hashFileSHA256(p.partPath)
		if err != nil {
			return DownloadResult{}, err
		}
	}
	if p.expectedSHA != "" && subtle.ConstantTimeCompare([]byte(actualSHA), []byte(p.expectedSHA)) != 1 {
		_ = os.Remove(p.partPath)
		removePartMeta(p.partPath)
		return DownloadResult{}, ErrChecksumMismatch
	}
	if needsSync {
		if err := syncPartFile(p.partPath); err != nil {
			return DownloadResult{}, err
		}
	}
	if err := os.Rename(p.partPath, p.destPath); err != nil {
		return DownloadResult{}, &FileIOError{Op: "rename", Err: err}
	}
	removePartMeta(p.partPath)
	return DownloadResult{
		DestPath:   p.destPath,
		TotalBytes: st.Size(),
		SHA256:     actualSHA,
		Resumed:    resumed,
		UsedRange:  usedRange,
	}, nil
}

func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", &FileIOError{Op: "open", Err: err}
	}
	defer f.Close()
	var size int64 = -1
	if st, sErr := f.Stat(); sErr == nil {
		size = st.Size()
	}
	h := sha256.New()
	if _, err := fileio.CopyHashFile(nil, h, f, size); err != nil {
		return "", &FileIOError{Op: "read", Err: err}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func syncPartFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return &FileIOError{Op: "open", Err: err}
	}
	syncErr := f.Sync()
	closeErr := f.Close()
	if syncErr != nil {
		return &FileIOError{Op: "sync", Err: syncErr}
	}
	if closeErr != nil {
		return &FileIOError{Op: "close", Err: closeErr}
	}
	return nil
}
