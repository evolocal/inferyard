package matrix

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"inferyard/internal/evidence"
)

var matrixPruneRawDirs = []string{"smoke", "trials", "tiebreak", NodeStateDir}

type pruneRawOutcome struct {
	PrunedRaw      bool
	PrunedPaths    []string
	ReclaimedBytes int64
	SkippedReason  string
}

func isRegularNoSymlinkFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular()
}

func isRealDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.IsDir()
}

func isAgentBenchMatrixSummary(summary map[string]any) bool {
	rows, ok := asSliceOfMaps(summary["trials"])
	if !ok || len(rows) == 0 {
		return false
	}
	hasDone := false
	for _, row := range rows {
		if asString(row["status"]) == "done" {
			hasDone = true
			if !isAgentBenchSuite(asString(row["suite"])) {
				return false
			}
		}
	}
	if hasDone {
		return true
	}
	for _, row := range rows {
		if !isAgentBenchSuite(asString(row["suite"])) {
			return false
		}
	}
	return true
}

func pruneMatrixRawArtifacts(outDir string, summary map[string]any) pruneRawOutcome {
	skip := func(reason string) pruneRawOutcome {
		return pruneRawOutcome{PrunedPaths: []string{}, SkippedReason: reason}
	}
	if asString(summary["status"]) != "complete" || asString(summary["blocked_reason"]) != "" {
		return skip("matrix_incomplete")
	}
	if !isRealDir(outDir) {
		return skip("invalid_output_dir")
	}
	summaryPath := filepath.Join(outDir, "matrix-summary.json")
	if !isRegularNoSymlinkFile(summaryPath) {
		return skip("summary_missing")
	}
	if isAgentBenchMatrixSummary(summary) {
		if onDisk, err := evidence.ReadJSONObject(summaryPath); err != nil || ValidateSummaryDocument(onDisk) != nil {
			return skip("summary_missing")
		}
	} else if !isRealDir(filepath.Join(outDir, "report")) || !isRegularNoSymlinkFile(filepath.Join(outDir, "report", "studio.json")) {
		return skip("report_missing")
	}

	type cand struct {
		path  string
		bytes int64
	}
	var cands []cand
	for _, name := range matrixPruneRawDirs {
		target := filepath.Join(outDir, name)
		info, err := os.Lstat(target)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return skip("prune_failed")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return skip("symlink_refused")
		}
		if !info.IsDir() {
			return skip("invalid_target")
		}
		var total int64
		symlinkHit := false
		walkErr := filepath.WalkDir(target, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				return wErr
			}
			lInfo, err := os.Lstat(p)
			if err != nil {
				return err
			}
			if d.Type()&os.ModeSymlink != 0 || lInfo.Mode()&os.ModeSymlink != 0 {
				symlinkHit = true
				return fs.SkipAll
			}
			if lInfo.Mode().IsRegular() {
				total += lInfo.Size()
			}
			return nil
		})
		if symlinkHit {
			return skip("symlink_refused")
		}
		if walkErr != nil {
			return skip("prune_failed")
		}
		cands = append(cands, cand{target, total})
	}

	pruned := make([]string, 0, len(cands))
	var reclaimed int64
	for _, c := range cands {
		if err := removeMatrixDirectChild(outDir, c.path); err != nil {
			return pruneRawOutcome{PrunedPaths: pruned, ReclaimedBytes: reclaimed, SkippedReason: "prune_failed"}
		}
		pruned = append(pruned, c.path)
		reclaimed += c.bytes
	}
	return pruneRawOutcome{PrunedRaw: true, PrunedPaths: pruned, ReclaimedBytes: reclaimed}
}

func loadPreservedCompleteSummary(outDir, runID string) (map[string]any, bool) {
	summaryPath := filepath.Join(outDir, "matrix-summary.json")
	if !isRegularNoSymlinkFile(summaryPath) {
		return nil, false
	}
	summary, err := evidence.ReadJSONObject(summaryPath)
	if err != nil || ValidateSummaryDocument(summary) != nil || asString(summary["status"]) != "complete" || asString(summary["blocked_reason"]) != "" {
		return nil, false
	}
	if runID != "" && asString(summary["run_id"]) != runID {
		return nil, false
	}
	if isAgentBenchMatrixSummary(summary) {
		return summary, true
	}
	reportPath := filepath.Join(outDir, "report", "studio.json")
	if asString(summary["studio_report"]) == "" || !isRealDir(filepath.Join(outDir, "report")) || !isRegularNoSymlinkFile(reportPath) {
		return nil, false
	}
	if _, err := evidence.ReadJSON(reportPath); err != nil {
		return nil, false
	}
	return summary, true
}
