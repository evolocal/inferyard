package reporting

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

const (
	ComparisonFormatVersion         = 6
	EngineComparisonV2FormatVersion = 2
	engineComparisonResultFile      = "engine-comparison.json"
	engineComparisonHTMLFile        = "report.html"
	engineComparisonV1Def           = "engine-comparison.v1"
	gibBytes                        = 1024.0 * 1024.0 * 1024.0
)

var (
	engineV2MetricOrder         = []string{"first_content_ms", "first_body_text_ms", "e2e_ms", "output_tokens_per_second", "client_decode_interval_ms"}
	engineV2LegacyProducerKeys  = map[string]bool{"tool_source_sha256": true, "template_sha256": true}
	engineV2CurrentProducerKeys = map[string]bool{"tool_source_sha256": true}
)

type BuildComparisonOptions struct {
	Mode        string
	SourceRoots [][2]string
}

type TuningComparisonReportOptions struct {
	PlanPath, BatchRoot, OutDir, LedgerPath string
	BlockDirs                               []string
	AllowUnsealed                           bool
	Producer                                map[string]any
}

func verifyCanonicalMatch(expected, saved map[string]any, invalidCode, mismatchCode string) error {
	savBytes, err := canonicaljson.MarshalCompact(saved)
	if err != nil {
		return evidence.NewEvidenceError(invalidCode)
	}
	expBytes, err := canonicaljson.MarshalCompact(expected)
	if err != nil {
		return err
	}
	if !bytes.Equal(expBytes, savBytes) {
		return evidence.NewEvidenceError(mismatchCode)
	}
	return nil
}

func restoreSavedPaths(expected, saved any) {
	if em, ok := expected.(map[string]any); ok {
		if sm, okS := saved.(map[string]any); okS {
			for k, v := range em {
				if sv, exists := sm[k]; exists {
					if k == "path" {
						if _, ok1 := v.(string); ok1 {
							if ss, ok2 := sv.(string); ok2 {
								em[k] = ss
								continue
							}
						}
					}
					restoreSavedPaths(v, sv)
				}
			}
		}
		return
	}
	es, ss := asMapSlice(expected), asMapSlice(saved)
	if len(es) > 0 && len(es) == len(ss) {
		for i := range es {
			restoreSavedPaths(es[i], ss[i])
		}
	}
}

func buildComparisonWithLoaded(ctx context.Context, leftTD, rightTD *analysis.TrialData, mode string) (map[string]any, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	result, err := analysis.CompareTrials(leftTD, rightTD, analysis.CompareTrialsOptions{Mode: mode})
	if err != nil {
		return nil, err
	}
	var reqMode any
	if mode != "" {
		reqMode = mode
	}
	sides := make([]map[string]any, 2)
	for i, td := range []*analysis.TrialData{leftTD, rightTD} {
		sides[i] = map[string]any{
			"run_id": td.Run["run_id"], "completeness": td.Summary["completeness"], "counts": td.Summary["counts"],
			"completion_rate": td.Summary["completion_rate"], "quality": td.Summary["quality"], "performance": td.Summary["performance"],
		}
	}
	result["schema_version"], result["format_version"], result["requested_mode"] = analysis.SchemaVersion, ComparisonFormatVersion, reqMode
	result["source_runs"] = []map[string]any{cloneMap(leftTD.SourceRef), cloneMap(rightTD.SourceRef)}
	result["difference_direction"], result["sides"] = "right_minus_left", sides
	return result, nil
}

func WriteComparison(ctx context.Context, leftDir, rightDir, outDir string, opts BuildComparisonOptions) (map[string]any, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	leftTD, err := analysis.ComparisonInput(leftDir, true)
	if err != nil {
		return nil, err
	}
	rightTD, err := analysis.ComparisonInput(rightDir, true)
	if err != nil {
		return nil, err
	}
	result, err := buildComparisonWithLoaded(ctx, leftTD, rightTD, opts.Mode)
	if err != nil {
		return nil, err
	}
	resolvedOut, err := evidence.ResolvePath(outDir)
	if outDir == "" || err != nil {
		return nil, evidence.NewEvidenceError("unsafe_evidence_path")
	}
	stored := cloneMap(result)
	for _, ref := range asMapSlice(stored["source_runs"]) {
		if p, ok := ref["path"].(string); ok {
			ref["path"] = evidence.RelativeSource(p, resolvedOut)
		}
	}
	raw, err := canonicaljson.MarshalCompact(stored)
	if err != nil {
		return nil, err
	}
	return result, WriteFiles(outDir, []string{leftDir, rightDir}, map[string][]byte{"comparison.json": raw})
}

func VerifyComparison(ctx context.Context, root string, sourceRoots [][2]string) (map[string]any, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	compPath, err := evidence.LocalFile(root, "comparison.json")
	if err != nil {
		return nil, err
	}
	savedRaw, err := evidence.ReadJSON(compPath)
	if err != nil {
		return nil, err
	}
	saved, _ := savedRaw.(map[string]any)
	for _, err := range []error{
		evidence.RequireCore(saved, "comparison"),
		evidence.RequireVersion(saved, "format_version", []any{ComparisonFormatVersion}, "comparison"),
		requireOnlyFiles(root, []string{"comparison.json"}, "comparison_format_invalid"),
	} {
		if err != nil {
			return nil, err
		}
	}
	rawSources, ok := saved["source_runs"].([]any)
	if !ok || len(rawSources) != 2 {
		return nil, evidence.NewEvidenceError("comparison_format_invalid")
	}
	var loaded [2]*analysis.TrialData
	sources, expectedSources := make([]map[string]any, 2), make([]map[string]any, 2)
	for i, item := range rawSources {
		ref, okM := item.(map[string]any)
		rawPath, exists := ref["path"]
		if !okM || !exists {
			return nil, evidence.NewEvidenceError("comparison_format_invalid")
		}
		pathStr, okS := rawPath.(string)
		if !okS {
			return nil, evidence.NewEvidenceError("invalid_source_locator")
		}
		resolved, err := evidence.ResolveSourceFrom(root, pathStr, sourceRoots)
		if err != nil {
			return nil, err
		}
		td, err := analysis.ComparisonInput(resolved, true)
		if err != nil {
			return nil, err
		}
		loaded[i], sources[i] = td, ref
		cp := cloneMap(td.SourceRef)
		cp["path"] = ref["path"]
		expectedSources[i] = cp
	}
	if !evidence.ValuesEqual(sources, expectedSources) {
		return nil, evidence.NewEvidenceError("report_comparison_sources_or_order_mismatch")
	}
	rawMode, hasMode := saved["requested_mode"]
	if _, hasPerf := saved["performance_evidence"]; hasPerf || !hasMode {
		return nil, evidence.NewEvidenceError("comparison_format_invalid")
	}
	var mode string
	if rawMode != nil {
		m, okM := rawMode.(string)
		if !okM {
			return nil, evidence.NewEvidenceError("unsupported_comparison_mode")
		}
		mode = m
	}
	expected, err := buildComparisonWithLoaded(ctx, loaded[0], loaded[1], mode)
	if err != nil {
		return nil, err
	}
	restoreSavedPaths(expected, saved)
	if err := verifyCanonicalMatch(expected, saved, "comparison_format_invalid", "comparison_recomputation_mismatch"); err != nil {
		return nil, err
	}
	return map[string]any{"verified": true, "source_runs": 2}, nil
}

func buildEngineComparisonV2(ctx context.Context, planPath, batchRoot, outDir string, producer map[string]any) (map[string]any, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	resolvedOut, err1 := evidence.ResolvePath(outDir)
	resolvedPlan, err2 := evidence.ResolvePath(planPath)
	resolvedBatch, err3 := evidence.ResolvePath(batchRoot)
	if err1 != nil || err2 != nil || err3 != nil {
		return nil, evidence.NewEvidenceError("unsafe_evidence_path")
	}
	document, runs, err := analysis.DeriveComparisonV2WithRuns(ctx, resolvedPlan, resolvedBatch)
	if err != nil {
		return nil, err
	}
	byRunID := make(map[string]*analysis.BatchRun, len(runs))
	for _, br := range runs {
		if br != nil && br.Trial != nil {
			byRunID[asString(br.Trial.Run["run_id"])] = br
		}
	}
	data, sourceRuns := make(map[string]*analysis.TrialData, len(runs)), []map[string]any{}
	for _, row := range asMapSlice(asMap(document["handoff"])["slots"]) {
		runID := asString(row["run_id"])
		br := byRunID[runID]
		if runID == "" || br == nil {
			continue
		}
		trial, err := analysis.ComparisonInput(br.Path, true)
		if err != nil {
			return nil, err
		}
		events, _, err := trial.Evidence.JSONL("events.jsonl")
		if err != nil {
			return nil, err
		}
		analysis.AttachFirstBody(trial, events)
		data[runID] = trial
		ref := cloneMap(trial.SourceRef)
		ref["trial_id"], ref["path"] = row["trial_id"], evidence.RelativeSource(asString(ref["path"]), resolvedOut)
		sourceRuns = append(sourceRuns, ref)
	}
	comparisons := map[string]any{}
	if len(asMap(document["bundles"])) > 0 {
		if comparisons, err = analysis.BundleComparisons(document, data); err != nil {
			return nil, err
		}
	}
	blockers, lims, allCompEligible := map[string]struct{}{}, map[string]struct{}{}, len(comparisons) > 0
	for _, rawComp := range comparisons {
		comp := asMap(rawComp)
		allCompEligible = allCompEligible && asBool(comp["eligible"])
		if blks, ok := toStringSlice(comp["blockers"]); ok {
			for _, b := range blks {
				blockers[b] = struct{}{}
			}
		}
		if ls, ok := toStringSlice(comp["limitations"]); ok {
			for _, l := range ls {
				lims[l] = struct{}{}
			}
		}
	}
	eligible := len(comparisons) > 0 && asBool(document["eligible"]) && allCompEligible
	if !eligible {
		lims["comparison_output_blocked_no_metrics"] = struct{}{}
	}
	for _, row := range asMapSlice(document["diagnostics"]) {
		blockers[asString(row["reason"])] = struct{}{}
	}
	planSHA := asMap(document["plan"])["sha256"]
	return map[string]any{
		"schema_version": analysis.SchemaVersion, "definition": analysis.EngineComparisonV2Definition, "format_version": EngineComparisonV2FormatVersion,
		"plan":    map[string]any{"path": evidence.RelativeSource(resolvedPlan, resolvedOut), "sha256": planSHA},
		"batch":   map[string]any{"path": evidence.RelativeSource(resolvedBatch, resolvedOut), "plan_sha256": planSHA},
		"run_set": document["run_set"], "handoff": document["handoff"], "history_stop": document["history_stop"],
		"bundles": document["bundles"], "comparisons": comparisons, "source_runs": sourceRuns,
		"diagnostics": document["diagnostics"], "eligible": eligible, "blockers": sortedStringSet(blockers),
		"empty_metrics": engineV2EmptyMetrics(document, comparisons), "limitations": sortedStringSet(lims),
		"producer": defaultProducer(producer),
	}, nil
}

func WriteEngineComparisonV2WithProducer(ctx context.Context, planPath, batchRoot, outDir string, producer map[string]any) (map[string]any, error) {
	if planPath == "" || batchRoot == "" || outDir == "" {
		return nil, &evidence.ContractError{Field: "compare_engines.input", Reason: "compare-engines requires --plan, --batch and --out"}
	}
	result, err := buildEngineComparisonV2(ctx, planPath, batchRoot, outDir, producer)
	if err != nil {
		return nil, err
	}
	planInput := planPath
	if info, err := os.Stat(planPath); err == nil && info.Mode().IsRegular() {
		planInput = filepath.Dir(planPath)
	}
	raw, err := canonicaljson.MarshalCompact(result)
	if err != nil {
		return nil, err
	}
	return result, WriteFiles(outDir, []string{planInput, batchRoot}, map[string][]byte{engineComparisonResultFile: raw})
}

func VerifyEngineComparisonV2(ctx context.Context, root string, sourceRoots [][2]string) (map[string]any, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err := evidence.CheckPresentationSeal(root, []string{engineComparisonResultFile, engineComparisonHTMLFile}); err != nil {
		return nil, err
	}
	resultPath, err := evidence.LocalFile(root, engineComparisonResultFile)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(resultPath)
	if err != nil {
		return nil, err
	}
	val, parseErr := canonicaljson.ParseStrict(raw)
	saved, okObj := val.(map[string]any)
	if !utf8.Valid(raw) || parseErr != nil || !okObj {
		return nil, evidence.NewEvidenceError("engine_comparison_format_invalid")
	}
	if _, hasFmt := saved["format_version"]; saved["definition"] != analysis.EngineComparisonV2Definition || !hasFmt {
		return nil, rejectEngineV2Legacy(saved)
	}
	for _, err := range []error{
		evidence.RequireCore(saved, "engine-comparison"),
		evidence.RequireVersion(saved, "format_version", []any{EngineComparisonV2FormatVersion}, "engine-comparison"),
	} {
		if err != nil {
			return nil, err
		}
	}
	savedSR, okSR := extractEngineV2SourceRuns(saved)
	if !engineV2MetadataValid(saved) || !engineV2ProducerValid(saved, engineV2CurrentProducerKeys) || !okSR {
		return nil, evidence.NewEvidenceError("engine_comparison_format_invalid")
	}
	if err := requireOnlyFiles(root, []string{engineComparisonResultFile}, "engine_comparison_format_invalid"); err != nil {
		return nil, err
	}
	planPath, err := evidence.ResolveSourceFrom(root, asString(asMap(saved["plan"])["path"]), sourceRoots)
	if err != nil {
		return nil, err
	}
	batchPath, err := evidence.ResolveSourceFrom(root, asString(asMap(saved["batch"])["path"]), sourceRoots)
	if err != nil {
		return nil, err
	}
	expected, err := buildEngineComparisonV2(ctx, planPath, batchPath, root, asMap(saved["producer"]))
	if err != nil {
		return nil, err
	}
	restoreSavedPaths(expected, saved)
	expSR := asMapSlice(expected["source_runs"])
	for i := range min(len(expSR), len(savedSR)) {
		if !evidence.ValuesEqual(expSR[i]["run_id"], savedSR[i]["run_id"]) {
			return nil, evidence.NewEvidenceError("engine_comparison_sources_mismatch")
		}
	}
	if err := verifyCanonicalMatch(expected, saved, "engine_comparison_format_invalid", "engine_comparison_recomputation_mismatch"); err != nil {
		return nil, err
	}
	return map[string]any{"verified": true, "source_runs": len(savedSR), "sources_verified": true, "semantic_verified": true}, nil
}

func engineV2EmptyMetrics(document, comparisons map[string]any) []map[string]any {
	out := []map[string]any{}
	if len(comparisons) == 0 {
		return out
	}
	orderWithExtras := func(preferred []string, keys map[string]any) []string {
		ord, seen, extra := make([]string, 0, len(keys)), map[string]bool{}, []string{}
		for _, k := range preferred {
			if k != "" && !seen[k] && keys[k] != nil {
				seen[k], ord = true, append(ord, k)
			}
		}
		for k := range keys {
			if !seen[k] {
				extra = append(extra, k)
			}
		}
		sort.Strings(extra)
		return append(ord, extra...)
	}
	slotBundles := []string{}
	for _, row := range asMapSlice(asMap(document["handoff"])["slots"]) {
		slotBundles = append(slotBundles, asString(row["bundle_key"]))
	}
	for _, bundle := range orderWithExtras(slotBundles, comparisons) {
		res := asMap(comparisons[bundle])
		if el, ok := res["eligible"].(bool); !ok || el {
			continue
		}
		var reason any
		if blks, _ := toStringSlice(res["blockers"]); len(blks) > 0 {
			reason = blks[0]
		}
		verdicts := asMap(res["verdicts"])
		for _, metric := range orderWithExtras(engineV2MetricOrder, verdicts) {
			if asString(asMap(verdicts[metric])["verdict"]) == "not_eligible" {
				out = append(out, map[string]any{"bundle": bundle, "metric": metric, "value": nil, "reason": reason})
			}
		}
	}
	return out
}

func engineV2ProducerValid(saved map[string]any, keys map[string]bool) bool {
	prod, ok := saved["producer"].(map[string]any)
	if !ok || len(prod) != len(keys) {
		return false
	}
	for k, v := range prod {
		if !keys[k] || !analysis.IsHex(v, 64) {
			return false
		}
	}
	return true
}

func engineV2MetadataValid(saved map[string]any) bool {
	plan, okP := saved["plan"].(map[string]any)
	batch, okB := saved["batch"].(map[string]any)
	_, okSR := saved["source_runs"].([]any)
	_, okC := saved["comparisons"].(map[string]any)
	return okP && okB && okSR && okC && asString(plan["path"]) != "" && asString(batch["path"]) != ""
}

func extractEngineV2SourceRuns(saved map[string]any) ([]map[string]any, bool) {
	items, ok := saved["source_runs"].([]any)
	if !ok {
		return nil, false
	}
	out := make([]map[string]any, len(items))
	for i, item := range items {
		m, okM := item.(map[string]any)
		if !okM {
			return nil, false
		}
		if _, okID := m["run_id"].(string); !okID {
			return nil, false
		}
		out[i] = m
	}
	return out, true
}

func rejectEngineV2Legacy(saved map[string]any) error {
	if saved["definition"] == engineComparisonV1Def {
		if sr, ok := saved["source_runs"].([]any); ok && len(sr) > 0 && engineV2ProducerValid(saved, engineV2LegacyProducerKeys) {
			return &evidence.UnsupportedFormatError{Artifact: "engine-comparison", SavedVersion: 1, SupportedVersions: []int{EngineComparisonV2FormatVersion}, Message: "unsupported_format"}
		}
		return evidence.NewEvidenceError("engine_comparison_format_invalid")
	}
	if sr, ok := extractEngineV2SourceRuns(saved); saved["definition"] == analysis.EngineComparisonV2Definition && engineV2MetadataValid(saved) && engineV2ProducerValid(saved, engineV2LegacyProducerKeys) && ok && len(sr) > 0 {
		return &evidence.UnsupportedFormatError{Artifact: "engine-comparison", SavedVersion: nil, SupportedVersions: []int{EngineComparisonV2FormatVersion}, Message: "unsupported_format"}
	}
	return evidence.NewEvidenceError("engine_comparison_format_invalid")
}

func WriteTuningComparison(ctx context.Context, opts TuningComparisonReportOptions) (map[string]any, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if strings.TrimSpace(opts.PlanPath) == "" || strings.TrimSpace(opts.OutDir) == "" {
		return nil, &evidence.ContractError{Field: "compare_engines.input", Reason: "tuning comparison requires --plan and --out"}
	}
	if len(opts.BlockDirs) == 0 && strings.TrimSpace(opts.BatchRoot) == "" {
		return nil, &evidence.ContractError{Field: "compare_engines.input", Reason: "tuning comparison requires --batch or --block"}
	}
	resolvedOut, err1 := evidence.ResolvePath(opts.OutDir)
	resolvedPlan, err2 := evidence.ResolvePath(opts.PlanPath)
	if err1 != nil || err2 != nil {
		return nil, evidence.NewEvidenceError("unsafe_evidence_path")
	}
	frozen, err := config.ReadFrozenTuningPlan(resolvedPlan)
	if err != nil {
		return nil, err
	}
	blockDirs, inputRoots := opts.BlockDirs, []string{frozen.Root}
	if len(blockDirs) == 0 {
		resolvedBatch, bErr := evidence.ResolvePath(opts.BatchRoot)
		if bErr != nil {
			return nil, evidence.NewEvidenceError("unsafe_evidence_path")
		}
		inputRoots = append(inputRoots, resolvedBatch)
		if blockDirs, err = resolveTuningBlockDirs(resolvedBatch, frozen.Slots); err != nil {
			return nil, err
		}
	} else {
		for _, bd := range blockDirs {
			if rb, rErr := evidence.ResolvePath(bd); rErr == nil {
				inputRoots = append(inputRoots, rb)
			}
		}
	}
	res, err := analysis.AnalyzeTuningComparison(frozen, blockDirs, analysis.TuningCompareOptions{AllowUnsealed: opts.AllowUnsealed})
	if err != nil {
		return nil, err
	}
	doc := res.ToMap()
	if planMap := asMap(doc["plan"]); planMap != nil {
		planMap["path"] = evidence.RelativeSource(frozen.PlanPath, resolvedOut)
	}
	doc["producer"] = defaultProducer(opts.Producer)
	jsonBytes, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		return nil, err
	}
	if err := WriteFiles(resolvedOut, inputRoots, map[string][]byte{
		"tuning-comparison.json": jsonBytes, "report.md": []byte(renderTuningComparisonMarkdown(res)),
	}); err != nil {
		return nil, err
	}
	if lp := strings.TrimSpace(opts.LedgerPath); lp != "" {
		if err := tuning.AppendLedger(lp, []tuning.LedgerEntry{tuningLedgerEntry(res)}); err != nil {
			return nil, err
		}
	}
	return doc, nil
}

func resolveTuningBlockDirs(batchRoot string, slots []config.TuningComparisonSlot) ([]string, error) {
	scanRoot := batchRoot
	if info, err := os.Stat(filepath.Join(batchRoot, "runs")); err == nil && info.IsDir() {
		scanRoot = filepath.Join(batchRoot, "runs")
	}
	isTrial := func(dir string) bool {
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			return false
		}
		for _, m := range []string{"inputs.json", "run.json", "manifest.json"} {
			if st, err := os.Stat(filepath.Join(dir, m)); err == nil && st.Mode().IsRegular() {
				return true
			}
		}
		return false
	}
	matchSlots := func(fn func(config.TuningComparisonSlot) string) []string {
		out := make([]string, 0, len(slots))
		for _, slot := range slots {
			cand := filepath.Join(scanRoot, fn(slot))
			if !isTrial(cand) {
				return nil
			}
			out = append(out, cand)
		}
		return out
	}
	if len(slots) > 0 {
		if dirs := matchSlots(func(s config.TuningComparisonSlot) string { return s.WorkloadID }); len(dirs) == len(slots) {
			return dirs, nil
		}
		if dirs := matchSlots(func(s config.TuningComparisonSlot) string { return fmt.Sprintf("block-%02d", s.Block) }); len(dirs) == len(slots) {
			return dirs, nil
		}
	}
	entries, err := os.ReadDir(scanRoot)
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, entry := range entries {
		if cand := filepath.Join(scanRoot, entry.Name()); entry.IsDir() && isTrial(cand) {
			dirs = append(dirs, cand)
		}
	}
	sort.Strings(dirs)
	if len(dirs) == 0 {
		return nil, &evidence.ContractError{Field: "compare_engines.batch", Reason: "no trial block directories found in batch root"}
	}
	return dirs, nil
}

func tuningLedgerEntry(res *analysis.TuningComparisonResult) tuning.LedgerEntry {
	var passedPtr *int64
	if res.Quality.CandPassed != nil {
		passedPtr = ptr(int64(math.Round(*res.Quality.CandPassed)))
	}
	modelLabel := firstNonEmpty("", asString(res.Model["display_name"]), asString(res.Model["repo"]), asString(res.Model["local_path"]))
	return tuning.LedgerEntry{
		Definition: tuning.LedgerDefinition, Source: "tuning-compare", RunID: res.ExperimentID,
		Engine: res.EngineFamily, Family: res.EngineFamily, Model: modelLabel,
		ContextSize: res.SideB.ContextSize, Variant: "candidate-" + res.Schedule,
		ExtraArgs: append([]string(nil), res.SideB.StartupArgs...),
		Lossy:     res.Lossy.Lossy, LossyReasons: append([]string(nil), res.Lossy.Reasons...),
		ParamStatus: res.StartupParameters.Status, ParamMismatchCount: ptr(res.StartupParameters.MismatchCount),
		NoiseStatus: res.Noise.Status, NoiseReasons: append([]string(nil), res.Noise.Reasons...),
		SpeedMetric: res.SpeedMetric, SpeedTPS: res.ABBA.CandMedian, SpeedDeltaPct: res.ABBA.DeltaPct,
		Passed: passedPtr, Total: res.Quality.Total, PairedFlips: res.Quality.PairedFlips,
		PeakMemoryBytes: res.SideB.PeakRSSBytes, Verdict: res.Verdict, VerdictReasons: append([]string(nil), res.Reasons...),
	}
}

func renderTuningComparisonMarkdown(res *analysis.TuningComparisonResult) string {
	fmtF := func(p *float64, layout string, scale float64) string {
		if p == nil {
			return "—"
		}
		return fmt.Sprintf(layout, *p*scale)
	}
	fmtGiB := func(p *int64) string {
		if p == nil {
			return "—"
		}
		return fmt.Sprintf("%.2f", float64(*p)/gibBytes)
	}
	fmtQual := func(passed *float64, total *int64) string {
		if passed == nil || total == nil {
			return "—"
		}
		if math.Trunc(*passed) == *passed {
			return fmt.Sprintf("%.0f/%d", *passed, *total)
		}
		return fmt.Sprintf("%.1f/%d", *passed, *total)
	}
	var flipParts []string
	if res.Quality.Regression {
		flipParts = append(flipParts, "regression")
	}
	if f := res.Quality.PairedFlips; f != nil {
		flipParts = append(flipParts, fmt.Sprintf("+%d/-%d (net %+d, n=%d)", f.NewPass, f.NewFail, f.NetDelta, f.ComparedCases))
		if len(f.NewFailCases) > 0 {
			flipParts = append(flipParts, "new_fail=["+strings.Join(f.NewFailCases, ",")+"]")
		}
	}
	flipCell := firstNonEmpty("—", strings.Join(flipParts, "; "))
	var b strings.Builder
	fmt.Fprintf(&b, "# Tuning Comparison Report: %s\n\n- **Definition**: `%s`\n- **Engine Family**: `%s`\n- **Model**: `%s`\n- **Bundle**: `%s`\n- **Schedule**: `%s` (%d blocks)\n- **Speed Metric**: `%s`\n- **Verdict**: **%s**",
		res.ExperimentID, res.Definition, res.EngineFamily,
		firstNonEmpty("—", asString(res.Model["display_name"]), asString(res.Model["repo"]), asString(res.Model["local_path"])),
		firstNonEmpty("—", asString(res.Bundle["bundle_id"]), asString(res.Bundle["key"])),
		res.Schedule, len(res.Blocks), res.SpeedMetric, strings.ToUpper(res.Verdict),
	)
	if len(res.Reasons) > 0 {
		fmt.Fprintf(&b, " (`%s`)", strings.Join(res.Reasons, "`, `"))
	}
	b.WriteString("\n\n## Summary\n\n| Metric | Baseline (A) | Candidate (B) | Assessment |\n| --- | --- | --- | --- |\n")
	fmt.Fprintf(&b, "| Speed p50 (tok/s) | %s | %s | delta %s, robust_win=%t |\n",
		fmtF(res.ABBA.BaseMedian, "%.2f", 1), fmtF(res.ABBA.CandMedian, "%.2f", 1), fmtF(res.ABBA.DeltaPct, "%+.2f%%", 1), res.ABBA.RobustWin)
	fmt.Fprintf(&b, "| Speed p10 / p90 (tok/s) | %s / %s | %s / %s | drift_p10=%s, stable=%t, sign_rate=%s |\n",
		fmtF(res.ABBA.BaseP10, "%.2f", 1), fmtF(res.ABBA.BaseP90, "%.2f", 1), fmtF(res.ABBA.CandP10, "%.2f", 1), fmtF(res.ABBA.CandP90, "%.2f", 1),
		fmtF(res.ABBA.DriftP10, "%.2f%%", 100), res.ABBA.Stable, fmtF(res.ABBA.PairedSignRate, "%.2f", 1))
	fmt.Fprintf(&b, "| Quality (passed/total) | %s | %s | %s |\n", fmtQual(res.Quality.BasePassed, res.Quality.Total), fmtQual(res.Quality.CandPassed, res.Quality.Total), flipCell)
	fmt.Fprintf(&b, "| Peak Process Memory (GiB) | %s | %s | — |\n", fmtGiB(res.SideA.PeakRSSBytes), fmtGiB(res.SideB.PeakRSSBytes))
	fmt.Fprintf(&b, "| Noise / Startup Params / Lossy | — | — | noise=`%s`, params=`%s` (mismatch=%d), lossy=%t |\n",
		res.Noise.Status, res.StartupParameters.Status, res.StartupParameters.MismatchCount, res.Lossy.Lossy)
	b.WriteString("\n## Blocks\n\n| Block | Side | Run ID | Speed (tok/s) | Passed | Peak RSS (GiB) | Noise | Params |\n| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, blk := range res.Blocks {
		var pf *float64
		if blk.Passed != nil {
			pf = ptr(float64(*blk.Passed))
		}
		fmt.Fprintf(&b, "| %d | %s | `%s` | %s | %s | %s | `%s` | `%s` (mismatch=%d) |\n",
			blk.Block, blk.Side, blk.RunID, fmtF(blk.SpeedTPS, "%.2f", 1), fmtQual(pf, blk.Total), fmtGiB(blk.PeakRSSBytes), blk.NoiseStatus, blk.ParamStatus, blk.ParamMismatchCount)
	}
	if len(res.PairedDeltas) > 0 {
		b.WriteString("\n## Adjacent Paired Deltas\n\n")
		for i, d := range res.PairedDeltas {
			fmt.Fprintf(&b, "- Pair %d: %+.2f%%\n", i+1, d*100.0)
		}
	}
	return b.String()
}

func firstNonEmpty(fallback string, vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return fallback
}
