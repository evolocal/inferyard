package transfer

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
)

type chunkJob struct {
	index int
	start int64
	end   int64
}

type windowConfig struct {
	client        *http.Client
	sourceURL     string
	sourceOrigin  urlOrigin
	baseHeaders   http.Header
	offset        int64
	firstEnd      int64
	totalBytes    int64
	chunkBytes    int64
	concurrency   int
	computeSHA    bool
	expectedETag  string
	ifRange       string
	initialDirect string
	progress      *progressTracker
	onStart       func(etag, ifRange string) error
}

type windowState struct {
	mu              sync.Mutex
	offset          int64
	completed       map[int]int64
	inFlight        map[int]int64
	completedBytes  int64
	firstContiguous int64
	directURL       string
	firstErr        error
	cancel          context.CancelFunc
	progress        *progressTracker
}

type windowRunner struct {
	cfg   windowConfig
	state *windowState
	file  *os.File
}

type chunkAttempt struct {
	targetURL     string
	direct        string
	refreshedAuth *bool
	attempt       int
}

func newWindowState(cfg windowConfig, cancel context.CancelFunc) *windowState {
	return &windowState{
		offset:          cfg.offset,
		completed:       make(map[int]int64),
		inFlight:        make(map[int]int64),
		firstContiguous: cfg.offset,
		directURL:       cfg.initialDirect,
		cancel:          cancel,
		progress:        cfg.progress,
	}
}

func (s *windowState) recordError(err error) {
	if err == nil {
		return
	}
	s.mu.Lock()
	if s.firstErr == nil {
		s.firstErr = err
	}
	s.mu.Unlock()
	s.cancel()
}

func (s *windowState) getErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.firstErr
}

func (s *windowState) getDirectURL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.directURL
}

func (s *windowState) setDirectURL(candidate, sourceURL string) {
	if candidate == "" || candidate == sourceURL {
		return
	}
	s.mu.Lock()
	s.directURL = candidate
	s.mu.Unlock()
}

func (s *windowState) clearDirectURL(stale string) {
	s.mu.Lock()
	if s.directURL == stale {
		s.directURL = ""
	}
	s.mu.Unlock()
}

func (s *windowState) reportInFlight(index int, written int64, firstEndPos int64) {
	s.mu.Lock()
	s.inFlight[index] = written
	if index == 0 && firstEndPos > s.firstContiguous {
		s.firstContiguous = firstEndPos
	}
	total := s.totalDownloadedLocked()
	s.mu.Unlock()
	s.progress.report(total, false)
}

func (s *windowState) resetInFlight(index int) {
	s.mu.Lock()
	delete(s.inFlight, index)
	if index == 0 {
		s.firstContiguous = s.offset
	}
	s.mu.Unlock()
}

func (s *windowState) markCompleted(index int, start, end int64) {
	s.mu.Lock()
	delete(s.inFlight, index)
	if _, exists := s.completed[index]; !exists {
		s.completed[index] = end + 1
		s.completedBytes += end - start + 1
	}
	total := s.totalDownloadedLocked()
	s.mu.Unlock()
	s.progress.report(total, false)
}

func (s *windowState) totalDownloadedLocked() int64 {
	total := s.offset + s.completedBytes
	for _, n := range s.inFlight {
		total += n
	}
	return total
}

func (s *windowState) contiguousBytes() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	end0, ok := s.completed[0]
	if !ok {
		return s.firstContiguous
	}
	cursor := end0
	for idx := 1; ; idx++ {
		nextEnd, done := s.completed[idx]
		if !done {
			break
		}
		cursor = nextEnd
	}
	return cursor
}

func buildRemainingJobs(firstEnd, totalBytes, chunkBytes int64) []chunkJob {
	var jobs []chunkJob
	idx := 1
	for cursor := firstEnd + 1; cursor < totalBytes; cursor += chunkBytes {
		end := min(cursor+chunkBytes-1, totalBytes-1)
		jobs = append(jobs, chunkJob{index: idx, start: cursor, end: end})
		idx++
	}
	return jobs
}

func extractWindowMetadata(firstResp *http.Response, sourceURL string) (etag, ifRange, directURL string) {
	etag = strings.TrimSpace(firstResp.Header.Get("ETag"))
	if etag != "" && !strings.HasPrefix(etag, "W/") {
		ifRange = etag
	} else {
		ifRange = strings.TrimSpace(firstResp.Header.Get("Last-Modified"))
	}
	if firstResp.Request != nil && firstResp.Request.URL != nil {
		resolved := firstResp.Request.URL.String()
		if resolved != "" && resolved != sourceURL {
			directURL = resolved
		}
	}
	return etag, ifRange, directURL
}

func runParallelWindow(ctx context.Context, cfg windowConfig, firstResp *http.Response, file *os.File) (int64, string, error) {
	winCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	cfg.expectedETag, cfg.ifRange, cfg.initialDirect = extractWindowMetadata(firstResp, cfg.sourceURL)
	if cfg.onStart != nil {
		if err := cfg.onStart(cfg.expectedETag, cfg.ifRange); err != nil {
			_ = firstResp.Body.Close()
			return cfg.offset, "", &FileIOError{Op: "write", Err: err}
		}
	}
	if cfg.totalBytes > cfg.offset {
		_ = file.Truncate(cfg.totalBytes)
	}
	runner := &windowRunner{cfg: cfg, state: newWindowState(cfg, cancel), file: file}
	cfg.progress.setTotal(cfg.totalBytes)
	cfg.progress.report(cfg.offset, true)

	jobs := buildRemainingJobs(cfg.firstEnd, cfg.totalBytes, cfg.chunkBytes)
	var wg sync.WaitGroup
	runner.startWorkers(winCtx, jobs, &wg)

	inlineSHA := cfg.computeSHA && cfg.offset == 0 && len(jobs) == 0
	firstJob := chunkJob{index: 0, start: cfg.offset, end: cfg.firstEnd}
	shaHex, firstErr := runner.consumeFirstChunk(winCtx, firstResp, firstJob, inlineSHA)
	if firstErr != nil {
		runner.state.recordError(firstErr)
	}
	wg.Wait()

	if err := runner.state.getErr(); err != nil {
		contiguous := runner.state.contiguousBytes()
		if tErr := file.Truncate(contiguous); tErr != nil {
			return cfg.offset, "", errors.Join(err, &FileIOError{Op: "truncate", Err: tErr})
		}
		return contiguous, "", err
	}
	if winCtx.Err() != nil {
		contiguous := runner.state.contiguousBytes()
		if tErr := file.Truncate(contiguous); tErr != nil {
			return cfg.offset, "", errors.Join(winCtx.Err(), &FileIOError{Op: "truncate", Err: tErr})
		}
		return contiguous, "", winCtx.Err()
	}
	cfg.progress.report(cfg.totalBytes, true)
	return cfg.totalBytes, shaHex, nil
}

func (r *windowRunner) startWorkers(ctx context.Context, jobs []chunkJob, wg *sync.WaitGroup) {
	if len(jobs) == 0 {
		return
	}
	workerCount := min(max(r.cfg.concurrency, 1), len(jobs))
	jobCh := make(chan chunkJob, workerCount)
	for range workerCount {
		wg.Add(1)
		go r.workerLoop(ctx, jobCh, wg)
	}
	go feedJobs(ctx, jobCh, jobs)
}

func (r *windowRunner) workerLoop(ctx context.Context, jobCh <-chan chunkJob, wg *sync.WaitGroup) {
	defer wg.Done()
	for job := range jobCh {
		if ctx.Err() != nil {
			return
		}
		if _, err := r.fetchChunk(ctx, job, false); err != nil {
			r.state.recordError(err)
			return
		}
	}
}

func feedJobs(ctx context.Context, jobCh chan<- chunkJob, jobs []chunkJob) {
	defer close(jobCh)
	for _, job := range jobs {
		select {
		case <-ctx.Done():
			return
		case jobCh <- job:
		}
	}
}

func (r *windowRunner) consumeFirstChunk(ctx context.Context, resp *http.Response, job chunkJob, computeSHA bool) (string, error) {
	shaHex, err := r.writeExactBody(ctx, resp.Body, job, computeSHA)
	_ = resp.Body.Close()
	if err == nil {
		r.state.markCompleted(job.index, job.start, job.end)
		return shaHex, nil
	}
	if !isRetryableError(ctx, err) {
		return "", err
	}
	r.state.resetInFlight(job.index)
	return r.fetchChunk(ctx, job, computeSHA)
}

func (r *windowRunner) fetchChunk(ctx context.Context, job chunkJob, computeSHA bool) (string, error) {
	refreshedAuth := false
	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		r.state.resetInFlight(job.index)
		resp, targetURL, direct, err := r.openChunk(ctx, job)
		if err != nil {
			if attempt < defaultMaxRetries && isRetryableError(ctx, err) && sleepBackoff(ctx, attempt+1) {
				continue
			}
			return "", err
		}
		meta := chunkAttempt{
			targetURL:     targetURL,
			direct:        direct,
			refreshedAuth: &refreshedAuth,
			attempt:       attempt,
		}
		shaHex, retry, respErr := r.handleChunkResp(ctx, resp, job, meta, computeSHA)
		if retry {
			continue
		}
		return shaHex, respErr
	}
}

func (r *windowRunner) openChunk(ctx context.Context, job chunkJob) (*http.Response, string, string, error) {
	direct := r.state.getDirectURL()
	targetURL := r.cfg.sourceURL
	stripAuth := false
	if direct != "" {
		targetURL = direct
		if parsed, err := url.Parse(direct); err == nil && originOf(parsed) != r.cfg.sourceOrigin {
			stripAuth = true
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, targetURL, direct, err
	}
	req.Header = cloneHeaders(r.cfg.baseHeaders, stripAuth)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", job.start, job.end))
	if r.cfg.ifRange != "" {
		req.Header.Set("If-Range", r.cfg.ifRange)
	}
	resp, err := r.cfg.client.Do(req)
	return resp, targetURL, direct, err
}

func (r *windowRunner) handleChunkResp(ctx context.Context, resp *http.Response, job chunkJob, meta chunkAttempt, computeSHA bool) (string, bool, error) {
	defer resp.Body.Close()
	if r.shouldRefreshDirectAuth(resp.StatusCode, meta) {
		return "", true, nil
	}
	if isTransientStatus(resp.StatusCode) && meta.attempt < defaultMaxRetries {
		retry, err := r.retryAfterTransient(ctx, resp.Body, meta.attempt)
		return "", retry, err
	}
	if err := r.validateChunkHeaders(resp, job); err != nil {
		return "", false, err
	}
	r.recordResolvedDirectURL(meta.targetURL, resp)
	shaHex, err := r.writeExactBody(ctx, resp.Body, job, computeSHA)
	if err != nil {
		if meta.attempt < defaultMaxRetries && isRetryableError(ctx, err) && sleepBackoff(ctx, meta.attempt+1) {
			return "", true, nil
		}
		return "", false, err
	}
	r.state.markCompleted(job.index, job.start, job.end)
	return shaHex, false, nil
}

func (r *windowRunner) shouldRefreshDirectAuth(status int, meta chunkAttempt) bool {
	if meta.direct == "" || *meta.refreshedAuth {
		return false
	}
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		return false
	}
	r.state.clearDirectURL(meta.direct)
	*meta.refreshedAuth = true
	return true
}

func (r *windowRunner) retryAfterTransient(ctx context.Context, body io.Reader, attempt int) (bool, error) {
	_, _ = io.CopyN(io.Discard, body, 4096)
	if sleepBackoff(ctx, attempt+1) {
		return true, nil
	}
	return false, ctx.Err()
}

func (r *windowRunner) recordResolvedDirectURL(targetURL string, resp *http.Response) {
	if targetURL == r.cfg.sourceURL && resp.Request != nil && resp.Request.URL != nil {
		r.state.setDirectURL(resp.Request.URL.String(), r.cfg.sourceURL)
	}
}

func (r *windowRunner) validateChunkHeaders(resp *http.Response, job chunkJob) error {
	if resp.StatusCode != http.StatusPartialContent {
		return &HTTPStatusError{StatusCode: resp.StatusCode, URL: r.cfg.sourceURL}
	}
	if err := ensureIdentityEncoding(resp.Header); err != nil {
		return err
	}
	respEnd, respTotal, hasTotal, ok := parseBoundedContentRange(resp.Header, job.start, job.end)
	if !ok || respEnd != job.end {
		return ErrInvalidContentRange
	}
	if hasTotal && respTotal != r.cfg.totalBytes {
		return ErrSizeMismatch
	}
	if r.cfg.expectedETag != "" {
		respETag := strings.TrimSpace(resp.Header.Get("ETag"))
		if isStrongETag(r.cfg.expectedETag) {
			if respETag == "" || respETag != r.cfg.expectedETag {
				return fmt.Errorf("%w: etag missing or changed mid-transfer", ErrInvalidContentRange)
			}
		} else if respETag != "" && respETag != r.cfg.expectedETag {
			return fmt.Errorf("%w: etag changed mid-transfer", ErrInvalidContentRange)
		}
	}
	return nil
}

func (r *windowRunner) writeExactBody(ctx context.Context, body io.Reader, job chunkJob, computeSHA bool) (string, error) {
	expectedLen := job.end - job.start + 1
	bp := ioSliceBufPool.Get().(*[]byte)
	defer ioSliceBufPool.Put(bp)
	buf := *bp
	var hasher hash.Hash
	if computeSHA {
		hasher = sha256.New()
	}
	var written int64
	for {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		n, readErr := body.Read(buf)
		if n > 0 {
			nextWritten := written + int64(n)
			if nextWritten > expectedLen {
				return "", ErrSizeMismatch
			}
			if _, wErr := r.file.WriteAt(buf[:n], job.start+written); wErr != nil {
				return "", &FileIOError{Op: "write", Err: wErr}
			}
			if hasher != nil {
				_, _ = hasher.Write(buf[:n])
			}
			written = nextWritten
			r.state.reportInFlight(job.index, written, job.start+written)
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return "", readErr
		}
	}
	if written != expectedLen {
		return "", io.ErrUnexpectedEOF
	}
	if hasher == nil {
		return "", nil
	}
	return hex.EncodeToString(hasher.Sum(nil)), nil
}
