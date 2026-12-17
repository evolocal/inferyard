package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"inferyard/studio/internal/l10n"
)

func TestMySpaceFeedbackAttachmentsLazyLoadRetryLightboxAndIsolation(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	firstPNG := makeStudioTestPNG(t, 64, 48)
	secondJPG := makeStudioTestJPEG(t, 80, 60)

	var firstCalls, secondCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/v1/rpc/ensure_my_profile":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "user_id": "id-alice", "github_login": "alice",
				"display_name": "Alice", "trust_level": "trusted",
			})
		case "/rest/v1/benchmark_submissions":
			_, _ = w.Write([]byte(`[]`))
		case "/rest/v1/feedback_tickets":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id":          42,
				"source":      "studio",
				"category":    "bug",
				"title":       "UI alignment issue",
				"description": "See attached screenshots",
				"status":      "open",
				"attachments": []map[string]any{
					{
						"path":         "id-alice/42/first.png",
						"filename":     "first.png",
						"content_type": "image/png",
						"size_bytes":   len(firstPNG),
						"width":        64,
						"height":       48,
					},
					{
						"path":         "id-alice/42/second.jpg",
						"filename":     "second.jpg",
						"content_type": "image/jpeg",
						"size_bytes":   len(secondJPG),
						"width":        80,
						"height":       60,
					},
				},
				"created_at": "2026-12-10T00:00:00Z",
				"updated_at": "2026-12-10T00:00:00Z",
			}})
		case "/storage/v1/object/authenticated/feedback-attachments/id-alice/42/first.png":
			if r.Header.Get("Authorization") != "Bearer test-alice" || r.Header.Get("apikey") != "pk-test" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			firstCalls.Add(1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(firstPNG)
		case "/storage/v1/object/authenticated/feedback-attachments/id-alice/42/second.jpg":
			if secondCalls.Add(1) == 1 {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write(secondJPG)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")
	signInSharer(t, "alice")

	s := readyState("space")
	s.ctx = t.Context()
	pending := make(chan func(), 16)
	s.updateWindow = func(fn func()) { pending <- fn }

	tt := renderThemed(s.view, 1200, 860)
	s.openMySpace(spaceTabFeedback, 42)
	settleFrames(tt)

	waitAsyncUpdates(t, pending, tt, func() bool {
		sp := &s.community.space
		e1 := sp.attachmentCache["id-alice/42/first.png"]
		e2 := sp.attachmentCache["id-alice/42/second.jpg"]
		return len(sp.tickets) == 1 && e1 != nil && !e1.loading && e2 != nil && !e2.loading
	})

	if firstCalls.Load() != 1 {
		t.Fatalf("expected deduplicated single fetch for first.png, got %d", firstCalls.Load())
	}
	if !s.community.space.attachmentCache["id-alice/42/second.jpg"].failed {
		t.Fatal("expected initial second.jpg fetch failure to be recorded")
	}

	// Retry failed second screenshot and verify it loads cleanly.
	click(t, tt, l10n.TR("common.retry"))
	waitAsyncUpdates(t, pending, tt, func() bool {
		ent := s.community.space.attachmentCache["id-alice/42/second.jpg"]
		return ent != nil && !ent.loading && !ent.failed && ent.thumb != nil
	})

	// Click first thumbnail to open shared lightbox, inspect dimensions, and navigate to second.
	click(t, tt, l10n.TRf("feedback.attachments.preview_aria", "name", "first.png"))
	settleFrames(tt)
	if !s.imageLightbox.open || s.imageLightbox.index != 0 {
		t.Fatalf("expected space lightbox open at 0, got open=%v idx=%d", s.imageLightbox.open, s.imageLightbox.index)
	}
	requireTexts(t, tt, "first.png", "1 / 2")

	click(t, tt, l10n.TR("feedback.attachments.next"))
	settleFrames(tt)
	if s.imageLightbox.index != 1 {
		t.Fatalf("expected lightbox index 1, got %d", s.imageLightbox.index)
	}
	requireTexts(t, tt, "second.jpg", "2 / 2")

	// Signing out clears private attachment cache and closes the space lightbox.
	s.signOutCommunity()
	settleFrames(tt)
	if s.imageLightbox.open || len(s.community.space.attachmentCache) != 0 {
		t.Fatalf("expected sign-out to close lightbox and clear cache, open=%v cache=%d",
			s.imageLightbox.open, len(s.community.space.attachmentCache))
	}
}
