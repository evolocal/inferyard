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
	dotKind         stateKind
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
			dotKind: stateSuccess, dotPulse: false,
		},
		{
			id: workspaceBenchmark, label: tr("workspace.benchmark"), aria: tr("workspace.benchmark.aria"),
			icon: remixicon.Gauge, showDot: (activeWS != workspaceBenchmark || inSettings) && s.benchmarkWorkspaceActive(),
			dotKind: stateActive, dotPulse: true,
		},
	}
}

func styleWorkspaceModeItem(item ui.Element, selected bool) mygostyle.Color {
	t := tokens()
	if selected {
		activeBorder := pick(currentPreferences().HighContrast, t.Color.Accent, t.Color.BorderSubtle)
		applyShadow(item.Style(mygostyle.Background(t.Color.Surface), mygostyle.BorderWidth(1), mygostyle.BorderColor(activeBorder)), t.Elevation.XS)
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
	t := tokens()
	dot := ui.Box().Key("ws-dot-"+mode.id).Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Top(4), mygostyle.Right(4), mygostyle.Width(6), mygostyle.Height(6), mygostyle.NoShrink(true), mygostyle.Radius(t.Radius.Full), mygostyle.Background(stateColor(mode.dotKind))).PassThrough(true)
	if mode.dotPulse && motionAnimated() {
		phase := ui.Loop(motionDuration(statusDotPulseDuration), ui.Linear)
		dot.Style(ui.LiveOpacity(func() float32 {
			return .5 + .5*float32((math.Sin(float64(phase.Get())*2*math.Pi)+1)/2)
		}))
	}
}

func workspaceModeTextThreshold() float32 {
	t := tokens()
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
	t := tokens()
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
		studioTooltip(item, mode.label)
	} else {
		tooltipOnParentIfTruncated(item, txt, mode.label, t.Type.Caption, pick(selected, 700, 400))
	}
}
