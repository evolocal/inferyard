package pages

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"pgregory.net/rapid"
)

// INF-696-studio-pages-09: stale bootstrap/refresh snapshots never overwrite newer s.downloads when downloadEventGen advanced.
func TestPropStaleRefreshNeverOverwritesNewerDownloadGeneration(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := readyState("models")
		baseGen := uint64(rapid.IntRange(0, 20).Draw(rt, "baseGen"))
		s.downloadEventGen.Store(baseGen)

		nEvents := rapid.IntRange(0, 5).Draw(rt, "nEvents")
		stale := []core.DownloadTask{{TaskId: "stale-dl", State: "downloading"}}
		fresh := []core.DownloadTask{{TaskId: fmt.Sprintf("fresh-%d", nEvents), State: "done"}}
		s.downloads = slices.Clone(fresh)

		for range nEvents {
			s.downloadEventGen.Add(1)
		}
		batch := refreshBatch{downloadGen: baseGen, downloads: slices.Clone(stale)}
		s.applyRefreshCoreAndDetail(batch)

		if nEvents == 0 {
			if len(s.downloads) != 1 || s.downloads[0].TaskId != "stale-dl" {
				rt.Fatalf("matching generation failed to apply batch downloads: got %+v", s.downloads)
			}
		} else {
			if len(s.downloads) != 1 || s.downloads[0].TaskId != fresh[0].TaskId {
				rt.Fatalf("stale batch (gen=%d vs cur=%d) overwrote newer downloads: got %+v",
					baseGen, s.downloadEventGen.Load(), s.downloads)
			}
		}
	})
}

// INF-SUI1-06d05076-22, INF-SUI2-cc71eb8a-20, INF-SUI2-ad412c29-21:
// effectiveRefreshMask, monotonic settings epoch, stale batch rejection without mutation, and stale mask retry coalescing.
func TestPropStaleRefreshEpochRejectionRetryCoalescingAndMonotonicity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. effectiveRefreshMask: (full=true, mask=refreshNone) -> refreshAll, else mask verbatim.
		full := rapid.Bool().Draw(rt, "full")
		maskVal := refreshMask(rapid.IntRange(0, int(refreshAll)).Draw(rt, "maskVal"))
		gotEff := effectiveRefreshMask(refreshBatch{full: full, mask: maskVal})
		wantEff := maskVal
		if full && maskVal == refreshNone {
			wantEff = refreshAll
		}
		if gotEff != wantEff {
			rt.Fatalf("effectiveRefreshMask(full=%v, mask=%d)=%d want=%d", full, maskVal, gotEff, wantEff)
		}

		// 2. settingsSequence monotonicity & refreshBatchCurrent validity across saves (INF-SUI2-ad412c29-21).
		s := readyState("benchmarks")
		captured := []uint64{s.settingsSequence()}
		nBumps := rapid.IntRange(1, 12).Draw(rt, "nBumps")
		for range nBumps {
			prev := s.settingsSequence()
			s.bumpSettingsEpoch()
			cur := s.settingsSequence()
			if cur <= prev {
				rt.Fatalf("settingsSequence not strictly monotonic: %d -> %d", prev, cur)
			}
			for _, old := range captured {
				if s.refreshBatchCurrent(old) {
					rt.Fatalf("stale epoch %d reported current after bump to %d", old, cur)
				}
			}
			if !s.refreshBatchCurrent(cur) {
				rt.Fatalf("latest epoch %d reported stale", cur)
			}
			captured = append(captured, cur)
		}

		// 3. applyRefreshBatch with stale epoch returns false and mutates NONE of settings/ready/progress/history/reports/registry/tasks (INF-SUI2-cc71eb8a-20).
		origWS := "/orig/workspace"
		s.settings = core.SettingsResponse{Effective: core.EffectiveSettings{WorkspaceRoot: ptr(origWS)}}
		s.ready = core.Readiness{CLI: core.InferyardProbe{Status: "ok", Version: ptr("1.0")}}
		origProg := &inferyard.WorkspaceProgress{NextAction: "run"}
		s.progress = origProg
		s.history = core.RunHistoryResponse{StandaloneRuns: []core.RunSummary{{RunId: "h-orig"}}}
		s.reports = []core.ReportSummary{{ReportId: "r-orig"}}
		s.registry = core.Registry{Engines: []core.EngineAsset{{Name: "eng-orig"}}}
		s.tasks = []core.RunTask{{TaskId: "t-orig", State: "running"}}

		staleEpoch := captured[rapid.IntRange(0, len(captured)-2).Draw(rt, "staleIdx")]
		staleBatch := refreshBatch{
			epoch:    staleEpoch,
			full:     true,
			settings: core.SettingsResponse{Effective: core.EffectiveSettings{WorkspaceRoot: ptr("/stale/workspace")}},
			ready:    core.Readiness{CLI: core.InferyardProbe{Status: "not_found"}},
			progress: core.ProgressResponse{Progress: &inferyard.WorkspaceProgress{NextAction: "device_check"}},
			history:  core.RunHistoryResponse{StandaloneRuns: []core.RunSummary{{RunId: "h-stale"}}},
			reports:  []core.ReportSummary{{ReportId: "r-stale"}},
			registry: core.Registry{Engines: []core.EngineAsset{{Name: "eng-stale"}}},
			tasks:    []core.RunTask{{TaskId: "t-stale", State: "done"}},
		}
		if s.applyRefreshBatch(staleBatch) {
			rt.Fatalf("applyRefreshBatch accepted stale epoch %d (cur %d)", staleEpoch, s.settingsSequence())
		}
		if emptyText(s.settings.Effective.WorkspaceRoot) != origWS ||
			s.ready.CLI.Status != "ok" ||
			s.progress != origProg ||
			len(s.history.StandaloneRuns) != 1 || s.history.StandaloneRuns[0].RunId != "h-orig" ||
			len(s.reports) != 1 || s.reports[0].ReportId != "r-orig" ||
			len(s.registry.Engines) != 1 || s.registry.Engines[0].Name != "eng-orig" ||
			len(s.tasks) != 1 || s.tasks[0].TaskId != "t-orig" {
			rt.Fatalf("stale applyRefreshBatch mutated viewState fields")
		}

		// 4. Stale refresh retry bit-OR coalescing and drainStaleRefreshRetries cleanup (INF-SUI1-06d05076-22).
		ctx, cancel := context.WithCancel(context.Background())
		s.ctx = ctx
		s.service = &core.Service{}
		s.updateWindow = func(func()) {} // non-headless
		// Mark running so scheduleStaleRefreshRetry coalesces without spawning concurrent goroutine yet.
		s.staleRetryMu.Lock()
		s.staleRetryRunning = true
		s.staleRetryMask = refreshNone
		s.staleRetryMu.Unlock()

		masks := rapid.SliceOfN(rapid.IntRange(1, int(refreshAll)), 1, 8).Draw(rt, "staleMasks")
		var expectedOr refreshMask
		for _, m := range masks {
			rm := refreshMask(m)
			expectedOr |= rm
			s.commitRefreshBatch(refreshBatch{epoch: staleEpoch, mask: rm}, s.service)
		}
		// Also test full=true with mask=refreshNone -> coalesces refreshAll.
		if rapid.Bool().Draw(rt, "withFullNone") {
			expectedOr |= refreshAll
			s.commitRefreshBatch(refreshBatch{epoch: staleEpoch, full: true, mask: refreshNone}, s.service)
		}
		s.staleRetryMu.Lock()
		gotMask := s.staleRetryMask
		s.staleRetryMu.Unlock()
		if gotMask != expectedOr {
			rt.Fatalf("staleRetryMask=%d want bit-OR %d", gotMask, expectedOr)
		}
		// Cancel context so drainStaleRefreshRetries exits cleanly and clears staleRetryRunning.
		cancel()
		s.drainStaleRefreshRetries()
		s.staleRetryMu.Lock()
		runningAfter := s.staleRetryRunning
		maskAfter := s.staleRetryMask
		s.staleRetryMu.Unlock()
		if runningAfter || maskAfter != refreshNone {
			rt.Fatalf("drainStaleRefreshRetries left running=%v mask=%d", runningAfter, maskAfter)
		}
	})
}

// INF-SUI1-bae74341-92: clearCleanedWorkspaceState resets stale state; cleanArtifactsSeq / rootsKey invalidates bgRefresh;
// active run suppresses progress re-scan when cachedProgress != nil.
func TestPropCleanupCacheInvalidationAndActiveRunProgressSuppression(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := readyState("benchmarks")
		s.progress = &inferyard.WorkspaceProgress{NextAction: "run"}
		s.candidate = "/w/candidate.json"
		s.candidateInvalid = true
		s.bindingStale = true
		s.failure = core.Err("workspace_artifact_unreadable")
		s.failurePage = "benchmarks"
		s.refreshFailure = core.Err("cli_blocked")
		s.history = core.RunHistoryResponse{StandaloneRuns: []core.RunSummary{{RunId: "r1"}}}
		s.historyError = core.Err("hist_err")
		s.tasks = []core.RunTask{{TaskId: "t1", State: "done"}}
		s.reports = []core.ReportSummary{{ReportId: "rep1"}}
		s.reportsError = core.Err("rep_err")
		s.detailID = "t1"
		s.detail = &core.RunTaskDetail{}
		s.detailError = core.Err("det_err")
		s.requestedDetail = "t1"

		s.clearCleanedWorkspaceState()
		if s.progress != nil || s.candidate != "" || s.candidateInvalid || s.bindingStale ||
			s.failure != nil || s.failurePage != "" || s.refreshFailure != nil ||
			len(s.history.StandaloneRuns) != 0 || s.historyError != nil || len(s.tasks) != 0 ||
			len(s.reports) != 0 || s.reportsError != nil ||
			s.detail != nil || s.detailError != nil || s.detailID != "" || s.requestedDetail != "" {
			rt.Fatalf("clearCleanedWorkspaceState left stale fields populated")
		}

		// bgRefresh cache invalidation check on cleanArtifactsSeq or rootsKey drift.
		oldWS := rapid.SampledFrom([]string{"/ws/a", "/ws/b"}).Draw(rt, "oldWS")
		newWS := rapid.SampledFrom([]string{"/ws/a", "/ws/b", "/ws/c"}).Draw(rt, "newWS")
		bumpClean := rapid.Bool().Draw(rt, "bumpClean")
		hasActive := rapid.Bool().Draw(rt, "hasActive")
		hasCachedProg := rapid.Bool().Draw(rt, "hasCachedProg")

		cached := (*inferyard.WorkspaceProgress)(nil)
		if hasCachedProg {
			cached = &inferyard.WorkspaceProgress{NextAction: "bind"}
		}
		oldRoots := refreshRootsKey(core.EffectiveSettings{WorkspaceRoot: ptr(oldWS)})
		newRoots := refreshRootsKey(core.EffectiveSettings{WorkspaceRoot: ptr(newWS)})
		s.cleanArtifactsSeq.Store(5)
		s.bgRefresh = bgRefreshCache{
			rootsKey:    oldRoots,
			cleanSeq:    5,
			initialized: true,
			progress:    cached,
			reports:     []core.ReportSummary{{ReportId: "old-rep"}},
			history:     core.RunHistoryResponse{StandaloneRuns: []core.RunSummary{{RunId: "old-hist"}}},
		}
		if bumpClean {
			s.cleanArtifactsSeq.Add(1)
		}
		// Mirror collectRefreshSettingsAndStatus invalidation condition.
		curSeq := s.cleanArtifactsSeq.Load()
		shouldReset := !s.bgRefresh.initialized || s.bgRefresh.rootsKey != newRoots || s.bgRefresh.cleanSeq != curSeq
		if shouldReset {
			s.bgRefresh = bgRefreshCache{rootsKey: newRoots, cleanSeq: curSeq, initialized: true}
		}
		if (bumpClean || oldWS != newWS) && (s.bgRefresh.progress != nil || len(s.bgRefresh.reports) != 0 || len(s.bgRefresh.history.StandaloneRuns) != 0) {
			rt.Fatalf("bgRefresh retained stale cache after cleanSeq/rootsKey change")
		}

		// Active run suppresses progress re-scan iff activeRunTask(tasks) != nil && cachedProgress != nil.
		var tasks []core.RunTask
		if hasActive {
			tasks = []core.RunTask{{TaskId: "run-1", State: "running"}}
		} else {
			tasks = []core.RunTask{{TaskId: "run-1", State: "done"}}
		}
		needProgress := (refreshAll&refreshProgress) != 0 && (activeRunTask(tasks) == nil || s.bgRefresh.progress == nil)
		if hasActive && s.bgRefresh.progress != nil && needProgress {
			rt.Fatalf("active run with cachedProgress != nil must suppress needProgress")
		}
		if (!hasActive || s.bgRefresh.progress == nil) && !needProgress {
			rt.Fatalf("expected needProgress=true when no active run or cachedProgress==nil")
		}
	})
}

// INF-SUI1-5c48ae5f-30 & INF-SUI2-bb103152-95:
// refreshFailure scoping to local benchmarks list, cleanup predicate, isolation from s.failure, and auto-clear on clean refresh.
func TestPropRefreshFailureIsolationScopingAndAutoClear(t *testing.T) {
	pages := []string{"overview", "services", "models", "engines", "benchmarks", "dashboard", "reports", "settings", "chat"}
	codes := []string{"workspace_artifact_unreadable", "cli_blocked", "network_error", "internal_error", ""}

	rapid.Check(t, func(rt *rapid.T) {
		s := readyState(rapid.SampledFrom(pages).Draw(rt, "page"))
		s.detailID = rapid.SampledFrom([]string{"", "task-1"}).Draw(rt, "detailID")
		remote := rapid.Bool().Draw(rt, "remote")
		if remote {
			s.nodes.activeID = "node-remote"
			s.nodes.snapshots = []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "node-remote"}, Online: true}}
		}
		hasFailure := rapid.Bool().Draw(rt, "hasFailure")
		hasRefreshFailure := rapid.Bool().Draw(rt, "hasRefreshFailure")
		refCode := rapid.SampledFrom(codes).Draw(rt, "refCode")

		var origActionErr *core.ApiError
		if hasFailure {
			origActionErr = &core.ApiError{Code: "action_err", Message: "explicit"}
			s.failure = origActionErr
		}
		var refErr *core.ApiError
		if hasRefreshFailure {
			refErr = &core.ApiError{
				Code:        refCode,
				Message:     "refresh failed",
				Details:     map[string]any{"path": "/tmp/bad.json"},
				Limitations: []string{"corrupted"},
			}
		}

		// applyDashboard preserves full *core.ApiError pointer and NEVER mutates s.failure.
		s.applyDashboard(dashboardSnapshot{}, refErr)
		if s.failure != origActionErr {
			rt.Fatalf("applyDashboard mutated s.failure: got %+v want %+v", s.failure, origActionErr)
		}
		if s.refreshFailure != refErr {
			rt.Fatalf("applyDashboard altered refreshFailure pointer/details: got %+v want %+v", s.refreshFailure, refErr)
		}

		wantShows := s.failure == nil && s.refreshFailure != nil && !s.remoteView() &&
			canonicalPageID(s.selected) == "benchmarks" && s.detailID == ""
		if got := s.showsRefreshFailure(); got != wantShows {
			rt.Fatalf("showsRefreshFailure()=%v want=%v (page=%q detail=%q remote=%v fail=%v refFail=%v)",
				got, wantShows, s.selected, s.detailID, s.remoteView(), s.failure != nil, s.refreshFailure != nil)
		}

		wantClean := refErr != nil && (refErr.Code == "workspace_artifact_unreadable" || refErr.Code == "cli_blocked")
		if got := refreshFailureCanCleanWorkspace(refErr); got != wantClean {
			rt.Fatalf("refreshFailureCanCleanWorkspace(%q)=%v want=%v", refCode, got, wantClean)
		}

		// Clean applyDashboard auto-clears refreshFailure while still preserving s.failure.
		s.applyDashboard(dashboardSnapshot{}, nil)
		if s.refreshFailure != nil {
			rt.Fatalf("clean applyDashboard did not clear refreshFailure: %+v", s.refreshFailure)
		}
		if s.failure != origActionErr {
			rt.Fatalf("clean applyDashboard mutated s.failure: %+v", s.failure)
		}
	})
}
