package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

func seedChatSessionsFile(t *testing.T, dir string, sessions []core.ChatSession) {
	t.Helper()
	if len(sessions) == 0 {
		return
	}
	raw, err := json.Marshal(struct {
		Version  int                `json:"version"`
		Sessions []core.ChatSession `json:"sessions"`
	}{Version: 1, Sessions: sessions})
	if err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, filepath.Join(dir, "chat-sessions.json"), raw)
}

func newHeadlessChatState(t *testing.T, seeded []core.ChatSession) (*viewState, *core.Service) {
	t.Helper()
	dir := t.TempDir()
	seedChatSessionsFile(t, dir, seeded)
	svc, err := core.New(t.Context(), core.Options{SettingsPath: filepath.Join(dir, "settings.json")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = svc.Shutdown(context.Background()) })

	s := readyState("chat")
	s.ctx = t.Context()
	s.service = svc
	s.applyChatSnapshot(svc.ChatSnapshot())
	return s, svc
}

func waitChatSnapshot(
	t *testing.T,
	svc *core.Service,
	s *viewState,
	desc string,
	pred func(core.ChatSnapshot) bool,
) core.ChatSnapshot {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	var snap core.ChatSnapshot
	for time.Now().Before(deadline) {
		snap = svc.ChatSnapshot()
		s.applyChatSnapshot(snap)
		if pred(snap) {
			return snap
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; last snapshot=%+v", desc, snap)
	return snap
}

func TestChatHeadlessRemoteTunnelOfflineBusyAndThemes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Remote tunnel reply\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	// Offline remote node -> zero chat targets, Chat nav hidden.
	s, svc := newHeadlessChatState(t, nil)
	s.service = nil // Keep synthetic remote node snapshots intact until tunnel opens.
	s.selected = "overview"
	s.nodes.snapshots = []core.NodeSnapshot{{
		Record: core.NodeRecord{NodeID: "win-1", DisplayName: "Win-RTX4090"},
		Online: false,
		Services: []core.EngineState{{
			ServiceID: "rsvc-1", State: "running", ModelName: "Qwen3-32B-Q4_K_M",
			EngineName: "llama.cpp", Family: "llama-cpp", Port: 8080, ContextSize: 65536,
		}},
	}}
	tt := testUI(s.view, 1280, 840)
	tt.Frame()
	if s.hasRunningChatTargets() {
		t.Fatal("expected offline remote node to produce zero chat targets")
	}
	if _, ok := tt.AccessNamed(l10n.TR("chat.nav.label")); ok {
		t.Fatal("expected Chat nav hidden when only offline remote node exists")
	}

	// Bring node online with an active benchmark job and no tunnel -> unmapped + busy notices, starters disabled.
	s.nodes.snapshots[0].Online = true
	s.nodes.snapshots[0].Jobs = []core.RemoteNodeJob{{Task: core.RunTask{TaskId: "job-1", State: "running"}}}
	s.selected = "chat"
	bumpTestTester(tt)
	tt.Frame()
	settleMotion(tt)
	if tgt := s.activeChatTarget(); tgt == nil || tgt.ready() || !tgt.BusyBenchmark {
		t.Fatalf("expected unmapped busy remote target, got %+v", tgt)
	}
	requireTexts(t, tt, l10n.TR("chat.action.open_tunnel"), l10n.TR("chat.notice.benchmark_busy"))
	if starter, ok := tt.AccessNamed(l10n.TR("chat.starter.code_title")); !ok || !starter.Disabled {
		t.Fatalf("expected starter card disabled before tunnel opens: ok=%v info=%+v", ok, starter)
	}

	// Open tunnel inline pointing to test SSE server -> target becomes ready and real SSE chat succeeds.
	s.nodes.openTunnelFn = func(_ context.Context, req remote.OpenTunnelRequest) (remote.TunnelInfo, *core.ApiError) {
		info := remote.TunnelInfo{
			TunnelID: "tun-remote", NodeID: req.NodeID, ServiceID: req.ServiceID,
			LocalPort: 48861, LocalURL: srv.URL,
		}
		s.nodes.tunnels = []remote.TunnelInfo{info}
		return info, nil
	}
	click(t, tt, l10n.TR("chat.action.open_tunnel"))
	tt.Frame()
	if tgt := s.activeChatTarget(); tgt == nil || !tgt.ready() || !tgt.TunnelOpened {
		t.Fatalf("expected remote tunnel ready after open_tunnel click, got %+v", tgt)
	}
	s.service = svc
	click(t, tt, l10n.TR("chat.starter.code_title"))
	waitChatSnapshot(t, svc, s, "remote tunnel reply", func(snap core.ChatSnapshot) bool {
		return snap.StreamingMessageID == "" && len(snap.Sessions) > 0 && len(snap.Sessions[0].Messages) == 2 &&
			snap.Sessions[0].Messages[1].Status == core.ChatStatusDone &&
			strings.Contains(snap.Sessions[0].Messages[1].Content, "Remote tunnel reply")
	})

	// Light and Dark theme visual render sanity across workspace and drawers.
	for _, dark := range []bool{false, true} {
		tt.SetDark(dark)
		s.chat.historyOpen, s.chat.paramsOpen = false, false
		bumpTestTester(tt)
		tt.Frame()
		if img := tt.Image(); img == nil || img.Bounds().Dx() == 0 || img.Bounds().Dy() == 0 {
			t.Fatalf("empty workspace render (dark=%v)", dark)
		}
		s.chat.historyOpen = true
		bumpTestTester(tt)
		tt.Frame()
		s.chat.historyOpen, s.chat.paramsOpen = false, true
		bumpTestTester(tt)
		tt.Frame()
		if img := tt.Image(); img == nil || img.Bounds().Dx() == 0 || img.Bounds().Dy() == 0 {
			t.Fatalf("empty params drawer render (dark=%v)", dark)
		}
	}
}
