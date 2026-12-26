package reporting

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

const (
	StudioReportKind          = "studio-report.v1"
	StudioReportSchemaVersion = 3
	StudioMaxSVGBytes         = scoring.MaxSVGBytes
)

var (
	ErrStoreRunIncomplete = errors.New("reporting: run not fully indexed in workspace.db")
	genericModelTitles    = map[string]bool{"hf": true, "unknown": true, "local": true, "模型": true}
	studioCategories      = [][2]string{
		{"instruction", "指令遵循"}, {"extraction", "信息提取"}, {"qa", "知识问答"},
		{"math", "数学计算"}, {"classification", "文本分类"}, {"structured", "结构化输出"},
		{"os_windows", "Windows 操作"}, {"os_linux", "Linux 操作"}, {"os_macos", "macOS 操作"},
	}
)

type StudioReport struct {
	SchemaVersion int         `json:"schema_version"`
	Kind          string      `json:"kind"`
	Runs          []StudioRun `json:"runs" strict:"nonempty"`
}
type StudioRun struct {
	Source      StudioSource      `json:"source"`
	Model       string            `json:"model"`
	Threads     *int64            `json:"threads"`
	ContextSize *int64            `json:"context_size,omitempty" strict:"pos"`
	Diagnostic  bool              `json:"diagnostic"`
	Facets      StudioFacets      `json:"facets"`
	Profile     StudioProfile     `json:"profile"`
	Summary     StudioSummary     `json:"summary"`
	Dashboard   StudioDashboard   `json:"dashboard"`
	Requests    []StudioRequest   `json:"requests"`
	SVGOutputs  []StudioSVGOutput `json:"svg_outputs,omitempty" strict:"nonempty"`
}
type StudioSource struct {
	RunID string `json:"run_id"`
	Path  string `json:"path"`
}
type StudioFacets struct {
	BundleLabel string `json:"bundle_label"`
}
type StudioProfile struct {
	Title   *string       `json:"title"`
	Engine  StudioEngine  `json:"engine"`
	Machine StudioMachine `json:"machine"`
}
type StudioEngine struct {
	BinaryPath *string `json:"binary_path"`
	Adapter    string  `json:"adapter"`
	Backend    string  `json:"backend"`
	Family     *string `json:"family,omitempty"`
}
type StudioMachine struct {
	CPU              *string `json:"cpu"`
	GPU              *string `json:"gpu,omitempty"`
	LogicalCPUs      *int64  `json:"logical_cpus"`
	MemoryTotalBytes *int64  `json:"memory_total_bytes"`
}
type StudioCounts struct {
	Numerator   *int64 `json:"numerator" strict:"nonnull"`
	Denominator *int64 `json:"denominator" strict:"nonnull"`
	Excluded    *int64 `json:"excluded" strict:"nonnull"`
}
type StudioSummary struct {
	CompletionRate StudioCounts `json:"completion_rate"`
	StopReason     string       `json:"stop_reason"`
}
type StudioQuality struct {
	StudioCounts
	Complete bool    `json:"complete"`
	Reason   *string `json:"reason"`
}
type StudioCategory struct {
	ID    string       `json:"id"`
	Label string       `json:"label"`
	Rate  StudioCounts `json:"rate"`
}
type StudioLatency struct {
	SampleCount *int64   `json:"sample_count" strict:"nonnull"`
	Excluded    *int64   `json:"excluded" strict:"nonnull"`
	Min         *float64 `json:"min"`
	P50         *float64 `json:"p50"`
	P95         *float64 `json:"p95"`
	Max         *float64 `json:"max"`
}
type StudioThroughput struct {
	RequestsPerSecond           *float64 `json:"requests_per_second"`
	RequestsPerSecondReason     *string  `json:"requests_per_second_reason"`
	OutputTokensPerSecond       *float64 `json:"output_tokens_per_second"`
	OutputTokensPerSecondReason *string  `json:"output_tokens_per_second_reason"`
	GoodputPerSecond            *float64 `json:"goodput_per_second"`
	GoodputPerSecondReason      *string  `json:"goodput_per_second_reason"`
	DecodeTokensPerSecond       *float64 `json:"decode_tokens_per_second" strict:"opt"`
	DecodeTokensPerSecondReason *string  `json:"decode_tokens_per_second_reason" strict:"opt"`
}
type StudioOutputBlockIntervals struct {
	IntervalCount int64    `json:"interval_count"`
	RequestCount  int64    `json:"request_count"`
	Min           *float64 `json:"min"`
	P50           *float64 `json:"p50"`
	P95           *float64 `json:"p95"`
	P95Reason     *string  `json:"p95_reason"`
	Max           *float64 `json:"max"`
	Reason        *string  `json:"reason"`
}
type StudioDashboard struct {
	Quality                      StudioQuality               `json:"quality"`
	Categories                   []StudioCategory            `json:"categories"`
	Latency                      StudioLatency               `json:"latency"`
	SampledPeakRSSBytes          *float64                    `json:"sampled_peak_rss_bytes"`
	SampledPeakRSSReason         *string                     `json:"sampled_peak_rss_reason"`
	SampledMinimumAvailableBytes *float64                    `json:"sampled_minimum_available_bytes"`
	MinimumAvailableReason       *string                     `json:"minimum_available_reason"`
	SampledPeakGPUMemoryBytes    *float64                    `json:"sampled_peak_gpu_memory_bytes" strict:"opt"`
	SampledPeakGPUMemoryReason   *string                     `json:"sampled_peak_gpu_memory_reason" strict:"opt"`
	Throughput                   *StudioThroughput           `json:"throughput" strict:"opt,nonnull"`
	OutputBlockIntervals         *StudioOutputBlockIntervals `json:"output_block_intervals" strict:"opt,nonnull"`
}
type StudioRequest struct {
	CaseID          string      `json:"case_id"`
	CategoryLabel   string      `json:"category_label"`
	State           string      `json:"state"`
	Quality         *string     `json:"quality"`
	LatencyMS       *float64    `json:"latency_ms"`
	Prompt          *string     `json:"prompt,omitempty" strict:"nonnull,empty"`
	Response        *string     `json:"response,omitempty" strict:"empty"`
	ReferenceAnswer *string     `json:"reference_answer,omitempty" strict:"empty"`
	RuleChecks      []RuleCheck `json:"rule_checks,omitempty"`
}
type StudioSVGOutput struct {
	CaseID string  `json:"case_id"`
	Prompt string  `json:"prompt"`
	Status string  `json:"status"`
	SVG    *string `json:"svg"`
	Bytes  int64   `json:"bytes"`
}
type TrialTuningSnapshot struct {
	RunID              string
	StartupParameters  map[string]any
	MeasurementContext map[string]any
}
type StudioReportResult struct {
	Document    map[string]any
	Report      *StudioReport
	TrialTuning []TrialTuningSnapshot
	ReportPath  string
	Runs        int
	Limitations []string
	Details     map[string]any
}

func studioCategoryLabel(id string) string {
	for _, c := range studioCategories {
		if c[0] == id {
			return c[1]
		}
	}
	return id
}

func StudioReportFromMap(doc map[string]any) (StudioReport, error) {
	sv, ok := strictInt(asMap(doc)["schema_version"])
	if doc == nil || !ok || sv != StudioReportSchemaVersion || asString(doc["kind"]) != StudioReportKind || len(asMapSlice(doc["runs"])) == 0 {
		return StudioReport{}, errors.New("invalid studio report header")
	}
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		return StudioReport{}, err
	}
	var rep StudioReport
	if err := json.Unmarshal(raw, &rep); err != nil {
		return StudioReport{}, err
	}
	for i := range rep.Runs {
		if rep.Runs[i].Requests == nil {
			rep.Runs[i].Requests = []StudioRequest{}
		}
		if rep.Runs[i].Dashboard.Categories == nil {
			rep.Runs[i].Dashboard.Categories = []StudioCategory{}
		}
	}
	return rep, nil
}

func BuildStudioReport(roots []string) (map[string]any, error) {
	return BuildStudioReportContext(context.Background(), roots)
}

func BuildStudioReportContext(ctx context.Context, roots []string) (map[string]any, error) {
	res, _, err := WriteStudioReportWithStoreContext(ctx, nil, roots, "")
	return res.Document, err
}

func BuildStudioReportFromStore(ctx context.Context, wsDB *store.WorkspaceDB, runKeys []string) (map[string]any, []TrialTuningSnapshot, error) {
	if wsDB == nil {
		return nil, nil, ErrStoreRunIncomplete
	}
	rep, snaps, err := buildStudioReport(ctx, runKeys, func(c context.Context, k string) (*analysis.TrialData, TrialTuningSnapshot, error) {
		return loadTrialDataFromStore(c, wsDB, k)
	})
	if err != nil {
		return nil, nil, err
	}
	res, _, err := finalizeStudioReport(ctx, rep, snaps, nil, "")
	return res.Document, snaps, err
}

func WriteStudioReport(roots []string, outDir string) (StudioReportResult, error) {
	return WriteStudioReportContext(context.Background(), roots, outDir)
}

func WriteStudioReportContext(ctx context.Context, roots []string, outDir string) (StudioReportResult, error) {
	res, _, err := WriteStudioReportWithStoreContext(ctx, nil, roots, outDir)
	return res, err
}

func WriteStudioReportWithStoreContext(ctx context.Context, wsDB *store.WorkspaceDB, roots []string, outDir string) (StudioReportResult, []byte, error) {
	var rep *StudioReport
	var snaps []TrialTuningSnapshot
	var err error
	if wsDB != nil {
		rep, snaps, err = buildStudioReport(ctx, roots, func(c context.Context, k string) (*analysis.TrialData, TrialTuningSnapshot, error) {
			return loadTrialDataFromStore(c, wsDB, k)
		})
	}
	if wsDB == nil || errors.Is(err, ErrStoreRunIncomplete) {
		rep, snaps, err = buildStudioReport(ctx, roots, loadTrialFromDisk)
	}
	if err != nil {
		return StudioReportResult{}, nil, err
	}
	return finalizeStudioReport(ctx, rep, snaps, roots, outDir)
}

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
		if target, err = evidence.LocalFile(path, "studio.json"); err != nil {
			return nil, err
		}
	}
	doc, err := evidence.ReadJSONObject(target)
	if err != nil {
		return nil, err
	}
	rep, err := StudioReportFromMap(doc)
	if err != nil || len(rep.Runs) > 100 {
		return nil, &evidence.ContractError{Field: "studio_report", Reason: "invalid studio report"}
	}
	seen := make(map[string]bool, len(rep.Runs))
	for _, run := range rep.Runs {
		if run.Source.RunID == "" || seen[run.Source.RunID] {
			return nil, &evidence.ContractError{Field: "studio_report.runs", Reason: "duplicate or empty run_id"}
		}
		seen[run.Source.RunID] = true
	}
	return doc, nil
}

func finalizeStudioReport(ctx context.Context, rep *StudioReport, snaps []TrialTuningSnapshot, roots []string, outDir string) (StudioReportResult, []byte, error) {
	raw, err := canonicaljson.MarshalCompact(rep)
	if err != nil {
		return StudioReportResult{}, nil, err
	}
	if ctx != nil && ctx.Err() != nil {
		return StudioReportResult{}, nil, ctx.Err()
	}
	reportPath := ""
	if outDir != "" {
		if err := WriteFiles(outDir, roots, map[string][]byte{"studio.json": raw}); err != nil {
			return StudioReportResult{}, nil, err
		}
		reportPath = filepath.Join(outDir, "studio.json")
	}
	parsed, err := canonicaljson.ParseStrict(raw)
	if err != nil {
		return StudioReportResult{}, nil, err
	}
	doc, _ := parsed.(map[string]any)
	return StudioReportResult{
		Document: doc, Report: rep, TrialTuning: snaps, ReportPath: reportPath, Runs: len(rep.Runs),
		Limitations: []string{"runs_are_not_pooled", "local_private_report_not_public_export"},
		Details:     map[string]any{"runs": len(rep.Runs), "report": reportPath},
	}, raw, nil
}

func loadTrialFromDisk(_ context.Context, root string) (*analysis.TrialData, TrialTuningSnapshot, error) {
	td, err := analysis.ComparisonInput(root, true)
	if err != nil {
		return nil, TrialTuningSnapshot{}, err
	}
	snap := TrialTuningSnapshot{RunID: asString(td.SourceRef["run_id"]), MeasurementContext: asMap(td.Summary["measurement_context"])}
	if td.Evidence != nil {
		if obs, err := td.Evidence.Observation("startup_parameters", "pre_idle", ""); err == nil && len(obs) > 0 {
			snap.StartupParameters = obs
		}
	}
	return td, snap, nil
}

func buildStudioReport(ctx context.Context, keys []string, load func(context.Context, string) (*analysis.TrialData, TrialTuningSnapshot, error)) (*StudioReport, []TrialTuningSnapshot, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if len(keys) == 0 || len(keys) > 100 {
		return nil, nil, evidence.NewEvidenceError("report_requires_1_to_100_trials")
	}
	runs, snaps, seen := make([]StudioRun, 0, len(keys)), make([]TrialTuningSnapshot, 0, len(keys)), make(map[string]bool, len(keys))
	for _, key := range keys {
		if ctx != nil && ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		td, snap, err := load(ctx, key)
		if err != nil {
			return nil, nil, err
		}
		rid := asString(td.SourceRef["run_id"])
		if seen[rid] {
			return nil, nil, evidence.NewEvidenceError("duplicate_report_run")
		}
		seen[rid], runs, snaps = true, append(runs, buildStudioRun(td)), append(snaps, snap)
	}
	return &StudioReport{SchemaVersion: StudioReportSchemaVersion, Kind: StudioReportKind, Runs: runs}, snaps, nil
}

func buildStudioRun(td *analysis.TrialData) StudioRun {
	prompts, refs, casesByID := map[string]string{}, map[string]string{}, map[string]map[string]any{}
	for _, c := range asMapSlice(td.Bundle["cases"]) {
		cid := asString(c["case_id"])
		casesByID[cid] = c
		prompts[cid] = asString(c["prompt"])
		if cat := asString(c["category"]); cat != "performance" && cat != "svg" {
			refs[cid] = asString(c["reference_answer"])
		}
	}
	reqs := make([]StudioRequest, len(td.Requests))
	for i, req := range td.Requests {
		cid := asString(req["case_id"])
		reqs[i] = StudioRequest{
			CaseID: cid, CategoryLabel: studioCategoryLabel(asString(req["category"])), State: asString(req["execution_state"]),
			Quality:   optStrPtr(asMap(req["score"])["quality_state"]),
			LatencyMS: optFloat64Ptr(asMap(analysis.RequestTiming(req)["L03"])["value"]),
			Prompt:    nonEmptyStrPtr(prompts[cid]), Response: nonEmptyStrPtr(req["content"]), ReferenceAnswer: nonEmptyStrPtr(refs[cid]),
			RuleChecks: extractRequestRuleChecks(req, casesByID[cid]),
		}
	}
	var svgs []StudioSVGOutput
	for _, item := range analysis.InspectSVGRequests(td) {
		p := prompts[item.CaseID]
		if p == "" {
			p = item.CaseID
		}
		svgs = append(svgs, StudioSVGOutput{CaseID: item.CaseID, Prompt: p, Status: item.Status, SVG: item.SVG, Bytes: int64(item.Bytes)})
	}
	eng, env, conds := asMap(td.Config["engine"]), td.EnvironmentStart, asMap(td.Config["conditions"])
	var ctxSize *int64
	if v, ok := strictInt(conds["context_size"]); ok && v >= 1 {
		ctxSize = &v
	}
	compRate, _ := studioCountsFromMap(asMap(td.Summary["completion_rate"]))
	return StudioRun{
		Source: StudioSource{RunID: asString(td.SourceRef["run_id"]), Path: asString(td.SourceRef["path"])},
		Model:  asString(asMap(td.Config["model"])["display_name"]), Threads: nonNegInt64Ptr(conds["threads"]),
		ContextSize: ctxSize, Diagnostic: asBool(td.Run["diagnostic"]),
		Facets: StudioFacets{BundleLabel: asString(td.Bundle["bundle_id"]) + " · " + asString(td.Bundle["version"])},
		Profile: StudioProfile{
			Title: modelTitle(asMap(td.Config["model"])),
			Engine: StudioEngine{
				BinaryPath: nonEmptyStrPtr(eng["binary_path"]), Adapter: asString(eng["adapter"]),
				Backend: asString(eng["backend"]), Family: nonEmptyStrPtr(eng["family"]),
			},
			Machine: StudioMachine{
				CPU: nonEmptyStrPtr(asMap(env)["cpu_model"]), GPU: nonEmptyStrPtr(analysis.EnvironmentGPUSummary(asMap(env)["gpu"])),
				LogicalCPUs: nonNegInt64Ptr(asMap(env)["logical_cpus"]), MemoryTotalBytes: nonNegInt64Ptr(asMap(env)["memory_total_bytes"]),
			},
		},
		Summary:    StudioSummary{CompletionRate: compRate, StopReason: asString(td.Summary["stop_reason"])},
		Dashboard:  buildStudioDashboard(td.Summary, td.Requests, td.Samples),
		Requests:   reqs,
		SVGOutputs: svgs,
	}
}

func modelTitle(model map[string]any) *string {
	display := asString(model["display_name"])
	if !genericModelTitles[strings.ToLower(display)] {
		return nonEmptyStrPtr(display)
	}
	s := strings.TrimRight(asString(model["local_path"]), `/\`)
	if idx := strings.LastIndexAny(s, `/\`); idx >= 0 {
		s = s[idx+1:]
	}
	if len(s) >= 2 && s[1] == ':' {
		s = s[2:]
	}
	if dot := strings.LastIndexByte(s, '.'); s != "." && s != ".." && dot > 0 {
		s = s[:dot]
	}
	if packing := asString(model["packing"]); packing != "" {
		s = strings.TrimSuffix(s, "-"+packing)
	}
	return nonEmptyStrPtr(strings.ReplaceAll(s, "-", " "))
}

func studioCountsFromMap(m map[string]any) (StudioCounts, bool) {
	c := StudioCounts{
		Numerator:   reqInt64Ptr(m["numerator"]),
		Denominator: reqInt64Ptr(m["denominator"]),
		Excluded:    reqInt64Ptr(m["excluded"]),
	}
	return c, c.Numerator != nil && c.Denominator != nil && c.Excluded != nil
}

type memorySummary struct {
	reason string
	byType map[string]map[string]*float64
}

func computeMemorySummary(samples []map[string]any) memorySummary {
	out := memorySummary{byType: map[string]map[string]*float64{"service_rss": {}, "system_mem_available": {}, "service_gpu_memory": {}}}
	var hasAny, haveClock bool
	var firstClk any
	for _, s := range samples {
		mn := asString(s["metric_name"])
		bucket, ok := out.byType[mn]
		if !ok || asString(s["phase"]) == "residual" || strings.HasSuffix(asString(s["source"]), ":cycle_confirmed_idle") {
			continue
		}
		hasAny = true
		if !haveClock {
			firstClk, haveClock = s["clock_id"], true
		} else if s["clock_id"] != firstClk {
			out.reason = "resource_clock_mismatch"
			return out
		}
		src := asString(s["source"])
		cur, exists := bucket[src]
		if !exists {
			bucket[src] = nil
		}
		if f, ok := strictFiniteFloat(s["value"]); ok {
			if wantMax := mn != "system_mem_available"; cur == nil || (wantMax && f > *cur) || (!wantMax && f < *cur) {
				bucket[src] = ptr(f)
			}
		}
	}
	if !hasAny {
		out.reason = "resource_samples_missing"
	}
	return out
}

func (m memorySummary) singleSource(metric string) (*float64, *string) {
	if m.reason != "" {
		return nil, ptr(m.reason)
	}
	sources := m.byType[metric]
	if len(sources) > 1 {
		return nil, ptr("multiple_sources")
	}
	for _, v := range sources {
		if v != nil {
			return ptr(*v), nil
		}
	}
	return nil, ptr("resource_samples_missing")
}

func MemoryPeaks(samples []map[string]any) (peakRSS, peakGPU *float64) {
	mv := computeMemorySummary(samples)
	peakRSS, _ = mv.singleSource("service_rss")
	peakGPU, _ = mv.singleSource("service_gpu_memory")
	return peakRSS, peakGPU
}

func buildStudioDashboard(summary map[string]any, requests, samples []map[string]any) StudioDashboard {
	mv := computeMemorySummary(samples)
	rss, rssReason := mv.singleSource("service_rss")
	avail, availReason := mv.singleSource("system_mem_available")
	gpu, gpuReason := mv.singleSource("service_gpu_memory")

	qualities := asMap(asMap(summary["quality"])["Q01"])
	catIDs := make([]string, 0, len(qualities))
	seenCat := make(map[string]bool, len(studioCategories))
	for _, cat := range studioCategories {
		seenCat[cat[0]] = true
		if asMap(qualities[cat[0]]) != nil {
			catIDs = append(catIDs, cat[0])
		}
	}
	var extraCatIDs []string
	for id := range qualities {
		if !seenCat[id] && asMap(qualities[id]) != nil {
			extraCatIDs = append(extraCatIDs, id)
		}
	}
	sort.Strings(extraCatIDs)
	catIDs = append(catIDs, extraCatIDs...)

	cats, allComplete := make([]StudioCategory, 0, len(catIDs)), true
	var numSum, denSum, exclSum int64
	for _, id := range catIDs {
		values := asMap(qualities[id])
		rate := asMap(values["rate"])
		c, countsOK := studioCountsFromMap(rate)
		if countsOK {
			numSum += *c.Numerator
			denSum += *c.Denominator
			exclSum += *c.Excluded
		} else {
			allComplete = false
		}
		_, rateValOK := strictFiniteFloat(rate["value"])
		cats = append(cats, StudioCategory{ID: id, Label: studioCategoryLabel(id), Rate: c})
		allComplete = allComplete && rateValOK
	}
	complete := len(cats) > 0 && allComplete
	var qualReason *string
	if !complete {
		qualReason = ptr("quality_incomplete_or_not_applicable")
	}

	measured, decVals, decReasons, decOrder := make([]float64, 0, len(requests)), make([]float64, 0, len(requests)), map[string]int{}, []string{}
	for _, row := range requests {
		if asString(row["execution_state"]) != "completed" {
			continue
		}
		t := analysis.RequestTiming(row)
		if v, ok := strictFiniteFloat(asMap(t["L03"])["value"]); ok {
			measured = append(measured, v)
		}
		if l07 := asMap(t["L07"]); l07 != nil {
			if v, ok := strictFiniteFloat(l07["value"]); ok {
				decVals = append(decVals, v)
			} else if r := asString(l07["reason"]); r != "" {
				if _, seen := decReasons[r]; !seen {
					decOrder = append(decOrder, r)
				}
				decReasons[r]++
			}
		}
	}
	latStats := analysis.Distribution(measured)
	var decVal *float64
	var decReason *string
	if len(decVals) > 0 {
		decVal = optFloat64Ptr(analysis.Distribution(decVals)["p50"])
	} else if len(decOrder) == 0 {
		decReason = ptr("no_completed_requests")
	} else {
		best := decOrder[0]
		for _, r := range decOrder[1:] {
			if decReasons[r] > decReasons[best] {
				best = r
			}
		}
		decReason = &best
	}

	type mKey struct{ id, stat string }
	obsMap, pooledL05, l05Reqs := map[mKey]map[string]any{}, map[string]map[string]any{}, map[any]bool{}
	for _, m := range asMapSlice(summary["metric_observations"]) {
		mid, stat := asString(m["metric_id"]), asString(m["statistic"])
		obsMap[mKey{mid, stat}] = m
		if mid == "L05" && strings.HasPrefix(stat, "pooled_") {
			pooledL05[stat] = m
		} else if mid == "L05" && strings.HasPrefix(stat, "within_request_") && m["value"] != nil {
			l05Reqs[m["request_id"]] = true
		}
	}
	obsPair := func(id, stat string) (*float64, *string) {
		if m, ok := obsMap[mKey{id, stat}]; ok {
			return optFloat64Ptr(m["value"]), optStrPtr(m["missing_reason"])
		}
		return nil, ptr("observation_missing")
	}
	rps, rpsR := obsPair("N01", "requests_per_second")
	tps, tpsR := obsPair("N04", "output_tokens_per_second")
	gp, gpR := obsPair("N02", "goodput_per_second")

	iv := &StudioOutputBlockIntervals{RequestCount: int64(len(l05Reqs)), P95Reason: ptr("insufficient_samples"), Reason: ptr("observation_missing")}
	if anchor, ok := pooledL05["pooled_min"]; ok {
		cnt, _ := strictInt(anchor["sample_count"])
		var p95R *string
		if cnt < 20 {
			p95R = ptr("insufficient_samples")
		}
		statF := func(name string) *float64 { return optFloat64Ptr(pooledL05["pooled_"+name]["value"]) }
		iv = &StudioOutputBlockIntervals{
			IntervalCount: cnt, RequestCount: int64(len(l05Reqs)), Min: statF("min"), P50: statF("p50"),
			P95: statF("p95"), P95Reason: p95R, Max: statF("max"), Reason: optStrPtr(anchor["missing_reason"]),
		}
	}

	return StudioDashboard{
		Quality:    StudioQuality{StudioCounts: StudioCounts{Numerator: ptr(numSum), Denominator: ptr(denSum), Excluded: ptr(exclSum)}, Complete: complete, Reason: qualReason},
		Categories: cats,
		Latency: StudioLatency{
			SampleCount: reqInt64Ptr(latStats["sample_count"]), Excluded: ptr(int64(len(requests) - len(measured))),
			Min: optFloat64Ptr(latStats["min"]), P50: optFloat64Ptr(latStats["p50"]), P95: optFloat64Ptr(latStats["p95"]), Max: optFloat64Ptr(latStats["max"]),
		},
		SampledPeakRSSBytes: rss, SampledPeakRSSReason: rssReason,
		SampledMinimumAvailableBytes: avail, MinimumAvailableReason: availReason,
		SampledPeakGPUMemoryBytes: gpu, SampledPeakGPUMemoryReason: gpuReason,
		Throughput: &StudioThroughput{
			RequestsPerSecond: rps, RequestsPerSecondReason: rpsR, OutputTokensPerSecond: tps, OutputTokensPerSecondReason: tpsR,
			GoodputPerSecond: gp, GoodputPerSecondReason: gpR, DecodeTokensPerSecond: decVal, DecodeTokensPerSecondReason: decReason,
		},
		OutputBlockIntervals: iv,
	}
}

func DashboardView(summary map[string]any, requests, samples []map[string]any) map[string]any {
	raw, _ := json.Marshal(buildStudioDashboard(summary, requests, samples))
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return out
}

func loadTrialDataFromStore(ctx context.Context, wsDB *store.WorkspaceDB, key string) (*analysis.TrialData, TrialTuningSnapshot, error) {
	var rec store.RunRecord
	var found bool
	var err error
	if resolved, rErr := evidence.ResolvePath(key); rErr == nil && resolved != "" {
		rec, found, err = wsDB.GetRunByPath(ctx, resolved)
	}
	if err == nil && !found {
		rec, found, err = wsDB.GetRunByPath(ctx, key)
	}
	if err == nil && !found {
		rec, found, err = wsDB.GetRun(ctx, key)
	}
	if err != nil {
		return nil, TrialTuningSnapshot{}, err
	}
	stale := rec.SourceMTimeNS > 0 && rec.RunPath != "" && !strings.HasPrefix(rec.RunPath, "db://") && analysis.RunDirSignatureMTime(rec.RunPath) > rec.SourceMTimeNS
	summaryDoc, configDoc := parseStrictJSONMap(rec.SummaryJSON), parseStrictJSONMap(rec.ConfigSnapshotJSON)
	if !found || !rec.Sealed || rec.IsAgentBench || !rec.TelemetryIndexed || stale ||
		len(summaryDoc) == 0 || summaryDoc["completion_rate"] == nil || summaryDoc["stop_reason"] == nil || len(configDoc) == 0 {
		return nil, TrialTuningSnapshot{}, ErrStoreRunIncomplete
	}
	bundleRec, foundBundle, err := wsDB.GetBundle(ctx, rec.BundleSHA256)
	if err == nil && !foundBundle && rec.BundleID != "" {
		bundleRec, foundBundle, err = wsDB.GetBundleByID(ctx, rec.BundleID, rec.BundleVersion)
	}
	if err != nil {
		return nil, TrialTuningSnapshot{}, err
	}
	bundleDoc := parseStrictJSONMap(string(bundleRec.PayloadJSON))
	if !foundBundle || len(bundleDoc) == 0 {
		return nil, TrialTuningSnapshot{}, ErrStoreRunIncomplete
	}
	cases, err := wsDB.ListRunCases(ctx, rec.RunID, store.Budget{})
	if err != nil {
		return nil, TrialTuningSnapshot{}, err
	}
	if len(cases) == 0 && rec.TotalCases > 0 {
		return nil, TrialTuningSnapshot{}, ErrStoreRunIncomplete
	}
	telemetry, err := wsDB.ListRunTelemetry(ctx, rec.RunID, store.Budget{})
	if err != nil {
		return nil, TrialTuningSnapshot{}, err
	}
	requests, samples := make([]map[string]any, len(cases)), make([]map[string]any, 0, len(telemetry))
	for i, c := range cases {
		requests[i] = storeCaseToRequestMap(c)
	}
	for _, t := range telemetry {
		if m := parseStrictJSONMap(t.PayloadJSON); len(m) > 0 && m["metric_name"] != nil {
			samples = append(samples, m)
			continue
		}
		if t.MetricName == "" {
			continue
		}
		var val any
		if (t.MetricName == "service_rss" || t.MetricName == "system_mem_available") && t.RSSBytes != nil {
			val = float64(*t.RSSBytes)
		} else if t.MetricName == "service_gpu_memory" && t.VRAMBytes != nil {
			val = float64(*t.VRAMBytes)
		}
		row := map[string]any{"seq": t.Seq, "phase": t.Phase, "request_id": t.RequestID, "metric_name": t.MetricName, "source": t.Source, "clock_id": t.ClockID, "value": val}
		if t.MonotonicNS != nil {
			row["monotonic_ns"] = *t.MonotonicNS
		}
		samples = append(samples, row)
	}
	envStart := parseStrictJSONMap(rec.EnvSnapshotJSON)
	if envStart == nil {
		envStart = map[string]any{}
	}
	td := &analysis.TrialData{
		Root: rec.RunPath, Run: map[string]any{"run_id": rec.RunID, "diagnostic": rec.Diagnostic, "kind": rec.Kind, "relation": rec.Relation},
		Config: configDoc, Bundle: bundleDoc, Requests: requests, Samples: samples, Summary: summaryDoc,
		ManifestSealed: rec.Sealed, EnvironmentStart: envStart, SourceRef: map[string]any{"run_id": rec.RunID, "path": rec.RunPath},
	}
	return td, TrialTuningSnapshot{
		RunID: rec.RunID, StartupParameters: parseStrictJSONMap(rec.StartupParamsJSON), MeasurementContext: asMap(summaryDoc["measurement_context"]),
	}, nil
}

func storeCaseToRequestMap(c store.RunCaseRecord) map[string]any {
	row := parseStrictJSONMap(c.PayloadJSON)
	if row == nil {
		row = map[string]any{}
	}
	row["case_id"], row["category"], row["execution_state"], row["quality_state"] = c.CaseID, c.Category, c.ExecutionState, c.QualityState
	if c.ResponseText != "" {
		row["content"] = c.ResponseText
	} else if _, exists := row["content"]; !exists {
		row["content"] = ""
	}
	for k, v := range map[string]string{
		"request_id": c.RequestID, "reasoning": c.ReasoningText, "raw_finish_reason": c.RawFinishReason,
		"error_category": c.ErrorCategory, "token_source": c.TokenSource, "token_scope": c.TokenScope,
	} {
		if v != "" {
			row[k] = v
		}
	}
	for k, p := range map[string]*int64{
		"t_send_ns": c.TSendNS, "t_first_content_ns": c.TFirstContentNS, "t_first_answer_ns": c.TFirstAnswerNS,
		"t_terminal_ns": c.TTerminalNS, "completion_tokens": c.CompletionTokens,
	} {
		if p != nil {
			row[k] = *p
		}
	}
	if sc := parseStrictJSONMap(c.ScoreDetailJSON); len(sc) > 0 {
		row["score"] = sc
	}
	if _, has := row["engine_timings"]; !has && strings.TrimSpace(c.TimingsJSON) != "" && c.TimingsJSON != "{}" {
		if parsed, err := canonicaljson.ParseStrict([]byte(c.TimingsJSON)); err == nil {
			if arr, ok := parsed.([]any); ok {
				row["engine_timings"] = arr
			} else if m, ok := parsed.(map[string]any); ok && len(m) > 0 {
				if et, hasET := m["engine_timings"]; hasET {
					row["engine_timings"] = et
				} else {
					row["engine_timings"] = []any{m}
				}
			}
		}
	}
	return row
}
