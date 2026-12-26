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

// Local gateway discovery defaults matching InferYard Studio's loopback gateway.
const (
	DefaultGatewayPort  = 11435
	MaxGatewayPort      = 11445
	DefaultCurrentModel = "current"
)

const (
	gatewayScanPortTimeout     = 300 * time.Millisecond
	gatewayExplicitProbeTimout = 2 * time.Second
	gatewayProbeMaxBodyBytes   = 1 << 20 // 1 MiB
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

// ProbeLocalGateway discovers InferYard's running local gateway or probes an explicit URL.
// All HTTP probes use a loopback-safe client with Proxy disabled.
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

func fetchGatewayModels(ctx context.Context, client *http.Client, endpoint string, timeout time.Duration) ([]string, error) {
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
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rawData, &items); err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(items))
	for _, item := range items {
		if id := strings.TrimSpace(item.ID); id != "" {
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func buildProbedGatewayInfo(baseURL string, health *gatewayHealthPayload, modelIDs []string) GatewayInfo {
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
	seen := make(map[string]struct{}, len(modelIDs)+1)
	routes := make([]GatewayRoute, 0, len(modelIDs))
	for _, rawID := range modelIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if id == DefaultCurrentModel {
			hasCurrentAlias = true
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		if currentTarget != nil && id == currentTargetID {
			routes = append(routes, *currentTarget)
			continue
		}
		routes = append(routes, GatewayRoute{
			ModelID:       id,
			UpstreamModel: id,
			IsCurrent:     id == currentTargetID,
		})
	}
	if currentTarget != nil && currentTargetID != DefaultCurrentModel {
		if _, exists := seen[currentTargetID]; !exists {
			routes = append([]GatewayRoute{*currentTarget}, routes...)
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

	return GatewayInfo{
		BaseURL:      strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		Running:      true,
		CurrentModel: currentModel,
		Routes:       routes,
	}
}
