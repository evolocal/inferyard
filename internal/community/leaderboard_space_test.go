package community

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func writeTestCredentials(t *testing.T, supabaseURL, userID, login, token, refresh string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "auth.json")
	t.Setenv("INFERYARD_AUTH_PATH", path)
	t.Setenv("INFERYARD_SUPABASE_URL", supabaseURL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "test-pub-key")
	raw, err := json.Marshal(Credentials{
		SchemaVersion: 1,
		SupabaseURL:   supabaseURL,
		AccessToken:   token,
		RefreshToken:  refresh,
		UserID:        userID,
		GitHubLogin:   login,
		AvatarURL:     "https://example.test/avatar.png",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFetchPublicBenchmarksWithColumnFallbackAndSVGs(t *testing.T) {
	var aggCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/rest/v1/public_community_aggregates":
			aggCalls.Add(1)
			sel := r.URL.Query().Get("select")
			if strings.Contains(sel, "median_peak_mem_bytes") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"42703","message":"column median_peak_mem_bytes does not exist"}`))
				return
			}
			w.Header().Set("Content-Range", "0-0/1")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte(`[{"artifact_id":"qwen3-8b-q4","hardware_class":"apple-m4-max-64gb","engine":"llama.cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":48.5,"median_pass_rate":0.9,"sample_count":3,"contributor_count":2,"updated_at":"2026-12-01T00:00:00Z"}]`))
		case r.URL.Path == "/rest/v1/public_benchmark_submissions":
			w.Header().Set("Content-Range", "0-0/1")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"id":11,"artifact_id":"qwen3-8b-q4","engine":"llama.cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","speed_tps":50.1,"passed":9,"total":10,"pass_rate":0.9,"hardware_label":"Apple M4 Max 64GB","hardware_class":"apple-m4-max-64gb","visibility":"public","submitter_login":"alice","verified_at":"2026-12-02T00:00:00Z","created_at":"2026-12-02T00:00:00Z","model_title":"Qwen3 8B","model_quantization":"Q4_K_M","model_publisher":"Qwen"}]`))
		case r.URL.Path == "/rest/v1/public_benchmark_svgs":
			w.Header().Set("Content-Range", "0-0/7")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte(`[{"submission_id":21,"case_id":"pelican-1","svg":"<svg viewBox='0 0 100 100'><circle cx='50' cy='50' r='20'/></svg>","artifact_id":"qwen3-8b-q4","engine":"llama.cpp","backend":"metal","bundle_version":"1.0.0","reasoning_mode":"on","speed_metric":"decode_tps","speed_tps":42.0,"hardware_label":"Apple M4 Max 64GB","hardware_class":"apple-m4-max-64gb","submitter_login":"alice","verified_at":"2026-12-02T00:00:00Z","model_title":"Qwen3 8B","model_quantization":"Q4_K_M"}]`))
		case r.URL.Path == "/rest/v1/public_user_profiles":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"github_login":"alice","display_name":"Alice","avatar_url":"","bio":"Local LLM fan","created_at":"2026-10-01T00:00:00Z"}]`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "test-pub-key")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())

	res, err := FetchPublicBenchmarks(context.Background(), srv.Client())
	if err != nil {
		t.Fatalf("FetchPublicBenchmarks failed: %v", err)
	}
	if aggCalls.Load() != 3 {
		t.Fatalf("expected 3 aggregate calls (fallback), got %d", aggCalls.Load())
	}
	if len(res.Aggregates) != 1 || res.AggregateTotal != 1 {
		t.Fatalf("unexpected aggregates: %+v total=%d", res.Aggregates, res.AggregateTotal)
	}
	if len(res.Submissions) != 1 || res.Submissions[0].SubmitterLogin != "alice" {
		t.Fatalf("unexpected submissions: %+v", res.Submissions)
	}

	svgs, err := FetchPublicBenchmarkSVGs(context.Background(), 0, 23, srv.Client())
	if err != nil {
		t.Fatalf("FetchPublicBenchmarkSVGs failed: %v", err)
	}
	if len(svgs.Rows) != 1 || !svgs.HasTotal || svgs.Total != 7 {
		t.Fatalf("unexpected svgs: %+v", svgs)
	}

	prof, err := FetchPublicUserProfile(context.Background(), "alice", srv.Client())
	if err != nil || prof == nil || prof.DisplayName != "Alice" {
		t.Fatalf("unexpected public profile: %+v err=%v", prof, err)
	}
	userSubs, err := FetchPublicUserSubmissions(context.Background(), "alice", srv.Client())
	if err != nil || len(userSubs) != 1 || userSubs[0].ID != 11 {
		t.Fatalf("unexpected public user submissions: %+v err=%v", userSubs, err)
	}
}

func TestSpaceAPIsAndTokenRefreshRetry(t *testing.T) {
	var refreshed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/v1/token":
			refreshed.Store(true)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"access_token":"fresh-token","refresh_token":"fresh-refresh"}`))
		case "/auth/v1/user":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"uid-1","identities":[{"provider":"github","identity_data":{"user_name":"alice","avatar_url":"https://example.test/a.png"}}]}`))
		case "/rest/v1/rpc/ensure_my_profile":
			if r.Header.Get("Authorization") != "Bearer fresh-token" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"message":"expired"}`))
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":1,"user_id":"uid-1","github_login":"alice","display_name":"Alice","bio":"Hi","trust_level":"trusted"}`))
		case "/rest/v1/user_profiles":
			if r.Method != http.MethodPatch {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"id":1,"user_id":"uid-1","github_login":"alice","display_name":"Alice Updated","bio":"New Bio","trust_level":"trusted"}]`))
		case "/rest/v1/benchmark_submissions":
			if r.Method == http.MethodGet {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`[{"id":7,"artifact_id":"qwen3-8b-q4","engine":"llama.cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","visibility":"public","note":"ok","status":"approved","created_at":"2026-12-01T00:00:00Z"}]`))
				return
			}
			if r.Method == http.MethodPatch {
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`[{"id":7,"visibility":"anonymous","note":"edited","status":"approved"}]`))
				return
			}
		case "/rest/v1/rpc/withdraw_submission":
			w.WriteHeader(http.StatusNoContent)
		case "/rest/v1/rpc/delete_withdrawn_submission":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`true`))
		case "/rest/v1/feedback_tickets":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`[{"id":42,"schema_version":"feedback-ticket.v1","source":"studio","category":"bug","title":"Crash","description":"Details","status":"open","diagnostics":{"os":"darwin"},"attachments":[{"path":"uid-1/42/shot.png","filename":"shot.png","content_type":"image/png","size_bytes":1234,"width":800,"height":600}],"created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00Z"}]`))
		case "/rest/v1/rpc/close_my_feedback_ticket":
			w.WriteHeader(http.StatusNoContent)
		case "/functions/v1/inferyard-feedback":
			if r.Method != http.MethodDelete || r.URL.Query().Get("id") != "42" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"outcome":"deleted","ticket_id":42}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "uid-1", "alice", "stale-token", "old-refresh")

	prof, err := EnsureAndFetchMyProfile(context.Background(), "uid-1", srv.Client())
	if err != nil {
		t.Fatalf("EnsureAndFetchMyProfile failed: %v", err)
	}
	if !refreshed.Load() || prof == nil || prof.GitHubLogin != "alice" {
		t.Fatalf("expected token refresh and profile, refreshed=%v prof=%+v", refreshed.Load(), prof)
	}

	updatedProf, err := UpdateMyProfile(context.Background(), "uid-1", "Alice Updated", "New Bio", srv.Client())
	if err != nil || updatedProf.DisplayName != "Alice Updated" {
		t.Fatalf("UpdateMyProfile failed: %+v err=%v", updatedProf, err)
	}

	subs, err := FetchMySubmissions(context.Background(), "uid-1", srv.Client())
	if err != nil || len(subs) != 1 || subs[0].ID != 7 {
		t.Fatalf("FetchMySubmissions failed: %+v err=%v", subs, err)
	}

	editedSub, err := UpdateMySubmission(context.Background(), "uid-1", 7, "anonymous", "edited", srv.Client())
	if err != nil || editedSub.Visibility != "anonymous" || editedSub.Note != "edited" {
		t.Fatalf("UpdateMySubmission failed: %+v err=%v", editedSub, err)
	}

	if err := WithdrawMySubmission(context.Background(), "uid-1", 7, srv.Client()); err != nil {
		t.Fatalf("WithdrawMySubmission failed: %v", err)
	}
	if err := DeleteMyWithdrawnSubmission(context.Background(), "uid-1", 7, srv.Client()); err != nil {
		t.Fatalf("DeleteMyWithdrawnSubmission failed: %v", err)
	}

	tickets, err := FetchMyFeedbackTickets(context.Background(), "uid-1", srv.Client())
	if err != nil || len(tickets) != 1 || tickets[0].ID != 42 || len(tickets[0].Attachments) != 1 || tickets[0].Attachments[0].Filename != "shot.png" {
		t.Fatalf("FetchMyFeedbackTickets failed: %+v err=%v", tickets, err)
	}
	if err := CloseMyFeedbackTicket(context.Background(), "uid-1", 42, srv.Client()); err != nil {
		t.Fatalf("CloseMyFeedbackTicket failed: %v", err)
	}
	if err := DeleteMyFeedbackTicket(context.Background(), "uid-1", 42, srv.Client()); err != nil {
		t.Fatalf("DeleteMyFeedbackTicket failed: %v", err)
	}
}
