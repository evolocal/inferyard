package community

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"inferyard/internal/agentbench"
	"inferyard/internal/catalog"
)

const (
	DefaultSupabaseURL             = "https://qyztxpuzteyninwldgps.supabase.co"
	DefaultSupabasePublishableKey  = "sb_publishable_MejSflK2ir3KutLfGXVn1g_JW5yUgsy"
	DefaultWebsiteURL              = "https://evolocal.ai"
	studioUserAgent                = "InferYard-Studio/1"
	cliUserAgent                   = "InferYard-CLI/1"
	SubmissionSchemaVersion        = "community-submission.v1"
	SVGSuite                       = "zh-svg-pelican"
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
)

var (
	ErrNotAuthenticated          = errors.New("not_authenticated")
	ErrAuthExpired               = errors.New("auth_expired")
	ErrAccountChanged            = errors.New("account_changed_reconfirm")
	ErrAccountBlocked            = errors.New("account_blocked")
	ErrRateLimited               = errors.New("rate_limit_exceeded")
	ErrPayloadTooLarge           = errors.New("payload_too_large")
	ErrInvalidSubmissionResponse = errors.New("invalid_submission_response")
	ErrRecordNotFound            = errors.New("record_not_found")

	sharedHTTPTransport        = newCommunityHTTPTransport()
	defaultCommunityHTTPClient = &http.Client{Timeout: 20 * time.Second, Transport: sharedHTTPTransport}
	defaultStorageHTTPClient   = &http.Client{Timeout: 30 * time.Second, Transport: sharedHTTPTransport}

	aggregateProjections        = []string{aggMetricCols + ",median_category_pass_rates,recommended_launch_config,agent_id,context_tier,median_agent_metrics", aggMetricCols + ",median_category_pass_rates,recommended_launch_config,agent_id,median_agent_metrics", aggMetricCols + ",median_category_pass_rates,recommended_launch_config", aggMetricCols + ",median_category_pass_rates", aggMetricCols, aggBaseCols}
	publicSubmissionProjections = []string{pubSubFullCols + ",category_scores,launch_config,agent_id,agent_metrics,hardware_spec", pubSubFullCols + ",category_scores,launch_config,agent_id,agent_metrics", pubSubFullCols + ",category_scores,launch_config", pubSubFullCols + ",category_scores", pubSubFullCols, pubSubMetCols, pubSubBaseCols}
	svgGalleryProjections       = []string{svgBaseCols + ",model_title,model_quantization,model_publisher", svgBaseCols}
	mySubmissionProjections     = []string{mySubMetCols + ",category_scores,launch_config,agent_id,agent_metrics", mySubMetCols + ",category_scores,launch_config", mySubMetCols + ",category_scores", mySubMetCols, mySubBaseCols}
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

func SupabaseURL() string {
	return strings.TrimRight(cmp.Or(strings.TrimSpace(os.Getenv("INFERYARD_SUPABASE_URL")), DefaultSupabaseURL), "/")
}
func SupabasePublishableKey() string {
	return cmp.Or(strings.TrimSpace(os.Getenv("INFERYARD_SUPABASE_PUBLISHABLE_KEY")), DefaultSupabasePublishableKey)
}
func WebsiteURL() string {
	return strings.TrimRight(cmp.Or(strings.TrimSpace(os.Getenv("INFERYARD_COMMUNITY_WEBSITE_URL")), DefaultWebsiteURL), "/")
}
func PelicanWebURL() string { return WebsiteURL() + "/benchmarks/pelican" }
func MySpaceWebURL() string { return WebsiteURL() + "/me" }
func PublicUserWebURL(login string) string {
	return WebsiteURL() + "/u?login=" + url.QueryEscape(strings.TrimSpace(login))
}

func BenchmarksTrackWebURL(suite, hardwareClass string) string {
	base := WebsiteURL()
	s := strings.ToLower(strings.TrimSpace(suite))
	path := "/benchmarks"
	switch s {
	case "zh-core", "zh-core-v3":
		path = "/benchmarks/core"
	case "zh-vision", "zh-vision-v1":
		path = "/benchmarks/vision"
	case "zh-os-ops", "zh-os-ops-v1":
		path = "/benchmarks/os-ops"
	case "agent-interaction", "agent-interaction-v1", "agent-interaction-v2":
		path = "/benchmarks/agent"
	case "zh-svg-pelican", "zh-svg-pelican-v1":
		return base + "/benchmarks/pelican"
	}
	hw := NormalizeHardwareClass(hardwareClass)
	if hw != "" && hw != "all" && hw != "unknown" && hw != "unknown-hardware" {
		if path == "/benchmarks" {
			return base + "/benchmarks/hardware?hw=" + url.QueryEscape(hw)
		}
		return base + path + "?hw=" + url.QueryEscape(hw)
	}
	return base + path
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

func isNewSupabaseAPIKey(key string) bool {
	return strings.HasPrefix(key, "sb_publishable_") || strings.HasPrefix(key, "sb_secret_")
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

func doAuthedWithRefresh(ctx context.Context, expectedUserID string, client *http.Client, fn func(creds *Credentials) (int, []byte, http.Header, error)) (int, []byte, http.Header, error) {
	creds, err := loadCredentialsForUser(expectedUserID)
	if err != nil {
		return 0, nil, nil, err
	}
	status, raw, rh, err := fn(creds)
	if err != nil || status != http.StatusUnauthorized {
		return status, raw, rh, err
	}
	refreshed, rErr := RefreshToken(ctx, client)
	if rErr != nil {
		return 0, nil, nil, fmt.Errorf("%w: %v", ErrAuthExpired, rErr)
	}
	if wantUserID := cmp.Or(expectedUserID, creds.UserID); wantUserID != "" && refreshed.UserID != wantUserID {
		return 0, nil, nil, ErrAccountChanged
	}
	return fn(refreshed)
}

func authedJSON(ctx context.Context, expectedUserID, method, endpoint, ua string, extra map[string]string, payload any, client *http.Client) (int, []byte, http.Header, error) {
	return doAuthedWithRefresh(ctx, expectedUserID, client, func(creds *Credentials) (int, []byte, http.Header, error) {
		h := supabaseHeaders(creds.AccessToken, ua, extra)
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
		supabaseHeaders("", "", map[string]string{"Content-Type": "application/json"}), body)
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
		supabaseHeaders(tr.AccessToken, "", nil), nil)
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

const authAuthorizePath = "/auth/v1/authorize"

type PendingGitHubLogin struct {
	AuthURL      string
	CallbackPort int
	verifier     string
	srv          *http.Server
	codeCh       chan string
	errCh        chan error
}

func StartGitHubLogin() (*PendingGitHubLogin, error) {
	return StartGitHubLoginWithPort(0)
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

func projectionOrderQuery(query, cols string) string {
	if strings.Contains(query, ",context_tier.asc") && !strings.Contains(cols, "context_tier") {
		query = strings.ReplaceAll(query, ",context_tier.asc", "")
	}
	if strings.Contains(query, ",agent_id.asc") && !strings.Contains(cols, "agent_id") {
		query = strings.ReplaceAll(query, ",agent_id.asc", "")
	}
	return query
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

func postSubmissionPayload(ctx context.Context, expectedUserID, runDir, ua string, payload SubmissionPayload, projected bool, client *http.Client) (SubmitResult, map[string]any, bool, error) {
	if !projected {
		if err := cmp.Or(validateSubmissionSecurity(payload, runDir), validateSubmissionPayload(payload)); err != nil {
			return SubmitResult{}, nil, false, err
		}
	}
	status, raw, _, err := authedJSON(ctx, expectedUserID, http.MethodPost, SupabaseURL()+"/functions/v1/inferyard-submit", ua, nil, payload, client)
	if err != nil {
		return SubmitResult{}, nil, false, err
	}
	return parseSubmitResponse(status, raw)
}

func SubmitPayloadForUser(ctx context.Context, expectedUserID string, payload SubmissionPayload, client *http.Client) (SubmitResult, error) {
	res, _, _, err := postSubmissionPayload(ctx, expectedUserID, "", studioUserAgent, payload, false, client)
	return res, err
}

func SubmitRunDir(ctx context.Context, runDir string, opts ProjectOptions, dryRun bool, client *http.Client) (CLISubmitResult, error) {
	payload, err := ProjectRunDir(runDir, opts)
	if err == nil {
		err = validateProjectedSubmissionSecurity(payload, runDir)
	}
	if err != nil || dryRun {
		return CLISubmitResult{Status: "previewed", Submission: payload}, err
	}
	res, extra, hasID, err := postSubmissionPayload(ctx, "", runDir, cliUserAgent, payload, true, client)
	if err != nil {
		return CLISubmitResult{}, err
	}
	return newCLISubmitResult(res, payload, extra, hasID), nil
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
			if err := json.Unmarshal(trimmed, &profile); err != nil {
				return nil, fmt.Errorf("ensure_my_profile_invalid_response: %w", err)
			}
			if profile.UserID != "" {
				return &profile, nil
			}
		}
	} else if status != http.StatusNotFound {
		return nil, &postgRESTStatusError{status, raw}
	}
	return firstRow(fetchListWithFallback[UserProfile](ctx, expectedUserID, true, "user_profiles", "limit=1", []string{userProfCols}, client))
}

func patchMyRow[T any](ctx context.Context, expectedUserID, resource, cols string, filterFn func(*Credentials) (string, error), payload any, client *http.Client) (*T, error) {
	status, raw, _, err := doAuthedWithRefresh(ctx, expectedUserID, client, func(creds *Credentials) (int, []byte, http.Header, error) {
		filter, err := filterFn(creds)
		if err != nil {
			return 0, nil, nil, err
		}
		h := supabaseHeaders(creds.AccessToken, "", map[string]string{"Prefer": "return=representation", "Content-Type": "application/json"})
		return httpJSONWithHeaders(ctx, client, http.MethodPatch, buildPostgRESTURL(resource, cols, filter), h, payload)
	})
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
	return patchMyRow[UserProfile](ctx, expectedUserID, "user_profiles", userProfCols, func(creds *Credentials) (string, error) {
		if strings.TrimSpace(creds.UserID) == "" {
			return "", ErrNotAuthenticated
		}
		return "user_id=eq." + url.QueryEscape(creds.UserID), nil
	}, map[string]string{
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
	return patchMyRow[MySubmission](ctx, expectedUserID, "benchmark_submissions", "id,visibility,note,note_updated_at,status", func(*Credentials) (string, error) { return fmt.Sprintf("id=eq.%d", id), nil }, map[string]string{"visibility": vis, "note": trimmed}, client)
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
