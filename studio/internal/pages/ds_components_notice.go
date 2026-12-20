package pages

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

func renderQuietInlineNotice(opts noticeBannerOptions, icon func() *ui.SVG, scale design.StateColorScale, hasExplicitKey bool) {
	t := design.TokensOf()
	compact := opts.Size == bannerCompact
	align := s.Center
	if opts.Title != "" {
		align = s.Start
	}
	row := ui.Row().Style(s.Width(s.Fill), s.Align(align), s.Gap(t.Space.Rel.Tight), s.Padding(t.Space.Inset.ControlY, 0))
	if hasExplicitKey {
		row.Key(opts.Key)
	}
	if !opts.NoTransition {
		if hasExplicitKey {
			row.Style(collapseTransition())
		} else {
			row.Style(sizeHeightTransition())
		}
	}
	row.Children(func() {
		renderQuietNoticeLeading(opts, icon, scale)
		ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			renderNoticeBodyText(opts, compact, opts.Kind != design.StateSuccess)
		})
	})
}

func renderQuietNoticeLeading(opts noticeBannerOptions, icon func() *ui.SVG, scale design.StateColorScale) {
	t := design.TokensOf()
	if opts.Kind == design.StateSuccess || opts.Icon != nil {
		ui.Box().Style(s.NoShrink(true)).Children(func() {
			design.Icon(icon).Style(s.Width(14), s.Height(14), s.TextColor(semanticAccentColor(scale)))
		})
		return
	}
	topPad := float32(0)
	if opts.Title != "" {
		topPad = t.Space.Inset.ControlY
	}
	ui.Box().Style(s.Padding(topPad, 0, 0, 0), s.NoShrink(true)).Children(func() {
		ui.Box().Style(s.Width(7), s.Height(7), s.Radius(t.Radius.Full), s.Background(scale.Solid))
	})
}

func renderNoticeBannerContent(opts noticeBannerOptions, icon func() *ui.SVG, scale design.StateColorScale) {
	t := design.TokensOf()
	compact := opts.Size == bannerCompact
	hasDetails := opts.Details != nil
	boxedIcon := hasDetails || (!compact && opts.Title != "")
	headerAlign := s.Center
	if !boxedIcon && opts.Title != "" && opts.Actions == nil {
		headerAlign = s.Start
	}
	gap := t.Space.Rel.Group
	if compact {
		gap = t.Space.Rel.Tight
	}
	ui.Row().Style(s.Width(s.Fill), s.Align(headerAlign), s.Wrap(true), s.Gap(gap)).Children(func() {
		renderNoticeHeaderIcon(boxedIcon, icon, scale)
		ui.Column().Style(s.Grow(1), s.MinWidth(140), s.Gap(t.Space.Rel.Atomic)).Children(func() {
			renderNoticeBodyText(opts, compact, false)
		})
		if opts.Actions != nil {
			ui.Row().Style(s.MaxWidth(s.Percent(100)), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(opts.Actions)
		}
	})
	if opts.Details != nil {
		ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Group)).Children(opts.Details)
	}
}

func renderNoticeHeaderIcon(boxed bool, icon func() *ui.SVG, scale design.StateColorScale) {
	if boxed {
		noticeIconBadge(icon, scale)
		return
	}
	ui.Box().Style(s.NoShrink(true)).Children(func() {
		design.Icon(icon).Style(s.Width(15), s.Height(15), s.TextColor(semanticAccentColor(scale))).Role(ui.RoleNone)
	})
}
