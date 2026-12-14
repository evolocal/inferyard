package core

import (
	"encoding/json"
	"testing"
)

func TestNotificationModeSettingPersistence(t *testing.T) {
	s := testService(t)
	if got := s.NotificationMode(); got != NotificationModeAll {
		t.Fatalf("expected default notification mode %q, got %q", NotificationModeAll, got)
	}
	if got := s.Settings().Effective.NotificationMode; got != NotificationModeAll {
		t.Fatalf("expected effective default notification mode %q, got %q", NotificationModeAll, got)
	}

	rawErrors, _ := json.Marshal(NotificationModeErrors)
	resp, apiErr := s.UpdateSettings(map[string]json.RawMessage{"notification_mode": rawErrors})
	if apiErr != nil {
		t.Fatalf("UpdateSettings(errors_only) failed: %+v", apiErr)
	}
	if resp.Effective.NotificationMode != NotificationModeErrors || s.NotificationMode() != NotificationModeErrors {
		t.Fatalf("expected errors_only persisted, got resp=%q svc=%q", resp.Effective.NotificationMode, s.NotificationMode())
	}

	rawMuted, _ := json.Marshal(NotificationModeMuted)
	resp, apiErr = s.UpdateSettings(map[string]json.RawMessage{"notification_mode": rawMuted})
	if apiErr != nil {
		t.Fatalf("UpdateSettings(muted) failed: %+v", apiErr)
	}
	if resp.Effective.NotificationMode != NotificationModeMuted || s.NotificationMode() != NotificationModeMuted {
		t.Fatalf("expected muted persisted, got resp=%q svc=%q", resp.Effective.NotificationMode, s.NotificationMode())
	}

	rawInvalid, _ := json.Marshal("noisy")
	if _, apiErr = s.UpdateSettings(map[string]json.RawMessage{"notification_mode": rawInvalid}); apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("expected invalid_request for unknown notification mode, got %+v", apiErr)
	}
}

func TestIsEngineDownloadKindCoversAllEngineVariants(t *testing.T) {
	for _, kind := range []string{"engine", "engine_install", "polystrata", ManagedStrataInstallMode, "engine_update"} {
		if !IsEngineDownloadKind(kind) {
			t.Fatalf("expected %q to be classified as an engine download", kind)
		}
	}
	for _, kind := range []string{"", "model", "hf_model"} {
		if IsEngineDownloadKind(kind) {
			t.Fatalf("expected %q not to be classified as an engine download", kind)
		}
	}
}

func TestSweepNotificationLabelHandlesMultiModelCombo(t *testing.T) {
	multiCombo := &SweepRecord{
		Base:  StandaloneStartRequest{Model: "Model-A"},
		Combo: &SweepCombo{Models: []string{"Model-A", "Model-B"}},
	}
	if got := sweepNotificationLabel(multiCombo); got != "" {
		t.Fatalf("expected empty label for multi-model combo sweep, got %q", got)
	}

	singleCombo := &SweepRecord{
		Base:  StandaloneStartRequest{Model: "Model-A"},
		Combo: &SweepCombo{Models: []string{"Model-A"}},
	}
	if got := sweepNotificationLabel(singleCombo); got != "Model-A" {
		t.Fatalf("expected Model-A for single-model combo sweep, got %q", got)
	}

	paramSweep := &SweepRecord{Base: StandaloneStartRequest{Model: "Model-C"}}
	if got := sweepNotificationLabel(paramSweep); got != "Model-C" {
		t.Fatalf("expected Model-C for param sweep, got %q", got)
	}
}
