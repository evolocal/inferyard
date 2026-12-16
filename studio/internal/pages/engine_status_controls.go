package pages

import (
	"math"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func engineStatusPillMinWidth(c *ui.Context) float32 {
	t := tokens(c)
	loc := contextLocale(c)
	samples := []string{
		stateLabelFor(loc, "stopped"),
		stateLabelFor(loc, "starting"),
		stateLabelFor(loc, "running"),
		stateLabelFor(loc, "stopping"),
		stateLabelFor(loc, "failed"),
		stateLabelFor(loc, "orphaned"),
		tr(c, "common.start"),
		tr(c, "common.stop"),
		tr(c, "common.retry"),
	}
	var maxTextW float32
	for _, s := range samples {
		if w, _ := c.MeasureText(0, ui.Span{Text: s, Size: t.Type.Caption, Weight: 700}); w > maxTextW {
			maxTextW = w
		}
	}
	return max(float32(86), float32(math.Ceil(float64(maxTextW+12+t.Space.Rel.Atomic+t.Space.Inset.ControlX+t.Space.Inset.ControlCompact+4))))
}

func engineCardHeader(c *ui.Context, opts engineHeaderOptions) {
	t, scale := tokens(c), stateScale(c, opts.kind)
	hCenter(c.Key("engine-card-header"), t.Space.Rel.Tight, func() {
		ui.Box(c).Size(30, 30).Radius(t.Radius.Control).AlignItems(ui.Center).Justify(ui.Center).Background(scale.SubtleBg).
			Border(1, pick(c.Preferences().HighContrast, scale.Border, scale.Solid.Alpha(.16))).Children(func() {
			components.Icon(c, remixicon.Server).Size(15, 15).TextColor(scale.Fg)
		})
		heading(c, tr(c, "engine.card.title"), 3).Grow(1).MinWidth(0)
		if opts.action != nil {
			if engineHeaderActionButton(c, *opts.action).Clicked() && opts.onClick != nil {
				opts.onClick()
			}
		} else {
			engineStatusBadge(c, opts.statusText, opts.kind)
		}
	}).FillWidth().Transition(siblingPositionTransition(c))
}

func engineStatusBadge(c *ui.Context, text string, kind stateKind) {
	t, scale := tokens(c), stateScale(c, kind)
	ui.Row(c).MinWidth(engineStatusPillMinWidth(c)).MinHeight(t.Control.SM).AlignItems(ui.Center).Justify(ui.Center).Gap(t.Space.Rel.Atomic).
		Padding(0, t.Space.Inset.ControlCompact).Radius(t.Radius.Full).Background(scale.SubtleBg).Label(text).
		Border(1, pick(c.Preferences().HighContrast, scale.Border, scale.Solid.Alpha(.18))).Children(func() {
		ui.Box(c).Size(6, 6).Radius(t.Radius.Full).Background(scale.Solid)
		ui.Text(c, text).FontSize(t.Type.Caption).TextColor(scale.Fg).SingleLine()
	})
}

func engineInfoKVRow(c *ui.Context, key, value string, tabular bool) {
	t := tokens(c)
	labelW := max(float32(64), c.Theme().Rem(5.2))
	hCenter(c.Key("engine-kv-"+key), t.Space.Rel.Tight, func() {
		ui.Box(c).Width(labelW).Shrink(0).Children(func() {
			lblEl := secondaryCaption(c, key).MinWidth(0).SingleLine()
			studioTooltipIfTruncated(c, lblEl, key, key, t.Type.Caption, false)
		})
		truncTextMiddle(c, value, t.Type.Body, 400, t.Color.FgPrimary, tabular).Grow(1).Selectable()
	}).FillWidth().Transition(siblingPositionTransition(c))
}

func (s *viewState) engineEndpointBar(c *ui.Context, state core.EngineState) {
	if state.Endpoint == "" {
		return
	}
	t := tokens(c)
	uiURL, canOpen, disabledReason := engineWebUIInfo(state)
	validURL, hasLoopback := validLoopbackURL(state.Endpoint)
	rowMinH := max(t.Control.SM, max(captionLineHeight(c), shellLabelLineHeight(c)+t.Space.Rel.Atomic)+t.Space.Inset.NestedY)
	ui.Row(c.Key("engine-endpoint-bar")).FillWidth().MinHeight(rowMinH+t.Space.Inset.NestedY+2).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).
		Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).
		Radius(t.Radius.Inset).Background(t.Color.Surface).Border(1, t.Color.BorderDefault).Children(func() {
		if canOpen {
			linkBtn := ui.ButtonBase(c.Key("engine-ep-link")).Grow(1).MinWidth(0).MinHeight(rowMinH).
				AlignItems(ui.Center).Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).
				Radius(concentricRadius(t.Radius.Inset, t.Space.Inset.ControlY)).Cursor(ui.CursorPointer).Label(tr(c, "common.action.open_web_ui"))
			applyHoverPressBg(linkBtn, ui.Color{}, t.Color.Info.SubtleBg, t.Color.SurfacePressed, false).Children(func() {
				hCenter(c, t.Space.Rel.Tight, func() {
					components.Icon(c, remixicon.Globe).Size(14, 14).TextColor(t.Color.Info.Fg)
					ui.Text(c, uiURL).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.Info.Fg).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
					ui.Row(c.Key("engine-ep-webui-pill")).AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX).Radius(t.Radius.XS).
						Background(t.Color.Info.SubtleBg).Shrink(0).Transition(collapseTransition(c)).Children(func() {
						ui.Text(c, tr(c, "common.action.open_web_ui")).FontSize(t.Type.ShellLabel).Bold().TextColor(t.Color.Info.Fg).SingleLine()
						components.Icon(c, remixicon.ArrowUpRight).Size(12, 12).TextColor(t.Color.Info.Fg)
					})
				}).FillWidth()
			})
			studioTooltip(c, linkBtn, tr(c, "engine.tooltip.open_webui")+"\n"+uiURL)
			if linkBtn.Clicked() {
				s.openEngineWebUI(c, uiURL)
			}
		} else {
			ep := loopbackEndpoint(state.Endpoint)
			epRow := ui.Row(c.Key("engine-ep-plain")).Grow(1).MinWidth(0).MinHeight(rowMinH).
				AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY)
			epRow.Children(func() {
				components.Icon(c, remixicon.Globe).Size(14, 14).TextColor(t.Color.FgTertiary)
				captionNum(c, ep).Grow(1).MinWidth(0).SingleLine().TruncateMiddle().Selectable()
				if disabledReason != "" {
					ui.Text(c, disabledReason).FontSize(t.Type.ShellLabel).TextColor(t.Color.FgTertiary).SingleLine().Shrink(0)
				}
			})
			epTip := ep
			if disabledReason != "" {
				epTip = ep + "\n" + disabledReason
			}
			studioTooltip(c, epRow, epTip)
		}
		if hasLoopback {
			ui.Box(c).Width(1).Height(16).Background(t.Color.BorderSubtle)
			iconButton(c, remixicon.Copy, tr(c, "engine.action.copy_endpoint"), components.IconButtonCompact).OnClick(func() { s.copyEngineEndpoint(c, validURL) })
		}
	})
}

func enginePillSolidColors(c *ui.Context, kind stateKind) (rest, hover, pressed, fg ui.Color) {
	t, bp := tokens(c), paletteFor(c, c.Theme().Dark).Buttons
	switch kind {
	case stateDanger:
		rest = firstColor(bp.DangerSolid, t.Color.Danger.Solid)
		hover = firstColor(bp.DangerSolidHover, rest)
		pressed = firstColor(bp.DangerSolidPressed, rest)
	case stateActive:
		rest = t.Color.Active.Solid
		hover = rest.Mix(t.Color.FgPrimary, .08)
		pressed = rest.Mix(ui.RGB(0, 0, 0), .12)
	default:
		rest = firstColor(bp.EngineRunning, t.Color.Success.Solid)
		hover = rest
		pressed = firstColor(bp.EngineRunningPressed, rest.Mix(ui.RGB(0, 0, 0), .14))
	}
	return rest, hover, pressed, solidContrastFg(rest)
}

func engineActionDisabledColors(c *ui.Context, b ui.Element, opts engineHeaderActionOptions) (fg, iconFg ui.Color) {
	t, scale := tokens(c), stateScale(c, opts.kind)
	if opts.action == "stop" && !c.Preferences().HighContrast {
		fg, iconFg = scale.Fg.Alpha(.58), scale.Solid.Alpha(.55)
		b.Background(scale.SubtleBg).Border(1, scale.Solid.Alpha(.16)).TextColor(fg)
		return fg, iconFg
	}
	fg, iconFg = t.Color.FgDisabled, t.Color.FgDisabled
	b.Background(t.Color.Sunken).TextColor(fg)
	if c.Preferences().HighContrast {
		design.ApplyBorderOverlay(b, 1.5, t.Color.BorderSubtle, t.Radius.Full)
	} else {
		b.Border(1, t.Color.BorderSubtle)
	}
	return fg, iconFg
}

func engineActionTactileTokens(c *ui.Context, b ui.Element, opts engineHeaderActionOptions, hovered bool) tactileVariantTokens {
	dark, scale := c.Theme().Dark, stateScale(c, opts.kind)
	hoverKind := stateSuccess
	if opts.action == "stop" {
		hoverKind = stateDanger
	}
	hBg, hHov, hPrs, hFg := enginePillSolidColors(c, hoverKind)
	hTok := tactileSolidVariantTokens(hBg, hHov, hPrs, hFg, dark)

	var vt tactileVariantTokens
	switch {
	case opts.action == "stop":
		rBg, rHov, rPrs, rFg := enginePillSolidColors(c, opts.kind)
		vt = tactileSolidVariantTokens(rBg, rHov, rPrs, rFg, dark)
	case opts.kind == stateDanger:
		vt = tactileLightTintedTokens(scale.SubtleBg, scale.SubtleBg, scale.SubtleBg, scale.Border, scale.Border, scale.Border, scale.Fg, dark)
	default:
		vt = tactileSecondaryTokens(dark)
	}
	vt.Hover, vt.Pressed = hTok.Hover, hTok.Pressed
	if hovered && !b.Hovered() && !b.Pressed() {
		vt.Rest = hTok.Hover
	}
	return vt
}

func engineActionButtonColors(c *ui.Context, b ui.Element, opts engineHeaderActionOptions, hovered bool) (fg, iconFg ui.Color) {
	if b.IsDisabled() {
		return engineActionDisabledColors(c, b, opts)
	}
	t := tokens(c)
	vt := engineActionTactileTokens(c, b, opts, hovered)
	fg, _, _, _ = applyTactileButtonMaterial(c, b, vt, tactileButtonMetricsFor(c, sizeMD))
	b.Radius(t.Radius.Full)
	iconFg = fg
	if opts.action != "stop" && !hovered && opts.kind != stateDanger {
		iconFg = t.Color.Success.Fg
	}
	return fg, iconFg
}

func engineActionButtonIcon(c *ui.Context, b ui.Element, opts engineHeaderActionOptions, showSpinner bool, iconFg ui.Color) {
	t := tokens(c)
	ui.Box(c).Size(12, 12).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
		switch {
		case showSpinner:
			dotLoader(c, dots.PatternSpinner, 12, iconFg, trf(c, "engine.action.in_progress", "action", opts.actionLabel))
		case opts.action == "stop" && b.IsDisabled():
			ui.Box(c).Size(6, 6).Radius(t.Radius.Full).Background(iconFg)
		case opts.action == "stop":
			ui.Box(c).Size(8, 8).Radius(2).Background(iconFg)
		default:
			components.Icon(c, remixicon.Play).Size(11, 11).TextColor(iconFg)
		}
	})
}

func engineHeaderActionButton(c *ui.Context, opts engineHeaderActionOptions) ui.Element {
	return withDisabledTooltip(c, opts.tooltip, func() ui.Element {
		t := tokens(c)
		actionText := tr(c, pick(opts.action == "stop", "common.stop", pick(opts.kind == stateDanger, "common.retry", "common.start")))
		b := ui.ButtonBase(c).MinWidth(engineStatusPillMinWidth(c)).MinHeight(t.Control.SM).
			Padding(0, t.Space.Inset.ControlX, 0, t.Space.Inset.ControlCompact).Radius(t.Radius.Full).
			Label(opts.actionLabel).Disabled(opts.disabled)

		showSpinner := opts.busy
		if opts.action == "start" {
			showSpinner = delayedVisible(c, b, "engine-start-spinner", opts.busy)
		}
		hovered := !b.IsDisabled() && (b.Hovered() || b.Pressed() || b.FocusVisible())
		labelText := pick(hovered, actionText, opts.statusText)
		fg, iconFg := engineActionButtonColors(c, b, opts, hovered)

		b.Children(func() {
			ui.Row(c).AlignItems(ui.Center).Justify(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
				engineActionButtonIcon(c, b, opts, showSpinner, iconFg)
				ui.Text(c, labelText).Bold().FontSize(t.Type.Caption).TextColor(fg).SingleLine()
			})
		})
		return b
	})
}
