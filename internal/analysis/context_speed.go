package analysis

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"sort"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/contracts/timing"
	"inferyard/internal/evidence"
)

const (
	ContextSpeedProfile           = "context-speed.v1"
	ContextSpeedResultKind        = "context_speed_result.v1"
	ContextSpeedBundleID          = "zh-context-speed"
	ContextSpeedBundleVersion     = "2026.10.1"
	ContextSpeedFixedOutputTokens = 256
	ContextSpeedSampleCount       = 5
)

var (
	ContextSpeedCases = map[int]string{65536: "context-speed-64k", 131072: "context-speed-128k", 262144: "context-speed-256k"}
	csGenKeys         = []string{"seed", "temperature", "top_k", "top_p", "min_p", "presence_penalty", "repeat_penalty", "max_tokens"}
	csHWKeys          = []string{"platform", "architecture", "kernel", "cpu_model", "logical_cpus", "memory_total_bytes"}
	csIdentifierRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	csRunRelations    = map[string]bool{"initial": true, "repeat": true, "resume": true, "rerun": true, "derived": true}
)

type ContextSpeedResult struct {
	ReadError     *SpeedReadError  `json:"-"`
	SchemaVersion int              `json:"schema_version"`
	Kind          string           `json:"kind"`
	ReadState     string           `json:"read_state"`
	Profile       string           `json:"profile"`
	Source        SpeedSource      `json:"source"`
	Metadata      SpeedMetadata    `json:"metadata"`
	Execution     SpeedExecution   `json:"execution"`
	Measurement   SpeedMeasurement `json:"measurement"`
	Samples       []SpeedSample    `json:"samples"`
	Summary       *SpeedSummary    `json:"summary"`
}
type SpeedRef struct {
	Path   string          `json:"path"`
	SHA256 string          `json:"sha256"`
	Member json.RawMessage `json:"member,omitempty"`
}
type SpeedValue[T any] struct {
	Value         *T         `json:"value"`
	MissingReason *string    `json:"missing_reason"`
	EvidenceRefs  []SpeedRef `json:"evidence_refs"`
}
type SpeedSource struct {
	BatchMetadata SpeedRef `json:"batch_metadata"`
	Plan          SpeedRef `json:"plan"`
	Config        SpeedRef `json:"config"`
	Bundle        SpeedRef `json:"bundle"`
	PlanSHA256    string   `json:"plan_sha256"`
	ExperimentID  string   `json:"experiment_id"`
	WorkloadID    string   `json:"workload_id"`
}
type SpeedMetadata struct {
	Model struct {
		DisplayName    string `json:"display_name"`
		TemplateSHA256 string `json:"template_sha256"`
	} `json:"model"`
	Engine struct {
		Adapter      string `json:"adapter"`
		Release      string `json:"release"`
		BinarySHA256 string `json:"binary_sha256"`
	} `json:"engine"`
	Bundle struct {
		BundleID string `json:"bundle_id"`
		Version  string `json:"version"`
	} `json:"bundle"`
	SelectedContextTokens int `json:"selected_context_tokens"`
}
type SpeedExecution struct {
	Counts struct {
		Planned     int `json:"planned"`
		Completed   int `json:"completed"`
		Failed      int `json:"failed"`
		Cancelled   int `json:"cancelled"`
		Invalid     int `json:"invalid"`
		NotExecuted int `json:"not_executed"`
	} `json:"counts"`
	StopReason SpeedValue[string] `json:"stop_reason"`
}
type SpeedMeasurement struct {
	Status     string   `json:"status"`
	ValidCount int      `json:"valid_count"`
	Reasons    []string `json:"reasons"`
}
type SpeedRunRef struct {
	Path           string   `json:"path"`
	RunID          string   `json:"run_id"`
	Inputs         SpeedRef `json:"inputs"`
	ManifestSHA256 *string  `json:"manifest_sha256"`
	Integrity      string   `json:"integrity"`
}
type SpeedSample struct {
	TrialID        string             `json:"trial_id"`
	RepeatIndex    int                `json:"repeat_index"`
	CaseID         string             `json:"case_id"`
	Run            *SpeedRunRef       `json:"run"`
	RequestID      *string            `json:"request_id"`
	ExecutionState string             `json:"execution_state"`
	ErrorCategory  *string            `json:"error_category"`
	StopReason     SpeedValue[string] `json:"stop_reason"`
	Measurement    struct {
		Valid        bool     `json:"valid"`
		Reasons      []string `json:"reasons"`
		CohortSHA256 *string  `json:"cohort_sha256"`
	} `json:"measurement"`
	Columns SpeedColumns `json:"columns"`
	Proof   SpeedProof   `json:"proof"`
}
type SpeedColumns struct {
	Context      SpeedValue[int64]   `json:"context"`
	PromptLength SpeedValue[int64]   `json:"prompt_length"`
	Time         SpeedValue[float64] `json:"time"`
	Prefill      SpeedValue[float64] `json:"prefill"`
	Decode       SpeedValue[float64] `json:"decode"`
}
type SpeedProof struct {
	Identity    []SpeedRef `json:"identity"`
	TokenBudget *SpeedRef  `json:"token_budget"`
	Request     *SpeedRef  `json:"request"`
	FinalTiming *struct {
		File     SpeedRef    `json:"file"`
		EventSeq int64       `json:"event_seq"`
		Record   SpeedTiming `json:"record"`
	} `json:"final_timing"`
	FixedOutput []SpeedRef `json:"fixed_output"`
}
type SpeedTiming struct {
	Definition         string   `json:"definition"`
	Final              bool     `json:"final"`
	Speculative        bool     `json:"speculative"`
	MissingReason      *string  `json:"missing_reason"`
	CacheN             *int64   `json:"cache_n"`
	PromptN            *int64   `json:"prompt_n"`
	PredictedN         *int64   `json:"predicted_n"`
	PromptMS           *float64 `json:"prompt_ms"`
	PredictedMS        *float64 `json:"predicted_ms"`
	PromptPerSecond    *float64 `json:"prompt_per_second,omitempty"`
	PredictedPerSecond *float64 `json:"predicted_per_second,omitempty"`
}
type SpeedStatistics struct {
	Median float64 `json:"median"`
	Min    float64 `json:"min"`
	Max    float64 `json:"max"`
}
type SpeedSummary struct {
	TrialIDs []string `json:"trial_ids"`
	Columns  struct {
		Context      SpeedValue[int64] `json:"context"`
		PromptLength SpeedValue[int64] `json:"prompt_length"`
		Time         SpeedStatistics   `json:"time"`
		Prefill      SpeedStatistics   `json:"prefill"`
		Decode       SpeedStatistics   `json:"decode"`
	} `json:"columns"`
}
type SpeedReadError struct {
	Code       string  `json:"code"`
	SourcePath *string `json:"source_path"`
}
type NotSpeedError struct{ Reason string }

func (e *NotSpeedError) Error() string {
	if e == nil || e.Reason == "" {
		return "context_speed_batch_required"
	}
	return e.Reason
}

type ContextSpeedInputs struct {
	Root      string
	Plan      map[string]any
	Frozen    *config.FrozenPlan
	Workloads map[string]*config.LoadedConfig
	Runs      []*BatchRun
	Trials    []*TrialData
}
type ContextSpeedExecution struct {
	ExitCode                          int
	Status, Completeness, EvidenceDir string
	Details                           map[string]any
	Result                            *ContextSpeedResult
}

func (e ContextSpeedExecution) CommandPayload() map[string]any {
	return map[string]any{
		"command": "speed-results", "status": e.Status, "completeness": e.Completeness,
		"run_id": nil, "evidence_dir": strOrNil(e.EvidenceDir), "limitations": []string{}, "details": e.Details,
	}
}
func (e ContextSpeedExecution) TypedResult() (ContextSpeedResult, error) {
	if e.Result != nil {
		return *e.Result, nil
	}
	return ContextSpeedResult{}, errors.New("invalid context speed result")
}
func ContextSpeedErrorDocument(code string, sourcePath any) map[string]any {
	return map[string]any{
		"schema_version": SchemaVersion, "kind": ContextSpeedResultKind, "read_state": "error",
		"error": map[string]any{"code": code, "source_path": sourcePath},
	}
}

func ReadContextSpeedInputs(ctx context.Context, batchRoot string) (*ContextSpeedInputs, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved, err := evidence.ResolvePath(batchRoot)
	if err != nil {
		return nil, err
	}
	planFile, err := evidence.LocalFile(resolved, "frozen-plan/plan.json")
	if err != nil {
		return nil, err
	}
	frozen, err := config.ReadFrozenPlan(planFile)
	if err != nil {
		return nil, err
	}
	wids, anySpeed := sortedMapKeys(frozen.Workloads), false
	for _, wid := range wids {
		profile, err := config.ClassifyVerifiedInputs(frozen.Plan, frozen.Workloads[wid].Config, frozen.Workloads[wid].Bundle)
		if err != nil {
			return nil, err
		}
		anySpeed = anySpeed || profile != ""
	}
	if !anySpeed {
		return nil, &NotSpeedError{Reason: "context_speed_batch_required"}
	}
	hist, err := BatchHistory(ctx, resolved, frozen, BatchHistoryOptions{FullVerification: true})
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(hist.Runs))
	for _, run := range hist.Runs {
		tid := asString(run.Trial.Run["trial_id"])
		switch {
		case seen[tid]:
			return nil, evidence.NewEvidenceError("context_speed_repeated_trial")
		case asString(run.Trial.Run["relation"]) == "resume" || len(run.Trial.Requests) != 1:
			return nil, evidence.NewEvidenceError("context_speed_trial_scope_mismatch")
		case asString(run.Trial.Requests[0]["execution_state"]) == "not_executed":
			return nil, evidence.NewEvidenceError("context_speed_not_executed_with_run")
		}
		seen[tid] = true
	}
	return &ContextSpeedInputs{Root: resolved, Plan: frozen.Plan, Frozen: frozen, Workloads: frozen.Workloads, Runs: hist.Runs, Trials: hist.Trials}, nil
}

func ExecuteContextSpeed(ctx context.Context, batchRoot string) (ContextSpeedExecution, error) {
	if err := ctx.Err(); err != nil {
		return ContextSpeedExecution{}, err
	}
	resolved, err := evidence.ResolvePath(batchRoot)
	if err != nil {
		resolved = batchRoot
	}
	exec, runErr := func() (ContextSpeedExecution, error) {
		if _, _, err := VerifyBatch(ctx, resolved); err != nil {
			return ContextSpeedExecution{}, err
		}
		inputs, err := ReadContextSpeedInputs(ctx, resolved)
		if err != nil {
			return ContextSpeedExecution{}, err
		}
		res, err := projectContextSpeedTyped(ctx, inputs)
		if err != nil {
			return ContextSpeedExecution{}, err
		}
		progress, err := PlanProgress(inputs.Plan, inputs.Trials)
		if err != nil {
			return ContextSpeedExecution{}, err
		}
		complete := len(inputs.Runs) > 0 &&
			!slices.ContainsFunc(inputs.Runs, func(r *BatchRun) bool { return !r.Trial.ManifestSealed }) &&
			!slices.ContainsFunc(progress, func(t map[string]any) bool { return asString(t["status"]) != "complete" })
		out := ContextSpeedExecution{ExitCode: 3, Status: "partial", Completeness: "incomplete", EvidenceDir: resolved, Details: structToCanonicalMap(res), Result: res}
		if complete {
			out.ExitCode, out.Status, out.Completeness = 0, "finished", "complete"
		}
		return out, nil
	}()
	if runErr == nil {
		return exec, nil
	}
	if ctx.Err() != nil || errors.Is(runErr, context.Canceled) || errors.Is(runErr, context.DeadlineExceeded) {
		return ContextSpeedExecution{}, runErr
	}
	var notSpeed *NotSpeedError
	var ufe1 *evidence.UnsupportedFormatError
	var ufe2 *UnsupportedFormatError
	code, exitCode := "context_speed_evidence_invalid", 4
	switch {
	case errors.As(runErr, &notSpeed):
		code, exitCode = "context_speed_batch_required", 2
	case errors.As(runErr, &ufe1), errors.As(runErr, &ufe2):
		code, exitCode = "unsupported_format", 2
	}
	return ContextSpeedExecution{
		ExitCode: exitCode, Status: "error", Completeness: "incomplete",
		Details: ContextSpeedErrorDocument(code, nil),
		Result:  &ContextSpeedResult{SchemaVersion: SchemaVersion, Kind: ContextSpeedResultKind, ReadState: "error", ReadError: &SpeedReadError{Code: code}},
	}, nil
}

func ProjectContextSpeed(ctx context.Context, inputs *ContextSpeedInputs) (map[string]any, error) {
	res, err := projectContextSpeedTyped(ctx, inputs)
	if err != nil {
		return nil, err
	}
	return structToCanonicalMap(res), nil
}

func projectContextSpeedTyped(ctx context.Context, inputs *ContextSpeedInputs) (*ContextSpeedResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if inputs == nil || inputs.Plan == nil {
		return nil, evidence.NewEvidenceError("context_speed_inputs_missing")
	}
	plan := inputs.Plan
	if err := checkSchemaV3(plan, "plan"); err != nil {
		return nil, err
	}
	exp := asMap(plan["experiment"])
	workloads, planTrials := asMapSlice(exp["workloads"]), asMapSlice(plan["trials"])
	if len(workloads) == 0 || inputs.Workloads[asString(workloads[0]["workload_id"])] == nil {
		return nil, evidence.NewEvidenceError("context_speed_workload_missing")
	}
	if asString(exp["profile"]) != ContextSpeedProfile || len(planTrials) != ContextSpeedSampleCount {
		return nil, &ContractError{Field: "context_speed_result", Reason: "source_plan_mismatch"}
	}
	workload := workloads[0]
	loaded := inputs.Workloads[asString(workload["workload_id"])]
	cfg, bundle := loaded.Config, loaded.Bundle
	contextSize, _ := strictInt(asMap(cfg["conditions"])["context_size"])
	byTrial, runsByID := make(map[string]*BatchRun, len(inputs.Runs)), make(map[string]map[string]any, len(inputs.Runs))
	for _, r := range inputs.Runs {
		byTrial[asString(r.Trial.Run["trial_id"])], runsByID[asString(r.Trial.Run["run_id"])] = r, r.Trial.Run
	}

	samples, validCount := make([]SpeedSample, len(planTrials)), 0
	var exec SpeedExecution
	exec.Counts.Planned, exec.StopReason = ContextSpeedSampleCount, speedVal[string](nil, "unknown", nil)
	for i, trial := range planTrials {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var sample SpeedSample
		var err error
		if run := byTrial[asString(trial["trial_id"])]; run != nil {
			if sample, err = buildContextSpeedSample(inputs.Root, trial, run); err != nil {
				return nil, err
			}
		} else {
			sample = emptyContextSpeedSample(trial)
		}
		if err := validateSpeedSampleBinding(sample, trial, plan, exp, runsByID); err != nil {
			return nil, err
		}
		reasons := dedupeStrings(append(sample.Measurement.Reasons, speedSampleReasons(sample, contextSize)...))
		sample.Measurement.Reasons, sample.Measurement.Valid = nonNilStrs(reasons), len(reasons) == 0
		if sample.Measurement.Valid {
			validCount++
		}
		switch sample.ExecutionState {
		case "completed":
			exec.Counts.Completed++
		case "failed":
			exec.Counts.Failed++
		case "cancelled":
			exec.Counts.Cancelled++
		case "invalid":
			exec.Counts.Invalid++
		case "not_executed":
			exec.Counts.NotExecuted++
		}
		if sample.Run != nil {
			exec.StopReason = sample.StopReason
		}
		samples[i] = sample
	}
	aggReasons := speedAggregateReasons(samples)
	var summary *SpeedSummary
	status := "incomplete"
	if len(aggReasons) == 0 {
		summary, status = buildSpeedSummary(samples), "complete"
	}
	source, err := buildSpeedSource(inputs.Root, plan, workload)
	if err != nil {
		return nil, err
	}
	modelCfg, engCfg := asMap(cfg["model"]), asMap(cfg["engine"])
	var meta SpeedMetadata
	meta.Model.DisplayName, meta.Model.TemplateSHA256 = asString(modelCfg["display_name"]), asString(modelCfg["template_sha256"])
	meta.Engine.Adapter, meta.Engine.Release, meta.Engine.BinarySHA256 = asString(engCfg["adapter"]), asString(engCfg["release"]), asString(engCfg["binary_sha256"])
	meta.Bundle.BundleID, meta.Bundle.Version, meta.SelectedContextTokens = asString(bundle["bundle_id"]), asString(bundle["version"]), int(contextSize)

	return &ContextSpeedResult{
		SchemaVersion: SchemaVersion, Kind: ContextSpeedResultKind, ReadState: "readable", Profile: ContextSpeedProfile,
		Source: source, Metadata: meta, Execution: exec,
		Measurement: SpeedMeasurement{Status: status, ValidCount: validCount, Reasons: nonNilStrs(aggReasons)},
		Samples:     samples, Summary: summary,
	}, nil
}

func buildContextSpeedSample(root string, trial map[string]any, run *BatchRun) (SpeedSample, error) {
	reads := run.Trial.Evidence
	if reads == nil {
		verified, err := ReadTrial(run.Path, ReadTrialOptions{AllowUnsealed: true})
		if err != nil {
			return SpeedSample{}, err
		}
		reads = verified.Evidence
	}
	cfg, row := run.Trial.Config, run.Trial.Requests[0]
	rel, err := filepath.Rel(root, run.Path)
	if err != nil {
		return SpeedSample{}, err
	}
	prefix := filepath.ToSlash(rel)
	events, _, err := reads.CheckedJSONL("events.jsonl")
	if err != nil {
		return SpeedSample{}, err
	}
	var refErr error
	toRef := func(r map[string]any, rErr error) *SpeedRef {
		if refErr != nil || rErr != nil || r == nil {
			if refErr == nil {
				refErr = rErr
			}
			return nil
		}
		if err := evidence.VerifyReference(run.Path, r, reads); err != nil {
			refErr = err
			return nil
		}
		sr := &SpeedRef{Path: prefix + "/" + asString(r["path"]), SHA256: asString(r["sha256"])}
		if mem := r["member"]; mem != nil {
			sr.Member, _ = canonicaljson.MarshalCompact(mem)
		}
		return sr
	}
	obsRef := func(kind, stage string) *SpeedRef {
		r, err := reads.ObservationRef(kind, stage, "")
		return toRef(r, err)
	}
	logRef := toRef(reads.LogRef("events.jsonl"))
	runInputRef := toRef(reads.InputDocumentRef("run"))
	tokenRef := obsRef("token_budgets", "")
	identityRefs := []SpeedRef{}
	for _, kind := range []string{"identity", "service_properties"} {
		if r := obsRef(kind, ""); r != nil {
			identityRefs = append(identityRefs, *r)
		}
	}
	identity, err1 := reads.Observation("identity", "", "")
	properties, err2 := reads.Observation("service_properties", "", "")
	for _, e := range []error{refErr, err1, err2} {
		if e != nil {
			return SpeedSample{}, e
		}
	}

	reasons := []string{}
	if !asBool(row["engine_build_verified"]) {
		reasons = append(reasons, "engine_build_unverified")
	}
	if asBool(run.Trial.Run["diagnostic"]) {
		reasons = append(reasons, "diagnostic_not_formal_measurement")
	}
	if ct, ok := strictInt(row["completion_tokens"]); !ok || ct != ContextSpeedFixedOutputTokens ||
		asString(row["raw_finish_reason"]) != "length" || asString(row["token_source"]) != "endpoint.usage" || asString(row["token_scope"]) != "completion_tokens" {
		reasons = append(reasons, "fixed_output_unverified")
	}
	identityVerified := verifySampleIdentity(cfg, identity)
	if !identityVerified {
		reasons = append(reasons, "identity_unverified")
	}
	contextSize, _ := strictInt(asMap(cfg["conditions"])["context_size"])
	contextVerified := verifySampleContext(cfg, row, properties, identity, contextSize)

	fixedRefs, gen := []SpeedRef{}, asMap(cfg["generation"])
	for _, stage := range []string{"ordinary", "stream"} {
		if has, err := reads.HasObservation("effective_parameters", stage, ""); err != nil {
			return SpeedSample{}, err
		} else if !has {
			continue
		}
		effective, err := reads.Observation("effective_parameters", stage, "")
		if err != nil {
			return SpeedSample{}, err
		}
		if item := obsRef("effective_parameters", stage); refErr != nil {
			return SpeedSample{}, refErr
		} else if item != nil {
			fixedRefs = append(fixedRefs, *item)
		}
		params := asMap(asMap(effective)["parameters"])
		for _, key := range csGenKeys {
			rec := asMap(params[key])
			_, okNum := strictFiniteFloat(rec["effective"])
			if asString(rec["verification"]) != "verified" || !okNum || !deepEqualJSON(rec["effective"], gen[key]) || !deepEqualJSON(rec["requested"], gen[key]) {
				if key == "seed" {
					reasons = append(reasons, "seed_support_unverified")
				} else {
					reasons = append(reasons, "generation_parameters_unverified")
				}
			}
		}
	}

	var starts, finalTimings, usage []map[string]any
	for _, e := range events {
		if !deepEqualJSON(e["request_id"], row["request_id"]) || asString(e["phase"]) != "formal" {
			continue
		}
		switch asString(e["event_type"]) {
		case "request_started":
			starts = append(starts, e)
		case "engine_timings":
			if asBool(asMap(e["data"])["final"]) {
				finalTimings = append(finalTimings, e)
			}
		case "usage":
			usage = append(usage, asMap(e["data"]))
		}
	}
	caseOrder := stringSlice(trial["case_order"])
	if len(starts) != 1 || len(caseOrder) == 0 || asString(asMap(starts[0]["data"])["case_id"]) != caseOrder[0] {
		return SpeedSample{}, evidence.NewEvidenceError("context_speed_request_scope_mismatch")
	}
	rawReqRef, err := reads.RequestRef(starts[0])
	reqRef := toRef(rawReqRef, err)
	if refErr != nil {
		return SpeedSample{}, refErr
	}
	if reqRef == nil || !deepEqualJSON(asMap(rawReqRef["member"])["request_id"], row["request_id"]) {
		return SpeedSample{}, evidence.NewEvidenceError("context_speed_request_member_required")
	}
	if len(finalTimings) > 1 {
		return SpeedSample{}, evidence.NewEvidenceError("context_speed_ambiguous_final_timing")
	}
	var finalTiming *struct {
		File     SpeedRef    `json:"file"`
		EventSeq int64       `json:"event_seq"`
		Record   SpeedTiming `json:"record"`
	}
	if len(finalTimings) == 1 {
		ev := finalTimings[0]
		seq, okSeq := strictInt(ev["seq"])
		if !okSeq || seq < 1 || int(seq) > len(events) || !deepEqualJSON(events[seq-1], ev) ||
			ev["run_id"] != run.Trial.Run["run_id"] || ev["trial_id"] != run.Trial.Run["trial_id"] || ev["experiment_id"] != run.Trial.Run["experiment_id"] {
			return SpeedSample{}, evidence.NewEvidenceError("context_speed_timing_binding_mismatch")
		}
		var st SpeedTiming
		if rawRec, mErr := canonicaljson.MarshalCompact(ev["data"]); mErr == nil {
			_ = json.Unmarshal(rawRec, &st)
		}
		var fRef SpeedRef
		if logRef != nil {
			fRef = *logRef
		}
		finalTiming = &struct {
			File     SpeedRef    `json:"file"`
			EventSeq int64       `json:"event_seq"`
			Record   SpeedTiming `json:"record"`
		}{File: fRef, EventSeq: seq, Record: st}
	}
	if len(fixedRefs) == 0 {
		for _, r := range []*SpeedRef{reqRef, logRef} {
			if r != nil {
				fixedRefs = append(fixedRefs, *r)
			}
		}
	}
	counts := map[string]map[string]any{}
	if asBool(row["engine_build_verified"]) {
		budgets, err := reads.Observation("token_budgets", "", "")
		if err != nil {
			return SpeedSample{}, err
		}
		if counts, err = BindTokenCounts([]string{asString(row["case_id"])}, budgets, ContextSpeedFixedOutputTokens); err != nil {
			return SpeedSample{}, err
		}
	}
	token := counts[asString(row["case_id"])]
	var actualPtr *int64
	if n, ok := strictInt(asMap(token)["actual_input_tokens"]); ok {
		actualPtr = &n
	}
	if len(usage) != 1 || asString(usage[0]["source"]) != "endpoint.usage" || actualPtr == nil {
		reasons = append(reasons, "input_token_mismatch")
	} else if pt, ok := strictInt(usage[0]["prompt_tokens"]); !ok || pt != *actualPtr {
		reasons = append(reasons, "input_token_mismatch")
	}

	var ctxPtr *int64
	var timePtr *float64
	ctxRefs, promptRefs, timeRefs, logRefs := []SpeedRef{}, []SpeedRef{}, []SpeedRef{}, []SpeedRef{}
	if logRef != nil {
		logRefs = []SpeedRef{*logRef}
	}
	if contextVerified {
		ctxPtr, ctxRefs = &contextSize, identityRefs
	}
	if actualPtr != nil && tokenRef != nil {
		promptRefs = []SpeedRef{*tokenRef}
	}
	if finalTiming != nil && asBool(row["engine_build_verified"]) && asString(row["execution_state"]) == "completed" &&
		finalTiming.Record.MissingReason == nil && !finalTiming.Record.Speculative && finalTiming.Record.PromptMS != nil && *finalTiming.Record.PromptMS > 0 {
		v := *finalTiming.Record.PromptMS / 1000.0
		timePtr, timeRefs = &v, logRefs
	}
	rates := timing.EngineRates(row)
	rateCol := func(code string) SpeedValue[float64] {
		r := asMap(rates[code])
		if f, ok := strictFiniteFloat(r["value"]); r["value"] != nil && ok {
			return speedVal(&f, "", logRefs)
		}
		return speedVal[float64](nil, asString(r["reason"]), nil)
	}
	var cohortPtr, manifestPtr *string
	if identityVerified && contextVerified && len(token) > 0 && len(reasons) == 0 {
		if dig := contextSpeedCohort(cfg, asMap(identity["environment"]), token); dig != "" {
			cohortPtr = &dig
		}
	}
	if sha, ok := reads.Reads().Hashes()["manifest.json"]; ok {
		manifestPtr = &sha
	}
	integrity := "unsealed"
	if reads.Manifest() != nil {
		integrity = "sealed"
	}
	var runInputs SpeedRef
	if runInputRef != nil {
		runInputs = *runInputRef
	}
	optStr := func(v any) *string {
		if s, ok := v.(string); ok && s != "" {
			return &s
		}
		return nil
	}
	repIdx, _ := strictInt(trial["repeat_index"])
	s := SpeedSample{
		TrialID: asString(trial["trial_id"]), RepeatIndex: int(repIdx), CaseID: asString(row["case_id"]),
		Run:       &SpeedRunRef{Path: prefix, RunID: asString(run.Trial.Run["run_id"]), Inputs: runInputs, ManifestSHA256: manifestPtr, Integrity: integrity},
		RequestID: optStr(row["request_id"]), ExecutionState: asString(row["execution_state"]),
		ErrorCategory: optStr(row["error_category"]), StopReason: speedVal(optStr(run.Trial.Summary["stop_reason"]), "unknown", logRefs),
		Columns: SpeedColumns{
			Context: speedVal(ctxPtr, "context_unverified", ctxRefs), PromptLength: speedVal(actualPtr, "actual_input_unknown", promptRefs),
			Time: speedVal(timePtr, "final_timing_unqualified", timeRefs), Prefill: rateCol("L06"), Decode: rateCol("L07"),
		},
		Proof: SpeedProof{Identity: identityRefs, TokenBudget: tokenRef, Request: reqRef, FinalTiming: finalTiming, FixedOutput: fixedRefs},
	}
	s.Measurement.Reasons, s.Measurement.CohortSHA256 = reasons, cohortPtr
	return s, nil
}

func emptyContextSpeedSample(trial map[string]any) SpeedSample {
	caseID := ""
	if co := stringSlice(trial["case_order"]); len(co) > 0 {
		caseID = co[0]
	}
	repIdx, _ := strictInt(trial["repeat_index"])
	s := SpeedSample{
		TrialID: asString(trial["trial_id"]), RepeatIndex: int(repIdx), CaseID: caseID, ExecutionState: "not_executed",
		StopReason: speedVal[string](nil, "unknown", nil),
		Columns: SpeedColumns{
			Context: speedVal[int64](nil, "not_executed", nil), PromptLength: speedVal[int64](nil, "not_executed", nil),
			Time: speedVal[float64](nil, "not_executed", nil), Prefill: speedVal[float64](nil, "not_executed", nil), Decode: speedVal[float64](nil, "not_executed", nil),
		},
		Proof: SpeedProof{Identity: []SpeedRef{}, FixedOutput: []SpeedRef{}},
	}
	s.Measurement.Reasons = []string{}
	return s
}

func speedVal[T any](val *T, reason string, refs []SpeedRef) SpeedValue[T] {
	if refs == nil {
		refs = []SpeedRef{}
	}
	var miss *string
	if val == nil {
		if reason == "" {
			reason = "unknown"
		}
		miss = &reason
	}
	return SpeedValue[T]{Value: val, MissingReason: miss, EvidenceRefs: refs}
}

func speedSampleReasons(s SpeedSample, selectedContext int64) []string {
	var reasons []string
	add := func(bad bool, r string) {
		if bad {
			reasons = append(reasons, r)
		}
	}
	add(s.ExecutionState != "completed", "request_not_completed")
	add(s.Run == nil || s.Run.Integrity != "sealed", "sealed_run_required")
	add(s.RequestID == nil, "request_missing")
	add(len(s.Proof.Identity) == 0, "identity_evidence_missing")
	add(s.Proof.TokenBudget == nil, "token_budget_evidence_missing")
	add(s.Proof.Request == nil, "request_evidence_missing")
	add(len(s.Proof.FixedOutput) == 0, "fixed_output_evidence_missing")
	add(s.Columns.Context.Value == nil || *s.Columns.Context.Value != selectedContext, "context_unverified")
	actual := s.Columns.PromptLength.Value
	add(actual == nil, "actual_input_unknown")
	add(actual != nil && *actual > selectedContext-ContextSpeedFixedOutputTokens, "context_budget_exceeded")
	if ft := s.Proof.FinalTiming; ft == nil {
		reasons = append(reasons, "final_timing_missing")
	} else {
		rec := ft.Record
		add(!rec.Final || rec.Speculative || rec.MissingReason != nil, "final_timing_unqualified")
		add(rec.CacheN == nil || *rec.CacheN != 0, "cold_cache_unproven")
		add(actual == nil || rec.PromptN == nil || rec.CacheN == nil || *rec.PromptN > math.MaxInt64-*rec.CacheN || *rec.PromptN+*rec.CacheN != *actual, "input_token_mismatch")
		add(rec.PredictedN == nil || *rec.PredictedN != ContextSpeedFixedOutputTokens, "fixed_output_not_reached")
	}
	add(s.Columns.Time.Value == nil || s.Columns.Prefill.Value == nil || s.Columns.Decode.Value == nil, "metric_missing")
	return reasons
}

func speedAggregateReasons(samples []SpeedSample) []string {
	var reasons []string
	if slices.ContainsFunc(samples, func(s SpeedSample) bool { return !s.Measurement.Valid }) {
		reasons = append(reasons, "five_valid_samples_required")
	}
	if slices.ContainsFunc(samples, func(s SpeedSample) bool { return s.Measurement.CohortSHA256 == nil }) {
		reasons = append(reasons, "cohort_unknown")
	} else if len(samples) == 0 || slices.ContainsFunc(samples[1:], func(s SpeedSample) bool {
		return *s.Measurement.CohortSHA256 != *samples[0].Measurement.CohortSHA256
	}) {
		reasons = append(reasons, "cohort_mismatch")
	}
	sameI64 := func(get func(SpeedSample) *int64) bool {
		return len(samples) > 0 && get(samples[0]) != nil && !slices.ContainsFunc(samples, func(s SpeedSample) bool {
			v := get(s)
			return v == nil || *v != *get(samples[0])
		})
	}
	if !sameI64(func(s SpeedSample) *int64 { return s.Columns.Context.Value }) {
		reasons = append(reasons, "aggregate_context_mismatch")
	}
	if !sameI64(func(s SpeedSample) *int64 { return s.Columns.PromptLength.Value }) {
		reasons = append(reasons, "aggregate_prompt_length_mismatch")
	}
	return reasons
}

func buildSpeedSummary(samples []SpeedSample) *SpeedSummary {
	trialIDs, ctxRefs, promptRefs := make([]string, len(samples)), []SpeedRef{}, []SpeedRef{}
	times, prefills, decodes := make([]float64, len(samples)), make([]float64, len(samples)), make([]float64, len(samples))
	for i, s := range samples {
		trialIDs[i] = s.TrialID
		ctxRefs, promptRefs = append(ctxRefs, s.Columns.Context.EvidenceRefs...), append(promptRefs, s.Columns.PromptLength.EvidenceRefs...)
		times[i], prefills[i], decodes[i] = *s.Columns.Time.Value, *s.Columns.Prefill.Value, *s.Columns.Decode.Value
	}
	statsOf := func(vals []float64) SpeedStatistics {
		cp := slices.Clone(vals)
		sort.Float64s(cp)
		med := cp[len(cp)/2]
		if len(cp)%2 == 0 {
			med = (cp[len(cp)/2-1] + cp[len(cp)/2]) / 2.0
		}
		return SpeedStatistics{Median: med, Min: cp[0], Max: cp[len(cp)-1]}
	}
	sum := &SpeedSummary{TrialIDs: trialIDs}
	sum.Columns.Context = speedVal(samples[0].Columns.Context.Value, "unknown", ctxRefs)
	sum.Columns.PromptLength = speedVal(samples[0].Columns.PromptLength.Value, "unknown", promptRefs)
	sum.Columns.Time, sum.Columns.Prefill, sum.Columns.Decode = statsOf(times), statsOf(prefills), statsOf(decodes)
	return sum
}

func buildSpeedSource(root string, plan, workload map[string]any) (SpeedSource, error) {
	bindings := asMapSlice(plan["runtime_bindings"])
	if len(bindings) == 0 {
		return SpeedSource{}, evidence.NewEvidenceError("plan_runtime_bindings_missing")
	}
	rels := [4]string{"batch.json", "frozen-plan/plan.json", "frozen-plan/" + asString(asMap(bindings[0]["config"])["path"]), "frozen-plan/" + asString(asMap(workload["bundle"])["path"])}
	var refs [4]SpeedRef
	for i, rel := range rels {
		r, err := evidence.FileReference(root, rel)
		if err != nil {
			return SpeedSource{}, err
		}
		refs[i] = SpeedRef{Path: asString(r["path"]), SHA256: asString(r["sha256"])}
	}
	return SpeedSource{
		BatchMetadata: refs[0], Plan: refs[1], Config: refs[2], Bundle: refs[3],
		PlanSHA256: asString(plan["plan_sha256"]), ExperimentID: asString(asMap(plan["experiment"])["experiment_id"]), WorkloadID: asString(workload["workload_id"]),
	}, nil
}

func verifySampleIdentity(cfg, identity map[string]any) bool {
	if asString(identity["verification"]) != "verified" {
		return false
	}
	files := map[string]any{}
	for _, f := range asMapSlice(identity["files"]) {
		if p, ok := f["path"].(string); ok {
			files[p] = f["sha256"]
		}
	}
	model, eng := asMap(cfg["model"]), asMap(cfg["engine"])
	tp, ok1 := model["template_path"].(string)
	td, ok2 := model["template_sha256"].(string)
	bp, ok3 := eng["binary_path"].(string)
	bd, ok4 := eng["binary_sha256"].(string)
	return ok1 && ok2 && ok3 && ok4 && files[tp] == td && files[bp] == bd
}

func verifySampleContext(cfg, row, properties, identity map[string]any, contextSize int64) bool {
	model := asMap(cfg["model"])
	localPath, okLP := model["local_path"].(string)
	if !asBool(row["engine_build_verified"]) || !deepEqualJSON(properties["total_slots"], int64(1)) ||
		!deepEqualJSON(asMap(properties["default_generation_settings"])["n_ctx"], contextSize) || !okLP || asString(properties["model_path"]) != localPath {
		return false
	}
	var tplBinding map[string]any
	if raw := identity["template_identity"]; raw != nil {
		if m, ok := raw.(map[string]any); ok {
			tplBinding = m
		} else {
			return false
		}
	}
	return MatchesTemplate(model, properties, tplBinding)
}

func contextSpeedCohort(cfg, environment, token map[string]any) string {
	csKnown := func(v any) bool {
		if v == nil {
			return false
		}
		if s, ok := v.(string); ok {
			return s != "" && s != "unknown" && s != "not_observed" && s != "unavailable"
		}
		return true
	}
	hw := make(map[string]any, len(csHWKeys)+1)
	for _, k := range csHWKeys {
		if !csKnown(environment[k]) {
			return ""
		}
		hw[k] = environment[k]
	}
	gpu, engCfg := asMap(environment["gpu"]), asMap(cfg["engine"])
	backend := asString(engCfg["backend"])
	if backend == "cpu" {
		hw["gpu"] = map[string]any{"backend": "not_used"}
	} else {
		rawDevs, okD := toAnySlice(gpu["devices"])
		if asString(gpu["backend"]) != backend || !okD || len(rawDevs) == 0 {
			return ""
		}
		keys := []string{"name", "metal_supported"}
		if backend == "cuda" {
			keys = []string{"index", "name", "driver_version", "memory_total_bytes"}
		}
		devices := make([]map[string]any, 0, len(rawDevs))
		for _, item := range rawDevs {
			dm, ok := item.(map[string]any)
			if !ok {
				return ""
			}
			rec := make(map[string]any, len(keys))
			for _, k := range keys {
				if !csKnown(dm[k]) {
					return ""
				}
				rec[k] = dm[k]
			}
			devices = append(devices, rec)
		}
		hw["gpu"] = map[string]any{"backend": backend, "devices": devices}
	}
	modelCfg := asMap(cfg["model"])
	dig, _ := canonicaljson.Digest(map[string]any{
		"definition": timing.Definition, "hardware": hw, "device": cfg["device"],
		"model":      map[string]any{"local_path": modelCfg["local_path"], "template_sha256": modelCfg["template_sha256"]},
		"engine":     map[string]any{"adapter": engCfg["adapter"], "release": engCfg["release"], "binary_sha256": engCfg["binary_sha256"], "backend": engCfg["backend"], "startup_args": engCfg["startup_args"]},
		"conditions": cfg["conditions"], "generation": cfg["generation"], "input": token, "output_mode": "strict_fixed_length",
	}, true)
	return dig
}

func validateSpeedSampleBinding(s SpeedSample, t, plan, exp map[string]any, runs map[string]map[string]any) error {
	tRep, okT := strictInt(t["repeat_index"])
	ord := stringSlice(t["case_order"])
	if s.TrialID != asString(t["trial_id"]) || !okT || int64(s.RepeatIndex) != tRep || len(ord) != 1 || ord[0] != s.CaseID {
		return &ContractError{Field: "context_speed_result", Reason: "source_trial_mismatch"}
	}
	if s.Run != nil {
		run := runs[s.Run.RunID]
		if run == nil {
			return &ContractError{Field: "context_speed_result", Reason: "source_run_missing"}
		}
		if err := validateCSRunCore(run); err != nil {
			return err
		}
		if asString(run["run_id"]) != s.Run.RunID || asString(run["trial_id"]) != s.TrialID ||
			asString(run["plan_sha256"]) != asString(plan["plan_sha256"]) || asString(run["experiment_id"]) != asString(exp["experiment_id"]) ||
			asString(run["origin"]) != "measured" || asString(run["kind"]) != "run" || !deepEqualJSON(run["definition_versions"], exp["definition_versions"]) {
			return &ContractError{Field: "context_speed_result", Reason: "source_run_mismatch"}
		}
	}
	return nil
}

func checkSchemaV3(doc map[string]any, kind string) error {
	if sv, ok := strictInt(asMap(doc)["schema_version"]); doc == nil || !ok || sv != SchemaVersion {
		return &ContractError{Field: kind + ".schema_version", Reason: "unsupported schema version; explicit migration required"}
	}
	return nil
}

func validateCSRunCore(run map[string]any) error {
	if err := checkSchemaV3(run, "run"); err != nil {
		return err
	}
	origin, kind := asString(run["origin"]), asString(run["kind"])
	if !isCSID(run["run_id"]) || !isCSID(run["trial_id"]) || !isCSID(run["experiment_id"]) ||
		!IsHex(run["plan_sha256"], 64) || !validDefVersions(run["definition_versions"]) ||
		(origin != "measured" && origin != "migrated") || (kind != "run" && kind != "check") {
		return &ContractError{Field: "run", Reason: "invalid run identity"}
	}
	if rawRel, ok := run["relation"]; ok {
		rel, isStr := rawRel.(string)
		parent, resumed := run["parent_run_id"], stringSlice(run["resumed_case_ids"])
		if !isStr || !csRunRelations[rel] || (rel != "initial") != (parent != nil) || parent == run["run_id"] ||
			(len(resumed) > 0) != (rel == "resume") || hasDupStrings(resumed) {
			return &ContractError{Field: "run", Reason: "invalid run lineage"}
		}
	}
	return nil
}

func isCSID(v any) bool { s, ok := v.(string); return ok && csIdentifierRe.MatchString(s) }

func validDefVersions(v any) bool {
	m := asMap(v)
	return len(m) == 3 && !slices.ContainsFunc([]string{"measurement", "scoring", "comparison"}, func(k string) bool {
		s, ok := m[k].(string)
		return !ok || s == ""
	})
}
