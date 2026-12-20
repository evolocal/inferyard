package pages

import (
	"fmt"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/design"
)

type (
	sweepComboSearchKey struct{ key string }
	sweepComboScrollKey struct{ key string }
)

type sweepComboPickerSpec[T any] struct {
	cardKey, searchKey, barKey, title string
	icon                              func() *ui.SVG
	items                             []T
	picked                            int
	sel                               map[string]bool
	nameFn                            func(T) string
	matchFn                           func(T, string) bool
	renderRow                         func(T, bool, func(bool))
}

func renderSweepComboPickerCard[T any](spec sweepComboPickerSpec[T]) {
	t := design.TokensOf()
	card := sweepSectionFrame(spec.cardKey).Role(ui.RoleGroup).Label(spec.title).Style(s.Gap(t.Space.Rel.Tight))
	search := pageWindowState(sweepComboSearchKey{key: spec.searchKey}, func() selectSearchState { return selectSearchState{} })
	if search == nil {
		search = &selectSearchState{}
	}
	querySig := bindSignal(&search.query, false)
	countMinW := tabularSampleWidth(fmt.Sprintf("%d / %d", len(spec.items), len(spec.items)), currentTheme().Rem(.86), 400) + t.Space.Rel.Tight*2 + 2
	card.Children(func() {
		sweepSectionHeader(spec.title,
			func() {
				design.Icon(spec.icon).Style(s.Width(14), s.Height(14), s.TextColor(t.Color.FgSecondary), s.NoShrink(true))
			},
			func() {
				smBadge(fmt.Sprintf("%d / %d", spec.picked, len(spec.items)), design.StateNeutral, badgeSoft).Style(s.MinWidth(countMinW))
			})
		multiSelectFilterToolbar(spec.barKey, spec.title, &search.query, len(spec.items), spec.picked == len(spec.items), spec.picked == 0,
			func() {
				q := querySig.Peek()
				for _, item := range spec.items {
					if spec.matchFn(item, q) {
						spec.sel[spec.nameFn(item)] = true
					}
				}
				notifyActiveView()
			},
			func() {
				clear(spec.sel)
				notifyActiveView()
			})
		listHost := cardInsetWell(ui.Column().Key("sweep-combo-scroll-host-"+spec.cardKey).Style(s.Width(s.Fill), s.Height(196), s.Overflow(s.Clip)))
		var listScroll *ui.ScrollState
		if slot := pageWindowState(sweepComboScrollKey{key: spec.cardKey}, ui.NewScrollState); slot != nil {
			listScroll = *slot
		}
		if listScroll == nil {
			listScroll = ui.NewScrollState()
		}
		listHost.Children(func() {
			sc := design.ScrollView(design.ScrollViewOptions{}).Key("sweep-combo-scroll-"+spec.cardKey).
				Style(s.Width(s.Fill), s.Grow(1), s.MinHeight(0)).TrackScroll(listScroll).Scrollbars(false)
			sc.Children(func() {
				ui.Dynamic(func() {
					q := querySig.Get()
					matched := 0
					vStack(0, func() {
						for _, item := range spec.items {
							if !spec.matchFn(item, q) {
								continue
							}
							if matched > 0 {
								cardDivider()
							}
							matched++
							name := spec.nameFn(item)
							spec.renderRow(item, spec.sel[name], func(next bool) {
								spec.sel[name] = next
								notifyActiveView()
							})
						}
						if matched == 0 {
							studioSelectNoMatch(q, len(spec.items))
						}
					}).Style(s.PaddingEnd(max(t.Space.Inset.ControlY, scrollbarGutter)))
				})
			})
			design.RenderOverlayScrollbars(listHost, sc, design.OverlayScrollbarOptions{
				Key:          "sweep-combo-" + spec.cardKey,
				Scroll:       listScroll,
				Vertical:     true,
				HitZoneWidth: scrollbarGutter,
				SurfaceColor: t.Color.Sunken,
			})
		})
	})
}
