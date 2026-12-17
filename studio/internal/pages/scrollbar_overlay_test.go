package pages

import (
	"fmt"
	"image/color"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func TestSidebarNavScrollNoHorizontalJumpAcrossOverflow(t *testing.T) {
	measureNavRight := func(height int) float32 {
		s := readyState("overview")
		tt := renderThemed(func(c *ui.Context) {
			ui.Box(c).Width(232).Height(float32(height)).Children(func() {
				s.leftNav(c)
			})
		}, 260, height)
		settleFrames(tt)
		b, ok := tt.Find(l10n.TR("nav.overview"))
		if !ok || b.W <= 0 {
			t.Fatalf("nav.overview button not visible at height=%d: bounds=%+v", height, b)
		}
		return b.X + b.W
	}
	tallRight := measureNavRight(720)
	shortRight := measureNavRight(320)
	if abs32(tallRight-shortRight) > 1 {
		t.Fatalf("sidebar nav item jumped horizontally across overflow: tallRight=%.1f shortRight=%.1f", tallRight, shortRight)
	}
}

func TestSelectMenuFilterNoHorizontalJump(t *testing.T) {
	itemCount := 18
	var itemH ui.Handle
	var itemR ui.Rect
	tt := renderThemed(func(c *ui.Context) {
		ui.Box(c).Width(260).Padding(8).Children(func() {
			verticalFadeScroll(c, "filter-menu", 160, "filter-menu", func() {
				ui.Column(c).FillWidth().Children(func() {
					for i := range itemCount {
						row := ui.Box(c.Key(fmt.Sprintf("opt-%d", i))).FillWidth().Height(28)
						if i == 0 {
							row.Bind(&itemH)
						}
					}
				})
			})
		})
		itemR = itemH.Bounds(c)
	}, 320, 260)
	settleFrames(tt)
	wideRight := itemR.X + itemR.W

	itemCount = 2
	settleFrames(tt)
	narrowRight := itemR.X + itemR.W
	if abs32(wideRight-narrowRight) > 1 {
		t.Fatalf("select menu option width jumped on filter: overflowRight=%.1f filteredRight=%.1f", wideRight, narrowRight)
	}
}

func TestChatMarkdownHorizontalOverlayNoTextBlockingArrows(t *testing.T) {
	s := readyState("chat")
	md := "```go\n" + strings.Repeat("const veryLongIdentifierName = 1234567890; ", 8) + "\n```\n\n| ColA | ColB | ColC | ColD | ColE | ColF |\n| --- | --- | --- | --- | --- | --- |\n| alpha | beta | gamma | delta | epsilon | zeta |\n"
	tt := renderThemed(func(c *ui.Context) {
		ui.Column(c).Width(360).Padding(8).Children(func() {
			s.renderChatMarkdownBlocks(c, "msg-1", md, nil)
		})
	}, 400, 360)
	settleFrames(tt)

	if _, found := tt.Find(l10n.TR("common.scroll_right")); found {
		t.Fatal("chat markdown code/table must not render edge scroll chevron buttons that block text selection")
	}
	if _, found := tt.Find(l10n.TR("common.scroll_left")); found {
		t.Fatal("chat markdown code/table must not render left scroll chevron buttons that block text selection")
	}
}

func TestNodesConfigDrawerAndDialogScrollScaffolds(t *testing.T) {
	t.Run("nodes-config-drawer-stable-key", func(t *testing.T) {
		s := readyState("nodes")
		s.nodes.configOpen, s.nodes.configNodeID = true, core.LocalNodeID
		tt := testUI(func(c *ui.Context) {
			ui.Themed(c, studioThemeFor(c, false)).Fill().Children(func() { s.renderNodeConfigDrawer(c) })
		}, 960, 560)
		settleFrames(tt)
		if _, ok := tt.Find(l10n.TR("common.close")); !ok {
			t.Fatal("node config drawer did not render close button")
		}
	})
	t.Run("resume-dialog-scroll-scaffold-pins-footer", func(t *testing.T) {
		s := readyState("benchmarks")
		s.resumeSource = &core.RunSummary{RunId: "run-42", Path: "/tmp/inferyard/runs/run-42"}
		tt := testUI(func(c *ui.Context) {
			ui.Themed(c, studioThemeFor(c, false)).Fill().Children(func() { s.resumeDialog(c) })
		}, 640, 300)
		settleFrames(tt)
		dlgR, ok := tt.Find(l10n.TR("dashboard.resume.dialog_label"))
		if !ok {
			t.Fatal("resume dialog not found")
		}
		btnR, ok := tt.Find(l10n.TR("dashboard.resume.close_button"))
		if !ok || btnR.Y+btnR.H > dlgR.Y+dlgR.H+1 {
			t.Fatalf("resume dialog footer clipped or missing: ok=%v btn=%+v dlg=%+v", ok, btnR, dlgR)
		}
	})
	t.Run("compare-picker-scroll-scaffold-pins-footer", func(t *testing.T) {
		s := readyState("reports")
		s.nodes.comparePickerOpen = true
		s.reports = []core.ReportSummary{{ReportId: "r1"}, {ReportId: "r2"}}
		s.nodes.compareLeftRef, s.nodes.compareRightRef = "r1", "r2"
		tt := testUI(func(c *ui.Context) {
			ui.Themed(c, studioThemeFor(c, false)).Fill().Children(func() { s.reportComparePicker(c) })
		}, 640, 260)
		settleFrames(tt)
		dlgR, ok := tt.Find(l10n.TR("nodes.compare.title"))
		if !ok {
			t.Fatal("compare picker dialog not found")
		}
		btnR, ok := tt.Find(l10n.TR("common.cancel"))
		if !ok || btnR.Y+btnR.H > dlgR.Y+dlgR.H+1 {
			t.Fatalf("compare picker footer clipped or missing: ok=%v btn=%+v dlg=%+v", ok, btnR, dlgR)
		}
	})
}

func TestMultilineTextBoxWithLeadingIconPreservesScrollbarGutter(t *testing.T) {
	draft := "line 1\nline 2\nline 3\nline 4\nline 5\nline 6\nline 7\nline 8\nline 9\nline 10\n"
	thumbMarker := ui.RGB(235, 35, 95)
	var tbH ui.Handle
	var tbR ui.Rect
	tt := testUI(func(c *ui.Context) {
		th := studioThemeFor(c, false)
		th.Scrollbar = thumbMarker
		th.ScrollbarStyle.Thumb = thumbMarker
		th.ScrollbarStyle.Hover = thumbMarker
		th.ScrollbarStyle.Active = thumbMarker
		ui.Themed(c, th).Fill().Padding(16).Children(func() {
			studioTextBox(c.Key("multi-icon-test"), &draft, components.TextBoxOptions{
				Multiline:   true,
				LeadingIcon: remixicon.Search(),
			}).FillWidth().Height(80).Bind(&tbH)
		})
		tbR = tbH.Bounds(c)
	}, 320, 200)
	tt.Frame()
	tt.Move(tbR.X+tbR.W/2, tbR.Y+tbR.H/2)
	tt.Frame()
	img := tt.Image()
	scale := float32(img.Bounds().Dx()) / 320
	wantRGBA := color.RGBA{R: thumbMarker.R, G: thumbMarker.G, B: thumbMarker.B, A: thumbMarker.A}
	textAreaRight := int((tbR.X + tbR.W - design.ScrollbarGutter) * scale)
	for y := int((tbR.Y + 2) * scale); y < int((tbR.Y+tbR.H-2)*scale); y++ {
		for x := int((tbR.X + 2) * scale); x < textAreaRight; x++ {
			if img.RGBAAt(x, y) == wantRGBA {
				t.Fatalf("multiline TextBox with LeadingIcon painted scrollbar pixel inside text area at (%d,%d)", x, y)
			}
		}
	}
}

func abs32(v float32) float32 {
	if v < 0 {
		return -v
	}
	return v
}

func TestStickyHorizontalBarTracksParentVerticalScroll(t *testing.T) {
	s := readyState("chat")
	s.service = nil
	s.nodes.snapshots = []core.NodeSnapshot{{
		Record: core.NodeRecord{NodeID: core.LocalNodeID, DisplayName: "Local"},
		Online: true,
		Services: []core.EngineState{{
			ServiceID: "svc-1", State: "running", ModelName: "Qwen3",
			EngineName: "llama.cpp", Family: "llama-cpp", Port: 8080,
		}},
	}}
	var md strings.Builder
	md.WriteString("Intro\n\n| C1 | C2 | C3 | C4 | C5 | C6 | C7 | C8 |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for i := range 40 {
		fmt.Fprintf(&md, "| val%02d-a | val%02d-b | val%02d-c | val%02d-d | val%02d-e | val%02d-f | val%02d-g | val%02d-h |\n", i, i, i, i, i, i, i, i)
	}
	s.chat.sessions = []core.ChatSession{{
		ID: "s-sticky",
		Messages: []core.ChatMessage{
			{ID: "u1", Role: "user", Content: "Show wide table"},
			{ID: "a1", Role: "assistant", Content: md.String()},
		},
	}}
	s.chat.activeSessionID = "s-sticky"
	tt := renderThemed(func(c *ui.Context) {
		ui.Box(c).Fill().Children(func() {
			s.renderChatMessagesStage(c)
		})
	}, 640, 360)
	settleFrames(tt)

	stuckCol := color.RGBA{R: 208, G: 213, B: 221, A: 255}
	findStuckRow := func() (int, bool) {
		img := tt.Image()
		b := img.Bounds()
		for y := b.Max.Y - 1; y >= b.Min.Y; y-- {
			run := 0
			for x := b.Min.X; x < b.Max.X; x++ {
				if img.RGBAAt(x, y) == stuckCol {
					run++
					if run >= 24 {
						return y, true
					}
				} else {
					run = 0
				}
			}
		}
		return -1, false
	}

	y0, ok := findStuckRow()
	if !ok || y0 < 345 || y0 > 359 {
		t.Fatalf("initial sticky horizontal bar not pinned near bottom: ok=%v y=%d", ok, y0)
	}

	tt.Scroll(320, 180, 0, 80)
	tt.Advance(time.Second)
	y1, ok := findStuckRow()
	if !ok || abs32(float32(y1-y0)) > 2 {
		t.Fatalf("sticky bar shifted after downward scroll: initial=%d afterDown=%d ok=%v", y0, y1, ok)
	}

	tt.Scroll(320, 180, 0, -50)
	tt.Advance(time.Second)
	y2, ok := findStuckRow()
	if !ok || abs32(float32(y2-y0)) > 2 {
		t.Fatalf("sticky bar vanished or shifted after upward scroll: initial=%d afterUp=%d ok=%v", y0, y2, ok)
	}
}

func TestShortHistoryTableNoHorizontalShiftOnHover(t *testing.T) {
	for _, n := range []int{1, 3, 5} {
		t.Run(fmt.Sprintf("rows-%d", n), func(t *testing.T) {
			s := readyState("benchmarks")
			runs := make([]core.RunSummary, n)
			for i := range n {
				mdl, eng, ts := "Qwen3-8B", "llama-cpp", "2026-12-17T08:00:00Z"
				runs[i] = core.RunSummary{
					RunId: fmt.Sprintf("run-%d", i), Path: fmt.Sprintf("/tmp/r%d", i),
					ModelName: &mdl, Engine: &eng, Status: "completed",
					StartedAt: &ts,
				}
			}
			tt := renderThemed(func(c *ui.Context) {
				ui.Box(c).Fill().Padding(16).Children(func() {
					s.renderHistoryTable(c, runs)
				})
			}, 1400, 820)
			settleFrames(tt)
			before, ok := tt.Find(l10n.TR("dashboard.history.col_started"))
			if !ok {
				t.Fatal("started column header not found")
			}
			tt.Move(180, 54)
			settleFrames(tt)
			after, ok := tt.Find(l10n.TR("dashboard.history.col_started"))
			if !ok {
				t.Fatal("started column header missing after hover")
			}
			if abs32(before.X-after.X) > 0.5 {
				t.Fatalf("short history table (%d rows) shifted horizontally on hover: %.1f -> %.1f", n, before.X, after.X)
			}
		})
	}
}

func TestChatLandmarkSummaryAndRecencyGroupLabel(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	md := "模型 | 分数\n--- | ---\nA | 90\n\n总结段落"
	cst := time.FixedZone("CST", 8*3600)
	nowLocal := time.Date(2026, 12, 17, 12, 0, 0, 0, cst)
	sameDayUTC := time.Date(2026, 12, 16, 17, 0, 0, 0, time.UTC) // 2026-12-17 01:00 +0800
	olderUTC := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)

	var lms []design.ScrollbarLandmark
	var lblToday, lblOlder string
	tt := renderThemed(func(c *ui.Context) {
		lms = buildChatTurnLandmarks(c, []core.ChatMessage{
			{ID: "u1", Role: "user", Content: "对比表格"},
			{ID: "a1", Role: "assistant", Content: md},
		}, nil)
		lblToday = recencyGroupLabel(c, nowLocal, sameDayUTC)
		lblOlder = recencyGroupLabel(c, nowLocal, olderUTC)
	}, 400, 200)
	tt.Frame()

	if len(lms) != 1 || lms[0].Tag != "表格" || lms[0].Preview != "总结段落" {
		t.Fatalf("unexpected pipeless table landmark summary: %+v", lms)
	}
	if lblToday != "今天" {
		t.Fatalf("same instant UTC vs CST should group as 今天, got %q", lblToday)
	}
	if lblOlder != "12月15日" {
		t.Fatalf("zh-Hans older date should be localized (12月15日), got %q", lblOlder)
	}
}
