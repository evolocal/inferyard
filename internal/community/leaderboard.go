package community

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

const (
	legacyAggregateColumns = "artifact_id,hardware_class,engine,backend,suite,bundle_version,scorer_version,reasoning_mode,speed_metric,median_tps,p25_tps,p75_tps,median_pass_rate,sample_count,contributor_count,updated_at"
	aggregateColumns       = legacyAggregateColumns + ",median_peak_mem_bytes,median_peak_gpu_mem_bytes,median_latency_p50_ms"
	fullAggregateColumns   = aggregateColumns + ",median_category_pass_rates"

	reportMetricColumns       = "peak_gpu_mem_bytes,decode_tps,output_tps,latency_p50_ms,latency_p95_ms,context_size"
	legacySubmissionColumns   = "id,artifact_id,engine,backend,suite,bundle_version,scorer_version,reasoning_mode,speed_metric,speed_tps,passed,total,pass_rate,peak_mem_bytes,hardware_label,hardware_class,visibility,submitter_login,submitter_avatar_url,verified_at,created_at"
	submissionColumns         = legacySubmissionColumns + "," + reportMetricColumns
	fullSubmissionColumns     = submissionColumns + ",model_title,model_quantization,model_publisher"
	categorySubmissionColumns = fullSubmissionColumns + ",category_scores"

	legacySVGGalleryColumns = "submission_id,case_id,svg,artifact_id,engine,backend,bundle_version,reasoning_mode,speed_metric,speed_tps,hardware_label,hardware_class,submitter_login,submitter_avatar_url,verified_at"
	fullSVGGalleryColumns   = legacySVGGalleryColumns + ",model_title,model_quantization,model_publisher"
)

var (
	aggregateProjections        = []string{fullAggregateColumns, aggregateColumns, legacyAggregateColumns}
	publicSubmissionProjections = []string{categorySubmissionColumns, fullSubmissionColumns, submissionColumns, legacySubmissionColumns}
	svgGalleryProjections       = []string{fullSVGGalleryColumns, legacySVGGalleryColumns}
)

// PublicSubmission mirrors public_benchmark_submissions from Supabase.
type PublicSubmission struct {
	ID                 int64    `json:"id"`
	ArtifactID         string   `json:"artifact_id"`
	Engine             string   `json:"engine"`
	Backend            string   `json:"backend"`
	Suite              string   `json:"suite"`
	BundleVersion      string   `json:"bundle_version"`
	ScorerVersion      string   `json:"scorer_version"`
	ReasoningMode      string   `json:"reasoning_mode"`
	SpeedMetric        string   `json:"speed_metric"`
	SpeedTPS           *float64 `json:"speed_tps"`
	Passed             *int                     `json:"passed"`
	Total              *int                     `json:"total"`
	PassRate           *float64                 `json:"pass_rate"`
	CategoryScores     map[string]CategoryScore `json:"category_scores,omitempty"`
	PeakMemBytes       *int64                   `json:"peak_mem_bytes"`
	PeakGPUMemBytes    *int64   `json:"peak_gpu_mem_bytes"`
	DecodeTPS          *float64 `json:"decode_tps"`
	OutputTPS          *float64 `json:"output_tps"`
	LatencyP50Ms       *float64 `json:"latency_p50_ms"`
	LatencyP95Ms       *float64 `json:"latency_p95_ms"`
	ContextSize        *int64   `json:"context_size"`
	HardwareLabel      string   `json:"hardware_label"`
	HardwareClass      string   `json:"hardware_class"`
	Visibility         string   `json:"visibility"`
	SubmitterLogin     string   `json:"submitter_login"`
	SubmitterAvatarURL string   `json:"submitter_avatar_url"`
	VerifiedAt         string   `json:"verified_at"`
	CreatedAt          string   `json:"created_at"`
	ModelTitle         string   `json:"model_title"`
	ModelQuantization  string   `json:"model_quantization"`
	ModelPublisher     string   `json:"model_publisher"`
}

// PublicSVGEntry mirrors public_benchmark_svgs from Supabase.
type PublicSVGEntry struct {
	SubmissionID       int64    `json:"submission_id"`
	CaseID             string   `json:"case_id"`
	SVG                string   `json:"svg"`
	ArtifactID         string   `json:"artifact_id"`
	Engine             string   `json:"engine"`
	Backend            string   `json:"backend"`
	BundleVersion      string   `json:"bundle_version"`
	ReasoningMode      string   `json:"reasoning_mode"`
	SpeedMetric        string   `json:"speed_metric"`
	SpeedTPS           *float64 `json:"speed_tps"`
	HardwareLabel      string   `json:"hardware_label"`
	HardwareClass      string   `json:"hardware_class"`
	SubmitterLogin     string   `json:"submitter_login"`
	SubmitterAvatarURL string   `json:"submitter_avatar_url"`
	VerifiedAt         string   `json:"verified_at"`
	ModelTitle         string   `json:"model_title"`
	ModelQuantization  string   `json:"model_quantization"`
	ModelPublisher     string   `json:"model_publisher"`
}

// PublicBenchmarksResult holds public community aggregates and individual submissions.
type PublicBenchmarksResult struct {
	Aggregates      []AggregateEntry
	Submissions     []PublicSubmission
	AggregateTotal  int
	SubmissionTotal int
}

// PublicSVGPageResult holds one page of Pelican SVG gallery entries.
type PublicSVGPageResult struct {
	Rows     []PublicSVGEntry
	Total    int
	HasTotal bool
}

// PublicUserProfile mirrors public_user_profiles from Supabase.
type PublicUserProfile struct {
	GitHubLogin string `json:"github_login"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url"`
	Bio         string `json:"bio"`
	CreatedAt   string `json:"created_at"`
}

type pagedResult[T any] struct {
	rows  []T
	total int
}

func unwrapStatusErr(err error) (int, []byte) {
	var se *postgRESTStatusError
	if errors.As(err, &se) {
		return se.status, se.raw
	}
	return 0, nil
}

// FetchPublicBenchmarks fetches non-SVG community aggregates and submissions concurrently.
func FetchPublicBenchmarks(ctx context.Context, client *http.Client) (PublicBenchmarksResult, error) {
	var (
		aggRes  pagedResult[AggregateEntry]
		subRes  pagedResult[PublicSubmission]
		aggErr  error
		subErr  error
		wg      sync.WaitGroup
	)
	aggQuery := "suite=neq." + SVGSuite + "&order=sample_count.desc,artifact_id.asc,hardware_class.asc,engine.asc,backend.asc,suite.asc,bundle_version.asc,reasoning_mode.asc,speed_metric.asc"
	subQuery := "suite=neq." + SVGSuite + "&order=verified_at.desc,id.desc"

	wg.Add(2)
	go func() {
		defer wg.Done()
		aggRes, aggErr = withColumnFallbacks(aggregateProjections, func(cols string) (pagedResult[AggregateEntry], int, []byte, error) {
			rows, total, err := fetchPostgRESTPaged[AggregateEntry](ctx, client, "public_community_aggregates", cols, aggQuery)
			if err != nil {
				st, raw := unwrapStatusErr(err)
				return pagedResult[AggregateEntry]{}, st, raw, err
			}
			return pagedResult[AggregateEntry]{rows: rows, total: total}, http.StatusOK, nil, nil
		})
	}()
	go func() {
		defer wg.Done()
		subRes, subErr = withColumnFallbacks(publicSubmissionProjections, func(cols string) (pagedResult[PublicSubmission], int, []byte, error) {
			rows, total, err := fetchPostgRESTPaged[PublicSubmission](ctx, client, "public_benchmark_submissions", cols, subQuery)
			if err != nil {
				st, raw := unwrapStatusErr(err)
				return pagedResult[PublicSubmission]{}, st, raw, err
			}
			return pagedResult[PublicSubmission]{rows: rows, total: total}, http.StatusOK, nil, nil
		})
	}()
	wg.Wait()

	if aggErr != nil {
		return PublicBenchmarksResult{}, aggErr
	}
	if subErr != nil {
		return PublicBenchmarksResult{}, subErr
	}
	if len(aggRes.rows) > 0 {
		if raw, err := json.Marshal(aggRes.rows); err == nil {
			if p := leaderboardAggregatesCachePath(); p != "" {
				_ = writeBytesAtomic(p, raw)
			}
		}
	}
	return PublicBenchmarksResult{
		Aggregates:      aggRes.rows,
		Submissions:     subRes.rows,
		AggregateTotal:  aggRes.total,
		SubmissionTotal: subRes.total,
	}, nil
}

// FetchPublicBenchmarkSVGs fetches a slice [from, to] of approved Pelican SVG entries.
func FetchPublicBenchmarkSVGs(ctx context.Context, from, to int, client *http.Client) (PublicSVGPageResult, error) {
	if from < 0 {
		from = 0
	}
	if to < from {
		to = from
	}
	query := "order=verified_at.desc,submission_id.desc,case_id.asc"
	return withColumnFallbacks(svgGalleryProjections, func(cols string) (PublicSVGPageResult, int, []byte, error) {
		headers := publicPostgRESTHeaders()
		headers["Range-Unit"] = "items"
		headers["Range"] = fmt.Sprintf("%d-%d", from, to)
		if from == 0 {
			headers["Prefer"] = "count=exact"
		}
		endpoint := buildPostgRESTURL("public_benchmark_svgs", cols, query)
		status, raw, respHeaders, err := httpJSONWithHeaders(ctx, client, http.MethodGet, endpoint, headers, nil)
		if err != nil {
			return PublicSVGPageResult{}, 0, nil, err
		}
		if status != http.StatusOK && status != http.StatusPartialContent {
			return PublicSVGPageResult{}, status, raw, parsePostgRESTError(status, raw)
		}
		var rows []PublicSVGEntry
		if err := json.Unmarshal(raw, &rows); err != nil {
			return PublicSVGPageResult{}, status, raw, err
		}
		total, hasTotal := parseContentRangeTotal(respHeaders.Get("Content-Range"))
		return PublicSVGPageResult{Rows: rows, Total: total, HasTotal: hasTotal}, status, raw, nil
	})
}

// FetchPublicUserProfile fetches one public user profile by GitHub login.
func FetchPublicUserProfile(ctx context.Context, login string, client *http.Client) (*PublicUserProfile, error) {
	trimmed := strings.TrimSpace(login)
	if trimmed == "" {
		return nil, nil
	}
	cols := "github_login,display_name,avatar_url,bio,created_at"
	query := "github_login=eq." + url.QueryEscape(trimmed) + "&limit=1"
	endpoint := buildPostgRESTURL("public_user_profiles", cols, query)
	status, raw, _, err := httpJSONWithHeaders(ctx, client, http.MethodGet, endpoint, publicPostgRESTHeaders(), nil)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, parsePostgRESTError(status, raw)
	}
	var rows []PublicUserProfile
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	return &rows[0], nil
}

// FetchPublicUserSubmissions fetches up to 200 public approved non-SVG submissions for a GitHub login.
func FetchPublicUserSubmissions(ctx context.Context, login string, client *http.Client) ([]PublicSubmission, error) {
	trimmed := strings.TrimSpace(login)
	if trimmed == "" {
		return nil, nil
	}
	query := "suite=neq." + SVGSuite + "&visibility=eq.public&submitter_login=eq." + url.QueryEscape(trimmed) + "&order=created_at.desc,id.desc&limit=200"
	return withColumnFallbacks(publicSubmissionProjections, func(cols string) ([]PublicSubmission, int, []byte, error) {
		endpoint := buildPostgRESTURL("public_benchmark_submissions", cols, query)
		status, raw, _, err := httpJSONWithHeaders(ctx, client, http.MethodGet, endpoint, publicPostgRESTHeaders(), nil)
		if err != nil {
			return nil, 0, nil, err
		}
		if status != http.StatusOK {
			return nil, status, raw, parsePostgRESTError(status, raw)
		}
		var rows []PublicSubmission
		if err := json.Unmarshal(raw, &rows); err != nil {
			return nil, status, raw, err
		}
		return rows, status, raw, nil
	})
}
