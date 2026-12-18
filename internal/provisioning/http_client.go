package provisioning

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxHTTPRedirects       = 20
	idleTimerResetInterval = 250 * time.Millisecond
)

var (
	contentRangeRE     = regexp.MustCompile(`(?i)^bytes\s+(\d+)-(\d+)/(\d+|\*)$`)
	unsatisfiedRangeRE = regexp.MustCompile(`(?i)^bytes\s+\*/(\d+)$`)
)

// URLOrigin identifies a canonical (scheme, lowercase_host, effective_port) HTTP(S) origin.
type URLOrigin struct {
	Scheme string
	Host   string
	Port   int
}

type streamOpenError struct {
	cause string
	err   error
}

func (e *streamOpenError) Error() string { return e.cause }
func (e *streamOpenError) Unwrap() error { return e.err }
func invalidProxyOriginErr() *PreparationError {
	return NewPrepError("invalid_proxy_origin", 2, FailureDetails("proxy", "invalid_proxy_origin"))
}
func isCleanASCIIURLText(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 33 || s[i] >= 127 {
			return false
		}
	}
	return s != ""
}
func isAllDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return s != ""
}
func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ValidateProxyOrigin validates and normalizes an explicit http(s) proxy origin without credentials or path.
func ValidateProxyOrigin(raw string) (string, error) {
	if !isCleanASCIIURLText(raw) || strings.ContainsAny(raw, "?#") {
		return "", invalidProxyOriginErr()
	}
	parsed, err := url.Parse(raw)
	if err != nil {
		return "", invalidProxyOriginErr()
	}
	scheme, host := strings.ToLower(parsed.Scheme), parsed.Hostname()
	if (scheme != "http" && scheme != "https") || host == "" || parsed.User != nil || parsed.Host == "" ||
		strings.Contains(parsed.Host, "@") || strings.HasSuffix(parsed.Host, ":") ||
		(parsed.Path != "" && parsed.Path != "/") || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", invalidProxyOriginErr()
	}
	portNum := 0
	if portStr := parsed.Port(); portStr != "" {
		p, err := strconv.Atoi(portStr)
		if !isAllDigits(portStr) || err != nil || p < 1 || p > 65535 {
			return "", invalidProxyOriginErr()
		}
		portNum = p
	}
	formatted := strings.ToLower(host)
	if strings.Contains(formatted, ":") {
		formatted = "[" + formatted + "]"
	}
	if portNum > 0 {
		return scheme + "://" + formatted + ":" + strconv.Itoa(portNum), nil
	}
	return scheme + "://" + formatted, nil
}

func effectivePortOfURL(u *url.URL) int {
	if u == nil {
		return 0
	}
	if p, err := strconv.Atoi(u.Port()); err == nil && p > 0 {
		return p
	}
	if strings.EqualFold(u.Scheme, "http") {
		return 80
	}
	if strings.EqualFold(u.Scheme, "https") {
		return 443
	}
	return 0
}

// OriginOfURL returns the canonical (scheme, lowercase_host, effective_port) origin of u.
func OriginOfURL(u *url.URL) URLOrigin {
	if u == nil {
		return URLOrigin{}
	}
	return URLOrigin{Scheme: strings.ToLower(u.Scheme), Host: strings.ToLower(u.Hostname()), Port: effectivePortOfURL(u)}
}

// OriginOf parses rawURL and returns its canonical HTTP(S) origin.
func OriginOf(rawURL string) URLOrigin {
	if u, err := url.Parse(rawURL); err == nil {
		return OriginOfURL(u)
	}
	return URLOrigin{}
}

// SanitizeURL removes userinfo, query string, and fragment from a URL for credential-safe logging.
func SanitizeURL(raw string) string {
	if raw == "" {
		return ""
	}
	if u, err := url.Parse(raw); err == nil {
		u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
		return u.String()
	}
	cleaned, _, _ := strings.Cut(raw, "#")
	cleaned, _, _ = strings.Cut(cleaned, "?")
	if idx := strings.Index(cleaned, "://"); idx >= 0 {
		auth, tail, hasSlash := strings.Cut(cleaned[idx+3:], "/")
		if at := strings.LastIndexByte(auth, '@'); at >= 0 {
			cleaned = cleaned[:idx+3] + auth[at+1:]
			if hasSlash {
				cleaned += "/" + tail
			}
		}
	}
	return cleaned
}

// HTTPClient is a scoped provisioning HTTP client with proxy auto-detection/bypass,
// per-read idle timeouts, and strict cross-origin Authorization stripping on redirects.
type HTTPClient struct {
	client    *http.Client
	transport http.RoundTripper
	timeout   time.Duration
	proxyFunc func(*http.Request) (*url.URL, error)
}

func deleteAuthorizationHeader(h http.Header) {
	for k := range h {
		if strings.EqualFold(k, "Authorization") {
			delete(h, k)
		}
	}
}

// NewDirectHTTPClient builds an HTTPClient that always dials directly, bypassing explicit,
// environment, and OS system proxies while keeping idle timeouts and cross-origin auth stripping.
func NewDirectHTTPClient(timeout time.Duration) (*HTTPClient, error) {
	if timeout <= 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	return buildHTTPClient(timeout, nil, nil), nil
}

// NewHTTPClient builds an HTTPClient with explicit validated proxyOrigin (or live system proxy
// with NO_PROXY/CIDR/wildcard bypass when proxyOrigin == "") and strict cross-origin auth stripping.
func NewHTTPClient(proxyOrigin string, timeout time.Duration) (*HTTPClient, error) {
	return newHTTPClientWithDeps(proxyOrigin, timeout, nil, defaultSystemProxyDeps())
}

// NewHTTPClientWithTransport builds an HTTPClient using a caller-supplied RoundTripper.
func NewHTTPClientWithTransport(proxyOrigin string, timeout time.Duration, rt http.RoundTripper) (*HTTPClient, error) {
	return newHTTPClientWithDeps(proxyOrigin, timeout, rt, defaultSystemProxyDeps())
}

func buildHTTPClient(timeout time.Duration, proxyFunc func(*http.Request) (*url.URL, error), customRT http.RoundTripper) *HTTPClient {
	rt := customRT
	if rt == nil {
		dialTimeout := min(timeout, 30*time.Second)
		dialer := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
		rt = &http.Transport{
			Proxy: proxyFunc, DialContext: dialer.DialContext, ForceAttemptHTTP2: true,
			MaxIdleConns: 32, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second,
			TLSHandshakeTimeout: dialTimeout, ExpectContinueTimeout: time.Second, ResponseHeaderTimeout: timeout,
		}
	} else if proxyFunc != nil {
		if tr, ok := customRT.(*http.Transport); ok {
			cloned := tr.Clone()
			cloned.Proxy = proxyFunc
			rt = cloned
		}
	}
	hc := &HTTPClient{transport: rt, timeout: timeout, proxyFunc: proxyFunc}
	hc.client = &http.Client{Transport: rt, CheckRedirect: hc.checkRedirect}
	return hc
}

func newHTTPClientWithDeps(
	proxyOrigin string, timeout time.Duration, customRT http.RoundTripper, deps systemProxyResolverDeps,
) (*HTTPClient, error) {
	if timeout <= 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	var proxyFunc func(*http.Request) (*url.URL, error)
	if proxyOrigin != "" {
		validated, err := ValidateProxyOrigin(proxyOrigin)
		if err != nil {
			return nil, err
		}
		parsedProxy, err := url.Parse(validated)
		if err != nil {
			return nil, invalidProxyOriginErr()
		}
		proxyFunc = http.ProxyURL(parsedProxy)
	} else if customRT == nil {
		if detected, matcher := resolveSystemProxyWithDeps(deps); detected != "" {
			if parsedProxy, err := url.Parse(detected); err == nil {
				proxyFunc = func(req *http.Request) (*url.URL, error) {
					if req != nil && matcher.matchesURL(req.URL) {
						return nil, nil
					}
					return parsedProxy, nil
				}
			}
		}
	}
	return buildHTTPClient(timeout, proxyFunc, customRT), nil
}

type authOriginCtxKey struct{}

func (c *HTTPClient) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= maxHTTPRedirects {
		return errors.New("stopped after 20 redirects")
	}
	allowed := OriginOfURL(via[0].URL)
	if v, ok := req.Context().Value(authOriginCtxKey{}).(URLOrigin); ok && v.Host != "" {
		allowed = v
	}
	if OriginOfURL(req.URL) != allowed {
		deleteAuthorizationHeader(req.Header)
	}
	return nil
}

// CloseIdleConnections closes any idle pooled connections held by the underlying transport.
func (c *HTTPClient) CloseIdleConnections() {
	if c != nil {
		if tr, ok := c.transport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
	}
}

// Do executes req with strict cross-origin Authorization stripping and per-read idle timeout.
func (c *HTTPClient) Do(req *http.Request) (*http.Response, error) {
	return c.DoWithAuthOrigin(req, nil)
}

// DoWithAuthOrigin executes req, stripping Authorization unless req (or any redirect target) matches allowedOrigin.
func (c *HTTPClient) DoWithAuthOrigin(req *http.Request, allowedOrigin *URLOrigin) (*http.Response, error) {
	ctx := req.Context()
	if allowedOrigin != nil {
		ctx = context.WithValue(ctx, authOriginCtxKey{}, *allowedOrigin)
	}
	reqCtx, cancel := context.WithCancel(ctx)
	var timedOut atomic.Bool
	timer := time.AfterFunc(c.timeout, func() { timedOut.Store(true); cancel() })
	cloned := req.Clone(reqCtx)
	if allowedOrigin != nil && OriginOfURL(cloned.URL) != *allowedOrigin {
		deleteAuthorizationHeader(cloned.Header)
	}
	resp, err := c.client.Do(cloned)
	if err != nil {
		timer.Stop()
		cancel()
		if timedOut.Load() {
			return nil, context.DeadlineExceeded
		}
		return nil, err
	}
	resetInterval := min(idleTimerResetInterval, c.timeout/4)
	timer.Reset(c.timeout)
	resp.Body = &idleTimeoutBody{
		rc: resp.Body, timeout: c.timeout, resetInterval: resetInterval,
		timer: timer, lastReset: time.Now(), cancel: cancel, timedOut: &timedOut,
	}
	return resp, nil
}

// ProxyForURL returns the resolved proxy URL that this client uses for targetURL, or nil if direct.
func (c *HTTPClient) ProxyForURL(targetURL string) (*url.URL, error) {
	if c == nil || c.proxyFunc == nil {
		return nil, nil
	}
	u, err := url.Parse(targetURL)
	if err != nil {
		return nil, err
	}
	return c.proxyFunc(&http.Request{URL: u})
}

type idleTimeoutBody struct {
	rc            io.ReadCloser
	timeout       time.Duration
	resetInterval time.Duration
	timer         *time.Timer
	lastReset     time.Time
	cancel        context.CancelFunc
	timedOut      *atomic.Bool
	closeMu       sync.Mutex
	closed        bool
}

func (b *idleTimeoutBody) maybeReset() {
	if b.resetInterval <= 0 {
		b.timer.Reset(b.timeout)
		return
	}
	if now := time.Now(); now.Sub(b.lastReset) >= b.resetInterval {
		b.timer.Reset(b.timeout)
		b.lastReset = now
	}
}

func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	b.maybeReset()
	n, err := b.rc.Read(p)
	if n > 0 {
		b.maybeReset()
	}
	if err != nil && b.timedOut.Load() {
		return n, context.DeadlineExceeded
	}
	return n, err
}

func (b *idleTimeoutBody) Close() error {
	b.closeMu.Lock()
	already := b.closed
	b.closed = true
	b.closeMu.Unlock()
	if already {
		return nil
	}
	b.timer.Stop()
	err := b.rc.Close()
	b.cancel()
	return err
}
func cloneHeaderWith(base http.Header, extra map[string]string) http.Header {
	h := make(http.Header, len(base)+len(extra))
	for k, vals := range base {
		h[k] = append([]string(nil), vals...)
	}
	for k, v := range extra {
		h.Set(k, v)
	}
	return h
}
func isRetryableHTTPStatus(status int) bool {
	return status == 408 || status == 429 || (status >= 500 && status <= 504 && status != 501)
}
func retryBackoff(ctx context.Context, attempt int) bool {
	t := time.NewTimer(min(250*time.Millisecond<<(attempt-1), time.Second))
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
func parseExactContentLength(h http.Header) (int64, bool) {
	if text := strings.TrimSpace(h.Get("Content-Length")); isAllDigits(text) {
		v, err := strconv.ParseInt(text, 10, 64)
		return v, err == nil && v >= 0
	}
	return 0, false
}
func parseContentLength(h http.Header) *int64 {
	if v, ok := parseExactContentLength(h); ok && v > 0 {
		return &v
	}
	return nil
}

func parseBoundedContentRange(h http.Header, expectedStart int64, maxEnd *int64) (bool, int64, *int64) {
	m := contentRangeRE.FindStringSubmatch(strings.TrimSpace(h.Get("Content-Range")))
	if len(m) != 4 {
		return false, 0, nil
	}
	start, err1 := strconv.ParseInt(m[1], 10, 64)
	end, err2 := strconv.ParseInt(m[2], 10, 64)
	if err1 != nil || err2 != nil || start != expectedStart || end < start || (maxEnd != nil && end > *maxEnd) {
		return false, 0, nil
	}
	if m[3] == "*" {
		return true, end, nil
	}
	tVal, err := strconv.ParseInt(m[3], 10, 64)
	if err != nil || tVal <= end {
		return false, 0, nil
	}
	return true, end, &tVal
}

func parseUnsatisfiedRangeTotal(h http.Header) *int64 {
	if m := unsatisfiedRangeRE.FindStringSubmatch(strings.TrimSpace(h.Get("Content-Range"))); len(m) == 2 {
		if total, err := strconv.ParseInt(m[1], 10, 64); err == nil && total > 0 {
			return &total
		}
	}
	return nil
}

func ensureAllowedContentEncoding(h http.Header, allowed []string, incompleteReason string) error {
	enc := firstNonEmpty(strings.ToLower(strings.TrimSpace(h.Get("Content-Encoding"))), "identity")
	if len(allowed) == 0 {
		allowed = []string{"identity"}
	}
	for _, a := range allowed {
		if strings.EqualFold(strings.TrimSpace(a), enc) {
			return nil
		}
	}
	return dlErr(incompleteReason, "download_open", "unexpected_content_encoding")
}
