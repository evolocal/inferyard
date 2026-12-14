package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestMagpieConstants(t *testing.T) {
	if MagpiePluginPackage != "@magpie-community/inferyard" {
		t.Fatalf("unexpected MagpiePluginPackage: %q", MagpiePluginPackage)
	}
	if MagpiePluginShortName != "inferyard" {
		t.Fatalf("unexpected MagpiePluginShortName: %q", MagpiePluginShortName)
	}
	if MagpiePluginDeepLink != "magpie://plugin?name=%40magpie-community%2Finferyard" {
		t.Fatalf("unexpected MagpiePluginDeepLink: %q", MagpiePluginDeepLink)
	}
	if MagpieInstallCommand != "magpie plugin add inferyard" {
		t.Fatalf("unexpected MagpieInstallCommand: %q", MagpieInstallCommand)
	}
	if MagpieWebsiteURL != "https://usemagpie.ai" {
		t.Fatalf("unexpected MagpieWebsiteURL: %q", MagpieWebsiteURL)
	}
}

func offlineMagpieDeps(t *testing.T, home string) magpieProbeDeps {
	t.Helper()
	return magpieProbeDeps{
		goos:        "linux",
		getenv:      func(string) string { return "" },
		userHomeDir: func() (string, error) { return home, nil },
		readFile:    os.ReadFile,
		stat:        os.Stat,
		lookPath:    func(string) (string, error) { return "", errors.New("not found") },
		httpClient: &http.Client{
			Transport: magpieRoundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("connection refused")
			}),
		},
	}
}

type magpieRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn magpieRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return fn(req)
}

func TestDetectMagpieRunningDefaultPort(t *testing.T) {
	var seenPath string
	var seenPort int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"magpie","version":"0.14.2"}`))
	}))
	defer srv.Close()

	deps := offlineMagpieDeps(t, t.TempDir())
	deps.httpClient = srv.Client()
	deps.helloURL = func(port int) string {
		seenPort = port
		return srv.URL + "/api/hello"
	}

	got := detectMagpieWithDeps(context.Background(), deps)
	if !got.Installed || !got.Running || got.Version != "0.14.2" || got.Port != magpieDefaultPort {
		t.Fatalf("unexpected running status: %+v", got)
	}
	if seenPort != magpieDefaultPort || seenPath != "/api/hello" {
		t.Fatalf("expected default port %d and /api/hello, got port=%d path=%q", magpieDefaultPort, seenPort, seenPath)
	}
}

func TestDetectMagpieRunningCustomPortFromXDG(t *testing.T) {
	xdgDir := t.TempDir()
	homeDir := t.TempDir()
	cfgPath := filepath.Join(xdgDir, "magpie", "settings.json")
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, []byte(`{"port":4519}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Home config has a different port; XDG_CONFIG_HOME must win.
	homeCfg := filepath.Join(homeDir, ".config", "magpie", "settings.json")
	if err := os.MkdirAll(filepath.Dir(homeCfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(homeCfg, []byte(`{"port":9999}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var seenPort int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"magpie","version":"1.2.0"}`))
	}))
	defer srv.Close()

	deps := offlineMagpieDeps(t, homeDir)
	deps.getenv = func(k string) string {
		if k == "XDG_CONFIG_HOME" {
			return xdgDir
		}
		return ""
	}
	deps.httpClient = srv.Client()
	deps.helloURL = func(port int) string {
		seenPort = port
		return srv.URL + "/api/hello"
	}

	got := detectMagpieWithDeps(context.Background(), deps)
	if !got.Installed || !got.Running || got.Version != "1.2.0" || got.Port != 4519 || seenPort != 4519 {
		t.Fatalf("expected custom XDG port 4519 running, got status=%+v seenPort=%d", got, seenPort)
	}
}

func TestDetectMagpieRunningCustomPortFromHomeConfig(t *testing.T) {
	homeDir := t.TempDir()
	homeCfg := filepath.Join(homeDir, ".config", "magpie", "settings.json")
	if err := os.MkdirAll(filepath.Dir(homeCfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(homeCfg, []byte(`{"port":4712}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var seenPort int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"name":"magpie","version":"1.3.0"}`))
	}))
	defer srv.Close()

	deps := offlineMagpieDeps(t, homeDir)
	deps.httpClient = srv.Client()
	deps.helloURL = func(port int) string {
		seenPort = port
		return srv.URL + "/api/hello"
	}

	got := detectMagpieWithDeps(context.Background(), deps)
	if !got.Installed || !got.Running || got.Version != "1.3.0" || got.Port != 4712 || seenPort != 4712 {
		t.Fatalf("expected custom ~/.config port 4712 running, got status=%+v seenPort=%d", got, seenPort)
	}
}

func TestDetectMagpieHelloNonMagpieRedirectAndError(t *testing.T) {
	cases := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{
			name: "other_service_json",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"name":"other-app","version":"9.9.9"}`))
			},
		},
		{
			name: "non_200_status",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = w.Write([]byte(`{"name":"magpie","version":"1.0.0"}`))
			},
		},
		{
			name: "redirect_disabled",
			handler: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/hello" {
					http.Redirect(w, r, "/final", http.StatusFound)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"name":"magpie","version":"1.0.0"}`))
			},
		},
		{
			name: "invalid_hello_json",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`not-json`))
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(tc.handler)
			defer srv.Close()

			deps := offlineMagpieDeps(t, t.TempDir())
			deps.httpClient = srv.Client()
			deps.helloURL = func(int) string { return srv.URL + "/api/hello" }

			got := detectMagpieWithDeps(context.Background(), deps)
			if got.Running || got.Installed || got.Version != "" || got.Port != magpieDefaultPort {
				t.Fatalf("expected not running/installed for %s, got %+v", tc.name, got)
			}
		})
	}
}

func TestDetectMagpieInstalledNotRunningSources(t *testing.T) {
	t.Run("lookpath_cli", func(t *testing.T) {
		deps := offlineMagpieDeps(t, t.TempDir())
		deps.lookPath = func(bin string) (string, error) {
			if bin == "magpie" {
				return "/usr/local/bin/magpie", nil
			}
			return "", errors.New("not found")
		}
		got := detectMagpieWithDeps(context.Background(), deps)
		if !got.Installed || got.Running || got.Port != magpieDefaultPort {
			t.Fatalf("expected installed via PATH, got %+v", got)
		}
	})

	t.Run("darwin_system_applications_bundle", func(t *testing.T) {
		deps := offlineMagpieDeps(t, t.TempDir())
		deps.goos = "darwin"
		tmpFile := filepath.Join(t.TempDir(), "marker")
		if err := os.WriteFile(tmpFile, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		markerInfo, err := os.Stat(tmpFile)
		if err != nil {
			t.Fatal(err)
		}
		deps.stat = func(p string) (os.FileInfo, error) {
			if p == "/Applications/magpie.app" {
				return markerInfo, nil
			}
			return nil, os.ErrNotExist
		}
		got := detectMagpieWithDeps(context.Background(), deps)
		if !got.Installed || got.Running {
			t.Fatalf("expected installed via /Applications/magpie.app, got %+v", got)
		}
	})

	t.Run("darwin_user_applications_bundle", func(t *testing.T) {
		home := t.TempDir()
		userApp := filepath.Join(home, "Applications", "magpie.app")
		if err := os.MkdirAll(userApp, 0o755); err != nil {
			t.Fatal(err)
		}
		deps := offlineMagpieDeps(t, home)
		deps.goos = "darwin"
		got := detectMagpieWithDeps(context.Background(), deps)
		if !got.Installed || got.Running {
			t.Fatalf("expected installed via ~/Applications/magpie.app, got %+v", got)
		}
	})

	t.Run("settings_file_exists_with_corrupt_json", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, ".config", "magpie", "settings.json")
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgPath, []byte(`{corrupt`), 0o600); err != nil {
			t.Fatal(err)
		}
		deps := offlineMagpieDeps(t, home)
		got := detectMagpieWithDeps(context.Background(), deps)
		if !got.Installed || got.Running || got.Port != magpieDefaultPort {
			t.Fatalf("expected installed with fallback port %d for corrupt settings.json, got %+v", magpieDefaultPort, got)
		}
	})

	t.Run("settings_file_exists_with_invalid_port", func(t *testing.T) {
		home := t.TempDir()
		cfgPath := filepath.Join(home, ".config", "magpie", "settings.json")
		if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(cfgPath, []byte(`{"port":99999}`), 0o600); err != nil {
			t.Fatal(err)
		}
		deps := offlineMagpieDeps(t, home)
		got := detectMagpieWithDeps(context.Background(), deps)
		if !got.Installed || got.Running || got.Port != magpieDefaultPort {
			t.Fatalf("expected fallback port %d for out-of-range port, got %+v", magpieDefaultPort, got)
		}
	})
}

func TestDetectMagpieNotInstalledIsReadOnly(t *testing.T) {
	home := t.TempDir()
	deps := offlineMagpieDeps(t, home)
	got := detectMagpieWithDeps(context.Background(), deps)
	if got.Installed || got.Running || got.Version != "" || got.Port != magpieDefaultPort {
		t.Fatalf("expected not installed, got %+v", got)
	}
	if _, err := os.Stat(filepath.Join(home, ".config")); !os.IsNotExist(err) {
		t.Fatalf("DetectMagpie must not create config directories, stat err=%v", err)
	}
}

func TestDetectMagpiePluginState(t *testing.T) {
	cases := []struct {
		name          string
		pluginsJSON   string
		wantInstalled bool
		wantEnabled   bool
	}{
		{
			name:          "installed_latest_enabled",
			pluginsJSON:   `{"plugins":[{"spec":"@magpie-community/inferyard@latest"}]}`,
			wantInstalled: true,
			wantEnabled:   true,
		},
		{
			name:          "installed_pinned_version",
			pluginsJSON:   `{"plugins":[{"spec":"@magpie-community/inferyard@0.1.0","off":false}]}`,
			wantInstalled: true,
			wantEnabled:   true,
		},
		{
			name:          "installed_without_version_npm_prefix",
			pluginsJSON:   `{"plugins":[{"spec":"npm:@magpie-community/inferyard"}]}`,
			wantInstalled: true,
			wantEnabled:   true,
		},
		{
			name:          "installed_but_disabled",
			pluginsJSON:   `{"plugins":[{"spec":"@magpie-community/inferyard@latest","off":true}]}`,
			wantInstalled: true,
			wantEnabled:   false,
		},
		{
			name:          "other_plugins_only",
			pluginsJSON:   `{"plugins":[{"spec":"@magpie-community/opencode-cursor-auth@latest"},{"spec":"inferyard-other"}]}`,
			wantInstalled: false,
			wantEnabled:   false,
		},
		{
			name:          "corrupt_plugins_json",
			pluginsJSON:   `{not-json`,
			wantInstalled: false,
			wantEnabled:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			pluginsPath := filepath.Join(home, ".config", "magpie", "plugins.json")
			if err := os.MkdirAll(filepath.Dir(pluginsPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(pluginsPath, []byte(tc.pluginsJSON), 0o600); err != nil {
				t.Fatal(err)
			}
			deps := offlineMagpieDeps(t, home)
			got := detectMagpieWithDeps(context.Background(), deps)
			if got.PluginInstalled != tc.wantInstalled || got.PluginEnabled != tc.wantEnabled {
				t.Fatalf("unexpected plugin state: got installed=%v enabled=%v, want installed=%v enabled=%v",
					got.PluginInstalled, got.PluginEnabled, tc.wantInstalled, tc.wantEnabled)
			}
		})
	}
}
