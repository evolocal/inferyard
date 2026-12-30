package core

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"inferyard/internal/store"

	"pgregory.net/rapid"
)

func TestPropAggregateDedupUTF8TruncationAndTotalFloor(t *testing.T) {
	utf8Atoms := []string{"a", "é", "中", "🚀", "🧪", "日本語", "x"}

	rapid.Check(t, func(rt *rapid.T) {
		rawIDs := rapid.SliceOfN(rapid.OneOf(
			rapid.Just[any](""),
			rapid.Just[any](nil),
			rapid.Just[any](42),
			rapid.Just[any](true),
			rapid.Just[any](map[string]any{"k": "v"}),
			rapid.SampledFrom([]any{"case-a", "case-b", "case-c", "case-d"}),
		), 0, 14).Draw(rt, "rawCaseIDs")

		inputsDoc := map[string]any{
			"documents": map[string]any{
				"selection": map[string]any{
					"payload": map[string]any{"case_ids": rawIDs},
				},
			},
		}
		raw, err := json.Marshal(inputsDoc)
		if err != nil {
			rt.Fatalf("marshal inputs: %v", err)
		}

		agg := newAggregate(raw)
		seen := make(map[string]bool, len(agg.Progress.Cases))
		wantOrder := []string{}
		for _, item := range rawIDs {
			s, ok := item.(string)
			if !ok || s == "" || seen[s] {
				continue
			}
			seen[s] = true
			wantOrder = append(wantOrder, s)
		}
		if agg.Progress.Total == nil || *agg.Progress.Total != int64(len(wantOrder)) {
			rt.Fatalf("Total = %v, want %d", agg.Progress.Total, len(wantOrder))
		}
		if len(agg.Progress.Cases) != len(wantOrder) {
			rt.Fatalf("Cases len = %d, want %d", len(agg.Progress.Cases), len(wantOrder))
		}
		for i, wantID := range wantOrder {
			if agg.Progress.Cases[i].CaseId != wantID {
				rt.Fatalf("Cases[%d].CaseId = %q, want %q", i, agg.Progress.Cases[i].CaseId, wantID)
			}
		}

		extraCount := rapid.IntRange(1, 4).Draw(rt, "extraCases")
		finishWithContent := rapid.Bool().Draw(rt, "finishWithContent")
		atom := rapid.SampledFrom(utf8Atoms).Draw(rt, "utf8Atom")
		padChunk := strings.Repeat(atom, 4096)

		type evRec struct {
			seq       int64
			phase     string
			eventType string
			body      object
		}
		seq := int64(1)
		for idx := 0; idx < len(wantOrder)+extraCount; idx++ {
			cid := fmt.Sprintf("extra-%d", idx)
			if idx < len(wantOrder) {
				cid = wantOrder[idx]
			}
			reqID := fmt.Sprintf("req-%d", idx)
			agg.eventMap(seq, "formal", "request_started", object{
				"utc":        "2026-12-20T00:00:00Z",
				"request_id": reqID,
				"data":       map[string]any{"case_id": cid, "plan_index": idx},
			})
			seq++

			if idx == 0 {
				reps := (maxLiveCaseResponseBytes / len(padChunk)) + 3
				batch := make([]evRec, 0, reps)
				for r := 0; r < reps; r++ {
					batch = append(batch, evRec{
						seq:       seq,
						phase:     "formal",
						eventType: "content",
						body: object{
							"utc":        "2026-12-20T00:00:01Z",
							"request_id": reqID,
							"data":       map[string]any{"text": padChunk},
						},
					})
					seq++
				}
				agg.applyBatch(len(batch), func(i int) (int64, string, string, object) {
					return batch[i].seq, batch[i].phase, batch[i].eventType, batch[i].body
				})
				resp := str(agg.Progress.Cases[agg.caseIndex[cid]].Response)
				if !utf8.ValidString(resp) {
					rt.Fatalf("live partial response is invalid UTF-8")
				}
				if len(resp) > maxLiveCaseResponseBytes {
					rt.Fatalf("live partial response len %d > %d", len(resp), maxLiveCaseResponseBytes)
				}
			}

			finData := map[string]any{"execution_state": "completed"}
			if finishWithContent && idx == 0 {
				finData["content"] = strings.Repeat(atom, maxLiveCaseResponseBytes/len(atom)+10)
			}
			agg.eventMap(seq, "formal", "request_finished", object{
				"utc":        "2026-12-20T00:00:02Z",
				"request_id": reqID,
				"data":       finData,
			})
			seq++
		}

		for _, c := range agg.Progress.Cases {
			if c.Response != nil {
				if !utf8.ValidString(*c.Response) {
					rt.Fatalf("case %q final response is invalid UTF-8", c.CaseId)
				}
				if len(*c.Response) > maxLiveCaseResponseBytes {
					rt.Fatalf("case %q final response len %d > %d", c.CaseId, len(*c.Response), maxLiveCaseResponseBytes)
				}
			}
		}
		if agg.Progress.Total != nil && *agg.Progress.Total < agg.Progress.Done {
			rt.Fatalf("Total (%d) < Done (%d)", *agg.Progress.Total, agg.Progress.Done)
		}
	})
}

func propRRGenRFC3339Timestamp(rt *rapid.T, label string) (string, time.Time) {
	sec := rapid.Int64Range(1700000000, 1800000000).Draw(rt, label+"_sec")
	nsec := rapid.OneOf(
		rapid.Just(0),
		rapid.Map(rapid.IntRange(1, 999), func(n int) int { return n * 1_000_000 }),
		rapid.Map(rapid.IntRange(1, 999_999), func(n int) int { return n * 1_000 }),
		rapid.IntRange(1, 999_999_999),
	).Draw(rt, label+"_nsec")
	offsetMin := rapid.IntRange(-12*60, 14*60).Draw(rt, label+"_off")
	loc := time.FixedZone("Z", offsetMin*60)
	if offsetMin == 0 && rapid.Bool().Draw(rt, label+"_utc") {
		loc = time.UTC
	}
	inst := time.Unix(sec, int64(nsec)).In(loc)
	layout := time.RFC3339Nano
	if nsec == 0 && rapid.Bool().Draw(rt, label+"_plain") {
		layout = time.RFC3339
	}
	return inst.Format(layout), inst
}

func propRRWriteRunFixture(t *testing.T, dir, runID, trialID, rel, parentID string, planTrials []string, resumable bool, startedUTC string) {
	t.Helper()
	trials := make([]map[string]any, len(planTrials))
	for i, tid := range planTrials {
		trials[i] = map[string]any{"trial_id": tid}
	}
	caseIDs := []string{}
	if resumable {
		caseIDs = []string{"c1"}
	}
	doc := map[string]any{
		"schema_version":          3,
		"evidence_layout_version": 2,
		"run_id":                  runID,
		"documents": map[string]any{
			"run":       map[string]any{"payload": map[string]any{"trial_id": trialID, "relation": rel, "parent_run_id": parentID}},
			"plan":      map[string]any{"payload": map[string]any{"trials": trials}},
			"selection": map[string]any{"payload": map[string]any{"case_ids": caseIDs}},
			"config":    map[string]any{"payload": map[string]any{}},
			"bundle":    map[string]any{"payload": map[string]any{"bundle_id": "zh-core"}},
		},
	}
	raw, err := json.Marshal(doc)
	must(t, err)
	mustWriteFile(t, filepath.Join(dir, "inputs.json"), raw, 0o600)
	if startedUTC != "" {
		evLine := fmt.Sprintf(`{"seq":1,"phase":"formal","event_type":"run_started","utc":%q,"data":{}}`+"\n", startedUTC)
		mustWriteFile(t, filepath.Join(dir, "events.jsonl"), []byte(evLine), 0o600)
	}
}

func TestPropAggregateRFC3339SortCanonicalPathAndResumableIsolation(t *testing.T) {
	t.Run("rfc3339_total_order", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			sa, ta := propRRGenRFC3339Timestamp(rt, "a")
			sb, tb := propRRGenRFC3339Timestamp(rt, "b")
			sc, tc := propRRGenRFC3339Timestamp(rt, "c")

			if got, want := compareRFC3339(sa, sb), ta.Compare(tb); got != want {
				rt.Fatalf("compareRFC3339(%q, %q) = %d, want %d", sa, sb, got, want)
			}
			if compareRFC3339(sa, sa) != 0 {
				rt.Fatalf("compareRFC3339(%q, %q) != 0", sa, sa)
			}
			if compareRFC3339(sa, sb) != -compareRFC3339(sb, sa) {
				rt.Fatalf("compareRFC3339 not antisymmetric for %q vs %q", sa, sb)
			}
			if compareRFC3339(sa, sb) <= 0 && compareRFC3339(sb, sc) <= 0 {
				if compareRFC3339(sa, sc) > 0 || ta.Compare(tc) > 0 {
					rt.Fatalf("transitivity violated: %q <= %q <= %q", sa, sb, sc)
				}
			}
		})
	})

	t.Run("mark_resumable_isolates_anomalous_trials", func(t *testing.T) {
		anomalyKinds := []string{"dup_root", "missing_root", "cycle", "branch", "orphan"}
		rapid.Check(t, func(rt *rapid.T) {
			ws := t.TempDir()
			batchDir := filepath.Join(ws, "results", "batch-prop")
			runsDir := filepath.Join(batchDir, "runs")
			mustWriteFile(t, filepath.Join(batchDir, "batch.json"), []byte(`{"batch_id":"batch-prop"}`), 0o600)

			numTrials := rapid.IntRange(2, 5).Draw(rt, "numTrials")
			plan := make([]string, numTrials)
			for i := 0; i < numTrials; i++ {
				plan[i] = fmt.Sprintf("trial-%d", i)
			}

			anomalousTrial := map[string]bool{}
			runTrialByID := map[string]string{}
			firstValidResumableRunID := ""

			addRun := func(runID, tid, rel, parent string, resumable bool) {
				runTrialByID[runID] = tid
				propRRWriteRunFixture(t, filepath.Join(runsDir, runID), runID, tid, rel, parent, plan, resumable, "2026-12-20T00:00:00Z")
			}

			for ti, tid := range plan {
				isAnomalous := rapid.Bool().Draw(rt, fmt.Sprintf("anom_%d", ti))
				if isAnomalous {
					anomalousTrial[tid] = true
					kind := rapid.SampledFrom(anomalyKinds).Draw(rt, fmt.Sprintf("kind_%d", ti))
					switch kind {
					case "dup_root":
						addRun(tid+"-r0", tid, "initial", "", true)
						addRun(tid+"-r1", tid, "initial", "", true)
					case "missing_root":
						addRun(tid+"-r0", tid, "resume", "ghost", true)
					case "cycle":
						addRun(tid+"-r0", tid, "initial", tid+"-r1", true)
						addRun(tid+"-r1", tid, "resume", tid+"-r0", true)
					case "branch":
						addRun(tid+"-r0", tid, "initial", "", false)
						addRun(tid+"-r1", tid, "resume", tid+"-r0", true)
						addRun(tid+"-r2", tid, "resume", tid+"-r0", true)
					case "orphan":
						addRun(tid+"-r0", tid, "initial", "", true)
						addRun(tid+"-r1", tid, "resume", "detached", true)
					}
					continue
				}

				chainLen := rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("chain_%d", ti))
				resumable := rapid.Bool().Draw(rt, fmt.Sprintf("resumable_%d", ti))
				isRepeat := ti > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("repeat_%d", ti))
				for k := 0; k < chainLen; k++ {
					rel := "resume"
					parent := fmt.Sprintf("%s-r%d", tid, k-1)
					if k == 0 {
						rel = "initial"
						parent = ""
						if isRepeat {
							rel = "repeat"
							parent = fmt.Sprintf("%s-r0", plan[ti-1])
						}
					}
					runID := fmt.Sprintf("%s-r%d", tid, k)
					addRun(runID, tid, rel, parent, resumable && k == chainLen-1)
					if resumable && k == chainLen-1 && firstValidResumableRunID == "" {
						firstValidResumableRunID = runID
					}
				}
			}

			svc := &Service{hostStatePath: filepath.Join(ws, "host-state.json")}
			h, apiErr := svc.scan(UserSettings{WorkspaceRoot: ptr(ws)})
			if apiErr != nil || len(h.Batches) != 1 {
				rt.Fatalf("scan failed: batches=%d err=%+v", len(h.Batches), apiErr)
			}

			markedCount := 0
			for _, s := range h.Batches[0].Runs {
				if anomalousTrial[runTrialByID[s.RunId]] && s.Resumable {
					rt.Fatalf("anomalous trial %s run %s was marked resumable", runTrialByID[s.RunId], s.RunId)
				}
				if s.Resumable {
					markedCount++
					if s.RunId != firstValidResumableRunID {
						rt.Fatalf("marked resumable run %q, want first valid resumable %q", s.RunId, firstValidResumableRunID)
					}
				}
			}
			wantCount := 0
			if firstValidResumableRunID != "" {
				wantCount = 1
			}
			if markedCount != wantCount {
				rt.Fatalf("marked resumable count = %d, want %d (expected %q)", markedCount, wantCount, firstValidResumableRunID)
			}
		})
	})

	t.Run("canonical_run_path_key_and_scan_symlink_parity", func(t *testing.T) {
		base := t.TempDir()
		realRoot := filepath.Join(base, "real-results")
		ws := filepath.Join(base, "ws")
		must(t, os.MkdirAll(ws, 0o755))
		must(t, os.MkdirAll(realRoot, 0o755))
		linkRoot := filepath.Join(ws, "results")
		requireSymlink(t, realRoot, linkRoot)

		liveDir := filepath.Join(realRoot, "run-live")
		propRRWriteRunFixture(t, liveDir, "live-symlink-run", "t0", "initial", "", []string{"t0"}, false, "2026-12-20T05:00:00+04:00")

		rapid.Check(t, func(rt *rapid.T) {
			if cleanOrCanonical("") != "" {
				rt.Fatalf("empty key changed")
			}
			unclean := filepath.Join(linkRoot, ".", "run-live", "..", "run-live")
			k1 := cleanOrCanonical(liveDir)
			k2 := cleanOrCanonical(filepath.Join(linkRoot, "run-live"))
			k3 := cleanOrCanonical(unclean)
			if k1 != k2 || k2 != k3 {
				rt.Fatalf("cleanOrCanonical mismatch: %q vs %q vs %q", k1, k2, k3)
			}
		})

		s := newTestService(t, ws)
		wdb := s.workspaceDBForWrite()
		if wdb == nil {
			t.Fatal("expected workspace.db")
		}
		ctx := context.Background()
		must(t, wdb.UpsertRun(ctx, store.RunRecord{
			RunID: "db-newer-run", RunPath: "db://newer",
			Status: "completed", Sealed: true, SourceMTimeNS: 0,
			StartedAt: "2026-12-20T02:00:00Z",
		}))
		h, apiErr := s.scan(s.userSettings())
		if apiErr != nil {
			t.Fatalf("scan failed: %+v", apiErr)
		}
		if len(h.StandaloneRuns) != 2 || h.StandaloneRuns[0].RunId != "db-newer-run" || h.StandaloneRuns[1].RunId != "live-symlink-run" {
			t.Fatalf("unexpected scan runs ordering/preservation: %+v", h.StandaloneRuns)
		}
	})
}

func TestPropTruncateUTF8Bytes(t *testing.T) {
	runePool := []string{"a", "Z", " ", "\t", "\n", "é", "Ω", "中", "文", "🚀", "🧪", "𐐷"}
	rapid.Check(t, func(rt *rapid.T) {
		var s string
		if rapid.Bool().Draw(rt, "usePool") {
			parts := rapid.SliceOfN(rapid.SampledFrom(runePool), 0, 40).Draw(rt, "parts")
			s = strings.Join(parts, "")
		} else {
			s = rapid.String().Draw(rt, "raw")
			if !utf8.ValidString(s) {
				s = strings.ToValidUTF8(s, "?")
			}
		}
		maxBytes := rapid.OneOf(
			rapid.IntRange(0, 6),
			rapid.IntRange(7, 64),
		).Draw(rt, "maxBytes")

		out := truncateUTF8Bytes(s, maxBytes)
		if !utf8.ValidString(out) {
			rt.Fatalf("truncateUTF8Bytes(%q, %d) produced invalid UTF-8: %x", s, maxBytes, []byte(out))
		}
		if maxBytes <= 0 || len(s) <= maxBytes {
			if out != s {
				rt.Fatalf("truncateUTF8Bytes(%q, %d) = %q, want unchanged %q", s, maxBytes, out, s)
			}
			return
		}
		if len(out) > maxBytes {
			rt.Fatalf("truncateUTF8Bytes(%q, %d) len = %d > %d", s, maxBytes, len(out), maxBytes)
		}
	})
}
