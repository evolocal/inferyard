package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/config"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/tuning"
)

func TestTuneWashoutCLIFlagsValidationAndWiring(t *testing.T) {
	_, _, instFile, modelFile := makeFakeLlamaCLILayout(t)

	c, helpOut, _ := captureStdio(t, func() int { return run([]string{"tune", "llama-cpp", "--help"}) })
	want(t, c == 0, "tune llama-cpp --help failed: %d", c)
	for _, flag := range []string{"-washout-min-seconds", "-washout-max-seconds", "-washout-temp-tolerance", "-no-washout"} {
		want(t, strings.Contains(helpOut, flag), "help missing %q: %s", flag, helpOut)
	}

	for _, bad := range [][]string{
		{"tune", "llama-cpp", "--model", modelFile, "--washout-min-seconds", "-1"},
		{"tune", "llama-cpp", "--model", modelFile, "--washout-max-seconds", "-2"},
		{"tune", "llama-cpp", "--model", modelFile, "--washout-temp-tolerance", "0"},
		{"tune", "llama-cpp", "--model", modelFile, "--washout-temp-tolerance", "-1"},
		{"tune", "llama-cpp", "--model", modelFile, "--washout-min-seconds", "20", "--washout-max-seconds", "10"},
	} {
		bc, _, _ := captureStdio(t, func() int { return run(bad) })
		want(t, bc == exitBlocked, "expected blocked for %v, got %d", bad, bc)
	}

	origPlan := cliTunePlanFn
	t.Cleanup(func() { cliTunePlanFn = origPlan })
	var captured tuning.CLITuneRequest
	cliTunePlanFn = func(_ context.Context, req tuning.CLITuneRequest) (tuning.AutoTunePlan, error) {
		captured = req
		return tuning.AutoTunePlan{Supported: true, Model: "demo-8b"}, nil
	}

	code, _, errOut := captureStdio(t, func() int {
		return run([]string{
			"tune", "llama-cpp",
			"--installation", instFile,
			"--model", modelFile,
			"--washout-min-seconds", "8",
			"--washout-max-seconds", "45",
			"--washout-temp-tolerance", "2.5",
			"--no-washout",
			"--plan", "--json",
		})
	})
	want(t, code == 0, "expected washout plan success: code=%d err=%s", code, errOut)
	want(t, captured.Options.WashoutMinSeconds != nil && *captured.Options.WashoutMinSeconds == 8 &&
		captured.Options.WashoutMaxSeconds != nil && *captured.Options.WashoutMaxSeconds == 45 &&
		captured.Options.WashoutTempToleranceC != nil && *captured.Options.WashoutTempToleranceC == 2.5 &&
		captured.Options.NoWashout,
		"washout options not wired: %+v", captured.Options)
}

func TestTuneWashoutComparePlanAndEnginesCLI(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping L2 integration test in -short mode")
	}
	bin := sharedInferyardBin(t)
	leftCfg, rightCfg, runtimeDoc, bindA, bindB, bundleDoc := buildCLITuningFixtures(t)

	for _, bad := range [][]string{
		{"compare-plan", "--mode", "engine", "--left-config", leftCfg, "--right-config", rightCfg, "--washout-min-seconds", "10", "--dry-run"},
		{"compare-plan", "--mode", "tuning", "--left-config", leftCfg, "--right-config", rightCfg, "--washout-min-seconds", "-1", "--dry-run"},
		{"compare-plan", "--mode", "tuning", "--left-config", leftCfg, "--right-config", rightCfg, "--washout-temp-tolerance", "0", "--dry-run"},
		{"compare-plan", "--mode", "tuning", "--left-config", leftCfg, "--right-config", rightCfg, "--washout-freq-drop-pct", "100", "--dry-run"},
	} {
		c, _, _ := runCLICmd(t, bin, nil, bad...)
		want(t, c == exitBlocked, "expected blocked for %v, got %d", bad, c)
	}

	defaultPlanDir := filepath.Join(t.TempDir(), "plan-default")
	c, _, e := runCLICmd(t, bin, nil, "compare-plan", "--mode", "tuning", "--left-config", leftCfg, "--right-config", rightCfg, "--out", defaultPlanDir)
	want(t, c == exitOK, "freeze default plan: %d %q", c, e)
	frozenDef := must(config.ReadFrozenTuningPlan(defaultPlanDir))(t)

	washPlanDir := filepath.Join(t.TempDir(), "plan-washout")
	c, o, e := runCLICmd(t, bin, nil,
		"compare-plan", "--mode", "tuning",
		"--left-config", leftCfg, "--right-config", rightCfg,
		"--washout-min-seconds", "60", "--washout-temp-tolerance", "2.5", "--washout-freq-drop-pct", "4",
		"--out", washPlanDir,
	)
	want(t, c == exitOK, "freeze washout plan: %d %q %q", c, o, e)
	frozenWash := must(config.ReadFrozenTuningPlan(washPlanDir))(t)
	want(t, frozenWash.Washout.MinSeconds == 60 && frozenWash.Washout.MaxTempDeltaC == 2.5 && frozenWash.Washout.MaxFreqDropPct == 4,
		"unexpected frozen washout policy: %+v", frozenWash.Washout)
	want(t, frozenWash.Plan["plan_sha256"] != frozenDef.Plan["plan_sha256"], "washout policy must participate in plan_sha256")

	legacyDir := filepath.Join(t.TempDir(), "plan-legacy")
	noErr(t, os.MkdirAll(legacyDir, 0o755))
	for _, name := range []string{"config-a.json", "config-b.json", frozenDef.Plan["bundle"].(M)["path"].(string)} {
		raw := must(os.ReadFile(filepath.Join(defaultPlanDir, name)))(t)
		writeTestFile(t, filepath.Join(legacyDir, name), raw, 0o644)
	}
	legacyPlan := mustParseCanon(t, string(must(os.ReadFile(filepath.Join(defaultPlanDir, "plan.json")))(t)))
	delete(legacyPlan, "washout")
	legacyPlan["plan_sha256"] = must(config.PlanHash(legacyPlan))(t)
	writeTestFile(t, filepath.Join(legacyDir, "plan.json"), must(canonicaljson.MarshalCompact(legacyPlan))(t), 0o644)
	frozenLegacy := must(config.ReadFrozenTuningPlan(legacyDir))(t)
	want(t, frozenLegacy.Washout == config.DefaultTuningWashoutPolicy(), "legacy plan without washout must default cleanly: %+v", frozenLegacy.Washout)

	batchDir := t.TempDir()
	runsDir := filepath.Join(batchDir, "runs")
	noErr(t, os.MkdirAll(runsDir, 0o755))
	speeds := []float64{50, 62, 64, 50.2}
	for i, slot := range frozenWash.Slots {
		isB := slot.Side == "b"
		_ = sealCLITuningBlock(t, runsDir, slot.WorkloadID, pick(isB, frozenWash.ConfigB, frozenWash.ConfigA), runtimeDoc, pick(isB, bindB, bindA), bundleDoc, nil, nil, speeds[i], false)
	}
	outDir := filepath.Join(t.TempDir(), "out-washout")
	c, _, e = runCLICmd(t, bin, nil, "compare-engines", "--plan", washPlanDir, "--batch", batchDir, "--out", outDir)
	want(t, c == exitOK, "compare-engines washout: %d %q", c, e)
	doc := decodeJSONEnv(t, string(must(os.ReadFile(filepath.Join(outDir, "tuning-comparison.json")))(t)))
	_, hasTopWashout := doc["washout"]
	abbaDoc, _ := doc["abba"].(M)
	want(t, !hasTopWashout && abbaDoc != nil && abbaDoc["washout"] != nil,
		"washout must live solely under abba.washout: hasTop=%v abba=%+v", hasTopWashout, abbaDoc)
	want(t, doc["verdict"] == tuning.VerdictLeaning && slices.Contains(stringSliceFromAny(doc["reasons"]), "washout_gap_short"),
		"back-to-back blocks should violate 60s washout_min_seconds: verdict=%v reasons=%v washout=%+v", doc["verdict"], doc["reasons"], abbaDoc["washout"])
	reportMD := string(must(os.ReadFile(filepath.Join(outDir, "report.md")))(t))
	want(t, strings.Contains(reportMD, "## Thermal & Washout") && strings.Contains(reportMD, "| Thermal / Washout |"),
		"report.md missing thermal washout section:\n%s", reportMD)
}
