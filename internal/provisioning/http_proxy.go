package provisioning

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	maxHTTPRedirects       = 20
	idleTimerResetInterval = 250 * time.Millisecond
	proxyProbeTimeout      = 150 * time.Millisecond
)

var (
	contentRangeRE     = regexp.MustCompile(`(?i)^bytes\s+(\d+)-(\d+)/(\d+|\*)$`)
	unsatisfiedRangeRE = regexp.MustCompile(`(?i)^bytes\s+\*/(\d+)$`)
	envProxyKeys       = []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"}
	proxyGetenvFn      = os.Getenv
	osProxyReaderFn    = readOSProxyConfig
	proxyReachableFn   = isProxyReachable
)

type URLOrigin struct {
	Scheme, Host string
	Port         int
}

func invalidProxyOriginErr() *PreparationError {
	return NewPrepError("invalid_proxy_origin", 2, FailureDetails("proxy", "invalid_proxy_origin"))
}

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func isCleanASCIIURLText(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < 33 || s[i] >= 127 {
			return false
		}
	}
	return true
}

func parsePortSpec(s string) (int, bool) {
	p, err := strconv.Atoi(s)
	if err != nil || p < 1 || p > 65535 {
		return 0, false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	return p, true
}

func ValidateProxyOrigin(raw string) (string, error) {
	if !isCleanASCIIURLText(raw) || strings.ContainsAny(raw, "?#") {
		return "", invalidProxyOriginErr()
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", invalidProxyOriginErr()
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	if (scheme != "http" && scheme != "https") || host == "" || u.User != nil || u.Host == "" ||
		strings.Contains(u.Host, "@") || strings.HasSuffix(u.Host, ":") || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", invalidProxyOriginErr()
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if p := u.Port(); p != "" {
		port, ok := parsePortSpec(p)
		if !ok {
			return "", invalidProxyOriginErr()
		}
		return scheme + "://" + host + ":" + strconv.Itoa(port), nil
	}
	return scheme + "://" + host, nil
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
	if u, err := url.Parse(rawURL); err == nil {
		return OriginOfURL(u)
	}
	return URLOrigin{}
}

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

func newDirectHTTPClient(timeout time.Duration) (*HTTPClient, error) {
	if timeout <= 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	return buildHTTPClient(timeout, nil, nil), nil
}

func newHTTPClient(proxyOrigin string, timeout time.Duration) (*HTTPClient, error) {
	return NewHTTPClientWithTransport(proxyOrigin, timeout, nil)
}

func NewHTTPClientWithTransport(proxyOrigin string, timeout time.Duration, customRT http.RoundTripper) (*HTTPClient, error) {
	if timeout <= 0 {
		return nil, NewPrepError("invalid_input", 2, nil)
	}
	var proxyFunc func(*http.Request) (*url.URL, error)
	if proxyOrigin != "" {
		v, err := ValidateProxyOrigin(proxyOrigin)
		if err != nil {
			return nil, err
		}
		u, err := url.Parse(v)
		if err != nil {
			return nil, invalidProxyOriginErr()
		}
		proxyFunc = http.ProxyURL(u)
	} else if customRT == nil {
		if detected, matcher := resolveSystemProxy(); detected != "" {
			if parsed, err := url.Parse(detected); err == nil {
				proxyFunc = func(req *http.Request) (*url.URL, error) {
					if req != nil && matcher.matchesURL(req.URL) {
						return nil, nil
					}
					return parsed, nil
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
		rt = &http.Transport{
			Proxy: proxyFunc, DialContext: (&net.Dialer{Timeout: d, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2: true, MaxIdleConns: 32, MaxIdleConnsPerHost: 16, IdleConnTimeout: 90 * time.Second,
			TLSHandshakeTimeout: d, ExpectContinueTimeout: time.Second, ResponseHeaderTimeout: timeout,
		}
	} else if tr, ok := customRT.(*http.Transport); ok && proxyFunc != nil {
		c := tr.Clone()
		c.Proxy = proxyFunc
		rt = c
	}
	hc := &HTTPClient{transport: rt, timeout: timeout, proxyFunc: proxyFunc}
	hc.client = &http.Client{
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
	}
	return hc
}

type authOriginCtxKey struct{}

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

type idleTimeoutBody struct {
	rc                     io.ReadCloser
	timeout, resetInterval time.Duration
	timer                  *time.Timer
	lastReset              time.Time
	cancel                 context.CancelFunc
	timedOut               *atomic.Bool
	closeOnce              sync.Once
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
	if err != nil && b.timedOut.Load() {
		return n, context.DeadlineExceeded
	}
	return n, err
}

func (b *idleTimeoutBody) Close() error {
	var err error
	b.closeOnce.Do(func() { b.timer.Stop(); err = b.rc.Close(); b.cancel() })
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
	if t == "" || strings.ContainsAny(t, "+-") {
		return 0, false
	}
	v, err := strconv.ParseInt(t, 10, 64)
	return v, err == nil && v >= 0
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
	start, e1 := strconv.ParseInt(m[1], 10, 64)
	end, e2 := strconv.ParseInt(m[2], 10, 64)
	if e1 != nil || e2 != nil || start != expectedStart || end < start || (maxEnd != nil && end > *maxEnd) {
		return false, 0, nil
	}
	if m[3] == "*" {
		return true, end, nil
	}
	if t, err := strconv.ParseInt(m[3], 10, 64); err == nil && t > end {
		return true, end, &t
	}
	return false, 0, nil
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

func normalizeCandidateProxyOrigin(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	if !strings.Contains(t, "://") {
		t = "http://" + t
	}
	v, _ := ValidateProxyOrigin(strings.TrimRight(t, "/"))
	return v
}

func parseWindowsProxyServer(raw string) string {
	byProto, bare := map[string]string{}, ""
	for part := range strings.SplitSeq(strings.TrimSpace(raw), ";") {
		e := strings.TrimSpace(part)
		if e == "" {
			continue
		}
		if eq, sc := strings.IndexByte(e, '='), strings.Index(e, "://"); eq > 0 && (sc == -1 || eq < sc) {
			if p, v := strings.ToLower(strings.TrimSpace(e[:eq])), strings.TrimSpace(e[eq+1:]); p != "" && v != "" && byProto[p] == "" {
				byProto[p] = v
			}
		} else if bare == "" {
			bare = e
		}
	}
	return normalizeCandidateProxyOrigin(firstNonEmpty(byProto["https"], firstNonEmpty(byProto["http"], bare)))
}

func parseDarwinScutilProxy(raw string) (string, []string) {
	fields, bypass, depth, exDepth := map[string]string{}, []string(nil), 0, 0
	for line := range strings.SplitSeq(raw, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "}") {
			if depth == exDepth {
				exDepth = 0
			}
			depth = max(0, depth-1)
			continue
		}
		if k, v, ok := strings.Cut(t, ":"); ok {
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if strings.HasSuffix(t, "{") && depth == 1 && k == "ExceptionsList" {
				exDepth = depth + 1
			} else if depth == 1 && k != "" && v != "" {
				fields[k] = v
			} else if exDepth > 0 && depth == exDepth && v != "" {
				bypass = append(bypass, v)
			}
		}
		if strings.HasSuffix(t, "{") {
			depth++
		}
	}
	fmtHP := func(h, p string) string {
		h, p = strings.TrimSpace(h), strings.TrimSpace(p)
		if h == "" || strings.Contains(h, "://") {
			return normalizeCandidateProxyOrigin(h)
		}
		b := strings.Trim(h, "[]")
		if strings.Contains(b, ":") {
			b = "[" + b + "]"
		}
		if p != "" && p != "0" {
			b += ":" + p
		}
		return normalizeCandidateProxyOrigin(b)
	}
	origin := ""
	if fields["HTTPSEnable"] == "1" {
		origin = fmtHP(fields["HTTPSProxy"], fields["HTTPSPort"])
	}
	if origin == "" && fields["HTTPEnable"] == "1" {
		origin = fmtHP(fields["HTTPProxy"], fields["HTTPPort"])
	}
	if origin == "" {
		return "", nil
	}
	return origin, bypass
}

func splitNonEmpty(raw, sep string) []string {
	var out []string
	for item := range strings.SplitSeq(raw, sep) {
		if t := strings.TrimSpace(item); t != "" {
			out = append(out, t)
		}
	}
	return out
}

func isProxyReachable(proxyOrigin string) bool {
	u, err := url.Parse(proxyOrigin)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if host != "127.0.0.1" && host != "localhost" && host != "::1" {
		return true
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort(host, strconv.Itoa(effectivePortOfURL(u))), proxyProbeTimeout)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

type hostRule struct {
	host                 string
	subdomain, bareOrSub bool
	port                 int
}

type proxyBypassMatcher struct {
	bypassAll bool
	rules     []hostRule
	networks  []netip.Prefix
	prefixes  []string
}

func (m *proxyBypassMatcher) addTokens(tokens []string, exactBareHost bool) {
	for _, raw := range tokens {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		if tok == "*" {
			m.bypassAll = true
			return
		}
		low := strings.ToLower(tok)
		switch {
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
				if p, ok := parsePortSpec(pStr); !ok || strings.Contains(h, "%") {
					continue
				} else {
					hostPart, port = h, p
				}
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
			} else if strings.HasPrefix(hostPart, "*.") && len(hostPart) > 2 && !strings.Contains(hostPart[2:], "*") {
				m.rules = append(m.rules, hostRule{host: hostPart[2:], subdomain: true, port: port})
			} else if strings.HasPrefix(hostPart, ".") && len(hostPart) > 1 && !strings.HasPrefix(hostPart[1:], ".") && !strings.Contains(hostPart, "*") {
				m.rules = append(m.rules, hostRule{host: hostPart[1:], subdomain: true, port: port})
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
	if m.bypassAll {
		return true
	}
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	if host == "" {
		return false
	}
	for _, pfx := range m.prefixes {
		if strings.HasPrefix(host, pfx) {
			return true
		}
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		host = addr.String()
		for _, netw := range m.networks {
			if netw.Contains(addr) {
				return true
			}
		}
	}
	port := effectivePortOfURL(u)
	for _, r := range m.rules {
		if (r.port == 0 || r.port == port) &&
			((r.subdomain && strings.HasSuffix(host, "."+r.host)) ||
				(r.bareOrSub && (host == r.host || strings.HasSuffix(host, "."+r.host))) ||
				(!r.subdomain && !r.bareOrSub && host == r.host)) {
			return true
		}
	}
	return false
}

func resolveSystemProxy() (string, *proxyBypassMatcher) {
	if v := strings.ToLower(strings.TrimSpace(proxyGetenvFn("INFERYARD_NO_SYSTEM_PROXY"))); v == "1" || v == "true" || v == "yes" {
		return "", &proxyBypassMatcher{}
	}
	m := &proxyBypassMatcher{}
	m.addTokens(splitNonEmpty(firstNonEmpty(proxyGetenvFn("NO_PROXY"), proxyGetenvFn("no_proxy")), ","), false)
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
		m.addTokens(osBypass, exactBare)
		if !m.bypassAll {
			return osOrigin, m
		}
	}
	return "", &proxyBypassMatcher{}
}

func resolveEffectiveProxy(proxyOrigin, targetURL string) (string, error) {
	if proxyOrigin != "" {
		return ValidateProxyOrigin(proxyOrigin)
	}
	detected, matcher := resolveSystemProxy()
	if detected != "" && targetURL != "" {
		if u, err := url.Parse(targetURL); err == nil && matcher.matchesURL(u) {
			return "", nil
		}
	}
	return detected, nil
}

func stripSubprocessProxyEnv(env []string) []string {
	out := make([]string, 0, len(env)+4)
	for _, e := range env {
		if k, _, ok := strings.Cut(e, "="); ok {
			if l := strings.ToLower(k); l == "http_proxy" || l == "https_proxy" || l == "all_proxy" {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

func applySubprocessProxyEnv(env []string, proxyOrigin, targetURL string) ([]string, error) {
	effective, err := resolveEffectiveProxy(proxyOrigin, targetURL)
	if err != nil {
		return nil, err
	}
	out := stripSubprocessProxyEnv(env)
	if effective != "" {
		out = append(out, "HTTPS_PROXY="+effective, "HTTP_PROXY="+effective, "https_proxy="+effective, "http_proxy="+effective)
	}
	return out, nil
}

const (
	HFImplicitTokenDisableKey   = "HF_HUB_DISABLE_IMPLICIT_TOKEN"
	HFMirrorProbeActive         = "active"
	HFMirrorProbeUnreachable    = "unreachable"
	DefaultHFMirrorProbePath    = "/api/models/unsloth/SmolLM2-135M-Instruct-GGUF/revision/main"
	defaultHFMirrorProbeTimeout = 8 * time.Second
)

var (
	officialHFEndpoint     = DefaultHFEndpoint
	mirrorFallbackHost     = HFMirrorHost
	hfCredentialEnvKeys    = []string{"HF_TOKEN", "HUGGING_FACE_HUB_TOKEN", "HF_HUB_TOKEN", "HF_TOKEN_PATH"}
	mirrorFallbackCauseSet = map[string]bool{
		"network_timeout": true, "connection_error": true, "rate_limited": true,
		"upstream_http_error": true, "not_found": true, "auth_required": true,
	}
)

type HFMirrorProbeOptions struct {
	Endpoint, ProbePath string
	Timeout             time.Duration
	Client              *HTTPClient
}

type HFMirrorProbeResult struct {
	Endpoint   string `json:"endpoint"`
	Status     string `json:"status"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Cause      string `json:"cause,omitempty"`
}

func endpointHostname(raw string) string {
	if u, err := url.Parse(strings.TrimSpace(raw)); err == nil {
		return strings.ToLower(u.Hostname())
	}
	return ""
}

func isHFOriginHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "huggingface.co" || strings.HasSuffix(h, ".huggingface.co") || h == "hf.co" || strings.HasSuffix(h, ".hf.co")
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
	for k := range env {
		if strings.EqualFold(k, HFImplicitTokenDisableKey) {
			disableKey = k
			continue
		}
		for _, key := range hfCredentialEnvKeys {
			if strings.EqualFold(k, key) {
				delete(env, k)
				break
			}
		}
	}
	env[disableKey] = "1"
}

func tokenForPlatform(platform, token, hfEndpoint string) string {
	if token == "" || platform != "huggingface" {
		return token
	}
	ep := effectiveHFEndpoint(hfEndpoint)
	if h := endpointHostname(ep); h == "" || isHFOriginHost(h) || OriginOf(ep) == OriginOf(officialHFEndpoint) {
		return token
	}
	return ""
}

func newHTTPClientForHF(proxyOrigin, hfEndpoint string, isHF bool, timeout time.Duration) (*HTTPClient, error) {
	if isHF && isHFMirrorEndpoint(hfEndpoint) {
		return newDirectHTTPClient(timeout)
	}
	return newHTTPClient(proxyOrigin, timeout)
}

func sourceURLIsHuggingFace(sourceURL, hfEndpoint string) bool {
	u, err := url.Parse(strings.TrimSpace(sourceURL))
	return err == nil && u.Host != "" && platformForHostWithEndpoint(u.Host, hfEndpoint) == "huggingface"
}

type downloadOriginError struct {
	originURL string
	err       error
}

func (e *downloadOriginError) Error() string { return e.err.Error() }
func (e *downloadOriginError) Unwrap() error { return e.err }

func wrapDownloadOriginError(originURL string, err error) error {
	if err == nil {
		return nil
	}
	if _, ok := errors.AsType[*downloadOriginError](err); ok {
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
	h := endpointHostname(sourceURL)
	if !fromHF || endpointHostname(effectiveHFEndpoint(opts.HFEndpoint)) != strings.ToLower(strings.TrimSpace(mirrorFallbackHost)) || !(isHFOriginHost(h) || h == HFMirrorHost) {
		return "", false
	}
	if oe, ok := errors.AsType[*downloadOriginError](err); ok {
		if got, want := OriginOf(oe.originURL), OriginOf(effectiveHFEndpoint(opts.HFEndpoint)); got.Host == "" || got != want {
			return "", false
		}
	}
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || (ctx != nil && ctx.Err() != nil) {
		return "", false
	}
	if prep, ok := errors.AsType[*PreparationError](err); ok && prep.Details != nil {
		cause, _ := prep.Details["failure_cause"].(string)
		return cause, mirrorFallbackCauseSet[cause]
	}
	return "", false
}

func ProbeHFMirror(ctx context.Context, opts HFMirrorProbeOptions) HFMirrorProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	endpoint := normalizeHFEndpoint(firstNonEmpty(strings.TrimSpace(opts.Endpoint), "https://"+HFMirrorHost))
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultHFMirrorProbeTimeout
	}
	probePath := firstNonEmpty(strings.TrimSpace(opts.ProbePath), DefaultHFMirrorProbePath)
	if !strings.HasPrefix(probePath, "/") {
		probePath = "/" + probePath
	}
	hc := opts.Client
	if hc == nil {
		var err error
		if hc, err = newDirectHTTPClient(timeout); err != nil {
			return HFMirrorProbeResult{Endpoint: endpoint, Status: HFMirrorProbeUnreachable, Cause: classifyNetError(err)}
		}
		defer hc.CloseIdleConnections()
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint+probePath, nil)
	if err != nil {
		return HFMirrorProbeResult{Endpoint: endpoint, Status: HFMirrorProbeUnreachable, Cause: classifyNetError(err)}
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return HFMirrorProbeResult{Endpoint: endpoint, Status: HFMirrorProbeUnreachable, Cause: classifyNetError(err)}
	}
	defer func() { _, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096)); _ = resp.Body.Close() }()
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html") || strings.HasPrefix(strings.TrimSpace(string(snippet)), "<") {
			return HFMirrorProbeResult{Endpoint: endpoint, Status: HFMirrorProbeUnreachable, HTTPStatus: resp.StatusCode, Cause: "unexpected_content"}
		}
		return HFMirrorProbeResult{Endpoint: endpoint, Status: HFMirrorProbeActive, HTTPStatus: resp.StatusCode}
	}
	return HFMirrorProbeResult{Endpoint: endpoint, Status: HFMirrorProbeUnreachable, HTTPStatus: resp.StatusCode, Cause: classifyHTTPStatus(resp.StatusCode)}
}

type PreparationError struct {
	Reason  string
	Code    int
	Details map[string]any
	Err     error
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
	if code == 0 {
		code = 2
	}
	return &PreparationError{Reason: reason, Code: code, Details: details}
}

func FailureDetails(stage, cause string) map[string]any {
	return map[string]any{"failure_stage": stage, "failure_cause": cause}
}

func classifyHTTPStatus(code int) string {
	return firstNonEmpty(map[int]string{401: "auth_required", 403: "auth_required", 404: "not_found", 429: "rate_limited"}[code], "upstream_http_error")
}

func isContextCanceled(ctx context.Context, err error) bool {
	return errors.Is(err, context.Canceled) || (ctx != nil && errors.Is(ctx.Err(), context.Canceled))
}

func classifyNetError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "network_timeout"
	}
	if netErr, ok := errors.AsType[net.Error](err); ok {
		if netErr.Timeout() {
			return "network_timeout"
		}
		return "connection_error"
	}
	if _, ok := errors.AsType[*net.OpError](err); ok {
		return "connection_error"
	}
	return "transfer_error"
}

func classifyOSError(err error) string {
	switch {
	case errors.Is(err, syscall.ENOSPC):
		return "disk_full"
	case errors.Is(err, os.ErrPermission), errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return "permission_denied"
	default:
		return "io_error"
	}
}

type PlatformPair struct{ System, Arch string }

func NativePlatform() PlatformPair {
	sys := firstNonEmpty(map[string]string{"darwin": "Darwin", "linux": "Linux", "windows": "Windows"}[runtime.GOOS], runtime.GOOS)
	arch := runtime.GOARCH
	if arch == "amd64" {
		arch = "x64"
	}
	return PlatformPair{sys, arch}
}

func RequirePlatform(allowed ...PlatformPair) (PlatformPair, error) {
	cur := NativePlatform()
	for _, item := range allowed {
		if cur == item {
			return cur, nil
		}
	}
	return cur, NewPrepError("unsupported_platform", 2, nil)
}
