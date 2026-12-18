package remotenode

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core/proctree"
	"inferyard/studio/internal/remote"
)

func TestTransitionManagedRunningEmitsRunningBeforeMemorySampling(t *testing.T) {
	stateDir := t.TempDir()
	pid := int64(os.Getpid())
	ticks, err := proctree.StartTicks(pid)
	if err != nil || ticks <= 0 {
		t.Fatalf("StartTicks(self): ticks=%d err=%v", ticks, err)
	}

	var sampleReads atomic.Int32
	var readGroupCalls atomic.Int32
	store := NewReceiptStore(ReceiptStoreOptions{
		StateDir: stateDir,
		Ops: proctree.Ops{
			ReadTicks: func(p int64) (int64, error) {
				sampleReads.Add(1)
				if p == pid {
					return ticks, nil
				}
				return 0, os.ErrNotExist
			},
			ReadGroup: func(p int64) (int64, error) {
				readGroupCalls.Add(1)
				return p, nil
			},
			Table: func() ([]proctree.Row, error) {
				return []proctree.Row{{PID: pid, Parent: int64(os.Getppid()), Group: pid}}, nil
			},
		},
	})

	type observedEvent struct {
		rec               ServiceRecord
		readsAtEventTime  int32
		settledClosedFlag bool
	}
	var mu sync.Mutex
	var events []observedEvent

	svcDir := filepath.Join(stateDir, servicesDirName, "svc-async-mem")
	if err := os.MkdirAll(svcDir, 0o700); err != nil {
		t.Fatalf("mkdir service dir: %v", err)
	}
	receiptPath := filepath.Join(svcDir, receiptFileName)
	ms := &managedService{
		record: ServiceRecord{
			ServiceID:  "svc-async-mem",
			Status:     "starting",
			State:      "starting",
			PID:        pid,
			StartTicks: ticks,
			Port:       49100,
			Family:     "llama-cpp",
		},
		receiptPath: receiptPath,
		exited:      make(chan struct{}),
		settled:     make(chan struct{}),
	}

	mgr := newServiceManager(stateDir, store, func(frame remote.ControlV2Frame) {
		if frame.Event != remote.EventServiceUpdated {
			return
		}
		var rec ServiceRecord
		if err := json.Unmarshal(frame.Data, &rec); err != nil {
			t.Errorf("unmarshal event: %v", err)
			return
		}
		mu.Lock()
		events = append(events, observedEvent{
			rec:               rec,
			readsAtEventTime:  sampleReads.Load(),
			settledClosedFlag: isClosedChan(ms.settled),
		})
		mu.Unlock()
	})

	if !mgr.transitionManagedRunning(context.Background(), ms, "qwen3-coder") {
		t.Fatal("transitionManagedRunning returned false")
	}

	mu.Lock()
	got := append([]observedEvent(nil), events...)
	mu.Unlock()
	if len(got) < 2 {
		t.Fatalf("expected at least 2 EventServiceUpdated frames (running then memory), got %d: %+v", len(got), got)
	}
	first := got[0]
	if first.rec.Status != "running" || first.rec.State != "running" {
		t.Fatalf("first event must be running, got status=%q state=%q", first.rec.Status, first.rec.State)
	}
	if first.rec.ServedModel != "qwen3-coder" {
		t.Fatalf("first running event must carry ServedModel, got %q", first.rec.ServedModel)
	}
	if first.rec.MemoryBytes != nil {
		t.Fatalf("first running event must not wait for memory sampling, got MemoryBytes=%d", *first.rec.MemoryBytes)
	}
	if first.readsAtEventTime != 0 {
		t.Fatalf("memory sampling started before running event was emitted (reads=%d)", first.readsAtEventTime)
	}
	if !first.settledClosedFlag {
		t.Fatal("expected settled channel to close before emitting running event")
	}

	second := got[1]
	if second.rec.Status != "running" || second.rec.MemoryBytes == nil || *second.rec.MemoryBytes <= 0 {
		t.Fatalf("second event must carry sampled MemoryBytes > 0, got %+v", second.rec)
	}
	if readGroupCalls.Load() == 0 {
		t.Fatal("expected ops.ReadGroup to be used during memory sampling")
	}
}

func TestWaitForServiceReadySkipsUnsupportedHealthAndUsesKeepAlive(t *testing.T) {
	if loopbackProbeTransport.DisableKeepAlives {
		t.Fatal("expected loopbackProbeTransport keep-alives enabled")
	}
	if loopbackProbeTransport.MaxIdleConnsPerHost != 2 {
		t.Fatalf("expected MaxIdleConnsPerHost=2, got %d", loopbackProbeTransport.MaxIdleConnsPerHost)
	}
	if defaultProbeInterval != 75*time.Millisecond {
		t.Fatalf("expected defaultProbeInterval=75ms, got %v", defaultProbeInterval)
	}

	for _, unsupportedCode := range []int{http.StatusNotFound, http.StatusMethodNotAllowed} {
		t.Run(http.StatusText(unsupportedCode), func(t *testing.T) {
			var healthHits atomic.Int32
			var modelsHits atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/health":
					healthHits.Add(1)
					w.WriteHeader(unsupportedCode)
				case "/v1/models":
					n := modelsHits.Add(1)
					if n < 3 {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte(`{"data":[{"id":"fast-model"}]}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			ready, served, reason := waitForServiceReady(
				context.Background(),
				testServerPort(t, srv.URL),
				func() bool { return true },
				2*time.Second,
				defaultProbeInterval,
			)
			if !ready || served != "fast-model" || reason != "" {
				t.Fatalf("waitForServiceReady = (%v, %q, %q), want (true, fast-model, \"\")", ready, served, reason)
			}
			if healthHits.Load() != 1 {
				t.Fatalf("expected /health probed once before skipping, got %d hits", healthHits.Load())
			}
			if modelsHits.Load() != 3 {
				t.Fatalf("expected 3 /v1/models probes, got %d", modelsHits.Load())
			}
		})
	}
}

func TestBuildServiceProcessEnvAppliesFastStartDefaultsWithoutOverriding(t *testing.T) {
	envToMap := func(kvs []string) map[string]string {
		out := make(map[string]string, len(kvs))
		for _, kv := range kvs {
			if k, v, ok := strings.Cut(kv, "="); ok {
				out[k] = v
			}
		}
		return out
	}

	gotDefault := envToMap(buildServiceProcessEnv([]string{"PATH=/usr/bin"}, nil, "llama-cpp"))
	if gotDefault["LLAMA_ARG_FIT"] != "off" {
		t.Fatalf("expected default LLAMA_ARG_FIT=off, got %q", gotDefault["LLAMA_ARG_FIT"])
	}

	gotBaseOverride := envToMap(buildServiceProcessEnv([]string{"PATH=/usr/bin", "LLAMA_ARG_FIT=on"}, nil, "llama-cpp"))
	if gotBaseOverride["LLAMA_ARG_FIT"] != "on" {
		t.Fatalf("expected base env LLAMA_ARG_FIT=on preserved, got %q", gotBaseOverride["LLAMA_ARG_FIT"])
	}

	gotPlanOverride := envToMap(buildServiceProcessEnv(
		[]string{"PATH=/usr/bin"},
		map[string]string{"LLAMA_ARG_FIT": "auto"},
		"llama-cpp",
	))
	if gotPlanOverride["LLAMA_ARG_FIT"] != "auto" {
		t.Fatalf("expected plan env LLAMA_ARG_FIT=auto preserved, got %q", gotPlanOverride["LLAMA_ARG_FIT"])
	}

	gotBlankFilled := envToMap(buildServiceProcessEnv([]string{"LLAMA_ARG_FIT=  "}, nil, "llama-cpp"))
	if gotBlankFilled["LLAMA_ARG_FIT"] != "off" {
		t.Fatalf("expected blank LLAMA_ARG_FIT replaced with off, got %q", gotBlankFilled["LLAMA_ARG_FIT"])
	}

	gotVLLM := envToMap(buildServiceProcessEnv([]string{"HF_HUB_OFFLINE=0"}, nil, "vllm"))
	if gotVLLM["HF_HUB_OFFLINE"] != "0" || gotVLLM["VLLM_NO_USAGE_STATS"] != "1" ||
		gotVLLM["TRANSFORMERS_OFFLINE"] != "1" || gotVLLM["HF_HUB_DISABLE_TELEMETRY"] != "1" {
		t.Fatalf("unexpected vllm env merge: %+v", gotVLLM)
	}
}

func TestWaitTempServiceReadyWakesImmediatelyOnTransition(t *testing.T) {
	stateDir := t.TempDir()
	store := NewReceiptStore(ReceiptStoreOptions{StateDir: stateDir})
	mgr := newServiceManager(stateDir, store, nil)
	ms := &managedService{
		record: ServiceRecord{
			ServiceID: "svc-temp-fast",
			Status:    "starting",
			State:     "starting",
		},
		exited:  make(chan struct{}),
		settled: make(chan struct{}),
	}
	mgr.mu.Lock()
	mgr.managed["svc-temp-fast"] = ms
	mgr.mu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		errCh <- waitTempServiceReady(context.Background(), mgr, "svc-temp-fast", nil)
	}()

	time.Sleep(12 * time.Millisecond)
	transitionedAt := time.Now()
	ms.mu.Lock()
	ms.record.Status, ms.record.State = "running", "running"
	ms.markSettledLocked()
	ms.mu.Unlock()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("waitTempServiceReady: %v", err)
		}
		if lag := time.Since(transitionedAt); lag > 30*time.Millisecond {
			t.Fatalf("expected immediate wake after transition, lag was %v", lag)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for waitTempServiceReady")
	}
}
