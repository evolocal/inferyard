package provisioning

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"inferyard/internal/redaction"
)

const (
	defaultTransferTimeout              = 30 * time.Minute
	defaultChunkBytes             int64 = 4 * 1024 * 1024
	largeChunkThreshold           int64 = 256 * 1024 * 1024
	largeChunkBytes               int64 = 16 * 1024 * 1024
	defaultConcurrency                  = 6
	defaultMaxChunkRetries              = 2
	ioSliceBytes                        = 64 * 1024
	probeOptionalSizeConcurrency        = 6
	directorySmallFileThreshold         = 16 << 20
	directorySmallFileConcurrency       = 4
	engineArchiveConcurrency            = 4
)

var (
	ioSliceBufPool         = sync.Pool{New: func() any { b := make([]byte, ioSliceBytes); return &b }}
	errETagChanged         = errors.New("etag_changed_mid_transfer")
	renameRetryDelays      = []time.Duration{50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond, time.Second, time.Second, time.Second, time.Second, time.Second, time.Second, time.Second, time.Second, time.Second}
	renamePathFn           = os.Rename
	lstatPathFn            = os.Lstat
	retrySleepFn           = time.Sleep
	isTransientRenameErrFn = isWindowsTransientRenameErr
)

func renamePathWithRetry(oldPath, newPath string, noOverwrite bool) error {
	for attempt := 0; ; attempt++ {
		err := renamePathFn(oldPath, newPath)
		if err == nil {
			return nil
		}
		if noOverwrite {
			if _, sErr := lstatPathFn(newPath); sErr == nil {
				return os.ErrExist
			}
		}
		if !isTransientRenameErrFn(err) || attempt >= len(renameRetryDelays) {
			return err
		}
		retrySleepFn(renameRetryDelays[attempt])
	}
}

func dlErr(reason, stage, cause string) *PreparationError {
	return NewPrepError(reason, 2, FailureDetails(stage, cause))
}

func diskErr(err error) *PreparationError {
	p := NewPrepError("io_error", 4, FailureDetails("disk_write", classifyOSError(err)))
	p.Err = err
	return p
}

func classifyTransferErr(ctx context.Context, err error, incompleteReason, stage string) error {
	if _, ok := errors.AsType[*PreparationError](err); ok {
		return err
	}
	if isContextCanceled(ctx, err) {
		return context.Canceled
	}
	return dlErr(incompleteReason, stage, classifyNetError(err))
}

type downloadFileOpts struct {
	URL, DestPath, ExpectedSHA256, Token, ProxyOrigin string
	ExpectedSize, CombinedTotal                       *int64
	Resume, RequireNonEmpty                           bool
	Timeout                                           time.Duration
	Stage, VerifyStage, Detail                        string
	Step, StepTotal                                   *int
	Emitter                                           *ProgressEmitter
	AllowedContentEncodings                           []string
	Client                                            *HTTPClient
	AuthOrigin                                        *URLOrigin
	IncompleteReason, ChecksumMismatchReason          string
	BaseOffset, ChunkBytes                            int64
	UseFileTotal                                      *bool
	Concurrency                                       int
	MaxChunkRetries                                   *int
}

type downloadFileResult struct {
	Bytes                  int64
	SHA256, FinalURL, ETag string
}

type downloadJob struct {
	opts                    downloadFileOpts
	client                  *HTTPClient
	headers                 http.Header
	authOrigin              *URLOrigin
	offset, chunkBytes      int64
	adaptiveChunk, useTotal bool
	concurrency, maxRetries int
	incReason, stage        string
}

type transferOutcome struct {
	downloaded     int64
	fileTotal      *int64
	sha256         string
	finalURL, etag string
}

func (j *downloadJob) progress(fileTotal *int64) progressContext {
	total := j.opts.CombinedTotal
	if total == nil && j.useTotal {
		total = fileTotal
	}
	return progressContext{j.opts.Emitter, j.opts.BaseOffset, total, j.stage, j.opts.Detail, j.opts.Step, j.opts.StepTotal}
}

func (j *downloadJob) openPart(appendMode bool) (*os.File, error) {
	info, err := os.Lstat(j.opts.DestPath)
	if err != nil {
		f, oErr := os.OpenFile(j.opts.DestPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if oErr != nil {
			return nil, diskErr(oErr)
		}
		return f, nil
	}
	if isSymlinkOrNonRegular(info) {
		return nil, NewPrepError("output_exists", 2, nil)
	}
	f, err := os.OpenFile(j.opts.DestPath, os.O_RDWR, 0o600)
	if err != nil {
		return nil, diskErr(err)
	}
	if appendMode {
		_, err = f.Seek(0, io.SeekEnd)
	} else if err = f.Truncate(0); err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = f.Close()
		return nil, diskErr(err)
	}
	return f, nil
}

func closeSyncedFile(f *os.File) error { return firstNonNilErr(f.Sync(), f.Close()) }

func readExactChunk(ctx context.Context, body io.Reader, expectedLen int64, incompleteReason string, onDelta func(int64)) ([]byte, error) {
	bp := ioSliceBufPool.Get().(*[]byte)
	defer ioSliceBufPool.Put(bp)
	out, buf := make([]byte, 0, expectedLen), *bp
	for ctx.Err() == nil {
		n, err := body.Read(buf)
		if n > 0 {
			if int64(len(out))+int64(n) > expectedLen {
				return nil, dlErr(incompleteReason, "download_body", "transfer_error")
			}
			out = append(out, buf[:n]...)
			if onDelta != nil {
				onDelta(int64(n))
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return nil, err
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if int64(len(out)) != expectedLen {
		return nil, io.ErrUnexpectedEOF
	}
	return out, nil
}

func (j *downloadJob) doRetryGet(ctx context.Context, extra map[string]string, stage string, attempt *int) (*http.Response, error) {
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, j.opts.URL, nil)
		if err != nil {
			return nil, classifyTransferErr(ctx, err, j.incReason, stage)
		}
		req.Header = cloneHeaderWith(j.headers, extra)
		resp, err := j.client.DoWithAuthOrigin(req, j.authOrigin)
		if err == nil && !(isRetryableHTTPStatus(resp.StatusCode) && *attempt < j.maxRetries) {
			return resp, nil
		}
		if err == nil {
			_ = resp.Body.Close()
		} else if isContextCanceled(ctx, err) || (ctx.Err() != nil && !errors.Is(err, context.DeadlineExceeded)) || *attempt >= j.maxRetries {
			return nil, classifyTransferErr(ctx, err, j.incReason, stage)
		}
		*attempt++
		if !retryBackoff(ctx, *attempt) {
			return nil, classifyTransferErr(ctx, ctx.Err(), j.incReason, stage)
		}
	}
}

func (j *downloadJob) runParallel(ctx context.Context, openedFirst *http.Response, firstEnd, totalBytes int64) (transferOutcome, error) {
	prog := j.progress(&totalBytes)
	f, err := j.openPart(j.opts.Resume && j.offset > 0)
	if err != nil {
		return transferOutcome{}, err
	}
	chunkBytes := j.chunkBytes
	if j.adaptiveChunk && totalBytes >= largeChunkThreshold {
		chunkBytes = largeChunkBytes
	}
	var ranges [][2]int64
	for cur := firstEnd + 1; cur < totalBytes; cur += chunkBytes {
		ranges = append(ranges, [2]int64{cur, min(cur+chunkBytes-1, totalBytes-1)})
	}
	firstETag := strings.TrimSpace(openedFirst.Header.Get("ETag"))
	ifRange := firstETag
	if ifRange == "" || strings.HasPrefix(ifRange, "W/") {
		ifRange = strings.TrimSpace(openedFirst.Header.Get("Last-Modified"))
	}
	var inFlight atomic.Int64
	inFlight.Store(j.offset)
	prog.emit(j.offset, false)
	addProg := func(d int64) {
		raw := inFlight.Add(d)
		if prog.reportedTotal != nil {
			raw = min(raw, *prog.reportedTotal)
		}
		prog.emit(raw, false)
	}
	fetchChunk := func(cCtx context.Context, start, end int64, attempt int) ([]byte, error) {
		for cCtx.Err() == nil {
			extra := map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", start, end)}
			if ifRange != "" {
				extra["If-Range"] = ifRange
			}
			resp, err := j.doRetryGet(cCtx, extra, "download_body", &attempt)
			if err != nil {
				return nil, err
			}
			data, rErr := func() ([]byte, error) {
				defer resp.Body.Close()
				if resp.StatusCode == http.StatusOK && ifRange != "" {
					return nil, errETagChanged
				}
				if resp.StatusCode != http.StatusPartialContent {
					cause := "transfer_error"
					if resp.StatusCode >= 400 {
						cause = classifyHTTPStatus(resp.StatusCode)
					}
					return nil, dlErr(j.incReason, "download_body", cause)
				}
				if err := ensureAllowedContentEncoding(resp.Header, j.opts.AllowedContentEncodings, j.incReason); err != nil {
					return nil, err
				}
				if etag := strings.TrimSpace(resp.Header.Get("ETag")); firstETag != "" && etag != "" && etag != firstETag {
					return nil, errETagChanged
				}
				if ok, respEnd, respTotal := parseBoundedContentRange(resp.Header, start, &end); !ok || respEnd != end || (respTotal != nil && *respTotal != totalBytes) {
					return nil, dlErr(j.incReason, "download_body", "transfer_error")
				}
				var chunkRead int64
				p, err := readExactChunk(cCtx, resp.Body, end-start+1, j.incReason, func(n int64) { chunkRead += n; addProg(n) })
				if err != nil {
					inFlight.Add(-chunkRead)
				}
				return p, err
			}()
			if rErr == nil || errors.Is(rErr, errETagChanged) {
				return data, rErr
			}
			if _, isPrep := errors.AsType[*PreparationError](rErr); !isPrep && !isContextCanceled(cCtx, rErr) && attempt < j.maxRetries {
				attempt++
				if retryBackoff(cCtx, attempt) {
					continue
				}
			}
			return nil, classifyTransferErr(cCtx, rErr, j.incReason, "download_body")
		}
		return nil, classifyTransferErr(cCtx, cCtx.Err(), j.incReason, "download_body")
	}

	var firstRead int64
	firstPayload, fErr := readExactChunk(ctx, openedFirst.Body, firstEnd-j.offset+1, j.incReason, func(n int64) { firstRead += n; addProg(n) })
	if fErr != nil {
		inFlight.Add(-firstRead)
		if _, isPrep := errors.AsType[*PreparationError](fErr); !isPrep && !isContextCanceled(ctx, fErr) && j.maxRetries > 0 {
			firstPayload, fErr = fetchChunk(ctx, j.offset, firstEnd, 1)
		} else {
			fErr = classifyTransferErr(ctx, fErr, j.incReason, "download_body")
		}
	}
	if fErr != nil {
		_ = closeSyncedFile(f)
		return transferOutcome{}, fErr
	}
	if _, err := f.WriteAt(firstPayload, j.offset); err != nil {
		_ = closeSyncedFile(f)
		return transferOutcome{}, diskErr(err)
	}
	contiguous, nextIdx, done := firstEnd+1, 0, make([]bool, len(ranges))
	var mu sync.Mutex
	runErr := runBoundedConcurrent(ctx, max(1, j.concurrency), len(ranges), func(cCtx context.Context, i int) error {
		data, err := fetchChunk(cCtx, ranges[i][0], ranges[i][1], 0)
		if err != nil {
			return err
		}
		if _, err := f.WriteAt(data, ranges[i][0]); err != nil {
			return diskErr(err)
		}
		mu.Lock()
		for done[i] = true; nextIdx < len(ranges) && done[nextIdx]; nextIdx++ {
			contiguous = ranges[nextIdx][1] + 1
		}
		mu.Unlock()
		return nil
	})
	if runErr != nil {
		_ = f.Truncate(contiguous)
		_ = closeSyncedFile(f)
		if contiguous > j.offset {
			prog.emit(contiguous, true)
		}
		return transferOutcome{}, runErr
	}
	if err := closeSyncedFile(f); err != nil {
		return transferOutcome{}, diskErr(err)
	}
	prog.emit(totalBytes, true)
	shaHex := ""
	if len(ranges) == 0 && j.offset == 0 {
		sum := sha256.Sum256(firstPayload)
		shaHex = hex.EncodeToString(sum[:])
	}
	return transferOutcome{totalBytes, ptr(totalBytes), shaHex, openedFirst.Request.URL.String(), firstETag}, nil
}

func (j *downloadJob) streamSingle(ctx context.Context, resp *http.Response, appendMode bool, initOff int64, fileTotal, expBodyLen *int64) (transferOutcome, error) {
	bp := ioSliceBufPool.Get().(*[]byte)
	defer ioSliceBufPool.Put(bp)
	buf, delayOpen := *bp, !appendMode && j.opts.Resume && j.offset > 0
	var f *os.File
	var hasher hash.Hash
	var prog progressContext
	committed, written, bodyErr := initOff, int64(0), error(nil)
	ensureOpen := func() error {
		if f != nil {
			return nil
		}
		if !appendMode && initOff == 0 {
			hasher = sha256.New()
		}
		prog = j.progress(fileTotal)
		var err error
		if f, err = j.openPart(appendMode); err != nil {
			return err
		}
		prog.emit(committed, false)
		return nil
	}
	if !delayOpen {
		if err := ensureOpen(); err != nil {
			return transferOutcome{}, err
		}
	}
	for bodyErr == nil {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			if err := ensureOpen(); err != nil {
				return transferOutcome{}, err
			}
			if written += int64(n); expBodyLen != nil && written > *expBodyLen {
				bodyErr = dlErr(j.incReason, "download_body", "transfer_error")
			} else if _, err := f.Write(buf[:n]); err != nil {
				bodyErr = diskErr(err)
			} else {
				if hasher != nil {
					_, _ = hasher.Write(buf[:n])
				}
				committed += int64(n)
				prog.emit(committed, false)
			}
		}
		if rErr != nil {
			if !errors.Is(rErr, io.EOF) {
				bodyErr = classifyTransferErr(ctx, rErr, j.incReason, "download_body")
			}
			break
		}
	}
	if f == nil {
		return transferOutcome{}, firstNonNilErr(bodyErr, dlErr(j.incReason, "download_body", "transfer_error"))
	}
	if bodyErr == nil && expBodyLen != nil && written != *expBodyLen {
		bodyErr = dlErr(j.incReason, "download_body", "transfer_error")
	}
	if cErr := closeSyncedFile(f); bodyErr != nil {
		if committed > initOff {
			prog.emit(committed, true)
		}
		return transferOutcome{}, bodyErr
	} else if cErr != nil {
		return transferOutcome{}, diskErr(cErr)
	}
	prog.emit(committed, true)
	if delayOpen && committed < j.offset {
		return transferOutcome{}, dlErr(j.incReason, "download_body", "transfer_error")
	}
	shaHex := ""
	if hasher != nil {
		shaHex = hex.EncodeToString(hasher.Sum(nil))
	}
	return transferOutcome{committed, fileTotal, shaHex, resp.Request.URL.String(), strings.TrimSpace(resp.Header.Get("ETag"))}, nil
}

func (j *downloadJob) execute(ctx context.Context) (transferOutcome, error) {
	disableRange := false
	for probe := j.chunkBytes > 0 && j.concurrency > 1; ; probe = false {
		extra, probeEnd, attempt := map[string]string(nil), j.offset+j.chunkBytes-1, 0
		if probe {
			extra = map[string]string{"Range": fmt.Sprintf("bytes=%d-%d", j.offset, probeEnd)}
		} else if j.opts.Resume && j.offset > 0 && !disableRange {
			extra = map[string]string{"Range": fmt.Sprintf("bytes=%d-", j.offset)}
		}
		resp, err := j.doRetryGet(ctx, extra, "download_open", &attempt)
		if err != nil {
			return transferOutcome{}, err
		}
		out, retry, rErr := func() (transferOutcome, bool, error) {
			defer resp.Body.Close()
			switch code := resp.StatusCode; code {
			case http.StatusOK:
				if err := ensureAllowedContentEncoding(resp.Header, j.opts.AllowedContentEncodings, j.incReason); err != nil {
					return transferOutcome{}, false, err
				}
				var exactPtr *int64
				if exact, ok := parseExactContentLength(resp.Header); ok {
					if j.opts.Resume && j.offset > 0 && exact < j.offset {
						return transferOutcome{}, false, dlErr(j.incReason, "download_open", "transfer_error")
					}
					exactPtr = &exact
				}
				o, e := j.streamSingle(ctx, resp, false, 0, parseContentLength(resp.Header), exactPtr)
				return o, false, e
			case http.StatusRequestedRangeNotSatisfiable:
				if j.opts.Resume && j.offset > 0 {
					if total := parseUnsatisfiedRangeTotal(resp.Header); total != nil && *total == j.offset {
						return transferOutcome{j.offset, ptr(j.offset), "", resp.Request.URL.String(), strings.TrimSpace(resp.Header.Get("ETag"))}, false, nil
					}
					_ = os.Remove(j.opts.DestPath)
					return transferOutcome{}, false, dlErr(j.incReason, "download_open", "transfer_error")
				}
				if probe && j.offset == 0 {
					disableRange = true
					return transferOutcome{}, true, nil
				}
				return transferOutcome{}, false, dlErr(j.incReason, "download_open", classifyHTTPStatus(code))
			case http.StatusPartialContent:
				if !probe && !(j.opts.Resume && j.offset > 0) {
					return transferOutcome{}, false, dlErr(j.incReason, "download_open", classifyHTTPStatus(code))
				}
				if err := ensureAllowedContentEncoding(resp.Header, j.opts.AllowedContentEncodings, j.incReason); err != nil {
					return transferOutcome{}, false, err
				}
				var endPtr *int64
				if probe {
					endPtr = &probeEnd
				}
				ok, respEnd, rangeTotal := parseBoundedContentRange(resp.Header, j.offset, endPtr)
				if !ok {
					if j.opts.Resume && j.offset > 0 {
						_ = os.Remove(j.opts.DestPath)
					}
					return transferOutcome{}, false, dlErr(j.incReason, "download_open", "transfer_error")
				}
				if probe {
					if rangeTotal == nil {
						return transferOutcome{}, true, nil
					}
					o, pErr := j.runParallel(ctx, resp, respEnd, *rangeTotal)
					if errors.Is(pErr, errETagChanged) {
						j.offset, disableRange = 0, true
						return transferOutcome{}, true, nil
					}
					return o, false, pErr
				}
				fileTotal, expLen := rangeTotal, (*int64)(nil)
				if rangeTotal != nil {
					expLen = ptr(*rangeTotal - j.offset)
				} else {
					if pl := parseContentLength(resp.Header); pl != nil {
						fileTotal = ptr(j.offset + *pl)
					}
					if exact, ok := parseExactContentLength(resp.Header); ok {
						expLen = &exact
					}
				}
				o, e := j.streamSingle(ctx, resp, true, j.offset, fileTotal, expLen)
				return o, false, e
			case http.StatusBadRequest, http.StatusNotImplemented:
				if probe {
					disableRange = true
					return transferOutcome{}, true, nil
				}
				return transferOutcome{}, false, dlErr(j.incReason, "download_open", classifyHTTPStatus(code))
			default:
				return transferOutcome{}, false, dlErr(j.incReason, "download_open", classifyHTTPStatus(code))
			}
		}()
		if !retry {
			return out, rErr
		}
	}
}

func downloadFile(ctx context.Context, opts downloadFileOpts) (downloadFileResult, error) {
	if opts.URL == "" || opts.DestPath == "" || opts.Timeout < 0 {
		return downloadFileResult{}, NewPrepError("invalid_input", 2, nil)
	}
	if opts.ExpectedSHA256 != "" {
		if mirrorURL, ok := resolveEngineMirrorURL(opts.URL, opts.ExpectedSHA256); ok && mirrorURL != opts.URL {
			mOpts := opts
			mOpts.URL, mOpts.Token, mOpts.AuthOrigin = mirrorURL, "", nil
			if res, err := downloadFileOnce(ctx, mOpts); err == nil {
				return res, nil
			} else if !shouldFallbackFromEngineMirror(ctx, err) {
				return downloadFileResult{}, err
			}
			_ = os.Remove(opts.DestPath)
		}
	}
	return downloadFileOnce(ctx, opts)
}

func downloadFileOnce(ctx context.Context, opts downloadFileOpts) (downloadFileResult, error) {
	incReason, shaReason := firstNonEmpty(opts.IncompleteReason, "download_incomplete"), firstNonEmpty(opts.ChecksumMismatchReason, "checksum_mismatch")
	stage, verifyStage := firstNonEmpty(opts.Stage, "downloading"), firstNonEmpty(opts.VerifyStage, "verifying")
	timeout, useTotal := opts.Timeout, opts.UseFileTotal == nil || *opts.UseFileTotal
	if timeout == 0 {
		timeout = defaultTransferTimeout
	}
	adaptiveChunk, chunkBytes, concurrency, maxRetries := opts.ChunkBytes <= 0, opts.ChunkBytes, opts.Concurrency, defaultMaxChunkRetries
	if chunkBytes <= 0 {
		chunkBytes = defaultChunkBytes
		if opts.ExpectedSize != nil && *opts.ExpectedSize >= largeChunkThreshold {
			chunkBytes = largeChunkBytes
		}
	}
	if concurrency <= 0 {
		concurrency = defaultConcurrency
	}
	if opts.MaxChunkRetries != nil {
		maxRetries = *opts.MaxChunkRetries
	}
	expectedSHA := strings.ToLower(strings.TrimSpace(opts.ExpectedSHA256))
	emitVerify := func(finalBytes int64, fallbackTotal *int64) {
		if opts.Emitter != nil {
			total := opts.CombinedTotal
			if total == nil && useTotal {
				total = fallbackTotal
			}
			opts.Emitter.Emit(verifyStage, finalBytes, total, opts.Step, opts.StepTotal, nil, opts.Detail, false)
		}
	}
	var offset int64
	if info, err := os.Lstat(opts.DestPath); err == nil {
		if isSymlinkOrNonRegular(info) {
			return downloadFileResult{}, NewPrepError("output_exists", 2, nil)
		}
		if opts.Resume {
			offset = info.Size()
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return downloadFileResult{}, diskErr(err)
	}
	if opts.Resume && offset > 0 && opts.ExpectedSize != nil {
		if offset == *opts.ExpectedSize {
			sz, sha, err := hashRegularFile(opts.DestPath)
			if err != nil {
				return downloadFileResult{}, diskErr(err)
			}
			if expectedSHA == "" || sha == expectedSHA {
				emitVerify(opts.BaseOffset+sz, &sz)
				return downloadFileResult{sz, sha, opts.URL, ""}, nil
			}
		}
		if offset >= *opts.ExpectedSize {
			_ = os.Remove(opts.DestPath)
			offset = 0
		}
	}
	client := opts.Client
	if client == nil {
		var err error
		if client, err = newHTTPClient(opts.ProxyOrigin, timeout); err != nil {
			return downloadFileResult{}, err
		}
		defer client.CloseIdleConnections()
	}
	headers, authOrigin := http.Header{"Accept-Encoding": []string{"identity"}}, opts.AuthOrigin
	if opts.Token != "" {
		headers.Set("Authorization", "Bearer "+opts.Token)
		if authOrigin == nil {
			authOrigin = ptr(OriginOf(opts.URL))
		}
	}
	outcome, err := (&downloadJob{opts, client, headers, authOrigin, offset, chunkBytes, adaptiveChunk, useTotal, concurrency, maxRetries, incReason, stage}).execute(ctx)
	if err != nil {
		if !opts.Resume {
			_ = os.Remove(opts.DestPath)
		}
		return downloadFileResult{}, err
	}
	finalBytes, fallbackTotal := opts.BaseOffset+outcome.downloaded, outcome.fileTotal
	if fallbackTotal == nil || *fallbackTotal <= 0 {
		fallbackTotal = &finalBytes
	}
	emitVerify(finalBytes, fallbackTotal)
	size, actualSHA, hErr := int64(0), "", error(nil)
	if info, lErr := os.Lstat(opts.DestPath); outcome.sha256 != "" && lErr == nil && !isSymlinkOrNonRegular(info) && info.Size() == outcome.downloaded {
		size, actualSHA = info.Size(), outcome.sha256
	} else {
		size, actualSHA, hErr = hashRegularFile(opts.DestPath)
	}
	if hErr != nil {
		if !opts.Resume {
			_ = os.Remove(opts.DestPath)
		}
		return downloadFileResult{}, diskErr(hErr)
	}
	if (opts.ExpectedSize != nil && size != *opts.ExpectedSize) || (opts.RequireNonEmpty && size == 0) {
		_ = os.Remove(opts.DestPath)
		return downloadFileResult{}, dlErr(incReason, "download_body", "transfer_error")
	}
	if expectedSHA != "" && actualSHA != expectedSHA {
		_ = os.Remove(opts.DestPath)
		return downloadFileResult{}, dlErr(shaReason, "verify", shaReason)
	}
	return downloadFileResult{size, actualSHA, outcome.finalURL, outcome.etag}, nil
}

type multiFileProgressAggregator struct {
	mu                 sync.Mutex
	emitter            *ProgressEmitter
	combinedTotal      *int64
	completed, maxEmit int64
	inFlight           map[int]int64
}

func (a *multiFileProgressAggregator) workerEmitter(slot int) *ProgressEmitter {
	if a == nil || a.emitter == nil {
		return nil
	}
	return NewProgressEmitter(nil, func(ev TransferProgress) {
		a.mu.Lock()
		a.inFlight[slot] = max(int64(0), ev.DownloadedBytes)
		raw := a.completed
		for _, n := range a.inFlight {
			raw += n
		}
		if a.combinedTotal != nil && *a.combinedTotal > 0 {
			raw = min(raw, *a.combinedTotal)
		}
		a.maxEmit = max(a.maxEmit, raw)
		emitted := a.maxEmit
		a.mu.Unlock()
		a.emitter.Emit(ev.Stage, emitted, a.combinedTotal, nil, nil, nil, "", false)
	})
}

func (a *multiFileProgressAggregator) finish(slot int, n int64) {
	a.mu.Lock()
	delete(a.inFlight, slot)
	a.completed += max(int64(0), n)
	a.maxEmit = max(a.maxEmit, a.completed)
	a.mu.Unlock()
}

func runBoundedConcurrent(ctx context.Context, limit, count int, fn func(context.Context, int) error) error {
	if count <= 0 {
		return nil
	}
	if limit <= 1 || count == 1 {
		for i := range count {
			if err := fn(ctx, i); err != nil {
				return err
			}
		}
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan int, count)
	for i := range count {
		jobs <- i
	}
	close(jobs)
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	for range min(limit, count) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if runCtx.Err() != nil {
					return
				}
				if err := fn(runCtx, idx); err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
					cancel()
					return
				}
			}
		}()
	}
	wg.Wait()
	if isContextCanceled(ctx, ctx.Err()) {
		return context.Canceled
	}
	return firstErr
}

type downloadedBundleItem struct {
	relPath, partName, sha256 string
	size                      int64
}

func downloadBundleItems(ctx context.Context, client *HTTPClient, outPath string, items []stagedBundleItem, opts ModelAcquireOptions, token string, authOrigin *URLOrigin, emitter *ProgressEmitter, combinedTotal *int64, isDirModel bool) ([]downloadedBundleItem, int64, error) {
	useFileTotal, downloaded := len(items) == 1, make([]downloadedBundleItem, len(items))
	var offset int64
	downloadOne := func(dlCtx context.Context, idx int, baseOffset int64, em *ProgressEmitter) (downloadFileResult, error) {
		it := items[idx]
		tok, auth := itemTokenAndAuth(it, token, authOrigin)
		return downloadFile(dlCtx, downloadFileOpts{
			URL: it.url, DestPath: filepath.Join(outPath, it.partName), ExpectedSize: it.expectedSize, ExpectedSHA256: it.expectedSHA256,
			Token: tok, ProxyOrigin: opts.ProxyOrigin, Resume: opts.Resume, Timeout: opts.Timeout,
			Emitter: em, Client: itemHTTPClient(it, client), AuthOrigin: auth,
			IncompleteReason: modelAcquireIncomplete, ChecksumMismatchReason: "checksum_mismatch",
			RequireNonEmpty: true, BaseOffset: baseOffset, CombinedTotal: combinedTotal, UseFileTotal: &useFileTotal,
		})
	}
	var smallIdx, seqIdx []int
	for idx, it := range items {
		if isDirModel && it.expectedSize != nil && *it.expectedSize > 0 && *it.expectedSize < directorySmallFileThreshold {
			smallIdx = append(smallIdx, idx)
		} else {
			seqIdx = append(seqIdx, idx)
		}
	}
	if len(smallIdx) > 1 {
		agg := &multiFileProgressAggregator{emitter: emitter, combinedTotal: combinedTotal, inFlight: map[int]int64{}}
		if err := runBoundedConcurrent(ctx, directorySmallFileConcurrency, len(smallIdx), func(dlCtx context.Context, pos int) error {
			idx := smallIdx[pos]
			dlRes, err := downloadOne(dlCtx, idx, 0, agg.workerEmitter(idx))
			if err != nil {
				return wrapDownloadOriginError(items[idx].url, err)
			}
			agg.finish(idx, dlRes.Bytes)
			downloaded[idx] = downloadedBundleItem{items[idx].relPath, items[idx].partName, dlRes.SHA256, dlRes.Bytes}
			return nil
		}); err != nil {
			return nil, 0, err
		}
		offset = agg.completed
	} else {
		seqIdx = append(smallIdx, seqIdx...)
	}
	for _, idx := range seqIdx {
		dlRes, err := downloadOne(ctx, idx, offset, emitter)
		if err != nil {
			return nil, 0, wrapDownloadOriginError(items[idx].url, err)
		}
		offset += dlRes.Bytes
		downloaded[idx] = downloadedBundleItem{items[idx].relPath, items[idx].partName, dlRes.SHA256, dlRes.Bytes}
	}
	return downloaded, offset, nil
}

const (
	defaultProgressMinInterval = 250 * time.Millisecond
	rateWindowDuration         = 5 * time.Second
	maxRateWindowSamples       = 16
	defaultDetailMaxChars      = 200
	maxPendingLineBytes        = 64 * 1024
)

type TransferProgress struct {
	Event           string   `json:"event"`
	Stage           string   `json:"stage"`
	DownloadedBytes int64    `json:"downloaded_bytes"`
	TotalBytes      *int64   `json:"total_bytes"`
	BytesPerSecond  *float64 `json:"bytes_per_second"`
	Step            *int     `json:"step,omitempty"`
	StepTotal       *int     `json:"step_total,omitempty"`
	Percent         *float64 `json:"percent,omitempty"`
	Detail          string   `json:"detail,omitempty"`
}

type ProgressCallback func(TransferProgress)
type rateSample struct {
	at    time.Time
	bytes int64
}

type ProgressEmitter struct {
	mu                                     sync.Mutex
	stream                                 io.Writer
	cb                                     ProgressCallback
	minInterval                            time.Duration
	nowFunc                                func() time.Time
	hasLastStage, hasLastStep, hasLastEmit bool
	lastStage                              string
	lastStep                               int
	lastEmitAt                             time.Time
	window                                 []rateSample
	installer                              InstallerProgress
}

func NewProgressEmitter(stream io.Writer, cb ProgressCallback) *ProgressEmitter {
	return &ProgressEmitter{stream: stream, cb: cb, minInterval: defaultProgressMinInterval, nowFunc: time.Now}
}

func (e *ProgressEmitter) SetMinInterval(d time.Duration) {
	if e != nil {
		e.mu.Lock()
		e.minInterval = max(time.Duration(0), d)
		e.mu.Unlock()
	}
}

func sanitizeDetail(raw string, maxChars int) string {
	if raw == "" {
		return ""
	}
	clean := strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, raw)), " ")
	if maxChars <= 0 {
		maxChars = defaultDetailMaxChars
	}
	if runes := []rune(clean); len(runes) > maxChars {
		return string(runes[:maxChars])
	}
	return clean
}

func (e *ProgressEmitter) computeRateLocked(stage string, downloaded int64, now time.Time, transition bool) *float64 {
	if stage != "downloading" && !strings.HasPrefix(stage, "downloading_") {
		e.window = e.window[:0]
		return nil
	}
	if transition || len(e.window) == 0 || downloaded < e.window[len(e.window)-1].bytes {
		e.window = append(e.window[:0], rateSample{now, downloaded})
		return nil
	}
	e.window = append(e.window, rateSample{now, downloaded})
	for cutoff := now.Add(-rateWindowDuration); len(e.window) > 2 && !e.window[1].at.After(cutoff); {
		e.window = e.window[1:]
	}
	if len(e.window) > maxRateWindowSamples {
		e.window = append([]rateSample{e.window[0]}, e.window[len(e.window)-(maxRateWindowSamples-1):]...)
	}
	dt := now.Sub(e.window[0].at).Seconds()
	if dt <= 0 || downloaded <= e.window[0].bytes {
		return nil
	}
	if rate := float64(downloaded-e.window[0].bytes) / dt; !math.IsNaN(rate) && !math.IsInf(rate, 0) && rate >= 0 {
		return ptr(math.Round(rate*100) / 100)
	}
	return nil
}

func (e *ProgressEmitter) Emit(stage string, downloaded int64, total *int64, step, stepTotal *int, percent *float64, detail string, force bool) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.stream == nil && e.cb == nil {
		return
	}
	now, stageChanged, stepChanged := e.nowFunc(), !e.hasLastStage || stage != e.lastStage, false
	var clampedStep, stepTotalOut *int
	if step != nil {
		v := max(0, *step)
		clampedStep, stepChanged = &v, !e.hasLastStep || v != e.lastStep
	}
	if !force && !stageChanged && !stepChanged && e.hasLastEmit && now.Sub(e.lastEmitAt) < e.minInterval {
		return
	}
	dl := max(int64(0), downloaded)
	var totalOut *int64
	if total != nil && *total > 0 {
		totalOut = ptr(*total)
	}
	if stepTotal != nil && *stepTotal > 0 {
		stepTotalOut = ptr(*stepTotal)
	}
	var pctOut *float64
	if percent != nil && !math.IsNaN(*percent) && !math.IsInf(*percent, 0) {
		pctOut = ptr(math.Round(math.Max(0, math.Min(100, *percent))*100) / 100)
	}
	ev := TransferProgress{"transfer.progress", stage, dl, totalOut, e.computeRateLocked(stage, dl, now, stageChanged), clampedStep, stepTotalOut, pctOut, sanitizeDetail(detail, defaultDetailMaxChars)}
	if e.stream != nil {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if enc.Encode(ev) == nil {
			_, _ = e.stream.Write(buf.Bytes())
		}
	}
	e.hasLastStage, e.lastStage, e.hasLastEmit, e.lastEmitAt = true, stage, true, now
	if clampedStep != nil {
		e.hasLastStep, e.lastStep = true, *clampedStep
	}
	if e.cb != nil {
		e.cb(ev)
	}
}

type progressContext struct {
	emitter       *ProgressEmitter
	baseOffset    int64
	reportedTotal *int64
	stage, detail string
	step, stepTot *int
}

func (p progressContext) emit(downloaded int64, force bool) {
	if p.emitter != nil {
		p.emitter.Emit(p.stage, p.baseOffset+downloaded, p.reportedTotal, p.step, p.stepTot, nil, p.detail, force)
	}
}

type InstallerLineKind int

const (
	InstallerLineIgnored InstallerLineKind = iota
	InstallerLineGeneric
	InstallerLineProgress
)

type InstallerUpdate struct {
	Kind    InstallerLineKind
	Percent *float64
	Detail  string
}

type InstallerProgress struct {
	total, downloaded, installed, collected int
	fraction                                float64
	known, finished                         bool
}

var (
	instResolvedRE    = regexp.MustCompile(`^Resolved (\d+) packages?\b`)
	instPreparedRE    = regexp.MustCompile(`^Prepared (\d+) packages?\b`)
	instInstalledRE   = regexp.MustCompile(`^(?:Installed|Audited) (\d+) packages?\b`)
	instDownloadedRE  = regexp.MustCompile(`^Downloaded (\S+)`)
	instPlusRE        = regexp.MustCompile(`^\+ (\S+)`)
	instCollectRE     = regexp.MustCompile(`^(?:Collecting|Requirement already satisfied:) (\S+)`)
	instPipInstallRE  = regexp.MustCompile(`^Installing collected packages: (.+)$`)
	instPipDoneRE     = regexp.MustCompile(`^Successfully installed\b`)
	instDownloadRE    = regexp.MustCompile(`^(?:Downloading|Building wheel for|Using cached) \S+`)
	psAnsiRE          = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`)
	psStepRE          = regexp.MustCompile(`(?i)^===\s*Step\s+(\d+)\s*:\s*(.+?)\s*===$`)
	psDownloadLineRE  = regexp.MustCompile(`(?i)^\s*(.+?):\s*([0-9]+(?:\.[0-9]+)?)\s*/\s*([0-9]+(?:\.[0-9]+)?)\s*(GB|GiB|MB|MiB|KB|KiB)\s*\(([0-9]+(?:\.[0-9]+)?)%\)`)
	psDownloadUnkRE   = regexp.MustCompile(`(?i)^\s*(.+?):\s*([0-9]+(?:\.[0-9]+)?)\s*(GB|GiB|MB|MiB|KB|KiB)\s*$`)
	psCMakePctRE      = regexp.MustCompile(`^\[\s*(\d{1,3})%\]\s*(.*)$`)
	psNinjaStepRE     = regexp.MustCompile(`^\[(\d+)/(\d+)\]\s*(.*)$`)
	psNonDownloadLbls = map[string]bool{"memory": true, "ram": true, "vram": true, "disk": true, "free": true, "available": true, "total": true, "size": true}
	psUnitMultipliers = map[string]float64{"kb": 1e3, "kib": 1024, "mb": 1e6, "mib": 1024 * 1024, "gb": 1e9, "gib": 1024 * 1024 * 1024}
)

func hasAlphaNum(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}

func sanitizePolystrataLogLine(line string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' || (r >= 32 && r != 127) {
			return r
		}
		return -1
	}, redaction.RedactSensitiveText(psAnsiRE.ReplaceAllString(line, "")))
}

func (p *InstallerProgress) raise(f float64) { p.known, p.fraction = true, max(p.fraction, min(1, f)) }
func (p *InstallerProgress) step(from, to float64, n int) string {
	if p.total <= 0 {
		return ""
	}
	p.raise(from + (to-from)*float64(n)/float64(p.total))
	return fmt.Sprintf(" (%d/%d)", min(n, p.total), p.total)
}

func (p *InstallerProgress) Feed(raw string) InstallerUpdate {
	line := strings.TrimSpace(sanitizePolystrataLogLine(raw))
	if !hasAlphaNum(line) {
		return InstallerUpdate{Kind: InstallerLineIgnored}
	}
	detail, kind := line, InstallerLineProgress
	switch {
	case instResolvedRE.MatchString(line):
		if p.finished {
			*p = InstallerProgress{}
		}
		p.total, _ = strconv.Atoi(instResolvedRE.FindStringSubmatch(line)[1])
		p.raise(0.05)
	case instPreparedRE.MatchString(line):
		p.raise(0.70)
	case instInstalledRE.MatchString(line), instPipDoneRE.MatchString(line):
		p.raise(1)
		p.finished = true
	case instDownloadedRE.MatchString(line):
		p.downloaded++
		detail = line + p.step(0.05, 0.70, p.downloaded)
	case instPlusRE.MatchString(line):
		p.installed++
		detail = line + p.step(0.70, 1, p.installed)
	case instPipInstallRE.MatchString(line):
		p.total = len(strings.Split(instPipInstallRE.FindStringSubmatch(line)[1], ","))
		p.raise(0.80)
		detail = fmt.Sprintf("Installing %d packages", p.total)
	case instCollectRE.MatchString(line):
		if p.finished {
			*p = InstallerProgress{}
		}
		p.collected++
		detail = fmt.Sprintf("%s (%d)", line, p.collected)
	case instDownloadRE.MatchString(line):
	default:
		kind = InstallerLineGeneric
	}
	upd := InstallerUpdate{Kind: kind, Detail: sanitizeDetail(detail, defaultDetailMaxChars)}
	if p.known {
		upd.Percent = ptr(p.fraction * 100)
	}
	return upd
}

type LineSplitWriter struct {
	mu  *sync.Mutex
	buf []byte
	fn  func(string)
}

func NewLineSplitWriters(n int, fn func(string)) []*LineSplitWriter {
	mu, out := &sync.Mutex{}, make([]*LineSplitWriter, n)
	for i := range out {
		out[i] = &LineSplitWriter{mu: mu, fn: fn}
	}
	return out
}

func (w *LineSplitWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	for i := bytes.IndexAny(w.buf, "\r\n"); i >= 0; i = bytes.IndexAny(w.buf, "\r\n") {
		if i > 0 {
			w.fn(string(w.buf[:i]))
		}
		w.buf = w.buf[i+1:]
	}
	if len(w.buf) > maxPendingLineBytes {
		w.fn(string(w.buf))
		w.buf = w.buf[:0]
	}
	return len(p), nil
}

func (w *LineSplitWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.buf) > 0 {
		w.fn(string(w.buf))
		w.buf = w.buf[:0]
	}
}

type installerEmitterCtxKey struct{}

func WithInstallerEmitter(ctx context.Context, emitter *ProgressEmitter) context.Context {
	if emitter == nil {
		return ctx
	}
	return context.WithValue(ctx, installerEmitterCtxKey{}, emitter)
}

func (e *ProgressEmitter) feedInstaller(line string) InstallerUpdate {
	if e == nil {
		return InstallerUpdate{Kind: InstallerLineIgnored}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.installer.Feed(line)
}

func attachInstallerOutput(ctx context.Context, cmd *exec.Cmd, stdout, stderr io.Writer) func() {
	cmd.Stdout, cmd.Stderr = stdout, stderr
	emitter, _ := ctx.Value(installerEmitterCtxKey{}).(*ProgressEmitter)
	if emitter == nil {
		return func() {}
	}
	step, stepTotal := 3, 4
	split := NewLineSplitWriters(2, func(line string) {
		if u := emitter.feedInstaller(line); u.Kind != InstallerLineIgnored {
			emitter.Emit("setup_engine", 0, nil, &step, &stepTotal, u.Percent, u.Detail, u.Percent != nil && *u.Percent >= 100)
		}
	})
	cmd.Stdout, cmd.Stderr = io.MultiWriter(stdout, split[0]), io.MultiWriter(stderr, split[1])
	return func() { split[0].Flush(); split[1].Flush() }
}

type psJSONLParseResult struct {
	Stage, ErrorDetail, RunConfig string
	Step                          *int
	Matched                       bool
	ErrorMeta                     map[string]any
}

func psAsNonNegInt(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		return int64(x), !math.IsNaN(x) && !math.IsInf(x, 0) && x >= 0
	case int64:
		return x, x >= 0
	case int:
		return int64(x), x >= 0
	}
	return 0, false
}

func psFirstJSONInt(m map[string]any, keys ...string) (int64, bool) {
	for _, k := range keys {
		if n, ok := psAsNonNegInt(m[k]); ok {
			return n, true
		}
	}
	return 0, false
}

func psFirstJSONText(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func parsePolystrataSetupJSONLLine(line, currentStage string, currentStep *int, emitter *ProgressEmitter, stepTotal int) psJSONLParseResult {
	if stepTotal <= 0 {
		stepTotal = 3
	}
	var p map[string]any
	if s := strings.TrimSpace(line); !strings.HasPrefix(s, "{") || json.Unmarshal([]byte(s), &p) != nil || p == nil {
		return psJSONLParseResult{Stage: currentStage, Step: currentStep}
	}
	evRaw, ok := p["event"].(string)
	if !ok {
		return psJSONLParseResult{Stage: currentStage, Step: currentStep}
	}
	switch strings.ToLower(strings.TrimSpace(evRaw)) {
	case "progress":
		done, _ := psFirstJSONInt(p, "done_bytes", "done")
		var totPtr *int64
		var pctPtr *float64
		if rawTot, ok := psFirstJSONInt(p, "total_bytes", "total"); ok && rawTot > 0 {
			totPtr, pctPtr = &rawTot, ptr(math.Min(100.0, (100.0*float64(done))/float64(rawTot)))
		}
		dlStep := min(stepTotal, 2)
		if currentStep != nil && *currentStep > 2 {
			dlStep = min(stepTotal, *currentStep)
		}
		emitter.Emit("downloading_model", done, totPtr, &dlStep, &stepTotal, pctPtr, psFirstJSONText(p, "label", "detail", "file"), false)
		return psJSONLParseResult{Stage: "downloading_model", Step: &dlStep, Matched: true}
	case "step":
		title := psFirstJSONText(p, "title", "detail", "message", "name")
		low, nextStage, nextStep := strings.ToLower(title), "setup_engine", min(stepTotal, 2)
		if strings.Contains(low, "download") || strings.Contains(low, "model") || strings.Contains(low, "pack") {
			nextStage = "downloading_model"
		} else if strings.Contains(low, "verify") || strings.Contains(low, "config") || strings.Contains(low, "ready") {
			nextStage, nextStep = "verifying", stepTotal
		}
		emitter.Emit(nextStage, 0, nil, &nextStep, &stepTotal, nil, title, true)
		return psJSONLParseResult{Stage: nextStage, Step: &nextStep, Matched: true}
	case "error":
		msg, hint := psFirstJSONText(p, "message", "detail", "error", "reason"), psFirstJSONText(p, "hint", "next")
		combined := firstNonEmpty(msg, firstNonEmpty(hint, "polystrata_setup_failed"))
		if msg != "" && hint != "" {
			combined = msg + " (" + hint + ")"
		}
		meta := map[string]any{}
		if k := psFirstJSONText(p, "kind"); k != "" {
			meta["error_kind"] = k
		}
		if pv := psFirstJSONText(p, "path"); pv != "" {
			meta["path"] = pv
		}
		if fb, ok := psAsNonNegInt(p["free_bytes"]); ok {
			meta["free_bytes"] = fb
		}
		if nb, ok := psAsNonNegInt(p["needed_bytes"]); ok {
			meta["needed_bytes"], meta["required_bytes"] = nb, nb
		}
		if len(meta) == 0 {
			meta = nil
		}
		return psJSONLParseResult{Stage: currentStage, Step: currentStep, Matched: true, ErrorDetail: combined, ErrorMeta: meta}
	case "done":
		st := stepTotal
		emitter.Emit("verifying", 0, nil, &st, &stepTotal, nil, firstNonEmpty(psFirstJSONText(p, "message", "detail", "title"), "PolyStrata setup finished"), true)
		return psJSONLParseResult{Stage: "verifying", Step: &st, Matched: true, RunConfig: psFirstJSONText(p, "run_config")}
	case "ok", "warning":
		if d := psFirstJSONText(p, "message", "detail", "title"); d != "" {
			emitter.Emit(currentStage, 0, nil, currentStep, &stepTotal, nil, d, false)
		}
	}
	return psJSONLParseResult{Stage: currentStage, Step: currentStep, Matched: true}
}

func parsePolystrataSetupLine(line, currentStage string, currentStep *int, emitter *ProgressEmitter) (string, *int) {
	text := strings.TrimSpace(line)
	if text == "" {
		return currentStage, currentStep
	}
	baseStep, stepTotal, buildStage := 3, 4, "setup_engine"
	if currentStep != nil && *currentStep >= 4 {
		baseStep, buildStage = 4, currentStage
	}
	if m := psStepRE.FindStringSubmatch(text); len(m) == 3 {
		stepNum, _ := strconv.Atoi(m[1])
		title, low := strings.TrimSpace(m[2]), strings.ToLower(m[2])
		nextStage, outer := "setup_engine", 3
		if stepNum == 5 || (strings.Contains(low, "download") && (stepNum >= 5 || strings.Contains(low, "model"))) {
			nextStage, outer = "downloading_model", 4
		} else if stepNum >= 6 || currentStage == "downloading_model" || currentStage == "verifying" || baseStep >= 4 {
			nextStage, outer = "verifying", 4
		}
		emitter.Emit(nextStage, 0, nil, &outer, &stepTotal, nil, fmt.Sprintf("Step %d: %s", stepNum, title), true)
		return nextStage, &outer
	}
	if m := psDownloadLineRE.FindStringSubmatch(text); len(m) == 6 {
		mult := psUnitMultipliers[strings.ToLower(m[4])]
		haveVal, _ := strconv.ParseFloat(m[2], 64)
		totVal, _ := strconv.ParseFloat(m[3], 64)
		pctVal, _ := strconv.ParseFloat(m[5], 64)
		have, rawTot := int64(haveVal*mult), int64(totVal*mult)
		var totPtr *int64
		if rawTot > 0 {
			totPtr = &rawTot
		}
		dlStage, outer := "setup_engine", 3
		if currentStage == "downloading_model" || baseStep >= 4 {
			dlStage, outer = "downloading_model", 4
		}
		emitter.Emit(dlStage, have, totPtr, &outer, &stepTotal, &pctVal, strings.TrimSpace(m[1]), false)
		return dlStage, &outer
	}
	if baseStep >= 4 {
		if m := psDownloadUnkRE.FindStringSubmatch(text); len(m) == 4 && !psNonDownloadLbls[strings.ToLower(strings.TrimSpace(m[1]))] {
			haveVal, _ := strconv.ParseFloat(m[2], 64)
			emitter.Emit("downloading_model", int64(haveVal*psUnitMultipliers[strings.ToLower(m[3])]), nil, ptr(4), &stepTotal, nil, strings.TrimSpace(m[1]), false)
			return "downloading_model", ptr(4)
		}
	}
	if m := psCMakePctRE.FindStringSubmatch(text); len(m) == 3 {
		pct, _ := strconv.ParseFloat(m[1], 64)
		emitter.Emit(buildStage, 0, nil, &baseStep, &stepTotal, &pct, firstNonEmpty(strings.TrimSpace(m[2]), text), false)
		return buildStage, &baseStep
	}
	if m := psNinjaStepRE.FindStringSubmatch(text); len(m) == 4 {
		doneN, _ := strconv.Atoi(m[1])
		if totN, _ := strconv.Atoi(m[2]); totN > 0 {
			emitter.Emit(buildStage, 0, nil, &baseStep, &stepTotal, ptr((100.0*float64(doneN))/float64(totN)), firstNonEmpty(strings.TrimSpace(m[3]), text), false)
			return buildStage, &baseStep
		}
	}
	if currentStage == "downloading_model" {
		low := strings.ToLower(text)
		if strings.HasPrefix(low, "checking ") || strings.HasPrefix(low, "verifying ") || strings.Contains(low, "sha-256") || strings.Contains(low, "sha256") {
			emitter.Emit("verifying", 0, nil, ptr(4), &stepTotal, nil, text, true)
			return "verifying", ptr(4)
		}
	}
	if currentStage == "setup_engine" {
		if u := emitter.feedInstaller(text); u.Kind == InstallerLineProgress {
			emitter.Emit(currentStage, 0, nil, &baseStep, &stepTotal, u.Percent, u.Detail, false)
			return currentStage, &baseStep
		}
	}
	if (currentStage == "setup_engine" || currentStage == "verifying") && hasAlphaNum(text) {
		emitter.Emit(currentStage, 0, nil, &baseStep, &stepTotal, nil, text, false)
		return currentStage, &baseStep
	}
	return currentStage, currentStep
}

func mergeNoProxy(existingUpper, existingLower string, additions ...string) string {
	hasLower := existingLower != ""
	if strings.TrimSpace(firstNonEmpty(existingLower, existingUpper)) == "*" {
		return "*"
	}
	var merged []string
	seen := map[string]bool{}
	add := func(tok string) {
		if t := strings.TrimSpace(tok); t != "" {
			if k := strings.ToLower(t); !seen[k] {
				seen[k], merged = true, append(merged, t)
			}
		}
	}
	for part := range strings.SplitSeq(existingUpper, ",") {
		if !(hasLower && strings.TrimSpace(part) == "*") {
			add(part)
		}
	}
	for part := range strings.SplitSeq(existingLower, ",") {
		add(part)
	}
	for _, item := range additions {
		add(item)
	}
	return strings.Join(merged, ",")
}
