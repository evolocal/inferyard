package pages

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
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

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/analysis"
	"inferyard/internal/catalog"
	"inferyard/internal/community"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func init() { community.SetCallbackTranslator(l10n.T) }

const (
	authDiskCheckInterval                 = 250 * time.Millisecond
	spaceTabSubmissions, spaceTabFeedback = 0, 1
)

type spaceConfirmAction int

const (
	spaceConfirmNone spaceConfirmAction = iota
	spaceConfirmWithdrawSubmission
	spaceConfirmDeleteSubmission
	spaceConfirmDeleteFeedback
)

type (
	avatarSlot struct {
		url     string
		bmp     *ui.Bitmap
		loading bool
	}
	communityUIState struct {
		authLoaded, signingIn, aggregatesLoaded, aggregatesFetched, aggregatesFetching bool
		authStamp, authCheckedPath, authCheckedURL                                     string
		authCheckedAt                                                                  time.Time
		authCheckedRev                                                                 uint64
		authStatus                                                                     community.AuthStatus
		avatar                                                                         avatarSlot
		aggregates                                                                     []community.AggregateEntry
		shares                                                                         map[shareKey]*shareState
		leaderboard                                                                    leaderboardUIState
		space                                                                          spaceUIState
		publicUser                                                                     publicUserUIState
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
	}
	spaceUIState struct {
		epoch, loadGen, attachmentUseSeq                                              uint64
		tab, attachmentInFlight                                                       int
		loading, editingProfile, savingProfile                                        bool
		ownerUserID, loadedForUserID, loadErr, profileErr, draftDisplayName, draftBio string
		draftSubVis, draftSubNote, subActionErr, ticketActionErr                      string
		highlightTicketID, editSubID, savingSubID, busySubID, busyTicketID, confirmID int64
		confirmKind                                                                   spaceConfirmAction
		profile                                                                       *community.UserProfile
		submissions                                                                   []community.MySubmission
		tickets                                                                       []community.MyFeedbackTicket
		expandedDiag, loadedAttachments                                               map[int64]bool
		loadedAttachmentsOrder                                                        []int64
		attachmentCache                                                               map[string]*spaceAttachmentCacheEntry
		attachmentCacheOrder, attachmentQueue                                         []string
	}
)

func (s *viewState) bgCtx() context.Context {
	if s != nil && s.ctx != nil {
		return s.ctx
	}
	return context.Background()
}

// --- Community Auth, Account Bar, Settings & Aggregates ---

var communityAuthDiskRev atomic.Uint64

func invalidateCommunityAuthDiskCache() { communityAuthDiskRev.Add(1) }
func currentAuthDiskStampFor(path, supaURL string) string {
	if info, err := os.Stat(path); err == nil {
		return fmt.Sprintf("%s|%s|%d|%d", supaURL, path, info.Size(), info.ModTime().UnixNano())
	}
	return supaURL + "|missing"
}
func (s *viewState) recordCommunityAuthStatus(status community.AuthStatus) {
	c, path, supaURL := &s.community, community.AuthCredentialsPath(), community.SupabaseURL()
	c.authStatus, c.authStamp, c.authLoaded = status, currentAuthDiskStampFor(path, supaURL), true
	c.authCheckedAt, c.authCheckedPath, c.authCheckedURL, c.authCheckedRev = time.Now(), path, supaURL, communityAuthDiskRev.Load()
}
func (s *viewState) resetCommunityAccountState(resetFeedback bool) {
	s.community.avatar = avatarSlot{}
	s.resetSpaceState()
	if resetFeedback {
		s.resetFeedbackForAuthChange()
	}
}
func (s *viewState) ensureCommunityAuthLoaded() community.AuthStatus {
	c, path, supaURL, rev := &s.community, community.AuthCredentialsPath(), community.SupabaseURL(), communityAuthDiskRev.Load()
	if c.authLoaded && path == c.authCheckedPath && supaURL == c.authCheckedURL && rev == c.authCheckedRev && time.Since(c.authCheckedAt) < authDiskCheckInterval {
		return c.authStatus
	}
	stamp := currentAuthDiskStampFor(path, supaURL)
	c.authCheckedAt, c.authCheckedPath, c.authCheckedURL, c.authCheckedRev = time.Now(), path, supaURL, rev
	if !c.authLoaded || c.authStamp != stamp {
		prevAuth, nextAuth := c.authStatus, community.CurrentStatus()
		c.authStatus, c.authStamp, c.authLoaded = nextAuth, stamp, true
		if !nextAuth.Authenticated || (prevAuth.Authenticated && prevAuth.UserID != nextAuth.UserID) {
			s.resetCommunityAccountState(prevAuth.UserID != "")
		} else if prevAuth.UserID != "" && prevAuth.UserID != nextAuth.UserID {
			s.resetFeedbackForAuthChange()
		}
	}
	return c.authStatus
}

func (s *viewState) startCommunityGitHubSignIn() {
	if s.community.signingIn {
		return
	}
	pending, err := community.StartGitHubLogin()
	if err != nil {
		s.enqueueErrorToast(trf("settings.community.toast.auth_failed", "error", err.Error()))
		s.notify()
		return
	}
	s.community.signingIn = true
	s.notify()
	loginCtx, cancel := context.WithTimeout(s.bgCtx(), 3*time.Minute)
	authFailedMsg, signedInTmpl := tr("settings.community.toast.auth_failed"), tr("settings.community.toast.signed_in")
	var browserFailed atomic.Bool
	ui.Current().OpenURLThen(pending.AuthURL, func(openErr error) {
		if openErr != nil {
			browserFailed.Store(true)
			cancel()
			pending.Close()
			s.updateViewIfActive(func() {
				s.community.signingIn = false
				s.enqueueErrorToast(strings.ReplaceAll(authFailedMsg, "{error}", openErr.Error()))
			})
		}
	})
	goAsync(s, func(context.Context) (community.AuthStatus, error) {
		defer cancel()
		return pending.Wait(loginCtx, nil)
	}, func(status community.AuthStatus, waitErr error) {
		if browserFailed.Load() {
			return
		}
		s.community.signingIn = false
		if waitErr != nil {
			s.enqueueErrorToast(strings.ReplaceAll(authFailedMsg, "{error}", waitErr.Error()))
			return
		}
		prevUID := s.community.authStatus.UserID
		s.recordCommunityAuthStatus(status)
		if prevUID != status.UserID {
			s.resetCommunityAccountState(prevUID != "")
		}
		s.enqueueStatusToast(strings.ReplaceAll(signedInTmpl, "{login}", status.GitHubLogin))
	})
}

func (s *viewState) signOutCommunity() {
	_ = community.Logout()
	s.recordCommunityAuthStatus(community.CurrentStatus())
	s.resetCommunityAccountState(true)
	s.enqueueStatusToast(tr("settings.community.toast.signed_out"))
	s.notify()
}

func (s *viewState) settingsCommunitySection() {
	status, t := s.ensureCommunityAuthLoaded(), design.TokensOf()
	ui.Column().Key("settings-community-section").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
		groupedSection(tr("settings.group.community"), nil, func() {
			cardSettingRow(tr("settings.community.row_title"), pick(status.Authenticated, trf("settings.community.signed_in_desc", "login", status.GitHubLogin), tr("settings.community.signed_out_desc")), func() {
				hWrapCenter(t.Space.Rel.Tight, func() {
					if !status.Authenticated {
						primaryActionButton(tr("settings.community.sign_in"), s.community.signingIn).Disabled(s.community.signingIn).OnClick(guardClick(s.community.signingIn, s.startCommunityGitHubSignIn))
						return
					}
					inlineButton(design.ButtonSecondary, tr("settings.community.open_workspace")).OnClick(func() { s.openMySpace(spaceTabSubmissions, 0); s.notify() })
					inlineButton(design.ButtonGhost, tr("settings.community.sign_out")).OnClick(s.signOutCommunity)
				})
			})
		})
	})
}

func (s *viewState) ensureCommunityAggregatesLoaded() []community.AggregateEntry {
	c := &s.community
	if !c.aggregatesLoaded {
		c.aggregates, c.aggregatesLoaded = community.LoadCachedAggregates(), true
	}
	if c.aggregatesFetched || s.communityNetworkDisabled() {
		return c.aggregates
	}
	c.aggregatesFetched, c.aggregatesFetching = true, true
	goAsync(s, func(ctx context.Context) ([]community.AggregateEntry, error) {
		return community.FetchAggregates(ctx, nil)
	}, func(entries []community.AggregateEntry, err error) {
		c.aggregatesFetching = false
		if err == nil {
			c.aggregates, c.aggregatesLoaded = entries, true
		}
	})
	return c.aggregates
}

func (s *viewState) ensureAvatar(slot *avatarSlot, avatarURL string) *ui.Bitmap {
	trimmed := strings.TrimSpace(avatarURL)
	if trimmed == "" || slot.url == trimmed {
		if trimmed == "" {
			*slot = avatarSlot{}
		}
		return slot.bmp
	}
	slot.url, slot.bmp = trimmed, nil
	cachePath := ""
	if dir := catalog.CacheDir(); dir != "" {
		sum := sha256.Sum256([]byte(trimmed))
		cachePath = filepath.Join(dir, "avatars", hex.EncodeToString(sum[:16])+".img")
		if cached, err := os.ReadFile(cachePath); err == nil {
			if bmp, err := ui.DecodeBitmap(cached); err == nil && bmp != nil {
				slot.bmp, slot.loading = bmp, false
				return bmp
			}
		}
	}
	if s.win == nil && !strings.HasPrefix(trimmed, "http://127.0.0.1:") {
		return nil
	}
	slot.loading = true
	goAsync(s, func(ctx context.Context) (*ui.Bitmap, error) {
		u := trimmed + pick(!strings.Contains(trimmed, "s=") && strings.Contains(trimmed, "avatars.githubusercontent.com"), pick(strings.Contains(trimmed, "?"), "&s=96", "?s=96"), "")
		if req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil); err == nil {
			req.Header.Set("User-Agent", "InferYard-Studio/1")
			if resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req); err == nil {
				defer func() { _ = resp.Body.Close() }()
				if resp.StatusCode == http.StatusOK {
					if raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20)); err == nil {
						if bmp, err := ui.DecodeBitmap(raw); err == nil && bmp != nil {
							if cachePath != "" {
								_ = os.MkdirAll(filepath.Dir(cachePath), 0o755)
								_ = os.WriteFile(cachePath, raw, 0o644)
							}
							return bmp, nil
						}
					}
				}
			}
		}
		return nil, nil
	}, func(bmp *ui.Bitmap, _ error) {
		if slot.url == trimmed {
			slot.loading, slot.bmp = false, bmp
		}
	})
	return nil
}

func renderAvatarCircle(key string, bmp *ui.Bitmap, login string, size, fontSize float32) {
	t := design.TokensOf()
	if bmp != nil {
		ui.Box().Key(key+"-img").Style(style.Width(size), style.Height(size), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) { p.Clip(r, r.W/2, func() { p.Image(bmp, r, ui.Cover) }) })
		return
	}
	initial := "U"
	for _, r := range strings.TrimSpace(login) {
		initial = strings.ToUpper(string(r))
		break
	}
	ui.Box().Key(key+"-fallback").Style(style.Width(size), style.Height(size), style.Radius(t.Radius.Full), style.Background(t.Color.AccentSelection), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		ui.Text(initial).Style(style.FontSize(fontSize), style.FontWeight(700), style.TextColor(t.Color.Accent), style.SingleLine(true))
	})
}
func (s *viewState) renderLargeAvatar(key, avatarURL, login string, size float32) {
	slot := pick(avatarURL == s.community.avatar.url || avatarURL == s.community.authStatus.AvatarURL, &s.community.avatar, &s.community.publicUser.avatar)
	renderAvatarCircle(key, s.ensureAvatar(slot, avatarURL), login, size, design.TokensOf().Type.CardTitle)
}

func (s *viewState) sidebarAccountBar() {
	t, status := design.TokensOf(), s.ensureCommunityAuthLoaded()
	hoverBg := func(el ui.Element) {
		applyHoverPressBg(el, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
	}
	minH := float32(math.Ceil(float64(max(max(float32(26), max(float32(24), singleLineTextHeight(t.Type.Caption)+1+singleLineTextHeight(t.Type.ShellDetail))+t.Space.Rel.Atomic*2), max(float32(16), singleLineTextHeight(t.Type.Body))+t.Space.Rel.Tight*2) + t.Space.Rel.Atomic*2)))
	ui.Box().Key("sidebar-account-wrap").Style(style.Width(style.Fill), style.MinHeight(minH), style.Justify(style.Center), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY)).Children(func() {
		if !status.Authenticated {
			lbl, fg := tr(pick(s.community.signingIn, "shell.account.signing_in", "shell.account.sign_in")), t.Color.FgSecondary
			btn := ui.Row().Key("sidebar-account-sign-in").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control)).Role(ui.RoleButton).Focusable().Label(lbl)
			if !s.community.signingIn {
				hoverBg(btn)
				fg = hoverPressColor(btn, t.Color.FgSecondary, t.Color.FgPrimary, t.Color.FgPrimary, false)
				btn.OnClick(s.startCommunityGitHubSignIn)
			}
			btn.Children(func() {
				sidebarIconSlot(func() {
					design.Icon(remixicon.Globe).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
				})
				ui.Text(lbl).Style(style.FontSize(t.Type.Body), style.TextColor(fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			})
			return
		}
		handle, wsHint, active, outLbl := "@"+status.GitHubLogin, tr("shell.account.workspace_hint"), canonicalPageID(s.selected) == "space", tr("shell.account.sign_out")
		hRow(t.Space.Rel.Atomic, func() {
			btn := ui.Row().Key("sidebar-account-profile").Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control)).Role(ui.RoleButton).Focusable().AccessSelected(active).Label(handle + " · " + wsHint)
			if active {
				btn.Style(style.Background(t.Color.AccentSelection))
			} else {
				hoverBg(btn)
			}
			btn.OnClick(func() { s.openMySpace(spaceTabSubmissions, 0); s.notify() }).Children(func() {
				renderAvatarCircle("account-avatar", s.ensureAvatar(&s.community.avatar, status.AvatarURL), status.GitHubLogin, 24, t.Type.ShellDetail)
				vGrow(t.Space.Rel.Atomic, func() {
					ui.Text(handle).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true))
					ui.Text(wsHint).Style(style.FontSize(t.Type.ShellDetail), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true))
				})
			})
			design.Tooltip(btn, wsHint)
			outBtn := ui.Box().Key("sidebar-account-sign-out").Style(style.Width(26), style.Height(26), style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Role(ui.RoleButton).Focusable().Label(outLbl)
			hoverBg(outBtn)
			outFg := hoverPressColor(outBtn, t.Color.FgTertiary, t.Color.FgPrimary, t.Color.FgPrimary, false)
			outBtn.OnClick(s.signOutCommunity).Children(func() {
				design.Icon(remixicon.Unlink).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(outFg)).Role(ui.RoleNone)
			})
			design.Tooltip(outBtn, outLbl)
		}).Key("sidebar-account-signed-in")
	})
}

func (s *viewState) renderDrawerCommunityBenchmarks(artifactID, preferredHW string) {
	matched, t := community.AggregatesForArtifact(s.ensureCommunityAggregatesLoaded(), artifactID, preferredHW), design.TokensOf()
	minBodyH := max(float32(52), captionLineHeight()*2+t.Space.Rel.Atomic*2+5)
	vStack(t.Space.Rel.Atomic, func() {
		hRow(t.Space.Rel.Tight, func() {
			heading(tr("models.catalog.community.heading"), 3)
			ui.Spacer()
			inlineButton(design.ButtonGhost, tr("models.catalog.community.open_board")).OnClick(func() {
				s.modelCatalog.drawerOpen = false
				if s.downloadsUI != nil {
					s.downloadsUI.modelDrawerOpen = false
				}
				s.openLeaderboardForArtifact(artifactID)
				s.notify()
			})
		})
		vStack(t.Space.Rel.Atomic, func() {
			if len(matched) == 0 {
				sunkenColumn(t.Space.Inset.ControlY, t.Space.Inset.NestedY, 0, func() {
					if s.community.aggregatesFetching {
						design.Skeleton(design.SkeletonOptions{Lines: 2, Label: tr("common.loading.detail_content")})
					} else {
						tertiaryCaption(tr("models.catalog.community.empty"))
					}
				}).Key(pick(s.community.aggregatesFetching, "catalog-drawer-community-loading", "catalog-drawer-community-empty")).Style(style.MinHeight(minBodyH), style.Justify(style.Center))
				return
			}
			cardInsetWell(ui.Column().Key("catalog-drawer-community-well").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0))).Children(func() {
				for i, row := range matched[:min(len(matched), 4)] {
					if i > 0 {
						cardDivider()
					}
					metric := formatLeaderboardSpeed(leaderboardRow{SpeedTPS: row.MedianTPS})
					if row.MedianPassRate != nil {
						metric += fmt.Sprintf(" · %.1f%%", *row.MedianPassRate*100)
					}
					vStack(t.Space.Rel.Atomic, func() {
						hWrap(t.Space.Rel.Atomic, func() {
							ui.Text(row.HardwareClass).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
							smBadge(row.Engine+"/"+row.Backend, design.StateNeutral, badgeSoft)
							ui.Spacer()
							ui.Text(metric).Style(style.FontSize(t.Type.ShellDetail), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
						})
						tertiaryCaption(fmt.Sprintf("%s@%s · %s", row.Suite, row.BundleVersion, trf("models.catalog.community.samples", "samples", row.SampleCount, "contributors", row.ContributorCount))).Style(style.SingleLine(true))
					}).Key(fmt.Sprintf("comm-agg-%s-%s-%s-%s", row.ArtifactID, row.HardwareClass, row.Engine, row.ReasoningMode)).Style(style.MinWidth(0), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX))
				}
			})
		}).Key("catalog-drawer-community-body").Style(style.MinWidth(0), style.MinHeight(minBodyH), sizeHeightTransition())
	}).Key("catalog-drawer-community").Style(style.MinWidth(0), sizeHeightTransition())
}

// --- Community Submission Builder & Sharing ---

func (s *viewState) resolveShareDigest(dir, runID string) string {
	if strings.TrimSpace(dir) == "" {
		return ""
	}
	if s.service != nil {
		hash, _ := s.service.ResolveRunShareDigest(s.ctx, dir, runID)
		return hash
	}
	hash, _ := community.ResolveRunShareDigest(s.ctx, nil, dir, runID)
	return hash
}
func (s *viewState) renderReportCommunityShare(_ ui.Element, ref string, run *core.ReportRun) {
	s.renderCommunityShare(pageWindowState(struct {
		ref string
		run *core.ReportRun
	}{ref, run}, func() shareSource {
		dir := s.resolveLocalRunDirForReport(ref, *run)
		hash := s.resolveShareDigest(dir, run.Source.RunID)
		src := shareSource{dir: dir, runID: run.Source.RunID, manifest: hash, reportRun: run, service: s.service}
		if hash != "" && community.SharesSVG(run.Facets.BundleLabel) {
			outputs := make([]analysis.SVGRequestOutput, len(run.SVGOutputs))
			for i, it := range run.SVGOutputs {
				outputs[i] = analysis.SVGRequestOutput{CaseID: it.CaseID, Status: it.Status, SVG: it.SVG, Bytes: int(it.Bytes)}
			}
			src.svg, src.svgCount = true, community.ShareableSVGCount(run.Facets.BundleLabel, outputs)
		}
		return src
	}))
}
func (s *viewState) renderRunCommunityShare(_ ui.Element, run core.RunSummary) {
	if s.remoteView() || !run.Sealed || run.Path == "" || (run.Status != "complete" && run.Status != "completed") || emptyText(run.StopReason) == "diagnostic_run_not_formal" {
		return
	}
	s.renderCommunityShare(pageWindowState("share-"+run.Path, func() shareSource {
		return shareSource{dir: run.Path, runID: run.RunId, manifest: s.resolveShareDigest(run.Path, run.RunId), service: s.service, svg: community.SharesSVG(emptyText(run.Bundle))}
	}))
}
func (src *shareSource) project(visibility, note string) (community.SubmissionPayload, error) {
	if src.reportRun != nil {
		return buildSubmissionFromReportRunWithService(src.service, src.dir, *src.reportRun, visibility, note)
	}
	opts := community.ProjectOptions{Visibility: visibility, Note: note, RunID: src.runID}
	if src.service != nil {
		return src.service.ProjectRunForCommunity(context.Background(), src.dir, src.runID, opts)
	}
	return community.ProjectRunDir(src.dir, opts)
}
func (s *viewState) submitCommunityShare(src *shareSource, key shareKey, share *shareState) {
	if share.busy || share.result.Outcome != "" || key.userID == "" || community.NoteUnits(share.note) > community.MaxNoteUnits {
		return
	}
	share.busy, share.problem, share.authStamp = true, "", s.community.authStamp
	s.notify()
	vis, note, ctx := share.visibility, share.note, s.bgCtx()
	go func() {
		res, problem := src.submit(ctx, key, vis, note)
		s.updateViewIfActive(func() {
			share.busy, share.problem = false, problem
			if problem == "" {
				share.result, share.note, share.noteOpen = res, "", false
				s.invalidateSpaceCache(key.userID)
			}
		})
	}()
}

var shareCodeProblems = map[string]string{
	"unsupported_suite_or_bundle_version": "reports.community.error_suite", "unsupported_scorer_version": "reports.community.error_suite",
	"payload_too_large": "reports.community.error_size", "rate_limit_exceeded": "reports.community.error_limit",
	"already_withdrawn": "reports.community.error_withdrawn", "account_blocked": "reports.community.error_account",
	"profile_unavailable": "reports.community.error_account", "invalid_or_expired_token": "reports.community.error_auth",
	"github_identity_required": "reports.community.error_auth",
}

func (src *shareSource) submit(ctx context.Context, key shareKey, visibility, note string) (community.SubmitResult, string) {
	payload, err := src.project(visibility, note)
	if err != nil {
		return community.SubmitResult{}, pick(strings.HasPrefix(err.Error(), "unsupported_suite_or_bundle_version"), "reports.community.error_suite", "reports.community.error_evidence")
	}
	if payload.SourceManifestSHA256 != key.manifest || (len(payload.SVGOutputs) > 0 && !src.svg) {
		return community.SubmitResult{}, "reports.community.error_changed"
	}
	if key.project != community.SupabaseURL() {
		return community.SubmitResult{}, "reports.community.error_auth"
	}
	res, err := community.SubmitPayloadForUser(ctx, key.userID, payload, nil)
	if err == nil {
		return res, ""
	}
	if mapped := shareCodeProblems[res.Error]; mapped != "" {
		return community.SubmitResult{}, mapped
	}
	switch msg := err.Error(); {
	case errors.Is(err, community.ErrInvalidSubmissionResponse):
		return community.SubmitResult{}, "reports.community.error_response"
	case strings.HasPrefix(msg, "token_refresh_failed"), msg == "not_authenticated", msg == "account_changed_reconfirm", msg == "invalid_refresh_response":
		return community.SubmitResult{}, "reports.community.error_auth"
	case strings.HasPrefix(msg, "submit_failed (4"):
		return community.SubmitResult{}, "reports.community.error_rejected"
	default:
		return community.SubmitResult{}, "reports.community.error_network"
	}
}

// --- My Space State & Async Actions ---

func (s *viewState) spaceScrollKey() string {
	return pick(s.isViewingPublicUserFrom("space"), "space/user", pick(s.community.space.tab == spaceTabFeedback, "space/feedback", "space/submissions"))
}
func (s *viewState) resetSpaceState() {
	s.community.space = spaceUIState{epoch: s.community.space.epoch + 1}
	if s.imageLightbox.open && !s.imageLightbox.fromDraft {
		s.closeImageLightbox()
	}
}
func (s *viewState) invalidateSpaceCache(userID string) {
	if sp := &s.community.space; userID == "" || sp.ownerUserID == "" || sp.ownerUserID == userID {
		sp.loadedForUserID, sp.loading, sp.loadGen = "", false, sp.loadGen+1
	}
}
func (s *viewState) spaceStateMatches(uid string, epoch uint64) bool {
	auth := s.ensureCommunityAuthLoaded()
	return auth.Authenticated && auth.UserID == uid && s.community.space.epoch == epoch
}
func (s *viewState) openMySpace(tab int, highlightTicketID int64) {
	s.enterCommunityPage("space", func() {
		s.ensureCommunityAuthLoaded()
		s.community.space.tab, s.community.space.highlightTicketID = pick(tab == spaceTabFeedback, spaceTabFeedback, spaceTabSubmissions), highlightTicketID
		s.ensureSpaceLoaded(highlightTicketID > 0)
	})
}

func (s *viewState) ensureSpaceLoaded(force bool) {
	auth, sp := s.ensureCommunityAuthLoaded(), &s.community.space
	if !auth.Authenticated {
		if sp.ownerUserID != "" || sp.loadedForUserID != "" || sp.loading {
			hadOwner := sp.ownerUserID != ""
			s.resetSpaceState()
			if hadOwner {
				s.resetFeedbackForAuthChange()
			}
		}
		return
	}
	if sp.ownerUserID != "" && sp.ownerUserID != auth.UserID {
		tab, hl := sp.tab, sp.highlightTicketID
		s.resetSpaceState()
		s.resetFeedbackForAuthChange()
		sp = &s.community.space
		sp.tab, sp.highlightTicketID = tab, hl
	}
	if (sp.loading && sp.ownerUserID == auth.UserID) || (sp.loadedForUserID == auth.UserID && !force) {
		return
	}
	sp.ownerUserID = auth.UserID
	if s.communityNetworkDisabled() {
		sp.loadedForUserID = auth.UserID
		return
	}
	sp.loadGen, sp.loading, sp.loadErr = sp.loadGen+1, true, ""
	loadGen, uid, epoch, ctx := sp.loadGen, auth.UserID, sp.epoch, s.bgCtx()
	go func() {
		var prof *community.UserProfile
		var subs []community.MySubmission
		var tickets []community.MyFeedbackTicket
		var pErr, sErr, tErr error
		runParallel(func() { prof, pErr = community.EnsureAndFetchMyProfile(ctx, uid, nil) }, func() { subs, sErr = community.FetchMySubmissions(ctx, uid, nil) }, func() { tickets, tErr = community.FetchMyFeedbackTickets(ctx, uid, nil) })
		s.updateViewIfActive(func() {
			if !s.spaceStateMatches(uid, epoch) || s.community.space.loadGen != loadGen {
				return
			}
			cur := &s.community.space
			cur.loading, cur.loadedForUserID, cur.loadErr = false, uid, ""
			if pErr == nil && prof != nil {
				cur.profile = prof
			}
			if sErr == nil {
				cur.submissions = subs
			}
			if tErr == nil {
				cur.tickets = tickets
			}
			if firstErr := cmp.Or(pErr, sErr, tErr); firstErr != nil {
				cur.loadErr = firstErr.Error()
				if errors.Is(firstErr, community.ErrNotAuthenticated) || errors.Is(firstErr, community.ErrAccountChanged) {
					s.community.authLoaded = false
					s.resetSpaceState()
					s.resetFeedbackForAuthChange()
				}
			}
		})
	}()
}

func (s *viewState) runSpaceAction(toastKey string, work func(context.Context, string) (func(*spaceUIState), error), finish func(*spaceUIState, string)) {
	auth, sp := s.ensureCommunityAuthLoaded(), &s.community.space
	if !auth.Authenticated || sp.ownerUserID != auth.UserID {
		return
	}
	uid, epoch, okMsg := auth.UserID, sp.epoch, tr(toastKey)
	goAsync(s, func(ctx context.Context) (func(*spaceUIState), error) { return work(ctx, uid) }, func(apply func(*spaceUIState), err error) {
		if !s.spaceStateMatches(uid, epoch) {
			return
		}
		cur, errMsg := &s.community.space, ""
		if err != nil {
			errMsg = err.Error()
		}
		finish(cur, errMsg)
		if err == nil {
			if apply != nil {
				apply(cur)
			}
			s.enqueueStatusToast(okMsg)
		}
	})
	s.notify()
}
func (s *viewState) runSpaceItemAction(isTicket bool, id int64, toastKey string, rpc func(context.Context, string) error, apply func(*spaceUIState)) {
	sp, auth := &s.community.space, s.ensureCommunityAuthLoaded()
	busyPtr, errPtr := pick(isTicket, &sp.busyTicketID, &sp.busySubID), pick(isTicket, &sp.ticketActionErr, &sp.subActionErr)
	if !auth.Authenticated || *busyPtr != 0 || sp.ownerUserID != auth.UserID {
		return
	}
	*busyPtr, *errPtr = id, ""
	s.runSpaceAction(toastKey, func(ctx context.Context, uid string) (func(*spaceUIState), error) { return apply, rpc(ctx, uid) }, func(cur *spaceUIState, errMsg string) {
		*pick(isTicket, &cur.busyTicketID, &cur.busySubID), *pick(isTicket, &cur.ticketActionErr, &cur.subActionErr) = 0, errMsg
	})
}

// --- My Space Page, Submissions & Feedback UI ---

func (s *viewState) spacePageHeader() pageHeaderSpec {
	if s.isViewingPublicUserFrom("space") {
		return s.publicUserPageHeader()
	}
	auth, sp := s.ensureCommunityAuthLoaded(), &s.community.space
	return communityPageHeader(tr("community.space.title"), auth.Authenticated, sp.loading, func() { s.ensureSpaceLoaded(true); s.notify() }, community.MySpaceWebURL())
}

func (s *viewState) spaceView() {
	if s.isViewingPublicUserFrom("space") {
		s.publicUserView()
		return
	}
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated {
		communityEmptyCard(remixicon.Globe, tr("community.space.signed_out.title"), tr("community.space.signed_out.desc"), func() { s.renderCommunitySignInButton(false, "settings.community.sign_in", false) })
		return
	}
	s.ensureSpaceLoaded(false)
	sp, t := &s.community.space, design.TokensOf()
	if sp.loadErr != "" {
		renderCommunityRetryBanner("space-load-error", trf("community.space.load_failed", "error", sp.loadErr), func() { s.ensureSpaceLoaded(true); s.notify() })
	}
	s.renderSpaceProfileCard(auth, sp)
	s.pageUnderlineTabs(&sp.tab, trf("community.space.tab.submissions", "count", len(sp.submissions)), trf("community.space.tab.feedback", "count", len(sp.tickets)))
	design.TabPanel("space", sp.tab, t.Space.Rel.Section, func() {
		if sp.loading && len(sp.submissions) == 0 && len(sp.tickets) == 0 {
			renderCommunityLoadingCard("space-loading", "community.space.loading", 3)
		} else if sp.tab == spaceTabFeedback {
			s.renderSpaceFeedbackList(sp)
		} else {
			s.renderSpaceSubmissionsList(sp)
		}
	})
}

func (s *viewState) renderSpaceProfileCard(auth community.AuthStatus, sp *spaceUIState) {
	t := design.TokensOf()
	login, displayName, bio, avatarURL, trustLevel := auth.GitHubLogin, "", "", auth.AvatarURL, ""
	if p := sp.profile; p != nil {
		login, displayName, bio, avatarURL, trustLevel = cmp.Or(strings.TrimSpace(p.GitHubLogin), login), strings.TrimSpace(p.DisplayName), strings.TrimSpace(p.Bio), cmp.Or(strings.TrimSpace(p.AvatarURL), avatarURL), strings.TrimSpace(p.TrustLevel)
	}
	displayName = cmp.Or(displayName, login)
	s.renderCommunityProfileCard("space-profile-card", "space-avatar", avatarURL, login, displayName, bio, tr("community.space.profile.no_bio"), func() {
		if trustLevel != "" && trustLevel != "normal" {
			renderSpaceBadge(trustBadges, trustLevel).Style(style.AlignSelf(style.Center))
		}
	}, func() {
		hWrapCenter(t.Space.Rel.Atomic, func() {
			if !sp.editingProfile {
				canEdit := sp.profile != nil && !sp.loading
				inlineButton(design.ButtonSecondary, tr("community.space.profile.edit")).Key("space-profile-edit").Disabled(!canEdit).OnClick(guardClick(!canEdit, func() {
					sp.editingProfile, sp.draftDisplayName, sp.draftBio, sp.profileErr = true, displayName, bio, ""
					s.notify()
				}))
			}
			if login != "" {
				inlineButton(design.ButtonGhost, tr("community.space.profile.public_view")).Key("space-profile-public-view").OnClick(func() { s.openPublicUserProfile(login, "space") })
			}
			inlineButton(design.ButtonGhost, tr("settings.community.sign_out")).Key("space-profile-sign-out").OnClick(s.signOutCommunity)
		}).Style(style.NoShrink(true))
	}, func() {
		if !sp.editingProfile {
			return
		}
		cardDivider()
		vStack(t.Space.Rel.Tight, func() {
			if sp.profileErr != "" {
				compactNotice(design.StateDanger, trf("community.space.profile.save_failed", "error", sp.profileErr))
			}
			nameRunes, bioRunes := utf8.RuneCountInString(strings.TrimSpace(sp.draftDisplayName)), utf8.RuneCountInString(strings.TrimSpace(sp.draftBio))
			field := func(key, lblKey, phKey string, val *string, runes, maxRunes int, multi bool) {
				validatedField(validatedFieldOptions{Label: tr(lblKey), Description: fmt.Sprintf("%d / %d", runes, maxRunes), Input: func() {
					bindSignal(val, true)
					box := studioTextBox(val, design.TextBoxOptions{Multiline: multi, Placeholder: tr(phKey)}).Key(key).Style(style.Width(style.Fill)).Label(tr(lblKey))
					if multi {
						box.Style(style.MinHeight(72), style.MaxHeight(140))
					}
				}})
			}
			field("space-profile-display-name", "community.space.profile.display_name", "community.space.profile.display_name_placeholder", &sp.draftDisplayName, nameRunes, community.MaxProfileDisplayRunes, false)
			field("space-profile-bio", "community.space.profile.bio", "community.space.profile.bio_placeholder", &sp.draftBio, bioRunes, community.MaxProfileBioRunes, true)
			endActionsRow(func() {
				outlineButton(tr("common.cancel")).Key("space-profile-cancel").Disabled(sp.savingProfile).OnClick(guardClick(sp.savingProfile, func() { sp.editingProfile, sp.profileErr = false, ""; s.notify() }))
				canSave := !sp.savingProfile && nameRunes <= community.MaxProfileDisplayRunes && bioRunes <= community.MaxProfileBioRunes
				primaryActionButton(tr(pick(sp.savingProfile, "community.space.profile.saving", "community.space.profile.save")), sp.savingProfile).Key("space-profile-save").Disabled(!canSave).OnClick(guardClick(!canSave || sp.profile == nil || sp.ownerUserID != auth.UserID, func() {
					sp.savingProfile, sp.profileErr = true, ""
					name, b := sp.draftDisplayName, sp.draftBio
					s.runSpaceAction("community.space.toast.profile_saved", func(ctx context.Context, uid string) (func(*spaceUIState), error) {
						prof, err := community.UpdateMyProfile(ctx, uid, name, b, nil)
						return func(cur *spaceUIState) { cur.profile, cur.editingProfile = prof, false }, err
					}, func(cur *spaceUIState, errMsg string) { cur.savingProfile, cur.profileErr = false, errMsg })
				}))
			})
		}).Key("space-profile-editor").Style(style.MinWidth(0))
	})
}

func (s *viewState) renderSpaceConfirmDialogs() {
	sp := &s.community.space
	if sp.confirmKind == spaceConfirmNone || sp.confirmID == 0 {
		return
	}
	kind, id := sp.confirmKind, sp.confirmID
	meta := map[spaceConfirmAction][4]string{
		spaceConfirmWithdrawSubmission: {"community.space.confirm.withdraw_title", "community.space.confirm.withdraw_desc", "community.space.submissions.withdraw", "community.space.toast.submission_withdrawn"},
		spaceConfirmDeleteSubmission:   {"community.space.confirm.delete_sub_title", "community.space.confirm.delete_sub_desc", "community.space.submissions.delete", "community.space.toast.submission_deleted"},
		spaceConfirmDeleteFeedback:     {"community.space.confirm.delete_fb_title", "community.space.confirm.delete_fb_desc", "community.space.feedback.delete", "community.space.toast.feedback_deleted"},
	}[kind]
	title := tr(meta[0])
	studioAlertDialogStyledSig(ui.NewSignal(true), design.AlertDialogOptions{
		DialogOptions: design.DialogOptions{Key: fmt.Sprintf("space-confirm-%d-%d", kind, id), Label: title},
		Title:         title, Message: tr(meta[1]), ConfirmLabel: tr(meta[2]), CancelLabel: tr("common.cancel"),
	}, true, func() {
		sp.confirmKind, sp.confirmID = spaceConfirmNone, 0
		s.runSpaceItemAction(kind == spaceConfirmDeleteFeedback, id, meta[3], func(ctx context.Context, uid string) error {
			switch kind {
			case spaceConfirmWithdrawSubmission:
				return community.WithdrawMySubmission(ctx, uid, id, nil)
			case spaceConfirmDeleteSubmission:
				return community.DeleteMyWithdrawnSubmission(ctx, uid, id, nil)
			default:
				return community.DeleteMyFeedbackTicket(ctx, uid, id, nil)
			}
		}, func(cur *spaceUIState) {
			switch kind {
			case spaceConfirmWithdrawSubmission:
				if i := slices.IndexFunc(cur.submissions, func(it community.MySubmission) bool { return it.ID == id }); i >= 0 {
					cur.submissions[i].Status = "withdrawn"
				}
				cur.editSubID = pick(cur.editSubID == id, int64(0), cur.editSubID)
			case spaceConfirmDeleteSubmission:
				cur.submissions = slices.DeleteFunc(cur.submissions, func(it community.MySubmission) bool { return it.ID == id })
			case spaceConfirmDeleteFeedback:
				if i := slices.IndexFunc(cur.tickets, func(it community.MyFeedbackTicket) bool { return it.ID == id }); i >= 0 {
					delete(cur.loadedAttachments, id)
					for _, att := range cur.tickets[i].Attachments {
						deleteSpaceAttachmentCacheKey(cur, att.Path)
					}
					cur.tickets = slices.Delete(cur.tickets, i, i+1)
				}
			}
		})
		s.notify()
	}, func() { sp.confirmKind, sp.confirmID = spaceConfirmNone, 0; s.notify() })
}

type badgeDef struct {
	key  string
	kind design.StateKind
}

func renderSpaceBadge(table map[string]badgeDef, val string) ui.Element {
	if e, ok := table[val]; ok {
		return smBadge(tr(e.key), e.kind, badgeSoft)
	}
	return smBadge(val, design.StateNeutral, badgeSoft)
}

var (
	trustBadges     = map[string]badgeDef{"trusted": {"community.space.trust.trusted", design.StateSuccess}, "blocked": {"community.space.trust.blocked", design.StateDanger}}
	subStatusBadges = map[string]badgeDef{"approved": {"reports.community.approved", design.StateSuccess}, "pending": {"reports.community.pending", design.StateInfo}, "rejected": {"reports.community.rejected", design.StateWarning}, "withdrawn": {"community.space.submissions.status_withdrawn", design.StateNeutral}}
	fbStatusBadges  = map[string]badgeDef{"open": {"community.space.feedback.status.open", design.StateInfo}, "new": {"community.space.feedback.status.open", design.StateInfo}, "triaged": {"community.space.feedback.status.in_progress", design.StateWarning}, "in_progress": {"community.space.feedback.status.in_progress", design.StateWarning}, "resolved": {"community.space.feedback.status.resolved", design.StateSuccess}, "closed": {"community.space.feedback.status.closed", design.StateNeutral}}
	fbCategoryKeys  = map[string]string{"bug": "feedback.category.bug", "feature": "feedback.category.feature", "model_request": "feedback.category.model_request", "ux": "community.space.feedback.category.ux", "benchmark": "community.space.feedback.category.benchmark"}
)

func (s *viewState) renderSpaceSubmissionsList(sp *spaceUIState) {
	if sp.subActionErr != "" {
		compactNotice(design.StateDanger, trf("community.space.action_failed", "error", sp.subActionErr))
	}
	if len(sp.submissions) == 0 {
		communityEmptyCard(remixicon.FileText, tr("community.space.submissions.empty_title"), tr("community.space.submissions.empty_desc"), func() {
			outlineButton(tr("community.space.submissions.go_reports")).OnClick(func() { s.navigateTo("reports", ""); s.notify() })
		})
		return
	}
	lb := s.ensureLeaderboardInited()
	renderDividedCardList("space-submissions-list", sp.submissions, func(_ int, sub community.MySubmission) { s.renderMySubmissionRow(sp, sub, lb.metaIdx) })
}

func (s *viewState) renderMySubmissionRow(sp *spaceUIState, sub community.MySubmission, metaIdx map[string]leaderboardArtifactMeta) {
	t := design.TokensOf()
	title, quant, _ := resolveModelMeta(metaIdx, sub.ArtifactID, "", "", "")
	rowProxy := leaderboardRow{PassRate: sub.PassRate, Passed: sub.Passed, Total: sub.Total, SpeedTPS: sub.SpeedTPS, PeakMemBytes: sub.PeakMemBytes, PeakGPUMemBytes: sub.PeakGPUMemBytes, LatencyP50Ms: sub.LatencyP50Ms}
	cardKey, editing, busy := fmt.Sprintf("my-sub-%d", sub.ID), sp.editSubID == sub.ID, sp.busySubID == sub.ID || sp.savingSubID == sub.ID
	vStack(t.Space.Rel.Tight, func() {
		toolbarRow(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(220), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				hWrap(t.Space.Rel.Atomic, func() {
					ui.Text(title).Style(style.FontSize(t.Type.Body), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
					optBadge(quant, design.StateNeutral)
					renderSpaceBadge(subStatusBadges, sub.Status)
					smBadge(tr(pick(sub.Visibility == "anonymous", "reports.community.visibility_anonymous", "reports.community.visibility_public")), design.StateNeutral, badgeSoft)
				})
				tertiaryCaption(fmt.Sprintf("%s/%s · %s · %s@%s · %s", sub.Engine, sub.Backend, resolveHardwareLabel(sub.HardwareLabel, sub.HardwareClass), sub.Suite, sub.BundleVersion, formatShortISODate(sub.CreatedAt))).Style(style.MinWidth(0), style.SingleLine(true)).TruncateMiddle()
				if osOps := osOpsBreakdownFromCategoryScores(sub.CategoryScores); osOps.Any {
					renderOSOpsInlineStrip(osOps, false)
				}
			})
			hWrapCenter(t.Space.Rel.Tight, func() {
				metric := func(k, v string, w float32) {
					ui.Column().Style(style.MinWidth(w), style.Align(style.End), style.Gap(t.Space.Rel.Atomic), style.NoShrink(true)).Children(func() {
						ui.Text(tr(k)).Style(style.FontSize(t.Type.ShellDetail), style.TextColor(t.Color.FgTertiary), style.SingleLine(true))
						ui.Text(v).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(pick(v == "—", t.Color.FgTertiary, t.Color.FgPrimary)), style.SingleLine(true))
					})
				}
				metric("community.leaderboard.col.pass_rate", formatLeaderboardPassRate(rowProxy), 96)
				metric("community.leaderboard.col.speed", formatLeaderboardSpeed(rowProxy), 104)
				metric("community.leaderboard.col.memory", formatLeaderboardMem(rowProxy), 72)
			}).Style(style.NoShrink(true))
		})
		if sub.Status == "rejected" && strings.TrimSpace(sub.RejectReason) != "" {
			compactNotice(design.StateWarning, trf("community.space.submissions.reject_reason", "reason", strings.TrimSpace(sub.RejectReason)))
		}
		if !editing && strings.TrimSpace(sub.Note) != "" {
			sunkenColumn(t.Space.Inset.ControlY, t.Space.Inset.NestedY, 0, func() { secondaryCaption(strings.TrimSpace(sub.Note)) }).Key(cardKey + "-note")
		}
		if editing {
			s.renderMySubmissionEditor(sp, sub)
			return
		}
		hWrap(t.Space.Rel.Atomic, func() {
			if sub.Status != "withdrawn" {
				inlineButton(design.ButtonSecondary, tr("community.space.submissions.edit")).Key(cardKey + "-edit").Disabled(busy).OnClick(guardClick(busy, func() {
					sp.editSubID, sp.draftSubVis, sp.draftSubNote, sp.subActionErr = sub.ID, pick(sub.Visibility == "anonymous", "anonymous", "public"), sub.Note, ""
					s.notify()
				}))
			}
			if sub.Status == "pending" || sub.Status == "approved" {
				inlineButton(design.ButtonGhost, tr("community.space.submissions.withdraw")).Key(cardKey + "-withdraw").Disabled(busy).OnClick(guardClick(busy, func() { sp.confirmKind, sp.confirmID = spaceConfirmWithdrawSubmission, sub.ID; s.notify() }))
			}
			if sub.Status == "withdrawn" {
				quietDangerButton(tr("community.space.submissions.delete")).Key(cardKey + "-delete").Disabled(busy).OnClick(guardClick(busy, func() { sp.confirmKind, sp.confirmID = spaceConfirmDeleteSubmission, sub.ID; s.notify() }))
			}
		}).Style(style.Justify(style.End))
	}).Key(cardKey).Style(style.MinWidth(0), style.Padding(t.Card.PaddingY, t.Card.PaddingX), style.Background(pick(editing, t.Color.AccentSelection, style.Transparent)))
}

func (s *viewState) renderMySubmissionEditor(sp *spaceUIState, sub community.MySubmission) {
	t, key, saving, units := design.TokensOf(), fmt.Sprintf("my-sub-edit-%d", sub.ID), sp.savingSubID == sub.ID, community.NoteUnits(sp.draftSubNote)
	tooLong := units > community.MaxNoteUnits
	sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Tight, func() {
		toolbarRow(func() {
			secondaryCaption(tr("community.space.submissions.visibility_label"))
			segmentedControl(tr("community.space.submissions.visibility_label"), &sp.draftSubVis, trNativeOpts(false, "public", "reports.community.visibility_public", "anonymous", "reports.community.visibility_anonymous")).Key(key + "-vis")
		})
		hRow(t.Space.Rel.Tight, func() {
			bindSignal(&sp.draftSubNote, true)
			studioTextBox(&sp.draftSubNote, design.TextBoxOptions{Placeholder: tr("reports.community.note_placeholder")}).Key(key+"-note").Style(style.Grow(1), style.MinWidth(0)).Label(tr("reports.community.note_label"))
			captionNum(fmt.Sprintf("%d / %d", units, community.MaxNoteUnits)).Style(style.SingleLine(true), style.TextColor(pick(tooLong, design.StateScale(design.StateDanger).Fg, t.Color.FgTertiary)))
		})
		endActionsRow(func() {
			outlineButton(tr("common.cancel")).Key(key + "-cancel").Disabled(saving).OnClick(guardClick(saving, func() { sp.editSubID = 0; s.notify() }))
			canSave := !saving && !tooLong
			primaryActionButton(tr(pick(saving, "community.space.profile.saving", "community.space.profile.save")), saving).Key(key + "-save").Disabled(!canSave).OnClick(guardClick(!canSave, func() {
				if auth := s.ensureCommunityAuthLoaded(); auth.Authenticated && sp.editSubID != 0 && sp.savingSubID == 0 && sp.ownerUserID == auth.UserID {
					id, vis, note := sp.editSubID, sp.draftSubVis, sp.draftSubNote
					sp.savingSubID, sp.subActionErr = id, ""
					s.runSpaceAction("community.space.toast.submission_updated", func(ctx context.Context, uid string) (func(*spaceUIState), error) {
						updated, err := community.UpdateMySubmission(ctx, uid, id, vis, note, nil)
						return func(cur *spaceUIState) {
							if i := slices.IndexFunc(cur.submissions, func(it community.MySubmission) bool { return it.ID == id }); i >= 0 && updated != nil {
								cur.submissions[i].Visibility, cur.submissions[i].Note, cur.submissions[i].NoteUpdatedAt, cur.submissions[i].Status = updated.Visibility, updated.Note, updated.NoteUpdatedAt, cmp.Or(updated.Status, cur.submissions[i].Status)
							}
							cur.editSubID = 0
						}, err
					}, func(cur *spaceUIState, errMsg string) { cur.savingSubID, cur.subActionErr = 0, errMsg })
				}
			}))
		})
	}).Key(key)
}

func (s *viewState) renderSpaceFeedbackList(sp *spaceUIState) {
	t := design.TokensOf()
	hRow(t.Space.Rel.Tight, func() {
		tertiaryCaption(trf("community.space.feedback.count", "count", len(sp.tickets))).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true))
		leadingIconButton(design.ButtonSecondary, remixicon.MessageSquare, tr("community.space.feedback.new")).Key("space-feedback-new").OnClick(func() { s.openFeedbackDialogGeneral(); s.notify() })
	}).Key("space-feedback-toolbar")
	if sp.ticketActionErr != "" {
		compactNotice(design.StateDanger, trf("community.space.action_failed", "error", sp.ticketActionErr))
	}
	if len(sp.tickets) == 0 {
		communityEmptyCard(remixicon.MessageSquare, tr("community.space.feedback.empty_title"), tr("community.space.feedback.empty_desc"), func() {
			primaryButton(tr("community.space.feedback.new")).OnClick(func() { s.openFeedbackDialogGeneral(); s.notify() })
		})
		return
	}
	renderDividedCardList("space-feedback-list", sp.tickets, func(i int, ticket community.MyFeedbackTicket) { s.renderMyFeedbackRow(sp, ticket, i) })
}

func (s *viewState) renderMyFeedbackRow(sp *spaceUIState, ticket community.MyFeedbackTicket, ticketIdx int) {
	c, t, cardKey, busy := ui.Current(), design.TokensOf(), fmt.Sprintf("my-fb-%d", ticket.ID), sp.busyTicketID == ticket.ID
	vStack(t.Space.Rel.Tight, func() {
		hWrap(t.Space.Rel.Atomic, func() {
			captionNum(fmt.Sprintf("#%d", ticket.ID)).Style(style.TextColor(t.Color.FgTertiary), style.SingleLine(true))
			ui.Text(ticket.Title).Style(style.FontSize(t.Type.Body), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.Grow(1), style.MinWidth(160))
			smBadge(tr(cmp.Or(fbCategoryKeys[ticket.Category], "feedback.category.other")), design.StateNeutral, badgeSoft)
			renderSpaceBadge(fbStatusBadges, ticket.Status)
		})
		if meta := appendNonEmpty(nil, ticket.Source, pick(ticket.AppVersion != "", "v"+strings.TrimPrefix(ticket.AppVersion, "v"), ""), ticket.OSPlatform, ticket.HardwareLabel, ticket.ErrorCode, pick(ticket.CreatedAt != "", formatShortISODate(ticket.CreatedAt), "")); len(meta) > 0 {
			tertiaryCaption(strings.Join(meta, " · ")).Style(style.MinWidth(0))
		}
		if desc := strings.TrimSpace(ticket.Description); desc != "" {
			prettyText(desc).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgSecondary))
		}
		if len(ticket.Attachments) > 0 {
			if ticketIdx < spaceAttachmentAutoLoadTicketLimit || (sp.highlightTicketID != 0 && sp.highlightTicketID == ticket.ID) || sp.loadedAttachments[ticket.ID] {
				s.renderSpaceFeedbackAttachments(cardKey, ticket.Attachments)
			} else {
				inlineButton(design.ButtonSecondary, pick(len(ticket.Attachments) == 1, tr("community.space.feedback.show_attachment_one"), trf("community.space.feedback.show_attachments", "count", len(ticket.Attachments)))).Key(cardKey + "-attachments-load").Style(style.AlignSelf(style.Start)).OnClick(func() { markSpaceTicketAttachmentsLoaded(sp, ticket.ID); s.notify() })
			}
		}
		if reply := strings.TrimSpace(ticket.AdminReply); reply != "" {
			sunkenColumn(t.Space.Inset.NestedY, t.Space.Inset.NestedX, t.Space.Rel.Atomic, func() {
				hCenter(t.Space.Rel.Atomic, func() {
					ui.Text(tr("community.space.feedback.admin_reply")).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
					if meta := strings.Join(appendNonEmpty(nil, pick(ticket.AdminRepliedBy != "", "@"+ticket.AdminRepliedBy, ""), pick(ticket.AdminRepliedAt != "", formatShortISODate(ticket.AdminRepliedAt), "")), " · "); meta != "" {
						tertiaryCaption(meta).Style(style.SingleLine(true))
					}
				})
				prettyText(reply).Style(style.FontSize(t.Type.Caption), style.TextColor(t.Color.FgPrimary))
			}).Key(cardKey + "-admin-reply")
		}
		if trimmed := bytes.TrimSpace(ticket.Diagnostics); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) && !bytes.Equal(trimmed, []byte("{}")) {
			expanded := sp.expandedDiag[ticket.ID]
			inlineButton(design.ButtonGhost, tr(pick(expanded, "community.space.feedback.hide_diag", "community.space.feedback.show_diag"))).Key(cardKey + "-diag-toggle").OnClick(func() { setMap(&sp.expandedDiag, ticket.ID, !expanded); s.notify() })
			if expanded {
				var out bytes.Buffer
				if json.Indent(&out, trimmed, "", "  ") == nil {
					trimmed = out.Bytes()
				}
				diagnosticLogBlock(cardKey+"-diag-body", "", string(trimmed), false)
			}
		}
		hWrap(t.Space.Rel.Atomic, func() {
			if strings.TrimSpace(ticket.GitHubIssueURL) != "" {
				issueLbl := tr("community.space.feedback.github_issue")
				if ticket.GitHubIssueNumber != nil && *ticket.GitHubIssueNumber > 0 {
					issueLbl = fmt.Sprintf("%s #%d", issueLbl, *ticket.GitHubIssueNumber)
				}
				trailingIconButton(design.ButtonGhost, issueLbl, remixicon.ExternalLink).Key(cardKey + "-github-issue").OnClick(func() { c.OpenURLThen(ticket.GitHubIssueURL, nil) })
			}
			ui.Spacer()
			if ticket.Status != "closed" {
				inlineButton(design.ButtonSecondary, tr("community.space.feedback.close")).Key(cardKey + "-close").Disabled(busy).OnClick(guardClick(busy, func() {
					s.runSpaceItemAction(true, ticket.ID, "community.space.toast.feedback_closed", func(ctx context.Context, uid string) error {
						return community.CloseMyFeedbackTicket(ctx, uid, ticket.ID, nil)
					}, func(cur *spaceUIState) {
						if i := slices.IndexFunc(cur.tickets, func(it community.MyFeedbackTicket) bool { return it.ID == ticket.ID }); i >= 0 {
							cur.tickets[i].Status = "closed"
						}
					})
				}))
			}
			quietDangerButton(tr("community.space.feedback.delete")).Key(cardKey + "-delete").Disabled(busy).OnClick(guardClick(busy, func() { sp.confirmKind, sp.confirmID = spaceConfirmDeleteFeedback, ticket.ID; s.notify() }))
		})
	}).Key(cardKey).Style(style.MinWidth(0), style.Padding(t.Card.PaddingY, t.Card.PaddingX), style.Background(pick(sp.highlightTicketID != 0 && sp.highlightTicketID == ticket.ID, t.Color.AccentSelection, style.Transparent)))
}
