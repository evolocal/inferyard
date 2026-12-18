package pages

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

func TestSpaceAccountSwitchAndSignOutIsolation(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	releaseLoad := make(chan struct{})
	var blockNext atomic.Bool
	var patchCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		isBob := strings.Contains(auth, "test-bob")
		switch r.URL.Path {
		case "/rest/v1/rpc/ensure_my_profile":
			if blockNext.Load() {
				<-releaseLoad
			}
			if isBob {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"id": 2, "user_id": "id-bob", "github_login": "bob",
					"display_name": "Bob", "bio": "Bob bio", "trust_level": "trusted",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "user_id": "id-alice", "github_login": "alice",
				"display_name": "Alice", "bio": "Alice private bio", "trust_level": "trusted",
			})
		case "/rest/v1/user_profiles":
			patchCalls.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[]`))
		case "/rest/v1/benchmark_submissions":
			if isBob {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 10, "artifact_id": "qwen3-8b-q4", "engine": "llama.cpp", "backend": "metal",
				"suite": "zh-core", "bundle_version": "3.1.0", "scorer_version": "phase2.v3",
				"reasoning_mode": "on", "speed_metric": "decode_tps",
				"visibility": "public", "note": "Alice secret note", "status": "approved",
			}})
		case "/rest/v1/feedback_tickets":
			if isBob {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 20, "source": "studio", "category": "bug", "title": "Alice ticket",
				"status": "open", "created_at": "2026-12-10T00:00:00Z", "updated_at": "2026-12-10T00:00:00Z",
			}})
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

	tt := renderThemed(s.view, 1120, 820)
	waitAsyncUpdates(t, pending, tt, func() bool { return s.community.space.loadedForUserID == "id-alice" && !s.community.space.loading })
	requireTexts(t, tt, "Alice secret note")

	// Open Alice's profile editor with an unsaved draft, then switch credentials to Bob.
	click(t, tt, l10n.TR("community.space.profile.edit"))
	settleFrames(tt)
	s.community.space.draftBio = "Alice unsaved draft"
	signInSharer(t, "bob")
	settleFrames(tt)

	if s.community.space.editingProfile || s.community.space.draftBio != "" {
		t.Fatalf("expected Alice draft cleared immediately on switch to Bob, editing=%v draft=%q",
			s.community.space.editingProfile, s.community.space.draftBio)
	}
	waitAsyncUpdates(t, pending, tt, func() bool { return s.community.space.loadedForUserID == "id-bob" && !s.community.space.loading })
	if len(s.community.space.submissions) != 0 || patchCalls.Load() != 0 {
		t.Fatalf("expected isolated empty Bob space and zero patches, subs=%d patches=%d",
			len(s.community.space.submissions), patchCalls.Load())
	}

	// Verify signing out mid-load discards the stale in-flight response.
	blockNext.Store(true)
	s.ensureSpaceLoaded(true)
	settleFrames(tt)
	click(t, tt, l10n.TR("settings.community.sign_out"))
	settleFrames(tt)
	close(releaseLoad)
	waitShareUpdate(t, pending)
	settleFrames(tt)
	if s.community.space.profile != nil || len(s.community.space.tickets) != 0 || s.community.space.loadedForUserID != "" {
		t.Fatalf("expected signed-out space to reject stale callback, state=%+v", s.community.space)
	}
}

func TestSpaceProfileEditDisabledUntilProfileLoaded(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/v1/rpc/ensure_my_profile":
			<-release
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "user_id": "id-alice", "github_login": "alice",
				"display_name": "Alice", "bio": "Existing bio", "trust_level": "trusted",
			})
		case "/rest/v1/benchmark_submissions", "/rest/v1/feedback_tickets":
			_, _ = w.Write([]byte(`[]`))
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

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	// While profile is still loading, Edit Profile must be disabled and must not open empty drafts.
	_ = tt.Click(l10n.TR("community.space.profile.edit"))
	settleFrames(tt)
	if s.community.space.editingProfile {
		t.Fatal("expected profile edit to stay disabled before remote profile loads")
	}

	close(release)
	waitAsyncUpdates(t, pending, tt, func() bool { return s.community.space.profile != nil && !s.community.space.loading })

	click(t, tt, l10n.TR("community.space.profile.edit"))
	settleFrames(tt)
	if !s.community.space.editingProfile || s.community.space.draftBio != "Existing bio" {
		t.Fatalf("expected profile editor initialized with existing bio, editing=%v bio=%q",
			s.community.space.editingProfile, s.community.space.draftBio)
	}
}

func TestPublicUserBackDuringLoadDoesNotStickLoading(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	releaseAlice := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/v1/public_user_profiles":
			if strings.Contains(r.URL.RawQuery, "alice") {
				<-releaseAlice
				_, _ = w.Write([]byte(`[{"github_login":"alice","display_name":"Alice","bio":"A"}]`))
				return
			}
			_, _ = w.Write([]byte(`[{"github_login":"bob","display_name":"Bob Real","bio":"B"}]`))
		case "/rest/v1/public_benchmark_submissions":
			if strings.Contains(r.URL.RawQuery, "alice") {
				<-releaseAlice
			}
			_, _ = w.Write([]byte(`[]`))
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer srv.Close()

	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")

	s := readyState("leaderboard")
	s.ctx = t.Context()
	pending := make(chan func(), 16)
	s.updateWindow = func(fn func()) { pending <- fn }

	tt := renderThemed(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			s.shellLeftHeader()
			s.contentView()
		})
	}, 1120, 820)
	settleFrames(tt)

	// Open @alice (blocked), click shell back button immediately, release @alice, then open @bob.
	s.openPublicUserProfile("alice", "leaderboard")
	settleFrames(tt)
	if !s.community.publicUser.loading {
		t.Fatal("expected alice public user load to be in flight")
	}

	click(t, tt, l10n.TR("community.public_user.back_leaderboard"))
	settleFrames(tt)
	if s.community.publicUser.loading || s.community.publicUser.login != "" {
		t.Fatalf("expected back action to reset loading and login, state=%+v", s.community.publicUser)
	}

	close(releaseAlice)
	s.openPublicUserProfile("bob", "leaderboard")
	waitAsyncUpdates(t, pending, tt, func() bool {
		return s.community.publicUser.loadedLogin == "bob" && !s.community.publicUser.loading
	})
	requireTexts(t, tt, "Bob Real")
}

func TestSearchAtHandleLightboxNoExtraBrowserAndFilterReconcile(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	srv, _ := newMockCommunityServer(t)
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	s := readyState("leaderboard")
	s.ctx = t.Context()
	pending := make(chan func(), 16)
	s.updateWindow = func(fn func()) { pending <- fn }

	tt := renderThemed(s.view, 1200, 840)
	settleFrames(tt)

	// Set a stale engine filter that does not exist in community runs, then switch to Community Runs.
	s.community.leaderboard.filters.Engine = "nonexistent-engine"
	click(t, tt, l10n.TR("community.leaderboard.tab.submissions"))
	waitAsyncUpdates(t, pending, tt, func() bool { return s.community.leaderboard.publicLoaded && !s.community.leaderboard.publicFetching })
	if s.community.leaderboard.filters.Engine != "" {
		t.Fatalf("expected stale engine filter reconciled to empty, got %q", s.community.leaderboard.filters.Engine)
	}

	// Searching with leading @handle must match the submission.
	s.community.leaderboard.filters.Query = "@alice"
	settleFrames(tt)
	requireTexts(t, tt, "Qwen3 8B", "@alice")

	// Pelican gallery must match @alice and its lightbox must not show an extra Open in Browser button.
	click(t, tt, l10n.TR("community.leaderboard.tab.pelican"))
	waitAsyncUpdates(t, pending, tt, func() bool { return s.community.leaderboard.pelicanLoaded && !s.community.leaderboard.pelicanFetching })
	s.community.leaderboard.pelicanQuery = "@alice"
	settleFrames(tt)
	click(t, tt, l10n.TRf("community.pelican.preview_aria", "model", "Qwen3 8B"))
	settleFrames(tt)
	if !s.community.leaderboard.lightboxOpen {
		t.Fatal("expected Pelican lightbox dialog to open")
	}
	lightboxTT := renderThemed(s.renderPelicanLightboxDialog, 1000, 760)
	settleFrames(lightboxTT)
	if _, ok := lightboxTT.Find(l10n.TR("community.action.open_in_browser")); ok {
		t.Fatal("expected Pelican lightbox footer not to include an extra Open in Browser button")
	}
}

func TestSpaceInvalidationOverridesInFlightSlowLoadAndPreservesOriginScroll(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	releaseFirstProfile := make(chan struct{})
	firstProfileBlocked := make(chan struct{})
	var closeFirstOnce sync.Once
	closeFirst := func() { closeFirstOnce.Do(func() { close(releaseFirstProfile) }) }
	var profileCalls, subCalls atomic.Int32
	var hasNewSub atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rest/v1/rpc/ensure_my_profile":
			if profileCalls.Add(1) == 1 {
				close(firstProfileBlocked)
				select {
				case <-releaseFirstProfile:
				case <-r.Context().Done():
					return
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "user_id": "id-alice", "github_login": "alice",
				"display_name": "Alice", "bio": "Bio", "trust_level": "trusted",
			})
		case "/rest/v1/benchmark_submissions":
			subCalls.Add(1)
			if !hasNewSub.Load() {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 99, "artifact_id": "qwen3-8b-q4", "engine": "llama.cpp", "backend": "metal",
				"suite": "zh-core", "bundle_version": "3.1.0", "scorer_version": "phase2.v3",
				"reasoning_mode": "on", "speed_metric": "decode_tps",
				"visibility": "public", "note": "Freshly shared run", "status": "approved",
			}})
		case "/rest/v1/feedback_tickets":
			_, _ = w.Write([]byte(`[]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	defer closeFirst()

	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")
	signInSharer(t, "alice")

	s := readyState("reports")
	s.ctx = t.Context()
	for i := range 24 {
		s.reports = append(s.reports, core.ReportSummary{
			ReportId: fmt.Sprintf("rep-%02d", i+1),
		})
	}
	pending := make(chan func(), 16)
	s.updateWindow = func(fn func()) { pending <- fn }

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	// Set a non-zero scroll offset on reports right before opening My Space.
	s.pageScroll().ScrollTo(0, 200, ui.Animation{})
	settleFrames(tt)
	if got := s.scrolls["reports"].Y(); got != 200 {
		t.Fatalf("expected reports scroll offset settled at 200 before opening My Space, got %.1f (maxY=%.1f)", got, s.scrolls["reports"].MaxY())
	}

	// Open My Space: first load starts with slow profile RPC and empty submissions.
	s.openMySpace(spaceTabSubmissions, 0)
	settleFrames(tt)
	if got := s.scrolls["reports"].Y(); got != 200 {
		t.Fatalf("expected reports scroll offset preserved at 200, got %.1f", got)
	}
	if !s.community.space.loading {
		t.Fatal("expected initial slow My Space load to be in flight")
	}
	select {
	case <-firstProfileBlocked:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial slow profile RPC to start")
	}

	// Simulate report share succeeding while the first My Space load is still in flight.
	hasNewSub.Store(true)
	s.invalidateSpaceCache("id-alice")
	s.openMySpace(spaceTabSubmissions, 0)
	waitAsyncUpdates(t, pending, tt, func() bool {
		return len(s.community.space.submissions) == 1 && !s.community.space.loading
	})
	requireTexts(t, tt, "Freshly shared run")

	// Release the stale first load and drain its callback; it must not overwrite the new submission.
	closeFirst()
	waitShareUpdate(t, pending)
	settleFrames(tt)
	if len(s.community.space.submissions) != 1 || s.community.space.submissions[0].Note != "Freshly shared run" {
		t.Fatalf("expected stale first load ignored, got submissions=%+v", s.community.space.submissions)
	}
	if subCalls.Load() < 2 {
		t.Fatalf("expected at least 2 submissions fetches, got %d", subCalls.Load())
	}

	s.navigateToNow("reports", "")
	settleFrames(tt)
	if got := s.scrolls["reports"].Y(); got != 200 {
		t.Fatalf("expected reports scroll offset still preserved at 200 after returning, got %.1f", got)
	}
}
