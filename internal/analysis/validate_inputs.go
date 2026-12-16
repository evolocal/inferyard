package analysis

import (
	"os"
	"path/filepath"
	"slices"

	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
)

var (
	coreFilesV1 = []string{
		"run.json", "plan.json", "selection.json", "config.frozen.json",
		"bundle.json", "events.jsonl", "memory.jsonl",
	}
	coreFilesV2 = []string{
		"inputs.json", "observations.jsonl", "request-bodies.jsonl",
		"events.jsonl", "memory.jsonl", "environment.jsonl", "schedule.jsonl",
	}
)

func coreFileList(layoutVersion int) []string {
	if layoutVersion == evidence.LayoutVersionV2 {
		return coreFilesV2
	}
	return coreFilesV1
}

type validatedInputs struct {
	run       map[string]any
	plan      map[string]any
	selection map[string]any
	config    map[string]any
	bundle    map[string]any
	trial     map[string]any
	workload  map[string]any
}

func loadAndValidateInputs(root string, ev *evidence.TrialEvidence) (*validatedInputs, error) {
	docs := make(map[string]map[string]any, len(evidence.InputKinds))
	for _, kind := range evidence.InputKinds {
		doc, err := ev.Input(kind)
		if err != nil {
			return nil, err
		}
		if err := evidence.RequireCore(doc, kind); err != nil {
			return nil, err
		}
		if ev.LayoutVersion() == evidence.LayoutVersionV1 {
			if err := validateV1Input(kind, doc); err != nil {
				return nil, evidence.NewEvidenceError("invalid_trial_input")
			}
		}
		docs[kind] = doc
	}
	if _, err := os.Lstat(filepath.Join(root, "migration.json")); err == nil {
		return nil, &evidence.UnsupportedFormatError{
			Artifact: "run.source", SavedVersion: "migration.json",
			SupportedLabels: []string{"measured"}, Message: "unsupported_format",
		}
	}
	run, plan, selection := docs["run"], docs["plan"], docs["selection"]
	config, bundle := docs["config"], docs["bundle"]
	exp := asMap(plan["experiment"])
	if run["plan_sha256"] != plan["plan_sha256"] ||
		run["experiment_id"] != exp["experiment_id"] ||
		!deepEqualJSON(run["definition_versions"], exp["definition_versions"]) {
		return nil, evidence.NewEvidenceError("trial_plan_binding_mismatch")
	}
	if selection["run_id"] != run["run_id"] || selection["trial_id"] != run["trial_id"] {
		return nil, evidence.NewEvidenceError("trial_selection_identity_mismatch")
	}
	trial, err := trialForPlan(plan, asString(run["trial_id"]))
	if err != nil {
		return nil, err
	}
	workload, err := workloadForTrial(exp, asString(trial["workload_id"]))
	if err != nil {
		return nil, err
	}
	proto := asMap(workload["protocol"])
	if asString(proto["kind"]) == "duration" && asString(run["relation"]) == "resume" {
		return nil, evidence.NewEvidenceError("duration_resume_requires_new_window")
	}
	if err := validateWorkloadInputs(workload, config, bundle, asString(exp["profile"])); err != nil {
		return nil, err
	}
	if asString(run["execution_mode"]) == "single" {
		trials := asMapSlice(plan["trials"])
		workloads := asMapSlice(exp["workloads"])
		reps, _ := strictInt(workload["repeats"])
		if len(trials) != 1 || len(workloads) != 1 || asString(proto["kind"]) != "fixed" || reps != 1 {
			return nil, evidence.NewEvidenceError("single_execution_requires_one_fixed_trial")
		}
		for _, k := range []string{"config", "bundle"} {
			if asMap(workload[k])["sha256"] != selection[k+"_sha256"] {
				return nil, evidence.NewEvidenceError("single_plan_input_hash_mismatch")
			}
		}
	}
	selected := stringSlice(selection["case_ids"])
	caseOrder := stringSlice(trial["case_order"])
	expected := caseOrder
	if asString(run["relation"]) == "resume" {
		expected = stringSlice(run["resumed_case_ids"])
	}
	if !slices.Equal(selected, expected) || !isSubsequenceOrder(selected, caseOrder) {
		return nil, evidence.NewEvidenceError("trial_selection_mismatch")
	}
	if (run["parent_run_id"] == nil) != (selection["parent_events_sha256"] == nil) {
		return nil, evidence.NewEvidenceError("parent_evidence_binding_missing")
	}
	for _, k := range []string{"config", "bundle"} {
		dig, err := ev.InputDigest(k)
		if err != nil {
			return nil, err
		}
		if selection[k+"_sha256"] != dig {
			return nil, evidence.NewEvidenceError("trial_input_hash_mismatch")
		}
	}
	if m := ev.Manifest(); m != nil {
		for _, k := range []string{"run_id", "experiment_id", "trial_id", "origin", "kind", "execution_mode"} {
			if mv, exists := m[k]; exists && mv != run[k] {
				return nil, evidence.NewEvidenceError("manifest_run_identity_mismatch")
			}
		}
		files := asMap(m["files"])
		if m["run_id"] != run["run_id"] || !hasAllFiles(files, coreFileList(ev.LayoutVersion())) {
			return nil, evidence.NewEvidenceError("manifest_missing_core_identity")
		}
	}
	return &validatedInputs{
		run: run, plan: plan, selection: selection, config: config, bundle: bundle,
		trial: trial, workload: workload,
	}, nil
}

func validateV1Input(kind string, doc map[string]any) error {
	if doc == nil {
		return &ContractError{Field: kind, Reason: "must be object"}
	}
	if sv, ok := strictInt(doc["schema_version"]); !ok || sv != SchemaVersion {
		return &ContractError{Field: kind + ".schema_version", Reason: "unsupported schema version"}
	}
	switch kind {
	case "bundle":
		return bundles.ValidateBundleSemantics(doc)
	case "selection":
		ids := stringSlice(doc["case_ids"])
		if len(ids) == 0 || hasDupStrings(ids) {
			return &ContractError{Field: "selection.case_ids", Reason: "invalid case_ids"}
		}
	case "run":
		rel := asString(doc["relation"])
		if (rel != "initial") != (doc["parent_run_id"] != nil) ||
			doc["parent_run_id"] == doc["run_id"] ||
			(len(stringSlice(doc["resumed_case_ids"])) > 0) != (rel == "resume") {
			return &ContractError{Field: "run", Reason: "invalid run lineage"}
		}
	}
	return nil
}

func trialForPlan(plan map[string]any, trialID string) (map[string]any, error) {
	for _, t := range asMapSlice(plan["trials"]) {
		if asString(t["trial_id"]) == trialID {
			return t, nil
		}
	}
	return nil, evidence.NewEvidenceError("trial_not_in_plan")
}

func workloadForTrial(exp map[string]any, workloadID string) (map[string]any, error) {
	for _, w := range asMapSlice(exp["workloads"]) {
		if asString(w["workload_id"]) == workloadID {
			return w, nil
		}
	}
	return nil, evidence.NewEvidenceError("trial_plan_binding_mismatch")
}

func stringSlice(v any) []string {
	switch s := v.(type) {
	case []string:
		return append([]string(nil), s...)
	case []any:
		out := make([]string, 0, len(s))
		for _, item := range s {
			if str, ok := item.(string); ok {
				out = append(out, str)
			}
		}
		return out
	default:
		return nil
	}
}

func isSubsequenceOrder(selected, order []string) bool {
	inSel := make(map[string]bool, len(selected))
	for _, s := range selected {
		inSel[s] = true
	}
	filtered := make([]string, 0, len(selected))
	for _, c := range order {
		if inSel[c] {
			filtered = append(filtered, c)
		}
	}
	return slices.Equal(selected, filtered)
}

func hasAllFiles(files map[string]any, required []string) bool {
	for _, name := range required {
		if _, ok := evidence.HasManifestFile(files, name); !ok {
			return false
		}
	}
	return true
}

func hasDupStrings(items []string) bool {
	seen := make(map[string]bool, len(items))
	for _, s := range items {
		if seen[s] {
			return true
		}
		seen[s] = true
	}
	return false
}
