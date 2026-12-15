package core

import (
	"context"
	"encoding/json"
	"errors"
	"inferyard/internal/platforms"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var discoverServices = platforms.DiscoverServices

func SetTestDiscoverServices(fn func(context.Context) (*platforms.ServiceDiscoveryExecution, error)) func() {
	prev := discoverServices
	discoverServices = fn
	return func() { discoverServices = prev }
}

func scanTOMLFields(raw []byte, rejectDupKeys ...string) (map[string]json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	section := ""
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			section = strings.Trim(line, "[]")
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := section + "." + strings.TrimSpace(k)
		if slices.Contains(rejectDupKeys, key) {
			if _, exists := fields[key]; exists {
				return nil, os.ErrInvalid
			}
		}
		fields[key] = json.RawMessage(strings.TrimSpace(v))
	}
	return fields, nil
}

func BindArgs(candidate, out string, pid int64, endpoint string) ([]string, *ApiError) {
	if candidate == "" || out == "" || pid <= 0 || endpoint == "" {
		return nil, Err("invalid_request")
	}
	return []string{"config", "bind", "--candidate", CandidateFile(candidate), "--pid", strconv.FormatInt(pid, 10), "--endpoint", endpoint, "--out", out}, nil
}

func CandidateFile(candidate string) string {
	if filepath.Ext(candidate) == ".toml" {
		return candidate
	}
	return filepath.Join(candidate, "candidate.toml")
}

func (s *Service) BindingAlive(bound string) (bool, *ApiError) {
	w := workspaceRoot(s.userSettings())
	if w == nil {
		return false, Conflict("settings_incomplete")
	}
	path, err := Resolve(*w, bound)
	if err != nil {
		return false, Err("invalid_request")
	}
	if st, err := os.Stat(path); err == nil && st.IsDir() {
		path = filepath.Join(path, "config.toml")
	}
	if path, err = Resolve(*w, path); err != nil {
		return false, Err("invalid_request")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, Err("not_found")
	}
	fields, err := scanTOMLFields(raw, "endpoint.server_pid", "endpoint.process_start_ticks")
	if err != nil {
		return false, Err("cli_error")
	}
	var pid, wantTicks int64
	if json.Unmarshal(fields["endpoint.server_pid"], &pid) != nil || json.Unmarshal(fields["endpoint.process_start_ticks"], &wantTicks) != nil || pid <= 0 || wantTicks <= 0 {
		return false, Err("cli_error")
	}
	ticks, err := proctree.StartTicks(pid)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, Err("service_identity_unreadable")
	}
	return ticks == wantTicks, nil
}

func readConfig(path string) (string, string, string, error) {
	cfgPath, root, bundle, _, _, err := readConfigWithEndpoint(path)
	return cfgPath, root, bundle, err
}

func readConfigWithEndpoint(path string) (string, string, string, int64, int64, error) {
	if !filepath.IsAbs(path) {
		return "", "", "", 0, 0, os.ErrInvalid
	}
	if st, e := os.Stat(path); e == nil && st.IsDir() {
		path = filepath.Join(path, "config.toml")
	}
	path, e := filepath.EvalSymlinks(path)
	if e != nil {
		return "", "", "", 0, 0, e
	}
	raw, e := os.ReadFile(path)
	if e != nil {
		return "", "", "", 0, 0, e
	}
	fields, err := scanTOMLFields(raw, "output.root", "bundle.path", "endpoint.server_pid", "endpoint.process_start_ticks")
	if err != nil {
		return "", "", "", 0, 0, err
	}
	var root, bundle string
	var pid, ticks int64
	if json.Unmarshal(fields["output.root"], &root) != nil || json.Unmarshal(fields["bundle.path"], &bundle) != nil ||
		json.Unmarshal(fields["endpoint.server_pid"], &pid) != nil || json.Unmarshal(fields["endpoint.process_start_ticks"], &ticks) != nil ||
		pid <= 0 || ticks <= 0 || root == "" || bundle == "" {
		return "", "", "", 0, 0, os.ErrInvalid
	}
	if !filepath.IsAbs(root) {
		root = filepath.Join(filepath.Dir(path), root)
	}
	if !filepath.IsAbs(bundle) {
		bundle = filepath.Join(filepath.Dir(path), bundle)
	}
	bundleRaw, err := os.ReadFile(bundle)
	if err != nil {
		return "", "", "", 0, 0, err
	}
	var frozen struct {
		ID string `json:"bundle_id"`
	}
	if json.Unmarshal(bundleRaw, &frozen) != nil || frozen.ID == "" {
		return "", "", "", 0, 0, os.ErrInvalid
	}
	bundleName := strings.TrimSuffix(filepath.Base(bundle), ".json")
	if bundleName == "" || bundleName == filepath.Base(bundle) {
		bundleName = inferyard.CanonicalBundleName(frozen.ID)
	}
	return path, root, bundleName, pid, ticks, nil
}

func readConfigReasoning(configPath string) string {
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return ""
	}
	fields, _ := scanTOMLFields(raw)
	var val string
	if json.Unmarshal(fields["generation.reasoning_mode"], &val) == nil {
		if parsed, ok := ParseReasoningMode(val); ok {
			return parsed
		}
	}
	return ""
}

func readFrozenReasoning(runDir string) string {
	raw, err := os.ReadFile(filepath.Join(runDir, "inputs.json"))
	if err != nil {
		return ""
	}
	if gen := obj(payload(raw, "config")["generation"]); gen != nil {
		if parsed, ok := ParseReasoningMode(str(text(gen["reasoning_mode"]))); ok {
			return parsed
		}
	}
	return ""
}

func parseServiceDiscoveryExecution(execRes *platforms.ServiceDiscoveryExecution) (inferyard.ServiceDiscovery, *ApiError) {
	raw, err := commandEnvelope("service discover", execRes.Status, execRes.Completeness, execRes.Limitations, execRes.Details)
	if err != nil {
		return inferyard.ServiceDiscovery{}, Err("service_discovery_invalid_response")
	}
	result, err := inferyard.ParseServiceDiscovery(raw, execRes.ExitCode)
	if err != nil {
		return inferyard.ServiceDiscovery{}, Err("service_discovery_invalid_response")
	}
	result.Services = filterExcludedDiscoveredServices(result.Services)
	if apiErr := discoverExitError(execRes.ExitCode, result.Limitations); apiErr != nil {
		return result, apiErr
	}
	return result, nil
}

func (s *Service) Discover(ctx context.Context) (inferyard.ServiceDiscovery, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return inferyard.ServiceDiscovery{}, Err("cancelled")
	}
	execRes, err := discoverServices(ctx)
	if isContextCancelled(ctx, err) {
		return inferyard.ServiceDiscovery{}, Err("cancelled")
	}
	if err != nil || execRes == nil {
		return inferyard.ServiceDiscovery{}, Err("service_discovery_error")
	}
	res, apiErr := parseServiceDiscoveryExecution(execRes)
	res.Services = s.filterSelfLocalGatewayDiscoveredServices(res.Services)
	return res, apiErr
}

func discoverExitError(exitCode int, limitations []string) *ApiError {
	switch exitCode {
	case 2:
		e := Err("cli_blocked")
		e.Limitations = limitations
		return e
	case 130:
		e := Err("cancelled")
		e.Limitations = limitations
		return e
	case 4:
		return &ApiError{Code: "service_discovery_error", Limitations: limitations}
	default:
		return nil
	}
}

func isExcludedLocalServiceName(processName string) bool {
	stem := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(processName)), ".exe")
	return stem == "magpie" ||
		strings.HasPrefix(stem, "magpie-") ||
		strings.HasPrefix(stem, "magpie_") ||
		strings.HasPrefix(stem, "magpie ")
}

func filterExcludedDiscoveredServices(services []inferyard.DiscoveredService) []inferyard.DiscoveredService {
	if len(services) == 0 {
		return services
	}
	kept := make([]inferyard.DiscoveredService, 0, len(services))
	for _, svc := range services {
		if isExcludedLocalServiceName(svc.ProcessName) {
			continue
		}
		kept = append(kept, svc)
	}
	return kept
}

func isLoopbackGatewayEndpoint(rawURL string, gatewayPort int) bool {
	if gatewayPort <= 0 {
		return false
	}
	base, ok := normalizeLoopbackHTTPBaseURL(rawURL, true)
	if !ok {
		return false
	}
	return portFromEndpoint(base) == gatewayPort
}

func (s *Service) filterSelfLocalGatewayDiscoveredServices(services []inferyard.DiscoveredService) []inferyard.DiscoveredService {
	if len(services) == 0 {
		return services
	}
	gwPort := s.activeLocalGatewayPort()
	if gwPort <= 0 {
		return services
	}
	kept := make([]inferyard.DiscoveredService, 0, len(services))
	for _, svc := range services {
		endpoints := make([]inferyard.DiscoveredEndpoint, 0, len(svc.Endpoints))
		for _, ep := range svc.Endpoints {
			if isLoopbackGatewayEndpoint(ep.URL, gwPort) {
				continue
			}
			endpoints = append(endpoints, ep)
		}
		if len(endpoints) == 0 {
			continue
		}
		svc.Endpoints = endpoints
		kept = append(kept, svc)
	}
	return kept
}
