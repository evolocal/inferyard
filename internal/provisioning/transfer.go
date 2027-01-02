package provisioning

import (
	"bytes"
	"cmp"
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
	defaultTransferTimeout, defaultProgressMinInterval, rateWindowDuration       = 30 * time.Minute, 250 * time.Millisecond, 5 * time.Second
	defaultChunkBytes, largeChunkThreshold, largeChunkBytes                int64 = 4 * 1024 * 1024, 256 * 1024 * 1024, 16 * 1024 * 1024
	defaultConcurrency, defaultMaxChunkRetries, ioSliceBytes                     = 6, 2, 64 * 1024
	probeOptionalSizeConcurrency, directorySmallFileConcurrency                  = 6, 4
	directorySmallFileThreshold, engineArchiveConcurrency                        = 16 << 20, 4
	maxRenameRetries, maxRateWindowSamples, defaultDetailMaxChars                = 14, 16, 200
	maxPendingLineBytes                                                          = 64 * 1024
)

type InstallerLineKind int

const (
	InstallerLineIgnored InstallerLineKind = iota
	InstallerLineGeneric
	InstallerLineProgress
)

var (
	ioSliceBufPool                                  = sync.Pool{New: func() any { b := make([]byte, ioSliceBytes); return &b }}
	errETagChanged                                  = errors.New("etag_changed_mid_transfer")
	renamePathFn, lstatPathFn                       = os.Rename, os.Lstat
	retrySleepFn, isTransientRenameErrFn            = time.Sleep, isWindowsTransientRenameErr
	instResolvedRE, instPreparedRE, instInstalledRE = regexp.MustCompile(`^Resolved (\d+) packages?\b`), regexp.MustCompile(`^Prepared (\d+) packages?\b`), regexp.MustCompile(`^(?:Installed|Audited) (\d+) packages?\b`)
	instDownloadedRE, instPlusRE, instCollectRE     = regexp.MustCompile(`^Downloaded (\S+)`), regexp.MustCompile(`^\+ (\S+)`), regexp.MustCompile(`^(?:Collecting|Requirement already satisfied:) (\S+)`)
	instPipInstallRE, instPipDoneRE, instDownloadRE = regexp.MustCompile(`^Installing collected packages: (.+)$`), regexp.MustCompile(`^Successfully installed\b`), regexp.MustCompile(`^(?:Downloading|Building wheel for|Using cached) \S+`)
	psAnsiRE, psStepRE                              = regexp.MustCompile(`\x1b(?:\[[0-9;?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\))`), regexp.MustCompile(`(?i)^===\s*Step\s+(\d+)\s*:\s*(.+?)\s*===$`)
	psDownloadLineRE, psDownloadUnkRE               = regexp.MustCompile(`(?i)^\s*(.+?):\s*([0-9]+(?:\.[0-9]+)?)\s*/\s*([0-9]+(?:\.[0-9]+)?)\s*(GB|GiB|MB|MiB|KB|KiB)\s*\(([0-9]+(?:\.[0-9]+)?)%\)`), regexp.MustCompile(`(?i)^\s*(.+?):\s*([0-9]+(?:\.[0-9]+)?)\s*(GB|GiB|MB|MiB|KB|KiB)\s*$`)
	psCMakePctRE, psNinjaStepRE                     = regexp.MustCompile(`^\[\s*(\d{1,3})%\]\s*(.*)$`), regexp.MustCompile(`^\[(\d+)/(\d+)\]\s*(.*)$`)
	psNonDownloadLbls                               = stringSet("memory", "ram", "vram", "disk", "free", "available", "total", "size")
	psUnitMultipliers                               = map[string]float64{"kb": 1e3, "kib": 1024, "mb": 1e6, "mib": 1024 * 1024, "gb": 1e9, "gib": 1024 * 1024 * 1024}
)

type (
	downloadFileOpts struct {
		URL, DestPath, ExpectedSHA256, Token, ProxyOrigin, Stage, VerifyStage, Detail, IncompleteReason, ChecksumMismatchReason string
		ExpectedSize, CombinedTotal                                                                                             *int64
		Resume, RequireNonEmpty, EnforceMinDisk                                                                                 bool
		DiskFreeFn                                                                                                              func(string) (int64, error)
		Timeout                                                                                                                 time.Duration
		Step, StepTotal, MaxChunkRetries                                                                                        *int
		Emitter                                                                                                                 *ProgressEmitter
		AllowedContentEncodings                                                                                                 []string
		Client                                                                                                                  *HTTPClient
		AuthOrigin                                                                                                              *URLOrigin
		BaseOffset, ChunkBytes                                                                                                  int64
		UseFileTotal                                                                                                            *bool
		Concurrency                                                                                                             int
	}
	downloadFileResult struct {
		Bytes                  int64
		SHA256, FinalURL, ETag string
	}
	downloadJob struct {
		opts                    downloadFileOpts
		client                  *HTTPClient
		headers                 http.Header
		authOrigin              *URLOrigin
		offset, chunkBytes      int64
		adaptiveChunk, useTotal bool
		concurrency, maxRetries int
		incReason, stage        string
	}
	transferOutcome struct {
		downloaded             int64
		fileTotal              *int64
		sha256, finalURL, etag string
	}
	multiFileProgressAggregator struct {
		mu                 sync.Mutex
		emitter            *ProgressEmitter
		combinedTotal      *int64
		completed, maxEmit int64
		inFlight           map[int]int64
	}
	downloadedBundleItem struct {
		relPath, partName, sha256 string
		size                      int64
	}
	TransferProgress struct {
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
	ProgressCallback func(TransferProgress)
	rateSample       struct {
		at    time.Time
		bytes int64
	}
	ProgressEmitter struct {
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
	InstallerUpdate struct {
		Kind    InstallerLineKind
		Percent *float64
		Detail  string
	}
	InstallerProgress struct {
		total, downloaded, installed, collected int
		fraction                                float64
		known, finished                         bool
	}
	LineSplitWriter struct {
		mu  *sync.Mutex
		buf []byte
		fn  func(string)
	}
	installerEmitterCtxKey struct{}
	psJSONLParseResult     struct {
		Stage, ErrorDetail, RunConfig string
		Step                          *int
		Matched                       bool
		ErrorMeta                     map[string]any
	}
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
		if !isTransientRenameErrFn(err) || attempt >= maxRenameRetries {
			return err
		}
		retrySleepFn(min(50*time.Millisecond<<min(attempt, 5), time.Second))
	}
}
func classifyTransferErr(ctx context.Context, err error, incompleteReason, stage string) error {
	if isPrepErr(err) {
		return err
	}
	if isContextCanceled(ctx, err) {
		return context.Canceled
	}
	return dlErr(incompleteReason, stage, classifyNetError(err))
}
func closeSyncedFile(f *os.File) error { return cmp.Or(f.Sync(), f.Close()) }
func (j *downloadJob) reportedTotal(fileTotal *int64) *int64 {
	return pick(j.opts.CombinedTotal != nil, j.opts.CombinedTotal, pick(j.useTotal, fileTotal, nil))
}
func (j *downloadJob) emitProg(fileTotal *int64, downloaded int64, force bool) {
	j.opts.Emitter.Emit(j.stage, j.opts.BaseOffset+downloaded, j.reportedTotal(fileTotal), j.opts.Step, j.opts.StepTotal, nil, j.opts.Detail, force)
}
func (j *downloadJob) openPart(appendMode bool) (*os.File, error) {
	info, err := os.Lstat(j.opts.DestPath)
	if err != nil {
		f, oErr := os.OpenFile(j.opts.DestPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		return f, wrapDiskErr(oErr)
	}
	if isSymlinkOrNonRegular(info) {
		return nil, prepErr("output_exists")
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
	return out, pick(int64(len(out)) != expectedLen, io.ErrUnexpectedEOF, nil)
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
		if *attempt++; !retryBackoff(ctx, *attempt) {
			return nil, classifyTransferErr(ctx, ctx.Err(), j.incReason, stage)
		}
	}
}
func (j *downloadJob) runParallel(ctx context.Context, openedFirst *http.Response, firstEnd, totalBytes int64) (transferOutcome, error) {
	f, err := j.openPart(j.opts.Resume && j.offset > 0)
	if err != nil {
		return transferOutcome{}, err
	}
	chunkBytes := pick(j.adaptiveChunk && totalBytes >= largeChunkThreshold, largeChunkBytes, j.chunkBytes)
	var ranges [][2]int64
	for cur := firstEnd + 1; cur < totalBytes; cur += chunkBytes {
		ranges = append(ranges, [2]int64{cur, min(cur+chunkBytes-1, totalBytes-1)})
	}
	firstETag := strings.TrimSpace(openedFirst.Header.Get("ETag"))
	ifRange := pick(firstETag != "" && !strings.HasPrefix(firstETag, "W/"), firstETag, strings.TrimSpace(openedFirst.Header.Get("Last-Modified")))
	repTotal := j.reportedTotal(&totalBytes)
	var inFlight atomic.Int64
	inFlight.Store(j.offset)
	j.emitProg(&totalBytes, j.offset, false)
	addProg := func(d int64) { j.emitProg(&totalBytes, min(inFlight.Add(d), derefOr(repTotal, math.MaxInt64)), false) }
	readTracked := func(cCtx context.Context, body io.Reader, want int64) ([]byte, error) {
		var readN int64
		p, err := readExactChunk(cCtx, body, want, j.incReason, func(d int64) {
			readN += d
			addProg(d)
		})
		if err != nil {
			inFlight.Add(-readN)
		}
		return p, err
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
					return nil, dlErr(j.incReason, "download_body", pick(resp.StatusCode >= 400, classifyHTTPStatus(resp.StatusCode), "transfer_error"))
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
				return readTracked(cCtx, resp.Body, end-start+1)
			}()
			if rErr == nil || errors.Is(rErr, errETagChanged) {
				return data, rErr
			}
			if !isPrepErr(rErr) && !isContextCanceled(cCtx, rErr) && attempt < j.maxRetries {
				if attempt++; retryBackoff(cCtx, attempt) {
					continue
				}
			}
			return nil, classifyTransferErr(cCtx, rErr, j.incReason, "download_body")
		}
		return nil, classifyTransferErr(cCtx, cCtx.Err(), j.incReason, "download_body")
	}
	firstPayload, fErr := readTracked(ctx, openedFirst.Body, firstEnd-j.offset+1)
	if fErr != nil {
		if !isPrepErr(fErr) && !isContextCanceled(ctx, fErr) && j.maxRetries > 0 {
			firstPayload, fErr = fetchChunk(ctx, j.offset, firstEnd, 1)
		} else {
			fErr = classifyTransferErr(ctx, fErr, j.incReason, "download_body")
		}
	}
	if fErr == nil {
		_, wErr := f.WriteAt(firstPayload, j.offset)
		fErr = wrapDiskErr(wErr)
	}
	if fErr != nil {
		_ = closeSyncedFile(f)
		return transferOutcome{}, fErr
	}
	contiguous, nextIdx, done := firstEnd+1, 0, make([]bool, len(ranges))
	var mu sync.Mutex
	if runErr := runBoundedConcurrent(ctx, max(1, j.concurrency), len(ranges), func(cCtx context.Context, i int) error {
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
	}); runErr != nil {
		_ = f.Truncate(contiguous)
		_ = closeSyncedFile(f)
		if contiguous > j.offset {
			j.emitProg(&totalBytes, contiguous, true)
		}
		return transferOutcome{}, runErr
	}
	if err := closeSyncedFile(f); err != nil {
		return transferOutcome{}, diskErr(err)
	}
	j.emitProg(&totalBytes, totalBytes, true)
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
	committed, written, bodyErr := initOff, int64(0), error(nil)
	ensureOpen := func() error {
		if f != nil {
			return nil
		}
		if !appendMode && initOff == 0 {
			hasher = sha256.New()
		}
		var err error
		if f, err = j.openPart(appendMode); err == nil {
			j.emitProg(fileTotal, committed, false)
		}
		return err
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
				j.emitProg(fileTotal, committed, false)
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
		return transferOutcome{}, cmp.Or(bodyErr, error(dlErr(j.incReason, "download_body", "transfer_error")))
	}
	if bodyErr == nil && expBodyLen != nil && written != *expBodyLen {
		bodyErr = dlErr(j.incReason, "download_body", "transfer_error")
	}
	if cErr := closeSyncedFile(f); bodyErr != nil || cErr != nil {
		if bodyErr != nil && committed > initOff {
			j.emitProg(fileTotal, committed, true)
		}
		return transferOutcome{}, cmp.Or(bodyErr, wrapDiskErr(cErr))
	}
	j.emitProg(fileTotal, committed, true)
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
	fail := func(cause string) (transferOutcome, bool, error) {
		return transferOutcome{}, false, dlErr(j.incReason, "download_open", cause)
	}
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
						return fail("transfer_error")
					}
					exactPtr = &exact
				}
				contentLen := parseContentLength(resp.Header)
				if err := checkDownloadHeaderDiskSpace(j.opts, contentLen, j.offset); err != nil {
					return transferOutcome{}, false, err
				}
				o, e := j.streamSingle(ctx, resp, false, 0, contentLen, exactPtr)
				return o, false, e
			case http.StatusRequestedRangeNotSatisfiable:
				if j.opts.Resume && j.offset > 0 {
					if m := unsatisfiedRangeRE.FindStringSubmatch(strings.TrimSpace(resp.Header.Get("Content-Range"))); len(m) == 2 {
						if total, err := strconv.ParseInt(m[1], 10, 64); err == nil && total == j.offset {
							return transferOutcome{j.offset, ptr(j.offset), "", resp.Request.URL.String(), strings.TrimSpace(resp.Header.Get("ETag"))}, false, nil
						}
					}
					_ = os.Remove(j.opts.DestPath)
					return fail("transfer_error")
				}
				if probe && j.offset == 0 {
					disableRange = true
					return transferOutcome{}, true, nil
				}
				return fail(classifyHTTPStatus(code))
			case http.StatusPartialContent:
				if !probe && !(j.opts.Resume && j.offset > 0) {
					return fail(classifyHTTPStatus(code))
				}
				if err := ensureAllowedContentEncoding(resp.Header, j.opts.AllowedContentEncodings, j.incReason); err != nil {
					return transferOutcome{}, false, err
				}
				ok, respEnd, rangeTotal := parseBoundedContentRange(resp.Header, j.offset, pick(probe, &probeEnd, nil))
				if !ok {
					if j.opts.Resume && j.offset > 0 {
						_ = os.Remove(j.opts.DestPath)
					}
					return fail("transfer_error")
				}
				if err := checkDownloadHeaderDiskSpace(j.opts, rangeTotal, j.offset); err != nil {
					return transferOutcome{}, false, err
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
					if respEnd >= math.MaxInt64 {
						return fail("transfer_error")
					}
					rangeLen := respEnd - j.offset + 1
					if exact, ok := parseExactContentLength(resp.Header); ok && exact != rangeLen {
						return fail("transfer_error")
					}
					expLen, fileTotal = &rangeLen, ptr(respEnd+1)
				}
				o, e := j.streamSingle(ctx, resp, true, j.offset, fileTotal, expLen)
				return o, false, e
			default:
				if probe && (code == http.StatusBadRequest || code == http.StatusNotImplemented) {
					disableRange = true
					return transferOutcome{}, true, nil
				}
				return fail(classifyHTTPStatus(code))
			}
		}()
		if !retry {
			return out, rErr
		}
	}
}
func downloadFile(ctx context.Context, opts downloadFileOpts) (downloadFileResult, error) {
	if opts.URL == "" || opts.DestPath == "" || opts.Timeout < 0 {
		return downloadFileResult{}, prepErr("invalid_input")
	}
	if opts.ExpectedSHA256 != "" {
		if mirrorURL, ok := resolveEngineMirrorURL(opts.URL, opts.ExpectedSHA256); ok && mirrorURL != opts.URL {
			mOpts := opts
			mOpts.URL, mOpts.Token, mOpts.AuthOrigin = mirrorURL, "", nil
			if res, err := downloadFileOnce(ctx, mOpts); err == nil || !shouldFallbackFromEngineMirror(ctx, err) {
				return res, err
			}
			_ = os.Remove(opts.DestPath)
		}
	}
	return downloadFileOnce(ctx, opts)
}
func downloadFileOnce(ctx context.Context, opts downloadFileOpts) (downloadFileResult, error) {
	incReason, shaReason := cmp.Or(opts.IncompleteReason, "download_incomplete"), cmp.Or(opts.ChecksumMismatchReason, "checksum_mismatch")
	stage, verifyStage := cmp.Or(opts.Stage, "downloading"), cmp.Or(opts.VerifyStage, "verifying")
	timeout, useTotal := cmp.Or(opts.Timeout, defaultTransferTimeout), opts.UseFileTotal == nil || *opts.UseFileTotal
	adaptiveChunk, chunkBytes := opts.ChunkBytes <= 0, opts.ChunkBytes
	if chunkBytes <= 0 {
		chunkBytes = pick(opts.ExpectedSize != nil && *opts.ExpectedSize >= largeChunkThreshold, largeChunkBytes, defaultChunkBytes)
	}
	concurrency, maxRetries := pick(opts.Concurrency > 0, opts.Concurrency, defaultConcurrency), derefOr(opts.MaxChunkRetries, defaultMaxChunkRetries)
	expectedSHA := normLower(opts.ExpectedSHA256)
	emitVerify := func(finalBytes int64, fbTotal *int64) {
		opts.Emitter.Emit(verifyStage, finalBytes, pick(opts.CombinedTotal != nil, opts.CombinedTotal, pick(useTotal, fbTotal, nil)), opts.Step, opts.StepTotal, nil, opts.Detail, false)
	}
	var offset int64
	if info, err := os.Lstat(opts.DestPath); err == nil {
		if isSymlinkOrNonRegular(info) {
			return downloadFileResult{}, prepErr("output_exists")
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
	client, closeClient, err := acquireHTTPClient(opts.Client, opts.ProxyOrigin, "", false, timeout)
	if err != nil {
		return downloadFileResult{}, err
	}
	defer closeClient()
	headers, authOrigin := http.Header{"Accept-Encoding": []string{"identity"}}, opts.AuthOrigin
	if opts.Token != "" {
		headers.Set("Authorization", "Bearer "+opts.Token)
		authOrigin = cmp.Or(authOrigin, ptr(OriginOf(opts.URL)))
	}
	outcome, err := (&downloadJob{opts, client, headers, authOrigin, offset, chunkBytes, adaptiveChunk, useTotal, concurrency, maxRetries, incReason, stage}).execute(ctx)
	if err != nil {
		if !shouldPreserveFailedBundleParts(opts.Resume, err) {
			_ = os.Remove(opts.DestPath)
		}
		return downloadFileResult{}, err
	}
	finalBytes, fbTotal := opts.BaseOffset+outcome.downloaded, outcome.fileTotal
	if fbTotal == nil || *fbTotal <= 0 {
		fbTotal = &finalBytes
	}
	emitVerify(finalBytes, fbTotal)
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
	if limit <= 1 || count <= 1 {
		for i := range max(0, count) {
			if err := fn(ctx, i); err != nil {
				return err
			}
		}
		return nil
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var next atomic.Int64
	var mu sync.Mutex
	var firstErr error
	var wg sync.WaitGroup
	for range min(limit, count) {
		wg.Go(func() {
			for runCtx.Err() == nil {
				if idx := int(next.Add(1) - 1); idx >= count {
					return
				} else if err := fn(runCtx, idx); err != nil {
					mu.Lock()
					firstErr = cmp.Or(firstErr, err)
					mu.Unlock()
					cancel()
					return
				}
			}
		})
	}
	wg.Wait()
	return pick(isContextCanceled(ctx, ctx.Err()), context.Canceled, firstErr)
}
func downloadBundleItems(ctx context.Context, client *HTTPClient, outPath string, items []stagedBundleItem, opts ModelAcquireOptions, token string, authOrigin *URLOrigin, emitter *ProgressEmitter, combinedTotal *int64, isDirModel bool) ([]downloadedBundleItem, int64, error) {
	useFileTotal, downloaded := len(items) == 1, make([]downloadedBundleItem, len(items))
	var offset int64
	downloadOne := func(dlCtx context.Context, idx int, baseOffset int64, em *ProgressEmitter) (downloadFileResult, error) {
		it := items[idx]
		tok, auth := itemTokenAndAuth(it, token, authOrigin)
		res, err := downloadFile(dlCtx, downloadFileOpts{URL: it.url, DestPath: filepath.Join(outPath, it.partName), ExpectedSize: it.expectedSize, ExpectedSHA256: it.expectedSHA256, Token: tok, ProxyOrigin: opts.ProxyOrigin, Resume: opts.Resume, EnforceMinDisk: true, DiskFreeFn: opts.DiskFreeFn, Timeout: opts.Timeout, Emitter: em, Client: itemHTTPClient(it, client), AuthOrigin: auth, IncompleteReason: modelAcquireIncomplete, ChecksumMismatchReason: "checksum_mismatch", RequireNonEmpty: true, BaseOffset: baseOffset, CombinedTotal: combinedTotal, UseFileTotal: &useFileTotal})
		if err != nil {
			return res, wrapDownloadOriginError(it.url, err)
		}
		downloaded[idx] = downloadedBundleItem{it.relPath, it.partName, res.SHA256, res.Bytes}
		return res, nil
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
			res, err := downloadOne(dlCtx, smallIdx[pos], 0, agg.workerEmitter(smallIdx[pos]))
			if err == nil {
				agg.finish(smallIdx[pos], res.Bytes)
			}
			return err
		}); err != nil {
			return nil, 0, err
		}
		offset = agg.completed
	} else {
		seqIdx = append(smallIdx, seqIdx...)
	}
	for _, idx := range seqIdx {
		res, err := downloadOne(ctx, idx, offset, emitter)
		if err != nil {
			return nil, 0, err
		}
		offset += res.Bytes
	}
	return downloaded, offset, nil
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
	clean := strings.Join(strings.Fields(strings.Map(func(r rune) rune { return pick(r < 0x20 || r == 0x7f, ' ', r) }, raw)), " ")
	if runes, lim := []rune(clean), pick(maxChars > 0, maxChars, defaultDetailMaxChars); len(runes) > lim {
		return string(runes[:lim])
	}
	return clean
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
	var pctOut, rateOut *float64
	if percent != nil && !math.IsNaN(*percent) && !math.IsInf(*percent, 0) {
		pctOut = ptr(math.Round(math.Max(0, math.Min(100, *percent))*100) / 100)
	}
	if stage != "downloading" && !strings.HasPrefix(stage, "downloading_") {
		e.window = e.window[:0]
	} else if stageChanged || len(e.window) == 0 || dl < e.window[len(e.window)-1].bytes {
		e.window = append(e.window[:0], rateSample{now, dl})
	} else {
		e.window = append(e.window, rateSample{now, dl})
		for cutoff := now.Add(-rateWindowDuration); len(e.window) > 2 && !e.window[1].at.After(cutoff); {
			e.window = e.window[1:]
		}
		if len(e.window) > maxRateWindowSamples {
			e.window = append([]rateSample{e.window[0]}, e.window[len(e.window)-(maxRateWindowSamples-1):]...)
		}
		if dt := now.Sub(e.window[0].at).Seconds(); dt > 0 && dl > e.window[0].bytes {
			if rate := float64(dl-e.window[0].bytes) / dt; !math.IsNaN(rate) && !math.IsInf(rate, 0) && rate >= 0 {
				rateOut = ptr(math.Round(rate*100) / 100)
			}
		}
	}
	ev := TransferProgress{"transfer.progress", stage, dl, totalOut, rateOut, clampedStep, stepTotalOut, pctOut, sanitizeDetail(detail, defaultDetailMaxChars)}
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
func hasAlphaNum(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) })
}
func sanitizePolystrataLogLine(line string) string {
	return strings.Map(func(r rune) rune { return pick(r == '\t' || (r >= 32 && r != 127), r, -1) }, redaction.RedactSensitiveText(psAnsiRE.ReplaceAllString(line, "")))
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
	return InstallerUpdate{kind, pick(p.known, ptr(p.fraction*100), nil), sanitizeDetail(detail, defaultDetailMaxChars)}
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
	split := NewLineSplitWriters(2, func(line string) {
		if u := emitter.feedInstaller(line); u.Kind != InstallerLineIgnored {
			emitter.Emit("setup_engine", 0, nil, ptr(3), ptr(4), u.Percent, u.Detail, u.Percent != nil && *u.Percent >= 100)
		}
	})
	cmd.Stdout, cmd.Stderr = io.MultiWriter(stdout, split[0]), io.MultiWriter(stderr, split[1])
	return func() {
		split[0].Flush()
		split[1].Flush()
	}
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
func psFirstJSONText(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s := trimVal(m, k); s != "" {
			return s
		}
	}
	return ""
}
func parsePolystrataSetupJSONLLine(line, currentStage string, currentStep *int, emitter *ProgressEmitter, stepTotal int) psJSONLParseResult {
	stepTotal = pick(stepTotal > 0, stepTotal, 3)
	var p map[string]any
	if s := strings.TrimSpace(line); !strings.HasPrefix(s, "{") || json.Unmarshal([]byte(s), &p) != nil || p == nil {
		return psJSONLParseResult{Stage: currentStage, Step: currentStep}
	}
	evRaw, ok := p["event"].(string)
	if !ok {
		return psJSONLParseResult{Stage: currentStage, Step: currentStep}
	}
	firstInt := func(keys ...string) (int64, bool) {
		for _, k := range keys {
			if n, ok := psAsNonNegInt(p[k]); ok {
				return n, true
			}
		}
		return 0, false
	}
	switch normLower(evRaw) {
	case "progress":
		done, _ := firstInt("done_bytes", "done")
		var totPtr *int64
		var pctPtr *float64
		if rawTot, ok := firstInt("total_bytes", "total"); ok && rawTot > 0 {
			totPtr, pctPtr = &rawTot, ptr(math.Min(100.0, (100.0*float64(done))/float64(rawTot)))
		}
		dlStep := min(stepTotal, max(2, derefOr(currentStep, 2)))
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
		meta := map[string]any{}
		setNonEmpty(meta, "error_kind", psFirstJSONText(p, "kind"))
		setNonEmpty(meta, "path", psFirstJSONText(p, "path"))
		if fb, ok := psAsNonNegInt(p["free_bytes"]); ok {
			meta["free_bytes"] = fb
		}
		if nb, ok := psAsNonNegInt(p["needed_bytes"]); ok {
			meta["needed_bytes"], meta["required_bytes"] = nb, nb
		}
		return psJSONLParseResult{Stage: currentStage, Step: currentStep, Matched: true, ErrorDetail: pick(msg != "" && hint != "", msg+" ("+hint+")", cmp.Or(msg, hint, "polystrata_setup_failed")), ErrorMeta: pick(len(meta) > 0, meta, nil)}
	case "done":
		emitter.Emit("verifying", 0, nil, &stepTotal, &stepTotal, nil, cmp.Or(psFirstJSONText(p, "message", "detail", "title"), "PolyStrata setup finished"), true)
		return psJSONLParseResult{Stage: "verifying", Step: ptr(stepTotal), Matched: true, RunConfig: psFirstJSONText(p, "run_config")}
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
	parseF := func(s string) float64 {
		v, _ := strconv.ParseFloat(s, 64)
		return v
	}
	parseI := func(s string) int {
		v, _ := strconv.Atoi(s)
		return v
	}
	switch {
	case psStepRE.MatchString(text):
		m := psStepRE.FindStringSubmatch(text)
		stepNum, low, nextStage, outer := parseI(m[1]), strings.ToLower(m[2]), "setup_engine", 3
		if stepNum == 5 || (strings.Contains(low, "download") && (stepNum >= 5 || strings.Contains(low, "model"))) {
			nextStage, outer = "downloading_model", 4
		} else if stepNum >= 6 || currentStage == "downloading_model" || currentStage == "verifying" || baseStep >= 4 {
			nextStage, outer = "verifying", 4
		}
		emitter.Emit(nextStage, 0, nil, &outer, &stepTotal, nil, fmt.Sprintf("Step %d: %s", stepNum, strings.TrimSpace(m[2])), true)
		return nextStage, &outer
	case psDownloadLineRE.MatchString(text):
		m := psDownloadLineRE.FindStringSubmatch(text)
		mult, isDL := psUnitMultipliers[strings.ToLower(m[4])], currentStage == "downloading_model" || baseStep >= 4
		have, rawTot, dlStage, outer := int64(parseF(m[2])*mult), int64(parseF(m[3])*mult), pick(isDL, "downloading_model", "setup_engine"), pick(isDL, 4, 3)
		emitter.Emit(dlStage, have, pick(rawTot > 0, &rawTot, nil), &outer, &stepTotal, ptr(parseF(m[5])), strings.TrimSpace(m[1]), false)
		return dlStage, &outer
	case baseStep >= 4 && psDownloadUnkRE.MatchString(text):
		if m := psDownloadUnkRE.FindStringSubmatch(text); !psNonDownloadLbls[normLower(m[1])] {
			emitter.Emit("downloading_model", int64(parseF(m[2])*psUnitMultipliers[strings.ToLower(m[3])]), nil, ptr(4), &stepTotal, nil, strings.TrimSpace(m[1]), false)
			return "downloading_model", ptr(4)
		}
	case psCMakePctRE.MatchString(text):
		m := psCMakePctRE.FindStringSubmatch(text)
		emitter.Emit(buildStage, 0, nil, &baseStep, &stepTotal, ptr(parseF(m[1])), cmp.Or(strings.TrimSpace(m[2]), text), false)
		return buildStage, &baseStep
	case psNinjaStepRE.MatchString(text):
		m := psNinjaStepRE.FindStringSubmatch(text)
		if totN := parseI(m[2]); totN > 0 {
			emitter.Emit(buildStage, 0, nil, &baseStep, &stepTotal, ptr((100.0*float64(parseI(m[1])))/float64(totN)), cmp.Or(strings.TrimSpace(m[3]), text), false)
			return buildStage, &baseStep
		}
	}
	if low := strings.ToLower(text); currentStage == "downloading_model" &&
		(strings.HasPrefix(low, "checking ") || strings.HasPrefix(low, "verifying ") || strings.Contains(low, "sha-256") || strings.Contains(low, "sha256")) {
		emitter.Emit("verifying", 0, nil, ptr(4), &stepTotal, nil, text, true)
		return "verifying", ptr(4)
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
	if strings.TrimSpace(cmp.Or(existingLower, existingUpper)) == "*" {
		return "*"
	}
	var merged []string
	seen := map[string]bool{}
	add := func(tok string) {
		if t := strings.TrimSpace(tok); t != "" && !seen[strings.ToLower(t)] {
			seen[strings.ToLower(t)], merged = true, append(merged, t)
		}
	}
	for part := range strings.SplitSeq(existingUpper, ",") {
		if !(existingLower != "" && strings.TrimSpace(part) == "*") {
			add(part)
		}
	}
	for _, src := range append(strings.Split(existingLower, ","), additions...) {
		add(src)
	}
	return strings.Join(merged, ",")
}
