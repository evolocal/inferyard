package pages

import (
	"context"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
)

func BenchmarkBenchmarksPageColdLoad(b *testing.B) {
	ws := buildPerfWorkspace(b)
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		s := ws.newViewState(context.Background(), svc, "benchmarks")
		s.bootstrap()
		s.refreshMask(refreshAll)
		if !s.loaded || s.hydrating || len(s.sweeps) != ws.wantSweeps {
			b.Fatalf("cold benchmarks load incomplete: loaded=%v hydrating=%v sweeps=%d", s.loaded, s.hydrating, len(s.sweeps))
		}
		tt := renderThemed(s.view, 1280, 900)
		tt.Frame()
		b.StopTimer()
		cleanup()
		b.StartTimer()
	}
}

func BenchmarkReportsPageColdLoad(b *testing.B) {
	ws := buildPerfWorkspace(b)
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		s := ws.newViewState(context.Background(), svc, "reports")
		s.bootstrap()
		s.refreshMask(refreshAll)
		if !s.loaded || s.hydrating || len(s.nodes.unifiedReports) != ws.wantLocalReps+ws.wantRemoteReps {
			b.Fatalf("cold reports load incomplete: loaded=%v hydrating=%v reports=%d", s.loaded, s.hydrating, len(s.nodes.unifiedReports))
		}
		tt := renderThemed(s.view, 1280, 900)
		tt.Frame()
		b.StopTimer()
		cleanup()
		b.StartTimer()
	}
}

func BenchmarkBenchmarksPageWarmRefresh(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, "benchmarks")
	s.bootstrap()
	s.refreshMask(refreshAll)
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		s.refreshMask(refreshAll)
		tt.Frame()
	}
}

func BenchmarkReportsPageWarmRefresh(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, "reports")
	s.bootstrap()
	s.refreshMask(refreshAll)
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		s.refreshMask(refreshAll)
		tt.Frame()
	}
}

func attachQueuedUpdates(s *viewState) chan func() {
	updates := make(chan func(), 16)
	s.updateWindow = func(fn func()) { updates <- fn }
	return updates
}

func drainQueuedUpdates(updates chan func()) {
	for {
		select {
		case fn := <-updates:
			fn()
		default:
			return
		}
	}
}

func openReportAndWait(b *testing.B, s *viewState, updates chan func(), ref string) {
	b.Helper()
	drainQueuedUpdates(updates)
	s.openReportAtRun(ref, 0)
	for s.openedReport != nil && s.openedReport.loading {
		fn := <-updates
		fn()
	}
	drainQueuedUpdates(updates)
}

func BenchmarkReportDetailOpenLocalCold(b *testing.B) {
	ws := buildPerfWorkspace(b)
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		s := ws.newViewState(context.Background(), svc, "reports")
		updates := attachQueuedUpdates(s)
		s.loaded, s.hydrating = true, false
		openReportAndWait(b, s, updates, ws.multiReportID)
		if s.openedReport == nil || s.openedReport.index == nil || len(s.openedReport.index.Runs) != 3 {
			b.Fatalf("local report open failed: %+v", s.openedReport)
		}
		tt := renderThemed(s.view, 1280, 900)
		tt.Frame()
		b.StopTimer()
		cleanup()
		b.StartTimer()
	}
}

func BenchmarkReportDetailOpenLocalWarm(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, "reports")
	s.bootstrap()
	s.refreshMask(refreshAll)
	updates := attachQueuedUpdates(s)
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		openReportAndWait(b, s, updates, ws.multiReportID)
		if s.openedReport == nil || s.openedReport.index == nil || len(s.openedReport.index.Runs) != 3 {
			b.Fatalf("warm local report open failed: %+v", s.openedReport)
		}
		tt.Frame()
	}
}

func BenchmarkReportDetailOpenRemoteWarm(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, "reports")
	s.bootstrap()
	s.refreshMask(refreshAll)
	updates := attachQueuedUpdates(s)
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		openReportAndWait(b, s, updates, ws.remoteReportRef)
		if s.openedReport == nil || s.openedReport.index == nil || len(s.openedReport.index.Runs) != 2 {
			b.Fatalf("remote report open failed: %+v", s.openedReport)
		}
		tt.Frame()
	}
}

func BenchmarkSweepOpenWarm(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, "benchmarks")
	s.bootstrap()
	s.refreshMask(refreshAll)
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		s.openSweep(ws.sweepIDs[0])
		if s.openedSweepID() != ws.sweepIDs[0] {
			b.Fatalf("openSweep failed")
		}
		tt.Frame()
	}
}

func BenchmarkUIFrameBenchmarksTasks(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, "benchmarks")
	s.bootstrap()
	s.refreshMask(refreshAll)
	s.benchmarksTab = benchmarksTabTasks
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		tt.Frame()
	}
}

func BenchmarkUIFrameBenchmarksHistory(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, "benchmarks")
	s.bootstrap()
	s.refreshMask(refreshAll)
	s.benchmarksTab = benchmarksTabHistory
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		tt.Frame()
	}
}

func BenchmarkUIFrameReportsList(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, "reports")
	s.bootstrap()
	s.refreshMask(refreshAll)
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		tt.Frame()
	}
}

func BenchmarkUIFrameReportDetail(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	s := ws.newViewState(context.Background(), svc, "reports")
	s.bootstrap()
	s.refreshMask(refreshAll)
	s.openReportSync(ws.multiReportID, 0, false)
	tt := renderThemed(s.view, 1280, 900)
	tt.Frame()

	b.ResetTimer()
	for b.Loop() {
		tt.Frame()
	}
}

func BenchmarkParseStudioReport(b *testing.B) {
	ws := buildPerfWorkspace(b)
	b.SetBytes(int64(len(ws.sampleReport)))
	b.ResetTimer()
	for b.Loop() {
		rep, err := inferyard.ParseStudioReport(ws.sampleReport)
		if err != nil || len(rep.Runs) != 3 {
			b.Fatalf("ParseStudioReport failed: %v", err)
		}
	}
}

func BenchmarkCoreAllReportsCold(b *testing.B) {
	ws := buildPerfWorkspace(b)
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		reps, apiErr := svc.AllReports()
		if apiErr != nil || len(reps) != ws.wantLocalReps+ws.wantRemoteReps {
			b.Fatalf("AllReports cold failed: len=%d err=%+v", len(reps), apiErr)
		}
		b.StopTimer()
		cleanup()
		b.StartTimer()
	}
}

func BenchmarkCoreAllReportsWarm(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	if _, err := svc.AllReports(); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		reps, apiErr := svc.AllReports()
		if apiErr != nil || len(reps) != ws.wantLocalReps+ws.wantRemoteReps {
			b.Fatalf("AllReports warm failed: len=%d err=%+v", len(reps), apiErr)
		}
	}
}

func BenchmarkCoreHistoryCold(b *testing.B) {
	ws := buildPerfWorkspace(b)
	b.ResetTimer()
	for b.Loop() {
		svc, cleanup := ws.newService(b)
		hist, apiErr := svc.History()
		if apiErr != nil || len(hist.StandaloneRuns) != 10 {
			b.Fatalf("History cold failed: standalone=%d err=%+v", len(hist.StandaloneRuns), apiErr)
		}
		b.StopTimer()
		cleanup()
		b.StartTimer()
	}
}

func BenchmarkCoreHistoryWarm(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	if _, err := svc.History(); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for b.Loop() {
		hist, apiErr := svc.History()
		if apiErr != nil || len(hist.StandaloneRuns) != 10 {
			b.Fatalf("History warm failed: standalone=%d err=%+v", len(hist.StandaloneRuns), apiErr)
		}
	}
}

func BenchmarkCoreListSweeps(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	_, _, _ = svc.ListSweepsStatus()
	b.ResetTimer()
	for b.Loop() {
		sweeps, skipped, apiErr := svc.ListSweepsStatus()
		if apiErr != nil || skipped != 0 || len(sweeps) != ws.wantSweeps {
			b.Fatalf("ListSweepsStatus failed: len=%d skipped=%d err=%+v", len(sweeps), skipped, apiErr)
		}
	}
}

func BenchmarkCoreContextSpeedHistory(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	_, _ = svc.ContextSpeedHistory()
	b.ResetTimer()
	for b.Loop() {
		rows, apiErr := svc.ContextSpeedHistory()
		if apiErr != nil || len(rows) < ws.wantSpeedTasks {
			b.Fatalf("ContextSpeedHistory failed: len=%d err=%+v", len(rows), apiErr)
		}
	}
}

func BenchmarkCoreModelEvidenceWarm(b *testing.B) {
	ws := buildPerfWorkspace(b)
	svc, cleanup := ws.newService(b)
	defer cleanup()
	waitWarmServiceSettled(svc)
	_, reps, _ := svc.Reports()
	hist, _ := svc.History()
	b.ResetTimer()
	for b.Loop() {
		ev := svc.ModelBenchmarkEvidenceWith(reps, hist)
		if len(ev) == 0 {
			b.Fatal("empty model evidence")
		}
	}
}

var _ core.UnifiedReportSummary
