package pages

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestNormalizeStreamingMarkdownProgressive(t *testing.T) {
	// 1. Half-written block markers hidden while streaming.
	if got := normalizeStreamingMarkdown("Intro\n##", true); got != "Intro" {
		t.Fatalf("expected half-written heading hidden, got %q", got)
	}
	if got := normalizeStreamingMarkdown("Intro\n``", true); got != "Intro" {
		t.Fatalf("expected half-written code fence hidden, got %q", got)
	}

	// 2. Code block hidden until its first complete line arrives.
	noCompleteLine := normalizeStreamingMarkdown("Intro\n```go\nfunc main()", true)
	if strings.Contains(noCompleteLine, "func main()") {
		t.Fatalf("code block without complete line should be held back, got %q", noCompleteLine)
	}
	withFirstLine := normalizeStreamingMarkdown("Intro\n```go\nfunc main() {}\n", true)
	blocks := parseMarkdownBlocks(withFirstLine)
	if len(blocks) != 2 || blocks[1].kind != mdCode {
		t.Fatalf("expected code block once first line completes, got %+v", blocks)
	}

	// 3. Table renders as soon as header row completes, even before full separator arrives.
	tableHeaderOnly := normalizeStreamingMarkdown("| Engine | Speed |\n|-", true)
	tblBlocks := parseMarkdownBlocks(tableHeaderOnly)
	if len(tblBlocks) != 1 || tblBlocks[0].kind != mdTable || len(tblBlocks[0].headers) != 2 {
		t.Fatalf("expected table once header row completes, got %+v", tblBlocks)
	}

	// 4. Settled (!streaming) passes raw text unchanged.
	raw := "Intro\n##"
	if got := normalizeStreamingMarkdown(raw, false); got != raw {
		t.Fatalf("settled markdown should remain untouched, got %q", got)
	}
}

func TestParseChatInlineSpansStreamingClosesUnclosedMarkers(t *testing.T) {
	var boldSpans, codeSpans, partialSpans []ui.Span
	tt := ui.NewTester(func(c *ui.Context) {
		boldSpans = parseChatInlineSpansStreaming(c, "hello **streaming bold", true)
		codeSpans = parseChatInlineSpansStreaming(c, "run `go test", true)
		partialSpans = parseChatInlineSpansStreaming(c, "hello **", true)
	}, 400, 120)
	tt.Frame()

	if len(boldSpans) != 2 || boldSpans[1].Weight != 600 || boldSpans[1].Text != "streaming bold" {
		t.Fatalf("expected unclosed bold treated as closed, got %+v", boldSpans)
	}
	if len(codeSpans) != 2 || codeSpans[1].Font != "monospace" || codeSpans[1].Text != "go test" {
		t.Fatalf("expected unclosed inline code treated as closed, got %+v", codeSpans)
	}
	if len(partialSpans) != 1 || partialSpans[0].Text != "hello " {
		t.Fatalf("expected dangling ** marker hidden, got %+v", partialSpans)
	}
}

func TestChatStoreThrottleFlushesTrailingChunk(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"first\"}}]}\n\n")
		flusher.Flush()
		time.Sleep(5 * time.Millisecond)
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"-second\"}}]}\n\n")
		flusher.Flush()
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer srv.Close()

	s, svc := newHeadlessChatState(t, nil)
	s.managedServices = []core.EngineState{{
		ServiceID: "flush-1", State: "running", ModelName: "M1", ServedModel: "m1",
		EngineName: "llama.cpp", Family: "llama-cpp", Endpoint: srv.URL, ContextSize: 8192,
	}}
	evCh, unsub, _ := svc.Bus.Subscribe()
	defer unsub()

	s.chatSendPrompt("test trailing flush")
	defer close(release)

	deadline := time.After(2 * time.Second)
	for {
		snap := svc.ChatSnapshot()
		if len(snap.Sessions) > 0 && len(snap.Sessions[0].Messages) >= 2 &&
			strings.Contains(snap.Sessions[0].Messages[1].Content, "first-second") {
			// Verify an event actually woke subscribers for the trailing chunk while stream is still open.
			return
		}
		select {
		case <-evCh:
		case <-deadline:
			t.Fatalf("trailing throttled chunk was never flushed before stream end; snap=%+v", svc.ChatSnapshot())
		}
	}
}

func TestLiveCaseDrawerKeepsSplitLayoutBeforeFirstToken(t *testing.T) {
	s := readyState("detail")
	s.detailCaseID = "case-1"
	prompt := "Write a Go function."
	detail := &core.RunTaskDetail{
		Task: core.RunTask{TaskId: "run-1", State: "running"},
		Progress: &core.RunProgress{
			Cases: []core.CaseProgress{{
				CaseId: "case-1",
				State:  "running",
				Prompt: &prompt,
			}},
		},
	}

	tt := testUI(func(c *ui.Context) {
		s.detailCaseDrawer(c, detail)
		s.streams.FlushFrame(c)
	}, 1120, 760)
	tt.Frame()
	// Advance past 300ms wait skip threshold so the rose wait figure fades in inside the response pane.
	tt.Advance(450 * time.Millisecond)

	// Response pane title must ALREADY be rendered before the first token arrives (no single->split jump).
	requireTexts(t, tt,
		l10n.TR("detail.case_drawer.prompt_title"),
		l10n.TR("detail.case_drawer.response_title"),
	)

	// Now stream response chunks and finish; verify Decode stream renders cleanly without panic.
	resp := "func add(a, b int) int { return a + b }"
	detail.Progress.Cases[0].Response = &resp
	tt.Advance(100 * time.Millisecond)
	detail.Progress.Cases[0].State = "completed"
	detail.Task.State = "completed"
	tt.Advance(400 * time.Millisecond)

	if img := tt.Image(); img == nil || img.Bounds().Dx() == 0 {
		t.Fatal("expected non-empty rendered image for live case drawer")
	}
}

func TestChatStreamingAccessibilityReducedMotionAndSettleStability(t *testing.T) {
	gate := &chatTurnGate{}
	srv := httptest.NewServer(http.HandlerFunc(gate.serve))
	defer srv.Close()

	for _, reduced := range []bool{false, true} {
		s, svc := newHeadlessChatState(t, nil)
		s.managedServices = []core.EngineState{{
			ServiceID: "a11y-1", State: "running", ModelName: "Qwen3-8B",
			ServedModel: "qwen3-8b", EngineName: "llama.cpp", Family: "llama-cpp",
			Endpoint: srv.URL, ContextSize: 16384,
		}}
		tt := ui.NewTesterWith(s.view, 1280, 900, ui.TesterOptions{
			Preferences: ui.Preferences{ReduceMotion: reduced},
		})
		tt.Frame()

		s.chatSendPrompt("Explain KV cache")
		waitChatSnapshot(t, svc, s, "chat done", func(snap core.ChatSnapshot) bool {
			return snap.StreamingMessageID == "" && len(snap.Sessions) > 0 && len(snap.Sessions[0].Messages) == 2 &&
				snap.Sessions[0].Messages[1].Status == core.ChatStatusDone
		})
		tt.Frame()
		// Advance past 0.3s end flush + 400ms blur/fade duration to full settle.
		tt.Advance(900 * time.Millisecond)

		msg := s.activeChatSession().Messages[1]
		if s.streams.IsActive("chat-body-" + msg.ID) {
			t.Fatalf("expected chat body buffer settled (reduced=%v)", reduced)
		}
		// Verify re-rendering settled message never re-activates animation or changes rendered bounds.
		imgBefore := tt.Image()
		tt.Frame()
		imgAfter := tt.Image()
		if imgBefore.Bounds() != imgAfter.Bounds() {
			t.Fatalf("settled frame bounds changed (reduced=%v): %v -> %v", reduced, imgBefore.Bounds(), imgAfter.Bounds())
		}
		if s.streams.IsActive("chat-body-" + msg.ID) {
			t.Fatalf("re-render re-activated already settled chat stream (reduced=%v)", reduced)
		}
	}
}
