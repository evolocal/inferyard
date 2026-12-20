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

const (
	spaceAttachmentCacheMax            = 60
	spaceAttachmentAutoLoadTicketLimit = 6
	spaceAttachmentMaxConcurrent       = 4
	spaceAttachmentMaxManualTickets    = 13
)

type spaceAttachmentCacheEntry struct {
	loading  bool
	queued   bool
	failed   bool
	data     []byte
	thumb    *ui.Bitmap
	lastUsed uint64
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
		sp.attachmentUseSeq++
		ent.lastUsed = sp.attachmentUseSeq
		return ent
	}
	if s.communityNetworkDisabled() {
		return nil
	}
	auth := s.ensureCommunityAuthLoaded()
	if !auth.Authenticated || auth.UserID == "" {
		return nil
	}
	if !pruneSpaceAttachmentCache(sp) {
		return nil
	}
	sp.attachmentUseSeq++
	ent := &spaceAttachmentCacheEntry{loading: true, lastUsed: sp.attachmentUseSeq}
	sp.attachmentCache[key] = ent
	sp.attachmentCacheOrder = append(sp.attachmentCacheOrder, key)
	s.enqueueSpaceAttachmentFetch(key, auth.UserID, sp.epoch)
	return ent
}

func (s *viewState) enqueueSpaceAttachmentFetch(key, uid string, epoch uint64) {
	sp := &s.community.space
	if sp.attachmentInFlight < spaceAttachmentMaxConcurrent {
		s.startSpaceAttachmentFetch(key, uid, epoch)
		return
	}
	if ent, ok := sp.attachmentCache[key]; ok && !ent.queued {
		ent.queued = true
		sp.attachmentQueue = append(sp.attachmentQueue, key)
	}
}

func (s *viewState) drainSpaceAttachmentQueue(uid string, epoch uint64) {
	sp := &s.community.space
	for sp.attachmentInFlight < spaceAttachmentMaxConcurrent && len(sp.attachmentQueue) > 0 {
		nextKey := sp.attachmentQueue[0]
		sp.attachmentQueue = sp.attachmentQueue[1:]
		ent, ok := sp.attachmentCache[nextKey]
		if !ok || !ent.loading || !ent.queued {
			continue
		}
		ent.queued = false
		s.startSpaceAttachmentFetch(nextKey, uid, epoch)
	}
}

func (s *viewState) startSpaceAttachmentFetch(key, uid string, epoch uint64) {
	sp := &s.community.space
	sp.attachmentInFlight++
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
			if cur.attachmentInFlight > 0 {
				cur.attachmentInFlight--
			}
			if cur.attachmentCache != nil {
				if entry, ok := cur.attachmentCache[key]; ok {
					entry.loading = false
					if err != nil || thumb == nil {
						entry.failed = true
					} else {
						entry.failed = false
						entry.data = raw
						entry.thumb = thumb
					}
				}
			}
			s.drainSpaceAttachmentQueue(uid, epoch)
		})
	}()
}

func markSpaceTicketAttachmentsLoaded(sp *spaceUIState, ticketID int64) {
	if sp.loadedAttachments == nil {
		sp.loadedAttachments = map[int64]bool{}
	}
	if sp.loadedAttachments[ticketID] {
		return
	}
	sp.loadedAttachments[ticketID] = true
	sp.loadedAttachmentsOrder = append(sp.loadedAttachmentsOrder, ticketID)
	for len(sp.loadedAttachments) > spaceAttachmentMaxManualTickets && len(sp.loadedAttachmentsOrder) > 0 {
		oldest := sp.loadedAttachmentsOrder[0]
		sp.loadedAttachmentsOrder = sp.loadedAttachmentsOrder[1:]
		delete(sp.loadedAttachments, oldest)
		cancelQueuedSpaceAttachmentsForTicket(sp, oldest)
	}
}

func cancelQueuedSpaceAttachmentsForTicket(sp *spaceUIState, ticketID int64) {
	if sp.attachmentCache == nil {
		return
	}
	for _, ticket := range sp.tickets {
		if ticket.ID != ticketID {
			continue
		}
		for _, att := range ticket.Attachments {
			if ent, ok := sp.attachmentCache[att.Path]; ok && ent.queued {
				deleteSpaceAttachmentCacheKey(sp, att.Path)
			}
		}
		break
	}
}

func pruneSpaceAttachmentCache(sp *spaceUIState) bool {
	if len(sp.attachmentCache) < spaceAttachmentCacheMax {
		return true
	}
	// Compact any stale keys first while preserving order of all live entries (including loading ones).
	kept := sp.attachmentCacheOrder[:0]
	for _, key := range sp.attachmentCacheOrder {
		if _, ok := sp.attachmentCache[key]; ok {
			kept = append(kept, key)
		}
	}
	sp.attachmentCacheOrder = kept

	for len(sp.attachmentCache) >= spaceAttachmentCacheMax {
		evictIdx := -1
		var minUsed uint64
		for i, key := range sp.attachmentCacheOrder {
			ent, ok := sp.attachmentCache[key]
			if !ok || ent.loading {
				continue
			}
			if evictIdx == -1 || ent.lastUsed < minUsed {
				evictIdx = i
				minUsed = ent.lastUsed
			}
		}
		if evictIdx < 0 {
			return false
		}
		evictKey := sp.attachmentCacheOrder[evictIdx]
		delete(sp.attachmentCache, evictKey)
		sp.attachmentCacheOrder = append(sp.attachmentCacheOrder[:evictIdx], sp.attachmentCacheOrder[evictIdx+1:]...)
	}
	return len(sp.attachmentCache) < spaceAttachmentCacheMax
}

func deleteSpaceAttachmentCacheKey(sp *spaceUIState, key string) {
	if sp.attachmentCache != nil {
		delete(sp.attachmentCache, key)
	}
	if len(sp.attachmentCacheOrder) > 0 {
		kept := sp.attachmentCacheOrder[:0]
		for _, k := range sp.attachmentCacheOrder {
			if k != key {
				kept = append(kept, k)
			}
		}
		sp.attachmentCacheOrder = kept
	}
	if len(sp.attachmentQueue) > 0 {
		kept := sp.attachmentQueue[:0]
		for _, k := range sp.attachmentQueue {
			if k != key {
				kept = append(kept, k)
			}
		}
		sp.attachmentQueue = kept
	}
}

func (s *viewState) retrySpaceAttachmentLoad(storagePath string) {
	key := strings.TrimSpace(storagePath)
	if key == "" {
		return
	}
	sp := &s.community.space
	if sp.attachmentCache != nil {
		if ent, ok := sp.attachmentCache[key]; ok && ent.loading {
			return
		}
		deleteSpaceAttachmentCacheKey(sp, key)
	}
	s.ensureSpaceAttachmentLoaded(key)
	s.notify()
}

func (s *viewState) renderSpaceFeedbackAttachments(_ *spaceUIState, cardKey string, attachments []community.FeedbackAttachment) {
	t := design.TokensOf()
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
	t := design.TokensOf()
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
				design.DotLoader(dots.PatternOrbit, 14, t.Color.Accent, tr("feedback.attachments.loading"))
			})
		}

		ui.Text(att.Filename).Style(
			style.FontSize(t.Type.ShellDetail),
			style.TextColor(t.Color.FgSecondary),
			style.SingleLine(true),
		)
	})
}
