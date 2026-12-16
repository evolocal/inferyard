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
	HFMirrorCauseFileRedirected     = "file_redirected_to_origin"
	DefaultHFMirrorProbePath        = "/api/models/unsloth/SmolLM2-135M-Instruct-GGUF/revision/main"
	DefaultHFMirrorFileProbePath    = "/unsloth/SmolLM2-135M-Instruct-GGUF/resolve/main/SmolLM2-135M-Instruct-Q4_K_M.gguf"
	defaultHFMirrorProbeTimeout     = 8 * time.Second
	maxFileProbeSameHostHops        = 2
)

// HFMirrorProbeOptions configures ProbeHFMirror.
type HFMirrorProbeOptions struct {
	Endpoint      string
	ProxyOrigin   string
	Timeout       time.Duration
	ProbePath     string
	FileProbePath string
	Client        *HTTPClient
}

// HFMirrorProbeResult reports whether an HF mirror endpoint serves metadata and
// file downloads directly or redirects back to Hugging Face origin hosts.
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

// isHFOriginHost reports whether host belongs to Hugging Face's official hub or
// storage/CDN origin domains (huggingface.co, *.huggingface.co, hf.co, *.hf.co).
func isHFOriginHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return h == "huggingface.co" || strings.HasSuffix(h, ".huggingface.co") ||
		h == "hf.co" || strings.HasSuffix(h, ".hf.co")
}

func ensureLeadingSlash(p string) string {
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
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

// ProbeHFMirror verifies whether a Hugging Face mirror endpoint serves both
// metadata API requests and model weight downloads directly, or redirects back
// to Hugging Face origin hosts (e.g. huggingface.co or *.hf.co).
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
	fileProbePath := strings.TrimSpace(opts.FileProbePath)
	if probePath == "" {
		probePath = DefaultHFMirrorProbePath
		if fileProbePath == "" {
			fileProbePath = DefaultHFMirrorFileProbePath
		}
	}
	probePath = ensureLeadingSlash(probePath)
	if fileProbePath != "" {
		fileProbePath = ensureLeadingSlash(fileProbePath)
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
	rawClient := &http.Client{
		Transport: hc.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}

	apiRes := probeHFMirrorAPI(reqCtx, rawClient, endpoint, probePath)
	if apiRes.Status != HFMirrorProbeActive || fileProbePath == "" {
		return apiRes
	}
	return probeHFMirrorFile(reqCtx, rawClient, endpoint, fileProbePath, apiRes.HTTPStatus)
}

func probeHFMirrorAPI(ctx context.Context, client *http.Client, endpoint, probePath string) HFMirrorProbeResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+probePath, nil)
	if err != nil {
		return HFMirrorProbeResult{
			Endpoint: endpoint,
			Status:   HFMirrorProbeUnreachable,
			Cause:    ClassifyNetError(err),
		}
	}
	req.Header.Set("Accept", "application/json")

	resp, err := client.Do(req)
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
		return classifyHFMirrorRedirect(endpoint, req.URL, resp.StatusCode, resp.Header.Get("Location"), false)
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

func probeHFMirrorFile(ctx context.Context, client *http.Client, endpoint, fileProbePath string, apiStatus int) HFMirrorProbeResult {
	endpointHost := endpointHostname(endpoint)
	currentURL := endpoint + fileProbePath
	for hop := 0; hop <= maxFileProbeSameHostHops; hop++ {
		resp, reqURL, err := doHFMirrorFileProbeRequest(ctx, client, currentURL)
		if err != nil {
			return HFMirrorProbeResult{
				Endpoint: endpoint,
				Status:   HFMirrorProbeUnreachable,
				Cause:    ClassifyNetError(err),
			}
		}
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()

		if isHTTPRedirectStatus(resp.StatusCode) {
			resolved, ok := resolveProbeRedirect(reqURL, resp.Header.Get("Location"))
			if !ok {
				return HFMirrorProbeResult{
					Endpoint:   endpoint,
					Status:     HFMirrorProbeUnreachable,
					HTTPStatus: resp.StatusCode,
					Cause:      "unexpected_redirect",
				}
			}
			targetHost := strings.ToLower(resolved.Hostname())
			if targetHost == endpointHost {
				if hop == maxFileProbeSameHostHops {
					return HFMirrorProbeResult{
						Endpoint:   endpoint,
						Status:     HFMirrorProbeUnreachable,
						HTTPStatus: resp.StatusCode,
						Cause:      "unexpected_redirect",
					}
				}
				currentURL = resolved.String()
				continue
			}
			if isHFOriginHost(targetHost) && !isHFOriginHost(endpointHost) {
				return HFMirrorProbeResult{
					Endpoint:       endpoint,
					Status:         HFMirrorProbeRedirectedToOrigin,
					HTTPStatus:     resp.StatusCode,
					RedirectTarget: SanitizeURL(resolved.String()),
					Cause:          HFMirrorCauseFileRedirected,
				}
			}
			return HFMirrorProbeResult{
				Endpoint:   endpoint,
				Status:     HFMirrorProbeActive,
				HTTPStatus: apiStatus,
			}
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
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
				HTTPStatus: apiStatus,
			}
		}
		return HFMirrorProbeResult{
			Endpoint:   endpoint,
			Status:     HFMirrorProbeUnreachable,
			HTTPStatus: resp.StatusCode,
			Cause:      ClassifyHTTPStatus(resp.StatusCode),
		}
	}
	return HFMirrorProbeResult{
		Endpoint: endpoint,
		Status:   HFMirrorProbeUnreachable,
		Cause:    "unexpected_redirect",
	}
}

func doHFMirrorFileProbeRequest(ctx context.Context, client *http.Client, targetURL string) (*http.Response, *url.URL, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, targetURL, nil)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, err
	}
	if resp.StatusCode != http.StatusMethodNotAllowed && resp.StatusCode != http.StatusNotImplemented {
		return resp, req.URL, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	getReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, nil, err
	}
	getReq.Header.Set("Range", "bytes=0-0")
	getReq.Header.Set("Accept-Encoding", "identity")
	getResp, err := client.Do(getReq)
	if err != nil {
		return nil, nil, err
	}
	return getResp, getReq.URL, nil
}

func looksLikeHTMLResponse(contentType string, body []byte) bool {
	if strings.Contains(strings.ToLower(contentType), "text/html") {
		return true
	}
	trimmed := strings.TrimSpace(string(body))
	return strings.HasPrefix(trimmed, "<")
}

func resolveProbeRedirect(reqURL *url.URL, location string) (*url.URL, bool) {
	loc := strings.TrimSpace(location)
	if loc == "" || reqURL == nil {
		return nil, false
	}
	parsedLoc, err := url.Parse(loc)
	if err != nil {
		return nil, false
	}
	resolved := reqURL.ResolveReference(parsedLoc)
	if resolved == nil || strings.TrimSpace(resolved.Hostname()) == "" {
		return nil, false
	}
	return resolved, true
}

func classifyHFMirrorRedirect(endpoint string, reqURL *url.URL, statusCode int, location string, fileStage bool) HFMirrorProbeResult {
	if resolved, ok := resolveProbeRedirect(reqURL, location); ok {
		targetHost := strings.ToLower(resolved.Hostname())
		endpointHost := endpointHostname(endpoint)
		if isHFOriginHost(targetHost) && !isHFOriginHost(endpointHost) {
			cause := ""
			if fileStage {
				cause = HFMirrorCauseFileRedirected
			}
			return HFMirrorProbeResult{
				Endpoint:       endpoint,
				Status:         HFMirrorProbeRedirectedToOrigin,
				HTTPStatus:     statusCode,
				RedirectTarget: SanitizeURL(resolved.String()),
				Cause:          cause,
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
	if mirrorHost == "" || isHFOriginHost(mirrorHost) {
		return ctx, nil
	}
	var bypassed atomic.Bool
	obsCtx := WithRedirectObserver(ctx, func(req *http.Request, via []*http.Request) {
		if req == nil || req.URL == nil || len(via) == 0 {
			return
		}
		if !isHFOriginHost(req.URL.Hostname()) {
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
