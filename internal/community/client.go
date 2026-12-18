package community

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"

	"inferyard/internal/catalog"
)

const (
	SubmissionSchemaVersion        = "community-submission.v1"
	aggregatesCacheFile            = "community-aggregates.json"
	leaderboardAggregatesCacheFile = "community-leaderboard-aggregates.json"
	studioUserAgent                = "InferYard-Studio/1"
	cliUserAgent                   = "InferYard-CLI/1"
)

// CategoryScore holds per-category pass counts and pass rate (matching catalog.CategoryScore).
type CategoryScore = catalog.CategoryScore

// AggregateEntry mirrors public_community_aggregates from Supabase.
type AggregateEntry struct {
	ArtifactID              string             `json:"artifact_id"`
	HardwareClass           string             `json:"hardware_class"`
	Engine                  string             `json:"engine"`
	Backend                 string             `json:"backend"`
	Suite                   string             `json:"suite"`
	BundleVersion           string             `json:"bundle_version"`
	ScorerVersion           string             `json:"scorer_version"`
	ReasoningMode           string             `json:"reasoning_mode"`
	SpeedMetric             string             `json:"speed_metric"`
	MedianTPS               *float64           `json:"median_tps"`
	P25TPS                  *float64           `json:"p25_tps"`
	P75TPS                  *float64           `json:"p75_tps"`
	MedianPassRate          *float64           `json:"median_pass_rate"`
	SampleCount             int                `json:"sample_count"`
	ContributorCount        int                `json:"contributor_count"`
	UpdatedAt               string             `json:"updated_at"`
	MedianPeakMemBytes      *int64             `json:"median_peak_mem_bytes,omitempty"`
	MedianPeakGPUMemBytes   *int64             `json:"median_peak_gpu_mem_bytes,omitempty"`
	MedianLatencyP50Ms      *float64           `json:"median_latency_p50_ms,omitempty"`
	MedianCategoryPassRates map[string]float64 `json:"median_category_pass_rates,omitempty"`
}

// SubmissionPayload matches community-submission.v1 accepted by inferyard-submit.
type SubmissionPayload struct {
	SchemaVersion        string          `json:"schema_version"`
	SourceManifestSHA256 string          `json:"source_manifest_sha256"`
	ArtifactID           string          `json:"artifact_id"`
	ModelSourceRef       string          `json:"model_source_ref"`
	ModelTitle           string          `json:"model_title,omitempty"`
	ModelQuantization    string          `json:"model_quantization,omitempty"`
	ModelPublisher       string          `json:"model_publisher,omitempty"`
	BindingConfidence    string          `json:"binding_confidence"`
	Engine               string          `json:"engine"`
	Backend              string          `json:"backend"`
	Suite                string          `json:"suite"`
	BundleVersion        string          `json:"bundle_version"`
	ScorerVersion        string          `json:"scorer_version"`
	ReasoningMode        string          `json:"reasoning_mode"`
	SpeedMetric          string          `json:"speed_metric"`
	SpeedTPS             *float64        `json:"speed_tps"`
	Passed               *int                     `json:"passed"`
	Total                *int                     `json:"total"`
	PassRate             *float64                 `json:"pass_rate"`
	CategoryScores       map[string]CategoryScore `json:"category_scores,omitempty"`
	PeakMemBytes         *int64                   `json:"peak_mem_bytes"`
	PeakGPUMemBytes      *int64          `json:"peak_gpu_mem_bytes"`
	DecodeTPS            *float64        `json:"decode_tps"`
	OutputTPS            *float64        `json:"output_tps"`
	LatencyP50Ms         *float64        `json:"latency_p50_ms"`
	LatencyP95Ms         *float64        `json:"latency_p95_ms"`
	ContextSize          *int64          `json:"context_size"`
	HardwareLabel        string          `json:"hardware_label"`
	HardwareClass        string          `json:"hardware_class"`
	Visibility           string          `json:"visibility"`
	Note                 string          `json:"note"`
	SVGOutputs           []SubmissionSVG `json:"svg_outputs,omitempty"`
}

// SubmitResult captures the outcome of POST /functions/v1/inferyard-submit.
type SubmitResult struct {
	Outcome      string `json:"outcome"`
	SubmissionID int64  `json:"submission_id"`
	Status       string `json:"status"`
	Visibility   string `json:"visibility"`
	WorkspaceURL string `json:"workspace_url"`
	Error        string `json:"error,omitempty"`
}

// CLISubmitResult captures the Python-compatible `inferyard submit` result payload.
type CLISubmitResult struct {
	Outcome      string            `json:"outcome,omitempty"`
	SubmissionID *int64            `json:"submission_id,omitempty"`
	Status       string            `json:"status,omitempty"`
	Visibility   string            `json:"visibility,omitempty"`
	WorkspaceURL string            `json:"workspace_url,omitempty"`
	Submission   SubmissionPayload `json:"submission"`
	Extra        map[string]any    `json:"-"`
}

// MarshalJSON produces `{status: "previewed", submission}` on dry-run and
// `{...edge_fn_fields, workspace_url, submission}` on HTTP 200/201.
func (r CLISubmitResult) MarshalJSON() ([]byte, error) {
	out := make(map[string]any, len(r.Extra)+6)
	maps.Copy(out, r.Extra)
	if r.Outcome != "" {
		out["outcome"] = r.Outcome
	}
	if r.SubmissionID != nil {
		out["submission_id"] = *r.SubmissionID
	}
	if r.Status != "" {
		out["status"] = r.Status
	}
	if r.Visibility != "" {
		out["visibility"] = r.Visibility
	}
	if r.WorkspaceURL != "" {
		out["workspace_url"] = r.WorkspaceURL
	}
	out["submission"] = r.Submission
	return json.Marshal(out)
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	n := 0
	for idx := range s {
		if n == maxRunes {
			return s[:idx]
		}
		n++
	}
	return s
}

// NormalizeHardwareClass converts a hardware label into a lowercase dash-separated class slug.
func NormalizeHardwareClass(label string) string {
	var b strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(label)) {
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
			prevDash = false
		} else if !prevDash {
			b.WriteByte('-')
			prevDash = true
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "unknown"
	}
	return truncateRunes(res, 120)
}

func aggregatesCachePath() string {
	dir := catalog.CacheDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, aggregatesCacheFile)
}

func leaderboardAggregatesCachePath() string {
	dir := catalog.CacheDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, leaderboardAggregatesCacheFile)
}

func loadAggregatesCacheFile(path string) ([]AggregateEntry, bool) {
	if path == "" {
		return nil, false
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	var entries []AggregateEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, false
	}
	return entries, true
}

// LoadCachedAggregates reads the local offline cache of community aggregates.
func LoadCachedAggregates() []AggregateEntry {
	entries, _ := loadAggregatesCacheFile(aggregatesCachePath())
	return entries
}

// LoadCachedPublicBenchmarksAggregates reads the local offline cache of non-SVG
// public leaderboard aggregates without colliding with FetchAggregates' cache file.
func LoadCachedPublicBenchmarksAggregates() []AggregateEntry {
	if entries, ok := loadAggregatesCacheFile(leaderboardAggregatesCachePath()); ok {
		return entries
	}
	legacy := LoadCachedAggregates()
	if len(legacy) == 0 {
		return nil
	}
	filtered := make([]AggregateEntry, 0, len(legacy))
	for _, entry := range legacy {
		if entry.Suite != SVGSuite {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

// FetchAggregates fetches public_community_aggregates from Supabase and updates the local cache.
func FetchAggregates(ctx context.Context, client *http.Client) ([]AggregateEntry, error) {
	endpoint := SupabaseURL() + "/rest/v1/public_community_aggregates?select=*&order=sample_count.desc&limit=500"
	status, raw, err := httpJSON(ctx, client, http.MethodGet, endpoint, map[string]string{
		"apikey":        SupabasePublishableKey(),
		"Authorization": "Bearer " + SupabasePublishableKey(),
		"Accept":        "application/json",
	}, nil)
	if err != nil || status != http.StatusOK {
		return nil, fmt.Errorf("fetch_community_aggregates_failed: status=%d err=%v", status, err)
	}
	var entries []AggregateEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, err
	}
	if path := aggregatesCachePath(); path != "" {
		_ = writeBytesAtomic(path, raw)
	}
	return entries, nil
}

func writeBytesAtomic(dest string, data []byte) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(dest)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return nil
}

// AggregatesForArtifact selects thinking-on results for one artifact, prioritizing matching hardware class.
func AggregatesForArtifact(entries []AggregateEntry, artifactID, preferredHWClass string) []AggregateEntry {
	var matched []AggregateEntry
	for _, e := range entries {
		if e.ArtifactID == artifactID && e.ReasoningMode == catalog.RecommendationReasoningMode {
			matched = append(matched, e)
		}
	}
	hwNorm := NormalizeHardwareClass(preferredHWClass)
	sort.SliceStable(matched, func(i, j int) bool {
		iSame := hwNorm != "unknown" && matched[i].HardwareClass == hwNorm
		jSame := hwNorm != "unknown" && matched[j].HardwareClass == hwNorm
		if iSame != jSame {
			return iSame
		}
		return matched[i].SampleCount > matched[j].SampleCount
	})
	return matched
}

// ErrInvalidSubmissionResponse means the server reported success without a usable receipt.
var ErrInvalidSubmissionResponse = errors.New("invalid_submission_response")

// SubmitPayload posts a community-submission.v1 payload to inferyard-submit, auto-refreshing once on 401.
func SubmitPayload(ctx context.Context, payload SubmissionPayload, client *http.Client) (SubmitResult, error) {
	return SubmitPayloadForUser(ctx, "", payload, client)
}

// SubmitPayloadForUser submits only when shared credentials still match expectedUserID (if non-empty).
func SubmitPayloadForUser(ctx context.Context, expectedUserID string, payload SubmissionPayload, client *http.Client) (SubmitResult, error) {
	status, raw, err := postWithRefreshRetry(ctx, expectedUserID, studioUserAgent, payload, client)
	if err != nil {
		return SubmitResult{}, err
	}
	var out SubmitResult
	decodeErr := json.Unmarshal(raw, &out)
	out.WorkspaceURL = WebsiteURL() + "/me"
	if status < 200 || status >= 300 {
		errMsg := out.Error
		if errMsg == "" {
			errMsg = fmt.Sprintf("http_%d", status)
		}
		return out, fmt.Errorf("submit_failed (%d): %s", status, errMsg)
	}
	if (status != http.StatusOK && status != http.StatusCreated) || decodeErr != nil ||
		(out.Outcome != "created" && out.Outcome != "duplicate") || out.Error != "" {
		return SubmitResult{}, ErrInvalidSubmissionResponse
	}
	return out, nil
}

// SubmitRunDir validates, projects, and optionally uploads a sealed run directory using CLI semantics.
func SubmitRunDir(ctx context.Context, runDir string, opts ProjectOptions, dryRun bool, client *http.Client) (CLISubmitResult, error) {
	payload, err := ProjectRunDir(runDir, opts)
	if err != nil {
		return CLISubmitResult{}, err
	}
	if dryRun {
		return CLISubmitResult{
			Status:     "previewed",
			Submission: payload,
		}, nil
	}
	status, raw, err := postWithRefreshRetry(ctx, "", cliUserAgent, payload, client)
	if err != nil {
		return CLISubmitResult{}, err
	}
	extra := map[string]any{}
	unmarshalErr := json.Unmarshal(raw, &extra)
	var typed SubmitResult
	_ = json.Unmarshal(raw, &typed)
	if status != http.StatusOK && status != http.StatusCreated {
		errMsg := typed.Error
		if errMsg == "" && unmarshalErr != nil {
			if trimmed := strings.TrimSpace(string(raw)); trimmed != "" {
				errMsg = truncateRunes(trimmed, 200)
			}
		}
		if errMsg == "" {
			errMsg = fmt.Sprintf("http_%d", status)
		}
		return CLISubmitResult{}, fmt.Errorf("submit_failed (%d): %s", status, errMsg)
	}
	res := CLISubmitResult{
		Outcome:      typed.Outcome,
		Status:       typed.Status,
		Visibility:   typed.Visibility,
		WorkspaceURL: WebsiteURL() + "/me",
		Submission:   payload,
		Extra:        extra,
	}
	if _, hasID := extra["submission_id"]; hasID {
		id := typed.SubmissionID
		res.SubmissionID = &id
	}
	return res, nil
}

func postWithRefreshRetry(ctx context.Context, expectedUserID, userAgent string, payload SubmissionPayload, client *http.Client) (int, []byte, error) {
	token, err := loadAccessTokenForUser(expectedUserID)
	if err != nil {
		return 0, nil, err
	}
	status, raw, err := postSubmission(ctx, client, token, userAgent, payload)
	if err != nil {
		return 0, nil, err
	}
	if status == http.StatusUnauthorized {
		refreshed, rErr := RefreshToken(ctx, client)
		if rErr != nil {
			return 0, nil, rErr
		}
		if expectedUserID != "" && refreshed.UserID != expectedUserID {
			return 0, nil, fmt.Errorf("account_changed_reconfirm")
		}
		status, raw, err = postSubmission(ctx, client, refreshed.AccessToken, userAgent, payload)
		if err != nil {
			return 0, nil, err
		}
	}
	return status, raw, nil
}

func postSubmission(ctx context.Context, client *http.Client, token, userAgent string, payload SubmissionPayload) (int, []byte, error) {
	return httpJSON(ctx, client, http.MethodPost, SupabaseURL()+"/functions/v1/inferyard-submit", map[string]string{
		"Authorization": "Bearer " + token,
		"apikey":        SupabasePublishableKey(),
		"Content-Type":  "application/json",
		"User-Agent":    userAgent,
	}, payload)
}
