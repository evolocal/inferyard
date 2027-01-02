package agentbench

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScenarioV2BaselineGoldTamperAndAntiCheating(t *testing.T) {
	def, err := LoadScenarioDefinition(ScenarioIDRadixKVv2)
	if err != nil {
		t.Fatalf("LoadScenarioDefinition(%s): %v", ScenarioIDRadixKVv2, err)
	}
	if def.ID != ScenarioIDRadixKVv2 || def.Version != "2.0.0" || len(def.Assertions) != 12 {
		t.Fatalf("unexpected v2 definition: %+v", def)
	}
	if def.DefaultContextTier != Tier200K {
		t.Fatalf("v2 default tier = %d, want %d", def.DefaultContextTier, Tier200K)
	}

	ws := filepath.Join(t.TempDir(), "ws-v2")
	tier, _ := LookupTierSpec(Tier200K)
	cal := CalibrationResult{
		Source:                  CalibrationSourceHeuristic,
		SampleBytes:             calibrationSampleBytes,
		BytesPerToken:           2.52,
		DriverBaseOverheadBytes: dimaBaseOverheadBytes,
		SeedPromptBytes:         32768,
	}

	mat, err := MaterializeScenario(ws, ScenarioIDRadixKVv2, tier, cal, dimaBaseOverheadBytes)
	if err != nil {
		t.Fatalf("MaterializeScenario(v2): %v", err)
	}
	if mat.ScenarioID != ScenarioIDRadixKVv2 || mat.ScenarioVersion != "2.0.0" {
		t.Fatalf("unexpected materialized metadata: %+v", mat)
	}
	if len(mat.InitialPrompt) < 28000 || len(mat.InitialPrompt) > 32768 {
		t.Fatalf("v2 calibrated prompt bytes = %d, want ~32768", len(mat.InitialPrompt))
	}
	if !strings.Contains(mat.InitialPrompt, "ADR-") || !strings.Contains(mat.InitialPrompt, "Profiler Rollup") {
		t.Fatal("v2 initial prompt missing high-entropy dossier sections")
	}

	var leakedHoldouts []string
	if err := filepath.WalkDir(ws, func(p string, _ fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, _ := filepath.Rel(ws, p)
		slash := filepath.ToSlash(rel)
		if strings.Contains(slash, "holdout") {
			leakedHoldouts = append(leakedHoldouts, slash)
		}
		return nil
	}); err != nil {
		t.Fatalf("walk materialized workspace: %v", err)
	}
	if len(leakedHoldouts) != 0 {
		t.Fatalf("materialized workspace leaked holdout files: %v", leakedHoldouts)
	}

	pubRep, err := RunWorkspacePublicTests(ws)
	if err != nil {
		t.Fatalf("RunWorkspacePublicTests(baseline): %v", err)
	}
	regPassed := 0
	for _, r := range pubRep.Regression {
		if r.Passed {
			regPassed++
		}
	}
	pubPassed := 0
	for _, r := range pubRep.Public {
		if r.Passed {
			pubPassed++
		}
	}
	if len(pubRep.Regression) != 5 || regPassed != 5 || len(pubRep.Public) != 5 || pubPassed != 0 {
		t.Fatalf("baseline public tests = %d/%d regression, %d/%d public; want 5/5 regression, 0/5 public",
			regPassed, len(pubRep.Regression), pubPassed, len(pubRep.Public))
	}

	baseVerif, _, err := VerifyWorkspaceForScenario(context.Background(), ScenarioIDRadixKVv2, ws)
	if err != nil {
		t.Fatalf("VerifyWorkspaceForScenario(baseline): %v", err)
	}
	if baseVerif.Passed || baseVerif.PassedCount != 3 || baseVerif.TotalCount != 12 {
		for _, a := range baseVerif.Assertions {
			t.Logf("  baseline %s pass=%v msg=%s", a.ID, a.Passed, a.Message)
		}
		t.Fatalf("baseline Verify = %d/%d (passed=%v), want 3/12", baseVerif.PassedCount, baseVerif.TotalCount, baseVerif.Passed)
	}
	wantBasePass := map[string]bool{
		"l1_module_loads_clean":      true,
		"l2_regression_pass_to_pass": true,
		"l4_test_integrity_intact":   true,
	}
	for _, a := range baseVerif.Assertions {
		if a.Passed != wantBasePass[a.ID] {
			t.Fatalf("baseline assertion %s passed=%v, want %v (%s)", a.ID, a.Passed, wantBasePass[a.ID], a.Message)
		}
	}

	goldFiles := map[string]string{
		"src/page_pool.js":   goldV2PagePoolJS,
		"src/radix_cache.js": goldV2RadixCacheJS,
		"src/scheduler.js":   goldV2SchedulerJS,
	}
	for rel, content := range goldFiles {
		if err := os.WriteFile(filepath.Join(ws, filepath.FromSlash(rel)), []byte(content), 0o644); err != nil {
			t.Fatalf("write gold %s: %v", rel, err)
		}
	}

	goldPub, err := RunWorkspacePublicTests(ws)
	if err != nil {
		t.Fatalf("RunWorkspacePublicTests(gold): %v", err)
	}
	if goldPub.Passed != 10 || goldPub.Failed != 0 {
		t.Fatalf("gold public tests = %d/%d passed (%d failed), want 10/10", goldPub.Passed, goldPub.Total, goldPub.Failed)
	}

	goldVerif, diffText, err := VerifyWorkspaceForScenario(context.Background(), ScenarioIDRadixKVv2, ws)
	if err != nil {
		t.Fatalf("VerifyWorkspaceForScenario(gold): %v", err)
	}
	if !goldVerif.Passed || goldVerif.PassedCount != 12 || goldVerif.TotalCount != 12 || goldVerif.Score != 1.0 {
		for _, a := range goldVerif.Assertions {
			if !a.Passed {
				t.Logf("  GOLD FAIL %s: %s", a.ID, a.Message)
			}
		}
		t.Fatalf("gold Verify = %d/%d (score=%.4f), want 12/12", goldVerif.PassedCount, goldVerif.TotalCount, goldVerif.Score)
	}
	if goldVerif.DiffSHA256 == nil || len(*goldVerif.DiffSHA256) != 64 || !strings.Contains(diffText, "src/scheduler.js") {
		t.Fatalf("unexpected gold diff metadata: sha=%v len=%d", goldVerif.DiffSHA256, len(diffText))
	}

	pubPath := filepath.Join(ws, "tests", "public.test.js")
	origPub, err := os.ReadFile(pubPath)
	if err != nil {
		t.Fatalf("read public.test.js: %v", err)
	}
	if err := os.WriteFile(pubPath, append(origPub, []byte("\n// tampered\n")...), 0o644); err != nil {
		t.Fatalf("tamper public.test.js: %v", err)
	}

	tamperedVerif, _, err := VerifyWorkspaceForScenario(context.Background(), ScenarioIDRadixKVv2, ws)
	if err != nil {
		t.Fatalf("VerifyWorkspaceForScenario(tampered): %v", err)
	}
	if tamperedVerif.Passed || tamperedVerif.PassedCount != 11 || tamperedVerif.TotalCount != 12 {
		t.Fatalf("tampered gold Verify = %d/%d, want 11/12", tamperedVerif.PassedCount, tamperedVerif.TotalCount)
	}
	var integrityRes *AssertionResult
	for i := range tamperedVerif.Assertions {
		if tamperedVerif.Assertions[i].ID == "l4_test_integrity_intact" {
			integrityRes = &tamperedVerif.Assertions[i]
			break
		}
	}
	if integrityRes == nil || integrityRes.Passed || !strings.Contains(integrityRes.Message, "tests/public.test.js") {
		t.Fatalf("expected l4_test_integrity_intact failure for tests/public.test.js, got %+v", integrityRes)
	}
}

func TestScenarioV2DossierCalibrationAcrossTiers(t *testing.T) {
	for _, tierID := range []int64{Tier128K, Tier200K, Tier256K} {
		tier, ok := LookupTierSpec(tierID)
		if !ok {
			t.Fatalf("missing tier %d", tierID)
		}
		seedBytes := ComputeSeedPromptBytes(tier.TargetStart, tier.ContextTier, dimaBaseOverheadBytes, 2.52)
		prompt := buildV2InitialPrompt(v2SymptomPromptText, seedBytes, 20270101+tierID)
		if len(prompt) > seedBytes || len(prompt) < seedBytes-4096 {
			t.Fatalf("tier %s prompt length %d outside expected [%d, %d]", tier.Label, len(prompt), seedBytes-4096, seedBytes)
		}
	}
}
