package runtime

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/engines"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
	"inferyard/internal/scoring"
)

func ExecuteProbe(ctx context.Context, opts SingleRunOptions) RunResult {
	opts.Kind = "check"
	return ExecuteSingleRun(ctx, opts)
}

func ExecuteSingleRun(ctx context.Context, opts SingleRunOptions) RunResult {
	opts.Kind, ctx = cmp.Or(opts.Kind, "run"), pick(ctx != nil, ctx, context.Background())
	startedAt := time.Now()
	logRuntimeRunStarted("single", opts.Kind, opts.Diagnostic, opts.ConfigPath, opts.RerunFrom)
	outcome, err := runSingle(ctx, opts)
	if err != nil {
		res := mapTopLevelError(err)
		logRuntimeRunFinished("single", opts.Kind, res, time.Since(startedAt).Milliseconds())
		return res
	}
	lims := []string{}
	if outcome.reason != "" && outcome.reason != "plan_finished" {
		lims = append(lims, outcome.reason)
	}
	if outcome.summary != nil {
		lims = append(lims, toStringSlice(outcome.summary["limitations"])...)
	}
	details := M{"evidence_only": true, "next_report_command": []string{"inferyard", "report", "--runs", outcome.path, "--out", filepath.Join(filepath.Dir(outcome.path), outcome.runID+"-report")}}
	maps.Copy(details, outcome.observation)
	maps.Copy(details, backendDetailsFromRunDir(outcome.path))
	res := RunResult{
		ExitCode: outcome.code, Status: statusFromCode(outcome.code), Completeness: cmp.Or(asString(outcome.summary["completeness"]), "incomplete"),
		RunID: strPtrNonEmpty(outcome.runID), EvidenceDir: strPtrNonEmpty(outcome.path), Limitations: lims, Details: details,
	}
	logRuntimeRunFinished("single", opts.Kind, res, time.Since(startedAt).Milliseconds())
	return res
}

func ExecuteBatchRun(ctx context.Context, opts BatchRunOptions) RunResult {
	startedAt := time.Now()
	logRuntimeBatchStarted(opts)
	outcome, err := runBatch(pick(ctx != nil, ctx, context.Background()), opts)
	if err == nil {
		var res RunResult
		if res, err = formatBatchRunResult(outcome); err == nil {
			logRuntimeBatchFinished(res, time.Since(startedAt).Milliseconds())
			return res
		}
	}
	res := mapTopLevelError(err)
	logRuntimeBatchFinished(res, time.Since(startedAt).Milliseconds())
	return res
}

func runSingle(ctx context.Context, opts SingleRunOptions) (trialOutcome, error) {
	loaded, parent, parentObs, err := (*config.LoadedConfig)(nil), (*analysis.TrialData)(nil), M(nil), error(nil)
	if opts.RerunFrom != "" {
		loaded, parent, parentObs, err = loadRerun(ctx, opts)
	} else {
		if opts.Loaded != nil {
			cp := *opts.Loaded
			cp.Config, cp.Bundle = compactCopyMap(opts.Loaded.Config), compactCopyMap(opts.Loaded.Bundle)
			loaded = &cp
		} else {
			loaded, err = config.LoadConfigWithBundle(opts.ConfigPath)
		}
		if err == nil && (opts.EndpointURL != "" || opts.ServerPID != nil || opts.ServiceBinding != "" || opts.APIKeyEnv != "") {
			loaded, _, err = bindService(ctx, loaded, serviceBindOptions{opts.EndpointURL, opts.APIKeyEnv, opts.ServiceBinding, opts.ServerPID, opts.ProcessStartTicksFn})
		}
		if err == nil {
			err = setOutputRoot(loaded.Config, opts.OutputRoot)
		}
	}
	if err != nil {
		return trialOutcome{}, err
	}
	cfg, bundle := compactCopyMap(loaded.Config), compactCopyMap(loaded.Bundle)
	plan, err := config.CompileSinglePlan(cfg, bundle, "")
	if err != nil {
		return trialOutcome{}, err
	}
	trials := asMapSlice(plan["trials"])
	if len(trials) == 0 {
		return trialOutcome{}, evidence.NewEvidenceError("trial_not_in_plan")
	}
	lc := *loaded
	lc.Config, lc.Bundle = cfg, bundle
	allowedSec, _ := asFloat64(asMap(asMap(plan["experiment"])["budget"])["max_wall_seconds"])
	return runTrial(ctx, &trialRun{
		plan: plan, trialID: asString(trials[0]["trial_id"]), loaded: &lc, outputRoot: asString(asMap(cfg["output"])["root"]),
		rerunParent: parent, parentObs: parentObs, diagnostic: opts.Diagnostic, recoveryConfirm: opts.RecoveryConfirm,
		recoveryToken: opts.RecoveryToken, recoveryNote: opts.RecoveryNote, preflightFn: opts.PreflightFn,
		adapterFactory: opts.AdapterFactory, samplerFactory: opts.SamplerFactory, guardFn: opts.GuardFn, scorerFn: opts.ScorerFn,
		envFn: opts.EnvironmentFn, processStartTicks: opts.ProcessStartTicksFn, lockPath: opts.LockPath, statePath: opts.StatePath,
		clockNS: adapters.MonotonicNS, scoringCtx: scoring.NewContext(), sourceID: cmp.Or(opts.SourceIdentity, defaultToolSourceID()),
		liveEvents: opts.LiveEvents, engineLogPath: opts.EngineLogPath, workspaceDB: opts.WorkspaceDB,
		single: true, singleKind: opts.Kind, allowedSeconds: allowedSec, securityOverride: opts.SecurityOverride, memoryOverride: opts.MemoryOverride,
	})
}

func setOutputRoot(cfg M, outputRoot string) error {
	if outputRoot == "" {
		return nil
	}
	resolved, err := evidence.ResolvePath(outputRoot)
	if err == nil {
		if asMap(cfg["output"]) == nil {
			cfg["output"] = M{}
		}
		asMap(cfg["output"])["root"] = resolved
	}
	return err
}

func applyEndpointRebind(ctx context.Context, cfg M, opts serviceBindOptions, rerun bool) error {
	ep := asMap(cfg["endpoint"])
	ticksFn := pick(opts.processStartTicks != nil, opts.processStartTicks, platforms.ProcessStartTicks)
	if opts.endpointURL != "" {
		ticks, err := mapProcessStartTicks(ticksFn, *opts.serverPID)
		if err != nil {
			return err
		}
		newURL, err := url.Parse(opts.endpointURL)
		oldURL, oldErr := url.Parse(asString(ep["url"]))
		if err != nil || (rerun && (oldErr != nil || newURL.Hostname() == "")) {
			return preflightErr("invalid_endpoint_url")
		}
		port := cmp.Or(newURL.Port(), pick(newURL.Scheme == "https", "443", "80"))
		if eng := asMap(cfg["engine"]); eng != nil {
			args := toStringSlice(eng["startup_args"])
			if rerun {
				eng["startup_args"] = stringSliceToAny(replaceStartupArgsExpected(args, map[string]string{"--host": newURL.Hostname(), "--port": port}, map[string]string{"--host": oldURL.Hostname()}))
			} else {
				eng["startup_args"] = stringSliceToAny(engines.ReplaceStartupArguments(args, map[string]string{"--host": newURL.Hostname(), "--port": port, "-p": cmp.Or(newURL.Port(), "80")}))
			}
		}
		ep["url"], ep["server_pid"], ep["process_start_ticks"] = opts.endpointURL, int64(*opts.serverPID), ticks
	}
	if opts.apiKeyEnv != "" && !rerun {
		ep["api_key_env"] = opts.apiKeyEnv
	}
	if opts.serviceBindingPath != "" {
		if !evidence.IsLocalConfig(cfg) {
			return preflightErr("local_engine_profile_required")
		}
		id, err := config.HashFile(ctx, opts.serviceBindingPath, "")
		if err != nil {
			return err
		}
		binding, _, err := config.ReadBoundJSON(ctx, id.Path, id.SHA256)
		if err != nil {
			return err
		}
		if _, err = evidence.ValidateLocalBinding(binding, cfg); err != nil {
			return err
		}
		ep["binding_path"], ep["binding_sha256"] = id.Path, id.SHA256
		return nil
	}
	return pick(evidence.IsLocalConfig(cfg) && opts.endpointURL != "", preflightErr("local_engine_service_binding_required"), error(nil))
}

func loadRerun(ctx context.Context, opts SingleRunOptions) (*config.LoadedConfig, *analysis.TrialData, M, error) {
	resolvedRoot, parent, err := validateRerunParent(opts.RerunFrom)
	if err != nil {
		return nil, nil, nil, err
	}
	if opts.EndpointURL == "" || opts.ServerPID == nil {
		return nil, nil, nil, preflightErr("service_binding_requires_endpoint_and_pid")
	}
	cfg, bundle, ticksFn := compactCopyMap(parent.Config), compactCopyMap(parent.Bundle), pick(opts.ProcessStartTicksFn != nil, opts.ProcessStartTicksFn, platforms.ProcessStartTicks)
	var parentObs M
	var origSrc *evidence.ConfigurationSource
	var g errGate
	g.do(func() error {
		return applyEndpointRebind(ctx, cfg, serviceBindOptions{opts.EndpointURL, "", opts.ServiceBinding, opts.ServerPID, ticksFn}, true)
	})
	g.do(func() error {
		parentObs, err = buildRerunParentObservation(resolvedRoot, opts.RerunFrom, parent, cfg, ticksFn)
		return err
	})
	g.do(func() error {
		if opts.APIKeyEnv != "" {
			asMap(cfg["endpoint"])["api_key_env"] = opts.APIKeyEnv
		}
		return setOutputRoot(cfg, opts.OutputRoot)
	})
	g.do(func() error { return config.ValidateRuntimeConfig(cfg) })
	g.do(func() error { origSrc, err = parent.Evidence.ConfigurationSource(); return err })
	if g.err != nil {
		return nil, nil, nil, g.err
	}
	return &config.LoadedConfig{Config: cfg, Bundle: bundle, SourceData: origSrc.Data, SourceMediaType: origSrc.MediaType, SourceMissingReason: origSrc.MissingReason}, parent, parentObs, nil
}

func bindService(ctx context.Context, loaded *config.LoadedConfig, opts serviceBindOptions) (*config.LoadedConfig, M, error) {
	switch {
	case loaded == nil || loaded.Config == nil:
		return nil, nil, evidence.NewEvidenceError("invalid_config")
	case (opts.endpointURL == "") != (opts.serverPID == nil):
		return nil, nil, preflightErr("service_binding_requires_endpoint_and_pid")
	}
	cfg, original := compactCopyMap(loaded.Config), compactCopyMap(asMap(loaded.Config["endpoint"]))
	if err := applyEndpointRebind(ctx, cfg, opts, false); err != nil {
		return nil, nil, err
	}
	if err := config.ValidateRuntimeConfig(cfg); err != nil {
		return nil, nil, err
	}
	nextLoaded := *loaded
	nextLoaded.Config = cfg
	return &nextLoaded, M{"schema_version": int64(evidence.SchemaVersion), "source": pick(opts.endpointURL != "", "operator_binding", "frozen_configuration"), "previous_endpoint": original, "effective_endpoint": asMap(cfg["endpoint"])}, nil
}

func mapProcessStartTicks(fn func(int) (int64, error), pid int) (int64, error) {
	ticks, err := fn(pid)
	switch {
	case err == nil:
		return ticks, nil
	case errors.Is(err, os.ErrNotExist):
		return 0, preflightErr("service_process_unavailable")
	case isErr[*evidence.PreflightError](err):
		return 0, err
	}
	return 0, &evidence.PreflightError{Code: "service_identity_unreadable", Message: strconv.Itoa(pid) + ": " + err.Error()}
}
