package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"inferyard/internal/engines"
	"inferyard/internal/supervisor"
)

const (
	metadataProbeTimeout  = 500 * time.Millisecond
	metadataProbeMaxBytes = 256 * 1024
)

type observedEngineMetadata struct {
	ServedModel   string
	ContextWindow int64
}

type engineProbeOutcome struct {
	health        supervisor.HealthProbeResult
	servedModel   string
	contextWindow int64
}

func gatewayModelEntry(id string, contextWindow int64, agentReady *bool, agentReason string) map[string]any {
	entry := map[string]any{
		"id":       id,
		"object":   "model",
		"owned_by": "inferyard",
	}
	if contextWindow > 0 {
		entry["context_length"] = contextWindow
		entry["max_model_len"] = contextWindow
	}
	if agentReady != nil {
		entry["agent_ready"] = *agentReady
		if r := strings.TrimSpace(agentReason); r != "" {
			entry["agent_reason"] = r
		}
	}
	return entry
}

func buildGatewayModelsPayload(routes []GatewayRoute) []map[string]any {
	var currentCtx int64
	var currentReady *bool
	var currentReason string
	for _, rt := range routes {
		if rt.IsCurrent {
			currentCtx = rt.ContextWindow
			currentReady = rt.AgentReady
			currentReason = rt.AgentReason
			break
		}
	}
	data := make([]map[string]any, 1, len(routes)+1)
	data[0] = gatewayModelEntry(LocalGatewayCurrentModel, currentCtx, currentReady, currentReason)
	for _, rt := range routes {
		data = append(data, gatewayModelEntry(rt.ModelID, rt.ContextWindow, rt.AgentReady, rt.AgentReason))
	}
	return data
}

func (g *LocalGateway) InvalidateUpstream(upstreamBaseURL string) {
	if g != nil && g.responsesBridge != nil {
		g.responsesBridge.InvalidateOrigin(upstreamBaseURL)
	}
}

func (s *Service) invalidateGatewayBridgeForEngineLocked(e *engineEntry) {
	if s == nil || s.localGateway == nil || e == nil {
		return
	}
	rawURL := strings.TrimSpace(e.state.Endpoint)
	if rawURL == "" && e.state.Port >= 1 && e.state.Port <= 65535 {
		rawURL = fmt.Sprintf("http://127.0.0.1:%d", e.state.Port)
	}
	if rawURL == "" {
		return
	}
	if normalized, ok := normalizeGatewayURL(rawURL, true, true); ok {
		s.localGateway.InvalidateUpstream(normalized)
	}
	s.localGateway.InvalidateUpstream(rawURL)
}

func applyObservedEngineState(st *EngineState, servedModel string, contextWindow int64) {
	if st == nil {
		return
	}
	if m := strings.TrimSpace(servedModel); m != "" {
		st.ServedModel = m
	}
	if contextWindow > 0 {
		st.ContextSize = contextWindow
	}
}

func probeEngineHealthWithMetadata(ctx context.Context, client *http.Client, opts supervisor.HealthProbeOptions) engineProbeOutcome {
	opts.FetchServedModel = true
	res := supervisor.ProbeHealth(ctx, client, opts)
	out := engineProbeOutcome{health: res, servedModel: strings.TrimSpace(res.ServedModel)}
	if !res.Ready {
		return out
	}
	meta := probeObservedEngineMetadata(ctx, client, opts.Endpoint, opts.Family, out.servedModel)
	out.servedModel = cmp.Or(out.servedModel, meta.ServedModel)
	out.contextWindow = meta.ContextWindow
	return out
}

func probeObservedEngineMetadata(ctx context.Context, client *http.Client, endpoint, family, preferredModel string) observedEngineMetadata {
	base := strings.TrimRight(supervisor.LoopbackEndpoint(endpoint), "/")
	if base == "" {
		return observedEngineMetadata{}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	fam := strings.TrimSpace(family)
	out := observedEngineMetadata{ServedModel: strings.TrimSpace(preferredModel)}

	switch {
	case fam == "splash":
		if body, ok := fetchMetadataJSON(ctx, client, base+"/status"); ok {
			out.ContextWindow = parseObservedSplashStatus(body)
		}
	case isLlamaFamily(fam):
		if body, ok := fetchMetadataJSON(ctx, client, base+"/props"); ok {
			out.ContextWindow = parseObservedLlamaProps(body)
		}
	case fam == "strata" || fam == "polystrata":
		if body, ok := fetchMetadataJSON(ctx, client, base+"/v1/status"); ok {
			out.ContextWindow = parseObservedStrataStatus(body)
		}
	case fam == "omlx":
		if body, ok := fetchMetadataJSON(ctx, client, base+"/v1/models/status"); ok {
			out.ContextWindow = parseObservedOMLXModelsStatus(body, out.ServedModel)
		}
	}

	if out.ServedModel == "" || out.ContextWindow <= 0 {
		if body, ok := fetchMetadataJSON(ctx, client, base+"/v1/models"); ok {
			modelsMeta := parseObservedModelsPayload(body, out.ServedModel)
			out.ServedModel = cmp.Or(out.ServedModel, modelsMeta.ServedModel)
			if out.ContextWindow <= 0 {
				out.ContextWindow = modelsMeta.ContextWindow
			}
		}
	}

	if out.ContextWindow <= 0 {
		switch {
		case fam == "mlx-lm":
			if body, ok := fetchMetadataJSON(ctx, client, base+"/version"); ok {
				out.ContextWindow = parseObservedVersionContext(body)
			}
		case fam == "":
			if body, ok := fetchMetadataJSON(ctx, client, base+"/status"); ok {
				out.ContextWindow = cmp.Or(parseObservedSplashStatus(body), parseObservedStrataStatus(body))
			}
			if out.ContextWindow <= 0 {
				if body, ok := fetchMetadataJSON(ctx, client, base+"/props"); ok {
					out.ContextWindow = parseObservedLlamaProps(body)
				}
			}
		}
	}

	return out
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

func parseObservedModelsPayload(body []byte, preferredModel string) observedEngineMetadata {
	doc, ok := decodeMetadataJSONObject(body)
	if !ok {
		return observedEngineMetadata{}
	}
	items, ok := doc["data"].([]any)
	if !ok || len(items) == 0 {
		return observedEngineMetadata{}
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
		return observedEngineMetadata{}
	}
	id, _ := chosen["id"].(string)
	ctxWindow := firstPositiveJSONInt64(chosen, "context_length", "max_model_len", "max_context_length", "max_context_tokens", "max_context")
	if ctxWindow <= 0 {
		if limit, ok := chosen["limit"].(map[string]any); ok {
			ctxWindow = firstPositiveJSONInt64(limit, "context")
		}
	}
	return observedEngineMetadata{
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

func defaultServedModelForFamily(family, modelPath string, args []string) string {
	if served := extractServedModelFromArgs(args); served != "" {
		return served
	}
	switch strings.TrimSpace(family) {
	case "mlx-lm":
		return pickStr(engines.MLXArgsUseVLMServer(args), strings.TrimSpace(modelPath), "default_model")
	case "omlx":
		dir := ""
		scanArgFlags(args, func(k, v string, ok bool) {
			if ok && k == "--model-dir" {
				dir = cmp.Or(strings.TrimSpace(v), dir)
			}
		})
		baseOf := func(raw string) string {
			b := filepath.Base(strings.TrimRight(strings.TrimSpace(raw), "/\\"))
			return pickStr(slices.Contains([]string{"", ".", "..", "/", `\`, string(filepath.Separator)}, b), "", b)
		}
		return cmp.Or(baseOf(dir), baseOf(modelPath))
	case "splash":
		modelID := ""
		scanArgFlags(args, func(k, v string, ok bool) {
			if ok && k == "--model" {
				modelID = cmp.Or(strings.TrimSpace(v), modelID)
			}
		})
		return modelID
	}
	return ""
}
