package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"strings"
	"weak"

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

type searchableSelectStateKey struct {
	ptr *string
}

type searchableSelectPersistState struct {
	query        *ui.Signal[string]
	open         bool
	filtering    bool
	lastSelected string
	activeGen    uint64
}

type searchableSelectCtx struct {
	selected        *ui.Signal[string]
	query           *ui.Signal[string]
	state           *searchableSelectPersistState
	gen             uint64
	reopen          bool
	reopenFiltering bool
	spec            searchableSelectSpec
}

func searchableSelectField(selected *string, spec searchableSelectSpec) {
	if spec.StableHint {
		t := design.TokensOf()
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
	var st *searchableSelectPersistState
	if selected != nil {
		st = pageWindowState(searchableSelectStateKey{ptr: selected}, func() searchableSelectPersistState {
			cur := selSig.Peek()
			return searchableSelectPersistState{
				query:        ui.NewSignal(cur),
				lastSelected: cur,
			}
		})
	}
	if st == nil {
		cur := selSig.Peek()
		st = &searchableSelectPersistState{
			query:        ui.NewSignal(cur),
			lastSelected: cur,
		}
	}
	st.activeGen++
	gen := st.activeGen
	reopen := st.open
	reopenFiltering := st.filtering
	var wp weak.Pointer[ui.Context]
	if c := safeCurrentContext(); c != nil {
		wp = weak.Make(c)
	}
	ui.OnCleanup(func() {
		if st.activeGen != gen {
			return
		}
		cleanup := func() {
			if st.activeGen == gen {
				st.open = false
				st.filtering = false
				if st.query.Peek() != st.lastSelected {
					st.query.Set(st.lastSelected)
				}
			}
		}
		if ctx := wp.Value(); ctx != nil {
			ctx.Post(cleanup)
		} else {
			cleanup()
		}
	})
	ui.Watch(selSig.Get, func(v, _ string) {
		if st.activeGen != gen {
			return
		}
		if v != st.lastSelected {
			st.lastSelected = v
			if st.query.Peek() != v {
				st.query.Set(v)
			}
		}
	})
	container := ui.Column().Style(s.Width(s.Fill), s.MaxWidth(420))
	sc := &searchableSelectCtx{
		selected:        selSig,
		query:           st.query,
		state:           st,
		gen:             gen,
		reopen:          reopen,
		reopenFiltering: reopenFiltering,
		spec:            spec,
	}
	container.Children(sc.renderCombobox)
}

func (sc *searchableSelectCtx) renderCombobox() {
	c := ui.Current()
	t := design.TokensOf()
	cb := ui.ComboboxBase(sc.query)
	cb.Input.Placeholder(sc.spec.Placeholder)
	design.ApplyMaterial(cb.Input.Element, design.MaterialControl).
		Label(sc.spec.Name).
		Style(
			s.Width(s.Fill),
			s.MinHeight(t.Control.MD),
			s.Padding(t.Space.Inset.NestedY, t.Space.Inset.ControlX),
			s.Focused(s.BorderColor(t.Color.BorderFocus)),
		)
	if sc.reopen {
		if sc.reopenFiltering {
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
		sc.renderPopup(cb, panel)
	})
	ui.Effect(func() {
		ui.OnCleanup(func() {
			if (sc.state.activeGen != sc.gen || sc.state.open) && activePanel.Valid() {
				activePanel.Style(ui.Animate(nil))
			}
		})
	})
	ui.Watch(cb.Filtering, func(filtering, _ bool) {
		if sc.state.activeGen == sc.gen {
			sc.state.filtering = filtering
		}
	})
	ui.Watch(cb.Open, func(open, prev bool) {
		if sc.state.activeGen != sc.gen {
			return
		}
		sc.state.open = open
		if !open {
			sc.state.filtering = false
			sc.reopen = false
			sc.reopenFiltering = false
		}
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

func (sc *searchableSelectCtx) renderPopup(cb *ui.ComboboxParts, panel ui.Element) {
	c := ui.Current()
	t := design.TokensOf()
	popupPad := t.Space.Inset.ControlY
	itemRadius := design.ConcentricRadius(t.Radius.Floating, popupPad)
	size := c.Size()
	maxPopupW := func() float32 {
		return max(float32(280), min(float32(520), size.Get().Width-32))
	}
	design.ApplyMaterial(panel, design.MaterialFloating).Style(
		s.Width(s.Fill),
		s.MinWidth(260),
		s.MaxWidth(maxPopupW),
		s.MaxHeight(260),
		s.Padding(popupPad),
	)
	verticalFadeScroll("combo-"+sc.spec.Name, 248, sc.spec.Name, func() {
		sc.renderPopupItems(cb, itemRadius)
	})
	if sc.reopen {
		attachedExitTransition(panel, design.MotionMenu)
	} else {
		design.AttachedEntrance(panel, design.MotionMenu, 260)
	}
}

func (sc *searchableSelectCtx) renderPopupItems(cb *ui.ComboboxParts, itemRadius float32) {
	t := design.TokensOf()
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

func (sc *searchableSelectCtx) renderPopupOption(cb *ui.ComboboxParts, opt string, itemRadius float32) {
	t := design.TokensOf()
	item := cb.Item(opt).Label(opt).Style(
		s.Width(s.Fill),
		s.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY),
		s.Radius(itemRadius),
		s.Checked(s.Background(t.Color.SurfaceHover)),
	).OnClick(func() {
		sc.selected.Set(opt)
	})
	guardElementPress(item)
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
		design.Tooltip(item, opt)
	}
}
