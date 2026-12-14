package core

import "inferyard/studio/internal/l10n"

type RunScore struct {
	Passed     int64    `json:"passed"`
	Valid      int64    `json:"valid"`
	Unscorable int64    `json:"unscorable"`
	Failed     int64    `json:"failed"`
	Missing    int64    `json:"missing_score"`
	Rate       *float64 `json:"rate"`
}

func (s RunScore) RateGap() string {
	switch {
	case s.Rate != nil:
		return ""
	case s.Unscorable > 0:
		return l10n.TR("core.score.gap.unscorable")
	case s.Missing > 0:
		return l10n.TR("core.score.gap.missing")
	}
	return l10n.TR("core.score.gap.incomplete")
}

type RunSummary struct {
	RunId        string    `json:"run_id"`
	Path         string    `json:"path"`
	BatchId      *string   `json:"batch_id"`
	Status       string    `json:"status"`
	Sealed       bool      `json:"sealed"`
	Completeness *string   `json:"completeness"`
	StopReason   *string   `json:"stop_reason"`
	ModelName    *string   `json:"model_name"`
	ModelPath    *string   `json:"model_path"`
	Engine       *string   `json:"engine"`
	EngineFamily *string   `json:"engine_family,omitempty"`
	Backend      *string   `json:"backend,omitempty"`
	ServedModel  *string   `json:"served_model,omitempty"`
	Bundle       *string   `json:"bundle"`
	Score        *RunScore `json:"score"`
	Relation     *string   `json:"relation"`
	ParentRunId  *string   `json:"parent_run_id"`
	StartedAt    *string   `json:"started_at"`
	FinishedAt   *string   `json:"finished_at"`
	Resumable    bool      `json:"resumable"`
}

type BatchSummary struct {
	BatchId string       `json:"batch_id"`
	Path    string       `json:"path"`
	Runs    []RunSummary `json:"runs"`
}

type RunHistoryResponse struct {
	ResultsRoot    *string        `json:"results_root"`
	ScannedAt      string         `json:"scanned_at"`
	Batches        []BatchSummary `json:"batches"`
	StandaloneRuns []RunSummary   `json:"standalone_runs"`
}

type RunExit struct {
	ExitCode     int64    `json:"exit_code"`
	CliStatus    *string  `json:"cli_status"`
	Completeness *string  `json:"completeness"`
	StopReason   *string  `json:"stop_reason"`
	Limitations  []string `json:"limitations"`
}

type RunTask struct {
	CandidatePath    *string           `json:"candidate_path,omitempty"`
	ModelName        string            `json:"model_name,omitempty"`
	EngineName       string            `json:"engine_name,omitempty"`
	EngineFamily     string            `json:"engine_family,omitempty"`
	Backend          string            `json:"backend,omitempty"`
	ReasoningMode    string            `json:"reasoning_mode,omitempty"`
	PreparationStage string            `json:"preparation_stage,omitempty"`
	ContextSpeed     *ContextSpeedTask `json:"context_speed,omitempty"`
	Exclusivity      string            `json:"exclusivity,omitempty"`
	SweepID          string            `json:"sweep_id,omitempty"`
	AutoReport       bool              `json:"auto_report,omitempty"`
	TaskId           string            `json:"task_id"`
	Kind             string            `json:"kind"`
	State            string            `json:"state"`
	Queued           bool              `json:"queued"`
	ConfigPath       *string           `json:"config_path"`
	ResumeFrom       *string           `json:"resume_from"`
	Bundle           *string           `json:"bundle"`
	RunId            *string           `json:"run_id"`
	RunPath          *string           `json:"run_path"`
	CreatedAt        string            `json:"created_at"`
	StartedAt        *string           `json:"started_at"`
	FinishedAt       *string           `json:"finished_at"`
	Exit             *RunExit          `json:"exit"`
	Error            *ApiError         `json:"error"`
}

type CaseProgress struct {
	CaseId        string   `json:"case_id"`
	PlanIndex     *int64   `json:"plan_index"`
	State         string   `json:"state"`
	Category      *string  `json:"category"`
	QualityState  *string  `json:"quality_state"`
	StartedAt     *string  `json:"started_at"`
	FinishedAt    *string  `json:"finished_at"`
	DurationMs    *float64 `json:"duration_ms"`
	ErrorCategory *string  `json:"error_category"`
	Prompt        *string  `json:"prompt,omitempty"`
	Response      *string  `json:"response,omitempty"`
	ReferenceAnswer *string `json:"reference_answer,omitempty"`
}

type RunProgress struct {
	Phase         *string        `json:"phase"`
	Done          int64          `json:"done"`
	Total         *int64         `json:"total"`
	CurrentCaseId *string        `json:"current_case_id"`
	LastSeq       int64          `json:"last_seq"`
	Cases         []CaseProgress `json:"cases"`
}

type ResourceSource struct {
	Metric    string `json:"metric"`
	Collector string `json:"collector"`
	Name      string `json:"name"`
	ClockID   string `json:"clock_id"`
	Unit      string `json:"unit"`
	Semantics string `json:"semantics"`
}

type ResourceSample struct {
	Source         ResourceSource `json:"source"`
	Seq            int64          `json:"seq"`
	Utc            string         `json:"utc"`
	ReadStartedNs  int64          `json:"read_started_ns"`
	ReadFinishedNs int64          `json:"read_finished_ns"`
	Phase          string         `json:"phase"`
	RequestID      *string        `json:"request_id"`
	Value          *float64       `json:"value"`
	MissingReason  *string        `json:"missing_reason"`
}

type StartRunsRequest struct {
	ConfigPaths        []string `json:"config_paths"`
	AllowSingleBundle  *bool    `json:"allow_single_bundle"`
	InitialExclusivity string   `json:"initial_exclusivity,omitempty"`
}

type ResumeRunRequest struct {
	FromRun     string  `json:"from_run"`
	EndpointUrl *string `json:"endpoint_url"`
	ServerPid   *int64  `json:"server_pid"`
}

type RunTaskDetail struct {
	Task      RunTask          `json:"task"`
	Progress  *RunProgress     `json:"progress"`
	Resources []ResourceSample `json:"resources"`
}
