package pages

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	st "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/analysis"
	"inferyard/internal/catalog"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	sidebar "inferyard/studio/internal/design/shell"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func init() { community.SetCallbackTranslator(l10n.T) }

const (
	authDiskCheckInterval                                                                                                         = 250 * time.Millisecond
	spaceTabSubmissions, spaceTabFeedback                                                                                         = 0, 1
	spaceConfirmNone, spaceConfirmWithdrawSubmission, spaceConfirmDeleteSubmission, spaceConfirmDeleteFeedback spaceConfirmAction = 0, 1, 2, 3
)

type (
	spaceConfirmAction int
	csAgg              = community.AggregateEntry
	csSub              = community.MySubmission
	csTick             = community.MyFeedbackTicket
	csAuth             = community.AuthStatus
	csPay              = community.SubmissionPayload
	avatarSlot         struct {
		url     string
		bmp     *ui.Bitmap
		loading bool
	}
	communityUIState struct {
		authLoaded, signingIn, aggregatesLoaded, aggregatesFetched, aggregatesFetching bool
		authStamp, authCheckedPath, authCheckedURL                                     string
		authCheckedAt                                                                  time.Time
		authCheckedRev                                                                 uint64
		authStatus                                                                     csAuth
		avatar                                                                         avatarSlot
		aggregates                                                                     []csAgg
		shares                                                                         map[shareKey]*shareState
		leaderboard                                                                    leaderboardUIState
		space                                                                          spaceUIState
		publicUser                                                                     publicUserUIState
		pendingLaunchRecipe                                                            *community.DeepLinkLaunchTarget
	}
	shareKey   struct{ project, userID, manifest string }
	shareState struct {
		visibility, note, problem, authStamp string
		noteOpen, busy                       bool
		result                               community.SubmitResult
	}
	shareSource struct {
		dir, runID, manifest string
		reportRun            *core.ReportRun
		service              *core.Service
		svg                  bool
		svgCount             int
		launchConfig         *community.LaunchConfig
		projectFn            func(vis, note string) (csPay, error)
	}
	spaceUIState struct {
		epoch, loadGen, attachmentUseSeq                                                                                                        uint64
		tab, attachmentInFlight                                                                                                                 int
		loading, editingProfile, savingProfile                                                                                                  bool
		ownerUserID, loadedForUserID, loadErr, profileErr, draftDisplayName, draftBio, draftSubVis, draftSubNote, subActionErr, ticketActionErr string
		highlightTicketID, editSubID, savingSubID, busySubID, busyTicketID, confirmID                                                           int64
		confirmKind                                                                                                                             spaceConfirmAction
		profile                                                                                                                                 *community.UserProfile
		submissions                                                                                                                             []csSub
		tickets                                                                                                                                 []csTick
		expandedDiag, loadedAttachments                                                                                                         map[int64]bool
		loadedAttachmentsOrder                                                                                                                  []int64
		attachmentCache                                                                                                                         map[string]*spaceAttachmentCacheEntry
		attachmentCacheOrder, attachmentQueue                                                                                                   []string
	}
	csConfirmMeta struct {
		t, d, c, toast string
		rpc            func(context.Context, string, int64, *http.Client) error
	}
)

var (
	communityAuthDiskRev atomic.Uint64
	shareCodeProblems    = map[string]string{"unsupported_suite_or_bundle_version": "reports.community.error_suite", "unsupported_scorer_version": "reports.community.error_suite", "payload_too_large": "reports.community.error_size", "rate_limit_exceeded": "reports.community.error_limit", "already_withdrawn": "reports.community.error_withdrawn", "account_blocked": "reports.community.error_account", "profile_unavailable": "reports.community.error_account", "invalid_or_expired_token": "reports.community.error_auth", "github_identity_required": "reports.community.error_auth"}
	csConfirmTable       = map[spaceConfirmAction]csConfirmMeta{spaceConfirmWithdrawSubmission: {"community.space.confirm.withdraw_title", "community.space.confirm.withdraw_desc", "community.space.submissions.withdraw", "community.space.toast.submission_withdrawn", community.WithdrawMySubmission}, spaceConfirmDeleteSubmission: {"community.space.confirm.delete_sub_title", "community.space.confirm.delete_sub_desc", "community.space.submissions.delete", "community.space.toast.submission_deleted", community.DeleteMyWithdrawnSubmission}, spaceConfirmDeleteFeedback: {"community.space.confirm.delete_fb_title", "community.space.confirm.delete_fb_desc", "community.space.feedback.delete", "community.space.toast.feedback_deleted", community.DeleteMyFeedbackTicket}}
	csBadgeK             = map[string]string{"trusted": "community.space.trust.trusted", "blocked": "community.space.trust.blocked", "approved": "reports.community.approved", "pending": "reports.community.pending", "rejected": "reports.community.rejected", "withdrawn": "community.space.submissions.status_withdrawn", "open": "community.space.feedback.status.open", "new": "community.space.feedback.status.open", "triaged": "community.space.feedback.status.in_progress", "in_progress": "community.space.feedback.status.in_progress", "resolved": "community.space.feedback.status.resolved", "closed": "community.space.feedback.status.closed"}
	csBadgeS             = map[string]design.StateKind{"trusted": lbSSuc, "blocked": lbSDng, "approved": lbSSuc, "pending": lbSInfo, "rejected": lbSWarn, "withdrawn": lbSNeut, "open": lbSInfo, "new": lbSInfo, "triaged": lbSWarn, "in_progress": lbSWarn, "resolved": lbSSuc, "closed": lbSNeut}
	fbCategoryKeys       = map[string]string{"bug": "feedback.category.bug", "feature": "feedback.category.feature", "model_request": "feedback.category.model_request", "ux": "community.space.feedback.category.ux", "benchmark": "community.space.feedback.category.benchmark"}
)

func (s *viewState) bgCtx() context.Context {
	return pick(s != nil && s.ctx != nil, func() context.Context { return s.ctx }, context.Background)()
}
func csBtn(show bool, v design.ButtonVariant, k, lblKey string, dis bool, fn func(), extra ...st.Attr) {
	if show {
		pick(v == lbBDng, func() ui.Element { return quietDangerButton(tr(lblKey)) }, func() ui.Element { return sizedButton(v, design.SizeMD, tr(lblKey)).Style(st.AlignSelf(st.Center)) })().Key(k).Style(extra...).Disabled(dis).OnClick(guardClick(dis, fn))
	}
}
func csEditActions(kp string, saving, canSave bool, onCancel, onSave func()) {
	lbEndRow(func() {
		outlineButton(tr("common.cancel")).Key(kp + "-cancel").Disabled(saving).OnClick(guardClick(saving, onCancel))
		primaryActionButton(tr(pick(saving, "community.space.profile.saving", "community.space.profile.save")), saving).Key(kp + "-save").Disabled(!canSave).OnClick(guardClick(!canSave, onSave))
	})
}
func communityErrorKey(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, community.ErrNotAuthenticated), errors.Is(err, community.ErrAuthExpired), errors.Is(err, community.ErrAccountChanged):
		return "reports.community.error_auth"
	case errors.Is(err, community.ErrAccountBlocked):
		return "feedback.error.account_blocked"
	case errors.Is(err, community.ErrRateLimited):
		return "err.rate_limited"
	case errors.Is(err, community.ErrRecordNotFound):
		return "err.not_found"
	case errors.Is(err, context.Canceled):
		return "err.cancelled"
	case errors.Is(err, context.DeadlineExceeded), os.IsTimeout(err):
		return "err.network_timeout"
	}
	return classifyCommunityErrorKey(err.Error())
}
func classifyCommunityErrorKey(raw string) string {
	low := strings.ToLower(lbTrim(raw))
	switch {
	case low == "":
		return ""
	case strings.Contains(low, "timeout"), strings.Contains(low, "deadline exceeded"):
		return "err.network_timeout"
	case strings.Contains(low, "canceled"), strings.Contains(low, "cancelled"):
		return "err.cancelled"
	case strings.Contains(low, "401"), strings.Contains(low, "403"), strings.Contains(low, "not_authenticated"), strings.Contains(low, "token_refresh_failed"), strings.Contains(low, "oauth_"), strings.Contains(low, "invalid_token"):
		return "err.auth_required"
	case strings.Contains(low, "429"), strings.Contains(low, "rate_limit"):
		return "err.rate_limited"
	case strings.Contains(low, "404"), strings.Contains(low, "not_found"):
		return "err.not_found"
	case strings.Contains(low, "postgrest_error"), strings.Contains(low, "status=5"), strings.Contains(low, "status=4"), strings.Contains(low, " (5"), strings.Contains(low, " (4"):
		return "err.upstream_http_error"
	case strings.Contains(low, "dial "), strings.Contains(low, "no such host"), strings.Contains(low, "connection"), strings.Contains(low, "eof"), strings.Contains(low, "tls"), strings.Contains(low, "fetch_"), strings.Contains(low, "http"):
		return "err.connection_error"
	default:
		return "err.operation_failed"
	}
}
func localizeCommunityError(raw string) string {
	trimmed := lbTrim(raw)
	if trimmed == "" {
		return ""
	}
	loc := design.ContextLocale()
	if strings.HasPrefix(trimmed, "err.") || strings.HasPrefix(trimmed, "reports.community.") || strings.HasPrefix(trimmed, "feedback.error.") {
		if msg := l10n.T(loc, trimmed); msg != "" && msg != trimmed {
			return msg
		}
	}
	if msg, ok := humanKnownFor(loc, trimmed); ok {
		return msg
	}
	return l10n.T(loc, classifyCommunityErrorKey(trimmed))
}
func csErrNotice(tmpl, msg string) {
	if msg != "" {
		compactNotice(lbSDng, pick(tmpl == "", func() string { return msg }, func() string { return trf(tmpl, "error", localizeCommunityError(msg)) })())
	}
}
func csUpdateFirst[T any](xs []T, m func(T) bool, fn func(*T)) {
	i := lbIdx(xs, m)
	emitIf(i >= 0, func() { fn(&xs[i]) })
}
func csBadge(v string) ui.Element {
	k, ok := csBadgeK[v]
	return smBadge(pick(ok, tr(k), v), pick(ok, csBadgeS[v], lbSNeut), badgeSoft)
}
func invalidateCommunityAuthDiskCache() { communityAuthDiskRev.Add(1) }
func currentAuthDiskStampFor(path, supaURL string) string {
	if info, err := os.Stat(path); err == nil {
		return lbFmt("%s|%s|%d|%d", supaURL, path, info.Size(), info.ModTime().UnixNano())
	}
	return supaURL + "|missing"
}
func (s *viewState) recordCommunityAuthStatus(as csAuth) {
	c, p, u := &s.community, community.AuthCredentialsPath(), community.SupabaseURL()
	c.authStatus, c.authStamp, c.authLoaded, c.authCheckedAt, c.authCheckedPath, c.authCheckedURL, c.authCheckedRev = as, currentAuthDiskStampFor(p, u), true, time.Now(), p, u, communityAuthDiskRev.Load()
}
func (s *viewState) resetCommunityAccountState(resetFB bool) {
	s.community.avatar = avatarSlot{}
	s.resetSpaceState()
	emitIf(resetFB, s.resetFeedbackForAuthChange)
}
func (s *viewState) ensureCommunityAuthLoaded() csAuth {
	c, p, u, rev := &s.community, community.AuthCredentialsPath(), community.SupabaseURL(), communityAuthDiskRev.Load()
	if !(c.authLoaded && p == c.authCheckedPath && u == c.authCheckedURL && rev == c.authCheckedRev && time.Since(c.authCheckedAt) < authDiskCheckInterval) {
		stamp := currentAuthDiskStampFor(p, u)
		c.authCheckedAt, c.authCheckedPath, c.authCheckedURL, c.authCheckedRev = time.Now(), p, u, rev
		if !c.authLoaded || c.authStamp != stamp {
			prev, next := c.authStatus, community.CurrentStatus()
			c.authStatus, c.authStamp, c.authLoaded = next, stamp, true
			lbDo(!next.Authenticated || (prev.Authenticated && prev.UserID != next.UserID), func() { s.resetCommunityAccountState(prev.UserID != "") }, func() { emitIf(prev.UserID != "" && prev.UserID != next.UserID, s.resetFeedbackForAuthChange) })
		}
	}
	return c.authStatus
}
func (s *viewState) startCommunityGitHubSignIn() {
	if !s.community.signingIn {
		failTmpl, okTmpl, bf := tr("settings.community.toast.auth_failed"), tr("settings.community.toast.signed_in"), atomic.Bool{}
		fail := func(e error) {
			s.enqueueErrorToast(strings.ReplaceAll(failTmpl, "{error}", localizeCommunityError(communityErrorKey(e))))
		}
		if pending, err := community.StartGitHubLogin(); err != nil {
			fail(err)
			s.notify()
		} else {
			s.community.signingIn = true
			s.notify()
			loginCtx, cancel := context.WithTimeout(s.bgCtx(), 3*time.Minute)
			ui.Current().OpenURLThen(pending.AuthURL, func(e error) {
				if e != nil {
					bf.Store(true)
					cancel()
					pending.Close()
					s.updateViewIfActive(func() { s.community.signingIn = false; fail(e) })
				}
			})
			goAsync(s, func(context.Context) (csAuth, error) { defer cancel(); return pending.Wait(loginCtx, nil) }, func(as csAuth, err error) {
				if !bf.Load() {
					s.community.signingIn = false
					lbDo(err != nil, func() { fail(err) }, func() {
						prev := s.community.authStatus.UserID
						s.recordCommunityAuthStatus(as)
						emitIf(prev != as.UserID, func() { s.resetCommunityAccountState(prev != "") })
						s.enqueueStatusToast(strings.ReplaceAll(okTmpl, "{login}", as.GitHubLogin))
					})
				}
			})
		}
	}
}
func (s *viewState) signOutCommunity() {
	_ = community.Logout()
	s.recordCommunityAuthStatus(community.CurrentStatus())
	s.resetCommunityAccountState(true)
	s.enqueueStatusToast(tr("settings.community.toast.signed_out"))
	s.notify()
}
func (s *viewState) settingsCommunitySection() {
	as, b, gap := s.ensureCommunityAuthLoaded(), s.community.signingIn, lbTok().Space.Rel.Tight
	desc, rT, gT := pick(as.Authenticated, trf("settings.community.signed_in_desc", "login", as.GitHubLogin), tr("settings.community.signed_out_desc")), tr("settings.community.row_title"), tr("settings.group.community")
	siL, oL, sL, onSI, openS, signOut := tr("settings.community.sign_in"), tr("settings.community.open_workspace"), tr("settings.community.sign_out"), guardClick(b, s.startCommunityGitHubSignIn), s.lbN(func() { s.openMySpace(spaceTabSubmissions, 0) }), s.signOutCommunity
	ctrl := pick(as.Authenticated, func() { button(oL).OnClick(openS); ghostButton(sL).OnClick(signOut) }, func() { secondaryActionButton(siL, b).Disabled(b).OnClick(onSI) })
	row := func() { cardSettingRow(rT, desc, func() { hWrapCenter(gap, ctrl) }) }
	lbCol(func() { groupedSection(gT, nil, row) }, fillMin0, siblingPositionTransition()).Key("settings-community-section")
}
func (s *viewState) ensureAvatar(slot *avatarSlot, avatarURL string) *ui.Bitmap {
	u, dec, cachePath := lbTrim(avatarURL), func(raw []byte) *ui.Bitmap { b, _ := ui.DecodeBitmap(raw); return b }, ""
	if u == "" || slot.url == u {
		emitIf(u == "", func() { *slot = avatarSlot{} })
		return slot.bmp
	}
	slot.url, slot.bmp = u, nil
	if dir := catalog.CacheDir(); dir != "" {
		sum := sha256.Sum256([]byte(u))
		cachePath = filepath.Join(dir, "avatars", hex.EncodeToString(sum[:16])+".img")
		cached, _ := os.ReadFile(cachePath)
		if slot.bmp = dec(cached); slot.bmp != nil {
			slot.loading = false
			return slot.bmp
		}
	}
	if s.win != nil || strings.HasPrefix(u, "http://127.0.0.1:") {
		slot.loading = true
		goAsync(s, func(ctx context.Context) (bmp *ui.Bitmap, _ error) {
			url := u + pick(!strings.Contains(u, "s=") && strings.Contains(u, "avatars.githubusercontent.com"), pick(strings.Contains(u, "?"), "&s=96", "?s=96"), "")
			if req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil); err == nil {
				req.Header.Set("User-Agent", "InferYard-Studio/1")
				if resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req); err == nil {
					raw, rErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
					_ = resp.Body.Close()
					if resp.StatusCode == http.StatusOK && rErr == nil {
						bmp = dec(raw)
						emitIf(bmp != nil && cachePath != "", func() { _ = os.MkdirAll(filepath.Dir(cachePath), 0o755); _ = os.WriteFile(cachePath, raw, 0o644) })
					}
				}
			}
			return
		}, func(b *ui.Bitmap, _ error) { emitIf(slot.url == u, func() { slot.loading, slot.bmp = false, b }) })
	}
	return nil
}
func renderAvatarCircle(k string, bmp *ui.Bitmap, login string, sz, fs float32) {
	t := lbTok()
	if bmp != nil {
		ui.Box().Key(k+"-img").Style(st.Width(sz), st.Height(sz), lbNoShr).Draw(func(p *ui.Painter, r ui.Rect) { p.Clip(r, r.W/2, func() { p.Image(bmp, r, ui.Cover) }) })
	} else {
		r, _ := utf8.DecodeRuneInString(lbTrim(login))
		ch := pick(r != utf8.RuneError, strings.ToUpper(string(r)), "U")
		lbBox(func() { lbT(ch, st.FontSize(fs), st.FontWeight(700), st.TextColor(t.Color.Accent), lb1Line) }, st.Width(sz), st.Height(sz), st.Radius(t.Radius.Full), st.Background(t.Color.AccentSelection), centerXY, lbNoShr).Key(k + "-fallback")
	}
}
func (s *viewState) sidebarAccountBar() {
	t, as, rowH := lbTok(), s.ensureCommunityAuthLoaded(), s.sidebarRowHeight()
	rel, in, col := t.Space.Rel, t.Space.Inset, t.Color
	hoverBg, pressedBg := col.Surface.Mix(col.Canvas, 0.5), col.Surface.Mix(col.Canvas, 0.25)
	hov := func(e ui.Element) { applyHoverPressBg(e, st.Transparent, hoverBg, pressedBg, false) }
	mk := func(e ui.Element, k, l string, a ...st.Attr) ui.Element {
		return e.Key(k).FocusRing(true).FocusRingOffset(-2).Style(a...).Role(ui.RoleButton).Focusable().Label(l)
	}
	minH := max(rowH, float32(math.Ceil(float64(max(float32(36), singleLineTextHeight(t.Type.Caption)+singleLineTextHeight(t.Type.ShellDetail)+rel.Atomic)))))
	lbBox(func() {
		if !as.Authenticated {
			lbl, fg := tr(pick(s.community.signingIn, "shell.account.signing_in", "shell.account.sign_in")), col.FgSecondary
			btn := mk(ui.Row(), "sidebar-account-sign-in", lbl, lbFill, st.MinHeight(rowH), st.Align(st.Center), st.Gap(rel.Tight), st.Padding(0, rel.Tight), st.Radius(sidebar.InsetControlRadius))
			emitIf(!s.community.signingIn, func() {
				hov(btn)
				fg = hoverPressColor(btn, col.FgSecondary, col.FgPrimary, col.FgPrimary, false)
				btn.OnClick(func() { s.closeMobileShellDrawer(); s.startCommunityGitHubSignIn() })
			})
			ic := func() {
				remixicon.IconWithHover(remixicon.Globe, sidebar.ControlIconSize, fg, pick(s.community.signingIn, fg, col.FgPrimary), btn)
			}
			btn.Children(func() { sidebarIconSlot(ic); bodyTxt(lbl, fg, st.FontWeight(500), st.Grow(1), lbMin0, lb1Line); emitIf(!s.community.signingIn, func() { txtOf(tr("shell.account.local_optional"), t.Type.ShellDetail, col.FgTertiary, lbNoShr, lb1Line) }) })
		} else {
			handle, wsHint, active, outLbl, sd, f3, c1, w5 := "@"+as.GitHubLogin, tr("shell.account.workspace_hint"), canonicalPageID(s.selected) == "space", tr("shell.account.sign_out"), st.FontSize(t.Type.ShellDetail), st.TextColor(col.FgTertiary), pick(canonicalPageID(s.selected) == "space", col.Accent, col.FgPrimary), st.FontWeight(500)
			hRow(rel.Atomic, func() {
				btn := mk(ui.Row(), "sidebar-account-profile", handle+" · "+wsHint, st.Grow(1), lbMin0, st.MinHeight(minH), st.Align(st.Center), st.Gap(rel.Tight), st.Padding(in.ControlY, rel.Tight), st.Radius(sidebar.InsetControlRadius), sidebarRowSurfaceStyle(active)).AccessSelected(active).Current(pick(active, ui.CurrentPage, ui.CurrentNone))
				design.Tooltip(btn.OnClick(s.lbN(func() { s.closeMobileShellDrawer(); s.openMySpace(spaceTabSubmissions, 0) })).Children(func() {
					renderAvatarCircle("account-avatar", s.ensureAvatar(&s.community.avatar, as.AvatarURL), as.GitHubLogin, 36, t.Type.Body)
					vGrow(rel.Atomic, func() { capTxt(handle, c1, w5, lbMin0, lb1Line); lbT(wsHint, sd, f3, lbMin0, lb1Line) })
				}), wsHint)
				outBtn := mk(ui.Box(), "sidebar-account-sign-out", outLbl, st.Width(rowH), st.Height(rowH), st.Radius(sidebar.InsetControlRadius), centerXY, lbNoShr)
				hov(outBtn)
				outFg := hoverPressColor(outBtn, col.FgTertiary, col.FgPrimary, col.FgPrimary, false)
				design.Tooltip(outBtn.OnClick(s.signOutCommunity).Children(func() { remixicon.IconWithHover(remixicon.Unlink, 16, outFg, col.FgPrimary, outBtn) }), outLbl)
			}).Key("sidebar-account-signed-in")
		}
	}, lbFill, st.MinHeight(minH), st.Justify(st.Center), st.PaddingStart(sidebar.SidebarOuterPad), st.PaddingEnd(sidebar.SidebarOuterPad)).Key("sidebar-account-wrap")
}
func (s *viewState) renderDrawerCommunityBenchmarks(artifactID, preferredHW string) {
	c := &s.community
	emitIf(!c.aggregatesLoaded, func() { c.aggregates, c.aggregatesLoaded = community.LoadCachedAggregates(), true })
	if !c.aggregatesFetched && !s.communityNetworkDisabled() {
		c.aggregatesFetched, c.aggregatesFetching = true, true
		goAsync(s, func(x context.Context) ([]csAgg, error) { return community.FetchAggregates(x, nil) }, func(e []csAgg, err error) {
			c.aggregatesFetching = false
			emitIf(err == nil, func() { c.aggregates, c.aggregatesLoaded = e, true })
		})
	}
	matched, t := community.AggregatesForArtifact(c.aggregates, artifactID, preferredHW), lbTok()
	rel, in, minH, hLbl, bLbl := t.Space.Rel, t.Space.Inset, max(52, captionLineHeight()*2+t.Space.Rel.Atomic*2+5), tr("models.catalog.community.heading"), tr("models.catalog.community.open_board")
	openBoard := s.lbN(func() {
		s.modelCatalog.drawerOpen = false
		emitIf(s.downloadsUI != nil, func() { s.downloadsUI.modelDrawerOpen = false })
		s.enterCommunityPage("leaderboard", func() {
			lb := s.ensureLeaderboardInited()
			lb.tab, lb.filters, lb.page, lb.filters.Query = leaderboardTabAggregates, defaultLeaderboardFilters(), 0, lbTrim(artifactID)
			s.ensureLeaderboardPublicLoaded(false)
		})
	})
	vStack(rel.Atomic, func() {
		hRow(rel.Tight, func() { heading(hLbl, 3); ui.Spacer(); ghostButton(bLbl).OnClick(openBoard) })
		vStack(rel.Atomic, func() {
			if len(matched) == 0 {
				sk, emp := design.SkeletonOptions{Lines: 2, Label: tr("common.loading.detail_content")}, tr("models.catalog.community.empty")
				sunkenColumn(in.ControlY, in.NestedY, 0, pick(c.aggregatesFetching, func() { design.Skeleton(sk) }, func() { tertiaryCaption(emp) })).Key(pick(c.aggregatesFetching, "catalog-drawer-community-loading", "catalog-drawer-community-empty")).Style(st.MinHeight(minH), st.Justify(st.Center))
			} else {
				cardInsetWell(ui.Column().Key("catalog-drawer-community-well").Style(fillMin0, st.Gap(0))).Children(func() {
					mSt, c1, w6 := st.Of(st.FontSize(t.Type.ShellDetail), st.FontWeight(600), lbTnum, st.TextColor(t.Color.FgPrimary), lb1Line), t.Color.FgPrimary, st.FontWeight(600)
					for i, row := range matched[:min(len(matched), 4)] {
						lbDiv(i)
						hw, eng, met := row.HardwareClass, row.Engine+"/"+row.Backend, lbFmtMetrics(leaderboardRow{SpeedTPS: row.MedianTPS})[1]+pick(row.MedianPassRate != nil, lbFmt(" · %.1f%%", lbPtr(row.MedianPassRate)*100), "")
						sub := lbFmt("%s@%s · %s", row.Suite, row.BundleVersion, trf("models.catalog.community.samples", "samples", row.SampleCount, "contributors", row.ContributorCount))
						top := func() { capTxt(hw, c1, w6, lb1Line); lbNeut(eng); ui.Spacer(); lbT(met, mSt) }
						cfg := community.SanitizeLaunchConfig(row.RecommendedLaunchConfig)
						cmdText := pick(cfg != nil, formatLaunchConfigCommand(cfg, row.Engine, nil), "")
						chips := launchConfigSummaryChips(cfg, nil)
						aggRow := row
						vStack(rel.Atomic, func() {
							hWrap(rel.Atomic, top)
							lbMuted1(sub).Style(lbTnum)
							emitIf(cfg != nil, func() {
								hWrapCenter(rel.Atomic, func() {
									for _, chip := range chips {
										smBadge(chip, lbSNeut, badgeOutline)
									}
									emitIf(cmdText != "", func() {
										cpBtn := cardGhostIconButton(remixicon.Copy, tr("community.leaderboard.action.copy_cmd")).Key(lbFmt("comm-agg-copy-%d-%s", i, aggRow.ArtifactID)).Style(st.Width(t.Control.XS), st.Height(t.Control.XS)).OnClick(s.lbN(func() { s.copyUsageText(cmdText) }))
										design.Tooltip(cpBtn, cmdText)
									})
									inlineButton(design.ButtonGhost, tr("community.leaderboard.action.launch")).Key(lbFmt("comm-agg-launch-%d-%s", i, aggRow.ArtifactID)).OnClick(s.lbN(func() {
										s.modelCatalog.drawerOpen = false
										emitIf(s.downloadsUI != nil, func() { s.downloadsUI.modelDrawerOpen = false })
										s.launchFromLeaderboardRow(leaderboardRow{ArtifactID: aggRow.ArtifactID, Engine: aggRow.Engine, LaunchConfig: cfg})
									}))
								})
							})
						}).Key(lbFmt("comm-agg-%s-%s-%s-%s", row.ArtifactID, hw, row.Engine, row.ReasoningMode)).Style(lbMin0, st.Padding(in.NestedY, in.NestedX))
					}
				})
			}
		}).Key("catalog-drawer-community-body").Style(lbMin0, st.MinHeight(minH), sizeHeightTransition())
	}).Key("catalog-drawer-community").Style(lbMin0, sizeHeightTransition())
}
func (s *viewState) resolveShareDigest(dir, runID string) (h string) {
	if lbTrim(dir) != "" {
		h, _ = pick(s.service != nil, func() (string, error) { return s.service.ResolveRunShareDigest(s.ctx, dir, runID) }, func() (string, error) { return community.ResolveRunShareDigest(s.ctx, nil, dir, runID) })()
	}
	return
}
func (s *viewState) renderReportCommunityShare(_ ui.Element, ref string, run *core.ReportRun) {
	s.renderCommunityShare(pageWindowState([2]any{ref, run}, func() shareSource {
		dir := s.resolveLocalRunDirForReport(ref, *run)
		hash := s.resolveShareDigest(dir, run.Source.RunID)
		src := shareSource{dir: dir, runID: run.Source.RunID, manifest: hash, reportRun: run, service: s.service}
		if hash != "" && community.SharesSVG(run.Facets.BundleLabel) {
			src.svg, src.svgCount = true, community.ShareableSVGCount(run.Facets.BundleLabel, lbMap(run.SVGOutputs, func(x core.ReportSVGOutput) analysis.SVGRequestOutput {
				return analysis.SVGRequestOutput{CaseID: x.CaseID, Status: x.Status, SVG: x.SVG, Bytes: int(x.Bytes)}
			}))
		}
		return src
	}))
}
func (s *viewState) renderRunCommunityShare(_ ui.Element, run core.RunSummary) {
	if !s.remoteView() && run.Sealed && run.Path != "" && bmRunDone(run.Status) && emptyText(run.StopReason) != "diagnostic_run_not_formal" {
		s.renderCommunityShare(pageWindowState("share-"+run.Path, func() shareSource {
			return shareSource{dir: run.Path, runID: run.RunId, manifest: s.resolveShareDigest(run.Path, run.RunId), service: s.service, svg: community.SharesSVG(emptyText(run.Bundle))}
		}))
	}
}
func buildSweepItemLaunchConfig(rec core.SweepRecord, it core.SweepItem) *community.LaunchConfig {
	var ctxPtr *int64
	if it.Request.ContextSize > 0 {
		v := it.Request.ContextSize
		ctxPtr = &v
	}
	family := cmp.Or(strings.TrimSpace(it.Family), strings.TrimSpace(rec.Family))
	formal := it.Request.Formal && (family == "" || engineSupportsFormalMode(family))
	return community.SanitizeLaunchConfig(&community.LaunchConfig{
		Command:     it.Command,
		StartupArgs: it.Request.ExtraArgs,
		ContextSize: ctxPtr,
		GPULayers:   cloneIntPtrUI(it.Request.GPULayers),
		Threads:     cloneIntPtrUI(it.Request.Threads),
		Formal:      formal,
	})
}
func (s *viewState) renderSweepItemCommunityShare(rec core.SweepRecord, it core.SweepItem) {
	if rec.NodeID != "" && rec.NodeID != core.LocalNodeID {
		return
	}
	runPath := strings.TrimSpace(it.RunPath)
	if runPath == "" || it.Status != core.SweepItemDone {
		return
	}
	s.renderCommunityShare(pageWindowState("sweep-share-"+rec.ID+"-"+runPath, func() shareSource {
		return shareSource{
			dir:          runPath,
			runID:        it.RunID,
			manifest:     s.resolveShareDigest(runPath, it.RunID),
			service:      s.service,
			svg:          community.SharesSVG(rec.Bundle),
			launchConfig: buildSweepItemLaunchConfig(rec, it),
		}
	}))
}
func (s *viewState) renderStrataTuneCommunityShare(job *core.StrataAutoTuneJob) {
	if job == nil || s.remoteView() {
		return
	}
	runPath := strings.TrimSpace(job.RunPath)
	if runPath == "" {
		return
	}
	s.renderCommunityShare(pageWindowState("strata-tune-share-"+job.ID+"-"+runPath, func() shareSource {
		return shareSource{
			dir:      runPath,
			runID:    job.RunID,
			manifest: s.resolveShareDigest(runPath, job.RunID),
			service:  s.service,
			svg:      community.SharesSVG(cmp.Or(job.Bundle, core.SweepBundle)),
		}
	}))
}
func (src *shareSource) project(vis, note string) (csPay, error) {
	var (
		p   csPay
		err error
	)
	if src.projectFn != nil {
		p, err = src.projectFn(vis, note)
	} else if src.reportRun != nil {
		p, err = buildSubmissionFromReportRunWithService(src.service, src.dir, *src.reportRun, vis, note)
	} else {
		bg, opts := context.Background(), community.ProjectOptions{Visibility: vis, Note: note, RunID: src.runID}
		p, err = pick(src.service != nil, func() (csPay, error) { return src.service.ProjectRunForCommunity(bg, src.dir, src.runID, opts) }, func() (csPay, error) { return community.ProjectRunDir(src.dir, opts) })()
	}
	if err == nil && src.launchConfig != nil {
		if sanitized := community.SanitizeLaunchConfig(src.launchConfig); sanitized != nil {
			p.LaunchConfig = sanitized
		}
	}
	return p, err
}
func (s *viewState) submitCommunityShare(src *shareSource, key shareKey, share *shareState) {
	if !share.busy && share.result.Outcome == "" && key.userID != "" && community.NoteUnits(share.note) <= community.MaxNoteUnits {
		share.busy, share.problem, share.authStamp = true, "", s.community.authStamp
		s.notify()
		vis, note := share.visibility, share.note
		go func(ctx context.Context) {
			res, prob := src.submit(ctx, key, vis, note)
			ok := func() { share.result, share.note, share.noteOpen = res, "", false; s.invalidateSpaceCache(key.userID) }
			s.updateViewIfActive(func() { share.busy, share.problem = false, prob; emitIf(prob == "", ok) })
		}(s.bgCtx())
	}
}
func (src *shareSource) submit(ctx context.Context, key shareKey, vis, note string) (community.SubmitResult, string) {
	if p, err := src.project(vis, note); err != nil {
		return community.SubmitResult{}, pick(strings.HasPrefix(err.Error(), "unsupported_suite_or_bundle_version"), "reports.community.error_suite", "reports.community.error_evidence")
	} else if badM := p.SourceManifestSHA256 != key.manifest || (len(p.SVGOutputs) > 0 && !src.svg); badM || key.project != community.SupabaseURL() {
		return community.SubmitResult{}, pick(badM, "reports.community.error_changed", "reports.community.error_auth")
	} else if res, err := community.SubmitPayloadForUser(ctx, key.userID, p, nil); err == nil {
		return res, ""
	} else {
		msg := err.Error()
		return community.SubmitResult{}, cmp.Or(shareCodeProblems[res.Error], pick(errors.Is(err, community.ErrInvalidSubmissionResponse), "reports.community.error_response",
			pick(strings.HasPrefix(msg, "token_refresh_failed") || msg == "not_authenticated" || msg == "account_changed_reconfirm" || msg == "invalid_refresh_response", "reports.community.error_auth",
				pick(strings.HasPrefix(msg, "submit_failed (4"), "reports.community.error_rejected", "reports.community.error_network"))))
	}
}
func (s *viewState) spaceScrollKey() string {
	return pick(s.isViewingPublicUserFrom("space"), "space/user", pick(s.community.space.tab == spaceTabFeedback, "space/feedback", "space/submissions"))
}
func (s *viewState) resetSpaceState() {
	s.community.space = spaceUIState{epoch: s.community.space.epoch + 1}
	emitIf(s.imageLightbox.open && !s.imageLightbox.fromDraft, s.closeImageLightbox)
}
func (s *viewState) invalidateSpaceCache(uid string) {
	sp := &s.community.space
	emitIf(uid == "" || sp.ownerUserID == "" || sp.ownerUserID == uid, func() { sp.loadedForUserID, sp.loading, sp.loadGen = "", false, sp.loadGen+1 })
}
func (s *viewState) spaceStateMatches(uid string, epoch uint64) bool {
	auth := s.ensureCommunityAuthLoaded()
	return auth.Authenticated && auth.UserID == uid && s.community.space.epoch == epoch
}
func (s *viewState) openMySpace(tab int, hlID int64) {
	s.enterCommunityPage("space", func() {
		s.ensureCommunityAuthLoaded()
		s.community.space.tab, s.community.space.highlightTicketID = pick(tab == spaceTabFeedback, spaceTabFeedback, spaceTabSubmissions), hlID
		s.ensureSpaceLoaded(hlID > 0)
	})
}
func (s *viewState) ensureSpaceLoaded(force bool) {
	auth, sp, rst := s.ensureCommunityAuthLoaded(), &s.community.space, func(fb bool) { s.resetSpaceState(); emitIf(fb, s.resetFeedbackForAuthChange) }
	if !auth.Authenticated {
		had := sp.ownerUserID != ""
		emitIf(had || sp.loadedForUserID != "" || sp.loading, func() { rst(had) })
		return
	}
	if sp.ownerUserID != "" && sp.ownerUserID != auth.UserID {
		tab, hl := sp.tab, sp.highlightTicketID
		rst(true)
		sp.tab, sp.highlightTicketID = tab, hl
	}
	if !((sp.loading && sp.ownerUserID == auth.UserID) || (sp.loadedForUserID == auth.UserID && !force)) {
		sp.ownerUserID = auth.UserID
		if s.communityNetworkDisabled() {
			sp.loadedForUserID = auth.UserID
		} else {
			sp.loadGen, sp.loading, sp.loadErr = sp.loadGen+1, true, ""
			gen, uid, epoch, ctx := sp.loadGen, auth.UserID, sp.epoch, s.bgCtx()
			go func() {
				p, subs, tix, pE, sE, tE := (*community.UserProfile)(nil), []csSub(nil), []csTick(nil), error(nil), error(nil), error(nil)
				lbParallel(func() { p, pE = community.EnsureAndFetchMyProfile(ctx, uid, nil) }, func() { subs, sE = community.FetchMySubmissions(ctx, uid, nil) }, func() { tix, tE = community.FetchMyFeedbackTickets(ctx, uid, nil) })
				s.updateViewIfActive(func() {
					if s.spaceStateMatches(uid, epoch) && sp.loadGen == gen {
						sp.loading, sp.loadedForUserID, sp.loadErr, sp.profile, sp.submissions, sp.tickets = false, uid, "", pick(pE == nil && p != nil, p, sp.profile), pick(sE == nil, subs, sp.submissions), pick(tE == nil, tix, sp.tickets)
						if err := cmp.Or(pE, sE, tE); err != nil {
							sp.loadErr = communityErrorKey(err)
							emitIf(errors.Is(err, community.ErrNotAuthenticated) || errors.Is(err, community.ErrAccountChanged), func() { s.community.authLoaded = false; rst(true) })
						}
					}
				})
			}()
		}
	}
}
func (s *viewState) runSpaceAction(toastKey string, work func(context.Context, string) (func(*spaceUIState), error), finish func(*spaceUIState, string)) {
	if auth, sp := s.ensureCommunityAuthLoaded(), &s.community.space; auth.Authenticated && sp.ownerUserID == auth.UserID {
		uid, epoch, okMsg := auth.UserID, sp.epoch, tr(toastKey)
		goAsync(s, func(c context.Context) (func(*spaceUIState), error) { return work(c, uid) }, func(apply func(*spaceUIState), err error) {
			if s.spaceStateMatches(uid, epoch) {
				finish(sp, pick(err != nil, func() string { return communityErrorKey(err) }, func() string { return "" })())
				emitIf(err == nil, func() { emitIf(apply != nil, func() { apply(sp) }); s.enqueueStatusToast(okMsg) })
			}
		})
		s.notify()
	}
}
func (s *viewState) runSpaceItemAction(isTk bool, id int64, toastKey string, rpc func(context.Context, string) error, apply func(*spaceUIState)) {
	sp, auth := &s.community.space, s.ensureCommunityAuthLoaded()
	bp, ep := pick(isTk, &sp.busyTicketID, &sp.busySubID), pick(isTk, &sp.ticketActionErr, &sp.subActionErr)
	if auth.Authenticated && *bp == 0 && sp.ownerUserID == auth.UserID {
		*bp, *ep = id, ""
		s.runSpaceAction(toastKey, func(c context.Context, u string) (func(*spaceUIState), error) { return apply, rpc(c, u) }, func(_ *spaceUIState, m string) { *bp, *ep = 0, m })
	}
}
func (s *viewState) spacePageHeader() pageHeaderSpec {
	if s.isViewingPublicUserFrom("space") {
		return s.publicUserPageHeader()
	}
	auth, sp := s.ensureCommunityAuthLoaded(), &s.community.space
	return communityPageHeader(tr("community.space.title"), auth.Authenticated, sp.loading, s.lbN(func() { s.ensureSpaceLoaded(true) }), community.MySpaceWebURL())
}
func (s *viewState) spaceView() {
	if s.isViewingPublicUserFrom("space") {
		s.publicUserView()
	} else if auth := s.ensureCommunityAuthLoaded(); !auth.Authenticated {
		soT, soD, signIn := tr("community.space.signed_out.title"), tr("community.space.signed_out.desc"), func() { s.renderCommunitySignInButton(false, "settings.community.sign_in", false) }
		layoutDataCanvas(func() { communityEmptyCard(remixicon.Globe, soT, soD, signIn) })
	} else {
		s.ensureSpaceLoaded(false)
		sp, t, p := &s.community.space, lbTok(), lbPtr(s.community.space.profile)
		login := cmp.Or(lbTrim(p.GitHubLogin), auth.GitHubLogin)
		name, bio, avURL, trust := cmp.Or(lbTrim(p.DisplayName), login), lbTrim(p.Bio), cmp.Or(lbTrim(p.AvatarURL), auth.AvatarURL), lbTrim(p.TrustLevel)
		layoutDataCanvas(func() {
			vStack(t.Space.Rel.Section, func() {
				s.lbRetryBanner("space-load-error", "community.space.load_failed", sp.loadErr, func() { s.ensureSpaceLoaded(true) })
				s.renderCommunityProfileCard("space-profile-card", "space-avatar", avURL, login, name, bio, tr("community.space.profile.no_bio"), pick(trust != "" && trust != "normal", func() { csBadge(trust).Style(st.AlignSelf(st.Center)) }, nil), func() {
					hWrapCenter(t.Space.Rel.Atomic, func() {
						csBtn(!sp.editingProfile, lbBSec, "space-profile-edit", "community.space.profile.edit", sp.profile == nil || sp.loading, s.lbN(func() { sp.editingProfile, sp.draftDisplayName, sp.draftBio, sp.profileErr = true, name, bio, "" }))
						csBtn(login != "", lbBGhost, "space-profile-public-view", "community.space.profile.public_view", false, func() { s.openPublicUserProfile(login, "space") })
						csBtn(true, lbBGhost, "space-profile-sign-out", "settings.community.sign_out", false, s.signOutCommunity, st.MarginEnd(-t.Space.Inset.ControlCompact))
					}).Style(lbNoShr, maxFill, st.MinWidth(0))
				}, func() {
					if sp.editingProfile {
						cardDivider()
						vStack(t.Space.Rel.Tight, func() {
							csErrNotice("community.space.profile.save_failed", sp.profileErr)
							nR, bR := lbRunes(sp.draftDisplayName), lbRunes(sp.draftBio)
							field := func(k, lK, phK string, val *string, runes, maxR int, multi bool) {
								lbl, ph, cnt := tr(lK), tr(phK), ui.Element{}
								vStack(t.Space.Rel.Atomic, func() {
									hRow(t.Space.Rel.Tight, func() {
										secondaryCaption(lbl).Style(st.FontWeight(600), st.Grow(1), lb1Line)
										cnt = captionNum(lbFmt("%d / %d", runes, maxR)).Style(lbNoShr, st.TextColor(pick(runes > maxR, design.StateScale(lbSDng).Fg, t.Color.FgSecondary)))
									})
									bindSignal(val, true)
									studioTextBox(val, design.TextBoxOptions{Multiline: multi, Placeholder: ph}).Key(k).Style(lbFill, styleIf(multi, st.MinHeight(72), st.MaxHeight(140))).Label(lbl).DescribedBy(cnt)
								})
							}
							field("space-profile-display-name", "community.space.profile.display_name", "community.space.profile.display_name_placeholder", &sp.draftDisplayName, nR, community.MaxProfileDisplayRunes, false)
							field("space-profile-bio", "community.space.profile.bio", "community.space.profile.bio_placeholder", &sp.draftBio, bR, community.MaxProfileBioRunes, true)
							csEditActions("space-profile", sp.savingProfile, !sp.savingProfile && nR <= community.MaxProfileDisplayRunes && bR <= community.MaxProfileBioRunes, s.lbN(func() { sp.editingProfile, sp.profileErr = false, "" }), func() {
								if sp.profile != nil && sp.ownerUserID == auth.UserID {
									sp.savingProfile, sp.profileErr = true, ""
									dn, db := sp.draftDisplayName, sp.draftBio
									s.runSpaceAction("community.space.toast.profile_saved", func(c context.Context, u string) (func(*spaceUIState), error) {
										prof, err := community.UpdateMyProfile(c, u, dn, db, nil)
										return func(cur *spaceUIState) { cur.profile, cur.editingProfile = prof, false }, err
									}, func(cur *spaceUIState, msg string) { cur.savingProfile, cur.profileErr = false, msg })
								}
							})
						}).Key("space-profile-editor").Style(lbMin0)
					}
				})
				s.pageUnderlineTabs(&sp.tab, trf("community.space.tab.submissions", "count", len(sp.submissions)), trf("community.space.tab.feedback", "count", len(sp.tickets)))
				design.TabPanel("space", sp.tab, t.Space.Rel.Section, pick(sp.loading && len(sp.submissions) == 0 && len(sp.tickets) == 0, func() { renderCommunityLoadingCard("space-loading", "community.space.loading", 3) }, pick(sp.tab == spaceTabFeedback, func() { s.renderSpaceFeedbackList(sp) }, func() { s.renderSpaceSubmissionsList(sp) })))
			})
		})
	}
}
func (s *viewState) renderSpaceConfirmDialogs() {
	if sp := &s.community.space; sp.confirmKind != spaceConfirmNone && sp.confirmID != 0 {
		kind, id, meta := sp.confirmKind, sp.confirmID, csConfirmTable[sp.confirmKind]
		title, clear := tr(meta.t), s.lbN(func() { sp.confirmKind, sp.confirmID = spaceConfirmNone, 0 })
		opts := design.AlertDialogOptions{DialogOptions: design.DialogOptions{Key: lbFmt("space-confirm-%d-%d", kind, id), Label: title}, Title: title, Message: tr(meta.d), ConfirmLabel: tr(meta.c), CancelLabel: tr("common.cancel")}
		studioAlertDialogStyledSig(ui.NewSignal(true), opts, true, s.lbN(func() {
			sp.confirmKind, sp.confirmID = spaceConfirmNone, 0
			s.runSpaceItemAction(kind == spaceConfirmDeleteFeedback, id, meta.toast, func(c context.Context, u string) error { return meta.rpc(c, u, id, nil) }, func(cur *spaceUIState) {
				if kind == spaceConfirmWithdrawSubmission {
					csUpdateFirst(cur.submissions, func(it csSub) bool { return it.ID == id }, func(it *csSub) { it.Status = "withdrawn" })
					cur.editSubID = pick(cur.editSubID == id, int64(0), cur.editSubID)
				} else if kind == spaceConfirmDeleteSubmission {
					cur.submissions = slices.DeleteFunc(cur.submissions, func(it csSub) bool { return it.ID == id })
				} else if i := lbIdx(cur.tickets, func(it csTick) bool { return it.ID == id }); i >= 0 {
					delete(cur.loadedAttachments, id)
					for _, att := range cur.tickets[i].Attachments {
						deleteSpaceAttachmentCacheKey(cur, att.Path)
					}
					cur.tickets = slices.Delete(cur.tickets, i, i+1)
				}
			})
		}), clear)
	}
}
func (s *viewState) renderSpaceSubmissionsList(sp *spaceUIState) {
	csErrNotice("community.space.action_failed", sp.subActionErr)
	if len(sp.submissions) == 0 {
		goLbl, onGo := tr("community.space.submissions.go_reports"), s.lbN(func() { s.navigateTo("reports", "") })
		communityEmptyCard(remixicon.FileText, tr("community.space.submissions.empty_title"), tr("community.space.submissions.empty_desc"), func() { outlineButton(goLbl).OnClick(onGo) })
		return
	}
	lb, t := s.ensureLeaderboardInited(), lbTok()
	rel, col, in, sz, fg := t.Space.Rel, t.Color, t.Space.Inset, st.FontSize(t.Type.ShellDetail), st.TextColor(t.Color.FgTertiary)
	ws, ks := [3]float32{96, 104, 72}, [3]string{"community.leaderboard.col.pass_rate", "community.leaderboard.col.speed", "community.leaderboard.col.memory"}
	renderDividedCardList("space-submissions-list", sp.submissions, func(_ int, sub csSub) {
		title, quant, _ := resolveModelMeta(lb.metaIdx, sub.ArtifactID, "", "", "")
		m := lbFmtMetrics(leaderboardRow{PassRate: sub.PassRate, Passed: sub.Passed, Total: sub.Total, SpeedTPS: sub.SpeedTPS, PeakMemBytes: sub.PeakMemBytes, PeakGPUMemBytes: sub.PeakGPUMemBytes, LatencyP50Ms: sub.LatencyP50Ms})
		k, editing, busy, r, note := lbFmt("my-sub-%d", sub.ID), sp.editSubID == sub.ID, sp.busySubID == sub.ID || sp.savingSubID == sub.ID, lbTrim(sub.RejectReason), lbTrim(sub.Note)
		vStack(rel.Tight, func() {
			toolbarRow(func() {
				lbCol(func() {
					visLbl := tr(pick(sub.Visibility == "anonymous", "reports.community.visibility_anonymous", "reports.community.visibility_public"))
					hWrap(rel.Atomic, func() {
						bodyTxt(title, col.FgPrimary, st.FontWeight(600), lb1Line)
						lbOpt(quant)
						csBadge(sub.Status)
						lbNeut(visLbl)
					})
					lbMuted1(lbFmt("%s/%s · %s · %s@%s · %s", sub.Engine, sub.Backend, resolveHardwareLabel(sub.HardwareLabel, sub.HardwareClass), sub.Suite, sub.BundleVersion, formatShortISODate(sub.CreatedAt))).Style(lbTnum, lbMin0).TruncateMiddle()
					osOps := osOpsBreakdownFromCategoryScores(sub.CategoryScores)
					emitIf(osOps.Any, func() { renderOSOpsInlineStrip(osOps, false) })
				}, st.Grow(1), st.MinWidth(220), st.Gap(rel.Atomic))
				hWrapCenter(rel.Tight, func() {
					for i, val := range m[:3] {
						lbl := tr(ks[i])
						lbCol(func() { lbT(lbl, sz, fg, lb1Line); lbMetricTxt(val) }, st.MinWidth(ws[i]), st.Align(st.End), st.Gap(rel.Atomic), lbNoShr)
					}
				}).Style(lbNoShr)
			})
			emitIf(sub.Status == "rejected" && r != "", func() { compactNotice(lbSWarn, trf("community.space.submissions.reject_reason", "reason", r)) })
			if editing {
				ek, saving, units := lbFmt("my-sub-edit-%d", sub.ID), sp.savingSubID == sub.ID, community.NoteUnits(sp.draftSubNote)
				tooLong, vl, vo := units > community.MaxNoteUnits, tr("community.space.submissions.visibility_label"), trNativeOpts(false, "public", "reports.community.visibility_public", "anonymous", "reports.community.visibility_anonymous")
				sunkenColumn(in.NestedY, in.NestedX, rel.Tight, func() {
					toolbarRow(func() { secondaryCaption(vl); segmentedControl(vl, &sp.draftSubVis, vo).Key(ek + "-vis") })
					hRow(rel.Tight, func() {
						bindSignal(&sp.draftSubNote, true)
						studioTextBox(&sp.draftSubNote, design.TextBoxOptions{Placeholder: tr("reports.community.note_placeholder")}).Key(ek+"-note").Style(st.Grow(1), lbMin0).Label(tr("reports.community.note_label"))
						captionNum(lbFmt("%d / %d", units, community.MaxNoteUnits)).Style(lb1Line, st.TextColor(pick(tooLong, design.StateScale(lbSDng).Fg, col.FgTertiary)))
					})
					csEditActions(ek, saving, !saving && !tooLong, s.lbN(func() { sp.editSubID = 0 }), func() {
						if auth := s.ensureCommunityAuthLoaded(); auth.Authenticated && sp.editSubID != 0 && sp.savingSubID == 0 && sp.ownerUserID == auth.UserID {
							id, vis, dn := sp.editSubID, sp.draftSubVis, sp.draftSubNote
							sp.savingSubID, sp.subActionErr = id, ""
							s.runSpaceAction("community.space.toast.submission_updated", func(c context.Context, u string) (func(*spaceUIState), error) {
								upd, err := community.UpdateMySubmission(c, u, id, vis, dn, nil)
								return func(cur *spaceUIState) {
									cur.editSubID = 0
									if upd != nil {
										csUpdateFirst(cur.submissions, func(x csSub) bool { return x.ID == id }, func(x *csSub) {
											x.Visibility, x.Note, x.NoteUpdatedAt, x.Status = upd.Visibility, upd.Note, upd.NoteUpdatedAt, cmp.Or(upd.Status, x.Status)
										})
									}
								}, err
							}, func(cur *spaceUIState, msg string) { cur.savingSubID, cur.subActionErr = 0, msg })
						}
					})
				}).Key(ek)
			} else {
				nk, vis := k+"-note", pick(sub.Visibility == "anonymous", "anonymous", "public")
				emitIf(note != "", func() { lbCol(func() { secondaryCaption(note) }, fillMin0, st.Padding(in.ControlY, 0)).Key(nk) })
				hWrap(rel.Atomic, func() {
					ask := func(c spaceConfirmAction) func() { return s.lbN(func() { sp.confirmKind, sp.confirmID = c, sub.ID }) }
					onEdit := s.lbN(func() { sp.editSubID, sp.draftSubVis, sp.draftSubNote, sp.subActionErr = sub.ID, vis, sub.Note, "" })
					csBtn(sub.Status != "withdrawn", lbBSec, k+"-edit", "community.space.submissions.edit", busy, onEdit)
					csBtn(sub.Status == "pending" || sub.Status == "approved", lbBGhost, k+"-withdraw", "community.space.submissions.withdraw", busy, ask(spaceConfirmWithdrawSubmission), st.MarginEnd(-in.ControlCompact))
					csBtn(sub.Status == "withdrawn", lbBDng, k+"-delete", "community.space.submissions.delete", busy, ask(spaceConfirmDeleteSubmission))
				}).Style(st.Justify(st.End))
			}
		}).Key(k).Style(lbMin0, st.Padding(t.Card.PaddingY, t.Card.PaddingX), st.Background(pick(editing, col.AccentSelection, st.Transparent)))
	})
}
func (s *viewState) renderSpaceFeedbackList(sp *spaceUIState) {
	c, t, newLbl, onNew := ui.Current(), lbTok(), tr("community.space.feedback.new"), s.lbN(s.openFeedbackDialogGeneral)
	rel, col, w6, cls, tK := t.Space.Rel, t.Color, st.FontWeight(600), community.CloseMyFeedbackTicket, "community.space.toast.feedback_closed"
	hRow(rel.Tight, func() {
		lbMuted1(trf("community.space.feedback.count", "count", len(sp.tickets))).Style(lbTnum, st.Grow(1), lbMin0)
		emitIf(len(sp.tickets) > 0, func() {
			leadingIconButton(lbBSec, remixicon.MessageSquare, newLbl).Key("space-feedback-new").OnClick(onNew)
		})
	}).Key("space-feedback-toolbar")
	csErrNotice("community.space.action_failed", sp.ticketActionErr)
	if len(sp.tickets) == 0 {
		communityEmptyCard(remixicon.MessageSquare, tr("community.space.feedback.empty_title"), tr("community.space.feedback.empty_desc"), func() { primaryButton(newLbl).OnClick(onNew) })
		return
	}
	renderDividedCardList("space-feedback-list", sp.tickets, func(idx int, tk csTick) {
		k, busy := lbFmt("my-fb-%d", tk.ID), sp.busyTicketID == tk.ID
		vStack(rel.Tight, func() {
			catLbl := tr(cmp.Or(fbCategoryKeys[tk.Category], "feedback.category.other"))
			hWrap(rel.Atomic, func() {
				mutedNum(lbFmt("#%d", tk.ID)).Style(lb1Line)
				bodyTxt(tk.Title, col.FgPrimary, w6, st.Grow(1), st.MinWidth(160))
				lbNeut(catLbl)
				csBadge(tk.Status)
			})
			meta, desc := joinNonEmptyParts(tk.Source, pick(tk.AppVersion != "", "v"+strings.TrimPrefix(tk.AppVersion, "v"), ""), tk.OSPlatform, tk.HardwareLabel, tk.ErrorCode, pick(tk.CreatedAt != "", formatShortISODate(tk.CreatedAt), "")), lbTrim(tk.Description)
			emitIf(meta != "", func() { mutedNum(meta).Style(lbMin0) })
			emitIf(desc != "", func() { lbPre(desc, t.Type.Caption, col.FgSecondary) })
			if len(tk.Attachments) > 0 {
				showA, aK := idx < spaceAttachmentAutoLoadTicketLimit || (sp.highlightTicketID != 0 && sp.highlightTicketID == tk.ID) || sp.loadedAttachments[tk.ID], k+"-attachments-load"
				aLbl, onA := pick(len(tk.Attachments) == 1, tr("community.space.feedback.show_attachment_one"), trf("community.space.feedback.show_attachments", "count", len(tk.Attachments))), s.lbN(func() { markSpaceTicketAttachmentsLoaded(sp, tk.ID) })
				lbDo(showA, func() { s.renderSpaceFeedbackAttachments(k, tk.Attachments) }, func() { inlineButton(lbBSec, aLbl).Key(aK).Style(st.AlignSelf(st.Start)).OnClick(onA) })
			}
			if reply := lbTrim(tk.AdminReply); reply != "" {
				rm, rT := joinNonEmptyParts(pick(tk.AdminRepliedBy != "", "@"+tk.AdminRepliedBy, ""), pick(tk.AdminRepliedAt != "", formatShortISODate(tk.AdminRepliedAt), "")), tr("community.space.feedback.admin_reply")
				lbCol(func() {
					hCenter(rel.Atomic, func() {
						capTxt(rT, col.FgPrimary, w6, lb1Line)
						emitIf(rm != "", func() { lbMuted1(rm).Style(lbTnum) })
					})
					lbPre(reply, t.Type.Caption, col.FgPrimary)
				}, fillMin0, st.Gap(rel.Atomic), st.Padding(t.Space.Inset.NestedY, 0)).Key(k + "-admin-reply")
			}
			if trimmed, exp := bytes.TrimSpace(tk.Diagnostics), sp.expandedDiag[tk.ID]; len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte("{}")) {
				ghostButton(tr(pick(exp, "community.space.feedback.hide_diag", "community.space.feedback.show_diag"))).Key(k + "-diag-toggle").Style(st.AlignSelf(st.Start)).OnClick(s.lbN(func() { setMap(&sp.expandedDiag, tk.ID, !exp) }))
				if exp {
					var out bytes.Buffer
					emitIf(json.Indent(&out, trimmed, "", "  ") == nil, func() { trimmed = out.Bytes() })
					diagnosticLogBlock(k+"-diag-body", "", string(trimmed), false)
				}
			}
			hWrap(rel.Tight, func() {
				if lbTrim(tk.GitHubIssueURL) != "" {
					lbl := tr("community.space.feedback.github_issue") + pick(lbPtr(tk.GitHubIssueNumber) > 0, lbFmt(" #%d", lbPtr(tk.GitHubIssueNumber)), "")
					trailingIconButton(lbBGhost, lbl, remixicon.ExternalLink).Key(k + "-github-issue").OnClick(func() { c.OpenURLThen(tk.GitHubIssueURL, nil) })
				}
				ui.Spacer()
				rpc, match, setC := func(x context.Context, u string) error { return cls(x, u, tk.ID, nil) }, func(x csTick) bool { return x.ID == tk.ID }, func(x *csTick) { x.Status = "closed" }
				csBtn(tk.Status != "closed", lbBGhost, k+"-close", "community.space.feedback.close", busy, func() {
					s.runSpaceItemAction(true, tk.ID, tK, rpc, func(cur *spaceUIState) { csUpdateFirst(cur.tickets, match, setC) })
				})
				csBtn(true, lbBDng, k+"-delete", "community.space.feedback.delete", busy, s.lbN(func() { sp.confirmKind, sp.confirmID = spaceConfirmDeleteFeedback, tk.ID }))
			})
		}).Key(k).Style(lbMin0, st.Padding(t.Card.PaddingY, t.Card.PaddingX), st.Background(pick(sp.highlightTicketID != 0 && sp.highlightTicketID == tk.ID, col.AccentSelection, st.Transparent)))
	})
}
