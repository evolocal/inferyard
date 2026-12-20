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
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
	iyprogress "inferyard/internal/progress"
	"inferyard/internal/provisioning"
	iyruntime "inferyard/internal/runtime"
	"inferyard/internal/store"
	"inferyard/internal/supervisor/proctree"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
	"math"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// --- Run & Progress Types ---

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

type ResourceSource struct {
	Metric, Collector, Name, ClockID, Unit, Semantics string
}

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
	ModelName, EngineName string
	Bundles               []string
	ServicePID            int64
	Endpoint              string
	ReasoningMode         string
}

type CandidateRun struct {
	CandidatePath string
	Bundle        string
	Family        string
	Description   *inferyard.CandidateDescription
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

// --- Run Queue & Standard Execution ---

const (
	studioDirtyRecoveryNote       = "studio_replaced_service_process"
	maxRetainedTerminalRunDetails = 8
	liveProgressInterval          = 50 * time.Millisecond
	fallbackDiscoveryInterval     = 25 * time.Millisecond
	fallbackTailInterval          = 200 * time.Millisecond
	fallbackStreamedInterval      = 3 * time.Second
	exclusivityPollInterval       = 3 * time.Second
)

var (
	inspectWorkspace     = iyprogress.InspectWorkspaceTyped
	syncWorkspaceBundles = provisioning.SyncWorkspaceBundles
)

type runEntry struct {
	Task               RunTask
	Progress           *RunProgress
	Resources          []ResourceSample
	root               string
	cancel             context.CancelFunc
	recordRoot         string
	commandActive      bool
	local              *candidateRunState
	initialExclusivity string
	initialEvidence    *ExclusivityEvidence
	probeEndpoint      string
	probePID           int
	resumeEndpoint     string
	resumeServerPID    *int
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
	out := RunProgress{
		Phase: cloneValPtr(p.Phase), Total: cloneValPtr(p.Total), Done: p.Done,
		CurrentCaseId: cloneValPtr(p.CurrentCaseId), LastSeq: p.LastSeq,
	}
	if len(p.Cases) > 0 {
		out.Cases = make([]CaseProgress, len(p.Cases))
		for i, c := range p.Cases {
			c.Prompt, c.ReferenceAnswer, c.Response = nil, nil, nil
			out.Cases[i] = c
		}
	}
	return out
}

func (s *Service) pruneTerminalRunsLocked() {
	term := 0
	for i := len(s.runs) - 1; i >= 0; i-- {
		if r := s.runs[i]; r != nil && terminal(r.Task.State) {
			if term++; term > maxRetainedTerminalRunDetails {
				r.Resources = nil
				if r.Progress != nil {
					trimmed := lightweightRunProgress(r.Progress)
					r.Progress = &trimmed
				}
			}
		}
	}
}

func (s *Service) enqueueRunsLocked(entries []*runEntry) []RunTask {
	out := make([]RunTask, 0, len(entries))
	for _, t := range entries {
		s.runs = append(s.runs, t)
		s.state(t)
		out = append(out, clone(t.Task))
	}
	s.pruneTerminalRunsLocked()
	s.signal()
	return out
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
	entries := make([]*runEntry, 0, len(req.ConfigPaths))
	seen, bundles, excl := map[string]bool{}, map[string]bool{}, pickStr(strings.TrimSpace(req.InitialExclusivity) == ExclusivityExternal, ExclusivityExternal, "")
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
			Task: RunTask{
				TaskId: uuid(), Kind: "run", State: "starting", Queued: true,
				ConfigPath: &config, Bundle: &bundle, ReasoningMode: readConfigReasoning(config), CreatedAt: now(),
			},
			root: root, Resources: []ResourceSample{}, initialExclusivity: excl,
		})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.admitRunLocked(); e != nil {
		return nil, e
	}
	if slices.ContainsFunc(s.runs, func(t *runEntry) bool { return !terminal(t.Task.State) && seen[str(t.Task.ConfigPath)] }) {
		return nil, Conflict("queue_duplicate")
	}
	return s.enqueueRunsLocked(entries), nil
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
	found, err := s.inspectRunForResume(u, p)
	if err != nil {
		return RunTask{}, err
	}
	if !found.Resumable {
		return RunTask{}, Conflict("not_resumable")
	}
	var endpoint string
	var serverPID *int
	var probePID int
	if req.EndpointUrl != nil {
		endpoint, probePID = *req.EndpointUrl, int(*req.ServerPid)
		serverPID = &probePID
	}
	t := &runEntry{
		Task: RunTask{
			TaskId: uuid(), Kind: "resume", State: "starting", Queued: true,
			ResumeFrom: &p, Bundle: found.Bundle, ReasoningMode: readFrozenReasoning(p), CreatedAt: now(),
		},
		root: filepath.Dir(p), Resources: []ResourceSample{},
		probeEndpoint: endpoint, probePID: probePID, resumeEndpoint: endpoint, resumeServerPID: serverPID,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.admitRunLocked(); e != nil {
		return RunTask{}, e
	}
	if slices.ContainsFunc(s.runs, func(old *runEntry) bool { return !terminal(old.Task.State) && str(old.Task.ResumeFrom) == p }) {
		return RunTask{}, Conflict("queue_duplicate")
	}
	return s.enqueueRunsLocked([]*runEntry{t})[0], nil
}

func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) state(t *runEntry) {
	if t.Task.ContextSpeed != nil {
		if err := s.saveSpeedTaskDB(s.currentWorkspaceRootLocked(), t.Task); err != nil {
			t.Task.Error = Err("task_record_write_failed")
		}
	}
	_ = s.Bus.Publish("run.state", map[string]any{"task": t.Task})
}

func (s *Service) RunTasks() []RunTask {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]RunTask, 0, len(s.runs))
	for i := len(s.runs) - 1; i >= 0; i-- {
		out = append(out, clone(s.runs[i].Task))
	}
	return out
}

func (s *Service) RunDetail(id string) (RunTaskDetail, *ApiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.runs {
		if t.Task.TaskId == id {
			return clone(RunTaskDetail{t.Task, t.Progress, t.Resources}), nil
		}
	}
	return RunTaskDetail{}, Err("not_found")
}

func (s *Service) CancelRun(id string) (RunTask, *ApiError) {
	var cancelledQueued *runEntry
	defer func() {
		if cancelledQueued != nil {
			s.cleanupQueuedRun(cancelledQueued)
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.runs {
		if t.Task.TaskId != id {
			continue
		}
		if terminal(t.Task.State) {
			return RunTask{}, Conflict("invalid_state")
		}
		if t.Task.Queued {
			t.Task.State, t.Task.Queued, t.Task.FinishedAt = "cancelled", false, ptr(now())
			cancelledQueued = t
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
	return RunTask{}, Err("not_found")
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
			s.mu.Lock()
			if s.closing {
				s.mu.Unlock()
				return
			}
			var next *runEntry
			for _, t := range s.runs {
				if t.Task.Queued {
					next = t
					break
				}
			}
			if next != nil {
				next.Task.Queued, next.Task.StartedAt = false, ptr(now())
				s.state(next)
			}
			s.mu.Unlock()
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

func (s *Service) inspectRunForResume(u UserSettings, p string) (RunSummary, *ApiError) {
	if s.resultsRoot(u) == nil {
		return RunSummary{}, Conflict("settings_incomplete")
	}
	h, err := s.scan(u)
	if err != nil {
		return RunSummary{}, err
	}
	for _, r := range h.StandaloneRuns {
		if r.Path == p {
			return r, nil
		}
	}
	for _, b := range h.Batches {
		for _, r := range b.Runs {
			if r.Path == p {
				return r, nil
			}
		}
	}
	return RunSummary{}, Err("not_found")
}

// --- Live Run Monitor ---

type liveRunMonitor struct {
	s                              *Service
	t                              *runEntry
	cancel                         context.CancelFunc
	inbox                          *liveEventInbox
	beforeNames                    map[string]bool
	curInterval                    time.Duration
	ticker                         *time.Ticker
	flushTimer                     *time.Timer
	flushCh                        <-chan time.Time
	agg                            *aggregate
	ec, mc                         evidence.Cursor
	lastEventSeq, lastMemSeq       int64
	streamedEvents, streamedMemory bool
	pending                        bool
	tailErr                        error
	lastProgress, lastResources    time.Time
	resourcePending                []ResourceSample
}

func (m *liveRunMonitor) close() {
	m.ticker.Stop()
	if m.flushTimer != nil {
		m.flushTimer.Stop()
	}
}

func (m *liveRunMonitor) bindRun(runPath, runID string, inputs json.RawMessage) {
	if m.agg != nil {
		return
	}
	m.agg = newAggregate(inputs)
	m.s.mu.Lock()
	m.t.Task.RunPath, m.t.Task.RunId = ptr(runPath), ptr(runID)
	if m.t.Task.State != "cancelling" {
		m.t.Task.State = "running"
	}
	m.t.Progress = clone(&m.agg.Progress)
	m.s.state(m.t)
	m.s.mu.Unlock()
	if m.curInterval != fallbackTailInterval {
		m.curInterval = fallbackTailInterval
		m.ticker.Reset(m.curInterval)
	}
}

func (m *liveRunMonitor) ensureRunBound() {
	if m.agg != nil {
		return
	}
	entries, err := os.ReadDir(m.t.root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if m.beforeNames[entry.Name()] || !entry.IsDir() {
			continue
		}
		cand := filepath.Join(m.t.root, entry.Name())
		if run, err := evidence.ReadRun(cand, ""); err == nil {
			m.bindRun(run.Path, run.ID, run.Inputs)
			return
		}
		if _, err := os.Lstat(filepath.Join(cand, "batch.json")); err == nil {
			if _, err := evidence.ReadRegularJSONObject(filepath.Join(cand, "batch.json")); err == nil {
				if subs, err := os.ReadDir(filepath.Join(cand, "runs")); err == nil {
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
		}
	}
}

func (m *liveRunMonitor) appendResources(prevPhase string, pts []ResourceSample) {
	if str(m.agg.Progress.Phase) != prevPhase {
		m.pending = true
	}
	if len(pts) == 0 {
		return
	}
	m.s.mu.Lock()
	m.t.Resources = appendResources(m.t.Resources, pts)
	m.s.mu.Unlock()
	m.resourcePending = appendResources(m.resourcePending, pts)
}

func (m *liveRunMonitor) flushUpdates(force bool) {
	if m.agg == nil {
		return
	}
	progSnap := clone(&m.agg.Progress)
	publishProg := false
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
	m.s.mu.Lock()
	m.t.Progress = progSnap
	taskID, runID := m.t.Task.TaskId, cloneValPtr(m.t.Task.RunId)
	m.s.mu.Unlock()
	if publishProg {
		_ = m.s.Bus.Publish("run.progress", map[string]any{"task_id": taskID, "run_id": runID, "progress": lightweightRunProgress(progSnap)})
	}
	if len(publishRes) > 0 {
		_ = m.s.Bus.Publish("run.resources", map[string]any{"task_id": taskID, "points": publishRes})
	}
}

func recordFromRawRow(raw json.RawMessage) (evidence.Record, bool) {
	var rec evidence.Record
	if len(raw) == 0 || json.Unmarshal(raw, &rec) != nil || rec.Seq <= 0 {
		return evidence.Record{}, false
	}
	rec.Raw = append(json.RawMessage(nil), raw...)
	return rec, true
}

func (m *liveRunMonitor) processLive(force bool) {
	evs := m.inbox.drain()
	if len(evs) == 0 && !force {
		return
	}
	slowTicker := func() {
		if m.streamedEvents && m.streamedMemory && m.curInterval != fallbackStreamedInterval {
			m.curInterval = fallbackStreamedInterval
			m.ticker.Reset(m.curInterval)
		}
	}
	for _, ev := range evs {
		switch ev.Kind {
		case inferyard.LiveEventRunCreated:
			if m.agg == nil && ev.RunPath != "" {
				if run, err := evidence.ReadRun(ev.RunPath, ""); err == nil {
					m.bindRun(ev.RunPath, cmp.Or(ev.RunID, run.ID), run.Inputs)
				}
			}
		case inferyard.LiveEventTrialEvent:
			m.ensureRunBound()
			if m.agg == nil {
				continue
			}
			if ev.rowMap != nil {
				seq := int64(0)
				if s := integer(ev.rowMap["seq"]); s != nil {
					seq = *s
				}
				phase, evType := str(text(ev.rowMap["phase"])), str(text(ev.rowMap["event_type"]))
				if seq > m.lastEventSeq {
					m.lastEventSeq, m.streamedEvents, m.pending = seq, true, true
					slowTicker()
					m.agg.eventMap(seq, phase, evType, ev.rowMap)
				} else if seq <= 0 && (evType == "content" || evType == "reasoning") {
					m.pending = true
					m.agg.eventMap(0, phase, evType, ev.rowMap)
				}
			} else if rec, ok := recordFromRawRow(ev.Row); ok && rec.Seq > m.lastEventSeq {
				m.lastEventSeq, m.streamedEvents, m.pending = rec.Seq, true, true
				slowTicker()
				m.agg.events([]evidence.Record{rec})
			}
		case inferyard.LiveEventMemorySample:
			m.ensureRunBound()
			if m.agg == nil {
				continue
			}
			prevPhase := str(m.agg.Progress.Phase)
			if ev.rowMap != nil {
				if s := integer(ev.rowMap["seq"]); s != nil && *s > m.lastMemSeq {
					m.lastMemSeq, m.streamedMemory = *s, true
					slowTicker()
					if pt, ok := m.agg.applyResourceMap(*s, ev.rowMap); ok {
						m.appendResources(prevPhase, []ResourceSample{pt})
					}
				}
			} else if rec, ok := recordFromRawRow(ev.Row); ok && rec.Seq > m.lastMemSeq {
				m.lastMemSeq, m.streamedMemory = rec.Seq, true
				slowTicker()
				m.appendResources(prevPhase, m.agg.resources([]evidence.Record{rec}))
			}
		}
	}
	m.flushUpdates(force)
}

func (m *liveRunMonitor) tailRows(dir, name string, cursor *evidence.Cursor, lastSeq *int64) ([]evidence.Record, bool) {
	rows, c, e := evidence.Tail(filepath.Join(dir, name), *cursor)
	if os.IsNotExist(e) {
		rows, c, e = evidence.TailLog(dir, name, *cursor)
	}
	if e != nil && !os.IsNotExist(e) {
		m.tailErr = e
		m.cancel()
		return nil, false
	}
	*cursor = c
	filtered := rows[:0]
	for _, r := range rows {
		if r.Seq > *lastSeq {
			*lastSeq = r.Seq
			filtered = append(filtered, r)
		}
	}
	return filtered, true
}

func (m *liveRunMonitor) pollFallback(force bool) {
	m.ensureRunBound()
	if m.agg == nil {
		return
	}
	m.s.mu.Lock()
	p := str(m.t.Task.RunPath)
	m.s.mu.Unlock()
	if p == "" {
		return
	}
	if !m.streamedEvents {
		rows, ok := m.tailRows(p, "events.jsonl", &m.ec, &m.lastEventSeq)
		if !ok {
			return
		}
		if len(rows) > 0 {
			m.agg.events(rows)
			m.pending = true
		}
	}
	if !m.streamedMemory {
		rows, ok := m.tailRows(p, "memory.jsonl", &m.mc, &m.lastMemSeq)
		if !ok {
			return
		}
		if len(rows) > 0 {
			prevPhase := str(m.agg.Progress.Phase)
			m.appendResources(prevPhase, m.agg.resources(rows))
		}
	}
	m.flushUpdates(force)
}

func (s *Service) executeStandardRun(t *runEntry) {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	s.mu.Lock()
	t.cancel = cancel
	if t.Task.State == "cancelling" {
		cancel()
	}
	s.mu.Unlock()
	if t.local != nil {
		defer func() {
			if ctx.Err() == nil || t.local.reused != nil {
				return
			}
			cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer stop()
			if failure := s.stopEngineForHandoff(cleanup); failure != nil {
				s.mu.Lock()
				t.Task.Error = failure
				s.state(t)
				s.mu.Unlock()
			}
		}()
		if failure := s.prepareCandidateRun(ctx, t); failure != nil {
			s.cleanupManagedRunDirs(t)
			s.mu.Lock()
			t.Task.State, t.Task.Error, t.Task.FinishedAt = pickStr(ctx.Err() != nil || failure.Code == "cancelled", "cancelled", "failed"), failure, ptr(now())
			s.state(t)
			s.mu.Unlock()
			return
		}
	}
	inbox := newLiveEventInbox()
	before := map[string]bool{}
	if entries, err := os.ReadDir(t.root); err == nil {
		for _, entry := range entries {
			before[entry.Name()] = true
		}
	}
	mon := &liveRunMonitor{s: s, t: t, cancel: cancel, inbox: inbox, beforeNames: before, curInterval: fallbackDiscoveryInterval, ticker: time.NewTicker(fallbackDiscoveryInterval)}
	defer mon.close()
	exclusivity := s.startRunExclusivity(ctx, t)
	s.mu.Lock()
	t.commandActive = true
	s.mu.Unlock()
	done := make(chan runExecResult, 1)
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
		s.cleanupManagedRunDirs(t)
	}
	s.finalizeStandardRun(ctx, t, mon.agg, mon.tailErr, outcome)
}

// --- Run Directory Cleanup ---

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
	if err != nil || !sameFileOrPath(canonParent, catDir) {
		return "", false
	}
	directChild := filepath.Join(catDir, base)
	if !isNonSymlinkDir(directChild) || !sameFileOrPath(directChild, cleanTarget) {
		return "", false
	}
	return directChild, true
}

func sameCleanupPath(a, b string) bool {
	a, b = strings.TrimSpace(a), strings.TrimSpace(b)
	return a != "" && b != "" && sameFileOrPath(cleanOrCanonical(a), cleanOrCanonical(b))
}

func parentDirIfNonEmpty(p string) string {
	if trimmed := strings.TrimSpace(p); trimmed != "" {
		return filepath.Dir(trimmed)
	}
	return ""
}

func dirReferencedByOtherActiveRunLocked(runs []*runEntry, self *runEntry, targetDir string) bool {
	if targetDir == "" {
		return false
	}
	for _, r := range runs {
		if r == nil || r == self || terminal(r.Task.State) {
			continue
		}
		if (r.local != nil && (sameCleanupPath(parentDirIfNonEmpty(r.local.candidate), targetDir) || sameCleanupPath(r.local.boundDir, targetDir))) ||
			sameCleanupPath(parentDirIfNonEmpty(str(r.Task.CandidatePath)), targetDir) ||
			sameCleanupPath(parentDirIfNonEmpty(str(r.Task.ConfigPath)), targetDir) ||
			(r.Task.ContextSpeed != nil && sameCleanupPath(r.Task.ContextSpeed.Operations, targetDir)) {
			return true
		}
	}
	return false
}

func (s *Service) cleanupManagedRunDirs(t *runEntry) {
	if t == nil || t.local == nil {
		return
	}
	ws := workspaceRoot(s.userSettings())
	if ws == nil || strings.TrimSpace(*ws) == "" {
		return
	}
	s.mu.Lock()
	candDir := parentDirIfNonEmpty(cmp.Or(strings.TrimSpace(t.local.candidate), strings.TrimSpace(str(t.Task.CandidatePath))))
	boundDir := cmp.Or(parentDirIfNonEmpty(str(t.Task.ConfigPath)), strings.TrimSpace(t.local.boundDir))
	s.mu.Unlock()
	safeCand, okCand := safeWorkspaceDirectChildDir(*ws, "candidates", candDir)
	safeBound, okBound := safeWorkspaceDirectChildDir(*ws, "bound", boundDir)
	if !okCand && !okBound {
		return
	}
	s.mu.Lock()
	okCand = okCand && !dirReferencedByOtherActiveRunLocked(s.runs, t, safeCand)
	okBound = okBound && !dirReferencedByOtherActiveRunLocked(s.runs, t, safeBound)
	s.mu.Unlock()
	if okCand {
		_ = os.RemoveAll(safeCand)
	}
	if okBound {
		_ = os.RemoveAll(safeBound)
	}
}

func (s *Service) cleanupContextSpeedOps(t *runEntry) {
	if t == nil {
		return
	}
	ws := workspaceRoot(s.userSettings())
	if ws == nil || strings.TrimSpace(*ws) == "" {
		return
	}
	s.mu.Lock()
	var ops, taskID string
	if t.Task.ContextSpeed != nil {
		ops, taskID = strings.TrimSpace(t.Task.ContextSpeed.Operations), strings.TrimSpace(t.Task.TaskId)
	}
	s.mu.Unlock()
	if ops == "" || taskID == "" || strings.ContainsAny(taskID, `/\:.`) {
		return
	}
	safeOps, ok := safeWorkspaceDirectChildDir(*ws, "context-speed-operations", ops)
	if !ok || filepath.Base(safeOps) != taskID {
		return
	}
	s.mu.Lock()
	inUse := dirReferencedByOtherActiveRunLocked(s.runs, t, safeOps)
	s.mu.Unlock()
	if !inUse {
		_ = os.RemoveAll(safeOps)
	}
}

func (s *Service) cleanupQueuedRun(t *runEntry) {
	if t == nil {
		return
	}
	if t.Task.ContextSpeed != nil {
		s.cleanupContextSpeedOps(t)
		return
	}
	s.cleanupManagedRunDirs(t)
}

// --- Run Exclusivity Tracking & SQLite Persistence ---

type ExclusivityEvidence struct {
	DetectedAt  string               `json:"detected_at,omitempty"`
	Source      string               `json:"source,omitempty"`
	Port        int                  `json:"port,omitempty"`
	SelfPID     int                  `json:"self_pid,omitempty"`
	ExcludePIDs []int                `json:"exclude_pids,omitempty"`
	Clients     []string             `json:"clients,omitempty"`
	Connections []ExternalConnDetail `json:"connections,omitempty"`
}

type exclusivityStore struct {
	Runs    map[string]string              `json:"runs,omitempty"`
	Reports map[string]string              `json:"reports,omitempty"`
	Details map[string]ExclusivityEvidence `json:"details,omitempty"`
}

func validExclusivityStatus(status string) bool {
	return status == ExclusivityExclusive || status == ExclusivityExternal || status == ExclusivityUnknown
}

func mergeExclusivityStatus(current, next string) string {
	switch {
	case current == ExclusivityExternal || next == ExclusivityExternal:
		return ExclusivityExternal
	case current == "":
		return pickStr(validExclusivityStatus(next), next, ExclusivityUnknown)
	case current == ExclusivityExclusive && next == ExclusivityExclusive:
		return ExclusivityExclusive
	default:
		return ExclusivityUnknown
	}
}

func aggregateRunExclusivity(runs map[string]string, runIDs []string) string {
	if len(runIDs) == 0 {
		return ExclusivityUnknown
	}
	status := ""
	for _, id := range runIDs {
		st, ok := runs[strings.TrimSpace(id)]
		if !ok || !validExclusivityStatus(st) {
			st = ExclusivityUnknown
		}
		status = mergeExclusivityStatus(status, st)
	}
	return cmp.Or(status, ExclusivityUnknown)
}

func (s *Service) ReportExclusivity(reportRef string) string {
	ref := strings.TrimSpace(reportRef)
	if ref == "" {
		return ExclusivityUnknown
	}
	st := s.loadExclusivityStore()
	for _, status := range []string{st.Reports[ref], st.Reports[filepath.Base(ref)], st.Runs[ref]} {
		if validExclusivityStatus(status) {
			return status
		}
	}
	if meta, err := s.reportMeta(ref); err == nil && len(meta.runIDs) > 0 {
		ids := make([]string, 0, len(meta.runIDs))
		for _, id := range meta.runIDs {
			if id != "" {
				ids = append(ids, id)
			}
		}
		return aggregateRunExclusivity(st.Runs, ids)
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
		if status, ok := st.Reports[id]; ok && validExclusivityStatus(status) {
			out[id] = status
			continue
		}
		runIDs := rep.RunIds
		if len(runIDs) == 0 && len(rep.RunSummaries) > 0 {
			runIDs = make([]string, 0, len(rep.RunSummaries))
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

func (s *Service) recordRunExclusivityWithEvidence(runID, status string, evidence *ExclusivityEvidence) {
	id := strings.TrimSpace(runID)
	if id == "" || !validExclusivityStatus(status) {
		return
	}
	var detailsJSON string
	if status == ExclusivityExternal && evidence != nil {
		if raw, err := json.Marshal(clone(*evidence)); err == nil {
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
	id := strings.TrimSpace(reportID)
	var cleaned []string
	for _, r := range runIDs {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			cleaned = append(cleaned, trimmed)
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

func (s *Service) loadExclusivityStore() exclusivityStore {
	out := exclusivityStore{Runs: map[string]string{}, Reports: map[string]string{}, Details: map[string]ExclusivityEvidence{}}
	s.exclusivityMu.Lock()
	defer s.exclusivityMu.Unlock()
	_, _ = s.withWorkspaceDB("", false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		recs, err := wdb.ListExclusivity(ctx, store.Budget{MaxRows: 100000})
		if err != nil {
			return err
		}
		for _, r := range recs {
			if !validExclusivityStatus(r.Status) {
				continue
			}
			if r.Kind == "run" {
				out.Runs[r.TargetID] = r.Status
				if r.Status == ExclusivityExternal && r.DetailsJSON != "" {
					var ev ExclusivityEvidence
					if json.Unmarshal([]byte(r.DetailsJSON), &ev) == nil {
						out.Details[r.TargetID] = ev
					}
				}
			} else if r.Kind == "report" {
				out.Reports[r.TargetID] = r.Status
			}
		}
		return nil
	})
	return out
}

type runExclusivityTracker struct {
	service     *Service
	port        int
	excludePIDs []int
	mu          sync.Mutex
	status      string
	evidence    *ExclusivityEvidence
	lastProbe   time.Time
	probing     bool
	stopped     bool
	initDone    chan struct{}
	pollCtx     context.Context
	pollCancel  context.CancelFunc
	wg          sync.WaitGroup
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
	if t.probeEndpoint != "" {
		add(portFromEndpoint(t.probeEndpoint), t.probePID)
	} else if t.probePID > 0 {
		pids = append(pids, t.probePID)
	}
	if port <= 0 && t.local != nil && t.local.bound != nil {
		add(portFromEndpoint(t.local.bound.Endpoint), int(t.local.bound.Pid))
	}
	if port <= 0 && t.Task.ConfigPath != nil && *t.Task.ConfigPath != "" {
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
	if port <= 0 && t.Task.ResumeFrom != nil && *t.Task.ResumeFrom != "" {
		if raw, err := os.ReadFile(filepath.Join(*t.Task.ResumeFrom, "inputs.json")); err == nil {
			if ep := obj(payload(raw, "config")["endpoint"]); ep != nil {
				var pid int
				if p := integer(ep["server_pid"]); p != nil && *p > 0 {
					pid = int(*p)
				}
				add(portFromEndpoint(str(text(ep["url"]))), pid)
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
	if runtime.GOOS == "windows" || rootPID <= 0 {
		return nil
	}
	rows, err := proctree.TableFresh()
	if err != nil {
		return nil
	}
	children := map[int64][]int64{}
	for _, r := range rows {
		children[r.Parent] = append(children[r.Parent], r.PID)
	}
	var out []int
	queue, seen := []int64{int64(rootPID)}, map[int64]bool{int64(rootPID): true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, ch := range children[cur] {
			if !seen[ch] && ch > 0 {
				seen[ch] = true
				out, queue = append(out, int(ch)), append(queue, ch)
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
		ev.Source, ev.Port, ev.SelfPID = "initial", cmp.Or(ev.Port, port), cmp.Or(ev.SelfPID, os.Getpid())
		ev.DetectedAt = cmp.Or(ev.DetectedAt, time.Now().UTC().Format(time.RFC3339Nano))
		if len(ev.ExcludePIDs) == 0 {
			ev.ExcludePIDs = proctree.UniquePositivePIDs(append([]int{ev.SelfPID}, excludePIDs...))
			slices.Sort(ev.ExcludePIDs)
		}
		s.mu.Lock()
		t.Task.Exclusivity = ExclusivityExternal
		s.mu.Unlock()
		return &runExclusivityTracker{service: s, port: port, status: ExclusivityExternal, evidence: &ev}
	}
	pollCtx, pollCancel := context.WithCancel(cmp.Or[context.Context](ctx, context.Background()))
	tr := &runExclusivityTracker{service: s, port: port, excludePIDs: excludePIDs, pollCtx: pollCtx, pollCancel: pollCancel}
	if port <= 0 {
		pollCancel()
		tr.status = ExclusivityUnknown
		s.mu.Lock()
		t.Task.Exclusivity = ExclusivityUnknown
		s.mu.Unlock()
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
	tr.wg.Add(1)
	probeCtx := cmp.Or[context.Context](tr.pollCtx, ctx)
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
	if tr.status == "" {
		tr.status = res.Status
	} else {
		tr.status = mergeExclusivityStatus(tr.status, res.Status)
	}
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
	tr.service.mu.Lock()
	t.Task.Exclusivity = status
	tr.service.mu.Unlock()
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
	if !validExclusivityStatus(status) {
		status = ExclusivityUnknown
	}
	tr.service.mu.Lock()
	t.Task.Exclusivity = status
	runID := str(t.Task.RunId)
	var batchRunIDs []string
	if t.Task.ContextSpeed != nil && t.Task.ContextSpeed.Batch != nil {
		for _, r := range t.Task.ContextSpeed.Batch.Runs {
			if r.RunID != "" {
				batchRunIDs = append(batchRunIDs, r.RunID)
			}
		}
	}
	tr.service.mu.Unlock()
	if len(batchRunIDs) > 0 || runID != "" {
		for _, id := range append(batchRunIDs, runID) {
			if id != "" {
				tr.service.recordRunExclusivityWithEvidence(id, status, ev)
			}
		}
	}
}

// --- Run Params Parsing, Tiers & Composition ---

const (
	RunParamsTierBalanced   = "balanced"
	RunParamsTierMemory     = "memory"
	RunParamsTierThroughput = "throughput"
	RunParamsTierCustom     = "custom"
)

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
	ExtraArgs           []string `json:"extra_args,omitempty"`
}

type RunParamField string

const (
	RunParamGPULayers           RunParamField = "gpu_layers"
	RunParamThreads             RunParamField = "threads"
	RunParamFlashAttn           RunParamField = "flash_attn"
	RunParamKVCacheType         RunParamField = "kv_cache_type"
	RunParamParallelSlots       RunParamField = "parallel_slots"
	RunParamBatchSize           RunParamField = "batch_size"
	RunParamUBatchSize          RunParamField = "ubatch_size"
	RunParamSpecDraftMax        RunParamField = "spec_draft_n_max"
	RunParamGPUMemoryUtil       RunParamField = "gpu_memory_utilization"
	RunParamTensorParallel      RunParamField = "tensor_parallel_size"
	RunParamKVCacheDtype        RunParamField = "kv_cache_dtype"
	RunParamMaxNumSeqs          RunParamField = "max_num_seqs"
	RunParamMaxTokens           RunParamField = "max_tokens"
	RunParamMLXKVBits           RunParamField = "mlx_kv_bits"
	RunParamMLXKVGroupSize      RunParamField = "mlx_kv_group_size"
	RunParamMLXQuantizedKVStart RunParamField = "mlx_quantized_kv_start"
	RunParamMLXPrefillStepSize  RunParamField = "mlx_prefill_step_size"
	RunParamMLXMaxKVSize        RunParamField = "mlx_max_kv_size"
	RunParamOMLXMaxConc         RunParamField = "omlx_max_concurrent_requests"
	RunParamOMLXMemGuard        RunParamField = "omlx_memory_guard"
	RunParamOMLXHotCache        RunParamField = "omlx_hot_cache_max_size"
	RunParamOMLXSSDCache        RunParamField = "omlx_paged_ssd_cache_max_size"
	RunParamOMLXNoCache         RunParamField = "omlx_no_cache"
)

type runParamSpec struct {
	key      string
	names    []string
	boolean  bool
	flagOnly bool
	field    func(*RunParams) *string
}

var (
	flashAttnSpec    = runParamSpec{"-fa", []string{"-fa", "--flash-attn"}, true, false, func(p *RunParams) *string { return &p.FlashAttn }}
	parallelSpec     = runParamSpec{"-np", []string{"-np", "--parallel"}, false, false, func(p *RunParams) *string { return &p.ParallelSlots }}
	batchSizeSpec    = runParamSpec{"-b", []string{"-b", "--batch-size"}, false, false, func(p *RunParams) *string { return &p.BatchSize }}
	ubatchSizeSpec   = runParamSpec{"-ub", []string{"-ub", "--ubatch-size"}, false, false, func(p *RunParams) *string { return &p.UBatchSize }}
	specDraftMaxSpec = runParamSpec{"--spec-draft-n-max", []string{"--spec-draft-n-max", "--draft-max", "--draft-n", "--draft"}, false, false, func(p *RunParams) *string { return &p.SpecDraftMax }}
	cacheKSpec       = runParamSpec{"-ctk", []string{"-ctk", "--cache-type-k"}, false, false, nil}
	cacheVSpec       = runParamSpec{"-ctv", []string{"-ctv", "--cache-type-v"}, false, false, nil}
	gpuLayerSpec     = runParamSpec{"-ngl", []string{"--n-gpu-layers", "-ngl", "--gpu-layers"}, false, false, nil}
	threadSpec       = runParamSpec{"-t", []string{"--threads", "-t"}, false, false, nil}
	vllmSpecs        = []runParamSpec{
		{"--gpu-memory-utilization", []string{"--gpu-memory-utilization", "--device-memory-utilization"}, false, false, func(p *RunParams) *string { return &p.GPUMemoryUtil }},
		{"--tensor-parallel-size", []string{"--tensor-parallel-size", "-tp"}, false, false, func(p *RunParams) *string { return &p.TensorParallel }},
		{"--kv-cache-dtype", []string{"--kv-cache-dtype"}, false, false, func(p *RunParams) *string { return &p.KVCacheDtype }},
		{"--max-num-seqs", []string{"--max-num-seqs"}, false, false, func(p *RunParams) *string { return &p.MaxNumSeqs }},
	}
	mlxMaxTokensSpec        = runParamSpec{"--max-tokens", []string{"--max-tokens"}, false, false, func(p *RunParams) *string { return &p.MaxTokens }}
	mlxKVBitsSpec           = runParamSpec{"--kv-bits", []string{"--kv-bits"}, false, false, func(p *RunParams) *string { return &p.MLXKVBits }}
	mlxKVGroupSizeSpec      = runParamSpec{"--kv-group-size", []string{"--kv-group-size"}, false, false, func(p *RunParams) *string { return &p.MLXKVGroupSize }}
	mlxQuantizedKVStartSpec = runParamSpec{"--quantized-kv-start", []string{"--quantized-kv-start"}, false, false, func(p *RunParams) *string { return &p.MLXQuantizedKVStart }}
	mlxMaxKVSizeSpec        = runParamSpec{"--max-kv-size", []string{"--max-kv-size"}, false, false, func(p *RunParams) *string { return &p.MLXMaxKVSize }}
	mlxSpecs                = []runParamSpec{
		mlxMaxTokensSpec, mlxKVBitsSpec, mlxKVGroupSizeSpec, mlxQuantizedKVStartSpec,
		{"--prefill-step-size", []string{"--prefill-step-size"}, false, false, func(p *RunParams) *string { return &p.MLXPrefillStepSize }},
		mlxMaxKVSizeSpec,
	}
	omlxSpecs = []runParamSpec{
		{"--max-concurrent-requests", []string{"--max-concurrent-requests"}, false, false, func(p *RunParams) *string { return &p.OMLXMaxConc }},
		{"--memory-guard", []string{"--memory-guard"}, false, false, func(p *RunParams) *string { return &p.OMLXMemGuard }},
		{"--hot-cache-max-size", []string{"--hot-cache-max-size"}, false, false, func(p *RunParams) *string { return &p.OMLXHotCache }},
		{"--paged-ssd-cache-max-size", []string{"--paged-ssd-cache-max-size"}, false, false, func(p *RunParams) *string { return &p.OMLXSSDCache }},
		{"--no-cache", []string{"--no-cache"}, false, true, func(p *RunParams) *string { return &p.OMLXNoCache }},
	}
	drawerRunParamValues = map[string][]string{
		"-np": {"2", "4"}, "--gpu-memory-utilization": {"0.85", "0.90", "0.95"}, "--tensor-parallel-size": {"2", "4"},
		"--kv-cache-dtype": {"fp8"}, "--max-num-seqs": {"16", "64", "256"}, "--max-tokens": {"4096", "8192", "16384"},
		"-ctk": {"f16", "q8_0", "q4_0"}, "-fa": {"on"}, "--max-concurrent-requests": {"1", "4", "8", "16"},
		"--memory-guard": {"safe", "balanced", "aggressive"}, "--hot-cache-max-size": {"2GB", "4GB", "8GB", "16GB"},
		"--paged-ssd-cache-max-size": {"0", "10GB", "20GB", "50GB"}, "--no-cache": {"on"},
	}
	llamaRunParamFieldSpecs = map[RunParamField][]runParamSpec{
		RunParamGPULayers: {gpuLayerSpec}, RunParamThreads: {threadSpec}, RunParamFlashAttn: {flashAttnSpec},
		RunParamKVCacheType: {cacheKSpec, cacheVSpec}, RunParamParallelSlots: {parallelSpec},
		RunParamBatchSize: {batchSizeSpec}, RunParamUBatchSize: {ubatchSizeSpec}, RunParamSpecDraftMax: {specDraftMaxSpec},
	}
)

func isLlamaFamily(family string) bool { return family == "" || family == "llama-cpp" }

func runParamSpecsForFamily(family string) []runParamSpec {
	switch {
	case isLlamaFamily(family):
		return []runParamSpec{flashAttnSpec, cacheKSpec, cacheVSpec, parallelSpec, batchSizeSpec, ubatchSizeSpec, specDraftMaxSpec, gpuLayerSpec, threadSpec}
	case family == "vllm":
		return vllmSpecs
	case family == "mlx-lm":
		return mlxSpecs
	case family == "omlx":
		return omlxSpecs
	}
	return nil
}

func runParamFieldSpecs(family string, field RunParamField) []runParamSpec {
	if isLlamaFamily(family) {
		return llamaRunParamFieldSpecs[field]
	}
	specs := runParamSpecsForFamily(family)
	key := "--" + strings.ReplaceAll(strings.TrimPrefix(strings.TrimPrefix(string(field), "mlx_"), "omlx_"), "_", "-")
	if i := slices.IndexFunc(specs, func(s runParamSpec) bool { return s.key == key }); i >= 0 {
		return []runParamSpec{specs[i]}
	}
	return nil
}

type runParamSpan struct {
	start, end  int
	val         string
	valid, bare bool
}

func canonicalParamFlag(flagName string) string {
	return pickStr(strings.HasPrefix(flagName, "--"), strings.ReplaceAll(flagName, "_", "-"), flagName)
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
		switch {
		case spec.flagOnly:
			out[spec.key] = append(out[spec.key], runParamSpan{i, i, pickStr(hasEq, val, "on"), !hasEq, !hasEq})
		case hasEq:
			out[spec.key] = append(out[spec.key], runParamSpan{i, i, val, true, false})
		case i+1 < len(extra) && isExtraValueToken(extra[i+1]):
			out[spec.key] = append(out[spec.key], runParamSpan{i, i + 1, extra[i+1], true, false})
			i++
		case spec.boolean:
			out[spec.key] = append(out[spec.key], runParamSpan{i, i, "on", true, true})
		default:
			out[spec.key] = append(out[spec.key], runParamSpan{i, i, "", false, false})
		}
	}
	return out
}

func effectiveRunParamValue(spans []runParamSpan) (string, bool) {
	if len(spans) == 0 {
		return "", false
	}
	for _, sp := range spans {
		if !sp.valid || sp.bare != spans[0].bare {
			return "", false
		}
	}
	last := spans[len(spans)-1].val
	return last, last != ""
}

func ParseRunParams(family string, req StandaloneStartRequest) RunParams {
	return parseRunParams(family, req, false, func(string, string) bool { return true })
}

func ParseDrawerRunParams(family string, req StandaloneStartRequest) RunParams {
	return parseRunParams(family, req, true, func(flag, value string) bool { return slices.Contains(drawerRunParamValues[flag], value) })
}

func parseRunParams(family string, req StandaloneStartRequest, perOccurrence bool, allow func(flag, value string) bool) RunParams {
	p := RunParams{ContextSize: req.ContextSize, GPULayers: cloneValPtr(req.GPULayers), Threads: cloneValPtr(req.Threads)}
	extra, consumed := req.ExtraArgs, make([]bool, len(req.ExtraArgs))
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
		ks, vs := spans[cacheKSpec.key], spans[cacheVSpec.key]
		k, kok := effectiveRunParamValue(ks)
		v, vok := effectiveRunParamValue(vs)
		if (!perOccurrence || (len(ks) == 1 && len(vs) == 1)) && kok && vok && k == v && allow(cacheKSpec.key, k) {
			p.KVCacheType = k
			mark(ks...)
			mark(vs...)
		}
		for _, pair := range []struct {
			sp   runParamSpec
			minV int
			dst  **int
		}{{gpuLayerSpec, -1, &p.GPULayers}, {threadSpec, 1, &p.Threads}} {
			if val, ok := effectiveRunParamValue(spans[pair.sp.key]); ok && allow(pair.sp.key, val) {
				if n, err := strconv.Atoi(val); err == nil && n >= pair.minV {
					*pair.dst = &n
					mark(spans[pair.sp.key]...)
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

func dropSpecFlags(args []string, specs []runParamSpec) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		tok := strings.TrimSpace(args[i])
		rawFlag, _, _ := strings.Cut(tok, "=")
		norm := canonicalParamFlag(rawFlag)
		idx := slices.IndexFunc(specs, func(sp runParamSpec) bool { return slices.Contains(sp.names, norm) })
		if idx < 0 {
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
		specs = []runParamSpec{flashAttnSpec, cacheKSpec, cacheVSpec, parallelSpec}
	case family == "vllm":
		for _, spec := range vllmSpecs {
			if spec.key != "--tensor-parallel-size" || tier == RunParamsTierBalanced {
				specs = append(specs, spec)
			}
		}
	case family == "mlx-lm":
		specs = []runParamSpec{mlxMaxTokensSpec}
	case family == "omlx":
		specs = omlxSpecs
	}
	return dropSpecFlags(args, specs)
}

func (p RunParams) DropShadowedFlags(family string, changed ...RunParamField) RunParams {
	var specs []runParamSpec
	for _, field := range changed {
		specs = append(specs, runParamFieldSpecs(family, field)...)
	}
	p.ExtraArgs = dropSpecFlags(p.ExtraArgs, specs)
	return p
}

func (p RunParams) ComposeExtraArgs(family string) []string {
	var out []string
	for _, spec := range runParamSpecsForFamily(family) {
		if spec.key == cacheKSpec.key && p.KVCacheType != "" {
			out = append(out, "-ctk", p.KVCacheType, "-ctv", p.KVCacheType)
		}
		if spec.field == nil {
			continue
		}
		if v := *spec.field(&p); v != "" && !(spec.key == mlxKVBitsSpec.key && v == "off") {
			if spec.flagOnly {
				if v == "on" {
					out = append(out, spec.names[0])
				}
			} else {
				out = append(out, spec.names[0], v)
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
	out := RunParams{ContextSize: p.ContextSize, GPULayers: p.GPULayers, Threads: p.Threads, ExtraArgs: StripTierManagedArgs(family, tier, p.ExtraArgs)}
	if family == "vllm" && (tier == RunParamsTierMemory || tier == RunParamsTierThroughput) {
		out.TensorParallel = p.TensorParallel
	}
	switch tier {
	case RunParamsTierMemory:
		switch {
		case isLlamaFamily(family):
			out.FlashAttn, out.KVCacheType = "on", "q8_0"
		case family == "vllm":
			out.GPUMemoryUtil, out.KVCacheDtype, out.MaxNumSeqs = "0.85", "fp8", "16"
		case family == "mlx-lm":
			out.MaxTokens = "4096"
		case family == "omlx":
			out.OMLXMemGuard, out.OMLXHotCache, out.OMLXMaxConc = "safe", "2GB", "1"
		}
	case RunParamsTierThroughput:
		switch {
		case isLlamaFamily(family):
			out.FlashAttn, out.KVCacheType, out.ParallelSlots = "on", "q8_0", "4"
		case family == "vllm":
			out.GPUMemoryUtil, out.KVCacheDtype, out.MaxNumSeqs = "0.95", "fp8", "256"
		case family == "mlx-lm":
			out.MaxTokens = "8192"
		case family == "omlx":
			out.OMLXMemGuard, out.OMLXHotCache, out.OMLXMaxConc = "balanced", "8GB", "8"
		}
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
	tuning := func(r RunParams) [21]string {
		if isLlamaFamily(family) && r.KVCacheType == "f16" {
			r.KVCacheType = ""
		}
		return [21]string{
			r.FlashAttn, r.KVCacheType, r.ParallelSlots, r.BatchSize, r.UBatchSize, r.SpecDraftMax,
			r.GPUMemoryUtil, r.TensorParallel, r.KVCacheDtype, r.MaxNumSeqs,
			r.MaxTokens, r.MLXKVBits, r.MLXKVGroupSize, r.MLXQuantizedKVStart, r.MLXPrefillStepSize, r.MLXMaxKVSize,
			r.OMLXMaxConc, r.OMLXMemGuard, r.OMLXHotCache, r.OMLXSSDCache, r.OMLXNoCache,
		}
	}
	got := tuning(p)
	for _, tier := range []string{RunParamsTierBalanced, RunParamsTierMemory, RunParamsTierThroughput} {
		if tuning(RunParams{}.WithTier(family, tier)) == got {
			return tier
		}
	}
	return RunParamsTierCustom
}

// --- Local Candidates & Candidate Runs ---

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
	flag, p, opposite := "--engine", eng, "--runtime-receipt"
	if platform == "windows" {
		flag, p, opposite = "--runtime-receipt", rcpt, "--engine"
	}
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
	if err != nil {
		return "", Err("invalid_request")
	}
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		p = filepath.Join(p, "candidate.toml")
	}
	if p, err = Resolve(*ws, p); err != nil {
		return "", Err("invalid_request")
	}
	if st, err := os.Stat(p); err != nil || !st.Mode().IsRegular() {
		return "", Err("not_found")
	}
	return p, nil
}

func (s *Service) DescribeCandidate(ctx context.Context, candidate string) (inferyard.CandidateDescription, *ApiError) {
	var result inferyard.CandidateDescription
	p, failure := s.candidateFile(candidate)
	if failure != nil {
		return result, failure
	}
	ctx = normalizeProgressCtx(cmp.Or[context.Context](ctx, s.ctx))
	if ctx.Err() != nil {
		return result, Err("cancelled")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	rawDesc, err := iyconfig.DescribeCandidate(ctx, p, iyconfig.DescribeOptions{})
	if isContextCancelled(ctx, err) {
		return result, Err("cancelled")
	}
	if err != nil {
		c := classifyExecError(context.Background(), err)
		if c.cancelled {
			return result, Err("cancelled")
		}
		var ce *evidence.ContractError
		if errors.As(err, &ce) {
			return result, &ApiError{Code: "cli_blocked", Limitations: []string{"invalid_input"}, Details: map[string]any{"field": sanitizeErrorDetail(ce.Field), "reason": sanitizeErrorDetail(ce.Reason), "detail": sanitizeErrorDetail(ce.Error())}}
		}
		if len(c.limitations) == 0 {
			return result, apiErrorWithDetail("cli_error", err.Error())
		}
		e := Err(pickStr(c.exitCode == inferyard.ExitBlocked, "cli_blocked", "cli_error"))
		if c.limitations[0] != "" {
			e.Limitations = c.limitations
		}
		return result, e
	}
	parsed, parseErr := iyconfig.CandidateDescriptionFromMap(rawDesc)
	if parseErr != nil {
		return result, Err("candidate_description_invalid")
	}
	return parsed, nil
}

func (s *Service) resolveEngineFamilyFast(selected *registryEntry) string {
	if selected.installation == "" {
		return "llama-cpp"
	}
	key := installationKey(selected.installation)
	s.checkMu.Lock()
	if cached, ok := s.checks[selected.path]; ok && cached.verified && cached.key == key && cached.result.Family != "" {
		fam := cached.result.Family
		s.checkMu.Unlock()
		return fam
	}
	s.checkMu.Unlock()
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
	if err != nil || p < 1 || p > 65535 {
		return "", 0, false
	}
	return u.Hostname(), p, true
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
	if ctx != nil && ctx.Err() != nil {
		return nil, Err("cancelled")
	}
	u := s.userSettings()
	ws, results := workspaceRoot(u), s.resultsRoot(u)
	if ws == nil || results == nil || len(req.Bundles) < 1 {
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
		s.checkMu.Lock()
		if cached, ok := s.checks[selected.path]; ok && cached.verified && cached.key == instKey {
			if cached.result.State == EngineCheckIneligible {
				reason := cached.result.Reason
				s.checkMu.Unlock()
				return nil, &ApiError{Code: "local_engine_installation_rejected", Limitations: []string{reason}}
			}
			expectedDeclSHA = str(cached.result.DeclarationSHA256)
		}
		s.checkMu.Unlock()
	}
	var port int
	if req.ServicePID > 0 {
		host, parsedPort, ok := parseHTTPBareEndpoint(req.Endpoint)
		if !ok {
			return nil, Err("invalid_request")
		}
		if host != "127.0.0.1" {
			return nil, Err("engine_host_not_loopback")
		}
		port = parsedPort
	} else if req.ServicePID < 0 {
		return nil, Err("invalid_request")
	} else if allocated, err := ChooseFreeLoopbackPort(DefaultBenchmarkPort); err != nil || allocated <= 0 {
		return nil, Err("internal_error")
	} else {
		port = allocated
	}
	syncWorkspaceBundles(*ws)
	type target struct{ bundle, bundlePath, outputDir string }
	seen, targets := map[string]bool{}, make([]target, 0, len(req.Bundles))
	for _, bundle := range req.Bundles {
		if ctx != nil && ctx.Err() != nil {
			return nil, Err("cancelled")
		}
		bp, err := Resolve(*ws, filepath.Join("bundles", bundle+".json"))
		if bundle == "" || strings.ContainsAny(bundle, `/\`) || bundle == "." || bundle == ".." || seen[bundle] || err != nil {
			return nil, Err("invalid_request")
		}
		if info, err := os.Stat(bp); err != nil || info.IsDir() {
			return nil, Err("invalid_request")
		}
		out, failure := NextOutput(*ws, "candidates", bundle)
		if failure != nil {
			return nil, failure
		}
		seen[bundle], targets = true, append(targets, target{bundle, bp, out})
	}
	opts := preparation.CreateCandidateOptions{
		Model: model, Results: *results, Port: &port, ReasoningMode: normalizedMode,
		Bundles: make([]string, len(targets)), Outs: make([]string, len(targets)),
	}
	switch {
	case selected.installation != "":
		opts.Installation = selected.installation
	case runtime.GOOS == "windows":
		if selected.receipt == "" {
			return nil, Err("runtime_receipt_missing")
		}
		opts.RuntimeReceipt = selected.receipt
	default:
		opts.Engine = selected.path
	}
	for i, t := range targets {
		opts.Bundles[i], opts.Outs[i] = t.bundlePath, t.outputDir
	}
	if req.ServicePID > 0 {
		pid := int(req.ServicePID)
		opts.ServicePID = &pid
	}
	cliKey, generation := s.captureCheckGeneration()
	details, err := runTrackedExec(s, ctx, func(callCtx context.Context) (map[string]any, error) { return createLocalCandidates(callCtx, opts) })
	if isPreparationCancelled(ctx, err) {
		return nil, Err("cancelled")
	}
	if err != nil {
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
	if items := extractMapSlice(details["candidates"]); len(items) == len(targets) {
		for i, it := range items {
			rawDesc, ok := it["description"].(map[string]any)
			desc, dErr := iyconfig.CandidateDescriptionFromMap(rawDesc)
			if !ok || dErr != nil {
				clear(inline)
				break
			}
			inline[filepath.Join(targets[i].outputDir, "candidate.toml")] = desc
		}
	}

	family := s.resolveEngineFamilyFast(&selected)
	candidates := make([]CandidateRun, 0, len(targets))
	for _, t := range targets {
		cand := filepath.Join(t.outputDir, "candidate.toml")
		desc, ok := inline[cand]
		if !ok {
			var failure *ApiError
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
		declSHA := desc.Assets.Installation.DeclarationSHA256
		expectedDeclSHA = declSHA
		if selected.installation != "" {
			s.cacheInstallationCheck(cliKey, generation, selected.path, instKey, inferyard.EngineCheck{
				Eligible: true, Family: &desc.Family, DeclarationSHA256: &declSHA, VerificationScope: "installation_runtime_closure_only",
			})
		}
		descCopy := desc
		candidates = append(candidates, CandidateRun{CandidatePath: cand, Bundle: t.bundle, Family: desc.Family, Description: &descCopy})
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
	var initEv *ExclusivityEvidence
	if excl == ExclusivityExternal {
		initEv = clone(req.InitialExclusivityEvidence)
	}
	group, seen := uuid(), map[string]bool{}
	var batchFamily, batchModel string
	entries := make([]*runEntry, 0, len(req.Candidates))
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
		var size, modTime int64
		var fp bool
		if st, err := os.Stat(p); err == nil {
			size, modTime, fp = st.Size(), st.ModTime().UnixNano(), true
		}
		local := &candidateRunState{candidate: p, family: desc.Family, group: group, description: desc, size: size, modTime: modTime, fingerprinted: fp}
		if req.ExistingService != nil {
			host, _, ok := parseHTTPBareEndpoint(req.ExistingService.Endpoint)
			if req.ExistingService.Pid <= 0 || req.ExistingService.Endpoint != desc.Endpoint.URL || strings.ContainsRune(req.ExistingService.Endpoint, 0) || !ok || (host != "localhost" && !net.ParseIP(host).IsLoopback()) {
				return nil, Err("invalid_request")
			}
			svcCopy := *req.ExistingService
			local.reused = &svcCopy
		}
		backend := BackendFromConfigTOML(p)
		if backend == "" {
			var execPath string
			if len(desc.Launch.Argv) > 0 {
				execPath = desc.Launch.Argv[0]
			}
			backend = DetectEngineBackend(EngineBackendQuery{Family: desc.Family, EnginePath: execPath, Name: desc.Adapter, CheckLocalFS: true})
		}
		var modelName, engineName string
		if req.ExistingService != nil {
			modelName, engineName = req.ExistingService.ModelName, req.ExistingService.EngineName
		}
		if modelName == "" && desc.Assets.Model.Path != "" {
			modelName = filepath.Base(desc.Assets.Model.Path)
		}
		entries = append(entries, &runEntry{
			Task: RunTask{
				TaskId: uuid(), Kind: "run", State: "starting", Queued: true, Bundle: &bundle, CreatedAt: now(),
				CandidatePath: &p, ModelName: modelName, EngineName: cmp.Or(engineName, desc.Adapter), EngineFamily: desc.Family,
				Backend: backend, ReasoningMode: desc.Generation.ReasoningMode, SweepID: req.SweepID, AutoReport: req.AutoReport,
			},
			root: root, Resources: []ResourceSample{}, local: local,
			initialExclusivity: excl, initialEvidence: clone(initEv),
		})
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if failure := s.admitRunForLocked(req.SweepID); failure != nil {
		return nil, failure
	}
	if s.runsActiveLocked() {
		return nil, Err("run_active")
	}
	return s.enqueueRunsLocked(entries), nil
}

func (s *Service) candidateStage(t *runEntry, stage string) {
	s.mu.Lock()
	t.Task.PreparationStage = stage
	s.state(t)
	s.mu.Unlock()
}

func (s *Service) reusableGroupEngine(t *runEntry, desc inferyard.CandidateDescription) (EngineState, bool) {
	s.mu.Lock()
	primary := s.primaryEngineLocked()
	if s.closing || s.orphan != nil || primary == nil || primary.state.State != "running" {
		s.mu.Unlock()
		return EngineState{}, false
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
		s.mu.Unlock()
		return EngineState{}, false
	}
	state, bound, prevDesc := clone(primary.state), matched.local.bound, matched.local.description
	s.mu.Unlock()
	if state.Pid <= 0 || state.Pid != bound.Pid || state.StartTicks <= 0 || state.StartTicks != bound.StartTicks ||
		state.Endpoint != desc.Endpoint.URL || prevDesc.Family != desc.Family ||
		prevDesc.Assets.Model.Path != desc.Assets.Model.Path || prevDesc.Conditions.ContextSize != desc.Conditions.ContextSize {
		return EngineState{}, false
	}
	if ticks, err := s.processTicks(state.Pid); err != nil || ticks != state.StartTicks {
		return EngineState{}, false
	}
	return state, true
}

func (s *Service) prepareCandidateRun(ctx context.Context, t *runEntry) (failure *ApiError) {
	ownedStarted := false
	defer func() {
		if failure != nil && ownedStarted {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			if cf := s.stopEngineForHandoff(cleanup); cf != nil {
				cloned := clone(*failure)
				if cloned.Details == nil {
					cloned.Details = map[string]any{}
				}
				cloned.Details["cleanup_warning"] = cf.Code
				failure = &cloned
			}
		}
	}()
	if ctx.Err() != nil {
		return Err("cancelled")
	}
	s.mu.Lock()
	for _, prev := range s.runs {
		if prev == t {
			break
		}
		if prev.local != nil && prev.local.group == t.local.group &&
			(prev.Task.State != "done" || prev.Task.Exit == nil || prev.Task.Exit.ExitCode != 0 || str(prev.Task.Exit.Completeness) != "complete") {
			s.mu.Unlock()
			return Err("previous_scope_incomplete")
		}
	}
	s.mu.Unlock()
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
		s.candidateStage(t, "switching_service")
		if failure = s.stopEngineForHandoff(ctx); failure != nil {
			return failure
		}
		if ctx.Err() != nil {
			return Err("cancelled")
		}
		s.candidateStage(t, "starting_engine")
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
	s.candidateStage(t, "binding")
	ws := workspaceRoot(s.userSettings())
	if ws == nil {
		return Conflict("settings_incomplete")
	}
	output, failure := NextOutput(*ws, "bound", str(t.Task.Bundle))
	if failure != nil {
		return failure
	}
	s.mu.Lock()
	t.local.boundDir = output
	s.mu.Unlock()
	opts, failure := buildBindServiceOptions(t.local.candidate, output, state.Pid, state.Endpoint)
	if failure != nil {
		return failure
	}
	if _, err := runTrackedExec(s, ctx, func(callCtx context.Context) (map[string]any, error) { return bindService(callCtx, opts) }); err != nil {
		return preparationErrorToAPI(ctx, err)
	}
	if ctx.Err() != nil {
		return Err("cancelled")
	}
	config := filepath.Join(output, "config.toml")
	ticks, identityErr := s.processTicks(state.Pid)
	if identityErr != nil || ticks != state.StartTicks {
		return Err("candidate_binding_invalid")
	}
	if _, root, bundle, err := readConfig(config); err != nil || bundle != str(t.Task.Bundle) || root != t.root {
		return Err("candidate_binding_invalid")
	}
	s.mu.Lock()
	t.local.bound, t.Task.ConfigPath, t.Task.PreparationStage = &state, &config, ""
	s.state(t)
	s.mu.Unlock()
	return nil
}

func (s *Service) awaitSingleEngineReady(ctx context.Context, state EngineState, waitStopping bool) (EngineState, *ApiError) {
	waiting := func(st string) bool { return st == "starting" || (waitStopping && st == "stopping") }
	if waiting(state.State) {
		wake, unsub := s.subscribeBusWake()
		defer unsub()
		for waiting(state.State) {
			timer := time.NewTimer(100 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return state, Err("cancelled")
			case <-wake:
				timer.Stop()
			case <-timer.C:
			}
			state = s.Engine()
		}
	}
	if state.State != "running" {
		return state, cmp.Or(state.Error, Err("engine_start_failed"))
	}
	return state, nil
}

// --- Workspace Progress & Scoring ---

func normalizeProgressCtx(ctx context.Context) context.Context {
	return cmp.Or[context.Context](ctx, context.Background())
}

func (s *Service) Progress(ctx context.Context) (ProgressResponse, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return ProgressResponse{}, Err("cancelled")
	}
	u := s.userSettings()
	w := workspaceRoot(u)
	if w == nil {
		return ProgressResponse{}, Conflict("settings_incomplete")
	}
	syncWorkspaceBundles(*w)
	opts := iyprogress.InspectOptions{Workspace: *w}
	if res := s.resultsRoot(u); res != nil && !sameDirPath(*res, filepath.Join(*w, "results")) {
		opts.Results = *res
	}
	if rp := s.reportsRoot(u); rp != nil && !sameDirPath(*rp, filepath.Join(*w, "reports")) {
		opts.Reports = *rp
	}
	if wdb := s.workspaceDBForRead(); wdb != nil {
		opts.WorkspaceDB = wdb
	}
	value, err := inspectWorkspace(ctx, opts)
	if isContextCancelled(ctx, err) || store.IsClosedError(err) || !sameDirPath(s.currentWorkspaceRoot(), *w) {
		return ProgressResponse{}, Err("cancelled")
	}
	if err != nil {
		return ProgressResponse{Status: inferyard.MapExitCode(inferyard.ExitBlocked), ExitCode: inferyard.ExitBlocked},
			&ApiError{Code: "workspace_artifact_unreadable", Limitations: []string{"workspace_artifact_unreadable"}}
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
		if c.State != "completed" && c.State != "failed" {
			continue
		}
		if cat, known := categories[c.CaseId]; known {
			if cat == "performance" || cat == "svg" {
				continue
			}
		} else if str(c.QualityState) == "not_applicable" {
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
	var env struct {
		Documents map[string]struct {
			Payload struct {
				Cases []struct {
					CaseID   string `json:"case_id"`
					Category string `json:"category"`
				} `json:"cases"`
			} `json:"payload"`
		} `json:"documents"`
	}
	if json.Unmarshal(inputs, &env) == nil {
		for _, c := range env.Documents["bundle"].Payload.Cases {
			if c.CaseID != "" {
				categories[c.CaseID] = c.Category
			}
		}
	}
	return categories
}

func runComplete(progress RunProgress, r evidence.Run, run object, stop *string) bool {
	if str(stop) != "plan_finished" || str(text(run["kind"])) != "run" || run["diagnostic"] == true ||
		str(text(run["relation"])) == "resume" || r.State != evidence.Sealed || progress.Total == nil || progress.Done != *progress.Total {
		return false
	}
	for _, c := range progress.Cases {
		if c.State != "failed" && (c.State != "completed" || (str(c.QualityState) != "pass" && str(c.QualityState) != "fail" && str(c.QualityState) != "not_applicable")) {
			return false
		}
	}
	return true
}

// --- In-Process Bridges & Runtime Execution ---

// In-process bridges to internal/{engines,preparation,provisioning,runtime} plus minimal test hooks.

var (
	detectLocalEngines      = engines.Detect
	initEngineInstallation  = engines.InitInstallation
	prepareServePlan        = preparation.PrepareServePlanTyped
	createCandidate         = preparation.CreateCandidate
	createLocalCandidates   = preparation.CreateLocalCandidates
	bindService             = preparation.BindService
	initWorkspace           = provisioning.InitWorkspace
	resolveModelURL         = provisioning.ResolveModelURLTyped
	acquireModel            = provisioning.AcquireModel
	acquireEngine           = provisioning.AcquireEngine
	prepareEngine           = provisioning.PrepareEngine
	prepareStrata           = provisioning.PrepareStrata
	preparePolystrata       = provisioning.PreparePolystrata
	preparePolystrataMocked = false
	acquirePolystrataModel  = provisioning.AcquirePolystrataModel

	runtimeHooksMu        sync.RWMutex
	executeSingleRunFn    = iyruntime.ExecuteSingleRun
	executeBatchRunFn     = iyruntime.ExecuteBatchRun
	writeContextSpeedPlan = iyconfig.WriteContextSpeedPlan
)

func swapHook[T any](slot *T, next T) func() {
	prev := *slot
	*slot = next
	return func() { *slot = prev }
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

func readLockedHook[T any](slot *T) T {
	runtimeHooksMu.RLock()
	defer runtimeHooksMu.RUnlock()
	return *slot
}

func swapLockedHook[T any](slot *T, next, def T, isNil bool) func() {
	runtimeHooksMu.Lock()
	prev := *slot
	if isNil {
		next = def
	}
	*slot = next
	runtimeHooksMu.Unlock()
	return func() { runtimeHooksMu.Lock(); *slot = prev; runtimeHooksMu.Unlock() }
}

func SetTestExecuteSingleRun(fn func(context.Context, iyruntime.SingleRunOptions) iyruntime.RunResult) func() {
	return swapLockedHook(&executeSingleRunFn, fn, iyruntime.ExecuteSingleRun, fn == nil)
}

func SetTestExecuteBatchRun(fn func(context.Context, iyruntime.BatchRunOptions) iyruntime.RunResult) func() {
	return swapLockedHook(&executeBatchRunFn, fn, iyruntime.ExecuteBatchRun, fn == nil)
}

// --- Engine Detection & Installation Init ---

func parseDetectLocalEnginesResult(callerCtx, cmdCtx context.Context, execRes *engines.DetectExecution) (inferyard.EngineDetectResult, *ApiError) {
	if callerCtx.Err() != nil || execRes.ExitCode == inferyard.ExitCancelled {
		return inferyard.EngineDetectResult{}, Err("cancelled")
	}
	if cmdCtx.Err() != nil {
		return inferyard.EngineDetectResult{}, &ApiError{Code: "engine_detect_error", Message: l10n.TR("core.local_engine.err.detect_failed")}
	}
	if execRes.ExitCode != inferyard.ExitComplete {
		return inferyard.EngineDetectResult{}, cmp.Or(directExitError(execRes.ExitCode, execRes.Limitations, execRes.Details), Err("cli_error"))
	}
	res, err := execRes.TypedResult()
	if err != nil {
		return inferyard.EngineDetectResult{}, &ApiError{Code: "engine_detect_invalid_response", Message: l10n.TR("core.local_engine.err.detect_invalid_response")}
	}
	return res, nil
}

func runInitEngineInstallation(ctx context.Context, opts engines.InitInstallationOptions, invalidMsg string) (inferyard.InitInstallationResult, *ApiError) {
	ctx = normalizeProgressCtx(ctx)
	if ctx.Err() != nil {
		return inferyard.InitInstallationResult{}, Err("cancelled")
	}
	initCtx, cancel := context.WithTimeout(ctx, installationCheckTimeout)
	defer cancel()
	execRes, err := initEngineInstallation(initCtx, opts)
	if isContextCancelled(initCtx, err) {
		return inferyard.InitInstallationResult{}, Err("cancelled")
	}
	if err != nil || execRes == nil {
		return inferyard.InitInstallationResult{}, Err("internal_error")
	}
	if execRes.ExitCode != inferyard.ExitComplete {
		return inferyard.InitInstallationResult{}, cmp.Or(directExitError(execRes.ExitCode, execRes.Limitations, execRes.Details), Err("cli_error"))
	}
	parsed, err := execRes.TypedResult()
	if err != nil {
		if invalidMsg != "" {
			return inferyard.InitInstallationResult{}, &ApiError{Code: "engine_init_invalid_response", Message: invalidMsg}
		}
		return inferyard.InitInstallationResult{}, Err("engine_init_invalid_response")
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

// --- Tracked Preparation & Provisioning Execution ---

func runTrackedExec[T any](s *Service, ctx context.Context, fn func(context.Context) (T, error)) (T, error) {
	var zero T
	if ctx == nil {
		ctx = cmp.Or[context.Context](s.ctx, context.Background())
	}
	if ctx.Err() != nil || !s.beginExec() {
		return zero, context.Canceled
	}
	defer s.execWG.Done()
	return fn(ctx)
}

func isProvisioningCancelled(ctx context.Context, err error) bool {
	if (ctx != nil && ctx.Err() != nil) || errors.Is(err, context.Canceled) {
		return true
	}
	var prep *provisioning.PreparationError
	return errors.As(err, &prep) && prep.Code == inferyard.ExitCancelled
}

func isPreparationCancelled(ctx context.Context, err error) bool {
	if isProvisioningCancelled(ctx, err) || errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var cPrep *iyconfig.PreparationError
	return errors.As(err, &cPrep) && cPrep.Code == inferyard.ExitCancelled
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
	var prep *provisioning.PreparationError
	if errors.As(err, &prep) {
		var limits []string
		if r := strings.TrimSpace(prep.Reason); r != "" {
			limits = []string{r}
		}
		return classifiedExecError{fromProvisioning: true, exitCode: cmp.Or(prep.Code, inferyard.ExitBlocked), limitations: limits, details: prep.Details}
	}
	var cPrep *iyconfig.PreparationError
	if errors.As(err, &cPrep) {
		return classifiedExecError{exitCode: cmp.Or(cPrep.Code, inferyard.ExitBlocked), limitations: []string{cmp.Or(strings.TrimSpace(cPrep.Reason), "invalid_input")}}
	}
	var ce *evidence.ContractError
	if errors.As(err, &ce) {
		return classifiedExecError{exitCode: inferyard.ExitBlocked, limitations: []string{"invalid_input"}, details: map[string]any{"field": ce.Field, "reason": ce.Reason}}
	}
	var pe *evidence.PreflightError
	if errors.As(err, &pe) {
		return classifiedExecError{exitCode: inferyard.ExitBlocked, limitations: []string{cmp.Or(strings.TrimSpace(pe.Code), "preflight_blocked")}}
	}
	var uf *evidence.UnsupportedFormatError
	if errors.As(err, &uf) {
		return classifiedExecError{exitCode: inferyard.ExitBlocked, limitations: []string{"unsupported_format"}, details: map[string]any{"artifact": uf.Artifact, "saved_version": uf.SavedVersion}}
	}
	var ee *evidence.EvidenceError
	if errors.As(err, &ee) {
		return classifiedExecError{exitCode: inferyard.ExitToolError, limitations: []string{cmp.Or(strings.TrimSpace(ee.Code), "evidence_error")}}
	}
	var pe2 *os.PathError
	var le *os.LinkError
	var se *os.SyscallError
	if errors.As(err, &pe2) || errors.As(err, &le) || errors.As(err, &se) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission) || errors.Is(err, os.ErrExist) {
		return classifiedExecError{exitCode: inferyard.ExitToolError, limitations: []string{"io_error"}}
	}
	return classifiedExecError{exitCode: inferyard.ExitToolError, details: map[string]any{"detail": err.Error()}}
}

func preparationErrorToAPI(ctx context.Context, err error) *ApiError {
	c := classifyExecError(ctx, err)
	if c.cancelled {
		return Err("cancelled")
	}
	e := Err(pickStr(c.exitCode == inferyard.ExitBlocked, "cli_blocked", "cli_error"))
	populateDirectExecutionError(e, c.limitations, c.details)
	return e
}

func servePrepareErrorToAPI(ctx context.Context, err error) *ApiError {
	c := classifyExecError(ctx, err)
	if c.cancelled {
		return Err("cancelled")
	}
	code := "cli_error"
	if len(c.limitations) > 0 {
		code = c.limitations[0]
	}
	e := Err(code)
	populateDirectExecutionError(e, c.limitations, c.details)
	return e
}

func finishWizardExecError(ctx context.Context, err error) (WizardResult, *ApiError) {
	c := classifyExecError(ctx, err)
	if c.cancelled {
		return WizardResult{Tasks: []RunTask{}}, Err("cancelled")
	}
	if !c.fromProvisioning && len(c.limitations) == 0 {
		return WizardResult{Tasks: []RunTask{}}, Err("internal_error")
	}
	return wizardExitResult(c.exitCode, filterFixedReasons(c.limitations)...), nil
}

func extractMapSlice(v any) []map[string]any {
	switch raw := v.(type) {
	case []map[string]any:
		return raw
	case []any:
		out := make([]map[string]any, 0, len(raw))
		for _, it := range raw {
			if m, ok := it.(map[string]any); ok {
				out = append(out, m)
			}
		}
		return out
	}
	return nil
}

func provisioningErrorToAPI(ctx context.Context, err error) (*ApiError, string) {
	c := classifyExecError(ctx, err)
	if c.cancelled {
		return Err("cancelled"), ""
	}
	if !c.fromProvisioning && len(c.limitations) == 0 {
		return Err("internal_error"), ""
	}
	e := Err(pickStr(c.exitCode == inferyard.ExitBlocked, "cli_blocked", "cli_error"))
	populateDirectExecutionError(e, c.limitations, c.details)
	if !c.fromProvisioning {
		return e, ""
	}
	var blockers []map[string]any
	for _, m := range extractMapSlice(c.details["blockers"]) {
		code, _ := m["code"].(string)
		if strings.TrimSpace(code) == "" {
			continue
		}
		entry := map[string]any{"code": code, "message": mapString(m, "message")}
		if fc, ok := m["fix_command"].(string); ok && strings.TrimSpace(fc) != "" {
			entry["fix_command"] = fc
		} else if fc, ok := m["fix_command"].(*string); ok && fc != nil && strings.TrimSpace(*fc) != "" {
			entry["fix_command"] = *fc
		}
		for _, k := range []string{"required_bytes", "free_bytes"} {
			if v := integer(m[k]); v != nil {
				entry[k] = *v
			}
		}
		blockers = append(blockers, entry)
	}
	if len(blockers) > 0 {
		if e.Details == nil {
			e.Details = map[string]any{}
		}
		e.Details["blockers"] = blockers
	}
	return e, strings.TrimSpace(mapString(c.details, "log_path"))
}

func buildBindServiceOptions(candidate, out string, pid int64, endpoint string) (preparation.BindServiceOptions, *ApiError) {
	if candidate == "" || out == "" || pid <= 0 || endpoint == "" {
		return preparation.BindServiceOptions{}, Err("invalid_request")
	}
	return preparation.BindServiceOptions{CandidatePath: CandidateFile(candidate), PID: int(pid), Endpoint: endpoint, OutDir: out}, nil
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
			if entry.receipt == "" {
				return "", "", Err("runtime_receipt_missing")
			}
			return "", entry.receipt, nil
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
		line := transferProgressLine{Event: cmp.Or(ev.Event, "transfer.progress"), Stage: ev.Stage}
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
		if ev.Detail != "" {
			line.Detail = ptr(ev.Detail)
		}
		s.applyTransferProgress(d, line)
	}
}

func currentProcessEnvMap() map[string]string {
	env := map[string]string{}
	for _, kv := range os.Environ() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			env[k] = v
		}
	}
	return env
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
	endpoint, _ := EffectiveHFEndpointInfo(s.userSettings().UseHFMirror)
	return endpoint
}

func prependEnvPath(env map[string]string, dir string) {
	if dir == "" {
		return
	}
	k, _ := findEnvKey(env, "PATH")
	env[k] = pickStr(env[k] != "", dir+string(os.PathListSeparator)+env[k], dir)
}

func (s *Service) polystrataProvisionEnv(uvDir string) map[string]string {
	effEndpoint, effSource := EffectiveHFEndpointInfo(s.userSettings().UseHFMirror)
	env := currentProcessEnvMap()
	if provisioning.IsHFMirrorHost(effEndpoint) {
		provisioning.ScrubHFCredentialEnv(env)
	}
	prependEnvPath(env, uvDir)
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

func (s *Service) polystrataOfficialRetryEnv(uvDir string) map[string]string {
	env := currentProcessEnvMap()
	prependEnvPath(env, uvDir)
	k, _ := findEnvKey(env, "HF_ENDPOINT")
	env[k] = provisioning.DefaultHFEndpoint
	return env
}

func (s *Service) polystrataMirrorRetryEligible(ctx context.Context, err error, modelSource string, engineOnly bool) bool {
	ms := strings.ToLower(strings.TrimSpace(modelSource))
	if err == nil || isProvisioningCancelled(ctx, err) || engineOnly || ms == DownloadSourceModelScope || ms == "ms" {
		return false
	}
	endpoint, _ := EffectiveHFEndpointInfo(s.userSettings().UseHFMirror)
	if strings.TrimRight(strings.TrimSpace(endpoint), "/") != strings.TrimRight(HFMirrorEndpoint, "/") {
		return false
	}
	var prep *provisioning.PreparationError
	if !errors.As(err, &prep) || prep.Details == nil || (prep.Reason != "polystrata_setup_failed" && prep.Reason != "polystrata_setup_timeout") || mapString(prep.Details, "failure_stage") != "downloading_model" {
		return false
	}
	if cause := mapString(prep.Details, "failure_cause"); cause != "" && cause != "polystrata_setup_failed" && cause != "timeout" {
		return false
	}
	if slices.Contains([]string{"no_space", "interrupted", "refused"}, strings.ToLower(strings.TrimSpace(mapString(prep.Details, "error_kind")))) {
		return false
	}
	_, hasFree := prep.Details["free_bytes"]
	_, hasNeeded := prep.Details["needed_bytes"]
	return !hasFree && !hasNeeded
}

func (s *Service) recordMirrorFallback(d *downloadEntry, from, cause string) {
	if d == nil {
		return
	}
	s.mu.Lock()
	if d.Task.Result == nil {
		d.Task.Result = &DownloadResult{}
	}
	d.Task.Result.MirrorFallback, d.Task.Result.MirrorFallbackFrom, d.Task.Result.MirrorFallbackCause = true, from, cause
	s.mu.Unlock()
}

func mirrorFallbackCauseOf(err error) string {
	var prep *provisioning.PreparationError
	if errors.As(err, &prep) {
		return mapString(prep.Details, "failure_cause")
	}
	return ""
}

func mapString(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// --- Runtime Execution & Live Event Inbox ---

type runExecResult struct {
	res iyruntime.RunResult
	err error
}

type dirtyRecovery struct {
	Confirm     bool
	Token, Note string
}

func (s *Service) runtimeProcessStartTicksFn() func(int) (int64, error) {
	if s.identityReader == nil {
		return nil
	}
	reader := s.identityReader
	return func(pid int) (int64, error) { return reader(int64(pid)) }
}

func (s *Service) runRuntimeExec(ctx context.Context, fn func(context.Context) iyruntime.RunResult) (iyruntime.RunResult, error) {
	cancelled := iyruntime.RunResult{ExitCode: inferyard.ExitCancelled, Status: "interrupted", Completeness: "incomplete", Limitations: []string{"cancelled"}}
	if !s.beginExec() {
		return cancelled, context.Canceled
	}
	defer s.execWG.Done()
	ctx = normalizeProgressCtx(cmp.Or[context.Context](ctx, s.ctx))
	if ctx.Err() != nil {
		return cancelled, ctx.Err()
	}
	return fn(ctx), nil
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
		var completed int
		if n := integer(payload["completed"]); n != nil {
			completed = int(*n)
		}
		ev := liveInboxEvent{LiveEvent: inferyard.LiveEvent{Kind: kind, RunID: mapString(payload, "run_id"), RunPath: mapString(payload, "run_path"), TrialID: mapString(payload, "trial_id"), Completed: completed}}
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
	e := Err("run_incomplete")
	details := map[string]any{}
	if st := strings.TrimSpace(task.State); st != "" && st != "done" {
		details["task_state"] = st
	}
	if task.Exit != nil {
		if len(task.Exit.Limitations) > 0 {
			e.Limitations = slices.Clone(task.Exit.Limitations)
		}
		if stop := strings.TrimSpace(str(task.Exit.StopReason)); stop != "" {
			details["stop_reason"] = stop
		}
		if task.Exit.ExitCode != 0 {
			details["exit_code"] = task.Exit.ExitCode
		}
		if st := strings.TrimSpace(str(task.Exit.CliStatus)); st != "" {
			details["cli_status"] = st
		}
		if comp := strings.TrimSpace(str(task.Exit.Completeness)); comp != "" {
			details["completeness"] = comp
		}
	}
	if len(details) > 0 {
		e.Details = details
	}
	return e
}

func (s *Service) executeRunInProcess(ctx context.Context, t *runEntry, emitter *evidence.LiveEventEmitter) runExecResult {
	s.releaseDBMemoryForModel(ctx)
	wdb, rec := s.workspaceDBForWrite(), s.resolveRunRecovery(t)
	res, err := s.runRuntimeExec(ctx, func(callCtx context.Context) iyruntime.RunResult {
		if t.Task.Kind == "resume" {
			return readLockedHook(&executeBatchRunFn)(callCtx, iyruntime.BatchRunOptions{
				ResumeFrom: str(t.Task.ResumeFrom), EndpointURL: t.resumeEndpoint, ServerPID: cloneValPtr(t.resumeServerPID),
				RecoveryConfirm: rec.Confirm, RecoveryToken: rec.Token, RecoveryNote: rec.Note,
				LiveEvents: emitter, StatePath: s.hostStatePath, ProcessStartTicksFn: s.runtimeProcessStartTicksFn(), WorkspaceDB: wdb,
			})
		}
		return readLockedHook(&executeSingleRunFn)(callCtx, iyruntime.SingleRunOptions{
			ConfigPath: str(t.Task.ConfigPath), Kind: "run",
			RecoveryConfirm: rec.Confirm, RecoveryToken: rec.Token, RecoveryNote: rec.Note,
			LiveEvents: emitter, StatePath: s.hostStatePath, ProcessStartTicksFn: s.runtimeProcessStartTicksFn(), WorkspaceDB: wdb,
		})
	})
	return runExecResult{res: res, err: err}
}

func (s *Service) dirtyRecoveryForProcess(newPID, newStartTicks int64) dirtyRecovery {
	if newPID <= 0 || newStartTicks <= 0 {
		return dirtyRecovery{}
	}
	host, err := s.hostStatePath, error(nil)
	if host == "" {
		host, err = evidence.HostStatePath()
	}
	if err != nil || host == "" {
		return dirtyRecovery{}
	}
	dirty, err := evidence.ReadDirtyState(host)
	if err != nil || dirty == nil || dirty.DirtyToken == "" || dirty.ServerPID <= 0 || dirty.ProcessStartTicks <= 0 {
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
	return dirtyRecovery{Confirm: true, Token: dirty.DirtyToken, Note: studioDirtyRecoveryNote}
}

func (s *Service) resolveRunRecovery(t *runEntry) dirtyRecovery {
	if t == nil {
		return dirtyRecovery{}
	}
	if t.local != nil && t.local.bound != nil {
		return s.dirtyRecoveryForProcess(t.local.bound.Pid, t.local.bound.StartTicks)
	}
	if cfg := str(t.Task.ConfigPath); cfg != "" {
		if _, _, _, pid, ticks, err := readConfigWithEndpoint(cfg); err == nil {
			if alive, checkErr := s.sameEngineProcess(engineProcessIdentity{PID: pid, StartTicks: ticks}); checkErr == nil && alive {
				return s.dirtyRecoveryForProcess(pid, ticks)
			}
		}
	}
	if t.Task.Kind == "resume" && t.resumeServerPID != nil && *t.resumeServerPID > 0 {
		pid := int64(*t.resumeServerPID)
		if ticks, err := s.processTicks(pid); err == nil && ticks > 0 {
			return s.dirtyRecoveryForProcess(pid, ticks)
		}
	}
	return dirtyRecovery{}
}

func (s *Service) finalizeStandardRun(ctx context.Context, t *runEntry, a *aggregate, tailErr error, outcome runExecResult) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t.commandActive, t.Task.FinishedAt = false, ptr(now())
	t.Task.Exit = buildRunExit(outcome.res, a)
	switch {
	case tailErr != nil, outcome.err != nil && outcome.res.ExitCode != inferyard.ExitCancelled && ctx.Err() == nil:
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
}

// --- Context Speed Benchmark & SQLite Store ---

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

func (s *Service) StartContextSpeed(req StartContextSpeedRequest) (RunTask, *ApiError) {
	if req.Model == "" || req.Engine == "" || !inferyard.ValidContextSpeedContext(req.Context) {
		return RunTask{}, Err("invalid_request")
	}
	var speedBackend string
	for _, entry := range s.registry().engines {
		if entry.engine.Name == req.Engine {
			if entry.installation != "" {
				return RunTask{}, Err("local_engine_context_speed_unsupported")
			}
			speedBackend = NormalizeComputeBackend(entry.engine.Backend)
			break
		}
	}
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	w, results := workspaceRoot(u), s.resultsRoot(u)
	if w == nil || results == nil {
		return RunTask{}, Conflict("settings_incomplete")
	}
	id := uuid()
	ops, e := Resolve(*w, filepath.Join(*w, "context-speed-operations", id))
	if e != nil {
		return RunTask{}, Err("invalid_request")
	}
	batch, e := Resolve(*results, filepath.Join(*results, "context-speed-"+id))
	if e != nil {
		return RunTask{}, Conflict("output_root_outside_results")
	}
	t := &runEntry{
		Task: RunTask{
			TaskId: id, Kind: "context_speed", State: "starting", Backend: speedBackend, CreatedAt: now(),
			ContextSpeed: &ContextSpeedTask{Model: req.Model, Engine: req.Engine, Context: req.Context, Stage: "preparing", Operations: ops},
		},
		root: batch,
	}
	ctx, cancel := context.WithCancel(s.ctx)
	t.cancel = cancel
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.admitRunLocked(); e != nil {
		cancel()
		return RunTask{}, e
	}
	if s.runsActiveLocked() {
		cancel()
		return RunTask{}, Conflict("run_active")
	}
	if primary := s.primaryEngineLocked(); primary != nil && primary.state.State != "stopped" && primary.state.State != "failed" {
		cancel()
		return RunTask{}, Conflict("engine_active")
	}
	if err := s.saveSpeedTaskDB(s.currentWorkspaceRootLocked(), t.Task); err != nil {
		cancel()
		return RunTask{}, Err("task_record_write_failed")
	}
	s.runs = append(s.runs, t)
	s.speedPreparing.Add(1)
	_ = s.Bus.Publish("run.state", map[string]any{"task": t.Task})
	go s.runContextSpeedPrepareAsync(ctx, cancel, t, req)
	return clone(t.Task), nil
}

func (s *Service) runContextSpeedPrepareAsync(ctx context.Context, cancel context.CancelFunc, t *runEntry, req StartContextSpeedRequest) {
	defer s.speedPreparing.Done()
	defer cancel()
	failure := s.prepareContextSpeed(ctx, t, req)
	s.mu.Lock()
	failed := failure != nil || ctx.Err() != nil || s.closing
	if failed && failure == nil {
		s.mu.Unlock()
		s.cleanupContextSpeedOps(t)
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
}

func (s *Service) speedStage(t *runEntry, stage string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Task.ContextSpeed.Stage = stage
	s.state(t)
}

func applySpeedFailureMessage(failure *ApiError) *ApiError {
	if failure == nil {
		return nil
	}
	msgFor := func(r string) string {
		switch r {
		case "human_corpus_review_required":
			return l10n.TR("core.context_speed.err.corpus_review_required")
		case "context_unsupported", "model_context_unsupported":
			return l10n.TR("core.context_speed.err.context_unsupported")
		case "device_preflight_blocked", "insufficient_host_memory", "insufficient_device_memory":
			return l10n.TR("core.context_speed.err.resource_budget_blocked")
		}
		return ""
	}
	reasons := failure.Limitations
	if r, _ := failure.Details["reason"].(string); r != "" {
		reasons = append(slices.Clone(reasons), r)
	}
	for _, r := range reasons {
		if msg := msgFor(r); msg != "" {
			failure.Message = msg
			break
		}
	}
	return failure
}

func (s *Service) validateSpeedOutPath(out string) *ApiError {
	w := workspaceRoot(s.userSettings())
	if w == nil {
		return Err("settings_incomplete")
	}
	if path, e := Resolve(*w, out); e != nil || path != filepath.Clean(out) {
		return Err("output_root_outside_workspace")
	}
	return nil
}

func (s *Service) prepareContextSpeed(ctx context.Context, t *runEntry, req StartContextSpeedRequest) (failure *ApiError) {
	ownedStarted, opsCreated := false, false
	defer func() {
		if failure != nil && ownedStarted {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			_ = s.stopEngineForHandoff(cleanup)
		}
		if failure != nil && opsCreated {
			s.cleanupContextSpeedOps(t)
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
	candidate, bound := filepath.Join(ops, "candidates", "selected"), filepath.Join(ops, "bound", "selected")
	if os.MkdirAll(filepath.Dir(candidate), 0o700) != nil || os.MkdirAll(filepath.Dir(bound), 0o700) != nil {
		return Err("internal_error")
	}
	if ctx != nil && ctx.Err() != nil {
		return Err("cancelled")
	}
	if e := s.validateSpeedOutPath(candidate); e != nil {
		return e
	}
	engPath, receiptPath, e := s.resolveCommunityEngineLocator(req.Engine, runtime.GOOS)
	if e != nil {
		return e
	}
	ctxSize := req.Context
	created, err := runTrackedExec(s, ctx, func(callCtx context.Context) (map[string]any, error) {
		return createCandidate(callCtx, preparation.CreateCandidateOptions{
			Profile: "context-speed", ContextSize: &ctxSize, Model: model, Engine: engPath,
			RuntimeReceipt: receiptPath, Bundle: inferyard.ContextSpeedBundleID, Results: t.root, Out: candidate,
		})
	})
	if err != nil {
		return applySpeedFailureMessage(preparationErrorToAPI(ctx, err))
	}
	s.speedStage(t, "binding")
	var startup Startup
	if rawDesc, ok := created["description"]; ok && rawDesc != nil {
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
			s.mu.Lock()
			for p := range s.occupiedPortsLocked() {
				exclude[p] = true
			}
			s.mu.Unlock()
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
	if e := s.validateSpeedOutPath(bound); e != nil {
		return e
	}
	bindOpts, e := buildBindServiceOptions(filepath.Join(candidate, "candidate.toml"), bound, engine.Pid, engine.Endpoint)
	if e != nil {
		return e
	}
	if _, err := runTrackedExec(s, ctx, func(callCtx context.Context) (map[string]any, error) {
		return bindService(callCtx, bindOpts)
	}); err != nil {
		return applySpeedFailureMessage(preparationErrorToAPI(ctx, err))
	}
	s.speedStage(t, "planning")
	planRoot := filepath.Join(ops, "plans", "selected")
	if _, err := Resolve(ops, planRoot); err != nil {
		return Err("invalid_request")
	}
	if e := s.validateSpeedOutPath(planRoot); e != nil {
		return e
	}
	if os.MkdirAll(filepath.Dir(planRoot), 0o700) != nil {
		return Err("internal_error")
	}
	if _, err := runTrackedExec(s, ctx, func(_ context.Context) (map[string]any, error) {
		return readLockedHook(&writeContextSpeedPlan)(iyconfig.ContextSpeedPlanOptions{ConfigPath: filepath.Join(bound, "config.toml"), OutDir: planRoot})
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
	s.mu.Lock()
	t.probeEndpoint = engine.Endpoint
	if engine.Pid > 0 {
		t.probePID = int(engine.Pid)
	}
	t.Task.ContextSpeed.Plan = &plan
	t.Task.ContextSpeed.Batch = &SpeedBatchRef{Path: t.root, Runs: []inferyard.SpeedRunRef{}}
	s.mu.Unlock()
	return nil
}

type speedExecOutcome struct {
	res            iyruntime.RunResult
	err            error
	ownershipError bool
}

func (s *Service) executeContextSpeed(t *runEntry) {
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	s.mu.Lock()
	t.cancel = cancel
	if t.Task.State == "cancelling" {
		cancel()
	} else {
		t.Task.State = "running"
	}
	t.Task.ContextSpeed.Stage, t.commandActive = "measuring", true
	s.state(t)
	s.mu.Unlock()
	exclusivity := s.startRunExclusivity(ctx, t)

	inbox := newLiveEventInbox()
	emitter := newInboxLiveEmitter(inbox)
	done := make(chan speedExecOutcome, 1)
	go func() {
		if e := s.speedExecutionBoundary(t); e != nil {
			done <- speedExecOutcome{res: iyruntime.RunResult{ExitCode: inferyard.ExitToolError}, err: e}
			return
		}
		s.releaseDBMemoryForModel(ctx)
		eng := s.Engine()
		rec := s.dirtyRecoveryForProcess(eng.Pid, eng.StartTicks)
		res, err := s.runRuntimeExec(ctx, func(callCtx context.Context) iyruntime.RunResult {
			return readLockedHook(&executeBatchRunFn)(callCtx, iyruntime.BatchRunOptions{
				PlanDir: t.Task.ContextSpeed.Plan.Path, OutputRoot: t.root,
				RecoveryConfirm: rec.Confirm, RecoveryToken: rec.Token, RecoveryNote: rec.Note,
				LiveEvents: emitter, StatePath: s.hostStatePath,
				ProcessStartTicksFn: s.runtimeProcessStartTicksFn(), WorkspaceDB: s.workspaceDBForWrite(),
			})
		})
		done <- speedExecOutcome{res: res, err: err}
	}()
	ticker := time.NewTicker(fallbackTailInterval)
	defer ticker.Stop()
	var outcome speedExecOutcome
	var ownershipError, streamed bool
	applyLive := func() {
		for _, ev := range inbox.drain() {
			if ev.Kind == inferyard.LiveEventBatchTrialSealed && ev.Completed > 0 {
				streamed = true
				s.mu.Lock()
				if ev.Completed > t.Task.ContextSpeed.Completed {
					t.Task.ContextSpeed.Completed = ev.Completed
					s.state(t)
				}
				s.mu.Unlock()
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
		s.mu.Lock()
		if t.Task.ContextSpeed.Completed != count {
			t.Task.ContextSpeed.Completed = count
			s.state(t)
		}
		s.mu.Unlock()
		return false
	}
	for doneLoop := false; !doneLoop; {
		select {
		case <-inbox.wake:
			applyLive()
		case outcome = <-done:
			applyLive()
			ownershipError = ownershipError || checkDisk()
			outcome.ownershipError = ownershipError
			doneLoop = true
		case <-ticker.C:
			applyLive()
			exclusivity.poll(ctx, t)
			if !streamed && checkDisk() {
				ownershipError = true
			}
		}
	}

	s.mu.Lock()
	t.commandActive = false
	t.Task.Exit = buildRunExit(outcome.res, nil)
	s.mu.Unlock()
	var state string
	var failure *ApiError
	switch {
	case outcome.ownershipError:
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
	default:
		state = "done"
	}
	s.readAndApplySpeedResult(t, &state, &failure)
	exclusivity.finish(t)
	s.cleanupContextSpeedOps(t)
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Task.State, t.Task.Error, t.Task.FinishedAt = state, failure, ptr(now())
	if (state != "failed" && state != "cancelled") || !slices.Contains([]string{"preparing", "binding", "planning", "measuring", "reading"}, t.Task.ContextSpeed.Stage) {
		t.Task.ContextSpeed.Stage = state
	}
	s.pruneTerminalRunsLocked()
	s.state(t)
}

func (s *Service) readAndApplySpeedResult(t *runEntry, state *string, failure **ApiError) {
	if _, e := os.Stat(filepath.Join(t.root, "batch.json")); e != nil {
		return
	}
	readCtx, stop := context.WithTimeout(context.WithoutCancel(s.ctx), 5*time.Second)
	s.mu.Lock()
	t.cancel, t.Task.ContextSpeed.Stage = stop, "reading"
	s.state(t)
	readingTask, taskID := clone(t.Task.ContextSpeed), t.Task.TaskId
	s.mu.Unlock()
	result, e := s.readContextSpeed(readCtx, taskID, readingTask)
	stop()
	if e == nil && result.ReadState == "readable" {
		if ws := s.currentWorkspaceRoot(); ws != "" {
			_ = s.saveSpeedResultDB(ws, taskID, result)
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if e != nil {
		if *state == "done" {
			*state = "failed"
		}
		if *failure == nil {
			*failure = e
		}
		return
	}
	t.Task.ContextSpeed.DisplayModel = result.Metadata.Model.DisplayName
	t.Task.ContextSpeed.DisplayEngine = result.Metadata.Engine.Release
	t.Task.ContextSpeed.Completed = result.Execution.Counts.Completed
	t.Task.ContextSpeed.Batch.Runs = []inferyard.SpeedRunRef{}
	for _, sample := range result.Samples {
		if sample.Run != nil {
			t.Task.ContextSpeed.Batch.Runs = append(t.Task.ContextSpeed.Batch.Runs, *sample.Run)
		}
	}
}

// --- Context Speed Store (workspace.db + read-only legacy task JSON import) ---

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

func resolveUnderCanonical(canonRoot, target string) (string, error) {
	if canonRoot == "" || target == "" || strings.ContainsRune(target, 0) {
		return "", os.ErrInvalid
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(canonRoot, target)
	}
	resolved, err := canonical(target)
	if err != nil {
		return "", err
	}
	if !withinCanonicalDir(canonRoot, resolved) {
		return "", os.ErrPermission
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

func (s *Service) speedFrozenIdentity(batch string, task *ContextSpeedTask, regModels, regEngines map[string]string) {
	path, err := resolveFrozenPlanFile(batch, "config.json")
	if err != nil {
		return
	}
	raw, err := os.ReadFile(path)
	var cfg struct {
		Model struct {
			Name string `json:"display_name"`
			Path string `json:"local_path"`
		} `json:"model"`
		Engine struct {
			Release string `json:"release"`
			Path    string `json:"binary_path"`
		} `json:"engine"`
		Conditions struct {
			Context int `json:"context_size"`
		} `json:"conditions"`
	}
	if err != nil || json.Unmarshal(raw, &cfg) != nil {
		return
	}
	task.DisplayModel, task.DisplayEngine, task.Context = cfg.Model.Name, cfg.Engine.Release, cfg.Conditions.Context
	if want, err := canonical(cfg.Model.Path); cfg.Model.Path != "" && err == nil && regModels[want] != "" {
		task.Model = regModels[want]
	}
	if want, err := canonical(cfg.Engine.Path); cfg.Engine.Path != "" && err == nil && regEngines[want] != "" {
		task.Engine = regEngines[want]
	}
}

func (s *Service) saveSpeedTaskDB(wsRoot string, task RunTask) error {
	if task.TaskId == "" || strings.ContainsAny(task.TaskId, `/\:.`) {
		return os.ErrInvalid
	}
	raw, err := json.Marshal(speedTaskWire{Version: 1, Task: task})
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
	ok, err := s.withWorkspaceDB(wsRoot, true, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		return wdb.UpsertContextSpeedTask(ctx, row)
	})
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
			if json.Unmarshal([]byte(raw), &res) == nil && res.ReadState == "readable" && validateContextSpeedPlanBindings(task, res) == nil {
				ok = true
			}
		}
		return nil
	})
	return res, ok
}

func parseSpeedTaskRecord(id string, raw []byte, canonW, canonResults string) RunTask {
	row := RunTask{TaskId: id, Kind: "context_speed", State: "failed", Error: Err("task_record_invalid"), ContextSpeed: &ContextSpeedTask{Stage: "failed"}}
	var wire speedTaskWire
	if json.Unmarshal(raw, &wire) != nil || wire.Version != 1 || wire.Task.TaskId != id || wire.Task.Kind != "context_speed" || wire.Task.ContextSpeed == nil {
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
		seenIDs[row.TaskId] = true
		if row.ContextSpeed != nil && row.ContextSpeed.Batch != nil {
			knownBatches[row.ContextSpeed.Batch.Path] = true
		}
		rows = append(rows, row)
	}
	_, _ = s.withWorkspaceDB(canonW, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		if dbRows, err := wdb.ListContextSpeedTasks(ctx, store.Budget{MaxRows: 10000}); err == nil {
			for _, dbRow := range dbRows {
				addRow(parseSpeedTaskRecord(dbRow.TaskID, []byte(dbRow.TaskJSON), canonW, canonResults))
			}
		}
		return nil
	})
	if entries, err := os.ReadDir(filepath.Join(canonW, "logs", "context-speed-tasks")); err == nil {
		for _, ent := range entries {
			if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
				continue
			}
			id := strings.TrimSuffix(ent.Name(), ".json")
			if seenIDs[id] {
				continue
			}
			if raw, err := os.ReadFile(filepath.Join(canonW, "logs", "context-speed-tasks", ent.Name())); err == nil {
				addRow(parseSpeedTaskRecord(id, raw, canonW, canonResults))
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
		if planPath, pathErr := resolveFrozenPlanFile(path, "plan.json"); pathErr == nil {
			plan, planErr = readSpeedPlan(planPath)
		}
		hash := sha256.Sum256([]byte(path))
		task := RunTask{TaskId: fmt.Sprintf("batch%x", hash[:16]), Kind: "context_speed", State: "done", ContextSpeed: &ContextSpeedTask{Stage: "done", Batch: &SpeedBatchRef{Path: path}}}
		if planErr != nil {
			task.State, task.Error = "failed", planErr
		} else {
			task.ContextSpeed.Plan = &plan
		}
		s.speedFrozenIdentity(path, task.ContextSpeed, regModels, regEngines)
		addRow(task)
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
	if task == nil || task.Batch == nil {
		return inferyard.ContextSpeedResult{}, Err("batch_not_created")
	}
	u := s.userSettings()
	w, results := workspaceRoot(u), s.resultsRoot(u)
	if results == nil {
		return inferyard.ContextSpeedResult{}, Err("settings_incomplete")
	}
	path, err := Resolve(*results, task.Batch.Path)
	if err != nil {
		return inferyard.ContextSpeedResult{}, Err("output_root_outside_results")
	}
	if ctx.Err() != nil {
		return inferyard.ContextSpeedResult{}, Err("cancelled")
	}
	if _, statErr := os.Lstat(path); os.IsNotExist(statErr) && w != nil && taskID != "" {
		if persisted, ok := s.loadPersistedSpeedResultFromDB(*w, taskID, task); ok {
			return persisted, nil
		}
	}
	execRes, err := analysis.ExecuteContextSpeed(ctx, path)
	if isContextCancelled(ctx, err) {
		return inferyard.ContextSpeedResult{}, Err("cancelled")
	}
	if err != nil {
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
	modelPath, modelName, enginePath, engineName, _, installation, receipt, apiErr := resolveRemoteServiceAssets(snap, StandaloneStartRequest{
		Model: req.Model, Engine: req.Engine, ContextSize: int64(req.Context),
	})
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	if installation != "" || strings.HasSuffix(strings.ToLower(enginePath), "installation.json") {
		return RunTask{}, Err("local_engine_context_speed_unsupported")
	}
	params := map[string]any{
		"action": "context_speed", "model_path": modelPath, "model_name": modelName,
		"engine_path": enginePath, "engine_name": engineName, "context_size": req.Context,
	}
	if receipt != "" {
		params["runtime_receipt"] = receipt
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
		if parsed, parseErr := inferyard.ParseContextSpeedDocument([]byte(cachedStr)); parseErr == nil {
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
	parsed, parseErr := inferyard.ParseContextSpeedDocument(raw)
	if parseErr != nil {
		return inferyard.ContextSpeedResult{}, Err("context_speed_unreadable")
	}
	s.setStudioKV(kvKey, string(raw), "")
	return parsed, nil
}
