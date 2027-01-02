package community

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	myFbBaseCols                       = "id,schema_version,source,category,title,description,status,error_code,app_version,os_platform,hardware_label,hardware_class,diagnostics,admin_reply,admin_replied_at,admin_replied_by,github_issue_repo,github_issue_number,github_issue_url,created_at,updated_at"
	FeedbackSchemaVersion              = "feedback-ticket.v1"
	FeedbackDiagnosticsSchemaVersion   = "feedback-diagnostics.v1"
	FeedbackSourceStudio               = "studio"
	FeedbackSourceCLI                  = "cli"
	FeedbackCategoryBug                = "bug"
	FeedbackCategoryFeature            = "feature"
	FeedbackCategoryModelRequest       = "model_request"
	FeedbackCategoryOther              = "other"
	MaxFeedbackBodyBytes               = 64 * 1024
	maxFeedbackDiagnosticsBytes        = 40 * 1024
	MaxFeedbackTitleRunes              = 140
	MaxFeedbackDescriptionRunes        = 4000
	MaxFeedbackLogTailRunes            = 12000
	MaxFeedbackErrorCodeRunes          = 120
	MaxFeedbackAppVersionRunes         = 64
	MaxFeedbackOSPlatformRunes         = 64
	MaxFeedbackHardwareLabelRunes      = 160
	MaxFeedbackHardwareClassRunes      = 120
	maxFeedbackDetailDepth             = 6
	maxFeedbackDetailKeys              = 64
	maxFeedbackDetailItems             = 64
	maxFeedbackDetailString            = 2000
	FeedbackAttachmentsBucket          = "feedback-attachments"
	MaxFeedbackAttachments             = 3
	MaxFeedbackAttachmentBytes         = 5 * 1024 * 1024
	MaxFeedbackMultipartBytes          = 16 * 1024 * 1024
	MaxFeedbackAttachmentFilenameRunes = 120
	maxFeedbackAttachmentDownloadBytes = MaxFeedbackAttachmentBytes + 1024*1024
)

var (
	defaultFeedbackHTTPClient = &http.Client{Timeout: 60 * time.Second, Transport: sharedHTTPTransport}
	myFeedbackProjections     = []string{myFbBaseCols + ",attachments"}

	ErrInvalidFeedbackPayload     = errors.New("invalid_feedback_payload")
	ErrInvalidFeedbackResponse    = errors.New("invalid_feedback_response")
	ErrTooManyScreenshots         = errors.New("too_many_screenshots")
	ErrScreenshotTooLarge         = errors.New("screenshot_too_large")
	ErrInvalidScreenshot          = errors.New("invalid_screenshot_type")
	ErrScreenshotUploadFailed     = errors.New("screenshot_upload_failed")
	ErrScreenshotUploadIncomplete = errors.New("screenshot_upload_incomplete")

	feedbackSingleLineWSRe = regexp.MustCompile(`[\r\n\t]+`)

	feedbackErrorCodeMap = map[string]error{
		"invalid_or_expired_token": ErrAuthExpired, "github_identity_required": ErrAuthExpired, "unauthorized": ErrAuthExpired,
		"account_blocked": ErrAccountBlocked, "profile_unavailable": ErrAccountBlocked,
		"rate_limit_exceeded": ErrRateLimited, "payload_too_large": ErrPayloadTooLarge,
		"too_many_screenshots": ErrTooManyScreenshots, "screenshot_too_large": ErrScreenshotTooLarge,
		"invalid_screenshot_type": ErrInvalidScreenshot, "empty_screenshot": ErrInvalidScreenshot,
		"screenshot_upload_failed": ErrScreenshotUploadFailed, "screenshot_upload_incomplete": ErrScreenshotUploadIncomplete,
	}
	feedbackHTTPStatusMap = map[int]error{
		http.StatusUnauthorized: ErrAuthExpired, http.StatusForbidden: ErrAccountBlocked,
		http.StatusRequestEntityTooLarge: ErrPayloadTooLarge, http.StatusTooManyRequests: ErrRateLimited,
		http.StatusBadRequest: ErrInvalidFeedbackPayload, http.StatusUnprocessableEntity: ErrInvalidFeedbackPayload,
	}
)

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

type FeedbackDiagnostics struct {
	SchemaVersion string         `json:"schema_version"`
	Client        string         `json:"client"`
	StudioVersion string         `json:"studio_version,omitempty"`
	CLIVersion    string         `json:"cli_version,omitempty"`
	GitCommit     string         `json:"git_commit,omitempty"`
	OS            string         `json:"os,omitempty"`
	Arch          string         `json:"arch,omitempty"`
	OSVersion     string         `json:"os_version,omitempty"`
	HardwareLabel string         `json:"hardware_label,omitempty"`
	HardwareClass string         `json:"hardware_class,omitempty"`
	CPU           string         `json:"cpu,omitempty"`
	MemoryGB      int            `json:"memory_gb,omitempty"`
	GPUs          []string       `json:"gpus,omitempty"`
	ErrorCode     string         `json:"error_code,omitempty"`
	ErrorHeadline string         `json:"error_headline,omitempty"`
	Limitations   []string       `json:"limitations,omitempty"`
	ErrorDetails  map[string]any `json:"error_details,omitempty"`
	LogTail       string         `json:"log_tail,omitempty"`
	Context       map[string]any `json:"context,omitempty"`
	RecentEvents  []string       `json:"recent_events,omitempty"`
}

type FeedbackPayload struct {
	SchemaVersion string               `json:"schema_version"`
	Source        string               `json:"source"`
	Category      string               `json:"category"`
	Title         string               `json:"title"`
	Description   string               `json:"description"`
	ErrorCode     string               `json:"error_code,omitempty"`
	AppVersion    string               `json:"app_version,omitempty"`
	OSPlatform    string               `json:"os_platform,omitempty"`
	HardwareLabel string               `json:"hardware_label,omitempty"`
	HardwareClass string               `json:"hardware_class,omitempty"`
	Diagnostics   *FeedbackDiagnostics `json:"diagnostics,omitempty"`
}

type FeedbackSubmitResult struct {
	Outcome          string `json:"outcome"`
	TicketID         int64  `json:"ticket_id"`
	Status           string `json:"status"`
	WorkspaceURL     string `json:"workspace_url"`
	AttachmentsCount int    `json:"attachments_count,omitempty"`
	Error            string `json:"error,omitempty"`
}

type FeedbackDiagnosticsInput struct {
	Client, StudioVersion, CLIVersion, GitCommit, OS, Arch, OSVersion string
	HardwareLabel, HardwareClass, CPU                                 string
	MemoryGB                                                          int
	GPUs, Limitations, RecentEvents                                   []string
	ErrorCode, ErrorHeadline, LogTail                                 string
	ErrorDetails, Context                                             map[string]any
}

type SubmitFeedbackOptions struct {
	ExpectedUserID string
	Client         *http.Client
	Attachments    []FeedbackAttachmentUpload
}

type FeedbackHardwareSummary struct {
	OSVersion, CPU, HardwareLabel, HardwareClass string
	MemoryGB                                     int
	GPUs                                         []string
}

type FeedbackAttachment struct {
	Path        string `json:"path"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	Width       *int   `json:"width,omitempty"`
	Height      *int   `json:"height,omitempty"`
}

type FeedbackAttachmentUpload struct {
	Filename, ContentType string
	Data                  []byte
	Width, Height         int
}

func IsValidFeedbackSource(s string) bool { return s == FeedbackSourceStudio || s == FeedbackSourceCLI }
func IsValidFeedbackCategory(c string) bool {
	return c == FeedbackCategoryBug || c == FeedbackCategoryFeature || c == FeedbackCategoryModelRequest || c == FeedbackCategoryOther
}

func stripFeedbackControlRunes(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r <= 0x08 || r == 0x0B || r == 0x0C || (r >= 0x0E && r <= 0x1F) || r == 0x7F {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func sanitizeFeedbackSingleLine(v string) string {
	collapsed := feedbackSingleLineWSRe.ReplaceAllString(v, " ")
	return strings.TrimSpace(stripFeedbackControlRunes(collapsed))
}

func sanitizeFeedbackMultiline(v string) string {
	norm := strings.ReplaceAll(strings.ReplaceAll(v, "\r\n", "\n"), "\r", "\n")
	return strings.TrimSpace(stripFeedbackControlRunes(norm))
}

func ValidateFeedbackPayload(p *FeedbackPayload) error {
	if p == nil {
		return fmt.Errorf("%w: nil payload", ErrInvalidFeedbackPayload)
	}
	p.SchemaVersion = cmp.Or(strings.TrimSpace(p.SchemaVersion), FeedbackSchemaVersion)
	p.Source, p.Category, p.Title = strings.TrimSpace(p.Source), strings.TrimSpace(p.Category), sanitizeFeedbackSingleLine(p.Title)
	if p.SchemaVersion != FeedbackSchemaVersion || !IsValidFeedbackSource(p.Source) || !IsValidFeedbackCategory(p.Category) {
		return fmt.Errorf("%w: invalid header", ErrInvalidFeedbackPayload)
	}
	if n := utf8.RuneCountInString(p.Title); n == 0 || n > MaxFeedbackTitleRunes {
		return fmt.Errorf("%w: title must be 1..%d characters", ErrInvalidFeedbackPayload, MaxFeedbackTitleRunes)
	}
	if p.Description = sanitizeFeedbackMultiline(p.Description); utf8.RuneCountInString(p.Description) > MaxFeedbackDescriptionRunes {
		return fmt.Errorf("%w: description exceeds %d characters", ErrInvalidFeedbackPayload, MaxFeedbackDescriptionRunes)
	}
	for _, f := range []struct {
		v   *string
		n   string
		lim int
	}{
		{&p.ErrorCode, "error_code", MaxFeedbackErrorCodeRunes}, {&p.AppVersion, "app_version", MaxFeedbackAppVersionRunes},
		{&p.OSPlatform, "os_platform", MaxFeedbackOSPlatformRunes}, {&p.HardwareLabel, "hardware_label", MaxFeedbackHardwareLabelRunes},
		{&p.HardwareClass, "hardware_class", MaxFeedbackHardwareClassRunes},
	} {
		if *f.v = sanitizeFeedbackSingleLine(*f.v); utf8.RuneCountInString(*f.v) > f.lim {
			return fmt.Errorf("%w: %s exceeds %d characters", ErrInvalidFeedbackPayload, f.n, f.lim)
		}
	}
	if d := p.Diagnostics; d != nil {
		d.SchemaVersion, d.Client = cmp.Or(strings.TrimSpace(d.SchemaVersion), FeedbackDiagnosticsSchemaVersion), cmp.Or(strings.TrimSpace(d.Client), p.Source)
		if d.SchemaVersion != FeedbackDiagnosticsSchemaVersion || !IsValidFeedbackSource(d.Client) {
			return fmt.Errorf("%w: invalid diagnostics header", ErrInvalidFeedbackPayload)
		}
	}
	if raw, err := json.Marshal(p); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidFeedbackPayload, err)
	} else if len(raw) > MaxFeedbackBodyBytes {
		return fmt.Errorf("%w: %d bytes exceeds %d limit", ErrPayloadTooLarge, len(raw), MaxFeedbackBodyBytes)
	}
	return nil
}

func SubmitFeedback(ctx context.Context, payload FeedbackPayload, opts SubmitFeedbackOptions) (FeedbackSubmitResult, error) {
	if err := ValidateFeedbackPayload(&payload); err != nil {
		return FeedbackSubmitResult{}, err
	}
	attachments, err := ValidateFeedbackAttachments(opts.Attachments)
	if err != nil {
		return FeedbackSubmitResult{}, err
	}
	var multipartBody []byte
	var multipartCT string
	if len(attachments) > 0 {
		if multipartBody, multipartCT, err = buildFeedbackMultipartBody(payload, attachments); err != nil {
			return FeedbackSubmitResult{}, err
		}
	}
	ua := cliUserAgent
	if payload.Source == FeedbackSourceStudio {
		ua = studioUserAgent
	}
	endpoint := SupabaseURL() + "/functions/v1/inferyard-feedback"
	status, raw, _, err := doAuthedWithRefresh(ctx, opts.ExpectedUserID, opts.Client, func(creds *Credentials) (int, []byte, http.Header, error) {
		if len(multipartBody) == 0 {
			return httpJSONWithHeaders(ctx, opts.Client, http.MethodPost, endpoint, supabaseHeaders(creds.AccessToken, ua, map[string]string{"Content-Type": "application/json"}), payload)
		}
		return doHTTP(ctx, opts.Client, defaultFeedbackHTTPClient, http.MethodPost, endpoint, supabaseHeaders(creds.AccessToken, ua, map[string]string{"Content-Type": multipartCT}), bytes.NewReader(multipartBody), 2<<20)
	})
	if err != nil {
		return FeedbackSubmitResult{}, err
	}
	var out FeedbackSubmitResult
	decodeErr := json.Unmarshal(raw, &out)
	if status < 200 || status >= 300 {
		return out, mapFeedbackHTTPError(status, feedbackErrorMessage(status, raw, out.Error, decodeErr))
	}
	if (status != http.StatusCreated && status != http.StatusOK) || decodeErr != nil || out.Outcome != "created" || out.TicketID <= 0 || out.Error != "" {
		return FeedbackSubmitResult{}, ErrInvalidFeedbackResponse
	}
	if strings.TrimSpace(out.WorkspaceURL) == "" {
		out.WorkspaceURL = fmt.Sprintf("%s/me#feedback-%d", WebsiteURL(), out.TicketID)
	}
	return out, nil
}

func FetchMyFeedbackTickets(ctx context.Context, expectedUserID string, client *http.Client) ([]MyFeedbackTicket, error) {
	return fetchListWithFallback[MyFeedbackTicket](ctx, expectedUserID, true, "feedback_tickets", "order=created_at.desc,id.desc&limit=200", myFeedbackProjections, client)
}

func CloseMyFeedbackTicket(ctx context.Context, expectedUserID string, id int64, client *http.Client) error {
	return callIDRPC(ctx, expectedUserID, "close_my_feedback_ticket", id, false, client)
}

func DeleteMyFeedbackTicket(ctx context.Context, expectedUserID string, id int64, client *http.Client) error {
	if id <= 0 {
		return ErrRecordNotFound
	}
	status, raw, _, err := authedJSON(ctx, expectedUserID, http.MethodDelete, fmt.Sprintf("%s/functions/v1/inferyard-feedback?id=%d", SupabaseURL(), id), "", nil, nil, client)
	if err != nil {
		return err
	}
	var body struct{ Outcome, Error string }
	decodeErr := json.Unmarshal(raw, &body)
	if status == http.StatusNoContent || (status == http.StatusOK && decodeErr == nil && body.Outcome == "deleted" && body.Error == "") {
		return nil
	}
	if status == http.StatusOK {
		return ErrInvalidFeedbackResponse
	}
	errMsg := feedbackErrorMessage(status, raw, body.Error, decodeErr)
	switch status {
	case http.StatusNotFound:
		return ErrRecordNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: %s", feedbackHTTPStatusMap[status], errMsg)
	default:
		return fmt.Errorf("feedback_delete_failed (%d): %s", status, errMsg)
	}
}

func FetchMyFeedbackAttachment(ctx context.Context, storagePath string, opts SpaceRequestOptions) ([]byte, string, error) {
	escapedPath, err := escapeFeedbackStoragePath(storagePath)
	if err != nil {
		return nil, "", err
	}
	endpoint := fmt.Sprintf("%s/storage/v1/object/authenticated/%s/%s", SupabaseURL(), FeedbackAttachmentsBucket, escapedPath)
	status, raw, rh, err := doAuthedWithRefresh(ctx, opts.ExpectedUserID, opts.Client, func(creds *Credentials) (int, []byte, http.Header, error) {
		return doHTTP(ctx, opts.Client, defaultStorageHTTPClient, http.MethodGet, endpoint, supabaseHeaders(creds.AccessToken, "", nil), nil, maxFeedbackAttachmentDownloadBytes+1)
	})
	if err != nil {
		return nil, "", err
	}
	switch status {
	case http.StatusOK:
		if len(raw) > maxFeedbackAttachmentDownloadBytes {
			return nil, "", ErrScreenshotTooLarge
		}
		if detected, _, ok := DetectFeedbackImageFormat(raw); ok {
			return raw, detected, nil
		}
		return raw, strings.TrimSpace(rh.Get("Content-Type")), nil
	case http.StatusNotFound:
		return nil, "", ErrRecordNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, "", fmt.Errorf("%w: http_%d", feedbackHTTPStatusMap[status], status)
	default:
		return nil, "", fmt.Errorf("feedback_attachment_fetch_failed (%d)", status)
	}
}

func mapFeedbackHTTPError(status int, errMsg string) error {
	if sentinel, ok := feedbackErrorCodeMap[errMsg]; ok {
		return fmt.Errorf("%w: %s", sentinel, errMsg)
	}
	if sentinel, ok := feedbackHTTPStatusMap[status]; ok {
		return fmt.Errorf("%w: %s", sentinel, errMsg)
	}
	return fmt.Errorf("feedback_submit_failed (%d): %s", status, errMsg)
}

func feedbackErrorMessage(status int, raw []byte, bodyErr string, decodeErr error) string {
	if msg := strings.TrimSpace(bodyErr); msg != "" {
		return msg
	}
	if decodeErr != nil {
		if msg := truncateRunes(strings.TrimSpace(string(raw)), 200); msg != "" {
			return msg
		}
	}
	return fmt.Sprintf("http_%d", status)
}

func escapeFeedbackStoragePath(storagePath string) (string, error) {
	if storagePath == "" || strings.HasPrefix(storagePath, "/") || strings.HasSuffix(storagePath, "/") || strings.ContainsAny(storagePath, "\\\x00\r\n") {
		return "", fmt.Errorf("invalid_storage_path")
	}
	parts := strings.Split(storagePath, "/")
	for i, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid_storage_path")
		}
		parts[i] = url.PathEscape(seg)
	}
	return strings.Join(parts, "/"), nil
}
