package config

import (
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"inferyard/internal/evidence"
)

func checkSchemaVer(data map[string]any, root string) error {
	if sv, ok := asInt64(asMapOrEmpty(data)["schema_version"]); data == nil || !isStrictInt(data["schema_version"]) || !ok || sv != SchemaVersion {
		return planContractErr(root+".schema_version", "unsupported schema version; explicit migration required")
	}
	return nil
}

func validateExperimentDocument(data map[string]any) error {
	if err := checkSchemaVer(data, "experiment"); err != nil {
		return err
	}
	var doc strictExperimentDoc
	if err := decodeStrictDoc(data, &doc, "experiment"); err != nil {
		return err
	}
	return checkExperiment(&doc, data)
}

func validatePlanDocument(data map[string]any) error {
	if err := checkSchemaVer(data, "plan"); err != nil {
		return err
	}
	var doc strictPlanDoc
	if err := decodeStrictDoc(data, &doc, "plan"); err != nil {
		return err
	}
	expMap, _ := asMap(data["experiment"])
	if !okHex(doc.PlanSHA256) || doc.Experiment == nil || doc.RuntimeBindings == nil || doc.Trials == nil || len(*doc.Trials) == 0 ||
		doc.RequestLimit == nil || *doc.RequestLimit < 1 || doc.RequestBudgetSeconds == nil || !(*doc.RequestBudgetSeconds > 0) ||
		doc.TotalBudgetSeconds == nil || !(*doc.TotalBudgetSeconds > 0) || doc.Limitations == nil || slices.Contains(*doc.Limitations, "") {
		return planContractErr("plan", "missing or invalid plan field")
	}
	if err := checkExperiment(doc.Experiment, expMap); err != nil {
		return err
	}
	exp := doc.Experiment
	if exp.Profile != nil && *exp.Profile == ContextSpeedProfile {
		if len(*doc.Trials) != 5 {
			return planContractErr("plan.trials", "context speed requires frozen repeat order")
		}
		for i, tr := range *doc.Trials {
			if tr.RepeatIndex == nil || *tr.RepeatIndex != int64(i) {
				return planContractErr("plan.trials", "context speed requires frozen repeat order")
			}
		}
	}
	workloads := make(map[string]*strictWorkloadDoc, len(*exp.Workloads))
	for i := range *exp.Workloads {
		w := &(*exp.Workloads)[i]
		workloads[*w.WorkloadID] = w
	}
	bIDs, bSet := make([]string, len(*doc.RuntimeBindings)), map[string]bool{}
	for i, b := range *doc.RuntimeBindings {
		if !okIdent(b.WorkloadID) || !okStr(b.SourceDirectory) || !okRef(b.Config) {
			return planContractErr("plan.runtime_bindings", "invalid binding")
		}
		bIDs[i], bSet[*b.WorkloadID] = *b.WorkloadID, true
		if err := evidence.ValidateArtifactReference(map[string]any{"path": *b.Config.Path, "sha256": *b.Config.SHA256}, "plan.runtime_bindings.config"); err != nil {
			return err
		}
		if o := *b.SourceDirectory; !strings.HasPrefix(o, "/") && !isWindowsAbsPath(o) && !path.IsAbs(o) {
			return planContractErr("plan.runtime_bindings.source_directory", "requires absolute origin")
		}
	}
	if err := checkUniqueStrings(bIDs, "plan.runtime_bindings"); err != nil {
		return err
	}
	if len(*doc.RuntimeBindings) > 0 && len(bSet) != len(workloads) {
		return planContractErr("plan.runtime_bindings", "bindings must cover every workload")
	}
	for wid := range workloads {
		if len(*doc.RuntimeBindings) > 0 && !bSet[wid] {
			return planContractErr("plan.runtime_bindings", "bindings must cover every workload")
		}
	}
	trialIDs, repeats := make([]string, len(*doc.Trials)), make(map[string][]int64, len(workloads))
	for wid := range workloads {
		repeats[wid] = nil
	}
	var totalLimit int64
	var totalReqSec, totalAllSec float64
	for i, tr := range *doc.Trials {
		tPath := fmt.Sprintf("plan.trials[%d]", i)
		if !okIdent(tr.TrialID) || !okIdent(tr.WorkloadID) || tr.RepeatIndex == nil || *tr.RepeatIndex < 0 ||
			tr.CaseOrder == nil || len(*tr.CaseOrder) == 0 || tr.RequestLimit == nil || *tr.RequestLimit < 1 ||
			tr.RequestBudgetSeconds == nil || !(*tr.RequestBudgetSeconds > 0) ||
			tr.TotalBudgetSeconds == nil || !(*tr.TotalBudgetSeconds > 0) || tr.RequiresServiceHandoff == nil {
			return planContractErr("plan.trials", "invalid trial")
		}
		if slices.ContainsFunc(*tr.CaseOrder, func(c string) bool { return !identifierRe.MatchString(c) }) {
			return planContractErr("plan.trials.case_order", "invalid case identifier")
		}
		trialIDs[i] = *tr.TrialID
		w, exists := workloads[*tr.WorkloadID]
		if !exists {
			return planContractErr(tPath+".workload_id", "unknown workload")
		}
		repeats[*tr.WorkloadID] = append(repeats[*tr.WorkloadID], *tr.RepeatIndex)
		if err := checkUniqueStrings(*tr.CaseOrder, tPath+".case_order"); err != nil {
			return err
		}
		if !sameStringSet(*tr.CaseOrder, *w.Protocol.CaseIDs) {
			return planContractErr(tPath+".case_order", "does not match frozen case set")
		}
		if *exp.Execution.Order == "fixed" && !slices.Equal(*tr.CaseOrder, *w.Protocol.CaseIDs) {
			return planContractErr(tPath+".case_order", "fixed order changed")
		}
		limit, reqF, totF := workloadBudgetFloats(w)
		if *tr.RequestLimit != limit {
			return planContractErr(tPath+".request_limit", "inconsistent request limit")
		}
		if !mathIsClose(*tr.RequestBudgetSeconds, reqF) {
			return planContractErr(tPath+".request_budget_seconds", "inconsistent budget")
		}
		if !mathIsClose(*tr.TotalBudgetSeconds, totF) {
			return planContractErr(tPath+".total_budget_seconds", "inconsistent total budget")
		}
		totalLimit, totalReqSec, totalAllSec = totalLimit+*tr.RequestLimit, totalReqSec+*tr.RequestBudgetSeconds, totalAllSec+*tr.TotalBudgetSeconds
	}
	if err := checkUniqueStrings(trialIDs, "plan.trials"); err != nil {
		return err
	}
	for wid, indices := range repeats {
		if int64(len(indices)) != *workloads[wid].Repeats {
			return planContractErr("plan.trials", "missing or duplicate repetition")
		}
		sort.Slice(indices, func(a, b int) bool { return indices[a] < indices[b] })
		for idx, val := range indices {
			if val != int64(idx) {
				return planContractErr("plan.trials", "missing or duplicate repetition")
			}
		}
	}
	if *doc.RequestLimit != totalLimit || !mathIsClose(*doc.RequestBudgetSeconds, totalReqSec) {
		return planContractErr("plan", "totals do not match trials")
	}
	if !mathIsClose(*doc.TotalBudgetSeconds, totalAllSec) {
		return planContractErr("plan.total_budget_seconds", "totals do not match trials")
	}
	if totalLimit > *exp.Budget.MaxRequests || *doc.TotalBudgetSeconds > *exp.Budget.MaxWallSeconds {
		return planContractErr("plan", "exceeds frozen budget")
	}
	if wantHash, err := PlanHash(data); err != nil || *doc.PlanSHA256 != wantHash {
		return planContractErr("plan.plan_sha256", "content hash mismatch")
	}
	return nil
}

func workloadBudgetFloats(w *strictWorkloadDoc) (int64, float64, float64) {
	if *w.Protocol.Kind == "fixed" {
		lim := int64(len(*w.Protocol.CaseIDs))
		req := float64(lim) * *w.TimeoutSeconds
		return lim, req, req + *w.OverheadBudgetSeconds
	}
	lim := *w.Protocol.MaxRequests
	return lim, float64(lim) * *w.TimeoutSeconds, *w.Protocol.DurationSeconds + *w.Protocol.DrainTimeoutSeconds + *w.OverheadBudgetSeconds
}

func checkExperiment(d *strictExperimentDoc, raw map[string]any) error {
	if d.SchemaVersion == nil || *d.SchemaVersion != SchemaVersion || !okIdent(d.ExperimentID) || !okStr(d.Name) ||
		d.DefinitionVersions == nil || !okStr(d.DefinitionVersions.Measurement) || !okStr(d.DefinitionVersions.Scoring) || !okStr(d.DefinitionVersions.Comparison) ||
		d.Execution == nil || d.Execution.Concurrency == nil || *d.Execution.Concurrency != 1 || d.Execution.AutomaticRetries == nil || *d.Execution.AutomaticRetries != 0 ||
		d.Execution.Order == nil || (*d.Execution.Order != "fixed" && *d.Execution.Order != "seeded") ||
		(d.Execution.Seed != nil && *d.Execution.Seed < 0) || d.Execution.ServiceTransition == nil || *d.Execution.ServiceTransition != "operator_verified" ||
		d.Comparison == nil || d.Comparison.Mode == nil || !slices.Contains([]string{"model", "config", "side-by-side", "engine"}, *d.Comparison.Mode) ||
		(d.Comparison.Factor != nil && *d.Comparison.Factor == "") ||
		d.Budget == nil || d.Budget.MaxRequests == nil || *d.Budget.MaxRequests < 1 || d.Budget.MaxWallSeconds == nil || !(*d.Budget.MaxWallSeconds > 0) ||
		d.Budget.MinDiskBytes == nil || *d.Budget.MinDiskBytes < 1 || d.Budget.MinAvailableMemoryBytes == nil || *d.Budget.MinAvailableMemoryBytes < 1 ||
		d.Workloads == nil || len(*d.Workloads) == 0 {
		return planContractErr("experiment", "missing or invalid experiment field")
	}
	if _, ok := asMapOrEmpty(raw["execution"])["seed"]; !ok {
		return planContractErr("experiment.execution.seed", "required field missing")
	}
	if _, ok := asMapOrEmpty(raw["comparison"])["factor"]; !ok {
		return planContractErr("experiment.comparison.factor", "required field missing")
	}
	if (d.Profile != nil && *d.Profile != ContextSpeedProfile) || (d.CapacityStop != nil && *d.CapacityStop != "first_failed_request") {
		return planContractErr("experiment", "invalid profile or capacity_stop")
	}
	if ea := d.EnvironmentAdmission; ea != nil {
		if ea.Definition == nil || *ea.Definition != "environment-admission.v2" || ea.RequiredFields == nil ||
			slices.ContainsFunc(*ea.RequiredFields, func(f string) bool { return !slices.Contains([]string{"ac_online", "profile", "governor", "epp", "macos_power_policy"}, f) }) {
			return planContractErr("experiment.environment_admission", "invalid environment_admission")
		}
	}
	if pe := d.PerformanceEnvironment; pe != nil && (pe.MaxExternalCPUPercent == nil || *pe.MaxExternalCPUPercent < 0 || *pe.MaxExternalCPUPercent > 100 || pe.MaxExternalIntervalSeconds == nil || *pe.MaxExternalIntervalSeconds < 0.1 || *pe.MaxExternalIntervalSeconds > 60) {
		return planContractErr("experiment.performance_environment", "invalid performance_environment")
	}
	if gt := d.GoodputThresholds; gt != nil && (gt.QualityState == nil || *gt.QualityState != "pass" || gt.E2ELatencyMSMax == nil || !(*gt.E2ELatencyMSMax > 0)) {
		return planContractErr("experiment.goodput_thresholds", "invalid goodput_thresholds")
	}
	if rc := d.ResourceComparison; rc != nil && (rc.MinCoverageRatio == nil || !(*rc.MinCoverageRatio > 0 && *rc.MinCoverageRatio <= 1) || rc.MaxWindowOffsetDifference == nil || *rc.MaxWindowOffsetDifference < 0 || *rc.MaxWindowOffsetDifference > 1 || rc.MaxSampleGapIntervals == nil || *rc.MaxSampleGapIntervals < 1 || *rc.MaxSampleGapIntervals > 10 || rc.MinBaselineSamples == nil || *rc.MinBaselineSamples < 2) {
		return planContractErr("experiment.resource_comparison", "invalid resource_comparison")
	}
	if sf := d.Safety; sf != nil {
		if _, hasMaxCPU := asMapOrEmpty(raw["safety"])["max_external_cpu_percent"]; !hasMaxCPU || sf.IntervalSeconds == nil || *sf.IntervalSeconds < 0.1 || *sf.IntervalSeconds > 60 || sf.CheckEnvironment == nil ||
			(sf.MaxExternalCPUPercent != nil && (*sf.MaxExternalCPUPercent < 0 || *sf.MaxExternalCPUPercent > 100)) ||
			(sf.IntelPstateNoTurbo != nil && *sf.IntelPstateNoTurbo != 0 && *sf.IntelPstateNoTurbo != 1) {
			return planContractErr("experiment.safety", "invalid safety block")
		}
	}
	rawWLs, _ := asSlice(raw["workloads"])
	wids := make([]string, len(*d.Workloads))
	for i := range *d.Workloads {
		w := &(*d.Workloads)[i]
		if err := checkWorkload(w, asMapOrEmpty(rawWLs[i]), fmt.Sprintf("experiment.workloads[%d]", i)); err != nil {
			return err
		}
		wids[i] = *w.WorkloadID
	}
	if err := ValidateExperimentProfile(raw); err != nil {
		return err
	}
	if err := validateEnvironmentAdmission(raw, "experiment.environment_admission"); err != nil {
		return err
	}
	if (*d.Execution.Order == "seeded") != (d.Execution.Seed != nil) {
		return planContractErr("experiment.execution.seed", "required exactly for seeded order")
	}
	if (*d.Comparison.Mode == "config") != (d.Comparison.Factor != nil) {
		return planContractErr("experiment.comparison.factor", "required exactly for config mode")
	}
	return checkUniqueStrings(wids, "experiment.workloads")
}

func checkWorkload(w *strictWorkloadDoc, raw map[string]any, f string) error {
	if _, hasInputTarget := raw["input_target_tokens"]; !hasInputTarget || !okIdent(w.WorkloadID) || w.Purpose == nil || !slices.Contains([]string{"quality", "performance", "position", "stability"}, *w.Purpose) ||
		!okRef(w.Config) || !okRef(w.Bundle) || w.Protocol == nil || w.Protocol.Kind == nil || w.Protocol.CaseIDs == nil || len(*w.Protocol.CaseIDs) == 0 ||
		w.Repeats == nil || *w.Repeats < 1 || w.TimeoutSeconds == nil || !(*w.TimeoutSeconds > 0) ||
		w.OverheadBudgetSeconds == nil || *w.OverheadBudgetSeconds < 0 ||
		(w.InputTargetTokens != nil && *w.InputTargetTokens < 1) || w.OutputBudgetTokens == nil || *w.OutputBudgetTokens < 1 ||
		(w.InputToleranceTokens != nil && *w.InputToleranceTokens < 0) ||
		(w.OutputMode != nil && *w.OutputMode != FixedOutputMode) ||
		(w.CacheProtocol != nil && *w.CacheProtocol != "prism_prefix_reuse.v1") {
		return planContractErr(f, "invalid workload field")
	}
	if slices.ContainsFunc(*w.Protocol.CaseIDs, func(c string) bool { return !identifierRe.MatchString(c) }) {
		return planContractErr(f+".protocol.case_ids", "invalid case identifier")
	}
	if err := checkUniqueStrings(*w.Protocol.CaseIDs, f+".protocol.case_ids"); err != nil {
		return err
	}
	if err := evidence.ValidateArtifactReference(map[string]any{"path": *w.Config.Path, "sha256": *w.Config.SHA256}, f+".config.path"); err != nil {
		return err
	}
	if err := evidence.ValidateArtifactReference(map[string]any{"path": *w.Bundle.Path, "sha256": *w.Bundle.SHA256}, f+".bundle.path"); err != nil {
		return err
	}
	var tol int64
	if w.InputToleranceTokens != nil {
		tol = *w.InputToleranceTokens
	}
	if (w.InputTargetTokens == nil && tol != 0) || (w.InputTargetTokens != nil && tol >= *w.InputTargetTokens) {
		return planContractErr(f+".input_tolerance_tokens", "requires target and a positive lower bound")
	}
	if w.OutputMode != nil && (*w.Purpose != "performance" || *w.Protocol.Kind != "fixed") {
		return planContractErr(f+".output_mode", "requires fixed performance workload")
	}
	switch *w.Protocol.Kind {
	case "fixed":
		if w.Protocol.DurationSeconds != nil || w.Protocol.MaxRequests != nil || w.Protocol.WindowSeconds != nil || w.Protocol.MinCompletedPerCasePerWindow != nil || w.Protocol.DrainTimeoutSeconds != nil {
			return planContractErr(f+".protocol", "unexpected duration field in fixed protocol")
		}
		if *w.Purpose == "stability" {
			return planContractErr(f+".protocol.kind", "stability requires duration protocol")
		}
	case "duration":
		p := w.Protocol
		if p.DurationSeconds == nil || !(*p.DurationSeconds > 0) || p.MaxRequests == nil || *p.MaxRequests < 1 || p.WindowSeconds == nil || !(*p.WindowSeconds > 0) || p.MinCompletedPerCasePerWindow == nil || *p.MinCompletedPerCasePerWindow < 1 || p.DrainTimeoutSeconds == nil || !(*p.DrainTimeoutSeconds > 0) {
			return planContractErr(f+".protocol", "invalid duration protocol")
		}
		switch {
		case *p.DurationSeconds < 1e-9 || *p.WindowSeconds < 1e-9 || *p.DrainTimeoutSeconds < 1e-9:
			return planContractErr(f+".protocol", "duration below clock resolution")
		case *p.DurationSeconds / *p.WindowSeconds > 100_000:
			return planContractErr(f+".protocol", "window expansion limit exceeded")
		case *w.Purpose != "stability":
			return planContractErr(f+".purpose", "duration requires stability purpose")
		case *p.WindowSeconds > *p.DurationSeconds:
			return planContractErr(f+".protocol.window_seconds", "exceeds duration")
		case *p.DrainTimeoutSeconds < *w.TimeoutSeconds:
			return planContractErr(f+".protocol.drain_timeout_seconds", "below deadline")
		}
	default:
		return planContractErr(f+".protocol.kind", "unsupported protocol kind")
	}
	if l := w.ModelLineage; l != nil {
		if l.Definition == nil || *l.Definition != "declared_quantization_lineage.v1" || !okStr(l.BaseRepo) || l.BaseRevision == nil || !revisionRe.MatchString(*l.BaseRevision) || !okStr(l.Packing) ||
			!okHex(l.TokenizerSHA256) || !okHex(l.ConversionToolSHA256) || !okHex(l.ConversionRecipeSHA256) || !okHex(l.QuantToolSHA256) || !okHex(l.QuantRecipeSHA256) || !okHex(l.OutputSHA256) || l.BaseArtifacts == nil || len(*l.BaseArtifacts) == 0 {
			return planContractErr(f+".model_lineage", "invalid model_lineage")
		}
		for _, a := range *l.BaseArtifacts {
			if !okStr(a.Name) || !okHex(a.SHA256) {
				return planContractErr(f+".model_lineage.base_artifacts", "invalid base artifact")
			}
		}
	}
	if r := w.ModelLineageRecords; r != nil {
		okRR := func(x *strictRawRecDoc) bool { return x != nil && okHex(x.SHA256) && okStr(x.Text) && len(*x.Text) <= 1_000_000 }
		if !okRR(r.Conversion) || !okRR(r.Quantization) {
			return planContractErr(f+".model_lineage_records", "invalid model_lineage_records")
		}
	}
	if w.RepeatCaseOrders != nil {
		if len(*w.RepeatCaseOrders) == 0 {
			return planContractErr(f+".repeat_case_orders", "must be non-empty")
		}
		for _, row := range *w.RepeatCaseOrders {
			if len(row) == 0 || slices.ContainsFunc(row, func(c string) bool { return !identifierRe.MatchString(c) }) {
				return planContractErr(f+".repeat_case_orders", "invalid repeat order")
			}
		}
	}
	if w.PositionCases != nil {
		if len(*w.PositionCases) == 0 {
			return planContractErr(f+".position_cases", "must be non-empty")
		}
		for _, pc := range *w.PositionCases {
			if !okIdent(pc.CaseID) || !okIdent(pc.FamilyID) || pc.TaskKind == nil || (*pc.TaskKind != "retrieval" && *pc.TaskKind != "dual_evidence") ||
				!okHex(pc.PromptSHA256) || pc.BodyStart == nil || *pc.BodyStart < 0 || pc.BodyEnd == nil || *pc.BodyEnd < 1 || pc.EvidenceSpans == nil || len(*pc.EvidenceSpans) == 0 {
				return planContractErr(f+".position_cases", "invalid position case")
			}
			for _, sp := range *pc.EvidenceSpans {
				if sp.Start == nil || *sp.Start < 0 || sp.End == nil || *sp.End < 1 || !okHex(sp.SHA256) {
					return planContractErr(f+".position_cases.evidence_spans", "invalid evidence span")
				}
			}
		}
	}
	return nil
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]bool, len(a))
	for _, s := range a {
		set[s] = true
	}
	for _, s := range b {
		if !set[s] {
			return false
		}
	}
	return true
}
