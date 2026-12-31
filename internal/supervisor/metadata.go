package supervisor

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"strings"
	"time"

	"inferyard/internal/engine"
)

const (
	metadataProbeTimeout  = 500 * time.Millisecond
	metadataProbeMaxBytes = 256 * 1024
)

type ObservedMetadata struct {
	ServedModel   string
	ContextWindow int64
}

type HealthWithMetadataResult struct {
	Health        HealthProbeResult
	ServedModel   string
	ContextWindow int64
}

func ProbeHealthWithMetadata(ctx context.Context, client *http.Client, opts HealthProbeOptions) HealthWithMetadataResult {
	opts.FetchServedModel = true
	res := ProbeHealth(ctx, client, opts)
	out := HealthWithMetadataResult{Health: res, ServedModel: strings.TrimSpace(res.ServedModel)}
	if !res.Ready {
		return out
	}
	meta := ProbeObservedMetadata(ctx, client, opts.Endpoint, opts.Family, out.ServedModel)
	out.ServedModel = cmp.Or(out.ServedModel, meta.ServedModel)
	out.ContextWindow = meta.ContextWindow
	return out
}

func ProbeObservedMetadata(ctx context.Context, client *http.Client, endpoint, family, preferredModel string) ObservedMetadata {
	base := strings.TrimRight(LoopbackEndpoint(endpoint), "/")
	if base == "" {
		return ObservedMetadata{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	out := ObservedMetadata{ServedModel: strings.TrimSpace(preferredModel)}
	primary, fallback := engine.ObservedMetadataProbes(family)
	for _, spec := range primary {
		if out.ContextWindow > 0 {
			break
		}
		if body, ok := fetchMetadataJSON(ctx, client, base+spec.Path); ok {
			out.ContextWindow = parseObservedMetadataSpec(spec.Kind, body, out.ServedModel)
		}
	}
	if out.ServedModel == "" || out.ContextWindow <= 0 {
		if body, ok := fetchMetadataJSON(ctx, client, base+"/v1/models"); ok {
			modelsMeta := ParseObservedModelsPayload(body, out.ServedModel)
			out.ServedModel = cmp.Or(out.ServedModel, modelsMeta.ServedModel)
			if out.ContextWindow <= 0 {
				out.ContextWindow = modelsMeta.ContextWindow
			}
		}
	}
	for _, spec := range fallback {
		if out.ContextWindow > 0 {
			break
		}
		if body, ok := fetchMetadataJSON(ctx, client, base+spec.Path); ok {
			out.ContextWindow = parseObservedMetadataSpec(spec.Kind, body, out.ServedModel)
		}
	}
	return out
}

func parseObservedMetadataSpec(kind string, body []byte, preferredModel string) int64 {
	switch kind {
	case engine.MetadataKindSplashStatus:
		return parseObservedSplashStatus(body)
	case engine.MetadataKindLlamaProps:
		return parseObservedLlamaProps(body)
	case engine.MetadataKindStrataStatus:
		return parseObservedStrataStatus(body)
	case engine.MetadataKindOMLXModelsStatus:
		return parseObservedOMLXModelsStatus(body, preferredModel)
	case engine.MetadataKindMLXVersion:
		return parseObservedVersionContext(body)
	case engine.MetadataKindGenericStatus:
		return cmp.Or(parseObservedSplashStatus(body), parseObservedStrataStatus(body))
	default:
		return 0
	}
}

func fetchMetadataJSON(ctx context.Context, client *http.Client, targetURL string) ([]byte, bool) {
	reqCtx, cancel := context.WithTimeout(ctx, metadataProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, false
	}
	var transport http.RoundTripper
	if client != nil {
		transport = client.Transport
	}
	httpClient := &http.Client{
		Transport: transport,
		Timeout:   metadataProbeTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, metadataProbeMaxBytes+1))
	if err != nil || len(body) == 0 || len(body) > metadataProbeMaxBytes {
		return nil, false
	}
	return body, true
}

func decodeMetadataJSONObject(body []byte) (map[string]any, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, false
	}
	return doc, true
}

func positiveJSONInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		if x > 0 {
			return x
		}
	case int:
		if x > 0 {
			return int64(x)
		}
	case json.Number:
		if n, err := x.Int64(); err == nil && n > 0 {
			return n
		}
		if f, err := x.Float64(); err == nil && f > 0 && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f && f <= float64(math.MaxInt64) {
			return int64(f)
		}
	case float64:
		if x > 0 && !math.IsNaN(x) && !math.IsInf(x, 0) && math.Trunc(x) == x && x <= float64(math.MaxInt64) {
			return int64(x)
		}
	}
	return 0
}

func firstPositiveJSONInt64(m map[string]any, keys ...string) int64 {
	if m == nil {
		return 0
	}
	for _, k := range keys {
		if n := positiveJSONInt64(m[k]); n > 0 {
			return n
		}
	}
	return 0
}

func ParseObservedModelsPayload(body []byte, preferredModel string) ObservedMetadata {
	doc, ok := decodeMetadataJSONObject(body)
	if !ok {
		return ObservedMetadata{}
	}
	items, ok := doc["data"].([]any)
	if !ok || len(items) == 0 {
		return ObservedMetadata{}
	}
	pref := strings.TrimSpace(preferredModel)
	var chosen map[string]any
	for _, raw := range items {
		m, mOK := raw.(map[string]any)
		if !mOK {
			continue
		}
		id, _ := m["id"].(string)
		id = strings.TrimSpace(id)
		if pref != "" && id == pref {
			chosen = m
			break
		}
		if chosen == nil && id != "" {
			chosen = m
		}
	}
	if chosen == nil {
		chosen, _ = items[0].(map[string]any)
	}
	if chosen == nil {
		return ObservedMetadata{}
	}
	id, _ := chosen["id"].(string)
	ctxWindow := firstPositiveJSONInt64(chosen, "context_length", "max_model_len", "max_context_length", "max_context_tokens", "max_context")
	if ctxWindow <= 0 {
		if limit, ok := chosen["limit"].(map[string]any); ok {
			ctxWindow = firstPositiveJSONInt64(limit, "context")
		}
	}
	return ObservedMetadata{
		ServedModel:   strings.TrimSpace(id),
		ContextWindow: ctxWindow,
	}
}

func parseObservedSplashStatus(body []byte) int64 {
	doc, ok := decodeMetadataJSONObject(body)
	if !ok {
		return 0
	}
	if caps, ok := doc["capabilities"].(map[string]any); ok {
		if n := firstPositiveJSONInt64(caps, "max_context_tokens", "max_context"); n > 0 {
			return n
		}
	}
	return firstPositiveJSONInt64(doc, "max_context_tokens", "max_context")
}

func parseObservedLlamaProps(body []byte) int64 {
	doc, ok := decodeMetadataJSONObject(body)
	if !ok {
		return 0
	}
	if dgs, ok := doc["default_generation_settings"].(map[string]any); ok {
		if n := firstPositiveJSONInt64(dgs, "n_ctx"); n > 0 {
			return n
		}
	}
	return firstPositiveJSONInt64(doc, "n_ctx")
}

func parseObservedStrataStatus(body []byte) int64 {
	doc, ok := decodeMetadataJSONObject(body)
	if !ok {
		return 0
	}
	if n := firstPositiveJSONInt64(doc, "max_context", "cache_max_tokens"); n > 0 {
		return n
	}
	if ctxMap, ok := doc["context"].(map[string]any); ok {
		return firstPositiveJSONInt64(ctxMap, "max_positions", "native")
	}
	return 0
}

func parseObservedOMLXModelsStatus(body []byte, preferredModel string) int64 {
	doc, ok := decodeMetadataJSONObject(body)
	if !ok {
		return 0
	}
	items, ok := doc["models"].([]any)
	if !ok || len(items) == 0 {
		return 0
	}
	pref := strings.TrimSpace(preferredModel)
	var chosen map[string]any
	for _, raw := range items {
		m, mOK := raw.(map[string]any)
		if !mOK {
			continue
		}
		id, _ := m["id"].(string)
		if pref != "" && strings.TrimSpace(id) == pref {
			chosen = m
			break
		}
		if chosen == nil && len(items) == 1 {
			chosen = m
		}
	}
	return firstPositiveJSONInt64(chosen, "max_context_window", "model_context_length", "max_model_len", "context_length")
}

func parseObservedVersionContext(body []byte) int64 {
	doc, ok := decodeMetadataJSONObject(body)
	if !ok {
		return 0
	}
	return firstPositiveJSONInt64(doc, "max_model_len", "context_length", "max_context")
}
