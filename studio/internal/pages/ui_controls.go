package pages

import (
	"cmp"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"weak"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
)

const (
	selectSearchThreshold      = 6
	defaultMoreMenuMinWidth    = float32(168)
	defaultMoreMenuMaxWidth    = float32(280)
	defaultFactGridMaxCols     = 3
	defaultFactGridMinColWidth = float32(180)
)

// --- Text inputs, validated fields, list rows & key-value rows ---

type validatedFieldOptions struct {
	Label, Description, Error string
	Input                     func()
}

type listRowOptions struct {
	Leading        func()
	Title          string
	Subtitle       string
	SubtitleSignal *ui.Signal[string]
	Trailing       func()
	Radius         float32
	Selected       bool
	BoldTitle      bool
	MiddleTruncate bool
	OnClick        func()
}

func studioTextBox(value *string, opts ...design.TextBoxOptions) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	var o design.TextBoxOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	el := design.TextBox(bindSignal(value, false), o).Style(s.Radius(t.Radius.Control))
	if o.Multiline {
		rightPad := max(t.Space.Inset.ControlX, scrollbarGutter)
		leftInset := t.Space.Inset.ControlX
		if o.LeadingIcon != nil {
			leftInset = t.Space.Scale.S8
		}
		if o.LeadingText != "" {
			leftInset += c.ShapeText(o.LeadingText, s.TextColor(s.Palette.TextMuted), 0).Width + t.Space.Scale.S2
		}
		return el.Style(s.Padding(t.Space.Inset.NestedY, rightPad, t.Space.Inset.NestedY, leftInset))
	}
	if o.LeadingIcon == nil && o.LeadingText == "" {
		return el.Style(s.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlX), s.MinHeight(t.Control.MD))
	}
	return el.Style(s.MinHeight(t.Control.MD))
}

func validatedField(opts validatedFieldOptions) ui.Element {
	t := design.TokensOf()
	var msgEl ui.Element
	f := ui.Field(opts.Label, func() {
		vStack(t.Space.Rel.Atomic, func() {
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

func monoField(label, description, placeholder, errMsg string, value *string) ui.Element {
	return monoFieldWithSubmit(label, description, placeholder, errMsg, value, nil)
}

func monoFieldWithSubmit(label, description, placeholder, errMsg string, value *string, onSubmit func()) ui.Element {
	return validatedField(validatedFieldOptions{
		Label: label, Description: description, Error: errMsg,
		Input: func() {
			studioTextBox(value, design.TextBoxOptions{Placeholder: placeholder, OnSubmit: onSubmit}).Style(s.Width(s.Fill))
		},
	})
}

func listRow(opts listRowOptions) ui.Element {
	t := design.TokensOf()
	rad := pick(opts.Radius > 0, opts.Radius, design.ConcentricRadius(t.Radius.Inset, t.Space.Rel.Atomic))
	var bgAttr s.Attr
	if opts.Selected {
		bgAttr = s.Background(t.Color.AccentSelection)
	} else if opts.OnClick != nil {
		bgAttr = s.Hover(s.Background(t.Color.SurfaceHover))
	}
	row := ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Group), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), s.Radius(rad), bgAttr).Label(opts.Title)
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
		ui.Row().Style(s.Grow(1), s.MinWidth(0), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
			minTitleW := pick(wrapTrailing, float32(180), float32(140))
			if !opts.BoldTitle && opts.Title != "" {
				if bw := boldStableWidth(opts.Title, t.Type.Body); bw > minTitleW {
					minTitleW = min(bw, max(minTitleW, rowW*0.55))
				}
			}
			ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(minTitleW), s.MaxWidth(s.Percent(100)), s.Gap(t.Space.Rel.Atomic)).Children(func() {
				ta := []s.Attr{s.FontSize(t.Type.Body), s.TextColor(t.Color.FgPrimary), s.MinWidth(0), s.SingleLine(true)}
				if opts.Selected || opts.BoldTitle {
					ta = append(ta, s.FontWeight(s.Bold))
				}
				titleEl = ui.Text(opts.Title).Style(ta...)
				if opts.MiddleTruncate {
					titleEl.TruncateMiddle()
				}
				subAttrs := []s.Attr{s.FontSize(t.Type.Caption), s.FontFeatures("tnum"), s.TextColor(t.Color.FgSecondary), s.MinWidth(0), s.SingleLine(true)}
				if opts.SubtitleSignal != nil {
					subEl = ui.Textf("%s", opts.SubtitleSignal).Style(subAttrs...)
				} else if opts.Subtitle != "" {
					subEl = ui.Text(opts.Subtitle).Style(subAttrs...)
				}
				if opts.MiddleTruncate && subEl.Valid() {
					subEl.TruncateMiddle()
				}
			})
			if opts.Trailing != nil {
				ui.Row().Style(s.MaxWidth(s.Percent(100)), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)).Children(opts.Trailing)
			}
		})
	})
	if opts.OnClick != nil {
		var titleCut, subCut ui.Reader[bool]
		if titleEl.Valid() {
			titleCut = titleEl.Truncated()
		}
		if (opts.SubtitleSignal != nil || opts.Subtitle != "") && subEl.Valid() {
			subCut = subEl.Truncated()
		}
		design.TooltipDynamic(row, func() string {
			var tips []string
			if titleCut != nil && titleCut.Get() {
				tips = append(tips, opts.Title)
			}
			if subCut != nil && subCut.Get() {
				sub := opts.Subtitle
				if opts.SubtitleSignal != nil {
					sub = opts.SubtitleSignal.Get()
				}
				if sub != "" {
					tips = append(tips, sub)
				}
			}
			return strings.Join(tips, "\n")
		})
	} else {
		design.TooltipIfTruncated(titleEl, opts.Title, opts.Title, t.Type.Body, opts.Selected || opts.BoldTitle)
		if opts.SubtitleSignal != nil && subEl.Valid() {
			subCut := subEl.Truncated()
			design.TooltipDynamic(subEl, func() string { return pick(subCut.Get(), opts.SubtitleSignal.Get(), "") })
		} else if opts.Subtitle != "" {
			design.TooltipIfTruncated(subEl, opts.Subtitle, opts.Subtitle, t.Type.Caption, false)
		}
	}
	return row
}

func renderKeyValueRow(key, value string, tabular, singleLinePath bool) {
	t := design.TokensOf()
	row := ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Wrap(true), s.Align(pick(singleLinePath, s.Center, s.Start)), s.Gap(t.Space.Rel.Section), s.Padding(t.Space.Inset.ControlY, 0))
	labelW := kvLabelWidthFor(containerWidth(row, 0))
	row.Children(func() {
		ui.Box().Style(s.Width(labelW), s.NoShrink(true)).Children(func() {
			ui.Text(key).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary))
		})
		display, valColor := value, t.Color.FgPrimary
		if display == "" {
			display, valColor = tr("common.missing"), t.Color.FgTertiary
		}
		va := []s.Attr{s.FontSize(t.Type.Body), s.TextColor(valColor), s.Grow(1), s.MinWidth(pick(singleLinePath, float32(0), float32(140)))}
		if tabular {
			va = append(va, s.FontFeatures("tnum"))
		}
		if singleLinePath {
			va = append(va, s.SingleLine(true))
		}
		val := ui.Text(display).Style(va...).Selectable()
		if singleLinePath {
			val.TruncateMiddle()
			if value != "" {
				design.TooltipIfTruncated(val, display, value, t.Type.Body, false)
			}
		}
	})
}
func keyValueRow(key, value string, tabular bool) { renderKeyValueRow(key, value, tabular, false) }
func pathKeyValueRow(key, value string)           { renderKeyValueRow(key, value, false, true) }

func keyValueRowWithIcon(label, value string, mono bool, icon func()) {
	t := design.TokensOf()
	row := ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Section), s.Padding(t.Space.Inset.ControlY, 0))
	labelW := kvLabelWidthFor(containerWidth(row, 0))
	row.Children(func() {
		lblEl := ui.Text(label).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary), s.Width(labelW), s.NoShrink(true), s.SingleLine(true))
		design.TooltipIfTruncated(lblEl, label, label, t.Type.Caption, false)
		ui.Row().Style(s.Grow(1), s.MinWidth(140), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
			if icon != nil {
				ui.Box().Style(s.Width(16), s.Height(16), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(icon)
			}
			attrs := []s.Attr{s.FontSize(t.Type.Body), s.TextColor(t.Color.FgPrimary), s.Grow(1), s.MinWidth(0)}
			if mono {
				attrs = append(attrs, s.FontFeatures("tnum"))
			}
			ui.Text(value).Style(attrs...).Selectable()
		})
	})
}

// --- Phase progress & Tabs ---

type phaseProgressOptions struct {
	Labels   []string
	Current  int
	RowLabel string
	Failed   bool
}

func phaseProgress(o phaseProgressOptions) {
	t := design.TokensOf()
	stepFont := currentTheme().Rem(.86)
	row := ui.Row().Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)).Label(o.RowLabel)
	showConn := !compactForWidth(containerWidth(row, 0), 500)
	row.Children(func() {
		for i, label := range o.Labels {
			if i > 0 && showConn {
				ui.Box().Style(s.Height(2), s.MinWidth(10), s.MaxWidth(28), s.Grow(1), s.Radius(t.Radius.Full), s.Background(pick(i <= o.Current, t.Color.Success.Solid.Alpha(.55), t.Color.BorderDefault)))
			}
			stepNum, labelW := fmt.Sprintf("%d", i+1), boldStableWidth(label, t.Type.Caption)
			pill := ui.Row().Style(s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX, t.Space.Inset.MicroY, t.Space.Inset.MicroY), s.Radius(t.Radius.Full), s.BorderWidth(1), s.BorderColor(s.Transparent))
			switch {
			case i < o.Current:
				pill.Children(func() {
					ui.Box().Style(s.Width(20), s.Height(20), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(t.Color.Success.SubtleBg), s.BorderWidth(1), s.BorderColor(t.Color.Success.Border), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
						design.Icon(remixicon.Check).Style(s.Width(12), s.Height(12), s.TextColor(t.Color.Success.Fg))
					})
					ui.Box().Style(s.MinWidth(labelW)).Children(func() {
						ui.Text(label).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgPrimary), s.SingleLine(true))
					})
				})
			case i == o.Current:
				scale := pick(o.Failed, t.Color.Danger, t.Color.Active)
				pill.Style(s.Background(scale.SubtleBg), s.BorderColor(scale.Border)).Description(trf("common.phase.current", "label", label)).Children(func() {
					circle := ui.Box().Style(s.Width(20), s.Height(20), s.Radius(t.Radius.Full), s.NoShrink(true), s.BorderWidth(1), s.Align(s.Center), s.Justify(s.Center))
					if o.Failed {
						circle.Style(s.Background(scale.Solid), s.BorderColor(s.Transparent)).Children(func() {
							ui.Text(stepNum).Style(s.FontWeight(s.Bold), s.FontSize(stepFont), s.FontFeatures("tnum"), s.TextColor(solidContrastFg(scale.Solid)), s.SingleLine(true))
						})
					} else {
						circle.Style(s.Background(scale.SubtleBg), s.BorderColor(scale.Border)).Children(func() { design.DotLoader(dots.PatternSpinner, 14, scale.Fg, "") })
					}
					ui.Box().Style(s.MinWidth(labelW)).Children(func() {
						ui.Text(label).Style(s.FontWeight(s.Bold), s.FontSize(t.Type.Caption), s.TextColor(scale.Fg), s.SingleLine(true))
					})
				})
			default:
				pill.Children(func() {
					ui.Box().Style(s.Width(20), s.Height(20), s.Radius(t.Radius.Full), s.NoShrink(true), s.Background(t.Color.Sunken), s.BorderWidth(1), s.BorderColor(t.Color.BorderSubtle), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
						ui.Text(stepNum).Style(s.FontSize(stepFont), s.FontFeatures("tnum"), s.TextColor(t.Color.FgTertiary), s.SingleLine(true))
					})
					ui.Box().Style(s.MinWidth(labelW)).Children(func() {
						ui.Text(label).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgTertiary), s.SingleLine(true))
					})
				})
			}
		}
	})
}

func studioUnderlineTabs(selected *int, labels ...string) *ui.TabsParts {
	return studioUnderlineTabsWithReclick(selected, nil, labels...)
}
func (s *viewState) pageUnderlineTabs(selected *int, labels ...string) *ui.TabsParts {
	return studioUnderlineTabsWithReclick(selected, func() { s.pageScroll().ScrollTo(0, 0, ui.Animation{}) }, labels...)
}

func studioUnderlineTabsWithReclick(selected *int, onActiveClick func(), labels ...string) *ui.TabsParts {
	t := design.TokensOf()
	sig := bindSignal(selected, true)
	var tabs *ui.TabsParts
	var active ui.Element
	tabEls := make([]ui.Element, 0, len(labels))
	stripHost := horizontalFadeStrip("tabs-"+strings.Join(labels, "|"), fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
		tabs = ui.TabsBase(sig)
		tabs.List.Style(s.NoShrink(true), s.Gap(t.Space.Rel.Atomic))
		if len(labels) > 0 {
			tabs.List.Label(strings.Join(labels, " / "))
		}
		tabs.List.Children(func() {
			curIdx := sig.Peek()
			for i, label := range labels {
				tab := tabs.Tab()
				tab.Style(
					s.NoShrink(true), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlX),
					s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.TextColor(t.Color.FgSecondary), s.Checked(s.TextColor(t.Color.FgPrimary)),
				).FocusRing(false)
				if onActiveClick != nil {
					idx := i
					tab.OnClick(func() {
						if sig.Peek() == idx {
							onActiveClick()
							return
						}
						sig.Set(idx)
						tabs.List.SetChanged()
					})
				}
				var fv bool
				tab.DrawOver(func(p *ui.Painter, r ui.Rect) {
					if fv {
						p.FocusRing(r, t.Radius.Control)
					}
				})
				ui.Effect(func() { fv = tab.FocusVisible(); tab.Repaint() })
				tab.Children(func() { design.Text(label).Style(s.SingleLine(true)) })
				tabEls = append(tabEls, tab)
				if i == curIdx {
					active = tab
				}
			}
		})
		if len(labels) > 0 {
			attachUnderlineTabIndicator(tabs.List, selected, sig, tabEls)
		}
	})
	ensureSelectedVisible(stripHost, tabs.List, active, "tabs-last-sel", sig.Peek())
	return tabs
}

// --- Checkboxes & Switches ---

func studioCheckbox(checked *bool, label string) ui.Element {
	return design.Checkbox(bindSignal(checked, true), label)
}
func studioSwitch(on *bool, label string, opts ...design.SwitchOptions) ui.Element {
	return design.Switch(bindSignal(on, true), label, opts...)
}
func labeledCheckboxRow(label, description string, checked *bool) ui.Element {
	return labeledCheckboxRowDisabled(label, description, label, "", checked, false)
}

func labeledCheckboxRowDisabled(label, description, checkboxLabel, disabledReason string, checked *bool, disabled bool) ui.Element {
	t, sig := design.TokensOf(), bindSignal(checked, true)
	row := ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Rel.Atomic))
	row.Children(func() {
		cb := design.Checkbox(sig, label).Disabled(disabled)
		if checkboxLabel != "" && checkboxLabel != label {
			cb.Label(checkboxLabel)
		}
		if description != "" {
			desc := prettyText(description).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary), s.PaddingStart(t.Space.Scale.S6))
			if !disabled && checked != nil {
				desc.OnClick(func() { sig.Set(!sig.Peek()) })
			}
		}
	})
	if disabled && disabledReason != "" {
		design.Tooltip(row, disabledReason)
	}
	return row
}

func labeledSwitchRow(label, description, switchLabel string, on *bool) ui.Element {
	return labeledSwitchRowDisabledKeyed("", label, description, switchLabel, "", on, false)
}
func labeledSwitchRowKeyed(key, label, description, switchLabel string, on *bool) ui.Element {
	return labeledSwitchRowDisabledKeyed(key, label, description, switchLabel, "", on, false)
}
func labeledSwitchRowDisabled(label, description, switchLabel, disabledReason string, on *bool, disabled bool) ui.Element {
	return labeledSwitchRowDisabledKeyed("", label, description, switchLabel, disabledReason, on, disabled)
}

func labeledSwitchRowDisabledKeyed(key, label, description, switchLabel, disabledReason string, on *bool, disabled bool) ui.Element {
	t, sig := design.TokensOf(), bindSignal(on, true)
	row := ui.Row().Style(s.Width(s.Fill), s.Align(s.Center), s.Gap(t.Space.Rel.Section))
	row.Children(func() {
		labelCol := ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(t.Space.Rel.Atomic))
		if !disabled && on != nil {
			labelCol.OnClick(func() { sig.Set(!sig.Peek()) })
		}
		labelCol.Children(func() {
			ui.Text(label).Style(s.FontSize(t.Type.Body), s.TextColor(pick(disabled, t.Color.FgTertiary, t.Color.FgPrimary)), s.Pretty(true))
			if description != "" {
				prettyText(description).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary))
			}
		})
		design.Switch(sig, switchLabel, design.SwitchOptions{HideLabel: true, Key: key}).Disabled(disabled)
	})
	if disabled && disabledReason != "" {
		design.Tooltip(row, disabledReason)
	}
	return row
}

// --- Selects, Combobox & Segmented Controls ---

type selectSearchState struct{ query string }

type richSelectOption[T comparable] struct {
	Value    T
	Label    string
	Display  string
	Disabled bool
	Leading  func()
	Trailing func()
}

func selectQueryMatches(query string, fields ...string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	for _, f := range fields {
		if strings.Contains(strings.ToLower(f), q) {
			return true
		}
	}
	return false
}

func studioSelectItemRowFaded(label string, active, disabled bool) (ui.Element, bool) {
	t := design.TokensOf()
	var txt ui.Element
	var overflowed bool
	ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
		txt, overflowed = fadedMenuText(label, t.Type.Body, pick(active, 500, 400), pick(disabled, t.Color.FgTertiary, t.Color.FgPrimary))
		ui.Box().Style(s.Width(14), s.Height(14), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
			if active {
				design.Icon(remixicon.Check).Style(s.Width(14), s.Height(14), s.TextColor(t.Color.Accent)).Role(ui.RoleNone)
			}
		})
	})
	return txt, overflowed
}

func studioSelectNoMatch(query string, total int) {
	t := design.TokensOf()
	msg := tr("common.select.empty")
	if total > 0 && strings.TrimSpace(query) != "" {
		msg = trf("common.select.no_match", "query", strings.TrimSpace(query))
	}
	ui.Box().Style(s.Width(s.Fill), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() {
		prettyText(msg).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary))
	})
}

func attachedExitTransition(el ui.Element, kind design.MotionKind) {
	if !el.Valid() {
		return
	}
	side := design.AttachedSide(el)
	exitAttrs := []s.Attr{s.Opacity(0), s.Scale(0.96)}
	if kind == design.MotionSubmenu && side.DX != 0 {
		exitAttrs = append(exitAttrs, s.X(-side.DX*4))
	} else {
		exitAttrs = append(exitAttrs, s.Y(-pick(side.DY == 0, float32(1), side.DY)*4))
	}
	el.Style(design.ExitTransition(kind, exitAttrs...))
}

type studioSelectParts[T comparable] struct {
	*design.SelectParts[T]
	selected *ui.Signal[T]
	open     *ui.Signal[bool]
	query    *ui.Signal[string]
	reopen   bool
}

func (sel *studioSelectParts[T]) Popup(build func(panel ui.Element)) {
	t := design.TokensOf()
	var activePanel ui.Element
	sel.SelectParts.Popup(func(panel ui.Element) {
		activePanel = panel
		ui.OnCleanup(func() {
			if activePanel == panel {
				activePanel = ui.Element{}
			}
		})
		panel.Lang(uiLang()).Style(
			s.Padding(t.Space.Inset.ControlY), s.Radius(t.Radius.Floating),
			ui.GradientFill(ui.LinearGradient{From: t.Color.Elevated, To: t.Color.Elevated, Angle: 0}),
			s.Background(t.Color.Elevated), s.BorderWidth(1), s.BorderColor(t.Color.BorderDefault), s.TextColor(t.Color.FgPrimary),
		)
		panel = design.ApplyShadow(panel, t.Elevation.MD)
		if build != nil {
			build(panel)
		}
		if sel.reopen {
			attachedExitTransition(panel, design.MotionMenu)
		} else {
			design.AttachedEntrance(panel, design.MotionMenu, 220)
		}
	})
	ui.Effect(func() {
		ui.OnCleanup(func() {
			if sel.open != nil && sel.open.Peek() && activePanel.Valid() {
				activePanel.Style(ui.Animate(nil))
			}
		})
	})
}

func (sel *studioSelectParts[T]) Item(value T) ui.Element {
	el := sel.SelectParts.Item(value)
	guardElementPress(el)
	return el
}

func (sel *studioSelectParts[T]) SearchField(query *string) *ui.TextInputElement {
	return sel.SelectParts.SearchField(bindSignal(query, true))
}

func studioSelect[T comparable](selected *T) *studioSelectParts[T] {
	t := design.TokensOf()
	sig := bindSignal(selected, true)
	open, query, reopen := activeWindowHub().bindSelectState(safeCurrentContext(), selected)
	sel := design.SelectOpen(sig, open)
	sel.Trigger.Style(
		s.MinHeight(max(t.Control.MD, singleLineTextHeight(t.Type.Body)+t.Space.Inset.ControlY*2+4)),
		s.Padding(t.Space.Inset.ControlY, t.Space.Scale.S7, t.Space.Inset.ControlY, t.Space.Inset.ControlX),
		s.Radius(t.Radius.Control),
	)
	parts := &studioSelectParts[T]{SelectParts: sel, selected: sig, open: open, query: query, reopen: reopen}
	ui.Watch(sel.Open, func(isOpen, _ bool) {
		if !isOpen {
			parts.reopen = false
			if query.Peek() != "" {
				query.Set("")
			}
		}
	})
	return parts
}

type studioSelectSpec[T comparable] struct {
	Key       string
	Name      string
	Selected  *T
	Options   []richSelectOption[T]
	MinPopupW float32
	Rich      bool
}

func renderStudioSelect[T comparable](spec studioSelectSpec[T]) {
	t := design.TokensOf()
	sel := studioSelect(spec.Selected)
	if spec.Key != "" {
		sel.Trigger.Key(spec.Key)
	}
	resolveCur := func(v T) (*richSelectOption[T], string, string) {
		for i := range spec.Options {
			if spec.Options[i].Value == v {
				opt := &spec.Options[i]
				return opt, opt.Label, cmp.Or(opt.Display, opt.Label)
			}
		}
		return nil, "", ""
	}
	_, curVal, curDisp := resolveCur(sel.selected.Peek())
	var triggerTxt ui.Element
	sel.Trigger.Style(s.Width(s.Fill), s.MinWidth(0)).Disabled(len(spec.Options) == 0).Label(spec.Name).
		Value(func() string { _, v, _ := resolveCur(sel.selected.Get()); return v }).
		Children(func() {
			if !spec.Rich {
				triggerTxt = ui.Text(func() string { _, _, d := resolveCur(sel.selected.Get()); return d }).Style(s.Grow(1), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
				return
			}
			ui.Dynamic(func() {
				curOpt, lv, ld := resolveCur(sel.selected.Get())
				var el ui.Element
				ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
					if curOpt != nil && curOpt.Leading != nil {
						curOpt.Leading()
					}
					fg := t.Color.FgPrimary
					if curOpt != nil && curOpt.Leading == nil && curOpt.Trailing == nil {
						if zero, ok := any(sel.selected.Peek()).(string); ok && zero == "" {
							fg = t.Color.FgSecondary
						}
					}
					el = ui.Text(ld).Style(s.TextColor(fg), s.Grow(1), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
					if curOpt != nil && curOpt.Trailing != nil {
						curOpt.Trailing()
					}
				})
				tooltipOnParentIfCut(sel.Trigger, el, ld, lv, t.Type.Body)
			})
		})
	if !spec.Rich {
		tooltipOnParentIfCut(sel.Trigger, triggerTxt, curDisp, curVal, t.Type.Body)
	}
	sel.Popup(func(panel ui.Element) {
		size := ui.Current().Size()
		panel.Style(s.MinWidth(spec.MinPopupW), s.MaxWidth(func() float32 {
			return max(spec.MinPopupW, min(max(sel.Trigger.LayoutBounds().W, float32(420)), max(float32(280), size.Get().Width-32)))
		}))
		if len(spec.Options) >= selectSearchThreshold {
			ph := tr("common.select.search_placeholder")
			sel.SelectParts.SearchField(sel.query).Placeholder(ph).Label(spec.Name + " · " + ph)
		}
		verticalFadeScroll("sel-"+spec.Key+"-"+spec.Name, 280, spec.Name, func() {
			ui.Dynamic(func() {
				q, curSel, matched := sel.query.Get(), sel.selected.Get(), 0
				for _, opt := range spec.Options {
					disp := cmp.Or(opt.Display, opt.Label)
					if !selectQueryMatches(q, opt.Label, disp) {
						continue
					}
					matched++
					active := opt.Value == curSel
					item := sel.Item(opt.Value).Label(opt.Label).Disabled(opt.Disabled)
					var overflowed bool
					item.Children(func() {
						if !spec.Rich {
							_, overflowed = studioSelectItemRowFaded(disp, active, opt.Disabled)
							return
						}
						ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
							if opt.Leading != nil {
								opt.Leading()
							}
							_, overflowed = fadedMenuText(disp, t.Type.Body, pick(active, 500, 400), pick(opt.Disabled, t.Color.FgTertiary, t.Color.FgPrimary))
							if opt.Trailing != nil {
								opt.Trailing()
							}
							ui.Box().Style(s.Width(14), s.Height(14), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
								if active {
									design.Icon(remixicon.Check).Style(s.Width(14), s.Height(14), s.TextColor(t.Color.Accent)).Role(ui.RoleNone)
								}
							})
						})
					})
					if overflowed {
						design.Tooltip(item, opt.Label)
					}
				}
				if matched == 0 {
					studioSelectNoMatch(q, len(spec.Options))
				}
			})
		})
	})
}

func fieldWithOptionalStableHint(name, desc string, stable bool, body func()) {
	if !stable {
		f := ui.Field(name, body)
		if desc != "" {
			f.Description(desc)
		}
		return
	}
	var msgEl ui.Element
	f := ui.Field(name, func() {
		vStack(design.TokensOf().Space.Rel.Atomic, func() {
			body()
			msgEl = stableFieldMessageSlot(desc, "")
		})
	})
	if desc != "" && msgEl.Valid() {
		f.DescribedBy(msgEl)
	}
}

type studioSelectFieldSpec[T comparable] struct {
	Key, Name, Description string
	Selected               *T
	Options                []design.NativeSelectOption[T]
	StableHint             bool
}

func studioSelectField[T comparable](spec studioSelectFieldSpec[T]) {
	rich := make([]richSelectOption[T], len(spec.Options))
	for i, o := range spec.Options {
		rich[i] = richSelectOption[T]{Value: o.Value, Label: o.Label, Disabled: o.Disabled}
	}
	fieldWithOptionalStableHint(spec.Name, spec.Description, spec.StableHint, func() {
		renderStudioSelect(studioSelectSpec[T]{Key: spec.Key, Name: spec.Name, Selected: spec.Selected, Options: rich, MinPopupW: 220})
	})
}

func selectField[T comparable](name, description string, selected *T, options []design.NativeSelectOption[T]) {
	studioSelectField(studioSelectFieldSpec[T]{Name: name, Description: description, Selected: selected, Options: options})
}

func richSelectField[T comparable](key, name, description string, selected *T, options []richSelectOption[T]) {
	fieldWithOptionalStableHint(name, description, true, func() {
		renderStudioSelect(studioSelectSpec[T]{Key: key, Name: name, Selected: selected, Options: options, MinPopupW: 240, Rich: true})
	})
}

func disabledSelectFieldStableHint(name, description, placeholder string) {
	t := design.TokensOf()
	fieldWithOptionalStableHint(name, description, true, func() {
		ui.Box().Style(s.Width(s.Fill)).Disabled(true).Children(func() {
			empty := ""
			parts := studioSelect(&empty)
			var txt ui.Element
			parts.Trigger.Style(s.Width(s.Fill), s.MinWidth(0)).Disabled(true).Label(name).Value(placeholder).Children(func() {
				txt = design.Text(placeholder).Style(s.TextColor(t.Color.FgSecondary), s.MinWidth(0), s.SingleLine(true))
			})
			tooltipOnParentIfTruncated(parts.Trigger, txt, placeholder, t.Type.Body, 400)
		})
	})
}

func (v *viewState) engineSelectField(key, name, description string, selected *string, options []design.NativeSelectOption[string]) {
	t := design.TokensOf()
	rich := make([]richSelectOption[string], len(options))
	for i, opt := range options {
		item := richSelectOption[string]{Value: opt.Value, Label: opt.Label, Display: opt.Label, Disabled: opt.Disabled}
		if strings.TrimSpace(opt.Value) != "" {
			hint, backend := v.engineIconHint(opt.Value), v.engineComputeBackendByName(opt.Value)
			item.Leading = func() {
				ui.Box().Style(s.Width(16), s.Height(16), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
					renderBrandEngineIcon(hint, 15, t.Color.FgPrimary)
				})
			}
			if bl := core.ComputeBackendLabel(backend); bl != "" {
				item.Display = strings.TrimPrefix(opt.Label, "["+bl+"] ")
				item.Trailing = func() { computeBackendBadgeCompact(backend) }
			}
		}
		rich[i] = item
	}
	richSelectField(key, name, description, selected, rich)
}

func (v *viewState) modelSelectField(key, name, description string, selected *string, options []design.NativeSelectOption[string]) {
	rich := make([]richSelectOption[string], len(options))
	for i, opt := range options {
		item := richSelectOption[string]{Value: opt.Value, Label: opt.Label, Display: opt.Label, Disabled: opt.Disabled}
		if strings.TrimSpace(opt.Value) != "" {
			hint := strings.TrimSpace(v.modelIconHint(opt.Value) + " " + opt.Label)
			item.Leading = func() {
				ui.Box().Style(s.Width(16), s.Height(16), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() { renderBrandModelIcon(hint, 15) })
			}
		}
		rich[i] = item
	}
	richSelectField(key, name, description, selected, rich)
}

type searchableSelectSpec struct {
	Name, Description, Placeholder, EmptyFormat string
	Options                                     []string
	StableHint                                  bool
}

func searchableSelectField(selected *string, spec searchableSelectSpec) {
	type persistKey struct{ ptr *string }
	type persistState struct {
		query        *ui.Signal[string]
		open, filter bool
		lastSel      string
		activeGen    uint64
	}
	fieldWithOptionalStableHint(spec.Name, spec.Description, spec.StableHint, func() {
		selSig := bindSignal(selected, true)
		var st *persistState
		if selected != nil {
			st = pageWindowState(persistKey{ptr: selected}, func() persistState {
				cur := selSig.Peek()
				return persistState{query: ui.NewSignal(cur), lastSel: cur}
			})
		}
		if st == nil {
			cur := selSig.Peek()
			st = &persistState{query: ui.NewSignal(cur), lastSel: cur}
		}
		st.activeGen++
		gen, reopen, reopenFilter := st.activeGen, st.open, st.filter
		var wp weak.Pointer[ui.Context]
		if c := safeCurrentContext(); c != nil {
			wp = weak.Make(c)
		}
		ui.OnCleanup(func() {
			if st.activeGen != gen {
				return
			}
			clean := func() {
				if st.activeGen == gen {
					st.open, st.filter = false, false
					if st.query.Peek() != st.lastSel {
						st.query.Set(st.lastSel)
					}
				}
			}
			if ctx := wp.Value(); ctx != nil {
				ctx.Post(clean)
			} else {
				clean()
			}
		})
		ui.Watch(selSig.Get, func(v, _ string) {
			if st.activeGen == gen && v != st.lastSel {
				st.lastSel = v
				if st.query.Peek() != v {
					st.query.Set(v)
				}
			}
		})
		ui.Column().Style(s.Width(s.Fill), s.MaxWidth(420)).Children(func() {
			c, t := ui.Current(), design.TokensOf()
			cb := ui.ComboboxBase(st.query)
			cb.Input.Placeholder(spec.Placeholder)
			design.ApplyMaterial(cb.Input.Element, design.MaterialControl).Label(spec.Name).
				Style(s.Width(s.Fill), s.MinHeight(t.Control.MD), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlX), s.Focused(s.BorderColor(t.Color.BorderFocus)))
			if reopen {
				if reopenFilter {
					cb.Suggest()
				} else {
					cb.SetOpen(true)
				}
			}
			var activePanel ui.Element
			cb.Popup(func(panel ui.Element) {
				activePanel = panel
				ui.OnCleanup(func() {
					if activePanel == panel {
						activePanel = ui.Element{}
					}
				})
				popupPad := t.Space.Inset.ControlY
				itemRadius := design.ConcentricRadius(t.Radius.Floating, popupPad)
				size := c.Size()
				design.ApplyMaterial(panel, design.MaterialFloating).Style(
					s.Width(s.Fill), s.MinWidth(260), s.MaxHeight(260), s.Padding(popupPad),
					s.MaxWidth(func() float32 { return max(float32(280), min(float32(520), size.Get().Width-32)) }),
				)
				verticalFadeScroll("combo-"+spec.Name, 248, spec.Name, func() {
					visible := ui.NewMemoFunc(func() []string {
						if !cb.Filtering() {
							return spec.Options
						}
						q := strings.ToLower(strings.TrimSpace(cb.Filter()))
						if q == "" {
							return spec.Options
						}
						var pref, cont []string
						for _, opt := range spec.Options {
							lo := strings.ToLower(opt)
							if strings.HasPrefix(lo, q) {
								pref = append(pref, opt)
							} else if strings.Contains(lo, q) {
								cont = append(cont, opt)
							}
						}
						return append(pref, cont...)
					}, nil)
					vStack(t.Space.Rel.Atomic, func() {
						cb.Empty(func() {
							ui.Text(func() string {
								if len(spec.Options) > 0 {
									return fmt.Sprintf(spec.EmptyFormat, strings.TrimSpace(st.query.Get()))
								}
								return tr("common.select.empty")
							}).Style(s.Pretty(true), s.TextColor(t.Color.FgSecondary), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY))
						})
						ui.For(visible, func(opt string) string { return opt }, func(opt string) {
							item := cb.Item(opt).Label(opt).Style(s.Width(s.Fill), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY), s.Radius(itemRadius), s.Checked(s.Background(t.Color.SurfaceHover))).
								OnClick(func() { selSig.Set(opt) })
							guardElementPress(item)
							var overflowed bool
							item.Children(func() {
								ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
									ui.Box().Style(s.Width(14), s.Height(14), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
										ui.Show(func() bool { return selSig.Get() == opt }, func() {
											design.Icon(remixicon.Check).Style(s.Width(13), s.Height(13), s.TextColor(t.Color.FgPrimary)).Role(ui.RoleNone)
										})
									})
									_, overflowed = fadedMenuText(opt, t.Type.Body, pick(selSig.Peek() == opt, 700, 400), t.Color.FgPrimary)
								})
							})
							if overflowed {
								design.Tooltip(item, opt)
							}
						})
					})
				})
				if reopen {
					attachedExitTransition(panel, design.MotionMenu)
				} else {
					design.AttachedEntrance(panel, design.MotionMenu, 260)
				}
			})
			ui.Effect(func() {
				ui.OnCleanup(func() {
					if (st.activeGen != gen || st.open) && activePanel.Valid() {
						activePanel.Style(ui.Animate(nil))
					}
				})
			})
			ui.Watch(cb.Filtering, func(f, _ bool) {
				if st.activeGen == gen {
					st.filter = f
				}
			})
			ui.Watch(cb.Open, func(open, prev bool) {
				if st.activeGen != gen {
					return
				}
				st.open = open
				if !open {
					st.filter, reopen, reopenFilter = false, false, false
					if prev {
						if cur := selSig.Peek(); st.query.Peek() != cur {
							st.query.Set(cur)
							if cb.Input.Focused() {
								c.Post(cb.Close)
							}
						}
					}
				}
			})
		})
	})
}

func applySegmentedItemBg(item ui.Element, _, disabled bool) {
	t := design.TokensOf()
	border := pick(currentPreferences().HighContrast, t.State.ForKind(design.StateActive), t.Color.BorderSubtle)
	var shadow s.BoxShadow
	if t.Elevation.XS.Color.IsSet() && t.Elevation.XS.Color.A > 0 {
		shadow = s.BoxShadow{X: t.Elevation.XS.X, Y: t.Elevation.XS.Y, Blur: t.Elevation.XS.Blur, Spread: t.Elevation.XS.Spread, Color: t.Elevation.XS.Color}
	}
	applyHoverPressBg(item, s.Transparent, t.Color.Surface.Alpha(.6), t.Color.SurfacePressed, disabled).
		Style(s.BorderWidth(1), s.BorderColor(s.Transparent), s.Checked(s.Background(t.Color.Surface), s.BorderWidth(1), s.BorderColor(border), s.Shadow(shadow)))
}

func styleSegmentedItem(item ui.Element, label string, active, disabled bool, segHeight, itemRadius float32) {
	t := design.TokensOf()
	numOpt := hasDigit(label)
	boldW := cachedMeasureTextWidth(label, t.Type.Body, 600, numOpt)
	item.Style(
		s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center),
		s.MinWidth(float32(math.Ceil(float64(boldW)))+t.Space.Inset.ControlX*2+2), s.MinHeight(segHeight),
		s.Padding(0, t.Space.Inset.ControlX), s.Radius(itemRadius), s.FontWeight(500), s.TextColor(t.Color.FgSecondary),
		s.Checked(s.FontWeight(600), s.TextColor(t.Color.FgPrimary)),
	).Label(label).Disabled(disabled)
	applySegmentedItemBg(item, active, disabled)
	item.Children(func() {
		attrs := []s.Attr{s.SingleLine(true)}
		if numOpt {
			attrs = append(attrs, s.FontFeatures("tnum"))
		}
		ui.Text(label).Style(attrs...)
	})
}

func segmentedControl[T comparable](name string, selected *T, options []design.NativeSelectOption[T]) ui.Element {
	if len(options) == 0 {
		return ui.Element{}
	}
	t, selSig := design.TokensOf(), bindSignal(selected, true)
	indexFor := func(val T) int {
		for i, o := range options {
			if o.Value == val {
				return i
			}
		}
		return 0
	}
	idx := indexFor(selSig.Peek())
	idxSig := ui.NewSignal(idx)
	watchChanges(selSig.Get, func(val, _ T) {
		if next := indexFor(val); idxSig.Peek() != next {
			idxSig.Set(next)
		}
	})
	watchChanges(idxSig.Get, func(i, _ int) {
		if i >= 0 && i < len(options) && !options[i].Disabled && selSig.Peek() != options[i].Value {
			selSig.Set(options[i].Value)
		}
	})
	var trackEl, activeEl ui.Element
	stripHost := horizontalFadeStrip("seg-"+name, fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
		seg := ui.SegmentedBase(idxSig)
		trackEl = seg.Group
		trackRadius, trackPad := t.Radius.Floating, t.Space.Inset.ControlY
		itemRadius, segHeight := design.ConcentricRadius(trackRadius, trackPad), max(float32(20), t.Control.MD-trackPad*2-2)
		seg.Group.Style(
			s.NoShrink(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.MinHeight(t.Control.MD),
			s.Padding(trackPad), s.Radius(trackRadius), s.Background(t.Color.Sunken), s.BorderWidth(1),
			s.BorderColor(pick(currentPreferences().HighContrast, t.Color.BorderStrong, s.Transparent)),
		).Label(name).Children(func() {
			for i, o := range options {
				segEl := seg.Segment()
				styleSegmentedItem(segEl, o.Label, i == idx, o.Disabled, segHeight, itemRadius)
				if i == idx {
					activeEl = segEl
				}
			}
		})
	})
	ensureSelectedVisible(stripHost, trackEl, activeEl, "seg-last", idx)
	return stripHost
}

func segmentedControlNoClamp[T comparable](key, name string, selected *T, options []design.NativeSelectOption[T]) ui.Element {
	if len(options) == 0 {
		return ui.Element{}
	}
	t, selSig := design.TokensOf(), bindSignal(selected, true)
	trackRadius, trackPad := t.Radius.Floating, t.Space.Inset.ControlY
	itemRadius, segHeight := design.ConcentricRadius(trackRadius, trackPad), max(float32(20), t.Control.MD-trackPad*2-2)
	var stateHost, activeEl ui.Element
	curVal := selSig.Peek()
	stripHost := horizontalFadeStrip("segnc-"+key+"-"+name, fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
		stateHost = ui.Box().Style(s.NoShrink(true))
		if key != "" {
			stateHost.Key(key)
		}
		stateHost.Children(func() {
			ui.RadioGroup(func() {
				for _, o := range options {
					item := ui.RadioBase(selSig, o.Value)
					active := curVal == o.Value
					styleSegmentedItem(item, o.Label, active, o.Disabled, segHeight, itemRadius)
					if active {
						activeEl = item
					}
				}
			}).Style(
				s.Direction(s.Horizontal), s.NoShrink(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.MinHeight(t.Control.MD),
				s.Padding(trackPad), s.Radius(trackRadius), s.Background(t.Color.Sunken), s.BorderWidth(1),
				s.BorderColor(pick(currentPreferences().HighContrast, t.Color.BorderStrong, s.Transparent)),
			).Label(name)
		})
	})
	ensureSelectedVisible(stripHost, stateHost, activeEl, "segnc-last", curVal)
	return stripHost
}

func segmentedField[T comparable](name, description string, selected *T, options []design.NativeSelectOption[T]) {
	if len(options) > 0 {
		fieldWithOptionalStableHint(name, description, false, func() { segmentedControl(name, selected, options).Style(s.AlignSelf(s.Start)) })
	}
}
func segmentedFieldStableHint[T comparable](name, description string, selected *T, options []design.NativeSelectOption[T]) {
	if len(options) > 0 {
		fieldWithOptionalStableHint(name, description, true, func() { segmentedControl(name, selected, options).Style(s.AlignSelf(s.Start)) })
	}
}

func contextSpeedTierField(selected *int, maxContext *int64) {
	limit := int64(0)
	if maxContext != nil && *maxContext > 0 {
		limit = *maxContext
	}
	opts := []design.NativeSelectOption[int]{
		{Value: inferyard.ContextSpeed64K, Label: "64K", Disabled: limit > 0 && int64(inferyard.ContextSpeed64K) > limit},
		{Value: inferyard.ContextSpeed128K, Label: "128K", Disabled: limit > 0 && int64(inferyard.ContextSpeed128K) > limit},
		{Value: inferyard.ContextSpeed256K, Label: "256K", Disabled: limit > 0 && int64(inferyard.ContextSpeed256K) > limit},
	}
	desc := pick(limit > 0 && int64(inferyard.ContextSpeed256K) > limit, trf("models.serve.drawer.context_limit", "limit", formatContextTokens(limit)), "")
	segmentedFieldStableHint(tr("speed.select.context_tier"), desc, selected, opts)
}

func multiSelectFilterToolbar(key, label string, query *string, total int, allSelected, noneSelected bool, onSelectAll, onClear func()) {
	if total <= 1 {
		return
	}
	t := design.TokensOf()
	ui.Row().Key(key).Style(s.Width(s.Fill), s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.PaddingTop(t.Space.Inset.ControlY), s.PaddingX(t.Space.Inset.NestedY)).Children(func() {
		if total >= selectSearchThreshold && query != nil {
			ph := tr("common.select.search_placeholder")
			studioTextBox(query, design.TextBoxOptions{LeadingIcon: remixicon.Search(), Placeholder: ph}).Style(s.Grow(1), s.MinWidth(140)).Label(label + " · " + ph)
		} else {
			ui.Box().Style(s.Grow(1))
		}
		if onSelectAll != nil {
			inlineButton(design.ButtonGhost, tr("common.select_all")).Disabled(allSelected).OnClick(onSelectAll)
		}
		if onClear != nil {
			inlineButton(design.ButtonGhost, tr("common.clear_selection")).Disabled(noneSelected).OnClick(onClear)
		}
	})
}

// --- Popovers & More Menu ---

type popoverMotion struct {
	kind  design.MotionKind
	width float32
}
type popoverPanelMeta struct {
	motion       popoverMotion
	animateEnter bool
}

func popoverMotionStore() *map[ui.Element]popoverPanelMeta {
	return pageWindowState("pages.popover_motion", func() map[ui.Element]popoverPanelMeta { return map[ui.Element]popoverPanelMeta{} })
}

func studioPopover(anchor ui.Element, open *bool, motion popoverMotion, build func(panel ui.Element), place ...ui.Placement) {
	studioPopoverKeyed(anchor, open, bindSignal(open, true), motion, build, place...)
}
func studioPopoverSig(anchor ui.Element, open *ui.Signal[bool], motion popoverMotion, build func(panel ui.Element), place ...ui.Placement) {
	studioPopoverKeyed(anchor, open, open, motion, build, place...)
}

func studioPopoverKeyed(anchor ui.Element, owner any, open *ui.Signal[bool], motion popoverMotion, build func(panel ui.Element), place ...ui.Placement) {
	type openKey struct{ owner any }
	type openState struct {
		shown       bool
		activePanel ui.Element
	}
	if open == nil {
		return
	}
	t := design.TokensOf()
	st := pageWindowState(openKey{owner: owner}, func() openState { return openState{} })
	if st != nil {
		reset := func() { st.shown, st.activePanel = false, ui.Element{} }
		if !open.Peek() {
			reset()
		}
		ui.Watch(open.Get, func(v, _ bool) {
			if !v {
				reset()
			}
		})
	}
	ui.Effect(func() {
		if open.Get() {
			design.SuppressTooltipFor(anchor)
		}
	})
	pl := ui.Placement{EdgeMargin: t.Space.Rel.Group}
	if len(place) > 0 {
		pl = place[0]
		if pl.EdgeMargin == 0 {
			pl.EdgeMargin = t.Space.Rel.Group
		}
	}
	ui.PopoverBase(anchor, open, func(panel ui.Element) {
		animateEnter := true
		if st != nil {
			prev := st.activePanel
			animateEnter = !st.shown || (prev.Valid() && prev != panel && prev.LayoutBounds() == (ui.Rect{}))
			if prev.Valid() && prev != panel {
				prev.Style(ui.Animate(nil))
			}
			st.shown, st.activePanel = true, panel
			ui.OnCleanup(func() {
				if st.activePanel == panel {
					st.activePanel = ui.Element{}
				}
			})
		}
		design.ApplyMaterial(
			panel.Lang(uiLang()).Style(s.Direction(s.Vertical), s.Padding(t.Card.Padding), s.Gap(t.Space.Rel.Group), s.Margin(t.Space.Rel.Tight, 0, 0, 0), s.TextColor(t.Color.FgPrimary), s.Overflow(s.Clip)),
			design.MaterialFloating,
		).Style(s.Radius(t.Radius.Surface))
		if store := popoverMotionStore(); store != nil {
			(*store)[panel] = popoverPanelMeta{motion: motion, animateEnter: animateEnter}
			ui.OnCleanup(func() { delete(*store, panel) })
		}
		if build != nil {
			build(panel)
		}
		if animateEnter {
			design.AttachedEntrance(panel, motion.kind, motion.width)
		} else {
			attachedExitTransition(panel, motion.kind)
		}
	}, pl)
	ui.Effect(func() {
		ui.OnCleanup(func() {
			if open.Peek() && st != nil && st.activePanel.Valid() {
				st.activePanel.Style(ui.Animate(nil))
			}
		})
	})
}

func popoverBody(panel ui.Element, fn func()) {
	t := design.TokensOf()
	kind, motionWidth, animateEnter := design.MotionMenu, float32(0), true
	if store := popoverMotionStore(); store != nil {
		if m, ok := (*store)[panel]; ok {
			kind, motionWidth, animateEnter = m.motion.kind, m.motion.width, m.animateEnter
		}
	}
	popW := panel.LayoutBounds().W
	if popW <= 0 {
		popW = motionWidth
	}
	var innerW float32
	if popW > 0 {
		innerW = max(float32(160), popW-t.Card.Padding*2-2)
	}
	side := design.AttachedSide(panel)
	var x, y float32
	if kind == design.MotionSubmenu && side.DX != 0 {
		x = -side.DX * 8
	} else {
		y = -side.DY * 6
	}
	panel.Children(func() {
		body := ui.Column().Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0), s.Gap(t.Space.Rel.Group))
		if animateEnter {
			design.ContentEntrance(body, kind, x, y)
		}
		body.Children(func() { withContainerWidthHint(innerW, fn) })
	})
}

type moreMenuItem struct {
	Label         string
	Icon          func() *ui.SVG
	Danger        bool
	Disabled      bool
	DividerBefore bool
	OnClick       func()
}

type moreMenuOptions struct {
	ID, Tooltip string
	Icon        func() *ui.SVG
	Placement   ui.Placement
	MinWidth    float32
	Compact     bool
	Items       []moreMenuItem
}

func moreMenuButton(opts moreMenuOptions) ui.Element {
	type menuKey struct{ id string }
	type menuState struct{ open *ui.Signal[bool] }
	if len(opts.Items) == 0 {
		return ui.Element{}
	}
	t := design.TokensOf()
	tip := cmp.Or(opts.Tooltip, tr("common.more"))
	key := cmp.Or(opts.ID, tip)
	var openSig *ui.Signal[bool]
	if st := pageWindowState(menuKey{id: key}, func() menuState { return menuState{open: ui.NewSignal(false)} }); st != nil && st.open != nil {
		openSig = st.open
	} else {
		openSig = ui.NewSignal(false)
	}
	sz, iconSz := squareIconButtonSize(), float32(14)
	if opts.Compact {
		sz, iconSz = t.Control.XS, 13
	}
	transparent := s.RGBA(0, 0, 0, 0)
	trigger := cardSquareIconButtonR(nil, tip, cardSquareButtonStyle{
		size: sz, rad: t.Radius.SM, iconSize: iconSz,
		bg: transparent, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
		border: pick(currentPreferences().HighContrast, t.Color.BorderDefault, transparent), hoverBorder: t.Color.BorderDefault, pressedBorder: t.Color.BorderStrong,
		fg: t.Color.FgSecondary, hoverFg: t.Color.FgPrimary,
	})
	trigger.Key("more-menu-btn-" + key).Expanded(openSig).OnClick(func() { openSig.Set(!openSig.Peek()) })
	trigger.Children(func() {
		if opts.Icon != nil {
			design.Icon(opts.Icon).Style(s.Width(iconSz), s.Height(iconSz), s.NoShrink(true), s.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
			return
		}
		hovered := false
		box := ui.Box().Style(s.Width(14), s.Height(14), s.NoShrink(true)).Role(ui.RoleNone)
		trigger.OnHover(func(in bool) { hovered = in; box.Repaint() })
		box.Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 0 || r.H <= 0 {
				return
			}
			col := pick(!p.Disabled() && (hovered || p.Hovered() || p.Pressed()), t.Color.FgPrimary, t.Color.FgSecondary)
			d, rad := float32(2.4), float32(1.2)
			cx, cy := r.X+r.W/2, r.Y+r.H/2-rad
			for _, dx := range [3]float32{-4.2, 0, 4.2} {
				p.Fill(ui.Rect{X: cx + dx - rad, Y: cy, W: d, H: d}, col, rad)
			}
		})
	})
	minW := pick(opts.MinWidth > 0, opts.MinWidth, defaultMoreMenuMinWidth)
	pl := opts.Placement
	if pl.Side == 0 && pl.Align == 0 {
		pl = ui.Placement{Side: ui.SideBottom, Align: s.End, EdgeMargin: t.Space.Rel.Group}
	}
	hasIcon := false
	for _, it := range opts.Items {
		if it.Icon != nil {
			hasIcon = true
			break
		}
	}
	itemRadius := design.ConcentricRadius(t.Radius.Surface, t.Space.Inset.ControlY)
	studioPopoverSig(trigger, openSig, popoverMotion{kind: design.MotionMenu, width: minW}, func(panel ui.Element) {
		panel.Role(ui.RoleMenu).Label(tip).Style(s.Padding(t.Space.Inset.ControlY), s.Gap(t.Space.Scale.Zero), s.MinWidth(minW), s.MaxWidth(defaultMoreMenuMaxWidth))
		popoverBody(panel, func() {
			ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Gap(t.Space.Scale.Zero)).Children(func() {
				for i, item := range opts.Items {
					if item.DividerBefore && i > 0 {
						ui.Box().Style(s.Width(s.Fill), s.Padding(t.Space.Rel.Atomic, t.Space.Inset.NestedY)).Children(func() { cardDivider() })
					}
					fg, iconFg, hovBg, prsBg := t.Color.FgPrimary, t.Color.FgSecondary, t.Color.SurfaceHover, t.Color.SurfacePressed
					if item.Danger {
						fg, iconFg, hovBg, prsBg = t.Color.Danger.Fg, t.Color.Danger.Fg, t.Color.Danger.SubtleBg, t.Color.Danger.Border.Alpha(0.24)
					}
					it := item
					row := ui.ButtonBase().Key(fmt.Sprintf("more-menu-item-%s-%d", key, i)).Role(ui.RoleMenuItem).Label(it.Label).Disabled(it.Disabled).Style(
						s.Width(s.Fill), s.MinWidth(0), s.MinHeight(t.Control.SM), s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
						s.Radius(itemRadius), s.Align(s.Center), s.Justify(s.Start), s.Gap(t.Space.Rel.Tight),
						s.Background(s.Transparent), s.TextColor(fg), s.Hover(s.Background(hovBg)), s.Pressed(s.Background(prsBg)),
						s.Disabled(s.Background(s.Transparent), s.Opacity(0.45)),
					).OnClick(func() {
						if it.Disabled {
							return
						}
						openSig.Set(false)
						if it.OnClick != nil {
							it.OnClick()
						}
						notifyActiveView()
					})
					row.Children(func() {
						if hasIcon {
							ui.Box().Style(s.Width(14), s.Height(14), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
								if it.Icon != nil {
									design.Icon(it.Icon).Style(s.Width(14), s.Height(14), s.TextColor(iconFg)).Role(ui.RoleNone)
								}
							})
						}
						ui.Text(it.Label).Style(s.FontSize(t.Type.Body), s.TextColor(fg), s.Grow(1), s.MinWidth(0), s.SingleLine(true))
					})
				}
			})
		})
	}, pl)
	return trigger
}

// --- Icon Buttons & Header Controls ---

func resolvedHoverBg(c s.Color) s.Color                                { return pick(c.IsSet() && c.A > 0, c, s.Transparent) }
func hoverPressColor(_ ui.Element, rest, _, _ s.Color, _ bool) s.Color { return rest }

func applyHoverPressBg(el ui.Element, rest, hover, pressed s.Color, disabled bool) ui.Element {
	restBg := resolvedHoverBg(rest)
	if disabled {
		return el.Style(s.Background(restBg))
	}
	attrs := []s.Attr{s.Background(restBg)}
	if hover.IsSet() && hover.A > 0 {
		attrs = append(attrs, s.Hover(s.Background(hover)))
	}
	if pressed.IsSet() && pressed.A > 0 {
		attrs = append(attrs, s.Pressed(s.Background(pressed)))
	}
	return el.Style(append(attrs, s.Disabled(s.Background(restBg)))...)
}

func squareIconButtonSize() float32 { return design.TactileButtonMetricsFor(design.SizeMD).Height }
func neutralTactileIconFace() design.TactileVariantTokens {
	return design.TactileSecondaryTokens(ui.Current().Theme().Dark)
}
func headerControlSize() float32 { return squareIconButtonSize() }
func headerIconSize() float32    { return max(float32(15), ui.Current().Theme().Rem(1.25)) }
func iconButtonWithTooltip(tip string, render func() ui.Element) ui.Element {
	return design.WithDisabledTooltip(tip, render)
}

func studioSquareIconButtonRender(label string, vt design.TactileVariantTokens, renderIcon func(b ui.Element, fg s.Color)) ui.Element {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	b := ui.ButtonBase().Style(s.Width(m.Height), s.Height(m.Height), s.NoShrink(true), s.AlignSelf(s.Center), s.Align(s.Center), s.Justify(s.Center))
	if label != "" {
		b.Label(label)
		design.Tooltip(b, label)
	}
	fg, _, _, _ := applyTactileButtonMaterial(b, vt, m)
	renderIcon(b, fg)
	return b
}

func studioSquareIconButton(icon func() *ui.SVG, label string, vt design.TactileVariantTokens) ui.Element {
	return studioSquareIconButtonRender(label, vt, func(b ui.Element, fg s.Color) {
		b.Children(func() {
			design.Icon(icon).Style(s.Width(14), s.Height(14), s.NoShrink(true), s.TextColor(fg)).Role(ui.RoleNone)
		})
	})
}

func outlineIconButton(icon func() *ui.SVG, label string) ui.Element {
	return studioSquareIconButton(icon, label, neutralTactileIconFace())
}
func primaryIconButton(icon func() *ui.SVG, label string) ui.Element {
	return studioSquareIconButton(icon, label, design.TactilePrimaryTokens(ui.Current().Theme().Dark))
}
func dangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	return studioSquareIconButton(icon, label, quietDangerButtonTokens(.10, .18, .45, .62))
}

type cardSquareButtonStyle struct {
	size, rad, iconSize                float32
	bg, hoverBg, pressedBg             s.Color
	border, hoverBorder, pressedBorder s.Color
	fg, hoverFg                        s.Color
}

func cardSquareIconButtonR(icon func() *ui.SVG, label string, st cardSquareButtonStyle) ui.Element {
	attrs := []s.Attr{
		s.Width(st.size), s.Height(st.size), s.NoShrink(true), s.Radius(st.rad),
		s.AlignSelf(s.Center), s.Align(s.Center), s.Justify(s.Center),
		s.Background(resolvedHoverBg(st.bg)), s.BorderWidth(1), s.BorderColor(resolvedHoverBg(st.border)), s.TextColor(st.fg),
	}
	if st.hoverFg.IsSet() && st.hoverFg.A > 0 {
		attrs = append(attrs, s.Hover(s.TextColor(st.hoverFg)), s.Pressed(s.TextColor(st.hoverFg)), s.Disabled(s.TextColor(st.fg)))
	}
	b := ui.ButtonBase().Style(attrs...)
	if label != "" {
		b.Label(label)
		design.Tooltip(b, label)
	}
	design.ApplyDeferredButtonFace(b, st.rad, st.hoverBg, st.pressedBg, st.hoverBorder, st.pressedBorder)
	if icon != nil {
		b.Children(func() {
			design.Icon(icon).Style(s.Width(st.iconSize), s.Height(st.iconSize), s.NoShrink(true), s.TextColor(st.fg)).Role(ui.RoleNone)
		})
	}
	return b
}

func cardSquareIconButton(icon func() *ui.SVG, label string, st cardSquareButtonStyle) ui.Element {
	st.size, st.rad = squareIconButtonSize(), design.TokensOf().Radius.SM
	return cardSquareIconButtonR(icon, label, st)
}

func cardPrimaryIconButton(icon func() *ui.SVG, label string) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	bg, border, fg := t.Color.AccentSubtleBg, t.Color.Accent.Alpha(.28), t.Color.Accent
	if c.Theme().Dark {
		bg, border, fg = t.Color.Accent.Alpha(.16), t.Color.Accent.Alpha(.42), t.Color.Accent.Mix(t.Color.FgPrimary, .42)
	}
	if c.Preferences().HighContrast {
		border, fg = t.Color.Accent, t.Color.FgPrimary
	}
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: bg, hoverBg: t.Color.Accent, pressedBg: t.Color.AccentPressed,
		border: border, hoverBorder: t.Color.Accent, pressedBorder: t.Color.AccentPressed, fg: fg, hoverFg: t.Color.FgOnAccent,
	})
}

func cardGhostIconButton(icon func() *ui.SVG, label string) ui.Element {
	t, trp := design.TokensOf(), s.RGBA(0, 0, 0, 0)
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: trp, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
		border: pick(currentPreferences().HighContrast, t.Color.BorderDefault, trp), hoverBorder: t.Color.BorderDefault, pressedBorder: t.Color.BorderStrong,
		fg: t.Color.FgSecondary, hoverFg: t.Color.FgPrimary,
	})
}

func cardDangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	danger, trp := t.State.Danger, s.RGBA(0, 0, 0, 0)
	fg, border, hovBdr := t.Color.FgSecondary, trp, danger.Alpha(.42)
	if c.Preferences().HighContrast {
		fg, border, hovBdr = danger, danger, danger
	}
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: trp, hoverBg: c.Theme().Surface.Mix(danger, .14), pressedBg: c.Theme().Surface.Mix(danger, .24),
		border: border, hoverBorder: hovBdr, pressedBorder: danger.Alpha(.65), fg: fg, hoverFg: danger,
	})
}

func cardActiveDangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	danger := t.State.Danger
	prsBg := danger.Mix(c.Theme().Text, .14)
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{
		iconSize: 13, bg: c.Theme().Surface.Mix(danger, .10), hoverBg: danger, pressedBg: prsBg,
		border: danger.Alpha(.34), hoverBorder: danger, pressedBorder: prsBg, fg: danger, hoverFg: solidContrastFg(danger),
	})
}

func compactPaginationIconButton(icon func() *ui.SVG, label string) ui.Element {
	t := design.TokensOf()
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{
		iconSize: 14, bg: t.Color.Surface, hoverBg: t.Color.SurfaceHover, pressedBg: t.Color.SurfacePressed,
		border: t.Color.BorderDefault, hoverBorder: t.Color.BorderStrong, pressedBorder: t.Color.BorderStrong,
		fg: t.Color.FgPrimary, hoverFg: t.Color.FgPrimary,
	})
}

func renderRefreshGlyph(size float32, fg s.Color, active bool) {
	if !active {
		design.Icon(remixicon.RefreshCw).Style(s.Width(size), s.Height(size), s.NoShrink(true), s.TextColor(fg)).Role(ui.RoleNone)
		return
	}
	svg := remixicon.RefreshCw()
	ui.Box().Style(s.Width(size), s.Height(size), s.NoShrink(true)).Role(ui.RoleNone).Draw(func(p *ui.Painter, r ui.Rect) {
		if svg == nil || r.W <= 0 || r.H <= 0 {
			return
		}
		col := p.Theme().Text
		if fg.IsSet() && fg.A > 0 {
			col = p.Theme().Resolve(fg)
		}
		if p.ReduceMotion() || design.MotionInstant() {
			p.Icon(svg, r, col)
			return
		}
		p.RepaintNext()
		ms := (p.Now().UnixMilli()%600 + 600) % 600
		p.Transform(ui.Rotation(float32(ms)/600*360).Around(r.X+r.W/2, r.Y+r.H/2), func() { p.Icon(svg, r, col) })
	})
}

func refreshIconButton(label string, active bool) ui.Element {
	return studioSquareIconButtonRender(label, neutralTactileIconFace(), func(b ui.Element, fg s.Color) {
		b.Children(func() { renderRefreshGlyph(14, fg, active) })
	})
}

func headerHeading(title string) ui.Element {
	t := design.TokensOf()
	el := ui.Text(title).Style(s.FontWeight(600), s.FontSize(t.Type.HeaderTitle), s.TextColor(t.Color.FgPrimary), s.SingleLine(true), s.MinWidth(0)).Role(ui.RoleHeading).Level(1).TruncateMiddle()
	design.TooltipIfTruncated(el, title, title, t.Type.HeaderTitle, true)
	return el
}

func headerActionDivider() {
	t := design.TokensOf()
	ui.Box().Style(s.Width(1), s.Height(16), s.NoShrink(true), s.AlignSelf(s.Center), s.Background(t.Color.BorderSubtle), s.Margin(0, t.Space.Rel.Atomic, 0, t.Space.Rel.Atomic))
}

func headerPlainIconButtonBase(label string) (ui.Element, float32) {
	t, trp := design.TokensOf(), s.RGBA(0, 0, 0, 0)
	sz, glyph, rad := headerControlSize(), headerIconSize(), max(t.Radius.SM, t.Radius.Control-2)
	bdr, hovBdr := trp, trp
	if currentPreferences().HighContrast {
		bdr, hovBdr = t.Color.BorderDefault, t.Color.BorderStrong
	}
	return cardSquareIconButtonR(nil, label, cardSquareButtonStyle{
		size: sz, rad: rad, iconSize: glyph, bg: trp, hoverBg: t.Color.FgPrimary.Alpha(0.08), pressedBg: t.Color.FgPrimary.Alpha(0.14),
		border: bdr, hoverBorder: hovBdr, pressedBorder: hovBdr, fg: t.Color.FgSecondary,
	}), glyph
}

func headerPlainIconButton(icon func() *ui.SVG, label string) ui.Element {
	b, glyph := headerPlainIconButtonBase(label)
	b.Children(func() {
		design.Icon(icon).Style(s.Width(glyph), s.Height(glyph), s.NoShrink(true), s.TextColor(design.TokensOf().Color.FgSecondary)).Role(ui.RoleNone)
	})
	return b
}

func headerRefreshIconButton(label string, active bool) ui.Element {
	b, glyph := headerPlainIconButtonBase(label)
	b.Children(func() { renderRefreshGlyph(glyph, design.TokensOf().Color.FgSecondary, active) })
	return b
}

func headerDangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	t, theme := design.TokensOf(), currentTheme()
	danger := t.State.Danger
	bdr, hovBdr := danger.Alpha(.30), danger.Alpha(.55)
	if currentPreferences().HighContrast {
		bdr, hovBdr = danger, danger
	}
	return cardSquareIconButtonR(icon, label, cardSquareButtonStyle{
		size: headerControlSize(), rad: max(t.Radius.SM, t.Radius.Control-2), iconSize: 13,
		bg: theme.Surface.Mix(danger, .10), hoverBg: theme.Surface.Mix(danger, .18), pressedBg: theme.Surface.Mix(danger, .26),
		border: bdr, hoverBorder: hovBdr, pressedBorder: danger, fg: danger, hoverFg: danger,
	})
}

func headerPrimaryCTAButton(icon func() *ui.SVG, visibleLabel, accessibleLabel string) ui.Element {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	b := ui.ButtonBase().Style(s.Height(m.Height), s.NoShrink(true), s.AlignSelf(s.Center), s.Align(s.Center), s.Justify(s.Center)).Label(cmp.Or(accessibleLabel, visibleLabel))
	applyButtonOpticalPaddingWithMetrics(b, m, pick(icon != nil, buttonIconLeading, buttonIconNone))
	fg, _, _, _ := applyTactileButtonMaterial(b, design.TactilePrimaryTokens(ui.Current().Theme().Dark), m)
	b.Children(func() {
		hCenter(m.IconGap, func() {
			if icon != nil {
				design.Icon(icon).Style(s.Width(m.IconSize), s.Height(m.IconSize), s.NoShrink(true), s.TextColor(fg)).Role(ui.RoleNone)
			}
			ui.Text(visibleLabel).Style(s.FontSize(m.LabelSize), s.FontWeight(600), s.SingleLine(true), s.TextColor(fg))
		})
	})
	if accessibleLabel != "" && accessibleLabel != visibleLabel {
		design.Tooltip(b, accessibleLabel)
	}
	return b
}

// --- Fact Grid & Filterable Table ---

type factGridItem struct {
	Label, Value, Subtext, CopyText  string
	ValueNode, Leading               func()
	FullWidth, Monospace, SingleLine bool
	Copyable                         bool
}

type factGridOptions struct {
	MaxCols                     int
	MinColWidth, HintWidth, Gap float32
}

func factGrid(items []factGridItem, opts ...factGridOptions) {
	if len(items) == 0 {
		return
	}
	t := design.TokensOf()
	maxCols, minColW, hintW, gap := defaultFactGridMaxCols, defaultFactGridMinColWidth, float32(0), t.Space.Rel.Group
	if len(opts) > 0 {
		o := opts[0]
		if o.MaxCols > 0 {
			maxCols = o.MaxCols
		}
		if o.MinColWidth > 0 {
			minColW = o.MinColWidth
		}
		hintW = o.HintWidth
		if o.Gap > 0 {
			gap = o.Gap
		}
	}
	host := ui.Box().Style(s.Width(s.Fill), s.MinWidth(0))
	cols := gridColumnsForWidth(containerWidth(host, hintW), minColW, gap, maxCols)
	needsCtrl := func(it factGridItem) bool {
		return it.ValueNode != nil || (it.Copyable && strings.TrimSpace(cmp.Or(it.CopyText, it.Value)) != "")
	}
	rowNeed := make([]bool, len(items))
	if cols <= 1 {
		for i, it := range items {
			rowNeed[i] = needsCtrl(it)
		}
	} else {
		rowStart, colUsed, hasCtrl := 0, 0, false
		flush := func(end int) {
			if hasCtrl {
				for j := rowStart; j < end; j++ {
					rowNeed[j] = true
				}
			}
			rowStart, colUsed, hasCtrl = end, 0, false
		}
		for i, it := range items {
			span := pick(it.FullWidth, cols, 1)
			if colUsed > 0 && colUsed+span > cols {
				flush(i)
			}
			if needsCtrl(it) {
				hasCtrl = true
			}
			colUsed += span
			if colUsed >= cols {
				flush(i + 1)
			}
		}
		flush(len(items))
	}
	host.Children(func() {
		ui.Box().Style(s.Width(s.Fill), s.MinWidth(0), s.Columns(s.Repeat(cols, s.Fr(1))), s.Gap(gap)).Children(func() {
			for i, item := range items {
				cellAttrs := []s.Attr{s.MinWidth(0), s.Gap(t.Space.Rel.Atomic)}
				if item.FullWidth && cols > 1 {
					cellAttrs = append(cellAttrs, s.ColumnSpan(cols))
				}
				valMinH := pick(rowNeed[i], t.Control.XS, float32(0))
				ui.Column().Style(cellAttrs...).Children(func() {
					if item.Label != "" {
						lbl := ui.Text(item.Label).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgTertiary), s.MinWidth(0), s.SingleLine(true))
						design.TooltipIfTruncated(lbl, item.Label, item.Label, t.Type.Caption, false)
					}
					copyTarget := strings.TrimSpace(cmp.Or(item.CopyText, item.Value))
					showCopy := item.Copyable && copyTarget != ""
					inRow := item.Leading != nil || showCopy || valMinH > 0
					renderVal := func() {
						widthAttr := pick(inRow, s.Grow(1), s.Width(s.Fill))
						if item.ValueNode != nil {
							ui.Row().Style(s.MinWidth(0), s.Align(s.Center), s.Justify(s.Start), widthAttr).Children(item.ValueNode)
							return
						}
						disp, fg := item.Value, t.Color.FgPrimary
						if strings.TrimSpace(disp) == "" {
							disp, fg = tr("common.missing"), t.Color.FgTertiary
						}
						va := []s.Attr{s.FontSize(t.Type.Body), s.FontWeight(500), s.TextColor(fg), s.MinWidth(0), widthAttr}
						if item.Monospace || hasDigit(disp) {
							va = append(va, s.FontFeatures("tnum"))
						}
						if item.SingleLine {
							va = append(va, s.SingleLine(true))
						}
						el := ui.Text(disp).Style(va...).Selectable()
						if item.SingleLine {
							el.TruncateMiddle()
							if item.Value != "" {
								design.TooltipIfTruncated(el, disp, item.Value, t.Type.Body, false)
							}
						}
					}
					if !inRow {
						renderVal()
					} else {
						ra := []s.Attr{s.Width(s.Fill), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)}
						if valMinH > 0 {
							ra = append(ra, s.MinHeight(valMinH))
						}
						ui.Row().Style(ra...).Children(func() {
							if item.Leading != nil {
								ui.Box().Style(s.Width(14), s.Height(14), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(item.Leading)
							}
							renderVal()
							if showCopy {
								cl := tr("common.copy")
								if item.Label != "" {
									cl += " " + item.Label
								}
								iconButton(remixicon.Copy, cl, design.IconButtonCompact).Style(s.Width(t.Control.XS), s.Height(t.Control.XS), s.Padding(0)).OnClick(copyStudioTextAction(copyTarget))
							}
						})
					}
					if item.Subtext != "" {
						prettyText(item.Subtext).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary), s.MinWidth(0))
					}
				})
			}
		})
	})
}

func factGridWell(items []factGridItem, opts ...factGridOptions) {
	if len(items) == 0 {
		return
	}
	t := design.TokensOf()
	well := cardInsetWell(ui.Column().Style(s.Width(s.Fill), s.MinWidth(0), s.Padding(t.Space.Inset.NestedX, t.Space.Inset.Surface)))
	innerW := max(float32(160), containerWidth(well, 0)-t.Space.Inset.Surface*2)
	well.Children(func() { withContainerWidthHint(innerW, func() { factGrid(items, opts...) }) })
}

type filterableTableOptions struct {
	SearchPlaceholder, EmptyTitle, EmptyDescription      string
	Query                                                *string
	Filters, Actions, OnClearFilters, EmptyAction, Table func()
	HasActiveFilters                                     bool
	TotalCount, FilteredCount                            int
}

func filterableTable(opts filterableTableOptions) {
	t := design.TokensOf()
	var onClear func()
	if opts.OnClearFilters != nil {
		onClear = func() { opts.OnClearFilters(); notifyActiveView() }
	}
	vStack(t.Space.Rel.Group, func() {
		activeFilter := (opts.Query != nil && *opts.Query != "") || opts.HasActiveFilters
		if opts.Query != nil || opts.Filters != nil || opts.Actions != nil {
			hWrap(t.Space.Rel.Tight, func() {
				if opts.Query != nil {
					searchQueryBox(opts.Query, opts.SearchPlaceholder, 240)
				}
				if opts.Filters != nil {
					opts.Filters()
				}
				if opts.Actions != nil {
					opts.Actions()
				}
				if onClear != nil {
					outlineIconButton(remixicon.X, tr("common.table.clear_filters")).Disabled(!activeFilter).OnClick(onClear)
				}
			})
		}
		ui.Column().Style(s.Width(s.Fill), s.MinHeight(240), s.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
			switch {
			case opts.TotalCount == 0:
				emptyState(emptyStateOptions{Icon: remixicon.Inbox, Title: cmp.Or(opts.EmptyTitle, tr("common.table.empty_title")), Description: opts.EmptyDescription, Surface: emptySunken, Action: opts.EmptyAction})
			case opts.FilteredCount == 0:
				tableNoMatchEmptyState(onClear)
			default:
				if opts.Table != nil {
					opts.Table()
				}
			}
			ui.Box().Style(s.Width(s.Fill), s.MinHeight(captionLineHeight())).Children(func() {
				if opts.TotalCount > 0 && opts.FilteredCount > 0 {
					summary := pick(opts.FilteredCount != opts.TotalCount, trf("common.table.filtered_count", "filtered", opts.FilteredCount, "total", opts.TotalCount), trf("common.table.total_count", "count", opts.TotalCount))
					ui.Text(summary).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary), s.FontFeatures("tnum"))
				}
			})
		})
	})
}

// --- Field validation & file browse helpers ---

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
		if n, err := strconv.ParseInt(pid, 10, 64); err != nil || n <= 0 {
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
	key, titleKey string
	folder        bool
	extensions    []string
}

var (
	browseInstallation = browseSpec{key: "installation", titleKey: "browse.title.installation", extensions: []string{"json"}}
	browseExecutable   = browseSpec{key: "engine-exec", titleKey: "browse.title.executable"}
	browseWorkspace    = browseSpec{key: "workspace", titleKey: "browse.title.workspace", folder: true}
)

func browseFailureText() string             { return l10n.TR("browse.failure") }
func (spec browseSpec) dialogTitle() string { return l10n.TR(spec.titleKey) }
func (s *viewState) canBrowse() bool        { return s.win != nil || s.openDialog != nil }

func (s *viewState) browsePath(value *string, spec browseSpec) {
	open := s.openDialog
	if open == nil {
		if s.win == nil {
			return
		}
		open = mygo.Dialog.Open
	}
	var filters []mygo.FileFilter
	if len(spec.extensions) > 0 {
		filters = []mygo.FileFilter{{Name: "JSON", Extensions: spec.extensions}}
	}
	opts := mygo.OpenDialogOptions{Parent: s.win, Title: spec.dialogTitle(), DefaultPath: *value, Directory: spec.folder, CreateDirectories: spec.folder, Filters: filters}
	apply := func(paths []string, err error) {
		if err != nil {
			setMap(&s.browseFailures, spec.key, browseFailureText())
		} else if len(paths) > 0 {
			delete(s.browseFailures, spec.key)
			*value = paths[0]
		}
	}
	if s.win == nil && s.updateWindow == nil {
		apply(open(opts))
		return
	}
	go func() {
		paths, err := open(opts)
		s.updateViewIfActive(func() { apply(paths, err) })
	}()
}

func (s *viewState) browseError(key, manual string) string {
	return cmp.Or(manual, s.browseFailures[key])
}
