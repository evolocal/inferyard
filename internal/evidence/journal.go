package evidence

import (
	"bufio"
	"os"
	"sync"
	"time"

	"inferyard/internal/contracts/canonicaljson"
)

const (
	defaultJournalFlushInterval = 500 * time.Millisecond
	journalLogBufferSize        = 64 * 1024
)

var (
	defaultMonoOrigin = time.Now()
	defaultMonoBaseNS = computeMonoBaseNS(defaultMonoOrigin)
)

func computeMonoBaseNS(t time.Time) int64 {
	if ns := t.UnixNano(); ns >= 1_000_000_000 {
		return ns
	}
	return 1_000_000_000
}

// MonotonicNS returns a strictly monotonic positive nanosecond timestamp
// anchored to a single process-wide monotonic origin.
func MonotonicNS() int64 {
	return defaultMonoBaseNS + max(time.Since(defaultMonoOrigin).Nanoseconds(), 0)
}

type logStream struct {
	file *os.File
	buf  *bufio.Writer
}

var layout2CoreLogs = []string{
	"observations.jsonl",
	"request-bodies.jsonl",
	"events.jsonl",
	"memory.jsonl",
	"environment.jsonl",
	"schedule.jsonl",
}

var immediateSyncEvents = map[string]bool{
	"request_started":  true,
	"request_finished": true,
	"score":            true,
	"run_stopped":      true,
}

// JournalRedactor decouples evidence redaction from internal/redaction.
// A nil JournalRedactor acts as a no-op pass-through.
type JournalRedactor interface {
	Text(string) string
	Clean(any) any
	ContainsSecret(any) bool
	Changed() bool
}

// TrialJournalOptions configures OpenTrialJournal for a new Layout v2 trial run directory.
type TrialJournalOptions struct {
	OutputRoot                string
	RunDir                    string
	RunID                     string
	RunMeta                   map[string]any
	Plan                      map[string]any
	Selection                 map[string]any
	Config                    map[string]any
	Bundle                    map[string]any
	ConfigSourceBytes         []byte
	ConfigSourceMediaType     string
	ConfigSourceMissingReason string
	Redactor                  JournalRedactor
	LiveEvents                *LiveEventEmitter
	FlushInterval             time.Duration
	ClockID                   string
	Now                       func() time.Time
	MonotonicNS               func() int64
	// SkipSyncForTesting skips fsync/F_FULLFSYNC barriers during trial writes and Seal.
	// Production callers must leave this false.
	SkipSyncForTesting bool
}

type observationSlot struct {
	kind  string
	stage string
	key   string
}

type preparedRequestState struct {
	phase          string
	ordinal        int64
	messagesSHA256 string
}

// TrialJournal is a thread-safe, append-only Layout v2 trial evidence writer.
// Never reopens or mutates an existing run directory.
type TrialJournal struct {
	mu               sync.Mutex
	dir              string
	runID            string
	experimentID     string
	trialID          string
	kind             string
	executionMode    string
	adapter          string
	clockID          string
	idsTrusted       bool
	redactor         JournalRedactor
	liveEvents       *LiveEventEmitter
	flushInterval    time.Duration
	nowFn            func() time.Time
	monoFn           func() int64
	lastMonoNS       int64
	lastFlushNS      int64
	skipSync         bool
	syncFileFn       func(*os.File) error
	logs             map[string]*logStream
	pendingSync      map[string]bool
	obsSlots         map[observationSlot]string
	obsSeq           int64
	preparedRequests map[string]preparedRequestState
	preparedOrdinal  int64
	eventSeq         int64
	memorySeq        int64
	sealed           bool
	closed           bool
	writeErr         error
}

// OpenTrialJournal atomically creates a new Layout v2 run directory, writes redacted inputs.json,
// initializes core append-only JSONL logs, and emits the run_created live event.
func OpenTrialJournal(opts TrialJournalOptions) (*TrialJournal, error) {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	runID := opts.RunID
	if runID == "" && opts.RunMeta != nil {
		if rid, ok := opts.RunMeta["run_id"].(string); ok {
			runID = rid
		}
	}
	if runID == "" {
		var err error
		runID, err = generateRunID(nowFn())
		if err != nil {
			return nil, NewEvidenceError("invalid_run_id")
		}
	}
	if !isValidRunID(runID) {
		return nil, NewEvidenceError("invalid_run_id")
	}

	inputs, runDoc, cfgDoc, err := buildFrozenInputs(runID, opts)
	if err != nil {
		return nil, err
	}
	expID, _ := runDoc["experiment_id"].(string)
	trialID, _ := runDoc["trial_id"].(string)
	kind, _ := runDoc["kind"].(string)
	execMode, _ := runDoc["execution_mode"].(string)
	if kind == "" {
		kind = "run"
	}
	if execMode == "" {
		execMode = "experiment"
	}
	if !isIdentifier(expID) || !isIdentifier(trialID) {
		return nil, NewEvidenceError("invalid_inputs_container")
	}
	var adapter string
	if eng, ok := asMap(cfgDoc["engine"]); ok {
		adapter, _ = eng["adapter"].(string)
	}

	clockID := opts.ClockID
	if clockID == "" {
		suffix, cErr := randomHex32()
		if cErr != nil {
			return nil, NewEvidenceError("evidence_append_failed")
		}
		clockID = "clock-" + suffix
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

	flushInterval := opts.FlushInterval
	if flushInterval <= 0 {
		flushInterval = defaultJournalFlushInterval
	}
	liveEvents := opts.LiveEvents
	if liveEvents == nil {
		liveEvents = NewLiveEventEmitter(nil)
	}
	idsTrusted := !redactorActive(opts.Redactor)
	if !idsTrusted && opts.Redactor != nil {
		idsTrusted = opts.Redactor.Text(runID) == runID &&
			opts.Redactor.Text(expID) == expID &&
			opts.Redactor.Text(trialID) == trialID &&
			opts.Redactor.Text(clockID) == clockID
	}
	syncFileFn := func(f *os.File) error { return f.Sync() }
	if opts.SkipSyncForTesting {
		syncFileFn = func(*os.File) error { return nil }
	}
	j := &TrialJournal{
		dir:              runDir,
		runID:            runID,
		experimentID:     expID,
		trialID:          trialID,
		kind:             kind,
		executionMode:    execMode,
		adapter:          adapter,
		clockID:          clockID,
		idsTrusted:       idsTrusted,
		redactor:         opts.Redactor,
		liveEvents:       liveEvents,
		flushInterval:    flushInterval,
		nowFn:            nowFn,
		monoFn:           opts.MonotonicNS,
		skipSync:         opts.SkipSyncForTesting,
		syncFileFn:       syncFileFn,
		logs:             make(map[string]*logStream, len(layout2CoreLogs)+3),
		pendingSync:      make(map[string]bool, len(layout2CoreLogs)+3),
		obsSlots:         map[observationSlot]string{},
		preparedRequests: map[string]preparedRequestState{},
	}
	j.lastFlushNS = j.monotonicNSLocked()

	inputsPath, err := LocalFile(runDir, "inputs.json")
	if err != nil {
		return nil, err
	}
	if err := atomicBytesWithOptions(inputsPath, inputsBytes, false, !j.skipSync); err != nil {
		return nil, err
	}
	if err := j.openLogsLocked(layout2CoreLogs); err != nil {
		_ = j.closeLogsLocked()
		return nil, err
	}

	j.liveEvents.emitPrebuilt("run_created", map[string]any{
		"kind":     "run_created",
		"run_id":   j.runID,
		"run_path": j.dir,
	})
	return j, nil
}

// EmitLiveDelta publishes a transient streaming delta (such as content or reasoning text)
// solely to the in-memory/stderr LiveEventEmitter without persisting it to cold events.jsonl.
// When no live listener is active, it returns immediately with zero allocations.
func (j *TrialJournal) EmitLiveDelta(eventType, phase, reqID string, data map[string]any, monoNS int64) {
	if j == nil || !j.liveEvents.Active() {
		return
	}
	var reqVal any
	if reqID != "" {
		reqVal = reqID
	}
	j.liveEvents.emitPrebuilt("trial_event", map[string]any{
		"kind":   "trial_event",
		"run_id": j.runID,
		"row": map[string]any{
			"schema_version": SchemaVersion,
			"run_id":         j.runID,
			"experiment_id":  j.experimentID,
			"trial_id":       j.trialID,
			"seq":            int64(0),
			"phase":          phase,
			"request_id":     reqVal,
			"monotonic_ns":   monoNS,
			"clock_id":       j.clockID,
			"event_type":     eventType,
			"data":           data,
		},
	})
}

// Dir returns the resolved path of the run directory.
func (j *TrialJournal) Dir() string { return j.dir }

// RunID returns the unique run identifier for this trial journal.
func (j *TrialJournal) RunID() string { return j.runID }

// ClockID returns the monotonic clock identifier shared by all records in this journal.
func (j *TrialJournal) ClockID() string { return j.clockID }

// ExperimentID returns the experiment identifier frozen in inputs.json.
func (j *TrialJournal) ExperimentID() string { return j.experimentID }

// TrialID returns the trial identifier frozen in inputs.json.
func (j *TrialJournal) TrialID() string { return j.trialID }

// Redacted reports whether the configured redactor modified any persisted value.
func (j *TrialJournal) Redacted() bool {
	return j.redactor != nil && j.redactor.Changed()
}

// Sealed reports whether manifest.json has been published for this journal.
func (j *TrialJournal) Sealed() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.sealed
}

// AppendEnvironment appends a periodic environment sample to environment.jsonl.
func (j *TrialJournal) AppendEnvironment(sample map[string]any) error {
	return j.appendObservationLog("environment.jsonl", sample, false)
}

// AppendSchedule appends a collector schedule record to schedule.jsonl.
func (j *TrialJournal) AppendSchedule(sample map[string]any) error {
	return j.appendObservationLog("schedule.jsonl", sample, false)
}

// AppendExternalCPU appends an external CPU record, lazily creating external-cpu.jsonl on first write.
func (j *TrialJournal) AppendExternalCPU(sample map[string]any) error {
	return j.appendObservationLog("external-cpu.jsonl", sample, true)
}

// AppendRequestEnvironment appends a request-boundary environment record, lazily creating
// request-environment.jsonl on first write.
func (j *TrialJournal) AppendRequestEnvironment(sample map[string]any) error {
	return j.appendObservationLog("request-environment.jsonl", sample, true)
}

// AppendSafetyCheck appends a safety-check trace record, lazily creating safety-checks.jsonl on first write.
func (j *TrialJournal) AppendSafetyCheck(sample map[string]any) error {
	return j.appendObservationLog("safety-checks.jsonl", sample, true)
}

// Flush flushes pending log streams; when sync is true, fsyncs every pending log file.
func (j *TrialJournal) Flush(sync bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.flushLocked(sync)
}

// FlushDue fsyncs pending log files if FlushInterval has elapsed since the previous flush.
func (j *TrialJournal) FlushDue() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ensureWritableLocked(); err != nil {
		return err
	}
	return j.flushDueLocked()
}

// Close flushes and closes any open log files. Close is safe and idempotent both before and after Seal.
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
	if flushErr != nil && !failed {
		return flushErr
	}
	if closeErr != nil && !failed {
		j.writeErr = NewEvidenceError("evidence_flush_failed")
		return j.writeErr
	}
	return nil
}

func (j *TrialJournal) ensureWritableLocked() error {
	if j.sealed {
		return NewEvidenceError("sealed_run")
	}
	if j.writeErr != nil {
		return j.writeErr
	}
	if j.closed {
		return NewEvidenceError("evidence_append_failed")
	}
	return nil
}

func (j *TrialJournal) monotonicNSLocked() int64 {
	var cur int64
	if j.monoFn != nil {
		cur = j.monoFn()
	} else {
		cur = MonotonicNS()
	}
	if cur < j.lastMonoNS {
		cur = j.lastMonoNS
	}
	j.lastMonoNS = cur
	return cur
}

func (j *TrialJournal) appendObservationLog(name string, sample map[string]any, lazy bool) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.ensureWritableLocked(); err != nil {
		return err
	}
	if sample == nil {
		return NewEvidenceError("invalid_jsonl_record")
	}
	if lazy {
		if _, open := j.logs[name]; !open {
			if err := j.openLogsLocked([]string{name}); err != nil {
				return err
			}
		}
	}
	cleaned := cleanMap(j.redactor, sample)
	raw, err := canonicaljson.MarshalCompact(cleaned)
	if err != nil {
		j.writeErr = NewEvidenceError("evidence_append_failed")
		return j.writeErr
	}
	return j.appendEncodedLocked(name, raw, false)
}
