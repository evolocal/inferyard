package pages

import (
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestDashboardCompletionServiceBarHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	newState := func() (*viewState, core.EngineState) {
		s := testState()
		s.task.stage, s.task.runs = "done", []string{"/results/round-1"}
		s.history.StandaloneRuns = []core.RunSummary{{RunId: "round-1", Path: "/results/round-1", ModelName: ptr("Qwen3-0.6B"), Bundle: ptr("zh-core"), Status: "complete", Score: &core.RunScore{Passed: 1, Valid: 1}}}
		svc := core.EngineState{
			ServiceID: "svc-bench", State: "running", Origin: core.EngineOriginBenchmark,
			ModelName: "Qwen3-0.6B", RuntimeMemoryGB: ptr(1.6), Port: 8081,
		}
		return &s, svc
	}

	t.Run("active_service_bar_and_actions", func(t *testing.T) {
		s, svc := newState()
		s.managedServices, s.engineState = []core.EngineState{svc}, svc
		tt := t3UI(t, s.completionView, 1120, 1600)
		requireTexts(t, tt, "Qwen3-0.6B", serviceMemoryDisplay(svc), tr("dashboard.completion.service.keep_running"), tr("dashboard.completion.service.chat"), tr("dashboard.completion.service.view_services"), tr("dashboard.completion.service.stop"))
		t3ClickCheck(t, tt, tr("dashboard.completion.service.view_services"), func() bool { return s.selected == "services" })
		t3ClickCheck(t, tt, tr("dashboard.completion.service.stop"), func() bool {
			return s.pendingDestructive.kind == string(destructiveStopService) && s.pendingDestructive.id == "svc-bench"
		})
		t3ClickCheck(t, tt, tr("dashboard.completion.service.chat"), func() bool {
			return s.selected == "chat" && s.chat.selectedTargetID == "svc-svc-bench"
		})
	})

	t.Run("primary_benchmark_chat_avoids_external_fallback", func(t *testing.T) {
		s, svc := newState()
		svc.ServiceID = ""
		svc.Endpoint = "http://127.0.0.1:8081"
		s.managedServices, s.engineState = nil, svc
		s.discoveryLoaded, s.discovery = true, chatProvDiscovery(t1SSEOnce(t, nil, "unused").URL)
		tt := t3UI(t, s.completionView, 1120, 1600)
		t3ClickCheck(t, tt, tr("dashboard.completion.service.chat"), func() bool { return s.selected == "chat" })
		target := s.activeChatTarget()
		t1Must(t, target != nil && target.Kind == chatTargetLocalManaged && target.ModelName == svc.ModelName && target.ready(), "expected primary benchmark target, got %+v", target)
	})

	t.Run("hidden_without_active_service", func(t *testing.T) {
		s, _ := newState()
		tt := t3UI(t, s.completionView, 1120, 1600)
		requireNoTexts(t, tt, tr("dashboard.completion.service.chat"), tr("dashboard.completion.service.view_services"), tr("dashboard.completion.service.stop"))
	})
}
