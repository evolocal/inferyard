package pages

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func testUpdateRelease(version string) *core.UpdateRelease {
	return &core.UpdateRelease{
		Version:      version,
		ReleaseURL:   "https://github.com/evolocal/inferyard/releases/tag/v" + version,
		AssetURL:     "https://downloads.evolocal.ai/inferyard-v" + version + ".dmg",
		ChecksumsURL: "https://downloads.evolocal.ai/SHA256SUMS",
	}
}

func TestUpdateReadyTransformsHeaderToRestartWithoutPopup(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := readyState("overview")
	s.ctx = t.Context()
	drainUpdates := withWindowUpdates(s, 4)

	rel := testUpdateRelease("0.9.9")
	s.applyUpdateState(core.UpdateState{
		State:           core.UpdateDownloading,
		Seq:             1,
		CurrentVersion:  "0.9.8",
		CanSelfUpdate:   true,
		Release:         rel,
		DownloadedBytes: 50,
		TotalBytes:      ptr(int64(100)),
	})

	applyCalls := 0
	var gotConfirmStop bool
	s.updateApplyFn = func(_ context.Context, confirmStop bool) (core.UpdateState, error) {
		applyCalls++
		gotConfirmStop = confirmStop
		return core.UpdateState{
			State:          core.UpdateApplying,
			Seq:            3,
			CurrentVersion: "0.9.8",
			CanSelfUpdate:  true,
			Release:        rel,
		}, nil
	}

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	downloadingLabel := l10n.TRf("update.badge.downloading_pct", "pct", "50")
	requireRole(t, tt, ui.RoleButton, downloadingLabel)

	// Clicking downloading progress opens the update details dialog.
	click(t, tt, downloadingLabel)
	settleFrames(tt)
	if !s.updateDialogOpen {
		t.Fatal("expected clicking downloading header progress to open update dialog")
	}
	s.updateDialogOpen = false
	settleFrames(tt)

	// Transition to ready_to_apply: no popup notification card should appear,
	// and the header progress slot becomes the restart button.
	s.applyUpdateState(core.UpdateState{
		State:           core.UpdateReadyToApply,
		Seq:             2,
		CurrentVersion:  "0.9.8",
		CanSelfUpdate:   true,
		Release:         rel,
		DownloadedBytes: 100,
		TotalBytes:      ptr(int64(100)),
	})
	settleFrames(tt)

	if s.updateDialogOpen {
		t.Fatal("expected ready_to_apply transition not to auto-open update dialog")
	}
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("update.action.later"))
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("update.action.update_and_restart"))
	requireNoRole(t, tt, ui.RoleButton, downloadingLabel)

	restartLabel := l10n.TR("update.action.restart_to_update")
	requireRole(t, tt, ui.RoleButton, restartLabel)

	// Clicking the header restart button when idle directly applies the update.
	click(t, tt, restartLabel)
	drainUpdates(t, 1)
	settleFrames(tt)

	if applyCalls != 1 || gotConfirmStop {
		t.Fatalf("expected one direct apply call with confirmStop=false, got calls=%d confirmStop=%v", applyCalls, gotConfirmStop)
	}
	if s.updateDialogOpen {
		t.Fatal("expected idle header restart not to open update dialog")
	}
	requireRole(t, tt, ui.RoleButton, l10n.TR("update.badge.applying"))
}

func TestUpdateHeaderRestartOpensDialogWhenWorkloadsActive(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := readyState("overview")
	s.ctx = t.Context()

	rel := testUpdateRelease("0.9.9")
	s.applyUpdateState(core.UpdateState{
		State:          core.UpdateReadyToApply,
		Seq:            2,
		CurrentVersion: "0.9.8",
		CanSelfUpdate:  true,
		Release:        rel,
		Workloads:      core.UpdateActiveWorkloads{ActiveRuns: 1},
	})

	applyCalls := 0
	s.updateApplyFn = func(_ context.Context, _ bool) (core.UpdateState, error) {
		applyCalls++
		return s.updateState, nil
	}

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	click(t, tt, l10n.TR("update.action.restart_to_update"))
	settleFrames(tt)

	if applyCalls != 0 {
		t.Fatalf("expected active workloads to hold apply until confirmed, got %d calls", applyCalls)
	}
	if !s.updateDialogOpen {
		t.Fatal("expected clicking header restart with active workloads to open confirmation dialog")
	}
	requireRole(t, tt, ui.RoleButton, l10n.TR("update.action.stop_and_install"))

	// Dismissing the dialog keeps the header restart button without showing any floating popup.
	click(t, tt, l10n.TR("update.action.later"))
	settleFrames(tt)
	if s.updateDialogOpen {
		t.Fatal("expected Later button to close update dialog")
	}
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("update.action.later"))
	requireRole(t, tt, ui.RoleButton, l10n.TR("update.action.restart_to_update"))
}

func TestUpdateHeaderRestartFallsBackToDialogOnWorkloadRace(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := readyState("overview")
	s.ctx = t.Context()
	drainUpdates := withWindowUpdates(s, 4)

	rel := testUpdateRelease("0.9.9")
	s.applyUpdateState(core.UpdateState{
		State:          core.UpdateReadyToApply,
		Seq:            2,
		CurrentVersion: "0.9.8",
		CanSelfUpdate:  true,
		Release:        rel,
	})

	s.updateApplyFn = func(_ context.Context, _ bool) (core.UpdateState, error) {
		return core.UpdateState{
			State:          core.UpdateReadyToApply,
			Seq:            3,
			CurrentVersion: "0.9.8",
			CanSelfUpdate:  true,
			Release:        rel,
			Workloads:      core.UpdateActiveWorkloads{ActiveDownloads: 1},
		}, core.ErrUpdateWorkloadActive
	}

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	click(t, tt, l10n.TR("update.action.restart_to_update"))
	drainUpdates(t, 1)
	settleFrames(tt)

	if !s.updateDialogOpen {
		t.Fatal("expected ErrUpdateWorkloadActive race to open update dialog for confirmation")
	}
	requireRole(t, tt, ui.RoleButton, l10n.TR("update.action.stop_and_install"))
}

func TestUpdateHeaderCompactRestartButtonAppliesDirectly(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := readyState("overview")
	s.ctx = t.Context()
	drainUpdates := withWindowUpdates(s, 4)

	rel := testUpdateRelease("0.9.9")
	s.applyUpdateState(core.UpdateState{
		State:          core.UpdateReadyToApply,
		Seq:            2,
		CurrentVersion: "0.9.8",
		CanSelfUpdate:  true,
		Release:        rel,
	})

	applyCalls := 0
	s.updateApplyFn = func(_ context.Context, confirmStop bool) (core.UpdateState, error) {
		applyCalls++
		if confirmStop {
			t.Errorf("expected confirmStop=false for compact idle restart")
		}
		return core.UpdateState{
			State:          core.UpdateApplying,
			Seq:            3,
			CurrentVersion: "0.9.8",
			CanSelfUpdate:  true,
			Release:        rel,
		}, nil
	}

	tt := renderThemed(func(c *ui.Context) {
		s.updateHeaderBadgeCompact(c, true, false)
	}, 360, 120)
	settleFrames(tt)

	compactLabel := l10n.TRf("update.tooltip.restart_to_update_version", "version", "0.9.9")
	requireRole(t, tt, ui.RoleButton, compactLabel)

	click(t, tt, compactLabel)
	drainUpdates(t, 1)
	settleFrames(tt)

	if applyCalls != 1 {
		t.Fatalf("expected compact restart button to invoke apply once, got %d", applyCalls)
	}
}

func TestUpdateHeaderRestartClearsStaleDownloadWorkloadAfterFailure(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	svc, _ := newTestService(t, core.UserSettings{})
	s := readyState("overview")
	s.ctx = t.Context()
	s.service = svc
	drainUpdates := withWindowUpdates(s, 4)

	rel := testUpdateRelease("0.9.9")
	s.applyUpdateState(core.UpdateState{
		State:          core.UpdateReadyToApply,
		Seq:            2,
		CurrentVersion: "0.9.8",
		CanSelfUpdate:  true,
		Release:        rel,
		Workloads:      core.UpdateActiveWorkloads{ActiveDownloads: 1},
	})

	// A failed download.state event uses refreshNone and must still clear stale update workloads.
	raw, err := json.Marshal(struct {
		Task core.DownloadTask `json:"task"`
	}{
		Task: core.DownloadTask{TaskId: "dl-1", Kind: "model", State: "failed", OutName: "qwen.gguf"},
	})
	if err != nil {
		t.Fatal(err)
	}
	evt := core.Event{Type: "download.state", Data: raw}
	if mask, all := refreshMaskForEvent(evt); all || mask != refreshNone {
		t.Fatalf("expected failed download.state to stay refreshNone, got mask=%v all=%v", mask, all)
	}
	s.ingestCoreEvents([]core.Event{evt})
	if w := s.effectiveUpdateWorkloads(); w.Any() {
		t.Fatalf("expected failed download event to clear stale workloads, got %+v", w)
	}

	// Even if a delayed update.state reintroduces a stale workload count while backend is idle,
	// clicking the header restart button refreshes against live service workloads and applies directly.
	s.applyUpdateState(core.UpdateState{
		State:          core.UpdateReadyToApply,
		Seq:            3,
		CurrentVersion: "0.9.8",
		CanSelfUpdate:  true,
		Release:        rel,
		Workloads:      core.UpdateActiveWorkloads{ActiveDownloads: 1},
	})

	applyCalls := 0
	var gotConfirmStop bool
	s.updateApplyFn = func(_ context.Context, confirmStop bool) (core.UpdateState, error) {
		applyCalls++
		gotConfirmStop = confirmStop
		return core.UpdateState{
			State:          core.UpdateApplying,
			Seq:            4,
			CurrentVersion: "0.9.8",
			CanSelfUpdate:  true,
			Release:        rel,
		}, nil
	}

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	click(t, tt, l10n.TR("update.action.restart_to_update"))
	drainUpdates(t, 1)
	settleFrames(tt)

	if applyCalls != 1 || gotConfirmStop {
		t.Fatalf("expected direct apply with confirmStop=false after download failure, got calls=%d confirmStop=%v", applyCalls, gotConfirmStop)
	}
	if s.updateDialogOpen {
		t.Fatal("expected idle restart after download failure not to open confirmation dialog")
	}
}
