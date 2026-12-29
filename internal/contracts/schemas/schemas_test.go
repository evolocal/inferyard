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
