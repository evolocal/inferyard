package reporting

import (
	"errors"

	"inferyard/internal/scoring"
)

const (
	// StudioReportKind is the schema kind identifier for studio.json v3 documents.
	StudioReportKind          = "studio-report.v1"
	StudioReportSchemaVersion = 3
	StudioMaxSVGBytes         = scoring.MaxSVGBytes
)

// StudioReport is the strongly typed representation of studio.json (schema_version = 3).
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
	GPU              *string `json:"gpu,omitempty"`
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

func optStrPtr(v any) *string {
	if s, ok := v.(string); ok {
		cp := s
		return &cp
	}
	return nil
}

func optInt64Ptr(v any) *int64 {
	if n, ok := strictInt(v); ok {
		cp := n
		return &cp
	}
	return nil
}

func reqInt64Ptr(v any) *int64 {
	n, _ := strictInt(v)
	cp := n
	return &cp
}

func optFloat64Ptr(v any) *float64 {
	if f, ok := strictFiniteFloat(v); ok {
		cp := f
		return &cp
	}
	return nil
}

func studioCountsFromMap(m map[string]any) StudioCounts {
	return StudioCounts{
		Numerator:   reqInt64Ptr(m["numerator"]),
		Denominator: reqInt64Ptr(m["denominator"]),
		Excluded:    reqInt64Ptr(m["excluded"]),
	}
}

// StudioReportFromMap converts a validated studio.json v3 document map directly into
// a strongly typed StudioReport in memory without JSON serialization or byte scanning.
func StudioReportFromMap(doc map[string]any) (StudioReport, error) {
	if doc == nil {
		return StudioReport{}, errors.New("invalid studio report document")
	}
	sv, ok := strictInt(doc["schema_version"])
	kind := asString(doc["kind"])
	rawRuns := asMapSlice(doc["runs"])
	if !ok || sv != StudioReportSchemaVersion || kind != StudioReportKind || len(rawRuns) == 0 {
		return StudioReport{}, errors.New("invalid studio report header")
	}
	runs := make([]StudioRun, len(rawRuns))
	for i, rm := range rawRuns {
		runs[i] = studioRunFromMap(rm)
	}
	return StudioReport{
		SchemaVersion: int(sv),
		Kind:          kind,
		Runs:          runs,
	}, nil
}

func studioRunFromMap(m map[string]any) StudioRun {
	src := asMap(m["source"])
	facets := asMap(m["facets"])
	prof := asMap(m["profile"])
	eng := asMap(prof["engine"])
	mach := asMap(prof["machine"])
	sum := asMap(m["summary"])

	rawReqs := asMapSlice(m["requests"])
	reqs := make([]StudioRequest, len(rawReqs))
	for i, rm := range rawReqs {
		reqs[i] = StudioRequest{
			CaseID:          asString(rm["case_id"]),
			CategoryLabel:   asString(rm["category_label"]),
			State:           asString(rm["state"]),
			Quality:         optStrPtr(rm["quality"]),
			LatencyMS:       optFloat64Ptr(rm["latency_ms"]),
			Prompt:          optStrPtr(rm["prompt"]),
			Response:        optStrPtr(rm["response"]),
			ReferenceAnswer: optStrPtr(rm["reference_answer"]),
		}
	}

	var svgs []StudioSVGOutput
	if rawSVGs := asMapSlice(m["svg_outputs"]); len(rawSVGs) > 0 {
		svgs = make([]StudioSVGOutput, len(rawSVGs))
		for i, sm := range rawSVGs {
			bytesVal, _ := strictInt(sm["bytes"])
			svgs[i] = StudioSVGOutput{
				CaseID: asString(sm["case_id"]),
				Prompt: asString(sm["prompt"]),
				Status: asString(sm["status"]),
				SVG:    optStrPtr(sm["svg"]),
				Bytes:  bytesVal,
			}
		}
	}

	return StudioRun{
		Source: StudioSource{
			RunID: asString(src["run_id"]),
			Path:  asString(src["path"]),
		},
		Model:       asString(m["model"]),
		Threads:     optInt64Ptr(m["threads"]),
		ContextSize: optInt64Ptr(m["context_size"]),
		Diagnostic:  asBool(m["diagnostic"]),
		Facets: StudioFacets{
			BundleLabel: asString(facets["bundle_label"]),
		},
		Profile: StudioProfile{
			Title: optStrPtr(prof["title"]),
			Engine: StudioEngine{
				BinaryPath: optStrPtr(eng["binary_path"]),
				Adapter:    asString(eng["adapter"]),
				Backend:    asString(eng["backend"]),
				Family:     optStrPtr(eng["family"]),
			},
			Machine: StudioMachine{
				CPU:              optStrPtr(mach["cpu"]),
				GPU:              optStrPtr(mach["gpu"]),
				LogicalCPUs:      optInt64Ptr(mach["logical_cpus"]),
				MemoryTotalBytes: optInt64Ptr(mach["memory_total_bytes"]),
			},
		},
		Summary: StudioSummary{
			CompletionRate: studioCountsFromMap(asMap(sum["completion_rate"])),
			StopReason:     asString(sum["stop_reason"]),
		},
		Dashboard:  studioDashboardFromMap(asMap(m["dashboard"])),
		Requests:   reqs,
		SVGOutputs: svgs,
	}
}

func studioDashboardFromMap(d map[string]any) StudioDashboard {
	qual := asMap(d["quality"])
	lat := asMap(d["latency"])
	rawCats := asMapSlice(d["categories"])
	cats := make([]StudioCategory, len(rawCats))
	for i, cm := range rawCats {
		cats[i] = StudioCategory{
			ID:    asString(cm["id"]),
			Label: asString(cm["label"]),
			Rate:  studioCountsFromMap(asMap(cm["rate"])),
		}
	}
	out := StudioDashboard{
		Quality: StudioQuality{
			StudioCounts: studioCountsFromMap(qual),
			Complete:     asBool(qual["complete"]),
			Reason:       optStrPtr(qual["reason"]),
		},
		Categories: cats,
		Latency: StudioLatency{
			SampleCount: reqInt64Ptr(lat["sample_count"]),
			Excluded:    reqInt64Ptr(lat["excluded"]),
			Min:         optFloat64Ptr(lat["min"]),
			P50:         optFloat64Ptr(lat["p50"]),
			P95:         optFloat64Ptr(lat["p95"]),
			Max:         optFloat64Ptr(lat["max"]),
		},
		SampledPeakRSSBytes:          optFloat64Ptr(d["sampled_peak_rss_bytes"]),
		SampledPeakRSSReason:         optStrPtr(d["sampled_peak_rss_reason"]),
		SampledMinimumAvailableBytes: optFloat64Ptr(d["sampled_minimum_available_bytes"]),
		MinimumAvailableReason:       optStrPtr(d["minimum_available_reason"]),
		SampledPeakGPUMemoryBytes:    optFloat64Ptr(d["sampled_peak_gpu_memory_bytes"]),
		SampledPeakGPUMemoryReason:   optStrPtr(d["sampled_peak_gpu_memory_reason"]),
	}
	if tp := asMap(d["throughput"]); tp != nil {
		out.Throughput = &StudioThroughput{
			RequestsPerSecond:           optFloat64Ptr(tp["requests_per_second"]),
			RequestsPerSecondReason:     optStrPtr(tp["requests_per_second_reason"]),
			OutputTokensPerSecond:       optFloat64Ptr(tp["output_tokens_per_second"]),
			OutputTokensPerSecondReason: optStrPtr(tp["output_tokens_per_second_reason"]),
			GoodputPerSecond:            optFloat64Ptr(tp["goodput_per_second"]),
			GoodputPerSecondReason:      optStrPtr(tp["goodput_per_second_reason"]),
			DecodeTokensPerSecond:       optFloat64Ptr(tp["decode_tokens_per_second"]),
			DecodeTokensPerSecondReason: optStrPtr(tp["decode_tokens_per_second_reason"]),
		}
	}
	if iv := asMap(d["output_block_intervals"]); iv != nil {
		ivCnt, _ := strictInt(iv["interval_count"])
		reqCnt, _ := strictInt(iv["request_count"])
		out.OutputBlockIntervals = &StudioOutputBlockIntervals{
			IntervalCount: ivCnt,
			RequestCount:  reqCnt,
			Min:           optFloat64Ptr(iv["min"]),
			P50:           optFloat64Ptr(iv["p50"]),
			P95:           optFloat64Ptr(iv["p95"]),
			P95Reason:     optStrPtr(iv["p95_reason"]),
			Max:           optFloat64Ptr(iv["max"]),
			Reason:        optStrPtr(iv["reason"]),
		}
	}
	return out
}
