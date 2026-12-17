package pages

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestFirstRunUXChatEntriesOverviewInstalledAndFreshSession(t *testing.T) {
	if core.DefaultChatParams().ThinkingMode {
		t.Fatal("expected DefaultChatParams().ThinkingMode to default to false")
	}

	staleHistory := []core.ChatSession{{
		ID: "old-en-session", Title: "Old English Chat", TargetID: "svc-stopped-old-model",
		Params: core.DefaultChatParams(),
		Messages: []core.ChatMessage{
			{ID: "u-old", Role: "user", Content: "Old English prompt", Status: core.ChatStatusDone},
			{ID: "a-old", Role: "assistant", Content: "Old English reply", Status: core.ChatStatusDone},
		},
	}}

	// 1. Overview hardware strip offers a direct labeled jump into Models -> Installed.
	s, _ := newHeadlessChatState(t, staleHistory)
	s.selected = "overview"
	s.registry = core.Registry{
		Engines: []core.EngineAsset{{Name: "mlx-lm", Family: "mlx-lm", Path: "/engines/mlx-lm"}},
		Models: []core.ModelAsset{{
			Name: "Qwen3-0.6B-4bit", Format: "mlx", Available: true,
			SizeBytes: ptr(int64(335 << 20)), Path: "/models/qwen3-0.6b-4bit",
		}},
	}
	tt := testUI(s.view, 1280, 900)
	defer tt.Close()
	tt.Frame()
	installedBtn := l10n.TRf("overview.hw.open_installed_models", "count", 1)
	requireTexts(t, tt, installedBtn)
	click(t, tt, installedBtn)
	tt.Frame()
	if s.selected != "models" || s.modelsTab != modelsTabInstalled {
		t.Fatalf("expected overview installed-models CTA to open models/installed, got selected=%q tab=%d", s.selected, s.modelsTab)
	}

	// 2. Running installed model card exposes a labeled Chat button jumping to a fresh blank session.
	s.managedServices = []core.EngineState{{
		ServiceID: "svc-qwen06", State: "running", Origin: core.EngineOriginStandalone,
		ModelName: "Qwen3-0.6B-4bit", Model: "/models/qwen3-0.6b-4bit",
		EngineName: "mlx-lm", Family: "mlx-lm", Endpoint: "http://127.0.0.1:8088", ContextSize: 8192,
	}}
	bumpTestTester(tt)
	tt.Frame()
	settleMotion(tt)
	requireTexts(t, tt, l10n.TR("models.serve.action.chat"))
	click(t, tt, l10n.TR("models.serve.action.chat")+" · Qwen3-0.6B-4bit")
	tt.Frame()
	settleMotion(tt)
	if s.selected != "chat" {
		t.Fatalf("expected model card Chat click to navigate to chat, got %q", s.selected)
	}
	if sess := s.activeChatSession(); sess == nil || len(sess.Messages) != 0 {
		t.Fatalf("expected fresh blank chat session instead of stale history, got %+v", sess)
	}
	if tt.HasText("Old English reply") {
		t.Fatal("stale English history should not appear when opening chat for a newly started model")
	}
	requireTexts(t, tt, l10n.TRf("chat.empty.ready_heading", "model", "Qwen3-0.6B-4bit"))

	// 3. Running Service card also exposes a primary Chat button targeting that service cleanly.
	s.chatSelectSession("old-en-session")
	s.navigateTo("services", "")
	bumpTestTester(tt)
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("services.card.action.chat"))
	tt.Frame()
	settleMotion(tt)
	if s.selected != "chat" || len(s.activeChatSession().Messages) != 0 {
		t.Fatalf("expected service card Chat click to open fresh blank session, got selected=%q msgs=%d", s.selected, len(s.activeChatSession().Messages))
	}

	// 4. Sidebar Chat click resets stale history bound to a stopped model into a fresh blank session.
	s.chatSelectSession("old-en-session")
	s.navigateTo("overview", "")
	bumpTestTester(tt)
	tt.Frame()
	settleMotion(tt)
	click(t, tt, l10n.TR("chat.nav.label"))
	tt.Frame()
	settleMotion(tt)
	if s.selected != "chat" || len(s.activeChatSession().Messages) != 0 {
		t.Fatalf("expected sidebar Chat click with stale stopped-model history to open blank session, got selected=%q msgs=%d", s.selected, len(s.activeChatSession().Messages))
	}
}

func TestFirstRunUXSidebarPreservesPendingExternalTargetDuringAsyncDiscovery(t *testing.T) {
	var hitA, hitB atomic.Int32
	sseOK := func(counter *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
				http.NotFound(w, r)
				return
			}
			counter.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
		}))
	}
	srvA := sseOK(&hitA)
	defer srvA.Close()
	srvB := sseOK(&hitB)
	defer srvB.Close()

	targetB := chatDiscoveredTargetID(srvB.URL)
	seeded := []core.ChatSession{{
		ID: "ext-hist", Title: "External History", TargetID: targetB,
		Params: core.DefaultChatParams(),
		Messages: []core.ChatMessage{
			{ID: "u1", Role: "user", Content: "Earlier question", Status: core.ChatStatusDone},
			{ID: "a1", Role: "assistant", Content: "Earlier answer", Status: core.ChatStatusDone},
		},
	}}
	s, svc := newHeadlessChatState(t, seeded)
	s.selected = "overview"
	s.discoveryLoaded = false
	s.managedServices = []core.EngineState{{
		ServiceID: "a", State: "running", ModelName: "Model-A", ServedModel: "A", Endpoint: srvA.URL,
	}}
	tt := testUI(s.view, 1280, 900)
	defer tt.Close()
	tt.Frame()

	// Clicking sidebar Chat before async discovery completes must keep the bound external session.
	click(t, tt, l10n.TR("chat.nav.label"))
	tt.Frame()
	if s.chat.blankActive || s.activeChatSession().ID != "ext-hist" {
		t.Fatalf("expected sidebar Chat during pending discovery to keep ext-hist, got blank=%v id=%q", s.chat.blankActive, s.activeChatSession().ID)
	}

	// Once async discovery completes with B, active target resolves to B and messages go to B only.
	s.discoveryLoaded = true
	s.discovery = inferyard.ServiceDiscovery{
		Status: "complete",
		Services: []inferyard.DiscoveredService{{
			PID: 9999, ProcessName: "ext-b",
			Endpoints: []inferyard.DiscoveredEndpoint{{URL: srvB.URL, Models: []string{"B"}}},
		}},
	}
	bumpTestTester(tt)
	tt.Frame()
	if tgt := s.activeChatTarget(); tgt == nil || tgt.ID != targetB {
		t.Fatalf("expected active target %q after discovery, got %+v", targetB, tgt)
	}
	s.chatSendPrompt("follow-up")
	waitChatSnapshot(t, svc, s, "external target B reply", func(snap core.ChatSnapshot) bool {
		return snap.StreamingMessageID == "" && len(snap.Sessions) == 1 && len(snap.Sessions[0].Messages) == 4
	})
	if hitB.Load() != 1 || hitA.Load() != 0 {
		t.Fatalf("expected request sent only to external target B (hitA=%d hitB=%d)", hitA.Load(), hitB.Load())
	}
}

func TestFirstRunUXStreamingDisablesOtherServiceChatButtons(t *testing.T) {
	s, _ := newHeadlessChatState(t, nil)
	s.selected = "services"
	svcA := core.EngineState{
		ServiceID: "svc-a", State: "running", Origin: core.EngineOriginStandalone,
		ModelName: "Model-A", EngineName: "llama.cpp", Family: "llama-cpp",
		Endpoint: "http://127.0.0.1:8081", ContextSize: 8192,
	}
	svcB := core.EngineState{
		ServiceID: "svc-b", State: "running", Origin: core.EngineOriginStandalone,
		ModelName: "Model-B", EngineName: "llama.cpp", Family: "llama-cpp",
		Endpoint: "http://127.0.0.1:8082", ContextSize: 8192,
	}
	s.managedServices = []core.EngineState{svcA, svcB}
	s.markServiceExpanded(serviceKey(svcA))
	s.markServiceExpanded(serviceKey(svcB))
	s.chat.sessions = []core.ChatSession{
		{
			ID: "s-live", TargetID: chatManagedTargetID(svcA), Params: core.DefaultChatParams(),
			Messages: []core.ChatMessage{
				{ID: "u1", Role: "user", Content: "hi", Status: core.ChatStatusDone},
				{ID: "a1", Role: "assistant", Content: "partial", Status: core.ChatStatusStreaming},
			},
		},
		{
			ID: "s-other", TargetID: chatManagedTargetID(svcB), Params: core.DefaultChatParams(),
			Messages: []core.ChatMessage{
				{ID: "u2", Role: "user", Content: "old B", Status: core.ChatStatusDone},
				{ID: "a2", Role: "assistant", Content: "old B reply", Status: core.ChatStatusDone},
			},
		},
	}
	// Even after viewing another history session (B) while A is streaming, A stays enabled and B stays disabled.
	s.chat.activeSessionID, s.chat.streamingSessionID, s.chat.streamingMsgID = "s-other", "s-live", "a1"

	tt := testUI(s.view, 1280, 1200)
	defer tt.Close()
	tt.Frame()
	settleMotion(tt)

	btnA, okA := tt.AccessNamed(l10n.TR("services.card.action.chat") + " · Model-A")
	btnB, okB := tt.AccessNamed(l10n.TR("services.card.action.chat") + " · Model-B")
	if !okA || btnA.Disabled {
		t.Fatalf("expected active streaming service A Chat button enabled even while viewing session B: ok=%v info=%+v", okA, btnA)
	}
	if !okB || !btnB.Disabled {
		t.Fatalf("expected other service B Chat button disabled while A streams: ok=%v info=%+v", okB, btnB)
	}
	// Direct call guard must block switching to B, while clicking A returns to the actively streaming session s-live.
	s.openChatForService(svcB)
	if s.selected != "services" {
		t.Fatalf("expected streaming guard to block switching to B, got selected=%q", s.selected)
	}
	click(t, tt, l10n.TR("services.card.action.chat")+" · Model-A")
	tt.Frame()
	if s.selected != "chat" || s.chat.activeSessionID != "s-live" || s.activeChatTarget().ID != chatManagedTargetID(svcA) {
		t.Fatalf("expected clicking streaming service A Chat to return to s-live, got selected=%q active=%q target=%+v",
			s.selected, s.chat.activeSessionID, s.activeChatTarget())
	}
}

func TestFirstRunUXRemoteInstalledModelCardShowsChatCTA(t *testing.T) {
	s, _ := newHeadlessChatState(t, nil)
	s.service = nil
	s.selected = "models"
	s.modelsTab = modelsTabInstalled
	s.nodes.activeID = "win-4090"
	s.nodes.snapshots = []core.NodeSnapshot{{
		Record: core.NodeRecord{NodeID: "win-4090", DisplayName: "Win-RTX4090", Platform: "windows/amd64"},
		Online: true,
		AssetsSnapshot: core.AssetsState{
			Parsed: &inferyard.AssetScan{
				Models: []inferyard.ScannedModel{{
					Name: "Qwen3-14B-Q4_K_M", Format: "gguf",
					SizeBytes: ptr(int64(9 << 30)), Path: "/remote/models/qwen3-14b.gguf",
				}},
			},
		},
		Services: []core.EngineState{{
			ServiceID: "rsvc-14b", State: "running", ModelName: "Qwen3-14B-Q4_K_M",
			EngineName: "llama.cpp", Family: "llama-cpp", Port: 8080, ContextSize: 32768,
		}},
	}}

	tt := testUI(s.view, 1280, 900)
	defer tt.Close()
	tt.Frame()
	settleMotion(tt)

	chatName := l10n.TR("models.serve.action.chat") + " · Qwen3-14B-Q4_K_M"
	requireTexts(t, tt, l10n.TR("models.serve.action.chat"))
	click(t, tt, chatName)
	tt.Frame()
	settleMotion(tt)
	wantTarget := chatRemoteTargetID("win-4090", "rsvc-14b")
	if s.selected != "chat" || s.activeChatTarget() == nil || s.activeChatTarget().ID != wantTarget {
		t.Fatalf("expected remote installed model Chat CTA to target %q, got selected=%q target=%+v", wantTarget, s.selected, s.activeChatTarget())
	}

	// Offline remote node must keep the remote installed model Chat CTA disabled.
	s.selected = "models"
	s.modelsTab = modelsTabInstalled
	s.nodes.snapshots[0].Online = false
	bumpTestTester(tt)
	tt.Frame()
	settleMotion(tt)
	if info, ok := tt.AccessNamed(chatName); !ok || !info.Disabled {
		t.Fatalf("expected remote installed model Chat CTA disabled when node offline: ok=%v info=%+v", ok, info)
	}
}

func TestChatComposerEnterSendsShiftEnterNewlineIMESafeAndVisibleHint(t *testing.T) {
	var hits atomic.Int32
	var received atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		buf := make([]byte, 4096)
		n, _ := r.Body.Read(buf)
		received.Store(string(buf[:n]))
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Got it.\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	s, svc := newHeadlessChatState(t, nil)
	s.managedServices = []core.EngineState{{
		ServiceID: "enter-1", State: "running", ModelName: "Qwen3-0.6B-4bit",
		ServedModel: "qwen3-0.6b", EngineName: "mlx-lm", Family: "mlx-lm",
		Endpoint: srv.URL, ContextSize: 8192,
	}}
	tt := testUI(s.view, 1280, 840)
	defer tt.Close()
	tt.Frame()

	wantHint := l10n.TRf("chat.composer.shortcut_hint",
		"send", ui.ShortcutText(0, ui.KeyEnter),
		"newline", ui.ShortcutText(ui.Shift, ui.KeyEnter))
	requireTexts(t, tt, wantHint)

	// Focus composer, type text, enter IME composition: neither Enter nor Cmd+Enter may submit incomplete prefix.
	click(t, tt, l10n.TR("chat.composer.placeholder"))
	tt.Type("Line 1")
	tt.Compose("zhong", 5)
	tt.Key(0, ui.KeyEnter)
	tt.Key(ui.Cmd, ui.KeyEnter)
	tt.Frame()
	if hits.Load() != 0 || s.chatIsStreaming() {
		t.Fatalf("expected IME composition to suppress Enter and Cmd+Enter submit, got hits=%d", hits.Load())
	}
	tt.Compose("", 0)

	// Shift+Enter inserts newline without sending; plain Enter sends once and clears draft.
	tt.Key(ui.Shift, ui.KeyEnter)
	tt.Type("Line 2")
	tt.Frame()
	if hits.Load() != 0 || !strings.Contains(s.chat.draft, "\n") {
		t.Fatalf("expected Shift+Enter to insert newline without sending, hits=%d draft=%q", hits.Load(), s.chat.draft)
	}

	tt.Key(0, ui.KeyEnter)
	tt.Frame()
	waitChatSnapshot(t, svc, s, "Enter key submit reply", func(snap core.ChatSnapshot) bool {
		return snap.StreamingMessageID == "" && len(snap.Sessions) > 0 && len(snap.Sessions[0].Messages) == 2 &&
			snap.Sessions[0].Messages[1].Status == core.ChatStatusDone
	})
	if hits.Load() != 1 || s.chat.draft != "" {
		t.Fatalf("expected single submit and cleared draft, got hits=%d draft=%q", hits.Load(), s.chat.draft)
	}
	if got := s.activeChatSession().Messages[0].Content; got != "Line 1\nLine 2" {
		t.Fatalf("expected multiline prompt preserved, got %q", got)
	}
	if raw, _ := received.Load().(string); !strings.Contains(raw, `Line 1\nLine 2`) {
		t.Fatalf("expected server to receive multiline prompt payload, got %q", raw)
	}
	// Verify thinking header omits awkward "0.0 s" for sub-100ms initial delta.
	s.chat.sessions[0].Messages[1].Status = core.ChatStatusThinking
	s.chat.sessions[0].Messages[1].Thinking = "first token"
	s.chat.sessions[0].Messages[1].Metrics.ThinkingMs = 1
	bumpTestTester(tt)
	tt.Frame()
	if tt.HasText("0.0 s") {
		t.Fatal("expected sub-100ms thinking delta not to display 0.0 s")
	}
	requireTexts(t, tt, l10n.TR("chat.status.thinking"))
}
