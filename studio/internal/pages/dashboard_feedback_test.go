package pages

import (
	"path/filepath"
	"slices"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestRefreshFailureBannerScopedToLocalBenchmarksWithFullDetailsAndCleanup(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	blockedErr := &core.ApiError{
		Code:        "cli_blocked",
		Limitations: []string{"local_engine_locator_missing"},
		Details: map[string]any{
			"detail": "stale local engine candidate executable missing",
		},
	}

	for _, page := range []string{"overview", "models", "services"} {
		s := readyState(page)
		s.applyDashboard(dashboardSnapshot{failure: blockedErr}, nil)
		tt := renderThemed(s.view, 1120, 820)
		settleFrames(tt)
		requireNoTexts(t, tt, l10n.TR("err.cli_blocked"), l10n.TR("err.local.locator_missing"))
	}

	// Remote benchmarks view must not surface a local workspace refresh failure.
	remote := remoteFormTestState("benchmarks", true)
	remote.applyDashboard(dashboardSnapshot{failure: blockedErr}, nil)
	remoteTT := renderThemed(remote.view, 1120, 820)
	settleFrames(remoteTT)
	requireNoTexts(t, remoteTT, l10n.TR("err.cli_blocked"), l10n.TR("err.local.locator_missing"))

	// Viewing a specific run detail inside benchmarks must not surface the workflow banner.
	detailState := readyState("benchmarks")
	detailState.detailID = "run-1"
	detailState.applyDashboard(dashboardSnapshot{failure: blockedErr}, nil)
	detailTT := renderThemed(detailState.view, 1120, 820)
	settleFrames(detailTT)
	requireNoTexts(t, detailTT, l10n.TR("err.cli_blocked"), l10n.TR("err.local.locator_missing"))

	// Local benchmarks view renders the full recovery banner with limitations, details, and cleanup.
	s := readyState("benchmarks")
	s.ctx = t.Context()
	s.cleanWorkspaceArtifactsFn = func() (core.WorkspaceCleanupResult, *core.ApiError) {
		return core.WorkspaceCleanupResult{}, nil
	}
	s.applyDashboard(dashboardSnapshot{failure: blockedErr}, nil)

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)
	requireTexts(t, tt,
		l10n.TR("err.cli_blocked"),
		l10n.TR("err.local.locator_missing"),
		"stale local engine candidate executable missing",
		l10n.TR("settings.workspace.cleanup.action"),
	)
	requireFind(t, tt, l10n.TR("common.error.copy_diagnostics"))
	requireFind(t, tt, l10n.TR("common.retry"))
	requireFind(t, tt, l10n.TR("dashboard.feedback.close"))

	click(t, tt, l10n.TR("common.error.details"))
	settleFrames(tt)
	requireTexts(t, tt, "cli_blocked", "local_engine_locator_missing")

	click(t, tt, l10n.TR("dashboard.feedback.close"))
	settleFrames(tt)
	if s.refreshFailure != nil {
		t.Fatalf("expected close action to clear refreshFailure, got %+v", s.refreshFailure)
	}
	requireNoTexts(t, tt, l10n.TR("err.cli_blocked"))
}

func TestRefreshFailureCleanupButtonOnlyForArtifactOrBlockedErrors(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))

	s := readyState("benchmarks")
	s.cleanWorkspaceArtifactsFn = func() (core.WorkspaceCleanupResult, *core.ApiError) {
		return core.WorkspaceCleanupResult{}, nil
	}

	s.applyDashboard(dashboardSnapshot{}, core.Err("workspace_artifact_unreadable"))
	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("err.workspace_artifact_unreadable"), l10n.TR("settings.workspace.cleanup.action"))

	s.applyDashboard(dashboardSnapshot{failure: core.Err("service_identity_unreadable")}, nil)
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("err.service_identity_unreadable"))
	requireNoTexts(t, tt, l10n.TR("settings.workspace.cleanup.action"))
}

func TestReadDashboardStaleCandidatePreservesDetailsAndRecoversViaCleanup(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	svc, ws := newTestService(t, core.UserSettings{})
	candDir := filepath.Join(ws, "candidates", "zh-core-1")
	writeTestFile(t, filepath.Join(candDir, "candidate.toml"), []byte("schema_version = 3\ndefinition = \"local-engine-config.v1\"\n"))

	s := readyState("overview")
	s.ctx = t.Context()
	s.service = svc
	waitUpdates := withWindowUpdates(s, 4)

	cleaned := false
	s.cleanWorkspaceArtifactsFn = func() (core.WorkspaceCleanupResult, *core.ApiError) {
		cleaned = true
		return core.WorkspaceCleanupResult{Removed: []string{candDir}}, nil
	}

	snap := s.readDashboard(&inferyard.WorkspaceProgress{
		Workspace: ws,
		Bundles: []inferyard.BundleProgress{{
			Bundle:        "zh-core",
			Phase:         "bound_missing",
			CandidatePath: &candDir,
		}},
	})
	s.applyDashboard(snap, nil)

	if s.refreshFailure == nil || s.refreshFailure.Code != "cli_blocked" || !slices.Equal(s.refreshFailure.Limitations, []string{"invalid_input"}) {
		t.Fatalf("expected cli_blocked with invalid_input limitation, got %#v", s.refreshFailure)
	}
	if detail := stringDetail(s.refreshFailure.Details, "detail"); detail == "" {
		t.Fatalf("expected non-empty contract error detail, got %+v", s.refreshFailure.Details)
	}

	// Overview stays clean even with a broken leftover benchmark candidate.
	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)
	requireNoTexts(t, tt, l10n.TR("err.cli_blocked"))

	// Switching to Benchmarks surfaces the real limitation and cleanup recovery flow.
	s.selected = "benchmarks"
	settleFrames(tt)
	requireTexts(t, tt,
		l10n.TR("err.cli_blocked"),
		l10n.TR("err.invalid_input"),
		stringDetail(s.refreshFailure.Details, "detail"),
		l10n.TR("settings.workspace.cleanup.action"),
	)

	click(t, tt, l10n.TR("settings.workspace.cleanup.action"))
	settleFrames(tt)
	click(t, tt, l10n.TR("settings.workspace.cleanup.confirm"))
	waitUpdates(t, 2)
	settleFrames(tt)

	if !cleaned {
		t.Fatal("expected workspace cleanup callback to run")
	}
	if s.refreshFailure != nil {
		t.Fatalf("expected workspace cleanup to clear refreshFailure, got %+v", s.refreshFailure)
	}
	requireNoTexts(t, tt, l10n.TR("err.cli_blocked"))
}

func TestStaleCandidateDoesNotExposeBrokenStartServiceOnServicesOrBenchmarks(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	candDir := filepath.Join(t.TempDir(), "candidates", "zh-core-1")
	blockedErr := &core.ApiError{
		Code:        "cli_blocked",
		Limitations: []string{"local_engine_locator_missing"},
	}

	s := readyState("services")
	s.progress = &inferyard.WorkspaceProgress{
		Workspace: filepath.Dir(filepath.Dir(candDir)),
		Bundles: []inferyard.BundleProgress{{
			Bundle:        "zh-core",
			Phase:         "bound_missing",
			CandidatePath: &candDir,
		}},
	}
	s.applyDashboard(dashboardSnapshot{
		candidate:        candDir,
		candidateInvalid: true,
		failure:          blockedErr,
	}, nil)

	if s.managedEngineCandidate() != "" || s.canStartManagedEngine() {
		t.Fatalf("expected stale invalid candidate to block startManagedEngine, got cand=%q canStart=%v",
			s.managedEngineCandidate(), s.canStartManagedEngine())
	}

	// Services idle card must not render a broken Start Service button that immediately errors,
	// even when a finished/failed benchmark still retains task.start.candidate (file path vs dir path).
	s.task = benchmarkTask{
		stage: "run",
		start: startChainResult{candidate: filepath.Join(candDir, "candidate.toml")},
	}
	if s.managedEngineCandidate() != "" || s.canStartManagedEngine() {
		t.Fatalf("expected retained task.start.candidate matching invalid candidate dir to be blocked, got cand=%q canStart=%v",
			s.managedEngineCandidate(), s.canStartManagedEngine())
	}
	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)
	requireTexts(t, tt, l10n.TR("services.empty.title"))
	requireNoTexts(t, tt, l10n.TR("common.action.start_service"), l10n.TR("err.cli_blocked"))

	// Mid-session asset deletion refresh (mask without refreshProgress) must mark candidate invalid,
	// and restoring the asset on a subsequent non-progress refresh must clear the stale refreshFailure banner.
	s2 := readyState("services")
	s2.progress = s.progress
	validStartup := core.Startup{Kind: "direct_process", Path: "/engines/llama-server"}
	s2.applyDashboard(dashboardSnapshot{
		candidate: candDir,
		startup:   validStartup,
	}, nil)
	if !s2.canStartManagedEngine() {
		t.Fatal("expected valid candidate to allow canStartManagedEngine before asset removal")
	}
	s2.applyRefreshNodeAndProgress(refreshBatch{
		ready: s2.ready,
		dashboard: dashboardSnapshot{
			candidate:        candDir,
			candidateInvalid: true,
			failure:          blockedErr,
		},
	}, refreshCore|refreshRegistry|refreshEngineVfy)
	if s2.canStartManagedEngine() || !s2.candidateInvalid || s2.refreshFailure != blockedErr {
		t.Fatalf("expected non-progress refresh with failed StartupCached to invalidate candidate, got canStart=%v invalid=%v err=%+v",
			s2.canStartManagedEngine(), s2.candidateInvalid, s2.refreshFailure)
	}
	tt2 := renderThemed(s2.view, 1120, 820)
	settleFrames(tt2)
	requireNoTexts(t, tt2, l10n.TR("common.action.start_service"))

	// Benchmarks Step 3 must also refuse to start when candidateInvalid is true.
	if s2.beginStart() {
		t.Fatal("expected beginStart to reject invalid candidate")
	}

	// Restoring the deleted asset (e.g. re-download event without refreshProgress) clears both invalid state and banner.
	s2.selected = "benchmarks"
	s2.applyRefreshNodeAndProgress(refreshBatch{
		ready: s2.ready,
		dashboard: dashboardSnapshot{
			candidate: candDir,
			startup:   validStartup,
		},
	}, refreshCore|refreshRegistry|refreshEngineVfy)
	if !s2.canStartManagedEngine() || s2.candidateInvalid || s2.refreshFailure != nil {
		t.Fatalf("expected restored candidate on non-progress refresh to clear candidateInvalid and refreshFailure, got canStart=%v invalid=%v err=%+v",
			s2.canStartManagedEngine(), s2.candidateInvalid, s2.refreshFailure)
	}
	ttBench := renderThemed(s2.view, 1120, 820)
	settleFrames(ttBench)
	requireNoTexts(t, ttBench, l10n.TR("err.cli_blocked"))

	// Non-candidate refreshFailure must not be cleared when candidateInvalid was already false.
	otherErr := core.Err("service_identity_unreadable")
	s2.refreshFailure = otherErr
	s2.applyRefreshNodeAndProgress(refreshBatch{
		ready: s2.ready,
		dashboard: dashboardSnapshot{
			candidate: candDir,
			startup:   validStartup,
		},
	}, refreshCore|refreshRegistry|refreshEngineVfy)
	if s2.refreshFailure != otherErr {
		t.Fatalf("expected non-candidate refreshFailure preserved, got %+v", s2.refreshFailure)
	}
}
