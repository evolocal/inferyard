package main

import (
	"bytes"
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
	"strings"
	"testing"

	"inferyard/internal/community"
)

func writeFeedbackTestPNG(t *testing.T, dir, name string, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 12, G: 99, B: 220, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func writeFeedbackTestJPEG(t *testing.T, dir, name string, w, h int) string {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 200, G: 70, B: 30, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func captureStdoutRunFeedback(t *testing.T, args []string) (int, map[string]any) {
	t.Helper()
	origStdout := os.Stdout
	origProbe := feedbackHardwareSnapshotFn
	feedbackHardwareSnapshotFn = nil
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() {
		os.Stdout = origStdout
		feedbackHardwareSnapshotFn = origProbe
	}()

	code := runFeedback(args)
	_ = w.Close()
	outBytes, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatal(err)
	}
	var env map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(outBytes), &env); err != nil {
		t.Fatalf("decode feedback envelope failed: %v\nraw=%s", err, string(outBytes))
	}
	return code, env
}

func TestFeedbackCLIScreenshotDryRunAndValidation(t *testing.T) {
	dir := t.TempDir()
	pngPath := writeFeedbackTestPNG(t, dir, "screen 1.JPG", 120, 80)
	jpgPath := writeFeedbackTestJPEG(t, dir, "photo.jpeg", 64, 48)
	txtPath := filepath.Join(dir, "not-image.txt")
	if err := os.WriteFile(txtPath, []byte("plain text"), 0o600); err != nil {
		t.Fatal(err)
	}

	// 1. Dry-run includes sanitized attachment metadata without uploading.
	code, env := captureStdoutRunFeedback(t, []string{
		"--title", "Screenshot preview test",
		"--attach-env=false",
		"--dry-run",
		"--screenshot", pngPath,
		"--screenshot", jpgPath,
	})
	if code != exitOK || env["status"] != "previewed" {
		t.Fatalf("dry-run failed: code=%d env=%+v", code, env)
	}
	details := env["details"].(map[string]any)
	atts := details["attachments"].([]any)
	if len(atts) != 2 {
		t.Fatalf("expected 2 attachments in dry-run, got %d (%+v)", len(atts), atts)
	}
	first := atts[0].(map[string]any)
	if first["filename"] != "screen-1.png" || first["content_type"] != "image/png" || int(first["width"].(float64)) != 120 || int(first["height"].(float64)) != 80 {
		t.Fatalf("unexpected first attachment preview: %+v", first)
	}
	second := atts[1].(map[string]any)
	if second["filename"] != "photo.jpg" || second["content_type"] != "image/jpeg" || int(second["width"].(float64)) != 64 || int(second["height"].(float64)) != 48 {
		t.Fatalf("unexpected second attachment preview: %+v", second)
	}

	// 2. Invalid file type fails with argument error before upload.
	code, env = captureStdoutRunFeedback(t, []string{
		"--title", "Bad file",
		"--attach-env=false",
		"--screenshot", txtPath,
	})
	if code != exitBlocked {
		t.Fatalf("expected exitBlocked for non-image file, got code=%d env=%+v", code, env)
	}

	// 3. Truncated PNG/JPEG/WebP headers are rejected on --dry-run before upload.
	truncatedFiles := map[string][]byte{
		"trunc.png":  {0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A},
		"trunc.jpg":  {0xFF, 0xD8, 0xFF},
		"trunc.webp": []byte("RIFF\x00\x00\x00\x00WEBP"),
	}
	for name, raw := range truncatedFiles {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		code, env = captureStdoutRunFeedback(t, []string{
			"--title", "Truncated " + name,
			"--attach-env=false",
			"--dry-run",
			"--screenshot", p,
		})
		if code != exitBlocked {
			t.Fatalf("expected exitBlocked for truncated %s, got code=%d env=%+v", name, code, env)
		}
	}

	// 4. More than 3 screenshots rejected immediately.
	code, env = captureStdoutRunFeedback(t, []string{
		"--title", "Too many",
		"--attach-env=false",
		"--screenshot", pngPath,
		"--screenshot", pngPath,
		"--screenshot", pngPath,
		"--screenshot", pngPath,
	})
	if code != exitBlocked {
		t.Fatalf("expected exitBlocked for >3 screenshots, got code=%d env=%+v", code, env)
	}
}

func TestFeedbackCLIScreenshotLiveMultipartSubmit(t *testing.T) {
	dir := t.TempDir()
	pngPath := writeFeedbackTestPNG(t, dir, "bug.png", 90, 60)

	var gotContentType string
	var gotFiles []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/functions/v1/inferyard-feedback" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		gotContentType = r.Header.Get("Content-Type")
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
			_, _ = io.ReadAll(part)
			if part.FormName() == "screenshots" {
				gotFiles = append(gotFiles, part.FileName())
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"outcome":"created","ticket_id":77,"status":"open","attachments_count":1,"workspace_url":"https://evolocal.ai/me#feedback-77"}`))
	}))
	defer srv.Close()

	authPath := filepath.Join(dir, "auth.json")
	credBytes, err := json.Marshal(community.Credentials{
		SchemaVersion: 1,
		SupabaseURL:   srv.URL,
		AccessToken:   "cli-token",
		UserID:        "uid-cli",
		GitHubLogin:   "cli-dev",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(authPath, credBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("INFERYARD_AUTH_PATH", authPath)
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-cli")

	code, env := captureStdoutRunFeedback(t, []string{
		"--title", "CLI multipart upload",
		"--attach-env=false",
		"--screenshot", pngPath,
	})
	if code != exitOK || env["status"] != "created" {
		t.Fatalf("live feedback submit failed: code=%d env=%+v", code, env)
	}
	if !strings.HasPrefix(gotContentType, "multipart/form-data;") || len(gotFiles) != 1 || gotFiles[0] != "bug.png" {
		t.Fatalf("unexpected multipart upload: ct=%q files=%v", gotContentType, gotFiles)
	}
	details := env["details"].(map[string]any)
	if int(details["ticket_id"].(float64)) != 77 || int(details["attachments_count"].(float64)) != 1 {
		t.Fatalf("unexpected details: %+v", details)
	}
}
