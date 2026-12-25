package agentbench

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"inferyard/internal/logging"
)

const (
	calibrationSampleBytes = 4096
	defaultBytesPerToken   = 3.2
	minSaneBytesPerToken   = 0.5
	maxSaneBytesPerToken   = 16.0
)

// CalibrateTokenizer probes the upstream engine directly (bypassing the observing proxy)
// to estimate bytes-per-token on a deterministic 4,096-byte mixed code, Chinese, and log payload.
func CalibrateTokenizer(
	ctx context.Context,
	upstreamBaseURL, authToken, servedModel string,
	client *http.Client,
) CalibrationResult {
	sample := buildCalibrationSample()
	res := CalibrationResult{
		Source:        CalibrationSourceHeuristic,
		SampleBytes:   len(sample),
		BytesPerToken: defaultBytesPerToken,
	}
	base := strings.TrimRight(strings.TrimSpace(upstreamBaseURL), "/")
	if base == "" {
		return res
	}
	origin := strings.TrimSuffix(base, "/v1")
	v1Base := base
	if !strings.HasSuffix(base, "/v1") {
		v1Base = base + "/v1"
	}
	if ctx == nil {
		ctx = context.Background()
	}
	httpClient := client
	if httpClient == nil {
		httpClient = &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				Proxy:       nil,
				DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
			},
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	var lastEndpoint string
	var lastStatus int
	var lastErr error
	for _, tokEndpoint := range []string{origin + "/tokenize", v1Base + "/tokenize"} {
		tokens, status, pErr := probeTokenizeEndpoint(ctx, httpClient, tokEndpoint, authToken, sample)
		if pErr == nil {
			if bpt, valid := computeBytesPerToken(len(sample), tokens); valid {
				res.Source = CalibrationSourceTokenize
				res.SampleTokens = int64Ptr(tokens)
				res.BytesPerToken = bpt
				return res
			}
			pErr = fmt.Errorf("out-of-range tokenize count: %d", tokens)
		}
		lastEndpoint, lastStatus, lastErr = tokEndpoint, status, pErr
	}

	chatEndpoint := v1Base + "/chat/completions"
	if tokens, status, pErr := probeChatCompletionTokens(ctx, httpClient, chatEndpoint, authToken, servedModel, sample); pErr == nil {
		if bpt, valid := computeBytesPerToken(len(sample), tokens); valid {
			res.Source = CalibrationSourceChatProbe
			res.SampleTokens = int64Ptr(tokens)
			res.BytesPerToken = bpt
			return res
		}
		lastEndpoint, lastStatus, lastErr = chatEndpoint, status, fmt.Errorf("out-of-range prompt_tokens: %d", tokens)
	} else {
		lastEndpoint, lastStatus, lastErr = chatEndpoint, status, pErr
	}

	logging.Component("agentbench").Warn("agentbench_calibration_heuristic_fallback",
		"upstream", base,
		"served_model", servedModel,
		"fallback_bytes_per_token", defaultBytesPerToken,
		"endpoint", lastEndpoint,
		"http_status", lastStatus,
		"error", lastErr,
	)
	return res
}

// ComputeSeedPromptBytes computes the Turn-1 user prompt byte budget so that driver
// overhead plus prompt lands cleanly at targetStartTokens without overflowing contextTier.
func ComputeSeedPromptBytes(targetStartTokens, contextTier int64, driverBaseBytes int, bytesPerToken float64) int {
	if bytesPerToken < minSaneBytesPerToken || bytesPerToken > maxSaneBytesPerToken || math.IsNaN(bytesPerToken) {
		bytesPerToken = defaultBytesPerToken
	}
	if targetStartTokens <= 0 {
		return 0
	}
	headroom := max(int64(4096), contextTier/16)
	maxSafeTokens := targetStartTokens
	if contextTier > 0 {
		if contextTier > headroom {
			maxSafeTokens = min(targetStartTokens, contextTier-headroom)
		} else {
			maxSafeTokens = min(targetStartTokens, contextTier*3/4)
		}
	}
	desired := int(math.Round(float64(maxSafeTokens)*bytesPerToken)) - driverBaseBytes
	if desired < 0 {
		return 0
	}
	return desired
}

func probeTokenizeEndpoint(
	ctx context.Context,
	client *http.Client,
	endpoint, authToken, sample string,
) (int64, int, error) {
	body, err := json.Marshal(map[string]any{"content": sample})
	if err != nil {
		return 0, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return 0, resp.StatusCode, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, resp.StatusCode, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return 0, resp.StatusCode, err
	}
	if toks, ok := obj["tokens"].([]any); ok && len(toks) > 0 {
		return int64(len(toks)), resp.StatusCode, nil
	}
	for _, key := range []string{"count", "token_count", "n_tokens"} {
		if v, ok := jsonNumberAsInt64(obj[key]); ok && v > 0 {
			return v, resp.StatusCode, nil
		}
	}
	return 0, resp.StatusCode, fmt.Errorf("missing token count in response")
}

func probeChatCompletionTokens(
	ctx context.Context,
	client *http.Client,
	endpoint, authToken, servedModel, sample string,
) (int64, int, error) {
	payload := map[string]any{
		"model":      servedModel,
		"max_tokens": 1,
		"stream":     false,
		"messages": []map[string]any{
			{"role": "user", "content": sample},
		},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if authToken != "" {
		req.Header.Set("Authorization", "Bearer "+authToken)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return 0, resp.StatusCode, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, resp.StatusCode, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil {
		return 0, resp.StatusCode, err
	}
	usage, ok := obj["usage"].(map[string]any)
	if !ok {
		return 0, resp.StatusCode, fmt.Errorf("missing usage object in chat probe response")
	}
	for _, key := range []string{"prompt_tokens", "input_tokens"} {
		if v, ok := jsonNumberAsInt64(usage[key]); ok && v > 0 {
			return v, resp.StatusCode, nil
		}
	}
	return 0, resp.StatusCode, fmt.Errorf("missing prompt_tokens in chat probe usage")
}

func computeBytesPerToken(sampleBytes int, tokens int64) (float64, bool) {
	if sampleBytes <= 0 || tokens <= 0 {
		return 0, false
	}
	bpt := float64(sampleBytes) / float64(tokens)
	if math.IsNaN(bpt) || math.IsInf(bpt, 0) || bpt < minSaneBytesPerToken || bpt > maxSaneBytesPerToken {
		return 0, false
	}
	return math.Round(bpt*1000) / 1000, true
}

func jsonNumberAsInt64(v any) (int64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return int64(x), true
	case int64:
		return x, true
	case int:
		return int64(x), true
	case json.Number:
		n, err := x.Int64()
		return n, err == nil
	default:
		return 0, false
	}
}

func buildCalibrationSample() string {
	blocks := []string{
		"# InferYard Calibration Sample — 混合代码、中文排障记录与结构化日志\n",
		"```python\ndef build_cache_key(tenant_id: str, prefix_version: str, route_key: str) -> str:\n    return f\"{tenant_id}:{prefix_version}:{route_key}\"\n```\n",
		"2026-12-24T08:12:04.118Z level=WARN module=cache_router tenant=prod-cn-east prefix_hit=0.042 reason=volatile_timestamp_in_key latency_ms=1482.6\n",
		"排障纪要：在 128K–200K 上下文窗口下，若前缀键混入毫秒级时间戳，多轮工具调用无法命中 KV Cache，导致每轮退化为全量冷预填充。\n",
		"```json\n{\"service\":\"inferyard-router\",\"max_retries\":3,\"retry_backoff_ms\":250,\"request_timeout_ms\":30000,\"quota\":{\"used\":48210,\"limit\":204800}}\n```\n",
		"```go\nfunc isWithinBudget(used, limit int64) bool {\n\tif limit < 0 || used < 0 {\n\t\treturn false\n\t}\n\treturn used <= limit\n}\n```\n",
		"2026-12-24T08:12:09.503Z level=ERROR module=quota_guard request_id=req_9a72c41e used=12040 limit=131072 action=reject_inverted_predicate\n",
		"验证步骤：检查配置重试上限、前缀路由键稳定性与配额边界判断，并在修复后运行本地 POSIX 校验脚本确认全部断言通过。\n",
	}
	var b strings.Builder
	b.Grow(calibrationSampleBytes + 128)
	idx := 0
	for b.Len() < calibrationSampleBytes {
		b.WriteString(blocks[idx%len(blocks)])
		idx++
	}
	raw := b.String()
	if len(raw) > calibrationSampleBytes {
		cut := calibrationSampleBytes
		for cut > 0 && !utf8.RuneStart(raw[cut]) {
			cut--
		}
		raw = raw[:cut]
		if pad := calibrationSampleBytes - len(raw); pad > 0 {
			raw += strings.Repeat(" ", pad)
		}
	}
	return raw
}
