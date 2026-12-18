package remotenode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"inferyard/internal/evidence"
	rt "inferyard/internal/runtime"
	"inferyard/studio/internal/remote"
)

type candidateRunState struct {
	jobID            string
	jobDir           string
	opsDir           string
	resultsRoot      string
	cancelMarker     string
	svcMgr           *ServiceManager
	tempServiceID    string
	stopWatch        func()
	record           map[string]any
	recordMu         sync.Mutex
	seenRunDirs      map[string]struct{}
	completedRuns    []string
	rollingResources []map[string]any
}

func (m *JobManager) runCandidateJob(
	ctx context.Context, jobDir string, params, record map[string]any,
) {
	spec, rpcErr := validateCandidateRunParams(params)
	if rpcErr != nil {
		m.failCandidateRecord(record, errors.New(rpcErr.Message))
		return
	}
	svcMgr, ownSvcMgr := m.resolveServiceManager()
	if ownSvcMgr {
		defer svcMgr.Close()
	}
	st := &candidateRunState{
		jobID:        stringField(record, "job_id"),
		jobDir:       jobDir,
		opsDir:       filepath.Join(jobDir, "ops"),
		resultsRoot:  filepath.Join(jobDir, "results"),
		cancelMarker: filepath.Join(jobDir, cancelMarkerFileName),
		svcMgr:       svcMgr,
		stopWatch:    func() {},
		record:       record,
		seenRunDirs:  make(map[string]struct{}),
	}
	if err := os.MkdirAll(st.resultsRoot, 0o700); err != nil {
		m.failCandidateRecord(record, err)
		return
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

	err := m.executeCandidateJobBody(ctx, st, spec)
	if err == nil {
		return
	}
	st.cleanupEphemeral(false)
	if errors.Is(err, context.Canceled) || ctx.Err() != nil {
		m.setCandidateStage(st, "", map[string]any{
			"state":       "cancelled",
			"status":      "cancelled",
			"code":        130,
			"finished_at": time.Now().UTC().Format(time.RFC3339),
		})
		return
	}
	m.setCandidateStage(st, "", map[string]any{
		"state":       "failed",
		"status":      "failed",
		"code":        4,
		"finished_at": time.Now().UTC().Format(time.RFC3339),
		"error":       formatJobError(err),
	})
}

func (st *candidateRunState) cleanupEphemeral(succeeded bool) string {
	st.stopWatch()
	st.stopWatch = func() {}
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

func (m *JobManager) executeCandidateJobBody(
	ctx context.Context, st *candidateRunState, spec candidateRunSpec,
) error {
	st.recordMu.Lock()
	if stringField(st.record, "started_at") == "" {
		st.record["started_at"] = time.Now().UTC().Format(time.RFC3339)
	}
	st.recordMu.Unlock()
	m.setCandidateStage(st, "preparing", map[string]any{"queued": false})

	reusedEP, err := resolveReusedCandidateEndpoint(st.svcMgr, spec.ReuseServiceID)
	if err != nil {
		return err
	}
	targets, port, family, err := prepareCandidatesSync(ctx, spec, st.opsDir, st.resultsRoot, reusedEP)
	if err != nil {
		return err
	}
	st.recordMu.Lock()
	st.record["engine_family"] = family
	st.recordMu.Unlock()

	activeEP, err := m.ensureCandidateService(ctx, st, spec, targets[0].candidateTOML, port, reusedEP)
	if err != nil {
		return err
	}
	st.stopWatch = startExclusivityWatch(ctx, exclusivityWatchConfig{
		record:   st.record,
		recordMu: &st.recordMu,
		tunnels:  m.tunnels,
		endpoint: activeEP,
		publish: func() {
			st.recordMu.Lock()
			_ = m.saveJobRecord(st.jobID, st.record)
			snap := cloneMapShallow(st.record)
			st.recordMu.Unlock()
			m.emitJobEvent(remote.EventJobUpdated, snap)
		},
	})
	for _, target := range targets {
		finished, runErr := m.runCandidateBundle(ctx, st, target, activeEP)
		if runErr != nil {
			return runErr
		}
		if finished {
			return nil
		}
	}
	st.stopWatch()
	st.stopWatch = func() {}
	return m.finalizeCandidateReport(ctx, st)
}

func resolveReusedCandidateEndpoint(svcMgr *ServiceManager, reuseID string) (*jobServiceEndpoint, error) {
	if reuseID == "" {
		return nil, nil
	}
	ep, err := liveServiceEndpointByID(svcMgr, reuseID)
	if err != nil {
		return nil, err
	}
	if err := verifyJobServiceIdentity(ep); err != nil {
		return nil, err
	}
	return &ep, nil
}

func (m *JobManager) ensureCandidateService(
	ctx context.Context,
	st *candidateRunState,
	spec candidateRunSpec,
	firstCandidateTOML string,
	port int,
	reusedEP *jobServiceEndpoint,
) (jobServiceEndpoint, error) {
	if reusedEP != nil {
		return *reusedEP, nil
	}
	m.setCandidateStage(st, "starting_engine", nil)
	plan, err := buildTempServicePlan(ctx, firstCandidateTOML, "", "local_openai_v1")
	if err != nil {
		return jobServiceEndpoint{}, err
	}
	sid, ep, err := m.startTempService(ctx, st.svcMgr, tempServiceLaunchReq{
		plan:         plan,
		port:         port,
		modelName:    spec.ModelName,
		engineName:   spec.EngineName,
		cancelMarker: st.cancelMarker,
	})
	if err != nil {
		return jobServiceEndpoint{}, err
	}
	st.tempServiceID = sid
	return ep, nil
}

func (m *JobManager) runCandidateBundle(
	ctx context.Context, st *candidateRunState, target candidateBundleTarget, activeEP jobServiceEndpoint,
) (bool, error) {
	if ctx.Err() != nil || isPlainRegularFile(st.cancelMarker) {
		return false, context.Canceled
	}
	if err := verifyJobServiceIdentity(activeEP); err != nil {
		return false, err
	}
	m.setCandidateStage(st, "binding", map[string]any{
		"bundle":         target.bundleID,
		"candidate_path": target.candidateTOML,
	})
	boundDir := filepath.Join(st.opsDir, "bound", target.bundleID)
	boundTOML, backend, err := bindCandidateAndReadBackend(ctx, target.candidateTOML, activeEP, boundDir)
	if err != nil {
		return false, err
	}
	stageExtra := map[string]any{
		"state":       "running",
		"status":      "running",
		"config_path": boundTOML,
	}
	if backend != "" {
		stageExtra["backend"] = backend
	}
	m.setCandidateStage(st, "", stageExtra)

	emitter, stopTail := m.startCandidateLiveTailer(st)
	recToken, recNote := dirtyRecoveryFields(activeEP)
	res := rt.ExecuteSingleRun(ctx, rt.SingleRunOptions{
		ConfigPath:    boundTOML,
		OutputRoot:    st.resultsRoot,
		RecoveryToken: recToken,
		RecoveryNote:  recNote,
		LiveEvents:    emitter,
	})
	stopTail()
	return m.recordCandidateBundleResult(st, res), nil
}

func (m *JobManager) startCandidateLiveTailer(st *candidateRunState) (*evidence.LiveEventEmitter, func()) {
	var (
		queueMu      sync.Mutex
		runPathQ     string
		evQueue      []map[string]any
		memQueue     []map[string]any
		streamedEv   bool
		streamedMem  bool
		lastEventSeq int
		lastMemSeq   int
		tailer       *liveRunTailer
	)
	emitter := evidence.NewLiveEventEmitter(func(eventType string, payload map[string]any) {
		queueMu.Lock()
		defer queueMu.Unlock()
		switch eventType {
		case "run_created":
			if rp := stringField(payload, "run_path"); rp != "" {
				runPathQ = rp
			}
		case "trial_event":
			if row, ok := payload["row"].(map[string]any); ok {
				if seq, okSeq := jsonNumberInt(row["seq"]); okSeq && seq > 0 {
					if seq <= lastEventSeq {
						return
					}
					lastEventSeq = seq
					streamedEv = true
				}
				evQueue = append(evQueue, row)
			}
		case "memory_sample":
			if row, ok := payload["row"].(map[string]any); ok {
				if seq, okSeq := jsonNumberInt(row["seq"]); okSeq && seq > 0 {
					if seq <= lastMemSeq {
						return
					}
					lastMemSeq = seq
					streamedMem = true
				}
				memQueue = append(memQueue, row)
			}
		}
	})
	emitter.SetWorkerMode(true)

	flushOnce := func() {
		queueMu.Lock()
		rp := runPathQ
		evs := evQueue
		mems := memQueue
		evQueue = nil
		memQueue = nil
		hasLiveEv := streamedEv
		hasLiveMem := streamedMem
		queueMu.Unlock()

		if tailer == nil {
			found := rp
			if found == "" {
				found = discoverLatestRunDir(st.resultsRoot, st.seenRunDirs)
			}
			if found != "" {
				tailer = newLiveRunTailer(found)
				st.recordMu.Lock()
				st.record["run_id"] = filepath.Base(found)
				st.record["run_path"] = found
				st.recordMu.Unlock()
			}
		}
		if tailer == nil {
			return
		}
		var changed bool
		var prog map[string]any
		var pts []map[string]any
		if len(evs) > 0 || len(mems) > 0 {
			changed, prog, pts = tailer.applyLiveBatch(evs, mems)
		} else if !hasLiveEv && !hasLiveMem {
			changed, prog, pts = tailer.poll()
		}
		if !changed {
			return
		}
		st.recordMu.Lock()
		if len(pts) > 0 {
			st.rollingResources = appendRollingResources(st.rollingResources, pts)
		}
		st.record["progress"] = prog
		st.record["resources"] = st.rollingResources
		_ = m.saveJobRecord(st.jobID, st.record)
		st.recordMu.Unlock()
		m.emitJobEvent(remote.EventJobProgress, map[string]any{
			"job_id":    st.jobID,
			"task_id":   st.jobID,
			"run_id":    tailer.runID,
			"progress":  prog,
			"resources": pts,
		})
	}
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})
	go func() {
		defer close(doneCh)
		ticker := time.NewTicker(time.Duration(liveTailInterval))
		defer ticker.Stop()
		for {
			flushOnce()
			select {
			case <-stopCh:
				return
			case <-ticker.C:
			}
		}
	}()
	return emitter, func() {
		close(stopCh)
		<-doneCh
		flushOnce()
	}
}

func (m *JobManager) recordCandidateBundleResult(st *candidateRunState, res rt.RunResult) bool {
	st.recordMu.Lock()
	if res.EvidenceDir != nil && *res.EvidenceDir != "" {
		st.seenRunDirs[*res.EvidenceDir] = struct{}{}
		st.record["evidence_dir"] = *res.EvidenceDir
		st.record["run_path"] = *res.EvidenceDir
		if res.RunID != nil {
			st.record["run_id"] = *res.RunID
		}
	}
	st.record["result"] = formatRunResultMap("run", res)
	st.record["code"] = res.ExitCode
	st.recordMu.Unlock()

	if res.ExitCode != 0 {
		final := "failed"
		if res.ExitCode == 130 || isPlainRegularFile(st.cancelMarker) {
			final = "cancelled"
		}
		extra := map[string]any{
			"state":       final,
			"status":      final,
			"finished_at": time.Now().UTC().Format(time.RFC3339),
		}
		if final == "failed" {
			reason := "run_failed"
			if len(res.Limitations) > 0 && res.Limitations[0] != "" {
				reason = res.Limitations[0]
			}
			extra["error"] = map[string]any{
				"code":        reason,
				"message":     reason,
				"limitations": append([]string(nil), res.Limitations...),
			}
		}
		st.cleanupEphemeral(false)
		m.setCandidateStage(st, "", extra)
		return true
	}
	if res.EvidenceDir != nil && *res.EvidenceDir != "" {
		st.completedRuns = append(st.completedRuns, *res.EvidenceDir)
	}
	return false
}

func (m *JobManager) finalizeCandidateReport(ctx context.Context, st *candidateRunState) error {
	reportID := "report-" + st.jobID
	reportDir := filepath.Join(m.stateDir, "reports", reportID)
	if err := os.MkdirAll(filepath.Dir(reportDir), 0o700); err != nil {
		return err
	}
	exported, rpcErr := exportReportDirect(ctx, reportExportRequest{
		stateDir: m.stateDir,
		runPaths: st.completedRuns,
		out:      reportDir,
	})
	if rpcErr != nil {
		return errors.New(rpcErr.Message)
	}
	st.recordMu.Lock()
	exclusivity := stringField(st.record, "exclusivity")
	st.recordMu.Unlock()
	prov := map[string]any{
		"verified_from_raw": exported["verified_from_raw"] == true,
		"verification":      firstNonEmptyString(exported["verification"], "raw_evidence"),
		"run_paths":         append([]string(nil), st.completedRuns...),
		"exclusivity":       exclusivity,
	}
	if err := writeAtomicPrivateJSON(filepath.Join(reportDir, "provenance.json"), prov); err != nil {
		return err
	}
	st.cleanupEphemeral(true)
	m.setCandidateStage(st, "", map[string]any{
		"state":            "done",
		"status":           "done",
		"code":             0,
		"finished_at":      time.Now().UTC().Format(time.RFC3339),
		"run_paths":        append([]string(nil), st.completedRuns...),
		"remote_report_id": reportID,
	})
	return nil
}

func (m *JobManager) setCandidateStage(st *candidateRunState, stage string, extra map[string]any) {
	st.recordMu.Lock()
	st.record["preparation_stage"] = stage
	for k, v := range extra {
		st.record[k] = v
	}
	_ = m.saveJobRecord(st.jobID, st.record)
	snap := cloneMapShallow(st.record)
	st.recordMu.Unlock()
	m.emitJobEvent(remote.EventJobUpdated, snap)
}

func (m *JobManager) failCandidateRecord(record map[string]any, err error) {
	jobID := stringField(record, "job_id")
	record["preparation_stage"] = ""
	record["state"] = "failed"
	record["status"] = "failed"
	record["code"] = 4
	record["finished_at"] = time.Now().UTC().Format(time.RFC3339)
	record["error"] = formatJobError(err)
	_ = m.saveJobRecord(jobID, record)
	m.emitJobEvent(remote.EventJobUpdated, record)
}
