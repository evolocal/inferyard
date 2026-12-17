package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/tuning"
)

func TestCLIComparePlanAndCompareEnginesTuningE2E(t *testing.T) {
	bin := buildW4cCLI(t)
	leftCfg, rightCfg, runtimeDoc, bindA, bindB, bundleDoc := buildCLITuningFixtures(t)

	// Freeze ABBA tuning plan via CLI.
	planDir := filepath.Join(t.TempDir(), "frozen-tuning-plan")
	code, stdout, stderr := runCLICmd(t, bin, nil,
		"compare-plan", "--mode", "tuning", "--schedule", "abba",
		"--left-config", leftCfg, "--right-config", rightCfg, "--out", planDir,
	)
	if code != exitOK {
		t.Fatalf("compare-plan --mode tuning failed: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	var planEnv map[string]any
	if err := json.Unmarshal([]byte(stdout), &planEnv); err != nil {
		t.Fatalf("decode compare-plan stdout: %v\n%s", err, stdout)
	}
	planDetails := planEnv["details"].(map[string]any)
	if planEnv["status"] != "frozen" || planDetails["definition"] != config.TuningComparisonPlanDefinition || planDetails["schedule"] != "abba" {
		t.Fatalf("unexpected compare-plan output: %+v", planEnv)
	}

	// Seal 4 blocks matching frozen plan slots inside <batch>/runs.
	frozen, err := config.ReadFrozenTuningPlan(planDir)
	if err != nil {
		t.Fatal(err)
	}
	batchDir := filepath.Join(t.TempDir(), "batch")
	runsDir := filepath.Join(batchDir, "runs")
	if err := os.MkdirAll(runsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	speeds := []float64{50.0, 62.0, 64.0, 50.2}
	blockDirs := make([]string, 4)
	for i, slot := range frozen.Slots {
		cfg, bind := frozen.ConfigA, bindA
		if slot.Side == "b" {
			cfg, bind = frozen.ConfigB, bindB
		}
		blockDirs[i] = sealCLITuningBlock(t, runsDir, slot.WorkloadID, cfg, runtimeDoc, bind, bundleDoc, speeds[i])
	}

	// Auto-dispatch compare-engines on tuning plan with --batch and --ledger.
	outDir := filepath.Join(t.TempDir(), "tuning-compare-out")
	ledgerPath := filepath.Join(t.TempDir(), "ledger", "tuning-ledger.jsonl")
	code, stdout, stderr = runCLICmd(t, bin, nil,
		"compare-engines",
		"--plan", filepath.Join(planDir, "plan.json"),
		"--batch", batchDir,
		"--out", outDir,
		"--ledger", ledgerPath,
	)
	if code != exitOK {
		t.Fatalf("compare-engines (tuning) failed: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	var cmpEnv map[string]any
	if err := json.Unmarshal([]byte(stdout), &cmpEnv); err != nil {
		t.Fatalf("decode compare-engines stdout: %v\n%s", err, stdout)
	}
	det := cmpEnv["details"].(map[string]any)
	if cmpEnv["status"] != "derived" || det["definition"] != analysis.TuningComparisonDefinition || det["verdict"] != tuning.VerdictPassed {
		t.Fatalf("unexpected compare-engines output: %+v", cmpEnv)
	}
	if _, err := os.Stat(filepath.Join(outDir, "tuning-comparison.json")); err != nil {
		t.Fatalf("missing tuning-comparison.json: %v", err)
	}
	if _, err := os.Stat(filepath.Join(outDir, "report.md")); err != nil {
		t.Fatalf("missing report.md: %v", err)
	}
	entries, err := tuning.ReadLedger(ledgerPath)
	if err != nil || len(entries) != 1 || entries[0].Source != "tuning-compare" || entries[0].Verdict != tuning.VerdictPassed {
		t.Fatalf("unexpected ledger entries: %+v (err=%v)", entries, err)
	}

	// Explicit --block mode also succeeds.
	outBlocksDir := filepath.Join(t.TempDir(), "tuning-compare-blocks-out")
	code, stdout, stderr = runCLICmd(t, bin, nil,
		"compare-engines", "--plan", planDir,
		"--block", blockDirs[0], "--block", blockDirs[1], "--block", blockDirs[2], "--block", blockDirs[3],
		"--out", outBlocksDir,
	)
	if code != exitOK {
		t.Fatalf("compare-engines --block failed: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}

	// Guard: --ledger rejected when plan is not tuning-comparison-plan.v1.
	nonTuningPlan := filepath.Join(t.TempDir(), "engine-plan.json")
	_ = os.WriteFile(nonTuningPlan, []byte(`{"schema_version":3}`), 0o644)
	code, _, stderr = runCLICmd(t, bin, nil,
		"compare-engines", "--plan", nonTuningPlan, "--batch", batchDir, "--out", filepath.Join(t.TempDir(), "x"), "--ledger", ledgerPath,
	)
	if code != exitBlocked || !strings.Contains(stderr, "--ledger") {
		t.Fatalf("expected blocked --ledger for non-tuning plan, code=%d stderr=%q", code, stderr)
	}
}
