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

// mirrorFallbackHost is the only endpoint host whose failures may be retried against the
// official hub. Production is always hf-mirror.com; tests point it at a local server.
//
// A custom HF_ENDPOINT was chosen deliberately by the user, so a failure there is never
// silently re-pointed at the official hub.
var mirrorFallbackHost = HFMirrorHost

// HFImplicitTokenDisableKey stops huggingface_hub from falling back to a token cached on
// disk (e.g. from `huggingface-cli login`) when no token environment variable is set.
const HFImplicitTokenDisableKey = "HF_HUB_DISABLE_IMPLICIT_TOKEN"

var hfCredentialEnvKeys = []string{"HF_TOKEN", "HUGGING_FACE_HUB_TOKEN", "HF_HUB_TOKEN", "HF_TOKEN_PATH"}

// IsHFMirrorHost reports whether endpoint points at a non-official Hugging Face host.
func IsHFMirrorHost(endpoint string) bool {
	host := endpointHostname(strings.TrimSpace(endpoint))
	return host != "" && !isHFOriginHost(host)
}

// ScrubHFCredentialEnv removes Hugging Face credentials from a child-process environment and
// blocks implicit on-disk token lookup so mirror runs stay anonymous.
func ScrubHFCredentialEnv(env map[string]string) {
	if env == nil {
		return
	}
	disableKey := HFImplicitTokenDisableKey
	for k := range env {
		if strings.EqualFold(k, HFImplicitTokenDisableKey) {
			disableKey = k
			continue
		}
		for _, key := range hfCredentialEnvKeys {
			if strings.EqualFold(k, key) {
				delete(env, k)
				break
			}
		}
	}
	env[disableKey] = "1"
}

// isFallbackMirrorEndpoint reports whether the effective Hugging Face endpoint is the
// mirror this feature ships with, and therefore the only endpoint a failed download may
// be retried from.
func isFallbackMirrorEndpoint(hfEndpoint string) bool {
	host := endpointHostname(effectiveHFEndpoint(hfEndpoint))
	return host != "" && host == strings.ToLower(strings.TrimSpace(mirrorFallbackHost))
}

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

type downloadOriginError struct {
	originURL string
	err       error
}

func (e *downloadOriginError) Error() string { return e.err.Error() }
func (e *downloadOriginError) Unwrap() error { return e.err }

func wrapDownloadOriginError(originURL string, err error) error {
	if err == nil {
		return nil
	}
	var existing *downloadOriginError
	if errors.As(err, &existing) {
		return err
	}
	return &downloadOriginError{originURL: originURL, err: err}
}

func unwrapDownloadOriginError(err error) error {
	var originErr *downloadOriginError
	if errors.As(err, &originErr) {
		return originErr.err
	}
	return err
}

// shouldFallbackToOfficial reports whether a failed attempt may be retried once against
// the official Hugging Face endpoint. Only the bundled hf-mirror endpoint falls back,
// only for Hugging Face sources, and only when the failing download itself came from
// that mirror endpoint: a ModelScope download (including a companion in a mixed bundle)
// and a custom endpoint are never retried against another host.
func shouldFallbackToOfficial(ctx context.Context, opts ModelAcquireOptions, sourceURL string, fromHF bool, err error) (string, bool) {
	if !fromHF || !isFallbackMirrorEndpoint(opts.HFEndpoint) || !canRepointToOfficial(sourceURL) {
		return "", false
	}
	var originErr *downloadOriginError
	if errors.As(err, &originErr) {
		gotOrigin := OriginOf(originErr.originURL)
		wantOrigin := OriginOf(effectiveHFEndpoint(opts.HFEndpoint))
		if gotOrigin.Host == "" || gotOrigin != wantOrigin {
			return "", false
		}
	}
	return mirrorFallbackCause(ctx, err)
}
