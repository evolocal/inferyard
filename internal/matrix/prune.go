package matrix

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"inferyard/internal/evidence"
)

var matrixPruneRawDirs = []string{"smoke", "trials", NodeStateDir}

type pruneRawOutcome struct {
	PrunedRaw      bool
	PrunedPaths    []string
	ReclaimedBytes int64
	SkippedReason  string
}

type pruneRawCandidate struct {
	path  string
	bytes int64
}

func isRegularNoSymlinkFile(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode().IsRegular()
}

func inspectPruneDir(outDir, name string) (pruneRawCandidate, bool, string) {
	target := filepath.Join(outDir, name)
	info, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return pruneRawCandidate{}, false, ""
	}
	if err != nil {
		return pruneRawCandidate{}, false, "prune_failed"
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return pruneRawCandidate{}, false, "symlink_refused"
	}
	if !info.IsDir() {
		return pruneRawCandidate{}, false, "invalid_target"
	}
	var totalBytes int64
	symlinkHit := false
	walkErr := filepath.WalkDir(target, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			symlinkHit = true
			return fs.SkipAll
		}
		lInfo, lErr := os.Lstat(p)
		if lErr != nil {
			return lErr
		}
		if lInfo.Mode()&os.ModeSymlink != 0 {
			symlinkHit = true
			return fs.SkipAll
		}
		if lInfo.Mode().IsRegular() {
			totalBytes += lInfo.Size()
		}
		return nil
	})
	if symlinkHit {
		return pruneRawCandidate{}, false, "symlink_refused"
	}
	if walkErr != nil {
		return pruneRawCandidate{}, false, "prune_failed"
	}
	return pruneRawCandidate{path: target, bytes: totalBytes}, true, ""
}

func isContextSpeedMatrixSummary(summary map[string]any) bool {
	rows, ok := asSliceOfMaps(summary["trials"])
	if !ok || len(rows) == 0 {
		return false
	}
	hasDone := false
	for _, row := range rows {
		if asString(row["status"]) != "done" {
			continue
		}
		hasDone = true
		if !isContextSpeedSuite(asString(row["suite"])) {
			return false
		}
	}
	if hasDone {
		return true
	}
	for _, row := range rows {
		if !isContextSpeedSuite(asString(row["suite"])) {
			return false
		}
	}
	return true
}

// pruneMatrixRawArtifacts removes smoke/, trials/, and .node-state/ only after
// a complete matrix run whose matrix-summary.json (and report/studio.json for
// non-context-speed suites) are intact on disk and all managed services have closed.
func pruneMatrixRawArtifacts(outDir string, summary map[string]any) pruneRawOutcome {
	empty := pruneRawOutcome{PrunedRaw: false, PrunedPaths: []string{}}
	if asString(summary["status"]) != "complete" || asString(summary["blocked_reason"]) != "" {
		empty.SkippedReason = "matrix_incomplete"
		return empty
	}
	outInfo, err := os.Lstat(outDir)
	if err != nil || outInfo.Mode()&os.ModeSymlink != 0 || !outInfo.IsDir() {
		empty.SkippedReason = "invalid_output_dir"
		return empty
	}
	summaryPath := filepath.Join(outDir, "matrix-summary.json")
	if !isRegularNoSymlinkFile(summaryPath) {
		empty.SkippedReason = "summary_missing"
		return empty
	}
	if isContextSpeedMatrixSummary(summary) {
		onDisk, rErr := evidence.ReadJSONObject(summaryPath)
		if rErr != nil || ValidateSummaryDocument(onDisk) != nil {
			empty.SkippedReason = "summary_missing"
			return empty
		}
	} else {
		reportDir := filepath.Join(outDir, "report")
		repInfo, repErr := os.Lstat(reportDir)
		if repErr != nil || repInfo.Mode()&os.ModeSymlink != 0 || !repInfo.IsDir() ||
			!isRegularNoSymlinkFile(filepath.Join(reportDir, "studio.json")) {
			empty.SkippedReason = "report_missing"
			return empty
		}
	}

	candidates := make([]pruneRawCandidate, 0, len(matrixPruneRawDirs))
	for _, name := range matrixPruneRawDirs {
		cand, exists, skipReason := inspectPruneDir(outDir, name)
		if skipReason != "" {
			empty.SkippedReason = skipReason
			return empty
		}
		if exists {
			candidates = append(candidates, cand)
		}
	}

	pruned := make([]string, 0, len(candidates))
	var reclaimed int64
	for _, cand := range candidates {
		if err := removeMatrixDirectChild(outDir, cand.path); err != nil {
			return pruneRawOutcome{
				PrunedRaw:      false,
				PrunedPaths:    pruned,
				ReclaimedBytes: reclaimed,
				SkippedReason:  "prune_failed",
			}
		}
		pruned = append(pruned, cand.path)
		reclaimed += cand.bytes
	}
	return pruneRawOutcome{
		PrunedRaw:      true,
		PrunedPaths:    pruned,
		ReclaimedBytes: reclaimed,
	}
}

// loadPreservedCompleteSummary returns an existing valid complete matrix-summary.json
// (and verifies report/studio.json for non-context-speed suites), so idempotent
// re-entry with the same plan does not wipe a preserved report or fail after raw
// trial artifacts were pruned.
func loadPreservedCompleteSummary(outDir, runID string) (map[string]any, bool) {
	summaryPath := filepath.Join(outDir, "matrix-summary.json")
	if !isRegularNoSymlinkFile(summaryPath) {
		return nil, false
	}
	summary, err := evidence.ReadJSONObject(summaryPath)
	if err != nil || ValidateSummaryDocument(summary) != nil {
		return nil, false
	}
	if asString(summary["status"]) != "complete" || asString(summary["blocked_reason"]) != "" {
		return nil, false
	}
	if runID != "" && asString(summary["run_id"]) != runID {
		return nil, false
	}
	if isContextSpeedMatrixSummary(summary) {
		return summary, true
	}
	if asString(summary["studio_report"]) == "" {
		return nil, false
	}
	reportDir := filepath.Join(outDir, "report")
	repInfo, err := os.Lstat(reportDir)
	if err != nil || repInfo.Mode()&os.ModeSymlink != 0 || !repInfo.IsDir() {
		return nil, false
	}
	reportPath := filepath.Join(reportDir, "studio.json")
	if !isRegularNoSymlinkFile(reportPath) {
		return nil, false
	}
	if _, err := evidence.ReadJSON(reportPath); err != nil {
		return nil, false
	}
	return summary, true
}
