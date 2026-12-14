package platforms

import (
	"context"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestLiveSamplersResourceSamplerNative(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("native unix resource sampler test runs on darwin/linux")
	}
	selfPID := os.Getpid()
	selfTicks, err := ProcessStartTicks(selfPID)
	if err != nil {
		t.Fatalf("ProcessStartTicks(self): %v", err)
	}
	sink := newRecordingSink(nil)
	sampler := NewResourceSampler(LiveSamplerOptions{
		Sink:              sink,
		ServerPID:         selfPID,
		ProcessStartTicks: selfTicks,
		IntervalMS:        25,
		DisableGPU:        true,
		EnvironmentFn:     stubEnvSnapshot(PlatformName()),
	})
	if err := sampler.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		sampler.SetPhase("baseline")
		time.Sleep(15 * time.Millisecond)
		sampler.SetPhase("formal")
		sampler.OnBoundary("before_request", "live-1", nil)
		sampler.OnBoundary("request_start", "live-1", nil)
		sampler.UpdateWorkers(nil)
		time.Sleep(35 * time.Millisecond)
		sampler.OnBoundary("request_end", "live-1", nil)
		sampler.SetPhase("residual")
		sampler.OnBoundary("idle", "live-1", map[string]any{"idle_cycle_rss": true})
	}()
	wg.Wait()
	if err := sampler.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}

	samples, logs, obs := sink.snapshot()
	if obs["collector:prepare"]["collector"] != ResourceCollectorID("") {
		t.Fatalf("collector = %#v, want %s", obs["collector:prepare"]["collector"], ResourceCollectorID(""))
	}
	if len(logs["external-cpu.jsonl"]) == 0 || len(logs["schedule.jsonl"]) == 0 {
		t.Fatalf("expected external-cpu and schedule rows")
	}
	sawCPU, sawSwapIn, sawSwapOut := false, false, false
	for _, s := range samples {
		rs, _ := strictInt(s["read_started_ns"])
		rf, _ := strictInt(s["read_finished_ns"])
		if rs < 0 || rf < rs {
			t.Fatalf("invalid timestamps on %s: [%d,%d]", s["metric_name"], rs, rf)
		}
		if s["metric_name"] == "service_cpu_ticks" && s["missing_reason"] == nil {
			sawCPU = true
		}
		if s["metric_name"] == "system_swap_in" && s["missing_reason"] == nil {
			sawSwapIn = true
		}
		if s["metric_name"] == "system_swap_out" && s["missing_reason"] == nil {
			sawSwapOut = true
		}
		if s["metric_name"] == "temperature" && rs > 1_000_000_000_000_000 {
			t.Fatalf("sensor timestamp looks unanchored (wall epoch ns): %d", rs)
		}
	}
	if !sawCPU || !sawSwapIn || !sawSwapOut {
		t.Fatalf("expected live cpu/swap readings: cpu=%v swapIn=%v swapOut=%v", sawCPU, sawSwapIn, sawSwapOut)
	}
}

func TestLiveSamplersOverheadModes(t *testing.T) {
	procRoot := makeFakeProcRoot(t, 700, 5555, 1024, 10, 5, []int64{100, 0, 20, 880, 0, 0, 0, 0}, 1, 2, "boot-abba")
	var tick atomic.Int64
	tick.Store(1000)
	clk := func() int64 { return tick.Add(100) }

	// 1. ResourceOffSampler
	offSink := newRecordingSink(clk)
	off := NewResourceOffSampler(LiveSamplerOptions{Sink: offSink, IntervalMS: 10, ProcRoot: procRoot})
	if err := off.Start(context.Background()); err != nil {
		t.Fatalf("ResourceOff Start: %v", err)
	}
	off.OnBoundary("before_request", "r1", nil)
	off.OnBoundary("request_end", "r1", nil)
	time.Sleep(25 * time.Millisecond)
	_ = off.Stop()
	samples, logs, obs := offSink.snapshot()
	if obs["collector:prepare"]["collector"] != "resource_off" || len(samples) != 0 || len(logs) != 0 {
		t.Fatalf("ResourceOff unexpected output: obs=%#v samples=%d logs=%#v", obs, len(samples), logs)
	}

	// 2. EnvironmentOnlySampler
	gpuCalled := false
	fakeGPU := NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{
		Executable: "nvidia-smi",
		RunCmd: func(context.Context, string, []string) (string, int, error) {
			gpuCalled = true
			return "", 0, nil
		},
	})
	defer fakeGPU.Stop()
	envSink := newRecordingSink(nil)
	envOnly := NewEnvironmentOnlySampler(LiveSamplerOptions{
		Sink: envSink, ServerPID: 700, ProcessStartTicks: 5555, IntervalMS: 15,
		ProcRoot: procRoot, EnvironmentFn: stubEnvSnapshot("Linux"), GPUPoller: fakeGPU,
	})
	if err := envOnly.Start(context.Background()); err != nil {
		t.Fatalf("EnvironmentOnly Start: %v", err)
	}
	envOnly.SetPhase("formal")
	envOnly.OnBoundary("before_request", "r2", nil)
	waitForCondition(t, 2*time.Second, func() bool {
		_, l, _ := envSink.snapshot()
		return len(l["external-cpu.jsonl"]) >= 1 && len(l["environment.jsonl"]) >= 1
	})
	envOnly.OnBoundary("request_end", "r2", nil)
	_ = envOnly.Stop()
	samples, logs, obs = envSink.snapshot()
	if obs["collector:prepare"]["collector"] != "environment-only.v1" || len(samples) != 0 || gpuCalled || len(logs["request-environment.jsonl"]) != 2 {
		t.Fatalf("EnvironmentOnly violated off-arm guarantees: obs=%#v samples=%d gpu=%v boundary=%d", obs, len(samples), gpuCalled, len(logs["request-environment.jsonl"]))
	}

	// 3. BoundaryOnlySampler
	bSink := newRecordingSink(nil)
	bOnly := NewBoundaryOnlySampler(LiveSamplerOptions{
		Sink: bSink, ServerPID: 700, ProcessStartTicks: 5555, IntervalMS: 15,
		ProcRoot: procRoot, EnvironmentFn: stubEnvSnapshot("Linux"),
	})
	if err := bOnly.Start(context.Background()); err != nil {
		t.Fatalf("BoundaryOnly Start: %v", err)
	}
	bOnly.SetPhase("formal")
	bOnly.OnBoundary("before_request", "r3", nil)
	bOnly.OnBoundary("request_start", "r3", nil)
	time.Sleep(30 * time.Millisecond)
	bOnly.OnBoundary("request_end", "r3", nil)
	_ = bOnly.Stop()
	samples, logs, obs = bSink.snapshot()
	if obs["collector:prepare"]["collector"] != "boundary-only.v1" || obs["boundary_observer:prepare"] == nil ||
		len(samples) != 0 || len(logs["schedule.jsonl"]) != 0 || len(logs["environment.jsonl"]) != 0 ||
		len(logs["external-cpu.jsonl"]) != 0 || len(logs["request-environment.jsonl"]) != 2 {
		t.Fatalf("BoundaryOnly unexpected output: obs=%#v samples=%d logs=%#v", obs, len(samples), logs)
	}
}
