package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/analysis"
	"inferyard/internal/config"
	"inferyard/internal/tuning"
)

func TestCLIComparePlanAndCompareEnginesTuningE2E(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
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

func TestCLICompareEnginesTuningCaseSetAndPerCaseSign(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin := buildW4cCLI(t)
	leftCfg, rightCfg, runtimeDoc, bindA, bindB, bundleDoc := buildCLITuningFixtures(t)

	planDir := filepath.Join(t.TempDir(), "frozen-tuning-plan")
	code, stdout, stderr := runCLICmd(t, bin, nil,
		"compare-plan", "--mode", "tuning", "--schedule", "abba",
		"--left-config", leftCfg, "--right-config", rightCfg, "--out", planDir,
	)
	if code != exitOK {
		t.Fatalf("compare-plan failed: code=%d stderr=%q stdout=%q", code, stderr, stdout)
	}
	frozen, err := config.ReadFrozenTuningPlan(planDir)
	if err != nil {
		t.Fatal(err)
	}

	t.Run("rejects mismatched case sets across blocks with non-zero exit", func(t *testing.T) {
		batchDir := filepath.Join(t.TempDir(), "batch-mismatch")
		runsDir := filepath.Join(batchDir, "runs")
		if err := os.MkdirAll(runsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, slot := range frozen.Slots {
			cfg, bind := frozen.ConfigA, bindA
			cids := []string{"qa-01", "qa-02", "qa-03"}
			if slot.Side == "b" {
				cfg, bind = frozen.ConfigB, bindB
				cids = []string{"qa-01"}
			}
			sealCLITuningBlockCases(t, runsDir, slot.WorkloadID, cfg, runtimeDoc, bind, bundleDoc, cids, nil, 60.0)
		}
		code, _, stderr := runCLICmd(t, bin, nil,
			"compare-engines", "--plan", planDir, "--batch", batchDir, "--out", filepath.Join(t.TempDir(), "out"),
		)
		if code == exitOK || !strings.Contains(stderr, "tuning_compare_case_set_mismatch") {
			t.Fatalf("expected non-zero exit with tuning_compare_case_set_mismatch, code=%d stderr=%q", code, stderr)
		}
	})

	t.Run("per-case paired sign rate downgrades median win to leaning", func(t *testing.T) {
		batchDir := filepath.Join(t.TempDir(), "batch-sign")
		runsDir := filepath.Join(batchDir, "runs")
		if err := os.MkdirAll(runsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		speedsA := map[string]float64{"qa-01": 130.0, "qa-02": 150.0, "qa-03": 180.0}
		speedsB := map[string]float64{"qa-01": 129.0, "qa-02": 165.0, "qa-03": 179.0}
		for _, slot := range frozen.Slots {
			cfg, bind, perCase := frozen.ConfigA, bindA, speedsA
			if slot.Side == "b" {
				cfg, bind, perCase = frozen.ConfigB, bindB, speedsB
			}
			sealCLITuningBlockCases(t, runsDir, slot.WorkloadID, cfg, runtimeDoc, bind, bundleDoc, nil, perCase, 150.0)
		}
		outDir := filepath.Join(t.TempDir(), "out-sign")
		code, stdout, stderr := runCLICmd(t, bin, nil,
			"compare-engines", "--plan", planDir, "--batch", batchDir, "--out", outDir,
		)
		if code != exitOK {
			t.Fatalf("compare-engines failed: code=%d stderr=%q stdout=%q", code, stderr, stdout)
		}
		raw, err := os.ReadFile(filepath.Join(outDir, "tuning-comparison.json"))
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		abba := doc["abba"].(map[string]any)
		rate := abba["paired_sign_rate"].(float64)
		if math.Abs(rate-1.0/3.0) > 1e-6 {
			t.Fatalf("paired_sign_rate = %v, want 1/3", rate)
		}
		reasonsAny := doc["reasons"].([]any)
		reasons := make([]string, len(reasonsAny))
		for i, r := range reasonsAny {
			reasons[i] = r.(string)
		}
		if doc["verdict"] != tuning.VerdictLeaning || !slices.Contains(reasons, "sign_near_half") {
			t.Fatalf("verdict=%v reasons=%v, want leaning with sign_near_half", doc["verdict"], reasons)
		}
	})

	t.Run("rejects block cancelled before first case without writing ledger", func(t *testing.T) {
		batchDir := filepath.Join(t.TempDir(), "batch-cancelled")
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
			blockDirs[i] = sealCLITuningBlockWithCancel(t, runsDir, slot.WorkloadID, cfg, runtimeDoc, bind, bundleDoc, nil, nil, speeds[i], i == 1)
		}
		ledgerPath := filepath.Join(t.TempDir(), "ledger", "tuning-ledger.jsonl")
		code, _, stderr := runCLICmd(t, bin, nil,
			"compare-engines", "--plan", planDir, "--batch", batchDir, "--out", filepath.Join(t.TempDir(), "out"), "--ledger", ledgerPath,
		)
		if code == exitOK || !strings.Contains(stderr, "tuning_compare_case_set_mismatch") {
			t.Fatalf("expected --batch rejection with tuning_compare_case_set_mismatch, code=%d stderr=%q", code, stderr)
		}
		if _, err := os.Stat(ledgerPath); !os.IsNotExist(err) {
			t.Fatalf("expected ledger not written on rejected cancelled block, stat err=%v", err)
		}
		code, _, stderr = runCLICmd(t, bin, nil,
			"compare-engines", "--plan", planDir,
			"--block", blockDirs[0], "--block", blockDirs[1], "--block", blockDirs[2], "--block", blockDirs[3],
			"--out", filepath.Join(t.TempDir(), "out-blocks"),
		)
		if code == exitOK || !strings.Contains(stderr, "tuning_compare_case_set_mismatch") {
			t.Fatalf("expected --block rejection with tuning_compare_case_set_mismatch, code=%d stderr=%q", code, stderr)
		}
	})
}
