package pages

import (
	"math"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type engineHeaderOptions struct {
	statusText string
	kind       stateKind
	action     *engineHeaderActionOptions
	onClick    func()
}

type engineHeaderActionOptions struct {
	statusText, actionLabel, action, tooltip string
	kind                                     stateKind
	busy, disabled                           bool
}

func engineStatusPillMinWidth() float32 {
	c := ui.Current()
	t := tokens()
	loc := contextLocale()
	samples := []string{
		stateLabelFor(loc, "stopped"),
		stateLabelFor(loc, "starting"),
		stateLabelFor(loc, "running"),
		stateLabelFor(loc, "stopping"),
		stateLabelFor(loc, "failed"),
		stateLabelFor(loc, "orphaned"),
		tr("common.start"),
		tr("common.stop"),
		tr("common.retry"),
	}
	var maxTextW float32
	for _, s := range samples {
		if w := c.ShapeText(s, style.Of(style.FontSize(t.Type.Caption), style.FontWeight(700)), 0).Width; w > maxTextW {
			maxTextW = w
		}
	}
	return max(float32(86), float32(math.Ceil(float64(maxTextW+12+t.Space.Rel.Atomic+t.Space.Inset.ControlX+t.Space.Inset.ControlCompact+4))))
}

func engineCardHeader(opts engineHeaderOptions) {
	t, scale := tokens(), stateScale(opts.kind)
	hCenter(t.Space.Rel.Tight, func() {
		ui.Box().Style(
			style.Width(30), style.Height(30), style.Radius(t.Radius.Control),
			style.Align(style.Center), style.Justify(style.Center),
			style.Background(scale.SubtleBg), style.BorderWidth(1),
			style.BorderColor(pick(currentPreferences().HighContrast, scale.Border, scale.Solid.Alpha(.16))),
		).Children(func() {
			design.Icon(remixicon.Server).Style(style.Width(15), style.Height(15), style.TextColor(scale.Fg))
		})
		heading(tr("engine.card.title"), 3).Style(style.Grow(1), style.MinWidth(0))
		if opts.action != nil {
			btn := engineHeaderActionButton(*opts.action)
			if opts.onClick != nil {
				btn.OnClick(opts.onClick)
			}
		} else {
			engineStatusBadge(opts.statusText, opts.kind)
		}
	}).Key("engine-card-header").Style(style.Width(style.Fill), siblingPositionTransition())
}

func engineStatusBadge(text string, kind stateKind) {
	t, scale := tokens(), stateScale(kind)
	ui.Row().Style(
		style.MinWidth(engineStatusPillMinWidth()), style.MinHeight(t.Control.SM),
		style.Align(style.Center), style.Justify(style.Center),
		style.Gap(t.Space.Rel.Atomic), style.Padding(0, t.Space.Inset.ControlCompact),
		style.Radius(t.Radius.Full), style.Background(scale.SubtleBg),
		style.BorderWidth(1), style.BorderColor(pick(currentPreferences().HighContrast, scale.Border, scale.Solid.Alpha(.18))),
	).Label(text).Children(func() {
		ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.Background(scale.Solid))
		ui.Text(text).Style(style.FontSize(t.Type.Caption), style.TextColor(scale.Fg), style.SingleLine(true))
	})
}

func engineInfoKVRow(key, value string, tabular bool) {
	t := tokens()
	labelW := max(float32(64), currentTheme().Rem(5.2))
	hCenter(t.Space.Rel.Tight, func() {
		ui.Box().Style(style.Width(labelW), style.NoShrink(true)).Children(func() {
			lblEl := secondaryCaption(key).Style(style.MinWidth(0), style.SingleLine(true))
			studioTooltipIfTruncated(lblEl, key, key, t.Type.Caption, false)
		})
		truncTextMiddle(value, t.Type.Body, 400, t.Color.FgPrimary, tabular).Style(style.Grow(1)).Selectable()
	}).Key("engine-kv-"+key).Style(style.Width(style.Fill), siblingPositionTransition())
}

func (s *viewState) engineEndpointBar(state core.EngineState) {
	if state.Endpoint == "" {
		return
	}
	t := tokens()
	uiURL, canOpen, disabledReason := engineWebUIInfo(state)
	validURL, hasLoopback := validLoopbackURL(state.Endpoint)
	rowMinH := max(t.Control.SM, max(captionLineHeight(), shellLabelLineHeight()+t.Space.Rel.Atomic)+t.Space.Inset.NestedY)
	ui.Row().Key("engine-endpoint-bar").Style(
		style.Width(style.Fill), style.MinHeight(rowMinH+t.Space.Inset.NestedY+2),
		style.Align(style.Center), style.Gap(t.Space.Rel.Atomic),
		style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Inset),
		style.Background(t.Color.Surface), style.BorderWidth(1), style.BorderColor(t.Color.BorderDefault),
	).Children(func() {
		if canOpen {
			linkBtn := ui.ButtonBase().Key("engine-ep-link").Style(
				style.Grow(1), style.MinWidth(0), style.MinHeight(rowMinH), style.Align(style.Center),
				style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
				style.Radius(concentricRadius(t.Radius.Inset, t.Space.Inset.ControlY)),
				style.Cursor(style.CursorPointer),
			).Label(tr("common.action.open_web_ui"))
			applyHoverPressBg(linkBtn, style.Transparent, t.Color.Info.SubtleBg, t.Color.SurfacePressed, false).Children(func() {
				hCenter(t.Space.Rel.Tight, func() {
					design.Icon(remixicon.Globe).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.Info.Fg))
					ui.Text(uiURL).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.Info.Fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
					ui.Row().Key("engine-ep-webui-pill").Style(
						style.Align(style.Center), style.Gap(t.Space.Rel.Atomic),
						style.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX), style.Radius(t.Radius.XS),
						style.Background(t.Color.Info.SubtleBg), style.NoShrink(true), collapseTransition(),
					).Children(func() {
						ui.Text(tr("common.action.open_web_ui")).Style(style.FontSize(t.Type.ShellLabel), style.FontWeight(style.Bold), style.TextColor(t.Color.Info.Fg), style.SingleLine(true))
						design.Icon(remixicon.ArrowUpRight).Style(style.Width(12), style.Height(12), style.TextColor(t.Color.Info.Fg))
					})
				}).Style(style.Width(style.Fill))
			})
			studioTooltip(linkBtn, tr("engine.tooltip.open_webui")+"\n"+uiURL)
			linkBtn.OnClick(func() {
				s.openEngineWebUI(uiURL)
			})
		} else {
			ep := loopbackEndpoint(state.Endpoint)
			epRow := ui.Row().Key("engine-ep-plain").Style(
				style.Grow(1), style.MinWidth(0), style.MinHeight(rowMinH), style.Align(style.Center),
				style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
			)
			epRow.Children(func() {
				design.Icon(remixicon.Globe).Style(style.Width(14), style.Height(14), style.TextColor(t.Color.FgTertiary))
				captionNum(ep).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true)).TruncateMiddle().Selectable()
				if disabledReason != "" {
					ui.Text(disabledReason).Style(style.FontSize(t.Type.ShellLabel), style.TextColor(t.Color.FgTertiary), style.SingleLine(true), style.NoShrink(true))
				}
			})
			epTip := ep
			if disabledReason != "" {
				epTip = ep + "\n" + disabledReason
			}
			studioTooltip(epRow, epTip)
		}
		if hasLoopback {
			ui.Box().Style(style.Width(1), style.Height(16), style.Background(t.Color.BorderSubtle))
			iconButton(remixicon.Copy, tr("engine.action.copy_endpoint"), design.IconButtonCompact).OnClick(func() { s.copyEngineEndpoint(validURL) })
		}
	})
}

func enginePillSolidColors(kind stateKind) (rest, hover, pressed, fg style.Color) {
	c := ui.Current()
	t, bp := tokens(), paletteFor(c.Theme().Dark).Buttons
	switch kind {
	case stateDanger:
		rest = firstColor(bp.DangerSolid, t.Color.Danger.Solid)
		hover = firstColor(bp.DangerSolidHover, rest)
		pressed = firstColor(bp.DangerSolidPressed, rest)
	case stateActive:
		rest = t.Color.Active.Solid
		hover = rest.Mix(t.Color.FgPrimary, .08)
		pressed = rest.Mix(style.RGB(0, 0, 0), .12)
	default:
		rest = firstColor(bp.EngineRunning, t.Color.Success.Solid)
		hover = rest
		pressed = firstColor(bp.EngineRunningPressed, rest.Mix(style.RGB(0, 0, 0), .14))
	}
	return rest, hover, pressed, solidContrastFg(rest)
}

func engineActionDisabledColors(b ui.Element, opts engineHeaderActionOptions) (fg, iconFg style.Color) {
	c := ui.Current()
	t, scale := tokens(), stateScale(opts.kind)
	if opts.action == "stop" && !c.Preferences().HighContrast {
		fg, iconFg = scale.Fg.Alpha(.58), scale.Solid.Alpha(.55)
		b.Style(style.Background(scale.SubtleBg), style.BorderWidth(1), style.BorderColor(scale.Solid.Alpha(.16)), style.TextColor(fg))
		return fg, iconFg
	}
	fg, iconFg = t.Color.FgDisabled, t.Color.FgDisabled
	if c.Preferences().HighContrast {
		b.Style(style.Background(t.Color.Sunken), style.TextColor(fg))
		design.ApplyBorderOverlay(b, 1.5, t.Color.BorderSubtle, t.Radius.Full)
	} else {
		b.Style(style.Background(t.Color.Sunken), style.TextColor(fg), style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle))
	}
	return fg, iconFg
}

func engineActionTactileTokens(opts engineHeaderActionOptions) tactileVariantTokens {
	c := ui.Current()
	dark, scale := c.Theme().Dark, stateScale(opts.kind)
	hoverKind := stateSuccess
	if opts.action == "stop" {
		hoverKind = stateDanger
	}
	hBg, hHov, hPrs, hFg := enginePillSolidColors(hoverKind)
	hTok := tactileSolidVariantTokens(hBg, hHov, hPrs, hFg, dark)

	var vt tactileVariantTokens
	switch {
	case opts.action == "stop":
		rBg, rHov, rPrs, rFg := enginePillSolidColors(opts.kind)
		vt = tactileSolidVariantTokens(rBg, rHov, rPrs, rFg, dark)
	case opts.kind == stateDanger:
		vt = tactileLightTintedTokens(scale.SubtleBg, scale.SubtleBg, scale.SubtleBg, scale.Border, scale.Border, scale.Border, scale.Fg, dark)
	default:
		vt = tactileSecondaryTokens(dark)
	}
	vt.Hover, vt.Pressed = hTok.Hover, hTok.Pressed
	return vt
}

func engineActionButtonColors(b ui.Element, opts engineHeaderActionOptions) (fg, iconFg, hoverFg style.Color) {
	if opts.disabled {
		fg, iconFg = engineActionDisabledColors(b, opts)
		return fg, iconFg, fg
	}
	t := tokens()
	vt := engineActionTactileTokens(opts)
	fg, _, _, _ = applyTactileButtonMaterial(b, vt, tactileButtonMetricsFor(sizeMD))
	b.Style(
		style.Radius(t.Radius.Full),
		style.FocusVisible(style.Background(vt.Hover.FaceFrom), style.TextColor(vt.Hover.Label)),
	)
	iconFg = fg
	if opts.action != "stop" && opts.kind != stateDanger {
		iconFg = t.Color.Success.Fg
	}
	return fg, iconFg, vt.Hover.Label
}

func engineActionButtonIcon(opts engineHeaderActionOptions, showSpinner bool, iconFg, hoverFg style.Color) {
	t := tokens()
	ui.Box().Style(style.Width(12), style.Height(12), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
		switch {
		case showSpinner:
			dotLoader(dots.PatternSpinner, 12, iconFg, trf("engine.action.in_progress", "action", opts.actionLabel))
		case opts.action == "stop" && opts.disabled:
			ui.Box().Style(style.Width(6), style.Height(6), style.Radius(t.Radius.Full), style.Background(iconFg))
		case opts.action == "stop":
			ui.Box().Style(style.Width(8), style.Height(8), style.Radius(2), style.Background(iconFg), style.GroupHover(style.Background(hoverFg)), style.GroupPressed(style.Background(hoverFg)))
		default:
			iconAttrs := []style.Attr{style.Width(11), style.Height(11), style.TextColor(iconFg)}
			if !opts.disabled {
				iconAttrs = append(iconAttrs, style.GroupHover(style.TextColor(hoverFg)), style.GroupPressed(style.TextColor(hoverFg)))
			}
			design.Icon(remixicon.Play).Style(iconAttrs...)
		}
	})
}

func engineHeaderActionButton(opts engineHeaderActionOptions) ui.Element {
	return withDisabledTooltip(opts.tooltip, func() ui.Element {
		t := tokens()
		actionText := tr(pick(opts.action == "stop", "common.stop", pick(opts.kind == stateDanger, "common.retry", "common.start")))
		hoveredSig := ui.NewSignal(false)
		pressedSig := ui.NewSignal(false)
		b := ui.ButtonBase().Group().Style(
			style.MinWidth(engineStatusPillMinWidth()), style.MinHeight(t.Control.SM),
			style.Padding(0, t.Space.Inset.ControlX, 0, t.Space.Inset.ControlCompact),
			style.Radius(t.Radius.Full),
		).Label(opts.actionLabel).Disabled(opts.disabled)
		if !opts.disabled {
			b.OnHover(func(in bool) { hoveredSig.Set(in) })
			b.OnPress(func(down bool) { pressedSig.Set(down) })
		}

		showSpinner := opts.busy
		if opts.action == "start" {
			showSpinner = delayedVisible(b, "engine-start-spinner", opts.busy)
		}
		fg, iconFg, hoverFg := engineActionButtonColors(b, opts)
		isActive := func() bool {
			return !opts.disabled && (hoveredSig.Get() || pressedSig.Get() || b.FocusVisible())
		}

		b.Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Justify(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				engineActionButtonIcon(opts, showSpinner, iconFg, hoverFg)
				txtAttrs := []style.Attr{style.FontWeight(style.Bold), style.FontSize(t.Type.Caption), style.TextColor(fg), style.SingleLine(true)}
				if !opts.disabled {
					txtAttrs = append(txtAttrs, style.GroupHover(style.TextColor(hoverFg)), style.GroupPressed(style.TextColor(hoverFg)))
				}
				ui.Text(func() string { return pick(isActive(), actionText, opts.statusText) }).Style(txtAttrs...)
			})
		})
		return b
	})
}
