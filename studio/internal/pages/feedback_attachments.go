package pages

import (
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	_ "golang.org/x/image/webp"

	"inferyard/internal/community"
	"inferyard/studio/internal/design"
	remixicon "inferyard/studio/internal/icons/kubai"
)

const (
	feedbackThumbMaxSide         = 240
	feedbackCaptureRecedeSettle  = 260 * time.Millisecond
	feedbackClipboardJPEGFormat  = transfer.Format("image/jpeg")
	feedbackClipboardWebPFormat  = transfer.Format("image/webp")
)

type feedbackDraftAttachment struct {
	id     uint64
	upload community.FeedbackAttachmentUpload
	thumb  *ui.Bitmap
	full   *ui.Bitmap
}

func (s *viewState) canCaptureWindow() bool {
	return s.win != nil || s.captureWindow != nil
}

func feedbackAttachmentErrorText(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, community.ErrTooManyScreenshots):
		return trf("feedback.attachments.error.limit", "max", community.MaxFeedbackAttachments)
	case errors.Is(err, community.ErrScreenshotTooLarge):
		return tr("feedback.attachments.error.too_large")
	case errors.Is(err, community.ErrInvalidScreenshot):
		return tr("feedback.attachments.error.invalid")
	default:
		return tr("feedback.attachments.error.read_failed")
	}
}

func (s *viewState) appendFeedbackDraftAttachment(upload community.FeedbackAttachmentUpload) error {
	thumb, err := ui.DecodeBitmapScaled(upload.Data, feedbackThumbMaxSide)
	if err != nil || thumb == nil {
		return community.ErrInvalidScreenshot
	}
	st := &s.feedbackDialog
	st.attachSeq++
	st.attachments = append(st.attachments, feedbackDraftAttachment{
		id:     st.attachSeq,
		upload: upload,
		thumb:  thumb,
	})
	return nil
}

func (s *viewState) addFeedbackAttachmentBytes(filename string, raw []byte) bool {
	st := &s.feedbackDialog
	if len(st.attachments) >= community.MaxFeedbackAttachments {
		st.attachErr = trf("feedback.attachments.error.limit", "max", community.MaxFeedbackAttachments)
		return false
	}
	upload, err := community.ValidateFeedbackAttachment(filename, raw)
	if err == nil {
		err = s.appendFeedbackDraftAttachment(upload)
	}
	if err != nil {
		st.attachErr = feedbackAttachmentErrorText(err)
		return false
	}
	st.attachErr = ""
	return true
}

func (s *viewState) addFeedbackAttachmentFiles(paths []string) bool {
	st := &s.feedbackDialog
	added := 0
	firstErr := ""
	recordErr := func(msg string) {
		if firstErr == "" {
			firstErr = msg
		}
	}
	for _, p := range paths {
		if len(st.attachments) >= community.MaxFeedbackAttachments {
			recordErr(trf("feedback.attachments.error.limit", "max", community.MaxFeedbackAttachments))
			break
		}
		upload, err := community.LoadFeedbackAttachmentFile(p)
		if err == nil {
			err = s.appendFeedbackDraftAttachment(upload)
		}
		if err != nil {
			recordErr(feedbackAttachmentErrorText(err))
			continue
		}
		added++
	}
	st.attachErr = firstErr
	return added > 0
}

func (s *viewState) removeFeedbackAttachment(id uint64) {
	st := &s.feedbackDialog
	filtered := st.attachments[:0]
	for _, att := range st.attachments {
		if att.id != id {
			filtered = append(filtered, att)
		}
	}
	st.attachments = filtered
	if len(st.attachments) < community.MaxFeedbackAttachments {
		st.attachErr = ""
	}
}

func (s *viewState) pickFeedbackScreenshots() {
	st := &s.feedbackDialog
	if st.submitting || st.capturingWindow || len(st.attachments) >= community.MaxFeedbackAttachments {
		return
	}
	open := s.openDialog
	if open == nil {
		if s.win == nil {
			return
		}
		open = mygo.Dialog.Open
	}
	seq := st.submitSeq
	options := mygo.OpenDialogOptions{
		Parent:   s.win,
		Title:    tr("feedback.attachments.pick_title"),
		Multiple: true,
		Filters: []mygo.FileFilter{{
			Name:       tr("feedback.attachments.filter_name"),
			Extensions: []string{"png", "jpg", "jpeg", "webp"},
		}},
	}
	apply := func(paths []string, err error) {
		if !s.feedbackDialog.open || s.feedbackDialog.submitSeq != seq {
			return
		}
		if err != nil {
			s.feedbackDialog.attachErr = tr("feedback.attachments.error.read_failed")
			return
		}
		if len(paths) > 0 {
			s.addFeedbackAttachmentFiles(paths)
		}
	}
	if s.win == nil && s.updateWindow == nil {
		paths, err := open(options)
		apply(paths, err)
		s.notify()
		return
	}
	go func() {
		paths, err := open(options)
		s.updateViewIfActive(func() { apply(paths, err) })
	}()
}

func (s *viewState) readFeedbackClipboard(c *ui.Context) ([]byte, []string) {
	if s.readClipboardImage != nil {
		return s.readClipboardImage()
	}
	if c != nil {
		cb := c.Clipboard()
		formats := cb.Formats()
		for _, f := range []transfer.Format{transfer.PNG, feedbackClipboardJPEGFormat, feedbackClipboardWebPFormat} {
			if slices.Contains(formats, f) {
				if raw, err := cb.Data(f).Read(f); err == nil && len(raw) > 0 {
					return raw, nil
				}
			}
		}
		if slices.Contains(formats, transfer.FileList) || slices.Contains(formats, transfer.URIList) {
			if paths, err := cb.Data(transfer.FileList, transfer.URIList).Files(); err == nil && len(paths) > 0 {
				return nil, paths
			}
		}
		return nil, nil
	}
	if s.win != nil {
		if raw := mygo.Clipboard.ReadImage(); len(raw) > 0 {
			return raw, nil
		}
		if paths, err := mygo.Clipboard.ReadFiles(); err == nil && len(paths) > 0 {
			return nil, paths
		}
	}
	return nil, nil
}

func filterFeedbackImagePaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		switch strings.ToLower(filepath.Ext(strings.TrimSpace(p))) {
		case ".png", ".jpg", ".jpeg", ".webp":
			out = append(out, p)
		}
	}
	return out
}

func (s *viewState) handleFeedbackTextPaste(_ string) bool {
	st := &s.feedbackDialog
	if !st.open || st.submitting || st.capturingWindow {
		return false
	}
	imgBytes, paths := s.readFeedbackClipboard(safeCurrentContext())
	if len(imgBytes) > 0 {
		st.attachSeq++
		s.addFeedbackAttachmentBytes(fmt.Sprintf("clipboard-%d.png", st.attachSeq), imgBytes)
		s.notify()
		return true
	}
	if imgPaths := filterFeedbackImagePaths(paths); len(imgPaths) > 0 {
		s.addFeedbackAttachmentFiles(imgPaths)
		s.notify()
		return true
	}
	return false
}

func (s *viewState) pasteFeedbackFromToolbar(c *ui.Context) {
	st := &s.feedbackDialog
	if !st.open || st.submitting || st.capturingWindow || len(st.attachments) >= community.MaxFeedbackAttachments {
		return
	}
	imgBytes, paths := s.readFeedbackClipboard(c)
	switch {
	case len(imgBytes) > 0:
		st.attachSeq++
		s.addFeedbackAttachmentBytes(fmt.Sprintf("clipboard-%d.png", st.attachSeq), imgBytes)
	case len(paths) > 0:
		s.addFeedbackAttachmentFiles(paths)
	default:
		st.attachErr = tr("feedback.attachments.error.clipboard_empty")
	}
	s.notify()
}

func (s *viewState) captureFeedbackWindow() {
	st := &s.feedbackDialog
	if !st.open || st.submitting || st.capturingWindow || len(st.attachments) >= community.MaxFeedbackAttachments || !s.canCaptureWindow() {
		return
	}
	st.capturingWindow = true
	st.attachErr = ""
	st.dragOver = false
	st.captureSeq++
	capSeq, submitSeq := st.captureSeq, st.submitSeq
	s.notify()

	finish := func(raw []byte, err error) {
		if s.feedbackDialog.captureSeq != capSeq || s.feedbackDialog.submitSeq != submitSeq || !s.feedbackDialog.open {
			return
		}
		s.feedbackDialog.capturingWindow = false
		if err != nil || len(raw) == 0 {
			s.feedbackDialog.attachErr = tr("feedback.attachments.error.capture_failed")
			return
		}
		s.feedbackDialog.attachSeq++
		s.addFeedbackAttachmentBytes(fmt.Sprintf("studio-window-%d.png", s.feedbackDialog.attachSeq), raw)
	}

	if hook := s.captureWindow; hook != nil {
		if s.win == nil && s.updateWindow == nil {
			raw, err := hook()
			finish(raw, err)
			s.notify()
			return
		}
		go func() {
			raw, err := hook()
			s.updateViewIfActive(func() { finish(raw, err) })
		}()
		return
	}

	win := s.win
	baseCtx := s.ctx
	go func() {
		timer := time.NewTimer(feedbackCaptureRecedeSettle)
		if baseCtx != nil {
			select {
			case <-timer.C:
			case <-baseCtx.Done():
				timer.Stop()
				return
			}
		} else {
			<-timer.C
		}
		raw, err := win.CapturePage()
		s.updateViewIfActive(func() { finish(raw, err) })
	}()
}

func (s *viewState) bindFeedbackDropHandlers(panel ui.Element, active bool) {
	if !active {
		return
	}
	setDrag := func(over bool) {
		if s.feedbackDialog.dragOver != over {
			s.feedbackDialog.dragOver = over
			s.notify()
		}
	}
	panel.OnFileDragOver(setDrag).OnFileDrop(func(files []string) {
		s.feedbackDialog.dragOver = false
		if len(files) > 0 {
			s.addFeedbackAttachmentFiles(files)
		}
		s.notify()
	}).OnDataDragOver(func(_ transfer.Offer, over bool) {
		setDrag(over)
	}).OnDataDrop(transfer.DropOptions{
		Formats:    []transfer.Format{transfer.PNG, transfer.FileList, transfer.URIList},
		Operations: transfer.Copy,
	}, func(drop transfer.Drop) {
		s.feedbackDialog.dragOver = false
		if raw, err := drop.Data.Read(transfer.PNG); err == nil && len(raw) > 0 {
			s.feedbackDialog.attachSeq++
			s.addFeedbackAttachmentBytes(fmt.Sprintf("dropped-%d.png", s.feedbackDialog.attachSeq), raw)
		} else if paths, err := drop.Data.Files(); err == nil && len(paths) > 0 {
			s.addFeedbackAttachmentFiles(paths)
		}
		s.notify()
	})
}

func (s *viewState) renderFeedbackAttachmentsSection(st *feedbackDialogState) {
	c := ui.Current()
	t := tokens()
	busy := st.submitting || st.capturingWindow
	atLimit := len(st.attachments) >= community.MaxFeedbackAttachments

	vStack(t.Space.Rel.Tight, func() {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Tight)).Children(func() {
			hCenter(t.Space.Rel.Atomic, func() {
				secondaryCaption(tr("feedback.attachments.label")).Style(style.FontWeight(600), style.SingleLine(true))
				captionNum(fmt.Sprintf("%d / %d", len(st.attachments), community.MaxFeedbackAttachments)).Style(style.NoShrink(true))
			})
			ui.Spacer()
			ui.Row().Style(style.Wrap(true), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
				sizedIconLabelButton(design.ButtonSecondary, sizeSM, buttonIconLeading, remixicon.Plus, tr("feedback.attachments.add")).
					Key("feedback-attach-add").
					Disabled(busy || atLimit || !s.canBrowse()).
					OnClick(func() { s.pickFeedbackScreenshots() })
				sizedIconLabelButton(design.ButtonSecondary, sizeSM, buttonIconLeading, remixicon.Copy, tr("feedback.attachments.paste")).
					Key("feedback-attach-paste").
					Disabled(busy || atLimit).
					OnClick(func() { s.pasteFeedbackFromToolbar(c) })
				captureLbl := tr(pick(st.capturingWindow, "feedback.attachments.capturing", "feedback.attachments.capture"))
				sizedIconLabelButton(design.ButtonSecondary, sizeSM, buttonIconLeading, remixicon.Monitor, captureLbl).
					Key("feedback-attach-capture").
					Disabled(busy || atLimit || !s.canCaptureWindow()).
					OnClick(func() { s.captureFeedbackWindow() })
			})
		})

		if len(st.attachments) == 0 {
			s.renderFeedbackAttachmentDropzone(st)
		} else {
			s.renderFeedbackAttachmentStrip(st, busy)
		}

		if st.attachErr != "" {
			compactNotice(stateDanger, st.attachErr)
		}
	})
}

func (s *viewState) renderFeedbackAttachmentDropzone(st *feedbackDialogState) {
	t := tokens()
	bg := pick(st.dragOver, t.Color.AccentSelection, t.Color.Sunken)
	border := pick(st.dragOver, t.Color.Accent, t.Color.BorderSubtle)
	hint := tr(pick(st.dragOver, "feedback.attachments.drop_hint", "feedback.attachments.empty_hint"))
	fg := pick(st.dragOver, t.Color.Accent, t.Color.FgTertiary)

	ui.Box().Key("feedback-attach-dropzone").Style(
		style.Width(style.Fill),
		style.Padding(t.Space.Inset.NestedY, t.Space.Inset.NestedX),
		style.Radius(t.Radius.Control),
		style.Background(bg),
		style.BorderWidth(1),
		style.BorderColor(border),
		style.Align(style.Center),
		style.Justify(style.Center),
	).Children(func() {
		ui.Text(hint).Style(style.FontSize(t.Type.Caption), style.TextColor(fg), style.SingleLine(true))
	})
}

func (s *viewState) renderFeedbackAttachmentStrip(st *feedbackDialogState, busy bool) {
	t := tokens()
	stripAttrs := []style.Attr{
		style.Width(style.Fill),
		style.Wrap(true),
		style.Gap(t.Space.Rel.Tight),
		style.Radius(t.Radius.Control),
	}
	if st.dragOver {
		stripAttrs = append(stripAttrs,
			style.Padding(t.Space.Scale.S1),
			style.Background(t.Color.AccentSelection),
			style.BorderWidth(1),
			style.BorderColor(t.Color.Accent),
		)
	}
	ui.Row().Key("feedback-attach-strip").Style(stripAttrs...).Children(func() {
		for i, att := range st.attachments {
			s.renderFeedbackAttachmentTile(att, i, busy)
		}
	})
}

func (s *viewState) renderFeedbackAttachmentTile(att feedbackDraftAttachment, index int, busy bool) {
	t := tokens()
	ui.Column().Key(fmt.Sprintf("feedback-attach-item-%d", att.id)).Style(
		style.Width(148), style.Padding(t.Space.Scale.S1), style.Gap(t.Space.Rel.Atomic),
		style.Radius(t.Radius.Control), style.Background(t.Color.Sunken),
		style.BorderWidth(1), style.BorderColor(t.Color.BorderSubtle),
	).Children(func() {
		bmp := att.thumb
		ui.ButtonBase().Key(fmt.Sprintf("feedback-attach-preview-%d", att.id)).
			Style(
				style.Width(style.Fill), style.Height(80), style.Radius(t.Radius.SM),
				style.Background(t.Color.Canvas), style.Overflow(style.Clip), style.Cursor(style.CursorZoomIn),
			).
			Label(trf("feedback.attachments.preview_aria", "name", att.upload.Filename)).
			OnClick(func() {
				s.openDraftAttachmentLightbox(index)
				s.notify()
			}).
			Draw(func(p *ui.Painter, r ui.Rect) {
				if bmp != nil {
					p.Image(bmp, r, ui.Contain)
				}
			})

		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(t.Space.Rel.Atomic)).Children(func() {
			ui.Column().Style(style.Grow(1), style.MinWidth(0)).Children(func() {
				ui.Text(att.upload.Filename).Style(
					style.FontSize(t.Type.ShellDetail), style.FontWeight(500),
					style.TextColor(t.Color.FgPrimary), style.SingleLine(true),
				)
				ui.Text(formatAttachmentSize(int64(len(att.upload.Data)))).Style(
					style.FontSize(t.Type.ShellDetail), style.FontFeatures("tnum"),
					style.TextColor(t.Color.FgTertiary), style.SingleLine(true),
				)
			})
			rmBtn := ui.ButtonBase().Key(fmt.Sprintf("feedback-attach-remove-%d", att.id)).
				Style(
					style.Width(24), style.Height(24), style.NoShrink(true), style.Radius(t.Radius.SM),
					style.Align(style.Center), style.Justify(style.Center), style.Background(style.Transparent),
					style.Hover(style.Background(t.Color.SurfaceHover)), style.Pressed(style.Background(t.Color.SurfacePressed)),
				).
				Label(trf("feedback.attachments.remove_aria", "name", att.upload.Filename)).
				Disabled(busy).
				OnClick(func() {
					if !busy {
						s.removeFeedbackAttachment(att.id)
						s.notify()
					}
				})
			rmBtn.Children(func() {
				design.Icon(remixicon.X).Style(style.Width(12), style.Height(12), style.TextColor(t.Color.FgSecondary)).Role(ui.RoleNone)
			})
		})
	})
}

func formatAttachmentSize(n int64) string {
	switch {
	case n >= 1024*1024:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	case n >= 1024:
		return fmt.Sprintf("%d KB", (n+512)/1024)
	default:
		return fmt.Sprintf("%d B", n)
	}
}
