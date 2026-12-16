package cleanup

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/matrix"
)

type matrixServiceReceipt struct {
	Status     string `json:"status"`
	State      string `json:"state"`
	PID        int64  `json:"pid"`
	StartTicks int64  `json:"start_ticks"`
}

func cleanMatrixDir(opts Options) (Result, error) {
	canonDir, err := canonicalExistingDir(opts.MatrixDir)
	if err != nil {
		return Result{}, err
	}
	if matrix.OutputRunning(canonDir) {
		return Result{}, &BlockedError{
			Code:    "matrix_active",
			Message: "a matrix run is currently active in this directory",
		}
	}
	if !opts.DryRun {
		lock, err := matrix.AcquireOutputLock(canonDir, 0)
		if err != nil {
			if _, blocked := matrix.IsBlocked(err); blocked {
				return Result{}, &BlockedError{
					Code:    "matrix_active",
					Message: "a matrix run is currently active in this directory",
				}
			}
			return Result{}, err
		}
		defer func() { _ = lock.Release() }()
	}

	var planned []plannedTarget
	switch opts.Scope {
	case ScopeIntermediates:
		planned, err = collectMatrixIntermediates(canonDir, opts.ProcessStartTicks)
	case ScopeAll:
		planned, err = collectMatrixAll(canonDir)
	default:
		return Result{}, &BlockedError{Code: "invalid_input", Field: "scope", Message: "unsupported scope"}
	}
	if err != nil {
		return Result{}, err
	}
	return finalizePlannedResult(ModeMatrix, canonDir, opts.Scope, opts.DryRun, planned)
}

func verifyMatrixComplete(canonDir string) error {
	summaryPath := filepath.Join(canonDir, "matrix-summary.json")
	if !isRegularNoSymlink(summaryPath) {
		return &BlockedError{
			Code:    "matrix_incomplete",
			Message: "matrix-summary.json is missing; refusing full cleanup",
		}
	}
	raw, err := os.ReadFile(summaryPath)
	if err != nil {
		return err
	}
	var doc struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Status != "complete" {
		return &BlockedError{
			Code:    "matrix_incomplete",
			Message: "matrix run status is not complete; refusing full cleanup",
		}
	}
	reportDir := filepath.Join(canonDir, "report")
	sym, info, err := isSymlink(reportDir)
	if err != nil || sym || !info.IsDir() || !isRegularNoSymlink(filepath.Join(reportDir, "studio.json")) {
		return &BlockedError{
			Code:    "matrix_incomplete",
			Message: "report/studio.json is missing; refusing full cleanup",
		}
	}
	return nil
}

func collectMatrixAll(canonDir string) ([]plannedTarget, error) {
	if err := verifyMatrixComplete(canonDir); err != nil {
		return nil, err
	}
	var planned []plannedTarget
	for _, name := range []string{"smoke", "trials", matrix.NodeStateDir} {
		target := filepath.Join(canonDir, name)
		if _, err := os.Lstat(target); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		item, err := inspectAndMeasure(target, true)
		if err != nil {
			return nil, err
		}
		planned = append(planned, item)
	}
	return planned, nil
}

func collectMatrixIntermediates(canonDir string, ticksFn func(int) (int64, error)) ([]plannedTarget, error) {
	var planned []plannedTarget
	for _, group := range []string{"smoke", "trials"} {
		opsItems, err := collectAttemptOpsDirs(filepath.Join(canonDir, group))
		if err != nil {
			return nil, err
		}
		planned = append(planned, opsItems...)
	}
	nodeItems, err := collectMatrixNodeStateIntermediates(filepath.Join(canonDir, matrix.NodeStateDir), ticksFn)
	if err != nil {
		return nil, err
	}
	return append(planned, nodeItems...), nil
}

func collectAttemptOpsDirs(groupDir string) ([]plannedTarget, error) {
	sym, info, err := isSymlink(groupDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if sym {
		return nil, &BlockedError{Code: "symlink_refused", Message: "matrix trial directory cannot be a symlink"}
	}
	if !info.IsDir() {
		return nil, nil
	}
	trialEntries, err := os.ReadDir(groupDir)
	if err != nil {
		return nil, err
	}
	var out []plannedTarget
	for _, trialEnt := range trialEntries {
		trialDir := filepath.Join(groupDir, trialEnt.Name())
		tSym, tInfo, tErr := isSymlink(trialDir)
		if errors.Is(tErr, os.ErrNotExist) {
			continue
		}
		if tErr != nil {
			return nil, tErr
		}
		if tSym {
			return nil, &BlockedError{Code: "symlink_refused", Message: "refusing to traverse symlinked trial directory"}
		}
		if !tInfo.IsDir() {
			continue
		}
		attempts, err := os.ReadDir(trialDir)
		if err != nil {
			return nil, err
		}
		for _, att := range attempts {
			if !strings.HasPrefix(att.Name(), "attempt-") {
				continue
			}
			attDir := filepath.Join(trialDir, att.Name())
			aSym, aInfo, aErr := isSymlink(attDir)
			if errors.Is(aErr, os.ErrNotExist) {
				continue
			}
			if aErr != nil {
				return nil, aErr
			}
			if aSym {
				return nil, &BlockedError{Code: "symlink_refused", Message: "refusing to traverse symlinked attempt directory"}
			}
			if !aInfo.IsDir() {
				continue
			}
			opsDir := filepath.Join(attDir, "ops")
			if _, statErr := os.Lstat(opsDir); errors.Is(statErr, os.ErrNotExist) {
				continue
			} else if statErr != nil {
				return nil, statErr
			}
			item, err := inspectAndMeasure(opsDir, true)
			if err != nil {
				return nil, err
			}
			out = append(out, item)
		}
	}
	return out, nil
}

func collectMatrixNodeStateIntermediates(nodeStateDir string, ticksFn func(int) (int64, error)) ([]plannedTarget, error) {
	sym, info, err := isSymlink(nodeStateDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if sym {
		return nil, &BlockedError{Code: "symlink_refused", Message: ".node-state cannot be a symlink"}
	}
	if !info.IsDir() {
		return nil, nil
	}
	var out []plannedTarget

	repItems, err := collectMatrixTempReports(filepath.Join(nodeStateDir, "reports"))
	if err != nil {
		return nil, err
	}
	out = append(out, repItems...)

	svcItems, err := collectMatrixStoppedServices(filepath.Join(nodeStateDir, "services"), ticksFn)
	if err != nil {
		return nil, err
	}
	return append(out, svcItems...), nil
}

func collectMatrixTempReports(reportsDir string) ([]plannedTarget, error) {
	sym, info, err := isSymlink(reportsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if sym {
		return nil, &BlockedError{Code: "symlink_refused", Message: ".node-state/reports cannot be a symlink"}
	}
	if !info.IsDir() {
		return nil, nil
	}
	entries, err := os.ReadDir(reportsDir)
	if err != nil {
		return nil, err
	}
	var out []plannedTarget
	for _, ent := range entries {
		if !strings.HasPrefix(ent.Name(), "report-") {
			continue
		}
		target := filepath.Join(reportsDir, ent.Name())
		item, err := inspectAndMeasure(target, true)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}

func collectMatrixStoppedServices(servicesDir string, ticksFn func(int) (int64, error)) ([]plannedTarget, error) {
	sym, info, err := isSymlink(servicesDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if sym {
		return nil, &BlockedError{Code: "symlink_refused", Message: ".node-state/services cannot be a symlink"}
	}
	if !info.IsDir() {
		return nil, nil
	}
	entries, err := os.ReadDir(servicesDir)
	if err != nil {
		return nil, err
	}
	var out []plannedTarget
	for _, ent := range entries {
		svcDir := filepath.Join(servicesDir, ent.Name())
		sSym, sInfo, sErr := isSymlink(svcDir)
		if errors.Is(sErr, os.ErrNotExist) {
			continue
		}
		if sErr != nil {
			return nil, sErr
		}
		if sSym {
			return nil, &BlockedError{Code: "symlink_refused", Message: "refusing to clean symlinked service directory"}
		}
		if !sInfo.IsDir() {
			continue
		}
		receiptPath := filepath.Join(svcDir, "receipt.json")
		if !isRegularNoSymlink(receiptPath) {
			continue
		}
		raw, readErr := os.ReadFile(receiptPath)
		if readErr != nil {
			continue
		}
		var rec matrixServiceReceipt
		if json.Unmarshal(raw, &rec) != nil {
			continue
		}
		status := strings.TrimSpace(rec.Status)
		if status == "" {
			status = strings.TrimSpace(rec.State)
		}
		if status != "stopped" && status != "exited" {
			continue
		}
		if rec.PID > 0 && rec.StartTicks > 0 && isProcessPossiblyAlive(rec.PID, rec.StartTicks, ticksFn) {
			continue
		}
		item, err := inspectAndMeasure(svcDir, true)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, nil
}
