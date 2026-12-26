package supervisor

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"time"

	"inferyard/internal/engine"
	"inferyard/internal/logging"
	"inferyard/internal/redaction"
)

const (
	// PreloadFailureReasonPrefix prefixes WaitForReady failure reasons caused by
	// MLX-VLM reporting preload_failures in /health.
	PreloadFailureReasonPrefix = "preload_failed:"

	maxProbeBodyBytes       = 64 * 1024
	defaultProbeReqTimeout  = 1500 * time.Millisecond
	defaultPreloadDetailMax = 400
	maxProbeDetailRunes     = 256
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
)

// SupportsGracefulUnload reports whether the engine driver for family declares
// a graceful pre-termination unload capability.
func SupportsGracefulUnload(family string) bool {
	if drv, ok := engine.Lookup(family); ok {
		if _, ok := engine.As[engine.GracefulUnloader](drv); ok {
			return true
		}
		return drv.Capabilities().SupportsGracefulUnload
	}
	return false
}

// LoopbackEndpoint rewrites wildcard bind hosts (0.0.0.0, ::) to 127.0.0.1 for
// local HTTP health and control requests while preserving scheme, port, and path.
func LoopbackEndpoint(endpoint string) string {
	return engine.LoopbackEndpoint(endpoint)
}

// HealthProbeOptions configures a single HTTP readiness probe via ProbeHealth.
type HealthProbeOptions struct {
	Endpoint            string
	Family              string
	AllowModelsFallback bool
	UseModelsFallback   bool
	RequireMLXVLM       bool
	RequireStrata       bool
	RequireJSONFields   map[string]any
	FetchServedModel    bool
	Timeout             time.Duration
}

// HealthProbeResult reports the outcome of one HTTP readiness probe.
type HealthProbeResult struct {
	Ready             bool
	ServedModel       string
	FatalErr          string
	UseModelsFallback bool
	ProbeURL          string
	HTTPStatus        int
	FailureReason     string
	Detail            string
}

// ProbeHealth runs the unified engine readiness state machine:
//   - Strict MLX-VLM /health validation when RequireMLXVLM is set
//   - Strict Strata /health validation (service == "strata" && loaded == true) when RequireStrata is set
//   - Sticky /v1/models fallback after /health returns 404 or 405 when AllowModelsFallback is set
//   - Payload-aware /health inspection for MLX-VLM and Strata JSON bodies even when strict flags are false
func ProbeHealth(ctx context.Context, client *http.Client, opts HealthProbeOptions) HealthProbeResult {
	base := strings.TrimRight(LoopbackEndpoint(opts.Endpoint), "/")
	if base == "" {
		return HealthProbeResult{FailureReason: "invalid_endpoint", Detail: "empty endpoint"}
	}
	if client == nil {
		client = defaultProbeClient
	}
	if opts.RequireMLXVLM {
		return probeMLXVLMHealth(ctx, client, base, opts.Timeout, opts.FetchServedModel)
	}
	if healthPath, reqFields, strict := resolveStrictHealthSpec(opts); strict {
		return probeStrictJSONHealth(ctx, client, base, healthPath, reqFields, opts.Timeout, opts.FetchServedModel)
	}
	if opts.AllowModelsFallback && opts.UseModelsFallback {
		return probeModelsEndpoint(ctx, client, base, opts.Timeout, true)
	}

	healthPath := "/health"
	if opts.Family != "" {
		if proto, ok := engine.ProtocolOf(opts.Family); ok && proto.Health.Path != "" {
			healthPath = proto.Health.Path
		}
	}
	target := base + "/" + strings.TrimLeft(healthPath, "/")
	status, body, truncated, ok, err := probeHTTPGet(ctx, client, target, opts.Timeout)
	if ok && status >= 200 && status < 300 {
		if truncated && (looksLikeJSONBody(body) || hasTruncatedHealthErrorIndicator(body)) {
			return HealthProbeResult{
				ProbeURL:      target,
				HTTPStatus:    status,
				FailureReason: "body_truncated",
				Detail:        "health response exceeded 64 KiB",
			}
		}
		if looksLikeJSONBody(body) && !json.Valid(body) {
			return HealthProbeResult{
				ProbeURL:      target,
				HTTPStatus:    status,
				FailureReason: "invalid_json",
				Detail:        "malformed JSON health response",
			}
		}
		if handled, ready, loadedModel, preloadErr := InspectHealthPayload(body); handled {
			if preloadErr != "" {
				return HealthProbeResult{
					FatalErr:      preloadErr,
					ProbeURL:      target,
					HTTPStatus:    status,
					FailureReason: "preload_failed",
					Detail:        preloadErr,
				}
			}
			if !ready {
				return HealthProbeResult{
					ProbeURL:      target,
					HTTPStatus:    status,
					FailureReason: "not_ready",
					Detail:        "engine reported not ready",
				}
			}
			if loadedModel == "" && opts.FetchServedModel {
				loadedModel = ProbeServedModel(ctx, client, base, opts.Timeout)
			}
			return HealthProbeResult{Ready: true, ServedModel: loadedModel, ProbeURL: target, HTTPStatus: status}
		}
		var served string
		if opts.FetchServedModel {
			served = ProbeServedModel(ctx, client, base, opts.Timeout)
		}
		return HealthProbeResult{Ready: true, ServedModel: served, ProbeURL: target, HTTPStatus: status}
	}
	if !opts.AllowModelsFallback || !ok || (status != http.StatusNotFound && status != http.StatusMethodNotAllowed) {
		return probeHTTPErrorResult(target, status, body, ok, err, false)
	}
	return probeModelsEndpoint(ctx, client, base, opts.Timeout, true)
}

func probeMLXVLMHealth(ctx context.Context, client *http.Client, base string, timeout time.Duration, fetchServed bool) HealthProbeResult {
	target := base + "/health"
	status, raw, truncated, ok, err := probeHTTPGet(ctx, client, target, timeout)
	if !ok || status < 200 || status >= 300 {
		return probeHTTPErrorResult(target, status, raw, ok, err, false)
	}
	if truncated {
		return HealthProbeResult{
			ProbeURL:      target,
			HTTPStatus:    status,
			FailureReason: "body_truncated",
			Detail:        "health response exceeded 64 KiB",
		}
	}
	var payload struct {
		LoadedModel       string          `json:"loaded_model"`
		ModelReady        *bool           `json:"model_ready"`
		PreloadInProgress *bool           `json:"preload_in_progress"`
		PreloadFailures   json.RawMessage `json:"preload_failures"`
	}
	if uErr := json.Unmarshal(raw, &payload); uErr != nil {
		return HealthProbeResult{
			ProbeURL:      target,
			HTTPStatus:    status,
			FailureReason: "invalid_json",
			Detail:        sanitizeProbeDetail(uErr.Error()),
		}
	}
	if failure := FormatPreloadFailures(payload.PreloadFailures, defaultPreloadDetailMax); failure != "" {
		return HealthProbeResult{
			FatalErr:      failure,
			ProbeURL:      target,
			HTTPStatus:    status,
			FailureReason: "preload_failed",
			Detail:        failure,
		}
	}
	modelReady := payload.ModelReady != nil && *payload.ModelReady
	inProgress := payload.PreloadInProgress != nil && *payload.PreloadInProgress
	ready := modelReady && !inProgress
	loaded := strings.TrimSpace(payload.LoadedModel)
	if !ready {
		return HealthProbeResult{
			Ready:         false,
			ServedModel:   loaded,
			ProbeURL:      target,
			HTTPStatus:    status,
			FailureReason: "not_ready",
			Detail:        fmt.Sprintf("model_ready=%t preload_in_progress=%t", modelReady, inProgress),
		}
	}
	if loaded == "" && fetchServed {
		loaded = ProbeServedModel(ctx, client, base, timeout)
	}
	return HealthProbeResult{Ready: true, ServedModel: loaded, ProbeURL: target, HTTPStatus: status}
}

func resolveStrictHealthSpec(opts HealthProbeOptions) (string, map[string]any, bool) {
	if len(opts.RequireJSONFields) > 0 {
		return "/health", opts.RequireJSONFields, true
	}
	if opts.Family != "" {
		if proto, ok := engine.ProtocolOf(opts.Family); ok && len(proto.Health.RequireJSONFields) > 0 {
			path := proto.Health.Path
			if path == "" {
				path = "/health"
			}
			return path, proto.Health.RequireJSONFields, true
		}
	}
	if opts.RequireStrata {
		if proto, ok := engine.ProtocolOf("strata"); ok && len(proto.Health.RequireJSONFields) > 0 {
			path := proto.Health.Path
			if path == "" {
				path = "/health"
			}
			return path, proto.Health.RequireJSONFields, true
		}
	}
	return "", nil, false
}

func probeStrictJSONHealth(ctx context.Context, client *http.Client, base, path string, required map[string]any, timeout time.Duration, fetchServed bool) HealthProbeResult {
	target := base + "/" + strings.TrimLeft(path, "/")
	status, raw, truncated, ok, err := probeHTTPGet(ctx, client, target, timeout)
	if !ok || status < 200 || status >= 300 {
		return probeHTTPErrorResult(target, status, raw, ok, err, false)
	}
	if truncated {
		return HealthProbeResult{
			ProbeURL:      target,
			HTTPStatus:    status,
			FailureReason: "body_truncated",
			Detail:        "health response exceeded 64 KiB",
		}
	}
	var payload map[string]any
	if uErr := json.Unmarshal(raw, &payload); uErr != nil || payload == nil {
		detail := "null JSON payload"
		if uErr != nil {
			detail = sanitizeProbeDetail(uErr.Error())
		}
		return HealthProbeResult{
			ProbeURL:      target,
			HTTPStatus:    status,
			FailureReason: "invalid_json",
			Detail:        detail,
		}
	}
	ready := true
	mismatchKey := ""
	for k, want := range required {
		got, exists := payload[k]
		if !exists || !reflect.DeepEqual(got, want) {
			ready = false
			mismatchKey = k
			break
		}
	}
	if !ready {
		return HealthProbeResult{
			Ready:         false,
			ProbeURL:      target,
			HTTPStatus:    status,
			FailureReason: "not_ready",
			Detail:        fmt.Sprintf("required field %q did not match expected value", mismatchKey),
		}
	}
	var served string
	if fetchServed {
		served = ProbeServedModel(ctx, client, base, timeout)
	}
	return HealthProbeResult{Ready: true, ServedModel: served, ProbeURL: target, HTTPStatus: status}
}

func probeModelsEndpoint(ctx context.Context, client *http.Client, base string, timeout time.Duration, fallback bool) HealthProbeResult {
	target := base + "/v1/models"
	status, body, truncated, ok, err := probeHTTPGet(ctx, client, target, timeout)
	if !ok || status < 200 || status >= 300 {
		return probeHTTPErrorResult(target, status, body, ok, err, fallback)
	}
	if truncated {
		return HealthProbeResult{
			UseModelsFallback: fallback,
			ProbeURL:          target,
			HTTPStatus:        status,
			FailureReason:     "body_truncated",
			Detail:            "models response exceeded 64 KiB",
		}
	}
	var payload map[string]json.RawMessage
	if uErr := json.Unmarshal(body, &payload); uErr != nil || payload == nil {
		detail := "non-object JSON models response"
		if uErr != nil {
			detail = sanitizeProbeDetail(uErr.Error())
		}
		return HealthProbeResult{
			UseModelsFallback: fallback,
			ProbeURL:          target,
			HTTPStatus:        status,
			FailureReason:     "invalid_json",
			Detail:            detail,
		}
	}
	rawData, hasData := payload["data"]
	if !hasData {
		return HealthProbeResult{
			UseModelsFallback: fallback,
			ProbeURL:          target,
			HTTPStatus:        status,
			FailureReason:     "invalid_json",
			Detail:            "models response missing data array",
		}
	}
	var items []json.RawMessage
	if uErr := json.Unmarshal(rawData, &items); uErr != nil || items == nil {
		detail := "models response data field is not a JSON array"
		if uErr != nil {
			detail = sanitizeProbeDetail(uErr.Error())
		}
		return HealthProbeResult{
			UseModelsFallback: fallback,
			ProbeURL:          target,
			HTTPStatus:        status,
			FailureReason:     "invalid_json",
			Detail:            detail,
		}
	}
	return HealthProbeResult{
		Ready:             true,
		ServedModel:       ExtractServedModel(body),
		UseModelsFallback: fallback,
		ProbeURL:          target,
		HTTPStatus:        status,
	}
}

func probeHTTPErrorResult(target string, status int, body []byte, ok bool, err error, fallback bool) HealthProbeResult {
	if !ok {
		detail := ""
		if err != nil {
			detail = sanitizeProbeDetail(err.Error())
		}
		return HealthProbeResult{
			ProbeURL:          target,
			HTTPStatus:        status,
			FailureReason:     "transport_error",
			Detail:            detail,
			UseModelsFallback: fallback,
		}
	}
	return HealthProbeResult{
		ProbeURL:          target,
		HTTPStatus:        status,
		FailureReason:     "http_status",
		Detail:            fmt.Sprintf("HTTP %d", status),
		UseModelsFallback: fallback,
	}
}

func sanitizeProbeDetail(raw string) string {
	return redaction.SanitizeText(raw, maxProbeDetailRunes, true)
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
	status, body, truncated, ok, _ := probeHTTPGet(ctx, client, base+"/v1/models", timeout)
	if !ok || truncated || status < 200 || status >= 300 {
		return ""
	}
	return ExtractServedModel(body)
}

func probeHTTPGet(ctx context.Context, client *http.Client, rawURL string, timeout time.Duration) (int, []byte, bool, bool, error) {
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
		return 0, nil, false, false, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, false, false, err
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxProbeBodyBytes+1))
	if readErr != nil {
		return resp.StatusCode, nil, false, false, readErr
	}
	truncated := len(body) > maxProbeBodyBytes
	if truncated {
		body = body[:maxProbeBodyBytes]
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	}
	return resp.StatusCode, body, truncated, true, nil
}

// WaitReadyOptions configures WaitForReady polling for a starting engine.
type WaitReadyOptions struct {
	Endpoint            string
	Family              string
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
	var lastRes HealthProbeResult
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
	logTimeout := func(attempts int) {
		logging.Component("supervisor").Warn("engine_wait_ready_timeout",
			"endpoint", opts.Endpoint,
			"family", opts.Family,
			"probe_url", lastRes.ProbeURL,
			"http_status", lastRes.HTTPStatus,
			"failure_reason", lastRes.FailureReason,
			"detail", lastRes.Detail,
			"attempts", attempts,
		)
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
			logTimeout(attempt)
			return false, "", "timeout"
		}
		reqTimeout := min(defaultProbeReqTimeout, max(remaining, 100*time.Millisecond))
		res := ProbeHealth(ctx, client, HealthProbeOptions{
			Endpoint:            opts.Endpoint,
			Family:              opts.Family,
			AllowModelsFallback: opts.AllowModelsFallback,
			UseModelsFallback:   useModelsFallback,
			RequireMLXVLM:       opts.RequireMLXVLM,
			RequireStrata:       opts.RequireStrata,
			FetchServedModel:    opts.FetchServedModel,
			Timeout:             reqTimeout,
		})
		lastRes = res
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
			logTimeout(attempt + 1)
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

// UnloadEngine invokes the GracefulUnloader capability of the engine driver
// registered for family, cancelling early if exitedCh closes.
func UnloadEngine(ctx context.Context, family, endpoint string, exitedCh <-chan struct{}) bool {
	drv, ok := engine.Lookup(family)
	if !ok {
		return false
	}
	unloader, ok := engine.As[engine.GracefulUnloader](drv)
	if !ok {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithCancel(ctx)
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
	return unloader.UnloadBeforeStop(reqCtx, endpoint) == nil
}
