package pages

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func clickMatchedRole(t *testing.T, tt *ui.Tester, role ui.AccessRole, name string, pickLast bool) ui.AccessInfo {
	t.Helper()
	return clickMatchedRoleWhere(t, tt, role, name, pickLast, func(got string) bool { return got == name })
}

func clickMatchedRolePrefix(t *testing.T, tt *ui.Tester, role ui.AccessRole, prefix string, pickLast bool) ui.AccessInfo {
	t.Helper()
	return clickMatchedRoleWhere(t, tt, role, prefix, pickLast, func(got string) bool {
		return got == prefix || strings.HasPrefix(got, prefix+" · ")
	})
}

func clickMatchedRoleWhere(t *testing.T, tt *ui.Tester, role ui.AccessRole, desc string, pickLast bool, match func(string) bool) ui.AccessInfo {
	t.Helper()
	var matches []ui.AccessInfo
	var available []string
	for _, info := range tt.AccessAll() {
		if info.Role == role {
			available = append(available, fmt.Sprintf("%q(%.0f,%.0f %.0fx%.0f)", info.Name, info.Bounds.X, info.Bounds.Y, info.Bounds.W, info.Bounds.H))
		}
		if info.Role == role && match(info.Name) && info.Bounds.W > 0 && info.Bounds.H > 0 {
			matches = append(matches, info)
		}
	}
	if len(matches) == 0 {
		t.Fatalf("missing visible %v %q (available %v: [%s])", role, desc, role, strings.Join(available, ", "))
	}
	chosen := matches[0]
	if pickLast {
		chosen = matches[len(matches)-1]
	}
	tt.ClickAt(chosen.Bounds.Center())
	tt.Frame()
	return chosen
}

func clickTopmostRole(t *testing.T, tt *ui.Tester, role ui.AccessRole, name string) ui.AccessInfo {
	t.Helper()
	var best ui.AccessInfo
	found := false
	for _, info := range tt.AccessAll() {
		if info.Role == role && info.Name == name && info.Bounds.W > 0 && info.Bounds.H > 0 {
			if !found || info.Bounds.Y < best.Bounds.Y {
				best, found = info, true
			}
		}
	}
	if !found {
		t.Fatalf("missing visible %v %q", role, name)
	}
	tt.ClickAt(best.Bounds.Center())
	tt.Frame()
	return best
}

func replaceTextBoxInput(t *testing.T, tt *ui.Tester, label, value string, pickLast bool) {
	t.Helper()
	clickMatchedRole(t, tt, ui.RoleTextField, label, pickLast)
	tt.Key(ui.Cmd, ui.KeyA)
	tt.Key(0, ui.KeyBackspace)
	if value != "" {
		tt.Type(value)
	}
	settleFrames(tt)
}

func newChatDrawersFixture(t *testing.T, seeded []core.ChatSession) (*viewState, *core.Service, *ui.Tester) {
	t.Helper()
	s, svc := newHeadlessChatState(t, seeded)
	s.managedServices = []core.EngineState{{
		ServiceID: "local-1", State: "running", ModelName: "Qwen3-8B-Q4_K_M",
		ServedModel: "qwen3-8b", EngineName: "llama.cpp", Family: "llama-cpp",
		Endpoint: "http://127.0.0.1:18080", ContextSize: 32768,
	}}
	tt := renderThemed(s.view, 1280, 900)
	settleFrames(tt)
	return s, svc, tt
}

func TestChatDrawersAndActionsHeadless(t *testing.T) {
	t.Run("history_drawer_search_switch_delete_and_new_chat", func(t *testing.T) {
		now := time.Now()
		seeded := []core.ChatSession{
			{
				ID: "sess-alpha", Title: "Alpha Code Review", TargetID: "svc-local-1",
				Params: core.DefaultChatParams(), UpdatedAt: now,
				Messages: []core.ChatMessage{
					{ID: "u-a", Role: "user", Content: "Review mutex locking", Status: core.ChatStatusDone, CreatedAt: now},
					{ID: "a-a", Role: "assistant", Content: "Alpha lock analysis", Status: core.ChatStatusDone, CreatedAt: now},
				},
			},
			{
				ID: "sess-beta", Title: "Beta SQL Tuning", TargetID: "svc-local-1",
				Params: core.DefaultChatParams(), UpdatedAt: now.Add(-15 * time.Minute),
				Messages: []core.ChatMessage{
					{ID: "u-b", Role: "user", Content: "Optimize join index", Status: core.ChatStatusDone, CreatedAt: now},
					{ID: "a-b", Role: "assistant", Content: "Beta composite index plan", Status: core.ChatStatusDone, CreatedAt: now},
				},
			},
			{
				ID: "sess-gamma", Title: "Gamma Release Notes", TargetID: "svc-local-1",
				Params: core.DefaultChatParams(), UpdatedAt: now.Add(-2 * time.Hour),
				Messages: []core.ChatMessage{
					{ID: "u-g", Role: "user", Content: "Draft release changelog", Status: core.ChatStatusDone, CreatedAt: now},
				},
			},
		}
		s, svc, tt := newChatDrawersFixture(t, seeded)
		requireTexts(t, tt, "Review mutex locking", "Alpha lock analysis")

		// Open history drawer via header History button.
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("chat.action.history"), false)
		settleFrames(tt)
		if !s.chat.historyOpen {
			t.Fatal("expected History header button to open history drawer")
		}
		requireTexts(t, tt, l10n.TR("chat.history.title"), "Alpha Code Review", "Beta SQL Tuning", "Gamma Release Notes")

		// Search filter: matching query narrows rows, unmatched query shows empty state.
		searchLabel := l10n.TR("chat.history.search_placeholder")
		replaceTextBoxInput(t, tt, searchLabel, "beta", true)
		requireTexts(t, tt, "Beta SQL Tuning")
		requireNoTexts(t, tt, "Alpha Code Review", "Gamma Release Notes", l10n.TR("chat.history.empty"))

		replaceTextBoxInput(t, tt, searchLabel, "no-such-thread", true)
		requireTexts(t, tt, l10n.TR("chat.history.empty"))
		requireNoTexts(t, tt, "Alpha Code Review", "Beta SQL Tuning", "Gamma Release Notes")

		replaceTextBoxInput(t, tt, searchLabel, "", true)
		requireTexts(t, tt, "Alpha Code Review", "Beta SQL Tuning", "Gamma Release Notes")

		// Switch session from history drawer and verify active messages swap.
		clickMatchedRolePrefix(t, tt, ui.RoleButton, "Beta SQL Tuning", false)
		settleFrames(tt)
		if s.chat.historyOpen {
			t.Fatal("expected selecting a session to close history drawer")
		}
		if s.chat.activeSessionID != "sess-beta" {
			t.Fatalf("expected active session sess-beta, got %q", s.chat.activeSessionID)
		}
		requireTexts(t, tt, "Optimize join index", "Beta composite index plan")
		requireNoTexts(t, tt, "Review mutex locking", "Alpha lock analysis")

		// Re-open history drawer, delete Gamma session, verify state and persistence.
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("chat.action.history"), false)
		settleFrames(tt)
		delGamma := l10n.TR("chat.history.delete") + " · Gamma Release Notes"
		clickMatchedRole(t, tt, ui.RoleButton, delGamma, true)
		settleFrames(tt)
		if len(s.chat.sessions) != 2 {
			t.Fatalf("expected 2 sessions after deleting gamma, got %d", len(s.chat.sessions))
		}
		if slices.ContainsFunc(svc.ChatSnapshot().Sessions, func(cs core.ChatSession) bool { return cs.ID == "sess-gamma" }) {
			t.Fatal("expected deleted session sess-gamma removed from service snapshot")
		}
		requireNoTexts(t, tt, "Gamma Release Notes")

		// Click "+ New Chat" inside the history drawer (last matching button is in drawer overlay).
		drawerNewBtn := clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("chat.action.new_chat"), true)
		if drawerNewBtn.Bounds.Y < 40 {
			t.Fatalf("expected drawer New Chat button below top header bar, got bounds %+v", drawerNewBtn.Bounds)
		}
		settleFrames(tt)
		if s.chat.historyOpen {
			t.Fatal("expected New Chat from drawer to close history drawer")
		}
		if len(s.chat.sessions) != 3 {
			t.Fatalf("expected 3 sessions after New Chat, got %d", len(s.chat.sessions))
		}
		active := s.activeChatSession()
		if active == nil || active.ID == "sess-beta" || len(active.Messages) != 0 {
			t.Fatalf("expected fresh empty active session, got %+v", active)
		}
		requireRole(t, tt, ui.RoleButton, l10n.TR("chat.starter.code_title"))
	})

	t.Run("params_drawer_presets_inputs_system_thinking_reset_and_done", func(t *testing.T) {
		seeded := []core.ChatSession{{
			ID: "sess-params", Title: "Params Session", TargetID: "svc-local-1",
			Params: core.DefaultChatParams(), UpdatedAt: time.Now(),
		}}
		s, svc, tt := newChatDrawersFixture(t, seeded)

		// Open Params drawer via header Params button (topmost matching button is in top header).
		headerParams := clickTopmostRole(t, tt, ui.RoleButton, l10n.TR("chat.action.params"))
		if headerParams.Bounds.Y > 120 {
			t.Fatalf("expected header Params button near top, got bounds %+v", headerParams.Bounds)
		}
		settleFrames(tt)
		if !s.chat.paramsOpen {
			t.Fatal("expected header Params button to open params drawer")
		}
		requireTexts(t, tt, l10n.TR("chat.params.title"), "Qwen3-8B-Q4_K_M")

		assertParams := func(wantTemp, wantTopP float64, wantMax int, wantThink bool, wantSys string) {
			t.Helper()
			sess := s.activeChatSession()
			if math.Abs(sess.Params.Temperature-wantTemp) > 1e-9 ||
				math.Abs(sess.Params.TopP-wantTopP) > 1e-9 ||
				sess.Params.MaxTokens != wantMax ||
				sess.Params.ThinkingMode != wantThink ||
				sess.Params.SystemPrompt != wantSys {
				t.Fatalf("ui params mismatch: got %+v, want temp=%v topP=%v max=%d think=%v sys=%q",
					sess.Params, wantTemp, wantTopP, wantMax, wantThink, wantSys)
			}
			snap := svc.ChatSnapshot()
			if len(snap.Sessions) == 0 {
				t.Fatal("missing session in service snapshot")
			}
			got := snap.Sessions[0].Params
			if math.Abs(got.Temperature-wantTemp) > 1e-9 ||
				math.Abs(got.TopP-wantTopP) > 1e-9 ||
				got.MaxTokens != wantMax ||
				got.ThinkingMode != wantThink ||
				got.SystemPrompt != wantSys {
				t.Fatalf("persisted params mismatch: got %+v, want temp=%v topP=%v max=%d think=%v sys=%q",
					got, wantTemp, wantTopP, wantMax, wantThink, wantSys)
			}
		}

		// Sampling presets: Precise -> Creative -> Balanced.
		clickMatchedRole(t, tt, ui.RoleRadio, l10n.TR("chat.params.preset.precise"), true)
		settleFrames(tt)
		assertParams(0.2, 0.85, 2048, false, "")
		if s.chat.tempInput != "0.2" || s.chat.topPInput != "0.85" {
			t.Fatalf("expected preset inputs synced, got temp=%q topP=%q", s.chat.tempInput, s.chat.topPInput)
		}

		clickMatchedRole(t, tt, ui.RoleRadio, l10n.TR("chat.params.preset.creative"), true)
		settleFrames(tt)
		assertParams(1.0, 0.95, 2048, false, "")

		clickMatchedRole(t, tt, ui.RoleRadio, l10n.TR("chat.params.preset.balanced"), true)
		settleFrames(tt)
		assertParams(0.7, 0.9, 2048, false, "")

		// Edit numeric inputs: valid values update params and mark Custom; invalid/out-of-range keep prior valid values.
		tempLabel := l10n.TR("chat.params.temperature")
		topPLabel := l10n.TR("chat.params.top_p")
		maxTokLabel := l10n.TR("chat.params.max_tokens")

		replaceTextBoxInput(t, tt, tempLabel, "1.35", true)
		settleFrames(tt)
		assertParams(1.35, 0.9, 2048, false, "")
		requireTexts(t, tt, l10n.TR("chat.params.custom"))

		replaceTextBoxInput(t, tt, tempLabel, "2.5", true)
		assertParams(1.35, 0.9, 2048, false, "")
		replaceTextBoxInput(t, tt, tempLabel, "not-a-num", true)
		assertParams(1.35, 0.9, 2048, false, "")

		replaceTextBoxInput(t, tt, topPLabel, "0.75", true)
		assertParams(1.35, 0.75, 2048, false, "")
		replaceTextBoxInput(t, tt, topPLabel, "1.4", true)
		assertParams(1.35, 0.75, 2048, false, "")
		replaceTextBoxInput(t, tt, topPLabel, "0", true)
		assertParams(1.35, 0.75, 2048, false, "")

		replaceTextBoxInput(t, tt, maxTokLabel, "4096", true)
		assertParams(1.35, 0.75, 4096, false, "")
		replaceTextBoxInput(t, tt, maxTokLabel, "32", true)
		assertParams(1.35, 0.75, 4096, false, "")
		replaceTextBoxInput(t, tt, maxTokLabel, "70000", true)
		assertParams(1.35, 0.75, 4096, false, "")

		// Edit system prompt and toggle thinking mode switch inside Params drawer.
		replaceTextBoxInput(t, tt, l10n.TR("chat.params.system_title"), "Answer concisely.", true)
		clickMatchedRole(t, tt, ui.RoleSwitch, l10n.TR("chat.thinking.label"), true)
		settleFrames(tt)
		assertParams(1.35, 0.75, 4096, true, "Answer concisely.")

		// Reset restores DefaultChatParams and re-syncs input fields.
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("chat.params.reset"), true)
		settleFrames(tt)
		def := core.DefaultChatParams()
		assertParams(def.Temperature, def.TopP, def.MaxTokens, def.ThinkingMode, def.SystemPrompt)
		if s.chat.tempInput != "0.7" || s.chat.topPInput != "0.9" || s.chat.maxTokensInput != "2048" {
			t.Fatalf("expected reset inputs synced, got temp=%q topP=%q max=%q",
				s.chat.tempInput, s.chat.topPInput, s.chat.maxTokensInput)
		}
		requireNoTexts(t, tt, l10n.TR("chat.params.custom"))

		// Done closes the Params drawer.
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("chat.action.done"), true)
		settleFrames(tt)
		if s.chat.paramsOpen {
			t.Fatal("expected Done button to close params drawer")
		}
		requireNoRole(t, tt, ui.RoleButton, l10n.TR("chat.action.done"))
	})

	t.Run("thinking_toggle_inline_user_edit_button_and_clear_session", func(t *testing.T) {
		now := time.Now()
		seeded := []core.ChatSession{{
			ID: "sess-actions", Title: "Prefix Sum Question", TargetID: "svc-local-1",
			Params: core.DefaultChatParams(), UpdatedAt: now,
			Messages: []core.ChatMessage{
				{
					ID: "u-1", Role: "user", Content: "Explain prefix sums",
					Status: core.ChatStatusDone, CreatedAt: now,
				},
				{
					ID: "a-1", Role: "assistant",
					Thinking:  "Deriving O(n) prefix sum recurrence",
					Content:   "Store cumulative totals so each range query runs in O(1).",
					Status:    core.ChatStatusDone,
					Metrics:   core.ChatTurnMetrics{ThinkingMs: 1400, CompletionTokens: 18},
					CreatedAt: now,
				},
			},
		}}
		s, svc, tt := newChatDrawersFixture(t, seeded)

		// Thinking block starts collapsed after completion; click header to expand then collapse.
		thinkHeader := l10n.TRf("chat.thinking.header_timed", "sec", "1.4")
		requireRole(t, tt, ui.RoleButton, thinkHeader)
		if s.chatThinkingExpanded("a-1") {
			t.Fatal("expected completed thinking block to start collapsed")
		}
		requireNoTexts(t, tt, "Deriving O(n) prefix sum recurrence")

		clickMatchedRole(t, tt, ui.RoleButton, thinkHeader, false)
		settleFrames(tt)
		if !s.chatThinkingExpanded("a-1") {
			t.Fatal("expected clicking thinking header to expand thinking block")
		}
		requireTexts(t, tt, "Deriving O(n) prefix sum recurrence")

		clickMatchedRole(t, tt, ui.RoleButton, thinkHeader, false)
		settleFrames(tt)
		if s.chatThinkingExpanded("a-1") {
			t.Fatal("expected second thinking header click to collapse thinking block")
		}
		requireNoTexts(t, tt, "Deriving O(n) prefix sum recurrence")

		// Hover user message row and click Edit icon button directly (no s.chatStartEdit shortcut).
		if err := tt.Hover("Explain prefix sums"); err != nil {
			t.Fatalf("hover user message: %v", err)
		}
		tt.Frame()
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("chat.action.edit"), false)
		settleFrames(tt)
		if s.chat.editingMsgID != "u-1" || s.chat.editingDraft != "Explain prefix sums" {
			t.Fatalf("expected inline edit mode for u-1, got id=%q draft=%q", s.chat.editingMsgID, s.chat.editingDraft)
		}
		requireRole(t, tt, ui.RoleButton, l10n.TR("common.cancel"))
		requireRole(t, tt, ui.RoleButton, l10n.TR("chat.action.save_send"))
		replaceTextBoxInput(t, tt, l10n.TR("chat.action.edit"), "Explain 2D prefix sums", true)
		if !strings.Contains(s.chat.editingDraft, "2D prefix sums") {
			t.Fatalf("expected inline edit textbox input to update draft, got %q", s.chat.editingDraft)
		}
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("common.cancel"), false)
		settleFrames(tt)
		if s.chat.editingMsgID != "" {
			t.Fatalf("expected Cancel to exit inline edit mode, still editing %q", s.chat.editingMsgID)
		}

		// Click Clear active session button in composer and verify messages clear.
		clearLabel := l10n.TR("chat.action.clear")
		requireRole(t, tt, ui.RoleButton, clearLabel)
		clickMatchedRole(t, tt, ui.RoleButton, clearLabel, false)
		settleFrames(tt)
		if got := len(s.activeChatSession().Messages); got != 0 {
			t.Fatalf("expected active session messages cleared, got %d", got)
		}
		if snap := svc.ChatSnapshot(); len(snap.Sessions) == 0 || len(snap.Sessions[0].Messages) != 0 {
			t.Fatalf("expected persisted session messages cleared, got %+v", snap.Sessions)
		}
		requireNoRole(t, tt, ui.RoleButton, clearLabel)
		requireRole(t, tt, ui.RoleButton, l10n.TR("chat.starter.code_title"))
	})

	t.Run("history_drawer_truncated_title_keeps_visible_bounds_and_tooltip_description", func(t *testing.T) {
		now := time.Now()
		longTitle := "Extremely Long Chat Session Title That Must Truncate Inside The 376px History Drawer Without Collapsing Row Bounds"
		seeded := []core.ChatSession{
			{
				ID: "sess-long", Title: longTitle, TargetID: "svc-local-1",
				Params: core.DefaultChatParams(), UpdatedAt: now,
				Messages: []core.ChatMessage{
					{ID: "u-l", Role: "user", Content: "Long session prompt", Status: core.ChatStatusDone, CreatedAt: now},
				},
			},
			{
				ID: "sess-short", Title: "Short Followup", TargetID: "svc-local-1",
				Params: core.DefaultChatParams(), UpdatedAt: now.Add(-5 * time.Minute),
				Messages: []core.ChatMessage{
					{ID: "u-s", Role: "user", Content: "Short session prompt", Status: core.ChatStatusDone, CreatedAt: now},
				},
			},
		}
		s, _, tt := newChatDrawersFixture(t, seeded)
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("chat.action.history"), false)
		settleFrames(tt)
		if !s.chat.historyOpen {
			t.Fatal("expected History header button to open history drawer")
		}
		// Clicking a sibling row must succeed with non-zero bounds even when another row truncates.
		row := clickMatchedRolePrefix(t, tt, ui.RoleButton, "Short Followup", false)
		if row.Bounds.W <= 0 || row.Bounds.H <= 0 {
			t.Fatalf("expected visible row bounds, got %+v", row.Bounds)
		}
		settleFrames(tt)
		if s.chat.activeSessionID != "sess-short" {
			t.Fatalf("expected active session sess-short, got %q", s.chat.activeSessionID)
		}
		// Re-open and verify the truncated row exposes full description and remains clickable.
		clickMatchedRole(t, tt, ui.RoleButton, l10n.TR("chat.action.history"), false)
		settleFrames(tt)
		longRow := clickMatchedRolePrefix(t, tt, ui.RoleButton, longTitle, false)
		if !strings.Contains(longRow.Description, longTitle) {
			t.Fatalf("expected truncated row Description to contain full title, got %q", longRow.Description)
		}
	})
}
