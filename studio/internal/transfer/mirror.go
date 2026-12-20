package transfer

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// MirrorCandidate describes a primary or mirror artifact endpoint for equivalence probing.
type MirrorCandidate struct {
	Provider       string
	URL            string
	ExpectedSHA256 string
	Headers        http.Header
}

// ProbeResult reports the outcome of a fail-closed mirror equivalence check.
type ProbeResult struct {
	Equivalent  bool
	Reason      string
	TotalBytes  int64
	ResolvedURL string
	ETag        string
	SHA256      string
}

type endpointMeta struct {
	totalBytes  int64
	resolvedURL string
	etag        string
	sha256      string
}

// VerifyMirrorEquivalence probes primaryURL and mirrorURL via HEAD / 1-byte Range and verifies
// exact byte-size equality (plus SHA-256/ETag agreement when exposed) while enforcing validateURL
// on initial URLs and every redirect hop.
func VerifyMirrorEquivalence(
	ctx context.Context,
	client *http.Client,
	primaryURL string,
	mirrorURL string,
	validateURL func(string) error,
) (ProbeResult, error) {
	return VerifyMirrorCandidate(
		ctx,
		client,
		MirrorCandidate{URL: primaryURL},
		MirrorCandidate{URL: mirrorURL},
		validateURL,
	)
}

// VerifyMirrorCandidate verifies equivalence between two MirrorCandidate endpoints with optional
// headers and ExpectedSHA256 enforcement.
func VerifyMirrorCandidate(
	ctx context.Context,
	client *http.Client,
	primary MirrorCandidate,
	mirror MirrorCandidate,
	validateURL func(string) error,
) (ProbeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	primaryMeta, err := probeEndpoint(ctx, client, primary, validateURL)
	if err != nil {
		return failProbeResult("primary_probe_failed", err), err
	}
	mirrorMeta, err := probeEndpoint(ctx, client, mirror, validateURL)
	if err != nil {
		return failProbeResult("mirror_probe_failed", err), err
	}
	primaryExpected := strings.ToLower(strings.TrimSpace(primary.ExpectedSHA256))
	mirrorExpected := strings.ToLower(strings.TrimSpace(mirror.ExpectedSHA256))
	return compareProbeMeta(primaryMeta, mirrorMeta, primaryExpected, mirrorExpected), nil
}

func failProbeResult(defaultReason string, err error) ProbeResult {
	reason := defaultReason
	if errors.Is(err, ErrInvalidURL) {
		reason = "untrusted_url"
	}
	return ProbeResult{Equivalent: false, Reason: reason}
}

func probeEndpoint(ctx context.Context, client *http.Client, cand MirrorCandidate, validateURL func(string) error) (endpointMeta, error) {
	parsed, err := validateTargetURL(cand.URL, validateURL)
	if err != nil {
		return endpointMeta{}, err
	}
	wrapped := wrapClient(client, originOf(parsed), validateURL)
	headers := cloneHeaders(cand.Headers, false)

	meta, fallback, err := probeHead(ctx, wrapped, strings.TrimSpace(cand.URL), headers)
	if err != nil || !fallback {
		return meta, err
	}
	return probeRangeZero(ctx, wrapped, strings.TrimSpace(cand.URL), headers)
}

func probeHead(ctx context.Context, client *http.Client, targetURL string, headers http.Header) (endpointMeta, bool, error) {
	resp, err := openWithRetry(ctx, client, http.MethodHead, targetURL, headers)
	if err != nil {
		return endpointMeta{}, false, err
	}
	defer resp.Body.Close()

	if shouldFallbackFromHead(resp.StatusCode) {
		return endpointMeta{}, true, nil
	}
	if resp.StatusCode != http.StatusOK {
		return endpointMeta{}, false, &HTTPStatusError{StatusCode: resp.StatusCode, URL: targetURL}
	}
	if err := ensureIdentityEncoding(resp.Header); err != nil {
		return endpointMeta{}, true, nil
	}
	total := extractHeadSize(resp.Header)
	if total <= 0 {
		return endpointMeta{}, true, nil
	}
	return extractMetaFromResponse(resp, targetURL, total), false, nil
}

func shouldFallbackFromHead(status int) bool {
	switch status {
	case http.StatusMethodNotAllowed, http.StatusNotImplemented, http.StatusForbidden, http.StatusBadRequest:
		return true
	default:
		return false
	}
}

func probeRangeZero(ctx context.Context, client *http.Client, targetURL string, headers http.Header) (endpointMeta, error) {
	rangeHeaders := cloneHeaders(headers, false)
	rangeHeaders.Set("Range", "bytes=0-0")

	resp, err := openWithRetry(ctx, client, http.MethodGet, targetURL, rangeHeaders)
	if err != nil {
		return endpointMeta{}, err
	}
	defer resp.Body.Close()

	if err := ensureIdentityEncoding(resp.Header); err != nil {
		return endpointMeta{}, err
	}
	switch resp.StatusCode {
	case http.StatusPartialContent:
		_, _ = io.CopyN(io.Discard, resp.Body, 64)
		_, total, hasTotal, ok := parseBoundedContentRange(resp.Header, 0, 0)
		if !ok || !hasTotal || total <= 0 {
			return endpointMeta{}, ErrInvalidContentRange
		}
		return extractMetaFromResponse(resp, targetURL, total), nil
	case http.StatusOK:
		total, ok := parseExactContentLength(resp.Header)
		if !ok || total <= 0 {
			return extractMetaFromResponse(resp, targetURL, 0), nil
		}
		return extractMetaFromResponse(resp, targetURL, total), nil
	default:
		return endpointMeta{}, &HTTPStatusError{StatusCode: resp.StatusCode, URL: targetURL}
	}
}

func extractMetaFromResponse(resp *http.Response, fallbackURL string, total int64) endpointMeta {
	resolved := fallbackURL
	if resp.Request != nil && resp.Request.URL != nil {
		resolved = resp.Request.URL.String()
	}
	return endpointMeta{
		totalBytes:  total,
		resolvedURL: resolved,
		etag:        extractStrongETag(resp.Header),
		sha256:      extractSHA256Header(resp.Header),
	}
}

func compareProbeMeta(primary, mirror endpointMeta, primaryExpected, mirrorExpected string) ProbeResult {
	if primary.totalBytes <= 0 || mirror.totalBytes <= 0 {
		return ProbeResult{Equivalent: false, Reason: "size_unverified", ResolvedURL: mirror.resolvedURL}
	}
	if primary.totalBytes != mirror.totalBytes {
		return ProbeResult{Equivalent: false, Reason: "size_mismatch", ResolvedURL: mirror.resolvedURL}
	}
	if reason := compareMetaDigests(primary, mirror, primaryExpected, mirrorExpected); reason != "" {
		return ProbeResult{Equivalent: false, Reason: reason, ResolvedURL: mirror.resolvedURL}
	}
	return ProbeResult{
		Equivalent:  true,
		Reason:      "matched",
		TotalBytes:  mirror.totalBytes,
		ResolvedURL: mirror.resolvedURL,
		ETag:        mirror.etag,
		SHA256:      mirror.sha256,
	}
}

func resolveExpectedSHA(primaryExpected, mirrorExpected string) (string, bool) {
	if primaryExpected != "" && mirrorExpected != "" && !hashesEqual(primaryExpected, mirrorExpected) {
		return "", false
	}
	if mirrorExpected != "" {
		return mirrorExpected, true
	}
	return primaryExpected, true
}

func compareMetaDigests(primary, mirror endpointMeta, primaryExpected, mirrorExpected string) string {
	expectedSHA, ok := resolveExpectedSHA(primaryExpected, mirrorExpected)
	if !ok {
		return "checksum_mismatch"
	}
	if expectedSHA != "" {
		if reason := verifyExpectedSHA(primary.sha256, mirror.sha256, expectedSHA); reason != "" {
			return reason
		}
	}
	if primary.sha256 != "" && mirror.sha256 != "" {
		if !hashesEqual(primary.sha256, mirror.sha256) {
			return "checksum_mismatch"
		}
		return ""
	}
	if primary.etag != "" && mirror.etag != "" && primary.etag != mirror.etag {
		return "etag_mismatch"
	}
	return ""
}

func verifyExpectedSHA(primarySHA, mirrorSHA, expectedSHA string) string {
	if primarySHA == "" && mirrorSHA == "" {
		return "checksum_unverified"
	}
	if mirrorSHA == "" {
		return "missing_mirror_sha256"
	}
	if !hashesEqual(mirrorSHA, expectedSHA) {
		return "checksum_mismatch"
	}
	if primarySHA != "" && !hashesEqual(primarySHA, expectedSHA) {
		return "checksum_mismatch"
	}
	return ""
}

func extractHeadSize(h http.Header) int64 {
	if raw := strings.TrimSpace(h.Get("X-Linked-Size")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	if n, ok := parseExactContentLength(h); ok && n > 0 {
		return n
	}
	return 0
}

func extractStrongETag(h http.Header) string {
	raw := strings.TrimSpace(h.Get("ETag"))
	if raw == "" || strings.HasPrefix(raw, "W/") || strings.HasPrefix(raw, "w/") {
		return ""
	}
	return strings.Trim(raw, `"`)
}

func extractSHA256Header(h http.Header) string {
	for _, key := range []string{"X-Checksum-Sha256", "X-Content-Sha256", "X-Sha256", "X-Linked-Etag"} {
		if sum, ok := normalizeHexSHA256(h.Get(key)); ok {
			return sum
		}
	}
	return ""
}

func normalizeHexSHA256(raw string) (string, bool) {
	cleaned := strings.ToLower(strings.Trim(strings.TrimSpace(raw), `"`))
	if len(cleaned) != 64 {
		return "", false
	}
	if _, err := hex.DecodeString(cleaned); err != nil {
		return "", false
	}
	return cleaned, true
}

func hashesEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(strings.ToLower(a)), []byte(strings.ToLower(b))) == 1
}
