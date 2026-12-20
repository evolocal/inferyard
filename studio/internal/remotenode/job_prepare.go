package remotenode

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/studio/internal/remote"
)

type jobServiceEndpoint struct {
	URL               string
	ServerPID         *int
	ProcessStartTicks *int64
	ServedModel       string
}

type preparedStandardJob struct {
	jobID     string
	jobDir    string
	record    map[string]any
	effParams map[string]any
}

func (m *JobManager) prepareJobs(ctx context.Context, params map[string]any) (preparedJobsResponse, *remote.RPCError) {
	if ctx != nil && ctx.Err() != nil {
		return preparedJobsResponse{}, cancelledRPCError()
	}
	if params == nil {
		return preparedJobsResponse{}, &remote.RPCError{Code: "invalid_params", Message: "params must be an object"}
	}
	jobsRoot := filepath.Join(m.stateDir, jobsDirName)
	if err := os.MkdirAll(jobsRoot, 0o700); err != nil {
		return preparedJobsResponse{}, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	action := strings.ToLower(strings.TrimSpace(stringField(params, "action")))
	if action == "" {
		action = "start"
	}
	queued := m.isExecBusy()
	switch action {
	case "candidate_run":
		return m.prepareCandidateJobEntry(jobsRoot, params, queued)
	case "context_speed":
		return m.prepareContextSpeedJobEntry(jobsRoot, params, queued)
	default:
		return m.prepareStandardOrBatchJobs(ctx, jobsRoot, action, params, queued)
	}
}

func (m *JobManager) prepareCandidateJobEntry(
	jobsRoot string, params map[string]any, queued bool,
) (preparedJobsResponse, *remote.RPCError) {
	spec, rpcErr := validateCandidateRunParams(params)
	if rpcErr != nil {
		return preparedJobsResponse{}, rpcErr
	}
	jobID, jobDir, rpcErr := m.allocateJobDir(jobsRoot, params, map[string]struct{}{})
	if rpcErr != nil {
		return preparedJobsResponse{}, rpcErr
	}
	record := buildInitialCandidateRecord(jobID, spec, queued)
	if err := m.saveJobRecord(jobID, record); err != nil {
		_ = os.RemoveAll(jobDir)
		return preparedJobsResponse{}, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	return preparedJobsResponse{
		Batch: false,
		Jobs:  []preparedJobItem{{JobID: jobID, Record: record, Params: cloneMapShallow(params)}},
	}, nil
}

func (m *JobManager) prepareContextSpeedJobEntry(
	jobsRoot string, params map[string]any, queued bool,
) (preparedJobsResponse, *remote.RPCError) {
	spec, rpcErr := validateContextSpeedParams(params)
	if rpcErr != nil {
		return preparedJobsResponse{}, rpcErr
	}
	jobID, jobDir, rpcErr := m.allocateJobDir(jobsRoot, params, map[string]struct{}{})
	if rpcErr != nil {
		return preparedJobsResponse{}, rpcErr
	}
	record := buildInitialSpeedRecord(jobID, jobDir, spec, queued)
	if err := m.saveJobRecord(jobID, record); err != nil {
		_ = os.RemoveAll(jobDir)
		return preparedJobsResponse{}, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	return preparedJobsResponse{
		Batch: false,
		Jobs:  []preparedJobItem{{JobID: jobID, Record: record, Params: cloneMapShallow(params)}},
	}, nil
}

func (m *JobManager) prepareStandardOrBatchJobs(
	ctx context.Context, jobsRoot, action string, params map[string]any, queued bool,
) (preparedJobsResponse, *remote.RPCError) {
	services := liveServiceRecordsMapWithRef(m.dbRef, m.stateDir)
	specs := []struct {
		listKey string
		itemKey string
		allowed bool
	}{
		{"remote_run_paths", "from_run", action == "resume" || action == "rerun"},
		{"config_paths", "config_path", true},
	}
	for _, spec := range specs {
		rawList, exists := params[spec.listKey]
		if !spec.allowed || !exists {
			continue
		}
		items, isList := coerceAnyList(rawList)
		if !isList {
			continue
		}
		if len(items) == 0 {
			return preparedJobsResponse{}, &remote.RPCError{
				Code:    "invalid_params",
				Message: spec.listKey + " must not be empty",
			}
		}
		expanded := expandBatchJobItems(params, spec.listKey, spec.itemKey, items)
		return m.prepareBatchStandardJobs(ctx, jobsRoot, expanded, services, queued)
	}
	item, rpcErr := m.prepareSingleStandardJob(ctx, jobsRoot, params, services, map[string]struct{}{}, queued)
	if rpcErr != nil {
		return preparedJobsResponse{}, rpcErr
	}
	if err := m.saveJobRecord(item.jobID, item.record); err != nil {
		_ = os.RemoveAll(item.jobDir)
		return preparedJobsResponse{}, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	return preparedJobsResponse{
		Batch: false,
		Jobs:  []preparedJobItem{{JobID: item.jobID, Record: item.record, Params: item.effParams}},
	}, nil
}

func expandBatchJobItems(params map[string]any, listKey, itemKey string, items []any) []map[string]any {
	out := make([]map[string]any, 0, len(items))
	for _, elem := range items {
		entry := make(map[string]any, len(params))
		for k, v := range params {
			if k == listKey || k == "job_id" {
				continue
			}
			entry[k] = v
		}
		entry[itemKey] = elem
		out = append(out, entry)
	}
	return out
}

func (m *JobManager) prepareBatchStandardJobs(
	ctx context.Context, jobsRoot string, items []map[string]any, services map[string]ServiceRecord, queued bool,
) (preparedJobsResponse, *remote.RPCError) {
	prepared := make([]preparedStandardJob, 0, len(items))
	reserved := make(map[string]struct{}, len(items))
	cleanup := func() {
		for _, item := range prepared {
			_ = os.RemoveAll(item.jobDir)
		}
	}
	for i, itemParams := range items {
		itemQueued := queued || i > 0
		entry, rpcErr := m.prepareSingleStandardJob(ctx, jobsRoot, itemParams, services, reserved, itemQueued)
		if rpcErr != nil {
			cleanup()
			return preparedJobsResponse{}, rpcErr
		}
		prepared = append(prepared, entry)
	}
	if err := m.saveJobRecordsBatch(prepared); err != nil {
		cleanup()
		return preparedJobsResponse{}, &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	out := make([]preparedJobItem, 0, len(prepared))
	for _, entry := range prepared {
		out = append(out, preparedJobItem{JobID: entry.jobID, Record: entry.record, Params: entry.effParams})
	}
	return preparedJobsResponse{Batch: true, Jobs: out}, nil
}

func (m *JobManager) prepareSingleStandardJob(
	ctx context.Context,
	jobsRoot string,
	item map[string]any,
	services map[string]ServiceRecord,
	reserved map[string]struct{},
	queued bool,
) (preparedStandardJob, *remote.RPCError) {
	jobID, jobDir, rpcErr := m.allocateJobDir(jobsRoot, item, reserved)
	if rpcErr != nil {
		return preparedStandardJob{}, rpcErr
	}
	req, effParams, rpcErr := buildJobCommandRequest(ctx, jobsRoot, jobID, item, services)
	if rpcErr != nil {
		_ = os.RemoveAll(jobDir)
		return preparedStandardJob{}, rpcErr
	}
	if err := savePreparedCommandRequest(jobDir, req); err != nil {
		_ = os.RemoveAll(jobDir)
		return preparedStandardJob{}, mapJobPrepareError(ctx, err)
	}
	initialState := "running"
	if queued {
		initialState = "queued"
	}
	record := map[string]any{
		"job_id":                    jobID,
		"task_id":                   jobID,
		"status":                    initialState,
		"state":                     initialState,
		"queued":                    queued,
		"code":                      nil,
		"created_at":                time.Now().UTC().Format(time.RFC3339),
		"finished_at":               nil,
		"evidence_dir":              nil,
		"run_path":                  nil,
		"worker_pid":                nil,
		"worker_start_ticks":        nil,
		"forced_termination_reason": nil,
	}
	return preparedStandardJob{jobID: jobID, jobDir: jobDir, record: record, effParams: effParams}, nil
}

func (m *JobManager) allocateJobDir(
	jobsRoot string, params map[string]any, reserved map[string]struct{},
) (string, string, *remote.RPCError) {
	var jobID string
	if rawID, exists := params["job_id"]; exists && rawID != nil {
		s, ok := rawID.(string)
		if !ok || s == "" {
			return "", "", &remote.RPCError{Code: "invalid_params", Message: "invalid or duplicate job_id"}
		}
		jobID = s
	} else {
		jobID = randomHexID()
	}
	if _, dup := reserved[jobID]; dup {
		return "", "", &remote.RPCError{Code: "invalid_params", Message: "invalid or duplicate job_id"}
	}
	if !validServiceID(jobID) {
		return "", "", &remote.RPCError{Code: "invalid_params", Message: "invalid job_id"}
	}
	exists, err := m.hasJob(jobID)
	if err != nil {
		return "", "", &remote.RPCError{Code: "operation_failed", Message: err.Error()}
	}
	if exists {
		return "", "", &remote.RPCError{Code: "invalid_params", Message: "invalid or duplicate job_id"}
	}
	jobDir := filepath.Join(jobsRoot, jobID)
	if err := os.Mkdir(jobDir, 0o700); err != nil {
		return "", "", &remote.RPCError{Code: "invalid_params", Message: "invalid or duplicate job_id"}
	}
	reserved[jobID] = struct{}{}
	return jobID, jobDir, nil
}

func buildJobCommandRequest(
	ctx context.Context, jobsRoot, jobID string, params map[string]any, services map[string]ServiceRecord,
) (preparedCommandRequest, map[string]any, *remote.RPCError) {
	action := strings.ToLower(strings.TrimSpace(stringField(params, "action")))
	if action == "" {
		action = "start"
	}
	if (action == "resume" || action == "rerun") && isTruthyJSONValue(params["from_run"]) {
		return buildResumeOrRerunRequest(ctx, jobsRoot, jobID, action, params, services)
	}
	epOverride, rpcErr := resolveJobEndpointOverride(services, params)
	if rpcErr != nil {
		return preparedCommandRequest{}, nil, rpcErr
	}
	outputRoot := filepath.Join(jobsRoot, jobID, "results")
	configPath := firstNonEmptyString(params["config"], params["config_path"])
	if configPath == "" {
		return preparedCommandRequest{}, nil, &remote.RPCError{Code: "invalid_params", Message: "job config path is required"}
	}
	loaded, err := config.LoadConfigWithBundle(configPath)
	if err != nil {
		return preparedCommandRequest{}, nil, mapJobPrepareError(ctx, err)
	}
	if rpcErr := applyJobEndpointAndOutput(loaded.Config, epOverride, outputRoot); rpcErr != nil {
		return preparedCommandRequest{}, nil, rpcErr
	}
	if err := config.ValidateRuntimeConfig(loaded.Config); err != nil {
		return preparedCommandRequest{}, nil, mapJobPrepareError(ctx, err)
	}
	frozenPlan := firstNonEmptyString(params["frozen_plan"])
	if frozenPlan != "" {
		if rpcErr := validateJobFrozenPlan(frozenPlan, epOverride); rpcErr != nil {
			return preparedCommandRequest{}, nil, rpcErr
		}
	}
	return preparedCommandRequest{
		Command:    "run",
		Loaded:     loaded,
		FrozenPlan: frozenPlan,
		OutputRoot: outputRoot,
	}, cloneMapShallow(params), nil
}

func buildResumeOrRerunRequest(
	ctx context.Context, jobsRoot, jobID, action string, params map[string]any, services map[string]ServiceRecord,
) (preparedCommandRequest, map[string]any, *remote.RPCError) {
	epOverride, rpcErr := resolveJobEndpointOverride(services, params)
	if rpcErr != nil {
		return preparedCommandRequest{}, nil, rpcErr
	}
	fromRun := fmt.Sprint(params["from_run"])
	bindingPath := firstNonEmptyString(params["service_binding_path"])
	effective := cloneMapShallow(params)
	if action == "rerun" {
		epOverride, bindingPath, rpcErr = resolveRerunEndpointAndBinding(
			ctx, filepath.Join(jobsRoot, jobID), fromRun, epOverride, bindingPath, services,
		)
		if rpcErr != nil {
			return preparedCommandRequest{}, nil, rpcErr
		}
		if bindingPath != "" {
			effective["service_binding_path"] = bindingPath
		}
	}
	cmdName := "run"
	if action == "resume" {
		cmdName = "resume"
	}
	req := preparedCommandRequest{
		Command:            cmdName,
		FromRun:            fromRun,
		ServiceBindingPath: bindingPath,
		OutputRoot:         filepath.Join(jobsRoot, jobID, "results"),
	}
	if epOverride != nil {
		req.EndpointURL = epOverride.URL
		req.ServerPID = epOverride.ServerPID
	}
	return req, effective, nil
}
