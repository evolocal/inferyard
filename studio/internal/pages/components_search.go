package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	remixicon "inferyard/studio/internal/icons/kubai"
)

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
	selected *ui.Signal[string]
	query    *ui.Signal[string]
	spec     searchableSelectSpec
}

func searchableSelectField(selected *string, spec searchableSelectSpec) {
	if spec.StableHint {
		t := tokens()
		var msgEl ui.Element
		f := ui.Field(spec.Name, func() {
			ui.Column().Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Atomic)).Children(func() {
				renderSearchableSelectFieldBody(selected, spec)
				msgEl = stableFieldMessageSlot(spec.Description, "")
			})
		})
		if spec.Description != "" && msgEl.Valid() {
			f.DescribedBy(msgEl)
		}
		return
	}
	f := ui.Field(spec.Name, func() {
		renderSearchableSelectFieldBody(selected, spec)
	})
	if spec.Description != "" {
		f.Description(spec.Description)
	}
}

func renderSearchableSelectFieldBody(selected *string, spec searchableSelectSpec) {
	selSig := bindSignal(selected, true)
	querySig := ui.NewSignal(selSig.Peek())
	ui.Watch(selSig.Get, func(v, _ string) {
		if querySig.Peek() != v {
			querySig.Set(v)
		}
	})
	container := ui.Column().Style(s.Width(s.Fill), s.MaxWidth(420))
	sc := searchableSelectCtx{selected: selSig, query: querySig, spec: spec}
	container.Children(sc.renderCombobox)
}

func (sc searchableSelectCtx) renderCombobox() {
	c := ui.Current()
	t := tokens()
	cb := ui.ComboboxBase(sc.query)
	cb.Input.Placeholder(sc.spec.Placeholder)
	applyMaterial(cb.Input.Element, materialControl).
		Label(sc.spec.Name).
		Style(
			s.Width(s.Fill),
			s.MinHeight(t.Control.MD),
			s.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlX),
			s.Focused(s.BorderColor(t.Color.BorderFocus)),
		)

	cb.Popup(func(panel ui.Element) {
		sc.renderPopup(cb, panel)
	})
	ui.Watch(cb.Open, func(open, prev bool) {
		if prev && !open {
			cur := sc.selected.Peek()
			if sc.query.Peek() != cur {
				sc.query.Set(cur)
				if cb.Input.Focused() {
					c.Post(cb.Close)
				}
			}
		}
	})
}

func (sc searchableSelectCtx) renderPopup(cb *ui.ComboboxParts, panel ui.Element) {
	c := ui.Current()
	t := tokens()
	popupPad := t.Space.Inset.ControlY
	itemRadius := concentricRadius(t.Radius.Floating, popupPad)
	size := c.Size()
	maxPopupW := func() float32 {
		return max(float32(280), min(float32(520), size.Get().Width-32))
	}
	applyMaterial(panel, materialFloating).Style(
		s.Width(s.Fill),
		s.MinWidth(260),
		s.MaxWidth(maxPopupW),
		s.MaxHeight(260),
		s.Padding(popupPad),
	)
	verticalFadeScroll("combo-"+sc.spec.Name, 248, sc.spec.Name, func() {
		sc.renderPopupItems(cb, itemRadius)
	})
	attachedEntrance(panel, motionMenu, 260)
}

func (sc searchableSelectCtx) renderPopupItems(cb *ui.ComboboxParts, itemRadius float32) {
	t := tokens()
	visible := ui.NewMemoFunc(func() []string {
		if cb.Filtering() {
			return filterSearchableOptions(sc.spec.Options, cb.Filter())
		}
		return sc.spec.Options
	}, nil)
	ui.Column().Style(s.Width(s.Fill), s.Gap(t.Space.Rel.Atomic)).Children(func() {
		cb.Empty(func() {
			msg := func() string {
				if len(sc.spec.Options) > 0 {
					return fmt.Sprintf(sc.spec.EmptyFormat, strings.TrimSpace(sc.query.Get()))
				}
				return tr("common.select.empty")
			}
			ui.Text(msg).Style(s.Pretty(true), s.TextColor(t.Color.FgSecondary), s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY))
		})
		ui.For(visible, func(opt string) string { return opt }, func(opt string) {
			sc.renderPopupOption(cb, opt, itemRadius)
		})
	})
}

func (sc searchableSelectCtx) renderPopupOption(cb *ui.ComboboxParts, opt string, itemRadius float32) {
	t := tokens()
	item := cb.Item(opt).Label(opt).Style(
		s.Width(s.Fill),
		s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY),
		s.Radius(itemRadius),
		s.Checked(s.Background(t.Color.SurfaceHover)),
	).OnClick(func() {
		sc.selected.Set(opt)
	})
	picked := sc.selected.Peek() == opt
	weight := pick(picked, 700, 400)
	var overflowed bool
	item.Children(func() {
		ui.Row().Style(s.Width(s.Fill), s.MinWidth(0), s.Align(s.Center), s.Gap(t.Space.Rel.Tight)).Children(func() {
			ui.Box().Style(s.Width(14), s.Height(14), s.NoShrink(true), s.Align(s.Center), s.Justify(s.Center)).Children(func() {
				ui.Show(func() bool { return sc.selected.Get() == opt }, func() {
					design.Icon(remixicon.Check).Style(s.Width(13), s.Height(13), s.TextColor(t.Color.FgPrimary)).Role(ui.RoleNone)
				})
			})
			_, overflowed = fadedMenuText(opt, t.Type.Body, weight, t.Color.FgPrimary)
		})
	})
	if overflowed {
		studioTooltip(item, opt)
	}
}
