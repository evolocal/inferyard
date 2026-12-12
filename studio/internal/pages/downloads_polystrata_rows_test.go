package pages

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func polystrataStatusFor(s *viewState, task core.DownloadTask) []string {
	var parts []string
	tt := testUI(func(c *ui.Context) { parts = s.polystrataStatusParts(c, task) }, 400, 100)
	tt.Frame()
	return parts
}

func TestPolystrataDownloadingCardShowsCompactStatusWithBytes(t *testing.T) {
	s := readyState("engines")
	task := core.DownloadTask{
		TaskId: "poly-bytes", Kind: "polystrata", DisplayName: "PolyStrata Runtime", State: "downloading",
		Stage: "downloading_runtime", Step: ptr(2), StepTotal: ptr(4),
		DownloadedBytes: 25 << 20, TotalBytes: ptr(int64(100 << 20)), BytesPerSecond: ptr(float64(1 << 20)),
		StartedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}
	parts := polystrataStatusFor(s, task)
	if len(parts) != 3 {
		t.Fatalf("status parts = %q, want bytes · rate · eta", parts)
	}
	if parts[0] != "25.00 MiB / 100.00 MiB" || parts[1] != formatRate(float64(1<<20)) {
		t.Fatalf("status parts = %q", parts)
	}
	tt := testUI(func(c *ui.Context) { s.polystrataDownloadTaskCard(c, task) }, 820, 400)
	tt.Frame()
	requireTexts(t, tt, strings.Join(parts, " · "))
	requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.polystrata.cancel_install"))
	requireNoTexts(t, tt, "—")
}

func TestPolystrataDownloadingCardWithoutBytesShowsElapsed(t *testing.T) {
	s := readyState("engines")
	task := core.DownloadTask{
		TaskId: "poly-setup", Kind: "polystrata", DisplayName: "PolyStrata Runtime", State: "downloading",
		Stage: "setup_engine", Step: ptr(3), StepTotal: ptr(4),
		StartedAt:      time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339Nano),
		StageStartedAt: time.Now().Add(-2 * time.Minute).UTC().Format(time.RFC3339Nano),
	}
	parts := polystrataStatusFor(s, task)
	if want := l10n.TRf("common.elapsed.running", "duration", "2m 0"); len(parts) != 1 || !strings.HasPrefix(parts[0], want) {
		t.Fatalf("status parts = %q, want only elapsed %q", parts, want)
	}
	task.StageStartedAt = ""
	if fallback := polystrataStatusFor(s, task); len(fallback) != 1 || fallback[0] == parts[0] {
		t.Fatalf("elapsed should follow StageStartedAt, then StartedAt: stage=%q fallback=%q", parts, fallback)
	}
	for _, p := range parts {
		if strings.Contains(p, "B/s") || strings.Contains(p, " / ") || p == "—" {
			t.Fatalf("no-byte status leaked byte fields: %q", parts)
		}
	}
}

func TestPolystrataProgressBarPrefersOverallPercent(t *testing.T) {
	var ratio float64
	task := core.DownloadTask{Kind: "polystrata", State: "downloading", Stage: "setup_engine", Percent: ptr(80.0), OverallPercent: ptr(55.0)}
	tt := testUI(func(c *ui.Context) { ratio, _ = polystrataProgressBarValues(c, task) }, 200, 100)
	tt.Frame()
	if ratio < 0.549 || ratio > 0.551 {
		t.Fatalf("progress ratio = %v, want overall 0.55", ratio)
	}
}

func TestPolystrataLiveCaptionAndLogToggle(t *testing.T) {
	s := readyState("engines")
	logPath := filepath.Join(t.TempDir(), "install.log")
	if err := os.WriteFile(logPath, []byte("resolving deps\ninstalled 12 of 40 packages\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	task := core.DownloadTask{
		TaskId: "poly-log", Kind: "polystrata", DisplayName: "PolyStrata Runtime", State: "downloading",
		Stage: "setup_engine", LogPath: ptr(logPath),
	}
	tt := testUI(func(c *ui.Context) { s.polystrataDownloadTaskCard(c, task) }, 820, 600)
	tt.Frame()
	requireTexts(t, tt, "installed 12 of 40 packages", l10n.TR("downloads.polystrata.log.title"))
	task.Detail = ptr("Installing torch 2.5.1")
	tt.Frame()
	requireTexts(t, tt, "Installing torch 2.5.1")
	click(t, tt, l10n.TR("downloads.polystrata.log.view"))
	tt.Frame()
	settleMotion(tt)
	requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.polystrata.log.hide"))
}

func TestPolystrataDoneRowIsCompactAndDismissable(t *testing.T) {
	s := readyState("engines")
	task := core.DownloadTask{
		TaskId: "poly-done", Kind: "polystrata", DisplayName: "PolyStrata Runtime", State: "done",
		Stage: "verifying_installation", Step: ptr(4), StepTotal: ptr(4), Percent: ptr(100.0),
		Detail: ptr("Registering and verifying engine installation"),
	}
	s.downloads = []core.DownloadTask{task}
	tt := testUI(func(c *ui.Context) { s.downloadsView(c, downloadsScopeAll) }, 820, 400)
	tt.Frame()
	settleMotion(tt)
	requireTexts(t, tt, l10n.TR("downloads.badge.installed"))
	requireNoTexts(t, tt, "Registering and verifying engine installation", "—")
	requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.polystrata.go_benchmark"))
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("downloads.polystrata.retry_install"))
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("downloads.polystrata.cancel_install"))
	click(t, tt, l10n.TR("downloads.action.dismiss")+" · "+task.DisplayName)
	tt.Frame()
	if !s.isDownloadDismissed(task) {
		t.Fatal("done PolyStrata task was not dismissed")
	}
	settleMotion(tt)
	requireTexts(t, tt, l10n.TR("downloads.tasks.empty"))
}

func TestPolystrataFailedRowMarksFailedPhase(t *testing.T) {
	s := readyState("engines")
	task := core.DownloadTask{
		TaskId: "poly-failed", Kind: "polystrata", DisplayName: "PolyStrata Runtime", State: "failed",
		Stage: "setup_engine",
		Error: &core.ApiError{Code: "cli_failed", Message: "uv sync failed", Details: map[string]any{"failure_stage": "setup_engine"}},
	}
	if got := polystrataFailedPhaseIndex(task); got != 2 {
		t.Fatalf("failed phase index = %d, want setup (2)", got)
	}
	tt := testUI(func(c *ui.Context) { s.polystrataDownloadTaskCard(c, task) }, 820, 500)
	tt.Frame()
	settleMotion(tt)
	requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.polystrata.retry_install"))
	requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.action.dismiss")+" · "+task.DisplayName)
	requireTexts(t, tt, l10n.TR("downloads.polystrata.phase.setup"))
	requireAccessName(t, tt, l10n.TR("downloads.polystrata.phase_row_label"))
}

func TestModelsPageHidesEngineInstallsAndSidebarShowsActivity(t *testing.T) {
	s := readyState("models")
	s.downloads = []core.DownloadTask{
		{TaskId: "poly-run", Kind: "polystrata", DisplayName: "PolyStrata Runtime", State: "downloading", Stage: "setup_engine"},
		{TaskId: "model-run", Kind: "model", DisplayName: "Qwen3-8B", OutName: "qwen3", State: "downloading", TotalBytes: ptr(int64(1 << 30)), DownloadedBytes: 1 << 20},
	}
	models := testUI(func(c *ui.Context) { s.renderActiveDownloadsCard(c, downloadsScopeModels) }, 900, 500)
	models.Frame()
	settleMotion(models)
	requireNoTexts(t, models, "PolyStrata Runtime")
	requireFind(t, models, "Qwen3-8B")

	engines := testUI(func(c *ui.Context) { s.renderActiveDownloadsCard(c, downloadsScopeAll) }, 900, 700)
	engines.Frame()
	settleMotion(engines)
	requireTexts(t, engines, "PolyStrata Runtime")

	if n := s.activeEngineInstallCount(); n != 1 {
		t.Fatalf("active engine installs = %d, want 1", n)
	}
	var engineActivity, modelActivity string
	tt := testUI(func(c *ui.Context) {
		engineActivity, modelActivity = s.sidebarNavActivity(c, "engines"), s.sidebarNavActivity(c, "models")
	}, 200, 100)
	tt.Frame()
	if engineActivity == "" || modelActivity != "" {
		t.Fatalf("sidebar activity engines=%q models=%q", engineActivity, modelActivity)
	}
}
