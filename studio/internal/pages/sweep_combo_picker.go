package pages

import (
	"fmt"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/design"
)

type sweepComboPickerSpec[T any] struct {
	cardKey, searchKey, barKey, title string
	icon                              func() *ui.SVG
	items                             []T
	picked                            int
	sel                               map[string]bool
	nameFn                            func(T) string
	matchFn                           func(T, string) bool
	renderRow                         func(T, *bool)
}

func renderSweepComboPickerCard[T any](c *ui.Context, spec sweepComboPickerSpec[T]) {
	t := tokens(c)
	card := sweepSectionFrame(c, spec.cardKey).Role(ui.RoleGroup).Label(spec.title)
	search := ui.Local(card, spec.searchKey, func() selectSearchState { return selectSearchState{} })
	countMinW := tabularSampleWidth(c, fmt.Sprintf("%d / %d", len(spec.items), len(spec.items)), c.Theme().Rem(.86), 400) + t.Space.Rel.Tight*2 + 2
	card.Children(func() {
		sweepSectionHeader(c, spec.title,
			func() { components.Icon(c, spec.icon).Size(14, 14).TextColor(t.Color.FgSecondary).Shrink(0) },
			func() {
				smBadge(c, fmt.Sprintf("%d / %d", spec.picked, len(spec.items)), stateNeutral, badgeSoft).MinWidth(countMinW)
			})
		cardDivider(c)
		multiSelectFilterToolbar(c, spec.barKey, spec.title, &search.query, len(spec.items), spec.picked == len(spec.items), spec.picked == 0,
			func() {
				for _, item := range spec.items {
					if spec.matchFn(item, search.query) {
						spec.sel[spec.nameFn(item)] = true
					}
				}
			},
			func() { clear(spec.sel) })
		matched := 0
		listHost := ui.Column(c.Key("sweep-combo-scroll-host-" + spec.cardKey)).FillWidth().Height(196)
		listScroll := ui.Local(listHost, "scroll", func() ui.ScrollState { return ui.ScrollState{} })
		listHost.Children(func() {
			sc := components.ScrollView(c.Key("sweep-combo-scroll-"+spec.cardKey), components.ScrollViewOptions{}).
				FillWidth().Grow(1).MinHeight(0).TrackScroll(listScroll).Scrollbars(false)
			sc.Children(func() {
				vStack(c, t.Space.Rel.Atomic, func() {
					for _, item := range spec.items {
						if !spec.matchFn(item, search.query) {
							continue
						}
						matched++
						name := spec.nameFn(item)
						checked := spec.sel[name]
						spec.renderRow(item, &checked)
						spec.sel[name] = checked
					}
					if matched == 0 {
						studioSelectNoMatch(c, search.query, len(spec.items))
					}
				}).Padding(t.Space.Inset.NestedY, max(t.Space.Inset.NestedX, scrollbarGutter), t.Space.Inset.NestedY, t.Space.Inset.NestedY)
			})
			design.RenderOverlayScrollbars(c, listHost, sc, design.OverlayScrollbarOptions{
				Key:          "sweep-combo-" + spec.cardKey,
				Scroll:       listScroll,
				Vertical:     true,
				HitZoneWidth: scrollbarGutter,
				SurfaceColor: t.Color.Surface,
			})
		})
	})
}
