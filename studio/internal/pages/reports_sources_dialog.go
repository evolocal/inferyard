package pages

import (
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) reportSourcesDialog() {
	dirty := s.reportDialogOpen && s.reportChoices.Len() > 0
	drawerTitle := tr("reports.action.create_from_history")
	drawer(&s.reportDialogOpen, drawerOptions{
		Label: drawerTitle, Title: drawerTitle, Width: currentTheme().Space(140),
		GuardClose: dirty, SuspendDismiss: s.reportDiscardConfirm,
		OnCloseAttempt: func() {
			s.reportDiscardConfirm = true
			notifyActiveView()
		},
	}, func(panel ui.Element) {
		panel.Key("report-sources-drawer")
		s.reportSourcesDialogBody()
	})
	confirmAlertDialog(&s.reportDiscardConfirm, tr("reports.dialog.discard_aria"), tr("reports.dialog.discard_title"), tr("reports.dialog.discard_message"), tr("reports.dialog.discard_confirm"), tr("reports.dialog.discard_cancel"), false, func() {
		s.reportChoices.Clear()
		s.reportDialogOpen = false
		notifyActiveView()
	})
}

func (s *viewState) reportSourcesDialogBody() {
	t := design.TokensOf()
	body := ui.Column().Key("report-sources-body").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0), style.Gap(t.Space.Rel.Group))
	hydrating := !s.loaded || s.hydrating
	showHydrating := delayedVisible(body, "report-sources-load", hydrating)
	body.Children(func() {
		secondaryCaption(tr("reports.dialog.select_runs"))
		runs := s.historyRuns()
		s.reportSourcesStatusView(runs, hydrating, showHydrating)
		s.pruneReportChoices(runs)
		if len(runs) > 0 {
			s.reportSourcesList(runs)
		}
		s.reportSourcesFooter(runs)
	})
}

func (s *viewState) reportSourcesStatusView(runs []core.RunSummary, hydrating, showHydrating bool) {
	t := design.TokensOf()
	switch {
	case s.historyError != nil:
		renderErr := func() {
			errorRecoveryBanner(s.historyError, func() {
				refreshIconButton(tr("reports.dialog.retry_load"), false).OnClick(func() {
					s.refreshAction()
					notifyActiveView()
				})
			})
		}
		if len(runs) == 0 {
			ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(220)).Children(renderErr)
		} else {
			renderErr()
		}
	case len(runs) > 0:
		collapseReveal("report-sources-hydrating", showHydrating, 0, func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
				activitySpinner(tr("reports.dialog.loading"))
				secondaryCaption(tr("reports.dialog.loading"))
			})
		})
	case hydrating:
		ui.Row().Key("report-sources-empty-loading").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(220), style.Align(style.Center), style.Justify(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			if showHydrating {
				activitySpinner(tr("reports.dialog.loading"))
				secondaryCaption(tr("reports.dialog.loading"))
			}
		})
	default:
		ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(220), style.Justify(style.Center)).Children(func() {
			emptyGuideCard(emptyGuideOptions{
				Icon: remixicon.FileText, Title: tr("reports.dialog.empty"), Surface: emptySunken,
				Action: func() {
					primaryButton(tr("shell.nav.new_task")).OnClick(func() {
						s.reportDialogOpen = false
						s.newBenchmark()
						notifyActiveView()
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

func (s *viewState) reportSourcesList(runs []core.RunSummary) {
	t := design.TokensOf()
	itemRadius := design.ConcentricRadius(t.Radius.Inset, t.Space.Rel.Atomic)
	srcWrap := ui.Column().Key("report-sources-wrap").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(220), style.Gap(t.Space.Rel.Atomic), siblingPositionTransition())
	srcSearch := pageWindowState("report-sources-search", func() selectSearchState { return selectSearchState{} })
	if srcSearch == nil {
		srcSearch = &selectSearchState{}
	}
	_ = bindSignal(&srcSearch.query, true)
	srcWrap.Children(func() {
		multiSelectFilterToolbar("report-sources-bar", tr("reports.dialog.sources_list_aria"), &srcSearch.query, len(runs),
			s.reportChoices.Len() >= min(len(runs), 100), s.reportChoices.Len() == 0,
			func() {
				s.selectMatchingReportSources(runs, srcSearch.query)
				notifyActiveView()
			},
			func() {
				s.reportChoices.Clear()
				notifyActiveView()
			},
		)
		matched := 0
		listHost := design.ApplyMaterial(ui.Column().Key("report-sources-host").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(200), style.Overflow(style.Clip)), design.MaterialSunken)
		var listScroll *ui.ScrollState
		if slot := pageWindowState("report-sources-scroll", ui.NewScrollState); slot != nil {
			listScroll = *slot
		}
		if listScroll == nil {
			listScroll = ui.NewScrollState()
		}
		listHost.Children(func() {
			sc := ui.ScrollView().Key("report-sources").Style(style.Width(style.Fill), style.Grow(1), style.MinHeight(0)).
				TrackScroll(listScroll).Scrollbars(false).Label(tr("reports.dialog.sources_list_aria"))
			ui.Effect(func() {
				y, maxY := listScroll.Y(), listScroll.MaxY()
				hostH := listHost.Size().Get().Height
				if hostH <= 0 {
					hostH = 240
				}
				fadeFrac := min(float32(0.14), max(float32(0.04), 18/hostH))
				canTop := y > 1
				canBottom := maxY > 1 && y < maxY-1
				if g, ok := verticalFadeMask(canTop, canBottom, fadeFrac); ok {
					sc.Mask(ui.Mask{Image: g})
				} else {
					sc.Mask()
				}
			})
			padX := max(t.Space.Inset.NestedX, scrollbarGutter)
			sc.Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, padX, t.Space.Inset.NestedY, padX)).Children(func() {
					for _, r := range runs {
						primary, meta := historySourceTitle(r), historySourceMeta(r)
						if !selectQueryMatches(srcSearch.query, primary, meta) {
							continue
						}
						matched++
						s.reportSourceChoiceRow(r.Path, primary, meta, itemRadius)
					}
					if matched == 0 {
						studioSelectNoMatch(srcSearch.query, len(runs))
					}
				})
			})
			design.RenderOverlayScrollbars(listHost, sc, design.OverlayScrollbarOptions{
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

func (s *viewState) reportSourceChoiceRow(path, primary, meta string, itemRadius float32) {
	t := design.TokensOf()
	checked := s.reportChoices.Has(path)
	rowAttrs := []style.Attr{
		style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic),
		style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX), style.Radius(itemRadius),
	}
	if checked {
		rowAttrs = append(rowAttrs, style.Background(t.Color.AccentSelection))
	} else {
		rowAttrs = append(rowAttrs, style.Hover(style.Background(t.Color.SurfaceHover)))
	}
	row := ui.Column().Key(path).Style(rowAttrs...)
	setChoice := func(on bool) {
		if on {
			s.reportChoices.Add(path)
		} else {
			s.reportChoices.Remove(path)
		}
	}
	checkedSig := ui.NewSignal(checked)
	initialized, cbHandled := false, false
	ui.Watch(checkedSig.Get, func(on, _ bool) {
		if !initialized {
			initialized = true
			return
		}
		if on != s.reportChoices.Has(path) {
			cbHandled = true
			setChoice(on)
			notifyActiveView()
		}
	})
	row.Children(func() {
		design.Checkbox(checkedSig, primary).Disabled(s.busy)
		captionNum(meta).Style(style.MinWidth(0))
	})
	if !s.busy {
		row.OnClick(func() {
			if cbHandled {
				cbHandled = false
				return
			}
			setChoice(!s.reportChoices.Has(path))
			notifyActiveView()
		})
	}
}

func (s *viewState) reportSourcesFooter(runs []core.RunSummary) {
	t := design.TokensOf()
	count := s.reportChoices.Len()
	createReason := pick(count < 1 || count > 100, tr("reports.dialog.selection_range_hint"), "")
	cardDivider()
	hWrapCenter(t.Space.Rel.Tight, func() {
		ui.Text(trf("reports.dialog.selected_count", "count", count)).Style(style.FontSize(t.Type.Caption), style.FontFeatures("tnum"), style.TextColor(pick(count > 100, t.Color.Danger.Fg, t.Color.FgSecondary)), style.Grow(1))
		button(tr("common.close")).OnClick(func() {
			if s.reportChoices.Len() > 0 {
				s.reportDiscardConfirm = true
			} else {
				s.reportDialogOpen = false
			}
			notifyActiveView()
		})
		design.WithDisabledTooltip(createReason, func() ui.Element {
			return primaryActionButton(tr("reports.dialog.create"), s.actionBusy("create-report")).Disabled(s.busy || count < 1 || count > 100).OnClick(func() {
				var paths []string
				for _, r := range runs {
					if s.reportChoices.Has(r.Path) {
						paths = append(paths, r.Path)
					}
				}
				s.reportDialogOpen = false
				s.createReportFromPaths(paths)
				notifyActiveView()
			})
		})
	}).Style(style.Width(style.Fill))
}
