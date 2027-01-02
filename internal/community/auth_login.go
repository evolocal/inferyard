package community

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
)

type GitHubLoginOptions struct {
	Port               int
	NoBrowser          bool
	OpenBrowser        func(string) error
	OnAuthURL          func(authURL string, callbackPort int)
	OnBrowserOpenError func(err error, authURL string, callbackPort int)
}

func StartGitHubLoginWithPort(port int) (*PendingGitHubLogin, error) {
	if port < 0 || port > 65535 {
		return nil, fmt.Errorf("invalid_callback_port: %d (must be 0..65535)", port)
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	verifier := base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return nil, err
	}
	actualPort := ln.Addr().(*net.TCPAddr).Port
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d/auth/callback", actualPort)
	authURL := fmt.Sprintf("%s%s?provider=github&redirect_to=%s&code_challenge=%s&code_challenge_method=s256",
		SupabaseURL(), authAuthorizePath, url.QueryEscape(redirectURI), url.QueryEscape(base64.RawURLEncoding.EncodeToString(sum[:])))
	codeCh, errCh := make(chan string, 1), make(chan error, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth/callback" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		lang, q := r.Header.Get("Accept-Language"), r.URL.Query()
		fail := func(detail string, e error) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(renderOAuthCallbackPage(lang, false, "", detail)))
			select {
			case errCh <- e:
			default:
			}
		}
		if e := q.Get("error"); e != "" {
			desc := q.Get("error_description")
			fail(strings.TrimSpace(e+" "+desc), fmt.Errorf("oauth_callback_error: %s %s", e, desc))
		} else if code := q.Get("code"); code == "" {
			fail("missing_oauth_code", fmt.Errorf("missing_oauth_code"))
		} else {
			_, _ = w.Write([]byte(renderOAuthCallbackPage(lang, true, WebsiteURL()+"/me", "")))
			select {
			case codeCh <- code:
			default:
			}
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	return &PendingGitHubLogin{
		AuthURL:      authURL,
		CallbackPort: actualPort,
		verifier:     verifier,
		srv:          srv,
		codeCh:       codeCh,
		errCh:        errCh,
	}, nil
}

func LoginWithGitHubOptions(ctx context.Context, opts GitHubLoginOptions, client *http.Client) (AuthStatus, error) {
	pending, err := StartGitHubLoginWithPort(opts.Port)
	if err != nil {
		return AuthStatus{}, err
	}
	if opts.OnAuthURL != nil {
		opts.OnAuthURL(pending.AuthURL, pending.CallbackPort)
	}
	if !opts.NoBrowser && opts.OpenBrowser != nil {
		if openErr := opts.OpenBrowser(pending.AuthURL); openErr != nil {
			if opts.OnBrowserOpenError != nil {
				opts.OnBrowserOpenError(openErr, pending.AuthURL, pending.CallbackPort)
			}
		}
	}
	return pending.Wait(ctx, client)
}
