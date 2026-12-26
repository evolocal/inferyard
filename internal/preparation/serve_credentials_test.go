package preparation

import "testing"

func TestServeParamsCredentialCoverage(t *testing.T) {
	badArgs := [][]string{
		{"--hf_token=abc"},
		{"hf_1234567890abcdef"},
		{"ghp_1234567890abcdef"},
		{"sb_publishable_12345678"},
		{"--opt=sb_secret_12345678"},
		{"tskey-auth-12345678"},
		{"AKIAIOSFODNN7EXAMPLE"},
		{"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0In0.sig12345"},
		{"--hdr=Bearer topsecret"},
	}
	for _, args := range badArgs {
		if _, err := SanitizeExtraArgs(args); err == nil || err.Error() != "engine_credentials_forbidden" {
			t.Fatalf("SanitizeExtraArgs(%v) = %v, want engine_credentials_forbidden", args, err)
		}
		if got := DisplayCommand(append([]string{"llama-server"}, args...)); got != nil {
			t.Fatalf("DisplayCommand(%v) = %v, want nil", args, got)
		}
	}

	if _, err := SanitizeExtraArgs([]string{"--b64", "eyJhbGciOiJIUzI1NiJ9"}); err != nil {
		t.Fatalf("SanitizeExtraArgs rejected plain base64: %v", err)
	}
}
