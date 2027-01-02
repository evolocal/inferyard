package community

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func startFakeSupabaseAuthServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/v1/token":
			_, _ = w.Write([]byte(`{"access_token":"tok-fresh","refresh_token":"ref-fresh"}`))
		case "/auth/v1/user":
			_, _ = w.Write([]byte(`{"id":"11111111-1111-1111-1111-111111111111","identities":[{"provider":"github","identity_data":{"user_name":"octocat","avatar_url":"https://example.com/a.png"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	return srv
}

func reserveFreeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen ephemeral: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func TestStartGitHubLoginWithPortValidationAndBinding(t *testing.T) {
	for _, badPort := range []int{-1, -42, 65536, 70000} {
		if pending, err := StartGitHubLoginWithPort(badPort); err == nil {
			pending.Close()
			t.Fatalf("StartGitHubLoginWithPort(%d) expected error", badPort)
		}
	}

	ephemeral, err := StartGitHubLoginWithPort(0)
	if err != nil {
		t.Fatalf("StartGitHubLoginWithPort(0): %v", err)
	}
	defer ephemeral.Close()
	if ephemeral.CallbackPort <= 0 || ephemeral.CallbackPort > 65535 {
		t.Fatalf("expected valid ephemeral CallbackPort, got %d", ephemeral.CallbackPort)
	}
	wantRedirect := fmt.Sprintf("http://127.0.0.1:%d/auth/callback", ephemeral.CallbackPort)
	if !strings.Contains(ephemeral.AuthURL, url.QueryEscape(wantRedirect)) {
		t.Fatalf("AuthURL %q missing redirect_to %q", ephemeral.AuthURL, wantRedirect)
	}

	explicitPort := reserveFreeLoopbackPort(t)
	bound, err := StartGitHubLoginWithPort(explicitPort)
	if err != nil {
		t.Fatalf("StartGitHubLoginWithPort(%d): %v", explicitPort, err)
	}
	defer bound.Close()
	if bound.CallbackPort != explicitPort {
		t.Fatalf("CallbackPort = %d, want %d", bound.CallbackPort, explicitPort)
	}
}

func TestLoginWithGitHubOptionsBrowserFailureContinuesWaiting(t *testing.T) {
	srv := startFakeSupabaseAuthServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var events []string
	var gotAuthURL string
	var gotPort int
	var gotBrowserErr error
	browserErrCh := make(chan int, 1)

	go func() {
		port := <-browserErrCh
		cbURL := fmt.Sprintf("http://127.0.0.1:%d/auth/callback?code=headless-code-1", port)
		resp, err := http.Get(cbURL)
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	status, err := LoginWithGitHubOptions(ctx, GitHubLoginOptions{
		Port: 0,
		OpenBrowser: func(string) error {
			events = append(events, "open_browser")
			return errors.New("exec: \"xdg-open\": executable file not found in $PATH")
		},
		OnAuthURL: func(authURL string, callbackPort int) {
			events = append(events, "on_auth_url")
			gotAuthURL = authURL
			gotPort = callbackPort
		},
		OnBrowserOpenError: func(err error, _ string, callbackPort int) {
			events = append(events, "on_browser_open_error")
			gotBrowserErr = err
			browserErrCh <- callbackPort
		},
	}, srv.Client())
	if err != nil {
		t.Fatalf("LoginWithGitHubOptions should succeed after browser failure, got err=%v", err)
	}
	if !status.Authenticated || status.GitHubLogin != "octocat" {
		t.Fatalf("unexpected auth status: %+v", status)
	}
	if len(events) != 3 || events[0] != "on_auth_url" || events[1] != "open_browser" || events[2] != "on_browser_open_error" {
		t.Fatalf("unexpected callback order: %v", events)
	}
	if gotAuthURL == "" || gotPort <= 0 || gotBrowserErr == nil {
		t.Fatalf("missing callback telemetry: url=%q port=%d err=%v", gotAuthURL, gotPort, gotBrowserErr)
	}
}

func TestLoginWithGitHubOptionsNoBrowserSkipsOpenAndSucceeds(t *testing.T) {
	srv := startFakeSupabaseAuthServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	explicitPort := reserveFreeLoopbackPort(t)
	openCalled := false
	errCalled := false
	readyPortCh := make(chan int, 1)

	go func() {
		port := <-readyPortCh
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/auth/callback?code=nobrowser-code", port))
		if err == nil {
			_ = resp.Body.Close()
		}
	}()

	status, err := LoginWithGitHubOptions(ctx, GitHubLoginOptions{
		Port:      explicitPort,
		NoBrowser: true,
		OpenBrowser: func(string) error {
			openCalled = true
			return errors.New("must not be called")
		},
		OnAuthURL: func(_ string, callbackPort int) {
			readyPortCh <- callbackPort
		},
		OnBrowserOpenError: func(error, string, int) {
			errCalled = true
		},
	}, srv.Client())
	if err != nil {
		t.Fatalf("LoginWithGitHubOptions(NoBrowser) failed: %v", err)
	}
	if openCalled || errCalled {
		t.Fatalf("expected OpenBrowser and OnBrowserOpenError not called: open=%v err=%v", openCalled, errCalled)
	}
	if !status.Authenticated || status.GitHubLogin != "octocat" {
		t.Fatalf("unexpected auth status: %+v", status)
	}
}
