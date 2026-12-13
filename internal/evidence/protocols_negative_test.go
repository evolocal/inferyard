package evidence

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
)

func TestReduceEventsNegativeStateMachine(t *testing.T) {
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
	startData := func(idx int64, cid string) map[string]any {
		return map[string]any{"case_id": cid, "plan_index": idx, "attempt": int64(1), "body": startBody}
	}
	run := map[string]any{"run_id": "r1", "experiment_id": "exp1", "trial_id": "t1", "kind": "run"}
	sel := map[string]any{"case_ids": []any{"c0", "c1"}, "scorer_sha256": strings.Repeat("a", 64)}
	cases := map[string]map[string]any{
		"c0": {"case_id": "c0", "category": "qa"},
		"c1": {"case_id": "c1", "category": "qa"},
	}
	opts := ReduceOptions{Run: run, Selection: sel, Cases: cases}

	// Overlapping request
	_, err := ReduceEvents([]map[string]any{
		baseEv(1, "formal", "req-1", "request_started", 10, startData(0, "c0")),
		baseEv(2, "formal", "req-2", "request_started", 20, startData(1, "c1")),
	}, opts)
	if !IsEvidenceCode(err, "duplicate_or_overlapping_request") {
		t.Fatalf("overlapping got %v", err)
	}

	// Clock reversal
	_, err = ReduceEvents([]map[string]any{
		baseEv(1, "formal", "req-1", "request_started", 20, startData(0, "c0")),
		baseEv(2, "formal", "req-1", "content", 10, map[string]any{"text": "a"}),
	}, opts)
	if !IsEvidenceCode(err, "invalid_event_clock") {
		t.Fatalf("clock reversal got %v", err)
	}

	// Event after run_stopped
	_, err = ReduceEvents([]map[string]any{
		baseEv(1, "finalizing", "", "run_stopped", 10, map[string]any{"reason": "cancelled"}),
		baseEv(2, "formal", "req-1", "request_started", 20, startData(0, "c0")),
	}, opts)
	if !IsEvidenceCode(err, "event_after_run_stopped") {
		t.Fatalf("event after stop got %v", err)
	}

	// Terminal text differs from content events
	_, err = ReduceEvents([]map[string]any{
		baseEv(1, "formal", "req-1", "request_started", 10, startData(0, "c0")),
		baseEv(2, "formal", "req-1", "content", 12, map[string]any{"text": "hello"}),
		baseEv(3, "formal", "req-1", "finish", 14, map[string]any{"raw_finish_reason": "stop"}),
		baseEv(4, "formal", "req-1", "protocol_end", 15, map[string]any{}),
		baseEv(5, "formal", "req-1", "request_finished", 16, map[string]any{
			"execution_state": "completed", "raw_finish_reason": "stop", "budget_exhausted": false,
			"error_category": nil, "protocol_complete": true,
			"t_send_ns": int64(10), "t_first_content_ns": int64(12), "t_first_answer_ns": int64(12), "t_terminal_ns": int64(16),
			"content": "tampered", "reasoning": "", "completion_tokens": nil, "token_source": nil, "token_scope": nil,
		}),
	}, opts)
	if !IsEvidenceCode(err, "terminal_text_differs_from_events") {
		t.Fatalf("terminal text mismatch got %v", err)
	}

	// Unterminated started request becomes invalid/tool_interrupted
	res, err := ReduceEvents([]map[string]any{
		baseEv(1, "formal", "req-1", "request_started", 10, startData(0, "c0")),
		baseEv(2, "formal", "req-1", "content", 12, map[string]any{"text": "partial"}),
	}, opts)
	if err != nil || res.Requests[0]["execution_state"] != "invalid" || res.Requests[0]["error_category"] != "tool_interrupted" || res.Requests[0]["content"] != "partial" {
		t.Fatalf("interrupted request reduction = %+v, %v", res, err)
	}
}

func TestVerifyReferenceAndUnsealedAndPresentationSeal(t *testing.T) {
	tmp := t.TempDir()
	v2Dir := generateRealV2Run(t, tmp, "ref-neg-v2", false)
	ev, err := LoadTrialEvidence(v2Dir, LoadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := ev.InputDocumentRef("run")
	if err != nil {
		t.Fatal(err)
	}
	// Wrong container filename for member kind
	badContainer := deepCopyMap(ref)
	badContainer["path"] = "events.jsonl"
	if err := VerifyReference(v2Dir, badContainer, ev); !IsEvidenceCode(err, "evidence_reference_member_container_mismatch") {
		t.Fatalf("bad container got %v", err)
	}
	// Wrong member digest
	badMember := deepCopyMap(ref)
	badMember["member"].(map[string]any)["sha256"] = strings.Repeat("f", 64)
	if err := VerifyReference(v2Dir, badMember, ev); !IsEvidenceCode(err, "evidence_reference_member_mismatch") {
		t.Fatalf("bad member got %v", err)
	}
	// Wrong container digest
	badHash := deepCopyMap(ref)
	badHash["sha256"] = strings.Repeat("e", 64)
	if err := VerifyReference(v2Dir, badHash, ev); !IsEvidenceCode(err, "evidence_reference_hash_mismatch") {
		t.Fatalf("bad hash got %v", err)
	}
	// Projection trial rejected by VerifyReference
	evProj, err := LoadTrialEvidence(v2Dir, LoadOptions{Projection: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := VerifyReference(v2Dir, ref, evProj); !IsEvidenceCode(err, "invalid_evidence_reference") {
		t.Fatalf("projection ref got %v", err)
	}

	// Unsealed run rejected when AllowUnsealed=false, accepted when AllowUnsealed=true
	if err := os.Remove(filepath.Join(v2Dir, "manifest.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTrialEvidence(v2Dir, LoadOptions{}); !IsEvidenceCode(err, "manifest_missing_unsealed_run") {
		t.Fatalf("unsealed strict got %v", err)
	}
	evUnsealed, err := LoadTrialEvidence(v2Dir, LoadOptions{AllowUnsealed: true})
	if err != nil || evUnsealed.Sealed() || len(evUnsealed.Limitations()) != 1 || evUnsealed.Limitations()[0] != "manifest_missing_unsealed_run" {
		t.Fatalf("unsealed allowed = sealed=%v lims=%v err=%v", evUnsealed.Sealed(), evUnsealed.Limitations(), err)
	}
	if lims, err := VerifyManifest(v2Dir); err != nil || len(lims) != 1 || lims[0] != "manifest_missing_unsealed_run" {
		t.Fatalf("VerifyManifest unsealed = %v, %v", lims, err)
	}

	// Presentation seal check
	presDir := filepath.Join(tmp, "presentation")
	_ = os.MkdirAll(presDir, 0o700)
	idxBytes := []byte(`{"runs":[]}` + "\n")
	htmlBytes := []byte("<html></html>\n")
	_ = os.WriteFile(filepath.Join(presDir, "index.json"), idxBytes, 0o600)
	_ = os.WriteFile(filepath.Join(presDir, "report.html"), htmlBytes, 0o600)
	seal, _ := canonicaljson.MarshalCompact(map[string]any{
		"definition": presentationSealDef,
		"files":      map[string]any{"index.json": SHA256Bytes(idxBytes), "report.html": SHA256Bytes(htmlBytes)},
	})
	_ = os.WriteFile(filepath.Join(presDir, presentationSealFile), seal, 0o600)
	if err := CheckPresentationSeal(presDir, []string{"index.json", "report.html"}); err != nil {
		t.Fatalf("CheckPresentationSeal valid: %v", err)
	}
	if got, err := LegacyIndexBytes(presDir); err != nil || string(got) != string(idxBytes) {
		t.Fatalf("LegacyIndexBytes = %q, %v", string(got), err)
	}
	_ = os.WriteFile(filepath.Join(presDir, "report.html"), []byte("<html>tampered</html>\n"), 0o600)
	if err := CheckPresentationSeal(presDir, []string{"index.json", "report.html"}); !IsEvidenceCode(err, "presentation_bytes_changed") {
		t.Fatalf("tampered presentation seal got %v", err)
	}
}
