package progress

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyTwoBundleWorkspaceWithoutDefaultBundlesKeepsCoreOnlyScope(t *testing.T) {
	ws := filepath.Join(t.TempDir(), "legacy-ws")
	initTestWorkspace(t, ws)

	// Simulate a v0.0.43-era workspace: only zh-core + zh-svg-pelican, no default_bundles field.
	_ = os.Remove(filepath.Join(ws, "bundles", "zh-os-ops.json"))
	prepPath := filepath.Join(ws, "preparation.json")
	raw, err := os.ReadFile(prepPath)
	if err != nil {
		t.Fatal(err)
	}
	var prep map[string]any
	if err := json.Unmarshal(raw, &prep); err != nil {
		t.Fatal(err)
	}
	var kept []any
	for _, it := range prep["bundles"].([]any) {
		m := it.(map[string]any)
		if m["bundle"] == "zh-os-ops" {
			continue
		}
		delete(m, "bundle_source")
		kept = append(kept, m)
	}
	prep["bundles"] = kept
	delete(prep, "default_bundles")
	out, err := json.MarshalIndent(prep, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(prepPath, out, 0o600); err != nil {
		t.Fatal(err)
	}

	initialized, err := readPreparation(prepPath, "community_init.v1")
	if err != nil {
		t.Fatal(err)
	}
	names, err := initializedBundleNames(initialized)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := scopeBundleNames(initialized, names)
	if err != nil {
		t.Fatal(err)
	}
	if len(scope) != 1 || !scope["zh-core"] || scope["zh-svg-pelican"] {
		t.Fatalf("legacy [zh-core, zh-svg-pelican] scope = %v, want only zh-core", scope)
	}

	// Unsynced InspectWorkspace must keep zh-svg-pelican optional (not promoted into required scope).
	doc := inspectWorkspaceOK(t, "legacy-two-bundle", InspectOptions{Workspace: ws})
	if doc["default_scope_complete"] != false || doc["next_action"] != "device_check" {
		t.Fatalf("unexpected initial legacy progress: next_action=%v complete=%v", doc["next_action"], doc["default_scope_complete"])
	}
	gotBundles := doc["bundles"].([]map[string]any)
	if len(gotBundles) != 2 {
		t.Fatalf("expected 2 unsynced legacy bundles, got %d", len(gotBundles))
	}
}
