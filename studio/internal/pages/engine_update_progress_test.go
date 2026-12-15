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
	}

	tt2 := renderThemed(func(c *ui.Context) {
		s.downloadsView(c, downloadsScopeAll)
	}, 960, 640)

	requireNoTexts(t, tt2,
		l10n.TR("downloads.polystrata.go_benchmark"),
		l10n.TR("downloads.polystrata.retry_install"),
		l10n.TR("downloads.polystrata.resume_install"),
	)
	requireRole(t, tt2, ui.RoleButton, l10n.TR("downloads.action.dismiss")+" · mlx-lm · done")
	requireRole(t, tt2, ui.RoleButton, l10n.TR("downloads.action.dismiss")+" · mlx-lm · failed")
}
