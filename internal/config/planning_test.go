package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/contracts/canonicaljson"
	"inferyard/internal/evidence"
)

func buildValidExperimentMap(t *testing.T, cfgRel, cfgSHA, bndRel, bndSHA string, caseIDs []string, order string, seed any) map[string]any {
	t.Helper()
	return map[string]any{
		"schema_version": int64(3),
		"experiment_id":  "exp-fixture-1",
		"name":           "Fixture Experiment",
		"definition_versions": map[string]any{
			"measurement": "phase2.v1",
			"scoring":     "phase2.v3",
			"comparison":  "phase2.v1",
		},
		"execution": map[string]any{
			"concurrency":        int64(1),
			"automatic_retries":  int64(0),
			"order":              order,
			"seed":               seed,
			"service_transition": "operator_verified",
		},
		"comparison": map[string]any{"mode": "model", "factor": nil},
		"budget": map[string]any{
			"max_requests":               int64(100),
			"max_wall_seconds":           int64(50000),
			"min_disk_bytes":             int64(1024),
			"min_available_memory_bytes": int64(1024),
		},
		"workloads": []any{
			map[string]any{
				"workload_id":             "wl-main",
				"purpose":                 "quality",
				"config":                  map[string]any{"path": cfgRel, "sha256": cfgSHA},
				"bundle":                  map[string]any{"path": bndRel, "sha256": bndSHA},
				"protocol":                map[string]any{"kind": "fixed", "case_ids": stringSliceToAny(caseIDs)},
				"repeats":                 int64(2),
				"timeout_seconds":         int64(180),
				"overhead_budget_seconds": int64(10),
				"input_target_tokens":     nil,
				"output_budget_tokens":    int64(512),
			},
		},
	}
}

func TestCompilePlanWriteAndReadFrozenPlan(t *testing.T) {
	srcDir := t.TempDir()
	bndPath, bndRaw := writeTestBundle(t, srcDir)
	bndSHA := evidence.SHA256Bytes(bndRaw)
	fixtureTOML, err := os.ReadFile(validFixturePath(t))
	if err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Replace(string(fixtureTOML), `path = "../contracts/bundle.valid.json"`, `path = "bundle.json"`, 1)
	cfgPath := filepath.Join(srcDir, "config.toml")
	if err := os.WriteFile(cfgPath, []byte(cfgText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgSHA := evidence.SHA256Bytes([]byte(cfgText))
	_ = bndPath

	bdoc, err := bundles.ValidateBundleBytes(bndRaw)
	if err != nil {
		t.Fatal(err)
	}
	var caseIDs []string
	for _, rc := range bdoc["cases"].([]any) {
		caseIDs = append(caseIDs, rc.(map[string]any)["case_id"].(string))
	}

	exp := buildValidExperimentMap(t, "config.toml", cfgSHA, "bundle.json", bndSHA, caseIDs, "seeded", int64(42))
	plan, err := CompilePlan(exp)
	if err != nil {
		t.Fatalf("CompilePlan: %v", err)
	}
	// Check int64 preservation in budget totals.
	if _, ok := plan["request_budget_seconds"].(int64); !ok {
		t.Fatalf("request_budget_seconds type = %T, want int64", plan["request_budget_seconds"])
	}
	hash, err := PlanHash(plan)
	if err != nil || hash != plan["plan_sha256"] {
		t.Fatalf("PlanHash mismatch: %s vs %v (err=%v)", hash, plan["plan_sha256"], err)
	}

	expPath := filepath.Join(srcDir, "experiment.json")
	writeCanonicalJSONFile(t, expPath, exp)
	planDir := filepath.Join(t.TempDir(), "frozen-plan")
	written, err := WritePlan(expPath, planDir, "")
	if err != nil {
		t.Fatalf("WritePlan: %v", err)
	}
	frozen, err := ReadFrozenPlan(filepath.Join(planDir, "plan.json"))
	if err != nil {
		t.Fatalf("ReadFrozenPlan: %v", err)
	}
	if frozen.Plan["plan_sha256"] != written["plan_sha256"] {
		t.Fatalf("frozen plan hash mismatch")
	}
	if len(frozen.Workloads) != 1 || frozen.Workloads["wl-main"].Bundle["version"] != "fixture-v1" {
		t.Fatalf("unexpected frozen workloads: %+v", frozen.Workloads)
	}

	// Tampering with plan_sha256 raises plan_content_hash_mismatch.
	tampered := deepCopyMap(written)
	tampered["plan_sha256"] = strings.Repeat("f", 64)
	tamperedPath := filepath.Join(planDir, "bad-plan.json")
	writeCanonicalJSONFile(t, tamperedPath, tampered)
	if _, err := ReadFrozenPlan(tamperedPath); !evidence.IsEvidenceCode(err, "plan_content_hash_mismatch") {
		t.Fatalf("tampered plan err = %v, want plan_content_hash_mismatch", err)
	}

	// Path escape in SourceBytes raises plan_reference_escapes_input_directory.
	if _, _, err := SourceBytes(planDir, map[string]any{"path": "../escape.json", "sha256": strings.Repeat("a", 64)}); !evidence.IsEvidenceCode(err, "plan_reference_escapes_input_directory") {
		t.Fatalf("escape SourceBytes err = %v, want plan_reference_escapes_input_directory", err)
	}
}

func TestClassifyContextSpeedProfileRealBundle(t *testing.T) {
	rawBundle, err := bundles.BundleBytes("zh-context-speed")
	if err != nil {
		t.Fatalf("BundleBytes(zh-context-speed): %v", err)
	}
	bundleDoc, err := bundles.ValidateBundleBytes(rawBundle)
	if err != nil {
		t.Fatalf("ValidateBundleBytes: %v", err)
	}
	fixture := validFixturePath(t)
	cfg, err := LoadConfig(fixture)
	if err != nil {
		t.Fatal(err)
	}
	cfg["bundle"].(map[string]any)["version"] = ContextSpeedBundleVersion
	cfg["generation"] = ContextSpeedGeneration()
	cfg["conditions"].(map[string]any)["context_size"] = int64(65536)
	cfg["conditions"].(map[string]any)["cache_policy"] = "disabled"
	cfg["engine"].(map[string]any)["startup_args"] = []any{
		"-m", "/models/m.gguf", "-c", "65536", "-np", "1", "--reasoning", "off",
		"--no-cache-prompt", "--no-cache-idle-slots", "--cache-ram", "0",
	}
	hex64 := strings.Repeat("a", 64)
	exp := map[string]any{
		"schema_version": int64(3),
		"experiment_id":  "exp-cs-1",
		"name":           "Context Speed 64k",
		"profile":        ContextSpeedProfile,
		"definition_versions": map[string]any{
			"measurement": "phase2.v1", "scoring": "phase2.v3", "comparison": "phase2.v1",
		},
		"execution": map[string]any{
			"concurrency": int64(1), "automatic_retries": int64(0), "order": "fixed",
			"seed": nil, "service_transition": "operator_verified",
		},
		"comparison": map[string]any{"mode": "model", "factor": nil},
		"budget": map[string]any{
			"max_requests": int64(5), "max_wall_seconds": int64(10000),
			"min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024),
		},
		"workloads": []any{
			map[string]any{
				"workload_id":             "wl-cs-64k",
				"purpose":                 "performance",
				"config":                  map[string]any{"path": "config.toml", "sha256": hex64},
				"bundle":                  map[string]any{"path": "bundle.json", "sha256": hex64},
				"protocol":                map[string]any{"kind": "fixed", "case_ids": []any{"context-speed-64k"}},
				"repeats":                 int64(5),
				"timeout_seconds":         int64(180),
				"overhead_budget_seconds": int64(0),
				"input_target_tokens":     nil,
				"output_budget_tokens":    int64(256),
				"output_mode":             FixedOutputMode,
			},
		},
	}
	plan, err := CompilePlan(exp)
	if err != nil {
		t.Fatalf("CompilePlan(context-speed): %v", err)
	}
	got, err := ClassifyVerifiedInputs(plan, cfg, bundleDoc)
	if err != nil || got != ContextSpeedProfile {
		t.Fatalf("ClassifyVerifiedInputs = (%q, %v), want %q", got, err, ContextSpeedProfile)
	}

	// Missing profile when using zh-context-speed bundle raises ContractError(profile_missing).
	w := exp["workloads"].([]any)[0].(map[string]any)
	var ce *evidence.ContractError
	if _, err := ClassifyWorkloadInputs(w, cfg, bundleDoc, ""); !errors.As(err, &ce) || ce.Reason != "profile_missing" {
		t.Fatalf("missing profile err = %v, want profile_missing", err)
	}

	// Unsupported startup flag fails.
	badCfg := deepCopyMap(cfg)
	badCfg["engine"].(map[string]any)["startup_args"] = append(
		append([]any(nil), cfg["engine"].(map[string]any)["startup_args"].([]any)...),
		"--unknown-flag",
	)
	if _, err := ClassifyVerifiedInputs(plan, badCfg, bundleDoc); !errors.As(err, &ce) || ce.Reason != "startup_option_unsupported" {
		t.Fatalf("unknown flag err = %v, want startup_option_unsupported", err)
	}

	// Validate canonical JSON roundtrip of plan works cleanly.
	if _, err := canonicaljson.MarshalCompact(plan); err != nil {
		t.Fatal(err)
	}
}
