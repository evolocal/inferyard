package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"pgregory.net/rapid"

	"inferyard/internal/bundles"
	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
	"inferyard/internal/hostlock"
	"inferyard/internal/platforms"
	"inferyard/internal/store"
)

func buildPrismFrozenPlanForProp(t *testing.T, env *prismTestEnv, repeats int64, maxWallSeconds float64) string {
	t.Helper()
	srcDir := t.TempDir()

	rawBnd, err := os.ReadFile(env.bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	bdoc, err := bundles.ValidateBundleBytes(rawBnd)
	if err != nil {
		t.Fatal(err)
	}
	ch, err := bundles.ContentHash(bdoc)
	if err != nil {
		t.Fatal(err)
	}
	bdoc["review_records"] = []any{
		map[string]any{"reviewer": "prop", "reviewed_at": "2026-12-20", "content_sha256": ch, "conclusion": "approved"},
	}
	bndBytes, err := canonicaljson.MarshalCompact(bdoc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "bundle.json"), bndBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	bndSHA := evidence.SHA256Bytes(bndBytes)

	rawCfg, err := os.ReadFile(env.configPath)
	if err != nil {
		t.Fatal(err)
	}
	parsedCfg, err := canonicaljson.ParseStrict(rawCfg)
	if err != nil {
		t.Fatal(err)
	}
	cfgMap := parsedCfg.(map[string]any)
	asMap(cfgMap["bundle"])["path"] = "bundle.json"
	cfgBytes, err := canonicaljson.MarshalCompact(cfgMap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "config.json"), cfgBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	cfgSHA := evidence.SHA256Bytes(cfgBytes)

	exp := map[string]any{
		"schema_version": int64(3),
		"experiment_id":  "exp-batch-prop",
		"name":           "Batch Prop Test",
		"definition_versions": map[string]any{
			"measurement": "phase2.v1", "scoring": "phase2.v3", "comparison": "phase2.v1",
		},
		"execution": map[string]any{
			"concurrency": int64(1), "automatic_retries": int64(0),
			"order": "fixed", "seed": nil, "service_transition": "operator_verified",
		},
		"comparison": map[string]any{"mode": "model", "factor": nil},
		"budget": map[string]any{
			"max_requests": int64(50), "max_wall_seconds": maxWallSeconds,
			"min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024),
		},
		"workloads": []any{
			map[string]any{
				"workload_id": "wl-a", "purpose": "quality",
				"config":   map[string]any{"path": "config.json", "sha256": cfgSHA},
				"bundle":   map[string]any{"path": "bundle.json", "sha256": bndSHA},
				"protocol": map[string]any{"kind": "fixed", "case_ids": []any{"math-01"}},
				"repeats":  repeats, "timeout_seconds": int64(30),
				"overhead_budget_seconds": int64(5), "input_target_tokens": nil,
				"output_budget_tokens": int64(64),
			},
		},
	}
	expBytes, err := canonicaljson.MarshalCompact(exp)
	if err != nil {
		t.Fatal(err)
	}
	expPath := filepath.Join(srcDir, "experiment.json")
	if err := os.WriteFile(expPath, expBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	planDir := filepath.Join(t.TempDir(), "frozen-plan")
	if _, err := config.WritePlan(expPath, planDir, ""); err != nil {
		t.Fatalf("WritePlan: %v", err)
	}
	return planDir
}

// INF-696-runtime-01: run_batch_always_finalizes_db_batch_status_on_every_exit
func TestPropRunBatchAlwaysFinalizesDBBatchStatusOnEveryExit(t *testing.T) {
	t.Parallel()
	env := setupPrismTestEnv(t, 0)
	plan1 := buildPrismFrozenPlanForProp(t, env, 1, 200.0)
	planBudget := buildPrismFrozenPlanForProp(t, env, 3, 200.0)

	ws := t.TempDir()
	wdb, err := store.OpenWorkspaceDB(ws, store.OpenOptions{RootDir: ws})
	if err != nil {
		t.Fatalf("OpenWorkspaceDB: %v", err)
	}
	defer func() { _ = wdb.Close() }()

	nilSampler := func(platforms.TrialSamplerSink, map[string]any, map[string]any, bool) platforms.LiveSampler {
		return nil
	}
	ticksFn := func(pid int) (int64, error) {
		if pid == env.pid {
			return env.ticks, nil
		}
		return 0, os.ErrNotExist
	}

	modes := []string{
		"finished", "finished",
		"blocked", "blocked",
		"interrupted", "interrupted",
		"error_rethrow", "error_rethrow",
		"error_internal", "error_internal",
		"budget_exhausted",
	}
	var seq atomic.Int64

	rapid.Check(t, func(rt *rapid.T) {
		iter := seq.Add(1)
		mode := rapid.SampledFrom(modes).Draw(rt, "mode")
		batchDir := filepath.Join(ws, fmt.Sprintf("batch-%d-%s", iter, mode))
		lockDir := filepath.Join(ws, fmt.Sprintf("lock-%d", iter))
		if err := os.MkdirAll(lockDir, 0o700); err != nil {
			rt.Fatalf("mkdir lockDir: %v", err)
		}

		ctx := context.Background()
		var cancel context.CancelFunc
		planDir := plan1
		preflight := env.mockPreflight()
		envFn := mockEnvSnapshot
		wantStatus := mode

		switch mode {
		case "blocked":
			preflight = func(context.Context, map[string]any, PreflightOptions) (PreflightResult, error) {
				return PreflightResult{}, &evidence.PreflightError{Code: "service_endpoint_unreachable"}
			}
		case "interrupted":
			ctx, cancel = context.WithCancel(ctx)
			defer cancel()
			preflight = func(context.Context, map[string]any, PreflightOptions) (PreflightResult, error) {
				cancel()
				return PreflightResult{}, context.Canceled
			}
		case "error_rethrow":
			wantStatus = "error"
			preflight = func(context.Context, map[string]any, PreflightOptions) (PreflightResult, error) {
				return PreflightResult{}, &evidence.UnsupportedFormatError{
					Artifact: "bundle", SavedVersion: 99, SupportedVersions: []int{3},
				}
			}
		case "error_internal":
			wantStatus = "error"
			preflight = func(context.Context, map[string]any, PreflightOptions) (PreflightResult, error) {
				return PreflightResult{}, errors.New("synthetic_internal_error")
			}
		case "budget_exhausted":
			planDir = planBudget
			st, sErr := OpenOrCreateBatchStateWithOptions(BatchOpenOptions{
				PlanDir: planBudget, OutputRoot: batchDir, SourceIdentity: strings.Repeat("d", 64),
			})
			if sErr != nil {
				rt.Fatalf("OpenOrCreateBatchState: %v", sErr)
			}
			firstTrial := asMapSlice(st.Plan["trials"])[0]
			// Leave enough wall budget for trial 1 to complete before stopDeadline() even under
			// heavy Windows CI parallel load, then spend only the remaining delta inside finalizing
			// SealTrial (after stopDeadline()) so RemainingBudget hits <= 0 before trial 2.
			remainBudget := 0.75
			if goruntime.GOOS == "windows" {
				remainBudget = 2.5
			}
			sealBatchRunFixture(t, st, firstTrial, fmt.Sprintf("20261220T000000Z-%032x", iter), 200.0-remainBudget, true)
			var preflightAt atomic.Pointer[time.Time]
			basePreflight := preflight
			preflight = func(pCtx context.Context, cfg map[string]any, pOpts PreflightOptions) (PreflightResult, error) {
				now := time.Now()
				preflightAt.CompareAndSwap(nil, &now)
				return basePreflight(pCtx, cfg, pOpts)
			}
			var envCalls atomic.Int32
			envFn = func(context.Context) (map[string]any, error) {
				if envCalls.Add(1) == 1 {
					target := time.Duration((remainBudget + 0.1) * float64(time.Second))
					if t1 := preflightAt.Load(); t1 != nil {
						if rem := target - time.Since(*t1); rem > 0 {
							time.Sleep(rem)
						}
					} else {
						time.Sleep(target)
					}
				}
				return mockEnvSnapshot(context.Background())
			}
		}

		opts := BatchRunOptions{
			PlanDir:             planDir,
			OutputRoot:          batchDir,
			LockPath:            filepath.Join(lockDir, hostlock.LockFileName),
			StatePath:           filepath.Join(lockDir, hostlock.StateFileName),
			WorkspaceDB:         wdb,
			SamplerFactory:      nilSampler,
			PreflightFn:         preflight,
			EnvironmentFn:       envFn,
			ProcessStartTicksFn: ticksFn,
			SourceIdentity:      strings.Repeat("d", 64),
		}
		out, runErr := runBatch(ctx, opts)

		batchID := filepath.Base(batchDir)
		rec, found, gErr := wdb.GetBatch(context.Background(), batchID)
		if gErr != nil || !found {
			rt.Fatalf("mode=%s: GetBatch(%q) found=%v err=%v (runOut=%+v runErr=%v)", mode, batchID, found, gErr, out, runErr)
		}
		if rec.Status == "running" {
			rt.Fatalf("mode=%s: batch %q left stuck in 'running'", mode, batchID)
		}
		if rec.Status != wantStatus {
			rt.Fatalf("mode=%s: batch status=%q, want %q (runOut.State=%q runOut.Code=%d runErr=%v)", mode, rec.Status, wantStatus, out.State, out.Code, runErr)
		}
		if strings.TrimSpace(rec.FinishedAt) == "" {
			rt.Fatalf("mode=%s: batch FinishedAt is empty for terminal status %q", mode, rec.Status)
		}
	})
}
