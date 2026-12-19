package community

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"
)

const (
	FeedbackSchemaVersion            = "feedback-ticket.v1"
	FeedbackDiagnosticsSchemaVersion = "feedback-diagnostics.v1"

	FeedbackSourceStudio = "studio"
	FeedbackSourceCLI    = "cli"

	FeedbackCategoryBug          = "bug"
	FeedbackCategoryFeature      = "feature"
	FeedbackCategoryModelRequest = "model_request"
	FeedbackCategoryOther        = "other"

	MaxFeedbackBodyBytes          = 64 * 1024
	maxFeedbackDiagnosticsBytes   = 40 * 1024
	MaxFeedbackTitleRunes         = 140
	MaxFeedbackDescriptionRunes   = 4000
	MaxFeedbackLogTailRunes       = 12000
	MaxFeedbackErrorCodeRunes     = 120
	MaxFeedbackAppVersionRunes    = 64
	MaxFeedbackOSPlatformRunes    = 64
	MaxFeedbackHardwareLabelRunes = 160
	MaxFeedbackHardwareClassRunes = 120
)

var (
	ErrNotAuthenticated        = errors.New("not_authenticated")
	ErrAuthExpired             = errors.New("auth_expired")
	ErrAccountChanged          = errors.New("account_changed_reconfirm")
	ErrAccountBlocked          = errors.New("account_blocked")
	ErrRateLimited             = errors.New("rate_limit_exceeded")
	ErrPayloadTooLarge         = errors.New("payload_too_large")
	ErrInvalidFeedbackPayload  = errors.New("invalid_feedback_payload")
	ErrInvalidFeedbackResponse = errors.New("invalid_feedback_response")
)

// FeedbackDiagnostics carries redacted client, hardware, and error context.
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

// FeedbackPayload matches the feedback-ticket.v1 wire contract.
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

// FeedbackSubmitResult captures the receipt from POST /functions/v1/inferyard-feedback.
type FeedbackSubmitResult struct {
	Outcome          string `json:"outcome"`
	TicketID         int64  `json:"ticket_id"`
	Status           string `json:"status"`
	WorkspaceURL     string `json:"workspace_url"`
	AttachmentsCount int    `json:"attachments_count,omitempty"`
	Error            string `json:"error,omitempty"`
}

// FeedbackDiagnosticsInput collects raw local metadata before redaction and bounding.
type FeedbackDiagnosticsInput struct {
	Client        string
	StudioVersion string
	CLIVersion    string
	GitCommit     string
	OS            string
	Arch          string
	OSVersion     string
	HardwareLabel string
	HardwareClass string
	CPU           string
	MemoryGB      int
	GPUs          []string
	ErrorCode     string
	ErrorHeadline string
	Limitations   []string
	ErrorDetails  map[string]any
	LogTail       string
	Context       map[string]any
	RecentEvents  []string
}

// SubmitFeedbackOptions configures optional user guard, HTTP client, and screenshots for SubmitFeedback.
type SubmitFeedbackOptions struct {
	ExpectedUserID string
	Client         *http.Client
	Attachments    []FeedbackAttachmentUpload
}

// IsValidFeedbackSource reports whether s is an accepted feedback source.
func IsValidFeedbackSource(s string) bool {
	return s == FeedbackSourceStudio || s == FeedbackSourceCLI
}

// IsValidFeedbackCategory reports whether c is an accepted feedback category.
func IsValidFeedbackCategory(c string) bool {
	switch c {
	case FeedbackCategoryBug, FeedbackCategoryFeature, FeedbackCategoryModelRequest, FeedbackCategoryOther:
		return true
	default:
		return false
	}
}

// ValidateFeedbackPayload trims and validates payload fields and enforces the 64 KiB cap.
func ValidateFeedbackPayload(p *FeedbackPayload) error {
	if p == nil {
		return fmt.Errorf("%w: nil payload", ErrInvalidFeedbackPayload)
	}
	if err := validateFeedbackHeader(p); err != nil {
		return err
	}
	if err := validateFeedbackMetaFields(p); err != nil {
		return err
	}
	if err := validateFeedbackDiagnostics(p.Diagnostics, p.Source); err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidFeedbackPayload, err)
	}
	if len(raw) > MaxFeedbackBodyBytes {
		return fmt.Errorf("%w: %d bytes exceeds %d limit", ErrPayloadTooLarge, len(raw), MaxFeedbackBodyBytes)
	}
	return nil
}

func validateFeedbackHeader(p *FeedbackPayload) error {
	if strings.TrimSpace(p.SchemaVersion) == "" {
		p.SchemaVersion = FeedbackSchemaVersion
	}
	if p.SchemaVersion != FeedbackSchemaVersion {
		return fmt.Errorf("%w: unsupported schema_version %q", ErrInvalidFeedbackPayload, p.SchemaVersion)
	}
	p.Source = strings.TrimSpace(p.Source)
	if !IsValidFeedbackSource(p.Source) {
		return fmt.Errorf("%w: source must be 'studio' or 'cli'", ErrInvalidFeedbackPayload)
	}
	p.Category = strings.TrimSpace(p.Category)
	if !IsValidFeedbackCategory(p.Category) {
		return fmt.Errorf("%w: category must be bug, feature, model_request, or other", ErrInvalidFeedbackPayload)
	}
	p.Title = strings.TrimSpace(p.Title)
	if titleLen := utf8.RuneCountInString(p.Title); titleLen == 0 || titleLen > MaxFeedbackTitleRunes {
		return fmt.Errorf("%w: title must be 1..%d characters", ErrInvalidFeedbackPayload, MaxFeedbackTitleRunes)
	}
	p.Description = strings.TrimSpace(p.Description)
	if utf8.RuneCountInString(p.Description) > MaxFeedbackDescriptionRunes {
		return fmt.Errorf("%w: description must be at most %d characters", ErrInvalidFeedbackPayload, MaxFeedbackDescriptionRunes)
	}
	return nil
}

func validateFeedbackMetaFields(p *FeedbackPayload) error {
	fields := []struct {
		val   *string
		name  string
		limit int
	}{
		{&p.ErrorCode, "error_code", MaxFeedbackErrorCodeRunes},
		{&p.AppVersion, "app_version", MaxFeedbackAppVersionRunes},
		{&p.OSPlatform, "os_platform", MaxFeedbackOSPlatformRunes},
		{&p.HardwareLabel, "hardware_label", MaxFeedbackHardwareLabelRunes},
		{&p.HardwareClass, "hardware_class", MaxFeedbackHardwareClassRunes},
	}
	for _, f := range fields {
		if err := trimAndCheckMaxRunes(f.val, f.name, f.limit); err != nil {
			return err
		}
	}
	return nil
}

func validateFeedbackDiagnostics(d *FeedbackDiagnostics, source string) error {
	if d == nil {
		return nil
	}
	if strings.TrimSpace(d.SchemaVersion) == "" {
		d.SchemaVersion = FeedbackDiagnosticsSchemaVersion
	}
	if d.SchemaVersion != FeedbackDiagnosticsSchemaVersion {
		return fmt.Errorf("%w: unsupported diagnostics schema_version %q", ErrInvalidFeedbackPayload, d.SchemaVersion)
	}
	if strings.TrimSpace(d.Client) == "" {
		d.Client = source
	}
	if !IsValidFeedbackSource(d.Client) {
		return fmt.Errorf("%w: invalid diagnostics client %q", ErrInvalidFeedbackPayload, d.Client)
	}
	return nil
}

func trimAndCheckMaxRunes(val *string, name string, limit int) error {
	*val = strings.TrimSpace(*val)
	if utf8.RuneCountInString(*val) > limit {
		return fmt.Errorf("%w: %s exceeds %d characters", ErrInvalidFeedbackPayload, name, limit)
	}
	return nil
}

// SubmitFeedback validates and posts a feedback-ticket.v1 payload to inferyard-feedback,
// reusing shared auth.json credentials with a single refresh retry on HTTP 401.
func SubmitFeedback(ctx context.Context, payload FeedbackPayload, opts SubmitFeedbackOptions) (FeedbackSubmitResult, error) {
	if err := ValidateFeedbackPayload(&payload); err != nil {
		return FeedbackSubmitResult{}, err
	}
	attachments, err := ValidateFeedbackAttachments(opts.Attachments)
	if err != nil {
		return FeedbackSubmitResult{}, err
	}
	var multipartBody []byte
	var multipartContentType string
	if len(attachments) > 0 {
		multipartBody, multipartContentType, err = buildFeedbackMultipartBody(payload, attachments)
		if err != nil {
			return FeedbackSubmitResult{}, err
		}
	}
	status, raw, err := postFeedbackWithRefresh(ctx, payload, multipartBody, multipartContentType, opts)
	if err != nil {
		return FeedbackSubmitResult{}, err
	}
	return decodeFeedbackResponse(status, raw)
}

func feedbackUserAgent(source string) string {
	if source == FeedbackSourceStudio {
		return studioUserAgent
	}
	return cliUserAgent
}

func postFeedbackWithRefresh(
	ctx context.Context,
	payload FeedbackPayload,
	multipartBody []byte,
	multipartContentType string,
	opts SubmitFeedbackOptions,
) (int, []byte, error) {
	userAgent := feedbackUserAgent(payload.Source)
	token, err := loadAccessTokenForUser(opts.ExpectedUserID)
	if err != nil {
		return 0, nil, wrapFeedbackAuthLoadError(err)
	}
	status, raw, err := postFeedback(ctx, opts.Client, token, userAgent, payload, multipartBody, multipartContentType)
	if err != nil || status != http.StatusUnauthorized {
		return status, raw, err
	}
	refreshed, rErr := RefreshToken(ctx, opts.Client)
	if rErr != nil {
		return 0, nil, fmt.Errorf("%w: %v", ErrAuthExpired, rErr)
	}
	if opts.ExpectedUserID != "" && refreshed.UserID != opts.ExpectedUserID {
		return 0, nil, ErrAccountChanged
	}
	return postFeedback(ctx, opts.Client, refreshed.AccessToken, userAgent, payload, multipartBody, multipartContentType)
}

func decodeFeedbackResponse(status int, raw []byte) (FeedbackSubmitResult, error) {
	var out FeedbackSubmitResult
	decodeErr := json.Unmarshal(raw, &out)
	if status < 200 || status >= 300 {
		return out, mapFeedbackHTTPError(status, feedbackErrorMessage(status, raw, out.Error, decodeErr))
	}
	if !isValidFeedbackCreatedResponse(status, out, decodeErr) {
		return FeedbackSubmitResult{}, ErrInvalidFeedbackResponse
	}
	if strings.TrimSpace(out.WorkspaceURL) == "" {
		out.WorkspaceURL = fmt.Sprintf("%s/me#feedback-%d", WebsiteURL(), out.TicketID)
	}
	return out, nil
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

func isValidFeedbackCreatedResponse(status int, out FeedbackSubmitResult, decodeErr error) bool {
	if status != http.StatusCreated && status != http.StatusOK {
		return false
	}
	return decodeErr == nil && out.Outcome == "created" && out.TicketID > 0 && out.Error == ""
}

func postFeedback(
	ctx context.Context,
	client *http.Client,
	token, userAgent string,
	payload FeedbackPayload,
	multipartBody []byte,
	multipartContentType string,
) (int, []byte, error) {
	endpoint := SupabaseURL() + "/functions/v1/inferyard-feedback"
	if len(multipartBody) == 0 {
		return httpJSON(ctx, client, http.MethodPost, endpoint, map[string]string{
			"Authorization": "Bearer " + token,
			"apikey":        SupabasePublishableKey(),
			"Content-Type":  "application/json",
			"User-Agent":    userAgent,
		}, payload)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(multipartBody))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("apikey", SupabasePublishableKey())
	req.Header.Set("Content-Type", multipartContentType)
	req.Header.Set("User-Agent", userAgent)
	client = resolveCommunityHTTPClient(client, defaultFeedbackHTTPClient)
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return resp.StatusCode, out, err
}

func wrapFeedbackAuthLoadError(err error) error {
	switch err.Error() {
	case "not_authenticated":
		return ErrNotAuthenticated
	case "account_changed_reconfirm":
		return ErrAccountChanged
	default:
		return fmt.Errorf("%w: %v", ErrNotAuthenticated, err)
	}
}

func mapFeedbackHTTPError(status int, errMsg string) error {
	switch errMsg {
	case "invalid_or_expired_token", "github_identity_required", "unauthorized":
		return fmt.Errorf("%w: %s", ErrAuthExpired, errMsg)
	case "account_blocked", "profile_unavailable":
		return fmt.Errorf("%w: %s", ErrAccountBlocked, errMsg)
	case "rate_limit_exceeded":
		return fmt.Errorf("%w: %s", ErrRateLimited, errMsg)
	case "payload_too_large":
		return fmt.Errorf("%w: %s", ErrPayloadTooLarge, errMsg)
	case "too_many_screenshots":
		return fmt.Errorf("%w: %s", ErrTooManyScreenshots, errMsg)
	case "screenshot_too_large":
		return fmt.Errorf("%w: %s", ErrScreenshotTooLarge, errMsg)
	case "invalid_screenshot_type", "empty_screenshot":
		return fmt.Errorf("%w: %s", ErrInvalidScreenshot, errMsg)
	case "screenshot_upload_failed":
		return fmt.Errorf("%w: %s", ErrScreenshotUploadFailed, errMsg)
	case "screenshot_upload_incomplete":
		return fmt.Errorf("%w: %s", ErrScreenshotUploadIncomplete, errMsg)
	}
	switch status {
	case http.StatusUnauthorized:
		return fmt.Errorf("%w: %s", ErrAuthExpired, errMsg)
	case http.StatusForbidden:
		return fmt.Errorf("%w: %s", ErrAccountBlocked, errMsg)
	case http.StatusRequestEntityTooLarge:
		return fmt.Errorf("%w: %s", ErrPayloadTooLarge, errMsg)
	case http.StatusTooManyRequests:
		return fmt.Errorf("%w: %s", ErrRateLimited, errMsg)
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return fmt.Errorf("%w: %s", ErrInvalidFeedbackPayload, errMsg)
	default:
		return fmt.Errorf("feedback_submit_failed (%d): %s", status, errMsg)
	}
}
