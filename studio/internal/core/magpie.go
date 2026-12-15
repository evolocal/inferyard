package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	MagpieProviderID        = "inferyard"
	MagpieProviderName      = "InferYard"
	MagpieProviderIconURL   = "https://raw.githubusercontent.com/evolocal/inferyard/3576eaefc7f728c259cf9262e10a6177f546da52/assets/logo-icon.svg"
	MagpieProjectWebsiteURL = "https://github.com/evolocal/inferyard"
	MagpieWebsiteURL        = "https://usemagpie.ai"
	magpieDefaultPort       = 3425
	magpieProbeTimeout      = 600 * time.Millisecond
	magpieHelloMaxBytes     = 64 * 1024
)

// MagpieStatus reports whether Magpie is installed locally and whether the
// InferYard unified local gateway provider is configured in Magpie.
type MagpieStatus struct {
	Installed              bool   `json:"installed"`
	Running                bool   `json:"running"`
	Version                string `json:"version,omitempty"`
	Port                   int    `json:"port"`
	ProviderConfigured     bool   `json:"provider_configured"`
	ProviderEnabled        bool   `json:"provider_enabled"`
	ProviderChatURL        string `json:"provider_chat_url,omitempty"`
	ProviderURLMatches     bool   `json:"provider_url_matches"`
	ProviderCurrentExposed bool   `json:"provider_current_exposed"`
	GatewayBaseURL         string `json:"gateway_base_url"`
	GatewayRunning         bool   `json:"gateway_running"`
	GatewayError           string `json:"gateway_error,omitempty"`
	ImportDeepLink         string `json:"import_deep_link"`
	CLICommand             string `json:"cli_command"`
}

// MagpieImportDeepLink builds the keyless magpie://import deep link for Studio's local gateway.
func MagpieImportDeepLink(gatewayBaseURL string) string {
	baseURL := defaultGatewayBaseURL(gatewayBaseURL)
	params := url.Values{}
	params.Set("id", MagpieProviderID)
	params.Set("name", MagpieProviderName)
	params.Set("chat", baseURL)
	params.Set("models", LocalGatewayCurrentModel)
	params.Set("icon", MagpieProviderIconURL)
	params.Set("website", MagpieProjectWebsiteURL)
	return "magpie://import?" + params.Encode()
}

// MagpieCLICommand returns the idempotent CLI command to import or update the InferYard provider in Magpie.
func MagpieCLICommand(gatewayBaseURL string) string {
	return fmt.Sprintf("magpie import %q", MagpieImportDeepLink(gatewayBaseURL))
}

type magpieProbeDeps struct {
	goos           string
	getenv         func(string) string
	userHomeDir    func() (string, error)
	readFile       func(string) ([]byte, error)
	stat           func(string) (os.FileInfo, error)
	lookPath       func(string) (string, error)
	httpClient     *http.Client
	helloURL       func(port int) string
	gatewayBaseURL string
	gatewayRunning bool
	gatewayError   string
}

var magpieProbeHTTPClient = &http.Client{
	Timeout: magpieProbeTimeout,
	Transport: &http.Transport{
		Proxy:             nil,
		DisableKeepAlives: true,
	},
	CheckRedirect: noMagpieRedirects,
}

func noMagpieRedirects(*http.Request, []*http.Request) error {
	return http.ErrUseLastResponse
}

func defaultMagpieProbeDeps(gatewayBaseURL string, gatewayRunning bool, gatewayError string) magpieProbeDeps {
	return magpieProbeDeps{
		goos:           runtime.GOOS,
		getenv:         os.Getenv,
		userHomeDir:    os.UserHomeDir,
		readFile:       os.ReadFile,
		stat:           os.Stat,
		lookPath:       exec.LookPath,
		httpClient:     magpieProbeHTTPClient,
		gatewayBaseURL: gatewayBaseURL,
		gatewayRunning: gatewayRunning,
		gatewayError:   strings.TrimSpace(gatewayError),
		helloURL: func(port int) string {
			return fmt.Sprintf("http://127.0.0.1:%d/api/hello", port)
		},
	}
}

// DetectMagpie probes whether Magpie is running or installed locally and checks
// whether its InferYard provider matches this Service's active local gateway.
// All checks are strictly read-only and never create files or directories.
func (s *Service) DetectMagpie(ctx context.Context) MagpieStatus {
	if s == nil {
		return DetectMagpie(ctx)
	}
	gw := s.GatewayStatus()
	return detectMagpieWithDeps(ctx, defaultMagpieProbeDeps(gw.BaseURL, gw.Running, gw.Error))
}

// DetectMagpie probes whether Magpie is running or installed locally using the default gateway URL.
// All checks are strictly read-only and never create files or directories.
func DetectMagpie(ctx context.Context) MagpieStatus {
	return detectMagpieWithDeps(ctx, defaultMagpieProbeDeps("", false, ""))
}

func detectMagpieWithDeps(ctx context.Context, deps magpieProbeDeps) MagpieStatus {
	if ctx == nil {
		ctx = context.Background()
	}
	gwErr := strings.TrimSpace(deps.gatewayError)
	gatewayBaseURL := ""
	importDeepLink := ""
	cliCommand := ""
	if gwErr == "" {
		gatewayBaseURL = defaultGatewayBaseURL(deps.gatewayBaseURL)
		importDeepLink = MagpieImportDeepLink(gatewayBaseURL)
		cliCommand = MagpieCLICommand(gatewayBaseURL)
	}
	settingsPath := magpieSettingsPath(deps.getenv, deps.userHomeDir)
	port, settingsExists := readMagpieSettings(settingsPath, deps.readFile)
	prov := readMagpieProviderState(magpieProvidersPath(settingsPath), gatewayBaseURL, deps.readFile)

	status := MagpieStatus{
		Port:                   port,
		ProviderConfigured:     prov.configured,
		ProviderEnabled:        prov.enabled,
		ProviderChatURL:        prov.chatURL,
		ProviderURLMatches:     gwErr == "" && prov.urlMatches,
		ProviderCurrentExposed: prov.currentExposed,
		GatewayBaseURL:         gatewayBaseURL,
		GatewayRunning:         gwErr == "" && deps.gatewayRunning,
		GatewayError:           gwErr,
		ImportDeepLink:         importDeepLink,
		CLICommand:             cliCommand,
	}

	endpoint := fmt.Sprintf("http://127.0.0.1:%d/api/hello", port)
	if deps.helloURL != nil {
		endpoint = deps.helloURL(port)
	}
	if version, ok := probeMagpieHello(ctx, magpieHTTPClient(deps.httpClient), endpoint); ok {
		status.Installed = true
		status.Running = true
		status.Version = version
		return status
	}

	status.Installed = prov.configured || detectMagpieInstalled(settingsPath, settingsExists, deps)
	return status
}

func magpieHTTPClient(base *http.Client) *http.Client {
	if base == nil {
		return magpieProbeHTTPClient
	}
	cloned := *base
	if cloned.Timeout <= 0 || cloned.Timeout > magpieProbeTimeout {
		cloned.Timeout = magpieProbeTimeout
	}
	cloned.CheckRedirect = noMagpieRedirects
	return &cloned
}

func magpieSettingsPath(getenv func(string) string, userHomeDir func() (string, error)) string {
	if getenv != nil {
		if xdg := strings.TrimSpace(getenv("XDG_CONFIG_HOME")); xdg != "" {
			return filepath.Join(xdg, "magpie", "settings.json")
		}
	}
	if userHomeDir == nil {
		return ""
	}
	home, err := userHomeDir()
	if err != nil {
		return ""
	}
	home = strings.TrimSpace(home)
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "magpie", "settings.json")
}

func readMagpieSettings(settingsPath string, readFile func(string) ([]byte, error)) (port int, exists bool) {
	port = magpieDefaultPort
	if settingsPath == "" || readFile == nil {
		return port, false
	}
	raw, err := readFile(settingsPath)
	if err != nil {
		return port, false
	}
	var cfg struct {
		Port int `json:"port"`
	}
	if json.Unmarshal(raw, &cfg) == nil && cfg.Port >= 1 && cfg.Port <= 65535 {
		port = cfg.Port
	}
	return port, true
}

func magpieProvidersPath(settingsPath string) string {
	if strings.TrimSpace(settingsPath) == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(settingsPath), "providers.json")
}

type magpieProviderEntry struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Chat     string   `json:"chat"`
	Off      bool     `json:"off"`
	Models   []string `json:"models"`
	NoModels bool     `json:"noModels"`
}

type magpieProviderState struct {
	configured     bool
	enabled        bool
	chatURL        string
	urlMatches     bool
	currentExposed bool
}

func magpieEntryExposesCurrent(entry *magpieProviderEntry) bool {
	if entry == nil || entry.NoModels {
		return false
	}
	if len(entry.Models) == 0 {
		return true
	}
	for _, m := range entry.Models {
		if strings.TrimSpace(m) == LocalGatewayCurrentModel {
			return true
		}
	}
	return false
}

func parseMagpieProvidersJSON(raw []byte) []magpieProviderEntry {
	var wrapped struct {
		Providers []magpieProviderEntry `json:"providers"`
	}
	if json.Unmarshal(raw, &wrapped) == nil && wrapped.Providers != nil {
		return wrapped.Providers
	}
	var list []magpieProviderEntry
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	return nil
}

func readMagpieProviderState(providersPath, gatewayBaseURL string, readFile func(string) ([]byte, error)) magpieProviderState {
	if providersPath == "" || readFile == nil {
		return magpieProviderState{}
	}
	raw, err := readFile(providersPath)
	if err != nil {
		return magpieProviderState{}
	}
	entries := parseMagpieProvidersJSON(raw)
	if len(entries) == 0 {
		return magpieProviderState{}
	}
	normGateway := normalizeGatewayBaseURL(gatewayBaseURL)
	var matched *magpieProviderEntry
	for i := range entries {
		entry := &entries[i]
		if strings.EqualFold(strings.TrimSpace(entry.ID), MagpieProviderID) {
			matched = entry
			break
		}
	}
	if matched == nil {
		return magpieProviderState{}
	}
	chatURL := strings.TrimSpace(matched.Chat)
	return magpieProviderState{
		configured:     true,
		enabled:        !matched.Off,
		chatURL:        chatURL,
		urlMatches:     normGateway != "" && normalizeGatewayBaseURL(chatURL) == normGateway,
		currentExposed: magpieEntryExposesCurrent(matched),
	}
}

func probeMagpieHello(ctx context.Context, client *http.Client, endpoint string) (string, bool) {
	probeCtx, cancel := context.WithTimeout(ctx, magpieProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", false
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, magpieHelloMaxBytes))
	if err != nil {
		return "", false
	}
	var payload struct {
		Name    string `json:"name"`
		Version string `json:"version"`
	}
	if json.Unmarshal(body, &payload) != nil || strings.TrimSpace(payload.Name) != "magpie" {
		return "", false
	}
	return strings.TrimSpace(payload.Version), true
}

func detectMagpieInstalled(settingsPath string, settingsExists bool, deps magpieProbeDeps) bool {
	if settingsExists || (settingsPath != "" && magpiePathExists(deps.stat, settingsPath)) {
		return true
	}
	if deps.lookPath != nil {
		if _, err := deps.lookPath("magpie"); err == nil {
			return true
		}
	}
	if deps.goos == "darwin" {
		for _, candidate := range magpieDarwinAppPaths(deps.userHomeDir) {
			if magpiePathExists(deps.stat, candidate) {
				return true
			}
		}
	}
	return false
}

func magpieDarwinAppPaths(userHomeDir func() (string, error)) []string {
	paths := []string{"/Applications/magpie.app", "/Applications/Magpie.app"}
	if userHomeDir == nil {
		return paths
	}
	if home, err := userHomeDir(); err == nil {
		if trimmed := strings.TrimSpace(home); trimmed != "" {
			paths = append(paths,
				filepath.Join(trimmed, "Applications", "magpie.app"),
				filepath.Join(trimmed, "Applications", "Magpie.app"),
			)
		}
	}
	return paths
}

func magpiePathExists(stat func(string) (os.FileInfo, error), path string) bool {
	if stat == nil || strings.TrimSpace(path) == "" {
		return false
	}
	_, err := stat(path)
	return err == nil
}
