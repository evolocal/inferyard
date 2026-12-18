package reporting

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

var genericModelTitles = map[string]bool{
	"hf": true, "unknown": true, "local": true, "模型": true,
}

// TrialTuningSnapshot carries the startup-parameter observation and
// measurement_context already computed while building a Studio report so
// callers (such as sweep tuning) do not need to run a second analysis.ReadTrial.
type TrialTuningSnapshot struct {
	RunID              string
	StartupParameters  map[string]any
	MeasurementContext map[string]any
}

// StudioReportResult holds the written Studio report document and CLI-ready metadata.
type StudioReportResult struct {
	Document    map[string]any
	Report      *StudioReport
	TrialTuning []TrialTuningSnapshot
	ReportPath  string
	Runs        int
	Limitations []string
	Details     map[string]any
}

func nonNegIntOrNil(v any) any {
	if n, ok := strictInt(v); ok && n >= 0 {
		return n
	}
	return nil
}

func nonEmptyTextOrNil(v any) any {
	if s, ok := v.(string); ok && s != "" {
		return s
	}
	return nil
}

// pureWindowsStem matches Python PureWindowsPath(p).stem across both POSIX and Windows separators.
func pureWindowsStem(p string) string {
	s := strings.TrimRight(p, `/\`)
	if s == "" {
		return ""
	}
	base := s
	if idx := strings.LastIndexAny(s, `/\`); idx >= 0 {
		base = s[idx+1:]
	}
	if len(base) >= 2 && base[1] == ':' {
		base = base[2:]
	}
	if base == "" || base == "." || base == ".." {
		return base
	}
	if dot := strings.LastIndexByte(base, '.'); dot > 0 {
		return base[:dot]
	}
	return base
}

func modelTitle(model map[string]any) any {
	display := asString(model["display_name"])
	if !genericModelTitles[strings.ToLower(display)] {
		return display
	}
	stem := pureWindowsStem(asString(model["local_path"]))
	packing := asString(model["packing"])
	if packing != "" && strings.HasSuffix(stem, "-"+packing) {
		stem = stem[:len(stem)-len(packing)-1]
	}
	title := strings.ReplaceAll(stem, "-", " ")
	if title == "" {
		return nil
	}
	return title
}

// ProfileView builds the frozen profile section of a Studio report run entry.
func ProfileView(data *analysis.TrialData) map[string]any {
	engine := asMap(data.Config["engine"])
	env := data.EnvironmentStart
	if env == nil {
		env = map[string]any{}
	}
	engineDoc := map[string]any{
		"binary_path": nonEmptyTextOrNil(engine["binary_path"]),
		"adapter":     engine["adapter"],
		"backend":     engine["backend"],
	}
	if fam := nonEmptyTextOrNil(engine["family"]); fam != nil {
		engineDoc["family"] = fam
	}
	machineDoc := map[string]any{
		"cpu":                nonEmptyTextOrNil(env["cpu_model"]),
		"logical_cpus":       nonNegIntOrNil(env["logical_cpus"]),
		"memory_total_bytes": nonNegIntOrNil(env["memory_total_bytes"]),
	}
	if gpu := analysis.EnvironmentGPUSummary(env["gpu"]); gpu != "" {
		machineDoc["gpu"] = gpu
	}
	return map[string]any{
		"title":   modelTitle(asMap(data.Config["model"])),
		"engine":  engineDoc,
		"machine": machineDoc,
	}
}

func buildSVGOutputs(data *analysis.TrialData, prompts map[string]string) []map[string]any {
	out := []map[string]any{}
	for _, item := range analysis.InspectSVGRequests(data) {
		prompt := prompts[item.CaseID]
		if prompt == "" {
			prompt = item.CaseID
		}
		var svgVal any
		if item.SVG != nil {
			svgVal = *item.SVG
		}
		out = append(out, map[string]any{
			"case_id": item.CaseID,
			"prompt":  prompt,
			"status":  item.Status,
			"svg":     svgVal,
			"bytes":   item.Bytes,
		})
	}
	return out
}

func buildRequestView(req map[string]any, prompts, refs map[string]string) map[string]any {
	cid := asString(req["case_id"])
	var qual any
	if sc := asMap(req["score"]); sc != nil {
		qual = sc["quality_state"]
	}
	l03 := asMap(analysis.RequestTiming(req)["L03"])
	row := map[string]any{
		"case_id":        cid,
		"category_label": categoryLabel(asString(req["category"])),
		"state":          req["execution_state"],
		"quality":        qual,
		"latency_ms":     l03["value"],
		"response":       nonEmptyTextOrNil(req["content"]),
	}
	if p := prompts[cid]; p != "" {
		row["prompt"] = p
	}
	if r := refs[cid]; r != "" {
		row["reference_answer"] = r
	}
	return row
}

func buildRunView(data *analysis.TrialData) map[string]any {
	prompts := map[string]string{}
	refs := map[string]string{}
	for _, c := range asMapSlice(data.Bundle["cases"]) {
		cid := asString(c["case_id"])
		prompts[cid] = asString(c["prompt"])
		cat := asString(c["category"])
		if cat != "performance" && cat != "svg" {
			refs[cid] = asString(c["reference_answer"])
		}
	}
	compRate := asMap(data.Summary["completion_rate"])
	conditions := asMap(data.Config["conditions"])
	reqViews := make([]map[string]any, len(data.Requests))
	for i, req := range data.Requests {
		reqViews[i] = buildRequestView(req, prompts, refs)
	}
	run := map[string]any{
		"source": map[string]any{
			"run_id": data.SourceRef["run_id"],
			"path":   data.SourceRef["path"],
		},
		"model":      asMap(data.Config["model"])["display_name"],
		"threads":    nonNegIntOrNil(conditions["threads"]),
		"diagnostic": data.Run["diagnostic"],
		"facets": map[string]any{
			"bundle_label": asString(data.Bundle["bundle_id"]) + " · " + asString(data.Bundle["version"]),
		},
		"profile": ProfileView(data),
		"summary": map[string]any{
			"completion_rate": map[string]any{
				"numerator":   compRate["numerator"],
				"denominator": compRate["denominator"],
				"excluded":    compRate["excluded"],
			},
			"stop_reason": data.Summary["stop_reason"],
		},
		"dashboard": DashboardView(data.Summary, data.Requests, data.Samples),
		"requests":  reqViews,
	}
	if ctx, ok := strictInt(conditions["context_size"]); ok && ctx >= 1 {
		run["context_size"] = ctx
	}
	if svgOut := buildSVGOutputs(data, prompts); len(svgOut) > 0 {
		run["svg_outputs"] = svgOut
	}
	return run
}

// BuildStudioReport projects 1..100 verified trial runs into a schema-validated studio.json v3 document,
// matching cli/src/inferyard/reporting/studio_report.py:build_studio_report.
func BuildStudioReport(roots []string) (map[string]any, error) {
	return BuildStudioReportContext(context.Background(), roots)
}

func extractTrialTuningSnapshot(rid string, td *analysis.TrialData) TrialTuningSnapshot {
	snap := TrialTuningSnapshot{RunID: rid}
	if td == nil {
		return snap
	}
	if td.Evidence != nil {
		if obs, err := td.Evidence.Observation("startup_parameters", "pre_idle", ""); err == nil && len(obs) > 0 {
			snap.StartupParameters = obs
		}
	}
	if td.Summary != nil {
		if rawMC, ok := td.Summary["measurement_context"].(map[string]any); ok && len(rawMC) > 0 {
			snap.MeasurementContext = rawMC
		}
	}
	return snap
}

// BuildStudioReportContext is like BuildStudioReport but honors ctx cancellation between runs.
func BuildStudioReportContext(ctx context.Context, roots []string) (map[string]any, error) {
	doc, _, err := buildStudioReportContextDetailed(ctx, roots)
	return doc, err
}

func buildStudioReportContextDetailed(ctx context.Context, roots []string) (map[string]any, []TrialTuningSnapshot, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if len(roots) == 0 || len(roots) > 100 {
		return nil, nil, evidence.NewEvidenceError("report_requires_1_to_100_trials")
	}
	runs := make([]map[string]any, 0, len(roots))
	tuningSnaps := make([]TrialTuningSnapshot, 0, len(roots))
	seen := make(map[string]bool, len(roots))
	for _, root := range roots {
		if ctx != nil && ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		td, err := analysis.ComparisonInput(root, true)
		if err != nil {
			return nil, nil, err
		}
		rid := asString(td.SourceRef["run_id"])
		if seen[rid] {
			return nil, nil, evidence.NewEvidenceError("duplicate_report_run")
		}
		seen[rid] = true
		runs = append(runs, buildRunView(td))
		tuningSnaps = append(tuningSnaps, extractTrialTuningSnapshot(rid, td))
	}
	doc := map[string]any{
		"schema_version": analysis.SchemaVersion,
		"kind":           StudioReportKind,
		"runs":           runs,
	}
	if err := validateStudioReportDoc(doc); err != nil {
		return nil, nil, err
	}
	return doc, tuningSnaps, nil
}

// WriteStudioReport builds studio.json v3 and atomically writes it into outDir.
func WriteStudioReport(roots []string, outDir string) (StudioReportResult, error) {
	return WriteStudioReportContext(context.Background(), roots, outDir)
}

// WriteStudioReportContext builds studio.json v3 and writes it into outDir unless ctx is canceled.
func WriteStudioReportContext(ctx context.Context, roots []string, outDir string) (StudioReportResult, error) {
	doc, tuningSnaps, err := buildStudioReportContextDetailed(ctx, roots)
	if err != nil {
		return StudioReportResult{}, err
	}
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		return StudioReportResult{}, err
	}
	if ctx != nil && ctx.Err() != nil {
		return StudioReportResult{}, ctx.Err()
	}
	if err := WriteFiles(outDir, roots, map[string][]byte{"studio.json": raw}); err != nil {
		return StudioReportResult{}, err
	}
	runs := asMapSlice(doc["runs"])
	reportPath := filepath.Join(outDir, "studio.json")
	var typedReport *StudioReport
	if parsed, tErr := StudioReportFromMap(doc); tErr == nil {
		typedReport = &parsed
	}
	return StudioReportResult{
		Document:    doc,
		Report:      typedReport,
		TrialTuning: tuningSnaps,
		ReportPath:  reportPath,
		Runs:        len(runs),
		Limitations: []string{"runs_are_not_pooled", "local_private_report_not_public_export"},
		Details: map[string]any{
			"runs":   len(runs),
			"report": reportPath,
		},
	}, nil
}

// ReadStudioReport reads and validates a saved studio.json v3 document from either
// a report directory containing studio.json or a direct studio.json file path.
func ReadStudioReport(path string) (map[string]any, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, evidence.NewEvidenceError("invalid_json_evidence")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, evidence.NewEvidenceError("unsafe_evidence_symlink")
	}
	target := path
	if info.IsDir() {
		target, err = evidence.LocalFile(path, "studio.json")
		if err != nil {
			return nil, err
		}
	}
	doc, err := evidence.ReadJSONObject(target)
	if err != nil {
		return nil, err
	}
	if err := validateStudioReportDoc(doc); err != nil {
		return nil, err
	}
	return doc, nil
}
