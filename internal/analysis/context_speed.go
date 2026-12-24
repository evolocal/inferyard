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
	"inferyard/internal/engine"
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

type speedFinalTiming = struct {
	File     SpeedRef    `json:"file"`
	EventSeq int64       `json:"event_seq"`
	Record   SpeedTiming `json:"record"`
}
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
		Adapter      string  `json:"adapter"`
		Release      string  `json:"release"`
		BinarySHA256 *string `json:"binary_sha256"`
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
	Identity    []SpeedRef        `json:"identity"`
	TokenBudget *SpeedRef         `json:"token_budget"`
	Request     *SpeedRef         `json:"request"`
	FinalTiming *speedFinalTiming `json:"final_timing"`
	FixedOutput []SpeedRef        `json:"fixed_output"`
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
	return dict{"command": "speed-results", "status": e.Status, "completeness": e.Completeness, "run_id": nil, "evidence_dir": strOrNil(e.EvidenceDir), "limitations": []string{}, "details": e.Details}
}
func (e ContextSpeedExecution) TypedResult() (ContextSpeedResult, error) {
	if e.Result != nil {
		return *e.Result, nil
	}
	return ContextSpeedResult{}, errors.New("invalid context speed result")
}
func ContextSpeedErrorDocument(code string, sourcePath any) map[string]any {
	return dict{"schema_version": SchemaVersion, "kind": ContextSpeedResultKind, "read_state": "error", "error": dict{"code": code, "source_path": sourcePath}}
}

func ReadContextSpeedInputs(ctx context.Context, batchRoot string) (*ContextSpeedInputs, error) {
	resolved, frozen, err := loadFrozenPlanFromBatch(ctx, batchRoot)
	if err != nil {
		return nil, err
	}
	anySpeed := false
	for _, wid := range sortedKeys(frozen.Workloads) {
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
		tid, reqs := asString(run.Trial.Run["trial_id"]), run.Trial.Requests
		if err := firstEvidenceErr(
			condTag{seen[tid], "context_speed_repeated_trial"},
			condTag{asString(run.Trial.Run["relation"]) == "resume" || len(reqs) != 1, "context_speed_trial_scope_mismatch"},
			condTag{len(reqs) == 1 && asString(reqs[0]["execution_state"]) == "not_executed", "context_speed_not_executed_with_run"},
		); err != nil {
			return nil, err
		}
		seen[tid] = true
	}
	return &ContextSpeedInputs{resolved, frozen.Plan, frozen, frozen.Workloads, hist.Runs, hist.Trials}, nil
}

func ExecuteContextSpeed(ctx context.Context, batchRoot string) (ContextSpeedExecution, error) {
	if err := ctx.Err(); err != nil {
		return ContextSpeedExecution{}, err
	}
	resolved, err := evidence.ResolvePath(batchRoot)
	if err != nil {
		resolved = batchRoot
	}
	var g errGuard
	g.do(func() error { _, _, err := VerifyBatch(ctx, resolved); return err })
	inputs := guard(&g, func() (*ContextSpeedInputs, error) { return ReadContextSpeedInputs(ctx, resolved) })
	res := guard(&g, func() (*ContextSpeedResult, error) { return projectContextSpeedTyped(ctx, inputs) })
	progress := guard(&g, func() ([]dict, error) { return PlanProgress(inputs.Plan, inputs.Trials) })
	if g.err == nil {
		complete := len(inputs.Runs) > 0 && !slices.ContainsFunc(inputs.Runs, func(r *BatchRun) bool { return !r.Trial.ManifestSealed }) &&
			!slices.ContainsFunc(progress, func(t dict) bool { return asString(t["status"]) != "complete" })
		return ContextSpeedExecution{
			ExitCode: pick(complete, 0, 3), Status: pick(complete, "finished", "partial"),
			Completeness: pick(complete, "complete", "incomplete"), EvidenceDir: resolved, Details: structToCanonicalMap(res), Result: res,
		}, nil
	}
	if ctx.Err() != nil || errors.Is(g.err, context.Canceled) || errors.Is(g.err, context.DeadlineExceeded) {
		return ContextSpeedExecution{}, g.err
	}
	isNotSpeed, isUF := isErrType[*NotSpeedError](g.err), isErrType[*evidence.UnsupportedFormatError](g.err) || isErrType[*UnsupportedFormatError](g.err)
	code := pick(isNotSpeed, "context_speed_batch_required", pick(isUF, "unsupported_format", "context_speed_evidence_invalid"))
	return ContextSpeedExecution{
		ExitCode: pick(isNotSpeed || isUF, 2, 4), Status: "error", Completeness: "incomplete", Details: ContextSpeedErrorDocument(code, nil),
		Result: &ContextSpeedResult{SchemaVersion: SchemaVersion, Kind: ContextSpeedResultKind, ReadState: "error", ReadError: &SpeedReadError{Code: code}},
	}, nil
}

func ProjectContextSpeed(ctx context.Context, inputs *ContextSpeedInputs) (map[string]any, error) {
	res, err := projectContextSpeedTyped(ctx, inputs)
	return pick[dict](err == nil, structToCanonicalMap(res), nil), err
}

func projectContextSpeedTyped(ctx context.Context, inputs *ContextSpeedInputs) (*ContextSpeedResult, error) {
	if err := firstErr(ctx.Err(), firstEvidenceErr(condTag{inputs == nil || inputs.Plan == nil, "context_speed_inputs_missing"})); err != nil {
		return nil, err
	}
	plan := inputs.Plan
	if err := checkSchemaV3(plan, "plan"); err != nil {
		return nil, err
	}
	exp, planTrials := asMap(plan["experiment"]), asMapSlice(plan["trials"])
	workloads := asMapSlice(exp["workloads"])
	if len(workloads) == 0 || inputs.Workloads[asString(workloads[0]["workload_id"])] == nil {
		return nil, evidence.NewEvidenceError("context_speed_workload_missing")
	}
	if asString(exp["profile"]) != ContextSpeedProfile || len(planTrials) != ContextSpeedSampleCount {
		return nil, &ContractError{Field: "context_speed_result", Reason: "source_plan_mismatch"}
	}
	workload := workloads[0]
	loaded := inputs.Workloads[asString(workload["workload_id"])]
	cfg, bundle, contextSize := loaded.Config, loaded.Bundle, intOf(asMap(loaded.Config["conditions"])["context_size"])
	byTrial, runsByID := make(map[string]*BatchRun, len(inputs.Runs)), make(map[string]dict, len(inputs.Runs))
	for _, r := range inputs.Runs {
		byTrial[asString(r.Trial.Run["trial_id"])], runsByID[asString(r.Trial.Run["run_id"])] = r, r.Trial.Run
	}
	samples, validCount := make([]SpeedSample, len(planTrials)), 0
	var exec SpeedExecution
	exec.Counts.Planned, exec.StopReason = ContextSpeedSampleCount, speedVal[string](nil, "unknown", nil)
	stateCounts := map[string]*int{"completed": &exec.Counts.Completed, "failed": &exec.Counts.Failed, "cancelled": &exec.Counts.Cancelled, "invalid": &exec.Counts.Invalid, "not_executed": &exec.Counts.NotExecuted}
	for i, trial := range planTrials {
		var g errGuard
		g.do(ctx.Err)
		sample := emptyContextSpeedSample(trial)
		if run := byTrial[asString(trial["trial_id"])]; run != nil {
			sample = guard(&g, func() (SpeedSample, error) { return buildContextSpeedSample(inputs.Root, trial, run) })
		}
		g.do(func() error { return validateSpeedSampleBinding(sample, trial, plan, runsByID) })
		if g.err != nil {
			return nil, g.err
		}
		reasons := nonNilSlice(dedupeStrings(append(sample.Measurement.Reasons, speedSampleReasonsForEngine(sample, contextSize, isSplashContextSpeedConfig(cfg))...)))
		sample.Measurement.Reasons, sample.Measurement.Valid = reasons, len(reasons) == 0
		if sample.Measurement.Valid {
			validCount++
		}
		if p := stateCounts[sample.ExecutionState]; p != nil {
			*p++
		}
		if sample.Run != nil {
			exec.StopReason = sample.StopReason
		}
		samples[i] = sample
	}
	aggReasons := speedAggregateReasons(samples)
	source, err := buildSpeedSource(inputs.Root, plan, workload)
	if err != nil {
		return nil, err
	}
	var summary *SpeedSummary
	if len(aggReasons) == 0 {
		summary = buildSpeedSummary(samples)
	}
	modelCfg, engCfg := asMap(cfg["model"]), asMap(cfg["engine"])
	var meta SpeedMetadata
	meta.Model.DisplayName, meta.Model.TemplateSHA256 = asString(modelCfg["display_name"]), asString(modelCfg["template_sha256"])
	meta.Engine.Adapter, meta.Engine.Release, meta.Engine.BinarySHA256 = asString(engCfg["adapter"]), asString(engCfg["release"]), strPtr(engCfg["binary_sha256"])
	if isSplashContextSpeedConfig(cfg) {
		meta.Engine.Release = splashContextSpeedRelease(inputs.Runs)
		meta.Engine.BinarySHA256 = splashContextSpeedBinarySHA256(inputs.Runs)
	}
	meta.Bundle.BundleID, meta.Bundle.Version, meta.SelectedContextTokens = asString(bundle["bundle_id"]), asString(bundle["version"]), int(contextSize)
	return &ContextSpeedResult{
		SchemaVersion: SchemaVersion, Kind: ContextSpeedResultKind, ReadState: "readable", Profile: ContextSpeedProfile,
		Source: source, Metadata: meta, Execution: exec, Samples: samples, Summary: summary,
		Measurement: SpeedMeasurement{Status: pick(len(aggReasons) == 0, "complete", "incomplete"), ValidCount: validCount, Reasons: nonNilSlice(aggReasons)},
	}, nil
}

func appendOptRefs(refs ...*SpeedRef) []SpeedRef {
	out := make([]SpeedRef, 0, len(refs))
	for _, r := range refs {
		if r != nil {
			out = append(out, *r)
		}
	}
	return out
}

func buildContextSpeedSample(root string, trial dict, run *BatchRun) (SpeedSample, error) {
	reads := run.Trial.Evidence
	if reads == nil {
		td, err := ReadTrial(run.Path, ReadTrialOptions{AllowUnsealed: true})
		if err != nil {
			return SpeedSample{}, err
		}
		reads = td.Evidence
	}
	var g errGuard
	cfg, row := run.Trial.Config, run.Trial.Requests[0]
	prefix := filepath.ToSlash(guard(&g, func() (string, error) { return filepath.Rel(root, run.Path) }))
	events, _ := guard2(&g, func() ([]dict, []string, error) { return reads.CheckedJSONL("events.jsonl") })
	toRef := func(r dict, rErr error) *SpeedRef {
		if g.err != nil || rErr != nil || r == nil {
			g.err = firstErr(g.err, rErr)
			return nil
		}
		if g.err = evidence.VerifyReference(run.Path, r, reads); g.err != nil {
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
	obs := func(kind, stage string) dict {
		return guard(&g, func() (dict, error) { return reads.Observation(kind, stage, "") })
	}
	isSplash := isSplashContextSpeedConfig(cfg)
	propsStage := pick(isSplash, "pre_idle", "")
	logRef, runInputRef, tokenRef := toRef(reads.LogRef("events.jsonl")), toRef(reads.InputDocumentRef("run")), obsRef("token_budgets", "")
	identityRefs := appendOptRefs(obsRef("identity", ""), obsRef("service_properties", propsStage))
	identity, properties := obs("identity", ""), obs("service_properties", propsStage)
	if g.err != nil {
		return SpeedSample{}, g.err
	}
	ct, okCT := validCompletionTokens(row)
	contextSize := intOf(asMap(cfg["conditions"])["context_size"])
	var identityVerified, contextVerified bool
	if isSplash {
		identityVerified = verifySplashSampleIdentity(cfg, identity, properties)
		contextVerified = verifySplashSampleContext(cfg, properties, contextSize)
	} else {
		identityVerified = verifySampleIdentity(cfg, identity)
		contextVerified = verifySampleContext(cfg, row, properties, identity, contextSize)
	}
	reasons := appendConds(nil,
		condTag{!isSplash && !asBool(row["engine_build_verified"]), "engine_build_unverified"},
		condTag{asBool(run.Trial.Run["diagnostic"]), "diagnostic_not_formal_measurement"},
		condTag{!okCT || ct != ContextSpeedFixedOutputTokens || asString(row["raw_finish_reason"]) != "length", "fixed_output_unverified"},
		condTag{!identityVerified, "identity_unverified"},
	)
	fixedRefs, gen := []SpeedRef{}, asMap(cfg["generation"])
	if !isSplash {
		for _, stage := range []string{"ordinary", "stream"} {
			if !guard(&g, func() (bool, error) { return reads.HasObservation("effective_parameters", stage, "") }) {
				continue
			}
			params := asMap(obs("effective_parameters", stage)["parameters"])
			fixedRefs = append(fixedRefs, appendOptRefs(obsRef("effective_parameters", stage))...)
			for _, key := range csGenKeys {
				rec := asMap(params[key])
				if _, okNum := strictFiniteFloat(rec["effective"]); asString(rec["verification"]) != "verified" || !okNum || !deepEqualJSON(rec["effective"], gen[key]) || !deepEqualJSON(rec["requested"], gen[key]) {
					reasons = append(reasons, pick(key == "seed", "seed_support_unverified", "generation_parameters_unverified"))
				}
			}
		}
	}
	if g.err != nil {
		return SpeedSample{}, g.err
	}
	var starts, finalTimings, usage []dict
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
	if g.err != nil {
		return SpeedSample{}, g.err
	}
	if err := firstEvidenceErr(
		condTag{reqRef == nil || !deepEqualJSON(asMap(rawReqRef["member"])["request_id"], row["request_id"]), "context_speed_request_member_required"},
		condTag{len(finalTimings) > 1, "context_speed_ambiguous_final_timing"},
	); err != nil {
		return SpeedSample{}, err
	}
	var finalTiming *speedFinalTiming
	if len(finalTimings) == 1 {
		ev := finalTimings[0]
		seq, okSeq := strictInt(ev["seq"])
		if !okSeq || seq < 1 || int(seq) > len(events) || !deepEqualJSON(events[seq-1], ev) ||
			ev["run_id"] != run.Trial.Run["run_id"] || ev["trial_id"] != run.Trial.Run["trial_id"] || ev["experiment_id"] != run.Trial.Run["experiment_id"] {
			return SpeedSample{}, evidence.NewEvidenceError("context_speed_timing_binding_mismatch")
		}
		ft := speedFinalTiming{EventSeq: seq, File: deref(logRef)}
		if rawRec, mErr := canonicaljson.MarshalCompact(ev["data"]); mErr == nil {
			_ = json.Unmarshal(rawRec, &ft.Record)
		}
		finalTiming = &ft
	}
	if len(fixedRefs) == 0 {
		fixedRefs = appendOptRefs(reqRef, logRef)
	}
	var token dict
	if asBool(row["engine_build_verified"]) {
		budgets := obs("token_budgets", "")
		counts := guard(&g, func() (map[string]dict, error) {
			return BindTokenCounts([]string{asString(row["case_id"])}, budgets, ContextSpeedFixedOutputTokens)
		})
		if g.err != nil {
			return SpeedSample{}, g.err
		}
		token = counts[asString(row["case_id"])]
	}
	actualPtr := intPtrOf(token["actual_input_tokens"])
	var u0 dict
	if len(usage) == 1 {
		u0 = usage[0]
	}
	if isSplash {
		if pt, ok := splashConsistentUsagePromptTokens(usage); ok {
			actualPtr = &pt
			token = dict{"actual_input_tokens": pt}
		} else {
			reasons = append(reasons, "input_token_mismatch")
		}
	} else if pt, ok := strictInt(u0["prompt_tokens"]); len(usage) != 1 || asString(u0["source"]) != "endpoint.usage" || actualPtr == nil || !ok || pt != *actualPtr {
		reasons = append(reasons, "input_token_mismatch")
	}
	logRefs := appendOptRefs(logRef)
	var timePtr *float64
	if finalTiming != nil && (isSplash || asBool(row["engine_build_verified"])) && asString(row["execution_state"]) == "completed" &&
		finalTiming.Record.MissingReason == nil && (isSplash || !finalTiming.Record.Speculative) && finalTiming.Record.PromptMS != nil && *finalTiming.Record.PromptMS > 0 {
		timePtr = ptr(*finalTiming.Record.PromptMS / 1000.0)
	}
	rates := timing.EngineRates(row)
	rateCol := func(code string) SpeedValue[float64] {
		r := asMap(rates[code])
		if f, ok := strictFiniteFloat(r["value"]); r["value"] != nil && ok {
			return speedVal(&f, "", logRefs)
		}
		return speedVal[float64](nil, asString(r["reason"]), nil)
	}
	var cohortPtr *string
	if identityVerified && contextVerified && len(token) > 0 && len(reasons) == 0 {
		cohortPtr = strPtr(contextSpeedCohortForEngine(cfg, asMap(identity["environment"]), token, properties))
	}
	sha, hasManifest := reads.Reads().Hashes()["manifest.json"]
	promptRefs := appendOptRefs(tokenRef)
	if isSplash {
		promptRefs = logRefs
	}
	s := SpeedSample{
		TrialID: asString(trial["trial_id"]), RepeatIndex: int(intOf(trial["repeat_index"])), CaseID: asString(row["case_id"]),
		Run:       &SpeedRunRef{Path: prefix, RunID: asString(run.Trial.Run["run_id"]), Inputs: deref(runInputRef), ManifestSHA256: valPtr(sha, hasManifest), Integrity: pick(reads.Manifest() != nil, "sealed", "unsealed")},
		RequestID: strPtr(row["request_id"]), ExecutionState: asString(row["execution_state"]),
		ErrorCategory: strPtr(row["error_category"]), StopReason: speedVal(strPtr(run.Trial.Summary["stop_reason"]), "unknown", logRefs),
		Columns: SpeedColumns{
			Context:      speedVal(valPtr(contextSize, contextVerified), "context_unverified", pick(contextVerified, identityRefs, nil)),
			PromptLength: speedVal(actualPtr, "actual_input_unknown", pick(actualPtr != nil, promptRefs, nil)),
			Time:         speedVal(timePtr, "final_timing_unqualified", pick(timePtr != nil, logRefs, nil)),
			Prefill:      rateCol("L06"), Decode: rateCol("L07"),
		},
		Proof: SpeedProof{Identity: identityRefs, TokenBudget: tokenRef, Request: reqRef, FinalTiming: finalTiming, FixedOutput: fixedRefs},
	}
	s.Measurement.Reasons, s.Measurement.CohortSHA256 = reasons, cohortPtr
	return s, nil
}

func emptyContextSpeedSample(trial dict) SpeedSample {
	caseID := ""
	if co := stringSlice(trial["case_order"]); len(co) > 0 {
		caseID = co[0]
	}
	mi, mf := speedVal[int64](nil, "not_executed", nil), speedVal[float64](nil, "not_executed", nil)
	s := SpeedSample{
		TrialID: asString(trial["trial_id"]), RepeatIndex: int(intOf(trial["repeat_index"])), CaseID: caseID, ExecutionState: "not_executed",
		StopReason: speedVal[string](nil, "unknown", nil),
		Columns:    SpeedColumns{Context: mi, PromptLength: mi, Time: mf, Prefill: mf, Decode: mf},
		Proof:      SpeedProof{Identity: []SpeedRef{}, FixedOutput: []SpeedRef{}},
	}
	s.Measurement.Reasons = []string{}
	return s
}

func speedVal[T any](val *T, reason string, refs []SpeedRef) SpeedValue[T] {
	return SpeedValue[T]{Value: val, MissingReason: valPtr(firstStr(reason, "unknown"), val == nil), EvidenceRefs: nonNilSlice(refs)}
}

func speedSampleReasons(s SpeedSample, selectedContext int64) []string {
	return speedSampleReasonsForEngine(s, selectedContext, false)
}

func speedSampleReasonsForEngine(s SpeedSample, selectedContext int64, isSplash bool) []string {
	actual := s.Columns.PromptLength.Value
	reasons := appendConds(nil,
		condTag{s.ExecutionState != "completed", "request_not_completed"},
		condTag{s.Run == nil || s.Run.Integrity != "sealed", "sealed_run_required"},
		condTag{s.RequestID == nil, "request_missing"},
		condTag{len(s.Proof.Identity) == 0, "identity_evidence_missing"},
		condTag{!isSplash && s.Proof.TokenBudget == nil, "token_budget_evidence_missing"},
		condTag{s.Proof.Request == nil, "request_evidence_missing"},
		condTag{len(s.Proof.FixedOutput) == 0, "fixed_output_evidence_missing"},
		condTag{s.Columns.Context.Value == nil || *s.Columns.Context.Value != selectedContext, "context_unverified"},
		condTag{actual == nil, "actual_input_unknown"},
		condTag{actual != nil && *actual > selectedContext-ContextSpeedFixedOutputTokens, "context_budget_exceeded"},
	)
	if ft := s.Proof.FinalTiming; ft == nil {
		reasons = append(reasons, "final_timing_missing")
	} else {
		rec := ft.Record
		allowSpec := isSplash && rec.Definition == timing.SplashDefinition
		reasons = appendConds(reasons,
			condTag{!rec.Final || (!allowSpec && rec.Speculative) || rec.MissingReason != nil, "final_timing_unqualified"},
			condTag{rec.CacheN == nil || *rec.CacheN != 0, "cold_cache_unproven"},
			condTag{actual == nil || rec.PromptN == nil || rec.CacheN == nil || *rec.PromptN > math.MaxInt64-*rec.CacheN || *rec.PromptN+*rec.CacheN != *actual, "input_token_mismatch"},
			condTag{rec.PredictedN == nil || *rec.PredictedN != ContextSpeedFixedOutputTokens, "fixed_output_not_reached"},
		)
	}
	return appendConds(reasons, condTag{s.Columns.Time.Value == nil || s.Columns.Prefill.Value == nil || s.Columns.Decode.Value == nil, "metric_missing"})
}

func speedAggregateReasons(samples []SpeedSample) []string {
	cohortUnk := slices.ContainsFunc(samples, func(s SpeedSample) bool { return s.Measurement.CohortSHA256 == nil })
	cohortMis := !cohortUnk && (len(samples) == 0 || slices.ContainsFunc(samples[1:], func(s SpeedSample) bool { return *s.Measurement.CohortSHA256 != *samples[0].Measurement.CohortSHA256 }))
	sameI64 := func(get func(SpeedSample) *int64) bool {
		return len(samples) > 0 && get(samples[0]) != nil && !slices.ContainsFunc(samples, func(s SpeedSample) bool { v := get(s); return v == nil || *v != *get(samples[0]) })
	}
	return appendConds(nil,
		condTag{slices.ContainsFunc(samples, func(s SpeedSample) bool { return !s.Measurement.Valid }), "five_valid_samples_required"},
		condTag{cohortUnk, "cohort_unknown"}, condTag{cohortMis, "cohort_mismatch"},
		condTag{!sameI64(func(s SpeedSample) *int64 { return s.Columns.Context.Value }), "aggregate_context_mismatch"},
		condTag{!sameI64(func(s SpeedSample) *int64 { return s.Columns.PromptLength.Value }), "aggregate_prompt_length_mismatch"},
	)
}

func buildSpeedSummary(samples []SpeedSample) *SpeedSummary {
	var ctxRefs, promptRefs []SpeedRef
	for _, s := range samples {
		ctxRefs, promptRefs = append(ctxRefs, s.Columns.Context.EvidenceRefs...), append(promptRefs, s.Columns.PromptLength.EvidenceRefs...)
	}
	statsOf := func(get func(SpeedSample) float64) SpeedStatistics {
		cp := mapSlice(samples, get)
		sort.Float64s(cp)
		mid := len(cp) / 2
		return SpeedStatistics{Median: pick(len(cp)%2 == 0, (cp[max(0, mid-1)]+cp[mid])/2.0, cp[mid]), Min: cp[0], Max: cp[len(cp)-1]}
	}
	sum := &SpeedSummary{TrialIDs: mapSlice(samples, func(s SpeedSample) string { return s.TrialID })}
	sum.Columns.Context = speedVal(samples[0].Columns.Context.Value, "unknown", ctxRefs)
	sum.Columns.PromptLength = speedVal(samples[0].Columns.PromptLength.Value, "unknown", promptRefs)
	sum.Columns.Time = statsOf(func(s SpeedSample) float64 { return *s.Columns.Time.Value })
	sum.Columns.Prefill = statsOf(func(s SpeedSample) float64 { return *s.Columns.Prefill.Value })
	sum.Columns.Decode = statsOf(func(s SpeedSample) float64 { return *s.Columns.Decode.Value })
	return sum
}

func buildSpeedSource(root string, plan, workload dict) (SpeedSource, error) {
	bindings := asMapSlice(plan["runtime_bindings"])
	if len(bindings) == 0 {
		return SpeedSource{}, evidence.NewEvidenceError("plan_runtime_bindings_missing")
	}
	var refs [4]SpeedRef
	for i, rel := range [4]string{"batch.json", "frozen-plan/plan.json", "frozen-plan/" + asString(asMap(bindings[0]["config"])["path"]), "frozen-plan/" + asString(asMap(workload["bundle"])["path"])} {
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

func isSplashContextSpeedConfig(cfg dict) bool {
	eng := asMap(cfg["engine"])
	if asString(eng["adapter"]) != evidence.LocalAdapter {
		return false
	}
	caps, ok := engine.CapabilitiesOf(asString(eng["family"]))
	return ok && caps.UsesLocalContextSpeed
}

func splashConsistentUsagePromptTokens(usage []dict) (int64, bool) {
	if len(usage) == 0 {
		return 0, false
	}
	var want int64
	for i, u := range usage {
		pt, ok := strictInt(u["prompt_tokens"])
		if asString(u["source"]) != "endpoint.usage" || !ok || pt <= 0 {
			return 0, false
		}
		if i == 0 {
			want = pt
		} else if pt != want {
			return 0, false
		}
	}
	return want, true
}

func splashContextSpeedRelease(runs []*BatchRun) string {
	for _, r := range runs {
		if r == nil || r.Trial == nil || r.Trial.Evidence == nil {
			continue
		}
		if props, err := r.Trial.Evidence.Observation("service_properties", "pre_idle", ""); err == nil {
			if ver := asString(asMap(props["service"])["version"]); ver != "" {
				return ver
			}
		}
	}
	return "splash"
}

func splashContextSpeedBinarySHA256(runs []*BatchRun) *string {
	for _, r := range runs {
		if r == nil || r.Trial == nil || r.Trial.Evidence == nil {
			continue
		}
		ident, err := r.Trial.Evidence.Observation("identity", "", "")
		if err != nil {
			continue
		}
		for _, cand := range []any{
			asMap(asMap(asMap(ident["local_engine"])["binding"])["service"])["executable_sha256"],
			asMap(ident["process"])["executable_sha256"],
		} {
			if sha := asString(cand); IsHex(sha, 64) {
				return &sha
			}
		}
	}
	return nil
}

func parseSplashStatusFromProperties(properties dict) dict {
	raw, ok := asMap(asMap(asMap(properties["observation"])["endpoints"])["/status"])["body"].(string)
	if !ok || raw == "" {
		return nil
	}
	parsed, err := canonicaljson.ParseStrict([]byte(raw))
	if err != nil {
		return nil
	}
	return asMap(parsed)
}

func verifySplashSampleIdentity(cfg, identity, properties dict) bool {
	if identity == nil || properties == nil {
		return false
	}
	svc := asMap(properties["service"])
	svcCaps, okSvc := engine.CapabilitiesOf(asString(svc["engine"]))
	if !okSvc || !svcCaps.UsesLocalContextSpeed || asString(svc["version"]) == "" {
		return false
	}
	files, model, eng := indexMapsBy(asMapSlice(identity["files"]), "path"), asMap(cfg["model"]), asMap(cfg["engine"])
	tplPath, okTP := model["template_path"].(string)
	tplSHA, okTH := model["template_sha256"].(string)
	return okTP && okTH && asMap(files[tplPath])["sha256"] == tplSHA && IsHex(eng["installation_sha256"], 64)
}

func verifySplashSampleContext(cfg, properties dict, contextSize int64) bool {
	status := parseSplashStatusFromProperties(properties)
	if status == nil || !asBool(status["ready"]) {
		return false
	}
	maxCtx, okCtx := strictInt(status["maximum_context_tokens"])
	if !okCtx {
		maxCtx, okCtx = strictInt(asMap(status["capabilities"])["max_context_tokens"])
	}
	if !okCtx || maxCtx != contextSize {
		return false
	}
	mp := asMap(status["memory_plan"])
	localPath, okLP := asMap(cfg["model"])["local_path"].(string)
	if !okLP || asString(asMap(mp["model"])["model_name"]) != localPath {
		return false
	}
	if bw, okBW := strictInt(asMap(mp["budget"])["maximum_batch_width"]); okBW && bw != 1 {
		return false
	}
	return true
}

func verifySampleIdentity(cfg, identity dict) bool {
	if asString(identity["verification"]) != "verified" {
		return false
	}
	files, model, eng := indexMapsBy(asMapSlice(identity["files"]), "path"), asMap(cfg["model"]), asMap(cfg["engine"])
	matchFile := func(m dict, pKey, hKey string) bool {
		p, okP := m[pKey].(string)
		h, okH := m[hKey].(string)
		return okP && okH && asMap(files[p])["sha256"] == h
	}
	return matchFile(model, "template_path", "template_sha256") && matchFile(eng, "binary_path", "binary_sha256")
}

func verifySampleContext(cfg, row, properties, identity dict, contextSize int64) bool {
	model := asMap(cfg["model"])
	localPath, okLP := model["local_path"].(string)
	tplBinding, ok := identity["template_identity"].(dict)
	return asBool(row["engine_build_verified"]) && deepEqualJSON(properties["total_slots"], int64(1)) &&
		deepEqualJSON(asMap(properties["default_generation_settings"])["n_ctx"], contextSize) && okLP &&
		asString(properties["model_path"]) == localPath && (identity["template_identity"] == nil || ok) && MatchesTemplate(model, properties, tplBinding)
}

func contextSpeedCohort(cfg, environment, token dict) string {
	return contextSpeedCohortForEngine(cfg, environment, token, nil)
}

func contextSpeedCohortForEngine(cfg, environment, token, properties dict) string {
	pickKnown := func(src dict, keys []string) (dict, bool) {
		out := make(dict, len(keys))
		for _, k := range keys {
			v := src[k]
			if s, ok := v.(string); v == nil || (ok && strIn(s, "", "unknown", "not_observed", "unavailable")) {
				return nil, false
			}
			out[k] = v
		}
		return out, true
	}
	hw, ok := pickKnown(environment, csHWKeys)
	if !ok {
		return ""
	}
	gpu, engCfg := asMap(environment["gpu"]), asMap(cfg["engine"])
	backend := asString(engCfg["backend"])
	if backend == "cpu" {
		hw["gpu"] = dict{"backend": "not_used"}
	} else {
		rawDevs, okD := toAnySlice(gpu["devices"])
		if asString(gpu["backend"]) != backend || !okD || len(rawDevs) == 0 {
			return ""
		}
		keys := pick(backend == "cuda", []string{"index", "name", "driver_version", "memory_total_bytes"}, []string{"name", "metal_supported"})
		devices := make([]dict, 0, len(rawDevs))
		for _, item := range rawDevs {
			dm, okM := item.(dict)
			rec, okRec := pickKnown(dm, keys)
			if !okM || !okRec {
				return ""
			}
			devices = append(devices, rec)
		}
		hw["gpu"] = dict{"backend": backend, "devices": devices}
	}
	modelCfg := asMap(cfg["model"])
	timingDef := timing.Definition
	engID := dict{"adapter": engCfg["adapter"], "release": engCfg["release"], "binary_sha256": engCfg["binary_sha256"], "backend": engCfg["backend"], "startup_args": engCfg["startup_args"]}
	if isSplashContextSpeedConfig(cfg) {
		timingDef = timing.SplashDefinition
		engID = dict{"adapter": engCfg["adapter"], "family": engCfg["family"], "release": asString(asMap(properties["service"])["version"]), "installation_sha256": engCfg["installation_sha256"], "backend": engCfg["backend"], "startup_args": engCfg["startup_args"]}
	}
	dig, _ := canonicaljson.Digest(dict{
		"definition": timingDef, "hardware": hw, "device": cfg["device"],
		"model":      dict{"local_path": modelCfg["local_path"], "template_sha256": modelCfg["template_sha256"]},
		"engine":     engID,
		"conditions": cfg["conditions"], "generation": cfg["generation"], "input": token, "output_mode": "strict_fixed_length",
	}, true)
	return dig
}

func validateSpeedSampleBinding(s SpeedSample, t, plan dict, runs map[string]dict) error {
	tRep, okT := strictInt(t["repeat_index"])
	if ord := stringSlice(t["case_order"]); s.TrialID != asString(t["trial_id"]) || !okT || int64(s.RepeatIndex) != tRep || len(ord) != 1 || ord[0] != s.CaseID {
		return &ContractError{Field: "context_speed_result", Reason: "source_trial_mismatch"}
	}
	if s.Run == nil {
		return nil
	}
	run := runs[s.Run.RunID]
	if run == nil {
		return &ContractError{Field: "context_speed_result", Reason: "source_run_missing"}
	}
	if err := validateCSRunCore(run); err != nil {
		return err
	}
	if asString(run["run_id"]) != s.Run.RunID || asString(run["trial_id"]) != s.TrialID || !samePlanIdentity(run, plan) || asString(run["origin"]) != "measured" || asString(run["kind"]) != "run" {
		return &ContractError{Field: "context_speed_result", Reason: "source_run_mismatch"}
	}
	return nil
}

func checkSchemaV3(doc dict, kind string) error {
	if sv, ok := strictInt(asMap(doc)["schema_version"]); doc == nil || !ok || sv != SchemaVersion {
		return &ContractError{Field: kind + ".schema_version", Reason: "unsupported schema version; explicit migration required"}
	}
	return nil
}

func validateCSRunCore(run dict) error {
	if err := checkSchemaV3(run, "run"); err != nil {
		return err
	}
	if !isCSID(run["run_id"]) || !isCSID(run["trial_id"]) || !isCSID(run["experiment_id"]) || !IsHex(run["plan_sha256"], 64) ||
		!validDefVersions(run["definition_versions"]) || !strIn(asString(run["origin"]), "measured", "migrated") || !strIn(asString(run["kind"]), "run", "check") {
		return &ContractError{Field: "run", Reason: "invalid run identity"}
	}
	if rawRel, ok := run["relation"]; ok {
		rel, isStr := rawRel.(string)
		parent, resumed := run["parent_run_id"], stringSlice(run["resumed_case_ids"])
		if !isStr || !csRunRelations[rel] || (rel != "initial") != (parent != nil) || parent == run["run_id"] || (len(resumed) > 0) != (rel == "resume") || hasDupStrings(resumed) {
			return &ContractError{Field: "run", Reason: "invalid run lineage"}
		}
	}
	return nil
}

func isCSID(v any) bool { s, ok := v.(string); return ok && csIdentifierRe.MatchString(s) }
func validDefVersions(v any) bool {
	m := asMap(v)
	return len(m) == 3 && !anyEmptyStr(m, "measurement", "scoring", "comparison")
}
