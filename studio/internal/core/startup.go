package core

import (
	"context"
	"encoding/json"
	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/inferyard"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

type Startup struct {
	Path              string            `json:"path"`
	Args              []string          `json:"startup_args"`
	Kind              string            `json:"kind"`
	Family            string            `json:"family"`
	Adapter           string            `json:"adapter,omitempty"`
	Local             bool              `json:"local"`
	WorkingDirectory  string            `json:"working_directory"`
	Environment       map[string]string `json:"environment"`
	Endpoint          string            `json:"endpoint"`
	ModelPath         string            `json:"model_path,omitempty"`
	ModelKind         string            `json:"model_kind,omitempty"`
	ContextSize       int64             `json:"context_size,omitempty"`
	WebUIDisabled     bool              `json:"webui_disabled,omitempty"`
	EngineName        string            `json:"engine_name,omitempty"`
	ModelName         string            `json:"model_name,omitempty"`
	PresetName        string            `json:"preset_name,omitempty"`
	ServedModel       string            `json:"served_model,omitempty"`
	ServiceID         string            `json:"service_id,omitempty"`
	SweepID           string            `json:"-"`
	RequestedPort     int               `json:"requested_port,omitempty"`
	LANAccess         bool              `json:"lan_access,omitempty"`
	EstimatedMemoryGB float64           `json:"estimated_memory_gb,omitempty"`
	GPULayers         *int              `json:"gpu_layers,omitempty"`
	Threads           *int              `json:"threads,omitempty"`
	ExtraArgs         []string          `json:"extra_args,omitempty"`
}

type ProcessCandidate struct {
	PID  int64  `json:"pid"`
	Name string `json:"name"`
}

type DirectoryReadiness struct {
	Path        *string `json:"path"`
	Configured  bool    `json:"configured"`
	Exists      bool    `json:"exists"`
	Initialized bool    `json:"initialized"`
}

type Readiness struct {
	CLI       InferyardProbe     `json:"cli"`
	Workspace DirectoryReadiness `json:"workspace"`
	Results   DirectoryReadiness `json:"results"`
	Models    DirectoryReadiness `json:"models"`
}

func (s *Service) Startup(candidate string) (Startup, *ApiError) {
	description, failure := s.DescribeCandidate(s.ctx, candidate)
	if failure != nil {
		return Startup{}, failure
	}
	return startupFromDescription(description), nil
}

func (s *Service) StartupCached(candidate string) (Startup, *ApiError) {
	description, failure := s.describeCandidateCached(s.ctx, candidate)
	if failure != nil {
		return Startup{}, failure
	}
	return startupFromDescription(description), nil
}

func startupFromDescription(description inferyard.CandidateDescription) Startup {
	launch := description.Launch
	result := Startup{
		Kind: launch.Kind, Family: description.Family, Adapter: description.Adapter,
		Local: description.Definition == "local-engine-description.v2", WorkingDirectory: str(launch.WorkingDirectory),
		Environment: launch.Environment, Endpoint: description.Endpoint.URL,
		ModelPath: description.Assets.Model.Path, ModelKind: description.Assets.Model.Kind,
		ContextSize: description.Conditions.ContextSize, Args: []string{},
	}
	if launch.Kind == "direct_process" {
		result.Path, result.Args = launch.Argv[0], launch.Argv[1:]
	}
	result.ServedModel = defaultServedModelForFamily(result.Family, result.ModelPath, result.Args)
	result.WebUIDisabled = slices.ContainsFunc(result.Args, func(arg string) bool {
		return arg == "--no-webui" || strings.HasPrefix(arg, "--no-webui=")
	})
	return result
}

func extractServedModelFromArgs(args []string) string {
	var served, configPath string
	for i := 0; i < len(args); i++ {
		key, val, inline := strings.Cut(args[i], "=")
		switch key {
		case "--alias", "-a", "--served-model-name", "--model-id":
			if !inline && i+1 < len(args) {
				i++
				val = args[i]
			}
			if trimmed := strings.TrimSpace(val); trimmed != "" {
				served = trimmed
			}
		case "--config":
			if !inline && i+1 < len(args) {
				i++
				val = args[i]
			}
			if trimmed := strings.TrimSpace(val); trimmed != "" {
				configPath = trimmed
			}
		}
	}
	if served != "" {
		return served
	}
	if configPath != "" {
		return extractServedModelFromConfig(configPath)
	}
	return ""
}

func extractServedModelFromConfig(path string) string {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return ""
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var cfg struct {
		ModelName string `json:"model_name"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return ""
	}
	return strings.TrimSpace(cfg.ModelName)
}

func (s *Service) Processes(ctx context.Context) ([]ProcessCandidate, *ApiError) {
	result := []ProcessCandidate{}
	if runtime.GOOS == "windows" {
		raw, err := exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", "Get-Process | Select-Object Id,ProcessName | ConvertTo-Json -Compress").Output()
		if err != nil {
			return nil, Err("internal_error")
		}
		var entries []struct {
			ID   int64  `json:"Id"`
			Name string `json:"ProcessName"`
		}
		if json.Unmarshal(raw, &entries) != nil {
			return nil, Err("internal_error")
		}
		for _, p := range entries {
			if p.ID > 0 {
				result = append(result, ProcessCandidate{p.ID, p.Name})
			}
		}
		return result, nil
	}
	raw, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,comm=").Output()
	if err != nil {
		return nil, Err("internal_error")
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		if pid, err := strconv.ParseInt(fields[0], 10, 64); err == nil && pid > 0 {
			result = append(result, ProcessCandidate{pid, filepath.Base(strings.Join(fields[1:], " "))})
		}
	}
	return result, nil
}

func startupAddress(args []string) (string, int) {
	host, port := "", 0
	for i, arg := range args {
		key, val, inline := strings.Cut(arg, "=")
		if !inline && i+1 < len(args) {
			val = args[i+1]
		}
		switch key {
		case "--host":
			host = val
		case "--port":
			port, _ = strconv.Atoi(val)
		}
	}
	return host, port
}

func explicitPortArg(args []string) (port int, explicit, valid bool) {
	for i, arg := range args {
		key, val, inline := strings.Cut(arg, "=")
		if key != "--port" {
			continue
		}
		explicit = true
		if !inline {
			if i+1 >= len(args) {
				return 0, true, false
			}
			val = args[i+1]
		}
		p, err := strconv.Atoi(val)
		if err != nil || p <= 0 || p > 65535 {
			return 0, true, false
		}
		port, valid = p, true
	}
	return port, explicit, valid
}

func validateEngineArgsCredentials(args []string) *ApiError {
	for _, arg := range args {
		option, val, _ := strings.Cut(strings.ToLower(strings.TrimSpace(arg)), "=")
		switch option {
		case "--api-key", "--api-key-file", "--password", "--token", "-hft", "--hf-token":
			return Err("engine_credentials_forbidden")
		}
		if strings.HasPrefix(option, "sk-") || strings.HasPrefix(val, "sk-") || proctree.HasEmbeddedURLCredentials(arg) {
			return Err("engine_credentials_forbidden")
		}
	}
	return nil
}

func isAllowedBindHost(host string, lanAccess bool) bool {
	if host == "127.0.0.1" || host == "::1" || host == "localhost" {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return lanAccess && (host == "0.0.0.0" || host == "::")
}

func parseLocalStartupEndpoint(raw string, lanAccess bool) (string, int, *ApiError) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return "", 0, Err("engine_host_not_loopback")
	}
	host := u.Hostname()
	port, _ := strconv.Atoi(u.Port())
	if !isAllowedBindHost(host, lanAccess) {
		return "", 0, Err("engine_host_not_loopback")
	}
	return host, port, nil
}

func validateStartupEnv(env map[string]string) *ApiError {
	for k, v := range env {
		if k == "" || strings.ContainsAny(k, "=\x00") || strings.ContainsRune(v, 0) || (k == "HOME" && v != os.Getenv("HOME")) {
			return Err("engine_environment_invalid")
		}
	}
	return nil
}

func validateLocalStartup(startup Startup) (string, int, *ApiError) {
	if startup.Kind != "direct_process" {
		return "", 0, Err("invalid_request")
	}
	host, port, apiErr := parseLocalStartupEndpoint(startup.Endpoint, startup.LANAccess)
	if apiErr != nil {
		return "", 0, apiErr
	}
	if st, statErr := os.Stat(startup.WorkingDirectory); !filepath.IsAbs(startup.WorkingDirectory) || statErr != nil || !st.IsDir() {
		return "", 0, Err("engine_working_directory_invalid")
	}
	if apiErr := validateStartupEnv(startup.Environment); apiErr != nil {
		return "", 0, apiErr
	}
	return host, port, nil
}

func validateStartupHostFlags(args []string, lanAccess bool) *ApiError {
	for i, arg := range args {
		key, val, inline := strings.Cut(arg, "=")
		if key != "--host" {
			continue
		}
		if !inline && i+1 < len(args) {
			val = args[i+1]
		}
		if !isAllowedBindHost(val, lanAccess) {
			return Err("engine_host_not_loopback")
		}
	}
	return nil
}

func validateStartup(startup Startup) (string, int, *ApiError) {
	if apiErr := validateEngineArgsCredentials(startup.Args); apiErr != nil {
		return "", 0, apiErr
	}
	host, port := startupAddress(startup.Args)
	if startup.Local {
		var apiErr *ApiError
		if host, port, apiErr = validateLocalStartup(startup); apiErr != nil {
			return "", 0, apiErr
		}
	}
	if !isAllowedBindHost(host, startup.LANAccess) {
		return "", 0, Err("engine_host_not_loopback")
	}
	if apiErr := validateStartupHostFlags(startup.Args, startup.LANAccess); apiErr != nil {
		return "", 0, apiErr
	}
	if port <= 0 || port > 65535 {
		return "", 0, Err("invalid_request")
	}
	if st, err := os.Stat(startup.Path); err != nil || !st.Mode().IsRegular() || !filepath.IsAbs(startup.Path) {
		return "", 0, Err("engine_not_executable")
	}
	if _, err := exec.LookPath(startup.Path); err != nil {
		return "", 0, Err("engine_not_executable")
	}
	return host, port, nil
}
