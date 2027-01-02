package community

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"regexp"
	"strings"

	"inferyard/internal/agentbench"
	"inferyard/internal/catalog"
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
	submitErrorCodeMap = map[string]error{
		"invalid_or_expired_token": ErrAuthExpired,
		"github_identity_required": ErrAuthExpired,
		"missing_bearer_token":     ErrAuthExpired,
		"empty_bearer_token":       ErrAuthExpired,
		"unauthorized":             ErrAuthExpired,
		"account_blocked":          ErrAccountBlocked,
		"profile_unavailable":      ErrAccountBlocked,
		"rate_limit_exceeded":      ErrRateLimited,
		"payload_too_large":        ErrPayloadTooLarge,
	}
	submitHTTPStatusMap = map[int]error{
		http.StatusUnauthorized:          ErrAuthExpired,
		http.StatusForbidden:             ErrAccountBlocked,
		http.StatusRequestEntityTooLarge: ErrPayloadTooLarge,
		http.StatusTooManyRequests:       ErrRateLimited,
	}
)

func decodeSubmitResponse(raw []byte) (SubmitResult, map[string]any, bool, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var obj map[string]any
	if err := dec.Decode(&obj); err != nil {
		return SubmitResult{}, nil, false, err
	}
	if obj == nil {
		return SubmitResult{}, nil, false, ErrInvalidSubmissionResponse
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return SubmitResult{}, nil, false, ErrInvalidSubmissionResponse
	}
	var out SubmitResult
	for _, f := range []struct {
		k string
		d *string
	}{
		{"error", &out.Error},
		{"outcome", &out.Outcome},
		{"status", &out.Status},
		{"visibility", &out.Visibility},
		{"workspace_url", &out.WorkspaceURL},
	} {
		v, ok := obj[f.k]
		if !ok || v == nil {
			continue
		}
		s, ok := v.(string)
		if !ok {
			return out, nil, false, ErrInvalidSubmissionResponse
		}
		*f.d = s
	}
	hasID := false
	if v, ok := obj["submission_id"]; ok && v != nil {
		n, ok := v.(json.Number)
		if !ok {
			return out, nil, false, ErrInvalidSubmissionResponse
		}
		id, err := n.Int64()
		if err != nil {
			return out, nil, false, ErrInvalidSubmissionResponse
		}
		out.SubmissionID, hasID = id, true
	}
	return out, obj, hasID, nil
}

func mapSubmitHTTPError(status int, errMsg string) error {
	sentinel := submitErrorCodeMap[errMsg]
	if sentinel == nil {
		sentinel = submitHTTPStatusMap[status]
	}
	if sentinel != nil {
		if errMsg == sentinel.Error() {
			return fmt.Errorf("submit_failed (%d): %w", status, sentinel)
		}
		return fmt.Errorf("submit_failed (%d): %w: %s", status, sentinel, errMsg)
	}
	return fmt.Errorf("submit_failed (%d): %s", status, errMsg)
}

func parseSubmitResponse(status int, raw []byte) (SubmitResult, map[string]any, bool, error) {
	out, extra, hasID, decodeErr := decodeSubmitResponse(raw)
	out.WorkspaceURL = WebsiteURL() + "/me"
	if status < 200 || status >= 300 {
		return out, nil, false, mapSubmitHTTPError(status, feedbackErrorMessage(status, raw, out.Error, decodeErr))
	}
	if (status != http.StatusOK && status != http.StatusCreated) || decodeErr != nil || (out.Outcome != "created" && out.Outcome != "duplicate") || out.Error != "" {
		return SubmitResult{}, nil, false, ErrInvalidSubmissionResponse
	}
	return out, extra, hasID, nil
}

func newCLISubmitResult(res SubmitResult, payload SubmissionPayload, extra map[string]any, hasID bool) CLISubmitResult {
	out := CLISubmitResult{Outcome: res.Outcome, Status: res.Status, Visibility: res.Visibility, WorkspaceURL: res.WorkspaceURL, Submission: payload, Extra: extra}
	if hasID {
		id := res.SubmissionID
		out.SubmissionID = &id
	}
	return out
}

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
	if strings.TrimSpace(p.Suite) != "" && !catalog.IsSupportedSuiteBundleVersion(p.Suite, p.BundleVersion) {
		return fmt.Errorf("unsupported_suite_or_bundle_version: %s@%s", p.Suite, p.BundleVersion)
	}
	if p.AgentMetrics != nil && catalog.IsRetiredAgentScenario(p.AgentMetrics.ScenarioID) {
		return fmt.Errorf("retired_agent_scenario: %s", strings.TrimSpace(p.AgentMetrics.ScenarioID))
	}
	if strings.TrimSpace(p.Suite) == agentbench.SuiteID || p.AgentMetrics != nil {
		status := ""
		if p.AgentMetrics != nil {
			status = strings.TrimSpace(p.AgentMetrics.CompletionStatus)
		}
		if !catalog.IsEligibleAgentInteractionOutcome(status, p.Passed, p.Total, p.PassRate) {
			return fmt.Errorf("ineligible_agent_outcome: status=%s", status)
		}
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

func buildCatalogBindingIndex(doc *catalog.RawCatalog) (map[string]bool, map[string]string, map[string]string) {
	known, byBase, ambiguous := map[string]bool{}, map[string]string{}, map[string]bool{}
	byRepo, ambiguousRepo := map[string]string{}, map[string]bool{}
	if doc == nil {
		return known, byBase, byRepo
	}
	addKey := func(target map[string]string, amb map[string]bool, raw, artID string) {
		if strings.TrimSpace(raw) == "" {
			return
		}
		key := strings.ToLower(portableBase(raw))
		if key == "" {
			return
		}
		if prev, ok := target[key]; !ok {
			target[key] = artID
		} else if prev != artID {
			amb[key] = true
		}
	}
	for _, fam := range doc.Models {
		for _, art := range fam.Artifacts {
			if art.ID == "" {
				continue
			}
			known[art.ID] = true
			for _, src := range []*catalog.RawSource{art.Sources.HF, art.Sources.ModelScope} {
				if src != nil {
					addKey(byBase, ambiguous, src.Path, art.ID)
					addKey(byRepo, ambiguousRepo, src.Repo, art.ID)
				}
			}
			if art.Sources.Polystrata != nil && art.Sources.Polystrata.GGUFSources != nil {
				g := art.Sources.Polystrata.GGUFSources
				addKey(byBase, ambiguous, g.Filename, art.ID)
				addKey(byRepo, ambiguousRepo, g.HuggingFaceRepo, art.ID)
				addKey(byRepo, ambiguousRepo, g.ModelScopeRepo, art.ID)
			}
		}
	}
	for k := range ambiguous {
		delete(byBase, k)
	}
	for k := range ambiguousRepo {
		delete(byRepo, k)
	}
	return known, byBase, byRepo
}
