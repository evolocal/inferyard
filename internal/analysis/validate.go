package analysis

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
)

var (
	coreFilesV2         = []string{"inputs.json", "observations.jsonl", "request-bodies.jsonl", "events.jsonl", "memory.jsonl", "environment.jsonl", "schedule.jsonl"}
	sampleMacOSSourceRe = regexp.MustCompile(`^AppleSMC:T[pg][\x20-\x7e]{2}$`)
	validSamplePhases   = map[string]bool{"probe": true, "warmup": true, "baseline": true, "formal": true, "scoring": true, "residual": true, "finalizing": true}
	validScoreCats      = []string{"instruction", "extraction", "qa", "math", "classification", "structured", "performance", "svg", "os_windows", "os_linux", "os_macos"}
	validScoreStates    = []string{"pass", "fail", "unscorable", "not_applicable"}
	scoreRequiredKeys   = []string{
		"schema_version", "category", "scorer_id", "scorer_version", "scorer_sha256",
		"quality_state", "format_ok", "content_ok", "json_parse_ok", "schema_ok",
		"rule_results", "field_results", "constraint_results",
		"expected_label", "predicted_label", "explanation", "reason",
	}
)

type validatedInputs struct {
	run, plan, selection, config, bundle, trial, workload map[string]any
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
		docs[kind] = doc
	}
	if _, err := os.Lstat(filepath.Join(root, "migration.json")); err == nil {
		return nil, &evidence.UnsupportedFormatError{Artifact: "run.source", SavedVersion: "migration.json", SupportedLabels: []string{"measured"}, Message: "unsupported_format"}
	}
	run, plan, sel, cfg, bnd := docs["run"], docs["plan"], docs["selection"], docs["config"], docs["bundle"]
	exp := asMap(plan["experiment"])
	if run["plan_sha256"] != plan["plan_sha256"] || run["experiment_id"] != exp["experiment_id"] || !deepEqualJSON(run["definition_versions"], exp["definition_versions"]) {
		return nil, evidence.NewEvidenceError("trial_plan_binding_mismatch")
	}
	if sel["run_id"] != run["run_id"] || sel["trial_id"] != run["trial_id"] {
		return nil, evidence.NewEvidenceError("trial_selection_identity_mismatch")
	}
	find := func(rows []map[string]any, field, want, code string) (map[string]any, error) {
		for _, r := range rows {
			if asString(r[field]) == want {
				return r, nil
			}
		}
		return nil, evidence.NewEvidenceError(code)
	}
	trial, err := find(asMapSlice(plan["trials"]), "trial_id", asString(run["trial_id"]), "trial_not_in_plan")
	if err != nil {
		return nil, err
	}
	workload, err := find(asMapSlice(exp["workloads"]), "workload_id", asString(trial["workload_id"]), "trial_plan_binding_mismatch")
	if err != nil {
		return nil, err
	}
	proto := asMap(workload["protocol"])
	if asString(proto["kind"]) == "duration" && asString(run["relation"]) == "resume" {
		return nil, evidence.NewEvidenceError("duration_resume_requires_new_window")
	}
	if err := config.ValidateWorkloadInputs(workload, cfg, bnd, asString(exp["profile"])); err != nil {
		return nil, err
	}
	if asString(run["execution_mode"]) == "single" {
		if reps, _ := strictInt(workload["repeats"]); len(asMapSlice(plan["trials"])) != 1 || len(asMapSlice(exp["workloads"])) != 1 || asString(proto["kind"]) != "fixed" || reps != 1 {
			return nil, evidence.NewEvidenceError("single_execution_requires_one_fixed_trial")
		}
		if asMap(workload["config"])["sha256"] != sel["config_sha256"] || asMap(workload["bundle"])["sha256"] != sel["bundle_sha256"] {
			return nil, evidence.NewEvidenceError("single_plan_input_hash_mismatch")
		}
	}
	selected, caseOrder := stringSlice(sel["case_ids"]), stringSlice(trial["case_order"])
	expected := caseOrder
	if asString(run["relation"]) == "resume" {
		expected = stringSlice(run["resumed_case_ids"])
	}
	inSel, filtered := map[string]bool{}, make([]string, 0, len(selected))
	for _, s := range selected {
		inSel[s] = true
	}
	for _, c := range caseOrder {
		if inSel[c] {
			filtered = append(filtered, c)
		}
	}
	if !slices.Equal(selected, expected) || !slices.Equal(selected, filtered) {
		return nil, evidence.NewEvidenceError("trial_selection_mismatch")
	}
	if (run["parent_run_id"] == nil) != (sel["parent_events_sha256"] == nil) {
		return nil, evidence.NewEvidenceError("parent_evidence_binding_missing")
	}
	for _, k := range []string{"config", "bundle"} {
		if dig, err := ev.InputDigest(k); err != nil {
			return nil, err
		} else if sel[k+"_sha256"] != dig {
			return nil, evidence.NewEvidenceError("trial_input_hash_mismatch")
		}
	}
	if m := ev.Manifest(); m != nil {
		for _, k := range []string{"run_id", "experiment_id", "trial_id", "origin", "kind", "execution_mode"} {
			if mv, ok := m[k]; ok && mv != run[k] {
				return nil, evidence.NewEvidenceError("manifest_run_identity_mismatch")
			}
		}
		files := asMap(m["files"])
		if m["run_id"] != run["run_id"] || slices.ContainsFunc(coreFilesV2, func(f string) bool { _, ok := evidence.HasManifestFile(files, f); return !ok }) {
			return nil, evidence.NewEvidenceError("manifest_missing_core_identity")
		}
	}
	return &validatedInputs{run, plan, sel, cfg, bnd, trial, workload}, nil
}

func ValidateSamples(samples []map[string]any, run map[string]any, clock string, hasClock bool) error {
	for i, s := range samples {
		if err := evidence.RequireCore(s, "sample"); err != nil {
			var ufe *evidence.UnsupportedFormatError
			if errors.As(err, &ufe) {
				return err
			}
			return evidence.NewEvidenceError("invalid_sample")
		}
		if !validSampleDoc(s) {
			return evidence.NewEvidenceError("invalid_sample")
		}
		sv, okSV := strictInt(s["schema_version"])
		seq, okSeq := strictInt(s["seq"])
		if !okSV || sv != SchemaVersion || !okSeq || seq != int64(i+1) ||
			s["run_id"] != run["run_id"] || s["trial_id"] != run["trial_id"] || s["experiment_id"] != run["experiment_id"] ||
			(hasClock && asString(s["clock_id"]) != clock) {
			return evidence.NewEvidenceError("sample_trial_identity_mismatch")
		}
	}
	return nil
}

func validSampleDoc(s map[string]any) bool {
	if s == nil || !validSamplePhases[asString(s["phase"])] {
		return false
	}
	for _, k := range []string{"experiment_id", "trial_id", "run_id", "clock_id", "utc", "phase", "metric_name", "unit", "source"} {
		if str, ok := s[k].(string); !ok || str == "" {
			return false
		}
	}
	seq, okSeq := strictInt(s["seq"])
	st, okS := strictInt(s["read_started_ns"])
	en, okE := strictInt(s["read_finished_ns"])
	if !okSeq || seq < 1 || !okS || !okE || st < 0 || en < st || (s["value"] == nil) != (s["missing_reason"] != nil) {
		return false
	}
	for _, sk := range []string{"request_id", "missing_reason"} {
		if v := s[sk]; v != nil {
			if str, ok := v.(string); !ok || str == "" {
				return false
			}
		}
	}
	for _, pk := range []string{"server_pid", "process_start_ticks"} {
		if v := s[pk]; v != nil {
			if n, ok := strictInt(v); !ok || n < 1 {
				return false
			}
		}
	}
	mn, coll, hasColl := asString(s["metric_name"]), asString(s["collector"]), s["collector"] != nil
	if !hasColl {
		return len(s) == 18 && (mn == "system_mem_available" || mn == "service_rss") && asString(s["unit"]) == "bytes" &&
			(s["value"] == nil || IsNonNegInt(s["value"])) &&
			(mn != "service_rss" || s["value"] == nil || (s["server_pid"] != nil && s["process_start_ticks"] != nil))
	}
	switch coll {
	case "nvidia-gpu-memory.v1":
		return mn == "service_gpu_memory" && asString(s["source"]) == "nvidia-smi:query-compute-apps:used_memory" &&
			asString(s["unit"]) == "bytes" && (s["value"] == nil || IsNonNegInt(s["value"])) && s["server_pid"] != nil && s["process_start_ticks"] != nil
	case "linux-resource.v2", "macos-resource.v1":
		cpu := mn == "service_cpu_ticks"
		if (!cpu && mn != "system_swap_in" && mn != "system_swap_out") || (s["value"] != nil && !IsNonNegInt(s["value"])) || (s["value"] == nil && s["raw_cpu"] != nil) {
			return false
		}
		if (cpu && asString(s["unit"]) != "ticks") || (!cpu && asString(s["unit"]) != "pages") {
			return false
		}
		if coll == "macos-resource.v1" {
			src := asString(s["source"])
			okSrc := (cpu && src == "psutil:Process.cpu_times:user+system") ||
				(mn == "system_swap_in" && (src == "vm_stat:Swapins" || src == "host_statistics64:swapins")) ||
				(mn == "system_swap_out" && (src == "vm_stat:Swapouts" || src == "host_statistics64:swapouts"))
			hz, okHZ := strictInt(s["clock_ticks_per_second"])
			if !okSrc || (cpu && s["clock_ticks_per_second"] != nil && (!okHZ || hz != 1_000_000)) {
				return false
			}
		}
		if s["value"] != nil {
			if s["boot_id"] == nil {
				return false
			}
			if cpu {
				rc := asMap(s["raw_cpu"])
				u, okU := strictInt(rc["user_ticks"])
				sys, okSys := strictInt(rc["system_ticks"])
				v, _ := strictInt(s["value"])
				if s["server_pid"] == nil || s["process_start_ticks"] == nil || s["clock_ticks_per_second"] == nil || rc == nil || !okU || !okSys || u < 0 || sys < 0 || v != u+sys {
					return false
				}
			} else if s["page_size_bytes"] == nil {
				return false
			}
		}
		return (cpu && s["page_size_bytes"] == nil) || (!cpu && s["server_pid"] == nil && s["process_start_ticks"] == nil && s["raw_cpu"] == nil && s["clock_ticks_per_second"] == nil)
	case "linux-sensors.v2", "macos-smc.v1":
		thermal, macos, sem := mn == "temperature", coll == "macos-smc.v1", asString(s["semantics"])
		if (!thermal && mn != "frequency") || (thermal && asString(s["unit"]) != "celsius") || (!thermal && asString(s["unit"]) != "Hz") ||
			(macos && (!thermal || sem != "smc_key_reported" || !sampleMacOSSourceRe.MatchString(asString(s["source"])))) ||
			(!macos && ((sem == "thermal_zone_reported") != thermal || sem == "smc_key_reported")) ||
			s["server_pid"] != nil || s["process_start_ticks"] != nil || (s["raw_value"] == nil) != (s["value"] == nil) {
			return false
		}
		if raw := s["raw_value"]; raw != nil {
			rawF, okR := strictFiniteFloat(raw)
			valF, okV := strictFiniteFloat(s["value"])
			_, okI := strictInt(raw)
			scale := 1000.0
			if macos {
				scale = 1.0
			} else if thermal {
				scale = 0.001
			}
			return okR && okV && (macos || okI) && (!macos || (rawF >= -273.15 && rawF <= 200)) && (macos || !thermal || rawF >= -273150) && (macos || thermal || rawF > 0) && math.Abs(valF-rawF*scale) <= 1e-12
		}
		return true
	}
	return false
}

func ValidateScoreDocument(score map[string]any) error {
	if sv, ok := strictInt(asMap(score)["schema_version"]); score == nil || !ok || sv != SchemaVersion {
		return &ContractError{Field: "score.schema_version", Reason: "unsupported schema version; explicit migration required"}
	}
	cat, okC := score["category"].(string)
	qState, okQ := score["quality_state"].(string)
	_, okExp := score["explanation"].(string)
	if !hasExactMapKeys(score, scoreRequiredKeys...) || !okC || !slices.Contains(validScoreCats, cat) || !okQ || !slices.Contains(validScoreStates, qState) || !IsHex(score["scorer_sha256"], 64) || !okExp {
		return &ContractError{Field: "score", Reason: "invalid score identity"}
	}
	for _, k := range []string{"scorer_id", "scorer_version"} {
		if s, ok := score[k].(string); !ok || s == "" {
			return &ContractError{Field: "score." + k, Reason: "must not be empty"}
		}
	}
	for _, k := range []string{"format_ok", "content_ok", "json_parse_ok", "schema_ok"} {
		if v := score[k]; v != nil {
			if _, ok := v.(bool); !ok {
				return &ContractError{Field: "score." + k, Reason: "invalid type"}
			}
		}
	}
	for _, k := range []string{"expected_label", "predicted_label", "reason"} {
		if v := score[k]; v != nil {
			if s, ok := v.(string); !ok || s == "" {
				return &ContractError{Field: "score." + k, Reason: "invalid label"}
			}
		}
	}
	if rules, ok := sliceOfMaps(score["rule_results"]); !ok || slices.ContainsFunc(rules, func(m map[string]any) bool {
		r, okR := m["rule"].(string)
		_, okP := m["passed"].(bool)
		return len(m) != 5 || !okR || r == "" || !okP || slices.ContainsFunc([]string{"expected", "observed", "reason"}, func(k string) bool { _, ok := m[k].(string); return !ok })
	}) {
		return &ContractError{Field: "score.rule_results", Reason: "invalid rule result"}
	}
	for _, sp := range []struct {
		field, key string
		allowEmpty bool
	}{{"field_results", "path", true}, {"constraint_results", "rule", false}} {
		if items, ok := sliceOfMaps(score[sp.field]); !ok || slices.ContainsFunc(items, func(m map[string]any) bool {
			s, okS := m[sp.key].(string)
			_, okP := m["passed"].(bool)
			return len(m) != 2 || !okS || (!sp.allowEmpty && s == "") || !okP
		}) {
			return &ContractError{Field: "score." + sp.field, Reason: "invalid entry"}
		}
	}
	if (qState == "unscorable" && asString(score["reason"]) == "") || (slices.Contains(nonQualityCategories, cat) != (qState == "not_applicable")) {
		return &ContractError{Field: "score.quality_state", Reason: "invalid quality state"}
	}
	return nil
}
