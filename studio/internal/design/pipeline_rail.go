package design

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func PipelineStepScale(c *ui.Context, failed bool) StateColorScale {
	if failed {
		return TokensOf(c).Color.Danger
	}
	return TokensOf(c).Color.Active
}

func renderDefaultStepBadge(c *ui.Context, label string, kind StateKind) {
	t := TokensOf(c)
	scale := StateScale(c, kind)
	el := ui.Box(c).Shrink(0).AlignSelf(ui.Start).AlignItems(ui.Center).Justify(ui.Center).
		Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX).Radius(t.Radius.Full).Label(label)
	if c.Preferences().HighContrast {
		el.Background(t.Color.Surface).Border(1, scale.Border)
	} else {
		el.Background(scale.SubtleBg).Border(1, ui.Color{})
	}
	el.Children(func() {
		ui.Text(c, label).FontSize(c.Theme().Rem(.86)).FontFeatures("tnum").TextColor(scale.Fg).SingleLine()
	})
}

func PipelineCard(c *ui.Context, spec PipelineCardOptions) {
	t := TokensOf(c)
	outer := ui.Column(c)
	if spec.Key != "" {
		outer = ui.Column(c.Key(spec.Key))
	}
	outer.FillWidth().MinWidth(0).Gap(t.Space.Rel.Section).Children(func() {
		CollapseReveal(c, "pipeline-mode-wrap-"+spec.Key, spec.ModeSwitch != nil, 0, func() {
			if spec.ModeSwitch != nil {
				spec.ModeSwitch()
			}
		})
		ApplyMaterial(c, ui.Column(c.Key("pipeline-card-"+spec.Key)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Padding(t.Card.PaddingY, t.Card.PaddingX).Transition(SizeHeightTransition(c)), MaterialCard).Children(func() {
			if spec.Header != nil {
				spec.Header()
			}
			CollapseReveal(c, "pipeline-stepcount-"+spec.Key, spec.StepCount != "" && spec.Header == nil && len(spec.Steps) > 0, 0, func() {
				ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
					rowEl := ui.Text(c, spec.RowLabel).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary).Grow(1).MinWidth(0).SingleLine()
					TooltipIfTruncated(c, rowEl, spec.RowLabel, spec.RowLabel, t.Type.Caption, false)
					if spec.StepBadge != nil {
						spec.StepBadge()
					} else {
						renderDefaultStepBadge(c, spec.StepCount, spec.StepKind)
					}
				})
			})
			CollapseReveal(c, "pipeline-rail-wrap-"+spec.Key, len(spec.Steps) > 0, 0, func() {
				PipelineRail(c, spec)
			})
			CollapseReveal(c, "pipeline-subheader-wrap-"+spec.Key, spec.SubHeader != nil, 0, func() {
				InsetWell(c, ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Section).
					Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(spec.SubHeader)
			})
			if spec.Body != nil {
				embedBar := !spec.Progress.Active || len(spec.Steps) == 0
				bodyTr := SizeHeightTransition(c)
				if MotionAnimated(c) {
					bodyTr.Position = true
				}
				ui.Column(c.Key("pipeline-body-" + spec.Key)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Transition(bodyTr).Children(func() {
					spec.Body(embedBar)
				})
			}
		})
	})
}

func StaticStatusDot(c *ui.Context, color ui.Color) {
	ui.Box(c).Size(6, 6).Shrink(0).Radius(TokensOf(c).Radius.Full).Background(color)
}

type pipelineRailRender struct {
	c             *ui.Context
	spec          PipelineCardOptions
	t             Tokens
	activeScale   StateColorScale
	targetWeights []float32
	anim          *pipelineAnimState
	reduced       bool
	dark          bool
	highContrast  bool
}

func PipelineRail(c *ui.Context, spec PipelineCardOptions) {
	n := len(spec.Steps)
	if n == 0 {
		return
	}
	t := TokensOf(c)
	targetWeights := PipelineTargetWeights(n, spec.Current)
	reduced := !MotionAnimated(c)
	hostKey := spec.Key
	if hostKey == "" {
		hostKey = spec.RowLabel
	}
	host := ui.Column(c.Key("pipeline-rail-" + hostKey)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Atomic).Label(spec.RowLabel)
	anim := syncPipelineAnimState(c, host, n, targetWeights, spec.Progress.Value, reduced)
	r := &pipelineRailRender{
		c: c, spec: spec, t: t,
		activeScale:   PipelineStepScale(c, spec.Failed),
		targetWeights: targetWeights,
		anim:          anim,
		reduced:       reduced,
		dark:          c.Theme().Dark,
		highContrast:  c.Preferences().HighContrast,
	}
	host.Children(func() {
		r.renderStepsRow(host)
		r.buildRailBox().Draw(r.paintRail)
	})
}

func syncPipelineAnimState(c *ui.Context, host ui.Element, n int, targetWeights []float32, progressValue float64, reduced bool) *pipelineAnimState {
	anim := ui.Local(host, "anim", func() pipelineAnimState {
		return pipelineAnimState{
			initialized: false,
			lastN:       n,
			weights:     append([]float32(nil), targetWeights...),
			fillValue:   float32(max(0, min(1, progressValue))),
		}
	})
	reset := !anim.initialized || anim.lastN != n || len(anim.weights) != n
	if reset {
		anim.initialized = true
		anim.lastN = n
		anim.weights = append([]float32(nil), targetWeights...)
		anim.fillValue = float32(max(0, min(1, progressValue)))
		anim.hasPointer = false
	}
	k := MotionAccordion
	weightAnim := k.Curve(c, k.Tokens(c).Duration, MotionEaseOut)
	for i := range n {
		wKey := fmt.Sprintf("pipeline-w-%d", i)
		if reset || reduced {
			host.Jump(wKey, targetWeights[i])
			anim.weights[i] = targetWeights[i]
		} else {
			anim.weights[i] = host.AnimateTo(wKey, targetWeights[i], weightAnim)
		}
	}
	return anim
}

func (r *pipelineRailRender) renderStepsRow(host ui.Element) {
	n := len(r.spec.Steps)
	hostW := ContainerWidth(r.c, host, 0)
	// Give way on narrow containers: fold inactive step labels to compact icons
	// (preserving full label + summary in tooltip & accessible name) before cutting text.
	compactSteps := hostW > 0 && hostW/float32(max(1, n)+2) < 88*FontScaleFactor(r.c)
	pctMinW := TabularSampleWidth(r.c, "100%", r.t.Type.Caption, 700)
	totalW := float32(0)
	for i := range n {
		w := r.anim.weights[i]
		if w <= 0 {
			w = r.targetWeights[i]
		}
		totalW += w
	}
	availRowW := max(float32(0), hostW-r.t.Space.Rel.Atomic*float32(max(0, n-1)))
	TooltipGroup(r.c, ui.Row(r.c).FillWidth().AlignItems(ui.Center).Gap(r.t.Space.Rel.Atomic), func() {
		for i, st := range r.spec.Steps {
			r.renderStepItem(i, st, compactSteps, pctMinW, availRowW, totalW)
		}
	})
}

func (r *pipelineRailRender) renderStepItem(i int, st WorkflowStepItem, compactSteps bool, pctMinW, availRowW, totalW float32) {
	w := r.anim.weights[i]
	if w <= 0 {
		w = r.targetWeights[i]
	}
	stepAvail := float32(0)
	if totalW > 0 && availRowW > 0 {
		stepAvail = availRowW * (w / totalW)
	}
	tipText := st.Label
	if st.Summary != "" && st.Summary != st.Label {
		tipText = st.Label + " · " + st.Summary
	}
	stepRow := ui.Row(r.c.Key(fmt.Sprintf("pipe-step-%d", i))).Grow(w).MinWidth(0).AlignItems(ui.Center).Gap(r.t.Space.Rel.Atomic).Label(tipText)
	var labelEl ui.Element
	stepRow.Children(func() {
		r.renderStepIcon(i)
		labelEl = r.renderStepLabel(i, st, compactSteps, pctMinW, stepAvail)
	})
	r.attachStepTooltip(stepRow, labelEl, i, st.Label, tipText, compactSteps)
}

func (r *pipelineRailRender) renderStepIcon(i int) {
	ui.Box(r.c).Size(12, 12).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
		switch {
		case i < r.spec.Current:
			components.Icon(r.c, remixicon.Check).Size(12, 12).TextColor(r.t.Color.Success.Fg)
		case i == r.spec.Current:
			if r.spec.Progress.Active && !r.spec.Progress.Static && !r.spec.Failed {
				DotLoader(r.c, dots.PatternPulse, 12, r.activeScale.Solid, "")
			} else {
				StaticStatusDot(r.c, r.activeScale.Solid)
			}
		default:
			ui.Text(r.c, fmt.Sprintf("%d", i+1)).FontSize(r.t.Type.ShellDetail).FontFeatures("tnum").TextColor(r.t.Color.FgTertiary).SingleLine()
		}
	})
}

func (r *pipelineRailRender) renderStepLabel(i int, st WorkflowStepItem, compactSteps bool, pctMinW, stepAvail float32) ui.Element {
	showPct := i == r.spec.Current && (r.spec.Progress.Active || r.spec.Progress.PercentLabel != "")
	maxLabelW := max(float32(0), stepAvail-16-pick(showPct, pctMinW+4, float32(0)))
	labelMinW := min(BoldStableWidth(r.c, st.Label, r.t.Type.Caption), maxLabelW)
	renderLabelBox := func(build func() ui.Element) ui.Element {
		var el ui.Element
		box := ui.Box(r.c.Key(fmt.Sprintf("pipe-lbl-%d", i))).MinWidth(labelMinW).MaxWidthPercent(100).
			Transition(SiblingPositionTransition(r.c))
		box.Children(func() { el = build() })
		return el
	}
	switch {
	case i < r.spec.Current:
		if compactSteps {
			return ui.Element{}
		}
		return renderLabelBox(func() ui.Element {
			return ui.Text(r.c, st.Label).FontSize(r.t.Type.Caption).TextColor(r.t.Color.FgSecondary).MinWidth(0).SingleLine()
		})
	case i == r.spec.Current:
		labelEl := renderLabelBox(func() ui.Element {
			return ui.Text(r.c, st.Label).Bold().FontSize(r.t.Type.Caption).TextColor(r.activeScale.Fg).MinWidth(0).SingleLine()
		})
		if showPct {
			ui.Row(r.c.Key("pipe-pct")).MinWidth(pctMinW).Justify(ui.End).Shrink(0).
				Transition(CollapseTransition(r.c)).Children(func() {
				if r.spec.Progress.PercentLabel != "" {
					ui.Text(r.c, r.spec.Progress.PercentLabel).Bold().FontSize(r.t.Type.Caption).FontFeatures("tnum").TextColor(r.activeScale.Fg).SingleLine()
				}
			})
		}
		return labelEl
	default:
		if compactSteps {
			return ui.Element{}
		}
		return renderLabelBox(func() ui.Element {
			return ui.Text(r.c, st.Label).FontSize(r.t.Type.Caption).TextColor(r.t.Color.FgTertiary).MinWidth(0).SingleLine()
		})
	}
}

func (r *pipelineRailRender) attachStepTooltip(stepRow, labelEl ui.Element, i int, label, tipText string, compactSteps bool) {
	if compactSteps && i != r.spec.Current {
		stepRow.Focusable()
		Tooltip(r.c, stepRow, tipText)
		return
	}
	if !labelEl.Valid() {
		return
	}
	weight := 400
	if i == r.spec.Current {
		weight = 700
	}
	TooltipIfTruncatedStyled(r.c, labelEl, label, tipText, TooltipStyleOptions{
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
	rail := ui.Box(r.c).FillWidth().Height(24)
	if r.spec.Progress.Active {
		rail.Role(ui.RoleProgress).Range(0, 1, barVal).Label(barLabel)
	}
	return rail
}
