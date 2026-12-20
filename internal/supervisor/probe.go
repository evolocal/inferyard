package supervisor

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	// StrataUnloadTimeout bounds the best-effort POST /unload sent to Strata
	// servers before process termination.
	StrataUnloadTimeout = 2 * time.Second

	// PreloadFailureReasonPrefix prefixes WaitForReady failure reasons caused by
	// MLX-VLM reporting preload_failures in /health.
	PreloadFailureReasonPrefix = "preload_failed:"

	maxProbeBodyBytes       = 64 * 1024
	defaultProbeReqTimeout  = 1500 * time.Millisecond
	defaultPreloadDetailMax = 400
)

var (
	defaultProbeTransport = &http.Transport{
		Proxy:               nil,
		DisableKeepAlives:   false,
		MaxIdleConns:        4,
		MaxIdleConnsPerHost: 2,
		IdleConnTimeout:     5 * time.Second,
		TLSHandshakeTimeout: 2 * time.Second,
	}
	defaultProbeClient = &http.Client{
		Transport: defaultProbeTransport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	defaultUnloadClient = &http.Client{
		Timeout: StrataUnloadTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			Proxy:                 nil,
			DisableKeepAlives:     true,
			ResponseHeaderTimeout: StrataUnloadTimeout,
		},
	}
)

// IsStrataFamily reports whether family names a Strata / PolyStrata server.
func IsStrataFamily(family string) bool {
	switch strings.ToLower(strings.TrimSpace(family)) {
	case "strata", "polystrata", "polystrata-server":
		return true
	default:
		return false
	}
}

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

// HealthProbeOptions configures a single HTTP readiness probe via ProbeHealth.
type HealthProbeOptions struct {
	Endpoint            string
	AllowModelsFallback bool
	UseModelsFallback   bool
	RequireMLXVLM       bool
	RequireStrata       bool
	FetchServedModel    bool
	Timeout             time.Duration
}

// HealthProbeResult reports the outcome of one HTTP readiness probe.
type HealthProbeResult struct {
	Ready             bool
	ServedModel       string
	FatalErr          string
	UseModelsFallback bool
}

// ProbeHealth runs the unified engine readiness state machine:
//   - Strict MLX-VLM /health validation when RequireMLXVLM is set
//   - Strict Strata /health validation (service == "strata" && loaded == true) when RequireStrata is set
//   - Sticky /v1/models fallback after /health returns 404 or 405 when AllowModelsFallback is set
//   - Payload-aware /health inspection for MLX-VLM and Strata JSON bodies even when strict flags are false
func ProbeHealth(ctx context.Context, client *http.Client, opts HealthProbeOptions) HealthProbeResult {
	base := strings.TrimRight(LoopbackEndpoint(opts.Endpoint), "/")
	if base == "" {
		return HealthProbeResult{}
	}
	if client == nil {
		client = defaultProbeClient
	}
	if opts.RequireMLXVLM {
		return probeMLXVLMHealth(ctx, client, base, opts.Timeout, opts.FetchServedModel)
	}
	if opts.RequireStrata {
		return probeStrataHealth(ctx, client, base, opts.Timeout, opts.FetchServedModel)
	}
	if opts.AllowModelsFallback && opts.UseModelsFallback {
		return probeModelsEndpoint(ctx, client, base, opts.Timeout, true)
	}

	status, body, truncated, ok := probeHTTPGet(ctx, client, base+"/health", opts.Timeout)
	if ok && status >= 200 && status < 300 {
		if truncated && (looksLikeJSONBody(body) || hasTruncatedHealthErrorIndicator(body)) {
			return HealthProbeResult{}
		}
		if handled, ready, loadedModel, preloadErr := InspectHealthPayload(body); handled {
			if preloadErr != "" {
				return HealthProbeResult{FatalErr: preloadErr}
			}
			if !ready {
				return HealthProbeResult{}
			}
			if loadedModel == "" && opts.FetchServedModel {
				loadedModel = ProbeServedModel(ctx, client, base, opts.Timeout)
			}
			return HealthProbeResult{Ready: true, ServedModel: loadedModel}
		}
		var served string
		if opts.FetchServedModel {
			served = ProbeServedModel(ctx, client, base, opts.Timeout)
		}
		return HealthProbeResult{Ready: true, ServedModel: served}
	}
	if !opts.AllowModelsFallback || !ok || (status != http.StatusNotFound && status != http.StatusMethodNotAllowed) {
		return HealthProbeResult{}
	}
	return probeModelsEndpoint(ctx, client, base, opts.Timeout, true)
}

func probeMLXVLMHealth(ctx context.Context, client *http.Client, base string, timeout time.Duration, fetchServed bool) HealthProbeResult {
	status, raw, _, ok := probeHTTPGet(ctx, client, base+"/health", timeout)
	if !ok || status < 200 || status >= 300 {
		return HealthProbeResult{}
	}
	var payload struct {
		LoadedModel       string          `json:"loaded_model"`
		ModelReady        *bool           `json:"model_ready"`
		PreloadInProgress *bool           `json:"preload_in_progress"`
		PreloadFailures   json.RawMessage `json:"preload_failures"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return HealthProbeResult{}
	}
	if failure := FormatPreloadFailures(payload.PreloadFailures, defaultPreloadDetailMax); failure != "" {
		return HealthProbeResult{FatalErr: failure}
	}
	modelReady := payload.ModelReady != nil && *payload.ModelReady
	inProgress := payload.PreloadInProgress != nil && *payload.PreloadInProgress
	ready := modelReady && !inProgress
	loaded := strings.TrimSpace(payload.LoadedModel)
	if ready && loaded == "" && fetchServed {
		loaded = ProbeServedModel(ctx, client, base, timeout)
	}
	return HealthProbeResult{Ready: ready, ServedModel: loaded}
}

func probeStrataHealth(ctx context.Context, client *http.Client, base string, timeout time.Duration, fetchServed bool) HealthProbeResult {
	status, raw, _, ok := probeHTTPGet(ctx, client, base+"/health", timeout)
	if !ok || status < 200 || status >= 300 {
		return HealthProbeResult{}
	}
	var payload struct {
		Service string `json:"service"`
		Loaded  *bool  `json:"loaded"`
	}
	ready := json.Unmarshal(raw, &payload) == nil && payload.Service == "strata" && payload.Loaded != nil && *payload.Loaded
	var served string
	if ready && fetchServed {
		served = ProbeServedModel(ctx, client, base, timeout)
	}
	return HealthProbeResult{Ready: ready, ServedModel: served}
}

func probeModelsEndpoint(ctx context.Context, client *http.Client, base string, timeout time.Duration, fallback bool) HealthProbeResult {
	status, body, _, ok := probeHTTPGet(ctx, client, base+"/v1/models", timeout)
	if ok && status >= 200 && status < 300 {
		return HealthProbeResult{
			Ready:             true,
			ServedModel:       ExtractServedModel(body),
			UseModelsFallback: fallback,
		}
	}
	return HealthProbeResult{UseModelsFallback: fallback}
}

// ProbeServedModel queries GET <endpoint>/v1/models and returns the first model ID.
func ProbeServedModel(ctx context.Context, client *http.Client, endpoint string, timeout time.Duration) string {
	base := strings.TrimRight(LoopbackEndpoint(endpoint), "/")
	if base == "" {
		return ""
	}
	if client == nil {
		client = defaultProbeClient
	}
	status, body, _, ok := probeHTTPGet(ctx, client, base+"/v1/models", timeout)
	if !ok || status < 200 || status >= 300 {
		return ""
	}
	return ExtractServedModel(body)
}

func probeHTTPGet(ctx context.Context, client *http.Client, rawURL string, timeout time.Duration) (int, []byte, bool, bool) {
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx := ctx
	var cancel context.CancelFunc
	if timeout > 0 {
		reqCtx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, false, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, false, false
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxProbeBodyBytes+1))
	if readErr != nil {
		return resp.StatusCode, nil, false, false
	}
	truncated := len(body) > maxProbeBodyBytes
	if truncated {
		body = body[:maxProbeBodyBytes]
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	}
	return resp.StatusCode, body, truncated, true
}

// WaitReadyOptions configures WaitForReady polling for a starting engine.
type WaitReadyOptions struct {
	Endpoint            string
	Timeout             time.Duration
	Interval            time.Duration
	AllowModelsFallback bool
	FetchServedModel    bool
	RequireMLXVLM       bool
	RequireStrata       bool
	IsAlive             func() bool
	ExitedCh            <-chan struct{}
}

// WaitForReady polls ProbeHealth with an initial fast backoff until the engine
// becomes ready, exits, reports a fatal preload error, times out, or ctx cancels.
// Reason is "", "cancelled", "exited", "timeout", or "preload_failed:<detail>".
func WaitForReady(ctx context.Context, client *http.Client, opts WaitReadyOptions) (ready bool, servedModel, reason string) {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := max(opts.Timeout, 50*time.Millisecond)
	interval := opts.Interval
	if interval <= 0 {
		interval = 75 * time.Millisecond
	}
	deadline := time.Now().Add(timeout)
	backoff := []time.Duration{
		5 * time.Millisecond,
		10 * time.Millisecond,
		25 * time.Millisecond,
		50 * time.Millisecond,
		75 * time.Millisecond,
	}
	useModelsFallback := false
	isAlive := func() bool {
		if opts.ExitedCh != nil {
			select {
			case <-opts.ExitedCh:
				return false
			default:
			}
		}
		return opts.IsAlive == nil || opts.IsAlive()
	}

	for attempt := 0; ; attempt++ {
		if ctx.Err() != nil {
			return false, "", "cancelled"
		}
		if !isAlive() {
			return false, "", "exited"
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return false, "", "timeout"
		}
		reqTimeout := min(defaultProbeReqTimeout, max(remaining, 100*time.Millisecond))
		res := ProbeHealth(ctx, client, HealthProbeOptions{
			Endpoint:            opts.Endpoint,
			AllowModelsFallback: opts.AllowModelsFallback,
			UseModelsFallback:   useModelsFallback,
			RequireMLXVLM:       opts.RequireMLXVLM,
			RequireStrata:       opts.RequireStrata,
			FetchServedModel:    opts.FetchServedModel,
			Timeout:             reqTimeout,
		})
		if res.UseModelsFallback {
			useModelsFallback = true
		}
		if res.FatalErr != "" {
			return false, "", PreloadFailureReasonPrefix + res.FatalErr
		}
		if res.Ready {
			if !isAlive() {
				return false, "", "exited"
			}
			return true, res.ServedModel, ""
		}
		if ctx.Err() != nil {
			return false, "", "cancelled"
		}
		if !isAlive() {
			return false, "", "exited"
		}
		remaining = time.Until(deadline)
		if remaining <= 0 {
			return false, "", "timeout"
		}
		step := min(backoff[min(attempt, len(backoff)-1)], interval, remaining)
		if waitReason := sleepWaitReady(ctx, opts.ExitedCh, step); waitReason != "" {
			return false, "", waitReason
		}
	}
}

func sleepWaitReady(ctx context.Context, exitedCh <-chan struct{}, d time.Duration) string {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return "cancelled"
	case <-exitedCh:
		return "exited"
	case <-timer.C:
		return ""
	}
}

// UnloadStrata sends a best-effort POST <endpoint>/unload with body "{}" and
// Content-Type: application/json, bounded to StrataUnloadTimeout (2s) with
// HTTP redirects strictly disabled. If exitedCh closes early, the request is
// cancelled immediately.
func UnloadStrata(ctx context.Context, endpoint string, exitedCh <-chan struct{}) bool {
	base := strings.TrimRight(LoopbackEndpoint(endpoint), "/")
	if base == "" {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, StrataUnloadTimeout)
	defer cancel()
	if exitedCh != nil {
		done := make(chan struct{})
		defer close(done)
		go func() {
			select {
			case <-exitedCh:
				cancel()
			case <-done:
			}
		}()
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, base+"/unload", strings.NewReader("{}"))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := defaultUnloadClient.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}
