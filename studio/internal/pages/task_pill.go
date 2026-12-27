package pages

import (
	"cmp"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type globalActiveTask struct {
	Kind     string
	Title    string
	Detail   string
	Fraction float32
	OnClick  func()
}

func globalTaskKindMeta(kind string) (label string, icon func() *ui.SVG, pattern dots.PatternName) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "benchmark":
		return tr("common.task_pill.kind.benchmark"), remixicon.Play, dots.PatternPulse
	case "sweep":
		return tr("common.task_pill.kind.sweep"), remixicon.SlidersHorizontal, dots.PatternOrbit
	case "download":
		return tr("common.task_pill.kind.download"), remixicon.Download, dots.PatternScan
	default:
		return tr("common.task_pill.kind.default"), remixicon.Activity, dots.PatternPulse
	}
}

func renderGlobalTaskMicroProgress(fraction float32, barColor, trackColor style.Color) {
	clamped := fraction
	if math.IsNaN(float64(clamped)) || math.IsInf(float64(clamped), 0) || clamped > 1 {
		clamped = -1
	}
	ui.Box().Style(wFill, style.Height(3), noShrink).Role(ui.RoleNone).Draw(func(p *ui.Painter, r ui.Rect) {
		if r.W <= 0 || r.H <= 0 {
			return
		}
		rad := min(float32(1.5), r.H/2)
		p.Fill(r, trackColor, rad)
		if clamped < 0 {
			phase := 0.25
			if !p.ReduceMotion() && !design.MotionInstant() {
				p.RepaintNext()
				phase = float64(p.Now().UnixMilli()%1400) / 1400
			}
			w := max(r.H*2, r.W*0.34)
			x := r.X + (r.W-w)*float32((1-math.Cos(phase*2*math.Pi))/2)
			p.Clip(r, rad, func() { p.Fill(ui.Rect{X: x, Y: r.Y, W: w, H: r.H}, barColor, rad) })
			return
		}
		if clamped > 0 {
			w := min(r.W, max(r.H, r.W*clamped))
			p.Fill(ui.Rect{X: r.X, Y: r.Y, W: w, H: r.H}, barColor, rad)
		}
	})
}

func renderGlobalActiveTaskPill(task globalActiveTask) {
	t := design.TokensOf()
	dark, hc := ui.Current().Theme().Dark, currentPreferences().HighContrast
	kindLabel, _, dotPattern := globalTaskKindMeta(task.Kind)
	title := cmp.Or(strings.TrimSpace(task.Title), kindLabel)
	detail := strings.TrimSpace(task.Detail)

	accentFg := t.Color.AccentFg
	hoverBg := pick(hc, t.Color.SurfaceHover, t.Color.Surface.Mix(t.Color.Canvas, pick(dark, float32(0.45), float32(0.5))))
	pressedBg := pick(hc, t.Color.SurfacePressed, t.Color.Surface.Mix(t.Color.Canvas, pick(dark, float32(0.3), float32(0.25))))
	hairline := pick(hc, t.Color.BorderDefault, t.Color.BorderSubtle)

	ariaLabel := joinNonEmptyParts(kindLabel, title, detail)
	tipText := joinNonEmptyParts(title, detail)
	if hint := tr("common.task_pill.open_hint"); task.OnClick != nil && hint != "" {
		tipText = pick(tipText != "", tipText+"\n"+hint, hint)
	}

	ui.Column().Key("sidebar-active-task-wrap").Style(
		fillMin0,
		style.PaddingStart(sidebar.SidebarOuterPad),
		style.PaddingEnd(sidebar.SidebarOuterPad),
		collapseTransition(),
	).Children(func() {
		ui.Box().Style(wFill, style.Height(1), style.Background(hairline))
		btn := ui.ButtonBase().Key("sidebar-active-task-pill-"+cmp.Or(strings.TrimSpace(task.Kind), "active")).
			Role(ui.RoleButton).Focusable().FocusRing(true).FocusRingOffset(-2).
			Label(ariaLabel).
			Style(
				fillMin0,
				style.Direction(style.Vertical),
				style.Gap(t.Space.Rel.Atomic),
				style.Padding(t.Space.Inset.NestedY, t.Space.Inset.MicroX),
				style.Radius(t.Radius.None),
				style.Background(style.Transparent),
				style.Hover(style.Background(hoverBg)),
				style.Pressed(style.Background(pressedBg)),
				style.Cursor(style.CursorPointer),
				design.ButtonTransition(false),
			)
		guardElementPress(btn)
		emitIf(task.OnClick != nil, func() { btn.OnClick(task.OnClick) })
		btn.Children(func() {
			rowOf(t.Space.Rel.Atomic, func() {
				centeredSlot(12, 12, func() {
					design.DotLoader(dotPattern, 11, accentFg, "")
				})
				txtOf(title, t.Type.Caption, t.Color.FgPrimary, style.FontWeight(600), growMin0, style.SingleLine(true))
				svgGlyph(remixicon.ChevronRight, 12, accentFg)
			}, fillMin0)
			emitIf(detail != "", func() {
				txtOf(detail, t.Type.ShellDetail, accentFg, style.FontWeight(500), tnumSingle, style.MinWidth(0))
			})
			renderGlobalTaskMicroProgress(task.Fraction, accentFg, t.Color.BorderSubtle)
		})
		design.Tooltip(btn, tipText)
		ui.Box().Style(wFill, style.Height(1), style.Background(hairline))
	})
}
