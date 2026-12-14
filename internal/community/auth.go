package community

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	DefaultSupabaseURL            = "https://qyztxpuzteyninwldgps.supabase.co"
	DefaultSupabasePublishableKey = "sb_publishable_MejSflK2ir3KutLfGXVn1g_JW5yUgsy"
	DefaultWebsiteURL             = "https://evolocal.ai"
)

// Credentials matches the shared auth.json format read and written by CLI and Studio.
type Credentials struct {
	SchemaVersion int    `json:"schema_version"`
	SupabaseURL   string `json:"supabase_url,omitempty"`
	AccessToken   string `json:"access_token"`
	RefreshToken  string `json:"refresh_token"`
	UserID        string `json:"user_id"`
	GitHubLogin   string `json:"github_login"`
	AvatarURL     string `json:"avatar_url,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

// AuthStatus summarizes the current local community session without leaking tokens.
type AuthStatus struct {
	Authenticated bool   `json:"authenticated"`
	UserID        string `json:"user_id,omitempty"`
	GitHubLogin   string `json:"github_login,omitempty"`
	AvatarURL     string `json:"avatar_url,omitempty"`
	WorkspaceURL  string `json:"workspace_url"`
}

// CLIAuthStatusResult matches Python CLI `auth status` JSON output exactly.
type CLIAuthStatusResult struct {
	Authenticated   bool   `json:"authenticated"`
	UserID          string `json:"user_id,omitempty"`
	GitHubLogin     string `json:"github_login,omitempty"`
	AvatarURL       string `json:"avatar_url,omitempty"`
	UpdatedAt       string `json:"updated_at,omitempty"`
	CredentialsPath string `json:"credentials_path"`
	WorkspaceURL    string `json:"workspace_url,omitempty"`
}

// MarshalJSON ensures unauthenticated output emits only authenticated and credentials_path,
// while authenticated output emits all seven keys even when optional strings are empty.
func (r CLIAuthStatusResult) MarshalJSON() ([]byte, error) {
	if !r.Authenticated {
		return json.Marshal(struct {
			Authenticated   bool   `json:"authenticated"`
			CredentialsPath string `json:"credentials_path"`
		}{
			Authenticated:   false,
			CredentialsPath: r.CredentialsPath,
		})
	}
	return json.Marshal(struct {
		Authenticated   bool   `json:"authenticated"`
		UserID          string `json:"user_id"`
		GitHubLogin     string `json:"github_login"`
		AvatarURL       string `json:"avatar_url"`
		UpdatedAt       string `json:"updated_at"`
		CredentialsPath string `json:"credentials_path"`
		WorkspaceURL    string `json:"workspace_url"`
	}{
		Authenticated:   true,
		UserID:          r.UserID,
		GitHubLogin:     r.GitHubLogin,
		AvatarURL:       r.AvatarURL,
		UpdatedAt:       r.UpdatedAt,
		CredentialsPath: r.CredentialsPath,
		WorkspaceURL:    r.WorkspaceURL,
	})
}

// LogoutResult matches Python CLI `auth logout` JSON output exactly.
type LogoutResult struct {
	Authenticated   bool   `json:"authenticated"`
	Removed         bool   `json:"removed"`
	CredentialsPath string `json:"credentials_path"`
}

func SupabaseURL() string {
	if v := strings.TrimSpace(os.Getenv("INFERYARD_SUPABASE_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return DefaultSupabaseURL
}

func SupabasePublishableKey() string {
	if v := strings.TrimSpace(os.Getenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY")); v != "" {
		return v
	}
	return DefaultSupabasePublishableKey
}

func WebsiteURL() string {
	if v := strings.TrimSpace(os.Getenv("INFERYARD_COMMUNITY_WEBSITE_URL")); v != "" {
		return strings.TrimRight(v, "/")
	}
	return DefaultWebsiteURL
}

// AuthCredentialsPath returns the cross-platform shared credentials path matching Python CLI.
func AuthCredentialsPath() string {
	if v := strings.TrimSpace(os.Getenv("INFERYARD_AUTH_PATH")); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	if runtime.GOOS == "windows" {
		base := strings.TrimSpace(os.Getenv("APPDATA"))
		if base == "" && home != "" {
			base = filepath.Join(home, "AppData", "Roaming")
		}
		return filepath.Join(base, "InferYard", "auth.json")
	}
	base := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME"))
	if base == "" && home != "" {
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "inferyard", "auth.json")
}

func readCredsUnlocked(path string) (*Credentials, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Credentials
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	if strings.TrimSpace(c.AccessToken) == "" {
		return nil, fmt.Errorf("empty_access_token")
	}
	if strings.TrimRight(strings.TrimSpace(c.SupabaseURL), "/") != SupabaseURL() {
		return nil, fmt.Errorf("credentials_project_mismatch")
	}
	return &c, nil
}

func writeCredsAtomic(path string, c Credentials) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(dir, "auth.*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	_ = tmp.Chmod(0o600)
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// CurrentStatus returns the Studio auth status view under the cross-process lock.
func CurrentStatus() AuthStatus {
	out := AuthStatus{WorkspaceURL: WebsiteURL() + "/me"}
	path := AuthCredentialsPath()
	_ = withCredentialsLock(path, func() error {
		c, err := readCredsUnlocked(path)
		if err != nil || c == nil {
			return nil
		}
		out.Authenticated = true
		out.UserID = c.UserID
		out.GitHubLogin = c.GitHubLogin
		out.AvatarURL = c.AvatarURL
		return nil
	})
	return out
}

// CLIAuthStatus returns the CLI auth status payload matching Python auth.py:auth_status().
func CLIAuthStatus() CLIAuthStatusResult {
	path := AuthCredentialsPath()
	out := CLIAuthStatusResult{
		Authenticated:   false,
		CredentialsPath: path,
	}
	_ = withCredentialsLock(path, func() error {
		c, err := readCredsUnlocked(path)
		if err != nil || c == nil {
			return nil
		}
		out.Authenticated = true
		out.UserID = c.UserID
		out.GitHubLogin = c.GitHubLogin
		out.AvatarURL = c.AvatarURL
		out.UpdatedAt = c.UpdatedAt
		out.WorkspaceURL = WebsiteURL() + "/me"
		return nil
	})
	return out
}

// Logout removes stored shared credentials under the cross-process lock.
func Logout() error {
	_, err := LogoutWithResult()
	return err
}

// LogoutWithResult removes stored shared credentials and reports whether a file was removed.
func LogoutWithResult() (LogoutResult, error) {
	path := AuthCredentialsPath()
	res := LogoutResult{
		Authenticated:   false,
		Removed:         false,
		CredentialsPath: path,
	}
	err := withCredentialsLock(path, func() error {
		info, statErr := os.Stat(path)
		if statErr != nil {
			if os.IsNotExist(statErr) {
				return nil
			}
			return statErr
		}
		if info.IsDir() {
			return nil
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		res.Removed = true
		return nil
	})
	return res, err
}

func httpJSON(ctx context.Context, client *http.Client, method, endpoint string, headers map[string]string, payload any) (int, []byte, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return 0, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, out, err
}

type supabaseIdentity struct {
	Provider     string         `json:"provider"`
	IdentityData map[string]any `json:"identity_data"`
}

func fetchGitHubUser(ctx context.Context, client *http.Client, accessToken string) (string, string, string, error) {
	status, raw, err := httpJSON(ctx, client, http.MethodGet, SupabaseURL()+"/auth/v1/user", map[string]string{
		"apikey":        SupabasePublishableKey(),
		"Authorization": "Bearer " + accessToken,
	}, nil)
	if err != nil || status != http.StatusOK {
		return "", "", "", fmt.Errorf("supabase_user_fetch_failed: status=%d err=%v", status, err)
	}
	var doc struct {
		ID           string             `json:"id"`
		Identities   []supabaseIdentity `json:"identities"`
		UserMetadata map[string]any     `json:"user_metadata"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil || doc.ID == "" {
		return "", "", "", fmt.Errorf("invalid_supabase_user_payload")
	}
	login, avatar := extractGitHubIdentity(doc.Identities, doc.UserMetadata)
	return doc.ID, login, avatar, nil
}

func extractGitHubIdentity(identities []supabaseIdentity, meta map[string]any) (string, string) {
	for _, item := range identities {
		if item.Provider == "github" && item.IdentityData != nil {
			login := firstNonEmptyString(item.IdentityData, "user_name", "preferred_username")
			avatar := firstNonEmptyString(item.IdentityData, "avatar_url")
			if login != "" {
				return login, avatar
			}
		}
	}
	return firstNonEmptyString(meta, "user_name", "preferred_username"), firstNonEmptyString(meta, "avatar_url")
}

func firstNonEmptyString(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}

// RefreshToken re-reads, refreshes, and atomically persists shared credentials under file lock.
func RefreshToken(ctx context.Context, client *http.Client) (*Credentials, error) {
	path := AuthCredentialsPath()
	var updated *Credentials
	err := withCredentialsLock(path, func() error {
		cur, err := readCredsUnlocked(path)
		if err != nil || cur.RefreshToken == "" {
			return fmt.Errorf("not_authenticated")
		}
		status, raw, err := httpJSON(ctx, client, http.MethodPost, SupabaseURL()+"/auth/v1/token?grant_type=refresh_token", map[string]string{
			"apikey":       SupabasePublishableKey(),
			"Content-Type": "application/json",
		}, map[string]string{"refresh_token": cur.RefreshToken})
		if err != nil || status != http.StatusOK {
			return fmt.Errorf("token_refresh_failed: status=%d err=%v", status, err)
		}
		var tr struct {
			AccessToken  string `json:"access_token"`
			RefreshToken string `json:"refresh_token"`
		}
		if err := json.Unmarshal(raw, &tr); err != nil || tr.AccessToken == "" || tr.RefreshToken == "" {
			return fmt.Errorf("invalid_refresh_response")
		}
		uid, login, avatar, err := fetchGitHubUser(ctx, client, tr.AccessToken)
		if err != nil {
			return err
		}
		next := Credentials{
			SchemaVersion: 1,
			SupabaseURL:   SupabaseURL(),
			AccessToken:   tr.AccessToken,
			RefreshToken:  tr.RefreshToken,
			UserID:        uid,
			GitHubLogin:   login,
			AvatarURL:     avatar,
			UpdatedAt:     time.Now().UTC().Format(time.RFC3339Nano),
		}
		if err := writeCredsAtomic(path, next); err != nil {
			return err
		}
		updated = &next
		return nil
	})
	return updated, err
}

func loadAccessTokenForUser(expectedUserID string) (string, error) {
	path := AuthCredentialsPath()
	var token string
	err := withCredentialsLock(path, func() error {
		cur, err := readCredsUnlocked(path)
		if err != nil {
			return fmt.Errorf("not_authenticated")
		}
		if expectedUserID != "" && cur.UserID != expectedUserID {
			return fmt.Errorf("account_changed_reconfirm")
		}
		token = cur.AccessToken
		return nil
	})
	return token, err
}
