package community

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	Outcome      string `json:"outcome"`
	TicketID     int64  `json:"ticket_id"`
	Status       string `json:"status"`
	WorkspaceURL string `json:"workspace_url"`
	Error        string `json:"error,omitempty"`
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
}

// SubmitFeedbackOptions configures optional user guard and HTTP client for SubmitFeedback.
type SubmitFeedbackOptions struct {
	ExpectedUserID string
	Client         *http.Client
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
	titleLen := utf8.RuneCountInString(p.Title)
	if titleLen == 0 || titleLen > MaxFeedbackTitleRunes {
		return fmt.Errorf("%w: title must be 1..%d characters", ErrInvalidFeedbackPayload, MaxFeedbackTitleRunes)
	}
	p.Description = strings.TrimSpace(p.Description)
	if utf8.RuneCountInString(p.Description) > MaxFeedbackDescriptionRunes {
		return fmt.Errorf("%w: description must be at most %d characters", ErrInvalidFeedbackPayload, MaxFeedbackDescriptionRunes)
	}
	if err := trimAndCheckMaxRunes(&p.ErrorCode, "error_code", MaxFeedbackErrorCodeRunes); err != nil {
		return err
	}
	if err := trimAndCheckMaxRunes(&p.AppVersion, "app_version", MaxFeedbackAppVersionRunes); err != nil {
		return err
	}
	if err := trimAndCheckMaxRunes(&p.OSPlatform, "os_platform", MaxFeedbackOSPlatformRunes); err != nil {
		return err
	}
	if err := trimAndCheckMaxRunes(&p.HardwareLabel, "hardware_label", MaxFeedbackHardwareLabelRunes); err != nil {
		return err
	}
	if err := trimAndCheckMaxRunes(&p.HardwareClass, "hardware_class", MaxFeedbackHardwareClassRunes); err != nil {
		return err
	}
	if p.Diagnostics != nil {
		if strings.TrimSpace(p.Diagnostics.SchemaVersion) == "" {
			p.Diagnostics.SchemaVersion = FeedbackDiagnosticsSchemaVersion
		}
		if p.Diagnostics.SchemaVersion != FeedbackDiagnosticsSchemaVersion {
			return fmt.Errorf("%w: unsupported diagnostics schema_version %q", ErrInvalidFeedbackPayload, p.Diagnostics.SchemaVersion)
		}
		if strings.TrimSpace(p.Diagnostics.Client) == "" {
			p.Diagnostics.Client = p.Source
		}
		if !IsValidFeedbackSource(p.Diagnostics.Client) {
			return fmt.Errorf("%w: invalid diagnostics client %q", ErrInvalidFeedbackPayload, p.Diagnostics.Client)
		}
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
	userAgent := cliUserAgent
	if payload.Source == FeedbackSourceStudio {
		userAgent = studioUserAgent
	}
	token, err := loadAccessTokenForUser(opts.ExpectedUserID)
	if err != nil {
		return FeedbackSubmitResult{}, wrapFeedbackAuthLoadError(err)
	}
	status, raw, err := postFeedback(ctx, opts.Client, token, userAgent, payload)
	if err != nil {
		return FeedbackSubmitResult{}, err
	}
	if status == http.StatusUnauthorized {
		refreshed, rErr := RefreshToken(ctx, opts.Client)
		if rErr != nil {
			return FeedbackSubmitResult{}, fmt.Errorf("%w: %v", ErrAuthExpired, rErr)
		}
		if opts.ExpectedUserID != "" && refreshed.UserID != opts.ExpectedUserID {
			return FeedbackSubmitResult{}, ErrAccountChanged
		}
		status, raw, err = postFeedback(ctx, opts.Client, refreshed.AccessToken, userAgent, payload)
		if err != nil {
			return FeedbackSubmitResult{}, err
		}
	}
	var out FeedbackSubmitResult
	decodeErr := json.Unmarshal(raw, &out)
	if status < 200 || status >= 300 {
		errMsg := strings.TrimSpace(out.Error)
		if errMsg == "" && decodeErr != nil {
			errMsg = truncateRunes(strings.TrimSpace(string(raw)), 200)
		}
		if errMsg == "" {
			errMsg = fmt.Sprintf("http_%d", status)
		}
		return out, mapFeedbackHTTPError(status, errMsg)
	}
	if (status != http.StatusCreated && status != http.StatusOK) || decodeErr != nil ||
		out.Outcome != "created" || out.TicketID <= 0 || out.Error != "" {
		return FeedbackSubmitResult{}, ErrInvalidFeedbackResponse
	}
	if strings.TrimSpace(out.WorkspaceURL) == "" {
		out.WorkspaceURL = fmt.Sprintf("%s/me#feedback-%d", WebsiteURL(), out.TicketID)
	}
	return out, nil
}

func postFeedback(ctx context.Context, client *http.Client, token, userAgent string, payload FeedbackPayload) (int, []byte, error) {
	return httpJSON(ctx, client, http.MethodPost, SupabaseURL()+"/functions/v1/inferyard-feedback", map[string]string{
		"Authorization": "Bearer " + token,
		"apikey":        SupabasePublishableKey(),
		"Content-Type":  "application/json",
		"User-Agent":    userAgent,
	}, payload)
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
