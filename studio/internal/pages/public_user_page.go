package pages

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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

func (s *viewState) publicUserBackAction(c *ui.Context, page string) (string, func()) {
	if !s.isViewingPublicUserFrom(page) {
		return "", nil
	}
	key := pick(page == "space", "community.public_user.back_space", "community.public_user.back_leaderboard")
	return tr(c, key), func() { s.closePublicUserProfile() }
}

func (s *viewState) publicUserPageHeader(c *ui.Context) pageHeaderSpec {
	pu := &s.community.publicUser
	title := "@" + strings.TrimSpace(pu.login)
	return pageHeaderSpec{
		title: title,
		actions: func() {
			if headerRefreshIconButton(c, tr(c, "community.action.refresh"), pu.loading).Clicked() && !pu.loading {
				s.ensurePublicUserLoaded(true)
			}
			if headerPlainIconButton(c, remixicon.ExternalLink, tr(c, "community.action.open_in_browser")).Clicked() {
				c.OpenURLThen(community.PublicUserWebURL(pu.login), nil)
			}
		},
	}
}

func (s *viewState) publicUserView(c *ui.Context) {
	pu := &s.community.publicUser
	s.ensurePublicUserLoaded(false)
	t := tokens(c)

	if pu.loadErr != "" {
		noticeBanner(c, noticeBannerOptions{
			Key:     "public-user-error",
			Kind:    stateDanger,
			Size:    bannerCompact,
			Message: trf(c, "community.public_user.load_failed", "error", pu.loadErr),
			Actions: func() {
				if inlineButton(c, components.ButtonSecondary, tr(c, "common.retry")).Clicked() {
					s.ensurePublicUserLoaded(true)
				}
			},
		})
	}

	if pu.loading && pu.profile == nil && len(pu.submissions) == 0 {
		sunkenColumn(c.Key("public-user-loading"), t.Space.Inset.Surface, t.Space.Inset.Page, t.Space.Rel.Tight, func() {
			hCenter(c, t.Space.Rel.Tight, func() {
				dotLoader(c, dots.PatternOrbit, 16, t.Color.Accent, tr(c, "community.public_user.loading"))
				secondaryCaption(c, tr(c, "community.public_user.loading"))
			})
			components.Skeleton(c, components.SkeletonOptions{Lines: 3, Label: tr(c, "community.public_user.loading")})
		})
		return
	}

	if !pu.loading && pu.loadErr == "" && pu.profile == nil && len(pu.submissions) == 0 {
		emptyState(c, emptyStateOptions{
			Icon:        remixicon.Globe,
			Title:       tr(c, "community.public_user.not_found_title"),
			Description: trf(c, "community.public_user.not_found_desc", "login", pu.login),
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

	cardColumn(c.Key("public-user-card"), t.Space.Rel.Tight, func() {
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Section).Children(func() {
			s.renderLargeAvatar(c, "public-user-avatar", avatarURL, pu.login, 44)
			ui.Column(c).Grow(1).MinWidth(180).Gap(t.Space.Rel.Atomic).Children(func() {
				ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
					ui.Text(c, displayName).FontSize(t.Type.CardTitle).FontWeight(600).TextColor(t.Color.FgPrimary).SingleLine()
					secondaryCaption(c, "@"+pu.login).SingleLine()
					if joined != "" && joined != "—" {
						tertiaryCaption(c, "· "+trf(c, "community.public_user.joined", "date", joined)).SingleLine()
					}
				})
				if bio != "" {
					prettyText(c, bio).FontSize(t.Type.Caption).TextColor(t.Color.FgSecondary)
				}
			})
			smBadge(c, trf(c, "community.public_user.submissions_badge", "count", len(pu.submissions)), stateNeutral, badgeSoft)
		})
	})

	lb := s.ensureLeaderboardInited()
	hw := buildHardwareIndex(lb.officialRows, pu.submissions, lb.aggregates)
	rows := make([]leaderboardRow, 0, len(pu.submissions))
	for _, sub := range pu.submissions {
		r := submissionToLeaderboardRow(sub, lb.metaIdx, hw)
		r.Submitter = "" // Already viewing this user's page; avoid redundant self-link.
		rows = append(rows, r)
	}

	prevQuery := pu.query
	ui.Row(c.Key("public-user-search-bar")).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
		searchQueryBox(c.Key("public-user-search"), &pu.query, tr(c, "community.public_user.search_placeholder"), 260).
			Grow(1).MinWidth(180)
	})
	if pu.query != prevQuery {
		pu.page = 0
	}

	filtered := filterLeaderboardRows(rows, leaderboardFilters{Query: pu.query, Reasoning: leaderboardReasonAll})
	if len(filtered) == 0 {
		emptyState(c, emptyStateOptions{
			Icon:        remixicon.FileText,
			Title:       tr(c, "community.public_user.empty_subs_title"),
			Description: tr(c, "community.public_user.empty_subs_desc"),
			Surface:     emptyCard,
		})
		return
	}

	pageRows, curPage, totalPages := paginateSlice(filtered, &pu.page, leaderboardPageSize)
	groupedSection(c, trf(c, "community.public_user.submissions_heading", "count", len(filtered)), nil, func() {
		ui.Column(c.Key("public-user-sub-list")).FillWidth().MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
			for i, row := range pageRows {
				if i > 0 {
					cardDivider(c)
				}
				s.renderLeaderboardRow(c, row, 0, false, nil, nil)
			}
		})
	})
	if totalPages > 1 {
		status := trf(c, "community.pagination.status", "page", curPage+1, "total", totalPages)
		renderPagerBar(c, &pu.page, totalPages, status, tr(c, "community.pagination.prev"), tr(c, "community.pagination.next"), t.Control.MD)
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
