package pages

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"inferyard/internal/community"
	"inferyard/studio/internal/l10n"
)

const testWebP1x1Base64 = "UklGRh4AAABXRUJQVlA4TBEAAAAvAAAAAAfQ//73v/+BiOh/AAA="

func makeStudioTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 40, G: 110, B: 230, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeStudioTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 210, G: 75, B: 35, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func clickTextField(t *testing.T, tt *ui.Tester, label string) {
	t.Helper()
	info, ok := tt.AccessByRole(ui.RoleTextField, label)
	if !ok {
		t.Fatalf("no RoleTextField labeled %q", label)
	}
	tt.ClickAt(ui.Point{X: info.Bounds.X + info.Bounds.W/2, Y: info.Bounds.Y + info.Bounds.H/2})
}

func TestFeedbackDialogScreenshotsPickerPasteDropLightboxRemoveAndMultipartSubmit(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupFeedbackFixture(t, "overview")
	dir := t.TempDir()
	pngPath := filepath.Join(dir, "picked.png")
	jpgPath := filepath.Join(dir, "dropped.jpg")
	if err := os.WriteFile(pngPath, makeStudioTestPNG(t, 64, 48), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(jpgPath, makeStudioTestJPEG(t, 80, 60), 0o600); err != nil {
		t.Fatal(err)
	}
	pastePNG := makeStudioTestPNG(t, 48, 36)

	var gotCT string
	var gotFiles []string
	var gotTitle string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/functions/v1/inferyard-feedback" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		gotCT = r.Header.Get("Content-Type")
		mr, err := r.MultipartReader()
		if err != nil {
			t.Errorf("MultipartReader: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for {
			part, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				t.Errorf("NextPart: %v", err)
				break
			}
			raw, _ := io.ReadAll(part)
			switch part.FormName() {
			case "payload":
				var p community.FeedbackPayload
				if err := json.Unmarshal(raw, &p); err == nil {
					gotTitle = p.Title
				}
			case "screenshots":
				gotFiles = append(gotFiles, part.FileName())
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":88,"status":"open","attachments_count":2}`))
	}))
	defer srv.Close()
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	signInSharer(t, "alice")

	s.openDialog = func(opts mygo.OpenDialogOptions) ([]string, error) {
		if !opts.Multiple {
			t.Errorf("expected Multiple=true in openDialog")
		}
		return []string{pngPath}, nil
	}
	pending := shareUpdates(s)
	tt := renderThemed(s.view, 1120, 820)
	s.openFeedbackDialogGeneral()
	settleFrames(tt)

	// 1. Add image via file picker.
	click(t, tt, l10n.TR("feedback.attachments.add"))
	waitShareUpdate(t, pending)
	settleFrames(tt)
	if len(s.feedbackDialog.attachments) != 1 || s.feedbackDialog.attachments[0].upload.Filename != "picked.png" {
		t.Fatalf("expected picked.png attached, got %+v", s.feedbackDialog.attachments)
	}
	requireFind(t, tt, "1 / 3")

	// 2. Normal text paste works in Title input; image paste attaches without inserting text.
	clickTextField(t, tt, l10n.TR("feedback.field.title"))
	tt.SetClipboard("Render glitch")
	if !tt.Command("paste") {
		t.Fatal("expected text paste command handled")
	}
	settleFrames(tt)
	if s.feedbackDialog.title != "Render glitch" || len(s.feedbackDialog.attachments) != 1 {
		t.Fatalf("unexpected text paste state: title=%q count=%d", s.feedbackDialog.title, len(s.feedbackDialog.attachments))
	}

	clickTextField(t, tt, l10n.TR("feedback.field.description"))
	tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, pastePNG))))
	if !tt.Command("paste") {
		t.Fatal("expected image paste command handled")
	}
	settleFrames(tt)
	if s.feedbackDialog.description != "" || len(s.feedbackDialog.attachments) != 2 {
		t.Fatalf("expected image paste to attach without mutating description: desc=%q count=%d",
			s.feedbackDialog.description, len(s.feedbackDialog.attachments))
	}

	// 3. Drag-and-drop image file onto feedback dialog.
	dlgRect, ok := tt.Find(l10n.TR("feedback.dialog.title"))
	if !ok {
		t.Fatal("expected dialog title node")
	}
	dropPt := ui.Point{X: dlgRect.X + 20, Y: dlgRect.Y + 20}
	if !tt.DropFiles(dropPt, jpgPath) {
		t.Fatal("expected feedback dialog to accept dropped image file")
	}
	settleFrames(tt)
	if len(s.feedbackDialog.attachments) != 3 {
		t.Fatalf("expected 3 attachments after file drop, got %d", len(s.feedbackDialog.attachments))
	}
	requireFind(t, tt, "3 / 3")

	// 4. Open shared preview lightbox, step to next image, and close with Escape without closing dialog.
	click(t, tt, l10n.TRf("feedback.attachments.preview_aria", "name", "picked.png"))
	settleFrames(tt)
	if !s.imageLightbox.open || s.imageLightbox.index != 0 {
		t.Fatalf("expected lightbox open at index 0, got open=%v idx=%d", s.imageLightbox.open, s.imageLightbox.index)
	}
	click(t, tt, l10n.TR("feedback.attachments.next"))
	settleFrames(tt)
	if s.imageLightbox.index != 1 {
		t.Fatalf("expected lightbox index 1 after next, got %d", s.imageLightbox.index)
	}
	tt.Key(0, ui.KeyEscape)
	settleFrames(tt)
	if s.imageLightbox.open || !s.feedbackDialog.open {
		t.Fatalf("expected Escape to close only lightbox, lightbox=%v dialog=%v", s.imageLightbox.open, s.feedbackDialog.open)
	}

	// 5. Remove one thumbnail and submit multipart feedback.
	click(t, tt, l10n.TRf("feedback.attachments.remove_aria", "name", "dropped.jpg"))
	settleFrames(tt)
	if len(s.feedbackDialog.attachments) != 2 {
		t.Fatalf("expected 2 attachments after removal, got %d", len(s.feedbackDialog.attachments))
	}

	click(t, tt, l10n.TR("feedback.action.submit"))
	waitShareUpdate(t, pending)
	settleFrames(tt)

	requireTexts(t, tt, l10n.TR("feedback.receipt.title"), "#88")
	if !strings.HasPrefix(gotCT, "multipart/form-data;") || gotTitle != "Render glitch" || len(gotFiles) != 2 {
		t.Fatalf("unexpected multipart submission: ct=%q title=%q files=%v", gotCT, gotTitle, gotFiles)
	}
}

func TestFeedbackDialogCaptureCurrentWindowAndWebPDecode(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupFeedbackFixture(t, "overview")
	signInSharer(t, "alice")

	captureStarted := make(chan struct{})
	releaseCapture := make(chan struct{})
	s.captureWindow = func() ([]byte, error) {
		close(captureStarted)
		<-releaseCapture
		return makeStudioTestPNG(t, 128, 72), nil
	}

	pending := shareUpdates(s)
	tt := renderThemed(s.view, 1120, 820)
	s.openFeedbackDialogGeneral()
	settleFrames(tt)
	requireFind(t, tt, l10n.TR("feedback.dialog.title"))

	click(t, tt, l10n.TR("feedback.attachments.capture"))
	<-captureStarted
	settleFrames(tt)

	if !s.feedbackDialog.capturingWindow {
		t.Fatal("expected capturingWindow=true while capture is in flight")
	}
	if _, visible := tt.Find(l10n.TR("feedback.dialog.title")); visible {
		t.Fatal("expected feedback dialog to be hidden while capturing current window")
	}

	close(releaseCapture)
	waitShareUpdate(t, pending)
	settleFrames(tt)

	if s.feedbackDialog.capturingWindow || !s.feedbackDialog.open {
		t.Fatalf("expected dialog restored after capture, capturing=%v open=%v", s.feedbackDialog.capturingWindow, s.feedbackDialog.open)
	}
	requireFind(t, tt, l10n.TR("feedback.dialog.title"))
	if len(s.feedbackDialog.attachments) != 1 || !strings.HasPrefix(s.feedbackDialog.attachments[0].upload.Filename, "studio-window-") {
		t.Fatalf("expected captured PNG attached, got %+v", s.feedbackDialog.attachments)
	}

	// Verify WebP thumbnail decoding via golang.org/x/image/webp registration.
	webpBytes, err := base64.StdEncoding.DecodeString(testWebP1x1Base64)
	if err != nil {
		t.Fatal(err)
	}
	if !s.addFeedbackAttachmentBytes("sample.webp", webpBytes) {
		t.Fatalf("expected valid WebP image to attach cleanly, err=%q", s.feedbackDialog.attachErr)
	}
	if len(s.feedbackDialog.attachments) != 2 || s.feedbackDialog.attachments[1].upload.ContentType != "image/webp" || s.feedbackDialog.attachments[1].thumb == nil {
		t.Fatalf("unexpected WebP attachment state: %+v", s.feedbackDialog.attachments)
	}

	// Toolbar Paste with empty clipboard shows inline notice cleanly.
	click(t, tt, l10n.TR("feedback.attachments.paste"))
	settleFrames(tt)
	requireFind(t, tt, l10n.TR("feedback.attachments.error.clipboard_empty"))
}

func TestFeedbackDraftAndLightboxClearedOnAuthSwitchNotOnAnonymousSignIn(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupFeedbackFixture(t, "overview")

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	// 1. Opening dialog while anonymous and signing in as Alice keeps the dialog open.
	s.openFeedbackDialogGeneral()
	settleFrames(tt)
	if !s.feedbackDialog.open {
		t.Fatal("expected feedback dialog open while signed out")
	}
	signInSharer(t, "alice")
	settleFrames(tt)
	if !s.feedbackDialog.open {
		t.Fatal("expected empty -> signed-in transition to preserve open feedback dialog")
	}

	// 2. Alice enters draft content, attaches a screenshot, and opens draft lightbox.
	s.feedbackDialog.title = "Alice private bug"
	s.feedbackDialog.description = "Sensitive details"
	if !s.addFeedbackAttachmentBytes("alice-secret.png", makeStudioTestPNG(t, 48, 36)) {
		t.Fatalf("failed attaching Alice screenshot: %q", s.feedbackDialog.attachErr)
	}
	prevSubmitSeq := s.feedbackDialog.submitSeq
	prevCaptureSeq := s.feedbackDialog.captureSeq
	s.openDraftAttachmentLightbox(0)
	settleFrames(tt)
	if !s.imageLightbox.open || len(s.imageLightbox.items) != 1 || s.imageLightbox.items[0].Bitmap == nil {
		t.Fatalf("expected draft lightbox open with decoded full bitmap")
	}

	// 3. Switching to Account B clears draft, attachments, lightbox, and bumps sequence guards.
	signInSharer(t, "bob")
	settleFrames(tt)
	if s.feedbackDialog.open || len(s.feedbackDialog.attachments) != 0 ||
		s.feedbackDialog.title != "" || s.feedbackDialog.description != "" {
		t.Fatalf("expected Alice draft & attachments cleared on switch to Bob, state=%+v", s.feedbackDialog)
	}
	if s.imageLightbox.open || len(s.imageLightbox.items) != 0 {
		t.Fatalf("expected draft lightbox closed on account switch, lightbox=%+v", s.imageLightbox)
	}
	if s.feedbackDialog.submitSeq <= prevSubmitSeq || s.feedbackDialog.captureSeq <= prevCaptureSeq {
		t.Fatalf("expected submitSeq/captureSeq bumped: submit %d->%d capture %d->%d",
			prevSubmitSeq, s.feedbackDialog.submitSeq, prevCaptureSeq, s.feedbackDialog.captureSeq)
	}

	// 4. Verify screenshot_upload_incomplete maps to its localized error key.
	if got := feedbackProblemKey(community.ErrScreenshotUploadIncomplete); got != "feedback.error.upload_incomplete" {
		t.Fatalf("feedbackProblemKey(ErrScreenshotUploadIncomplete) = %q, want feedback.error.upload_incomplete", got)
	}
}

func TestFeedbackDialogImmediateCmdVPasteAndTextInputCoexistence(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	s := setupFeedbackFixture(t, "overview")
	signInSharer(t, "alice")

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	// Open feedback dialog from sidebar without focusing any text field.
	click(t, tt, l10n.TR("feedback.action.sidebar"))
	settleFrames(tt)
	if !s.feedbackDialog.open {
		t.Fatal("expected feedback dialog to open from sidebar button")
	}

	// 1. Immediate Cmd/Ctrl+V attaches PNG screenshot before clicking any input.
	pngA := makeStudioTestPNG(t, 40, 30)
	tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, pngA))))
	tt.Key(ui.Cmd, ui.KeyV)
	settleFrames(tt)
	if len(s.feedbackDialog.attachments) != 1 {
		t.Fatalf("expected immediate Cmd/Ctrl+V to attach 1 screenshot, got %d", len(s.feedbackDialog.attachments))
	}
	if runtime.GOOS == "darwin" {
		tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, makeStudioTestPNG(t, 32, 24)))))
		tt.Command("paste")
		settleFrames(tt)
		if len(s.feedbackDialog.attachments) != 2 {
			t.Fatalf("expected macOS Edit->Paste command without input focus to attach 2nd screenshot, got %d", len(s.feedbackDialog.attachments))
		}
	}

	// 2. Focused title input still pastes plain text normally.
	clickTextField(t, tt, l10n.TR("feedback.field.title"))
	tt.SetClipboard("Plain title text")
	tt.Key(ui.Cmd, ui.KeyV)
	settleFrames(tt)
	if s.feedbackDialog.title != "Plain title text" {
		t.Fatalf("expected plain text paste into focused title, got %q", s.feedbackDialog.title)
	}

	// 3. Focused description input pastes PNG as screenshot without mutating text.
	wantBefore := len(s.feedbackDialog.attachments)
	clickTextField(t, tt, l10n.TR("feedback.field.description"))
	tt.SetClipboardData(transfer.New(transfer.NewItem(transfer.Bytes(transfer.PNG, makeStudioTestPNG(t, 36, 28)))))
	tt.Key(ui.Cmd, ui.KeyV)
	settleFrames(tt)
	if s.feedbackDialog.description != "" || len(s.feedbackDialog.attachments) != wantBefore+1 {
		t.Fatalf("expected PNG paste in focused description to attach screenshot: desc=%q count=%d want=%d",
			s.feedbackDialog.description, len(s.feedbackDialog.attachments), wantBefore+1)
	}

	// 4. Lightbox footer puts Close on the left and Prev/Next on the right.
	s.openDraftAttachmentLightbox(0)
	settleFrames(tt)
	prevRect, okPrev := tt.Find(l10n.TR("feedback.attachments.prev"))
	if !okPrev {
		t.Fatal("expected lightbox Previous button visible")
	}
	var footerCloseRect ui.Rect
	foundFooterClose := false
	for _, info := range tt.AccessAll() {
		if info.Role == ui.RoleButton && info.Name == l10n.TR("common.close") {
			dy := info.Bounds.Y - prevRect.Y
			if dy < 0 {
				dy = -dy
			}
			if dy < 16 {
				footerCloseRect = info.Bounds
				foundFooterClose = true
			}
		}
	}
	if !foundFooterClose {
		t.Fatal("expected lightbox footer Close button aligned with Previous button")
	}
	if footerCloseRect.X >= prevRect.X {
		t.Fatalf("expected footer Close button left of Previous button: closeX=%.1f prevX=%.1f", footerCloseRect.X, prevRect.X)
	}
}
