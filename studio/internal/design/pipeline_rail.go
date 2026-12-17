package design

import (
	"fmt"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type WorkflowStepItem struct {
	Label   string
	Summary string
}

type WorkflowProgressInfo struct {
	Active       bool
	Static       bool
	Value        float64
	PercentLabel string
	AriaLabel    string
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

type pipelineAnimState struct {
	initialized bool
	lastN       int
	weights     []float32
	fillValue   float32
	pointerX    float32
	hasPointer  bool
	lastAt      time.Time
}

func PipelineTargetWeights(n, current int) []float32 {
	weights := make([]float32, n)
	for i := range n {
		if i == current {
			weights[i] = 2.6
		} else {
			weights[i] = 1.0
		}
	}
	return weights
}

func PipelineStepScale(failed bool) StateColorScale {
	if failed {
		return TokensOf().Color.Danger
	}
	return TokensOf().Color.Active
}

type pipelineAnimKey string

func pipelineBodyTransition() s.Attr {
	if !MotionAnimated() {
		return s.Attr{}
	}
	k := MotionAccordion
	tk := k.Tokens()
	return ui.Animate(&ui.Transition{
		Animation: k.Curve(tk.Duration, MotionEaseOut),
		Height:    true,
		Position:  true,
	})
}

func renderDefaultStepBadge(label string, kind StateKind) {
	c := ui.Current()
	t := TokensOf()
	scale := StateScale(kind)
	bg, border := scale.SubtleBg, s.Transparent
	if ui.Untrack(c.Preferences).HighContrast {
		bg, border = t.Color.Surface, scale.Border
	}
	el := ui.Box().Style(
		s.NoShrink(true),
		s.AlignSelf(s.Start),
		s.Align(s.Center),
		s.Justify(s.Center),
		s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX),
		s.Radius(t.Radius.Full),
		s.Background(bg),
		s.BorderWidth(1),
		s.BorderColor(border),
	).Label(label)
	el.Children(func() {
		ui.Text(label).Style(s.FontSize(ui.Untrack(c.Theme).Rem(.86)), s.FontFeatures("tnum"), s.TextColor(scale.Fg), s.SingleLine(true))
	})
}

func PipelineCard(spec PipelineCardOptions) {
	t := TokensOf()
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
		ApplyMaterial(
			ui.Column().Key("pipeline-card-"+spec.Key).Style(
				s.Width(s.Fill),
				s.MinWidth(0),
				s.Gap(t.Space.Rel.Group),
				s.Padding(t.Card.PaddingY, t.Card.PaddingX),
				SizeHeightTransition(),
			),
			MaterialCard,
		).Children(func() {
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
						renderDefaultStepBadge(spec.StepCount, spec.StepKind)
					}
				})
			})
			CollapseReveal("pipeline-rail-wrap-"+spec.Key, len(spec.Steps) > 0, 0, func() {
				PipelineRail(spec)
			})
			CollapseReveal("pipeline-subheader-wrap-"+spec.Key, spec.SubHeader != nil, 0, func() {
				InsetWell(ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Section), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))).Children(spec.SubHeader)
			})
			if spec.Body != nil {
				embedBar := !spec.Progress.Active || len(spec.Steps) == 0
				ui.Column().Key("pipeline-body-"+spec.Key).Style(
					s.Width(s.Fill),
					s.MinWidth(0),
					s.Gap(t.Space.Rel.Group),
					pipelineBodyTransition(),
				).Children(func() {
					spec.Body(embedBar)
				})
			}
		})
	})
}

func StaticStatusDot(color s.Color) {
	ui.Box().Style(s.Width(6), s.Height(6), s.NoShrink(true), s.Radius(TokensOf().Radius.Full), s.Background(color))
}

type pipelineRailRender struct {
	spec          PipelineCardOptions
	t             Tokens
	activeScale   StateColorScale
	targetWeights []float32
	anim          *pipelineAnimState
	weightAnims   []*ui.Animated
	reduced       bool
	dark          bool
	highContrast  bool
}

func (r *pipelineRailRender) weightAt(i int) float32 {
	if i < len(r.weightAnims) && r.weightAnims[i] != nil {
		if w := r.weightAnims[i].Peek(); w > 0 {
			return w
		}
	}
	if i < len(r.anim.weights) && r.anim.weights[i] > 0 {
		return r.anim.weights[i]
	}
	if i < len(r.targetWeights) && r.targetWeights[i] > 0 {
		return r.targetWeights[i]
	}
	return 1
}

func PipelineRail(spec PipelineCardOptions) {
	c := ui.Current()
	n := len(spec.Steps)
	if n == 0 {
		return
	}
	t := TokensOf()
	targetWeights := PipelineTargetWeights(n, spec.Current)
	reduced := !MotionAnimated()
	hostKey := spec.Key
	if hostKey == "" {
		hostKey = spec.RowLabel
	}
	host := ui.Column().Key("pipeline-rail-"+hostKey).Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Atomic)).Label(spec.RowLabel)
	anim, weightAnims := syncPipelineAnimState(hostKey, n, targetWeights, spec.Progress.Value, reduced)
	r := &pipelineRailRender{
		spec:          spec,
		t:             t,
		activeScale:   PipelineStepScale(spec.Failed),
		targetWeights: targetWeights,
		anim:          anim,
		weightAnims:   weightAnims,
		reduced:       reduced,
		dark:          ui.Untrack(c.Theme).Dark,
		highContrast:  ui.Untrack(c.Preferences).HighContrast,
	}
	host.Children(func() {
		r.renderStepsRow(host)
		rail := r.buildRailBox().Draw(r.paintRail)
		ui.Effect(func() {
			for i, wa := range r.weightAnims {
				r.anim.weights[i] = wa.Get()
			}
			rail.Repaint()
		})
	})
}

func syncPipelineAnimState(hostKey string, n int, targetWeights []float32, progressValue float64, reduced bool) (*pipelineAnimState, []*ui.Animated) {
	var anim *pipelineAnimState
	if hostKey != "" {
		anim = windowState(pipelineAnimKey(hostKey), func() pipelineAnimState {
			return pipelineAnimState{
				initialized: false,
				lastN:       n,
				weights:     append([]float32(nil), targetWeights...),
				fillValue:   float32(max(0, min(1, progressValue))),
			}
		})
	}
	if anim == nil {
		anim = &pipelineAnimState{
			initialized: false,
			lastN:       n,
			weights:     append([]float32(nil), targetWeights...),
			fillValue:   float32(max(0, min(1, progressValue))),
		}
	}
	reset := !anim.initialized || anim.lastN != n || len(anim.weights) != n
	if reset {
		anim.initialized = true
		anim.lastN = n
		anim.weights = append([]float32(nil), targetWeights...)
		anim.fillValue = float32(max(0, min(1, progressValue)))
		anim.hasPointer = false
	}
	k := MotionAccordion
	weightAnim := k.Curve(k.Tokens().Duration, MotionEaseOut)
	weightAnims := make([]*ui.Animated, n)
	for i := range n {
		start := anim.weights[i]
		if reset || reduced || start <= 0 {
			start = targetWeights[i]
			anim.weights[i] = start
		}
		wa := ui.NewAnimated(start, weightAnim)
		if !reset && !reduced && start != targetWeights[i] {
			wa.Animate(targetWeights[i], weightAnim)
		}
		weightAnims[i] = wa
	}
	return anim, weightAnims
}

func (r *pipelineRailRender) renderStepsRow(host ui.Element) {
	n := len(r.spec.Steps)
	hostW := ContainerWidth(host, 0)
	// Give way on narrow containers: fold inactive step labels to compact icons
	// (preserving full label + summary in tooltip & accessible name) before cutting text.
	compactSteps := hostW > 0 && hostW/float32(max(1, n)+2) < 88*FontScaleFactor()
	pctMinW := TabularSampleWidth("100%", r.t.Type.Caption, 700)
	totalW := float32(0)
	for i := range n {
		totalW += r.weightAt(i)
	}
	availRowW := max(float32(0), hostW-r.t.Space.Rel.Atomic*float32(max(0, n-1)))
	TooltipGroup(ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(r.t.Space.Rel.Atomic)), func() {
		for i, st := range r.spec.Steps {
			r.renderStepItem(i, st, compactSteps, pctMinW, availRowW, totalW)
		}
	})
}

func (r *pipelineRailRender) renderStepItem(i int, st WorkflowStepItem, compactSteps bool, pctMinW, availRowW, totalW float32) {
	w := r.weightAt(i)
	stepAvail := float32(0)
	if totalW > 0 && availRowW > 0 {
		stepAvail = availRowW * (w / totalW)
	}
	tipText := st.Label
	if st.Summary != "" && st.Summary != st.Label {
		tipText = st.Label + " · " + st.Summary
	}
	stepRow := ui.Row().Key(fmt.Sprintf("pipe-step-%d", i)).Style(
		s.Grow(r.weightAnims[i].Get),
		s.MinWidth(0),
		s.Align(s.Center),
		s.Gap(r.t.Space.Rel.Atomic),
	).Label(tipText)
	var labelEl ui.Element
	stepRow.Children(func() {
		r.renderStepIcon(i)
		labelEl = r.renderStepLabel(i, st, compactSteps, pctMinW, stepAvail)
	})
	r.attachStepTooltip(stepRow, labelEl, i, st.Label, tipText, compactSteps)
}

func (r *pipelineRailRender) renderStepIcon(i int) {
	ui.Box().Style(s.Width(12), s.Height(12), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
		switch {
		case i < r.spec.Current:
			Icon(remixicon.Check).Style(s.Width(12), s.Height(12), s.TextColor(r.t.Color.Success.Fg))
		case i == r.spec.Current:
			if r.spec.Progress.Active && !r.spec.Progress.Static && !r.spec.Failed {
				DotLoader(dots.PatternPulse, 12, r.activeScale.Solid, "")
			} else {
				StaticStatusDot(r.activeScale.Solid)
			}
		default:
			ui.Text(fmt.Sprintf("%d", i+1)).Style(s.FontSize(r.t.Type.ShellDetail), s.FontFeatures("tnum"), s.TextColor(r.t.Color.FgTertiary), s.SingleLine(true))
		}
	})
}

func (r *pipelineRailRender) renderStepLabel(i int, st WorkflowStepItem, compactSteps bool, pctMinW, stepAvail float32) ui.Element {
	showPct := i == r.spec.Current && (r.spec.Progress.Active || r.spec.Progress.PercentLabel != "")
	maxLabelW := max(float32(0), stepAvail-16-pick(showPct, pctMinW+4, float32(0)))
	labelMinW := min(BoldStableWidth(st.Label, r.t.Type.Caption), maxLabelW)
	renderLabelBox := func(build func() ui.Element) ui.Element {
		var el ui.Element
		box := ui.Box().Key(fmt.Sprintf("pipe-lbl-%d", i)).Style(
			s.MinWidth(labelMinW),
			s.MaxWidth(s.Percent(100)),
			SiblingPositionTransition(),
		)
		box.Children(func() { el = build() })
		return el
	}
	switch {
	case i < r.spec.Current:
		if compactSteps {
			return ui.Element{}
		}
		return renderLabelBox(func() ui.Element {
			return ui.Text(st.Label).Style(s.FontSize(r.t.Type.Caption), s.TextColor(r.t.Color.FgSecondary), s.MinWidth(0), s.SingleLine(true))
		})
	case i == r.spec.Current:
		labelEl := renderLabelBox(func() ui.Element {
			return ui.Text(st.Label).Style(s.FontWeight(s.Bold), s.FontSize(r.t.Type.Caption), s.TextColor(r.activeScale.Fg), s.MinWidth(0), s.SingleLine(true))
		})
		if showPct {
			ui.Row().Key("pipe-pct").Style(s.MinWidth(pctMinW), s.Justify(s.End), s.NoShrink(true), CollapseTransition()).Children(func() {
				if r.spec.Progress.PercentLabel != "" {
					ui.Text(r.spec.Progress.PercentLabel).Style(s.FontWeight(s.Bold), s.FontSize(r.t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(r.activeScale.Fg), s.SingleLine(true))
				}
			})
		}
		return labelEl
	default:
		if compactSteps {
			return ui.Element{}
		}
		return renderLabelBox(func() ui.Element {
			return ui.Text(st.Label).Style(s.FontSize(r.t.Type.Caption), s.TextColor(r.t.Color.FgTertiary), s.MinWidth(0), s.SingleLine(true))
		})
	}
}

func (r *pipelineRailRender) attachStepTooltip(stepRow, labelEl ui.Element, i int, label, tipText string, compactSteps bool) {
	if compactSteps && i != r.spec.Current {
		stepRow.Focusable()
		Tooltip(stepRow, tipText)
		return
	}
	if !labelEl.Valid() {
		return
	}
	weight := 400
	if i == r.spec.Current {
		weight = 700
	}
	TooltipIfTruncatedStyled(labelEl, label, tipText, TooltipStyleOptions{
		FontSize:   r.t.Type.Caption,
		FontWeight: weight,
		AlignStart: true,
		ShowArrow:  true,
	})
}

func (r *pipelineRailRender) buildRailBox() ui.Element {
	n := len(r.spec.Steps)
	barVal := float64(min(n, max(0, r.spec.Current))) / float64(max(1, n))
	barLabel := r.spec.RowLabel
	if r.spec.Progress.Active {
		barVal = r.spec.Progress.Value
		if r.spec.Progress.AriaLabel != "" {
			barLabel = r.spec.Progress.AriaLabel
		}
	}
	rail := ui.Box().Style(s.Width(s.Fill), s.Height(24))
	if r.spec.Progress.Active {
		rail.Role(ui.RoleProgress).Range(0, 1, barVal).Label(barLabel)
	}
	return rail
}
