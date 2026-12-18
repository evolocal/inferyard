package core

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestPrimaryEngineAndStandaloneServicesCoexistInUnifiedServicesMap(t *testing.T) {
	ws := t.TempDir()
	s := newTestService(t, Options{})

	primaryLog := filepath.Join(ws, "logs", "engine-primary-bench.log")
	standaloneLog := filepath.Join(ws, "logs", "engine-standalone-svc.log")

	primaryEntry := &engineEntry{
		stop:   make(chan struct{}),
		detach: make(chan struct{}),
		done:   make(chan struct{}),
		state: EngineState{
			State:      "running",
			Origin:     EngineOriginBenchmark,
			Candidate:  "bench-cand",
			EngineName: "llama-cpp",
			ModelName:  "qwen-bench",
			Port:       18101,
			Pid:        41001,
			StartTicks: 9001,
			LogPath:    primaryLog,
			StartedAt:  "2026-12-18T10:00:00Z",
		},
	}
	standaloneID := ServiceIDFor("qwen-serve", "llama-cpp")
	standaloneEntry := &engineEntry{
		stop:   make(chan struct{}),
		detach: make(chan struct{}),
		done:   make(chan struct{}),
		state: EngineState{
			ServiceID:  standaloneID,
			State:      "running",
			Origin:     EngineOriginStandalone,
			Candidate:  "serve-cand",
			EngineName: "llama-cpp",
			ModelName:  "qwen-serve",
			Port:       18102,
			Pid:        41002,
			StartTicks: 9002,
			LogPath:    standaloneLog,
			StartedAt:  "2026-12-18T10:01:00Z",
		},
	}

	startFakeMonitor := func(e *engineEntry) (detachedCh chan bool) {
		detachedCh = make(chan bool, 1)
		go func() {
			defer close(e.done)
			select {
			case <-e.stop:
				s.mu.Lock()
				e.state.State = "stopped"
				s.mu.Unlock()
				detachedCh <- false
			case <-e.detach:
				detachedCh <- true
			}
		}()
		return detachedCh
	}
	primaryDetached := startFakeMonitor(primaryEntry)
	standaloneDetached := startFakeMonitor(standaloneEntry)

	s.mu.Lock()
	s.setPrimaryEngineLocked(primaryEntry)
	s.ensureServicesLocked()[standaloneID] = standaloneEntry
	if !s.hasActiveServicesLocked() {
		s.mu.Unlock()
		t.Fatal("hasActiveServicesLocked() = false, want true")
	}
	if len(s.services) != 2 {
		s.mu.Unlock()
		t.Fatalf("len(s.services) = %d, want 2", len(s.services))
	}
	busy := s.sweepBusyServicesLocked()
	s.mu.Unlock()

	if slices.Contains(busy, primaryEngineServiceKey) {
		t.Fatalf("sweepBusyServicesLocked leaked internal primary key: %v", busy)
	}
	if !slices.Contains(busy, standaloneID) || !slices.Contains(busy, serviceLabel(primaryEntry.state)) {
		t.Fatalf("sweepBusyServicesLocked = %v, want both %s and %s", busy, standaloneID, serviceLabel(primaryEntry.state))
	}

	// ManagedServices() must expose the standalone service and NEVER leak the primary benchmark engine.
	managed := s.ManagedServices()
	if len(managed) != 1 || managed[0].ServiceID != standaloneID {
		t.Fatalf("ManagedServices() = %+v, want only standalone %q", managed, standaloneID)
	}
	if _, ok := s.ManagedService(primaryEngineServiceKey); ok {
		t.Fatal("ManagedService(primaryEngineServiceKey) must return false")
	}
	if _, apiErr := s.StopManagedService(primaryEngineServiceKey); apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatalf("StopManagedService(primaryEngineServiceKey) = %+v, want invalid_request", apiErr)
	}

	// Engine() must preserve primary-first precedence with empty ServiceID externally.
	eng := s.Engine()
	if eng.Candidate != "bench-cand" || eng.ServiceID != "" || eng.State != "running" {
		t.Fatalf("Engine() = %+v, want running primary bench-cand with empty ServiceID", eng)
	}

	// activeEngineLogPaths must cover both entries uniformly in a single pass.
	activeLogs := s.activeEngineLogPaths("")
	if len(activeLogs) != 2 {
		t.Fatalf("activeEngineLogPaths = %v, want 2 entries", activeLogs)
	}

	// StopEngine() must stop the primary benchmark engine first while keeping the standalone service running.
	stoppedPrimary, apiErr := s.StopEngine()
	if apiErr != nil || stoppedPrimary.Candidate != "bench-cand" || stoppedPrimary.State != "stopping" {
		t.Fatalf("StopEngine() = (%+v, %+v), want stopping primary bench-cand", stoppedPrimary, apiErr)
	}
	select {
	case wasDetached := <-primaryDetached:
		if wasDetached {
			t.Fatal("primary benchmark engine should have been stopped, not detached")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for primary engine stop")
	}
	<-primaryEntry.done

	// Standalone service must still be active and reported by hasActiveServicesLocked and ManagedServices.
	s.mu.Lock()
	stillActive := s.hasActiveServicesLocked()
	s.mu.Unlock()
	if !stillActive {
		t.Fatal("hasActiveServicesLocked() = false while standalone service still running")
	}
	if got := s.ManagedServices(); len(got) != 1 || got[0].ServiceID != standaloneID || got[0].State != "running" {
		t.Fatalf("standalone service disturbed after StopEngine: %+v", got)
	}

	// Re-arm a fresh primary benchmark engine to verify Shutdown covers both entries uniformly.
	primaryEntry2 := &engineEntry{
		stop:   make(chan struct{}),
		detach: make(chan struct{}),
		done:   make(chan struct{}),
		state: EngineState{
			State:     "running",
			Origin:    EngineOriginBenchmark,
			Candidate: "bench-cand-2",
		},
	}
	primary2Detached := startFakeMonitor(primaryEntry2)
	s.mu.Lock()
	s.setPrimaryEngineLocked(primaryEntry2)
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.ShutdownWithOptions(ctx, true); err != nil {
		t.Fatalf("ShutdownWithOptions(stopServices=true): %v", err)
	}
	if wasDetached := <-primary2Detached; wasDetached {
		t.Fatal("primary benchmark engine should be stopped on shutdown")
	}
	if wasDetached := <-standaloneDetached; wasDetached {
		t.Fatal("standalone service should be stopped on ShutdownWithOptions(stopServices=true)")
	}
	s.mu.Lock()
	anyActiveAfterShutdown := s.hasActiveServicesLocked()
	s.mu.Unlock()
	if anyActiveAfterShutdown {
		t.Fatal("hasActiveServicesLocked() = true after shutdown")
	}
}
