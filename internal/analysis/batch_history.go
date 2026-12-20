package analysis

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

const (
	ComparisonHistoryIdentityError = "comparison_history_identity_error"
	ComparisonUnplannedTrial       = "comparison_unplanned_trial"
	ComparisonRunPlanMismatch      = "run_plan_mismatch"
	ComparisonDuplicateAttempt     = "comparison_duplicate_trial_attempt"
)

var (
	runAllowedKeys = map[string]bool{
		"schema_version": true, "run_id": true, "kind": true, "execution_mode": true,
		"origin": true, "experiment_id": true, "trial_id": true, "plan_sha256": true,
		"parent_run_id": true, "relation": true, "tool_version": true, "tool_source_sha256": true,
		"implementation_identity": true, "definition_versions": true, "resumed_case_ids": true, "diagnostic": true,
	}
	selectionAllowedKeys = map[string]bool{
		"schema_version": true, "run_id": true, "trial_id": true, "case_ids": true,
		"scorer_sha256": true, "config_sha256": true, "bundle_sha256": true, "parent_events_sha256": true,
	}
	rejectionClassifications = map[string]bool{
		ComparisonHistoryIdentityError: true, ComparisonUnplannedTrial: true,
		ComparisonRunPlanMismatch: true, ComparisonDuplicateAttempt: true,
	}
)

type BatchHistoryOptions struct{ FullVerification, RetainBinding bool }

type BatchRun struct {
	Path                 string
	Trial                *TrialData
	ServiceBinding       map[string]any
	ServiceBindingSealed bool
}

type BatchHistoryResult struct {
	Root        string
	Metadata    map[string]any
	Runs        []*BatchRun
	Trials      []*TrialData
	Diagnostics []map[string]any
}

func ImmutableConfig(cfg map[string]any) map[string]any {
	if cfg == nil {
		return nil
	}
	copied, _ := deepCopyAny(cfg).(map[string]any)
	delete(copied, "endpoint")
	if eng := asMap(copied["engine"]); eng != nil {
		if rawArgs, ok := eng["startup_args"]; ok {
			args, out := stringSlice(rawArgs), []string{}
			for i := 0; i < len(args); i++ {
				if args[i] == "--host" || args[i] == "--port" || args[i] == "-p" {
					i++
				} else if !strings.HasPrefix(args[i], "--host=") && !strings.HasPrefix(args[i], "--port=") && !strings.HasPrefix(args[i], "-p=") {
					out = append(out, args[i])
				}
			}
			eng["startup_args"] = out
		}
	}
	if bnd := asMap(copied["bundle"]); bnd != nil {
		delete(bnd, "path")
	}
	return copied
}

func BatchHistory(ctx context.Context, batchRoot string, frozen *config.FrozenPlan, opts BatchHistoryOptions) (*BatchHistoryResult, error) {
	return loadBatchHistory(ctx, batchRoot, frozen, opts, false)
}

func HistoryDiagnostics(ctx context.Context, batchRoot string, frozen *config.FrozenPlan, opts ...BatchHistoryOptions) (*BatchHistoryResult, error) {
	o := BatchHistoryOptions{FullVerification: true, RetainBinding: true}
	if len(opts) > 0 {
		o.FullVerification = opts[0].FullVerification
	}
	return loadBatchHistory(ctx, batchRoot, frozen, o, true)
}

func VerifyBatch(ctx context.Context, batchRoot string) (map[string]any, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	resolved, err := evidence.ResolvePath(batchRoot)
	if err != nil {
		return nil, false, err
	}
	planFile, err := evidence.LocalFile(resolved, "frozen-plan/plan.json")
	if err != nil {
		return nil, false, err
	}
	frozen, err := config.ReadFrozenPlan(planFile)
	if err != nil {
		return nil, false, err
	}
	hist, err := BatchHistory(ctx, resolved, frozen, BatchHistoryOptions{FullVerification: true})
	if err != nil {
		return nil, false, err
	}
	if err := evidence.ValidateBatchEnvelope(hist.Metadata, asString(frozen.Plan["plan_sha256"])); err != nil {
		return nil, false, err
	}
	trials, seen, allVer, allComp := make([]map[string]any, 0, len(hist.Runs)), map[string]bool{}, len(hist.Runs) > 0, true
	for _, r := range hist.Runs {
		sealed, integ := r.Trial.ManifestSealed, "unsealed"
		if sealed {
			integ = "sealed"
		}
		trials = append(trials, map[string]any{
			"verified": sealed, "sealed": sealed, "integrity": integ, "semantic_validation": true,
			"execution_completeness": r.Trial.Summary["completeness"], "stop_reason": r.Trial.Summary["stop_reason"],
			"run_id": r.Trial.Run["run_id"], "summary": r.Trial.Summary, "requests": nonNilMapSlice(r.Trial.Requests),
		})
		seen[asString(r.Trial.Run["trial_id"])] = true
		allVer, allComp = allVer && sealed, allComp && asString(r.Trial.Summary["completeness"]) == "complete"
	}
	planTrials, missing := asMapSlice(frozen.Plan["trials"]), []string{}
	for _, t := range planTrials {
		if tid := asString(t["trial_id"]); !seen[tid] {
			missing = append(missing, tid)
		}
	}
	slices.Sort(missing)
	execComp := "incomplete"
	if len(missing) == 0 && allComp {
		execComp = "complete"
	}
	return map[string]any{
		"verified": allVer, "sealed": false, "integrity": "frozen_inputs_and_trial_seals", "semantic_validation": true,
		"execution_completeness": execComp, "trials": trials, "planned_trials": len(planTrials), "missing_trials": missing,
	}, allVer, nil
}

type runRead struct {
	path, code, trialID, runID, classification, detail string
	hasTrialID, hasRunID                               bool
	data                                               *BatchRun
	err                                                error
}

func loadBatchHistory(ctx context.Context, batchRoot string, frozen *config.FrozenPlan, opts BatchHistoryOptions, diagMode bool) (*BatchHistoryResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if frozen == nil || frozen.Plan == nil {
		return nil, evidence.NewEvidenceError("invalid_frozen_plan")
	}
	resolved, err := evidence.ResolvePath(batchRoot)
	if err != nil {
		return nil, err
	}
	batchFile, err := evidence.LocalFile(resolved, "batch.json")
	if err != nil {
		return nil, err
	}
	meta, err := evidence.ReadJSONObject(batchFile)
	if err != nil {
		return nil, err
	}
	if err := evidence.ValidateBatchEnvelope(meta, ""); err != nil {
		return nil, err
	}
	runsDir, err := evidence.LocalFile(resolved, "runs")
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(runsDir)
	if err != nil {
		return nil, err
	}
	planTrials := asMapSlice(frozen.Plan["trials"])
	planned, trialOrder := make(map[string]map[string]any, len(planTrials)), make([]string, len(planTrials))
	for i, t := range planTrials {
		tid := asString(t["trial_id"])
		trialOrder[i], planned[tid] = tid, t
	}

	diagnostics := []map[string]any{}
	onError := func(o runRead) error {
		if !diagMode {
			if o.err != nil {
				return o.err
			}
			return evidence.NewEvidenceError(o.code)
		}
		reason := o.classification
		if reason == "" {
			reason = o.code
		}
		if !rejectionClassifications[reason] {
			reason = ComparisonHistoryIdentityError
		}
		var tid, rid, errObj, detail any
		if o.hasTrialID {
			tid = o.trialID
		}
		if o.hasRunID {
			rid = o.runID
		}
		if o.err != nil {
			errObj = map[string]any{"reason": o.err.Error()}
		}
		if o.detail != "" {
			detail = o.detail
		} else if o.code != "" {
			detail = o.code
		}
		diagnostics = append(diagnostics, map[string]any{"reason": reason, "path": o.path, "trial_id": tid, "run_id": rid, "error": errObj, "detail": detail})
		return nil
	}

	byID, groups, seen, reportedDups := map[string]*BatchRun{}, make(map[string][]*BatchRun, len(planTrials)), map[string]runRead{}, map[string]bool{}
	registerID := func(id runRead) (bool, error) {
		if !id.hasRunID {
			return false, nil
		}
		prev, exists := seen[id.runID]
		if !exists {
			seen[id.runID] = id
			return false, nil
		}
		report := []runRead{id}
		if !reportedDups[id.runID] {
			reportedDups[id.runID], report = true, []runRead{prev, id}
		}
		for _, item := range report {
			rm := map[string]any{"run_id": item.runID}
			if item.hasTrialID {
				rm["trial_id"] = item.trialID
			}
			if err := onError(rejectedRead(item.path, "batch_run_identity_mismatch", rm, ComparisonDuplicateAttempt, "duplicate_run_id")); err != nil {
				return true, err
			}
		}
		return true, nil
	}

	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := filepath.Join(runsDir, e.Name())
		outcome, rErr := readBatchRun(p, frozen.Plan, frozen.Workloads, meta, planned, opts)
		if rErr != nil {
			if ident := failureIdentity(p, frozen.Plan, planned); ident != nil {
				ident.err = rErr
				if ident.classification == ComparisonHistoryIdentityError && rErr.Error() != "" {
					ident.detail = rErr.Error()
				}
				outcome = *ident
			} else {
				outcome = runRead{path: p, err: rErr}
			}
		} else if outcome.code == "" && outcome.err == nil && outcome.data == nil {
			outcome = runRead{path: p, err: evidence.NewEvidenceError("invalid_run_projection")}
		}
		if outcome.code != "" || outcome.err != nil {
			if _, err := registerID(outcome); err != nil {
				return nil, err
			}
			if err := onError(outcome); err != nil {
				return nil, err
			}
			continue
		}
		rid, tid := asString(outcome.data.Trial.Run["run_id"]), asString(outcome.data.Trial.Run["trial_id"])
		dup, err := registerID(runRead{path: p, runID: rid, trialID: tid, hasRunID: true, hasTrialID: true})
		if err != nil {
			return nil, err
		}
		if !dup {
			byID[rid], groups[tid] = outcome.data, append(groups[tid], outcome.data)
		}
	}

	ordered := []*BatchRun{}
	for _, tid := range trialOrder {
		group := groups[tid]
		if len(group) == 0 {
			continue
		}
		if groupOrd, code := orderedTrialGroup(tid, group, byID); code == "" {
			ordered = append(ordered, groupOrd...)
		} else {
			cls := ComparisonHistoryIdentityError
			if code == "trial_history_has_multiple_or_missing_roots" {
				cls = ComparisonDuplicateAttempt
			}
			if err := onError(runRead{path: group[0].Path, code: code, trialID: tid, hasTrialID: true, runID: asString(group[0].Trial.Run["run_id"]), hasRunID: true, classification: cls, detail: code}); err != nil {
				return nil, err
			}
		}
	}
	trials := make([]*TrialData, len(ordered))
	for i, r := range ordered {
		trials[i] = r.Trial
	}
	return &BatchHistoryResult{resolved, meta, ordered, trials, diagnostics}, nil
}

func rejectedRead(path, code string, run map[string]any, cls, detail string) runRead {
	r := runRead{path: path, code: code, classification: cls, detail: detail}
	if r.classification == "" {
		r.classification = code
	}
	if r.detail == "" {
		r.detail = code
	}
	if tid, ok := asMap(run)["trial_id"].(string); ok {
		r.trialID, r.hasTrialID = tid, true
	}
	if rid, ok := asMap(run)["run_id"].(string); ok {
		r.runID, r.hasRunID = rid, true
	}
	return r
}

func identityClassification(run, plan map[string]any, planned map[string]map[string]any) (string, string) {
	if _, ok := planned[asString(run["trial_id"])]; !ok {
		return ComparisonUnplannedTrial, ""
	}
	exp := asMap(plan["experiment"])
	if run["plan_sha256"] != plan["plan_sha256"] || run["experiment_id"] != exp["experiment_id"] || !deepEqualJSON(run["definition_versions"], exp["definition_versions"]) {
		return ComparisonRunPlanMismatch, ComparisonRunPlanMismatch
	}
	return "", ""
}

func failureIdentity(path string, plan map[string]any, planned map[string]map[string]any) *runRead {
	resolved, err := evidence.ResolvePath(path)
	if err != nil {
		return nil
	}
	ev, err := evidence.LoadTrialEvidence(resolved, evidence.LoadOptions{AllowUnsealed: true, Projection: true})
	if err != nil || ev.LayoutVersion() != evidence.LayoutVersionV2 {
		return nil
	}
	run, err1 := ev.Input("run")
	_, err2 := ev.Input("selection")
	if err1 != nil || err2 != nil || run == nil {
		return nil
	}
	cls, detail := identityClassification(run, plan, planned)
	if cls == "" {
		cls = ComparisonHistoryIdentityError
	}
	out := rejectedRead(path, cls, run, cls, detail)
	return &out
}

func readBatchRun(path string, plan map[string]any, loaded map[string]*config.LoadedConfig, meta map[string]any, planned map[string]map[string]any, opts BatchHistoryOptions) (runRead, error) {
	if !isRegularDirNoSymlink(path) {
		return rejectedRead(path, "unexpected_batch_entry", nil, "", ""), nil
	}
	td, err := readTrialLight(path, false)
	if opts.FullVerification {
		td, err = ReadTrial(path, ReadTrialOptions{AllowUnsealed: true})
	}
	if err != nil {
		return runRead{}, err
	}
	if !validRunAndSelection(td.Run, td.Selection) {
		return runRead{}, evidence.NewEvidenceError("invalid_trial_input")
	}
	run, exp := td.Run, asMap(plan["experiment"])
	rejectWithCls := func(code string) runRead {
		cls, det := identityClassification(run, plan, planned)
		return rejectedRead(path, code, run, cls, det)
	}
	switch {
	case meta["plan_sha256"] != plan["plan_sha256"]:
		return rejectWithCls("batch_plan_identity_mismatch"), nil
	case run["plan_sha256"] != plan["plan_sha256"] || run["experiment_id"] != exp["experiment_id"] ||
		!deepEqualJSON(run["definition_versions"], exp["definition_versions"]) || planned[asString(run["trial_id"])] == nil:
		return rejectWithCls("batch_run_identity_mismatch"), nil
	case asBool(run["diagnostic"]) != asBool(meta["diagnostic"]):
		return rejectWithCls("batch_diagnostic_mode_changed"), nil
	}
	ev := td.Evidence
	if ev == nil || !opts.FullVerification {
		if ev, err = evidence.LoadTrialEvidence(path, evidence.LoadOptions{AllowUnsealed: true, Projection: true}); err != nil {
			return runRead{}, err
		}
	}
	binding, err := ev.Observation("service_binding", "prepare", "")
	if err != nil {
		return runRead{}, err
	}
	sealed := false
	if binding != nil {
		if !deepEqualJSON(binding["effective_endpoint"], td.Config["endpoint"]) {
			return rejectedRead(path, "service_binding_differs_from_execution", run, "", ""), nil
		}
		ref, err := ev.ObservationRef("service_binding", "prepare", "")
		if err != nil {
			return runRead{}, err
		}
		if ev.Manifest() != nil {
			if ref == nil || asMap(ev.Manifest()["files"])[asString(ref["path"])] == nil {
				return rejectedRead(path, "service_binding_not_sealed", run, "", ""), nil
			}
			var verifyEv *evidence.TrialEvidence
			if opts.FullVerification && !ev.Projection() {
				verifyEv = ev
			}
			if err := evidence.VerifyReference(path, ref, verifyEv); err != nil {
				return runRead{}, err
			}
			sealed = true
		}
	} else if execCnt, _ := strictInt(asMap(td.Summary["counts"])["executed"]); execCnt != 0 || ev.Manifest() != nil {
		return rejectedRead(path, "service_binding_missing", run, "", ""), nil
	}
	base := loaded[asString(planned[asString(run["trial_id"])]["workload_id"])]
	if base == nil || !deepEqualJSON(ImmutableConfig(td.Config), ImmutableConfig(base.Config)) || !deepEqualJSON(td.Bundle, base.Bundle) {
		return rejectedRead(path, "batch_frozen_inputs_changed", run, "", ""), nil
	}
	rec := &BatchRun{Path: path, Trial: td}
	if opts.RetainBinding {
		if sealed {
			rec.ServiceBinding = binding
		}
		rec.ServiceBindingSealed = sealed
	}
	return runRead{path: path, data: rec}, nil
}

func orderedTrialGroup(tid string, group []*BatchRun, byID map[string]*BatchRun) ([]*BatchRun, string) {
	var roots []*BatchRun
	for _, d := range group {
		if asString(d.Trial.Run["relation"]) != "resume" {
			roots = append(roots, d)
		}
	}
	if len(roots) != 1 {
		return nil, "trial_history_has_multiple_or_missing_roots"
	}
	ordered, visited, cur := make([]*BatchRun, 0, len(group)), map[string]bool{}, roots[0]
	for cur != nil {
		rid := asString(cur.Trial.Run["run_id"])
		if visited[rid] {
			return nil, "cyclic_resume_history"
		}
		visited[rid] = true
		if cur.Trial.Run["parent_run_id"] != nil {
			parent := byID[asString(cur.Trial.Run["parent_run_id"])]
			if parent == nil || !parent.Trial.HasEventsSHA256 || asString(cur.Trial.Selection["parent_events_sha256"]) != parent.Trial.EventsSHA256 {
				return nil, "parent_events_changed_or_missing"
			}
			if asString(cur.Trial.Run["relation"]) == "resume" {
				var expected []string
				for _, req := range parent.Trial.Requests {
					if asString(req["execution_state"]) == "not_executed" {
						expected = append(expected, asString(req["case_id"]))
					}
				}
				if asString(parent.Trial.Run["trial_id"]) != tid || !slices.Equal(stringSlice(cur.Trial.Selection["case_ids"]), expected) {
					return nil, "resume_replaces_attempted_cases"
				}
			}
		}
		var children []*BatchRun
		for _, d := range group {
			if d.Trial.Run["parent_run_id"] != nil && asString(d.Trial.Run["parent_run_id"]) == rid {
				children = append(children, d)
			}
		}
		if len(children) > 1 {
			return nil, "branched_resume_history"
		}
		ordered, cur = append(ordered, cur), nil
		if len(children) == 1 {
			cur = children[0]
		}
	}
	if len(visited) != len(group) {
		return nil, "disconnected_resume_history"
	}
	return ordered, ""
}

func isRegularDirNoSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}

func validRunAndSelection(run, sel map[string]any) bool {
	if validateCSRunCore(run) != nil || checkSchemaV3(sel, "selection") != nil || len(sel) != len(selectionAllowedKeys) {
		return false
	}
	for k := range run {
		if !runAllowedKeys[k] {
			return false
		}
	}
	for k := range sel {
		if !selectionAllowedKeys[k] {
			return false
		}
	}
	em, okEM := run["execution_mode"].(string)
	tv, okTV := run["tool_version"].(string)
	_, okDiag := run["diagnostic"].(bool)
	_, hasRel := run["relation"]
	_, hasPar := run["parent_run_id"]
	resumed, okRes := toAnySlice(run["resumed_case_ids"])
	srcVal, hasSrc := run["tool_source_sha256"]
	implVal, hasImpl := run["implementation_identity"]
	rawIDs, okIDs := toAnySlice(sel["case_ids"])
	return okEM && (em == "single" || em == "experiment") && okTV && tv != "" && okDiag && hasRel && hasPar && okRes &&
		!slices.ContainsFunc(resumed, func(v any) bool { return !isCSID(v) }) && (run["parent_run_id"] == nil || isCSID(run["parent_run_id"])) &&
		(hasSrc || hasImpl) && (!hasSrc || IsHex(srcVal, 64)) && (!hasImpl || asMap(implVal) != nil) &&
		isCSID(sel["run_id"]) && isCSID(sel["trial_id"]) && IsHex(sel["scorer_sha256"], 64) && IsHex(sel["config_sha256"], 64) && IsHex(sel["bundle_sha256"], 64) &&
		(sel["parent_events_sha256"] == nil || IsHex(sel["parent_events_sha256"], 64)) && okIDs && len(rawIDs) > 0 &&
		!slices.ContainsFunc(rawIDs, func(v any) bool { return !isCSID(v) }) && !hasDupStrings(stringSlice(rawIDs))
}
