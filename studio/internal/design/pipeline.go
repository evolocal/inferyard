package design

import (
	"fmt"
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type WorkflowStepItem struct{ Label, Summary string }

type WorkflowProgressInfo struct {
	Active, Static          bool
	Value                   float64
	PercentLabel, AriaLabel string
}

type PipelineCardOptions struct {
	Key        string
	ModeSwitch func()
	Header     func()
	Steps      []WorkflowStepItem
	Current    int
	Failed     bool
	RowLabel   string
	StepCount  string
	StepKind   StateKind
	StepBadge  func()
	Progress   WorkflowProgressInfo
	SubHeader  func()
	Body       func(embedBar bool)
}

type pipelineAnimKey string
type pipelineAnimState struct {
	initialized, hasPointer bool
	lastN                   int
	weights                 []float32
	fillValue, pointerX     float32
	lastAt                  time.Time
}

func StaticStatusDot(color s.Color) {
	ui.Box().Style(s.Width(6), s.Height(6), s.NoShrink(true), s.Radius(TokensOf().Radius.Full), s.Background(color))
}

func PipelineCard(spec PipelineCardOptions) {
	c, t := ui.Current(), TokensOf()
	outer := ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Section))
	if spec.Key != "" {
		outer.Key(spec.Key)
	}
	outer.Children(func() {
		CollapseReveal("pipeline-mode-wrap-"+spec.Key, spec.ModeSwitch != nil, 0, func() {
			if spec.ModeSwitch != nil {
				spec.ModeSwitch()
			}
		})
		ApplyMaterial(ui.Column().Key("pipeline-card-"+spec.Key).Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Group), s.Padding(t.Card.PaddingY, t.Card.PaddingX), SizeHeightTransition()), MaterialCard).Children(func() {
			if spec.Header != nil {
				spec.Header()
			}
			CollapseReveal("pipeline-stepcount-"+spec.Key, spec.StepCount != "" && spec.Header == nil && len(spec.Steps) > 0, 0, func() {
				ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
					rowEl := ui.Text(spec.RowLabel).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
					TooltipIfTruncated(rowEl, spec.RowLabel, spec.RowLabel, t.Type.Caption, false)
					if spec.StepBadge != nil {
						spec.StepBadge()
					} else {
						scale := StateScale(spec.StepKind)
						hc := ui.Untrack(c.Preferences).HighContrast
						ui.Box().Style(s.NoShrink(true), s.AlignSelf(s.Start), s.Align(s.Center), s.Justify(s.Center), s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), s.Radius(t.Radius.Full), s.Background(pick(hc, t.Color.Surface, scale.SubtleBg)), s.BorderWidth(1), s.BorderColor(pick(hc, scale.Border, s.Transparent))).Label(spec.StepCount).Children(func() {
							ui.Text(spec.StepCount).Style(s.FontSize(ui.Untrack(c.Theme).Rem(.86)), s.FontFeatures("tnum"), s.TextColor(scale.Fg), s.SingleLine(true))
						})
					}
				})
			})
			CollapseReveal("pipeline-rail-wrap-"+spec.Key, len(spec.Steps) > 0, 0, func() { renderPipelineRail(spec) })
			CollapseReveal("pipeline-subheader-wrap-"+spec.Key, spec.SubHeader != nil, 0, func() {
				InsetWell(ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Section), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(spec.SubHeader)
			})
			if spec.Body != nil {
				var bodyTr s.Attr
				if MotionAnimated() {
					k := MotionAccordion
					bodyTr = ui.Animate(&ui.Transition{Animation: k.Curve(k.Tokens().Duration, MotionEaseOut), Height: true, Position: true})
				}
				ui.Column().Key("pipeline-body-"+spec.Key).Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Group), bodyTr).Children(func() {
					spec.Body(!spec.Progress.Active || len(spec.Steps) == 0)
				})
			}
		})
	})
}

func renderPipelineRail(spec PipelineCardOptions) {
	c, t, n := ui.Current(), TokensOf(), len(spec.Steps)
	if n == 0 {
		return
	}
	targetW := make([]float32, n)
	for i := range n {
		targetW[i] = pick(i == spec.Current, float32(2.6), float32(1.0))
	}
	reduced, dark, highContrast := !MotionAnimated(), ui.Untrack(c.Theme).Dark, ui.Untrack(c.Preferences).HighContrast
	activeScale := pick(spec.Failed, t.Color.Danger, t.Color.Active)
	hostKey := pick(spec.Key != "", spec.Key, spec.RowLabel)
	host := ui.Column().Key("pipeline-rail-"+hostKey).Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Atomic)).Label(spec.RowLabel)

	var anim *pipelineAnimState
	if hostKey != "" {
		anim = windowState(pipelineAnimKey(hostKey), func() pipelineAnimState {
			return pipelineAnimState{lastN: n, weights: append([]float32(nil), targetW...), fillValue: float32(max(0, min(1, spec.Progress.Value)))}
		})
	}
	if anim == nil {
		anim = &pipelineAnimState{lastN: n, weights: append([]float32(nil), targetW...), fillValue: float32(max(0, min(1, spec.Progress.Value)))}
	}
	reset := !anim.initialized || anim.lastN != n || len(anim.weights) != n
	if reset {
		anim.initialized, anim.lastN, anim.weights, anim.fillValue, anim.hasPointer = true, n, append([]float32(nil), targetW...), float32(max(0, min(1, spec.Progress.Value))), false
	}
	k := MotionAccordion
	wAnim := k.Curve(k.Tokens().Duration, MotionEaseOut)
	weightAnims := make([]*ui.Animated, n)
	for i := range n {
		start := anim.weights[i]
		if reset || reduced || start <= 0 {
			start, anim.weights[i] = targetW[i], targetW[i]
		}
		wa := ui.NewAnimated(start, wAnim)
		if !reset && !reduced && start != targetW[i] {
			wa.Animate(targetW[i], wAnim)
		}
		weightAnims[i] = wa
	}
	weightAt := func(i int) float32 {
		if w := weightAnims[i].Peek(); w > 0 {
			return w
		}
		return targetW[i]
	}

	host.Children(func() {
		hostW := ContainerWidth(host, 0)
		compactSteps := hostW > 0 && hostW/float32(n+2) < 88*FontScaleFactor()
		pctMinW := measureTextWidth("100%", t.Type.Caption, 700, true)
		var totalW float32
		for i := range n {
			totalW += weightAt(i)
		}
		availRowW := max(float32(0), hostW-t.Space.Rel.Atomic*float32(max(0, n-1)))
		TooltipGroup(ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)), func() {
			for i, st := range spec.Steps {
				stepAvail := pick(totalW > 0 && availRowW > 0, availRowW*(weightAt(i)/max(float32(1), totalW)), float32(0))
				tipText := pick(st.Summary != "" && st.Summary != st.Label, st.Label+" · "+st.Summary, st.Label)
				stepRow := ui.Row().Key(fmt.Sprintf("pipe-step-%d", i)).Style(s.Grow(weightAnims[i].Get), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)).Label(tipText)
				var labelEl ui.Element
				stepRow.Children(func() {
					ui.Box().Style(s.Width(12), s.Height(12), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
						switch {
						case i < spec.Current:
							Icon(remixicon.Check).Style(s.Width(12), s.Height(12), s.TextColor(t.Color.Success.Fg))
						case i == spec.Current:
							if spec.Progress.Active && !spec.Progress.Static && !spec.Failed {
								DotLoader(dots.PatternPulse, 12, activeScale.Solid, "")
							} else {
								StaticStatusDot(activeScale.Solid)
							}
						default:
							ui.Text(fmt.Sprintf("%d", i+1)).Style(s.FontSize(t.Type.ShellDetail), s.FontFeatures("tnum"), s.TextColor(t.Color.FgTertiary), s.SingleLine(true))
						}
					})
					if !compactSteps || i == spec.Current {
						showPct := i == spec.Current && (spec.Progress.Active || spec.Progress.PercentLabel != "")
						maxLblW := max(float32(0), stepAvail-16-pick(showPct, pctMinW+4, float32(0)))
						lblMinW := min(measureTextWidth(st.Label, t.Type.Caption, 700, true), maxLblW)
						ui.Box().Key(fmt.Sprintf("pipe-lbl-%d", i)).Style(s.MinWidth(lblMinW), s.MaxWidth(s.Percent(100)), SiblingPositionTransition()).Children(func() {
							col := pick(i == spec.Current, activeScale.Fg, pick(i < spec.Current, t.Color.FgSecondary, t.Color.FgTertiary))
							attrs := []s.Attr{s.FontSize(t.Type.Caption), s.TextColor(col), s.MinWidth(0), s.SingleLine(true)}
							if i == spec.Current {
								attrs = append(attrs, s.FontWeight(s.Bold))
							}
							labelEl = ui.Text(st.Label).Style(attrs...)
						})
						if showPct {
							ui.Row().Key("pipe-pct").Style(s.MinWidth(pctMinW), s.Justify(s.End), s.NoShrink(true), CollapseTransition()).Children(func() {
								if spec.Progress.PercentLabel != "" {
									ui.Text(spec.Progress.PercentLabel).Style(s.FontWeight(s.Bold), s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(activeScale.Fg), s.SingleLine(true))
								}
							})
						}
					}
				})
				if compactSteps && i != spec.Current {
					stepRow.Focusable()
					Tooltip(stepRow, tipText)
				} else if labelEl.Valid() {
					TooltipIfTruncatedStyled(labelEl, st.Label, tipText, TooltipStyleOptions{FontSize: t.Type.Caption, FontWeight: pick(i == spec.Current, 700, 400), AlignStart: true, ShowArrow: true})
				}
			}
		})

		rail := ui.Box().Style(s.Width(s.Fill), s.Height(24))
		if spec.Progress.Active {
			rail.Role(ui.RoleProgress).Range(0, 1, spec.Progress.Value).Label(pick(spec.Progress.AriaLabel != "", spec.Progress.AriaLabel, spec.RowLabel))
		}
		rail.Draw(func(p *ui.Painter, rect ui.Rect) {
			if rect.W <= 0 || rect.H <= 0 {
				return
			}
			now := p.Now()
			dt := float32(0.016)
			if !anim.lastAt.IsZero() {
				if el := float32(now.Sub(anim.lastAt).Seconds()); el > 0 && el < 0.2 {
					dt = el
				}
			}
			anim.lastAt = now
			alpha := pick(reduced, float32(1), float32(1-math.Exp(float64(-12*dt))))
			stillMoving := false
			val := spec.Progress.Value
			if math.IsNaN(val) || math.IsInf(val, 0) || val > 1 {
				val = -1
			}
			if !spec.Progress.Active {
				anim.fillValue = 0
			} else if val >= 0 {
				if diff := float32(val) - anim.fillValue; absDiff(float32(val), anim.fillValue) > 0.002 {
					anim.fillValue += diff * alpha
					stillMoving = true
				} else {
					anim.fillValue = float32(val)
				}
			}
			insetRing := s.RGBA(255, 255, 255, pick(dark, float32(.12), float32(.18)))
			sheenCol := activeScale.Solid.Mix(s.RGB(255, 255, 255), pick(dark, float32(.20), float32(.26)))
			var tw float32
			for i := range n {
				tw += weightAt(i)
			}
			avail, x, ptrX := max(float32(0), rect.W-4*float32(n-1)), rect.X, float32(-1)
			const barH = float32(12)
			for i := range n {
				segW := avail * (weightAt(i) / tw)
				seg := ui.Rect{X: x, Y: rect.Y + 1, W: max(6, segW), H: barH}
				in := ui.Rect{X: seg.X + 1, Y: seg.Y + 1, W: max(0, seg.W-2), H: max(0, seg.H-2)}
				inR := in.H / 2
				switch {
				case i < spec.Current:
					p.Fill(seg, t.Color.Success.Solid, barH/2)
					if !highContrast {
						p.Border(in, insetRing, 1, inR)
					}
				case i == spec.Current:
					ptrX = seg.X + seg.W/2
					p.Fill(seg, pick(highContrast, activeScale.Solid, activeScale.Border), barH/2)
					p.Fill(in, t.Color.Sunken, inR)
					switch {
					case spec.Failed:
						p.Fill(in, t.Color.Danger.Solid, inR)
					case !spec.Progress.Active:
						p.Fill(in, activeScale.SubtleBg, inR)
						p.Fill(ui.Rect{X: in.X, Y: in.Y, W: max(in.H, min(in.W*0.26, 40)), H: in.H}, activeScale.Solid, inR)
					case val < 0:
						phase := 0.25
						if !reduced && !spec.Progress.Static {
							p.AnimationFrame()
							phase = float64(now.UnixMilli()%1400) / 1400
						}
						fw := in.W * 0.34
						fx := in.X + (in.W-fw)*float32((1-math.Cos(phase*2*math.Pi))/2)
						p.Clip(in, inR, func() { p.Fill(ui.Rect{X: fx, Y: in.Y, W: fw, H: in.H}, activeScale.Solid, inR) })
					case anim.fillValue > 0:
						fw := min(in.W, max(in.H, in.W*anim.fillValue))
						fr := ui.Rect{X: in.X, Y: in.Y, W: fw, H: in.H}
						p.Clip(in, inR, func() {
							p.Fill(fr, activeScale.Solid, inR)
							if !highContrast {
								p.Border(fr, insetRing, 1, inR)
							}
							if anim.fillValue < 0.995 && !reduced && !spec.Progress.Static && fw >= 24 {
								p.AnimationFrame()
								phase := float32(now.UnixMilli()%1800) / 1800
								bw := max(18, fw*0.35)
								p.Clip(fr, inR, func() { p.Fill(ui.Rect{X: in.X - bw + (fw+bw*2)*phase, Y: in.Y, W: bw, H: in.H}, sheenCol, inR) })
							}
						})
					}
				default:
					p.Fill(seg, pick(highContrast, t.Color.BorderDefault, t.Color.BorderSubtle), barH/2)
					p.Fill(in, t.Color.Sunken, inR)
				}
				x += segW + 4
			}
			lineY := rect.Y + rect.H - 1
			p.Fill(ui.Rect{X: rect.X, Y: lineY, W: rect.W, H: 1}, t.Color.BorderSubtle, 0)
			if ptrX >= 0 {
				if !anim.hasPointer || reduced {
					anim.pointerX, anim.hasPointer = ptrX, true
				} else if absDiff(ptrX, anim.pointerX) > 0.5 {
					anim.pointerX += (ptrX - anim.pointerX) * alpha
					stillMoving = true
				} else {
					anim.pointerX = ptrX
				}
				neckTop := rect.Y + 2 + barH
				p.Fill(ui.Rect{X: anim.pointerX - 1, Y: neckTop, W: 2, H: max(2, lineY-neckTop)}, activeScale.Solid.Alpha(.45), 1)
				footW := pick(highContrast, float32(36), float32(28))
				p.Fill(ui.Rect{X: anim.pointerX - footW/2, Y: lineY - 1, W: footW, H: 2.5}, activeScale.Solid, 1.25)
			}
			if stillMoving && !reduced {
				p.AnimationFrame()
			}
		})
		ui.Effect(func() {
			for i, wa := range weightAnims {
				anim.weights[i] = wa.Get()
			}
			rail.Repaint()
		})
	})
}
