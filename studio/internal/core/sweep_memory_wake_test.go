package core

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type eventDrivenStartSweepTarget struct {
	*fakeSweepTarget
	calls       atomic.Int32
	reclaimed   atomic.Bool
	firstOnce   sync.Once
	onFirstFail func()
}

func (f *eventDrivenStartSweepTarget) StartService(_ context.Context, _ string, req StandaloneStartRequest) (EngineState, []string, *ApiError) {
	f.calls.Add(1)
	if !f.reclaimed.Load() {
		if f.onFirstFail != nil {
			f.firstOnce.Do(f.onFirstFail)
		}
		return EngineState{}, nil, insufficientMemoryErr()
	}
	return EngineState{
		ServiceID:  "svc-sweep",
		State:      "running",
		ModelName:  req.Model,
		EngineName: req.Engine,
		Endpoint:   "http://127.0.0.1:18080",
	}, []string{"llama-server"}, nil
}

func newWakeTestTarget(bus *EventBus, delay time.Duration, eventKind string) (*eventDrivenStartSweepTarget, <-chan struct{}) {
	done := make(chan struct{})
	tgt := &eventDrivenStartSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true}}
	tgt.onFirstFail = func() {
		time.AfterFunc(delay, func() {
			defer close(done)
			tgt.reclaimed.Store(true)
			if bus != nil && eventKind != "" {
				_ = bus.Publish(eventKind, map[string]any{"service_id": "svc-prev", "state": "stopped"})
			}
		})
	}
	return tgt, done
}

func TestSweepStartServiceMemoryWaitWakesOnEngineStateEvent(t *testing.T) {
	s := &Service{Bus: NewEventBus()}
	req := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	tgt, done := newWakeTestTarget(s.Bus, 5*time.Millisecond, "engine.state")
	start := time.Now()
	svc, cmd, err := s.startSweepServiceWithMemoryWait(context.Background(), tgt, "sweep-wake-engine", req)
	elapsed := time.Since(start)
	<-done
	if err != nil || svc.ServiceID != "svc-sweep" || len(cmd) == 0 || tgt.calls.Load() != 2 {
		t.Fatalf("unexpected start result: svc=%+v cmd=%v err=%+v calls=%d", svc, cmd, err, tgt.calls.Load())
	}
	if elapsed >= 100*time.Millisecond {
		t.Fatalf("expected wakeup well below 500ms poll, took %v", elapsed)
	}
}

func TestSweepStartServiceMemoryWaitWakesOnRelevantEventTypes(t *testing.T) {
	kinds := []string{
		"engine.state",
		"services.state",
		"service.exited",
		"services.memory",
		"device.memory",
		"device.updated",
		"node.updated",
		"node.service.updated",
		"node.service.exited",
	}
	req := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	for _, kind := range kinds {
		t.Run(kind, func(t *testing.T) {
			s := &Service{Bus: NewEventBus()}
			tgt, done := newWakeTestTarget(s.Bus, 5*time.Millisecond, kind)
			start := time.Now()
			svc, cmd, err := s.startSweepServiceWithMemoryWait(context.Background(), tgt, "sweep-wake-"+kind, req)
			elapsed := time.Since(start)
			<-done
			if err != nil || svc.ServiceID != "svc-sweep" || len(cmd) == 0 || tgt.calls.Load() != 2 {
				t.Fatalf("event %q: svc=%+v cmd=%v err=%+v calls=%d", kind, svc, cmd, err, tgt.calls.Load())
			}
			if elapsed >= 100*time.Millisecond {
				t.Fatalf("event %q did not wake promptly: took %v", kind, elapsed)
			}
		})
	}
}

func TestSweepStartServiceMemoryWaitIgnoresUnrelatedBusEvents(t *testing.T) {
	origPoll := sweepMemoryReclaimPoll
	sweepMemoryReclaimPoll = 150 * time.Millisecond
	t.Cleanup(func() { sweepMemoryReclaimPoll = origPoll })

	s := &Service{Bus: NewEventBus()}
	req := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	done := make(chan struct{})
	var callsAfterFlood atomic.Int32
	tgt := &eventDrivenStartSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true}}
	tgt.onFirstFail = func() {
		go func() {
			defer close(done)
			unrelated := []string{"chat.updated", "download.progress", "run.progress", "sweep.updated"}
			for i := range 32 {
				time.Sleep(2 * time.Millisecond)
				_ = s.Bus.Publish(unrelated[i%len(unrelated)], map[string]any{"seq": i})
			}
			callsAfterFlood.Store(tgt.calls.Load())
			tgt.reclaimed.Store(true)
		}()
	}

	start := time.Now()
	svc, cmd, err := s.startSweepServiceWithMemoryWait(context.Background(), tgt, "sweep-unrelated", req)
	elapsed := time.Since(start)
	<-done

	if err != nil || svc.ServiceID != "svc-sweep" || len(cmd) == 0 {
		t.Fatalf("expected eventual success on poll timer: svc=%+v cmd=%v err=%+v", svc, cmd, err)
	}
	if callsAfterFlood.Load() != 1 {
		t.Fatalf("unrelated bus events triggered early retries: calls after flood=%d", callsAfterFlood.Load())
	}
	if tgt.calls.Load() != 2 {
		t.Fatalf("expected exactly 2 StartService attempts, got %d", tgt.calls.Load())
	}
	if elapsed < 120*time.Millisecond {
		t.Fatalf("expected wait close to 150ms poll interval despite unrelated events, took %v", elapsed)
	}
}

func TestSweepStartServiceMemoryWaitIgnoresSelfDeviceMemoryDuringStart(t *testing.T) {
	origPoll := sweepMemoryReclaimPoll
	sweepMemoryReclaimPoll = 120 * time.Millisecond
	t.Cleanup(func() { sweepMemoryReclaimPoll = origPoll })

	s := &Service{Bus: NewEventBus()}
	req := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	var calls atomic.Int32
	tgt := &scriptedStartSweepTarget{
		fakeSweepTarget: &fakeSweepTarget{online: true},
		errs:            []*ApiError{insufficientMemoryErr(), nil},
		onStart: func(call int) {
			calls.Store(int32(call))
			if call == 1 {
				_ = s.Bus.Publish("device.memory", map[string]any{"source": "self_refresh"})
			}
		},
	}

	start := time.Now()
	svc, cmd, err := s.startSweepServiceWithMemoryWait(context.Background(), tgt, "sweep-self-devmem", req)
	elapsed := time.Since(start)
	if err != nil || svc.ServiceID != "svc-sweep" || len(cmd) == 0 || calls.Load() != 2 {
		t.Fatalf("unexpected start result: svc=%+v cmd=%v err=%+v calls=%d", svc, cmd, err, calls.Load())
	}
	if elapsed < 90*time.Millisecond {
		t.Fatalf("self-emitted device.memory during StartService must not spin-retry, took %v", elapsed)
	}
}

func TestSweepStartServiceMemoryWaitCatchesConcurrentEngineStateDuringStart(t *testing.T) {
	s := &Service{Bus: NewEventBus()}
	req := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	tgt := &eventDrivenStartSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true}}
	tgt.onFirstFail = func() {
		tgt.reclaimed.Store(true)
		_ = s.Bus.Publish("engine.state", map[string]any{"service_id": "svc-prev", "state": "stopped"})
	}

	start := time.Now()
	svc, cmd, err := s.startSweepServiceWithMemoryWait(context.Background(), tgt, "sweep-during-start", req)
	elapsed := time.Since(start)
	if err != nil || svc.ServiceID != "svc-sweep" || len(cmd) == 0 || tgt.calls.Load() != 2 {
		t.Fatalf("unexpected start result: svc=%+v cmd=%v err=%+v calls=%d", svc, cmd, err, tgt.calls.Load())
	}
	if elapsed >= 100*time.Millisecond {
		t.Fatalf("expected immediate retry when engine.state fired during StartService, took %v", elapsed)
	}
}

func TestSweepStartServiceMemoryWaitWakesOnRingTruncation(t *testing.T) {
	s := &Service{Bus: NewEventBus()}
	req := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	tgt := &eventDrivenStartSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true}}
	tgt.onFirstFail = func() {
		tgt.reclaimed.Store(true)
		for i := range ReplayCapacity + 32 {
			_ = s.Bus.Publish("download.state", map[string]any{"seq": i})
		}
	}

	start := time.Now()
	svc, cmd, err := s.startSweepServiceWithMemoryWait(context.Background(), tgt, "sweep-truncated", req)
	elapsed := time.Since(start)
	if err != nil || svc.ServiceID != "svc-sweep" || len(cmd) == 0 || tgt.calls.Load() != 2 {
		t.Fatalf("unexpected start result: svc=%+v cmd=%v err=%+v calls=%d", svc, cmd, err, tgt.calls.Load())
	}
	if elapsed >= 250*time.Millisecond {
		t.Fatalf("expected wakeup on truncated bus ring below 500ms poll, took %v", elapsed)
	}
}

func TestSweepStartServiceMemoryWaitCancelDuringBusWait(t *testing.T) {
	s := &Service{Bus: NewEventBus()}
	req := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan struct{})
	tgt := &eventDrivenStartSweepTarget{fakeSweepTarget: &fakeSweepTarget{online: true}}
	tgt.onFirstFail = func() {
		go func() {
			defer close(done)
			_ = s.Bus.Publish("chat.updated", map[string]any{"seq": 1})
			time.Sleep(10 * time.Millisecond)
			cancel()
		}()
	}

	start := time.Now()
	_, _, err := s.startSweepServiceWithMemoryWait(ctx, tgt, "sweep-bus-cancel", req)
	elapsed := time.Since(start)
	<-done
	if err == nil || err.Code != "cancelled" || tgt.calls.Load() != 1 {
		t.Fatalf("expected cancelled after 1 attempt: err=%+v calls=%d", err, tgt.calls.Load())
	}
	if elapsed >= 100*time.Millisecond {
		t.Fatalf("expected prompt cancellation during bus wait, took %v", elapsed)
	}
}

func TestSweepStartServiceMemoryWaitNilBusFallback(t *testing.T) {
	origPoll := sweepMemoryReclaimPoll
	sweepMemoryReclaimPoll = 20 * time.Millisecond
	t.Cleanup(func() { sweepMemoryReclaimPoll = origPoll })

	s := &Service{}
	req := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	tgt := &scriptedStartSweepTarget{
		fakeSweepTarget: &fakeSweepTarget{online: true},
		errs:            []*ApiError{insufficientMemoryErr(), nil},
	}

	svc, cmd, err := s.startSweepServiceWithMemoryWait(context.Background(), tgt, "sweep-nil-bus", req)
	if err != nil || svc.ServiceID != "svc-sweep" || len(cmd) == 0 || tgt.calls != 2 {
		t.Fatalf("expected nil-bus fallback to succeed on attempt 2: svc=%+v cmd=%v err=%+v calls=%d", svc, cmd, err, tgt.calls)
	}
}

func BenchmarkSweepMemoryReclaimWakeup(b *testing.B) {
	s := &Service{Bus: NewEventBus()}
	req := StandaloneStartRequest{Model: "m.gguf", Engine: "llama-cpp", ContextSize: 4096}
	ctx := context.Background()
	b.ResetTimer()
	for range b.N {
		tgt, done := newWakeTestTarget(s.Bus, 2*time.Millisecond, "engine.state")
		svc, cmd, err := s.startSweepServiceWithMemoryWait(ctx, tgt, "sweep-bench", req)
		<-done
		if err != nil || svc.ServiceID != "svc-sweep" || len(cmd) == 0 || tgt.calls.Load() != 2 || !tgt.reclaimed.Load() {
			b.Fatalf("unexpected bench result: svc=%+v cmd=%v err=%+v calls=%d reclaimed=%v", svc, cmd, err, tgt.calls.Load(), tgt.reclaimed.Load())
		}
	}
}
