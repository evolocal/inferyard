package pages

import (
	"fmt"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"inferyard/internal/community"
	"inferyard/studio/internal/design"
	"inferyard/studio/internal/dots"
	remixicon "inferyard/studio/internal/icons/kubai"
)

type imageLightboxItem struct {
	Key         string
	Filename    string
	SizeBytes   int64
	Width       int
	Height      int
	Data        []byte
	Bitmap      *ui.Bitmap
	StoragePath string
}

type imageLightboxState struct {
	open      bool
	fromDraft bool
	items     []imageLightboxItem
	index     int
}

func (s *viewState) closeImageLightbox() {
	s.imageLightbox.open = false
	s.imageLightbox.fromDraft = false
	s.imageLightbox.items = nil
	s.imageLightbox.index = 0
}

func (s *viewState) openDraftAttachmentLightbox(index int) {
	atts := s.feedbackDialog.attachments
	if len(atts) == 0 {
		return
	}
	if index < 0 || index >= len(atts) {
		index = 0
	}
	items := make([]imageLightboxItem, 0, len(atts))
	for i := range atts {
		att := &atts[i]
		items = append(items, imageLightboxItem{
			Key:       fmt.Sprintf("draft-%d", att.id),
			Filename:  att.upload.Filename,
			SizeBytes: int64(len(att.upload.Data)),
			Width:     att.upload.Width,
			Height:    att.upload.Height,
			Data:      att.upload.Data,
		})
	}
	s.imageLightbox = imageLightboxState{
		open:      true,
		fromDraft: true,
		items:     items,
		index:     index,
	}
}

func (s *viewState) openSpaceAttachmentLightbox(attachments []community.FeedbackAttachment, index int) {
	if len(attachments) == 0 {
		return
	}
	if index < 0 || index >= len(attachments) {
		index = 0
	}
	items := make([]imageLightboxItem, 0, len(attachments))
	for _, att := range attachments {
		w, h := 0, 0
		if att.Width != nil {
			w = *att.Width
		}
		if att.Height != nil {
			h = *att.Height
		}
		items = append(items, imageLightboxItem{
			Key:         att.Path,
			Filename:    att.Filename,
			SizeBytes:   att.SizeBytes,
			Width:       w,
			Height:      h,
			StoragePath: att.Path,
		})
	}
	s.imageLightbox = imageLightboxState{
		open:      true,
		fromDraft: false,
		items:     items,
		index:     index,
	}
}

func (s *viewState) resolveLightboxBitmap(item *imageLightboxItem) (bmp *ui.Bitmap, loading, failed bool) {
	if item.StoragePath != "" {
		ent := s.ensureSpaceAttachmentLoaded(item.StoragePath)
		if ent == nil {
			return nil, false, true
		}
		if ent.loading {
			return nil, true, false
		}
		if ent.failed {
			return nil, false, true
		}
		if item.Bitmap == nil && len(ent.data) > 0 {
			if decoded, err := ui.DecodeBitmap(ent.data); err == nil {
				item.Bitmap = decoded
			}
		}
		if item.Bitmap != nil {
			return item.Bitmap, false, false
		}
		return ent.thumb, false, ent.thumb == nil
	}
	if item.Bitmap == nil && len(item.Data) > 0 {
		if decoded, err := ui.DecodeBitmap(item.Data); err == nil {
			item.Bitmap = decoded
		}
	}
	return item.Bitmap, false, item.Bitmap == nil
}

func (s *viewState) stepImageLightbox(delta int) {
	lb := &s.imageLightbox
	if len(lb.items) <= 1 {
		return
	}
	next := (lb.index + delta + len(lb.items)) % len(lb.items)
	lb.index = next
	s.notify()
}

func (s *viewState) renderImageLightboxDialog() {
	lb := &s.imageLightbox
	if !lb.open || len(lb.items) == 0 {
		return
	}
	if lb.index < 0 || lb.index >= len(lb.items) {
		lb.index = 0
	}
	item := &lb.items[lb.index]
	winSize := currentWindowSize()
	modalW := min(float32(920), max(float32(360), winSize.Width-64))
	stageH := min(float32(520), max(float32(240), winSize.Height-240))

	openSig := bindSignal(&lb.open, true, func(isOpen bool) {
		if !isOpen {
			s.closeImageLightbox()
		}
	})
	closeLB := func() {
		openSig.Set(false)
		s.closeImageLightbox()
		s.notify()
	}

	title := item.Filename
	if title == "" {
		title = tr("feedback.attachments.lightbox_title")
	}

	studioDialogSig(openSig, design.DialogOptions{Label: title}, modalW, func(panel ui.Element) {
		panel.Key("image-lightbox-dialog")
		if len(lb.items) > 1 {
			panel.OverlayShortcut(0, ui.KeyLeft, func() { s.stepImageLightbox(-1) })
			panel.OverlayShortcut(0, ui.KeyRight, func() { s.stepImageLightbox(1) })
		}
		design.DialogScrollScaffold("image-lightbox-scroll",
			func() { s.renderImageLightboxHeader(lb, item, title, closeLB) },
			func() { s.renderImageLightboxStage(item, stageH) },
			func() { s.renderImageLightboxFooter(lb, closeLB) },
		)
	})
}

func (s *viewState) renderImageLightboxHeader(lb *imageLightboxState, item *imageLightboxItem, title string, closeLB func()) {
	t := design.TokensOf()
	hCenter(t.Space.Rel.Tight, func() {
		truncText(title, t.Type.CardTitle, 600, t.Color.FgPrimary, false)
		if len(lb.items) > 1 {
			smBadge(fmt.Sprintf("%d / %d", lb.index+1, len(lb.items)), design.StateNeutral, badgeSoft)
		}
		if meta := formatLightboxMeta(item); meta != "" {
			tertiaryCaption(meta).Style(style.FontFeatures("tnum"), style.NoShrink(true), style.SingleLine(true))
		}
		ui.Spacer()
		outlineIconButton(remixicon.X, tr("common.close")).Key("image-lightbox-close-icon").OnClick(closeLB)
	}).Style(style.Width(style.Fill), style.MinWidth(0))
}

func (s *viewState) renderImageLightboxStage(item *imageLightboxItem, stageH float32) {
	t := design.TokensOf()
	bmp, loading, failed := s.resolveLightboxBitmap(item)
	design.ApplyMaterial(
		ui.Box().Key("image-lightbox-stage").Style(
			style.Width(style.Fill),
			style.Height(stageH),
			style.Radius(t.Radius.Control),
			style.Align(style.Center),
			style.Justify(style.Center),
			style.Padding(t.Space.Inset.NestedX),
			style.Gap(t.Space.Rel.Tight),
			style.Overflow(style.Clip),
		),
		design.MaterialSunken,
	).Children(func() {
		switch {
		case bmp != nil:
			ui.Box().Key("image-lightbox-canvas").Style(style.Width(style.Fill), style.Height(style.Fill)).Draw(func(p *ui.Painter, r ui.Rect) {
				p.Image(bmp, r, ui.Contain)
			})
		case loading:
			hCenter(t.Space.Rel.Tight, func() {
				design.DotLoader(dots.PatternOrbit, 16, t.Color.Accent, tr("feedback.attachments.loading"))
				secondaryCaption(tr("feedback.attachments.loading"))
			})
		case failed:
			vStack(t.Space.Rel.Tight, func() {
				secondaryCaption(tr("feedback.attachments.load_failed"))
				if item.StoragePath != "" {
					inlineButton(design.ButtonSecondary, tr("common.retry")).Key("image-lightbox-retry").OnClick(func() {
						s.retrySpaceAttachmentLoad(item.StoragePath)
					})
				}
			}).Style(style.Align(style.Center))
		}
	})
}

func (s *viewState) renderImageLightboxFooter(lb *imageLightboxState, closeLB func()) {
	outlineButton(tr("common.close")).Key("image-lightbox-close").OnClick(closeLB)
	ui.Spacer()
	if len(lb.items) > 1 {
		leadingIconButton(design.ButtonSecondary, remixicon.ArrowLeft, tr("feedback.attachments.prev")).
			Key("image-lightbox-prev").
			OnClick(func() { s.stepImageLightbox(-1) })
		trailingIconButton(design.ButtonSecondary, tr("feedback.attachments.next"), remixicon.ArrowRight).
			Key("image-lightbox-next").
			OnClick(func() { s.stepImageLightbox(1) })
	}
}

func formatLightboxMeta(item *imageLightboxItem) string {
	switch {
	case item.Width > 0 && item.Height > 0 && item.SizeBytes > 0:
		return fmt.Sprintf("%d × %d · %s", item.Width, item.Height, formatAttachmentSize(item.SizeBytes))
	case item.Width > 0 && item.Height > 0:
		return fmt.Sprintf("%d × %d", item.Width, item.Height)
	case item.SizeBytes > 0:
		return formatAttachmentSize(item.SizeBytes)
	default:
		return ""
	}
}
