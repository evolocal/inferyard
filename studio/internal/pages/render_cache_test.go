package pages

import (
	"context"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/l10n"
)

func TestSweepRunLookupCacheHitsAndInvalidatesOnMutation(t *testing.T) {
	s := readyState("benchmarks")
	recA := core.SweepRecord{
		ID:        "sweep-a",
		CreatedAt: "2026-12-01T10:00:00Z",
		Family:    "llama-cpp",
		Items: []core.SweepItem{{
			SweepPlanItem: core.SweepPlanItem{
				Index:   0,
				Request: core.StandaloneStartRequest{Model: "Qwen3-32B", Engine: "llama-server"},
			},
			TaskID: "task-1", RunID: "run-1", RunPath: "/ws/results/run-1", ReportPath: "/ws/reports/rep-1",
		}},
	}
	s.sweeps = []core.SweepRecord{recA}

	l1 := s.buildSweepRunLookup()
	l2 := s.buildSweepRunLookup()
	if l1.sweepIDForRun(core.RunSummary{RunId: "run-1", Path: "/ws/results/run-1"}) != "sweep-a" {
		t.Fatalf("expected sweep-a for run-1")
	}
	if reflect.ValueOf(l1.byRunID.values).Pointer() != reflect.ValueOf(l2.byRunID.values).Pointer() {
		t.Fatalf("expected second buildSweepRunLookup call to hit cache")
	}
	enriched := l1.enrichTaskForDisplay(core.RunTask{TaskId: "task-1"})
	if enriched.ModelName != "Qwen3-32B" || enriched.EngineName != "llama-server" || enriched.EngineFamily != "llama-cpp" {
		t.Fatalf("unexpected enriched task: %+v", enriched)
	}

	// Mutate existing record via upsertSweepRecord -> must invalidate immediately.
	recAUpdated := recA
	recAUpdated.Items = append(append([]core.SweepItem(nil), recA.Items...), core.SweepItem{
		TaskID: "task-2", RunID: "run-2", RunPath: "/ws/results/run-2",
	})
	s.upsertSweepRecord(recAUpdated)
	l3 := s.buildSweepRunLookup()
	if reflect.ValueOf(l3.byRunID.values).Pointer() == reflect.ValueOf(l1.byRunID.values).Pointer() {
		t.Fatalf("expected upsertSweepRecord to invalidate sweep lookup cache")
	}
	if got := l3.sweepIDForRun(core.RunSummary{RunId: "run-2", Path: "/ws/results/run-2"}); got != "sweep-a" {
		t.Fatalf("expected sweep-a for updated run-2, got %q", got)
	}

	// Add and remove via helpers.
	s.upsertSweepRecord(core.SweepRecord{
		ID: "sweep-b", CreatedAt: "2026-12-01T11:00:00Z",
		Items: []core.SweepItem{{RunID: "run-3", RunPath: "/ws/results/run-3"}},
	})
	if got := s.buildSweepRunLookup().sweepIDForRun(core.RunSummary{RunId: "run-3", Path: "/ws/results/run-3"}); got != "sweep-b" {
		t.Fatalf("expected sweep-b for run-3, got %q", got)
	}
	s.removeSweepRecord("sweep-b")
	if got := s.buildSweepRunLookup().sweepIDForRun(core.RunSummary{RunId: "run-3", Path: "/ws/results/run-3"}); got != "" {
		t.Fatalf("expected empty sweep ID after removeSweepRecord, got %q", got)
	}

	// Direct slice reassignment (as used in tests) must invalidate via backing pointer/len.
	s.sweeps = []core.SweepRecord{{
		ID: "sweep-direct", Items: []core.SweepItem{{RunID: "run-9", RunPath: "/ws/results/run-9"}},
	}}
	l4 := s.buildSweepRunLookup()
	if got := l4.sweepIDForRun(core.RunSummary{RunId: "run-9", Path: "/ws/results/run-9"}); got != "sweep-direct" {
		t.Fatalf("expected sweep-direct after direct slice reassignment, got %q", got)
	}

	// Partial flag change must invalidate.
	s.sweepsPartial = true
	if !s.buildSweepRunLookup().partial {
		t.Fatalf("expected partial=true after sweepsPartial mutation")
	}

	// collectReportSweepMap cache hit & invalidation.
	s.sweepsPartial = false
	reps := []core.UnifiedReportSummary{{
		NodeID: core.LocalNodeID, ReportRef: "rep-direct",
		ReportSummary: core.ReportSummary{ReportId: "rep-direct", RunIds: []string{"run-9"}},
	}}
	m1, has1 := s.collectReportSweepMap(reps)
	m2, has2 := s.collectReportSweepMap(reps)
	if !has1 || !has2 || m1["rep-direct"] != "sweep-direct" {
		t.Fatalf("unexpected report sweep map: %v %v %v", m1, has1, has2)
	}
	if reflect.ValueOf(m1).Pointer() != reflect.ValueOf(m2).Pointer() {
		t.Fatalf("expected collectReportSweepMap cache hit")
	}
	s.sweeps = nil
	m3, has3 := s.collectReportSweepMap(reps)
	if has3 || len(m3) != 0 {
		t.Fatalf("expected collectReportSweepMap invalidation when sweeps cleared, got %v %v", m3, has3)
	}
}

func TestReportViewDerivedCacheInvalidatesOnQueryFilterRunAndLocale(t *testing.T) {
	qPass, qFail, qUnscorable := "pass", "fail", "unscorable"
	tpsLow, tpsHigh := 20.0, 60.0
	idx := &core.ReportIndex{
		Runs: []core.ReportRun{
			{
				Model: "Model-A",
				Dashboard: core.ReportDashboard{
					Quality:    core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: ptr(int64(8)), Denominator: ptr(int64(10))}, Complete: true},
					Throughput: &core.ReportThroughput{DecodeTokensPerSecond: &tpsLow},
				},
				Requests: []core.ReportRequest{
					{CaseID: "case-math-1", CategoryLabel: "math", State: "completed", Quality: &qPass},
					{CaseID: "case-qa-2", CategoryLabel: "qa", State: "completed", Quality: &qFail},
					{CaseID: "case-qa-3", CategoryLabel: "qa", State: "completed", Quality: &qUnscorable},
				},
			},
			{
				Model: "Model-B",
				Dashboard: core.ReportDashboard{
					Quality:    core.ReportQuality{StudioCounts: core.ReportCounts{Numerator: ptr(int64(9)), Denominator: ptr(int64(10))}, Complete: true},
					Throughput: &core.ReportThroughput{DecodeTokensPerSecond: &tpsHigh},
				},
				Requests: []core.ReportRequest{
					{CaseID: "case-run2-only", CategoryLabel: "extraction", State: "completed", Quality: &qPass},
				},
			},
		},
	}
	r := &reportViewState{reference: "rep-cache", index: idx}

	f1 := r.batchFacets()
	f2 := r.batchFacets()
	if !f1.multiModel || !f1.allDecodeSpeed || reflect.ValueOf(f1.comboCounts).Pointer() != reflect.ValueOf(f2.comboCounts).Pointer() {
		t.Fatalf("expected cached batchFacets hit, got %+v", f1)
	}

	o1 := r.orderedRunIndices(f1)
	o2 := r.orderedRunIndices(f1)
	if len(o1) != 2 || o1[0] != 0 || &o1[0] != &o2[0] {
		t.Fatalf("expected cached default orderedRunIndices hit, got %v", o1)
	}
	r.overviewSort = batchOverviewSortSpeed
	o3 := r.orderedRunIndices(f1)
	if len(o3) != 2 || o3[0] != 1 {
		t.Fatalf("expected speed sort [1 0], got %v", o3)
	}

	hasScored, hasUnscorable := r.requestQualityFlags(idx.Runs[0].Requests)
	if !hasScored || !hasUnscorable {
		t.Fatalf("expected scored+unscorable on run 0")
	}

	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	var firstPtr, secondPtr *indexedReportRequest
	var gotQuery, gotFilter, gotRun1, gotZhMath []indexedReportRequest
	ran := false
	tt := testUI(func() {
		if ran {
			return
		}
		ran = true
		r.run, r.requestsQuery, r.requestsFilter = 0, "", ""
		a := r.filteredRequests(r.index.Runs[r.run].Requests)
		b := r.filteredRequests(r.index.Runs[r.run].Requests)
		if len(a) == 3 && len(b) == 3 {
			firstPtr, secondPtr = &a[0], &b[0]
		}
		r.requestsQuery = "case-qa-2"
		gotQuery = r.filteredRequests(r.index.Runs[r.run].Requests)

		r.requestsQuery, r.requestsFilter = "", "unscorable"
		gotFilter = r.filteredRequests(r.index.Runs[r.run].Requests)

		r.run, r.requestsFilter = 1, ""
		gotRun1 = r.filteredRequests(r.index.Runs[r.run].Requests)
	}, 400, 200)
	tt.Frame()

	if firstPtr == nil || firstPtr != secondPtr {
		t.Fatalf("expected filteredRequests cache hit with identical slice backing array")
	}
	if len(gotQuery) != 1 || gotQuery[0].request.CaseID != "case-qa-2" {
		t.Fatalf("query filter did not invalidate cache: %+v", gotQuery)
	}
	if len(gotFilter) != 1 || gotFilter[0].request.CaseID != "case-qa-3" {
		t.Fatalf("quality filter did not invalidate cache: %+v", gotFilter)
	}
	if len(gotRun1) != 1 || gotRun1[0].request.CaseID != "case-run2-only" {
		t.Fatalf("run switch did not invalidate cache: %+v", gotRun1)
	}

	// Locale switch must invalidate filteredRequests cache when searching localized category names.
	r.run, r.requestsFilter = 0, ""
	r.requestsQuery = l10n.T(l10n.LanguageZhHans, "common.category.math")
	var gotEnMath []indexedReportRequest
	ttEn := testUI(func() {
		gotEnMath = r.filteredRequests(r.index.Runs[0].Requests)
	}, 400, 200)
	ttEn.Frame()
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	ttZh := testUI(func() {
		gotZhMath = r.filteredRequests(r.index.Runs[0].Requests)
	}, 400, 200)
	ttZh.Frame()
	if len(gotEnMath) != 0 {
		t.Fatalf("expected 0 matches for zh category label under en locale, got %d", len(gotEnMath))
	}
	if len(gotZhMath) != 1 || gotZhMath[0].request.CaseID != "case-math-1" {
		t.Fatalf("expected locale switch to invalidate cache and match case-math-1, got %+v", gotZhMath)
	}
}

func TestOpenReportAtRunHitsCachedFastPathForRemoteReport(t *testing.T) {
	ws := buildPerfWorkspace(t)
	svc, cleanup := ws.newService(t)
	defer cleanup()

	// Warm core report metadata cache via AllReports and warm the target remote
	// report inside the bounded full-body LRU cache.
	reps, apiErr := svc.AllReports()
	if apiErr != nil || len(reps) != ws.wantLocalReps+ws.wantRemoteReps {
		t.Fatalf("AllReports failed: len=%d err=%+v", len(reps), apiErr)
	}
	nodeID, remoteRepID, ok := remoteReportReferenceParts(ws.remoteReportRef)
	if !ok {
		t.Fatalf("invalid remote report ref: %q", ws.remoteReportRef)
	}
	if _, apiErr := svc.RemoteReportIndex(nodeID, remoteRepID); apiErr != nil {
		t.Fatalf("RemoteReportIndex failed: %+v", apiErr)
	}

	// Case 1: summary already carries remote exclusivity -> opens synchronously without async fetch.
	s := ws.newViewState(t.Context(), svc, "reports")
	s.nodes.unifiedReports, s.nodes.reportsLoaded = reps, true
	s.openReportAtRun(ws.remoteReportRef, 1)
	if s.openedReport == nil || s.openedReport.loading || s.openedReport.failure != nil {
		t.Fatalf("expected synchronous cached remote open, got %+v", s.openedReport)
	}
	if s.openedReport.index == nil || len(s.openedReport.index.Runs) != 2 || s.openedReport.run != 1 {
		t.Fatalf("unexpected remote report index/run: index=%v run=%d", s.openedReport.index, s.openedReport.run)
	}

	// Case 2: summary not populated yet -> still opens synchronously from cache, and fetches remote exclusivity asynchronously.
	s2 := ws.newViewState(t.Context(), svc, "reports")
	exclDone := make(chan string, 1)
	s2.updateWindow = func(fn func()) {
		fn()
		if v, ok := s2.nodes.remoteReportExclusivities[ws.remoteReportRef]; ok {
			select {
			case exclDone <- v:
			default:
			}
		}
	}
	s2.openReportAtRun(ws.remoteReportRef, 0)
	if s2.openedReport == nil || s2.openedReport.loading || s2.openedReport.index == nil {
		t.Fatalf("expected synchronous cached remote open without summary, got %+v", s2.openedReport)
	}
	select {
	case got := <-exclDone:
		if got != core.ExclusivityExclusive {
			t.Fatalf("expected async remote exclusivity=%q, got %q", core.ExclusivityExclusive, got)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for async remote exclusivity fetch")
	}
}

func TestParallelRefreshMaskProducesCompleteRaceFreeState(t *testing.T) {
	ws := buildPerfWorkspace(t)
	svc, cleanup := ws.newService(t)
	defer cleanup()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := ws.newViewState(ctx, svc, "benchmarks")
	var viewMu sync.Mutex
	s.updateWindow = func(fn func()) {
		viewMu.Lock()
		defer viewMu.Unlock()
		fn()
	}
	s.setRequestedSweepID(ws.sweepIDs[0])
	s.bootstrap()

	// Exercise concurrent refreshMask calls (serialized via refreshMu) and partial masks under -race.
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		s.refreshMask(refreshAll)
	}()
	go func() {
		defer wg.Done()
		s.refreshMask(refreshCore | refreshHistory)
	}()
	go func() {
		defer wg.Done()
		s.refreshMask(refreshAll)
	}()
	wg.Wait()

	viewMu.Lock()
	defer viewMu.Unlock()
	if !s.loaded || s.hydrating {
		t.Fatalf("expected loaded=true hydrating=false, got loaded=%v hydrating=%v", s.loaded, s.hydrating)
	}
	if len(s.sweeps) != ws.wantSweeps {
		t.Fatalf("expected %d sweeps, got %d", ws.wantSweeps, len(s.sweeps))
	}
	if len(s.reports) != ws.wantLocalReps {
		t.Fatalf("expected %d local reports, got %d", ws.wantLocalReps, len(s.reports))
	}
	if len(s.nodes.unifiedReports) != ws.wantLocalReps+ws.wantRemoteReps {
		t.Fatalf("expected %d unified reports, got %d", ws.wantLocalReps+ws.wantRemoteReps, len(s.nodes.unifiedReports))
	}
	if len(s.history.StandaloneRuns) != 10 || len(s.history.Batches) != 5 {
		t.Fatalf("unexpected history: standalone=%d batches=%d", len(s.history.StandaloneRuns), len(s.history.Batches))
	}
	if len(s.reportExclusivities) == 0 || len(s.modelEvidence) == 0 {
		t.Fatalf("expected populated exclusivities (%d) and model evidence (%d)", len(s.reportExclusivities), len(s.modelEvidence))
	}
	if s.speed == nil || len(s.speed.history) < ws.wantSpeedTasks {
		t.Fatalf("expected >=%d speed tasks, got %v", ws.wantSpeedTasks, s.speed)
	}
}

func TestCommunityAuthDiskCheckThrottlesAndInvalidatesOnPathChange(t *testing.T) {
	dir := t.TempDir()
	pathA := filepath.Join(dir, "auth-a.json")
	pathB := filepath.Join(dir, "auth-b.json")
	t.Setenv("INFERYARD_AUTH_PATH", pathA)
	signInSharer(t, "alice")

	s := readyState("reports")
	st1 := s.ensureCommunityAuthLoaded()
	if !st1.Authenticated || st1.GitHubLogin != "alice" {
		t.Fatalf("expected alice, got %+v", st1)
	}
	checkedAt1 := s.community.authCheckedAt
	st2 := s.ensureCommunityAuthLoaded()
	if st2.GitHubLogin != "alice" || !s.community.authCheckedAt.Equal(checkedAt1) {
		t.Fatalf("expected second call within 250ms to hit throttle cache without re-stat")
	}

	// Switching INFERYARD_AUTH_PATH must immediately bypass the throttle.
	t.Setenv("INFERYARD_AUTH_PATH", pathB)
	st3 := s.ensureCommunityAuthLoaded()
	if st3.Authenticated {
		t.Fatalf("expected missing pathB to report signed out immediately, got %+v", st3)
	}
}

func TestTokensCacheInvalidatesOnAccentAndThemeChange(t *testing.T) {
	var first, second, afterAccent design.Tokens
	tt := testUI(func() {
		design.SetWindowAccent(design.AccentCobalt)
		first = design.TokensOf()
		second = design.TokensOf()
		design.SetWindowAccent(design.AccentTeal)
		afterAccent = design.TokensOf()
	}, 400, 200)
	tt.Frame()
	if first != second {
		t.Fatalf("expected identical tokens on cache hit")
	}
	if first.Color.Chart == afterAccent.Color.Chart {
		t.Fatalf("expected tokens cache to invalidate when accent changes")
	}
}
