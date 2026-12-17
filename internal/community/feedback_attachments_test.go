package community

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func makeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 32, G: 120, B: 240, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 220, G: 80, B: 40, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeTestWebPVP8L(w, h int) []byte {
	var payload [5]byte
	payload[0] = 0x2F
	bits := uint32((w-1)&0x3FFF) | (uint32((h-1)&0x3FFF) << 14)
	binary.LittleEndian.PutUint32(payload[1:5], bits)
	return wrapRIFFWebP("VP8L", payload[:])
}

func makeTestWebPVP8X(w, h int) []byte {
	var payload [10]byte
	wm1 := uint32(w - 1)
	hm1 := uint32(h - 1)
	payload[4], payload[5], payload[6] = byte(wm1), byte(wm1>>8), byte(wm1>>16)
	payload[7], payload[8], payload[9] = byte(hm1), byte(hm1>>8), byte(hm1>>16)
	return wrapRIFFWebP("VP8X", payload[:])
}

func makeTestWebPVP8Lossy(w, h int) []byte {
	var payload [10]byte
	payload[0] = 0x10 // keyframe (bit 0 == 0)
	payload[3], payload[4], payload[5] = 0x9D, 0x01, 0x2A
	binary.LittleEndian.PutUint16(payload[6:8], uint16(w))
	binary.LittleEndian.PutUint16(payload[8:10], uint16(h))
	return wrapRIFFWebP("VP8 ", payload[:])
}

func wrapRIFFWebP(fourCC string, payload []byte) []byte {
	var buf bytes.Buffer
	chunkTotal := 8 + len(payload)
	if len(payload)&1 == 1 {
		chunkTotal++
	}
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4+chunkTotal))
	buf.WriteString("WEBP")
	buf.WriteString(fourCC)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(payload)))
	buf.Write(payload)
	if len(payload)&1 == 1 {
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func TestValidateFeedbackAttachmentFormatsDimensionsAndLimits(t *testing.T) {
	pngData := makeTestPNG(t, 120, 80)
	jpegData := makeTestJPEG(t, 64, 48)
	webpL := makeTestWebPVP8L(320, 180)
	webpX := makeTestWebPVP8X(1920, 1080)
	webpLossy := makeTestWebPVP8Lossy(800, 600)

	cases := []struct {
		name     string
		filename string
		data     []byte
		wantCT   string
		wantExt  string
		wantW    int
		wantH    int
	}{
		{"png", "../evil/screen shot.JPG", pngData, "image/png", ".png", 120, 80},
		{"jpeg", `C:\Users\bob\photo.jpeg`, jpegData, "image/jpeg", ".jpg", 64, 48},
		{"webp-vp8l", "capture.webp", webpL, "image/webp", ".webp", 320, 180},
		{"webp-vp8x", "hd.png", webpX, "image/webp", ".webp", 1920, 1080},
		{"webp-vp8", "lossy.webp", webpLossy, "image/webp", ".webp", 800, 600},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			att, err := ValidateFeedbackAttachment(tc.filename, tc.data)
			if err != nil {
				t.Fatalf("ValidateFeedbackAttachment failed: %v", err)
			}
			if att.ContentType != tc.wantCT || !strings.HasSuffix(att.Filename, tc.wantExt) {
				t.Fatalf("got ct=%q filename=%q, want ct=%q ext=%q", att.ContentType, att.Filename, tc.wantCT, tc.wantExt)
			}
			if att.Width != tc.wantW || att.Height != tc.wantH {
				t.Fatalf("got dims %dx%d, want %dx%d", att.Width, att.Height, tc.wantW, tc.wantH)
			}
			if strings.ContainsAny(att.Filename, `/\"`) {
				t.Fatalf("unsafe filename: %q", att.Filename)
			}
		})
	}

	if _, err := ValidateFeedbackAttachment("empty.png", nil); !errors.Is(err, ErrInvalidScreenshot) {
		t.Fatalf("empty data: got %v, want ErrInvalidScreenshot", err)
	}
	if _, err := ValidateFeedbackAttachment("svg.png", []byte("<svg></svg>")); !errors.Is(err, ErrInvalidScreenshot) {
		t.Fatalf("svg data: got %v, want ErrInvalidScreenshot", err)
	}
	truncatedCases := []struct {
		name string
		data []byte
	}{
		{"truncated-png-8b", pngMagicBytes},
		{"truncated-png-bad-ihdr", append(append([]byte(nil), pngMagicBytes...), make([]byte, 16)...)},
		{"truncated-jpeg-3b", []byte{0xFF, 0xD8, 0xFF}},
		{"truncated-jpeg-eoi-no-marker", []byte{0xFF, 0xD8, 0xFF, 0xD9}},
		{"truncated-jpeg-seg", []byte{0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 0x00}},
		{"truncated-webp-12b", []byte("RIFF\x00\x00\x00\x00WEBP")},
		{"truncated-webp-vp8", []byte("RIFF\x10\x00\x00\x00WEBPVP8 \x00\x00\x00\x00")},
	}
	for _, tc := range truncatedCases {
		if _, err := ValidateFeedbackAttachment(tc.name+".png", tc.data); !errors.Is(err, ErrInvalidScreenshot) {
			t.Errorf("%s: got %v, want ErrInvalidScreenshot", tc.name, err)
		}
	}
	oversized := make([]byte, MaxFeedbackAttachmentBytes+1)
	copy(oversized, pngMagicBytes)
	if _, err := ValidateFeedbackAttachment("big.png", oversized); !errors.Is(err, ErrScreenshotTooLarge) {
		t.Fatalf("oversized data: got %v, want ErrScreenshotTooLarge", err)
	}
}

func TestSanitizeFeedbackAttachmentFilenameBoundsAndFallback(t *testing.T) {
	longName := strings.Repeat("a", 200) + ".png"
	got := SanitizeFeedbackAttachmentFilename(longName, ".png", 0)
	if len([]rune(got)) > MaxFeedbackAttachmentFilenameRunes || !strings.HasSuffix(got, ".png") {
		t.Fatalf("unexpected truncated filename: len=%d val=%q", len([]rune(got)), got)
	}
	fallback := SanitizeFeedbackAttachmentFilename("///..///", ".webp", 2)
	if fallback != "screenshot-3.webp" {
		t.Fatalf("got fallback %q, want screenshot-3.webp", fallback)
	}
}

func TestLoadFeedbackAttachmentFileRejectsOversizedAndInvalid(t *testing.T) {
	dir := t.TempDir()
	validPath := filepath.Join(dir, "ok.png")
	if err := os.WriteFile(validPath, makeTestPNG(t, 16, 12), 0o600); err != nil {
		t.Fatal(err)
	}
	att, err := LoadFeedbackAttachmentFile(validPath)
	if err != nil || att.ContentType != "image/png" || att.Width != 16 || att.Height != 12 {
		t.Fatalf("LoadFeedbackAttachmentFile valid failed: %+v err=%v", att, err)
	}

	bigPath := filepath.Join(dir, "huge.png")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(MaxFeedbackAttachmentBytes + 1024); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	if _, err := LoadFeedbackAttachmentFile(bigPath); !errors.Is(err, ErrScreenshotTooLarge) {
		t.Fatalf("oversized file: got %v, want ErrScreenshotTooLarge", err)
	}

	txtPath := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(txtPath, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadFeedbackAttachmentFile(txtPath); !errors.Is(err, ErrInvalidScreenshot) {
		t.Fatalf("text file: got %v, want ErrInvalidScreenshot", err)
	}
	if _, err := LoadFeedbackAttachmentFile(dir); !errors.Is(err, ErrInvalidScreenshot) {
		t.Fatalf("dir path: got %v, want ErrInvalidScreenshot", err)
	}
}

func TestSubmitFeedbackJSONAndMultipartWithRefreshRetry(t *testing.T) {
	pngA := makeTestPNG(t, 40, 30)
	jpgB := makeTestJPEG(t, 50, 20)

	var calls atomic.Int32
	var gotJSONContentType string
	var gotMultipartFiles []string
	var gotMultipartCTs []string
	var gotPayloadTitle string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/v1/token":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token":"fresh-tok","refresh_token":"fresh-ref"}`))
		case "/auth/v1/user":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"uid-1","identities":[{"provider":"github","identity_data":{"user_name":"alice"}}]}`))
		case "/functions/v1/inferyard-feedback":
			n := calls.Add(1)
			ct := r.Header.Get("Content-Type")
			if strings.HasPrefix(ct, "application/json") {
				gotJSONContentType = ct
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":101,"status":"open"}`))
				return
			}
			// First multipart request forces 401 refresh retry.
			if n == 2 && r.Header.Get("Authorization") != "Bearer fresh-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid_or_expired_token"}`))
				return
			}
			mr, err := r.MultipartReader()
			if err != nil {
				t.Errorf("MultipartReader: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for {
				part, err := mr.NextPart()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Errorf("NextPart: %v", err)
					break
				}
				data, _ := io.ReadAll(part)
				switch part.FormName() {
				case "payload":
					var p FeedbackPayload
					if err := json.Unmarshal(data, &p); err != nil {
						t.Errorf("unmarshal payload part: %v", err)
					}
					gotPayloadTitle = p.Title
				case "screenshots":
					gotMultipartFiles = append(gotMultipartFiles, part.FileName())
					gotMultipartCTs = append(gotMultipartCTs, part.Header.Get("Content-Type"))
				}
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":202,"status":"open","attachments_count":2}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "uid-1", "alice", "stale-tok", "ref-1")

	payload := FeedbackPayload{
		Source:   FeedbackSourceStudio,
		Category: FeedbackCategoryBug,
		Title:    "UI glitch",
	}

	// 1. No attachments keeps application/json.
	resJSON, err := SubmitFeedback(context.Background(), payload, SubmitFeedbackOptions{
		ExpectedUserID: "uid-1",
		Client:         srv.Client(),
	})
	if err != nil || resJSON.TicketID != 101 || gotJSONContentType != "application/json" {
		t.Fatalf("JSON submit failed: res=%+v ct=%q err=%v", resJSON, gotJSONContentType, err)
	}

	// 2. With attachments sends multipart/form-data and retries cleanly on 401.
	resMulti, err := SubmitFeedback(context.Background(), payload, SubmitFeedbackOptions{
		ExpectedUserID: "uid-1",
		Client:         srv.Client(),
		Attachments: []FeedbackAttachmentUpload{
			{Filename: "first.png", Data: pngA},
			{Filename: "second.jpeg", Data: jpgB},
		},
	})
	if err != nil {
		t.Fatalf("multipart submit failed: %v", err)
	}
	if resMulti.TicketID != 202 || resMulti.AttachmentsCount != 2 {
		t.Fatalf("unexpected multipart receipt: %+v", resMulti)
	}
	if gotPayloadTitle != "UI glitch" || len(gotMultipartFiles) != 2 ||
		gotMultipartFiles[0] != "first.png" || gotMultipartCTs[0] != "image/png" ||
		gotMultipartFiles[1] != "second.jpg" || gotMultipartCTs[1] != "image/jpeg" {
		t.Fatalf("unexpected multipart contents: title=%q files=%v cts=%v", gotPayloadTitle, gotMultipartFiles, gotMultipartCTs)
	}

	// 3. More than 3 attachments fails client-side before network.
	before := calls.Load()
	_, err = SubmitFeedback(context.Background(), payload, SubmitFeedbackOptions{
		ExpectedUserID: "uid-1",
		Client:         srv.Client(),
		Attachments: []FeedbackAttachmentUpload{
			{Filename: "1.png", Data: pngA},
			{Filename: "2.png", Data: pngA},
			{Filename: "3.png", Data: pngA},
			{Filename: "4.png", Data: pngA},
		},
	})
	if !errors.Is(err, ErrTooManyScreenshots) || calls.Load() != before {
		t.Fatalf("expected client-side ErrTooManyScreenshots without HTTP call, err=%v calls=%d->%d", err, before, calls.Load())
	}
}

func TestMapFeedbackScreenshotServerErrors(t *testing.T) {
	cases := []struct {
		code string
		want error
	}{
		{"too_many_screenshots", ErrTooManyScreenshots},
		{"screenshot_too_large", ErrScreenshotTooLarge},
		{"invalid_screenshot_type", ErrInvalidScreenshot},
		{"empty_screenshot", ErrInvalidScreenshot},
		{"screenshot_upload_failed", ErrScreenshotUploadFailed},
		{"screenshot_upload_incomplete", ErrScreenshotUploadIncomplete},
	}
	for _, tc := range cases {
		err := mapFeedbackHTTPError(http.StatusBadRequest, tc.code)
		if !errors.Is(err, tc.want) {
			t.Errorf("code=%q -> %v, want %v", tc.code, err, tc.want)
		}
	}
}

func TestDeleteMyFeedbackTicketAndFetchAttachment(t *testing.T) {
	pngData := makeTestPNG(t, 24, 24)
	var storageCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/auth/v1/token":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token":"fresh-tok","refresh_token":"fresh-ref"}`))
		case r.URL.Path == "/auth/v1/user":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"uid-1","identities":[{"provider":"github","identity_data":{"user_name":"alice"}}]}`))
		case r.URL.Path == "/functions/v1/inferyard-feedback" && r.Method == http.MethodDelete:
			switch r.URL.Query().Get("id") {
			case "42":
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"outcome":"deleted","ticket_id":42}`))
			case "404":
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"not_found"}`))
			case "502":
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":"storage_cleanup_failed"}`))
			default:
				w.WriteHeader(http.StatusBadRequest)
			}
		case strings.HasPrefix(r.URL.Path, "/storage/v1/object/authenticated/feedback-attachments/"):
			if storageCalls.Add(1) == 1 && r.Header.Get("Authorization") != "Bearer fresh-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(pngData)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "uid-1", "alice", "stale-tok", "ref-1")

	if err := DeleteMyFeedbackTicket(context.Background(), "uid-1", 42, srv.Client()); err != nil {
		t.Fatalf("DeleteMyFeedbackTicket 42 failed: %v", err)
	}
	if err := DeleteMyFeedbackTicket(context.Background(), "uid-1", 404, srv.Client()); !errors.Is(err, ErrFeedbackTicketNotFound) {
		t.Fatalf("DeleteMyFeedbackTicket 404 = %v, want ErrFeedbackTicketNotFound", err)
	}
	if err := DeleteMyFeedbackTicket(context.Background(), "uid-1", 502, srv.Client()); err == nil || !strings.Contains(err.Error(), "storage_cleanup_failed") {
		t.Fatalf("DeleteMyFeedbackTicket 502 = %v, want storage_cleanup_failed", err)
	}

	// Reject traversal / invalid storage paths before network.
	for _, bad := range []string{"", "/leading.png", "uid-1/../secret.png", "a//b.png", `a\b.png`} {
		if _, _, err := FetchMyFeedbackAttachment(context.Background(), bad, SpaceRequestOptions{ExpectedUserID: "uid-1", Client: srv.Client()}); err == nil {
			t.Errorf("expected error for invalid storagePath %q", bad)
		}
	}

	// Valid storage path downloads with 401 refresh retry.
	raw, ct, err := FetchMyFeedbackAttachment(context.Background(), "uid-1/ticket-42/screen shot.png", SpaceRequestOptions{
		ExpectedUserID: "uid-1",
		Client:         srv.Client(),
	})
	if err != nil {
		t.Fatalf("FetchMyFeedbackAttachment failed: %v", err)
	}
	if ct != "image/png" || !bytes.Equal(raw, pngData) || storageCalls.Load() != 2 {
		t.Fatalf("unexpected attachment result: ct=%q len=%d calls=%d", ct, len(raw), storageCalls.Load())
	}
}
