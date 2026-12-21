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
		"schema_version": int64(3), "definition": LocalConfigDefinition,
		"engine":     map[string]any{"adapter": LocalAdapter, "family": family, "startup_args": stringSliceToAny(args)},
		"model":      map[string]any{"display_name": "unit", "local_path": localPath, "repo": repo, "template_sha256": strings.Repeat("a", 64)},
		"bundle":     map[string]any{"path": "bundle.json", "version": "v1"},
		"generation": map[string]any{"temperature": int64(0), "max_tokens": int64(512), "reasoning_mode": reasoning},
		"conditions": map[string]any{"context_size": ctxSize},
	}
}

func TestValidateTuningConfigPair(t *testing.T) {
	base := makeUnitLocalTuningConfig("llama-cpp", "/models/qwen.gguf", "Qwen/Qwen4-35B", "off", 32768, []string{"--port", "8080"})
	cand := deepCopyMap(base)
	cand["engine"].(map[string]any)["startup_args"] = stringSliceToAny([]string{"--port", "8081", "-fa", "on"})
	if got := ValidateTuningConfigPair(base, cand); len(got) != 0 {
		t.Fatalf("valid pair blockers = %v", got)
	}
	// Symlink to same model passes.
	dir := t.TempDir()
	realPath, linkPath := filepath.Join(dir, "qwen.gguf"), filepath.Join(dir, "alias.gguf")
	_ = os.WriteFile(realPath, []byte("gguf"), 0o644)
	_ = os.Symlink(realPath, linkPath)
	if got := ValidateTuningConfigPair(
		makeUnitLocalTuningConfig("llama-cpp", realPath, "local", "off", 32768, []string{"-m", realPath}),
		makeUnitLocalTuningConfig("llama-cpp", linkPath, "local", "off", 32768, []string{"-m", linkPath, "-fa", "on"}),
	); len(got) != 0 {
		t.Fatalf("symlink same model blockers = %v", got)
	}
	// Repo fallback without local_path + context_size change passes.
	noPath := deepCopyMap(base)
	noPath["model"].(map[string]any)["local_path"], noPath["model"].(map[string]any)["revision"], noPath["model"].(map[string]any)["packing"] = "", "rev-1", "Q4_K_M"
	noPathCand := deepCopyMap(noPath)
	noPathCand["conditions"].(map[string]any)["context_size"] = int64(65536)
	if got := ValidateTuningConfigPair(noPath, noPathCand); len(got) != 0 {
		t.Fatalf("repo fallback blockers = %v", got)
	}
	// Rejection cases.
	nonLocal := deepCopyMap(base)
	delete(nonLocal, "definition")
	if got := ValidateTuningConfigPair(base, nonLocal); !slices.Equal(got, []string{"tuning_mode_requires_local_profile"}) {
		t.Fatalf("non-local = %v", got)
	}
	for _, tc := range []struct {
		name string
		l, r map[string]any
		want []string
	}{
		{"diff local_path", makeUnitLocalTuningConfig("llama-cpp", "/m/a.gguf", "local", "off", 32768, nil), makeUnitLocalTuningConfig("llama-cpp", "/m/b.gguf", "local", "off", 32768, []string{"-fa", "on"}), []string{"tuning_mode_requires_same_model"}},
		{"placeholder repo", makeUnitLocalTuningConfig("llama-cpp", "", "local", "off", 32768, nil), makeUnitLocalTuningConfig("llama-cpp", "", "local", "off", 32768, []string{"-fa", "on"}), []string{"tuning_mode_requires_same_model"}},
		{"diff family", base, makeUnitLocalTuningConfig("mlx-lm", "/models/qwen.gguf", "Qwen/Qwen4-35B", "off", 32768, []string{"-fa", "on"}), []string{"tuning_mode_requires_same_engine_family"}},
		{"unchanged port/model flags", makeUnitLocalTuningConfig("llama-cpp", "/m/q.gguf", "local", "off", 32768, []string{"-m", "/m/q.gguf", "--host", "127.0.0.1", "-p", "8080", "-fa", "on"}), makeUnitLocalTuningConfig("llama-cpp", "/m/./q.gguf", "local", "off", 32768, []string{"--model=./q.gguf", "-H=127.0.0.1", "--port=9090", "-fa", "on"}), []string{"tuning_did_not_change"}},
	} {
		got := ValidateTuningConfigPair(tc.l, tc.r)
		for _, w := range tc.want {
			if !slices.Contains(got, w) {
				t.Fatalf("%s: got %v, missing %q", tc.name, got, w)
			}
		}
	}
	diffCond := deepCopyMap(cand)
	diffCond["bundle"].(map[string]any)["version"] = "v2"
	diffCond["generation"].(map[string]any)["reasoning_mode"] = "on"
	diffCond["generation"].(map[string]any)["max_tokens"] = int64(1024)
	diffCond["model"].(map[string]any)["template_sha256"] = strings.Repeat("b", 64)
	got := ValidateTuningConfigPair(base, diffCond)
	for _, want := range []string{"config.bundle.version:different", "config.generation.reasoning_mode:different", "config.generation.max_tokens:different", "config.model.template_sha256:different"} {
		if !slices.Contains(got, want) {
			t.Fatalf("missing %q in %v", want, got)
		}
	}
}

func TestFreezeAndReadTuningComparisonPlan(t *testing.T) {
	baseFix := buildMLXCandidateFixture(t, t.TempDir(), []string{"$MODEL", "--port", "48857"})
	rawBase, err := os.ReadFile(baseFix.candidatePath)
	if err != nil {
		t.Fatal(err)
	}
	modelDir := filepath.Join(filepath.Dir(baseFix.candidatePath), "mlx-model")
	rightPath := filepath.Join(filepath.Dir(baseFix.candidatePath), "candidate-b.toml")
	rightText := strings.Replace(string(rawBase),
		fmt.Sprintf("startup_args = %s", stringsJoinTOML([]string{modelDir, "--port", "48857"})),
		fmt.Sprintf("startup_args = %s", stringsJoinTOML([]string{modelDir, "--port", "48858", "--kv-bits", "8"})), 1)
	_ = os.WriteFile(rightPath, []byte(rightText), 0o644)

	for _, tc := range []struct {
		sched string
		sides []string
	}{
		{TuningScheduleABBA, []string{"a", "b", "b", "a"}},
		{TuningScheduleABAB, []string{"a", "b", "a", "b", "a", "b"}},
	} {
		outDir := filepath.Join(t.TempDir(), "plan-"+tc.sched)
		plan, err := FreezeTuningComparisonPlan(TuningComparisonPlanOptions{
			LeftConfigs: []string{baseFix.candidatePath}, RightConfigs: []string{rightPath}, Schedule: tc.sched, Destination: outDir,
		})
		if err != nil {
			t.Fatalf("Freeze(%s): %v", tc.sched, err)
		}
		if !IsTuningComparisonPlanFile(outDir) || IsTuningComparisonPlanFile(filepath.Join(outDir, "missing.json")) {
			t.Fatalf("IsTuningComparisonPlanFile mismatch for %s", tc.sched)
		}
		frozen, err := ReadFrozenTuningPlan(outDir)
		if err != nil || frozen.Schedule != tc.sched || len(frozen.Slots) != len(tc.sides) || plan["plan_sha256"] != frozen.Plan["plan_sha256"] {
			t.Fatalf("ReadFrozenTuningPlan(%s) failed: err=%v", tc.sched, err)
		}
		for i, want := range tc.sides {
			if frozen.Slots[i].Block != i+1 || frozen.Slots[i].Side != want {
				t.Fatalf("slot[%d] = %+v, want %d/%s", i, frozen.Slots[i], i+1, want)
			}
		}
	}
	// Tamper checks and invalid schedule.
	tamperDir := filepath.Join(t.TempDir(), "tamper")
	plan, err := FreezeTuningComparisonPlan(TuningComparisonPlanOptions{LeftConfigs: []string{baseFix.candidatePath}, RightConfigs: []string{rightPath}, Destination: tamperDir})
	if err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(tamperDir, "config-a.json"), []byte(`{"tampered":true}`), 0o644)
	if _, err := ReadFrozenTuningPlan(filepath.Join(tamperDir, "plan.json")); !evidence.IsEvidenceCode(err, "plan_source_hash_mismatch") {
		t.Fatalf("tampered config err = %v", err)
	}
	badPlan := deepCopyMap(plan)
	badPlan["plan_sha256"] = strings.Repeat("f", 64)
	badPath, _ := writeCanonicalJSONFile(t, filepath.Join(tamperDir, "bad.json"), badPlan)
	if _, err := ReadFrozenTuningPlan(badPath); !evidence.IsEvidenceCode(err, "plan_content_hash_mismatch") {
		t.Fatalf("tampered plan err = %v", err)
	}
	if _, err := FreezeTuningComparisonPlan(TuningComparisonPlanOptions{LeftConfigs: []string{baseFix.candidatePath}, RightConfigs: []string{rightPath}, Schedule: "ab"}); err == nil {
		t.Fatal("expected error for invalid schedule")
	}
}
