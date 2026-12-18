package core

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"inferyard/internal/analysis"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

type SpeedPlanRef struct {
	Path           string   `json:"path"`
	SHA256         string   `json:"sha256"`
	TrialIDs       []string `json:"trial_ids"`
	MaxWallSeconds float64  `json:"max_wall_seconds"`
}

type SpeedBatchRef struct {
	Path string                  `json:"path"`
	Runs []inferyard.SpeedRunRef `json:"runs"`
}

type ContextSpeedTask struct {
	DisplayModel  string         `json:"display_model,omitempty"`
	DisplayEngine string         `json:"display_engine,omitempty"`
	Completed     int            `json:"completed"`
	Model         string         `json:"model"`
	Engine        string         `json:"engine"`
	Context       int            `json:"context"`
	Stage         string         `json:"stage"`
	Operations    string         `json:"operations"`
	Plan          *SpeedPlanRef  `json:"plan"`
	Batch         *SpeedBatchRef `json:"batch"`
}

type StartContextSpeedRequest struct {
	Model   string
	Engine  string
	Context int
}

type speedTaskWire struct {
	Version int     `json:"version"`
	Task    RunTask `json:"task"`
}

func (s *Service) speedFrozenIdentity(batch string, task *ContextSpeedTask) {
	s.speedFrozenIdentityWith(batch, task, nil)
}

func (s *Service) speedExecutionBoundary(t *runEntry) error {
	u := s.userSettings()
	w, results := workspaceRoot(u), s.resultsRoot(u)
	if w == nil || results == nil || t.Task.ContextSpeed == nil || t.Task.ContextSpeed.Plan == nil {
		return os.ErrInvalid
	}
	if root, err := Resolve(*results, t.root); err != nil || root != t.root {
		return os.ErrInvalid
	}
	if _, err := os.Lstat(t.root); !os.IsNotExist(err) {
		return os.ErrExist
	}
	plan, err := Resolve(*w, t.Task.ContextSpeed.Plan.Path)
	if err != nil || plan != t.Task.ContextSpeed.Plan.Path {
		return os.ErrInvalid
	}
	if ref, e := readSpeedPlan(plan); e != nil || ref.SHA256 != t.Task.ContextSpeed.Plan.SHA256 {
		return os.ErrInvalid
	}
	return nil
}

func readSpeedPlan(path string) (SpeedPlanRef, *ApiError) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return SpeedPlanRef{}, Err("plan_unreadable")
	}
	var p struct {
		SchemaVersion int    `json:"schema_version"`
		SHA256        string `json:"plan_sha256"`
		Experiment    struct {
			Profile string `json:"profile"`
			Budget  struct {
				MaxRequests    int     `json:"max_requests"`
				MaxWallSeconds float64 `json:"max_wall_seconds"`
			} `json:"budget"`
		} `json:"experiment"`
		Trials []struct {
			ID          string `json:"trial_id"`
			RepeatIndex int    `json:"repeat_index"`
		} `json:"trials"`
	}
	if json.Unmarshal(raw, &p) != nil || p.SchemaVersion != 3 || p.Experiment.Profile != "context-speed.v1" || len(p.SHA256) != 64 || len(p.Trials) != 5 || p.Experiment.Budget.MaxRequests != 5 || p.Experiment.Budget.MaxWallSeconds <= 0 {
		return SpeedPlanRef{}, Err("plan_invalid")
	}
	ref := SpeedPlanRef{Path: path, SHA256: p.SHA256, MaxWallSeconds: p.Experiment.Budget.MaxWallSeconds, TrialIDs: make([]string, 0, len(p.Trials))}
	seen := make(map[string]bool, len(p.Trials))
	for i, t := range p.Trials {
		if t.ID == "" || t.RepeatIndex != i || seen[t.ID] {
			return SpeedPlanRef{}, Err("plan_invalid")
		}
		seen[t.ID] = true
		ref.TrialIDs = append(ref.TrialIDs, t.ID)
	}
	return ref, nil
}

const speedResultFileSuffix = ".result.json"

func isSpeedTaskRecordFile(name string) bool {
	return strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, speedResultFileSuffix)
}

func saveSpeedTask(root string, task RunTask) error {
	if root == "" || task.TaskId == "" || strings.ContainsAny(task.TaskId, `/\:.`) {
		return os.ErrInvalid
	}
	if resolved, err := Resolve(filepath.Dir(filepath.Dir(root)), root); err != nil || resolved != root {
		return os.ErrInvalid
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	target := filepath.Join(root, task.TaskId+".json")
	if st, err := os.Lstat(target); err == nil && !st.Mode().IsRegular() {
		return os.ErrInvalid
	}
	raw, err := json.Marshal(speedTaskWire{1, task})
	if err != nil {
		return err
	}
	return writeFileTempCommit(root, target, raw, 0, terminal(task.State), false)
}

func saveSpeedResult(root, taskID string, result inferyard.ContextSpeedResult) error {
	if root == "" || taskID == "" || strings.ContainsAny(taskID, `/\:.`) || result.ReadState != "readable" || result.ReadError != nil {
		return os.ErrInvalid
	}
	if resolved, err := Resolve(filepath.Dir(filepath.Dir(root)), root); err != nil || resolved != root {
		return os.ErrInvalid
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	target := filepath.Join(root, taskID+speedResultFileSuffix)
	if st, err := os.Lstat(target); err == nil && !st.Mode().IsRegular() {
		return os.ErrInvalid
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return writeFileTempCommit(root, target, raw, 0600, true, false)
}

func loadPersistedSpeedResult(workspace, taskID string, task *ContextSpeedTask) (inferyard.ContextSpeedResult, bool) {
	if workspace == "" || taskID == "" || strings.ContainsAny(taskID, `/\:.`) || task == nil {
		return inferyard.ContextSpeedResult{}, false
	}
	root, err := Resolve(workspace, filepath.Join(workspace, "logs", "context-speed-tasks"))
	if err != nil {
		return inferyard.ContextSpeedResult{}, false
	}
	target, err := Resolve(root, filepath.Join(root, taskID+speedResultFileSuffix))
	if err != nil {
		return inferyard.ContextSpeedResult{}, false
	}
	st, err := os.Lstat(target)
	if err != nil || !st.Mode().IsRegular() {
		return inferyard.ContextSpeedResult{}, false
	}
	raw, err := os.ReadFile(target)
	if err != nil {
		return inferyard.ContextSpeedResult{}, false
	}
	var res inferyard.ContextSpeedResult
	if json.Unmarshal(raw, &res) != nil || res.ReadState != "readable" {
		return inferyard.ContextSpeedResult{}, false
	}
	if validateContextSpeedPlanBindings(task, res) != nil {
		return inferyard.ContextSpeedResult{}, false
	}
	return res, true
}

func (s *Service) ContextSpeedHistory() ([]RunTask, *ApiError) {
	u := s.userSettings()
	w, results := workspaceRoot(u), s.resultsRoot(u)
	rows := []RunTask{}
	if w == nil || results == nil {
		return rows, nil
	}
	canonW, err := canonical(*w)
	if err != nil {
		return nil, Err("task_history_unreadable")
	}
	canonResults, err := canonical(*results)
	if err != nil {
		return nil, Err("task_history_unreadable")
	}
	root, err := resolveUnderCanonical(canonW, filepath.Join(*w, "logs", "context-speed-tasks"))
	if err != nil {
		return nil, Err("task_history_unreadable")
	}
	rows, knownTasks, knownBatches := s.loadSpeedTasksFromDB(canonW, canonResults)
	entries, err := os.ReadDir(root)
	if err != nil && !os.IsNotExist(err) {
		return nil, Err("task_history_unreadable")
	}
	for _, entry := range entries {
		if !isSpeedTaskRecordFile(entry.Name()) {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		if knownTasks[id] {
			continue
		}
		row := RunTask{TaskId: id, Kind: "context_speed", State: "failed", Error: Err("task_record_invalid"), ContextSpeed: &ContextSpeedTask{Stage: "failed"}}
		if !entry.IsDir() {
			var path string
			var pathErr error
			if entry.Type()&os.ModeSymlink == 0 {
				path = filepath.Join(root, entry.Name())
			} else {
				path, pathErr = resolveUnderCanonical(root, filepath.Join(root, entry.Name()))
			}
			if pathErr == nil {
				if v, ok := s.readSpeedTaskWireCached(path, id); ok {
					valid := true
					if v.ContextSpeed.Batch != nil {
						_, e := resolveUnderCanonical(canonResults, v.ContextSpeed.Batch.Path)
						valid = e == nil
					}
					if valid && v.ContextSpeed.Plan != nil {
						_, e := resolveUnderCanonical(canonW, v.ContextSpeed.Plan.Path)
						valid = e == nil
					}
					if valid {
						row = v
						if !terminal(row.State) {
							row.State, row.Error = "failed", Err("task_interrupted")
						}
					}
				}
			}
		}
		if row.ContextSpeed != nil && row.ContextSpeed.Batch != nil {
			knownBatches[row.ContextSpeed.Batch.Path] = true
		}
		rows = append(rows, row)
	}
	paths, scanErr := evidence.ContextSpeedBatchPaths(*results)
	if scanErr != nil {
		return rows, Err("task_history_unreadable")
	}
	var regIdx speedRegistryIndex
	for _, path := range paths {
		if !withinCanonicalDir(canonResults, path) || !isNonSymlinkDir(path) {
			path, err = resolveUnderCanonical(canonResults, path)
			if err != nil {
				continue
			}
		}
		if knownBatches[path] {
			continue
		}
		var plan SpeedPlanRef
		planErr := Err("plan_unreadable")
		if planPath, pathErr := resolveFrozenPlanFile(path, "plan.json"); pathErr == nil {
			plan, planErr = s.readSpeedPlanCached(planPath)
		}
		hash := sha256.Sum256([]byte(path))
		task := RunTask{TaskId: fmt.Sprintf("batch%x", hash[:16]), Kind: "context_speed", State: "done", ContextSpeed: &ContextSpeedTask{Stage: "done", Batch: &SpeedBatchRef{Path: path}}}
		if planErr != nil {
			task.State, task.Error = "failed", planErr
		} else {
			task.ContextSpeed.Plan = &plan
		}
		s.speedFrozenIdentityWith(path, task.ContextSpeed, &regIdx)
		knownBatches[path] = true
		rows = append(rows, task)
	}
	for _, t := range s.RunTasks() {
		if t.ContextSpeed == nil {
			continue
		}
		replaced := false
		for i, r := range rows {
			if r.TaskId == t.TaskId {
				rows[i], replaced = t, true
				break
			}
		}
		if !replaced {
			rows = append(rows, t)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].CreatedAt > rows[j].CreatedAt })
	return rows, nil
}

const contextSpeedCacheKey = "go"

func (s *Service) ReadContextSpeed(ctx context.Context, id string) (inferyard.ContextSpeedResult, *ApiError) {
	rows, e := s.ContextSpeedHistory()
	if e != nil {
		return inferyard.ContextSpeedResult{}, e
	}
	for _, t := range rows {
		if t.TaskId != id {
			continue
		}
		if !terminal(t.State) {
			return inferyard.ContextSpeedResult{}, Conflict("run_active")
		}
		return s.readContextSpeed(ctx, t.TaskId, t.ContextSpeed)
	}
	return inferyard.ContextSpeedResult{}, Err("not_found")
}

func (s *Service) readContextSpeed(ctx context.Context, taskID string, task *ContextSpeedTask) (inferyard.ContextSpeedResult, *ApiError) {
	fail := func(code string) (inferyard.ContextSpeedResult, *ApiError) {
		return inferyard.ContextSpeedResult{}, Err(code)
	}
	if task == nil || task.Batch == nil {
		return fail("batch_not_created")
	}
	u := s.userSettings()
	w, results := workspaceRoot(u), s.resultsRoot(u)
	if results == nil {
		return fail("settings_incomplete")
	}
	path, err := Resolve(*results, task.Batch.Path)
	if err != nil {
		return fail("output_root_outside_results")
	}
	if ctx.Err() != nil {
		return fail("cancelled")
	}
	if _, statErr := os.Lstat(path); os.IsNotExist(statErr) && w != nil && taskID != "" {
		if persisted, ok := s.loadPersistedSpeedResultFromDB(*w, taskID, task); ok {
			return persisted, nil
		}
		if persisted, ok := loadPersistedSpeedResult(*w, taskID, task); ok {
			return persisted, nil
		}
	}
	planSHA := ""
	if task.Plan != nil {
		planSHA = task.Plan.SHA256
	}
	if cached, ok := s.cachedSpeedResultGet(path, contextSpeedCacheKey, planSHA); ok {
		return cached, nil
	}
	execRes, err := analysis.ExecuteContextSpeed(ctx, path)
	if isContextCancelled(ctx, err) {
		return fail("cancelled")
	}
	if err != nil {
		return fail("cli_error")
	}
	return s.parseAndCacheContextSpeed(execRes, *results, path, planSHA, task)
}

func isContextCancelled(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (s *Service) parseAndCacheContextSpeed(
	execRes analysis.ContextSpeedExecution, resultsRoot, path, planSHA string, task *ContextSpeedTask,
) (inferyard.ContextSpeedResult, *ApiError) {
	fail := func(code string) (inferyard.ContextSpeedResult, *ApiError) {
		return inferyard.ContextSpeedResult{}, Err(code)
	}
	raw, err := canonicaljson.MarshalCompact(execRes.CommandPayload())
	if err != nil {
		return fail("context_speed_invalid_response")
	}
	r, err := inferyard.ParseContextSpeed(raw, execRes.ExitCode)
	if err != nil {
		return fail("context_speed_invalid_response")
	}
	if r.ReadError != nil {
		return inferyard.ContextSpeedResult{}, contextSpeedReadError(execRes.ExitCode, r.ReadError.Code)
	}
	envelope, err := inferyard.Parse(raw)
	if err != nil || envelope.EvidenceDir == nil {
		return fail("context_speed_invalid_response")
	}
	if bindErr := validateContextSpeedBindings(resultsRoot, path, *envelope.EvidenceDir, task, r); bindErr != nil {
		return inferyard.ContextSpeedResult{}, bindErr
	}
	if execRes.ExitCode == 0 && envelope.Status == "finished" && envelope.Completeness == "complete" {
		s.cachedSpeedResultPut(path, contextSpeedCacheKey, planSHA, r)
	}
	return r, nil
}

func contextSpeedReadError(exitCode int, reason string) *ApiError {
	code := "cli_error"
	if exitCode == 2 {
		code = "cli_blocked"
	}
	e := Err(code)
	if fixedReason.MatchString(reason) {
		e.Limitations = []string{reason}
	}
	return e
}

func validateContextSpeedPlanBindings(task *ContextSpeedTask, r inferyard.ContextSpeedResult) *ApiError {
	if task.Plan == nil {
		return nil
	}
	if r.Source.PlanSHA256 != task.Plan.SHA256 || len(task.Plan.TrialIDs) != 5 || len(r.Samples) != len(task.Plan.TrialIDs) {
		return Err("plan_identity_mismatch")
	}
	for i, sample := range r.Samples {
		if sample.TrialID != task.Plan.TrialIDs[i] {
			return Err("trial_identity_mismatch")
		}
	}
	return nil
}

func validateContextSpeedBindings(resultsRoot, path, evidenceDir string, task *ContextSpeedTask, r inferyard.ContextSpeedResult) *ApiError {
	if returned, err := Resolve(resultsRoot, evidenceDir); err != nil || returned != path {
		return Err("batch_identity_mismatch")
	}
	if planErr := validateContextSpeedPlanBindings(task, r); planErr != nil {
		return planErr
	}
	for _, sample := range r.Samples {
		if sample.Run != nil {
			if _, err := Resolve(path, filepath.Join(path, filepath.FromSlash(sample.Run.Path))); err != nil {
				return Err("run_identity_mismatch")
			}
		}
	}
	return nil
}
