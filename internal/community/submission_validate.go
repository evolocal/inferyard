package community

import (
	"fmt"
	"math"
	"regexp"
	"strings"
)

const (
	submissionMaxSafeInt   = int64(9007199254740991)
	submissionMinTPS       = 0.0001
	submissionMaxTPS       = 100000.0
	submissionMaxLatencyMS = 86_400_000.0
	submissionMaxContext   = int64(10_000_000)
)

var (
	submissionEngineRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
	submissionBackendRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}(?:(?:, |[/+|])[a-z0-9][a-z0-9._-]{0,31}){0,5}$`)
	backendCommaSpacesRe    = regexp.MustCompile(`\s*,\s*`)
	backendSepSpacesRe      = regexp.MustCompile(`\s*([/+|])\s*`)
	feedbackSingleLineWSRe  = regexp.MustCompile(`[\r\n\t]+`)
	supportedScorerVersions = map[string]bool{
		"phase2.v3": true,
		"phase2.v2": true,
		"phase2.v1": true,
	}
)

func normalizeSubmissionEngine(raw string) string {
	return strings.ToLower(strings.TrimSpace(raw))
}

func normalizeSubmissionBackend(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = backendCommaSpacesRe.ReplaceAllString(s, ", ")
	s = backendSepSpacesRe.ReplaceAllString(s, "$1")
	return s
}

func isValidSubmissionTPS(v *float64) bool {
	if v == nil {
		return true
	}
	return !math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= submissionMinTPS && *v <= submissionMaxTPS
}

func isValidSubmissionBytes(v *int64) bool {
	if v == nil {
		return true
	}
	return *v >= 0 && *v <= submissionMaxSafeInt
}

func isValidSubmissionLatency(v *float64) bool {
	if v == nil {
		return true
	}
	return !math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= 0 && *v <= submissionMaxLatencyMS
}

func validateSubmissionPayload(p SubmissionPayload) error {
	eng := normalizeSubmissionEngine(p.Engine)
	if eng == "" || len(eng) > 64 || !submissionEngineRe.MatchString(eng) {
		return fmt.Errorf("invalid_engine: %q", p.Engine)
	}
	be := normalizeSubmissionBackend(p.Backend)
	if be == "" || len(be) > 64 || !submissionBackendRe.MatchString(be) {
		return fmt.Errorf("invalid_backend: %q", p.Backend)
	}
	sv := strings.TrimSpace(p.ScorerVersion)
	if !supportedScorerVersions[sv] {
		return fmt.Errorf("unsupported_scorer_version: %s", sv)
	}
	if !isValidSubmissionTPS(p.SpeedTPS) {
		return fmt.Errorf("invalid_speed_tps")
	}
	if !isValidSubmissionTPS(p.DecodeTPS) {
		return fmt.Errorf("invalid_decode_tps")
	}
	if !isValidSubmissionTPS(p.OutputTPS) {
		return fmt.Errorf("invalid_output_tps")
	}
	if !isValidSubmissionBytes(p.PeakMemBytes) {
		return fmt.Errorf("invalid_peak_mem_bytes")
	}
	if !isValidSubmissionBytes(p.PeakGPUMemBytes) {
		return fmt.Errorf("invalid_peak_gpu_mem_bytes")
	}
	if !isValidSubmissionLatency(p.LatencyP50Ms) {
		return fmt.Errorf("invalid_latency_p50_ms")
	}
	if !isValidSubmissionLatency(p.LatencyP95Ms) {
		return fmt.Errorf("invalid_latency_p95_ms")
	}
	if p.LatencyP50Ms != nil && p.LatencyP95Ms != nil && *p.LatencyP95Ms < *p.LatencyP50Ms {
		return fmt.Errorf("invalid_latency_p95_ms")
	}
	if p.ContextSize != nil && (*p.ContextSize < 1 || *p.ContextSize > submissionMaxContext) {
		return fmt.Errorf("invalid_context_size")
	}
	return nil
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
