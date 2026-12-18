package inferyard

import (
	"errors"

	"inferyard/internal/reporting"
)

const (
	StudioReportKind          = reporting.StudioReportKind
	StudioReportSchemaVersion = reporting.StudioReportSchemaVersion
	StudioMaxSVGBytes         = reporting.StudioMaxSVGBytes
)

// Keep Studio's report models on the exact same definitions as internal/reporting.
type (
	StudioReport               = reporting.StudioReport
	StudioRun                  = reporting.StudioRun
	StudioSource               = reporting.StudioSource
	StudioFacets               = reporting.StudioFacets
	StudioProfile              = reporting.StudioProfile
	StudioEngine               = reporting.StudioEngine
	StudioMachine              = reporting.StudioMachine
	StudioCounts               = reporting.StudioCounts
	StudioSummary              = reporting.StudioSummary
	StudioQuality              = reporting.StudioQuality
	StudioCategory             = reporting.StudioCategory
	StudioLatency              = reporting.StudioLatency
	StudioThroughput           = reporting.StudioThroughput
	StudioOutputBlockIntervals = reporting.StudioOutputBlockIntervals
	StudioDashboard            = reporting.StudioDashboard
	StudioRequest              = reporting.StudioRequest
	StudioSVGOutput            = reporting.StudioSVGOutput
)

const studioCategoryCount = 9

func isStudioIdentifier(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	c := s[0]
	if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
		return false
	}
	for i := 1; i < len(s); i++ {
		c = s[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '.' || c == ':' || c == '-') {
			return false
		}
	}
	return true
}

func isStudioBackend(s string) bool {
	switch s {
	case "cpu", "cuda", "hip", "metal":
		return true
	default:
		return false
	}
}

func studioCategoryBit(id string) uint16 {
	switch id {
	case "instruction":
		return 1 << 0
	case "extraction":
		return 1 << 1
	case "qa":
		return 1 << 2
	case "math":
		return 1 << 3
	case "classification":
		return 1 << 4
	case "structured":
		return 1 << 5
	case "os_windows":
		return 1 << 6
	case "os_linux":
		return 1 << 7
	case "os_macos":
		return 1 << 8
	default:
		return 0
	}
}

func isStudioState(s string) bool {
	switch s {
	case "completed", "failed", "cancelled", "invalid", "not_executed":
		return true
	default:
		return false
	}
}

func isStudioQuality(s string) bool {
	switch s {
	case "pass", "fail", "unscorable", "not_applicable", "not_scored":
		return true
	default:
		return false
	}
}

func isStudioSVGStatus(s string) bool {
	switch s {
	case "ok", "not_found", "malformed", "too_large":
		return true
	default:
		return false
	}
}

func ParseStudioReport(raw []byte) (StudioReport, error) {
	report, tpMeta, err := parseStudioReportBytes(raw)
	if err != nil {
		return StudioReport{}, err
	}
	if err := validateStudioReportSemantics(report, tpMeta); err != nil {
		return StudioReport{}, err
	}
	return report, nil
}

func validateStudioReportSemantics(report StudioReport, tpMeta []studioThroughputPresence) error {
	if report.SchemaVersion != StudioReportSchemaVersion {
		return errors.New("unsupported studio report version")
	}
	if report.Kind != StudioReportKind {
		return errors.New("unsupported studio report kind")
	}
	if len(report.Runs) < 1 || len(report.Runs) > 100 {
		return errors.New("invalid studio report runs")
	}
	var seen map[string]bool
	if len(report.Runs) > 8 {
		seen = make(map[string]bool, len(report.Runs))
	}
	for i := range report.Runs {
		run := &report.Runs[i]
		if !isStudioIdentifier(run.Source.RunID) {
			return errors.New("invalid studio report run id")
		}
		if seen != nil {
			if seen[run.Source.RunID] {
				return errors.New("duplicate studio report run")
			}
			seen[run.Source.RunID] = true
		} else {
			for j := range i {
				if report.Runs[j].Source.RunID == run.Source.RunID {
					return errors.New("duplicate studio report run")
				}
			}
		}
		var meta studioThroughputPresence
		if i < len(tpMeta) {
			meta = tpMeta[i]
		}
		if err := validateStudioRunSemantics(run, meta); err != nil {
			return err
		}
	}
	return nil
}

func validateStudioRunSemantics(run *StudioRun, tpMeta studioThroughputPresence) error {
	if !isStudioBackend(run.Profile.Engine.Backend) {
		return errors.New("invalid studio report backend")
	}
	if *run.Summary.CompletionRate.Numerator > *run.Summary.CompletionRate.Denominator {
		return errors.New("studio report numerator exceeds denominator")
	}
	for i := range run.Requests {
		req := &run.Requests[i]
		if !isStudioIdentifier(req.CaseID) ||
			!isStudioState(req.State) ||
			(req.Quality != nil && !isStudioQuality(*req.Quality)) {
			return errors.New("invalid studio report request")
		}
	}
	if err := validateStudioDashboardSemantics(&run.Dashboard, len(run.Requests), tpMeta); err != nil {
		return err
	}
	for i := range run.SVGOutputs {
		item := &run.SVGOutputs[i]
		if !isStudioIdentifier(item.CaseID) || !isStudioSVGStatus(item.Status) {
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

func validateStudioDashboardSemantics(d *StudioDashboard, requests int, tpMeta studioThroughputPresence) error {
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
		if err := validateStudioThroughput(d.Throughput, tpMeta); err != nil {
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

func validateStudioCategories(d *StudioDashboard) error {
	if len(d.Categories) > studioCategoryCount {
		return errors.New("invalid studio report categories")
	}
	var seenMask uint16
	var sumNum, sumDen, sumExcl int64
	for i := range d.Categories {
		cat := &d.Categories[i]
		bit := studioCategoryBit(cat.ID)
		if bit == 0 || seenMask&bit != 0 {
			return errors.New("invalid studio report category")
		}
		if *cat.Rate.Numerator > *cat.Rate.Denominator {
			return errors.New("studio report numerator exceeds denominator")
		}
		seenMask |= bit
		sumNum += *cat.Rate.Numerator
		sumDen += *cat.Rate.Denominator
		sumExcl += *cat.Rate.Excluded
	}
	if *d.Quality.Numerator != sumNum || *d.Quality.Denominator != sumDen || *d.Quality.Excluded != sumExcl {
		return errors.New("studio report quality must equal the sum of category counts")
	}
	return nil
}

func studioResourceReasonsConsistent(d *StudioDashboard) bool {
	return (d.SampledPeakRSSBytes == nil) == (d.SampledPeakRSSReason != nil) &&
		(d.SampledMinimumAvailableBytes == nil) == (d.MinimumAvailableReason != nil) &&
		(d.SampledPeakGPUMemoryBytes == nil || d.SampledPeakGPUMemoryReason == nil)
}

func validateStudioThroughput(tp *StudioThroughput, tpMeta studioThroughputPresence) error {
	if tpMeta.hasDecodeVal != tpMeta.hasDecodeReason {
		return errors.New("studio report decode speed and reason must appear together")
	}
	if (tp.RequestsPerSecond == nil) != (tp.RequestsPerSecondReason != nil) ||
		(tp.OutputTokensPerSecond == nil) != (tp.OutputTokensPerSecondReason != nil) ||
		(tp.GoodputPerSecond == nil) != (tp.GoodputPerSecondReason != nil) ||
		(tpMeta.hasDecodeVal && (tp.DecodeTokensPerSecond == nil) != (tp.DecodeTokensPerSecondReason != nil)) {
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
