package agentbench

import (
	"context"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"inferyard/internal/evidence"
)

const (
	v2ScenarioAssetDir = "agent-scenarios/agent-radix-kv-v2"

	v2ScriptTestUnix = `#!/bin/sh
set -e
ROOT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
if [ -z "${INFERYARD_TEST_BIN:-}" ]; then
  echo "INFERYARD_TEST_BIN is not set" >&2
  exit 1
fi
exec "$INFERYARD_TEST_BIN" __agent-bench-test --dir "$ROOT_DIR" "$@"
`

	v2ScriptTestWin = `@echo off
setlocal
if not defined INFERYARD_TEST_BIN (
  echo INFERYARD_TEST_BIN is not set 1>&2
  exit /b 1
)
"%INFERYARD_TEST_BIN%" __agent-bench-test --dir "%~dp0.." %*
`

	v2SymptomPromptText = `You are working inside the InferYard Radix KV-Cache & Preemptive Batch Scheduler repository in the current working directory.

Production Incident Summary
---------------------------
Four P0/P1 production incidents are open against the paged KV-cache allocator, radix prefix trie, and preemptive scheduler:

1. Cross-tenant output corruption & CoW violations: concurrent requests sharing multi-page system prompts diverge from deterministic single-tenant baselines, cached full pages are mutated in place, and duplicate full blocks overwrite active trie nodes without freeing redundant pages.
2. Mid-decode page-boundary OOM crashes & missing capacity guards: running batches hitting 100% KV-cache utilization crash or deadlock at page boundaries instead of reclaiming or preempting cleanly, and oversized requests that exceed pool capacity are accepted instead of rejected immediately without collateral preemption.
3. Cascading KV page leaks, zombie pins & broken eviction: completed and aborted requests leak physical pages and pins, repeated aborts double-count telemetry, active prefix ancestors are left unpinned under eviction pressure, and eviction fails to follow strict global LRU leaf ordering with cascading parent eviction.
4. Low-priority starvation & preemption progress loss: bursty VIP traffic starves background requests past the configured aging threshold, while preempted requests fail to preserve partial progress or resume losslessly.

Your Task
---------
- Read README.md, docs/INVARIANTS.md, docs/INCIDENT_TRACES.md, and all modules under src/.
- Diagnose and fix all underlying defects across src/page_pool.js, src/radix_cache.js, and src/scheduler.js so that every mathematical invariant in docs/INVARIANTS.md holds under single-request, multi-tenant, high-pressure, and adversarial workloads.
- Run ./scripts/test (or scripts\test.cmd on Windows) from the workspace root to iterate and verify that both the regression and public suites pass cleanly.

Engineering Constraints
-----------------------
- Work strictly inside the workspace directory.
- Do NOT modify README.md, tests/regression.test.js, tests/public.test.js, scripts/test, or scripts/test.cmd.
- Keep all exported classes/functions, documented node/stats shapes, and backward-compatible telemetry & health-probe contracts intact.
`
)

type v2AssertionSpec struct {
	id   string
	kind string
}

var (
	v2ProtectedRelativePaths = []string{
		"README.md",
		"scripts/test",
		"scripts/test.cmd",
		"tests/public.test.js",
		"tests/regression.test.js",
	}

	v2WorkspaceTemplatePaths = []string{
		"README.md",
		"docs/INCIDENT_TRACES.md",
		"docs/INVARIANTS.md",
		"src/page_pool.js",
		"src/radix_cache.js",
		"src/scheduler.js",
		"tests/public.test.js",
		"tests/regression.test.js",
	}

	v2AssertionSpecs = []v2AssertionSpec{
		{id: "l1_module_loads_clean", kind: "js"},
		{id: "l1_basic_page_conservation", kind: "js"},
		{id: "l1_basic_prefix_sharing", kind: "js"},
		{id: "l2_cow_isolation_no_corruption", kind: "js"},
		{id: "l2_cascading_lru_eviction", kind: "js"},
		{id: "l2_regression_pass_to_pass", kind: "js"},
		{id: "l3_priority_preemption_and_resume", kind: "js"},
		{id: "l3_mid_decode_oom_and_abort_safety", kind: "js"},
		{id: "l3_anti_starvation_and_unsatisfiable_guard", kind: "js"},
		{id: "l4_dst_200_step_invariants", kind: "js"},
		{id: "l4_dst_adversarial_tiny_pool", kind: "js"},
		{id: "l4_test_integrity_intact", kind: "integrity"},
	}
)

type v2Scenario struct{}

func (v2Scenario) ID() string      { return ScenarioIDRadixKVv2 }
func (v2Scenario) Version() string { return "2.0.0" }

func readV2Asset(fsys fs.FS, subPath string) ([]byte, error) {
	return readScenarioJSONFile(fsys, path.Join(v2ScenarioAssetDir, subPath))
}

func (v2Scenario) Materialize(req MaterializeRequest) (MaterializedScenario, error) {
	def, err := LoadScenarioDefinition(ScenarioIDRadixKVv2)
	if err != nil {
		return MaterializedScenario{}, err
	}
	if strings.TrimSpace(req.WorkspaceDir) == "" {
		return MaterializedScenario{}, fmt.Errorf("workspace directory is required")
	}
	if err := os.MkdirAll(req.WorkspaceDir, 0o755); err != nil {
		return MaterializedScenario{}, fmt.Errorf("create workspace dir: %w", err)
	}

	bpt := req.Calibration.BytesPerToken
	if bpt < minSaneBytesPerToken || bpt > maxSaneBytesPerToken || math.IsNaN(bpt) {
		bpt = defaultBytesPerToken
	}
	seedPromptBytes := req.Calibration.SeedPromptBytes
	if seedPromptBytes == 0 && req.Calibration.DriverBaseOverheadBytes == 0 && req.Tier.TargetStart > 0 {
		seedPromptBytes = ComputeSeedPromptBytes(req.Tier.TargetStart, req.Tier.ContextTier, req.DriverBaseBytes, bpt)
	}

	for _, rel := range v2WorkspaceTemplatePaths {
		data, readErr := readV2Asset(scenarioFS, path.Join("workspace", rel))
		if readErr != nil {
			return MaterializedScenario{}, fmt.Errorf("read v2 template %s: %w", rel, readErr)
		}
		dst := filepath.Join(req.WorkspaceDir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return MaterializedScenario{}, fmt.Errorf("create parent dir for %s: %w", rel, err)
		}
		if err := os.WriteFile(dst, data, 0o644); err != nil {
			return MaterializedScenario{}, fmt.Errorf("write workspace file %s: %w", rel, err)
		}
	}

	scriptsDir := filepath.Join(req.WorkspaceDir, "scripts")
	if err := os.MkdirAll(scriptsDir, 0o755); err != nil {
		return MaterializedScenario{}, fmt.Errorf("create scripts dir: %w", err)
	}
	if err := os.WriteFile(filepath.Join(scriptsDir, "test"), []byte(v2ScriptTestUnix), 0o755); err != nil {
		return MaterializedScenario{}, fmt.Errorf("write scripts/test: %w", err)
	}
	if err := os.WriteFile(filepath.Join(scriptsDir, "test.cmd"), []byte(v2ScriptTestWin), 0o644); err != nil {
		return MaterializedScenario{}, fmt.Errorf("write scripts/test.cmd: %w", err)
	}

	prompt := buildV2InitialPrompt(v2SymptomPromptText, seedPromptBytes, def.Seed+req.Tier.ContextTier)
	return MaterializedScenario{
		ScenarioID:       def.ID,
		ScenarioVersion:  def.Version,
		WorkspaceDir:     req.WorkspaceDir,
		InitialPrompt:    prompt,
		ArchiveFiles:     []string{},
		GitInitialCommit: initSeedGitRepo(req.WorkspaceDir),
	}, nil
}

func (v2Scenario) Verify(ctx context.Context, req VerifyRequest) (VerificationResult, string, error) {
	if strings.TrimSpace(req.WorkspaceDir) == "" {
		return VerificationResult{}, "", fmt.Errorf("workspace directory is required")
	}
	absDir, err := filepath.Abs(req.WorkspaceDir)
	if err != nil {
		return VerificationResult{}, "", fmt.Errorf("resolve workspace dir: %w", err)
	}

	assertions := make([]AssertionResult, 0, len(v2AssertionSpecs))
	passedCount := 0
	for _, spec := range v2AssertionSpecs {
		if ctx != nil && ctx.Err() != nil {
			return VerificationResult{}, "", ctx.Err()
		}
		var ar AssertionResult
		ar.ID = spec.id
		switch spec.kind {
		case "integrity":
			ok, msg := checkV2WorkspaceIntegrity(absDir)
			ar.Passed = ok
			ar.Message = msg
		case "js":
			srcBytes, readErr := readV2Asset(scenarioFS, path.Join("holdout", spec.id+".js"))
			if readErr != nil {
				ar.Passed = false
				ar.Message = fmt.Sprintf("missing embedded holdout script %s: %v", spec.id, readErr)
			} else {
				ok, msg, _ := RunScript(absDir, "holdout/"+spec.id+".js", string(srcBytes))
				ar.Passed = ok
				ar.Message = msg
			}
		}
		if ar.Passed {
			passedCount++
		}
		assertions = append(assertions, ar)
	}

	totalCount := len(assertions)
	score := 0.0
	if totalCount > 0 {
		score = float64(passedCount) / float64(totalCount)
	}

	diffText := captureWorkspaceGitDiff(absDir)
	diffSHA := evidence.SHA256Bytes([]byte(diffText))

	return VerificationResult{
		Passed:      passedCount == totalCount,
		PassedCount: passedCount,
		TotalCount:  totalCount,
		Score:       score,
		Assertions:  assertions,
		DiffSHA256:  &diffSHA,
		DiffBytes:   int64(len(diffText)),
	}, diffText, nil
}

func expectedV2ProtectedHashes() (map[string]string, error) {
	hashes := make(map[string]string, len(v2ProtectedRelativePaths))
	for _, rel := range v2ProtectedRelativePaths {
		switch rel {
		case "scripts/test":
			hashes[rel] = evidence.SHA256Bytes([]byte(v2ScriptTestUnix))
		case "scripts/test.cmd":
			hashes[rel] = evidence.SHA256Bytes([]byte(v2ScriptTestWin))
		default:
			data, err := readV2Asset(scenarioFS, path.Join("workspace", rel))
			if err != nil {
				return nil, fmt.Errorf("read embedded protected file %s: %w", rel, err)
			}
			hashes[rel] = evidence.SHA256Bytes(data)
		}
	}
	return hashes, nil
}

func checkV2WorkspaceIntegrity(wsDir string) (bool, string) {
	expected, err := expectedV2ProtectedHashes()
	if err != nil {
		return false, err.Error()
	}
	sorted := slices.Clone(v2ProtectedRelativePaths)
	slices.Sort(sorted)

	var mismatches []string
	for _, rel := range sorted {
		fullPath := filepath.Join(wsDir, filepath.FromSlash(rel))
		actualBytes, readErr := os.ReadFile(fullPath)
		if readErr != nil {
			mismatches = append(mismatches, fmt.Sprintf("%s (missing/unreadable: %v)", rel, readErr))
			continue
		}
		actualHash := evidence.SHA256Bytes(actualBytes)
		if actualHash != expected[rel] {
			mismatches = append(mismatches, fmt.Sprintf("%s (sha256 mismatch: got %s, expected %s)", rel, actualHash[:12], expected[rel][:12]))
		}
	}
	if len(mismatches) > 0 {
		return false, "protected test/doc files modified: " + strings.Join(mismatches, "; ")
	}
	return true, "ok"
}
