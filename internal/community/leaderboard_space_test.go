package community

import (
	"context"
	"encoding/json"
	"errors"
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
		SchemaVersion: 1, SupabaseURL: supabaseURL, AccessToken: token, RefreshToken: refresh,
		UserID: userID, GitHubLogin: login, AvatarURL: "https://example.test/avatar.png",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFetchPublicBenchmarksCategoryScoresFallbacksAndSVGs(t *testing.T) {
	var aggCalls, pubCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sel := r.URL.Query().Get("select")
		switch r.URL.Path {
		case "/rest/v1/public_community_aggregates":
			aggCalls.Add(1)
			if strings.Contains(sel, "median_peak_mem_bytes") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"42703","message":"column median_peak_mem_bytes does not exist"}`))
				return
			}
			w.Header().Set("Content-Range", "0-0/1")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte(`[{"artifact_id":"qwen3-8b-q4","hardware_class":"apple-m4-max-64gb","engine":"llama.cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":48.5,"median_pass_rate":0.9,"sample_count":3,"contributor_count":2,"updated_at":"2026-12-01T00:00:00Z"}]`))
		case "/rest/v1/public_benchmark_submissions":
			pubCalls.Add(1)
			if strings.Contains(sel, "category_scores") {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"code":"42703","message":"column category_scores does not exist"}`))
				return
			}
			w.Header().Set("Content-Range", "0-0/1")
			_, _ = w.Write([]byte(`[{"id":11,"artifact_id":"qwen3-8b-q4","engine":"llama.cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","speed_tps":50.1,"passed":9,"total":10,"pass_rate":0.9,"hardware_label":"Apple M4 Max 64GB","hardware_class":"apple-m4-max-64gb","visibility":"public","submitter_login":"alice","verified_at":"2026-12-02T00:00:00Z","created_at":"2026-12-02T00:00:00Z","model_title":"Qwen3 8B","model_quantization":"Q4_K_M","model_publisher":"Qwen"}]`))
		case "/rest/v1/public_benchmark_svgs":
			w.Header().Set("Content-Range", "0-0/7")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte(`[{"submission_id":21,"case_id":"pelican-1","svg":"<svg viewBox='0 0 100 100'><circle cx='50' cy='50' r='20'/></svg>","artifact_id":"qwen3-8b-q4","engine":"llama.cpp","backend":"metal","bundle_version":"1.0.0","reasoning_mode":"on","speed_metric":"decode_tps","speed_tps":42.0,"hardware_label":"Apple M4 Max 64GB","hardware_class":"apple-m4-max-64gb","submitter_login":"alice","verified_at":"2026-12-02T00:00:00Z","model_title":"Qwen3 8B","model_quantization":"Q4_K_M"}]`))
		case "/rest/v1/public_user_profiles":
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
		t.Fatalf("FetchPublicBenchmarks: %v", err)
	}
	if aggCalls.Load() < 2 || pubCalls.Load() < 2 || len(res.Aggregates) != 1 || res.AggregateTotal != 1 || len(res.Submissions) != 1 || res.Submissions[0].SubmitterLogin != "alice" {
		t.Fatalf("unexpected benchmarks/fallbacks: aggCalls=%d pubCalls=%d res=%+v", aggCalls.Load(), pubCalls.Load(), res)
	}
	if svgs, err := FetchPublicBenchmarkSVGs(context.Background(), 0, 23, srv.Client()); err != nil || len(svgs.Rows) != 1 || !svgs.HasTotal || svgs.Total != 7 {
		t.Fatalf("unexpected svgs: %+v err=%v", svgs, err)
	}
	if prof, err := FetchPublicUserProfile(context.Background(), "alice", srv.Client()); err != nil || prof == nil || prof.DisplayName != "Alice" {
		t.Fatalf("unexpected public profile: %+v err=%v", prof, err)
	}
	if userSubs, err := FetchPublicUserSubmissions(context.Background(), "alice", srv.Client()); err != nil || len(userSubs) != 1 || userSubs[0].ID != 11 {
		t.Fatalf("unexpected public user submissions: %+v err=%v", userSubs, err)
	}
}

func TestSpaceAPIsAndTokenRefreshRetry(t *testing.T) {
	var refreshed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/v1/token":
			refreshed.Store(true)
			_, _ = w.Write([]byte(`{"access_token":"fresh-token","refresh_token":"fresh-refresh"}`))
		case "/auth/v1/user":
			_, _ = w.Write([]byte(`{"id":"uid-1","identities":[{"provider":"github","identity_data":{"user_name":"alice","avatar_url":"https://example.test/a.png"}}]}`))
		case "/rest/v1/rpc/ensure_my_profile":
			if r.Header.Get("Authorization") != "Bearer fresh-token" {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"message":"expired"}`))
				return
			}
			_, _ = w.Write([]byte(`{"id":1,"user_id":"uid-1","github_login":"alice","display_name":"Alice","bio":"Hi","trust_level":"trusted"}`))
		case "/rest/v1/user_profiles":
			if r.Method != http.MethodPatch {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			_, _ = w.Write([]byte(`[{"id":1,"user_id":"uid-1","github_login":"alice","display_name":"Alice Updated","bio":"New Bio","trust_level":"trusted"}]`))
		case "/rest/v1/benchmark_submissions":
			if r.Method == http.MethodGet {
				_, _ = w.Write([]byte(`[{"id":7,"artifact_id":"qwen3-8b-q4","engine":"llama.cpp","backend":"metal","suite":"zh-os-ops","bundle_version":"1.0.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","category_scores":{"os_macos":{"passed":9,"total":10,"pass_rate":0.9}},"visibility":"public","note":"ok","status":"approved","created_at":"2026-12-01T00:00:00Z"}]`))
				return
			}
			if r.Method == http.MethodPatch {
				_, _ = w.Write([]byte(`[{"id":7,"visibility":"anonymous","note":"edited","status":"approved"}]`))
				return
			}
		case "/rest/v1/rpc/withdraw_submission":
			w.WriteHeader(http.StatusNoContent)
		case "/rest/v1/rpc/delete_withdrawn_submission":
			_, _ = w.Write([]byte(`true`))
		case "/rest/v1/feedback_tickets":
			_, _ = w.Write([]byte(`[{"id":42,"schema_version":"feedback-ticket.v1","source":"studio","category":"bug","title":"Crash","description":"Details","status":"open","diagnostics":{"os":"darwin"},"attachments":[{"path":"uid-1/42/shot.png","filename":"shot.png","content_type":"image/png","size_bytes":1234,"width":800,"height":600}],"created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T00:00:00Z"}]`))
		case "/rest/v1/rpc/close_my_feedback_ticket":
			w.WriteHeader(http.StatusNoContent)
		case "/functions/v1/inferyard-feedback":
			if r.Method != http.MethodDelete || r.URL.Query().Get("id") != "42" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			_, _ = w.Write([]byte(`{"outcome":"deleted","ticket_id":42}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "uid-1", "alice", "stale-token", "old-refresh")

	prof, err := EnsureAndFetchMyProfile(context.Background(), "uid-1", srv.Client())
	if err != nil || !refreshed.Load() || prof == nil || prof.GitHubLogin != "alice" {
		t.Fatalf("EnsureAndFetchMyProfile: refreshed=%v prof=%+v err=%v", refreshed.Load(), prof, err)
	}
	if updated, err := UpdateMyProfile(context.Background(), "uid-1", "Alice Updated", "New Bio", srv.Client()); err != nil || updated.DisplayName != "Alice Updated" {
		t.Fatalf("UpdateMyProfile: %+v err=%v", updated, err)
	}
	subs, err := FetchMySubmissions(context.Background(), "uid-1", srv.Client())
	if err != nil || len(subs) != 1 || subs[0].ID != 7 || subs[0].CategoryScores["os_macos"].Passed != 9 {
		t.Fatalf("FetchMySubmissions: %+v err=%v", subs, err)
	}
	if edited, err := UpdateMySubmission(context.Background(), "uid-1", 7, "anonymous", "edited", srv.Client()); err != nil || edited.Visibility != "anonymous" || edited.Note != "edited" {
		t.Fatalf("UpdateMySubmission: %+v err=%v", edited, err)
	}
	if err := WithdrawMySubmission(context.Background(), "uid-1", 7, srv.Client()); err != nil {
		t.Fatalf("WithdrawMySubmission: %v", err)
	}
	if err := DeleteMyWithdrawnSubmission(context.Background(), "uid-1", 7, srv.Client()); err != nil {
		t.Fatalf("DeleteMyWithdrawnSubmission: %v", err)
	}
	tickets, err := FetchMyFeedbackTickets(context.Background(), "uid-1", srv.Client())
	if err != nil || len(tickets) != 1 || tickets[0].ID != 42 || len(tickets[0].Attachments) != 1 || tickets[0].Attachments[0].Filename != "shot.png" {
		t.Fatalf("FetchMyFeedbackTickets: %+v err=%v", tickets, err)
	}
	if err := CloseMyFeedbackTicket(context.Background(), "uid-1", 42, srv.Client()); err != nil {
		t.Fatalf("CloseMyFeedbackTicket: %v", err)
	}
	if err := DeleteMyFeedbackTicket(context.Background(), "uid-1", 42, srv.Client()); err != nil {
		t.Fatalf("DeleteMyFeedbackTicket: %v", err)
	}
}

func TestFetchPublicBenchmarksEdgePrimaryETagAndFallbacks(t *testing.T) {
	resetPublicBenchmarksEdgeCache()
	t.Cleanup(resetPublicBenchmarksEdgeCache)

	t.Run("edge_primary_with_etag_304", func(t *testing.T) {
		var edgeCalls, restCalls atomic.Int32
		var seenAccept, seenIfNoneMatch string
		const wantETag = `"sha256-test-etag"`

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/functions/v1/public-benchmarks":
				n := edgeCalls.Add(1)
				seenAccept = r.Header.Get("Accept")
				if n == 2 {
					seenIfNoneMatch = r.Header.Get("If-None-Match")
					w.Header().Set("ETag", wantETag)
					w.WriteHeader(http.StatusNotModified)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("ETag", wantETag)
				_, _ = w.Write([]byte(`{"aggregates":[{"artifact_id":"edge-model","hardware_class":"apple-m4","engine":"llama-cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":88.5,"sample_count":5,"contributor_count":3,"updated_at":"2026-12-10T00:00:00Z"}],"submissions":[{"id":99,"artifact_id":"edge-model","engine":"llama-cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","speed_tps":88.5,"hardware_label":"Apple M4","hardware_class":"apple-m4","visibility":"public","submitter_login":"alice","verified_at":"2026-12-10T00:00:00Z","created_at":"2026-12-10T00:00:00Z"}],"aggregateTotal":1,"submissionTotal":1}`))
			default:
				restCalls.Add(1)
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())

		first, err := FetchPublicBenchmarks(context.Background(), srv.Client())
		if err != nil {
			t.Fatalf("first FetchPublicBenchmarks: %v", err)
		}
		if len(first.Aggregates) != 1 || first.Aggregates[0].ArtifactID != "edge-model" || first.AggregateTotal != 1 || len(first.Submissions) != 1 || first.SubmissionTotal != 1 {
			t.Fatalf("unexpected edge result: %+v", first)
		}
		if seenAccept != "application/json" || restCalls.Load() != 0 {
			t.Fatalf("expected Accept=application/json and zero PostgREST calls, got accept=%q restCalls=%d", seenAccept, restCalls.Load())
		}
		if cached := LoadCachedPublicBenchmarksAggregates(); len(cached) != 1 || cached[0].ArtifactID != "edge-model" {
			t.Fatalf("expected disk aggregate cache updated from edge, got %+v", cached)
		}

		second, err := FetchPublicBenchmarks(context.Background(), srv.Client())
		if err != nil {
			t.Fatalf("second FetchPublicBenchmarks (304): %v", err)
		}
		if seenIfNoneMatch != wantETag || len(second.Aggregates) != 1 || second.Aggregates[0].ArtifactID != "edge-model" || restCalls.Load() != 0 {
			t.Fatalf("unexpected 304 behavior: ifNoneMatch=%q res=%+v restCalls=%d", seenIfNoneMatch, second, restCalls.Load())
		}
	})

	for _, tc := range []struct {
		name       string
		edgeStatus int
	}{
		{"fallback_on_404", http.StatusNotFound},
		{"fallback_on_502", http.StatusBadGateway},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetPublicBenchmarksEdgeCache()
			var seenOrder string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/functions/v1/public-benchmarks":
					w.WriteHeader(tc.edgeStatus)
				case "/rest/v1/public_community_aggregates":
					seenOrder = r.URL.Query().Get("order")
					w.Header().Set("Content-Range", "0-0/1")
					_, _ = w.Write([]byte(`[{"artifact_id":"rest-model","hardware_class":"apple-m4","engine":"llama-cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":55.0,"sample_count":2,"contributor_count":2,"updated_at":"2026-12-10T00:00:00Z"}]`))
				case "/rest/v1/public_benchmark_submissions":
					w.Header().Set("Content-Range", "0-0/0")
					_, _ = w.Write([]byte(`[]`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
			t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "sb_publishable_testkey12345678")
			t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())

			res, err := FetchPublicBenchmarks(context.Background(), srv.Client())
			if err != nil {
				t.Fatalf("FetchPublicBenchmarks(%s): %v", tc.name, err)
			}
			wantOrder := "sample_count.desc,artifact_id.asc,hardware_class.asc,engine.asc,backend.asc,suite.asc,bundle_version.asc,reasoning_mode.asc,speed_metric.asc,agent_id.asc,context_tier.asc,scenario_id.asc,scorer_version.asc"
			if seenOrder != wantOrder {
				t.Fatalf("PostgREST order = %q, want %q", seenOrder, wantOrder)
			}
			if len(res.Aggregates) != 1 || res.Aggregates[0].ArtifactID != "rest-model" {
				t.Fatalf("unexpected fallback result: %+v", res)
			}
		})
	}

	t.Run("fallback_on_network_error", func(t *testing.T) {
		resetPublicBenchmarksEdgeCache()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/rest/v1/public_community_aggregates":
				w.Header().Set("Content-Range", "0-0/1")
				_, _ = w.Write([]byte(`[{"artifact_id":"net-fallback-model","hardware_class":"apple-m4","engine":"llama-cpp","backend":"metal","suite":"zh-core","bundle_version":"3.1.0","scorer_version":"phase2.v3","reasoning_mode":"on","speed_metric":"decode_tps","median_tps":60.0,"sample_count":1,"contributor_count":1,"updated_at":"2026-12-10T00:00:00Z"}]`))
			case "/rest/v1/public_benchmark_submissions":
				w.Header().Set("Content-Range", "0-0/0")
				_, _ = w.Write([]byte(`[]`))
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
		t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "sb_publishable_testkey12345678")
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())

		baseTransport := srv.Client().Transport
		client := &http.Client{
			Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.URL.Path == "/functions/v1/public-benchmarks" {
					return nil, errors.New("edge network unreachable")
				}
				return baseTransport.RoundTrip(req)
			}),
		}

		res, err := FetchPublicBenchmarks(context.Background(), client)
		if err != nil || len(res.Aggregates) != 1 || res.Aggregates[0].ArtifactID != "net-fallback-model" {
			t.Fatalf("FetchPublicBenchmarks(network error) = (%+v, %v)", res, err)
		}
	})

	t.Run("legacy_view_fallback_drops_agent_id_order", func(t *testing.T) {
		resetPublicBenchmarksEdgeCache()
		t.Cleanup(resetPublicBenchmarksEdgeCache)
		var aggOrders []string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/functions/v1/public-benchmarks":
				http.NotFound(w, r)
			case "/rest/v1/public_community_aggregates":
				q := r.URL.Query()
				aggOrders = append(aggOrders, q.Get("order"))
				if strings.Contains(q.Get("select"), "agent_id") || strings.Contains(q.Get("order"), "agent_id") {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"code":"42703","message":"column agent_id does not exist"}`))
					return
				}
				w.Header().Set("Content-Range", "0-0/1")
				_, _ = w.Write([]byte(`[{"artifact_id":"legacy-view-model"}]`))
			case "/rest/v1/public_benchmark_submissions":
				w.Header().Set("Content-Range", "*/0")
				_, _ = w.Write([]byte(`[]`))
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()
		t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
		t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "sb_publishable_testkey12345678")
		t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())

		res, err := FetchPublicBenchmarks(context.Background(), srv.Client())
		if err != nil || len(res.Aggregates) != 1 || res.Aggregates[0].ArtifactID != "legacy-view-model" {
			t.Fatalf("FetchPublicBenchmarks(legacy view) = (%+v, %v)", res, err)
		}
		if len(aggOrders) < 2 || !strings.Contains(aggOrders[0], "agent_id.asc") || strings.Contains(aggOrders[len(aggOrders)-1], "agent_id") || strings.Contains(aggOrders[len(aggOrders)-1], "scenario_id") {
			t.Fatalf("unexpected aggregate orders across fallback: %v", aggOrders)
		}
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestSupabaseHeadersOmitAuthorizationForNewAPIKeys(t *testing.T) {
	var seenAPIKey, seenAuth string
	var sawAuthHeader bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAPIKey = r.Header.Get("apikey")
		_, sawAuthHeader = r.Header["Authorization"]
		seenAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer srv.Close()

	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	writeTestCredentials(t, srv.URL, "uid-1", "alice", "user-jwt-token", "ref-1")

	for _, key := range []string{"sb_publishable_MejSflK2ir3KutLfGXVn1g_JW5yUgsy", "sb_secret_1234567890abcdef"} {
		t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", key)
		if _, err := FetchAggregates(context.Background(), srv.Client()); err != nil {
			t.Fatalf("FetchAggregates(%q): %v", key, err)
		}
		if seenAPIKey != key || sawAuthHeader {
			t.Fatalf("anonymous request for %q: apikey=%q sawAuth=%v auth=%q", key, seenAPIKey, sawAuthHeader, seenAuth)
		}
		if _, err := FetchMySubmissions(context.Background(), "uid-1", srv.Client()); err != nil {
			t.Fatalf("FetchMySubmissions(%q): %v", key, err)
		}
		if seenAPIKey != key || seenAuth != "Bearer user-jwt-token" {
			t.Fatalf("authed request for %q: apikey=%q auth=%q", key, seenAPIKey, seenAuth)
		}
	}

	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "legacy-anon-jwt")
	if _, err := FetchAggregates(context.Background(), srv.Client()); err != nil {
		t.Fatalf("FetchAggregates(legacy): %v", err)
	}
	if seenAPIKey != "legacy-anon-jwt" || seenAuth != "Bearer legacy-anon-jwt" {
		t.Fatalf("legacy key request: apikey=%q auth=%q", seenAPIKey, seenAuth)
	}
}

func TestFetchPublicUserSubmissionsDecodesHardwareSpec(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/rest/v1/public_benchmark_submissions" && strings.Contains(r.URL.Query().Get("select"), "hardware_spec") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode([]map[string]any{{
				"id": 1, "artifact_id": "m", "hardware_label": "Apple M4 Max 64GB", "hardware_class": "apple-m4-max-64gb",
				"hardware_spec": map[string]any{"vendor": "apple", "accelerator": "unified", "chip_family": "Apple M4 Max", "ram_gb": 64},
			}})
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "sb_publishable_test1234")
	subs, err := FetchPublicUserSubmissions(context.Background(), "alice", srv.Client())
	if err != nil || len(subs) != 1 || subs[0].HardwareSpec == nil || subs[0].HardwareSpec.ChipFamily != "Apple M4 Max" {
		t.Fatalf("FetchPublicUserSubmissions hardware_spec failed: subs=%+v err=%v", subs, err)
	}
}

func TestUpdateMyProfileRefreshAndEmptyUserID(t *testing.T) {
	var seenQuery string
	var patchCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/v1/token":
			_, _ = w.Write([]byte(`{"access_token":"fresh-tok","refresh_token":"fresh-ref"}`))
		case "/auth/v1/user":
			_, _ = w.Write([]byte(`{"id":"uid-prof","identities":[{"provider":"github","identity_data":{"user_name":"alice"}}]}`))
		case "/rest/v1/user_profiles":
			patchCalls.Add(1)
			seenQuery = r.URL.RawQuery
			if r.Header.Get("Authorization") != "Bearer fresh-tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			_, _ = w.Write([]byte(`[{"id":1,"user_id":"uid-prof","github_login":"alice","display_name":"New Name","bio":"Bio"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	writeTestCredentials(t, srv.URL, "", "alice", "stale-tok", "ref-1")
	if _, err := UpdateMyProfile(context.Background(), "", "New Name", "Bio", srv.Client()); !errors.Is(err, ErrNotAuthenticated) {
		t.Fatalf("expected ErrNotAuthenticated for empty user_id, got %v", err)
	}
	if patchCalls.Load() != 0 {
		t.Fatalf("expected 0 HTTP calls for empty user_id, got %d", patchCalls.Load())
	}

	writeTestCredentials(t, srv.URL, "uid-prof", "alice", "stale-tok", "ref-1")
	prof, err := UpdateMyProfile(context.Background(), "", "New Name", "Bio", srv.Client())
	if err != nil || prof == nil || prof.DisplayName != "New Name" || patchCalls.Load() != 2 || !strings.Contains(seenQuery, "user_id=eq.uid-prof") {
		t.Fatalf("UpdateMyProfile refresh failed: prof=%+v calls=%d query=%q err=%v", prof, patchCalls.Load(), seenQuery, err)
	}
}
