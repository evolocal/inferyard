package evidence

import (
	"bufio"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"inferyard/internal/contracts/canonicaljson"
)

const (
	defaultJournalFlushInterval = 500 * time.Millisecond
	journalLogBufferSize        = 64 * 1024
	StderrEventsEnv             = "INFERYARD_STDERR_EVENTS"
	EventStderrPrefix           = "\x1eINFERYARD_EVENT:"
)

var (
	defaultMonoOrigin = time.Now()
	defaultMonoBaseNS = max(defaultMonoOrigin.UnixNano(), int64(1_000_000_000))
	layout2CoreLogs   = []string{"observations.jsonl", "request-bodies.jsonl", "events.jsonl", "memory.jsonl", "environment.jsonl", "schedule.jsonl"}
	immediateSyncEv   = map[string]bool{"request_started": true, "request_finished": true, "score": true, "run_stopped": true}
	validSampleUnits  = map[string]string{
		"system_mem_available": "bytes", "service_rss": "bytes", "service_gpu_memory": "bytes",
		"service_cpu_ticks": "ticks", "system_swap_in": "pages", "system_swap_out": "pages",
		"temperature": "celsius", "frequency": "Hz",
	}
)

func MonotonicNS() int64 {
	return defaultMonoBaseNS + max(time.Since(defaultMonoOrigin).Nanoseconds(), 0)
}

// --- Live Event Emitter ---

type LiveEventHandler func(eventType string, payload map[string]any)

type LiveEventEmitter struct {
	mu                    sync.Mutex
	handler               LiveEventHandler
	workerMode, envStderr bool
	active                atomic.Bool
}

func NewLiveEventEmitter(handler LiveEventHandler) *LiveEventEmitter {
	e := &LiveEventEmitter{handler: handler, envStderr: os.Getenv(StderrEventsEnv) == "1"}
	e.active.Store(handler != nil || e.envStderr)
	return e
}

func (e *LiveEventEmitter) SetWorkerMode(w bool) {
	if e != nil {
		e.mu.Lock()
		e.workerMode = w
		e.active.Store(e.handler != nil || (!w && e.envStderr))
		e.mu.Unlock()
	}
}

func (e *LiveEventEmitter) Emit(eventType string, payload map[string]any) {
	if e != nil && e.active.Load() {
		e.emitPrebuilt(eventType, deepCopyMap(payload))
	}
}

func (e *LiveEventEmitter) emitPrebuilt(eventType string, env map[string]any) {
	if e == nil || !e.active.Load() {
		return
	}
	if env == nil {
		env = map[string]any{}
	}
	if eventType == "" {
		eventType = strAt(env, "kind")
	} else {
		env["kind"] = eventType
	}
	e.mu.Lock()
	if h := e.handler; h != nil {
		e.mu.Unlock()
		h(eventType, env)
		return
	}
	if !e.workerMode && e.envStderr {
		if encoded, err := canonicaljson.Marshal(env, canonicaljson.Options{}); err == nil {
			_, _ = os.Stderr.Write(append(append([]byte(EventStderrPrefix), encoded...), '\n'))
		}
	}
	e.mu.Unlock()
}

// --- TrialJournal ---

// JournalRedactor decouples evidence redaction from internal/redaction (nil = pass-through).
type JournalRedactor interface {
	Text(string) string
	Clean(any) any
	ContainsSecret(any) bool
	Changed() bool
}

type TrialJournalOptions struct {
	OutputRoot, RunDir, RunID                                 string
	RunMeta, Plan, Selection, Config, Bundle                  map[string]any
	ConfigSourceBytes                                         []byte
	ConfigSourceMediaType, ConfigSourceMissingReason, ClockID string
	Redactor                                                  JournalRedactor
	LiveEvents                                                *LiveEventEmitter
	FlushInterval                                             time.Duration
	Now                                                       func() time.Time
	MonotonicNS                                               func() int64
	SkipSyncForTesting                                        bool
}

type TrialSealOptions struct{ EngineObservation, Extra map[string]any }

type logStream struct {
	file *os.File
	buf  *bufio.Writer
}
type observationSlot struct{ kind, stage, key string }
type preparedRequestState struct {
	phase, messagesSHA256 string
	ordinal               int64
}

type TrialJournal struct {
	mu                                           sync.Mutex
	dir, runID, experimentID, trialID            string
	kind, executionMode, adapter, clockID        string
	idsTrusted, skipSync, sealed, closed         bool
	redactor                                     JournalRedactor
	liveEvents                                   *LiveEventEmitter
	flushInterval                                time.Duration
	nowFn                                        func() time.Time
	monoFn                                       func() int64
	lastMonoNS, lastFlushNS                      int64
	obsSeq, preparedOrdinal, eventSeq, memorySeq int64
	logs                                         map[string]*logStream
	pendingSync                                  map[string]bool
	obsSlots                                     map[observationSlot]string
	preparedRequests                             map[string]preparedRequestState
	writeErr                                     error
}

func OpenTrialJournal(opts TrialJournalOptions) (*TrialJournal, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	runID := strOrDefault(opts.RunID, strAt(opts.RunMeta, "run_id"))
	if runID == "" {
		s, err := randomHex32()
		if err != nil {
			return nil, NewEvidenceError("invalid_run_id")
		}
		runID = nowFn().UTC().Format("20060102T150405Z-") + s
	}
	if !isValidRunID(runID) {
		return nil, NewEvidenceError("invalid_run_id")
	}
	inputs, runDoc, cfgDoc, err := buildFrozenInputs(runID, opts)
	if err != nil {
		return nil, err
	}
	expID, trialID := strAt(runDoc, "experiment_id"), strAt(runDoc, "trial_id")
	if !isIdentifier(expID) || !isIdentifier(trialID) {
		return nil, NewEvidenceError("invalid_inputs_container")
	}
	clockID := opts.ClockID
	if clockID == "" {
		s, err := randomHex32()
		if err != nil {
			return nil, NewEvidenceError("evidence_append_failed")
		}
		clockID = "clock-" + s
	}
	if !isIdentifier(clockID) {
		return nil, NewEvidenceError("invalid_event")
	}
	inputsBytes, err := canonicaljson.MarshalCompact(inputs)
	if err != nil {
		return nil, NewEvidenceError("invalid_inputs_container")
	}
	runDir, err := resolveAndCreateRunDir(opts, runID)
	if err != nil {
		return nil, err
	}
	fi, live := opts.FlushInterval, opts.LiveEvents
	if fi <= 0 {
		fi = defaultJournalFlushInterval
	}
	if live == nil {
		live = NewLiveEventEmitter(nil)
	}
	idsTrusted := !redactorActive(opts.Redactor) || (opts.Redactor.Text(runID) == runID &&
		opts.Redactor.Text(expID) == expID && opts.Redactor.Text(trialID) == trialID && opts.Redactor.Text(clockID) == clockID)
	j := &TrialJournal{
		dir: runDir, runID: runID, experimentID: expID, trialID: trialID,
		kind: strOrDefault(strAt(runDoc, "kind"), "run"), executionMode: strOrDefault(strAt(runDoc, "execution_mode"), "experiment"),
		adapter: strAt(mapAt(cfgDoc, "engine"), "adapter"), clockID: clockID, idsTrusted: idsTrusted,
		redactor: opts.Redactor, liveEvents: live, flushInterval: fi, nowFn: nowFn, monoFn: opts.MonotonicNS,
		skipSync: opts.SkipSyncForTesting, logs: make(map[string]*logStream, 9), pendingSync: make(map[string]bool, 9),
		obsSlots: map[observationSlot]string{}, preparedRequests: map[string]preparedRequestState{},
	}
	j.lastFlushNS = j.monotonicNSLocked()
	inputsPath, err := LocalFile(runDir, "inputs.json")
	if err == nil {
		err = atomicBytesWithOptions(inputsPath, inputsBytes, false, !j.skipSync)
	}
	if err != nil {
		return nil, err
	}
	if err := j.openLogsLocked(layout2CoreLogs); err != nil {
		_ = j.closeLogsLocked()
		return nil, err
	}
	j.liveEvents.emitPrebuilt("run_created", map[string]any{"kind": "run_created", "run_id": j.runID, "run_path": j.dir})
	return j, nil
}

func (j *TrialJournal) Dir() string     { return j.dir }
func (j *TrialJournal) RunID() string   { return j.runID }
func (j *TrialJournal) ClockID() string { return j.clockID }
func (j *TrialJournal) Sealed() bool    { j.mu.Lock(); defer j.mu.Unlock(); return j.sealed }
func (j *TrialJournal) AppendEnvironment(s map[string]any) error {
	return j.appendObsLog("environment.jsonl", s, false)
}
func (j *TrialJournal) AppendSchedule(s map[string]any) error {
	return j.appendObsLog("schedule.jsonl", s, false)
}
func (j *TrialJournal) AppendExternalCPU(s map[string]any) error {
	return j.appendObsLog("external-cpu.jsonl", s, true)
}
func (j *TrialJournal) AppendRequestEnvironment(s map[string]any) error {
	return j.appendObsLog("request-environment.jsonl", s, true)
}
func (j *TrialJournal) AppendSafetyCheck(s map[string]any) error {
	return j.appendObsLog("safety-checks.jsonl", s, true)
}
func (j *TrialJournal) Flush(sync bool) error {
	return j.withWritable(func() error { return j.flushLocked(sync) })
}
func (j *TrialJournal) FlushDue() error {
	return j.withWritable(func() error { return j.flushDueLocked() })
}
func (j *TrialJournal) fail(code string) error { return j.setErr(NewEvidenceError(code)) }
func (j *TrialJournal) setErr(err error) error { j.writeErr = err; return err }

func (j *TrialJournal) withWritable(fn func() error) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	switch {
	case j.sealed:
		return NewEvidenceError("sealed_run")
	case j.writeErr != nil:
		return j.writeErr
	case j.closed:
		return NewEvidenceError("evidence_append_failed")
	default:
		return fn()
	}
}

func (j *TrialJournal) EmitLiveDelta(eventType, phase, reqID string, data map[string]any, monoNS int64) {
	if j != nil && j.liveEvents.active.Load() {
		j.liveEvents.emitPrebuilt("trial_event", map[string]any{
			"kind": "trial_event", "run_id": j.runID,
			"row": map[string]any{
				"schema_version": SchemaVersion, "run_id": j.runID, "experiment_id": j.experimentID,
				"trial_id": j.trialID, "seq": int64(0), "phase": phase, "request_id": nilIfEmpty(reqID),
				"monotonic_ns": monoNS, "clock_id": j.clockID, "event_type": eventType, "data": data,
			},
		})
	}
}

func (j *TrialJournal) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.closed {
		return nil
	}
	failed := j.writeErr != nil
	var flushErr error
	if !failed && !j.sealed {
		flushErr = j.flushLocked(true)
	}
	closeErr := j.closeLogsLocked()
	if !failed && flushErr != nil {
		return flushErr
	}
	if !failed && closeErr != nil {
		return j.fail("evidence_flush_failed")
	}
	return nil
}

func (j *TrialJournal) HasObservation(kind, stage, key string) (bool, error) {
	if err := ValidateObservationQuery(kind, stage, key); err != nil {
		return false, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if stage == "" && MultiStageObservations[kind] {
		for s := range j.obsSlots {
			if s.kind == kind && s.key == key {
				return true, nil
			}
		}
		return false, nil
	}
	saved, ok := j.obsSlots[observationSlot{kind, map[bool]string{true: stage}[MultiStageObservations[kind]], key}]
	return ok && (stage == "" || saved == stage), nil
}

func (j *TrialJournal) Observe(kind, stage, key string, payload map[string]any) error {
	return j.withWritable(func() error {
		if payload == nil || !slices.Contains(ObservationStages[kind], stage) {
			return NewEvidenceError("invalid_observation_record")
		}
		cleaned := cleanMap(j.redactor, payload)
		payloadSHA, err := canonicaljson.Digest(cleaned, true)
		if err != nil {
			return NewEvidenceError("invalid_observation_record")
		}
		seq := j.obsSeq + 1
		row := map[string]any{
			"schema_version": SchemaVersion, "evidence_layout_version": LayoutVersionV2,
			"run_id": j.runID, "trial_id": j.trialID, "seq": seq, "kind": kind, "stage": stage, "key": nilIfEmpty(key),
			"clock_id": j.clockID, "monotonic_ns": j.monotonicNSLocked(), "utc": formatUTC(j.nowFn()),
			"payload": cleaned, "payload_sha256": payloadSHA,
		}
		if _, err := validateObservationRecordWithTrustedIDs(row, true, j.idsTrusted); err != nil {
			return err
		}
		if kind == "service_properties" && stage != map[bool]string{false: "post_idle", true: "pre_idle"}[ObservesBeforeIdle(j.adapter)] {
			return NewEvidenceError("service_properties_stage_mismatch")
		}
		slot := observationSlot{kind, map[bool]string{true: stage}[MultiStageObservations[kind]], key}
		if _, dup := j.obsSlots[slot]; dup {
			return NewEvidenceError("duplicate_observation_slot")
		}
		if err := j.marshalAppendLocked("observations.jsonl", row, false, "invalid_observation_record"); err != nil {
			return err
		}
		j.obsSlots[slot], j.obsSeq = stage, seq
		return nil
	})
}

func (j *TrialJournal) PrepareRequest(record map[string]any) error {
	return j.withWritable(func() error {
		body, bodyOk := asMap(record["body"])
		if !bodyOk || (record["run_id"] != nil && record["run_id"] != j.runID) || (record["trial_id"] != nil && record["trial_id"] != j.trialID) {
			return NewEvidenceError("invalid_prepared_request")
		}
		reqID, phase, ordinal := strAt(record, "request_id"), strAt(record, "phase"), j.preparedOrdinal+1
		if rawOrd := record["ordinal"]; rawOrd != nil {
			ord, ok := asPosInt(rawOrd)
			if !ok {
				return NewEvidenceError("invalid_prepared_request")
			}
			ordinal = ord
		}
		cleanedBody := cleanMap(j.redactor, body)
		bodySHA, e1 := canonicaljson.Digest(cleanedBody, true)
		msgDigest, e2 := canonicaljson.Digest(cleanedBody["messages"], true)
		if firstErr(e1, e2) != nil {
			return NewEvidenceError("invalid_prepared_request")
		}
		row := map[string]any{
			"schema_version": SchemaVersion, "evidence_layout_version": LayoutVersionV2,
			"run_id": j.runID, "trial_id": j.trialID, "request_id": reqID,
			"phase": phase, "ordinal": ordinal, "body": cleanedBody, "body_sha256": bodySHA,
		}
		if _, err := validatePreparedRequestRecord(row); err != nil {
			return err
		}
		if _, dup := j.preparedRequests[reqID]; dup || ordinal <= j.preparedOrdinal {
			return NewEvidenceError("duplicate_or_misordered_prepared_request")
		}
		if err := j.marshalAppendLocked("request-bodies.jsonl", row, true, "invalid_prepared_request"); err != nil {
			return err
		}
		j.preparedRequests[reqID], j.preparedOrdinal = preparedRequestState{phase, msgDigest, ordinal}, ordinal
		return nil
	})
}

func (j *TrialJournal) AppendEvent(event map[string]any) error {
	var cleaned map[string]any
	var liveActive bool
	err := j.withWritable(func() error {
		data, dataOk := asMap(event["data"])
		if !dataOk {
			return NewEvidenceError("invalid_event")
		}
		evType, phase := strAt(event, "event_type"), strAt(event, "phase")
		if evType == "request_started" {
			if err := j.checkPreparedStartLocked(phase, strAt(event, "request_id"), mapAt(data, "body")); err != nil {
				return err
			}
		}
		seq, mono := j.eventSeq+1, j.monotonicNSLocked()
		if rawSeq := event["seq"]; rawSeq != nil {
			if got, ok := asPosInt(rawSeq); !ok || got != seq {
				return NewEvidenceError("invalid_event_sequence")
			}
		}
		if rawMono := event["monotonic_ns"]; rawMono != nil {
			got, ok := asNonNegInt(rawMono)
			if !ok {
				return NewEvidenceError("invalid_event")
			}
			mono = got
		}
		liveActive = j.liveEvents.active.Load()
		evData := data
		if liveActive {
			evData = deepCopyMap(data)
		}
		row := map[string]any{
			"schema_version": SchemaVersion, "run_id": j.runID, "experiment_id": j.experimentID,
			"trial_id": j.trialID, "seq": seq, "phase": phase, "request_id": event["request_id"],
			"monotonic_ns": mono, "clock_id": j.clockID, "utc": strOrDefault(strAt(event, "utc"), formatUTC(j.nowFn())),
			"event_type": evType, "data": evData,
		}
		for _, k := range []string{"run_id", "experiment_id", "trial_id", "clock_id"} {
			if v := event[k]; v != nil && v != row[k] {
				return NewEvidenceError("event_trial_identity_mismatch")
			}
		}
		if sv := event["schema_version"]; sv != nil {
			if got, ok := asInt64(sv); !ok || got != SchemaVersion {
				return NewEvidenceError("invalid_event")
			}
		}
		cleaned = cleanMap(j.redactor, row)
		if err := validateEventDocumentWithTrustedIDs(cleaned, j.idsTrusted); err != nil {
			return err
		}
		if err := j.marshalAppendLocked("events.jsonl", cleaned, immediateSyncEv[evType], "invalid_event"); err != nil {
			return err
		}
		j.eventSeq = seq
		return nil
	})
	if err == nil && liveActive {
		j.liveEvents.emitPrebuilt("trial_event", map[string]any{"kind": "trial_event", "run_id": j.runID, "row": cleaned})
	}
	return err
}

func (j *TrialJournal) AppendMemory(sample map[string]any) error {
	var cleaned map[string]any
	var liveActive bool
	err := j.withWritable(func() error {
		if sample == nil {
			return NewEvidenceError("invalid_sample")
		}
		seq := j.memorySeq + 1
		liveActive = j.liveEvents.active.Load()
		row := maps.Clone(sample)
		if liveActive {
			row = deepCopyMap(sample)
		}
		row["schema_version"], row["run_id"], row["experiment_id"], row["trial_id"] = SchemaVersion, j.runID, j.experimentID, j.trialID
		row["seq"], row["clock_id"], row["utc"] = seq, j.clockID, formatUTC(j.nowFn())
		cleaned = cleanMap(j.redactor, row)
		if err := validateMemorySampleWithTrustedIDs(cleaned, j.idsTrusted); err != nil {
			return err
		}
		if err := j.marshalAppendLocked("memory.jsonl", cleaned, false, "invalid_sample"); err != nil {
			return err
		}
		j.memorySeq = seq
		return nil
	})
	if err == nil && liveActive {
		j.liveEvents.emitPrebuilt("memory_sample", map[string]any{"kind": "memory_sample", "run_id": j.runID, "row": cleaned})
	}
	return err
}

func (j *TrialJournal) Seal(sealOpts TrialSealOptions) (map[string]any, error) {
	var out map[string]any
	err := j.withWritable(func() error {
		if err := j.flushLocked(true); err != nil {
			return err
		}
		if j.closeLogsLocked() != nil {
			return j.fail("evidence_flush_failed")
		}
		precomputed, err := compressTopLevelJSONLWithHashesMode(j.dir, !j.skipSync)
		if err != nil {
			return j.setErr(err)
		}
		files, err := hashRunFilesWithPrecomputed(j.dir, precomputed)
		if err != nil {
			return j.setErr(err)
		}
		manifest := deepCopyMap(sealOpts.Extra)
		if manifest == nil {
			manifest = map[string]any{}
		}
		if sealOpts.EngineObservation != nil {
			manifest["engine_observation"] = deepCopyMap(sealOpts.EngineObservation)
		}
		cleaned := cleanMap(j.redactor, manifest)
		cleaned["schema_version"], cleaned["evidence_layout_version"], cleaned["run_id"] = SchemaVersion, LayoutVersionV2, j.runID
		cleaned["sealed"], cleaned["files"], cleaned["origin"] = true, files, "measured"
		cleaned["experiment_id"], cleaned["trial_id"], cleaned["kind"], cleaned["execution_mode"] = j.experimentID, j.trialID, j.kind, j.executionMode
		raw, err := canonicaljson.MarshalCompact(cleaned)
		if ValidateManifestDocument(cleaned) != nil || err != nil {
			return j.fail("invalid_manifest")
		}
		if manifestPath, err := LocalFile(j.dir, "manifest.json"); err != nil {
			return j.setErr(err)
		} else if err := atomicBytesWithOptions(manifestPath, raw, false, !j.skipSync); err != nil {
			return j.setErr(err)
		}
		j.sealed = true
		if !j.skipSync && syncDir(j.dir) != nil {
			return j.fail("evidence_flush_failed")
		}
		out = deepCopyMap(cleaned)
		return nil
	})
	return out, err
}

// --- Internal Journal Helpers ---

func (j *TrialJournal) monotonicNSLocked() int64 {
	cur := MonotonicNS()
	if j.monoFn != nil {
		cur = j.monoFn()
	}
	j.lastMonoNS = max(cur, j.lastMonoNS)
	return j.lastMonoNS
}

func (j *TrialJournal) marshalAppendLocked(name string, doc map[string]any, sync bool, marshalErr string) error {
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		return NewEvidenceError(marshalErr)
	}
	ls := j.logs[name]
	if ls == nil || ls.file == nil {
		return j.fail("evidence_append_failed")
	}
	if _, err := ls.buf.Write(raw); err != nil {
		return j.fail("evidence_append_failed")
	}
	j.pendingSync[name] = true
	if sync {
		return j.flushLocked(true)
	}
	return j.flushDueLocked()
}

func (j *TrialJournal) appendObsLog(name string, sample map[string]any, lazy bool) error {
	return j.withWritable(func() error {
		if sample == nil {
			return NewEvidenceError("invalid_jsonl_record")
		}
		if lazy && j.logs[name] == nil {
			if err := j.openLogsLocked([]string{name}); err != nil {
				return err
			}
		}
		return j.marshalAppendLocked(name, cleanMap(j.redactor, sample), false, "evidence_append_failed")
	})
}

func (j *TrialJournal) checkPreparedStartLocked(phase, reqID string, body map[string]any) error {
	prepared, ok := j.preparedRequests[reqID]
	if !ok {
		return NewEvidenceError("request_snapshot_missing")
	}
	if prepared.phase != phase {
		return NewEvidenceError("request_body_identity_mismatch")
	}
	msgHash := strAt(body, "messages_sha256")
	if msgHash == "" && body != nil {
		if msgs, has := body["messages"]; has {
			var err error
			if msgHash, err = canonicaljson.Digest(cleanValue(j.redactor, msgs), true); err != nil {
				return NewEvidenceError("request_messages_hash_mismatch")
			}
		}
	}
	if prepared.messagesSHA256 != msgHash {
		return NewEvidenceError("request_messages_hash_mismatch")
	}
	return nil
}

func (j *TrialJournal) openLogsLocked(names []string) error {
	for _, name := range names {
		p, err := LocalFile(j.dir, name)
		if err != nil {
			return j.setErr(err)
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return j.fail("evidence_append_failed")
		}
		j.logs[name], j.pendingSync[name] = &logStream{f, bufio.NewWriterSize(f, journalLogBufferSize)}, true
	}
	if !j.skipSync && syncDir(j.dir) != nil {
		return j.fail("evidence_append_failed")
	}
	return nil
}

func (j *TrialJournal) flushDueLocked() error {
	if j.monotonicNSLocked()-j.lastFlushNS >= j.flushInterval.Nanoseconds() {
		return j.flushLocked(true)
	}
	return nil
}

func (j *TrialJournal) flushLocked(sync bool) error {
	for name, ls := range j.logs {
		if !j.pendingSync[name] || ls == nil || ls.file == nil {
			continue
		}
		if (ls.buf.Buffered() > 0 && ls.buf.Flush() != nil) || (sync && !j.skipSync && ls.file.Sync() != nil) {
			return j.fail("evidence_flush_failed")
		}
		if sync {
			delete(j.pendingSync, name)
		}
	}
	j.lastFlushNS = j.monotonicNSLocked()
	return nil
}

func (j *TrialJournal) closeLogsLocked() error {
	var first error
	for name, ls := range j.logs {
		if ls == nil || ls.file == nil {
			continue
		}
		if j.writeErr == nil && ls.buf.Buffered() > 0 {
			first = firstErr(first, ls.buf.Flush())
		}
		first, j.logs[name] = firstErr(first, ls.file.Close()), nil
	}
	j.closed = true
	return first
}

func hashRunFilesWithPrecomputed(dir string, precomputed map[string]compressedFileDigest) (map[string]any, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, NewEvidenceError("evidence_flush_failed")
	}
	files := make(map[string]any, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if name == "manifest.json" || name[0] == '.' {
			continue
		}
		fullPath, err := LocalFile(dir, name)
		if err != nil {
			return nil, err
		}
		info, err := os.Lstat(fullPath)
		if err != nil {
			return nil, NewEvidenceError("evidence_flush_failed")
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, NewEvidenceError("unsafe_evidence_symlink")
		}
		if !info.Mode().IsRegular() {
			continue
		}
		sha, size := "", int64(0)
		if d, ok := precomputed[name]; ok && d.bytes == info.Size() {
			sha, size = d.sha256, d.bytes
		} else if sha, size, err = SHA256File(fullPath); err != nil {
			return nil, NewEvidenceError("evidence_flush_failed")
		}
		files[name] = map[string]any{"sha256": sha, "bytes": size, "derived": isDerivedManifestName(name) || CanonicalLogName(name) == "requests.jsonl"}
	}
	return files, nil
}

func resolveAndCreateRunDir(opts TrialJournalOptions, runID string) (string, error) {
	if (opts.RunDir == "") == (opts.OutputRoot == "") {
		return "", NewEvidenceError("unsafe_evidence_path")
	}
	seps := map[bool]string{false: "/", true: `/\`}[runtime.GOOS == "windows"]
	trim := func(p string) string {
		vol := filepath.VolumeName(p)
		rest := strings.TrimRight(p[len(vol):], seps)
		if rest == "" && len(p) > len(vol) {
			rest = p[len(vol) : len(vol)+1]
		}
		return vol + rest
	}
	rawParent, leaf, rawTarget := "", runID, ""
	if opts.RunDir != "" {
		rawTarget = trim(opts.RunDir)
		vol := filepath.VolumeName(rawTarget)
		rest := rawTarget[len(vol):]
		if idx := strings.LastIndexAny(rest, seps); idx < 0 {
			rawParent, leaf = strOrDefault(vol, "."), rest
		} else {
			rawParent, leaf = vol+rest[:max(idx, 1)], rest[idx+1:]
		}
		if rawTarget == "" || strings.ContainsRune(rawTarget, '\x00') || leaf == "" || leaf == "." || leaf == ".." {
			return "", NewEvidenceError("unsafe_evidence_path")
		}
	} else {
		if strings.ContainsRune(opts.OutputRoot, '\x00') {
			return "", NewEvidenceError("unsafe_evidence_path")
		}
		rawParent, rawTarget = trim(opts.OutputRoot), JoinRaw(trim(opts.OutputRoot), runID)
	}
	reject := func(target string) error {
		if info, err := os.Lstat(target); err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return NewEvidenceError("unsafe_evidence_symlink")
			}
			return &os.PathError{Op: "mkdir", Path: target, Err: os.ErrExist}
		} else if !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	if err := reject(rawTarget); err != nil {
		return "", err
	}
	resolvedParent, err := ResolvePath(rawParent)
	if err != nil {
		return "", NewEvidenceError("unsafe_evidence_path")
	}
	resolvedTarget := filepath.Join(resolvedParent, leaf)
	for _, step := range []func() error{
		func() error { return reject(resolvedTarget) },
		func() error { return os.MkdirAll(resolvedParent, 0o755) },
		func() error { return os.Mkdir(resolvedTarget, 0o700) },
		func() error { return syncDir(resolvedParent) },
	} {
		if err := step(); err != nil {
			return "", err
		}
	}
	if final, err := ResolvePathStrict(resolvedTarget); err == nil {
		return final, nil
	}
	return resolvedTarget, nil
}

func buildFrozenInputs(runID string, opts TrialJournalOptions) (map[string]any, map[string]any, map[string]any, error) {
	if opts.RunMeta == nil || opts.Plan == nil || opts.Selection == nil || opts.Config == nil || opts.Bundle == nil {
		return nil, nil, nil, NewEvidenceError("invalid_inputs_container")
	}
	runDoc, planDoc, selDoc := deepCopyMap(opts.RunMeta), deepCopyMap(opts.Plan), deepCopyMap(opts.Selection)
	cfgDoc, bundleDoc := deepCopyMap(opts.Config), deepCopyMap(opts.Bundle)
	if opts.Redactor != nil && (opts.Redactor.ContainsSecret(cfgDoc) || opts.Redactor.ContainsSecret(bundleDoc)) {
		return nil, nil, nil, NewEvidenceError("sensitive_frozen_input")
	}
	cfgSHA, e1 := canonicaljson.Digest(cfgDoc, true)
	bundleSHA, e2 := canonicaljson.Digest(bundleDoc, true)
	if firstErr(e1, e2) != nil {
		return nil, nil, nil, NewEvidenceError("invalid_inputs_container")
	}
	for _, kv := range []struct {
		m map[string]any
		k string
		v any
	}{{runDoc, "run_id", runID}, {selDoc, "run_id", runID}, {selDoc, "trial_id", runDoc["trial_id"]}, {selDoc, "config_sha256", cfgSHA}, {selDoc, "bundle_sha256", bundleSHA}} {
		if _, has := kv.m[kv.k]; !has && kv.v != nil {
			kv.m[kv.k] = kv.v
		}
	}
	docs := map[string]any{"config": map[string]any{"payload": cfgDoc, "sha256": cfgSHA}, "bundle": map[string]any{"payload": bundleDoc, "sha256": bundleSHA}}
	for _, item := range []struct {
		k string
		d map[string]any
	}{{"run", runDoc}, {"plan", planDoc}, {"selection", selDoc}} {
		sha, err := canonicaljson.Digest(item.d, true)
		if err != nil {
			return nil, nil, nil, NewEvidenceError("invalid_inputs_container")
		}
		docs[item.k] = map[string]any{"payload": item.d, "sha256": sha}
	}
	var encodedSrc, missReason any
	if opts.ConfigSourceBytes == nil {
		if opts.ConfigSourceMediaType != "" {
			return nil, nil, nil, NewEvidenceError("invalid_inputs_container")
		}
		missReason = strOrDefault(opts.ConfigSourceMissingReason, "not_persisted")
	} else {
		if opts.ConfigSourceMissingReason != "" || !utf8.Valid(opts.ConfigSourceBytes) {
			return nil, nil, nil, NewEvidenceError("invalid_inputs_container")
		}
		rawSrc := append([]byte(nil), opts.ConfigSourceBytes...)
		if opts.Redactor != nil {
			rawSrc = []byte(opts.Redactor.Text(string(rawSrc)))
		}
		mt := strOrDefault(opts.ConfigSourceMediaType, map[bool]string{false: "application/toml", true: "application/json"}[strings.HasPrefix(strings.TrimSpace(string(rawSrc)), "{")])
		if mt != "application/json" && mt != "application/toml" {
			return nil, nil, nil, NewEvidenceError("invalid_inputs_container")
		}
		encodedSrc = map[string]any{"media_type": mt, "encoding": "base64", "content": base64.StdEncoding.EncodeToString(rawSrc), "sha256": SHA256Bytes(rawSrc), "bytes": len(rawSrc)}
	}
	inputs := map[string]any{
		"schema_version": SchemaVersion, "evidence_layout_version": LayoutVersionV2, "run_id": runID,
		"documents": docs, "configuration_source": encodedSrc, "configuration_source_missing_reason": missReason,
	}
	return inputs, runDoc, cfgDoc, ValidateInputsContainer(inputs)
}

func validateMemorySampleWithTrustedIDs(sample map[string]any, trustedIDs bool) error {
	sv, svOk := asInt64(sample["schema_version"])
	metric := strAt(sample, "metric_name")
	wantUnit, validMetric := validSampleUnits[metric]
	startNS, sOk := asNonNegInt(sample["read_started_ns"])
	endNS, eOk := asNonNegInt(sample["read_finished_ns"])
	idsOK := trustedIDs || (isIdentifier(sample["run_id"]) && isIdentifier(sample["experiment_id"]) && isIdentifier(sample["trial_id"]) && isIdentifier(sample["clock_id"]))
	val, hasVal := sample["value"]
	miss, hasMiss := sample["missing_reason"]
	pid, hasPID := sample["server_pid"]
	ticks, hasTicks := sample["process_start_ticks"]
	if sample == nil || !svOk || sv != SchemaVersion || !isPos(sample["seq"]) || !idsOK || !isLabel(sample["utc"]) || !slices.Contains(validPhases, strAt(sample, "phase")) ||
		!validMetric || sample["unit"] != wantUnit || !isLabel(sample["source"]) || !sOk || !eOk || endNS < startNS ||
		(sample["request_id"] != nil && !isIdentifier(sample["request_id"])) || !hasVal || !hasMiss || (val == nil) != (miss != nil) || (miss != nil && !isLabel(miss)) ||
		!hasPID || !hasTicks || (pid != nil && !isPos(pid)) || (ticks != nil && !isPos(ticks)) ||
		(((metric == "service_rss" && val != nil) || metric == "service_gpu_memory") && (pid == nil || ticks == nil)) ||
		(val != nil && (((metric == "temperature" || metric == "frequency") && !isFiniteNumber(val)) || (metric != "temperature" && metric != "frequency" && !isNonNeg(val)))) {
		return NewEvidenceError("invalid_sample")
	}
	return nil
}

func redactorActive(r JournalRedactor) bool {
	if r == nil {
		return false
	}
	if sc, ok := r.(interface{ HasSecrets() bool }); ok {
		return sc.HasSecrets()
	}
	return true
}

func cleanValue(r JournalRedactor, v any) any {
	if redactorActive(r) {
		return r.Clean(v)
	}
	return v
}

func cleanMap(r JournalRedactor, m map[string]any) map[string]any {
	if m != nil && redactorActive(r) {
		if cleaned, ok := asMap(r.Clean(m)); ok {
			return cleaned
		}
	}
	return m
}

func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	df, err := os.Open(dir)
	if err != nil {
		return err
	}
	return firstErr(df.Sync(), df.Close())
}

func randomHex32() (string, error) {
	var raw [16]byte
	_, err := rand.Read(raw[:])
	return hex.EncodeToString(raw[:]), err
}

func formatUTC(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000+00:00") }

func isValidRunID(id string) bool {
	return isIdentifier(id) && id != "." && id != ".." && !strings.ContainsAny(id, `/\`) && !strings.ContainsRune(id, '\x00') && filepath.Base(id) == id
}
