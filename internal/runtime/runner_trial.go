package runtime

import (
	"cmp"
	"context"
	"errors"
	"os"
	stdruntime "runtime"
	"slices"
	"sync"
	"time"
	"unicode/utf8"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/internal/scoring"
	"inferyard/internal/store"
)

type trialRun struct {
	plan, serviceBinding, parentObs, cfg, bundle, trial, workload, identity, durationProtocol M
	trialID, outputRoot, sourceID, singleKind, batchID, relation, parentRunID                 string
	lockPath, statePath, engineLogPath, recoveryToken, recoveryNote                           string
	cacheProtocol, scorerSHA256, secret, reason, safetyReason                                 string
	loaded                                                                                    *config.LoadedConfig
	parent, rerunParent                                                                       *analysis.TrialData
	resumeCaseIDs, selected                                                                   []string
	diagnostic, recoveryConfirm, single, strictOutput, locked, finalizing, securityOverride, memoryOverride bool
	defaultPreflight, defaultGuardUsed, defaultEnvUsed, initialGuardChecked                   bool
	preflightLocalBound, preflightPrismBound, idlePending, endServiceFail                     bool
	allowedSeconds                                                                            float64
	wallBudgetSeconds                                                                         *float64
	hostLock, lock                                                                            *hostlock.Lock
	scoringCtx                                                                                *scoring.Context
	liveEvents                                                                                *evidence.LiveEventEmitter
	workspaceDB                                                                               *store.WorkspaceDB
	preflightFn                                                                               PreflightFunc
	adapterFactory                                                                            AdapterFactoryFunc
	samplerFactory                                                                            SamplerFactoryFunc
	guardFn                                                                                   GuardFunc
	scorerFn                                                                                  ScorerFunc
	envFn                                                                                     EnvironmentFunc
	processStartTicks                                                                         func(pid int) (int64, error)
	clockNS                                                                                   func() int64
	nowFn                                                                                     func() time.Time
	store                                                                                     *evidence.TrialJournal
	redactor                                                                                  *redaction.Redactor
	startedAt                                                                                 time.Time
	adapter                                                                                   adapters.Adapter
	sampler                                                                                   platforms.LiveSampler
	execution                                                                                 *trialRequests
	safety                                                                                    *SafetyGuard
	preflightRes                                                                              PreflightResult
	files                                                                                     []config.FileIdentity
	deadline                                                                                  *trialDeadline
	code                                                                                      int
	mu                                                                                        sync.Mutex
	cancelTrial                                                                               context.CancelFunc
}

func runTrial(ctx context.Context, tr *trialRun) (trialOutcome, error) {
	if err := tr.init(); err != nil {
		return trialOutcome{}, err
	}
	return tr.execute(pick(ctx != nil, ctx, context.Background()))
}

func (tr *trialRun) effectiveKind() string {
	return pick(tr.single, cmp.Or(tr.singleKind, "run"), "run")
}

func (tr *trialRun) runID() string {
	if tr != nil && tr.store != nil {
		return tr.store.RunID()
	}
	return ""
}

func (tr *trialRun) init() error {
	if tr.loaded == nil || tr.loaded.Config == nil || tr.loaded.Bundle == nil {
		return evidence.NewEvidenceError("invalid_trial_input")
	}
	tr.cfg, tr.bundle = compactCopyMap(tr.loaded.Config), compactCopyMap(tr.loaded.Bundle)
	noCustom := tr.preflightFn == nil && tr.adapterFactory == nil && tr.samplerFactory == nil && tr.guardFn == nil && tr.scorerFn == nil && tr.envFn == nil && tr.processStartTicks == nil
	if !tr.single && stdruntime.GOOS == "windows" && noCustom && !slices.Contains(adapters.WindowsBatchAdapters, asString(asMap(tr.cfg["engine"])["adapter"])) {
		return preflightErr("windows_phase2_live_not_supported")
	}
	tr.defaultPreflight, tr.defaultGuardUsed, tr.defaultEnvUsed = tr.preflightFn == nil, tr.guardFn == nil, tr.envFn == nil
	tr.preflightFn = pick(tr.defaultPreflight, PreflightFunc(StaticPreflight), tr.preflightFn)
	tr.adapterFactory = pick(tr.adapterFactory == nil, AdapterFactoryFunc(adapters.BuildAdapter), tr.adapterFactory)
	if tr.samplerFactory == nil {
		tr.samplerFactory = func(sink platforms.TrialSamplerSink, cfg, startEnv M, batch bool) platforms.LiveSampler {
			opts, name := platforms.LiveSamplerOptions{Sink: sink, Config: cfg, StartEnvironment: startEnv}, asString(asMap(cfg["engine"])["adapter"])
			if name == adapters.KVMemAdapterID || name == adapters.NInferAdapterID || (platforms.ResourceCollectorID("") == "windows-resource.v1" && !batch) {
				return platforms.NewMemorySampler(opts)
			}
			return platforms.NewResourceSampler(opts)
		}
	}
	tr.guardFn = pick(tr.defaultGuardUsed, pick(tr.defaultPreflight, GuardFunc(defaultGuard), GuardFunc(filesOnlyGuard)), tr.guardFn)
	if tr.defaultEnvUsed {
		tr.envFn = func(ctx context.Context) (M, error) { return platforms.EnvironmentSnapshot(ctx, nil) }
	}
	tr.processStartTicks, tr.clockNS = pick(tr.processStartTicks == nil, platforms.ProcessStartTicks, tr.processStartTicks), pick(tr.clockNS == nil, adapters.MonotonicNS, tr.clockNS)
	if tr.rerunParent != nil && (tr.parent != nil || len(tr.resumeCaseIDs) > 0) {
		return evidence.NewEvidenceError("rerun_parent_conflicts_with_trial_parent")
	}
	trial, err := trialFor(tr.plan, tr.trialID)
	var g errGate
	g.err = err
	g.do(func() error { return config.ValidateRuntimeConfig(tr.cfg) })
	g.do(func() error { return config.RequireBundleReview(tr.bundle) })
	if g.err != nil {
		return g.err
	}
	exp := asMap(tr.plan["experiment"])
	workload := findByKey(asMapSlice(exp["workloads"]), "workload_id", asString(trial["workload_id"]))
	switch {
	case workload == nil:
		return evidence.NewEvidenceError("trial_not_in_plan")
	case asString(asMap(workload["protocol"])["kind"]) == "duration" && len(tr.resumeCaseIDs) > 0:
		return evidence.NewEvidenceError("duration_resume_requires_new_window")
	}
	if !tr.single {
		tr.allowedSeconds, _ = asFloat64(trial["total_budget_seconds"])
		if tr.wallBudgetSeconds != nil {
			tr.allowedSeconds = min(tr.allowedSeconds, *tr.wallBudgetSeconds)
		}
		if tr.allowedSeconds <= 0 {
			return preflightErr("experiment_wall_budget_exhausted")
		}
	}
	tr.startedAt = time.Now()
	if keyName := asString(asMap(tr.cfg["endpoint"])["api_key_env"]); keyName != "" {
		if tr.secret = os.Getenv(keyName); tr.secret == "" {
			return preflightErr("credential_reference_unavailable")
		}
	}
	srcData, srcMedia, srcMissing := tr.loaded.SourceData, tr.loaded.SourceMediaType, ""
	switch {
	case srcData == nil:
		srcMedia, srcMissing = "", cmp.Or(tr.loaded.SourceMissingReason, "not_persisted")
	case srcMedia != "application/toml" && srcMedia != "application/json":
		return preflightErr("configuration_source_media_type_invalid")
	case !utf8.Valid(srcData):
		return preflightErr("configuration_source_utf8_invalid")
	}
	g.do(func() error {
		return config.ValidateWorkloadInputs(workload, tr.cfg, tr.bundle, asString(exp["profile"]))
	})
	g.do(func() error {
		tr.selected, err = validateTrialSelection(tr.plan, trial, tr.bundle, tr.trialID, tr.resumeCaseIDs, tr.parent)
		return err
	})
	g.do(func() error {
		tr.redactor = redaction.NewRedactor(tr.secret)
		return pick(tr.redactor.ContainsSecret(tr.cfg) || tr.redactor.ContainsSecret(tr.bundle), error(evidence.NewEvidenceError("sensitive_frozen_input")), nil)
	})
	g.do(func() error {
		tr.scorerSHA256, err = pick(tr.scoringCtx != nil, tr.scoringCtx, scoring.NewContext()).Identity("")
		return err
	})
	if g.err != nil {
		return g.err
	}
	ancestor := pick(tr.parent != nil, tr.parent, tr.rerunParent)
	tr.relation = pick(tr.rerunParent != nil, "rerun", pick(len(tr.resumeCaseIDs) > 0, "resume", pick(tr.parent != nil, "repeat", "initial")))
	var parentRunID, parentEventsSHA any
	if ancestor != nil {
		tr.parentRunID = asString(ancestor.Run["run_id"])
		parentRunID, parentEventsSHA = ancestor.Run["run_id"], pick[any](ancestor.HasEventsSHA256, ancestor.EventsSHA256, nil)
	}
	tr.store, err = evidence.OpenTrialJournal(evidence.TrialJournalOptions{
		OutputRoot: tr.outputRoot,
		RunMeta: M{
			"kind": cmp.Or(tr.singleKind, "run"), "execution_mode": pick(tr.single, "single", "experiment"), "origin": "measured",
			"schema_version": int64(evidence.SchemaVersion), "experiment_id": exp["experiment_id"], "trial_id": tr.trialID, "plan_sha256": tr.plan["plan_sha256"],
			"parent_run_id": parentRunID, "relation": tr.relation, "tool_version": runtimeToolVersion,
			"tool_source_sha256": cmp.Or(tr.sourceID, defaultToolSourceID()), "definition_versions": exp["definition_versions"],
			"resumed_case_ids": stringSliceToAny(tr.resumeCaseIDs), "diagnostic": tr.diagnostic,
		},
		Plan:      tr.plan,
		Selection: M{"schema_version": int64(evidence.SchemaVersion), "trial_id": tr.trialID, "case_ids": stringSliceToAny(tr.selected), "scorer_sha256": tr.scorerSHA256, "parent_events_sha256": parentEventsSHA},
		Config:    tr.cfg, Bundle: tr.bundle, ConfigSourceBytes: srcData, ConfigSourceMediaType: srcMedia, ConfigSourceMissingReason: srcMissing,
		Redactor: tr.redactor, LiveEvents: tr.liveEvents, MonotonicNS: tr.clockNS,
	})
	if err != nil {
		return err
	}
	if tr.rerunParent != nil && tr.parentObs != nil {
		if err = tr.store.Observe("parent", "prepare", "", tr.parentObs); err != nil {
			if closeErr := tr.store.Close(); closeErr != nil {
				logRuntimeWarn("runtime_store_close_failed", tr.redactor, closeErr, "run_id", tr.runID())
			}
			return err
		}
	}
	tr.trial, tr.workload, tr.strictOutput, tr.cacheProtocol = trial, workload, evidence.FixedOutputEnabled(workload), asString(workload["cache_protocol"])
	if proto := asMap(workload["protocol"]); asString(proto["kind"]) == "duration" {
		tr.durationProtocol = proto
	}
	tr.identity, tr.reason, tr.deadline = M{}, "plan_finished", newTrialDeadline(tr.startedAt, tr.allowedSeconds, tr.single, tr.nowFn)
	return nil
}

func (tr *trialRun) tripSafety(err error) {
	reason := safeErrorCode(err, "runtime_safety_check_failed")
	tr.mu.Lock()
	tr.safetyReason = cmp.Or(tr.safetyReason, reason)
	exec, fin, cancel := tr.execution, tr.finalizing, tr.cancelTrial
	tr.mu.Unlock()
	logRuntimeWarn("runtime_safety_tripped", tr.redactor, err, "run_id", tr.runID(), "trial_id", tr.trialID, "reason", reason)
	if exec != nil {
		exec.SetCancellationReason(reason)
	}
	if !fin && cancel != nil {
		cancel()
	}
}

func (tr *trialRun) getSafetyReason() string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return tr.safetyReason
}

func (tr *trialRun) classifyError(ctx context.Context, err error) (bool, error) {
	if isErr[*evidence.UnsupportedFormatError](err) {
		tr.code, tr.reason = 2, "unsupported_format"
		return true, err
	}
	if sr := tr.getSafetyReason(); sr != "" || tr.deadline.Expired() || errors.Is(err, context.Canceled) || ctx.Err() != nil {
		tr.code, tr.reason = pick(sr != "" || tr.deadline.Expired(), 3, 130), pick(sr != "", sr, pick(tr.deadline.Expired(), tr.deadline.reason, "user_cancelled"))
		if tr.single && tr.idlePending && tr.lock != nil && !tr.lock.State().Dirty {
			if mErr := markLockDirty(tr.lock, tr.cfg, tr.store.RunID(), "initial_idle_unknown", tr.effectiveKind()); mErr != nil {
				logRuntimeWarn("runtime_hostlock_dirty_failed", tr.redactor, mErr, "run_id", tr.runID())
				tr.code, tr.reason = 4, safeErrorCode(mErr, "evidence_io_error")
			}
		}
		return false, nil
	}
	switch {
	case isErr[*evidence.PreflightError](err) || isErr[*hostlock.Error](err) || isErr[*evidence.ContractError](err):
		tr.code, tr.reason = pick(tr.execution != nil && tr.execution.FormalStarted, 3, 2), safeErrorCode(err, "preflight_blocked")
	case isErr[*evidence.EvidenceError](err) || isErr[*os.PathError](err) || errors.Is(err, os.ErrNotExist) || errors.Is(err, os.ErrPermission):
		tr.code, tr.reason = 4, safeErrorCode(err, "evidence_io_error")
	default:
		tr.code, tr.reason = 4, "tool_internal_error"
	}
	return false, nil
}

func (tr *trialRun) execute(ctx context.Context) (trialOutcome, error) {
	logRuntimeTrialStarted(tr)
	trialCtx, stopDeadline := tr.deadline.Start(ctx)
	runCtx, cancelRun := context.WithCancel(trialCtx)
	tr.mu.Lock()
	tr.cancelTrial = cancelRun
	tr.mu.Unlock()
	var rethrowErr error
	func() {
		defer func() {
			tr.mu.Lock()
			tr.finalizing = true
			tr.mu.Unlock()
			stopDeadline()
			cancelRun()
			if tr.safety != nil {
				tr.safety.Close()
			}
			if sr := tr.getSafetyReason(); tr.code == 0 && sr != "" {
				tr.code, tr.reason = 3, sr
			}
			if !tr.endServiceFail && tr.execution != nil {
				if err := tr.execution.CleanTrial(); err != nil {
					logRuntimeWarn("runtime_trial_clean_failed", tr.redactor, err, "run_id", tr.runID())
					if tr.code == 0 {
						tr.code, tr.reason = 4, safeErrorCode(err, "evidence_io_error")
					}
				}
			}
			var biSummary M
			if tr.execution != nil {
				biSummary = tr.execution.TakePooledBlockIntervalsSummary()
			}
			tr.finishAndSeal(biSummary)
		}()
		var budgets M
		var err error
		if err = tr.enterLockAndAdmit(); err == nil {
			tr.beginWorkspaceRun(ctx)
			if err = tr.setupPreflightAndSafety(runCtx); err == nil {
				if budgets, err = tr.prepareAdapterAndBudgets(runCtx); err == nil {
					err = tr.executeWorkload(runCtx, budgets)
				}
			}
		}
		if err != nil {
			if rethrow, rErr := tr.classifyError(ctx, err); rethrow {
				rethrowErr = rErr
			}
		}
	}()
	if rethrowErr != nil {
		logRuntimeTrialFinished(tr, time.Since(tr.startedAt).Milliseconds())
		return trialOutcome{}, rethrowErr
	}
	td, err := analysis.ReadTrial(tr.store.Dir(), analysis.ReadTrialOptions{AllowUnsealed: false})
	if tr.workspaceDB != nil {
		tr.sealWorkspaceRun(td)
	}
	var summary M
	if err != nil {
		logRuntimeError("runtime_trial_read_failed", tr.redactor, err, "run_id", tr.runID(), "evidence_dir", tr.store.Dir())
		if !tr.single {
			logRuntimeTrialFinished(tr, time.Since(tr.startedAt).Milliseconds())
			return trialOutcome{}, err
		}
		tr.code, tr.reason = 4, safeErrorCode(err, "evidence_reconstruction_failed")
	} else {
		summary = td.Summary
	}
	if tr.code == 0 && tr.execution != nil && tr.execution.Unscorable {
		tr.code, tr.reason = 3, pick(tr.single, "unscorable_case", tr.reason)
	}
	obs := M{}
	if tr.adapter != nil && tr.adapter.CapabilityEvidence() != nil {
		obs["engine_observation"] = compactCopyMap(tr.adapter.CapabilityEvidence())
	}
	logRuntimeTrialFinished(tr, time.Since(tr.startedAt).Milliseconds())
	return trialOutcome{tr.code, tr.store.RunID(), tr.store.Dir(), tr.reason, summary, obs, td}, nil
}

func (tr *trialRun) finishAndSeal(biSummary M) {
	runID := tr.runID()
	defer func() {
		if tr.store != nil {
			if err := tr.store.Close(); err != nil {
				logRuntimeWarn("runtime_store_close_failed", tr.redactor, err, "run_id", runID)
				if tr.code == 0 {
					tr.code, tr.reason = 4, safeErrorCode(err, "evidence_io_error")
				}
			}
		}
		if tr.locked && tr.lock != nil {
			if err := tr.lock.Release(); err != nil {
				logRuntimeWarn("runtime_hostlock_release_failed", tr.redactor, err, "run_id", runID)
			}
		}
	}()
	if tr.sampler != nil {
		if !tr.single {
			tr.sampler.SetPhase("finalizing")
		}
		if err := tr.sampler.Stop(); err != nil {
			logRuntimeWarn("runtime_sampler_stop_failed", tr.redactor, err, "run_id", runID)
			if tr.code == 0 {
				tr.code, tr.reason = 4, "sampler_failed"
			}
		}
	}
	if tr.adapter != nil {
		if err := tr.adapter.Close(); err != nil {
			logRuntimeWarn("runtime_adapter_close_failed", tr.redactor, err, "run_id", runID)
			if tr.code == 0 {
				tr.code, tr.reason = 4, "adapter_cleanup_failed"
			}
		}
	}
	if tr.store == nil || (tr.single && tr.store.Sealed()) {
		return
	}
	var g errGate
	if tr.safety != nil {
		last := tr.safety.Last()
		g.obs(tr.store, "safety_check", "finalizing", "", M{"stop_reason": pick[any](tr.reason != "plan_finished", tr.reason, nil), "last": pick[any](last != nil, last, nil)})
	}
	g.do(func() error {
		if hasID, err := tr.store.HasObservation("identity", "", ""); err != nil || hasID {
			return err
		}
		return tr.store.Observe("identity", "finalizing", "", firstMap(tr.identity, M{}))
	})
	g.do(func() error {
		if tr.single {
			if hasEnd, err := tr.store.HasObservation("environment", "end", ""); err != nil || hasEnd {
				return err
			}
		}
		if snap, err := tr.envFn(context.Background()); err != nil {
			return err
		} else {
			return tr.store.Observe("environment", "end", "", firstMap(snap, M{}))
		}
	})
	if !tr.single {
		g.obs(tr.store, "execution_budget", "finalizing", "", M{
			"schema_version": int64(evidence.SchemaVersion), "run_id": tr.store.RunID(),
			"allocated_seconds": tr.allowedSeconds, "elapsed_seconds": max(time.Since(tr.startedAt).Seconds(), 0),
			"includes": "preflight_through_cleanup_excludes_final_seal",
		})
	}
	if biSummary != nil {
		g.obs(tr.store, "block_intervals_summary", "finalizing", "", biSummary)
	}
	g.ev(tr.store, "run_stopped", "finalizing", "", M{"reason": pick(tr.single && tr.reason == "", "tool_interrupted", tr.reason)}, nil)
	g.do(func() error {
		var sealOpts evidence.TrialSealOptions
		if tr.adapter != nil && tr.adapter.CapabilityEvidence() != nil {
			sealOpts.EngineObservation = compactCopyMap(tr.adapter.CapabilityEvidence())
		}
		if tr.securityOverride || tr.memoryOverride {
			sealOpts.Extra = map[string]any{}
			if tr.securityOverride {
				sealOpts.Extra["security_override"] = true
			}
			if tr.memoryOverride {
				sealOpts.Extra["memory_override"] = true
			}
		}
		_, err := tr.store.Seal(sealOpts)
		return err
	})
	if g.err != nil {
		logRuntimeError("runtime_evidence_seal_failed", tr.redactor, g.err, "run_id", runID, "reason", safeErrorCode(g.err, "evidence_io_error"))
		if tr.code == 0 {
			tr.code, tr.reason = 4, safeErrorCode(g.err, "evidence_io_error")
		}
	}
}
