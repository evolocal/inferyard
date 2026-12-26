package redaction

import "testing"

func TestRedactSensitiveTextExtendedCredentialsAndJWT(t *testing.T) {
	jwt := "eyJhbGciOiJIUzI1NiIsInR5cCI6IkpXVCJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.SflKxwRJSMeKKF2QT4fwpMeJf36POk6yJV_adQssw5c"
	plainB64 := "eyJhbGciOiJIUzI1NiJ9"
	twoPart := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0"

	tests := []struct{ name, in, want string }{
		{
			"supabase_publishable_and_secret",
			"pub=sb_publishable_MejSflK2ir3KutLfGXVn1g_JW5yUgsy sec=sb_secret_1234567890ab",
			"pub=*** sec=***",
		},
		{
			"tailscale_auth_key",
			"dial tskey-auth-k123456CNTRL-abcdef1234567890 failed",
			"dial *** failed",
		},
		{
			"aws_access_key",
			"aws=AKIAIOSFODNN7EXAMPLE short=AKIA/1 lower=akiaiosfodnn7example",
			"aws=*** short=AKIA/1 lower=akiaiosfodnn7example",
		},
		{
			"jwt_three_segments_only",
			"tok=" + jwt + " plain=" + plainB64 + " two=" + twoPart,
			"tok=*** plain=" + plainB64 + " two=" + twoPart,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := RedactSensitiveText(tc.in); got != tc.want {
				t.Fatalf("RedactSensitiveText(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestHasCredentialValueAndIsCredentialToken(t *testing.T) {
	jwt := "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.sig12345"
	bad := []string{
		"sk-12345678",
		"hf_abcdef123456",
		"ghp_abcdef123456",
		"github_pat_12345678",
		"sb_publishable_12345678",
		"sb_secret_12345678",
		"tskey-auth-12345678",
		"AKIAIOSFODNN7EXAMPLE",
		jwt,
		"Bearer secret-token",
		"--opt=sb_secret_12345678",
		"--hdr=Bearer mytok",
	}
	for _, v := range bad {
		if !HasCredentialValue(v) {
			t.Errorf("HasCredentialValue(%q) = false, want true", v)
		}
	}

	safe := []string{
		"",
		"   ",
		"/cache/hf_models/llama-server",
		"--model=/cache/hf_models/qwen-sk-test.gguf",
		"eyJhbGciOiJIUzI1NiJ9",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxIn0",
		"AKIA/1",
		"akia1234567890abcdef",
		"--custom-bearer",
	}
	for _, v := range safe {
		if HasCredentialValue(v) {
			t.Errorf("HasCredentialValue(%q) = true, want false", v)
		}
	}
}
