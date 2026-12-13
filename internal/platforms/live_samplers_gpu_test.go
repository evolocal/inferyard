package platforms

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type recordingSamplerSink struct {
	mu           sync.Mutex
	samples      []map[string]any
	logs         map[string][]map[string]any
	observations map[string]map[string]any
	flushes      int
	clock        func() int64
}

func newRecordingSink(clock func() int64) *recordingSamplerSink {
	if clock == nil {
		clock = defaultMonotonicNS
	}
	return &recordingSamplerSink{
		logs:         map[string][]map[string]any{},
		observations: map[string]map[string]any{},
		clock:        clock,
	}
}

func (r *recordingSamplerSink) RecordSample(row map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.samples = append(r.samples, cloneMap(row))
	return nil
}

func (r *recordingSamplerSink) RecordObservationLog(logName string, row map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.logs[logName] = append(r.logs[logName], cloneMap(row))
	return nil
}

func (r *recordingSamplerSink) RecordObservation(kind, stage string, payload map[string]any) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.observations[kind+":"+stage] = cloneMap(payload)
	return nil
}

func (r *recordingSamplerSink) FlushDue() error {
	r.mu.Lock()
	r.flushes++
	r.mu.Unlock()
	return nil
}

func (r *recordingSamplerSink) ClockNS() int64 { return r.clock() }

func (r *recordingSamplerSink) snapshot() (samples []map[string]any, logs map[string][]map[string]any, obs map[string]map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	samples = append([]map[string]any(nil), r.samples...)
	logs = make(map[string][]map[string]any, len(r.logs))
	for k, v := range r.logs {
		logs[k] = append([]map[string]any(nil), v...)
	}
	obs = make(map[string]map[string]any, len(r.observations))
	for k, v := range r.observations {
		obs[k] = cloneMap(v)
	}
	return samples, logs, obs
}

func waitForCondition(t *testing.T, timeout time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("timed out waiting for condition")
}

func stubEnvSnapshot(platform string) func(context.Context, map[string]any) (map[string]any, error) {
	return func(_ context.Context, consts map[string]any) (map[string]any, error) {
		snap := map[string]any{
			"platform":            platform,
			"kernel":              "6.1.0",
			"architecture":        "x86_64",
			"cpu_model":           "Test CPU",
			"logical_cpus":        8,
			"memory_total_bytes":  int64(16 * GIB),
			"mem_available_bytes": int64(8 * GIB),
			"os_release":          map[string]any{"ID": "linux"},
			"cpu_flags":           []string{"avx2"},
			"page_size_bytes":     int64(4096),
			"gpu":                 map[string]any{"backend": "not_used"},
			"ac_online":           true,
			"swap_pages":          map[string]any{"pswpin": int64(0), "pswpout": int64(0)},
		}
		return ApplyEnvConstants(snap, consts), nil
	}
}

func TestLiveSamplersNvidiaGPUPoller(t *testing.T) {
	pids := map[int]struct{}{100: {}, 200: {}}
	if v, r := ParseNVIDIAComputeApps("100, 2048\n200, 512\n300, 9999\nbad line\n", pids); r != "" || v == nil || *v != 2560*MIB {
		t.Fatalf("ParseNVIDIAComputeApps sum = (%v, %q), want (%d, \"\")", v, r, 2560*MIB)
	}
	if v, r := ParseNVIDIAComputeApps("", map[int]struct{}{100: {}}); r != "" || v == nil || *v != 0 {
		t.Fatalf("ParseNVIDIAComputeApps empty = (%v, %q), want (0, \"\")", v, r)
	}
	if v, r := ParseNVIDIAComputeApps("100, [N/A]\n200, 512\n", pids); v != nil || r != "per_process_memory_unavailable" {
		t.Fatalf("ParseNVIDIAComputeApps [N/A] = (%v, %q)", v, r)
	}
	if v, r := ParseNVIDIAComputeApps("100, [N/A]\n", map[int]struct{}{200: {}}); r != "" || v == nil || *v != 0 {
		t.Fatalf("ParseNVIDIAComputeApps unattributed [N/A] = (%v, %q)", v, r)
	}

	disabled := NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{DisableAuto: true})
	if disabled.Enabled() || len(disabled.Collect(context.Background(), 100, 7, nil, "formal", "req-1")) != 0 {
		t.Fatal("disabled poller should collect nothing")
	}
	disabled.Stop()

	var mu sync.Mutex
	ticksMap := map[int]int64{100: 7, 200: 9}
	ticksFn := func(pid int) (int64, error) {
		mu.Lock()
		defer mu.Unlock()
		if v, ok := ticksMap[pid]; ok {
			return v, nil
		}
		return 0, os.ErrNotExist
	}
	gate := make(chan struct{})
	var clockVal atomic.Int64
	clockVal.Store(1000)
	clk := func() int64 { return clockVal.Add(10) }

	poller := NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{
		Executable:   "nvidia-smi",
		ClockNS:      clk,
		StartTicksFn: ticksFn,
		ChildrenFn:   func(int) ([]int, error) { return nil, nil },
		RunCmd: func(ctx context.Context, _ string, _ []string) (string, int, error) {
			select {
			case <-gate:
				return "100, 1024\n200, 1024\n", 0, nil
			case <-ctx.Done():
				return "", -1, ctx.Err()
			}
		},
	})
	defer poller.Stop()

	workers := []BoundWorker{{PID: 200, StartTicks: 9}}
	if rows := poller.Collect(context.Background(), 100, 7, workers, "formal", "case-1"); len(rows) != 0 {
		t.Fatalf("first tick should not block or emit yet, got %d rows", len(rows))
	}
	if rows := poller.Collect(context.Background(), 100, 7, workers, "formal", "case-1"); len(rows) != 0 {
		t.Fatalf("in-flight tick should not block or emit, got %d rows", len(rows))
	}
	close(gate)
	if !poller.WaitPending(context.Background()) {
		t.Fatal("WaitPending returned false")
	}
	rows := poller.Collect(context.Background(), 100, 7, workers, "formal", "case-2")
	if len(rows) != 1 || rows[0]["value"] != int64(2048*MIB) || rows[0]["request_id"] != "case-1" ||
		rows[0]["server_pid"] != 100 || rows[0]["collector"] != NvidiaGPUMemoryCollector {
		t.Fatalf("unexpected GPU sample: %#v", rows)
	}

	timeoutPoller := NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{
		Executable: "nvidia-smi", Timeout: 25 * time.Millisecond, ClockNS: clk,
		StartTicksFn: ticksFn, ChildrenFn: func(int) ([]int, error) { return nil, nil },
		RunCmd: func(ctx context.Context, _ string, _ []string) (string, int, error) {
			<-ctx.Done()
			return "", -1, ctx.Err()
		},
	})
	if row := timeoutPoller.Read(context.Background(), 100, 7, nil, "formal", ""); row["value"] != nil || row["missing_reason"] != "source_timeout" {
		t.Fatalf("timeout sample = %#v", row)
	}

	failPoller := NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{
		Executable: "nvidia-smi", ClockNS: clk, StartTicksFn: ticksFn,
		ChildrenFn: func(int) ([]int, error) { return nil, nil },
		RunCmd:     func(context.Context, string, []string) (string, int, error) { return "", 9, nil },
	})
	if row := failPoller.Read(context.Background(), 100, 7, nil, "formal", ""); row["value"] != nil || row["missing_reason"] != "source_unavailable" {
		t.Fatalf("fail sample = %#v", row)
	}

	restartPoller := NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{
		Executable: "nvidia-smi", ClockNS: clk, StartTicksFn: ticksFn,
		ChildrenFn: func(int) ([]int, error) { return nil, nil },
		RunCmd: func(context.Context, string, []string) (string, int, error) {
			mu.Lock()
			ticksMap[100] = 8
			mu.Unlock()
			return "100, 1024\n", 0, nil
		},
	})
	if row := restartPoller.Read(context.Background(), 100, 7, nil, "formal", ""); row["value"] != nil || row["missing_reason"] != "source_changed" {
		t.Fatalf("restart sample = %#v", row)
	}
}
