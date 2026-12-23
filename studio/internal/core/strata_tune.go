package core

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"inferyard/internal/config"
	"inferyard/internal/engine"
	"inferyard/internal/engines"
	"inferyard/internal/preparation"
	"inferyard/internal/tuning"
	"inferyard/studio/internal/l10n"
)

const (
	StrataTuneStateRunning      = "running"
	StrataTuneStateBenchmarking = "benchmarking"
	StrataTuneStateDone         = "done"
	StrataTuneStateFailed       = "failed"
	StrataTuneStateCancelled    = "cancelled"
)

// StrataAutoTuneRequest starts a local native auto-tune job (Strata or Splash).
type StrataAutoTuneRequest struct {
	NodeID                string                   `json:"node_id,omitempty"`
	Engine                string                   `json:"engine"`
	Model                 string                   `json:"model"`
	ContextSize           int64                    `json:"context_size,omitempty"`
	Options               tuning.StrataTuneOptions `json:"options"`
	AllowLossy            bool                     `json:"allow_lossy,omitempty"`
	AutoBenchmark         bool                     `json:"auto_benchmark"`
	Bundle                string                   `json:"bundle,omitempty"`
	ReasoningMode         string                   `json:"reasoning_mode,omitempty"`
	StopRunningServices   bool                     `json:"stop_running_services,omitempty"`
	ConfirmedStopServices []string                 `json:"confirmed_stop_services,omitempty"`
}

// StrataAutoTuneJob captures the live and final state of a native auto-tune run.
type StrataAutoTuneJob struct {
	ID              string                    `json:"id"`
	State           string                    `json:"state"` // running | benchmarking | done | failed | cancelled
	Engine          string                    `json:"engine"`
	Family          string                    `json:"family,omitempty"`
	Model           string                    `json:"model"`
	ContextSize     int64                     `json:"context_size"`
	Options         tuning.StrataTuneOptions  `json:"options"`
	Bundle          string                    `json:"bundle,omitempty"`
	ReasoningMode   string                    `json:"reasoning_mode,omitempty"`
	AutoBenchmark   bool                      `json:"auto_benchmark"`
	Plan            *tuning.StrataTunePlan    `json:"plan,omitempty"`
	Progress        tuning.StrataTuneProgress `json:"progress"`
	Result          *tuning.StrataTuneResult  `json:"result,omitempty"`
	TunedConfigPath string                    `json:"tuned_config_path,omitempty"`
	RunID           string                    `json:"run_id,omitempty"`
	RunPath         string                    `json:"run_path,omitempty"`
	ReportPath      string                    `json:"report_path,omitempty"`
	Metrics         *ReportCompareMetrics     `json:"metrics,omitempty"`
	Error           string                    `json:"error,omitempty"`
	StartedAt       string                    `json:"started_at,omitempty"`
	FinishedAt      string                    `json:"finished_at,omitempty"`
}

// StrataAutoTuneHooks allows unit tests to stub native auto-tune subprocess and benchmark steps.
type StrataAutoTuneHooks struct {
	ResolveBaseConfig  func(ctx context.Context, inst map[string]any, modelPath string, contextSize int64, outDir string) (string, int64, error)
	PlanTune           func(ctx context.Context, inst map[string]any, configPath string, opts tuning.StrataTuneOptions) (tuning.StrataTunePlan, error)
	RunTune            func(ctx context.Context, inst map[string]any, configPath string, opts tuning.StrataTuneOptions, onProgress func(tuning.StrataTuneProgress)) (tuning.StrataTuneResult, error)
	PlanSplash         func(ctx context.Context, req tuning.SplashTuneRequest) (tuning.AutoTunePlan, error)
	RunSplash          func(ctx context.Context, req tuning.SplashTuneRequest, onProgress func(tuning.AutoTuneProgress)) (tuning.AutoTuneResult, error)
	WriteTunedConfig   func(ctx context.Context, baseConfigPath, outPath string, overlay tuning.StrataTuneOverlay) (string, error)
	RunFormalBenchmark func(ctx context.Context, job StrataAutoTuneJob) (runID, runPath, reportPath string, metrics *ReportCompareMetrics, err *ApiError)
}

func cloneStrataTuneOverlay(ov *tuning.StrataTuneOverlay) *tuning.StrataTuneOverlay {
	if ov == nil {
		return nil
	}
	cp := *ov
	cp.GainPct, cp.BaseDecodeTokS, cp.ChosenDecodeTokS = cloneValPtr(ov.GainPct), cloneValPtr(ov.BaseDecodeTokS), cloneValPtr(ov.ChosenDecodeTokS)
	cp.Args, cp.Env, cp.PerRequest = maps.Clone(ov.Args), maps.Clone(ov.Env), maps.Clone(ov.PerRequest)
	return &cp
}

func IsStrataTuneImproved(outcome string) bool { return outcome == "tuned" || outcome == "improved" }
func IsStrataTuneDefaultConfirmed(outcome string) bool {
	return outcome == "no_gain" || outcome == "default_confirmed"
}
func IsStrataTuneBenchmarkable(res *tuning.StrataTuneResult) bool {
	return res != nil && res.Supported && (IsStrataTuneImproved(res.Outcome) || IsStrataTuneDefaultConfirmed(res.Outcome))
}

func (s *Service) SetTestStrataAutoTuneHooks(hooks *StrataAutoTuneHooks) func() {
	prev := withMu(&s.mu, func() *StrataAutoTuneHooks { p := s.strataTuneHooks; s.strataTuneHooks = hooks; return p })
	return func() { s.withLock(func() { s.strataTuneHooks = prev }) }
}

func (s *Service) strataAutoTuneHooksSnapshot() StrataAutoTuneHooks {
	return withMu(&s.mu, func() StrataAutoTuneHooks {
		if s.strataTuneHooks != nil {
			return *s.strataTuneHooks
		}
		return StrataAutoTuneHooks{}
	})
}
func (s *Service) autoTuneJobFamily(job StrataAutoTuneJob) string {
	if f := strings.TrimSpace(job.Family); f != "" {
		return f
	}
	if eng, ok := findRegistryEntry(s.registry().engines, strings.TrimSpace(job.Engine)); ok {
		return s.resolveEngineFamilyFast(&eng)
	}
	return ""
}

func (s *Service) resolveNativeAutoTuneAssets(engineName, modelRef string) (map[string]any, string, engine.AutoTuneSpec, string, string, int64, *ApiError) {
	reg := s.registry()
	eng, okE := findRegistryEntry(reg.engines, strings.TrimSpace(engineName))
	if !okE {
		return nil, "", engine.AutoTuneSpec{}, "", "", 0, Err("not_found")
	}
	fam := s.resolveEngineFamilyFast(&eng)
	spec, okSpec := engine.AutoTuneSpecOf(fam)
	if !okSpec || !spec.Supported {
		return nil, "", engine.AutoTuneSpec{}, "", "", 0, Err("sweep_engine_unsupported")
	}
	exePath := cmp.Or(eng.path, eng.engine.Path)
	inst := map[string]any{"family": fam, "executable": exePath, "working_directory": filepath.Dir(exePath)}
	if strings.TrimSpace(eng.installation) != "" {
		loaded, err := engines.ReadInstallation(eng.installation)
		if err != nil {
			return nil, "", engine.AutoTuneSpec{}, "", "", 0, apiErrorWithDetail("not_found", err.Error())
		}
		if spec.UsesOverlayConfig {
			inst = config.WithStrataComponentsEnvironment(loaded)
		} else {
			inst = loaded
			if exe, _ := inst["executable"].(string); strings.TrimSpace(exe) == "" {
				inst["executable"] = exePath
			}
			if wd, _ := inst["working_directory"].(string); strings.TrimSpace(wd) == "" && exePath != "" {
				inst["working_directory"] = filepath.Dir(exePath)
			}
		}
	}
	trimmed := strings.TrimSpace(modelRef)
	if mod, okM := findRegistryEntry(reg.models, trimmed); okM {
		if !mod.model.Available {
			return nil, "", engine.AutoTuneSpec{}, "", "", 0, Err("model_unavailable")
		}
		ctxSz := pick(mod.model.ContextLength != nil && *mod.model.ContextLength > 0 && *mod.model.ContextLength < 8192, int64Val(mod.model.ContextLength), int64(8192))
		return inst, fam, spec, cmp.Or(mod.path, mod.model.Path), mod.model.Name, ctxSz, nil
	}
	if _, err := os.Stat(trimmed); trimmed != "" && err == nil {
		return inst, fam, spec, trimmed, filepath.Base(trimmed), 8192, nil
	}
	return nil, "", engine.AutoTuneSpec{}, "", "", 0, Err("not_found")
}

func buildSplashTuneRequest(inst map[string]any, modelPath, servedModel string, contextSize int64, opts tuning.StrataTuneOptions) tuning.SplashTuneRequest {
	exe, _ := inst["executable"].(string)
	wd, _ := inst["working_directory"].(string)
	if strings.TrimSpace(wd) == "" && strings.TrimSpace(exe) != "" {
		wd = filepath.Dir(exe)
	}
	return tuning.SplashTuneRequest{
		Executable:  strings.TrimSpace(exe),
		WorkingDir:  strings.TrimSpace(wd),
		ModelPath:   modelPath,
		ServedModel: servedModel,
		ContextSize: int(cmp.Or(contextSize, int64(8192))),
		Options:     opts,
	}
}

func defaultResolveStrataBaseConfig(ctx context.Context, inst map[string]any, modelPath string, contextSize int64, outDir string) (string, int64, error) {
	ctxPtr := pick(contextSize > 0, ptr(int(contextSize)), (*int)(nil))
	resolved, err := preparation.ResolveStrataModel(preparation.PolystrataResolveOptions{
		Ctx: ctx, Installation: inst, ModelInput: modelPath, OutDir: outDir,
		ContextSize: ctxPtr, IncludeVision: preparation.BoolPtr(false),
	})
	if err != nil {
		return "", 0, err
	}
	cfgPath := resolved.ConfigPath
	if resolved.DerivedConfig != nil {
		cfgPath = filepath.Join(outDir, "strata-base.json")
		raw, mErr := json.MarshalIndent(resolved.DerivedConfig, "", "  ")
		if mErr != nil || os.WriteFile(cfgPath, append(raw, '\n'), 0o600) != nil {
			return "", 0, cmp.Or(mErr, errors.New("write base strata config failed"))
		}
	}
	return cfgPath, int64(cmp.Or(resolved.ContextSize, int(contextSize), 8192)), nil
}

// PlanStrataAutoTune inspects native auto-tune options for Strata or Splash.
func (s *Service) PlanStrataAutoTune(ctx context.Context, engineName, modelPath string, contextSize int64, opts tuning.StrataTuneOptions) (tuning.StrataTunePlan, *ApiError) {
	if ctx = cmp.Or[context.Context](ctx, s.ctx, context.Background()); ctx.Err() != nil {
		return tuning.StrataTunePlan{}, Err("cancelled")
	}
	inst, _, spec, resolvedPath, modelName, defaultCtx, apiErr := s.resolveNativeAutoTuneAssets(engineName, modelPath)
	if apiErr != nil {
		return tuning.StrataTunePlan{}, apiErr
	}
	hooks := s.strataAutoTuneHooksSnapshot()
	effectiveCtx := cmp.Or(contextSize, defaultCtx, int64(8192))
	if !spec.UsesOverlayConfig {
		req := buildSplashTuneRequest(inst, resolvedPath, modelName, effectiveCtx, opts)
		planFn := pick(hooks.PlanSplash != nil, hooks.PlanSplash, tuning.PlanSplashTune)
		plan, err := planFn(ctx, req)
		if err != nil {
			return tuning.StrataTunePlan{}, pick(ctx.Err() != nil || errors.Is(err, context.Canceled), Err("cancelled"), apiErrorWithDetail("strata_tune_plan_failed", err.Error()))
		}
		return plan, nil
	}
	tmpDir, err := os.MkdirTemp("", "inferyard-strata-plan-*")
	if err != nil {
		return tuning.StrataTunePlan{}, Err("io_error")
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	resolveFn := pick(hooks.ResolveBaseConfig != nil, hooks.ResolveBaseConfig, defaultResolveStrataBaseConfig)
	baseCfg, _, err := resolveFn(ctx, inst, resolvedPath, effectiveCtx, tmpDir)
	if err != nil {
		return tuning.StrataTunePlan{}, pick(ctx.Err() != nil, Err("cancelled"), apiErrorWithDetail("strata_tune_plan_failed", err.Error()))
	}
	planFn := pick(hooks.PlanTune != nil, hooks.PlanTune, tuning.PlanStrataTune)
	plan, err := planFn(ctx, inst, baseCfg, opts)
	if err != nil {
		return tuning.StrataTunePlan{}, pick(ctx.Err() != nil || errors.Is(err, context.Canceled), Err("cancelled"), apiErrorWithDetail("strata_tune_plan_failed", err.Error()))
	}
	return plan, nil
}
func (s *Service) StrataAutoTuneJobState() *StrataAutoTuneJob {
	if s == nil {
		return nil
	}
	return withMu(&s.mu, func() *StrataAutoTuneJob {
		return pick(s.strataTuneJob != nil, func() *StrataAutoTuneJob { cp := clone(*s.strataTuneJob); return &cp }, func() *StrataAutoTuneJob { return nil })()
	})
}
func (s *Service) publishStrataTuneJobLocked() {
	if s.strataTuneJob != nil {
		cp := clone(*s.strataTuneJob)
		s.pub("strata_tune.updated", map[string]any{"job": &cp})
	}
}
func (s *Service) claimStrataTuneSlot(ctx context.Context, jobID string, stopRunning bool, confirmedStop []string, validateLocked func() (string, *ApiError)) (string, context.Context, context.CancelFunc, chan struct{}, *ApiError) {
	jobCtx, cancel := context.WithCancel(cmp.Or[context.Context](s.ctx, context.Background()))
	done := make(chan struct{})
	claimErr := withMu(&s.mu, func() *ApiError {
		switch {
		case s.closing:
			return Err("service_closing")
		case s.activeSweep != "" || s.activeStrataTuneID != "":
			return Conflict("sweep_active")
		case s.runsActiveLocked():
			return Err("run_active")
		case len(s.orphanedServices) > 0:
			return Err("engine_orphaned")
		}
		if validateLocked != nil {
			if id, err := validateLocked(); err != nil {
				return err
			} else if id != "" {
				jobID = id
			}
		}
		if busy := s.sweepBusyServicesLocked(); len(busy) > 0 && (!stopRunning || (len(confirmedStop) > 0 && slices.ContainsFunc(busy, func(b string) bool { return !slices.Contains(confirmedStop, b) }))) {
			return sweepServicesRunningErr(busy)
		}
		s.activeStrataTuneID, s.strataTuneCancel, s.strataTuneDone = jobID, cancel, done
		return nil
	})
	if claimErr != nil {
		cancel()
		return "", nil, nil, nil, claimErr
	}
	if stopRunning {
		if err := s.stopActiveServicesAndWait(ctx, jobID); err != nil {
			s.releaseStrataTuneClaim(jobID, cancel, done)
			return "", nil, nil, nil, err
		}
		if rem := withMu(&s.mu, s.sweepBusyServicesLocked); len(rem) > 0 {
			s.releaseStrataTuneClaim(jobID, cancel, done)
			return "", nil, nil, nil, sweepServicesRunningErr(rem)
		}
	}
	return jobID, jobCtx, cancel, done, nil
}
func (s *Service) releaseStrataTuneClaim(jobID string, cancel context.CancelFunc, done chan struct{}) {
	s.withLock(func() {
		if s.activeStrataTuneID == jobID {
			s.activeStrataTuneID, s.strataTuneCancel = "", nil
		}
	})
	if cancel != nil {
		cancel()
	}
	if done != nil {
		close(done)
	}
}
func (s *Service) updateStrataTuneJob(jobID string, mutate func(*StrataAutoTuneJob)) {
	s.withLock(func() {
		if s.strataTuneJob != nil && s.strataTuneJob.ID == jobID {
			mutate(s.strataTuneJob)
			s.publishStrataTuneJobLocked()
		}
	})
}
func (s *Service) finishStrataTuneJob(jobID, state, errMsg string) {
	s.updateStrataTuneJob(jobID, func(j *StrataAutoTuneJob) { j.State, j.Error, j.FinishedAt = state, errMsg, now() })
}
func (s *Service) StartStrataAutoTune(ctx context.Context, req StrataAutoTuneRequest) (StrataAutoTuneJob, *ApiError) {
	if ctx = cmp.Or[context.Context](ctx, s.ctx, context.Background()); ctx.Err() != nil {
		return StrataAutoTuneJob{}, Err("cancelled")
	}
	if !isLocalNode(req.NodeID) {
		fam := ""
		if eng, okE := findRegistryEntry(s.registry().engines, strings.TrimSpace(req.Engine)); okE {
			fam = s.resolveEngineFamilyFast(&eng)
		}
		disp := cmp.Or(engine.DisplayName(fam), "Auto-Tune")
		return StrataAutoTuneJob{}, &ApiError{Code: "strata_tune_local_only", Message: l10n.TRf("sweep.strata.err.local_only", "engine", disp)}
	}
	inst, fam, spec, modelPath, modelName, defaultCtx, apiErr := s.resolveNativeAutoTuneAssets(req.Engine, req.Model)
	if apiErr != nil {
		return StrataAutoTuneJob{}, apiErr
	}
	jobID, jobCtx, cancel, done, claimErr := s.claimStrataTuneSlot(ctx, cmp.Or(fam, "strata")+"-tune-"+uuid()[:8], req.StopRunningServices, req.ConfirmedStopServices, nil)
	if claimErr != nil {
		return StrataAutoTuneJob{}, claimErr
	}
	opts := req.Options
	opts.AllowLossy = opts.AllowLossy || req.AllowLossy
	job := StrataAutoTuneJob{
		ID: jobID, State: StrataTuneStateRunning, Engine: strings.TrimSpace(req.Engine), Family: fam,
		Model: cmp.Or(modelName, strings.TrimSpace(req.Model)), ContextSize: cmp.Or(req.ContextSize, defaultCtx, int64(8192)),
		Options: opts, Bundle: cmp.Or(strings.TrimSpace(req.Bundle), SweepBundle),
		ReasoningMode: cmp.Or(strings.TrimSpace(req.ReasoningMode), s.ReasoningMode()),
		AutoBenchmark: req.AutoBenchmark, StartedAt: now(),
	}
	s.withLock(func() { cp := clone(job); s.strataTuneJob = &cp; s.publishStrataTuneJobLocked() })
	go s.runStrataAutoTuneWorker(jobCtx, cancel, done, job, inst, spec, modelPath)
	return job, nil
}

func (s *Service) runStrataAutoTuneWorker(ctx context.Context, cancel context.CancelFunc, done chan struct{}, job StrataAutoTuneJob, inst map[string]any, spec engine.AutoTuneSpec, modelPath string) {
	defer s.releaseStrataTuneClaim(job.ID, cancel, done)
	workDir, cleanup := "", func() {}
	if ws := s.currentWorkspaceRoot(); ws != "" {
		if dir := filepath.Join(ws, "serve", "strata-tune", job.ID); os.MkdirAll(dir, 0o755) == nil {
			workDir = dir
		}
	}
	if workDir == "" {
		dir, err := os.MkdirTemp("", "inferyard-strata-tune-job-*")
		if err != nil {
			s.finishStrataTuneJob(job.ID, StrataTuneStateFailed, err.Error())
			return
		}
		workDir, cleanup = dir, func() { _ = os.RemoveAll(dir) }
	}
	defer cleanup()

	hooks := s.strataAutoTuneHooksSnapshot()
	opts := job.Options
	opts.WorkDir = cmp.Or(strings.TrimSpace(opts.WorkDir), filepath.Join(workDir, "run"))
	onProg := func(prog tuning.AutoTuneProgress) {
		s.updateStrataTuneJob(job.ID, func(j *StrataAutoTuneJob) { j.Progress = prog })
	}

	var (
		baseCfg string
		res     tuning.AutoTuneResult
		runErr  error
	)
	if !spec.UsesOverlayConfig {
		splashReq := buildSplashTuneRequest(inst, modelPath, job.Model, job.ContextSize, opts)
		runFn := pick(hooks.RunSplash != nil, hooks.RunSplash, tuning.RunSplashTune)
		res, runErr = runFn(ctx, splashReq, onProg)
	} else {
		resolveFn := pick(hooks.ResolveBaseConfig != nil, hooks.ResolveBaseConfig, defaultResolveStrataBaseConfig)
		var resolvedCtx int64
		var err error
		baseCfg, resolvedCtx, err = resolveFn(ctx, inst, modelPath, job.ContextSize, workDir)
		if err != nil {
			st := pickStr(ctx.Err() != nil, StrataTuneStateCancelled, StrataTuneStateFailed)
			s.finishStrataTuneJob(job.ID, st, pickStr(st == StrataTuneStateFailed, err.Error(), ""))
			return
		}
		if resolvedCtx > 0 && resolvedCtx != job.ContextSize {
			job.ContextSize = resolvedCtx
			s.updateStrataTuneJob(job.ID, func(j *StrataAutoTuneJob) { j.ContextSize = resolvedCtx })
		}
		runFn := pick(hooks.RunTune != nil, hooks.RunTune, tuning.RunStrataTune)
		res, runErr = runFn(ctx, inst, baseCfg, opts, onProg)
	}
	if ctx.Err() != nil || res.Outcome == "cancelled" {
		s.finishStrataTuneJob(job.ID, StrataTuneStateCancelled, "")
		return
	}
	if runErr != nil || res.Outcome == "failed" {
		msg := cmp.Or(strings.TrimSpace(res.Message), pick(runErr != nil, func() string { return runErr.Error() }, func() string { return "auto-tune failed" })())
		s.finishStrataTuneJob(job.ID, StrataTuneStateFailed, msg)
		return
	}
	resCopy, tunedPath := res, ""
	if spec.UsesOverlayConfig && IsStrataTuneImproved(res.Outcome) && res.Overlay.HasChanges() {
		writeFn := pick(hooks.WriteTunedConfig != nil, hooks.WriteTunedConfig, preparation.WriteTunedStrataConfig)
		written, wErr := writeFn(ctx, baseCfg, filepath.Join(workDir, "strata-tuned.json"), res.Overlay)
		if wErr != nil {
			s.updateStrataTuneJob(job.ID, func(j *StrataAutoTuneJob) { j.Result, j.State, j.Error, j.FinishedAt = &resCopy, StrataTuneStateFailed, wErr.Error(), now() })
			return
		}
		tunedPath = written
	}
	s.updateStrataTuneJob(job.ID, func(j *StrataAutoTuneJob) { j.Result, j.TunedConfigPath = &resCopy, tunedPath })
	if !job.AutoBenchmark || !IsStrataTuneBenchmarkable(&resCopy) {
		s.finishStrataTuneJob(job.ID, StrataTuneStateDone, "")
		return
	}
	s.executeStrataTuneBenchmark(ctx, job.ID)
}

func (s *Service) executeStrataTuneBenchmark(ctx context.Context, jobID string) {
	s.updateStrataTuneJob(jobID, func(j *StrataAutoTuneJob) { j.State, j.Error = StrataTuneStateBenchmarking, "" })
	snap := s.StrataAutoTuneJobState()
	if snap == nil || snap.ID != jobID {
		return
	}
	hooks := s.strataAutoTuneHooksSnapshot()
	benchFn := pick(hooks.RunFormalBenchmark != nil, hooks.RunFormalBenchmark, s.defaultRunStrataTuneBenchmark)
	runID, runPath, reportPath, metrics, apiErr := benchFn(ctx, *snap)
	switch {
	case ctx.Err() != nil || (apiErr != nil && apiErr.Code == "cancelled"):
		s.finishStrataTuneJob(jobID, StrataTuneStateCancelled, "")
	case apiErr != nil:
		s.finishStrataTuneJob(jobID, StrataTuneStateFailed, cmp.Or(apiErr.Message, apiErr.Code))
	default:
		s.updateStrataTuneJob(jobID, func(j *StrataAutoTuneJob) {
			j.RunID, j.RunPath, j.ReportPath, j.Metrics, j.State, j.FinishedAt = runID, runPath, reportPath, clone(metrics), StrataTuneStateDone, now()
		})
	}
}

func (s *Service) defaultRunStrataTuneBenchmark(ctx context.Context, job StrataAutoTuneJob) (string, string, string, *ReportCompareMetrics, *ApiError) {
	target := s.sweepTargetFor(LocalNodeID)
	req := StandaloneStartRequest{Model: job.Model, Engine: job.Engine, ContextSize: max(job.ContextSize, int64(8192))}
	spec, _ := engine.AutoTuneSpecOf(s.autoTuneJobFamily(job))
	var autoTune *tuning.AutoTuneOverlay
	if job.Result != nil && !job.Result.Overlay.IsEmpty() {
		if spec.UsesOverlayConfig {
			req.StrataTuning = cloneStrataTuneOverlay(&job.Result.Overlay)
		} else {
			req.ExtraArgs = tuning.OverlayArgsToCLI(job.Result.Overlay.Args)
			autoTune = cloneStrataTuneOverlay(&job.Result.Overlay)
		}
	}
	svc, _, err := target.StartService(ctx, job.ID, req)
	if err != nil {
		return "", "", "", nil, err
	}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), sweepStopTimeout)
		defer cancel()
		_ = target.StopService(stopCtx, job.ID, svc.ServiceID)
	}()
	readySvc, err := target.WaitReady(ctx, svc.ServiceID)
	if err != nil {
		return "", "", "", nil, err
	}
	runReq := req
	runReq.AutoTune = autoTune
	taskID, err := target.StartRun(ctx, job.ID, readySvc, runReq, cmp.Or(job.Bundle, SweepBundle), job.ReasoningMode)
	if err != nil {
		return "", "", "", nil, err
	}
	var finalTask RunTask
	if !s.pollUntil(ctx, 50*time.Millisecond, func() bool {
		tk, ok := target.RunTask(taskID)
		if !ok {
			finalTask = RunTask{State: "failed", Error: Err("run_incomplete")}
			return true
		}
		finalTask = tk
		return terminal(tk.State)
	}) {
		target.CancelRun(taskID)
		_, _ = s.awaitSweepRunTerminal(target, taskID)
		return "", "", "", nil, Err("cancelled")
	}
	runPath := strings.TrimSpace(str(finalTask.RunPath))
	if finalTask.State == "cancelled" {
		return "", "", "", nil, Err("cancelled")
	}
	if finalTask.State != "done" || runPath == "" {
		return "", "", "", nil, cmp.Or(finalTask.Error, Err("run_incomplete"))
	}
	rep, err := target.Report(ctx, runPath)
	if err != nil {
		return str(finalTask.RunId), runPath, "", nil, err
	}
	m := rep.Metrics
	return cmp.Or(rep.RunID, str(finalTask.RunId)), runPath, rep.ReportPath, &m, nil
}

// BenchmarkStrataAutoTuneJob runs a formal benchmark for an already completed Strata auto-tune job.
func (s *Service) BenchmarkStrataAutoTuneJob(ctx context.Context, jobID string, stopRunning bool, confirmedStop ...string) (StrataAutoTuneJob, *ApiError) {
	if ctx = cmp.Or[context.Context](ctx, s.ctx, context.Background()); ctx.Err() != nil {
		return StrataAutoTuneJob{}, Err("cancelled")
	}
	wantID := strings.TrimSpace(jobID)
	id, jobCtx, cancel, done, claimErr := s.claimStrataTuneSlot(ctx, wantID, stopRunning, confirmedStop, func() (string, *ApiError) {
		switch {
		case s.strataTuneJob == nil || (wantID != "" && s.strataTuneJob.ID != wantID):
			return "", Err("not_found")
		case !IsStrataTuneBenchmarkable(s.strataTuneJob.Result):
			return "", Err("invalid_request")
		default:
			return s.strataTuneJob.ID, nil
		}
	})
	if claimErr != nil {
		return StrataAutoTuneJob{}, claimErr
	}
	snap := withMu(&s.mu, func() StrataAutoTuneJob {
		s.strataTuneJob.State, s.strataTuneJob.Error, s.strataTuneJob.FinishedAt = StrataTuneStateBenchmarking, "", ""
		s.publishStrataTuneJobLocked()
		return clone(*s.strataTuneJob)
	})
	go func() { defer s.releaseStrataTuneClaim(id, cancel, done); s.executeStrataTuneBenchmark(jobCtx, id) }()
	return snap, nil
}

// CancelStrataAutoTune cancels the active Strata auto-tune job cleanly.
func (s *Service) CancelStrataAutoTune(jobID string) *ApiError {
	cancel := withMu(&s.mu, func() context.CancelFunc {
		if s.activeStrataTuneID != "" && (strings.TrimSpace(jobID) == "" || s.activeStrataTuneID == strings.TrimSpace(jobID)) {
			return s.strataTuneCancel
		}
		return nil
	})
	if cancel == nil {
		return Err("not_found")
	}
	cancel()
	return nil
}

// SaveStrataAutoTunePreset persists a named ServicePreset carrying the job's tuned settings.
func (s *Service) SaveStrataAutoTunePreset(jobID, presetName string, overwrite bool) (ServicePreset, *ApiError) {
	job := s.StrataAutoTuneJobState()
	switch {
	case job == nil || (strings.TrimSpace(jobID) != "" && job.ID != strings.TrimSpace(jobID)):
		return ServicePreset{}, Err("not_found")
	case job.Result == nil || !job.Result.Supported:
		return ServicePreset{}, Err("invalid_request")
	}
	spec, _ := engine.AutoTuneSpecOf(s.autoTuneJobFamily(*job))
	name := cmp.Or(strings.TrimSpace(presetName), spec.DefaultPresetName, "auto-tuned")
	preset := ServicePreset{
		PresetName: name, Model: job.Model, Engine: job.Engine, ContextSize: max(job.ContextSize, int64(8192)),
	}
	if !job.Result.Overlay.IsEmpty() {
		if spec.UsesOverlayConfig {
			preset.StrataTuning = cloneStrataTuneOverlay(&job.Result.Overlay)
		} else {
			preset.ExtraArgs = tuning.OverlayArgsToCLI(job.Result.Overlay.Args)
		}
	}
	if err := s.SaveServicePresetChecked(preset, overwrite); err != nil {
		if ae, ok := errors.AsType[*ApiError](err); ok && ae != nil {
			return ServicePreset{}, ae
		}
		return ServicePreset{}, apiErrorWithDetail("io_error", fmt.Sprintf("save preset failed: %v", err))
	}
	return preset, nil
}
