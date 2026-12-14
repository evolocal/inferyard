package pages

import (
	"context"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

func TestWaitForEngineStartWakesOnBusPublishAndCancellation(t *testing.T) {
	bus := core.NewEventBus()
	var ready atomic.Bool
	go func() {
		time.Sleep(15 * time.Millisecond)
		ready.Store(true)
		_ = bus.Publish("engine.state", map[string]any{"engine": core.EngineState{State: "running"}})
	}()

	start := time.Now()
	st, apiErr := waitForEngineState(context.Background(), bus, core.EngineState{State: "starting"}, func() core.EngineState {
		if ready.Load() {
			return core.EngineState{State: "running"}
		}
		return core.EngineState{State: "starting"}
	})
	elapsed := time.Since(start)
	if apiErr != nil || st.State != "running" {
		t.Fatalf("expected running after bus wake, got st=%+v err=%+v", st, apiErr)
	}
	if elapsed > 75*time.Millisecond {
		t.Fatalf("expected bus wake faster than 100ms ticker, took %v", elapsed)
	}

	cancelCtx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(15 * time.Millisecond)
		cancel()
	}()
	if _, apiErr := waitForEngineState(cancelCtx, bus, core.EngineState{State: "starting"}, func() core.EngineState {
		return core.EngineState{State: "starting"}
	}); apiErr == nil || apiErr.Code != "cancelled" {
		t.Fatalf("expected cancelled error, got %+v", apiErr)
	}
}

func TestServiceStopActionsUseRefreshCoreWhileWorkKeepsRefreshAll(t *testing.T) {
	dir := t.TempDir()
	svc, err := core.New(context.Background(), core.Options{
		SettingsPath: filepath.Join(dir, "settings.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = svc.Shutdown(ctx)
	})

	runAndCaptureMask := func(t *testing.T, trigger func(s *viewState)) refreshMask {
		t.Helper()
		masks := make(chan refreshMask, 1)
		s := readyState("services")
		s.ctx = context.Background()
		s.service = svc
		s.updateWindow = func(fn func()) { fn() }
		s.workRefreshHook = func(mask refreshMask) { masks <- mask }
		s.stopEngineAPI = func() (core.EngineState, *core.ApiError) {
			return core.EngineState{State: "stopping"}, nil
		}
		trigger(s)
		select {
		case got := <-masks:
			return got
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for work refresh mask")
			return refreshNone
		}
	}

	for _, tc := range []struct {
		name    string
		want    refreshMask
		trigger func(s *viewState)
	}{
		{
			name:    "stopManagedServiceByID",
			want:    refreshCore,
			trigger: func(s *viewState) { s.stopManagedServiceByID("svc-1") },
		},
		{
			name:    "stopOrphanServiceByID",
			want:    refreshCore,
			trigger: func(s *viewState) { s.stopOrphanServiceByID("svc-1") },
		},
		{
			name:    "discardOrphanServiceByID",
			want:    refreshCore,
			trigger: func(s *viewState) { s.discardOrphanServiceByID("svc-1") },
		},
		{
			name:    "stopStandaloneService",
			want:    refreshCore,
			trigger: func(s *viewState) { s.stopStandaloneService() },
		},
		{
			name:    "stopEngine",
			want:    refreshCore,
			trigger: func(s *viewState) { s.stopEngine() },
		},
		{
			name: "regular work keeps refreshAll",
			want: refreshAll,
			trigger: func(s *viewState) {
				s.work(func() (string, *core.ApiError) { return "ok", nil })
			},
		},
		{
			name: "regular guideWork keeps refreshAll",
			want: refreshAll,
			trigger: func(s *viewState) {
				s.guideWork(func() (string, *core.ApiError) { return "ok", nil })
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := runAndCaptureMask(t, tc.trigger); got != tc.want {
				t.Fatalf("%s: got refreshMask %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}
