package pages

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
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

func studioTextBox(value *string, opts ...design.TextBoxOptions) ui.Element {
	c := ui.Current()
	t := tokens()
	var o design.TextBoxOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	sig := bindSignal(value, false)
	el := design.TextBox(sig, o).Style(style.Radius(t.Radius.Control))
	if o.Multiline {
		rightPad := max(t.Space.Inset.ControlX, scrollbarGutter)
		if o.LeadingIcon == nil && o.LeadingText == "" {
			el.Style(style.Padding(t.Space.Inset.NestedY, rightPad, t.Space.Inset.NestedY, t.Space.Inset.ControlX))
		} else {
			left := t.Space.Inset.ControlX
			if o.LeadingIcon != nil {
				left = t.Space.Scale.S8
			}
			leftInset := left
			if o.LeadingText != "" {
				w := c.ShapeText(o.LeadingText, style.TextColor(style.Palette.TextMuted), 0).Width
				leftInset += w + t.Space.Scale.S2
			}
			el.Style(style.Padding(t.Space.Inset.NestedY, rightPad, t.Space.Inset.NestedY, leftInset))
		}
		return el
	}
	if o.LeadingIcon == nil && o.LeadingText == "" {
		el.Style(style.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlX), style.MinHeight(t.Control.MD))
	} else {
		el.Style(style.MinHeight(t.Control.MD))
	}
	return el
}

func studioUnderlineTabs(selected *int, labels ...string) *ui.TabsParts {
	return studioUnderlineTabsWithReclick(selected, nil, labels...)
}

func (s *viewState) pageUnderlineTabs(selected *int, labels ...string) *ui.TabsParts {
	return studioUnderlineTabsWithReclick(selected, func() {
		s.pageScroll().ScrollTo(0, 0, ui.Animation{})
	}, labels...)
}

func studioUnderlineTabsWithReclick(selected *int, onActiveClick func(), labels ...string) *ui.TabsParts {
	t := tokens()
	sig := bindSignal(selected, true)
	var tabs *ui.TabsParts
	var active ui.Element
	tabEls := make([]ui.Element, 0, len(labels))
	stripKey := "tabs-" + strings.Join(labels, "|")
	stripHost := horizontalFadeStrip(stripKey, fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
		tabs = ui.TabsBase(sig)
		tabs.List.Style(style.NoShrink(true), style.Gap(t.Space.Rel.Atomic))
		if len(labels) > 0 {
			tabs.List.Label(strings.Join(labels, " / "))
		}
		tabs.List.Children(func() {
			curIdx := sig.Peek()
			for i, label := range labels {
				tab := renderUnderlineTabItem(tabs, tabs.Tab(), i, sig, label, onActiveClick)
				tabEls = append(tabEls, tab)
				if i == curIdx {
					active = tab
				}
			}
		})
		if len(labels) > 0 {
			attachUnderlineTabIndicator(tabs.List, sig, tabEls)
		}
	})
	ensureSelectedVisible(stripHost, tabs.List, active, "tabs-last-sel", sig.Peek())
	return tabs
}

func renderUnderlineTabItem(tabs *ui.TabsParts, tab ui.Element, idx int, sig *ui.Signal[int], label string, onActiveClick func()) ui.Element {
	t := tokens()
	tab.Style(
		style.NoShrink(true), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlX),
		style.Align(style.Center), style.Gap(t.Space.Rel.Atomic),
		style.TextColor(t.Color.FgSecondary), style.Checked(style.TextColor(t.Color.FgPrimary)),
	).FocusRing(false)
	if onActiveClick != nil {
		tab.OnClick(func() {
			if sig.Peek() == idx {
				onActiveClick()
				return
			}
			sig.Set(idx)
			tabs.List.SetChanged()
		})
	}
	var focusVisible bool
	tab.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if focusVisible {
			p.FocusRing(r, t.Radius.Control)
		}
	})
	ui.Effect(func() { focusVisible = tab.FocusVisible(); tab.Repaint() })
	tab.Children(func() { design.Text(label).Style(style.SingleLine(true)) })
	return tab
}

func attachUnderlineTabIndicator(list ui.Element, sig *ui.Signal[int], tabEls []ui.Element) {
	c := ui.Current()
	t := tokens()
	in, h := t.Space.Inset.ControlCompact, float32(2)
	anim := ui.Animation{Duration: motionDuration(tabIndicatorDuration), Ease: motionEaseOut}
	indX, indW := ui.NewAnimated(0, anim), ui.NewAnimated(0, anim)
	initialized, hasBounds := false, false
	var lastBounds ui.Rect
	var lastTargetX, lastTargetW float32
	ui.Effect(func() { sig.Get(); indX.Get(); indW.Get(); list.Repaint() })
	list.DrawOver(func(p *ui.Painter, r ui.Rect) {
		if idx := sig.Peek(); idx >= 0 && idx < len(tabEls) && tabEls[idx].Valid() {
			lastBounds, hasBounds = tabEls[idx].LayoutBounds(), true
		}
		if !hasBounds {
			return
		}
		targetX, targetW := lastBounds.X-r.X+in, max(0, lastBounds.W-2*in)
		x, w := targetX, targetW
		jump := !initialized || !motionAnimated()
		initialized = true
		if lastTargetX != targetX || lastTargetW != targetW {
			lastTargetX, lastTargetW = targetX, targetW
			tx, tw := targetX, targetW
			if jump {
				c.Post(func() { indX.Jump(tx); indW.Jump(tw) })
			} else {
				c.Post(func() { indX.Set(tx); indW.Set(tw) })
			}
		}
		if !jump {
			x, w = indX.Peek(), indW.Peek()
		}
		if w > 0 {
			p.Fill(ui.Rect{X: r.X + x, Y: lastBounds.Y + lastBounds.H - h, W: w, H: h}, t.Color.Accent, h/2)
		}
	})
}

func validatedField(opts validatedFieldOptions) ui.Element {
	t := tokens()
	var msgEl ui.Element
	f := ui.Field(opts.Label, func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			if opts.Input != nil {
				opts.Input()
			}
			msgEl = stableFieldMessageSlot(opts.Description, opts.Error)
		})
	})
	f.Style(sizeHeightTransition())
	if opts.Error != "" {
		f.Invalid(true)
		if msgEl.Valid() {
			f.ErrorMessage(msgEl)
		}
	} else if opts.Description != "" && msgEl.Valid() {
		f.DescribedBy(msgEl)
	}
	return f.Element
}

func switchField(label, description string, on *bool) ui.Element {
	return labeledSwitchRow(label, description, label, on)
}
func labeledSwitchRow(label, description, switchLabel string, on *bool) ui.Element {
	return labeledSwitchRowDisabled(label, description, switchLabel, "", on, false)
}
func monoField(label, description, placeholder, errMsg string, value *string) ui.Element {
	return monoFieldWithSubmit(label, description, placeholder, errMsg, value, nil)
}

func monoFieldWithSubmit(label, description, placeholder, errMsg string, value *string, onSubmit func()) ui.Element {
	return validatedField(validatedFieldOptions{
		Label:       label,
		Description: description,
		Error:       errMsg,
		Input: func() {
			studioTextBox(value, design.TextBoxOptions{
				Placeholder: placeholder,
				OnSubmit:    onSubmit,
			}).Style(style.Width(style.Fill))
		},
	})
}

func listRow(opts listRowOptions) ui.Element {
	t := tokens()
	radius := opts.Radius
	if radius <= 0 {
		radius = concentricRadius(t.Radius.Inset, t.Space.Rel.Atomic)
	}
	var bgAttr style.Attr
	switch {
	case opts.Selected:
		bgAttr = style.Background(t.Color.AccentSelection)
	case opts.OnClick != nil:
		bgAttr = style.Hover(style.Background(t.Color.SurfaceHover))
	}
	row := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Group), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(radius), bgAttr).Label(opts.Title)
	rowW := containerWidth(row, 0)
	wrapTrailing := opts.Trailing != nil && compactForWidth(rowW, 560)
	if opts.OnClick != nil {
		row.Role(ui.RoleButton).Focusable().OnClick(opts.OnClick)
	}
	var titleEl, subEl ui.Element
	row.Children(func() {
		if opts.Leading != nil {
			opts.Leading()
		}
		ui.Row().Style(style.Grow(1), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			titleEl, subEl = renderListRowTextColumn(opts, wrapTrailing, rowW)
			if opts.Trailing != nil {
				ui.Row().Style(style.MaxWidth(style.Percent(100)), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(opts.Trailing)
			}
		})
	})
	attachListRowTooltips(row, titleEl, subEl, opts)
	return row
}

func renderListRowTextColumn(opts listRowOptions, wrapTrailing bool, rowW float32) (titleEl, subEl ui.Element) {
	t := tokens()
	minTitleW := pick(wrapTrailing, float32(180), float32(140))
	if !opts.BoldTitle && opts.Title != "" {
		boldW := boldStableWidth(opts.Title, t.Type.Body)
		capW := max(minTitleW, rowW*0.55)
		if boldW > minTitleW {
			minTitleW = min(boldW, capW)
		}
	}
	ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(minTitleW), style.MaxWidth(style.Percent(100)), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		titleAttrs := []style.Attr{style.FontSize(t.Type.Body), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true)}
		if opts.Selected || opts.BoldTitle {
			titleAttrs = append(titleAttrs, style.FontWeight(style.Bold))
		}
		titleEl = ui.Text(opts.Title).Style(titleAttrs...)
		if opts.MiddleTruncate {
			titleEl.TruncateMiddle()
		}
		if opts.Subtitle != "" {
			subEl = ui.Text(opts.Subtitle).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true))
			if opts.MiddleTruncate {
				subEl.TruncateMiddle()
			}
		}
	})
	return titleEl, subEl
}

func attachListRowTooltips(row, titleEl, subEl ui.Element, opts listRowOptions) {
	t := tokens()
	titleWeight := 400
	if opts.Selected || opts.BoldTitle {
		titleWeight = 700
	}
	if opts.OnClick != nil {
		var titleCut, subCut ui.Reader[bool]
		if titleEl.Valid() {
			titleCut = titleEl.Truncated()
		}
		if opts.Subtitle != "" && subEl.Valid() {
			subCut = subEl.Truncated()
		}
		ui.Dynamic(func() {
			var tips []string
			if titleCut != nil && titleCut.Get() {
				tips = append(tips, opts.Title)
			}
			if subCut != nil && subCut.Get() {
				tips = append(tips, opts.Subtitle)
			}
			if len(tips) > 0 {
				studioTooltip(row, strings.Join(tips, "\n"))
			}
		})
		return
	}
	studioTooltipIfTruncated(titleEl, opts.Title, opts.Title, t.Type.Body, titleWeight >= 700)
	if opts.Subtitle != "" {
		studioTooltipIfTruncated(subEl, opts.Subtitle, opts.Subtitle, t.Type.Caption, false)
	}
}

func renderKeyValueRow(key, value string, tabular, singleLinePath bool) {
	t := tokens()
	align := style.Start
	if singleLinePath {
		align = style.Center
	}
	row := ui.Row().Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(align), style.Gap(t.Space.Rel.Section), style.Padding(t.Space.Inset.ControlY, 0))
	rowW := containerWidth(row, 0)
	labelW := kvLabelWidthFor(rowW)
	row.Children(func() {
		ui.Box().Style(style.Width(labelW), style.NoShrink(true)).Children(func() {
			ui.Text(key).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		})
		display, valColor := value, t.Color.FgPrimary
		if display == "" {
			display, valColor = tr("common.missing"), t.Color.FgTertiary
		}
		valAttrs := []style.Attr{style.FontSize(t.Type.Body), style.TextColor(valColor), style.Grow(1), style.MinWidth(140)}
		if tabular {
			valAttrs = append(valAttrs, style.FontFeatures("tnum"))
		}
		if singleLinePath {
			valAttrs = append(valAttrs, style.MinWidth(0), style.SingleLine(true))
		}
		val := ui.Text(display).Style(valAttrs...).Selectable()
		if singleLinePath {
			val.TruncateMiddle()
			if value != "" {
				studioTooltipIfTruncated(val, display, value, t.Type.Body, false)
			}
		}
	})
}

func keyValueRow(key, value string, tabular bool) {
	renderKeyValueRow(key, value, tabular, false)
}

func pathKeyValueRow(key, value string) {
	renderKeyValueRow(key, value, false, true)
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
