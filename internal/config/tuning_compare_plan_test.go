package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/internal/evidence"
)

func makeUnitLocalTuningConfig(family, localPath, repo, reasoning string, ctxSize int64, args []string) map[string]any {
	return map[string]any{
		"schema_version": int64(3),
		"definition":     LocalConfigDefinition,
		"engine": map[string]any{
			"adapter":      LocalAdapter,
			"family":       family,
			"startup_args": stringSliceToAny(args),
		},
		"model": map[string]any{
			"display_name":    "unit-model",
			"local_path":      localPath,
			"repo":            repo,
			"template_sha256": strings.Repeat("a", 64),
		},
		"bundle": map[string]any{
			"path":    "bundle.json",
			"version": "v1",
		},
		"generation": map[string]any{
			"temperature":    int64(0),
			"max_tokens":     int64(512),
			"reasoning_mode": reasoning,
		},
		"conditions": map[string]any{
			"context_size": ctxSize,
		},
	}
}

func TestValidateTuningConfigPair(t *testing.T) {
	base := makeUnitLocalTuningConfig("llama-cpp", "/models/qwen.gguf", "Qwen/Qwen4-35B", "off", 32768, []string{"--port", "8080"})

	t.Run("valid same engine and model with changed startup_args", func(t *testing.T) {
		cand := deepCopyMap(base)
		cand["engine"].(map[string]any)["startup_args"] = stringSliceToAny([]string{"--port", "8081", "-fa", "on"})
		if got := ValidateTuningConfigPair(base, cand); len(got) != 0 {
			t.Fatalf("expected no blockers, got %v", got)
		}
	})

	t.Run("valid same repo without local_path and changed context_size", func(t *testing.T) {
		noPathBase := deepCopyMap(base)
		noPathBase["model"].(map[string]any)["local_path"] = ""
		noPathBase["model"].(map[string]any)["revision"] = "rev-1"
		noPathBase["model"].(map[string]any)["packing"] = "Q4_K_M"
		cand := deepCopyMap(noPathBase)
		cand["conditions"].(map[string]any)["context_size"] = int64(65536)
		if got := ValidateTuningConfigPair(noPathBase, cand); len(got) != 0 {
			t.Fatalf("expected no blockers when repo/revision/packing match without local_path and context_size changes, got %v", got)
		}
	})

	t.Run("valid symlink to same local model file", func(t *testing.T) {
		dir := t.TempDir()
		realPath := filepath.Join(dir, "qwen-Q4_K_M.gguf")
		linkPath := filepath.Join(dir, "alias.gguf")
		if err := os.WriteFile(realPath, []byte("gguf"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(realPath, linkPath); err != nil {
			t.Fatal(err)
		}
		left := makeUnitLocalTuningConfig("llama-cpp", realPath, "local", "off", 32768, []string{"-m", realPath, "--port", "8080"})
		right := makeUnitLocalTuningConfig("llama-cpp", linkPath, "local", "off", 32768, []string{"-m", linkPath, "--port", "8081", "-fa", "on"})
		if got := ValidateTuningConfigPair(left, right); len(got) != 0 {
			t.Fatalf("expected symlink to same model file to pass, got %v", got)
		}
	})

	t.Run("rejects local placeholder repo with different local_path", func(t *testing.T) {
		left := makeUnitLocalTuningConfig("llama-cpp", "/models/a.gguf", "local", "off", 32768, []string{"-m", "/models/a.gguf"})
		right := makeUnitLocalTuningConfig("llama-cpp", "/models/b.gguf", "local", "off", 32768, []string{"-m", "/models/b.gguf", "-fa", "on"})
		got := ValidateTuningConfigPair(left, right)
		if !slices.Contains(got, "tuning_mode_requires_same_model") {
			t.Fatalf("blockers = %v, want tuning_mode_requires_same_model", got)
		}
	})

	t.Run("rejects same HF repo with different local quantization files", func(t *testing.T) {
		left := makeUnitLocalTuningConfig("llama-cpp", "/models/qwen-Q4_K_M.gguf", "Qwen/Qwen4-35B", "off", 32768, []string{"-m", "/models/qwen-Q4_K_M.gguf"})
		right := makeUnitLocalTuningConfig("llama-cpp", "/models/qwen-Q8_0.gguf", "Qwen/Qwen4-35B", "off", 32768, []string{"-m", "/models/qwen-Q8_0.gguf", "-fa", "on"})
		got := ValidateTuningConfigPair(left, right)
		if !slices.Contains(got, "tuning_mode_requires_same_model") {
			t.Fatalf("blockers = %v, want tuning_mode_requires_same_model", got)
		}
	})

	t.Run("rejects local_path present on only one side or placeholder repo without local_path", func(t *testing.T) {
		oneMissing := deepCopyMap(base)
		oneMissing["model"].(map[string]any)["local_path"] = ""
		oneMissing["engine"].(map[string]any)["startup_args"] = stringSliceToAny([]string{"-fa", "on"})
		if got := ValidateTuningConfigPair(base, oneMissing); !slices.Contains(got, "tuning_mode_requires_same_model") {
			t.Fatalf("one-sided local_path blockers = %v, want tuning_mode_requires_same_model", got)
		}

		leftPlaceholder := makeUnitLocalTuningConfig("llama-cpp", "", "local", "off", 32768, nil)
		rightPlaceholder := makeUnitLocalTuningConfig("llama-cpp", "", "local", "off", 32768, []string{"-fa", "on"})
		if got := ValidateTuningConfigPair(leftPlaceholder, rightPlaceholder); !slices.Contains(got, "tuning_mode_requires_same_model") {
			t.Fatalf("placeholder repo blockers = %v, want tuning_mode_requires_same_model", got)
		}

		leftPack := makeUnitLocalTuningConfig("llama-cpp", "", "Qwen/Qwen4-35B", "off", 32768, nil)
		rightPack := makeUnitLocalTuningConfig("llama-cpp", "", "Qwen/Qwen4-35B", "off", 32768, []string{"-fa", "on"})
		leftPack["model"].(map[string]any)["packing"] = "Q4_K_M"
		rightPack["model"].(map[string]any)["packing"] = "Q8_0"
		if got := ValidateTuningConfigPair(leftPack, rightPack); !slices.Contains(got, "tuning_mode_requires_same_model") {
			t.Fatalf("different packing blockers = %v, want tuning_mode_requires_same_model", got)
		}
	})

	t.Run("rejects non-local profile", func(t *testing.T) {
		ext := deepCopyMap(base)
		delete(ext, "definition")
		got := ValidateTuningConfigPair(base, ext)
		if !slices.Equal(got, []string{"tuning_mode_requires_local_profile"}) {
			t.Fatalf("blockers = %v, want [tuning_mode_requires_local_profile]", got)
		}
	})

	t.Run("rejects different engine family", func(t *testing.T) {
		cand := deepCopyMap(base)
		cand["engine"].(map[string]any)["family"] = "mlx-lm"
		cand["engine"].(map[string]any)["startup_args"] = stringSliceToAny([]string{"-fa", "on"})
		got := ValidateTuningConfigPair(base, cand)
		if !slices.Contains(got, "tuning_mode_requires_same_engine_family") {
			t.Fatalf("blockers = %v, want tuning_mode_requires_same_engine_family", got)
		}
	})

	t.Run("rejects different model", func(t *testing.T) {
		cand := deepCopyMap(base)
		cand["model"].(map[string]any)["local_path"] = "/models/other.gguf"
		cand["model"].(map[string]any)["repo"] = "Other/Model"
		cand["engine"].(map[string]any)["startup_args"] = stringSliceToAny([]string{"-fa", "on"})
		got := ValidateTuningConfigPair(base, cand)
		if !slices.Contains(got, "tuning_mode_requires_same_model") {
			t.Fatalf("blockers = %v, want tuning_mode_requires_same_model", got)
		}
	})

	t.Run("rejects suite reasoning_mode and prompt condition differences", func(t *testing.T) {
		cand := deepCopyMap(base)
		cand["engine"].(map[string]any)["startup_args"] = stringSliceToAny([]string{"-fa", "on"})
		cand["bundle"].(map[string]any)["version"] = "v2"
		cand["generation"].(map[string]any)["reasoning_mode"] = "on"
		cand["generation"].(map[string]any)["max_tokens"] = int64(1024)
		cand["model"].(map[string]any)["template_sha256"] = strings.Repeat("b", 64)
		got := ValidateTuningConfigPair(base, cand)
		for _, want := range []string{
			"config.bundle.version:different",
			"config.generation.reasoning_mode:different",
			"config.generation.max_tokens:different",
			"config.model.template_sha256:different",
		} {
			if !slices.Contains(got, want) {
				t.Fatalf("blockers = %v, missing %q", got, want)
			}
		}
	})

	t.Run("rejects unchanged tuning even if port differs", func(t *testing.T) {
		cand := deepCopyMap(base)
		cand["engine"].(map[string]any)["startup_args"] = stringSliceToAny([]string{"--port", "9090"})
		got := ValidateTuningConfigPair(base, cand)
		if !slices.Equal(got, []string{"tuning_did_not_change"}) {
			t.Fatalf("blockers = %v, want [tuning_did_not_change]", got)
		}
	})

	t.Run("rejects unchanged tuning when only model path or endpoint flags differ", func(t *testing.T) {
		left := makeUnitLocalTuningConfig("llama-cpp", "/models/qwen.gguf", "local", "off", 32768, []string{
			"-m", "/models/qwen.gguf", "--host", "127.0.0.1", "-p", "8080", "--served-model-name", "qwen-a", "-fa", "on",
		})
		right := makeUnitLocalTuningConfig("llama-cpp", "/models/./qwen.gguf", "local", "off", 32768, []string{
			"--model=./qwen.gguf", "-H=127.0.0.1", "--port=9090", "--model-dir", "/models", "--model-path=/models/qwen.gguf",
			"--hf-repo=org/qwen", "--served-model-name=qwen-b", "-fa", "on",
		})
		got := ValidateTuningConfigPair(left, right)
		if !slices.Equal(got, []string{"tuning_did_not_change"}) {
			t.Fatalf("blockers = %v, want [tuning_did_not_change]", got)
		}
	})
}

func buildTuningFixturePair(t *testing.T, root string, rightArgs []string) (string, string) {
	t.Helper()
	baseFix := buildMLXCandidateFixture(t, root, []string{"$MODEL", "--port", "48857"})
	rawBase, err := os.ReadFile(baseFix.candidatePath)
	if err != nil {
		t.Fatal(err)
	}
	modelDir := filepath.Join(filepath.Dir(baseFix.candidatePath), "mlx-model")
	resolvedArgs := make([]string, len(rightArgs))
	for i, a := range rightArgs {
		resolvedArgs[i] = strings.ReplaceAll(a, "$MODEL", modelDir)
	}
	origLine := fmt.Sprintf("startup_args = %s", stringsJoinTOML([]string{modelDir, "--port", "48857"}))
	newLine := fmt.Sprintf("startup_args = %s", stringsJoinTOML(resolvedArgs))
	if !strings.Contains(string(rawBase), origLine) {
		t.Fatalf("could not find %q in candidate toml", origLine)
	}
	rightText := strings.Replace(string(rawBase), origLine, newLine, 1)
	rightPath := filepath.Join(filepath.Dir(baseFix.candidatePath), "candidate-b.toml")
	if err := os.WriteFile(rightPath, []byte(rightText), 0o644); err != nil {
		t.Fatal(err)
	}
	return baseFix.candidatePath, rightPath
}

func TestFreezeAndReadTuningComparisonPlan(t *testing.T) {
	src := t.TempDir()
	leftCfg, rightCfg := buildTuningFixturePair(t, src, []string{"$MODEL", "--port", "48858", "--kv-bits", "8"})

	t.Run("abba default schedule freeze and read", func(t *testing.T) {
		preview, err := FreezeTuningComparisonPlan(TuningComparisonPlanOptions{
			LeftConfigs:  []string{leftCfg},
			RightConfigs: []string{rightCfg},
		})
		if err != nil {
			t.Fatalf("preview FreezeTuningComparisonPlan: %v", err)
		}
		if preview["definition"] != TuningComparisonPlanDefinition || preview["schedule"] != TuningScheduleABBA {
			t.Fatalf("unexpected preview metadata: def=%v schedule=%v", preview["definition"], preview["schedule"])
		}

		outDir := filepath.Join(t.TempDir(), "plan-abba")
		plan, err := FreezeTuningComparisonPlan(TuningComparisonPlanOptions{
			LeftConfigs:  []string{leftCfg},
			RightConfigs: []string{rightCfg},
			Schedule:     TuningScheduleABBA,
			Destination:  outDir,
		})
		if err != nil {
			t.Fatalf("FreezeTuningComparisonPlan(abba): %v", err)
		}
		planFile := filepath.Join(outDir, "plan.json")
		if !IsTuningComparisonPlanFile(planFile) || !IsTuningComparisonPlanFile(outDir) {
			t.Fatalf("IsTuningComparisonPlanFile should return true for %s", planFile)
		}
		if IsTuningComparisonPlanFile(filepath.Join(outDir, "nonexistent.json")) {
			t.Fatalf("IsTuningComparisonPlanFile should return false for missing path")
		}

		frozen, err := ReadFrozenTuningPlan(planFile)
		if err != nil {
			t.Fatalf("ReadFrozenTuningPlan: %v", err)
		}
		if frozen.Schedule != TuningScheduleABBA || len(frozen.Slots) != 4 {
			t.Fatalf("schedule=%q len(slots)=%d, want abba/4", frozen.Schedule, len(frozen.Slots))
		}
		wantSides := []string{"a", "b", "b", "a"}
		for i, slot := range frozen.Slots {
			if slot.Block != i+1 || slot.Side != wantSides[i] {
				t.Fatalf("slot[%d] = %+v, want block=%d side=%s", i, slot, i+1, wantSides[i])
			}
			wantPath, wantSHA := "config-a.json", frozen.ConfigASHA
			if slot.Side == "b" {
				wantPath, wantSHA = "config-b.json", frozen.ConfigBSHA
			}
			if slot.ConfigPath != wantPath || slot.ConfigSHA256 != wantSHA {
				t.Fatalf("slot[%d] config ref = (%s,%s), want (%s,%s)", i, slot.ConfigPath, slot.ConfigSHA256, wantPath, wantSHA)
			}
		}
		if plan["plan_sha256"] != frozen.Plan["plan_sha256"] {
			t.Fatalf("plan_sha256 mismatch")
		}

		// Tampering config-a.json must fail source hash check.
		tamperDir := filepath.Join(t.TempDir(), "plan-tamper")
		if _, err := FreezeTuningComparisonPlan(TuningComparisonPlanOptions{
			LeftConfigs: []string{leftCfg}, RightConfigs: []string{rightCfg}, Destination: tamperDir,
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(tamperDir, "config-a.json"), []byte(`{"tampered":true}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := ReadFrozenTuningPlan(filepath.Join(tamperDir, "plan.json")); !evidence.IsEvidenceCode(err, "plan_source_hash_mismatch") {
			t.Fatalf("tampered config-a err = %v, want plan_source_hash_mismatch", err)
		}

		// Tampering plan.json must fail plan_content_hash_mismatch.
		tamperedPlan := deepCopyMap(plan)
		tamperedPlan["plan_sha256"] = strings.Repeat("f", 64)
		badPlanPath := filepath.Join(outDir, "bad-plan.json")
		writeCanonicalJSONFile(t, badPlanPath, tamperedPlan)
		if _, err := ReadFrozenTuningPlan(badPlanPath); !evidence.IsEvidenceCode(err, "plan_content_hash_mismatch") {
			t.Fatalf("tampered plan err = %v, want plan_content_hash_mismatch", err)
		}
	})

	t.Run("abab schedule freezes 6 alternating blocks", func(t *testing.T) {
		outDir := filepath.Join(t.TempDir(), "plan-abab")
		if _, err := FreezeTuningComparisonPlan(TuningComparisonPlanOptions{
			LeftConfigs:  []string{leftCfg},
			RightConfigs: []string{rightCfg},
			Schedule:     TuningScheduleABAB,
			Destination:  outDir,
		}); err != nil {
			t.Fatalf("FreezeTuningComparisonPlan(abab): %v", err)
		}
		frozen, err := ReadFrozenTuningPlan(outDir)
		if err != nil {
			t.Fatalf("ReadFrozenTuningPlan(abab): %v", err)
		}
		wantSides := []string{"a", "b", "a", "b", "a", "b"}
		if frozen.Schedule != TuningScheduleABAB || len(frozen.Slots) != 6 {
			t.Fatalf("schedule=%q len(slots)=%d, want abab/6", frozen.Schedule, len(frozen.Slots))
		}
		for i, want := range wantSides {
			if frozen.Slots[i].Side != want || frozen.Slots[i].Block != i+1 {
				t.Fatalf("slot[%d] = %+v, want block=%d side=%s", i, frozen.Slots[i], i+1, want)
			}
		}
	})

	t.Run("invalid schedule is rejected", func(t *testing.T) {
		if _, err := FreezeTuningComparisonPlan(TuningComparisonPlanOptions{
			LeftConfigs: []string{leftCfg}, RightConfigs: []string{rightCfg}, Schedule: "ab",
		}); err == nil {
			t.Fatalf("expected error for invalid schedule")
		}
	})
}
