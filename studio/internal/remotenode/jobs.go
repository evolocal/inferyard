package remotenode

import (
	"bytes"
	"context"
	"encoding/json"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"inferyard/internal/evidence"
	rt "inferyard/internal/runtime"
	"inferyard/studio/internal/remote"
)

const (
	jobsDirName             = "jobs"
	jobFileName             = "job.json"
	cancelMarkerFileName    = "cancel.json"
	speedResultFileName     = "context_speed_result.json"
	defaultJobDrainTimeout  = 30 * time.Second
	maxDrainTimeoutSeconds  = int64(math.MaxInt64 / time.Second)
	forceCancelCleanupLimit = 5 * time.Second
)

type preparedJobItem struct {
	JobID  string         `json:"job_id"`
	Record map[string]any `json:"record"`
	Params map[string]any `json:"params"`
}

type preparedJobsResponse struct {
	Batch bool              `json:"batch"`
	Jobs  []preparedJobItem `json:"jobs"`
}

type activeJobEntry struct {
	jobID     string
	params    map[string]any
	done      chan struct{}
	mu        sync.Mutex
	started   bool
	cancelled bool
	cancel    context.CancelFunc
}

// JobManager owns node-local benchmark job state, FIFO execution exclusivity,
// cooperative cancellation, and pure-Go in-process job execution.
type JobManager struct {
	stateDir       string
	dbRef          *agentDBRef
	services       *ServiceManager
	tunnels        *tunnelTracker
	onEvent                   func(remote.ControlV2Frame)
	execStandardFn            func(ctx context.Context, req preparedCommandRequest) rt.RunResult
	execStandardWithEmitterFn func(ctx context.Context, req preparedCommandRequest, emitter *evidence.LiveEventEmitter) rt.RunResult

	assetOpMu *sync.RWMutex
	prepareMu sync.Mutex
	mu        sync.Mutex
	closed    bool
	running   bool
	queue     []*activeJobEntry
	active    map[string]*activeJobEntry
	loopDone  chan struct{}
}

func newJobManager(
	stateDir string,
	services *ServiceManager,
	tunnels *tunnelTracker,
	onEvent func(remote.ControlV2Frame),
) *JobManager {
	var ref *agentDBRef
	if services != nil && services.receipts != nil {
		ref = services.receipts.dbRef
	}
	return &JobManager{
		stateDir: stateDir,
		dbRef:    ref,
		services: services,
		tunnels:  tunnels,
		onEvent:  onEvent,
		active:   make(map[string]*activeJobEntry),
	}
}

// HasActive reports whether any job is queued/running in memory or marked active in remote-agent.db.
func (m *JobManager) HasActive() bool {
	m.mu.Lock()
	hasInMem := len(m.active) > 0
	m.mu.Unlock()
	return hasInMem || hasActiveJobsOnDiskWithRef(m.dbRef, m.stateDir)
}

func (m *JobManager) isExecBusy() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running || len(m.queue) > 0
}

// Close cancels queued jobs, cancels any running in-process job, and waits for exit.
func (m *JobManager) Close() {
	m.mu.Lock()
	m.closed = true
	loopDone := m.loopDone
	queued := append([]*activeJobEntry(nil), m.queue...)
	m.queue = nil
	for _, q := range queued {
		m.finishEntryLocked(q)
	}
	running := make([]*activeJobEntry, 0, len(m.active))
	for _, entry := range m.active {
		running = append(running, entry)
	}
	m.mu.Unlock()

	for _, q := range queued {
		q.mu.Lock()
		q.cancelled = true
		q.mu.Unlock()
		m.ensureTerminalJobState(q.jobID, true, "")
	}
	for _, entry := range running {
		entry.mu.Lock()
		entry.cancelled = true
		cancelFn := entry.cancel
		entry.mu.Unlock()
		if cancelFn != nil {
			cancelFn()
		}
	}
	if loopDone != nil {
		<-loopDone
	}
}

// List reads all persisted job records from remote-agent.db in sorted job_id order.
func (m *JobManager) List() []map[string]any {
	var rows []remoteJobRow
	queriedDB := false
	_ = withAgentDB(m.dbRef, m.stateDir, false, func(db *agentDB) error {
		if db == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		ensureLegacyJobsMigrated(ctx, db, m.stateDir)
		list, err := db.ListRemoteJobs(ctx)
		if err == nil {
			rows = list
			queriedDB = true
		}
		return nil
	})
	if !queriedDB {
		rows = scanLegacyDiskJobs(m.stateDir)
		if len(rows) > 0 {
			_ = withAgentDB(m.dbRef, m.stateDir, true, func(db *agentDB) error {
				if db == nil {
					return nil
				}
				ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
				defer cancel()
				return db.ImportRemoteJobsIfAbsent(ctx, rows, kvKeyMigratedJobs)
			})
		}
	}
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

// Progress returns the latest job record with cancel_requested reflected from remote-agent.db.
func (m *JobManager) Progress(jobID string) (map[string]any, *remote.RPCError) {
	if !validServiceID(jobID) {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "unknown job_id"}
	}
	row, ok := m.getJobRow(jobID)
	if !ok {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "unknown job_id"}
	}
	rec := decodeNormalizedJobJSON([]byte(row.JobJSON))
	if rec == nil {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "unknown job_id"}
	}
	rec["cancel_requested"] = row.CancelRequested
	return rec, nil
}

// SpeedResult reads the persisted context_speed result from remote-agent.db
// (falling back to legacy jobs/<jid>/context_speed_result.json if present).
func (m *JobManager) SpeedResult(jobID string) (map[string]any, *remote.RPCError) {
	if !validServiceID(jobID) {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "unknown job_id"}
	}
	row, ok := m.getJobRow(jobID)
	if !ok {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "unknown job_id"}
	}
	if strings.TrimSpace(row.ContextSpeedResultJSON) != "" {
		dec := json.NewDecoder(bytes.NewReader([]byte(row.ContextSpeedResultJSON)))
		dec.UseNumber()
		var doc map[string]any
		if err := dec.Decode(&doc); err != nil || doc == nil {
			return nil, &remote.RPCError{Code: "operation_failed", Message: "failed to read context_speed_result"}
		}
		return doc, nil
	}
	resPath := filepath.Join(m.stateDir, jobsDirName, jobID, speedResultFileName)
	if !isPlainRegularFile(resPath) {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "context_speed_result_not_ready"}
	}
	doc, err := readExistingJSONMap(resPath)
	if err != nil || doc == nil {
		return nil, &remote.RPCError{Code: "operation_failed", Message: "failed to read context_speed_result.json"}
	}
	return doc, nil
}

// Start validates params and allocates initial job records in-process,
// then enqueues them on Go's serial FIFO worker queue.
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
		return nil, &remote.RPCError{Code: "operation_failed", Message: "job manager is closed"}
	}
	prep, rpcErr := m.prepareJobs(ctx, params)
	if rpcErr != nil {
		return nil, rpcErr
	}
	if len(prep.Jobs) == 0 {
		return nil, &remote.RPCError{Code: "operation_failed", Message: "invalid job prepare response"}
	}
	records := make([]map[string]any, 0, len(prep.Jobs))
	for _, item := range prep.Jobs {
		m.enqueuePreparedJob(item)
		m.emitJobEvent(remote.EventJobUpdated, item.Record)
		records = append(records, item.Record)
	}
	if prep.Batch {
		return map[string]any{"jobs": records}, nil
	}
	return records[0], nil
}

func (m *JobManager) enqueuePreparedJob(item preparedJobItem) {
	entry := &activeJobEntry{
		jobID:  item.JobID,
		params: cloneMapShallow(item.Params),
		done:   make(chan struct{}),
	}
	m.mu.Lock()
	if m.closed {
		close(entry.done)
		m.mu.Unlock()
		return
	}
	m.active[item.JobID] = entry
	m.queue = append(m.queue, entry)
	if !m.running {
		m.running = true
		doneCh := make(chan struct{})
		m.loopDone = doneCh
		go m.runQueueLoop(doneCh)
	}
	m.mu.Unlock()
}

// Cancel marks cancel_requested=1 in remote-agent.db and cancels the active job via context.CancelFunc.
func (m *JobManager) Cancel(params map[string]any) (map[string]any, *remote.RPCError) {
	jobID, ok := params["job_id"].(string)
	if !ok || strings.TrimSpace(jobID) == "" {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "job_id is required"}
	}
	rec, rpcErr := m.requireJobRecord(jobID)
	if rpcErr != nil {
		return nil, rpcErr
	}
	force, _ := params["force"].(bool)
	drainTimeout := defaultJobDrainTimeout
	if rawDrain, exists := params["drain_timeout_seconds"]; exists && rawDrain != nil {
		drainTimeout = parseDrainTimeout(rawDrain)
	}
	_ = m.markJobCancelRequested(jobID)

	m.mu.Lock()
	entry := m.active[jobID]
	m.mu.Unlock()
	if entry == nil {
		if row, ok := m.getJobRow(jobID); ok {
			if fresh := decodeNormalizedJobJSON([]byte(row.JobJSON)); fresh != nil {
				fresh["cancel_requested"] = row.CancelRequested
				return fresh, nil
			}
		}
		rec["cancel_requested"] = true
		return rec, nil
	}
	return m.cancelActiveEntry(entry, force, drainTimeout)
}

func (m *JobManager) cancelActiveEntry(
	entry *activeJobEntry, force bool, drainTimeout time.Duration,
) (map[string]any, *remote.RPCError) {
	entry.mu.Lock()
	entry.cancelled = true
	started := entry.started
	cancelFn := entry.cancel
	entry.mu.Unlock()

	if !started {
		m.removeQueuedEntry(entry.jobID)
		return m.finalizeCancelledRecord(entry.jobID, force, false), nil
	}
	if cancelFn != nil {
		cancelFn()
	}
	waitTimeout := drainTimeout
	if force && waitTimeout > forceCancelCleanupLimit {
		waitTimeout = forceCancelCleanupLimit
	}
	timedOut := false
	timer := time.NewTimer(waitTimeout)
	select {
	case <-entry.done:
		timer.Stop()
	case <-timer.C:
		timedOut = true
		entry.mu.Lock()
		cancelFn = entry.cancel
		entry.mu.Unlock()
		if cancelFn != nil {
			cancelFn()
		}
		select {
		case <-entry.done:
		case <-time.After(forceCancelCleanupLimit):
		}
	}
	return m.finalizeCancelledRecord(entry.jobID, force, timedOut), nil
}

func (m *JobManager) removeQueuedEntry(jobID string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if entry, ok := m.active[jobID]; ok {
		delete(m.active, jobID)
		select {
		case <-entry.done:
		default:
			close(entry.done)
		}
	}
	filtered := m.queue[:0]
	for _, item := range m.queue {
		if item.jobID != jobID {
			filtered = append(filtered, item)
		}
	}
	m.queue = filtered
}

func (m *JobManager) finalizeCancelledRecord(jobID string, force, timedOut bool) map[string]any {
	rec := m.readNormalizedJob(jobID)
	if rec == nil {
		rec = map[string]any{"job_id": jobID, "task_id": jobID}
	}
	state := normalizedJobState(rec)
	if !isActiveJobState(state) {
		if row, ok := m.getJobRow(jobID); ok {
			rec["cancel_requested"] = row.CancelRequested
		} else {
			rec["cancel_requested"] = true
		}
		return rec
	}
	if force {
		rec["forced_termination_reason"] = "forced_cancel"
	} else if timedOut {
		rec["forced_termination_reason"] = "cooperative_drain_timeout"
	}
	rec["state"] = "cancelled"
	rec["status"] = "cancelled"
	rec["code"] = 130
	if stringField(rec, "finished_at") == "" {
		rec["finished_at"] = time.Now().UTC().Format(time.RFC3339)
	}
	rec["cancel_requested"] = true
	rec["cancel_completed_at"] = float64(time.Now().UnixNano()) / 1e9
	persisted := m.persistJobRecord(jobID, rec)
	m.emitJobEvent(remote.EventJobUpdated, persisted)
	return persisted
}

func (m *JobManager) requireJobRecord(jobID string) (map[string]any, *remote.RPCError) {
	if !validServiceID(jobID) {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "unknown job_id"}
	}
	rec := m.readNormalizedJob(jobID)
	if rec == nil {
		return nil, &remote.RPCError{Code: "invalid_params", Message: "unknown job_id"}
	}
	return rec, nil
}

func (m *JobManager) getJobRow(jobID string) (remoteJobRow, bool) {
	var row remoteJobRow
	found := false
	_ = withAgentDB(m.dbRef, m.stateDir, false, func(db *agentDB) error {
		if db == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		ensureLegacyJobsMigrated(ctx, db, m.stateDir)
		r, ok, err := db.GetRemoteJob(ctx, jobID)
		if err == nil && ok {
			row = r
			found = true
		}
		return nil
	})
	if found {
		return row, true
	}
	// Targeted fallback for a legacy jobs/<id>/job.json file.
	legacyRow, ok := readLegacyDiskJobRow(m.stateDir, jobID)
	if !ok {
		return remoteJobRow{}, false
	}
	_ = withAgentDB(m.dbRef, m.stateDir, true, func(db *agentDB) error {
		if db == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		return db.ImportRemoteJobsIfAbsent(ctx, []remoteJobRow{legacyRow}, "")
	})
	return legacyRow, true
}

func parseDrainTimeout(raw any) time.Duration {
	f, okNum := jsonNumberFloat(raw)
	if !okNum || math.IsNaN(f) || f < 0 {
		return defaultJobDrainTimeout
	}
	if math.IsInf(f, 1) || f >= float64(maxDrainTimeoutSeconds) {
		return time.Duration(maxDrainTimeoutSeconds) * time.Second
	}
	return time.Duration(f * float64(time.Second))
}

func (m *JobManager) hasJob(jobID string) (bool, error) {
	if !validServiceID(jobID) {
		return false, nil
	}
	exists := false
	err := withAgentDB(m.dbRef, m.stateDir, false, func(db *agentDB) error {
		if db == nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		ensureLegacyJobsMigrated(ctx, db, m.stateDir)
		ok, qErr := db.HasRemoteJob(ctx, jobID)
		if qErr != nil {
			return qErr
		}
		exists = ok
		return nil
	})
	return exists, err
}

func (m *JobManager) isJobCancelRequested(jobID string) bool {
	m.mu.Lock()
	entry := m.active[jobID]
	m.mu.Unlock()
	if entry != nil {
		entry.mu.Lock()
		cancelled := entry.cancelled
		entry.mu.Unlock()
		if cancelled {
			return true
		}
	}
	if row, ok := m.getJobRow(jobID); ok && row.CancelRequested {
		return true
	}
	return false
}

func (m *JobManager) markJobCancelRequested(jobID string) error {
	return withAgentDB(m.dbRef, m.stateDir, true, func(db *agentDB) error {
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		return db.MarkRemoteJobCancelRequested(ctx, jobID)
	})
}

func (m *JobManager) saveJobSpeedResult(jobID string, details map[string]any) error {
	raw, err := json.Marshal(details)
	if err != nil {
		return err
	}
	return withAgentDB(m.dbRef, m.stateDir, true, func(db *agentDB) error {
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		return db.SetRemoteJobSpeedResult(ctx, jobID, string(raw))
	})
}

func decodeNormalizedJobJSON(raw []byte) map[string]any {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil || doc == nil {
		return nil
	}
	if stringField(doc, "job_id") == "" {
		return nil
	}
	if stringField(doc, "task_id") == "" {
		doc["task_id"] = doc["job_id"]
	}
	st := normalizedJobState(doc)
	doc["state"] = st
	doc["status"] = st
	if errStr, ok := doc["error"].(string); ok {
		doc["error"] = map[string]any{"code": "job_failed", "message": errStr, "limitations": []string{}}
	}
	return doc
}

func (m *JobManager) readNormalizedJob(jobID string) map[string]any {
	row, ok := m.getJobRow(jobID)
	if !ok {
		return nil
	}
	return decodeNormalizedJobJSON([]byte(row.JobJSON))
}

func (m *JobManager) saveJobRecord(jobID string, rec map[string]any) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	st := normalizedJobState(rec)
	cancelReq, _ := rec["cancel_requested"].(bool)
	return withAgentDB(m.dbRef, m.stateDir, true, func(db *agentDB) error {
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		return db.UpsertRemoteJob(ctx, jobID, st, cancelReq, string(raw))
	})
}

func (m *JobManager) saveJobRecordsBatch(entries []preparedStandardJob) error {
	rows := make([]remoteJobRow, 0, len(entries))
	for _, entry := range entries {
		raw, err := json.Marshal(entry.record)
		if err != nil {
			return err
		}
		cancelReq, _ := entry.record["cancel_requested"].(bool)
		rows = append(rows, remoteJobRow{
			JobID:           entry.jobID,
			State:           normalizedJobState(entry.record),
			CancelRequested: cancelReq,
			JobJSON:         string(raw),
		})
	}
	return withAgentDB(m.dbRef, m.stateDir, true, func(db *agentDB) error {
		ctx, cancel := context.WithTimeout(context.Background(), agentDBTimeout)
		defer cancel()
		return db.UpsertRemoteJobsBatch(ctx, rows)
	})
}

func (m *JobManager) persistJobRecord(jobID string, rec map[string]any) map[string]any {
	_ = m.saveJobRecord(jobID, rec)
	if !isActiveJobState(normalizedJobState(rec)) {
		if row, ok := m.getJobRow(jobID); ok {
			if fresh := decodeNormalizedJobJSON([]byte(row.JobJSON)); fresh != nil {
				fresh["cancel_requested"] = row.CancelRequested
				return fresh
			}
		}
	}
	return cloneMapShallow(rec)
}

func replaceMapContents(dst, src map[string]any) {
	clear(dst)
	for k, v := range src {
		dst[k] = v
	}
}

func (m *JobManager) emitJobEvent(eventName string, payload map[string]any) {
	if m.onEvent == nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	m.onEvent(remote.ControlV2Frame{
		Type:  remote.ControlV2FrameEvent,
		Event: eventName,
		Data:  raw,
	})
}
