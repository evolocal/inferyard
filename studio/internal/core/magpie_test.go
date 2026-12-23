package core

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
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
		name                                                 string
		files                                                map[string]string
		viaPlugin, configured, enabled, signedIn, urlMatches bool
	}{
		{"plugin in use", map[string]string{"providers.json": picks, "plugin-providers.json": signedIn, "plugins.json": added}, true, true, true, true, false},
		{"plugin offering current", map[string]string{"plugin-providers.json": `[{"id":"inferyard","spec":"@magpie-community/inferyard@latest","signedIn":true,"models":[{"id":"current"}]}]`, "plugins.json": added}, true, true, true, true, false},
		{"plugin without picks", map[string]string{"plugin-providers.json": signedIn, "plugins.json": added}, true, true, true, true, false},
		{"plugin not signed in", map[string]string{"plugins.json": added}, true, true, true, false, false},
		{"plugin turned off", map[string]string{"plugin-providers.json": signedIn, "plugins.json": `{"plugins":[{"spec":"@magpie-community/inferyard@latest","off":true}]}`}, true, true, false, true, false},
		{"provider removed in Magpie", map[string]string{"providers.json": `[{"id":"inferyard","hidden":true}]`, "plugin-providers.json": signedIn, "plugins.json": added}, true, true, false, true, false},
		{"plugin from a path", map[string]string{"plugin-providers.json": `[{"id":"inferyard","spec":"./local.js","signedIn":true}]`, "plugins.json": `{"plugins":[{"spec":"./local.js"}]}`}, true, true, true, true, false},
		{"plugin removed", map[string]string{"providers.json": picks, "plugin-providers.json": signedIn, "plugins.json": `{"plugins":[]}`}, false, false, false, false, false},
		{"gateway import wins", map[string]string{"providers.json": `[{"id":"inferyard","chat":"http://127.0.0.1:11435/v1","models":["current"]}]`, "plugin-providers.json": signedIn, "plugins.json": added}, false, true, true, false, true},
		{"nothing here", nil, false, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := detectMagpieFiles(t, tc.files)
			if st.Installed {
				t.Error("settings alone must not count as an installed app")
			}
			if want := tc.name == "plugin offering current" || tc.urlMatches; st.ProviderCurrentExposed != want {
				t.Errorf("current exposed = %v, want %v", st.ProviderCurrentExposed, want)
			}
			if st.ViaPlugin != tc.viaPlugin || st.ProviderConfigured != tc.configured || st.ProviderEnabled != tc.enabled || st.PluginSignedIn != tc.signedIn || st.ProviderURLMatches != tc.urlMatches {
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

func TestMagpieShownModels(t *testing.T) {
	served := `[{"id":"inferyard","spec":"@magpie-community/inferyard","signedIn":true,"models":[{"id":"a"},{"id":"b"}]}]`
	for _, tc := range []struct {
		name, provider string
		want           []string
	}{
		{"no picks shows the list", `{"id":"inferyard"}`, []string{"a", "b"}},
		{"new model joins full picks", `{"id":"inferyard","models":["a"],"pickedFrom":["a"]}`, []string{"a", "b"}},
		{"left out model stays out", `{"id":"inferyard","models":["a"],"pickedFrom":["a","b"]}`, []string{"a"}},
		{"picks alone", `{"id":"inferyard","models":["a"]}`, []string{"a"}},
		{"stopped pick stays", `{"id":"inferyard","models":["old"],"pickedFrom":["old"]}`, []string{"old", "a", "b"}},
		{"picks just left the list", `{"id":"inferyard","delisted":["old"],"delistedAt":"` + time.Now().Format(time.RFC3339) + `"}`, nil},
		{"picks left long ago", `{"id":"inferyard","delisted":["old"],"delistedAt":"` + time.Now().Add(-2*time.Hour).Format(time.RFC3339) + `"}`, []string{"a", "b"}},
		{"none selected", `{"id":"inferyard","noModels":true}`, nil},
	} {
		st := detectMagpieFiles(t, map[string]string{"providers.json": "[" + tc.provider + "]", "plugin-providers.json": served, "plugins.json": `{"plugins":[{"spec":"@magpie-community/inferyard"}]}`})
		if !slices.Equal(st.ShownModels, tc.want) {
			t.Errorf("%s: shown = %v, want %v", tc.name, st.ShownModels, tc.want)
		}
	}
}

func TestMagpiePluginModels(t *testing.T) {
	st := MagpieStatus{ShownModels: []string{"current", "qwen@llama-cpp", "studio-mac/org/gemma", "old"}}
	got := st.PluginModels([]GatewayRoute{
		{Scope: "local", UpstreamModel: "qwen"}, {Scope: "remote", NodeName: "Studio Mac", UpstreamModel: "org/gemma"}, {Scope: "remote", NodeName: "Mac B", UpstreamModel: "org/gemma"}, {Scope: "local", UpstreamModel: "org/gemma"},
	})
	if !slices.Equal(got.Usable, []string{"qwen@llama-cpp", "studio-mac/org/gemma"}) || !slices.Equal(got.Missing, []string{"mac-b/org/gemma", "org/gemma"}) || !slices.Equal(got.Stopped, []string{"old"}) {
		t.Fatalf("models = %+v", got)
	}
}

func TestMagpieLaunchCommand(t *testing.T) {
	const local = "/users/me/AppData/Local"
	winExe := filepath.Join(local, "Programs", "magpie", "magpie.exe")
	for _, tc := range []struct {
		name, goos, present, onPath string
		running                     bool
		want                        []string
	}{
		{"mac app", "darwin", "/Applications/Magpie.app", "", false, []string{"open", filepath.FromSlash("/Applications/Magpie.app")}},
		{"mac user app", "darwin", "/home/me/Applications/Magpie.app", "", false, []string{"open", filepath.FromSlash("/home/me/Applications/Magpie.app")}},
		{"mac running elsewhere", "darwin", "", "", true, []string{"open", "-b", magpieBundleID}},
		{"mac uninstalled", "darwin", "", "", false, nil},
		{"windows default folder", "windows", winExe, "", false, []string{winExe}},
		{"on path", "linux", "", "/usr/bin/magpie", false, []string{"/usr/bin/magpie"}},
		{"linux uninstalled", "linux", "", "", false, nil},
	} {
		deps := magpieProbeDeps{
			goos:   tc.goos,
			getenv: func(k string) string { return map[string]string{"LOCALAPPDATA": local}[k] },
			stat: func(p string) (os.FileInfo, error) {
				if tc.present != "" && p == filepath.FromSlash(tc.present) {
					return nil, nil
				}
				return nil, os.ErrNotExist
			},
			lookPath: func(string) (string, error) {
				if tc.onPath == "" {
					return "", os.ErrNotExist
				}
				return tc.onPath, nil
			},
		}
		if got := magpieLaunchCommand(deps, "/home/me", tc.running); !slices.Equal(got, tc.want) {
			t.Errorf("%s: command = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestMagpieImportLinkNeedsNoKey(t *testing.T) {
	u, err := url.Parse(MagpieImportDeepLink("http://127.0.0.1:11435/v1"))
	if err != nil || u.Query().Get("key") == "" || u.Query().Get("models") != LocalGatewayCurrentModel {
		t.Fatalf("link = %v, err = %v", u, err)
	}
}
