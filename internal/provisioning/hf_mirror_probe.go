package provisioning

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	HFMirrorProbeActive         = "active"
	HFMirrorProbeUnreachable    = "unreachable"
	DefaultHFMirrorProbePath    = "/api/models/unsloth/SmolLM2-135M-Instruct-GGUF/revision/main"
	defaultHFMirrorProbeTimeout = 8 * time.Second
)

// HFMirrorProbeOptions configures ProbeHFMirror.
type HFMirrorProbeOptions struct {
	Endpoint  string
	Timeout   time.Duration
	ProbePath string
	Client    *HTTPClient
}

// HFMirrorProbeResult reports direct reachability of a Hugging Face mirror endpoint.
type HFMirrorProbeResult struct {
	Endpoint   string `json:"endpoint"`
	Status     string `json:"status"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Cause      string `json:"cause,omitempty"`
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

// isHFMirrorEndpoint reports whether the effective Hugging Face endpoint is a non-origin mirror.
func isHFMirrorEndpoint(hfEndpoint string) bool {
	host := endpointHostname(effectiveHFEndpoint(hfEndpoint))
	return host != "" && !isHFOriginHost(host)
}

func newHTTPClientForHF(proxyOrigin, hfEndpoint string, isHF bool, timeout time.Duration) (*HTTPClient, error) {
	if isHF && isHFMirrorEndpoint(hfEndpoint) {
		return NewDirectHTTPClient(timeout)
	}
	return NewHTTPClient(proxyOrigin, timeout)
}

func sourceURLIsHuggingFace(sourceURL, hfEndpoint string) bool {
	u, err := url.Parse(strings.TrimSpace(sourceURL))
	if err != nil || u.Host == "" {
		return false
	}
	return platformForHostWithEndpoint(u.Host, hfEndpoint) == "huggingface"
}

func itemHTTPClient(it stagedBundleItem, fallback *HTTPClient) *HTTPClient {
	if it.client != nil {
		return it.client
	}
	return fallback
}

func newCompanionClientResolver(
	opts ModelAcquireOptions, primaryPlatform string, primaryClient *HTTPClient,
) (func(compPlatform string) (*HTTPClient, error), func()) {
	var altClient *HTTPClient
	resolve := func(compPlatform string) (*HTTPClient, error) {
		if opts.Client != nil || !isHFMirrorEndpoint(opts.HFEndpoint) || compPlatform == primaryPlatform {
			return primaryClient, nil
		}
		if altClient == nil {
			c, err := newHTTPClientForHF(opts.ProxyOrigin, opts.HFEndpoint, compPlatform == "huggingface", opts.Timeout)
			if err != nil {
				return nil, err
			}
			altClient = c
		}
		return altClient, nil
	}
	cleanup := func() {
		if altClient != nil {
			altClient.CloseIdleConnections()
		}
	}
	return resolve, cleanup
}

func ensureLeadingSlash(p string) string {
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

func looksLikeHTMLResponse(contentType string, body []byte) bool {
	if strings.Contains(strings.ToLower(contentType), "text/html") {
		return true
	}
	trimmed := strings.TrimSpace(string(body))
	return strings.HasPrefix(trimmed, "<")
}

// ProbeHFMirror verifies direct reachability of a Hugging Face mirror endpoint,
// always bypassing download and system HTTP proxies and following redirects normally.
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
	}
	probePath = ensureLeadingSlash(probePath)

	hc := opts.Client
	if hc == nil {
		var err error
		hc, err = NewDirectHTTPClient(timeout)
		if err != nil {
			return HFMirrorProbeResult{
				Endpoint: endpoint,
				Status:   HFMirrorProbeUnreachable,
				Cause:    ClassifyNetError(err),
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

	resp, err := hc.Do(req)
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
