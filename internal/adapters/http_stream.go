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

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/stream"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
)

type LoopbackClientOptions struct {
	Secret       string
	Transport    http.RoundTripper
	ExtraHeaders map[string]string
	SkipResolve  bool
	LookupHost   func(ctx context.Context, host string) ([]string, error)
}

type LoopbackClient struct {
	Origin  string
	Client  *http.Client
	Headers map[string]string
	Secret  string
}

func ResolveLoopbackOrigin(
	rawURL string,
	lookup func(ctx context.Context, host string) ([]string, error),
) (origin, address string, port int, err error) {
	if err := engines.ValidateOfflineEndpoint(rawURL); err != nil {
		return "", "", 0, err
	}
	return resolveOrigin(rawURL, true, lookup)
}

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
			Proxy:                 nil,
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

func UsagePayload(promptTokens, completionTokens *int64) map[string]any {
	return map[string]any{
		"prompt_tokens":     optInt64(promptTokens),
		"completion_tokens": optInt64(completionTokens),
		"source":            "endpoint.usage",
		"scope":             "completion_tokens",
	}
}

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

var ErrInvalidUTF8 = stream.ErrInvalidUTF8

type IncrementalUTF8Decoder = stream.IncrementalUTF8Decoder

type SSEDecoderOptions struct {
	MaxBufferBytes     int
	ErrorFactory       func(reason string) error
	TooLargeReason     string
	IncompleteReason   string
	InvalidFieldReason string
	AllowedPrefixes    []string
	UTF8Reason         string
}

type SSEDecoder struct {
	inner *stream.SSEDecoder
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
		inner: stream.NewSSEDecoder(stream.SSEOptions{
			ValidateUTF8:       true,
			MaxBufferBytes:     maxBytes,
			StrictEOF:          true,
			DropEmptyData:      false,
			ErrorFactory:       factory,
			TooLargeReason:     tooLarge,
			IncompleteReason:   incomplete,
			InvalidFieldReason: opts.InvalidFieldReason,
			AllowedPrefixes:    opts.AllowedPrefixes,
			UTF8Reason:         opts.UTF8Reason,
		}),
	}
}

func (d *SSEDecoder) Feed(raw []byte) ([]string, error) {
	events, err := d.inner.Feed(raw)
	if err != nil {
		return nil, err
	}
	if len(events) == 0 {
		return nil, nil
	}
	out := make([]string, len(events))
	for i, ev := range events {
		out[i] = ev.Data
	}
	return out, nil
}

func (d *SSEDecoder) Finish() error {
	_, err := d.inner.Finish()
	return err
}
