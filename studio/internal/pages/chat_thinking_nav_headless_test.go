package pages

import (
	"encoding/json"
	"image"
	"image/png"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
)

func TestChatEventWakeCoalescingAndHiddenPageIsolationHeadless(t *testing.T) {
	t.Run("coalesces_backpressure_and_skips_hidden_page_rebuilds", func(t *testing.T) {
		st := &t1ChatStagedTurn{make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})}
		gate := &t1ChatGate{cancelReady: make(chan struct{})}
		gate.staged.Store(st)
		srv := httptest.NewServer(http.HandlerFunc(gate.serve))
		defer srv.Close()

		s, svc := t1ChatState(t, nil)
		defer svc.StopChatStream()
		s.managedServices = []core.EngineState{t1ChatLocalSvc("iso-1", "Qwen3-8B", "qwen3-8b", srv.URL, 16384)}
		s.selected = "services"

		var postedCount atomic.Int32
		updates := make(chan func(), 16)
		s.updateWindow = func(fn func()) {
			postedCount.Add(1)
			updates <- fn
		}
		var rebuilds atomic.Int32
		tt := ui.NewTesterWith(func() {
			ui.Themed(studioTheme).Children(func() {
				s.reactiveSection(func() {
					rebuilds.Add(1)
					if canonicalPageID(s.selected) == "chat" && len(s.chat.sessions) > 0 && len(s.chat.sessions[0].Messages) >= 2 {
						ui.Text(s.chat.sessions[0].Messages[1].Content)
						return
					}
					ui.Text(s.selected)
				})()
			})
		}, 680, 480, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		defer tt.Close()
		tt.Frame()
		drainAll := func() {
			for {
				select {
				case fn := <-updates:
					fn()
				default:
					return
				}
			}
		}

		waitChatBusSeq := func(desc string, cur, wantSeq uint64) {
			t.Helper()
			t1Poll(t, desc, func() bool {
				events, reset, _ := svc.Bus.After(cur)
				if reset {
					return true
				}
				for _, ev := range events {
					if ev.Type != "chat.updated" {
						continue
					}
					var p struct {
						Seq uint64 `json:"seq"`
					}
					if json.Unmarshal(ev.Data, &p) == nil && p.Seq >= wantSeq {
						return true
					}
				}
				return false
			})
		}

		_, _, cursor := svc.Bus.Subscribe()
		s.chatSendPrompt("background stream")
		t1WaitCh(t, st.thinkArrived, "thinking arrived")
		var thinkSeq uint64
		t1Poll(t, "thinking delta published in core", func() bool {
			snap := svc.ChatSnapshot()
			if len(snap.Sessions) > 0 && len(snap.Sessions[0].Messages) >= 2 && snap.Sessions[0].Messages[1].Thinking != "" {
				thinkSeq = snap.Seq
				return true
			}
			return false
		})
		waitChatBusSeq("thinking chat.updated on bus", cursor, thinkSeq)

		cursor, ok := s.handleEventBusWake(t.Context(), cursor)
		t1Must(t, ok, "wake 1 failed")
		_ = svc.Bus.Publish("chat.updated", map[string]any{"seq": uint64(9991), "session_id": s.chat.activeSessionID, "delta": true})
		cursor, ok = s.handleEventBusWake(t.Context(), cursor)
		t1Must(t, ok, "wake 2 failed")
		t1Must(t, postedCount.Load() == 1, "expected 1 coalesced UI post under backpressure, got %d", postedCount.Load())

		drainAll()
		tt.Frame()
		rebuildsAfterStart := rebuilds.Load()

		close(st.allowContent)
		t1WaitCh(t, st.contentSent, "content arrived")
		var contentSeq uint64
		t1Poll(t, "content delta visible in core", func() bool {
			snap := svc.ChatSnapshot()
			if len(snap.Sessions) > 0 && len(snap.Sessions[0].Messages) >= 2 && snap.Sessions[0].Messages[1].Content != "" {
				contentSeq = snap.Seq
				return true
			}
			return false
		})
		waitChatBusSeq("content chat.updated on bus", cursor, contentSeq)
		cursor, ok = s.handleEventBusWake(t.Context(), cursor)
		t1Must(t, ok, "content wake failed")
		drainAll()
		tt.Frame()
		t1Must(t, rebuilds.Load() == rebuildsAfterStart, "hidden chat streaming delta must not rebuild non-chat page: before=%d after=%d", rebuildsAfterStart, rebuilds.Load())
		t1Must(t, len(s.chat.sessions) > 0 && len(s.chat.sessions[0].Messages) >= 2 && s.chat.sessions[0].Messages[1].Content != "", "hidden chat state must still ingest latest delta")

		close(st.allowFinish)
		var doneSeq uint64
		t1Poll(t, "stream done in core", func() bool {
			snap := svc.ChatSnapshot()
			if snap.StreamingMessageID == "" && len(snap.Sessions) > 0 && snap.Sessions[0].Messages[1].Status == core.ChatStatusDone {
				doneSeq = snap.Seq
				return true
			}
			return false
		})
		waitChatBusSeq("finish chat.updated on bus", cursor, doneSeq)
		_, ok = s.handleEventBusWake(t.Context(), cursor)
		t1Must(t, ok, "finish wake failed")
		drainAll()
		tt.Frame()
		t1Must(t, !s.chatIsStreaming(), "expected background stream stopped")
		t1Must(t, rebuilds.Load() > rebuildsAfterStart, "idle/active streaming transition must notify sidebar indicator")

		s.selectPage("chat")
		s.notify()
		tt.Frame()
		requireTexts(t, tt, "StreamMetrics")
	})

	t.Run("chat_commit_stream_does_not_rebuild_hidden_page", func(t *testing.T) {
		s, _ := t1ChatState(t, []core.ChatSession{
			t1ChatSess("sess-1", "Thread", 0, t1ChatMsg("u1", "user", "Hi"), t1ChatMsg("a1", "assistant", "one")),
		})
		s.selected = "services"
		var rebuilds atomic.Int32
		tt := reactiveTester(s, func() {
			rebuilds.Add(1)
			ui.Text(s.selected)
		})
		defer tt.Close()
		tt.Frame()
		before := rebuilds.Load()
		updated := s.chat.sessions[0].Clone()
		updated.Messages[1].Content = "one two"
		s.applyChatSessionDelta(updated, "sess-1", "a1", 42)
		tt.Frame()
		t1Must(t, rebuilds.Load() == before, "chatCommitStream must not trigger rebuild on hidden page")
		t1Must(t, s.chat.sessions[0].Messages[1].Content == "one two", "in-memory delta must be stored for immediate render on switch")
	})
}

func TestSidebarNavPressGuardAcrossRebuildsHeadless(t *testing.T) {
	tick := func(tt *ui.Tester, d time.Duration) { tt.Advance(d); tt.Frame() }

	t.Run("sidebar_nav_row_survives_mid_press_updates", func(t *testing.T) {
		s := readyState("chat")
		s.managedServices = []core.EngineState{t1ChatLocalSvc("nav-1", "Qwen3-8B", "qwen3-8b", "http://127.0.0.1:18080", 16384)}
		tt := reactiveTester(s, s.leftNav)
		defer tt.Close()
		tt.Frame()

		svcBtn := requireFind(t, tt, tr("nav.services")).Center()
		tt.Press(svcBtn, 0)
		for range 6 {
			s.updateView(func() { s.refreshing = !s.refreshing })
			tick(tt, 30*time.Millisecond)
		}
		tt.Release(svcBtn)
		tt.Frame()
		t1Must(t, s.selected == "services", "sidebar nav click lost across rebuilds: selected=%q", s.selected)

		chatBtn := requireFind(t, tt, tr("chat.nav.label")).Center()
		tt.Press(chatBtn, 0)
		for range 6 {
			s.updateView(func() { s.refreshing = !s.refreshing })
			tick(tt, 30*time.Millisecond)
		}
		tt.Release(chatBtn)
		tt.Frame()
		t1Must(t, s.selected == "chat", "chat nav click lost across rebuilds: selected=%q", s.selected)
	})
}

func TestThinkingSingleToggleAndRule1ASoftCollapseHeadless(t *testing.T) {
	t.Run("wide_3col_has_single_authoritative_thinking_switch", func(t *testing.T) {
		t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
		s, _ := t1ChatState(t, []core.ChatSession{t1ChatSess("sess-wide", "Wide Thread", 0)})
		s.managedServices = []core.EngineState{t1ChatLocalSvc("local-1", "Qwen3-8B", "qwen3-8b", "http://127.0.0.1:18080", 32768)}
		var view func()
		s.shell, view = sidebar.NewHeadless(s.shellOptions("InferYard Studio"))
		tt := ui.NewTesterWith(view, 1740, 950, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
		defer tt.Close()
		tt.Frame()
		advanceSettle(tt, time.Second)

		switches := 0
		for _, a := range tt.AccessAll() {
			if a.Role == ui.RoleSwitch && a.Name == tr("chat.thinking.label") {
				switches++
			}
		}
		t1Must(t, switches == 1, "expected exactly 1 thinking switch in wide 3-col layout, got %d", switches)
	})

	t.Run("rule_1a_soft_collapse_while_thinking_and_settled_bilingual", func(t *testing.T) {
		for _, loc := range []string{l10n.LanguageZhHans, l10n.LanguageEn} {
			t.Run(loc, func(t *testing.T) {
				t.Cleanup(l10n.SetTestLocale(loc))
				s := readyState("chat")
				s.managedServices = []core.EngineState{t1ChatLocalSvc("r1a-1", "Qwen3-8B", "qwen3-8b", "http://127.0.0.1:18080", 16384)}
				hiddenThinking := core.ChatMessage{
					ID:                      "a-off",
					Role:                    "assistant",
					Thinking:                "Unrequested chain of thought token stream",
					ThinkingHiddenByDefault: true,
					Status:                  core.ChatStatusThinking,
					Metrics:                 core.ChatTurnMetrics{ThinkingMs: 1200, ThinkingHiddenByDefault: true},
				}
				s.chat.sessions = []core.ChatSession{
					t1ChatSess("sess-r1a", "Rule 1A", 0, t1ChatMsg("u1", "user", "Hi"), hiddenThinking),
				}
				s.chat.activeSessionID, s.chat.streamingSessionID, s.chat.streamingMsgID = "sess-r1a", "sess-r1a", "a-off"

				tt := t1Render(t, s.view, 1280, 900)
				activeHdr := trf("chat.thinking.hidden_active_timed", "sec", "1.2")
				requireRole(t, tt, ui.RoleButton, activeHdr)
				requireNoTexts(t, tt, "Unrequested chain of thought token stream")

				clickMatchedRole(t, tt, ui.RoleButton, activeHdr, false)
				settleFrames(tt)
				t1Must(t, s.chatThinkingExpanded("a-off"), "hidden-by-default thinking header must be clickable while thinking")
				requireTexts(t, tt, "Unrequested chain of thought token stream")
				expandedActiveHdr := trf("chat.thinking.active_timed", "sec", "1.2")
				requireRole(t, tt, ui.RoleButton, expandedActiveHdr)

				clickMatchedRole(t, tt, ui.RoleButton, expandedActiveHdr, false)
				settleFrames(tt)
				t1Must(t, !s.chatThinkingExpanded("a-off"), "second click must re-collapse hidden thinking")
				requireRole(t, tt, ui.RoleButton, activeHdr)
				requireNoTexts(t, tt, "Unrequested chain of thought token stream")

				s.chat.sessions[0].Messages[1].Status = core.ChatStatusDone
				s.chat.sessions[0].Messages[1].Content = "Direct final reply"
				s.chat.streamingSessionID, s.chat.streamingMsgID = "", ""
				settleFrames(tt)

				settledHdr := trf("chat.thinking.hidden_header_timed", "sec", "1.2")
				requireRole(t, tt, ui.RoleButton, settledHdr)
				requireTexts(t, tt, "Direct final reply")
				requireNoTexts(t, tt, "Unrequested chain of thought token stream")

				clickMatchedRole(t, tt, ui.RoleButton, settledHdr, false)
				settleFrames(tt)
				requireRole(t, tt, ui.RoleButton, trf("chat.thinking.header_timed", "sec", "1.2"))
				requireTexts(t, tt, "Unrequested chain of thought token stream")
			})
		}
	})

	t.Run("thinking_mode_on_preserves_auto_expand_streaming", func(t *testing.T) {
		s := readyState("chat")
		s.managedServices = []core.EngineState{t1ChatLocalSvc("on-1", "Qwen3-8B", "qwen3-8b", "http://127.0.0.1:18080", 16384)}
		shownThinking := core.ChatMessage{
			ID:       "a-on",
			Role:     "assistant",
			Thinking: "Requested visible reasoning",
			Status:   core.ChatStatusThinking,
			Metrics:  core.ChatTurnMetrics{ThinkingMs: 800},
		}
		s.chat.sessions = []core.ChatSession{
			t1ChatSess("sess-on", "Thinking On", 0, t1ChatMsg("u1", "user", "Hi"), shownThinking),
		}
		s.chat.activeSessionID, s.chat.streamingSessionID, s.chat.streamingMsgID = "sess-on", "sess-on", "a-on"

		tt := t1Render(t, s.view, 1280, 900)
		requireRole(t, tt, ui.RoleButton, trf("chat.thinking.active_timed", "sec", "0.8"))
		requireTexts(t, tt, "Requested visible reasoning")
	})
}

func TestSweepNotificationRoutesToOptimizeWorkspaceHeadless(t *testing.T) {
	s := readyState("chat")
	s.sweeps = []core.SweepRecord{{ID: "sw-opt-1", State: core.SweepStateCompleted}}
	s.ingestCoreEvents([]core.Event{{
		ID:   1,
		Type: "sweep.updated",
		Data: json.RawMessage(`{"id":"sw-opt-1","state":"completed","label":"Qwen3 Tune"}`),
	}})
	items := s.notifications().inboxItems()
	t1Must(t, len(items) == 1 && items[0].Primary != nil && items[0].Primary.OnClick != nil, "expected sweep notification action, got %+v", items)

	items[0].Primary.OnClick()
	t1Must(t, canonicalPageID(s.selected) == "optimize", "expected sweep notification to route to optimize, got %q", s.selected)
	t1Must(t, s.openedSweepID() == "sw-opt-1", "expected sweep sw-opt-1 opened, got %q", s.openedSweepID())
	t1Must(t, !s.benchmarksOwnsOpenedSweep(), "sweep opened from notification must not be owned by benchmarks")

	s.ingestCoreEvents([]core.Event{{
		ID:   2,
		Type: "sweep.updated",
		Data: json.RawMessage(`{"id":"sw-opt-2","state":"completed","label":"While On Optimize"}`),
	}})
	t1Must(t, len(s.notifications().inboxItems()) == 1, "sweep notification on optimize page should be suppressed")
}

func TestSidebarNavCountRightAlignmentHeadless(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	captureSidebar := func(t *testing.T, tt *ui.Tester, name string) {
		t.Helper()
		dir := strings.TrimSpace(os.Getenv("INFERYARD_CAPTURE_SIDEBAR_DIR"))
		if dir == "" {
			return
		}
		t1Must(t, os.MkdirAll(dir, 0o755) == nil, "mkdir capture dir")
		img := tt.Image()
		t1Must(t, img != nil && img.Bounds().Dx() > 0, "empty screenshot for %s", name)
		cropW := min(img.Bounds().Dx(), 280)
		out := img.SubImage(image.Rect(0, 0, cropW, img.Bounds().Dy()))
		f, err := os.Create(filepath.Join(dir, name))
		t1Must(t, err == nil, "create screenshot %s: %v", name, err)
		defer f.Close()
		t1Must(t, png.Encode(f, out) == nil, "encode screenshot %s", name)
	}

	makeState := func(selected string, chatCount, svcCount int, streaming bool) *viewState {
		s := readyState(selected)
		s.device = core.DeviceResponse{Snapshot: json.RawMessage(`{"hardware":{"os":"darwin","arch":"arm64","cpu_model":"Apple M4","memory_total_bytes":17179869184,"apple_silicon":true,"unified_memory":true}}`)}
		for i := range chatCount {
			s.chat.sessions = append(s.chat.sessions, t1ChatSess("s"+string(rune('a'+i)), "Session", time.Duration(i)*time.Minute))
		}
		if streaming && len(s.chat.sessions) > 0 {
			s.chat.activeSessionID = s.chat.sessions[0].ID
			s.chat.streamingSessionID = s.chat.sessions[0].ID
			s.chat.streamingMsgID = "m-stream"
		}
		for i := range svcCount {
			s.managedServices = append(s.managedServices, t1ChatLocalSvc("svc-"+string(rune('a'+i)), "Qwen3-8B", "qwen3-8b", "http://127.0.0.1:18080", 16384))
		}
		s.registry = core.Registry{
			Models: []core.ModelAsset{
				{Name: "m1.gguf", Format: "gguf", Available: true, Path: "/models/m1.gguf"},
				{Name: "m2.gguf", Format: "gguf", Available: true, Path: "/models/m2.gguf"},
				{Name: "m3.gguf", Format: "gguf", Available: true, Path: "/models/m3.gguf"},
			},
			Engines: []core.EngineAsset{
				{Name: "llama.cpp", Family: "llama-cpp", Backend: "metal", Version: "b1", Path: "/engines/llama"},
				{Name: "mlx", Family: "mlx", Backend: "metal", Version: "1.0", Path: "/engines/mlx"},
			},
		}
		s.engineUpdateStatus.UpdatableCount = 1
		return s
	}

	assertAligned := func(t *testing.T, tt *ui.Tester, labels ...string) {
		t.Helper()
		first := requireFind(t, tt, labels[0])
		wantRight := first.X + first.W
		for _, lbl := range labels[1:] {
			r := requireFind(t, tt, lbl)
			gotRight := r.X + r.W
			t1Must(t, math.Abs(float64(wantRight-gotRight)) <= 0.5, "count %q right edge %.2f misaligned with %q right edge %.2f", lbl, gotRight, labels[0], wantRight)
		}
	}

	t.Run("light_single_digit_counts", func(t *testing.T) {
		tt := rdRenderShell(t, makeState("engines", 4, 0, false), 1100, 720, false)
		assertAligned(t, tt, "4", "3", "2")
		captureSidebar(t, tt, "01-sidebar-light-4-3-2.png")
	})

	t.Run("light_multi_digit_and_live_service", func(t *testing.T) {
		tt := rdRenderShell(t, makeState("services", 12, 1, false), 1100, 720, false)
		assertAligned(t, tt, "12", "1", "3", "2")
		captureSidebar(t, tt, "02-sidebar-light-12-1-3-2.png")
	})

	t.Run("light_chat_bg_streaming", func(t *testing.T) {
		tt := rdRenderShell(t, makeState("models", 4, 1, true), 1100, 720, false)
		assertAligned(t, tt, "1", "3", "2")
		captureSidebar(t, tt, "03-sidebar-light-bg-stream.png")
	})

	t.Run("dark_single_digit_counts", func(t *testing.T) {
		tt := rdRenderShell(t, makeState("engines", 4, 0, false), 1100, 720, true)
		assertAligned(t, tt, "4", "3", "2")
		captureSidebar(t, tt, "04-sidebar-dark-4-3-2.png")
	})

	t.Run("light_chat_active", func(t *testing.T) {
		tt := rdRenderShell(t, makeState("chat", 4, 0, false), 1100, 720, false)
		assertAligned(t, tt, "4", "3", "2")
		captureSidebar(t, tt, "05-sidebar-light-chat-active.png")
	})
}
