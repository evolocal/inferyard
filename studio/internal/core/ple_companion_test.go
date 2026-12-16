package core

import (
	"context"
	"encoding/json"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestMergeExtraFlagsReplacesPLEFlag(t *testing.T) {
	base := []string{"-m", "/m/fable.gguf", "--ple", "/m/auto-ple.gguf", "-fa", "on"}
	merged := MergeExtraFlags("llama-cpp", base, []string{"--ple", "/custom/override-ple.gguf"})
	pleCount := 0
	for i, tok := range merged {
		if tok == "--ple" {
			pleCount++
			if i+1 >= len(merged) || merged[i+1] != "/custom/override-ple.gguf" {
				t.Fatalf("unexpected --ple value in %v", merged)
			}
		}
	}
	if pleCount != 1 {
		t.Fatalf("expected single --ple flag after override, got %d in %v", pleCount, merged)
	}
}

func TestCachedLlamaPLEValidInvalidatesOnCompanionChange(t *testing.T) {
	dir := t.TempDir()
	mainPath := filepath.Join(dir, "Fable-Q4_K_M.gguf")
	plePath := filepath.Join(dir, "Qwen4-PLE-Q8_0.gguf")
	must(t, os.WriteFile(mainPath, []byte("main"), 0o644))
	must(t, os.WriteFile(plePath, []byte("ple"), 0o644))
	srcRaw, _ := json.Marshal(map[string]any{
		"path":       "Fable-Q4_K_M.gguf",
		"companions": []map[string]any{{"role": "ple", "path": "Qwen4-PLE-Q8_0.gguf"}},
	})
	must(t, os.WriteFile(filepath.Join(dir, "source.json"), srcRaw, 0o644))

	resolvedPLE, err := filepath.EvalSymlinks(plePath)
	must(t, err)
	planWithPLE := inferyard.ServePlan{
		Family:    "llama-cpp",
		ModelPath: mainPath,
		Argv:      []string{"/bin/llama-server", "-m", mainPath, "--ple", resolvedPLE, "-c", "32768"},
	}
	if !cachedLlamaPLEValid(planWithPLE) {
		t.Fatal("expected cachedLlamaPLEValid=true when --ple matches present companion")
	}

	planWithoutPLE := inferyard.ServePlan{
		Family:    "llama-cpp",
		ModelPath: mainPath,
		Argv:      []string{"/bin/llama-server", "-m", mainPath, "-c", "32768"},
	}
	if cachedLlamaPLEValid(planWithoutPLE) {
		t.Fatal("expected cachedLlamaPLEValid=false when cached plan omits declared --ple")
	}

	must(t, os.Remove(plePath))
	if cachedLlamaPLEValid(planWithPLE) {
		t.Fatal("expected cachedLlamaPLEValid=false after PLE companion is removed")
	}
}

func TestCompanionGGUFDeleteReclaimsAndProtectsSharedSymlinks(t *testing.T) {
	tmp := t.TempDir()
	ws := filepath.Join(tmp, "ws")
	modelsRoot := filepath.Join(ws, "models")
	modelDir := filepath.Join(modelsRoot, "model-fable5")
	must(t, os.MkdirAll(modelDir, 0o755))

	mainPath := filepath.Join(modelDir, "Fable-Q4_K_M.gguf")
	plePath := filepath.Join(modelDir, "Qwen4-PLE-Q8_0.gguf")
	mainBytes := []byte("main-fable-weights-1234567890")
	pleBytes := []byte("companion-ple-table-abcdefghijklmnopqrstuvwxyz")
	must(t, os.WriteFile(mainPath, mainBytes, 0o644))
	must(t, os.WriteFile(plePath, pleBytes, 0o644))
	srcRaw, _ := json.Marshal(map[string]any{
		"definition": "remote_model_source.v3",
		"path":       "Fable-Q4_K_M.gguf",
		"companions": []map[string]any{{"role": "ple", "path": "Qwen4-PLE-Q8_0.gguf"}},
	})
	must(t, os.WriteFile(filepath.Join(modelDir, "source.json"), srcRaw, 0o644))
	must(t, os.WriteFile(filepath.Join(modelDir, "model-assets.json"), []byte("{}"), 0o644))

	u := UserSettings{WorkspaceRoot: ptr(ws)}
	paths := &BoundPaths{Workspace: ws, Models: modelsRoot}

	// 1. Standalone companion bundle deletes both main + PLE + metadata + empty dir.
	plan, ok := planSplitGGUFDelete(u, paths, mainPath)
	if !ok {
		t.Fatal("expected planSplitGGUFDelete to plan companion GGUF delete")
	}
	if len(plan.regularFiles) != 2 || plan.removeParentDir == "" {
		t.Fatalf("unexpected companion delete plan: %+v", plan)
	}
	if plan.reclaimableBytes < int64(len(mainBytes)+len(pleBytes)) {
		t.Fatalf("reclaimableBytes = %d, want >= %d", plan.reclaimableBytes, len(mainBytes)+len(pleBytes))
	}

	// 2. When another model symlinks to the PLE file, delete plan must preserve the shared PLE file.
	if runtime.GOOS != "windows" {
		otherDir := filepath.Join(modelsRoot, "other-model")
		must(t, os.MkdirAll(otherDir, 0o755))
		must(t, os.Symlink(plePath, filepath.Join(otherDir, "shared-ple.gguf")))
		protectedPlan, ok := planSplitGGUFDelete(u, paths, mainPath)
		if !ok {
			t.Fatal("expected delete plan even when companion is symlink-protected")
		}
		canonPLE := cleanOrCanonical(plePath)
		if slices.Contains(protectedPlan.regularFiles, canonPLE) {
			t.Fatalf("shared symlink-referenced PLE must not be deleted: %+v", protectedPlan)
		}
		if protectedPlan.removeParentDir != "" {
			t.Fatalf("parent dir must not be removed when shared PLE remains: %+v", protectedPlan)
		}
		must(t, os.RemoveAll(otherDir))
	}

	// 3. Executing the unprotected plan removes both files and the empty model directory.
	if _, err := removeSplitPlanFiles(plan); err != nil {
		t.Fatalf("removeSplitPlanFiles failed: %v", err)
	}
	if _, err := os.Stat(modelDir); !os.IsNotExist(err) {
		t.Fatalf("expected model dir %q removed after delete, stat err=%v", modelDir, err)
	}
}

func TestStartNodeDownloadPopulatesCompanionsForFableAndGSQRCO(t *testing.T) {
	t.Setenv("INFERYARD_CATALOG_CACHE_DIR", t.TempDir())
	t.Setenv("INFERYARD_BUNDLED_CATALOG_PATH", filepath.Join(t.TempDir(), "missing.json"))
	cachedCatalogMu.Lock()
	cachedCatalogKey, cachedCatalogRaw, cachedEvidenceRaw, cachedCatalogSource = "", nil, nil, ""
	cachedCatalogMu.Unlock()
	SetLiveModelCatalogSnapshot(nil)
	t.Cleanup(func() {
		cachedCatalogMu.Lock()
		cachedCatalogKey, cachedCatalogRaw, cachedEvidenceRaw, cachedCatalogSource = "", nil, nil, ""
		cachedCatalogMu.Unlock()
		SetLiveModelCatalogSnapshot(nil)
	})

	ctx := context.Background()
	hub := newMockRemoteHub()
	peer := newMockNodePeer("node-ple", "darwin/arm64")
	peer.responses[remote.MethodNodeDownloadStart] = map[string]any{
		"task_id": "dl-ple-1", "kind": "model", "title": "Fable", "state": "queued",
	}
	hub.peers[peer.info.NodeID] = peer
	svc, _ := newNodeTestService(t, hub)

	fableEntry, ok := CatalogEntryByID("model-qwen4-35b-a3b-fable5-coding-q4km")
	if !ok {
		t.Fatal("expected model-qwen4-35b-a3b-fable5-coding-q4km in catalog")
	}
	_, apiErr := svc.StartNodeDownload(ctx, "node-ple", NodeDownloadStartRequest{
		Kind:      "model",
		Title:     fableEntry.Title,
		SourceURL: fableEntry.MirrorURL, // ModelScope mirror
	})
	mustAPI(t, apiErr)

	gsqEntry, ok := CatalogEntryByID("model-qwen4-35b-a3b-gsq-rco-iq3s")
	if !ok {
		t.Fatal("expected model-qwen4-35b-a3b-gsq-rco-iq3s in catalog")
	}
	_, apiErr = svc.StartNodeDownload(ctx, "node-ple", NodeDownloadStartRequest{
		Kind:      "model",
		Title:     gsqEntry.Title,
		SourceURL: gsqEntry.URL, // HuggingFace primary
	})
	mustAPI(t, apiErr)

	calls := peer.methodCalls(remote.MethodNodeDownloadStart)
	if len(calls) != 2 {
		t.Fatalf("expected 2 node.download_start calls, got %d", len(calls))
	}
	var p1, p2 struct {
		Companions []provisioning.ModelCompanionSpec `json:"companions"`
	}
	must(t, json.Unmarshal(calls[0].Params, &p1))
	if len(p1.Companions) != 1 || p1.Companions[0].Role != "ple" ||
		p1.Companions[0].Filename != "Qwen4-35B-A3B-PLE-Q8_0.gguf" ||
		hostOf(p1.Companions[0].SourceURL) != "modelscope.cn" {
		t.Fatalf("unexpected Fable remote companion payload: %+v", p1.Companions)
	}
	must(t, json.Unmarshal(calls[1].Params, &p2))
	if len(p2.Companions) != 1 || p2.Companions[0].Role != "ple" ||
		p2.Companions[0].Filename != "Qwen4-35B-A3B-GSQ-RCO-IQ3_S-00002-of-00002.gguf" ||
		hostOf(p2.Companions[0].SourceURL) != "huggingface.co" {
		t.Fatalf("unexpected GSQ-RCO remote companion payload: %+v", p2.Companions)
	}
}

func hostOf(raw string) string {
	const pfx = "https://"
	if len(raw) <= len(pfx) {
		return ""
	}
	rest := raw[len(pfx):]
	for i := 0; i < len(rest); i++ {
		if rest[i] == '/' {
			return rest[:i]
		}
	}
	return rest
}
