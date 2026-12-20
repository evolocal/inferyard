package remotenode

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
	rt "inferyard/internal/runtime"
	"inferyard/studio/internal/remote"
)

const speedPollInterval = 200 * time.Millisecond

type contextSpeedSpec struct {
	ModelPath      string
	ModelName      string
	EnginePath     string
	EngineName     string
	RuntimeReceipt string
	ContextSize    int
}

type speedRunState struct {
	jobID         string
	jobDir        string
	opsDir        string
	batchDir      string
	svcMgr        *ServiceManager
	tempServiceID string
	record        map[string]any
	recordMu      sync.Mutex
}

func buildInitialSpeedRecord(jobID, jobDir string, spec contextSpeedSpec, queued bool) map[string]any {
	return buildInitialJobRecord(jobID, "context_speed", queued, map[string]any{
		"context_speed": map[string]any{
			"display_model":  spec.ModelName,
			"display_engine": spec.EngineName,
			"completed":      0,
			"model":          spec.ModelPath,
			"engine":         spec.EnginePath,
			"context":        spec.ContextSize,
			"stage":          "preparing",
			"operations":     filepath.Join(jobDir, "ops"),
		},
	})
}

func isInstallationEngine(params map[string]any, engineRaw string) bool {
	if isTruthyJSONValue(params["installation"]) {
		return true
	}
	if engineRaw == "" {
		return false
	}
	if filepath.Base(engineRaw) == "installation.json" {
		return true
	}
	return isExistingDir(engineRaw) && isPlainRegularFile(filepath.Join(engineRaw, "installation.json"))
}

func validateContextSpeedParams(params map[string]any) (contextSpeedSpec, *remote.RPCError) {
	modelRaw := strings.TrimSpace(firstNonEmptyString(params["model_path"], params["model"]))
	if modelRaw == "" {
		return contextSpeedSpec{}, &remote.RPCError{Code: "invalid_params", Message: "model_path is required"}
	}
	engineRaw := strings.TrimSpace(firstNonEmptyString(params["engine_path"], params["engine"], params["runtime_receipt"]))
	if isInstallationEngine(params, engineRaw) {
		return contextSpeedSpec{}, &remote.RPCError{Code: "invalid_params", Message: "local_engine_context_speed_unsupported"}
	}
	if engineRaw == "" {
		return contextSpeedSpec{}, &remote.RPCError{Code: "invalid_params", Message: "engine_path is required"}
	}
	rawCtx := params["context_size"]
	if rawCtx == nil {
		rawCtx = params["context"]
	}
	ctxPtr := extractOptionalInt(rawCtx)
	if ctxPtr == nil || bundles.ContextSpeedCases()[*ctxPtr] == "" {
		return contextSpeedSpec{}, &remote.RPCError{Code: "invalid_params", Message: "context_unsupported"}
	}
	modelName := strings.TrimSpace(stringField(params, "model_name"))
	if modelName == "" {
		modelName = filePathStem(modelRaw)
	}
	engineName := strings.TrimSpace(stringField(params, "engine_name"))
	if engineName == "" {
		engineName = filepath.Base(engineRaw)
	}
	return contextSpeedSpec{
		ModelPath:      modelRaw,
		ModelName:      modelName,
		EnginePath:     engineRaw,
		EngineName:     engineName,
		RuntimeReceipt: strings.TrimSpace(stringField(params, "runtime_receipt")),
		ContextSize:    *ctxPtr,
	}, nil
}

func (m *JobManager) runContextSpeedJob(
	ctx context.Context, jobDir string, params, record map[string]any,
) {
	spec, rpcErr := validateContextSpeedParams(params)
	if rpcErr != nil {
		m.failSpeedJob(record, errors.New(rpcErr.Message))
		return
	}
	svcMgr, ownSvcMgr := m.resolveServiceManager()
	if ownSvcMgr {
		defer svcMgr.Close()
	}
	st := &speedRunState{
		jobID:    stringField(record, "job_id"),
		jobDir:   jobDir,
		opsDir:   filepath.Join(jobDir, "ops"),
		batchDir: filepath.Join(jobDir, "results", "context-speed-batch"),
		svcMgr:   svcMgr,
		record:   record,
	}
	defer func() {
		st.recordMu.Lock()
		succeeded := stringField(st.record, "state") == "done"
		st.recordMu.Unlock()
		if reason := st.cleanupEphemeral(succeeded); reason != "" {
			st.recordMu.Lock()
			_ = m.saveJobRecord(st.jobID, st.record)
			snap := cloneMapShallow(st.record)
			st.recordMu.Unlock()
			m.emitJobEvent(remote.EventJobUpdated, snap)
		}
	}()

	err := m.executeContextSpeedBody(ctx, st, spec)
	if err == nil {
		return
	}
	st.cleanupEphemeral(false)
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		m.setSpeedStage(st, "cancelled", "cancelled", nil, map[string]any{
			"code":        130,
			"finished_at": time.Now().UTC().Format(time.RFC3339),
		})
		return
	}
	m.setSpeedStage(st, "failed", "failed", nil, map[string]any{
		"code":        4,
		"finished_at": time.Now().UTC().Format(time.RFC3339),
		"error":       formatJobError(err),
	})
}

func (st *speedRunState) cleanupEphemeral(succeeded bool) string {
	sid := st.tempServiceID
	st.tempServiceID = ""
	reason := cleanupTempService(st.svcMgr, sid, nil, succeeded)
	if reason != "" {
		st.recordMu.Lock()
		st.record["temp_service_stop_error"] = reason
		st.recordMu.Unlock()
	}
	removeJobOpsDir(st.jobDir, st.opsDir)
	return reason
}

func (m *JobManager) executeContextSpeedBody(
	ctx context.Context, st *speedRunState, spec contextSpeedSpec,
) error {
	st.recordMu.Lock()
	if stringField(st.record, "started_at") == "" {
		st.record["started_at"] = time.Now().UTC().Format(time.RFC3339)
	}
	st.record["queued"] = false
	st.recordMu.Unlock()
	zero := 0
	m.setSpeedStage(st, "preparing", "starting", &zero, nil)

	candidateTOML, port, err := prepareSpeedCandidateSync(ctx, spec, st.opsDir, st.batchDir)
	if err != nil {
		return err
	}
	m.setSpeedStage(st, "binding", "", nil, nil)
	plan, err := buildTempServicePlan(ctx, candidateTOML, "llama-cpp", "prism_llama_server_v1")
	if err != nil {
		return err
	}
	sid, ep, err := m.startTempService(ctx, st.svcMgr, tempServiceLaunchReq{
		plan:        plan,
		port:        port,
		modelName:   spec.ModelName,
		engineName:  spec.EngineName,
		isCancelled: func() bool { return m.isJobCancelRequested(st.jobID) },
	})
	if err != nil {
		return err
	}
	st.tempServiceID = sid
	if err := verifyJobServiceIdentity(ep); err != nil {
		return err
	}
	m.setSpeedStage(st, "planning", "", nil, nil)
	planJSON, err := bindAndPlanSpeedSync(ctx, candidateTOML, st.opsDir, ep)
	if err != nil {
		return err
	}
	m.setSpeedStage(st, "measuring", "running", &zero, nil)
	lastDone, res := m.executeSpeedBatchAndPoll(ctx, st, planJSON)
	return m.finalizeSpeedResults(ctx, st, res, lastDone)
}

func (m *JobManager) executeSpeedBatchAndPoll(
	ctx context.Context, st *speedRunState, planJSON string,
) (int, rt.RunResult) {
	var doneMu sync.Mutex
	lastCompleted := 0
	updateCount := func(n int) {
		if n > 5 {
			n = 5
		}
		doneMu.Lock()
		changed := n > lastCompleted
		if changed {
			lastCompleted = n
		}
		cur := lastCompleted
		doneMu.Unlock()
		if changed {
			m.setSpeedStage(st, "measuring", "", &cur, nil)
		}
	}
	stopCh := make(chan struct{})
	pollDone := make(chan struct{})
	go func() {
		defer close(pollDone)
		ticker := time.NewTicker(speedPollInterval)
		defer ticker.Stop()
		for {
			updateCount(countSealedSpeedTrials(st.batchDir))
			select {
			case <-stopCh:
				return
			case <-ticker.C:
			}
		}
	}()
	emitter := evidence.NewLiveEventEmitter(func(eventType string, payload map[string]any) {
		if eventType == "batch_trial_sealed" {
			if n, ok := jsonNumberInt(payload["completed"]); ok {
				updateCount(n)
			}
		}
	})
	emitter.SetWorkerMode(true)
	res := rt.ExecuteBatchRun(ctx, rt.BatchRunOptions{
		PlanDir:    planJSON,
		OutputRoot: st.batchDir,
		LiveEvents: emitter,
	})
	close(stopCh)
	<-pollDone
	doneMu.Lock()
	finalCount := lastCompleted
	doneMu.Unlock()
	return finalCount, res
}

func (m *JobManager) finalizeSpeedResults(
	ctx context.Context, st *speedRunState, res rt.RunResult, lastDone int,
) error {
	st.recordMu.Lock()
	st.record["code"] = res.ExitCode
	st.record["evidence_dir"] = st.batchDir
	st.record["run_path"] = st.batchDir
	st.record["result"] = formatRunResultMap("run", res)
	st.recordMu.Unlock()

	m.setSpeedStage(st, "reading", "", nil, nil)
	speedExec, _ := analysis.ExecuteContextSpeed(ctx, st.batchDir)
	details := speedExec.Details
	doneCount := lastDone
	if details != nil && stringField(details, "read_state") == "readable" {
		_ = m.saveJobSpeedResult(st.jobID, details)
		if samples := extractAnyMapSlice(details["samples"]); len(samples) > 0 {
			doneCount = len(samples)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339)
	cancelled := res.ExitCode == 130 || ctx.Err() != nil || m.isJobCancelRequested(st.jobID)
	succeeded := res.ExitCode == 0 && speedExec.ExitCode == 0 && !cancelled
	st.cleanupEphemeral(succeeded)
	if cancelled {
		m.setSpeedStage(st, "cancelled", "cancelled", &doneCount, map[string]any{"finished_at": now})
		return nil
	}
	if succeeded {
		m.setSpeedStage(st, "done", "done", &doneCount, map[string]any{"finished_at": now})
		return nil
	}
	errCode := pickSpeedErrorCode(res, details)
	m.setSpeedStage(st, "failed", "failed", &doneCount, map[string]any{
		"finished_at": now,
		"error": map[string]any{
			"code":        errCode,
			"message":     errCode,
			"limitations": []string{errCode},
		},
	})
	return nil
}

func pickSpeedErrorCode(res rt.RunResult, details map[string]any) string {
	if res.ExitCode != 0 && len(res.Limitations) > 0 && res.Limitations[0] != "" {
		return res.Limitations[0]
	}
	if details != nil {
		if errMap, ok := details["error"].(map[string]any); ok {
			if code := stringField(errMap, "code"); code != "" {
				return code
			}
			return "context_speed_failed"
		}
	}
	if len(res.Limitations) > 0 && res.Limitations[0] != "" {
		return res.Limitations[0]
	}
	return "context_speed_failed"
}

func (m *JobManager) setSpeedStage(
	st *speedRunState, stage, state string, completed *int, extra map[string]any,
) {
	st.recordMu.Lock()
	existingCS, hasCS := st.record["context_speed"].(map[string]any)
	if hasCS || (stage != "cancelled" && stage != "failed") {
		speedInfo := cloneMapShallow(existingCS)
		if speedInfo == nil {
			speedInfo = map[string]any{}
		}
		speedInfo["stage"] = stage
		if completed != nil {
			speedInfo["completed"] = *completed
		}
		st.record["context_speed"] = speedInfo
	}
	if stage == "measuring" || stage == "done" {
		st.record["preparation_stage"] = ""
	} else {
		st.record["preparation_stage"] = stage
	}
	if state != "" {
		st.record["state"] = state
		st.record["status"] = state
	}
	for k, v := range extra {
		st.record[k] = v
	}
	snap := m.persistJobRecord(st.jobID, st.record)
	if !isActiveJobState(normalizedJobState(snap)) {
		replaceMapContents(st.record, snap)
	}
	st.recordMu.Unlock()
	m.emitJobEvent(remote.EventJobUpdated, snap)
}

func (m *JobManager) failSpeedJob(record map[string]any, err error) {
	jobID := stringField(record, "job_id")
	record["state"] = "failed"
	record["status"] = "failed"
	record["code"] = 4
	record["finished_at"] = time.Now().UTC().Format(time.RFC3339)
	record["error"] = formatJobError(err)
	snap := m.persistJobRecord(jobID, record)
	replaceMapContents(record, snap)
	m.emitJobEvent(remote.EventJobUpdated, snap)
}
