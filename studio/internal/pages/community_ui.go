package pages

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	_ "image/png"
	"inferyard/studio/internal/design"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/catalog"
	"inferyard/internal/community"
	remixicon "inferyard/studio/internal/icons/kubai"
	"inferyard/studio/internal/l10n"
)

func init() {
	community.SetCallbackTranslator(l10n.T)
}

type communityUIState struct {
	authLoaded         bool
	authStamp          string
	authStatus         community.AuthStatus
	authCheckedAt      time.Time
	authCheckedPath    string
	authCheckedURL     string
	authCheckedRev     uint64
	signingIn          bool
	avatarURL          string
	avatarLoading      bool
	avatarBitmap       *ui.Bitmap
	aggregatesLoaded   bool
	aggregatesFetched  bool
	aggregatesFetching bool
	aggregates         []community.AggregateEntry

	shares      map[shareKey]*shareState
	leaderboard leaderboardUIState
	space       spaceUIState
	publicUser  publicUserUIState
}

func (s *viewState) recordCommunityAuthStatus(status community.AuthStatus) {
	path, supaURL := community.AuthCredentialsPath(), community.SupabaseURL()
	s.community.authStatus = status
	s.community.authStamp = currentAuthDiskStampFor(path, supaURL)
	s.community.authLoaded = true
	s.community.authCheckedAt, s.community.authCheckedPath, s.community.authCheckedURL = time.Now(), path, supaURL
	s.community.authCheckedRev = communityAuthDiskRev.Load()
}

func (s *viewState) resetAvatarState() {
	s.community.avatarURL = ""
	s.community.avatarBitmap = nil
	s.community.avatarLoading = false
}

func (s *viewState) ensureCommunityAuthLoaded() community.AuthStatus {
	path, supaURL, rev := community.AuthCredentialsPath(), community.SupabaseURL(), communityAuthDiskRev.Load()
	if s.community.authLoaded && path == s.community.authCheckedPath && supaURL == s.community.authCheckedURL &&
		rev == s.community.authCheckedRev && time.Since(s.community.authCheckedAt) < authDiskCheckInterval {
		return s.community.authStatus
	}
	stamp := currentAuthDiskStampFor(path, supaURL)
	s.community.authCheckedAt, s.community.authCheckedPath, s.community.authCheckedURL, s.community.authCheckedRev = time.Now(), path, supaURL, rev
	if !s.community.authLoaded || s.community.authStamp != stamp {
		prevAuth := s.community.authStatus
		nextAuth := community.CurrentStatus()
		s.community.authStatus, s.community.authStamp, s.community.authLoaded = nextAuth, stamp, true
		if !nextAuth.Authenticated || (prevAuth.Authenticated && prevAuth.UserID != nextAuth.UserID) {
			s.resetAvatarState()
			s.resetSpaceState()
		}
		if prevAuth.UserID != "" && (!nextAuth.Authenticated || prevAuth.UserID != nextAuth.UserID) {
			s.resetFeedbackForAuthChange()
		}
	}
	return s.community.authStatus
}

func (s *viewState) startCommunityGitHubSignIn() {
	c := ui.Current()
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
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	loginCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	authFailedMsg := tr("settings.community.toast.auth_failed")
	signedInTmpl := tr("settings.community.toast.signed_in")
	var browserFailed atomic.Bool
	c.OpenURLThen(pending.AuthURL, func(openErr error) {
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
	go func() {
		defer cancel()
		status, waitErr := pending.Wait(loginCtx, nil)
		if browserFailed.Load() {
			return
		}
		s.updateViewIfActive(func() {
			s.community.signingIn = false
			if waitErr != nil {
				s.enqueueErrorToast(strings.ReplaceAll(authFailedMsg, "{error}", waitErr.Error()))
				return
			}
			prevUID := s.community.authStatus.UserID
			s.recordCommunityAuthStatus(status)
			if prevUID != status.UserID {
				s.resetAvatarState()
				s.resetSpaceState()
				if prevUID != "" {
					s.resetFeedbackForAuthChange()
				}
			}
			s.enqueueStatusToast(strings.ReplaceAll(signedInTmpl, "{login}", status.GitHubLogin))
		})
	}()
}

func (s *viewState) signOutCommunity() {
	_ = community.Logout()
	s.recordCommunityAuthStatus(community.CurrentStatus())
	s.resetAvatarState()
	s.resetSpaceState()
	s.resetFeedbackForAuthChange()
	s.enqueueStatusToast(tr("settings.community.toast.signed_out"))
	s.notify()
}

func (s *viewState) settingsCommunitySection() {
	status := s.ensureCommunityAuthLoaded()
	desc := tr("settings.community.signed_out_desc")
	if status.Authenticated {
		desc = trf("settings.community.signed_in_desc", "login", status.GitHubLogin)
	}
	ui.Column().Key("settings-community-section").Style(style.Width(style.Fill), style.MinWidth(0), siblingPositionTransition()).Children(func() {
		groupedSection(tr("settings.group.community"), nil, func() {
			cardSettingRow(tr("settings.community.row_title"), desc, func() {
				s.settingsCommunityButtons(status)
			})
		})
	})
}

func (s *viewState) settingsCommunityButtons(status community.AuthStatus) {
	t := design.TokensOf()
	hWrapCenter(t.Space.Rel.Tight, func() {
		if !status.Authenticated {
			primaryActionButton(tr("settings.community.sign_in"), s.community.signingIn).
				Disabled(s.community.signingIn).
				OnClick(func() {
					if !s.community.signingIn {
						s.startCommunityGitHubSignIn()
					}
				})
			return
		}
		inlineButton(design.ButtonSecondary, tr("settings.community.open_workspace")).OnClick(func() {
			s.openMySpace(spaceTabSubmissions, 0)
			s.notify()
		})
		inlineButton(design.ButtonGhost, tr("settings.community.sign_out")).OnClick(func() {
			s.signOutCommunity()
		})
	})
}

func (s *viewState) ensureCommunityAggregatesLoaded() []community.AggregateEntry {
	if !s.community.aggregatesLoaded {
		s.community.aggregates = community.LoadCachedAggregates()
		s.community.aggregatesLoaded = true
	}
	if s.community.aggregatesFetched {
		return s.community.aggregates
	}
	envURL := strings.TrimSpace(os.Getenv("INFERYARD_SUPABASE_URL"))
	if envURL == "off" || envURL == "disabled" {
		s.community.aggregatesFetched = true
		return s.community.aggregates
	}
	// Avoid hitting production Supabase during headless unit tests unless an explicit URL is set.
	if s.win == nil && envURL == "" {
		return s.community.aggregates
	}
	s.community.aggregatesFetched = true
	s.community.aggregatesFetching = true
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	go func() {
		entries, err := community.FetchAggregates(ctx, nil)
		s.updateViewIfActive(func() {
			s.community.aggregatesFetching = false
			if err != nil {
				return
			}
			s.community.aggregates = entries
			s.community.aggregatesLoaded = true
		})
	}()
	return s.community.aggregates
}

func accountInitial(login string) string {
	for _, r := range strings.TrimSpace(login) {
		return strings.ToUpper(string(r))
	}
	return "U"
}

func decodeAvatarBitmap(raw []byte) *ui.Bitmap {
	img, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	b := img.Bounds()
	rgba := image.NewRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(rgba, rgba.Bounds(), img, b.Min, draw.Src)
	return ui.NewBitmap(rgba)
}

func avatarCachePath(avatarURL string) string {
	dir := catalog.CacheDir()
	if dir == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(avatarURL))
	return filepath.Join(dir, "avatars", hex.EncodeToString(sum[:16])+".img")
}

func sizedAvatarURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.Contains(trimmed, "s=") || !strings.Contains(trimmed, "avatars.githubusercontent.com") {
		return trimmed
	}
	sep := "?"
	if strings.Contains(trimmed, "?") {
		sep = "&"
	}
	return trimmed + sep + "s=96"
}

func fetchAvatarBytes(ctx context.Context, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, sizedAvatarURL(rawURL), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "InferYard-Studio/1")
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("avatar_http_%d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 2<<20))
}

func (s *viewState) ensureAvatarLoaded(avatarURL string) *ui.Bitmap {
	trimmed := strings.TrimSpace(avatarURL)
	if trimmed == "" {
		s.community.avatarURL = ""
		s.community.avatarBitmap = nil
		s.community.avatarLoading = false
		return nil
	}
	if s.community.avatarURL == trimmed {
		return s.community.avatarBitmap
	}
	s.community.avatarURL = trimmed
	s.community.avatarBitmap = nil
	if cachePath := avatarCachePath(trimmed); cachePath != "" {
		if cached, err := os.ReadFile(cachePath); err == nil {
			if bmp := decodeAvatarBitmap(cached); bmp != nil {
				s.community.avatarBitmap = bmp
				s.community.avatarLoading = false
				return bmp
			}
		}
	}
	// Skip live GitHub network fetches during headless tests unless pointing to loopback.
	if s.win == nil && !strings.HasPrefix(trimmed, "http://127.0.0.1:") {
		return nil
	}
	s.community.avatarLoading = true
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
			if s.community.avatarURL != trimmed {
				return
			}
			s.community.avatarLoading = false
			s.community.avatarBitmap = bmp
		})
	}()
	return nil
}

func (s *viewState) renderAccountAvatar(status community.AuthStatus) {
	t := design.TokensOf()
	if bmp := s.ensureAvatarLoaded(status.AvatarURL); bmp != nil {
		ui.Box().Key("account-avatar-img").Style(style.Width(24), style.Height(24), style.NoShrink(true)).Draw(func(p *ui.Painter, r ui.Rect) {
			p.Clip(r, r.W/2, func() { p.Image(bmp, r, ui.Cover) })
		})
		return
	}
	ui.Box().Key("account-avatar-fallback").Style(style.Width(24), style.Height(24), style.Radius(t.Radius.Full), style.Background(t.Color.AccentSelection), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		ui.Text(accountInitial(status.GitHubLogin)).Style(style.FontSize(t.Type.ShellDetail), style.FontWeight(700), style.TextColor(t.Color.Accent), style.SingleLine(true))
	})
}

func sidebarAccountWrapMinHeight() float32 {
	t := design.TokensOf()
	textColH := singleLineTextHeight(t.Type.Caption) + 1 + singleLineTextHeight(t.Type.ShellDetail)
	signedInRowH := max(float32(26), max(float32(24), textColH)+t.Space.Rel.Atomic*2)
	signedOutRowH := max(float32(16), singleLineTextHeight(t.Type.Body)) + t.Space.Rel.Tight*2
	return float32(math.Ceil(float64(max(signedInRowH, signedOutRowH) + t.Space.Rel.Atomic*2)))
}

func (s *viewState) sidebarAccountBar() {
	t := design.TokensOf()
	status := s.ensureCommunityAuthLoaded()
	ui.Box().Key("sidebar-account-wrap").Style(style.Width(style.Fill), style.MinHeight(sidebarAccountWrapMinHeight()), style.Justify(style.Center), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY)).Children(func() {
		if !status.Authenticated {
			lbl := tr(pick(s.community.signingIn, "shell.account.signing_in", "shell.account.sign_in"))
			fg := t.Color.FgSecondary
			btn := ui.Row().Key("sidebar-account-sign-in").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control)).
				Role(ui.RoleButton).Focusable().Label(lbl)
			if !s.community.signingIn {
				applyHoverPressBg(btn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
				fg = hoverPressColor(btn, t.Color.FgSecondary, t.Color.FgPrimary, t.Color.FgPrimary, false)
				btn.OnClick(func() {
					s.startCommunityGitHubSignIn()
				})
			}
			btn.Children(func() {
				sidebarIconSlot(func() {
					design.Icon(remixicon.Globe).Style(style.Width(15), style.Height(15), style.NoShrink(true), style.TextColor(fg)).Role(ui.RoleNone)
				})
				ui.Text(lbl).Style(style.FontSize(t.Type.Body), style.TextColor(fg), style.Grow(1), style.MinWidth(0), style.SingleLine(true))
			})
			return
		}
		s.sidebarSignedInRow(status)
	})
}

func (s *viewState) sidebarSignedInRow(status community.AuthStatus) {
	t := design.TokensOf()
	handle := "@" + status.GitHubLogin
	wsHint := tr("shell.account.workspace_hint")
	active := canonicalPageID(s.selected) == "space"
	ui.Row().Key("sidebar-account-signed-in").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
		btn := ui.Row().Key("sidebar-account-profile").Style(style.Grow(1), style.MinWidth(0), style.Align(style.Center), style.Gap(t.Space.Rel.Tight), style.Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY), style.Radius(t.Radius.Control)).
			Role(ui.RoleButton).Focusable().AccessSelected(active).Label(handle + " · " + wsHint)
		if active {
			btn.Style(style.Background(t.Color.AccentSelection))
		} else {
			applyHoverPressBg(btn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
		}
		btn.OnClick(func() {
			s.openMySpace(spaceTabSubmissions, 0)
			s.notify()
		})
		btn.Children(func() {
			s.renderAccountAvatar(status)
			ui.Column().Style(style.Grow(1), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				ui.Text(handle).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.MinWidth(0), style.SingleLine(true))
				ui.Text(wsHint).Style(style.FontSize(t.Type.ShellDetail), style.TextColor(t.Color.FgTertiary), style.MinWidth(0), style.SingleLine(true))
			})
		})
		design.Tooltip(btn, wsHint)

		outLbl := tr("shell.account.sign_out")
		outBtn := ui.Box().Key("sidebar-account-sign-out").Style(style.Width(26), style.Height(26), style.Radius(t.Radius.Control), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
			Role(ui.RoleButton).Focusable().Label(outLbl)
		applyHoverPressBg(outBtn, style.Transparent, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
		outFg := hoverPressColor(outBtn, t.Color.FgTertiary, t.Color.FgPrimary, t.Color.FgPrimary, false)
		outBtn.OnClick(func() {
			s.signOutCommunity()
		})
		outBtn.Children(func() {
			design.Icon(remixicon.Unlink).Style(style.Width(14), style.Height(14), style.NoShrink(true), style.TextColor(outFg)).Role(ui.RoleNone)
		})
		design.Tooltip(outBtn, outLbl)
	})
}

func (s *viewState) renderDrawerCommunityBenchmarks(artifactID, preferredHW string) {
	matched := community.AggregatesForArtifact(s.ensureCommunityAggregatesLoaded(), artifactID, preferredHW)
	t, limit := design.TokensOf(), min(len(matched), 4)
	minBodyH := max(float32(52), captionLineHeight()*2+t.Space.Rel.Atomic*2+5)
	ui.Column().Key("catalog-drawer-community").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition()).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			heading(tr("models.catalog.community.heading"), 3)
			ui.Box().Style(style.Grow(1))
			inlineButton(design.ButtonGhost, tr("models.catalog.community.open_board")).OnClick(func() {
				s.modelCatalog.drawerOpen = false
				if s.downloadsUI != nil {
					s.downloadsUI.modelDrawerOpen = false
				}
				s.openLeaderboardForArtifact(artifactID)
				s.notify()
			})
		})
		ui.Column().Key("catalog-drawer-community-body").Style(style.Width(style.Fill), style.MinWidth(0), style.MinHeight(minBodyH), style.Gap(t.Space.Rel.Atomic), sizeHeightTransition()).Children(func() {
			if len(matched) == 0 {
				key := pick(s.community.aggregatesFetching, "catalog-drawer-community-loading", "catalog-drawer-community-empty")
				sunkenColumn(t.Space.Inset.ControlY, t.Space.Inset.NestedY, 0, func() {
					if s.community.aggregatesFetching {
						design.Skeleton(design.SkeletonOptions{Lines: 2, Label: tr("common.loading.detail_content")})
						return
					}
					tertiaryCaption(tr("models.catalog.community.empty"))
				}).Key(key).Style(style.MinHeight(minBodyH), style.Justify(style.Center))
				return
			}
			cardInsetWell(ui.Column().Key("catalog-drawer-community-well").Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(0))).Children(func() {
				for i := range limit {
					if i > 0 {
						cardDivider()
					}
					renderCommunityAggregateRow(matched[i])
				}
			})
		})
	})
}

func renderCommunityAggregateRow(row community.AggregateEntry) {
	t, speedText, rateText := design.TokensOf(), "—", ""
	if row.MedianTPS != nil {
		speedText = fmt.Sprintf("%.1f tok/s", *row.MedianTPS)
	}
	if row.MedianPassRate != nil {
		rateText = fmt.Sprintf(" · %.1f%%", *row.MedianPassRate*100)
	}
	key := fmt.Sprintf("comm-agg-%s-%s-%s-%s", row.ArtifactID, row.HardwareClass, row.Engine, row.ReasoningMode)
	ui.Column().Key(key).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(t.Space.Rel.Atomic), style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			ui.Text(row.HardwareClass).Style(style.FontSize(t.Type.Caption), style.FontWeight(600), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
			smBadge(row.Engine+"/"+row.Backend, design.StateNeutral, badgeSoft)
			ui.Box().Style(style.Grow(1))
			ui.Text(speedText+rateText).Style(style.FontSize(t.Type.ShellDetail), style.FontWeight(600), style.FontFeatures("tnum"), style.TextColor(t.Color.FgPrimary), style.SingleLine(true))
		})
		tertiaryCaption(fmt.Sprintf("%s@%s · %s", row.Suite, row.BundleVersion, trf("models.catalog.community.samples", "samples", row.SampleCount, "contributors", row.ContributorCount))).Style(style.SingleLine(true))
	})
}
