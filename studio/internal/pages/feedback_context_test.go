package pages

import (
	"encoding/json"
	"strings"
	"testing"

	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func mustJSONRaw(t *testing.T, v any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal event payload: %v", err)
	}
	return raw
}

func TestGeneralFeedbackCapturesSceneContextWithoutErrorsOrLeakedReason(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := setupFeedbackFixture(t, "benchmarks")
	s.ready.CLI.Status = "ok"
	proxy := "http://127.0.0.1:7890"
	s.settings.Effective.DownloadSource = core.DownloadSourceModelScope
	s.settings.Effective.DownloadProxy = &proxy
	s.settings.Effective.UseHFMirror = true
	s.settings.Effective.HFEndpointSource = core.HFEndpointSourceMirrorSetting

	ctxLen := int64(131072)
	s.registry.Engines = []core.EngineAsset{{
		Name:        "omlx-0.8.5",
		Family:      "omlx",
		Kind:        "local_installation",
		InstallMode: "managed_venv",
		Version:     "0.8.5",
	}}
	s.registry.Models = []core.ModelAsset{{
		Name:          "Qwen3-32B-Q4_K_M.gguf",
		Format:        "gguf",
		ContextLength: &ctxLen,
		Available:     true,
	}}
	s.engine = "omlx-0.8.5"
	s.model = "Qwen3-32B-Q4_K_M.gguf"
	w := s.ensureSpeedWorkspace()
	w.selected = true
	w.context = 65536
	w.current = &speedTask{
		id:        "speed-err-1",
		stage:     speedFailed,
		completed: 1,
		reason:    "fork/exec /Volumes/TeamArea/alpha/llama-server: permission denied",
		apiErr:    &core.ApiError{Code: "engine_start_failed", Message: "failed"},
	}
	s.engineState = core.EngineState{State: "running", Family: "omlx"}

	s.openFeedbackDialogGeneral()
	// Switch to non-bug category so inferred error is stripped; base scene context must NOT leak cur.reason.
	s.feedbackDialog.category = community.FeedbackCategoryFeature
	p := s.feedbackDialog.buildPayload()
	if p.ErrorCode != "" {
		t.Fatalf("expected empty ErrorCode in feature category, got %q", p.ErrorCode)
	}
	if p.Diagnostics == nil || len(p.Diagnostics.Context) == 0 {
		t.Fatalf("expected non-empty scene context in diagnostics, got %+v", p.Diagnostics)
	}
	ctx := p.Diagnostics.Context
	if ctx["target_node"] != "local" || ctx["page"] != "benchmarks" || ctx["subtab"] != "context_speed" {
		t.Fatalf("unexpected page context: %+v", ctx)
	}
	if ctx["selected_engine_family"] != "omlx" || ctx["selected_engine_kind"] != "local_installation" || ctx["selected_model_format"] != "gguf" {
		t.Fatalf("unexpected engine/model selection context: %+v", ctx)
	}
	if ctx["download_source"] != core.DownloadSourceModelScope || ctx["proxy_configured"] != true || ctx["hf_mirror_mode"] != "setting" {
		t.Fatalf("unexpected network context: %+v", ctx)
	}
	if block, _ := ctx["speed_block_reason"].(string); block == "" {
		t.Fatalf("expected speed_block_reason captured for non-error local-engine block, got %+v", ctx)
	}
	if _, leakedReason := ctx["speed_task_reason"]; leakedReason {
		t.Fatalf("free-text speed_task_reason must not be emitted into scene context: %+v", ctx)
	}
	if raw, _ := json.Marshal(p); strings.Contains(string(raw), "/Volumes/TeamArea") {
		t.Fatalf("feature payload leaked free-text error path: %s", string(raw))
	}
	if ctx["engine_service_state"] != "running" || ctx["engine_service_family"] != "omlx" {
		t.Fatalf("unexpected service state context: %+v", ctx)
	}
}

func TestFeedbackBreadcrumbsIgnoreDynamicToastTextAndMatchRealWireContracts(t *testing.T) {
	s := setupFeedbackFixture(t, "overview")
	s.navigateToNow("engines", "")
	s.navigateToNow("engines", "") // consecutive identical navigation must collapse
	s.enqueueStatusToast("private-lab-687.local is online.")
	s.enqueueStatusToast("Added /Volumes/TeamArea/models")
	s.enqueueErrorToast("Failed on /Volumes/TeamArea/models")

	exitCode := 137
	s.recordBusEventsForFeedback([]core.Event{
		{Type: "chat.updated", Data: mustJSONRaw(t, map[string]any{"text": "private prompt"})},
		{Type: "device.memory", Data: mustJSONRaw(t, map[string]any{"used": 123})},
		{Type: "download.state", Data: mustJSONRaw(t, map[string]any{
			"task": core.DownloadTask{Kind: "engine_update", State: "downloading", Stage: "installing_packages"},
		})},
		{Type: "download.state", Data: mustJSONRaw(t, map[string]any{
			"task": core.DownloadTask{Kind: "engine_update", State: "downloading", Stage: "installing_packages"},
		})},
		{Type: "engine.state", Data: mustJSONRaw(t, map[string]any{
			"engine": core.EngineState{Family: "omlx", State: "running"},
		})},
		{Type: "run.state", Data: mustJSONRaw(t, map[string]any{
			"task": core.RunTask{
				Kind:         "context_speed",
				State:        "running",
				ContextSpeed: &core.ContextSpeedTask{Stage: "binding"},
			},
		})},
		{Type: "service.exited", Data: mustJSONRaw(t, map[string]any{
			"notice": core.ServiceExitNotice{Hint: core.ExitHintOOM, ExitCode: &exitCode},
		})},
	})

	s.openFeedbackDialogGeneral()
	p := s.feedbackDialog.buildPayload()
	if p.Diagnostics == nil || len(p.Diagnostics.RecentEvents) != 6 {
		t.Fatalf("expected 6 deduplicated non-noisy breadcrumbs, got %v", p.Diagnostics)
	}
	joined := strings.Join(p.Diagnostics.RecentEvents, "\n")
	for _, want := range []string{
		"nav: engines",
		"toast.error",
		"download: engine_update downloading installing_packages",
		"engine: omlx running",
		"run: context_speed running binding",
		"service.exited: oom exit=137",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing breadcrumb %q in:\n%s", want, joined)
		}
	}
	for _, forbidden := range []string{"private-lab-687.local", "/Volumes/TeamArea", "private prompt", "device.memory"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("breadcrumb leaked forbidden string %q in:\n%s", forbidden, joined)
		}
	}
}

func TestFeedbackBreadcrumbsIsolateNodesAcrossSwitchAndBackgroundEvents(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupRemoteFeedbackNodesFixture(t)
	s.nodes.setActiveNodeFn = func(string) *core.ApiError { return nil }

	// Active node starts as Windows (testWinNodeID); record a remote job event.
	s.recordBusEventsForFeedback([]core.Event{
		{Type: "node.job.updated", Data: mustJSONRaw(t, map[string]any{
			"node_id": testWinNodeID,
			"job": core.RunTask{
				Kind:         "context_speed",
				State:        "running",
				ContextSpeed: &core.ContextSpeedTask{Stage: "measuring"},
			},
		})},
		{Type: "node.job.updated", Data: mustJSONRaw(t, map[string]any{
			"node_id":  testWinNodeID,
			"job_id":   "j1",
			"progress": map[string]any{"completed": 1},
		})},
	})

	// Switch to local via the real switcher, then receive a background remote failure event.
	s.selectViewNode(core.LocalNodeID)
	s.recordBusEventsForFeedback([]core.Event{
		{Type: "node.job.updated", Data: mustJSONRaw(t, map[string]any{
			"node_id": testWinNodeID,
			"job": core.RunTask{
				Kind:         "context_speed",
				State:        "failed",
				ContextSpeed: &core.ContextSpeedTask{Stage: "measuring"},
				Error:        &core.ApiError{Code: "engine_start_failed"},
			},
		})},
		{Type: "node.service.exited", Data: mustJSONRaw(t, map[string]any{
			"node_id": testWinNodeID,
			"notice":  core.ServiceExitNotice{Hint: core.ExitHintOOM},
		})},
	})

	// Local feedback must ONLY contain local breadcrumbs (zero remote jobs or exits).
	s.openFeedbackDialogGeneral()
	localPayload := s.feedbackDialog.buildPayload()
	localJoined := strings.Join(localPayload.Diagnostics.RecentEvents, "\n")
	if !strings.Contains(localJoined, "node.switched: local") {
		t.Fatalf("expected local node.switched breadcrumb, got:\n%s", localJoined)
	}
	if strings.Contains(localJoined, "node.job") || strings.Contains(localJoined, "node.service.exited") || strings.Contains(localJoined, testWinNodeID) {
		t.Fatalf("local feedback mixed remote node events:\n%s", localJoined)
	}

	// Switching back to Windows surfaces Windows-only breadcrumbs without leaking node_id or local events.
	s.selectViewNode(testWinNodeID)
	s.openFeedbackDialogGeneral()
	winPayload := s.feedbackDialog.buildPayload()
	winJoined := strings.Join(winPayload.Diagnostics.RecentEvents, "\n")
	for _, want := range []string{
		"node.job: context_speed running measuring",
		"node.job: context_speed failed measuring err=engine_start_failed",
		"node.service.exited: oom",
		"node.switched: remote",
	} {
		if !strings.Contains(winJoined, want) {
			t.Fatalf("missing remote breadcrumb %q in:\n%s", want, winJoined)
		}
	}
	if strings.Contains(winJoined, testWinNodeID) || strings.Contains(winJoined, "node.switched: local") {
		t.Fatalf("remote feedback leaked raw node_id or local event:\n%s", winJoined)
	}
}

func TestActiveRemoteSpeedPageContextCapturesBlockReasonAndSelection(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	s := setupRemoteFeedbackNodesFixture(t)
	s.selected = "benchmarks"

	// Populate active remote Windows node (snapshots[1]) with scanned llama.cpp + GGUF + active running job.
	s.nodes.snapshots[1].AssetsSnapshot = core.AssetsState{
		Snapshot: testNodeAssetsJSON(`D:\InferYard\workspace\models`,
			[]inferyard.ScannedModel{{
				Name:          "Qwen3-8B-Q4_K_M",
				Format:        "gguf",
				Available:     true,
				ContextLength: ptr(int64(131072)),
				Path:          `D:\InferYard\workspace\models\Qwen3-8B-Q4_K_M.gguf`,
			}},
			[]inferyard.ScannedEngine{{
				Path:         `D:\InferYard\workspace\engines\llama-cpp-b8512\llama-server.exe`,
				Family:       "llama-cpp",
				Version:      "b8512",
				Distribution: "b8512-cuda",
				InstallMode:  "binary",
				Managed:      ptr(true),
			}},
		),
	}
	s.nodes.snapshots[1].Jobs = []core.RemoteNodeJob{{
		Task: core.RunTask{TaskId: "rem-job-1", Kind: "benchmark", State: "running"},
	}}
	reg := s.activeRegistry()
	if len(reg.Engines) == 0 || len(reg.Models) == 0 {
		t.Fatalf("expected active remote registry populated, got engines=%d models=%d", len(reg.Engines), len(reg.Models))
	}
	s.engine = reg.Engines[0].Name
	s.model = reg.Models[0].Name
	w := s.ensureSpeedWorkspace()
	w.selected = true
	w.context = 65536

	s.openFeedbackDialogGeneral()
	p := s.feedbackDialog.buildPayload()
	if p.Diagnostics == nil || p.Diagnostics.Context == nil {
		t.Fatalf("expected active remote speed context, got %+v", p.Diagnostics)
	}
	ctx := p.Diagnostics.Context
	if ctx["target_node"] != "remote" || ctx["subtab"] != "context_speed" || ctx["speed_context_tier"] != 65536 {
		t.Fatalf("unexpected remote speed context: %+v", ctx)
	}
	if ctx["selected_engine_family"] != "llama-cpp" || ctx["selected_model_format"] != "gguf" {
		t.Fatalf("expected active remote engine/model selection in context, got %+v", ctx)
	}
	if block, _ := ctx["speed_block_reason"].(string); block == "" {
		t.Fatalf("expected remoteSpeedBlockReason captured for active remote speed page, got %+v", ctx)
	}
}

func TestRemoteDrawerFeedbackContextDoesNotLeakActiveNodeStateOrBreadcrumbs(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupRemoteFeedbackNodesFixture(t)
	s.selected = "benchmarks"
	s.engine = "local-llama"
	s.navigateToNow("engines", "")
	s.nodes.snapshots[2].Services = []core.EngineState{{State: "running", Family: "vllm"}}

	// Active view is Windows (snapshots[1]), while error dialog opens for Linux H100 (snapshots[2]).
	s.openFeedbackDialogFromErrorForNode(testCloudNodeID, s.nodes.snapshots[2].LastProbeErr, "")
	p := s.feedbackDialog.buildPayload()
	if p.Diagnostics == nil || p.Diagnostics.Context == nil {
		t.Fatalf("expected target remote node context, got %+v", p.Diagnostics)
	}
	if len(p.Diagnostics.RecentEvents) != 0 {
		t.Fatalf("expected active-node breadcrumbs omitted for different drawer node, got %v", p.Diagnostics.RecentEvents)
	}
	if _, hasPage := p.Diagnostics.Context["page"]; hasPage {
		t.Fatalf("expected active-node page omitted for different drawer node, got %+v", p.Diagnostics.Context)
	}
	if p.Diagnostics.Context["target_node"] != "remote" || p.Diagnostics.Context["remote_online"] != false {
		t.Fatalf("unexpected target remote node context: %+v", p.Diagnostics.Context)
	}
	if svcs, _ := p.Diagnostics.Context["services"].([]any); len(svcs) != 1 {
		t.Fatalf("expected target remote node service summary, got %+v", p.Diagnostics.Context)
	}
}
