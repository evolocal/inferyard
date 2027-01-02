package community

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const refreshDetachedTimeout = 25 * time.Second

type authEndpointConfig struct {
	supabaseURL    string
	publishableKey string
}

type authTokenPair struct {
	accessToken  string
	refreshToken string
}

type authUserInfo struct {
	userID      string
	githubLogin string
	avatarURL   string
}

type refreshFlight struct {
	done              chan struct{}
	failedAccessToken string
	supabaseURL       string
	creds             *Credentials
	exchanged         bool
	err               error
}

type refreshFlightGroup struct {
	mu      sync.Mutex
	flights map[string]*refreshFlight
}

var authRefreshFlights = refreshFlightGroup{
	flights: make(map[string]*refreshFlight),
}

func currentAuthEndpointConfig() authEndpointConfig {
	return authEndpointConfig{
		supabaseURL:    SupabaseURL(),
		publishableKey: SupabasePublishableKey(),
	}
}

func refreshLockPath(credsPath string) string {
	return credsPath + ".refresh.lock"
}

func cloneCredentials(c *Credentials) *Credentials {
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}

func pickMetadataString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, _ := m[k].(string); strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

func exchangeTokenPair(ctx context.Context, client *http.Client, cfg authEndpointConfig, grantType string, body map[string]string) (authTokenPair, error) {
	status, raw, _, err := httpJSONWithHeaders(
		ctx,
		client,
		http.MethodPost,
		cfg.supabaseURL+authTokenPath+"?grant_type="+grantType,
		supabaseHeadersWithKey(cfg.publishableKey, "", "", map[string]string{"Content-Type": "application/json"}),
		body,
	)
	if err != nil || status != http.StatusOK {
		return authTokenPair{}, fmt.Errorf("%s_failed: status=%d err=%v", grantType, status, err)
	}
	var tr struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if json.Unmarshal(raw, &tr) != nil || tr.AccessToken == "" || tr.RefreshToken == "" {
		return authTokenPair{}, fmt.Errorf("invalid_token_response")
	}
	return authTokenPair{accessToken: tr.AccessToken, refreshToken: tr.RefreshToken}, nil
}

func fetchAuthUser(ctx context.Context, client *http.Client, cfg authEndpointConfig, accessToken string) (authUserInfo, error) {
	uStatus, uRaw, _, err := httpJSONWithHeaders(
		ctx,
		client,
		http.MethodGet,
		cfg.supabaseURL+authUserPath,
		supabaseHeadersWithKey(cfg.publishableKey, accessToken, "", nil),
		nil,
	)
	if err != nil || uStatus != http.StatusOK {
		return authUserInfo{}, fmt.Errorf("supabase_user_fetch_failed: status=%d err=%v", uStatus, err)
	}
	var doc struct {
		ID         string `json:"id"`
		Identities []struct {
			Provider     string         `json:"provider"`
			IdentityData map[string]any `json:"identity_data"`
		} `json:"identities"`
		UserMetadata map[string]any `json:"user_metadata"`
	}
	if json.Unmarshal(uRaw, &doc) != nil || doc.ID == "" {
		return authUserInfo{}, fmt.Errorf("invalid_supabase_user_payload")
	}
	login := pickMetadataString(doc.UserMetadata, "user_name", "preferred_username")
	avatar := pickMetadataString(doc.UserMetadata, "avatar_url")
	for _, it := range doc.Identities {
		if it.Provider == "github" {
			if l := pickMetadataString(it.IdentityData, "user_name", "preferred_username"); l != "" {
				login = l
				avatar = cmp.Or(pickMetadataString(it.IdentityData, "avatar_url"), avatar)
				break
			}
		}
	}
	return authUserInfo{userID: doc.ID, githubLogin: login, avatarURL: avatar}, nil
}

func exchangeAuthToken(ctx context.Context, client *http.Client, grantType string, body map[string]string) (Credentials, error) {
	cfg := currentAuthEndpointConfig()
	pair, err := exchangeTokenPair(ctx, client, cfg, grantType, body)
	if err != nil {
		return Credentials{}, err
	}
	user, err := fetchAuthUser(ctx, client, cfg, pair.accessToken)
	if err != nil {
		return Credentials{}, err
	}
	return Credentials{
		SchemaVersion: 1,
		SupabaseURL:   cfg.supabaseURL,
		AccessToken:   pair.accessToken,
		RefreshToken:  pair.refreshToken,
		UserID:        user.userID,
		GitHubLogin:   user.githubLogin,
		AvatarURL:     user.avatarURL,
		UpdatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

func RefreshToken(ctx context.Context, client *http.Client) (*Credentials, error) {
	return refreshTokenIfStale(ctx, "", client)
}

func refreshTokenIfStale(ctx context.Context, failedAccessToken string, client *http.Client) (*Credentials, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	path := AuthCredentialsPath()
	key := filepath.Clean(path)
	cfg := currentAuthEndpointConfig()

	for attempt := 0; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		flight, joined := authRefreshFlights.joinOrStart(key, path, failedAccessToken, cfg, ctx, client)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-flight.done:
		}
		if joined {
			if attempt == 0 && flight.supabaseURL != cfg.supabaseURL {
				continue
			}
			if flight.err == nil && failedAccessToken == "" && !flight.exchanged {
				continue
			}
			if attempt == 0 && flight.err == nil && flight.creds != nil && failedAccessToken != "" &&
				flight.creds.AccessToken == failedAccessToken &&
				flight.failedAccessToken != failedAccessToken {
				continue
			}
		}
		return cloneCredentials(flight.creds), flight.err
	}
}

func (g *refreshFlightGroup) joinOrStart(key, path, failedAccessToken string, cfg authEndpointConfig, parentCtx context.Context, client *http.Client) (*refreshFlight, bool) {
	g.mu.Lock()
	if existing, ok := g.flights[key]; ok {
		g.mu.Unlock()
		return existing, true
	}
	flight := &refreshFlight{
		done:              make(chan struct{}),
		failedAccessToken: failedAccessToken,
		supabaseURL:       cfg.supabaseURL,
	}
	g.flights[key] = flight
	g.mu.Unlock()

	refreshCtx, cancel := context.WithTimeout(context.WithoutCancel(parentCtx), refreshDetachedTimeout)
	go func() {
		defer cancel()
		var creds *Credentials
		var exchanged bool
		var err error
		defer func() {
			flight.creds = creds
			flight.exchanged = exchanged
			flight.err = err
			g.mu.Lock()
			if g.flights[key] == flight {
				delete(g.flights, key)
			}
			g.mu.Unlock()
			close(flight.done)
		}()
		creds, exchanged, err = executeTokenRefresh(refreshCtx, path, failedAccessToken, cfg, client)
	}()
	return flight, false
}

func readCredentialsLocked(path, supabaseURL string) (*Credentials, error) {
	var creds *Credentials
	err := withCredentialsLock(path, func() error {
		cur, err := readCredsForURL(path, supabaseURL)
		if err != nil {
			return err
		}
		creds = cur
		return nil
	})
	return creds, err
}

func persistRotatedTokensLocked(path string, cfg authEndpointConfig, prior *Credentials, pair authTokenPair) (*Credentials, bool, error) {
	var out *Credentials
	var superseded bool
	err := withCredentialsLock(path, func() error {
		disk, err := readCredsForURL(path, cfg.supabaseURL)
		if err != nil {
			return ErrNotAuthenticated
		}
		if disk.AccessToken != prior.AccessToken || disk.RefreshToken != prior.RefreshToken {
			out = disk
			superseded = true
			return nil
		}
		next := Credentials{
			SchemaVersion: 1,
			SupabaseURL:   cfg.supabaseURL,
			AccessToken:   pair.accessToken,
			RefreshToken:  pair.refreshToken,
			UserID:        disk.UserID,
			GitHubLogin:   disk.GitHubLogin,
			AvatarURL:     disk.AvatarURL,
			UpdatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		}
		if err := writeCredsAtomic(path, next); err != nil {
			return err
		}
		out = &next
		return nil
	})
	return out, superseded, err
}

func persistRefreshedUserLocked(path string, cfg authEndpointConfig, expectedPair authTokenPair, user authUserInfo) (*Credentials, error) {
	var out *Credentials
	err := withCredentialsLock(path, func() error {
		disk, err := readCredsForURL(path, cfg.supabaseURL)
		if err != nil {
			return ErrNotAuthenticated
		}
		if disk.AccessToken != expectedPair.accessToken || disk.RefreshToken != expectedPair.refreshToken {
			out = disk
			return nil
		}
		next := *disk
		if next.UserID != "" && next.UserID != user.userID {
			next.UserID = user.userID
			next.GitHubLogin = user.githubLogin
			next.AvatarURL = user.avatarURL
		} else {
			next.UserID = user.userID
			next.GitHubLogin = cmp.Or(user.githubLogin, next.GitHubLogin)
			next.AvatarURL = cmp.Or(user.avatarURL, next.AvatarURL)
		}
		if next.UserID == disk.UserID && next.GitHubLogin == disk.GitHubLogin && next.AvatarURL == disk.AvatarURL {
			out = disk
			return nil
		}
		next.UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
		if err := writeCredsAtomic(path, next); err != nil {
			return err
		}
		out = &next
		return nil
	})
	return out, err
}

func executeTokenRefresh(ctx context.Context, path, failedAccessToken string, cfg authEndpointConfig, client *http.Client) (*Credentials, bool, error) {
	var result *Credentials
	var exchanged bool
	err := withCredentialsLockContext(ctx, refreshLockPath(path), func() error {
		cur, err := readCredentialsLocked(path, cfg.supabaseURL)
		if err != nil {
			return ErrNotAuthenticated
		}
		if failedAccessToken != "" && cur.AccessToken != "" && cur.AccessToken != failedAccessToken {
			result = cur
			return nil
		}
		if strings.TrimSpace(cur.RefreshToken) == "" {
			return ErrNotAuthenticated
		}
		pair, err := exchangeTokenPair(ctx, client, cfg, "refresh_token", map[string]string{"refresh_token": cur.RefreshToken})
		if err != nil {
			return err
		}
		exchanged = true
		persisted, superseded, err := persistRotatedTokensLocked(path, cfg, cur, pair)
		if err != nil {
			return err
		}
		if superseded {
			result = persisted
			return nil
		}
		user, uErr := fetchAuthUser(ctx, client, cfg, pair.accessToken)
		if uErr != nil {
			latest, readErr := readCredentialsLocked(path, cfg.supabaseURL)
			if readErr != nil || strings.TrimSpace(latest.RefreshToken) == "" {
				return ErrNotAuthenticated
			}
			if latest.UserID != persisted.UserID || latest.AccessToken != persisted.AccessToken || latest.UserID != "" {
				result = latest
				return nil
			}
			return uErr
		}
		updated, err := persistRefreshedUserLocked(path, cfg, pair, user)
		if err != nil {
			return err
		}
		result = updated
		return nil
	})
	return result, exchanged, err
}
