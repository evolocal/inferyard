package pages

import (
	"fmt"
	"image/color"
	"strings"
	"testing"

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
