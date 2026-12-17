package pages

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

func TestMySpaceFeedbackAttachmentsThrottleConcurrencyCacheCapAndLightboxGC(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	imgBytes := makeStudioTestPNG(t, 48, 36)

	const totalTickets = 21
	const perTicket = 3
	ticketsJSON := make([]map[string]any, 0, totalTickets)
	for i := 1; i <= totalTickets; i++ {
		atts := make([]map[string]any, 0, perTicket)
		for j := 1; j <= perTicket; j++ {
			atts = append(atts, map[string]any{
				"path":         fmt.Sprintf("id-alice/%d/shot-%d.png", i, j),
				"filename":     fmt.Sprintf("t%d-shot-%d.png", i, j),
				"content_type": "image/png",
				"size_bytes":   len(imgBytes),
				"width":        48,
				"height":       36,
			})
		}
		ticketsJSON = append(ticketsJSON, map[string]any{
			"id":          i,
			"source":      "studio",
			"category":    "bug",
			"title":       fmt.Sprintf("Ticket #%d", i),
			"description": "Screenshot load test",
			"status":      "open",
			"attachments": atts,
			"created_at":  "2026-12-10T00:00:00Z",
			"updated_at":  "2026-12-10T00:00:00Z",
		})
	}

	var totalCalls, inFlight, maxInFlight atomic.Int32
	gateOnce := make(chan struct{})
	firstWaveReady := make(chan struct{})
	var waveCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/v1/rpc/ensure_my_profile":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "user_id": "id-alice", "github_login": "alice",
				"display_name": "Alice", "trust_level": "trusted",
			})
		case r.URL.Path == "/rest/v1/benchmark_submissions":
			_, _ = w.Write([]byte(`[]`))
		case r.URL.Path == "/rest/v1/feedback_tickets":
			_ = json.NewEncoder(w).Encode(ticketsJSON)
		case strings.HasPrefix(r.URL.Path, "/storage/v1/object/authenticated/feedback-attachments/"):
			cur := inFlight.Add(1)
			for {
				prev := maxInFlight.Load()
				if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
					break
				}
			}
			totalCalls.Add(1)
			if n := waveCount.Add(1); n <= int32(spaceAttachmentMaxConcurrent) {
				if n == int32(spaceAttachmentMaxConcurrent) {
					close(firstWaveReady)
				}
				select {
				case <-gateOnce:
				case <-r.Context().Done():
				}
			}
			inFlight.Add(-1)
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(imgBytes)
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
	pending := make(chan func(), 256)
	s.updateWindow = func(fn func()) { pending <- fn }

	// Keep viewport tall enough to expose ticket #7's button without allocating a 6000px software surface.
	tt := renderThemed(s.view, 1200, 2600)

	drainBatch := func(cond func() bool) {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for !cond() {
			select {
			case fn := <-pending:
				fn()
				for drained := true; drained; {
					select {
					case next := <-pending:
						next()
					default:
						drained = false
					}
				}
				settleFrames(tt)
			case <-deadline:
				t.Fatalf("timed out waiting for space attachment updates (inFlight=%d queue=%d calls=%d cache=%d)",
					s.community.space.attachmentInFlight, len(s.community.space.attachmentQueue),
					totalCalls.Load(), len(s.community.space.attachmentCache))
			}
		}
	}

	s.openMySpace(spaceTabFeedback, 0)
	settleFrames(tt)

	// Wait for tickets to load and first wave to saturate max concurrency, then release gate.
	drainBatch(func() bool { return len(s.community.space.tickets) == totalTickets })
	select {
	case <-firstWaveReady:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for first wave of concurrent fetches")
	}
	if got := int(inFlight.Load()); got != spaceAttachmentMaxConcurrent {
		t.Fatalf("expected exactly %d concurrent fetches while gated, got %d", spaceAttachmentMaxConcurrent, got)
	}
	close(gateOnce)

	wantInitial := spaceAttachmentAutoLoadTicketLimit * perTicket
	drainBatch(func() bool {
		sp := &s.community.space
		return sp.attachmentInFlight == 0 &&
			len(sp.attachmentQueue) == 0 &&
			int(totalCalls.Load()) >= wantInitial
	})

	if got := int(totalCalls.Load()); got != wantInitial {
		t.Fatalf("expected initial render to fetch only %d attachments (first %d tickets), got %d",
			wantInitial, spaceAttachmentAutoLoadTicketLimit, got)
	}
	if peak := int(maxInFlight.Load()); peak > spaceAttachmentMaxConcurrent {
		t.Fatalf("concurrency limit exceeded: peak=%d want<=%d", peak, spaceAttachmentMaxConcurrent)
	}
	if len(s.community.space.attachmentCache) != wantInitial {
		t.Fatalf("expected %d cached entries, got %d", wantInitial, len(s.community.space.attachmentCache))
	}

	// Ticket #7 (index 6) is deferred behind the "Show 3 screenshots" button; clicking it loads its 3 thumbnails.
	click(t, tt, l10n.TRf("community.space.feedback.show_attachments", "count", perTicket))
	drainBatch(func() bool {
		sp := &s.community.space
		e := sp.attachmentCache["id-alice/7/shot-3.png"]
		return sp.attachmentInFlight == 0 && len(sp.attachmentQueue) == 0 && e != nil && !e.loading && e.thumb != nil
	})
	if got := int(totalCalls.Load()); got != wantInitial+perTicket {
		t.Fatalf("expected %d total fetches after expanding ticket #7, got %d", wantInitial+perTicket, got)
	}

	// Expanding remaining tickets one-by-one (63 total attachments) must strictly keep cache <= spaceAttachmentCacheMax (60) without thrashing.
	for id := spaceAttachmentAutoLoadTicketLimit + 2; id <= totalTickets; id++ {
		markSpaceTicketAttachmentsLoaded(&s.community.space, int64(id))
		s.notify()
		settleFrames(tt)
		drainBatch(func() bool {
			sp := &s.community.space
			if len(sp.attachmentCache) > spaceAttachmentCacheMax {
				t.Errorf("cache exceeded cap during load: %d > %d", len(sp.attachmentCache), spaceAttachmentCacheMax)
			}
			return sp.attachmentInFlight == 0 && len(sp.attachmentQueue) == 0
		})
	}
	if len(s.community.space.attachmentCache) > spaceAttachmentCacheMax {
		t.Fatalf("cache size %d exceeded cap %d", len(s.community.space.attachmentCache), spaceAttachmentCacheMax)
	}
	if peak := int(maxInFlight.Load()); peak > spaceAttachmentMaxConcurrent {
		t.Fatalf("concurrency limit exceeded after full expand: peak=%d want<=%d", peak, spaceAttachmentMaxConcurrent)
	}

	// Lightbox decodes full bitmap on demand into lightbox item and releases it on close (cache holds no full bitmap).
	lastTicket := s.community.space.tickets[totalTickets-1]
	s.openSpaceAttachmentLightbox(lastTicket.Attachments, 0)
	settleFrames(tt)
	if !s.imageLightbox.open || len(s.imageLightbox.items) == 0 || s.imageLightbox.items[0].Bitmap == nil {
		t.Fatalf("expected space lightbox open with decoded full bitmap, open=%v items=%d",
			s.imageLightbox.open, len(s.imageLightbox.items))
	}
	s.closeImageLightbox()
	settleFrames(tt)
	if s.imageLightbox.open || s.imageLightbox.items != nil {
		t.Fatalf("expected lightbox items nil after close, open=%v items=%d", s.imageLightbox.open, len(s.imageLightbox.items))
	}

	// Pruner must never drop tracking of still-loading entries and must refuse over-cap when all slots are loading.
	sp := &spaceUIState{attachmentCache: map[string]*spaceAttachmentCacheEntry{}}
	for i := range spaceAttachmentCacheMax {
		k := fmt.Sprintf("k-%d", i)
		sp.attachmentCache[k] = &spaceAttachmentCacheEntry{loading: i < 2}
		sp.attachmentCacheOrder = append(sp.attachmentCacheOrder, k)
	}
	if !pruneSpaceAttachmentCache(sp) {
		t.Fatal("expected pruneSpaceAttachmentCache to evict oldest non-loading entry k-2")
	}
	if _, ok := sp.attachmentCache["k-2"]; ok {
		t.Fatal("expected non-loading entry k-2 evicted")
	}
	if _, ok0 := sp.attachmentCache["k-0"]; !ok0 {
		t.Fatal("expected loading entry k-0 preserved")
	}
	if len(sp.attachmentCacheOrder) != spaceAttachmentCacheMax-1 || sp.attachmentCacheOrder[0] != "k-0" || sp.attachmentCacheOrder[1] != "k-1" {
		t.Fatalf("expected loading entries kept tracked in attachmentCacheOrder, got len=%d head=%v",
			len(sp.attachmentCacheOrder), sp.attachmentCacheOrder[:min(3, len(sp.attachmentCacheOrder))])
	}
	allLoading := &spaceUIState{attachmentCache: map[string]*spaceAttachmentCacheEntry{}}
	for i := range spaceAttachmentCacheMax {
		k := fmt.Sprintf("l-%d", i)
		allLoading.attachmentCache[k] = &spaceAttachmentCacheEntry{loading: true}
		allLoading.attachmentCacheOrder = append(allLoading.attachmentCacheOrder, k)
	}
	if pruneSpaceAttachmentCache(allLoading) {
		t.Fatal("expected pruneSpaceAttachmentCache to return false when all slots are loading")
	}
	if len(allLoading.attachmentCache) != spaceAttachmentCacheMax || len(allLoading.attachmentCacheOrder) != spaceAttachmentCacheMax {
		t.Fatalf("expected all-loading cache intact, cache=%d order=%d",
			len(allLoading.attachmentCache), len(allLoading.attachmentCacheOrder))
	}
}
