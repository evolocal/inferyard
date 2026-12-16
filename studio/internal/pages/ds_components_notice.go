package pages

import (
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
)

func renderQuietInlineNotice(c, bannerCtx *ui.Context, opts noticeBannerOptions, icon func() *ui.SVG, scale stateColorScale, hasExplicitKey bool) {
	t := tokens(c)
	compact := opts.Size == bannerCompact
	align := ui.Center
	if opts.Title != "" {
		align = ui.Start
	}
	row := ui.Row(bannerCtx).FillWidth().AlignItems(align).Gap(t.Space.Rel.Tight).Padding(t.Space.Inset.ControlY, 0)
	if !opts.NoTransition {
		if hasExplicitKey {
			row.Transition(collapseTransition(c))
		} else {
			row.Transition(sizeHeightTransition(c))
		}
	}
	row.Children(func() {
		renderQuietNoticeLeading(c, opts, icon, scale)
		ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
			renderNoticeBodyText(c, opts, compact, opts.Kind != stateSuccess)
		})
	})
}

func renderQuietNoticeLeading(c *ui.Context, opts noticeBannerOptions, icon func() *ui.SVG, scale stateColorScale) {
	t := tokens(c)
	if opts.Kind == stateSuccess || opts.Icon != nil {
		ui.Box(c).Shrink(0).Children(func() {
			components.Icon(c, icon).Size(14, 14).TextColor(semanticAccentColor(c, scale))
		})
		return
	}
	topPad := float32(0)
	if opts.Title != "" {
		topPad = t.Space.Inset.ControlY
	}
	ui.Box(c).Padding(topPad, 0, 0, 0).Shrink(0).Children(func() {
		ui.Box(c).Size(7, 7).Radius(t.Radius.Full).Background(scale.Solid)
	})
}

func renderNoticeBannerContent(c *ui.Context, opts noticeBannerOptions, icon func() *ui.SVG, scale stateColorScale) {
	t := tokens(c)
	compact := opts.Size == bannerCompact
	hasDetails := opts.Details != nil
	boxedIcon := hasDetails || (!compact && opts.Title != "")
	headerAlign := ui.Center
	if !boxedIcon && opts.Title != "" && opts.Actions == nil {
		headerAlign = ui.Start
	}
	gap := t.Space.Rel.Group
	if compact {
		gap = t.Space.Rel.Tight
	}
	ui.Row(c).FillWidth().AlignItems(headerAlign).Wrap().Gap(gap).Children(func() {
		renderNoticeHeaderIcon(c, boxedIcon, headerAlign, icon, scale)
		ui.Column(c).Grow(1).MinWidth(140).Gap(t.Space.Rel.Atomic).Children(func() {
			renderNoticeBodyText(c, opts, compact, false)
		})
		if opts.Actions != nil {
			ui.Row(c).MaxWidthPercent(100).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(opts.Actions)
		}
	})
	if opts.Details != nil {
		ui.Column(c).FillWidth().MinWidth(0).Gap(t.Space.Rel.Group).Children(opts.Details)
	}
}

func renderNoticeHeaderIcon(c *ui.Context, boxed bool, headerAlign ui.Align, icon func() *ui.SVG, scale stateColorScale) {
	_ = headerAlign
	if boxed {
		noticeIconBadge(c, icon, scale)
		return
	}
	ui.Box(c).Shrink(0).Children(func() {
		components.Icon(c, icon).Size(15, 15).TextColor(semanticAccentColor(c, scale)).Role(ui.RoleNone)
	})
}
