package matrix

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	rt "inferyard/internal/runtime"
)

type keptEngineService struct {
	fingerprint string
	endpoint    ServiceEndpoint
}

type NodeTrialExecutor struct {
	StateDir, HostLockPath, HostStatePath string
	Version                               string
	ReadyTimeout                          time.Duration
	AllowUnsafeModel                      bool
	MemoryOverride                        bool
	SingleRunOptionsHook                  func(*rt.SingleRunOptions)
	BatchRunOptionsHook                   func(*rt.BatchRunOptions)
	AgentBenchRunHook                     func(context.Context, agentbench.RunOptions) (*agentbench.Result, error)

	Supervisor *ServiceSupervisor
	execMu     sync.Mutex
	keptMu     sync.Mutex
	kept       *keptEngineService
	nextKeepFP string
	startCount atomic.Int64
	reuseCount atomic.Int64
}

func NewNodeTrialExecutor(stateDir string) *NodeTrialExecutor {
	return &NodeTrialExecutor{StateDir: stateDir}
}

func (e *NodeTrialExecutor) Open() error {
	if err := os.MkdirAll(e.StateDir, 0o755); err != nil {
		return err
	}
	sup, err := NewServiceSupervisor(e.StateDir, e.ReadyTimeout)
	if err != nil {
		return err
	}
	hostLockDir := ""
	if p := strings.TrimSpace(e.HostLockPath); p != "" {
		hostLockDir = filepath.Dir(p)
	} else if p := strings.TrimSpace(e.HostStatePath); p != "" {
		hostLockDir = filepath.Dir(p)
	}
	sup.ConfigureLocalNode(e.Version, hostLockDir)
	e.Supervisor = sup
	return nil
}

func (e *NodeTrialExecutor) Close() {
	e.ReleaseKeptService(true)
	if e.Supervisor != nil {
		_ = e.Supervisor.Close()
	}
}

func (e *NodeTrialExecutor) StartCount() int64 {
	if e == nil {
		return 0
	}
	return e.startCount.Load()
}

func (e *NodeTrialExecutor) ReuseCount() int64 {
	if e == nil {
		return 0
	}
	return e.reuseCount.Load()
}

func (e *NodeTrialExecutor) PrepareNextFingerprint(fp string) {
	if e == nil {
		return
	}
	e.keptMu.Lock()
	e.nextKeepFP = fp
	e.keptMu.Unlock()
}

func (e *NodeTrialExecutor) HasHealthyKeptService(ctx context.Context, fp string) bool {
	if e == nil || fp == "" || e.Supervisor == nil {
		return false
	}
	e.keptMu.Lock()
	kept := e.kept
	e.keptMu.Unlock()
	return kept != nil && kept.fingerprint == fp && e.Supervisor.IsHealthy(ctx, kept.endpoint)
}

func (e *NodeTrialExecutor) ReleaseKeptService(removeClean bool) {
	if e == nil {
		return
	}
	e.keptMu.Lock()
	kept := e.kept
	e.kept, e.nextKeepFP = nil, ""
	e.keptMu.Unlock()
	if kept != nil && e.Supervisor != nil {
		if err := e.Supervisor.Stop(kept.endpoint.ServiceID); err == nil && removeClean {
			_ = e.Supervisor.RemoveStopped(kept.endpoint.ServiceID)
		}
	}
}

func engineStartupFingerprint(params map[string]any) string {
	if params == nil || isAgentBenchTrialParams(params) || asBool(params["cold_start"]) || asBool(params["isolate_service"]) {
		return ""
	}
	normPath := func(raw string) string {
		if t := strings.TrimSpace(raw); t != "" {
			return canonicalPreserveLeaf(t)
		}
		return ""
	}
	extraArgs, _ := asStringSlice(params["extra_args"])
	if extraArgs == nil {
		extraArgs = []string{}
	}
	optIntAny := func(v any) any {
		if p := optionalInt(v); p != nil {
			return *p
		}
		return nil
	}
	raw, err := canonicaljson.MarshalCompact(map[string]any{
		"engine_family":   resolveEngineFamily(params),
		"engine_path":     normPath(asString(params["engine_path"])),
		"installation":    normPath(asString(params["installation"])),
		"runtime_receipt": normPath(asString(params["runtime_receipt"])),
		"model_path":      normPath(asString(params["model_path"])),
		"model_name":      strings.TrimSpace(asString(params["model_name"])),
		"context_size":    optIntAny(params["context_size"]),
		"gpu_layers":      optIntAny(params["gpu_layers"]),
		"extra_args":      extraArgs,
		"port":            optIntAny(params["port"]),
		"host":            strings.TrimSpace(asString(params["host"])),
		"reasoning_mode":  strings.TrimSpace(asString(params["reasoning_mode"])),
	})
	if err != nil {
		return ""
	}
	return evidence.SHA256Bytes(raw)
}

func (e *NodeTrialExecutor) RunTrial(ctx context.Context, jobDir string, params map[string]any) (outcome TrialOutcome, retErr error) {
	if reason := UnsupportedTrialReason(params); reason != "" {
		return TrialOutcome{State: "failed", Reason: reason}, nil
	}
	if err := os.MkdirAll(filepath.Dir(jobDir), 0o755); err != nil {
		return TrialOutcome{State: "failed", Reason: err.Error()}, nil
	}
	if err := os.Mkdir(jobDir, 0o755); err != nil {
		return TrialOutcome{State: "failed", Reason: err.Error()}, nil
	}
	if e.Supervisor == nil {
		if err := e.Open(); err != nil {
			return TrialOutcome{State: "failed", Reason: err.Error()}, nil
		}
	}

	e.execMu.Lock()
	defer e.execMu.Unlock()

	e.keptMu.Lock()
	wantKeepFP, prevKept := e.nextKeepFP, e.kept
	e.nextKeepFP, e.kept = "", nil
	e.keptMu.Unlock()
	curFP := engineStartupFingerprint(params)

	stopPrev := func(k *keptEngineService) {
		if k != nil {
			if err := e.Supervisor.Stop(k.endpoint.ServiceID); err == nil {
				_ = e.Supervisor.RemoveStopped(k.endpoint.ServiceID)
			}
		}
	}
	if isAgentBenchTrialParams(params) {
		stopPrev(prevKept)
		return e.runAgentBenchTrial(ctx, jobDir, params)
	}

	var (
		reusedEP, activeEP *ServiceEndpoint
		ownedSvcID         string
		preInst            string
		preInstErr         error
	)
	if prevKept != nil {
		if curFP != "" && prevKept.fingerprint == curFP && e.Supervisor.IsHealthy(ctx, prevKept.endpoint) {
			epCopy := prevKept.endpoint
			reusedEP, activeEP, ownedSvcID = &epCopy, &epCopy, epCopy.ServiceID
			e.reuseCount.Add(1)
		} else {
			stopPrev(prevKept)
		}
	}

	if reusedEP == nil {
		if caps, ok := engine.CapabilitiesOf(resolveEngineFamily(params)); !ok || caps.SupportsServiceReuse {
			opsDir := filepath.Join(jobDir, "ops")
			for _, dir := range []string{filepath.Join(opsDir, "candidates"), filepath.Join(opsDir, "bound"), filepath.Join(jobDir, "results")} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return TrialOutcome{State: "failed", Reason: err.Error()}, nil
				}
			}
			svc, err := e.Supervisor.startProcess(ctx, extractServiceParams(params))
			if err != nil {
				_ = removeMatrixDirectChild(jobDir, opsDir)
				return mapStartFailure(ctx, err)
			}
			prepCtx, prepCancel := context.WithCancel(ctx)
			prepDone := make(chan struct{})
			go func() {
				defer close(prepDone)
				preInst, preInstErr = resolveInstallationForCandidate(prepCtx, params, opsDir)
				if mp := strings.TrimSpace(asString(params["model_path"])); mp != "" {
					if info, sErr := os.Stat(mp); sErr == nil && info.Mode().IsRegular() {
						_, _ = evidence.ResolvePathStrict(mp)
					}
				}
			}()
			ep, err := e.Supervisor.waitReady(ctx, svc)
			if err != nil {
				prepCancel()
				<-prepDone
				_ = removeMatrixDirectChild(jobDir, opsDir)
				return mapStartFailure(ctx, err)
			}
			<-prepDone
			prepCancel()
			e.startCount.Add(1)
			reusedEP, activeEP, ownedSvcID = &ep, &ep, ep.ServiceID
		}
	}

	defer func() {
		if activeEP != nil && activeEP.ServiceID != "" {
			if retErr == nil && outcome.State == "done" && curFP != "" && wantKeepFP == curFP &&
				processIdentityMatches(activeEP.ServerPID, activeEP.StartTicks) {
				e.keptMu.Lock()
				e.kept = &keptEngineService{fingerprint: curFP, endpoint: *activeEP}
				e.keptMu.Unlock()
				return
			}
			if e.Supervisor.Stop(activeEP.ServiceID) == nil && retErr == nil && outcome.State == "done" {
				_ = e.Supervisor.RemoveStopped(activeEP.ServiceID)
			}
		} else if ownedSvcID != "" {
			if e.Supervisor.Stop(ownedSvcID) == nil && retErr == nil && outcome.State == "done" {
				_ = e.Supervisor.RemoveStopped(ownedSvcID)
			}
		} else {
			e.Supervisor.StopOwned()
		}
	}()

	return e.runCandidateJob(ctx, jobDir, params, reusedEP, preInst, preInstErr, &activeEP)
}

func mapStartFailure(ctx context.Context, err error) (TrialOutcome, error) {
	if errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
		return TrialOutcome{State: "cancelled"}, context.Canceled
	}
	msg := strings.TrimSpace(err.Error())
	if msg == "" {
		msg = "engine_start_failed"
	}
	return TrialOutcome{State: "failed", Reason: msg}, nil
}

func (e *NodeTrialExecutor) runCandidateJob(ctx context.Context, jobDir string, params map[string]any, reusedEP *ServiceEndpoint, preInstFile string, preInstErr error, activeOut **ServiceEndpoint) (TrialOutcome, error) {
	opsDir := filepath.Join(jobDir, "ops")
	defer func() { _ = removeMatrixDirectChild(jobDir, opsDir) }()
	resultsRoot := filepath.Join(jobDir, "results")
	for _, dir := range []string{filepath.Join(opsDir, "candidates"), filepath.Join(opsDir, "bound"), resultsRoot} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return TrialOutcome{State: "failed", Reason: err.Error()}, nil
		}
	}

	instFile, err := preInstFile, preInstErr
	if instFile == "" && err == nil {
		instFile, err = resolveInstallationForCandidate(ctx, params, opsDir)
	}
	if err != nil {
		return TrialOutcome{State: "failed", Reason: err.Error()}, nil
	}
	port, serverPID, servedModel, err := resolveEndpointTarget(ctx, e.Supervisor, reusedEP)
	if err != nil {
		return TrialOutcome{State: "failed", Reason: err.Error()}, nil
	}
	bundles, ok := asStringSlice(params["bundles"])
	if !ok || len(bundles) == 0 {
		return TrialOutcome{State: "failed", Reason: "bundles must contain at least 1 bundle ID"}, nil
	}
	outPaths := make([]string, len(bundles))
	for i, b := range bundles {
		outPaths[i] = filepath.Join(opsDir, "candidates", b)
	}
	var candExtraArgs []string
	if reusedEP == nil {
		candExtraArgs, _ = asStringSlice(params["extra_args"])
	}
	if _, err := preparation.CreateCandidate(ctx, preparation.CreateCandidateOptions{
		Installation: instFile, Model: asString(params["model_path"]), Bundle: bundles[0], Bundles: bundles,
		Out: outPaths[0], Outs: outPaths, Results: resultsRoot, Port: preparation.IntPtr(port),
		ContextSize: optionalInt(params["context_size"]), ReasoningMode: asString(params["reasoning_mode"]),
		ServedModel: servedModel, ServicePID: serverPID, ExtraArgs: candExtraArgs, AllowUnsafeModel: e.AllowUnsafeModel,
	}); err != nil {
		return mapJobFailure(ctx, err)
	}

	activeEP := reusedEP
	if activeEP == nil {
		tempPlan, err := buildTempServicePlan(ctx, filepath.Join(outPaths[0], "candidate.toml"))
		if err != nil {
			return mapJobFailure(ctx, err)
		}
		ep, err := e.Supervisor.StartAndWait(ctx, map[string]any{
			"plan": tempPlan, "port": port, "model_name": asString(params["model_name"]), "engine_name": asString(params["engine_name"]),
		})
		if err != nil {
			return mapJobFailure(ctx, err)
		}
		e.startCount.Add(1)
		activeEP = &ep
		if activeOut != nil {
			*activeOut = activeEP
		}
	}

	completedRuns := make([]string, 0, len(bundles))
	lastRunPath := ""
	for i, bundleID := range bundles {
		if ctx != nil && ctx.Err() != nil {
			return TrialOutcome{State: "cancelled"}, context.Canceled
		}
		if !processIdentityMatches(activeEP.ServerPID, activeEP.StartTicks) {
			return TrialOutcome{State: "failed", Reason: "service_identity_changed"}, nil
		}
		boundDir := filepath.Join(opsDir, "bound", bundleID)
		if _, err := preparation.BindService(ctx, preparation.BindServiceOptions{
			CandidatePath: filepath.Join(outPaths[i], "candidate.toml"), PID: activeEP.ServerPID, Endpoint: activeEP.URL, OutDir: boundDir,
		}); err != nil {
			return mapJobFailure(ctx, err)
		}
		recToken, recNote := RecoveryFields(e.HostStatePath, map[string]any{
			"server_pid": activeEP.ServerPID, "process_start_ticks": activeEP.StartTicks,
		}, platforms.ProcessStartTicks)
		runOpts := rt.SingleRunOptions{
			ConfigPath: filepath.Join(boundDir, "config.toml"), OutputRoot: resultsRoot,
			RecoveryToken: recToken, RecoveryNote: recNote, LockPath: e.HostLockPath,
			StatePath: e.HostStatePath, EngineLogPath: activeEP.LogPath,
			MemoryOverride: e.MemoryOverride || asBool(params["memory_override"]),
		}
		if e.SingleRunOptionsHook != nil {
			e.SingleRunOptionsHook(&runOpts)
		}
		res := rt.ExecuteSingleRun(ctx, runOpts)
		if res.EvidenceDir != nil && *res.EvidenceDir != "" {
			lastRunPath = *res.EvidenceDir
		}
		if res.ExitCode == ExitInterrupted || (ctx != nil && ctx.Err() != nil) {
			return TrialOutcome{State: "cancelled", RunPath: lastRunPath}, context.Canceled
		}
		if res.ExitCode != ExitComplete {
			reason := "run_failed"
			if len(res.Limitations) > 0 && res.Limitations[0] != "" {
				reason = res.Limitations[0]
			}
			return TrialOutcome{State: "failed", Reason: reason, RunPath: lastRunPath}, nil
		}
		if res.EvidenceDir != nil && *res.EvidenceDir != "" {
			completedRuns = append(completedRuns, *res.EvidenceDir)
		}
	}

	doc, err := BuildVerifiedReport(ctx, completedRuns)
	if err != nil {
		return mapJobFailure(ctx, err)
	}
	extraArgs, _ := asStringSlice(params["extra_args"])
	return TrialOutcome{
		State: "done", RunPath: lastRunPath, Metrics: MetricsFromReport(doc),
		Tuning: collectTrialTuningEvidence(resolveEngineFamily(params), extraArgs, lastRunPath, doc),
	}, nil
}
