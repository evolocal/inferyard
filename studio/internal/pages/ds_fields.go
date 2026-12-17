package pages

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/l10n"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
)

type validatedFieldOptions struct {
	Label       string
	Description string
	Error       string
	Input       func()
}

type listRowOptions struct {
	Leading        func()
	Title          string
	Subtitle       string
	Trailing       func()
	Radius         float32
	Selected       bool
	BoldTitle      bool
	MiddleTruncate bool
	OnClick        func()
}

func studioTextBox(c *ui.Context, value *string, opts ...components.TextBoxOptions) ui.Element {
	t := tokens(c)
	var o components.TextBoxOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	el := components.TextBox(c, value, o).Radius(t.Radius.Control)
	if o.Multiline {
		rightPad := max(t.Space.Inset.ControlX, scrollbarGutter)
		if o.LeadingIcon == nil && o.LeadingText == "" {
			el.Padding(t.Space.Inset.NestedY, rightPad, t.Space.Inset.NestedY, t.Space.Inset.ControlX)
		} else {
			left := t.Space.Inset.ControlX
			if o.LeadingIcon != nil {
				left = t.Space.Scale.S8
			}
			leftInset := left
			if o.LeadingText != "" {
				w, _ := c.MeasureText(0, ui.Span{Text: o.LeadingText, Color: c.Theme().TextMuted})
				leftInset += w + t.Space.Scale.S2
			}
			el.Padding(t.Space.Inset.NestedY, rightPad, t.Space.Inset.NestedY, leftInset)
		}
		return el
	}
	if o.LeadingIcon == nil && o.LeadingText == "" {
		el.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlX).MinHeight(t.Control.MD)
	} else {
		el.MinHeight(t.Control.MD)
	}
	return el
}

type studioSelectParts[T comparable] struct {
	*components.SelectParts[T]
	ctx *ui.Context
}

func (s *studioSelectParts[T]) Popup(build func(panel ui.Element)) ui.Element {
	t := tokens(s.ctx)
	return s.SelectParts.Popup(func(panel ui.Element) {
		panel.Lang(uiLang(s.ctx)).Padding(t.Space.Inset.ControlY).Radius(t.Radius.Floating).
			Gradient(t.Color.Elevated, t.Color.Elevated, 0).
			Background(t.Color.Elevated).Border(1, t.Color.BorderDefault).
			TextColor(t.Color.FgPrimary)
		panel = applyShadow(panel, t.Elevation.MD)
		if build != nil {
			build(panel)
		}
		attachedEntrance(s.ctx, panel, motionMenu, 220)
	})
}

func studioSelect[T comparable](c *ui.Context, selected *T) *studioSelectParts[T] {
	t := tokens(c)
	sel := components.Select(c, selected)
	sel.Trigger.MinHeight(max(t.Control.MD, singleLineTextHeight(c, t.Type.Body)+t.Space.Inset.ControlY*2+4)).
		Padding(t.Space.Inset.ControlY, t.Space.Scale.S7, t.Space.Inset.ControlY, t.Space.Inset.ControlX).
		Radius(t.Radius.Control)
	return &studioSelectParts[T]{SelectParts: sel, ctx: c}
}

func studioUnderlineTabs(c *ui.Context, selected *int, labels ...string) ui.TabsParts {
	return studioUnderlineTabsWithReclick(c, selected, nil, labels...)
}

func (s *viewState) pageUnderlineTabs(c *ui.Context, selected *int, labels ...string) ui.TabsParts {
	return studioUnderlineTabsWithReclick(c, selected, func() {
		s.pageScroll().ScrollTo(0, 0, ui.Animation{})
	}, labels...)
}

func studioUnderlineTabsWithReclick(c *ui.Context, selected *int, onActiveClick func(), labels ...string) ui.TabsParts {
	t := tokens(c)
	var tabs ui.TabsParts
	var active ui.Element
	stripKey := "tabs-" + strings.Join(labels, "|")
	stripHost := horizontalFadeStrip(c, stripKey, fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
		tabs = ui.TabsBase(c, selected, len(labels))
		tabs.List.Shrink(0).Gap(t.Space.Rel.Atomic)
		if len(labels) > 0 {
			tabs.List.Label(strings.Join(labels, " / "))
		}
		tabs.List.Children(func() {
			for i, label := range labels {
				on := i == *selected
				tab := renderUnderlineTabItem(c, tabs.Tab(i), label, on, onActiveClick)
				if on {
					active = tab
				}
			}
		})
		if len(labels) > 0 {
			attachUnderlineTabIndicator(c, tabs.List, active)
		}
	})
	ensureSelectedVisible(c, stripHost, tabs.List, active, "tabs-last-sel", *selected)
	return tabs
}

func renderUnderlineTabItem(c *ui.Context, tab ui.Element, label string, on bool, onActiveClick func()) ui.Element {
	t := tokens(c)
	tab.Shrink(0).Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlX).FocusRing(false)
	if on && onActiveClick != nil && tab.Clicked() {
		onActiveClick()
	}
	fg := t.Color.FgSecondary
	if on {
		fg = t.Color.FgPrimary
	}
	tab.TextColor(fg)
	focus := tab.FocusVisible()
	tab.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if focus {
			p.FocusRing(r, [4]float32{t.Radius.Control, t.Radius.Control, t.Radius.Control, t.Radius.Control})
		}
	})
	tab.AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
		components.Text(c, label).TextColor(fg).SingleLine()
	})
	return tab
}

func attachUnderlineTabIndicator(c *ui.Context, list, active ui.Element) {
	t := tokens(c)
	var lastBounds ui.Rect
	var hasBounds bool
	list.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if active.Valid() {
			lastBounds = active.LayoutBounds()
			hasBounds = true
		}
		if !hasBounds {
			return
		}
		in, h := t.Space.Inset.ControlCompact, float32(2)
		x, w := lastBounds.X-r.X+in, max(0, lastBounds.W-2*in)
		if list.Valid() && motionAnimated(c) {
			dur := motionDuration(c, tabIndicatorDuration)
			x = list.Animate("indicator-x", x, dur)
			w = list.Animate("indicator-width", w, dur)
		}
		p.Fill(ui.Rect{X: r.X + x, Y: lastBounds.Y + lastBounds.H - h, W: w, H: h}, t.Color.Accent, h/2)
	})
}

func validatedField(c *ui.Context, opts validatedFieldOptions) ui.Element {
	t := tokens(c)
	var msgEl ui.Element
	f := ui.Field(c, opts.Label, func() {
		ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
			if opts.Input != nil {
				opts.Input()
			}
			msgEl = stableFieldMessageSlot(c, opts.Description, opts.Error)
		})
	}).Transition(sizeHeightTransition(c))
	if opts.Error != "" {
		f.Invalid(true)
		if msgEl.Valid() {
			f.ErrorMessage(msgEl)
		}
	} else if opts.Description != "" && msgEl.Valid() {
		f.DescribedBy(msgEl)
	}
	return f
}

func switchField(c *ui.Context, label, description string, on *bool) ui.Element {
	return labeledSwitchRow(c, label, description, label, on)
}

func labeledSwitchRow(c *ui.Context, label, description, switchLabel string, on *bool) ui.Element {
	return labeledSwitchRowDisabled(c, label, description, switchLabel, "", on, false)
}

func monoField(c *ui.Context, label, description, placeholder, errMsg string, value *string) ui.Element {
	return monoFieldWithSubmit(c, label, description, placeholder, errMsg, value, nil)
}

func monoFieldWithSubmit(c *ui.Context, label, description, placeholder, errMsg string, value *string, onSubmit func()) ui.Element {
	return validatedField(c, validatedFieldOptions{
		Label:       label,
		Description: description,
		Error:       errMsg,
		Input: func() {
			el := studioTextBox(c, value).FillWidth()
			if placeholder != "" {
				el.Placeholder(placeholder)
			}
			if onSubmit != nil && el.Submitted() {
				onSubmit()
			}
		},
	})
}

func listRow(c *ui.Context, opts listRowOptions) ui.Element {
	t := tokens(c)
	radius := opts.Radius
	if radius <= 0 {
		radius = concentricRadius(t.Radius.Inset, t.Space.Rel.Atomic)
	}
	row := ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Group).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(radius).Label(opts.Title)
	rowW := containerWidth(c, row, 0)
	wrapTrailing := opts.Trailing != nil && compactForWidth(c, rowW, 560)
	switch {
	case opts.Selected:
		row.Background(t.Color.AccentSelection)
	case opts.OnClick != nil && row.Hovered():
		row.Background(t.Color.SurfaceHover)
	}
	if opts.OnClick != nil {
		row.Role(ui.RoleButton).Focusable().OnClick(opts.OnClick)
	}
	var titleEl, subEl ui.Element
	row.Children(func() {
		if opts.Leading != nil {
			opts.Leading()
		}
		ui.Row(c).Grow(1).MinWidth(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			titleEl, subEl = renderListRowTextColumn(c, opts, wrapTrailing, rowW)
			if opts.Trailing != nil {
				ui.Row(c).MaxWidthPercent(100).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(opts.Trailing)
			}
		})
	})
	attachListRowTooltips(c, row, titleEl, subEl, opts)
	return row
}

func renderListRowTextColumn(c *ui.Context, opts listRowOptions, wrapTrailing bool, rowW float32) (titleEl, subEl ui.Element) {
	t := tokens(c)
	minTitleW := pick(wrapTrailing, float32(180), float32(140))
	if !opts.BoldTitle && opts.Title != "" {
		boldW := boldStableWidth(c, opts.Title, t.Type.Body)
		capW := max(minTitleW, rowW*0.55)
		if boldW > minTitleW {
			minTitleW = min(boldW, capW)
		}
	}
	ui.Column(c).Grow(1).Basis(0).MinWidth(minTitleW).MaxWidthPercent(100).Gap(t.Space.Rel.Atomic).Children(func() {
		titleEl = ui.Text(c, opts.Title).FontSize(t.Type.Body).TextColor(t.Color.FgPrimary).MinWidth(0).SingleLine()
		if opts.MiddleTruncate {
			titleEl.TruncateMiddle()
		}
		if opts.Selected || opts.BoldTitle {
			titleEl.Bold()
		}
		if opts.Subtitle != "" {
			subEl = ui.Text(c, opts.Subtitle).FontSize(t.Type.Caption).FontFeatures("tnum").TextColor(t.Color.FgSecondary).MinWidth(0).SingleLine()
			if opts.MiddleTruncate {
				subEl.TruncateMiddle()
			}
		}
	})
	return titleEl, subEl
}

func attachListRowTooltips(c *ui.Context, row, titleEl, subEl ui.Element, opts listRowOptions) {
	t := tokens(c)
	titleWeight := 400
	if opts.Selected || opts.BoldTitle {
		titleWeight = 700
	}
	if opts.OnClick != nil {
		var tips []string
		if isElementTextTruncated(c, titleEl, opts.Title, opts.Title, t.Type.Body, titleWeight) {
			tips = append(tips, opts.Title)
		}
		if opts.Subtitle != "" && isElementTextTruncated(c, subEl, opts.Subtitle, opts.Subtitle, t.Type.Caption, 400) {
			tips = append(tips, opts.Subtitle)
		}
		if len(tips) > 0 {
			studioTooltip(c, row, strings.Join(tips, "\n"))
		}
		return
	}
	studioTooltipIfTruncated(c, titleEl, opts.Title, opts.Title, t.Type.Body, titleWeight >= 700)
	if opts.Subtitle != "" {
		studioTooltipIfTruncated(c, subEl, opts.Subtitle, opts.Subtitle, t.Type.Caption, false)
	}
}

func renderKeyValueRow(c *ui.Context, key, value string, tabular, singleLinePath bool) {
	t := tokens(c)
	align := ui.Start
	if singleLinePath {
		align = ui.Center
	}
	row := ui.Row(c).FillWidth().MinWidth(0).Wrap().AlignItems(align).Gap(t.Space.Rel.Section).
		Padding(t.Space.Inset.ControlY, 0)
	rowW := containerWidth(c, row, 0)
	labelW := kvLabelWidthFor(c, rowW)
	row.Children(func() {
		ui.Box(c).Width(labelW).Shrink(0).Children(func() {
			ui.Text(c, key).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
		})
		display, valColor := value, t.Color.FgPrimary
		if display == "" {
			display, valColor = tr(c, "common.missing"), t.Color.FgTertiary
		}
		val := ui.Text(c, display).FontSize(t.Type.Body).TextColor(valColor).Grow(1).MinWidth(140).Selectable()
		if tabular {
			val.FontFeatures("tnum")
		}
		if singleLinePath {
			val.MinWidth(0).SingleLine().TruncateMiddle()
			if value != "" {
				studioTooltipIfTruncated(c, val, display, value, t.Type.Body, false)
			}
		}
	})
}

func keyValueRow(c *ui.Context, key, value string, tabular bool) {
	renderKeyValueRow(c, key, value, tabular, false)
}

func pathKeyValueRow(c *ui.Context, key, value string) {
	renderKeyValueRow(c, key, value, false, true)
}

func pathError(value string) string {
	if value != "" && (!filepath.IsAbs(value) || strings.ContainsRune(value, 0)) {
		return l10n.TR("common.validation.abs_path")
	}
	return ""
}

func urlError(value string) string {
	if value == "" {
		return ""
	}
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return l10n.TR("common.validation.http_url")
	}
	return ""
}

func tokenNameError(value string) string {
	if value != "" && !environmentName.MatchString(value) {
		return l10n.TR("common.validation.env_var_name")
	}
	return ""
}

func resumeErrors(endpoint, pid string) (string, string) {
	endpoint, pid = strings.TrimSpace(endpoint), strings.TrimSpace(pid)
	if (endpoint == "") != (pid == "") {
		msg := l10n.TR("common.validation.endpoint_pid_pair")
		return msg, msg
	}
	pe := ""
	if pid != "" {
		n, err := strconv.ParseInt(pid, 10, 64)
		if err != nil || n <= 0 {
			pe = l10n.TR("common.validation.pid_positive_int")
		}
	}
	return urlError(endpoint), pe
}

func (s *viewState) validateSettings() bool {
	return settingsPathError(s.workspace, emptyText(s.settings.Effective.WorkspaceRoot)) == ""
}

func settingsPathError(value, previous string) string {
	if value == "" && previous != "" {
		return l10n.TR("common.validation.configured_dir_required")
	}
	return pathError(value)
}

type browseSpec struct {
	key        string
	titleKey   string
	folder     bool
	extensions []string
}

func browseFailureText() string {
	return l10n.TR("browse.failure")
}

func (spec browseSpec) dialogTitle() string {
	return l10n.TR(spec.titleKey)
}

var (
	browseInstallation = browseSpec{key: "installation", titleKey: "browse.title.installation", extensions: []string{"json"}}
	browseExecutable   = browseSpec{key: "engine-exec", titleKey: "browse.title.executable"}
	browseWorkspace    = browseSpec{key: "workspace", titleKey: "browse.title.workspace", folder: true}
)

func (s *viewState) canBrowse() bool {
	return s.win != nil || s.openDialog != nil
}

func (s *viewState) browsePath(value *string, spec browseSpec) {
	open := s.openDialog
	if open == nil {
		if s.win == nil {
			return
		}
		open = mygo.Dialog.Open
	}
	defaultPath := *value
	win := s.win
	apply := func(paths []string, err error) {
		switch {
		case err != nil:
			s.browseFailure(spec.key, browseFailureText())
		case len(paths) > 0:
			s.clearBrowseFailure(spec.key)
			*value = paths[0]
		}
	}
	options := mygo.OpenDialogOptions{
		Parent: win, Title: spec.dialogTitle(), DefaultPath: defaultPath,
		Directory: spec.folder, CreateDirectories: spec.folder,
		Filters: spec.filters(),
	}
	if win == nil && s.updateWindow == nil {
		paths, err := open(options)
		apply(paths, err)
		return
	}
	go func() {
		paths, err := open(options)
		s.updateViewIfActive(func() { apply(paths, err) })
	}()
}

func (spec browseSpec) filters() []mygo.FileFilter {
	if len(spec.extensions) == 0 {
		return nil
	}
	return []mygo.FileFilter{{Name: "JSON", Extensions: spec.extensions}}
}

func (s *viewState) browseFailure(key, message string) {
	if s.browseFailures == nil {
		s.browseFailures = map[string]string{}
	}
	s.browseFailures[key] = message
}

func (s *viewState) clearBrowseFailure(key string) {
	delete(s.browseFailures, key)
}

func (s *viewState) browseError(key, manual string) string {
	if manual != "" {
		return manual
	}
	return s.browseFailures[key]
}
