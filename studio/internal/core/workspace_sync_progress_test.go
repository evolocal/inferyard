package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	iyprogress "inferyard/internal/progress"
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

func TestProgressCachedIgnoresWorkspaceRootDBFilesAndDetectsRootChanges(t *testing.T) {
	ws, err := canonical(filepath.Join(t.TempDir(), "ws"))
	must(t, err)
	_, err = provisioning.InitWorkspace(context.Background(), provisioning.InitWorkspaceOptions{
		OutDir:  ws,
		Bundles: []string{inferyard.DefaultBundleCore},
	})
	must(t, err)

	s := newNoCLICandidateService(t, ws)
	s.postSetupWG.Wait()
	s.closeWorkspaceDB()
	dbMatches, gErr := filepath.Glob(filepath.Join(ws, "workspace.db*"))
	must(t, gErr)
	for _, p := range dbMatches {
		if rmErr := os.Remove(p); rmErr != nil && !os.IsNotExist(rmErr) {
			must(t, rmErr)
		}
	}
	s.caches.clearAll()

	past := time.Now().Add(-10 * time.Second)
	must(t, os.Chtimes(ws, past, past))

	orig := inspectWorkspace
	t.Cleanup(func() { inspectWorkspace = orig })
	calls := 0
	inspectWorkspace = func(ctx context.Context, opts iyprogress.InspectOptions) (iyprogress.WorkspaceProgress, error) {
		calls++
		return orig(ctx, opts)
	}

	_, apiErr := s.ProgressCached(context.Background())
	mustAPI(t, apiErr)
	if calls != 1 {
		t.Fatalf("inspectWorkspace calls = %d, want 1", calls)
	}
	s.caches.mu.Lock()
	cached := s.caches.progress != nil
	s.caches.mu.Unlock()
	if !cached {
		t.Fatal("expected ProgressCached to cache synced workspace when workspace.db is created mid-inspection")
	}

	// Subsequent SQLite sidecar creation/removal in ws root must not thrash the cache.
	mustWriteFile(t, filepath.Join(ws, "workspace.db-journal"), []byte("journal"), 0o600)
	_, apiErr = s.ProgressCached(context.Background())
	mustAPI(t, apiErr)
	if calls != 1 {
		t.Fatalf("expected cache hit after ws root sidecar file change, got calls=%d", calls)
	}

	// Mutating a tracked progress artifact (preparation.json) must still invalidate cache.
	prepPath := filepath.Join(ws, "preparation.json")
	future := time.Now().Add(10 * time.Second)
	must(t, os.Chtimes(prepPath, future, future))
	_, apiErr = s.ProgressCached(context.Background())
	mustAPI(t, apiErr)
	if calls != 2 {
		t.Fatalf("expected cache invalidation after preparation.json mtime change, got calls=%d", calls)
	}

	// Root disappearance and symlink retargeting on the same path must still change signature.
	ephemeralWS := filepath.Join(t.TempDir(), "ephemeral-ws")
	must(t, os.MkdirAll(ephemeralWS, 0o755))
	uEphemeral := UserSettings{WorkspaceRoot: ptr(ephemeralWS)}
	sigPresent, okPresent := s.workspaceProgressSignature(uEphemeral)
	if !okPresent {
		t.Fatal("expected valid signature for existing workspace")
	}
	must(t, os.Remove(ephemeralWS))
	sigMissing, okMissing := s.workspaceProgressSignature(uEphemeral)
	if !okMissing || sigMissing == sigPresent {
		t.Fatalf("expected removed workspace root signature to differ: ok=%v same=%v", okMissing, sigMissing == sigPresent)
	}
	mustWriteFile(t, ephemeralWS, []byte("not-a-dir"), 0o600)
	if sigFile, okFile := s.workspaceProgressSignature(uEphemeral); okFile && (sigFile == sigPresent || sigFile == sigMissing) {
		t.Fatalf("expected file-replaced workspace root to be uncacheable or have a distinct signature: sig=%q", sigFile)
	}

	linkDir := filepath.Join(t.TempDir(), "ws-link")
	targetA := filepath.Join(t.TempDir(), "target-a")
	targetB := filepath.Join(t.TempDir(), "target-b")
	must(t, os.MkdirAll(targetA, 0o755))
	must(t, os.MkdirAll(targetB, 0o755))
	if os.Symlink(targetA, linkDir) == nil {
		uLink := UserSettings{WorkspaceRoot: ptr(linkDir)}
		sigA, okA := s.workspaceProgressSignature(uLink)
		must(t, os.Remove(linkDir))
		must(t, os.Symlink(targetB, linkDir))
		sigB, okB := s.workspaceProgressSignature(uLink)
		if !okA || !okB || sigA == sigB {
			t.Fatalf("expected symlink workspace root retarget to change signature: okA=%v okB=%v same=%v", okA, okB, sigA == sigB)
		}

		// Retargeting a parent symlink (current/ws where current -> a then b) must invalidate cached ProgressCached
		// even when tracked artifact timestamps match across both targets.
		parentBase := t.TempDir()
		parentA := filepath.Join(parentBase, "a")
		parentB := filepath.Join(parentBase, "b")
		must(t, os.MkdirAll(parentA, 0o755))
		must(t, os.MkdirAll(parentB, 0o755))
		wsA := filepath.Join(parentA, "ws")
		wsB := filepath.Join(parentB, "ws")
		_, err = provisioning.InitWorkspace(context.Background(), provisioning.InitWorkspaceOptions{
			OutDir: wsA, Bundles: []string{inferyard.DefaultBundleCore},
		})
		must(t, err)
		_, err = provisioning.InitWorkspace(context.Background(), provisioning.InitWorkspaceOptions{
			OutDir: wsB, Bundles: []string{inferyard.DefaultBundleCore},
		})
		must(t, err)
		sharedTime := time.Now().Add(-5 * time.Second).Truncate(time.Second)
		for _, root := range []string{wsA, wsB} {
			for _, rel := range []string{
				"preparation.json",
				filepath.Join("bundles", "zh-core.json"),
				"bundles",
				"preflight",
				"candidates",
				"bound",
				"results",
				"reports",
			} {
				must(t, os.Chtimes(filepath.Join(root, rel), sharedTime, sharedTime))
			}
		}
		parentLink := filepath.Join(parentBase, "current")
		must(t, os.Symlink(parentA, parentLink))
		linkedWS := filepath.Join(parentLink, "ws")

		sParent := newNoCLICandidateService(t, linkedWS)
		sParent.postSetupWG.Wait()
		firstResp, firstErr := sParent.ProgressCached(context.Background())
		mustAPI(t, firstErr)
		canonA, err := canonical(wsA)
		must(t, err)
		if firstResp.Progress == nil || firstResp.Progress.Workspace != canonA {
			t.Fatalf("expected first ProgressCached workspace=%q, got %+v", canonA, firstResp.Progress)
		}
		sParent.caches.mu.Lock()
		parentCached := sParent.caches.progress != nil
		sParent.caches.mu.Unlock()
		if !parentCached {
			t.Fatal("expected initial parent-symlink ProgressCached response to populate cache")
		}

		must(t, os.Remove(parentLink))
		must(t, os.Symlink(parentB, parentLink))
		secondResp, secondErr := sParent.ProgressCached(context.Background())
		mustAPI(t, secondErr)
		canonB, err := canonical(wsB)
		must(t, err)
		if secondResp.Progress == nil || secondResp.Progress.Workspace != canonB {
			t.Fatalf("expected ProgressCached after parent symlink retarget to resolve %q, got %+v", canonB, secondResp.Progress)
		}
	}
}
