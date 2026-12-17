package pages

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"inferyard/internal/community"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
)

const spaceAttachmentCacheMax = 60

type spaceAttachmentCacheEntry struct {
	loading bool
	failed  bool
	data    []byte
	thumb   *ui.Bitmap
	full    *ui.Bitmap
}

func (s *viewState) ensureSpaceAttachmentLoaded(storagePath string) *spaceAttachmentCacheEntry {
	key := strings.TrimSpace(storagePath)
	if key == "" {
		return nil
	}
	sp := &s.community.space
	if sp.attachmentCache == nil {
		sp.attachmentCache = map[string]*spaceAttachmentCacheEntry{}
	}
	if ent, ok := sp.attachmentCache[key]; ok {
		return ent
	}
	if s.communityNetworkDisabled() {
		return nil
	}
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || auth.UserID == "" {
		return nil
	}
	pruneSpaceAttachmentCache(sp)
	ent := &spaceAttachmentCacheEntry{loading: true}
	sp.attachmentCache[key] = ent
	sp.attachmentCacheOrder = append(sp.attachmentCacheOrder, key)

	uid := auth.UserID
	epoch := sp.epoch
	baseCtx := s.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	go func() {
		reqCtx, cancel := context.WithTimeout(baseCtx, 30*time.Second)
		defer cancel()
		raw, _, err := community.FetchMyFeedbackAttachment(reqCtx, key, community.SpaceRequestOptions{
			ExpectedUserID: uid,
		})
		var thumb *ui.Bitmap
		if err == nil && len(raw) > 0 {
			thumb, err = ui.DecodeBitmapScaled(raw, feedbackThumbMaxSide)
		}
		s.updateViewIfActive(func() {
			if !s.spaceStateMatches(uid, epoch) {
				return
			}
			cur := &s.community.space
			if cur.attachmentCache == nil {
				return
			}
			entry, ok := cur.attachmentCache[key]
			if !ok {
				return
			}
			entry.loading = false
			if err != nil || thumb == nil {
				entry.failed = true
				return
			}
			entry.failed = false
			entry.data = raw
			entry.thumb = thumb
		})
	}()
	return ent
}

func pruneSpaceAttachmentCache(sp *spaceUIState) {
	for len(sp.attachmentCache) >= spaceAttachmentCacheMax && len(sp.attachmentCacheOrder) > 0 {
		oldest := sp.attachmentCacheOrder[0]
		sp.attachmentCacheOrder = sp.attachmentCacheOrder[1:]
		if ent, ok := sp.attachmentCache[oldest]; ok && !ent.loading {
			delete(sp.attachmentCache, oldest)
		}
	}
}

func (s *viewState) retrySpaceAttachmentLoad(storagePath string) {
	key := strings.TrimSpace(storagePath)
	if key == "" {
		return
	}
	if s.community.space.attachmentCache != nil {
		delete(s.community.space.attachmentCache, key)
	}
	s.ensureSpaceAttachmentLoaded(key)
	s.notify()
}

func (s *viewState) renderSpaceFeedbackAttachments(_ *spaceUIState, cardKey string, attachments []community.FeedbackAttachment) {
	t := tokens()
	ui.Row().Key(cardKey+"-attachments").Style(
		style.Width(style.Fill),
		style.Wrap(true),
		style.Gap(t.Space.Rel.Tight),
	).Children(func() {
		for i, att := range attachments {
			s.renderSpaceFeedbackAttachmentTile(cardKey, attachments, att, i)
		}
	})
}

func (s *viewState) renderSpaceFeedbackAttachmentTile(
	cardKey string,
	all []community.FeedbackAttachment,
	att community.FeedbackAttachment,
	index int,
) {
	t := tokens()
	ent := s.ensureSpaceAttachmentLoaded(att.Path)
	tileKey := fmt.Sprintf("%s-att-%d", cardKey, index)

	ui.Column().Key(tileKey).Style(
		style.Width(120),
		style.Padding(t.Space.Scale.S1),
		style.Gap(t.Space.Rel.Atomic),
		style.Radius(t.Radius.Control),
		style.Background(t.Color.Sunken),
		style.BorderWidth(1),
		style.BorderColor(t.Color.BorderSubtle),
	).Children(func() {
		switch {
		case ent != nil && ent.thumb != nil:
			bmp := ent.thumb
			ui.ButtonBase().Key(tileKey+"-btn").
				Style(
					style.Width(style.Fill),
					style.Height(72),
					style.Radius(t.Radius.SM),
					style.Background(t.Color.Canvas),
					style.Overflow(style.Clip),
					style.Cursor(style.CursorZoomIn),
				).
				Label(trf("feedback.attachments.preview_aria", "name", att.Filename)).
				OnClick(func() {
					s.openSpaceAttachmentLightbox(all, index)
					s.notify()
				}).
				Draw(func(p *ui.Painter, r ui.Rect) {
					p.Image(bmp, r, ui.Contain)
				})
		case ent != nil && ent.failed:
			ui.Box().Key(tileKey+"-failed").Style(
				style.Width(style.Fill),
				style.Height(72),
				style.Radius(t.Radius.SM),
				style.Background(t.Color.Canvas),
				style.Align(style.Center),
				style.Justify(style.Center),
			).Children(func() {
				inlineButton(design.ButtonGhost, tr("common.retry")).Key(tileKey + "-retry").OnClick(func() {
					s.retrySpaceAttachmentLoad(att.Path)
				})
			})
		default:
			ui.Box().Key(tileKey+"-loading").Style(
				style.Width(style.Fill),
				style.Height(72),
				style.Radius(t.Radius.SM),
				style.Background(t.Color.Canvas),
				style.Align(style.Center),
				style.Justify(style.Center),
			).Children(func() {
				dotLoader(dots.PatternOrbit, 14, t.Color.Accent, tr("feedback.attachments.loading"))
			})
		}

		ui.Text(att.Filename).Style(
			style.FontSize(t.Type.ShellDetail),
			style.TextColor(t.Color.FgSecondary),
			style.SingleLine(true),
		)
	})
}
