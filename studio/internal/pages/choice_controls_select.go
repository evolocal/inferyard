package pages

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type studioSelectParts[T comparable] struct {
	*design.SelectParts[T]
	selected *ui.Signal[T]
	open     *ui.Signal[bool]
	query    *ui.Signal[string]
	reopen   bool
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
		dy := side.DY
		if dy == 0 {
			dy = 1
		}
		exitAttrs = append(exitAttrs, s.Y(-dy*4))
	}
	el.Style(design.ExitTransition(kind, exitAttrs...))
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
			s.Padding(t.Space.Inset.ControlY),
			s.Radius(t.Radius.Floating),
			ui.GradientFill(ui.LinearGradient{From: t.Color.Elevated, To: t.Color.Elevated, Angle: 0}),
			s.Background(t.Color.Elevated),
			s.BorderWidth(1),
			s.BorderColor(t.Color.BorderDefault),
			s.TextColor(t.Color.FgPrimary),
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
	// Registered after SelectParts.Popup so outer Dynamic disposal strips the
	// old panel's transition before showLayer's popLayer runs, avoiding ghost
	// exit animations during live rebuilds while preserving exit on close.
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

type studioSelectCurrent[T comparable] struct {
	opt     *richSelectOption[T]
	value   string
	display string
}

func resolveStudioSelectCurrent[T comparable](options []richSelectOption[T], selected T) studioSelectCurrent[T] {
	for i := range options {
		if options[i].Value == selected {
			opt := &options[i]
			display := opt.Display
			if display == "" {
				display = opt.Label
			}
			return studioSelectCurrent[T]{opt: opt, value: opt.Label, display: display}
		}
	}
	return studioSelectCurrent[T]{}
}

func renderStudioSelect[T comparable](spec studioSelectSpec[T]) {
	sel := studioSelect(spec.Selected)
	if spec.Key != "" {
		sel.Trigger.Key(spec.Key)
	}
	renderStudioSelectTrigger(sel, spec)
	sel.Popup(func(panel ui.Element) {
		renderStudioSelectPopup(sel, spec, sel.query, panel)
	})
}

func renderStudioSelectTrigger[T comparable](sel *studioSelectParts[T], spec studioSelectSpec[T]) {
	t := design.TokensOf()
	cur := resolveStudioSelectCurrent(spec.Options, sel.selected.Peek())
	var triggerTxt ui.Element
	sel.Trigger.Style(s.Width(s.Fill), s.MinWidth(0)).
		Disabled(len(spec.Options) == 0).
		Label(spec.Name).
		Value(func() string { return resolveStudioSelectCurrent(spec.Options, sel.selected.Get()).value }).
		Children(func() {
			if !spec.Rich {
				triggerTxt = ui.Text(func() string {
					return resolveStudioSelectCurrent(spec.Options, sel.selected.Get()).display
				}).Style(s.Grow(1), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
				return
			}
			ui.Dynamic(func() {
				liveCur := resolveStudioSelectCurrent(spec.Options, sel.selected.Get())
				el := renderStudioSelectRichTrigger(sel.selected.Peek(), liveCur)
				tooltipOnParentIfCut(sel.Trigger, el, liveCur.display, liveCur.value, t.Type.Body)
			})
		})
	if !spec.Rich {
		tooltipOnParentIfCut(sel.Trigger, triggerTxt, cur.display, cur.value, t.Type.Body)
	}
}

func renderStudioSelectRichTrigger[T comparable](selected T, cur studioSelectCurrent[T]) ui.Element {
	t := design.TokensOf()
	var triggerTxt ui.Element
	ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
		if cur.opt != nil && cur.opt.Leading != nil {
			cur.opt.Leading()
		}
		fg := t.Color.FgPrimary
		if cur.opt != nil && cur.opt.Leading == nil && cur.opt.Trailing == nil {
			if zero, ok := any(selected).(string); ok && zero == "" {
				fg = t.Color.FgSecondary
			}
		}
		triggerTxt = ui.Text(cur.display).Style(s.TextColor(fg), s.Grow(1), s.MinWidth(0), s.SingleLine(true)).TruncateMiddle()
		if cur.opt != nil && cur.opt.Trailing != nil {
			cur.opt.Trailing()
		}
	})
	return triggerTxt
}

func renderStudioSelectPopup[T comparable](sel *studioSelectParts[T], spec studioSelectSpec[T], querySig *ui.Signal[string], panel ui.Element) {
	c := ui.Current()
	size := c.Size()
	maxPopupW := func() float32 {
		triggerW := sel.Trigger.LayoutBounds().W
		return max(spec.MinPopupW, min(max(triggerW, float32(420)), max(float32(280), size.Get().Width-32)))
	}
	panel.Style(s.MinWidth(spec.MinPopupW), s.MaxWidth(maxPopupW))
	if len(spec.Options) >= selectSearchThreshold {
		ph := tr("common.select.search_placeholder")
		sel.SelectParts.SearchField(querySig).Placeholder(ph).Label(spec.Name + " · " + ph)
	}
	verticalFadeScroll("sel-"+spec.Key+"-"+spec.Name, 280, spec.Name, func() {
		ui.Dynamic(func() {
			q := querySig.Get()
			curSel := sel.selected.Get()
			matched := 0
			for _, opt := range spec.Options {
				display := opt.Display
				if display == "" {
					display = opt.Label
				}
				if !selectQueryMatches(q, opt.Label, display) {
					continue
				}
				matched++
				renderStudioSelectOption(sel, spec, opt, display, opt.Value == curSel)
			}
			if matched == 0 {
				studioSelectNoMatch(q, len(spec.Options))
			}
		})
	})
}

func renderStudioSelectOption[T comparable](sel *studioSelectParts[T], spec studioSelectSpec[T], opt richSelectOption[T], display string, active bool) {
	item := sel.Item(opt.Value).Label(opt.Label).Disabled(opt.Disabled)
	var overflowed bool
	item.Children(func() {
		if !spec.Rich {
			_, overflowed = studioSelectItemRowFaded(display, active, opt.Disabled)
			return
		}
		overflowed = renderStudioSelectRichOption(opt, display, active)
	})
	if overflowed {
		design.Tooltip(item, opt.Label)
	}
}

func renderStudioSelectRichOption[T comparable](opt richSelectOption[T], display string, active bool) bool {
	t := design.TokensOf()
	var overflowed bool
	ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
		if opt.Leading != nil {
			opt.Leading()
		}
		fg := t.Color.FgPrimary
		if opt.Disabled {
			fg = t.Color.FgTertiary
		}
		_, overflowed = fadedMenuText(display, t.Type.Body, pick(active, 500, 400), fg)
		if opt.Trailing != nil {
			opt.Trailing()
		}
		ui.Box().Style(s.Width(14), s.Height(14), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
			if active {
				design.Icon(remixicon.Check).Style(s.Width(14), s.Height(14), s.TextColor(t.Color.Accent)).Role(ui.RoleNone)
			}
		})
	})
	return overflowed
}
