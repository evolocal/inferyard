package analysis

import (
	"io"
	"os"
	"slices"

	"inferyard/internal/evidence"
)

var projectionFields = []string{
	"case_id", "execution_state", "category", "quality_state", "score", "t_send_ns", "t_terminal_ns",
}

func projectRows(requests []map[string]any) []map[string]any {
	out := make([]map[string]any, len(requests))
	for i, row := range requests {
		m := make(map[string]any, len(projectionFields))
		for _, k := range projectionFields {
			if v, ok := row[k]; ok {
				m[k] = v
			}
		}
		out[i] = m
	}
	return out
}

func checkProjectionManifestSizes(root string, manifest map[string]any) error {
	if manifest == nil {
		return nil
	}
	files := asMap(manifest["files"])
	for name, rawInfo := range files {
		info := asMap(rawInfo)
		if name == "manifest.json" || info == nil {
			return evidence.NewEvidenceError("invalid_manifest_entry")
		}
		p, err := evidence.LocalFile(root, name)
		if err != nil {
			return err
		}
		if name == "summary.json" || name == "report.html" {
			continue
		}
		st, err := os.Stat(p)
		wantBytes, okB := strictInt(info["bytes"])
		if err != nil || !st.Mode().IsRegular() || !okB || st.Size() != wantBytes {
			return evidence.NewEvidenceError("original_evidence_hash_mismatch")
		}
	}
	return nil
}

func memoryTailLimit(root string) ([]string, error) {
	phys, compressed, exists, err := evidence.ResolveLogName(root, "memory.jsonl")
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, evidence.NewEvidenceError("corrupt_jsonl_evidence")
	}
	if !compressed {
		p, err := evidence.LocalFile(root, phys)
		if err != nil {
			return nil, err
		}
		f, err := os.Open(p)
		if err != nil {
			return nil, evidence.NewEvidenceError("corrupt_jsonl_evidence")
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return nil, evidence.NewEvidenceError("corrupt_jsonl_evidence")
		}
		if st.Size() > 0 {
			var b [1]byte
			if _, err := f.ReadAt(b[:], st.Size()-1); err != nil {
				return nil, evidence.NewEvidenceError("corrupt_jsonl_evidence")
			}
			if b[0] != '\n' {
				return []string{"memory_truncated_tail"}, nil
			}
		}
		return nil, nil
	}
	rc, _, err := evidence.OpenLog(root, phys)
	if err != nil {
		return nil, evidence.NewEvidenceError("corrupt_jsonl_evidence")
	}
	var lastByte byte
	sawAny := false
	buf := make([]byte, 32*1024)
	for {
		n, rErr := rc.Read(buf)
		if n > 0 {
			lastByte = buf[n-1]
			sawAny = true
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			_ = rc.Close()
			return nil, evidence.NewEvidenceError("corrupt_jsonl_evidence")
		}
	}
	if err := rc.Close(); err != nil {
		return nil, evidence.NewEvidenceError("corrupt_jsonl_evidence")
	}
	if sawAny && lastByte != '\n' {
		return []string{"memory_truncated_tail"}, nil
	}
	return nil, nil
}

// ReadRunProjection reads batch continuation fields without full measurement verification.
func ReadRunProjection(root string) (*TrialData, error) {
	ev, err := evidence.LoadTrialEvidence(root, evidence.LoadOptions{AllowUnsealed: true, Projection: true})
	if err != nil {
		return nil, err
	}
	if err := checkProjectionManifestSizes(ev.Root(), ev.Manifest()); err != nil {
		return nil, err
	}
	inputs, err := loadAndValidateInputs(ev.Root(), ev)
	if err != nil {
		return nil, err
	}
	if evidence.IsLocalConfig(inputs.config) {
		return ReadTrial(ev.Root(), ReadTrialOptions{AllowUnsealed: true})
	}
	if err := ev.CheckInputErrors(); err != nil {
		return nil, err
	}
	events, tails, err := ev.CheckedJSONL("events.jsonl")
	if err != nil {
		return nil, err
	}
	retained := filterProjectionEvents(events)
	var duration map[string]any
	if proto := asMap(inputs.workload["protocol"]); asString(proto["kind"]) == "duration" {
		duration = proto
	}
	reduced, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
		Run: inputs.run, Selection: inputs.selection, Cases: indexCasesByID(inputs.bundle), Duration: duration, Projection: true,
	})
	if err != nil {
		return nil, err
	}
	if err := evidence.ValidateCapacityStop(asMap(inputs.plan["experiment"]), reduced.Requests, reduced.StopReason); err != nil {
		return nil, err
	}
	var window map[string]any
	if duration != nil {
		window, err = DurationSummary(duration, stringSlice(inputs.selection["case_ids"]), retained, reduced.Requests)
		if err != nil {
			return nil, err
		}
	}
	memTail, err := memoryTailLimit(ev.Root())
	if err != nil {
		return nil, err
	}
	limits := append(ev.Limitations(), tails...)
	limits = append(limits, memTail...)
	summary := TrialSummary(inputs.run, reduced.Requests, reduced.StopReason, limits, window, duration)
	_, engineObs, err := evidence.VerifyLab(ev, inputs.config, inputs.bundle, retained, true)
	if err != nil {
		return nil, err
	}
	manifestFiles := asMap(asMap(ev.Manifest())["files"])
	_, sealedEvents := evidence.HasManifestFile(manifestFiles, "events.jsonl")
	eventsSHA, hasEvSHA := ev.LogSHA256("events.jsonl")
	return &TrialData{
		Root:            ev.Root(),
		Run:             inputs.run,
		Plan:            inputs.plan,
		Selection:       inputs.selection,
		Config:          inputs.config,
		Bundle:          inputs.bundle,
		Requests:        projectRows(reduced.Requests),
		Summary:         summary,
		EventsSHA256:    eventsSHA,
		HasEventsSHA256: hasEvSHA,
		Evidence:        ev,
		Manifest:        ev.Manifest(),
		ManifestSealed:  ev.Manifest() != nil,
		ServiceDrain:    evidence.ServiceDrain(retained, sealedEvents, len(tails) > 0, engineObs),
	}, nil
}

// ReadUnsealedTrial projects an unsealed or actively running trial without finalized seal observations.
func ReadUnsealedTrial(root string) (*TrialData, error) {
	ev, err := evidence.LoadTrialEvidence(root, evidence.LoadOptions{AllowUnsealed: true, Projection: true})
	if err != nil {
		return nil, err
	}
	if err := checkProjectionManifestSizes(ev.Root(), ev.Manifest()); err != nil {
		return nil, err
	}
	inputs, err := loadAndValidateInputs(ev.Root(), ev)
	if err != nil {
		return nil, err
	}
	if err := ev.CheckInputErrors(); err != nil {
		return nil, err
	}
	if ev.LayoutVersion() == evidence.LayoutVersionV2 {
		if _, err := ev.AllObservations(); err != nil {
			return nil, err
		}
		if _, err := ev.PreparedRequestIDs(); err != nil {
			return nil, err
		}
	}
	var events []map[string]any
	var tails []string
	if exists, err := ev.Exists("events.jsonl"); err != nil {
		return nil, err
	} else if exists {
		events, tails, err = ev.CheckedJSONL("events.jsonl")
		if err != nil {
			return nil, err
		}
	}
	retained := filterProjectionEvents(events)
	var duration map[string]any
	if proto := asMap(inputs.workload["protocol"]); asString(proto["kind"]) == "duration" {
		duration = proto
	}
	reduced, err := evidence.ReduceEvents(events, evidence.ReduceOptions{
		Run: inputs.run, Selection: inputs.selection, Cases: indexCasesByID(inputs.bundle), Duration: duration, Projection: true,
	})
	if err != nil {
		return nil, err
	}
	if err := evidence.ValidateCapacityStop(asMap(inputs.plan["experiment"]), reduced.Requests, reduced.StopReason); err != nil {
		return nil, err
	}
	var window map[string]any
	if duration != nil {
		window, err = DurationSummary(duration, stringSlice(inputs.selection["case_ids"]), retained, reduced.Requests)
		if err != nil {
			return nil, err
		}
	}
	var memTails []string
	if exists, err := ev.Exists("memory.jsonl"); err != nil {
		return nil, err
	} else if exists {
		samples, mt, err := ev.CheckedJSONL("memory.jsonl")
		if err != nil {
			return nil, err
		}
		memTails = mt
		if err := ValidateSamples(samples, inputs.run, reduced.ClockID, reduced.ClockID != ""); err != nil {
			return nil, err
		}
	}
	limits := append(ev.Limitations(), tails...)
	limits = append(limits, memTails...)
	limits = append(limits, formatContainerTails(ev.ContainerTails())...)
	summary := TrialSummary(inputs.run, reduced.Requests, reduced.StopReason, limits, window, duration)
	return &TrialData{
		Root:           ev.Root(),
		Run:            inputs.run,
		Plan:           inputs.plan,
		Selection:      inputs.selection,
		Config:         inputs.config,
		Bundle:         inputs.bundle,
		Requests:       projectRows(reduced.Requests),
		Summary:        summary,
		Evidence:       ev,
		Manifest:       ev.Manifest(),
		ManifestSealed: ev.Manifest() != nil,
	}, nil
}

// ResumeSelection returns unexecuted case_ids for explicit resume without retrying failed/cancelled cases.
func ResumeSelection(parent *TrialData) ([]string, error) {
	if parent == nil {
		return nil, evidence.NewEvidenceError("no_unexecuted_cases_to_resume")
	}
	var selected []string
	for _, r := range parent.Requests {
		if asString(r["execution_state"]) == "not_executed" {
			selected = append(selected, asString(r["case_id"]))
		}
	}
	if len(selected) == 0 {
		return nil, evidence.NewEvidenceError("no_unexecuted_cases_to_resume")
	}
	return selected, nil
}

// PlanProgress projects per-trial history without merging scores or performance runs.
func PlanProgress(plan map[string]any, trials []*TrialData) ([]map[string]any, error) {
	planTrials := asMapSlice(plan["trials"])
	byTrial := make(map[string][]map[string]any, len(planTrials))
	order := make([]string, 0, len(planTrials))
	for _, t := range planTrials {
		tid := asString(t["trial_id"])
		byTrial[tid] = []map[string]any{}
		order = append(order, tid)
	}
	seen := map[string]bool{}
	for _, td := range trials {
		run := td.Run
		rid := asString(run["run_id"])
		tid := asString(run["trial_id"])
		if seen[rid] || run["plan_sha256"] != plan["plan_sha256"] {
			return nil, evidence.NewEvidenceError("invalid_plan_run_history")
		}
		if _, exists := byTrial[tid]; !exists {
			return nil, evidence.NewEvidenceError("invalid_plan_run_history")
		}
		seen[rid] = true
		byTrial[tid] = append(byTrial[tid], map[string]any{
			"run_id":       rid,
			"relation":     run["relation"],
			"completeness": td.Summary["completeness"],
			"counts":       td.Summary["counts"],
		})
	}
	out := make([]map[string]any, 0, len(order))
	for _, tid := range order {
		runs := byTrial[tid]
		status := "not_started"
		if len(runs) > 0 {
			status = "incomplete"
			for _, r := range runs {
				if asString(r["completeness"]) == "complete" {
					status = "complete"
					break
				}
			}
		}
		out = append(out, map[string]any{"trial_id": tid, "runs": runs, "status": status})
	}
	return out, nil
}

func filterProjectionEvents(events []map[string]any) []map[string]any {
	retained := make([]map[string]any, 0, len(events))
	for _, ev := range events {
		if evidence.ProjectionEvents[asString(ev["event_type"])] {
			retained = append(retained, ev)
		}
	}
	return retained
}

func indexCasesByID(bundle map[string]any) map[string]map[string]any {
	cases := asMapSlice(bundle["cases"])
	out := make(map[string]map[string]any, len(cases))
	for _, c := range cases {
		out[asString(c["case_id"])] = c
	}
	return out
}

func formatContainerTails(tails map[string][]string) []string {
	if len(tails) == 0 {
		return nil
	}
	order := []string{"observations.jsonl", "request-bodies.jsonl"}
	extra := make([]string, 0)
	for k := range tails {
		if !slices.Contains(order, k) {
			extra = append(extra, k)
		}
	}
	slices.Sort(extra)
	order = append(order, extra...)
	var out []string
	for _, name := range order {
		for _, tail := range tails[name] {
			out = append(out, name+":"+tail)
		}
	}
	return out
}
