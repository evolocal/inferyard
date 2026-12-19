package pages

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestEngineUpgradeFailureCardOpensFeedbackWithLogTail(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := setupFeedbackFixture(t, "engines")
	signInSharer(t, "dev_alice")

	fin := "2026-12-19T14:00:00Z"
	step, stepTotal := 2, 3
	s.downloads = []core.DownloadTask{{
		TaskId:      "dl-omlx-upgrade-1",
		Kind:        "engine_update",
		DisplayName: "oMLX · 0.8.5 -> 0.8.7",
		State:       "failed",
		Stage:       "installing_packages",
		Step:        &step,
		StepTotal:   &stepTotal,
		SourceUrl:   "https://github.com/jundot/omlx/releases/tag/v0.8.7",
		OutName:     "omlx",
		StartedAt:   "2026-12-19T13:59:00Z",
		FinishedAt:  &fin,
		Error: &core.ApiError{
			Code:    "engine_upgrade_failed",
			Message: "更新引擎失败，请查看详情或稍后重试。",
			Details: map[string]any{
				"log_tail": "error: Failed to download /Users/alice/.cache/omlx wheel Bearer sk-secret12345",
			},
		},
	}}

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	click(t, tt, l10n.TR("feedback.action.report_issue"))
	settleFrames(tt)

	if !s.feedbackDialog.open {
		t.Fatal("expected feedback dialog to open from failed engine_update card")
	}
	p := s.feedbackDialog.buildPayload()
	if p.ErrorCode != "engine_upgrade_failed" {
		t.Fatalf("ErrorCode = %q, want engine_upgrade_failed", p.ErrorCode)
	}
	if p.Diagnostics == nil || !strings.Contains(p.Diagnostics.LogTail, "~/") ||
		strings.Contains(p.Diagnostics.LogTail, "alice") ||
		strings.Contains(p.Diagnostics.LogTail, "sk-secret12345") {
		t.Fatalf("unexpected redacted log_tail in feedback diagnostics: %+v", p.Diagnostics)
	}
}

func TestDownloadErrorForTaskFallsBackToLogPathSnippet(t *testing.T) {
	s := setupFeedbackFixture(t, "downloads")
	logFile := filepath.Join(t.TempDir(), "install.log")
	if err := os.WriteFile(logFile, []byte("step 1 ok\nfatal: uv pip failed for omlx\n"), 0o600); err != nil {
		t.Fatalf("write log file: %v", err)
	}
	task := core.DownloadTask{
		TaskId:  "dl-log-fallback",
		Kind:    "engine",
		State:   "failed",
		LogPath: &logFile,
		Error: &core.ApiError{
			Code:    "engine_install_failed",
			Message: "install failed",
		},
	}
	enriched := s.downloadErrorForTask(task)
	if enriched == nil {
		t.Fatal("expected non-nil enriched error")
	}
	if got := stringDetail(enriched.Details, "log_tail"); !strings.Contains(got, "fatal: uv pip failed for omlx") {
		t.Fatalf("expected LogPath snippet in log_tail, got %q", got)
	}
	if task.Error.Details != nil {
		t.Fatalf("expected original task.Error.Details untouched, got %+v", task.Error.Details)
	}
}

func TestContextSpeedFailureCardOpensFeedbackWithDiagnostics(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := setupFeedbackFixture(t, "benchmarks")
	s.ready.CLI.Status = "ok"
	signInSharer(t, "dev_alice")

	fin := "2026-12-19T14:05:00Z"
	started := "2026-12-19T14:04:00Z"
	failedTask := core.RunTask{
		TaskId:     "speed-fail-1",
		Kind:       "context_speed",
		State:      "failed",
		Backend:    "metal",
		StartedAt:  &started,
		FinishedAt: &fin,
		ContextSpeed: &core.ContextSpeedTask{
			Model:   "Qwen3-32B-Q4_K_M.gguf",
			Engine:  "llama.cpp",
			Context: 65536,
			Stage:   "failed",
		},
		Error: &core.ApiError{
			Code:        "engine_start_failed",
			Message:     "Engine failed to start",
			Limitations: []string{"context_budget_exceeded"},
			Details: map[string]any{
				"log_tail": "ggml_metal_buffer: allocation failed for /Users/alice/models/qwen.gguf",
			},
		},
	}
	s.tasks = []core.RunTask{failedTask}
	w := s.ensureSpeedWorkspace()
	w.selected = true
	w.typeTab, w.typeTabSeen = 1, 1
	w.current = speedFromTask(failedTask)
	s.benchFlowOpen = true

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	click(t, tt, l10n.TR("feedback.action.report_issue"))
	settleFrames(tt)

	if !s.feedbackDialog.open {
		t.Fatal("expected feedback dialog to open from failed context-speed banner")
	}
	p := s.feedbackDialog.buildPayload()
	if p.ErrorCode != "engine_start_failed" {
		t.Fatalf("ErrorCode = %q, want engine_start_failed", p.ErrorCode)
	}
	if p.Diagnostics == nil || len(p.Diagnostics.Limitations) != 1 || p.Diagnostics.Limitations[0] != "context_budget_exceeded" {
		t.Fatalf("expected limitations preserved in diagnostics, got %+v", p.Diagnostics)
	}
	if !strings.Contains(p.Diagnostics.LogTail, "ggml_metal_buffer") || strings.Contains(p.Diagnostics.LogTail, "alice") {
		t.Fatalf("unexpected redacted log_tail: %q", p.Diagnostics.LogTail)
	}
}

func TestGeneralFeedbackAutoAttachesRecentFailureOnlyForBugCategory(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupFeedbackFixture(t, "settings")
	signInSharer(t, "dev_alice")

	fin := "2026-12-19T14:10:00Z"
	s.downloads = []core.DownloadTask{{
		TaskId:      "dl-omlx-fail",
		Kind:        "engine_update",
		DisplayName: "oMLX · 0.8.5 -> 0.8.7",
		State:       "failed",
		SourceUrl:   "https://github.com/jundot/omlx/releases/tag/v0.8.7",
		StartedAt:   "2026-12-19T14:09:00Z",
		FinishedAt:  &fin,
		Error: &core.ApiError{
			Code:    "engine_upgrade_failed",
			Message: "upgrade failed",
			Details: map[string]any{"log_tail": "git clone https://github.com/ml-explore/mlx-lm timed out"},
		},
	}}

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	s.openFeedbackDialogGeneral()
	settleFrames(tt)

	if s.feedbackDialog.title != "" {
		t.Fatalf("general feedback should not prefill user title, got %q", s.feedbackDialog.title)
	}
	bugPayload := s.feedbackDialog.buildPayload()
	if bugPayload.ErrorCode != "engine_upgrade_failed" || bugPayload.Diagnostics == nil ||
		!strings.Contains(bugPayload.Diagnostics.LogTail, "timed out") {
		t.Fatalf("expected bug general feedback to attach recent error diagnostics, got %+v", bugPayload)
	}

	// Switching category away from bug must drop inferred error fields from both preview and payload.
	click(t, tt, l10n.TR("feedback.category.feature"))
	settleFrames(tt)
	featPayload := s.feedbackDialog.buildPayload()
	if featPayload.ErrorCode != "" || (featPayload.Diagnostics != nil && (featPayload.Diagnostics.ErrorCode != "" || featPayload.Diagnostics.LogTail != "")) {
		t.Fatalf("expected non-bug category to strip inferred error diagnostics, got %+v", featPayload)
	}

	// Switching back to bug restores the inferred error context.
	click(t, tt, l10n.TR("feedback.category.bug"))
	settleFrames(tt)
	restored := s.feedbackDialog.buildPayload()
	if restored.ErrorCode != "engine_upgrade_failed" || restored.Diagnostics == nil ||
		!strings.Contains(restored.Diagnostics.LogTail, "timed out") {
		t.Fatalf("expected switching back to bug to restore inferred diagnostics, got %+v", restored)
	}

	// Once a newer download succeeds for the same source (newest-first ordering in Studio), stale failure is no longer attached.
	doneFin := "2026-12-19T14:15:00Z"
	s.downloads = append([]core.DownloadTask{{
		TaskId:      "dl-omlx-ok",
		Kind:        "engine_update",
		DisplayName: "oMLX · 0.8.5 -> 0.8.7",
		State:       "done",
		SourceUrl:   "https://github.com/jundot/omlx/releases/tag/v0.8.7",
		StartedAt:   "2026-12-19T14:14:00Z",
		FinishedAt:  &doneFin,
	}}, s.downloads...)
	s.openFeedbackDialogGeneral()
	clean := s.feedbackDialog.buildPayload()
	if clean.ErrorCode != "" || (clean.Diagnostics != nil && clean.Diagnostics.ErrorCode != "") {
		t.Fatalf("expected resolved download failure not to attach to general feedback, got %+v", clean)
	}
	if clean.Category != community.FeedbackCategoryBug {
		t.Fatalf("Category = %q, want bug", clean.Category)
	}
}

func TestRemoteDownloadFailureRowOpensFeedbackAttributedToRemoteNode(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupRemoteFeedbackNodesFixture(t)
	signInSharer(t, "dev_remote")

	fin := "2026-12-19T14:20:00Z"
	s.nodes.snapshots[1].Downloads = []core.RemoteDownloadTask{{
		TaskID:     "remote-dl-fail-1",
		Kind:       "engine_update",
		Title:      "vLLM · 0.9.1 -> 0.9.2",
		State:      "failed",
		StartedAt:  "2026-12-19T14:19:00Z",
		FinishedAt: &fin,
		Error: &core.ApiError{
			Code:    "engine_upgrade_failed",
			Message: "Remote wheel upgrade failed",
			Details: map[string]any{"log_tail": "error: connection reset on C:\\Users\\bob\\wheel.whl"},
		},
	}}

	tt := renderThemed(func() {
		s.renderRemoteDownloadsCard(s.nodes.snapshots[1], s.nodes.snapshots[1].Downloads)
		s.renderFeedbackDialog()
	}, 1120, 820)
	settleFrames(tt)

	click(t, tt, l10n.TR("feedback.action.report_issue"))
	settleFrames(tt)

	if !s.feedbackDialog.open {
		t.Fatal("expected feedback dialog to open from remote download failure row")
	}
	p := s.feedbackDialog.buildPayload()
	if p.ErrorCode != "engine_upgrade_failed" || p.OSPlatform != "windows/amd64" {
		t.Fatalf("unexpected remote download feedback attribution: code=%q platform=%q", p.ErrorCode, p.OSPlatform)
	}
	if p.Diagnostics == nil || !strings.Contains(p.Diagnostics.LogTail, "connection reset") || strings.Contains(p.Diagnostics.LogTail, "bob") {
		t.Fatalf("unexpected redacted remote download log_tail: %+v", p.Diagnostics)
	}
}

