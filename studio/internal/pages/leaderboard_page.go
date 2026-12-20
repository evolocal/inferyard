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
	t := design.TokensOf()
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

	design.TabPanel("leaderboard", lb.tab, t.Space.Rel.Section, func() {
		if lb.tab == leaderboardTabPelican {
			s.renderPelicanGallery()
			return
		}
		s.renderLeaderboardTableTab(lb)
	})
}

func (s *viewState) renderLeaderboardTableTab(lb *leaderboardUIState) {
	t := design.TokensOf()
	if lb.tab != leaderboardTabOfficial && lb.publicError != "" {
		noticeBanner(noticeBannerOptions{
			Key:     "leaderboard-fetch-error",
			Kind:    design.StateDanger,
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
				design.DotLoader(dots.PatternOrbit, 16, t.Color.Accent, tr("community.leaderboard.loading"))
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

	hasToggle := effGroup != leaderboardGroupNone && hasExpandableLeaderboardGroup(pageGroups)
	osOpsCols := isOSOpsSuite(lb.filters.Suite)
	resultsTitle := trf("community.leaderboard.results_heading", "rows", len(sorted), "groups", len(groups))
	ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight)).Children(func() {
		el := ui.Text(resultsTitle).Style(style.FontWeight(600), style.FontSize(t.Type.Section), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true))
		design.TooltipIfTruncated(el, resultsTitle, resultsTitle, t.Type.Section, true)
		responsiveHost(func(w float32) {
			layout := computeLeaderboardTableLayout(w, osOpsCols, hasToggle)
			cardEl := design.ApplyMaterial(ui.Column().Key("leaderboard-list").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Overflow(style.Clip)), design.MaterialCard)
			anchors := make([]scrollGroupAnchor, 0, len(pageGroups))
			cardEl.Children(func() {
				if !layout.compact {
					renderLeaderboardTableHeader(layout)
					cardDivider()
				}
				for i, grp := range pageGroups {
					if i > 0 {
						cardDivider()
					}
					lbl := strings.TrimSpace(grp.Label)
					if lbl == "" {
						lbl = grp.Lead.ModelTitle
					}
					col := s.renderLeaderboardGroup(lb, grp, effGroup != leaderboardGroupNone, layout)
					anchors = append(anchors, scrollGroupAnchor{label: lbl, target: col})
				}
			})
			if lookup := buildGroupLabelLookupFromParent(anchors); lookup != nil {
				registerPageGroupLabel(lookup)
			}
		})
	})

	if totalPages > 1 {
		status := trf("community.pagination.status", "page", curPage+1, "total", totalPages)
		renderPagerBar(&lb.page, totalPages, status, tr("community.pagination.prev"), tr("community.pagination.next"), t.Control.MD)
	}
}

func (s *viewState) renderLeaderboardKPIStrip(sum leaderboardSummary) {
	bestRate, bestSpeed, speedUnit := "—", "—", ""
	if sum.BestPassRate != nil {
		bestRate = fmt.Sprintf("%.1f%%", *sum.BestPassRate*100)
	}
	if sum.BestSpeed != nil {
		bestSpeed, speedUnit = fmt.Sprintf("%.1f", *sum.BestSpeed), "tok/s"
	}
	kpiStrip([]kpiStripItem{
		{Icon: remixicon.Box, Label: tr("community.leaderboard.kpi.models"), Value: fmt.Sprintf("%d", sum.ModelCount), Sub: trf("community.leaderboard.kpi.records_sub", "count", sum.TotalRows)},
		{Icon: remixicon.CircleCheck, Label: tr("community.leaderboard.kpi.best_pass"), Value: bestRate},
		{Icon: remixicon.Gauge, Label: tr("community.leaderboard.kpi.best_speed"), Value: bestSpeed, Unit: speedUnit},
		{Icon: remixicon.Cpu, Label: tr("community.leaderboard.kpi.hardware"), Value: fmt.Sprintf("%d", sum.HardwareCnt)},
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

func (s *viewState) renderLeaderboardGroup(lb *leaderboardUIState, grp leaderboardGroup, grouped bool, lay leaderboardTableLayout) ui.Element {
	t := design.TokensOf()
	expanded := lb.expandedGroups[grp.Key]
	col := ui.Column().Key("lb-grp-"+grp.Key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0))
	col.Children(func() {
		s.renderLeaderboardRow(grp.Lead, lay, len(grp.Rest), grouped, &expanded, func() {
			lb.expandedGroups[grp.Key] = !lb.expandedGroups[grp.Key]
			s.notify()
		})
		if expanded && len(grp.Rest) > 0 {
			ui.Column().Key("lb-grp-rest-"+grp.Key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Background(t.Color.Sunken)).Children(func() {
				cardDivider()
				for idx, subRow := range grp.Rest {
					if idx > 0 {
						cardDivider()
					}
					s.renderLeaderboardRow(subRow, lay, 0, false, nil, nil)
				}
			})
		}
	})
	return col
}

func (s *viewState) isViewingPublicUserFrom(page string) bool {
	return strings.TrimSpace(s.community.publicUser.login) != "" && s.community.publicUser.returnPage == page
}
