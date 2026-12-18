package matrix

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	rt "inferyard/internal/runtime"
)

type keptEngineService struct {
	fingerprint string
	endpoint    ServiceEndpoint
}

type matrixEngineReuser interface {
	PrepareNextFingerprint(fp string)
	HasHealthyKeptService(ctx context.Context, fp string) bool
	ReleaseKeptService(removeClean bool)
}

// NodeTrialExecutor owns a private ServiceSupervisor so matrix services never mix with a resident node agent.
type NodeTrialExecutor struct {
	StateDir                         string
	HostLockPath                     string
	HostStatePath                    string
	ReadyTimeout                     time.Duration
	SingleRunOptionsHook             func(*rt.SingleRunOptions)
	BatchRunOptionsHook              func(*rt.BatchRunOptions)
	ContextSpeedCandidateOptionsHook func(*preparation.ContextSpeedCandidateOptions)

	Supervisor *ServiceSupervisor
	execMu     sync.Mutex

	keptMu        sync.Mutex
	kept          *keptEngineService
	nextKeepFP    string
	startCount    atomic.Int64
	reuseCount    atomic.Int64
}

// NewNodeTrialExecutor creates an executor whose private service state lives under stateDir.
func NewNodeTrialExecutor(stateDir string) *NodeTrialExecutor {
	return &NodeTrialExecutor{StateDir: stateDir}
}

// Open initializes the private ServiceSupervisor and stops any leftover owned services.
func (e *NodeTrialExecutor) Open() error {
	if err := os.MkdirAll(e.StateDir, 0o755); err != nil {
		return err
	}
	sup, err := NewServiceSupervisor(e.StateDir, e.ReadyTimeout)
	if err != nil {
		return err
	}
	e.Supervisor = sup
	e.Supervisor.StopOwned()
	return nil
}

// Close stops any kept or owned services cleanly.
func (e *NodeTrialExecutor) Close() {
	e.ReleaseKeptService(true)
	if e.Supervisor != nil {
		e.Supervisor.StopOwned()
	}
}

// StartCount returns the total number of cold engine starts performed by this executor.
func (e *NodeTrialExecutor) StartCount() int64 {
	if e == nil {
		return 0
	}
	return e.startCount.Load()
}

// ReuseCount returns the number of times a healthy kept engine was reused across trials.
func (e *NodeTrialExecutor) ReuseCount() int64 {
	if e == nil {
		return 0
	}
	return e.reuseCount.Load()
}

// PrepareNextFingerprint hints the startup fingerprint of the immediately following trial
// so RunTrial can keep a healthy matching engine warm instead of restarting it.
func (e *NodeTrialExecutor) PrepareNextFingerprint(fp string) {
	if e == nil {
		return
	}
	e.keptMu.Lock()
	e.nextKeepFP = fp
	e.keptMu.Unlock()
}

// HasHealthyKeptService reports whether this executor currently holds a healthy running
// service whose startup fingerprint matches fp.
func (e *NodeTrialExecutor) HasHealthyKeptService(ctx context.Context, fp string) bool {
	if e == nil || fp == "" || e.Supervisor == nil {
		return false
	}
	e.keptMu.Lock()
	kept := e.kept
	e.keptMu.Unlock()
	if kept == nil || kept.fingerprint != fp {
		return false
	}
	return e.Supervisor.IsHealthy(ctx, kept.endpoint)
}

// ReleaseKeptService stops any kept warm service and optionally deletes its clean service directory.
func (e *NodeTrialExecutor) ReleaseKeptService(removeClean bool) {
	if e == nil {
		return
	}
	e.keptMu.Lock()
	kept := e.kept
	e.kept = nil
	e.nextKeepFP = ""
	e.keptMu.Unlock()
	if kept == nil || e.Supervisor == nil {
		return
	}
	if err := e.Supervisor.Stop(kept.endpoint.ServiceID); err == nil && removeClean {
		_ = e.Supervisor.RemoveStopped(kept.endpoint.ServiceID)
	}
}

func (e *NodeTrialExecutor) takeNextKeepFingerprint() string {
	e.keptMu.Lock()
	fp := e.nextKeepFP
	e.nextKeepFP = ""
	e.keptMu.Unlock()
	return fp
}

func (e *NodeTrialExecutor) takeKeptService() *keptEngineService {
	e.keptMu.Lock()
	kept := e.kept
	e.kept = nil
	e.keptMu.Unlock()
	return kept
}

func (e *NodeTrialExecutor) setKeptService(fp string, ep ServiceEndpoint) {
	e.keptMu.Lock()
	e.kept = &keptEngineService{fingerprint: fp, endpoint: ep}
	e.keptMu.Unlock()
}

func engineStartupFingerprint(params map[string]any) string {
	if params == nil || isContextSpeedTrialParams(params) || asBool(params["cold_start"]) || asBool(params["isolate_service"]) {
		return ""
	}
	normPath := func(raw string) string {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return ""
		}
		return canonicalPreserveLeaf(trimmed)
	}
	extraArgs, _ := asStringSlice(params["extra_args"])
	if extraArgs == nil {
		extraArgs = []string{}
	}
	var ctxVal any
	if v := optionalInt(params["context_size"]); v != nil {
		ctxVal = *v
	}
	var gpuLayersVal any
	if v := optionalInt(params["gpu_layers"]); v != nil {
		gpuLayersVal = *v
	}
	var portVal any
	if v := optionalInt(params["port"]); v != nil {
		portVal = *v
	}
	doc := map[string]any{
		"engine_family":   resolveEngineFamily(params),
		"engine_path":     normPath(asString(params["engine_path"])),
		"installation":    normPath(asString(params["installation"])),
		"runtime_receipt": normPath(asString(params["runtime_receipt"])),
		"model_path":      normPath(asString(params["model_path"])),
		"model_name":      strings.TrimSpace(asString(params["model_name"])),
		"context_size":    ctxVal,
		"gpu_layers":      gpuLayersVal,
		"extra_args":      extraArgs,
		"port":            portVal,
		"host":            strings.TrimSpace(asString(params["host"])),
		"reasoning_mode":  strings.TrimSpace(asString(params["reasoning_mode"])),
	}
	raw, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		return ""
	}
	return evidence.SHA256Bytes(raw)
}

// RunTrial executes one matrix smoke or formal trial through the local candidate pipeline.
func (e *NodeTrialExecutor) RunTrial(
	ctx context.Context,
	jobDir string,
	params map[string]any,
) (outcome TrialOutcome, retErr error) {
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

	wantKeepFP := e.takeNextKeepFingerprint()
	curFP := engineStartupFingerprint(params)

	if isContextSpeedTrialParams(params) {
		if prev := e.takeKeptService(); prev != nil {
			if err := e.Supervisor.Stop(prev.endpoint.ServiceID); err == nil {
				_ = e.Supervisor.RemoveStopped(prev.endpoint.ServiceID)
			}
		}
		return e.runContextSpeedTrial(ctx, jobDir, params)
	}

	var (
		reusedEP   *ServiceEndpoint
		activeEP   *ServiceEndpoint
		ownedSvcID string
		preInst    string
		preInstErr error
		opsDir     string
	)
	if prev := e.takeKeptService(); prev != nil {
		if curFP != "" && prev.fingerprint == curFP && e.Supervisor.IsHealthy(ctx, prev.endpoint) {
			epCopy := prev.endpoint
			reusedEP = &epCopy
			activeEP = &epCopy
			ownedSvcID = epCopy.ServiceID
			e.reuseCount.Add(1)
		} else {
			if err := e.Supervisor.Stop(prev.endpoint.ServiceID); err == nil {
				_ = e.Supervisor.RemoveStopped(prev.endpoint.ServiceID)
			}
		}
	}

	if reusedEP == nil {
		if fam := resolveEngineFamily(params); fam != "mlx-lm" && fam != "omlx" {
			opsDir = filepath.Join(jobDir, "ops")
			for _, dir := range []string{
				filepath.Join(opsDir, "candidates"),
				filepath.Join(opsDir, "bound"),
				filepath.Join(jobDir, "results"),
			} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					return TrialOutcome{State: "failed", Reason: err.Error()}, nil
				}
			}
			svcParams := extractServiceParams(params)
			svc, err := e.Supervisor.startProcess(ctx, svcParams)
			if err != nil {
				_ = removeMatrixDirectChild(jobDir, opsDir)
				if errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
					return TrialOutcome{State: "cancelled"}, context.Canceled
				}
				msg := strings.TrimSpace(err.Error())
				if msg == "" {
					msg = "engine_start_failed"
				}
				return TrialOutcome{State: "failed", Reason: msg}, nil
			}
			// Overlap port-independent static preparation (installation/binary metadata + model path check)
			// with the engine's model-loading readiness wait.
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
				if errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
					return TrialOutcome{State: "cancelled"}, context.Canceled
				}
				msg := strings.TrimSpace(err.Error())
				if msg == "" {
					msg = "engine_start_failed"
				}
				return TrialOutcome{State: "failed", Reason: msg}, nil
			}
			<-prepDone
			prepCancel()

			e.startCount.Add(1)
			reusedEP = &ep
			activeEP = &ep
			ownedSvcID = ep.ServiceID
		}
	}

	defer func() {
		if activeEP != nil && activeEP.ServiceID != "" {
			if retErr == nil && outcome.State == "done" && curFP != "" && wantKeepFP != "" && wantKeepFP == curFP &&
				processIdentityMatches(activeEP.ServerPID, activeEP.StartTicks) {
				e.setKeptService(curFP, *activeEP)
				return
			}
			if stopErr := e.Supervisor.Stop(activeEP.ServiceID); stopErr == nil && retErr == nil && outcome.State == "done" {
				_ = e.Supervisor.RemoveStopped(activeEP.ServiceID)
			}
		} else if ownedSvcID != "" {
			if stopErr := e.Supervisor.Stop(ownedSvcID); stopErr == nil && retErr == nil && outcome.State == "done" {
				_ = e.Supervisor.RemoveStopped(ownedSvcID)
			}
		} else {
			e.Supervisor.StopOwned()
		}
	}()

	return e.runCandidateJob(ctx, jobDir, params, reusedEP, preInst, preInstErr, &activeEP)
}

func (e *NodeTrialExecutor) runCandidateJob(
	ctx context.Context,
	jobDir string,
	params map[string]any,
	reusedEP *ServiceEndpoint,
	preInstFile string,
	preInstErr error,
	activeOut **ServiceEndpoint,
) (outcome TrialOutcome, retErr error) {
	opsDir := filepath.Join(jobDir, "ops")
	defer func() { _ = removeMatrixDirectChild(jobDir, opsDir) }()
	resultsRoot := filepath.Join(jobDir, "results")
	for _, dir := range []string{
		filepath.Join(opsDir, "candidates"),
		filepath.Join(opsDir, "bound"),
		resultsRoot,
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return TrialOutcome{State: "failed", Reason: err.Error()}, nil
		}
	}

	var instFile string
	var err error
	if preInstFile != "" || preInstErr != nil {
		instFile, err = preInstFile, preInstErr
	} else {
		instFile, err = resolveInstallationForCandidate(ctx, params, opsDir)
	}
	if err != nil {
		return TrialOutcome{State: "failed", Reason: err.Error()}, nil
	}

	port, serverPID, servedModel, err := resolveEndpointTarget(reusedEP)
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
	_, err = preparation.CreateCandidate(ctx, preparation.CreateCandidateOptions{
		Installation:  instFile,
		Model:         asString(params["model_path"]),
		Bundle:        bundles[0],
		Bundles:       bundles,
		Out:           outPaths[0],
		Outs:          outPaths,
		Results:       resultsRoot,
		Port:          preparation.IntPtr(port),
		ContextSize:   optionalInt(params["context_size"]),
		ReasoningMode: asString(params["reasoning_mode"]),
		ServedModel:   servedModel,
		ServicePID:    serverPID,
		ExtraArgs:     candExtraArgs,
	})
	if err != nil {
		return mapJobFailure(ctx, err)
	}

	activeEP := reusedEP
	if activeEP == nil {
		tempPlan, err := buildTempServicePlan(ctx, filepath.Join(outPaths[0], "candidate.toml"))
		if err != nil {
			return mapJobFailure(ctx, err)
		}
		ep, err := e.Supervisor.StartAndWait(ctx, map[string]any{
			"plan":        tempPlan,
			"port":        port,
			"model_name":  asString(params["model_name"]),
			"engine_name": asString(params["engine_name"]),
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
			CandidatePath: filepath.Join(outPaths[i], "candidate.toml"),
			PID:           activeEP.ServerPID,
			Endpoint:      activeEP.URL,
			OutDir:        boundDir,
		}); err != nil {
			return mapJobFailure(ctx, err)
		}
		recToken, recNote := RecoveryFields(e.HostStatePath, map[string]any{
			"server_pid":          activeEP.ServerPID,
			"process_start_ticks": activeEP.StartTicks,
		}, platforms.ProcessStartTicks)

		runOpts := rt.SingleRunOptions{
			ConfigPath:    filepath.Join(boundDir, "config.toml"),
			OutputRoot:    resultsRoot,
			RecoveryToken: recToken,
			RecoveryNote:  recNote,
			LockPath:      e.HostLockPath,
			StatePath:     e.HostStatePath,
			EngineLogPath: activeEP.LogPath,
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

	jobID := fmt.Sprintf("%s-%s", filepath.Base(filepath.Dir(jobDir)), randomHex16()[:8])
	reportsRoot := filepath.Join(e.StateDir, "reports")
	reportDir := filepath.Join(reportsRoot, "report-"+jobID)
	if err := os.MkdirAll(reportsRoot, 0o755); err != nil {
		return TrialOutcome{State: "failed", Reason: err.Error(), RunPath: lastRunPath}, nil
	}
	defer func() { _ = removeMatrixDirectChild(reportsRoot, reportDir) }()
	reportPath, err := ExportVerifiedReport(ctx, completedRuns, reportDir)
	if err != nil {
		return mapJobFailure(ctx, err)
	}
	doc, err := evidence.ReadJSONObject(reportPath)
	if err != nil {
		return TrialOutcome{State: "failed", Reason: err.Error(), RunPath: lastRunPath}, nil
	}
	metrics := MetricsFromReport(doc)
	extraArgs, _ := asStringSlice(params["extra_args"])
	tuningEv := collectTrialTuningEvidence(resolveEngineFamily(params), extraArgs, lastRunPath, doc)
	return TrialOutcome{
		State:   "done",
		RunPath: lastRunPath,
		Metrics: metrics,
		Tuning:  tuningEv,
	}, nil
}
