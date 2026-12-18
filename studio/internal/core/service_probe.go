package core

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const serviceProbeTimeout = 15 * time.Second

type ServiceTestResult struct {
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code"`
	LatencyMs  int64  `json:"latency_ms"`
	Reply      string `json:"reply,omitempty"`
	Error      string `json:"error,omitempty"`
}

func (s *Service) TestServiceEndpoint(ctx context.Context, baseURL, model string) ServiceTestResult {
	return TestServiceEndpoint(ctx, baseURL, model)
}

func buildServiceTestRequest(ctx context.Context, baseURL, model string) (*http.Request, context.CancelFunc, string) {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmed == "" {
		return nil, nil, "base URL is required"
	}
	trimmed = localHealthEndpoint(trimmed)
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, nil, "invalid base URL"
	}
	body, err := json.Marshal(map[string]any{
		"model": strings.TrimSpace(model), "messages": []map[string]string{{"role": "user", "content": "Reply OK"}},
		"max_tokens": 16, "temperature": 0,
	})
	if err != nil {
		return nil, nil, err.Error()
	}
	reqCtx, cancel := context.WithTimeout(ctx, serviceProbeTimeout)
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, trimmed+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		cancel()
		return nil, nil, err.Error()
	}
	req.Header.Set("Content-Type", "application/json")
	return req, cancel, ""
}

func TestServiceEndpoint(ctx context.Context, baseURL, model string) ServiceTestResult {
	req, cancel, errMsg := buildServiceTestRequest(ctx, baseURL, model)
	if errMsg != "" {
		return ServiceTestResult{Error: errMsg}
	}
	defer cancel()
	client := &http.Client{Timeout: serviceProbeTimeout}
	start := time.Now()
	resp, err := client.Do(req)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return ServiceTestResult{LatencyMs: latency, Error: err.Error()}
	}
	defer resp.Body.Close()
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if readErr != nil {
		return ServiceTestResult{StatusCode: resp.StatusCode, LatencyMs: latency, Error: readErr.Error()}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := strings.TrimSpace(string(raw))
		if len(msg) > 240 {
			msg = msg[:240]
		}
		return ServiceTestResult{StatusCode: resp.StatusCode, LatencyMs: latency, Error: cmp.Or(msg, fmt.Sprintf("HTTP %d", resp.StatusCode))}
	}
	return ServiceTestResult{OK: true, StatusCode: resp.StatusCode, LatencyMs: latency, Reply: extractEndpointReply(raw)}
}

func extractEndpointReply(raw []byte) string {
	var parsedResp struct {
		Choices []struct {
			Text    string `json:"text"`
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
				Reasoning        string `json:"reasoning"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(raw, &parsedResp) != nil || len(parsedResp.Choices) == 0 {
		return ""
	}
	msg := parsedResp.Choices[0].Message
	for _, cand := range []string{msg.Content, parsedResp.Choices[0].Text, msg.ReasoningContent, msg.Reasoning} {
		if trimmedCand := strings.TrimSpace(cand); trimmedCand != "" {
			if runes := []rune(trimmedCand); len(runes) > 160 {
				return string(runes[:160]) + "…"
			}
			return trimmedCand
		}
	}
	return ""
}

type engineHealthProbeResult struct {
	ready             bool
	loadedModel       string
	fatalErr          string
	useModelsFallback bool
}

func checkMLXVLMHealthContext(ctx context.Context, client *http.Client, endpoint string) engineHealthProbeResult {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, localHealthEndpoint(endpoint)+"/health", nil)
	if err != nil {
		return engineHealthProbeResult{}
	}
	resp, err := client.Do(req)
	if err != nil {
		return engineHealthProbeResult{}
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return engineHealthProbeResult{}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return engineHealthProbeResult{}
	}
	var payload struct {
		LoadedModel       string          `json:"loaded_model"`
		ModelReady        *bool           `json:"model_ready"`
		PreloadInProgress *bool           `json:"preload_in_progress"`
		PreloadFailures   json.RawMessage `json:"preload_failures"`
	}
	if json.Unmarshal(raw, &payload) != nil {
		return engineHealthProbeResult{}
	}
	if failure := formatPreloadFailures(payload.PreloadFailures); failure != "" {
		return engineHealthProbeResult{fatalErr: failure}
	}
	modelReady := payload.ModelReady != nil && *payload.ModelReady
	inProgress := payload.PreloadInProgress != nil && *payload.PreloadInProgress
	return engineHealthProbeResult{ready: modelReady && !inProgress, loadedModel: strings.TrimSpace(payload.LoadedModel)}
}

func probeEngineHealthContext(ctx context.Context, client *http.Client, endpoint string, local bool, family string, useMLXVLM bool) engineHealthProbeResult {
	return probeEngineHealthContextWithFallback(ctx, client, endpoint, local, family, useMLXVLM, false)
}

func probeEngineHealthContextWithFallback(ctx context.Context, client *http.Client, endpoint string, local bool, family string, useMLXVLM, useModelsFallback bool) engineHealthProbeResult {
	if useMLXVLM {
		return checkMLXVLMHealthContext(ctx, client, endpoint)
	}
	ready, fallback := checkEngineHealthStateContext(ctx, client, endpoint, local, family, useModelsFallback)
	return engineHealthProbeResult{ready: ready, useModelsFallback: fallback}
}

func checkEngineHealth(client *http.Client, endpoint string, local bool, family string) bool {
	return checkEngineHealthContext(context.Background(), client, endpoint, local, family)
}

func checkHTTPHealthStatus(ctx context.Context, client *http.Client, endpointURL string) (int, []byte, bool) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpointURL, nil)
	if err != nil {
		return 0, nil, false
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, false
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return resp.StatusCode, nil, false
	}
	return resp.StatusCode, raw, true
}

func checkEngineHealthContext(ctx context.Context, client *http.Client, endpoint string, local bool, family string) bool {
	ready, _ := checkEngineHealthStateContext(ctx, client, endpoint, local, family, false)
	return ready
}

func checkEngineHealthStateContext(ctx context.Context, client *http.Client, endpoint string, local bool, family string, useModelsFallback bool) (bool, bool) {
	endpoint = localHealthEndpoint(endpoint)
	if inferyard.IsStrataServerFamily(family) {
		status, raw, ok := checkHTTPHealthStatus(ctx, client, endpoint+"/health")
		if !ok || status < 200 || status >= 300 {
			return false, false
		}
		var payload struct {
			Service string `json:"service"`
			Loaded  *bool  `json:"loaded"`
		}
		return json.Unmarshal(raw, &payload) == nil && payload.Service == "strata" && payload.Loaded != nil && *payload.Loaded, false
	}
	if local && useModelsFallback {
		mStatus, _, mOK := checkHTTPHealthStatus(ctx, client, endpoint+"/v1/models")
		return mOK && mStatus >= 200 && mStatus < 300, true
	}
	status, _, ok := checkHTTPHealthStatus(ctx, client, endpoint+"/health")
	if ok && status >= 200 && status < 300 {
		return true, false
	}
	if !local || !ok || (status != http.StatusNotFound && status != http.StatusMethodNotAllowed) {
		return false, false
	}
	mStatus, _, mOK := checkHTTPHealthStatus(ctx, client, endpoint+"/v1/models")
	return mOK && mStatus >= 200 && mStatus < 300, true
}

func startingProbeInterval(elapsed time.Duration) time.Duration {
	switch {
	case elapsed < 25*time.Millisecond:
		return time.Millisecond
	case elapsed < 100*time.Millisecond:
		return 5 * time.Millisecond
	case elapsed < 300*time.Millisecond:
		return 15 * time.Millisecond
	case elapsed < time.Second:
		return 35 * time.Millisecond
	case elapsed < 5*time.Second:
		return 65 * time.Millisecond
	default:
		return 100 * time.Millisecond
	}
}

func unloadPolystrata(endpoint string) bool {
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequest(http.MethodPost, localHealthEndpoint(endpoint)+"/unload", strings.NewReader("{}"))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	return resp.StatusCode >= 200 && resp.StatusCode < 300
}

func (s *Service) ServeSupported(_ context.Context) bool {
	return true
}

func normalizedPath(p string) string {
	if p == "" {
		return ""
	}
	if eval, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(eval)
	}
	return filepath.Clean(p)
}

func expectedEngineExecutable(eng registryEntry) (string, bool) {
	if eng.installation != "" {
		if decl, ok := readInstallationDecl(eng.installation); ok && decl.Executable != "" {
			return decl.Executable, true
		}
		return "", false
	}
	if runtime.GOOS == "windows" {
		if eng.receipt == "" {
			return "", false
		}
		raw, err := os.ReadFile(eng.receipt)
		if err != nil {
			return "", false
		}
		var rec struct {
			EngineBinary string `json:"engine_binary"`
		}
		if json.Unmarshal(raw, &rec) != nil || rec.EngineBinary == "" {
			return "", false
		}
		return filepath.Join(filepath.Dir(eng.receipt), rec.EngineBinary), true
	}
	return eng.path, eng.path != ""
}

func portInUseError(port int) *ApiError {
	if port > 0 {
		return &ApiError{
			Code: "engine_port_in_use", Message: l10n.TRf("core.engine.err.port_in_use_numbered", "port", strconv.Itoa(port)),
			Details: map[string]any{"port": port},
		}
	}
	return &ApiError{Code: "engine_port_in_use", Message: l10n.TR("core.engine.err.port_in_use")}
}

func polystrataCachedConfigValid(cfgPath, serveDir string) bool {
	if cfgPath == "" || !isRegularNonSymlink(cfgPath) {
		return false
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil {
		return false
	}
	var doc struct {
		Log string `json:"log"`
	}
	return json.Unmarshal(raw, &doc) == nil && strings.TrimSpace(doc.Log) != "" &&
		normalizedPath(doc.Log) == normalizedPath(filepath.Join(serveDir, "strata-engine.log"))
}

func cachedPlanMatchesTarget(plan inferyard.ServePlan, modelPath string, eng registryEntry, contextSize int64) bool {
	wantLocal := eng.installation != ""
	if plan.Local != wantLocal || plan.ContextSize != contextSize || normalizedPath(plan.ModelPath) != normalizedPath(modelPath) {
		return false
	}
	if wantLocal && eng.family != "" && plan.Family != eng.family {
		return false
	}
	wantExe, ok := expectedEngineExecutable(eng)
	if !ok {
		return false
	}
	if wantLocal {
		return filepath.Clean(plan.Argv[0]) == filepath.Clean(wantExe)
	}
	return normalizedPath(plan.Argv[0]) == normalizedPath(wantExe)
}

func cachedPlanArgsValid(plan inferyard.ServePlan, planPath string, formal bool) bool {
	if info, err := os.Stat(plan.Argv[0]); err != nil || info.IsDir() {
		return false
	}
	for _, arg := range plan.Argv[1:] {
		if strings.HasSuffix(strings.ReplaceAll(arg, "\\", "/"), "/data/local_engine/bootstrap.py") {
			return false
		}
	}
	if inferyard.IsStrataServerFamily(plan.Family) {
		cfgPath, _, _ := findConfigArg(plan.Argv[1:])
		return polystrataCachedConfigValid(cfgPath, filepath.Dir(planPath))
	}
	if plan.Family == "mlx-lm" {
		return cachedMLXPlanValid(plan, formal)
	}
	if plan.Family == "" || plan.Family == "llama-cpp" {
		return cachedLlamaPLEValid(plan)
	}
	return true
}

func cloneServePlan(plan inferyard.ServePlan) inferyard.ServePlan {
	out := plan
	out.Argv = append([]string(nil), plan.Argv...)
	if plan.Environment != nil {
		out.Environment = make(map[string]string, len(plan.Environment))
		for k, v := range plan.Environment {
			out.Environment[k] = v
		}
	}
	return out
}

func (s *Service) storeInMemoryServePlan(planPath string, plan inferyard.ServePlan) {
	if s == nil || planPath == "" {
		return
	}
	key := filepath.Clean(planPath)
	copied := cloneServePlan(plan)
	s.caches.mu.Lock()
	defer s.caches.mu.Unlock()
	if s.caches.servePlans == nil {
		s.caches.servePlans = map[string]inferyard.ServePlan{}
	} else if len(s.caches.servePlans) >= 256 {
		clear(s.caches.servePlans)
	}
	s.caches.servePlans[key] = copied
}

func (s *Service) loadInMemoryStandalonePlanMode(planPath, modelPath string, eng registryEntry, contextSize int64, formal bool) (Startup, string, int, bool) {
	if s == nil || planPath == "" {
		return Startup{}, "", 0, false
	}
	key := filepath.Clean(planPath)
	s.caches.mu.Lock()
	plan, hit := s.caches.servePlans[key]
	s.caches.mu.Unlock()
	if !hit {
		return Startup{}, "", 0, false
	}
	if !cachedPlanMatchesTarget(plan, modelPath, eng, contextSize) || !cachedPlanArgsValid(plan, planPath, formal) {
		s.caches.mu.Lock()
		delete(s.caches.servePlans, key)
		s.caches.mu.Unlock()
		return Startup{}, "", 0, false
	}
	startup := servePlanToStartup(cloneServePlan(plan))
	host, port, apiErr := validateStartup(startup)
	if apiErr != nil {
		return Startup{}, "", 0, false
	}
	return startup, host, port, true
}

func loadCachedStandalonePlan(planPath, modelPath string, eng registryEntry, contextSize int64) (Startup, string, int, bool) {
	return loadCachedStandalonePlanMode(planPath, modelPath, eng, contextSize, false)
}

func loadCachedStandalonePlanMode(planPath, modelPath string, eng registryEntry, contextSize int64, formal bool) (Startup, string, int, bool) {
	if !isRegularNonSymlink(planPath) {
		return Startup{}, "", 0, false
	}
	raw, err := os.ReadFile(planPath)
	if err != nil {
		return Startup{}, "", 0, false
	}
	plan, err := inferyard.ParseServePlan(raw)
	if err != nil || !cachedPlanMatchesTarget(plan, modelPath, eng, contextSize) || !cachedPlanArgsValid(plan, planPath, formal) {
		return Startup{}, "", 0, false
	}
	startup := servePlanToStartup(plan)
	host, port, apiErr := validateStartup(startup)
	if apiErr != nil {
		return Startup{}, "", 0, false
	}
	return startup, host, port, true
}

func rewriteStartupPort(startup Startup, newPort int) (Startup, bool) {
	if newPort <= 0 || newPort > 65535 {
		return Startup{}, false
	}
	host, _, apiErr := validateStartup(startup)
	if apiErr != nil {
		return Startup{}, false
	}
	rewritten := startup
	rewritten.Args = replaceOrAppendFlag(startup.Args, []string{"--port"}, "--port", strconv.Itoa(newPort))
	rewritten.Endpoint = "http://" + net.JoinHostPort(host, strconv.Itoa(newPort))
	_, port, err := validateStartup(rewritten)
	return rewritten, err == nil && port == newPort
}

func acquireProcessPortForStart(port, reservedPort int) (int, func(), *ApiError) {
	if reservedPort == port && port > 0 {
		return port, func() {}, nil
	}
	if !claimProcessPort(port) {
		return 0, nil, portInUseError(port)
	}
	released := false
	return port, func() {
		if !released {
			released = true
			releaseProcessPort(port)
		}
	}, nil
}

func (s *Service) releaseReservedPort(port int) {
	if port <= 0 {
		return
	}
	s.mu.Lock()
	owned := s.reservedPorts[port]
	delete(s.reservedPorts, port)
	s.mu.Unlock()
	if owned {
		releaseProcessPort(port)
	}
}

func (s *Service) tryReservePort(bindHost string, port int) bool {
	if port <= 0 || port > 65535 || !claimProcessPort(port) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.occupiedPortsLocked()[port] || checkBindPortAvailable(bindHost, port) != nil {
		releaseProcessPort(port)
		return false
	}
	s.reservedPorts[port] = true
	return true
}

func (s *Service) reserveStandalonePort(bindHost string, requestedPort int) (int, *ApiError) {
	if requestedPort > 0 {
		if !s.tryReservePort(bindHost, requestedPort) {
			return 0, portInUseError(requestedPort)
		}
		return requestedPort, nil
	}
	exclude := map[int]bool{}
	for range 16 {
		s.mu.Lock()
		for p := range s.occupiedPortsLocked() {
			exclude[p] = true
		}
		s.mu.Unlock()
		addProcessReservedPorts(exclude)
		port, err := ChooseFreePortExcluding(bindHost, DefaultBenchmarkPort, exclude)
		if err != nil {
			return 0, portInUseError(0)
		}
		if !claimProcessPort(port) {
			exclude[port] = true
			continue
		}
		s.mu.Lock()
		if !s.occupiedPortsLocked()[port] {
			s.reservedPorts[port] = true
			s.mu.Unlock()
			return port, nil
		}
		s.mu.Unlock()
		releaseProcessPort(port)
		exclude[port] = true
	}
	return 0, portInUseError(0)
}
