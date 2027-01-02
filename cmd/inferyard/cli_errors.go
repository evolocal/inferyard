package main

import (
	"fmt"
	"strings"

	"inferyard/internal/redaction"
)

func formatPreflightStderr(code, rawDetail string) string {
	if code == "windows_phase2_live_not_supported" {
		return "Windows live experiments are not supported yet"
	}
	detail := sanitizeStderrDetail(code, rawDetail)
	hint := preflightCodeHint(code)
	if detail != "" {
		return fmt.Sprintf("preflight blocked (%s): %s; %s", code, detail, hint)
	}
	return fmt.Sprintf("preflight blocked (%s): %s", code, hint)
}

func formatHostLockStderr(code, rawDetail string) string {
	detail := sanitizeStderrDetail(code, rawDetail)
	hint := "another benchmark run may be active or left a stale lock; wait for it to finish or re-run with --recovery-confirm"
	if detail != "" {
		return fmt.Sprintf("preflight blocked (%s): %s; %s", code, detail, hint)
	}
	return fmt.Sprintf("preflight blocked (%s): %s", code, hint)
}

func formatEvidenceStderr(code, rawDetail string) string {
	detail := sanitizeStderrDetail(code, rawDetail)
	hint := evidenceCodeHint(code)
	if detail != "" {
		return fmt.Sprintf("evidence error (%s): %s; %s", code, detail, hint)
	}
	return fmt.Sprintf("evidence error (%s): %s", code, hint)
}

func sanitizeStderrDetail(code, rawDetail string) string {
	clean := redaction.SanitizeText(rawDetail, 240, true)
	if clean == "" || clean == code {
		return ""
	}
	return clean
}

func preflightCodeHint(code string) string {
	switch {
	case code == "endpoint_auth_failed" || strings.Contains(code, "auth"):
		return "check --api-key-env or endpoint credentials"
	case strings.Contains(code, "lock"):
		return "another benchmark run may be active or left a stale lock; stop it or re-run with --recovery-confirm"
	case strings.Contains(code, "memory"):
		return "free memory, reduce --context, or pick a smaller quantization"
	case strings.Contains(code, "disk"):
		return "free disk space or choose another --out directory"
	case strings.Contains(code, "endpoint") || strings.Contains(code, "service"):
		return "verify the target model service is running and reachable (run 'inferyard doctor')"
	default:
		return "verify configuration, identity, and service readiness (run 'inferyard doctor')"
	}
}

func evidenceCodeHint(code string) string {
	switch {
	case strings.HasPrefix(code, "derived_evidence_damaged") || strings.Contains(code, "corrupt") || strings.Contains(code, "checksum") || strings.Contains(code, "hash"):
		return "run directory appears modified or incomplete; inspect with 'inferyard verify' or re-run into a clean directory"
	case strings.Contains(code, "missing") || strings.Contains(code, "not_found"):
		return "verify the --run or workspace path contains a sealed run (check with 'inferyard verify')"
	default:
		return "inspect the evidence directory with 'inferyard verify' and check file permissions"
	}
}
