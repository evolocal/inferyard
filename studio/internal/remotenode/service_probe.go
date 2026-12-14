package remotenode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

const (
	defaultServicePortStart    = 48857
	defaultReadyTimeout        = 180 * time.Second
	defaultProbeInterval       = 75 * time.Millisecond
	defaultAdoptedInterval     = 2 * time.Second
	maxProbeBodyBytes          = 65536
	preloadFailureReasonPrefix = "preload_failed:"
	strataUnloadTimeout        = 2 * time.Second
)

var loopbackProbeTransport = &http.Transport{
	Proxy:               nil,
	DisableKeepAlives:   false,
	MaxIdleConns:        4,
	MaxIdleConnsPerHost: 2,
	IdleConnTimeout:     5 * time.Second,
	TLSHandshakeTimeout: 2 * time.Second,
}

var loopbackProbeClient = &http.Client{
	Transport: loopbackProbeTransport,
}

var loopbackUnloadClient = &http.Client{
	Transport: loopbackProbeTransport,
	Timeout:   strataUnloadTimeout,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

func isServicePortAvailable(port int, lanAccess bool) bool {
	hosts := []string{"127.0.0.1"}
	if lanAccess {
		hosts = []string{"127.0.0.1", "0.0.0.0"}
	}
	for _, host := range hosts {
		ln, err := net.Listen("tcp4", fmt.Sprintf("%s:%d", host, port))
		if err != nil {
			return false
		}
		_ = ln.Close()
	}
	return true
}

func servicePortStart() int {
	if raw := strings.TrimSpace(os.Getenv("INFERYARD_SERVICE_PORT_START")); raw != "" {
		if port, err := strconv.Atoi(raw); err == nil && port >= 1024 && port <= 65535 {
			return port
		}
	}
	return defaultServicePortStart
}

func allocateServicePort(reserved map[int]struct{}, lanAccess bool) (int, error) {
	for port := servicePortStart(); port <= 65535; port++ {
		if _, used := reserved[port]; used {
			continue
		}
		if isServicePortAvailable(port, lanAccess) {
			return port, nil
		}
	}
	return 0, errors.New("no free loopback port")
}

func probeHTTPGet(ctx context.Context, rawURL string, timeout time.Duration) (int, []byte) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil
	}
	resp, err := loopbackProbeClient.Do(req)
	if err != nil {
		return 0, nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxProbeBodyBytes))
	return resp.StatusCode, body
}

func isStrataServiceFamily(family string) bool {
	fam := strings.TrimSpace(family)
	return strings.EqualFold(fam, "strata") ||
		strings.EqualFold(fam, "polystrata") ||
		strings.EqualFold(fam, "polystrata-server")
}

func unloadStrataService(ctx context.Context, port int) bool {
	if port <= 0 {
		return false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, strataUnloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(
		reqCtx,
		http.MethodPost,
		fmt.Sprintf("http://127.0.0.1:%d/unload", port),
		strings.NewReader("{}"),
	)
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := loopbackUnloadClient.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func extractServedModel(body []byte) string {
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &payload) != nil || len(payload.Data) == 0 {
		return ""
	}
	return strings.TrimSpace(payload.Data[0].ID)
}

func probeServedModelOnce(ctx context.Context, port int, timeout time.Duration) string {
	status, body := probeHTTPGet(ctx, fmt.Sprintf("http://127.0.0.1:%d/v1/models", port), timeout)
	if status != http.StatusOK {
		return ""
	}
	return extractServedModel(body)
}

func formatRemotePreloadFailureItem(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		if len(x) == 0 {
			return ""
		}
		for _, k := range []string{"error", "message", "detail", "reason"} {
			if s, ok := x[k].(string); ok && strings.TrimSpace(s) != "" {
				if m, _ := x["model"].(string); strings.TrimSpace(m) != "" {
					return strings.TrimSpace(m) + ": " + strings.TrimSpace(s)
				}
				return strings.TrimSpace(s)
			}
		}
		if raw, err := json.Marshal(x); err == nil {
			return string(raw)
		}
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func formatRemotePreloadFailureSlice(items []any, fallback string) string {
	if len(items) == 0 {
		return ""
	}
	parts := make([]string, 0, len(items))
	for _, item := range items {
		if s := formatRemotePreloadFailureItem(item); s != "" {
			parts = append(parts, s)
		}
	}
	joined := strings.Join(parts, "; ")
	if joined == "" {
		joined = fallback
	}
	return sanitizeDiagnosticLine(joined, 400)
}

func formatRemotePreloadFailureMap(entries map[string]any) string {
	if len(entries) == 0 {
		return ""
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		if s := formatRemotePreloadFailureItem(entries[k]); s != "" {
			parts = append(parts, k+": "+s)
		} else {
			parts = append(parts, k)
		}
	}
	return sanitizeDiagnosticLine(strings.Join(parts, "; "), 400)
}

func formatRemotePreloadFailures(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}
	var val any
	if json.Unmarshal(trimmed, &val) != nil {
		return sanitizeDiagnosticLine(string(trimmed), 400)
	}
	switch v := val.(type) {
	case nil:
		return ""
	case bool:
		if v {
			return "preload failed"
		}
		return ""
	case string:
		return sanitizeDiagnosticLine(v, 400)
	case []any:
		return formatRemotePreloadFailureSlice(v, string(trimmed))
	case map[string]any:
		return formatRemotePreloadFailureMap(v)
	default:
		return sanitizeDiagnosticLine(fmt.Sprint(v), 400)
	}
}

func parseHealthJSONFields(body []byte) (map[string]json.RawMessage, bool) {
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(trimmed, &fields) != nil {
		return nil, false
	}
	_, hasModelReady := fields["model_ready"]
	_, hasPreloadInProgress := fields["preload_in_progress"]
	_, hasPreloadFailures := fields["preload_failures"]
	if hasModelReady || hasPreloadInProgress || hasPreloadFailures || jsonStringField(fields, "service") == "strata" {
		return fields, true
	}
	return nil, false
}

func jsonBoolField(fields map[string]json.RawMessage, key string) (val, present, valid bool) {
	raw, ok := fields[key]
	if !ok {
		return false, false, false
	}
	if json.Unmarshal(raw, &val) != nil {
		return false, true, false
	}
	return val, true, true
}

func jsonStringField(fields map[string]json.RawMessage, key string) string {
	raw, ok := fields[key]
	if !ok {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func inspectHealthPayload(body []byte) (handled, ready bool, loadedModel, preloadErr string) {
	fields, ok := parseHealthJSONFields(body)
	if !ok {
		return false, false, "", ""
	}
	if jsonStringField(fields, "service") == "strata" {
		loaded, present, valid := jsonBoolField(fields, "loaded")
		return true, present && valid && loaded, "", ""
	}
	if raw, hasFailures := fields["preload_failures"]; hasFailures {
		if detail := formatRemotePreloadFailures(raw); detail != "" {
			return true, false, "", detail
		}
	}
	if inProg, present, valid := jsonBoolField(fields, "preload_in_progress"); present && valid && inProg {
		return true, false, "", ""
	}
	if mr, present, valid := jsonBoolField(fields, "model_ready"); present && (!valid || !mr) {
		return true, false, "", ""
	}
	return true, true, jsonStringField(fields, "loaded_model"), ""
}

func probeServiceDetailedWithMode(
	ctx context.Context, port int, timeout time.Duration, skipHealth bool,
) (ready bool, served, fatalErr string, healthUnsupported bool) {
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	if skipHealth {
		mStatus, mBody := probeHTTPGet(ctx, base+"/v1/models", timeout)
		if mStatus == http.StatusOK {
			return true, extractServedModel(mBody), "", true
		}
		return false, "", "", true
	}
	status, body := probeHTTPGet(ctx, base+"/health", timeout)
	if status == http.StatusOK {
		if handled, ok, loadedModel, preloadErr := inspectHealthPayload(body); handled {
			if preloadErr != "" {
				return false, "", preloadErr, false
			}
			if !ok {
				return false, "", "", false
			}
			if loadedModel != "" {
				return true, loadedModel, "", false
			}
			return true, probeServedModelOnce(ctx, port, timeout), "", false
		}
		return true, probeServedModelOnce(ctx, port, timeout), "", false
	}
	if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
		mStatus, mBody := probeHTTPGet(ctx, base+"/v1/models", timeout)
		if mStatus == http.StatusOK {
			return true, extractServedModel(mBody), "", true
		}
		return false, "", "", true
	}
	return false, "", "", false
}

func probeServiceDetailed(ctx context.Context, port int, timeout time.Duration) (bool, string, string) {
	ready, served, fatalErr, _ := probeServiceDetailedWithMode(ctx, port, timeout, false)
	return ready, served, fatalErr
}

func probeServiceOnce(ctx context.Context, port int, timeout time.Duration) (bool, string) {
	ready, served, _ := probeServiceDetailed(ctx, port, timeout)
	return ready, served
}

func waitForServiceReady(
	ctx context.Context,
	port int,
	isAlive func() bool,
	timeout time.Duration,
	interval time.Duration,
) (bool, string, string) {
	if timeout < 50*time.Millisecond {
		timeout = 50 * time.Millisecond
	}
	if interval <= 0 {
		interval = defaultProbeInterval
	}
	deadline := time.Now().Add(timeout)
	backoff := []time.Duration{
		5 * time.Millisecond,
		10 * time.Millisecond,
		25 * time.Millisecond,
		50 * time.Millisecond,
		75 * time.Millisecond,
	}
	healthUnsupported := false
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
		reqTimeout := min(1500*time.Millisecond, max(remaining, 100*time.Millisecond))
		ready, served, fatalErr, unsupported := probeServiceDetailedWithMode(ctx, port, reqTimeout, healthUnsupported)
		if unsupported {
			healthUnsupported = true
		}
		if fatalErr != "" {
			return false, "", preloadFailureReasonPrefix + fatalErr
		}
		if ready {
			return true, served, ""
		}
		if !isAlive() {
			return false, "", "exited"
		}
		remaining = time.Until(deadline)
		if remaining <= 0 {
			return false, "", "timeout"
		}
		step := min(backoff[min(attempt, len(backoff)-1)], interval, remaining)
		if !sleepWithContext(ctx, step) {
			return false, "", "cancelled"
		}
	}
}

var (
	ansiEscapePattern    = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]`)
	secretFlagPattern    = regexp.MustCompile(`(?i)(^|[^\w-])(--[A-Za-z0-9_-]*(?:token|key|secret|password|passwd|auth|credential)[A-Za-z0-9_-]*|-hft|-k)(=|\s+)(?:"[^"\n]*"|'[^'\n]*'|[^\s'"]+)`)
	urlCredsPattern      = regexp.MustCompile(`([A-Za-z][A-Za-z0-9+.-]*://)([^/\s@'"]+@)`)
	authHeaderPattern    = regexp.MustCompile(`(?i)\b(Authorization\s*:\s*(?:(?:Bearer|Basic)\s+)?)([^\s,'";]+)`)
	bearerBasicPattern   = regexp.MustCompile(`(?i)\b(Bearer|Basic)(\s+)([^\s,'";]+)`)
	providerTokenPattern = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{8,}|hf_[A-Za-z0-9]{8,}|gh[pousr]_[A-Za-z0-9]{8,})\b`)
)

func redactSensitiveText(text string) string {
	if text == "" {
		return ""
	}
	text = secretFlagPattern.ReplaceAllString(text, `${1}${2}${3}***`)
	text = urlCredsPattern.ReplaceAllString(text, `${1}***@`)
	text = authHeaderPattern.ReplaceAllString(text, `${1}***`)
	text = bearerBasicPattern.ReplaceAllString(text, `${1}${2}***`)
	return providerTokenPattern.ReplaceAllString(text, `***`)
}

func sanitizeDiagnosticLine(raw string, limit int) string {
	text := strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n")
	text = ansiEscapePattern.ReplaceAllString(text, "")
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if r == '\n' || r == '\t' || !unicode.IsControl(r) {
			b.WriteRune(r)
		}
	}
	redacted := redactSensitiveText(b.String())
	single := strings.Join(strings.Fields(redacted), " ")
	if limit > 0 && len(single) > limit {
		return single[:limit]
	}
	return single
}

func sanitizedLogTail(logPath string, maxLines int) []string {
	if logPath == "" || maxLines <= 0 {
		return nil
	}
	raw, err := readLogTail(logPath, defaultServiceLogLimitBytes)
	if err != nil || raw == "" {
		return nil
	}
	lines := strings.Split(raw, "\n")
	if len(lines) > 80 {
		lines = lines[len(lines)-80:]
	}
	cleaned := make([]string, 0, len(lines))
	for _, line := range lines {
		sanitized := sanitizeDiagnosticLine(line, 512)
		if sanitized == "" {
			continue
		}
		cleaned = append(cleaned, sanitized)
	}
	if len(cleaned) > maxLines {
		cleaned = cleaned[len(cleaned)-maxLines:]
	}
	return cleaned
}
