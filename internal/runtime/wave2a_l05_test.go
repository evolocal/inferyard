package runtime

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/evidence"
	"inferyard/internal/reporting"
)

func TestWave2AColdWireLogsDroppedAndInlineL05MatchesOfflineQuantiles(t *testing.T) {
	// 2 formal cases x 12 streaming blocks each => 22 pooled intervals (>=20 so p95 is active!),
	// including a 0ns batched interval, a sub-microsecond 500ns interval, and a >MaxUint32 ns (5s) overflow interval.
	caseDeltas := [][]int64{
		{0, 500, 1_500_000, 3_000_000, 4_500_000, 6_000_000, 7_500_000, 9_000_000, 10_500_000, 12_000_000, 5_000_000_000},
		{2_000_000, 4_000_000, 6_000_000, 8_000_000, 10_000_000, 12_000_000, 14_000_000, 16_000_000, 18_000_000, 20_000_000, 22_000_000},
	}

	var (
		clockMu  sync.Mutex
		curClock int64 = 1_000_000_000
	)
	advance := func(delta int64) {
		clockMu.Lock()
		curClock += delta
		clockMu.Unlock()
	}
	clock := func() int64 {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curClock
	}

	env := setupPrismTestEnv(t, 0)
	var (
		srvMu    sync.Mutex
		caseIdx  int
		inFormal bool
	)
	chunkSeen := make(chan struct{}, 1)

	env.server.onChat = func(w http.ResponseWriter, r *http.Request, body map[string]any) bool {
		msgs, _ := body["messages"].([]any)
		var prompt string
		if len(msgs) > 0 {
			if m, ok := msgs[0].(map[string]any); ok {
				prompt = asString(m["content"])
			}
		}
		if prompt != "计算1+1米" && prompt != "计算2+2米" {
			advance(1_000_000)
			return false
		}
		srvMu.Lock()
		inFormal = true
		cIdx := caseIdx
		caseIdx++
		srvMu.Unlock()
		deltas := caseDeltas[cIdx%len(caseDeltas)]

		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		ansNum := "2"
		if prompt == "计算2+2米" {
			ansNum = "4"
		}
		for i := 0; i <= len(deltas); i++ {
			tok := " "
			if i == len(deltas)-1 {
				tok = ansNum
			} else if i == len(deltas) {
				tok = "米"
			}
			if i > 0 {
				advance(deltas[i-1])
			} else {
				advance(1_000_000)
			}
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n", tok)
			if fl != nil {
				fl.Flush()
			}
			select {
			case <-chunkSeen:
			case <-r.Context().Done():
				return true
			}
		}
		advance(1_000_000)
		_, _ = w.Write([]byte(`data: {"choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"timings":{"cache_n":0,"prompt_n":10,"prompt_ms":5.0,"predicted_n":12,"predicted_ms":100.0},"usage":{"prompt_tokens":10,"completion_tokens":12}}` + "\n\ndata: [DONE]\n\n"))
		if fl != nil {
			fl.Flush()
		}
		srvMu.Lock()
		inFormal = false
		srvMu.Unlock()
		return true
	}

	var (
		liveMu          sync.Mutex
		liveContentCnt  int
		liveContentSeq0 int
	)
	emitter := evidence.NewLiveEventEmitter(func(eventType string, payload map[string]any) {
		if eventType != "trial_event" {
			return
		}
		row, _ := payload["row"].(map[string]any)
		if row == nil || row["event_type"] != "content" {
			return
		}
		liveMu.Lock()
		liveContentCnt++
		if row["seq"] == int64(0) {
			liveContentSeq0++
		}
		liveMu.Unlock()
		srvMu.Lock()
		f := inFormal
		srvMu.Unlock()
		if f {
			select {
			case chunkSeen <- struct{}{}:
			default:
			}
		}
	})

	planDir := writeTestBatchPlanFromEnv(t, env, 1, false)
	state, err := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{
		PlanDir:    planDir,
		OutputRoot: env.outDir,
	})
	if err != nil {
		t.Fatalf("OpenOrCreateBatchStateWithOptions: %v", err)
	}
	trials := asMapSlice(state.Plan["trials"])
	trialID := asString(trials[0]["trial_id"])
	workloadID := asString(trials[0]["workload_id"])
	loaded := state.Workloads[workloadID]

	outcome, err := RunTrial(context.Background(), TrialOptions{
		Plan:       state.Plan,
		TrialID:    trialID,
		Loaded:     loaded,
		OutputRoot: env.outDir,
		LiveEvents: emitter,
		Dependencies: &TrialDependencies{
			Preflight:   env.mockPreflight(),
			Sampler:     mockMemorySampler,
			Environment: mockEnvSnapshot,
			LockPath:    filepath.Join(env.lockDir, "host.lock"),
			StatePath:   filepath.Join(env.lockDir, "host.state.json"),
			ClockNS:     clock,
		},
	})
	if err != nil || outcome.Code != 0 || outcome.Path == "" {
		t.Fatalf("RunTrial failed: err=%v outcome=%+v", err, outcome)
	}

	// 1. Live typewriter preview MUST still have received real-time content deltas (with seq=0).
	liveMu.Lock()
	gotLiveCnt, gotLiveSeq0 := liveContentCnt, liveContentSeq0
	liveMu.Unlock()
	if gotLiveCnt < 24 || gotLiveSeq0 != gotLiveCnt {
		t.Fatalf("expected >=24 live-only content deltas with seq=0, got total=%d seq0=%d", gotLiveCnt, gotLiveSeq0)
	}

	// 2. Cold events.jsonl MUST NOT contain native_wire, lab_wire, block_arrived, content, or reasoning.
	ev, err := evidence.LoadTrialEvidence(outcome.Path, evidence.LoadOptions{})
	if err != nil {
		t.Fatalf("LoadTrialEvidence: %v", err)
	}
	events, _, err := ev.Events()
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	for _, e := range events {
		switch e["event_type"] {
		case "native_wire", "lab_wire", "block_arrived", "content", "reasoning":
			t.Fatalf("cold events.jsonl must not contain %v event: %#v", e["event_type"], e)
		}
	}

	// 3. Full offline verification & Studio report generation must pass.
	td := verifyRunDir(t, outcome.Path, true)

	// 4. Pooled L05 quantiles in TrialData & Studio dashboard MUST match offline algorithm bit-for-bit!
	allOffline := make([]float64, 0, 22)
	for _, ds := range caseDeltas {
		for _, d := range ds {
			allOffline = append(allOffline, float64(d)/1e6)
		}
	}
	slices.Sort(allOffline)
	wantMin := allOffline[0]
	wantP50 := allOffline[int(math.Ceil(float64(len(allOffline))*0.5))-1]
	wantP95 := allOffline[int(math.Ceil(float64(len(allOffline))*0.95))-1]
	wantMax := allOffline[len(allOffline)-1]

	dash := reporting.DashboardView(td.Summary, td.Requests, td.Samples)
	iv, ok := dash["output_block_intervals"].(map[string]any)
	if !ok {
		t.Fatalf("missing output_block_intervals: %#v", dash)
	}
	if iv["interval_count"] != int64(len(allOffline)) && iv["interval_count"] != len(allOffline) {
		t.Fatalf("interval_count = %#v, want %d", iv["interval_count"], len(allOffline))
	}
	if iv["request_count"] != 2 {
		t.Fatalf("request_count = %#v, want 2", iv["request_count"])
	}
	if iv["min"] != wantMin || iv["p50"] != wantP50 || iv["p95"] != wantP95 || iv["max"] != wantMax || iv["p95_reason"] != nil || iv["reason"] != nil {
		t.Fatalf("output_block_intervals mismatch:\n got=%#v\nwant=(min=%v p50=%v p95=%v max=%v)",
			iv, wantMin, wantP50, wantP95, wantMax)
	}

	// Verify arrival_timestamps_batched limitation was preserved for the 0ns interval.
	foundBatched := false
	for _, rawObs := range td.Summary["metric_observations"].([]map[string]any) {
		if rawObs["metric_id"] == "L05" && rawObs["statistic"] == "pooled_min" {
			lims, _ := rawObs["limitations"].([]string)
			if slices.Contains(lims, "arrival_timestamps_batched") {
				foundBatched = true
			}
		}
	}
	if !foundBatched {
		t.Fatal("expected arrival_timestamps_batched limitation on pooled L05 when 0ns interval occurred")
	}

	// Verify per-request L05 also matches offline reference bit-for-bit.
	for i, ds := range caseDeltas {
		ref := make([]float64, len(ds))
		for j, d := range ds {
			ref[j] = float64(d) / 1e6
		}
		wantDist := analysis.Distribution(ref)
		gotL05 := analysis.RequestTiming(td.Requests[i])["L05"].(map[string]any)["distribution"].(map[string]any)
		for _, k := range []string{"sample_count", "min", "p50", "p95", "max", "p95_reason", "p95_exploratory"} {
			if gotL05[k] != wantDist[k] {
				t.Fatalf("req[%d] L05.%s = %#v, want %#v", i, k, gotL05[k], wantDist[k])
			}
		}
	}
}
