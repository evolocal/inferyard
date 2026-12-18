package main

import "strings"

const (
	minSafeReasonLen      = 2
	maxSafeReasonLen      = 128
	maxSafeReasonSegments = 4
)

var forbiddenReasonSecretPrefixes = []string{
	"sk-",
	"hf_",
	"ghp_",
	"gho_",
	"ghu_",
	"ghs_",
	"ghr_",
}

// safeReason validates raw as a structured machine reason code safe to emit in
// CLI JSON envelopes. It accepts:
//   - simple lowercase snake_case reason codes (e.g. "mlx_vlm_required", "interrupted")
//   - structured colon-delimited reason codes whose first segment is a lowercase
//     snake_case code and whose subsequent segments are safe ASCII tokens or
//     basenames without whitespace, path separators, traversal (".."), URLs,
//     credentials, or secret prefixes (e.g. "derived_evidence_damaged:summary.json",
//     "missing:failed:2", "engine_package_missing:mlx-lm")
//   - benign colon-delimited diagnostic suffixes ("<compound_machine_code>: <text>")
//     by returning only the validated compound snake_case prefix, provided raw
//     contains no path separators, URLs, credentials, newlines, or secret prefixes.
//
// Any raw os.Error, host path, whitespace/newline, URL/credential marker, or
// secret prefix is rejected and replaced with fallback.
func safeReason(raw, fallback string) string {
	if raw == "" {
		return fallback
	}
	if isValidStructuredReason(raw) {
		return raw
	}
	if idx := strings.IndexByte(raw, ':'); idx > 0 {
		if containsUnsafeReasonArtifact(raw) {
			return fallback
		}
		prefix := raw[:idx]
		if strings.ContainsRune(prefix, '_') && isPrimaryReasonSegment(prefix) {
			return prefix
		}
	}
	return fallback
}

func isValidStructuredReason(raw string) bool {
	if len(raw) < minSafeReasonLen || len(raw) > maxSafeReasonLen {
		return false
	}
	if containsUnsafeReasonArtifact(raw) {
		return false
	}
	parts := strings.Split(raw, ":")
	if len(parts) > maxSafeReasonSegments {
		return false
	}
	if !isPrimaryReasonSegment(parts[0]) {
		return false
	}
	for _, seg := range parts[1:] {
		if !isParamReasonSegment(seg) {
			return false
		}
	}
	return true
}

func isPrimaryReasonSegment(seg string) bool {
	if len(seg) < minSafeReasonLen || len(seg) > 64 {
		return false
	}
	if seg[0] < 'a' || seg[0] > 'z' {
		return false
	}
	if seg[len(seg)-1] == '_' || strings.Contains(seg, "__") {
		return false
	}
	if hasForbiddenReasonSecretPrefix(seg) {
		return false
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			continue
		}
		return false
	}
	return true
}

func isParamReasonSegment(seg string) bool {
	if len(seg) == 0 || len(seg) > 64 {
		return false
	}
	if !isASCIIAlphaNum(seg[0]) || !isASCIIAlphaNum(seg[len(seg)-1]) {
		return false
	}
	if strings.Contains(seg, "..") || hasForbiddenReasonSecretPrefix(seg) {
		return false
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if isASCIIAlphaNum(c) || c == '_' || c == '-' || c == '.' {
			continue
		}
		return false
	}
	return true
}

func isASCIIAlphaNum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func hasForbiddenReasonSecretPrefix(seg string) bool {
	lower := strings.ToLower(seg)
	for _, prefix := range forbiddenReasonSecretPrefixes {
		if strings.HasPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func containsUnsafeReasonArtifact(raw string) bool {
	if strings.Contains(raw, "://") || strings.ContainsAny(raw, "/\\@\r\n\t") {
		return true
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return true
		}
	}
	lower := strings.ToLower(raw)
	for _, prefix := range forbiddenReasonSecretPrefixes {
		if containsSecretTokenPrefix(lower, prefix) {
			return true
		}
	}
	return false
}

func containsSecretTokenPrefix(lower, prefix string) bool {
	for offset := 0; ; {
		idx := strings.Index(lower[offset:], prefix)
		if idx < 0 {
			return false
		}
		pos := offset + idx
		if pos == 0 || (!isASCIIAlphaNum(lower[pos-1]) && lower[pos-1] != '_' && lower[pos-1] != '-') {
			return true
		}
		offset = pos + 1
	}
}
