package community

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	userProfileColumns          = "id,user_id,github_id,github_login,display_name,avatar_url,bio,trust_level,created_at,updated_at"
	legacyMySubmissionColumns   = "id,artifact_id,engine,backend,suite,bundle_version,scorer_version,reasoning_mode,speed_metric,speed_tps,passed,total,pass_rate,peak_mem_bytes,hardware_label,hardware_class,binding_confidence,visibility,note,note_updated_at,status,reject_reason,reviewed_at,created_at"
	mySubmissionColumns         = legacyMySubmissionColumns + "," + reportMetricColumns
	categoryMySubmissionColumns = mySubmissionColumns + ",category_scores"
	legacyMyFeedbackColumns     = "id,schema_version,source,category,title,description,status,error_code,app_version,os_platform,hardware_label,hardware_class,diagnostics,admin_reply,admin_replied_at,admin_replied_by,github_issue_repo,github_issue_number,github_issue_url,created_at,updated_at"
	myFeedbackColumns           = legacyMyFeedbackColumns + ",attachments"
)

var (
	mySubmissionProjections = []string{categoryMySubmissionColumns, mySubmissionColumns, legacyMySubmissionColumns}
	myFeedbackProjections   = []string{myFeedbackColumns, legacyMyFeedbackColumns}
)

// SpaceRequestOptions configures optional user guard and HTTP client for My Space requests.
type SpaceRequestOptions struct {
	ExpectedUserID string
	Client         *http.Client
}

// UserProfile mirrors the authenticated user's row in user_profiles.
type UserProfile struct {
	ID          int64  `json:"id"`
	UserID      string `json:"user_id"`
	GitHubID    string `json:"github_id"`
	GitHubLogin string `json:"github_login"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url"`
	Bio         string `json:"bio"`
	TrustLevel  string `json:"trust_level"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

// MySubmission mirrors the authenticated user's row in benchmark_submissions.
type MySubmission struct {
	ID                int64                    `json:"id"`
	ArtifactID        string                   `json:"artifact_id"`
	Engine            string                   `json:"engine"`
	Backend           string                   `json:"backend"`
	Suite             string                   `json:"suite"`
	BundleVersion     string                   `json:"bundle_version"`
	ScorerVersion     string                   `json:"scorer_version"`
	ReasoningMode     string                   `json:"reasoning_mode"`
	SpeedMetric       string                   `json:"speed_metric"`
	SpeedTPS          *float64                 `json:"speed_tps"`
	Passed            *int                     `json:"passed"`
	Total             *int                     `json:"total"`
	PassRate          *float64                 `json:"pass_rate"`
	CategoryScores    map[string]CategoryScore `json:"category_scores,omitempty"`
	PeakMemBytes      *int64                   `json:"peak_mem_bytes"`
	PeakGPUMemBytes   *int64                   `json:"peak_gpu_mem_bytes"`
	DecodeTPS         *float64                 `json:"decode_tps"`
	OutputTPS         *float64                 `json:"output_tps"`
	LatencyP50Ms      *float64                 `json:"latency_p50_ms"`
	LatencyP95Ms      *float64                 `json:"latency_p95_ms"`
	ContextSize       *int64                   `json:"context_size"`
	HardwareLabel     string                   `json:"hardware_label"`
	HardwareClass     string                   `json:"hardware_class"`
	BindingConfidence string                   `json:"binding_confidence"`
	Visibility        string                   `json:"visibility"`
	Note              string                   `json:"note"`
	NoteUpdatedAt     string                   `json:"note_updated_at"`
	Status            string                   `json:"status"`
	RejectReason      string                   `json:"reject_reason"`
	ReviewedAt        string                   `json:"reviewed_at"`
	CreatedAt         string                   `json:"created_at"`
}

// MyFeedbackTicket mirrors the authenticated user's row in feedback_tickets.
type MyFeedbackTicket struct {
	ID                int64                `json:"id"`
	SchemaVersion     string               `json:"schema_version"`
	Source            string               `json:"source"`
	Category          string               `json:"category"`
	Title             string               `json:"title"`
	Description       string               `json:"description"`
	Status            string               `json:"status"`
	ErrorCode         string               `json:"error_code"`
	AppVersion        string               `json:"app_version"`
	OSPlatform        string               `json:"os_platform"`
	HardwareLabel     string               `json:"hardware_label"`
	HardwareClass     string               `json:"hardware_class"`
	Diagnostics       json.RawMessage      `json:"diagnostics"`
	Attachments       []FeedbackAttachment `json:"attachments,omitempty"`
	AdminReply        string               `json:"admin_reply"`
	AdminRepliedAt    string               `json:"admin_replied_at"`
	AdminRepliedBy    string               `json:"admin_replied_by"`
	GitHubIssueRepo   string               `json:"github_issue_repo"`
	GitHubIssueNumber *int                 `json:"github_issue_number"`
	GitHubIssueURL    string               `json:"github_issue_url"`
	CreatedAt         string               `json:"created_at"`
	UpdatedAt         string               `json:"updated_at"`
}

// EnsureAndFetchMyProfile invokes ensure_my_profile RPC and falls back to user_profiles SELECT.
func EnsureAndFetchMyProfile(ctx context.Context, expectedUserID string, client *http.Client) (*UserProfile, error) {
	rpcEndpoint := SupabaseURL() + "/rest/v1/rpc/ensure_my_profile"
	status, raw, _, _, err := authedPostgRESTRequest(ctx, expectedUserID, http.MethodPost, rpcEndpoint, nil, map[string]any{}, client)
	if err != nil {
		return nil, err
	}
	if status >= 200 && status < 300 {
		var profile UserProfile
		if err := json.Unmarshal(raw, &profile); err == nil && profile.UserID != "" {
			return &profile, nil
		}
	}
	fallback := buildPostgRESTURL("user_profiles", userProfileColumns, "limit=1")
	status, raw, _, _, err = authedPostgRESTRequest(ctx, expectedUserID, http.MethodGet, fallback, nil, nil, client)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, parsePostgRESTError(status, raw)
	}
	var rows []UserProfile
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &rows[0], nil
}

// UpdateMyProfile updates display_name and bio for the signed-in user.
func UpdateMyProfile(ctx context.Context, expectedUserID, displayName, bio string, client *http.Client) (*UserProfile, error) {
	creds, err := loadCredentialsForUser(expectedUserID)
	if err != nil {
		return nil, err
	}
	uid := creds.UserID
	if strings.TrimSpace(uid) == "" {
		return nil, ErrNotAuthenticated
	}
	endpoint := buildPostgRESTURL("user_profiles", userProfileColumns, "user_id=eq."+url.QueryEscape(uid))
	payload := map[string]string{
		"display_name": truncateRunes(strings.TrimSpace(displayName), MaxProfileDisplayRunes),
		"bio":          truncateRunes(strings.TrimSpace(bio), MaxProfileBioRunes),
	}
	headers := map[string]string{"Prefer": "return=representation"}
	status, raw, _, _, err := authedPostgRESTRequest(ctx, uid, http.MethodPatch, endpoint, headers, payload, client)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, parsePostgRESTError(status, raw)
	}
	var rows []UserProfile
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrRecordNotFound
	}
	return &rows[0], nil
}

// FetchMySubmissions fetches up to 200 benchmark submissions owned by the signed-in user.
func FetchMySubmissions(ctx context.Context, expectedUserID string, client *http.Client) ([]MySubmission, error) {
	query := "order=created_at.desc,id.desc&limit=200"
	return withColumnFallbacks(mySubmissionProjections, func(cols string) ([]MySubmission, int, []byte, error) {
		endpoint := buildPostgRESTURL("benchmark_submissions", cols, query)
		status, raw, _, _, err := authedPostgRESTRequest(ctx, expectedUserID, http.MethodGet, endpoint, nil, nil, client)
		if err != nil {
			return nil, 0, nil, err
		}
		if status != http.StatusOK {
			return nil, status, raw, parsePostgRESTError(status, raw)
		}
		var rows []MySubmission
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, status, raw, err
		}
		return rows, status, raw, nil
	})
}

// UpdateMySubmission updates visibility ("public" or "anonymous") and note on an owned submission.
func UpdateMySubmission(
	ctx context.Context,
	expectedUserID string,
	id int64,
	visibility, note string,
	client *http.Client,
) (*MySubmission, error) {
	vis := strings.TrimSpace(visibility)
	if vis != "public" && vis != "anonymous" {
		return nil, fmt.Errorf("invalid_visibility: %s", vis)
	}
	trimmedNote := strings.TrimSpace(note)
	if NoteUnits(trimmedNote) > MaxNoteUnits {
		return nil, fmt.Errorf("note_too_long")
	}
	endpoint := buildPostgRESTURL(
		"benchmark_submissions",
		"id,visibility,note,note_updated_at,status",
		fmt.Sprintf("id=eq.%d", id),
	)
	payload := map[string]string{
		"visibility": vis,
		"note":       trimmedNote,
	}
	headers := map[string]string{"Prefer": "return=representation"}
	status, raw, _, _, err := authedPostgRESTRequest(ctx, expectedUserID, http.MethodPatch, endpoint, headers, payload, client)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, parsePostgRESTError(status, raw)
	}
	var rows []MySubmission
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrRecordNotFound
	}
	return &rows[0], nil
}

// WithdrawMySubmission withdraws an owned pending or approved submission via RPC.
func WithdrawMySubmission(ctx context.Context, expectedUserID string, id int64, client *http.Client) error {
	endpoint := SupabaseURL() + "/rest/v1/rpc/withdraw_submission"
	status, raw, _, _, err := authedPostgRESTRequest(ctx, expectedUserID, http.MethodPost, endpoint, nil, map[string]int64{"p_id": id}, client)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return parsePostgRESTError(status, raw)
	}
	return nil
}

// DeleteMyWithdrawnSubmission permanently deletes an owned withdrawn submission via RPC.
func DeleteMyWithdrawnSubmission(ctx context.Context, expectedUserID string, id int64, client *http.Client) error {
	return invokeBoolDeleteRPC(ctx, expectedUserID, "delete_withdrawn_submission", id, client)
}

// FetchMyFeedbackTickets fetches up to 200 feedback tickets owned by the signed-in user.
func FetchMyFeedbackTickets(ctx context.Context, expectedUserID string, client *http.Client) ([]MyFeedbackTicket, error) {
	query := "order=created_at.desc,id.desc&limit=200"
	return withColumnFallbacks(myFeedbackProjections, func(cols string) ([]MyFeedbackTicket, int, []byte, error) {
		endpoint := buildPostgRESTURL("feedback_tickets", cols, query)
		status, raw, _, _, err := authedPostgRESTRequest(ctx, expectedUserID, http.MethodGet, endpoint, nil, nil, client)
		if err != nil {
			return nil, 0, nil, err
		}
		if status != http.StatusOK {
			return nil, status, raw, parsePostgRESTError(status, raw)
		}
		var rows []MyFeedbackTicket
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, status, raw, err
		}
		return rows, status, raw, nil
	})
}

// CloseMyFeedbackTicket marks an owned feedback ticket closed via RPC.
func CloseMyFeedbackTicket(ctx context.Context, expectedUserID string, id int64, client *http.Client) error {
	endpoint := SupabaseURL() + "/rest/v1/rpc/close_my_feedback_ticket"
	status, raw, _, _, err := authedPostgRESTRequest(ctx, expectedUserID, http.MethodPost, endpoint, nil, map[string]int64{"p_id": id}, client)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return parsePostgRESTError(status, raw)
	}
	return nil
}

// DeleteMyFeedbackTicket permanently deletes an owned feedback ticket and its Storage attachments
// via DELETE /functions/v1/inferyard-feedback?id=<id>.
func DeleteMyFeedbackTicket(ctx context.Context, expectedUserID string, id int64, client *http.Client) error {
	if id <= 0 {
		return ErrFeedbackTicketNotFound
	}
	endpoint := fmt.Sprintf("%s/functions/v1/inferyard-feedback?id=%d", SupabaseURL(), id)
	status, raw, _, _, err := authedPostgRESTRequest(ctx, expectedUserID, http.MethodDelete, endpoint, nil, nil, client)
	if err != nil {
		return err
	}
	var body struct {
		Outcome string `json:"outcome"`
		Error   string `json:"error"`
	}
	decodeErr := json.Unmarshal(raw, &body)
	if status == http.StatusOK || status == http.StatusNoContent {
		if status == http.StatusNoContent || (decodeErr == nil && body.Outcome == "deleted" && body.Error == "") {
			return nil
		}
		return ErrInvalidFeedbackResponse
	}
	errMsg := feedbackErrorMessage(status, raw, body.Error, decodeErr)
	switch status {
	case http.StatusNotFound:
		return ErrFeedbackTicketNotFound
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: %s", ErrAuthExpired, errMsg)
	case http.StatusForbidden:
		return fmt.Errorf("%w: %s", ErrAccountBlocked, errMsg)
	default:
		return fmt.Errorf("feedback_delete_failed (%d): %s", status, errMsg)
	}
}

// FetchMyFeedbackAttachment downloads a private feedback screenshot owned by the signed-in user.
func FetchMyFeedbackAttachment(ctx context.Context, storagePath string, opts SpaceRequestOptions) ([]byte, string, error) {
	escapedPath, err := escapeFeedbackStoragePath(storagePath)
	if err != nil {
		return nil, "", err
	}
	creds, err := loadCredentialsForUser(opts.ExpectedUserID)
	if err != nil {
		return nil, "", err
	}
	endpoint := fmt.Sprintf("%s/storage/v1/object/authenticated/%s/%s", SupabaseURL(), FeedbackAttachmentsBucket, escapedPath)
	status, raw, contentType, err := getAuthedStorageObject(ctx, opts.Client, endpoint, creds.AccessToken)
	if err != nil {
		return nil, "", err
	}
	if status == http.StatusUnauthorized {
		refreshed, rErr := RefreshToken(ctx, opts.Client)
		if rErr != nil {
			return nil, "", fmt.Errorf("%w: %v", ErrAuthExpired, rErr)
		}
		if opts.ExpectedUserID != "" && refreshed.UserID != opts.ExpectedUserID {
			return nil, "", ErrAccountChanged
		}
		status, raw, contentType, err = getAuthedStorageObject(ctx, opts.Client, endpoint, refreshed.AccessToken)
		if err != nil {
			return nil, "", err
		}
	}
	switch status {
	case http.StatusOK:
		if len(raw) > maxFeedbackAttachmentDownloadBytes {
			return nil, "", ErrScreenshotTooLarge
		}
		if detected, _, ok := DetectFeedbackImageFormat(raw); ok {
			contentType = detected
		}
		return raw, contentType, nil
	case http.StatusNotFound:
		return nil, "", ErrRecordNotFound
	case http.StatusUnauthorized:
		return nil, "", fmt.Errorf("%w: http_%d", ErrAuthExpired, status)
	case http.StatusForbidden:
		return nil, "", fmt.Errorf("%w: http_%d", ErrAccountBlocked, status)
	default:
		return nil, "", fmt.Errorf("feedback_attachment_fetch_failed (%d)", status)
	}
}

func getAuthedStorageObject(ctx context.Context, client *http.Client, endpoint, token string) (int, []byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, nil, "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("apikey", SupabasePublishableKey())
	req.Header.Set("User-Agent", studioUserAgent)
	if client == nil {
		client = &http.Client{Timeout: 30 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, "", err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxFeedbackAttachmentDownloadBytes+1))
	return resp.StatusCode, out, strings.TrimSpace(resp.Header.Get("Content-Type")), err
}

func invokeBoolDeleteRPC(ctx context.Context, expectedUserID, rpcName string, id int64, client *http.Client) error {
	endpoint := SupabaseURL() + "/rest/v1/rpc/" + rpcName
	status, raw, _, _, err := authedPostgRESTRequest(ctx, expectedUserID, http.MethodPost, endpoint, nil, map[string]int64{"p_id": id}, client)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return parsePostgRESTError(status, raw)
	}
	var deleted bool
	if err := json.Unmarshal(raw, &deleted); err != nil {
		return err
	}
	if !deleted {
		return ErrRecordNotFound
	}
	return nil
}
