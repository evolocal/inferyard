package pages

import (
	"cmp"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/l10n"
)

const internalErrorScopeKey = "ui_error_scope"

func l10nHasKey(key string) bool {
	return l10n.HasMessage(l10n.LanguageEn, key)
}

func l10nLookupPrefix(locale, prefix, code string) (string, bool) {
	if code == "" || strings.ContainsAny(code, ". ") || !l10nHasKey(prefix+code) {
		return "", false
	}
	return l10n.T(locale, prefix+code), true
}

var knownErrorKeyAliases = map[string]string{
	"checksum_mismatch":                                    "err.install_checksum_failed",
	"cli_upgrade_failed":                                   "core.install.err.auto_upgrade_failed",
	"device_check_timeout":                                 "sweep.err.device_check_timeout",
	"device_check_unavailable":                             "sweep.err.device_check_unavailable",
	"dirty_service_requires_bound_recovery":                "err.dirty_service_recovery_required",
	"download_failed":                                      "core.install.err.download_failed",
	"engine_environment_invalid":                           "err.engine_isolation_invalid",
	"engine_orphaned":                                      "core.engine.err.handle_orphan_first",
	"engine_owner_write_failed":                            "core.engine.err.owner_write_failed",
	"engine_process_isolation_failed":                      "err.engine_isolation_invalid",
	"engine_stop_failed":                                   "core.engine.err.orphan_stop_failed",
	"engine_stopping":                                      "common.conflict.engine_stopping",
	"engine_working_directory_invalid":                     "err.engine_isolation_invalid",
	"install_failed":                                       "core.install.err.auto_install_failed",
	"insufficient_disk_space":                              "err.polystrata.disk_insufficient",
	"invalid_model_source":                                 "err.invalid_request",
	"local_engine_chat_template_unavailable":               "err.chat_template_unavailable",
	"local_engine_installation_ineligible":                 "err.local.installation_invalid",
	"local_engine_installation_rejected":                   "err.local.installation_invalid",
	"local_engine_installation_unreadable":                 "err.local.installation_invalid",
	"local_engine_polystrata_engine_missing":               "err.polystrata.runtime_invalid",
	"local_engine_requires_explicit_candidate":             "err.local.context_speed_unsupported",
	"native_dirty_requires_bound_recovery":                 "err.dirty_service_recovery_required",
	"node_offline":                                         "core.err.node_offline",
	"node_platform_unknown":                                "core.err.node_platform_unknown",
	"not_resumable":                                        "common.conflict.not_resumable",
	"output_exists":                                        "common.conflict.output_exists",
	"output_name_exhausted":                                "core.err.output_name_exhausted",
	"polystrata_config_required":                           "err.polystrata.config_missing",
	"polystrata_credentialed_env_url":                      "err.polystrata.plaintext_credential_rejected",
	"polystrata_gguf_architecture_unsupported":             "err.polystrata.model_unsupported",
	"preflight_missing":                                    "err.blocked",
	"previous_local_process_still_alive":                   "err.old_service_still_alive",
	"python_runtime_unavailable":                           "err.python_runtime_unavailable",
	"remote_rpc_failed":                                    "core.err.remote_rpc_failed",
	"run_incomplete":                                       "err.incomplete",
	"run_stop_timeout":                                     "sweep.err.run_stop_timeout",
	"run_unreadable":                                       "sweep.err.run_unreadable",
	"service_active":                                       "common.conflict.run_or_engine_active",
	"startup_timeout":                                      "err.engine_start_timeout",
	"sweep_corrupt":                                        "sweep.err.corrupt",
	"sweep_engine_unsupported":                             "sweep.block.engine_unsupported",
	"sweep_nothing_to_run":                                 "sweep.block.nothing_to_run",
	"sweep_too_large":                                      "sweep.err.too_large",
	"unsupported_engine_build_requires_adapter_validation": "err.unsupported_engine_build",
	"unsupported_format":                                   "core.report.err.unsupported_format",
	"unsupported_report_format":                            "core.report.err.unsupported_format",
	"xcode_clt_missing":                                    "err.polystrata.xcode_clt_missing",
}

func humanKnownFor(locale, code string) (string, bool) {
	if code == "" || code == "unknown_code" || code == "model_context_unsupported_detail" {
		return "", false
	}
	if key, ok := knownErrorKeyAliases[code]; ok {
		return l10n.T(locale, key), true
	}
	switch {
	case strings.HasPrefix(code, "local_engine_"):
		return l10nLookupPrefix(locale, "err.local.", strings.TrimPrefix(code, "local_engine_"))
	case strings.HasPrefix(code, "polystrata_"):
		return l10nLookupPrefix(locale, "err.polystrata.", strings.TrimPrefix(code, "polystrata_"))
	default:
		return l10nLookupPrefix(locale, "err.", code)
	}
}

func stringDetail(details map[string]any, key string) string {
	v, _ := details[key].(string)
	return v
}

func detailInt64(details map[string]any, key string) (int64, bool) {
	switch v := details[key].(type) {
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		return int64(v), true
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return n, true
		}
		if f, err := v.Float64(); err == nil {
			return int64(f), true
		}
	case string:
		if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

func contextLimitLine(e *core.ApiError) string {
	if e == nil || (e.Code != "model_context_unsupported" && !slices.Contains(e.Limitations, "model_context_unsupported")) {
		return ""
	}
	reqCtx, okReq := detailInt64(e.Details, "requested_context_size")
	maxCtx, okMax := detailInt64(e.Details, "max_context_size")
	if !okReq || !okMax || reqCtx <= 0 || maxCtx <= 0 {
		return ""
	}
	return l10n.TRf("err.model_context_unsupported_detail", "requested", strconv.FormatInt(reqCtx, 10), "max", strconv.FormatInt(maxCtx, 10))
}

func stopReasonBannerLine(e *core.ApiError) string {
	if e == nil || e.Code != "run_incomplete" {
		return ""
	}
	stop := strings.TrimSpace(stringDetail(e.Details, "stop_reason"))
	if stop == "" {
		return ""
	}
	return l10n.TR("common.stop_reason") + ": " + stopReasonLabelFor(nil, stop)
}

func isBoilerplateErrorMessage(code, rawMsg string, details map[string]any) bool {
	msg := strings.TrimSpace(rawMsg)
	if msg == "" || msg == code {
		return true
	}
	reason, scope, ver := strings.TrimSpace(stringDetail(details, "reason")), strings.TrimSpace(stringDetail(details, internalErrorScopeKey)), strings.TrimPrefix(core.Version, "v")
	for _, loc := range []string{"", l10n.LanguageEn, l10n.LanguageZhHans} {
		if known, ok := humanKnownFor(loc, code); ok && msg == strings.TrimSpace(known) {
			return true
		}
		if code != "" && msg == strings.TrimSpace(l10n.T(loc, "core.err."+code)) {
			return true
		}
		if code == "conflict" && reason != "" {
			if lbl := strings.TrimSpace(conflictReasonLabelFor(loc, reason)); lbl != "" && msg == lbl {
				return true
			}
			if reason == "output_exists" && msg == strings.TrimSpace(l10n.T(loc, "core.err.output_exists")) {
				return true
			}
		}
		if scope == "node_upgrade" {
			if key, ok := nodeUpgradeErrorKeys[code]; ok {
				base := strings.TrimSpace(l10n.Tf(loc, key, "version", ver))
				if msg == base {
					return true
				}
				if d := strings.TrimSpace(stringDetail(details, "detail")); d != "" && msg == strings.TrimSpace(l10n.Tf(loc, "nodes.lib.dl_error_detail", "reason", base, "detail", d)) {
					return true
				}
			}
		}
	}
	return false
}

func resolveErrorHeadline(e *core.ApiError) (string, bool) {
	if e == nil {
		return "", false
	}
	if stringDetail(e.Details, internalErrorScopeKey) == "node_upgrade" {
		if key, ok := nodeUpgradeErrorKeys[e.Code]; ok {
			return l10n.TRf(key, "version", strings.TrimPrefix(core.Version, "v")), true
		}
	}
	if e.Code == "conflict" {
		if reason := strings.TrimSpace(stringDetail(e.Details, "reason")); reason != "" {
			if label := conflictReasonLabel(reason); label != "" {
				return label, true
			}
		}
	}
	if msg, ok := humanKnown(e.Code); ok {
		return msg, true
	}
	if trimmed := strings.TrimSpace(e.Message); trimmed != "" && trimmed != e.Code {
		return trimmed, false
	}
	return human(e.Code), false
}

func resolveErrorHeadlineText(e *core.ApiError) string {
	headline, _ := resolveErrorHeadline(e)
	return headline
}

func resolveErrorBannerParts(e *core.ApiError) (headline string, extraLines []string, detailText string, logTailText string) {
	if e == nil {
		return "", nil, "", ""
	}
	var matchedKnown bool
	headline, matchedKnown = resolveErrorHeadline(e)
	seen := map[string]bool{headline: true}
	if ctxLine := contextLimitLine(e); ctxLine != "" && !seen[ctxLine] {
		seen[ctxLine], extraLines = true, append(extraLines, ctxLine)
	}
	if stopLine := stopReasonBannerLine(e); stopLine != "" && !seen[stopLine] {
		seen[stopLine], extraLines = true, append(extraLines, stopLine)
	}
	for _, v := range e.Limitations {
		if v == e.Code {
			continue
		}
		if msg, ok := humanKnown(v); ok && !seen[msg] {
			seen[msg], extraLines = true, append(extraLines, msg)
		}
	}
	detailText, logTailText = strings.TrimSpace(stringDetail(e.Details, "detail")), strings.TrimSpace(stringDetail(e.Details, "log_tail"))
	if matchedKnown && detailText == "" && !isBoilerplateErrorMessage(e.Code, e.Message, e.Details) {
		if distinct := strings.TrimSpace(e.Message); distinct != "" && !seen[distinct] {
			detailText = distinct
		}
	}
	return headline, extraLines, detailText, logTailText
}

func formatSpeedErrorText(e *core.ApiError) string {
	if e == nil {
		return ""
	}
	headline, extraLines, detailText, _ := resolveErrorBannerParts(e)
	parts := appendNonEmpty(make([]string, 0, 2+len(extraLines)), headline)
	parts = append(parts, extraLines...)
	if detailText != "" && detailText != headline {
		parts = append(parts, detailText)
	}
	return strings.Join(parts, l10n.TR("common.list_separator"))
}

func formatErrorDiagnostics(e *core.ApiError, customHeadline string) string {
	if e == nil {
		return ""
	}
	headline, extraLines, detailText, logTailText := resolveErrorBannerParts(e)
	headline = cmp.Or(strings.TrimSpace(customHeadline), headline)
	lines := appendNonEmpty(nil, headline)
	if e.Code != "" {
		lines = append(lines, "code: "+e.Code)
	}
	if lims := distinctErrorLimitations(e); len(lims) > 0 {
		lines = append(lines, "limitations: "+strings.Join(lims, ", "))
	}
	for _, line := range extraLines {
		if line != "" && line != headline {
			lines = append(lines, line)
		}
	}
	if detailText != "" {
		lines = append(lines, "detail:\n"+detailText)
	}
	if logTailText != "" {
		lines = append(lines, "log_tail:\n"+logTailText)
	}
	return strings.Join(lines, "\n")
}
