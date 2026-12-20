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
	"os"
	"strings"
	"time"
)

const defaultTransferTimeout = 30 * time.Minute

// DownloadFileOptions configures DownloadFile for single-file resumable Range transfers.
type DownloadFileOptions struct {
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

// DownloadFileResult holds the verified byte count, digest, and HTTP response metadata.
type DownloadFileResult struct {
	Bytes                  int64
	SHA256, FinalURL, ETag string
}

func openStreamWithRetry(ctx context.Context, client *HTTPClient, rawURL string, headers http.Header, authOrigin *URLOrigin, maxRetries int) (*http.Response, error) {
	for attempt := 0; ; {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
		if err != nil {
			if isContextCanceled(ctx, err) {
				return nil, context.Canceled
			}
			return nil, &streamOpenError{cause: "transfer_error", err: err}
		}
		req.Header = cloneHeaderWith(headers, nil)
		resp, err := client.DoWithAuthOrigin(req, authOrigin)
		if err == nil && !(isRetryableHTTPStatus(resp.StatusCode) && attempt < maxRetries) {
			return resp, nil
		}
		if err == nil {
			_ = resp.Body.Close()
		} else if isContextCanceled(ctx, err) {
			return nil, context.Canceled
		} else if (ctx.Err() != nil && !errors.Is(err, context.DeadlineExceeded)) || attempt >= maxRetries {
			return nil, &streamOpenError{cause: ClassifyNetError(err), err: err}
		}
		attempt++
		if !retryBackoff(ctx, attempt) {
			if isContextCanceled(ctx, ctx.Err()) {
				return nil, context.Canceled
			}
			return nil, &streamOpenError{cause: ClassifyNetError(ctx.Err()), err: ctx.Err()}
		}
	}
}
func handle416Response(resp *http.Response, spec transferSpec) (transferOutcome, error) {
	if total := parseUnsatisfiedRangeTotal(resp.Header); total != nil && *total == spec.offset {
		tVal := spec.offset
		return transferOutcome{downloaded: spec.offset, fileTotal: &tVal, finalURL: resp.Request.URL.String(), etag: strings.TrimSpace(resp.Header.Get("ETag"))}, nil
	}
	if spec.onInvalidRange != nil {
		spec.onInvalidRange()
	}
	return transferOutcome{}, dlErr(spec.incompleteReason, "download_open", "transfer_error")
}
func stream200Response(ctx context.Context, resp *http.Response, spec transferSpec) (transferOutcome, error) {
	if err := ensureAllowedContentEncoding(resp.Header, spec.allowedEncodings, spec.incompleteReason); err != nil {
		return transferOutcome{}, err
	}
	var exactPtr *int64
	if exact, ok := parseExactContentLength(resp.Header); ok {
		if spec.resume && spec.offset > 0 && exact < spec.offset {
			return transferOutcome{}, dlErr(spec.incompleteReason, "download_open", "transfer_error")
		}
		exactPtr = &exact
	}
	return streamSingleResponse(ctx, resp, spec, false, 0, parseContentLength(resp.Header), exactPtr)
}

func streamSingleResponse(
	ctx context.Context, resp *http.Response, spec transferSpec, resumingAppend bool, initialOffset int64, fileTotal, expectedBodyLen *int64,
) (transferOutcome, error) {
	var firstBuf []byte
	if !resumingAppend && spec.resume && spec.offset > 0 {
		tmpPtr := ioSliceBufPool.Get().(*[]byte)
		tmp := *tmpPtr
		for len(firstBuf) == 0 {
			n, rErr := resp.Body.Read(tmp)
			if n > 0 {
				firstBuf = append([]byte(nil), tmp[:n]...)
			} else if rErr != nil {
				ioSliceBufPool.Put(tmpPtr)
				if isContextCanceled(ctx, rErr) {
					return transferOutcome{}, context.Canceled
				}
				cause := "transfer_error"
				if !errors.Is(rErr, io.EOF) {
					cause = ClassifyNetError(rErr)
				}
				return transferOutcome{}, dlErr(spec.incompleteReason, "download_body", cause)
			}
		}
		ioSliceBufPool.Put(tmpPtr)
	}
	var hasher hash.Hash
	if !resumingAppend && initialOffset == 0 {
		hasher = sha256.New()
	} else if resumingAppend && initialOffset > 0 && spec.openPrefixHash != nil {
		var hErr error
		hasher, hErr = spec.openPrefixHash(ctx, initialOffset)
		if hErr != nil {
			if isContextCanceled(ctx, hErr) {
				return transferOutcome{}, context.Canceled
			}
			hasher = nil
		}
	}
	progress := spec.makeProgress(spec.resolveTotal(fileTotal))
	w, err := spec.openWriter(resumingAppend, initialOffset)
	if err != nil {
		return transferOutcome{}, err
	}
	committed, written := initialOffset, int64(0)
	progress.emit(committed, false)
	writeChunk := func(b []byte) error {
		if len(b) == 0 {
			return nil
		}
		if written += int64(len(b)); expectedBodyLen != nil && written > *expectedBodyLen {
			return dlErr(spec.incompleteReason, "download_body", "transfer_error")
		}
		if _, wErr := w.Write(b); wErr != nil {
			return diskErr(wErr)
		}
		if hasher != nil {
			_, _ = hasher.Write(b)
		}
		committed += int64(len(b))
		progress.emit(committed, false)
		return nil
	}
	bodyErr := writeChunk(firstBuf)
	bufPtr := ioSliceBufPool.Get().(*[]byte)
	buf := *bufPtr
	for bodyErr == nil {
		n, rErr := resp.Body.Read(buf)
		if n > 0 {
			bodyErr = writeChunk(buf[:n])
		}
		if rErr != nil {
			if !errors.Is(rErr, io.EOF) {
				if isContextCanceled(ctx, rErr) {
					bodyErr = context.Canceled
				} else {
					bodyErr = dlErr(spec.incompleteReason, "download_body", ClassifyNetError(rErr))
				}
			}
			break
		}
	}
	ioSliceBufPool.Put(bufPtr)
	if bodyErr == nil && expectedBodyLen != nil && written != *expectedBodyLen {
		bodyErr = dlErr(spec.incompleteReason, "download_body", "transfer_error")
	}
	if closeErr := w.Close(); bodyErr != nil {
		if committed > initialOffset {
			progress.emit(committed, true)
		}
		return transferOutcome{}, bodyErr
	} else if closeErr != nil {
		return transferOutcome{}, diskErr(closeErr)
	}
	progress.emit(committed, true)
	if !resumingAppend && spec.resume && spec.offset > 0 && committed < spec.offset {
		return transferOutcome{}, dlErr(spec.incompleteReason, "download_body", "transfer_error")
	}
	shaHex := ""
	if hasher != nil {
		shaHex = hex.EncodeToString(hasher.Sum(nil))
	}
	return transferOutcome{downloaded: committed, fileTotal: fileTotal, sha256: shaHex, finalURL: resp.Request.URL.String(), etag: strings.TrimSpace(resp.Header.Get("ETag"))}, nil
}
func tryParallelProbe(ctx context.Context, spec *transferSpec) (transferOutcome, bool, bool, error) {
	probeEnd := spec.offset + spec.chunkBytes - 1
	resp, err := openStreamWithRetry(ctx, spec.client, spec.url, cloneHeaderWith(spec.headers, map[string]string{
		"Range": fmt.Sprintf("bytes=%d-%d", spec.offset, probeEnd),
	}), spec.authOrigin, spec.maxRetries)
	if err != nil {
		return transferOutcome{}, true, false, err
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusPartialContent:
		if err := ensureAllowedContentEncoding(resp.Header, spec.allowedEncodings, spec.incompleteReason); err != nil {
			return transferOutcome{}, true, false, err
		}
		ok, respEnd, rangeTotal := parseBoundedContentRange(resp.Header, spec.offset, &probeEnd)
		if !ok {
			if spec.onInvalidRange != nil && spec.resume && spec.offset > 0 {
				spec.onInvalidRange()
			}
			return transferOutcome{}, true, false, dlErr(spec.incompleteReason, "download_open", "transfer_error")
		}
		if rangeTotal == nil {
			return transferOutcome{}, false, false, nil
		}
		out, pErr := runParallelTransfer(ctx, resp, *spec, respEnd, *rangeTotal)
		if errors.Is(pErr, errETagChanged) {
			spec.offset = 0
			return transferOutcome{}, false, true, nil
		}
		return out, true, false, pErr
	case http.StatusRequestedRangeNotSatisfiable:
		if spec.resume && spec.offset > 0 {
			out, e := handle416Response(resp, *spec)
			return out, true, false, e
		}
		if spec.offset == 0 {
			return transferOutcome{}, false, true, nil
		}
	case http.StatusOK:
		out, sErr := stream200Response(ctx, resp, *spec)
		return out, true, false, sErr
	case http.StatusBadRequest, http.StatusNotImplemented:
		return transferOutcome{}, false, true, nil
	}
	return transferOutcome{}, true, false, dlErr(spec.incompleteReason, "download_open", ClassifyHTTPStatus(resp.StatusCode))
}
func executeTransfer(ctx context.Context, spec transferSpec) (transferOutcome, error) {
	disableRange := false
	if spec.chunkBytes > 0 && spec.concurrency > 1 {
		out, done, noRange, err := tryParallelProbe(ctx, &spec)
		if done {
			return out, err
		}
		disableRange = noRange
	}
	reqHeaders := cloneHeaderWith(spec.headers, nil)
	if spec.resume && spec.offset > 0 && !disableRange {
		reqHeaders.Set("Range", fmt.Sprintf("bytes=%d-", spec.offset))
	}
	resp, err := openStreamWithRetry(ctx, spec.client, spec.url, reqHeaders, spec.authOrigin, spec.maxRetries)
	if err != nil {
		return transferOutcome{}, err
	}
	defer resp.Body.Close()
	if spec.resume && spec.offset > 0 && resp.StatusCode == http.StatusPartialContent {
		if err := ensureAllowedContentEncoding(resp.Header, spec.allowedEncodings, spec.incompleteReason); err != nil {
			return transferOutcome{}, err
		}
		ok, _, rangeTotal := parseBoundedContentRange(resp.Header, spec.offset, nil)
		if !ok {
			if spec.onInvalidRange != nil {
				spec.onInvalidRange()
			}
			return transferOutcome{}, dlErr(spec.incompleteReason, "download_open", "transfer_error")
		}
		fileTotal, expectedBodyLen := rangeTotal, (*int64)(nil)
		if rangeTotal != nil {
			v := *rangeTotal - spec.offset
			expectedBodyLen = &v
		} else {
			if partLen := parseContentLength(resp.Header); partLen != nil {
				v := spec.offset + *partLen
				fileTotal = &v
			}
			if exact, ok := parseExactContentLength(resp.Header); ok {
				expectedBodyLen = &exact
			}
		}
		return streamSingleResponse(ctx, resp, spec, true, spec.offset, fileTotal, expectedBodyLen)
	}
	if spec.resume && spec.offset > 0 && resp.StatusCode == http.StatusRequestedRangeNotSatisfiable {
		return handle416Response(resp, spec)
	}
	if resp.StatusCode == http.StatusOK {
		return stream200Response(ctx, resp, spec)
	}
	return transferOutcome{}, dlErr(spec.incompleteReason, "download_open", ClassifyHTTPStatus(resp.StatusCode))
}
func checkResumeOffset(destPath string, resume bool, expectedSize *int64, expectedSHA string) (int64, bool, DownloadFileResult, error) {
	var offset int64
	if info, err := os.Lstat(destPath); err == nil {
		if isSymlinkOrNonRegular(info) {
			return 0, false, DownloadFileResult{}, NewPrepError("output_exists", 2, nil)
		}
		if resume {
			offset = info.Size()
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return 0, false, DownloadFileResult{}, diskErr(err)
	}
	if !resume || offset <= 0 {
		return offset, false, DownloadFileResult{}, nil
	}
	if expectedSize != nil && offset > *expectedSize {
		_ = os.Remove(destPath)
		return 0, false, DownloadFileResult{}, nil
	}
	if expectedSize != nil && offset == *expectedSize {
		sz, sha, err := hashRegularFile(destPath)
		if err != nil {
			return 0, false, DownloadFileResult{}, diskErr(err)
		}
		if expectedSHA == "" || sha == expectedSHA {
			return sz, true, DownloadFileResult{Bytes: sz, SHA256: sha}, nil
		}
		_ = os.Remove(destPath)
		return 0, false, DownloadFileResult{}, nil
	}
	return offset, false, DownloadFileResult{}, nil
}

// DownloadFile downloads URL into DestPath with 4 MiB x 6 sliding-window Range concurrency,
// resume support, SHA-256 verification, and credential-safe failure classification.
// For pinned Tier 2 engine assets with a matching ExpectedSHA256, it attempts the R2 mirror
// first and transparently falls back to opts.URL on mirror failure.
func DownloadFile(ctx context.Context, opts DownloadFileOptions) (DownloadFileResult, error) {
	if opts.URL == "" || opts.DestPath == "" || opts.Timeout < 0 {
		return DownloadFileResult{}, NewPrepError("invalid_input", 2, nil)
	}
	if opts.ExpectedSHA256 != "" {
		if mirrorURL, ok := ResolveEngineMirrorURL(opts.URL, opts.ExpectedSHA256); ok && mirrorURL != opts.URL {
			mirrorOpts := opts
			mirrorOpts.URL = mirrorURL
			mirrorOpts.Token = ""
			mirrorOpts.AuthOrigin = nil
			res, err := downloadFileOnce(ctx, mirrorOpts)
			if err == nil {
				return res, nil
			}
			if !shouldFallbackFromEngineMirror(ctx, err) {
				return DownloadFileResult{}, err
			}
			_ = os.Remove(opts.DestPath)
		}
	}
	return downloadFileOnce(ctx, opts)
}

func downloadFileOnce(ctx context.Context, opts DownloadFileOptions) (DownloadFileResult, error) {
	incReason, shaReason := firstNonEmpty(opts.IncompleteReason, "download_incomplete"), firstNonEmpty(opts.ChecksumMismatchReason, "checksum_mismatch")
	stage, verifyStage := firstNonEmpty(opts.Stage, "downloading"), firstNonEmpty(opts.VerifyStage, "verifying")
	timeout, useFileTotal := opts.Timeout, opts.UseFileTotal == nil || *opts.UseFileTotal
	if timeout == 0 {
		timeout = defaultTransferTimeout
	}
	adaptiveChunk := opts.ChunkBytes <= 0
	chunkBytes, concurrency, maxRetries := opts.ChunkBytes, opts.Concurrency, DefaultMaxChunkRetries
	if chunkBytes <= 0 {
		if opts.ExpectedSize != nil && *opts.ExpectedSize >= largeChunkThreshold {
			chunkBytes = largeChunkBytes
		} else {
			chunkBytes = DefaultChunkBytes
		}
	}
	if concurrency <= 0 {
		concurrency = DefaultConcurrency
	}
	if opts.MaxChunkRetries != nil {
		maxRetries = *opts.MaxChunkRetries
	}
	expectedSHA := strings.ToLower(strings.TrimSpace(opts.ExpectedSHA256))
	emitVerify := func(finalBytes int64, fallbackTotal *int64) {
		if opts.Emitter != nil {
			total := opts.CombinedTotal
			if total == nil && useFileTotal {
				total = fallbackTotal
			}
			opts.Emitter.Emit(verifyStage, finalBytes, total, opts.Step, opts.StepTotal, nil, opts.Detail, false)
		}
	}
	offset, alreadyDone, existing, err := checkResumeOffset(opts.DestPath, opts.Resume, opts.ExpectedSize, expectedSHA)
	if err != nil {
		return DownloadFileResult{}, err
	}
	if alreadyDone {
		sz := existing.Bytes
		emitVerify(opts.BaseOffset+sz, &sz)
		existing.FinalURL = opts.URL
		return existing, nil
	}
	client := opts.Client
	if client == nil {
		if client, err = NewHTTPClient(opts.ProxyOrigin, timeout); err != nil {
			return DownloadFileResult{}, err
		}
		defer client.CloseIdleConnections()
	}
	headers, authOrigin := http.Header{"Accept-Encoding": []string{"identity"}}, opts.AuthOrigin
	if opts.Token != "" {
		headers.Set("Authorization", "Bearer "+opts.Token)
		if authOrigin == nil {
			orig := OriginOf(opts.URL)
			authOrigin = &orig
		}
	}
	outcome, err := executeTransfer(ctx, transferSpec{
		client: client, url: opts.URL, headers: headers, authOrigin: authOrigin, offset: offset, resume: opts.Resume,
		incompleteReason: incReason, allowedEncodings: opts.AllowedContentEncodings,
		openWriter: func(appendMode bool, _ int64) (io.WriteCloser, error) {
			return openPartFileWriter(opts.DestPath, appendMode)
		},
		openPrefixHash: func(c context.Context, off int64) (hash.Hash, error) { return hashFilePrefix(c, opts.DestPath, off) },
		onInvalidRange: func() { _ = os.Remove(opts.DestPath) },
		emitter:        opts.Emitter, baseOffset: opts.BaseOffset, combinedTotal: opts.CombinedTotal, useFileTotal: useFileTotal,
		stage: stage, step: opts.Step, stepTotal: opts.StepTotal, detail: opts.Detail,
		chunkBytes: chunkBytes, adaptiveChunk: adaptiveChunk, concurrency: concurrency, maxRetries: maxRetries,
	})
	if err != nil {
		if !opts.Resume {
			_ = os.Remove(opts.DestPath)
		}
		if openErr, ok := errors.AsType[*streamOpenError](err); ok {
			return DownloadFileResult{}, dlErr(incReason, "download_open", openErr.cause)
		}
		return DownloadFileResult{}, err
	}
	finalBytes, fallbackTotal := opts.BaseOffset+outcome.downloaded, outcome.fileTotal
	if fallbackTotal == nil || *fallbackTotal <= 0 {
		fallbackTotal = &finalBytes
	}
	emitVerify(finalBytes, fallbackTotal)
	return finalizeDownloadedPart(opts, outcome, expectedSHA, incReason, shaReason)
}

func finalizeDownloadedPart(opts DownloadFileOptions, outcome transferOutcome, expectedSHA, incReason, shaReason string) (DownloadFileResult, error) {
	var (
		size      int64
		actualSHA string
		hErr      error
	)
	if outcome.sha256 != "" {
		if info, lErr := os.Lstat(opts.DestPath); lErr == nil && !isSymlinkOrNonRegular(info) && info.Size() == outcome.downloaded {
			size, actualSHA = info.Size(), outcome.sha256
		} else {
			size, actualSHA, hErr = hashRegularFile(opts.DestPath)
		}
	} else {
		size, actualSHA, hErr = hashRegularFile(opts.DestPath)
	}
	if hErr != nil {
		if !opts.Resume {
			_ = os.Remove(opts.DestPath)
		}
		return DownloadFileResult{}, diskErr(hErr)
	}
	if (opts.ExpectedSize != nil && size != *opts.ExpectedSize) || (opts.RequireNonEmpty && size == 0) {
		_ = os.Remove(opts.DestPath)
		return DownloadFileResult{}, dlErr(incReason, "download_body", "transfer_error")
	}
	if expectedSHA != "" && actualSHA != expectedSHA {
		_ = os.Remove(opts.DestPath)
		return DownloadFileResult{}, dlErr(shaReason, "verify", shaReason)
	}
	return DownloadFileResult{Bytes: size, SHA256: actualSHA, FinalURL: outcome.finalURL, ETag: outcome.etag}, nil
}
