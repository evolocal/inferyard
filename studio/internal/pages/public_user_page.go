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
				ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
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
	groupedSection(trf("community.public_user.submissions_heading", "count", len(filtered)), nil, func() {
		ui.Column().Key("public-user-sub-list").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			for i, row := range pageRows {
				if i > 0 {
					cardDivider()
				}
				s.renderLeaderboardRow(row, false, 0, false, nil, nil)
			}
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
