package core

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func detectMagpieFiles(t *testing.T, files map[string]string) MagpieStatus {
	t.Helper()
	home := t.TempDir()
	for name, body := range files {
		mustWriteFile(t, filepath.Join(home, ".config", "magpie", name), []byte(body), 0o600)
	}
	return detectMagpieWithDeps(t.Context(), magpieProbeDeps{
		goos: "linux", userHomeDir: func() (string, error) { return home, nil }, readFile: os.ReadFile,
		lookPath:       func(string) (string, error) { return "", errors.New("not found") },
		httpClient:     &http.Client{Transport: refusedTransport{}},
		gatewayBaseURL: "http://127.0.0.1:11435/v1", gatewayRunning: true,
	})
}

type refusedTransport struct{}

func (refusedTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection refused")
}

func TestDetectMagpiePlugin(t *testing.T) {
	const (
		picks    = `{"providers":[{"id":"inferyard","models":["SmolLM2 135M Instruct"]}]}`
		signedIn = `[{"id":"inferyard","spec":"@magpie-community/inferyard@latest","signedIn":true}]`
		added    = `{"plugins":[{"spec":"@magpie-community/inferyard@latest"}]}`
	)
	for _, tc := range []struct {
		name                                                            string
		files                                                           map[string]string
		installed, viaPlugin, configured, enabled, signedIn, urlMatches bool
	}{
		{"plugin in use", map[string]string{"providers.json": picks, "plugin-providers.json": signedIn, "plugins.json": added}, true, true, true, true, true, false},
		{"plugin without picks", map[string]string{"plugin-providers.json": signedIn, "plugins.json": added}, true, true, true, true, true, false},
		{"plugin not signed in", map[string]string{"plugins.json": added}, true, true, true, true, false, false},
		{"plugin turned off", map[string]string{"plugin-providers.json": signedIn, "plugins.json": `{"plugins":[{"spec":"@magpie-community/inferyard@latest","off":true}]}`}, true, true, true, false, true, false},
		{"plugin from a path", map[string]string{"plugin-providers.json": `[{"id":"inferyard","spec":"./local.js","signedIn":true}]`, "plugins.json": `{"plugins":[{"spec":"./local.js"}]}`}, true, true, true, true, true, false},
		{"plugin removed", map[string]string{"providers.json": picks, "plugin-providers.json": signedIn, "plugins.json": `{"plugins":[]}`}, true, false, false, false, false, false},
		{"gateway import wins", map[string]string{"providers.json": `[{"id":"inferyard","chat":"http://127.0.0.1:11435/v1","models":["current"]}]`, "plugin-providers.json": signedIn, "plugins.json": added}, true, false, true, true, false, true},
		{"nothing here", nil, false, false, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := detectMagpieFiles(t, tc.files)
			if st.Installed != tc.installed || st.ViaPlugin != tc.viaPlugin || st.ProviderConfigured != tc.configured || st.ProviderEnabled != tc.enabled || st.PluginSignedIn != tc.signedIn || st.ProviderURLMatches != tc.urlMatches {
				t.Fatalf("status = %+v", st)
			}
		})
	}
}

func TestMagpiePluginName(t *testing.T) {
	for spec, want := range map[string]string{
		"@magpie-community/inferyard@latest": "inferyard", "@magpie-community/inferyard": "inferyard", "inferyard@0.1.0": "inferyard",
		"npm:inferyard": "inferyard", "@magpie-community/page-day-card@latest": "page-day-card",
	} {
		if got := magpiePluginName(spec); got != want {
			t.Errorf("magpiePluginName(%q) = %q, want %q", spec, got, want)
		}
	}
}
