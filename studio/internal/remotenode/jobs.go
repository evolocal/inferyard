package remotenode

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"inferyard/internal/analysis"
	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	embeddeddata "inferyard/internal/embedded/data"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	rt "inferyard/internal/runtime"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/remote"
)

const (
	jobsDirName             = "jobs"
	defaultJobDrainTimeout  = 30 * time.Second
	maxDrainTimeoutSeconds  = int64(math.MaxInt64 / time.Second)
	forceCancelCleanupLimit = 5 * time.Second
	exclusivityExclusive    = "exclusive"
	exclusivityExternal     = "external"
	exclusivityUnknown      = "unknown"
	exclusivityPollInterval = 3 * time.Second
	dirtyRecoveryNote       = "node_replaced_service_process"
	rerunServiceBindingFile = "service-binding.json"
)

type preparedJobItem struct {
	jobID          string
	record, params map[string]any
	req            *preparedCommandRequest
}

type activeJobEntry struct {
	jobID              string
	params             map[string]any
	req                *preparedCommandRequest
	done               chan struct{}
	mu                 sync.Mutex
	started, cancelled bool
	cancel             context.CancelFunc
}

type jobServiceEndpoint struct {
	URL, ServedModel  string
	ServerPID         *int
	ProcessStartTicks *int64
}

type preparedCommandRequest struct {
	Command, ConfigPath, FromRun, EndpointURL, ServiceBindingPath, OutputRoot string
	Loaded                                                                    *config.LoadedConfig
	ServerPID                                                                 *int
}

type JobManager struct {
	stateDir        string
	dbRef           *agentDBRef
	services        *ServiceManager
	tunnels         *tunnelTracker
	onEvent         func(remote.ControlV2Frame)
	execStandardFn  func(ctx context.Context, req preparedCommandRequest, emitter *evidence.LiveEventEmitter) rt.RunResult
	assetOpMu       *sync.RWMutex
	prepareMu, mu   sync.Mutex
	closed, running bool
	queue           []*activeJobEntry
	active          map[string]*activeJobEntry
	loopDone        chan struct{}
}

func (a *Agent) hasActiveJobs() bool { return a.jobs.HasActive() }

func (a *Agent) reconcileJobsOnTakeover() {
	if a.jobs != nil {
		a.jobs.mu.Lock()
		busy := a.jobs.running || len(a.jobs.queue) > 0
		a.jobs.mu.Unlock()
		if busy {
			a.jobsReconciled.Store(true)
			return
		}
	}
	if a.jobsReconciled.CompareAndSwap(false, true) && agentDBFileExists(a.creds.StateDir) {
		now := time.Now().UTC().Format(time.RFC3339)
		_ = withAgentDBCtx(a.dbRef, a.creds.StateDir, false, func(ctx context.Context, db *agentDB) error {
			if db != nil {
				_, _ = db.ReconcileActiveRemoteJobs(ctx, now)
			}
			return nil
		})
	}
}

func (m *JobManager) HasActive() bool {
	if m == nil {
		return false
	}
	m.mu.Lock()
	hasInMem := len(m.active) > 0
	m.mu.Unlock()
	return hasInMem || hasActiveJobsInDB(m.dbRef, m.stateDir)
}

func (m *JobManager) Close() {
	m.mu.Lock()
	m.closed = true
	loopDone, queued := m.loopDone, slices.Clone(m.queue)
	m.queue = nil
	for _, q := range queued {
		m.finishEntryLocked(q)
	}
	running := slices.Collect(maps.Values(m.active))
	m.mu.Unlock()
	for _, q := range queued {
		q.mu.Lock()
		q.cancelled = true
		q.mu.Unlock()
		m.ensureTerminalJobState(q.jobID, true, "")
	}
	for _, e := range running {
		e.mu.Lock()
		e.cancelled = true
		cancelFn := e.cancel
		e.mu.Unlock()
		if cancelFn != nil {
			cancelFn()
		}
	}
	if loopDone != nil {
		<-loopDone
	}
}

func (m *JobManager) List() []map[string]any {
	var rows []remoteJobRow
	_ = withAgentDBCtx(m.dbRef, m.stateDir, false, func(ctx context.Context, db *agentDB) error {
		if db != nil {
			rows, _ = db.queryJobs(ctx, `ORDER BY job_id ASC`)
		}
		return nil
	})
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		if rec := decodeNormalizedJobJSON([]byte(r.JobJSON)); rec != nil {
			out = append(out, rec)
		}
	}
	slices.SortFunc(out, func(a, b map[string]any) int {
		return strings.Compare(stringField(a, "job_id"), stringField(b, "job_id"))
	})
	return out
}

func (m *JobManager) Progress(jobID string) (map[string]any, *remote.RPCError) {
	row, ok := m.getJobRow(jobID)
	rec := decodeNormalizedJobJSON([]byte(row.JobJSON))
	if !ok || rec == nil {
		return nil, rpcErrInvalid("unknown job_id")
	}
	rec["cancel_requested"] = row.CancelRequested
	return rec, nil
}

func (m *JobManager) SpeedResult(jobID string) (map[string]any, *remote.RPCError) {
	row, ok := m.getJobRow(jobID)
	if !ok {
		return nil, rpcErrInvalid("unknown job_id")
	}
	if strings.TrimSpace(row.ContextSpeedResultJSON) == "" {
		return nil, rpcErrInvalid("context_speed_result_not_ready")
	}
	dec := json.NewDecoder(bytes.NewReader([]byte(row.ContextSpeedResultJSON)))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil, rpcErrFailed("failed to read context_speed_result")
	}
	return doc, nil
}

func (m *JobManager) Start(ctx context.Context, params map[string]any) (any, *remote.RPCError) {
	if m.assetOpMu != nil {
		m.assetOpMu.RLock()
		defer m.assetOpMu.RUnlock()
	}
	m.prepareMu.Lock()
	defer m.prepareMu.Unlock()
	m.mu.Lock()
	closed := m.closed
	m.mu.Unlock()
	if closed {
		return nil, rpcErrFailed("job manager is closed")
	}
	batch, items, rpcErr := m.prepareJobs(ctx, params)
	if rpcErr != nil {
		return nil, rpcErr
	}
	records := make([]map[string]any, len(items))
	for i, item := range items {
		entry := &activeJobEntry{jobID: item.jobID, params: cloneMapShallow(item.params), req: item.req, done: make(chan struct{})}
		m.mu.Lock()
		if m.closed {
			close(entry.done)
		} else {
			m.active[item.jobID], m.queue = entry, append(m.queue, entry)
			if !m.running {
				m.running, m.loopDone = true, make(chan struct{})
				go m.runQueueLoop(m.loopDone)
			}
		}
		m.mu.Unlock()
		m.emitJobEvent(remote.EventJobUpdated, item.record)
		records[i] = item.record
	}
	if batch {
		return map[string]any{"jobs": records}, nil
	}
	return records[0], nil
}

func (m *JobManager) Cancel(params map[string]any) (map[string]any, *remote.RPCError) {
	jobID := strings.TrimSpace(stringField(params, "job_id"))
	if jobID == "" {
		return nil, rpcErrInvalid("job_id is required")
	}
	if m.readNormalizedJob(jobID) == nil {
		return nil, rpcErrInvalid("unknown job_id")
	}
	force, _ := params["force"].(bool)
	drainTimeout := defaultJobDrainTimeout
	if f, ok := jsonNumberFloat(params["drain_timeout_seconds"]); ok && !math.IsNaN(f) && f >= 0 {
		drainTimeout = time.Duration(min(f, float64(maxDrainTimeoutSeconds)) * float64(time.Second))
	}
	_ = withAgentDBCtx(m.dbRef, m.stateDir, true, func(ctx context.Context, db *agentDB) error {
		return db.execWrite(ctx, `UPDATE remote_jobs SET cancel_requested = 1, updated_at = ? WHERE job_id = ?;`, agentDBNowUTC(), jobID)
	})
	m.mu.Lock()
	entry := m.active[jobID]
	m.mu.Unlock()
	timedOut := false
	if entry != nil {
		entry.mu.Lock()
		entry.cancelled = true
		started, cancelFn := entry.started, entry.cancel
		entry.mu.Unlock()
		if !started {
			m.mu.Lock()
			if e := m.active[jobID]; e != nil {
				m.finishEntryLocked(e)
			}
			m.queue = slices.DeleteFunc(m.queue, func(it *activeJobEntry) bool { return it.jobID == jobID })
			m.mu.Unlock()
		} else {
			if cancelFn != nil {
				cancelFn()
			}
			wait := drainTimeout
			if force {
				wait = min(wait, forceCancelCleanupLimit)
			}
			select {
			case <-entry.done:
			case <-time.After(wait):
				timedOut = true
				select {
				case <-entry.done:
				case <-time.After(forceCancelCleanupLimit):
				}
			}
		}
	}
	cur, _ := m.Progress(jobID)
	if cur == nil {
		cur = map[string]any{"job_id": jobID, "task_id": jobID}
	}
	if !isActiveJobState(normalizedJobState(cur)) {
		return cur, nil
	}
	if force {
		cur["forced_termination_reason"] = "forced_cancel"
	} else if timedOut {
		cur["forced_termination_reason"] = "cooperative_drain_timeout"
	}
	cur["state"], cur["status"], cur["code"], cur["cancel_requested"] = "cancelled", "cancelled", 130, true
	cur["finished_at"] = cmp.Or(stringField(cur, "finished_at"), time.Now().UTC().Format(time.RFC3339))
	cur["cancel_completed_at"] = float64(time.Now().UnixNano()) / 1e9
	persisted := m.persistJobRecord(jobID, cur)
	m.emitJobEvent(remote.EventJobUpdated, persisted)
	return persisted, nil
}

// --- DB helpers & FIFO worker ---

func (m *JobManager) getJobRow(jobID string) (remoteJobRow, bool) {
	if !validServiceID(jobID) {
		return remoteJobRow{}, false
	}
	var rows []remoteJobRow
	_ = withAgentDBCtx(m.dbRef, m.stateDir, false, func(ctx context.Context, db *agentDB) error {
		if db != nil {
			rows, _ = db.queryJobs(ctx, `WHERE job_id = ?`, jobID)
		}
		return nil
	})
	if len(rows) == 0 {
		return remoteJobRow{}, false
	}
	return rows[0], true
}

func (m *JobManager) isJobCancelRequested(jobID string) bool {
	m.mu.Lock()
	entry := m.active[jobID]
	m.mu.Unlock()
	if entry != nil {
		entry.mu.Lock()
		c := entry.cancelled
		entry.mu.Unlock()
		if c {
			return true
		}
	}
	row, ok := m.getJobRow(jobID)
	return ok && row.CancelRequested
}

func decodeNormalizedJobJSON(raw []byte) map[string]any {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if dec.Decode(&doc) != nil || doc == nil || stringField(doc, "job_id") == "" {
		return nil
	}
	doc["task_id"] = cmp.Or(stringField(doc, "task_id"), stringField(doc, "job_id"))
	st := normalizedJobState(doc)
	doc["state"], doc["status"] = st, st
	if errStr, ok := doc["error"].(string); ok {
		doc["error"] = map[string]any{"code": "job_failed", "message": errStr, "limitations": []string{}}
	}
	return doc
}

func (m *JobManager) readNormalizedJob(jobID string) map[string]any {
	if row, ok := m.getJobRow(jobID); ok {
		return decodeNormalizedJobJSON([]byte(row.JobJSON))
	}
	return nil
}

func (m *JobManager) saveJobRecord(jobID string, rec map[string]any) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	cancelReq, _ := rec["cancel_requested"].(bool)
	return withAgentDBCtx(m.dbRef, m.stateDir, true, func(ctx context.Context, db *agentDB) error {
		return db.UpsertRemoteJobsBatch(ctx, []remoteJobRow{{JobID: jobID, State: normalizedJobState(rec), CancelRequested: cancelReq, JobJSON: string(raw)}})
	})
}

func (m *JobManager) persistJobRecord(jobID string, rec map[string]any) map[string]any {
	_ = m.saveJobRecord(jobID, rec)
	if fresh, err := m.Progress(jobID); err == nil {
		return fresh
	}
	return cloneMapShallow(rec)
}

func (m *JobManager) emitJobEvent(eventName string, payload map[string]any) {
	if m.onEvent != nil {
		if raw, err := json.Marshal(payload); err == nil {
			m.onEvent(remote.ControlV2Frame{Type: remote.ControlV2FrameEvent, Event: eventName, Data: raw})
		}
	}
}

func normalizedJobState(doc map[string]any) string {
	switch raw := firstNonEmptyString(doc["state"], doc["status"]); raw {
	case "", "error", "blocked", "interrupted":
		return "failed"
	case "finished":
		return "done"
	default:
		return raw
	}
}

func isActiveJobState(state string) bool {
	return state == "running" || state == "starting" || state == "queued"
}

func (m *JobManager) finishEntryLocked(entry *activeJobEntry) {
	delete(m.active, entry.jobID)
	select {
	case <-entry.done:
	default:
		close(entry.done)
	}
}

func (m *JobManager) runQueueLoop(doneCh chan struct{}) {
	defer close(doneCh)
	for {
		m.mu.Lock()
		var entry *activeJobEntry
		for len(m.queue) > 0 {
			cand := m.queue[0]
			m.queue = m.queue[1:]
			if m.closed {
				m.finishEntryLocked(cand)
				continue
			}
			cand.mu.Lock()
			cancelled := cand.cancelled
			cand.started = !cancelled
			cand.mu.Unlock()
			if cancelled {
				m.finishEntryLocked(cand)
				continue
			}
			entry = cand
			break
		}
		if entry == nil {
			m.running = false
			m.mu.Unlock()
			return
		}
		m.mu.Unlock()
		m.executeSingleJob(entry)
	}
}

func (m *JobManager) executeSingleJob(entry *activeJobEntry) {
	defer func() { m.mu.Lock(); m.finishEntryLocked(entry); m.mu.Unlock() }()
	jobCtx, cancel := context.WithCancel(context.Background())
	entry.mu.Lock()
	entry.cancel = cancel
	alreadyCancelled := entry.cancelled
	entry.mu.Unlock()
	defer cancel()
	if alreadyCancelled || m.isJobCancelRequested(entry.jobID) {
		m.ensureTerminalJobState(entry.jobID, true, "job cancelled before start")
		return
	}
	jobDir := filepath.Join(m.stateDir, jobsDirName, entry.jobID)
	rec := m.readNormalizedJob(entry.jobID)
	if rec == nil {
		rec = map[string]any{"job_id": entry.jobID, "task_id": entry.jobID}
	}
	switch strings.ToLower(strings.TrimSpace(stringField(entry.params, "action"))) {
	case "candidate_run":
		m.runCandidateJob(jobCtx, jobDir, entry.params, rec)
	case "context_speed":
		m.runContextSpeedJob(jobCtx, jobDir, entry.params, rec)
	default:
		m.runStandardJob(jobCtx, entry, rec)
	}
	m.ensureTerminalJobState(entry.jobID, jobCtx.Err() != nil, "")
}

func (m *JobManager) ensureTerminalJobState(jobID string, cancelled bool, errMsg string) {
	rec := m.readNormalizedJob(jobID)
	if rec == nil || !isActiveJobState(normalizedJobState(rec)) {
		return
	}
	if cancelled {
		rec["state"], rec["status"], rec["code"] = "cancelled", "cancelled", 130
	} else {
		rec["state"], rec["status"], rec["code"] = "failed", "failed", 4
		rec["error"] = map[string]any{"code": "job_failed", "message": cmp.Or(strings.TrimSpace(errMsg), "job worker exited unexpectedly"), "limitations": []string{}}
	}
	rec["finished_at"] = time.Now().UTC().Format(time.RFC3339)
	_ = m.saveJobRecord(jobID, rec)
	m.emitJobEvent(remote.EventJobUpdated, rec)
}

// --- Job preparation, standard runs & rerun bindings ---

func (m *JobManager) prepareJobs(ctx context.Context, params map[string]any) (bool, []preparedJobItem, *remote.RPCError) {
	if ctx != nil && ctx.Err() != nil {
		return false, nil, cancelledRPCError()
	}
	if params == nil {
		return false, nil, rpcErrInvalid("params must be an object")
	}
	jobsRoot := filepath.Join(m.stateDir, jobsDirName)
	if err := os.MkdirAll(jobsRoot, 0o700); err != nil {
		return false, nil, rpcErrFailed(err.Error())
	}
	action := cmp.Or(strings.ToLower(strings.TrimSpace(stringField(params, "action"))), "start")
	m.mu.Lock()
	queued := m.running || len(m.queue) > 0
	m.mu.Unlock()
	if action == "candidate_run" || action == "context_speed" {
		var recFn func(string, string) map[string]any
		if action == "candidate_run" {
			spec, rpcErr := validateCandidateRunParams(params)
			if rpcErr != nil {
				return false, nil, rpcErr
			}
			recFn = func(id, _ string) map[string]any {
				b := slices.Clone(spec.Bundles)
				return buildInitialJobRecord(id, "run", queued, map[string]any{
					"bundle": b[0], "bundles": b, "model_name": spec.ModelName, "engine_name": spec.EngineName,
					"engine_family": spec.EngineFamily, "backend": spec.Backend, "reasoning_mode": spec.ReasoningMode,
					"exclusivity": spec.InitialExclusivity, "run_id": nil, "remote_report_id": nil,
				})
			}
		} else {
			spec, rpcErr := validateContextSpeedParams(params)
			if rpcErr != nil {
				return false, nil, rpcErr
			}
			recFn = func(id, dir string) map[string]any {
				return buildInitialJobRecord(id, "context_speed", queued, map[string]any{
					"context_speed": map[string]any{
						"display_model": spec.ModelName, "display_engine": spec.EngineName, "completed": 0,
						"model": spec.ModelPath, "engine": spec.EnginePath, "context": spec.ContextSize,
						"stage": "preparing", "operations": filepath.Join(dir, "ops"),
					},
				})
			}
		}
		jobID, jobDir, rpcErr := m.allocateJobDir(jobsRoot, params, map[string]struct{}{})
		if rpcErr != nil {
			return false, nil, rpcErr
		}
		rec := recFn(jobID, jobDir)
		if err := m.saveJobRecord(jobID, rec); err != nil {
			_ = os.RemoveAll(jobDir)
			return false, nil, rpcErrFailed(err.Error())
		}
		return false, []preparedJobItem{{jobID: jobID, record: rec, params: cloneMapShallow(params)}}, nil
	}
	services := map[string]ServiceRecord{}
	for _, rec := range (NewReceiptStore(ReceiptStoreOptions{StateDir: m.stateDir, DBRef: m.dbRef})).ListServices() {
		if rec.ServiceID != "" {
			services[rec.ServiceID] = rec
		}
	}
	batch, listKey, itemKey, elemList := false, "", "", []string(nil)
	if (action == "resume" || action == "rerun") && params["remote_run_paths"] != nil {
		if items, ok := extractStringSlice(params["remote_run_paths"]); ok {
			batch, listKey, itemKey, elemList = true, "remote_run_paths", "from_run", items
		}
	} else if params["config_paths"] != nil {
		if items, ok := extractStringSlice(params["config_paths"]); ok {
			batch, listKey, itemKey, elemList = true, "config_paths", "config_path", items
		}
	}
	if batch && len(elemList) == 0 {
		return false, nil, rpcErrInvalid(listKey + " must not be empty")
	}
	paramItems := []map[string]any{params}
	if batch {
		paramItems = make([]map[string]any, len(elemList))
		for i, elem := range elemList {
			ep := cloneMapShallow(params)
			delete(ep, listKey)
			delete(ep, "job_id")
			ep[itemKey] = elem
			paramItems[i] = ep
		}
	}
	prepared, dirs, reserved, rows := make([]preparedJobItem, 0, len(paramItems)), make([]string, 0, len(paramItems)), map[string]struct{}{}, make([]remoteJobRow, 0, len(paramItems))
	cleanup := func() {
		for _, d := range dirs {
			_ = os.RemoveAll(d)
		}
	}
	for i, ep := range paramItems {
		jobID, jobDir, rpcErr := m.allocateJobDir(jobsRoot, ep, reserved)
		if rpcErr != nil {
			cleanup()
			return false, nil, rpcErr
		}
		dirs = append(dirs, jobDir)
		req, effParams, rpcErr := buildJobCommandRequest(ctx, jobsRoot, jobID, ep, services)
		if rpcErr != nil {
			cleanup()
			return false, nil, rpcErr
		}
		q, st := queued || i > 0, "running"
		if q {
			st = "queued"
		}
		rec := map[string]any{
			"job_id": jobID, "task_id": jobID, "status": st, "state": st, "queued": q,
			"code": nil, "created_at": time.Now().UTC().Format(time.RFC3339), "finished_at": nil,
			"evidence_dir": nil, "run_path": nil, "worker_pid": nil, "worker_start_ticks": nil, "forced_termination_reason": nil,
		}
		raw, err := json.Marshal(rec)
		if err != nil {
			cleanup()
			return false, nil, rpcErrFailed(err.Error())
		}
		prepared = append(prepared, preparedJobItem{jobID: jobID, record: rec, params: effParams, req: &req})
		rows = append(rows, remoteJobRow{JobID: jobID, State: st, JobJSON: string(raw)})
	}
	if err := withAgentDBCtx(m.dbRef, m.stateDir, true, func(dbCtx context.Context, db *agentDB) error {
		return db.UpsertRemoteJobsBatch(dbCtx, rows)
	}); err != nil {
		cleanup()
		return false, nil, rpcErrFailed(err.Error())
	}
	return batch, prepared, nil
}

func (m *JobManager) allocateJobDir(jobsRoot string, params map[string]any, reserved map[string]struct{}) (string, string, *remote.RPCError) {
	jobID := randomHexID()
	if rawID := params["job_id"]; rawID != nil {
		if s, ok := rawID.(string); !ok || s == "" {
			return "", "", rpcErrInvalid("invalid or duplicate job_id")
		} else {
			jobID = s
		}
	}
	if _, dup := reserved[jobID]; dup {
		return "", "", rpcErrInvalid("invalid or duplicate job_id")
	}
	if !validServiceID(jobID) {
		return "", "", rpcErrInvalid("invalid job_id")
	}
	var exists bool
	if err := withAgentDBCtx(m.dbRef, m.stateDir, false, func(ctx context.Context, db *agentDB) error {
		if db == nil {
			return nil
		}
		var qErr error
		exists, qErr = db.queryExists(ctx, `SELECT 1 FROM remote_jobs WHERE job_id = ? LIMIT 1;`, jobID)
		return qErr
	}); err != nil {
		return "", "", rpcErrFailed(err.Error())
	}
	jobDir := filepath.Join(jobsRoot, jobID)
	if exists || os.Mkdir(jobDir, 0o700) != nil {
		return "", "", rpcErrInvalid("invalid or duplicate job_id")
	}
	reserved[jobID] = struct{}{}
	return jobID, jobDir, nil
}

func buildJobCommandRequest(ctx context.Context, jobsRoot, jobID string, params map[string]any, services map[string]ServiceRecord) (preparedCommandRequest, map[string]any, *remote.RPCError) {
	action := cmp.Or(strings.ToLower(strings.TrimSpace(stringField(params, "action"))), "start")
	epOverride, rpcErr := resolveJobEndpointOverride(services, params)
	if rpcErr != nil {
		return preparedCommandRequest{}, nil, rpcErr
	}
	outputRoot := filepath.Join(jobsRoot, jobID, "results")
	if (action == "resume" || action == "rerun") && stringField(params, "from_run") != "" {
		fromRun, bindingPath, effective := stringField(params, "from_run"), stringField(params, "service_binding_path"), cloneMapShallow(params)
		if action == "rerun" {
			if epOverride == nil || epOverride.ServerPID == nil {
				for _, sid := range slices.Sorted(maps.Keys(services)) {
					if services[sid].Status == "running" {
						ep := serviceRecordToEndpoint(services[sid])
						epOverride = &ep
						break
					}
				}
				if epOverride == nil || epOverride.ServerPID == nil {
					return preparedCommandRequest{}, nil, rpcErrInvalid("running service is required for remote rerun")
				}
			}
			if bindingPath == "" {
				var err error
				if bindingPath, err = prepareRerunBinding(ctx, filepath.Join(jobsRoot, jobID), fromRun, *epOverride); err != nil {
					return preparedCommandRequest{}, nil, mapJobPrepareError(ctx, err)
				}
			}
			if bindingPath != "" {
				effective["service_binding_path"] = bindingPath
			}
		}
		cmdName := "run"
		if action == "resume" {
			cmdName = "resume"
		}
		req := preparedCommandRequest{Command: cmdName, FromRun: fromRun, ServiceBindingPath: bindingPath, OutputRoot: outputRoot}
		if epOverride != nil {
			req.EndpointURL, req.ServerPID = epOverride.URL, epOverride.ServerPID
		}
		return req, effective, nil
	}
	configPath := firstNonEmptyString(params["config"], params["config_path"])
	if configPath == "" {
		return preparedCommandRequest{}, nil, rpcErrInvalid("job config path is required")
	}
	loaded, err := config.LoadConfigWithBundle(configPath)
	if err != nil {
		return preparedCommandRequest{}, nil, mapJobPrepareError(ctx, err)
	}
	if rawEP, ok := loaded.Config["endpoint"].(map[string]any); ok {
		if epOverride != nil {
			rawEP["url"] = epOverride.URL
			if epOverride.ServerPID != nil {
				rawEP["server_pid"] = int64(*epOverride.ServerPID)
			}
			if epOverride.ProcessStartTicks != nil {
				rawEP["process_start_ticks"] = *epOverride.ProcessStartTicks
			}
		} else if u, err := url.Parse(stringField(rawEP, "url")); err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" {
			return preparedCommandRequest{}, nil, rpcErrInvalid("remote jobs require a loopback endpoint")
		}
	}
	outMap, _ := loaded.Config["output"].(map[string]any)
	if outMap == nil {
		outMap = map[string]any{}
		loaded.Config["output"] = outMap
	}
	outMap["root"] = outputRoot
	if err := config.ValidateRuntimeConfig(loaded.Config); err != nil {
		return preparedCommandRequest{}, nil, mapJobPrepareError(ctx, err)
	}
	return preparedCommandRequest{Command: "run", Loaded: loaded, OutputRoot: outputRoot}, cloneMapShallow(params), nil
}

func serviceRecordToEndpoint(rec ServiceRecord) jobServiceEndpoint {
	pid, ticks := int(rec.PID), rec.StartTicks
	return jobServiceEndpoint{URL: fmt.Sprintf("http://127.0.0.1:%d", rec.Port), ServerPID: &pid, ProcessStartTicks: &ticks, ServedModel: rec.ServedModel}
}

func resolveJobEndpointOverride(services map[string]ServiceRecord, params map[string]any) (*jobServiceEndpoint, *remote.RPCError) {
	if sid := stringField(params, "service_id"); sid != "" {
		rec, ok := services[sid]
		if !ok {
			return nil, rpcErrInvalid("unknown service_id")
		}
		if rec.Status != "running" {
			return nil, rpcErrInvalid("service_not_running")
		}
		ep := serviceRecordToEndpoint(rec)
		return &ep, nil
	}
	if rawURL := params["endpoint_url"]; rawURL != nil {
		urlStr := fmt.Sprint(rawURL)
		if u, err := url.Parse(urlStr); err != nil || u.Scheme != "http" || u.Hostname() != "127.0.0.1" {
			return nil, rpcErrInvalid("remote jobs require a loopback endpoint")
		}
		return &jobServiceEndpoint{URL: urlStr, ServerPID: extractOptionalInt(params["server_pid"])}, nil
	}
	return nil, nil
}

func mapJobPrepareError(ctx context.Context, err error) *remote.RPCError {
	if _, isBun := errors.AsType[*bundles.ContractError](err); isBun {
		return rpcErrInvalid(sanitizeOrFallback(err.Error(), "invalid RPC parameters"))
	}
	return mapServicePlanError(ctx, err, "operation_failed")
}

func (m *JobManager) runStandardJob(ctx context.Context, entry *activeJobEntry, record map[string]any) {
	jobID, req := stringField(record, "job_id"), entry.req
	if wasQueued, _ := record["queued"].(bool); wasQueued || normalizedJobState(record) == "queued" {
		record["queued"], record["state"], record["status"] = false, "running", "running"
		snap := m.persistJobRecord(jobID, record)
		clear(record)
		maps.Copy(record, snap)
		if !isActiveJobState(normalizedJobState(snap)) {
			return
		}
		m.emitJobEvent(remote.EventJobUpdated, snap)
	}
	var recordMu sync.Mutex
	var rollingResources []map[string]any
	emitter, stopLive := m.startJobLiveTracker(jobID, record, &recordMu, &rollingResources)
	var res rt.RunResult
	switch {
	case m.execStandardFn != nil:
		res = m.execStandardFn(ctx, *req, emitter)
	case req.Command == "resume":
		res = rt.ExecuteBatchRun(ctx, rt.BatchRunOptions{ResumeFrom: req.FromRun, EndpointURL: req.EndpointURL, ServerPID: req.ServerPID, ServiceBinding: req.ServiceBindingPath, LiveEvents: emitter})
	case req.FromRun != "":
		res = rt.ExecuteSingleRun(ctx, rt.SingleRunOptions{RerunFrom: req.FromRun, OutputRoot: req.OutputRoot, EndpointURL: req.EndpointURL, ServerPID: req.ServerPID, ServiceBinding: req.ServiceBindingPath, LiveEvents: emitter})
	default:
		cfgPath := req.ConfigPath
		if cfgPath == "" && req.Loaded != nil {
			cfgPath = req.Loaded.Source
		}
		res = rt.ExecuteSingleRun(ctx, rt.SingleRunOptions{ConfigPath: cfgPath, Loaded: req.Loaded, OutputRoot: req.OutputRoot, LiveEvents: emitter})
	}
	stopLive()
	finalState, finalCode := "failed", res.ExitCode
	if res.ExitCode == 130 || ctx.Err() != nil || m.isJobCancelRequested(jobID) {
		finalState, finalCode = "cancelled", 130
	} else if res.ExitCode == 0 {
		finalState = "done"
	}
	recordMu.Lock()
	record["state"], record["status"], record["code"], record["finished_at"] = finalState, finalState, finalCode, time.Now().UTC().Format(time.RFC3339)
	if res.EvidenceDir != nil && *res.EvidenceDir != "" {
		record["evidence_dir"], record["run_path"] = *res.EvidenceDir, *res.EvidenceDir
	}
	if res.RunID != nil && *res.RunID != "" {
		record["run_id"] = *res.RunID
	}
	record["result"] = formatRunResultMap(req.Command, res)
	snap := m.persistJobRecord(jobID, record)
	if !isActiveJobState(normalizedJobState(snap)) {
		clear(record)
		maps.Copy(record, snap)
	}
	recordMu.Unlock()
	m.emitJobEvent(remote.EventJobUpdated, snap)
}

func formatRunResultMap(command string, res rt.RunResult) map[string]any {
	lims := res.Limitations
	if lims == nil {
		lims = []string{}
	}
	var runID, evDir any
	if res.RunID != nil {
		runID = *res.RunID
	}
	if res.EvidenceDir != nil {
		evDir = *res.EvidenceDir
	}
	return map[string]any{"command": command, "status": res.Status, "completeness": res.Completeness, "run_id": runID, "evidence_dir": evDir, "limitations": lims, "details": res.Details}
}

func prepareRerunBinding(ctx context.Context, jobDir, fromRun string, ep jobServiceEndpoint) (string, error) {
	if !isExistingDir(fromRun) || ep.URL == "" || ep.ServerPID == nil {
		return "", nil
	}
	ev, err := evidence.LoadTrialEvidence(fromRun, evidence.LoadOptions{Projection: true})
	if err != nil {
		return "", nil
	}
	rawCfg, err := ev.Input("config")
	if err != nil || rawCfg == nil || !config.IsLocalConfig(rawCfg) {
		return "", nil
	}
	rawBundle, err := ev.Input("bundle")
	if err != nil || rawBundle == nil {
		return "", nil
	}
	cfg := cloneMapShallow(rawCfg)
	epMap, _ := cfg["endpoint"].(map[string]any)
	engMap, _ := cfg["engine"].(map[string]any)
	if epMap == nil || engMap == nil {
		return "", errors.New("invalid rerun source config")
	}
	epMap, engMap = cloneMapShallow(epMap), cloneMapShallow(engMap)
	cfg["endpoint"], cfg["engine"] = epMap, engMap
	oldURL, err1 := url.Parse(stringField(epMap, "url"))
	newURL, err2 := url.Parse(ep.URL)
	if err := cmp.Or(err1, err2); err != nil {
		return "", err
	}
	if args, ok := extractStringSlice(engMap["startup_args"]); ok {
		res := slices.Clone(args)
		for i, arg := range args {
			opt, inline, hasEq := strings.Cut(arg, "=")
			rep := ""
			if opt == "--host" && ((hasEq && inline == oldURL.Hostname()) || (!hasEq && i+1 < len(args) && args[i+1] == oldURL.Hostname())) {
				rep = newURL.Hostname()
			} else if opt == "--port" && (hasEq || i+1 < len(args)) {
				rep = cmp.Or(newURL.Port(), "80")
			}
			if rep != "" {
				if hasEq {
					res[i] = opt + "=" + rep
				} else {
					res[i+1] = rep
				}
			}
		}
		engMap["startup_args"] = res
	}
	var ticks int64
	if ep.ProcessStartTicks != nil {
		ticks = *ep.ProcessStartTicks
	} else if ticks, err = platforms.ProcessStartTicks(*ep.ServerPID); err != nil {
		return "", err
	}
	epMap["url"], epMap["server_pid"], epMap["process_start_ticks"] = ep.URL, int64(*ep.ServerPID), ticks
	delete(epMap, "binding_path")
	delete(epMap, "binding_sha256")
	candDir, bindDir := filepath.Join(jobDir, "_rerun_candidate"), filepath.Join(jobDir, "_rerun_binding")
	defer func() { _ = os.RemoveAll(candDir); _ = os.RemoveAll(bindDir) }()
	if err := os.MkdirAll(candDir, 0o700); err != nil {
		return "", err
	}
	bundlePath, candPath := filepath.Join(candDir, "bundle.json"), filepath.Join(candDir, "candidate.json")
	if bRaw, err := canonicaljson.MarshalCompact(rawBundle); err != nil || evidence.AtomicBytes(bundlePath, bRaw) != nil {
		return "", cmp.Or(err, errors.New("write rerun bundle failed"))
	}
	if bMap, ok := cfg["bundle"].(map[string]any); ok {
		bCopy := cloneMapShallow(bMap)
		bCopy["path"] = bundlePath
		cfg["bundle"] = bCopy
	}
	if cRaw, err := canonicaljson.MarshalCompact(cfg); err != nil || evidence.AtomicBytes(candPath, cRaw) != nil {
		return "", cmp.Or(err, errors.New("write rerun candidate failed"))
	}
	details, err := preparation.BindLocalService(ctx, preparation.BindServiceOptions{CandidatePath: candPath, PID: *ep.ServerPID, Endpoint: ep.URL, OutDir: bindDir})
	if err != nil {
		return "", err
	}
	rawBinding, err := os.ReadFile(firstNonEmptyString(details["binding"], filepath.Join(bindDir, "binding.json")))
	if err != nil {
		return "", err
	}
	dstBinding := filepath.Join(jobDir, rerunServiceBindingFile)
	return dstBinding, evidence.AtomicBytes(dstBinding, rawBinding)
}

// --- Exclusivity monitor & temp service lifecycle ---

func endpointPort(rawURL string) int {
	if u, err := url.Parse(strings.TrimSpace(rawURL)); err == nil {
		if p, err := strconv.Atoi(u.Port()); err == nil && p >= 1 && p <= 65535 {
			return p
		}
	}
	return 0
}

func probeExclusivity(tunnels *tunnelTracker, serverPID, port int) string {
	if port <= 0 || serverPID <= 0 {
		return exclusivityUnknown
	}
	if active, _ := tunnels.portStats(port); active > 0 {
		return exclusivityExternal
	}
	treePIDs := func(rootPID int) []int {
		out := []int{rootPID}
		if ticks, err := proctree.StartTicks(int64(rootPID)); err == nil {
			workers, _ := (proctree.Ops{}).DiscoverWorkers(proctree.Identity{PID: int64(rootPID), StartTicks: ticks}, 0, nil, false)
			for _, w := range workers {
				if pid := int(w.PID); pid > 0 && !slices.Contains(out, pid) {
					out = append(out, pid)
				}
			}
		}
		return out
	}
	conns, err := platforms.ListProcessTreeEstablishedTCP(treePIDs(serverPID))
	if err != nil {
		return exclusivityUnknown
	}
	var est []platforms.TCPSocket
	for _, c := range conns {
		if c.LocalPort == port && c.RemotePort > 0 && c.RemoteIP.IsValid() {
			est = append(est, c)
		}
	}
	if len(est) == 0 {
		return exclusivityExclusive
	}
	ownConns, err := platforms.ListProcessTreeEstablishedTCP(treePIDs(os.Getpid()))
	if err != nil {
		return exclusivityUnknown
	}
	own := map[int]struct{}{}
	for _, c := range ownConns {
		if c.RemotePort == port && platforms.IsLoopbackAddr(c.RemoteIP) {
			own[c.LocalPort] = struct{}{}
		}
	}
	for _, c := range est {
		if _, ok := own[c.RemotePort]; !platforms.IsLoopbackAddr(c.RemoteIP) || !ok {
			return exclusivityExternal
		}
	}
	return exclusivityExclusive
}

func startExclusivityWatch(ctx context.Context, record map[string]any, recordMu *sync.Mutex, tunnels *tunnelTracker, ep jobServiceEndpoint, publish func()) func() {
	port, serverPID := endpointPort(ep.URL), 0
	if ep.ServerPID != nil {
		serverPID = *ep.ServerPID
	}
	stopCh, doneCh := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(doneCh)
		activeBefore, openedTotal := tunnels.portStats(port)
		openedBefore := openedTotal - activeBefore
		note := func(status string) bool {
			if _, curOpened := tunnels.portStats(port); curOpened != openedBefore {
				status = exclusivityExternal
			}
			recordMu.Lock()
			prev, merged := stringField(record, "exclusivity"), exclusivityUnknown
			if prev == exclusivityExternal || status == exclusivityExternal {
				merged = exclusivityExternal
			} else if (prev == "" || prev == exclusivityExclusive) && status == exclusivityExclusive {
				merged = exclusivityExclusive
			}
			changed := merged != prev
			if changed {
				record["exclusivity"] = merged
			}
			recordMu.Unlock()
			if changed && publish != nil {
				publish()
			}
			return merged == exclusivityExternal
		}
		for {
			if note(probeExclusivity(tunnels, serverPID, port)) {
				return
			}
			t := time.NewTimer(exclusivityPollInterval)
			select {
			case <-stopCh:
				t.Stop()
				note(exclusivityExclusive)
				return
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
	}()
	var once sync.Once
	return func() { once.Do(func() { close(stopCh); <-doneCh }) }
}

type serviceStartupError struct {
	code, logTail string
	exitCode      *int
}

func (e *serviceStartupError) Error() string { return e.code }

func formatJobError(err error) map[string]any {
	if s, ok := errors.AsType[*serviceStartupError](err); ok {
		out, details := map[string]any{"code": s.code, "message": s.code, "limitations": []string{s.code}}, map[string]any{}
		if s.exitCode != nil {
			details["exit_code"] = *s.exitCode
		}
		if s.logTail != "" {
			details["log_tail"] = s.logTail
		}
		if len(details) > 0 {
			out["details"] = details
		}
		return out
	}
	msg := cmp.Or(strings.TrimSpace(err.Error()), "job_failed")
	return map[string]any{"code": msg, "message": msg, "limitations": []string{msg}}
}

func buildTempServicePlan(ctx context.Context, candidateTOML, defaultFamily, defaultAdapter string) (servicePlanResult, error) {
	desc, err := config.DescribeCandidateTyped(ctx, candidateTOML, config.DescribeOptions{})
	if err != nil {
		return servicePlanResult{}, err
	}
	if len(desc.Launch.Argv) == 0 {
		return servicePlanResult{}, errors.New("serve plan has invalid argv")
	}
	workDir := ""
	if desc.Launch.WorkingDirectory != nil {
		workDir = *desc.Launch.WorkingDirectory
	}
	family := cmp.Or(desc.Family, defaultFamily)
	return servicePlanResult{
		ServePlan: preparation.ServePlan{
			SchemaVersion: preparation.SchemaVersion, Argv: slices.Clone(desc.Launch.Argv),
			Endpoint: desc.Endpoint.URL, WorkingDirectory: workDir, Environment: maps.Clone(desc.Launch.Environment),
			Family: family, Adapter: cmp.Or(desc.Adapter, defaultAdapter),
			ModelPath: desc.Assets.Model.Path, ContextSize: desc.Conditions.ContextSize,
		},
		ExtraArgs: []string{}, Command: encodeDisplayCommand(desc.Launch.Argv), Engine: family, EnginePath: desc.Launch.Argv[0],
	}, nil
}

func verifyJobServiceIdentity(ep jobServiceEndpoint) error {
	if ep.ServerPID == nil || ep.ProcessStartTicks == nil {
		return errors.New("service_identity_changed")
	}
	if ticks, err := platforms.ProcessStartTicks(*ep.ServerPID); err != nil || ticks != *ep.ProcessStartTicks {
		return errors.New("service_identity_changed")
	}
	return nil
}

func (m *JobManager) startTempService(ctx context.Context, svcMgr *ServiceManager, plan servicePlanResult, port int, modelName, engineName string, isCancelled func() bool) (string, jobServiceEndpoint, error) {
	parsed := parsedServiceStart{serviceID: randomHexID(), requestedPort: port, readyTimeout: defaultReadyTimeout}
	serviceDir, actualPort, rpcErr := svcMgr.reserveServiceSlot(parsed)
	if rpcErr != nil {
		return "", jobServiceEndpoint{}, errors.New(rpcErr.Message)
	}
	rec, rpcErr := svcMgr.launchPreparedService(parsed, map[string]any{"model_name": modelName, "engine_name": engineName}, serviceDir, actualPort, plan)
	if rpcErr != nil {
		return "", jobServiceEndpoint{}, errors.New(rpcErr.Message)
	}
	svcMgr.mu.Lock()
	var settledCh <-chan struct{}
	if ms := svcMgr.managed[rec.ServiceID]; ms != nil {
		settledCh = ms.settled
	}
	svcMgr.mu.Unlock()
	for {
		if ctx.Err() != nil || (isCancelled != nil && isCancelled()) {
			_ = cleanupTempService(svcMgr, rec.ServiceID, false)
			return "", jobServiceEndpoint{}, context.Canceled
		}
		cur, err := svcMgr.receipts.GetService(rec.ServiceID)
		if err != nil {
			_ = cleanupTempService(svcMgr, rec.ServiceID, false)
			return "", jobServiceEndpoint{}, &serviceStartupError{code: "engine_start_failed"}
		}
		if cur.Status == "running" {
			return rec.ServiceID, serviceRecordToEndpoint(cur), nil
		}
		if cur.Status != "starting" {
			_ = cleanupTempService(svcMgr, rec.ServiceID, false)
			tail := strings.Join(cur.LogTail, "\n")
			if len(tail) > 2048 {
				tail = tail[:2048]
			}
			return "", jobServiceEndpoint{}, &serviceStartupError{code: cmp.Or(strings.TrimSpace(cur.Error), "engine_start_failed"), exitCode: cur.ExitCode, logTail: tail}
		}
		t := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			t.Stop()
			_ = cleanupTempService(svcMgr, rec.ServiceID, false)
			return "", jobServiceEndpoint{}, context.Canceled
		case <-settledCh:
			t.Stop()
			settledCh = nil
		case <-t.C:
		}
	}
}

func cleanupTempService(svcMgr *ServiceManager, serviceID string, removeStopped bool) string {
	if svcMgr == nil || serviceID == "" {
		return ""
	}
	if rec, err := svcMgr.receipts.GetService(serviceID); err != nil || (rec.Status != "exited" && rec.Status != "stopped") {
		if _, err := svcMgr.Stop(context.Background(), serviceID, defaultStopTimeout); err != nil {
			return cmp.Or(strings.TrimSpace(err.Error()), "service_stop_failed")
		}
	}
	if removeStopped {
		_ = svcMgr.RemoveStopped(serviceID)
	}
	return ""
}

func removeDirectChildDir(parentDir, targetDir string) error {
	cleanParent, cleanTarget := filepath.Clean(strings.TrimSpace(parentDir)), filepath.Clean(strings.TrimSpace(targetDir))
	if parentDir == "" || targetDir == "" {
		return nil
	}
	if base := filepath.Base(cleanTarget); base == "" || base == "." || base == ".." || filepath.Dir(cleanTarget) != cleanParent {
		return errors.New("path_outside_parent")
	}
	if isSymlinkPath(cleanParent) || isSymlinkPath(cleanTarget) {
		return errors.New("symlink_refused")
	}
	if info, err := os.Lstat(cleanTarget); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil || !info.IsDir() {
		return cmp.Or(err, errors.New("not_a_directory"))
	}
	return os.RemoveAll(cleanTarget)
}

func dirtyRecoveryFields(ep jobServiceEndpoint) (string, string) {
	statePath, err := rt.ResolveHostStatePath("")
	if err != nil {
		return "", ""
	}
	state, err := hostlock.ReadStateFile(statePath)
	if err != nil || state == nil || !state.Dirty || state.DirtyToken == "" {
		return "", ""
	}
	if ep.ServerPID != nil && ep.ProcessStartTicks != nil && state.ServerPID == int64(*ep.ServerPID) && state.ProcessStartTicks == *ep.ProcessStartTicks {
		return "", ""
	}
	if state.ServerPID > 0 {
		if ticks, err := platforms.ProcessStartTicks(int(state.ServerPID)); err == nil && ticks == state.ProcessStartTicks {
			return "", ""
		} else if pfe, ok := errors.AsType[*evidence.PreflightError](err); err != nil && !(ok && pfe.Code == "service_process_unavailable") && !errors.Is(err, os.ErrNotExist) {
			return "", ""
		}
	}
	if state.LocalService != nil && rt.RequireGone(state.LocalService.Service, platforms.ProcessStartTicks) != nil {
		return "", ""
	}
	return state.DirtyToken, dirtyRecoveryNote
}

const (
	maxLiveCaseResponseBytes   = 512 * 1024
	maxLiveCoalesceQueue       = 4096
	maxLivePendingScoreTargets = 64
	liveResourceWindow         = 600
	liveCoalesceInterval       = 100 * time.Millisecond
	maxLiveSources             = 64
)

var (
	safeBundleIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
	liveAllowedMetrics  = map[string]bool{"system_mem_available": true, "service_rss": true, "service_gpu_memory": true, "temperature": true, "service_cpu_ticks": true}
	liveCPUMatchKeys    = []string{"collector", "clock_id", "source", "server_pid", "process_start_ticks", "boot_id", "clock_ticks_per_second"}
)

type candidateRunSpec struct {
	ModelPath, ModelName, EnginePath, EngineName, EngineFamily string
	Installation, RuntimeReceipt, ReasoningMode, Backend       string
	ReuseServiceID, InitialExclusivity                         string
	Bundles                                                    []string
	ContextSize                                                *int
}

type candidateBundleTarget struct{ bundleID, candidateTOML string }

type tempJobState struct {
	jobID, jobDir, opsDir, tempServiceID string
	svcMgr                               *ServiceManager
	stopWatch                            func()
	record                               map[string]any
	recordMu                             sync.Mutex
}

func (st *tempJobState) cleanupEphemeral(succeeded bool) string {
	if st.stopWatch != nil {
		st.stopWatch()
		st.stopWatch = nil
	}
	sid := st.tempServiceID
	st.tempServiceID = ""
	reason := cleanupTempService(st.svcMgr, sid, succeeded)
	if reason != "" {
		st.recordMu.Lock()
		st.record["temp_service_stop_error"] = reason
		st.recordMu.Unlock()
	}
	_ = removeDirectChildDir(st.jobDir, st.opsDir)
	return reason
}

func (m *JobManager) updateTempJob(st *tempJobState, mutate func(map[string]any)) {
	st.recordMu.Lock()
	mutate(st.record)
	snap := m.persistJobRecord(st.jobID, st.record)
	if !isActiveJobState(normalizedJobState(snap)) {
		clear(st.record)
		maps.Copy(st.record, snap)
	}
	st.recordMu.Unlock()
	m.emitJobEvent(remote.EventJobUpdated, snap)
}

func (m *JobManager) runTempServiceJob(ctx context.Context, jobDir string, record map[string]any, body func(*tempJobState) error, onErr func(*tempJobState, error)) {
	svcMgr := m.services
	if svcMgr == nil {
		svcMgr = &ServiceManager{stateDir: m.stateDir, receipts: NewReceiptStore(ReceiptStoreOptions{StateDir: m.stateDir, DBRef: m.dbRef}), onEvent: m.onEvent, reservedPorts: map[int]struct{}{}, managed: map[string]*managedService{}, adopted: map[string]context.CancelFunc{}}
		defer svcMgr.Close()
	}
	st := &tempJobState{jobID: stringField(record, "job_id"), jobDir: jobDir, opsDir: filepath.Join(jobDir, "ops"), svcMgr: svcMgr, record: record}
	defer func() {
		st.recordMu.Lock()
		succeeded := stringField(st.record, "state") == "done"
		st.recordMu.Unlock()
		if st.cleanupEphemeral(succeeded) != "" {
			m.updateTempJob(st, func(map[string]any) {})
		}
	}()
	if err := body(st); err != nil {
		st.cleanupEphemeral(false)
		onErr(st, err)
	}
}

func buildInitialJobRecord(jobID, kind string, queued bool, extra map[string]any) map[string]any {
	rec := map[string]any{
		"job_id": jobID, "task_id": jobID, "kind": kind, "status": "starting", "state": "starting",
		"queued": queued, "preparation_stage": "preparing", "code": nil,
		"created_at": time.Now().UTC().Format(time.RFC3339), "started_at": nil, "finished_at": nil, "evidence_dir": nil, "run_path": nil,
	}
	for k, v := range extra {
		rec[k] = v
	}
	return rec
}

func validateCandidateRunParams(params map[string]any) (candidateRunSpec, *remote.RPCError) {
	modelRaw := strings.TrimSpace(firstNonEmptyString(params["model_path"], params["model"]))
	engineRaw := strings.TrimSpace(firstNonEmptyString(params["installation"], params["engine_path"], params["engine"]))
	if modelRaw == "" {
		return candidateRunSpec{}, rpcErrInvalid("model_path is required")
	}
	if engineRaw == "" {
		return candidateRunSpec{}, rpcErrInvalid("engine_path is required")
	}
	items, ok := extractStringSlice(params["bundles"])
	if !ok || len(items) == 0 {
		return candidateRunSpec{}, rpcErrInvalid("bundles must contain at least 1 bundle ID")
	}
	seen, bundleIDs := map[string]struct{}{}, make([]string, 0, len(items))
	for _, s := range items {
		bid := strings.TrimSpace(s)
		if !safeBundleIDPattern.MatchString(bid) || bid == "." || bid == ".." {
			return candidateRunSpec{}, rpcErrInvalid("invalid bundle ID")
		}
		if _, dup := seen[bid]; dup {
			return candidateRunSpec{}, rpcErrInvalid("duplicate or invalid bundle ID")
		}
		seen[bid], bundleIDs = struct{}{}, append(bundleIDs, bid)
	}
	var ctxPtr *int
	if rawCtx := params["context_size"]; rawCtx != nil {
		if ctxPtr = extractOptionalInt(rawCtx); ctxPtr == nil || *ctxPtr <= 0 {
			return candidateRunSpec{}, rpcErrInvalid("invalid context_size")
		}
	}
	reasoningMode := ""
	if rawMode := params["reasoning_mode"]; rawMode != nil {
		m, ok := rawMode.(string)
		if !ok || (strings.TrimSpace(m) != "" && strings.TrimSpace(m) != "off" && strings.TrimSpace(m) != "on") {
			return candidateRunSpec{}, rpcErrInvalid("invalid reasoning_mode")
		}
		reasoningMode = strings.TrimSpace(m)
	}
	reuseID := ""
	for _, key := range []string{"reuse_service_id", "service_id"} {
		if raw := params[key]; raw != nil {
			s, ok := raw.(string)
			if !ok || strings.TrimSpace(s) == "" {
				return candidateRunSpec{}, rpcErrInvalid("invalid reuse_service_id")
			}
			reuseID = strings.TrimSpace(s)
			break
		}
	}
	return candidateRunSpec{
		ModelPath: modelRaw, ModelName: cmp.Or(strings.TrimSpace(stringField(params, "model_name")), filePathStem(modelRaw)),
		EnginePath: strings.TrimSpace(firstNonEmptyString(params["engine_path"], params["engine"], engineRaw)),
		EngineName: stringField(params, "engine_name"), EngineFamily: strings.TrimSpace(firstNonEmptyString(params["engine_family"], params["family"])),
		Installation: strings.TrimSpace(stringField(params, "installation")), RuntimeReceipt: strings.TrimSpace(stringField(params, "runtime_receipt")),
		Bundles: bundleIDs, ContextSize: ctxPtr, ReasoningMode: reasoningMode,
		Backend: strings.TrimSpace(stringField(params, "backend")), ReuseServiceID: reuseID, InitialExclusivity: stringField(params, "initial_exclusivity"),
	}, nil
}

func (m *JobManager) runCandidateJob(ctx context.Context, jobDir string, params, record map[string]any) {
	spec, rpcErr := validateCandidateRunParams(params)
	resultsRoot := filepath.Join(jobDir, "results")
	var setupErr error
	if rpcErr != nil {
		setupErr = errors.New(rpcErr.Message)
	} else {
		setupErr = os.MkdirAll(resultsRoot, 0o700)
	}
	if setupErr != nil {
		record["preparation_stage"], record["state"], record["status"], record["code"] = "", "failed", "failed", 4
		record["finished_at"], record["error"] = time.Now().UTC().Format(time.RFC3339), formatJobError(setupErr)
		snap := m.persistJobRecord(stringField(record, "job_id"), record)
		clear(record)
		maps.Copy(record, snap)
		m.emitJobEvent(remote.EventJobUpdated, snap)
		return
	}
	m.runTempServiceJob(ctx, jobDir, record,
		func(st *tempJobState) error { return m.executeCandidateJobBody(ctx, st, spec, resultsRoot) },
		func(st *tempJobState, err error) {
			extra := map[string]any{"state": "failed", "status": "failed", "code": 4, "finished_at": time.Now().UTC().Format(time.RFC3339), "error": formatJobError(err)}
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				extra = map[string]any{"state": "cancelled", "status": "cancelled", "code": 130, "finished_at": time.Now().UTC().Format(time.RFC3339)}
			}
			m.setCandidateStage(st, "", extra)
		})
}

func (m *JobManager) executeCandidateJobBody(ctx context.Context, st *tempJobState, spec candidateRunSpec, resultsRoot string) error {
	m.setCandidateStage(st, "preparing", map[string]any{"queued": false, "started_at": cmp.Or(stringField(st.record, "started_at"), time.Now().UTC().Format(time.RFC3339))})
	var reusedEP *jobServiceEndpoint
	if spec.ReuseServiceID != "" {
		rec, err := st.svcMgr.receipts.GetService(spec.ReuseServiceID)
		if err != nil {
			return errors.New("unknown service_id")
		}
		if rec.Status != "running" {
			return errors.New("service_not_running")
		}
		ep := serviceRecordToEndpoint(rec)
		if verifyJobServiceIdentity(ep) != nil {
			return errors.New("service_identity_changed")
		}
		reusedEP = &ep
	}
	targets, port, family, err := prepareCandidatesSync(ctx, spec, st.opsDir, resultsRoot, reusedEP)
	if err != nil {
		return err
	}
	st.recordMu.Lock()
	st.record["engine_family"] = family
	st.recordMu.Unlock()
	var activeEP jobServiceEndpoint
	if reusedEP != nil {
		activeEP = *reusedEP
	} else {
		m.setCandidateStage(st, "starting_engine", nil)
		plan, err := buildTempServicePlan(ctx, targets[0].candidateTOML, "", "local_openai_v1")
		if err != nil {
			return err
		}
		sid, ep, err := m.startTempService(ctx, st.svcMgr, plan, port, spec.ModelName, spec.EngineName, func() bool { return m.isJobCancelRequested(st.jobID) })
		if err != nil {
			return err
		}
		st.tempServiceID, activeEP = sid, ep
	}
	st.stopWatch = startExclusivityWatch(ctx, st.record, &st.recordMu, m.tunnels, activeEP, func() { m.updateTempJob(st, func(map[string]any) {}) })
	completedRuns, rollingResources := []string{}, []map[string]any(nil)
	for _, target := range targets {
		if ctx.Err() != nil || m.isJobCancelRequested(st.jobID) {
			return context.Canceled
		}
		if err := verifyJobServiceIdentity(activeEP); err != nil {
			return err
		}
		m.setCandidateStage(st, "binding", map[string]any{"bundle": target.bundleID, "candidate_path": target.candidateTOML})
		boundDir := filepath.Join(st.opsDir, "bound", target.bundleID)
		if activeEP.ServerPID == nil {
			return errors.New("candidate_bind_failed")
		}
		if _, err := preparation.BindService(ctx, preparation.BindServiceOptions{CandidatePath: target.candidateTOML, PID: *activeEP.ServerPID, Endpoint: activeEP.URL, OutDir: boundDir}); err != nil {
			return err
		}
		boundTOML := filepath.Join(boundDir, "config.toml")
		loaded, err := config.LoadConfigWithBundle(boundTOML)
		if err != nil {
			return err
		}
		extra := map[string]any{"state": "running", "status": "running", "config_path": boundTOML}
		if engMap, _ := loaded.Config["engine"].(map[string]any); stringField(engMap, "backend") != "" {
			extra["backend"] = stringField(engMap, "backend")
		}
		m.setCandidateStage(st, "", extra)
		emitter, stopTail := m.startJobLiveTracker(st.jobID, st.record, &st.recordMu, &rollingResources)
		recToken, recNote := dirtyRecoveryFields(activeEP)
		res := rt.ExecuteSingleRun(ctx, rt.SingleRunOptions{ConfigPath: boundTOML, OutputRoot: resultsRoot, RecoveryToken: recToken, RecoveryNote: recNote, LiveEvents: emitter})
		stopTail()
		st.recordMu.Lock()
		if res.EvidenceDir != nil && *res.EvidenceDir != "" {
			st.record["evidence_dir"], st.record["run_path"] = *res.EvidenceDir, *res.EvidenceDir
			if res.RunID != nil {
				st.record["run_id"] = *res.RunID
			}
		}
		st.record["result"], st.record["code"] = formatRunResultMap("run", res), res.ExitCode
		st.recordMu.Unlock()
		if res.ExitCode != 0 {
			final := "failed"
			if res.ExitCode == 130 || m.isJobCancelRequested(st.jobID) {
				final = "cancelled"
			}
			fin := map[string]any{"state": final, "status": final, "finished_at": time.Now().UTC().Format(time.RFC3339)}
			if final == "failed" {
				reason := "run_failed"
				if len(res.Limitations) > 0 && res.Limitations[0] != "" {
					reason = res.Limitations[0]
				}
				fin["error"] = map[string]any{"code": reason, "message": reason, "limitations": slices.Clone(res.Limitations)}
			}
			st.cleanupEphemeral(false)
			m.setCandidateStage(st, "", fin)
			return nil
		}
		if res.EvidenceDir != nil && *res.EvidenceDir != "" {
			completedRuns = append(completedRuns, *res.EvidenceDir)
		}
	}
	if st.stopWatch != nil {
		st.stopWatch()
		st.stopWatch = nil
	}
	reportID := "report-" + st.jobID
	reportDir := filepath.Join(m.stateDir, "reports", reportID)
	if err := os.MkdirAll(filepath.Dir(reportDir), 0o700); err != nil {
		return err
	}
	exported, rpcErr := exportReportDirect(ctx, "", completedRuns, "", reportDir, nil, nil)
	if rpcErr != nil {
		return errors.New(rpcErr.Message)
	}
	st.recordMu.Lock()
	exclusivity := stringField(st.record, "exclusivity")
	st.recordMu.Unlock()
	if err := writeAtomicPrivateJSON(filepath.Join(reportDir, "provenance.json"), map[string]any{
		"verified_from_raw": exported["verified_from_raw"] == true, "verification": firstNonEmptyString(exported["verification"], "raw_evidence"),
		"run_paths": slices.Clone(completedRuns), "exclusivity": exclusivity,
	}); err != nil {
		return err
	}
	cancelled := ctx.Err() != nil || m.isJobCancelRequested(st.jobID)
	st.cleanupEphemeral(!cancelled)
	if cancelled {
		m.setCandidateStage(st, "", map[string]any{"state": "cancelled", "status": "cancelled", "code": 130, "finished_at": time.Now().UTC().Format(time.RFC3339)})
		return nil
	}
	m.setCandidateStage(st, "", map[string]any{
		"state": "done", "status": "done", "code": 0, "finished_at": time.Now().UTC().Format(time.RFC3339),
		"run_paths": slices.Clone(completedRuns), "remote_report_id": reportID,
	})
	return nil
}

func (m *JobManager) setCandidateStage(st *tempJobState, stage string, extra map[string]any) {
	m.updateTempJob(st, func(rec map[string]any) {
		rec["preparation_stage"] = stage
		for k, v := range extra {
			rec[k] = v
		}
	})
}

func prepareCandidatesSync(ctx context.Context, spec candidateRunSpec, opsDir, resultsRoot string, reusedEP *jobServiceEndpoint) ([]candidateBundleTarget, int, string, error) {
	instPath, family := "", ""
	for _, cand := range []string{spec.Installation, spec.EnginePath} {
		if cand == "" {
			continue
		}
		f := cand
		if isExistingDir(cand) {
			f = filepath.Join(cand, "installation.json")
		}
		if filepath.Base(f) == "installation.json" && isPlainRegularFile(f) {
			doc, err := readExistingJSONMap(f)
			if err != nil {
				return nil, 0, "", err
			}
			instPath, family = f, cmp.Or(stringField(doc, "family"), spec.EngineFamily)
			break
		}
	}
	if instPath == "" {
		resolveReceiptExe := func(receiptPath string) (string, error) {
			doc, err := readExistingJSONMap(receiptPath)
			if err != nil || len(doc) == 0 {
				return "", errors.New("engine_binary_not_found")
			}
			relBin := stringField(doc, "engine_binary")
			if profile := stringField(doc, "profile"); relBin == "" && profile != "" && !strings.ContainsAny(profile, "/\\") {
				if raw, pErr := fs.ReadFile(embeddeddata.FS(), "community/profile/"+profile+".json"); pErr == nil {
					var pDoc map[string]any
					if json.Unmarshal(raw, &pDoc) == nil {
						relBin = stringField(pDoc, "engine_binary")
					}
				}
			}
			if relBin == "" {
				return "", errors.New("engine_binary_not_found")
			}
			return evidence.ResolvePathStrict(filepath.Join(filepath.Dir(receiptPath), relBin))
		}
		var exePath string
		var err error
		switch {
		case spec.RuntimeReceipt != "":
			exePath, err = resolveReceiptExe(spec.RuntimeReceipt)
		case isExistingDir(spec.EnginePath):
			if exePath = preparation.ResolveEngineDirBinary(spec.EnginePath); exePath == "" {
				err = errors.New("engine_binary_not_found")
			}
		default:
			if info, sErr := os.Stat(spec.EnginePath); sErr != nil || info.IsDir() {
				err = errors.New("engine_binary_not_found")
			} else if filepath.Base(spec.EnginePath) == "runtime-receipt.json" {
				exePath, err = resolveReceiptExe(spec.EnginePath)
			} else if rec := preparation.FindBinaryRuntimeReceipt(spec.EnginePath); rec != "" {
				exePath, err = resolveReceiptExe(rec)
			} else {
				exePath, err = evidence.ResolvePathStrict(spec.EnginePath)
			}
		}
		if err != nil {
			return nil, 0, "", err
		}
		family, instPath = cmp.Or(spec.EngineFamily, "llama-cpp"), filepath.Join(opsDir, "auto-installation", "installation.json")
		execRes, err := engines.InitInstallation(ctx, engines.InitInstallationOptions{Family: family, Executable: exePath, OutPath: instPath})
		if err != nil {
			return nil, 0, "", err
		}
		if execRes.ExitCode != 0 {
			return nil, 0, "", errors.New(cmp.Or(firstNonEmptyString(slices.Concat(execRes.Limitations, []string{""})[0]), "engine_installation_init_failed"))
		}
	}
	port, serverPID, servedModel := 0, (*int)(nil), ""
	var err error
	if reusedEP == nil {
		port, err = allocateServicePort(map[int]struct{}{}, false)
	} else if port = endpointPort(reusedEP.URL); port <= 0 {
		err = errors.New("invalid_reused_service_endpoint")
	} else {
		serverPID, servedModel = reusedEP.ServerPID, strings.TrimSpace(reusedEP.ServedModel)
	}
	if err != nil {
		return nil, 0, "", err
	}
	outPaths, targets := make([]string, len(spec.Bundles)), make([]candidateBundleTarget, len(spec.Bundles))
	for i, b := range spec.Bundles {
		outPaths[i] = filepath.Join(opsDir, "candidates", b)
		targets[i] = candidateBundleTarget{bundleID: b, candidateTOML: filepath.Join(outPaths[i], "candidate.toml")}
	}
	_, err = preparation.CreateCandidate(ctx, preparation.CreateCandidateOptions{
		Installation: instPath, Model: spec.ModelPath, Bundle: spec.Bundles[0], Bundles: spec.Bundles,
		Out: outPaths[0], Outs: outPaths, Results: resultsRoot, Port: &port, ContextSize: spec.ContextSize,
		ReasoningMode: spec.ReasoningMode, ServedModel: servedModel, ServicePID: serverPID,
	})
	return targets, port, family, err
}

func filePathStem(raw string) string {
	base := filepath.Base(strings.TrimRight(raw, `/\`))
	if dot := strings.LastIndexByte(base, '.'); dot > 0 {
		return base[:dot]
	}
	return base
}

// --- Context speed execution ---

type contextSpeedSpec struct {
	ModelPath, ModelName, EnginePath, EngineName, RuntimeReceipt string
	ContextSize                                                  int
}

func validateContextSpeedParams(params map[string]any) (contextSpeedSpec, *remote.RPCError) {
	modelRaw := strings.TrimSpace(firstNonEmptyString(params["model_path"], params["model"]))
	if modelRaw == "" {
		return contextSpeedSpec{}, rpcErrInvalid("model_path is required")
	}
	engineRaw := strings.TrimSpace(firstNonEmptyString(params["engine_path"], params["engine"], params["runtime_receipt"]))
	if stringField(params, "installation") != "" || (engineRaw != "" && (filepath.Base(engineRaw) == "installation.json" || (isExistingDir(engineRaw) && isPlainRegularFile(filepath.Join(engineRaw, "installation.json"))))) {
		return contextSpeedSpec{}, rpcErrInvalid("local_engine_context_speed_unsupported")
	}
	if engineRaw == "" {
		return contextSpeedSpec{}, rpcErrInvalid("engine_path is required")
	}
	rawCtx := params["context_size"]
	if rawCtx == nil {
		rawCtx = params["context"]
	}
	ctxPtr := extractOptionalInt(rawCtx)
	if ctxPtr == nil || bundles.ContextSpeedCases()[*ctxPtr] == "" {
		return contextSpeedSpec{}, rpcErrInvalid("context_unsupported")
	}
	return contextSpeedSpec{
		ModelPath: modelRaw, ModelName: cmp.Or(strings.TrimSpace(stringField(params, "model_name")), filePathStem(modelRaw)),
		EnginePath: engineRaw, EngineName: cmp.Or(strings.TrimSpace(stringField(params, "engine_name")), filepath.Base(engineRaw)),
		RuntimeReceipt: strings.TrimSpace(stringField(params, "runtime_receipt")), ContextSize: *ctxPtr,
	}, nil
}

func (m *JobManager) runContextSpeedJob(ctx context.Context, jobDir string, params, record map[string]any) {
	spec, rpcErr := validateContextSpeedParams(params)
	if rpcErr != nil {
		record["state"], record["status"], record["code"] = "failed", "failed", 4
		record["finished_at"], record["error"] = time.Now().UTC().Format(time.RFC3339), formatJobError(errors.New(rpcErr.Message))
		snap := m.persistJobRecord(stringField(record, "job_id"), record)
		clear(record)
		maps.Copy(record, snap)
		m.emitJobEvent(remote.EventJobUpdated, snap)
		return
	}
	m.runTempServiceJob(ctx, jobDir, record,
		func(st *tempJobState) error {
			return m.executeContextSpeedBody(ctx, st, spec, filepath.Join(jobDir, "results", "context-speed-batch"))
		},
		func(st *tempJobState, err error) {
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				m.setSpeedStage(st, "cancelled", "cancelled", nil, map[string]any{"code": 130, "finished_at": time.Now().UTC().Format(time.RFC3339)})
			} else {
				m.setSpeedStage(st, "failed", "failed", nil, map[string]any{"code": 4, "finished_at": time.Now().UTC().Format(time.RFC3339), "error": formatJobError(err)})
			}
		})
}

func (m *JobManager) executeContextSpeedBody(ctx context.Context, st *tempJobState, spec contextSpeedSpec, batchDir string) error {
	zero := 0
	m.setSpeedStage(st, "preparing", "starting", &zero, map[string]any{"queued": false, "started_at": cmp.Or(stringField(st.record, "started_at"), time.Now().UTC().Format(time.RFC3339))})
	port, err := allocateServicePort(map[int]struct{}{}, false)
	if err != nil {
		return err
	}
	candRes, err := preparation.CreateContextSpeedCandidate(ctx, preparation.ContextSpeedCandidateOptions{
		EnginePath: spec.EnginePath, RuntimeReceipt: spec.RuntimeReceipt, ModelPath: spec.ModelPath,
		ContextSize: spec.ContextSize, Port: port, OutDir: filepath.Join(st.opsDir, "candidates", "selected"), ResultsDir: batchDir,
	})
	if err != nil {
		return err
	}
	m.setSpeedStage(st, "binding", "", nil, nil)
	plan, err := buildTempServicePlan(ctx, candRes.CandidatePath, "llama-cpp", "prism_llama_server_v1")
	if err != nil {
		return err
	}
	sid, ep, err := m.startTempService(ctx, st.svcMgr, plan, port, spec.ModelName, spec.EngineName, func() bool { return m.isJobCancelRequested(st.jobID) })
	if err != nil {
		return err
	}
	st.tempServiceID = sid
	if err := verifyJobServiceIdentity(ep); err != nil {
		return err
	}
	m.setSpeedStage(st, "planning", "", nil, nil)
	if ep.ServerPID == nil {
		return errors.New("candidate_bind_failed")
	}
	boundDir, planDir := filepath.Join(st.opsDir, "bound", "selected"), filepath.Join(st.opsDir, "plans", "selected")
	if _, err := preparation.BindService(ctx, preparation.BindServiceOptions{CandidatePath: candRes.CandidatePath, PID: *ep.ServerPID, Endpoint: ep.URL, OutDir: boundDir}); err != nil {
		return err
	}
	if _, err := config.WriteContextSpeedPlan(config.ContextSpeedPlanOptions{ConfigPath: filepath.Join(boundDir, "config.toml"), OutDir: planDir}); err != nil {
		return err
	}
	m.setSpeedStage(st, "measuring", "running", &zero, nil)
	var doneMu sync.Mutex
	doneCount := 0
	emitter := evidence.NewLiveEventEmitter(func(eventType string, payload map[string]any) {
		if n, ok := jsonNumberInt(payload["completed"]); eventType == "batch_trial_sealed" && ok {
			n = min(n, 5)
			doneMu.Lock()
			if n > doneCount {
				doneCount = n
				doneMu.Unlock()
				m.setSpeedStage(st, "measuring", "", &n, nil)
				return
			}
			doneMu.Unlock()
		}
	})
	emitter.SetWorkerMode(true)
	res := rt.ExecuteBatchRun(ctx, rt.BatchRunOptions{PlanDir: filepath.Join(planDir, "plan.json"), OutputRoot: batchDir, LiveEvents: emitter})
	m.setSpeedStage(st, "reading", "", nil, map[string]any{"code": res.ExitCode, "evidence_dir": batchDir, "run_path": batchDir, "result": formatRunResultMap("run", res)})
	speedExec, _ := analysis.ExecuteContextSpeed(ctx, batchDir)
	details := speedExec.Details
	if details != nil && stringField(details, "read_state") == "readable" {
		if raw, mErr := json.Marshal(details); mErr == nil {
			_ = withAgentDBCtx(m.dbRef, m.stateDir, true, func(dbCtx context.Context, db *agentDB) error {
				return db.execWrite(dbCtx, `UPDATE remote_jobs SET context_speed_result_json = ?, updated_at = ? WHERE job_id = ?;`, string(raw), agentDBNowUTC(), st.jobID)
			})
		}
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
	errCode := "context_speed_failed"
	if len(res.Limitations) > 0 && res.Limitations[0] != "" {
		errCode = res.Limitations[0]
	} else if errMap, ok := details["error"].(map[string]any); ok {
		errCode = cmp.Or(stringField(errMap, "code"), "context_speed_failed")
	}
	m.setSpeedStage(st, "failed", "failed", &doneCount, map[string]any{
		"finished_at": now, "error": map[string]any{"code": errCode, "message": errCode, "limitations": []string{errCode}},
	})
	return nil
}

func (m *JobManager) setSpeedStage(st *tempJobState, stage, state string, completed *int, extra map[string]any) {
	m.updateTempJob(st, func(rec map[string]any) {
		if existingCS, hasCS := rec["context_speed"].(map[string]any); hasCS || (stage != "cancelled" && stage != "failed") {
			speedInfo := cloneMapShallow(existingCS)
			speedInfo["stage"] = stage
			if completed != nil {
				speedInfo["completed"] = *completed
			}
			rec["context_speed"] = speedInfo
		}
		if stage == "measuring" || stage == "done" {
			rec["preparation_stage"] = ""
		} else {
			rec["preparation_stage"] = stage
		}
		if state != "" {
			rec["state"], rec["status"] = state, state
		}
		for k, v := range extra {
			rec[k] = v
		}
	})
}

// --- Live run tailer, coalescing event tracker & resource parser ---

type liveSourceKey [6]string

type liveRunTailer struct {
	runDir, runID, stopReason string
	maxGapNS                  int64
	casePrompts, caseRefs     map[string]string
	caseByID                  map[string]map[string]any
	requests, scoreTargets    map[string]string
	partials                  map[string][]string
	partialBytes              map[string]int
	cpuPrevious               map[liveSourceKey]map[string]any
	progress                  map[string]any
	inputsLoaded              bool
}

func newLiveRunTailer(runDir string) *liveRunTailer {
	t := &liveRunTailer{
		runDir: runDir, runID: filepath.Base(runDir), maxGapNS: 2_000_000_000,
		casePrompts: map[string]string{}, caseRefs: map[string]string{}, caseByID: map[string]map[string]any{},
		requests: map[string]string{}, scoreTargets: map[string]string{},
		partials: map[string][]string{}, partialBytes: map[string]int{}, cpuPrevious: map[liveSourceKey]map[string]any{},
		progress: map[string]any{"phase": nil, "done": 0, "total": nil, "current_case_id": nil, "last_seq": 0, "cases": []map[string]any{}},
	}
	t.tryLoadInputs()
	return t
}

func (t *liveRunTailer) applyLiveBatch(evRows, memRows []map[string]any) (bool, map[string]any, []map[string]any) {
	t.tryLoadInputs()
	if len(evRows) == 0 && len(memRows) == 0 {
		return false, nil, nil
	}
	if len(evRows) > 0 {
		t.applyEvents(evRows)
	}
	var pts []map[string]any
	if len(memRows) > 0 {
		pts = t.parseResources(memRows)
	}
	cases, _ := t.progress["cases"].([]map[string]any)
	copied := make([]map[string]any, len(cases))
	for i, c := range cases {
		copied[i] = cloneMapShallow(c)
	}
	snap := cloneMapShallow(t.progress)
	snap["cases"] = copied
	return true, snap, pts
}

func (t *liveRunTailer) tryLoadInputs() {
	if t.inputsLoaded {
		return
	}
	doc, err := readExistingJSONMap(filepath.Join(t.runDir, "inputs.json"))
	if err != nil || len(doc) == 0 {
		return
	}
	t.inputsLoaded = true
	docs, _ := doc["documents"].(map[string]any)
	payload := func(name string) map[string]any {
		e, _ := docs[name].(map[string]any)
		p, _ := e["payload"].(map[string]any)
		return p
	}
	if tel, _ := payload("config")["telemetry"].(map[string]any); tel != nil {
		if iv, ok := jsonNumberFloat(tel["interval_ms"]); ok && iv > 0 {
			t.maxGapNS = int64(iv * 2 * 1_000_000)
		}
	}
	for _, c := range extractAnyMapSlice(payload("bundle")["cases"]) {
		cid := stringField(c, "case_id")
		if cid == "" {
			continue
		}
		if p := stringField(c, "prompt"); p != "" {
			t.casePrompts[cid] = p
		}
		if cat, ref := stringField(c, "category"), stringField(c, "reference_answer"); cat != "performance" && cat != "svg" && ref != "" {
			t.caseRefs[cid] = ref
		}
	}
	ids, ok := extractStringSlice(payload("selection")["case_ids"])
	if !ok {
		return
	}
	cases, _ := t.progress["cases"].([]map[string]any)
	rows, inSel, total := make([]map[string]any, 0, max(len(ids), len(cases))), map[string]struct{}{}, 0
	for _, cid := range ids {
		if _, dup := inSel[cid]; cid == "" || dup {
			continue
		}
		inSel[cid], total = struct{}{}, total+1
		row := t.caseByID[cid]
		if row == nil {
			row = newLiveCaseRow(cid, "pending", "", t.casePrompts[cid], t.caseRefs[cid])
			t.caseByID[cid] = row
		} else {
			if _, has := row["prompt"]; !has && t.casePrompts[cid] != "" {
				row["prompt"] = t.casePrompts[cid]
			}
			if _, has := row["reference_answer"]; !has && t.caseRefs[cid] != "" {
				row["reference_answer"] = t.caseRefs[cid]
			}
		}
		rows = append(rows, row)
	}
	for _, c := range cases {
		if _, seen := inSel[stringField(c, "case_id")]; !seen {
			rows = append(rows, c)
		}
	}
	t.progress["total"], t.progress["cases"] = total, rows
}

func (t *liveRunTailer) applyEvents(rows []map[string]any) {
	cases, _ := t.progress["cases"].([]map[string]any)
	for _, row := range rows {
		if seq, ok := jsonNumberInt(row["seq"]); ok && seq > 0 {
			if cur, _ := t.progress["last_seq"].(int); seq > cur {
				t.progress["last_seq"] = seq
			}
		}
		if phase := stringField(row, "phase"); phase != "" {
			t.progress["phase"] = phase
		}
		utc, reqID := stringField(row, "utc"), stringField(row, "request_id")
		data, _ := row["data"].(map[string]any)
		switch stringField(row, "event_type") {
		case "request_started":
			cid := stringField(data, "case_id")
			if cid == "" {
				continue
			}
			item := t.caseByID[cid]
			if item == nil {
				item = newLiveCaseRow(cid, "running", utc, t.casePrompts[cid], t.caseRefs[cid])
				t.caseByID[cid], cases = item, append(cases, item)
			}
			if reqID != "" {
				t.requests[reqID] = cid
				delete(t.scoreTargets, reqID)
			}
			delete(t.partials, reqID)
			delete(t.partialBytes, reqID)
			item["state"], item["started_at"], item["plan_index"] = "running", nullableString(utc), nil
			if pidx, ok := jsonNumberFloat(data["plan_index"]); ok {
				item["plan_index"] = int(pidx)
			}
			t.progress["current_case_id"] = cid
		case "content":
			item, chunk := t.caseByID[t.requests[reqID]], stringField(data, "text")
			if item == nil || chunk == "" {
				continue
			}
			if used := t.partialBytes[reqID]; used < maxLiveCaseResponseBytes {
				raw := []byte(chunk)
				if rem := maxLiveCaseResponseBytes - used; len(raw) > rem {
					for raw = raw[:rem]; len(raw) > 0 && !utf8.Valid(raw); raw = raw[:len(raw)-1] {
					}
				}
				t.partials[reqID], t.partialBytes[reqID] = append(t.partials[reqID], string(raw)), used+len(raw)
			}
			if joined := strings.Join(t.partials[reqID], ""); joined != "" {
				item["response"] = joined
			}
		case "request_finished":
			cid, ok := t.requests[reqID]
			if !ok {
				continue
			}
			delete(t.requests, reqID)
			if reqID != "" {
				if len(t.scoreTargets) >= maxLivePendingScoreTargets {
					clear(t.scoreTargets)
				}
				t.scoreTargets[reqID] = cid
			}
			if item := t.caseByID[cid]; item != nil {
				item["state"], item["finished_at"], item["error_category"] = stringField(data, "execution_state"), nullableString(utc), nullableString(stringField(data, "error_category"))
				resp := cmp.Or(stringField(data, "content"), strings.Join(t.partials[reqID], ""))
				delete(t.partials, reqID)
				delete(t.partialBytes, reqID)
				if resp != "" {
					item["response"] = resp
				} else {
					delete(item, "response")
				}
				if s, ok1 := jsonNumberFloat(data["t_send_ns"]); ok1 {
					if e, ok2 := jsonNumberFloat(data["t_terminal_ns"]); ok2 && e >= s {
						item["duration_ms"] = (e - s) / 1e6
					}
				}
			}
			t.progress["current_case_id"] = nil
		case "score":
			cid, ok := t.requests[reqID]
			if !ok {
				cid, ok = t.scoreTargets[reqID]
				delete(t.scoreTargets, reqID)
			}
			if item := t.caseByID[cid]; ok && item != nil {
				item["category"], item["quality_state"] = nullableString(stringField(data, "category")), nullableString(stringField(data, "quality_state"))
			}
		case "run_stopped":
			t.stopReason = stringField(data, "reason")
		}
	}
	done := 0
	for _, c := range cases {
		if st := stringField(c, "state"); st == "completed" || st == "failed" || st == "cancelled" || st == "invalid" {
			done++
		}
	}
	t.progress["cases"], t.progress["done"] = cases, done
}

func newLiveCaseRow(cid, state, startedAt, prompt, ref string) map[string]any {
	row := map[string]any{"case_id": cid, "plan_index": nil, "state": state, "category": nil, "quality_state": nil, "started_at": nullableString(startedAt), "finished_at": nil, "duration_ms": nil, "error_category": nil}
	if prompt != "" {
		row["prompt"] = prompt
	}
	if ref != "" {
		row["reference_answer"] = ref
	}
	return row
}

func (t *liveRunTailer) parseResources(rows []map[string]any) []map[string]any {
	points := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		metric := stringField(row, "metric_name")
		if !liveAllowedMetrics[metric] || (metric == "service_cpu_ticks" && stringField(row, "capture") != "periodic") {
			continue
		}
		sNS, ok1 := jsonNumberFloat(row["read_started_ns"])
		eNS, ok2 := jsonNumberFloat(row["read_finished_ns"])
		if !ok1 || !ok2 || sNS < 0 || eNS < sNS {
			continue
		}
		source := map[string]any{"metric": metric, "collector": stringField(row, "collector"), "name": stringField(row, "source"), "clock_id": stringField(row, "clock_id"), "unit": stringField(row, "unit"), "semantics": stringField(row, "semantics")}
		var val any
		if f, ok := jsonNumberFloat(row["value"]); ok {
			val = f
		}
		missing := stringField(row, "missing_reason")
		if metric == "service_cpu_ticks" {
			key := liveSourceKey{metric, stringField(row, "collector"), stringField(row, "source"), stringField(row, "clock_id"), stringField(row, "unit"), stringField(row, "semantics")}
			prev := t.cpuPrevious[key]
			if prev == nil && len(t.cpuPrevious) >= maxLiveSources {
				clear(t.cpuPrevious)
			}
			t.cpuPrevious[key] = row
			val, missing = computeLiveCPUPercent(row, prev, t.maxGapNS)
			source["metric"], source["unit"] = "service_cpu_percent", "%"
		}
		if missing != "" {
			val = nil
		}
		phase := stringField(row, "phase")
		if done, _ := t.progress["done"].(int); phase == "baseline" && t.stopReason == "" && t.progress["current_case_id"] == nil && done == 0 {
			if cp, _ := t.progress["phase"].(string); cp != "formal" && cp != "finalizing" {
				t.progress["phase"] = "baseline"
			}
		}
		seq, _ := jsonNumberInt(row["seq"])
		points = append(points, map[string]any{
			"source": source, "seq": seq, "utc": stringField(row, "utc"), "read_started_ns": int64(sNS), "read_finished_ns": int64(eNS),
			"phase": phase, "request_id": nullableString(stringField(row, "request_id")), "value": val, "missing_reason": nullableString(missing),
		})
	}
	return points
}

func computeLiveCPUPercent(cur, prev map[string]any, maxGapNS int64) (any, string) {
	if reason := stringField(cur, "missing_reason"); reason != "" {
		return nil, reason
	}
	if prev == nil || stringField(prev, "missing_reason") != "" || prev["value"] == nil {
		return nil, "baseline_required"
	}
	for _, k := range liveCPUMatchKeys {
		if cur[k] == nil || prev[k] == nil || fmt.Sprint(cur[k]) != fmt.Sprint(prev[k]) {
			return nil, "source_changed"
		}
	}
	var n [7]float64
	for i, v := range [7]any{cur["value"], prev["value"], cur["clock_ticks_per_second"], cur["read_started_ns"], cur["read_finished_ns"], prev["read_started_ns"], prev["read_finished_ns"]} {
		f, ok := jsonNumberFloat(v)
		if !ok {
			return nil, "invalid_counter"
		}
		n[i] = f
	}
	if n[2] <= 0 {
		return nil, "invalid_counter"
	}
	if n[4] < n[3] || n[6] < n[5] || n[3] < n[6] {
		return nil, "overlapping_counter_reads"
	}
	if n[0] < n[1] {
		return nil, "counter_reset"
	}
	rawCur, _ := cur["raw_cpu"].(map[string]any)
	rawPrev, _ := prev["raw_cpu"].(map[string]any)
	for _, k := range []string{"user_ticks", "system_ticks"} {
		c, ok1 := jsonNumberFloat(rawCur[k])
		p, ok2 := jsonNumberFloat(rawPrev[k])
		if !ok1 || !ok2 {
			return nil, "invalid_counter"
		}
		if c < p {
			return nil, "counter_reset"
		}
	}
	if deltaNS := (n[3] + n[4] - n[5] - n[6]) / 2.0; deltaNS <= 0 || deltaNS > float64(maxGapNS) {
		return nil, "sampling_gap"
	} else {
		return (n[0] - n[1]) / n[2] / (deltaNS / 1e9) * 100.0, ""
	}
}

func appendRollingResources(existing, newPoints []map[string]any) []map[string]any {
	combined := append(slices.Clone(existing), newPoints...)
	counts, keep, kept := map[liveSourceKey]int{}, make([]bool, len(combined)), 0
	for i := len(combined) - 1; i >= 0; i-- {
		src, _ := combined[i]["source"].(map[string]any)
		key := liveSourceKey{stringField(src, "metric"), stringField(src, "collector"), stringField(src, "name"), stringField(src, "clock_id"), stringField(src, "unit"), stringField(src, "semantics")}
		if c, seen := counts[key]; (seen || len(counts) < maxLiveSources) && c < liveResourceWindow {
			counts[key], keep[i], kept = c+1, true, kept+1
		}
	}
	out := make([]map[string]any, 0, kept)
	for i, pt := range combined {
		if keep[i] {
			out = append(out, pt)
		}
	}
	return out
}

func (m *JobManager) startJobLiveTracker(jobID string, record map[string]any, recordMu *sync.Mutex, rollingResources *[]map[string]any) (*evidence.LiveEventEmitter, func()) {
	type queuedLiveEvent struct {
		eventType string
		payload   map[string]any
	}
	var queueMu sync.Mutex
	var queue []queuedLiveEvent
	var lastEventSeq, lastMemSeq int
	var tailer *liveRunTailer
	emitter := evidence.NewLiveEventEmitter(func(eventType string, payload map[string]any) {
		if eventType != "run_created" && eventType != "trial_event" && eventType != "memory_sample" {
			return
		}
		queueMu.Lock()
		if len(queue) < maxLiveCoalesceQueue {
			queue = append(queue, queuedLiveEvent{eventType, payload})
		} else if eventType != "memory_sample" {
			queue = append(queue[1:], queuedLiveEvent{eventType, payload})
		}
		queueMu.Unlock()
	})
	emitter.SetWorkerMode(true)
	flush := func() {
		queueMu.Lock()
		items := queue
		queue = nil
		queueMu.Unlock()
		var evBatch, memBatch []map[string]any
		applyPending := func() {
			if tailer == nil || (len(evBatch) == 0 && len(memBatch) == 0) {
				return
			}
			if changed, prog, pts := tailer.applyLiveBatch(evBatch, memBatch); changed {
				recordMu.Lock()
				if len(pts) > 0 && rollingResources != nil {
					*rollingResources = appendRollingResources(*rollingResources, pts)
					record["resources"] = *rollingResources
				}
				record["progress"] = prog
				_ = m.saveJobRecord(jobID, record)
				recordMu.Unlock()
				m.emitJobEvent(remote.EventJobProgress, map[string]any{"job_id": jobID, "task_id": jobID, "run_id": tailer.runID, "progress": prog, "resources": pts})
			}
			evBatch, memBatch = nil, nil
		}
		for _, item := range items {
			if item.eventType == "run_created" {
				if rp := stringField(item.payload, "run_path"); rp != "" && (tailer == nil || tailer.runDir != rp) {
					applyPending()
					tailer, lastEventSeq, lastMemSeq = newLiveRunTailer(rp), 0, 0
					recordMu.Lock()
					record["run_id"], record["run_path"] = filepath.Base(rp), rp
					recordMu.Unlock()
				}
				continue
			}
			row, ok := item.payload["row"].(map[string]any)
			if !ok || tailer == nil {
				continue
			}
			lastSeq, batch := &lastMemSeq, &memBatch
			if item.eventType == "trial_event" {
				lastSeq, batch = &lastEventSeq, &evBatch
			}
			if seq, okSeq := jsonNumberInt(row["seq"]); okSeq && seq > 0 {
				if seq <= *lastSeq {
					continue
				}
				*lastSeq = seq
			}
			*batch = append(*batch, row)
		}
		applyPending()
	}
	stopCh, doneCh := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(doneCh)
		for ticker := time.NewTicker(liveCoalesceInterval); ; {
			select {
			case <-stopCh:
				ticker.Stop()
				return
			case <-ticker.C:
				flush()
			}
		}
	}()
	var stopOnce sync.Once
	return emitter, func() { stopOnce.Do(func() { close(stopCh); <-doneCh; flush() }) }
}
