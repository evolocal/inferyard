package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"inferyard/internal/bundles"
	"inferyard/internal/evidence"
)

func TestCompilePlanWriteAndReadFrozenPlan(t *testing.T) {
	srcDir := t.TempDir()
	_, bndRaw := writeTestBundle(t, srcDir)
	fixtureTOML, err := os.ReadFile(validFixturePath(t))
	if err != nil {
		t.Fatal(err)
	}
	cfgText := strings.Replace(string(fixtureTOML), `path = "../contracts/bundle.valid.json"`, `path = "bundle.json"`, 1)
	_ = os.WriteFile(filepath.Join(srcDir, "config.toml"), []byte(cfgText), 0o644)
	bdoc, err := bundles.ValidateBundleBytes(bndRaw)
	if err != nil {
		t.Fatal(err)
	}
	var caseIDs []string
	for _, rc := range bdoc["cases"].([]any) {
		caseIDs = append(caseIDs, rc.(map[string]any)["case_id"].(string))
	}
	exp := map[string]any{
		"schema_version": int64(3), "experiment_id": "exp-fixture-1", "name": "Fixture Experiment",
		"definition_versions": DefaultDefinitionVersions(),
		"execution":           map[string]any{"concurrency": int64(1), "automatic_retries": int64(0), "order": "seeded", "seed": int64(42), "service_transition": "operator_verified"},
		"comparison":          map[string]any{"mode": "model", "factor": nil},
		"budget":              map[string]any{"max_requests": int64(100), "max_wall_seconds": int64(50000), "min_disk_bytes": int64(1024), "min_available_memory_bytes": int64(1024)},
		"workloads": []any{map[string]any{
			"workload_id": "wl-main", "purpose": "quality",
			"config":                  map[string]any{"path": "config.toml", "sha256": evidence.SHA256Bytes([]byte(cfgText))},
			"bundle":                  map[string]any{"path": "bundle.json", "sha256": evidence.SHA256Bytes(bndRaw)},
			"protocol":                map[string]any{"kind": "fixed", "case_ids": stringSliceToAny(caseIDs)},
			"repeats":                 int64(2), "timeout_seconds": int64(180), "overhead_budget_seconds": int64(10),
			"input_target_tokens": nil, "output_budget_tokens": int64(512),
		}},
	}
	plan, err := CompilePlan(exp)
	if err != nil {
		t.Fatalf("CompilePlan: %v", err)
	}
	if _, ok := plan["request_budget_seconds"].(int64); !ok {
		t.Fatalf("request_budget_seconds type = %T, want int64", plan["request_budget_seconds"])
	}
	if hash, err := PlanHash(plan); err != nil || hash != plan["plan_sha256"] {
		t.Fatalf("PlanHash mismatch: %s vs %v (%v)", hash, plan["plan_sha256"], err)
	}
	expPath := filepath.Join(srcDir, "experiment.json")
	writeCanonicalJSONFile(t, expPath, exp)
	planDir := filepath.Join(t.TempDir(), "frozen-plan")
	written, err := WritePlan(expPath, planDir, "")
	if err != nil {
		t.Fatalf("WritePlan: %v", err)
	}
	frozen, err := ReadFrozenPlan(filepath.Join(planDir, "plan.json"))
	if err != nil || frozen.Plan["plan_sha256"] != written["plan_sha256"] || len(frozen.Workloads) != 1 {
		t.Fatalf("ReadFrozenPlan failed: err=%v", err)
	}
	// Hash verification and version-conflict check precede UnsupportedFormatError.
	tmp := t.TempDir()
	for _, tc := range []struct {
		name, wantCode string
		planVer, expVer int64
		corruptHash    bool
		wantUnsupported bool
	}{
		{"bad hash beats old version", "plan_content_hash_mismatch", 2, 2, true, false},
		{"version conflict beats old version", "plan_version_conflict", 2, 4, false, false},
		{"valid hash triggers unsupported", "", 2, 2, false, true},
	} {
		doc := map[string]any{"schema_version": tc.planVer, "experiment": map[string]any{"schema_version": tc.expVer, "experiment_id": "e1"}}
		h, _ := PlanHash(doc)
		if tc.corruptHash {
			h = strings.Repeat("f", 64)
		}
		doc["plan_sha256"] = h
		p, _ := writeCanonicalJSONFile(t, filepath.Join(tmp, tc.name+".json"), doc)
		_, rErr := ReadFrozenPlan(p)
		if tc.wantUnsupported {
			var ufe *evidence.UnsupportedFormatError
			if !errors.As(rErr, &ufe) {
				t.Fatalf("%s: got %v, want UnsupportedFormatError", tc.name, rErr)
			}
		} else if !evidence.IsEvidenceCode(rErr, tc.wantCode) {
			t.Fatalf("%s: got %v, want %s", tc.name, rErr, tc.wantCode)
		}
	}
	if _, _, err := SourceBytes(planDir, map[string]any{"path": "../escape.json", "sha256": strings.Repeat("a", 64)}); !evidence.IsEvidenceCode(err, "plan_reference_escapes_input_directory") {
		t.Fatalf("escape SourceBytes err = %v", err)
	}
}
