package pages

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/l10n"
	"pgregory.net/rapid"
)

// INF-SUI1-c0d44673-07: cached text width/height parity with ShapeText and theme font isolation.
func TestPropCachedTextMeasureThemeFontParityAndIsolation(t *testing.T) {
	fonts := []string{"", "monospace", "sans-serif", "Inter"}
	fontSig := ui.NewSignal("")
	var activeC *ui.Context
	var reqText string
	var reqSize float32
	var reqWeight int
	var reqTab bool
	var gotW, wantW, gotH, wantH float32
	tick := ui.NewSignal(0)

	tt := ui.NewTesterWith(func() {
		design.SetMotionInstant(true)
		thFn := func() *ui.Theme {
			base := studioTheme()
			cp := *base
			cp.Font = fontSig.Get()
			return &cp
		}
		ui.Themed(thFn).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.DynamicOn(tick.Get, func(int) {
				c := ui.Current()
				activeC = c
				gotW = cachedMeasureTextWidth(reqText, reqSize, reqWeight, reqTab)
				if reqText == "" {
					wantW = 0
				} else {
					wantW = c.ShapeText(reqText, textMeasureStyle(c.Theme().Font, reqSize, reqWeight, reqTab), 0).Width
				}
				gotH = cachedSingleLineHeight(reqSize)
				st := textMeasureStyle(c.Theme().Font, reqSize, 0, false)
				latinH := c.ShapeText("Ag", st, 0).Height
				cjkH := c.ShapeText(l10n.T(l10n.LanguageZhHans, "common.save"), st, 0).Height
				wantH = max(latinH, cjkH)
			})
		})
	}, 400, 120, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	defer tt.Close()

	rapid.Check(t, func(rt *rapid.T) {
		f1 := rapid.SampledFrom(fonts).Draw(rt, "font1")
		f2 := rapid.SampledFrom(fonts).Draw(rt, "font2")
		reqText = rapid.SampledFrom([]string{"", "Hello 123", "模型吞吐量 42.5 tok/s", "Qwen3-8B_Q4_K_M", "WWWWWWWW"}).Draw(rt, "text")
		reqSize = float32(rapid.IntRange(10, 24).Draw(rt, "size"))
		reqWeight = rapid.SampledFrom([]int{0, 400, 500, 600, 700}).Draw(rt, "weight")
		reqTab = rapid.Bool().Draw(rt, "tabular")

		for _, f := range []string{f1, f2, f1} {
			fontSig.Set(f)
			tick.Update(func(n int) int { return n + 1 })
			tt.Frame()
			if activeC == nil {
				rt.Fatal("missing active ui.Context")
			}
			if reqText == "" && gotW != 0 {
				rt.Fatalf("empty text width=%v want=0", gotW)
			}
			if gotW != wantW {
				rt.Fatalf("cachedMeasureTextWidth(%q, font=%q)=%v != direct ShapeText=%v", reqText, f, gotW, wantW)
			}
			if gotH < wantH {
				rt.Fatalf("cachedSingleLineHeight(size=%v, font=%q)=%v < max(latin,cjk)=%v", reqSize, f, gotH, wantH)
			}
			// Repeat same key -> idempotent.
			prevW, prevH := gotW, gotH
			tick.Update(func(n int) int { return n + 1 })
			tt.Frame()
			if gotW != prevW || gotH != prevH {
				rt.Fatalf("cache not idempotent: (%v,%v) -> (%v,%v)", prevW, prevH, gotW, gotH)
			}
		}
	})
}

// INF-SUI1-23d23e7e-09: passive toast pass-through, interactive toast clicks, countdown monotonicity across theme toggles.
type toastPassthroughMachine struct {
	s           *viewState
	tt          *ui.Tester
	darkSig     *ui.Signal[bool]
	underClicks int
	actionHits  int
	interactive bool
	cd          *toastCountdownState
	prevElapsed time.Duration
}

func (m *toastPassthroughMachine) init(_ *rapid.T) {
	m.s = readyState("overview")
	m.darkSig = ui.NewSignal(false)
	m.cd = &toastCountdownState{phase: 1}
	m.tt = ui.NewTesterWith(func() {
		design.SetMotionInstant(true)
		thFn := func() *ui.Theme {
			base := studioTheme()
			cp := *base
			cp.Dark = m.darkSig.Get()
			return &cp
		}
		ui.Themed(thFn).Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			design.OverlayHost()
			s := m.s
			ui.DynamicOn(s.revSig().Get, func(uint64) {
				s.flushToasts()
				studioToasts()
				// Exercise countdown ring directly with persistent state across theme rebuilds.
				studioCountdownRing(toastRenderData{ID: "cd-prop", Kind: toastKindAction, Phase: 1, Duration: 6 * time.Second}, func() bool { return false }, true, m.cd)
				ui.Column().Style(
					style.Width(style.Fill), style.Height(style.Fill),
					style.Align(style.Center), style.Justify(style.Start),
					style.Padding(12, 0, 0, 0),
				).Children(func() {
					ui.Button("UnderBtn").Style(style.Width(220), style.Height(36)).OnClick(func() {
						m.underClicks++
					})
				})
			})
		})
	}, 900, 300, ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	m.tt.Frame()
}

func (m *toastPassthroughMachine) EnqueuePassive(rt *rapid.T) {
	title := rapid.SampledFrom([]string{"Workspace synced", "Catalog refreshed", "Copied endpoint"}).Draw(rt, "passiveTitle")
	m.s.enqueueStatusToast(title)
	m.s.notify()
	m.tt.Frame()
	m.interactive = false
}

func (m *toastPassthroughMachine) EnqueueInteractive(rt *rapid.T) {
	title := rapid.SampledFrom([]string{"Preset deleted", "Engine removed"}).Draw(rt, "actTitle")
	m.s.enqueueActionToast("act-prop", title, "UndoAction", "Restored", 6*time.Second, func() {
		m.actionHits++
	})
	m.s.notify()
	m.tt.Frame()
	m.interactive = true
}

func (m *toastPassthroughMachine) ClickUnderlying(rt *rapid.T) {
	if m.interactive {
		return
	}
	before := m.underClicks
	r, ok := m.tt.Find("UnderBtn")
	if !ok {
		rt.Fatal("missing UnderBtn")
	}
	m.tt.ClickAt(r.Center())
	m.tt.Frame()
	if m.underClicks != before+1 {
		rt.Fatalf("passive toast blocked underlying click: clicks %d -> %d", before, m.underClicks)
	}
}

func (m *toastPassthroughMachine) ClickActionOrDismiss(rt *rapid.T) {
	if !m.interactive {
		return
	}
	useClose := rapid.Bool().Draw(rt, "useClose")
	if useClose {
		closeLbl := l10n.TR("common.toast.dismiss")
		if r, ok := m.tt.Find(closeLbl); ok {
			m.tt.ClickAt(r.Center())
			m.tt.Frame()
			m.interactive = false
		}
		return
	}
	before := m.actionHits
	r, ok := m.tt.Find("UndoAction")
	if !ok {
		rt.Fatalf("interactive action button missing from toast, texts=%v", m.tt.Texts())
	}
	m.tt.ClickAt(r.Center())
	m.tt.Frame()
	if m.actionHits != before+1 {
		rt.Fatalf("interactive toast action click ignored: hits %d -> %d", before, m.actionHits)
	}
	// After action transitions to passive restored status, interactive is false.
	m.interactive = false
}

func (m *toastPassthroughMachine) ToggleThemeAndTick(rt *rapid.T) {
	stepMs := rapid.IntRange(100, 900).Draw(rt, "stepMs")
	m.tt.Advance(time.Duration(stepMs) * time.Millisecond)
	m.darkSig.Set(!m.darkSig.Peek())
	m.s.notify()
	m.tt.Frame()
	if m.cd.elapsed < m.prevElapsed {
		rt.Fatalf("theme toggle reset countdown elapsed: %v -> %v", m.prevElapsed, m.cd.elapsed)
	}
	m.prevElapsed = m.cd.elapsed
}

func (m *toastPassthroughMachine) Check(rt *rapid.T) {
	if m.cd.elapsed < m.prevElapsed {
		rt.Fatalf("countdown elapsed regressed: %v -> %v", m.prevElapsed, m.cd.elapsed)
	}
}

func TestPropToastPassthroughHitTestingAndCountdownPreservation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := &toastPassthroughMachine{}
		m.init(rt)
		defer m.tt.Close()
		rt.Repeat(rapid.StateMachineActions(m))
	})
}

// INF-SUI1-dbe248e2-33: notification stack transparent regions pass clicks through while cards & Clear All capture clicks.
func TestPropNotificationStackTransparentRegionPassthrough(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		count := rapid.IntRange(0, 4).Draw(rt, "notifCount")
		expanded := rapid.Bool().Draw(rt, "expanded")
		winW := rapid.IntRange(900, 1280).Draw(rt, "winW")
		winH := rapid.IntRange(700, 900).Draw(rt, "winH")

		s := readyState("overview")
		for i := range count {
			s.pushNotification(studioNotification{
				Title:            fmt.Sprintf("Notice %d", i+1),
				Body:             "Details",
				Kind:             design.StateInfo,
				AutoDismissAfter: 10 * time.Minute,
			})
		}
		if expanded && count >= 2 {
			s.notifications().tappedExpanded = true
			s.notifications().engagedInExpanded = true
		}

		underClicks := 0
		tt := renderThemed(func() {
			ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
				// Full-bleed underlying hit button covering entire viewport.
				ui.ButtonBase().Key("under-canvas").Style(style.Width(style.Fill), style.Height(style.Fill)).
					Role(ui.RoleButton).Label("UnderCanvas").OnClick(func() { underClicks++ })
			})
			s.studioNotifications()
		}, winW, winH)
		defer tt.Close()
		settleFrames(tt)

		var firstCard *ui.AccessInfo
		for _, node := range tt.AccessAll() {
			if node.Role == ui.RoleStatus && node.Bounds.W > 0 && node.Bounds.H > 0 {
				cp := node
				firstCard = &cp
				break
			}
		}

		// 1. Clicking inside a visible notification card must be captured and NEVER activate UnderCanvas.
		if firstCard != nil {
			before := underClicks
			tt.ClickAt(firstCard.Bounds.Center())
			tt.Frame()
			if underClicks != before {
				rt.Fatalf("click on notification card %q (bounds=%+v, count=%d, expanded=%v) leaked to underlying button",
					firstCard.Name, firstCard.Bounds, count, expanded)
			}
		}

		// 2. When expanded with >= 2 notifications, transparent area left of Clear All passes through.
		if expanded && count >= 2 {
			clearBtn, ok := tt.Find(l10n.TR("notif.clear_all"))
			if !ok {
				rt.Fatalf("expanded stack missing clear_all button")
			}
			if firstCard != nil && clearBtn.X > firstCard.Bounds.X+16 {
				before := underClicks
				tt.ClickAt(ui.Point{X: firstCard.Bounds.X + 8, Y: clearBtn.Y + clearBtn.H/2})
				tt.Frame()
				if underClicks != before+1 {
					rt.Fatalf("transparent area left of Clear All swallowed click")
				}
			}
		}

		// 3. Sample transparent regions below the stack -> must pass through to UnderCanvas while notifications are live.
		transparentPts := []ui.Point{
			{X: 40, Y: float32(winH) - 40},
			{X: float32(winW) - 60, Y: float32(winH) - 40},
		}
		for _, pt := range transparentPts {
			before := underClicks
			tt.ClickAt(pt)
			tt.Frame()
			if underClicks != before+1 {
				rt.Fatalf("transparent point %v swallowed click (count=%d expanded=%v)", pt, count, expanded)
			}
		}

		// 4. Clicking Clear All button captures the click and clears notifications.
		if expanded && count >= 2 {
			s.notifications().tappedExpanded = true
			s.notifications().engagedInExpanded = true
			s.notify()
			settleFrames(tt)
			clearBtn, ok := tt.Find(l10n.TR("notif.clear_all"))
			if !ok {
				rt.Fatalf("re-expanded stack missing clear_all button")
			}
			before := underClicks
			tt.ClickAt(clearBtn.Center())
			tt.Frame()
			if underClicks != before {
				rt.Fatalf("click on Clear All leaked to underlying button")
			}
			if len(s.notifications().screenItems()) != 0 {
				rt.Fatalf("clicking Clear All did not clear notifications")
			}
		}
	})
}

// INF-SUI1-84d0396c-94: notification overlay anchors absolutely at top-right regardless of sibling overlays.
func TestPropNotificationOverlayAbsoluteTopRightViewportAnchoring(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		winW := rapid.IntRange(640, 1440).Draw(rt, "winW")
		winH := rapid.IntRange(480, 960).Draw(rt, "winH")
		nNotifs := rapid.IntRange(1, 3).Draw(rt, "nNotifs")
		withSibling := rapid.Bool().Draw(rt, "withSibling")

		var headerH float32
		renderAndFindCard := func(sibling bool) ui.Rect {
			s := readyState("overview")
			for i := range nNotifs {
				s.pushNotification(studioNotification{Title: fmt.Sprintf("Alert %d", i+1), Kind: design.StateWarning})
			}
			tt := renderThemed(func() {
				headerH = sidebar.HeaderHeight()
				ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill))
				if sibling {
					ui.Overlay(func() {
						ui.Box().Style(style.Width(300), style.Height(200)).PassThrough(true)
					})
				}
				s.studioNotifications()
			}, winW, winH)
			defer tt.Close()
			settleFrames(tt)
			for _, n := range tt.AccessAll() {
				if n.Role == ui.RoleStatus && n.Bounds.W > 0 && n.Bounds.H > 0 {
					return n.Bounds
				}
			}
			rt.Fatalf("missing visible notification status card for %dx%d", winW, winH)
			return ui.Rect{}
		}

		baseRect := renderAndFindCard(false)
		if baseRect.X < 0 || baseRect.Y < headerH-1 || baseRect.X+baseRect.W > float32(winW)+1 || baseRect.Y+baseRect.H > float32(winH)+1 {
			rt.Fatalf("card %+v outside viewport [0..%d]x[%.0f..%d]", baseRect, winW, headerH, winH)
		}
		// Anchored near right edge (within padding + small tolerance).
		if float32(winW)-(baseRect.X+baseRect.W) > 64 {
			rt.Fatalf("card %+v not anchored near right edge of %d", baseRect, winW)
		}
		if withSibling {
			sibRect := renderAndFindCard(true)
			if math.Abs(float64(sibRect.X-baseRect.X)) > 1 || math.Abs(float64(sibRect.Y-baseRect.Y)) > 1 {
				rt.Fatalf("sibling ui.Overlay shifted notification card: base=%+v sibling=%+v", baseRect, sibRect)
			}
		}
	})
}

// INF-SUI1-d28b9f5d-27: horizontalFadeMaskClearRight stop monotonicity, right lane opacity, and ScrollbarStyleFor geometry.
func TestPropHorizontalFadeMaskStopMonotonicityAndRightLaneOpacity(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		canLeft := rapid.Bool().Draw(rt, "canLeft")
		canRight := rapid.Bool().Draw(rt, "canRight")
		fadeFrac := float32(rapid.Float64Range(-1.0, 2.0).Draw(rt, "fadeFrac"))
		rightClearFrac := float32(rapid.Float64Range(-1.0, 2.0).Draw(rt, "rightClearFrac"))

		grad, ok := horizontalFadeMaskClearRight(canLeft, canRight, fadeFrac, rightClearFrac)
		if ok != (canLeft || canRight) {
			rt.Fatalf("ok=%v want=%v", ok, canLeft || canRight)
		}
		if ok {
			if len(grad.Stops) < 2 {
				rt.Fatalf("expected >= 2 gradient stops, got %d", len(grad.Stops))
			}
			for i, st := range grad.Stops {
				if st.At < 0 || st.At > 1 || math.IsNaN(float64(st.At)) {
					rt.Fatalf("stop[%d].At=%v out of [0,1]", i, st.At)
				}
				if i > 0 && st.At < grad.Stops[i-1].At {
					rt.Fatalf("non-monotonic stops[%d]=%v < stops[%d]=%v (fade=%v rightClear=%v)",
						i, st.At, i-1, grad.Stops[i-1].At, fadeFrac, rightClearFrac)
				}
			}
			if rightClearFrac > 0 {
				last := grad.Stops[len(grad.Stops)-1]
				if last.At != 1 || last.Color.A != 255 {
					rt.Fatalf("rightmost stop must be opaque at At=1 when rightClearFrac=%v, got %+v", rightClearFrac, last)
				}
			}
		}

		// ScrollbarStyleFor geometry and alpha contrast invariants.
		r := uint8(rapid.IntRange(0, 255).Draw(rt, "r"))
		g := uint8(rapid.IntRange(0, 255).Draw(rt, "g"))
		b := uint8(rapid.IntRange(0, 255).Draw(rt, "b"))
		dark := rapid.Bool().Draw(rt, "dark")
		hc := rapid.Bool().Draw(rt, "highContrast")
		sb := design.ScrollbarStyleFor(style.RGB(r, g, b), dark, hc)
		if sb.ThumbWidth+2 > sb.TrackWidth {
			rt.Fatalf("ThumbWidth(%v)+2 > TrackWidth(%v)", sb.ThumbWidth, sb.TrackWidth)
		}
		if sb.TrackWidth+2 > design.ScrollbarGutter {
			rt.Fatalf("TrackWidth(%v)+2 > ScrollbarGutter(%v)", sb.TrackWidth, design.ScrollbarGutter)
		}
		if !(sb.Thumb.A < sb.Hover.A && sb.Hover.A < sb.Active.A) {
			rt.Fatalf("scrollbar alpha progression invalid: thumb=%d hover=%d active=%d", sb.Thumb.A, sb.Hover.A, sb.Active.A)
		}
	})
}
