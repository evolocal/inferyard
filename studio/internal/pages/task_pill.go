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
	Kind     string // "benchmark" | "sweep" | "download"
	Title    string
	Detail   string  // e.g. "4/120 · ~6m left"
	Fraction float32 // 0..1, <0 for indeterminate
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
		rad := r.H / 2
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

// renderGlobalActiveTaskPill renders a compact, high-contrast active task pill designed to sit
// above sidebarAccountBar inside the 240px left sidebar across workspaces.
func renderGlobalActiveTaskPill(task globalActiveTask) {
	t := design.TokensOf()
	dark, hc := ui.Current().Theme().Dark, currentPreferences().HighContrast
	kindLabel, _, dotPattern := globalTaskKindMeta(task.Kind)
	title := cmp.Or(strings.TrimSpace(task.Title), kindLabel)
	detail := strings.TrimSpace(task.Detail)

	accentFg := t.Color.AccentFg
	restBg := pick(hc, t.Color.Surface, t.Color.Surface.Mix(t.Color.Accent, pick(dark, float32(0.11), float32(0.06))))
	hoverBg := pick(hc, t.Color.SurfaceHover, t.Color.Surface.Mix(t.Color.Accent, pick(dark, float32(0.18), float32(0.11))))
	pressedBg := pick(hc, t.Color.SurfacePressed, t.Color.Surface.Mix(t.Color.Accent, pick(dark, float32(0.24), float32(0.16))))
	restBdr := pick(hc, t.Color.Accent, t.Color.Accent.Alpha(pick(dark, float32(0.36), float32(0.24))))
	hoverBdr := pick(hc, t.Color.Accent, t.Color.Accent.Alpha(pick(dark, float32(0.55), float32(0.42))))

	ariaLabel := joinNonEmptyParts(kindLabel, title, detail)
	tipText := joinNonEmptyParts(title, detail)
	if hint := tr("common.task_pill.open_hint"); task.OnClick != nil && hint != "" {
		tipText = pick(tipText != "", tipText+"\n"+hint, hint)
	}

	ui.Box().Key("sidebar-active-task-wrap").Style(
		fillMin0,
		style.PaddingStart(sidebar.SidebarOuterPad),
		style.PaddingEnd(sidebar.SidebarOuterPad),
		collapseTransition(),
	).Children(func() {
		btn := ui.ButtonBase().Key("sidebar-active-task-pill-"+cmp.Or(strings.TrimSpace(task.Kind), "active")).
			Role(ui.RoleButton).Focusable().FocusRing(true).FocusRingOffset(-2).
			Label(ariaLabel).
			Style(
				fillMin0,
				style.Direction(style.Vertical),
				style.Gap(t.Space.Rel.Atomic),
				style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
				style.Radius(sidebar.InsetControlRadius),
				style.Background(restBg),
				border1(restBdr),
				style.Hover(style.Background(hoverBg), style.BorderColor(hoverBdr)),
				style.Pressed(style.Background(pressedBg), style.BorderColor(hoverBdr)),
				style.Cursor(style.CursorPointer),
				design.ButtonTransition(false),
			)
		emitIf(hc, func() { design.ApplyBorderOverlay(btn, 1.5, t.Color.Accent, sidebar.InsetControlRadius) })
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
	})
}
