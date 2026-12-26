package pages

import (
	"cmp"
	"fmt"
	"math"
	"net/url"
	"path/filepath"
	"slices"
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
	Leading, Trailing                   func()
	Title, Subtitle                     string
	SubtitleSignal                      *ui.Signal[string]
	Radius                              float32
	Selected, BoldTitle, MiddleTruncate bool
	OnClick                             func()
}

func studioTextBox(value *string, opts ...design.TextBoxOptions) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	var o design.TextBoxOptions
	if len(opts) > 0 {
		o = opts[0]
	}
	el := design.TextBox(bindSignal(value, false), o).Style(s.Radius(t.Radius.Control))
	if o.Multiline {
		leftInset := pick(o.LeadingIcon != nil, t.Space.Scale.S8, t.Space.Inset.ControlX)
		emitIf(o.LeadingText != "", func() {
			leftInset += c.ShapeText(o.LeadingText, s.TextColor(s.Palette.TextMuted), 0).Width + t.Space.Scale.S2
		})
		return el.Style(s.Padding(t.Space.Inset.NestedY, max(t.Space.Inset.ControlX, scrollbarGutter), t.Space.Inset.NestedY, leftInset))
	}
	return el.Style(s.MinHeight(t.Control.MD), styleIf(o.LeadingIcon == nil && o.LeadingText == "", s.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlX)))
}
func validatedField(opts validatedFieldOptions) ui.Element {
	t, msgEl := design.TokensOf(), ui.Element{}
	f := ui.Field(opts.Label, func() {
		vStack(t.Space.Rel.Atomic, func() {
			emitIf(opts.Input != nil, opts.Input)
			msgEl = stableFieldMessageSlot(opts.Description, opts.Error)
		})
	})
	f.Style(sizeHeightTransition())
	if opts.Error != "" {
		f.Invalid(true)
		emitIf(msgEl.Valid(), func() { f.ErrorMessage(msgEl) })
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
			studioTextBox(value, design.TextBoxOptions{Placeholder: placeholder, OnSubmit: onSubmit}).Style(wFill)
		},
	})
}
func listRow(opts listRowOptions) ui.Element {
	t := design.TokensOf()
	rad := pick(opts.Radius > 0, opts.Radius, design.ConcentricRadius(t.Radius.Inset, t.Space.Rel.Atomic))
	bgAttr := pick(opts.Selected, s.Background(t.Color.AccentSelection), styleIf(opts.OnClick != nil, s.Hover(s.Background(t.Color.SurfaceHover))))
	row := ui.Row().Style(fillMin0, s.Align(s.Center), s.Gap(t.Space.Rel.Group), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), s.Radius(rad), bgAttr).Label(opts.Title)
	rowW := containerWidth(row, 0)
	wrapTrailing := opts.Trailing != nil && compactForWidth(rowW, 560)
	emitIf(opts.OnClick != nil, func() { row.Role(ui.RoleButton).Focusable().FocusRingOffset(-2).OnClick(opts.OnClick) })
	var titleEl, subEl ui.Element
	row.Children(func() {
		emitIf(opts.Leading != nil, opts.Leading)
		rowOf(t.Space.Rel.Tight, func() {
			minTitleW := pick(wrapTrailing, float32(180), float32(140))
			if !opts.BoldTitle && opts.Title != "" {
				if bw := boldStableWidth(opts.Title, t.Type.Body); bw > minTitleW {
					minTitleW = min(bw, max(minTitleW, rowW*0.55))
				}
			}
			ui.Column().Style(s.Grow(1), s.Basis(0), s.MinWidth(minTitleW), maxFill, s.Gap(t.Space.Rel.Atomic)).Children(func() {
				titleEl = bodyTxt(opts.Title, t.Color.FgPrimary, singleMin0, styleIf(opts.Selected || opts.BoldTitle, s.FontWeight(s.Bold)))
				emitIf(opts.MiddleTruncate, func() { titleEl.TruncateMiddle() })
				subAttrs := s.Of(s.FontSize(t.Type.Caption), tnumSingle, s.TextColor(t.Color.FgSecondary), s.MinWidth(0))
				if opts.SubtitleSignal != nil {
					subEl = ui.Textf("%s", opts.SubtitleSignal).Style(subAttrs)
				} else if opts.Subtitle != "" {
					subEl = ui.Text(opts.Subtitle).Style(subAttrs)
				}
				emitIf(opts.MiddleTruncate && subEl.Valid(), func() { subEl.TruncateMiddle() })
			})
			emitIf(opts.Trailing != nil, func() { hWrapCenter(t.Space.Rel.Atomic, opts.Trailing).Style(maxFill) })
		}, growMin0, s.Wrap(true))
	})
	if opts.OnClick != nil {
		var titleCut, subCut ui.Reader[bool]
		emitIf(titleEl.Valid(), func() { titleCut = titleEl.Truncated() })
		emitIf((opts.SubtitleSignal != nil || opts.Subtitle != "") && subEl.Valid(), func() { subCut = subEl.Truncated() })
		design.TooltipDynamic(row, func() string {
			var tips []string
			emitIf(titleCut != nil && titleCut.Get(), func() { tips = append(tips, opts.Title) })
			if subCut != nil && subCut.Get() {
				sub := opts.Subtitle
				emitIf(opts.SubtitleSignal != nil, func() { sub = opts.SubtitleSignal.Get() })
				tips = appendNonEmpty(tips, sub)
			}
			return strings.Join(tips, "\n")
		})
	} else {
		tipTrunc(titleEl, opts.Title, t.Type.Body, opts.Selected || opts.BoldTitle)
		if opts.SubtitleSignal != nil && subEl.Valid() {
			subCut := subEl.Truncated()
			design.TooltipDynamic(subEl, func() string { return pick(subCut.Get(), opts.SubtitleSignal.Get(), "") })
		} else if opts.Subtitle != "" {
			tipTrunc(subEl, opts.Subtitle, t.Type.Caption, false)
		}
	}
	return row
}
func renderKeyValueRow(key, value string, tabular, singleLinePath bool) {
	t := design.TokensOf()
	row := ui.Row().Style(fillMin0, s.Wrap(true), s.Align(pick(singleLinePath, s.Center, s.Start)), s.Gap(t.Space.Rel.Section), s.Padding(t.Space.Inset.ControlY, 0))
	labelW := kvLabelWidthFor(containerWidth(row, 0))
	row.Children(func() {
		boxOf(func() { capTxt(key, t.Color.FgSecondary) }, s.Width(labelW), noShrink)
		display, valColor := cmp.Or(value, tr("common.missing")), pick(value != "", t.Color.FgPrimary, t.Color.FgTertiary)
		val := bodyTxt(display, valColor, s.Grow(1), s.MinWidth(pick(singleLinePath, float32(0), float32(140))), styleIf(tabular, s.FontFeatures("tnum")), styleIf(singleLinePath, s.SingleLine(true))).Selectable()
		emitIf(singleLinePath, func() {
			val.TruncateMiddle()
			emitIf(value != "", func() { design.TooltipIfTruncated(val, display, value, t.Type.Body, false) })
		})
	})
}
func keyValueRow(key, value string, tabular bool) { renderKeyValueRow(key, value, tabular, false) }
func pathKeyValueRow(key, value string)           { renderKeyValueRow(key, value, false, true) }
func keyValueRowWithIcon(label, value string, mono bool, icon func()) {
	t := design.TokensOf()
	row := ui.Row().Style(fillMin0, s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Section), s.Padding(t.Space.Inset.ControlY, 0))
	labelW := kvLabelWidthFor(containerWidth(row, 0))
	row.Children(func() {
		tipTrunc(capTxt(label, t.Color.FgSecondary, s.Width(labelW), singleEnd), label, t.Type.Caption, false)
		rowOf(t.Space.Rel.Tight, func() {
			emitIf(icon != nil, func() { centeredSlot(16, 16, icon) })
			bodyTxt(value, t.Color.FgPrimary, growMin0, styleIf(mono, s.FontFeatures("tnum"))).Selectable()
		}, s.Grow(1), s.MinWidth(140))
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
	t, stepFont := design.TokensOf(), currentTheme().Rem(.86)
	row := ui.Row().Style(wFill, s.Wrap(true), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic)).Label(o.RowLabel)
	showConn := !compactForWidth(containerWidth(row, 0), 500)
	row.Children(func() {
		for i, label := range o.Labels {
			emitIf(i > 0 && showConn, func() {
				ui.Box().Style(s.Height(2), s.MinWidth(10), s.MaxWidth(28), s.Grow(1), s.Radius(t.Radius.Full), s.Background(pick(i <= o.Current, t.Color.Success.Solid.Alpha(.55), t.Color.BorderDefault)))
			})
			stepNum, labelW, curScale := fmt.Sprintf("%d", i+1), boldStableWidth(label, t.Type.Caption), pick(o.Failed, t.Color.Danger, t.Color.Active)
			pill := ui.Row().Style(s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.Padding(t.Space.Inset.MicroY, t.Space.Inset.MicroX, t.Space.Inset.MicroY, t.Space.Inset.MicroY), s.Radius(t.Radius.Full), border1(s.Transparent))
			var cBg, cBdr, lblFg s.Color
			var circleBody func()
			switch {
			case i < o.Current:
				cBg, cBdr, lblFg, circleBody = t.Color.Success.SubtleBg, t.Color.Success.Border, t.Color.FgPrimary, func() { svgGlyph(remixicon.Check, 12, t.Color.Success.Fg) }
			case i == o.Current:
				pill.Style(s.Background(curScale.SubtleBg), s.BorderColor(curScale.Border)).Description(trf("common.phase.current", "label", label))
				lblFg = curScale.Fg
				if o.Failed {
					cBg, cBdr, circleBody = curScale.Solid, s.Transparent, func() { txtOf(stepNum, stepFont, solidContrastFg(curScale.Solid), s.FontWeight(s.Bold), tnumSingle) }
				} else {
					cBg, cBdr, circleBody = curScale.SubtleBg, curScale.Border, func() { design.DotLoader(dots.PatternSpinner, 14, curScale.Fg, "") }
				}
			default:
				cBg, cBdr, lblFg, circleBody = t.Color.Sunken, t.Color.BorderSubtle, t.Color.FgTertiary, func() { txtOf(stepNum, stepFont, t.Color.FgTertiary, tnumSingle) }
			}
			pill.Children(func() {
				centeredSlot(20, 20, circleBody).Style(s.Radius(t.Radius.Full), s.Background(cBg), border1(cBdr))
				boxOf(func() { capTxt(label, lblFg, s.SingleLine(true), styleIf(i == o.Current, s.FontWeight(s.Bold))) }, s.MinWidth(labelW))
			})
		}
	})
}
func studioUnderlineTabs(selected *int, labels ...string) *ui.TabsParts {
	return studioUnderlineTabsWithReclick(selected, nil, nil, labels...)
}
func (s *viewState) pageUnderlineTabs(selected *int, labels ...string) *ui.TabsParts {
	return studioUnderlineTabsWithReclick(selected, func() { s.pageScroll().ScrollTo(0, 0, ui.Animation{}) }, nil, labels...)
}
func (s *viewState) pageUnderlineTabsWithChange(selected *int, onChange func(int), labels ...string) *ui.TabsParts {
	return studioUnderlineTabsWithReclick(selected, func() { s.pageScroll().ScrollTo(0, 0, ui.Animation{}) }, onChange, labels...)
}
func studioUnderlineTabsWithReclick(selected *int, onActiveClick func(), onChange func(int), labels ...string) *ui.TabsParts {
	t, sig := design.TokensOf(), bindSignal(selected, true)
	var tabs *ui.TabsParts
	var active ui.Element
	tabEls := make([]ui.Element, 0, len(labels))
	stripHost := horizontalFadeStrip("tabs-"+strings.Join(labels, "|"), fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
		tabs = ui.TabsBase(sig)
		tabs.List.Style(noShrink, s.Gap(t.Space.Rel.Atomic))
		emitIf(len(labels) > 0, func() { tabs.List.Label(strings.Join(labels, " / ")) })
		tabs.List.Children(func() {
			curIdx := sig.Peek()
			for i, label := range labels {
				tab, fv := tabs.Tab(), false
				guardElementPress(tab)
				tab.Style(noShrink, s.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlX), s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.TextColor(t.Color.FgSecondary), s.Checked(s.TextColor(t.Color.FgPrimary))).FocusRing(false)
				emitIf(onActiveClick != nil || onChange != nil, func() {
					idx := i
					tab.OnClick(func() {
						if sig.Peek() == idx {
							callIf(onActiveClick != nil, onActiveClick)
							return
						}
						sig.Set(idx)
						callIf(onChange != nil, func() { onChange(idx) })
						tabs.List.SetChanged()
					})
				})
				tab.DrawOver(func(p *ui.Painter, r ui.Rect) { emitIf(fv, func() { p.FocusRing(r, t.Radius.Control) }) })
				ui.Effect(func() { fv = tab.FocusVisible(); tab.Repaint() })
				tab.Children(func() { design.Text(label).Style(s.SingleLine(true)) })
				tabEls = append(tabEls, tab)
				emitIf(i == curIdx, func() { active = tab })
			}
		})
		emitIf(len(labels) > 0, func() { attachUnderlineTabIndicator(tabs.List, selected, sig, tabEls) })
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
	row := ui.Column().Style(fillMin0, s.Gap(t.Space.Rel.Atomic)).Children(func() {
		cb := design.Checkbox(sig, label).Disabled(disabled)
		emitIf(checkboxLabel != "" && checkboxLabel != label, func() { cb.Label(checkboxLabel) })
		emitIf(description != "", func() {
			desc := prettyText(description).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary), s.PaddingStart(t.Space.Scale.S6))
			emitIf(!disabled && checked != nil, func() { desc.OnClick(func() { sig.Set(!sig.Peek()) }) })
		})
	})
	emitIf(disabled && disabledReason != "", func() { design.Tooltip(row, disabledReason) })
	return row
}
func labeledSwitchRow(label, description, switchLabel string, on *bool) ui.Element {
	return labeledSwitchRowDisabledKeyed("", label, description, switchLabel, "", on, false)
}
func labeledSwitchRowKeyed(key, label, description, switchLabel string, on *bool) ui.Element {
	return labeledSwitchRowDisabledKeyed(key, label, description, switchLabel, "", on, false)
}
func labeledSwitchRowDisabledKeyed(key, label, description, switchLabel, disabledReason string, on *bool, disabled bool) ui.Element {
	t, sig := design.TokensOf(), bindSignal(on, true)
	row := hRow(t.Space.Rel.Section, func() {
		labelCol := ui.Column().Style(growMin0, s.Gap(t.Space.Rel.Atomic))
		emitIf(!disabled && on != nil, func() { labelCol.OnClick(func() { sig.Set(!sig.Peek()) }) })
		labelCol.Children(func() {
			bodyTxt(label, pick(disabled, t.Color.FgTertiary, t.Color.FgPrimary), s.Pretty(true))
			emitIf(description != "", func() { prettyText(description).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary)) })
		})
		design.Switch(sig, switchLabel, design.SwitchOptions{HideLabel: true, Key: key}).Disabled(disabled)
	})
	emitIf(disabled && disabledReason != "", func() { design.Tooltip(row, disabledReason) })
	return row
}

// --- Selects, Combobox & Segmented Controls ---

type selectSearchState struct{ query string }
type richSelectOption[T comparable] struct {
	Value             T
	Label, Display    string
	Disabled          bool
	Leading, Trailing func()
}

func selectQueryMatches(query string, fields ...string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	return q == "" || slices.ContainsFunc(fields, func(f string) bool { return strings.Contains(strings.ToLower(f), q) })
}
func studioSelectItemRowFaded(label string, active, disabled bool) (ui.Element, bool) {
	return renderSelectItemRow(label, active, disabled, nil, nil)
}
func renderSelectItemRow(label string, active, disabled bool, leading, trailing func()) (ui.Element, bool) {
	t, txt, overflowed := design.TokensOf(), ui.Element{}, false
	fillRow(t.Space.Rel.Tight, func() {
		emitIf(leading != nil, leading)
		txt, overflowed = fadedMenuText(label, t.Type.Body, pick(active, 600, 400), pick(disabled, t.Color.FgTertiary, t.Color.FgPrimary))
		emitIf(trailing != nil, trailing)
		centeredSlot(14, 14, func() { emitIf(active, func() { svgGlyph(remixicon.Check, 14, t.Color.Accent) }) })
	})
	return txt, overflowed
}
func dismissGetterOnParentScroll(isOpen func() bool, onDismiss func()) {
	parentScroll := design.ParentScrollState()
	if isOpen == nil || onDismiss == nil || parentScroll == nil {
		return
	}
	type scrollSnap struct {
		open bool
		x, y float32
	}
	var anchorX, anchorY float32
	var anchored bool
	ui.Watch(func() scrollSnap {
		if !isOpen() {
			return scrollSnap{}
		}
		return scrollSnap{open: true, x: parentScroll.X(), y: parentScroll.Y()}
	}, func(cur, prev scrollSnap) {
		if !cur.open {
			anchored = false
			return
		}
		if !prev.open || !anchored {
			anchorX, anchorY, anchored = prev.x, prev.y, true
			if !prev.open {
				anchorX, anchorY = cur.x, cur.y
				return
			}
		}
		if math.Abs(float64(cur.y-anchorY)) > 1 || math.Abs(float64(cur.x-anchorX)) > 1 {
			onDismiss()
		}
	})
}
func selectPopupWidthAttrs(trigger ui.Element, minPopupW, maxCapW float32) s.Attr {
	size := ui.Current().Size()
	var trigSize ui.Reader[ui.Size]
	if trigger.Valid() {
		trigSize = trigger.Size()
	}
	trigW := func() float32 {
		if !trigger.Valid() {
			return 0
		}
		if trigSize != nil {
			if w := trigSize.Get().Width; w > 0 {
				return w
			}
		}
		return pick(trigger.LayoutBounds().W > 0, trigger.LayoutBounds().W, trigger.Bounds().W)
	}
	minW := func() float32 {
		winW := size.Get().Width
		winMax := pick(winW > 0, max(float32(200), winW-32), max(minPopupW, maxCapW))
		return min(winMax, max(minPopupW, trigW()))
	}
	maxW := func() float32 {
		winW := size.Get().Width
		winMax := pick(winW > 0, max(float32(280), winW-32), max(minPopupW, maxCapW))
		return max(minW(), min(max(trigW(), maxCapW), winMax))
	}
	return s.Of(s.MinWidth(minW), s.MaxWidth(maxW))
}
func studioSelectNoMatch(query string, total int) {
	t := design.TokensOf()
	msg := pick(total > 0 && strings.TrimSpace(query) != "", trf("common.select.no_match", "query", strings.TrimSpace(query)), tr("common.select.empty"))
	boxOf(func() { prettyText(msg).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary)) }, wFill, s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))
}
func attachedExitTransition(el ui.Element, kind design.MotionKind) {
	if !el.Valid() {
		return
	}
	side := design.AttachedSide(el)
	offset := pick(kind == design.MotionSubmenu && side.DX != 0, s.X(-side.DX*4), s.Y(-pick(side.DY == 0, float32(1), side.DY)*4))
	el.Style(design.ExitTransition(kind, s.Opacity(0), s.Scale(0.96), offset))
}
func bindPopupPanelLifecycle(panel ui.Element, active *ui.Element, reopen bool, maxH float32, render func()) {
	*active = panel
	ui.OnCleanup(func() { emitIf(*active == panel, func() { *active = ui.Element{} }) })
	emitIf(render != nil, render)
	if reopen {
		attachedExitTransition(panel, design.MotionMenu)
	} else {
		design.AttachedEntrance(panel, design.MotionMenu, maxH)
	}
}

type studioSelectParts[T comparable] struct {
	*design.SelectParts[T]
	selected *ui.Signal[T]
	open     *ui.Signal[bool]
	query    *ui.Signal[string]
	reopen   bool
}

func (sel *studioSelectParts[T]) Popup(build func(panel ui.Element)) {
	activePanel := ui.Element{}
	sel.SelectParts.Popup(func(panel ui.Element) {
		panel.Lang(uiLang())
		bindPopupPanelLifecycle(panel, &activePanel, sel.reopen, 220, func() { emitIf(build != nil, func() { build(panel) }) })
	})
	ui.Effect(func() {
		ui.OnCleanup(func() {
			emitIf(sel.open != nil && sel.open.Peek() && activePanel.Valid(), func() { activePanel.Style(ui.Animate(nil)) })
		})
	})
}
func (sel *studioSelectParts[T]) Item(value T) ui.Element {
	el := sel.SelectParts.Item(value)
	guardElementPress(el)
	return el
}
func (sel *studioSelectParts[T]) SearchField(query *string) *ui.TextInputElement {
	return sel.SelectParts.SearchField(bindSignal(query, false))
}
func studioSelect[T comparable](selected *T) *studioSelectParts[T] {
	return studioSelectSig(selected, bindSignal(selected, true))
}
func studioSelectSig[T comparable](selected *T, sig *ui.Signal[T]) *studioSelectParts[T] {
	t := design.TokensOf()
	open, query, reopen := activeWindowHub().bindSelectState(safeCurrentContext(), selected)
	sel := design.SelectOpen(sig, open)
	guardElementPress(sel.Trigger)
	sel.Trigger.Style(s.MinHeight(max(t.Control.MD, singleLineTextHeight(t.Type.Body)+t.Space.Inset.ControlY*2+4)),
		s.Padding(t.Space.Inset.ControlY, t.Space.Scale.S7, t.Space.Inset.ControlY, t.Space.Inset.ControlX), s.Radius(t.Radius.Control))
	parts := &studioSelectParts[T]{sel, sig, open, query, reopen}
	dismissGetterOnParentScroll(open.Get, func() { open.Set(false) })
	ui.Watch(sel.Open, func(isOpen, _ bool) {
		if !isOpen {
			parts.reopen = false
			emitIf(query.Peek() != "", func() { query.Set("") })
		}
	})
	return parts
}

type studioSelectSpec[T comparable] struct {
	Key, Name string
	Selected  *T
	Options   []richSelectOption[T]
	MinPopupW float32
	Rich      bool
}

func styleSelectTriggerButton(trigger ui.Element, open *ui.Signal[bool], minH float32) {
	c := ui.Current()
	chev := remixicon.ChevronDown()
	chevRot := ui.NewAnimated(pick(open.Peek(), float32(180), float32(0)), ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonColorDuration), Ease: design.MotionEaseOut})
	ui.Watch(open.Get, func(isOpen, _ bool) {
		target := pick(isOpen, float32(180), float32(0))
		if design.MotionAnimated() {
			chevRot.Set(target)
		} else {
			chevRot.Jump(target)
		}
	})
	ui.Effect(func() {
		_ = chevRot.Get()
		trigger.Repaint()
	})
	trigger.Style(s.Dynamic(func() s.Attr {
		t := design.TokensOf()
		hc, isOpen := c.Preferences().HighContrast, open.Get()
		restBdr := pick(isOpen, pick(hc, t.Color.Accent, t.Color.BorderStrong), t.Color.BorderDefault)
		hovBdr := pick(isOpen, restBdr, t.Color.BorderStrong)
		restBg := pick(isOpen && !hc, t.Color.SurfaceHover.Mix(t.Color.Surface, .55), t.Color.Surface)
		sh := s.Shadow(s.BoxShadow{})
		if !hc && t.Elevation.XS.Color.A > 0 {
			sh = s.Shadow(s.BoxShadow{X: t.Elevation.XS.X, Y: t.Elevation.XS.Y, Blur: t.Elevation.XS.Blur, Spread: t.Elevation.XS.Spread, Color: t.Elevation.XS.Color})
		}
		attrs := []s.Attr{
			s.MinHeight(minH),
			s.Padding(t.Space.Inset.ControlY, t.Space.Scale.S7, t.Space.Inset.ControlY, t.Space.Inset.ControlX),
			s.Radius(t.Radius.Control),
			s.Justify(s.Start),
			s.Background(restBg),
			s.TextColor(t.Color.FgPrimary),
			s.BorderWidth(1),
			s.BorderColor(restBdr),
			sh,
			s.Hover(s.Background(t.Color.SurfaceHover), s.BorderColor(hovBdr)),
			s.Pressed(s.Background(t.Color.SurfacePressed), s.BorderColor(t.Color.BorderStrong)),
			s.Disabled(s.Background(t.Color.Surface), s.BorderColor(t.Color.BorderSubtle), s.Opacity(0.45)),
		}
		if !design.MotionInstant() {
			attrs = append(attrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonColorDuration), Ease: design.MotionEaseOut}, Colors: true}))
		}
		return s.Of(attrs...)
	})).DrawOver(func(p *ui.Painter, r ui.Rect) {
		if chev == nil || r.W <= 0 || r.H <= 0 {
			return
		}
		th := p.Theme()
		sz := min(float32(14), max(float32(12), th.Rem(1.1)))
		iconR := ui.Rect{X: r.X + r.W - th.Space(2) - sz, Y: r.Y + (r.H-sz)/2, W: sz, H: sz}
		fg := pick(p.Disabled(), th.Text.Alpha(.38), pick(open.Peek() || p.Hovered() || p.Pressed(), th.Text, th.TextMuted))
		if deg := chevRot.Peek(); deg > 0.5 {
			p.Transform(ui.Rotation(deg).Around(iconR.X+iconR.W/2, iconR.Y+iconR.H/2), func() {
				p.Icon(chev, iconR, fg)
			})
			return
		}
		p.Icon(chev, iconR, fg)
	})
}

func popoverSearchInput(key string, query *ui.Signal[string], placeholder, ariaLabel string, focusDown, focusUp, onEnter, onEscape func()) ui.Element {
	in := design.TextBox(query, design.TextBoxOptions{
		LeadingIcon: remixicon.Search(),
		Placeholder: placeholder,
	})
	emitIf(key != "", func() { in.Key(key) })
	emitIf(ariaLabel != "", func() { in.Label(ariaLabel) })
	in.Style(s.Dynamic(func() s.Attr {
		t := design.TokensOf()
		itemRad := design.ConcentricRadius(t.Radius.Surface, t.Space.Inset.ControlY)
		return s.Of(
			wFill,
			s.MinHeight(t.Control.SM),
			s.Background(t.Color.Sunken),
			s.BorderWidth(1),
			s.BorderColor(t.Color.BorderSubtle),
			s.Focused(s.BorderColor(t.Color.Accent)),
			s.Radius(itemRad),
			s.Margin(0, 0, t.Space.Rel.Atomic, 0),
		)
	})).AutoFocus().OnKey(func(k ui.KeyEvent) bool {
		if k.Mods != 0 {
			return false
		}
		switch k.Key {
		case ui.KeyDown:
			emitIf(focusDown != nil, focusDown)
			return true
		case ui.KeyUp:
			emitIf(focusUp != nil, focusUp)
			return true
		case ui.KeyEnter:
			if onEnter != nil {
				onEnter()
				return true
			}
		case ui.KeyEscape:
			if onEscape != nil {
				onEscape()
				return true
			}
		}
		return false
	})
	return in
}

func renderSearchableStudioSelect[T comparable](spec studioSelectSpec[T]) {
	t := design.TokensOf()
	selSig := bindSignal(spec.Selected, true)
	open, query, reopen := activeWindowHub().bindSelectState(safeCurrentContext(), spec.Selected)
	resolveCur := func(v T) (*richSelectOption[T], string, string) {
		for i := range spec.Options {
			if spec.Options[i].Value == v {
				opt := &spec.Options[i]
				return opt, opt.Label, cmp.Or(opt.Display, opt.Label)
			}
		}
		return nil, "", ""
	}
	_, curVal, curDisp := resolveCur(selSig.Peek())
	minH := max(t.Control.MD, singleLineTextHeight(t.Type.Body)+t.Space.Inset.ControlY*2+4)
	trigger := ui.ButtonBase().Role(ui.RolePopUpButton).Style(fillMin0, s.Align(s.Center)).
		Disabled(len(spec.Options) == 0).Label(spec.Name).
		Value(func() string { _, v, _ := resolveCur(selSig.Get()); return v }).
		Expanded(open.Get)
	emitIf(spec.Key != "", func() { trigger.Key(spec.Key) })
	guardElementPress(trigger)
	styleSelectTriggerButton(trigger, open, minH)
	trigger.OnClick(func() { open.Set(!open.Peek()) }).OnKey(func(k ui.KeyEvent) bool {
		if k.Mods == 0 && (k.Key == ui.KeyDown || k.Key == ui.KeyUp) && !open.Peek() {
			open.Set(true)
			return true
		}
		return false
	})
	var triggerTxt ui.Element
	trigger.Children(func() {
		if !spec.Rich {
			triggerTxt = ui.Text(func() string { _, _, d := resolveCur(selSig.Get()); return d }).Style(growMin0, s.SingleLine(true)).TruncateMiddle()
			return
		}
		ui.Dynamic(func() {
			curOpt, lv, ld := resolveCur(selSig.Get())
			var el ui.Element
			fillRow(t.Space.Rel.Tight, func() {
				emitIf(curOpt != nil && curOpt.Leading != nil, func() { curOpt.Leading() })
				fg := t.Color.FgPrimary
				if curOpt != nil && curOpt.Leading == nil && curOpt.Trailing == nil {
					if zero, ok := any(selSig.Peek()).(string); ok && zero == "" {
						fg = t.Color.FgSecondary
					}
				}
				el = ui.Text(ld).Style(s.TextColor(fg), growMin0, s.SingleLine(true)).TruncateMiddle()
				emitIf(curOpt != nil && curOpt.Trailing != nil, func() { curOpt.Trailing() })
			})
			tooltipOnParentIfCut(trigger, el, ld, lv, t.Type.Body)
		})
	})
	emitIf(!spec.Rich, func() { tooltipOnParentIfCut(trigger, triggerTxt, curDisp, curVal, t.Type.Body) })

	dismissGetterOnParentScroll(open.Get, func() { open.Set(false) })
	ui.Watch(open.Get, func(isOpen, _ bool) {
		if !isOpen {
			reopen = false
			emitIf(query.Peek() != "", func() { query.Set("") })
		}
	})

	var activePanel ui.Element
	ui.PopoverBase(trigger, open, func(panel ui.Element) {
		dark, hc := ui.Current().Theme().Dark, currentPreferences().HighContrast
		panel.Lang(uiLang()).Role(ui.RoleListBox).Label(spec.Name).Style(
			s.Direction(s.Vertical),
			s.Padding(t.Space.Inset.ControlY),
			s.Background(t.Color.Elevated),
			s.Radius(t.Radius.Surface),
			border1(pick(hc, t.Color.BorderStrong, t.Color.BorderDefault)),
			design.FloatingMenuShadow(dark, hc),
			s.TextColor(t.Color.FgPrimary),
			selectPopupWidthAttrs(trigger, spec.MinPopupW, 420),
		)
		bindPopupPanelLifecycle(panel, &activePanel, reopen, 220, func() {
			var visEls []ui.Element
			var visVals []T
			var searchIn ui.Element
			closeToTrigger := func() { open.Set(false); trigger.Focus() }
			selectVal := func(v T) {
				selSig.Set(v)
				closeToTrigger()
			}
			focusAt := func(idx int) {
				if idx >= 0 && idx < len(visEls) && visEls[idx].Valid() {
					visEls[idx].Focus()
				}
			}
			ph := tr("common.select.search_placeholder")
			searchIn = popoverSearchInput(
				"sel-search-"+cmp.Or(spec.Key, spec.Name),
				query,
				ph,
				spec.Name+" · "+ph,
				func() { focusAt(0) },
				func() { focusAt(len(visEls) - 1) },
				func() { emitIf(len(visVals) > 0, func() { selectVal(visVals[0]) }) },
				closeToTrigger,
			)
			emitIf(reopen, func() { searchIn.Focus() })
			itemRad := design.ConcentricRadius(t.Radius.Surface, t.Space.Inset.ControlY)
			menuVerticalFadeScroll("sel-"+spec.Key+"-"+spec.Name, 280, spec.Name, func() {
				ui.Dynamic(func() {
					q, curSel, matched := query.Get(), selSig.Get(), 0
					visEls, visVals = visEls[:0], visVals[:0]
					for _, opt := range spec.Options {
						disp := cmp.Or(opt.Display, opt.Label)
						if !selectQueryMatches(q, opt.Label, disp) {
							continue
						}
						matched++
						o := opt
						active, overflowed := o.Value == curSel, false
						optIdx := len(visEls)
						itemAttrs := []s.Attr{
							fillMin0,
							s.MinHeight(t.Control.MD),
							s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY),
							s.Radius(itemRad),
							s.Align(s.Center),
							s.Justify(s.Start),
							s.Background(pick(active, t.Color.AccentSelection, s.Transparent)),
							s.TextColor(t.Color.FgPrimary),
							s.Hover(s.Background(pick(active, t.Color.AccentSelection, t.Color.SurfaceHover))),
							s.Focused(s.Background(pick(active, t.Color.AccentSelection, t.Color.SurfaceHover))),
							s.Pressed(s.Background(t.Color.SurfacePressed)),
							s.Disabled(s.Background(s.Transparent), s.Opacity(0.45)),
						}
						if !design.MotionInstant() {
							itemAttrs = append(itemAttrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonColorDuration), Ease: design.MotionEaseOut}, Colors: true}))
						}
						item := ui.ButtonBase().Role(ui.RoleOption).Label(o.Label).Disabled(o.Disabled).Checked(active).Style(itemAttrs...)
						guardElementPress(item)
						if !o.Disabled {
							item.OnClick(func() { selectVal(o.Value) }).OnKey(func(k ui.KeyEvent) bool {
								if k.Mods != 0 {
									return false
								}
								switch k.Key {
								case ui.KeyDown:
									focusAt(min(len(visEls)-1, optIdx+1))
									return true
								case ui.KeyUp:
									if optIdx == 0 && searchIn.Valid() {
										searchIn.Focus()
									} else {
										focusAt(optIdx - 1)
									}
									return true
								case ui.KeyEscape:
									closeToTrigger()
									return true
								case ui.KeyTab:
									open.Set(false)
									return false
								}
								return false
							})
							visEls = append(visEls, item)
							visVals = append(visVals, o.Value)
						}
						item.Children(func() {
							_, overflowed = renderSelectItemRow(disp, active, o.Disabled, pick(spec.Rich, o.Leading, nil), pick(spec.Rich, o.Trailing, nil))
						})
						emitIf(overflowed, func() { design.Tooltip(item, o.Label) })
					}
					emitIf(matched == 0, func() { studioSelectNoMatch(q, len(spec.Options)) })
				})
			})
		})
	}, ui.Placement{Offset: t.Space.Rel.Atomic, EdgeMargin: t.Space.Rel.Group, SwallowOutside: true})
	ui.Effect(func() {
		ui.OnCleanup(func() {
			emitIf(open.Peek() && activePanel.Valid(), func() { activePanel.Style(ui.Animate(nil)) })
		})
	})
}

func renderStudioSelect[T comparable](spec studioSelectSpec[T]) {
	if len(spec.Options) >= selectSearchThreshold {
		renderSearchableStudioSelect(spec)
		return
	}
	t, sel := design.TokensOf(), studioSelect(spec.Selected)
	emitIf(spec.Key != "", func() { sel.Trigger.Key(spec.Key) })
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
	sel.Trigger.Style(fillMin0).Disabled(len(spec.Options) == 0).Label(spec.Name).
		Value(func() string { _, v, _ := resolveCur(sel.selected.Get()); return v }).Children(func() {
		if !spec.Rich {
			triggerTxt = ui.Text(func() string { _, _, d := resolveCur(sel.selected.Get()); return d }).Style(growMin0, s.SingleLine(true)).TruncateMiddle()
			return
		}
		ui.Dynamic(func() {
			curOpt, lv, ld := resolveCur(sel.selected.Get())
			var el ui.Element
			fillRow(t.Space.Rel.Tight, func() {
				emitIf(curOpt != nil && curOpt.Leading != nil, func() { curOpt.Leading() })
				fg := t.Color.FgPrimary
				if curOpt != nil && curOpt.Leading == nil && curOpt.Trailing == nil {
					if zero, ok := any(sel.selected.Peek()).(string); ok && zero == "" {
						fg = t.Color.FgSecondary
					}
				}
				el = ui.Text(ld).Style(s.TextColor(fg), growMin0, s.SingleLine(true)).TruncateMiddle()
				emitIf(curOpt != nil && curOpt.Trailing != nil, func() { curOpt.Trailing() })
			})
			tooltipOnParentIfCut(sel.Trigger, el, ld, lv, t.Type.Body)
		})
	})
	emitIf(!spec.Rich, func() { tooltipOnParentIfCut(sel.Trigger, triggerTxt, curDisp, curVal, t.Type.Body) })
	sel.Popup(func(panel ui.Element) {
		panel.Style(selectPopupWidthAttrs(sel.Trigger, spec.MinPopupW, 420))
		emitIf(len(spec.Options) >= selectSearchThreshold, func() {
			ph := tr("common.select.search_placeholder")
			sel.SelectParts.SearchField(sel.query).Placeholder(ph).Label(spec.Name + " · " + ph)
		})
		menuVerticalFadeScroll("sel-"+spec.Key+"-"+spec.Name, 280, spec.Name, func() {
			ui.Dynamic(func() {
				q, curSel, matched := sel.query.Get(), sel.selected.Get(), 0
				for _, opt := range spec.Options {
					disp := cmp.Or(opt.Display, opt.Label)
					if !selectQueryMatches(q, opt.Label, disp) {
						continue
					}
					matched++
					active, overflowed := opt.Value == curSel, false
					item := sel.Item(opt.Value).Label(opt.Label).Disabled(opt.Disabled)
					item.Children(func() {
						_, overflowed = renderSelectItemRow(disp, active, opt.Disabled, pick(spec.Rich, opt.Leading, nil), pick(spec.Rich, opt.Trailing, nil))
					})
					emitIf(overflowed, func() { design.Tooltip(item, opt.Label) })
				}
				emitIf(matched == 0, func() { studioSelectNoMatch(q, len(spec.Options)) })
			})
		})
	})
}
func fieldWithOptionalStableHint(name, desc string, stable bool, body func()) {
	if !stable {
		f := ui.Field(name, body)
		emitIf(desc != "", func() { f.Description(desc) })
		return
	}
	var msgEl ui.Element
	f := ui.Field(name, func() {
		vStack(design.TokensOf().Space.Rel.Atomic, func() { body(); msgEl = stableFieldMessageSlot(desc, "") })
	})
	emitIf(desc != "" && msgEl.Valid(), func() { f.DescribedBy(msgEl) })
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
		boxOf(func() {
			empty := ""
			parts, txt := studioSelect(&empty), ui.Element{}
			parts.Trigger.Style(fillMin0).Disabled(true).Label(name).Value(placeholder).Children(func() { txt = design.Text(placeholder).Style(s.TextColor(t.Color.FgSecondary), singleMin0) })
			tooltipOnParentIfTruncated(parts.Trigger, txt, placeholder, t.Type.Body, 400)
		}, wFill).Disabled(true)
	})
}
func (v *viewState) engineSelectField(key, name, description string, selected *string, options []design.NativeSelectOption[string]) {
	t, rich := design.TokensOf(), make([]richSelectOption[string], len(options))
	for i, opt := range options {
		item := richSelectOption[string]{Value: opt.Value, Label: opt.Label, Display: opt.Label, Disabled: opt.Disabled}
		if strings.TrimSpace(opt.Value) != "" {
			hint, backend := v.engineIconHint(opt.Value), v.engineComputeBackendByName(opt.Value)
			item.Leading = func() { centeredSlot(16, 16, func() { renderBrandEngineIcon(hint, 15, t.Color.FgPrimary) }) }
			if bl := core.ComputeBackendLabel(backend); bl != "" {
				item.Display, item.Trailing = strings.TrimPrefix(opt.Label, "["+bl+"] "), func() { computeBackendBadgeCompact(backend) }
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
			hint := cmp.Or(v.modelIconHint(opt.Value), v.modelIconHint(opt.Label))
			item.Leading = func() { centeredSlot(16, 16, func() { renderBrandModelIcon(hint, 15) }) }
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
		query                 *ui.Signal[string]
		open, filter, focused bool
		lastSel               string
		activeGen             uint64
	}
	fieldWithOptionalStableHint(spec.Name, spec.Description, spec.StableHint, func() {
		selSig := bindSignal(selected, true)
		initSt := func() persistState { cur := selSig.Peek(); return persistState{query: ui.NewSignal(cur), lastSel: cur} }
		var st *persistState
		if selected != nil {
			st = pageStateOr(persistKey{selected}, initSt)
		} else {
			v := initSt()
			st = &v
		}
		st.activeGen++
		gen, reopen, reopenFilter, wasFocused := st.activeGen, st.open, st.filter, st.focused
		var wp weak.Pointer[ui.Context]
		if c := safeCurrentContext(); c != nil {
			wp = weak.Make(c)
		}
		ui.OnCleanup(func() {
			emitIf(st.activeGen == gen, func() {
				postOrRun(wp, func() {
					if st.activeGen == gen {
						st.open, st.filter = false, false
						emitIf(st.query.Peek() != st.lastSel, func() { st.query.Set(st.lastSel) })
					}
				})
			})
		})
		ui.Watch(selSig.Get, func(v, _ string) {
			if st.activeGen == gen && v != st.lastSel {
				st.lastSel = v
				emitIf(st.query.Peek() != v, func() { st.query.Set(v) })
			}
		})
		ui.Column().Style(wFill, s.MaxWidth(420)).Children(func() {
			c, t := ui.Current(), design.TokensOf()
			cb := ui.ComboboxBase(st.query)
			cb.Input.Placeholder(spec.Placeholder)
			cb.Input.Element.Key("searchable-select-" + spec.Name).OnFocus(func(in bool) {
				emitIf(st.activeGen == gen, func() { st.focused = in })
			})
			chev := remixicon.ChevronDown()
			chevRot := ui.NewAnimated(pick(ui.Untrack(cb.Open), float32(180), float32(0)), ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonColorDuration), Ease: design.MotionEaseOut})
			ui.Watch(cb.Open, func(isOpen, _ bool) {
				target := pick(isOpen, float32(180), float32(0))
				if design.MotionAnimated() {
					chevRot.Set(target)
				} else {
					chevRot.Jump(target)
				}
			})
			ui.Effect(func() {
				_ = chevRot.Get()
				cb.Input.Element.Repaint()
			})
			cb.Input.Element.Label(spec.Name).Style(s.Dynamic(func() s.Attr {
				dt := design.TokensOf()
				hc, isOpen := c.Preferences().HighContrast, cb.Open()
				restBdr := pick(isOpen, pick(hc, dt.Color.Accent, dt.Color.BorderStrong), dt.Color.BorderDefault)
				sh := s.Shadow(s.BoxShadow{})
				if !hc && dt.Elevation.XS.Color.A > 0 {
					sh = s.Shadow(s.BoxShadow{X: dt.Elevation.XS.X, Y: dt.Elevation.XS.Y, Blur: dt.Elevation.XS.Blur, Spread: dt.Elevation.XS.Spread, Color: dt.Elevation.XS.Color})
				}
				attrs := []s.Attr{
					wFill, s.MinHeight(dt.Control.MD),
					s.Padding(dt.Space.Inset.NestedY, dt.Space.Scale.S7, dt.Space.Inset.NestedY, dt.Space.Inset.ControlX),
					s.Radius(dt.Radius.Control), s.Background(dt.Color.Surface),
					border1(restBdr), sh,
					s.Hover(s.BorderColor(pick(isOpen, restBdr, dt.Color.BorderStrong))),
					s.Focused(s.BorderColor(dt.Color.BorderFocus)),
				}
				if !design.MotionInstant() {
					attrs = append(attrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonColorDuration), Ease: design.MotionEaseOut}, Colors: true}))
				}
				return s.Of(attrs...)
			})).DrawOver(func(p *ui.Painter, r ui.Rect) {
				if chev == nil || r.W <= 0 || r.H <= 0 {
					return
				}
				th := p.Theme()
				sz := min(float32(14), max(float32(12), th.Rem(1.1)))
				iconR := ui.Rect{X: r.X + r.W - th.Space(2) - sz, Y: r.Y + (r.H-sz)/2, W: sz, H: sz}
				fg := pick(p.Disabled(), th.Text.Alpha(.38), pick(ui.Untrack(cb.Open) || p.Hovered() || p.Pressed(), th.Text, th.TextMuted))
				if deg := chevRot.Peek(); deg > 0.5 {
					p.Transform(ui.Rotation(deg).Around(iconR.X+iconR.W/2, iconR.Y+iconR.H/2), func() {
						p.Icon(chev, iconR, fg)
					})
					return
				}
				p.Icon(chev, iconR, fg)
			})
			if reopen {
				if reopenFilter {
					cb.Suggest()
				} else {
					cb.SetOpen(true)
				}
			}
			emitIf(wasFocused, func() { cb.Input.Element.Focus() })
			var activePanel ui.Element
			dismissGetterOnParentScroll(cb.Open, cb.Close)
			cb.Popup(func(panel ui.Element) {
				popupPad := t.Space.Inset.ControlY
				itemRadius := design.ConcentricRadius(t.Radius.Surface, popupPad)
				panel.Style(s.Dynamic(func() s.Attr {
					dt := design.TokensOf()
					dark, hc := c.Theme().Dark, c.Preferences().HighContrast
					return s.Of(
						s.Background(dt.Color.Elevated), s.Radius(dt.Radius.Surface),
						border1(pick(hc, dt.Color.BorderStrong, dt.Color.BorderDefault)),
						design.FloatingMenuShadow(dark, hc),
						s.MaxHeight(260), s.Padding(popupPad),
					)
				}), selectPopupWidthAttrs(cb.Input.Element, 260, 520))
				bindPopupPanelLifecycle(panel, &activePanel, reopen, 260, func() {
					menuVerticalFadeScroll("combo-"+spec.Name, 248, spec.Name, func() {
						visible := ui.NewMemoFunc(func() []string {
							q := strings.ToLower(strings.TrimSpace(cb.Filter()))
							if !cb.Filtering() || q == "" {
								return spec.Options
							}
							var pref, cont []string
							for _, opt := range spec.Options {
								if lo := strings.ToLower(opt); strings.HasPrefix(lo, q) {
									pref = append(pref, opt)
								} else if strings.Contains(lo, q) {
									cont = append(cont, opt)
								}
							}
							return append(pref, cont...)
						}, nil)
						vStack(t.Space.Scale.Zero, func() {
							cb.Empty(func() {
								ui.Text(func() string {
									return pick(len(spec.Options) > 0, fmt.Sprintf(spec.EmptyFormat, strings.TrimSpace(st.query.Get())), tr("common.select.empty"))
								}).Style(s.Pretty(true), s.TextColor(t.Color.FgSecondary), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY))
							})
							ui.For(visible, func(opt string) string { return opt }, func(opt string) {
								item := cb.Item(opt).Label(opt).Style(wFill, s.MinHeight(t.Control.MD), s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), s.Radius(itemRadius), s.Dynamic(func() s.Attr {
									dt := design.TokensOf()
									active := selSig.Get() == opt
									return s.Of(
										styleIf(active, s.Background(dt.Color.AccentSelection)),
										s.Hover(s.Background(pick(active, dt.Color.AccentSelection, dt.Color.SurfaceHover))),
										s.Focused(s.Background(pick(active, dt.Color.AccentSelection, dt.Color.SurfaceHover))),
										s.Checked(s.Background(pick(active, dt.Color.AccentSelection, dt.Color.SurfaceHover))),
									)
								})).OnClick(func() { selSig.Set(opt) })
								guardElementPress(item)
								var overflowed bool
								item.Children(func() {
									fillRow(t.Space.Rel.Tight, func() {
										_, overflowed = fadedMenuText(opt, t.Type.Body, pick(selSig.Peek() == opt, 600, 400), t.Color.FgPrimary)
										centeredSlot(14, 14, func() {
											ui.Show(func() bool { return selSig.Get() == opt }, func() { svgGlyph(remixicon.Check, 14, t.Color.Accent) })
										})
									})
								})
								emitIf(overflowed, func() { design.Tooltip(item, opt) })
							})
						})
					})
				})
			})
			ui.Effect(func() {
				ui.OnCleanup(func() {
					emitIf((st.activeGen != gen || st.open) && activePanel.Valid(), func() { activePanel.Style(ui.Animate(nil)) })
				})
			})
			ui.Watch(cb.Filtering, func(f, _ bool) { emitIf(st.activeGen == gen, func() { st.filter = f }) })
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
							emitIf(cb.Input.Focused(), func() { c.Post(cb.Close) })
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
	if sh := t.Elevation.XS; sh.Color.IsSet() && sh.Color.A > 0 {
		shadow = s.BoxShadow{X: sh.X, Y: sh.Y, Blur: sh.Blur, Spread: sh.Spread, Color: sh.Color}
	}
	applyHoverPressBg(item, s.Transparent, t.Color.Surface.Alpha(.6), t.Color.SurfacePressed, disabled).
		Style(border1(s.Transparent), s.Checked(s.Background(t.Color.Surface), border1(border), s.Shadow(shadow)))
}
func styleSegmentedItem(item ui.Element, label string, active, disabled bool, segHeight, itemRadius float32) {
	t, numOpt := design.TokensOf(), hasDigit(label)
	boldW := cachedMeasureTextWidth(label, t.Type.Body, 600, numOpt)
	item.Style(noShrink, centerXY, s.MinWidth(float32(math.Ceil(float64(boldW)))+t.Space.Inset.ControlX*2+2), s.MinHeight(segHeight),
		s.Padding(0, t.Space.Inset.ControlX), s.Radius(itemRadius), s.FontWeight(500), s.TextColor(t.Color.FgSecondary), s.Checked(s.FontWeight(600), s.TextColor(t.Color.FgPrimary))).
		Label(label).Disabled(disabled)
	applySegmentedItemBg(item, active, disabled)
	item.Children(func() { ui.Text(label).Style(s.SingleLine(true), styleIf(numOpt, s.FontFeatures("tnum"))) })
}
func segmentedTrackMetrics() (trackPad, trackRadius, itemRadius, segHeight float32, trackAttr s.Attr) {
	t := design.TokensOf()
	trackPad, trackRadius = t.Space.Inset.ControlY, t.Radius.Floating
	itemRadius, segHeight = design.ConcentricRadius(trackRadius, trackPad), max(float32(20), t.Control.MD-trackPad*2-2)
	trackAttr = s.Of(noShrink, s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.MinHeight(t.Control.MD),
		s.Padding(trackPad), s.Radius(trackRadius), s.Background(t.Color.Sunken), border1(pick(currentPreferences().HighContrast, t.Color.BorderStrong, s.Transparent)))
	return
}
func segmentedControl[T comparable](name string, selected *T, options []design.NativeSelectOption[T]) ui.Element {
	return segmentedControlWith(name, bindSignal(selected, true), options)
}
func segmentedControlWith[T comparable](name string, selSig *ui.Signal[T], options []design.NativeSelectOption[T]) ui.Element {
	if len(options) == 0 {
		return ui.Element{}
	}
	indexFor := func(val T) int {
		return max(0, slices.IndexFunc(options, func(o design.NativeSelectOption[T]) bool { return o.Value == val }))
	}
	idx := indexFor(selSig.Peek())
	idxSig := ui.NewSignal(idx)
	watchChanges(selSig.Get, func(val, _ T) {
		if next := indexFor(val); idxSig.Peek() != next {
			idxSig.Set(next)
		}
	})
	watchChanges(idxSig.Get, func(i, _ int) {
		emitIf(i >= 0 && i < len(options) && !options[i].Disabled && selSig.Peek() != options[i].Value, func() { selSig.Set(options[i].Value) })
	})
	var trackEl, activeEl ui.Element
	_, _, itemRadius, segHeight, trackAttr := segmentedTrackMetrics()
	stripHost := horizontalFadeStrip("seg-"+name, fadeStripOptions{MaxWidthPercent: 100, ShowArrows: true}, func() {
		seg := ui.SegmentedBase(idxSig)
		trackEl = seg.Group
		seg.Group.Style(trackAttr).Label(name).Children(func() {
			for i, o := range options {
				segEl := seg.Segment()
				guardElementPress(segEl)
				styleSegmentedItem(segEl, o.Label, i == idx, o.Disabled, segHeight, itemRadius)
				emitIf(i == idx, func() { activeEl = segEl })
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
	selSig, t := bindSignal(selected, true), design.TokensOf()
	trackPad, trackRadius, itemRadius, segHeight, _ := segmentedTrackMetrics()
	curVal := selSig.Peek()
	host := ui.Box().Style(maxFill, s.MinWidth(0))
	emitIf(key != "", func() { host.Key(key) })
	host.Children(func() {
		ui.RadioGroup(func() {
			for _, o := range options {
				item, active := ui.RadioBase(selSig, o.Value), curVal == o.Value
				guardElementPress(item)
				numOpt := hasDigit(o.Label)
				boldW := cachedMeasureTextWidth(o.Label, t.Type.Caption, 600, numOpt)
				item.Style(noShrink, centerXY, s.MinWidth(float32(math.Ceil(float64(boldW)))+t.Space.Inset.ControlCompact*2+2), s.MinHeight(segHeight),
					s.Padding(0, t.Space.Inset.ControlCompact), s.Radius(itemRadius), s.FontSize(t.Type.Caption), s.FontWeight(500), s.TextColor(t.Color.FgSecondary), s.Checked(s.FontWeight(600), s.TextColor(t.Color.FgPrimary))).
					Label(o.Label).Disabled(o.Disabled)
				applySegmentedItemBg(item, active, o.Disabled)
				item.Children(func() { ui.Text(o.Label).Style(s.SingleLine(true), styleIf(numOpt, s.FontFeatures("tnum"))) })
			}
		}).Style(
			s.Direction(s.Horizontal), s.Wrap(true), maxFill, s.MinWidth(0),
			s.Align(s.Center), s.Gap(t.Space.Rel.Atomic), s.MinHeight(t.Control.MD),
			s.Padding(trackPad), s.Radius(trackRadius), s.Background(t.Color.Sunken),
			border1(pick(currentPreferences().HighContrast, t.Color.BorderStrong, s.Transparent)),
		).Label(name)
	})
	return host
}
func segmentedField[T comparable](name, description string, selected *T, options []design.NativeSelectOption[T]) {
	emitIf(len(options) > 0, func() {
		fieldWithOptionalStableHint(name, description, false, func() { segmentedControl(name, selected, options).Style(s.AlignSelf(s.Start)) })
	})
}
func segmentedFieldWith[T comparable](name, description string, selSig *ui.Signal[T], options []design.NativeSelectOption[T]) {
	emitIf(len(options) > 0, func() {
		fieldWithOptionalStableHint(name, description, false, func() { segmentedControlWith(name, selSig, options).Style(s.AlignSelf(s.Start)) })
	})
}
func segmentedFieldStableHint[T comparable](name, description string, selected *T, options []design.NativeSelectOption[T]) {
	emitIf(len(options) > 0, func() {
		fieldWithOptionalStableHint(name, description, true, func() { segmentedControl(name, selected, options).Style(s.AlignSelf(s.Start)) })
	})
}
func agentContextTierField(selected *int, maxContext *int64) {
	limit := int64(0)
	emitIf(maxContext != nil && *maxContext > 0, func() { limit = *maxContext })
	opts := []design.NativeSelectOption[int]{
		{Value: inferyard.AgentInteractionTier128K, Label: "128K", Disabled: limit > 0 && int64(inferyard.AgentInteractionTier128K) > limit},
		{Value: inferyard.AgentInteractionTier200K, Label: tr("agent_bench.select.tier_200k_default"), Disabled: limit > 0 && int64(inferyard.AgentInteractionTier200K) > limit},
		{Value: inferyard.AgentInteractionTier256K, Label: "256K", Disabled: limit > 0 && int64(inferyard.AgentInteractionTier256K) > limit},
	}
	segmentedFieldStableHint(tr("agent_bench.select.context_tier"), pick(limit > 0 && int64(inferyard.AgentInteractionTier256K) > limit, trf("models.serve.drawer.context_limit", "limit", formatContextTokens(limit)), ""), selected, opts)
}
func multiSelectFilterToolbar(key, label string, query *string, total int, allSelected, noneSelected bool, onSelectAll, onClear func()) {
	if total <= 1 {
		return
	}
	t := design.TokensOf()
	keyRow(key, t.Space.Rel.Atomic, func() {
		if total >= selectSearchThreshold && query != nil {
			ph := tr("common.select.search_placeholder")
			studioTextBox(query, design.TextBoxOptions{LeadingIcon: remixicon.Search(), Placeholder: ph}).Style(s.Grow(1), s.MinWidth(140)).Label(label + " · " + ph)
		} else {
			ui.Box().Style(s.Grow(1))
		}
		emitIf(onSelectAll != nil, func() {
			inlineButton(design.ButtonGhost, tr("common.select_all")).Disabled(allSelected).OnClick(onSelectAll)
		})
		emitIf(onClear != nil, func() {
			inlineButton(design.ButtonGhost, tr("common.clear_selection")).Disabled(noneSelected).OnClick(onClear)
		})
	}, wFill, s.Wrap(true), s.PaddingTop(t.Space.Inset.ControlY), s.PaddingX(t.Space.Inset.NestedY))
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
	t, st := design.TokensOf(), pageWindowState(openKey{owner}, func() openState { return openState{} })
	if st != nil {
		reset := func() { st.shown, st.activePanel = false, ui.Element{} }
		emitIf(!open.Peek(), reset)
		ui.Watch(open.Get, func(v, _ bool) { emitIf(!v, reset) })
	}
	ui.Effect(func() { emitIf(open.Get(), func() { design.SuppressTooltipFor(anchor) }) })
	dismissGetterOnParentScroll(open.Get, func() { open.Set(false) })
	pl := ui.Placement{Offset: t.Space.Rel.Atomic, EdgeMargin: t.Space.Rel.Group}
	if len(place) > 0 {
		pl = place[0]
		pl.Offset = cmp.Or(pl.Offset, t.Space.Rel.Atomic)
		pl.EdgeMargin = cmp.Or(pl.EdgeMargin, t.Space.Rel.Group)
	}
	ui.PopoverBase(anchor, open, func(panel ui.Element) {
		animateEnter := true
		if st != nil {
			prev := st.activePanel
			animateEnter = !st.shown || (prev.Valid() && prev != panel && prev.LayoutBounds() == (ui.Rect{}))
			emitIf(prev.Valid() && prev != panel, func() { prev.Style(ui.Animate(nil)) })
			st.shown, st.activePanel = true, panel
			ui.OnCleanup(func() { emitIf(st.activePanel == panel, func() { st.activePanel = ui.Element{} }) })
		}
		dark, hc := ui.Current().Theme().Dark, currentPreferences().HighContrast
		panel.Lang(uiLang()).Style(
			s.Direction(s.Vertical), s.Padding(t.Card.Padding), s.Gap(t.Space.Rel.Group),
			s.Background(t.Color.Elevated), s.Radius(t.Radius.Surface),
			border1(pick(hc, t.Color.BorderStrong, t.Color.BorderDefault)),
			design.FloatingMenuShadow(dark, hc),
			s.TextColor(t.Color.FgPrimary), s.Overflow(s.Clip),
		)
		if store := popoverMotionStore(); store != nil {
			(*store)[panel] = popoverPanelMeta{motion, animateEnter}
			ui.OnCleanup(func() { delete(*store, panel) })
		}
		emitIf(build != nil, func() { build(panel) })
		if animateEnter {
			design.AttachedEntrance(panel, motion.kind, motion.width)
		} else {
			attachedExitTransition(panel, motion.kind)
		}
	}, pl)
	ui.Effect(func() {
		ui.OnCleanup(func() {
			emitIf(open.Peek() && st != nil && st.activePanel.Valid(), func() { st.activePanel.Style(ui.Animate(nil)) })
		})
	})
}
func popoverBody(panel ui.Element, fn func()) {
	t, kind, motionWidth, animateEnter := design.TokensOf(), design.MotionMenu, float32(0), true
	if store := popoverMotionStore(); store != nil {
		if m, ok := (*store)[panel]; ok {
			kind, motionWidth, animateEnter = m.motion.kind, m.motion.width, m.animateEnter
		}
	}
	popW, side := cmp.Or(panel.LayoutBounds().W, motionWidth), design.AttachedSide(panel)
	innerW := pick(popW > 0, max(float32(160), popW-t.Card.Padding*2-2), float32(0))
	var x, y float32
	if kind == design.MotionSubmenu && side.DX != 0 {
		x = -side.DX * 8
	} else {
		y = -side.DY * 6
	}
	panel.Children(func() {
		body := ui.Column().Style(wFill, s.Grow(1), s.MinHeight(0), s.Gap(t.Space.Rel.Group))
		emitIf(animateEnter, func() { design.ContentEntrance(body, kind, x, y) })
		body.Children(func() { withContainerWidthHint(innerW, fn) })
	})
}

type moreMenuItem struct {
	Label                           string
	Icon                            func() *ui.SVG
	Danger, Disabled, DividerBefore bool
	OnClick                         func()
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
	t, tip := design.TokensOf(), cmp.Or(opts.Tooltip, tr("common.more"))
	key := cmp.Or(opts.ID, tip)
	openSig := pageStateOr(menuKey{key}, func() menuState { return menuState{open: ui.NewSignal(false)} }).open
	if openSig == nil {
		openSig = ui.NewSignal(false)
	}
	sz, iconSz, trp := pick(opts.Compact, t.Control.XS, squareIconButtonSize()), pick(opts.Compact, float32(13), float32(14)), s.RGBA(0, 0, 0, 0)
	trigger := cardSquareIconButtonR(nil, tip, cardSquareButtonStyle{
		sz, t.Radius.SM, iconSz, trp, t.Color.SurfaceHover, t.Color.SurfacePressed,
		pick(currentPreferences().HighContrast, t.Color.BorderDefault, trp), t.Color.BorderDefault, t.Color.BorderStrong, t.Color.FgSecondary, t.Color.FgPrimary,
	})
	trigger.Key("more-menu-btn-" + key).Expanded(openSig).Style(s.Dynamic(func() s.Attr {
		isOpen := openSig.Get()
		if !isOpen {
			return s.Of()
		}
		hc := currentPreferences().HighContrast
		return s.Of(s.Background(t.Color.SurfaceHover), border1(pick(hc, t.Color.Accent, t.Color.BorderDefault)))
	})).OnClick(func() { openSig.Set(!openSig.Peek()) })
	trigger.Children(func() {
		if opts.Icon != nil {
			remixicon.IconWithHover(opts.Icon, iconSz, t.Color.FgSecondary, t.Color.FgPrimary, trigger)
			return
		}
		hovered, box := false, ui.Box().Style(s.Width(14), s.Height(14), noShrink).Role(ui.RoleNone)
		trigger.OnHover(func(in bool) { hovered = in; box.Repaint() })
		ui.Effect(func() { _ = openSig.Get(); box.Repaint() })
		box.Draw(func(p *ui.Painter, r ui.Rect) {
			if r.W <= 0 || r.H <= 0 {
				return
			}
			col, cx, cy := pick(!p.Disabled() && (openSig.Peek() || hovered || p.Hovered() || p.Pressed()), t.Color.FgPrimary, t.Color.FgSecondary), r.X+r.W/2, r.Y+r.H/2-1.2
			for _, dx := range [3]float32{-4.2, 0, 4.2} {
				p.Fill(ui.Rect{X: cx + dx - 1.2, Y: cy, W: 2.4, H: 2.4}, col, 1.2)
			}
		})
	})
	minW, pl := pick(opts.MinWidth > 0, opts.MinWidth, defaultMoreMenuMinWidth), opts.Placement
	if pl.Side == 0 && pl.Align == 0 {
		pl = ui.Placement{Side: ui.SideBottom, Align: s.End, Offset: t.Space.Rel.Atomic, EdgeMargin: t.Space.Rel.Group}
	}
	hasIcon, itemRadius := slices.ContainsFunc(opts.Items, func(it moreMenuItem) bool { return it.Icon != nil }), design.ConcentricRadius(t.Radius.Surface, t.Space.Inset.ControlY)
	studioPopoverSig(trigger, openSig, popoverMotion{design.MotionMenu, minW}, func(panel ui.Element) {
		panel.Role(ui.RoleMenu).Label(tip).Style(s.Padding(t.Space.Inset.ControlY), s.Gap(t.Space.Scale.Zero), s.MinWidth(minW), s.MaxWidth(defaultMoreMenuMaxWidth))
		popoverBody(panel, func() {
			ui.Column().Style(fillMin0, s.Gap(t.Space.Scale.Zero)).Children(func() {
				for i, item := range opts.Items {
					emitIf(item.DividerBefore && i > 0, func() { boxOf(func() { cardDivider() }, wFill, s.Padding(t.Space.Rel.Atomic, t.Space.Inset.NestedY)) })
					fg, iconFg := pick(item.Danger, t.Color.Danger.Fg, t.Color.FgPrimary), pick(item.Danger, t.Color.Danger.Fg, t.Color.FgSecondary)
					hovBg, prsBg := pick(item.Danger, t.Color.Danger.SubtleBg, t.Color.SurfaceHover), pick(item.Danger, t.Color.Danger.Border.Alpha(0.24), t.Color.SurfacePressed)
					it := item
					menuItemAttrs := []s.Attr{
						fillMin0, s.MinHeight(t.Control.SM), s.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), s.Radius(itemRadius),
						s.Align(s.Center), s.Justify(s.Start), s.Gap(t.Space.Rel.Tight), s.Background(s.Transparent), s.TextColor(fg),
						s.Hover(s.Background(hovBg)), s.Focused(s.Background(hovBg)), s.Pressed(s.Background(prsBg)), s.Disabled(s.Background(s.Transparent), s.Opacity(0.45)),
					}
					if !design.MotionInstant() {
						menuItemAttrs = append(menuItemAttrs, ui.Animate(&ui.Transition{Animation: ui.Animation{Duration: design.ScaledButtonDuration(design.ButtonColorDuration), Ease: design.MotionEaseOut}, Colors: true}))
					}
					itemBtn := ui.ButtonBase().Key(fmt.Sprintf("more-menu-item-%s-%d", key, i)).Role(ui.RoleMenuItem).Label(it.Label).Disabled(it.Disabled).Style(menuItemAttrs...).OnClick(func() {
						emitIf(!it.Disabled, func() { openSig.Set(false); emitIf(it.OnClick != nil, it.OnClick); notifyActiveView() })
					})
					itemBtn.Children(func() {
						emitIf(hasIcon, func() {
							centeredSlot(14, 14, func() { emitIf(it.Icon != nil, func() { remixicon.Icon(it.Icon, 14, iconFg, itemBtn) }) })
						})
						bodyTxt(it.Label, fg, growMin0, s.SingleLine(true))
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
	return el.Style(s.Background(restBg), styleIf(hover.IsSet() && hover.A > 0, s.Hover(s.Background(hover))), styleIf(pressed.IsSet() && pressed.A > 0, s.Pressed(s.Background(pressed))), s.Disabled(s.Background(restBg)), design.ButtonTransition(false))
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
	b := ui.ButtonBase().Style(s.Width(m.Height), s.Height(m.Height), noShrink, s.AlignSelf(s.Center), centerXY)
	emitIf(label != "", func() { b.Label(label); design.Tooltip(b, label) })
	fg, _, _, _ := applyTactileButtonMaterial(b, vt, m)
	renderIcon(b, fg)
	return b
}
func studioSquareIconButton(icon func() *ui.SVG, label string, vt design.TactileVariantTokens) ui.Element {
	return studioSquareIconButtonRender(label, vt, func(b ui.Element, fg s.Color) { b.Children(func() { remixicon.IconWithHover(icon, 14, fg, vt.Hover.Label, b) }) })
}
func outlineIconButton(icon func() *ui.SVG, label string) ui.Element {
	return studioSquareIconButton(icon, label, design.TactileTertiaryTokens(ui.Current().Theme().Dark))
}
func primaryIconButton(icon func() *ui.SVG, label string) ui.Element {
	return studioSquareIconButton(icon, label, design.TactilePrimaryTokens(ui.Current().Theme().Dark))
}
func dangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	return studioSquareIconButton(icon, label, quietDangerButtonTokens(.10, .18, .45, .62))
}
func tactileGhostIconButton(sz, rad float32, label, tip string, render func(b ui.Element)) ui.Element {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	m.Radius = rad
	b := ui.ButtonBase().FocusRing(true).FocusRingOffset(-2).Style(s.Width(sz), s.Height(sz), noShrink, s.AlignSelf(s.Center), centerXY)
	emitIf(label != "", func() { b.Label(label) })
	emitIf(tip != "", func() { design.Tooltip(b, tip) })
	applyTactileButtonMaterial(b, design.TactileGhostTokens(ui.Current().Theme().Dark), m)
	emitIf(render != nil, func() { b.Children(func() { render(b) }) })
	return b
}

type cardSquareButtonStyle struct {
	size, rad, iconSize                float32
	bg, hoverBg, pressedBg             s.Color
	border, hoverBorder, pressedBorder s.Color
	fg, hoverFg                        s.Color
}

func cardSquareIconButtonR(icon func() *ui.SVG, label string, st cardSquareButtonStyle) ui.Element {
	restBg, restBdr := resolvedHoverBg(st.bg), resolvedHoverBg(st.border)
	b := ui.ButtonBase().Style(s.Width(st.size), s.Height(st.size), noShrink, s.Radius(st.rad), s.AlignSelf(s.Center), centerXY,
		s.Background(restBg), border1(restBdr), s.TextColor(st.fg),
		styleIf(st.hoverFg.IsSet() && st.hoverFg.A > 0, s.Hover(s.TextColor(st.hoverFg)), s.Pressed(s.TextColor(st.hoverFg))),
		s.Disabled(s.Background(restBg), s.BorderColor(restBdr), s.TextColor(st.fg)))
	emitIf(label != "", func() { b.Label(label); design.Tooltip(b, label) })
	design.ApplyDeferredButtonFace(b, st.rad, st.hoverBg, st.pressedBg, st.hoverBorder, st.pressedBorder)
	guardElementPress(b)
	emitIf(icon != nil, func() { b.Children(func() { remixicon.IconWithHover(icon, st.iconSize, st.fg, st.hoverFg, b) }) })
	return b
}
func cardSquareIconButton(icon func() *ui.SVG, label string, st cardSquareButtonStyle) ui.Element {
	st.size, st.rad = squareIconButtonSize(), design.TokensOf().Radius.SM
	return cardSquareIconButtonR(icon, label, st)
}
func cardPrimaryIconButton(icon func() *ui.SVG, label string) ui.Element {
	c, t := ui.Current(), design.TokensOf()
	trp := s.RGBA(0, 0, 0, 0)
	bdr, fg := pick(c.Preferences().HighContrast, t.Color.Accent, trp), pick(c.Preferences().HighContrast, t.Color.FgPrimary, t.Color.Accent)
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{0, 0, 14, trp, t.Color.Accent, t.Color.AccentPressed, bdr, t.Color.Accent, t.Color.AccentPressed, fg, t.Color.FgOnAccent})
}
func cardGhostIconButton(icon func() *ui.SVG, label string) ui.Element {
	t, trp := design.TokensOf(), s.RGBA(0, 0, 0, 0)
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{0, 0, 14, trp, t.Color.SurfaceHover, t.Color.SurfacePressed, pick(currentPreferences().HighContrast, t.Color.BorderDefault, trp), t.Color.BorderDefault, t.Color.BorderStrong, t.Color.FgSecondary, t.Color.FgPrimary})
}
func cardDangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	c, t, trp := ui.Current(), design.TokensOf(), s.RGBA(0, 0, 0, 0)
	danger, hc := t.State.Danger, c.Preferences().HighContrast
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{0, 0, 14, trp, c.Theme().Surface.Mix(danger, .14), c.Theme().Surface.Mix(danger, .24), pick(hc, danger, trp), pick(hc, danger, danger.Alpha(.42)), danger.Alpha(.65), pick(hc, danger, t.Color.FgSecondary), danger})
}
func cardActiveDangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	c, danger := ui.Current(), design.TokensOf().State.Danger
	prsBg := danger.Mix(c.Theme().Text, .14)
	return cardSquareIconButton(icon, label, cardSquareButtonStyle{0, 0, 13, c.Theme().Surface.Mix(danger, .10), danger, prsBg, danger.Alpha(.34), danger, prsBg, danger, solidContrastFg(danger)})
}
func renderRefreshGlyph(size float32, fg s.Color, active bool, trigger ...ui.Element) {
	renderRefreshGlyphWithHover(size, fg, s.Color{}, active, trigger...)
}
func renderRefreshGlyphWithHover(size float32, fg, hoverFg s.Color, active bool, trigger ...ui.Element) {
	if !active {
		if len(trigger) > 0 && trigger[0].Valid() {
			remixicon.IconWithHover(remixicon.RefreshCw, size, fg, hoverFg, trigger[0])
		} else {
			svgGlyph(remixicon.RefreshCw, size, fg)
		}
		return
	}
	svg := remixicon.RefreshCw()
	ui.Box().Style(s.Width(size), s.Height(size), noShrink).Role(ui.RoleNone).Draw(func(p *ui.Painter, r ui.Rect) {
		if svg == nil || r.W <= 0 || r.H <= 0 {
			return
		}
		col := pick(fg.IsSet() && fg.A > 0, p.Theme().Resolve(fg), p.Theme().Text)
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
	vt := neutralTactileIconFace()
	return studioSquareIconButtonRender(label, vt, func(b ui.Element, fg s.Color) { b.Children(func() { renderRefreshGlyphWithHover(14, fg, vt.Hover.Label, active, b) }) })
}
func headerHeading(title string) ui.Element {
	t := design.TokensOf()
	el := txtOf(title, t.Type.HeaderTitle, t.Color.FgPrimary, s.FontWeight(600), singleMin0,
		styleIf(containsCJK(title), s.Translate(0, -1))).Role(ui.RoleHeading).Level(1).TruncateMiddle()
	tipTrunc(el, title, t.Type.HeaderTitle, true)
	return el
}
func headerActionDivider() {
	t := design.TokensOf()
	ui.Box().Style(s.Width(1), s.Height(t.Space.Scale.S4), s.Margin(0, t.Space.Rel.Atomic), noShrink, s.Background(t.Color.BorderSubtle))
}
func headerPlainIconButtonBase(label string) (ui.Element, float32) {
	t, trp, hc := design.TokensOf(), s.RGBA(0, 0, 0, 0), currentPreferences().HighContrast
	glyph := headerIconSize()
	return cardSquareIconButtonR(nil, label, cardSquareButtonStyle{
		headerControlSize(), t.Radius.Control, glyph, trp, t.Color.FgPrimary.Alpha(0.08), t.Color.FgPrimary.Alpha(0.14),
		pick(hc, t.Color.BorderDefault, trp), pick(hc, t.Color.BorderStrong, trp), pick(hc, t.Color.BorderStrong, trp), t.Color.FgSecondary, t.Color.FgPrimary,
	}), glyph
}
func headerPlainIconButton(icon func() *ui.SVG, label string) ui.Element {
	t := design.TokensOf()
	b, glyph := headerPlainIconButtonBase(label)
	return b.Children(func() { remixicon.IconWithHover(icon, glyph, t.Color.FgSecondary, t.Color.FgPrimary, b) })
}
func headerRefreshIconButton(label string, active bool) ui.Element {
	t := design.TokensOf()
	b, glyph := headerPlainIconButtonBase(label)
	return b.Children(func() { renderRefreshGlyphWithHover(glyph, t.Color.FgSecondary, t.Color.FgPrimary, active, b) })
}
func headerDangerIconButton(icon func() *ui.SVG, label string) ui.Element {
	t, theme, hc := design.TokensOf(), currentTheme(), currentPreferences().HighContrast
	danger := t.State.Danger
	return cardSquareIconButtonR(icon, label, cardSquareButtonStyle{
		headerControlSize(), t.Radius.Control, 13, theme.Surface.Mix(danger, .10), theme.Surface.Mix(danger, .18), theme.Surface.Mix(danger, .26),
		pick(hc, danger, danger.Alpha(.30)), pick(hc, danger, danger.Alpha(.55)), danger, danger, danger,
	})
}
func headerPrimaryCTAButton(icon func() *ui.SVG, visibleLabel, accessibleLabel string) ui.Element {
	m := design.TactileButtonMetricsFor(design.SizeMD)
	b := applyButtonOpticalPaddingWithMetrics(ui.ButtonBase().Style(s.Height(m.Height), noShrink, s.AlignSelf(s.Center), centerXY).Label(cmp.Or(accessibleLabel, visibleLabel)), m, pick(icon != nil, buttonIconLeading, buttonIconNone))
	fg, _, _, _ := applyTactileButtonMaterial(b, design.TactilePrimaryTokens(ui.Current().Theme().Dark), m)
	b.Children(func() {
		hCenter(m.IconGap, func() {
			emitIf(icon != nil, func() { remixicon.Icon(icon, m.IconSize, fg, b) })
			txtOf(visibleLabel, m.LabelSize, fg, s.FontWeight(600), s.SingleLine(true))
		})
	})
	emitIf(accessibleLabel != "" && accessibleLabel != visibleLabel, func() { design.Tooltip(b, accessibleLabel) })
	return b
}

// --- Fact Grid & Filterable Table ---

type factGridItem struct {
	Label, Value, Subtext, CopyText            string
	ValueNode, Leading                         func()
	FullWidth, Monospace, SingleLine, Copyable bool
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
		maxCols, minColW, hintW, gap = cmp.Or(o.MaxCols, maxCols), cmp.Or(o.MinColWidth, minColW), o.HintWidth, cmp.Or(o.Gap, gap)
	}
	host := ui.Box().Style(fillMin0)
	cols := gridColumnsForWidth(containerWidth(host, hintW), minColW, gap, maxCols)
	rowNeed := make([]bool, len(items))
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
		span := pick(cols <= 1 || it.FullWidth, max(1, cols), 1)
		emitIf(colUsed > 0 && colUsed+span > cols, func() { flush(i) })
		hasCtrl = hasCtrl || it.ValueNode != nil || (it.Copyable && strings.TrimSpace(cmp.Or(it.CopyText, it.Value)) != "")
		colUsed += span
		emitIf(colUsed >= cols, func() { flush(i + 1) })
	}
	flush(len(items))
	host.Children(func() {
		gridCols(cols, gap, s.MinWidth(0)).Children(func() {
			for i, item := range items {
				valMinH := pick(rowNeed[i], t.Control.XS, float32(0))
				ui.Column().Style(s.MinWidth(0), s.Gap(t.Space.Rel.Atomic), styleIf(item.FullWidth && cols > 1, s.ColumnSpan(cols))).Children(func() {
					emitIf(item.Label != "", func() {
						tipTrunc(capTxt(item.Label, t.Color.FgTertiary, singleMin0), item.Label, t.Type.Caption, false)
					})
					copyTarget := strings.TrimSpace(cmp.Or(item.CopyText, item.Value))
					showCopy := item.Copyable && copyTarget != ""
					inRow := item.Leading != nil || showCopy || valMinH > 0
					renderVal := func() {
						wAttr := pick(inRow, s.Grow(1), wFill)
						if item.ValueNode != nil {
							rowOf(0, item.ValueNode, s.MinWidth(0), s.Justify(s.Start), wAttr)
							return
						}
						disp := pick(strings.TrimSpace(item.Value) != "", item.Value, tr("common.missing"))
						el := bodyTxt(disp, pick(strings.TrimSpace(item.Value) != "", t.Color.FgPrimary, t.Color.FgTertiary), s.FontWeight(500), s.MinWidth(0), wAttr,
							styleIf(item.Monospace || hasDigit(disp), s.FontFeatures("tnum")), styleIf(item.SingleLine, s.SingleLine(true))).Selectable()
						emitIf(item.SingleLine, func() {
							el.TruncateMiddle()
							emitIf(item.Value != "", func() { design.TooltipIfTruncated(el, disp, item.Value, t.Type.Body, false) })
						})
					}
					if !inRow {
						renderVal()
					} else {
						fillRow(t.Space.Rel.Atomic, func() {
							emitIf(item.Leading != nil, func() { centeredSlot(14, 14, item.Leading) })
							renderVal()
							emitIf(showCopy, func() {
								iconButton(remixicon.Copy, tr("common.copy")+pick(item.Label != "", " "+item.Label, ""), design.IconButtonCompact).Style(s.Width(t.Control.XS), s.Height(t.Control.XS), s.Padding(0)).OnClick(copyStudioTextAction(copyTarget))
							})
						}).Style(styleIf(valMinH > 0, s.MinHeight(valMinH)))
					}
					emitIf(item.Subtext != "", func() {
						prettyText(item.Subtext).Style(s.FontSize(t.Type.Caption), s.TextColor(t.Color.FgSecondary), s.MinWidth(0))
					})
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
	well := ui.Column().Style(fillMin0, s.Padding(t.Space.Inset.NestedY, 0))
	innerW := max(float32(160), containerWidth(well, 0))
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
	emitIf(opts.OnClearFilters != nil, func() { onClear = notifyClick(opts.OnClearFilters) })
	vStack(t.Space.Rel.Group, func() {
		activeFilter := (opts.Query != nil && *opts.Query != "") || opts.HasActiveFilters
		emitIf(opts.Query != nil || opts.Filters != nil || opts.Actions != nil, func() {
			hWrap(t.Space.Rel.Tight, func() {
				searchW := min(float32(240), max(float32(160), estimatedContentWidth()*0.30))
				emitIf(opts.Query != nil, func() { searchQueryBox(opts.Query, opts.SearchPlaceholder, searchW) })
				emitIf(opts.Filters != nil, opts.Filters)
				emitIf(opts.Actions != nil, opts.Actions)
				emitIf(onClear != nil, func() {
					outlineIconButton(remixicon.X, tr("common.table.clear_filters")).Disabled(!activeFilter).OnClick(onClear)
				})
			})
		})
		ui.Column().Style(wFill, s.MinHeight(240), s.Gap(t.Space.Rel.Group), sizeHeightTransition()).Children(func() {
			switch {
			case opts.TotalCount == 0:
				emptyState(emptyStateOptions{Icon: remixicon.Inbox, Title: cmp.Or(opts.EmptyTitle, tr("common.table.empty_title")), Description: opts.EmptyDescription, Surface: emptySunken, Action: opts.EmptyAction})
			case opts.FilteredCount == 0:
				tableNoMatchEmptyState(onClear)
			default:
				emitIf(opts.Table != nil, opts.Table)
			}
			boxOf(func() {
				emitIf(opts.TotalCount > 0 && opts.FilteredCount > 0, func() {
					capTxt(pick(opts.FilteredCount != opts.TotalCount, trf("common.table.filtered_count", "filtered", opts.FilteredCount, "total", opts.TotalCount), trf("common.table.total_count", "count", opts.TotalCount)), t.Color.FgSecondary, s.FontFeatures("tnum"))
				})
			}, wFill, s.MinHeight(captionLineHeight()))
		})
	})
}

// --- Field validation & file browse helpers ---

func pathError(value string) string {
	return pick(value != "" && (!filepath.IsAbs(value) || strings.ContainsRune(value, 0)), l10n.TR("common.validation.abs_path"), "")
}
func urlError(value string) string {
	if value == "" {
		return ""
	}
	u, err := url.Parse(strings.TrimSpace(value))
	return pick(err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "", l10n.TR("common.validation.http_url"), "")
}
func tokenNameError(value string) string {
	return pick(value != "" && !environmentName.MatchString(value), l10n.TR("common.validation.env_var_name"), "")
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
	return pick(value == "" && previous != "", l10n.TR("common.validation.configured_dir_required"), pathError(value))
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
	emitIf(len(spec.extensions) > 0, func() { filters = []mygo.FileFilter{{Name: "JSON", Extensions: spec.extensions}} })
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
	go func() { paths, err := open(opts); s.updateViewIfActive(func() { apply(paths, err) }) }()
}
func (s *viewState) browseError(key, manual string) string {
	return cmp.Or(manual, s.browseFailures[key])
}
