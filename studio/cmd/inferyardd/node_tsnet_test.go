package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestNodeJoinTSNetCLIValidation(t *testing.T) {
	t.Run("requires_hub_and_ca_sha256", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := runNodeJoin([]string{"123-456", "--tsnet", "--state-dir", t.TempDir(), "--no-autostart"}, &out, &errBuf)
		if code == 0 {
			t.Fatalf("expected non-zero exit when --hub/--ca-sha256 missing")
		}
		if !strings.Contains(errBuf.String(), "--tsnet") {
			t.Fatalf("unexpected stderr: %q", errBuf.String())
		}
	})

	t.Run("rejects_invalid_control_url", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := runNodeJoin([]string{
			"123-456",
			"--tsnet",
			"--hub", "100.64.0.10:48855",
			"--ca-sha256", strings.Repeat("ab", 32),
			"--tsnet-control-url", "ftp://bad.example",
			"--state-dir", t.TempDir(),
			"--no-autostart",
		}, &out, &errBuf)
		if code == 0 {
			t.Fatalf("expected non-zero exit for invalid --tsnet-control-url")
		}
		if !strings.Contains(strings.ToLower(errBuf.String()), "control url") {
			t.Fatalf("unexpected stderr: %q", errBuf.String())
		}
	})
}
