package runtime

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/evidence"
)

func (tr *trialRun) executeWorkload(runCtx context.Context, budgets M) error {
	if tr.workspaceDB != nil && tr.store != nil {
		tr.telBuf = &telemetryBuffer{runID: tr.store.RunID()}
	}
	tr.sampler = tr.samplerFactory(&journalSamplerSink{tr.store, tr.clockNS, tr.telBuf}, tr.cfg, asMap(tr.identity["environment"]), !tr.single)
	if tr.sampler != nil {
		if err := runCtx.Err(); err != nil {
			return err
		}
		if err := tr.sampler.Start(context.Background()); err != nil {
			logRuntimeWarn("runtime_sampler_start_failed", tr.redactor, err, "run_id", tr.runID())
			return err
		}
	}
	exec, err := newTrialRequests(&trialRequests{
		Store: tr.store, Config: tr.cfg, Bundle: tr.bundle, Adapter: tr.adapter, Sampler: tr.sampler,
		Lock: tr.lock, Guard: tr.checkBound, Files: tr.files, Scoring: tr.scoringCtx, Scorer: tr.scorerFn,
		Selected: tr.selected, DurationProtocol: tr.durationProtocol, StrictOutput: tr.strictOutput,
		CacheProtocol: tr.cacheProtocol, ScorerSHA256: tr.scorerSHA256, Kind: tr.effectiveKind(),
		Redactor: tr.redactor, clockNS: tr.clockNS, WorkspaceDB: tr.workspaceDB, TelemetryBuffer: tr.telBuf, TrialScopedDirty: true,
	})
	if err != nil {
		return err
	}
	tr.mu.Lock()
	tr.execution = exec
	if tr.safetyReason != "" {
		exec.SetCancellationReason(tr.safetyReason)
	}
	tr.mu.Unlock()
	tr.deadline.mu.Lock()
	tr.deadline.execution = exec
	tr.deadline.mu.Unlock()
	if tr.deadline.Expired() {
		exec.SetCancellationReason(tr.deadline.reason)
	}

	if tr.single && tr.singleKind == "check" {
		pb, pErr := evidence.ProbeTokenBudget(budgets)
		if pErr != nil {
			return pErr
		}
		probePrompt, expectedIn, outBudget := asString(asMap(tr.cfg["execution"])["probe_prompt"]), optInt64Ptr(pb, "input_tokens"), optInt64Ptr(tr.workload, "output_budget_tokens")
		for _, stream := range []bool{false, true} {
			resp, rErr := tr.execution.One(runCtx, "probe", probePrompt, nil, stream, nil)
			if rErr != nil {
				return rErr
			}
			if asString(resp["execution_state"]) != "completed" {
				return preflightErr("protocol_probe_failed")
			}
			eff, eErr := tr.adapter.VerifyEffective(runCtx, tr.cfg, expectedIn, tr.adapter.LastState())
			if eErr == nil && outBudget != nil && tr.execution.StrictOutput {
				eff["strict_output"], eErr = evidence.VerifyFixedOutputProbe(eff, resp, *outBudget)
			}
			if eErr == nil {
				tr.identity["effective_parameters"] = eff
				eErr = tr.store.Observe("effective_parameters", pick(stream, "stream", "ordinary"), "", eff)
			}
			if eErr == nil {
				eErr = tr.deadline.Check()
			}
			if eErr != nil {
				return eErr
			}
		}
		if hasID, hErr := tr.store.HasObservation("identity", "", ""); hErr != nil {
			return hErr
		} else if !hasID {
			if err = tr.store.Observe("identity", "post_probe", "", tr.identity); err != nil {
				return err
			}
		}
		tr.reason = "check_only_no_formal_cases"
	} else {
		execCfg := asMap(tr.cfg["execution"])
		warmupCount, _ := strictInt64(execCfg["warmup_count"])
		for i := int64(0); i < warmupCount; i++ {
			if resp, wErr := tr.execution.One(runCtx, "warmup", asString(execCfg["warmup_prompt"]), nil, true, nil); wErr != nil {
				return wErr
			} else if asString(resp["execution_state"]) != "completed" {
				return preflightErr("warmup_failed")
			}
		}
		if tr.sampler != nil {
			tr.sampler.SetPhase("baseline")
		}
		cases, byID, durProto, capStop := asMapSlice(tr.bundle["cases"]), casesByID(tr.bundle), M(nil), ""
		if !tr.single {
			cases = make([]M, len(tr.selected))
			for i, cid := range tr.selected {
				cases[i] = byID[cid]
			}
			durProto, capStop = tr.durationProtocol, asString(asMap(tr.plan["experiment"])["capacity_stop"])
		}
		if durProto != nil {
			window, dErr := runDuration(runCtx, durProto, tr.execution.Selected,
				func(reqCtx context.Context, index int, cid string, deadlineNS int64) (M, error) {
					tr.execution.SetCancellationReason("duration_window_interrupted")
					return tr.execution.One(reqCtx, "formal", asString(byID[cid]["prompt"]), &index, true, &deadlineNS)
				},
				func(kind string, data M) error {
					ts, _ := strictInt64(data[pick(kind == "duration_started", "start_ns", "closed_ns")])
					return appendJournalEvent(tr.store, kind, "formal", "", data, &ts)
				}, tr.execution.clockNS)
			if dErr != nil {
				return dErr
			}
			if !asBool(window["window_completed"]) {
				return preflightErr(asString(window["reason"]))
			}
		} else {
			for i, c := range cases {
				term, fErr := tr.execution.One(runCtx, "formal", asString(c["prompt"]), &i, true, nil)
				if fErr != nil {
					return fErr
				}
				if capStop == "first_failed_request" && asString(term["execution_state"]) == "failed" {
					return preflightErr("capacity_scan_failed_request")
				}
			}
		}
		if tr.single {
			if err = tr.deadline.Check(); err != nil {
				return err
			}
			if tr.diagnostic {
				tr.code, tr.reason = 3, "diagnostic_run_not_formal"
			}
		}
	}
	idleSec, _ := asFloat64(asMap(tr.cfg["execution"])["idle_wait_seconds"])
	var endErr error
	if tr.adapter != nil && tr.adapter.LocalProfile() {
		endErr = tr.adapter.VerifyService(runCtx, durationFromSeconds(idleSec))
		if endErr == nil && tr.safety != nil {
			endErr = tr.guard(runCtx, tr.cfg, tr.files, false, true)
		}
	} else if tr.preflightPrismBound || tr.safety != nil {
		endErr = tr.guard(runCtx, tr.cfg, tr.files, tr.preflightPrismBound, true)
	}
	if endErr != nil {
		tr.endServiceFail = true
		logRuntimeWarn("runtime_service_teardown_verify_failed", tr.redactor, endErr, "run_id", tr.runID(), "reason", safeErrorCode(endErr, "service_verify_failed"))
		return endErr
	}
	return tr.execution.CleanTrial()
}

func runDuration(ctx context.Context, protocol M, caseOrder []string, request func(context.Context, int, string, int64) (M, error), emit func(string, M) error, clock func() int64) (M, error) {
	clock = pick(clock != nil, clock, adapters.MonotonicNS)
	protoIDs := toStringSlice(protocol["case_ids"])
	durSec, _ := asFloat64(protocol["duration_seconds"])
	drainSec, _ := asFloat64(protocol["drain_timeout_seconds"])
	maxReqs, _ := strictInt64(protocol["max_requests"])
	start := clock()
	deadline, drainDeadline := start+int64(durSec*1e9), start+int64((durSec+drainSec)*1e9)
	switch {
	case asString(protocol["kind"]) != "duration" || len(caseOrder) == 0:
		return nil, evidence.NewEvidenceError("duration_protocol_required")
	case hasDup(caseOrder) || len(caseOrder) != len(protoIDs) || slices.ContainsFunc(protoIDs, func(y string) bool { return !slices.Contains(caseOrder, y) }):
		return nil, evidence.NewEvidenceError("duration_case_order_mismatch")
	case deadline <= start || drainDeadline <= deadline:
		return nil, evidence.NewEvidenceError("duration_below_clock_resolution")
	}
	state := M{"start_ns": start, "admission_deadline_ns": deadline, "drain_deadline_ns": drainDeadline, "request_limit": maxReqs}
	if err := emit("duration_started", state); err != nil {
		return nil, err
	}
	completed, started, reason := int64(0), int64(0), "interrupted"
	var runErr error
	func() {
		defer func() {
			if cErr := emit("duration_closed", M{"reason": reason, "returned_requests": started, "completed_requests": completed, "closed_ns": clock()}); runErr == nil && cErr != nil {
				runErr = cErr
			}
		}()
		for clock() < deadline {
			if started >= maxReqs {
				reason = "request_limit_reached"
				return
			}
			reqCtx, reqCancel := context.WithTimeout(ctx, time.Duration(max(drainDeadline-clock(), 0)))
			res, err := request(reqCtx, int(started), caseOrder[int(started)%len(caseOrder)], deadline)
			reqCancel()
			switch {
			case err != nil && ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded):
				reason = "drain_deadline_exceeded"
				return
			case err != nil:
				runErr = err
				return
			case res == nil && clock() < deadline:
				runErr = evidence.NewEvidenceError("duration_request_skipped_before_deadline")
				return
			case res == nil:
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
	out["reason"], out["returned_requests"], out["completed_requests"], out["window_completed"] = reason, started, completed, reason == "duration_elapsed" && clock() >= deadline
	return out, nil
}

type journalSamplerSink struct {
	journal *evidence.TrialJournal
	clockNS func() int64
	telBuf  *telemetryBuffer
}

func (s *journalSamplerSink) RecordSample(row M) error {
	s.telBuf.appendRow(row)
	return s.journal.AppendMemory(row)
}
func (s *journalSamplerSink) RecordObservation(k, st string, p M) error {
	return s.journal.Observe(k, st, "", p)
}
func (s *journalSamplerSink) FlushDue() error { return s.journal.FlushDue() }
func (s *journalSamplerSink) ClockNS() int64 {
	return pick(s.clockNS != nil, s.clockNS, adapters.MonotonicNS)()
}
func (s *journalSamplerSink) RecordObservationLog(logName string, row M) error {
	if fn := map[string]func(M) error{
		"environment.jsonl": s.journal.AppendEnvironment, "schedule.jsonl": s.journal.AppendSchedule,
		"external-cpu.jsonl": s.journal.AppendExternalCPU, "request-environment.jsonl": s.journal.AppendRequestEnvironment,
		"safety-checks.jsonl": s.journal.AppendSafetyCheck,
	}[logName]; fn != nil {
		return fn(row)
	}
	return evidence.NewEvidenceError("invalid_observation_log")
}

type trialDeadline struct {
	startedAt      time.Time
	allowedSeconds float64
	reason         string
	nowFn          func() time.Time
	expired        atomic.Bool
	mu             sync.Mutex
	execution      *trialRequests
	cancel         context.CancelFunc
}

func newTrialDeadline(startedAt time.Time, allowedSeconds float64, single bool, nowFn func() time.Time) *trialDeadline {
	return &trialDeadline{startedAt: startedAt, allowedSeconds: allowedSeconds, reason: pick(single, "single_wall_budget_exhausted", "trial_wall_budget_exhausted"), nowFn: pick(nowFn != nil, nowFn, time.Now)}
}

func (d *trialDeadline) Expired() bool { return d.expired.Load() }

func (d *trialDeadline) Expire() {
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

func (d *trialDeadline) Check() error {
	if d.nowFn().Sub(d.startedAt).Seconds() >= d.allowedSeconds {
		d.Expire()
		return context.Canceled
	}
	return nil
}

func (d *trialDeadline) Start(ctx context.Context) (context.Context, func()) {
	trialCtx, cancel := context.WithCancel(ctx)
	d.mu.Lock()
	d.cancel = cancel
	d.mu.Unlock()
	rem, stopCh, doneCh := durationFromSeconds(max(d.allowedSeconds-d.nowFn().Sub(d.startedAt).Seconds(), 0)), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(doneCh)
		timer := time.NewTimer(rem)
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
	return trialCtx, func() { once.Do(func() { close(stopCh); cancel(); <-doneCh }) }
}
