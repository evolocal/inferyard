package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMagpieConstantsAndBuilders(t *testing.T) {
	if MagpieProviderID != "inferyard" {
		t.Fatalf("unexpected MagpieProviderID: %q", MagpieProviderID)
	}
	if MagpieProviderName != "InferYard" {
		t.Fatalf("unexpected MagpieProviderName: %q", MagpieProviderName)
	}
	if !strings.HasSuffix(MagpieProviderIconURL, "/assets/logo-icon.svg") {
		t.Fatalf("unexpected MagpieProviderIconURL: %q", MagpieProviderIconURL)
	}
	if MagpieProjectWebsiteURL != "https://github.com/evolocal/inferyard" {
		t.Fatalf("unexpected MagpieProjectWebsiteURL: %q", MagpieProjectWebsiteURL)
	}
	if MagpieWebsiteURL != "https://usemagpie.ai" {
		t.Fatalf("unexpected MagpieWebsiteURL: %q", MagpieWebsiteURL)
	}

	link := MagpieImportDeepLink("")
	u, err := url.Parse(link)
	if err != nil {
		t.Fatalf("invalid deep link %q: %v", link, err)
	}
	if u.Scheme != "magpie" || u.Host != "import" {
		t.Fatalf("expected magpie://import deep link, got %q", link)
	}
	q := u.Query()
	if q.Get("id") != MagpieProviderID || q.Get("name") != MagpieProviderName || q.Get("chat") != "http://127.0.0.1:11435/v1" ||
		q.Get("models") != LocalGatewayCurrentModel || q.Get("icon") != MagpieProviderIconURL || q.Get("website") != MagpieProjectWebsiteURL {
		t.Fatalf("unexpected deep link query params: %v", q)
	}

	customLink := MagpieImportDeepLink("http://127.0.0.1:11436/")
	cu, err := url.Parse(customLink)
	if err != nil || cu.Query().Get("chat") != "http://127.0.0.1:11436/v1" {
		t.Fatalf("expected normalized custom gateway chat URL, got %q (err=%v)", customLink, err)
	}

	cmd := MagpieCLICommand("")
	wantCmd := `magpie import "` + MagpieImportDeepLink("") + `"`
	if cmd != wantCmd {
		t.Fatalf("unexpected CLI command:\n got: %q\nwant: %q", cmd, wantCmd)
	}
	customCmd := MagpieCLICommand("http://127.0.0.1:11436/v1")
	wantCustomCmd := `magpie import "` + MagpieImportDeepLink("http://127.0.0.1:11436/v1") + `"`
	if customCmd != wantCustomCmd {
		t.Fatalf("unexpected custom CLI command:\n got: %q\nwant: %q", customCmd, wantCustomCmd)
	}
}

func offlineMagpieDeps(t *testing.T, home string) magpieProbeDeps {
	t.Helper()
	return magpieProbeDeps{
		goos:           "linux",
		getenv:         func(string) string { return "" },
		userHomeDir:    func() (string, error) { return home, nil },
		readFile:       os.ReadFile,
		stat:           os.Stat,
		lookPath:       func(string) (string, error) { return "", errors.New("not found") },
		gatewayBaseURL: "http://127.0.0.1:11435/v1",
		gatewayRunning: true,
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
	if !got.Installed || !got.Running || got.Version != "0.14.2" || got.Port != magpieDefaultPort || !got.GatewayRunning {
		t.Fatalf("unexpected running status: %+v", got)
	}
	if seenPort != magpieDefaultPort || seenPath != "/api/hello" {
		t.Fatalf("expected default port %d and /api/hello, got port=%d path=%q", magpieDefaultPort, seenPort, seenPath)
	}
	if got.GatewayBaseURL != "http://127.0.0.1:11435/v1" || got.ImportDeepLink != MagpieImportDeepLink(got.GatewayBaseURL) {
		t.Fatalf("unexpected gateway fields: %+v", got)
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
