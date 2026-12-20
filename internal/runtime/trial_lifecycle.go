package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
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
type InitialIdle struct{ Pending bool }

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
// waits for initial readiness/idle, and clears the host lock.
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
		token, note := opts.RecoveryToken, opts.RecoveryNote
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
			"dirty_token": token, "note": note, "old_process_gone": true, "old_run_id": oldState.RunID,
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
			if capEv == nil && len(props) > 0 {
				if raw, mErr := json.Marshal(props); mErr == nil && len(raw) > 0 {
					capEv = map[string]any{"endpoints": map[string]any{"/props": map[string]any{"available": true, "body": string(raw)}}}
				}
			}
			if err := observeStartupParameters(cfg, adapterID, capEv, opts, store); err != nil {
				return err
			}
		}
	}
	return nil
}

func observeStartupParameters(cfg map[string]any, adapterID string, capabilities map[string]any, opts PrepareServiceOptions, store *evidence.TrialJournal) error {
	rawLog := ""
	if excerpt, ok := evidence.ReadStartupLogExcerpt(opts.EngineLogPath); ok {
		if opts.Redactor != nil {
			rawLog = opts.Redactor.Text(excerpt)
		} else {
			rawLog = excerpt
		}
	}
	verifyCfg := cfg
	if adapterID == adapters.PrismAdapterID {
		if eng := asMap(cfg["engine"]); eng != nil && strings.TrimSpace(asString(eng["family"])) == "" {
			verifyCfg = compactCopyMap(cfg)
			asMap(verifyCfg["engine"])["family"] = "llama-cpp"
		}
	}
	return store.Observe("startup_parameters", "pre_idle", "", evidence.VerifyStartupParameters(verifyCfg, capabilities, rawLog))
}

// CollectBudgets collects the token-budgets.v2 inventory, deduplicating identical prompts
// and delegating parallel/bracketed batching to adapter.TokenBudgets.
func CollectBudgets(ctx context.Context, adapter adapters.Adapter, cfg, bundle map[string]any, selected []string, kind string) (map[string]any, error) {
	if kind == "" {
		kind = "run"
	}
	cases := map[string]map[string]any{}
	for _, c := range asMapSlice(bundle["cases"]) {
		cases[asString(c["case_id"])] = c
	}
	planned := evidence.PlannedTokenBudgetInputs(cfg, selected, kind)
	execCfg := asMap(cfg["execution"])

	uniquePrompts := make([]string, 0, len(planned))
	promptIdx := make(map[string]int, len(planned))
	targetPromptIdx := make([]int, len(planned))
	for i, t := range planned {
		p := asString(execCfg[t.Phase+"_prompt"])
		if t.CaseID != "" {
			p = asString(cases[t.CaseID]["prompt"])
		}
		idx, seen := promptIdx[p]
		if !seen {
			idx = len(uniquePrompts)
			promptIdx[p] = idx
			uniquePrompts = append(uniquePrompts, p)
		}
		targetPromptIdx[i] = idx
	}
	uniqueBudgets, err := adapter.TokenBudgets(ctx, cfg, uniquePrompts)
	if err != nil {
		return nil, err
	}
	entries := make([]any, len(planned))
	used := make([]bool, len(uniquePrompts))
	for i, t := range planned {
		ui := targetPromptIdx[i]
		b := uniqueBudgets[ui]
		if used[ui] {
			b = compactCopyMap(b)
		} else {
			used[ui] = true
		}
		var cid any
		if t.CaseID != "" {
			cid = t.CaseID
		}
		entries[i] = map[string]any{"phase": t.Phase, "case_id": cid, "budget": b}
	}
	return map[string]any{"definition": evidence.TokenBudgetDefinition, "entries": entries}, nil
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
	expectedIn := optInt64Ptr(pb, "input_tokens")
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
func WarmupAndBaseline(ctx context.Context, exec *TrialRequests, cfg map[string]any, sampler platforms.LiveSampler) error {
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
func RunFormal(ctx context.Context, exec *TrialRequests, store *evidence.TrialJournal, cases []map[string]any, durationProtocol map[string]any, capacityStop string) error {
	if durationProtocol != nil {
		byID := make(map[string]map[string]any, len(cases))
		for _, c := range cases {
			byID[asString(c["case_id"])] = c
		}
		window, err := RunDuration(ctx, durationProtocol, exec.Selected,
			func(reqCtx context.Context, index int, cid string, deadlineNS, _ int64) (map[string]any, error) {
				exec.SetCancellationReason("duration_window_interrupted")
				idx, dl := index, deadlineNS
				return exec.One(reqCtx, "formal", asString(byID[cid]["prompt"]), &idx, true, &dl)
			},
			func(kind string, data map[string]any) error {
				tsKey := "closed_ns"
				if kind == "duration_started" {
					tsKey = "start_ns"
				}
				ts, _ := strictInt64(data[tsKey])
				return appendJournalEvent(store, kind, "formal", "", data, &ts)
			},
			exec.clockNS,
		)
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

// TrialDeadline enforces the frozen per-trial or single-run wall-clock budget.
type TrialDeadline struct {
	startedAt      time.Time
	allowedSeconds float64
	reason         string
	nowFn          func() time.Time
	expired        atomic.Bool
	mu             sync.Mutex
	execution      *TrialRequests
	cancel         context.CancelFunc
}

func NewTrialDeadline(startedAt time.Time, allowedSeconds float64, profile *SingleProfile) *TrialDeadline {
	reason := "trial_wall_budget_exhausted"
	var nowFn func() time.Time
	if profile != nil {
		reason = "single_wall_budget_exhausted"
		nowFn = profile.Now
	}
	if nowFn == nil {
		nowFn = time.Now
	}
	return &TrialDeadline{startedAt: startedAt, allowedSeconds: allowedSeconds, reason: reason, nowFn: nowFn}
}

func (d *TrialDeadline) Reason() string { return d.reason }
func (d *TrialDeadline) Expired() bool  { return d.expired.Load() }

func (d *TrialDeadline) SetExecution(exec *TrialRequests) {
	d.mu.Lock()
	d.execution = exec
	if d.expired.Load() && exec != nil {
		exec.SetCancellationReason(d.reason)
	}
	d.mu.Unlock()
}

func (d *TrialDeadline) Expire() {
	d.expired.Store(true)
	d.mu.Lock()
	exec, cancel := d.execution, d.cancel
	d.mu.Unlock()
	if exec != nil {
		exec.SetCancellationReason(d.reason)
	}
	if cancel != nil {
		cancel()
	}
}

func (d *TrialDeadline) Check() error {
	if d.nowFn().Sub(d.startedAt).Seconds() >= d.allowedSeconds {
		d.Expire()
		return context.Canceled
	}
	return nil
}

func (d *TrialDeadline) Start(ctx context.Context) (context.Context, func()) {
	trialCtx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	d.cancel = cancel
	d.mu.Unlock()
	rem := max(d.allowedSeconds-d.nowFn().Sub(d.startedAt).Seconds(), 0)
	stopCh, doneCh := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(doneCh)
		timer := time.NewTimer(durationFromSeconds(rem))
		defer timer.Stop()
		select {
		case <-stopCh:
		case <-ctx.Done():
		case <-timer.C:
			if ctx.Err() == nil {
				d.Expire()
			}
		}
	}()
	var once sync.Once
	return trialCtx, func() {
		once.Do(func() { close(stopCh); cancel(); <-doneCh })
	}
}

type DurationRequestFunc func(ctx context.Context, index int, caseID string, deadlineNS, drainDeadlineNS int64) (map[string]any, error)

// RunDuration executes a bounded duration window protocol.
func RunDuration(
	ctx context.Context,
	protocol map[string]any,
	caseOrder []string,
	request DurationRequestFunc,
	emit func(kind string, data map[string]any) error,
	clock func() int64,
) (map[string]any, error) {
	if clock == nil {
		clock = adapters.MonotonicNS
	}
	if asString(protocol["kind"]) != "duration" || len(caseOrder) == 0 {
		return nil, evidence.NewEvidenceError("duration_protocol_required")
	}
	if hasDup(caseOrder) || !sameStringSet(caseOrder, toStringSlice(protocol["case_ids"])) {
		return nil, evidence.NewEvidenceError("duration_case_order_mismatch")
	}
	durSec, _ := asFloat64(protocol["duration_seconds"])
	drainSec, _ := asFloat64(protocol["drain_timeout_seconds"])
	maxReqs, _ := strictInt64(protocol["max_requests"])
	start := clock()
	deadline := start + int64(durSec*1e9)
	drainDeadline := deadline + int64(drainSec*1e9)
	if deadline <= start || drainDeadline <= deadline {
		return nil, evidence.NewEvidenceError("duration_below_clock_resolution")
	}
	state := map[string]any{
		"start_ns": start, "admission_deadline_ns": deadline,
		"drain_deadline_ns": drainDeadline, "request_limit": maxReqs,
	}
	if err := emit("duration_started", state); err != nil {
		return nil, err
	}
	completed, started, reason := int64(0), int64(0), "interrupted"
	var runErr error
	func() {
		defer func() {
			if closedErr := emit("duration_closed", map[string]any{
				"reason": reason, "returned_requests": started,
				"completed_requests": completed, "closed_ns": clock(),
			}); runErr == nil && closedErr != nil {
				runErr = closedErr
			}
		}()
		for clock() < deadline {
			if started >= maxReqs {
				reason = "request_limit_reached"
				return
			}
			reqCtx, reqCancel := context.WithTimeout(ctx, time.Duration(max(drainDeadline-clock(), 0)))
			res, err := request(reqCtx, int(started), caseOrder[int(started)%len(caseOrder)], deadline, drainDeadline)
			reqCancel()
			if err != nil {
				if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) {
					reason = "drain_deadline_exceeded"
					return
				}
				runErr = err
				return
			}
			if res == nil {
				if clock() < deadline {
					runErr = evidence.NewEvidenceError("duration_request_skipped_before_deadline")
					return
				}
				reason = "duration_elapsed"
				return
			}
			started++
			if asString(res["execution_state"]) == "completed" {
				completed++
			}
			if clock() > drainDeadline {
				reason = "drain_deadline_exceeded"
				return
			}
		}
		reason = "duration_elapsed"
	}()
	if runErr != nil {
		return nil, runErr
	}
	out := compactCopyMap(state)
	out["reason"], out["returned_requests"], out["completed_requests"] = reason, started, completed
	out["window_completed"] = reason == "duration_elapsed" && clock() >= deadline
	return out, nil
}

func sameStringSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	set := make(map[string]bool, len(a))
	for _, x := range a {
		set[x] = true
	}
	for _, y := range b {
		if !set[y] {
			return false
		}
	}
	return true
}

type journalSamplerSink struct {
	journal *evidence.TrialJournal
	clockNS func() int64
	telBuf  *telemetryBuffer
}

func (s *journalSamplerSink) RecordSample(row map[string]any) error {
	if s.telBuf != nil {
		s.telBuf.appendRow(row)
	}
	return s.journal.AppendMemory(row)
}

func (s *journalSamplerSink) RecordObservationLog(logName string, row map[string]any) error {
	switch logName {
	case "environment.jsonl":
		return s.journal.AppendEnvironment(row)
	case "schedule.jsonl":
		return s.journal.AppendSchedule(row)
	case "external-cpu.jsonl":
		return s.journal.AppendExternalCPU(row)
	case "request-environment.jsonl":
		return s.journal.AppendRequestEnvironment(row)
	case "safety-checks.jsonl":
		return s.journal.AppendSafetyCheck(row)
	default:
		return evidence.NewEvidenceError("invalid_observation_log")
	}
}

func (s *journalSamplerSink) RecordObservation(kind, stage string, payload map[string]any) error {
	return s.journal.Observe(kind, stage, "", payload)
}

func (s *journalSamplerSink) FlushDue() error { return s.journal.FlushDue() }
func (s *journalSamplerSink) ClockNS() int64 {
	if s.clockNS != nil {
		return s.clockNS()
	}
	return adapters.MonotonicNS()
}

// FinishTrialParams bundles teardown and sealing inputs.
type FinishTrialParams struct {
	Store                 *evidence.TrialJournal
	Adapter               adapters.Adapter
	Sampler               platforms.LiveSampler
	Identity              map[string]any
	Environment           EnvironmentFunc
	Code                  int
	Reason                string
	Lock                  *hostlock.Lock
	Locked                bool
	Safety                *SafetyGuard
	StartedAt             time.Time
	AllowedSeconds        float64
	Single                bool
	BlockIntervalsSummary map[string]any
}

// FinishTrial stops sampler/adapter cleanly, seals the Layout v2 journal, closes files, and releases owned locks.
func FinishTrial(p FinishTrialParams) (int, string) {
	code, reason := p.Code, p.Reason
	defer func() {
		if p.Store != nil {
			if err := p.Store.Close(); err != nil && code == 0 {
				code, reason = 4, safeErrorCode(err, "evidence_io_error")
			}
		}
		if p.Locked && p.Lock != nil {
			_ = p.Lock.Release()
		}
	}()
	if p.Sampler != nil {
		if !p.Single {
			p.Sampler.SetPhase("finalizing")
		}
		if err := p.Sampler.Stop(); err != nil && code == 0 {
			code, reason = 4, "sampler_failed"
		}
	}
	if p.Adapter != nil {
		if err := p.Adapter.Close(); err != nil && code == 0 {
			code, reason = 4, "adapter_cleanup_failed"
		}
	}
	if p.Store != nil {
		if err := SealTrial(p.Store, p.Adapter, p.Identity, p.Environment, reason, p.Single, p.Safety, p.StartedAt, p.AllowedSeconds, p.BlockIntervalsSummary); err != nil && code == 0 {
			code, reason = 4, safeErrorCode(err, "evidence_io_error")
		}
	}
	return code, reason
}

// SealTrial writes finalizing observations and appends run_stopped before sealing manifest.json.
func SealTrial(
	store *evidence.TrialJournal,
	adapter adapters.Adapter,
	identity map[string]any,
	envFn EnvironmentFunc,
	reason string,
	single bool,
	safety *SafetyGuard,
	startedAt time.Time,
	allowedSeconds float64,
	blockIntervalsSummaries ...map[string]any,
) error {
	if single && store.Sealed() {
		return nil
	}
	if safety != nil {
		var stopReason, lastVal any
		if reason != "plan_finished" {
			stopReason = reason
		}
		if last := safety.Last(); last != nil {
			lastVal = last
		}
		if err := store.Observe("safety_check", "finalizing", "", map[string]any{"stop_reason": stopReason, "last": lastVal}); err != nil {
			return err
		}
	}
	if hasID, err := store.HasObservation("identity", "", ""); err != nil {
		return err
	} else if !hasID {
		if identity == nil {
			identity = map[string]any{}
		}
		if err := store.Observe("identity", "finalizing", "", identity); err != nil {
			return err
		}
	}
	needEndEnv := true
	if single {
		hasEnd, err := store.HasObservation("environment", "end", "")
		if err != nil {
			return err
		}
		needEndEnv = !hasEnd
	}
	if needEndEnv {
		if envFn == nil {
			envFn = func(ctx context.Context) (map[string]any, error) { return platforms.EnvironmentSnapshot(ctx, nil) }
		}
		snap, err := envFn(context.Background())
		if err != nil {
			return err
		}
		if snap == nil {
			snap = map[string]any{}
		}
		if err := store.Observe("environment", "end", "", snap); err != nil {
			return err
		}
	}
	if !single {
		if err := store.Observe("execution_budget", "finalizing", "", map[string]any{
			"schema_version": int64(evidence.SchemaVersion), "run_id": store.RunID(),
			"allocated_seconds": allowedSeconds, "elapsed_seconds": max(time.Since(startedAt).Seconds(), 0),
			"includes": "preflight_through_cleanup_excludes_final_seal",
		}); err != nil {
			return err
		}
	}
	if len(blockIntervalsSummaries) > 0 && blockIntervalsSummaries[0] != nil {
		if err := store.Observe("block_intervals_summary", "finalizing", "", blockIntervalsSummaries[0]); err != nil {
			return err
		}
	}
	if single && reason == "" {
		reason = "tool_interrupted"
	}
	return SealStopped(store, adapter, reason)
}
