package adapters

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
)

// LoopbackClientOptions configures a bounded loopback-only HTTP client.
type LoopbackClientOptions struct {
	Secret       string
	Transport    http.RoundTripper
	ExtraHeaders map[string]string
	SkipResolve  bool
	LookupHost   func(ctx context.Context, host string) ([]string, error)
}

// LoopbackClient wraps an http.Client pinned to a validated loopback origin
// with env proxies disabled, redirects disabled, and optional Bearer auth.
type LoopbackClient struct {
	Origin  string
	Client  *http.Client
	Headers map[string]string
	Secret  string
}

// ResolveLoopbackOrigin validates rawURL as a loopback origin and resolves localhost once
// to a numeric loopback IP so subsequent HTTP requests cannot suffer DNS rebinding.
func ResolveLoopbackOrigin(
	rawURL string,
	lookup func(ctx context.Context, host string) ([]string, error),
) (origin, address string, port int, err error) {
	if err := engines.ValidateOfflineEndpoint(rawURL); err != nil {
		return "", "", 0, err
	}
	return resolveOrigin(rawURL, true, lookup)
}

// ServiceOrigin extracts (originalURL, address, port) for local service binding/verification.
func ServiceOrigin(
	rawURL string,
	lookup func(ctx context.Context, host string) ([]string, error),
) (origin, address string, port int, err error) {
	_, addr, p, err := resolveOrigin(rawURL, false, lookup)
	if err != nil {
		return "", "", 0, err
	}
	return rawURL, addr, p, nil
}

func resolveOrigin(
	rawURL string,
	checkLoopback bool,
	lookup func(ctx context.Context, host string) ([]string, error),
) (string, string, int, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Hostname() == "" {
		return "", "", 0, &evidence.ContractError{Field: "config.endpoint.url", Reason: "requires a loopback origin without credentials"}
	}
	port := 80
	if parsed.Scheme == "https" {
		port = 443
	}
	if ps := parsed.Port(); ps != "" {
		p, pErr := strconv.Atoi(ps)
		if pErr != nil || p < 1 || p > 65535 {
			return "", "", 0, &evidence.ContractError{Field: "config.endpoint.url", Reason: "requires a loopback origin without credentials"}
		}
		port = p
	}
	address := parsed.Hostname()
	if strings.EqualFold(address, "localhost") {
		fn := lookup
		if fn == nil {
			fn = net.DefaultResolver.LookupHost
		}
		rawAddrs, lErr := fn(context.Background(), "localhost")
		if lErr != nil || len(rawAddrs) == 0 {
			return "", "", 0, &evidence.PreflightError{Code: "localhost_resolved_outside_loopback"}
		}
		uniq := make([]string, 0, len(rawAddrs))
		seen := make(map[string]struct{}, len(rawAddrs))
		hasV4Loop := false
		for _, a := range rawAddrs {
			if checkLoopback {
				ip, ipErr := netip.ParseAddr(a)
				if ipErr != nil || ip.Zone() != "" || !ip.IsLoopback() {
					return "", "", 0, &evidence.PreflightError{Code: "localhost_resolved_outside_loopback"}
				}
			}
			if _, ok := seen[a]; !ok {
				seen[a] = struct{}{}
				uniq = append(uniq, a)
			}
			if a == "127.0.0.1" {
				hasV4Loop = true
			}
		}
		sort.Strings(uniq)
		if hasV4Loop {
			address = "127.0.0.1"
		} else {
			address = uniq[0]
		}
	}
	host := address
	if strings.Contains(address, ":") {
		host = "[" + address + "]"
	}
	return fmt.Sprintf("%s://%s:%d", parsed.Scheme, host, port), address, port, nil
}

// NewLoopbackClient constructs a LoopbackClient pinned to a validated loopback origin.
func NewLoopbackClient(origin string, opts LoopbackClientOptions) (*LoopbackClient, error) {
	resolved := origin
	if !opts.SkipResolve {
		var err error
		resolved, _, _, err = ResolveLoopbackOrigin(origin, opts.LookupHost)
		if err != nil {
			return nil, err
		}
	}
	headers := make(map[string]string, len(opts.ExtraHeaders)+1)
	for k, v := range opts.ExtraHeaders {
		headers[k] = v
	}
	if opts.Secret != "" {
		headers["Authorization"] = "Bearer " + opts.Secret
	}
	tr := opts.Transport
	if tr == nil {
		tr = &http.Transport{
			Proxy:                 nil, // Never inherit HTTP_PROXY / HTTPS_PROXY env vars.
			DialContext:           (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
			ForceAttemptHTTP2:     false,
			MaxIdleConns:          16,
			IdleConnTimeout:       90 * time.Second,
			TLSHandshakeTimeout:   10 * time.Second,
			ExpectContinueTimeout: 1 * time.Second,
			TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		}
	}
	return &LoopbackClient{
		Origin: strings.TrimRight(resolved, "/"),
		Client: &http.Client{
			Transport: tr,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		Headers: headers,
		Secret:  opts.Secret,
	}, nil
}

// NewRequest creates an HTTP request targeting path under the pinned loopback origin.
func (c *LoopbackClient) NewRequest(
	ctx context.Context,
	method, path string,
	body []byte,
	extraHeaders map[string]string,
) (*http.Request, error) {
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Origin+path, bodyReader)
	if err != nil {
		return nil, err
	}
	for k, v := range c.Headers {
		req.Header.Set(k, v)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	return req, nil
}

func (c *LoopbackClient) Do(req *http.Request) (*http.Response, error) { return c.Client.Do(req) }

func (c *LoopbackClient) Close() error {
	if c != nil && c.Client != nil {
		c.Client.CloseIdleConnections()
	}
	return nil
}

// ReadEndpoint sends a GET (when body==nil) or canonical JSON POST to path and reads the HTTP 200 body.
func (c *LoopbackClient) ReadEndpoint(
	ctx context.Context,
	path string,
	body map[string]any,
	headers map[string]string,
	maxBytes int,
	unavailCode, httpErrCode, sizeErrCode string,
) ([]byte, error) {
	method := http.MethodGet
	var encoded []byte
	if body != nil {
		method = http.MethodPost
		var err error
		encoded, err = canonicaljson.Marshal(body, canonicaljson.Options{})
		if err != nil {
			return nil, &evidence.PreflightError{Code: unavailCode}
		}
	}
	req, err := c.NewRequest(ctx, method, path, encoded, headers)
	if err != nil {
		return nil, &evidence.PreflightError{Code: unavailCode}
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, &evidence.PreflightError{Code: unavailCode}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, &evidence.PreflightError{Code: httpErrCode}
	}
	if maxBytes > 0 {
		raw, err := ReadBoundedBytes(ctx, resp.Body, maxBytes, &evidence.PreflightError{Code: sizeErrCode})
		if err != nil {
			var pf *evidence.PreflightError
			if errors.As(err, &pf) {
				return nil, err
			}
			return nil, &evidence.PreflightError{Code: unavailCode}
		}
		return raw, nil
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, &evidence.PreflightError{Code: unavailCode}
	}
	return raw, nil
}

// ReadBoundedBytes reads from r up to maxBytes, enforcing ctx cancellation/deadlines.
func ReadBoundedBytes(ctx context.Context, r io.Reader, maxBytes int, tooLargeErr error) ([]byte, error) {
	var out []byte
	buf := make([]byte, 32*1024)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			if len(out)+n > maxBytes {
				return nil, tooLargeErr
			}
			out = append(out, buf[:n]...)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			if ctx != nil && ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return out, nil
}

// SafeEmit invokes emit and maps any non-EvidenceError failure to EvidenceError("event_sink_failed").
func SafeEmit(emit EmitFunc, kind string, data map[string]any, timestampNS int64) error {
	if emit == nil {
		return nil
	}
	err := emit(kind, data, timestampNS)
	if err == nil {
		return nil
	}
	var evErr *evidence.EvidenceError
	if errors.As(err, &evErr) {
		return err
	}
	return evidence.NewEvidenceError("event_sink_failed")
}

// UsagePayload builds the canonical endpoint.usage event payload.
func UsagePayload(promptTokens, completionTokens *int64) map[string]any {
	return map[string]any{
		"prompt_tokens":     optInt64(promptTokens),
		"completion_tokens": optInt64(completionTokens),
		"source":            "endpoint.usage",
		"scope":             "completion_tokens",
	}
}

// VerifyNumericParams checks that observed[k] matches requested[k] within rel_tol=1e-6, abs_tol=1e-6.
func VerifyNumericParams(observed, requested map[string]any, keys []string, errReason string) (map[string]any, error) {
	effective := make(map[string]any, len(keys))
	for _, key := range keys {
		reqF, reqOK := asStrictFloat64(requested[key])
		obsRaw, exists := observed[key]
		obsF, obsOK := asStrictFloat64(obsRaw)
		if !exists || !reqOK || !obsOK || !mathIsClose(reqF, obsF, 1e-6, 1e-6) {
			return nil, &evidence.PreflightError{Code: errReason}
		}
		effective[key] = normalizeScalar(obsRaw)
	}
	return effective, nil
}

func mathIsClose(a, b, relTol, absTol float64) bool {
	if a == b {
		return true
	}
	if math.IsInf(a, 0) || math.IsInf(b, 0) || math.IsNaN(a) || math.IsNaN(b) {
		return false
	}
	return math.Abs(a-b) <= math.Max(relTol*math.Max(math.Abs(a), math.Abs(b)), absTol)
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		if ctx != nil {
			return ctx.Err()
		}
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	if ctx == nil {
		<-t.C
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ErrInvalidUTF8 indicates malformed or truncated UTF-8 wire bytes.
var ErrInvalidUTF8 = errors.New("invalid utf-8 sequence")

// IncrementalUTF8Decoder strictly decodes chunked UTF-8 byte streams.
type IncrementalUTF8Decoder struct{ carry []byte }

func (d *IncrementalUTF8Decoder) PendingLen() int { return len(d.carry) }

func (d *IncrementalUTF8Decoder) Decode(raw []byte, final bool) (string, error) {
	if len(d.carry) == 0 && len(raw) == 0 {
		return "", nil
	}
	buf := raw
	if len(d.carry) > 0 {
		buf = make([]byte, len(d.carry)+len(raw))
		copy(buf, d.carry)
		copy(buf[len(d.carry):], raw)
		d.carry = nil
	}
	var out strings.Builder
	out.Grow(len(buf))
	for i := 0; i < len(buf); {
		if buf[i] < utf8.RuneSelf {
			out.WriteByte(buf[i])
			i++
			continue
		}
		if !utf8.FullRune(buf[i:]) {
			if final {
				return "", ErrInvalidUTF8
			}
			d.carry = append([]byte(nil), buf[i:]...)
			return out.String(), nil
		}
		r, sz := utf8.DecodeRune(buf[i:])
		if r == utf8.RuneError && sz == 1 {
			return "", ErrInvalidUTF8
		}
		out.WriteRune(r)
		i += sz
	}
	return out.String(), nil
}

// SSEDecoderOptions configures SSEDecoder limits, allowed fields, and error mapping.
type SSEDecoderOptions struct {
	MaxBufferBytes     int
	ErrorFactory       func(reason string) error
	TooLargeReason     string
	IncompleteReason   string
	InvalidFieldReason string
	AllowedPrefixes    []string
	UTF8Reason         string
}

// SSEDecoder incrementally decodes strict-UTF-8 Server-Sent Events data frames.
type SSEDecoder struct {
	utf8         IncrementalUTF8Decoder
	buffer       string
	data         []string
	frameBytes   int
	maxBytes     int
	errFactory   func(string) error
	tooLarge     string
	incomplete   string
	invalidField string
	allowed      []string
	utf8Reason   string
}

func NewSSEDecoder(opts SSEDecoderOptions) *SSEDecoder {
	maxBytes := opts.MaxBufferBytes
	if maxBytes <= 0 {
		maxBytes = MaxResponseBytes
	}
	factory := opts.ErrorFactory
	if factory == nil {
		factory = func(reason string) error { return &ProtocolError{Reason: reason} }
	}
	tooLarge := opts.TooLargeReason
	if tooLarge == "" {
		tooLarge = "sse_event_too_large"
	}
	incomplete := opts.IncompleteReason
	if incomplete == "" {
		incomplete = "incomplete_sse_event"
	}
	return &SSEDecoder{
		maxBytes: maxBytes, errFactory: factory, tooLarge: tooLarge, incomplete: incomplete,
		invalidField: opts.InvalidFieldReason, allowed: append([]string(nil), opts.AllowedPrefixes...),
		utf8Reason: opts.UTF8Reason,
	}
}

func (d *SSEDecoder) decode(raw []byte, final bool) (string, error) {
	s, err := d.utf8.Decode(raw, final)
	if err != nil {
		if d.utf8Reason != "" {
			return "", d.errFactory(d.utf8Reason)
		}
		return "", err
	}
	return s, nil
}

// Feed ingests raw wire bytes and returns every complete SSE event payload delimited by blank lines.
func (d *SSEDecoder) Feed(raw []byte) ([]string, error) {
	decoded, err := d.decode(raw, false)
	if err != nil {
		return nil, err
	}
	d.buffer += decoded
	var events []string
	for {
		idx := strings.IndexByte(d.buffer, '\n')
		if idx < 0 {
			break
		}
		rawLine := d.buffer[:idx]
		d.buffer = d.buffer[idx+1:]
		d.frameBytes += len(rawLine) + 1
		if d.frameBytes > d.maxBytes {
			return nil, d.errFactory(d.tooLarge)
		}
		line := strings.TrimSuffix(rawLine, "\r")
		if line == "" {
			if len(d.data) > 0 {
				events = append(events, strings.Join(d.data, "\n"))
				d.data = d.data[:0]
			}
			d.frameBytes = 0
		} else if strings.HasPrefix(line, "data:") {
			d.data = append(d.data, strings.TrimPrefix(line[5:], " "))
		} else if d.invalidField != "" && !hasAnyPrefix(line, d.allowed) {
			return nil, d.errFactory(d.invalidField)
		}
	}
	if d.frameBytes+len(d.buffer)+d.utf8.PendingLen() > d.maxBytes {
		return nil, d.errFactory(d.tooLarge)
	}
	return events, nil
}

// Finish flushes incremental UTF-8 state and rejects any trailing incomplete frame or UTF-8 sequence.
func (d *SSEDecoder) Finish() error {
	tail, err := d.decode(nil, true)
	if err != nil {
		return err
	}
	d.buffer += tail
	if d.buffer != "" || len(d.data) > 0 {
		return d.errFactory(d.incomplete)
	}
	return nil
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
