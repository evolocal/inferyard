package community

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"image/jpeg"
	"image/png"
	"io"
	"maps"
	"math"
	"mime/multipart"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"inferyard/internal/agentbench"
	"inferyard/internal/catalog"
	"inferyard/internal/redaction"
)

const (
	DefaultSupabaseURL             = "https://qyztxpuzteyninwldgps.supabase.co"
	DefaultSupabasePublishableKey  = "sb_publishable_MejSflK2ir3KutLfGXVn1g_JW5yUgsy"
	DefaultWebsiteURL              = "https://evolocal.ai"
	studioUserAgent                = "InferYard-Studio/1"
	cliUserAgent                   = "InferYard-CLI/1"
	SubmissionSchemaVersion        = "community-submission.v1"
	SVGSuite                       = "zh-svg-pelican"
	AgentInteractionSuite          = agentbench.SuiteID
	aggregatesCacheFile            = "community-aggregates.json"
	leaderboardAggregatesCacheFile = "community-leaderboard-aggregates.json"
	publicBenchmarksEdgePath       = "/functions/v1/public-benchmarks"
	publicAggregateOrderQuery      = "suite=neq." + SVGSuite + "&order=sample_count.desc,artifact_id.asc,hardware_class.asc,engine.asc,backend.asc,suite.asc,bundle_version.asc,reasoning_mode.asc,speed_metric.asc,agent_id.asc,context_tier.asc,scorer_version.asc"
	publicSubmissionOrderQuery     = "suite=neq." + SVGSuite + "&order=verified_at.desc,id.desc"
	postgRESTPageSize              = 1000
	postgRESTMaxRows               = 5000
	postgRESTMaxBodyBytes          = 16 << 20
	MaxProfileDisplayRunes         = 80
	MaxProfileBioRunes             = 280

	aggBaseCols    = "artifact_id,hardware_class,engine,backend,suite,bundle_version,scorer_version,reasoning_mode,speed_metric,median_tps,p25_tps,p75_tps,median_pass_rate,sample_count,contributor_count,updated_at"
	aggMetricCols  = aggBaseCols + ",median_peak_mem_bytes,median_peak_gpu_mem_bytes,median_latency_p50_ms"
	reportMetCols  = "peak_gpu_mem_bytes,decode_tps,output_tps,latency_p50_ms,latency_p95_ms,context_size"
	coreSubCols    = "id,artifact_id,engine,backend,suite,bundle_version,scorer_version,reasoning_mode,speed_metric,speed_tps,passed,total,pass_rate,peak_mem_bytes,hardware_label,hardware_class"
	pubSubBaseCols = coreSubCols + ",visibility,submitter_login,submitter_avatar_url,verified_at,created_at"
	pubSubMetCols  = pubSubBaseCols + "," + reportMetCols
	pubSubFullCols = pubSubMetCols + ",model_title,model_quantization,model_publisher"
	svgBaseCols    = "submission_id,case_id,svg,artifact_id,engine,backend,bundle_version,reasoning_mode,speed_metric,speed_tps,hardware_label,hardware_class,submitter_login,submitter_avatar_url,verified_at"
	userProfCols   = "id,user_id,github_id,github_login,display_name,avatar_url,bio,trust_level,created_at,updated_at"
	mySubBaseCols  = coreSubCols + ",binding_confidence,visibility,note,note_updated_at,status,reject_reason,reviewed_at,created_at"
	mySubMetCols   = mySubBaseCols + "," + reportMetCols
	myFbBaseCols   = "id,schema_version,source,category,title,description,status,error_code,app_version,os_platform,hardware_label,hardware_class,diagnostics,admin_reply,admin_replied_at,admin_replied_by,github_issue_repo,github_issue_number,github_issue_url,created_at,updated_at"
)

var (
	ErrInvalidSubmissionResponse = errors.New("invalid_submission_response")
	ErrRecordNotFound            = errors.New("record_not_found")

	sharedHTTPTransport        = newCommunityHTTPTransport()
	defaultCommunityHTTPClient = &http.Client{Timeout: 20 * time.Second, Transport: sharedHTTPTransport}
	defaultStorageHTTPClient   = &http.Client{Timeout: 30 * time.Second, Transport: sharedHTTPTransport}
	defaultFeedbackHTTPClient  = &http.Client{Timeout: 60 * time.Second, Transport: sharedHTTPTransport}

	aggregateProjections        = []string{aggMetricCols + ",median_category_pass_rates,recommended_launch_config,agent_id,context_tier,median_agent_metrics", aggMetricCols + ",median_category_pass_rates,recommended_launch_config,agent_id,median_agent_metrics", aggMetricCols + ",median_category_pass_rates,recommended_launch_config", aggMetricCols + ",median_category_pass_rates", aggMetricCols, aggBaseCols}
	publicSubmissionProjections = []string{pubSubFullCols + ",category_scores,launch_config,agent_id,agent_metrics,hardware_spec", pubSubFullCols + ",category_scores,launch_config,agent_id,agent_metrics", pubSubFullCols + ",category_scores,launch_config", pubSubFullCols + ",category_scores", pubSubFullCols, pubSubMetCols, pubSubBaseCols}
	svgGalleryProjections       = []string{svgBaseCols + ",model_title,model_quantization,model_publisher", svgBaseCols}
	mySubmissionProjections     = []string{mySubMetCols + ",category_scores,launch_config,agent_id,agent_metrics", mySubMetCols + ",category_scores,launch_config", mySubMetCols + ",category_scores", mySubMetCols, mySubBaseCols}
	myFeedbackProjections       = []string{myFbBaseCols + ",attachments", myFbBaseCols}
)

type CategoryScore = catalog.CategoryScore

type Credentials struct {
	SchemaVersion int    `json:"schema_version"`
	SupabaseURL   string `json:"supabase_url,omitempty"`
	AccessToken   string `json:"access_token"`
	RefreshToken  string `json:"refresh_token"`
	UserID        string `json:"user_id"`
	GitHubLogin   string `json:"github_login"`
	AvatarURL     string `json:"avatar_url,omitempty"`
	UpdatedAt     string `json:"updated_at,omitempty"`
}

type AuthStatus struct {
	Authenticated bool   `json:"authenticated"`
	UserID        string `json:"user_id,omitempty"`
	GitHubLogin   string `json:"github_login,omitempty"`
	AvatarURL     string `json:"avatar_url,omitempty"`
	WorkspaceURL  string `json:"workspace_url"`
}

type CLIAuthStatusResult struct {
	Authenticated   bool   `json:"authenticated"`
	UserID          string `json:"user_id,omitempty"`
	GitHubLogin     string `json:"github_login,omitempty"`
	AvatarURL       string `json:"avatar_url,omitempty"`
	UpdatedAt       string `json:"updated_at,omitempty"`
	CredentialsPath string `json:"credentials_path"`
	WorkspaceURL    string `json:"workspace_url,omitempty"`
}

func (r CLIAuthStatusResult) MarshalJSON() ([]byte, error) {
	if !r.Authenticated {
		return json.Marshal(map[string]any{"authenticated": false, "credentials_path": r.CredentialsPath})
	}
	return json.Marshal(map[string]any{
		"authenticated": true, "user_id": r.UserID, "github_login": r.GitHubLogin, "avatar_url": r.AvatarURL,
		"updated_at": r.UpdatedAt, "credentials_path": r.CredentialsPath, "workspace_url": r.WorkspaceURL,
	})
}

type LogoutResult struct {
	Authenticated   bool   `json:"authenticated"`
	Removed         bool   `json:"removed"`
	CredentialsPath string `json:"credentials_path"`
}

type AggregateEntry struct {
	ArtifactID              string                            `json:"artifact_id"`
	HardwareClass           string                            `json:"hardware_class"`
	Engine                  string                            `json:"engine"`
	Backend                 string                            `json:"backend"`
	Suite                   string                            `json:"suite"`
	BundleVersion           string                            `json:"bundle_version"`
	ScorerVersion           string                            `json:"scorer_version"`
	ReasoningMode           string                            `json:"reasoning_mode"`
	SpeedMetric             string                            `json:"speed_metric"`
	MedianTPS               *float64                          `json:"median_tps"`
	P25TPS                  *float64                          `json:"p25_tps"`
	P75TPS                  *float64                          `json:"p75_tps"`
	MedianPassRate          *float64                          `json:"median_pass_rate"`
	SampleCount             int                               `json:"sample_count"`
	ContributorCount        int                               `json:"contributor_count"`
	UpdatedAt               string                            `json:"updated_at"`
	MedianPeakMemBytes      *int64                            `json:"median_peak_mem_bytes,omitempty"`
	MedianPeakGPUMemBytes   *int64                            `json:"median_peak_gpu_mem_bytes,omitempty"`
	MedianLatencyP50Ms      *float64                          `json:"median_latency_p50_ms,omitempty"`
	MedianCategoryPassRates map[string]float64                `json:"median_category_pass_rates,omitempty"`
	RecommendedLaunchConfig *LaunchConfig                     `json:"recommended_launch_config,omitempty"`
	AgentID                 string                            `json:"agent_id,omitempty"`
	ContextTier             int                               `json:"context_tier,omitempty"`
	MedianAgentMetrics      *agentbench.CommunityAgentMetrics `json:"median_agent_metrics,omitempty"`
}

type SubmissionPayload struct {
	SchemaVersion        string                            `json:"schema_version"`
	SourceManifestSHA256 string                            `json:"source_manifest_sha256"`
	ArtifactID           string                            `json:"artifact_id"`
	ModelSourceRef       string                            `json:"model_source_ref"`
	ModelTitle           string                            `json:"model_title,omitempty"`
	ModelQuantization    string                            `json:"model_quantization,omitempty"`
	ModelPublisher       string                            `json:"model_publisher,omitempty"`
	BindingConfidence    string                            `json:"binding_confidence"`
	Engine               string                            `json:"engine"`
	Backend              string                            `json:"backend"`
	Suite                string                            `json:"suite"`
	BundleVersion        string                            `json:"bundle_version"`
	ScorerVersion        string                            `json:"scorer_version"`
	ReasoningMode        string                            `json:"reasoning_mode"`
	SpeedMetric          string                            `json:"speed_metric"`
	SpeedTPS             *float64                          `json:"speed_tps"`
	Passed               *int                              `json:"passed"`
	Total                *int                              `json:"total"`
	PassRate             *float64                          `json:"pass_rate"`
	CategoryScores       map[string]CategoryScore          `json:"category_scores,omitempty"`
	PeakMemBytes         *int64                            `json:"peak_mem_bytes"`
	PeakGPUMemBytes      *int64                            `json:"peak_gpu_mem_bytes"`
	DecodeTPS            *float64                          `json:"decode_tps"`
	OutputTPS            *float64                          `json:"output_tps"`
	LatencyP50Ms         *float64                          `json:"latency_p50_ms"`
	LatencyP95Ms         *float64                          `json:"latency_p95_ms"`
	ContextSize          *int64                            `json:"context_size"`
	HardwareLabel        string                            `json:"hardware_label"`
	HardwareClass        string                            `json:"hardware_class"`
	HardwareSpec         *HardwareSpec                     `json:"hardware_spec,omitempty"`
	Visibility           string                            `json:"visibility"`
	Note                 string                            `json:"note"`
	SVGOutputs           []SubmissionSVG                   `json:"svg_outputs,omitempty"`
	LaunchConfig         *LaunchConfig                     `json:"launch_config,omitempty"`
	AgentID              *string                           `json:"agent_id,omitempty"`
	AgentMetrics         *agentbench.CommunityAgentMetrics `json:"agent_metrics,omitempty"`
	SecurityOverride     bool                              `json:"security_override,omitempty"`
}

type SubmitResult struct {
	Outcome      string `json:"outcome"`
	SubmissionID int64  `json:"submission_id"`
	Status       string `json:"status"`
	Visibility   string `json:"visibility"`
	WorkspaceURL string `json:"workspace_url"`
	Error        string `json:"error,omitempty"`
}

type CLISubmitResult struct {
	Outcome      string            `json:"outcome,omitempty"`
	SubmissionID *int64            `json:"submission_id,omitempty"`
	Status       string            `json:"status,omitempty"`
	Visibility   string            `json:"visibility,omitempty"`
	WorkspaceURL string            `json:"workspace_url,omitempty"`
	Submission   SubmissionPayload `json:"submission"`
	Extra        map[string]any    `json:"-"`
}

func (r CLISubmitResult) MarshalJSON() ([]byte, error) {
	out := make(map[string]any, len(r.Extra)+6)
	maps.Copy(out, r.Extra)
	for k, v := range map[string]string{"outcome": r.Outcome, "status": r.Status, "visibility": r.Visibility, "workspace_url": r.WorkspaceURL} {
		if v != "" {
			out[k] = v
		}
	}
	if r.SubmissionID != nil {
		out["submission_id"] = *r.SubmissionID
	}
	out["submission"] = r.Submission
	return json.Marshal(out)
}

type PublicSubmission struct {
	ID                 int64                             `json:"id"`
	ArtifactID         string                            `json:"artifact_id"`
	Engine             string                            `json:"engine"`
	Backend            string                            `json:"backend"`
	Suite              string                            `json:"suite"`
	BundleVersion      string                            `json:"bundle_version"`
	ScorerVersion      string                            `json:"scorer_version"`
	ReasoningMode      string                            `json:"reasoning_mode"`
	SpeedMetric        string                            `json:"speed_metric"`
	SpeedTPS           *float64                          `json:"speed_tps"`
	Passed             *int                              `json:"passed"`
	Total              *int                              `json:"total"`
	PassRate           *float64                          `json:"pass_rate"`
	CategoryScores     map[string]CategoryScore          `json:"category_scores,omitempty"`
	PeakMemBytes       *int64                            `json:"peak_mem_bytes"`
	PeakGPUMemBytes    *int64                            `json:"peak_gpu_mem_bytes"`
	DecodeTPS          *float64                          `json:"decode_tps"`
	OutputTPS          *float64                          `json:"output_tps"`
	LatencyP50Ms       *float64                          `json:"latency_p50_ms"`
	LatencyP95Ms       *float64                          `json:"latency_p95_ms"`
	ContextSize        *int64                            `json:"context_size"`
	HardwareLabel      string                            `json:"hardware_label"`
	HardwareClass      string                            `json:"hardware_class"`
	HardwareSpec       *HardwareSpec                     `json:"hardware_spec,omitempty"`
	Visibility         string                            `json:"visibility"`
	SubmitterLogin     string                            `json:"submitter_login"`
	SubmitterAvatarURL string                            `json:"submitter_avatar_url"`
	VerifiedAt         string                            `json:"verified_at"`
	CreatedAt          string                            `json:"created_at"`
	ModelTitle         string                            `json:"model_title"`
	ModelQuantization  string                            `json:"model_quantization"`
	ModelPublisher     string                            `json:"model_publisher"`
	LaunchConfig       *LaunchConfig                     `json:"launch_config,omitempty"`
	AgentID            *string                           `json:"agent_id,omitempty"`
	AgentMetrics       *agentbench.CommunityAgentMetrics `json:"agent_metrics,omitempty"`
}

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

type PublicBenchmarksResult struct {
	Aggregates                      []AggregateEntry
	Submissions                     []PublicSubmission
	AggregateTotal, SubmissionTotal int
}

type PublicSVGPageResult struct {
	Rows     []PublicSVGEntry
	Total    int
	HasTotal bool
}

type PublicUserProfile struct {
	GitHubLogin string `json:"github_login"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url"`
	Bio         string `json:"bio"`
	CreatedAt   string `json:"created_at"`
}

type SpaceRequestOptions struct {
	ExpectedUserID string
	Client         *http.Client
}

type UserProfile struct {
	ID          int64  `json:"id"`
	UserID      string `json:"user_id"`
	GitHubID    string `json:"github_id"`
	GitHubLogin string `json:"github_login"`
	DisplayName string `json:"display_name"`
	AvatarURL   string `json:"avatar_url"`
	Bio         string `json:"bio"`
	TrustLevel  string `json:"trust_level"`
	CreatedAt   string `json:"created_at"`
	UpdatedAt   string `json:"updated_at"`
}

type MySubmission struct {
	ID                int64                             `json:"id"`
	ArtifactID        string                            `json:"artifact_id"`
	Engine            string                            `json:"engine"`
	Backend           string                            `json:"backend"`
	Suite             string                            `json:"suite"`
	BundleVersion     string                            `json:"bundle_version"`
	ScorerVersion     string                            `json:"scorer_version"`
	ReasoningMode     string                            `json:"reasoning_mode"`
	SpeedMetric       string                            `json:"speed_metric"`
	SpeedTPS          *float64                          `json:"speed_tps"`
	Passed            *int                              `json:"passed"`
	Total             *int                              `json:"total"`
	PassRate          *float64                          `json:"pass_rate"`
	CategoryScores    map[string]CategoryScore          `json:"category_scores,omitempty"`
	PeakMemBytes      *int64                            `json:"peak_mem_bytes"`
	PeakGPUMemBytes   *int64                            `json:"peak_gpu_mem_bytes"`
	DecodeTPS         *float64                          `json:"decode_tps"`
	OutputTPS         *float64                          `json:"output_tps"`
	LatencyP50Ms      *float64                          `json:"latency_p50_ms"`
	LatencyP95Ms      *float64                          `json:"latency_p95_ms"`
	ContextSize       *int64                            `json:"context_size"`
	HardwareLabel     string                            `json:"hardware_label"`
	HardwareClass     string                            `json:"hardware_class"`
	BindingConfidence string                            `json:"binding_confidence"`
	Visibility        string                            `json:"visibility"`
	Note              string                            `json:"note"`
	NoteUpdatedAt     string                            `json:"note_updated_at"`
	Status            string                            `json:"status"`
	RejectReason      string                            `json:"reject_reason"`
	ReviewedAt        string                            `json:"reviewed_at"`
	CreatedAt         string                            `json:"created_at"`
	LaunchConfig      *LaunchConfig                     `json:"launch_config,omitempty"`
	AgentID           *string                           `json:"agent_id,omitempty"`
	AgentMetrics      *agentbench.CommunityAgentMetrics `json:"agent_metrics,omitempty"`
}

type MyFeedbackTicket struct {
	ID                int64                `json:"id"`
	SchemaVersion     string               `json:"schema_version"`
	Source            string               `json:"source"`
	Category          string               `json:"category"`
	Title             string               `json:"title"`
	Description       string               `json:"description"`
	Status            string               `json:"status"`
	ErrorCode         string               `json:"error_code"`
	AppVersion        string               `json:"app_version"`
	OSPlatform        string               `json:"os_platform"`
	HardwareLabel     string               `json:"hardware_label"`
	HardwareClass     string               `json:"hardware_class"`
	Diagnostics       json.RawMessage      `json:"diagnostics"`
	Attachments       []FeedbackAttachment `json:"attachments,omitempty"`
	AdminReply        string               `json:"admin_reply"`
	AdminRepliedAt    string               `json:"admin_replied_at"`
	AdminRepliedBy    string               `json:"admin_replied_by"`
	GitHubIssueRepo   string               `json:"github_issue_repo"`
	GitHubIssueNumber *int                 `json:"github_issue_number"`
	GitHubIssueURL    string               `json:"github_issue_url"`
	CreatedAt         string               `json:"created_at"`
	UpdatedAt         string               `json:"updated_at"`
}

func SupabaseURL() string {
	return strings.TrimRight(cmp.Or(strings.TrimSpace(os.Getenv("INFERYARD_SUPABASE_URL")), DefaultSupabaseURL), "/")
}
func SupabasePublishableKey() string {
	return cmp.Or(strings.TrimSpace(os.Getenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY")), DefaultSupabasePublishableKey)
}
func WebsiteURL() string {
	return strings.TrimRight(cmp.Or(strings.TrimSpace(os.Getenv("INFERYARD_COMMUNITY_WEBSITE_URL")), DefaultWebsiteURL), "/")
}
func BenchmarksWebURL() string { return WebsiteURL() + "/benchmarks" }
func PelicanWebURL() string    { return WebsiteURL() + "/benchmarks/pelican" }
func MySpaceWebURL() string    { return WebsiteURL() + "/me" }
func PublicUserWebURL(login string) string {
	return WebsiteURL() + "/u?login=" + url.QueryEscape(strings.TrimSpace(login))
}

func newCommunityHTTPTransport() *http.Transport {
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true}
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		tr = base.Clone()
	}
	tr.MaxIdleConns, tr.MaxIdleConnsPerHost, tr.IdleConnTimeout = 32, 16, 90*time.Second
	return tr
}

func resolveCommunityHTTPClient(client, fallback *http.Client) *http.Client {
	if client != nil {
		return client
	}
	return fallback
}

func supabaseHeaders(token, ua string, extra map[string]string) map[string]string {
	key := SupabasePublishableKey()
	h := map[string]string{"apikey": key, "Accept": "application/json", "User-Agent": cmp.Or(ua, studioUserAgent)}
	if token != "" {
		h["Authorization"] = "Bearer " + token
	} else if !isNewSupabaseAPIKey(key) && key != "" {
		h["Authorization"] = "Bearer " + key
	}
	maps.Copy(h, extra)
	return h
}

func doHTTP(ctx context.Context, client, fallback *http.Client, method, endpoint string, headers map[string]string, body io.Reader, maxBytes int64) (int, []byte, http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return 0, nil, nil, err
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := resolveCommunityHTTPClient(client, fallback).Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes))
	return resp.StatusCode, out, resp.Header, err
}

func httpJSONWithHeaders(ctx context.Context, client *http.Client, method, endpoint string, headers map[string]string, payload any) (int, []byte, http.Header, error) {
	var body io.Reader
	if payload != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return 0, nil, nil, err
		}
		body = bytes.NewReader(raw)
	}
	return doHTTP(ctx, client, defaultCommunityHTTPClient, method, endpoint, headers, body, postgRESTMaxBodyBytes)
}

func doAuthedWithRefresh(ctx context.Context, expectedUserID string, client *http.Client, fn func(token string) (int, []byte, http.Header, error)) (int, []byte, http.Header, error) {
	creds, err := loadCredentialsForUser(expectedUserID)
	if err != nil {
		return 0, nil, nil, err
	}
	status, raw, rh, err := fn(creds.AccessToken)
	if err != nil || status != http.StatusUnauthorized {
		return status, raw, rh, err
	}
	refreshed, rErr := RefreshToken(ctx, client)
	if rErr != nil {
		return 0, nil, nil, fmt.Errorf("%w: %v", ErrAuthExpired, rErr)
	}
	if expectedUserID != "" && refreshed.UserID != expectedUserID {
		return 0, nil, nil, ErrAccountChanged
	}
	return fn(refreshed.AccessToken)
}

func authedJSON(ctx context.Context, expectedUserID, method, endpoint, ua string, extra map[string]string, payload any, client *http.Client) (int, []byte, http.Header, error) {
	return doAuthedWithRefresh(ctx, expectedUserID, client, func(token string) (int, []byte, http.Header, error) {
		h := supabaseHeaders(token, ua, extra)
		if payload != nil {
			h["Content-Type"] = "application/json"
		}
		return httpJSONWithHeaders(ctx, client, method, endpoint, h, payload)
	})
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
	return cmp.Or(strings.Trim(truncateRunes(strings.Trim(b.String(), "-"), 120), "-"), "unknown")
}

func AuthCredentialsPath() string {
	if v := strings.TrimSpace(os.Getenv("INFERYARD_AUTH_PATH")); v != "" {
		return v
	}
	home, _ := os.UserHomeDir()
	envKey, subDir, appDir := "XDG_CONFIG_HOME", ".config", "inferyard"
	if runtime.GOOS == "windows" {
		envKey, subDir, appDir = "APPDATA", filepath.Join("AppData", "Roaming"), "InferYard"
	}
	base := strings.TrimSpace(os.Getenv(envKey))
	if base == "" && home != "" {
		base = filepath.Join(home, subDir)
	}
	return filepath.Join(base, appDir, "auth.json")
}

func readCredsUnlocked(path string) (*Credentials, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Credentials
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, err
	}
	if strings.TrimSpace(c.AccessToken) == "" {
		return nil, fmt.Errorf("empty_access_token")
	}
	if strings.TrimRight(strings.TrimSpace(c.SupabaseURL), "/") != SupabaseURL() {
		return nil, fmt.Errorf("credentials_project_mismatch")
	}
	return &c, nil
}

func writeFileAtomic(dest string, data []byte, dirPerm, filePerm os.FileMode) (err error) {
	dir := filepath.Dir(dest)
	if err = os.MkdirAll(dir, dirPerm); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(dest)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() {
		if err != nil {
			_ = os.Remove(tmpPath)
		}
	}()
	if filePerm != 0 {
		_ = tmp.Chmod(filePerm)
	}
	_, wErr := tmp.Write(data)
	if err = cmp.Or(wErr, tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmpPath, dest)
}

func writeCredsAtomic(path string, c Credentials) error {
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	return writeFileAtomic(path, append(data, '\n'), 0o700, 0o600)
}

func loadCredentialsForUser(expectedUserID string) (*Credentials, error) {
	path := AuthCredentialsPath()
	var creds *Credentials
	err := withCredentialsLock(path, func() error {
		cur, err := readCredsUnlocked(path)
		if err != nil {
			return ErrNotAuthenticated
		}
		if expectedUserID != "" && cur.UserID != expectedUserID {
			return ErrAccountChanged
		}
		creds = cur
		return nil
	})
	return creds, err
}

func CurrentStatus() AuthStatus {
	out := AuthStatus{WorkspaceURL: WebsiteURL() + "/me"}
	if c, err := loadCredentialsForUser(""); err == nil && c != nil {
		out.Authenticated, out.UserID, out.GitHubLogin, out.AvatarURL = true, c.UserID, c.GitHubLogin, c.AvatarURL
	}
	return out
}

func CLIAuthStatus() CLIAuthStatusResult {
	out := CLIAuthStatusResult{CredentialsPath: AuthCredentialsPath()}
	if c, err := loadCredentialsForUser(""); err == nil && c != nil {
		out.Authenticated, out.UserID, out.GitHubLogin, out.AvatarURL, out.UpdatedAt, out.WorkspaceURL =
			true, c.UserID, c.GitHubLogin, c.AvatarURL, c.UpdatedAt, WebsiteURL()+"/me"
	}
	return out
}

func Logout() error { _, err := LogoutWithResult(); return err }

func LogoutWithResult() (LogoutResult, error) {
	path := AuthCredentialsPath()
	res := LogoutResult{CredentialsPath: path}
	err := withCredentialsLock(path, func() error {
		if info, err := os.Stat(path); err != nil || info.IsDir() {
			if os.IsNotExist(err) || (err == nil && info.IsDir()) {
				return nil
			}
			return err
		}
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		res.Removed = true
		return nil
	})
	return res, err
}

func exchangeAuthToken(ctx context.Context, client *http.Client, grantType string, body map[string]string) (Credentials, error) {
	status, raw, _, err := httpJSONWithHeaders(ctx, client, http.MethodPost, SupabaseURL()+"/auth/v1/token?grant_type="+grantType,
		map[string]string{"apikey": SupabasePublishableKey(), "Content-Type": "application/json"}, body)
	if err != nil || status != http.StatusOK {
		return Credentials{}, fmt.Errorf("%s_failed: status=%d err=%v", grantType, status, err)
	}
	var tr struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	if json.Unmarshal(raw, &tr) != nil || tr.AccessToken == "" || tr.RefreshToken == "" {
		return Credentials{}, fmt.Errorf("invalid_token_response")
	}
	uStatus, uRaw, _, err := httpJSONWithHeaders(ctx, client, http.MethodGet, SupabaseURL()+"/auth/v1/user",
		map[string]string{"apikey": SupabasePublishableKey(), "Authorization": "Bearer " + tr.AccessToken}, nil)
	if err != nil || uStatus != http.StatusOK {
		return Credentials{}, fmt.Errorf("supabase_user_fetch_failed: status=%d err=%v", uStatus, err)
	}
	var doc struct {
		ID         string `json:"id"`
		Identities []struct {
			Provider     string         `json:"provider"`
			IdentityData map[string]any `json:"identity_data"`
		} `json:"identities"`
		UserMetadata map[string]any `json:"user_metadata"`
	}
	if json.Unmarshal(uRaw, &doc) != nil || doc.ID == "" {
		return Credentials{}, fmt.Errorf("invalid_supabase_user_payload")
	}
	pick := func(m map[string]any, keys ...string) string {
		for _, k := range keys {
			if s, _ := m[k].(string); strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
		return ""
	}
	login, avatar := pick(doc.UserMetadata, "user_name", "preferred_username"), pick(doc.UserMetadata, "avatar_url")
	for _, it := range doc.Identities {
		if it.Provider == "github" {
			if l := pick(it.IdentityData, "user_name", "preferred_username"); l != "" {
				login, avatar = l, pick(it.IdentityData, "avatar_url")
				break
			}
		}
	}
	return Credentials{
		SchemaVersion: 1, SupabaseURL: SupabaseURL(), AccessToken: tr.AccessToken, RefreshToken: tr.RefreshToken,
		UserID: doc.ID, GitHubLogin: login, AvatarURL: avatar, UpdatedAt: time.Now().UTC().Format(time.RFC3339Nano),
	}, nil
}

func RefreshToken(ctx context.Context, client *http.Client) (*Credentials, error) {
	path := AuthCredentialsPath()
	var updated *Credentials
	err := withCredentialsLock(path, func() error {
		cur, err := readCredsUnlocked(path)
		if err != nil || cur.RefreshToken == "" {
			return ErrNotAuthenticated
		}
		next, err := exchangeAuthToken(ctx, client, "refresh_token", map[string]string{"refresh_token": cur.RefreshToken})
		if err == nil {
			err = writeCredsAtomic(path, next)
		}
		if err == nil {
			updated = &next
		}
		return err
	})
	return updated, err
}

type PendingGitHubLogin struct {
	AuthURL, verifier string
	srv               *http.Server
	codeCh            chan string
	errCh             chan error
}

func StartGitHubLogin() (*PendingGitHubLogin, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	verifier := base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(verifier))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	redirectURI := fmt.Sprintf("http://127.0.0.1:%d/auth/callback", ln.Addr().(*net.TCPAddr).Port)
	authURL := fmt.Sprintf("%s/auth/v1/authorize?provider=github&redirect_to=%s&code_challenge=%s&code_challenge_method=s256",
		SupabaseURL(), url.QueryEscape(redirectURI), url.QueryEscape(base64.RawURLEncoding.EncodeToString(sum[:])))
	codeCh, errCh := make(chan string, 1), make(chan error, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/auth/callback" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		lang, q := r.Header.Get("Accept-Language"), r.URL.Query()
		fail := func(detail string, e error) {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(renderOAuthCallbackPage(lang, false, "", detail)))
			select {
			case errCh <- e:
			default:
			}
		}
		if e := q.Get("error"); e != "" {
			desc := q.Get("error_description")
			fail(strings.TrimSpace(e+" "+desc), fmt.Errorf("oauth_callback_error: %s %s", e, desc))
		} else if code := q.Get("code"); code == "" {
			fail("missing_oauth_code", fmt.Errorf("missing_oauth_code"))
		} else {
			_, _ = w.Write([]byte(renderOAuthCallbackPage(lang, true, WebsiteURL()+"/me", "")))
			select {
			case codeCh <- code:
			default:
			}
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	return &PendingGitHubLogin{AuthURL: authURL, verifier: verifier, srv: srv, codeCh: codeCh, errCh: errCh}, nil
}

func (p *PendingGitHubLogin) Close() {
	if p != nil && p.srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = p.srv.Shutdown(ctx)
	}
}

func (p *PendingGitHubLogin) Wait(ctx context.Context, client *http.Client) (AuthStatus, error) {
	defer p.Close()
	var code string
	select {
	case code = <-p.codeCh:
	case err := <-p.errCh:
		return AuthStatus{}, err
	case <-ctx.Done():
		return AuthStatus{}, ctx.Err()
	}
	creds, err := exchangeAuthToken(ctx, client, "pkce", map[string]string{"auth_code": code, "code_verifier": p.verifier})
	if err != nil {
		return AuthStatus{}, err
	}
	path := AuthCredentialsPath()
	if err := withCredentialsLock(path, func() error { return writeCredsAtomic(path, creds) }); err != nil {
		return AuthStatus{}, err
	}
	return AuthStatus{Authenticated: true, UserID: creds.UserID, GitHubLogin: creds.GitHubLogin, AvatarURL: creds.AvatarURL, WorkspaceURL: WebsiteURL() + "/me"}, nil
}

func LoginWithGitHub(ctx context.Context, openBrowser func(string) error, client *http.Client) (AuthStatus, error) {
	pending, err := StartGitHubLogin()
	if err != nil {
		return AuthStatus{}, err
	}
	if openBrowser != nil {
		if err := openBrowser(pending.AuthURL); err != nil {
			pending.Close()
			return AuthStatus{}, err
		}
	}
	return pending.Wait(ctx, client)
}

func validateBrowserURL(targetURL string) (string, error) {
	trimmed := strings.TrimSpace(targetURL)
	if strings.IndexFunc(trimmed, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return "", fmt.Errorf("invalid_browser_url")
	}
	if parsed, err := url.Parse(trimmed); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", fmt.Errorf("invalid_browser_url")
	}
	return trimmed, nil
}

func buildBrowserCommands(goos, targetURL string) []*exec.Cmd {
	switch goos {
	case "darwin":
		return []*exec.Cmd{exec.Command("open", targetURL)}
	case "windows":
		psCmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", "Start-Process -FilePath $env:INFERYARD_OPEN_URL")
		psCmd.Env = append(os.Environ(), "INFERYARD_OPEN_URL="+targetURL)
		return []*exec.Cmd{exec.Command("rundll32", "url.dll,FileProtocolHandler", targetURL), psCmd}
	default:
		return []*exec.Cmd{exec.Command("xdg-open", targetURL)}
	}
}

func OpenBrowser(targetURL string) error {
	trimmed, err := validateBrowserURL(targetURL)
	if err != nil {
		return err
	}
	var lastErr error
	for _, cmd := range buildBrowserCommands(runtime.GOOS, trimmed) {
		if lastErr = cmd.Start(); lastErr == nil {
			return nil
		}
	}
	return lastErr
}

func buildPostgRESTURL(resource, columns, querySuffix string) string {
	u := SupabaseURL() + "/rest/v1/" + strings.TrimPrefix(resource, "/") + "?select=" + url.QueryEscape(strings.ReplaceAll(columns, " ", ""))
	if querySuffix != "" {
		u += "&" + strings.TrimPrefix(querySuffix, "&")
	}
	return u
}

type postgRESTStatusError struct {
	status int
	raw    []byte
}

func (e *postgRESTStatusError) Error() string { return parsePostgRESTError(e.status, e.raw).Error() }

func parsePostgRESTError(status int, raw []byte) error {
	var body struct{ Message, Error, Code string }
	if json.Unmarshal(raw, &body) == nil {
		if msg := cmp.Or(strings.TrimSpace(body.Message), strings.TrimSpace(body.Error)); msg != "" {
			if body.Code != "" {
				return fmt.Errorf("postgrest_error (%d %s): %s", status, body.Code, msg)
			}
			return fmt.Errorf("postgrest_error (%d): %s", status, msg)
		}
	}
	if trimmed := strings.TrimSpace(string(raw)); trimmed != "" {
		return fmt.Errorf("postgrest_error (%d): %s", status, truncateRunes(trimmed, 180))
	}
	return fmt.Errorf("postgrest_error (%d)", status)
}

func withColumnFallbacks[T any](projections []string, run func(columns string) (T, error)) (T, error) {
	var zero T
	for i, cols := range projections {
		res, err := run(cols)
		if err == nil {
			return res, nil
		}
		var se *postgRESTStatusError
		if i < len(projections)-1 && errors.As(err, &se) && se.status == http.StatusBadRequest && (strings.Contains(strings.ToLower(string(se.raw)), "42703") || strings.Contains(strings.ToLower(string(se.raw)), "does not exist")) {
			continue
		}
		return zero, err
	}
	return zero, fmt.Errorf("no_column_projections")
}

func fetchPostgRESTRows[T any](ctx context.Context, client *http.Client, expectedUserID string, authed bool, resource, cols, query string, from, to int) ([]T, int, bool, bool, error) {
	endpoint := buildPostgRESTURL(resource, cols, query)
	var extra map[string]string
	if to >= 0 {
		extra = map[string]string{"Range-Unit": "items", "Range": fmt.Sprintf("%d-%d", from, to)}
		if from == 0 {
			extra["Prefer"] = "count=exact"
		}
	}
	var (
		status int
		raw    []byte
		rh     http.Header
		err    error
	)
	if authed {
		status, raw, rh, err = authedJSON(ctx, expectedUserID, http.MethodGet, endpoint, "", extra, nil, client)
	} else {
		status, raw, rh, err = httpJSONWithHeaders(ctx, client, http.MethodGet, endpoint, supabaseHeaders("", "", extra), nil)
	}
	if err != nil {
		return nil, 0, false, false, err
	}
	if status != http.StatusOK && (to < 0 || status != http.StatusPartialContent) {
		return nil, 0, false, false, &postgRESTStatusError{status, raw}
	}
	var rows []T
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, 0, false, false, err
	}
	partial := status == http.StatusPartialContent
	if hdr := rh.Get("Content-Range"); to >= 0 && strings.Contains(hdr, "/") {
		rangePart, totalPart, _ := strings.Cut(hdr, "/")
		if len(rows) > 0 && from > 0 {
			rp := strings.TrimSpace(rangePart)
			if _, after, hasUnit := strings.Cut(rp, " "); hasUnit {
				rp = strings.TrimSpace(after)
			}
			if startStr, _, hasDash := strings.Cut(rp, "-"); hasDash {
				if start, err := strconv.Atoi(strings.TrimSpace(startStr)); err == nil && start != from {
					return nil, 0, false, false, fmt.Errorf("postgrest_range_mismatch: requested offset %d, got Content-Range %q", from, hdr)
				}
			}
		}
		if n, err := strconv.Atoi(strings.TrimSpace(totalPart)); err == nil && n >= 0 {
			return rows, n, true, partial, nil
		}
	}
	return rows, 0, false, partial, nil
}

func fetchPostgRESTPaged[T any](ctx context.Context, client *http.Client, resource, query string, projections []string) ([]T, int, error) {
	type res struct {
		rows  []T
		total int
	}
	got, err := withColumnFallbacks(projections, func(cols string) (res, error) {
		var all []T
		total := -1
		effectiveQuery := projectionOrderQuery(query, cols)
		for from := 0; from < postgRESTMaxRows; {
			to := min(from+postgRESTPageSize-1, postgRESTMaxRows-1)
			want := to - from + 1
			page, n, hasTotal, partial, err := fetchPostgRESTRows[T](ctx, client, "", false, resource, cols, effectiveQuery, from, to)
			if err != nil {
				return res{}, err
			}
			if hasTotal && total < 0 {
				total = n
			}
			if len(page) == 0 {
				if total >= 0 && len(all) < total && len(all) < postgRESTMaxRows {
					return res{}, fmt.Errorf("postgrest_incomplete_pagination: got %d of %d rows", len(all), min(total, postgRESTMaxRows))
				}
				break
			}
			all = append(all, page...)
			from += len(page)
			if len(all) >= postgRESTMaxRows || (total >= 0 && len(all) >= total) {
				break
			}
			if total < 0 && !partial && len(page) < want {
				break
			}
		}
		if total < 0 {
			total = len(all)
		}
		return res{all, total}, nil
	})
	return got.rows, got.total, err
}

func fetchListWithFallback[T any](ctx context.Context, expectedUserID string, authed bool, resource, query string, projections []string, client *http.Client) ([]T, error) {
	return withColumnFallbacks(projections, func(cols string) ([]T, error) {
		rows, _, _, _, err := fetchPostgRESTRows[T](ctx, client, expectedUserID, authed, resource, cols, query, 0, -1)
		return rows, err
	})
}

func firstRow[T any](rows []T, err error) (*T, error) {
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

func readAggCache(name string) ([]AggregateEntry, bool) {
	if dir := catalog.CacheDir(); dir != "" {
		if raw, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
			var entries []AggregateEntry
			return entries, json.Unmarshal(raw, &entries) == nil
		}
	}
	return nil, false
}

func writeAggCache(name string, raw []byte) {
	if dir := catalog.CacheDir(); dir != "" {
		_ = writeFileAtomic(filepath.Join(dir, name), raw, 0o755, 0)
	}
}

func LoadCachedAggregates() []AggregateEntry { e, _ := readAggCache(aggregatesCacheFile); return e }

func LoadCachedPublicBenchmarksAggregates() []AggregateEntry {
	if entries, ok := readAggCache(leaderboardAggregatesCacheFile); ok {
		return entries
	}
	var out []AggregateEntry
	for _, e := range LoadCachedAggregates() {
		if e.Suite != SVGSuite {
			out = append(out, e)
		}
	}
	return out
}

func FetchAggregates(ctx context.Context, client *http.Client) ([]AggregateEntry, error) {
	status, raw, _, err := httpJSONWithHeaders(ctx, client, http.MethodGet, SupabaseURL()+"/rest/v1/public_community_aggregates?select=*&order=sample_count.desc&limit=500", supabaseHeaders("", "", nil), nil)
	if err != nil || status != http.StatusOK {
		return nil, fmt.Errorf("fetch_community_aggregates_failed: status=%d err=%v", status, err)
	}
	var entries []AggregateEntry
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, err
	}
	writeAggCache(aggregatesCacheFile, raw)
	return entries, nil
}

func AggregatesForArtifact(entries []AggregateEntry, artifactID, preferredHWClass string) []AggregateEntry {
	var matched []AggregateEntry
	for _, e := range entries {
		if e.ArtifactID == artifactID && e.ReasoningMode == catalog.RecommendationReasoningMode {
			matched = append(matched, e)
		}
	}
	hwNorm := NormalizeHardwareClass(preferredHWClass)
	rank := func(hw string) int {
		if hwNorm != "unknown" && hw == hwNorm {
			return 0
		}
		return 1
	}
	slices.SortStableFunc(matched, func(a, b AggregateEntry) int {
		return cmp.Or(cmp.Compare(rank(a.HardwareClass), rank(b.HardwareClass)), cmp.Compare(b.SampleCount, a.SampleCount))
	})
	return matched
}

func SubmitPayload(ctx context.Context, payload SubmissionPayload, client *http.Client) (SubmitResult, error) {
	return SubmitPayloadForUser(ctx, "", payload, client)
}

func SubmitPayloadForUser(ctx context.Context, expectedUserID string, payload SubmissionPayload, client *http.Client) (SubmitResult, error) {
	if err := validateSubmissionSecurity(payload, ""); err != nil {
		return SubmitResult{}, err
	}
	if err := validateSubmissionPayload(payload); err != nil {
		return SubmitResult{}, err
	}
	status, raw, _, err := authedJSON(ctx, expectedUserID, http.MethodPost, SupabaseURL()+"/functions/v1/inferyard-submit", studioUserAgent, nil, payload, client)
	if err != nil {
		return SubmitResult{}, err
	}
	var out SubmitResult
	decodeErr := json.Unmarshal(raw, &out)
	out.WorkspaceURL = WebsiteURL() + "/me"
	if status < 200 || status >= 300 {
		return out, fmt.Errorf("submit_failed (%d): %s", status, cmp.Or(out.Error, fmt.Sprintf("http_%d", status)))
	}
	if (status != http.StatusOK && status != http.StatusCreated) || decodeErr != nil || (out.Outcome != "created" && out.Outcome != "duplicate") || out.Error != "" {
		return SubmitResult{}, ErrInvalidSubmissionResponse
	}
	return out, nil
}

func SubmitRunDir(ctx context.Context, runDir string, opts ProjectOptions, dryRun bool, client *http.Client) (CLISubmitResult, error) {
	payload, err := ProjectRunDir(runDir, opts)
	if err == nil {
		err = cmp.Or(validateSubmissionSecurity(payload, runDir), validateSubmissionPayload(payload))
	}
	if err != nil || dryRun {
		return CLISubmitResult{Status: "previewed", Submission: payload}, err
	}
	status, raw, _, err := authedJSON(ctx, "", http.MethodPost, SupabaseURL()+"/functions/v1/inferyard-submit", cliUserAgent, nil, payload, client)
	if err != nil {
		return CLISubmitResult{}, err
	}
	return parseSubmitResponseResult(status, raw, payload)
}

func FetchPublicBenchmarks(ctx context.Context, client *http.Client) (PublicBenchmarksResult, error) {
	res, fallback, err := fetchPublicBenchmarksFromEdge(ctx, client, SupabaseURL()+publicBenchmarksEdgePath)
	if err != nil {
		return PublicBenchmarksResult{}, err
	}
	if fallback {
		if res, err = fetchPublicBenchmarksPostgREST(ctx, client); err != nil {
			return PublicBenchmarksResult{}, err
		}
	}
	if raw, err := json.Marshal(res.Aggregates); len(res.Aggregates) > 0 && err == nil {
		writeAggCache(leaderboardAggregatesCacheFile, raw)
	}
	return res, nil
}

func FetchPublicBenchmarkSVGs(ctx context.Context, from, to int, client *http.Client) (PublicSVGPageResult, error) {
	from, to = max(from, 0), max(to, max(from, 0))
	return withColumnFallbacks(svgGalleryProjections, func(cols string) (PublicSVGPageResult, error) {
		rows, total, hasTotal, _, err := fetchPostgRESTRows[PublicSVGEntry](ctx, client, "", false, "public_benchmark_svgs", cols, "order=verified_at.desc,submission_id.desc,case_id.asc", from, to)
		return PublicSVGPageResult{Rows: rows, Total: total, HasTotal: hasTotal}, err
	})
}

func FetchPublicUserProfile(ctx context.Context, login string, client *http.Client) (*PublicUserProfile, error) {
	if trimmed := strings.TrimSpace(login); trimmed != "" {
		return firstRow(fetchListWithFallback[PublicUserProfile](ctx, "", false, "public_user_profiles", "github_login=eq."+url.QueryEscape(trimmed)+"&limit=1", []string{"github_login,display_name,avatar_url,bio,created_at"}, client))
	}
	return nil, nil
}

func FetchPublicUserSubmissions(ctx context.Context, login string, client *http.Client) ([]PublicSubmission, error) {
	if trimmed := strings.TrimSpace(login); trimmed != "" {
		return fetchListWithFallback[PublicSubmission](ctx, "", false, "public_benchmark_submissions",
			"suite=neq."+SVGSuite+"&visibility=eq.public&submitter_login=eq."+url.QueryEscape(trimmed)+"&order=created_at.desc,id.desc&limit=200", publicSubmissionProjections, client)
	}
	return nil, nil
}

func EnsureAndFetchMyProfile(ctx context.Context, expectedUserID string, client *http.Client) (*UserProfile, error) {
	status, raw, _, err := authedJSON(ctx, expectedUserID, http.MethodPost, SupabaseURL()+"/rest/v1/rpc/ensure_my_profile", "", nil, map[string]any{}, client)
	if err != nil {
		return nil, err
	}
	if status >= 200 && status < 300 {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
			var profile UserProfile
			if err := json.Unmarshal(trimmed, &profile); err == nil {
				if profile.UserID != "" {
					return &profile, nil
				}
			} else if trimmed[0] == '[' {
				var rows []UserProfile
				if arrErr := json.Unmarshal(trimmed, &rows); arrErr != nil {
					return nil, fmt.Errorf("ensure_my_profile_invalid_response: %w", arrErr)
				}
				if len(rows) > 0 && rows[0].UserID != "" {
					return &rows[0], nil
				}
			} else {
				return nil, fmt.Errorf("ensure_my_profile_invalid_response: %w", err)
			}
		}
	} else if status != http.StatusNotFound {
		return nil, &postgRESTStatusError{status, raw}
	}
	return firstRow(fetchListWithFallback[UserProfile](ctx, expectedUserID, true, "user_profiles", "limit=1", []string{userProfCols}, client))
}

func patchMyRow[T any](ctx context.Context, expectedUserID, resource, cols, filter string, payload any, client *http.Client) (*T, error) {
	status, raw, _, err := authedJSON(ctx, expectedUserID, http.MethodPatch, buildPostgRESTURL(resource, cols, filter), "", map[string]string{"Prefer": "return=representation"}, payload, client)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, &postgRESTStatusError{status, raw}
	}
	var rows []T
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrRecordNotFound
	}
	return &rows[0], nil
}

func UpdateMyProfile(ctx context.Context, expectedUserID, displayName, bio string, client *http.Client) (*UserProfile, error) {
	creds, err := loadCredentialsForUser(expectedUserID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(creds.UserID) == "" {
		return nil, ErrNotAuthenticated
	}
	return patchMyRow[UserProfile](ctx, creds.UserID, "user_profiles", userProfCols, "user_id=eq."+url.QueryEscape(creds.UserID), map[string]string{
		"display_name": truncateRunes(strings.TrimSpace(displayName), MaxProfileDisplayRunes),
		"bio":          truncateRunes(strings.TrimSpace(bio), MaxProfileBioRunes),
	}, client)
}

func FetchMySubmissions(ctx context.Context, expectedUserID string, client *http.Client) ([]MySubmission, error) {
	return fetchListWithFallback[MySubmission](ctx, expectedUserID, true, "benchmark_submissions", "order=created_at.desc,id.desc&limit=200", mySubmissionProjections, client)
}

func UpdateMySubmission(ctx context.Context, expectedUserID string, id int64, visibility, note string, client *http.Client) (*MySubmission, error) {
	vis, trimmed := strings.TrimSpace(visibility), strings.TrimSpace(note)
	if vis != "public" && vis != "anonymous" {
		return nil, fmt.Errorf("invalid_visibility: %s", vis)
	}
	if NoteUnits(trimmed) > MaxNoteUnits {
		return nil, fmt.Errorf("note_too_long")
	}
	return patchMyRow[MySubmission](ctx, expectedUserID, "benchmark_submissions", "id,visibility,note,note_updated_at,status", fmt.Sprintf("id=eq.%d", id), map[string]string{"visibility": vis, "note": trimmed}, client)
}

func callIDRPC(ctx context.Context, expectedUserID, rpcName string, id int64, expectBool bool, client *http.Client) error {
	status, raw, _, err := authedJSON(ctx, expectedUserID, http.MethodPost, SupabaseURL()+"/rest/v1/rpc/"+rpcName, "", nil, map[string]int64{"p_id": id}, client)
	if err != nil {
		return err
	}
	if status < 200 || status >= 300 {
		return parsePostgRESTError(status, raw)
	}
	if expectBool {
		var deleted bool
		if err := json.Unmarshal(raw, &deleted); err != nil {
			return err
		}
		if !deleted {
			return ErrRecordNotFound
		}
	}
	return nil
}

func WithdrawMySubmission(ctx context.Context, expectedUserID string, id int64, client *http.Client) error {
	return callIDRPC(ctx, expectedUserID, "withdraw_submission", id, false, client)
}
func DeleteMyWithdrawnSubmission(ctx context.Context, expectedUserID string, id int64, client *http.Client) error {
	return callIDRPC(ctx, expectedUserID, "delete_withdrawn_submission", id, true, client)
}
func FetchMyFeedbackTickets(ctx context.Context, expectedUserID string, client *http.Client) ([]MyFeedbackTicket, error) {
	return fetchListWithFallback[MyFeedbackTicket](ctx, expectedUserID, true, "feedback_tickets", "order=created_at.desc,id.desc&limit=200", myFeedbackProjections, client)
}
func CloseMyFeedbackTicket(ctx context.Context, expectedUserID string, id int64, client *http.Client) error {
	return callIDRPC(ctx, expectedUserID, "close_my_feedback_ticket", id, false, client)
}

func DeleteMyFeedbackTicket(ctx context.Context, expectedUserID string, id int64, client *http.Client) error {
	if id <= 0 {
		return ErrFeedbackTicketNotFound
	}
	status, raw, _, err := authedJSON(ctx, expectedUserID, http.MethodDelete, fmt.Sprintf("%s/functions/v1/inferyard-feedback?id=%d", SupabaseURL(), id), "", nil, nil, client)
	if err != nil {
		return err
	}
	var body struct{ Outcome, Error string }
	decodeErr := json.Unmarshal(raw, &body)
	if status == http.StatusNoContent || (status == http.StatusOK && decodeErr == nil && body.Outcome == "deleted" && body.Error == "") {
		return nil
	}
	if status == http.StatusOK {
		return ErrInvalidFeedbackResponse
	}
	errMsg := feedbackErrorMessage(status, raw, body.Error, decodeErr)
	switch status {
	case http.StatusNotFound:
		return ErrFeedbackTicketNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: %s", feedbackHTTPStatusMap[status], errMsg)
	default:
		return fmt.Errorf("feedback_delete_failed (%d): %s", status, errMsg)
	}
}

func FetchMyFeedbackAttachment(ctx context.Context, storagePath string, opts SpaceRequestOptions) ([]byte, string, error) {
	escapedPath, err := escapeFeedbackStoragePath(storagePath)
	if err != nil {
		return nil, "", err
	}
	endpoint := fmt.Sprintf("%s/storage/v1/object/authenticated/%s/%s", SupabaseURL(), FeedbackAttachmentsBucket, escapedPath)
	status, raw, rh, err := doAuthedWithRefresh(ctx, opts.ExpectedUserID, opts.Client, func(token string) (int, []byte, http.Header, error) {
		return doHTTP(ctx, opts.Client, defaultStorageHTTPClient, http.MethodGet, endpoint, supabaseHeaders(token, "", nil), nil, maxFeedbackAttachmentDownloadBytes+1)
	})
	if err != nil {
		return nil, "", err
	}
	switch status {
	case http.StatusOK:
		if len(raw) > maxFeedbackAttachmentDownloadBytes {
			return nil, "", ErrScreenshotTooLarge
		}
		if detected, _, ok := DetectFeedbackImageFormat(raw); ok {
			return raw, detected, nil
		}
		return raw, strings.TrimSpace(rh.Get("Content-Type")), nil
	case http.StatusNotFound:
		return nil, "", ErrRecordNotFound
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, "", fmt.Errorf("%w: http_%d", feedbackHTTPStatusMap[status], status)
	default:
		return nil, "", fmt.Errorf("feedback_attachment_fetch_failed (%d)", status)
	}
}

const (
	FeedbackSchemaVersion              = "feedback-ticket.v1"
	FeedbackDiagnosticsSchemaVersion   = "feedback-diagnostics.v1"
	FeedbackSourceStudio               = "studio"
	FeedbackSourceCLI                  = "cli"
	FeedbackCategoryBug                = "bug"
	FeedbackCategoryFeature            = "feature"
	FeedbackCategoryModelRequest       = "model_request"
	FeedbackCategoryOther              = "other"
	MaxFeedbackBodyBytes               = 64 * 1024
	maxFeedbackDiagnosticsBytes        = 40 * 1024
	MaxFeedbackTitleRunes              = 140
	MaxFeedbackDescriptionRunes        = 4000
	MaxFeedbackLogTailRunes            = 12000
	MaxFeedbackErrorCodeRunes          = 120
	MaxFeedbackAppVersionRunes         = 64
	MaxFeedbackOSPlatformRunes         = 64
	MaxFeedbackHardwareLabelRunes      = 160
	MaxFeedbackHardwareClassRunes      = 120
	maxFeedbackDetailDepth             = 6
	maxFeedbackDetailKeys              = 64
	maxFeedbackDetailItems             = 64
	maxFeedbackDetailString            = 2000
	FeedbackAttachmentsBucket          = "feedback-attachments"
	MaxFeedbackAttachments             = 3
	MaxFeedbackAttachmentBytes         = 5 * 1024 * 1024
	MaxFeedbackMultipartBytes          = 16 * 1024 * 1024
	MaxFeedbackAttachmentFilenameRunes = 120
	maxFeedbackAttachmentDownloadBytes = MaxFeedbackAttachmentBytes + 1024*1024
)

var (
	ErrNotAuthenticated           = errors.New("not_authenticated")
	ErrAuthExpired                = errors.New("auth_expired")
	ErrAccountChanged             = errors.New("account_changed_reconfirm")
	ErrAccountBlocked             = errors.New("account_blocked")
	ErrRateLimited                = errors.New("rate_limit_exceeded")
	ErrPayloadTooLarge            = errors.New("payload_too_large")
	ErrInvalidFeedbackPayload     = errors.New("invalid_feedback_payload")
	ErrInvalidFeedbackResponse    = errors.New("invalid_feedback_response")
	ErrTooManyScreenshots         = errors.New("too_many_screenshots")
	ErrScreenshotTooLarge         = errors.New("screenshot_too_large")
	ErrInvalidScreenshot          = errors.New("invalid_screenshot_type")
	ErrScreenshotUploadFailed     = errors.New("screenshot_upload_failed")
	ErrScreenshotUploadIncomplete = errors.New("screenshot_upload_incomplete")
	ErrFeedbackTicketNotFound     = errors.New("feedback_ticket_not_found")

	pngMagicBytes               = []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
	multipartHeaderQuoteEscaper = strings.NewReplacer("\\", "\\\\", `"`, "\\\"")
	feedbackErrorCodeMap        = map[string]error{
		"invalid_or_expired_token": ErrAuthExpired, "github_identity_required": ErrAuthExpired, "unauthorized": ErrAuthExpired,
		"account_blocked": ErrAccountBlocked, "profile_unavailable": ErrAccountBlocked,
		"rate_limit_exceeded": ErrRateLimited, "payload_too_large": ErrPayloadTooLarge,
		"too_many_screenshots": ErrTooManyScreenshots, "screenshot_too_large": ErrScreenshotTooLarge,
		"invalid_screenshot_type": ErrInvalidScreenshot, "empty_screenshot": ErrInvalidScreenshot,
		"screenshot_upload_failed": ErrScreenshotUploadFailed, "screenshot_upload_incomplete": ErrScreenshotUploadIncomplete,
	}
	feedbackHTTPStatusMap = map[int]error{
		http.StatusUnauthorized: ErrAuthExpired, http.StatusForbidden: ErrAccountBlocked,
		http.StatusRequestEntityTooLarge: ErrPayloadTooLarge, http.StatusTooManyRequests: ErrRateLimited,
		http.StatusBadRequest: ErrInvalidFeedbackPayload, http.StatusUnprocessableEntity: ErrInvalidFeedbackPayload,
	}
)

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

type FeedbackSubmitResult struct {
	Outcome          string `json:"outcome"`
	TicketID         int64  `json:"ticket_id"`
	Status           string `json:"status"`
	WorkspaceURL     string `json:"workspace_url"`
	AttachmentsCount int    `json:"attachments_count,omitempty"`
	Error            string `json:"error,omitempty"`
}

type FeedbackDiagnosticsInput struct {
	Client, StudioVersion, CLIVersion, GitCommit, OS, Arch, OSVersion string
	HardwareLabel, HardwareClass, CPU                                 string
	MemoryGB                                                          int
	GPUs, Limitations, RecentEvents                                   []string
	ErrorCode, ErrorHeadline, LogTail                                 string
	ErrorDetails, Context                                             map[string]any
}

type SubmitFeedbackOptions struct {
	ExpectedUserID string
	Client         *http.Client
	Attachments    []FeedbackAttachmentUpload
}

type FeedbackHardwareSummary struct {
	OSVersion, CPU, HardwareLabel, HardwareClass string
	MemoryGB                                     int
	GPUs                                         []string
}

type FeedbackAttachment struct {
	Path        string `json:"path"`
	Filename    string `json:"filename"`
	ContentType string `json:"content_type"`
	SizeBytes   int64  `json:"size_bytes"`
	Width       *int   `json:"width,omitempty"`
	Height      *int   `json:"height,omitempty"`
}

type FeedbackAttachmentUpload struct {
	Filename, ContentType string
	Data                  []byte
	Width, Height         int
}

func IsValidFeedbackSource(s string) bool { return s == FeedbackSourceStudio || s == FeedbackSourceCLI }
func IsValidFeedbackCategory(c string) bool {
	return c == FeedbackCategoryBug || c == FeedbackCategoryFeature || c == FeedbackCategoryModelRequest || c == FeedbackCategoryOther
}

func ValidateFeedbackPayload(p *FeedbackPayload) error {
	if p == nil {
		return fmt.Errorf("%w: nil payload", ErrInvalidFeedbackPayload)
	}
	p.SchemaVersion = cmp.Or(strings.TrimSpace(p.SchemaVersion), FeedbackSchemaVersion)
	p.Source, p.Category, p.Title = strings.TrimSpace(p.Source), strings.TrimSpace(p.Category), sanitizeFeedbackSingleLine(p.Title)
	if p.SchemaVersion != FeedbackSchemaVersion || !IsValidFeedbackSource(p.Source) || !IsValidFeedbackCategory(p.Category) {
		return fmt.Errorf("%w: invalid header", ErrInvalidFeedbackPayload)
	}
	if n := utf8.RuneCountInString(p.Title); n == 0 || n > MaxFeedbackTitleRunes {
		return fmt.Errorf("%w: title must be 1..%d characters", ErrInvalidFeedbackPayload, MaxFeedbackTitleRunes)
	}
	if p.Description = sanitizeFeedbackMultiline(p.Description); utf8.RuneCountInString(p.Description) > MaxFeedbackDescriptionRunes {
		return fmt.Errorf("%w: description exceeds %d characters", ErrInvalidFeedbackPayload, MaxFeedbackDescriptionRunes)
	}
	for _, f := range []struct {
		v   *string
		n   string
		lim int
	}{
		{&p.ErrorCode, "error_code", MaxFeedbackErrorCodeRunes}, {&p.AppVersion, "app_version", MaxFeedbackAppVersionRunes},
		{&p.OSPlatform, "os_platform", MaxFeedbackOSPlatformRunes}, {&p.HardwareLabel, "hardware_label", MaxFeedbackHardwareLabelRunes},
		{&p.HardwareClass, "hardware_class", MaxFeedbackHardwareClassRunes},
	} {
		if *f.v = sanitizeFeedbackSingleLine(*f.v); utf8.RuneCountInString(*f.v) > f.lim {
			return fmt.Errorf("%w: %s exceeds %d characters", ErrInvalidFeedbackPayload, f.n, f.lim)
		}
	}
	if d := p.Diagnostics; d != nil {
		d.SchemaVersion, d.Client = cmp.Or(strings.TrimSpace(d.SchemaVersion), FeedbackDiagnosticsSchemaVersion), cmp.Or(strings.TrimSpace(d.Client), p.Source)
		if d.SchemaVersion != FeedbackDiagnosticsSchemaVersion || !IsValidFeedbackSource(d.Client) {
			return fmt.Errorf("%w: invalid diagnostics header", ErrInvalidFeedbackPayload)
		}
	}
	if raw, err := json.Marshal(p); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidFeedbackPayload, err)
	} else if len(raw) > MaxFeedbackBodyBytes {
		return fmt.Errorf("%w: %d bytes exceeds %d limit", ErrPayloadTooLarge, len(raw), MaxFeedbackBodyBytes)
	}
	return nil
}

func SubmitFeedback(ctx context.Context, payload FeedbackPayload, opts SubmitFeedbackOptions) (FeedbackSubmitResult, error) {
	if err := ValidateFeedbackPayload(&payload); err != nil {
		return FeedbackSubmitResult{}, err
	}
	attachments, err := ValidateFeedbackAttachments(opts.Attachments)
	if err != nil {
		return FeedbackSubmitResult{}, err
	}
	var multipartBody []byte
	var multipartCT string
	if len(attachments) > 0 {
		if multipartBody, multipartCT, err = buildFeedbackMultipartBody(payload, attachments); err != nil {
			return FeedbackSubmitResult{}, err
		}
	}
	ua := cliUserAgent
	if payload.Source == FeedbackSourceStudio {
		ua = studioUserAgent
	}
	endpoint := SupabaseURL() + "/functions/v1/inferyard-feedback"
	status, raw, _, err := doAuthedWithRefresh(ctx, opts.ExpectedUserID, opts.Client, func(token string) (int, []byte, http.Header, error) {
		if len(multipartBody) == 0 {
			return httpJSONWithHeaders(ctx, opts.Client, http.MethodPost, endpoint, supabaseHeaders(token, ua, map[string]string{"Content-Type": "application/json"}), payload)
		}
		return doHTTP(ctx, opts.Client, defaultFeedbackHTTPClient, http.MethodPost, endpoint, supabaseHeaders(token, ua, map[string]string{"Content-Type": multipartCT}), bytes.NewReader(multipartBody), 2<<20)
	})
	if err != nil {
		return FeedbackSubmitResult{}, err
	}
	var out FeedbackSubmitResult
	decodeErr := json.Unmarshal(raw, &out)
	if status < 200 || status >= 300 {
		return out, mapFeedbackHTTPError(status, feedbackErrorMessage(status, raw, out.Error, decodeErr))
	}
	if (status != http.StatusCreated && status != http.StatusOK) || decodeErr != nil || out.Outcome != "created" || out.TicketID <= 0 || out.Error != "" {
		return FeedbackSubmitResult{}, ErrInvalidFeedbackResponse
	}
	if strings.TrimSpace(out.WorkspaceURL) == "" {
		out.WorkspaceURL = fmt.Sprintf("%s/me#feedback-%d", WebsiteURL(), out.TicketID)
	}
	return out, nil
}

func mapFeedbackHTTPError(status int, errMsg string) error {
	if sentinel, ok := feedbackErrorCodeMap[errMsg]; ok {
		return fmt.Errorf("%w: %s", sentinel, errMsg)
	}
	if sentinel, ok := feedbackHTTPStatusMap[status]; ok {
		return fmt.Errorf("%w: %s", sentinel, errMsg)
	}
	return fmt.Errorf("feedback_submit_failed (%d): %s", status, errMsg)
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

func BuildFeedbackDiagnostics(in FeedbackDiagnosticsInput) *FeedbackDiagnostics {
	s := func(v string, n int) string { return redaction.SanitizeFeedbackText(v, n, true) }
	client := strings.TrimSpace(in.Client)
	if !IsValidFeedbackSource(client) {
		client = FeedbackSourceCLI
	}
	hwLabel, hwClass := s(in.HardwareLabel, MaxFeedbackHardwareLabelRunes), s(in.HardwareClass, MaxFeedbackHardwareClassRunes)
	if hwClass == "" && hwLabel != "" {
		hwClass = NormalizeHardwareClass(hwLabel)
	}
	diag := &FeedbackDiagnostics{
		SchemaVersion: FeedbackDiagnosticsSchemaVersion, Client: client,
		StudioVersion: s(in.StudioVersion, MaxFeedbackAppVersionRunes), CLIVersion: s(in.CLIVersion, MaxFeedbackAppVersionRunes),
		GitCommit: s(in.GitCommit, 64), OS: s(in.OS, 32), Arch: s(in.Arch, 32), OSVersion: s(in.OSVersion, 96),
		HardwareLabel: hwLabel, HardwareClass: hwClass, CPU: s(in.CPU, 160), MemoryGB: max(in.MemoryGB, 0),
		GPUs: sanitizeStringList(in.GPUs, 16, 160, true), ErrorCode: s(in.ErrorCode, MaxFeedbackErrorCodeRunes),
		ErrorHeadline: s(in.ErrorHeadline, 300), Limitations: sanitizeStringList(in.Limitations, 32, MaxFeedbackErrorCodeRunes, true),
		ErrorDetails: sanitizeFeedbackMap(in.ErrorDetails, 0), LogTail: redaction.SanitizeFeedbackText(in.LogTail, MaxFeedbackLogTailRunes, false),
		Context: sanitizeFeedbackMap(in.Context, 0), RecentEvents: sanitizeStringList(in.RecentEvents, 40, 220, false),
	}
	boundDiagnosticsBytes(diag, diag, maxFeedbackDiagnosticsBytes)
	return diag
}

func FitFeedbackPayload(p *FeedbackPayload) {
	if p != nil && p.Diagnostics != nil {
		boundDiagnosticsBytes(p, p.Diagnostics, MaxFeedbackBodyBytes)
	}
}

func ExtractFeedbackHardware(raw map[string]any) FeedbackHardwareSummary {
	if len(raw) == 0 {
		return FeedbackHardwareSummary{}
	}
	if nested, ok := raw["hardware"].(map[string]any); ok && len(nested) > 0 {
		raw = nested
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		return FeedbackHardwareSummary{}
	}
	var doc struct {
		OSVersion string          `json:"os_version"`
		CPUModel  string          `json:"cpu_model"`
		MemBytes  json.RawMessage `json:"memory_total_bytes"`
		GPU       struct {
			Devices []struct{ Name string } `json:"devices"`
		} `json:"gpu"`
	}
	if json.Unmarshal(encoded, &doc) != nil {
		return FeedbackHardwareSummary{}
	}
	osVer, cpu, memGB := strings.TrimSpace(doc.OSVersion), strings.TrimSpace(doc.CPUModel), 0
	if b, err := strconv.ParseFloat(strings.TrimSpace(strings.Trim(string(doc.MemBytes), `"`)), 64); err == nil && !math.IsNaN(b) && !math.IsInf(b, 0) && b > 0 {
		memGB = int(math.Round(b / float64(1<<30)))
	}
	var gpus, parts []string
	seen := map[string]bool{}
	for _, dev := range doc.GPU.Devices {
		if name := strings.TrimSpace(dev.Name); name != "" && !seen[strings.ToLower(name)] {
			seen[strings.ToLower(name)] = true
			gpus = append(gpus, name)
		}
	}
	if len(gpus) > 0 {
		parts = append(parts, gpus[0])
	}
	if cpu != "" && (len(parts) == 0 || (!strings.Contains(strings.ToLower(parts[0]), strings.ToLower(cpu)) && !strings.Contains(strings.ToLower(cpu), strings.ToLower(parts[0])))) {
		parts = append(parts, cpu)
	}
	if memGB > 0 {
		parts = append(parts, fmt.Sprintf("%dGB", memGB))
	}
	label, hwClass := truncateRunes(strings.Join(parts, " · "), MaxFeedbackHardwareLabelRunes), ""
	if label != "" {
		hwClass = NormalizeHardwareClass(label)
	}
	return FeedbackHardwareSummary{OSVersion: osVer, CPU: cpu, MemoryGB: memGB, GPUs: gpus, HardwareLabel: label, HardwareClass: hwClass}
}

func sanitizeStringList(items []string, maxItems, maxRunes int, dedup bool) []string {
	if len(items) == 0 || maxItems <= 0 {
		return nil
	}
	if !dedup && len(items) > maxItems {
		items = items[len(items)-maxItems:]
	}
	seen, out := map[string]bool{}, []string(nil)
	for _, raw := range items {
		if clean := redaction.SanitizeFeedbackText(raw, maxRunes, true); clean != "" && (!dedup || !seen[clean]) {
			seen[clean] = true
			out = append(out, clean)
			if dedup && len(out) >= maxItems {
				break
			}
		}
	}
	return out
}

func sanitizeFeedbackMap(in map[string]any, depth int) map[string]any {
	if len(in) == 0 || depth > maxFeedbackDetailDepth {
		return nil
	}
	out := make(map[string]any, min(len(in), maxFeedbackDetailKeys))
	for _, k := range slices.Sorted(maps.Keys(in)) {
		if k == "ui_error_scope" || len(out) >= maxFeedbackDetailKeys {
			continue
		}
		if ck := redaction.SanitizeFeedbackText(k, 120, true); ck != "" {
			if val, ok := sanitizeFeedbackValue(in[k], depth+1); ok {
				out[ck] = val
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func sanitizeFeedbackValue(v any, depth int) (any, bool) {
	if v == nil || depth > maxFeedbackDetailDepth {
		return nil, false
	}
	switch x := v.(type) {
	case string:
		return redaction.SanitizeFeedbackText(x, maxFeedbackDetailString, !strings.Contains(x, "\n")), true
	case bool, int, int32, int64, uint, uint32, uint64, json.Number:
		return x, true
	case float32:
		return x, !math.IsNaN(float64(x)) && !math.IsInf(float64(x), 0)
	case float64:
		return x, !math.IsNaN(x) && !math.IsInf(x, 0)
	case map[string]any:
		m := sanitizeFeedbackMap(x, depth)
		return m, len(m) > 0
	case map[string]string:
		conv := make(map[string]any, len(x))
		for k, val := range x {
			conv[k] = val
		}
		m := sanitizeFeedbackMap(conv, depth)
		return m, len(m) > 0
	case []string:
		out := make([]string, 0, min(len(x), maxFeedbackDetailItems))
		for _, item := range x[:min(len(x), maxFeedbackDetailItems)] {
			out = append(out, redaction.SanitizeFeedbackText(item, maxFeedbackDetailString, !strings.Contains(item, "\n")))
		}
		return out, len(out) > 0
	case []any:
		out := make([]any, 0, min(len(x), maxFeedbackDetailItems))
		for _, item := range x[:min(len(x), maxFeedbackDetailItems)] {
			if clean, ok := sanitizeFeedbackValue(item, depth+1); ok {
				out = append(out, clean)
			}
		}
		return out, len(out) > 0
	default:
		return redaction.SanitizeFeedbackText(fmt.Sprint(v), maxFeedbackDetailString, true), true
	}
}

func boundDiagnosticsBytes(root any, diag *FeedbackDiagnostics, maxBytes int) {
	if diag == nil || maxBytes <= 0 {
		return
	}
	sizeOf := func() int { b, _ := json.Marshal(root); return len(b) }
	for sz := sizeOf(); diag.LogTail != "" && sz > maxBytes; sz = sizeOf() {
		runes := []rune(diag.LogTail)
		diag.LogTail = string(runes[min(max(sz-maxBytes, len(runes)/4), len(runes)):])
	}
	for len(diag.RecentEvents) > 0 && sizeOf() > maxBytes {
		diag.RecentEvents = diag.RecentEvents[min(max(1, len(diag.RecentEvents)/4), len(diag.RecentEvents)):]
	}
	for len(diag.ErrorDetails) > 0 && sizeOf() > maxBytes {
		bestKey, bestSize := "", -1
		for k, v := range diag.ErrorDetails {
			b, _ := json.Marshal(v)
			if sz := len(k) + len(b); sz > bestSize || (sz == bestSize && k < bestKey) {
				bestKey, bestSize = k, sz
			}
		}
		delete(diag.ErrorDetails, bestKey)
	}
	if len(diag.ErrorDetails) == 0 {
		diag.ErrorDetails = nil
	}
	for _, clear := range []func(){
		func() { diag.LogTail = "" }, func() { diag.RecentEvents = nil }, func() { diag.ErrorDetails = nil },
		func() { diag.Context = nil }, func() { diag.Limitations = nil }, func() { diag.GPUs = nil }, func() { diag.ErrorHeadline = "" },
	} {
		if sizeOf() <= maxBytes {
			return
		}
		clear()
	}
}

func DetectFeedbackImageFormat(data []byte) (string, string, bool) {
	ct, ext, _, _, ok := detectFeedbackImageInfo(data)
	return ct, ext, ok
}

func detectFeedbackImageInfo(data []byte) (string, string, int, int, bool) {
	if len(data) >= 24 && bytes.Equal(data[:len(pngMagicBytes)], pngMagicBytes) {
		if cfg, err := png.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
			return "image/png", ".png", cfg.Width, cfg.Height, true
		}
	} else if len(data) >= 4 && data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		if cfg, err := jpeg.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
			return "image/jpeg", ".jpg", cfg.Width, cfg.Height, true
		}
	} else if len(data) >= 20 && string(data[0:4]) == "RIFF" && string(data[8:12]) == "WEBP" {
		switch string(data[12:16]) {
		case "VP8 ":
			if len(data) >= 30 && (data[20]&0x01) == 0 && data[23] == 0x9D && data[24] == 0x01 && data[25] == 0x2A {
				if w, h := int(binary.LittleEndian.Uint16(data[26:28])&0x3FFF), int(binary.LittleEndian.Uint16(data[28:30])&0x3FFF); w > 0 && h > 0 {
					return "image/webp", ".webp", w, h, true
				}
			}
		case "VP8L":
			if len(data) >= 25 && data[20] == 0x2F {
				bits := binary.LittleEndian.Uint32(data[21:25])
				return "image/webp", ".webp", int(bits&0x3FFF) + 1, int((bits>>14)&0x3FFF) + 1, true
			}
		case "VP8X":
			if len(data) >= 30 {
				w := int(uint32(data[24])|uint32(data[25])<<8|uint32(data[26])<<16) + 1
				h := int(uint32(data[27])|uint32(data[28])<<8|uint32(data[29])<<16) + 1
				return "image/webp", ".webp", w, h, true
			}
		}
	}
	return "", "", 0, 0, false
}

func SanitizeFeedbackAttachmentFilename(name, ext string, index int) string {
	cleanExt := strings.ToLower(strings.TrimSpace(ext))
	if cleanExt != "" && !strings.HasPrefix(cleanExt, ".") {
		cleanExt = "." + cleanExt
	}
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(name), "\\", "/"))
	if base == "." || base == ".." || base == "/" {
		base = ""
	}
	for _, s := range []string{".png", ".jpg", ".jpeg", ".webp", cleanExt} {
		if s != "" && len(base) >= len(s) && strings.EqualFold(base[len(base)-len(s):], s) {
			base = base[:len(base)-len(s)]
			break
		}
	}
	var b strings.Builder
	prevSep := false
	for _, r := range base {
		if r < 0x20 || r == 0x7F {
			continue
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) || r == '.' {
			b.WriteRune(r)
			prevSep = false
		} else if !prevSep {
			b.WriteByte(map[bool]byte{true: '-', false: '_'}[unicode.IsSpace(r) || r == '-'])
			prevSep = true
		}
	}
	fb := fmt.Sprintf("screenshot-%d", max(index, 0)+1)
	stem := cmp.Or(strings.Trim(b.String(), "._- "), fb)
	if maxStem := max(MaxFeedbackAttachmentFilenameRunes-utf8.RuneCountInString(cleanExt), 1); utf8.RuneCountInString(stem) > maxStem {
		stem = cmp.Or(strings.TrimRight(truncateRunes(stem, maxStem), "._- "), fb)
	}
	return stem + cleanExt
}

func ValidateFeedbackAttachment(filename string, data []byte) (FeedbackAttachmentUpload, error) {
	return validateFeedbackAttachmentAt(filename, data, 0)
}

func validateFeedbackAttachmentAt(filename string, data []byte, index int) (FeedbackAttachmentUpload, error) {
	switch {
	case len(data) == 0:
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: empty screenshot", ErrInvalidScreenshot)
	case len(data) > MaxFeedbackAttachmentBytes:
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: %d bytes exceeds %d limit", ErrScreenshotTooLarge, len(data), MaxFeedbackAttachmentBytes)
	}
	ct, ext, w, h, ok := detectFeedbackImageInfo(data)
	if !ok {
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: only PNG, JPEG, and WebP images are supported", ErrInvalidScreenshot)
	}
	return FeedbackAttachmentUpload{SanitizeFeedbackAttachmentFilename(filename, ext, index), ct, bytes.Clone(data), w, h}, nil
}

func ValidateFeedbackAttachments(attachments []FeedbackAttachmentUpload) ([]FeedbackAttachmentUpload, error) {
	if len(attachments) == 0 {
		return nil, nil
	}
	if len(attachments) > MaxFeedbackAttachments {
		return nil, fmt.Errorf("%w: %d exceeds %d limit", ErrTooManyScreenshots, len(attachments), MaxFeedbackAttachments)
	}
	out := make([]FeedbackAttachmentUpload, 0, len(attachments))
	for i, att := range attachments {
		clean, err := validateFeedbackAttachmentAt(att.Filename, att.Data, i)
		if err != nil {
			return nil, err
		}
		out = append(out, clean)
	}
	return out, nil
}

func LoadFeedbackAttachmentFile(filePath string) (FeedbackAttachmentUpload, error) {
	cleanPath := strings.TrimSpace(filePath)
	if cleanPath == "" {
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: empty screenshot path", ErrInvalidScreenshot)
	}
	f, err := os.Open(cleanPath)
	if err != nil {
		return FeedbackAttachmentUpload{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	switch {
	case err != nil:
		return FeedbackAttachmentUpload{}, err
	case info.IsDir():
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: path is a directory", ErrInvalidScreenshot)
	case info.Size() > MaxFeedbackAttachmentBytes:
		return FeedbackAttachmentUpload{}, fmt.Errorf("%w: %d bytes exceeds %d limit", ErrScreenshotTooLarge, info.Size(), MaxFeedbackAttachmentBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, MaxFeedbackAttachmentBytes+1))
	if err != nil {
		return FeedbackAttachmentUpload{}, err
	}
	return ValidateFeedbackAttachment(filepath.Base(cleanPath), data)
}

func buildFeedbackMultipartBody(payload FeedbackPayload, attachments []FeedbackAttachmentUpload) ([]byte, string, error) {
	payloadRaw, err := json.Marshal(payload)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %v", ErrInvalidFeedbackPayload, err)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	if err := mw.WriteField("payload", string(payloadRaw)); err != nil {
		return nil, "", err
	}
	for _, att := range attachments {
		h := textproto.MIMEHeader{
			"Content-Disposition": {fmt.Sprintf(`form-data; name="screenshots"; filename="%s"`, multipartHeaderQuoteEscaper.Replace(att.Filename))},
			"Content-Type":        {att.ContentType},
		}
		if part, err := mw.CreatePart(h); err != nil {
			return nil, "", err
		} else if _, err := part.Write(att.Data); err != nil {
			return nil, "", err
		}
	}
	if err := mw.Close(); err != nil {
		return nil, "", err
	}
	if buf.Len() > MaxFeedbackMultipartBytes {
		return nil, "", fmt.Errorf("%w: multipart payload %d bytes exceeds %d limit", ErrPayloadTooLarge, buf.Len(), MaxFeedbackMultipartBytes)
	}
	return buf.Bytes(), mw.FormDataContentType(), nil
}

func escapeFeedbackStoragePath(storagePath string) (string, error) {
	if storagePath == "" || strings.HasPrefix(storagePath, "/") || strings.HasSuffix(storagePath, "/") || strings.ContainsAny(storagePath, "\\\x00\r\n") {
		return "", fmt.Errorf("invalid_storage_path")
	}
	parts := strings.Split(storagePath, "/")
	for i, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("invalid_storage_path")
		}
		parts[i] = url.PathEscape(seg)
	}
	return strings.Join(parts, "/"), nil
}
