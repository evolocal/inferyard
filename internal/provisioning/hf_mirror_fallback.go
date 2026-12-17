package provisioning

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

// officialHFEndpoint is the endpoint used when retrying a failed mirror download.
// Production always uses the official hub; tests point it at a local server.
var officialHFEndpoint = DefaultHFEndpoint

// mirrorFallbackCauses lists the credential-safe failure causes that justify one retry
// against the official Hugging Face endpoint when a mirror download fails.
//
// A mirror 404 is included on purpose: the mirror may simply not have synced the pinned
// revision yet. It never means "this model only exists on ModelScope" — exclusivity is
// decided from the catalog, never from a mirror miss.
var mirrorFallbackCauses = map[string]bool{
	"network_timeout":     true,
	"connection_error":    true,
	"rate_limited":        true,
	"upstream_http_error": true,
	"not_found":           true,
	"auth_required":       true,
}

// tokenForPlatform withholds Hugging Face credentials from non-origin mirror hosts.
// A mirror cannot serve gated or private repositories, and sending the official token to
// a third-party host would leak it, so HF requests against a mirror stay anonymous and
// gated models fall back to the official endpoint instead.
func endpointHostPort(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Host)
}

func tokenForPlatform(platform, token, hfEndpoint string) string {
	if token == "" || platform != "huggingface" {
		return token
	}
	endpoint := effectiveHFEndpoint(hfEndpoint)
	host := endpointHostname(endpoint)
	if host == "" || isHFOriginHost(host) || endpointHostPort(endpoint) == endpointHostPort(officialHFEndpoint) {
		return token
	}
	return ""
}

// mirrorFallbackCause reports the classified failure cause when err justifies exactly one
// retry against the official endpoint. Cancellation, integrity, and local-disk failures
// never trigger a fallback.
func mirrorFallbackCause(ctx context.Context, err error) (string, bool) {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "", false
	}
	if ctx != nil && ctx.Err() != nil {
		return "", false
	}
	var prep *PreparationError
	if !errors.As(err, &prep) || prep.Details == nil {
		return "", false
	}
	cause, _ := prep.Details["failure_cause"].(string)
	if !mirrorFallbackCauses[cause] {
		return "", false
	}
	return cause, true
}

// canRepointToOfficial reports whether re-pointing sourceURL at the official endpoint keeps
// it parseable. Canonical Hugging Face URLs and the well-known hf-mirror.com host qualify;
// a custom endpoint host was chosen deliberately and is never silently re-pointed.
func canRepointToOfficial(sourceURL string) bool {
	parsed, err := url.Parse(strings.TrimSpace(sourceURL))
	if err != nil || parsed.Host == "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	return isHFOriginHost(host) || host == HFMirrorHost
}

// shouldFallbackToOfficial reports whether a failed attempt may be retried once against
// the official Hugging Face endpoint. Only mirror endpoints fall back, only for Hugging
// Face sources, and only when the pinned URL can be re-pointed: a ModelScope download is
// never retried against another host.
func shouldFallbackToOfficial(ctx context.Context, opts ModelAcquireOptions, sourceURL string, fromHF bool, err error) (string, bool) {
	if !fromHF || !isHFMirrorEndpoint(opts.HFEndpoint) || !canRepointToOfficial(sourceURL) {
		return "", false
	}
	return mirrorFallbackCause(ctx, err)
}
