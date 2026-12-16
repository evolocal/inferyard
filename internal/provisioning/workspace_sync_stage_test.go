package provisioning

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/bundles"
)

func stripBundleFromWorkspace(t *testing.T, ws, name string, dropLegacyFields bool) {
	t.Helper()
	_ = os.Remove(filepath.Join(ws, "bundles", name+".json"))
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
		if m["bundle"] == name {
			continue
		}
		if dropLegacyFields {
			delete(m, "bundle_source")
		}
		kept = append(kept, m)
	}
	prep["bundles"] = kept
	if dropLegacyFields {
		delete(prep, "default_bundles")
	}
	out, err := marshalIndentedJSON(prep)
	if err != nil || os.WriteFile(prepPath, out, 0o600) != nil {
		t.Fatalf("rewrite prep: %v", err)
	}
}

func readPrepBundleNames(t *testing.T, ws string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(ws, "preparation.json"))
	if err != nil {
		t.Fatal(err)
	}
	var prep struct {
		Bundles []struct {
			Bundle string `json:"bundle"`
		} `json:"bundles"`
	}
	if err := json.Unmarshal(raw, &prep); err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(prep.Bundles))
	for i, b := range prep.Bundles {
		names[i] = b.Bundle
	}
	return names
}

func TestSyncWorkspaceBundlesStagesMissingWorkspaceBundles(t *testing.T) {
	withPlatformHook(t, PlatformPair{System: "Darwin", Arch: "arm64"})
	tmp := t.TempDir()
	wantOSOps, err := bundles.BundleBytes("zh-os-ops")
	if err != nil {
		t.Fatal(err)
	}

	// Standard workspace initialized before zh-os-ops existed.
	ws := filepath.Join(tmp, "existing-ws")
	if _, err := InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: ws}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(readPrepBundleNames(t, ws), []string{"zh-core", "zh-svg-pelican", "zh-os-ops"}) {
		t.Fatalf("fresh init bundles = %v", readPrepBundleNames(t, ws))
	}
	stripBundleFromWorkspace(t, ws, "zh-os-ops", false)

	// Single-bundle path sync must not add missing workspace bundles.
	if SyncWorkspaceBundlePath(filepath.Join(ws, "bundles", "zh-core.json")) {
		t.Fatal("single-bundle sync unexpectedly modified workspace")
	}
	if slices.Contains(readPrepBundleNames(t, ws), "zh-os-ops") {
		t.Fatal("single-bundle sync must not stage zh-os-ops")
	}

	// Full sync stages zh-os-ops and is idempotent.
	if !SyncWorkspaceBundles(ws) {
		t.Fatal("expected SyncWorkspaceBundles to stage zh-os-ops")
	}
	if !slices.Equal(readPrepBundleNames(t, ws), []string{"zh-core", "zh-svg-pelican", "zh-os-ops"}) {
		t.Fatalf("after sync bundles = %v", readPrepBundleNames(t, ws))
	}
	if got, _ := os.ReadFile(filepath.Join(ws, "bundles", "zh-os-ops.json")); !bytes.Equal(got, wantOSOps) {
		t.Fatal("staged zh-os-ops.json bytes mismatch")
	}
	if SyncWorkspaceBundles(ws) {
		t.Fatal("second SyncWorkspaceBundles should be a no-op")
	}

	// Legacy workspace without bundle_source or default_bundles also upgrades cleanly.
	legacyWS := filepath.Join(tmp, "legacy-ws")
	if _, err := InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: legacyWS}); err != nil {
		t.Fatal(err)
	}
	stripBundleFromWorkspace(t, legacyWS, "zh-os-ops", true)
	if !SyncWorkspaceBundles(legacyWS) {
		t.Fatal("expected legacy workspace to stage zh-os-ops")
	}
	if !slices.Contains(readPrepBundleNames(t, legacyWS), "zh-os-ops") {
		t.Fatalf("legacy workspace missing zh-os-ops: %v", readPrepBundleNames(t, legacyWS))
	}

	// User-placed custom file at bundles/zh-os-ops.json must not be overwritten.
	manualWS := filepath.Join(tmp, "manual-ws")
	if _, err := InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: manualWS}); err != nil {
		t.Fatal(err)
	}
	stripBundleFromWorkspace(t, manualWS, "zh-os-ops", false)
	manualRaw := []byte("{\"custom\":true}\n")
	if err := os.WriteFile(filepath.Join(manualWS, "bundles", "zh-os-ops.json"), manualRaw, 0o600); err != nil {
		t.Fatal(err)
	}
	if SyncWorkspaceBundles(manualWS) {
		t.Fatal("workspace with custom zh-os-ops.json must not be overwritten")
	}
	if got, _ := os.ReadFile(filepath.Join(manualWS, "bundles", "zh-os-ops.json")); !bytes.Equal(got, manualRaw) {
		t.Fatal("custom zh-os-ops.json was overwritten")
	}

	// Explicit smoke-only and single zh-core workspaces stay scoped to their own bundles.
	smokeWS := filepath.Join(tmp, "smoke-ws")
	if _, err := InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: smokeWS, Bundles: []string{"zh-smoke"}}); err != nil {
		t.Fatal(err)
	}
	if SyncWorkspaceBundles(smokeWS) || slices.Contains(readPrepBundleNames(t, smokeWS), "zh-os-ops") {
		t.Fatalf("explicit smoke workspace should not gain zh-os-ops: %v", readPrepBundleNames(t, smokeWS))
	}

	coreOnlyWS := filepath.Join(tmp, "core-only-ws")
	if _, err := InitWorkspace(t.Context(), InitWorkspaceOptions{OutDir: coreOnlyWS, Bundles: []string{"zh-core"}}); err != nil {
		t.Fatal(err)
	}
	if SyncWorkspaceBundles(coreOnlyWS) || !slices.Equal(readPrepBundleNames(t, coreOnlyWS), []string{"zh-core"}) {
		t.Fatalf("explicit zh-core workspace was expanded: %v", readPrepBundleNames(t, coreOnlyWS))
	}
}
