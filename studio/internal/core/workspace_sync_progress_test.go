package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
)

func stripBundleEntryForTest(t *testing.T, ws, name string) {
	t.Helper()
	_ = os.Remove(filepath.Join(ws, "bundles", name+".json"))
	prepPath := filepath.Join(ws, "preparation.json")
	raw, err := os.ReadFile(prepPath)
	must(t, err)
	var prep map[string]any
	must(t, json.Unmarshal(raw, &prep))
	var kept []any
	for _, it := range prep["bundles"].([]any) {
		if m, ok := it.(map[string]any); ok && m["bundle"] == name {
			continue
		}
		kept = append(kept, it)
	}
	prep["bundles"] = kept
	out, err := json.MarshalIndent(prep, "", "  ")
	must(t, err)
	mustWriteFile(t, prepPath, out, 0o600)
}

func TestProgressAndCandidatePrepAutoSyncMissingOSOpsBundle(t *testing.T) {
	if _, err := provisioning.RequirePlatform(
		provisioning.PlatformPair{System: "Linux", Arch: "x64"},
		provisioning.PlatformPair{System: "Windows", Arch: "x64"},
		provisioning.PlatformPair{System: "Darwin", Arch: "arm64"},
	); err != nil {
		t.Skipf("workspace init unsupported on host: %v", err)
	}

	ws, err := canonical(filepath.Join(t.TempDir(), "ws"))
	must(t, err)
	_, err = provisioning.InitWorkspace(context.Background(), provisioning.InitWorkspaceOptions{OutDir: ws})
	must(t, err)
	stripBundleEntryForTest(t, ws, inferyard.DefaultBundleOSOps)

	s := newNoCLICandidateService(t, ws)
	resp, apiErr := s.ProgressCached(context.Background())
	mustAPI(t, apiErr)
	if resp.Progress == nil {
		t.Fatal("expected non-nil workspace progress")
	}
	var names []string
	var osOpsDesc string
	for _, b := range resp.Progress.Bundles {
		names = append(names, b.Bundle)
		if b.Bundle == inferyard.DefaultBundleOSOps {
			osOpsDesc = inferyard.ResolveLocalizedText(b.Description, "en")
		}
	}
	if !slices.Equal(names, []string{inferyard.DefaultBundleCore, inferyard.DefaultBundlePelican, inferyard.DefaultBundleOSOps}) {
		t.Fatalf("ProgressCached bundles = %v, want core/pelican/os-ops", names)
	}
	if osOpsDesc == "" {
		t.Fatal("expected zh-os-ops description from catalog metadata")
	}

	// Second call hits cache cleanly.
	s.caches.mu.Lock()
	cached := s.caches.progress != nil
	s.caches.mu.Unlock()
	if !cached {
		t.Fatal("expected ProgressCached to cache synced workspace immediately")
	}

	// Candidate preparation also auto-syncs an older workspace before Progress runs.
	ws2, err := canonical(filepath.Join(t.TempDir(), "ws2"))
	must(t, err)
	_, err = provisioning.InitWorkspace(context.Background(), provisioning.InitWorkspaceOptions{OutDir: ws2})
	must(t, err)
	stripBundleEntryForTest(t, ws2, inferyard.DefaultBundleOSOps)

	targets, prepErr := resolvePreparedBundleTargets(context.Background(), ws2, []string{inferyard.DefaultBundleOSOps})
	mustAPI(t, prepErr)
	if len(targets) != 1 || targets[0].bundle != inferyard.DefaultBundleOSOps {
		t.Fatalf("unexpected prepared targets: %+v", targets)
	}
	if _, statErr := os.Stat(targets[0].bundlePath); statErr != nil {
		t.Fatalf("expected synced zh-os-ops bundle file on disk: %v", statErr)
	}

	// Explicit single-bundle zh-core workspace must stay untouched through ProgressCached.
	coreWS, err := canonical(filepath.Join(t.TempDir(), "core-only-ws"))
	must(t, err)
	_, err = provisioning.InitWorkspace(context.Background(), provisioning.InitWorkspaceOptions{
		OutDir: coreWS, Bundles: []string{inferyard.DefaultBundleCore},
	})
	must(t, err)
	prepBefore, err := os.ReadFile(filepath.Join(coreWS, "preparation.json"))
	must(t, err)

	sCore := newNoCLICandidateService(t, coreWS)
	coreResp, coreErr := sCore.ProgressCached(context.Background())
	mustAPI(t, coreErr)
	if coreResp.Progress == nil || len(coreResp.Progress.Bundles) != 1 || coreResp.Progress.Bundles[0].Bundle != inferyard.DefaultBundleCore {
		t.Fatalf("explicit zh-core workspace was expanded: %+v", coreResp.Progress)
	}
	prepAfter, err := os.ReadFile(filepath.Join(coreWS, "preparation.json"))
	must(t, err)
	if string(prepAfter) != string(prepBefore) {
		t.Fatal("explicit zh-core preparation.json was mutated by ProgressCached")
	}
	entries, err := os.ReadDir(filepath.Join(coreWS, "bundles"))
	must(t, err)
	if len(entries) != 1 || entries[0].Name() != "zh-core.json" {
		t.Fatalf("explicit zh-core bundles dir mutated: %d entries", len(entries))
	}
}
