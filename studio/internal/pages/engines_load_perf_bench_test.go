package pages

import (
	"context"
	"testing"
	"time"

	"inferyard/studio/internal/core"
)

func BenchmarkEnginesPageFirstPaint(b *testing.B) {
	ws := buildEnginesPerfWorkspace(b)
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		s := ws.newViewState(context.Background(), svc, "engines")
		s.bootstrap()
		if !s.loaded || len(s.registry.Engines) != ws.wantLocalEngines {
			b.Fatalf("first paint engines incomplete: loaded=%v engines=%d", s.loaded, len(s.registry.Engines))
		}
		tt := renderThemed(s.view, 1280, 900)
		tt.Frame()
		b.StopTimer()
		cleanup()
		b.StartTimer()
	}
}

func BenchmarkEnginesPageColdLoad(b *testing.B) {
	ws := buildEnginesPerfWorkspace(b)
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		s := ws.newViewState(context.Background(), svc, "engines")
		s.bootstrap()
		s.refreshMask(refreshAll)
		if !s.loaded || s.hydrating || len(s.registry.Engines) != ws.wantLocalEngines {
			b.Fatalf("cold engines load incomplete: loaded=%v hydrating=%v engines=%d", s.loaded, s.hydrating, len(s.registry.Engines))
		}
		tt := renderThemed(s.view, 1280, 900)
		tt.Frame()
		b.StopTimer()
		cleanup()
		b.StartTimer()
	}
}

func BenchmarkEnginesPageWarmRefresh(b *testing.B) {
	ws := buildEnginesPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, "engines")
	s.bootstrap()
	s.refreshMask(refreshAll)
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		s.refreshMask(refreshCore | refreshRegistry | refreshEngineVfy)
		if len(s.registry.Engines) != ws.wantLocalEngines {
			b.Fatalf("warm refresh engines=%d want %d", len(s.registry.Engines), ws.wantLocalEngines)
		}
		tt.Frame()
	}
}

func BenchmarkEnginesPageWarmSwitch(b *testing.B) {
	ws := buildEnginesPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	svc.VerifyEngines()
	waitEngineChecksIdle(b, svc)
	s := ws.newViewState(context.Background(), svc, "overview")
	s.bootstrap()
	s.refreshMask(refreshAll)
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		s.selected = "overview"
		s.selectPageNow("engines")
		tt.Frame()
		waitEngineChecksIdle(b, svc)
	}
}

func BenchmarkUIFrameEnginesLocal(b *testing.B) {
	ws := buildEnginesPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, "engines")
	s.bootstrap()
	s.refreshMask(refreshAll)
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		tt.Frame()
	}
}

func BenchmarkUIFrameEnginesRemote(b *testing.B) {
	ws := buildEnginesPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, "engines")
	s.bootstrap()
	s.refreshMask(refreshAll)
	s.nodes.activeID = ws.remoteNodeID
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		tt.Frame()
	}
}

func BenchmarkEnginesCoreRegistryCold(b *testing.B) {
	ws := buildEnginesPerfWorkspace(b)
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		reg := svc.Registry()
		if len(reg.Engines) != ws.wantLocalEngines {
			b.Fatalf("Registry cold engines=%d want %d", len(reg.Engines), ws.wantLocalEngines)
		}
		b.StopTimer()
		cleanup()
		b.StartTimer()
	}
}

func BenchmarkEnginesCoreRegistryWarm(b *testing.B) {
	ws := buildEnginesPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	_ = svc.Registry()

	b.ResetTimer()
	for b.Loop() {
		reg := svc.Registry()
		if len(reg.Engines) != ws.wantLocalEngines {
			b.Fatalf("Registry warm engines=%d want %d", len(reg.Engines), ws.wantLocalEngines)
		}
	}
}

func BenchmarkEnginesCoreUpdateStatusWarm(b *testing.B) {
	ws := buildEnginesPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	_ = svc.EngineUpdateStatus()

	b.ResetTimer()
	for b.Loop() {
		st := svc.EngineUpdateStatus()
		if len(st.Updates) == 0 {
			b.Fatalf("EngineUpdateStatus empty")
		}
	}
}

func BenchmarkEnginesCoreVerifyCold(b *testing.B) {
	ws := buildEnginesPerfWorkspace(b)
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		svc.VerifyEngines()
		waitEngineChecksIdle(b, svc)
		checks := svc.EngineChecks()
		if len(checks.Engines) != ws.wantLocalEngines {
			b.Fatalf("VerifyEngines checks=%d want %d", len(checks.Engines), ws.wantLocalEngines)
		}
		b.StopTimer()
		cleanup()
		b.StartTimer()
	}
}

func waitEngineChecksIdle(tb testing.TB, svc *core.Service) {
	tb.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if svc.EngineChecks().Checking == 0 {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	tb.Fatalf("timed out waiting for engine checks to become idle")
}
