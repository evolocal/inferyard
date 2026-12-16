package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type searchableSelectState struct {
	query        string
	lastSelected string
	wasOpen      bool
}

func filterSearchableOptions(options []string, query string) []string {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return options
	}
	prefix := make([]string, 0, len(options))
	contains := make([]string, 0, len(options))
	for _, opt := range options {
		lower := strings.ToLower(opt)
		if strings.HasPrefix(lower, q) {
			prefix = append(prefix, opt)
		} else if strings.Contains(lower, q) {
			contains = append(contains, opt)
		}
	}
	return append(prefix, contains...)
}

type searchableSelectSpec struct {
	Name        string
	Description string
	Placeholder string
	EmptyFormat string
	Options     []string
	StableHint  bool
}

type searchableSelectCtx struct {
	c        *ui.Context
	selected *string
	state    *searchableSelectState
	spec     searchableSelectSpec
}

func searchableSelectField(c *ui.Context, selected *string, spec searchableSelectSpec) {
	if spec.StableHint {
		t := tokens(c)
		var msgEl ui.Element
		f := ui.Field(c, spec.Name, func() {
			ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
				renderSearchableSelectFieldBody(c, selected, spec)
				msgEl = stableFieldMessageSlot(c, spec.Description, "")
			})
		})
		if spec.Description != "" && msgEl.Valid() {
			f.DescribedBy(msgEl)
		}
		return
	}
	f := ui.Field(c, spec.Name, func() {
		renderSearchableSelectFieldBody(c, selected, spec)
	})
	if spec.Description != "" {
		f.Description(spec.Description)
	}
}

func renderSearchableSelectFieldBody(c *ui.Context, selected *string, spec searchableSelectSpec) {
	container := ui.Column(c).FillWidth().MaxWidth(420)
	state := ui.Local(container, "searchable-select", func() searchableSelectState {
		return searchableSelectState{query: *selected, lastSelected: *selected}
	})
	if state.lastSelected != *selected {
		state.query = *selected
		state.lastSelected = *selected
	}
	sc := searchableSelectCtx{c: c, selected: selected, state: state, spec: spec}
	container.Children(sc.renderCombobox)
}

func (sc searchableSelectCtx) renderCombobox() {
	t := tokens(sc.c)
	cb := ui.ComboboxBase(sc.c, &sc.state.query)
	border := t.Color.BorderDefault
	if cb.Input.Focused() {
		border = t.Color.BorderFocus
	}
	applyMaterial(sc.c, cb.Input.FillWidth().Label(sc.spec.Name).Placeholder(sc.spec.Placeholder).
		MinHeight(t.Control.MD).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlX), materialControl).Border(1, border)

	visible := sc.spec.Options
	if cb.Filtering() {
		visible = filterSearchableOptions(sc.spec.Options, sc.state.query)
	}
	cb.Popup(func(panel ui.Element) {
		sc.renderPopup(cb, panel, visible)
	})
	if chosen, ok := cb.Chosen(); ok {
		*sc.selected = chosen
		sc.state.query = chosen
		sc.state.lastSelected = chosen
	} else if sc.state.wasOpen && !cb.Open() {
		sc.state.query = *sc.selected
	}
	sc.state.wasOpen = cb.Open()
}

func (sc searchableSelectCtx) renderPopup(cb ui.ComboboxParts, panel ui.Element, visible []string) {
	t := tokens(sc.c)
	popupPad := t.Space.Inset.ControlY
	itemRadius := concentricRadius(t.Radius.Floating, popupPad)
	winW, _ := sc.c.Size()
	maxPopupW := max(float32(280), min(float32(520), winW-32))
	applyMaterial(sc.c, panel.FillWidth().MinWidth(260).MaxWidth(maxPopupW).MaxHeight(260).
		Padding(popupPad), materialFloating).
		Children(func() {
			verticalFadeScroll(sc.c, "combo-"+sc.spec.Name, 248, sc.spec.Name, func() {
				sc.renderPopupItems(cb, visible, itemRadius)
			})
		})
	attachedEntrance(sc.c, panel, motionMenu, 260)
}

func (sc searchableSelectCtx) renderPopupItems(cb ui.ComboboxParts, visible []string, itemRadius float32) {
	t := tokens(sc.c)
	ui.Column(sc.c).FillWidth().Gap(t.Space.Rel.Atomic).Children(func() {
		if len(visible) == 0 {
			msg := tr(sc.c, "common.select.empty")
			if len(sc.spec.Options) > 0 {
				msg = fmt.Sprintf(sc.spec.EmptyFormat, strings.TrimSpace(sc.state.query))
			}
			prettyText(sc.c, msg).TextColor(t.Color.FgSecondary).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY)
			return
		}
		for _, opt := range visible {
			sc.renderPopupOption(cb, opt, itemRadius)
		}
	})
}

func (sc searchableSelectCtx) renderPopupOption(cb ui.ComboboxParts, opt string, itemRadius float32) {
	t := tokens(sc.c)
	item := cb.Item(opt).FillWidth().Label(opt).
		Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY).
		Radius(itemRadius)
	if item.Highlighted() {
		item.Background(t.Color.SurfaceHover)
	}
	picked := opt == *sc.selected
	weight := pick(picked, 700, 400)
	var overflowed bool
	item.Children(func() {
		ui.Row(sc.c).FillWidth().MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			ui.Box(sc.c).Size(14, 14).Shrink(0).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				if picked {
					components.Icon(sc.c, remixicon.Check).Size(13, 13).TextColor(t.Color.FgPrimary).Role(ui.RoleNone)
				}
			})
			_, overflowed = fadedMenuText(sc.c, opt, t.Type.Body, weight, t.Color.FgPrimary)
		})
	})
	if overflowed {
		studioTooltip(sc.c, item, opt)
	}
}
