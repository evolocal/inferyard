package pages

import (
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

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

func renderStudioSelect[T comparable](c *ui.Context, spec studioSelectSpec[T]) {
	cur := resolveStudioSelectCurrent(spec.Options, *spec.Selected)
	ctx := c
	if spec.Key != "" {
		ctx = c.Key(spec.Key)
	}
	sel := studioSelect(ctx, spec.Selected)
	st := ui.Local(sel.Trigger, "select-search-query", func() selectSearchState { return selectSearchState{} })
	if !sel.Open() && st.query != "" {
		st.query = ""
	}
	renderStudioSelectTrigger(c, sel, spec, cur)
	sel.Popup(func(panel ui.Element) {
		renderStudioSelectPopup(c, sel, spec, st, panel)
	})
}

func renderStudioSelectTrigger[T comparable](c *ui.Context, sel *studioSelectParts[T], spec studioSelectSpec[T], cur studioSelectCurrent[T]) {
	t := tokens(c)
	var triggerTxt ui.Element
	sel.Trigger.FillWidth().MinWidth(0).Disabled(len(spec.Options) == 0).Label(spec.Name).Value(cur.value).Children(func() {
		if !spec.Rich {
			triggerTxt = ui.Text(c, cur.display).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
			return
		}
		triggerTxt = renderStudioSelectRichTrigger(c, spec, cur)
	})
	if design.ElementTextTruncated(c, triggerTxt, cur.display, cur.display, t.Type.Body, 400) {
		tooltipOnParentIfCut(c, sel.Trigger, triggerTxt, cur.display, cur.value, t.Type.Body)
	}
}

func renderStudioSelectRichTrigger[T comparable](c *ui.Context, spec studioSelectSpec[T], cur studioSelectCurrent[T]) ui.Element {
	t := tokens(c)
	var triggerTxt ui.Element
	ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
		if cur.opt != nil && cur.opt.Leading != nil {
			cur.opt.Leading()
		}
		fg := t.Color.FgPrimary
		if cur.opt != nil && cur.opt.Leading == nil && cur.opt.Trailing == nil {
			if zero, ok := any(*spec.Selected).(string); ok && zero == "" {
				fg = t.Color.FgSecondary
			}
		}
		triggerTxt = ui.Text(c, cur.display).TextColor(fg).Grow(1).MinWidth(0).SingleLine().TruncateMiddle()
		if cur.opt != nil && cur.opt.Trailing != nil {
			cur.opt.Trailing()
		}
	})
	return triggerTxt
}

func renderStudioSelectPopup[T comparable](c *ui.Context, sel *studioSelectParts[T], spec studioSelectSpec[T], st *selectSearchState, panel ui.Element) {
	winW, _ := c.Size()
	triggerW := sel.Trigger.LayoutBounds().W
	maxPopupW := max(spec.MinPopupW, min(max(triggerW, float32(420)), max(float32(280), winW-32)))
	panel.MinWidth(spec.MinPopupW).MaxWidth(maxPopupW)
	if len(spec.Options) >= selectSearchThreshold {
		ph := tr(c, "common.select.search_placeholder")
		sel.SearchField(&st.query).Placeholder(ph).Label(spec.Name + " · " + ph)
	}
	matched := 0
	verticalFadeScroll(c, "sel-"+spec.Key+"-"+spec.Name, 280, spec.Name, func() {
		for _, opt := range spec.Options {
			display := opt.Display
			if display == "" {
				display = opt.Label
			}
			if !selectQueryMatches(st.query, opt.Label, display) {
				continue
			}
			matched++
			renderStudioSelectOption(c, sel, spec, opt, display)
		}
	})
	if matched == 0 {
		studioSelectNoMatch(c, st.query, len(spec.Options))
	}
}

func renderStudioSelectOption[T comparable](c *ui.Context, sel *studioSelectParts[T], spec studioSelectSpec[T], opt richSelectOption[T], display string) {
	active := opt.Value == *spec.Selected
	item := sel.Item(opt.Value).Label(opt.Label).Disabled(opt.Disabled)
	var overflowed bool
	item.Children(func() {
		if !spec.Rich {
			_, overflowed = studioSelectItemRowFaded(c, display, active, opt.Disabled)
			return
		}
		overflowed = renderStudioSelectRichOption(c, opt, display, active)
	})
	if overflowed {
		studioTooltip(c, item, opt.Label)
	}
}

func renderStudioSelectRichOption[T comparable](c *ui.Context, opt richSelectOption[T], display string, active bool) bool {
	t := tokens(c)
	var overflowed bool
	ui.Row(c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
		if opt.Leading != nil {
			opt.Leading()
		}
		fg := t.Color.FgPrimary
		if opt.Disabled {
			fg = t.Color.FgTertiary
		}
		_, overflowed = fadedMenuText(c, display, t.Type.Body, pick(active, 500, 400), fg)
		if opt.Trailing != nil {
			opt.Trailing()
		}
		ui.Box(c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
			if active {
				components.Icon(c, remixicon.Check).Size(14, 14).TextColor(t.Color.Accent).Role(ui.RoleNone)
			}
		})
	})
	return overflowed
}
