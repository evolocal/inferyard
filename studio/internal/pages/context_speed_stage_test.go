package pages

import (
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestSpeedFromTaskPreservesFailedAndCancelledStage(t *testing.T) {
	cases := []struct {
		name      string
		state     string
		wireStage string
		wantPhase int
	}{
		{name: "failed_in_preparing", state: "failed", wireStage: "preparing", wantPhase: 1},
		{name: "failed_in_binding", state: "failed", wireStage: "binding", wantPhase: 2},
		{name: "failed_in_planning", state: "failed", wireStage: "planning", wantPhase: 3},
		{name: "failed_in_measuring", state: "failed", wireStage: "measuring", wantPhase: 4},
		{name: "failed_in_reading", state: "failed", wireStage: "reading", wantPhase: 5},
		{name: "failed_terminal_fallback", state: "failed", wireStage: "failed", wantPhase: 0},
		{name: "cancelled_in_preparing", state: "cancelled", wireStage: "preparing", wantPhase: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := speedFromTask(core.RunTask{
				TaskId: "cs-" + tc.name,
				Kind:   "context_speed",
				State:  tc.state,
				ContextSpeed: &core.ContextSpeedTask{
					Model:   "Qwen4-35B-A3B.gguf",
					Engine:  "llama.cpp",
					Context: 262144,
					Stage:   tc.wireStage,
				},
			})
			if got.stoppedPhase != tc.wantPhase {
				t.Fatalf("stoppedPhase = %d, want %d", got.stoppedPhase, tc.wantPhase)
			}
		})
	}
}

func TestSpeedTaskViewRendersPreparingFailureAtStep1NotStep4(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := setupFeedbackFixture(t, "benchmarks")
	s.ready.CLI.Status = "ok"
	fin := "2026-12-19T13:52:00Z"
	failedPrep := core.RunTask{
		TaskId:     "cs-prep-fail",
		Kind:       "context_speed",
		State:      "failed",
		FinishedAt: &fin,
		ContextSpeed: &core.ContextSpeedTask{
			Model:   "Qwen4-35B-A3B-UD-Q4_K_XL-00001-of-00002.gguf",
			Engine:  "llama.cpp",
			Context: 262144,
			Stage:   "preparing",
		},
		Error: &core.ApiError{
			Code:        "cli_blocked",
			Message:     l10n.TR("core.context_speed.err.resource_budget_blocked"),
			Limitations: []string{"insufficient_host_memory"},
		},
	}
	s.tasks = []core.RunTask{failedPrep}
	w := s.ensureSpeedWorkspace()
	w.selected = true
	w.typeTab, w.typeTabSeen = 1, 1
	w.current = speedFromTask(failedPrep)
	s.benchFlowOpen = true

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	if !hasTextContaining(tt, "1 / 5") {
		t.Fatalf("expected step badge '1 / 5' for failure during preparing stage, got texts=%v", tt.Texts())
	}
	if hasTextContaining(tt, "4 / 5") {
		t.Fatalf("did not expect misleading '4 / 5' badge when failure happened in preparing stage, got texts=%v", tt.Texts())
	}
}
