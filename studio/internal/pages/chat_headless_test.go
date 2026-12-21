package pages

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
)

func t1ChatState(t *testing.T, seeded []core.ChatSession) (*viewState, *core.Service) {
	t.Helper()
	dir := t.TempDir()
	if len(seeded) > 0 {
		raw, err := json.Marshal(map[string]any{"version": 1, "sessions": seeded})
		t1Must(t, err == nil, "marshal chat sessions: %v", err)
		writeTestFile(t, filepath.Join(dir, "chat-sessions.json"), raw)
	}
	svc, err := core.New(t.Context(), core.Options{SettingsPath: filepath.Join(dir, "settings.json")})
	t1Must(t, err == nil, "core.New: %v", err)
	t.Cleanup(func() { _ = svc.Shutdown(context.Background()) })
	s := readyState("chat")
	s.ctx, s.service = t.Context(), svc
	s.applyChatSnapshot(svc.ChatSnapshot())
	return s, svc
}

func t1ChatLocalSvc(id, model, served, ep string, ctx int64) core.EngineState {
	return core.EngineState{ServiceID: id, State: "running", ModelName: model, ServedModel: served, EngineName: "llama.cpp", Family: "llama-cpp", Endpoint: ep, ContextSize: ctx}
}
func t1ChatSess(id, title string, age time.Duration, msgs ...core.ChatMessage) core.ChatSession {
	return core.ChatSession{ID: id, Title: title, TargetID: "svc-local-1", Params: core.DefaultChatParams(), UpdatedAt: time.Now().Add(-age), Messages: msgs}
}
func t1ChatMsg(id, role, content string) core.ChatMessage {
	return core.ChatMessage{ID: id, Role: role, Content: content, Status: core.ChatStatusDone, CreatedAt: time.Now()}
}
func t1WaitMsg(t *testing.T, svc *core.Service, s *viewState, tt *ui.Tester, desc string, count int, status core.ChatMessageStatus, substr string, streaming bool) core.ChatSnapshot {
	t.Helper()
	var snap core.ChatSnapshot
	t1Poll(t, desc, func() bool {
		snap = svc.ChatSnapshot()
		s.applyChatSnapshot(snap)
		if (snap.StreamingMessageID != "") != streaming || len(snap.Sessions) == 0 || len(snap.Sessions[0].Messages) != count {
			return false
		}
		m := snap.Sessions[0].Messages[count-1]
		return (status == "" || m.Status == status) && (substr == "" || strings.Contains(m.Content, substr))
	})
	if tt != nil {
		tt.Frame()
	}
	return snap
}
func t1SSEOnce(t *testing.T, counter *atomic.Int32, reply string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if counter != nil {
			counter.Add(1)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q}}]}\n\ndata: [DONE]\n\n", reply)
	}))
	t.Cleanup(srv.Close)
	return srv
}

type t1ChatStagedTurn struct{ thinkArrived, allowContent, contentSent, allowFinish chan struct{} }
type t1ChatGate struct {
	failNext, holdForCancel atomic.Bool
	staged                  atomic.Pointer[t1ChatStagedTurn]
	flushRelease            atomic.Pointer[chan struct{}]
	cancelReady             chan struct{}
}

func (g *t1ChatGate) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/chat/completions" {
		http.NotFound(w, r)
		return
	}
	if g.failNext.Swap(false) {
		http.Error(w, `{"error":{"message":"upstream overloaded"}}`, http.StatusServiceUnavailable)
		return
	}
	var body struct {
		Messages []struct{ Role, Content string }
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	lastUser := ""
	for _, m := range body.Messages {
		if m.Role == "user" {
			lastUser = m.Content
		}
	}
	w.Header().Set("Content-Type", "text/event-stream")
	fl, _ := w.(http.Flusher)
	send := func(p string) {
		_, _ = fmt.Fprint(w, "data: "+p+"\n\n")
		if fl != nil {
			fl.Flush()
		}
	}
	if g.holdForCancel.Swap(false) {
		send(`{"choices":[{"delta":{"content":"Partial stream before stop"}}]}`)
		close(g.cancelReady)
		<-r.Context().Done()
		return
	}
	if rel := g.flushRelease.Swap(nil); rel != nil {
		send(`{"choices":[{"delta":{"content":"first"}}]}`)
		time.Sleep(5 * time.Millisecond)
		send(`{"choices":[{"delta":{"content":"-second"}}]}`)
		select {
		case <-*rel:
			send(`[DONE]`)
		case <-r.Context().Done():
		}
		return
	}
	if st := g.staged.Swap(nil); st != nil {
		for _, step := range [2]struct {
			p          string
			sent, next chan struct{}
		}{
			{`{"choices":[{"delta":{"reasoning_content":"Analyzing StreamMetrics layout"}}]}`, st.thinkArrived, st.allowContent},
			{`{"choices":[{"delta":{"content":"Metrics helper:\n\n` + "```go\\ntype StreamMetrics struct { TTFTMs int64 }\\n```" + `"}}]}`, st.contentSent, st.allowFinish},
		} {
			send(step.p)
			close(step.sent)
			select {
			case <-step.next:
			case <-r.Context().Done():
				return
			}
		}
	} else {
		reply, _ := json.Marshal("Reply for: " + lastUser)
		send(`{"choices":[{"delta":{"content":` + string(reply) + `}}]}`)
	}
	send(`{"choices":[],"usage":{"prompt_tokens":44,"completion_tokens":32},"timings":{"predicted_n":32,"predicted_ms":400.0}}`)
	send(`[DONE]`)
}

func TestChatTargetsTunnelDiscoveryAndThemesHeadless(t *testing.T) {
	t.Run("remote_offline_busy_tunnel_and_themes", func(t *testing.T) {
		srv := t1SSEOnce(t, nil, "Remote tunnel reply")
		s, svc := t1ChatState(t, nil)
		s.service, s.selected = nil, "overview"
		s.nodes.snapshots = []core.NodeSnapshot{{Record: core.NodeRecord{NodeID: "win-1", DisplayName: "Win-RTX4090"}, Services: []core.EngineState{{ServiceID: "rsvc-1", State: "running", ModelName: "Qwen3-32B-Q4_K_M", EngineName: "llama.cpp", Family: "llama-cpp", Port: 8080, ContextSize: 65536}}}}
		tt := testUI(s.view, 1280, 840)
		tt.Frame()
		_, navOK := tt.AccessNamed(tr("chat.nav.label"))
		t1Must(t, !s.hasRunningChatTargets() && !navOK, "offline remote node must hide chat targets and nav")
		s.nodes.snapshots[0].Online, s.nodes.snapshots[0].Jobs, s.selected = true, []core.RemoteNodeJob{{Task: core.RunTask{TaskId: "job-1", State: "running"}}}, "chat"
		settleFrames(tt)
		tgt := s.activeChatTarget()
		starter, ok := tt.AccessNamed(tr("chat.starter.code_title"))
		t1Must(t, tgt != nil && !tgt.ready() && tgt.BusyBenchmark && ok && starter.Disabled, "want unmapped busy target & disabled starter: tgt=%+v starter=%+v", tgt, starter)
		requireTexts(t, tt, tr("chat.action.open_tunnel"), tr("chat.notice.benchmark_busy"))
		s.nodes.openTunnelFn = func(_ context.Context, req remote.OpenTunnelRequest) (remote.TunnelInfo, *core.ApiError) {
			info := remote.TunnelInfo{TunnelID: "tun-remote", NodeID: req.NodeID, ServiceID: req.ServiceID, LocalPort: 48861, LocalURL: srv.URL}
			s.nodes.tunnels = []remote.TunnelInfo{info}
			return info, nil
		}
		click(t, tt, tr("chat.action.open_tunnel"))
		tt.Frame()
		t1Must(t, s.activeChatTarget() != nil && s.activeChatTarget().ready() && s.activeChatTarget().TunnelOpened, "want ready tunnel target")
		s.service = svc
		click(t, tt, tr("chat.starter.code_title"))
		t1WaitMsg(t, svc, s, nil, "remote tunnel reply", 2, core.ChatStatusDone, "Remote tunnel reply", false)
		for _, dark := range []bool{false, true} {
			tt.SetDark(dark)
			for _, dr := range [][2]bool{{false, false}, {true, false}, {false, true}} {
				s.chat.historyOpen, s.chat.paramsOpen = dr[0], dr[1]
				bumpTestTester(tt)
				tt.Frame()
				t1Must(t, tt.Image() != nil && tt.Image().Bounds().Dx() > 0 && tt.Image().Bounds().Dy() > 0, "empty render dark=%v dr=%v", dark, dr)
			}
		}
	})

	t.Run("async_discovery_restores_bound_external_target", func(t *testing.T) {
		var hitA, hitB atomic.Int32
		srvA, srvB := t1SSEOnce(t, &hitA, "ok"), t1SSEOnce(t, &hitB, "ok")
		settingsPath := filepath.Join(t.TempDir(), "settings.json")
		openSvc := func() *core.Service {
			svc, err := core.New(t.Context(), core.Options{SettingsPath: settingsPath})
			t1Must(t, err == nil, "core.New: %v", err)
			return svc
		}
		svc1, targetB := openSvc(), "disc-"+srvB.URL
		sess := svc1.CreateChatSession(targetB, core.DefaultChatParams())
		_ = svc1.Shutdown(context.Background())
		svc2 := openSvc()
		defer func() { _ = svc2.Shutdown(context.Background()) }()
		s := readyState("chat")
		s.ctx, s.service = t.Context(), svc2
		s.managedServices = []core.EngineState{{ServiceID: "a", State: "running", ModelName: "Model-A", ServedModel: "A", Endpoint: srvA.URL}}
		s.applyChatSnapshot(svc2.ChatSnapshot())
		tt := testUI(s.view, 1280, 900)
		tt.Frame()
		s.discovery = inferyard.ServiceDiscovery{Services: []inferyard.DiscoveredService{{PID: 9999, ProcessName: "ext-b", Endpoints: []inferyard.DiscoveredEndpoint{{URL: srvB.URL, Models: []string{"B"}}}}}}
		tt.Frame()
		t1Must(t, s.activeChatTarget() != nil && s.activeChatTarget().ID == targetB, "want bound target %q, got %+v", targetB, s.activeChatTarget())
		click(t, tt, tr("chat.starter.code_title"))
		tt.Frame()
		snap := t1WaitMsg(t, svc2, s, nil, "external target reply", 2, core.ChatStatusDone, "", false)
		t1Must(t, hitB.Load() == 1 && hitA.Load() == 0 && snap.Sessions[0].TargetID == targetB && snap.Sessions[0].ID == sess.ID, "target/session mismatch: A=%d B=%d sess=%+v", hitA.Load(), hitB.Load(), snap.Sessions[0])
	})
}

func TestChatStreamingLifecycleMarkdownAndUIHeadless(t *testing.T) {
	gate := &t1ChatGate{cancelReady: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(gate.serve))
	defer srv.Close()

	t.Run("staged_stream_stop_edit_error_retry_and_auto_exit", func(t *testing.T) {
		st := &t1ChatStagedTurn{make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})}
		gate.staged.Store(st)
		s, svc := t1ChatState(t, nil)
		s.managedServices = []core.EngineState{t1ChatLocalSvc("sse-1", "Qwen3-8B-Q4_K_M", "qwen3-8b", srv.URL, 32768)}
		tt := testUI(s.view, 1280, 900)
		tt.Frame()
		bump := func() { bumpTestTester(tt); tt.Frame() }

		click(t, tt, tr("chat.starter.code_title"))
		t1WaitCh(t, st.thinkArrived, "thinking SSE")
		t1WaitMsg(t, svc, s, tt, "thinking delta", 2, core.ChatStatusThinking, "", true)
		t1Must(t, s.chatIsStreaming(), "expected streaming during thinking")
		requireRole(t, tt, ui.RoleButton, tr("chat.action.stop"))
		close(st.allowContent)
		t1WaitCh(t, st.contentSent, "content SSE")
		t1WaitMsg(t, svc, s, tt, "streaming content", 2, core.ChatStatusStreaming, "StreamMetrics", true)
		close(st.allowFinish)
		t1WaitMsg(t, svc, s, tt, "stream completion", 2, core.ChatStatusDone, "StreamMetrics", false)

		gate.holdForCancel.Store(true)
		click(t, tt, tr("chat.action.regenerate"))
		t1WaitCh(t, gate.cancelReady, "regenerate partial")
		t1WaitMsg(t, svc, s, tt, "regenerate streaming", 2, "", "Partial stream", true)
		click(t, tt, tr("chat.action.stop"))
		t1WaitMsg(t, svc, s, tt, "stopped stream", 2, core.ChatStatusStopped, "", false)
		t1Must(t, !s.chatIsStreaming() && s.activeChatSession().Messages[1].Status == core.ChatStatusStopped, "expected stopped status")

		userMsgID := s.activeChatSession().Messages[0].ID
		s.chatStartEdit(userMsgID)
		bump()
		click(t, tt, tr("common.cancel"))
		tt.Frame()
		t1Must(t, s.chat.editingMsgID == "", "cancel should exit edit mode")
		s.chatStartEdit(userMsgID)
		s.chat.editingDraft = "Edited prompt text"
		bump()
		click(t, tt, tr("chat.action.save_send"))
		t1WaitMsg(t, svc, s, tt, "edited resend done", 2, core.ChatStatusDone, "Edited prompt text", false)

		gate.failNext.Store(true)
		s.chatSendPrompt("trigger failure")
		t1WaitMsg(t, svc, s, tt, "error turn", 4, core.ChatStatusError, "", false)
		requireRole(t, tt, ui.RoleButton, tr("chat.action.retry"))
		click(t, tt, tr("chat.action.retry"))
		t1WaitMsg(t, svc, s, tt, "retry recovery", 4, core.ChatStatusDone, "trigger failure", false)

		s.managedServices = nil
		bump()
		_, navOK := tt.AccessNamed(tr("chat.nav.label"))
		t1Must(t, s.selected == "services" && !navOK, "want auto-exit to services & hidden nav, got selected=%q navOK=%v", s.selected, navOK)
	})

	t.Run("streaming_markdown_and_inline_spans", func(t *testing.T) {
		for _, tc := range [4]struct {
			in, want string
			stream   bool
		}{{"Intro\n##", "Intro", true}, {"Intro\n``", "Intro", true}, {"| Engine | Speed |", "", true}, {"Intro\n##", "Intro\n##", false}} {
			t1Must(t, normalizeStreamingMarkdown(tc.in, tc.stream) == tc.want, "norm(%q,%v) mismatch", tc.in, tc.stream)
		}
		t1Must(t, !strings.Contains(normalizeStreamingMarkdown("Intro\n```go\n", true), "```go") &&
			!strings.Contains(normalizeStreamingMarkdown("Intro\n```go\nfunc main()", true), "func main()"), "incomplete code block hidden")
		cb := parseMarkdownBlocks(normalizeStreamingMarkdown("Intro\n```go\nfunc main() {}\n", true))
		t1Must(t, len(cb) == 2 && cb[1].kind == mdCode, "want code block after first line: %+v", cb)
		for _, tc := range [5]struct {
			sample string
			rows   int
		}{{"| Engine | Speed |\n", 0}, {"| Engine | Speed |\n|-", 0}, {"| Engine | Speed |\n| --- | --- |\n", 0}, {"| Engine | Speed |\n| --- | --- |\n| llama.cpp | 80 tok/s |\n", 1}, {"| Engine | Speed |\n| --- | --- |\n| llama.cpp | 80", 1}} {
			b := parseMarkdownBlocks(normalizeStreamingMarkdown(tc.sample, true))
			t1Must(t, len(b) == 1 && b[0].kind == mdTable && len(b[0].headers) == 2 && len(b[0].rows) == tc.rows, "table %q: %+v", tc.sample, b)
		}
		var bSp, cSp, p1, p2 []ui.Span
		tt := ui.NewTester(func() {
			bSp, cSp = parseChatInlineSpansStreaming("hello **streaming bold", true), parseChatInlineSpansStreaming("run `go test", true)
			p1, p2 = parseChatInlineSpansStreaming("hello **", true), parseChatInlineSpansStreaming("hello ``", true)
		}, 400, 120)
		tt.Frame()
		t1Must(t, len(bSp) == 2 && style.Resolve(bSp[1].Style).FontWeight() == 600 && bSp[1].Text == "streaming bold" &&
			len(cSp) == 2 && style.Resolve(cSp[1].Style).Font() == "monospace" && cSp[1].Text == "go test" &&
			len(p1) == 1 && p1[0].Text == "hello " && len(p2) == 1 && p2[0].Text == "hello ", "spans mismatch: %+v %+v", bSp, cSp)
	})

	t.Run("throttle_flush_case_drawer_and_a11y_settle", func(t *testing.T) {
		release := make(chan struct{})
		gate.flushRelease.Store(&release)
		defer close(release)
		s, svc := t1ChatState(t, nil)
		s.managedServices = []core.EngineState{t1ChatLocalSvc("flush-1", "M1", "m1", srv.URL, 8192)}
		evCh, unsub, _ := svc.Bus.Subscribe()
		defer unsub()
		s.chatSendPrompt("test trailing flush")
		for deadline := time.After(2 * time.Second); ; {
			if snap := svc.ChatSnapshot(); len(snap.Sessions) > 0 && len(snap.Sessions[0].Messages) >= 2 && strings.Contains(snap.Sessions[0].Messages[1].Content, "first-second") {
				break
			}
			select {
			case <-evCh:
			case <-deadline:
				t.Fatalf("trailing throttled chunk never flushed; snap=%+v", svc.ChatSnapshot())
			}
		}

		// Live case drawer keeps split layout before first token arrives, then streams & completes cleanly.
		ds := readyState("detail")
		ds.detailCaseID = "case-1"
		detail := &core.RunTaskDetail{Task: core.RunTask{TaskId: "run-1", State: "running"}, Progress: &core.RunProgress{Cases: []core.CaseProgress{{CaseId: "case-1", State: "running", Prompt: ptr("Write a Go function.")}}}}
		dtt := testUI(func() { ds.detailCaseDrawer(detail); ds.streams.FlushFrame() }, 1120, 760)
		dtt.Frame()
		dtt.Advance(450 * time.Millisecond)
		requireTexts(t, dtt, tr("detail.case_drawer.prompt_title"), tr("detail.case_drawer.response_title"))
		detail.Progress.Cases[0].Response = ptr("func add(a, b int) int { return a + b }")
		bumpTestTester(dtt)
		dtt.Advance(100 * time.Millisecond)
		detail.Progress.Cases[0].State, detail.Task.State = "completed", "completed"
		bumpTestTester(dtt)
		dtt.Advance(400 * time.Millisecond)
		t1Must(t, dtt.Image() != nil && dtt.Image().Bounds().Dx() > 0, "empty live case drawer render")

		// ReduceMotion false/true settle stability + zero pixel diff on re-render (x >= 232) + wait RoleStatus.
		for _, reduced := range []bool{false, true} {
			as, asvc := t1ChatState(t, nil)
			as.managedServices = []core.EngineState{t1ChatLocalSvc("a11y-1", "Qwen3-8B", "qwen3-8b", srv.URL, 16384)}
			att := ui.NewTesterWith(as.view, 1280, 900, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: reduced}})
			att.Frame()
			as.chatSendPrompt("Explain KV cache")
			t1WaitMsg(t, asvc, as, att, "chat done", 2, core.ChatStatusDone, "", false)
			att.Advance(900 * time.Millisecond)
			msg := as.activeChatSession().Messages[1]
			t1Must(t, !as.streams.IsActive("chat-body-"+msg.ID) && !as.streams.IsActive("chat-think-"+msg.ID), "streams not settled (reduced=%v)", reduced)
			settleMotion(att)
			before, b := att.Image(), att.Image().Bounds()
			att.Frame()
			after := att.Image()
			t1Must(t, b == after.Bounds() && !t1RegionChanged(before, after, ui.Rect{X: 232, Y: 0, W: float32(b.Dx()), H: float32(b.Dy())}) && !as.streams.IsActive("chat-body-"+msg.ID), "settled chat regressed (reduced=%v)", reduced)
			att.Close()
		}
		for _, tc := range [3]struct {
			name, wantKey, think, content string
			status                        core.ChatMessageStatus
		}{{"streaming_empty", "chat.wait.generating", "", "", core.ChatStatusStreaming}, {"streaming_whitespace", "chat.wait.generating", "", "\n\n", core.ChatStatusStreaming}, {"thinking_whitespace", "chat.wait.thinking", "\n\n", "", core.ChatStatusThinking}} {
			ws, sid := readyState("chat"), "s-wait-"+tc.name
			ws.managedServices = []core.EngineState{t1ChatLocalSvc("a11y-wait-"+tc.name, "Qwen3-8B", "qwen3-8b", srv.URL, 16384)}
			ws.chat.sessions = []core.ChatSession{{ID: sid, TargetID: "svc-a11y-wait-" + tc.name, Params: core.DefaultChatParams(), Messages: []core.ChatMessage{t1ChatMsg("u1", "user", "Hi"), {ID: "a1", Role: "assistant", Thinking: tc.think, Content: tc.content, Status: tc.status}}}}
			ws.chat.activeSessionID, ws.chat.streamingSessionID, ws.chat.streamingMsgID = sid, sid, "a1"
			wtt := ui.NewTesterWith(ws.view, 1120, 680, ui.TesterOptions{})
			wtt.Frame()
			wtt.Advance(500 * time.Millisecond)
			requireRole(t, wtt, ui.RoleStatus, tr(tc.wantKey))
			wtt.Close()
		}
	})
}

func TestChatDrawersAndMessageActionsHeadless(t *testing.T) {
	newFixture := func(t *testing.T, seeded []core.ChatSession) (*viewState, *core.Service, *ui.Tester, func(ui.AccessRole, string, bool) ui.AccessInfo) {
		t.Helper()
		s, svc := t1ChatState(t, seeded)
		s.managedServices = []core.EngineState{t1ChatLocalSvc("local-1", "Qwen3-8B-Q4_K_M", "qwen3-8b", "http://127.0.0.1:18080", 32768)}
		tt := t1Render(t, s.view, 1280, 900)
		return s, svc, tt, func(role ui.AccessRole, name string, last bool) ui.AccessInfo {
			info := clickMatchedRole(t, tt, role, name, last)
			settleFrames(tt)
			return info
		}
	}

	t.Run("history_drawer_search_switch_delete_new_and_truncation", func(t *testing.T) {
		longTitle := "Extremely Long Chat Session Title That Must Truncate Inside The 376px History Drawer Without Collapsing Row Bounds"
		s, svc, tt, hit := newFixture(t, []core.ChatSession{
			t1ChatSess("sess-alpha", "Alpha Code Review", 0, t1ChatMsg("u-a", "user", "Review mutex locking"), t1ChatMsg("a-a", "assistant", "Alpha lock analysis")),
			t1ChatSess("sess-beta", "Beta SQL Tuning", 15*time.Minute, t1ChatMsg("u-b", "user", "Optimize join index"), t1ChatMsg("a-b", "assistant", "Beta composite index plan")),
			t1ChatSess("sess-gamma", "Gamma Release Notes", 2*time.Hour, t1ChatMsg("u-g", "user", "Draft release changelog")),
			t1ChatSess("sess-long", longTitle, 3*time.Hour, t1ChatMsg("u-l", "user", "Long session prompt")),
		})
		requireTexts(t, tt, "Review mutex locking", "Alpha lock analysis")
		hit(ui.RoleButton, tr("chat.action.history"), false)
		t1Must(t, s.chat.historyOpen, "expected history drawer open")
		requireTexts(t, tt, tr("chat.history.title"), "Alpha Code Review", "Beta SQL Tuning", "Gamma Release Notes")
		searchLabel := tr("chat.history.search_placeholder")
		replaceTextBoxInput(t, tt, searchLabel, "beta", true)
		requireTexts(t, tt, "Beta SQL Tuning")
		requireNoTexts(t, tt, "Alpha Code Review", "Gamma Release Notes", tr("chat.history.empty"))
		replaceTextBoxInput(t, tt, searchLabel, "no-such-thread", true)
		requireTexts(t, tt, tr("chat.history.empty"))
		replaceTextBoxInput(t, tt, searchLabel, "", true)
		requireTexts(t, tt, "Alpha Code Review", "Beta SQL Tuning", "Gamma Release Notes")
		betaRow := clickMatchedRolePrefix(t, tt, ui.RoleButton, "Beta SQL Tuning", false)
		settleFrames(tt)
		t1Must(t, betaRow.Bounds.W > 0 && betaRow.Bounds.H > 0 && !s.chat.historyOpen && s.chat.activeSessionID == "sess-beta", "beta switch failed: %+v", betaRow.Bounds)
		requireTexts(t, tt, "Optimize join index", "Beta composite index plan")
		requireNoTexts(t, tt, "Review mutex locking", "Alpha lock analysis")
		hit(ui.RoleButton, tr("chat.action.history"), false)
		longRow := clickMatchedRolePrefix(t, tt, ui.RoleButton, longTitle, false)
		settleFrames(tt)
		t1Must(t, strings.Contains(longRow.Description, longTitle), "truncated Description=%q missing full title", longRow.Description)
		hit(ui.RoleButton, tr("chat.action.history"), false)
		hit(ui.RoleButton, tr("chat.history.delete")+" · Gamma Release Notes", true)
		t1Must(t, len(s.chat.sessions) == 3 && !slices.ContainsFunc(svc.ChatSnapshot().Sessions, func(cs core.ChatSession) bool { return cs.ID == "sess-gamma" }), "gamma should be deleted")
		requireNoTexts(t, tt, "Gamma Release Notes")
		drawerNew := hit(ui.RoleButton, tr("chat.action.new_chat"), true)
		active := s.activeChatSession()
		t1Must(t, drawerNew.Bounds.Y >= 40 && !s.chat.historyOpen && len(s.chat.sessions) == 4 && active != nil && len(active.Messages) == 0, "drawer New Chat failed")
		requireRole(t, tt, ui.RoleButton, tr("chat.starter.code_title"))
	})

	t.Run("params_drawer_presets_inputs_system_thinking_reset_and_done", func(t *testing.T) {
		s, svc, tt, hit := newFixture(t, []core.ChatSession{t1ChatSess("sess-params", "Params Session", 0)})
		hdr := clickTopmostRole(t, tt, ui.RoleButton, tr("chat.action.params"))
		settleFrames(tt)
		t1Must(t, hdr.Bounds.Y <= 120 && s.chat.paramsOpen, "expected header Params drawer open: %+v", hdr.Bounds)
		requireTexts(t, tt, tr("chat.params.title"), "Qwen3-8B-Q4_K_M")
		assertParams := func(wantT, wantP float64, wantMax int, wantThink bool, wantSys string) {
			t.Helper()
			for _, got := range [2]core.ChatParams{s.activeChatSession().Params, svc.ChatSnapshot().Sessions[0].Params} {
				t1Must(t, math.Abs(got.Temperature-wantT) <= 1e-9 && math.Abs(got.TopP-wantP) <= 1e-9 && got.MaxTokens == wantMax && got.ThinkingMode == wantThink && got.SystemPrompt == wantSys, "params mismatch: %+v", got)
			}
		}
		for _, p := range [3]struct {
			key  string
			t, p float64
		}{{"chat.params.preset.precise", 0.2, 0.85}, {"chat.params.preset.creative", 1.0, 0.95}, {"chat.params.preset.balanced", 0.7, 0.9}} {
			hit(ui.RoleRadio, tr(p.key), true)
			assertParams(p.t, p.p, 2048, false, "")
			t1Must(t, p.t != 0.2 || (s.chat.tempInput == "0.2" && s.chat.topPInput == "0.85"), "preset inputs: %q %q", s.chat.tempInput, s.chat.topPInput)
		}
		for _, step := range [9]struct {
			key, val string
			t, p     float64
			max      int
		}{
			{"chat.params.temperature", "1.35", 1.35, 0.9, 2048}, {"chat.params.temperature", "2.5", 1.35, 0.9, 2048}, {"chat.params.temperature", "not-a-num", 1.35, 0.9, 2048},
			{"chat.params.top_p", "0.75", 1.35, 0.75, 2048}, {"chat.params.top_p", "1.4", 1.35, 0.75, 2048}, {"chat.params.top_p", "0", 1.35, 0.75, 2048},
			{"chat.params.max_tokens", "4096", 1.35, 0.75, 4096}, {"chat.params.max_tokens", "32", 1.35, 0.75, 4096}, {"chat.params.max_tokens", "70000", 1.35, 0.75, 4096},
		} {
			replaceTextBoxInput(t, tt, tr(step.key), step.val, true)
			assertParams(step.t, step.p, step.max, false, "")
		}
		requireTexts(t, tt, tr("chat.params.custom"))
		replaceTextBoxInput(t, tt, tr("chat.params.system_title"), "Answer concisely.", true)
		hit(ui.RoleSwitch, tr("chat.thinking.label"), true)
		assertParams(1.35, 0.75, 4096, true, "Answer concisely.")
		hit(ui.RoleButton, tr("chat.params.reset"), true)
		def := core.DefaultChatParams()
		assertParams(def.Temperature, def.TopP, def.MaxTokens, def.ThinkingMode, def.SystemPrompt)
		t1Must(t, s.chat.tempInput == "0.7" && s.chat.topPInput == "0.9" && s.chat.maxTokensInput == "2048", "reset inputs: %q %q %q", s.chat.tempInput, s.chat.topPInput, s.chat.maxTokensInput)
		requireNoTexts(t, tt, tr("chat.params.custom"))
		hit(ui.RoleButton, tr("chat.action.done"), true)
		t1Must(t, !s.chat.paramsOpen, "Done must close params drawer")
		requireNoRole(t, tt, ui.RoleButton, tr("chat.action.done"))
	})

	t.Run("thinking_toggle_inline_edit_and_clear_session", func(t *testing.T) {
		a1 := t1ChatMsg("a-1", "assistant", "Store cumulative totals so each range query runs in O(1).")
		a1.Thinking, a1.Metrics = "Deriving O(n) prefix sum recurrence", core.ChatTurnMetrics{ThinkingMs: 1400, CompletionTokens: 18}
		s, svc, tt, hit := newFixture(t, []core.ChatSession{t1ChatSess("sess-actions", "Prefix Sum Question", 0, t1ChatMsg("u-1", "user", "Explain prefix sums"), a1)})
		thinkHdr := trf("chat.thinking.header_timed", "sec", "1.4")
		requireRole(t, tt, ui.RoleButton, thinkHdr)
		t1Must(t, !s.chatThinkingExpanded("a-1"), "completed thinking must start collapsed")
		requireNoTexts(t, tt, "Deriving O(n) prefix sum recurrence")
		hit(ui.RoleButton, thinkHdr, false)
		t1Must(t, s.chatThinkingExpanded("a-1"), "expected thinking expanded")
		requireTexts(t, tt, "Deriving O(n) prefix sum recurrence")
		hit(ui.RoleButton, thinkHdr, false)
		t1Must(t, !s.chatThinkingExpanded("a-1"), "expected thinking collapsed")
		requireNoTexts(t, tt, "Deriving O(n) prefix sum recurrence")
		t1Must(t, tt.Hover("Explain prefix sums") == nil, "hover user message failed")
		tt.Frame()
		hit(ui.RoleButton, tr("chat.action.edit"), false)
		t1Must(t, s.chat.editingMsgID == "u-1" && s.chat.editingDraft == "Explain prefix sums", "bad inline edit: %q %q", s.chat.editingMsgID, s.chat.editingDraft)
		requireRole(t, tt, ui.RoleButton, tr("common.cancel"))
		requireRole(t, tt, ui.RoleButton, tr("chat.action.save_send"))
		replaceTextBoxInput(t, tt, tr("chat.action.edit"), "Explain 2D prefix sums", true)
		t1Must(t, strings.Contains(s.chat.editingDraft, "2D prefix sums"), "draft not updated: %q", s.chat.editingDraft)
		hit(ui.RoleButton, tr("common.cancel"), false)
		t1Must(t, s.chat.editingMsgID == "", "Cancel must exit edit mode")
		clearLabel := tr("chat.action.clear")
		requireRole(t, tt, ui.RoleButton, clearLabel)
		hit(ui.RoleButton, clearLabel, false)
		t1Must(t, len(s.activeChatSession().Messages) == 0 && len(svc.ChatSnapshot().Sessions[0].Messages) == 0, "messages not cleared")
		requireNoRole(t, tt, ui.RoleButton, clearLabel)
		requireRole(t, tt, ui.RoleButton, tr("chat.starter.code_title"))
	})
}
