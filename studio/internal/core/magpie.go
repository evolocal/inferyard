package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	MagpiePluginPackage   = "@magpie-community/inferyard"
	MagpiePluginShortName = "inferyard"
	MagpiePluginDeepLink  = "magpie://plugin?name=%40magpie-community%2Finferyard"
	MagpieInstallCommand  = "magpie plugin add inferyard"
	MagpieWebsiteURL      = "https://usemagpie.ai"
	magpieDefaultPort     = 3425
	magpieProbeTimeout    = 600 * time.Millisecond
	magpieHelloMaxBytes   = 64 * 1024
)

// MagpieStatus reports whether Magpie and the InferYard plugin are installed locally.
type MagpieStatus struct {
	Installed       bool   `json:"installed"`
	Running         bool   `json:"running"`
	Version         string `json:"version,omitempty"`
	Port            int    `json:"port"`
	PluginInstalled bool   `json:"plugin_installed"`
	PluginEnabled   bool   `json:"plugin_enabled"`
}

type magpieProbeDeps struct {
	goos        string
	getenv      func(string) string
	userHomeDir func() (string, error)
	readFile    func(string) ([]byte, error)
	stat        func(string) (os.FileInfo, error)
	lookPath    func(string) (string, error)
	httpClient  *http.Client
	helloURL    func(port int) string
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

func defaultMagpieProbeDeps() magpieProbeDeps {
	return magpieProbeDeps{
		goos:        runtime.GOOS,
		getenv:      os.Getenv,
		userHomeDir: os.UserHomeDir,
		readFile:    os.ReadFile,
		stat:        os.Stat,
		lookPath:    exec.LookPath,
		httpClient:  magpieProbeHTTPClient,
		helloURL: func(port int) string {
			return fmt.Sprintf("http://127.0.0.1:%d/api/hello", port)
		},
	}
}

// DetectMagpie probes whether Magpie is running or installed locally.
// All checks are strictly read-only and never create files or directories.
func (s *Service) DetectMagpie(ctx context.Context) MagpieStatus {
	return DetectMagpie(ctx)
}

// DetectMagpie probes whether Magpie is running or installed locally.
// All checks are strictly read-only and never create files or directories.
func DetectMagpie(ctx context.Context) MagpieStatus {
	return detectMagpieWithDeps(ctx, defaultMagpieProbeDeps())
}

func detectMagpieWithDeps(ctx context.Context, deps magpieProbeDeps) MagpieStatus {
	if ctx == nil {
		ctx = context.Background()
	}
	settingsPath := magpieSettingsPath(deps.getenv, deps.userHomeDir)
	port, settingsExists := readMagpieSettings(settingsPath, deps.readFile)
	pluginInstalled, pluginEnabled := readMagpiePluginState(magpiePluginsPath(settingsPath), deps.readFile)
	status := MagpieStatus{
		Port:            port,
		PluginInstalled: pluginInstalled,
		PluginEnabled:   pluginEnabled,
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

	status.Installed = pluginInstalled || detectMagpieInstalled(settingsPath, settingsExists, deps)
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

func magpiePluginsPath(settingsPath string) string {
	if strings.TrimSpace(settingsPath) == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(settingsPath), "plugins.json")
}

func readMagpiePluginState(pluginsPath string, readFile func(string) ([]byte, error)) (installed, enabled bool) {
	if pluginsPath == "" || readFile == nil {
		return false, false
	}
	raw, err := readFile(pluginsPath)
	if err != nil {
		return false, false
	}
	var doc struct {
		Plugins []struct {
			Spec string `json:"spec"`
			Off  bool   `json:"off"`
		} `json:"plugins"`
	}
	if json.Unmarshal(raw, &doc) != nil {
		return false, false
	}
	for _, entry := range doc.Plugins {
		if !isInferYardMagpieSpec(entry.Spec) {
			continue
		}
		installed = true
		if !entry.Off {
			enabled = true
		}
	}
	return installed, enabled
}

func isInferYardMagpieSpec(spec string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(spec))
	if trimmed == "" {
		return false
	}
	if after, ok := strings.CutPrefix(trimmed, "npm:"); ok {
		trimmed = strings.TrimSpace(after)
	}
	if strings.HasPrefix(trimmed, "@") {
		slash := strings.IndexByte(trimmed, '/')
		if slash < 0 {
			return false
		}
		if at := strings.LastIndexByte(trimmed, '@'); at > slash {
			trimmed = trimmed[:at]
		}
	} else if at := strings.IndexByte(trimmed, '@'); at > 0 {
		trimmed = trimmed[:at]
	}
	return trimmed == MagpiePluginPackage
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
