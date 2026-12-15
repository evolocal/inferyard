package bundles

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"inferyard/internal/contracts/canonicaljson"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve caller path")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
}

func TestBundlesVerifyBuiltinAndPaths(t *testing.T) {
	gotAll, err := Verify("")
	if err != nil {
		t.Fatalf("Verify(\"\") failed: %v", err)
	}
	if gotAll["verified"] != true || len(gotAll["items"].([]map[string]any)) != 5 {
		t.Fatalf("Verify(\"\") = %#v, want verified=true and 5 items", gotAll)
	}

	singlePath := filepath.Join(repoRoot(t), "benchmarks", "bundles", "zh-smoke.json")
	gotSingle, err := Verify(singlePath)
	if err != nil {
		t.Fatalf("Verify(%s) failed: %v", singlePath, err)
	}
	if gotSingle["verified"] != true || len(gotSingle["items"].([]map[string]any)) != 1 {
		t.Fatalf("Verify(single) = %#v, want verified=true and 1 item", gotSingle)
	}

	dirPath := filepath.Join(repoRoot(t), "benchmarks", "bundles")
	gotDir, err := Verify(dirPath)
	if err != nil {
		t.Fatalf("Verify(%s) failed: %v", dirPath, err)
	}
	if gotDir["verified"] != true || len(gotDir["items"].([]map[string]any)) != 5 {
		t.Fatalf("Verify(dir) = %#v, want verified=true and 5 items", gotDir)
	}
}

func TestBundlesVerifyCustomLocalFileDoesNotInheritBuiltinHints(t *testing.T) {
	tmp := t.TempDir()
	// Custom bundle named zh-context-speed.json with custom bundle_id must NOT inherit context-speed hints.
	rawSmoke, err := BundleBytes("zh-smoke")
	if err != nil {
		t.Fatalf("BundleBytes(zh-smoke): %v", err)
	}
	doc, err := ValidateBundleBytes(rawSmoke)
	if err != nil {
		t.Fatalf("ValidateBundleBytes(zh-smoke): %v", err)
	}
	doc["bundle_id"] = "my-custom-bundle"
	doc["metadata"] = map[string]any{
		"display_name": map[string]any{"en": "Custom Pack", "zh-Hans": "自定义题集"},
		"description":  map[string]any{"en": "Local test", "zh-Hans": "本地测试"},
		"tags":         []string{"custom"},
	}
	customBytes, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		t.Fatalf("marshal custom: %v", err)
	}
	target := filepath.Join(tmp, "zh-context-speed.json")
	if err := os.WriteFile(target, customBytes, 0o644); err != nil {
		t.Fatalf("write custom: %v", err)
	}

	got, err := Verify(target)
	if err != nil {
		t.Fatalf("Verify(custom) failed: %v", err)
	}
	if got["verified"] != true || len(got["items"].([]map[string]any)) != 1 {
		t.Fatalf("Verify(custom) = %#v, want verified=true and 1 item", got)
	}
	if IsContextSpeedBundle(doc, "") {
		t.Fatalf("custom bundle must not be classified as context-speed")
	}
}

func TestWorkspaceBundlesIncludesOSOpsAndExcludesSmokeAndContextSpeed(t *testing.T) {
	ws, err := WorkspaceBundles()
	if err != nil {
		t.Fatalf("WorkspaceBundles: %v", err)
	}
	wantWS := []string{"zh-core", "zh-svg-pelican", "zh-os-ops"}
	if !slices.Equal(ws, wantWS) {
		t.Fatalf("WorkspaceBundles() = %v, want %v", ws, wantWS)
	}
	defs, err := DefaultBundles()
	if err != nil {
		t.Fatalf("DefaultBundles: %v", err)
	}
	wantDef := []string{"zh-core"}
	if !slices.Equal(defs, wantDef) {
		t.Fatalf("DefaultBundles() = %v, want %v", defs, wantDef)
	}
	if !IsStandardWorkspaceBundleSet([]string{"zh-core", "zh-svg-pelican"}) || !IsStandardWorkspaceBundleSet(wantWS) {
		t.Fatal("expected current and historical standard workspace sets to match")
	}
	if IsStandardWorkspaceBundleSet([]string{"zh-core"}) || IsStandardWorkspaceBundleSet([]string{"zh-smoke"}) {
		t.Fatal("explicit single-bundle sets must not match standard workspace sets")
	}
}
