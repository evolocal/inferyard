package pages

import (
	"errors"
	"strings"

	"inferyard/internal/community"
)

var shareCodeProblems = map[string]string{
	"unsupported_suite_or_bundle_version":         "reports.community.error_suite",
	"unsupported_scorer_version":                  "reports.community.error_suite",
	"payload_too_large":                           "reports.community.error_size",
	"rate_limit_exceeded":                         "reports.community.error_limit",
	"already_withdrawn":                           "reports.community.error_withdrawn",
	"account_blocked":                             "reports.community.error_account",
	"profile_unavailable":                         "reports.community.error_account",
	"github_profile_sync_failed":                  "reports.community.error_account",
	"invalid_or_expired_token":                    "reports.community.error_auth",
	"github_identity_required":                    "reports.community.error_auth",
	"missing_bearer_token":                        "reports.community.error_auth",
	"empty_bearer_token":                          "reports.community.error_auth",
	"blocked_model_security":                      "reports.community.error_security",
	community.ErrorCodeSecurityOverrideNotAllowed: "reports.community.error_security_override",
	"launch_config_credentials_forbidden":         "reports.community.error_credentials",
	"ineligible_agent_outcome":                    "reports.community.error_agent_ineligible",
}

func classifyCommunityShareError(res community.SubmitResult, err error) string {
	if key, ok := shareCodeProblems[strings.TrimSpace(res.Error)]; ok {
		return key
	}
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, community.ErrInvalidSubmissionResponse):
		return "reports.community.error_response"
	case errors.Is(err, community.ErrAuthExpired),
		errors.Is(err, community.ErrNotAuthenticated),
		errors.Is(err, community.ErrAccountChanged):
		return "reports.community.error_auth"
	case errors.Is(err, community.ErrAccountBlocked):
		return "reports.community.error_account"
	case errors.Is(err, community.ErrRateLimited):
		return "reports.community.error_limit"
	case errors.Is(err, community.ErrPayloadTooLarge):
		return "reports.community.error_size"
	}
	msg := strings.TrimSpace(err.Error())
	switch {
	case msg == "blocked_model_security", strings.HasPrefix(msg, "blocked_model_security:"):
		return "reports.community.error_security"
	case msg == community.ErrorCodeSecurityOverrideNotAllowed, strings.HasPrefix(msg, community.ErrorCodeSecurityOverrideNotAllowed+":"):
		return "reports.community.error_security_override"
	case msg == "launch_config_credentials_forbidden", strings.HasPrefix(msg, "launch_config_credentials_forbidden:"):
		return "reports.community.error_credentials"
	case msg == "ineligible_agent_outcome", strings.HasPrefix(msg, "ineligible_agent_outcome:"):
		return "reports.community.error_agent_ineligible"
	case msg == "invalid_token_response":
		return "reports.community.error_auth"
	case strings.HasPrefix(msg, "submit_failed (4"):
		return "reports.community.error_rejected"
	default:
		return "reports.community.error_network"
	}
}

func classifyProjectShareError(err error) string {
	msg := strings.TrimSpace(err.Error())
	switch {
	case strings.HasPrefix(msg, "unsupported_suite_or_bundle_version"):
		return "reports.community.error_suite"
	case msg == "ineligible_agent_outcome", strings.HasPrefix(msg, "ineligible_agent_outcome:"):
		return "reports.community.error_agent_ineligible"
	default:
		return "reports.community.error_evidence"
	}
}
