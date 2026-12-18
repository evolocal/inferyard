package runtime

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
)

// SingleProfile configures a single-service (run or probe/check) trial lifecycle.
type SingleProfile struct {
	Store          *evidence.TrialJournal
	Kind           string
	Secret         string
	StartedAt      time.Time
	AllowedSeconds float64
	Review         func(bundle map[string]any) error
	Selected       []string
	StrictOutput   bool
	CacheProtocol  string
	ScorerSHA256   string
	Redactor       evidence.JournalRedactor
	Now            func() time.Time
}

// InitialIdle tracks whether a single run is currently inside initial service idle wait.
type InitialIdle struct {
	Pending bool
}

// PrepareServiceOptions configures PrepareService.
type PrepareServiceOptions struct {
	RecoveryConfirm   bool
	RecoveryToken     string
	RecoveryNote      string
	SingleKind        string
	IdleState         *InitialIdle
	ProcessStartTicks func(pid int) (int64, error)
	EngineLogPath     string
	Redactor          evidence.JournalRedactor
}

// PrepareService verifies pre/post-idle service properties, handles dirty lock recovery,
// waits for initial readiness/idle, and clears the host lock, matching trial_lifecycle.py:prepare_service.
func PrepareService(
	ctx context.Context,
	adapter adapters.Adapter,
	cfg map[string]any,
	store *evidence.TrialJournal,
	lock *hostlock.Lock,
	opts PrepareServiceOptions,
) error {
	adapterID := asString(asMap(cfg["engine"])["adapter"])
	var preIdleProps map[string]any
	if adapters.ObservesBeforeIdle(adapterID) {
		var err error
		preIdleProps, err = adapter.VerifyProperties(ctx, cfg)
		if err != nil {
			return err
		}
		if err := store.Observe("service_properties", "pre_idle", "", preIdleProps); err != nil {
			return err
		}
		capEv := adapter.CapabilityEvidence()
		if err := store.Observe("engine_capabilities", "pre_idle", "", capEv); err != nil {
			return err
		}
		if err := observeStartupParameters(cfg, adapterID, capEv, opts, store); err != nil {
			return err
		}
	}
	ep := asMap(cfg["endpoint"])
	epPID, _ := strictInt64(ep["server_pid"])
	epTicks, _ := strictInt64(ep["process_start_ticks"])
	oldState := lock.State()
	var recovery map[string]any
	if opts.RecoveryToken != "" || opts.RecoveryConfirm {
		token := opts.RecoveryToken
		note := opts.RecoveryNote
		if token == "" && opts.RecoveryConfirm && oldState.Dirty {
			token = oldState.DirtyToken
		}
		if strings.TrimSpace(note) == "" && opts.RecoveryConfirm && opts.RecoveryToken == "" {
			note = "manual_recovery_confirmed"
		}
		ticksFn := opts.ProcessStartTicks
		if ticksFn == nil {
			ticksFn = platforms.ProcessStartTicks
		}
		if err := lock.VerifyManualRecovery(token, note, epPID, epTicks, func(pid, ticks int64) (bool, error) {
			return isProcessAlive(ticksFn, int(pid), ticks)
		}); err != nil {
			return err
		}
		recovery = map[string]any{
			"dirty_token":      token,
			"note":             note,
			"old_process_gone": true,
			"old_run_id":       oldState.RunID,
		}
	}
	if oldState.Dirty && recovery == nil && (oldState.ServerPID != epPID || oldState.ProcessStartTicks != epTicks) {
		return &evidence.PreflightError{Code: "dirty_service_requires_bound_recovery"}
	}
	if opts.IdleState != nil {
		opts.IdleState.Pending = true
	}
	idleSec, _ := asFloat64(asMap(cfg["execution"])["idle_wait_seconds"])
	ready, err := ObserveService(ctx, adapter, idleSec, store, "probe", "")
	if err != nil {
		return err
	}
	if !ready {
		if !oldState.Dirty {
			kind := opts.SingleKind
			if kind == "" {
				kind = "run"
			}
			if _, mErr := lock.MarkDirty(store.RunID(), asString(ep["url"]), epPID, epTicks, "initial_idle_unknown", kind); mErr != nil {
				return mErr
			}
		}
		return &evidence.PreflightError{Code: "initial_service_not_idle"}
	}
	cleared, err := CleanObserved(lock, adapter, store, "", "", recovery)
	if err != nil {
		return err
	}
	if cleared != nil {
		recovery = cleared
	}
	if opts.IdleState != nil {
		opts.IdleState.Pending = false
	}
	if recovery != nil {
		if err := store.Observe("recovery", "post_idle", "", recovery); err != nil {
			return err
		}
	}
	if preIdleProps == nil {
		props, err := adapter.VerifyProperties(ctx, cfg)
		if err != nil {
			return err
		}
		if err := store.Observe("service_properties", "post_idle", "", props); err != nil {
			return err
		}
		if adapterID == adapters.PrismAdapterID {
			capEv := adapter.CapabilityEvidence()
			if capEv == nil {
				capEv = prismStartupCapabilities(props)
			}
			if err := observeStartupParameters(cfg, adapterID, capEv, opts, store); err != nil {
				return err
			}
		}
	}
	return nil
}

func observeStartupParameters(
	cfg map[string]any,
	adapterID string,
	capabilities map[string]any,
	opts PrepareServiceOptions,
	store *evidence.TrialJournal,
) error {
	rawLog := ""
	if excerpt, ok := evidence.ReadStartupLogExcerpt(opts.EngineLogPath); ok {
		if opts.Redactor != nil {
			rawLog = opts.Redactor.Text(excerpt)
		} else {
			rawLog = excerpt
		}
	}
	startupEv := evidence.VerifyStartupParameters(startupVerifyConfig(cfg, adapterID), capabilities, rawLog)
	return store.Observe("startup_parameters", "pre_idle", "", startupEv)
}

func startupVerifyConfig(cfg map[string]any, adapterID string) map[string]any {
	if adapterID != adapters.PrismAdapterID {
		return cfg
	}
	eng := asMap(cfg["engine"])
	if eng == nil || strings.TrimSpace(asString(eng["family"])) != "" {
		return cfg
	}
	engCopy := make(map[string]any, len(eng)+1)
	for k, v := range eng {
		engCopy[k] = v
	}
	engCopy["family"] = "llama-cpp"
	cfgCopy := make(map[string]any, len(cfg))
	for k, v := range cfg {
		cfgCopy[k] = v
	}
	cfgCopy["engine"] = engCopy
	return cfgCopy
}

func prismStartupCapabilities(props map[string]any) map[string]any {
	if len(props) == 0 {
		return nil
	}
	raw, err := json.Marshal(props)
	if err != nil || len(raw) == 0 {
		return nil
	}
	return map[string]any{
		"endpoints": map[string]any{
			"/props": map[string]any{
				"available": true,
				"body":      string(raw),
			},
		},
	}
}

type batchTokenBudgetAdapter interface {
	BeginTokenBudgetBatch(ctx context.Context, cfg map[string]any) (bool, error)
	TokenBudgetInBatch(ctx context.Context, cfg map[string]any, prompt string) (map[string]any, error)
	EndTokenBudgetBatch(ctx context.Context) error
}

// CollectBudgets collects the token-budgets.v2 inventory matching evidence/token_budgets.py:collect_budgets.
// Identical prompt strings are deduplicated across targets (e.g. repeats > 1), and lab adapters bracket
// the whole batch with a single pre/post /lab/v1/identity check instead of 2 per prompt.
func CollectBudgets(
	ctx context.Context,
	adapter adapters.Adapter,
	cfg, bundle map[string]any,
	selected []string,
	kind string,
) (map[string]any, error) {
	if kind == "" {
		kind = "run"
	}
	cases := map[string]map[string]any{}
	for _, c := range asMapSlice(bundle["cases"]) {
		cases[asString(c["case_id"])] = c
	}
	planned := evidence.PlannedTokenBudgetInputs(cfg, selected, kind)
	execCfg := asMap(cfg["execution"])
	promptFor := func(t evidence.TokenBudgetTarget) string {
		if t.CaseID != "" {
			return asString(cases[t.CaseID]["prompt"])
		}
		return asString(execCfg[t.Phase+"_prompt"])
	}

	uniquePrompts := make([]string, 0, len(planned))
	promptIdx := make(map[string]int, len(planned))
	targetPromptIdx := make([]int, len(planned))
	for i, target := range planned {
		p := promptFor(target)
		idx, seen := promptIdx[p]
		if !seen {
			idx = len(uniquePrompts)
			promptIdx[p] = idx
			uniquePrompts = append(uniquePrompts, p)
		}
		targetPromptIdx[i] = idx
	}

	budgetFn := adapter.TokenBudget
	var batchAdapter batchTokenBudgetAdapter
	batchBracketed := false
	if len(uniquePrompts) > 0 && !adapter.LocalProfile() {
		if ba, ok := adapter.(batchTokenBudgetAdapter); ok {
			active, err := ba.BeginTokenBudgetBatch(ctx, cfg)
			if err != nil {
				return nil, err
			}
			if active {
				batchAdapter = ba
				batchBracketed = true
				budgetFn = ba.TokenBudgetInBatch
			}
		}
	}

	uniqueBudgets := make([]map[string]any, len(uniquePrompts))
	if len(uniquePrompts) <= 1 || adapter.LocalProfile() {
		for i, prompt := range uniquePrompts {
			b, err := budgetFn(ctx, cfg, prompt)
			if err != nil {
				return nil, err
			}
			uniqueBudgets[i] = b
		}
	} else {
		sem := make(chan struct{}, 12)
		bctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var (
			wg       sync.WaitGroup
			errMu    sync.Mutex
			firstErr error
		)
		for i, prompt := range uniquePrompts {
			wg.Add(1)
			go func(idx int, p string) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-bctx.Done():
					return
				}
				b, err := budgetFn(bctx, cfg, p)
				if err != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = err
						cancel()
					}
					errMu.Unlock()
					return
				}
				uniqueBudgets[idx] = b
			}(i, prompt)
		}
		wg.Wait()
		if firstErr != nil {
			return nil, firstErr
		}
	}

	if batchBracketed {
		if err := batchAdapter.EndTokenBudgetBatch(ctx); err != nil {
			return nil, err
		}
	}

	entries := make([]any, len(planned))
	used := make([]bool, len(uniquePrompts))
	for i, target := range planned {
		ui := targetPromptIdx[i]
		b := uniqueBudgets[ui]
		if used[ui] {
			b, _ = deepCopyAny(b).(map[string]any)
		} else {
			used[ui] = true
		}
		entries[i] = budgetEntry(target, b)
	}
	return map[string]any{"definition": evidence.TokenBudgetDefinition, "entries": entries}, nil
}

func budgetEntry(t evidence.TokenBudgetTarget, budget map[string]any) map[string]any {
	var cid any
	if t.CaseID != "" {
		cid = t.CaseID
	}
	return map[string]any{"phase": t.Phase, "case_id": cid, "budget": budget}
}

// ProbeService executes 1 non-streaming and 1 streaming probe request and records effective_parameters.
func ProbeService(
	ctx context.Context,
	exec *TrialRequests,
	adapter adapters.Adapter,
	cfg map[string]any,
	store *evidence.TrialJournal,
	budgets, identity map[string]any,
	outputBudgetTokens *int64,
	checkBudget func() error,
) error {
	probePrompt := asString(asMap(cfg["execution"])["probe_prompt"])
	pb, err := evidence.ProbeTokenBudget(budgets)
	if err != nil {
		return err
	}
	var expectedIn *int64
	if n, ok := strictInt64(pb["input_tokens"]); ok {
		expectedIn = &n
	}
	for _, stream := range []bool{false, true} {
		resp, err := exec.One(ctx, "probe", probePrompt, nil, stream, nil)
		if err != nil {
			return err
		}
		if asString(resp["execution_state"]) != "completed" {
			return &evidence.PreflightError{Code: "protocol_probe_failed"}
		}
		effective, err := adapter.VerifyEffective(ctx, cfg, expectedIn, adapter.LastState())
		if err != nil {
			return err
		}
		if outputBudgetTokens != nil && exec.StrictOutput {
			strictOut, err := evidence.VerifyFixedOutputProbe(effective, resp, *outputBudgetTokens)
			if err != nil {
				return err
			}
			effective["strict_output"] = strictOut
		}
		stage := "ordinary"
		if stream {
			stage = "stream"
		}
		if err := store.Observe("effective_parameters", stage, "", effective); err != nil {
			return err
		}
		identity["effective_parameters"] = effective
		if checkBudget != nil {
			if err := checkBudget(); err != nil {
				return err
			}
		}
	}
	return nil
}

// WarmupAndBaseline runs warmup_count streaming warmup requests and sets sampler phase to baseline.
func WarmupAndBaseline(
	ctx context.Context,
	exec *TrialRequests,
	cfg map[string]any,
	sampler platforms.LiveSampler,
) error {
	execCfg := asMap(cfg["execution"])
	count, _ := strictInt64(execCfg["warmup_count"])
	prompt := asString(execCfg["warmup_prompt"])
	for i := int64(0); i < count; i++ {
		resp, err := exec.One(ctx, "warmup", prompt, nil, true, nil)
		if err != nil {
			return err
		}
		if asString(resp["execution_state"]) != "completed" {
			return &evidence.PreflightError{Code: "warmup_failed"}
		}
	}
	if sampler != nil {
		sampler.SetPhase("baseline")
	}
	return nil
}

// RunFormal executes either a fixed formal case list or a bounded duration protocol.
func RunFormal(
	ctx context.Context,
	exec *TrialRequests,
	store *evidence.TrialJournal,
	cases []map[string]any,
	durationProtocol map[string]any,
	capacityStop string,
) error {
	if durationProtocol != nil {
		byID := make(map[string]map[string]any, len(cases))
		for _, c := range cases {
			byID[asString(c["case_id"])] = c
		}
		reqFn := func(reqCtx context.Context, index int, cid string, deadlineNS, _ int64) (map[string]any, error) {
			exec.SetCancellationReason("duration_window_interrupted")
			idx, dl := index, deadlineNS
			return exec.One(reqCtx, "formal", asString(byID[cid]["prompt"]), &idx, true, &dl)
		}
		emitFn := func(kind string, data map[string]any) error {
			tsKey := "closed_ns"
			if kind == "duration_started" {
				tsKey = "start_ns"
			}
			ts, _ := strictInt64(data[tsKey])
			return appendJournalEvent(store, kind, "formal", "", data, &ts)
		}
		window, err := RunDuration(ctx, durationProtocol, exec.Selected, reqFn, emitFn, exec.clockNS)
		if err != nil {
			return err
		}
		if !asBool(window["window_completed"]) {
			return &evidence.PreflightError{Code: asString(window["reason"])}
		}
		return nil
	}
	for i, c := range cases {
		idx := i
		term, err := exec.One(ctx, "formal", asString(c["prompt"]), &idx, true, nil)
		if err != nil {
			return err
		}
		if capacityStop == "first_failed_request" && asString(term["execution_state"]) == "failed" {
			return &evidence.PreflightError{Code: "capacity_scan_failed_request"}
		}
	}
	return nil
}

// SealStopped emits run_stopped in finalizing phase and seals the Layout v2 journal manifest.
func SealStopped(store *evidence.TrialJournal, adapter adapters.Adapter, reason string) error {
	if err := appendJournalEvent(store, "run_stopped", "finalizing", "", map[string]any{"reason": reason}, nil); err != nil {
		return err
	}
	var sealOpts evidence.TrialSealOptions
	if adapter != nil && adapter.CapabilityEvidence() != nil {
		sealOpts.EngineObservation = compactCopyMap(adapter.CapabilityEvidence())
	}
	_, err := store.Seal(sealOpts)
	return err
}
