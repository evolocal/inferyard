package provisioning

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"strings"
	"sync"
)

const (
	// DefaultChunkBytes is the 4 MiB Range window chunk size matching parallel_range.py.
	DefaultChunkBytes int64 = 4 * 1024 * 1024
	// largeChunkThreshold switches adaptive downloads >= 256 MiB to 16 MiB Range chunks.
	largeChunkThreshold int64 = 256 * 1024 * 1024
	largeChunkBytes     int64 = 16 * 1024 * 1024
	// DefaultConcurrency is the 6-worker sliding-window concurrency matching parallel_range.py.
	DefaultConcurrency = 6
	// DefaultMaxChunkRetries is the per-chunk retry count matching range_window.py.
	DefaultMaxChunkRetries = 2
	ioSliceBytes           = 64 * 1024
)

var ioSliceBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, ioSliceBytes)
		return &b
	},
}

var errETagChanged = errors.New("etag_changed_mid_transfer")

func dlErr(reason, stage, cause string) *PreparationError {
	return NewPrepError(reason, 2, FailureDetails(stage, cause))
}
func diskErr(err error) *PreparationError {
	prep := NewPrepError("io_error", 4, FailureDetails("disk_write", ClassifyOSError(err)))
	prep.Err = err
	return prep
}

type transferSpec struct {
	client                  *HTTPClient
	url                     string
	headers                 http.Header
	authOrigin              *URLOrigin
	offset, baseOffset      int64
	resume, useFileTotal    bool
	incompleteReason        string
	allowedEncodings        []string
	openWriter              func(appendMode bool, initialOffset int64) (io.WriteCloser, error)
	openPrefixHash          func(ctx context.Context, initialOffset int64) (hash.Hash, error)
	onInvalidRange          func()
	emitter                 *ProgressEmitter
	combinedTotal           *int64
	stage, detail           string
	step, stepTotal         *int
	chunkBytes              int64
	adaptiveChunk           bool
	concurrency, maxRetries int
}
type transferOutcome struct {
	downloaded     int64
	fileTotal      *int64
	sha256         string
	finalURL, etag string
}

func (s transferSpec) resolveTotal(fileTotal *int64) *int64 {
	if s.combinedTotal != nil {
		return s.combinedTotal
	}
	if s.useFileTotal {
		return fileTotal
	}
	return nil
}
func (s transferSpec) makeProgress(reportedTotal *int64) progressContext {
	return progressContext{
		emitter: s.emitter, baseOffset: s.baseOffset, reportedTotal: reportedTotal,
		stage: s.stage, step: s.step, stepTotal: s.stepTotal, detail: s.detail,
	}
}

type byteRange struct{ start, end int64 }

type windowCoordinator struct {
	mu                       sync.Mutex
	cond                     *sync.Cond
	stopCh                   chan struct{}
	stopOnce                 sync.Once
	sourceURL, directURL     string
	sourceOrigin             URLOrigin
	baseHeaders, cdnHeaders  http.Header
	totalBytes               int64
	expectedETag, ifRange    string
	progress                 progressContext
	committed, bufferedBytes int64
	maxEmitted               int64
	inFlight                 map[int]int64
	completed                map[int][]byte
	firstErr                 error
}

func newWindowCoordinator(
	sourceURL, initialDirect string, baseHeaders http.Header, initialOffset, totalBytes int64,
	expectedETag, ifRange string, progress progressContext,
) *windowCoordinator {
	cdnHeaders := cloneHeaderWith(baseHeaders, nil)
	deleteAuthorizationHeader(cdnHeaders)
	c := &windowCoordinator{
		stopCh: make(chan struct{}), sourceURL: sourceURL, sourceOrigin: OriginOf(sourceURL),
		directURL: initialDirect, baseHeaders: cloneHeaderWith(baseHeaders, nil), cdnHeaders: cdnHeaders,
		totalBytes: totalBytes, expectedETag: expectedETag, ifRange: ifRange,
		progress: progress, committed: initialOffset, maxEmitted: initialOffset,
		inFlight: map[int]int64{}, completed: map[int][]byte{},
	}
	c.cond = sync.NewCond(&c.mu)
	return c
}

func (c *windowCoordinator) stop() {
	c.stopOnce.Do(func() { close(c.stopCh) })
	c.mu.Lock()
	c.cond.Broadcast()
	c.mu.Unlock()
}
func (c *windowCoordinator) isStopped() bool {
	select {
	case <-c.stopCh:
		return true
	default:
		return false
	}
}
func (c *windowCoordinator) emitLocked() {
	raw := c.committed + c.bufferedBytes
	for _, n := range c.inFlight {
		raw += n
	}
	if c.progress.reportedTotal != nil && raw > *c.progress.reportedTotal {
		raw = *c.progress.reportedTotal
	}
	c.maxEmitted = max(c.maxEmitted, raw)
	c.progress.emit(c.maxEmitted, false)
}
func (c *windowCoordinator) reportInFlight(idx int, cur int64) {
	c.mu.Lock()
	if !c.isStopped() {
		c.inFlight[idx] = cur
		c.emitLocked()
	}
	c.mu.Unlock()
}
func (c *windowCoordinator) clearInFlight(idx int) string {
	c.mu.Lock()
	delete(c.inFlight, idx)
	d := c.directURL
	c.mu.Unlock()
	return d
}
func (c *windowCoordinator) recordError(err error) {
	c.mu.Lock()
	if c.firstErr == nil {
		c.firstErr = err
	}
	c.mu.Unlock()
	c.stop()
}
func (c *windowCoordinator) finishChunk(idx int, payload []byte) {
	c.mu.Lock()
	delete(c.inFlight, idx)
	c.completed[idx] = payload
	c.bufferedBytes += int64(len(payload))
	c.emitLocked()
	c.cond.Broadcast()
	c.mu.Unlock()
}
func (c *windowCoordinator) popReadyChunk(idx int) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		if payload, ok := c.completed[idx]; ok {
			delete(c.completed, idx)
			c.bufferedBytes -= int64(len(payload))
			return payload, nil
		}
		if c.firstErr != nil {
			return nil, c.firstErr
		}
		c.cond.Wait()
	}
}

func readExactChunk(body io.Reader, expectedLen int64, incompleteReason string, isStopped func() bool, onProgress func(int64)) ([]byte, error) {
	bp := ioSliceBufPool.Get().(*[]byte)
	defer ioSliceBufPool.Put(bp)
	out, buf, pending := make([]byte, 0, expectedLen), *bp, int64(0)
	for !isStopped() {
		n, err := body.Read(buf)
		if n > 0 {
			if int64(len(out))+int64(n) > expectedLen {
				return nil, dlErr(incompleteReason, "download_body", "transfer_error")
			}
			out = append(out, buf[:n]...)
			if pending += int64(n); pending >= ioSliceBytes {
				onProgress(int64(len(out)))
				pending = 0
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}
	if isStopped() {
		return nil, nil
	}
	if int64(len(out)) != expectedLen {
		return nil, io.ErrUnexpectedEOF
	}
	return out, nil
}

func fetchRangeAttempt(
	ctx context.Context, spec transferSpec, coord *windowCoordinator,
	idx int, start, end int64, refreshedAuth *bool, canRetry bool,
) (payload []byte, retryImmediate, retryLater bool, fatalErr error) {
	direct := coord.clearInFlight(idx)
	targetURL, hdrs := coord.sourceURL, coord.baseHeaders
	if direct != "" {
		targetURL = direct
		if OriginOf(direct) != coord.sourceOrigin {
			hdrs = coord.cdnHeaders
		}
	}
	extra := map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", start, end)}
	if coord.ifRange != "" {
		extra["If-Range"] = coord.ifRange
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		if isContextCanceled(ctx, err) {
			return nil, false, false, context.Canceled
		}
		return nil, false, false, dlErr(spec.incompleteReason, "download_body", "transfer_error")
	}
	req.Header = cloneHeaderWith(hdrs, extra)
	resp, err := spec.client.DoWithAuthOrigin(req, spec.authOrigin)
	if err != nil {
		if coord.isStopped() {
			return nil, false, false, nil
		}
		if isContextCanceled(ctx, err) {
			return nil, false, false, context.Canceled
		}
		if canRetry {
			return nil, false, true, nil
		}
		return nil, false, false, dlErr(spec.incompleteReason, "download_body", ClassifyNetError(err))
	}
	defer resp.Body.Close()
	if direct != "" && (resp.StatusCode == 401 || resp.StatusCode == 403) && !*refreshedAuth {
		coord.mu.Lock()
		if coord.directURL == direct {
			coord.directURL = ""
		}
		coord.mu.Unlock()
		*refreshedAuth = true
		return nil, true, false, nil
	}
	if isRetryableHTTPStatus(resp.StatusCode) && canRetry {
		return nil, false, true, nil
	}
	if resp.StatusCode == http.StatusOK && coord.ifRange != "" {
		return nil, false, false, errETagChanged
	}
	if resp.StatusCode != http.StatusPartialContent {
		cause := "transfer_error"
		if resp.StatusCode >= 400 {
			cause = ClassifyHTTPStatus(resp.StatusCode)
		}
		return nil, false, false, dlErr(spec.incompleteReason, "download_body", cause)
	}
	if err := ensureAllowedContentEncoding(resp.Header, spec.allowedEncodings, spec.incompleteReason); err != nil {
		return nil, false, false, err
	}
	ok, respEnd, respTotal := parseBoundedContentRange(resp.Header, start, &end)
	if respETag := strings.TrimSpace(resp.Header.Get("ETag")); coord.expectedETag != "" && respETag != "" && respETag != coord.expectedETag {
		return nil, false, false, errETagChanged
	}
	if !ok || respEnd != end || (respTotal != nil && *respTotal != coord.totalBytes) {
		return nil, false, false, dlErr(spec.incompleteReason, "download_body", "transfer_error")
	}
	if targetURL == coord.sourceURL {
		if resolved := resp.Request.URL.String(); resolved != "" && resolved != coord.sourceURL {
			coord.mu.Lock()
			coord.directURL = resolved
			coord.mu.Unlock()
		}
	}
	data, rErr := readExactChunk(resp.Body, end-start+1, spec.incompleteReason, coord.isStopped, func(cur int64) {
		coord.reportInFlight(idx, cur)
	})
	if rErr != nil {
		var prepErr *PreparationError
		if errors.As(rErr, &prepErr) {
			return nil, false, false, prepErr
		}
		if coord.isStopped() {
			return nil, false, false, nil
		}
		if isContextCanceled(ctx, rErr) {
			return nil, false, false, context.Canceled
		}
		if canRetry {
			return nil, false, true, nil
		}
		return nil, false, false, dlErr(spec.incompleteReason, "download_body", ClassifyNetError(rErr))
	}
	return data, false, false, nil
}

func fetchRangeWorker(ctx context.Context, spec transferSpec, coord *windowCoordinator, idx int, start, end int64, initialAttempt int) {
	refreshedAuth, attempt := false, initialAttempt
	for !coord.isStopped() {
		payload, retryNow, retryLater, fatalErr := fetchRangeAttempt(ctx, spec, coord, idx, start, end, &refreshedAuth, attempt < spec.maxRetries)
		switch {
		case retryNow:
		case retryLater:
			attempt++
			if !retryBackoff(ctx, attempt) {
				if isContextCanceled(ctx, ctx.Err()) {
					coord.recordError(context.Canceled)
				} else {
					coord.recordError(dlErr(spec.incompleteReason, "download_body", ClassifyNetError(ctx.Err())))
				}
				return
			}
		case fatalErr != nil:
			coord.recordError(fatalErr)
			return
		case payload != nil:
			coord.finishChunk(idx, payload)
			return
		default:
			return
		}
	}
}

func runParallelTransfer(
	ctx context.Context, openedFirst *http.Response, spec transferSpec, firstEnd, totalBytes int64,
) (transferOutcome, error) {
	tCopy := totalBytes
	progress := spec.makeProgress(spec.resolveTotal(&tCopy))
	w, err := spec.openWriter(spec.resume && spec.offset > 0, spec.offset)
	if err != nil {
		return transferOutcome{}, err
	}
	chunkBytes := spec.chunkBytes
	if spec.adaptiveChunk && totalBytes >= largeChunkThreshold {
		chunkBytes = largeChunkBytes
	}
	var ranges []byteRange
	for cur := firstEnd + 1; cur < totalBytes; cur += chunkBytes {
		ranges = append(ranges, byteRange{start: cur, end: min(cur+chunkBytes-1, totalBytes-1)})
	}
	resolvedFirst, initialDirect := openedFirst.Request.URL.String(), ""
	if resolvedFirst != "" && resolvedFirst != spec.url {
		initialDirect = resolvedFirst
	}
	firstETag := strings.TrimSpace(openedFirst.Header.Get("ETag"))
	ifRange := firstETag
	if ifRange == "" || strings.HasPrefix(ifRange, "W/") {
		ifRange = strings.TrimSpace(openedFirst.Header.Get("Last-Modified"))
	}
	winCtx, cancelWin := context.WithCancel(ctx)
	coord := newWindowCoordinator(spec.url, initialDirect, spec.headers, spec.offset, totalBytes, firstETag, ifRange, progress)
	coord.mu.Lock()
	coord.emitLocked()
	coord.mu.Unlock()

	var wg sync.WaitGroup
	windowLimit, nextSubmit := max(1, spec.concurrency), 0
	submitNext := func() {
		r, idx := ranges[nextSubmit], nextSubmit+1
		nextSubmit++
		wg.Add(1)
		go func() { defer wg.Done(); fetchRangeWorker(winCtx, spec, coord, idx, r.start, r.end, 0) }()
	}
	for nextSubmit < len(ranges) && nextSubmit < max(1, windowLimit-1) {
		submitNext()
	}
	defer func() { coord.stop(); cancelWin(); wg.Wait() }()
	failClose := func(retErr error) (transferOutcome, error) {
		_ = w.Close()
		if coord.committed > spec.offset {
			progress.emit(coord.committed, true)
		}
		return transferOutcome{}, retErr
	}
	firstPayload, fErr := readExactChunk(openedFirst.Body, firstEnd-spec.offset+1, spec.incompleteReason, func() bool {
		return len(ranges) == 0 && coord.isStopped()
	}, func(cur int64) { coord.reportInFlight(0, cur) })
	if fErr != nil {
		if isContextCanceled(ctx, fErr) {
			fErr = context.Canceled
		} else {
			var prepErr *PreparationError
			if !errors.As(fErr, &prepErr) && spec.maxRetries > 0 && !coord.isStopped() {
				coord.clearInFlight(0)
				fetchRangeWorker(winCtx, spec, coord, 0, spec.offset, firstEnd, 1)
				firstPayload, fErr = coord.popReadyChunk(0)
			} else if !errors.As(fErr, &prepErr) {
				fErr = dlErr(spec.incompleteReason, "download_body", ClassifyNetError(fErr))
			}
		}
	}
	if fErr != nil {
		return failClose(fErr)
	}
	var hasher hash.Hash
	if spec.offset == 0 {
		hasher = sha256.New()
	} else if spec.resume && spec.openPrefixHash != nil {
		var hErr error
		hasher, hErr = spec.openPrefixHash(ctx, spec.offset)
		if hErr != nil {
			if isContextCanceled(ctx, hErr) {
				return failClose(context.Canceled)
			}
			hasher = nil
		}
	}
	commit := func(p []byte) error {
		if _, wErr := w.Write(p); wErr != nil {
			return diskErr(wErr)
		}
		if hasher != nil {
			_, _ = hasher.Write(p)
		}
		coord.mu.Lock()
		coord.committed += int64(len(p))
		coord.emitLocked()
		coord.mu.Unlock()
		return nil
	}
	coord.clearInFlight(0)
	if err := commit(firstPayload); err != nil {
		return failClose(err)
	}
	for idx := 1; idx <= len(ranges); idx++ {
		if isContextCanceled(ctx, nil) {
			return failClose(context.Canceled)
		}
		for nextSubmit < len(ranges) && (nextSubmit+1-idx) < windowLimit {
			submitNext()
		}
		if payload, pErr := coord.popReadyChunk(idx); pErr != nil {
			return failClose(pErr)
		} else if err := commit(payload); err != nil {
			return failClose(err)
		}
	}
	if err := w.Close(); err != nil {
		return transferOutcome{}, diskErr(err)
	}
	progress.emit(coord.committed, true)
	shaHex := ""
	if hasher != nil {
		shaHex = hex.EncodeToString(hasher.Sum(nil))
	}
	return transferOutcome{downloaded: coord.committed, fileTotal: &tCopy, sha256: shaHex, finalURL: firstNonEmpty(coord.directURL, resolvedFirst), etag: firstETag}, nil
}
