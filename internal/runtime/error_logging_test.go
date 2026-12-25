package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"inferyard/internal/adapters"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/logging"
	"inferyard/internal/platforms"
	"inferyard/internal/redaction"
	"inferyard/internal/store"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func installTestRuntimeLogger(t *testing.T) *lockedBuffer {
	t.Helper()
	var buf lockedBuffer
	logger, closer, err := logging.New(logging.Config{
		Level:  slog.LevelDebug,
		Format: logging.FormatJSON,
		Writer: &buf,
	})
	mustNoErr(t, err)
	prev := logging.Default()
	logging.SetDefault(logger)
	t.Cleanup(func() {
		logging.SetDefault(prev)
		_ = closer.Close()
	})
	return &buf
}

func parseJSONLogRecords(t *testing.T, raw string) []M {
	t.Helper()
	var records []M
	sc := bufio.NewScanner(strings.NewReader(raw))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec M
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("invalid JSON log line %q: %v", line, err)
		}
		records = append(records, rec)
	}
	mustNoErr(t, sc.Err())
	return records
}

func findLogRecord(records []M, msg string) M {
	for _, r := range records {
		if asString(r["msg"]) == msg {
			return r
		}
	}
	return nil
}

type errSamplerSink struct {
	err      error
	onSample func()
}

func (s errSamplerSink) RecordSample(M) error {
	if s.onSample != nil {
		s.onSample()
	}
	return s.err
}
func (s errSamplerSink) RecordObservation(string, string, M) error { return nil }
func (s errSamplerSink) RecordObservationLog(string, M) error      { return nil }
func (s errSamplerSink) FlushDue() error                           { return nil }
func (s errSamplerSink) ClockNS() int64                            { return adapters.MonotonicNS() }

type closeErrAdapter struct {
	adapters.Adapter
	closeErr error
}

func (a *closeErrAdapter) Close() error {
	_ = a.Adapter.Close()
	return a.closeErr
}

func TestRuntimeLifecycleStructuredLoggingSingleAndBatch(t *testing.T) {
	buf := installTestRuntimeLogger(t)
	env := setupPrismTestEnv(t, 0)

	res := ExecuteSingleRun(context.Background(), env.singleOpts())
	assertT(t, res.ExitCode == 0 && res.RunID != nil && *res.RunID != "", "single run failed: %+v", res)

	records := parseJSONLogRecords(t, buf.String())
	for _, msg := range []string{"runtime_run_started", "runtime_trial_started", "runtime_trial_finished", "runtime_run_finished"} {
		rec := findLogRecord(records, msg)
		assertT(t, rec != nil, "missing log event %q in %s", msg, buf.String())
		assertT(t, asString(rec["component"]) == "runtime", "%s component=%v", msg, rec["component"])
	}
	trialFin := findLogRecord(records, "runtime_trial_finished")
	runFin := findLogRecord(records, "runtime_run_finished")
	_, trialHasElapsed := asFloat64(trialFin["elapsed_ms"])
	_, runHasElapsed := asFloat64(runFin["elapsed_ms"])
	assertT(t, asString(trialFin["run_id"]) == *res.RunID && asString(trialFin["status"]) == "finished" && trialHasElapsed, "trialFin=%+v", trialFin)
	assertT(t, asString(runFin["run_id"]) == *res.RunID && asString(runFin["status"]) == "finished" && runHasElapsed, "runFin=%+v", runFin)

	// Batch lifecycle logging
	bufBatch := installTestRuntimeLogger(t)
	planDir := writeTestPlan(t, env, 1, false, false)
	batchRes := ExecuteBatchRun(context.Background(), env.batchOpts(planDir, filepath.Join(t.TempDir(), "batch-out")))
	assertT(t, batchRes.ExitCode == 0 && batchRes.Status == "finished", "batch run failed: %+v", batchRes)
	bRecs := parseJSONLogRecords(t, bufBatch.String())
	bStart := findLogRecord(bRecs, "runtime_batch_started")
	bFin := findLogRecord(bRecs, "runtime_batch_finished")
	_, bHasElapsed := asFloat64(bFin["elapsed_ms"])
	assertT(t, bStart != nil && bFin != nil && asString(bFin["status"]) == "finished" && bHasElapsed && asString(bFin["run_id"]) != "", "batch logs: start=%+v fin=%+v", bStart, bFin)
}

func TestRuntimeStructuredLoggingPreflightRedactionAndHostLock(t *testing.T) {
	buf := installTestRuntimeLogger(t)
	env := setupPrismTestEnv(t, 0)

	const (
		customSecret = "my-custom-runtime-secret-xyz987"
		apiKeySecret = "sk-testsecret9876543210"
		bearerSecret = "tok-secret-123456"
		urlPass      = "supersecretpass99"
	)
	t.Setenv("INFERYARD_TEST_RUNTIME_KEY", customSecret)

	res := ExecuteSingleRun(context.Background(), env.singleOpts(func(o *SingleRunOptions) {
		o.APIKeyEnv = "INFERYARD_TEST_RUNTIME_KEY"
		o.PreflightFn = func(context.Context, M, PreflightOptions) (PreflightResult, error) {
			return PreflightResult{}, &evidence.PreflightError{
				Code:    "service_endpoint_unreachable",
				Message: "auth failed Bearer " + bearerSecret + " key=" + apiKeySecret + " url=https://alice:" + urlPass + "@127.0.0.1:8080 raw=" + customSecret,
			}
		}
	}))
	assertT(t, res.ExitCode == 2 && res.Status == "blocked", "preflight block: %+v", res)

	rawLogs := buf.String()
	for _, secret := range []string{customSecret, apiKeySecret, bearerSecret, urlPass} {
		assertT(t, !strings.Contains(rawLogs, secret), "secret %q leaked in runtime logs:\n%s", secret, rawLogs)
	}
	records := parseJSONLogRecords(t, rawLogs)
	pfRec := findLogRecord(records, "runtime_preflight_failed")
	assertT(t, pfRec != nil && asString(pfRec["reason"]) == "service_endpoint_unreachable" && asString(pfRec["run_id"]) == *res.RunID, "pfRec=%+v", pfRec)
	finRec := findLogRecord(records, "runtime_run_finished")
	_, hasElapsed := asFloat64(finRec["elapsed_ms"])
	assertT(t, finRec != nil && asString(finRec["status"]) == "blocked" && hasElapsed, "finRec=%+v", finRec)

	// Host lock contention logs runtime_hostlock_failed.
	bufLock := installTestRuntimeLogger(t)
	lp, sp := env.lockPaths()
	held, err := hostlock.Acquire(lp, sp)
	mustNoErr(t, err)
	defer func() { _ = held.Release() }()

	lockRes := ExecuteSingleRun(context.Background(), env.singleOpts())
	assertT(t, lockRes.ExitCode == 2 && lockRes.Status == "blocked", "lock block: %+v", lockRes)
	lockRecs := parseJSONLogRecords(t, bufLock.String())
	assertT(t, findLogRecord(lockRecs, "runtime_hostlock_failed") != nil, "expected runtime_hostlock_failed in:\n%s", bufLock.String())
}

func TestRuntimeStructuredLoggingTeardownSealAndDBFailures(t *testing.T) {
	// 1. Adapter init failure
	bufInit := installTestRuntimeLogger(t)
	env := setupPrismTestEnv(t, 0)
	resInit := ExecuteSingleRun(context.Background(), env.singleOpts(func(o *SingleRunOptions) {
		o.AdapterFactory = func(M, adapters.Options) (adapters.Adapter, error) {
			return nil, errors.New("adapter boom Bearer secret-adapter-tok")
		}
	}))
	assertT(t, resInit.ExitCode == 4, "adapter init res: %+v", resInit)
	assertT(t, !strings.Contains(bufInit.String(), "secret-adapter-tok"), "secret leaked in adapter init log")
	assertT(t, findLogRecord(parseJSONLogRecords(t, bufInit.String()), "runtime_adapter_init_failed") != nil, "expected runtime_adapter_init_failed")

	// 2. Sampler start failure + sampler stop failure + adapter close failure + evidence seal failure
	bufTear := installTestRuntimeLogger(t)
	resTear := ExecuteSingleRun(context.Background(), env.singleOpts(func(o *SingleRunOptions) {
		o.AdapterFactory = func(cfg M, opts adapters.Options) (adapters.Adapter, error) {
			base, err := adapters.BuildAdapter(cfg, opts)
			if err != nil {
				return nil, err
			}
			return &closeErrAdapter{Adapter: base, closeErr: errors.New("adapter close boom")}, nil
		}
		o.SamplerFactory = func(_ platforms.TrialSamplerSink, cfg, startEnv M, _ bool) platforms.LiveSampler {
			ticked := make(chan struct{}, 1)
			s := platforms.NewMemorySampler(platforms.LiveSamplerOptions{
				Sink: errSamplerSink{
					err: errors.New("sampler sink boom"),
					onSample: func() {
						select {
						case ticked <- struct{}{}:
						default:
						}
					},
				},
				Config: cfg, StartEnvironment: startEnv,
				IntervalMS: 5, DisableGPU: true, DisableSensors: true,
				EnvironmentFn: func(ctx context.Context, _ M) (M, error) { return mockEnvSnapshot(ctx) },
			})
			_ = s.Start(context.Background())
			<-ticked
			return s
		}
		o.EnvironmentFn = func(context.Context) (M, error) {
			return nil, errors.New("end environment snapshot boom")
		}
	}))
	assertT(t, resTear.ExitCode == 4, "teardown res: %+v", resTear)
	tearRecs := parseJSONLogRecords(t, bufTear.String())
	for _, want := range []string{
		"runtime_sampler_start_failed",
		"runtime_sampler_stop_failed",
		"runtime_adapter_close_failed",
		"runtime_evidence_seal_failed",
	} {
		assertT(t, findLogRecord(tearRecs, want) != nil, "missing %q in:\n%s", want, bufTear.String())
	}

	// 3. Top-level error mapping & cancellation level
	bufTop := installTestRuntimeLogger(t)
	topRes := mapTopLevelError(errors.New("boom sk-topsecret1234567890"))
	cancelRes := mapTopLevelError(context.Canceled)
	assertT(t, topRes.ExitCode == 4 && cancelRes.ExitCode == 130, "top=%+v cancel=%+v", topRes, cancelRes)
	assertT(t, !strings.Contains(bufTop.String(), "sk-topsecret1234567890"), "secret leaked in top-level log")
	topRecs := parseJSONLogRecords(t, bufTop.String())
	assertT(t, len(topRecs) == 2 && asString(topRecs[0]["level"]) == "ERROR" && asString(topRecs[1]["level"]) == "WARN", "topRecs=%+v", topRecs)

	// 4. Closed WorkspaceDB emits structured warnings instead of silent discards.
	bufDB := installTestRuntimeLogger(t)
	ws := t.TempDir()
	closedDB, err := store.OpenWorkspaceDBAt(filepath.Join(ws, "closed.db"), store.OpenOptions{AllowDeleteFallback: true})
	mustNoErr(t, err)
	mustNoErr(t, closedDB.Close())
	j := openMinimalTestJournal(t, filepath.Join(ws, "runs"), "20261225T000000Z-"+strings.Repeat("2", 32), "", nil)
	tr := &trialRun{
		store:       j,
		workspaceDB: closedDB,
		cfg:         M{"engine": M{}, "model": M{}, "generation": M{}, "conditions": M{}},
		bundle:      M{"bundle_id": "b1", "version": "1.0.0", "cases": []any{}},
		plan:        M{"plan_sha256": strings.Repeat("a", 64)},
		selected:    []string{"c1"},
		reason:      "plan_finished",
		redactor:    redaction.NewRedactor("custom-db-secret"),
	}
	tr.beginWorkspaceRun(context.Background())
	(&trialRequests{Store: j, WorkspaceDB: closedDB, TelemetryBuffer: &telemetryBuffer{runID: j.RunID()}}).persistCaseToWorkspaceDB(
		M{"case_id": "c1", "category": "math"},
		M{"execution_state": "completed"},
		nil, "req-1", 0, false, nil,
	)
	tr.sealWorkspaceRun(nil)
	dbRecs := parseJSONLogRecords(t, bufDB.String())
	assertT(t, findLogRecord(dbRecs, "runtime_workspace_db_failed") != nil, "expected runtime_workspace_db_failed in:\n%s", bufDB.String())
}
