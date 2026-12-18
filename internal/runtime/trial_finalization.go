package runtime

import (
	"context"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
)

// journalSamplerSink bridges platforms.TrialSamplerSink writes into evidence.TrialJournal
// and buffers scalar telemetry in memory for outer-boundary workspace.db commits.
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

func (s *journalSamplerSink) RecordObservation(kind string, stage string, payload map[string]any) error {
	return s.journal.Observe(kind, stage, "", payload)
}

func (s *journalSamplerSink) FlushDue() error {
	return s.journal.FlushDue()
}

func (s *journalSamplerSink) ClockNS() int64 {
	if s.clockNS != nil {
		return s.clockNS()
	}
	return adapters.MonotonicNS()
}

// FinishTrialParams bundles teardown and sealing inputs matching runtime/trial_finalization.py.
type FinishTrialParams struct {
	Store          *evidence.TrialJournal
	Adapter        adapters.Adapter
	Sampler        platforms.LiveSampler
	Identity       map[string]any
	Environment    EnvironmentFunc
	Code           int
	Reason         string
	Lock           *hostlock.Lock
	Locked         bool
	Safety         *SafetyGuard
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

// SealTrial writes finalizing observations (safety_check, identity, end environment, execution_budget)
// and appends run_stopped before sealing manifest.json, matching trial_finalization.py:seal_trial.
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
		var stopReason any
		if reason != "plan_finished" {
			stopReason = reason
		}
		var lastVal any
		if last := safety.Last(); last != nil {
			lastVal = last
		}
		if err := store.Observe("safety_check", "finalizing", "", map[string]any{
			"stop_reason": stopReason,
			"last":        lastVal,
		}); err != nil {
			return err
		}
	}
	hasID, err := store.HasObservation("identity", "", "")
	if err != nil {
		return err
	}
	if !hasID {
		idDoc := identity
		if idDoc == nil {
			idDoc = map[string]any{}
		}
		if err := store.Observe("identity", "finalizing", "", idDoc); err != nil {
			return err
		}
	}
	needEndEnv := true
	if single {
		hasEnd, hErr := store.HasObservation("environment", "end", "")
		if hErr != nil {
			return hErr
		}
		needEndEnv = !hasEnd
	}
	if needEndEnv {
		if envFn == nil {
			envFn = func(ctx context.Context) (map[string]any, error) {
				return platforms.EnvironmentSnapshot(ctx, nil)
			}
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
		elapsed := time.Since(startedAt).Seconds()
		if elapsed < 0 {
			elapsed = 0
		}
		if err := store.Observe("execution_budget", "finalizing", "", map[string]any{
			"schema_version":    int64(evidence.SchemaVersion),
			"run_id":            store.RunID(),
			"allocated_seconds": allowedSeconds,
			"elapsed_seconds":   elapsed,
			"includes":          "preflight_through_cleanup_excludes_final_seal",
		}); err != nil {
			return err
		}
	}
	if len(blockIntervalsSummaries) > 0 && blockIntervalsSummaries[0] != nil {
		if err := store.Observe("block_intervals_summary", "finalizing", "", blockIntervalsSummaries[0]); err != nil {
			return err
		}
	}
	finalReason := reason
	if single && finalReason == "" {
		finalReason = "tool_interrupted"
	}
	return SealStopped(store, adapter, finalReason)
}
