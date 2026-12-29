package platforms

import (
	"context"
	"encoding/binary"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
)

type fakeSamplerSink struct {
	mu      sync.Mutex
	samples []map[string]any
	logs    map[string][]map[string]any
	obs     map[string]map[string]any
	clock   int64
}

func newFakeSamplerSink() *fakeSamplerSink {
	return &fakeSamplerSink{logs: map[string][]map[string]any{}, obs: map[string]map[string]any{}}
}

func (f *fakeSamplerSink) RecordSample(row map[string]any) error {
	f.mu.Lock()
	f.samples = append(f.samples, row)
	f.mu.Unlock()
	return nil
}
func (f *fakeSamplerSink) RecordObservationLog(name string, row map[string]any) error {
	f.mu.Lock()
	f.logs[name] = append(f.logs[name], row)
	f.mu.Unlock()
	return nil
}
func (f *fakeSamplerSink) RecordObservation(kind, stage string, payload map[string]any) error {
	f.mu.Lock()
	f.obs[kind+":"+stage] = payload
	f.mu.Unlock()
	return nil
}
func (f *fakeSamplerSink) FlushDue() error { return nil }
func (f *fakeSamplerSink) ClockNS() int64 {
	f.mu.Lock()
	f.clock += 1_000_000
	v := f.clock
	f.mu.Unlock()
	return v
}

func writeFakeProcRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	_ = os.MkdirAll(filepath.Join(root, "sys/kernel/random"), 0o755)
	_ = os.WriteFile(filepath.Join(root, "sys/kernel/random/boot_id"), []byte("boot-uuid-1\n"), 0o600)
	_ = os.WriteFile(filepath.Join(root, "meminfo"), []byte("MemTotal: 16777216 kB\nMemAvailable: 8388608 kB\n"), 0o600)
	_ = os.WriteFile(filepath.Join(root, "stat"), []byte("cpu  1000 10 500 5000 100 0 50 0 0 0\n"), 0o600)
	_ = os.WriteFile(filepath.Join(root, "vmstat"), []byte("pswpin 12\npswpout 34\n"), 0o600)
	pdir := filepath.Join(root, "4242")
	_ = os.MkdirAll(pdir, 0o755)
	_ = os.WriteFile(filepath.Join(pdir, "stat"), []byte("4242 (llama-server) S 1 4242 4242 0 -1 0 0 0 0 0 120 30 0 0 20 0 1 0 77777 0 2048\n"), 0o600)
	_ = os.WriteFile(filepath.Join(pdir, "status"), []byte("Name:\tllama-server\nUid:\t1000\t1000\t1000\t1000\nVmRSS:\t65536 kB\n"), 0o600)
	return root
}

func TestLiveSamplerMemoryAndResourceModes(t *testing.T) {
	procRoot := writeFakeProcRoot(t)
	sink := newFakeSamplerSink()
	s := NewResourceSampler(LiveSamplerOptions{
		Sink: sink, ServerPID: 4242, ProcessStartTicks: 77777, IntervalMS: 20,
		ProcRoot: procRoot, DisableGPU: true, DisableSensors: true,
		EnvironmentFn: func(_ context.Context, _ map[string]any) (map[string]any, error) {
			return map[string]any{"platform": "Linux", "ac_online": true, "gpu": "ignored"}, nil
		},
	})
	if err := s.Start(context.Background()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	s.SetPhase("measure", "req-1")
	s.OnBoundary("before_send", "req-1", nil)
	s.OnBoundary("request_end", "req-1", nil)
	s.OnBoundary("idle_cycle_rss", "req-1", nil)
	time.Sleep(45 * time.Millisecond)
	if err := s.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if s.Alive() || sink.obs["collector:prepare"] == nil || sink.obs["observer:prepare"] == nil || sink.obs["boundary_observer:prepare"] == nil {
		t.Fatalf("missing prepare observations or still alive: %+v", sink.obs)
	}
	if len(sink.samples) < 5 || len(sink.logs["request-environment.jsonl"]) < 2 || len(sink.logs["external-cpu.jsonl"]) < 1 {
		t.Fatalf("expected samples/boundary/external-cpu rows, got samples=%d bnd=%d ext=%d",
			len(sink.samples), len(sink.logs["request-environment.jsonl"]), len(sink.logs["external-cpu.jsonl"]))
	}

	mSink := newFakeSamplerSink()
	ms := NewMemorySampler(LiveSamplerOptions{
		Sink: mSink, ServerPID: 4242, ProcessStartTicks: 77777, IntervalMS: 20,
		ProcRoot: procRoot, DisableGPU: true, DisableSensors: true,
		EnvironmentFn: func(_ context.Context, _ map[string]any) (map[string]any, error) {
			return map[string]any{"ok": true}, nil
		},
	})
	if err := ms.Start(context.Background()); err != nil {
		t.Fatalf("memory Start: %v", err)
	}
	time.Sleep(30 * time.Millisecond)
	if err := ms.Stop(); err != nil {
		t.Fatalf("memory Stop: %v", err)
	}
	if len(mSink.obs) != 0 || len(mSink.samples) < 2 {
		t.Fatalf("unexpected memory mode outputs: obs=%d samples=%d", len(mSink.obs), len(mSink.samples))
	}
}

func TestNvidiaGPUMemoryPollerAndParsers(t *testing.T) {
	v, reason := ParseNVIDIAComputeApps("100, 512\n100, 256\n200, 1024\n", map[int]struct{}{100: {}})
	if reason != "" || v == nil || *v != 768*MIB {
		t.Fatalf("ParseNVIDIAComputeApps: v=%v reason=%q", v, reason)
	}
	poller := NewNvidiaGPUMemoryPoller(NvidiaGPUPollerOptions{
		Executable: "/fake/nvidia-smi", DisableNVML: true, MinSubprocessGap: -1,
		StartTicksFn: func(int) (int64, error) { return 55, nil },
		ChildrenFn:   func(int) ([]int, error) { return []int{101}, nil },
		RunCmd: func(_ context.Context, _ string, _ []string) (string, int, error) {
			return "100, 100\n101, 200\n", 0, nil
		},
	})
	row := poller.Read(context.Background(), 100, 55, nil, "measure", "r1")
	if row["missing_reason"] != nil || row["value"] != int64(300*MIB) {
		t.Fatalf("unexpected GPU read row: %+v", row)
	}
}

func TestLiveProcessInspectionAndEnvParsers(t *testing.T) {
	if !listenerAddrMatches(netip.MustParseAddr("0.0.0.0"), netip.MustParseAddr("127.0.0.1")) ||
		listenerAddrMatches(netip.MustParseAddr("127.0.0.2"), netip.MustParseAddr("127.0.0.1")) {
		t.Fatal("listenerAddrMatches failed")
	}
	if v, ok := parseProcEnviron([]byte("A=1\x00B=two\x00"), "B"); !ok || v != "two" {
		t.Fatalf("parseProcEnviron: %q %v", v, ok)
	}
	var raw []byte
	raw = binary.LittleEndian.AppendUint32(raw, 2)
	raw = append(raw, "/bin/app\x00\x00arg0\x00arg1\x00FOO=bar\x00\x00"...)
	if v, ok, err := parseKernProcArgs2Env(raw, "FOO"); err != nil || !ok || v != "bar" {
		t.Fatalf("parseKernProcArgs2Env: v=%q ok=%v err=%v", v, ok, err)
	}
	u16 := utf16.Encode([]rune("KEY=val\x00\x00"))
	if v, ok := parseUTF16EnvBlock(u16, "key"); !ok || v != "val" {
		t.Fatalf("parseUTF16EnvBlock: %q %v", v, ok)
	}

	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" && runtime.GOOS != "windows" {
		return
	}
	snap, err := InspectLiveProcess(os.Getpid())
	if err != nil || snap.PID != os.Getpid() || snap.StartTicks <= 0 || !snap.SameUser || snap.Executable == "" {
		t.Fatalf("InspectLiveProcess(self): snap=%+v err=%v", snap, err)
	}
	if wantPath := os.Getenv("PATH"); wantPath != "" {
		if val, ok, err := ReadProcessEnvVar(os.Getpid(), "PATH"); err != nil || !ok || val != wantPath {
			t.Fatalf("ReadProcessEnvVar(self, PATH): ok=%v err=%v", ok, err)
		}
	}
}

func TestLiveSamplerThrottlesSensorCollectionCadence(t *testing.T) {
	runTicks := func(collectorID string) int {
		procRoot := writeFakeProcRoot(t)
		sink := newFakeSamplerSink()
		var clockNS int64 = 1_000_000_000
		var sensorCalls int
		s := NewResourceSampler(LiveSamplerOptions{
			Sink: sink, ServerPID: 4242, ProcessStartTicks: 77777, IntervalMS: 500,
			ProcRoot: procRoot, DisableGPU: true, DisableSensors: true,
		})
		s.collectorID = collectorID
		s.clock = func() int64 { return clockNS }
		s.hasSensors = true
		s.sensors = samplerSensors{
			collect: func(phase, requestID any) []map[string]any {
				sensorCalls++
				return []map[string]any{{
					"metric_name":      "temperature",
					"source":           "AppleSMC:Tg0a",
					"phase":            phase,
					"value":            45.0,
					"read_started_ns":  clockNS,
					"read_finished_ns": clockNS + 1000,
				}}
			},
		}
		for i := range 12 {
			clockNS = int64(i+1) * 500 * int64(time.Millisecond)
			if err := s.runPeriodicTick(context.Background()); err != nil {
				t.Fatalf("%s runPeriodicTick %d: %v", collectorID, i, err)
			}
		}
		return sensorCalls
	}
	if got := runTicks("macos-resource.v1"); got != 3 {
		t.Fatalf("expected 3 throttled macOS sensor polls across 6s at 2s floor, got %d", got)
	}
	if got := runTicks("linux-resource.v2"); got != 12 {
		t.Fatalf("expected 12 unthrottled Linux sensor polls across 6s at 500ms interval, got %d", got)
	}
}
