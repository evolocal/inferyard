package logutil

import "testing"

func TestSanitizeLine(t *testing.T) {
	in := "\x1b[32mGET https://user:secret@example.com/a Bearer abcdef123456 hf_1234567890\x00\x1b[0m"
	got := SanitizeLine(in)
	want := "GET https://[REDACTED]@example.com/a Bearer [REDACTED] [REDACTED]"
	if got != want {
		t.Fatalf("SanitizeLine mismatch:\ngot:  %q\nwant: %q", got, want)
	}
}
