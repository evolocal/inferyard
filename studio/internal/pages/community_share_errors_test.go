package pages

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/community"
	"inferyard/studio/internal/l10n"
)

func TestShareErrorClassificationMappingsAndSentinels(t *testing.T) {
	cases := []struct {
		name string
		res  community.SubmitResult
		err  error
		want string
	}{
		{
			name: "wrapped_err_auth_expired",
			err:  fmt.Errorf("%w: refresh_token_failed: status=400 err=<nil>", community.ErrAuthExpired),
			want: "reports.community.error_auth",
		},
		{
			name: "invalid_token_response",
			err:  errors.New("invalid_token_response"),
			want: "reports.community.error_auth",
		},
		{
			name: "wrapped_err_not_authenticated",
			err:  fmt.Errorf("load: %w", community.ErrNotAuthenticated),
			want: "reports.community.error_auth",
		},
		{
			name: "err_account_changed",
			err:  community.ErrAccountChanged,
			want: "reports.community.error_auth",
		},
		{
			name: "err_invalid_submission_response",
			err:  community.ErrInvalidSubmissionResponse,
			want: "reports.community.error_response",
		},
		{
			name: "remote_blocked_model_security",
			res:  community.SubmitResult{Error: "blocked_model_security"},
			err:  errors.New("submit_failed (400): blocked_model_security"),
			want: "reports.community.error_security",
		},
		{
			name: "local_blocked_model_security",
			err:  errors.New("blocked_model_security: blocked by security advisory ADV-2026-01 (trojan)"),
			want: "reports.community.error_security",
		},
		{
			name: "remote_security_override_not_allowed",
			res:  community.SubmitResult{Error: "security_override_not_allowed"},
			err:  errors.New("submit_failed (400): security_override_not_allowed"),
			want: "reports.community.error_security_override",
		},
		{
			name: "local_security_override_not_allowed",
			err:  errors.New(community.ErrorCodeSecurityOverrideNotAllowed),
			want: "reports.community.error_security_override",
		},
		{
			name: "remote_github_profile_sync_failed",
			res:  community.SubmitResult{Error: "github_profile_sync_failed"},
			err:  errors.New("submit_failed (403): github_profile_sync_failed"),
			want: "reports.community.error_account",
		},
		{
			name: "remote_launch_config_credentials_forbidden",
			res:  community.SubmitResult{Error: "launch_config_credentials_forbidden"},
			err:  errors.New("submit_failed (400): launch_config_credentials_forbidden"),
			want: "reports.community.error_credentials",
		},
		{
			name: "remote_ineligible_agent_outcome",
			res:  community.SubmitResult{Error: "ineligible_agent_outcome"},
			err:  errors.New("submit_failed (400): ineligible_agent_outcome"),
			want: "reports.community.error_agent_ineligible",
		},
		{
			name: "local_ineligible_agent_outcome",
			err:  errors.New("ineligible_agent_outcome: status=timeout"),
			want: "reports.community.error_agent_ineligible",
		},
		{
			name: "remote_missing_bearer_token",
			res:  community.SubmitResult{Error: "missing_bearer_token"},
			err:  errors.New("submit_failed (401): missing_bearer_token"),
			want: "reports.community.error_auth",
		},
		{
			name: "remote_empty_bearer_token",
			res:  community.SubmitResult{Error: "empty_bearer_token"},
			err:  errors.New("submit_failed (401): empty_bearer_token"),
			want: "reports.community.error_auth",
		},
		{
			name: "generic_400_rejected",
			res:  community.SubmitResult{Error: "invalid_payload"},
			err:  errors.New("submit_failed (400): invalid_payload"),
			want: "reports.community.error_rejected",
		},
		{
			name: "network_error",
			err:  errors.New("dial tcp 127.0.0.1:1: connection refused"),
			want: "reports.community.error_network",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := classifyCommunityShareError(tc.res, tc.err)
			if got != tc.want {
				t.Fatalf("classifyCommunityShareError(%+v, %v) = %q, want %q", tc.res, tc.err, got, tc.want)
			}
			for _, lang := range []string{l10n.LanguageEn, l10n.LanguageZhHans} {
				msg := l10n.T(lang, got)
				if strings.TrimSpace(msg) == "" || msg == got {
					t.Fatalf("missing translation for %q in %s: got %q", got, lang, msg)
				}
			}
		})
	}
}

func TestShareSourceSubmitMapsRealExpiredTokenAndServerErrors(t *testing.T) {
	var serverError string
	var serverStatus int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/auth/v1/token":
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
		case "/functions/v1/inferyard-submit":
			w.WriteHeader(serverStatus)
			_, _ = w.Write([]byte(fmt.Sprintf(`{"error":%q}`, serverError)))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("INFERYARD_AUTH_PATH", filepath.Join(t.TempDir(), "auth.json"))
	t.Setenv("INFERYARD_SUPABASE_URL", srv.URL)
	t.Setenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY", "pk-test")
	t4SignInSharer(t, "alex")

	manifest := strings.Repeat("a", 64)
	src := &shareSource{
		manifest: manifest,
		projectFn: func(vis, note string) (csPay, error) {
			return csPay{
				SchemaVersion:        community.SubmissionSchemaVersion,
				SourceManifestSHA256: manifest,
				ArtifactID:           "qwen3-8b-q4",
				Engine:               "llama-cpp",
				Backend:              "metal",
				Suite:                "zh-core",
				BundleVersion:        "3.1.0",
				ScorerVersion:        "phase2.v3",
				ReasoningMode:        "off",
				SpeedMetric:          "decode_tps",
				HardwareLabel:        "Apple M4 Max 64GB",
				HardwareClass:        "apple-m4-max-64gb",
				Visibility:           vis,
				Note:                 note,
			}, nil
		},
	}
	key := shareKey{project: srv.URL, userID: "id-alex", manifest: manifest}

	scenarios := []struct {
		status int
		code   string
		want   string
	}{
		{http.StatusUnauthorized, "invalid_or_expired_token", "reports.community.error_auth"},
		{http.StatusBadRequest, "blocked_model_security", "reports.community.error_security"},
		{http.StatusBadRequest, "security_override_not_allowed", "reports.community.error_security_override"},
		{http.StatusForbidden, "github_profile_sync_failed", "reports.community.error_account"},
		{http.StatusBadRequest, "launch_config_credentials_forbidden", "reports.community.error_credentials"},
		{http.StatusBadRequest, "ineligible_agent_outcome", "reports.community.error_agent_ineligible"},
	}

	for _, sc := range scenarios {
		serverStatus, serverError = sc.status, sc.code
		_, prob := src.submit(context.Background(), key, "public", "")
		if prob != sc.want {
			t.Fatalf("submit(%d %s) prob=%q want %q", sc.status, sc.code, prob, sc.want)
		}
	}

	if got := classifyProjectShareError(errors.New("ineligible_agent_outcome: incomplete_evaluation")); got != "reports.community.error_agent_ineligible" {
		t.Fatalf("classifyProjectShareError(ineligible_agent_outcome) = %q", got)
	}
	if got := classifyProjectShareError(errors.New("unsupported_suite_or_bundle_version: agent-interaction@1.0.0")); got != "reports.community.error_suite" {
		t.Fatalf("classifyProjectShareError(unsupported_suite) = %q", got)
	}
	if got := classifyCommunityErrorKey("refresh_token_failed: status=400 err=<nil>"); got != "err.auth_required" {
		t.Fatalf("classifyCommunityErrorKey(refresh_token_failed) = %q, want err.auth_required", got)
	}
}
