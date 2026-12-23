package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/BurntSushi/toml"
	"inferyard/internal/analysis"
	iyconfig "inferyard/internal/config"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/fileio"
	"inferyard/internal/preparation"
	iyprogress "inferyard/internal/progress"
	"inferyard/internal/provisioning"
	iyruntime "inferyard/internal/runtime"
	"inferyard/internal/store"
	"inferyard/internal/supervisor/proctree"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type RunScore struct {
	Passed     int64    `json:"passed"`
	Valid      int64    `json:"valid"`
	Unscorable int64    `json:"unscorable"`
	Failed     int64    `json:"failed"`
	Missing    int64    `json:"missing_score"`
	Rate       *float64 `json:"rate"`
}

func (s RunScore) RateGap() string {
	switch {
	case s.Rate != nil:
		return ""
	case s.Unscorable > 0:
		return l10n.TR("core.score.gap.unscorable")
	case s.Missing > 0:
		return l10n.TR("core.score.gap.missing")
	}
	return l10n.TR("core.score.gap.incomplete")
}

type RunSummary struct {
	RunId        string    `json:"run_id"`
	Path         string    `json:"path"`
	BatchId      *string   `json:"batch_id"`
	Status       string    `json:"status"`
	Sealed       bool      `json:"sealed"`
	Completeness *string   `json:"completeness"`
	StopReason   *string   `json:"stop_reason"`
	ModelName    *string   `json:"model_name"`
	ModelPath    *string   `json:"model_path"`
	Engine       *string   `json:"engine"`
	EngineFamily *string   `json:"engine_family,omitempty"`
	Backend      *string   `json:"backend,omitempty"`
	ServedModel  *string   `json:"served_model,omitempty"`
	Bundle       *string   `json:"bundle"`
	Score        *RunScore `json:"score"`
	Relation     *string   `json:"relation"`
	ParentRunId  *string   `json:"parent_run_id"`
	StartedAt    *string   `json:"started_at"`
	FinishedAt   *string   `json:"finished_at"`
	Resumable    bool      `json:"resumable"`
}
type BatchSummary struct {
	BatchId string       `json:"batch_id"`
	Path    string       `json:"path"`
	Runs    []RunSummary `json:"runs"`
}
type RunHistoryResponse struct {
	ResultsRoot    *string        `json:"results_root"`
	ScannedAt      string         `json:"scanned_at"`
	Batches        []BatchSummary `json:"batches"`
	StandaloneRuns []RunSummary   `json:"standalone_runs"`
}
type RunExit struct {
	ExitCode     int64    `json:"exit_code"`
	CliStatus    *string  `json:"cli_status"`
	Completeness *string  `json:"completeness"`
	StopReason   *string  `json:"stop_reason"`
	Limitations  []string `json:"limitations"`
}
type RunTask struct {
	CandidatePath    *string           `json:"candidate_path,omitempty"`
	ModelName        string            `json:"model_name,omitempty"`
	EngineName       string            `json:"engine_name,omitempty"`
	EngineFamily     string            `json:"engine_family,omitempty"`
	Backend          string            `json:"backend,omitempty"`
	ReasoningMode    string            `json:"reasoning_mode,omitempty"`
	PreparationStage string            `json:"preparation_stage,omitempty"`
	ContextSpeed     *ContextSpeedTask `json:"context_speed,omitempty"`
	Exclusivity      string            `json:"exclusivity,omitempty"`
	SweepID          string            `json:"sweep_id,omitempty"`
	AutoReport       bool              `json:"auto_report,omitempty"`
	TaskId           string            `json:"task_id"`
	Kind             string            `json:"kind"`
	State            string            `json:"state"`
	Queued           bool              `json:"queued"`
	ConfigPath       *string           `json:"config_path"`
	ResumeFrom       *string           `json:"resume_from"`
	Bundle           *string           `json:"bundle"`
	RunId            *string           `json:"run_id"`
	RunPath          *string           `json:"run_path"`
	CreatedAt        string            `json:"created_at"`
	StartedAt        *string           `json:"started_at"`
	FinishedAt       *string           `json:"finished_at"`
	Exit             *RunExit          `json:"exit"`
	Error            *ApiError         `json:"error"`
}
type CaseProgress struct {
	CaseId          string   `json:"case_id"`
	PlanIndex       *int64   `json:"plan_index"`
	State           string   `json:"state"`
	Category        *string  `json:"category"`
	QualityState    *string  `json:"quality_state"`
	StartedAt       *string  `json:"started_at"`
	FinishedAt      *string  `json:"finished_at"`
	DurationMs      *float64 `json:"duration_ms"`
	ErrorCategory   *string  `json:"error_category"`
	Prompt          *string  `json:"prompt,omitempty"`
	Response        *string  `json:"response,omitempty"`
	ReferenceAnswer *string  `json:"reference_answer,omitempty"`
}
type RunProgress struct {
	Phase         *string        `json:"phase"`
	Done          int64          `json:"done"`
	Total         *int64         `json:"total"`
	CurrentCaseId *string        `json:"current_case_id"`
	LastSeq       int64          `json:"last_seq"`
	Cases         []CaseProgress `json:"cases"`
}
type ResourceSource struct{ Metric, Collector, Name, ClockID, Unit, Semantics string }
type ResourceSample struct {
	Source         ResourceSource `json:"source"`
	Seq            int64          `json:"seq"`
	Utc            string         `json:"utc"`
	ReadStartedNs  int64          `json:"read_started_ns"`
	ReadFinishedNs int64          `json:"read_finished_ns"`
	Phase          string         `json:"phase"`
	RequestID      *string        `json:"request_id"`
	Value          *float64       `json:"value"`
	MissingReason  *string        `json:"missing_reason"`
}
type StartRunsRequest struct {
	ConfigPaths        []string `json:"config_paths"`
	AllowSingleBundle  *bool    `json:"allow_single_bundle"`
	InitialExclusivity string   `json:"initial_exclusivity,omitempty"`
}
type ResumeRunRequest struct {
	FromRun     string  `json:"from_run"`
	EndpointUrl *string `json:"endpoint_url"`
	ServerPid   *int64  `json:"server_pid"`
}
type RunTaskDetail struct {
	Task      RunTask          `json:"task"`
	Progress  *RunProgress     `json:"progress"`
	Resources []ResourceSample `json:"resources"`
}
type ProgressResponse struct {
	Status   inferyard.ExitStatus         `json:"status"`
	ExitCode int                          `json:"exit_code"`
	Progress *inferyard.WorkspaceProgress `json:"progress"`
}
type CandidateAssets struct {
	ModelPath          string `json:"model_path"`
	EnginePath         string `json:"engine_path"`
	InstallationSHA256 string `json:"installation_sha256,omitempty"`
}
type LocalCandidateRequest struct {
	ModelName, EngineName, Endpoint, ReasoningMode string
	Bundles                                        []string
	ServicePID                                     int64
	ExtraArgs                                      []string
	AutoTune                                       *tuning.AutoTuneOverlay
}
type CandidateRun struct {
	CandidatePath, Bundle, Family string
	Description                   *inferyard.CandidateDescription
}
type CandidateRunsRequest struct {
	Candidates                 []CandidateRun
	AllowSingleBundle          bool
	ExistingService            *EngineState
	SweepID                    string               `json:"-"`
	AutoReport                 bool                 `json:"-"`
	InitialExclusivity         string               `json:"initial_exclusivity,omitempty"`
	InitialExclusivityEvidence *ExclusivityEvidence `json:"-"`
}

const (
	studioDirtyRecoveryNote, maxRetainedTerminalRunDetails                = "studio_replaced_service_process", 8
	liveProgressInterval, fallbackDiscoveryInterval, fallbackTailInterval = 50 * time.Millisecond, 25 * time.Millisecond, 200 * time.Millisecond
	fallbackStreamedInterval, exclusivityPollInterval                     = 3 * time.Second, 3 * time.Second
)

var (
	inspectWorkspace     = iyprogress.InspectWorkspaceTyped
	syncWorkspaceBundles = provisioning.SyncWorkspaceBundles
)

type runEntry struct {
	Task                                                    RunTask
	Progress                                                *RunProgress
	Resources                                               []ResourceSample
	root, initialExclusivity, probeEndpoint, resumeEndpoint string
	cancel                                                  context.CancelFunc
	commandActive                                           bool
	local                                                   *candidateRunState
	initialEvidence                                         *ExclusivityEvidence
	probePID                                                int
	resumeServerPID                                         *int
}
type candidateRunState struct {
	candidate, family, group, boundDir string
	reused, bound                      *EngineState
	description                        inferyard.CandidateDescription
	size, modTime                      int64
	fingerprinted                      bool
}

func lightweightRunProgress(p *RunProgress) RunProgress {
	if p == nil {
		return RunProgress{}
	}
	out := RunProgress{Phase: cloneValPtr(p.Phase), Total: cloneValPtr(p.Total), Done: p.Done, CurrentCaseId: cloneValPtr(p.CurrentCaseId), LastSeq: p.LastSeq, Cases: slices.Clone(p.Cases)}
	for i := range out.Cases {
		out.Cases[i].Prompt, out.Cases[i].ReferenceAnswer, out.Cases[i].Response = nil, nil, nil
	}
	return out
}
func (s *Service) pruneTerminalRunsLocked() {
	for i, term := len(s.runs)-1, 0; i >= 0; i-- {
		if r := s.runs[i]; r != nil && terminal(r.Task.State) {
			if term++; term > maxRetainedTerminalRunDetails {
				r.Resources = nil
				if r.Progress != nil {
					r.Progress = ptr(lightweightRunProgress(r.Progress))
				}
			}
		}
	}
}
func (s *Service) submitRuns(sweepID string, requireIdle bool, dup func(*runEntry) bool, entries []*runEntry) ([]RunTask, *ApiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.admitRunForLocked(sweepID); err != nil {
		return nil, err
	}
	if requireIdle && s.runsActiveLocked() {
		return nil, Err("run_active")
	}
	if dup != nil && slices.ContainsFunc(s.runs, func(t *runEntry) bool { return !terminal(t.Task.State) && dup(t) }) {
		return nil, Conflict("queue_duplicate")
	}
	out := make([]RunTask, 0, len(entries))
	for _, t := range entries {
		s.runs = append(s.runs, t)
		s.state(t)
		out = append(out, clone(t.Task))
	}
	s.pruneTerminalRunsLocked()
	s.signal()
	return out, nil
}
func (s *Service) StartRuns(req StartRunsRequest) ([]RunTask, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if len(req.ConfigPaths) < 1 || (len(req.ConfigPaths) == 1 && (req.AllowSingleBundle == nil || !*req.AllowSingleBundle)) {
		return nil, Err("invalid_request")
	}
	results := s.resultsRoot(s.userSettings())
	if results == nil {
		return nil, Conflict("settings_incomplete")
	}
	entries, seen, bundles := make([]*runEntry, 0, len(req.ConfigPaths)), map[string]bool{}, map[string]bool{}
	excl := pickStr(strings.TrimSpace(req.InitialExclusivity) == ExclusivityExternal, ExclusivityExternal, "")
	for _, p := range req.ConfigPaths {
		config, root, bundle, e := readConfig(p)
		if e != nil || seen[config] || bundles[bundle] {
			return nil, Err("invalid_request")
		}
		if root, e = Resolve(*results, root); e != nil {
			return nil, Conflict("output_root_outside_results")
		}
		seen[config], bundles[bundle] = true, true
		entries = append(entries, &runEntry{
			Task: RunTask{TaskId: uuid(), Kind: "run", State: "starting", Queued: true, ConfigPath: &config, Bundle: &bundle, ReasoningMode: readConfigReasoning(config), CreatedAt: now()},
			root: root, Resources: []ResourceSample{}, initialExclusivity: excl,
		})
	}
	return s.submitRuns("", false, func(t *runEntry) bool { return seen[str(t.Task.ConfigPath)] }, entries)
}
func (s *Service) Resume(req ResumeRunRequest) (RunTask, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if req.FromRun == "" || (req.EndpointUrl == nil) != (req.ServerPid == nil) || (req.ServerPid != nil && *req.ServerPid <= 0) {
		return RunTask{}, Err("invalid_request")
	}
	if req.EndpointUrl != nil {
		if u, e := url.Parse(*req.EndpointUrl); e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return RunTask{}, Err("invalid_request")
		}
	}
	u := s.userSettings()
	results := s.resultsRoot(u)
	if results == nil {
		return RunTask{}, Conflict("settings_incomplete")
	}
	p, e := Resolve(*results, req.FromRun)
	if e != nil {
		return RunTask{}, Err("invalid_request")
	}
	h, err := s.scan(u)
	if err != nil {
		return RunTask{}, err
	}
	var found *RunSummary
	allGroups := append([][]RunSummary{h.StandaloneRuns}, make([][]RunSummary, 0, len(h.Batches))...)
	for _, b := range h.Batches {
		allGroups = append(allGroups, b.Runs)
	}
	for _, rs := range allGroups {
		if i := slices.IndexFunc(rs, func(r RunSummary) bool { return r.Path == p }); i >= 0 {
			found = &rs[i]
			break
		}
	}
	if found == nil || !found.Resumable {
		return RunTask{}, pick(found == nil, Err("not_found"), Conflict("not_resumable"))
	}
	var endpoint string
	var serverPID *int
	var probePID int
	if req.EndpointUrl != nil {
		endpoint, probePID = *req.EndpointUrl, int(*req.ServerPid)
		serverPID = &probePID
	}
	tasks, apiErr := s.submitRuns("", false, func(old *runEntry) bool { return str(old.Task.ResumeFrom) == p }, []*runEntry{{
		Task: RunTask{TaskId: uuid(), Kind: "resume", State: "starting", Queued: true, ResumeFrom: &p, Bundle: found.Bundle, ReasoningMode: readFrozenReasoning(p), CreatedAt: now()},
		root: filepath.Dir(p), Resources: []ResourceSample{}, probeEndpoint: endpoint, probePID: probePID, resumeEndpoint: endpoint, resumeServerPID: serverPID,
	}})
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	return tasks[0], nil
}
func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}
func (s *Service) state(t *runEntry) {
	if t.Task.ContextSpeed != nil && s.saveSpeedTaskDB(s.currentWorkspaceRootLocked(), t.Task) != nil {
		t.Task.Error = Err("task_record_write_failed")
	}
	s.pub("run.state", map[string]any{"task": t.Task})
}
func (s *Service) RunTasks() []RunTask {
	return withMu(&s.mu, func() []RunTask {
		out := make([]RunTask, 0, len(s.runs))
		for i := len(s.runs) - 1; i >= 0; i-- {
			out = append(out, clone(s.runs[i].Task))
		}
		return out
	})
}
func (s *Service) RunDetail(id string) (RunTaskDetail, *ApiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i := slices.IndexFunc(s.runs, func(t *runEntry) bool { return t.Task.TaskId == id }); i >= 0 {
		t := s.runs[i]
		return clone(RunTaskDetail{t.Task, t.Progress, t.Resources}), nil
	}
	return RunTaskDetail{}, Err("not_found")
}
func (s *Service) CancelRun(id string) (RunTask, *ApiError) {
	var cancelledQueued *runEntry
	defer func() {
		if cancelledQueued != nil {
			s.cleanupRunDirs(cancelledQueued)
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.runs, func(t *runEntry) bool { return t.Task.TaskId == id })
	if i < 0 || terminal(s.runs[i].Task.State) {
		return RunTask{}, pick(i < 0, Err("not_found"), Conflict("invalid_state"))
	}
	t := s.runs[i]
	if t.Task.Queued {
		t.Task.State, t.Task.Queued, t.Task.FinishedAt, cancelledQueued = "cancelled", false, ptr(now()), t
		s.pruneTerminalRunsLocked()
	} else {
		t.Task.State = "cancelling"
		if t.cancel != nil {
			t.cancel()
		}
	}
	s.state(t)
	return clone(t.Task), nil
}
func (s *Service) runQueue() {
	defer close(s.queueDone)
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-s.wake:
		}
		for {
			var next *runEntry
			if withMu(&s.mu, func() bool {
				if s.closing {
					return true
				}
				if i := slices.IndexFunc(s.runs, func(t *runEntry) bool { return t.Task.Queued }); i >= 0 {
					next = s.runs[i]
					next.Task.Queued, next.Task.StartedAt = false, ptr(now())
					s.state(next)
				}
				return false
			}) {
				return
			}
			if next == nil {
				break
			}
			if next.Task.ContextSpeed != nil {
				s.executeContextSpeed(next)
			} else {
				s.executeStandardRun(next)
			}
		}
	}
}

type liveRunMonitor struct {
	s                                       *Service
	t                                       *runEntry
	cancel                                  context.CancelFunc
	inbox                                   *liveEventInbox
	beforeNames                             map[string]bool
	curInterval                             time.Duration
	ticker                                  *time.Ticker
	flushTimer                              *time.Timer
	flushCh                                 <-chan time.Time
	agg                                     *aggregate
	ec, mc                                  evidence.Cursor
	lastEventSeq, lastMemSeq                int64
	streamedEvents, streamedMemory, pending bool
	tailErr                                 error
	lastProgress, lastResources             time.Time
	resourcePending                         []ResourceSample
}

func (m *liveRunMonitor) bindRun(runPath, runID string, inputs json.RawMessage) {
	if m.agg != nil {
		return
	}
	m.agg = newAggregate(inputs)
	m.s.withLock(func() {
		m.t.Task.RunPath, m.t.Task.RunId, m.t.Progress = ptr(runPath), ptr(runID), clone(&m.agg.Progress)
		if m.t.Task.State != "cancelling" {
			m.t.Task.State = "running"
		}
		m.s.state(m.t)
	})
	resetTicker(&m.curInterval, m.ticker, fallbackTailInterval)
}
func (m *liveRunMonitor) ensureRunBound() {
	if m.agg != nil {
		return
	}
	entries, _ := os.ReadDir(m.t.root)
	for _, entry := range entries {
		if m.beforeNames[entry.Name()] || !entry.IsDir() {
			continue
		}
		cand := filepath.Join(m.t.root, entry.Name())
		if run, err := evidence.ReadRun(cand, ""); err == nil {
			m.bindRun(run.Path, run.ID, run.Inputs)
			return
		}
		if _, err := evidence.ReadRegularJSONObject(filepath.Join(cand, "batch.json")); err != nil {
			continue
		}
		subs, _ := os.ReadDir(filepath.Join(cand, "runs"))
		for _, sub := range subs {
			if sub.IsDir() {
				if run, err := evidence.ReadRun(filepath.Join(cand, "runs", sub.Name()), cand); err == nil {
					m.bindRun(run.Path, run.ID, run.Inputs)
					return
				}
			}
		}
	}
}
func (m *liveRunMonitor) appendResources(prevPhase string, pts []ResourceSample) {
	if str(m.agg.Progress.Phase) != prevPhase {
		m.pending = true
	}
	if len(pts) > 0 {
		m.s.withLock(func() { m.t.Resources = appendResources(m.t.Resources, pts) })
		m.resourcePending = appendResources(m.resourcePending, pts)
	}
}
func (m *liveRunMonitor) flushUpdates(force bool) {
	if m.agg == nil {
		return
	}
	progSnap, publishProg := clone(&m.agg.Progress), false
	if m.pending {
		if force || m.lastProgress.IsZero() || time.Since(m.lastProgress) >= liveProgressInterval {
			m.pending, m.lastProgress, publishProg = false, time.Now(), true
			if m.flushTimer != nil {
				m.flushTimer.Stop()
				m.flushCh = nil
			}
		} else if m.flushCh == nil {
			wait := max(liveProgressInterval-time.Since(m.lastProgress), time.Millisecond)
			if m.flushTimer == nil {
				m.flushTimer = time.NewTimer(wait)
			} else {
				m.flushTimer.Reset(wait)
			}
			m.flushCh = m.flushTimer.C
		}
	}
	var publishRes []ResourceSample
	if len(m.resourcePending) > 0 && (force || m.lastResources.IsZero() || time.Since(m.lastResources) >= time.Second) {
		publishRes, m.resourcePending, m.lastResources = m.resourcePending, nil, time.Now()
	}
	var taskID string
	var runID *string
	m.s.withLock(func() { m.t.Progress, taskID, runID = progSnap, m.t.Task.TaskId, cloneValPtr(m.t.Task.RunId) })
	if publishProg {
		m.s.pub("run.progress", map[string]any{"task_id": taskID, "run_id": runID, "progress": lightweightRunProgress(progSnap)})
	}
	if len(publishRes) > 0 {
		m.s.pub("run.resources", map[string]any{"task_id": taskID, "points": publishRes})
	}
}
func (m *liveRunMonitor) processLive(force bool) {
	evs := m.inbox.drain()
	if len(evs) == 0 && !force {
		return
	}
	for _, ev := range evs {
		if ev.Kind == inferyard.LiveEventRunCreated {
			if m.agg == nil && ev.RunPath != "" {
				if run, err := evidence.ReadRun(ev.RunPath, ""); err == nil {
					m.bindRun(ev.RunPath, cmp.Or(ev.RunID, run.ID), run.Inputs)
				}
			}
			continue
		}
		if ev.Kind != inferyard.LiveEventTrialEvent && ev.Kind != inferyard.LiveEventMemorySample {
			continue
		}
		m.ensureRunBound()
		rowMap := ev.rowMap
		if rowMap == nil && len(ev.Row) > 0 {
			rowMap, _ = unjson[map[string]any](ev.Row)
		}
		if m.agg == nil || rowMap == nil {
			continue
		}
		seq := int64Val(integer(rowMap["seq"]))
		if ev.Kind == inferyard.LiveEventTrialEvent {
			phase, evType := str(text(rowMap["phase"])), str(text(rowMap["event_type"]))
			if seq > m.lastEventSeq {
				m.lastEventSeq, m.streamedEvents, m.pending = seq, true, true
				m.agg.eventMap(seq, phase, evType, rowMap)
			} else if seq <= 0 && (evType == "content" || evType == "reasoning") {
				m.pending = true
				m.agg.eventMap(0, phase, evType, rowMap)
			}
		} else if seq > m.lastMemSeq {
			m.lastMemSeq, m.streamedMemory = seq, true
			prevPhase := str(m.agg.Progress.Phase)
			if pt, ok := m.agg.applyResourceMap(seq, rowMap); ok {
				m.appendResources(prevPhase, []ResourceSample{pt})
			}
		}
		if m.streamedEvents && m.streamedMemory {
			resetTicker(&m.curInterval, m.ticker, fallbackStreamedInterval)
		}
	}
	m.flushUpdates(force)
}
func (m *liveRunMonitor) pollFallback(force bool) {
	m.ensureRunBound()
	p := withMu(&m.s.mu, func() string { return str(m.t.Task.RunPath) })
	if m.agg == nil || p == "" {
		return
	}
	tail := func(name string, cur *evidence.Cursor, lastSeq *int64) ([]evidence.Record, bool) {
		rows, c, e := evidence.Tail(filepath.Join(p, name), *cur)
		if os.IsNotExist(e) {
			rows, c, e = evidence.TailLog(p, name, *cur)
		}
		if e != nil && !os.IsNotExist(e) {
			m.tailErr = e
			m.cancel()
			return nil, false
		}
		*cur = c
		out := rows[:0]
		for _, r := range rows {
			if r.Seq > *lastSeq {
				*lastSeq, out = r.Seq, append(out, r)
			}
		}
		return out, true
	}
	if !m.streamedEvents {
		rows, ok := tail("events.jsonl", &m.ec, &m.lastEventSeq)
		if !ok {
			return
		}
		if len(rows) > 0 {
			m.agg.events(rows)
			m.pending = true
		}
	}
	if !m.streamedMemory {
		rows, ok := tail("memory.jsonl", &m.mc, &m.lastMemSeq)
		if !ok {
			return
		}
		if len(rows) > 0 {
			m.appendResources(str(m.agg.Progress.Phase), m.agg.resources(rows))
		}
	}
	m.flushUpdates(force)
}

func (s *Service) stopEngineOnPrepFail(ctx context.Context) *ApiError {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	return s.stopEngineForHandoff(cleanup)
}
func (s *Service) beginRunCtx(t *runEntry, speedStage string) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(s.ctx)
	s.withLock(func() {
		t.cancel = cancel
		if speedStage != "" {
			t.Task.ContextSpeed.Stage, t.commandActive = speedStage, true
			if t.Task.State != "cancelling" {
				t.Task.State = "running"
			}
			s.state(t)
		}
		if t.Task.State == "cancelling" {
			cancel()
		}
	})
	return ctx, cancel
}
func (s *Service) executeStandardRun(t *runEntry) {
	ctx, cancel := s.beginRunCtx(t, "")
	defer cancel()
	if t.local != nil {
		defer func() {
			if ctx.Err() != nil && t.local.reused == nil {
				if failure := s.stopEngineOnPrepFail(ctx); failure != nil {
					s.withLock(func() { t.Task.Error = failure; s.state(t) })
				}
			}
		}()
		if failure := s.prepareCandidateRun(ctx, t); failure != nil {
			s.cleanupRunDirs(t)
			s.withLock(func() {
				t.Task.State, t.Task.Error, t.Task.FinishedAt = pickStr(ctx.Err() != nil || failure.Code == "cancelled", "cancelled", "failed"), failure, ptr(now())
				s.state(t)
			})
			return
		}
	}
	inbox, before := newLiveEventInbox(), map[string]bool{}
	if entries, err := os.ReadDir(t.root); err == nil {
		for _, entry := range entries {
			before[entry.Name()] = true
		}
	}
	mon := &liveRunMonitor{s: s, t: t, cancel: cancel, inbox: inbox, beforeNames: before, curInterval: fallbackDiscoveryInterval, ticker: time.NewTicker(fallbackDiscoveryInterval)}
	defer func() {
		mon.ticker.Stop()
		if mon.flushTimer != nil {
			mon.flushTimer.Stop()
		}
	}()
	exclusivity, done := s.startRunExclusivity(ctx, t), make(chan runExecResult, 1)
	s.withLock(func() { t.commandActive = true })
	go func() { done <- s.executeRunInProcess(ctx, t, newInboxLiveEmitter(inbox)) }()
	var outcome runExecResult
	for doneLoop := false; !doneLoop; {
		select {
		case <-mon.inbox.wake:
			mon.processLive(false)
		case <-mon.flushCh:
			mon.flushCh = nil
			mon.flushUpdates(true)
		case <-mon.ticker.C:
			mon.processLive(false)
			if mon.agg == nil || !mon.streamedEvents || !mon.streamedMemory {
				mon.pollFallback(false)
			}
			exclusivity.poll(ctx, t)
		case outcome = <-done:
			mon.processLive(false)
			mon.pollFallback(true)
			mon.flushUpdates(true)
			doneLoop = true
		}
	}
	exclusivity.finish(t)
	if t.local != nil {
		s.cleanupRunDirs(t)
	}
	s.withLock(func() {
		t.commandActive, t.Task.FinishedAt, t.Task.Exit = false, ptr(now()), buildRunExit(outcome.res, mon.agg)
		switch {
		case mon.tailErr != nil, outcome.err != nil && outcome.res.ExitCode != inferyard.ExitCancelled && ctx.Err() == nil:
			t.Task.State, t.Task.Error = "failed", Err("internal_error")
		case outcome.res.ExitCode == inferyard.ExitCancelled || ctx.Err() != nil:
			t.Task.State, t.Task.Error = "cancelled", nil
			if ctx.Err() != nil {
				t.Task.Exit.ExitCode = inferyard.ExitCancelled
			}
		case outcome.res.ExitCode == inferyard.ExitComplete || outcome.res.ExitCode == inferyard.ExitIncomplete:
			t.Task.State, t.Task.Error = "done", nil
		default:
			t.Task.State, t.Task.Error = "failed", runtimeResultError(outcome.res)
		}
		s.pruneTerminalRunsLocked()
		s.state(t)
	})
}

func safeWorkspaceDirectChildDir(workspace, category, target string) (string, bool) {
	ws, cat, raw := strings.TrimSpace(workspace), strings.TrimSpace(category), strings.TrimSpace(target)
	if ws == "" || cat == "" || raw == "" || strings.ContainsRune(raw, 0) || isSymlinkPath(ws) {
		return "", false
	}
	canonWS, err := canonical(ws)
	if err != nil || !filepath.IsAbs(canonWS) {
		return "", false
	}
	catDir, cleanTarget := filepath.Join(canonWS, cat), filepath.Clean(raw)
	base := filepath.Base(cleanTarget)
	if !isNonSymlinkDir(catDir) || !isNonSymlinkDir(cleanTarget) || base == "" || base == "." || base == ".." || strings.ContainsAny(base, `/\`) {
		return "", false
	}
	canonParent, err := canonical(filepath.Dir(cleanTarget))
	directChild := filepath.Join(catDir, base)
	if err != nil || !sameFileOrPath(canonParent, catDir) || !isNonSymlinkDir(directChild) || !sameFileOrPath(directChild, cleanTarget) {
		return "", false
	}
	return directChild, true
}
func parentDirIfNonEmpty(p string) string {
	return pickStr(strings.TrimSpace(p) != "", filepath.Dir(strings.TrimSpace(p)), "")
}
func (s *Service) cleanupRunDirs(t *runEntry) {
	ws := str(workspaceRoot(s.userSettings()))
	if t == nil || strings.TrimSpace(ws) == "" {
		return
	}
	sameP := func(a, b string) bool {
		a, b = strings.TrimSpace(a), strings.TrimSpace(b)
		return a != "" && b != "" && sameFileOrPath(cleanOrCanonical(a), cleanOrCanonical(b))
	}
	type cleanTarget struct{ cat, dir, wantBase string }
	var targets []cleanTarget
	s.withLock(func() {
		if t.Task.ContextSpeed != nil {
			if ops, id := strings.TrimSpace(t.Task.ContextSpeed.Operations), strings.TrimSpace(t.Task.TaskId); ops != "" && id != "" && !strings.ContainsAny(id, `/\:.`) {
				targets = append(targets, cleanTarget{"context-speed-operations", ops, id})
			}
		} else if t.local != nil {
			targets = append(targets,
				cleanTarget{"candidates", parentDirIfNonEmpty(cmp.Or(strings.TrimSpace(t.local.candidate), strings.TrimSpace(str(t.Task.CandidatePath)))), ""},
				cleanTarget{"bound", cmp.Or(parentDirIfNonEmpty(str(t.Task.ConfigPath)), strings.TrimSpace(t.local.boundDir)), ""},
			)
		}
	})
	for _, ct := range targets {
		safe, ok := safeWorkspaceDirectChildDir(ws, ct.cat, ct.dir)
		if !ok || (ct.wantBase != "" && filepath.Base(safe) != ct.wantBase) {
			continue
		}
		if !withMu(&s.mu, func() bool {
			return slices.ContainsFunc(s.runs, func(r *runEntry) bool {
				return r != nil && r != t && !terminal(r.Task.State) &&
					((r.local != nil && (sameP(parentDirIfNonEmpty(r.local.candidate), safe) || sameP(r.local.boundDir, safe))) ||
						sameP(parentDirIfNonEmpty(str(r.Task.CandidatePath)), safe) || sameP(parentDirIfNonEmpty(str(r.Task.ConfigPath)), safe) ||
						(r.Task.ContextSpeed != nil && sameP(r.Task.ContextSpeed.Operations, safe)))
			})
		}) {
			_ = os.RemoveAll(safe)
		}
	}
}

type ExclusivityEvidence struct {
	DetectedAt  string               `json:"detected_at,omitempty"`
	Source      string               `json:"source,omitempty"`
	Port        int                  `json:"port,omitempty"`
	SelfPID     int                  `json:"self_pid,omitempty"`
	ExcludePIDs []int                `json:"exclude_pids,omitempty"`
	Clients     []string             `json:"clients,omitempty"`
	Connections []ExternalConnDetail `json:"connections,omitempty"`
}
type exclusivityStore struct{ Runs, Reports map[string]string }

func validExclusivityStatus(st string) bool {
	return st == ExclusivityExclusive || st == ExclusivityExternal || st == ExclusivityUnknown
}
func mergeExclusivityStatus(cur, next string) string {
	switch {
	case cur == ExclusivityExternal || next == ExclusivityExternal:
		return ExclusivityExternal
	case cur == "":
		return pickStr(validExclusivityStatus(next), next, ExclusivityUnknown)
	case cur == ExclusivityExclusive && next == ExclusivityExclusive:
		return ExclusivityExclusive
	}
	return ExclusivityUnknown
}
func aggregateRunExclusivity(runs map[string]string, runIDs []string) string {
	status := ""
	for _, id := range runIDs {
		st := runs[strings.TrimSpace(id)]
		status = mergeExclusivityStatus(status, pickStr(validExclusivityStatus(st), st, ExclusivityUnknown))
	}
	return cmp.Or(status, ExclusivityUnknown)
}
func (s *Service) loadExclusivityStore() exclusivityStore {
	out := exclusivityStore{map[string]string{}, map[string]string{}}
	s.exclusivityMu.Lock()
	defer s.exclusivityMu.Unlock()
	_, _ = s.withWorkspaceDB("", false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		recs, err := wdb.ListExclusivity(ctx, store.Budget{MaxRows: 100000})
		for _, r := range recs {
			if !validExclusivityStatus(r.Status) {
				continue
			}
			if r.Kind == "run" {
				out.Runs[r.TargetID] = r.Status
			} else if r.Kind == "report" {
				out.Reports[r.TargetID] = r.Status
			}
		}
		return err
	})
	return out
}
func (s *Service) ReportExclusivity(reportRef string) string {
	ref := strings.TrimSpace(reportRef)
	if ref == "" {
		return ExclusivityUnknown
	}
	st := s.loadExclusivityStore()
	for _, v := range []string{st.Reports[ref], st.Reports[filepath.Base(ref)], st.Runs[ref]} {
		if validExclusivityStatus(v) {
			return v
		}
	}
	if meta, err := s.reportMeta(ref); err == nil {
		if ids := slices.DeleteFunc(slices.Clone(meta.runIDs), func(id string) bool { return id == "" }); len(ids) > 0 {
			return aggregateRunExclusivity(st.Runs, ids)
		}
	}
	return ExclusivityUnknown
}
func (s *Service) ReportExclusivities(reports []ReportSummary) map[string]string {
	out := make(map[string]string, len(reports))
	if len(reports) == 0 {
		return out
	}
	st := s.loadExclusivityStore()
	for _, rep := range reports {
		id := strings.TrimSpace(rep.ReportId)
		if id == "" {
			continue
		}
		if v := st.Reports[id]; validExclusivityStatus(v) {
			out[id] = v
			continue
		}
		runIDs := rep.RunIds
		if len(runIDs) == 0 {
			for _, rs := range rep.RunSummaries {
				if rs.RunID != "" {
					runIDs = append(runIDs, rs.RunID)
				}
			}
		}
		out[id] = aggregateRunExclusivity(st.Runs, runIDs)
	}
	return out
}
func (s *Service) recordRunExclusivityWithEvidence(runID, status string, ev *ExclusivityEvidence) {
	id := strings.TrimSpace(runID)
	if id == "" || !validExclusivityStatus(status) {
		return
	}
	detailsJSON := ""
	if status == ExclusivityExternal && ev != nil {
		if raw, err := json.Marshal(clone(*ev)); err == nil {
			detailsJSON = string(raw)
		}
	}
	s.exclusivityMu.Lock()
	defer s.exclusivityMu.Unlock()
	_, _ = s.withWorkspaceDB("", true, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		return wdb.UpsertExclusivity(ctx, store.ExclusivityRecord{Kind: "run", TargetID: id, Status: status, DetailsJSON: detailsJSON})
	})
}
func (s *Service) recordReportExclusivity(reportID string, runIDs []string) {
	id, cleaned := strings.TrimSpace(reportID), []string(nil)
	for _, r := range runIDs {
		if t := strings.TrimSpace(r); t != "" {
			cleaned = append(cleaned, t)
		}
	}
	if id == "" || len(cleaned) == 0 {
		return
	}
	s.exclusivityMu.Lock()
	defer s.exclusivityMu.Unlock()
	_, _ = s.withWorkspaceDB("", true, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		if runsMap, err := wdb.GetExclusivityStatuses(ctx, "run", cleaned); err == nil {
			if status := aggregateRunExclusivity(runsMap, cleaned); status != ExclusivityUnknown {
				_ = wdb.UpsertExclusivity(ctx, store.ExclusivityRecord{Kind: "report", TargetID: id, Status: status})
			}
		}
		return nil
	})
}

type runExclusivityTracker struct {
	service          *Service
	port             int
	excludePIDs      []int
	mu               sync.Mutex
	status           string
	evidence         *ExclusivityEvidence
	lastProbe        time.Time
	probing, stopped bool
	initDone         chan struct{}
	pollCtx          context.Context
	pollCancel       context.CancelFunc
	wg               sync.WaitGroup
}

func (s *Service) resolveRunProbeTarget(t *runEntry) (int, []int) {
	var port int
	var pids []int
	add := func(p, pid int) {
		if port <= 0 && p > 0 {
			port = p
		}
		if pid > 0 {
			pids = append(pids, pid)
		}
	}
	add(portFromEndpoint(t.probeEndpoint), t.probePID)
	if port <= 0 && t.local != nil && t.local.bound != nil {
		add(portFromEndpoint(t.local.bound.Endpoint), int(t.local.bound.Pid))
	}
	if port <= 0 && str(t.Task.ConfigPath) != "" {
		var cfg struct {
			Endpoint struct {
				URL       string `toml:"url"`
				ServerPID int64  `toml:"server_pid"`
			} `toml:"endpoint"`
		}
		if _, err := toml.DecodeFile(*t.Task.ConfigPath, &cfg); err == nil {
			add(portFromEndpoint(cfg.Endpoint.URL), int(max(int64(0), cfg.Endpoint.ServerPID)))
		}
	}
	if port <= 0 && str(t.Task.ResumeFrom) != "" {
		if raw, err := os.ReadFile(filepath.Join(*t.Task.ResumeFrom, "inputs.json")); err == nil {
			if ep := obj(payload(raw, "config")["endpoint"]); ep != nil {
				add(portFromEndpoint(str(text(ep["url"]))), int(max(int64(0), int64Val(integer(ep["server_pid"])))))
			}
		}
	}
	if port <= 0 && t.Task.ContextSpeed != nil {
		eng := s.Engine()
		add(portFromEndpoint(eng.Endpoint), int(eng.Pid))
	}
	if port > 0 {
		pids = append(pids, s.managedPIDsOnPort(port)...)
	}
	return port, pids
}
func descendantPIDsOf(rootPID int) []int {
	rows, err := proctree.TableFresh()
	if runtime.GOOS == "windows" || rootPID <= 0 || err != nil {
		return nil
	}
	children := map[int64][]int64{}
	for _, r := range rows {
		children[r.Parent] = append(children[r.Parent], r.PID)
	}
	var out []int
	for q, seen := []int64{int64(rootPID)}, map[int64]bool{int64(rootPID): true}; len(q) > 0; q = q[1:] {
		for _, ch := range children[q[0]] {
			if !seen[ch] && ch > 0 {
				seen[ch], out, q = true, append(out, int(ch)), append(q, ch)
			}
		}
	}
	return out
}
func (s *Service) startRunExclusivity(ctx context.Context, t *runEntry) *runExclusivityTracker {
	port, excludePIDs := s.resolveRunProbeTarget(t)
	if t != nil && t.initialExclusivity == ExclusivityExternal {
		var ev ExclusivityEvidence
		if t.initialEvidence != nil && (port <= 0 || t.initialEvidence.Port <= 0 || t.initialEvidence.Port == port) {
			ev = clone(*t.initialEvidence)
		}
		ev.Source, ev.Port, ev.SelfPID, ev.DetectedAt = "initial", cmp.Or(ev.Port, port), cmp.Or(ev.SelfPID, os.Getpid()), cmp.Or(ev.DetectedAt, now())
		if len(ev.ExcludePIDs) == 0 {
			ev.ExcludePIDs = proctree.UniquePositivePIDs(append([]int{ev.SelfPID}, excludePIDs...))
			slices.Sort(ev.ExcludePIDs)
		}
		s.withLock(func() { t.Task.Exclusivity = ExclusivityExternal })
		return &runExclusivityTracker{service: s, port: port, status: ExclusivityExternal, evidence: &ev}
	}
	pollCtx, pollCancel := context.WithCancel(cmp.Or[context.Context](ctx, context.Background()))
	tr := &runExclusivityTracker{service: s, port: port, excludePIDs: excludePIDs, pollCtx: pollCtx, pollCancel: pollCancel}
	if port <= 0 {
		pollCancel()
		tr.status = ExclusivityUnknown
		s.withLock(func() { t.Task.Exclusivity = ExclusivityUnknown })
		return tr
	}
	tr.initDone = make(chan struct{})
	go func() { defer close(tr.initDone); tr.probeNow(ctx, t) }()
	return tr
}
func (tr *runExclusivityTracker) poll(ctx context.Context, t *runEntry) {
	if tr == nil || tr.port <= 0 {
		return
	}
	if tr.initDone != nil {
		select {
		case <-tr.initDone:
		default:
			return
		}
	}
	tr.mu.Lock()
	if tr.stopped || tr.probing || tr.status == ExclusivityExternal || (!tr.lastProbe.IsZero() && time.Since(tr.lastProbe) < exclusivityPollInterval) {
		tr.mu.Unlock()
		return
	}
	tr.probing = true
	probeCtx := cmp.Or[context.Context](tr.pollCtx, ctx)
	tr.wg.Add(1)
	tr.mu.Unlock()
	go func() {
		defer tr.wg.Done()
		defer func() { tr.mu.Lock(); tr.probing = false; tr.mu.Unlock() }()
		tr.probeNow(probeCtx, t)
	}()
}
func (tr *runExclusivityTracker) probeNow(ctx context.Context, t *runEntry) {
	res := ProbePortExternalConnections(ctx, tr.port, tr.excludePIDs)
	if ctx != nil && ctx.Err() != nil && res.Status == ExclusivityUnknown {
		return
	}
	nowAt := time.Now()
	tr.mu.Lock()
	if tr.stopped {
		tr.mu.Unlock()
		return
	}
	tr.status = pickStr(tr.status == "", res.Status, mergeExclusivityStatus(tr.status, res.Status))
	if res.Status == ExclusivityExternal && tr.evidence == nil {
		selfPID, exc := cmp.Or(res.SelfPID, os.Getpid()), slices.Clone(res.ExcludePIDs)
		if len(exc) == 0 {
			exc = proctree.UniquePositivePIDs(append([]int{selfPID}, tr.excludePIDs...))
			slices.Sort(exc)
		}
		tr.evidence = &ExclusivityEvidence{
			DetectedAt: cmp.Or(res.DetectedAt, nowAt.UTC().Format(time.RFC3339Nano)), Source: "probe",
			Port: cmp.Or(res.Port, tr.port), SelfPID: selfPID, ExcludePIDs: exc,
			Clients: slices.Clone(res.Clients), Connections: slices.Clone(res.Connections),
		}
	}
	tr.lastProbe = nowAt
	status := tr.status
	tr.mu.Unlock()
	tr.service.withLock(func() { t.Task.Exclusivity = status })
}
func (tr *runExclusivityTracker) finish(t *runEntry) {
	if tr == nil {
		return
	}
	if tr.initDone != nil {
		<-tr.initDone
	}
	tr.mu.Lock()
	tr.stopped = true
	pollCancel := tr.pollCancel
	tr.mu.Unlock()
	if pollCancel != nil {
		pollCancel()
	}
	tr.wg.Wait()
	tr.mu.Lock()
	status, ev := tr.status, clone(tr.evidence)
	tr.mu.Unlock()
	status = pickStr(validExclusivityStatus(status), status, ExclusivityUnknown)
	var ids []string
	tr.service.withLock(func() {
		t.Task.Exclusivity, ids = status, []string{str(t.Task.RunId)}
		if t.Task.ContextSpeed != nil && t.Task.ContextSpeed.Batch != nil {
			for _, r := range t.Task.ContextSpeed.Batch.Runs {
				ids = append(ids, r.RunID)
			}
		}
	})
	for _, id := range ids {
		if id != "" {
			tr.service.recordRunExclusivityWithEvidence(id, status, ev)
		}
	}
}

const RunParamsTierBalanced, RunParamsTierMemory, RunParamsTierThroughput, RunParamsTierCustom = "balanced", "memory", "throughput", "custom"

type RunParams struct {
	ContextSize         int64    `json:"context_size"`
	GPULayers           *int     `json:"gpu_layers,omitempty"`
	Threads             *int     `json:"threads,omitempty"`
	FlashAttn           string   `json:"flash_attn,omitempty"`
	KVCacheType         string   `json:"kv_cache_type,omitempty"`
	ParallelSlots       string   `json:"parallel_slots,omitempty"`
	BatchSize           string   `json:"batch_size,omitempty"`
	UBatchSize          string   `json:"ubatch_size,omitempty"`
	SpecDraftMax        string   `json:"spec_draft_n_max,omitempty"`
	GPUMemoryUtil       string   `json:"gpu_memory_utilization,omitempty"`
	TensorParallel      string   `json:"tensor_parallel_size,omitempty"`
	KVCacheDtype        string   `json:"kv_cache_dtype,omitempty"`
	MaxNumSeqs          string   `json:"max_num_seqs,omitempty"`
	MaxTokens           string   `json:"max_tokens,omitempty"`
	MLXKVBits           string   `json:"mlx_kv_bits,omitempty"`
	MLXKVGroupSize      string   `json:"mlx_kv_group_size,omitempty"`
	MLXQuantizedKVStart string   `json:"mlx_quantized_kv_start,omitempty"`
	MLXPrefillStepSize  string   `json:"mlx_prefill_step_size,omitempty"`
	MLXMaxKVSize        string   `json:"mlx_max_kv_size,omitempty"`
	OMLXMaxConc         string   `json:"omlx_max_concurrent_requests,omitempty"`
	OMLXMemGuard        string   `json:"omlx_memory_guard,omitempty"`
	OMLXHotCache        string   `json:"omlx_hot_cache_max_size,omitempty"`
	OMLXSSDCache        string   `json:"omlx_paged_ssd_cache_max_size,omitempty"`
	OMLXNoCache         string   `json:"omlx_no_cache,omitempty"`
	SplashKVFormat      string   `json:"splash_kv_format,omitempty"`
	SplashStateFormat   string   `json:"splash_state_format,omitempty"`
	SplashWeights       string   `json:"splash_weights,omitempty"`
	SplashActivations   string   `json:"splash_activations,omitempty"`
	SplashVerifyRows    string   `json:"splash_verify_rows,omitempty"`
	SplashMaxConc       string   `json:"splash_max_concurrent_requests,omitempty"`
	SplashMaxMemory     string   `json:"splash_max_memory,omitempty"`
	SplashDisableANE    string   `json:"splash_disable_ane,omitempty"`
	SplashLanguageOnly  string   `json:"splash_language_only,omitempty"`
	ExtraArgs           []string `json:"extra_args,omitempty"`
}

type RunParamField string

const (
	RunParamGPULayers, RunParamThreads, RunParamFlashAttn, RunParamKVCacheType              RunParamField = "gpu_layers", "threads", "flash_attn", "kv_cache_type"
	RunParamParallelSlots, RunParamBatchSize, RunParamUBatchSize, RunParamSpecDraftMax      RunParamField = "parallel_slots", "batch_size", "ubatch_size", "spec_draft_n_max"
	RunParamGPUMemoryUtil, RunParamTensorParallel, RunParamKVCacheDtype, RunParamMaxNumSeqs RunParamField = "gpu_memory_utilization", "tensor_parallel_size", "kv_cache_dtype", "max_num_seqs"
	RunParamMaxTokens, RunParamMLXKVBits, RunParamMLXKVGroupSize                            RunParamField = "max_tokens", "mlx_kv_bits", "mlx_kv_group_size"
	RunParamMLXQuantizedKVStart, RunParamMLXPrefillStepSize, RunParamMLXMaxKVSize           RunParamField = "mlx_quantized_kv_start", "mlx_prefill_step_size", "mlx_max_kv_size"
	RunParamOMLXMaxConc, RunParamOMLXMemGuard, RunParamOMLXHotCache                         RunParamField = "omlx_max_concurrent_requests", "omlx_memory_guard", "omlx_hot_cache_max_size"
	RunParamOMLXSSDCache, RunParamOMLXNoCache                                               RunParamField = "omlx_paged_ssd_cache_max_size", "omlx_no_cache"
	RunParamSplashKVFormat, RunParamSplashStateFormat, RunParamSplashWeights                RunParamField = "splash_kv_format", "splash_state_format", "splash_weights"
	RunParamSplashActivations, RunParamSplashVerifyRows, RunParamSplashMaxConc              RunParamField = "splash_activations", "splash_verify_rows", "splash_max_concurrent_requests"
	RunParamSplashMaxMemory, RunParamSplashDisableANE, RunParamSplashLanguageOnly           RunParamField = "splash_max_memory", "splash_disable_ane", "splash_language_only"
)

type runParamSpec struct {
	key               string
	names             []string
	boolean, flagOnly bool
	field             func(*RunParams) *string
}

var (
	llamaSpecs = []runParamSpec{
		{"-fa", []string{"-fa", "--flash-attn"}, true, false, func(p *RunParams) *string { return &p.FlashAttn }},
		{"-ctk", []string{"-ctk", "--cache-type-k"}, false, false, nil},
		{"-ctv", []string{"-ctv", "--cache-type-v"}, false, false, nil},
		{"-np", []string{"-np", "--parallel"}, false, false, func(p *RunParams) *string { return &p.ParallelSlots }},
		{"-b", []string{"-b", "--batch-size"}, false, false, func(p *RunParams) *string { return &p.BatchSize }},
		{"-ub", []string{"-ub", "--ubatch-size"}, false, false, func(p *RunParams) *string { return &p.UBatchSize }},
		{"--spec-draft-n-max", []string{"--spec-draft-n-max", "--draft-max", "--draft-n", "--draft"}, false, false, func(p *RunParams) *string { return &p.SpecDraftMax }},
		{"-ngl", []string{"--n-gpu-layers", "-ngl", "--gpu-layers"}, false, false, nil},
		{"-t", []string{"--threads", "-t"}, false, false, nil},
	}
	vllmSpecs = []runParamSpec{
		{"--gpu-memory-utilization", []string{"--gpu-memory-utilization", "--device-memory-utilization"}, false, false, func(p *RunParams) *string { return &p.GPUMemoryUtil }},
		{"--tensor-parallel-size", []string{"--tensor-parallel-size", "-tp"}, false, false, func(p *RunParams) *string { return &p.TensorParallel }},
		{"--kv-cache-dtype", []string{"--kv-cache-dtype"}, false, false, func(p *RunParams) *string { return &p.KVCacheDtype }},
		{"--max-num-seqs", []string{"--max-num-seqs"}, false, false, func(p *RunParams) *string { return &p.MaxNumSeqs }},
	}
	mlxSpecs = []runParamSpec{
		{"--max-tokens", []string{"--max-tokens"}, false, false, func(p *RunParams) *string { return &p.MaxTokens }},
		{"--kv-bits", []string{"--kv-bits"}, false, false, func(p *RunParams) *string { return &p.MLXKVBits }},
		{"--kv-group-size", []string{"--kv-group-size"}, false, false, func(p *RunParams) *string { return &p.MLXKVGroupSize }},
		{"--quantized-kv-start", []string{"--quantized-kv-start"}, false, false, func(p *RunParams) *string { return &p.MLXQuantizedKVStart }},
		{"--prefill-step-size", []string{"--prefill-step-size"}, false, false, func(p *RunParams) *string { return &p.MLXPrefillStepSize }},
		{"--max-kv-size", []string{"--max-kv-size"}, false, false, func(p *RunParams) *string { return &p.MLXMaxKVSize }},
	}
	omlxSpecs = []runParamSpec{
		{"--max-concurrent-requests", []string{"--max-concurrent-requests"}, false, false, func(p *RunParams) *string { return &p.OMLXMaxConc }},
		{"--memory-guard", []string{"--memory-guard"}, false, false, func(p *RunParams) *string { return &p.OMLXMemGuard }},
		{"--hot-cache-max-size", []string{"--hot-cache-max-size"}, false, false, func(p *RunParams) *string { return &p.OMLXHotCache }},
		{"--paged-ssd-cache-max-size", []string{"--paged-ssd-cache-max-size"}, false, false, func(p *RunParams) *string { return &p.OMLXSSDCache }},
		{"--no-cache", []string{"--no-cache"}, false, true, func(p *RunParams) *string { return &p.OMLXNoCache }},
	}
	splashSpecs = []runParamSpec{
		{"--kv-format", []string{"--kv-format"}, false, false, func(p *RunParams) *string { return &p.SplashKVFormat }},
		{"--state-format", []string{"--state-format"}, false, false, func(p *RunParams) *string { return &p.SplashStateFormat }},
		{"--weights", []string{"--weights"}, false, false, func(p *RunParams) *string { return &p.SplashWeights }},
		{"--activations", []string{"--activations"}, false, false, func(p *RunParams) *string { return &p.SplashActivations }},
		{"--verify-rows", []string{"--verify-rows"}, false, false, func(p *RunParams) *string { return &p.SplashVerifyRows }},
		{"--max-concurrent-requests", []string{"--max-concurrent-requests"}, false, false, func(p *RunParams) *string { return &p.SplashMaxConc }},
		{"--max-memory", []string{"--max-memory"}, false, false, func(p *RunParams) *string { return &p.SplashMaxMemory }},
		{"--disable-ane", []string{"--disable-ane"}, false, true, func(p *RunParams) *string { return &p.SplashDisableANE }},
		{"--language-only", []string{"--language-only"}, false, true, func(p *RunParams) *string { return &p.SplashLanguageOnly }},
	}
	drawerRunParamValues = map[string][]string{
		"-np": {"2", "4"}, "--gpu-memory-utilization": {"0.85", "0.90", "0.95"}, "--tensor-parallel-size": {"2", "4"},
		"--kv-cache-dtype": {"fp8"}, "--max-num-seqs": {"16", "64", "256"}, "--max-tokens": {"4096", "8192", "16384"},
		"-ctk": {"f16", "q8_0", "q4_0"}, "-fa": {"on"}, "--max-concurrent-requests": {"1", "2", "4", "8", "16", "32", "64"},
		"--memory-guard": {"safe", "balanced", "aggressive"}, "--hot-cache-max-size": {"2GB", "4GB", "8GB", "16GB"},
		"--paged-ssd-cache-max-size": {"0", "10GB", "20GB", "50GB"}, "--no-cache": {"on"},
		"--kv-format": {"int8", "bf16", "nvfp4", "q4_gs32_zpf16"}, "--state-format": {"fp32", "bf16"},
		"--weights": {"original", "auto"}, "--activations": {"auto", "bf16"},
		"--verify-rows": {"auto", "all"}, "--max-memory": {"16G", "24G", "32G", "48G", "64G", "96G", "128G"},
		"--disable-ane": {"on"}, "--language-only": {"on"},
	}
	llamaFieldKeys = map[RunParamField][]string{
		RunParamGPULayers: {"-ngl"}, RunParamThreads: {"-t"}, RunParamFlashAttn: {"-fa"}, RunParamKVCacheType: {"-ctk", "-ctv"},
		RunParamParallelSlots: {"-np"}, RunParamBatchSize: {"-b"}, RunParamUBatchSize: {"-ub"}, RunParamSpecDraftMax: {"--spec-draft-n-max"},
	}
	runParamsTierPresets = map[[2]string]RunParams{
		{"llama-cpp", RunParamsTierMemory}:     {FlashAttn: "on", KVCacheType: "q8_0"},
		{"llama-cpp", RunParamsTierThroughput}: {FlashAttn: "on", KVCacheType: "q8_0", ParallelSlots: "4"},
		{"vllm", RunParamsTierMemory}:          {GPUMemoryUtil: "0.85", KVCacheDtype: "fp8", MaxNumSeqs: "16"},
		{"vllm", RunParamsTierThroughput}:      {GPUMemoryUtil: "0.95", KVCacheDtype: "fp8", MaxNumSeqs: "256"},
		{"mlx-lm", RunParamsTierMemory}:        {MaxTokens: "4096"},
		{"mlx-lm", RunParamsTierThroughput}:    {MaxTokens: "8192"},
		{"omlx", RunParamsTierMemory}:          {OMLXMemGuard: "safe", OMLXHotCache: "2GB", OMLXMaxConc: "1"},
		{"omlx", RunParamsTierThroughput}:      {OMLXMemGuard: "balanced", OMLXHotCache: "8GB", OMLXMaxConc: "8"},
		{"splash", RunParamsTierMemory}:        {SplashKVFormat: "int8", SplashStateFormat: "bf16", SplashMaxConc: "1"},
		{"splash", RunParamsTierThroughput}:    {SplashKVFormat: "int8", SplashMaxConc: "4"},
	}
)

func isLlamaFamily(family string) bool { return family == "" || family == "llama-cpp" }
func runParamSpecsForFamily(family string) []runParamSpec {
	return map[string][]runParamSpec{"": llamaSpecs, "llama-cpp": llamaSpecs, "vllm": vllmSpecs, "mlx-lm": mlxSpecs, "omlx": omlxSpecs, "splash": splashSpecs}[family]
}
func selectSpecsByKeys(specs []runParamSpec, keys ...string) (out []runParamSpec) {
	for _, s := range specs {
		if slices.Contains(keys, s.key) {
			out = append(out, s)
		}
	}
	return out
}

type runParamSpan struct {
	start, end  int
	val         string
	valid, bare bool
}

func canonicalParamFlag(f string) string {
	return pickStr(strings.HasPrefix(f, "--"), strings.ReplaceAll(f, "_", "-"), f)
}
func collectRunParamSpans(extra []string, specs []runParamSpec) map[string][]runParamSpan {
	return collectRunParamSpansMode(extra, specs, true)
}
func collectRunParamSpansMode(extra []string, specs []runParamSpec, normalizeLong bool) map[string][]runParamSpan {
	out := map[string][]runParamSpan{}
	for i := 0; i < len(extra); i++ {
		rawFlag, val, hasEq := strings.Cut(strings.TrimSpace(extra[i]), "=")
		flagName := pickStr(normalizeLong, canonicalParamFlag(rawFlag), rawFlag)
		idx := slices.IndexFunc(specs, func(s runParamSpec) bool { return slices.Contains(s.names, flagName) })
		if idx < 0 {
			continue
		}
		spec := specs[idx]
		var sp runParamSpan
		switch {
		case spec.flagOnly:
			sp = runParamSpan{i, i, pickStr(hasEq, val, "on"), !hasEq, !hasEq}
		case hasEq:
			sp = runParamSpan{i, i, val, true, false}
		case i+1 < len(extra) && isExtraValueToken(extra[i+1]):
			sp = runParamSpan{i, i + 1, extra[i+1], true, false}
			i++
		case spec.boolean:
			sp = runParamSpan{i, i, "on", true, true}
		default:
			sp = runParamSpan{i, i, "", false, false}
		}
		out[spec.key] = append(out[spec.key], sp)
	}
	return out
}
func effectiveRunParamValue(spans []runParamSpan) (string, bool) {
	if len(spans) == 0 || slices.ContainsFunc(spans, func(sp runParamSpan) bool { return !sp.valid || sp.bare != spans[0].bare }) {
		return "", false
	}
	last := spans[len(spans)-1].val
	return last, last != ""
}
func ParseRunParams(family string, req StandaloneStartRequest) RunParams {
	return parseRunParams(family, req, false, func(string, string) bool { return true })
}
func ParseDrawerRunParams(family string, req StandaloneStartRequest) RunParams {
	return parseRunParams(family, req, true, func(flag, val string) bool { return slices.Contains(drawerRunParamValues[flag], val) })
}
func parseRunParams(family string, req StandaloneStartRequest, perOccurrence bool, allow func(flag, value string) bool) RunParams {
	p, extra, consumed := RunParams{ContextSize: req.ContextSize, GPULayers: cloneValPtr(req.GPULayers), Threads: cloneValPtr(req.Threads)}, req.ExtraArgs, make([]bool, len(req.ExtraArgs))
	mark := func(spans ...runParamSpan) {
		for _, sp := range spans {
			for k := sp.start; k <= sp.end; k++ {
				consumed[k] = true
			}
		}
	}
	specs := runParamSpecsForFamily(family)
	spans := collectRunParamSpansMode(extra, specs, !perOccurrence)
	for _, spec := range specs {
		if spec.field == nil {
			continue
		}
		group := spans[spec.key]
		if perOccurrence {
			for _, sp := range group {
				if sp.valid && allow(spec.key, sp.val) {
					*spec.field(&p) = sp.val
					mark(sp)
				}
			}
		} else if len(group) == 0 || !group[0].bare || spec.flagOnly {
			if v, ok := effectiveRunParamValue(group); ok && allow(spec.key, v) {
				*spec.field(&p) = v
				mark(group...)
			}
		}
	}
	if isLlamaFamily(family) {
		ks, vs := spans["-ctk"], spans["-ctv"]
		if k, kok := effectiveRunParamValue(ks); kok {
			if v, vok := effectiveRunParamValue(vs); (!perOccurrence || (len(ks) == 1 && len(vs) == 1)) && vok && k == v && allow("-ctk", k) {
				p.KVCacheType = k
				mark(ks...)
				mark(vs...)
			}
		}
		for _, pair := range [...]struct {
			key  string
			minV int
			dst  **int
		}{{"-ngl", -1, &p.GPULayers}, {"-t", 1, &p.Threads}} {
			if val, ok := effectiveRunParamValue(spans[pair.key]); ok && allow(pair.key, val) {
				if n, err := strconv.Atoi(val); err == nil && n >= pair.minV {
					*pair.dst = &n
					mark(spans[pair.key]...)
				}
			}
		}
	}
	for i, tok := range extra {
		if !consumed[i] {
			p.ExtraArgs = append(p.ExtraArgs, tok)
		}
	}
	return p
}
func dropSpecFlags(args []string, specs []runParamSpec) (out []string) {
	for i := 0; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		rawFlag, _, _ := strings.Cut(tok, "=")
		if idx := slices.IndexFunc(specs, func(sp runParamSpec) bool { return slices.Contains(sp.names, canonicalParamFlag(rawFlag)) }); idx < 0 {
			out = append(out, args[i])
		} else if !specs[idx].flagOnly && tok == rawFlag && i+1 < len(args) && isExtraValueToken(strings.TrimSpace(args[i+1])) {
			i++
		}
	}
	return out
}
func StripTierManagedArgs(family, tier string, args []string) []string {
	var specs []runParamSpec
	switch {
	case isLlamaFamily(family):
		specs = selectSpecsByKeys(llamaSpecs, "-fa", "-ctk", "-ctv", "-np")
	case family == "vllm":
		specs = pick(tier == RunParamsTierBalanced, vllmSpecs, selectSpecsByKeys(vllmSpecs, "--gpu-memory-utilization", "--kv-cache-dtype", "--max-num-seqs"))
	case family == "mlx-lm":
		specs = selectSpecsByKeys(mlxSpecs, "--max-tokens")
	case family == "omlx":
		specs = omlxSpecs
	case family == "splash":
		specs = splashSpecs
	}
	return dropSpecFlags(args, specs)
}
func (p RunParams) DropShadowedFlags(family string, changed ...RunParamField) RunParams {
	var keys []string
	for _, f := range changed {
		if isLlamaFamily(family) {
			keys = append(keys, llamaFieldKeys[f]...)
		} else {
			keys = append(keys, "--"+strings.ReplaceAll(strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(string(f), "mlx_"), "omlx_"), "splash_"), "_", "-"))
		}
	}
	p.ExtraArgs = dropSpecFlags(p.ExtraArgs, selectSpecsByKeys(runParamSpecsForFamily(family), keys...))
	return p
}
func (p RunParams) ComposeExtraArgs(family string) (out []string) {
	for _, spec := range runParamSpecsForFamily(family) {
		if spec.key == "-ctk" && p.KVCacheType != "" {
			out = append(out, "-ctk", p.KVCacheType, "-ctv", p.KVCacheType)
		}
		if spec.field == nil {
			continue
		}
		if v := *spec.field(&p); v != "" && !(spec.key == "--kv-bits" && v == "off") {
			if !spec.flagOnly {
				out = append(out, spec.names[0], v)
			} else if v == "on" {
				out = append(out, spec.names[0])
			}
		}
	}
	return append(out, p.ExtraArgs...)
}
func (p RunParams) Apply(family string, base StandaloneStartRequest) StandaloneStartRequest {
	base.ContextSize, base.GPULayers, base.Threads, base.ExtraArgs = p.ContextSize, cloneValPtr(p.GPULayers), cloneValPtr(p.Threads), p.ComposeExtraArgs(family)
	return base
}
func (p RunParams) WithTier(family, tier string) RunParams {
	out := runParamsTierPresets[[2]string{pickStr(isLlamaFamily(family), "llama-cpp", family), tier}]
	out.ContextSize, out.GPULayers, out.Threads, out.ExtraArgs = p.ContextSize, p.GPULayers, p.Threads, StripTierManagedArgs(family, tier, p.ExtraArgs)
	if family == "vllm" && (tier == RunParamsTierMemory || tier == RunParamsTierThroughput) {
		out.TensorParallel = p.TensorParallel
	}
	return out
}
func RunParamsTierMinContext(tier string) int64 {
	return map[string]int64{RunParamsTierMemory: 32768, RunParamsTierThroughput: 16384}[tier]
}
func InferRunParamsTier(family string, p RunParams) string {
	if len(p.ExtraArgs) > 0 || (family == "vllm" && p.TensorParallel != "") {
		return RunParamsTierCustom
	}
	norm := func(r RunParams) RunParams {
		r.ContextSize, r.GPULayers, r.Threads, r.ExtraArgs = 0, nil, nil, nil
		if isLlamaFamily(family) && r.KVCacheType == "f16" {
			r.KVCacheType = ""
		}
		return r
	}
	got := norm(p)
	for _, tier := range []string{RunParamsTierBalanced, RunParamsTierMemory, RunParamsTierThroughput} {
		if b := norm(RunParams{}.WithTier(family, tier)); (b.ComposeExtraArgs(family) != nil || tier == RunParamsTierBalanced) && reflect.DeepEqual(got, b) {
			return tier
		}
	}
	return RunParamsTierCustom
}

func (s *Service) CandidateAssets(candidate string) (CandidateAssets, *ApiError) {
	desc, failure := s.DescribeCandidate(s.ctx, candidate)
	if failure != nil {
		return CandidateAssets{}, failure
	}
	res := CandidateAssets{ModelPath: desc.Assets.Model.Path}
	if desc.Assets.Installation != nil {
		res.InstallationSHA256 = desc.Assets.Installation.DeclarationSHA256
	} else if desc.Assets.Engine != nil {
		res.EnginePath = desc.Assets.Engine.Path
	}
	return res, nil
}
func (s *Service) candidateEngineArgs(args []string, name, platform string) ([]string, *ApiError) {
	eng, rcpt, err := s.resolveCommunityEngineLocator(name, platform)
	if err != nil {
		return nil, err
	}
	flag, p, opposite := pickStr(platform == "windows", "--runtime-receipt", "--engine"), pickStr(platform == "windows", rcpt, eng), pickStr(platform == "windows", "--engine", "--runtime-receipt")
	clean := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		if args[i] == opposite {
			i++
			continue
		}
		clean = append(clean, args[i])
	}
	return resourceArg(clean, flag, p), nil
}
func (s *Service) candidateFile(candidate string) (string, *ApiError) {
	ws := workspaceRoot(s.userSettings())
	if ws == nil {
		return "", Conflict("settings_incomplete")
	}
	p, err := Resolve(*ws, candidate)
	if err == nil && fileio.IsDir(p) {
		p, err = Resolve(*ws, filepath.Join(p, "candidate.toml"))
	}
	if err != nil {
		return "", Err("invalid_request")
	}
	if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
		return "", Err("not_found")
	}
	return p, nil
}
func (s *Service) DescribeCandidate(ctx context.Context, candidate string) (inferyard.CandidateDescription, *ApiError) {
	p, failure := s.candidateFile(candidate)
	if failure != nil {
		return inferyard.CandidateDescription{}, failure
	}
	if ctx = normalizeProgressCtx(cmp.Or[context.Context](ctx, s.ctx)); ctx.Err() != nil {
		return inferyard.CandidateDescription{}, Err("cancelled")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	rawDesc, err := iyconfig.DescribeCandidate(ctx, p, iyconfig.DescribeOptions{})
	if isContextCancelled(ctx, err) {
		return inferyard.CandidateDescription{}, Err("cancelled")
	}
	if err != nil {
		if ce := (*evidence.ContractError)(nil); errors.As(err, &ce) {
			return inferyard.CandidateDescription{}, &ApiError{Code: "cli_blocked", Limitations: []string{"invalid_input"}, Details: map[string]any{"field": sanitizeErrorDetail(ce.Field), "reason": sanitizeErrorDetail(ce.Reason), "detail": sanitizeErrorDetail(ce.Error())}}
		}
		c := classifyExecError(context.Background(), err)
		if c.cancelled {
			return inferyard.CandidateDescription{}, Err("cancelled")
		}
		if len(c.limitations) == 0 {
			return inferyard.CandidateDescription{}, apiErrorWithDetail("cli_error", err.Error())
		}
		e := Err(pickStr(c.exitCode == inferyard.ExitBlocked, "cli_blocked", "cli_error"))
		if c.limitations[0] != "" {
			e.Limitations = c.limitations
		}
		return inferyard.CandidateDescription{}, e
	}
	parsed, parseErr := iyconfig.CandidateDescriptionFromMap(rawDesc)
	return parsed, pick(parseErr != nil, Err("candidate_description_invalid"), (*ApiError)(nil))
}
func (s *Service) resolveEngineFamilyFast(selected *registryEntry) string {
	if selected.installation == "" {
		inferred, _ := engine.InferFamilyFromBinary(selected.path)
		return cmp.Or(selected.family, selected.engine.Family, inferred, "llama-cpp")
	}
	key := installationKey(selected.installation)
	if fam := withMu(&s.checkMu, func() string {
		if c, ok := s.checks[selected.path]; ok && c.verified && c.key == key {
			return c.result.Family
		}
		return ""
	}); fam != "" {
		return fam
	}
	if fam := cmp.Or(selected.family, selected.engine.Family); fam != "" {
		return fam
	}
	if decl, ok := readInstallationDecl(selected.installation); ok {
		return strings.TrimSpace(decl.Family)
	}
	return ""
}
func parseHTTPBareEndpoint(endpoint string) (string, int, bool) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" {
		return "", 0, false
	}
	p, err := strconv.Atoi(u.Port())
	return u.Hostname(), p, err == nil && p >= 1 && p <= 65535
}
func NextOutput(workspace, category, prefix string) (string, *ApiError) {
	if workspace == "" || !ValidDownloadName(prefix) {
		return "", Err("invalid_request")
	}
	for i := 1; i <= 1000; i++ {
		p, err := Resolve(workspace, filepath.Join(category, prefix+"-"+strconv.Itoa(i)))
		if err != nil {
			return "", Err("invalid_request")
		}
		if _, err = os.Lstat(p); os.IsNotExist(err) {
			return p, nil
		} else if err != nil {
			return "", Err("internal_error")
		}
	}
	return "", Err("output_name_exhausted")
}
func (s *Service) PrepareLocalCandidates(ctx context.Context, req LocalCandidateRequest) ([]CandidateRun, *ApiError) {
	u := s.userSettings()
	ws, results := workspaceRoot(u), s.resultsRoot(u)
	if ctx != nil && ctx.Err() != nil {
		return nil, Err("cancelled")
	}
	if ws == nil || results == nil || len(req.Bundles) < 1 || req.ServicePID < 0 {
		return nil, Err("invalid_request")
	}
	normalizedMode := ""
	if rawMode := cmp.Or(strings.TrimSpace(req.ReasoningMode), strings.TrimSpace(u.ReasoningMode)); rawMode != "" {
		var ok bool
		if normalizedMode, ok = ParseReasoningMode(rawMode); !ok {
			return nil, Err("invalid_request")
		}
	}
	selected, found := findRegistryEntry(s.registry().engines, req.EngineName)
	if !found {
		return nil, Err("not_found")
	}
	model, failure := s.resourcePath(req.ModelName, false)
	if failure != nil {
		return nil, failure
	}
	var instKey, expectedDeclSHA string
	if selected.installation != "" {
		instKey = installationKey(selected.installation)
		if rejectErr := withMu(&s.checkMu, func() *ApiError {
			if c, ok := s.checks[selected.path]; ok && c.verified && c.key == instKey {
				if c.result.State == EngineCheckIneligible {
					return &ApiError{Code: "local_engine_installation_rejected", Limitations: []string{c.result.Reason}}
				}
				expectedDeclSHA = str(c.result.DeclarationSHA256)
			}
			return nil
		}); rejectErr != nil {
			return nil, rejectErr
		}
	}
	var port int
	if req.ServicePID > 0 {
		host, parsedPort, ok := parseHTTPBareEndpoint(req.Endpoint)
		if !ok || host != "127.0.0.1" {
			return nil, Err(pickStr(!ok, "invalid_request", "engine_host_not_loopback"))
		}
		port = parsedPort
	} else if allocated, err := ChooseFreeLoopbackPort(DefaultBenchmarkPort); err != nil || allocated <= 0 {
		return nil, Err("internal_error")
	} else {
		port = allocated
	}
	syncWorkspaceBundles(*ws)
	opts := preparation.CreateCandidateOptions{
		Model: model, Results: *results, Port: &port, ReasoningMode: normalizedMode,
		Installation: selected.installation, Bundles: make([]string, 0, len(req.Bundles)),
		Outs: make([]string, 0, len(req.Bundles)), ExtraArgs: slices.Clone(req.ExtraArgs),
		AutoTune: cloneStrataTuneOverlay(req.AutoTune),
	}
	if selected.installation == "" {
		if runtime.GOOS == "windows" {
			if selected.receipt == "" {
				return nil, Err("runtime_receipt_missing")
			}
			opts.RuntimeReceipt = selected.receipt
		} else {
			opts.Engine = selected.path
		}
	}
	if req.ServicePID > 0 {
		opts.ServicePID = ptr(int(req.ServicePID))
	}
	seen := map[string]bool{}
	for _, bundle := range req.Bundles {
		if ctx != nil && ctx.Err() != nil {
			return nil, Err("cancelled")
		}
		bp, err := Resolve(*ws, filepath.Join("bundles", bundle+".json"))
		if info, serr := os.Stat(bp); bundle == "" || strings.ContainsAny(bundle, `/\`) || bundle == "." || bundle == ".." || seen[bundle] || err != nil || serr != nil || info.IsDir() {
			return nil, Err("invalid_request")
		}
		out, failure := NextOutput(*ws, "candidates", bundle)
		if failure != nil {
			return nil, failure
		}
		seen[bundle], opts.Bundles, opts.Outs = true, append(opts.Bundles, bp), append(opts.Outs, out)
	}
	cliKey, generation := s.captureCheckGeneration()
	details, err := runTrackedExec(s, ctx, func(callCtx context.Context) (map[string]any, error) { return createLocalCandidates(callCtx, opts) })
	if err != nil {
		if isPreparationCancelled(ctx, err) {
			return nil, Err("cancelled")
		}
		apiErr := preparationErrorToAPI(ctx, err)
		if apiErr.Code != "cancelled" && selected.installation != "" && len(apiErr.Limitations) > 0 && strings.HasPrefix(apiErr.Limitations[0], "local_engine_") {
			return nil, &ApiError{Code: "local_engine_installation_rejected", Limitations: apiErr.Limitations}
		}
		return nil, apiErr
	}
	if selected.installation != "" && instKey != installationKey(selected.installation) {
		return nil, Err("local_engine_installation_changed")
	}
	inline := map[string]inferyard.CandidateDescription{}
	if items := extractMapSlice(details["candidates"]); len(items) == len(req.Bundles) {
		for i, it := range items {
			rawDesc, ok := it["description"].(map[string]any)
			desc, dErr := iyconfig.CandidateDescriptionFromMap(rawDesc)
			if !ok || dErr != nil {
				clear(inline)
				break
			}
			inline[filepath.Join(opts.Outs[i], "candidate.toml")] = desc
		}
	}
	family, candidates := s.resolveEngineFamilyFast(&selected), make([]CandidateRun, 0, len(req.Bundles))
	for i, bundle := range req.Bundles {
		cand := filepath.Join(opts.Outs[i], "candidate.toml")
		desc, ok := inline[cand]
		if !ok {
			if desc, failure = s.DescribeCandidate(ctx, cand); failure != nil {
				return nil, failure
			}
		}
		family = cmp.Or(family, desc.Family)
		modelOK := desc.Assets.Model.Path == model ||
			(inferyard.SupportsRuntimeConfig(desc.Family) && strings.HasSuffix(strings.ToLower(model), ".json") && filepath.IsAbs(desc.Assets.Model.Path)) ||
			(desc.Family == inferyard.StrataFamily && strings.HasSuffix(strings.ToLower(model), ".gguf") && preparation.MatchesStrataQwen4PrepTrunk(model, desc.Assets.Model.Path))
		if desc.Family != family || !modelOK || desc.Assets.Installation == nil || (expectedDeclSHA != "" && desc.Assets.Installation.DeclarationSHA256 != expectedDeclSHA) {
			return nil, Err("candidate_mismatch")
		}
		expectedDeclSHA = desc.Assets.Installation.DeclarationSHA256
		if selected.installation != "" {
			s.cacheInstallationCheck(cliKey, generation, selected.path, instKey, inferyard.EngineCheck{Eligible: true, Family: &desc.Family, DeclarationSHA256: &expectedDeclSHA, VerificationScope: "installation_runtime_closure_only"})
		}
		candidates = append(candidates, CandidateRun{cand, bundle, desc.Family, ptr(desc)})
	}
	return candidates, nil
}
func (s *Service) StartCandidateRuns(req CandidateRunsRequest) ([]RunTask, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if len(req.Candidates) < 1 || (len(req.Candidates) == 1 && !req.AllowSingleBundle) {
		return nil, Err("invalid_request")
	}
	results := s.resultsRoot(s.userSettings())
	if results == nil {
		return nil, Conflict("settings_incomplete")
	}
	excl := pickStr(strings.TrimSpace(req.InitialExclusivity) == ExclusivityExternal, ExclusivityExternal, "")
	initEv := pick(excl == ExclusivityExternal, clone(req.InitialExclusivityEvidence), (*ExclusivityEvidence)(nil))
	group, seen, batchFamily, batchModel, entries := uuid(), map[string]bool{}, "", "", make([]*runEntry, 0, len(req.Candidates))
	for i, cand := range req.Candidates {
		p, failure := s.candidateFile(cand.CandidatePath)
		if failure != nil {
			return nil, failure
		}
		var desc inferyard.CandidateDescription
		if cand.Description != nil {
			desc = *cand.Description
		} else if desc, failure = s.DescribeCandidate(s.ctx, p); failure != nil {
			return nil, failure
		}
		if i == 0 {
			batchFamily, batchModel = desc.Family, desc.Assets.Model.Path
		}
		if desc.Definition != "local-engine-description.v2" || desc.Family != cand.Family || desc.Family != batchFamily || desc.Assets.Model.Path != batchModel {
			return nil, Err("candidate_mismatch")
		}
		_, root, bundle, err := readConfig(p)
		if err != nil || bundle != cand.Bundle || seen[bundle] {
			return nil, Err("invalid_request")
		}
		if root, err = Resolve(*results, root); err != nil {
			return nil, Conflict("output_root_outside_results")
		}
		seen[bundle] = true
		local := &candidateRunState{candidate: p, family: desc.Family, group: group, description: desc}
		if st, err := os.Stat(p); err == nil {
			local.size, local.modTime, local.fingerprinted = st.Size(), st.ModTime().UnixNano(), true
		}
		var modelName, engineName string
		if req.ExistingService != nil {
			host, _, ok := parseHTTPBareEndpoint(req.ExistingService.Endpoint)
			if req.ExistingService.Pid <= 0 || req.ExistingService.Endpoint != desc.Endpoint.URL || strings.ContainsRune(req.ExistingService.Endpoint, 0) || !ok || (host != "localhost" && !net.ParseIP(host).IsLoopback()) {
				return nil, Err("invalid_request")
			}
			local.reused, modelName, engineName = ptr(*req.ExistingService), req.ExistingService.ModelName, req.ExistingService.EngineName
		}
		launchPath := pickStr(len(desc.Launch.Argv) > 0, cmp.Or(desc.Launch.Argv...), "")
		if modelName == "" && desc.Assets.Model.Path != "" {
			modelName = filepath.Base(desc.Assets.Model.Path)
		}
		entries = append(entries, &runEntry{
			Task: RunTask{
				TaskId: uuid(), Kind: "run", State: "starting", Queued: true, Bundle: &bundle, CreatedAt: now(),
				CandidatePath: &p, ModelName: modelName, EngineName: cmp.Or(engineName, desc.Adapter), EngineFamily: desc.Family,
				Backend:       cmp.Or(BackendFromConfigTOML(p), DetectEngineBackend(EngineBackendQuery{Family: desc.Family, EnginePath: launchPath, Name: desc.Adapter, CheckLocalFS: true})),
				ReasoningMode: desc.Generation.ReasoningMode, SweepID: req.SweepID, AutoReport: req.AutoReport,
			},
			root: root, Resources: []ResourceSample{}, local: local, initialExclusivity: excl, initialEvidence: clone(initEv),
		})
	}
	return s.submitRuns(req.SweepID, true, nil, entries)
}
func (s *Service) reusableGroupEngine(t *runEntry, desc inferyard.CandidateDescription) (EngineState, bool) {
	var state EngineState
	var bound *EngineState
	var prevDesc inferyard.CandidateDescription
	if !withMu(&s.mu, func() bool {
		primary := s.primaryEngineLocked()
		if s.closing || s.primaryOrphanLocked() != nil || primary == nil || primary.state.State != "running" {
			return false
		}
		var matched *runEntry
		for _, prev := range s.runs {
			if prev == t {
				break
			}
			if prev.local != nil && prev.local.group == t.local.group && prev.local.bound != nil {
				matched = prev
			}
		}
		if matched == nil {
			return false
		}
		state, bound, prevDesc = clone(primary.state), matched.local.bound, matched.local.description
		return true
	}) {
		return EngineState{}, false
	}
	if state.Pid <= 0 || state.Pid != bound.Pid || state.StartTicks <= 0 || state.StartTicks != bound.StartTicks ||
		state.Endpoint != desc.Endpoint.URL || prevDesc.Family != desc.Family ||
		prevDesc.Assets.Model.Path != desc.Assets.Model.Path || prevDesc.Conditions.ContextSize != desc.Conditions.ContextSize {
		return EngineState{}, false
	}
	ticks, err := s.processTicks(state.Pid)
	return state, err == nil && ticks == state.StartTicks
}
func (s *Service) bindPreparedService(ctx context.Context, candPath string, eng EngineState, outDir string) error {
	_, err := runTrackedExec(s, ctx, func(callCtx context.Context) (map[string]any, error) {
		return bindService(callCtx, preparation.BindServiceOptions{CandidatePath: CandidateFile(candPath), PID: int(eng.Pid), Endpoint: eng.Endpoint, OutDir: outDir})
	})
	return err
}
func (s *Service) prepareCandidateRun(ctx context.Context, t *runEntry) (failure *ApiError) {
	ownedStarted := false
	setStage := func(st string) { s.withLock(func() { t.Task.PreparationStage = st; s.state(t) }) }
	defer func() {
		if failure != nil && ownedStarted {
			if cf := s.stopEngineOnPrepFail(ctx); cf != nil {
				cloned := clone(*failure)
				mapPut(&cloned.Details, "cleanup_warning", any(cf.Code))
				failure = &cloned
			}
		}
	}()
	if ctx.Err() != nil {
		return Err("cancelled")
	}
	if withMu(&s.mu, func() bool {
		for _, prev := range s.runs {
			if prev == t {
				break
			}
			if prev.local != nil && prev.local.group == t.local.group && (prev.Task.State != "done" || prev.Task.Exit == nil || prev.Task.Exit.ExitCode != 0 || str(prev.Task.Exit.Completeness) != "complete") {
				return true
			}
		}
		return false
	}) {
		return Err("previous_scope_incomplete")
	}
	desc := t.local.description
	if st, err := os.Stat(t.local.candidate); !t.local.fingerprinted || err != nil || st.Size() != t.local.size || st.ModTime().UnixNano() != t.local.modTime {
		if desc, failure = s.DescribeCandidate(ctx, t.local.candidate); failure != nil {
			return failure
		}
	}
	var state EngineState
	if t.local.reused != nil {
		state = *t.local.reused
		if state.Endpoint != desc.Endpoint.URL {
			return Err("candidate_endpoint_mismatch")
		}
		if state.StartTicks, _ = s.processTicks(state.Pid); state.StartTicks <= 0 {
			return Err("service_identity_unavailable")
		}
	} else if gs, ok := s.reusableGroupEngine(t, desc); ok {
		state, ownedStarted = gs, true
	} else {
		ownedStarted = true
		setStage("switching_service")
		if failure = s.stopEngineForHandoff(ctx); failure != nil {
			return failure
		}
		if ctx.Err() != nil {
			return Err("cancelled")
		}
		setStage("starting_engine")
		if state, failure = s.StartEngine(t.local.candidate); failure != nil {
			return failure
		}
		if state, failure = s.awaitSingleEngineReady(ctx, state, true); failure != nil {
			return failure
		}
	}
	if ctx.Err() != nil {
		return Err("cancelled")
	}
	setStage("binding")
	ws := workspaceRoot(s.userSettings())
	if ws == nil {
		return Conflict("settings_incomplete")
	}
	output, failure := NextOutput(*ws, "bound", str(t.Task.Bundle))
	if failure != nil {
		return failure
	}
	s.withLock(func() { t.local.boundDir = output })
	if t.local.candidate == "" || output == "" || state.Pid <= 0 || state.Endpoint == "" {
		return Err("invalid_request")
	}
	if err := s.bindPreparedService(ctx, t.local.candidate, state, output); err != nil {
		return preparationErrorToAPI(ctx, err)
	}
	if ctx.Err() != nil {
		return Err("cancelled")
	}
	config := filepath.Join(output, "config.toml")
	if ticks, err := s.processTicks(state.Pid); err != nil || ticks != state.StartTicks {
		return Err("candidate_binding_invalid")
	}
	if _, root, bundle, err := readConfig(config); err != nil || bundle != str(t.Task.Bundle) || root != t.root {
		return Err("candidate_binding_invalid")
	}
	s.withLock(func() { t.local.bound, t.Task.ConfigPath, t.Task.PreparationStage = &state, &config, ""; s.state(t) })
	return nil
}
func (s *Service) awaitSingleEngineReady(ctx context.Context, state EngineState, waitStopping bool) (EngineState, *ApiError) {
	waiting := func(st string) bool { return st == "starting" || (waitStopping && st == "stopping") }
	if waiting(state.State) && !s.pollUntil(ctx, 100*time.Millisecond, func() bool { state = s.Engine(); return !waiting(state.State) }) {
		return state, Err("cancelled")
	}
	return state, pick(state.State != "running", cmp.Or(state.Error, Err("engine_start_failed")), (*ApiError)(nil))
}

func normalizeProgressCtx(ctx context.Context) context.Context {
	return cmp.Or[context.Context](ctx, context.Background())
}
func (s *Service) Progress(ctx context.Context) (ProgressResponse, *ApiError) {
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil {
		return ProgressResponse{}, Err("cancelled")
	}
	u := s.userSettings()
	w := workspaceRoot(u)
	if w == nil {
		return ProgressResponse{}, Conflict("settings_incomplete")
	}
	syncWorkspaceBundles(*w)
	opts := iyprogress.InspectOptions{Workspace: *w, WorkspaceDB: s.workspaceDBForRead()}
	if res := s.resultsRoot(u); res != nil && !sameDirPath(*res, filepath.Join(*w, "results")) {
		opts.Results = *res
	}
	if rp := s.reportsRoot(u); rp != nil && !sameDirPath(*rp, filepath.Join(*w, "reports")) {
		opts.Reports = *rp
	}
	value, err := inspectWorkspace(ctx, opts)
	if isContextCancelled(ctx, err) || store.IsClosedError(err) || !sameDirPath(s.currentWorkspaceRoot(), *w) {
		return ProgressResponse{}, Err("cancelled")
	}
	if err != nil {
		return ProgressResponse{Status: inferyard.MapExitCode(inferyard.ExitBlocked), ExitCode: inferyard.ExitBlocked}, &ApiError{Code: "workspace_artifact_unreadable", Limitations: []string{"workspace_artifact_unreadable"}}
	}
	return ProgressResponse{Status: inferyard.MapExitCode(inferyard.ExitComplete), ExitCode: inferyard.ExitComplete, Progress: &value}, nil
}
func (s *Service) ProgressCached(ctx context.Context) (ProgressResponse, *ApiError) {
	s.progressExecMu.Lock()
	defer s.progressExecMu.Unlock()
	return s.Progress(ctx)
}
func sameDirPath(a, b string) bool {
	ca, cb := filepath.Clean(a), filepath.Clean(b)
	if ca == cb {
		return true
	}
	ra, errA := canonical(ca)
	rb, errB := canonical(cb)
	return errA == nil && errB == nil && ra == rb
}
func runScore(cases []CaseProgress, categories map[string]string, complete bool) (RunScore, bool) {
	score, counted := RunScore{}, false
	for _, c := range cases {
		cat, known := categories[c.CaseId]
		if (c.State != "completed" && c.State != "failed") || (known && (cat == "performance" || cat == "svg")) || (!known && str(c.QualityState) == "not_applicable") {
			continue
		}
		counted = true
		score.Valid++
		if c.State == "failed" {
			score.Failed++
			continue
		}
		switch str(c.QualityState) {
		case "pass":
			score.Passed++
		case "unscorable":
			score.Unscorable++
		case "fail":
		default:
			score.Missing++
		}
	}
	if !counted {
		return RunScore{}, false
	}
	if complete && score.Valid > 0 && score.Unscorable == 0 && score.Missing == 0 {
		score.Rate = ptr(float64(score.Passed) / float64(score.Valid))
	}
	return score, true
}
func caseCategories(inputs []byte) map[string]string {
	categories := map[string]string{}
	if env, ok := unjson[struct {
		Documents map[string]struct {
			Payload struct {
				Cases []struct {
					CaseID   string `json:"case_id"`
					Category string `json:"category"`
				} `json:"cases"`
			} `json:"payload"`
		} `json:"documents"`
	}](inputs); ok {
		for _, c := range env.Documents["bundle"].Payload.Cases {
			if c.CaseID != "" {
				categories[c.CaseID] = c.Category
			}
		}
	}
	return categories
}
func runComplete(progress RunProgress, r evidence.Run, run object, stop *string) bool {
	return str(stop) == "plan_finished" && str(text(run["kind"])) == "run" && run["diagnostic"] != true &&
		str(text(run["relation"])) != "resume" && r.State == evidence.Sealed && progress.Total != nil && progress.Done == *progress.Total &&
		!slices.ContainsFunc(progress.Cases, func(c CaseProgress) bool {
			return c.State != "failed" && (c.State != "completed" || (str(c.QualityState) != "pass" && str(c.QualityState) != "fail" && str(c.QualityState) != "not_applicable"))
		})
}

var (
	detectLocalEngines, initEngineInstallation = engines.Detect, engines.InitInstallation
	prepareServePlan, createCandidate          = preparation.PrepareServePlanTyped, preparation.CreateCandidate
	createLocalCandidates, bindService         = preparation.CreateLocalCandidates, preparation.BindService
	initWorkspace, resolveModelURL             = provisioning.InitWorkspace, provisioning.ResolveModelURLTyped
	acquireModel, acquireEngine, prepareEngine = provisioning.AcquireModel, provisioning.AcquireEngine, provisioning.PrepareEngine
	prepareStrata, preparePolystrata           = provisioning.PrepareStrata, provisioning.PreparePolystrata
	preparePolystrataMocked                    = false
	acquirePolystrataModel                     = provisioning.AcquirePolystrataModel
	runtimeHooksMu                             sync.RWMutex
	executeSingleRunFn, executeBatchRunFn      = iyruntime.ExecuteSingleRun, iyruntime.ExecuteBatchRun
	writeContextSpeedPlan                      = iyconfig.WriteContextSpeedPlan
)

func swapHook[T any](slot *T, next T) func() {
	prev := *slot
	*slot = next
	return func() { *slot = prev }
}
func swapLockedHook[T any](slot *T, next, def T, cond bool) func() {
	runtimeHooksMu.Lock()
	prev := *slot
	*slot = pick(cond, next, def)
	runtimeHooksMu.Unlock()
	return func() { runtimeHooksMu.Lock(); *slot = prev; runtimeHooksMu.Unlock() }
}
func SetTestDetectLocalEngines(fn func(context.Context, engines.DetectOptions) (*engines.DetectExecution, error)) func() {
	return swapHook(&detectLocalEngines, fn)
}
func SetTestInitEngineInstallation(fn func(context.Context, engines.InitInstallationOptions) (*engines.InitInstallationExecution, error)) func() {
	return swapHook(&initEngineInstallation, fn)
}
func SetTestPrepareServePlan(fn func(context.Context, preparation.ServePrepareOptions) (preparation.ServePlan, error)) func() {
	return swapHook(&prepareServePlan, fn)
}
func SetTestInitWorkspace(fn func(context.Context, provisioning.InitWorkspaceOptions) (map[string]any, error)) func() {
	return swapHook(&initWorkspace, fn)
}
func SetTestResolveModelURL(fn func(context.Context, provisioning.ModelResolveOptions) (provisioning.ModelResolve, error)) func() {
	return swapHook(&resolveModelURL, fn)
}
func SetTestAcquireModel(fn func(context.Context, provisioning.ModelAcquireOptions) (map[string]any, error)) func() {
	return swapHook(&acquireModel, fn)
}
func SetTestPrepareEngine(fn func(context.Context, provisioning.EnginePrepareOptions) (map[string]any, error)) func() {
	return swapHook(&prepareEngine, fn)
}
func SetTestPreparePolystrata(fn func(context.Context, provisioning.PolystrataPrepareOptions) (map[string]any, error)) func() {
	prev, prevMock := preparePolystrata, preparePolystrataMocked
	preparePolystrata, preparePolystrataMocked = fn, true
	return func() { preparePolystrata, preparePolystrataMocked = prev, prevMock }
}
func SetTestAcquirePolystrataModel(fn func(context.Context, provisioning.PolystrataModelAcquireOptions) (map[string]any, error)) func() {
	return swapHook(&acquirePolystrataModel, fn)
}
func SetTestExecuteSingleRun(fn func(context.Context, iyruntime.SingleRunOptions) iyruntime.RunResult) func() {
	return swapLockedHook(&executeSingleRunFn, fn, iyruntime.ExecuteSingleRun, fn != nil)
}
func SetTestExecuteBatchRun(fn func(context.Context, iyruntime.BatchRunOptions) iyruntime.RunResult) func() {
	return swapLockedHook(&executeBatchRunFn, fn, iyruntime.ExecuteBatchRun, fn != nil)
}
func parseDetectLocalEnginesResult(callerCtx, cmdCtx context.Context, execRes *engines.DetectExecution) (inferyard.EngineDetectResult, *ApiError) {
	switch {
	case callerCtx.Err() != nil || execRes.ExitCode == inferyard.ExitCancelled:
		return inferyard.EngineDetectResult{}, Err("cancelled")
	case cmdCtx.Err() != nil:
		return inferyard.EngineDetectResult{}, apiErrTR("engine_detect_error", "core.local_engine.err.detect_failed")
	case execRes.ExitCode != inferyard.ExitComplete:
		return inferyard.EngineDetectResult{}, cmp.Or(directExitError(execRes.ExitCode, execRes.Limitations, execRes.Details), Err("cli_error"))
	}
	res, err := execRes.TypedResult()
	return res, pick(err != nil, apiErrTR("engine_detect_invalid_response", "core.local_engine.err.detect_invalid_response"), (*ApiError)(nil))
}
func runInitEngineInstallation(ctx context.Context, opts engines.InitInstallationOptions, invalidMsg string) (inferyard.InitInstallationResult, *ApiError) {
	if ctx = normalizeProgressCtx(ctx); ctx.Err() != nil {
		return inferyard.InitInstallationResult{}, Err("cancelled")
	}
	initCtx, cancel := context.WithTimeout(ctx, installationCheckTimeout)
	defer cancel()
	execRes, err := initEngineInstallation(initCtx, opts)
	switch {
	case isContextCancelled(initCtx, err):
		return inferyard.InitInstallationResult{}, Err("cancelled")
	case err != nil || execRes == nil:
		return inferyard.InitInstallationResult{}, Err("internal_error")
	case execRes.ExitCode != inferyard.ExitComplete:
		return inferyard.InitInstallationResult{}, cmp.Or(directExitError(execRes.ExitCode, execRes.Limitations, execRes.Details), Err("cli_error"))
	}
	parsed, err := execRes.TypedResult()
	if err != nil {
		return inferyard.InitInstallationResult{}, pick(invalidMsg != "", &ApiError{Code: "engine_init_invalid_response", Message: invalidMsg}, Err("engine_init_invalid_response"))
	}
	return parsed, nil
}
func sameInstallationOutPath(got, want string) bool {
	if sameFileOrPath(got, want) || sameDirPath(got, want) {
		return true
	}
	pA, eA := canonical(filepath.Dir(got))
	pB, eB := canonical(filepath.Dir(want))
	return eA == nil && eB == nil && pA == pB && filepath.Base(got) == filepath.Base(want)
}
func runTrackedExec[T any](s *Service, ctx context.Context, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if ctx = cmp.Or[context.Context](ctx, s.ctx, context.Background()); ctx.Err() != nil || !s.beginExec() {
		return zero, context.Canceled
	}
	defer s.execWG.Done()
	return fn(ctx)
}
func isProvisioningCancelled(ctx context.Context, err error) bool {
	var prep *provisioning.PreparationError
	return (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) || (errors.As(err, &prep) && prep.Code == inferyard.ExitCancelled)
}
func isPreparationCancelled(ctx context.Context, err error) bool {
	var cPrep *iyconfig.PreparationError
	return isProvisioningCancelled(ctx, err) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &cPrep) && cPrep.Code == inferyard.ExitCancelled)
}

type classifiedExecError struct {
	cancelled, fromProvisioning bool
	exitCode                    int
	limitations                 []string
	details                     map[string]any
}

func classifyExecError(ctx context.Context, err error) classifiedExecError {
	if isPreparationCancelled(ctx, err) {
		return classifiedExecError{cancelled: true, exitCode: inferyard.ExitCancelled}
	}
	if err == nil {
		return classifiedExecError{exitCode: inferyard.ExitToolError}
	}
	var (
		prep  *provisioning.PreparationError
		cPrep *iyconfig.PreparationError
		ce    *evidence.ContractError
		pe    *evidence.PreflightError
		uf    *evidence.UnsupportedFormatError
		ee    *evidence.EvidenceError
		pe2   *os.PathError
		le    *os.LinkError
		se    *os.SyscallError
	)
	switch {
	case errors.As(err, &prep):
		var limits []string
		if r := strings.TrimSpace(prep.Reason); r != "" {
			limits = []string{r}
		}
		return classifiedExecError{fromProvisioning: true, exitCode: cmp.Or(prep.Code, inferyard.ExitBlocked), limitations: limits, details: prep.Details}
	case errors.As(err, &cPrep):
		return classifiedExecError{exitCode: cmp.Or(cPrep.Code, inferyard.ExitBlocked), limitations: []string{cmp.Or(strings.TrimSpace(cPrep.Reason), "invalid_input")}}
	case errors.As(err, &ce):
		return classifiedExecError{exitCode: inferyard.ExitBlocked, limitations: []string{"invalid_input"}, details: map[string]any{"field": ce.Field, "reason": ce.Reason}}
	case errors.As(err, &pe):
		return classifiedExecError{exitCode: inferyard.ExitBlocked, limitations: []string{cmp.Or(strings.TrimSpace(pe.Code), "preflight_blocked")}}
	case errors.As(err, &uf):
		return classifiedExecError{exitCode: inferyard.ExitBlocked, limitations: []string{"unsupported_format"}, details: map[string]any{"artifact": uf.Artifact, "saved_version": uf.SavedVersion}}
	case errors.As(err, &ee):
		return classifiedExecError{exitCode: inferyard.ExitToolError, limitations: []string{cmp.Or(strings.TrimSpace(ee.Code), "evidence_error")}}
	case errors.As(err, &pe2) || errors.As(err, &le) || errors.As(err, &se) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrExist):
		return classifiedExecError{exitCode: inferyard.ExitToolError, limitations: []string{"io_error"}}
	}
	return classifiedExecError{exitCode: inferyard.ExitToolError, details: map[string]any{"detail": err.Error()}}
}
func (c classifiedExecError) toAPI(preferLimitCode bool) *ApiError {
	if c.cancelled {
		return Err("cancelled")
	}
	code := pickStr(c.exitCode == inferyard.ExitBlocked, "cli_blocked", "cli_error")
	if preferLimitCode && len(c.limitations) > 0 {
		code = c.limitations[0]
	}
	e := Err(code)
	populateDirectExecutionError(e, c.limitations, c.details)
	return e
}
func preparationErrorToAPI(ctx context.Context, err error) *ApiError {
	return classifyExecError(ctx, err).toAPI(false)
}
func servePrepareErrorToAPI(ctx context.Context, err error) *ApiError {
	return classifyExecError(ctx, err).toAPI(true)
}
func finishWizardExecError(ctx context.Context, err error) (WizardResult, *ApiError) {
	c := classifyExecError(ctx, err)
	if c.cancelled || (!c.fromProvisioning && len(c.limitations) == 0) {
		return WizardResult{Tasks: []RunTask{}}, Err(pickStr(c.cancelled, "cancelled", "internal_error"))
	}
	return wizardExitResult(c.exitCode, filterFixedReasons(c.limitations)...), nil
}
func extractMapSlice(v any) []map[string]any {
	if m, ok := v.([]map[string]any); ok {
		return m
	}
	var out []map[string]any
	if raw, ok := v.([]any); ok {
		for _, it := range raw {
			if m, ok := it.(map[string]any); ok {
				out = append(out, m)
			}
		}
	}
	return out
}
func provisioningErrorToAPI(ctx context.Context, err error) (*ApiError, string) {
	c := classifyExecError(ctx, err)
	if c.cancelled || (!c.fromProvisioning && len(c.limitations) == 0) {
		return Err(pickStr(c.cancelled, "cancelled", "internal_error")), ""
	}
	e := c.toAPI(false)
	if !c.fromProvisioning {
		return e, ""
	}
	var blockers []map[string]any
	for _, m := range extractMapSlice(c.details["blockers"]) {
		if code := mapString(m, "code"); strings.TrimSpace(code) != "" {
			entry := map[string]any{"code": code, "message": mapString(m, "message")}
			if fc := strings.TrimSpace(str(text(m["fix_command"]))); fc != "" {
				entry["fix_command"] = fc
			}
			for _, k := range []string{"required_bytes", "free_bytes"} {
				if v := integer(m[k]); v != nil {
					entry[k] = *v
				}
			}
			blockers = append(blockers, entry)
		}
	}
	if len(blockers) > 0 {
		mapPut(&e.Details, "blockers", any(blockers))
	}
	return e, strings.TrimSpace(mapString(c.details, "log_path"))
}
func (s *Service) resolveCommunityEngineLocator(name, platform string) (string, string, *ApiError) {
	for _, entry := range s.registry().engines {
		if entry.engine.Name != name {
			continue
		}
		if entry.installation != "" {
			return "", "", Err("local_engine_requires_explicit_candidate")
		}
		if platform == "windows" {
			return "", entry.receipt, pick(entry.receipt == "", Err("runtime_receipt_missing"), (*ApiError)(nil))
		}
		return entry.path, "", nil
	}
	return "", "", Err("not_found")
}
func (s *Service) newTransferProgressCallback(d *downloadEntry, streamSeen *atomic.Bool) provisioning.ProgressCallback {
	return func(ev provisioning.TransferProgress) {
		if streamSeen != nil {
			streamSeen.Store(true)
		}
		line := transferProgressLine{Event: cmp.Or(ev.Event, "transfer.progress"), Stage: ev.Stage, Detail: optStrPtr(ev.Detail)}
		if ev.BytesPerSecond != nil && !math.IsNaN(*ev.BytesPerSecond) && !math.IsInf(*ev.BytesPerSecond, 0) && *ev.BytesPerSecond >= 0 {
			line.BytesPerSecond = ptr(*ev.BytesPerSecond)
		}
		if ev.Percent != nil && !math.IsNaN(*ev.Percent) && !math.IsInf(*ev.Percent, 0) {
			line.Percent = ptr(max(0.0, min(100.0, *ev.Percent)))
		}
		if ev.DownloadedBytes >= 0 {
			line.DownloadedBytes = ptr(ev.DownloadedBytes)
		}
		if ev.TotalBytes != nil && *ev.TotalBytes > 0 {
			line.TotalBytes = ptr(*ev.TotalBytes)
		}
		if ev.Step != nil && *ev.Step >= 0 {
			line.Step = ptr(*ev.Step)
		}
		if ev.StepTotal != nil && *ev.StepTotal > 0 {
			line.StepTotal = ptr(*ev.StepTotal)
		}
		s.applyTransferProgress(d, line)
	}
}
func findEnvKey(env map[string]string, target string) (string, bool) {
	if _, ok := env[target]; ok {
		return target, true
	}
	if runtime.GOOS == "windows" {
		for k := range env {
			if strings.EqualFold(k, target) {
				return k, true
			}
		}
	}
	return target, false
}
func (s *Service) hfEndpointOverride() string {
	ep, _ := EffectiveHFEndpointInfo(s.userSettings().UseHFMirror)
	return ep
}
func (s *Service) polystrataEnv(uvDir string, forceOfficial bool) map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	if uvDir != "" {
		k, _ := findEnvKey(env, "PATH")
		env[k] = pickStr(env[k] != "", uvDir+string(os.PathListSeparator)+env[k], uvDir)
	}
	if forceOfficial {
		k, _ := findEnvKey(env, "HF_ENDPOINT")
		env[k] = provisioning.DefaultHFEndpoint
		return env
	}
	effEndpoint, effSource := EffectiveHFEndpointInfo(s.userSettings().UseHFMirror)
	if provisioning.IsHFMirrorHost(effEndpoint) {
		provisioning.ScrubHFCredentialEnv(env)
	}
	if effSource != HFEndpointSourceEnv {
		k, _ := findEnvKey(env, "HF_ENDPOINT")
		env[k] = effEndpoint
	}
	if effSource != HFEndpointSourceOfficialSetting {
		if k, ok := findEnvKey(env, "HF_HUB_DISABLE_XET"); !ok || strings.TrimSpace(env[k]) == "" {
			env[k] = "1"
		}
	}
	return env
}
func (s *Service) polystrataProvisionEnv(uvDir string) map[string]string {
	return s.polystrataEnv(uvDir, false)
}
func (s *Service) polystrataOfficialRetryEnv(uvDir string) map[string]string {
	return s.polystrataEnv(uvDir, true)
}
func (s *Service) polystrataMirrorRetryEligible(ctx context.Context, err error, modelSource string, engineOnly bool) bool {
	ms := strings.ToLower(strings.TrimSpace(modelSource))
	if err == nil || isProvisioningCancelled(ctx, err) || engineOnly || ms == DownloadSourceModelScope || ms == "ms" ||
		strings.TrimRight(strings.TrimSpace(s.hfEndpointOverride()), "/") != strings.TrimRight(HFMirrorEndpoint, "/") {
		return false
	}
	var prep *provisioning.PreparationError
	if !errors.As(err, &prep) || prep.Details == nil || (prep.Reason != "polystrata_setup_failed" && prep.Reason != "polystrata_setup_timeout") || mapString(prep.Details, "failure_stage") != "downloading_model" {
		return false
	}
	if cause := mapString(prep.Details, "failure_cause"); cause != "" && cause != "polystrata_setup_failed" && cause != "timeout" {
		return false
	}
	_, hasFree := prep.Details["free_bytes"]
	_, hasNeeded := prep.Details["needed_bytes"]
	return !hasFree && !hasNeeded && !slices.Contains([]string{"no_space", "interrupted", "refused"}, strings.ToLower(strings.TrimSpace(mapString(prep.Details, "error_kind"))))
}
func (s *Service) recordMirrorFallback(d *downloadEntry, from, cause string) {
	if d != nil {
		s.withLock(func() {
			if d.Task.Result == nil {
				d.Task.Result = &DownloadResult{}
			}
			d.Task.Result.MirrorFallback, d.Task.Result.MirrorFallbackFrom, d.Task.Result.MirrorFallbackCause = true, from, cause
		})
	}
}
func mirrorFallbackCauseOf(err error) string {
	var prep *provisioning.PreparationError
	if errors.As(err, &prep) {
		return mapString(prep.Details, "failure_cause")
	}
	return ""
}
func mapString(m map[string]any, key string) string { s, _ := m[key].(string); return s }

type runExecResult struct {
	res iyruntime.RunResult
	err error
}
type dirtyRecovery struct {
	Confirm     bool
	Token, Note string
}
type liveInboxEvent struct {
	inferyard.LiveEvent
	rowMap map[string]any
}
type liveEventInbox struct {
	mu     sync.Mutex
	events []liveInboxEvent
	wake   chan struct{}
}

func (s *Service) runRuntimeExec(ctx context.Context, fn func(context.Context) iyruntime.RunResult) (iyruntime.RunResult, error) {
	cancelled := iyruntime.RunResult{ExitCode: inferyard.ExitCancelled, Status: "interrupted", Completeness: "incomplete", Limitations: []string{"cancelled"}}
	if !s.beginExec() {
		return cancelled, context.Canceled
	}
	defer s.execWG.Done()
	if ctx = normalizeProgressCtx(cmp.Or[context.Context](ctx, s.ctx)); ctx.Err() != nil {
		return cancelled, ctx.Err()
	}
	return fn(ctx), nil
}
func newLiveEventInbox() *liveEventInbox { return &liveEventInbox{wake: make(chan struct{}, 1)} }
func (q *liveEventInbox) drain() []liveInboxEvent {
	q.mu.Lock()
	defer q.mu.Unlock()
	out := q.events
	q.events = nil
	return out
}
func newInboxLiveEmitter(inbox *liveEventInbox) *evidence.LiveEventEmitter {
	return evidence.NewLiveEventEmitter(func(eventType string, payload map[string]any) {
		kind := cmp.Or(eventType, mapString(payload, "kind"))
		if kind == "" {
			return
		}
		ev := liveInboxEvent{LiveEvent: inferyard.LiveEvent{Kind: kind, RunID: mapString(payload, "run_id"), RunPath: mapString(payload, "run_path"), TrialID: mapString(payload, "trial_id"), Completed: int(int64Val(integer(payload["completed"])))}}
		switch r := payload["row"].(type) {
		case nil:
		case map[string]any:
			ev.rowMap = r
		case json.RawMessage:
			ev.Row = slices.Clone(r)
		case []byte:
			ev.Row = slices.Clone(r)
		default:
			ev.Row, _ = json.Marshal(r)
		}
		inbox.mu.Lock()
		inbox.events = append(inbox.events, ev)
		inbox.mu.Unlock()
		select {
		case inbox.wake <- struct{}{}:
		default:
		}
	})
}
func buildRunExit(res iyruntime.RunResult, a *aggregate) *RunExit {
	limits := slices.Clone(res.Limitations)
	if limits == nil {
		limits = []string{}
	}
	exit := &RunExit{ExitCode: int64(res.ExitCode), CliStatus: text(res.Status), Completeness: text(res.Completeness), Limitations: limits}
	if a != nil {
		exit.StopReason = a.stop
	}
	if exit.StopReason == nil && len(res.Details) > 0 {
		exit.StopReason = cmp.Or(text(res.Details["stop_reason"]), text(res.Details["last_stop_reason"]))
	}
	if res.ExitCode == inferyard.ExitIncomplete {
		exit.Completeness = ptr("incomplete")
	}
	return exit
}
func runtimeResultError(res iyruntime.RunResult) *ApiError {
	if res.ExitCode == 0 || res.ExitCode == inferyard.ExitIncomplete || res.ExitCode == inferyard.ExitCancelled {
		return nil
	}
	e := Err(pickStr(res.ExitCode == inferyard.ExitBlocked, "cli_blocked", "cli_error"))
	populateDirectExecutionErrorWithStderr(e, res.Limitations, res.Details, []byte(res.Stderr))
	return e
}
func IncompleteRunError(task RunTask) *ApiError {
	e, details := Err("run_incomplete"), map[string]any{}
	if st := strings.TrimSpace(task.State); st != "" && st != "done" {
		details["task_state"] = st
	}
	if task.Exit != nil {
		if len(task.Exit.Limitations) > 0 {
			e.Limitations = slices.Clone(task.Exit.Limitations)
		}
		for k, v := range map[string]string{"stop_reason": str(task.Exit.StopReason), "cli_status": str(task.Exit.CliStatus), "completeness": str(task.Exit.Completeness)} {
			if t := strings.TrimSpace(v); t != "" {
				details[k] = t
			}
		}
		if task.Exit.ExitCode != 0 {
			details["exit_code"] = task.Exit.ExitCode
		}
	}
	if len(details) > 0 {
		e.Details = details
	}
	return e
}
func (s *Service) runtimeStartTicksFn() func(int) (int64, error) {
	if s.identityReader == nil {
		return nil
	}
	r := s.identityReader
	return func(pid int) (int64, error) { return r(int64(pid)) }
}
func (s *Service) runBatchInProcess(ctx context.Context, rec dirtyRecovery, emitter *evidence.LiveEventEmitter, opts iyruntime.BatchRunOptions) runExecResult {
	s.releaseDBMemoryForModel(ctx)
	opts.RecoveryConfirm, opts.RecoveryToken, opts.RecoveryNote = rec.Confirm, rec.Token, rec.Note
	opts.LiveEvents, opts.StatePath, opts.ProcessStartTicksFn, opts.WorkspaceDB = emitter, s.hostStatePath, s.runtimeStartTicksFn(), s.workspaceDBForWrite()
	res, err := s.runRuntimeExec(ctx, func(callCtx context.Context) iyruntime.RunResult {
		runtimeHooksMu.RLock()
		fn := executeBatchRunFn
		runtimeHooksMu.RUnlock()
		return fn(callCtx, opts)
	})
	return runExecResult{res, err}
}
func (s *Service) executeRunInProcess(ctx context.Context, t *runEntry, emitter *evidence.LiveEventEmitter) runExecResult {
	rec := s.resolveRunRecovery(t)
	if t.Task.Kind == "resume" {
		return s.runBatchInProcess(ctx, rec, emitter, iyruntime.BatchRunOptions{ResumeFrom: str(t.Task.ResumeFrom), EndpointURL: t.resumeEndpoint, ServerPID: cloneValPtr(t.resumeServerPID)})
	}
	s.releaseDBMemoryForModel(ctx)
	res, err := s.runRuntimeExec(ctx, func(callCtx context.Context) iyruntime.RunResult {
		runtimeHooksMu.RLock()
		fn := executeSingleRunFn
		runtimeHooksMu.RUnlock()
		return fn(callCtx, iyruntime.SingleRunOptions{
			ConfigPath: str(t.Task.ConfigPath), Kind: "run",
			RecoveryConfirm: rec.Confirm, RecoveryToken: rec.Token, RecoveryNote: rec.Note,
			LiveEvents: emitter, StatePath: s.hostStatePath, ProcessStartTicksFn: s.runtimeStartTicksFn(), WorkspaceDB: s.workspaceDBForWrite(),
		})
	})
	return runExecResult{res, err}
}
func (s *Service) dirtyRecoveryForProcess(newPID, newStartTicks int64) dirtyRecovery {
	if newPID <= 0 || newStartTicks <= 0 {
		return dirtyRecovery{}
	}
	host := s.hostStatePath
	if host == "" {
		host, _ = evidence.HostStatePath()
	}
	dirty, err := evidence.ReadDirtyState(host)
	if host == "" || err != nil || dirty == nil || dirty.DirtyToken == "" || dirty.ServerPID <= 0 || dirty.ProcessStartTicks <= 0 {
		return dirtyRecovery{}
	}
	isStale := func(pid, ticks int64) bool {
		if newPID == pid && newStartTicks == ticks {
			return false
		}
		alive, err := s.sameEngineProcess(engineProcessIdentity{PID: pid, StartTicks: ticks})
		return err == nil && !alive
	}
	if !isStale(dirty.ServerPID, dirty.ProcessStartTicks) || slices.ContainsFunc(dirty.LocalProcesses, func(p evidence.DirtyProcess) bool { return !isStale(p.PID, p.StartTicks) }) {
		return dirtyRecovery{}
	}
	return dirtyRecovery{true, dirty.DirtyToken, studioDirtyRecoveryNote}
}
func (s *Service) resolveRunRecovery(t *runEntry) dirtyRecovery {
	switch {
	case t == nil:
		return dirtyRecovery{}
	case t.local != nil && t.local.bound != nil:
		return s.dirtyRecoveryForProcess(t.local.bound.Pid, t.local.bound.StartTicks)
	case str(t.Task.ConfigPath) != "":
		if _, _, _, pid, ticks, err := readConfigWithEndpoint(*t.Task.ConfigPath); err == nil {
			if alive, checkErr := s.sameEngineProcess(engineProcessIdentity{PID: pid, StartTicks: ticks}); checkErr == nil && alive {
				return s.dirtyRecoveryForProcess(pid, ticks)
			}
		}
	case t.Task.Kind == "resume" && t.resumeServerPID != nil && *t.resumeServerPID > 0:
		if pid := int64(*t.resumeServerPID); pid > 0 {
			if ticks, err := s.processTicks(pid); err == nil && ticks > 0 {
				return s.dirtyRecoveryForProcess(pid, ticks)
			}
		}
	}
	return dirtyRecovery{}
}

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
	Model, Engine string
	Context       int
}
type speedTaskWire struct {
	Version int     `json:"version"`
	Task    RunTask `json:"task"`
}

var speedFailureMsgKey = map[string]string{
	"human_corpus_review_required": "core.context_speed.err.corpus_review_required",
	"context_unsupported":          "core.context_speed.err.context_unsupported",
	"model_context_unsupported":    "core.context_speed.err.context_unsupported",
	"device_preflight_blocked":     "core.context_speed.err.resource_budget_blocked",
	"insufficient_host_memory":     "core.context_speed.err.resource_budget_blocked",
	"insufficient_device_memory":   "core.context_speed.err.resource_budget_blocked",
}

func (s *Service) StartContextSpeed(req StartContextSpeedRequest) (RunTask, *ApiError) {
	if req.Model == "" || req.Engine == "" || !inferyard.ValidContextSpeedContext(req.Context) {
		return RunTask{}, Err("invalid_request")
	}
	var speedBackend string
	if entry, ok := findRegistryEntry(s.registry().engines, req.Engine); ok {
		if entry.installation != "" {
			return RunTask{}, Err("local_engine_context_speed_unsupported")
		}
		speedBackend = NormalizeComputeBackend(entry.engine.Backend)
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	w, results := workspaceRoot(u), s.resultsRoot(u)
	if w == nil || results == nil {
		return RunTask{}, Conflict("settings_incomplete")
	}
	id := uuid()
	ops, e1 := Resolve(*w, filepath.Join(*w, "context-speed-operations", id))
	batch, e2 := Resolve(*results, filepath.Join(*results, "context-speed-"+id))
	if e1 != nil || e2 != nil {
		return RunTask{}, pick(e1 != nil, Err("invalid_request"), Conflict("output_root_outside_results"))
	}
	ctx, cancel := context.WithCancel(s.ctx)
	t := &runEntry{
		Task: RunTask{TaskId: id, Kind: "context_speed", State: "starting", Backend: speedBackend, CreatedAt: now(), ContextSpeed: &ContextSpeedTask{Model: req.Model, Engine: req.Engine, Context: req.Context, Stage: "preparing", Operations: ops}},
		root: batch, cancel: cancel,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := cmp.Or(s.admitRunLocked(), pick(s.runsActiveLocked(), Conflict("run_active"), (*ApiError)(nil))); err != nil {
		cancel()
		return RunTask{}, err
	}
	if p := s.primaryEngineLocked(); p != nil && p.state.State != "stopped" && p.state.State != "failed" {
		cancel()
		return RunTask{}, Conflict("engine_active")
	}
	if s.saveSpeedTaskDB(s.currentWorkspaceRootLocked(), t.Task) != nil {
		cancel()
		return RunTask{}, Err("task_record_write_failed")
	}
	s.runs = append(s.runs, t)
	s.speedPreparing.Add(1)
	s.pub("run.state", map[string]any{"task": t.Task})
	go func() {
		defer s.speedPreparing.Done()
		defer cancel()
		failure := s.prepareContextSpeed(ctx, t, req)
		s.mu.Lock()
		failed := failure != nil || ctx.Err() != nil || s.closing
		if failed && failure == nil {
			s.mu.Unlock()
			s.cleanupRunDirs(t)
			s.mu.Lock()
		}
		defer s.mu.Unlock()
		if failed {
			t.Task.State, t.Task.Error, t.Task.FinishedAt = pickStr(ctx.Err() != nil, "cancelled", "failed"), failure, ptr(now())
		} else {
			t.Task.Queued, t.Task.ContextSpeed.Stage, t.cancel = true, "queued", nil
			s.signal()
		}
		s.state(t)
	}()
	return clone(t.Task), nil
}
func applySpeedFailureMessage(failure *ApiError) *ApiError {
	if failure != nil {
		for _, r := range append(slices.Clone(failure.Limitations), mapString(failure.Details, "reason")) {
			if k := speedFailureMsgKey[r]; k != "" {
				failure.Message = l10n.TR(k)
				break
			}
		}
	}
	return failure
}
func (s *Service) prepareContextSpeed(ctx context.Context, t *runEntry, req StartContextSpeedRequest) (failure *ApiError) {
	ownedStarted, opsCreated := false, false
	setStage := func(st string) { s.withLock(func() { t.Task.ContextSpeed.Stage = st; s.state(t) }) }
	checkWS := func(out string) *ApiError {
		w := workspaceRoot(s.userSettings())
		if w == nil {
			return Err("settings_incomplete")
		}
		if p, e := Resolve(*w, out); e != nil || p != filepath.Clean(out) {
			return Err("output_root_outside_workspace")
		}
		return nil
	}
	defer func() {
		if failure != nil && ownedStarted {
			_ = s.stopEngineOnPrepFail(ctx)
		}
		if failure != nil && opsCreated {
			s.cleanupRunDirs(t)
		}
	}()
	model, e := s.resourcePath(req.Model, false)
	if e != nil {
		return e
	}
	ops := t.Task.ContextSpeed.Operations
	if _, err := os.Lstat(ops); !os.IsNotExist(err) {
		return Conflict("output_exists")
	}
	opsCreated = true
	candidate, bound, planRoot := filepath.Join(ops, "candidates", "selected"), filepath.Join(ops, "bound", "selected"), filepath.Join(ops, "plans", "selected")
	if os.MkdirAll(filepath.Dir(candidate), 0o700) != nil || os.MkdirAll(filepath.Dir(bound), 0o700) != nil {
		return Err("internal_error")
	}
	if ctx != nil && ctx.Err() != nil {
		return Err("cancelled")
	}
	if e = checkWS(candidate); e != nil {
		return e
	}
	engPath, receiptPath, e := s.resolveCommunityEngineLocator(req.Engine, runtime.GOOS)
	if e != nil {
		return e
	}
	ctxSize := req.Context
	created, err := runTrackedExec(s, ctx, func(callCtx context.Context) (map[string]any, error) {
		return createCandidate(callCtx, preparation.CreateCandidateOptions{Profile: "context-speed", ContextSize: &ctxSize, Model: model, Engine: engPath, RuntimeReceipt: receiptPath, Bundle: inferyard.ContextSpeedBundleID, Results: t.root, Out: candidate})
	})
	if err != nil {
		return applySpeedFailureMessage(preparationErrorToAPI(ctx, err))
	}
	setStage("binding")
	var startup Startup
	if rawDesc := created["description"]; rawDesc != nil {
		descMap, okMap := rawDesc.(map[string]any)
		desc, descErr := iyconfig.CandidateDescriptionFromMap(descMap)
		if !okMap || descErr != nil {
			return Err("cli_error")
		}
		startup = startupFromDescription(desc)
	} else if startup, e = s.Startup(candidate); e != nil {
		return e
	}
	var engine EngineState
	exclude := map[int]bool{}
	for attempt := range 8 {
		if host, curPort, vErr := validateStartup(startup); vErr == nil && curPort > 0 {
			s.withLock(func() {
				for p := range s.occupiedPortsLocked() {
					exclude[p] = true
				}
			})
			addProcessReservedPorts(exclude)
			if freePort, pErr := ChooseFreePortExcluding(host, curPort, exclude); pErr == nil && freePort > 0 && freePort != curPort {
				if rewritten, ok := rewriteStartupPort(startup, freePort); ok {
					startup = rewritten
				}
			}
		}
		if engine, e = s.startFromStartup(startup, EngineOriginContextSpeed, candidate); e == nil || e.Code != "engine_port_in_use" || attempt == 7 {
			break
		}
		if _, failedPort, vErr := validateStartup(startup); vErr == nil && failedPort > 0 {
			exclude[failedPort] = true
		}
	}
	if e != nil {
		return e
	}
	ownedStarted = true
	if engine, e = s.awaitSingleEngineReady(ctx, engine, false); e != nil {
		return e
	}
	if e = cmp.Or(checkWS(bound), pick(engine.Pid <= 0 || engine.Endpoint == "", Err("invalid_request"), (*ApiError)(nil))); e != nil {
		return e
	}
	if err := s.bindPreparedService(ctx, filepath.Join(candidate, "candidate.toml"), engine, bound); err != nil {
		return applySpeedFailureMessage(preparationErrorToAPI(ctx, err))
	}
	setStage("planning")
	if _, err := Resolve(ops, planRoot); err != nil {
		return Err("invalid_request")
	}
	if e = checkWS(planRoot); e != nil {
		return e
	}
	if os.MkdirAll(filepath.Dir(planRoot), 0o700) != nil {
		return Err("internal_error")
	}
	if _, err := runTrackedExec(s, ctx, func(_ context.Context) (map[string]any, error) {
		runtimeHooksMu.RLock()
		fn := writeContextSpeedPlan
		runtimeHooksMu.RUnlock()
		return fn(iyconfig.ContextSpeedPlanOptions{ConfigPath: filepath.Join(bound, "config.toml"), OutDir: planRoot})
	}); err != nil {
		return applySpeedFailureMessage(preparationErrorToAPI(ctx, err))
	}
	if ctx != nil && ctx.Err() != nil {
		return Err("cancelled")
	}
	plan, e := readSpeedPlan(filepath.Join(planRoot, "plan.json"))
	if e != nil {
		return e
	}
	if _, err := os.Lstat(t.root); !os.IsNotExist(err) {
		return Conflict("output_exists")
	}
	s.withLock(func() {
		t.probeEndpoint, t.probePID, t.Task.ContextSpeed.Plan = engine.Endpoint, max(0, int(engine.Pid)), &plan
		t.Task.ContextSpeed.Batch = &SpeedBatchRef{Path: t.root, Runs: []inferyard.SpeedRunRef{}}
	})
	return nil
}
func (s *Service) executeContextSpeed(t *runEntry) {
	ctx, cancel := s.beginRunCtx(t, "measuring")
	defer cancel()
	exclusivity, inbox, done := s.startRunExclusivity(ctx, t), newLiveEventInbox(), make(chan runExecResult, 1)
	go func() {
		if e := s.speedExecutionBoundary(t); e != nil {
			done <- runExecResult{iyruntime.RunResult{ExitCode: inferyard.ExitToolError}, e}
			return
		}
		eng := s.Engine()
		done <- s.runBatchInProcess(ctx, s.dirtyRecoveryForProcess(eng.Pid, eng.StartTicks), newInboxLiveEmitter(inbox), iyruntime.BatchRunOptions{PlanDir: t.Task.ContextSpeed.Plan.Path, OutputRoot: t.root})
	}()
	ticker := time.NewTicker(fallbackTailInterval)
	defer ticker.Stop()
	var outcome runExecResult
	var ownershipError, streamed bool
	applyLive := func() {
		for _, ev := range inbox.drain() {
			if ev.Kind == inferyard.LiveEventBatchTrialSealed && ev.Completed > 0 {
				streamed = true
				s.withLock(func() {
					if ev.Completed > t.Task.ContextSpeed.Completed {
						t.Task.ContextSpeed.Completed = ev.Completed
						s.state(t)
					}
				})
			}
		}
	}
	checkDisk := func() bool {
		if t.Task.ContextSpeed.Plan == nil {
			return false
		}
		runs, e := evidence.ContextSpeedRuns(t.root, t.Task.ContextSpeed.Plan.SHA256, t.Task.ContextSpeed.Plan.TrialIDs)
		if e != nil {
			cancel()
			return true
		}
		count := 0
		for _, r := range runs {
			if r.State == evidence.Sealed {
				count++
			}
		}
		s.withLock(func() {
			if t.Task.ContextSpeed.Completed != count {
				t.Task.ContextSpeed.Completed = count
				s.state(t)
			}
		})
		return false
	}
	for doneLoop := false; !doneLoop; {
		select {
		case <-inbox.wake:
			applyLive()
		case outcome = <-done:
			applyLive()
			ownershipError = ownershipError || checkDisk()
			doneLoop = true
		case <-ticker.C:
			applyLive()
			exclusivity.poll(ctx, t)
			if !streamed && checkDisk() {
				ownershipError = true
			}
		}
	}
	s.withLock(func() { t.commandActive, t.Task.Exit = false, buildRunExit(outcome.res, nil) })
	state, failure := "done", (*ApiError)(nil)
	switch {
	case ownershipError:
		state, failure = "failed", Err("run_identity_mismatch")
	case outcome.res.ExitCode == inferyard.ExitCancelled:
		state = "cancelled"
	case outcome.res.ExitCode < 0:
		state, failure = "failed", Err("cli_forced_or_unfinished_exit")
	case outcome.err != nil && ctx.Err() == nil:
		state, failure = "failed", Err("cli_error")
	case outcome.res.ExitCode != 0 && outcome.res.ExitCode != inferyard.ExitIncomplete:
		state, failure = "failed", runtimeResultError(outcome.res)
	case ctx.Err() != nil:
		state = "cancelled"
	}
	if _, e := os.Stat(filepath.Join(t.root, "batch.json")); e == nil {
		readCtx, stop := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
		var readingTask *ContextSpeedTask
		var taskID string
		s.withLock(func() {
			t.cancel, t.Task.ContextSpeed.Stage = stop, "reading"
			s.state(t)
			readingTask, taskID = clone(t.Task.ContextSpeed), t.Task.TaskId
		})
		result, e := s.readContextSpeed(readCtx, taskID, readingTask)
		stop()
		if e == nil && result.ReadState == "readable" {
			if ws := s.currentWorkspaceRoot(); ws != "" {
				_ = s.saveSpeedResultDB(ws, taskID, result)
			}
		}
		s.withLock(func() {
			if e != nil {
				state, failure = pickStr(state == "done", "failed", state), cmp.Or(failure, e)
				return
			}
			t.Task.ContextSpeed.DisplayModel, t.Task.ContextSpeed.DisplayEngine, t.Task.ContextSpeed.Completed = result.Metadata.Model.DisplayName, result.Metadata.Engine.Release, result.Execution.Counts.Completed
			t.Task.ContextSpeed.Batch.Runs = []inferyard.SpeedRunRef{}
			for _, sample := range result.Samples {
				if sample.Run != nil {
					t.Task.ContextSpeed.Batch.Runs = append(t.Task.ContextSpeed.Batch.Runs, *sample.Run)
				}
			}
		})
	}
	exclusivity.finish(t)
	s.cleanupRunDirs(t)
	s.withLock(func() {
		t.Task.State, t.Task.Error, t.Task.FinishedAt = state, failure, ptr(now())
		if (state != "failed" && state != "cancelled") || !slices.Contains([]string{"preparing", "binding", "planning", "measuring", "reading"}, t.Task.ContextSpeed.Stage) {
			t.Task.ContextSpeed.Stage = state
		}
		s.pruneTerminalRunsLocked()
		s.state(t)
	})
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
	if plan, err := Resolve(*w, t.Task.ContextSpeed.Plan.Path); err != nil || plan != t.Task.ContextSpeed.Plan.Path {
		return os.ErrInvalid
	} else if ref, e := readSpeedPlan(plan); e != nil || ref.SHA256 != t.Task.ContextSpeed.Plan.SHA256 {
		return os.ErrInvalid
	}
	return nil
}
func readSpeedPlan(path string) (SpeedPlanRef, *ApiError) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return SpeedPlanRef{}, Err("plan_unreadable")
	}
	p, ok := unjson[struct {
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
	}](raw)
	if !ok || p.SchemaVersion != 3 || p.Experiment.Profile != "context-speed.v1" || len(p.SHA256) != 64 || len(p.Trials) != 5 || p.Experiment.Budget.MaxRequests != 5 || p.Experiment.Budget.MaxWallSeconds <= 0 {
		return SpeedPlanRef{}, Err("plan_invalid")
	}
	ref, seen := SpeedPlanRef{Path: path, SHA256: p.SHA256, MaxWallSeconds: p.Experiment.Budget.MaxWallSeconds, TrialIDs: make([]string, 0, len(p.Trials))}, make(map[string]bool, len(p.Trials))
	for i, t := range p.Trials {
		if t.ID == "" || t.RepeatIndex != i || seen[t.ID] {
			return SpeedPlanRef{}, Err("plan_invalid")
		}
		seen[t.ID], ref.TrialIDs = true, append(ref.TrialIDs, t.ID)
	}
	return ref, nil
}
func resolveUnderCanonical(canonRoot, target string) (string, error) {
	if canonRoot == "" || target == "" || strings.ContainsRune(target, 0) {
		return "", os.ErrInvalid
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(canonRoot, target)
	}
	resolved, err := canonical(target)
	if err != nil || !withinCanonicalDir(canonRoot, resolved) {
		return "", cmp.Or(err, os.ErrPermission)
	}
	return resolved, nil
}
func resolveFrozenPlanFile(canonBatch, name string) (string, error) {
	frozenDir := filepath.Join(canonBatch, "frozen-plan")
	filePath := filepath.Join(frozenDir, name)
	if isNonSymlinkDir(frozenDir) && isRegularNonSymlink(filePath) {
		return filePath, nil
	}
	return resolveUnderCanonical(canonBatch, filePath)
}
func (s *Service) saveSpeedTaskDB(wsRoot string, task RunTask) error {
	if task.TaskId == "" || strings.ContainsAny(task.TaskId, `/\:.`) {
		return os.ErrInvalid
	}
	raw, err := json.Marshal(speedTaskWire{1, task})
	if err != nil {
		return err
	}
	row := store.ContextSpeedTaskRow{TaskID: task.TaskId, State: task.State, CreatedAt: task.CreatedAt, UpdatedAt: now(), TaskJSON: string(raw)}
	if cs := task.ContextSpeed; cs != nil {
		row.Stage = cs.Stage
		if cs.Batch != nil {
			row.BatchPath = cs.Batch.Path
		}
		if cs.Plan != nil {
			row.PlanPath, row.PlanSHA256 = cs.Plan.Path, cs.Plan.SHA256
		}
	}
	ok, err := s.withWorkspaceDB(wsRoot, true, func(ctx context.Context, wdb *store.WorkspaceDB) error { return wdb.UpsertContextSpeedTask(ctx, row) })
	return cmp.Or(err, pick(ok, error(nil), os.ErrInvalid))
}
func (s *Service) saveSpeedResultDB(wsRoot, taskID string, result inferyard.ContextSpeedResult) error {
	if taskID == "" || strings.ContainsAny(taskID, `/\:.`) || result.ReadState != "readable" || result.ReadError != nil {
		return os.ErrInvalid
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	ok, err := s.withWorkspaceDB(wsRoot, true, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		return wdb.SaveContextSpeedResult(ctx, taskID, string(raw))
	})
	return cmp.Or(err, pick(ok, error(nil), os.ErrInvalid))
}
func (s *Service) loadPersistedSpeedResultFromDB(wsRoot, taskID string, task *ContextSpeedTask) (inferyard.ContextSpeedResult, bool) {
	if wsRoot == "" || taskID == "" || strings.ContainsAny(taskID, `/\:.`) || task == nil {
		return inferyard.ContextSpeedResult{}, false
	}
	var res inferyard.ContextSpeedResult
	var ok bool
	_, _ = s.withWorkspaceDB(wsRoot, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		if raw, found, err := wdb.GetContextSpeedResult(ctx, taskID); err == nil && found && raw != "" {
			if parsed, dec := unjson[inferyard.ContextSpeedResult]([]byte(raw)); dec && parsed.ReadState == "readable" && validateContextSpeedPlanBindings(task, parsed) == nil {
				res, ok = parsed, true
			}
		}
		return nil
	})
	return res, ok
}
func parseSpeedTaskRecord(id string, raw []byte, canonW, canonResults string) RunTask {
	row := RunTask{TaskId: id, Kind: "context_speed", State: "failed", Error: Err("task_record_invalid"), ContextSpeed: &ContextSpeedTask{Stage: "failed"}}
	wire, ok := unjson[speedTaskWire](raw)
	if !ok || wire.Version != 1 || wire.Task.TaskId != id || wire.Task.Kind != "context_speed" || wire.Task.ContextSpeed == nil {
		return row
	}
	v := wire.Task
	if v.ContextSpeed.Batch != nil {
		if _, err := resolveUnderCanonical(canonResults, v.ContextSpeed.Batch.Path); err != nil {
			return row
		}
	}
	if v.ContextSpeed.Plan != nil {
		if _, err := resolveUnderCanonical(canonW, v.ContextSpeed.Plan.Path); err != nil {
			return row
		}
	}
	if !terminal(v.State) {
		v.State, v.Error = "failed", Err("task_interrupted")
	}
	return v
}
func (s *Service) ContextSpeedHistory() ([]RunTask, *ApiError) {
	u := s.userSettings()
	w, results := workspaceRoot(u), s.resultsRoot(u)
	if w == nil || results == nil {
		return []RunTask{}, nil
	}
	canonW, errW := canonical(*w)
	canonResults, errR := canonical(*results)
	if errW != nil || errR != nil {
		return nil, Err("task_history_unreadable")
	}
	rows, seenIDs, knownBatches := []RunTask{}, map[string]bool{}, map[string]bool{}
	addRow := func(row RunTask) {
		if seenIDs[row.TaskId] {
			return
		}
		seenIDs[row.TaskId], rows = true, append(rows, row)
		if row.ContextSpeed != nil && row.ContextSpeed.Batch != nil {
			knownBatches[row.ContextSpeed.Batch.Path] = true
		}
	}
	_, _ = s.withWorkspaceDB(canonW, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		if dbRows, err := wdb.ListContextSpeedTasks(ctx, store.Budget{MaxRows: 10000}); err == nil {
			for _, r := range dbRows {
				addRow(parseSpeedTaskRecord(r.TaskID, []byte(r.TaskJSON), canonW, canonResults))
			}
		}
		return nil
	})
	if entries, err := os.ReadDir(filepath.Join(canonW, "logs", "context-speed-tasks")); err == nil {
		for _, ent := range entries {
			if id, ok := strings.CutSuffix(ent.Name(), ".json"); !ent.IsDir() && ok && !seenIDs[id] {
				if raw, err := os.ReadFile(filepath.Join(canonW, "logs", "context-speed-tasks", ent.Name())); err == nil {
					addRow(parseSpeedTaskRecord(id, raw, canonW, canonResults))
				}
			}
		}
	}
	paths, scanErr := evidence.ContextSpeedBatchPaths(*results)
	if scanErr != nil {
		return rows, Err("task_history_unreadable")
	}
	var regModels, regEngines map[string]string
	for _, path := range paths {
		if !withinCanonicalDir(canonResults, path) || !isNonSymlinkDir(path) {
			var err error
			if path, err = resolveUnderCanonical(canonResults, path); err != nil {
				continue
			}
		}
		if knownBatches[path] {
			continue
		}
		if regModels == nil {
			reg := s.registry()
			regModels, regEngines = make(map[string]string, len(reg.models)), make(map[string]string, len(reg.engines))
			for _, e := range reg.models {
				if p, err := canonical(e.path); err == nil && regModels[p] == "" {
					regModels[p] = e.model.Name
				}
			}
			for _, e := range reg.engines {
				if p, err := canonical(e.path); err == nil && regEngines[p] == "" {
					regEngines[p] = e.engine.Name
				}
			}
		}
		var plan SpeedPlanRef
		planErr := Err("plan_unreadable")
		if planPath, err := resolveFrozenPlanFile(path, "plan.json"); err == nil {
			plan, planErr = readSpeedPlan(planPath)
		}
		hash := sha256.Sum256([]byte(path))
		task := RunTask{TaskId: fmt.Sprintf("batch%x", hash[:16]), Kind: "context_speed", State: "done", ContextSpeed: &ContextSpeedTask{Stage: "done", Batch: &SpeedBatchRef{Path: path}}}
		if planErr != nil {
			task.State, task.Error = "failed", planErr
		} else {
			task.ContextSpeed.Plan = &plan
		}
		if cfgPath, err := resolveFrozenPlanFile(path, "config.json"); err == nil {
			if raw, err := os.ReadFile(cfgPath); err == nil {
				if cfg, ok := unjson[map[string]any](raw); ok {
					m, e, c := obj(cfg["model"]), obj(cfg["engine"]), obj(cfg["conditions"])
					task.ContextSpeed.DisplayModel, task.ContextSpeed.DisplayEngine, task.ContextSpeed.Context = str(text(m["display_name"])), str(text(e["release"])), int(int64Val(integer(c["context_size"])))
					if mp := str(text(m["local_path"])); mp != "" {
						if want, err := canonical(mp); err == nil && regModels[want] != "" {
							task.ContextSpeed.Model = regModels[want]
						}
					}
					if ep := str(text(e["binary_path"])); ep != "" {
						if want, err := canonical(ep); err == nil && regEngines[want] != "" {
							task.ContextSpeed.Engine = regEngines[want]
						}
					}
				}
			}
		}
		addRow(task)
	}
	for _, t := range s.RunTasks() {
		if t.ContextSpeed == nil {
			continue
		}
		if i := slices.IndexFunc(rows, func(r RunTask) bool { return r.TaskId == t.TaskId }); i >= 0 {
			rows[i] = t
		} else {
			rows = append(rows, t)
		}
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].CreatedAt > rows[j].CreatedAt })
	return rows, nil
}
func (s *Service) ReadContextSpeed(ctx context.Context, id string) (inferyard.ContextSpeedResult, *ApiError) {
	rows, e := s.ContextSpeedHistory()
	if e != nil {
		return inferyard.ContextSpeedResult{}, e
	}
	i := slices.IndexFunc(rows, func(t RunTask) bool { return t.TaskId == id })
	switch {
	case i < 0:
		return inferyard.ContextSpeedResult{}, Err("not_found")
	case !terminal(rows[i].State):
		return inferyard.ContextSpeedResult{}, Conflict("run_active")
	}
	return s.readContextSpeed(ctx, rows[i].TaskId, rows[i].ContextSpeed)
}
func (s *Service) readContextSpeed(ctx context.Context, taskID string, task *ContextSpeedTask) (inferyard.ContextSpeedResult, *ApiError) {
	if task == nil || task.Batch == nil {
		return inferyard.ContextSpeedResult{}, Err("batch_not_created")
	}
	u := s.userSettings()
	w, results := workspaceRoot(u), s.resultsRoot(u)
	if results == nil {
		return inferyard.ContextSpeedResult{}, Err("settings_incomplete")
	}
	path, err := Resolve(*results, task.Batch.Path)
	switch {
	case err != nil:
		return inferyard.ContextSpeedResult{}, Err("output_root_outside_results")
	case ctx.Err() != nil:
		return inferyard.ContextSpeedResult{}, Err("cancelled")
	}
	if _, statErr := os.Lstat(path); os.IsNotExist(statErr) && w != nil && taskID != "" {
		if persisted, ok := s.loadPersistedSpeedResultFromDB(*w, taskID, task); ok {
			return persisted, nil
		}
	}
	execRes, err := analysis.ExecuteContextSpeed(ctx, path)
	switch {
	case isContextCancelled(ctx, err):
		return inferyard.ContextSpeedResult{}, Err("cancelled")
	case err != nil:
		return inferyard.ContextSpeedResult{}, Err("cli_error")
	}
	r, err := execRes.TypedResult()
	if err == nil && r.ReadError != nil {
		e := Err(pickStr(execRes.ExitCode == 2, "cli_blocked", "cli_error"))
		if fixedReason.MatchString(r.ReadError.Code) {
			e.Limitations = []string{r.ReadError.Code}
		}
		return inferyard.ContextSpeedResult{}, e
	}
	if err != nil || execRes.EvidenceDir == "" {
		return inferyard.ContextSpeedResult{}, Err("context_speed_invalid_response")
	}
	if returned, err := Resolve(*results, execRes.EvidenceDir); err != nil || returned != path {
		return inferyard.ContextSpeedResult{}, Err("batch_identity_mismatch")
	}
	if planErr := validateContextSpeedPlanBindings(task, r); planErr != nil {
		return inferyard.ContextSpeedResult{}, planErr
	}
	for _, sample := range r.Samples {
		if sample.Run != nil {
			if _, err := Resolve(path, filepath.Join(path, filepath.FromSlash(sample.Run.Path))); err != nil {
				return inferyard.ContextSpeedResult{}, Err("run_identity_mismatch")
			}
		}
	}
	return r, nil
}
func isContextCancelled(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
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
func (s *Service) StartNodeContextSpeed(ctx context.Context, nodeID string, req StartContextSpeedRequest) (RunTask, *ApiError) {
	if isLocalNode(nodeID) {
		return s.StartContextSpeed(req)
	}
	if s.nodes == nil || !validNodeID(nodeID) || strings.TrimSpace(req.Model) == "" || strings.TrimSpace(req.Engine) == "" || !inferyard.ValidContextSpeedContext(req.Context) {
		return RunTask{}, Err("invalid_request")
	}
	if apiErr := s.nodeSweepGuard(ctx, nodeID); apiErr != nil {
		return RunTask{}, apiErr
	}
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	mp, mn, ep, en, _, inst, rcpt, apiErr := resolveRemoteServiceAssets(snap, StandaloneStartRequest{Model: req.Model, Engine: req.Engine, ContextSize: int64(req.Context)})
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	if inst != "" || strings.HasSuffix(strings.ToLower(ep), "installation.json") {
		return RunTask{}, Err("local_engine_context_speed_unsupported")
	}
	params := map[string]any{"action": "context_speed", "model_path": mp, "model_name": mn, "engine_path": ep, "engine_name": en, "context_size": req.Context}
	if rcpt != "" {
		params["runtime_receipt"] = rcpt
	}
	return s.startRemoteJob(ctx, nodeID, params)
}
func (s *Service) ReadNodeContextSpeed(ctx context.Context, nodeID, taskID string) (inferyard.ContextSpeedResult, *ApiError) {
	if isLocalNode(nodeID) {
		return s.ReadContextSpeed(ctx, taskID)
	}
	if !validNodeID(nodeID) || !validRemoteCacheID(taskID) {
		return inferyard.ContextSpeedResult{}, Err("invalid_request")
	}
	kvKey := "remote_speed:" + nodeID + "/" + taskID
	if cachedStr, ok := s.getStudioKV(kvKey); ok && cachedStr != "" {
		if parsed, err := inferyard.ParseContextSpeedDocument([]byte(cachedStr)); err == nil {
			return parsed, nil
		}
	}
	if s.nodes == nil {
		return inferyard.ContextSpeedResult{}, Err("not_found")
	}
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodJobSpeedResult, map[string]any{"job_id": taskID}, &raw); err != nil {
		return inferyard.ContextSpeedResult{}, err
	}
	parsed, err := inferyard.ParseContextSpeedDocument(raw)
	if err != nil {
		return inferyard.ContextSpeedResult{}, Err("context_speed_unreadable")
	}
	s.setStudioKV(kvKey, string(raw), "")
	return parsed, nil
}
