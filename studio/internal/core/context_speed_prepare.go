package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"time"

	iyconfig "inferyard/internal/config"
	"inferyard/internal/preparation"
	"inferyard/studio/internal/inferyard"
)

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

func applySpeedFailureMessage(failure *ApiError) *ApiError {
	if failure == nil {
		return nil
	}
	for _, reason := range failure.Limitations {
		if message := speedFailureMessage(reason); message != "" {
			failure.Message = message
			return failure
		}
	}
	if reason, _ := failure.Details["reason"].(string); reason != "" {
		if message := speedFailureMessage(reason); message != "" {
			failure.Message = message
		}
	}
	return failure
}

func (s *Service) speedCreateCandidate(ctx context.Context, req StartContextSpeedRequest, model, candidate, results string) (map[string]any, *ApiError) {
	if ctx != nil && ctx.Err() != nil {
		return nil, Err("cancelled")
	}
	if e := s.validateSpeedOutPath(candidate); e != nil {
		return nil, e
	}
	engPath, receiptPath, e := s.resolveCommunityEngineLocator(req.Engine, runtime.GOOS)
	if e != nil {
		return nil, e
	}
	ctxSize := req.Context
	opts := preparation.CreateCandidateOptions{
		Profile:        "context-speed",
		ContextSize:    &ctxSize,
		Model:          model,
		Engine:         engPath,
		RuntimeReceipt: receiptPath,
		Bundle:         inferyard.ContextSpeedBundleID,
		Results:        results,
		Out:            candidate,
	}
	created, err := s.runPreparation(ctx, func(callCtx context.Context) (map[string]any, error) {
		return createCandidate(callCtx, opts)
	})
	if err != nil {
		return nil, applySpeedFailureMessage(preparationErrorToAPI(ctx, err))
	}
	if ctx != nil && ctx.Err() != nil {
		return nil, Err("cancelled")
	}
	return created, nil
}

func (s *Service) speedStartupFromCreate(created map[string]any, candidate string) (Startup, *ApiError) {
	if rawDesc, ok := created["description"]; ok && rawDesc != nil {
		encoded, err := json.Marshal(rawDesc)
		if err != nil {
			return Startup{}, Err("cli_error")
		}
		desc, descErr := inferyard.ParseCandidateDescriptionDetails(encoded)
		if descErr != nil {
			return Startup{}, Err("cli_error")
		}
		return startupFromDescription(desc), nil
	}
	return s.Startup(candidate)
}

func (s *Service) pickFreeSpeedStartupPort(startup Startup, exclude map[int]bool) Startup {
	host, curPort, vErr := validateStartup(startup)
	if vErr != nil || curPort <= 0 {
		return startup
	}
	s.mu.Lock()
	for p := range s.occupiedPortsLocked() {
		exclude[p] = true
	}
	s.mu.Unlock()
	addProcessReservedPorts(exclude)
	if freePort, pErr := ChooseFreePortExcluding(host, curPort, exclude); pErr == nil && freePort > 0 && freePort != curPort {
		if rewritten, ok := rewriteStartupPort(startup, freePort); ok {
			return rewritten
		}
	}
	return startup
}

func (s *Service) startSpeedEngine(ctx context.Context, startup Startup, candidate string) (EngineState, bool, *ApiError) {
	var engine EngineState
	var e *ApiError
	exclude := map[int]bool{}
	for attempt := range 8 {
		startup = s.pickFreeSpeedStartupPort(startup, exclude)
		engine, e = s.startFromStartup(startup, EngineOriginContextSpeed, candidate)
		if e == nil || e.Code != "engine_port_in_use" || attempt == 7 {
			break
		}
		if _, failedPort, vErr := validateStartup(startup); vErr == nil && failedPort > 0 {
			exclude[failedPort] = true
		}
	}
	if e != nil {
		return EngineState{}, false, e
	}
	engine, e = s.awaitSingleEngineReady(ctx, engine, false)
	return engine, true, e
}

func (s *Service) speedBindService(ctx context.Context, candidate, bound string, engine EngineState) *ApiError {
	if ctx != nil && ctx.Err() != nil {
		return Err("cancelled")
	}
	if e := s.validateSpeedOutPath(bound); e != nil {
		return e
	}
	opts, e := buildBindServiceOptions(filepath.Join(candidate, "candidate.toml"), bound, engine.Pid, engine.Endpoint)
	if e != nil {
		return e
	}
	if _, err := s.runPreparation(ctx, func(callCtx context.Context) (map[string]any, error) {
		return bindService(callCtx, opts)
	}); err != nil {
		return applySpeedFailureMessage(preparationErrorToAPI(ctx, err))
	}
	if ctx != nil && ctx.Err() != nil {
		return Err("cancelled")
	}
	return nil
}

func (s *Service) planContextSpeed(ctx context.Context, t *runEntry, ops, bound string) (SpeedPlanRef, *ApiError) {
	s.speedStage(t, "planning")
	if ctx != nil && ctx.Err() != nil {
		return SpeedPlanRef{}, Err("cancelled")
	}
	planRoot := filepath.Join(ops, "plans", "selected")
	if _, err := Resolve(ops, planRoot); err != nil {
		return SpeedPlanRef{}, Err("invalid_request")
	}
	if e := s.validateSpeedOutPath(planRoot); e != nil {
		return SpeedPlanRef{}, e
	}
	if err := os.MkdirAll(filepath.Dir(planRoot), 0o700); err != nil {
		return SpeedPlanRef{}, Err("internal_error")
	}
	opts := iyconfig.ContextSpeedPlanOptions{
		ConfigPath: filepath.Join(bound, "config.toml"),
		OutDir:     planRoot,
	}
	if _, err := s.runPreparation(ctx, func(_ context.Context) (map[string]any, error) {
		return getWriteContextSpeedPlan()(opts)
	}); err != nil {
		return SpeedPlanRef{}, applySpeedFailureMessage(preparationErrorToAPI(ctx, err))
	}
	if ctx != nil && ctx.Err() != nil {
		return SpeedPlanRef{}, Err("cancelled")
	}
	return readSpeedPlan(filepath.Join(planRoot, "plan.json"))
}

func (s *Service) prepareContextSpeed(ctx context.Context, t *runEntry, req StartContextSpeedRequest) (failure *ApiError) {
	ownedStarted := false
	opsCreated := false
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
	for _, dir := range []string{filepath.Dir(candidate), filepath.Dir(bound)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return Err("internal_error")
		}
	}
	created, e := s.speedCreateCandidate(ctx, req, model, candidate, t.root)
	if e != nil {
		return e
	}
	s.speedStage(t, "binding")
	startup, e := s.speedStartupFromCreate(created, candidate)
	if e != nil {
		return e
	}
	engine, started, e := s.startSpeedEngine(ctx, startup, candidate)
	ownedStarted = started
	if e != nil {
		return e
	}
	if e := s.speedBindService(ctx, candidate, bound, engine); e != nil {
		return e
	}
	plan, e := s.planContextSpeed(ctx, t, ops, bound)
	if e != nil {
		return e
	}
	if _, err := os.Lstat(t.root); !os.IsNotExist(err) {
		return Conflict("output_exists")
	}
	s.recordPreparedSpeedPlan(t, engine, plan)
	return nil
}

func (s *Service) recordPreparedSpeedPlan(t *runEntry, engine EngineState, plan SpeedPlanRef) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t.probeEndpoint = engine.Endpoint
	if engine.Pid > 0 {
		t.probePID = int(engine.Pid)
	}
	t.Task.ContextSpeed.Plan = &plan
	t.Task.ContextSpeed.Batch = &SpeedBatchRef{Path: t.root, Runs: []inferyard.SpeedRunRef{}}
}
