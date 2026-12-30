package schemas

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func repoSchemasDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", "schemas"))
}

func copySchemasToTemp(t *testing.T) string {
	t.Helper()
	srcDir := repoSchemasDir(t)
	dstDir := t.TempDir()
	for _, name := range ExportedSchemas {
		rel := name + ".schema.json"
		raw, err := os.ReadFile(filepath.Join(srcDir, rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if err := os.WriteFile(filepath.Join(dstDir, rel), raw, 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return dstDir
}

func TestValidateDirAndCheckParityOnRepoSchemas(t *testing.T) {
	dir := repoSchemasDir(t)
	issues, err := CheckParity(dir)
	if err != nil || len(issues) > 0 {
		t.Fatalf("CheckParity(%q) failed: issues=%v err=%v", dir, issues, err)
	}
}

func TestValidateDirDetectsMissingExtraAndInvalidSchemas(t *testing.T) {
	tmp := copySchemasToTemp(t)
	if err := os.Remove(filepath.Join(tmp, "bundle.schema.json")); err != nil {
		t.Fatal(err)
	}
	issues, err := ValidateDir(tmp)
	if err != nil {
		t.Fatalf("ValidateDir missing file unexpected err: %v", err)
	}
	if !slices.Contains(issues, "bundle.schema.json") {
		t.Fatalf("expected bundle.schema.json in issues, got %v", issues)
	}

	tmp2 := copySchemasToTemp(t)
	if err := os.WriteFile(filepath.Join(tmp2, "unexpected.schema.json"), []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	issues, err = ValidateDir(tmp2)
	if err != nil {
		t.Fatalf("ValidateDir extra file unexpected err: %v", err)
	}
	if !slices.Contains(issues, "unexpected.schema.json") {
		t.Fatalf("expected unexpected.schema.json in issues, got %v", issues)
	}

	tmp3 := copySchemasToTemp(t)
	if err := os.WriteFile(filepath.Join(tmp3, "bundle.schema.json"), []byte(`{"type":"not-a-valid-type"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateDir(tmp3); err == nil {
		t.Fatal("expected ValidateDir to fail on invalid Draft 2020-12 schema")
	}

	tmp4 := copySchemasToTemp(t)
	draft07 := `{
  "$schema": "http://json-schema.org/draft-07/schema#",
  "$id": "urn:inferyard:test:draft07",
  "type": "object",
  "properties": {
    "tags": {"type": "array", "items": [{"type": "string"}]}
  }
}
`
	if err := os.WriteFile(filepath.Join(tmp4, "bundle.schema.json"), []byte(draft07), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ValidateDir(tmp4); err == nil {
		t.Fatal("expected ValidateDir to reject Draft-07 schema masquerading as Draft 2020-12")
	}
}

func TestValidateJSONFileEnforcesFullDraft202012Schema(t *testing.T) {
	smokeBundle := filepath.Clean(filepath.Join(repoSchemasDir(t), "..", "benchmarks", "bundles", "zh-smoke.json"))
	if err := ValidateJSONFile("bundle", smokeBundle); err != nil {
		t.Fatalf("expected built-in zh-smoke.json to pass bundle schema: %v", err)
	}
	securityPolicy := filepath.Clean(filepath.Join(repoSchemasDir(t), "..", "models", "security-policy.json"))
	if err := ValidateJSONFile("security_policy", securityPolicy); err != nil {
		t.Fatalf("expected built-in models/security-policy.json to pass security_policy schema: %v", err)
	}

	tmp := t.TempDir()
	badPath := filepath.Join(tmp, "studio_report.bad_kind.json")
	badDoc := `{"kind":"invalid-kind","schema_version":3,"runs":[]}`
	if err := os.WriteFile(badPath, []byte(badDoc), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ValidateJSONFile("studio_report", badPath); err == nil {
		t.Fatal("expected studio_report validation to reject invalid kind")
	}
	schemaFile := filepath.Join(repoSchemasDir(t), "studio_report.schema.json")
	if err := ValidateJSONFile(schemaFile, badPath); err == nil {
		t.Fatal("expected explicit schema file validation to reject invalid kind")
	}

	numSchema := filepath.Join(tmp, "number.json")
	rootSchema := filepath.Join(tmp, "root.json")
	goodLocal := filepath.Join(tmp, "good.json")
	badLocal := filepath.Join(tmp, "bad.json")
	netSchema := filepath.Join(tmp, "net.json")
	if err := os.WriteFile(numSchema, []byte(`{"type":"number"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rootSchema, []byte(`{"type":"object","properties":{"n":{"$ref":"number.json"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(goodLocal, []byte(`{"n":42}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(badLocal, []byte(`{"n":"bad"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(netSchema, []byte(`{"$ref":"https://example.com/remote.json"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ValidateJSONFile(rootSchema, goodLocal); err != nil {
		t.Fatalf("expected adjacent local $ref to validate: %v", err)
	}
	if err := ValidateJSONFile(rootSchema, badLocal); err == nil {
		t.Fatal("expected adjacent local $ref to reject invalid value")
	}
	if err := ValidateJSONFile(netSchema, goodLocal); err == nil {
		t.Fatal("expected remote http(s) $ref to remain forbidden")
	}
}

func TestDiskExtensionSchemasAllowCustomAgentIDAndCategories(t *testing.T) {
	dir := repoSchemasDir(t)
	if issues, err := ValidateDir(dir); err != nil || len(issues) > 0 {
		t.Fatalf("ValidateDir(%q) failed: issues=%v err=%v", dir, issues, err)
	}

	tmp := t.TempDir()
	writeDoc := func(name, body string) string {
		p := filepath.Join(tmp, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	matrixSchema := filepath.Join(dir, "matrix_plan.schema.json")
	goodPlan := writeDoc("good_plan.json", `{
		"schema_version": 3, "run_id": "r1", "node": "mac", "suite": "agent-interaction", "agent_id": "pi",
		"groups": [{"id": "g1", "agent_id": "custom-agent_1", "engines": [{"name": "llama", "path": "/bin/llama"}], "models": [{"name": "m", "path": "/m.gguf"}], "context_sizes": [131072]}]
	}`)
	badPlan := writeDoc("bad_plan.json", `{
		"schema_version": 3, "run_id": "r1", "node": "mac", "suite": "agent-interaction", "agent_id": "BAD AGENT",
		"groups": [{"id": "g1", "engines": [{"name": "llama", "path": "/bin/llama"}], "models": [{"name": "m", "path": "/m.gguf"}], "context_sizes": [131072]}]
	}`)
	if err := ValidateJSONFile(matrixSchema, goodPlan); err != nil {
		t.Fatalf("matrix_plan must accept pattern agent_id: %v", err)
	}
	if err := ValidateJSONFile(matrixSchema, badPlan); err == nil {
		t.Fatal("matrix_plan must reject invalid agent_id")
	}

	studioSchema := filepath.Join(dir, "studio_report.schema.json")
	makeStudio := func(catID string) string {
		return `{
			"schema_version": 3, "kind": "studio-report.v1",
			"runs": [{
				"source": {"run_id": "r1", "path": "/tmp/r1"},
				"model": "m", "threads": null, "diagnostic": false,
				"facets": {"bundle_label": "custom · 1.0.0"},
				"profile": {"title": "m", "engine": {"binary_path": null, "adapter": "local_openai_v1", "backend": "metal"}, "machine": {"cpu": "Apple M5", "logical_cpus": 14, "memory_total_bytes": 68719476736}},
				"summary": {"completion_rate": {"numerator": 1, "denominator": 1, "excluded": 0}, "stop_reason": "completed"},
				"dashboard": {
					"quality": {"numerator": 1, "denominator": 1, "excluded": 0, "complete": true, "reason": null},
					"categories": [
						{"id": "instruction", "label": "Instruction", "rate": {"numerator": 1, "denominator": 1, "excluded": 0}},
						{"id": "` + catID + `", "label": "Custom", "rate": {"numerator": 1, "denominator": 1, "excluded": 0}}
					],
					"latency": {"sample_count": 1, "excluded": 0, "min": 1, "p50": 1, "p95": 1, "max": 1},
					"sampled_peak_rss_bytes": null, "sampled_peak_rss_reason": null,
					"sampled_minimum_available_bytes": null, "minimum_available_reason": null
				},
				"requests": []
			}]
		}`
	}
	if err := ValidateJSONFile(studioSchema, writeDoc("good_studio.json", makeStudio("custom_eval_1"))); err != nil {
		t.Fatalf("studio_report must accept custom category id: %v", err)
	}
	if err := ValidateJSONFile(studioSchema, writeDoc("bad_studio.json", makeStudio("Bad-Category"))); err == nil {
		t.Fatal("studio_report must reject invalid category id")
	}

	evSchema := filepath.Join(dir, "model_evidence.schema.json")
	goodEv := writeDoc("good_ev.json", `{
		"schema_version": 1, "definition": "model-evidence.v1", "artifact_id": "demo-art",
		"entries": [{
			"engine": "polystrata", "backends": ["vulkan", "sycl"], "suite": "agent-interaction",
			"bundle_version": "1.0.0", "scorer_version": "phase2.v3",
			"passed": 5, "total": 5, "pass_rate": 1.0, "speed_tps": 42.0, "speed_metric": "decode_tps",
			"peak_mem_bytes": 1024, "hardware_label": "Intel Arc B580",
			"agent_id": "pi",
			"hardware_spec": {"vendor": "intel", "accelerator": "gpu", "ram_gb": 32, "vram_gb": 12}
		}]
	}`)
	if err := ValidateJSONFile(evSchema, goodEv); err != nil {
		t.Fatalf("model_evidence schema rejected valid extended entry: %v", err)
	}
}
