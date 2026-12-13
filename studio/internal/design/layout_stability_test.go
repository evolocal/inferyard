package design

import (
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
)

func TestTabPanelNoOverflowOnGridGrowthOrTabSwapWithMotion(t *testing.T) {
	tab := 0
	gridItems := 2
	var gridRect ui.Rect

	tt := ui.NewTesterWith(func(c *ui.Context) {
		ui.Column(c).Width(600).Gap(12).Children(func() {
			TabPanel(c, "models-tab", tab, 8, func() {
				if tab == 0 {
					gridRect = ui.Grid(c).FillWidth().Columns(2).Gap(8).Children(func() {
						for i := range gridItems {
							ui.Box(c.Key(fmt.Sprintf("cell-%d", i))).FillWidth().Height(80).
								Label(fmt.Sprintf("cell-%d", i))
						}
					}).LayoutBounds()
				} else {
					ui.Box(c).FillWidth().Height(120).Label("tab-1-body")
				}
			})
			ui.Box(c).FillWidth().Height(32).Label("below-tabs")
		})
	}, 640, 800, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})

	tt.Frame()
	tt.Advance(400 * time.Millisecond)
	tt.Frame()

	// Grow multi-row ui.Grid from 1 row (80px) to 3 rows (256px) with ReduceMotion=false.
	gridItems = 6
	for _, step := range []time.Duration{0, 60 * time.Millisecond, 120 * time.Millisecond, 350 * time.Millisecond} {
		if step > 0 {
			tt.Advance(step)
		}
		tt.Frame()
		lastCell, ok := tt.Find("cell-5")
		if !ok {
			t.Fatalf("missing cell-5 at step %v", step)
		}
		sib, ok := tt.Find("below-tabs")
		if !ok {
			t.Fatalf("missing below-tabs at step %v", step)
		}
		if lastCell.Y+lastCell.H > sib.Y+0.5 {
			t.Fatalf("TabPanel grid overflowed sibling at step %v: cellBottom=%.1f siblingY=%.1f grid=%+v",
				step, lastCell.Y+lastCell.H, sib.Y, gridRect)
		}
	}

	// Switch from tall tab (3 rows) to short tab (120px) and verify zero overlap.
	tab = 1
	for _, step := range []time.Duration{0, 50 * time.Millisecond, 350 * time.Millisecond} {
		if step > 0 {
			tt.Advance(step)
		}
		tt.Frame()
		body, ok := tt.Find("tab-1-body")
		if !ok {
			t.Fatalf("missing tab-1-body at step %v", step)
		}
		sib, ok := tt.Find("below-tabs")
		if !ok {
			t.Fatalf("missing below-tabs at step %v", step)
		}
		if body.Y+body.H > sib.Y+0.5 {
			t.Fatalf("TabPanel overlapped sibling on tab switch at step %v: bodyBottom=%.1f siblingY=%.1f",
				step, body.Y+body.H, sib.Y)
		}
	}
}

func TestCollapseRevealPaddedAndFoldAndPipelineCardMotion(t *testing.T) {
	// CollapseRevealPadded takes 0px height and 0px extra gap when closed.
	visible := false
	var afterRect ui.Rect
	ttCol := ui.NewTesterWith(func(c *ui.Context) {
		ui.Column(c).Width(320).Gap(0).Children(func() {
			ui.Box(c).FillWidth().Height(24)
			CollapseRevealPadded(c, "opt-slot", visible, CollapseSpacing{Top: 8, Bottom: 4}, func() {
				ui.Box(c).FillWidth().Height(40).Label("opt-content")
			})
			afterRect = ui.Box(c.Key("opt-after")).FillWidth().Height(20).
				Transition(SiblingPositionTransition(c)).LayoutBounds()
		})
	}, 360, 240, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
	ttCol.Frame()
	closedY := afterRect.Y
	if !almostEq(closedY, 24, 0.5) {
		t.Fatalf("closed CollapseRevealPadded left extra gap: afterY=%.1f want 24", closedY)
	}
	visible = true
	ttCol.Frame()
	ttCol.Advance(400 * time.Millisecond)
	ttCol.Frame()
	openY := afterRect.Y
	if !almostEq(openY, 24+8+40+4, 1.0) {
		t.Fatalf("open CollapseRevealPadded height mismatch: afterY=%.1f want 76", openY)
	}
	visible = false
	ttCol.Frame()
	ttCol.Advance(400 * time.Millisecond)
	ttCol.Frame()
	if !almostEq(afterRect.Y, closedY, 0.5) {
		t.Fatalf("CollapseRevealPadded did not return to closedY: %.1f -> %.1f", closedY, afterRect.Y)
	}

	// FoldKeyedWith animates container height smoothly when opened.
	var foldAfter ui.Rect
	ttFold := ui.NewTesterWith(func(c *ui.Context) {
		ui.Column(c).Width(360).Gap(8).Children(func() {
			FoldKeyedWith(c, "fold-anim", "Details", true, false, func() {
				ui.Box(c).FillWidth().Height(80).Label("fold-body")
			})
			foldAfter = ui.Box(c.Key("fold-after")).FillWidth().Height(20).
				Transition(SiblingPositionTransition(c)).LayoutBounds()
		})
	}, 400, 300, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
	ttFold.Frame()
	yClosed := foldAfter.Y
	trig, ok := ttFold.Find("Details")
	if !ok {
		t.Fatal("missing FoldKeyedWith trigger")
	}
	ttFold.ClickAt(trig.X+trig.W/2, trig.Y+trig.H/2)
	ttFold.Frame()
	ttFold.Advance(90 * time.Millisecond)
	ttFold.Frame()
	yMid := foldAfter.Y
	ttFold.Advance(400 * time.Millisecond)
	ttFold.Frame()
	yOpen := foldAfter.Y
	if !(yOpen > yClosed+60 && yMid > yClosed && yMid < yOpen) {
		t.Fatalf("FoldKeyedWith did not animate smoothly: closed=%.1f mid=%.1f open=%.1f", yClosed, yMid, yOpen)
	}

	// PipelineCard keys inner MaterialCard and Body so adding SubHeader glides Body smoothly.
	showSub := false
	ttPipe := ui.NewTesterWith(func(c *ui.Context) {
		opts := PipelineCardOptions{
			Key:      "pipe-motion",
			RowLabel: "Steps",
			Current:  0,
			Steps:    []WorkflowStepItem{{Label: "A"}, {Label: "B"}},
			Body:     func(bool) { ui.Box(c).FillWidth().Height(40).Label("pipe-body-marker") },
		}
		if showSub {
			opts.SubHeader = func() { ui.Box(c).FillWidth().Height(36).Label("pipe-sub") }
		}
		ui.Column(c).Width(520).Children(func() { PipelineCard(c, opts) })
	}, 560, 400, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: false}})
	ttPipe.Frame()
	body0, ok := ttPipe.Find("pipe-body-marker")
	if !ok {
		t.Fatal("missing pipe-body-marker")
	}
	showSub = true
	ttPipe.Frame()
	ttPipe.Advance(80 * time.Millisecond)
	ttPipe.Frame()
	bodyMid, _ := ttPipe.Find("pipe-body-marker")
	ttPipe.Advance(400 * time.Millisecond)
	ttPipe.Frame()
	body1, _ := ttPipe.Find("pipe-body-marker")
	if !(body1.Y > body0.Y+30 && bodyMid.Y > body0.Y && bodyMid.Y < body1.Y) {
		t.Fatalf("PipelineCard body did not glide smoothly: %.1f -> %.1f -> %.1f", body0.Y, bodyMid.Y, body1.Y)
	}
}

func TestHighContrastInsetWellBorderOverlayAndDialogWidthHintParity(t *testing.T) {
	// InsetWell and ApplyBorderOverlay preserve exact dimensions across HighContrast toggle.
	hc := false
	var wellRect, overlayRect ui.Rect
	ttHC := ui.NewTester(func(c *ui.Context) {
		ui.Column(c).Width(300).Gap(8).Children(func() {
			wellRect = InsetWell(c, ui.Box(c).FillWidth().Padding(8, 12)).Children(func() {
				ui.Box(c).FillWidth().Height(20)
			}).LayoutBounds()
			el := ui.Box(c).FillWidth().Padding(8, 12).Radius(8)
			if c.Preferences().HighContrast {
				ApplyBorderOverlay(el, 1.5, TokensOf(c).Color.Danger.Solid, 8)
			} else {
				el.Border(1, TokensOf(c).Color.BorderSubtle)
			}
			overlayRect = el.Children(func() { ui.Box(c).FillWidth().Height(20) }).LayoutBounds()
		})
	}, 340, 200)
	ttHC.Frame()
	well0, ov0 := wellRect, overlayRect
	hc = true
	ttHC.SetPreferences(ui.Preferences{HighContrast: hc})
	ttHC.Frame()
	if !almostEq(well0.W, wellRect.W, 0.1) || !almostEq(well0.H, wellRect.H, 0.1) {
		t.Fatalf("InsetWell shifted on HighContrast: %+v -> %+v", well0, wellRect)
	}
	if !almostEq(ov0.W, overlayRect.W, 0.1) || !almostEq(ov0.H, overlayRect.H, 0.1) {
		t.Fatalf("ApplyBorderOverlay shifted on HighContrast: %+v -> %+v", ov0, overlayRect)
	}

	// DialogFrame honors options.Width on Frame 1 so ContainerWidthHint matches Frame 2.
	open := true
	var hints []float32
	var dlgPanelW float32
	ttDlg := ui.NewTester(func(c *ui.Context) {
		SetMotionInstant(c, true)
		DialogFrame(c, &open, DialogFrameOptions{
			Label: "Wide Dialog",
			Width: c.Theme().Space(140),
		}, func(panel ui.Element) {
			hints = append(hints, EstimatedContentWidth(c))
			dlgPanelW = panel.LayoutBounds().W
			ui.Box(c).FillWidth().Height(40)
		})
	}, 900, 600)
	ttDlg.Frame()
	ttDlg.Frame()
	if len(hints) < 2 {
		t.Fatalf("expected 2 frames of width hints, got %v", hints)
	}
	if !almostEq(hints[0], hints[1], 0.5) || !almostEq(dlgPanelW, 560, 1.0) {
		t.Fatalf("DialogFrame Frame-1 width hint mismatched Frame 2: f1=%.1f f2=%.1f panelW=%.1f", hints[0], hints[1], dlgPanelW)
	}
}
