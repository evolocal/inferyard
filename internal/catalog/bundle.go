package catalog

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	jsonschema "github.com/santhosh-tekuri/jsonschema/v6"

	embeddedmodels "inferyard/internal/embedded/models"
)

const (
	DefaultBundleURL     = "https://updates.evolocal.ai/catalog/v1/catalog.bundle.json"
	cacheMetaName        = "catalog.meta.json"
	maxBundleBytes       = 16 << 20
	maxBundleCacheLength = 8
)

type bundleEnvelope struct {
	Catalog  RawCatalog               `json:"catalog"`
	Evidence map[string][]RawEvidence `json:"evidence"`
}

type cacheMeta struct {
	ETag   string `json:"etag"`
	SHA256 string `json:"sha256"`
	URL    string `json:"url"`
}

// RefreshOptions configures RefreshRemoteWithOptions.
type RefreshOptions struct {
	URL            string
	CacheDir       string
	ExpectedSHA256 string
	ProxyOrigin    string
	Timeout        time.Duration
	Client         *http.Client
}

// RefreshResult reports the outcome of a remote catalog refresh check.
type RefreshResult struct {
	Status      string   `json:"status"`
	ETag        string   `json:"etag,omitempty"`
	SHA256      string   `json:"sha256,omitempty"`
	URL         string   `json:"url,omitempty"`
	CachePath   string   `json:"cache_path,omitempty"`
	FamilyCount int      `json:"family_count,omitempty"`
	Error       string   `json:"error,omitempty"`
	Expected    string   `json:"expected,omitempty"`
	Actual      string   `json:"actual,omitempty"`
	Details     []string `json:"details,omitempty"`
}

type bundleFileCacheEntry struct {
	size, modTimeNs int64
	catalog         RawCatalog
	evidence        map[string][]RawEvidence
}

var (
	bundleFileCacheMu sync.RWMutex
	bundleFileCache   = make(map[string]bundleFileCacheEntry, 4)
)

// BundleURL returns the configured catalog bundle URL (env override or default R2 URL).
func BundleURL() string {
	return firstNonEmpty(strings.TrimSpace(os.Getenv("INFERYARD_CATALOG_URL")), DefaultBundleURL)
}

func sha256Hex(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// ParseBundle validates and decodes a catalog.bundle.json payload.
func ParseBundle(raw []byte) (*RawCatalog, map[string][]RawEvidence, error) {
	val, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, fmt.Errorf("parse catalog bundle: %w", err)
	}
	root, ok := val.(map[string]any)
	if !ok || root == nil {
		return nil, nil, fmt.Errorf("invalid catalog bundle: expected JSON object")
	}
	rawCat, ok := root["catalog"].(map[string]any)
	if !ok || rawCat == nil {
		return nil, nil, fmt.Errorf("invalid catalog bundle: missing catalog envelope")
	}
	rawEvDocs := map[string]map[string]any{}
	if root["evidence"] != nil {
		evMap, ok := root["evidence"].(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("invalid catalog bundle: evidence must be a JSON object")
		}
		for artID, rawEntries := range evMap {
			if rawEntries == nil {
				continue
			}
			entries, ok := rawEntries.([]any)
			if !ok {
				return nil, nil, fmt.Errorf("invalid catalog bundle: evidence[%s] must be an array", artID)
			}
			rawEvDocs[artID] = map[string]any{
				"schema_version": json.Number("1"), "definition": "model-evidence.v1",
				"artifact_id": artID, "entries": entries,
			}
		}
	}
	if errs := ValidateCatalogRaw(rawCat, rawEvDocs); len(errs) > 0 {
		return nil, nil, fmt.Errorf("invalid catalog bundle: %s", strings.Join(errs[:min(len(errs), 5)], "; "))
	}
	var env bundleEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, nil, fmt.Errorf("decode catalog bundle: %w", err)
	}
	if env.Evidence == nil {
		env.Evidence = map[string][]RawEvidence{}
	}
	return &env.Catalog, env.Evidence, nil
}

// LoadBundleFile reads, validates, and caches a catalog.bundle.json file from disk.
func LoadBundleFile(path string) (*RawCatalog, map[string][]RawEvidence, error) {
	info, statErr := os.Stat(path)
	if statErr != nil || !info.Mode().IsRegular() {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
		return ParseBundle(raw)
	}
	cleanPath, size, modNs := filepath.Clean(path), info.Size(), info.ModTime().UnixNano()
	bundleFileCacheMu.RLock()
	entry, hit := bundleFileCache[cleanPath]
	bundleFileCacheMu.RUnlock()
	if hit && entry.size == size && entry.modTimeNs == modNs {
		catCopy := entry.catalog
		return &catCopy, maps.Clone(entry.evidence), nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	doc, evMap, err := ParseBundle(raw)
	if err != nil {
		return nil, nil, err
	}
	bundleFileCacheMu.Lock()
	if len(bundleFileCache) >= maxBundleCacheLength {
		clear(bundleFileCache)
	}
	bundleFileCache[cleanPath] = bundleFileCacheEntry{size: size, modTimeNs: modNs, catalog: *doc, evidence: maps.Clone(evMap)}
	bundleFileCacheMu.Unlock()
	return doc, evMap, nil
}

func isRegularFile(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// FindBundledBundleFile locates a packaged catalog.bundle.json shipped beside the binary.
func FindBundledBundleFile() string {
	if envPath := strings.TrimSpace(os.Getenv("INFERYARD_BUNDLED_CATALOG_PATH")); isRegularFile(envPath) {
		return envPath
	}
	exe, _ := os.Executable()
	for _, exeDir := range exeCandidateDirs(exe) {
		for _, cand := range []string{filepath.Join(exeDir, "..", "Resources", cacheBundleName), filepath.Join(exeDir, cacheBundleName)} {
			if clean := filepath.Clean(cand); isRegularFile(clean) {
				return clean
			}
		}
	}
	return ""
}

// LoadBestCatalog loads the highest-priority valid catalog source:
// 1. Valid cache bundle  2. Packaged bundle  3. Repo models/  4. Embedded models/
func LoadBestCatalog() (*RawCatalog, map[string][]RawEvidence, string, error) {
	if dir := CacheDir(); dir != "" {
		if p := filepath.Join(dir, cacheBundleName); isRegularFile(p) {
			if doc, evMap, err := LoadBundleFile(p); err == nil {
				doc.SourceKind = "cache"
				return doc, evMap, "cache", nil
			}
		}
	}
	if p := FindBundledBundleFile(); p != "" {
		if doc, evMap, err := LoadBundleFile(p); err == nil {
			doc.SourceKind = "bundled"
			return doc, evMap, "bundled", nil
		}
	}
	if repoDir := FindRepoModelsDir(); repoDir != "" {
		if doc, evMap, err := LoadFromDir(repoDir); err == nil {
			doc.SourceKind = "bundled"
			return doc, evMap, "bundled", nil
		}
	}
	if doc, evMap, err := LoadFromFS(embeddedmodels.FS()); err == nil {
		doc.SourceKind = "bundled"
		return doc, evMap, "bundled", nil
	}
	return nil, nil, "", fmt.Errorf("no valid model catalog found")
}

func readValidCachedETag(cacheDir, targetURL string) (string, bool) {
	return readValidCachedETagWithSHA(cacheDir, targetURL, "")
}

func readValidCachedETagWithSHA(cacheDir, targetURL, expectedSHA string) (string, bool) {
	metaBytes, err := os.ReadFile(filepath.Join(cacheDir, cacheMetaName))
	if err != nil {
		return "", false
	}
	var meta cacheMeta
	if json.Unmarshal(metaBytes, &meta) != nil || meta.URL != targetURL || meta.ETag == "" || meta.SHA256 == "" {
		return "", false
	}
	raw, err := os.ReadFile(filepath.Join(cacheDir, cacheBundleName))
	if err != nil {
		return "", false
	}
	actualSHA := sha256Hex(raw)
	if actualSHA != meta.SHA256 || (expectedSHA != "" && actualSHA != strings.ToLower(expectedSHA)) {
		return "", false
	}
	if _, _, err := ParseBundle(raw); err != nil {
		return "", false
	}
	return meta.ETag, true
}

func writeFileAtomic(dest string, data []byte) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(dest)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

func cloneHTTPTransport(base http.RoundTripper) *http.Transport {
	if tr, ok := base.(*http.Transport); ok && tr != nil {
		return tr.Clone()
	}
	if tr, ok := http.DefaultTransport.(*http.Transport); ok && tr != nil {
		return tr.Clone()
	}
	return &http.Transport{}
}

func buildRefreshHTTPClient(opts RefreshOptions) (*http.Client, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	proxyStr := strings.TrimSpace(opts.ProxyOrigin)
	if proxyStr == "" {
		if opts.Client != nil {
			return opts.Client, nil
		}
		return &http.Client{Timeout: timeout}, nil
	}
	proxyURL, err := url.Parse(proxyStr)
	if err != nil || proxyURL.Scheme == "" || proxyURL.Host == "" {
		return nil, fmt.Errorf("invalid proxy_origin %q", proxyStr)
	}
	var baseRT http.RoundTripper
	if opts.Client != nil {
		baseRT = opts.Client.Transport
	}
	tr := cloneHTTPTransport(baseRT)
	tr.Proxy = http.ProxyURL(proxyURL)
	if opts.Client != nil {
		cp := *opts.Client
		cp.Transport = tr
		if opts.Timeout > 0 {
			cp.Timeout = opts.Timeout
		}
		return &cp, nil
	}
	return &http.Client{Timeout: timeout, Transport: tr}, nil
}

// RefreshRemote fetches catalog.bundle.json with ETag validation and atomically updates CacheDir.
func RefreshRemote(ctx context.Context, targetURL string, client *http.Client) RefreshResult {
	return RefreshRemoteWithOptions(ctx, RefreshOptions{URL: targetURL, Client: client})
}

// RefreshRemoteWithOptions fetches catalog.bundle.json with ETag, optional SHA-256 pinning, and proxy support.
func RefreshRemoteWithOptions(ctx context.Context, opts RefreshOptions) RefreshResult {
	urlStr := firstNonEmpty(strings.TrimSpace(opts.URL), BundleURL())
	dir := firstNonEmpty(strings.TrimSpace(opts.CacheDir), CacheDir())
	if dir == "" {
		return RefreshResult{Status: "offline_fallback", URL: urlStr, Error: "cache_dir_unavailable"}
	}
	expectedSHA := strings.TrimSpace(opts.ExpectedSHA256)
	bundlePath, metaPath := filepath.Join(dir, cacheBundleName), filepath.Join(dir, cacheMetaName)
	fail := func(status, msg string) RefreshResult {
		return RefreshResult{Status: status, URL: urlStr, CachePath: bundlePath, Error: msg}
	}
	etag, validCache := readValidCachedETagWithSHA(dir, urlStr, expectedSHA)
	client, err := buildRefreshHTTPClient(opts)
	if err != nil {
		return fail("offline_fallback", err.Error())
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, urlStr, nil)
	if err != nil {
		return fail("offline_fallback", err.Error())
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "InferYard-Catalog/1")
	if validCache && etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fail("offline_fallback", err.Error())
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotModified {
		if validCache {
			return RefreshResult{Status: "not_modified", ETag: etag, URL: urlStr, CachePath: bundlePath}
		}
		return fail("rejected", "unexpected_304_without_valid_cache")
	}
	if resp.StatusCode != http.StatusOK {
		return fail("offline_fallback", fmt.Sprintf("http_%d", resp.StatusCode))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBundleBytes+1))
	if err != nil {
		return fail("offline_fallback", err.Error())
	}
	if len(raw) > maxBundleBytes {
		return fail("rejected", "bundle_too_large")
	}
	actualSHA := sha256Hex(raw)
	if expectedSHA != "" && actualSHA != strings.ToLower(expectedSHA) {
		return RefreshResult{
			Status: "rejected", URL: urlStr, CachePath: bundlePath,
			Error: "sha256_mismatch", Expected: expectedSHA, Actual: actualSHA,
		}
	}
	doc, _, err := ParseBundle(raw)
	if err != nil {
		return fail("rejected", err.Error())
	}
	if err := writeFileAtomic(bundlePath, raw); err != nil {
		return fail("offline_fallback", err.Error())
	}
	newETag := strings.TrimSpace(resp.Header.Get("ETag"))
	metaBytes, _ := json.MarshalIndent(cacheMeta{ETag: newETag, SHA256: actualSHA, URL: urlStr}, "", "  ")
	_ = writeFileAtomic(metaPath, metaBytes)
	return RefreshResult{
		Status: "updated", ETag: newETag, SHA256: actualSHA,
		URL: urlStr, CachePath: bundlePath, FamilyCount: len(doc.Models),
	}
}
