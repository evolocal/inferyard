package pages

import (
	"fmt"
	"inferyard/studio/internal/design"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) leaderboardPageHeader() pageHeaderSpec {
	c := ui.Current()
	if s.isViewingPublicUserFrom("leaderboard") {
		return s.publicUserPageHeader()
	}
	lb := s.ensureLeaderboardInited()
	busy := (lb.tab == leaderboardTabPelican && lb.pelicanFetching) ||
		((lb.tab == leaderboardTabAggregates || lb.tab == leaderboardTabSubmissions) && lb.publicFetching)
	return pageHeaderSpec{
		title: tr("community.leaderboard.title"),
		actions: func() {
			headerRefreshIconButton(tr("community.action.refresh"), busy).OnClick(func() {
				if busy {
					return
				}
				if lb.tab == leaderboardTabPelican {
					s.ensurePelicanLoaded(true)
				} else {
					lb.officialRows, lb.metaIdx = loadOfficialLeaderboardData()
					lb.officialLoaded = true
					s.ensureLeaderboardPublicLoaded(true)
				}
				s.notify()
			})
			webURL := community.BenchmarksWebURL()
			if lb.tab == leaderboardTabPelican {
				webURL = community.PelicanWebURL()
			}
			headerPlainIconButton(remixicon.ExternalLink, tr("community.action.open_in_browser")).OnClick(func() {
				c.OpenURLThen(webURL, nil)
			})
		},
	}
}

func (s *viewState) leaderboardView() {
	if s.isViewingPublicUserFrom("leaderboard") {
		s.publicUserView()
		return
	}
	lb := s.ensureLeaderboardInited()
	t := tokens()
	prevTab := lb.tab
	tabDraft := bindSettingDraft(lb.tab, func(next int) {
		if next == lb.tab {
			return
		}
		lb.tab = next
		lb.page = 0
		if prevTab == leaderboardTabPelican {
			s.releasePelicanSVGStage()
		}
		if next == leaderboardTabPelican {
			s.ensurePelicanLoaded(false)
		} else if next == leaderboardTabAggregates || next == leaderboardTabSubmissions {
			s.ensureLeaderboardPublicLoaded(false)
		}
	})
	s.pageUnderlineTabs(tabDraft,
		tr("community.leaderboard.tab.official"),
		tr("community.leaderboard.tab.aggregates"),
		tr("community.leaderboard.tab.submissions"),
		tr("community.leaderboard.tab.pelican"),
	)
	if lb.tab == leaderboardTabAggregates || lb.tab == leaderboardTabSubmissions {
		s.ensureLeaderboardPublicLoaded(false)
	} else if lb.tab == leaderboardTabPelican {
		s.ensurePelicanLoaded(false)
	}

	tabPanel("leaderboard", lb.tab, t.Space.Rel.Section, func() {
		if lb.tab == leaderboardTabPelican {
			s.renderPelicanGallery()
			return
		}
		s.renderLeaderboardTableTab(lb)
	})
}

func (s *viewState) renderLeaderboardTableTab(lb *leaderboardUIState) {
	t := tokens()
	if lb.tab != leaderboardTabOfficial && lb.publicError != "" {
		noticeBanner(noticeBannerOptions{
			Key:     "leaderboard-fetch-error",
			Kind:    stateDanger,
			Size:    bannerCompact,
			Message: trf("community.leaderboard.load_failed", "error", lb.publicError),
			Actions: func() {
				inlineButton(design.ButtonSecondary, tr("common.retry")).OnClick(func() {
					s.ensureLeaderboardPublicLoaded(true)
					s.notify()
				})
			},
		})
	}

	rawRows := s.activeLeaderboardRows()
	opts := collectLeaderboardFilterOptions(rawRows)
	if lb.tab == leaderboardTabOfficial || lb.publicLoaded {
		reconcileLeaderboardFilters(&lb.filters, opts)
	}
	filtered := filterLeaderboardRows(rawRows, lb.filters)
	sorted := sortLeaderboardRows(filtered, lb.filters.SortKey, lb.filters.SortAsc)
	summary := computeLeaderboardSummary(sorted)

	s.renderLeaderboardKPIStrip(summary)
	s.renderLeaderboardFilterBar(lb, opts)

	if lb.tab != leaderboardTabOfficial && lb.publicFetching && len(rawRows) == 0 {
		sunkenColumn(t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Rel.Tight, func() {
			hCenter(t.Space.Rel.Tight, func() {
				dotLoader(dots.PatternOrbit, 16, t.Color.Accent, tr("community.leaderboard.loading"))
				secondaryCaption(tr("community.leaderboard.loading"))
			})
			design.Skeleton(design.SkeletonOptions{Lines: 4, Label: tr("community.leaderboard.loading")})
		}).Key("leaderboard-loading")
		return
	}

	if len(sorted) == 0 {
		s.renderLeaderboardEmpty(lb, len(rawRows))
		return
	}

	effGroup := effectiveLeaderboardGroup(lb.tab, lb.filters.GroupBy)
	groups := groupLeaderboardRows(sorted, effGroup)
	pageGroups, curPage, totalPages := paginateSlice(groups, &lb.page, leaderboardPageSize)

	groupedSection(trf("community.leaderboard.results_heading", "rows", len(sorted), "groups", len(groups)), nil, func() {
		listEl := ui.Column().Key("leaderboard-list").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic))
		anchors := make([]scrollGroupAnchor, 0, len(pageGroups))
		listEl.Children(func() {
			for i, grp := range pageGroups {
				if i > 0 {
					cardDivider()
				}
				lbl := strings.TrimSpace(grp.Label)
				if lbl == "" {
					lbl = grp.Lead.ModelTitle
				}
				col := s.renderLeaderboardGroup(lb, grp, effGroup != leaderboardGroupNone)
				anchors = append(anchors, scrollGroupAnchor{label: lbl, target: col})
			}
		})
		if lookup := buildGroupLabelLookupFromParent(anchors); lookup != nil {
			registerPageGroupLabel(lookup)
		}
	})

	if totalPages > 1 {
		status := trf("community.pagination.status", "page", curPage+1, "total", totalPages)
		renderPagerBar(&lb.page, totalPages, status, tr("community.pagination.prev"), tr("community.pagination.next"), t.Control.MD)
	}
}

func (s *viewState) renderLeaderboardKPIStrip(sum leaderboardSummary) {
	bestRate := "—"
	if sum.BestPassRate != nil {
		bestRate = fmt.Sprintf("%.1f%%", *sum.BestPassRate*100)
	}
	bestSpeed := "—"
	speedUnit := ""
	if sum.BestSpeed != nil {
		bestSpeed = fmt.Sprintf("%.1f", *sum.BestSpeed)
		speedUnit = "tok/s"
	}
	kpiStrip([]kpiStripItem{
		{
			Icon:  remixicon.Box,
			Label: tr("community.leaderboard.kpi.models"),
			Value: fmt.Sprintf("%d", sum.ModelCount),
			Sub:   trf("community.leaderboard.kpi.records_sub", "count", sum.TotalRows),
		},
		{
			Icon:  remixicon.CircleCheck,
			Label: tr("community.leaderboard.kpi.best_pass"),
			Value: bestRate,
		},
		{
			Icon:  remixicon.Gauge,
			Label: tr("community.leaderboard.kpi.best_speed"),
			Value: bestSpeed,
			Unit:  speedUnit,
		},
		{
			Icon:  remixicon.Cpu,
			Label: tr("community.leaderboard.kpi.hardware"),
			Value: fmt.Sprintf("%d", sum.HardwareCnt),
		},
	})
}

func (s *viewState) renderLeaderboardFilterBar(lb *leaderboardUIState, opts leaderboardFilterOptions) {
	t := tokens()
	resetPage := func() { lb.page = 0 }
	cardColumn(t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			bindSignal(&lb.filters.Query, true, func(string) { lb.page = 0 })
			searchQueryBox(&lb.filters.Query, tr("community.leaderboard.search_placeholder"), 240).
				Key("lb-search").
				Style(style.Grow(1), style.MinWidth(180))
			reasoningDraft := bindSettingDraft(lb.filters.Reasoning, func(v string) {
				lb.filters.Reasoning = v
				lb.page = 0
			})
			segmentedControl(tr("community.leaderboard.filter.reasoning"), reasoningDraft, []design.NativeSelectOption[string]{
				{Value: leaderboardReasonAll, Label: tr("community.leaderboard.reasoning.all")},
				{Value: leaderboardReasonOn, Label: tr("community.leaderboard.reasoning.on")},
				{Value: leaderboardReasonOff, Label: tr("community.leaderboard.reasoning.off")},
			}).Key("lb-reasoning")
		})
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			hwDraft := bindSettingDraft(lb.filters.Hardware, func(v string) { lb.filters.Hardware = v; lb.page = 0 })
			renderLeaderboardSelect("lb-hw", tr("community.leaderboard.filter.hardware"), hwDraft,
				tr("community.leaderboard.filter.all_hardware"), opts.Hardwares, opts.HWLabels, 155)
			engDraft := bindSettingDraft(lb.filters.Engine, func(v string) { lb.filters.Engine = v; lb.page = 0 })
			renderLeaderboardSelect("lb-engine", tr("community.leaderboard.filter.engine"), engDraft,
				tr("community.leaderboard.filter.all_engines"), opts.Engines, nil, 128)
			quantDraft := bindSettingDraft(lb.filters.Quant, func(v string) { lb.filters.Quant = v; lb.page = 0 })
			renderLeaderboardSelect("lb-quant", tr("community.leaderboard.filter.quant"), quantDraft,
				tr("community.leaderboard.filter.all_quants"), opts.Quants, nil, 118)
			suiteDraft := bindSettingDraft(lb.filters.Suite, func(v string) {
				lb.filters.Suite = v
				if !isOSOpsSuite(v) && isLeaderboardOSSortKey(lb.filters.SortKey) {
					lb.filters.SortKey = leaderboardSortPassRate
					lb.filters.SortAsc = false
				}
				lb.page = 0
			})
			renderLeaderboardSelect("lb-suite", tr("community.leaderboard.filter.suite"), suiteDraft,
				tr("community.leaderboard.filter.all_suites"), opts.Suites, nil, 128)
			groupDraft := bindSettingDraft(lb.filters.GroupBy, func(v string) { lb.filters.GroupBy = v; lb.page = 0 })
			renderLeaderboardGroupSelect(groupDraft)
			renderLeaderboardSortControls(&lb.filters.SortKey, &lb.filters.SortAsc, isOSOpsSuite(lb.filters.Suite), resetPage)
			if lb.filters.hasActiveFilters() {
				inlineButton(design.ButtonGhost, tr("community.leaderboard.filter.reset")).OnClick(func() {
					lb.filters = defaultLeaderboardFilters()
					lb.page = 0
					s.notify()
				})
			}
		})
	}).Key("leaderboard-filter-bar")
}

func renderLeaderboardSelect(key, name string, selected *string, allLabel string, values []string, labels map[string]string, width float32) {
	options := make([]richSelectOption[string], 0, len(values)+1)
	options = append(options, richSelectOption[string]{Value: "", Label: allLabel, Display: allLabel})
	for _, v := range values {
		lbl := v
		if labels != nil && labels[v] != "" {
			lbl = labels[v]
		}
		options = append(options, richSelectOption[string]{Value: v, Label: lbl, Display: lbl})
	}
	ui.Box().Key(key+"-wrap").Style(style.Width(width), style.NoShrink(true)).Children(func() {
		renderStudioSelect(studioSelectSpec[string]{
			Key: key, Name: name, Selected: selected, Options: options, MinPopupW: max(width, 190),
		})
	})
}

func renderLeaderboardGroupSelect(selected *string) {
	options := []richSelectOption[string]{
		{Value: leaderboardGroupAuto, Label: tr("community.leaderboard.group.auto")},
		{Value: leaderboardGroupModel, Label: tr("community.leaderboard.group.model")},
		{Value: leaderboardGroupHardware, Label: tr("community.leaderboard.group.hardware")},
		{Value: leaderboardGroupEngine, Label: tr("community.leaderboard.group.engine")},
		{Value: leaderboardGroupQuant, Label: tr("community.leaderboard.group.quant")},
		{Value: leaderboardGroupNone, Label: tr("community.leaderboard.group.none")},
	}
	ui.Box().Key("lb-group-wrap").Style(style.Width(132), style.NoShrink(true)).Children(func() {
		renderStudioSelect(studioSelectSpec[string]{
			Key: "lb-group", Name: tr("community.leaderboard.filter.group"), Selected: selected, Options: options, MinPopupW: 168,
		})
	})
}

func renderLeaderboardSortControls(sortKey *string, sortAsc *bool, showOSSorts bool, onChanged func()) {
	options := []richSelectOption[string]{
		{Value: leaderboardSortPassRate, Label: tr("community.leaderboard.sort.pass_rate")},
	}
	if showOSSorts {
		options = append(options,
			richSelectOption[string]{Value: leaderboardSortOSWindows, Label: tr("community.leaderboard.sort.os_windows")},
			richSelectOption[string]{Value: leaderboardSortOSLinux, Label: tr("community.leaderboard.sort.os_linux")},
			richSelectOption[string]{Value: leaderboardSortOSMacOS, Label: tr("community.leaderboard.sort.os_macos")},
		)
	}
	options = append(options,
		richSelectOption[string]{Value: leaderboardSortSpeed, Label: tr("community.leaderboard.sort.speed")},
		richSelectOption[string]{Value: leaderboardSortMemory, Label: tr("community.leaderboard.sort.memory")},
		richSelectOption[string]{Value: leaderboardSortLatency, Label: tr("community.leaderboard.sort.latency")},
		richSelectOption[string]{Value: leaderboardSortDate, Label: tr("community.leaderboard.sort.date")},
	)
	sortDraft := bindSettingDraft(*sortKey, func(next string) {
		if next == *sortKey {
			return
		}
		*sortKey = next
		*sortAsc = next == leaderboardSortMemory || next == leaderboardSortLatency
		if onChanged != nil {
			onChanged()
		}
	})
	ui.Box().Key("lb-sort-wrap").Style(style.Width(132), style.NoShrink(true)).Children(func() {
		renderStudioSelect(studioSelectSpec[string]{
			Key: "lb-sort", Name: tr("community.leaderboard.filter.sort"), Selected: sortDraft, Options: options, MinPopupW: 168,
		})
	})
	dirLabel := tr(pick(*sortAsc, "community.leaderboard.sort.asc", "community.leaderboard.sort.desc"))
	dirIcon := pick(*sortAsc, remixicon.ArrowUp, remixicon.ChevronDown)
	outlineIconButton(dirIcon, dirLabel).Key("lb-sort-dir").OnClick(func() {
		*sortAsc = !*sortAsc
		if onChanged != nil {
			onChanged()
		}
		notifyActiveView()
	})
}

func (s *viewState) renderLeaderboardEmpty(lb *leaderboardUIState, totalRaw int) {
	if totalRaw > 0 && lb.filters.hasActiveFilters() {
		emptyState(emptyStateOptions{
			Icon:        remixicon.Search,
			Title:       tr("community.leaderboard.empty.filtered_title"),
			Description: tr("community.leaderboard.empty.filtered_desc"),
			Surface:     emptyCard,
			Action: func() {
				outlineButton(tr("community.leaderboard.filter.reset")).OnClick(func() {
					lb.filters = defaultLeaderboardFilters()
					lb.page = 0
					s.notify()
				})
			},
		})
		return
	}
	emptyState(emptyStateOptions{
		Icon:        remixicon.Globe,
		Title:       tr("community.leaderboard.empty.title"),
		Description: tr("community.leaderboard.empty.desc"),
		Surface:     emptyCard,
	})
}

func (s *viewState) renderLeaderboardGroup(lb *leaderboardUIState, grp leaderboardGroup, grouped bool) ui.Element {
	t := tokens()
	expanded := lb.expandedGroups[grp.Key]
	osOpsCols := isOSOpsSuite(lb.filters.Suite)
	col := ui.Column().Key("lb-grp-"+grp.Key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic))
	col.Children(func() {
		s.renderLeaderboardRow(grp.Lead, osOpsCols, len(grp.Rest), grouped, &expanded, func() {
			lb.expandedGroups[grp.Key] = !lb.expandedGroups[grp.Key]
			s.notify()
		})
		if expanded && len(grp.Rest) > 0 {
			sunkenColumn(t.Space.Inset.ControlY, t.Space.Inset.NestedY, t.Space.Rel.Atomic, func() {
				for idx, subRow := range grp.Rest {
					if idx > 0 {
						cardDivider()
					}
					s.renderLeaderboardRow(subRow, osOpsCols, 0, false, nil, nil)
				}
			}).Key("lb-grp-rest-" + grp.Key)
		}
	})
	return col
}

func (s *viewState) renderLeaderboardRow(
	row leaderboardRow,
	osOpsColumns bool,
	extraCount int,
	grouped bool,
	expanded *bool,
	onToggle func(),
) {
	t := tokens()
	osOps := osOpsBreakdownFromLeaderboardRow(row)
	ui.Row().Key("lb-row-"+row.Key).Style(style.Width(style.Fill), style.MinWidth(0), style.Wrap(true), style.Align(style.Center), style.Padding(t.Space.Inset.ControlY, 0), style.Gap(t.Space.Rel.Tight)).Children(func() {
		ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				ui.Text(row.ModelTitle).Style(style.FontSize(t.Type.Body), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
				if row.Quantization != "" {
					smBadge(row.Quantization, stateNeutral, badgeSoft)
				}
				smBadge(row.Engine+"/"+row.Backend, stateNeutral, badgeSoft)
				reasonKey := pick(row.ReasoningMode == leaderboardReasonOn, "community.leaderboard.reasoning.badge_on", "community.leaderboard.reasoning.badge_off")
				reasonKind := pick(row.ReasoningMode == leaderboardReasonOn, stateInfo, stateNeutral)
				smBadge(tr(reasonKey), reasonKind, badgeSoft)
			})
			ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				secondaryCaption(row.HardwareLabel).Style(style.SingleLine(true))
				meta := row.Suite
				if row.BundleVersion != "" {
					meta += "@" + row.BundleVersion
				}
				tertiaryCaption("· " + meta).Style(style.SingleLine(true))
				if row.SampleCount > 0 {
					tertiaryCaption("· " + trf("models.catalog.community.samples", "samples", row.SampleCount, "contributors", row.ContributorCount)).Style(style.SingleLine(true))
				}
				if row.Submitter != "" {
					textButton("@" + row.Submitter).Key("lb-submitter-" + row.Key).OnClick(func() {
						s.openPublicUserProfile(row.Submitter, "leaderboard")
					})
				} else if row.Date != "" {
					tertiaryCaption("· " + formatShortISODate(row.Date)).Style(style.SingleLine(true))
				}
			})
			if !osOpsColumns && osOps.Any {
				renderOSOpsInlineStrip(osOps, false)
			}
		})
		ui.Row().Style(style.NoShrink(true), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			renderLeaderboardMetricCell(tr("community.leaderboard.col.pass_rate"), formatLeaderboardPassRate(row), 102)
			if osOpsColumns {
				for _, item := range osOps.Items {
					renderLeaderboardMetricCell(tr(item.LabelKey), formatOSOpsMetricCell(item), 84)
				}
			}
			renderLeaderboardMetricCell(tr("community.leaderboard.col.speed"), formatLeaderboardSpeed(row), 116)
			renderLeaderboardMetricCell(tr("community.leaderboard.col.memory"), formatLeaderboardMem(row), 76)
			renderLeaderboardMetricCell(tr("community.leaderboard.col.latency"), formatLeaderboardLatency(row), 70)
			if grouped && extraCount > 0 && expanded != nil && onToggle != nil {
				lbl := trf("community.leaderboard.group.expand", "count", extraCount)
				if *expanded {
					lbl = tr("community.leaderboard.group.collapse")
				}
				inlineButton(design.ButtonGhost, lbl).Key("lb-toggle-" + row.Key).OnClick(func() {
					onToggle()
				})
			}
		})
	})
}

func renderLeaderboardMetricCell(label, value string, minW float32) {
	t := tokens()
	ui.Column().Style(style.MinWidth(minW), style.Align(style.End), style.Gap(t.Space.Rel.Atomic), style.NoShrink(true)).Children(func() {
		ui.Text(value).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(pick(value == "—", t.Color.FgTertiary, t.Color.FgPrimary)), style.SingleLine(true))
		ui.Text(label).Style(style.FontSize(t.Type.ShellDetail), style.TextColor(t.Color.FgTertiary), style.SingleLine(true))
	})
}

func (s *viewState) isViewingPublicUserFrom(page string) bool {
	return strings.TrimSpace(s.community.publicUser.login) != "" && s.community.publicUser.returnPage == page
}
