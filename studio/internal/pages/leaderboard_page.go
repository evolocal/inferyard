package pages

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
	"inferyard/internal/community"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

func (s *viewState) leaderboardPageHeader(c *ui.Context) pageHeaderSpec {
	if s.isViewingPublicUserFrom("leaderboard") {
		return s.publicUserPageHeader(c)
	}
	lb := s.ensureLeaderboardInited()
	busy := (lb.tab == leaderboardTabPelican && lb.pelicanFetching) ||
		((lb.tab == leaderboardTabAggregates || lb.tab == leaderboardTabSubmissions) && lb.publicFetching)
	return pageHeaderSpec{
		title: tr(c, "community.leaderboard.title"),
		actions: func() {
			if headerRefreshIconButton(c, tr(c, "community.action.refresh"), busy).Clicked() && !busy {
				if lb.tab == leaderboardTabPelican {
					s.ensurePelicanLoaded(true)
				} else {
					lb.officialRows, lb.metaIdx = loadOfficialLeaderboardData()
					lb.officialLoaded = true
					s.ensureLeaderboardPublicLoaded(true)
				}
			}
			webURL := community.BenchmarksWebURL()
			if lb.tab == leaderboardTabPelican {
				webURL = community.PelicanWebURL()
			}
			if headerPlainIconButton(c, remixicon.ExternalLink, tr(c, "community.action.open_in_browser")).Clicked() {
				c.OpenURLThen(webURL, nil)
			}
		},
	}
}

func (s *viewState) leaderboardView(c *ui.Context) {
	if s.isViewingPublicUserFrom("leaderboard") {
		s.publicUserView(c)
		return
	}
	lb := s.ensureLeaderboardInited()
	t := tokens(c)
	prevTab := lb.tab
	s.pageUnderlineTabs(c, &lb.tab,
		tr(c, "community.leaderboard.tab.official"),
		tr(c, "community.leaderboard.tab.aggregates"),
		tr(c, "community.leaderboard.tab.submissions"),
		tr(c, "community.leaderboard.tab.pelican"),
	)
	if lb.tab != prevTab {
		lb.page = 0
		if prevTab == leaderboardTabPelican {
			s.releasePelicanSVGStage()
		}
		if lb.tab == leaderboardTabPelican {
			s.ensurePelicanLoaded(false)
		} else if lb.tab == leaderboardTabAggregates || lb.tab == leaderboardTabSubmissions {
			s.ensureLeaderboardPublicLoaded(false)
		}
	}
	if lb.tab == leaderboardTabAggregates || lb.tab == leaderboardTabSubmissions {
		s.ensureLeaderboardPublicLoaded(false)
	} else if lb.tab == leaderboardTabPelican {
		s.ensurePelicanLoaded(false)
	}

	tabPanel(c, "leaderboard", lb.tab, t.Space.Rel.Section, func() {
		if lb.tab == leaderboardTabPelican {
			s.renderPelicanGallery(c)
			return
		}
		s.renderLeaderboardTableTab(c, lb)
	})
}

func (s *viewState) renderLeaderboardTableTab(c *ui.Context, lb *leaderboardUIState) {
	t := tokens(c)
	if lb.tab != leaderboardTabOfficial && lb.publicError != "" {
		noticeBanner(c, noticeBannerOptions{
			Key:     "leaderboard-fetch-error",
			Kind:    stateDanger,
			Size:    bannerCompact,
			Message: trf(c, "community.leaderboard.load_failed", "error", lb.publicError),
			Actions: func() {
				if inlineButton(c, components.ButtonSecondary, tr(c, "common.retry")).Clicked() {
					s.ensureLeaderboardPublicLoaded(true)
				}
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

	s.renderLeaderboardKPIStrip(c, summary)
	s.renderLeaderboardFilterBar(c, lb, opts)

	if lb.tab != leaderboardTabOfficial && lb.publicFetching && len(rawRows) == 0 {
		sunkenColumn(c.Key("leaderboard-loading"), t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Rel.Tight, func() {
			hCenter(c, t.Space.Rel.Tight, func() {
				dotLoader(c, dots.PatternOrbit, 16, t.Color.Accent, tr(c, "community.leaderboard.loading"))
				secondaryCaption(c, tr(c, "community.leaderboard.loading"))
			})
			components.Skeleton(c, components.SkeletonOptions{Lines: 4, Label: tr(c, "community.leaderboard.loading")})
		})
		return
	}

	if len(sorted) == 0 {
		s.renderLeaderboardEmpty(c, lb, len(rawRows))
		return
	}

	effGroup := effectiveLeaderboardGroup(lb.tab, lb.filters.GroupBy)
	groups := groupLeaderboardRows(sorted, effGroup)
	pageGroups, curPage, totalPages := paginateSlice(groups, &lb.page, leaderboardPageSize)

	groupedSection(c, trf(c, "community.leaderboard.results_heading", "rows", len(sorted), "groups", len(groups)), nil, func() {
		listEl := ui.Column(c.Key("leaderboard-list")).FillWidth().MinWidth(0).Gap(t.Space.Rel.Atomic)
		grpHandles := ui.Local(listEl, "lb-group-handles", func() map[string]*ui.Handle { return map[string]*ui.Handle{} })
		anchors := make([]scrollGroupAnchor, 0, len(pageGroups))
		listEl.Children(func() {
			for i, grp := range pageGroups {
				if i > 0 {
					cardDivider(c)
				}
				h := (*grpHandles)[grp.Key]
				if h == nil {
					h = &ui.Handle{}
					(*grpHandles)[grp.Key] = h
				}
				lbl := strings.TrimSpace(grp.Label)
				if lbl == "" {
					lbl = grp.Lead.ModelTitle
				}
				anchors = append(anchors, scrollGroupAnchor{label: lbl, handle: h})
				s.renderLeaderboardGroup(c, lb, grp, effGroup != leaderboardGroupNone, h)
			}
		})
		if lookup := buildGroupLabelLookupFromParent(c, anchors); lookup != nil {
			registerPageGroupLabel(c, lookup)
		}
	})

	if totalPages > 1 {
		status := trf(c, "community.pagination.status", "page", curPage+1, "total", totalPages)
		renderPagerBar(c, &lb.page, totalPages, status, tr(c, "community.pagination.prev"), tr(c, "community.pagination.next"), t.Control.MD)
	}
}

func (s *viewState) renderLeaderboardKPIStrip(c *ui.Context, sum leaderboardSummary) {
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
	kpiStrip(c, []kpiStripItem{
		{
			Icon:  remixicon.Box,
			Label: tr(c, "community.leaderboard.kpi.models"),
			Value: fmt.Sprintf("%d", sum.ModelCount),
			Sub:   trf(c, "community.leaderboard.kpi.records_sub", "count", sum.TotalRows),
		},
		{
			Icon:  remixicon.CircleCheck,
			Label: tr(c, "community.leaderboard.kpi.best_pass"),
			Value: bestRate,
		},
		{
			Icon:  remixicon.Gauge,
			Label: tr(c, "community.leaderboard.kpi.best_speed"),
			Value: bestSpeed,
			Unit:  speedUnit,
		},
		{
			Icon:  remixicon.Cpu,
			Label: tr(c, "community.leaderboard.kpi.hardware"),
			Value: fmt.Sprintf("%d", sum.HardwareCnt),
		},
	})
}

func (s *viewState) renderLeaderboardFilterBar(c *ui.Context, lb *leaderboardUIState, opts leaderboardFilterOptions) {
	t := tokens(c)
	before := lb.filters
	cardColumn(c.Key("leaderboard-filters"), t.Space.Rel.Tight, func() {
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			searchQueryBox(c.Key("lb-search"), &lb.filters.Query, tr(c, "community.leaderboard.search_placeholder"), 240).
				Grow(1).MinWidth(180)
			segmentedControl(c.Key("lb-reasoning"), tr(c, "community.leaderboard.filter.reasoning"), &lb.filters.Reasoning, []components.NativeSelectOption[string]{
				{Value: leaderboardReasonAll, Label: tr(c, "community.leaderboard.reasoning.all")},
				{Value: leaderboardReasonOn, Label: tr(c, "community.leaderboard.reasoning.on")},
				{Value: leaderboardReasonOff, Label: tr(c, "community.leaderboard.reasoning.off")},
			})
		})
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
			renderLeaderboardSelect(c, "lb-hw", tr(c, "community.leaderboard.filter.hardware"), &lb.filters.Hardware,
				tr(c, "community.leaderboard.filter.all_hardware"), opts.Hardwares, opts.HWLabels, 155)
			renderLeaderboardSelect(c, "lb-engine", tr(c, "community.leaderboard.filter.engine"), &lb.filters.Engine,
				tr(c, "community.leaderboard.filter.all_engines"), opts.Engines, nil, 128)
			renderLeaderboardSelect(c, "lb-quant", tr(c, "community.leaderboard.filter.quant"), &lb.filters.Quant,
				tr(c, "community.leaderboard.filter.all_quants"), opts.Quants, nil, 118)
			renderLeaderboardSelect(c, "lb-suite", tr(c, "community.leaderboard.filter.suite"), &lb.filters.Suite,
				tr(c, "community.leaderboard.filter.all_suites"), opts.Suites, nil, 128)
			renderLeaderboardGroupSelect(c, &lb.filters.GroupBy)
			renderLeaderboardSortControls(c, &lb.filters.SortKey, &lb.filters.SortAsc)
			if lb.filters.hasActiveFilters() {
				if inlineButton(c, components.ButtonGhost, tr(c, "community.leaderboard.filter.reset")).Clicked() {
					lb.filters = defaultLeaderboardFilters()
				}
			}
		})
	})
	if lb.filters != before {
		lb.page = 0
	}
}

func renderLeaderboardSelect(c *ui.Context, key, name string, selected *string, allLabel string, values []string, labels map[string]string, width float32) {
	options := make([]richSelectOption[string], 0, len(values)+1)
	options = append(options, richSelectOption[string]{Value: "", Label: allLabel, Display: allLabel})
	for _, v := range values {
		lbl := v
		if labels != nil && labels[v] != "" {
			lbl = labels[v]
		}
		options = append(options, richSelectOption[string]{Value: v, Label: lbl, Display: lbl})
	}
	ui.Box(c.Key(key + "-wrap")).Width(width).Shrink(0).Children(func() {
		renderStudioSelect(c, studioSelectSpec[string]{
			Key: key, Name: name, Selected: selected, Options: options, MinPopupW: max(width, 190),
		})
	})
}

func renderLeaderboardGroupSelect(c *ui.Context, selected *string) {
	options := []richSelectOption[string]{
		{Value: leaderboardGroupAuto, Label: tr(c, "community.leaderboard.group.auto")},
		{Value: leaderboardGroupModel, Label: tr(c, "community.leaderboard.group.model")},
		{Value: leaderboardGroupHardware, Label: tr(c, "community.leaderboard.group.hardware")},
		{Value: leaderboardGroupEngine, Label: tr(c, "community.leaderboard.group.engine")},
		{Value: leaderboardGroupQuant, Label: tr(c, "community.leaderboard.group.quant")},
		{Value: leaderboardGroupNone, Label: tr(c, "community.leaderboard.group.none")},
	}
	ui.Box(c.Key("lb-group-wrap")).Width(132).Shrink(0).Children(func() {
		renderStudioSelect(c, studioSelectSpec[string]{
			Key: "lb-group", Name: tr(c, "community.leaderboard.filter.group"), Selected: selected, Options: options, MinPopupW: 168,
		})
	})
}

func renderLeaderboardSortControls(c *ui.Context, sortKey *string, sortAsc *bool) {
	prev := *sortKey
	options := []richSelectOption[string]{
		{Value: leaderboardSortPassRate, Label: tr(c, "community.leaderboard.sort.pass_rate")},
		{Value: leaderboardSortSpeed, Label: tr(c, "community.leaderboard.sort.speed")},
		{Value: leaderboardSortMemory, Label: tr(c, "community.leaderboard.sort.memory")},
		{Value: leaderboardSortLatency, Label: tr(c, "community.leaderboard.sort.latency")},
		{Value: leaderboardSortDate, Label: tr(c, "community.leaderboard.sort.date")},
	}
	ui.Box(c.Key("lb-sort-wrap")).Width(132).Shrink(0).Children(func() {
		renderStudioSelect(c, studioSelectSpec[string]{
			Key: "lb-sort", Name: tr(c, "community.leaderboard.filter.sort"), Selected: sortKey, Options: options, MinPopupW: 168,
		})
	})
	if *sortKey != prev {
		*sortAsc = *sortKey == leaderboardSortMemory || *sortKey == leaderboardSortLatency
	}
	dirLabel := tr(c, pick(*sortAsc, "community.leaderboard.sort.asc", "community.leaderboard.sort.desc"))
	dirIcon := pick(*sortAsc, remixicon.ArrowUp, remixicon.ChevronDown)
	if outlineIconButton(c.Key("lb-sort-dir"), dirIcon, dirLabel).Clicked() {
		*sortAsc = !*sortAsc
	}
}

func (s *viewState) renderLeaderboardEmpty(c *ui.Context, lb *leaderboardUIState, totalRaw int) {
	if totalRaw > 0 && lb.filters.hasActiveFilters() {
		emptyState(c, emptyStateOptions{
			Icon:        remixicon.Search,
			Title:       tr(c, "community.leaderboard.empty.filtered_title"),
			Description: tr(c, "community.leaderboard.empty.filtered_desc"),
			Surface:     emptyCard,
			Action: func() {
				if outlineButton(c, tr(c, "community.leaderboard.filter.reset")).Clicked() {
					lb.filters = defaultLeaderboardFilters()
					lb.page = 0
				}
			},
		})
		return
	}
	emptyState(c, emptyStateOptions{
		Icon:        remixicon.Globe,
		Title:       tr(c, "community.leaderboard.empty.title"),
		Description: tr(c, "community.leaderboard.empty.desc"),
		Surface:     emptyCard,
	})
}

func (s *viewState) renderLeaderboardGroup(c *ui.Context, lb *leaderboardUIState, grp leaderboardGroup, grouped bool, handle *ui.Handle) {
	t := tokens(c)
	expanded := lb.expandedGroups[grp.Key]
	col := ui.Column(c.Key("lb-grp-" + grp.Key)).FillWidth().MinWidth(0).Gap(t.Space.Rel.Atomic)
	if handle != nil {
		col.Bind(handle)
	}
	col.Children(func() {
		s.renderLeaderboardRow(c, grp.Lead, len(grp.Rest), grouped, &expanded, func() {
			lb.expandedGroups[grp.Key] = !lb.expandedGroups[grp.Key]
		})
		if expanded && len(grp.Rest) > 0 {
			sunkenColumn(c.Key("lb-grp-rest-"+grp.Key), t.Space.Inset.ControlY, t.Space.Inset.NestedY, t.Space.Rel.Atomic, func() {
				for idx, subRow := range grp.Rest {
					if idx > 0 {
						cardDivider(c)
					}
					s.renderLeaderboardRow(c, subRow, 0, false, nil, nil)
				}
			})
		}
	})
}

func (s *viewState) renderLeaderboardRow(
	c *ui.Context,
	row leaderboardRow,
	extraCount int,
	grouped bool,
	expanded *bool,
	onToggle func(),
) {
	t := tokens(c)
	ui.Row(c.Key("lb-row-" + row.Key)).FillWidth().MinWidth(0).Wrap().AlignItems(ui.Center).
		Padding(t.Space.Inset.ControlY, 0).Gap(t.Space.Rel.Tight).Children(func() {
		ui.Column(c).Grow(1).MinWidth(220).Gap(t.Space.Rel.Atomic).Children(func() {
			ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
				ui.Text(c, row.ModelTitle).FontSize(t.Type.Body).FontWeight(600).TextColor(t.Color.FgPrimary).SingleLine()
				if row.Quantization != "" {
					smBadge(c, row.Quantization, stateNeutral, badgeSoft)
				}
				smBadge(c, row.Engine+"/"+row.Backend, stateNeutral, badgeSoft)
				reasonKey := pick(row.ReasoningMode == leaderboardReasonOn, "community.leaderboard.reasoning.badge_on", "community.leaderboard.reasoning.badge_off")
				reasonKind := pick(row.ReasoningMode == leaderboardReasonOn, stateInfo, stateNeutral)
				smBadge(c, tr(c, reasonKey), reasonKind, badgeSoft)
			})
			ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
				secondaryCaption(c, row.HardwareLabel).SingleLine()
				meta := row.Suite
				if row.BundleVersion != "" {
					meta += "@" + row.BundleVersion
				}
				tertiaryCaption(c, "· "+meta).SingleLine()
				if row.SampleCount > 0 {
					tertiaryCaption(c, "· "+trf(c, "models.catalog.community.samples", "samples", row.SampleCount, "contributors", row.ContributorCount)).SingleLine()
				}
				if row.Submitter != "" {
					if textButton(c.Key("lb-user-"+row.Key), "@"+row.Submitter).Clicked() {
						s.openPublicUserProfile(row.Submitter, "leaderboard")
					}
				} else if row.Date != "" {
					tertiaryCaption(c, "· "+formatShortISODate(row.Date)).SingleLine()
				}
			})
		})
		ui.Row(c).Shrink(0).Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			renderLeaderboardMetricCell(c, tr(c, "community.leaderboard.col.pass_rate"), formatLeaderboardPassRate(row), 102)
			renderLeaderboardMetricCell(c, tr(c, "community.leaderboard.col.speed"), formatLeaderboardSpeed(row), 116)
			renderLeaderboardMetricCell(c, tr(c, "community.leaderboard.col.memory"), formatLeaderboardMem(row), 76)
			renderLeaderboardMetricCell(c, tr(c, "community.leaderboard.col.latency"), formatLeaderboardLatency(row), 70)
			if grouped && extraCount > 0 && expanded != nil && onToggle != nil {
				lbl := trf(c, "community.leaderboard.group.expand", "count", extraCount)
				if *expanded {
					lbl = tr(c, "community.leaderboard.group.collapse")
				}
				if inlineButton(c.Key("lb-exp-"+row.Key), components.ButtonGhost, lbl).Clicked() {
					onToggle()
				}
			}
		})
	})
}

func renderLeaderboardMetricCell(c *ui.Context, label, value string, minW float32) {
	t := tokens(c)
	ui.Column(c).MinWidth(minW).AlignItems(ui.End).Gap(t.Space.Rel.Atomic).Shrink(0).Children(func() {
		ui.Text(c, value).FontSize(t.Type.Caption).FontWeight(600).FontFeatures("tnum").
			TextColor(pick(value == "—", t.Color.FgTertiary, t.Color.FgPrimary)).SingleLine()
		ui.Text(c, label).FontSize(t.Type.ShellDetail).TextColor(t.Color.FgTertiary).SingleLine()
	})
}

func (s *viewState) isViewingPublicUserFrom(page string) bool {
	return strings.TrimSpace(s.community.publicUser.login) != "" && s.community.publicUser.returnPage == page
}
