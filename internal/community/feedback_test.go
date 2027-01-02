package community

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func makeTestImage(t *testing.T, kind string, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 32, G: 120, B: 240, A: 255})
	var buf bytes.Buffer
	if kind == "png" {
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func wrapRIFFWebP(fourCC string, payload []byte) []byte {
	var buf bytes.Buffer
	chunkTotal := 8 + len(payload) + (len(payload) & 1)
	buf.WriteString("RIFF")
	_ = binary.Write(&buf, binary.LittleEndian, uint32(4+chunkTotal))
	buf.WriteString("WEBP" + fourCC)
	_ = binary.Write(&buf, binary.LittleEndian, uint32(len(payload)))
	buf.Write(payload)
	if len(payload)&1 == 1 {
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func TestBuildFeedbackDiagnosticsRedactsSanitizesAndBounds(t *testing.T) {
	events := make([]string, 0, 45)
	for i := range 45 {
		events = append(events, fmt.Sprintf("12:00:%02dZ nav: /Users/alice/page-%02d Bearer sk-secret12345", i, i))
	}
	diag := BuildFeedbackDiagnostics(FeedbackDiagnosticsInput{
		Client: FeedbackSourceStudio, StudioVersion: "0.9.0", OS: "darwin", Arch: "arm64",
		HardwareLabel: "Apple M4 Max · 64GB", CPU: "Apple M4 Max", MemoryGB: 64,
		GPUs:          []string{"Apple M4 Max", "Apple M4 Max"},
		ErrorCode:     "engine_start_failed",
		ErrorHeadline: "Failed to open /Users/alice/models/qwen.gguf with https://u:pw@host:8080",
		Limitations:   []string{"context_budget_exceeded", "context_budget_exceeded"},
		ErrorDetails: map[string]any{
			"ui_error_scope": "internal_ignored",
			"detail":         "stderr from C:\\Users\\dave\\engine.exe --token=mysecret123",
			"nested":         map[string]any{"path": "/home/evelyn/.config/inferyard/config.toml"},
			"items":          []string{"/Users/frank/a.gguf", "hf_abcdef123456"},
			"finite":         1.5, "nan64": math.NaN(), "inf64": math.Inf(1), "nan32": float32(math.NaN()),
		},
		Context:      map[string]any{"page": "benchmarks", "note": "opened /Users/alice/models/qwen.gguf with sk-secret12345"},
		RecentEvents: events,
		LogTail:      strings.Repeat("line /Users/alice/models/secret.gguf --api-key=topsecret999\n", 1000) + "FINAL_SENTINEL /home/bob/work/run.log Bearer sk-abcdefgh1234",
	})

	if diag.SchemaVersion != FeedbackDiagnosticsSchemaVersion || diag.HardwareClass != "apple-m4-max-64gb" || len(diag.GPUs) != 1 || len(diag.Limitations) != 1 {
		t.Fatalf("unexpected header/dedup: %+v", diag)
	}
	if _, leaked := diag.ErrorDetails["ui_error_scope"]; leaked {
		t.Fatal("ui_error_scope leaked")
	}
	if _, ok := diag.ErrorDetails["nan64"]; ok {
		t.Fatal("nan64 leaked")
	}
	if len(diag.RecentEvents) != 40 || !strings.Contains(diag.RecentEvents[0], "page-05") || !strings.Contains(diag.RecentEvents[39], "page-44") {
		t.Fatalf("unexpected RecentEvents window: len=%d", len(diag.RecentEvents))
	}
	raw, err := json.Marshal(diag)
	if err != nil || len(raw) > maxFeedbackDiagnosticsBytes {
		t.Fatalf("marshal/cap failed: len=%d err=%v", len(raw), err)
	}
	for _, secret := range []string{"alice", "bob", "dave", "evelyn", "frank", "topsecret999", "mysecret123", "sk-abcdefgh1234", "sk-secret12345", "hf_abcdef123456", "u:pw"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("diagnostics leaked %q", secret)
		}
	}
	if !strings.Contains(diag.LogTail, "FINAL_SENTINEL") || !strings.Contains(diag.ErrorHeadline, "~/models/qwen.gguf") {
		t.Fatalf("expected tail sentinel and redacted headline")
	}

	p := FeedbackPayload{
		SchemaVersion: FeedbackSchemaVersion, Source: FeedbackSourceStudio, Category: FeedbackCategoryBug,
		Title: "Large payload", Description: strings.Repeat("d", 3900),
		Diagnostics: BuildFeedbackDiagnostics(FeedbackDiagnosticsInput{
			Client: FeedbackSourceStudio, LogTail: strings.Repeat("L", 11000),
			ErrorHeadline: strings.Repeat("&", 250), Limitations: []string{strings.Repeat("<", 100)},
			Context: map[string]any{"k": strings.Repeat("y", 20000)},
		}),
	}
	FitFeedbackPayload(&p)
	if fitted, err := json.Marshal(p); err != nil || len(fitted) > MaxFeedbackBodyBytes {
		t.Fatalf("FitFeedbackPayload exceeded cap: len=%d err=%v", len(fitted), err)
	}

	ctrlOnly := FeedbackPayload{Source: FeedbackSourceStudio, Category: FeedbackCategoryBug, Title: "\x00\x01\t\n"}
	if err := ValidateFeedbackPayload(&ctrlOnly); err == nil {
		t.Fatal("ValidateFeedbackPayload must reject control-only title")
	}
	ctrlCleaned := FeedbackPayload{Source: FeedbackSourceStudio, Category: FeedbackCategoryBug, Title: "Crash\x00\ton\nlaunch", Description: "line1\r\n\x07line2"}
	if err := ValidateFeedbackPayload(&ctrlCleaned); err != nil || ctrlCleaned.Title != "Crash on launch" || ctrlCleaned.Description != "line1\nline2" {
		t.Fatalf("ValidateFeedbackPayload control cleanup mismatch: title=%q desc=%q err=%v", ctrlCleaned.Title, ctrlCleaned.Description, err)
	}
}

func TestFitFeedbackPayloadShrinksOversizedBody(t *testing.T) {
	p := FeedbackPayload{
		SchemaVersion: FeedbackSchemaVersion,
		Source:        FeedbackSourceStudio,
		Category:      FeedbackCategoryBug,
		Title:         "Oversized payload",
		Description:   strings.Repeat("d", 3900),
		Diagnostics: &FeedbackDiagnostics{
			SchemaVersion: FeedbackDiagnosticsSchemaVersion,
			Client:        FeedbackSourceStudio,
			LogTail:       strings.Repeat("L", 32000),
			ErrorDetails: map[string]any{
				"detail_a": strings.Repeat("a", 24000),
				"detail_b": strings.Repeat("b", 24000),
			},
			Context:      map[string]any{"k": strings.Repeat("c", 10000)},
			RecentEvents: []string{strings.Repeat("e", 1000), strings.Repeat("f", 1000)},
		},
	}
	rawBefore, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal before FitFeedbackPayload: %v", err)
	}
	if len(rawBefore) <= MaxFeedbackBodyBytes {
		t.Fatalf("expected oversized fixture > %d bytes before FitFeedbackPayload, got %d", MaxFeedbackBodyBytes, len(rawBefore))
	}

	FitFeedbackPayload(&p)

	rawAfter, err := json.Marshal(p)
	if err != nil {
		t.Fatalf("marshal after FitFeedbackPayload: %v", err)
	}
	if len(rawAfter) > MaxFeedbackBodyBytes {
		t.Fatalf("FitFeedbackPayload exceeded cap: len=%d limit=%d", len(rawAfter), MaxFeedbackBodyBytes)
	}
	if err := ValidateFeedbackPayload(&p); err != nil {
		t.Fatalf("ValidateFeedbackPayload after FitFeedbackPayload failed: %v", err)
	}
}

func TestFeedbackAttachmentValidationFormatsAndFiles(t *testing.T) {
	var vp8l [5]byte
	vp8l[0] = 0x2F
	binary.LittleEndian.PutUint32(vp8l[1:5], uint32((320-1)&0x3FFF)|(uint32((180-1)&0x3FFF)<<14))
	var vp8x [10]byte
	wm1, hm1 := uint32(1919), uint32(1079)
	vp8x[4], vp8x[5], vp8x[6], vp8x[7], vp8x[8], vp8x[9] = byte(wm1), byte(wm1>>8), byte(wm1>>16), byte(hm1), byte(hm1>>8), byte(hm1>>16)
	var vp8 [10]byte
	vp8[0], vp8[3], vp8[4], vp8[5] = 0x10, 0x9D, 0x01, 0x2A
	binary.LittleEndian.PutUint16(vp8[6:8], 800)
	binary.LittleEndian.PutUint16(vp8[8:10], 600)

	for _, tc := range []struct {
		file, ct, ext string
		data          []byte
		w, h          int
	}{
		{"../evil/screen shot.JPG", "image/png", ".png", makeTestImage(t, "png", 120, 80), 120, 80},
		{`C:\Users\bob\photo.jpeg`, "image/jpeg", ".jpg", makeTestImage(t, "jpeg", 64, 48), 64, 48},
		{"capture.webp", "image/webp", ".webp", wrapRIFFWebP("VP8L", vp8l[:]), 320, 180},
		{"hd.png", "image/webp", ".webp", wrapRIFFWebP("VP8X", vp8x[:]), 1920, 1080},
		{"lossy.webp", "image/webp", ".webp", wrapRIFFWebP("VP8 ", vp8[:]), 800, 600},
	} {
		att, err := ValidateFeedbackAttachment(tc.file, tc.data)
		if err != nil || att.ContentType != tc.ct || !strings.HasSuffix(att.Filename, tc.ext) || att.Width != tc.w || att.Height != tc.h || strings.ContainsAny(att.Filename, `/\"`) {
			t.Fatalf("ValidateFeedbackAttachment(%s): got %+v err=%v", tc.file, att, err)
		}
	}
	pngSig := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	for _, bad := range [][]byte{nil, []byte("<svg></svg>"), pngSig, append(append([]byte(nil), pngSig...), make([]byte, 16)...), {0xFF, 0xD8, 0xFF}, {0xFF, 0xD8, 0xFF, 0xD9}, {0xFF, 0xD8, 0xFF, 0xE0, 0x00, 0x10, 0x00}, []byte("RIFF\x00\x00\x00\x00WEBP")} {
		if _, err := ValidateFeedbackAttachment("bad.png", bad); !errors.Is(err, ErrInvalidScreenshot) {
			t.Errorf("expected ErrInvalidScreenshot for len=%d, got %v", len(bad), err)
		}
	}
	if got := SanitizeFeedbackAttachmentFilename("///..///", ".webp", 2); got != "screenshot-3.webp" {
		t.Fatalf("fallback filename = %q", got)
	}
	dir := t.TempDir()
	okPath := filepath.Join(dir, "ok.png")
	_ = os.WriteFile(okPath, makeTestImage(t, "png", 16, 12), 0o600)
	if att, err := LoadFeedbackAttachmentFile(okPath); err != nil || att.Width != 16 || att.Height != 12 {
		t.Fatalf("LoadFeedbackAttachmentFile: %+v err=%v", att, err)
	}
	bigPath := filepath.Join(dir, "big.png")
	f, _ := os.Create(bigPath)
	_ = f.Truncate(MaxFeedbackAttachmentBytes + 1024)
	_ = f.Close()
	if _, err := LoadFeedbackAttachmentFile(bigPath); !errors.Is(err, ErrScreenshotTooLarge) {
		t.Fatalf("expected ErrScreenshotTooLarge, got %v", err)
	}
	if _, err := LoadFeedbackAttachmentFile(dir); !errors.Is(err, ErrInvalidScreenshot) {
		t.Fatalf("expected ErrInvalidScreenshot for dir, got %v", err)
	}
}

func TestSubmitDeleteFeedbackAndFetchAttachment(t *testing.T) {
	pngA, jpgB := makeTestImage(t, "png", 40, 30), makeTestImage(t, "jpeg", 50, 20)
	var calls, storageCalls atomic.Int32
	var gotJSONCT, gotTitle, forcedErrCode string
	var gotFiles, gotCTs []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/auth/v1/token":
			_, _ = w.Write([]byte(`{"access_token":"fresh-tok","refresh_token":"fresh-ref"}`))
		case r.URL.Path == "/auth/v1/user":
			_, _ = w.Write([]byte(`{"id":"uid-1","identities":[{"provider":"github","identity_data":{"user_name":"alice"}}]}`))
		case r.URL.Path == "/functions/v1/inferyard-feedback" && r.Method == http.MethodPost:
			if forcedErrCode != "" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusBadRequest)
				_, _ = fmt.Fprintf(w, `{"error":%q}`, forcedErrCode)
				return
			}
			n := calls.Add(1)
			ct := r.Header.Get("Content-Type")
			if strings.HasPrefix(ct, "application/json") {
				gotJSONCT = ct
				w.WriteHeader(http.StatusCreated)
				_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":101,"status":"open"}`))
				return
			}
			if n == 2 && r.Header.Get("Authorization") != "Bearer fresh-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"invalid_or_expired_token"}`))
				return
			}
			mr, err := r.MultipartReader()
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for {
				part, err := mr.NextPart()
				if errors.Is(err, io.EOF) {
					break
				}
				data, _ := io.ReadAll(part)
				if part.FormName() == "payload" {
					var p FeedbackPayload
					_ = json.Unmarshal(data, &p)
					gotTitle = p.Title
				} else if part.FormName() == "screenshots" {
					gotFiles = append(gotFiles, part.FileName())
					gotCTs = append(gotCTs, part.Header.Get("Content-Type"))
				}
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":202,"status":"open","attachments_count":2}`))
		case r.URL.Path == "/functions/v1/inferyard-feedback" && r.Method == http.MethodDelete:
			switch r.URL.Query().Get("id") {
			case "42":
				_, _ = w.Write([]byte(`{"outcome":"deleted","ticket_id":42}`))
			case "404":
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"not_found"}`))
			default:
				w.WriteHeader(http.StatusBadGateway)
				_, _ = w.Write([]byte(`{"error":"storage_cleanup_failed"}`))
			}
		case strings.HasPrefix(r.URL.Path, "/storage/v1/object/authenticated/feedback-attachments/"):
			if storageCalls.Add(1) == 1 && r.Header.Get("Authorization") != "Bearer fresh-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngA)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "uid-1", "alice", "stale-tok", "ref-1")
	payload := FeedbackPayload{Source: FeedbackSourceStudio, Category: FeedbackCategoryBug, Title: "UI glitch"}

	if res, err := SubmitFeedback(context.Background(), payload, SubmitFeedbackOptions{ExpectedUserID: "uid-1", Client: srv.Client()}); err != nil || res.TicketID != 101 || gotJSONCT != "application/json" {
		t.Fatalf("JSON submit failed: %+v ct=%q err=%v", res, gotJSONCT, err)
	}
	resMulti, err := SubmitFeedback(context.Background(), payload, SubmitFeedbackOptions{
		ExpectedUserID: "uid-1", Client: srv.Client(),
		Attachments: []FeedbackAttachmentUpload{{Filename: "first.png", Data: pngA}, {Filename: "second.jpeg", Data: jpgB}},
	})
	if err != nil || resMulti.TicketID != 202 || resMulti.AttachmentsCount != 2 || gotTitle != "UI glitch" || len(gotFiles) != 2 || gotFiles[1] != "second.jpg" || gotCTs[1] != "image/jpeg" {
		t.Fatalf("multipart submit failed: %+v files=%v cts=%v err=%v", resMulti, gotFiles, gotCTs, err)
	}
	before := calls.Load()
	if _, err := SubmitFeedback(context.Background(), payload, SubmitFeedbackOptions{
		ExpectedUserID: "uid-1", Client: srv.Client(),
		Attachments: []FeedbackAttachmentUpload{{Filename: "1.png", Data: pngA}, {Filename: "2.png", Data: pngA}, {Filename: "3.png", Data: pngA}, {Filename: "4.png", Data: pngA}},
	}); !errors.Is(err, ErrTooManyScreenshots) || calls.Load() != before {
		t.Fatalf("expected client-side ErrTooManyScreenshots, err=%v", err)
	}
	for code, want := range map[string]error{"too_many_screenshots": ErrTooManyScreenshots, "screenshot_too_large": ErrScreenshotTooLarge, "invalid_screenshot_type": ErrInvalidScreenshot, "screenshot_upload_failed": ErrScreenshotUploadFailed, "screenshot_upload_incomplete": ErrScreenshotUploadIncomplete} {
		forcedErrCode = code
		_, err := SubmitFeedback(context.Background(), payload, SubmitFeedbackOptions{ExpectedUserID: "uid-1", Client: srv.Client()})
		if !errors.Is(err, want) {
			t.Errorf("code=%q -> %v want %v", code, err, want)
		}
	}
	forcedErrCode = ""
	if err := DeleteMyFeedbackTicket(context.Background(), "uid-1", 42, srv.Client()); err != nil {
		t.Fatalf("delete 42: %v", err)
	}
	if err := DeleteMyFeedbackTicket(context.Background(), "uid-1", 404, srv.Client()); !errors.Is(err, ErrRecordNotFound) {
		t.Fatalf("delete 404: %v", err)
	}
	for _, bad := range []string{"", "/leading.png", "uid-1/../secret.png", "a//b.png", `a\b.png`} {
		if _, _, err := FetchMyFeedbackAttachment(context.Background(), bad, SpaceRequestOptions{ExpectedUserID: "uid-1", Client: srv.Client()}); err == nil {
			t.Errorf("expected invalid storagePath error for %q", bad)
		}
	}
	writeTestCredentials(t, srv.URL, "uid-1", "alice", "stale-tok", "ref-1")
	raw, ct, err := FetchMyFeedbackAttachment(context.Background(), "uid-1/ticket-42/screen shot.png", SpaceRequestOptions{ExpectedUserID: "uid-1", Client: srv.Client()})
	if err != nil || ct != "image/png" || !bytes.Equal(raw, pngA) || storageCalls.Load() != 2 {
		t.Fatalf("FetchMyFeedbackAttachment: ct=%q len=%d calls=%d err=%v", ct, len(raw), storageCalls.Load(), err)
	}
}
