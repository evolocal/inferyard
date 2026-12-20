// Package httpctl provides engine-agnostic local loopback HTTP control
// primitives (e.g. best-effort POST endpoints before process shutdown).
package httpctl

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// LoopbackEndpoint rewrites wildcard bind hosts (0.0.0.0, ::) to 127.0.0.1 for
// local HTTP health and control requests while preserving scheme, port, and path.
func LoopbackEndpoint(endpoint string) string {
	trimmed := strings.TrimSpace(endpoint)
	if trimmed == "" {
		return ""
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return trimmed
	}
	if host := u.Hostname(); host != "0.0.0.0" && host != "::" {
		return trimmed
	}
	if port := u.Port(); port != "" {
		u.Host = net.JoinHostPort("127.0.0.1", port)
	} else {
		u.Host = "127.0.0.1"
	}
	return u.String()
}

// PostJSONBestEffort issues a single non-redirecting POST request with a JSON
// body (default "{}") within timeout and returns nil iff the server responds
// with a 2xx status code.
func PostJSONBestEffort(ctx context.Context, endpoint, path, body string, timeout time.Duration) error {
	base := strings.TrimRight(LoopbackEndpoint(endpoint), "/")
	if base == "" {
		return fmt.Errorf("httpctl: empty endpoint")
	}
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	if body == "" {
		body = "{}"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	target := base + "/" + strings.TrimLeft(path, "/")
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, target, strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			Proxy:                 nil,
			DisableKeepAlives:     true,
			ResponseHeaderTimeout: timeout,
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("httpctl: POST %s returned HTTP %d", target, resp.StatusCode)
	}
	return nil
}
