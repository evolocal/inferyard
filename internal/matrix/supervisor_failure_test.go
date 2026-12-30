package matrix

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"inferyard/internal/platforms"
	"inferyard/internal/supervisor"
)

func TestMatrixSupervisorFailureHelperProcess(_ *testing.T) {
	mode := os.Getenv("INFERYARD_TEST_SUPERVISOR_FAIL_MODE")
	if mode == "" {
		return
	}
	switch mode {
	case "oom_log":
		_, _ = fmt.Fprintln(os.Stderr, "loading tensors...")
		_, _ = fmt.Fprintln(os.Stderr, "CUDA out of memory. Tried to allocate 12.00 GiB")
		os.Exit(1)
	case "exit_137":
		os.Exit(137)
	case "hang":
		_, _ = fmt.Fprintln(os.Stderr, "still allocating kv cache...")
		time.Sleep(10 * time.Second)
		os.Exit(0)
	case "bad_flag":
		_, _ = fmt.Fprintln(os.Stderr, "error: unrecognized argument --bogus")
		os.Exit(2)
	}
}

func TestMatrixSupervisorClassifiesStartFailures(t *testing.T) {
	startFail := func(t *testing.T, timeout time.Duration, mode string, availRAM int64) error {
		t.Helper()
		stateDir := t.TempDir()
		sup, err := NewServiceSupervisor(stateDir, timeout)
		if err != nil {
			t.Fatal(err)
		}
		if availRAM > 0 {
			sup.availRAMFn = func(context.Context) int64 { return availRAM }
		}
		defer sup.StopOwned()
		port, err := allocateFreeLoopbackPort()
		if err != nil {
			t.Fatal(err)
		}
		_, err = sup.StartAndWait(context.Background(), map[string]any{
			"port": port,
			"plan": map[string]any{
				"argv": []string{os.Args[0], "-test.run=^TestMatrixSupervisorFailureHelperProcess$"},
				"environment": map[string]any{
					"INFERYARD_TEST_SUPERVISOR_FAIL_MODE": mode,
				},
				"endpoint": fmt.Sprintf("http://127.0.0.1:%d", port),
				"family":   "llama-cpp",
			},
		})
		return err
	}

	t.Run("oom_log", func(t *testing.T) {
		err := startFail(t, 5*time.Second, "oom_log", 8*GiB)
		var sf *StartFailureError
		if !errors.As(err, &sf) || sf.Failure.Code != supervisor.FailureOOM || !sf.Failure.IsOOM {
			t.Fatalf("expected engine_oom StartFailureError, got %T %v", err, err)
		}
		if !strings.Contains(err.Error(), "CUDA out of memory") {
			t.Fatalf("expected log detail preserved, got %q", err.Error())
		}
	})

	t.Run("exit_137", func(t *testing.T) {
		err := startFail(t, 5*time.Second, "exit_137", 8*GiB)
		var sf *StartFailureError
		if !errors.As(err, &sf) || sf.Failure.Code != supervisor.FailureOOM || !sf.Failure.IsOOM {
			t.Fatalf("expected engine_oom for exit 137, got %T %v", err, err)
		}
	})

	t.Run("timeout_low_memory", func(t *testing.T) {
		err := startFail(t, 250*time.Millisecond, "hang", platforms.MinAvailableMemoryBytes/2)
		var sf *StartFailureError
		if !errors.As(err, &sf) || sf.Failure.Code != supervisor.FailureTimeout || !sf.Failure.IsOOM {
			t.Fatalf("expected startup_timeout with IsOOM=true under low memory, got %T %v", err, err)
		}
		if !strings.Contains(err.Error(), "still allocating kv cache") {
			t.Fatalf("expected log tail summary in timeout error, got %q", err.Error())
		}
	})

	t.Run("generic_failure_keeps_log", func(t *testing.T) {
		err := startFail(t, 5*time.Second, "bad_flag", 8*GiB)
		var sf *StartFailureError
		if !errors.As(err, &sf) || sf.Failure.Code != supervisor.FailureStartFailed || sf.Failure.IsOOM {
			t.Fatalf("expected engine_start_failed non-OOM, got %T %v", err, err)
		}
		if !strings.Contains(err.Error(), "unrecognized argument") {
			t.Fatalf("expected log snippet in generic failure, got %q", err.Error())
		}
	})
}

func TestMatrixSupervisorDynamicReadyTimeout(t *testing.T) {
	sup, err := NewServiceSupervisor(t.TempDir(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := sup.effectiveReadyTimeout(&managedService{modelBytes: 4 * GiB}); got != 120*time.Second {
		t.Fatalf("4 GiB timeout = %v, want 120s", got)
	}
	if got := sup.effectiveReadyTimeout(&managedService{modelBytes: 16 * GiB}); got != 240*time.Second {
		t.Fatalf("16 GiB timeout = %v, want 240s", got)
	}
	if got := sup.effectiveReadyTimeout(&managedService{modelBytes: 40 * GiB}); got != 360*time.Second {
		t.Fatalf("40 GiB timeout = %v, want 360s", got)
	}
}

func TestMatrixRunnerOOMShortCircuitAndMemoryOverridePlan(t *testing.T) {
	tmp := t.TempDir()
	planDoc := map[string]any{
		"schema_version":  3,
		"run_id":          "mx-oom-sc",
		"node":            "test-node",
		"suite":           "zh-core",
		"reasoning_mode":  "off",
		"memory_override": true,
		"groups": []any{map[string]any{
			"id":      "g1",
			"engines": []any{map[string]any{"name": "Llama", "path": "/e/llama-server", "family": "llama-cpp"}},
			"models": []any{
				map[string]any{"name": "Big", "path": "/m/big.gguf"},
				map[string]any{"name": "Small", "path": "/m/small.gguf"},
			},
			"context_sizes": []any{8192, 4096},
			"variants": []any{
				map[string]any{"label": "v1", "args": []any{}},
				map[string]any{"label": "v1-dup", "args": []any{}},
				map[string]any{"label": "v2-kvq8", "args": []any{"-ctk", "q8_0"}},
			},
		}},
	}
	planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), planDoc)
	loaded, err := LoadPlan(planPath)
	if err != nil {
		t.Fatalf("LoadPlan: %v", err)
	}
	trials, err := Expand(loaded)
	if err != nil || len(trials) != 12 {
		t.Fatalf("Expand: err=%v len=%d", err, len(trials))
	}
	for _, tr := range trials {
		if !tr.MemoryOverride {
			t.Fatalf("expected Trial.MemoryOverride=true, got %+v", tr)
		}
		if p := buildTrialParams(loaded, tr, "zh-core"); p["memory_override"] != true {
			t.Fatalf("expected buildTrialParams memory_override=true, got %+v", p)
		}
	}

	var executed []string
	deps := MatrixDeps{
		RunTrial: func(_ context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
			_ = os.MkdirAll(jobDir, 0o755)
			model := asString(params["model_name"])
			ctxSz, _ := strictInt64(params["context_size"])
			extraArgs, _ := asStringSlice(params["extra_args"])
			executed = append(executed, fmt.Sprintf("%s@%d:%s", model, ctxSz, strings.Join(extraArgs, " ")))
			if model == "Big" && ctxSz == 8192 && len(extraArgs) == 0 {
				return TrialOutcome{State: "failed", Reason: "engine_oom: CUDA out of memory"}, nil
			}
			return TrialOutcome{
				State:   "done",
				RunPath: filepath.Join(jobDir, "run"),
				Metrics: map[string]any{"passed": 10, "total": 10, "decode_tokens_per_second": 30.0},
			}, nil
		},
		ExportReport:   fakeExporter(t),
		Probes:         okProbes(32),
		SettleDuration: zeroDurationPtr(),
	}

	outDir := filepath.Join(tmp, "out")
	code, env, err := ExecuteMatrixRun(context.Background(), ExecuteOptions{
		PlanPath: planPath, OutDir: outDir, Version: "0.1.0", Deps: &deps,
	})
	if err != nil || code != ExitPartial {
		t.Fatalf("ExecuteMatrixRun: code=%d err=%v env=%+v", code, err, env)
	}
	if len(executed) != 11 {
		t.Fatalf("expected only duplicate empty-args Big@8192 short-circuited while -ctk q8_0 still runs (11 runs, not 12), got %d: %v", len(executed), executed)
	}
	big8192DefaultRuns, big8192KVQ8Runs := 0, 0
	for _, e := range executed {
		switch e {
		case "Big@8192:":
			big8192DefaultRuns++
		case "Big@8192:-ctk q8_0":
			big8192KVQ8Runs++
		}
	}
	if big8192DefaultRuns != 1 || big8192KVQ8Runs != 1 {
		t.Fatalf("expected Big@8192 default=1 and -ctk q8_0=1, got default=%d kvq8=%d executed=%v", big8192DefaultRuns, big8192KVQ8Runs, executed)
	}
	if !strings.Contains(strings.Join(env.Limitations, ","), "engine_oom") {
		t.Fatalf("expected engine_oom surfaced in envelope limitations, got %v", env.Limitations)
	}
	if fr := asString(env.Details["failure_reason"]); !strings.Contains(fr, "engine_oom") {
		t.Fatalf("expected failure_reason in details, got %+v", env.Details)
	}
}

func TestMatrixRunnerShortCircuitRespectsGPULayersAndAllStartupFailureCodes(t *testing.T) {
	for _, reason := range []string{"engine_oom", "model_preload_failed", "startup_timeout", "engine_start_failed"} {
		t.Run(reason, func(t *testing.T) {
			tmp := t.TempDir()
			var groups []any
			for i, gpu := range []int{99, 99, 0} {
				groups = append(groups, map[string]any{
					"id":            fmt.Sprintf("g%d", i),
					"engines":       []any{map[string]any{"name": "Llama", "path": "/e/llama-server", "family": "llama-cpp"}},
					"models":        []any{map[string]any{"name": "Big", "path": "/m/big.gguf"}},
					"context_sizes": []any{8192},
					"gpu_layers":    gpu,
				})
			}
			planPath := writeJSONTestFile(t, filepath.Join(tmp, "plan.json"), map[string]any{
				"schema_version": 3, "run_id": "mx-gpu-sc", "node": "test-node",
				"suite": "zh-core", "reasoning_mode": "off", "groups": groups,
			})
			var ran []int
			deps := MatrixDeps{
				RunTrial: func(_ context.Context, jobDir string, params map[string]any) (TrialOutcome, error) {
					n := *optionalInt(params["gpu_layers"])
					ran = append(ran, n)
					if n != 0 {
						return TrialOutcome{State: "failed", Reason: reason}, nil
					}
					return TrialOutcome{
						State:   "done",
						RunPath: filepath.Join(jobDir, "run"),
						Metrics: map[string]any{"passed": 10, "total": 10, "decode_tokens_per_second": 30.0},
					}, nil
				},
				ExportReport:   fakeExporter(t),
				Probes:         okProbes(32),
				SettleDuration: zeroDurationPtr(),
			}
			code, _, err := ExecuteMatrixRun(context.Background(), ExecuteOptions{
				PlanPath: planPath, OutDir: filepath.Join(tmp, "out"), Version: "0.1.0", Deps: &deps,
			})
			if err != nil || code != ExitPartial {
				t.Fatalf("ExecuteMatrixRun(%s): code=%d err=%v", reason, code, err)
			}
			if fmt.Sprint(ran) != "[99 0]" {
				t.Fatalf("%s gpu_layers ran=%v, want [99 0]", reason, ran)
			}
		})
	}
}
