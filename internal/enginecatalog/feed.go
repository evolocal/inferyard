package enginecatalog

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"inferyard/internal/embedded"
)

const (
	FeedURLEnvVar          = "INFERYARD_ENGINE_FEED_URL"
	FeedCacheDirEnvVar     = "INFERYARD_ENGINE_CACHE_DIR"
	feedCacheFileName      = "verified.json"
	feedMetaFileName       = "verified.meta.json"
	MaxFeedBytes     int64 = 4 << 20
)

var semverRE = regexp.MustCompile(`^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z.-]+))?(?:\+[0-9A-Za-z.-]+)?$`)

type feedCacheMeta struct {
	Version   int    `json:"version"`
	URLSHA256 string `json:"url_sha256,omitempty"`
	ETag      string `json:"etag,omitempty"`
	SHA256    string `json:"sha256,omitempty"`
	FetchedAt string `json:"fetched_at,omitempty"`
}

type FeedLoadOptions struct {
	URL            string
	CacheDir       string
	CurrentVersion string
}

type RefreshFeedOptions struct {
	URL            string
	CacheDir       string
	ExpectedSHA256 string
	ProxyOrigin    string
	CurrentVersion string
	Timeout        time.Duration
	Client         *http.Client
}

type RefreshFeedResult struct {
	Status      string `json:"status"`
	URL         string `json:"url,omitempty"`
	CachePath   string `json:"cache_path,omitempty"`
	ETag        string `json:"etag,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	GeneratedAt string `json:"generated_at,omitempty"`
	Families    int    `json:"families,omitempty"`
	Tier2Assets int    `json:"tier2_assets,omitempty"`
	Error       string `json:"error,omitempty"`
	Expected    string `json:"expected,omitempty"`
	Actual      string `json:"actual,omitempty"`
}

func FeedURL() string {
	if raw := strings.TrimSpace(os.Getenv(FeedURLEnvVar)); raw != "" {
		return raw
	}
	return DefaultVerifiedFeedURL
}

func IsFeedDisabled(raw string) bool {
	return slices.Contains([]string{"off", "disabled", "none"}, strings.ToLower(strings.TrimSpace(raw)))
}

func CacheDir() string {
	if raw := strings.TrimSpace(os.Getenv(FeedCacheDirEnvVar)); raw != "" {
		return raw
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CACHE_HOME")); xdg != "" {
		return filepath.Join(xdg, "inferyard", "engines")
	}
	if dir, err := os.UserCacheDir(); err == nil && strings.TrimSpace(dir) != "" {
		return filepath.Join(dir, "inferyard", "engines")
	}
	if home, err := os.UserHomeDir(); err == nil && strings.TrimSpace(home) != "" {
		return filepath.Join(home, ".cache", "inferyard", "engines")
	}
	return ""
}

func ValidateFeedURL(raw string) bool {
	return ValidateFeedURLWithOptions(raw, true)
}

func ValidateFeedURLWithOptions(raw string, allowLoopbackHTTP bool) bool {
	t := strings.TrimSpace(raw)
	if t == "" {
		return false
	}
	for i := 0; i < len(t); i++ {
		if t[i] < 0x21 || t[i] > 0x7e {
			return false
		}
	}
	u, err := url.Parse(t)
	if err != nil || u.User != nil || u.Host == "" || u.Fragment != "" {
		return false
	}
	scheme, host := strings.ToLower(u.Scheme), strings.ToLower(u.Hostname())
	if scheme == "https" && host != "" {
		return true
	}
	return allowLoopbackHTTP && scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1")
}

func parseSemverParts(raw string) (major, minor, patch int, prerelease string, ok bool) {
	m := semverRE.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 4 {
		return 0, 0, 0, "", false
	}
	maj, e1 := strconv.Atoi(m[1])
	min, e2 := strconv.Atoi(m[2])
	pat, e3 := strconv.Atoi(m[3])
	if e1 != nil || e2 != nil || e3 != nil {
		return 0, 0, 0, "", false
	}
	return maj, min, pat, m[4], true
}

func MinInferYardVersionSatisfied(currentVersion, minVersion string) bool {
	req := strings.TrimSpace(minVersion)
	if req == "" {
		return true
	}
	reqMaj, reqMin, reqPat, reqPre, reqOK := parseSemverParts(req)
	if !reqOK {
		return true
	}
	cur := cmp.Or(strings.TrimSpace(currentVersion), embedded.ToolVersion())
	curMaj, curMin, curPat, curPre, curOK := parseSemverParts(cur)
	if !curOK {
		return false
	}
	if curMaj != reqMaj {
		return curMaj > reqMaj
	}
	if curMin != reqMin {
		return curMin > reqMin
	}
	if curPat != reqPat {
		return curPat > reqPat
	}
	if reqPre == "" {
		return curPre == ""
	}
	if curPre == "" {
		return true
	}
	return curPre >= reqPre
}

func SanitizeFeedURL(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" || IsFeedDisabled(t) {
		return t
	}
	u, err := url.Parse(t)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host + u.Path
}

func FeedURLDigest(raw string) string {
	t := strings.TrimSpace(raw)
	if t == "" {
		return ""
	}
	return feedSHA256Hex([]byte(t))
}

func SanitizeFeedError(err error) string {
	if err == nil {
		return ""
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) && urlErr != nil {
		op := cmp.Or(strings.TrimSpace(urlErr.Op), "request")
		inner := ""
		if urlErr.Err != nil {
			inner = SanitizeFeedError(urlErr.Err)
		}
		if safeURL := SanitizeFeedURL(urlErr.URL); safeURL != "" {
			return fmt.Sprintf("%s %q: %s", op, safeURL, cmp.Or(inner, "failed"))
		}
		return cmp.Or(inner, op+" failed")
	}
	msg := err.Error()
	if strings.ContainsAny(msg, "?#@") {
		for _, tok := range strings.Fields(msg) {
			trimmed := strings.Trim(tok, `"'()[]<>.,;:`)
			if (strings.Contains(trimmed, "://") || strings.HasPrefix(trimmed, "//")) && strings.ContainsAny(trimmed, "?#@") {
				safe := cmp.Or(SanitizeFeedURL(trimmed), "[redacted-url]")
				msg = strings.ReplaceAll(msg, trimmed, safe)
			}
		}
	}
	return msg
}

func feedSHA256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func writeFeedFileAtomic(dst string, data []byte) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".verified-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func readValidCachedFeed(dir, urlStr, expectedSHA string) ([]byte, feedCacheMeta, bool) {
	if strings.TrimSpace(dir) == "" {
		return nil, feedCacheMeta{}, false
	}
	raw, err := os.ReadFile(filepath.Join(dir, feedCacheFileName))
	if err != nil || len(raw) == 0 || int64(len(raw)) > MaxFeedBytes {
		return nil, feedCacheMeta{}, false
	}
	var meta feedCacheMeta
	if rawMeta, mErr := os.ReadFile(filepath.Join(dir, feedMetaFileName)); mErr == nil {
		_ = json.Unmarshal(rawMeta, &meta)
	}
	if meta.URLSHA256 != "" && urlStr != "" && !strings.EqualFold(meta.URLSHA256, FeedURLDigest(urlStr)) {
		return nil, feedCacheMeta{}, false
	}
	actualSHA := feedSHA256Hex(raw)
	if meta.SHA256 != "" && !strings.EqualFold(meta.SHA256, actualSHA) {
		return nil, feedCacheMeta{}, false
	}
	if expectedSHA != "" && !strings.EqualFold(expectedSHA, actualSHA) {
		return nil, feedCacheMeta{}, false
	}
	return raw, meta, true
}

func LoadCachedFeed(opts FeedLoadOptions) (*VerifiedCatalog, string, bool) {
	urlStr := cmp.Or(strings.TrimSpace(opts.URL), FeedURL())
	if IsFeedDisabled(urlStr) {
		SetLive(nil)
		return nil, "", false
	}
	dir := cmp.Or(strings.TrimSpace(opts.CacheDir), CacheDir())
	raw, _, ok := readValidCachedFeed(dir, urlStr, "")
	if !ok {
		return nil, "", false
	}
	cat, err := Parse(raw)
	if err != nil {
		return nil, "", false
	}
	curVer := cmp.Or(strings.TrimSpace(opts.CurrentVersion), embedded.ToolVersion())
	compat, err := cat.FilterCompatible(Embedded(), func(minVer string) bool {
		return MinInferYardVersionSatisfied(curVer, minVer)
	})
	if err != nil {
		return nil, "", false
	}
	SetLive(compat)
	return compat, filepath.Join(dir, feedCacheFileName), true
}

func buildFeedHTTPClient(opts RefreshFeedOptions) (*http.Client, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	var cp http.Client
	if opts.Client != nil {
		cp = *opts.Client
		if opts.Timeout > 0 {
			cp.Timeout = opts.Timeout
		}
	} else {
		cp = http.Client{Timeout: timeout}
	}
	if proxyStr := strings.TrimSpace(opts.ProxyOrigin); proxyStr != "" {
		proxyURL, err := url.Parse(proxyStr)
		if err != nil || proxyURL.Scheme == "" || proxyURL.Host == "" {
			return nil, fmt.Errorf("invalid proxy_origin %q", SanitizeFeedURL(proxyStr))
		}
		var tr *http.Transport
		if existing, ok := cp.Transport.(*http.Transport); ok && existing != nil {
			tr = existing.Clone()
		} else if def, ok := http.DefaultTransport.(*http.Transport); ok && def != nil {
			tr = def.Clone()
		} else {
			tr = &http.Transport{}
		}
		tr.Proxy = http.ProxyURL(proxyURL)
		cp.Transport = tr
	}
	prevRedirect := cp.CheckRedirect
	cp.CheckRedirect = func(r *http.Request, via []*http.Request) error {
		if prevRedirect != nil {
			if err := prevRedirect(r, via); err != nil {
				return err
			}
		} else if len(via) >= 10 {
			return errors.New("stopped after 10 redirects")
		}
		if !ValidateFeedURL(r.URL.String()) {
			return fmt.Errorf("disallowed engine feed redirect: %s", SanitizeFeedURL(r.URL.String()))
		}
		return nil
	}
	return &cp, nil
}

func RefreshRemote(ctx context.Context, opts RefreshFeedOptions) RefreshFeedResult {
	urlStr := cmp.Or(strings.TrimSpace(opts.URL), FeedURL())
	safeURL := SanitizeFeedURL(urlStr)
	if IsFeedDisabled(urlStr) {
		SetLive(nil)
		emb := Embedded()
		return RefreshFeedResult{
			Status:      "disabled",
			URL:         safeURL,
			GeneratedAt: emb.GeneratedAt,
			Families:    len(emb.Engines),
			Tier2Assets: len(emb.Tier2Artifacts()),
		}
	}
	if !ValidateFeedURL(urlStr) {
		return RefreshFeedResult{Status: "rejected", URL: safeURL, Error: "invalid_feed_url"}
	}
	dir := cmp.Or(strings.TrimSpace(opts.CacheDir), CacheDir())
	if dir == "" {
		return RefreshFeedResult{Status: "offline_fallback", URL: safeURL, Error: "cache_dir_unavailable"}
	}
	cachePath := filepath.Join(dir, feedCacheFileName)
	metaPath := filepath.Join(dir, feedMetaFileName)
	expectedSHA := strings.ToLower(strings.TrimSpace(opts.ExpectedSHA256))
	fail := func(status, msg string) RefreshFeedResult {
		return RefreshFeedResult{Status: status, URL: safeURL, CachePath: cachePath, Error: msg}
	}

	cachedRaw, cachedMeta, hasCache := readValidCachedFeed(dir, urlStr, expectedSHA)
	client, err := buildFeedHTTPClient(opts)
	if err != nil {
		return fail("offline_fallback", SanitizeFeedError(err))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return fail("offline_fallback", SanitizeFeedError(err))
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "InferYard-EngineCatalog/1")
	if hasCache && strings.TrimSpace(cachedMeta.ETag) != "" {
		req.Header.Set("If-None-Match", strings.TrimSpace(cachedMeta.ETag))
	}
	resp, err := client.Do(req)
	if err != nil {
		return fail("offline_fallback", SanitizeFeedError(err))
	}
	defer resp.Body.Close()

	curVer := cmp.Or(strings.TrimSpace(opts.CurrentVersion), embedded.ToolVersion())
	switch resp.StatusCode {
	case http.StatusNotModified:
		if !hasCache {
			return fail("rejected", "unexpected_304_without_valid_cache")
		}
		cat, pErr := Parse(cachedRaw)
		if pErr != nil {
			return fail("rejected", SanitizeFeedError(pErr))
		}
		compat, fErr := cat.FilterCompatible(Embedded(), func(minVer string) bool {
			return MinInferYardVersionSatisfied(curVer, minVer)
		})
		if fErr != nil {
			return fail("rejected", SanitizeFeedError(fErr))
		}
		SetLive(compat)
		etag := cmp.Or(strings.TrimSpace(resp.Header.Get("ETag")), cachedMeta.ETag)
		return RefreshFeedResult{
			Status:      "not_modified",
			URL:         safeURL,
			CachePath:   cachePath,
			ETag:        etag,
			SHA256:      feedSHA256Hex(cachedRaw),
			GeneratedAt: compat.GeneratedAt,
			Families:    len(compat.Engines),
			Tier2Assets: len(compat.Tier2Artifacts()),
		}
	case http.StatusOK:
	default:
		return fail("offline_fallback", fmt.Sprintf("http_%d", resp.StatusCode))
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, MaxFeedBytes+1))
	if err != nil {
		return fail("offline_fallback", SanitizeFeedError(err))
	}
	if int64(len(raw)) > MaxFeedBytes {
		return fail("rejected", "feed_too_large")
	}
	actualSHA := feedSHA256Hex(raw)
	if expectedSHA != "" && actualSHA != expectedSHA {
		return RefreshFeedResult{
			Status:    "rejected",
			URL:       safeURL,
			CachePath: cachePath,
			Error:     "sha256_mismatch",
			Expected:  expectedSHA,
			Actual:    actualSHA,
		}
	}
	cat, err := Parse(raw)
	if err != nil {
		return fail("rejected", SanitizeFeedError(err))
	}
	compat, err := cat.FilterCompatible(Embedded(), func(minVer string) bool {
		return MinInferYardVersionSatisfied(curVer, minVer)
	})
	if err != nil {
		return fail("rejected", SanitizeFeedError(err))
	}
	if err := writeFeedFileAtomic(cachePath, raw); err != nil {
		return fail("offline_fallback", SanitizeFeedError(err))
	}
	newETag := strings.TrimSpace(resp.Header.Get("ETag"))
	if metaBytes, mErr := json.Marshal(feedCacheMeta{
		Version:   1,
		URLSHA256: FeedURLDigest(urlStr),
		ETag:      newETag,
		SHA256:    actualSHA,
		FetchedAt: time.Now().UTC().Format(time.RFC3339),
	}); mErr == nil {
		_ = writeFeedFileAtomic(metaPath, append(metaBytes, '\n'))
	}
	SetLive(compat)
	return RefreshFeedResult{
		Status:      "updated",
		URL:         safeURL,
		CachePath:   cachePath,
		ETag:        newETag,
		SHA256:      actualSHA,
		GeneratedAt: compat.GeneratedAt,
		Families:    len(compat.Engines),
		Tier2Assets: len(compat.Tier2Artifacts()),
	}
}
