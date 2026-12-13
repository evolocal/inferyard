package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"inferyard/internal/adapters"
	"inferyard/internal/hostlock"
)

type notIdlePrismAdapter struct {
	*adapters.PrismAdapter
}

func (a *notIdlePrismAdapter) WaitIdle(_ context.Context, _ time.Duration, _ adapters.ObserveFunc) (bool, error) {
	return false, nil
}

func TestPrepareLengthSearchAndWallBudgetExhausted(t *testing.T) {
	env := setupPrismTestEnv(t, 0)
	lockPath := filepath.Join(env.lockDir, hostlock.LockFileName)
	statePath := filepath.Join(env.lockDir, hostlock.StateFileName)

	// 1. Search exhausted -> exit 3, incomplete, no prompt.txt.
	ls := newLengthPrismServer(t, env.modelPath, func(_ string) int { return 5 })
	cfgPath := writeConfigWithServer(t, env, ls.srv.URL, "")
	specPath := writeLengthSpecFile(t, env.dir, "exhaust.json", map[string]any{
		"prefix": "a", "suffix": "b", "padding_unit": "x",
		"target_tokens": int64(500), "tolerance_tokens": int64(1),
		"max_repetitions": int64(10), "max_probes": int64(8),
		"max_characters": int64(128), "max_wall_seconds": int64(30),
	})
	exRes := ExecutePrepareLength(context.Background(), PrepareLengthOptions{
		ConfigPath: cfgPath, SpecPath: specPath,
		OutDir: filepath.Join(t.TempDir(), "exhaust-out"),
		LockPath: lockPath, StatePath: statePath,
		PreflightFn: env.mockPreflight(), EnvironmentFn: mockEnvSnapshot,
	})
	if exRes.ExitCode != 3 || exRes.Status != "search_exhausted" || exRes.Completeness != "incomplete" || exRes.EvidenceDir == nil {
		t.Fatalf("search_exhausted unexpected: %+v", exRes)
	}
	if _, err := os.Stat(filepath.Join(*exRes.EvidenceDir, "prompt.txt")); !os.IsNotExist(err) {
		t.Fatalf("prompt.txt must not exist when search_exhausted")
	}

	// 2. Wall budget exhausted -> exit 3, wall_budget_exhausted, incomplete, no prompt.txt.
	ls.mu.Lock()
	ls.tokenDelay = 45 * time.Millisecond
	ls.mu.Unlock()
	wallRes := ExecutePrepareLength(context.Background(), PrepareLengthOptions{
		ConfigPath: cfgPath, SpecPath: specPath,
		OutDir: filepath.Join(t.TempDir(), "wall-out"),
		LockPath: lockPath, StatePath: statePath,
		PreflightFn: env.mockPreflight(), EnvironmentFn: mockEnvSnapshot,
		WallTimeoutOverride: 75 * time.Millisecond,
	})
	if wallRes.ExitCode != 3 || wallRes.Status != "wall_budget_exhausted" || wallRes.Completeness != "incomplete" || wallRes.EvidenceDir == nil {
		t.Fatalf("wall_budget_exhausted unexpected: %+v", wallRes)
	}
	if _, err := os.Stat(filepath.Join(*wallRes.EvidenceDir, "preparation-manifest.json")); err != nil {
		t.Fatalf("preparation-manifest.json missing on wall timeout: %v", err)
	}
}

func TestPrepareLengthPreconditionFailures(t *testing.T) {
	env := setupPrismTestEnv(t, 0)
	ls := newLengthPrismServer(t, env.modelPath, func(_ string) int { return 10 })
	cfgPath := writeConfigWithServer(t, env, ls.srv.URL, "")
	lockPath := filepath.Join(env.lockDir, hostlock.LockFileName)
	statePath := filepath.Join(env.lockDir, hostlock.StateFileName)

	// 1. Context budget exceeded.
	bigSpec := writeLengthSpecFile(t, env.dir, "big.json", map[string]any{
		"prefix": "a", "suffix": "b", "padding_unit": "x",
		"target_tokens": int64(4050), "tolerance_tokens": int64(10),
		"max_repetitions": int64(10), "max_probes": int64(8),
		"max_characters": int64(128), "max_wall_seconds": int64(30),
	})
	ctxRes := ExecutePrepareLength(context.Background(), PrepareLengthOptions{
		ConfigPath: cfgPath, SpecPath: bigSpec, OutDir: filepath.Join(t.TempDir(), "o1"),
		LockPath: lockPath, StatePath: statePath, PreflightFn: env.mockPreflight(),
	})
	if ctxRes.ExitCode != 2 || len(ctxRes.Limitations) != 1 || ctxRes.Limitations[0] != "declared_length_context_budget_exceeded" {
		t.Fatalf("context budget unexpected: %+v", ctxRes)
	}

	// 2. Dirty host lock refused.
	goodSpec := writeLengthSpecFile(t, env.dir, "good.json", map[string]any{
		"prefix": "a", "suffix": "b", "padding_unit": "x",
		"target_tokens": int64(20), "tolerance_tokens": int64(1),
		"max_repetitions": int64(20), "max_probes": int64(8),
		"max_characters": int64(128), "max_wall_seconds": int64(30),
	})
	dirtyLockDir := t.TempDir()
	dirtyLockPath := filepath.Join(dirtyLockDir, hostlock.LockFileName)
	dirtyStatePath := filepath.Join(dirtyLockDir, hostlock.StateFileName)
	lk, err := hostlock.Acquire(dirtyLockPath, dirtyStatePath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lk.MarkDirty("run-dirty", ls.srv.URL, int64(env.pid), env.ticks, "req-1", "run"); err != nil {
		t.Fatal(err)
	}
	_ = lk.Release()
	dirtyRes := ExecutePrepareLength(context.Background(), PrepareLengthOptions{
		ConfigPath: cfgPath, SpecPath: goodSpec, OutDir: filepath.Join(t.TempDir(), "o2"),
		LockPath: dirtyLockPath, StatePath: dirtyStatePath, PreflightFn: env.mockPreflight(),
	})
	if dirtyRes.ExitCode != 2 || len(dirtyRes.Limitations) != 1 || dirtyRes.Limitations[0] != "length_preparation_requires_clean_service" {
		t.Fatalf("dirty lock unexpected: %+v", dirtyRes)
	}

	// 3. Redacted secret inside spec rejected.
	t.Setenv("TEST_PREPARE_SECRET_KEY", "super-secret-value-123")
	secCfg := writeConfigWithServer(t, env, ls.srv.URL, "TEST_PREPARE_SECRET_KEY")
	secSpec := writeLengthSpecFile(t, env.dir, "sec.json", map[string]any{
		"prefix": "leak super-secret-value-123 here", "suffix": "b", "padding_unit": "x",
		"target_tokens": int64(20), "tolerance_tokens": int64(1),
		"max_repetitions": int64(20), "max_probes": int64(8),
		"max_characters": int64(128), "max_wall_seconds": int64(30),
	})
	secRes := ExecutePrepareLength(context.Background(), PrepareLengthOptions{
		ConfigPath: secCfg, SpecPath: secSpec, OutDir: filepath.Join(t.TempDir(), "o3"),
		LockPath: lockPath, StatePath: statePath, PreflightFn: env.mockPreflight(),
	})
	if secRes.ExitCode != 4 || len(secRes.Limitations) != 1 || secRes.Limitations[0] != "length_spec_contains_redacted_input" {
		t.Fatalf("redacted spec unexpected: %+v", secRes)
	}

	// 4. Busy service -> length_preparation_service_not_idle.
	busyRes := ExecutePrepareLength(context.Background(), PrepareLengthOptions{
		ConfigPath: cfgPath, SpecPath: goodSpec, OutDir: filepath.Join(t.TempDir(), "o4"),
		LockPath: lockPath, StatePath: statePath, PreflightFn: env.mockPreflight(),
		AdapterFactory: func(_ map[string]any, opts adapters.Options) (adapters.Adapter, error) {
			base, aErr := adapters.NewPrismAdapter(opts.Origin, opts)
			if aErr != nil {
				return nil, aErr
			}
			return &notIdlePrismAdapter{PrismAdapter: base}, nil
		},
	})
	if busyRes.ExitCode != 2 || len(busyRes.Limitations) != 1 || busyRes.Limitations[0] != "length_preparation_service_not_idle" {
		t.Fatalf("busy service unexpected: %+v", busyRes)
	}

	// 5. Existing output dir rejected.
	existing := filepath.Join(t.TempDir(), "exists")
	_ = os.Mkdir(existing, 0o700)
	exDirRes := ExecutePrepareLength(context.Background(), PrepareLengthOptions{
		ConfigPath: cfgPath, SpecPath: goodSpec, OutDir: existing,
		LockPath: lockPath, StatePath: statePath, PreflightFn: env.mockPreflight(),
	})
	if exDirRes.ExitCode != 4 || len(exDirRes.Limitations) != 1 || exDirRes.Limitations[0] != "io_error" {
		t.Fatalf("existing out dir unexpected: %+v", exDirRes)
	}
}
