package transfer

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DefaultChunkBytes   int64 = 4 << 20
	largeChunkBytes     int64 = 16 << 20
	largeChunkThreshold int64 = 256 << 20
	DefaultConcurrency  int   = 6
	MaxConcurrency      int   = 16

	defaultMaxRetries     = 3
	defaultRetryBaseDelay = 150 * time.Millisecond
	defaultRetryMaxDelay  = 1 * time.Second
	ioSliceBytes          = 64 * 1024
	progressMinInterval   = 50 * time.Millisecond
	maxRedirects          = 10
)

var ioSliceBufPool = sync.Pool{
	New: func() any {
		b := make([]byte, ioSliceBytes)
		return &b
	},
}

var (
	ErrChecksumMismatch    = errors.New("transfer: sha256 checksum mismatch")
	ErrInvalidURL          = errors.New("transfer: untrusted or invalid url")
	ErrSizeMismatch        = errors.New("transfer: downloaded size mismatch")
	ErrUnexpectedEncoding  = errors.New("transfer: unexpected content-encoding")
	ErrInvalidContentRange = errors.New("transfer: invalid content-range header")

	boundedRangeRE     = regexp.MustCompile(`(?i)^bytes\s+(\d+)-(\d+)/(\d+|\*)$`)
	unsatisfiedRangeRE = regexp.MustCompile(`(?i)^bytes\s+\*/(\d+)$`)
)

// HTTPStatusError reports a non-success HTTP status received during transfer or probing.
type HTTPStatusError struct {
	StatusCode int
	URL        string
}

func (e *HTTPStatusError) Error() string {
	return fmt.Sprintf("transfer: http status %d for %s", e.StatusCode, e.URL)
}

// FileIOError wraps local file system errors so callers can distinguish staging I/O failures.
type FileIOError struct {
	Op  string
	Err error
}

func (e *FileIOError) Error() string {
	return fmt.Sprintf("transfer: file %s failed: %v", e.Op, e.Err)
}

func (e *FileIOError) Unwrap() error { return e.Err }

type urlOrigin struct {
	scheme string
	host   string
	port   string
}

func originOf(u *url.URL) urlOrigin {
	if u == nil {
		return urlOrigin{}
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	}
	return urlOrigin{scheme: scheme, host: host, port: port}
}

func validateTargetURL(raw string, validate func(string) error) (*url.URL, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, fmt.Errorf("%w: empty url", ErrInvalidURL)
	}
	if validate != nil {
		if err := validate(trimmed); err != nil {
			return nil, fmt.Errorf("%w: %w", ErrInvalidURL, err)
		}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("%w: malformed url %q", ErrInvalidURL, trimmed)
	}
	return parsed, nil
}

func wrapClient(base *http.Client, allowedOrigin urlOrigin, validate func(string) error) *http.Client {
	var copied http.Client
	if base != nil {
		copied = *base
	}
	prevCheck := copied.CheckRedirect
	copied.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if prevCheck != nil {
			if err := prevCheck(req, via); err != nil {
				return err
			}
		} else if len(via) >= maxRedirects {
			return errors.New("stopped after 10 redirects")
		}
		if validate != nil {
			if err := validate(req.URL.String()); err != nil {
				return fmt.Errorf("%w: %w", ErrInvalidURL, err)
			}
		}
		if originOf(req.URL) != allowedOrigin {
			req.Header.Del("Authorization")
		}
		return nil
	}
	return &copied
}

func cloneHeaders(src http.Header, stripAuth bool) http.Header {
	dst := make(http.Header, len(src)+2)
	for k, vals := range src {
		if stripAuth && strings.EqualFold(k, "Authorization") {
			continue
		}
		cp := make([]string, len(vals))
		copy(cp, vals)
		dst[k] = cp
	}
	dst.Set("Accept-Encoding", "identity")
	return dst
}

func isTransientStatus(code int) bool {
	switch code {
	case http.StatusRequestTimeout,
		http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

func isRetryableError(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil {
		return false
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if errors.Is(err, ErrInvalidURL) || errors.Is(err, ErrChecksumMismatch) ||
		errors.Is(err, ErrSizeMismatch) || errors.Is(err, ErrUnexpectedEncoding) {
		return false
	}
	var fio *FileIOError
	return !errors.As(err, &fio)
}

func sleepBackoff(ctx context.Context, attempt int) bool {
	shift := max(attempt-1, 0)
	if shift > 6 {
		shift = 6
	}
	delay := min(defaultRetryBaseDelay<<shift, defaultRetryMaxDelay)
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func ensureIdentityEncoding(h http.Header) error {
	enc := strings.ToLower(strings.TrimSpace(h.Get("Content-Encoding")))
	if enc != "" && enc != "identity" {
		return fmt.Errorf("%w: %s", ErrUnexpectedEncoding, enc)
	}
	return nil
}

func parseExactContentLength(h http.Header) (int64, bool) {
	raw := strings.TrimSpace(h.Get("Content-Length"))
	if raw == "" {
		return 0, false
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func parseBoundedContentRange(h http.Header, expectedStart, maxEnd int64) (end, total int64, hasTotal, ok bool) {
	raw := strings.TrimSpace(h.Get("Content-Range"))
	m := boundedRangeRE.FindStringSubmatch(raw)
	if len(m) != 4 {
		return 0, 0, false, false
	}
	start, err1 := strconv.ParseInt(m[1], 10, 64)
	endVal, err2 := strconv.ParseInt(m[2], 10, 64)
	if err1 != nil || err2 != nil || start != expectedStart || endVal < start {
		return 0, 0, false, false
	}
	if maxEnd >= 0 && endVal > maxEnd {
		return 0, 0, false, false
	}
	if m[3] == "*" {
		return endVal, 0, false, true
	}
	totalVal, err3 := strconv.ParseInt(m[3], 10, 64)
	if err3 != nil || totalVal <= endVal {
		return 0, 0, false, false
	}
	return endVal, totalVal, true, true
}

func parseUnsatisfiedRangeTotal(h http.Header) (int64, bool) {
	raw := strings.TrimSpace(h.Get("Content-Range"))
	m := unsatisfiedRangeRE.FindStringSubmatch(raw)
	if len(m) != 2 {
		return 0, false
	}
	total, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil || total <= 0 {
		return 0, false
	}
	return total, true
}

func openWithRetry(ctx context.Context, client *http.Client, method, targetURL string, headers http.Header) (*http.Response, error) {
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header = cloneHeaders(headers, false)
		resp, err := client.Do(req)
		if err != nil {
			if attempt < defaultMaxRetries && isRetryableError(ctx, err) && sleepBackoff(ctx, attempt+1) {
				continue
			}
			return nil, err
		}
		if isTransientStatus(resp.StatusCode) && attempt < defaultMaxRetries {
			_, _ = io.CopyN(io.Discard, resp.Body, 4096)
			_ = resp.Body.Close()
			if sleepBackoff(ctx, attempt+1) {
				continue
			}
			return nil, ctx.Err()
		}
		return resp, nil
	}
}

type progressTracker struct {
	mu            sync.Mutex
	cb            func(Progress)
	started       time.Time
	lastEmit      time.Time
	initialOffset int64
	total         int64
	maxEmitted    int64
}

func newProgressTracker(cb func(Progress), initialOffset, total int64) *progressTracker {
	now := time.Now()
	return &progressTracker{
		cb:            cb,
		started:       now,
		initialOffset: initialOffset,
		total:         total,
		maxEmitted:    initialOffset,
	}
}

func (p *progressTracker) setTotal(total int64) {
	if total <= 0 {
		return
	}
	p.mu.Lock()
	p.total = total
	p.mu.Unlock()
}

func (p *progressTracker) report(downloaded int64, force bool) {
	if p == nil || p.cb == nil {
		return
	}
	p.mu.Lock()
	if p.total > 0 && downloaded > p.total {
		downloaded = p.total
	}
	if downloaded > p.maxEmitted {
		p.maxEmitted = downloaded
	} else {
		downloaded = p.maxEmitted
	}
	now := time.Now()
	if !force && !p.lastEmit.IsZero() && now.Sub(p.lastEmit) < progressMinInterval {
		p.mu.Unlock()
		return
	}
	p.lastEmit = now
	var bps float64
	if elapsed := now.Sub(p.started).Seconds(); elapsed > 0.005 {
		sessionBytes := max(downloaded-p.initialOffset, 0)
		bps = float64(sessionBytes) / elapsed
	}
	snap := Progress{Downloaded: downloaded, Total: p.total, BytesPerSecond: bps}
	p.mu.Unlock()
	p.cb(snap)
}
