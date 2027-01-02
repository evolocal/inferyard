package community

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type joinNotifyContext struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (c *joinNotifyContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return c.Context.Done()
}

func TestUserFetchFailureRechecksDiskAfterLogoutOrAccountSwitch(t *testing.T) {
	for _, tc := range []struct {
		name       string
		action     string
		wantErr    error
		wantPatch  int32
		wantUserID string
	}{
		{name: "keep", action: "keep", wantErr: nil, wantPatch: 2, wantUserID: "uid-a"},
		{name: "logout", action: "logout", wantErr: ErrAuthExpired, wantPatch: 1, wantUserID: ""},
		{name: "switch", action: "switch", wantErr: ErrAccountChanged, wantPatch: 1, wantUserID: "uid-b"},
		{name: "empty_refresh_token", action: "empty_refresh_token", wantErr: ErrAuthExpired, wantPatch: 1, wantUserID: "uid-a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entered := make(chan struct{})
			release := make(chan struct{})
			var patches atomic.Int32
			var enterOnce sync.Once

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case authTokenPath:
					if r.URL.Query().Get("grant_type") == "pkce" {
						_, _ = w.Write([]byte(`{"access_token":"access-b","refresh_token":"refresh-b"}`))
						return
					}
					_, _ = w.Write([]byte(`{"access_token":"access-a2","refresh_token":"refresh-a2"}`))
				case authUserPath:
					if r.Header.Get("Authorization") == "Bearer access-b" {
						_, _ = w.Write([]byte(`{"id":"uid-b","identities":[{"provider":"github","identity_data":{"user_name":"bob"}}]}`))
						return
					}
					enterOnce.Do(func() { close(entered) })
					select {
					case <-release:
					case <-time.After(4 * time.Second):
					}
					w.WriteHeader(http.StatusBadGateway)
					_, _ = w.Write([]byte(`{"error":"upstream_unavailable"}`))
				case "/rest/v1/user_profiles":
					if r.Method != http.MethodPatch {
						w.WriteHeader(http.StatusMethodNotAllowed)
						return
					}
					if patches.Add(1) == 1 {
						w.WriteHeader(http.StatusUnauthorized)
						_, _ = w.Write([]byte(`{"message":"expired"}`))
						return
					}
					if r.Header.Get("Authorization") != "Bearer access-a2" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					_, _ = w.Write([]byte(`[{"user_id":"uid-a"}]`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			writeTestCredentials(t, srv.URL, "uid-a", "alice", "access-a1", "refresh-a1")
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()

			done := make(chan error, 1)
			go func() {
				_, err := UpdateMyProfile(ctx, "uid-a", "Alice", "bio", srv.Client())
				done <- err
			}()

			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("timed out waiting for /auth/v1/user request")
			}

			switch tc.action {
			case "logout":
				if err := Logout(); err != nil {
					t.Fatalf("Logout failed: %v", err)
				}
			case "switch":
				p := PendingGitHubLogin{codeCh: make(chan string, 1)}
				p.codeCh <- "fake-code"
				if _, err := p.Wait(ctx, srv.Client()); err != nil {
					t.Fatalf("account switch login failed: %v", err)
				}
			case "empty_refresh_token":
				path := AuthCredentialsPath()
				if err := withCredentialsLock(path, func() error {
					return writeCredsAtomic(path, Credentials{
						SchemaVersion: 1,
						SupabaseURL:   srv.URL,
						AccessToken:   "access-a2",
						RefreshToken:  "",
						UserID:        "uid-a",
						GitHubLogin:   "alice",
					})
				}); err != nil {
					t.Fatalf("rewrite creds failed: %v", err)
				}
			}

			close(release)
			err := <-done
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("%s: err = %v, want %v", tc.name, err, tc.wantErr)
			}
			if got := patches.Load(); got != tc.wantPatch {
				t.Fatalf("%s: PATCH count = %d, want %d", tc.name, got, tc.wantPatch)
			}
			if got := CurrentStatus().UserID; got != tc.wantUserID {
				t.Fatalf("%s: disk user = %q, want %q", tc.name, got, tc.wantUserID)
			}
		})
	}
}

func TestExplicitRefreshTokenJoiningSkipped401FlightStillRotates(t *testing.T) {
	var refreshCalls atomic.Int32
	var subCalls atomic.Int32
	var seenRefreshToken atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case authTokenPath:
			if r.URL.Query().Get("grant_type") == "pkce" {
				_, _ = w.Write([]byte(`{"access_token":"access-login","refresh_token":"refresh-login"}`))
				return
			}
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			seenRefreshToken.Store(body["refresh_token"])
			refreshCalls.Add(1)
			_, _ = w.Write([]byte(`{"access_token":"access-rotated","refresh_token":"refresh-rotated"}`))
		case authUserPath:
			_, _ = w.Write([]byte(`{"id":"uid-1","identities":[{"provider":"github","identity_data":{"user_name":"alice"}}]}`))
		case "/rest/v1/benchmark_submissions":
			if subCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"message":"expired"}`))
				return
			}
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "uid-1", "alice", "access-initial", "refresh-initial")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	subDone := make(chan error, 1)
	refreshDone := make(chan struct {
		creds *Credentials
		err   error
	}, 1)

	err := withCredentialsLockContext(ctx, refreshLockPath(AuthCredentialsPath()), func() error {
		go func() {
			_, e := FetchMySubmissions(ctx, "uid-1", srv.Client())
			subDone <- e
		}()
		for {
			authRefreshFlights.mu.Lock()
			started := len(authRefreshFlights.flights) > 0
			authRefreshFlights.mu.Unlock()
			if started {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(time.Millisecond):
			}
		}

		p := PendingGitHubLogin{codeCh: make(chan string, 1)}
		p.codeCh <- "fake-code"
		if _, err := p.Wait(ctx, srv.Client()); err != nil {
			return err
		}

		forcedCtx := &joinNotifyContext{Context: ctx, waiting: make(chan struct{})}
		go func() {
			c, e := RefreshToken(forcedCtx, srv.Client())
			refreshDone <- struct {
				creds *Credentials
				err   error
			}{creds: c, err: e}
		}()

		select {
		case <-forcedCtx.waiting:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	if err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	if subErr := <-subDone; subErr != nil {
		t.Fatalf("FetchMySubmissions failed: %v", subErr)
	}
	res := <-refreshDone
	if res.err != nil {
		t.Fatalf("RefreshToken failed: %v", res.err)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("refresh_token grants = %d, want 1", got)
	}
	if got, _ := seenRefreshToken.Load().(string); got != "refresh-login" {
		t.Fatalf("refreshed token = %q, want %q", got, "refresh-login")
	}
	if res.creds == nil || res.creds.AccessToken != "access-rotated" || res.creds.RefreshToken != "refresh-rotated" {
		t.Fatalf("RefreshToken returned %+v, want rotated credentials", res.creds)
	}
	disk, loadErr := loadCredentialsForUser("uid-1")
	if loadErr != nil || disk.AccessToken != "access-rotated" || disk.RefreshToken != "refresh-rotated" {
		t.Fatalf("disk creds = %+v (err=%v), want rotated credentials", disk, loadErr)
	}
}
