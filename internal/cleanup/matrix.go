package cleanup

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"inferyard/internal/matrix"
)

func cleanMatrixDir(opts Options) (Result, error) {
	canonDir, err := canonicalExistingDir(opts.MatrixDir)
	if err != nil {
		return Result{}, err
	}
	if matrix.OutputRunning(canonDir) {
		return Result{}, &BlockedError{Code: "matrix_active", Message: "a matrix run is currently active in this directory"}
	}
	if !opts.DryRun {
		lock, err := matrix.AcquireOutputLock(canonDir, 0)
		if err != nil {
			if _, blocked := matrix.IsBlocked(err); blocked {
				return Result{}, &BlockedError{Code: "matrix_active", Message: "a matrix run is currently active in this directory"}
			}
			return Result{}, err
		}
		defer func() { _ = lock.Release() }()
	}
	var planned []plannedTarget
	if opts.Scope == ScopeAll {
		planned, err = collectMatrixAll(canonDir)
	} else {
		planned, err = collectMatrixIntermediates(canonDir, opts.ProcessStartTicks)
	}
	if err != nil {
		return Result{}, err
	}
	return finalizePlannedResult(ModeMatrix, canonDir, opts.Scope, opts.DryRun, planned)
}

func collectMatrixAll(canonDir string) ([]plannedTarget, error) {
	summaryPath := filepath.Join(canonDir, "matrix-summary.json")
	if !isRegularNoSymlink(summaryPath) {
		return nil, &BlockedError{Code: "matrix_incomplete", Message: "matrix-summary.json is missing; refusing full cleanup"}
	}
	raw, err := os.ReadFile(summaryPath)
	if err != nil {
		return nil, err
	}
	var doc struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(raw, &doc) != nil || doc.Status != "complete" {
		return nil, &BlockedError{Code: "matrix_incomplete", Message: "matrix run status is not complete; refusing full cleanup"}
	}
	reportDir := filepath.Join(canonDir, "report")
	if sym, info, err := isSymlink(reportDir); err != nil || sym || !info.IsDir() || !isRegularNoSymlink(filepath.Join(reportDir, "studio.json")) {
		return nil, &BlockedError{Code: "matrix_incomplete", Message: "report/studio.json is missing; refusing full cleanup"}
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
		groupDir := filepath.Join(canonDir, group)
		ok, err := statOptionalDir(groupDir, "matrix trial directory cannot be a symlink", false)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		trialEntries, err := os.ReadDir(groupDir)
		if err != nil {
			return nil, err
		}
		for _, trialEnt := range trialEntries {
			trialDir := filepath.Join(groupDir, trialEnt.Name())
			if ok, err := statOptionalDir(trialDir, "refusing to traverse symlinked trial directory", false); err != nil {
				return nil, err
			} else if !ok {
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
				if ok, err := statOptionalDir(attDir, "refusing to traverse symlinked attempt directory", false); err != nil {
					return nil, err
				} else if !ok {
					continue
				}
				opsDir := filepath.Join(attDir, "ops")
				if _, err := os.Lstat(opsDir); errors.Is(err, os.ErrNotExist) {
					continue
				} else if err != nil {
					return nil, err
				}
				item, err := inspectAndMeasure(opsDir, true)
				if err != nil {
					return nil, err
				}
				planned = append(planned, item)
			}
		}
	}
	nodeStateDir := filepath.Join(canonDir, matrix.NodeStateDir)
	if ok, err := statOptionalDir(nodeStateDir, ".node-state cannot be a symlink", false); err != nil || !ok {
		return planned, err
	}
	reportsDir := filepath.Join(nodeStateDir, "reports")
	if ok, err := statOptionalDir(reportsDir, ".node-state/reports cannot be a symlink", false); err != nil {
		return nil, err
	} else if ok {
		entries, err := os.ReadDir(reportsDir)
		if err != nil {
			return nil, err
		}
		for _, ent := range entries {
			if strings.HasPrefix(ent.Name(), "report-") {
				item, err := inspectAndMeasure(filepath.Join(reportsDir, ent.Name()), true)
				if err != nil {
					return nil, err
				}
				planned = append(planned, item)
			}
		}
	}
	servicesDir := filepath.Join(nodeStateDir, "services")
	if ok, err := statOptionalDir(servicesDir, ".node-state/services cannot be a symlink", false); err != nil {
		return nil, err
	} else if ok {
		entries, err := os.ReadDir(servicesDir)
		if err != nil {
			return nil, err
		}
		for _, ent := range entries {
			svcDir := filepath.Join(servicesDir, ent.Name())
			if ok, err := statOptionalDir(svcDir, "refusing to clean symlinked service directory", false); err != nil {
				return nil, err
			} else if !ok {
				continue
			}
			receiptPath := filepath.Join(svcDir, "receipt.json")
			raw, err := os.ReadFile(receiptPath)
			var rec struct {
				Status     string `json:"status"`
				State      string `json:"state"`
				PID        int64  `json:"pid"`
				StartTicks int64  `json:"start_ticks"`
			}
			if !isRegularNoSymlink(receiptPath) || err != nil || json.Unmarshal(raw, &rec) != nil {
				continue
			}
			status := strings.TrimSpace(rec.Status)
			if status == "" {
				status = strings.TrimSpace(rec.State)
			}
			if (status != "stopped" && status != "exited") || isProcessPossiblyAlive(rec.PID, rec.StartTicks, ticksFn) {
				continue
			}
			item, err := inspectAndMeasure(svcDir, true)
			if err != nil {
				return nil, err
			}
			planned = append(planned, item)
		}
	}
	return planned, nil
}
