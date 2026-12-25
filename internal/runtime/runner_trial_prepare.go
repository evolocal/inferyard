package runtime

import (
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strings"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/engine"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
)

func (tr *trialRun) checkFilesAndService(ctx context.Context, cfg M, files []config.FileIdentity, periodic, service bool) error {
	if tr.adapter != nil && tr.adapter.Origin() != "" {
		cfg = compactCopyMap(cfg)
		if ep := asMap(cfg["endpoint"]); ep != nil {
			ep["url"] = tr.adapter.Origin()
		}
	}
	runGuard := func() error { return pick(service, tr.guardFn, GuardFunc(filesOnlyGuard))(ctx, cfg, files) }
	if tr.single {
		if err := tr.deadline.Check(); err != nil {
			return err
		}
		if !evidence.IsLocalConfig(cfg) {
			if err := runGuard(); err != nil {
				return err
			}
			return tr.deadline.Check()
		}
	}
	if tr.safety == nil {
		budget := asMap(asMap(tr.plan["experiment"])["budget"])
		minDisk, _ := strictInt64(budget["min_disk_bytes"])
		minMem, _ := strictInt64(budget["min_available_memory_bytes"])
		if err := checkDiskMemBudget(ctx, tr.store.Dir(), minDisk, minMem, platforms.DiskFreeBytes, defaultMemAvailableBytes); err != nil {
			return err
		}
	}
	if evidence.IsLocalConfig(cfg) && periodic {
		return nil
	}
	return runGuard()
}

func (tr *trialRun) guard(ctx context.Context, cfg M, files []config.FileIdentity, service, thermal bool) error {
	if err := tr.checkFilesAndService(ctx, cfg, files, false, service); err != nil {
		return err
	}
	if tr.safety != nil {
		return tr.safety.Check(ctx, pick(thermal, "thermal", "boundary"))
	}
	return nil
}

func (tr *trialRun) checkBound(ctx context.Context, cfg M, files []config.FileIdentity, service bool) error {
	if service && (tr.preflightLocalBound || tr.preflightPrismBound) {
		proc, errCode := asMap(tr.identity["process"]), pick(tr.preflightLocalBound, "local_engine_bound_service_changed", "service_process_identity_changed")
		for _, r := range append([]M{proc}, pick(tr.preflightLocalBound, asMapSlice(proc["workers"]), []M(nil))...) {
			pid, pOK := strictInt64(r["pid"])
			expTicks, tOK := strictInt64(r["start_ticks"])
			if !pOK || !tOK {
				return preflightErr(errCode)
			}
			if actual, err := tr.processStartTicks(int(pid)); err != nil || actual != expTicks {
				return preflightErr(errCode)
			}
		}
		return tr.guard(ctx, cfg, files, false, false)
	}
	return tr.guard(ctx, cfg, files, service, false)
}

func (tr *trialRun) enterLockAndAdmit() error {
	if tr.hostLock == nil {
		l, err := acquireHostLock(tr.lockPath, tr.statePath)
		if err != nil {
			return err
		}
		tr.lock, tr.locked = l, true
	} else {
		tr.lock = tr.hostLock
	}
	var g errGate
	if tr.single {
		g.do(func() error {
			return recordServiceReuse(tr.store, pick(tr.parent != nil, tr.parent, tr.rerunParent), tr.cfg, tr.lock, false)
		})
		if tr.singleKind == "run" && !tr.diagnostic {
			g.do(func() error { return config.RequireBundleReview(tr.bundle) })
		}
		if g.err != nil {
			logRuntimeWarn("runtime_trial_admission_blocked", tr.redactor, g.err, "run_id", tr.runID(), "trial_id", tr.trialID, "reason", safeErrorCode(g.err, "preflight_blocked"))
		}
		return g.err
	}
	if tr.serviceBinding != nil {
		g.obs(tr.store, "service_binding", "prepare", "", tr.serviceBinding)
	}
	if !tr.diagnostic {
		g.do(func() error { return config.RequireBundleReview(tr.bundle) })
	}
	g.do(func() error { return recordServiceReuse(tr.store, tr.parent, tr.cfg, tr.lock, true) })
	if g.err == nil && tr.serviceBinding != nil && tr.parent == nil && asString(tr.serviceBinding["transition"]) == "same_process" && tr.lock.State().Dirty {
		g.err = preflightErr("dirty_service_requires_bound_recovery")
	}
	if g.err != nil {
		logRuntimeWarn("runtime_trial_admission_blocked", tr.redactor, g.err, "run_id", tr.runID(), "trial_id", tr.trialID, "reason", safeErrorCode(g.err, "preflight_blocked"))
	}
	return g.err
}

func (tr *trialRun) setupPreflightAndSafety(runCtx context.Context) error {
	exp := asMap(tr.plan["experiment"])
	res, err := tr.preflightFn(runCtx, tr.cfg, PreflightOptions{
		Diagnostic: tr.diagnostic || (tr.single && tr.singleKind != "run"), EnvironmentPolicy: asMap(exp["environment_admission"]),
		Bundle: tr.bundle, ProcessStartTicks: tr.processStartTicks,
		EnvironmentFn: func(envCtx context.Context, _ M) (M, error) { return tr.envFn(envCtx) },
	})
	if err != nil {
		logRuntimeWarn("runtime_preflight_failed", tr.redactor, err, "run_id", tr.runID(), "trial_id", tr.trialID, "reason", safeErrorCode(err, "preflight_blocked"))
		return err
	}
	tr.preflightRes, tr.identity, tr.files = res, compactCopyMap(res.Identity), res.Files
	localEngine, hasProc := evidence.IsLocalConfig(tr.cfg), asMap(tr.identity["process"])["pid"] != nil
	tr.preflightLocalBound = localEngine && tr.defaultPreflight && tr.defaultGuardUsed && hasProc
	tr.preflightPrismBound = !localEngine && tr.defaultPreflight && tr.defaultGuardUsed && hasProc
	var policy M
	if localEngine {
		if policy, err = localSafetyPolicy(tr.plan, tr.cfg); err != nil {
			logRuntimeWarn("runtime_safety_setup_failed", tr.redactor, err, "run_id", tr.runID(), "trial_id", tr.trialID, "reason", safeErrorCode(err, "preflight_blocked"))
			return err
		}
	} else if !tr.single {
		policy = asMap(exp["safety"])
	}
	var g errGate
	if policy != nil {
		sOpts := SafetyOptions{
			Policy: policy, Budget: asMap(exp["budget"]), EnvironmentAdmission: asMap(exp["environment_admission"]),
			DiskPath: tr.store.Dir(), StartEnvironment: asMap(tr.identity["environment"]), ClockNS: tr.clockNS,
			GuardFn: func(c context.Context, periodic bool) error {
				if !periodic {
					return nil
				}
				return tr.checkFilesAndService(c, tr.cfg, tr.files, true, true)
			},
		}
		if !tr.defaultEnvUsed {
			sOpts.EnvironmentFn = tr.envFn
		}
		tr.safety = NewSafetyGuard(tr.cfg, tr.store, sOpts)
		g.obs(tr.store, "safety_policy", "prepare", "", tr.safety.Metadata())
	}
	if !tr.single || localEngine {
		tr.initialGuardChecked = true
		g.do(func() error { return tr.checkBound(runCtx, tr.cfg, tr.files, true) })
	}
	if g.err != nil {
		logRuntimeWarn("runtime_safety_setup_failed", tr.redactor, g.err, "run_id", tr.runID(), "trial_id", tr.trialID, "reason", safeErrorCode(g.err, "preflight_blocked"))
		return g.err
	}
	if tr.safety != nil {
		tr.safety.StartMonitor(runCtx, tr.tripSafety)
	}
	filesAny := make([]any, len(tr.files))
	for i, f := range tr.files {
		filesAny[i] = M{"path": f.Path, "sha256": f.SHA256, "size": f.Size, "device": int64(f.Device), "inode": int64(f.Inode), "mtime_ns": f.MtimeNS}
	}
	tr.identity["files"] = filesAny
	if !localEngine {
		rlh := tr.preflightRes.RuntimeLibraryHashes
		if rlh == nil {
			if rel := asString(asMap(tr.cfg["engine"])["runtime_library_manifest"]); rel != "" {
				if rlh, err = evidence.ReadJSONObject(rel); err != nil {
					logRuntimeWarn("runtime_safety_setup_failed", tr.redactor, err, "run_id", tr.runID(), "trial_id", tr.trialID, "reason", safeErrorCode(err, "evidence_io_error"))
					return err
				}
			} else {
				rlh = M{}
			}
		}
		tr.identity["runtime_library_hashes"] = rlh
	}
	g.obs(tr.store, "environment", "start", "", firstMap(asMap(tr.identity["environment"]), M{}))
	if localEngine {
		g.do(func() error { return admitLocalHostWithBundle(tr.lock, tr.cfg, tr.bundle, tr.preflightRes) })
	}
	if g.err != nil {
		logRuntimeWarn("runtime_safety_setup_failed", tr.redactor, g.err, "run_id", tr.runID(), "trial_id", tr.trialID, "reason", safeErrorCode(g.err, "preflight_blocked"))
	}
	return g.err
}

func (tr *trialRun) prepareAdapterAndBudgets(runCtx context.Context) (M, error) {
	origin := cmp.Or(asString(tr.identity["origin"]), asString(asMap(tr.cfg["endpoint"])["url"]))
	adapterID := asString(asMap(tr.cfg["engine"])["adapter"])
	var err error
	if tr.adapter, err = tr.adapterFactory(tr.cfg, adapters.Options{Origin: origin, Secret: tr.secret, Clock: tr.clockNS, StartTicks: tr.processStartTicks}); err != nil {
		logRuntimeWarn("runtime_adapter_init_failed", tr.redactor, err, "run_id", tr.runID(), "adapter", adapterID, "reason", safeErrorCode(err, "adapter_init_failed"))
		return nil, err
	}
	if tr.preflightLocalBound {
		tr.adapter.SeedVerifiedBinding(tr.cfg, asMap(tr.identity["process"]))
	}
	var g errGate
	if !tr.initialGuardChecked {
		tr.initialGuardChecked = true
		g.do(func() error { return tr.checkBound(runCtx, tr.cfg, tr.files, true) })
	}
	if tr.single {
		g.do(tr.deadline.Check)
	} else if tr.cacheProtocol != "" {
		tr.adapter.SetCacheProtocol(tr.cacheProtocol)
	}
	servicePrepFailed := false
	g.do(func() error {
		if pErr := tr.prepareService(runCtx); pErr != nil {
			servicePrepFailed = true
			return pErr
		}
		return nil
	})
	var budgets M
	g.do(func() error {
		if tid := tr.adapter.TemplateIdentity(); tid != nil {
			tr.identity["template_identity"] = tid
		}
		budgets, err = CollectBudgets(runCtx, tr.adapter, tr.cfg, tr.bundle, tr.selected, tr.effectiveKind())
		return err
	})
	if tr.single {
		g.do(tr.deadline.Check)
	}
	g.obs(tr.store, "token_budgets", "prepare", "", budgets)
	if g.err != nil {
		if !servicePrepFailed {
			logRuntimeWarn("runtime_budget_prepare_failed", tr.redactor, g.err, "run_id", tr.runID(), "reason", safeErrorCode(g.err, "preflight_blocked"))
		}
		return budgets, g.err
	}
	if tr.single {
		return budgets, nil
	}
	outBudget, _ := strictInt64(tr.workload["output_budget_tokens"])
	counts, err := analysis.BindTokenCounts(tr.selected, budgets, outBudget, pick(adapterID == adapters.KVMemAdapterID || adapterID == adapters.NInferAdapterID, "/lab/v1/token-budget", analysis.TokenSource))
	if err != nil {
		logRuntimeWarn("runtime_budget_prepare_failed", tr.redactor, err, "run_id", tr.runID(), "reason", safeErrorCode(err, "preflight_blocked"))
		return nil, err
	}
	targetCheck := analysis.CheckInputTarget(tr.workload, tr.selected, counts)
	if err = tr.store.Observe("input_target_check", "prepare", "", targetCheck); err != nil {
		logRuntimeWarn("runtime_budget_prepare_failed", tr.redactor, err, "run_id", tr.runID(), "reason", safeErrorCode(err, "evidence_io_error"))
		return nil, err
	}
	if status := asString(targetCheck["status"]); status != "not_requested" && status != "matched" {
		err = preflightErr("input_length_target_" + status)
		logRuntimeWarn("runtime_budget_prepare_failed", tr.redactor, err, "run_id", tr.runID(), "reason", "input_length_target_"+status)
		return nil, err
	}
	return budgets, nil
}

func (tr *trialRun) prepareService(ctx context.Context) (retErr error) {
	adapterID := asString(asMap(tr.cfg["engine"])["adapter"])
	defer func() {
		if retErr != nil {
			logRuntimeWarn("runtime_service_prepare_failed", tr.redactor, retErr, "run_id", tr.runID(), "adapter", adapterID, "reason", safeErrorCode(retErr, "service_prepare_failed"))
		}
	}()
	var preIdleProps M
	var g errGate
	if adapters.ObservesBeforeIdle(adapterID) {
		var err error
		if preIdleProps, err = tr.adapter.VerifyProperties(ctx, tr.cfg); err != nil {
			return err
		}
		capEv := tr.adapter.CapabilityEvidence()
		g.obs(tr.store, "service_properties", "pre_idle", "", preIdleProps)
		g.obs(tr.store, "engine_capabilities", "pre_idle", "", capEv)
		g.do(func() error { return tr.observeStartupParameters(adapterID, capEv) })
		if g.err != nil {
			return g.err
		}
	}
	_, epPID, epTicks := endpointProc(tr.cfg)
	oldState := tr.lock.State()
	var recovery M
	if tr.recoveryToken != "" || tr.recoveryConfirm {
		token := pick(tr.recoveryToken == "" && tr.recoveryConfirm && oldState.Dirty, oldState.DirtyToken, tr.recoveryToken)
		note := pick(strings.TrimSpace(tr.recoveryNote) == "" && tr.recoveryConfirm && tr.recoveryToken == "", "manual_recovery_confirmed", tr.recoveryNote)
		if err := tr.lock.VerifyManualRecovery(token, note, epPID, epTicks, func(pid, ticks int64) (bool, error) {
			return isProcessAlive(tr.processStartTicks, int(pid), ticks)
		}); err != nil {
			return err
		}
		recovery = M{"dirty_token": token, "note": note, "old_process_gone": true, "old_run_id": oldState.RunID}
	}
	if oldState.Dirty && recovery == nil && (oldState.ServerPID != epPID || oldState.ProcessStartTicks != epTicks) {
		return preflightErr("dirty_service_requires_bound_recovery")
	}
	tr.idlePending = true
	idleSec, _ := asFloat64(asMap(tr.cfg["execution"])["idle_wait_seconds"])
	ready, err := observeService(ctx, tr.adapter, idleSec, tr.store, "probe", "")
	if err != nil {
		return err
	}
	if !ready {
		if !oldState.Dirty {
			if mErr := markLockDirty(tr.lock, tr.cfg, tr.store.RunID(), "initial_idle_unknown", tr.effectiveKind()); mErr != nil {
				return mErr
			}
		}
		return preflightErr("initial_service_not_idle")
	}
	cleared, err := observeRequestClean(tr.lock, tr.adapter, tr.store, "", "", recovery, false)
	if err != nil {
		return err
	}
	tr.idlePending, recovery = false, firstMap(cleared, recovery)
	if recovery != nil {
		g.obs(tr.store, "recovery", "post_idle", "", recovery)
	}
	if g.err != nil || preIdleProps != nil {
		return g.err
	}
	props, err := tr.adapter.VerifyProperties(ctx, tr.cfg)
	if err != nil {
		return err
	}
	if err = tr.store.Observe("service_properties", "post_idle", "", props); err != nil || adapterID != adapters.PrismAdapterID {
		return err
	}
	capEv := tr.adapter.CapabilityEvidence()
	if capEv == nil && len(props) > 0 {
		if raw, mErr := json.Marshal(props); mErr == nil && len(raw) > 0 {
			capEv = M{"endpoints": M{"/props": M{"available": true, "body": string(raw)}}}
		}
	}
	return tr.observeStartupParameters(adapterID, capEv)
}

func (tr *trialRun) observeStartupParameters(adapterID string, capabilities M) error {
	rawLog := ""
	if excerpt, ok := evidence.ReadStartupLogExcerpt(tr.engineLogPath); ok {
		rawLog = excerpt
		if tr.redactor != nil {
			rawLog = tr.redactor.Text(excerpt)
		}
	}
	verifyCfg := tr.cfg
	if adapterID == adapters.PrismAdapterID && strings.TrimSpace(asString(asMap(tr.cfg["engine"])["family"])) == "" {
		verifyCfg = compactCopyMap(tr.cfg)
		if eng := asMap(verifyCfg["engine"]); eng != nil {
			eng["family"] = "llama-cpp"
		}
	}
	return tr.store.Observe("startup_parameters", "pre_idle", "", evidence.VerifyStartupParameters(verifyCfg, capabilities, rawLog))
}

func CollectBudgets(ctx context.Context, adapter adapters.Adapter, cfg, bundle M, selected []string, kind string) (M, error) {
	cases, planned, execCfg := casesByID(bundle), evidence.PlannedTokenBudgetInputs(cfg, selected, cmp.Or(kind, "run")), asMap(cfg["execution"])
	uniquePrompts, promptIdx, targetIdx := make([]string, 0, len(planned)), make(map[string]int, len(planned)), make([]int, len(planned))
	for i, t := range planned {
		p := pick(t.CaseID != "", asString(cases[t.CaseID]["prompt"]), asString(execCfg[t.Phase+"_prompt"]))
		idx, seen := promptIdx[p]
		if !seen {
			idx = len(uniquePrompts)
			promptIdx[p], uniquePrompts = idx, append(uniquePrompts, p)
		}
		targetIdx[i] = idx
	}
	uniqueBudgets, err := adapter.TokenBudgets(ctx, cfg, uniquePrompts)
	if err != nil {
		return nil, err
	}
	entries, used := make([]any, len(planned)), make([]bool, len(uniquePrompts))
	for i, t := range planned {
		ui := targetIdx[i]
		entries[i] = M{"phase": t.Phase, "case_id": pick[any](t.CaseID != "", t.CaseID, nil), "budget": pick(used[ui], compactCopyMap(uniqueBudgets[ui]), uniqueBudgets[ui])}
		used[ui] = true
	}
	return M{"definition": evidence.TokenBudgetDefinition, "entries": entries}, nil
}

func defaultGuard(ctx context.Context, cfg M, files []config.FileIdentity) error {
	if err := filesOnlyGuard(ctx, cfg, files); err != nil {
		return err
	}
	if evidence.IsLocalConfig(cfg) {
		_, err := adapters.VerifyBoundLocalService(ctx, cfg, files)
		return err
	}
	if len(files) < 2 {
		return preflightErr("identity_file_unreadable")
	}
	_, address, port, err := adapters.ServiceOrigin(asString(asMap(cfg["endpoint"])["url"]), nil)
	if err != nil {
		return err
	}
	_, err = verifyNonLocalProcess(cfg, files[0], files[1], address, port, platforms.PlatformName(), files, PreflightOptions{})
	return err
}

func filesOnlyGuard(_ context.Context, _ M, files []config.FileIdentity) error {
	return pick(slices.ContainsFunc(files, func(it config.FileIdentity) bool { return !it.Unchanged() }), preflightErr("identity_file_changed"), error(nil))
}

func hasLiveQueue(family string) bool {
	caps, ok := engine.CapabilitiesOf(family)
	return ok && caps.SupportsLiveQueue
}

func observeService(ctx context.Context, adapter adapters.Adapter, seconds float64, store *evidence.TrialJournal, phase, key string) (bool, error) {
	phase, timeout, emitErr := cmp.Or(phase, "probe"), durationFromSeconds(seconds), error(nil)
	evFn := func(kind string, payload M) {
		if emitErr == nil && store != nil {
			emitErr = appendJournalEvent(store, kind, phase, key, payload, nil)
		}
	}
	var ok bool
	var err error
	if adapters.IsNative(adapter) {
		ok, err = adapter.WaitReady(ctx, timeout, func(_ string, data any) { p, _ := data.(M); evFn("native_observed", firstMap(p, M{})) })
	} else {
		ok, err = adapter.WaitIdle(ctx, timeout, func(state string, data any) { evFn("idle_observed", adapters.IdleEvidence(adapter, state, data)) })
	}
	return pick(err == nil, ok, false), cmp.Or(err, emitErr)
}

func observeRequestClean(lock *hostlock.Lock, adapter adapters.Adapter, store *evidence.TrialJournal, runID, key string, recovery M, deferMarkClean bool) (M, error) {
	if lock == nil {
		return nil, preflightErr(hostlock.ErrCodeLockNotHeld)
	}
	st, isNative := lock.State(), adapters.IsNative(adapter)
	switch {
	case !st.Dirty || (!isNative && deferMarkClean):
		return nil, nil
	case !isNative || asBool(recovery["old_process_gone"]):
		return nil, lock.MarkClean()
	case runID == "" && adapter.LocalProfile() && adapter.QueueReady() && !adapter.NativeUncertain() && hasLiveQueue(asString(adapter.CapabilityEvidence()["family"])):
		return M{"dirty_token": st.DirtyToken, "old_run_id": st.RunID, "old_process_gone": false, "completion_scope": "native_queue_idle"}, lock.MarkClean()
	}
	state := adapter.LastState()
	if runID != "" && st.RunID == runID && (st.RequestID == key || (deferMarkClean && key != "")) &&
		state != nil && state.Done && adapters.AllowedFinishReason(state.FinishReason, true) &&
		!adapter.NativeUncertain() && (!adapter.LocalProfile() || adapter.QueueReady()) {
		if store != nil {
			if err := store.Observe("native_clean_receipt", "client_complete", key, M{
				"run_id": runID, "request_id": key, "client_request_id": state.RequestID, "dirty_token": st.DirtyToken,
				"completion_scope": "client_http", "basis": "validated_http_response_and_closed_context",
				"finish_reason": state.FinishReason, "missing_reason": "native_lifecycle_unavailable",
			}); err != nil {
				return nil, err
			}
		}
		if deferMarkClean {
			return nil, nil
		}
		return nil, lock.MarkClean()
	}
	return nil, preflightErr("native_dirty_requires_bound_recovery")
}

func appendJournalEvent(store *evidence.TrialJournal, eventType, phase, reqID string, data M, monoNS *int64) error {
	ev := M{"event_type": eventType, "phase": phase, "request_id": pick[any](reqID != "", reqID, nil), "data": data}
	if monoNS != nil {
		ev["monotonic_ns"] = *monoNS
	}
	return store.AppendEvent(ev)
}
