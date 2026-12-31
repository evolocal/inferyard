package bundles

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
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
		"display_name":      map[string]any{"en": "Custom Pack", "zh-Hans": "自定义题集"},
		"description":       map[string]any{"en": "Local test", "zh-Hans": "本地测试"},
		"predicts_workload": map[string]any{"en": "Local custom smoke workflow", "zh-Hans": "本地自定义快筛工作负载"},
		"tags":              []string{"custom"},
	}
	customBytes, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		t.Fatalf("marshal custom: %v", err)
	}
	target := filepath.Join(tmp, "zh-core.json")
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
}

func TestBundlesRequirePredictsWorkloadAndZhCoreProxyFraming(t *testing.T) {
	listed, err := List()
	if err != nil {
		t.Fatalf("List() failed: %v", err)
	}
	items, ok := listed["items"].([]map[string]any)
	if !ok || len(items) == 0 {
		t.Fatalf("List() items empty: %#v", listed["items"])
	}
	foundCore := false
	for _, item := range items {
		name, _ := item["name"].(string)
		if !hasBilingualLocalizedText(item["predicts_workload"]) {
			t.Errorf("builtin suite %q missing bilingual predicts_workload: %#v", name, item["predicts_workload"])
		}
		if name == "zh-core" {
			foundCore = true
			desc, _ := item["description"].(map[string]any)
			zhDesc, _ := desc["zh-Hans"].(string)
			enDesc, _ := desc["en"].(string)
			if !strings.Contains(zhDesc, "中文指令可靠性") || !strings.Contains(zhDesc, "代理指标") {
				t.Errorf("zh-core zh-Hans description must frame it as proxy for Chinese instruction reliability: %q", zhDesc)
			}
			if !strings.Contains(strings.ToLower(enDesc), "instruction reliability") || !strings.Contains(strings.ToLower(enDesc), "proxy") {
				t.Errorf("zh-core en description must frame it as proxy for instruction reliability: %q", enDesc)
			}
		}
	}
	if !foundCore {
		t.Fatal("zh-core not found in bundles.List()")
	}

	tmp := t.TempDir()
	rawSmoke, err := BundleBytes("zh-smoke")
	if err != nil {
		t.Fatalf("BundleBytes(zh-smoke): %v", err)
	}
	doc, err := ValidateBundleBytes(rawSmoke)
	if err != nil {
		t.Fatalf("ValidateBundleBytes(zh-smoke): %v", err)
	}
	doc["bundle_id"] = "custom-missing-workload-v1"
	doc["metadata"] = map[string]any{
		"display_name": map[string]any{"en": "No Workload", "zh-Hans": "无工作负载"},
		"description":  map[string]any{"en": "Missing predicts_workload", "zh-Hans": "缺少工作负载说明"},
	}
	rawCustom, err := canonicaljson.MarshalCompact(doc)
	if err != nil {
		t.Fatalf("marshal custom: %v", err)
	}
	target := filepath.Join(tmp, "custom-missing-workload.json")
	if err := os.WriteFile(target, rawCustom, 0o644); err != nil {
		t.Fatalf("write custom: %v", err)
	}
	_, err = Verify(target)
	var ce *ContractError
	if !errors.As(err, &ce) || ce.Field != "bundle.metadata.predicts_workload" {
		t.Fatalf("Verify(missing predicts_workload) err = %v, want ContractError on bundle.metadata.predicts_workload", err)
	}

	modifiedBuiltin, err := ValidateBundleBytes(rawSmoke)
	if err != nil {
		t.Fatalf("ValidateBundleBytes(zh-smoke) for modified test: %v", err)
	}
	cases := modifiedBuiltin["cases"].([]any)
	modifiedBuiltin["cases"] = cases[:1]
	rawMod, err := canonicaljson.MarshalCompact(modifiedBuiltin)
	if err != nil {
		t.Fatalf("marshal modified builtin: %v", err)
	}
	modTarget := filepath.Join(tmp, "zh-smoke-subset.json")
	if err := os.WriteFile(modTarget, rawMod, 0o644); err != nil {
		t.Fatalf("write modified builtin: %v", err)
	}
	_, err = Verify(modTarget)
	if !errors.As(err, &ce) || ce.Field != "bundle.metadata.predicts_workload" {
		t.Fatalf("Verify(modified builtin id without workload) err = %v, want ContractError on bundle.metadata.predicts_workload", err)
	}
	if meta := EffectiveMetadata(modifiedBuiltin, "zh-smoke"); meta["predicts_workload"] != nil {
		t.Fatalf("modified bundle reusing builtin id must not inherit builtin predicts_workload: %#v", meta)
	}
}

func TestWorkspaceBundlesIncludesOSOpsAndExcludesSmoke(t *testing.T) {
	ws, err := WorkspaceBundles()
	if err != nil {
		t.Fatalf("WorkspaceBundles: %v", err)
	}
	wantWS := []string{"zh-core", "zh-svg-pelican", "zh-os-ops", "zh-vision"}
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
	if !IsStandardWorkspaceBundleSet([]string{"zh-core", "zh-svg-pelican"}) || !IsStandardWorkspaceBundleSet([]string{"zh-core", "zh-svg-pelican", "zh-os-ops"}) || !IsStandardWorkspaceBundleSet(wantWS) {
		t.Fatal("expected current and historical standard workspace sets to match")
	}
	if IsStandardWorkspaceBundleSet([]string{"zh-core"}) || IsStandardWorkspaceBundleSet([]string{"zh-smoke"}) {
		t.Fatal("explicit single-bundle sets must not match standard workspace sets")
	}
}
