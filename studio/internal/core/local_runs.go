package core

import (
	"cmp"
	"context"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"time"
)

type CandidateRunsRequest struct {
	Candidates                 []CandidateRun
	AllowSingleBundle          bool
	ExistingService            *EngineState
	SweepID                    string               `json:"-"`
	AutoReport                 bool                 `json:"-"`
	InitialExclusivity         string               `json:"initial_exclusivity,omitempty"`
	InitialExclusivityEvidence *ExclusivityEvidence `json:"-"`
}

type candidateRunState struct {
	candidate, family, group string
	boundDir                 string
	reused, bound            *EngineState
	description              inferyard.CandidateDescription
	size, modTime            int64
	fingerprinted            bool
}

type candidateBatchContext struct {
	results         string
	group           string
	existing        *EngineState
	exclusivity     string
	initialEvidence *ExclusivityEvidence
	seen            map[string]bool
	family          string
	model           string
}

func (s *Service) buildCandidateRunEntry(idx int, candidate CandidateRun, bc *candidateBatchContext) (*runEntry, *ApiError) {
	path, failure := s.candidateFile(candidate.CandidatePath)
	if failure != nil {
		return nil, failure
	}
	desc, failure := s.resolveCandidateRunDesc(candidate, path)
	if failure != nil {
		return nil, failure
	}
	if !candidateBatchConsistent(idx, desc, candidate.Family, bc) {
		return nil, Err("candidate_mismatch")
	}
	_, root, bundle, err := readConfig(path)
	if err != nil || bundle != candidate.Bundle || bc.seen[bundle] {
		return nil, Err("invalid_request")
	}
	if root, err = Resolve(bc.results, root); err != nil {
		return nil, Conflict("output_root_outside_results")
	}
	bc.seen[bundle] = true
	local, failure := newCandidateRunState(path, bc.group, desc, bc.existing)
	if failure != nil {
		return nil, failure
	}
	task := buildCandidateRunTask(path, bundle, desc, bc.existing)
	return &runEntry{
		Task: task, root: root, Resources: []ResourceSample{}, local: local,
		initialExclusivity: bc.exclusivity, initialEvidence: cloneExclusivityEvidencePtr(bc.initialEvidence),
	}, nil
}

func (s *Service) resolveCandidateRunDesc(candidate CandidateRun, path string) (inferyard.CandidateDescription, *ApiError) {
	if candidate.Description != nil {
		return *candidate.Description, nil
	}
	return s.describeCandidateCached(s.ctx, path)
}

func candidateBatchConsistent(idx int, desc inferyard.CandidateDescription, reqFamily string, bc *candidateBatchContext) bool {
	if desc.Definition != "local-engine-description.v2" || desc.Family != reqFamily {
		return false
	}
	if idx == 0 {
		bc.family, bc.model = desc.Family, desc.Assets.Model.Path
	}
	return desc.Family == bc.family && desc.Assets.Model.Path == bc.model
}

func newCandidateRunState(path, group string, desc inferyard.CandidateDescription, existing *EngineState) (*candidateRunState, *ApiError) {
	var size, modTime int64
	var fingerprinted bool
	if st, err := os.Stat(path); err == nil {
		size, modTime, fingerprinted = st.Size(), st.ModTime().UnixNano(), true
	}
	local := &candidateRunState{
		candidate: path, family: desc.Family, group: group,
		description: desc, size: size, modTime: modTime, fingerprinted: fingerprinted,
	}
	if existing != nil {
		if existing.Pid <= 0 || existing.Endpoint != desc.Endpoint.URL || !validBindingEndpoint(existing.Endpoint) {
			return nil, Err("invalid_request")
		}
		svcCopy := *existing
		local.reused = &svcCopy
	}
	return local, nil
}

func buildCandidateRunTask(path, bundle string, desc inferyard.CandidateDescription, existing *EngineState) RunTask {
	backend := BackendFromConfigTOML(path)
	if backend == "" {
		var execPath string
		if len(desc.Launch.Argv) > 0 {
			execPath = desc.Launch.Argv[0]
		}
		backend = DetectEngineBackend(EngineBackendQuery{Family: desc.Family, EnginePath: execPath, Name: desc.Adapter, CheckLocalFS: true})
	}
	var modelName, engineName string
	if existing != nil {
		modelName, engineName = existing.ModelName, existing.EngineName
	}
	if modelName == "" && desc.Assets.Model.Path != "" {
		modelName = filepath.Base(desc.Assets.Model.Path)
	}
	engineName = cmp.Or(engineName, desc.Adapter)
	return RunTask{
		TaskId: uuid(), Kind: "run", State: "starting", Queued: true, Bundle: &bundle, CreatedAt: now(),
		CandidatePath: &path, ModelName: modelName, EngineName: engineName, EngineFamily: desc.Family,
		Backend: backend, ReasoningMode: desc.Generation.ReasoningMode,
	}
}

func (s *Service) StartCandidateRuns(req CandidateRunsRequest) ([]RunTask, *ApiError) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	if len(req.Candidates) < 1 || (len(req.Candidates) == 1 && !req.AllowSingleBundle) {
		return nil, Err("invalid_request")
	}
	u := s.userSettings()
	results := s.resultsRoot(u)
	if results == nil {
		return nil, Conflict("settings_incomplete")
	}
	excl := normalizeInitialExclusivity(req.InitialExclusivity)
	var initEv *ExclusivityEvidence
	if excl == ExclusivityExternal {
		initEv = cloneExclusivityEvidencePtr(req.InitialExclusivityEvidence)
	}
	bc := &candidateBatchContext{
		results: *results, group: uuid(),
		existing: req.ExistingService, exclusivity: excl, initialEvidence: initEv,
		seen: map[string]bool{},
	}
	entries := make([]*runEntry, 0, len(req.Candidates))
	for i, candidate := range req.Candidates {
		entry, failure := s.buildCandidateRunEntry(i, candidate, bc)
		if failure != nil {
			return nil, failure
		}
		entry.Task.SweepID = req.SweepID
		entry.Task.AutoReport = req.AutoReport
		entries = append(entries, entry)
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
	defer s.mu.Unlock()
	t.Task.PreparationStage = stage
	s.state(t)
}

func reusableGroupEngineMatches(state EngineState, bound *EngineState, prevDesc, desc inferyard.CandidateDescription) bool {
	if state.Pid <= 0 || state.Pid != bound.Pid || state.StartTicks <= 0 || state.StartTicks != bound.StartTicks {
		return false
	}
	return state.Endpoint == desc.Endpoint.URL && prevDesc.Family == desc.Family &&
		prevDesc.Assets.Model.Path == desc.Assets.Model.Path && prevDesc.Conditions.ContextSize == desc.Conditions.ContextSize
}

func (s *Service) findMatchedGroupRunLocked(t *runEntry) *runEntry {
	var matched *runEntry
	for _, prev := range s.runs {
		if prev == t {
			break
		}
		if prev.local != nil && prev.local.group == t.local.group && prev.local.bound != nil {
			matched = prev
		}
	}
	return matched
}

func (s *Service) reusableGroupEngine(t *runEntry, desc inferyard.CandidateDescription) (EngineState, bool) {
	s.mu.Lock()
	primary := s.primaryEngineLocked()
	if s.closing || s.orphan != nil || primary == nil || primary.state.State != "running" {
		s.mu.Unlock()
		return EngineState{}, false
	}
	matched := s.findMatchedGroupRunLocked(t)
	if matched == nil {
		s.mu.Unlock()
		return EngineState{}, false
	}
	state, bound, prevDesc := clone(primary.state), matched.local.bound, matched.local.description
	s.mu.Unlock()
	if !reusableGroupEngineMatches(state, bound, prevDesc, desc) {
		return EngineState{}, false
	}
	if ticks, err := s.processTicks(state.Pid); err != nil || ticks != state.StartTicks {
		return EngineState{}, false
	}
	return state, true
}

func (s *Service) validateAttachedCandidateState(state *EngineState, endpointURL string) *ApiError {
	if state.Endpoint != endpointURL {
		return Err("candidate_endpoint_mismatch")
	}
	state.StartTicks, _ = s.processTicks(state.Pid)
	if state.StartTicks <= 0 {
		return Err("service_identity_unavailable")
	}
	return nil
}

func (s *Service) isCandidateGroupBlocked(t *runEntry) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, prev := range s.runs {
		if prev == t {
			break
		}
		if prev.local != nil && prev.local.group == t.local.group &&
			(prev.Task.State != "done" || prev.Task.Exit == nil || prev.Task.Exit.ExitCode != 0 || str(prev.Task.Exit.Completeness) != "complete") {
			return true
		}
	}
	return false
}

func (s *Service) refreshCandidateDescIfChanged(ctx context.Context, t *runEntry) (inferyard.CandidateDescription, *ApiError) {
	if st, err := os.Stat(t.local.candidate); !t.local.fingerprinted || err != nil || st.Size() != t.local.size || st.ModTime().UnixNano() != t.local.modTime {
		return s.DescribeCandidate(ctx, t.local.candidate)
	}
	return t.local.description, nil
}

func (s *Service) acquireCandidateEngine(ctx context.Context, t *runEntry, desc inferyard.CandidateDescription) (EngineState, bool, *ApiError) {
	if t.local.reused != nil {
		state := *t.local.reused
		if apiErr := s.validateAttachedCandidateState(&state, desc.Endpoint.URL); apiErr != nil {
			return EngineState{}, false, apiErr
		}
		return state, false, nil
	}
	if groupState, ok := s.reusableGroupEngine(t, desc); ok {
		return groupState, true, nil
	}
	s.candidateStage(t, "switching_service")
	if failure := s.stopEngineForHandoff(ctx); failure != nil {
		return EngineState{}, false, failure
	}
	if ctx.Err() != nil {
		return EngineState{}, false, Err("cancelled")
	}
	s.candidateStage(t, "starting_engine")
	state, failure := s.StartEngine(t.local.candidate)
	if failure != nil {
		return EngineState{}, false, failure
	}
	state, failure = s.awaitSingleEngineReady(ctx, state, true)
	return state, true, failure
}

func (s *Service) bindCandidateRunConfig(ctx context.Context, t *runEntry, state EngineState) (string, *ApiError) {
	workspace := workspaceRoot(s.userSettings())
	if workspace == nil {
		return "", Conflict("settings_incomplete")
	}
	output, failure := NextOutput(*workspace, "bound", str(t.Task.Bundle))
	if failure != nil {
		return "", failure
	}
	s.mu.Lock()
	t.local.boundDir = output
	s.mu.Unlock()
	opts, failure := buildBindServiceOptions(t.local.candidate, output, state.Pid, state.Endpoint)
	if failure != nil {
		return "", failure
	}
	if _, err := s.runPreparation(ctx, func(callCtx context.Context) (map[string]any, error) {
		return bindService(callCtx, opts)
	}); err != nil {
		return "", preparationErrorToAPI(ctx, err)
	}
	if ctx != nil && ctx.Err() != nil {
		return "", Err("cancelled")
	}
	if ticks, identityErr := s.processTicks(state.Pid); identityErr != nil || ticks != state.StartTicks {
		return "", Err("candidate_binding_invalid")
	}
	config := filepath.Join(output, "config.toml")
	if _, root, bundle, err := readConfig(config); err != nil || bundle != str(t.Task.Bundle) || root != t.root {
		return "", Err("candidate_binding_invalid")
	}
	return config, nil
}

func (s *Service) attachCleanupWarning(ctx context.Context, failure *ApiError) *ApiError {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	cleanupFailure := s.stopEngineForHandoff(cleanup)
	if cleanupFailure == nil {
		return failure
	}
	cloned := clone(*failure)
	if cloned.Details == nil {
		cloned.Details = map[string]any{}
	}
	cloned.Details["cleanup_warning"] = cleanupFailure.Code
	return &cloned
}

func (s *Service) prepareCandidateRun(ctx context.Context, t *runEntry) (failure *ApiError) {
	ownedStarted := false
	defer func() {
		if failure != nil && ownedStarted {
			failure = s.attachCleanupWarning(ctx, failure)
		}
	}()
	if ctx.Err() != nil {
		return Err("cancelled")
	}
	if s.isCandidateGroupBlocked(t) {
		return Err("previous_scope_incomplete")
	}
	desc, failure := s.refreshCandidateDescIfChanged(ctx, t)
	if failure != nil {
		return failure
	}
	state, started, failure := s.acquireCandidateEngine(ctx, t, desc)
	ownedStarted = started
	if failure != nil {
		return failure
	}
	if ctx.Err() != nil {
		return Err("cancelled")
	}
	s.candidateStage(t, "binding")
	config, failure := s.bindCandidateRunConfig(ctx, t, state)
	if failure != nil {
		return failure
	}
	s.mu.Lock()
	t.local.bound, t.Task.ConfigPath, t.Task.PreparationStage = &state, &config, ""
	s.state(t)
	s.mu.Unlock()
	return nil
}

func (s *Service) finishCandidatePreparation(t *runEntry, ctx context.Context, failure *ApiError) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Task.State, t.Task.Error, t.Task.FinishedAt = "failed", failure, ptr(now())
	if ctx.Err() != nil || failure.Code == "cancelled" {
		t.Task.State = "cancelled"
	}
	s.state(t)
}

func (s *Service) awaitSingleEngineReady(ctx context.Context, state EngineState, waitStopping bool) (EngineState, *ApiError) {
	waiting := func(st string) bool { return st == "starting" || (waitStopping && st == "stopping") }
	if waiting(state.State) {
		wake, unsub := s.subscribeBusWake()
		defer unsub()
		for waiting(state.State) {
			if !waitEngineEventOrTick(ctx, wake, 100*time.Millisecond) {
				return state, Err("cancelled")
			}
			state = s.Engine()
		}
	}
	if state.State != "running" {
		if state.Error != nil {
			return state, state.Error
		}
		return state, Err("engine_start_failed")
	}
	return state, nil
}

func waitEngineEventOrTick(ctx context.Context, wake <-chan struct{}, fallback time.Duration) bool {
	timer := time.NewTimer(fallback)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-wake:
		return true
	case <-timer.C:
		return true
	}
}

func (s *Service) cleanupCancelledCandidate(ctx context.Context, t *runEntry) {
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
}
