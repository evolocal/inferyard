package core

import (
	"bufio"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/analysis"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/preparation"
	"inferyard/internal/proxy"
	"inferyard/internal/store"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"inferyard/studio/internal/remote"
)

type AgentBenchTask struct {
	Model               string             `json:"model"`
	DisplayModel        string             `json:"display_model,omitempty"`
	Engine              string             `json:"engine"`
	DisplayEngine       string             `json:"display_engine,omitempty"`
	AgentID             string             `json:"agent_id"`
	AgentVersion        string             `json:"agent_version,omitempty"`
	Scenario            string             `json:"scenario"`
	Context             int                `json:"context"`
	ReasoningMode       string             `json:"reasoning_mode,omitempty"`
	Repeats             int                `json:"repeats,omitempty"`
	Stage               string             `json:"stage"`
	Operations          string             `json:"operations,omitempty"`
	CurrentTurn         int                `json:"current_turn"`
	PrimaryTurns        int                `json:"primary_turns"`
	CurrentPromptTokens int64              `json:"current_prompt_tokens"`
	LastCacheHitRate    *float64           `json:"last_cache_hit_rate,omitempty"`
	LastTTFTMS          *float64           `json:"last_ttft_ms,omitempty"`
	LastDecodeTPS       *float64           `json:"last_decode_tps,omitempty"`
	ToolCallsCount      int                `json:"tool_calls_count"`
	PassedAssertions    int                `json:"passed_assertions,omitempty"`
	TotalAssertions     int                `json:"total_assertions,omitempty"`
	RunDir              string             `json:"run_dir,omitempty"`
	Result              *agentbench.Result `json:"result,omitempty"`
}

func isUnknownEngineToken(s string) bool {
	v := strings.TrimSpace(s)
	return v == "" || strings.EqualFold(v, "unknown")
}

// FormatAgentBenchEngineDisplay formats an engine display name from adapter and release
// without ever emitting "unknown".
func FormatAgentBenchEngineDisplay(adapter, release string) string {
	rawAd := strings.TrimSpace(adapter)
	ad := rawAd
	if isUnknownEngineToken(ad) {
		ad = ""
	}
	if ad != "" {
		if d, ok := engine.Lookup(ad); ok {
			ad = d.Meta().DisplayName
		}
	}
	rel := strings.TrimSpace(release)
	if isUnknownEngineToken(rel) {
		rel = ""
	}
	if rel == "" {
		return ad
	}
	if ad == "" {
		if d, ok := engine.Lookup(rel); ok {
			return d.Meta().DisplayName
		}
		return rel
	}
	lowRel, lowAd, lowRawAd := strings.ToLower(rel), strings.ToLower(ad), strings.ToLower(rawAd)
	if lowRel == lowAd || lowRel == lowRawAd || strings.Contains(lowRel, lowAd) || (lowRawAd != "" && strings.Contains(lowRel, lowRawAd)) {
		if d, ok := engine.Lookup(rel); ok {
			return d.Meta().DisplayName
		}
		return rel
	}
	if strings.Contains(lowAd, lowRel) {
		return ad
	}
	return ad + " · " + rel
}

type StartAgentBenchRequest struct {
	Model         string `json:"model"`
	Engine        string `json:"engine"`
	AgentID       string `json:"agent_id"`
	Context       int    `json:"context"`
	Scenario      string `json:"scenario,omitempty"`
	ReasoningMode string `json:"reasoning_mode,omitempty"`
	Repeats       int    `json:"repeats,omitempty"`
}

type agentBenchTaskWire struct {
	Version int     `json:"version"`
	Task    RunTask `json:"task"`
}

type remoteAgentBenchReadEnvelope struct {
	Result json.RawMessage    `json:"result"`
	Turns  []proxy.TurnRecord `json:"turns,omitempty"`
}

var (
	detectAgentDriversFn = agentbench.DetectDrivers
	runAgentBenchFn      = agentbench.Run
	analyzeAgentBenchFn  = agentbench.AnalyzeRun
)

func SetTestDetectAgentDrivers(fn func(context.Context) []agentbench.DriverInfo) func() {
	return swapLockedHook(&detectAgentDriversFn, fn, agentbench.DetectDrivers, fn != nil)
}

func SetTestRunAgentBench(fn func(context.Context, agentbench.RunOptions) (*agentbench.Result, error)) func() {
	return swapLockedHook(&runAgentBenchFn, fn, agentbench.Run, fn != nil)
}

func SetTestAnalyzeAgentBench(fn func(string) (*agentbench.Result, error)) func() {
	return swapLockedHook(&analyzeAgentBenchFn, fn, agentbench.AnalyzeRun, fn != nil)
}

func (s *Service) DetectAgentDrivers(ctx context.Context) []inferyard.AgentDriverInfo {
	if ctx == nil {
		ctx = context.Background()
	}
	runtimeHooksMu.RLock()
	fn := detectAgentDriversFn
	runtimeHooksMu.RUnlock()
	return fn(ctx)
}

func (s *Service) DetectNodeAgentDrivers(ctx context.Context, nodeID string) ([]inferyard.AgentDriverInfo, *ApiError) {
	if isLocalNode(nodeID) {
		return s.DetectAgentDrivers(ctx), nil
	}
	if s.nodes == nil || !validNodeID(nodeID) {
		return nil, Err("invalid_request")
	}
	var resp struct {
		Drivers []inferyard.AgentDriverInfo `json:"drivers"`
	}
	if err := s.nodes.call(ctx, nodeID, remote.MethodAgentBenchDrivers, map[string]any{}, &resp); err != nil {
		return nil, err
	}
	if resp.Drivers == nil {
		return []inferyard.AgentDriverInfo{}, nil
	}
	return resp.Drivers, nil
}

func normalizeAgentBenchRequest(req StartAgentBenchRequest) (StartAgentBenchRequest, *ApiError) {
	return normalizeAgentBenchRequestWithScope(req, true)
}

func normalizeAgentBenchRequestWithScope(req StartAgentBenchRequest, checkLocalDriver bool) (StartAgentBenchRequest, *ApiError) {
	req.Model = strings.TrimSpace(req.Model)
	req.Engine = strings.TrimSpace(req.Engine)
	req.AgentID = strings.ToLower(strings.TrimSpace(req.AgentID))
	if req.Context == 0 {
		req.Context = inferyard.DefaultAgentInteractionTier
	}
	if strings.TrimSpace(req.Scenario) == "" {
		req.Scenario = agentbench.DefaultScenarioID
	}
	req.ReasoningMode = strings.ToLower(strings.TrimSpace(req.ReasoningMode))
	if req.ReasoningMode == "" {
		req.ReasoningMode = "off"
	}
	if req.Repeats == 0 {
		req.Repeats = 1
	}
	if req.Model == "" || req.Engine == "" || req.AgentID == "" {
		return req, Err("invalid_request")
	}
	if !agentbench.ValidDriverID(req.AgentID) {
		return req, Err("agent_driver_unsupported")
	}
	if checkLocalDriver {
		if _, err := agentbench.LookupDriver(req.AgentID); err != nil {
			return req, Err("agent_driver_unsupported")
		}
	}
	if !inferyard.ValidAgentContextTier(req.Context) {
		return req, Err("context_unsupported")
	}
	scenarioID, err := agentbench.ValidateScenarioID(req.Scenario)
	if err != nil {
		return req, Err("invalid_request")
	}
	req.Scenario = scenarioID
	if req.ReasoningMode != "off" {
		return req, &ApiError{Code: "invalid_reasoning_mode", Message: "agent interaction benchmarks only support reasoning_mode=off", Limitations: []string{}}
	}
	if req.Repeats != 1 {
		return req, &ApiError{Code: "invalid_repeats", Message: "agent interaction benchmarks only support repeats=1", Limitations: []string{}}
	}
	return req, nil
}

func resolveRegistryEngineFamily(entry registryEntry) string {
	return engine.CanonicalID(cmp.Or(entry.family, entry.engine.Family, pickStr(entry.installation == "", "llama-cpp", "")))
}

func (s *Service) StartAgentBench(req StartAgentBenchRequest) (RunTask, *ApiError) {
	norm, apiErr := normalizeAgentBenchRequest(req)
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	reg := s.registry()
	mod, okM := findRegistryEntry(reg.models, norm.Model)
	if !okM {
		return RunTask{}, Err("not_found")
	}
	if !mod.model.Available {
		return RunTask{}, Err("model_unavailable")
	}
	if mod.model.ContextLength != nil && *mod.model.ContextLength > 0 && *mod.model.ContextLength < int64(norm.Context) {
		return RunTask{}, Err("model_context_unsupported")
	}
	eng, okE := findRegistryEntry(reg.engines, norm.Engine)
	if !okE {
		return RunTask{}, Err("not_found")
	}
	fam := resolveRegistryEngineFamily(eng)
	if caps, ok := engine.CapabilitiesOf(fam); !ok || !caps.SupportsAgentBench {
		return RunTask{}, Err("engine_agent_bench_unsupported")
	}
	drivers := s.DetectAgentDrivers(s.ctx)
	var drvInfo *inferyard.AgentDriverInfo
	for i := range drivers {
		if drivers[i].ID == norm.AgentID {
			drvInfo = &drivers[i]
			break
		}
	}
	if drvInfo == nil || !drvInfo.Available {
		return RunTask{}, Err("agent_driver_unavailable")
	}

	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	u := s.userSettings()
	w, results := workspaceRoot(u), s.resultsRoot(u)
	if w == nil || results == nil {
		return RunTask{}, Conflict("settings_incomplete")
	}
	id := uuid()
	ops, e1 := Resolve(*w, filepath.Join(*w, "agent-bench-operations", id))
	runDir, e2 := Resolve(*results, filepath.Join(*results, "agent-bench-"+id))
	if e1 != nil || e2 != nil {
		return RunTask{}, pick(e1 != nil, Err("invalid_request"), Conflict("output_root_outside_results"))
	}
	backend := NormalizeComputeBackend(eng.engine.Backend)
	t := &runEntry{
		Task: RunTask{
			TaskId:        id,
			Kind:          "agent_bench",
			State:         "starting",
			Queued:        true,
			ModelName:     mod.model.Name,
			EngineName:    eng.engine.Name,
			EngineFamily:  fam,
			Backend:       backend,
			ReasoningMode: norm.ReasoningMode,
			RunPath:       ptr(runDir),
			CreatedAt:     now(),
			AgentBench: &AgentBenchTask{
				Model:         norm.Model,
				DisplayModel:  mod.model.Name,
				Engine:        norm.Engine,
				DisplayEngine: cmp.Or(FormatAgentBenchEngineDisplay(fam, eng.engine.Name), eng.engine.Name, fam),
				AgentID:       norm.AgentID,
				AgentVersion:  drvInfo.Version,
				Scenario:      norm.Scenario,
				Context:       norm.Context,
				ReasoningMode: norm.ReasoningMode,
				Repeats:       norm.Repeats,
				Stage:         "queued",
				Operations:    ops,
				RunDir:        runDir,
			},
		},
		root: runDir,
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := cmp.Or(s.admitRunLocked(), pick(s.runsActiveLocked(), Conflict("run_active"), (*ApiError)(nil))); err != nil {
		return RunTask{}, err
	}
	if p := s.primaryEngineLocked(); p != nil && p.state.State != "stopped" && p.state.State != "failed" {
		return RunTask{}, Conflict("engine_active")
	}
	if s.saveAgentBenchTaskDB(s.currentWorkspaceRootLocked(), t.Task) != nil {
		return RunTask{}, Err("task_record_write_failed")
	}
	s.runs = append(s.runs, t)
	s.pub("run.state", map[string]any{"task": t.Task})
	s.signal()
	return clone(t.Task), nil
}

func mapAgentBenchProgressStage(evStage string) string {
	switch strings.TrimSpace(evStage) {
	case "starting_proxy", "calibrating", "materializing_workspace":
		return "calibrating"
	case "running_agent":
		return "running"
	case "verifying", "sealing", "analyzing":
		return "verifying"
	default:
		return ""
	}
}

func (s *Service) startAgentBenchEngineService(ctx context.Context, t *runEntry, mod registryEntry, eng registryEntry, fam string, contextTier int) (EngineState, Startup, *ApiError) {
	ops := ""
	s.withLock(func() {
		if t.Task.AgentBench != nil {
			ops = t.Task.AgentBench.Operations
		}
	})
	serveDir := filepath.Join(ops, "serve")
	if os.MkdirAll(serveDir, 0o700) != nil {
		return EngineState{}, Startup{}, Err("internal_error")
	}
	exclude := map[int]bool{}
	var startup Startup
	var engState EngineState
	var startErr *ApiError
	for attempt := range 8 {
		s.withLock(func() {
			for p := range s.occupiedPortsLocked() {
				exclude[p] = true
			}
		})
		addProcessReservedPorts(exclude)
		port, pErr := ChooseFreePortExcluding("127.0.0.1", defaultServePortStart(), exclude)
		if pErr != nil || port <= 0 {
			return EngineState{}, Startup{}, Err("engine_port_in_use")
		}
		opts := preparation.ServePrepareOptions{
			ModelPath:        mod.path,
			ContextSize:      contextTier,
			Port:             &port,
			OutDir:           serveDir,
			Formal:           false,
			SkipWritePlan:    true,
			InstallationPath: eng.installation,
		}
		if eng.installation == "" {
			if runtime.GOOS == "windows" {
				if eng.receipt == "" {
					return EngineState{}, Startup{}, Err("runtime_receipt_missing")
				}
				opts.RuntimeReceiptPath = eng.receipt
			} else {
				opts.EnginePath = eng.path
			}
		}
		plan, prepErr := runTrackedExec(s, ctx, func(c context.Context) (preparation.ServePlan, error) {
			return prepareServePlan(c, opts)
		})
		switch {
		case prepErr != nil:
			return EngineState{}, Startup{}, pick(isPreparationCancelled(ctx, prepErr), Err("cancelled"), servePrepareErrorToAPI(ctx, prepErr))
		case len(plan.Argv) == 0 || plan.Validate() != nil:
			return EngineState{}, Startup{}, Err("cli_error")
		case ctx.Err() != nil:
			return EngineState{}, Startup{}, Err("cancelled")
		}
		args := slices.Clone(plan.Argv[1:])
		startup = Startup{
			Kind:             "direct_process",
			Path:             plan.Argv[0],
			Args:             args,
			Family:           cmp.Or(plan.Family, fam),
			Adapter:          plan.Adapter,
			Local:            plan.Local,
			WorkingDirectory: plan.WorkingDirectory,
			Environment:      plan.Environment,
			Endpoint:         plan.Endpoint,
			ModelPath:        plan.ModelPath,
			ModelKind:        plan.ModelKind,
			ServedModel:      defaultServedModelForFamily(cmp.Or(plan.Family, fam), plan.ModelPath, args),
			ContextSize:      plan.ContextSize,
			WebUIDisabled:    slices.ContainsFunc(args, func(a string) bool { return a == "--no-webui" || strings.HasPrefix(a, "--no-webui=") }),
		}
		if engState, startErr = s.startFromStartup(startup, EngineOriginAgentBench, serveDir); startErr == nil || startErr.Code != "engine_port_in_use" || attempt == 7 {
			break
		}
		exclude[port] = true
	}
	if startErr != nil {
		return EngineState{}, Startup{}, startErr
	}
	readyState, waitErr := s.awaitSingleEngineReady(ctx, engState, false)
	if waitErr != nil {
		_ = s.stopEngineOnPrepFail(context.Background())
		return EngineState{}, Startup{}, waitErr
	}
	return readyState, startup, nil
}

func defaultServePortStart() int { return 48857 }

func (s *Service) executeAgentBench(t *runEntry) {
	ctx, cancel := s.beginRunCtx(t, "preparing")
	defer cancel()

	var abSnap AgentBenchTask
	s.withLock(func() {
		if t.Task.AgentBench != nil {
			abSnap = clone(*t.Task.AgentBench)
		}
	})

	setStage := func(stage string, mutate func(*AgentBenchTask)) {
		s.withLock(func() {
			if t.Task.AgentBench == nil {
				return
			}
			if stage != "" && t.Task.State != "cancelling" {
				t.Task.AgentBench.Stage = stage
			}
			if mutate != nil {
				mutate(t.Task.AgentBench)
			}
			s.state(t)
		})
	}

	finishFailed := func(state string, apiErr *ApiError) {
		s.cleanupRunDirs(t)
		s.withLock(func() {
			t.commandActive = false
			t.Task.State, t.Task.Error, t.Task.FinishedAt = state, apiErr, ptr(now())
			if t.Task.AgentBench != nil {
				t.Task.AgentBench.Stage = state
			}
			s.pruneTerminalRunsLocked()
			s.state(t)
		})
	}

	reg := s.registry()
	mod, okM := findRegistryEntry(reg.models, abSnap.Model)
	eng, okE := findRegistryEntry(reg.engines, abSnap.Engine)
	if !okM || !okE {
		finishFailed("failed", Err("not_found"))
		return
	}
	fam := resolveRegistryEngineFamily(eng)
	caps, capsOK := engine.CapabilitiesOf(fam)
	if !capsOK || !caps.SupportsAgentBench {
		finishFailed("failed", Err("engine_agent_bench_unsupported"))
		return
	}

	setStage("starting_service", nil)
	engState, startup, startErr := s.startAgentBenchEngineService(ctx, t, mod, eng, fam, abSnap.Context)
	if startErr != nil {
		st := pickStr(ctx.Err() != nil || startErr.Code == "cancelled", "cancelled", "failed")
		finishFailed(st, pick(st == "cancelled", (*ApiError)(nil), startErr))
		return
	}
	defer func() {
		_ = s.stopEngineOnPrepFail(context.Background())
	}()

	servedModel := cmp.Or(strings.TrimSpace(engState.ServedModel), strings.TrimSpace(startup.ServedModel), mod.model.Name)
	s.withLock(func() {
		t.probeEndpoint = engState.Endpoint
		t.probePID = max(0, int(engState.Pid))
	})
	exclusivity := s.startRunExclusivity(ctx, t)
	setStage("calibrating", nil)

	supportsResp := caps.SupportsNativeResponsesAPI
	opts := agentbench.RunOptions{
		RunID:                     t.Task.TaskId,
		RunDir:                    t.root,
		UpstreamBaseURL:           engState.Endpoint,
		ServedModel:               servedModel,
		ModelDisplayName:          cmp.Or(mod.model.Name, servedModel),
		EngineAdapter:             cmp.Or(fam, engState.Adapter),
		EngineRelease:             cmp.Or(eng.engine.Version, eng.engine.Name, fam),
		AgentID:                   abSnap.AgentID,
		ScenarioID:                abSnap.Scenario,
		ContextTier:               int64(abSnap.Context),
		UpstreamSupportsResponses: &supportsResp,
		ServerPID:                 max(0, int(engState.Pid)),
		OnProgress: func(ev agentbench.ProgressEvent) {
			mappedStage := mapAgentBenchProgressStage(ev.Stage)
			setStage(mappedStage, func(ab *AgentBenchTask) {
				if ev.Turn == nil {
					return
				}
				turn := ev.Turn
				if turn.TurnIndex > ab.CurrentTurn {
					ab.CurrentTurn = turn.TurnIndex
				}
				if turn.Role == proxy.TurnRolePrimary {
					if turn.PrimaryIndex > ab.PrimaryTurns {
						ab.PrimaryTurns = turn.PrimaryIndex
					} else if ab.PrimaryTurns < ab.CurrentTurn {
						ab.PrimaryTurns++
					}
				}
				if turn.PromptTokens != nil && *turn.PromptTokens > 0 {
					ab.CurrentPromptTokens = *turn.PromptTokens
					if turn.CachedTokens != nil && *turn.CachedTokens >= 0 {
						rate := min(1.0, max(0.0, float64(*turn.CachedTokens)/float64(*turn.PromptTokens)))
						ab.LastCacheHitRate = &rate
					}
				}
				if turn.TTFTMS != nil {
					v := *turn.TTFTMS
					ab.LastTTFTMS = &v
				}
				if turn.EngineTimings != nil && turn.EngineTimings.PredictedPerSecond != nil {
					v := *turn.EngineTimings.PredictedPerSecond
					ab.LastDecodeTPS = &v
				} else if turn.ClientDecodeTPS != nil {
					v := *turn.ClientDecodeTPS
					ab.LastDecodeTPS = &v
				}
				if turn.ToolCallsCount > 0 {
					ab.ToolCallsCount += turn.ToolCallsCount
				}
			})
		},
	}

	// Poll exclusivity periodically while agentbench runs.
	pollDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(fallbackTailInterval)
		defer ticker.Stop()
		for {
			select {
			case <-pollDone:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				exclusivity.poll(ctx, t)
			}
		}
	}()

	runtimeHooksMu.RLock()
	runFn := runAgentBenchFn
	runtimeHooksMu.RUnlock()
	res, runErr := runFn(ctx, opts)
	close(pollDone)

	// Stop the benchmark engine service before sealing/finalizing so resources are immediately freed.
	_ = s.stopEngineOnPrepFail(context.Background())

	var state string
	var failure *ApiError
	switch {
	case isContextCancelled(ctx, runErr) || (res != nil && res.Execution != nil && res.Execution.Cancelled):
		state = "cancelled"
	case runErr != nil:
		state, failure = "failed", &ApiError{Code: "agent_bench_failed", Message: runErr.Error()}
	case res == nil || res.ReadState != agentbench.ReadStateReadable:
		state, failure = "failed", Err("agent_bench_unreadable")
	default:
		state = "done"
	}

	ws := s.currentWorkspaceRoot()
	if res != nil && res.ReadState == agentbench.ReadStateReadable {
		if ws != "" {
			_ = s.saveAgentBenchResultDB(ws, t.Task.TaskId, *res)
			_, _ = s.withWorkspaceDB(ws, true, func(dbCtx context.Context, wdb *store.WorkspaceDB) error {
				_, bErr := analysis.BackfillAgentInteractionToStore(dbCtx, wdb, t.root, "")
				return bErr
			})
		}
		s.withLock(func() {
			if res.RunID != "" {
				t.Task.RunId = ptr(res.RunID)
			}
			if t.Task.AgentBench != nil {
				ab := t.Task.AgentBench
				if res.Model != nil && res.Model.DisplayName != "" {
					ab.DisplayModel = res.Model.DisplayName
				}
				if res.Engine != nil {
					if disp := FormatAgentBenchEngineDisplay(res.Engine.Adapter, res.Engine.Release); disp != "" && (isUnknownEngineToken(ab.DisplayEngine) || !isUnknownEngineToken(res.Engine.Release)) {
						ab.DisplayEngine = disp
					}
				}
				if res.Agent != nil && res.Agent.Version != "" {
					ab.AgentVersion = res.Agent.Version
				}
				if res.Metrics != nil {
					ab.PrimaryTurns = res.Metrics.PrimaryTurns
					ab.ToolCallsCount = res.Metrics.TotalToolCalls
					if res.Metrics.ActualContextMaxTokens != nil {
						ab.CurrentPromptTokens = *res.Metrics.ActualContextMaxTokens
					}
					ab.LastCacheHitRate = cloneValPtr(res.Metrics.CacheHitRate)
					ab.LastTTFTMS = cloneValPtr(res.Metrics.WarmTTFTP50MS)
					ab.LastDecodeTPS = cloneValPtr(res.Metrics.DecodeTPSMedian)
				}
				if res.Verification != nil && res.Verification.TotalCount > 0 {
					ab.PassedAssertions = res.Verification.PassedCount
					ab.TotalAssertions = res.Verification.TotalCount
				}
				resCopy := clone(*res)
				ab.Result = &resCopy
			}
		})
	}

	exclusivity.finish(t)
	s.cleanupRunDirs(t)
	s.withLock(func() {
		t.commandActive = false
		t.Task.State, t.Task.Error, t.Task.FinishedAt = state, failure, ptr(now())
		if t.Task.AgentBench != nil {
			t.Task.AgentBench.Stage = state
		}
		s.pruneTerminalRunsLocked()
		s.state(t)
	})
}

func (s *Service) saveAgentBenchTaskDB(wsRoot string, task RunTask) error {
	if task.TaskId == "" || strings.ContainsAny(task.TaskId, `/\:.`) {
		return os.ErrInvalid
	}
	// Persist task metadata without embedding the full Result blob into task_json.
	persisted := clone(task)
	if persisted.AgentBench != nil {
		persisted.AgentBench.Result = nil
	}
	raw, err := json.Marshal(agentBenchTaskWire{Version: 1, Task: persisted})
	if err != nil {
		return err
	}
	row := store.AgentBenchTaskRow{
		TaskID:    task.TaskId,
		State:     task.State,
		CreatedAt: task.CreatedAt,
		UpdatedAt: now(),
		TaskJSON:  string(raw),
	}
	if ab := task.AgentBench; ab != nil {
		row.Stage = ab.Stage
		row.AgentID = ab.AgentID
		row.ScenarioID = ab.Scenario
		row.ContextTier = int64(ab.Context)
		row.RunPath = ab.RunDir
	}
	ok, err := s.withWorkspaceDB(wsRoot, true, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		return wdb.UpsertAgentBenchTask(ctx, row)
	})
	return cmp.Or(err, pick(ok, error(nil), os.ErrInvalid))
}

func (s *Service) saveAgentBenchResultDB(wsRoot, taskID string, result inferyard.AgentInteractionResult) error {
	if taskID == "" || strings.ContainsAny(taskID, `/\:.`) || result.ReadState != agentbench.ReadStateReadable {
		return os.ErrInvalid
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	ok, err := s.withWorkspaceDB(wsRoot, true, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		return wdb.SaveAgentBenchResult(ctx, taskID, string(raw))
	})
	return cmp.Or(err, pick(ok, error(nil), os.ErrInvalid))
}

func (s *Service) loadPersistedAgentBenchResultFromDB(wsRoot, taskID string) (inferyard.AgentInteractionResult, bool) {
	if wsRoot == "" || taskID == "" || strings.ContainsAny(taskID, `/\:.`) {
		return inferyard.AgentInteractionResult{}, false
	}
	var res inferyard.AgentInteractionResult
	var ok bool
	_, _ = s.withWorkspaceDB(wsRoot, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		if raw, found, err := wdb.GetAgentBenchResult(ctx, taskID); err == nil && found && raw != "" {
			if parsed, pErr := inferyard.ParseAgentInteractionResult([]byte(raw)); pErr == nil && parsed.ReadState == agentbench.ReadStateReadable {
				res, ok = parsed, true
			}
		}
		return nil
	})
	return res, ok
}

func parseAgentBenchTaskRecord(id string, raw []byte, canonResults string) RunTask {
	row := RunTask{TaskId: id, Kind: "agent_bench", State: "failed", Error: Err("task_record_invalid"), AgentBench: &AgentBenchTask{Stage: "failed"}}
	wire, ok := unjson[agentBenchTaskWire](raw)
	if !ok || wire.Version != 1 || wire.Task.TaskId != id || wire.Task.Kind != "agent_bench" || wire.Task.AgentBench == nil {
		return row
	}
	v := wire.Task
	if v.AgentBench.RunDir != "" && canonResults != "" {
		if _, err := resolveUnderCanonical(canonResults, v.AgentBench.RunDir); err != nil {
			// Allow DB-backed historical records even if the run directory was cleaned up.
			if _, statErr := os.Lstat(v.AgentBench.RunDir); statErr == nil {
				return row
			}
		}
	}
	if !terminal(v.State) {
		v.State, v.Error = "failed", Err("task_interrupted")
		v.AgentBench.Stage = "failed"
	}
	return v
}

func (s *Service) AgentBenchHistory() ([]RunTask, *ApiError) {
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
	rows, seenIDs, knownDirs := []RunTask{}, map[string]bool{}, map[string]bool{}
	addRow := func(row RunTask) {
		if seenIDs[row.TaskId] {
			return
		}
		seenIDs[row.TaskId] = true
		rows = append(rows, row)
		if row.AgentBench != nil && row.AgentBench.RunDir != "" {
			knownDirs[cleanOrCanonical(row.AgentBench.RunDir)] = true
		}
	}
	_, _ = s.withWorkspaceDB(canonW, false, func(ctx context.Context, wdb *store.WorkspaceDB) error {
		if dbRows, err := wdb.ListAgentBenchTasks(ctx, store.Budget{MaxRows: 10000}); err == nil {
			for _, r := range dbRows {
				addRow(parseAgentBenchTaskRecord(r.TaskID, []byte(r.TaskJSON), canonResults))
			}
		}
		return nil
	})
	if entries, err := os.ReadDir(filepath.Join(canonW, "logs", "agent-bench-tasks")); err == nil {
		for _, ent := range entries {
			name := ent.Name()
			if ent.IsDir() || strings.HasSuffix(name, ".result.json") {
				continue
			}
			if id, ok := strings.CutSuffix(name, ".json"); ok && !seenIDs[id] {
				if raw, err := os.ReadFile(filepath.Join(canonW, "logs", "agent-bench-tasks", name)); err == nil {
					addRow(parseAgentBenchTaskRecord(id, raw, canonResults))
				}
			}
		}
	}
	// Discover any sealed agent-interaction runs on disk under results/ not yet indexed in agent_bench_tasks.
	if ents, err := os.ReadDir(canonResults); err == nil {
		for _, ent := range ents {
			if !ent.IsDir() {
				continue
			}
			dir := filepath.Join(canonResults, ent.Name())
			if knownDirs[cleanOrCanonical(dir)] {
				continue
			}
			mRaw, mErr := os.ReadFile(filepath.Join(dir, "manifest.json"))
			if mErr != nil || str(text(document(mRaw)["kind"])) != agentbench.ManifestKind {
				continue
			}
			runtimeHooksMu.RLock()
			analyzeFn := analyzeAgentBenchFn
			runtimeHooksMu.RUnlock()
			res, aErr := analyzeFn(dir)
			if aErr != nil || res == nil || res.ReadState != agentbench.ReadStateReadable {
				continue
			}
			dirSum := sha256.Sum256([]byte(dir))
			tid := cmp.Or(res.RunID, fmt.Sprintf("agent%x", dirSum[:12]))
			if seenIDs[tid] {
				continue
			}
			ab := &AgentBenchTask{
				Stage:  "done",
				RunDir: dir,
				Result: res,
			}
			if res.Model != nil {
				ab.DisplayModel, ab.Model = res.Model.DisplayName, res.Model.DisplayName
			}
			if res.Engine != nil {
				ab.Engine = strings.TrimSpace(res.Engine.Adapter)
				ab.DisplayEngine = FormatAgentBenchEngineDisplay(res.Engine.Adapter, res.Engine.Release)
			}
			if res.Agent != nil {
				ab.AgentID, ab.AgentVersion = res.Agent.ID, res.Agent.Version
			}
			if res.Scenario != nil {
				ab.Scenario, ab.Context = res.Scenario.ID, int(res.Scenario.ContextTier)
			}
			if res.Metrics != nil {
				ab.PrimaryTurns = res.Metrics.PrimaryTurns
				ab.ToolCallsCount = res.Metrics.TotalToolCalls
				ab.LastCacheHitRate = cloneValPtr(res.Metrics.CacheHitRate)
				ab.LastTTFTMS = cloneValPtr(res.Metrics.WarmTTFTP50MS)
				ab.LastDecodeTPS = cloneValPtr(res.Metrics.DecodeTPSMedian)
			}
			if res.Verification != nil && res.Verification.TotalCount > 0 {
				ab.PassedAssertions = res.Verification.PassedCount
				ab.TotalAssertions = res.Verification.TotalCount
			}
			addRow(RunTask{
				TaskId:       tid,
				Kind:         "agent_bench",
				State:        "done",
				ModelName:    ab.DisplayModel,
				EngineName:   ab.DisplayEngine,
				EngineFamily: ab.Engine,
				RunId:        ptr(res.RunID),
				RunPath:      ptr(dir),
				CreatedAt:    cmp.Or(res.StartedAt, res.FinishedAt),
				StartedAt:    optStrPtr(res.StartedAt),
				FinishedAt:   optStrPtr(res.FinishedAt),
				AgentBench:   ab,
			})
		}
	}
	for _, t := range s.RunTasks() {
		if t.AgentBench == nil {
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

func (s *Service) ReadAgentBench(ctx context.Context, id string) (inferyard.AgentInteractionResult, *ApiError) {
	rows, e := s.AgentBenchHistory()
	if e != nil {
		return inferyard.AgentInteractionResult{}, e
	}
	i := slices.IndexFunc(rows, func(t RunTask) bool { return t.TaskId == id })
	switch {
	case i < 0:
		return inferyard.AgentInteractionResult{}, Err("not_found")
	case !terminal(rows[i].State):
		return inferyard.AgentInteractionResult{}, Conflict("run_active")
	}
	return s.readAgentBench(ctx, rows[i].TaskId, rows[i].AgentBench)
}

func (s *Service) readAgentBench(ctx context.Context, taskID string, task *AgentBenchTask) (inferyard.AgentInteractionResult, *ApiError) {
	if ctx != nil && ctx.Err() != nil {
		return inferyard.AgentInteractionResult{}, Err("cancelled")
	}
	if task == nil {
		return inferyard.AgentInteractionResult{}, Err("agent_bench_unreadable")
	}
	u := s.userSettings()
	w, results := workspaceRoot(u), s.resultsRoot(u)
	if task.RunDir != "" && results != nil {
		if path, err := Resolve(*results, task.RunDir); err == nil {
			if _, statErr := os.Stat(filepath.Join(path, "manifest.json")); statErr == nil {
				runtimeHooksMu.RLock()
				analyzeFn := analyzeAgentBenchFn
				runtimeHooksMu.RUnlock()
				res, aErr := analyzeFn(path)
				if aErr == nil && res != nil && res.ReadState == agentbench.ReadStateReadable {
					if w != nil && taskID != "" {
						_ = s.saveAgentBenchResultDB(*w, taskID, *res)
					}
					return *res, nil
				}
			}
		}
	}
	if w != nil && taskID != "" {
		if persisted, ok := s.loadPersistedAgentBenchResultFromDB(*w, taskID); ok {
			return persisted, nil
		}
	}
	if task.Result != nil && task.Result.ReadState == agentbench.ReadStateReadable {
		return clone(*task.Result), nil
	}
	return inferyard.AgentInteractionResult{}, Err("agent_bench_unreadable")
}

func readAgentTurnsFromDir(runDir string) ([]proxy.TurnRecord, error) {
	p, err := evidence.LocalFile(runDir, "turns.jsonl")
	if err != nil {
		return nil, err
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []proxy.TurnRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec proxy.TurnRecord
		if json.Unmarshal([]byte(line), &rec) == nil {
			out = append(out, rec)
		}
	}
	return out, sc.Err()
}

func (s *Service) ReadAgentBenchTurns(ctx context.Context, id string) ([]proxy.TurnRecord, *ApiError) {
	if ctx != nil && ctx.Err() != nil {
		return nil, Err("cancelled")
	}
	rows, e := s.AgentBenchHistory()
	if e != nil {
		return nil, e
	}
	i := slices.IndexFunc(rows, func(t RunTask) bool { return t.TaskId == id })
	if i < 0 {
		return nil, Err("not_found")
	}
	ab := rows[i].AgentBench
	if ab == nil || ab.RunDir == "" {
		return []proxy.TurnRecord{}, nil
	}
	results := s.resultsRoot(s.userSettings())
	if results == nil {
		return []proxy.TurnRecord{}, nil
	}
	path, err := Resolve(*results, ab.RunDir)
	if err != nil {
		return []proxy.TurnRecord{}, nil
	}
	turns, rErr := readAgentTurnsFromDir(path)
	if rErr != nil {
		return []proxy.TurnRecord{}, nil
	}
	return turns, nil
}

func (s *Service) StartNodeAgentBench(ctx context.Context, nodeID string, req StartAgentBenchRequest) (RunTask, *ApiError) {
	if isLocalNode(nodeID) {
		return s.StartAgentBench(req)
	}
	norm, apiErr := normalizeAgentBenchRequestWithScope(req, false)
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	if s.nodes == nil || !validNodeID(nodeID) {
		return RunTask{}, Err("invalid_request")
	}
	if apiErr := s.nodeSweepGuard(ctx, nodeID); apiErr != nil {
		return RunTask{}, apiErr
	}
	snap, apiErr := s.Node(nodeID)
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	mp, mn, ep, en, fam, inst, rcpt, apiErr := resolveRemoteServiceAssets(snap, StandaloneStartRequest{Model: norm.Model, Engine: norm.Engine, ContextSize: int64(norm.Context)})
	if apiErr != nil {
		return RunTask{}, apiErr
	}
	canonicalFam := engine.CanonicalID(cmp.Or(fam, pickStr(inst == "", "llama-cpp", "")))
	if caps, ok := engine.CapabilitiesOf(canonicalFam); !ok || !caps.SupportsAgentBench {
		return RunTask{}, Err("engine_agent_bench_unsupported")
	}
	params := map[string]any{
		"action":         "agent_bench",
		"model_path":     mp,
		"model_name":     mn,
		"engine_path":    ep,
		"engine_name":    en,
		"engine_family":  canonicalFam,
		"agent_id":       norm.AgentID,
		"context_tier":   norm.Context,
		"scenario":       norm.Scenario,
		"reasoning_mode": norm.ReasoningMode,
		"repeats":        norm.Repeats,
	}
	if inst != "" {
		params["installation"] = inst
	}
	if rcpt != "" {
		params["runtime_receipt"] = rcpt
	}
	job, err := callNodeDecode(s, ctx, nodeID, remote.MethodAgentBenchStart, params, decodeRemoteJob)
	if err != nil {
		return RunTask{}, err
	}
	s.nodes.publishJobUpdates(nodeID, job)
	return job.Task, nil
}

func (s *Service) ReadNodeAgentBench(ctx context.Context, nodeID, taskID string) (inferyard.AgentInteractionResult, *ApiError) {
	if isLocalNode(nodeID) {
		return s.ReadAgentBench(ctx, taskID)
	}
	if !validNodeID(nodeID) || !validRemoteCacheID(taskID) {
		return inferyard.AgentInteractionResult{}, Err("invalid_request")
	}
	kvKey := "remote_agent_bench:" + nodeID + "/" + taskID
	if cachedStr, ok := s.getStudioKV(kvKey); ok && cachedStr != "" {
		if parsed, err := inferyard.ParseAgentInteractionResult([]byte(cachedStr)); err == nil {
			return parsed, nil
		}
	}
	if s.nodes == nil {
		return inferyard.AgentInteractionResult{}, Err("not_found")
	}
	var raw json.RawMessage
	if err := s.nodes.call(ctx, nodeID, remote.MethodAgentBenchRead, map[string]any{"job_id": taskID}, &raw); err != nil {
		return inferyard.AgentInteractionResult{}, err
	}
	resRaw := raw
	var env remoteAgentBenchReadEnvelope
	if json.Unmarshal(raw, &env) == nil && len(env.Result) > 0 && string(env.Result) != "null" {
		resRaw = env.Result
		if len(env.Turns) > 0 {
			if tb, mErr := json.Marshal(env.Turns); mErr == nil {
				s.setStudioKV("remote_agent_bench_turns:"+nodeID+"/"+taskID, string(tb), "")
			}
		}
	}
	parsed, err := inferyard.ParseAgentInteractionResult(resRaw)
	if err != nil {
		return inferyard.AgentInteractionResult{}, Err("agent_bench_unreadable")
	}
	s.setStudioKV(kvKey, string(resRaw), "")
	return parsed, nil
}

func (s *Service) ReadNodeAgentBenchTurns(ctx context.Context, nodeID, taskID string) ([]proxy.TurnRecord, *ApiError) {
	if isLocalNode(nodeID) {
		return s.ReadAgentBenchTurns(ctx, taskID)
	}
	if !validNodeID(nodeID) || !validRemoteCacheID(taskID) {
		return nil, Err("invalid_request")
	}
	kvKey := "remote_agent_bench_turns:" + nodeID + "/" + taskID
	if cachedStr, ok := s.getStudioKV(kvKey); ok && cachedStr != "" {
		var turns []proxy.TurnRecord
		if json.Unmarshal([]byte(cachedStr), &turns) == nil {
			return turns, nil
		}
	}
	return []proxy.TurnRecord{}, nil
}

// LocalizeAgentBenchFailure translates known agent-bench error codes into localized messages.
func LocalizeAgentBenchFailure(code string) string {
	switch strings.TrimSpace(code) {
	case "agent_driver_unavailable":
		return l10n.TR("core.agent_bench.err.driver_unavailable")
	case "agent_driver_unsupported":
		return l10n.TR("core.agent_bench.err.driver_unsupported")
	case "context_unsupported", "model_context_unsupported":
		return l10n.TR("core.agent_bench.err.context_unsupported")
	case "engine_agent_bench_unsupported":
		return l10n.TR("core.agent_bench.err.engine_unsupported")
	default:
		return ""
	}
}
