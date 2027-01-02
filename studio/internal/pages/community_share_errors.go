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
	"diagnostic_run_not_eligible":                 "reports.community.error_diagnostic",
	"retired_agent_scenario":                      "reports.community.error_retired_scenario",
	"unknown_artifact":                            "reports.community.error_unknown_artifact",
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
	case msg == "diagnostic_run_not_eligible", strings.HasPrefix(msg, "diagnostic_run_not_eligible:"):
		return "reports.community.error_diagnostic"
	case strings.HasPrefix(msg, "unsupported_suite_or_bundle_version"), strings.HasPrefix(msg, "unsupported_scorer_version"):
		return "reports.community.error_suite"
	case strings.HasPrefix(msg, "external_extension_not_submittable"):
		return "reports.community.error_external_suite"
	case msg == "ineligible_agent_outcome", strings.HasPrefix(msg, "ineligible_agent_outcome:"):
		return "reports.community.error_agent_ineligible"
	case msg == "retired_agent_scenario", strings.HasPrefix(msg, "retired_agent_scenario:"):
		return "reports.community.error_retired_scenario"
	case msg == "unknown_artifact", strings.HasPrefix(msg, "unknown_artifact:"),
		msg == "unmatched_artifact", strings.HasPrefix(msg, "unmatched_artifact:"),
		msg == "artifact_not_recognized", strings.HasPrefix(msg, "artifact_not_recognized:"):
		return "reports.community.error_unknown_artifact"
	case msg == "run_not_sealed", msg == "run_not_sealed_missing_manifest", strings.HasPrefix(msg, "run_not_sealed:"):
		return "reports.community.error_not_sealed"
	case msg == "blocked_model_security", strings.HasPrefix(msg, "blocked_model_security:"):
		return "reports.community.error_security"
	case msg == community.ErrorCodeSecurityOverrideNotAllowed, strings.HasPrefix(msg, community.ErrorCodeSecurityOverrideNotAllowed+":"):
		return "reports.community.error_security_override"
	case msg == "launch_config_credentials_forbidden", strings.HasPrefix(msg, "launch_config_credentials_forbidden:"):
		return "reports.community.error_credentials"
	default:
		return "reports.community.error_evidence"
	}
}
