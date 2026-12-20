package analysis

import (
	"strings"
	"sync"

	"inferyard/internal/bundles"
)

var (
	timingCodes = []string{"L01", "L02", "L03", "L04", "L06", "L07"}
	distStats   = []string{"min", "p50", "p95", "max"}
	l05Limits   = []string{"sample_count_is_adjacent_block_intervals", "not_token_itl", "nearest_rank.phase2.v1"}

	metricDefsOnce sync.Once
	metricDefsMap  map[string]map[string]any
	metricDefsErr  error
)

// MetricDefinitions returns the validated embedded metric definition map keyed by metric_id.
func MetricDefinitions() (map[string]map[string]any, error) {
	metricDefsOnce.Do(func() {
		doc, err := bundles.CatalogueMetrics()
		if err != nil {
			metricDefsErr = err
			return
		}
		items, _ := doc["items"].([]any)
		defs := make(map[string]map[string]any, len(items))
		for _, raw := range items {
			if m, ok := raw.(map[string]any); ok {
				defs[asString(m["metric_id"])] = m
			}
		}
		metricDefsMap = defs
	})
	return metricDefsMap, metricDefsErr
}

// ObservationOpts configures optional fields on Observations.Add.
type ObservationOpts struct {
	Category      string
	ErrorCategory string
	RequestID     string
	Count         int
	Excluded      int
	Numerator     *int
	Denominator   *int
	Reason        string
	Source        string
	Limits        []string
	Comparison    *bool
	Interval      *[2]int64
	NotApplicable bool
	Unit          string
	Coverage      *float64
}

// Observations accumulates schema-valid metric_observation records for one trial.
type Observations struct {
	Run         map[string]any
	WorkloadID  string
	Evidence    []map[string]any
	Complete    bool
	Definitions map[string]map[string]any
	Items       []map[string]any
}

// NewObservations constructs an Observations accumulator backed by the embedded metric catalogue.
func NewObservations(run map[string]any, workloadID string, evidence []map[string]any, complete bool) (*Observations, error) {
	defs, err := MetricDefinitions()
	if err != nil {
		return nil, err
	}
	return &Observations{
		Run:         run,
		WorkloadID:  workloadID,
		Evidence:    nonNilEvidence(evidence),
		Complete:    complete,
		Definitions: defs,
		Items:       []map[string]any{},
	}, nil
}

// Add appends one metric_observation envelope matching inferyard.analysis.observations.Observations.add.
func (o *Observations) Add(code, statistic string, value any, opts ObservationOpts) map[string]any {
	defn := o.Definitions[code]
	limitations := make([]string, 0, len(opts.Limits)+3)
	limitations = append(limitations, opts.Limits...)
	if !o.Complete {
		limitations = append(limitations, "incomplete_trial_subset_only")
	}
	comparison := true
	if opts.Comparison != nil {
		comparison = *opts.Comparison
	}
	kind := "measurement"
	if strings.HasPrefix(code, "Q") {
		kind = "scoring"
	}
	defVersions := asMap(o.Run["definition_versions"])
	if asString(defVersions[kind]) != asString(defn["definition_version"]) {
		limitations = append(limitations, "frozen_definition_differs_from_reducer")
		comparison = false
	}
	if strings.HasPrefix(code, "L") || strings.HasPrefix(code, "C") {
		limitations = append(limitations, "performance_comparison_gate_pending")
		comparison = false
	}

	unit := opts.Unit
	if unit == "" {
		unit = asString(defn["unit"])
	}
	source := opts.Source
	if source == "" {
		source = asString(defn["source"])
	}

	status := "derived"
	if opts.NotApplicable {
		status = "not_applicable"
	} else if value == nil {
		status = "missing"
	}
	var missingReason any
	if value == nil {
		if opts.Reason != "" {
			missingReason = opts.Reason
		} else {
			missingReason = "no_samples"
		}
	}
	var numOut, denOut any
	if opts.Numerator != nil {
		numOut = *opts.Numerator
	}
	if opts.Denominator != nil {
		denOut = *opts.Denominator
	}
	var startNS, endNS any
	if opts.Interval != nil {
		startNS = opts.Interval[0]
		endNS = opts.Interval[1]
	}
	var covOut any
	if opts.Coverage != nil {
		covOut = *opts.Coverage
	}

	item := map[string]any{
		"schema_version":     SchemaVersion,
		"metric_id":          code,
		"definition_version": defn["definition_version"],
		"run_id":             o.Run["run_id"],
		"trial_id":           o.Run["trial_id"],
		"request_id":         strOrNil(opts.RequestID),
		"group": map[string]any{
			"workload_id":    o.WorkloadID,
			"category":       strOrNil(opts.Category),
			"error_category": strOrNil(opts.ErrorCategory),
		},
		"statistic":           statistic,
		"value":               normalizeScalar(value),
		"unit":                unit,
		"layer":               defn["layer"],
		"source":              source,
		"status":              status,
		"missing_reason":      missingReason,
		"sample_count":        opts.Count,
		"numerator":           numOut,
		"denominator":         denOut,
		"excluded":            opts.Excluded,
		"sampled_start_ns":    startNS,
		"sampled_end_ns":      endNS,
		"coverage_ratio":      covOut,
		"comparison_eligible": value != nil && o.Complete && comparison,
		"limitations":         dedupeStrings(limitations),
		"evidence_refs":       o.Evidence,
	}
	o.Items = append(o.Items, item)
	return item
}
