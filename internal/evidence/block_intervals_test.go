package evidence

import (
	"math"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestBlockIntervalCollectorExactQuantilesAndOverflow(t *testing.T) {
	c := NewBlockIntervalCollector()
	// 25 blocks => 24 intervals, including 0ns batched gap, sub-microsecond 500ns gap,
	// normal ms gaps, and two > MaxUint32 ns (~4.29s) overflow gaps.
	timestamps := []int64{1_000_000_000}
	deltas := []int64{
		0,             // batched zero
		500,           // sub-microsecond (0.0005ms)
		12_345_678,    // 12.345678ms
		5_000_000_000, // 5000ms (> MaxUint32 ns -> overflow)
		1_200_000,
		2_400_000,
		3_600_000,
		4_800_000,
		6_000_000,
		7_200_000,
		8_400_000,
		9_600_000,
		10_800_000,
		12_000_000,
		13_200_000,
		14_400_000,
		15_600_000,
		16_800_000,
		18_000_000,
		19_200_000,
		20_400_000,
		21_600_000,
		22_800_000,
		6_500_000_123, // 6500.000123ms (> MaxUint32 ns -> overflow)
	}
	cur := timestamps[0]
	for _, d := range deltas {
		cur += d
		timestamps = append(timestamps, cur)
	}
	for _, ts := range timestamps {
		c.Record(ts)
	}
	if c.BlockCount() != len(timestamps) || c.IntervalCount() != len(deltas) {
		t.Fatalf("counts = (%d, %d), want (%d, %d)", c.BlockCount(), c.IntervalCount(), len(timestamps), len(deltas))
	}
	if len(c.overflowNS) != 2 {
		t.Fatalf("overflowNS len = %d, want 2", len(c.overflowNS))
	}

	got := c.RequestSummary()
	if err := validateRequestBlockIntervals(got); err != nil {
		t.Fatalf("validateRequestBlockIntervals failed: %v", err)
	}

	// Reference offline nearest-rank calculation.
	ref := make([]float64, len(deltas))
	for i, d := range deltas {
		ref[i] = float64(d) / 1e6
	}
	slices.Sort(ref)
	wantMin := ref[0]
	wantP50 := ref[int(math.Ceil(float64(len(ref))*0.5))-1]
	wantP95 := ref[int(math.Ceil(float64(len(ref))*0.95))-1]
	wantMax := ref[len(ref)-1]

	if got["count"] != int64(len(deltas)) ||
		got["min_ms"] != wantMin ||
		got["p50_ms"] != wantP50 ||
		got["p95_ms"] != wantP95 ||
		got["max_ms"] != wantMax {
		t.Fatalf("summary mismatch:\n got=%#v\nwant=(count=%d min=%v p50=%v p95=%v max=%v)",
			got, len(deltas), wantMin, wantP50, wantP95, wantMax)
	}

	// Reset must release backing slices.
	c.Reset()
	if c.BlockCount() != 0 || c.IntervalCount() != 0 || c.smallNS != nil || c.overflowNS != nil {
		t.Fatalf("Reset did not clear collector: %#v", c)
	}
}

func TestBlockIntervalCollectorAppendTurnAndPoolMerge(t *testing.T) {
	// Multi-turn episode chaining inserts the cross-turn gap between turn1 last and turn2 first.
	turn1 := NewBlockIntervalCollector()
	turn1.Record(1_000_000)
	turn1.Record(3_000_000) // 2ms
	_ = turn1.RequestSummary()

	turn2 := NewBlockIntervalCollector()
	turn2.Record(10_000_000) // cross-turn gap = 7ms
	turn2.Record(15_000_000) // 5ms
	_ = turn2.RequestSummary()

	episode := NewBlockIntervalCollector()
	episode.AppendTurn(turn1)
	episode.AppendTurn(turn2)
	epSummary := episode.RequestSummary()
	if epSummary["count"] != int64(3) || epSummary["min_ms"] != 2.0 || epSummary["p50_ms"] != 5.0 || epSummary["p95_ms"] != nil || epSummary["max_ms"] != 7.0 {
		t.Fatalf("episode summary = %#v", epSummary)
	}

	// Trial-level pool merges within-request intervals without cross-request gap.
	req2 := NewBlockIntervalCollector()
	req2.Record(100_000_000)
	req2.Record(101_000_000) // 1ms
	pool := NewBlockIntervalCollector()
	pool.MergeIntervals(episode)
	pool.MergeIntervals(req2)
	pooled := pool.PooledSummary(2)
	if err := validateBlockIntervalsSummaryPayload(pooled); err != nil {
		t.Fatalf("validateBlockIntervalsSummaryPayload: %v", err)
	}
	// Pooled intervals: [1, 2, 5, 7] -> min=1, p50=2 (ceil(2)-1=1), max=7, count=4, requests=2
	if pooled["interval_count"] != int64(4) || pooled["request_count"] != int64(2) ||
		pooled["min_ms"] != 1.0 || pooled["p50_ms"] != 2.0 || pooled["p95_ms"] != nil || pooled["max_ms"] != 7.0 {
		t.Fatalf("pooled summary = %#v", pooled)
	}
}

func TestLiveEventEmitterInactiveZeroAlloc(t *testing.T) {
	t.Setenv(StderrEventsEnv, "")
	e := NewLiveEventEmitter(nil)
	if e.Active() {
		t.Fatal("expected inactive emitter when handler=nil and env unset")
	}
	payload := map[string]any{"run_id": "r1", "row": map[string]any{"seq": int64(1), "data": map[string]any{"text": "hi"}}}
	allocs := testing.AllocsPerRun(100, func() {
		e.Emit("trial_event", payload)
	})
	if allocs != 0 {
		t.Fatalf("inactive LiveEventEmitter.Emit allocated %v allocs/op, want 0", allocs)
	}

	// Worker mode with env=1 must also be inactive and zero-alloc.
	t.Setenv(StderrEventsEnv, "1")
	eWorker := NewLiveEventEmitter(nil)
	eWorker.SetWorkerMode(true)
	if eWorker.Active() {
		t.Fatal("expected worker-mode emitter without handler to be inactive")
	}
	allocs = testing.AllocsPerRun(100, func() {
		eWorker.Emit("trial_event", payload)
	})
	if allocs != 0 {
		t.Fatalf("worker-mode LiveEventEmitter.Emit allocated %v allocs/op, want 0", allocs)
	}
}

func TestSealConcurrentCompressionStreamingHashManifest(t *testing.T) {
	tmp := t.TempDir()
	opts := minimalJournalOpts(tmp, "run-concurrent-compress")
	opts.SkipSyncForTesting = true
	j, err := OpenTrialJournal(opts)
	if err != nil {
		t.Fatalf("OpenTrialJournal: %v", err)
	}
	// Populate all core and lazy JSONL logs to exercise multi-worker concurrent compression.
	if err := j.Observe("environment", "start", "", map[string]any{"host": "test"}); err != nil {
		t.Fatal(err)
	}
	if err := j.Observe("block_intervals_summary", "finalizing", "", map[string]any{
		"interval_count": int64(2), "request_count": int64(1),
		"min_ms": 1.5, "p50_ms": 1.5, "p95_ms": nil, "max_ms": 2.5,
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 40; i++ {
		if err := j.AppendMemory(map[string]any{
			"phase": "formal", "request_id": nil,
			"metric_name": "system_mem_available", "value": int64(1024 + i),
			"unit": "bytes", "source": "unit-test",
			"read_started_ns": int64(100 + i*10), "read_finished_ns": int64(105 + i*10),
			"server_pid": nil, "process_start_ticks": nil, "missing_reason": nil,
		}); err != nil {
			t.Fatal(err)
		}
		if err := j.AppendEnvironment(map[string]any{"monotonic_ns": int64(1000 + i), "ok": true}); err != nil {
			t.Fatal(err)
		}
		if err := j.AppendSchedule(map[string]any{"scheduled_ns": int64(i), "actual_ns": int64(i + 1)}); err != nil {
			t.Fatal(err)
		}
		if err := j.AppendExternalCPU(map[string]any{"host_ticks": []int64{int64(i), int64(i + 1), int64(i + 2)}}); err != nil {
			t.Fatal(err)
		}
		if err := j.AppendRequestEnvironment(map[string]any{"idx": i}); err != nil {
			t.Fatal(err)
		}
		if err := j.AppendSafetyCheck(map[string]any{"ok": true, "idx": i}); err != nil {
			t.Fatal(err)
		}
	}
	manifest, err := j.Seal(TrialSealOptions{})
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if lims, err := VerifyManifest(j.Dir()); err != nil || len(lims) != 0 {
		t.Fatalf("VerifyManifest = (%v, %v)", lims, err)
	}
	files := manifest["files"].(map[string]any)
	for _, base := range []string{"events.jsonl.gz", "memory.jsonl.gz", "observations.jsonl.gz", "environment.jsonl.gz", "schedule.jsonl.gz", "external-cpu.jsonl.gz", "request-environment.jsonl.gz", "safety-checks.jsonl.gz", "request-bodies.jsonl.gz"} {
		entry, ok := files[base].(map[string]any)
		if !ok {
			t.Fatalf("missing manifest entry for %s", base)
		}
		gotSHA, gotBytes, err := SHA256File(filepath.Join(j.Dir(), base))
		if err != nil {
			t.Fatalf("SHA256File(%s): %v", base, err)
		}
		if entry["sha256"] != gotSHA || entry["bytes"] != gotBytes {
			t.Fatalf("%s manifest=(%v,%v) disk=(%v,%v)", base, entry["sha256"], entry["bytes"], gotSHA, gotBytes)
		}
		// Uncompressed source must be removed.
		uncomp := filepath.Join(j.Dir(), base[:len(base)-3])
		if _, err := os.Lstat(uncomp); !os.IsNotExist(err) {
			t.Fatalf("uncompressed file still exists: %s", uncomp)
		}
	}
}
