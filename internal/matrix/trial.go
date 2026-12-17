package matrix

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/preparation"
	rt "inferyard/internal/runtime"
)

// NodeTrialExecutor owns a private ServiceSupervisor so matrix services never mix with a resident node agent.
type NodeTrialExecutor struct {
	StateDir             string
	HostLockPath         string
	HostStatePath        string
	ReadyTimeout                     time.Duration
	SingleRunOptionsHook             func(*rt.SingleRunOptions)
	BatchRunOptionsHook              func(*rt.BatchRunOptions)
	ContextSpeedCandidateOptionsHook func(*preparation.ContextSpeedCandidateOptions)

	Supervisor *ServiceSupervisor
	execMu     sync.Mutex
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

// Close stops any owned services cleanly.
func (e *NodeTrialExecutor) Close() {
	if e.Supervisor != nil {
		e.Supervisor.StopOwned()
	}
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

	if isContextSpeedTrialParams(params) {
		return e.runContextSpeedTrial(ctx, jobDir, params)
	}

	var (
		reusedEP   *ServiceEndpoint
		ownedSvcID string
	)
	if fam := resolveEngineFamily(params); fam != "mlx-lm" && fam != "omlx" {
		svcParams := extractServiceParams(params)
		ep, err := e.Supervisor.StartAndWait(ctx, svcParams)
		if err != nil {
			if errors.Is(err, context.Canceled) || (ctx != nil && ctx.Err() != nil) {
				return TrialOutcome{State: "cancelled"}, context.Canceled
			}
			msg := strings.TrimSpace(err.Error())
			if msg == "" {
				msg = "engine_start_failed"
			}
			return TrialOutcome{State: "failed", Reason: msg}, nil
		}
		reusedEP = &ep
		ownedSvcID = ep.ServiceID
	}
	defer func() {
		if ownedSvcID != "" {
			if stopErr := e.Supervisor.Stop(ownedSvcID); stopErr == nil && retErr == nil && outcome.State == "done" {
				_ = e.Supervisor.RemoveStopped(ownedSvcID)
			}
		} else {
			e.Supervisor.StopOwned()
		}
	}()

	return e.runCandidateJob(ctx, jobDir, params, reusedEP)
}

func (e *NodeTrialExecutor) runCandidateJob(
	ctx context.Context,
	jobDir string,
	params map[string]any,
	reusedEP *ServiceEndpoint,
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

	instFile, err := resolveInstallationForCandidate(ctx, params, opsDir)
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
		activeEP = &ep
		tempSvcID := ep.ServiceID
		defer func() {
			if stopErr := e.Supervisor.Stop(tempSvcID); stopErr == nil && retErr == nil && outcome.State == "done" {
				_ = e.Supervisor.RemoveStopped(tempSvcID)
			}
		}()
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
	saveJobReceipt(jobDir, jobID, lastRunPath, "done")
	return TrialOutcome{
		State:   "done",
		RunPath: lastRunPath,
		Metrics: metrics,
		Tuning:  tuningEv,
	}, nil
}
