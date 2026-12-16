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
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/oneo-me/onevra/source/components"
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
	}
	return s.community.authStatus
}

func (s *viewState) startCommunityGitHubSignIn(c *ui.Context) {
	if s.community.signingIn {
		return
	}
	pending, err := community.StartGitHubLogin()
	if err != nil {
		s.enqueueErrorToast(trf(c, "settings.community.toast.auth_failed", "error", err.Error()))
		return
	}
	s.community.signingIn = true
	ctx := s.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	loginCtx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	authFailedMsg := tr(c, "settings.community.toast.auth_failed")
	signedInTmpl := tr(c, "settings.community.toast.signed_in")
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
			}
			s.enqueueStatusToast(strings.ReplaceAll(signedInTmpl, "{login}", status.GitHubLogin))
		})
	}()
}

func (s *viewState) signOutCommunity(c *ui.Context) {
	_ = community.Logout()
	s.recordCommunityAuthStatus(community.CurrentStatus())
	s.resetAvatarState()
	s.resetSpaceState()
	s.enqueueStatusToast(tr(c, "settings.community.toast.signed_out"))
}

func (s *viewState) settingsCommunitySection(c *ui.Context) {
	status := s.ensureCommunityAuthLoaded()
	desc := tr(c, "settings.community.signed_out_desc")
	if status.Authenticated {
		desc = trf(c, "settings.community.signed_in_desc", "login", status.GitHubLogin)
	}
	ui.Column(c.Key("settings-community-section")).FillWidth().MinWidth(0).Transition(siblingPositionTransition(c)).Children(func() {
		groupedSection(c, tr(c, "settings.group.community"), nil, func() {
			cardSettingRow(c, tr(c, "settings.community.row_title"), desc, func() {
				s.settingsCommunityButtons(c, status)
			})
		})
	})
}

func (s *viewState) settingsCommunityButtons(c *ui.Context, status community.AuthStatus) {
	t := tokens(c)
	hWrapCenter(c, t.Space.Rel.Tight, func() {
		if !status.Authenticated {
			btn := primaryActionButton(c, tr(c, "settings.community.sign_in"), s.community.signingIn).
				Disabled(s.community.signingIn)
			if !s.community.signingIn && btn.Clicked() {
				s.startCommunityGitHubSignIn(c)
			}
			return
		}
		if inlineButton(c, components.ButtonSecondary, tr(c, "settings.community.open_workspace")).Clicked() {
			s.openMySpace(spaceTabSubmissions, 0)
		}
		if inlineButton(c, components.ButtonGhost, tr(c, "settings.community.sign_out")).Clicked() {
			s.signOutCommunity(c)
		}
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

func (s *viewState) renderAccountAvatar(c *ui.Context, status community.AuthStatus) {
	t := tokens(c)
	if bmp := s.ensureAvatarLoaded(status.AvatarURL); bmp != nil {
		ui.Box(c.Key("account-avatar-img")).Size(24, 24).Shrink(0).Draw(func(p *ui.Painter, r ui.Rect) {
			p.Clip(r, r.W/2, func() { p.Image(bmp, r, ui.Cover) })
		})
		return
	}
	ui.Box(c.Key("account-avatar-fallback")).Size(24, 24).Radius(t.Radius.Full).Background(t.Color.AccentSelection).
		AlignItems(ui.Center).Justify(ui.Center).Shrink(0).Children(func() {
		ui.Text(c, accountInitial(status.GitHubLogin)).FontSize(t.Type.ShellDetail).FontWeight(700).TextColor(t.Color.Accent).SingleLine()
	})
}

func sidebarAccountWrapMinHeight(c *ui.Context) float32 {
	t := tokens(c)
	textColH := singleLineTextHeight(c, t.Type.Caption) + 1 + singleLineTextHeight(c, t.Type.ShellDetail)
	signedInRowH := max(float32(26), max(float32(24), textColH)+t.Space.Rel.Atomic*2)
	signedOutRowH := max(float32(16), singleLineTextHeight(c, t.Type.Body)) + t.Space.Rel.Tight*2
	return float32(math.Ceil(float64(max(signedInRowH, signedOutRowH) + t.Space.Rel.Atomic*2)))
}

func (s *viewState) sidebarAccountBar(c *ui.Context) {
	t := tokens(c)
	status := s.ensureCommunityAuthLoaded()
	ui.Box(c.Key("sidebar-account-wrap")).FillWidth().MinHeight(sidebarAccountWrapMinHeight(c)).
		Justify(ui.Center).Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).Children(func() {
		if !status.Authenticated {
			lbl := tr(c, pick(s.community.signingIn, "shell.account.signing_in", "shell.account.sign_in"))
			fg := t.Color.FgSecondary
			btn := ui.Row(c.Key("sidebar-account-sign-in")).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
				Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedY).Radius(t.Radius.Control).
				Role(ui.RoleButton).Focusable().Label(lbl)
			if !s.community.signingIn {
				applyHoverPressBg(btn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
				fg = hoverPressColor(btn, t.Color.FgSecondary, t.Color.FgPrimary, t.Color.FgPrimary, false)
				if btn.Clicked() {
					s.startCommunityGitHubSignIn(c)
				}
			}
			btn.Children(func() {
				sidebarIconSlot(c, func() { remixicon.Icon(c, remixicon.Globe, 15, fg, btn) })
				ui.Text(c, lbl).FontSize(t.Type.Body).TextColor(fg).Grow(1).MinWidth(0).SingleLine()
			})
			return
		}
		s.sidebarSignedInRow(c, status)
	})
}

func (s *viewState) sidebarSignedInRow(c *ui.Context, status community.AuthStatus) {
	t := tokens(c)
	handle := "@" + status.GitHubLogin
	wsHint := tr(c, "shell.account.workspace_hint")
	active := canonicalPageID(s.selected) == "space"
	ui.Row(c.Key("sidebar-account-signed-in")).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
		btn := ui.Row(c.Key("sidebar-account-profile")).Grow(1).MinWidth(0).AlignItems(ui.Center).Gap(t.Space.Rel.Tight).
			Padding(t.Space.Inset.ControlY, t.Space.Inset.NestedY).Radius(t.Radius.Control).
			Role(ui.RoleButton).Focusable().AccessSelected(active).Label(handle + " · " + wsHint)
		if active {
			btn.Background(t.Color.AccentSelection)
		} else {
			applyHoverPressBg(btn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
		}
		if btn.Clicked() {
			s.openMySpace(spaceTabSubmissions, 0)
		}
		btn.Children(func() {
			s.renderAccountAvatar(c, status)
			ui.Column(c).Grow(1).MinWidth(0).Gap(t.Space.Rel.Atomic).Children(func() {
				ui.Text(c, handle).FontSize(t.Type.Caption).FontWeight(600).TextColor(t.Color.FgPrimary).MinWidth(0).SingleLine()
				ui.Text(c, wsHint).FontSize(t.Type.ShellDetail).TextColor(t.Color.FgTertiary).MinWidth(0).SingleLine()
			})
		})
		studioTooltip(c, btn, wsHint)

		outLbl := tr(c, "shell.account.sign_out")
		outBtn := ui.Box(c.Key("sidebar-account-sign-out")).Size(26, 26).Radius(t.Radius.Control).
			AlignItems(ui.Center).Justify(ui.Center).Shrink(0).
			Role(ui.RoleButton).Focusable().Label(outLbl)
		applyHoverPressBg(outBtn, ui.Color{}, t.Color.SurfaceHover, t.Color.SurfacePressed, false)
		outFg := hoverPressColor(outBtn, t.Color.FgTertiary, t.Color.FgPrimary, t.Color.FgPrimary, false)
		if outBtn.Clicked() {
			s.signOutCommunity(c)
		}
		outBtn.Children(func() { remixicon.Icon(c, remixicon.Unlink, 14, outFg, outBtn) })
		studioTooltip(c, outBtn, outLbl)
	})
}

func (s *viewState) renderDrawerCommunityBenchmarks(c *ui.Context, artifactID, preferredHW string) {
	all := s.ensureCommunityAggregatesLoaded()
	matched := community.AggregatesForArtifact(all, artifactID, preferredHW)
	t := tokens(c)
	limit := min(len(matched), 4)
	minBodyH := max(float32(52), captionLineHeight(c)*2+t.Space.Rel.Atomic*2+5)
	ui.Column(c.Key("catalog-drawer-community")).FillWidth().MinWidth(0).Gap(t.Space.Rel.Atomic).
		Transition(sizeHeightTransition(c)).Children(func() {
		ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(t.Space.Rel.Tight).Children(func() {
			heading(c, tr(c, "models.catalog.community.heading"), 3)
			ui.Box(c).Grow(1)
			if inlineButton(c, components.ButtonGhost, tr(c, "models.catalog.community.open_board")).Clicked() {
				s.modelCatalog.drawerOpen = false
				if s.downloadsUI != nil {
					s.downloadsUI.modelDrawerOpen = false
				}
				s.openLeaderboardForArtifact(artifactID)
			}
		})
		ui.Column(c.Key("catalog-drawer-community-body")).FillWidth().MinWidth(0).MinHeight(minBodyH).Gap(t.Space.Rel.Atomic).
			Transition(sizeHeightTransition(c)).Children(func() {
			if len(matched) == 0 {
				if s.community.aggregatesFetching {
					sunkenColumn(c.Key("catalog-drawer-community-loading"), t.Space.Inset.ControlY, t.Space.Inset.NestedY, 0, func() {
						components.Skeleton(c, components.SkeletonOptions{Lines: 2, Label: tr(c, "common.loading.detail_content")})
					}).MinHeight(minBodyH).Justify(ui.Center)
					return
				}
				sunkenColumn(c.Key("catalog-drawer-community-empty"), t.Space.Inset.ControlY, t.Space.Inset.NestedY, 0, func() {
					tertiaryCaption(c, tr(c, "models.catalog.community.empty"))
				}).MinHeight(minBodyH).Justify(ui.Center)
				return
			}
			for i := range limit {
				renderCommunityAggregateRow(c, matched[i])
			}
		})
	})
}

func renderCommunityAggregateRow(c *ui.Context, row community.AggregateEntry) {
	t := tokens(c)
	speedText := "—"
	if row.MedianTPS != nil {
		speedText = fmt.Sprintf("%.1f tok/s", *row.MedianTPS)
	}
	rateText := ""
	if row.MedianPassRate != nil {
		rateText = fmt.Sprintf(" · %.1f%%", *row.MedianPassRate*100)
	}
	key := fmt.Sprintf("comm-agg-%s-%s-%s-%s", row.ArtifactID, row.HardwareClass, row.Engine, row.ReasoningMode)
	sunkenColumn(c.Key(key), t.Space.Inset.ControlY, t.Space.Inset.NestedY, t.Space.Rel.Atomic, func() {
		ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(t.Space.Rel.Atomic).Children(func() {
			ui.Text(c, row.HardwareClass).FontSize(t.Type.Caption).FontWeight(600).TextColor(t.Color.FgPrimary).SingleLine()
			smBadge(c, row.Engine+"/"+row.Backend, stateNeutral, badgeSoft)
			ui.Box(c).Grow(1)
			ui.Text(c, speedText+rateText).FontSize(t.Type.ShellDetail).FontWeight(600).FontFeatures("tnum").TextColor(t.Color.FgPrimary).SingleLine()
		})
		tertiaryCaption(c, fmt.Sprintf("%s@%s · %s", row.Suite, row.BundleVersion, trf(c, "models.catalog.community.samples", "samples", row.SampleCount, "contributors", row.ContributorCount))).SingleLine()
	})
}
