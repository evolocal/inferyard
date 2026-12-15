package provisioning

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

const (
	HFMirrorProbeActive             = "active"
	HFMirrorProbeRedirectedToOrigin = "redirected_to_origin"
	HFMirrorProbeUnreachable        = "unreachable"
	DefaultHFMirrorProbePath        = "/api/models/unsloth/SmolLM2-135M-Instruct-GGUF/revision/main"
	defaultHFMirrorProbeTimeout     = 5 * time.Second
)

// HFMirrorProbeOptions configures ProbeHFMirror.
type HFMirrorProbeOptions struct {
	Endpoint    string
	ProxyOrigin string
	Timeout     time.Duration
	ProbePath   string
	Client      *HTTPClient
}

// HFMirrorProbeResult reports whether an HF mirror endpoint serves requests directly
// or redirects back to huggingface.co.
type HFMirrorProbeResult struct {
	Endpoint       string `json:"endpoint"`
	Status         string `json:"status"`
	HTTPStatus     int    `json:"http_status,omitempty"`
	RedirectTarget string `json:"redirect_target,omitempty"`
	Cause          string `json:"cause,omitempty"`
}

func endpointHostname(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

func isHTTPRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

// ProbeHFMirror sends a single non-redirect-following GET request to the mirror endpoint
// to verify whether requests are served directly or redirected to huggingface.co.
func ProbeHFMirror(ctx context.Context, opts HFMirrorProbeOptions) HFMirrorProbeResult {
	if ctx == nil {
		ctx = context.Background()
	}
	rawEndpoint := strings.TrimSpace(opts.Endpoint)
	if rawEndpoint == "" {
		rawEndpoint = "https://" + HFMirrorHost
	}
	endpoint := normalizeHFEndpoint(rawEndpoint)
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultHFMirrorProbeTimeout
	}
	probePath := strings.TrimSpace(opts.ProbePath)
	if probePath == "" {
		probePath = DefaultHFMirrorProbePath
	} else if !strings.HasPrefix(probePath, "/") {
		probePath = "/" + probePath
	}

	hc := opts.Client
	if hc == nil {
		var err error
		hc, err = NewHTTPClient(opts.ProxyOrigin, timeout)
		if err != nil {
			cause := ClassifyNetError(err)
			var prep *PreparationError
			if errors.As(err, &prep) {
				if fc, ok := prep.Details["failure_cause"].(string); ok && fc != "" {
					cause = fc
				} else if prep.Reason != "" {
					cause = prep.Reason
				}
			}
			return HFMirrorProbeResult{
				Endpoint: endpoint,
				Status:   HFMirrorProbeUnreachable,
				Cause:    cause,
			}
		}
		defer hc.CloseIdleConnections()
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint+probePath, nil)
	if err != nil {
		return HFMirrorProbeResult{
			Endpoint: endpoint,
			Status:   HFMirrorProbeUnreachable,
			Cause:    ClassifyNetError(err),
		}
	}
	req.Header.Set("Accept", "application/json")

	rawClient := &http.Client{
		Transport: hc.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := rawClient.Do(req)
	if err != nil {
		return HFMirrorProbeResult{
			Endpoint: endpoint,
			Status:   HFMirrorProbeUnreachable,
			Cause:    ClassifyNetError(err),
		}
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
	}()

	if isHTTPRedirectStatus(resp.StatusCode) {
		return classifyHFMirrorRedirect(endpoint, req.URL, resp.StatusCode, resp.Header.Get("Location"))
	}
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if looksLikeHTMLResponse(resp.Header.Get("Content-Type"), snippet) {
			return HFMirrorProbeResult{
				Endpoint:   endpoint,
				Status:     HFMirrorProbeUnreachable,
				HTTPStatus: resp.StatusCode,
				Cause:      "unexpected_content",
			}
		}
		return HFMirrorProbeResult{
			Endpoint:   endpoint,
			Status:     HFMirrorProbeActive,
			HTTPStatus: resp.StatusCode,
		}
	}
	return HFMirrorProbeResult{
		Endpoint:   endpoint,
		Status:     HFMirrorProbeUnreachable,
		HTTPStatus: resp.StatusCode,
		Cause:      ClassifyHTTPStatus(resp.StatusCode),
	}
}

func looksLikeHTMLResponse(contentType string, body []byte) bool {
	if strings.Contains(strings.ToLower(contentType), "text/html") {
		return true
	}
	trimmed := strings.TrimSpace(string(body))
	return strings.HasPrefix(trimmed, "<")
}

func classifyHFMirrorRedirect(endpoint string, reqURL *url.URL, statusCode int, location string) HFMirrorProbeResult {
	loc := strings.TrimSpace(location)
	if loc != "" && reqURL != nil {
		if parsedLoc, err := url.Parse(loc); err == nil {
			resolved := reqURL.ResolveReference(parsedLoc)
			targetHost := strings.ToLower(resolved.Hostname())
			endpointHost := endpointHostname(endpoint)
			if targetHost == "huggingface.co" && targetHost != endpointHost {
				return HFMirrorProbeResult{
					Endpoint:       endpoint,
					Status:         HFMirrorProbeRedirectedToOrigin,
					HTTPStatus:     statusCode,
					RedirectTarget: SanitizeURL(resolved.String()),
				}
			}
		}
	}
	return HFMirrorProbeResult{
		Endpoint:   endpoint,
		Status:     HFMirrorProbeUnreachable,
		HTTPStatus: statusCode,
		Cause:      "unexpected_redirect",
	}
}

func withMirrorBypassTracker(ctx context.Context, hfEndpoint string) (context.Context, *atomic.Bool) {
	mirrorHost := endpointHostname(effectiveHFEndpoint(hfEndpoint))
	if mirrorHost == "" || mirrorHost == "huggingface.co" {
		return ctx, nil
	}
	var bypassed atomic.Bool
	obsCtx := WithRedirectObserver(ctx, func(req *http.Request, via []*http.Request) {
		if req == nil || req.URL == nil || len(via) == 0 {
			return
		}
		if !strings.EqualFold(req.URL.Hostname(), "huggingface.co") {
			return
		}
		for _, prev := range via {
			if prev != nil && prev.URL != nil && strings.EqualFold(prev.URL.Hostname(), mirrorHost) {
				bypassed.Store(true)
				return
			}
		}
	})
	return obsCtx, &bypassed
}

func attachMirrorBypassDetail(details map[string]any, err error, bypassed *atomic.Bool) (map[string]any, error) {
	if err == nil && details != nil && bypassed != nil && bypassed.Load() {
		details["mirror_bypassed"] = true
	}
	return details, err
}
