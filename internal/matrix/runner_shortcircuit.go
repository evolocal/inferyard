package matrix

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"inferyard/internal/supervisor"
)

type oomShortCircuitTracker struct {
	failed    map[string]string
	succeeded map[string]bool
}

func trialOOMKey(trial Trial) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(trial.Model.Path))
	b.WriteByte(0)
	b.WriteString(strings.TrimSpace(trial.Engine.Path))
	b.WriteByte(0)
	b.WriteString(strings.TrimSpace(trial.Engine.Family))
	b.WriteByte(0)
	b.WriteString(strconv.Itoa(trial.ContextSize))
	b.WriteByte(0)
	if trial.GPULayers != nil {
		b.WriteString(strconv.Itoa(*trial.GPULayers))
	} else {
		b.WriteString("default")
	}
	b.WriteByte(0)
	b.WriteString(strconv.Itoa(len(trial.ExtraArgs)))
	for _, arg := range trial.ExtraArgs {
		b.WriteByte(0)
		b.WriteString(strconv.Itoa(len(arg)))
		b.WriteByte(':')
		b.WriteString(arg)
	}
	return b.String()
}

func seedOOMShortCircuit(trials []Trial, records []map[string]any) *oomShortCircuitTracker {
	tracker := &oomShortCircuitTracker{
		failed:    make(map[string]string),
		succeeded: make(map[string]bool),
	}
	for i, trial := range trials {
		if i < len(records) {
			tracker.record(trial, records[i])
		}
	}
	return tracker
}

func (t *oomShortCircuitTracker) record(trial Trial, rec map[string]any) {
	if t == nil || rec == nil {
		return
	}
	key := trialOOMKey(trial)
	st := asString(rec["status"])
	if st == "done" {
		t.succeeded[key] = true
		delete(t.failed, key)
		return
	}
	if st != "failed" && st != "smoke_blocked" {
		return
	}
	if t.succeeded[key] {
		return
	}
	reason := strings.TrimSpace(asString(rec["reason"]))
	code := supervisor.ExtractFailureCode(reason)
	if !supervisor.IsStartupFailureCode(code) {
		return
	}
	if _, exists := t.failed[key]; !exists {
		t.failed[key] = string(code)
	}
}

func (t *oomShortCircuitTracker) apply(trial Trial, rec map[string]any) bool {
	if t == nil || len(t.failed) == 0 || rec == nil {
		return false
	}
	key := trialOOMKey(trial)
	if t.succeeded[key] {
		return false
	}
	prevCode, hit := t.failed[key]
	if !hit {
		return false
	}
	rec["status"] = "failed"
	if prevCode != "" {
		rec["reason"] = "previous_trial_startup_failed: " + prevCode
	} else {
		rec["reason"] = "previous_trial_startup_failed"
	}
	return true
}

func collectStartupFailureLimitations(summary map[string]any, lims []string, details map[string]any) []string {
	rows, ok := asSliceOfMaps(summary["trials"])
	if !ok {
		return lims
	}
	firstReason := ""
	for _, row := range rows {
		st := asString(row["status"])
		if st != "failed" && st != "smoke_blocked" {
			continue
		}
		rawReason := strings.TrimSpace(asString(row["reason"]))
		if rawReason == "" {
			continue
		}
		if firstReason == "" {
			firstReason = rawReason
		}
		if code := supervisor.ExtractFailureCode(rawReason); supervisor.IsStartupFailureCode(code) {
			if !slices.Contains(lims, string(code)) {
				lims = append(lims, string(code))
			}
			if details != nil {
				if _, exists := details["failure_reason"]; !exists {
					details["failure_reason"] = rawReason
				}
			}
		}
	}
	if firstReason != "" && details != nil {
		if _, exists := details["failure_reason"]; !exists {
			details["failure_reason"] = firstReason
		}
	}
	return lims
}

func publishStudioReport(srcStudioJSON, runID, reportsRoot string) (string, error) {
	safeID := strings.TrimSpace(runID)
	if safeID == "" || strings.ContainsAny(safeID, `/\`) || safeID == "." || safeID == ".." {
		return "", fmt.Errorf("invalid run_id for report publish: %q", runID)
	}
	raw, err := os.ReadFile(srcStudioJSON)
	if err != nil {
		return "", err
	}
	dstDir := filepath.Join(reportsRoot, safeID)
	if err := os.MkdirAll(dstDir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dstDir, "studio.json")
	f, err := os.CreateTemp(dstDir, filepath.Base(dst)+".tmp-*")
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		return "", err
	}
	if err := f.Close(); err != nil {
		return "", err
	}
	if err := renameReplaceFile(tmp, dst); err != nil {
		return "", err
	}
	cleanup = false
	return dst, nil
}
