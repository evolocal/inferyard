package pages

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"pgregory.net/rapid"
)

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
		batch := refreshBatch{
			epoch:       s.settingsSequence(),
			mask:        refreshCore,
			downloadGen: baseGen,
			downloads:   slices.Clone(stale),
		}
		if !s.applyRefreshBatch(batch) {
			rt.Fatalf("applyRefreshBatch rejected current epoch")
		}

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

func TestPropStaleRefreshEpochRejectionRetryCoalescingAndMonotonicity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		full := rapid.Bool().Draw(rt, "full")
		maskVal := refreshMask(rapid.IntRange(0, int(refreshAll)).Draw(rt, "maskVal"))
		sMask := readyState("benchmarks")
		sMask.history = core.RunHistoryResponse{StandaloneRuns: []core.RunSummary{{RunId: "h-keep"}}}
		sMask.reports = []core.ReportSummary{{ReportId: "r-keep"}}
		sMask.registry = core.Registry{Engines: []core.EngineAsset{{Name: "e-keep"}}}
		origP := &inferyard.WorkspaceProgress{NextAction: "run"}
		sMask.progress = origP
		newP := &inferyard.WorkspaceProgress{NextAction: "done"}
		if !sMask.applyRefreshBatch(refreshBatch{
			epoch:    sMask.settingsSequence(),
			full:     full,
			mask:     maskVal,
			history:  core.RunHistoryResponse{StandaloneRuns: []core.RunSummary{{RunId: "h-new"}}},
			reports:  []core.ReportSummary{{ReportId: "r-new"}},
			registry: core.Registry{Engines: []core.EngineAsset{{Name: "e-new"}}},
			progress: core.ProgressResponse{Progress: newP},
		}) {
			rt.Fatalf("applyRefreshBatch rejected current epoch")
		}
		wantEff := maskVal
		if full && maskVal == refreshNone {
			wantEff = refreshAll
		}
		if (sMask.history.StandaloneRuns[0].RunId == "h-new") != (wantEff&refreshHistory != 0) ||
			(sMask.reports[0].ReportId == "r-new") != (wantEff&refreshReports != 0) ||
			(sMask.registry.Engines[0].Name == "e-new") != (wantEff&refreshRegistry != 0) ||
			(sMask.progress == newP) != (wantEff&refreshProgress != 0) {
			rt.Fatalf("effective refresh mask mismatch for full=%v mask=%d (wantEff=%d)", full, maskVal, wantEff)
		}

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

		ctx, cancel := context.WithCancel(context.Background())
		s.ctx = ctx
		s.service = &core.Service{}
		s.updateWindow = func(func()) {}
		s.refreshMu.Lock()
		s.scheduleStaleRefreshRetry(refreshCore)
		deadline := time.Now().Add(2 * time.Second)
		for {
			s.staleRetryMu.Lock()
			popped := s.staleRetryRunning && s.staleRetryMask == refreshNone
			s.staleRetryMu.Unlock()
			if popped {
				break
			}
			if time.Now().After(deadline) {
				cancel()
				s.refreshMu.Unlock()
				rt.Fatalf("timed out waiting for retry worker to dequeue initial mask")
			}
			time.Sleep(time.Millisecond)
		}

		masks := rapid.SliceOfN(rapid.IntRange(1, int(refreshAll)), 1, 8).Draw(rt, "staleMasks")
		var expectedOr refreshMask
		for _, m := range masks {
			rm := refreshMask(m)
			expectedOr |= rm
			s.scheduleStaleRefreshRetry(rm)
		}
		s.staleRetryMu.Lock()
		gotMask := s.staleRetryMask
		s.staleRetryMu.Unlock()
		if gotMask != expectedOr {
			cancel()
			s.refreshMu.Unlock()
			rt.Fatalf("staleRetryMask=%d want bit-OR %d", gotMask, expectedOr)
		}

		cancel()
		s.refreshMu.Unlock()
		deadline = time.Now().Add(2 * time.Second)
		for {
			s.staleRetryMu.Lock()
			runningAfter := s.staleRetryRunning
			maskAfter := s.staleRetryMask
			s.staleRetryMu.Unlock()
			if !runningAfter && maskAfter == refreshNone {
				break
			}
			if time.Now().After(deadline) {
				rt.Fatalf("stale retry worker did not exit cleanly on cancel: running=%v mask=%d", runningAfter, maskAfter)
			}
			time.Sleep(time.Millisecond)
		}
	})
}

func TestPropCleanupCacheInvalidationAndActiveRunProgressSuppression(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := readyState("benchmarks")
		s.ctx = context.Background()
		s.updateWindow = func(fn func()) { fn() }
		done := make(chan struct{}, 1)
		s.workRefreshHook = func(refreshMask) { done <- struct{}{} }
		s.cleanWorkspaceArtifactsFn = func() (core.WorkspaceCleanupResult, *core.ApiError) {
			return core.WorkspaceCleanupResult{}, nil
		}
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

		seqBefore := s.cleanArtifactsSeq.Load()
		epochBefore := s.settingsSequence()
		s.cleanWorkspaceArtifacts()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			rt.Fatalf("timed out waiting for cleanWorkspaceArtifacts")
		}
		if s.cleanArtifactsSeq.Load() != seqBefore+1 || s.settingsSequence() <= epochBefore {
			rt.Fatalf("cleanWorkspaceArtifacts did not advance cleanSeq (%d->%d) / epoch (%d->%d)",
				seqBefore, s.cleanArtifactsSeq.Load(), epochBefore, s.settingsSequence())
		}
		if s.progress != nil || s.candidate != "" || s.candidateInvalid || s.bindingStale ||
			s.failure != nil || s.failurePage != "" || s.refreshFailure != nil ||
			len(s.history.StandaloneRuns) != 0 || s.historyError != nil || len(s.tasks) != 0 ||
			len(s.reports) != 0 || s.reportsError != nil ||
			s.detail != nil || s.detailError != nil || s.detailID != "" || s.requestedDetail != "" {
			rt.Fatalf("cleanWorkspaceArtifacts left stale fields populated")
		}

		oldWS := rapid.SampledFrom([]string{"/ws/a", "/ws/b"}).Draw(rt, "oldWS")
		newWS := rapid.SampledFrom([]string{"/ws/a", "/ws/b", "/ws/c"}).Draw(rt, "newWS")
		bumpClean := rapid.Bool().Draw(rt, "bumpClean")
		hasActive := rapid.Bool().Draw(rt, "hasActive")
		hasCachedProg := rapid.Bool().Draw(rt, "hasCachedProg")
		hasProgErr := rapid.Bool().Draw(rt, "hasProgErr")

		cached := (*inferyard.WorkspaceProgress)(nil)
		if hasCachedProg {
			cached = &inferyard.WorkspaceProgress{NextAction: "bind"}
		}
		oldRoots := refreshRootsKey(core.EffectiveSettings{WorkspaceRoot: ptr(oldWS)})
		newRoots := refreshRootsKey(core.EffectiveSettings{WorkspaceRoot: ptr(newWS)})
		if (oldWS == newWS) != (oldRoots == newRoots) {
			rt.Fatalf("refreshRootsKey collision or drift: %q vs %q -> %q vs %q", oldWS, newWS, oldRoots, newRoots)
		}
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
		curSeq := s.cleanArtifactsSeq.Load()
		if !s.bgRefresh.initialized || s.bgRefresh.rootsKey != newRoots || s.bgRefresh.cleanSeq != curSeq {
			s.bgRefresh = bgRefreshCache{rootsKey: newRoots, cleanSeq: curSeq, initialized: true}
		}
		if (bumpClean || oldWS != newWS) && (s.bgRefresh.progress != nil || len(s.bgRefresh.reports) != 0 || len(s.bgRefresh.history.StandaloneRuns) != 0) {
			rt.Fatalf("bgRefresh retained stale cache after cleanSeq/rootsKey change")
		}

		var tasks []core.RunTask
		if hasActive {
			tasks = []core.RunTask{{TaskId: "run-1", State: "running"}}
		} else {
			tasks = []core.RunTask{{TaskId: "run-1", State: "done"}}
		}
		if (activeRunTask(tasks) != nil) != hasActive {
			rt.Fatalf("activeRunTask=%v want=%v", activeRunTask(tasks) != nil, hasActive)
		}
		needProgress := (refreshAll&refreshProgress) != 0 && (activeRunTask(tasks) == nil || s.bgRefresh.progress == nil)
		nextProg := &inferyard.WorkspaceProgress{NextAction: "done"}
		b := refreshBatch{mask: refreshAll, progress: core.ProgressResponse{Progress: nextProg}}
		if hasProgErr {
			b.progressError = core.Err("prog_err")
		}
		beforeProg := s.bgRefresh.progress
		s.commitBgRefreshStage(&b, needProgress)
		if !needProgress && s.bgRefresh.progress != beforeProg {
			rt.Fatalf("commitBgRefreshStage overwrote cached progress when needProgress=false")
		}
		if needProgress {
			wantProg := nextProg
			if hasProgErr {
				wantProg = nil
			}
			if s.bgRefresh.progress != wantProg {
				rt.Fatalf("commitBgRefreshStage progress=%v want=%v", s.bgRefresh.progress, wantProg)
			}
		}
	})
}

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

		if wantShows {
			s.cleanWorkspaceArtifactsFn = func() (core.WorkspaceCleanupResult, *core.ApiError) {
				return core.WorkspaceCleanupResult{}, nil
			}
			tt := renderThemed(func() { s.feedback() }, 640, 240)
			settleFrames(tt)
			_, hasCleanBtn := tt.Find(tr("settings.workspace.cleanup.action"))
			tt.Close()
			wantClean := refCode == "workspace_artifact_unreadable" || refCode == "cli_blocked"
			if hasCleanBtn != wantClean {
				rt.Fatalf("refresh failure code=%q clean button=%v want=%v", refCode, hasCleanBtn, wantClean)
			}
		}

		s.applyDashboard(dashboardSnapshot{}, nil)
		if s.refreshFailure != nil {
			rt.Fatalf("clean applyDashboard did not clear refreshFailure: %+v", s.refreshFailure)
		}
		if s.failure != origActionErr {
			rt.Fatalf("clean applyDashboard mutated s.failure: %+v", s.failure)
		}
	})
}
