package pages

import (
	"context"
	"inferyard/studio/internal/design"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type publicUserUIState struct {
	reqGen      uint64
	login       string
	returnPage  string
	loading     bool
	loadedLogin string
	loadErr     string
	profile     *community.PublicUserProfile
	submissions []community.PublicSubmission
	query       string
	page        int
	avatarURL   string
	avatarBmp   *ui.Bitmap
	avatarBusy  bool
}

func (s *viewState) openPublicUserProfile(login, returnPage string) {
	trimmed := strings.TrimSpace(login)
	if trimmed == "" {
		return
	}
	if returnPage == "" {
		returnPage = canonicalPageID(s.selected)
	}
	pu := &s.community.publicUser
	changed := !strings.EqualFold(pu.login, trimmed)
	pu.login = trimmed
	pu.returnPage = returnPage
	if changed {
		pu.reqGen++
		pu.loading = false
		pu.query = ""
		pu.page = 0
		pu.profile = nil
		pu.submissions = nil
		pu.loadErr = ""
		pu.loadedLogin = ""
		pu.avatarURL = ""
		pu.avatarBmp = nil
		pu.avatarBusy = false
	}
	if canonicalPageID(s.selected) != returnPage {
		s.navigateTo(returnPage, "")
	}
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
	s.ensurePublicUserLoaded(false)
	s.notify()
}

func (s *viewState) clearPublicUserState() {
	pu := &s.community.publicUser
	pu.reqGen++
	pu.login = ""
	pu.returnPage = ""
	pu.loading = false
	pu.loadErr = ""
}

func (s *viewState) closePublicUserProfile() {
	s.clearPublicUserState()
	s.pageScroll().ScrollTo(0, 0, ui.Animation{})
	s.notify()
}

func (s *viewState) ensurePublicUserLoaded(force bool) {
	pu := &s.community.publicUser
	login := strings.TrimSpace(pu.login)
	if login == "" || pu.loading {
		return
	}
	if strings.EqualFold(pu.loadedLogin, login) && !force {
		return
	}
	if s.communityNetworkDisabled() {
		pu.loadedLogin = login
		return
	}
	pu.reqGen++
	gen := pu.reqGen
	pu.loading = true
	pu.loadErr = ""
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		var (
			prof    *community.PublicUserProfile
			subs    []community.PublicSubmission
			profErr error
			subErr  error
			wg      sync.WaitGroup
		)
		wg.Add(2)
		go func() {
			defer wg.Done()
			prof, profErr = community.FetchPublicUserProfile(ctx, login, nil)
		}()
		go func() {
			defer wg.Done()
			subs, subErr = community.FetchPublicUserSubmissions(ctx, login, nil)
		}()
		wg.Wait()
		firstErr := profErr
		if firstErr == nil {
			firstErr = subErr
		}
		s.updateViewIfActive(func() {
			cur := &s.community.publicUser
			if cur.reqGen != gen || !strings.EqualFold(cur.login, login) {
				return
			}
			cur.loading = false
			cur.loadedLogin = login
			if firstErr != nil {
				cur.loadErr = firstErr.Error()
				return
			}
			cur.loadErr = ""
			cur.profile = prof
			cur.submissions = subs
		})
	}()
}

func (s *viewState) publicUserBackAction(page string) (string, func()) {
	if !s.isViewingPublicUserFrom(page) {
		return "", nil
	}
	key := pick(page == "space", "community.public_user.back_space", "community.public_user.back_leaderboard")
	return tr(key), func() { s.closePublicUserProfile() }
}

func (s *viewState) publicUserPageHeader() pageHeaderSpec {
	c := ui.Current()
	pu := &s.community.publicUser
	title := "@" + strings.TrimSpace(pu.login)
	return pageHeaderSpec{
		title: title,
		actions: func() {
			headerRefreshIconButton(tr("community.action.refresh"), pu.loading).OnClick(func() {
				if !pu.loading {
					s.ensurePublicUserLoaded(true)
					s.notify()
				}
			})
			headerPlainIconButton(remixicon.ExternalLink, tr("community.action.open_in_browser")).OnClick(func() {
				c.OpenURLThen(community.PublicUserWebURL(pu.login), nil)
			})
		},
	}
}

func (s *viewState) publicUserView() {
	pu := &s.community.publicUser
	s.ensurePublicUserLoaded(false)
	t := tokens()

	if pu.loadErr != "" {
		noticeBanner(noticeBannerOptions{
			Key:     "public-user-error",
			Kind:    stateDanger,
			Size:    bannerCompact,
			Message: trf("community.public_user.load_failed", "error", pu.loadErr),
			Actions: func() {
				inlineButton(design.ButtonSecondary, tr("common.retry")).OnClick(func() {
					s.ensurePublicUserLoaded(true)
					s.notify()
				})
			},
		})
	}

	if pu.loading && pu.profile == nil && len(pu.submissions) == 0 {
		sunkenColumn(t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Rel.Tight, func() {
			hCenter(t.Space.Rel.Tight, func() {
				dotLoader(dots.PatternOrbit, 16, t.Color.Accent, tr("community.public_user.loading"))
				secondaryCaption(tr("community.public_user.loading"))
			})
			design.Skeleton(design.SkeletonOptions{Lines: 3, Label: tr("community.public_user.loading")})
		}).Key("public-user-loading")
		return
	}

	if !pu.loading && pu.loadErr == "" && pu.profile == nil && len(pu.submissions) == 0 {
		emptyState(emptyStateOptions{
			Icon:        remixicon.Globe,
			Title:       tr("community.public_user.not_found_title"),
			Description: trf("community.public_user.not_found_desc", "login", pu.login),
			Surface:     emptyCard,
		})
		return
	}

	displayName := pu.login
	bio := ""
	avatarURL := ""
	joined := ""
	if pu.profile != nil {
		if strings.TrimSpace(pu.profile.DisplayName) != "" {
			displayName = strings.TrimSpace(pu.profile.DisplayName)
		}
		bio = strings.TrimSpace(pu.profile.Bio)
		avatarURL = strings.TrimSpace(pu.profile.AvatarURL)
		joined = formatShortISODate(pu.profile.CreatedAt)
	}

	cardColumn(t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Section)).Children(func() {
			s.renderLargeAvatar("public-user-avatar", avatarURL, pu.login, 44)
			ui.Column().Style(style.Grow(1), style.MinWidth(180), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Baseline), style.Gap(t.Space.Rel.Atomic)).Children(func() {
					ui.Text(displayName).Style(style.FontSize(t.Type.CardTitle), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
					secondaryCaption("@" + pu.login).Style(style.SingleLine(true))
					if joined != "" && joined != "—" {
						tertiaryCaption("· " + trf("community.public_user.joined", "date", joined)).Style(style.SingleLine(true))
					}
				})
				if bio != "" {
					prettyText(bio).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
				}
			})
			smBadge(trf("community.public_user.submissions_badge", "count", len(pu.submissions)), stateNeutral, badgeSoft)
		})
	}).Key("public-user-profile-card")

	lb := s.ensureLeaderboardInited()
	hw := buildHardwareIndex(lb.officialRows, pu.submissions, lb.aggregates)
	rows := make([]leaderboardRow, 0, len(pu.submissions))
	for _, sub := range pu.submissions {
		r := submissionToLeaderboardRow(sub, lb.metaIdx, hw)
		r.Submitter = "" // Already viewing this user's page; avoid redundant self-link.
		rows = append(rows, r)
	}

	ui.Row().Key("public-user-search-bar").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
		bindSignal(&pu.query, true, func(string) { pu.page = 0 })
		searchQueryBox(&pu.query, tr("community.public_user.search_placeholder"), 260).
			Key("public-user-search").
			Style(style.Grow(1), style.MinWidth(180))
	})

	filtered := filterLeaderboardRows(rows, leaderboardFilters{Query: pu.query, Reasoning: leaderboardReasonAll})
	if len(filtered) == 0 {
		emptyState(emptyStateOptions{
			Icon:        remixicon.FileText,
			Title:       tr("community.public_user.empty_subs_title"),
			Description: tr("community.public_user.empty_subs_desc"),
			Surface:     emptyCard,
		})
		return
	}

	pageRows, curPage, totalPages := paginateSlice(filtered, &pu.page, leaderboardPageSize)
	subsHeading := trf("community.public_user.submissions_heading", "count", len(filtered))
	ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Tight)).Children(func() {
		el := ui.Text(subsHeading).Style(style.FontWeight(600), style.FontSize(t.Type.Section), style.TextColor(t.Color.FgSecondary), style.MinWidth(0), style.SingleLine(true))
		studioTooltipIfTruncated(el, subsHeading, subsHeading, t.Type.Section, true)
		responsiveHost(func(w float32) {
			lay := computeLeaderboardTableLayout(w, false, false)
			applyMaterial(ui.Column().Key("public-user-sub-list").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0), style.Overflow(style.Clip)), materialCard).Children(func() {
				if !lay.compact {
					renderLeaderboardTableHeader(lay)
					cardDivider()
				}
				for i, row := range pageRows {
					if i > 0 {
						cardDivider()
					}
					s.renderLeaderboardRow(row, lay, 0, false, nil, nil)
				}
			})
		})
	})
	if totalPages > 1 {
		status := trf("community.pagination.status", "page", curPage+1, "total", totalPages)
		renderPagerBar(&pu.page, totalPages, status, tr("community.pagination.prev"), tr("community.pagination.next"), t.Control.MD)
	}
}

func (s *viewState) ensurePublicAvatarLoaded(avatarURL string) *ui.Bitmap {
	pu := &s.community.publicUser
	trimmed := strings.TrimSpace(avatarURL)
	if trimmed == "" {
		return nil
	}
	if pu.avatarURL == trimmed {
		return pu.avatarBmp
	}
	pu.avatarURL = trimmed
	pu.avatarBmp = nil
	if cachePath := avatarCachePath(trimmed); cachePath != "" {
		if cached, err := os.ReadFile(cachePath); err == nil {
			if bmp := decodeAvatarBitmap(cached); bmp != nil {
				pu.avatarBmp = bmp
				pu.avatarBusy = false
				return bmp
			}
		}
	}
	if s.win == nil && !strings.HasPrefix(trimmed, "http://127.0.0.1:") {
		return nil
	}
	pu.avatarBusy = true
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		raw, err := fetchAvatarBytes(ctx, trimmed)
		var bmp *ui.Bitmap
		if err == nil {
			bmp = decodeAvatarBitmap(raw)
			if bmp != nil {
				if p := avatarCachePath(trimmed); p != "" {
					_ = os.MkdirAll(filepath.Dir(p), 0o755)
					_ = os.WriteFile(p, raw, 0o644)
				}
			}
		}
		s.updateViewIfActive(func() {
			if s.community.publicUser.avatarURL != trimmed {
				return
			}
			s.community.publicUser.avatarBusy = false
			s.community.publicUser.avatarBmp = bmp
		})
	}()
	return nil
}

type leaderboardTableLayout struct {
	compact, osOpsCols, hasToggle                         bool
	padX, colGap, passW, osW, speedW, memW, latW, toggleW float32
}

func hasExpandableLeaderboardGroup(groups []leaderboardGroup) bool {
	for _, g := range groups {
		if len(g.Rest) > 0 {
			return true
		}
	}
	return false
}

func computeLeaderboardTableLayout(containerW float32, osOpsCols, hasToggle bool) leaderboardTableLayout {
	t := tokens()
	padX, colGap := t.Card.Padding, t.Space.Rel.Tight
	lay := leaderboardTableLayout{
		osOpsCols: osOpsCols, hasToggle: hasToggle,
		padX: padX, colGap: colGap,
		passW: 104, osW: 84, speedW: 118, memW: 76, latW: 70,
		toggleW: pick(hasToggle, float32(76), float32(0)),
	}
	fixedW := lay.passW + lay.speedW + lay.memW + lay.latW + 4*colGap
	if osOpsCols {
		fixedW += 3 * (lay.osW + colGap)
	}
	if hasToggle {
		fixedW += lay.toggleW + colGap
	}
	if containerW <= 0 {
		containerW = estimatedContentWidth()
	}
	availW := max(float32(0), containerW-2*padX)
	lay.compact = availW > 0 && availW-fixedW < 230
	return lay
}

func renderLeaderboardTableHeader(lay leaderboardTableLayout) {
	cols := []flexTableCol{
		{Title: tr("common.model")},
		{Title: tr("community.leaderboard.col.pass_rate"), Width: lay.passW, Right: true},
	}
	if lay.osOpsCols {
		for _, p := range canonicalOSOpsPlatforms {
			cols = append(cols, flexTableCol{Title: tr(p.LabelKey), Width: lay.osW, Right: true})
		}
	}
	cols = append(cols,
		flexTableCol{Title: tr("community.leaderboard.col.speed"), Width: lay.speedW, Right: true},
		flexTableCol{Title: tr("community.leaderboard.col.memory"), Width: lay.memW, Right: true},
		flexTableCol{Title: tr("community.leaderboard.col.latency"), Width: lay.latW, Right: true},
	)
	if lay.hasToggle {
		cols = append(cols, flexTableCol{Title: "", Width: lay.toggleW, Right: true})
	}
	flexTableHeader(lay.padX, lay.colGap, true, cols)
}

func (s *viewState) renderLeaderboardRowIdentity(row leaderboardRow, osOps osOpsBreakdown, osOpsColumns bool) {
	t := tokens()
	ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			ui.Text(row.ModelTitle).Style(style.FontSize(t.Type.Body), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
			if row.Quantization != "" {
				smBadge(row.Quantization, stateNeutral, badgeSoft)
			}
			smBadge(row.Engine+"/"+row.Backend, stateNeutral, badgeSoft)
			reasonKey := pick(row.ReasoningMode == leaderboardReasonOn, "community.leaderboard.reasoning.badge_on", "community.leaderboard.reasoning.badge_off")
			smBadge(tr(reasonKey), pick(row.ReasoningMode == leaderboardReasonOn, stateInfo, stateNeutral), badgeSoft)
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
}

func (s *viewState) renderLeaderboardRow(row leaderboardRow, lay leaderboardTableLayout, extraCount int, grouped bool, expanded *bool, onToggle func()) {
	t, osOps := tokens(), osOpsBreakdownFromLeaderboardRow(row)
	renderToggle := func() {
		if grouped && extraCount > 0 && expanded != nil && onToggle != nil {
			lbl := pick(*expanded, tr("community.leaderboard.group.collapse"), trf("community.leaderboard.group.expand", "count", extraCount))
			inlineButton(design.ButtonGhost, lbl).Key("lb-toggle-" + row.Key).OnClick(onToggle)
		}
	}
	if lay.compact {
		ui.Column().Key("lb-row-"+row.Key).Style(style.Width(style.Fill), style.MinWidth(0), style.Padding(t.Space.Inset.NestedX, lay.padX), style.Gap(t.Space.Rel.Tight)).Children(func() {
			hRow(t.Space.Rel.Tight, func() {
				s.renderLeaderboardRowIdentity(row, osOps, lay.osOpsCols)
				renderToggle()
			}).Style(style.MinWidth(0))
			items := []factGridItem{{Label: tr("community.leaderboard.col.pass_rate"), Value: formatLeaderboardPassRate(row), Monospace: true, SingleLine: true}}
			if lay.osOpsCols {
				for _, item := range osOps.Items {
					items = append(items, factGridItem{Label: tr(item.LabelKey), Value: formatOSOpsMetricCell(item), Monospace: true, SingleLine: true})
				}
			}
			items = append(items,
				factGridItem{Label: tr("community.leaderboard.col.speed"), Value: formatLeaderboardSpeed(row), Monospace: true, SingleLine: true},
				factGridItem{Label: tr("community.leaderboard.col.memory"), Value: formatLeaderboardMem(row), Monospace: true, SingleLine: true},
				factGridItem{Label: tr("community.leaderboard.col.latency"), Value: formatLeaderboardLatency(row), Monospace: true, SingleLine: true},
			)
			factGrid(items, factGridOptions{MaxCols: 3, MinColWidth: 110, Gap: t.Space.Rel.Tight})
		})
		return
	}
	renderNumCell := func(val string, width float32) {
		ui.Row().Style(style.Width(width), style.NoShrink(true), style.Justify(style.End), style.Align(style.Center)).Children(func() {
			ui.Text(val).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(pick(val == "—", t.Color.FgTertiary, t.Color.FgPrimary)), style.SingleLine(true))
		})
	}
	ui.Row().Key("lb-row-"+row.Key).Style(style.Width(style.Fill), style.MinWidth(0), style.Align(style.Center), style.Padding(t.Space.Inset.NestedX, lay.padX), style.Gap(lay.colGap)).Children(func() {
		s.renderLeaderboardRowIdentity(row, osOps, lay.osOpsCols)
		renderNumCell(formatLeaderboardPassRate(row), lay.passW)
		if lay.osOpsCols {
			for _, item := range osOps.Items {
				renderNumCell(formatOSOpsMetricCell(item), lay.osW)
			}
		}
		renderNumCell(formatLeaderboardSpeed(row), lay.speedW)
		renderNumCell(formatLeaderboardMem(row), lay.memW)
		renderNumCell(formatLeaderboardLatency(row), lay.latW)
		if lay.hasToggle {
			ui.Row().Style(style.Width(lay.toggleW), style.NoShrink(true), style.Justify(style.End), style.Align(style.Center)).Children(renderToggle)
		}
	})
}
