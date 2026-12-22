package enginecatalog

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"inferyard/internal/contracts/schemas"
	"inferyard/internal/embedded"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func TestEmbeddedVerifiedCatalogMatchesDiskAndSchema(t *testing.T) {
	diskPath := filepath.Join(repoRoot(t), "engines", "verified.json")
	diskBytes, err := os.ReadFile(diskPath)
	if err != nil {
		t.Fatalf("read %s: %v", diskPath, err)
	}
	if !bytes.Equal(diskBytes, embedded.VerifiedEnginesJSON()) {
		t.Fatal("embedded engines/verified.json differs from disk copy")
	}
	if err := schemas.ValidateJSONFile("engine_verified", diskPath); err != nil {
		t.Fatalf("schema validation failed: %v", err)
	}

	cat := Embedded()
	if cat.SchemaVersion != 1 {
		t.Fatalf("expected schema_version 1, got %d", cat.SchemaVersion)
	}
	for _, famID := range []string{"llama-cpp", "mlx-lm", "omlx", "vllm", "strata", "polystrata", "ninfer"} {
		fam, ok := cat.Family(famID)
		if !ok || len(fam.Releases) == 0 {
			t.Fatalf("expected family %q with releases, got ok=%v", famID, ok)
		}
	}
	tier2 := cat.Tier2Artifacts()
	if len(tier2) != 29 {
		t.Fatalf("expected 29 tier2 mirror artifacts, got %d", len(tier2))
	}
}

func TestParseRejectsInvalidSchemaAndBrokenRuntimeRef(t *testing.T) {
	if _, err := Parse([]byte(`{"schema_version": 2}`)); err == nil {
		t.Fatal("expected invalid schema_version to fail")
	}
	badRef := bytes.Replace(
		embedded.VerifiedEnginesJSON(),
		[]byte(`"linux-cuda-12.8-cudart"`),
		[]byte(`"missing-runtime-ref"`),
		1,
	)
	if _, err := Parse(badRef); err == nil {
		t.Fatal("expected unknown runtime_ref to fail")
	}
}

func TestActiveLiveCatalogOverrideAndReset(t *testing.T) {
	defer SetLive(nil)
	if Active() != Embedded() {
		t.Fatal("expected Active() to default to Embedded()")
	}
	parsed, err := Parse(embedded.VerifiedEnginesJSON())
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	SetLive(parsed)
	if Active() != parsed {
		t.Fatal("expected Active() to return live catalog")
	}
	SetLive(nil)
	if Active() != Embedded() {
		t.Fatal("expected Active() to reset to Embedded()")
	}
}
