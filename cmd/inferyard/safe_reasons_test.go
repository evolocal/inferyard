package main

import (
	"strings"
	"testing"
)

func TestSafeReasonAllowsMLXComponentReasons(t *testing.T) {
	for _, reason := range []string{"mlx_vlm_required", "tiktoken_required"} {
		if got := safeReason(reason, "preflight_blocked"); got != reason {
			t.Fatalf("safeReason(%q) = %q, want %q", reason, got, reason)
		}
	}
}

func TestSafeReasonAllowsStructuredMachineCodes(t *testing.T) {
	allowed := []string{
		"mlx_vlm_required",
		"tiktoken_required",
		"interrupted",
		"windows_phase2_live_not_supported",
		"new_internal_reason_without_manual_allowlist",
		"derived_evidence_damaged:summary.json",
		"unsealed_or_missing:environment.cpu.json",
		"missing:failed:2",
		"missing:timeout:14",
		"engine_package_missing:mlx-lm",
		"native_generation_failed:timeout",
		"download_hf_failed",
	}
	for _, reason := range allowed {
		if got := safeReason(reason, "preflight_blocked"); got != reason {
			t.Errorf("safeReason(%q) = %q, want %q", reason, got, reason)
		}
	}
}

func TestSafeReasonStripsBenignColonDiagnosticSuffix(t *testing.T) {
	cases := []struct {
		raw  string
		want string
	}{
		{
			raw:  "local_engine_discovery_failed:context deadline exceeded",
			want: "local_engine_discovery_failed",
		},
		{
			raw:  "lab_contract_http_error: required_lab_observation_unavailable",
			want: "lab_contract_http_error",
		},
	}
	for _, tc := range cases {
		if got := safeReason(tc.raw, "preflight_blocked"); got != tc.want {
			t.Errorf("safeReason(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestSafeReasonRejectsPathsSecretsErrorsAndWhitespace(t *testing.T) {
	rejected := []string{
		"",
		"a",
		"EOF",
		"has spaces here",
		"reason_with\nnewline",
		"reason_with\ttab",
		"reason_with\x00nul",
		"/Users/alice/secret.gguf",
		`C:\Users\alice\model.gguf`,
		"open /Users/alice/model.gguf: no such file or directory",
		`stat C:\Users\alice\key.pem: access denied`,
		"derived_evidence_damaged:../../etc/passwd",
		"derived_evidence_damaged:sub/file.json",
		`derived_evidence_damaged:sub\file.json`,
		"local_engine_discovery_failed:open /Users/alice/secret: permission denied",
		"https://user:pass@example.com/v1",
		"foo_bar:https://example.com/api",
		"foo_bar:alice@internal.host",
		"sk-live-1234567890",
		"hf_abcdef12345678",
		"ghp_abcdef12345678",
		"gho_abcdef12345678",
		"ghu_abcdef12345678",
		"ghs_abcdef12345678",
		"ghr_abcdef12345678",
		"reason_code:sk-live-1234567890",
		"reason_code:hf_abcdef12345678",
		"reason_code:ghp_abcdef12345678",
		"reason_code: leaked token hf_abcdef12345678",
		"json: cannot unmarshal string into Go value",
		"http: server closed",
		"exec: executable file not found",
		"bad__double_underscore",
		"_leading_underscore",
		"trailing_underscore_",
		"a:b:c:d:e",
		strings.Repeat("a", 129),
	}
	for _, raw := range rejected {
		if got := safeReason(raw, "evidence_error"); got != "evidence_error" {
			t.Errorf("safeReason(%q) = %q, want fallback %q", raw, got, "evidence_error")
		}
	}
}
