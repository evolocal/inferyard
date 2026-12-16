package core

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/evidence"
)

func writeFinishedRun(t *testing.T, root, reason string) {
	t.Helper()
	dir := filepath.Join(root, reason)
	inputs := `{"schema_version":3,"evidence_layout_version":2,"run_id":"` + reason + `","documents":{` +
		`"run":{"payload":{"run_id":"` + reason + `","kind":"run","diagnostic":false,"relation":"initial"}},` +
		`"selection":{"payload":{"case_ids":["case-0","case-1"]}},` +
		`"bundle":{"payload":{"cases":[{"case_id":"case-0","category":"qa"},{"case_id":"case-1","category":"qa"}]}}}}`
	manifest := `{"schema_version":3,"evidence_layout_version":2,"run_id":"` + reason + `","sealed":true}`
	var events strings.Builder
	seq := 0
	line := func(kind, request, data string) {
		seq++
		fmt.Fprintf(&events, `{"seq":%d,"phase":"formal","utc":"2026-11-17T00:00:%02dZ","request_id":%s,"event_type":%q,"data":{%s}}`+"\n", seq, seq, request, kind, data)
	}
	for i := range 2 {
		req := fmt.Sprintf(`"req-%d"`, i)
		line("request_started", req, fmt.Sprintf(`"case_id":"case-%d"`, i))
		line("request_finished", req, `"execution_state":"completed"`)
		line("score", req, `"category":"qa","quality_state":"pass"`)
	}
	line("run_stopped", "null", fmt.Sprintf(`"reason":%q`, reason))
	for name, body := range map[string]string{"inputs.json": inputs, "manifest.json": manifest, "events.jsonl": events.String()} {
		mustWriteFile(t, filepath.Join(dir, name), []byte(body), 0o600)
	}
}

func TestHistoryTreatsAbnormalStopAfterLastCaseAsIncomplete(t *testing.T) {
	s := testService(t)
	ws, err := canonical(t.TempDir())
	must(t, err)
	root := filepath.Join(ws, "results")
	s.settings.WorkspaceRoot = &ws
	want := map[string]struct{ completeness, status string }{
		"plan_finished":          {"complete", "complete"},
		"adapter_cleanup_failed": {"incomplete", "partial"},
		"sampler_failed":         {"incomplete", "partial"},
		"user_cancelled":         {"incomplete", "cancelled"},
	}
	for reason := range want {
		writeFinishedRun(t, root, reason)
	}
	history, apiErr := s.History()
	mustAPI(t, apiErr)
	if len(history.StandaloneRuns) != len(want) {
		t.Fatalf("history runs = %d, want %d", len(history.StandaloneRuns), len(want))
	}
	for _, run := range history.StandaloneRuns {
		reason := str(run.StopReason)
		v := want[reason]
		if str(run.Completeness) != v.completeness || run.Status != v.status {
			t.Errorf("%s: completeness=%s status=%s, want %s/%s", reason, str(run.Completeness), run.Status, v.completeness, v.status)
		}
		if run.Score == nil || run.Score.Passed != 2 || run.Score.Valid != 2 {
			t.Errorf("%s: score = %+v, want 2 of 2 counted", reason, run.Score)
			continue
		}
		if (run.Score.Rate != nil) != (v.completeness == "complete") {
			t.Errorf("%s: rate = %v, want rate only for complete run", reason, run.Score.Rate)
		}
	}
}

func TestHistoryScansCompressedSealedRuns(t *testing.T) {
	s := testService(t)
	ws, err := canonical(t.TempDir())
	must(t, err)
	root := filepath.Join(ws, "results")
	s.settings.WorkspaceRoot = &ws

	writeFinishedRun(t, root, "plan_finished")
	runDir := filepath.Join(root, "plan_finished")

	// Prime cache on plain events.jsonl first, then compress to events.jsonl.gz and re-scan.
	before, apiErr := s.History()
	mustAPI(t, apiErr)
	if len(before.StandaloneRuns) != 1 || before.StandaloneRuns[0].Status != "complete" {
		t.Fatalf("unexpected pre-compression history: %+v", before.StandaloneRuns)
	}
	if err := evidence.CompressTopLevelJSONL(runDir); err != nil {
		t.Fatalf("CompressTopLevelJSONL: %v", err)
	}
	after, apiErr := s.History()
	mustAPI(t, apiErr)
	if len(after.StandaloneRuns) != 1 {
		t.Fatalf("compressed history runs = %d, want 1", len(after.StandaloneRuns))
	}
	got := after.StandaloneRuns[0]
	if !got.Sealed || got.Status != "complete" || str(got.Completeness) != "complete" || str(got.StopReason) != "plan_finished" {
		t.Fatalf("unexpected compressed run summary: %+v", got)
	}
	if got.Score == nil || got.Score.Passed != 2 || got.Score.Valid != 2 || got.Score.Rate == nil {
		t.Fatalf("unexpected compressed run score: %+v", got.Score)
	}
}
