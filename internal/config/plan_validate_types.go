package config

import (
	"bytes"
	"encoding/json"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func planContractErr(field, reason string) error { return &evidence.ContractError{Field: field, Reason: reason} }

type strictRefDoc struct {
	Path   *string `json:"path"`
	SHA256 *string `json:"sha256"`
}

type strictRawRecDoc struct {
	SHA256 *string `json:"sha256"`
	Text   *string `json:"text"`
}

type strictWorkloadDoc struct {
	WorkloadID *string       `json:"workload_id"`
	Purpose    *string       `json:"purpose"`
	Config     *strictRefDoc `json:"config"`
	Bundle     *strictRefDoc `json:"bundle"`
	Protocol   *struct {
		Kind                         *string   `json:"kind"`
		CaseIDs                      *[]string `json:"case_ids"`
		DurationSeconds              *float64  `json:"duration_seconds"`
		MaxRequests                  *int64    `json:"max_requests"`
		WindowSeconds                *float64  `json:"window_seconds"`
		MinCompletedPerCasePerWindow *int64    `json:"min_completed_per_case_per_window"`
		DrainTimeoutSeconds          *float64  `json:"drain_timeout_seconds"`
	} `json:"protocol"`
	Repeats               *int64   `json:"repeats"`
	TimeoutSeconds        *float64 `json:"timeout_seconds"`
	OverheadBudgetSeconds *float64 `json:"overhead_budget_seconds"`
	InputTargetTokens     *int64   `json:"input_target_tokens"`
	OutputBudgetTokens    *int64   `json:"output_budget_tokens"`
	InputToleranceTokens  *int64   `json:"input_tolerance_tokens"`
	OutputMode            *string  `json:"output_mode"`
	CacheProtocol         *string  `json:"cache_protocol"`
	ModelLineage          *struct {
		Definition             *string `json:"definition"`
		BaseRepo               *string `json:"base_repo"`
		BaseRevision           *string `json:"base_revision"`
		BaseArtifacts          *[]struct {
			Name   *string `json:"name"`
			SHA256 *string `json:"sha256"`
		} `json:"base_artifacts"`
		TokenizerSHA256        *string `json:"tokenizer_sha256"`
		ConversionToolSHA256   *string `json:"conversion_tool_sha256"`
		ConversionRecipeSHA256 *string `json:"conversion_recipe_sha256"`
		QuantToolSHA256        *string `json:"quantization_tool_sha256"`
		QuantRecipeSHA256      *string `json:"quantization_recipe_sha256"`
		OutputSHA256           *string `json:"output_sha256"`
		Packing                *string `json:"packing"`
	} `json:"model_lineage"`
	ModelLineageRecords *struct {
		Conversion   *strictRawRecDoc `json:"conversion"`
		Quantization *strictRawRecDoc `json:"quantization"`
	} `json:"model_lineage_records"`
	RepeatCaseOrders *[][]string `json:"repeat_case_orders"`
	PositionCases    *[]struct {
		CaseID        *string `json:"case_id"`
		FamilyID      *string `json:"family_id"`
		TaskKind      *string `json:"task_kind"`
		PromptSHA256  *string `json:"prompt_sha256"`
		BodyStart     *int64  `json:"body_start"`
		BodyEnd       *int64  `json:"body_end"`
		EvidenceSpans *[]struct {
			Start  *int64  `json:"start"`
			End    *int64  `json:"end"`
			SHA256 *string `json:"sha256"`
		} `json:"evidence_spans"`
	} `json:"position_cases"`
}

type strictExperimentDoc struct {
	SchemaVersion      *int64  `json:"schema_version"`
	ExperimentID       *string `json:"experiment_id"`
	Name               *string `json:"name"`
	DefinitionVersions *struct {
		Measurement *string `json:"measurement"`
		Scoring     *string `json:"scoring"`
		Comparison  *string `json:"comparison"`
	} `json:"definition_versions"`
	Execution *struct {
		Concurrency       *int64  `json:"concurrency"`
		AutomaticRetries  *int64  `json:"automatic_retries"`
		Order             *string `json:"order"`
		Seed              *int64  `json:"seed"`
		ServiceTransition *string `json:"service_transition"`
	} `json:"execution"`
	Comparison *struct {
		Mode   *string `json:"mode"`
		Factor *string `json:"factor"`
	} `json:"comparison"`
	Budget *struct {
		MaxRequests             *int64   `json:"max_requests"`
		MaxWallSeconds          *float64 `json:"max_wall_seconds"`
		MinDiskBytes            *int64   `json:"min_disk_bytes"`
		MinAvailableMemoryBytes *int64   `json:"min_available_memory_bytes"`
	} `json:"budget"`
	Workloads            *[]strictWorkloadDoc `json:"workloads"`
	Profile              *string              `json:"profile"`
	EnvironmentAdmission *struct {
		Definition     *string   `json:"definition"`
		RequiredFields *[]string `json:"required_fields"`
	} `json:"environment_admission"`
	PerformanceEnvironment *struct {
		MaxExternalCPUPercent      *float64 `json:"max_external_cpu_percent"`
		MaxExternalIntervalSeconds *float64 `json:"max_external_interval_seconds"`
	} `json:"performance_environment"`
	CapacityStop      *string `json:"capacity_stop"`
	GoodputThresholds *struct {
		QualityState    *string  `json:"quality_state"`
		E2ELatencyMSMax *float64 `json:"e2e_latency_ms_max"`
	} `json:"goodput_thresholds"`
	ResourceComparison *struct {
		MinCoverageRatio          *float64 `json:"min_coverage_ratio"`
		MaxWindowOffsetDifference *float64 `json:"max_window_offset_difference"`
		MaxSampleGapIntervals     *float64 `json:"max_sample_gap_intervals"`
		MinBaselineSamples        *int64   `json:"min_baseline_samples"`
	} `json:"resource_comparison"`
	Safety *struct {
		IntervalSeconds       *float64 `json:"interval_seconds"`
		MaxExternalCPUPercent *float64 `json:"max_external_cpu_percent"`
		CheckEnvironment      *bool    `json:"check_environment"`
		IntelPstateNoTurbo    *int64   `json:"intel_pstate_no_turbo"`
	} `json:"safety"`
}

type strictPlanDoc struct {
	SchemaVersion   *int64               `json:"schema_version"`
	PlanSHA256      *string              `json:"plan_sha256"`
	Experiment      *strictExperimentDoc `json:"experiment"`
	RuntimeBindings *[]struct {
		WorkloadID      *string       `json:"workload_id"`
		SourceDirectory *string       `json:"source_directory"`
		Config          *strictRefDoc `json:"config"`
	} `json:"runtime_bindings"`
	Trials *[]struct {
		TrialID                *string   `json:"trial_id"`
		WorkloadID             *string   `json:"workload_id"`
		RepeatIndex            *int64    `json:"repeat_index"`
		CaseOrder              *[]string `json:"case_order"`
		RequestLimit           *int64    `json:"request_limit"`
		RequestBudgetSeconds   *float64  `json:"request_budget_seconds"`
		TotalBudgetSeconds     *float64  `json:"total_budget_seconds"`
		RequiresServiceHandoff *bool     `json:"requires_service_handoff"`
	} `json:"trials"`
	RequestLimit         *int64    `json:"request_limit"`
	RequestBudgetSeconds *float64  `json:"request_budget_seconds"`
	TotalBudgetSeconds   *float64  `json:"total_budget_seconds"`
	Limitations          *[]string `json:"limitations"`
}

func decodeStrictDoc(data map[string]any, dst any, root string) error {
	raw, err := canonicaljson.Marshal(data, canonicaljson.Options{})
	if err != nil {
		return planContractErr(root, "invalid type or non-finite number")
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(dst) != nil {
		return planContractErr(root, "schema validation failed")
	}
	return nil
}

func okStr(p *string) bool       { return p != nil && len(*p) > 0 }
func okIdent(p *string) bool     { return p != nil && identifierRe.MatchString(*p) }
func okHex(p *string) bool       { return p != nil && hex64Re.MatchString(*p) }
func okRef(r *strictRefDoc) bool { return r != nil && okStr(r.Path) && okHex(r.SHA256) }
