package inferyard

import (
	"encoding/json"
	"errors"
	"regexp"
	"slices"
)

const (
	StudioReportKind          = "studio-report.v1"
	StudioReportSchemaVersion = 3
	StudioMaxSVGBytes         = 512 * 1024
)

type StudioReport struct {
	SchemaVersion int         `json:"schema_version"`
	Kind          string      `json:"kind"`
	Runs          []StudioRun `json:"runs" strict:"nonempty"`
}
type StudioRun struct {
	Source      StudioSource      `json:"source"`
	Model       string            `json:"model"`
	Threads     *int64            `json:"threads"`
	ContextSize *int64            `json:"context_size,omitempty" strict:"pos"`
	Diagnostic  bool              `json:"diagnostic"`
	Facets      StudioFacets      `json:"facets"`
	Profile     StudioProfile     `json:"profile"`
	Summary     StudioSummary     `json:"summary"`
	Dashboard   StudioDashboard   `json:"dashboard"`
	Requests    []StudioRequest   `json:"requests"`
	SVGOutputs  []StudioSVGOutput `json:"svg_outputs,omitempty" strict:"nonempty"`
}
type StudioSource struct {
	RunID string `json:"run_id"`
	Path  string `json:"path"`
}
type StudioFacets struct {
	BundleLabel string `json:"bundle_label"`
}
type StudioProfile struct {
	Title   *string       `json:"title"`
	Engine  StudioEngine  `json:"engine"`
	Machine StudioMachine `json:"machine"`
}
type StudioEngine struct {
	BinaryPath *string `json:"binary_path"`
	Adapter    string  `json:"adapter"`
	Backend    string  `json:"backend"`
	Family     *string `json:"family,omitempty"`
}
type StudioMachine struct {
	CPU              *string `json:"cpu"`
	LogicalCPUs      *int64  `json:"logical_cpus"`
	MemoryTotalBytes *int64  `json:"memory_total_bytes"`
}
type StudioCounts struct {
	Numerator   *int64 `json:"numerator" strict:"nonnull"`
	Denominator *int64 `json:"denominator" strict:"nonnull"`
	Excluded    *int64 `json:"excluded" strict:"nonnull"`
}
type StudioSummary struct {
	CompletionRate StudioCounts `json:"completion_rate"`
	StopReason     string       `json:"stop_reason"`
}
type StudioQuality struct {
	StudioCounts
	Complete bool    `json:"complete"`
	Reason   *string `json:"reason"`
}
type StudioCategory struct {
	ID    string       `json:"id"`
	Label string       `json:"label"`
	Rate  StudioCounts `json:"rate"`
}
type StudioLatency struct {
	SampleCount *int64   `json:"sample_count" strict:"nonnull"`
	Excluded    *int64   `json:"excluded" strict:"nonnull"`
	Min         *float64 `json:"min"`
	P50         *float64 `json:"p50"`
	P95         *float64 `json:"p95"`
	Max         *float64 `json:"max"`
}
type StudioThroughput struct {
	RequestsPerSecond           *float64 `json:"requests_per_second"`
	RequestsPerSecondReason     *string  `json:"requests_per_second_reason"`
	OutputTokensPerSecond       *float64 `json:"output_tokens_per_second"`
	OutputTokensPerSecondReason *string  `json:"output_tokens_per_second_reason"`
	GoodputPerSecond            *float64 `json:"goodput_per_second"`
	GoodputPerSecondReason      *string  `json:"goodput_per_second_reason"`
	DecodeTokensPerSecond       *float64 `json:"decode_tokens_per_second" strict:"opt"`
	DecodeTokensPerSecondReason *string  `json:"decode_tokens_per_second_reason" strict:"opt"`
}
type StudioOutputBlockIntervals struct {
	IntervalCount int64    `json:"interval_count"`
	RequestCount  int64    `json:"request_count"`
	Min           *float64 `json:"min"`
	P50           *float64 `json:"p50"`
	P95           *float64 `json:"p95"`
	P95Reason     *string  `json:"p95_reason"`
	Max           *float64 `json:"max"`
	Reason        *string  `json:"reason"`
}
type StudioDashboard struct {
	Quality                      StudioQuality               `json:"quality"`
	Categories                   []StudioCategory            `json:"categories"`
	Latency                      StudioLatency               `json:"latency"`
	SampledPeakRSSBytes          *float64                    `json:"sampled_peak_rss_bytes"`
	SampledPeakRSSReason         *string                     `json:"sampled_peak_rss_reason"`
	SampledMinimumAvailableBytes *float64                    `json:"sampled_minimum_available_bytes"`
	MinimumAvailableReason       *string                     `json:"minimum_available_reason"`
	SampledPeakGPUMemoryBytes    *float64                    `json:"sampled_peak_gpu_memory_bytes" strict:"opt"`
	SampledPeakGPUMemoryReason   *string                     `json:"sampled_peak_gpu_memory_reason" strict:"opt"`
	Throughput                   *StudioThroughput           `json:"throughput" strict:"opt,nonnull"`
	OutputBlockIntervals         *StudioOutputBlockIntervals `json:"output_block_intervals" strict:"opt,nonnull"`
}
type StudioRequest struct {
	CaseID          string   `json:"case_id"`
	CategoryLabel   string   `json:"category_label"`
	State           string   `json:"state"`
	Quality         *string  `json:"quality"`
	LatencyMS       *float64 `json:"latency_ms"`
	Prompt          *string  `json:"prompt,omitempty" strict:"nonnull,empty"`
	Response        *string  `json:"response,omitempty" strict:"empty"`
	ReferenceAnswer *string  `json:"reference_answer,omitempty" strict:"empty"`
}
type StudioSVGOutput struct {
	CaseID string  `json:"case_id"`
	Prompt string  `json:"prompt"`
	Status string  `json:"status"`
	SVG    *string `json:"svg"`
	Bytes  int64   `json:"bytes"`
}

var (
	studioIdentifier  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	studioBackends    = []string{"cpu", "cuda", "hip", "metal"}
	studioCategoryIDs = []string{"instruction", "extraction", "qa", "math", "classification", "structured", "os_windows", "os_linux", "os_macos"}
	studioStates      = []string{"completed", "failed", "cancelled", "invalid", "not_executed"}
	studioQualities   = []string{"pass", "fail", "unscorable", "not_applicable", "not_scored"}
	studioSVGStatuses = []string{"ok", "not_found", "malformed", "too_large"}
)

func ParseStudioReport(raw []byte) (StudioReport, error) {
	data, err := validateUniqueJSONObject(raw)
	if err != nil {
		return StudioReport{}, err
	}
	var report StudioReport
	if err := decodeStrictShape(data, &report); err != nil {
		return StudioReport{}, errors.New("invalid studio report")
	}
	var rawMeta struct {
		Runs []struct {
			Dashboard struct {
				Throughput map[string]json.RawMessage `json:"throughput"`
			} `json:"dashboard"`
		} `json:"runs"`
	}
	_ = json.Unmarshal(data, &rawMeta)
	if err := validateStudioReportSemantics(report, rawMeta.Runs); err != nil {
		return StudioReport{}, err
	}
	return report, nil
}

func validateStudioReportSemantics(report StudioReport, rawRuns []struct {
	Dashboard struct {
		Throughput map[string]json.RawMessage `json:"throughput"`
	} `json:"dashboard"`
}) error {
	if report.SchemaVersion != StudioReportSchemaVersion {
		return errors.New("unsupported studio report version")
	}
	if report.Kind != StudioReportKind {
		return errors.New("unsupported studio report kind")
	}
	if len(report.Runs) < 1 || len(report.Runs) > 100 {
		return errors.New("invalid studio report runs")
	}
	seen := make(map[string]bool, len(report.Runs))
	for i, run := range report.Runs {
		if !studioIdentifier.MatchString(run.Source.RunID) {
			return errors.New("invalid studio report run id")
		}
		if seen[run.Source.RunID] {
			return errors.New("duplicate studio report run")
		}
		seen[run.Source.RunID] = true
		var rawTP map[string]json.RawMessage
		if i < len(rawRuns) {
			rawTP = rawRuns[i].Dashboard.Throughput
		}
		if err := validateStudioRunSemantics(run, rawTP); err != nil {
			return err
		}
	}
	return nil
}

func validateStudioRunSemantics(run StudioRun, rawTP map[string]json.RawMessage) error {
	if !slices.Contains(studioBackends, run.Profile.Engine.Backend) {
		return errors.New("invalid studio report backend")
	}
	if *run.Summary.CompletionRate.Numerator > *run.Summary.CompletionRate.Denominator {
		return errors.New("studio report numerator exceeds denominator")
	}
	for _, req := range run.Requests {
		if !studioIdentifier.MatchString(req.CaseID) ||
			!slices.Contains(studioStates, req.State) ||
			(req.Quality != nil && !slices.Contains(studioQualities, *req.Quality)) {
			return errors.New("invalid studio report request")
		}
	}
	if err := validateStudioDashboardSemantics(run.Dashboard, len(run.Requests), rawTP); err != nil {
		return err
	}
	for _, item := range run.SVGOutputs {
		if !studioIdentifier.MatchString(item.CaseID) || !slices.Contains(studioSVGStatuses, item.Status) {
			return errors.New("invalid studio report svg output")
		}
		if (item.Status == "ok") != (item.SVG != nil) ||
			(item.Status == "ok" && (int64(len(*item.SVG)) != item.Bytes || item.Bytes > StudioMaxSVGBytes)) ||
			(item.Status == "not_found" && item.Bytes != 0) ||
			(item.Status == "too_large" && item.Bytes <= StudioMaxSVGBytes) {
			return errors.New("invalid studio report svg payload")
		}
	}
	return nil
}

func validateStudioDashboardSemantics(d StudioDashboard, requests int, rawTP map[string]json.RawMessage) error {
	if *d.Quality.Numerator > *d.Quality.Denominator {
		return errors.New("studio report numerator exceeds denominator")
	}
	if (d.Quality.Reason == nil) != d.Quality.Complete {
		return errors.New("studio report quality reason must appear exactly when incomplete")
	}
	if err := validateStudioCategories(d); err != nil {
		return err
	}
	if *d.Latency.SampleCount+*d.Latency.Excluded != int64(requests) {
		return errors.New("studio report latency must cover every request")
	}
	if err := validateQuantiles(*d.Latency.SampleCount, d.Latency.Min, d.Latency.P50, d.Latency.P95, d.Latency.Max, false, nil, nil); err != nil {
		return err
	}
	if !studioResourceReasonsConsistent(d) {
		return errors.New("studio report resource reason must appear exactly when the value is missing")
	}
	if d.Throughput != nil {
		if err := validateStudioThroughput(d.Throughput, rawTP); err != nil {
			return err
		}
	}
	if iv := d.OutputBlockIntervals; iv != nil {
		if err := validateQuantiles(iv.IntervalCount, iv.Min, iv.P50, iv.P95, iv.Max, true, iv.Reason, iv.P95Reason); err != nil {
			return err
		}
	}
	return nil
}

func validateStudioCategories(d StudioDashboard) error {
	if len(d.Categories) > len(studioCategoryIDs) {
		return errors.New("invalid studio report categories")
	}
	ids := make(map[string]bool, len(d.Categories))
	var sumNum, sumDen, sumExcl int64
	for _, cat := range d.Categories {
		if !slices.Contains(studioCategoryIDs, cat.ID) || ids[cat.ID] {
			return errors.New("invalid studio report category")
		}
		if *cat.Rate.Numerator > *cat.Rate.Denominator {
			return errors.New("studio report numerator exceeds denominator")
		}
		ids[cat.ID] = true
		sumNum += *cat.Rate.Numerator
		sumDen += *cat.Rate.Denominator
		sumExcl += *cat.Rate.Excluded
	}
	if *d.Quality.Numerator != sumNum || *d.Quality.Denominator != sumDen || *d.Quality.Excluded != sumExcl {
		return errors.New("studio report quality must equal the sum of category counts")
	}
	return nil
}

func studioResourceReasonsConsistent(d StudioDashboard) bool {
	return (d.SampledPeakRSSBytes == nil) == (d.SampledPeakRSSReason != nil) &&
		(d.SampledMinimumAvailableBytes == nil) == (d.MinimumAvailableReason != nil) &&
		(d.SampledPeakGPUMemoryBytes == nil || d.SampledPeakGPUMemoryReason == nil)
}

func validateStudioThroughput(tp *StudioThroughput, rawTP map[string]json.RawMessage) error {
	_, hasVal := rawTP["decode_tokens_per_second"]
	_, hasReason := rawTP["decode_tokens_per_second_reason"]
	if hasVal != hasReason {
		return errors.New("studio report decode speed and reason must appear together")
	}
	if (tp.RequestsPerSecond == nil) != (tp.RequestsPerSecondReason != nil) ||
		(tp.OutputTokensPerSecond == nil) != (tp.OutputTokensPerSecondReason != nil) ||
		(tp.GoodputPerSecond == nil) != (tp.GoodputPerSecondReason != nil) ||
		(hasVal && (tp.DecodeTokensPerSecond == nil) != (tp.DecodeTokensPerSecondReason != nil)) {
		return errors.New("studio report throughput reason must appear exactly when the value is missing")
	}
	return nil
}

func validateQuantiles(count int64, minV, p50, p95, maxV *float64, hasReasons bool, reason, p95Reason *string) error {
	if hasReasons {
		if count < 20 {
			if p95 != nil || p95Reason == nil || *p95Reason != "insufficient_samples" {
				return errors.New("studio report interval p95 requires null with the insufficient-sample reason below twenty")
			}
		} else if p95 == nil || p95Reason != nil {
			return errors.New("studio report interval p95 is required from twenty samples")
		}
	}
	if count == 0 {
		if minV != nil || p50 != nil || p95 != nil || maxV != nil {
			return errors.New("studio report empty quantiles must be null")
		}
		if hasReasons && reason == nil {
			return errors.New("studio report empty intervals require a reason")
		}
		return nil
	}
	if minV == nil || p50 == nil || maxV == nil {
		return errors.New("studio report requires min, p50 and max")
	}
	if hasReasons && reason != nil {
		return errors.New("studio report measured intervals have no reason")
	}
	if !hasReasons && (p95 == nil) != (count < 20) {
		return errors.New("studio report p95 is required from twenty samples")
	}
	if !(*minV <= *p50 && *p50 <= *maxV) || (p95 != nil && !(*p50 <= *p95 && *p95 <= *maxV)) {
		return errors.New("studio report quantiles are not ordered")
	}
	return nil
}
