package community

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	SVGSuite               = "zh-svg-pelican"
	postgRESTPageSize      = 1000
	postgRESTMaxRows       = 5000
	postgRESTMaxBodyBytes  = 16 << 20
	MaxProfileDisplayRunes = 80
	MaxProfileBioRunes     = 280
)

// ErrRecordNotFound indicates an RPC deletion or single-row mutation matched zero rows.
var ErrRecordNotFound = errors.New("record_not_found")

// BenchmarksWebURL returns the public leaderboard URL on the website.
func BenchmarksWebURL() string {
	return WebsiteURL() + "/benchmarks"
}

// PelicanWebURL returns the public Pelican SVG gallery URL on the website.
func PelicanWebURL() string {
	return WebsiteURL() + "/benchmarks/pelican"
}

// MySpaceWebURL returns the personal workspace URL on the website.
func MySpaceWebURL() string {
	return WebsiteURL() + "/me"
}

// PublicUserWebURL returns the public profile page URL for a GitHub login.
func PublicUserWebURL(login string) string {
	return WebsiteURL() + "/u?login=" + url.QueryEscape(strings.TrimSpace(login))
}

func httpJSONWithHeaders(
	ctx context.Context,
	client *http.Client,
	method, endpoint string,
	headers map[string]string,
	payload any,
) (int, []byte, http.Header, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return 0, nil, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	if client == nil {
		client = &http.Client{Timeout: 20 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, postgRESTMaxBodyBytes))
	return resp.StatusCode, out, resp.Header, err
}

func publicPostgRESTHeaders() map[string]string {
	key := SupabasePublishableKey()
	return map[string]string{
		"apikey":        key,
		"Authorization": "Bearer " + key,
		"Accept":        "application/json",
		"User-Agent":    studioUserAgent,
	}
}

func parseContentRangeTotal(header string) (int, bool) {
	idx := strings.LastIndex(header, "/")
	if idx < 0 {
		return 0, false
	}
	part := strings.TrimSpace(header[idx+1:])
	if part == "" || part == "*" {
		return 0, false
	}
	n, err := strconv.Atoi(part)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

func isMissingColumnError(status int, raw []byte) bool {
	if status != http.StatusBadRequest {
		return false
	}
	lower := strings.ToLower(string(raw))
	return strings.Contains(lower, "42703") || strings.Contains(lower, "does not exist")
}

func parsePostgRESTError(status int, raw []byte) error {
	var body struct {
		Message string `json:"message"`
		Error   string `json:"error"`
		Code    string `json:"code"`
		Details string `json:"details"`
	}
	if err := json.Unmarshal(raw, &body); err == nil {
		msg := strings.TrimSpace(body.Message)
		if msg == "" {
			msg = strings.TrimSpace(body.Error)
		}
		if msg != "" {
			if body.Code != "" {
				return fmt.Errorf("postgrest_error (%d %s): %s", status, body.Code, msg)
			}
			return fmt.Errorf("postgrest_error (%d): %s", status, msg)
		}
	}
	if trimmed := strings.TrimSpace(string(raw)); trimmed != "" {
		return fmt.Errorf("postgrest_error (%d): %s", status, truncateRunes(trimmed, 180))
	}
	return fmt.Errorf("postgrest_error (%d)", status)
}

func withColumnFallbacks[T any](projections []string, run func(columns string) (T, int, []byte, error)) (T, error) {
	var zero T
	for i, cols := range projections {
		res, status, raw, err := run(cols)
		if err == nil {
			return res, nil
		}
		if i < len(projections)-1 && isMissingColumnError(status, raw) {
			continue
		}
		return zero, err
	}
	return zero, fmt.Errorf("no_column_projections")
}

func fetchPostgRESTPaged[T any](
	ctx context.Context,
	client *http.Client,
	resource string,
	columns string,
	querySuffix string,
) ([]T, int, error) {
	var all []T
	total := 0
	hasTotal := false
	for from := 0; from < postgRESTMaxRows; from += postgRESTPageSize {
		to := min(from+postgRESTPageSize-1, postgRESTMaxRows-1)
		headers := publicPostgRESTHeaders()
		headers["Range-Unit"] = "items"
		headers["Range"] = fmt.Sprintf("%d-%d", from, to)
		if from == 0 {
			headers["Prefer"] = "count=exact"
		}
		endpoint := buildPostgRESTURL(resource, columns, querySuffix)
		status, raw, respHeaders, err := httpJSONWithHeaders(ctx, client, http.MethodGet, endpoint, headers, nil)
		if err != nil {
			return nil, 0, err
		}
		if status != http.StatusOK && status != http.StatusPartialContent {
			return nil, 0, &postgRESTStatusError{status: status, raw: raw}
		}
		if from == 0 {
			if n, ok := parseContentRangeTotal(respHeaders.Get("Content-Range")); ok {
				total = n
				hasTotal = true
			}
		}
		var page []T
		if err := json.Unmarshal(raw, &page); err != nil {
			return nil, 0, err
		}
		all = append(all, page...)
		if len(page) < postgRESTPageSize {
			break
		}
	}
	if !hasTotal {
		total = len(all)
	}
	return all, total, nil
}

type postgRESTStatusError struct {
	status int
	raw    []byte
}

func (e *postgRESTStatusError) Error() string {
	return parsePostgRESTError(e.status, e.raw).Error()
}

func buildPostgRESTURL(resource, columns, querySuffix string) string {
	base := SupabaseURL() + "/rest/v1/" + strings.TrimPrefix(resource, "/")
	selectPart := "select=" + url.QueryEscape(strings.ReplaceAll(columns, " ", ""))
	if querySuffix == "" {
		return base + "?" + selectPart
	}
	return base + "?" + selectPart + "&" + strings.TrimPrefix(querySuffix, "&")
}

func loadCredentialsForUser(expectedUserID string) (*Credentials, error) {
	path := AuthCredentialsPath()
	var creds *Credentials
	err := withCredentialsLock(path, func() error {
		cur, err := readCredsUnlocked(path)
		if err != nil {
			return ErrNotAuthenticated
		}
		if expectedUserID != "" && cur.UserID != expectedUserID {
			return ErrAccountChanged
		}
		cp := *cur
		creds = &cp
		return nil
	})
	return creds, err
}

func authedPostgRESTRequest(
	ctx context.Context,
	expectedUserID string,
	method, endpoint string,
	extraHeaders map[string]string,
	payload any,
	client *http.Client,
) (int, []byte, http.Header, *Credentials, error) {
	creds, err := loadCredentialsForUser(expectedUserID)
	if err != nil {
		return 0, nil, nil, nil, err
	}
	run := func(token string) (int, []byte, http.Header, error) {
		headers := map[string]string{
			"apikey":        SupabasePublishableKey(),
			"Authorization": "Bearer " + token,
			"Accept":        "application/json",
			"User-Agent":    studioUserAgent,
		}
		if payload != nil {
			headers["Content-Type"] = "application/json"
		}
		for k, v := range extraHeaders {
			headers[k] = v
		}
		return httpJSONWithHeaders(ctx, client, method, endpoint, headers, payload)
	}
	status, raw, respHeaders, err := run(creds.AccessToken)
	if err != nil {
		return 0, nil, nil, creds, err
	}
	if status == http.StatusUnauthorized {
		refreshed, rErr := RefreshToken(ctx, client)
		if rErr != nil {
			return 0, nil, nil, creds, rErr
		}
		if expectedUserID != "" && refreshed.UserID != expectedUserID {
			return 0, nil, nil, refreshed, ErrAccountChanged
		}
		creds = refreshed
		status, raw, respHeaders, err = run(refreshed.AccessToken)
		if err != nil {
			return 0, nil, nil, creds, err
		}
	}
	return status, raw, respHeaders, creds, nil
}
