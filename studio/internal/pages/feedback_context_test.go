package pages

import (
	"encoding/json"
	"strings"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestGeneralFeedbackCapturesSceneContextWithoutErrors(t *testing.T) {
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
	s.engineState = core.EngineState{State: "running", Family: "omlx"}

	s.openFeedbackDialogGeneral()
	p := s.feedbackDialog.buildPayload()
	if p.ErrorCode != "" {
		t.Fatalf("expected empty ErrorCode when no error occurred, got %q", p.ErrorCode)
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
	if ctx["engine_service_state"] != "running" || ctx["engine_service_family"] != "omlx" {
		t.Fatalf("unexpected service state context: %+v", ctx)
	}
}

func TestFeedbackBreadcrumbsRecordSanitizedTransitionsAndSkipNoise(t *testing.T) {
	s := setupFeedbackFixture(t, "overview")
	s.navigateToNow("engines", "")
	s.navigateToNow("engines", "") // consecutive identical navigation must collapse
	s.enqueueStatusToast("Updated /Users/alice/workspace with Bearer sk-secret12345")
	s.recordBusEventsForFeedback([]core.Event{
		{Type: "chat.updated", Data: json.RawMessage(`{"text":"private prompt"}`)},
		{Type: "device.memory", Data: json.RawMessage(`{"used":123}`)},
		{Type: "download.state", Data: json.RawMessage(`{"task":{"kind":"engine_update","state":"downloading","stage":"installing_packages"}}`)},
		{Type: "download.state", Data: json.RawMessage(`{"task":{"kind":"engine_update","state":"downloading","stage":"installing_packages"}}`)},
		{Type: "engine.state", Data: json.RawMessage(`{"engine":{"family":"omlx","state":"running"}}`)},
		{Type: "node.job.updated", Data: json.RawMessage(`{"node_id":"win-1","job_id":"j1","progress":{"completed":1}}`)},
		{Type: "node.job.updated", Data: json.RawMessage(`{"node_id":"win-1","job":{"kind":"context_speed","state":"failed","context_speed":{"stage":"binding"},"error":{"code":"engine_start_failed"}}}`)},
		{Type: "node.switched", Data: json.RawMessage(`{"node_id":"win-1"}`)},
	})

	s.openFeedbackDialogGeneral()
	p := s.feedbackDialog.buildPayload()
	if p.Diagnostics == nil || len(p.Diagnostics.RecentEvents) != 6 {
		t.Fatalf("expected 6 deduplicated non-noisy breadcrumbs, got %v", p.Diagnostics)
	}
	joined := strings.Join(p.Diagnostics.RecentEvents, "\n")
	for _, want := range []string{
		"nav: engines",
		"toast: Updated ~/workspace",
		"download: engine_update downloading installing_packages",
		"engine: omlx running",
		"node.job: context_speed failed binding err=engine_start_failed",
		"node.switched: remote",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing breadcrumb %q in:\n%s", want, joined)
		}
	}
	for _, forbidden := range []string{"private prompt", "device.memory", "alice", "sk-secret12345", "win-1"} {
		if strings.Contains(joined, forbidden) {
			t.Fatalf("breadcrumb leaked forbidden string %q in:\n%s", forbidden, joined)
		}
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
