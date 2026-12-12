package pages

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestManagedEngineInstallUsesGuidedRow(t *testing.T) {
	s := readyState("engines")
	task := core.DownloadTask{
		TaskId: "vllm-managed", Kind: "engine", DisplayName: "vLLM · 0.9.2", OutName: "vllm-0.9.2",
		RequestedSourceUrl: "vllm:0.9.2:cpu", SourceUrl: "https://example.invalid/vllm.whl",
		State: "downloading", Stage: "installing_packages", Step: ptr(3), StepTotal: ptr(4),
		Percent: ptr(30.0), OverallPercent: ptr(41.0), Detail: ptr("Installed 12/40 packages"),
		StartedAt:      time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339Nano),
		StageStartedAt: time.Now().Add(-90 * time.Second).UTC().Format(time.RFC3339Nano),
	}
	if !core.IsManagedEngineInstallTask(task) || core.IsManagedEngineInstallTask(core.DownloadTask{Kind: "engine", RequestedSourceUrl: "https://example.invalid/llama.zip"}) {
		t.Fatal("managed engine install predicate mismatch")
	}
	var ratio float64
	tt := testUI(func(c *ui.Context) {
		ratio, _ = polystrataProgressBarValues(c, task)
		s.downloadTaskCard(c, task)
	}, 900, 400)
	tt.Frame()
	if ratio < 0.409 || ratio > 0.411 {
		t.Fatalf("bar ratio = %v, want overall 0.41", ratio)
	}
	requireTexts(t, tt, "Installed 12/40 packages", l10n.TR("downloads.stage.installing_packages"), l10n.TR("downloads.badge.installing"))
	requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.polystrata.cancel_install"))
	requireNoTexts(t, tt, "0 B")

	task.State, task.OverallPercent, task.Detail = "done", ptr(100.0), ptr("Registering engine")
	s.downloads = []core.DownloadTask{task}
	tt.Frame()
	settleMotion(tt)
	requireTexts(t, tt, l10n.TR("downloads.badge.installed"))
	requireNoTexts(t, tt, "Registering engine", l10n.TR("downloads.engine_archive.done"))
	requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.action.dismiss")+" · "+task.DisplayName)
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("downloads.polystrata.go_benchmark"))
}

func TestGuidedInstallHidesLogToggleUntilLogHasContent(t *testing.T) {
	s := readyState("engines")
	logPath := filepath.Join(t.TempDir(), ".inferyard-setup.log")
	task := core.DownloadTask{TaskId: "poly-nolog", Kind: "polystrata", DisplayName: "PolyStrata", State: "downloading", Stage: "setup_engine", LogPath: ptr(logPath)}
	tt := testUI(func(c *ui.Context) { s.polystrataDownloadTaskCard(c, task) }, 820, 400)
	tt.Frame()
	requireNoRole(t, tt, ui.RoleButton, l10n.TR("downloads.polystrata.log.view"))
	if err := os.WriteFile(logPath, []byte("uv sync\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.logTails = logTailCache{}
	tt.Frame()
	requireRole(t, tt, ui.RoleButton, l10n.TR("downloads.polystrata.log.view"))
}

func TestDownloadEntriesRouteToPageShowingTask(t *testing.T) {
	engineTask := core.DownloadTask{TaskId: "poly", Kind: "polystrata", DisplayName: "PolyStrata", State: "downloading", Stage: "setup_engine"}
	modelTask := core.DownloadTask{TaskId: "m", Kind: "model", DisplayName: "Qwen3-8B", OutName: "qwen", State: "downloading"}
	for _, tc := range []struct {
		tasks []core.DownloadTask
		want  string
	}{{[]core.DownloadTask{engineTask}, "engines"}, {[]core.DownloadTask{modelTask}, "models"}, {[]core.DownloadTask{engineTask, modelTask}, "overview"}} {
		s := readyState("benchmarks")
		s.downloads = tc.tasks
		if got := s.downloadsPage(); got != tc.want {
			t.Fatalf("downloadsPage(%d tasks) = %q, want %q", len(tc.tasks), got, tc.want)
		}
	}

	// Benchmark prepare "View install progress" follows a running engine install to Engines.
	s := readyState("benchmarks")
	s.downloads = []core.DownloadTask{engineTask}
	tt := testUI(s.taskAssetsView, 900, 500)
	tt.Frame()
	click(t, tt, l10n.TR("onboarding.assets.view_install"))
	tt.Frame()
	if s.selected != "engines" {
		t.Fatalf("view install routed to %q, want engines", s.selected)
	}

	// Strata failure notification "View & Retry" opens Engines, where the task is listed.
	s = readyState("overview")
	s.ingestDownloadStateEvent(core.DownloadTask{TaskId: "strata-1", Kind: core.ManagedStrataInstallMode, OutName: "strata", State: "failed"})
	var primary *notificationAction
	for _, n := range s.notifs.items {
		if n.Key == "dl:strata-1:failed" {
			primary = n.Primary
		}
	}
	if primary == nil {
		t.Fatal("missing Strata failure notification")
	}
	primary.OnClick()
	if s.selected != "engines" {
		t.Fatalf("Strata failure action routed to %q, want engines", s.selected)
	}
}
