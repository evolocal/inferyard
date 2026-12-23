package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	MagpieProviderID        = "inferyard"
	MagpieProviderName      = "InferYard"
	MagpieProjectWebsiteURL = "https://github.com/evolocal/inferyard"
	MagpieWebsiteURL        = "https://usemagpie.ai"
	MagpiePluginLink        = "magpie://plugin?name=%40magpie-community%2Finferyard"
	MagpieProviderIconURL   = "https://raw.githubusercontent.com/evolocal/inferyard/3576eaefc7f728c259cf9262e10a6177f546da52/assets/logo-icon.svg"
	magpieProbeTimeout      = 600 * time.Millisecond
	magpieBundleID          = "com.yetone.magpie"
	// The gateway ignores keys. A placeholder keeps Magpie's import from asking for one.
	magpiePlaceholderKey = "not-needed"
	// Magpie offers nothing for this long after every picked model left the list.
	magpiePickWait = time.Hour
)

type (
	// MagpieStatus describes how the local Magpie app reaches InferYard. A provider
	// is either imported from the gateway link or supplied by the community plugin
	// (ViaPlugin), which finds running services itself and uses the gateway only for
	// "current", which plugin versions before 0.1.2 do not offer.
	// ShownModels are the plugin's models Magpie offers. Magpie lists them again
	// about hourly, so they can lag behind the services running here.
	MagpieStatus struct {
		// Installed means the app was found or answers. Settings left behind by an
		// uninstalled Magpie do not count.
		Installed bool `json:"installed"`
		// LaunchCommand opens Magpie's window; empty when the app was not found.
		LaunchCommand          []string `json:"-"`
		Running                bool     `json:"running"`
		Version                string   `json:"version,omitempty"`
		Port                   int      `json:"port"`
		ViaPlugin              bool     `json:"via_plugin"`
		PluginOff              bool     `json:"plugin_off"`
		PluginSignedIn         bool     `json:"plugin_signed_in"`
		ShownModels            []string `json:"shown_models,omitempty"`
		ProviderConfigured     bool     `json:"provider_configured"`
		ProviderEnabled        bool     `json:"provider_enabled"`
		ProviderChatURL        string   `json:"provider_chat_url,omitempty"`
		ProviderURLMatches     bool     `json:"provider_url_matches"`
		ProviderCurrentExposed bool     `json:"provider_current_exposed"`
		GatewayBaseURL         string   `json:"gateway_base_url"`
		GatewayRunning         bool     `json:"gateway_running"`
		GatewayError           string   `json:"gateway_error,omitempty"`
		ImportDeepLink         string   `json:"import_deep_link"`
	}
	// MagpieModels compares the running services with what Magpie shows, by the
	// ids to look for in Magpie.
	MagpieModels struct {
		Usable, Missing, Stopped []string
	}
	magpieProbeDeps struct {
		goos, gatewayBaseURL, gatewayError string
		gatewayRunning                     bool
		getenv                             func(string) string
		userHomeDir                        func() (string, error)
		readFile                           func(string) ([]byte, error)
		stat                               func(string) (os.FileInfo, error)
		lookPath                           func(string) (string, error)
		httpClient                         *http.Client
		helloURL                           func(port int) string
	}
	magpieProvider struct {
		ID, Chat string
		// Hidden marks a plugin's provider the user removed; its sign-in stays.
		Off, Hidden, NoModels        bool
		Models, PickedFrom, Delisted []string
		DelistedAt                   time.Time
	}
	magpiePlugin struct {
		Spec string
		Off  bool
	}
	magpiePluginProvider struct {
		ID, Spec string
		SignedIn bool
		Models   []struct{ ID string }
	}
)

var magpieProbeHTTPClient = &http.Client{
	Timeout:       magpieProbeTimeout,
	Transport:     &http.Transport{Proxy: nil, DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

func MagpieImportDeepLink(gw string) string {
	return "magpie://import?" + url.Values{"id": {MagpieProviderID}, "name": {MagpieProviderName}, "chat": {defaultGatewayBaseURL(gw)}, "key": {magpiePlaceholderKey}, "models": {LocalGatewayCurrentModel}, "icon": {MagpieProviderIconURL}, "website": {MagpieProjectWebsiteURL}}.Encode()
}

func DetectMagpie(ctx context.Context) MagpieStatus { return (*Service)(nil).DetectMagpie(ctx) }

func (s *Service) DetectMagpie(ctx context.Context) MagpieStatus {
	deps := magpieProbeDeps{goos: runtime.GOOS, getenv: os.Getenv, userHomeDir: os.UserHomeDir, readFile: os.ReadFile, stat: os.Stat, lookPath: exec.LookPath, httpClient: magpieProbeHTTPClient, helloURL: magpieHelloURL}
	if s != nil {
		gw := s.GatewayStatus()
		deps.gatewayBaseURL, deps.gatewayRunning, deps.gatewayError = gw.BaseURL, gw.Running, strings.TrimSpace(gw.Error)
	}
	return detectMagpieWithDeps(ctx, deps)
}

func magpieHelloURL(port int) string { return fmt.Sprintf("http://127.0.0.1:%d/api/hello", port) }

func detectMagpieWithDeps(ctx context.Context, deps magpieProbeDeps) MagpieStatus {
	ctx, gwErr := normalizeProgressCtx(ctx), strings.TrimSpace(deps.gatewayError)
	st := MagpieStatus{Port: 3425, GatewayRunning: gwErr == "" && deps.gatewayRunning, GatewayError: gwErr}
	if gwErr == "" {
		st.GatewayBaseURL = defaultGatewayBaseURL(deps.gatewayBaseURL)
		st.ImportDeepLink = MagpieImportDeepLink(st.GatewayBaseURL)
	}
	home, dir := magpieDirs(deps)
	if dir != "" && deps.readFile != nil {
		st.readConfig(dir, deps.readFile)
	}
	st.Version, st.Running = probeMagpieHello(ctx, deps, st.Port)
	st.LaunchCommand = magpieLaunchCommand(deps, home, st.Running)
	st.Installed = st.Running || len(st.LaunchCommand) > 0
	return st
}

func magpieDirs(deps magpieProbeDeps) (home, config string) {
	if deps.userHomeDir != nil {
		h, _ := deps.userHomeDir()
		home = strings.TrimSpace(h)
	}
	if deps.getenv != nil {
		if xdg := strings.TrimSpace(deps.getenv("XDG_CONFIG_HOME")); xdg != "" {
			return home, filepath.Join(xdg, "magpie")
		}
	}
	if home == "" {
		return "", ""
	}
	return home, filepath.Join(home, ".config", "magpie")
}

// readConfig fills the port and provider state from Magpie's own files.
func (st *MagpieStatus) readConfig(dir string, readFile func(string) ([]byte, error)) {
	read := func(name string) []byte { raw, _ := readFile(filepath.Join(dir, name)); return raw }
	var cfg struct{ Port int }
	if json.Unmarshal(read("settings.json"), &cfg) == nil && cfg.Port >= 1 && cfg.Port <= 65535 {
		st.Port = cfg.Port
	}
	var provider magpieProvider
	providers := decodeMagpieList[magpieProvider](read("providers.json"), "providers")
	i := slices.IndexFunc(providers, func(p magpieProvider) bool {
		return strings.EqualFold(strings.TrimSpace(p.ID), MagpieProviderID)
	})
	if i >= 0 {
		provider = providers[i]
	}
	st.ProviderChatURL = strings.TrimSpace(provider.Chat)
	if st.ProviderChatURL != "" {
		gw := normalizeGatewayBaseURL(st.GatewayBaseURL)
		st.ProviderConfigured, st.ProviderEnabled = true, !provider.Off
		st.ProviderURLMatches = st.GatewayError == "" && gw != "" && normalizeGatewayBaseURL(st.ProviderChatURL) == gw
		st.ProviderCurrentExposed = !provider.NoModels && (len(provider.Models) == 0 || slices.ContainsFunc(provider.Models, func(m string) bool { return strings.TrimSpace(m) == LocalGatewayCurrentModel }))
	} else {
		st.readPlugin(read, provider)
	}
}

// readPlugin recognizes the InferYard plugin. Its provider entry has no chat URL,
// so it must not be mistaken for an outdated gateway import.
func (st *MagpieStatus) readPlugin(read func(string) []byte, provider magpieProvider) {
	var served magpiePluginProvider
	for _, p := range decodeMagpieList[magpiePluginProvider](read("plugin-providers.json"), "providers") {
		if strings.EqualFold(strings.TrimSpace(p.ID), MagpieProviderID) {
			served = p
		}
	}
	for _, p := range decodeMagpieList[magpiePlugin](read("plugins.json"), "plugins") {
		if (served.Spec != "" && p.Spec == served.Spec) || magpiePluginName(p.Spec) == MagpieProviderID {
			st.ViaPlugin, st.ProviderConfigured = true, true
			st.PluginOff, st.PluginSignedIn = p.Off, served.SignedIn
			st.ProviderEnabled = !p.Off && !provider.Off && !provider.Hidden
			st.ShownModels = magpieShownModels(provider, served)
			st.ProviderCurrentExposed = st.GatewayError == "" && slices.Contains(st.ShownModels, LocalGatewayCurrentModel)
			return
		}
	}
}

// magpieShownModels follows Magpie's own rule: without picks every listed model is
// shown; with picks, those plus models listed since, unless a listed one was left out.
func magpieShownModels(provider magpieProvider, served magpiePluginProvider) []string {
	waiting := len(provider.Models) == 0 && len(provider.Delisted) > 0 && time.Since(provider.DelistedAt) < magpiePickWait
	if provider.NoModels || waiting {
		return nil
	}
	shown, added := slices.Clone(provider.Models), []string(nil)
	for _, m := range served.Models {
		switch {
		case slices.Contains(shown, m.ID):
		case len(shown) > 0 && (provider.PickedFrom == nil || slices.Contains(provider.PickedFrom, m.ID)):
			return shown
		default:
			added = append(added, m.ID)
		}
	}
	return append(shown, added...)
}

// PluginModels matches running services with the models Magpie shows.
func (st MagpieStatus) PluginModels(routes []GatewayRoute) MagpieModels {
	var out MagpieModels
	for _, r := range routes {
		i := slices.IndexFunc(st.ShownModels, func(id string) bool { return magpieServes(id, r) })
		if i < 0 {
			out.Missing = append(out.Missing, magpieModelID(r))
		} else if !slices.Contains(out.Usable, st.ShownModels[i]) {
			out.Usable = append(out.Usable, st.ShownModels[i])
		}
	}
	for _, id := range st.ShownModels {
		if id != LocalGatewayCurrentModel && !slices.ContainsFunc(routes, func(r GatewayRoute) bool { return magpieServes(id, r) }) {
			out.Stopped = append(out.Stopped, id)
		}
	}
	return out
}

// magpieServes reports whether the plugin's id names the route's model. The plugin
// adds "@<engine>" when names collide.
func magpieServes(id string, r GatewayRoute) bool {
	want := magpieModelID(r)
	return id == want || strings.HasPrefix(id, want+"@")
}

// magpieModelID is the plugin's id for a route: remote models start with their node's
// name, so the same model on two machines stays apart.
func magpieModelID(r GatewayRoute) string {
	if r.Scope != "remote" {
		return r.UpstreamModel
	}
	slug := func(name string) string {
		return strings.Join(strings.FieldsFunc(strings.ToLower(name), func(c rune) bool { return (c < 'a' || c > 'z') && (c < '0' || c > '9') }), "-")
	}
	return cmp.Or(slug(r.NodeName), slug(r.NodeID), "node") + "/" + r.UpstreamModel
}

// magpiePluginName is a plugin spec without its scope and version:
// "@magpie-community/inferyard@latest" is "inferyard".
func magpiePluginName(spec string) string {
	spec = strings.TrimSpace(spec)
	if at := strings.LastIndex(spec, "@"); at > 0 {
		spec = spec[:at]
	}
	return path.Base(strings.TrimPrefix(spec, "npm:"))
}

// decodeMagpieList reads a Magpie file holding either a bare list or an object
// with the list under key.
func decodeMagpieList[T any](raw []byte, key string) []T {
	var list []T
	if json.Unmarshal(raw, &list) == nil {
		return list
	}
	var wrapped map[string]json.RawMessage
	if json.Unmarshal(raw, &wrapped) != nil || json.Unmarshal(wrapped[key], &list) != nil {
		return nil
	}
	return list
}

func probeMagpieHello(ctx context.Context, deps magpieProbeDeps, port int) (string, bool) {
	helloURL, client := magpieHelloURL, magpieProbeHTTPClient
	if deps.helloURL != nil {
		helloURL = deps.helloURL
	}
	if deps.httpClient != nil {
		c := *deps.httpClient
		c.Timeout, c.CheckRedirect = min(cmp.Or(c.Timeout, magpieProbeTimeout), magpieProbeTimeout), magpieProbeHTTPClient.CheckRedirect
		client = &c
	}
	ctx, cancel := context.WithTimeout(ctx, magpieProbeTimeout)
	defer cancel()
	code, body, err := httpGetBounded(ctx, client, helloURL(port), "application/json", "", 64*1024)
	var hello struct{ Name, Version string }
	if err != nil || code != http.StatusOK || json.Unmarshal(body, &hello) != nil || strings.TrimSpace(hello.Name) != "magpie" {
		return "", false
	}
	return strings.TrimSpace(hello.Version), true
}

// magpieLaunchCommand finds the installed app. A running macOS app outside the usual
// folders can still be opened by its bundle ID.
func magpieLaunchCommand(deps magpieProbeDeps, home string, running bool) []string {
	exists := func(p string) bool {
		if deps.stat == nil {
			return false
		}
		_, err := deps.stat(p)
		return err == nil
	}
	if deps.goos == "darwin" {
		dirs := []string{"/Applications"}
		if home != "" {
			dirs = append(dirs, filepath.Join(home, "Applications"))
		}
		for _, dir := range dirs {
			for _, name := range []string{"Magpie.app", "magpie.app"} {
				if app := filepath.Join(dir, name); exists(app) {
					return []string{"open", app}
				}
			}
		}
		if running {
			return []string{"open", "-b", magpieBundleID}
		}
	}
	if deps.lookPath != nil {
		if bin, err := deps.lookPath("magpie"); err == nil {
			return []string{bin}
		}
	}
	if deps.goos == "windows" && deps.getenv != nil {
		if local := strings.TrimSpace(deps.getenv("LOCALAPPDATA")); local != "" {
			if bin := filepath.Join(local, "Programs", "magpie", "magpie.exe"); exists(bin) {
				return []string{bin}
			}
		}
	}
	return nil
}

// LaunchMagpie opens Magpie's window, starting the app when needed.
func LaunchMagpie(command []string) error {
	if len(command) == 0 {
		return errors.New("magpie app not found")
	}
	cmd := exec.Command(command[0], command[1:]...)
	if command[0] == "open" {
		return cmd.Run()
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}
