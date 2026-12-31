package pages

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func t1SSEOnce(t *testing.T, counter *atomic.Int32, reply string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		if counter != nil {
			counter.Add(1)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", reply)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestT1SSEOnceIgnoresNonChatProbes(t *testing.T) {
	var hits atomic.Int32
	srv := t1SSEOnce(t, &hits, "ok")
	for _, tc := range []struct {
		method, path string
		wantStatus   int
	}{
		{http.MethodGet, "/v1/models", http.StatusNotFound},
		{http.MethodGet, "/health", http.StatusNotFound},
		{http.MethodGet, "/v1/chat/completions", http.StatusNotFound},
		{http.MethodPost, "/v1/chat/completions", http.StatusOK},
	} {
		req, err := http.NewRequestWithContext(t.Context(), tc.method, srv.URL+tc.path, nil)
		t1Must(t, err == nil, "new request %s %s: %v", tc.method, tc.path, err)
		resp, err := srv.Client().Do(req)
		t1Must(t, err == nil, "do request %s %s: %v", tc.method, tc.path, err)
		_ = resp.Body.Close()
		t1Must(t, resp.StatusCode == tc.wantStatus, "%s %s status=%d want=%d", tc.method, tc.path, resp.StatusCode, tc.wantStatus)
	}
	t1Must(t, hits.Load() == 1, "want exactly 1 chat hit after discovery probes, got %d", hits.Load())
}

func chatProvDiscovery(url string) inferyard.ServiceDiscovery {
	return inferyard.ServiceDiscovery{Services: []inferyard.DiscoveredService{{PID: 5150, ProcessName: "ollama", Endpoints: []inferyard.DiscoveredEndpoint{{URL: url, Models: []string{"qwen3-8b"}}}}}}
}

func chatProvOfflineMessages() []core.ChatMessage {
	now := time.Now()
	return []core.ChatMessage{
		{ID: "u1", Role: "user", Content: "介绍一下 Qwen", Status: core.ChatStatusDone, CreatedAt: now.Add(-time.Minute)},
		{ID: "a1", Role: "assistant", Content: "Qwen 是通义千问系列模型。", ModelLabel: "Qwen3-0.6B-Q8_0", EngineLabel: "llama.cpp", Status: core.ChatStatusDone, Metrics: core.ChatTurnMetrics{CompletionTokens: 12}, CreatedAt: now.Add(-time.Minute)},
		{ID: "u2", Role: "user", Content: "继续", Status: core.ChatStatusDone, CreatedAt: now},
		{ID: "a2", Role: "assistant", Content: "本地推理运行正常。", ModelLabel: "Qwen3-0.6B-Q8_0", EngineLabel: "llama.cpp", Status: core.ChatStatusDone, CreatedAt: now},
	}
}

func chatProvOfflineSession() core.ChatSession {
	return core.ChatSession{ID: "sess-offline", Title: "本地模型问答", TargetID: "svc-" + core.ServiceIDFor("Qwen3-0.6B-Q8_0.gguf", "llama.cpp"), Params: core.DefaultChatParams(), UpdatedAt: time.Now(), Messages: chatProvOfflineMessages()}
}

func TestChatProvenanceOfflineSessionHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	var hits atomic.Int32
	srv := t1SSEOnce(t, &hits, "External reply")
	extModel := "qwen3-8b"
	extLabel := trf("chat.target.external_display", "model", extModel)
	pickerLbl := "Qwen3-0.6B-Q8_0 · " + tr("chat.target.stopped")
	s, svc := t1ChatState(t, []core.ChatSession{chatProvOfflineSession()})
	s.managedServices = nil
	s.discoveryLoaded = true
	s.discovery = chatProvDiscovery(srv.URL)
	s.recentServices = []core.ServicePreset{{Model: "Qwen3-0.6B-Q8_0.gguf", Engine: "llama.cpp", ContextSize: 32768}}
	s.registry = core.Registry{Models: []core.ModelAsset{{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true}}, Engines: []core.EngineAsset{{Name: "llama.cpp", Family: "llama-cpp"}}}
	tt := t1Render(t, s.view, 1280, 900)
	sess := s.activeChatSession()
	t1Must(t, sess != nil && sess.ID == "sess-offline" && s.chatSessionOffline(sess), "expected offline historical session, got %+v", sess)
	requireTexts(t, tt, trf("chat.notice.target_stopped_online_full", "origin", "Qwen3-0.6B-Q8_0", "target", extLabel), pickerLbl)
	requireRole(t, tt, ui.RoleButton, tr("chat.action.restart_model"))
	requireRole(t, tt, ui.RoleButton, trf("chat.action.switch_target", "target", extModel))
	t1Must(t, slices.Contains(tt.Texts(), "Qwen3-0.6B-Q8_0 · "+trf("chat.metric.tokens", "count", 12)), "assistant footer missing model provenance: %v", tt.Texts())
	input, sendBtn := requireRole(t, tt, ui.RoleTextField, tr("chat.composer.offline_placeholder")), requireRole(t, tt, ui.RoleButton, tr("chat.action.send"))
	t1Must(t, input.Disabled && sendBtn.Disabled, "offline composer must be disabled: input=%+v send=%+v", input, sendBtn)
	t1Must(t, requireRole(t, tt, ui.RoleSwitch, tr("chat.thinking.label")).Disabled, "offline thinking switch must be disabled")
	t1Must(t, s.chat.selectedTargetID == "", "offline session must not silently select fallback: %q", s.chat.selectedTargetID)
	clickMatchedRole(t, tt, ui.RoleButton, tr("chat.action.history"), false)
	settleFrames(tt)
	clickMatchedRolePrefix(t, tt, ui.RoleButton, "本地模型问答 · "+pickerLbl, false)
	settleFrames(tt)
	origTarget, before := sess.TargetID, len(s.activeChatSession().Messages)
	t1Must(t, !s.chatSubmitTurn(s.activeChatSession(), 0, "", "外部服务接棒"), "offline session must reject direct send")
	t1Must(t, !s.chatSubmitTurn(s.activeChatSession(), 1, "u1", "改写后的问题"), "offline session must reject edit resend")
	t1Must(t, !s.chatSubmitTurn(s.activeChatSession(), 2, "", ""), "offline session must reject regenerate")
	s.chatRegenLast()
	s.chatSendPrompt("外部服务接棒")
	t1Must(t, len(s.activeChatSession().Messages) == before && s.activeChatSession().TargetID == origTarget && hits.Load() == 0, "silent routing leaked: msgs=%d target=%q hits=%d", len(s.activeChatSession().Messages), s.activeChatSession().TargetID, hits.Load())
	clickMatchedRole(t, tt, ui.RoleButton, trf("chat.action.switch_target", "target", extModel), false)
	settleFrames(tt)
	cur, targetID := s.activeChatSession(), "disc-"+srv.URL
	t1Must(t, cur.TargetID == targetID && s.chat.selectedTargetID == targetID && !s.chatSessionOffline(cur), "explicit switch mismatch: target=%q selected=%q", cur.TargetID, s.chat.selectedTargetID)
	persisted := false
	for _, cs := range svc.ChatSnapshot().Sessions {
		if cs.ID == "sess-offline" && cs.TargetID == targetID {
			persisted = true
		}
	}
	t1Must(t, persisted, "explicit switch did not persist session target")
	requireNoRole(t, tt, ui.RoleButton, trf("chat.action.switch_target", "target", extModel))
	requireNoTexts(t, tt, trf("chat.notice.target_stopped", "model", "Qwen3-0.6B-Q8_0"), tr("chat.composer.offline_placeholder"))
	unlocked := requireRole(t, tt, ui.RoleTextField, tr("chat.composer.placeholder"))
	t1Must(t, !unlocked.Disabled, "composer input must unlock after explicit switch")
	s.chat.draft = "继续对话"
	settleFrames(tt)
	liveSend := requireRole(t, tt, ui.RoleButton, tr("chat.action.send"))
	t1Must(t, !liveSend.Disabled, "send button must unlock after explicit switch")
	clickMatchedRole(t, tt, ui.RoleButton, tr("chat.action.send"), false)
	t1WaitMsg(t, svc, s, nil, "external reply after switch", before+2, core.ChatStatusDone, "External reply", false)
	t1Must(t, hits.Load() == 1 && s.activeChatSession().TargetID == targetID, "explicit switch send failed: hits=%d", hits.Load())
}

func TestChatProvenancePickerExplicitSwitchHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	srv := t1SSEOnce(t, nil, "unused")
	s, svc := t1ChatState(t, []core.ChatSession{chatProvOfflineSession()})
	s.managedServices = nil
	s.discoveryLoaded = true
	s.discovery = chatProvDiscovery(srv.URL)
	tt := t1Render(t, s.view, 1280, 900)
	pickerLbl, extDisplay := "Qwen3-0.6B-Q8_0 · "+tr("chat.target.stopped"), "qwen3-8b · ollama · "+tr("chat.target.external")
	requireTexts(t, tt, pickerLbl)
	click(t, tt, tr("chat.target.label"))
	settleFrames(tt)
	clickMatchedRole(t, tt, ui.RoleListItem, extDisplay, false)
	settleFrames(tt)
	targetID, cur := "disc-"+srv.URL, s.activeChatSession()
	t1Must(t, cur.TargetID == targetID && s.chat.selectedTargetID == targetID && !s.chatSessionOffline(cur), "picker selection must switch explicitly: target=%q selected=%q", cur.TargetID, s.chat.selectedTargetID)
	requireNoTexts(t, tt, trf("chat.notice.target_stopped", "model", "Qwen3-0.6B-Q8_0"))
	input := requireRole(t, tt, ui.RoleTextField, tr("chat.composer.placeholder"))
	t1Must(t, !input.Disabled, "picker switch must unlock composer")
	persisted := false
	for _, cs := range svc.ChatSnapshot().Sessions {
		if cs.ID == "sess-offline" && cs.TargetID == targetID {
			persisted = true
		}
	}
	t1Must(t, persisted, "picker switch did not persist session target")
}

func TestChatProvenanceOfflineRestartHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	newState := func(t *testing.T, presets []core.ServicePreset, models []core.ModelAsset, engines []core.EngineAsset) (*viewState, *ui.Tester) {
		t.Helper()
		srv := t1SSEOnce(t, nil, "unused")
		s := readyState("chat")
		s.discoveryLoaded = true
		s.discovery = chatProvDiscovery(srv.URL)
		s.chat.sessions = []core.ChatSession{chatProvOfflineSession()}
		s.chat.activeSessionID = "sess-offline"
		s.recentServices, s.registry = presets, core.Registry{Models: models, Engines: engines}
		return s, t1Render(t, s.view, 1280, 900)
	}
	t.Run("recent_preset_requires_explicit_click", func(t *testing.T) {
		s, tt := newState(t, []core.ServicePreset{{Model: "Qwen3-0.6B-Q8_0.gguf", Engine: "llama.cpp", ContextSize: 32768}}, nil, nil)
		requireRole(t, tt, ui.RoleButton, tr("chat.action.restart_model"))
		t1Must(t, s.standalone.lastModel == "" && !s.standalone.isPreparing("Qwen3-0.6B-Q8_0.gguf"), "restart must not run automatically")
		req, ok := s.chatOfflineRestartRequest(s.activeChatSession())
		t1Must(t, ok && req.Model == "Qwen3-0.6B-Q8_0.gguf" && req.Engine == "llama.cpp" && req.ContextSize == 32768, "recent preset restart mismatch: %+v ok=%v", req, ok)
		target := s.activeChatSession().TargetID
		clickMatchedRole(t, tt, ui.RoleButton, tr("chat.action.restart_model"), false)
		settleFrames(tt)
		t1Must(t, s.standalone.lastModel == "Qwen3-0.6B-Q8_0.gguf" && s.activeChatSession().TargetID == target, "restart click did not trigger launch: lastModel=%q target=%q", s.standalone.lastModel, s.activeChatSession().TargetID)
	})
	t.Run("installed_model_fallback", func(t *testing.T) {
		s, tt := newState(t, nil, []core.ModelAsset{{Name: "Qwen3-0.6B-Q8_0.gguf", Format: "gguf", Available: true}}, []core.EngineAsset{{Name: "llama.cpp", Family: "llama-cpp"}})
		requireRole(t, tt, ui.RoleButton, tr("chat.action.restart_model"))
		req, ok := s.chatOfflineRestartRequest(s.activeChatSession())
		t1Must(t, ok && req.Model == "Qwen3-0.6B-Q8_0.gguf" && req.Engine == "llama.cpp", "installed model restart mismatch: %+v ok=%v", req, ok)
		t1Must(t, s.standalone.lastModel == "", "installed model restart must not run automatically")
		clickMatchedRole(t, tt, ui.RoleButton, tr("chat.action.restart_model"), false)
		settleFrames(tt)
		t1Must(t, s.standalone.lastModel == "Qwen3-0.6B-Q8_0.gguf", "installed model restart click did not launch: %q", s.standalone.lastModel)
	})
	t.Run("hidden_without_local_model", func(t *testing.T) {
		s, tt := newState(t, nil, []core.ModelAsset{{Name: "Other-Model.gguf", Format: "gguf", Available: true}}, []core.EngineAsset{{Name: "llama.cpp", Family: "llama-cpp"}})
		requireNoRole(t, tt, ui.RoleButton, tr("chat.action.restart_model"))
		_, ok := s.chatOfflineRestartRequest(s.activeChatSession())
		t1Must(t, !ok, "restart must stay unavailable without a matching local model")
	})
	t.Run("pending_discovery_is_not_offline", func(t *testing.T) {
		srv := t1SSEOnce(t, nil, "unused")
		target := "disc-" + srv.URL
		s := readyState("chat")
		s.chat.sessions = []core.ChatSession{{ID: "sess-disc", Title: "发现服务", TargetID: target, Params: core.DefaultChatParams(), UpdatedAt: time.Now(), Messages: chatProvOfflineMessages()}}
		s.chat.activeSessionID = "sess-disc"
		tt := t1Render(t, s.view, 1280, 900)
		t1Must(t, !s.chatSessionOffline(s.activeChatSession()), "pending discovery must not be treated as offline")
		t1Must(t, s.chatSessionTargetMissing(s.activeChatSession()), "pending discovery must still block submit until target resolves")
		t1Must(t, !s.chatSubmitTurn(s.activeChatSession(), 0, "", "blocked while pending"), "submit must fail while original target is pending")
		requireNoTexts(t, tt, tr("chat.action.restart_model"), trf("chat.notice.target_stopped", "model", "Qwen3-0.6B-Q8_0"))
		s.discoveryLoaded, s.discovery = true, chatProvDiscovery(srv.URL)
		settleFrames(tt)
		t1Must(t, !s.chatSessionOffline(s.activeChatSession()) && !s.chatSessionTargetMissing(s.activeChatSession()), "restored discovery target must be online")
		requireNoTexts(t, tt, trf("chat.notice.target_stopped", "model", "Qwen3-0.6B-Q8_0"))
	})
	t.Run("remote_history_hides_local_restart_in_local_view", func(t *testing.T) {
		sess := chatProvOfflineSession()
		sess.TargetID = chatRemoteTargetID("win-1", "rsvc-1")
		s := readyState("chat")
		s.nodes.snapshots = []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "win-1"}, Online: false}}
		s.chat.sessions = []core.ChatSession{sess}
		s.chat.activeSessionID = sess.ID
		p := core.ServicePreset{Model: "Qwen3-0.6B-Q8_0.gguf", Engine: "llama.cpp", ContextSize: 32768}
		s.recentServices = []core.ServicePreset{p}
		s.registry.Models = []core.ModelAsset{{Name: p.Model, Format: "gguf", Available: true}}
		s.registry.Engines = []core.EngineAsset{{Name: p.Engine, Family: "llama-cpp"}}
		s.checks = eligibleChecks(s.registry.Engines...)
		tt := t1Render(t, s.view, 1280, 900)
		requireNoRole(t, tt, ui.RoleButton, tr("chat.action.restart_model"))
		_, ok := s.chatOfflineRestartRequest(s.activeChatSession())
		t1Must(t, !ok, "remote history must not offer local restart")
	})
}
