package pages

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"inferyard/studio/internal/l10n"
)

type mockCommunityServer struct {
	mu          sync.Mutex
	profileName string
	profileBio  string
	subVis      string
	subNote     string
	subStatus   string
	subDeleted  bool
	fbStatus    string
	fbDeleted   bool
}

func newMockCommunityServer(t *testing.T) (*httptest.Server, *mockCommunityServer) {
	t.Helper()
	st := &mockCommunityServer{
		profileName: "Alice Dev",
		profileBio:  "Runs local models on Mac Studio",
		subVis:      "public",
		subNote:     "Metal default preset",
		subStatus:   "approved",
		fbStatus:    "open",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		defer st.mu.Unlock()
		switch r.URL.Path {
		case "/rest/v1/public_community_aggregates":
			w.Header().Set("Content-Range", "0-0/1")
			_, _ = w.Write([]byte(`[{"artifact_id":"qwen3-8b-q4","hardware_class":"apple-m4-max-64gb","engine":"llama.cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":52.4,"p25_tps":48.0,"p75_tps":56.0,"median_pass_rate":0.92,"sample_count":4,"contributor_count":3,"updated_at":"2026-12-10T00:00:00Z"}]`))
		case "/rest/v1/public_benchmark_submissions":
			w.Header().Set("Content-Range", "0-0/1")
			_, _ = w.Write([]byte(`[{"id":101,"artifact_id":"qwen3-8b-q4","engine":"llama.cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","speed_tps":54.2,"passed":9,"total":10,"pass_rate":0.9,"hardware_label":"Apple M4 Max 64GB","hardware_class":"apple-m4-max-64gb","visibility":"public","submitter_login":"alice","verified_at":"2026-12-10T00:00:00Z","created_at":"2026-12-10T00:00:00Z","model_title":"Qwen3 8B","model_quantization":"Q4_K_M","model_publisher":"Qwen"}]`))
		case "/rest/v1/public_benchmark_svgs":
			w.Header().Set("Content-Range", "0-0/1")
			_, _ = w.Write([]byte(`[{"submission_id":202,"case_id":"pelican-bike","svg":"<svg viewBox='0 0 120 120'><circle cx='60' cy='60' r='30' fill='#2563eb'/></svg>","artifact_id":"qwen3-8b-q4","engine":"llama.cpp","backend":"metal","bundle_version":"1.0.0","reasoning_mode":"on","speed_metric":"decode_tps","speed_tps":44.0,"hardware_label":"Apple M4 Max 64GB","hardware_class":"apple-m4-max-64gb","submitter_login":"alice","verified_at":"2026-12-10T00:00:00Z","model_title":"Qwen3 8B","model_quantization":"Q4_K_M"}]`))
		case "/rest/v1/public_user_profiles":
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"github_login": "alice",
				"display_name": st.profileName,
				"avatar_url":   "",
				"bio":          st.profileBio,
				"created_at":   "2026-10-01T00:00:00Z",
			}})
		case "/rest/v1/rpc/ensure_my_profile":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":           1,
				"user_id":      "id-alice",
				"github_login": "alice",
				"display_name": st.profileName,
				"avatar_url":   "",
				"bio":          st.profileBio,
				"trust_level":  "trusted",
			})
		case "/rest/v1/user_profiles":
			if r.Method == http.MethodPatch {
				var body struct {
					DisplayName string `json:"display_name"`
					Bio         string `json:"bio"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				st.profileName = body.DisplayName
				st.profileBio = body.Bio
				_ = json.NewEncoder(w).Encode([]map[string]any{{
					"id":           1,
					"user_id":      "id-alice",
					"github_login": "alice",
					"display_name": st.profileName,
					"bio":          st.profileBio,
					"trust_level":  "trusted",
				}})
				return
			}
			w.WriteHeader(http.StatusMethodNotAllowed)
		case "/rest/v1/benchmark_submissions":
			if r.Method == http.MethodGet {
				if st.subDeleted {
					_, _ = w.Write([]byte(`[]`))
					return
				}
				_ = json.NewEncoder(w).Encode([]map[string]any{{
					"id":             77,
					"artifact_id":    "qwen3-8b-q4",
					"engine":         "llama.cpp",
					"backend":        "metal",
					"suite":          "zh-core",
					"bundle_version": "3.1.0",
					"scorer_version": "phase2.v3",
					"reasoning_mode": "on",
					"speed_metric":   "decode_tps",
					"speed_tps":      54.2,
					"passed":         9,
					"total":          10,
					"pass_rate":      0.9,
					"hardware_label": "Apple M4 Max 64GB",
					"hardware_class": "apple-m4-max-64gb",
					"visibility":     st.subVis,
					"note":           st.subNote,
					"status":         st.subStatus,
					"created_at":     "2026-12-10T00:00:00Z",
				}})
				return
			}
			if r.Method == http.MethodPatch {
				var body struct {
					Visibility string `json:"visibility"`
					Note       string `json:"note"`
				}
				_ = json.NewDecoder(r.Body).Decode(&body)
				st.subVis = body.Visibility
				st.subNote = body.Note
				_ = json.NewEncoder(w).Encode([]map[string]any{{
					"id":         77,
					"visibility": st.subVis,
					"note":       st.subNote,
					"status":     st.subStatus,
				}})
				return
			}
		case "/rest/v1/rpc/withdraw_submission":
			st.subStatus = "withdrawn"
			w.WriteHeader(http.StatusNoContent)
		case "/rest/v1/rpc/delete_withdrawn_submission":
			st.subDeleted = true
			_, _ = w.Write([]byte(`true`))
		case "/rest/v1/feedback_tickets":
			if st.fbDeleted {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id":          42,
				"source":      "studio",
				"category":    "feature",
				"title":       "Built-in leaderboard request",
				"description": "Show leaderboard directly inside Studio",
				"status":      st.fbStatus,
				"admin_reply": "Shipped in this build!",
				"diagnostics": map[string]any{"os": "darwin"},
				"created_at":  "2026-12-10T00:00:00Z",
				"updated_at":  "2026-12-10T00:00:00Z",
			}})
		case "/rest/v1/rpc/close_my_feedback_ticket":
			st.fbStatus = "closed"
			w.WriteHeader(http.StatusNoContent)
		case "/functions/v1/inferyard-feedback":
			if r.Method == http.MethodDelete && r.URL.Query().Get("id") == "42" {
				st.fbDeleted = true
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"outcome":"deleted","ticket_id":42}`))
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, st
}

func waitAsyncUpdates(t *testing.T, pending chan func(), tt *ui.Tester, cond func() bool) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for !cond() {
		select {
		case fn := <-pending:
			fn()
			settleFrames(tt)
		case <-deadline:
			t.Fatal("timed out waiting for async community update")
		}
	}
}

func TestLeaderboardTabsPelicanAndPublicUserInApp(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageZhHans))
	srv, _ := newMockCommunityServer(t)
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	s := readyState("benchmarks")
	s.ctx = t.Context()
	pending := make(chan func(), 16)
	s.updateWindow = func(fn func()) { pending <- fn }

	tt := renderThemed(func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Box().Style(style.Width(232), style.Height(style.Fill)).Children(func() { s.leftNav() })
			ui.Column().Style(style.Grow(1), style.Height(style.Fill)).Children(func() { s.contentView() })
		})
	}, 1240, 860)
	settleFrames(tt)

	// Open built-in leaderboard from sidebar without launching an external browser.
	click(t, tt, l10n.TR("shell.nav.leaderboard"))
	settleFrames(tt)
	if canonicalPageID(s.selected) != "leaderboard" {
		t.Fatalf("expected selected page leaderboard, got %q", s.selected)
	}

	// Switch to Community Aggregates and verify fetched mock row renders.
	click(t, tt, l10n.TR("community.leaderboard.tab.aggregates"))
	waitAsyncUpdates(t, pending, tt, func() bool { return s.community.leaderboard.publicLoaded && !s.community.leaderboard.publicFetching })
	requireTexts(t, tt, "52.4 tok/s")

	// Switch to Community Runs and click @alice to view public profile in-app.
	click(t, tt, l10n.TR("community.leaderboard.tab.submissions"))
	settleFrames(tt)
	click(t, tt, "@alice")
	waitAsyncUpdates(t, pending, tt, func() bool { return s.community.publicUser.loadedLogin == "alice" && !s.community.publicUser.loading })
	requireTexts(t, tt, "Alice Dev", "Runs local models on Mac Studio")

	// Verify activeBackAction returns from public user profile to leaderboard.
	if s.community.publicUser.login != "alice" {
		t.Fatalf("expected active public user alice, got %q", s.community.publicUser.login)
	}
	s.closePublicUserProfile()
	settleFrames(tt)
	if s.community.publicUser.login != "" {
		t.Fatalf("expected public user cleared after back action, got %q", s.community.publicUser.login)
	}

	// Switch to Pelican Gallery, open lightbox, and copy SVG source.
	click(t, tt, l10n.TR("community.leaderboard.tab.pelican"))
	waitAsyncUpdates(t, pending, tt, func() bool { return s.community.leaderboard.pelicanLoaded && !s.community.leaderboard.pelicanFetching })
	click(t, tt, l10n.TRf("community.pelican.preview_aria", "model", "Qwen3 8B"))
	settleFrames(tt)
	if !s.community.leaderboard.lightboxOpen {
		t.Fatal("expected Pelican lightbox dialog to open")
	}
	click(t, tt, l10n.TR("community.pelican.copy_svg"))
	settleFrames(tt)
	if !strings.Contains(tt.Clipboard(), "<svg") {
		t.Fatalf("expected SVG source copied to clipboard, got %q", tt.Clipboard())
	}
}

func TestMySpaceSignedOutAndSignedInManagementInApp(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	srv, st := newMockCommunityServer(t)
	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")

	s := readyState("space")
	s.ctx = t.Context()
	pending := make(chan func(), 16)
	s.updateWindow = func(fn func()) { pending <- fn }

	tt := renderThemed(func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Box().Style(style.Width(232), style.Height(style.Fill)).Children(func() { s.leftNav() })
			ui.Column().Style(style.Grow(1), style.Height(style.Fill)).Children(func() { s.contentView() })
		})
	}, 1240, 860)
	settleFrames(tt)

	// Signed-out empty state.
	requireTexts(t, tt, l10n.TR("community.space.signed_out.title"), l10n.TR("settings.community.sign_in"))

	// Sign in and navigate via sidebar account bar into built-in My Space.
	signInSharer(t, "alice")
	s.navigateTo("overview", "")
	settleFrames(tt)
	click(t, tt, "@alice · "+l10n.TR("shell.account.workspace_hint"))
	waitAsyncUpdates(t, pending, tt, func() bool { return s.community.space.loadedForUserID == "id-alice" && !s.community.space.loading })
	if canonicalPageID(s.selected) != "space" {
		t.Fatalf("expected page space after clicking account bar, got %q", s.selected)
	}
	requireTexts(t, tt, "Alice Dev", "Metal default preset")

	// Edit profile inline and save.
	click(t, tt, l10n.TR("community.space.profile.edit"))
	settleFrames(tt)
	s.community.space.draftDisplayName = "Alice Renamed"
	s.community.space.draftBio = "Updated bio"
	settleFrames(tt)
	click(t, tt, l10n.TR("community.space.profile.save"))
	waitAsyncUpdates(t, pending, tt, func() bool { return !s.community.space.editingProfile && !s.community.space.savingProfile })
	requireTexts(t, tt, "Alice Renamed", "Updated bio")

	// Edit submission visibility + note.
	click(t, tt, l10n.TR("community.space.submissions.edit"))
	settleFrames(tt)
	s.community.space.draftSubVis = "anonymous"
	s.community.space.draftSubNote = "Edited note"
	settleFrames(tt)
	click(t, tt, l10n.TR("community.space.profile.save"))
	waitAsyncUpdates(t, pending, tt, func() bool { return s.community.space.editSubID == 0 && s.community.space.savingSubID == 0 })
	st.mu.Lock()
	gotVis, gotNote := st.subVis, st.subNote
	st.mu.Unlock()
	if gotVis != "anonymous" || gotNote != "Edited note" {
		t.Fatalf("expected submission patch applied, got vis=%q note=%q", gotVis, gotNote)
	}

	// Withdraw submission via confirmation modal, then delete withdrawn record.
	click(t, tt, l10n.TR("community.space.submissions.withdraw"))
	settleFrames(tt)
	click(t, tt, l10n.TR("community.space.submissions.withdraw"))
	waitAsyncUpdates(t, pending, tt, func() bool {
		return len(s.community.space.submissions) == 1 && s.community.space.submissions[0].Status == "withdrawn" && s.community.space.busySubID == 0
	})

	click(t, tt, l10n.TR("community.space.submissions.delete"))
	settleFrames(tt)
	click(t, tt, l10n.TR("community.space.submissions.delete"))
	waitAsyncUpdates(t, pending, tt, func() bool { return len(s.community.space.submissions) == 0 && s.community.space.busySubID == 0 })

	// Switch to My Feedback tab, verify admin reply, close, and delete ticket.
	click(t, tt, l10n.TRf("community.space.tab.feedback", "count", 1))
	settleFrames(tt)
	requireTexts(t, tt, "Built-in leaderboard request", "Shipped in this build!")

	click(t, tt, l10n.TR("community.space.feedback.close"))
	waitAsyncUpdates(t, pending, tt, func() bool {
		return len(s.community.space.tickets) == 1 && s.community.space.tickets[0].Status == "closed" && s.community.space.busyTicketID == 0
	})

	click(t, tt, l10n.TR("community.space.feedback.delete"))
	settleFrames(tt)
	click(t, tt, l10n.TR("community.space.feedback.delete"))
	waitAsyncUpdates(t, pending, tt, func() bool { return len(s.community.space.tickets) == 0 && s.community.space.busyTicketID == 0 })

	st.mu.Lock()
	subDeleted, fbDeleted := st.subDeleted, st.fbDeleted
	st.mu.Unlock()
	if !subDeleted || !fbDeleted {
		t.Fatalf("expected server deletions recorded, subDeleted=%v fbDeleted=%v", subDeleted, fbDeleted)
	}
}

func TestFeedbackReceiptNavigatesToInAppMySpace(t *testing.T) {
	t.Cleanup(l10n.SetTestLocale(l10n.LanguageEn))
	srv, _ := newMockCommunityServer(t)
	s := setupFeedbackFixture(t, "overview")
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	signInSharer(t, "alice")
	pending := make(chan func(), 16)
	s.updateWindow = func(fn func()) { pending <- fn }

	s.feedbackDialog.open = true
	s.feedbackDialog.result.TicketID = 42
	s.feedbackDialog.result.WorkspaceURL = "https://evolocal.ai/me#feedback-42"

	tt := renderThemed(s.view, 1120, 820)
	settleFrames(tt)

	click(t, tt, l10n.TR("feedback.receipt.open_space"))
	settleFrames(tt)
	if s.feedbackDialog.open {
		t.Fatal("expected feedback dialog to close when navigating to My Space")
	}
	if canonicalPageID(s.selected) != "space" || s.community.space.tab != spaceTabFeedback || s.community.space.highlightTicketID != 42 {
		t.Fatalf("expected in-app navigation to space feedback #42, got page=%q tab=%d highlight=%d",
			s.selected, s.community.space.tab, s.community.space.highlightTicketID)
	}
	// Drain the async My Space fetch started by openMySpace before t.TempDir cleanup
	// removes INFERYARD_AUTH_PATH; otherwise background auth reads can race RemoveAll on Windows.
	waitAsyncUpdates(t, pending, tt, func() bool {
		return s.community.space.loadedForUserID == "id-alice" && !s.community.space.loading
	})
	if len(s.community.space.tickets) != 1 || s.community.space.tickets[0].ID != 42 {
		t.Fatalf("expected ticket #42 loaded in My Space, got %+v", s.community.space.tickets)
	}
}
