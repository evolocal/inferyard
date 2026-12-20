package evidence

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
)

type staticSecretRedactor struct{ secret string }

func (r *staticSecretRedactor) ContainsSecret(v any) bool {
	switch x := v.(type) {
	case string:
		return r.secret != "" && strings.Contains(x, r.secret)
	case map[string]any:
		for _, val := range x {
			if r.ContainsSecret(val) {
				return true
			}
		}
	case []any:
		for _, val := range x {
			if r.ContainsSecret(val) {
				return true
			}
		}
	}
	return false
}
func (r *staticSecretRedactor) Changed() bool { return false }

func (r *staticSecretRedactor) HasSecrets() bool { return r.secret != "" }
func (r *staticSecretRedactor) Text(s string) string {
	return strings.ReplaceAll(s, r.secret, "[REDACTED]")
}
func (r *staticSecretRedactor) Clean(v any) any {
	switch x := v.(type) {
	case string:
		return r.Text(x)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = r.Clean(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = r.Clean(val)
		}
		return out
	default:
		return v
	}
}

func TestW4B_LoadTrialEvidenceRejectsManifestIdentityMismatch(t *testing.T) {
	tmp := t.TempDir()
	runDir := generateRealV2Run(t, tmp, "id-mismatch", false)

	manifestPath := filepath.Join(runDir, "manifest.json")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		t.Fatal(err)
	}
	manifest := parsed.(map[string]any)
	manifest["trial_id"] = "tampered-trial"
	updated, err := canonicaljson.MarshalCompact(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manifestPath, updated, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTrialEvidence(runDir, LoadOptions{}); !IsEvidenceCode(err, "manifest_identity_mismatch") {
		t.Fatalf("expected manifest_identity_mismatch, got %v", err)
	}
}

func TestW4B_JournalSealPreservesImmutableKeysDuringRedaction(t *testing.T) {
	tmp := t.TempDir()
	runID := "20261220T000000Z-abcdef0123456789abcdef0123456789"
	redactor := &staticSecretRedactor{secret: "secret-tok"}
	opts := minimalJournalOpts(tmp, runID)
	opts.RunMeta["experiment_id"] = "exp-secret-tok"
	opts.Plan["experiment"] = map[string]any{"experiment_id": "exp-secret-tok"}
	opts.Redactor = redactor
	j, err := OpenTrialJournal(opts)
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	manifest, err := j.Seal(TrialSealOptions{
		EngineObservation: map[string]any{
			"mode":             "native",
			"engine":           "local_openai_v1",
			"generation":       "/v1/chat/completions",
			"endpoints":        map[string]any{},
			"request_id_scope": "client_only",
			"native_cancel":    map[string]any{"value": nil, "missing_reason": "unsupported"},
			"process_evidence": "pid has secret-tok",
			"definition":       "local-engine-observation.v1",
			"family":           "llama-cpp",
		},
	})
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if manifest["experiment_id"] != "exp-secret-tok" {
		t.Fatalf("expected immutable experiment_id preserved, got %v", manifest["experiment_id"])
	}
	obs, _ := manifest["engine_observation"].(map[string]any)
	if obs["process_evidence"] != "pid has [REDACTED]" {
		t.Fatalf("expected engine_observation.process_evidence redacted, got %v", obs["process_evidence"])
	}
}

func TestW4B_ReduceEventsRejectsDuplicateLabUsageAndAllowsMultipleUsage(t *testing.T) {
	baseEv := func(seq int64, phase, reqID, kind string, mono int64, data map[string]any) map[string]any {
		var rid any
		if reqID != "" {
			rid = reqID
		}
		return map[string]any{
			"schema_version": int64(3), "experiment_id": "exp1", "trial_id": "t1", "run_id": "r1",
			"seq": seq, "phase": phase, "request_id": rid, "monotonic_ns": mono,
			"clock_id": "clk1", "utc": "2026-10-12T00:00:00Z", "event_type": kind, "data": data,
		}
	}
	startBody := map[string]any{
		"model": "m", "stream": true,
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
		"generation": map[string]any{"max_tokens": int64(8), "temperature": 0.0},
	}
	startData := map[string]any{"case_id": "c0", "plan_index": int64(0), "attempt": int64(1), "body": startBody}
	opts := ReduceOptions{
		Run:       map[string]any{"run_id": "r1", "experiment_id": "exp1", "trial_id": "t1", "kind": "run"},
		Selection: map[string]any{"case_ids": []any{"c0"}, "scorer_sha256": strings.Repeat("a", 64)},
		Cases:     map[string]map[string]any{"c0": {"case_id": "c0", "category": "qa"}},
	}
	labUsage := map[string]any{
		"prompt_tokens": int64(10), "completion_tokens": int64(5), "cached_tokens": nil, "reasoning_tokens": nil,
		"usage_missing_reasons": map[string]any{
			"prompt_tokens": nil, "completion_tokens": nil, "cached_tokens": "not_reported", "reasoning_tokens": "not_reported",
		},
	}
	_, err := ReduceEvents([]map[string]any{
		baseEv(1, "formal", "req-1", "request_started", 10, startData),
		baseEv(2, "formal", "req-1", "lab_usage", 12, labUsage),
		baseEv(3, "formal", "req-1", "lab_usage", 13, labUsage),
	}, opts)
	if !IsEvidenceCode(err, "duplicate_lab_usage") {
		t.Fatalf("expected duplicate_lab_usage, got %v", err)
	}

	// Multiple usage updates are valid (last-write-wins) and zero content/reasoning events are valid (OS-ops).
	res, err := ReduceEvents([]map[string]any{
		baseEv(1, "formal", "req-1", "request_started", 10, startData),
		baseEv(2, "formal", "req-1", "usage", 11, map[string]any{"completion_tokens": int64(2), "prompt_tokens": int64(10), "source": "endpoint.usage", "scope": "completion_tokens"}),
		baseEv(3, "formal", "req-1", "usage", 12, map[string]any{"completion_tokens": int64(5), "prompt_tokens": int64(10), "source": "endpoint.usage", "scope": "completion_tokens"}),
		baseEv(4, "formal", "req-1", "finish", 14, map[string]any{"raw_finish_reason": "stop"}),
		baseEv(5, "formal", "req-1", "protocol_end", 15, map[string]any{}),
		baseEv(6, "formal", "req-1", "request_finished", 16, map[string]any{
			"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false,
			"error_category": nil, "protocol_complete": true,
			"t_send_ns": int64(10), "t_first_content_ns": nil, "t_first_answer_ns": nil, "t_terminal_ns": int64(16),
			"content": "snapshot", "reasoning": "thoughts",
			"completion_tokens": int64(5), "token_source": "endpoint.usage", "token_scope": "completion_tokens",
		}),
	}, opts)
	if err != nil || len(res.Requests) != 1 || res.Requests[0]["completion_tokens"] != int64(5) {
		t.Fatalf("expected valid last-write-wins usage with no content/reasoning events, got res=%+v err=%v", res, err)
	}
}

func TestW4B_DirtyStateFailsClosedOnFutureSchemaAndPrecedesCancelled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host.json")
	if err := os.WriteFile(path, []byte(`{"schema_version":99,"dirty":true,"run_id":"r1","kind":"run"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := ReadDirtyState(path)
	if err == nil || st != nil {
		t.Fatalf("expected fail-closed error on future schema_version, got st=%+v err=%v", st, err)
	}
	if got := RunStatus(true, "complete", "user_cancelled", true); got != "dirty" {
		t.Fatalf("expected dirty to take precedence over user_cancelled, got %q", got)
	}
	if got := RunStatus(false, "incomplete", "user_cancelled", false); got != "cancelled" {
		t.Fatalf("expected cancelled when clean, got %q", got)
	}
}
