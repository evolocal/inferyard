package main

import "testing"

func TestSafeReasonAllowsMLXComponentReasons(t *testing.T) {
	for _, reason := range []string{"mlx_vlm_required", "tiktoken_required"} {
		if got := safeReason(reason, "preflight_blocked"); got != reason {
			t.Fatalf("safeReason(%q) = %q, want %q", reason, got, reason)
		}
	}
}
