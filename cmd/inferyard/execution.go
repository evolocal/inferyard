package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"inferyard/internal/config"
	"inferyard/internal/evidence"
	rt "inferyard/internal/runtime"
)

func emitRuntimeResult(cmd string, res rt.RunResult) int {
	if res.Stderr != "" {
		_, _ = fmt.Fprint(os.Stderr, res.Stderr)
	}
	var det any
	if len(res.Details) > 0 {
		det = res.Details
	}
	return emitResult(res.ExitCode, commandResult{
		Command: cmd, Status: res.Status, Completeness: res.Completeness,
		RunID: res.RunID, EvidenceDir: res.EvidenceDir, Limitations: res.Limitations, Details: det,
	})
}

func validateExecEndpointAndPID(cmd, endpointURL string, pid int) (int, bool) {
	if err := config.ValidateEndpoint(endpointURL); err != nil {
		return emitCmdError(cmd, err, cmdErrCfg{}), false
	}
	if pid <= 0 {
		return emitBlocked(cmd, "endpoint.server_pid", "must be positive"), false
	}
	return exitOK, true
}

func resolveOptionalExecPaths(cmd string, fs *flag.FlagSet, pairs ...struct{ name, raw string; dst *string }) (int, bool) {
	for _, p := range pairs {
		if flagWasSet(fs, p.name) {
			resolved, err := evidence.ResolvePath(p.raw)
			if err != nil {
				return emitIOFailure(cmd, ""), false
			}
			*p.dst = resolved
		}
	}
	return exitOK, true
}

func runProbe(args []string) int {
	fs := flag.NewFlagSet("probe", flag.ContinueOnError)
	configFlag := fs.String("config", "", "configuration TOML/JSON path (required)")
	recoveryConfirmFlag := fs.String("recovery-confirm", "", "dirty host-state recovery token")
	recoveryNoteFlag := fs.String("recovery-note", "", "operator recovery confirmation note")
	if code, ok := parseFlags(fs, "probe", args, flagSpec{required: []string{"config"}}); !ok {
		return code
	}
	if (*recoveryConfirmFlag != "") != (*recoveryNoteFlag != "") {
		return emitArgumentError("probe", "recovery confirmation and note must be provided together")
	}
	resolvedCfg, err := evidence.ResolvePath(*configFlag)
	if err != nil {
		return emitIOFailure("probe", "")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return emitRuntimeResult("probe", rt.ExecuteProbe(ctx, rt.SingleRunOptions{
		ConfigPath: resolvedCfg, RecoveryToken: *recoveryConfirmFlag, RecoveryNote: *recoveryNoteFlag,
		LiveEvents: evidence.NewLiveEventEmitter(nil),
	}))
}

func runExec(args []string) int {
	const cmd = "run"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	configFlag := fs.String("config", "", "single-service configuration TOML/JSON path")
	rerunFromFlag := fs.String("rerun-from", "", "sealed single run directory to rerun on a fresh service")
	planFlag := fs.String("plan", "", "frozen plan directory or plan.json path")
	diagnosticFlag := fs.Bool("diagnostic", false, "mark run as diagnostic (non-formal)")
	outputRootFlag := fs.String("output-root", "", "output root directory (required with --plan; optional with --rerun-from)")
	workloadFlag := fs.String("workload", "", "next workload ID for explicit service handoff")
	handoffNoteFlag := fs.String("handoff-note", "", "operator handoff note for workload transition")
	serviceBindingFlag := fs.String("service-binding", "", "bound local-engine-binding.v1 JSON path")
	endpointURLFlag := fs.String("endpoint-url", "", "loopback service endpoint URL override")
	serverPIDFlag := fs.Int("server-pid", 0, "service process ID override")
	apiKeyEnvFlag := fs.String("api-key-env", "", "environment variable name holding optional bearer API key")
	recoveryConfirmFlag := fs.String("recovery-confirm", "", "dirty host-state recovery token")
	recoveryNoteFlag := fs.String("recovery-note", "", "operator recovery confirmation note")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{noFalse: []string{"diagnostic"}}); !ok {
		return code
	}
	hasCfg, hasRerun, hasPlan := flagWasSet(fs, "config"), flagWasSet(fs, "rerun-from"), flagWasSet(fs, "plan")
	originCount := 0
	for _, s := range []bool{hasCfg, hasRerun, hasPlan} {
		if s {
			originCount++
		}
	}
	if originCount == 0 {
		return emitArgumentError(cmd, "one of the arguments --config --rerun-from --plan is required")
	}
	if originCount > 1 {
		return emitArgumentError(cmd, "arguments --config, --rerun-from, and --plan are mutually exclusive")
	}
	hasOutRoot, hasBinding := flagWasSet(fs, "output-root"), flagWasSet(fs, "service-binding")
	hasEndpoint, hasPID, hasAPIKey := flagWasSet(fs, "endpoint-url"), flagWasSet(fs, "server-pid"), flagWasSet(fs, "api-key-env")
	if hasPlan && !hasOutRoot {
		return emitArgumentError(cmd, "--plan requires --output-root")
	}
	if (*workloadFlag != "" || *handoffNoteFlag != "") && !hasPlan {
		return emitArgumentError(cmd, "workload and handoff options require experiment execution")
	}
	if hasBinding && (!(hasPlan || hasRerun) || !hasEndpoint || !hasPID) {
		return emitArgumentError(cmd, "--service-binding requires an explicit rerun or experiment binding")
	}
	if (hasEndpoint || hasPID || hasOutRoot || hasAPIKey) && !(hasRerun || hasPlan) {
		return emitArgumentError(cmd, "endpoint/PID overrides require rerun or experiment execution")
	}
	if hasRerun {
		if !(hasEndpoint && hasPID) {
			return emitArgumentError(cmd, "rerun requires --endpoint-url and --server-pid")
		}
		if code, ok := validateExecEndpointAndPID(cmd, *endpointURLFlag, *serverPIDFlag); !ok {
			return code
		}
	}
	if hasPlan {
		if hasEndpoint != hasPID {
			return emitArgumentError(cmd, "service binding requires both endpoint and PID")
		}
		if hasEndpoint {
			if code, ok := validateExecEndpointAndPID(cmd, *endpointURLFlag, *serverPIDFlag); !ok {
				return code
			}
		}
	}
	if (*recoveryConfirmFlag != "") != (*recoveryNoteFlag != "") {
		return emitArgumentError(cmd, "recovery confirmation and note must be provided together")
	}

	var resolvedCfg, resolvedRerun, resolvedPlan, resolvedOutRoot, resolvedBinding string
	if code, ok := resolveOptionalExecPaths(cmd, fs,
		struct{ name, raw string; dst *string }{"config", *configFlag, &resolvedCfg},
		struct{ name, raw string; dst *string }{"rerun-from", *rerunFromFlag, &resolvedRerun},
		struct{ name, raw string; dst *string }{"plan", *planFlag, &resolvedPlan},
		struct{ name, raw string; dst *string }{"output-root", *outputRootFlag, &resolvedOutRoot},
		struct{ name, raw string; dst *string }{"service-binding", *serviceBindingFlag, &resolvedBinding},
	); !ok {
		return code
	}
	var pidPtr *int
	if hasPID {
		v := *serverPIDFlag
		pidPtr = &v
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	emitter := evidence.NewLiveEventEmitter(nil)
	if hasPlan {
		return emitRuntimeResult(cmd, rt.ExecuteBatchRun(ctx, rt.BatchRunOptions{
			PlanDir: resolvedPlan, OutputRoot: resolvedOutRoot, Workload: *workloadFlag,
			EndpointURL: *endpointURLFlag, ServerPID: pidPtr, APIKeyEnv: *apiKeyEnvFlag,
			ServiceBinding: resolvedBinding, HandoffNote: *handoffNoteFlag, Diagnostic: *diagnosticFlag,
			RecoveryToken: *recoveryConfirmFlag, RecoveryNote: *recoveryNoteFlag, LiveEvents: emitter, Stderr: os.Stderr,
		}))
	}
	return emitRuntimeResult(cmd, rt.ExecuteSingleRun(ctx, rt.SingleRunOptions{
		ConfigPath: resolvedCfg, RerunFrom: resolvedRerun, OutputRoot: resolvedOutRoot, Diagnostic: *diagnosticFlag,
		EndpointURL: *endpointURLFlag, ServerPID: pidPtr, APIKeyEnv: *apiKeyEnvFlag,
		ServiceBinding: resolvedBinding, HandoffNote: *handoffNoteFlag,
		RecoveryToken: *recoveryConfirmFlag, RecoveryNote: *recoveryNoteFlag, LiveEvents: emitter,
	}))
}

func runResume(args []string) int {
	const cmd = "resume"
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	fromRunFlag := fs.String("from-run", "", "unfinished batch trial run directory to resume (required)")
	workloadFlag := fs.String("workload", "", "workload ID confirmation for resumed trial")
	handoffNoteFlag := fs.String("handoff-note", "", "operator handoff note for replaced service")
	serviceBindingFlag := fs.String("service-binding", "", "bound local-engine-binding.v1 JSON path")
	endpointURLFlag := fs.String("endpoint-url", "", "loopback service endpoint URL override")
	serverPIDFlag := fs.Int("server-pid", 0, "service process ID override")
	apiKeyEnvFlag := fs.String("api-key-env", "", "environment variable name holding optional bearer API key")
	recoveryConfirmFlag := fs.String("recovery-confirm", "", "dirty host-state recovery token")
	recoveryNoteFlag := fs.String("recovery-note", "", "operator recovery confirmation note")
	if code, ok := parseFlags(fs, cmd, args, flagSpec{required: []string{"from-run"}}); !ok {
		return code
	}
	hasBinding, hasEndpoint, hasPID := flagWasSet(fs, "service-binding"), flagWasSet(fs, "endpoint-url"), flagWasSet(fs, "server-pid")
	if hasBinding && (!hasEndpoint || !hasPID) {
		return emitArgumentError(cmd, "--service-binding requires an explicit rerun or experiment binding")
	}
	if hasEndpoint != hasPID {
		return emitArgumentError(cmd, "service binding requires both endpoint and PID")
	}
	if hasEndpoint {
		if code, ok := validateExecEndpointAndPID(cmd, *endpointURLFlag, *serverPIDFlag); !ok {
			return code
		}
	}
	if (*recoveryConfirmFlag != "") != (*recoveryNoteFlag != "") {
		return emitArgumentError(cmd, "recovery confirmation and note must be provided together")
	}
	var resolvedFromRun, resolvedBinding string
	if code, ok := resolveOptionalExecPaths(cmd, fs,
		struct{ name, raw string; dst *string }{"from-run", *fromRunFlag, &resolvedFromRun},
		struct{ name, raw string; dst *string }{"service-binding", *serviceBindingFlag, &resolvedBinding},
	); !ok {
		return code
	}
	var pidPtr *int
	if hasPID {
		v := *serverPIDFlag
		pidPtr = &v
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return emitRuntimeResult(cmd, rt.ExecuteBatchRun(ctx, rt.BatchRunOptions{
		ResumeFrom: resolvedFromRun, Workload: *workloadFlag, EndpointURL: *endpointURLFlag, ServerPID: pidPtr,
		APIKeyEnv: *apiKeyEnvFlag, ServiceBinding: resolvedBinding, HandoffNote: *handoffNoteFlag,
		RecoveryToken: *recoveryConfirmFlag, RecoveryNote: *recoveryNoteFlag,
		LiveEvents: evidence.NewLiveEventEmitter(nil), Stderr: os.Stderr,
	}))
}
