package runtime

import (
	"context"

	"inferyard/internal/adapters"
	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

func (tr *trialRun) confirmIncarnation(includeWorkers bool, errCode string) error {
	proc := asMap(tr.identity["process"])
	rows := []map[string]any{proc}
	if includeWorkers {
		rows = append(rows, asMapSlice(proc["workers"])...)
	}
	for _, r := range rows {
		pid, pOK := strictInt64(r["pid"])
		expTicks, tOK := strictInt64(r["start_ticks"])
		if !pOK || !tOK {
			return &evidence.PreflightError{Code: errCode}
		}
		actual, err := tr.deps.ProcessStartTicks(int(pid))
		if err != nil || actual != expTicks {
			return &evidence.PreflightError{Code: errCode}
		}
	}
	return nil
}

func (tr *trialRun) checkFilesAndService(ctx context.Context, cfg map[string]any, files []config.FileIdentity, periodic, service bool) error {
	cfg = transportConfig(cfg, tr.adapter)
	if tr.single {
		if err := tr.deadline.Check(); err != nil {
			return err
		}
		if !evidence.IsLocalConfig(cfg) {
			if service {
				if err := tr.deps.Guard(ctx, cfg, files); err != nil {
					return err
				}
			} else if err := filesOnlyGuard(ctx, cfg, files); err != nil {
				return err
			}
			return tr.deadline.Check()
		}
	}
	if tr.safety == nil {
		budget := asMap(asMap(tr.plan["experiment"])["budget"])
		if minDisk, ok := strictInt64(budget["min_disk_bytes"]); ok && minDisk > 0 {
			free, err := platforms.DiskFreeBytes(platforms.ExistingAncestor(tr.store.Dir()))
			if err != nil {
				return err
			}
			if free < minDisk {
				return &evidence.PreflightError{Code: "disk_safety_budget_reached"}
			}
		}
		if minMem, ok := strictInt64(budget["min_available_memory_bytes"]); ok && minMem > 0 {
			avail, err := defaultMemAvailableBytes(ctx)
			if err != nil {
				return &evidence.PreflightError{Code: "system_memory_unavailable", Message: err.Error()}
			}
			if avail < minMem {
				return &evidence.PreflightError{Code: "memory_safety_budget_reached"}
			}
		}
	}
	if !(evidence.IsLocalConfig(cfg) && periodic) {
		if service {
			return tr.deps.Guard(ctx, cfg, files)
		}
		return filesOnlyGuard(ctx, cfg, files)
	}
	return nil
}

func (tr *trialRun) guard(ctx context.Context, cfg map[string]any, files []config.FileIdentity, service, thermal bool) error {
	if err := tr.checkFilesAndService(ctx, cfg, files, false, service); err != nil {
		return err
	}
	if tr.safety == nil {
		return nil
	}
	stage := "boundary"
	if thermal {
		stage = "thermal"
	}
	return tr.safety.Check(ctx, stage)
}

func (tr *trialRun) guardBound(ctx context.Context) error {
	switch {
	case tr.preflightLocalBound:
		if err := tr.confirmIncarnation(true, "local_engine_bound_service_changed"); err != nil {
			return err
		}
		return tr.guard(ctx, tr.cfg, tr.files, false, false)
	case tr.preflightPrismBound:
		if err := tr.confirmIncarnation(false, "service_process_identity_changed"); err != nil {
			return err
		}
		return tr.guard(ctx, tr.cfg, tr.files, false, false)
	default:
		return tr.guard(ctx, tr.cfg, tr.files, true, false)
	}
}

func (tr *trialRun) requestGuard(ctx context.Context, cfg map[string]any, files []config.FileIdentity, service bool) error {
	if tr.preflightPrismBound && service {
		if err := tr.confirmIncarnation(false, "service_process_identity_changed"); err != nil {
			return err
		}
		return tr.guard(ctx, cfg, files, false, false)
	}
	return tr.guard(ctx, cfg, files, service, false)
}

func (tr *trialRun) enterLockAndAdmit() error {
	if tr.opts.HostLock == nil {
		l, err := acquireHostLock(tr.deps.LockPath, tr.deps.StatePath)
		if err != nil {
			return err
		}
		tr.lock = l
		tr.locked = true
	} else {
		tr.lock = tr.opts.HostLock
	}
	if !tr.single {
		if tr.opts.ServiceBinding != nil {
			if err := tr.store.Observe("service_binding", "prepare", "", tr.opts.ServiceBinding); err != nil {
				return err
			}
		}
		if !tr.opts.Diagnostic {
			if err := config.RequireBundleReview(tr.bundle); err != nil {
				return err
			}
		}
		if err := RecordServiceReuse(tr.store, tr.opts.Parent, tr.cfg, tr.lock, true); err != nil {
			return err
		}
		if tr.opts.ServiceBinding != nil && tr.opts.Parent == nil &&
			asString(tr.opts.ServiceBinding["transition"]) == "same_process" && tr.lock.State().Dirty {
			return &evidence.PreflightError{Code: "dirty_service_requires_bound_recovery"}
		}
		return nil
	}
	parent := tr.opts.Parent
	if parent == nil {
		parent = tr.opts.RerunParent
	}
	if err := RecordServiceReuse(tr.store, parent, tr.cfg, tr.lock, false); err != nil {
		return err
	}
	if tr.profile.Kind == "run" && !tr.opts.Diagnostic {
		review := tr.profile.Review
		if review == nil {
			review = config.RequireBundleReview
		}
		return review(tr.bundle)
	}
	return nil
}

func (tr *trialRun) setupPreflightAndSafety(runCtx context.Context) error {
	diag := tr.opts.Diagnostic || (tr.single && tr.profile != nil && tr.profile.Kind != "run")
	exp := asMap(tr.plan["experiment"])
	res, err := tr.deps.Preflight(runCtx, tr.cfg, PreflightOptions{
		Diagnostic: diag, EnvironmentPolicy: asMap(exp["environment_admission"]),
		Bundle: tr.bundle, ProcessStartTicks: tr.deps.ProcessStartTicks,
		EnvironmentFn: func(envCtx context.Context, _ map[string]any) (map[string]any, error) {
			return tr.deps.Environment(envCtx)
		},
	})
	if err != nil {
		return err
	}
	tr.preflightRes = res
	tr.identity = compactCopyMap(res.Identity)
	tr.files = res.Files
	localEngine := evidence.IsLocalConfig(tr.cfg)
	hasProc := asMap(tr.identity["process"]) != nil && asMap(tr.identity["process"])["pid"] != nil
	tr.preflightLocalBound = localEngine && tr.defaultPreflight && tr.defaultGuardUsed && hasProc
	tr.preflightPrismBound = !localEngine && tr.defaultPreflight && tr.defaultGuardUsed && hasProc
	if err := tr.startSafety(runCtx, localEngine); err != nil {
		return err
	}
	tr.identity["files"] = fileIdentitiesToMaps(tr.files)
	if !localEngine {
		if tr.preflightRes.RuntimeLibraryHashes != nil {
			tr.identity["runtime_library_hashes"] = tr.preflightRes.RuntimeLibraryHashes
		} else if rel := asString(asMap(tr.cfg["engine"])["runtime_library_manifest"]); rel != "" {
			obj, rErr := evidence.ReadJSONObject(rel)
			if rErr != nil {
				return rErr
			}
			tr.identity["runtime_library_hashes"] = obj
		} else {
			tr.identity["runtime_library_hashes"] = map[string]any{}
		}
	}
	envSnap := asMap(tr.identity["environment"])
	if envSnap == nil {
		envSnap = map[string]any{}
	}
	if err := tr.store.Observe("environment", "start", "", envSnap); err != nil {
		return err
	}
	if localEngine {
		return AdmitLocalHostWithBundle(tr.lock, tr.cfg, tr.bundle, tr.preflightRes)
	}
	return nil
}

func (tr *trialRun) startSafety(runCtx context.Context, localEngine bool) error {
	var (
		policy map[string]any
		err    error
	)
	exp := asMap(tr.plan["experiment"])
	if localEngine {
		policy, err = LocalSafetyPolicy(tr.plan, tr.cfg)
		if err != nil {
			return err
		}
	} else if !tr.single {
		policy = asMap(exp["safety"])
	}
	if policy != nil {
		safetyOpts := SafetyOptions{
			Policy: policy, Budget: asMap(exp["budget"]),
			EnvironmentAdmission: asMap(exp["environment_admission"]),
			DiskPath: tr.store.Dir(),
			StartEnvironment: asMap(tr.identity["environment"]),
			GuardFn: func(checkCtx context.Context, periodic bool) error {
				if !periodic {
					return nil
				}
				return tr.checkFilesAndService(checkCtx, tr.cfg, tr.files, true, true)
			},
			ClockNS: tr.clockNS,
		}
		if !tr.defaultEnvUsed {
			safetyOpts.EnvironmentFn = tr.deps.Environment
		}
		tr.safety = NewSafetyGuard(tr.cfg, tr.store, safetyOpts)
		if err := tr.store.Observe("safety_policy", "prepare", "", tr.safety.Metadata()); err != nil {
			return err
		}
	}
	if !tr.single || localEngine {
		if err := tr.guardBound(runCtx); err != nil {
			return err
		}
		tr.initialGuardChecked = true
	}
	if tr.safety != nil {
		tr.safety.StartMonitor(runCtx, tr.tripSafety)
	}
	return nil
}

func (tr *trialRun) prepareAdapterAndBudgets(runCtx context.Context) (map[string]any, map[string]any, error) {
	origin := asString(tr.identity["origin"])
	if origin == "" {
		origin = asString(asMap(tr.cfg["endpoint"])["url"])
	}
	adapter, err := tr.deps.Adapter(tr.cfg, adapters.Options{
		Origin: origin, Secret: tr.secret, Clock: tr.clockNS, StartTicks: tr.deps.ProcessStartTicks,
	})
	if err != nil {
		return nil, nil, err
	}
	tr.adapter = adapter
	if tr.preflightLocalBound {
		if seeder, ok := tr.adapter.(seedBindingAdapter); ok {
			seeder.SeedVerifiedBinding(tr.cfg, asMap(tr.identity["process"]))
		}
	}
	if !tr.initialGuardChecked {
		if err := tr.guardBound(runCtx); err != nil {
			return nil, nil, err
		}
		tr.initialGuardChecked = true
	}
	if tr.single {
		if err := tr.deadline.Check(); err != nil {
			return nil, nil, err
		}
	} else if tr.cacheProtocol != "" {
		tr.adapter.SetCacheProtocol(tr.cacheProtocol)
	}
	singleKind := ""
	if tr.single && tr.profile != nil {
		singleKind = tr.profile.Kind
	}
	if err := PrepareService(runCtx, tr.adapter, tr.cfg, tr.store, tr.lock, PrepareServiceOptions{
		RecoveryConfirm: tr.opts.RecoveryConfirm, RecoveryToken: tr.opts.RecoveryToken,
		RecoveryNote: tr.opts.RecoveryNote, SingleKind: singleKind,
		IdleState: tr.idleState, ProcessStartTicks: tr.deps.ProcessStartTicks,
		EngineLogPath: tr.opts.EngineLogPath, Redactor: tr.redactor,
	}); err != nil {
		return nil, nil, err
	}
	if tid := tr.adapter.TemplateIdentity(); tid != nil {
		tr.identity["template_identity"] = tid
	}
	budgets, err := CollectBudgets(runCtx, tr.adapter, tr.cfg, tr.bundle, tr.selected, singleKind)
	if err != nil {
		return nil, nil, err
	}
	if tr.single {
		if err := tr.deadline.Check(); err != nil {
			return nil, nil, err
		}
	}
	if err := tr.store.Observe("token_budgets", "prepare", "", budgets); err != nil {
		return nil, nil, err
	}
	if tr.single {
		return budgets, nil, nil
	}
	return tr.checkBatchWorkload(budgets)
}

func (tr *trialRun) checkBatchWorkload(budgets map[string]any) (map[string]any, map[string]any, error) {
	wid := asString(tr.trial["workload_id"])
	var workload map[string]any
	for _, w := range asMapSlice(asMap(tr.plan["experiment"])["workloads"]) {
		if asString(w["workload_id"]) == wid {
			workload = w
			break
		}
	}
	if workload == nil {
		return nil, nil, evidence.NewEvidenceError("trial_not_in_plan")
	}
	source := analysis.TokenSource
	adapterID := asString(asMap(tr.cfg["engine"])["adapter"])
	if adapterID == adapters.KVMemAdapterID || adapterID == adapters.NInferAdapterID {
		source = "/lab/v1/token-budget"
	}
	outBudget, _ := strictInt64(workload["output_budget_tokens"])
	counts, err := analysis.BindTokenCounts(tr.selected, budgets, outBudget, source)
	if err != nil {
		return nil, nil, err
	}
	targetCheck := analysis.CheckInputTarget(workload, tr.selected, counts)
	if err := tr.store.Observe("input_target_check", "prepare", "", targetCheck); err != nil {
		return nil, nil, err
	}
	status := asString(targetCheck["status"])
	if status != "not_requested" && status != "matched" {
		return nil, nil, &evidence.PreflightError{Code: "input_length_target_" + status}
	}
	return budgets, workload, nil
}
