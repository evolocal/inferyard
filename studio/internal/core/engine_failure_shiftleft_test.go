package core

import (
	"path/filepath"
	"testing"

	"inferyard/internal/catalog"
)

func TestClassifyEngineMonitorFailureMapsPortInUseToDedicatedCode(t *testing.T) {
	t.Cleanup(SetTestHostAvailableMemoryBytes(func() (int64, bool) { return int64(8 * catalog.GiB), true }))
	dir := t.TempDir()

	cases := []struct {
		name    string
		logLine string
	}{
		{
			name:    "unix_eaddrinuse",
			logLine: "error: bind failed: address already in use (EADDRINUSE)",
		},
		{
			name:    "windows_wsaeaddrinuse",
			logLine: "Only one usage of each socket address (protocol/network address/port) is normally permitted (WSAEADDRINUSE)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lp := filepath.Join(dir, tc.name+".log")
			mustWriteFile(t, lp, []byte("booting\n"+tc.logLine+"\n"), 0o600)
			apiErr := classifyEngineMonitorFailure(1, "", lp, "", false, false)
			if apiErr == nil {
				t.Fatal("expected non-nil ApiError")
			}
			if apiErr.Code != "engine_port_in_use" {
				t.Fatalf("got apiErr.Code=%q, want %q (details=%+v)", apiErr.Code, "engine_port_in_use", apiErr.Details)
			}
			if apiErr.Details["exit_hint"] != ExitHintPortInUse {
				t.Fatalf("got exit_hint=%v, want %q", apiErr.Details["exit_hint"], ExitHintPortInUse)
			}
		})
	}
}
