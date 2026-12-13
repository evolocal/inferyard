package pages

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

func TestChatAsyncDiscoveryRestoresBoundExternalTarget(t *testing.T) {
	var hitA, hitB atomic.Int32
	sseOK := func(counter *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			counter.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
		}))
	}
	srvA := sseOK(&hitA)
	defer srvA.Close()
	srvB := sseOK(&hitB)
	defer srvB.Close()

	settingsPath := filepath.Join(t.TempDir(), "settings.json")
	svc1, err := core.New(t.Context(), core.Options{SettingsPath: settingsPath})
	if err != nil {
		t.Fatal(err)
	}
	targetB := "disc-" + srvB.URL
	sess := svc1.CreateChatSession(targetB, core.DefaultChatParams())
	_ = svc1.Shutdown(context.Background())

	// Restart: managed service A + persisted chat snapshot arrive BEFORE async discovery returns B.
	svc2, err := core.New(t.Context(), core.Options{SettingsPath: settingsPath})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = svc2.Shutdown(context.Background()) }()

	s := readyState("chat")
	s.ctx = t.Context()
	s.service = svc2
	s.managedServices = []core.EngineState{{
		ServiceID: "a", State: "running", ModelName: "Model-A", ServedModel: "A", Endpoint: srvA.URL,
	}}
	s.applyChatSnapshot(svc2.ChatSnapshot())

	// Even if a frame renders while only A is known, once async discovery arrives with B, active target resolves to B.
	tt := testUI(s.view, 1280, 900)
	tt.Frame()
	s.discovery = inferyard.ServiceDiscovery{
		Services: []inferyard.DiscoveredService{{
			PID: 9999, ProcessName: "ext-b",
			Endpoints: []inferyard.DiscoveredEndpoint{{URL: srvB.URL, Models: []string{"B"}}},
		}},
	}
	tt.Frame()

	if tgt := s.activeChatTarget(); tgt == nil || tgt.ID != targetB {
		t.Fatalf("expected async-discovered bound target %q, got %+v", targetB, tgt)
	}
	click(t, tt, l10n.TR("chat.starter.code_title"))
	tt.Frame()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		snap := svc2.ChatSnapshot()
		if snap.StreamingMessageID == "" && len(snap.Sessions) > 0 && len(snap.Sessions[0].Messages) >= 2 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if hitB.Load() != 1 || hitA.Load() != 0 {
		t.Fatalf("expected request sent to bound external target B only (hitA=%d hitB=%d)", hitA.Load(), hitB.Load())
	}
	if got := svc2.ChatSnapshot().Sessions[0].TargetID; got != targetB || sess.ID != svc2.ChatSnapshot().Sessions[0].ID {
		t.Fatalf("expected persisted session target %q preserved, got %q", targetB, got)
	}
}
