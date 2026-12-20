package pages

import (
	"inferyard/studio/internal/design"
	"math"

	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type workspaceModeOption struct {
	id, label, aria string
	icon            func() *ui.SVG
	showDot         bool
	dotKind         design.StateKind
	dotPulse        bool
}

type workspaceModeItemStyle struct {
	minH, itemR float32
	inSettings  bool
}

func (s *viewState) workspaceModeOptions(activeWS string, inSettings bool) []workspaceModeOption {
	return []workspaceModeOption{
		{
			id: workspaceInference, label: tr("workspace.inference"), aria: tr("workspace.inference.aria"),
			icon: remixicon.Layers, showDot: (activeWS != workspaceInference || inSettings) && s.inferenceWorkspaceActive(),
			dotKind: design.StateSuccess, dotPulse: false,
		},
		{
			id: workspaceBenchmark, label: tr("workspace.benchmark"), aria: tr("workspace.benchmark.aria"),
			icon: remixicon.Gauge, showDot: (activeWS != workspaceBenchmark || inSettings) && s.benchmarkWorkspaceActive(),
			dotKind: design.StateActive, dotPulse: true,
		},
	}
}

func styleWorkspaceModeItem(item ui.Element, selected bool) mygostyle.Color {
	t := design.TokensOf()
	if selected {
		activeBorder := pick(currentPreferences().HighContrast, t.Color.Accent, t.Color.BorderSubtle)
		design.ApplyShadow(item.Style(mygostyle.Background(t.Color.Surface), mygostyle.BorderWidth(1), mygostyle.BorderColor(activeBorder)), t.Elevation.XS)
		return t.Color.FgPrimary
	}
	item.Group().Style(
		mygostyle.BorderWidth(1),
		mygostyle.BorderColor(mygostyle.Transparent),
		mygostyle.Hover(mygostyle.Background(t.Color.SurfaceHover)),
		mygostyle.Pressed(mygostyle.Background(t.Color.SurfacePressed)),
	)
	return t.Color.FgSecondary
}

func renderWorkspaceModeDot(mode workspaceModeOption) {
	if !mode.showDot {
		return
	}
	t := design.TokensOf()
	baseColor := design.TokensOf().State.ForKind(mode.dotKind)
	dot := ui.Box().Key("ws-dot-"+mode.id).Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Top(4), mygostyle.Right(4), mygostyle.Width(6), mygostyle.Height(6), mygostyle.NoShrink(true), mygostyle.Radius(t.Radius.Full)).PassThrough(true)
	if mode.dotPulse && design.MotionAnimated() {
		periodMs := max(int64(1), design.MotionDuration(design.StatusDotPulseDuration).Milliseconds())
		dot.Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 0 || r.H <= 0 {
				return
			}
			c := p.Theme().Resolve(baseColor)
			alpha := float32(1)
			if !p.ReduceMotion() && !design.MotionInstant() {
				p.RepaintNext()
				ms := p.Now().UnixMilli() % periodMs
				if ms < 0 {
					ms += periodMs
				}
				phase := float64(ms) / float64(periodMs)
				alpha = 0.5 + 0.5*float32((1-math.Cos(phase*2*math.Pi))/2)
			}
			p.Fill(r, c.Alpha(alpha), r.H/2)
		})
		return
	}
	dot.Style(mygostyle.Background(baseColor))
}

func workspaceModeTextThreshold() float32 {
	t := design.TokensOf()
	var maxLabelW float32
	for _, key := range []string{"workspace.inference", "workspace.benchmark"} {
		w := cachedMeasureTextWidth(tr(key), t.Type.Caption, 700, false)
		if w > maxLabelW {
			maxLabelW = w
		}
	}
	return float32(math.Ceil(float64(maxLabelW))) + 13 + t.Space.Rel.Atomic + t.Space.Inset.ControlY*2 + 2
}

func (s *viewState) renderWorkspaceModeItem(chosenSig *ui.Signal[string], initialWS string, mode workspaceModeOption, itemStyle workspaceModeItemStyle) {
	t := design.TokensOf()
	selected := !itemStyle.inSettings && initialWS == mode.id
	item := ui.RadioBase(chosenSig, mode.id).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.MinHeight(itemStyle.minH), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Padding(0, t.Space.Inset.ControlY), mygostyle.Radius(itemStyle.itemR)).Label(mode.aria)
	guardElementPress(item)
	fg := styleWorkspaceModeItem(item, selected)
	item.OnClick(func() {
		chosenSig.Set(mode.id)
		s.closeSidebarPopoversExcept(nil)
		s.switchWorkspace(mode.id)
		s.notify()
	})
	itemW := item.LayoutBounds().W
	if itemW <= 0 {
		sw := s.shellSidebarWidth()
		if winW := currentWindowSize().Width; winW > 0 && winW < sw {
			sw = winW
		}
		itemW = max(float32(0), (sw-t.Space.Rel.Tight*2-11)/2)
	}
	iconOnly := itemW > 0 && itemW < workspaceModeTextThreshold()
	var txt ui.Element
	item.Children(func() {
		hCenter(t.Space.Rel.Atomic, func() {
			iconAttrs := []mygostyle.Attr{mygostyle.Width(13), mygostyle.Height(13), mygostyle.NoShrink(true), mygostyle.TextColor(pick(selected, t.Color.Accent, fg))}
			if !selected {
				iconAttrs = append(iconAttrs, mygostyle.GroupHover(mygostyle.TextColor(t.Color.FgPrimary)), mygostyle.GroupPressed(mygostyle.TextColor(t.Color.FgPrimary)))
			}
			design.Icon(mode.icon).Style(iconAttrs...).Role(ui.RoleNone)
			if !iconOnly {
				ui.Box().Style(mygostyle.Basis(boldStableWidth(mode.label, t.Type.Caption)), mygostyle.Shrink(1), mygostyle.MinWidth(0), mygostyle.Align(mygostyle.Center)).Children(func() {
					txtAttrs := []mygostyle.Attr{mygostyle.FontSize(t.Type.Caption), mygostyle.TextColor(fg), mygostyle.MinWidth(0), mygostyle.SingleLine(true)}
					if selected {
						txtAttrs = append(txtAttrs, mygostyle.FontWeight(mygostyle.Bold))
					} else {
						txtAttrs = append(txtAttrs, mygostyle.GroupHover(mygostyle.TextColor(t.Color.FgPrimary)), mygostyle.GroupPressed(mygostyle.TextColor(t.Color.FgPrimary)))
					}
					txt = ui.Text(mode.label).Style(txtAttrs...)
				})
			}
		}).Style(mygostyle.MaxWidth(mygostyle.Percent(100)), mygostyle.MinWidth(0), mygostyle.Justify(mygostyle.Center))
		renderWorkspaceModeDot(mode)
	})
	if iconOnly {
		design.Tooltip(item, mode.label)
	} else {
		tooltipOnParentIfTruncated(item, txt, mode.label, t.Type.Caption, pick(selected, 700, 400))
	}
}
