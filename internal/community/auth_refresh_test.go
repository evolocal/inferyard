package community

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestConcurrent401CoalescesSingleRefreshAndSurvivesRateLimit(t *testing.T) {
	for _, tc := range []struct {
		name           string
		rateLimitAfter int32
	}{
		{name: "single_use_refresh_rotation", rateLimitAfter: 0},
		{name: "rate_limited_second_rotation", rateLimitAfter: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var tokenCalls atomic.Int32
			var subCalls atomic.Int32
			var spentMu sync.Mutex
			spent := map[string]bool{}
			familyRevoked := atomic.Bool{}

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case authTokenPath:
					n := tokenCalls.Add(1)
					if tc.rateLimitAfter > 0 && n > tc.rateLimitAfter {
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = w.Write([]byte(`{"error":"over_request_rate_limit"}`))
						return
					}
					var body map[string]string
					_ = json.NewDecoder(r.Body).Decode(&body)
					rt := body["refresh_token"]
					spentMu.Lock()
					reused := spent[rt]
					spent[rt] = true
					spentMu.Unlock()
					if reused {
						familyRevoked.Store(true)
						w.WriteHeader(http.StatusBadRequest)
						_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"Already Used"}`))
						return
					}
					time.Sleep(35 * time.Millisecond)
					_, _ = w.Write([]byte(`{"access_token":"access-1","refresh_token":"refresh-1"}`))
				case authUserPath:
					_, _ = w.Write([]byte(`{"id":"uid-1","identities":[{"provider":"github","identity_data":{"user_name":"alice","avatar_url":"https://example.test/a.png"}}]}`))
				case "/rest/v1/benchmark_submissions":
					subCalls.Add(1)
					if familyRevoked.Load() || r.Header.Get("Authorization") != "Bearer access-1" {
						w.WriteHeader(http.StatusUnauthorized)
						_, _ = w.Write([]byte(`{"message":"expired"}`))
						return
					}
					_, _ = w.Write([]byte(`[{"id":7,"artifact_id":"qwen3-8b-q4","visibility":"public","status":"approved"}]`))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			writeTestCredentials(t, srv.URL, "uid-1", "alice", "access-0", "refresh-0")

			const workers = 4
			start := make(chan struct{})
			var wg sync.WaitGroup
			errs := make([]error, workers)
			counts := make([]int, workers)
			for i := range workers {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					<-start
					subs, err := FetchMySubmissions(context.Background(), "uid-1", srv.Client())
					errs[idx] = err
					counts[idx] = len(subs)
				}(i)
			}
			close(start)
			wg.Wait()

			for i := range workers {
				if errs[i] != nil || counts[i] != 1 {
					t.Fatalf("worker %d failed: count=%d err=%v", i, counts[i], errs[i])
				}
			}
			if got := tokenCalls.Load(); got != 1 {
				t.Fatalf("expected exactly 1 /auth/v1/token call, got %d", got)
			}
			if familyRevoked.Load() {
				t.Fatal("refresh token reuse triggered family revocation")
			}
			if subCalls.Load() < workers*2 {
				t.Fatalf("expected initial 401 plus retry per worker, got %d calls", subCalls.Load())
			}
		})
	}
}

func TestRefreshPersistsRotatedTokenWhenUserEndpointFails(t *testing.T) {
	var userFail atomic.Bool
	userFail.Store(true)
	var validAccess atomic.Value
	validAccess.Store("access-1")
	var seenRefresh []string
	var mu sync.Mutex

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case authTokenPath:
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			rt := body["refresh_token"]
			mu.Lock()
			seenRefresh = append(seenRefresh, rt)
			mu.Unlock()
			switch rt {
			case "refresh-0":
				_, _ = w.Write([]byte(`{"access_token":"access-1","refresh_token":"refresh-1"}`))
			case "refresh-1":
				_, _ = w.Write([]byte(`{"access_token":"access-2","refresh_token":"refresh-2"}`))
			default:
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			}
		case authUserPath:
			if userFail.Load() {
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":"upstream_unavailable"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":"uid-1","user_metadata":{"avatar_url":"https://example.test/meta-avatar.png"},"identities":[{"provider":"github","identity_data":{"user_name":"alice-gh"}}]}`))
		case "/rest/v1/benchmark_submissions":
			want := "Bearer " + validAccess.Load().(string)
			if r.Header.Get("Authorization") != want {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"message":"expired"}`))
				return
			}
			_, _ = w.Write([]byte(`[{"id":11,"artifact_id":"m","visibility":"public","status":"approved"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "uid-1", "alice", "access-0", "refresh-0")

	subs, err := FetchMySubmissions(context.Background(), "uid-1", srv.Client())
	if err != nil || len(subs) != 1 || subs[0].ID != 11 {
		t.Fatalf("first FetchMySubmissions with 502 /user failed: subs=%+v err=%v", subs, err)
	}
	disk1, err := loadCredentialsForUser("uid-1")
	if err != nil || disk1.AccessToken != "access-1" || disk1.RefreshToken != "refresh-1" || disk1.GitHubLogin != "alice" {
		t.Fatalf("rotated token was not persisted on /user 502: creds=%+v err=%v", disk1, err)
	}

	userFail.Store(false)
	validAccess.Store("access-2")
	subs2, err := FetchMySubmissions(context.Background(), "uid-1", srv.Client())
	if err != nil || len(subs2) != 1 || subs2[0].ID != 11 {
		t.Fatalf("second FetchMySubmissions failed: subs=%+v err=%v", subs2, err)
	}
	mu.Lock()
	gotRefresh := append([]string(nil), seenRefresh...)
	mu.Unlock()
	if len(gotRefresh) != 2 || gotRefresh[0] != "refresh-0" || gotRefresh[1] != "refresh-1" {
		t.Fatalf("expected sequential [refresh-0 refresh-1], got %v", gotRefresh)
	}
	disk2, err := loadCredentialsForUser("uid-1")
	if err != nil || disk2.AccessToken != "access-2" || disk2.RefreshToken != "refresh-2" || disk2.GitHubLogin != "alice-gh" || disk2.AvatarURL != "https://example.test/meta-avatar.png" {
		t.Fatalf("unexpected creds after recovery (avatar fallback check): creds=%+v err=%v", disk2, err)
	}
}

func TestSlowRefreshDoesNotBlockStatusOrCallerDeadlineAndPersists(t *testing.T) {
	tokenEntered := make(chan struct{})
	releaseToken := make(chan struct{})
	var tokenCalls atomic.Int32
	var enterOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case authTokenPath:
			tokenCalls.Add(1)
			enterOnce.Do(func() { close(tokenEntered) })
			select {
			case <-releaseToken:
			case <-time.After(5 * time.Second):
			}
			_, _ = w.Write([]byte(`{"access_token":"access-1","refresh_token":"refresh-1"}`))
		case authUserPath:
			_, _ = w.Write([]byte(`{"id":"uid-1","identities":[{"provider":"github","identity_data":{"user_name":"alice","avatar_url":"https://example.test/a.png"}}]}`))
		case "/rest/v1/benchmark_submissions":
			if r.Header.Get("Authorization") != "Bearer access-1" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"message":"expired"}`))
				return
			}
			_, _ = w.Write([]byte(`[{"id":21,"artifact_id":"m","visibility":"public","status":"approved"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "uid-1", "alice", "access-0", "refresh-0")

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan error, 1)
	go func() {
		_, err := FetchMySubmissions(leaderCtx, "uid-1", srv.Client())
		leaderDone <- err
	}()

	select {
	case <-tokenEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for leader to enter /auth/v1/token")
	}

	statusStart := time.Now()
	st := CurrentStatus()
	statusElapsed := time.Since(statusStart)
	if !st.Authenticated || st.UserID != "uid-1" {
		t.Fatalf("CurrentStatus during slow refresh failed: %+v", st)
	}
	if statusElapsed >= 50*time.Millisecond {
		t.Fatalf("CurrentStatus blocked during refresh: elapsed=%v", statusElapsed)
	}

	waiterCtx, cancelWaiter := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancelWaiter()
	waiterStart := time.Now()
	_, waiterErr := FetchMySubmissions(waiterCtx, "uid-1", srv.Client())
	waiterElapsed := time.Since(waiterStart)
	if !errors.Is(waiterErr, context.DeadlineExceeded) {
		t.Fatalf("expected waiter context.DeadlineExceeded, got %v", waiterErr)
	}
	if errors.Is(waiterErr, ErrAuthExpired) {
		t.Fatalf("waiter timeout must not masquerade as ErrAuthExpired: %v", waiterErr)
	}
	if waiterElapsed >= 100*time.Millisecond {
		t.Fatalf("waiter exceeded short ctx deadline: elapsed=%v", waiterElapsed)
	}

	cancelLeader()
	select {
	case leaderErr := <-leaderDone:
		if !errors.Is(leaderErr, context.Canceled) {
			t.Fatalf("expected leader context.Canceled, got %v", leaderErr)
		}
		if errors.Is(leaderErr, ErrAuthExpired) {
			t.Fatalf("leader cancellation must not masquerade as ErrAuthExpired: %v", leaderErr)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("cancelled leader did not unblock promptly")
	}

	close(releaseToken)

	refreshed, err := refreshTokenIfStale(context.Background(), "access-0", srv.Client())
	if err != nil || refreshed == nil || refreshed.AccessToken != "access-1" || refreshed.RefreshToken != "refresh-1" {
		t.Fatalf("expected detached refresh to persist rotated tokens, got creds=%+v err=%v", refreshed, err)
	}
	subs, err := FetchMySubmissions(context.Background(), "uid-1", srv.Client())
	if err != nil || len(subs) != 1 || subs[0].ID != 21 {
		t.Fatalf("subsequent FetchMySubmissions after detached persist failed: subs=%+v err=%v", subs, err)
	}
	if got := tokenCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 /auth/v1/token call total, got %d", got)
	}
}

func TestOutOfBandDiskRotationSkipsNetworkRefresh(t *testing.T) {
	var tokenCalls atomic.Int32
	var authPath string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case authTokenPath:
			tokenCalls.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		case "/rest/v1/benchmark_submissions":
			if r.Header.Get("Authorization") == "Bearer access-0" {
				err := withCredentialsLock(authPath, func() error {
					return writeCredsAtomic(authPath, Credentials{
						SchemaVersion: 1,
						SupabaseURL:   "http://" + r.Host,
						AccessToken:   "access-from-peer-process",
						RefreshToken:  "refresh-from-peer-process",
						UserID:        "uid-1",
						GitHubLogin:   "alice",
					})
				})
				if err != nil {
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"message":"expired"}`))
				return
			}
			if r.Header.Get("Authorization") != "Bearer access-from-peer-process" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`[{"id":31,"artifact_id":"m","visibility":"public","status":"approved"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "uid-1", "alice", "access-0", "refresh-0")
	authPath = AuthCredentialsPath()

	subs, err := FetchMySubmissions(context.Background(), "uid-1", srv.Client())
	if err != nil || len(subs) != 1 || subs[0].ID != 31 {
		t.Fatalf("FetchMySubmissions with peer-rotated disk creds failed: subs=%+v err=%v", subs, err)
	}
	if got := tokenCalls.Load(); got != 0 {
		t.Fatalf("expected 0 /auth/v1/token calls when disk already rotated, got %d", got)
	}
}

func TestRefreshAccountChangedReturnsErrAccountChangedAndClearsPriorProfile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case authTokenPath:
			_, _ = w.Write([]byte(`{"access_token":"access-bob","refresh_token":"refresh-bob"}`))
		case authUserPath:
			_, _ = w.Write([]byte(`{"id":"uid-bob","identities":[{"provider":"github","identity_data":{"user_name":"bob"}}]}`))
		case "/rest/v1/benchmark_submissions":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"expired"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "uid-alice", "alice", "access-alice", "refresh-alice")

	_, err := FetchMySubmissions(context.Background(), "uid-alice", srv.Client())
	if !errors.Is(err, ErrAccountChanged) {
		t.Fatalf("expected ErrAccountChanged, got %v", err)
	}
	disk, loadErr := loadCredentialsForUser("uid-bob")
	if loadErr != nil || disk.UserID != "uid-bob" || disk.GitHubLogin != "bob" || disk.AvatarURL != "" {
		t.Fatalf("expected bob profile without leaked alice avatar, got creds=%+v err=%v", disk, loadErr)
	}
}

func TestLogoutDuringInFlightRefreshDoesNotResurrectCredentials(t *testing.T) {
	tokenEntered := make(chan struct{})
	releaseToken := make(chan struct{})
	var enterOnce sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case authTokenPath:
			enterOnce.Do(func() { close(tokenEntered) })
			select {
			case <-releaseToken:
			case <-time.After(5 * time.Second):
			}
			_, _ = w.Write([]byte(`{"access_token":"access-1","refresh_token":"refresh-1"}`))
		case authUserPath:
			_, _ = w.Write([]byte(`{"id":"uid-1","identities":[{"provider":"github","identity_data":{"user_name":"alice"}}]}`))
		case "/rest/v1/benchmark_submissions":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"message":"expired"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "uid-1", "alice", "access-0", "refresh-0")
	authPath := AuthCredentialsPath()

	done := make(chan error, 1)
	go func() {
		_, err := FetchMySubmissions(context.Background(), "uid-1", srv.Client())
		done <- err
	}()

	select {
	case <-tokenEntered:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for refresh to enter /auth/v1/token")
	}

	logoutStart := time.Now()
	if err := Logout(); err != nil {
		t.Fatalf("Logout failed: %v", err)
	}
	if elapsed := time.Since(logoutStart); elapsed >= 50*time.Millisecond {
		t.Fatalf("Logout blocked behind slow refresh: elapsed=%v", elapsed)
	}

	close(releaseToken)

	select {
	case err := <-done:
		if !errors.Is(err, ErrAuthExpired) {
			t.Fatalf("expected ErrAuthExpired after logout during refresh, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for in-flight refresh to conclude")
	}

	if CurrentStatus().Authenticated {
		t.Fatal("logout credentials were resurrected by in-flight refresh")
	}
	if _, err := os.Stat(authPath); !os.IsNotExist(err) {
		t.Fatalf("expected auth.json to remain deleted, stat err=%v", err)
	}
}

func TestRefreshTokenCancelledContextAndLockContextTimeout(t *testing.T) {
	var tokenCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		tokenCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "uid-1", "alice", "access-0", "refresh-0")

	cancelledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RefreshToken(cancelledCtx, srv.Client()); !errors.Is(err, context.Canceled) {
		t.Fatalf("RefreshToken with cancelled ctx = %v, want context.Canceled", err)
	}
	if tokenCalls.Load() != 0 {
		t.Fatalf("expected 0 network calls on pre-cancelled ctx, got %d", tokenCalls.Load())
	}

	lockPath := filepath.Join(t.TempDir(), "auth.json.refresh.lock")
	locked := make(chan struct{})
	release := make(chan struct{})
	holderDone := make(chan error, 1)
	go func() {
		holderDone <- withCredentialsLockContext(context.Background(), lockPath, func() error {
			close(locked)
			<-release
			return nil
		})
	}()

	select {
	case <-locked:
	case <-time.After(2 * time.Second):
		t.Fatal("holder failed to acquire lock")
	}

	waitCtx, waitCancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer waitCancel()
	err := withCredentialsLockContext(waitCtx, lockPath, func() error { return nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("withCredentialsLockContext while contended = %v, want context.DeadlineExceeded", err)
	}

	close(release)
	if hErr := <-holderDone; hErr != nil {
		t.Fatalf("lock holder returned unexpected error: %v", hErr)
	}
}
