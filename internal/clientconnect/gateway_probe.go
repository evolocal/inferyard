package clientconnect

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	DefaultGatewayPort  = 11435
	MaxGatewayPort      = 11445
	DefaultCurrentModel = "current"
)

const (
	gatewayScanPortTimeout     = 300 * time.Millisecond
	gatewayExplicitProbeTimout = 2 * time.Second
	gatewayProbeMaxBodyBytes   = 1 << 20
)

type gatewayProbeOptions struct {
	client    *http.Client
	host      string
	startPort int
	endPort   int
}

type gatewayHealthPayload struct {
	Status        string        `json:"status"`
	Running       bool          `json:"running"`
	Port          int           `json:"port"`
	BaseURL       string        `json:"base_url"`
	CurrentModel  string        `json:"current_model"`
	CurrentReady  bool          `json:"current_ready"`
	CurrentTarget *GatewayRoute `json:"current_target"`
	RouteCount    int           `json:"route_count"`
}

func newLoopbackHTTPClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout: timeout,
			}).DialContext,
			DisableKeepAlives: true,
		},
	}
}

func ProbeLocalGateway(ctx context.Context, explicitURL string) (GatewayInfo, error) {
	return probeLocalGatewayWithOptions(ctx, explicitURL, gatewayProbeOptions{})
}

func probeLocalGatewayWithOptions(ctx context.Context, explicitURL string, opts gatewayProbeOptions) (GatewayInfo, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return GatewayInfo{}, err
	}

	trimmed := strings.TrimSpace(explicitURL)
	if trimmed != "" {
		origin, baseURL, err := normalizeGatewayURL(trimmed)
		if err != nil {
			return GatewayInfo{}, err
		}
		client := opts.client
		if client == nil {
			client = newLoopbackHTTPClient(gatewayExplicitProbeTimout)
		}
		health, healthErr := fetchGatewayHealth(ctx, client, origin+"/health", gatewayExplicitProbeTimout)
		models, modelsErr := fetchGatewayModels(ctx, client, baseURL+"/models", gatewayExplicitProbeTimout)
		if modelsErr != nil {
			return GatewayInfo{}, fmt.Errorf("clientconnect: gateway at %s is unreachable: %w", baseURL, modelsErr)
		}
		var hp *gatewayHealthPayload
		if healthErr == nil && (strings.EqualFold(strings.TrimSpace(health.Status), "ok") || health.Running) {
			hp = &health
		}
		return buildProbedGatewayInfo(baseURL, hp, models), nil
	}

	host := cmp.Or(strings.TrimSpace(opts.host), "127.0.0.1")
	startPort := opts.startPort
	if startPort <= 0 {
		startPort = DefaultGatewayPort
	}
	endPort := opts.endPort
	if endPort <= 0 {
		endPort = MaxGatewayPort
	}
	if endPort < startPort {
		endPort = startPort
	}

	client := opts.client
	if client == nil {
		client = newLoopbackHTTPClient(gatewayScanPortTimeout)
	}

	var lastModelsErr error
	for port := startPort; port <= endPort; port++ {
		if err := ctx.Err(); err != nil {
			return GatewayInfo{}, err
		}
		origin := fmt.Sprintf("http://%s", net.JoinHostPort(host, fmt.Sprintf("%d", port)))
		health, err := fetchGatewayHealth(ctx, client, origin+"/health", gatewayScanPortTimeout)
		if err != nil {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(health.Status), "ok") || !health.Running || strings.TrimSpace(health.BaseURL) == "" {
			continue
		}
		baseURL := strings.TrimRight(strings.TrimSpace(health.BaseURL), "/")
		models, err := fetchGatewayModels(ctx, client, baseURL+"/models", gatewayScanPortTimeout)
		if err != nil {
			lastModelsErr = fmt.Errorf("clientconnect: gateway at %s failed /models probe: %w", baseURL, err)
			continue
		}
		return buildProbedGatewayInfo(baseURL, &health, models), nil
	}
	if lastModelsErr != nil {
		return GatewayInfo{}, lastModelsErr
	}

	return GatewayInfo{}, fmt.Errorf("clientconnect: no running InferYard local gateway found on %s:%d-%d", host, startPort, endPort)
}

func normalizeGatewayURL(raw string) (origin string, baseURL string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", errors.New("clientconnect: empty gateway URL")
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	u, err := url.Parse(s)
	if err != nil {
		return "", "", fmt.Errorf("clientconnect: invalid gateway URL %q: %w", raw, err)
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if (scheme != "http" && scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return "", "", fmt.Errorf("clientconnect: gateway URL %q must be an http(s) URL with a host", raw)
	}
	path := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(path, "/v1") {
		originPath := strings.TrimSuffix(path, "/v1")
		origin = fmt.Sprintf("%s://%s%s", scheme, u.Host, originPath)
		baseURL = fmt.Sprintf("%s://%s%s", scheme, u.Host, path)
		return origin, baseURL, nil
	}
	origin = fmt.Sprintf("%s://%s%s", scheme, u.Host, path)
	baseURL = origin + "/v1"
	return origin, baseURL, nil
}

func fetchGatewayHealth(ctx context.Context, client *http.Client, endpoint string, timeout time.Duration) (gatewayHealthPayload, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return gatewayHealthPayload{}, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return gatewayHealthPayload{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return gatewayHealthPayload{}, fmt.Errorf("GET %s returned status %d", endpoint, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, gatewayProbeMaxBodyBytes))
	if err != nil {
		return gatewayHealthPayload{}, err
	}
	var payload gatewayHealthPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return gatewayHealthPayload{}, err
	}
	return payload, nil
}

type probedModel struct {
	ID            string
	ContextWindow int64
	AgentReady    *bool
	AgentReason   string
}

func parseOptionalInt64(raw json.RawMessage) int64 {
	b := bytes.TrimSpace(raw)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		return 0
	}
	var n int64
	if err := json.Unmarshal(b, &n); err == nil && n > 0 {
		return n
	}
	var f float64
	if err := json.Unmarshal(b, &f); err == nil && f > 0 {
		return int64(f)
	}
	return 0
}

func firstPositiveInt64(vals ...int64) int64 {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func isInferYardGatewayHealth(h *gatewayHealthPayload) bool {
	if h == nil || !h.Running {
		return false
	}
	return strings.TrimSpace(h.BaseURL) != "" || strings.TrimSpace(h.CurrentModel) != ""
}

func fetchGatewayModels(ctx context.Context, client *http.Client, endpoint string, timeout time.Duration) ([]probedModel, error) {
	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s returned status %d", endpoint, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, gatewayProbeMaxBodyBytes))
	if err != nil {
		return nil, err
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		return nil, err
	}
	if top == nil {
		return nil, fmt.Errorf("GET %s returned non-object JSON payload", endpoint)
	}
	rawData, hasData := top["data"]
	if !hasData {
		return nil, fmt.Errorf("GET %s response missing data array", endpoint)
	}
	if trimmedData := bytes.TrimSpace(rawData); len(trimmedData) == 0 || trimmedData[0] != '[' {
		return nil, fmt.Errorf("GET %s response data field is not a JSON array", endpoint)
	}
	var items []struct {
		ID            string          `json:"id"`
		ContextWindow json.RawMessage `json:"context_window"`
		ContextLength json.RawMessage `json:"context_length"`
		MaxModelLen   json.RawMessage `json:"max_model_len"`
		AgentReady    *bool           `json:"agent_ready"`
		AgentReason   string          `json:"agent_reason"`
		Limit         *struct {
			Context json.RawMessage `json:"context"`
		} `json:"limit"`
	}
	if err := json.Unmarshal(rawData, &items); err != nil {
		return nil, err
	}
	out := make([]probedModel, 0, len(items))
	for _, item := range items {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		var limitCtx int64
		if item.Limit != nil {
			limitCtx = parseOptionalInt64(item.Limit.Context)
		}
		ctxWindow := firstPositiveInt64(
			parseOptionalInt64(item.ContextWindow),
			parseOptionalInt64(item.ContextLength),
			parseOptionalInt64(item.MaxModelLen),
			limitCtx,
		)
		out = append(out, probedModel{
			ID:            id,
			ContextWindow: ctxWindow,
			AgentReady:    item.AgentReady,
			AgentReason:   strings.TrimSpace(item.AgentReason),
		})
	}
	return out, nil
}

func buildProbedGatewayInfo(baseURL string, health *gatewayHealthPayload, models []probedModel) GatewayInfo {
	var currentTarget *GatewayRoute
	var currentTargetID string
	if health != nil && health.CurrentTarget != nil {
		ct := *health.CurrentTarget
		ct.ModelID = strings.TrimSpace(ct.ModelID)
		if ct.ModelID != "" {
			if strings.TrimSpace(ct.UpstreamModel) == "" {
				ct.UpstreamModel = ct.ModelID
			}
			ct.IsCurrent = true
			currentTarget = &ct
			currentTargetID = ct.ModelID
		}
	}

	hasCurrentAlias := false
	var currentAliasCtx int64
	var currentAliasReady *bool
	var currentAliasReason string
	seen := make(map[string]int, len(models)+1)
	routes := make([]GatewayRoute, 0, len(models))
	for _, item := range models {
		id := strings.TrimSpace(item.ID)
		if id == "" {
			continue
		}
		if id == DefaultCurrentModel {
			hasCurrentAlias = true
			if item.ContextWindow > 0 && currentAliasCtx <= 0 {
				currentAliasCtx = item.ContextWindow
			}
			if item.AgentReady != nil && currentAliasReady == nil {
				v := *item.AgentReady
				currentAliasReady = &v
				currentAliasReason = item.AgentReason
			}
			continue
		}
		if idx, dup := seen[id]; dup {
			if routes[idx].ContextWindow <= 0 && item.ContextWindow > 0 {
				routes[idx].ContextWindow = item.ContextWindow
			}
			if routes[idx].AgentReady == nil && item.AgentReady != nil {
				v := *item.AgentReady
				routes[idx].AgentReady = &v
				routes[idx].AgentReason = item.AgentReason
			}
			continue
		}
		seen[id] = len(routes)
		if currentTarget != nil && id == currentTargetID {
			rt := *currentTarget
			if rt.ContextWindow <= 0 && item.ContextWindow > 0 {
				rt.ContextWindow = item.ContextWindow
			}
			if rt.AgentReady == nil && item.AgentReady != nil {
				v := *item.AgentReady
				rt.AgentReady = &v
				rt.AgentReason = item.AgentReason
			}
			routes = append(routes, rt)
			continue
		}
		var ar *bool
		if item.AgentReady != nil {
			v := *item.AgentReady
			ar = &v
		}
		routes = append(routes, GatewayRoute{
			ModelID:       id,
			UpstreamModel: id,
			ContextWindow: item.ContextWindow,
			AgentReady:    ar,
			AgentReason:   item.AgentReason,
			IsCurrent:     id == currentTargetID,
		})
	}
	if currentTarget != nil && currentTargetID != DefaultCurrentModel {
		if _, exists := seen[currentTargetID]; !exists {
			rt := *currentTarget
			if rt.ContextWindow <= 0 && currentAliasCtx > 0 {
				rt.ContextWindow = currentAliasCtx
			}
			if rt.AgentReady == nil && currentAliasReady != nil {
				v := *currentAliasReady
				rt.AgentReady = &v
				rt.AgentReason = currentAliasReason
			}
			routes = append([]GatewayRoute{rt}, routes...)
		}
	}

	currentModel := ""
	if health != nil {
		currentModel = strings.TrimSpace(health.CurrentModel)
	}
	if currentModel == "" {
		if hasCurrentAlias || len(routes) == 0 {
			currentModel = DefaultCurrentModel
		} else {
			currentModel = routes[0].ModelID
			if currentTargetID == "" {
				routes[0].IsCurrent = true
			}
		}
	}

	var gwCtx int64
	var gwAgentReady *bool
	var gwAgentReason string
	if currentTarget != nil {
		if currentTarget.ContextWindow > 0 {
			gwCtx = currentTarget.ContextWindow
		}
		if currentTarget.AgentReady != nil {
			v := *currentTarget.AgentReady
			gwAgentReady = &v
			gwAgentReason = currentTarget.AgentReason
		}
	}
	for _, r := range routes {
		if r.IsCurrent {
			if gwCtx <= 0 && r.ContextWindow > 0 {
				gwCtx = r.ContextWindow
			}
			if gwAgentReady == nil && r.AgentReady != nil {
				v := *r.AgentReady
				gwAgentReady = &v
				gwAgentReason = r.AgentReason
			}
			break
		}
	}
	if gwCtx <= 0 && currentAliasCtx > 0 {
		gwCtx = currentAliasCtx
	}
	if gwAgentReady == nil && currentAliasReady != nil {
		v := *currentAliasReady
		gwAgentReady = &v
		gwAgentReason = currentAliasReason
	}
	if gwCtx <= 0 && len(routes) > 0 && routes[0].ContextWindow > 0 {
		gwCtx = routes[0].ContextWindow
	}

	return GatewayInfo{
		BaseURL:            strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		Running:            true,
		CurrentModel:       currentModel,
		ContextWindow:      gwCtx,
		AgentReady:         gwAgentReady,
		AgentReason:        gwAgentReason,
		Routes:             routes,
		IsInferYardGateway: isInferYardGatewayHealth(health),
	}
}
