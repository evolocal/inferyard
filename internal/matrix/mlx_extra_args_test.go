package matrix

import "testing"

func TestUnsupportedTrialReasonFormalMLXExtraArgs(t *testing.T) {
	allowed := map[string]any{
		"engine_family": "mlx-lm",
		"extra_args":    []string{"--kv-bits", "4", "--prefill-step-size", "2048"},
	}
	if reason := UnsupportedTrialReason(allowed); reason != "" {
		t.Fatalf("UnsupportedTrialReason(valid mlx-lm) = %q, want empty", reason)
	}

	rejected := map[string]any{
		"engine_family": "mlx-lm",
		"extra_args":    []string{"--draft-model", "/tmp/draft"},
	}
	if reason := UnsupportedTrialReason(rejected); reason != "mlx_lm_extra_args_unsupported" {
		t.Fatalf("UnsupportedTrialReason(invalid mlx-lm) = %q, want mlx_lm_extra_args_unsupported", reason)
	}

	omlxRejected := map[string]any{
		"engine_family": "omlx",
		"extra_args":    []string{"--hot-cache-max-size", "8GB"},
	}
	if reason := UnsupportedTrialReason(omlxRejected); reason != "omlx_extra_args_unsupported" {
		t.Fatalf("UnsupportedTrialReason(omlx) = %q, want omlx_extra_args_unsupported", reason)
	}
}
