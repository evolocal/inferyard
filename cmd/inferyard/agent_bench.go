package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"inferyard/internal/agentbench"
	"inferyard/internal/engine"
	"inferyard/internal/modelguard"
)

func init() {
	registerCmds(map[string]func([]string) int{
		"agent-bench": sub("agent-bench", "drivers | run | results", map[string]func([]string) int{
			"drivers": optCmd("agent-bench drivers", "", handleAgentBenchDrivers),
			"run": optCmd(
				"agent-bench run",
				fmt.Sprintf("agent! endpoint!%% model!%% context-size:i=%d scenario=%s reasoning-mode{off}=off engine-family backend server-pid:i=0 repeats:i=1 out@ timeout-seconds:i=900 agent-binary# allow-unsafe-model:b+", agentbench.Tier200K, agentbench.DefaultScenarioID),
				handleAgentBenchRun,
			),
			"results": optCmd("agent-bench results", "run#%", handleAgentBenchResults),
		}),
	})
}

func handleAgentBenchDrivers(_ *parsedOpts) int {
	ctx, cancel := termCtx()
	defer cancel()
	drivers := agentbench.DetectDrivers(ctx)
	return emitOK("agent-bench drivers", "listed", map[string]any{"drivers": drivers})
}

func handleAgentBenchRun(a *parsedOpts) int {
	const cmd = "agent-bench run"
	agentID := strings.TrimSpace(a.s("agent"))
	if _, err := agentbench.LookupDriver(agentID); err != nil {
		avail := make([]string, 0, len(agentbench.ListDrivers()))
		for _, d := range agentbench.ListDrivers() {
			avail = append(avail, d.ID())
		}
		return emitBlocked(cmd, "agent", fmt.Sprintf("unsupported --agent %q (available: %s)", agentID, strings.Join(avail, ", ")))
	}
	ctxTier := int64(a.i("context-size"))
	scenarioID, scenarioErr := agentbench.ValidateScenarioID(a.s("scenario"))
	repeats := a.i("repeats")
	timeoutSec := a.i("timeout-seconds")
	serverPID := a.i("server-pid")
	family := strings.TrimSpace(a.s("engine-family"))

	var upstreamSupportsResponses *bool
	if family != "" {
		caps, ok := engine.CapabilitiesOf(family)
		if !ok || !caps.SupportsAgentBench {
			return emitBlocked(cmd, "engine-family", "agent_bench_engine_unsupported")
		}
		family = engine.CanonicalID(family)
		v := caps.SupportsNativeResponsesAPI
		upstreamSupportsResponses = &v
	}

	reasoningMode := strings.ToLower(strings.TrimSpace(a.s("reasoning-mode")))
	if c := checkArgs(cmd,
		argCheck{!agentbench.ValidContextTier(ctxTier), fmt.Sprintf("unsupported --context-size %d (choose 131072, 204800, or 262144)", ctxTier)},
		argCheck{scenarioErr != nil, fmt.Sprintf("invalid --scenario: %v", scenarioErr)},
		argCheck{reasoningMode != "off", "unsupported --reasoning-mode (only 'off' is supported for agent-bench run; the observing proxy does not mutate agent request payloads)"},
		argCheck{repeats < 1 || repeats > 10, "--repeats must be in 1..10"},
		argCheck{timeoutSec < 1, "--timeout-seconds must be positive"},
		argCheck{serverPID < 0, "--server-pid must be non-negative"},
	); c >= 0 {
		return c
	}

	outBase := strings.TrimSpace(a.s("out"))
	if outBase == "" {
		dir, err := os.MkdirTemp("", "inferyard-agent-bench-*")
		if err != nil {
			return emitIOError(cmd, err)
		}
		outBase = dir
	} else if err := os.MkdirAll(outBase, 0o755); err != nil {
		return emitIOError(cmd, err)
	}

	ctx, cancel := termCtx()
	defer cancel()

	secRep, secOverridden, secErr := inspectAgentTargetModels(ctx, []string{a.s("model")}, a.b("allow-unsafe-model"), os.Environ())
	if secErr != nil {
		return emitFailure(cmd, exitBlocked, "blocked", modelguard.ErrorCodeBlocked, secErr.Error(), map[string]any{
			"model":           a.s("model"),
			"security_report": secRep.ToMap(),
		})
	}

	var (
		selectedRes *agentbench.Result
		selectedDir string
		runDirs     []string
		lastErr     error
	)
	for rep := 1; rep <= repeats; rep++ {
		if ctx.Err() != nil {
			return emitCancelled(cmd)
		}
		runDir := outBase
		if repeats > 1 {
			runDir = filepath.Join(outBase, fmt.Sprintf("run-%d", rep))
		}
		res, err := agentbench.Run(ctx, agentbench.RunOptions{
			RunDir:                    runDir,
			UpstreamBaseURL:           a.s("endpoint"),
			ServedModel:               a.s("model"),
			ModelDisplayName:          a.s("model"),
			EngineAdapter:             family,
			AgentID:                   agentID,
			AgentBinary:               strings.TrimSpace(a.s("agent-binary")),
			ScenarioID:                scenarioID,
			ContextTier:               ctxTier,
			UpstreamSupportsResponses: upstreamSupportsResponses,
			ServerPID:                 serverPID,
			Timeout:                   time.Duration(timeoutSec) * time.Second,
			SecurityOverride:          secOverridden,
		})
		if err != nil {
			if errors.Is(err, context.Canceled) || ctx.Err() != nil {
				return emitCancelled(cmd)
			}
			if errors.Is(err, agentbench.ErrRunDirOccupied) {
				return emitBlocked(cmd, "out", err.Error())
			}
			lastErr = err
			continue
		}
		runDirs = append(runDirs, runDir)
		selectedRes, selectedDir = res, runDir
		if res != nil && res.Metrics != nil && res.Metrics.CompletionStatus == agentbench.CompletionStatusCompleted {
			break
		}
	}

	if selectedRes == nil {
		msg := "agent benchmark run failed"
		if lastErr != nil {
			msg = lastErr.Error()
		}
		return emitFailure(cmd, exitError, "error", "agent_bench_failed", msg, map[string]any{"detail": msg})
	}

	complete := selectedRes.Metrics != nil && selectedRes.Metrics.CompletionStatus == agentbench.CompletionStatusCompleted
	code := pick(complete, exitOK, exitIncomplete)
	status := pick(complete, "finished", "incomplete")
	comp := pick(complete, "complete", "incomplete")
	lims := []string{}
	if !complete {
		if selectedRes.Metrics != nil && strings.TrimSpace(selectedRes.Metrics.CompletionStatus) != "" {
			lims = append(lims, strings.TrimSpace(selectedRes.Metrics.CompletionStatus))
		} else {
			lims = append(lims, "agent_bench_incomplete")
		}
	}

	details := map[string]any{
		"run_dir":        selectedDir,
		"runs":           runDirs,
		"reasoning_mode": a.s("reasoning-mode"),
		"engine_family":  family,
		"backend":        strings.TrimSpace(a.s("backend")),
		"result":         selectedRes,
	}
	return emitResult(code, commandResult{
		Command:      cmd,
		Status:       status,
		Completeness: comp,
		RunID:        strPtrIf(selectedRes.RunID),
		EvidenceDir:  strPtrIf(selectedDir),
		Limitations:  lims,
		Details:      details,
	})
}

func handleAgentBenchResults(a *parsedOpts) int {
	runDir := a.s("run")
	res, err := agentbench.AnalyzeRun(runDir)
	if err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "agent-bench results: %v\n", err)
		errRes := agentbench.ErrorResult(classifyAgentBenchError(err), &runDir)
		return emitJSONOut("agent-bench results", errRes, exitBlocked)
	}
	return emitJSONOut("agent-bench results", res, exitOK)
}

func classifyAgentBenchError(err error) string {
	if err == nil {
		return "unknown_error"
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "integrity mismatch"):
		return "manifest_integrity_mismatch"
	case strings.Contains(msg, "not sealed"):
		return "manifest_unsealed"
	case strings.Contains(msg, "read manifest.json"):
		return "manifest_missing"
	case strings.Contains(msg, "missing required evidence"):
		return "evidence_missing"
	default:
		return "agent_bench_unreadable"
	}
}
