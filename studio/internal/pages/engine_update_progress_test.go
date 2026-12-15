package pages

import (
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestEngineUpdateTaskCardShowsGuidedStepperProgressAndLiveDetail(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	step, stepTotal := 2, len(core.VenvEngineUpdateStages)
	pct, overall := 50.0, 45.0
	detail := "Downloaded mlx-lm (2/4)"

	s := &viewState{}
	s.downloads = []core.DownloadTask{{
		TaskId:         "upd-mlx-1",
		Kind:           "engine_update",
		DisplayName:    "mlx-lm · 0.31.1 -> 0.32.2",
		OutName:        "mlx-lm-0.31.1",
		State:          "downloading",
		Stage:          "installing_packages",
		Step:           &step,
		StepTotal:      &stepTotal,
		Percent:        &pct,
		OverallPercent: &overall,
		Detail:         &detail,
		StartedAt:      "2026-12-15T10:00:00Z",
	}}

	tt := renderThemed(func(c *ui.Context) {
		s.downloadsView(c, downloadsScopeAll)
	}, 960, 480)

	requireTexts(t, tt,
		"mlx-lm · 0.31.1 -> 0.32.2",
		l10n.TR("downloads.kind.engine_update"),
		l10n.TR("downloads.stage.preparing_uv"),
		l10n.TR("downloads.stage.installing_packages"),
		l10n.TR("downloads.stage.verifying_installation"),
		detail,
		l10n.TR("downloads.polystrata.cancel_install"),
	)
	bar := requireRole(t, tt, ui.RoleProgress, l10n.TR("downloads.progress.install_label"))
	if bar.Now < 0.44 || bar.Now > 0.46 {
		t.Fatalf("expected progress bar value near 0.45, got %v", bar.Now)
	}

	s.downloads = []core.DownloadTask{
		{
			TaskId:      "upd-mlx-done",
			Kind:        "engine_update",
			DisplayName: "mlx-lm · done",
			OutName:     "mlx-lm-done",
			State:       "done",
		},
		{
			TaskId:      "upd-mlx-failed",
			Kind:        "engine_update",
			DisplayName: "mlx-lm · failed",
			OutName:     "mlx-lm-failed",
			State:       "failed",
			Step:        &step,
			StepTotal:   &stepTotal,
			Error:       &core.ApiError{Code: "engine_upgrade_failed", Message: "upgrade failed"},
		},
		{
			TaskId:      "upd-mlx-cancelled",
			Kind:        "engine_update",
			DisplayName: "mlx-lm · cancelled",
			OutName:     "mlx-lm-cancelled",
			State:       "cancelled",
			Step:        &step,
			StepTotal:   &stepTotal,
		},
	}

	tt2 := renderThemed(func(c *ui.Context) {
		s.downloadsView(c, downloadsScopeAll)
	}, 960, 720)

	requireNoTexts(t, tt2,
		l10n.TR("downloads.polystrata.go_benchmark"),
		l10n.TR("downloads.polystrata.retry_install"),
		l10n.TR("downloads.polystrata.resume_install"),
	)
	requireRole(t, tt2, ui.RoleButton, l10n.TR("downloads.action.dismiss")+" · mlx-lm · done")
	requireRole(t, tt2, ui.RoleButton, l10n.TR("downloads.action.dismiss")+" · mlx-lm · failed")
	requireRole(t, tt2, ui.RoleButton, l10n.TR("downloads.action.dismiss")+" · mlx-lm · cancelled")
}

func TestEngineUpdateBannerMatchesOverallPercentAcrossPhases(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))

	step2, step3, stepTotal := 2, 3, len(core.VenvEngineUpdateStages)
	inPhaseDone, overall85 := 100.0, 85.0
	const title = "mlx-lm · 0.31.1 -> 0.32.2"

	cases := []struct {
		name string
		task core.DownloadTask
	}{
		{
			name: "pip installed finished while overall is 85%",
			task: core.DownloadTask{
				TaskId: "upd-banner-1", Kind: "engine_update", DisplayName: title, OutName: "mlx-lm-0.31.1",
				State: "downloading", Stage: "installing_packages", Step: &step2, StepTotal: &stepTotal,
				Percent: &inPhaseDone, OverallPercent: &overall85, StartedAt: "2026-12-15T10:00:00Z",
			},
		},
		{
			name: "verifying phase has nil in-phase percent while overall stays 85%",
			task: core.DownloadTask{
				TaskId: "upd-banner-2", Kind: "engine_update", DisplayName: title, OutName: "mlx-lm-0.31.1",
				State: "downloading", Stage: "verifying_installation", Step: &step3, StepTotal: &stepTotal,
				Percent: nil, OverallPercent: &overall85, StartedAt: "2026-12-15T10:00:00Z",
			},
		},
	}

	wantBanner := l10n.TRf("downloads.banner.installing_engine_pct", "names", title, "percent", "85")
	badBanner := l10n.TRf("downloads.banner.installing_engine_pct", "names", title, "percent", "100")

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := &viewState{downloads: []core.DownloadTask{tc.task}}
			ttBanner := renderThemed(func(c *ui.Context) {
				s.renderActiveEngineInstallsBanner(c)
			}, 960, 200)
			requireTexts(t, ttBanner, wantBanner)
			requireNoTexts(t, ttBanner, badBanner)

			ttCard := renderThemed(func(c *ui.Context) {
				s.downloadsView(c, downloadsScopeAll)
			}, 960, 480)
			bar := requireRole(t, ttCard, ui.RoleProgress, l10n.TR("downloads.progress.install_label"))
			if bar.Now < 0.84 || bar.Now > 0.86 {
				t.Fatalf("expected Engines progress bar near 0.85, got %v", bar.Now)
			}
		})
	}
}
