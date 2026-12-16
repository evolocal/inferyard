package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) modelEngineDialog(c *ui.Context) {
	st := &s.modelLibrary
	title := tr(c, "models.card.compare")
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
	studioDialog(c.Key("compare-model-engines"), &st.compareOpen, components.DialogOptions{Label: title}, func(panel ui.Element) {
		if len(ch.ready)+len(ch.install) == 0 {
			return
		}
		selected, manual := s.cardEngine(m, ch)
		panel.Width(c.Theme().Space(122)).MaxWidthPercent(92).Children(func() {
			design.DialogScrollScaffold(c, "model-engine-comparison", func() {
				heading(c, title, 2)
				secondaryCaption(c, m.Name).MaxLines(2)
			}, func() {
				for i, e := range ch.ready {
					s.compareEngineRow(c, ch, e, selected.Name == e.Name, i == 0, false)
				}
				for i, e := range ch.install {
					s.compareEngineRow(c, ch, e, false, i == 0 && len(ch.ready) == 0, true)
				}
			}, func() {
				dialogActionsRow(c, func() {
					button(c, tr(c, "common.close")).OnClick(func() { st.compareOpen = false })
					if !manual {
						return
					}
					primaryButton(c, tr(c, "models.card.follow")).OnClick(func() {
						delete(st.enginePicks, st.compareKey)
						st.compareOpen = false
					})
				})
			})
		})
	})
}

func (s *viewState) compareEngineRow(c *ui.Context, ch modelEngineChoices, e core.EngineAsset, selected, recommended, install bool) {
	t := tokens(c)
	label := modelEngineLabel(e)
	text := label
	if recommended {
		text = trf(c, pick(install, "models.card.recommend_install", "models.card.recommended_engine"), "engine", label)
	}
	row := ui.Column(c.Key("compare-"+e.Name)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Atomic).
		Padding(t.Space.Inset.NestedX).Radius(t.Radius.Inset).Border(1, t.Color.BorderDefault).
		Role(ui.RoleButton).Focusable().Label(trf(c, pick(install, "models.card.install_engine", "models.card.select_engine"), "engine", label))
	if selected {
		row.Background(t.Color.AccentSubtleBg).Border(1, stateScale(c, stateInfo).Fg)
	} else if row.Hovered() {
		row.Background(t.Color.SurfaceHover)
	}
	if install {
		row.Disabled(!s.activeNodeOnline() || s.busy)
	} else {
		row.Checked(selected)
	}
	row.Children(func() {
		hCenter(c, t.Space.Rel.Tight, func() {
			renderBrandEngineIcon(c, e.Family, 16, t.Color.FgSecondary)
			ui.Text(c, text).Grow(1).MinWidth(0).FontSize(t.Type.Body).FontWeight(600).TextColor(pick(recommended, stateScale(c, stateInfo).Fg, t.Color.FgPrimary))
			compareEngineAction(c, selected, install)
		}).FillWidth()
		details := []string{core.EngineDisplayVersion(e), core.ComputeBackendLabel(s.engineComputeBackend(e))}
		if !install {
			details = append(details, tr(c, "downloads.badge.installed"))
		}
		hWrapCenter(c, t.Space.Rel.Atomic, func() {
			secondaryCaption(c, strings.Join(nonEmptyStrings(details...), " · ")).Grow(1).FontFeatures("tnum")
			if rec := ch.speed(e); !install && rec.TokensPerSecond > 0 {
				captionNum(c, trf(c, "models.card.measured", "rate", fmt.Sprintf("%.1f", rec.TokensPerSecond))).FontWeight(600)
			}
		}).FillWidth()
	})
	if row.Clicked() {
		if install {
			s.openModelEngineInstall(e, ch.releases[e.Name])
		} else if !selected {
			setMap(&s.modelLibrary.enginePicks, s.modelLibrary.compareKey, e.Name)
		}
		s.modelLibrary.compareOpen = false
	}
}

func compareEngineAction(c *ui.Context, selected, install bool) {
	t := tokens(c)
	key, color := "models.card.choose", t.Color.FgSecondary
	if selected {
		key, color = "models.card.chosen", stateScale(c, stateInfo).Fg
	} else if install {
		key = "models.card.needs_install"
	}
	hCenter(c, t.Space.Rel.Atomic, func() {
		if selected || install {
			components.Icon(c, pick(selected, remixicon.Check, remixicon.Download)).Size(14, 14).TextColor(color)
		}
		ui.Text(c, tr(c, key)).FontSize(t.Type.Caption).FontWeight(600).TextColor(color)
	}).Shrink(0)
}
