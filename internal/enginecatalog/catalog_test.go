package enginecatalog

import (
	"bytes"
	"encoding/json"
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
	for _, famID := range []string{"llama-cpp", "mlx-lm", "omlx", "vllm", "strata", "polystrata", "ninfer", "splash"} {
		fam, ok := cat.Family(famID)
		if !ok || len(fam.Releases) == 0 {
			t.Fatalf("expected family %q with releases, got ok=%v", famID, ok)
		}
	}
	splashFam, splashRel, ok := cat.Track("splash")
	if !ok || splashFam.ID != "splash" || splashRel.Version != "1.9.1" || len(splashRel.Builds) != 1 {
		t.Fatalf("expected splash track 1.9.1 with 1 build, got ok=%v fam=%+v rel=%+v", ok, splashFam, splashRel)
	}
	splashBuild := splashRel.Builds[0]
	if splashBuild.ID != "engine-splash-macos-arm64" || splashBuild.Platform != "darwin/arm64" || len(splashBuild.Artifacts) != 1 {
		t.Fatalf("unexpected splash build: %+v", splashBuild)
	}
	splashAsset := splashBuild.Artifacts[0]
	if splashAsset.SHA256 != "67166819ab453bf2ffa222d77ff50bfbe1e08e7b7c54a100a3606fe1c158df94" ||
		splashAsset.Bytes != 126209372 || !splashAsset.Tier2Mirror {
		t.Fatalf("unexpected splash darwin/arm64 artifact: %+v", splashAsset)
	}
	tier2 := cat.Tier2Artifacts()
	if len(tier2) < 20 {
		t.Fatalf("expected >=20 tier2 mirror artifacts, got %d", len(tier2))
	}
	for _, a := range tier2 {
		if a.SHA256 == "" || a.URL == "" || a.Bytes <= 0 {
			t.Fatalf("incomplete tier2 mirror artifact %q: %+v", a.ID, a)
		}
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

func TestParseRejectsMissingRequiredTrackAndFilterCompatibleFallsBack(t *testing.T) {
	var missingDoc map[string]any
	if err := json.Unmarshal(embedded.VerifiedEnginesJSON(), &missingDoc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	delete(missingDoc["engines"].(map[string]any), "polystrata")
	missingRaw, err := json.Marshal(missingDoc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := Parse(missingRaw); err == nil {
		t.Fatal("expected Parse to reject catalog missing required track polystrata")
	}

	var incompatDoc map[string]any
	if err := json.Unmarshal(embedded.VerifiedEnginesJSON(), &incompatDoc); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	llamaFam := incompatDoc["engines"].(map[string]any)["llama-cpp"].(map[string]any)
	upstreamRel := llamaFam["releases"].([]any)[0].(map[string]any)
	upstreamRel["version"] = "b99999"
	upstreamRel["min_inferyard_version"] = "9.9.9"
	incompatRaw, err := json.Marshal(incompatDoc)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	parsed, err := Parse(incompatRaw)
	if err != nil {
		t.Fatalf("Parse valid incompat catalog: %v", err)
	}
	filtered, err := parsed.FilterCompatible(Embedded(), func(minVer string) bool { return minVer != "9.9.9" })
	if err != nil {
		t.Fatalf("FilterCompatible: %v", err)
	}
	_, gotRel, ok := filtered.Track("llama-cpp-upstream")
	if !ok {
		t.Fatal("expected llama-cpp-upstream track after FilterCompatible")
	}
	_, wantRel, _ := Embedded().Track("llama-cpp-upstream")
	if gotRel.Version != wantRel.Version {
		t.Fatalf("expected incompatible release to fall back to %q, got %q", wantRel.Version, gotRel.Version)
	}

	// Shared runtime cohort atomicity: if a differing CUDA runtime is referenced by an incompatible
	// track (llama-cpp-prism), sibling tracks sharing that runtime (llama-cpp-upstream) fall back too,
	// while unrelated compatible tracks (omlx) keep their upgraded release.
	var cohortDoc map[string]any
	if err := json.Unmarshal(embedded.VerifiedEnginesJSON(), &cohortDoc); err != nil {
		t.Fatalf("unmarshal cohort: %v", err)
	}
	cudart := cohortDoc["shared_runtimes"].(map[string]any)["linux-cuda-12.8-cudart"].(map[string]any)
	cudart["sha256"] = "7777777777777777777777777777777777777777777777777777777777777777"
	llamaRels := cohortDoc["engines"].(map[string]any)["llama-cpp"].(map[string]any)["releases"].([]any)
	llamaRels[0].(map[string]any)["version"] = "b13900"
	llamaRels[1].(map[string]any)["min_inferyard_version"] = "9.9.9"
	omlxRel := cohortDoc["engines"].(map[string]any)["omlx"].(map[string]any)["releases"].([]any)[0].(map[string]any)
	omlxRel["version"] = "0.9.9"
	cohortRaw, err := json.Marshal(cohortDoc)
	if err != nil {
		t.Fatalf("marshal cohort: %v", err)
	}
	cohortParsed, err := Parse(cohortRaw)
	if err != nil {
		t.Fatalf("Parse cohort: %v", err)
	}
	cohortFiltered, err := cohortParsed.FilterCompatible(Embedded(), func(minVer string) bool { return minVer != "9.9.9" })
	if err != nil {
		t.Fatalf("FilterCompatible cohort: %v", err)
	}
	if _, upGot, _ := cohortFiltered.Track("llama-cpp-upstream"); upGot.Version != wantRel.Version {
		t.Fatalf("expected llama-cpp-upstream held back with shared CUDA runtime, got %q", upGot.Version)
	}
	if cohortFiltered.SharedRuntimes["linux-cuda-12.8-cudart"].SHA256 != Embedded().SharedRuntimes["linux-cuda-12.8-cudart"].SHA256 {
		t.Fatal("expected shared CUDA runtime reverted to fallback when prism was incompatible")
	}
	if _, omlxGot, _ := cohortFiltered.Track("omlx"); omlxGot.Version != "0.9.9" {
		t.Fatalf("expected unrelated compatible omlx upgraded to 0.9.9, got %q", omlxGot.Version)
	}
}
