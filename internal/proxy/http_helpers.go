package proxy

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/stream"
)

func normalizeUpstreamOrigin(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("upstream base URL is required")
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("upstream base URL must be loopback HTTP without credentials or query: %q", raw)
	}
	host := u.Hostname()
	portStr := u.Port()
	port, pErr := strconv.Atoi(portStr)
	if !isLoopbackHost(host) || portStr == "" || pErr != nil || port < 1 || port > 65535 {
		return "", fmt.Errorf("upstream base URL must specify a loopback host and valid port: %q", raw)
	}
	path := strings.TrimRight(u.Path, "/")
	if path != "" && path != "/v1" {
		return "", fmt.Errorf("upstream base URL path must be empty or /v1: %q", raw)
	}
	return "http://" + net.JoinHostPort(host, portStr), nil
}

func isLoopbackHost(host string) bool {
	h := strings.TrimSpace(host)
	if h == "" {
		return false
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	addr, err := netip.ParseAddr(h)
	return err == nil && addr.Zone() == "" && addr.IsLoopback()
}

func isAllowedLoopbackOrigin(origin string) bool {
	u, err := url.Parse(origin)
	if err != nil || !strings.EqualFold(u.Scheme, "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return false
	}
	if u.Path != "" && u.Path != "/" {
		return false
	}
	if !isLoopbackHost(u.Hostname()) {
		return false
	}
	if ps := u.Port(); ps != "" {
		p, pErr := strconv.Atoi(ps)
		if pErr != nil || p < 1 || p > 65535 {
			return false
		}
	}
	return true
}

func (s *Server) newUpstreamRequest(
	ctx context.Context,
	method, path string,
	body []byte,
	incoming http.Header,
) (*http.Request, error) {
	var bodyReader io.Reader
	if body != nil {
		bodyReader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.upstreamOrigin+path, bodyReader)
	if err != nil {
		return nil, err
	}
	copySafeRequestHeaders(req.Header, incoming)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.ContentLength = int64(len(body))
	}
	return req, nil
}

func (s *Server) doUpstreamPost(ctx context.Context, path string, body []byte, incoming http.Header) (*http.Response, error) {
	req, err := s.newUpstreamRequest(ctx, http.MethodPost, path, body, incoming)
	if err != nil {
		return nil, err
	}
	return s.client.Do(req)
}

func copySafeRequestHeaders(dst, src http.Header) {
	for k, vals := range src {
		c := http.CanonicalHeaderKey(k)
		switch c {
		case "Authorization", "X-Api-Key", "Origin", "Cookie", "Host",
			"Content-Length", "Accept-Encoding",
			"Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
			"Te", "Trailers", "Transfer-Encoding", "Upgrade":
			continue
		}
		for _, v := range vals {
			dst.Add(c, v)
		}
	}
}

func readRequestBody(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeProxyError(w, http.StatusRequestEntityTooLarge, "invalid_request_error", "request_too_large", "request body exceeds 64 MiB limit")
		} else {
			writeProxyError(w, http.StatusBadRequest, "invalid_request_error", "invalid_request_body", "failed to read request body")
		}
		return nil, false
	}
	return body, true
}

var errResponseBodyTooLarge = errors.New("upstream response body exceeds 64 MiB limit")

func readLimitedBody(r io.Reader, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(body)) > limit {
		return nil, errResponseBodyTooLarge
	}
	return body, nil
}

func classifyUpstreamReadError(err error) string {
	if errors.Is(err, errResponseBodyTooLarge) {
		return "upstream_response_too_large"
	}
	return "upstream_read_error"
}

func (s *Server) passthroughSSE(ctx context.Context, w http.ResponseWriter, resp *http.Response, onEvent func(stream.SSEEvent, int64)) (bool, error) {
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "text/event-stream; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	if flusher != nil {
		flusher.Flush()
	}

	parser := stream.NewSSEDecoder(stream.SSEOptions{DropEmptyData: true})
	buf := make([]byte, 32*1024)
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			now := s.nowMonoNS()
			chunk := buf[:n]
			if _, wErr := w.Write(chunk); wErr != nil {
				return false, wErr
			}
			if flusher != nil {
				flusher.Flush()
			}
			events, _ := parser.Feed(chunk)
			for _, ev := range events {
				onEvent(ev, now)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if flusher != nil {
				flusher.Flush()
			}
			abort := ctx == nil || !errors.Is(ctx.Err(), context.Canceled)
			return abort, readErr
		}
	}
	now := s.nowMonoNS()
	events, _ := parser.Finish()
	for _, ev := range events {
		onEvent(ev, now)
	}
	return false, nil
}

func forwardBoundedResponse(w http.ResponseWriter, resp *http.Response) error {
	body, err := readLimitedBody(resp.Body, maxResponseBodyBytes)
	if err != nil {
		code := classifyUpstreamReadError(err)
		writeProxyError(w, http.StatusBadGateway, "server_error", code, err.Error())
		return err
	}
	writeUpstreamBytes(w, resp, body)
	return nil
}

func writeUpstreamBytes(w http.ResponseWriter, resp *http.Response, body []byte) {
	ct := resp.Header.Get("Content-Type")
	if ct == "" {
		ct = "application/json; charset=utf-8"
	}
	w.Header().Set("Content-Type", ct)
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(body)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeProxyError(w http.ResponseWriter, status int, errType, code, msg string) {
	writeJSON(w, status, map[string]any{
		"error": map[string]any{
			"message": msg,
			"type":    errType,
			"code":    code,
		},
	})
}

func requireMethod(w http.ResponseWriter, r *http.Request, method string) bool {
	if r.Method == method {
		return true
	}
	w.Header().Set("Allow", method)
	writeProxyError(w, http.StatusMethodNotAllowed, "invalid_request_error", "method_not_allowed", "method not allowed")
	return false
}

func injectStreamIncludeUsage(payload map[string]any) {
	if raw, exists := payload["stream_options"]; exists && raw != nil {
		if m, ok := raw.(map[string]any); ok {
			if _, has := m["include_usage"]; !has {
				m["include_usage"] = true
			}
			return
		}
	}
	payload["stream_options"] = map[string]any{"include_usage": true}
}

func isJSONContentType(ct string) bool {
	return strings.Contains(strings.ToLower(ct), "application/json")
}

func sliceLen(raw any) int {
	if s, ok := raw.([]any); ok {
		return len(s)
	}
	return 0
}

func cloneMapShallow(src map[string]any) map[string]any {
	dst := make(map[string]any, len(src))
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

func classifyTransportError(ctx context.Context, err error) string {
	if ctx != nil && errors.Is(ctx.Err(), context.Canceled) {
		return "context_canceled"
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	return "transport_error"
}

func classifyHTTPStatusError(status int) string {
	switch {
	case status == http.StatusTooManyRequests:
		return "rate_limit"
	case status >= 400 && status < 500:
		return "http_4xx"
	case status >= 500:
		return "http_5xx"
	default:
		return "http_error"
	}
}

func cloneMessages(src []any) []any {
	if len(src) == 0 {
		return []any{}
	}
	raw, err := canonicaljson.Marshal(src, canonicaljson.Options{})
	if err != nil {
		return append([]any(nil), src...)
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return append([]any(nil), src...)
	}
	if cloned, ok := parsed.([]any); ok {
		return cloned
	}
	return append([]any(nil), src...)
}

func newPrefixedID(prefix string) string {
	return prefix + randHex(12)
}

func randHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
