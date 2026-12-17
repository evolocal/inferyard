package pages

import (
	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) reportSourcesDialog(c *ui.Context) {
	dirty := s.reportDialogOpen && s.reportChoices.Len() > 0
	c.Key("report-sources-drawer")
	drawerTitle := tr(c, "reports.action.create_from_history")
	drawer(c, &s.reportDialogOpen, drawerOptions{
		Label: drawerTitle, Title: drawerTitle, Width: c.Theme().Space(140),
		GuardClose: dirty, SuspendDismiss: s.reportDiscardConfirm,
		OnCloseAttempt: func() { s.reportDiscardConfirm = true },
	}, func(ui.Element) {
		s.reportSourcesDialogBody(c)
	})
	if confirmAlertDialog(c, &s.reportDiscardConfirm, tr(c, "reports.dialog.discard_aria"), tr(c, "reports.dialog.discard_title"), tr(c, "reports.dialog.discard_message"), tr(c, "reports.dialog.discard_confirm"), tr(c, "reports.dialog.discard_cancel"), false) == components.DialogConfirmed {
		s.reportChoices.Clear()
		s.reportDialogOpen = false
	}
}

func (s *viewState) reportSourcesDialogBody(c *ui.Context) {
	t := tokens(c)
	body := ui.Column(c.Key("report-sources-body")).FillWidth().Grow(1).MinHeight(0).Gap(t.Space.Rel.Group)
	hydrating := !s.loaded || s.hydrating
	showHydrating := delayedVisible(c, body, "report-sources-load", hydrating)
	body.Children(func() {
		secondaryCaption(c, tr(c, "reports.dialog.select_runs"))
		runs := s.historyRuns()
		s.reportSourcesStatusView(c, runs, hydrating, showHydrating)
		s.pruneReportChoices(runs)
		if len(runs) > 0 {
			s.reportSourcesList(c, runs)
		}
		s.reportSourcesFooter(c, runs)
	})
}

func (s *viewState) reportSourcesStatusView(c *ui.Context, runs []core.RunSummary, hydrating, showHydrating bool) {
	t := tokens(c)
	switch {
	case s.historyError != nil:
		renderErr := func() {
			errorRecoveryBanner(c, s.historyError, func() {
				refreshIconButton(c, tr(c, "reports.dialog.retry_load"), false).OnClick(s.refreshAction)
			})
		}
		if len(runs) == 0 {
			ui.Column(c).FillWidth().Grow(1).MinHeight(220).Children(renderErr)
		} else {
			renderErr()
		}
	case len(runs) > 0:
		collapseReveal(c, "report-sources-hydrating", showHydrating, 0, func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
				activitySpinner(c, tr(c, "reports.dialog.loading"))
				secondaryCaption(c, tr(c, "reports.dialog.loading"))
			})
		})
	case hydrating:
		ui.Row(c.Key("report-sources-empty-loading")).FillWidth().Grow(1).MinHeight(220).AlignItems(ui.Center).Justify(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			if showHydrating {
				activitySpinner(c, tr(c, "reports.dialog.loading"))
				secondaryCaption(c, tr(c, "reports.dialog.loading"))
			}
		})
	default:
		ui.Column(c).FillWidth().Grow(1).MinHeight(220).Justify(ui.Center).Children(func() {
			emptyGuideCard(c, emptyGuideOptions{
				Icon: remixicon.FileText, Title: tr(c, "reports.dialog.empty"), Surface: emptySunken,
				Action: func() {
					primaryButton(c, tr(c, "shell.nav.new_task")).OnClick(func() {
						s.reportDialogOpen = false
						s.newBenchmark()
					})
				},
			})
		})
	}
}

func (s *viewState) pruneReportChoices(runs []core.RunSummary) {
	known := make(map[any]bool, len(runs))
	for _, r := range runs {
		known[r.Path] = true
	}
	for path := range s.reportChoices.All() {
		if !known[path] {
			s.reportChoices.Remove(path)
		}
	}
}

func (s *viewState) reportSourcesList(c *ui.Context, runs []core.RunSummary) {
	t := tokens(c)
	itemRadius := concentricRadius(t.Radius.Inset, t.Space.Rel.Atomic)
	srcWrap := ui.Column(c.Key("report-sources-wrap")).FillWidth().Grow(1).MinHeight(220).Gap(t.Space.Rel.Atomic).Transition(siblingPositionTransition(c))
	srcSearch := ui.Local(srcWrap, "report-sources-search", func() selectSearchState { return selectSearchState{} })
	srcWrap.Children(func() {
		multiSelectFilterToolbar(c, "report-sources-bar", tr(c, "reports.dialog.sources_list_aria"), &srcSearch.query, len(runs),
			s.reportChoices.Len() >= min(len(runs), 100), s.reportChoices.Len() == 0,
			func() { s.selectMatchingReportSources(runs, srcSearch.query) },
			func() { s.reportChoices.Clear() },
		)
		matched := 0
		listHost := applyMaterial(c, ui.Column(c.Key("report-sources-host")).FillWidth().Grow(1).MinHeight(200).Clip(), materialSunken)
		listScroll := ui.Local(listHost, "report-sources-scroll", func() ui.ScrollState { return ui.ScrollState{} })
		canTop := listScroll.Y > 1
		canBottom := listScroll.MaxY > 1 && listScroll.Y < listScroll.MaxY-1
		hostH := listHost.LayoutBounds().H
		if hostH <= 0 {
			hostH = 240
		}
		fadeFrac := min(float32(0.14), max(float32(0.04), 18/hostH))
		listHost.Children(func() {
			sc := ui.Scroll(c.Key("report-sources")).FillWidth().Grow(1).MinHeight(0).
				TrackScroll(listScroll).Scrollbars(false).Label(tr(c, "reports.dialog.sources_list_aria"))
			if g, ok := verticalFadeMask(canTop, canBottom, fadeFrac); ok {
				sc.MaskLinearGradient(g)
			}
			padX := max(t.Space.Inset.NestedX, scrollbarGutter)
			sc.Children(func() {
				ui.Column(c).FillWidth().Gap(t.Space.Rel.Atomic).
					Padding(t.Space.Inset.NestedY, padX, t.Space.Inset.NestedY, padX).Children(func() {
					for _, r := range runs {
						primary, meta := historySourceTitle(r), historySourceMeta(r)
						if !selectQueryMatches(srcSearch.query, primary, meta) {
							continue
						}
						matched++
						s.reportSourceChoiceRow(c, r.Path, primary, meta, itemRadius)
					}
					if matched == 0 {
						studioSelectNoMatch(c, srcSearch.query, len(runs))
					}
				})
			})
			design.RenderOverlayScrollbars(c, listHost, sc, design.OverlayScrollbarOptions{
				Key:          "report-sources",
				Scroll:       listScroll,
				Vertical:     true,
				HitZoneWidth: scrollbarGutter,
				SurfaceColor: t.Color.Sunken,
			})
		})
	})
}

func (s *viewState) selectMatchingReportSources(runs []core.RunSummary, query string) {
	for _, r := range runs {
		if s.reportChoices.Len() >= 100 {
			break
		}
		if selectQueryMatches(query, historySourceTitle(r), historySourceMeta(r)) {
			s.reportChoices.Add(r.Path)
		}
	}
}

func (s *viewState) reportSourceChoiceRow(c *ui.Context, path, primary, meta string, itemRadius float32) {
	t := tokens(c)
	checked := s.reportChoices.Has(path)
	row := ui.Column(c.Key(path)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Atomic).Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX).Radius(itemRadius)
	if checked {
		row.Background(t.Color.AccentSelection)
	} else if row.Hovered() {
		row.Background(t.Color.SurfaceHover)
	}
	setChoice := func(on bool) {
		if on {
			s.reportChoices.Add(path)
		} else {
			s.reportChoices.Remove(path)
		}
	}
	var cbChanged bool
	row.Children(func() {
		if components.Checkbox(c, &checked, primary).Disabled(s.busy).Changed() {
			cbChanged = true
			setChoice(checked)
		}
		captionNum(c, meta).MinWidth(0)
	})
	if !s.busy && !cbChanged && row.Clicked() {
		setChoice(!checked)
	}
}

func (s *viewState) reportSourcesFooter(c *ui.Context, runs []core.RunSummary) {
	t := tokens(c)
	count := s.reportChoices.Len()
	createReason := pick(count < 1 || count > 100, tr(c, "reports.dialog.selection_range_hint"), "")
	cardDivider(c)
	hWrapCenter(c, t.Space.Rel.Tight, func() {
		ui.Text(c, trf(c, "reports.dialog.selected_count", "count", count)).FontSize(t.Type.Caption).FontFeatures("tnum").
			TextColor(pick(count > 100, t.Color.Danger.Fg, t.Color.FgSecondary)).Grow(1)
		button(c, tr(c, "common.close")).OnClick(func() {
			if s.reportChoices.Len() > 0 {
				s.reportDiscardConfirm = true
			} else {
				s.reportDialogOpen = false
			}
		})
		withDisabledTooltip(c, createReason, func() ui.Element {
			return primaryActionButton(c, tr(c, "reports.dialog.create"), s.actionBusy("create-report")).Disabled(s.busy || count < 1 || count > 100).OnClick(func() {
				var paths []string
				for _, r := range runs {
					if s.reportChoices.Has(r.Path) {
						paths = append(paths, r.Path)
					}
				}
				s.reportDialogOpen = false
				s.createReportFromPaths(c, paths)
			})
		})
	}).FillWidth()
}
