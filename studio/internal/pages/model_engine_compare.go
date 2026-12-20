package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) modelEngineDialog() {
	c := ui.Current()
	st := &s.modelLibrary
	title := tr("models.card.compare")
	var m core.ModelAsset
	var ch modelEngineChoices
	if st.compareOpen {
		m, _ = s.findModelAsset(st.compareKey.name)
		if !m.Available || s.modelEngineKey(m) != st.compareKey || s.selected != "models" || s.modelsTab != modelsTabInstalled {
			st.compareOpen = false
		} else {
			ch = s.modelEngineChoices(m, s.modelEngineInventory(s.activeRegistry().Engines))
			if len(ch.ready)+len(ch.install) == 0 {
				st.compareOpen = false
			}
		}
	}
	studioDialog(&st.compareOpen, design.DialogOptions{Label: title}, func(panel ui.Element) {
		if len(ch.ready)+len(ch.install) == 0 {
			return
		}
		selected, manual := s.cardEngine(m, ch)
		panel.Style(style.Width(c.Theme().Space(122)), style.MaxWidth(style.Percent(92)))
		design.DialogScrollScaffold("model-engine-comparison", func() {
			heading(title, 2)
			secondaryCaption(m.Name).Style(style.MaxLines(2))
		}, func() {
			cardInsetWell(ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0))).Children(func() {
				rowIdx := 0
				for i, e := range ch.ready {
					if rowIdx > 0 {
						cardDivider()
					}
					rowIdx++
					s.compareEngineRow(ch, e, selected.Name == e.Name, i == 0, false)
				}
				for i, e := range ch.install {
					if rowIdx > 0 {
						cardDivider()
					}
					rowIdx++
					s.compareEngineRow(ch, e, false, i == 0 && len(ch.ready) == 0, true)
				}
			})
		}, func() {
			dialogActionsRow(func() {
				button(tr("common.close")).OnClick(func() {
					st.compareOpen = false
					s.notify()
				})
				if !manual {
					return
				}
				primaryButton(tr("models.card.follow")).OnClick(func() {
					delete(st.enginePicks, st.compareKey)
					st.compareOpen = false
					s.notify()
				})
			})
		})
	})
}

func (s *viewState) compareEngineRow(ch modelEngineChoices, e core.EngineAsset, selected, recommended, install bool) {
	t := design.TokensOf()
	label := modelEngineLabel(e)
	text := label
	if recommended {
		text = trf(pick(install, "models.card.recommend_install", "models.card.recommended_engine"), "engine", label)
	}
	rowAttrs := []style.Attr{
		style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic),
		style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
		style.Cursor(style.CursorPointer),
	}
	if selected {
		rowAttrs = append(rowAttrs, style.Background(t.Color.AccentSelection))
		if currentPreferences().HighContrast {
			rowAttrs = append(rowAttrs, style.BorderWidth(1), style.BorderColor(t.Color.Accent))
		}
	} else {
		rowAttrs = append(rowAttrs, style.Background(style.Transparent), style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed)))
	}
	row := ui.Column().Key("compare-" + e.Name).Style(rowAttrs...).
		Role(ui.RoleButton).Focusable().Label(trf(pick(install, "models.card.install_engine", "models.card.select_engine"), "engine", label))
	if install {
		row.Disabled(!s.activeNodeOnline() || s.busy)
	} else {
		row.Checked(selected)
	}
	row.Children(func() {
		hCenter(t.Space.Rel.Tight, func() {
			renderBrandEngineIcon(e.Family, 16, t.Color.FgSecondary)
			ui.Text(text).Style(style.Grow(1), style.MinWidth(0), style.FontSize(t.Type.Body), style.FontWeight(600), style.TextColor(pick(recommended, design.StateScale(design.StateInfo).Fg, t.Color.FgPrimary)))
			compareEngineAction(selected, install)
		}).Style(style.Width(style.Fill))
		details := []string{core.EngineDisplayVersion(e), core.ComputeBackendLabel(s.engineComputeBackend(e))}
		if !install {
			details = append(details, tr("downloads.badge.installed"))
		}
		hWrapCenter(t.Space.Rel.Atomic, func() {
			secondaryCaption(strings.Join(nonEmptyStrings(details...), " · ")).Style(style.Grow(1), style.FontFeatures("tnum"))
			if rec := ch.speed(e); !install && rec.TokensPerSecond > 0 {
				captionNum(trf("models.card.measured", "rate", fmt.Sprintf("%.1f", rec.TokensPerSecond))).Style(style.FontWeight(600))
			}
		}).Style(style.Width(style.Fill))
	})
	row.OnClick(func() {
		if install {
			s.openModelEngineInstall(e, ch.releases[e.Name])
		} else if !selected {
			setMap(&s.modelLibrary.enginePicks, s.modelLibrary.compareKey, e.Name)
		}
		s.modelLibrary.compareOpen = false
		s.notify()
	})
}

func compareEngineAction(selected, install bool) {
	t := design.TokensOf()
	key, color := "models.card.choose", t.Color.FgSecondary
	if selected {
		key, color = "models.card.chosen", design.StateScale(design.StateInfo).Fg
	} else if install {
		key = "models.card.needs_install"
	}
	hCenter(t.Space.Rel.Atomic, func() {
		if selected || install {
			design.Icon(pick(selected, remixicon.Check, remixicon.Download)).Style(style.Width(14), style.Height(14), style.TextColor(color))
		}
		ui.Text(tr(key)).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(color))
	}).Style(style.NoShrink(true))
}
