package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"inferyard/internal/store"

	"pgregory.net/rapid"
)

// TestPropAggregateDedupUTF8TruncationAndTotalFloor covers INF-696-studio-core-01.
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

		// Stream multi-byte UTF-8 chunks past maxLiveCaseResponseBytes and unseen cases.
		extraCount := rapid.IntRange(1, 4).Draw(rt, "extraCases")
		finishWithContent := rapid.Bool().Draw(rt, "finishWithContent")
		atom := rapid.SampledFrom(utf8Atoms).Draw(rt, "utf8Atom")
		padChunk := strings.Repeat(atom, 4096) // multi-KB UTF-8 chunk

		var dirty map[string]int
		seq := int64(1)
		for idx := 0; idx < len(wantOrder)+extraCount; idx++ {
			cid := fmt.Sprintf("extra-%d", idx)
			if idx < len(wantOrder) {
				cid = wantOrder[idx]
			}
			reqID := fmt.Sprintf("req-%d", idx)
			agg.applyEventMap(seq, "formal", "request_started", object{
				"utc":        "2026-12-20T00:00:00Z",
				"request_id": reqID,
				"data":       map[string]any{"case_id": cid, "plan_index": idx},
			}, &dirty)
			seq++

			if idx == 0 {
				// Push live partial chunks well past maxLiveCaseResponseBytes.
				reps := (maxLiveCaseResponseBytes / len(padChunk)) + 3
				for r := 0; r < reps; r++ {
					agg.applyEventMap(seq, "formal", "content", object{
						"utc":        "2026-12-20T00:00:01Z",
						"request_id": reqID,
						"data":       map[string]any{"text": padChunk},
					}, &dirty)
					seq++
				}
				agg.finalizeEventBatch(dirty)
				dirty = nil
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
			agg.applyEventMap(seq, "formal", "request_finished", object{
				"utc":        "2026-12-20T00:00:02Z",
				"request_id": reqID,
				"data":       finData,
			}, &dirty)
			seq++
		}
		agg.finalizeEventBatch(dirty)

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

func genRFC3339Timestamp(rt *rapid.T, label string) (string, time.Time) {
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

// TestPropAggregateRFC3339SortCanonicalPathAndResumableIsolation covers INF-696-studio-core-02.
func TestPropAggregateRFC3339SortCanonicalPathAndResumableIsolation(t *testing.T) {
	t.Run("rfc3339_total_order", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			sa, ta := genRFC3339Timestamp(rt, "a")
			sb, tb := genRFC3339Timestamp(rt, "b")
			sc, tc := genRFC3339Timestamp(rt, "c")

			if got, want := compareRFC3339(sa, sb), ta.Compare(tb); got != want {
				rt.Fatalf("compareRFC3339(%q, %q) = %d, want %d", sa, sb, got, want)
			}
			// Antisymmetry and reflexivity.
			if compareRFC3339(sa, sa) != 0 {
				rt.Fatalf("compareRFC3339(%q, %q) != 0", sa, sa)
			}
			if compareRFC3339(sa, sb) != -compareRFC3339(sb, sa) {
				rt.Fatalf("compareRFC3339 not antisymmetric for %q vs %q", sa, sb)
			}
			// Transitivity.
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
			numTrials := rapid.IntRange(2, 6).Draw(rt, "numTrials")
			plan := make([]string, numTrials)
			for i := 0; i < numTrials; i++ {
				plan[i] = fmt.Sprintf("trial-%d", i)
			}

			var runs []cachedRunScan
			anomalousTrial := map[string]bool{}
			firstValidResumableRunID := ""

			for ti, tid := range plan {
				isAnomalous := rapid.Bool().Draw(rt, fmt.Sprintf("anom_%d", ti))
				if isAnomalous {
					anomalousTrial[tid] = true
					kind := rapid.SampledFrom(anomalyKinds).Draw(rt, fmt.Sprintf("kind_%d", ti))
					switch kind {
					case "dup_root":
						runs = append(runs,
							cachedRunScan{id: tid + "-r0", trialID: tid, relation: "initial", planTrialIDs: plan, resumableByEvents: true},
							cachedRunScan{id: tid + "-r1", trialID: tid, relation: "initial", planTrialIDs: plan, resumableByEvents: true},
						)
					case "missing_root":
						runs = append(runs,
							cachedRunScan{id: tid + "-r0", trialID: tid, relation: "resume", parentRunID: "ghost", planTrialIDs: plan, resumableByEvents: true},
						)
					case "cycle":
						runs = append(runs,
							cachedRunScan{id: tid + "-r0", trialID: tid, relation: "initial", parentRunID: tid + "-r1", planTrialIDs: plan, resumableByEvents: true},
							cachedRunScan{id: tid + "-r1", trialID: tid, relation: "resume", parentRunID: tid + "-r0", planTrialIDs: plan, resumableByEvents: true},
						)
					case "branch":
						runs = append(runs,
							cachedRunScan{id: tid + "-r0", trialID: tid, relation: "initial", planTrialIDs: plan},
							cachedRunScan{id: tid + "-r1", trialID: tid, relation: "resume", parentRunID: tid + "-r0", planTrialIDs: plan, resumableByEvents: true},
							cachedRunScan{id: tid + "-r2", trialID: tid, relation: "resume", parentRunID: tid + "-r0", planTrialIDs: plan, resumableByEvents: true},
						)
					case "orphan":
						runs = append(runs,
							cachedRunScan{id: tid + "-r0", trialID: tid, relation: "initial", planTrialIDs: plan, resumableByEvents: true},
							cachedRunScan{id: tid + "-r1", trialID: tid, relation: "resume", parentRunID: "detached", planTrialIDs: plan, resumableByEvents: true},
						)
					}
					continue
				}

				chainLen := rapid.IntRange(1, 4).Draw(rt, fmt.Sprintf("chain_%d", ti))
				resumable := rapid.Bool().Draw(rt, fmt.Sprintf("resumable_%d", ti))
				for k := 0; k < chainLen; k++ {
					rel := "resume"
					parent := fmt.Sprintf("%s-r%d", tid, k-1)
					if k == 0 {
						rel = "initial"
						parent = ""
					}
					runID := fmt.Sprintf("%s-r%d", tid, k)
					runs = append(runs, cachedRunScan{
						id:                runID,
						trialID:           tid,
						relation:          rel,
						parentRunID:       parent,
						planTrialIDs:      plan,
						resumableByEvents: resumable && k == chainLen-1,
					})
					if resumable && k == chainLen-1 && firstValidResumableRunID == "" {
						firstValidResumableRunID = runID
					}
				}
			}

			summaries := make([]RunSummary, len(runs))
			for i, r := range runs {
				summaries[i] = RunSummary{RunId: r.id}
			}
			markResumableCached(summaries, runs)

			markedCount := 0
			for i, s := range summaries {
				if anomalousTrial[runs[i].trialID] && s.Resumable {
					rt.Fatalf("anomalous trial %s run %s was marked resumable", runs[i].trialID, s.RunId)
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
		mustMkdir(t, ws, realRoot)
		linkRoot := filepath.Join(ws, "results")
		if err := os.Symlink(realRoot, linkRoot); err != nil {
			t.Fatalf("symlink: %v", err)
		}
		liveDir := filepath.Join(realRoot, "run-live")
		copySealedRunFixture(t, liveDir)

		rapid.Check(t, func(rt *rapid.T) {
			if canonicalRunPathKey("") != "" {
				rt.Fatalf("empty key changed")
			}
			dbKey := "db://run/" + rapid.StringMatching(`[a-z0-9_-]{1,12}`).Draw(rt, "dbID")
			if canonicalRunPathKey(dbKey) != dbKey {
				rt.Fatalf("db key %q mutated", dbKey)
			}
			unclean := filepath.Join(linkRoot, ".", "run-live", "..", "run-live")
			k1 := canonicalRunPathKey(liveDir)
			k2 := canonicalRunPathKey(filepath.Join(linkRoot, "run-live"))
			k3 := canonicalRunPathKey(unclean)
			if k1 != k2 || k2 != k3 {
				rt.Fatalf("canonicalRunPathKey mismatch: %q vs %q vs %q", k1, k2, k3)
			}
		})

		// Verify Service.scan preserves symlinked live DB row and sorts by RFC3339 instant.
		s := newRestartableTestService(t, filepath.Join(base, "settings.json"), filepath.Join(base, "host-state.json"), ws)
		wdb := s.workspaceDBForWrite()
		if wdb == nil {
			t.Fatal("expected workspace.db")
		}
		_, sigs, _, valid := s.lookupCachedRunScan(liveDir, "")
		if !valid {
			t.Fatal("expected valid run fixture sigs")
		}
		ctx := context.Background()
		must(t, wdb.UpsertRun(ctx, store.RunRecord{
			RunID: "live-symlink-run", RunPath: filepath.Join(linkRoot, "run-live"),
			Status: "completed", Sealed: sigs.manifestSig.exists, SourceMTimeNS: runScanSigsMaxMTime(sigs),
			StartedAt: "2026-12-20T05:00:00+04:00", // 01:00Z
		}))
		must(t, wdb.UpsertRun(ctx, store.RunRecord{
			RunID: "db-newer-run", RunPath: "db://newer",
			Status: "completed", Sealed: true, SourceMTimeNS: 0,
			StartedAt: "2026-12-20T02:00:00Z", // 02:00Z > 01:00Z even though "02" < "05"
		}))
		h, apiErr := s.scan(s.userSettings())
		mustAPI(t, apiErr)
		if len(h.StandaloneRuns) != 2 || h.StandaloneRuns[0].RunId != "db-newer-run" || h.StandaloneRuns[1].RunId != "live-symlink-run" {
			t.Fatalf("unexpected scan runs ordering/preservation: %+v", h.StandaloneRuns)
		}
	})
}

// TestPropTruncateUTF8Bytes covers INF-696-studio-core-11.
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

// TestPropAppendResourcesWindowAndAssociativity covers INF-CORE-36786f51-02 and
// the appendResources portion of INF-SUI2-5aac80b1-60.
func TestPropAppendResourcesWindowAndAssociativity(t *testing.T) {
	sources := []ResourceSource{
		{Metric: "system_mem_available", Collector: "c1", Name: "host"},
		{Metric: "service_rss", Collector: "c1", Name: "proc"},
		{Metric: "temperature", Collector: "c1", Name: "gpu0"},
		{Metric: "service_cpu_percent", Collector: "c1", Name: "proc"},
		{Metric: "service_gpu_memory", Collector: "c1", Name: "gpu0"},
	}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(0, 1600).Draw(rt, "streamLen")
		numSrc := rapid.IntRange(1, len(sources)).Draw(rt, "numSrc")
		stream := make([]ResourceSample, n)
		for i := 0; i < n; i++ {
			src := sources[rapid.IntRange(0, numSrc-1).Draw(rt, fmt.Sprintf("s_%d", i))]
			stream[i] = ResourceSample{
				Source:         src,
				Seq:            int64(i + 1),
				ReadStartedNs:  int64(i * 1000),
				ReadFinishedNs: int64(i*1000 + 50),
			}
		}

		// Reference one-shot result.
		oneShot := appendResources(nil, append([]ResourceSample(nil), stream...))
		if len(oneShot) > maxTotalResourceSamples {
			rt.Fatalf("oneShot len %d > %d", len(oneShot), maxTotalResourceSamples)
		}
		counts := map[ResourceSource]int{}
		for i, pt := range oneShot {
			counts[pt.Source]++
			if counts[pt.Source] > resourceWindow {
				rt.Fatalf("source %+v count %d > %d", pt.Source, counts[pt.Source], resourceWindow)
			}
			if i > 0 && oneShot[i-1].Seq >= pt.Seq {
				rt.Fatalf("non-increasing seq %d >= %d", oneShot[i-1].Seq, pt.Seq)
			}
		}

		// Verify most-recent samples kept per source (no skipped newer sample of a kept source).
		keptSeqs := make(map[int64]bool, len(oneShot))
		for _, pt := range oneShot {
			keptSeqs[pt.Seq] = true
		}
		if len(oneShot) > 0 {
			minKeptBySrc := map[ResourceSource]int64{}
			for _, pt := range oneShot {
				if cur, ok := minKeptBySrc[pt.Source]; !ok || pt.Seq < cur {
					minKeptBySrc[pt.Source] = pt.Seq
				}
			}
			for _, pt := range stream {
				if minSeq, ok := minKeptBySrc[pt.Source]; ok && pt.Seq > minSeq && !keptSeqs[pt.Seq] {
					rt.Fatalf("newer sample seq=%d of source %+v dropped while older seq=%d kept", pt.Seq, pt.Source, minSeq)
				}
			}
		}

		// Partition into random chunks and verify strict batch associativity.
		numChunks := rapid.IntRange(1, 6).Draw(rt, "numChunks")
		var chunked []ResourceSample
		pos := 0
		for c := 0; c < numChunks && pos < len(stream); c++ {
			end := len(stream)
			if c < numChunks-1 {
				end = rapid.IntRange(pos, len(stream)).Draw(rt, fmt.Sprintf("split_%d", c))
			}
			chunk := append([]ResourceSample(nil), stream[pos:end]...)
			chunked = appendResources(chunked, chunk)
			pos = end
		}
		if !reflect.DeepEqual(chunked, oneShot) {
			rt.Fatalf("chunked appendResources len=%d differs from oneShot len=%d", len(chunked), len(oneShot))
		}
	})
}

// TestPropCPUTickDiffValidationAndApplyResourceMap covers INF-SUI2-5aac80b1-60.
func TestPropCPUTickDiffValidationAndApplyResourceMap(t *testing.T) {
	idKeys := []string{"collector", "clock_id", "source", "server_pid", "process_start_ticks", "boot_id", "clock_ticks_per_second"}

	rapid.Check(t, func(rt *rapid.T) {
		hz := rapid.SampledFrom([]float64{-1, 0, 100, 1000}).Draw(rt, "hz")
		maxGap := rapid.Int64Range(1000, 10_000_000_000).Draw(rt, "maxGap")
		oldStart := rapid.Int64Range(0, 10_000_000).Draw(rt, "oldStart")
		oldDur := rapid.Int64Range(-10, 5000).Draw(rt, "oldDur")
		oldEnd := oldStart + oldDur
		startDelta := rapid.Int64Range(-50, 2_000_000).Draw(rt, "startDelta")
		start := oldEnd + startDelta
		curDur := rapid.Int64Range(-10, 5000).Draw(rt, "curDur")
		end := start + curDur

		oldVal := float64(rapid.IntRange(0, 10000).Draw(rt, "oldVal"))
		curVal := oldVal + float64(rapid.IntRange(-5, 500).Draw(rt, "valDelta"))
		oldUser := float64(rapid.IntRange(0, 5000).Draw(rt, "oldUser"))
		curUser := oldUser + float64(rapid.IntRange(-2, 300).Draw(rt, "userDelta"))
		oldSys := float64(rapid.IntRange(0, 5000).Draw(rt, "oldSys"))
		curSys := oldSys + float64(rapid.IntRange(-2, 300).Draw(rt, "sysDelta"))

		prevMissing := rapid.Bool().Draw(rt, "prevMissing")
		curMissing := rapid.Bool().Draw(rt, "curMissing")
		mismatchIdx := rapid.IntRange(-1, len(idKeys)-1).Draw(rt, "mismatchIdx")

		prev := object{
			"collector": "procfs", "clock_id": "monotonic", "source": "s0",
			"server_pid": float64(1234), "process_start_ticks": float64(555),
			"boot_id": "boot-1", "clock_ticks_per_second": hz,
			"value": oldVal, "read_started_ns": float64(oldStart), "read_finished_ns": float64(oldEnd),
			"raw_cpu": map[string]any{"user_ticks": oldUser, "system_ticks": oldSys},
		}
		if prevMissing {
			prev["missing_reason"] = "unreadable"
		}
		cur := object{
			"collector": "procfs", "clock_id": "monotonic", "source": "s0",
			"server_pid": float64(1234), "process_start_ticks": float64(555),
			"boot_id": "boot-1", "clock_ticks_per_second": hz,
			"value": curVal, "read_started_ns": float64(start), "read_finished_ns": float64(end),
			"raw_cpu": map[string]any{"user_ticks": curUser, "system_ticks": curSys},
		}
		if curMissing {
			cur["missing_reason"] = "permission_denied"
		}
		if mismatchIdx >= 0 {
			k := idKeys[mismatchIdx]
			if k == "server_pid" || k == "process_start_ticks" || k == "clock_ticks_per_second" {
				cur[k] = float64(99999)
			} else {
				cur[k] = "changed-" + k
			}
		}

		var prevArg object = prev
		if rapid.Bool().Draw(rt, "nilPrev") {
			prevArg = nil
		}

		val, reason := cpuPercent(cur, prevArg, maxGap)

		// Compute exact expected reason according to priority order.
		var wantReason string
		switch {
		case curMissing:
			wantReason = "permission_denied"
		case prevArg == nil || prevMissing:
			wantReason = "baseline_required"
		case mismatchIdx >= 0:
			wantReason = "source_changed"
		case hz <= 0:
			wantReason = "invalid_counter"
		case end < start || oldEnd < oldStart || start < oldEnd:
			wantReason = "overlapping_counter_reads"
		case curVal < oldVal || curUser < oldUser || curSys < oldSys:
			wantReason = "counter_reset"
		default:
			delta := float64(start+end-oldStart-oldEnd) / 2
			if delta <= 0 || delta > float64(maxGap) {
				wantReason = "sampling_gap"
			}
		}

		if wantReason != "" {
			if val != nil || str(reason) != wantReason {
				rt.Fatalf("cpuPercent = (%v, %q), want (nil, %q)", val, str(reason), wantReason)
			}
		} else {
			if reason != nil || val == nil || math.IsNaN(*val) || math.IsInf(*val, 0) || *val < 0 {
				rt.Fatalf("expected valid non-negative cpuPercent, got (%v, %v)", val, reason)
			}
		}

		// applyResourceMap guarantees Value == nil whenever MissingReason != nil.
		agg := newAggregate(nil)
		metric := rapid.SampledFrom([]string{"system_mem_available", "service_rss", "temperature", "service_gpu_memory", "service_cpu_ticks", "unknown_metric"}).Draw(rt, "metric")
		hasReason := rapid.Bool().Draw(rt, "hasReason")
		m := object{
			"metric_name": metric, "capture": "periodic",
			"collector": "c", "source": "s", "clock_id": "m",
			"read_started_ns": int64(100), "read_finished_ns": int64(200),
			"value": float64(42.5),
		}
		if hasReason {
			m["missing_reason"] = "sensor_unavailable"
		}
		pt, ok := agg.applyResourceMap(1, m)
		if metric == "unknown_metric" {
			if ok {
				rt.Fatalf("unknown metric unexpectedly accepted")
			}
			return
		}
		if !ok {
			rt.Fatalf("valid metric %q unexpectedly rejected", metric)
		}
		if pt.MissingReason != nil && pt.Value != nil {
			rt.Fatalf("applyResourceMap returned non-nil Value %v alongside MissingReason %q", *pt.Value, *pt.MissingReason)
		}
	})
}

// TestPropWorkspaceProgressSignatureInvariance covers INF-SBE-c344d12f-01.
func TestPropWorkspaceProgressSignatureInvariance(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := t.TempDir()
		ws := filepath.Join(base, "ws")
		mustMkdir(t, ws)

		s := &Service{}
		u := UserSettings{WorkspaceRoot: ptr(ws)}

		var h1 bytes.Buffer
		appendWorkspaceRootSig(&h1, ws)
		sig1, ok1 := s.workspaceProgressSignature(u)
		if !ok1 {
			rt.Fatalf("workspaceProgressSignature failed on valid workspace")
		}

		// Create, mutate, and delete random non-progress files directly in workspace root,
		// and bump root directory mtime.
		nonProgressNames := []string{
			"workspace.db", "workspace.db-wal", "workspace.db-shm",
			"notes-" + rapid.StringMatching(`[a-z0-9]{2,8}`).Draw(rt, "fname") + ".tmp",
		}
		for _, name := range nonProgressNames {
			p := filepath.Join(ws, name)
			payload := rapid.SliceOfN(rapid.Byte(), 0, 64).Draw(rt, "data_"+name)
			if err := os.WriteFile(p, payload, 0o600); err != nil {
				rt.Fatalf("write %s: %v", name, err)
			}
		}
		shifted := time.Now().Add(time.Duration(rapid.IntRange(10, 3600).Draw(rt, "mtimeShift")) * time.Second)
		if err := os.Chtimes(ws, shifted, shifted); err != nil {
			rt.Fatalf("chtimes ws: %v", err)
		}

		var h2 bytes.Buffer
		appendWorkspaceRootSig(&h2, ws)
		sig2, ok2 := s.workspaceProgressSignature(u)
		if !ok2 {
			rt.Fatalf("workspaceProgressSignature failed after churn")
		}
		if h1.String() != h2.String() {
			rt.Fatalf("appendWorkspaceRootSig changed on root file/mtime churn:\nbefore=%q\nafter=%q", h1.String(), h2.String())
		}
		if sig1 != sig2 {
			rt.Fatalf("workspaceProgressSignature changed on root file/mtime churn: %q vs %q", sig1, sig2)
		}

		// Delete the files and verify signature stays identical.
		for _, name := range nonProgressNames {
			_ = os.Remove(filepath.Join(ws, name))
		}
		sig3, ok3 := s.workspaceProgressSignature(u)
		if !ok3 || sig3 != sig1 {
			rt.Fatalf("workspaceProgressSignature changed after deleting non-progress files: %q vs %q", sig3, sig1)
		}

		// Repointing a symlinked workspace root to a different target dir (even with aligned mtimes)
		// MUST change appendWorkspaceRootSig and workspaceProgressSignature.
		targetA := filepath.Join(base, "target-a")
		targetB := filepath.Join(base, "target-b")
		mustMkdir(t, targetA, targetB)
		aligned := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
		_ = os.Chtimes(targetA, aligned, aligned)
		_ = os.Chtimes(targetB, aligned, aligned)

		linkWS := filepath.Join(base, "ws-link")
		if err := os.Symlink(targetA, linkWS); err != nil {
			rt.Fatalf("symlink targetA: %v", err)
		}
		var lh1 bytes.Buffer
		appendWorkspaceRootSig(&lh1, linkWS)
		uLink := UserSettings{WorkspaceRoot: ptr(linkWS)}
		lsig1, lok1 := s.workspaceProgressSignature(uLink)
		if !lok1 {
			rt.Fatalf("symlink ws sig1 failed")
		}

		_ = os.Remove(linkWS)
		if err := os.Symlink(targetB, linkWS); err != nil {
			rt.Fatalf("symlink targetB: %v", err)
		}
		var lh2 bytes.Buffer
		appendWorkspaceRootSig(&lh2, linkWS)
		lsig2, lok2 := s.workspaceProgressSignature(uLink)
		if !lok2 {
			rt.Fatalf("symlink ws sig2 failed")
		}
		if lh1.String() == lh2.String() || lsig1 == lsig2 {
			rt.Fatalf("repointing symlinked workspace root failed to invalidate signature")
		}

		// Changing mode from dir -> missing -> regular file MUST change appendWorkspaceRootSig.
		modePath := filepath.Join(base, "mode-check")
		var mhMissing, mhFile, mhDir bytes.Buffer
		appendWorkspaceRootSig(&mhMissing, modePath)
		if err := os.WriteFile(modePath, []byte("x"), 0o600); err != nil {
			rt.Fatalf("write mode file: %v", err)
		}
		appendWorkspaceRootSig(&mhFile, modePath)
		_ = os.Remove(modePath)
		mustMkdir(t, modePath)
		appendWorkspaceRootSig(&mhDir, modePath)
		if mhMissing.String() == mhFile.String() || mhFile.String() == mhDir.String() || mhMissing.String() == mhDir.String() {
			rt.Fatalf("appendWorkspaceRootSig did not distinguish missing/file/dir modes")
		}
	})
}

// TestPropReportReferenceResolutionConfinement covers INF-SUI2-a57dcbbd-73.
func TestPropReportReferenceResolutionConfinement(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	reportsRoot := filepath.Join(ws, "reports")
	outsideDir := filepath.Join(base, "outside-secret")
	mustMkdir(t, reportsRoot, outsideDir)

	validReportJSON := makeRemoteReportRaw(t, "run-prop", "Qwen3-8B.gguf", 42.0)
	if err := os.WriteFile(filepath.Join(outsideDir, "studio.json"), validReportJSON, 0o600); err != nil {
		t.Fatalf("write outside studio.json: %v", err)
	}
	// Symlink inside reportsRoot pointing outside reportsRoot.
	escapeLink := filepath.Join(reportsRoot, "escape-link")
	if err := os.Symlink(outsideDir, escapeLink); err != nil {
		t.Fatalf("symlink escape: %v", err)
	}
	// Symlinked studio.json file inside an otherwise regular report dir.
	fileEscapeDir := filepath.Join(reportsRoot, "file-escape")
	mustMkdir(t, fileEscapeDir)
	if err := os.Symlink(filepath.Join(outsideDir, "studio.json"), filepath.Join(fileEscapeDir, "studio.json")); err != nil {
		t.Fatalf("symlink file escape: %v", err)
	}

	s := newRestartableTestService(t, filepath.Join(base, "settings.json"), filepath.Join(base, "host.json"), ws)
	canonReportsRoot, err := canonical(reportsRoot)
	if err != nil {
		t.Fatalf("canonical reportsRoot: %v", err)
	}

	rapid.Check(t, func(rt *rapid.T) {
		reportID := "rep-" + rapid.StringMatching(`[a-z0-9]{3,10}`).Draw(rt, "reportID")
		repDir := filepath.Join(reportsRoot, reportID)
		mustMkdir(t, repDir)
		studioPath := filepath.Join(repDir, "studio.json")
		if err := os.WriteFile(studioPath, validReportJSON, 0o600); err != nil {
			rt.Fatalf("write studio.json: %v", err)
		}

		// Valid relative reference and valid absolute reference inside reportsRoot resolve cleanly.
		relResolved, apiErr := s.resolveReportStudioJSON(reportID)
		if apiErr != nil {
			rt.Fatalf("valid relative report %q rejected: %+v", reportID, apiErr)
		}
		if !isPathUnderDir(relResolved, canonReportsRoot) {
			rt.Fatalf("resolved path %q escaped reportsRoot %q", relResolved, canonReportsRoot)
		}
		absResolved, apiErr := s.resolveReportStudioJSON(repDir)
		if apiErr != nil {
			rt.Fatalf("valid absolute report %q rejected: %+v", repDir, apiErr)
		}
		if absResolved != relResolved {
			rt.Fatalf("relative (%q) != absolute (%q)", relResolved, absResolved)
		}
		idx, apiErr := s.ReportIndex(repDir)
		if apiErr != nil || idx == nil {
			rt.Fatalf("ReportIndex(%q) failed: %+v", repDir, apiErr)
		}

		// Escaping, malformed, backslash, NUL, and symlink-escape references MUST be rejected.
		badRef := rapid.SampledFrom([]string{
			"",
			".",
			"..",
			"../outside-secret",
			reportID + "/../outside-secret",
			reportID + "/./studio.json",
			reportID + "\\studio.json",
			reportID + "\x00",
			"/etc/passwd",
			outsideDir,
			escapeLink,
			"escape-link",
			"file-escape",
			fileEscapeDir,
			filepath.Join(reportsRoot, "..", "outside-secret"),
		}).Draw(rt, "badRef")

		if gotPath, badErr := s.resolveReportStudioJSON(badRef); badErr == nil {
			rt.Fatalf("resolveReportStudioJSON(%q) unexpectedly succeeded with %q", badRef, gotPath)
		}
		if gotPath, badErr := s.ReportFile(badRef); badErr == nil {
			rt.Fatalf("ReportFile(%q) unexpectedly succeeded with %q", badRef, gotPath)
		}
	})
}
