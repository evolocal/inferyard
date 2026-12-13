package analysis

import (
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
)

func roundtripStrict(t *testing.T, v any) (any, []byte) {
	t.Helper()
	raw, err := canonicaljson.Marshal(v, canonicaljson.Options{})
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	return parsed, raw
}

func assertCanonicalValid(t *testing.T, label string, val any) {
	t.Helper()
	if _, err := canonicaljson.MarshalCompact(val); err != nil {
		t.Fatalf("%s: canonicaljson.MarshalCompact failed: %v", label, err)
	}
}

func asInt64(v any) int64 {
	n, _ := strictInt(v)
	return n
}

func sampleRun(defVer string) map[string]any {
	return map[string]any{
		"origin":   "measured",
		"run_id":   "run-1",
		"trial_id": "trial-1",
		"definition_versions": map[string]any{
			"measurement": defVer,
			"scoring":     defVer,
			"comparison":  "phase2.v1",
		},
	}
}

func sampleEvidence() []map[string]any {
	return []map[string]any{
		{"path": "events.jsonl", "sha256": strings.Repeat("a", 64)},
	}
}
