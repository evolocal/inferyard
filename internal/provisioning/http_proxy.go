package provisioning

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	maxHTTPRedirects                              = 20
	idleTimerResetInterval, proxyProbeTimeout     = 250 * time.Millisecond, 150 * time.Millisecond
	HFImplicitTokenDisableKey                     = "HF_HUB_DISABLE_IMPLICIT_TOKEN"
	HFMirrorProbeActive, HFMirrorProbeUnreachable = "active", "unreachable"
	DefaultHFMirrorProbePath                      = "/api/models/unsloth/SmolLM2-135M-Instruct-GGUF/revision/main"
	defaultHFMirrorProbeTimeout                   = 8 * time.Second
	maxHFMirrorProbeBodyBytes                     = 4 << 20
)

var (
	contentRangeRE, unsatisfiedRangeRE     = regexp.MustCompile(`(?i)^bytes\s+(\d+)-(\d+)/(\d+|\*)$`), regexp.MustCompile(`(?i)^bytes\s+\*/(\d+)$`)
	envProxyKeys                           = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}
	hfCredentialEnvKeys                    = []string{"HF_TOKEN", "HUGGING_FACE_HUB_TOKEN", "HF_HUB_TOKEN", "HF_TOKEN_PATH"}
	mirrorFallbackCauseSet                 = stringSet("network_timeout", "connection_error", "rate_limited", "upstream_http_error", "not_found", "auth_required")
	proxyGetenvFn, osProxyReaderFn         = os.Getenv, readOSProxyConfig
	proxyReachableFn                       = isProxyReachable
	officialHFEndpoint, mirrorFallbackHost = DefaultHFEndpoint, HFMirrorHost
)

type (
	URLOrigin struct {
		Scheme, Host string
		Port         int
	}
	HTTPClient struct {
		client    *http.Client
		transport http.RoundTripper
		timeout   time.Duration
		proxyFunc func(*http.Request) (*url.URL, error)
	}
	authOriginCtxKey struct{}
	hostRule         struct {
		host                 string
		subdomain, bareOrSub bool
		port                 int
	}
	proxyBypassMatcher struct {
		bypassAll bool
		rules     []hostRule
		networks  []netip.Prefix
		prefixes  []string
	}
	HFMirrorProbeOptions struct {
		Endpoint, ProbePath string
		Timeout             time.Duration
		Client              *HTTPClient
	}
	HFMirrorProbeResult struct {
		Endpoint   string `json:"endpoint"`
		Status     string `json:"status"`
		HTTPStatus int    `json:"http_status,omitempty"`
		Cause      string `json:"cause,omitempty"`
	}
	PreparationError struct {
		Reason  string
		Code    int
		Details map[string]any
		Err     error
	}
	PlatformPair    struct{ System, Arch string }
	idleTimeoutBody struct {
		rc                     io.ReadCloser
		timeout, resetInterval time.Duration
		timer                  *time.Timer
		lastReset              time.Time
		cancel                 context.CancelFunc
		timedOut               *atomic.Bool
		closeOnce              sync.Once
	}
	downloadOriginError struct {
		originURL string
		err       error
	}
)

func stringSet(keys ...string) map[string]bool {
	m := make(map[string]bool, len(keys))
	for _, k := range keys {
		m[k] = true
	}
	return m
}
func setIf(m map[string]any, cond bool, k string, v any) {
	if cond {
		m[k] = v
	}
}
func appendIf[T any](s []T, cond bool, v ...T) []T {
	if cond {
		return append(s, v...)
	}
	return s
}
func pick[T any](cond bool, a, b T) T {
	if cond {
		return a
	}
	return b
}
func tryDo(ep *error, fn func() error) {
	if *ep == nil {
		*ep = fn()
	}
}
func tryGet[T any](ep *error, fn func() (T, error)) (v T) {
	if *ep == nil {
		v, *ep = fn()
	}
	return v
}
func tryGet2[A, B any](ep *error, fn func() (A, B, error)) (a A, b B) {
	if *ep == nil {
		a, b, *ep = fn()
	}
	return a, b
}
func tryGet3[A, B, C any](ep *error, fn func() (A, B, C, error)) (a A, b B, c C) {
	if *ep == nil {
		a, b, c, *ep = fn()
	}
	return a, b, c
}
func failIf(ep *error, cond bool, reason string) {
	if *ep == nil && cond {
		*ep = prepErr(reason)
	}
}
func errIf(cond bool, reason string) error {
	if cond {
		return prepErr(reason)
	}
	return nil
}
func err4If(cond bool, reason string) error {
	if cond {
		return prepErr4(reason)
	}
	return nil
}
func wrapDiskErr(err error) error {
	if err == nil {
		return nil
	}
	return diskErr(err)
}
func prepErr(reason string) *PreparationError   { return NewPrepError(reason, 2, nil) }
func prepErr4(reason string) *PreparationError  { return NewPrepError(reason, 4, nil) }
func isPrepErr(err error) bool                  { _, ok := errors.AsType[*PreparationError](err); return ok }
func strVal(m map[string]any, k string) string  { s, _ := m[k].(string); return s }
func trimVal(m map[string]any, k string) string { return strings.TrimSpace(strVal(m, k)) }
func normLower(s string) string                 { return strings.ToLower(strings.TrimSpace(s)) }
func isLoopbackHost(h string) bool              { return h == "127.0.0.1" || h == "localhost" || h == "::1" }
func formatHostPort(h, p string) string {
	return pick(strings.Contains(h, ":"), "["+h+"]", h) + pick(p != "", ":"+p, "")
}
func setNonEmpty(m map[string]any, k, v string) { setIf(m, v != "", k, v) }
func invalidProxyOriginErr() *PreparationError {
	return dlErr("invalid_proxy_origin", "proxy", "invalid_proxy_origin")
}
func isCleanASCIIURLText(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return r < 33 || r >= 127 })
}
func hasBadPathSegs(p string) bool {
	return slices.ContainsFunc(strings.Split(p, "/"), func(s string) bool { return s == "" || s == "." || s == ".." })
}
func parsePortSpec(s string) (int, bool) {
	if s == "" || strings.ContainsFunc(s, func(r rune) bool { return r < '0' || r > '9' }) {
		return 0, false
	}
	p, err := strconv.Atoi(s)
	return p, err == nil && p >= 1 && p <= 65535
}
func tailLog(raw string, maxLen int) string {
	clean := sanitizePolystrataLogLine(strings.TrimSpace(raw))
	return clean[max(0, len(clean)-maxLen):]
}
func chmodPosix(p string, mode os.FileMode) {
	if runtime.GOOS != "windows" {
		_ = os.Chmod(p, mode)
	}
}
func stageErr(reason, stage, cause, detail, logPath string, code int, extra map[string]any) *PreparationError {
	d := FailureDetails(stage, cmp.Or(cause, reason))
	maps.Copy(d, extra)
	setNonEmpty(d, "detail", detail)
	setNonEmpty(d, "log_path", logPath)
	return NewPrepError(reason, code, d)
}
func resolveTimeoutProxy(proxyOrigin string, timeout, def time.Duration, badReason string) (time.Duration, error) {
	if proxyOrigin != "" {
		if _, err := ValidateProxyOrigin(proxyOrigin); err != nil {
			return 0, err
		}
	}
	return cmp.Or(timeout, def), errIf(timeout < 0, badReason)
}
func acquireHTTPClient(existing *HTTPClient, proxyOrigin, hfEndpoint string, isHF bool, timeout time.Duration) (*HTTPClient, func(), error) {
	if existing != nil {
		return existing, func() {}, nil
	}
	c, err := newHTTPClientForHF(proxyOrigin, hfEndpoint, isHF, timeout)
	if err != nil {
		return nil, func() {}, err
	}
	return c, c.CloseIdleConnections, nil
}
func ValidateProxyOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if !isCleanASCIIURLText(raw) || strings.ContainsAny(raw, "?#") || err != nil {
		return "", invalidProxyOriginErr()
	}
	scheme, host, portStr := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), u.Port()
	port, portOK := parsePortSpec(portStr)
	if (scheme != "http" && scheme != "https") || host == "" || u.User != nil || u.Host == "" ||
		strings.Contains(u.Host, "@") || strings.HasSuffix(u.Host, ":") || (u.Path != "" && u.Path != "/") ||
		u.RawQuery != "" || u.Fragment != "" || (portStr != "" && !portOK) {
		return "", invalidProxyOriginErr()
	}
	return scheme + "://" + formatHostPort(host, pick(portStr != "", strconv.Itoa(port), "")), nil
}
func effectivePortOfURL(u *url.URL) int {
	if u == nil {
		return 0
	}
	if p, err := strconv.Atoi(u.Port()); err == nil && p > 0 {
		return p
	}
	return map[string]int{"http": 80, "https": 443}[strings.ToLower(u.Scheme)]
}
func OriginOfURL(u *url.URL) URLOrigin {
	if u == nil {
		return URLOrigin{}
	}
	return URLOrigin{strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), effectivePortOfURL(u)}
}
func OriginOf(rawURL string) URLOrigin {
	u, err := url.Parse(rawURL)
	return pick(err == nil, OriginOfURL(u), URLOrigin{})
}
func deleteAuthorizationHeader(h http.Header) {
	maps.DeleteFunc(h, func(k string, _ []string) bool { return strings.EqualFold(k, "Authorization") })
}
func NewHTTPClientWithTransport(proxyOrigin string, timeout time.Duration, customRT http.RoundTripper) (*HTTPClient, error) {
	if timeout <= 0 {
		return nil, prepErr("invalid_input")
	}
	var proxyFunc func(*http.Request) (*url.URL, error)
	if proxyOrigin != "" {
		v, err := ValidateProxyOrigin(proxyOrigin)
		u := tryGet(&err, func() (*url.URL, error) { return url.Parse(v) })
		if err != nil {
			return nil, pick[error](isPrepErr(err), err, invalidProxyOriginErr())
		}
		proxyFunc = http.ProxyURL(u)
	} else if customRT == nil {
		if detected, matcher := resolveSystemProxy(); detected != "" {
			if parsed, err := url.Parse(detected); err == nil {
				proxyFunc = func(req *http.Request) (*url.URL, error) {
					return pick(req != nil && matcher.matchesURL(req.URL), (*url.URL)(nil), parsed), nil
				}
			}
		}
	}
	return buildHTTPClient(timeout, proxyFunc, customRT), nil
}
func buildHTTPClient(timeout time.Duration, proxyFunc func(*http.Request) (*url.URL, error), customRT http.RoundTripper) *HTTPClient {
	rt := customRT
	if rt == nil {
		d := min(timeout, 30*time.Second)
		rt = &http.Transport{Proxy: proxyFunc, DialContext: (&net.Dialer{Timeout: d, KeepAlive: 30 * time.Second}).DialContext, ForceAttemptHTTP2: true, MaxIdleConns: 32, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: d, ExpectContinueTimeout: time.Second, ResponseHeaderTimeout: timeout}
	} else if tr, ok := customRT.(*http.Transport); ok && proxyFunc != nil {
		c := tr.Clone()
		c.Proxy, rt = proxyFunc, c
	}
	return &HTTPClient{transport: rt, timeout: timeout, proxyFunc: proxyFunc, client: &http.Client{
		Transport: rt,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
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
		},
	}}
}
func (c *HTTPClient) CloseIdleConnections() {
	if c != nil {
		if tr, ok := c.transport.(*http.Transport); ok {
			tr.CloseIdleConnections()
		}
	}
}
func (c *HTTPClient) Do(req *http.Request) (*http.Response, error) {
	return c.DoWithAuthOrigin(req, nil)
}
func (c *HTTPClient) DoWithAuthOrigin(req *http.Request, allowedOrigin *URLOrigin) (*http.Response, error) {
	ctx := req.Context()
	if allowedOrigin != nil {
		ctx = context.WithValue(ctx, authOriginCtxKey{}, *allowedOrigin)
	}
	reqCtx, cancel := context.WithCancel(ctx)
	var timedOut atomic.Bool
	timer := time.AfterFunc(c.timeout, func() {
		timedOut.Store(true)
		cancel()
	})
	cloned := req.Clone(reqCtx)
	if allowedOrigin != nil && OriginOfURL(cloned.URL) != *allowedOrigin {
		deleteAuthorizationHeader(cloned.Header)
	}
	resp, err := c.client.Do(cloned)
	if err != nil {
		timer.Stop()
		cancel()
		return nil, pick(timedOut.Load(), context.DeadlineExceeded, err)
	}
	timer.Reset(c.timeout)
	resp.Body = &idleTimeoutBody{resp.Body, c.timeout, min(idleTimerResetInterval, c.timeout/4), timer, time.Now(), cancel, &timedOut, sync.Once{}}
	return resp, nil
}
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
func (b *idleTimeoutBody) touch() {
	if now := time.Now(); b.resetInterval <= 0 || now.Sub(b.lastReset) >= b.resetInterval {
		b.timer.Reset(b.timeout)
		b.lastReset = now
	}
}
func (b *idleTimeoutBody) Read(p []byte) (int, error) {
	b.touch()
	n, err := b.rc.Read(p)
	if n > 0 {
		b.touch()
	}
	return n, pick(err != nil && b.timedOut.Load(), context.DeadlineExceeded, err)
}
func (b *idleTimeoutBody) Close() error {
	var err error
	b.closeOnce.Do(func() {
		b.timer.Stop()
		err = b.rc.Close()
		b.cancel()
	})
	return err
}
func cloneHeaderWith(base http.Header, extra map[string]string) http.Header {
	h := base.Clone()
	if h == nil {
		h = make(http.Header, len(extra))
	}
	for k, v := range extra {
		h.Set(k, v)
	}
	return h
}
func isRetryableHTTPStatus(s int) bool {
	return s == 408 || s == 429 || (s >= 500 && s <= 504 && s != 501)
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
	t := strings.TrimSpace(h.Get("Content-Length"))
	v, err := strconv.ParseInt(t, 10, 64)
	return v, t != "" && !strings.ContainsAny(t, "+-") && err == nil && v >= 0
}
func parseContentLength(h http.Header) *int64 {
	v, ok := parseExactContentLength(h)
	return pick(ok && v > 0, &v, nil)
}
func parseBoundedContentRange(h http.Header, expectedStart int64, maxEnd *int64) (bool, int64, *int64) {
	m := contentRangeRE.FindStringSubmatch(strings.TrimSpace(h.Get("Content-Range")))
	if len(m) != 4 {
		return false, 0, nil
	}
	start, e1 := strconv.ParseInt(m[1], 10, 64)
	end, e2 := strconv.ParseInt(m[2], 10, 64)
	if e1 != nil || e2 != nil || start != expectedStart || end < start || (maxEnd != nil && end > *maxEnd) {
		return false, 0, nil
	}
	if m[3] == "*" {
		return true, end, nil
	}
	t, err := strconv.ParseInt(m[3], 10, 64)
	ok := err == nil && t > end
	return ok, pick(ok, end, 0), pick(ok, &t, nil)
}
func ensureAllowedContentEncoding(h http.Header, allowed []string, incompleteReason string) error {
	enc := cmp.Or(normLower(h.Get("Content-Encoding")), "identity")
	if len(allowed) == 0 {
		allowed = []string{"identity"}
	}
	if slices.ContainsFunc(allowed, func(a string) bool { return strings.EqualFold(strings.TrimSpace(a), enc) }) {
		return nil
	}
	return dlErr(incompleteReason, "download_open", "unexpected_content_encoding")
}
func normalizeCandidateProxyOrigin(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	v, _ := ValidateProxyOrigin(strings.TrimRight(pick(strings.Contains(t, "://"), t, "http://"+t), "/"))
	return v
}
func parseWindowsProxyServer(raw string) string {
	byProto, bare := map[string]string{}, ""
	for part := range strings.SplitSeq(strings.TrimSpace(raw), ";") {
		if e := strings.TrimSpace(part); e != "" {
			if eq, sc := strings.IndexByte(e, '='), strings.Index(e, "://"); eq > 0 && (sc == -1 || eq < sc) {
				if p, v := normLower(e[:eq]), strings.TrimSpace(e[eq+1:]); p != "" && v != "" && byProto[p] == "" {
					byProto[p] = v
				}
			} else if bare == "" {
				bare = e
			}
		}
	}
	return normalizeCandidateProxyOrigin(cmp.Or(byProto["https"], byProto["http"], bare))
}
func parseDarwinScutilProxy(raw string) (string, []string) {
	fields, bypass, depth, exDepth := map[string]string{}, []string(nil), 0, 0
	for line := range strings.SplitSeq(raw, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "}") {
			exDepth, depth = pick(depth == exDepth, 0, exDepth), max(0, depth-1)
			continue
		}
		if k, v, ok := strings.Cut(t, ":"); ok {
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			switch {
			case strings.HasSuffix(t, "{") && depth == 1 && k == "ExceptionsList":
				exDepth = depth + 1
			case depth == 1 && k != "" && v != "":
				fields[k] = v
			case exDepth > 0 && depth == exDepth && v != "":
				bypass = append(bypass, v)
			}
		}
		if strings.HasSuffix(t, "{") {
			depth++
		}
	}
	fmtHP := func(h, p string) string {
		h, p = strings.TrimSpace(h), strings.TrimSpace(p)
		return normalizeCandidateProxyOrigin(pick(h == "" || strings.Contains(h, "://"), h, formatHostPort(strings.Trim(h, "[]"), pick(p != "0", p, ""))))
	}
	origin := cmp.Or(pick(fields["HTTPSEnable"] == "1", fmtHP(fields["HTTPSProxy"], fields["HTTPSPort"]), ""), pick(fields["HTTPEnable"] == "1", fmtHP(fields["HTTPProxy"], fields["HTTPPort"]), ""))
	return origin, pick(origin != "", bypass, nil)
}
func splitNonEmpty(raw, sep string) (out []string) {
	for item := range strings.SplitSeq(raw, sep) {
		t := strings.TrimSpace(item)
		out = appendIf(out, t != "", t)
	}
	return out
}
func isProxyReachable(proxyOrigin string) bool {
	u, err := url.Parse(proxyOrigin)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if !isLoopbackHost(host) {
		return true
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(effectivePortOfURL(u))), proxyProbeTimeout)
	if err == nil {
		_ = conn.Close()
	}
	return err == nil
}
func (m *proxyBypassMatcher) addTokens(tokens []string, exactBareHost bool) {
	for _, raw := range tokens {
		tok := strings.TrimSpace(raw)
		switch low := strings.ToLower(tok); {
		case tok == "":
		case tok == "*":
			m.bypassAll = true
			return
		case low == "<local>":
			m.rules = append(m.rules, hostRule{host: "localhost"}, hostRule{host: "127.0.0.1"}, hostRule{host: "::1"})
		case strings.Contains(low, "/"):
			if pfx, err := netip.ParsePrefix(low); err == nil {
				m.networks = append(m.networks, pfx)
			}
		case strings.HasSuffix(low, ".*") && !strings.Contains(low[:len(low)-1], "*"):
			m.prefixes = append(m.prefixes, low[:len(low)-1])
		case isCleanASCIIURLText(tok) && !strings.ContainsAny(tok, "/?#@"):
			hostPart, port := low, 0
			if h, pStr, err := net.SplitHostPort(low); err == nil {
				p, ok := parsePortSpec(pStr)
				if !ok || strings.Contains(h, "%") {
					continue
				}
				hostPart, port = h, p
			} else if strings.HasPrefix(low, "[") {
				if !strings.HasSuffix(low, "]") || strings.Contains(low, "%") {
					continue
				}
				hostPart = low[1 : len(low)-1]
			}
			if addr, err := netip.ParseAddr(hostPart); err == nil {
				m.rules = append(m.rules, hostRule{host: addr.String(), port: port})
			} else if hostPart == "localhost" {
				m.rules = append(m.rules, hostRule{host: hostPart, port: port})
			} else if sub := strings.TrimPrefix(strings.TrimPrefix(hostPart, "*."), "."); sub != hostPart && sub != "" && !strings.HasPrefix(sub, ".") && !strings.Contains(sub, "*") {
				m.rules = append(m.rules, hostRule{host: sub, subdomain: true, port: port})
			} else if hostPart != "" && !strings.Contains(hostPart, "*") {
				m.rules = append(m.rules, hostRule{host: hostPart, bareOrSub: !exactBareHost, port: port})
			}
		}
	}
}
func (m *proxyBypassMatcher) matchesURL(u *url.URL) bool {
	if m == nil || u == nil {
		return false
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if m.bypassAll || (host != "" && slices.ContainsFunc(m.prefixes, func(pfx string) bool { return strings.HasPrefix(host, pfx) })) {
		return true
	}
	if host == "" {
		return false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if host = addr.String(); slices.ContainsFunc(m.networks, func(n netip.Prefix) bool { return n.Contains(addr) }) {
			return true
		}
	}
	port := effectivePortOfURL(u)
	return slices.ContainsFunc(m.rules, func(r hostRule) bool {
		return (r.port == 0 || r.port == port) && ((r.subdomain && strings.HasSuffix(host, "."+r.host)) || (r.bareOrSub && (host == r.host || strings.HasSuffix(host, "."+r.host))) || (!r.subdomain && !r.bareOrSub && host == r.host))
	})
}
func resolveSystemProxy() (string, *proxyBypassMatcher) {
	if slices.Contains([]string{"1", "true", "yes"}, normLower(proxyGetenvFn("INFERYARD_NO_SYSTEM_PROXY"))) {
		return "", &proxyBypassMatcher{}
	}
	m := &proxyBypassMatcher{}
	m.addTokens(splitNonEmpty(cmp.Or(proxyGetenvFn("NO_PROXY"), proxyGetenvFn("no_proxy")), ","), false)
	if m.bypassAll {
		return "", m
	}
	for _, key := range envProxyKeys {
		if norm := normalizeCandidateProxyOrigin(proxyGetenvFn(key)); norm != "" {
			if proxyReachableFn(norm) {
				return norm, m
			}
			break
		}
	}
	if osOrigin, osBypass, exactBare := osProxyReaderFn(); osOrigin != "" && proxyReachableFn(osOrigin) {
		if m.addTokens(osBypass, exactBare); !m.bypassAll {
			return osOrigin, m
		}
	}
	return "", &proxyBypassMatcher{}
}
func stripSubprocessProxyEnv(env []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(e string) bool {
		k, _, ok := strings.Cut(e, "=")
		l := strings.ToLower(k)
		return ok && (l == "http_proxy" || l == "https_proxy" || l == "all_proxy")
	})
}
func applySubprocessProxyEnv(env []string, proxyOrigin, targetURL string) ([]string, error) {
	effective := ""
	if proxyOrigin != "" {
		var err error
		if effective, err = ValidateProxyOrigin(proxyOrigin); err != nil {
			return nil, err
		}
	} else if detected, matcher := resolveSystemProxy(); detected != "" {
		if u, err := url.Parse(targetURL); targetURL == "" || err != nil || !matcher.matchesURL(u) {
			effective = detected
		}
	}
	return appendIf(stripSubprocessProxyEnv(env), effective != "", "HTTPS_PROXY="+effective, "HTTP_PROXY="+effective, "https_proxy="+effective, "http_proxy="+effective), nil
}
func endpointHostname(raw string) string {
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil {
		return strings.ToLower(u.Hostname())
	}
	return ""
}
func isHFOriginHost(host string) bool {
	h := "." + strings.TrimSuffix(normLower(host), ".")
	return strings.HasSuffix(h, ".huggingface.co") || strings.HasSuffix(h, ".hf.co")
}
func IsHFMirrorHost(endpoint string) bool {
	h := endpointHostname(endpoint)
	return h != "" && !isHFOriginHost(h)
}
func isHFMirrorEndpoint(ep string) bool { return IsHFMirrorHost(effectiveHFEndpoint(ep)) }
func ScrubHFCredentialEnv(env map[string]string) {
	if env == nil {
		return
	}
	disableKey := HFImplicitTokenDisableKey
	maps.DeleteFunc(env, func(k, _ string) bool {
		if strings.EqualFold(k, HFImplicitTokenDisableKey) {
			disableKey = k
			return false
		}
		return slices.ContainsFunc(hfCredentialEnvKeys, func(key string) bool { return strings.EqualFold(k, key) })
	})
	env[disableKey] = "1"
}
func tokenForPlatform(platform, token, hfEndpoint string) string {
	if token == "" || platform != "huggingface" {
		return token
	}
	ep := effectiveHFEndpoint(hfEndpoint)
	h := endpointHostname(ep)
	return pick(h == "" || isHFOriginHost(h) || OriginOf(ep) == OriginOf(officialHFEndpoint), token, "")
}
func newHTTPClientForHF(proxyOrigin, hfEndpoint string, isHF bool, timeout time.Duration) (*HTTPClient, error) {
	if isHF && isHFMirrorEndpoint(hfEndpoint) {
		if timeout <= 0 {
			return nil, prepErr("invalid_input")
		}
		return buildHTTPClient(timeout, nil, nil), nil
	}
	return NewHTTPClientWithTransport(proxyOrigin, timeout, nil)
}
func sourceURLIsHuggingFace(sourceURL, hfEndpoint string) bool {
	u, err := url.Parse(strings.TrimSpace(sourceURL))
	return err == nil && u.Host != "" && platformForHostWithEndpoint(canonicalModelHost(u.Host), hfEndpoint) == "huggingface"
}
func (e *downloadOriginError) Error() string { return e.err.Error() }
func (e *downloadOriginError) Unwrap() error { return e.err }
func wrapDownloadOriginError(originURL string, err error) error {
	if _, ok := errors.AsType[*downloadOriginError](err); err == nil || ok {
		return err
	}
	return &downloadOriginError{originURL, err}
}
func unwrapDownloadOriginError(err error) error {
	if oe, ok := errors.AsType[*downloadOriginError](err); ok {
		return oe.err
	}
	return err
}
func shouldFallbackToOfficial(ctx context.Context, opts ModelAcquireOptions, sourceURL string, fromHF bool, err error) (string, bool) {
	h, effEP := endpointHostname(sourceURL), effectiveHFEndpoint(opts.HFEndpoint)
	if !fromHF || endpointHostname(effEP) != normLower(mirrorFallbackHost) || !(isHFOriginHost(h) || h == HFMirrorHost) ||
		err == nil || isModelSecurityBlockedErr(err) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || (ctx != nil && ctx.Err() != nil) {
		return "", false
	}
	if oe, ok := errors.AsType[*downloadOriginError](err); ok {
		if got := OriginOf(oe.originURL); got.Host == "" || got != OriginOf(effEP) {
			return "", false
		}
	}
	if prep, ok := errors.AsType[*PreparationError](err); ok && prep.Details != nil {
		cause := strVal(prep.Details, "failure_cause")
		return cause, mirrorFallbackCauseSet[cause]
	}
	return "", false
}
func ProbeHFMirror(ctx context.Context, opts HFMirrorProbeOptions) HFMirrorProbeResult {
	endpoint := normalizeHFEndpoint(cmp.Or(strings.TrimSpace(opts.Endpoint), "https://"+HFMirrorHost))
	timeout := pick(opts.Timeout > 0, opts.Timeout, defaultHFMirrorProbeTimeout)
	probePath := cmp.Or(strings.TrimSpace(opts.ProbePath), DefaultHFMirrorProbePath)
	probePath = pick(strings.HasPrefix(probePath, "/"), probePath, "/"+probePath)
	fail := func(code int, cause string) HFMirrorProbeResult {
		return HFMirrorProbeResult{endpoint, HFMirrorProbeUnreachable, code, cause}
	}
	hc := opts.Client
	if hc == nil {
		hc = buildHTTPClient(timeout, nil, nil)
		defer hc.CloseIdleConnections()
	}
	reqCtx, cancel := context.WithTimeout(cmp.Or(ctx, context.Background()), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint+probePath, nil)
	var resp *http.Response
	if err == nil {
		req.Header.Set("Accept", "application/json")
		resp, err = hc.Do(req)
	}
	if err != nil {
		return fail(0, classifyNetError(err))
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxHFMirrorProbeBodyBytes+1))
		if readErr != nil {
			return fail(resp.StatusCode, classifyNetError(readErr))
		}
		if len(body) > maxHFMirrorProbeBodyBytes || strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") {
			return fail(resp.StatusCode, "unexpected_content")
		}
		trimmed := bytes.TrimSpace(body)
		if len(trimmed) == 0 || (trimmed[0] != '{' && trimmed[0] != '[') || !json.Valid(trimmed) {
			return fail(resp.StatusCode, "unexpected_content")
		}
		return HFMirrorProbeResult{Endpoint: endpoint, Status: HFMirrorProbeActive, HTTPStatus: resp.StatusCode}
	}
	return fail(resp.StatusCode, classifyHTTPStatus(resp.StatusCode))
}
func (e *PreparationError) Error() string {
	switch {
	case e == nil:
		return ""
	case e.Reason != "":
		return e.Reason
	case e.Err != nil:
		return e.Err.Error()
	default:
		return fmt.Sprintf("preparation_error (code %d)", e.Code)
	}
}
func (e *PreparationError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}
func NewPrepError(reason string, code int, details map[string]any) *PreparationError {
	return &PreparationError{Reason: reason, Code: cmp.Or(code, 2), Details: details}
}
func FailureDetails(stage, cause string) map[string]any {
	return map[string]any{"failure_stage": stage, "failure_cause": cause}
}
func classifyHTTPStatus(code int) string {
	return cmp.Or(map[int]string{401: "auth_required", 403: "auth_required", 404: "not_found", 429: "rate_limited"}[code], "upstream_http_error")
}
func isContextCanceled(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled))
}
func classifyNetError(err error) string {
	netErr, isNet := errors.AsType[net.Error](err)
	if errors.Is(err, context.DeadlineExceeded) || (isNet && netErr.Timeout()) {
		return "network_timeout"
	}
	_, isOp := errors.AsType[*net.OpError](err)
	return pick(isNet || isOp, "connection_error", "transfer_error")
}
func classifyOSError(err error) string {
	switch {
	case errors.Is(err, syscall.ENOSPC):
		return "disk_full"
	case errors.Is(err, os.ErrPermission), errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return "permission_denied"
	}
	return "io_error"
}
func NativePlatform() PlatformPair {
	return PlatformPair{cmp.Or(map[string]string{"darwin": "Darwin", "linux": "Linux", "windows": "Windows"}[runtime.GOOS], runtime.GOOS), pick(runtime.GOARCH == "amd64", "x64", runtime.GOARCH)}
}
func RequirePlatform(allowed ...PlatformPair) (PlatformPair, error) {
	cur := NativePlatform()
	return cur, errIf(!slices.Contains(allowed, cur), "unsupported_platform")
}
