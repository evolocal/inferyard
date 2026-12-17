package reporting

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/tuning"
)

const (
	tuningComparisonResultFile   = "tuning-comparison.json"
	tuningComparisonMarkdownFile = "report.md"
	gibBytes                     = 1024.0 * 1024.0 * 1024.0
)

// TuningComparisonReportOptions configures WriteTuningComparison.
type TuningComparisonReportOptions struct {
	PlanPath      string
	BatchRoot     string
	BlockDirs     []string
	OutDir        string
	LedgerPath    string
	AllowUnsealed bool
	Producer      map[string]any
}

// WriteTuningComparison evaluates a frozen tuning-comparison-plan.v1, writes
// tuning-comparison.json and report.md into opts.OutDir, and optionally appends
// one tuning-ledger.v1 record to opts.LedgerPath.
func WriteTuningComparison(ctx context.Context, opts TuningComparisonReportOptions) (map[string]any, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(opts.PlanPath) == "" || strings.TrimSpace(opts.OutDir) == "" {
		return nil, &evidence.ContractError{
			Field:  "compare_engines.input",
			Reason: "tuning comparison requires --plan and --out",
		}
	}
	if len(opts.BlockDirs) == 0 && strings.TrimSpace(opts.BatchRoot) == "" {
		return nil, &evidence.ContractError{
			Field:  "compare_engines.input",
			Reason: "tuning comparison requires --batch or --block",
		}
	}

	resolvedOut, err := evidence.ResolvePath(opts.OutDir)
	if err != nil {
		return nil, evidence.NewEvidenceError("unsafe_evidence_path")
	}
	resolvedPlan, err := evidence.ResolvePath(opts.PlanPath)
	if err != nil {
		return nil, evidence.NewEvidenceError("unsafe_evidence_path")
	}

	frozen, err := config.ReadFrozenTuningPlan(resolvedPlan)
	if err != nil {
		return nil, err
	}

	blockDirs := opts.BlockDirs
	inputRoots := []string{frozen.Root}
	if len(blockDirs) == 0 {
		resolvedBatch, bErr := evidence.ResolvePath(opts.BatchRoot)
		if bErr != nil {
			return nil, evidence.NewEvidenceError("unsafe_evidence_path")
		}
		inputRoots = append(inputRoots, resolvedBatch)
		blockDirs, err = ResolveTuningBlockDirs(resolvedBatch, frozen.Slots)
		if err != nil {
			return nil, err
		}
	} else {
		for _, bd := range blockDirs {
			if rb, rErr := evidence.ResolvePath(bd); rErr == nil {
				inputRoots = append(inputRoots, rb)
			}
		}
	}

	res, err := analysis.AnalyzeTuningComparison(frozen, blockDirs, analysis.TuningCompareOptions{
		AllowUnsealed: opts.AllowUnsealed,
	})
	if err != nil {
		return nil, err
	}

	doc := res.ToMap()
	if planMap := asMap(doc["plan"]); planMap != nil {
		planMap["path"] = evidence.RelativeSource(frozen.PlanPath, resolvedOut)
	}
	prod := opts.Producer
	if len(prod) == 0 {
		prod = map[string]any{"tool_source_sha256": ToolSourceSHA256(defaultToolVersion)}
	}
	doc["producer"] = prod

	jsonBytes, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		return nil, err
	}
	mdBytes := []byte(RenderTuningComparisonMarkdown(res))

	if err := WriteFiles(resolvedOut, inputRoots, map[string][]byte{
		tuningComparisonResultFile:   jsonBytes,
		tuningComparisonMarkdownFile: mdBytes,
	}); err != nil {
		return nil, err
	}

	if ledgerPath := strings.TrimSpace(opts.LedgerPath); ledgerPath != "" {
		entry := TuningLedgerEntry(res)
		if err := tuning.AppendLedger(ledgerPath, []tuning.LedgerEntry{entry}); err != nil {
			return nil, err
		}
	}
	return doc, nil
}

// ResolveTuningBlockDirs discovers ordered block trial directories inside batchRoot.
// It checks <batchRoot>/runs first when present, matching slot workload IDs,
// block-NN names, or lexicographically ordered trial subdirectories.
func ResolveTuningBlockDirs(batchRoot string, slots []config.TuningComparisonSlot) ([]string, error) {
	scanRoot := batchRoot
	runsDir := filepath.Join(batchRoot, "runs")
	if info, err := os.Stat(runsDir); err == nil && info.IsDir() {
		scanRoot = runsDir
	}

	if len(slots) > 0 {
		byWorkload := make([]string, 0, len(slots))
		allMatched := true
		for _, slot := range slots {
			cand := filepath.Join(scanRoot, slot.WorkloadID)
			if isTrialDir(cand) {
				byWorkload = append(byWorkload, cand)
			} else {
				allMatched = false
				break
			}
		}
		if allMatched {
			return byWorkload, nil
		}

		byBlockNum := make([]string, 0, len(slots))
		allNumMatched := true
		for _, slot := range slots {
			cand := filepath.Join(scanRoot, fmt.Sprintf("block-%02d", slot.Block))
			if isTrialDir(cand) {
				byBlockNum = append(byBlockNum, cand)
			} else {
				allNumMatched = false
				break
			}
		}
		if allNumMatched {
			return byBlockNum, nil
		}
	}

	entries, err := os.ReadDir(scanRoot)
	if err != nil {
		return nil, err
	}
	dirs := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		cand := filepath.Join(scanRoot, entry.Name())
		if isTrialDir(cand) {
			dirs = append(dirs, cand)
		}
	}
	sort.Strings(dirs)
	if len(dirs) == 0 {
		return nil, &evidence.ContractError{
			Field:  "compare_engines.batch",
			Reason: "no trial block directories found in batch root",
		}
	}
	return dirs, nil
}

func isTrialDir(dir string) bool {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return false
	}
	for _, marker := range []string{"inputs.json", "run.json", "manifest.json"} {
		if st, sErr := os.Stat(filepath.Join(dir, marker)); sErr == nil && st.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// TuningLedgerEntry converts a TuningComparisonResult into a tuning-ledger.v1 entry.
func TuningLedgerEntry(res *analysis.TuningComparisonResult) tuning.LedgerEntry {
	var passedPtr *int64
	if res.Quality.CandPassed != nil {
		v := int64(math.Round(*res.Quality.CandPassed))
		passedPtr = &v
	}
	mismatchCnt := res.StartupParameters.MismatchCount
	modelLabel := asString(res.Model["display_name"])
	if modelLabel == "" {
		modelLabel = asString(res.Model["repo"])
	}
	if modelLabel == "" {
		modelLabel = asString(res.Model["local_path"])
	}
	return tuning.LedgerEntry{
		Definition:         tuning.LedgerDefinition,
		Source:             "tuning-compare",
		RunID:              res.ExperimentID,
		Engine:             res.EngineFamily,
		Family:             res.EngineFamily,
		Model:              modelLabel,
		ContextSize:        res.SideB.ContextSize,
		Variant:            "candidate-" + res.Schedule,
		ExtraArgs:          append([]string(nil), res.SideB.StartupArgs...),
		Lossy:              res.Lossy.Lossy,
		LossyReasons:       append([]string(nil), res.Lossy.Reasons...),
		ParamStatus:        res.StartupParameters.Status,
		ParamMismatchCount: &mismatchCnt,
		NoiseStatus:        res.Noise.Status,
		NoiseReasons:       append([]string(nil), res.Noise.Reasons...),
		SpeedMetric:        res.SpeedMetric,
		SpeedTPS:           res.ABBA.CandMedian,
		SpeedDeltaPct:      res.ABBA.DeltaPct,
		Passed:             passedPtr,
		Total:              res.Quality.Total,
		PairedFlips:        res.Quality.PairedFlips,
		PeakMemoryBytes:    res.SideB.PeakRSSBytes,
		Verdict:            res.Verdict,
		VerdictReasons:     append([]string(nil), res.Reasons...),
	}
}

// RenderTuningComparisonMarkdown formats a concise Markdown summary for tuning-comparison.v1.
func RenderTuningComparisonMarkdown(res *analysis.TuningComparisonResult) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Tuning Comparison Report: %s\n\n", res.ExperimentID)
	fmt.Fprintf(&b, "- **Definition**: `%s`\n", res.Definition)
	fmt.Fprintf(&b, "- **Engine Family**: `%s`\n", res.EngineFamily)
	fmt.Fprintf(&b, "- **Model**: `%s`\n", firstNonEmpty(asString(res.Model["display_name"]), asString(res.Model["repo"]), asString(res.Model["local_path"])))
	fmt.Fprintf(&b, "- **Bundle**: `%s`\n", firstNonEmpty(asString(res.Bundle["bundle_id"]), asString(res.Bundle["key"])))
	fmt.Fprintf(&b, "- **Schedule**: `%s` (%d blocks)\n", res.Schedule, len(res.Blocks))
	fmt.Fprintf(&b, "- **Speed Metric**: `%s`\n", res.SpeedMetric)
	fmt.Fprintf(&b, "- **Verdict**: **%s**", strings.ToUpper(res.Verdict))
	if len(res.Reasons) > 0 {
		fmt.Fprintf(&b, " (`%s`)", strings.Join(res.Reasons, "`, `"))
	}
	b.WriteString("\n\n## Summary\n\n")
	b.WriteString("| Metric | Baseline (A) | Candidate (B) | Assessment |\n")
	b.WriteString("| --- | --- | --- | --- |\n")
	fmt.Fprintf(&b, "| Speed p50 (tok/s) | %s | %s | delta %s, robust_win=%t |\n",
		fmtFloatPtr(res.ABBA.BaseMedian, "%.2f"),
		fmtFloatPtr(res.ABBA.CandMedian, "%.2f"),
		fmtSignedPct(res.ABBA.DeltaPct),
		res.ABBA.RobustWin,
	)
	fmt.Fprintf(&b, "| Speed p10 / p90 (tok/s) | %s / %s | %s / %s | drift_p10=%s, stable=%t, sign_rate=%s |\n",
		fmtFloatPtr(res.ABBA.BaseP10, "%.2f"),
		fmtFloatPtr(res.ABBA.BaseP90, "%.2f"),
		fmtFloatPtr(res.ABBA.CandP10, "%.2f"),
		fmtFloatPtr(res.ABBA.CandP90, "%.2f"),
		fmtRatioPct(res.ABBA.DriftP10),
		res.ABBA.Stable,
		fmtFloatPtr(res.ABBA.PairedSignRate, "%.2f"),
	)
	fmt.Fprintf(&b, "| Quality (passed/total) | %s | %s | %s |\n",
		fmtQualityCell(res.Quality.BasePassed, res.Quality.Total),
		fmtQualityCell(res.Quality.CandPassed, res.Quality.Total),
		fmtFlipsCell(res.Quality),
	)
	fmt.Fprintf(&b, "| Peak Process Memory (GiB) | %s | %s | — |\n",
		fmtGiBPtr(res.SideA.PeakRSSBytes),
		fmtGiBPtr(res.SideB.PeakRSSBytes),
	)
	fmt.Fprintf(&b, "| Noise / Startup Params / Lossy | — | — | noise=`%s`, params=`%s` (mismatch=%d), lossy=%t |\n",
		res.Noise.Status,
		res.StartupParameters.Status,
		res.StartupParameters.MismatchCount,
		res.Lossy.Lossy,
	)

	b.WriteString("\n## Blocks\n\n")
	b.WriteString("| Block | Side | Run ID | Speed (tok/s) | Passed | Peak RSS (GiB) | Noise | Params |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, blk := range res.Blocks {
		var passedFloat *float64
		if blk.Passed != nil {
			v := float64(*blk.Passed)
			passedFloat = &v
		}
		fmt.Fprintf(&b, "| %d | %s | `%s` | %s | %s | %s | `%s` | `%s` (mismatch=%d) |\n",
			blk.Block, blk.Side, blk.RunID,
			fmtFloatPtr(blk.SpeedTPS, "%.2f"),
			fmtQualityCell(passedFloat, blk.Total),
			fmtGiBPtr(blk.PeakRSSBytes),
			blk.NoiseStatus,
			blk.ParamStatus,
			blk.ParamMismatchCount,
		)
	}

	if len(res.PairedDeltas) > 0 {
		b.WriteString("\n## Adjacent Paired Deltas\n\n")
		for i, d := range res.PairedDeltas {
			fmt.Fprintf(&b, "- Pair %d: %+.2f%%\n", i+1, d*100.0)
		}
	}
	return b.String()
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return "—"
}

func fmtFloatPtr(p *float64, layout string) string {
	if p == nil {
		return "—"
	}
	return fmt.Sprintf(layout, *p)
}

func fmtSignedPct(p *float64) string {
	if p == nil {
		return "—"
	}
	return fmt.Sprintf("%+.2f%%", *p)
}

func fmtRatioPct(p *float64) string {
	if p == nil {
		return "—"
	}
	return fmt.Sprintf("%.2f%%", *p*100.0)
}

func fmtGiBPtr(p *int64) string {
	if p == nil {
		return "—"
	}
	return fmt.Sprintf("%.2f", float64(*p)/gibBytes)
}

func fmtQualityCell(passed *float64, total *int64) string {
	if passed == nil || total == nil {
		return "—"
	}
	if math.Trunc(*passed) == *passed {
		return fmt.Sprintf("%.0f/%d", *passed, *total)
	}
	return fmt.Sprintf("%.1f/%d", *passed, *total)
}

func fmtFlipsCell(q analysis.TuningQualitySummary) string {
	parts := []string{}
	if q.Regression {
		parts = append(parts, "regression")
	}
	if q.PairedFlips != nil {
		parts = append(parts, fmt.Sprintf("+%d/-%d (net %+d, n=%d)",
			q.PairedFlips.NewPass, q.PairedFlips.NewFail, q.PairedFlips.NetDelta, q.PairedFlips.ComparedCases))
		if len(q.PairedFlips.NewFailCases) > 0 {
			parts = append(parts, "new_fail=["+strings.Join(q.PairedFlips.NewFailCases, ",")+"]")
		}
	}
	if len(parts) == 0 {
		return "—"
	}
	return strings.Join(parts, "; ")
}
