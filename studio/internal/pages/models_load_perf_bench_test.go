package pages

import (
	"context"
	"testing"

	"inferyard/internal/platforms"
	"inferyard/studio/internal/core"
)

func BenchmarkModelsPageColdFirstUsable(b *testing.B) {
	ws := buildModelsPerfWorkspace(b)
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		waitModelsServiceFirstUsable(svc)
		s := ws.newViewState(context.Background(), svc, modelsTabRecommended, false)
		s.bootstrap()
		s.refreshMask(refreshCore | refreshRegistry)
		if !s.loaded || len(s.registry.Models) != ws.wantModels || len(s.device.Snapshot) == 0 {
			b.Fatalf("cold first-usable models load incomplete: loaded=%v models=%d devLen=%d", s.loaded, len(s.registry.Models), len(s.device.Snapshot))
		}
		tt := renderThemed(s.view, 1280, 900)
		tt.Frame()
		if len(s.modelCatalog.snapshots["local"].Families) == 0 {
			b.Fatalf("cold first-usable rendered without catalog recommendations")
		}
		b.StopTimer()
		cleanup()
		b.StartTimer()
	}
}

func BenchmarkModelsPageColdLoad(b *testing.B) {
	ws := buildModelsPerfWorkspace(b)
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		waitModelsServiceSettled(svc)
		s := ws.newViewState(context.Background(), svc, modelsTabRecommended, false)
		s.bootstrap()
		s.refreshMask(refreshAll)
		if len(s.device.Snapshot) == 0 {
			s.device.Snapshot = ws.deviceJSON
		}
		if !s.loaded || len(s.registry.Models) != ws.wantModels {
			b.Fatalf("cold models load incomplete: loaded=%v models=%d", s.loaded, len(s.registry.Models))
		}
		tt := renderThemed(s.view, 1280, 900)
		tt.Frame()
		b.StopTimer()
		cleanup()
		b.StartTimer()
	}
}

func BenchmarkModelsPageWarmRefresh(b *testing.B) {
	ws := buildModelsPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitModelsServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, modelsTabRecommended, false)
	s.bootstrap()
	s.refreshMask(refreshAll)
	if len(s.device.Snapshot) == 0 {
		s.device.Snapshot = ws.deviceJSON
	}
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		s.refreshMask(refreshCore | refreshRegistry)
		tt.Frame()
	}
}

func BenchmarkUIFrameModelsRecommended(b *testing.B) {
	ws := buildModelsPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitModelsServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, modelsTabRecommended, false)
	s.bootstrap()
	s.refreshMask(refreshAll)
	if len(s.device.Snapshot) == 0 {
		s.device.Snapshot = ws.deviceJSON
	}
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		tt.Frame()
	}
}

func BenchmarkUIFrameModelsInstalled(b *testing.B) {
	ws := buildModelsPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitModelsServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, modelsTabInstalled, false)
	s.bootstrap()
	s.refreshMask(refreshAll)
	s.modelsTab = modelsTabInstalled
	if len(s.device.Snapshot) == 0 {
		s.device.Snapshot = ws.deviceJSON
	}
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		tt.Frame()
	}
}

func BenchmarkUIFrameModelsDownloadable(b *testing.B) {
	ws := buildModelsPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitModelsServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, modelsTabDownloadable, false)
	s.bootstrap()
	s.refreshMask(refreshAll)
	s.modelsTab = modelsTabDownloadable
	if len(s.device.Snapshot) == 0 {
		s.device.Snapshot = ws.deviceJSON
	}
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		tt.Frame()
	}
}

func BenchmarkUIFrameModelsRemoteRecommended(b *testing.B) {
	ws := buildModelsPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitModelsServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, modelsTabRecommended, true)
	s.bootstrap()
	s.refreshMask(refreshAll)
	s.nodes.snapshots = []core.NodeSnapshot{ws.remoteNode}
	s.nodes.activeID = ws.remoteNode.Record.NodeID
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		tt.Frame()
	}
}

func BenchmarkUIFrameModelsRemoteDownloadable(b *testing.B) {
	ws := buildModelsPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitModelsServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, modelsTabDownloadable, true)
	s.bootstrap()
	s.refreshMask(refreshAll)
	s.modelsTab = modelsTabDownloadable
	s.nodes.snapshots = []core.NodeSnapshot{ws.remoteNode}
	s.nodes.activeID = ws.remoteNode.Record.NodeID
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		tt.Frame()
	}
}

func BenchmarkCoreRegistryWarm(b *testing.B) {
	ws := buildModelsPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitModelsServiceSettled(svc)
	_ = svc.Registry()

	b.ResetTimer()
	for b.Loop() {
		reg := svc.Registry()
		if len(reg.Models) != ws.wantModels {
			b.Fatalf("Registry models = %d, want %d", len(reg.Models), ws.wantModels)
		}
	}
}

func BenchmarkCoreScanAssets(b *testing.B) {
	ws := buildModelsPerfWorkspace(b)
	ctx := context.Background()
	b.ResetTimer()
	for b.Loop() {
		res, err := platforms.ScanAssets(ctx, platforms.ScanAssetsOptions{ModelsRoots: []string{ws.modelsRoot}})
		if err != nil || res == nil || res.ExitCode != 0 {
			b.Fatalf("ScanAssets failed: res=%+v err=%v", res, err)
		}
	}
}
