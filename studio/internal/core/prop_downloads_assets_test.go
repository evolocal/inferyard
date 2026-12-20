package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"inferyard/internal/engines"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/remote"

	"pgregory.net/rapid"
)

// TestPropAssetDeleteAtomicityAndGuards covers INF-696-studio-core-03.
func TestPropAssetDeleteAtomicityAndGuards(t *testing.T) {
	ws := t.TempDir()
	s := newNoCLIW3aService(t, ws)
	s.execMu.Lock()
	s.registryRootsFn = func(w string) []string { return []string{filepath.Join(w, "engines")} }
	s.execMu.Unlock()
	modelsRoot := filepath.Join(ws, "models")
	enginesRoot := filepath.Join(ws, "engines")
	mustMkdir(t, modelsRoot, enginesRoot)

	rapid.Check(t, func(rt *rapid.T) {
		iter := rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "iter")
		assetKind := rapid.SampledFrom([]string{"single_model", "split_gguf", "engine"}).Draw(rt, "assetKind")
		mode := rapid.SampledFrom([]string{"busy", "mismatch_target", "mismatch_fp", "valid_concurrent"}).Draw(rt, "mode")

		var kind, name, assetPath, targetPath, createdDir string
		var checkExist []string

		switch assetKind {
		case "single_model":
			kind = "model"
			dir := filepath.Join(modelsRoot, "m-"+iter)
			mustMkdir(t, dir)
			createdDir = dir
			p := filepath.Join(dir, "model-"+iter+".gguf")
			mustWriteFile(t, p, []byte("gguf-payload-"+iter), 0o600)
			name, assetPath = "model-"+iter, p
			targetPath = cleanOrCanonical(dir)
			checkExist = []string{p}
		case "split_gguf":
			kind = "model"
			dir := filepath.Join(modelsRoot, "split-"+iter)
			mustMkdir(t, dir)
			createdDir = dir
			p1 := filepath.Join(dir, "m-"+iter+"-00001-of-00002.gguf")
			p2 := filepath.Join(dir, "m-"+iter+"-00002-of-00002.gguf")
			mustWriteFile(t, p1, []byte("shard1-"+iter), 0o600)
			mustWriteFile(t, p2, []byte("shard2-"+iter), 0o600)
			name, assetPath = "split-"+iter, p1
			targetPath = cleanOrCanonical(p1)
			checkExist = []string{p1, p2}
		case "engine":
			kind = "engine"
			dir := filepath.Join(enginesRoot, "eng-"+iter)
			mustMkdir(t, dir)
			createdDir = dir
			bin := filepath.Join(dir, "llama-server")
			mustWriteFile(t, bin, []byte("#!/bin/sh\n"), 0o755)
			name, assetPath = "eng-"+iter, bin
			targetPath = cleanOrCanonical(dir)
			checkExist = []string{bin}
		}
		defer func() { _ = os.RemoveAll(createdDir) }()

		// Populate asset snapshot so Service.Registry() exposes the generated asset as deletable.
		u := s.userSettings()
		s.caches.clearAll()
		s.mu.Lock()
		s.assetsGen++
		s.assets.Parsed = &inferyard.AssetScan{
			Models:  []inferyard.ScannedModel{},
			Engines: []inferyard.ScannedEngine{},
		}
		if kind == "model" {
			s.assets.Parsed.Models = []inferyard.ScannedModel{{
				Name: name, Path: assetPath, Format: "gguf", Available: true, Deletable: ptr(true),
			}}
		} else {
			s.assets.Parsed.Engines = []inferyard.ScannedEngine{{
				Path: assetPath, Family: "llama-cpp", Deletable: ptr(true),
			}}
		}
		s.assets.Snapshot = nil
		s.mu.Unlock()
		regNow := s.Registry()
		foundInReg := false
		if kind == "model" {
			for _, m := range regNow.Models {
				if sameFileOrPath(m.Path, assetPath) {
					name, foundInReg = m.Name, true
					break
				}
			}
		} else {
			for _, e := range regNow.Engines {
				if sameFileOrPath(e.Path, assetPath) {
					name, foundInReg = e.Name, true
					break
				}
			}
		}
		if !foundInReg {
			rt.Fatalf("generated %s %q not found in Registry() (models=%d engines=%d)", kind, assetPath, len(regNow.Models), len(regNow.Engines))
		}

		var expectedFP string
		if assetKind == "split_gguf" {
			plan, ok := planSplitGGUFDelete(u, s.BoundPaths(), assetPath)
			if !ok {
				rt.Fatalf("planSplitGGUFDelete failed for %s", assetPath)
			}
			expectedFP = splitGGUFDeleteFingerprint(plan)
		} else {
			expectedFP = standardAssetDeleteFingerprint(kind, targetPath)
		}

		switch mode {
		case "busy":
			s.mu.Lock()
			s.activeSweep = "sweep-" + iter
			s.mu.Unlock()
			err := s.deleteManagedAssetInternal(kind, name, targetPath, expectedFP)
			s.mu.Lock()
			s.activeSweep = ""
			delCount := s.deletingAssets
			s.mu.Unlock()
			if err == nil || err.Code != "conflict" || err.Details["reason"] != "workspace_busy" {
				rt.Fatalf("busy delete returned %+v, want conflict/workspace_busy", err)
			}
			if delCount != 0 {
				rt.Fatalf("deletingAssets leaked: %d", delCount)
			}
			for _, p := range checkExist {
				if _, stErr := os.Stat(p); stErr != nil {
					rt.Fatalf("busy delete removed file %s", p)
				}
			}
		case "mismatch_target":
			err := s.deleteManagedAssetInternal(kind, name, filepath.Join(ws, "wrong-"+iter), expectedFP)
			s.mu.Lock()
			delCount := s.deletingAssets
			s.mu.Unlock()
			if err == nil || err.Code != "conflict" || err.Details["reason"] != "delete_target_changed" {
				rt.Fatalf("mismatch target returned %+v, want conflict/delete_target_changed", err)
			}
			if delCount != 0 {
				rt.Fatalf("deletingAssets leaked: %d", delCount)
			}
			for _, p := range checkExist {
				if _, stErr := os.Stat(p); stErr != nil {
					rt.Fatalf("mismatch target removed file %s", p)
				}
			}
		case "mismatch_fp":
			err := s.deleteManagedAssetInternal(kind, name, targetPath, strings.Repeat("0", 64))
			s.mu.Lock()
			delCount := s.deletingAssets
			s.mu.Unlock()
			if err == nil || err.Code != "conflict" || err.Details["reason"] != "delete_target_changed" {
				rt.Fatalf("mismatch fp returned %+v, want conflict/delete_target_changed", err)
			}
			if delCount != 0 {
				rt.Fatalf("deletingAssets leaked: %d", delCount)
			}
			for _, p := range checkExist {
				if _, stErr := os.Stat(p); stErr != nil {
					rt.Fatalf("mismatch fp removed file %s", p)
				}
			}
		case "valid_concurrent":
			// Race two deletes on the same asset; at most one succeeds and deletingAssets returns to 0.
			var wg sync.WaitGroup
			errs := make([]*ApiError, 2)
			for i := 0; i < 2; i++ {
				i := i
				wg.Go(func() {
					errs[i] = s.deleteManagedAssetInternal(kind, name, targetPath, expectedFP)
				})
			}
			wg.Wait()
			s.postSetupWG.Wait()
			s.mu.Lock()
			delCount := s.deletingAssets
			s.mu.Unlock()
			if delCount != 0 {
				rt.Fatalf("deletingAssets leaked after concurrent delete: %d", delCount)
			}
			okCount := 0
			for _, e := range errs {
				if e == nil {
					okCount++
				}
			}
			if okCount != 1 {
				rt.Fatalf("expected exactly 1 delete success, got %d (errs=%+v)", okCount, errs)
			}
			for _, p := range checkExist {
				if _, stErr := os.Stat(p); !os.IsNotExist(stErr) {
					rt.Fatalf("expected %s deleted, stat err=%v", p, stErr)
				}
			}
		}
	})
}

// TestPropApplyTransferProgressIgnoresNonDownloading covers INF-696-studio-core-06.
func TestPropApplyTransferProgressIgnoresNonDownloading(t *testing.T) {
	nonDownloading := []string{"done", "failed", "cancelled", "queued", ""}
	stages := []string{"downloading", "downloading_runtime", "downloading_model", "extracting", "verifying"}
	kinds := []string{"model", "engine", "polystrata", ManagedStrataInstallMode, "engine_update"}

	rapid.Check(t, func(rt *rapid.T) {
		s := &Service{Bus: NewEventBus()}
		state := rapid.SampledFrom(nonDownloading).Draw(rt, "state")
		kind := rapid.SampledFrom(kinds).Draw(rt, "kind")
		initBytes := rapid.Int64Range(0, 1<<30).Draw(rt, "initBytes")
		initTotal := rapid.Int64Range(1, 1<<30).Draw(rt, "initTotal")
		d := &downloadEntry{
			Task: DownloadTask{
				TaskId:          "dl-1",
				Kind:            kind,
				State:           state,
				Stage:           "preflight",
				DownloadedBytes: initBytes,
				TotalBytes:      ptr(initTotal),
				Percent:         ptr(42.0),
				OverallPercent:  ptr(55.0),
				Detail:          ptr("initial"),
			},
		}
		before := clone(d.Task)

		ev := transferProgressLine{
			Event:           "progress",
			Stage:           rapid.SampledFrom(stages).Draw(rt, "evStage"),
			DownloadedBytes: ptr(rapid.Int64Range(0, 1<<31).Draw(rt, "evBytes")),
			TotalBytes:      ptr(rapid.Int64Range(1, 1<<31).Draw(rt, "evTotal")),
			BytesPerSecond:  ptr(rapid.Float64Range(0, 1e9).Draw(rt, "evSpeed")),
			Step:            ptr(rapid.IntRange(1, 4).Draw(rt, "evStep")),
			StepTotal:       ptr(4),
			Percent:         ptr(rapid.Float64Range(0, 100).Draw(rt, "evPct")),
			Detail:          ptr("late-event"),
		}
		s.applyTransferProgress(d, ev)

		if !reflect.DeepEqual(d.Task, before) {
			rt.Fatalf("applyTransferProgress mutated non-downloading task (state=%q):\nbefore=%+v\nafter=%+v", state, before, d.Task)
		}
	})
}

// TestPropDownloadEngineSealsCommitBeforeReplacingOldEngine covers INF-696-studio-core-07.
func TestPropDownloadEngineSealsCommitBeforeReplacingOldEngine(t *testing.T) {
	ws := t.TempDir()
	s := newNoCLIW3aService(t, ws)
	enginesRoot := filepath.Join(ws, "engines")
	mustMkdir(t, enginesRoot)

	// Stub engine checks to avoid background probes on fake binaries.
	restoreCheck := SetTestCheckEngine(func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error) {
		return &engines.CheckExecution{ExitCode: 0}, nil
	})
	t.Cleanup(restoreCheck)

	rapid.Check(t, func(rt *rapid.T) {
		iter := rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "iter")
		mode := rapid.SampledFrom([]string{"cancel_ctx_before_seal", "supersede_state_before_seal", "succeed_and_replace"}).Draw(rt, "mode")

		oldDir := filepath.Join(enginesRoot, "old-eng-"+iter)
		newDir := filepath.Join(enginesRoot, "new-eng-"+iter)
		mustMkdir(t, oldDir, newDir)
		oldBin := filepath.Join(oldDir, "llama-server")
		newBin := filepath.Join(newDir, "llama-server")
		mustWriteFile(t, oldBin, []byte("old-binary-"+iter), 0o700)
		mustWriteFile(t, newBin, []byte("new-binary-"+iter), 0o700)

		ctx, cancel := context.WithCancel(s.ctx)
		d := &downloadEntry{
			Task: DownloadTask{
				Kind:      "engine",
				TaskId:    "eng-dl-" + iter,
				State:     "downloading",
				SourceUrl: "https://github.com/ggml-org/llama.cpp/releases/download/b1000/llama-b1000.zip",
				OutName:   "new-eng-" + iter,
				OutDir:    newDir,
				StartedAt: now(),
			},
			cancel: cancel,
			replacedEngine: &replacedEngineTarget{
				name:  "old-eng-" + iter,
				dir:   oldDir,
				entry: registryEntry{path: oldBin},
			},
		}

		restore := SetTestPrepareEngine(func(_ context.Context, _ provisioning.EnginePrepareOptions) (map[string]any, error) {
			switch mode {
			case "cancel_ctx_before_seal":
				cancel()
			case "supersede_state_before_seal":
				s.mu.Lock()
				d.Task.State = "cancelled"
				s.mu.Unlock()
			}
			return map[string]any{
				"engine": newBin,
				"bytes":  int64(1024),
				"sha256": strings.Repeat("a", 64),
			}, nil
		})
		s.downloadEngine(ctx, d)
		restore()

		s.mu.Lock()
		sealedLeft := d.commitSealed
		finalState := d.Task.State
		s.mu.Unlock()

		if sealedLeft {
			rt.Fatalf("d.commitSealed left stuck true for mode=%s", mode)
		}
		_, oldStatErr := os.Stat(oldDir)
		switch mode {
		case "cancel_ctx_before_seal", "supersede_state_before_seal":
			if oldStatErr != nil {
				rt.Fatalf("mode=%s deleted previous engine dir %s before commit seal", mode, oldDir)
			}
			if finalState == "done" {
				rt.Fatalf("mode=%s unexpectedly finished as done", mode)
			}
		case "succeed_and_replace":
			if !os.IsNotExist(oldStatErr) {
				rt.Fatalf("mode=%s failed to clean up replaced engine dir %s (stat=%v)", mode, oldDir, oldStatErr)
			}
			if finalState != "done" {
				rt.Fatalf("mode=%s finalState = %q, want done", mode, finalState)
			}
		}
	})
}

// TestPropStrataPolystrataMutualExclusionAndSafeResume covers INF-696-studio-core-13.
func TestPropStrataPolystrataMutualExclusionAndSafeResume(t *testing.T) {
	const srcURL = "https://example.org/runtime.zip"
	shaA := strings.Repeat("a", 64)
	shaB := strings.Repeat("b", 64)

	t.Run("same_engine_mutex_and_cross_engine_independence", func(t *testing.T) {
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		t.Cleanup(SetTestPreparePolystrata(func(ctx context.Context, _ provisioning.PolystrataPrepareOptions) (map[string]any, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, context.Canceled
		}))

		ws := t.TempDir()
		s := newNoCLIW3aService(t, ws)
		_, root, apiErr := s.prepareDownloadEnv(ManagedStrataInstallMode)
		if apiErr != nil {
			t.Fatalf("prepareDownloadEnv: %+v", apiErr)
		}
		activeDir := filepath.Join(root, "strata-active")
		mustMkdir(t, activeDir)

		rapid.Check(t, func(rt *rapid.T) {
			fam := rapid.SampledFrom([]string{"qwen", "llama", "glm"}).Draw(rt, "fam")
			mod := rapid.SampledFrom([]string{"4b", "8b", "32b"}).Draw(rt, "mod")
			withInst := rapid.Bool().Draw(rt, "withInst")
			otherSHA := strings.Repeat(rapid.SampledFrom([]string{"c", "d", "e", "f"}).Draw(rt, "otherHex"), 64)

			activeStrata := StrataSetupRequest{TerminalURL: srcURL, TerminalSHA256: shaB, FeedURL: srcURL}
			s.mu.Lock()
			s.downloads = []*downloadEntry{{
				Task: DownloadTask{
					Kind: ManagedStrataInstallMode, TaskId: "strata-active-1",
					State: "downloading", OutDir: activeDir,
				},
				strata: &activeStrata,
			}}
			s.mu.Unlock()

			// Same-engine Strata request with different payload conflicts with strata_setup_active.
			_, errDiffStrata := s.CreateStrataSetup(StrataSetupRequest{
				TerminalURL: srcURL, TerminalSHA256: otherSHA, FeedURL: srcURL, OutName: "strata-other",
			}, nil)
			if errDiffStrata == nil || errDiffStrata.Code != "conflict" || errDiffStrata.Details["reason"] != "strata_setup_active" {
				rt.Fatalf("different Strata setup err=%+v, want conflict/strata_setup_active", errDiffStrata)
			}

			// Identical Strata request reuses existing active task.
			reusedStrata, errSameStrata := s.CreateStrataSetup(activeStrata, nil)
			if errSameStrata != nil || reusedStrata.TaskId != "strata-active-1" {
				rt.Fatalf("identical Strata setup = (%+v, %+v), want reused strata-active-1", reusedStrata, errSameStrata)
			}

			// Cross-engine PolyStrata setup runs independently of active Strata setup.
			polyTask, errPoly := s.createPolystrataSetupWithRetry(PolystrataSetupRequest{
				EngineOnly: true, PrebuiltSource: srcURL, PrebuiltSHA256: shaA,
			}, "", nil, nil, nil)
			if errPoly != nil || polyTask.TaskId == "" || polyTask.Kind != "polystrata" {
				rt.Fatalf("independent PolyStrata setup = (%+v, %+v), want active polystrata task", polyTask, errPoly)
			}

			// Same-engine PolyStrata model acquire still conflicts while PolyStrata setup is active.
			mreq := PolystrataModelRequest{Family: fam, Model: mod}
			if withInst {
				mreq.Installation = filepath.Join(ws, "engines", "ps", "installation.json")
			} else {
				mreq.Backend = "metal"
			}
			_, errModel := s.createPolystrataModelAcquireWithRetry(mreq, nil)
			if errModel == nil || errModel.Code != "conflict" || errModel.Details["reason"] != "polystrata_setup_active" {
				rt.Fatalf("createPolystrataModelAcquireWithRetry while polystrata active err=%+v, want conflict/polystrata_setup_active", errModel)
			}
		})
	})

	t.Run("resolve_strata_output_safe_resume_conditions", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			base := t.TempDir()
			ws := filepath.Join(base, "ws")
			root := filepath.Join(ws, "engines")
			outside := filepath.Join(base, "outside")
			mustMkdir(t, root, outside)

			s := &Service{
				Bus:      NewEventBus(),
				settings: UserSettings{WorkspaceRoot: ptr(ws)},
			}
			prevName := "strata-retry-" + rapid.StringMatching(`[a-z0-9]{3,6}`).Draw(rt, "prevName")
			prevDir := filepath.Join(root, prevName)
			mustMkdir(t, prevDir)

			outsidePrev := rapid.Bool().Draw(rt, "outsidePrev")
			hasActiveWriter := rapid.Bool().Draw(rt, "hasActiveWriter")
			hasDoneTask := rapid.Bool().Draw(rt, "hasDoneTask")
			engineInUse := rapid.Bool().Draw(rt, "engineInUse")
			badDirContent := rapid.Bool().Draw(rt, "badDirContent")
			mismatchName := rapid.Bool().Draw(rt, "mismatchName")
			invalidPrevName := rapid.Bool().Draw(rt, "invalidPrevName")

			retryDir := prevDir
			if outsidePrev {
				retryDir = filepath.Join(outside, prevName)
				mustMkdir(t, retryDir)
			}
			if badDirContent {
				// Non-.part regular file makes inspectResumeDirectory return false.
				mustWriteFile(t, filepath.Join(retryDir, "already-extracted.bin"), []byte("x"), 0o600)
			} else {
				mustWriteFile(t, filepath.Join(retryDir, "archive.part"), []byte("partial"), 0o600)
			}

			if hasActiveWriter {
				s.downloads = append(s.downloads, &downloadEntry{
					Task: DownloadTask{TaskId: "w1", State: "downloading", OutDir: retryDir},
				})
			}
			if hasDoneTask {
				s.downloads = append(s.downloads, &downloadEntry{
					Task: DownloadTask{TaskId: "d1", State: "done", OutDir: retryDir},
				})
			}
			if engineInUse {
				s.services = map[string]*engineEntry{
					"svc-1": {state: EngineState{ServiceID: "svc-1", State: "running", Executable: filepath.Join(retryDir, "strata")}},
				}
			}

			retryName := prevName
			if mismatchName {
				retryName = prevName + "-other"
			}
			if invalidPrevName {
				retryName = "../escape"
			}

			retry := &downloadRetrySpec{retryOf: "old-1", prevOutDir: retryDir, prevOutName: retryName}
			outName, outDir, resume, apiErr := s.resolveStrataOutputLocked(root, StrataSetupRequest{}, retry)
			if apiErr != nil {
				rt.Fatalf("resolveStrataOutputLocked unexpected error: %+v", apiErr)
			}
			wantResume := !outsidePrev && !hasActiveWriter && !hasDoneTask && !engineInUse && !badDirContent && !mismatchName && !invalidPrevName
			if resume != wantResume {
				rt.Fatalf("resume=%v, want %v (outside=%v writer=%v done=%v inUse=%v badContent=%v mismatch=%v invalidName=%v)",
					resume, wantResume, outsidePrev, hasActiveWriter, hasDoneTask, engineInUse, badDirContent, mismatchName, invalidPrevName)
			}
			if resume {
				if outName != prevName || !sameFileOrPath(outDir, prevDir) {
					rt.Fatalf("resumed output (%q, %q) != (%q, %q)", outName, outDir, prevName, prevDir)
				}
			}
		})
	})
}

// TestPropCleanRemoteReportCacheSymlinksAndLock covers INF-696-studio-core-19.
func TestPropCleanRemoteReportCacheSymlinksAndLock(t *testing.T) {
	states := []string{"absent", "regular_dir", "regular_file", "symlink_to_dir"}

	rapid.Check(t, func(rt *rapid.T) {
		base := t.TempDir()
		ws := filepath.Join(base, "ws")
		mustMkdir(t, ws)
		s := &Service{
			Bus:          NewEventBus(),
			settingsPath: filepath.Join(base, "cfg", "settings.json"),
			settings:     UserSettings{WorkspaceRoot: ptr(ws)},
		}

		useNodeID := rapid.Bool().Draw(rt, "useNodeID")
		nodeID := ""
		if useNodeID {
			nodeID = "node-" + rapid.StringMatching(`[a-z0-9]{3,8}`).Draw(rt, "nodeID")
		}
		busy := rapid.Bool().Draw(rt, "busy")
		rootState := rapid.SampledFrom(states).Draw(rt, "rootState")
		targetState := rapid.SampledFrom(states).Draw(rt, "targetState")

		root, apiErr := s.remoteReportsRoot()
		if apiErr != nil {
			rt.Fatalf("remoteReportsRoot: %+v", apiErr)
		}
		outsideTarget := filepath.Join(base, "outside-victim")
		mustMkdir(t, outsideTarget)
		victimFile := filepath.Join(outsideTarget, "keep.txt")
		mustWriteFile(t, victimFile, []byte("precious"), 0o600)

		switch rootState {
		case "regular_dir":
			mustMkdir(t, root)
		case "regular_file":
			mustMkdir(t, filepath.Dir(root))
			mustWriteFile(t, root, []byte("not-a-dir"), 0o600)
		case "symlink_to_dir":
			mustMkdir(t, filepath.Dir(root))
			if err := os.Symlink(outsideTarget, root); err != nil {
				rt.Fatalf("symlink root: %v", err)
			}
		}

		target := root
		if nodeID != "" && rootState == "regular_dir" {
			target = filepath.Join(root, nodeID)
			switch targetState {
			case "regular_dir":
				mustMkdir(t, target)
				mustWriteFile(t, filepath.Join(target, "cached.json"), []byte("{}"), 0o600)
			case "regular_file":
				mustWriteFile(t, target, []byte("file"), 0o600)
			case "symlink_to_dir":
				if err := os.Symlink(outsideTarget, target); err != nil {
					rt.Fatalf("symlink target: %v", err)
				}
			}
		}

		if busy {
			s.mu.Lock()
			s.activeSweep = "sweep-busy"
			s.mu.Unlock()
		}

		var res WorkspaceCleanupResult
		var cleanErr *ApiError
		if nodeID == "" {
			res, cleanErr = s.CleanRemoteReportCache()
		} else {
			res, cleanErr = s.CleanRemoteReportCache(nodeID)
		}

		s.mu.Lock()
		delCount := s.deletingAssets
		s.mu.Unlock()
		if delCount != 0 {
			rt.Fatalf("deletingAssets leaked: %d", delCount)
		}
		// Victim outside directory MUST ALWAYS survive untouched!
		if _, err := os.Stat(victimFile); err != nil {
			rt.Fatalf("CleanRemoteReportCache followed symlink and deleted outside victim file!")
		}

		if busy {
			if cleanErr == nil || cleanErr.Code != "run_active" {
				rt.Fatalf("busy CleanRemoteReportCache returned (%+v, %+v), want run_active", res, cleanErr)
			}
			return
		}

		unsafeRoot := rootState == "regular_file" || rootState == "symlink_to_dir"
		unsafeTarget := nodeID != "" && rootState == "regular_dir" && (targetState == "regular_file" || targetState == "symlink_to_dir")
		if unsafeRoot || unsafeTarget {
			if cleanErr == nil || cleanErr.Code != "io_error" {
				rt.Fatalf("unsafe CleanRemoteReportCache (root=%s, target=%s, nodeID=%q) returned (%+v, %+v), want io_error",
					rootState, targetState, nodeID, res, cleanErr)
			}
			return
		}

		if cleanErr != nil {
			rt.Fatalf("safe CleanRemoteReportCache (root=%s, target=%s, nodeID=%q) unexpected err=%+v",
				rootState, targetState, nodeID, cleanErr)
		}
		if (nodeID == "" && rootState == "regular_dir") || (nodeID != "" && rootState == "regular_dir" && targetState == "regular_dir") {
			if _, err := os.Lstat(target); !os.IsNotExist(err) {
				rt.Fatalf("expected target dir %s removed, stat err=%v", target, err)
			}
		}
	})
}

// downloadRetryMachine exercises INF-SBE-cd219912-01 as a rapid.StateMachine.
type downloadRetryMachine struct {
	s       *Service
	nextSeq int
	allIDs  []string
}

func (m *downloadRetryMachine) Init(rt *rapid.T) {
	m.s = &Service{Bus: NewEventBus()}
	m.nextSeq = 1
	m.allIDs = nil
}

func (m *downloadRetryMachine) SeedEntry(rt *rapid.T) {
	id := fmt.Sprintf("task-%d", m.nextSeq)
	m.nextSeq++
	state := rapid.SampledFrom([]string{"downloading", "failed", "cancelled", "done"}).Draw(rt, "state")
	d := &downloadEntry{
		Task: DownloadTask{
			TaskId: id, Kind: "model", State: state,
			OutName: "out-" + id, OutDir: "/tmp/out-" + id,
		},
	}
	m.s.mu.Lock()
	m.s.downloads = append(m.s.downloads, d)
	m.s.mu.Unlock()
	m.allIDs = append(m.allIDs, id)
}

func (m *downloadRetryMachine) MutateState(rt *rapid.T) {
	if len(m.s.downloads) == 0 {
		return
	}
	idx := rapid.IntRange(0, len(m.s.downloads)-1).Draw(rt, "idx")
	nextState := rapid.SampledFrom([]string{"downloading", "failed", "cancelled", "done"}).Draw(rt, "nextState")
	m.s.mu.Lock()
	m.s.downloads[idx].Task.State = nextState
	m.s.mu.Unlock()
}

func (m *downloadRetryMachine) AttemptRetry(rt *rapid.T) {
	var targetID string
	if len(m.allIDs) > 0 && rapid.Bool().Draw(rt, "knownID") {
		targetID = rapid.SampledFrom(m.allIDs).Draw(rt, "targetID")
	} else {
		targetID = "missing-id"
	}

	m.s.mu.Lock()
	defer m.s.mu.Unlock()

	// Inspect ground truth before retryEntryLocked.
	var exact *downloadEntry
	var activeRepl *downloadEntry
	for _, d := range m.s.downloads {
		if d.Task.TaskId == targetID {
			exact = d
			break
		}
		if d.retryOf == targetID && d.Task.State == "downloading" && activeRepl == nil {
			activeRepl = d
		}
	}

	got, err := m.s.retryEntryLocked(targetID)
	switch {
	case exact != nil && exact.Task.State != "failed" && exact.Task.State != "cancelled":
		if err == nil || err.Code != "conflict" || err.Details["reason"] != "invalid_state" {
			rt.Fatalf("retryEntryLocked(%q) on state=%q returned (%+v, %+v), want conflict/invalid_state", targetID, exact.Task.State, got, err)
		}
	case exact != nil:
		if err != nil || got != exact {
			rt.Fatalf("retryEntryLocked(%q) on terminal entry returned (%+v, %+v), want exact", targetID, got, err)
		}
		// Admit & register replacement; verify terminal original is removed and never coexists.
		existing, admitErr := m.s.admitDownloadWithRetryLocked(&downloadRetrySpec{retryOf: targetID})
		if admitErr != nil || existing.TaskId != "" {
			rt.Fatalf("admitDownloadWithRetryLocked(%q) unexpected (%+v, %+v)", targetID, existing, admitErr)
		}
		replID := fmt.Sprintf("task-%d", m.nextSeq)
		m.nextSeq++
		repl := &downloadEntry{
			Task:    DownloadTask{TaskId: replID, Kind: "model", State: "downloading"},
			retryOf: targetID,
		}
		m.s.registerDownloadLocked(repl)
		m.allIDs = append(m.allIDs, replID)

		// Second concurrent retry MUST see idempotent active replacement, never admit a duplicate!
		dupTask, dupErr := m.s.admitDownloadWithRetryLocked(&downloadRetrySpec{retryOf: targetID})
		if dupErr != nil || dupTask.TaskId != replID {
			rt.Fatalf("second admitDownloadWithRetryLocked(%q) = (%+v, %+v), want idempotent %q", targetID, dupTask, dupErr, replID)
		}
	case activeRepl != nil:
		if err != nil || got != activeRepl {
			rt.Fatalf("retryEntryLocked(%q) with active replacement returned (%+v, %+v), want %q", targetID, got, err, activeRepl.Task.TaskId)
		}
		dupTask, dupErr := m.s.admitDownloadWithRetryLocked(&downloadRetrySpec{retryOf: targetID})
		if dupErr != nil || dupTask.TaskId != activeRepl.Task.TaskId {
			rt.Fatalf("admitDownloadWithRetryLocked(%q) = (%+v, %+v), want %q", targetID, dupTask, dupErr, activeRepl.Task.TaskId)
		}
	default:
		if err == nil || err.Code != "not_found" {
			rt.Fatalf("retryEntryLocked(%q) when absent returned (%+v, %+v), want not_found", targetID, got, err)
		}
	}
}

func (m *downloadRetryMachine) Check(rt *rapid.T) {
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
	// Invariant: for every registered replacement (retryOf != ""), no failed/cancelled
	// record with TaskId == retryOf may coexist in s.downloads; and no duplicate TaskIds exist.
	seen := map[string]bool{}
	retryTargets := map[string]bool{}
	for _, d := range m.s.downloads {
		if seen[d.Task.TaskId] {
			rt.Fatalf("duplicate TaskId %q in s.downloads", d.Task.TaskId)
		}
		seen[d.Task.TaskId] = true
		if d.retryOf != "" {
			retryTargets[d.retryOf] = true
		}
	}
	for _, d := range m.s.downloads {
		if retryTargets[d.Task.TaskId] && (d.Task.State == "failed" || d.Task.State == "cancelled") {
			rt.Fatalf("replaced terminal task %q coexists with its retry replacement", d.Task.TaskId)
		}
	}
}

// TestPropDownloadRetryStateMachine covers INF-SBE-cd219912-01.
func TestPropDownloadRetryStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := &downloadRetryMachine{}
		m.Init(rt)
		rt.Repeat(rapid.StateMachineActions(m))
	})
}

// TestPropWorkspaceCleanupDirectChildAndActiveEngineLogs covers INF-SBE-19607ef3-01.
func TestPropWorkspaceCleanupDirectChildAndActiveEngineLogs(t *testing.T) {
	t.Run("safe_workspace_direct_child_dir", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			base := t.TempDir()
			ws := filepath.Join(base, "ws")
			outside := filepath.Join(base, "outside-dir")
			cat := rapid.SampledFrom([]string{"candidates", "bound", "context-speed-operations"}).Draw(rt, "cat")
			childName := "child-" + rapid.StringMatching(`[a-z0-9]{2,6}`).Draw(rt, "childName")

			catDir := filepath.Join(ws, cat)
			directChild := filepath.Join(catDir, childName)
			grandChild := filepath.Join(directChild, "nested")
			mustMkdir(t, grandChild, outside)

			// Valid direct child MUST succeed.
			got, ok := safeWorkspaceDirectChildDir(ws, cat, directChild)
			if !ok || !sameFileOrPath(got, directChild) {
				rt.Fatalf("valid direct child rejected: got=(%q, %v)", got, ok)
			}

			// Category root, grandchild, outside dir, NUL byte, non-dir file, and symlinks MUST fail.
			regFile := filepath.Join(catDir, "file.txt")
			mustWriteFile(t, regFile, []byte("x"), 0o600)
			symChild := filepath.Join(catDir, "sym-child")
			if err := os.Symlink(outside, symChild); err != nil {
				rt.Fatalf("symlink child: %v", err)
			}
			symWS := filepath.Join(base, "ws-sym")
			if err := os.Symlink(ws, symWS); err != nil {
				rt.Fatalf("symlink ws: %v", err)
			}
			symCat := filepath.Join(ws, "sym-cat")
			if err := os.Symlink(outside, symCat); err != nil {
				rt.Fatalf("symlink cat: %v", err)
			}

			badTarget := rapid.SampledFrom([]string{
				"",
				catDir,
				grandChild,
				outside,
				filepath.Join(catDir, "..", "outside-dir"),
				directChild + "\x00",
				regFile,
				symChild,
			}).Draw(rt, "badTarget")
			if p, ok := safeWorkspaceDirectChildDir(ws, cat, badTarget); ok {
				rt.Fatalf("safeWorkspaceDirectChildDir accepted bad target %q -> %q", badTarget, p)
			}
			if p, ok := safeWorkspaceDirectChildDir(symWS, cat, filepath.Join(symWS, cat, childName)); ok {
				rt.Fatalf("safeWorkspaceDirectChildDir accepted symlinked workspace -> %q", p)
			}
			if p, ok := safeWorkspaceDirectChildDir(ws, "sym-cat", filepath.Join(symCat, "sub")); ok {
				rt.Fatalf("safeWorkspaceDirectChildDir accepted symlinked category -> %q", p)
			}
		})
	})

	t.Run("collect_workspace_logs_boundary", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			base := t.TempDir()
			ws := filepath.Join(base, "ws")
			logsDir := filepath.Join(ws, "logs")
			outside := filepath.Join(base, "outside")
			mustMkdir(t, logsDir, outside)

			canonWS, err := canonical(ws)
			if err != nil {
				rt.Fatalf("canonical ws: %v", err)
			}

			numLogs := rapid.IntRange(1, 6).Draw(rt, "numLogs")
			activeSet := map[string]bool{}
			var activeList []string
			wantTargets := map[string]bool{}

			for i := 0; i < numLogs; i++ {
				name := fmt.Sprintf("engine-%d.log", i)
				p := filepath.Join(logsDir, name)
				mustWriteFile(t, p, []byte("log"), 0o600)
				canonP, _ := canonical(p)
				if rapid.Bool().Draw(rt, fmt.Sprintf("active_%d", i)) {
					activeSet[canonP] = true
					activeList = append(activeList, canonP)
				} else {
					wantTargets[canonP] = true
				}
			}
			// Non-matching files must never be collected.
			otherNames := []string{"engine-.log", "studio.log", "engine-1.txt", "notes.log"}
			for _, name := range otherNames {
				if isEngineLogFilename(name) {
					rt.Fatalf("isEngineLogFilename(%q) unexpectedly true", name)
				}
				mustWriteFile(t, filepath.Join(logsDir, name), []byte("keep"), 0o600)
			}

			injectSymlinkLog := rapid.Bool().Draw(rt, "injectSymlinkLog")
			if injectSymlinkLog {
				extLog := filepath.Join(outside, "ext.log")
				mustWriteFile(t, extLog, []byte("secret"), 0o600)
				if err := os.Symlink(extLog, filepath.Join(logsDir, "engine-evil.log")); err != nil {
					rt.Fatalf("symlink log: %v", err)
				}
			}

			c := cleanupTargetCollector{canonWS: canonWS, wsPresent: true, activeEngineLogs: activeList}
			apiErr := c.collectWorkspaceLogs(ws)
			if injectSymlinkLog {
				if apiErr == nil || apiErr.Code != "io_error" {
					rt.Fatalf("symlinked engine-*.log should fail closed with io_error, got %+v", apiErr)
				}
				return
			}
			if apiErr != nil {
				rt.Fatalf("collectWorkspaceLogs unexpected error: %+v", apiErr)
			}
			gotTargets := map[string]bool{}
			for _, tgt := range c.targets {
				cp, _ := canonical(tgt.path)
				if activeSet[cp] {
					rt.Fatalf("active engine log %s was scheduled for deletion", cp)
				}
				gotTargets[cp] = true
			}
			if !reflect.DeepEqual(gotTargets, wantTargets) {
				rt.Fatalf("collected logs %v != want %v", gotTargets, wantTargets)
			}

			// Symlinked logs/ dir MUST fail closed with io_error.
			ws2 := filepath.Join(base, "ws2")
			mustMkdir(t, ws2)
			if err := os.Symlink(outside, filepath.Join(ws2, "logs")); err != nil {
				rt.Fatalf("symlink logs dir: %v", err)
			}
			canonWS2, _ := canonical(ws2)
			c2 := cleanupTargetCollector{canonWS: canonWS2, wsPresent: true}
			if err2 := c2.collectWorkspaceLogs(ws2); err2 == nil || err2.Code != "io_error" {
				rt.Fatalf("symlinked logs/ dir returned %+v, want io_error", err2)
			}
		})
	})
}

// TestPropVenvEngineUpdateProgressMonotonic covers INF-SBE-fa3a3bf2-01.
func TestPropVenvEngineUpdateProgressMonotonic(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		task := DownloadTask{Kind: "engine_update", State: "downloading", Stage: "preparing_uv"}
		w := downloadPhaseWeights(task)
		if len(w) == 0 {
			rt.Fatalf("downloadPhaseWeights returned empty slice for engine_update")
		}
		var sum float64
		for _, v := range w {
			if v <= 0 {
				rt.Fatalf("non-positive phase weight %v", v)
			}
			sum += v
		}
		if math.Abs(sum-100) > 1e-9 {
			rt.Fatalf("engine_update phase weights sum = %v, want 100", sum)
		}

		// Verify exact stage-to-phase mapping.
		for _, st := range append(slices.Clone(VenvEngineUpdateStages), "upgrading", "", "unknown") {
			idx := downloadPhaseIndex(DownloadTask{Kind: "engine_update", Stage: st}, len(w))
			if idx < 0 || idx >= len(w) {
				rt.Fatalf("phase index %d out of range [0,%d) for stage %q", idx, len(w), st)
			}
			if (st == "installing_packages" || st == "upgrading") && idx != 1 {
				rt.Fatalf("stage %q mapped to %d, want 1", st, idx)
			}
			if st == "verifying_installation" && idx != 2 {
				rt.Fatalf("stage %q mapped to %d, want 2", st, idx)
			}
		}

		// Walk a random forward stage sequence and verify monotonic bounded OverallPercent.
		stageSeq := []string{"preparing_uv", "installing_packages", "upgrading", "verifying_installation"}
		steps := rapid.IntRange(2, 12).Draw(rt, "steps")
		curStageIdx := 0
		prevOverall := -1.0
		for i := 0; i < steps; i++ {
			prev := task
			if curStageIdx < len(stageSeq)-1 && rapid.Bool().Draw(rt, fmt.Sprintf("advance_%d", i)) {
				curStageIdx++
			}
			task.Stage = stageSeq[curStageIdx]
			if rapid.Bool().Draw(rt, fmt.Sprintf("setStep_%d", i)) {
				stepNum := downloadPhaseIndex(DownloadTask{Kind: "engine_update", Stage: task.Stage}, len(w)) + 1
				task.Step = ptr(stepNum)
				task.StepTotal = ptr(len(w))
			} else {
				task.Step = nil
				task.StepTotal = nil
			}
			task.Percent = ptr(rapid.Float64Range(0, 100).Draw(rt, fmt.Sprintf("pct_%d", i)))
			advanceDownloadProgress(&task, prev)

			if task.OverallPercent == nil {
				rt.Fatalf("OverallPercent nil during downloading")
			}
			ov := *task.OverallPercent
			if ov < 0 || ov > overallProgressCap || ov >= 100 {
				rt.Fatalf("downloading OverallPercent = %v outside [0, %v]", ov, overallProgressCap)
			}
			if ov < prevOverall {
				rt.Fatalf("OverallPercent regressed from %v to %v", prevOverall, ov)
			}
			prevOverall = ov
		}

		// Terminal outcome check: reaches 100 ONLY on done.
		term := rapid.SampledFrom([]string{"done", "failed", "cancelled"}).Draw(rt, "term")
		prev := task
		task.State = term
		advanceDownloadProgress(&task, prev)
		if term == "done" {
			if task.OverallPercent == nil || *task.OverallPercent != 100.0 {
				rt.Fatalf("done OverallPercent = %v, want 100", task.OverallPercent)
			}
		} else {
			if task.OverallPercent != nil && *task.OverallPercent >= 100.0 {
				rt.Fatalf("non-done terminal (%s) reached OverallPercent=%v", term, *task.OverallPercent)
			}
		}
	})
}

// TestPropModelDeleteSymlinkGuardAndSplitGGUFBoundary covers INF-SBE-47d10575-01.
func TestPropModelDeleteSymlinkGuardAndSplitGGUFBoundary(t *testing.T) {
	t.Parallel()
	rapid.Check(t, func(rt *rapid.T) {
		base := t.TempDir()
		ws := filepath.Join(base, "ws")
		modelsRoot := filepath.Join(ws, "models")
		resultsRoot := filepath.Join(ws, "results")
		outsideRoot := filepath.Join(base, "outside")
		mustMkdir(t, modelsRoot, resultsRoot, outsideRoot)

		// 1. expandSplitGGUFShardsFollowSymlinks never escapes allowed model roots.
		splitDir := filepath.Join(modelsRoot, "split-set")
		mustMkdir(t, splitDir)
		totalShards := rapid.IntRange(2, 5).Draw(rt, "totalShards")
		outsideShard := filepath.Join(outsideRoot, "secret-outside.gguf")
		mustWriteFile(t, outsideShard, []byte("secret-payload"), 0o600)
		insideTarget := filepath.Join(modelsRoot, "shared-target.gguf")
		mustWriteFile(t, insideTarget, []byte("shared-inside"), 0o600)

		escapeIdx := rapid.IntRange(2, totalShards).Draw(rt, "escapeIdx")
		for i := 1; i <= totalShards; i++ {
			sp := filepath.Join(splitDir, fmt.Sprintf("m-%05d-of-%05d.gguf", i, totalShards))
			switch {
			case i == escapeIdx:
				if err := os.Symlink(outsideShard, sp); err != nil {
					rt.Fatalf("symlink outside shard: %v", err)
				}
			case i == 2 && i != escapeIdx && rapid.Bool().Draw(rt, "insideSymlink"):
				if err := os.Symlink(insideTarget, sp); err != nil {
					rt.Fatalf("symlink inside shard: %v", err)
				}
			default:
				mustWriteFile(t, sp, []byte(fmt.Sprintf("shard-%d", i)), 0o600)
			}
		}
		primaryPath := filepath.Join(splitDir, fmt.Sprintf("m-00001-of-%05d.gguf", totalShards))
		allowedRoots := platforms.AllowedModelFileRoots(splitDir, []string{modelsRoot})
		shards := expandSplitGGUFShardsFollowSymlinks(primaryPath, []string{modelsRoot})
		canonOutside, _ := canonical(outsideShard)
		for _, sh := range shards {
			if sameFileOrPath(sh.path, canonOutside) || !pathWithinAnyAllowedRoot(sh.path, allowedRoots) {
				rt.Fatalf("expandSplitGGUFShardsFollowSymlinks escaped allowed roots: %s", sh.path)
			}
		}

		// 2. isTargetReferencedByOtherModelSymlink protects referenced targets but allows deleting the symlink itself.
		protectedShard := filepath.Join(splitDir, fmt.Sprintf("m-%05d-of-%05d.gguf", totalShards, totalShards))
		if totalShards == escapeIdx {
			// Ensure protectedShard is a regular file for the symlink-reference check.
			protectedShard = primaryPath
		}
		aliasLink := filepath.Join(modelsRoot, "alias-to-shard.gguf")
		if err := os.Symlink(protectedShard, aliasLink); err != nil {
			rt.Fatalf("symlink alias: %v", err)
		}
		refs := collectModelSymlinkRefs([]string{modelsRoot})
		canonProtected := cleanOrCanonical(protectedShard)
		if !isTargetReferencedByOtherModelSymlink(canonProtected, canonProtected, false, refs) {
			rt.Fatalf("expected %s to be marked referenced by sibling symlink %s", canonProtected, aliasLink)
		}
		if isTargetReferencedByOtherModelSymlink(aliasLink, aliasLink, false, refs) {
			rt.Fatalf("deleting the symlink itself %s should not be blocked", aliasLink)
		}

		// 3. planSplitGGUFDelete excludes symlink-referenced siblings and keeps parent dir if unrelated files exist.
		addUnrelated := rapid.Bool().Draw(rt, "addUnrelated")
		if addUnrelated {
			mustWriteFile(t, filepath.Join(splitDir, "readme.txt"), []byte("keep-me"), 0o600)
		}
		u := UserSettings{WorkspaceRoot: ptr(ws)}
		plan, ok := planSplitGGUFDelete(u, nil, primaryPath)
		if !ok {
			rt.Fatalf("planSplitGGUFDelete failed")
		}
		if protectedShard != primaryPath {
			for _, f := range plan.regularFiles {
				if sameFileOrPath(f, canonProtected) {
					rt.Fatalf("planSplitGGUFDelete included symlink-referenced sibling %s", f)
				}
			}
		}
		if (addUnrelated || protectedShard != primaryPath) && plan.removeParentDir != "" {
			rt.Fatalf("planSplitGGUFDelete scheduled parent dir removal %s despite remaining files", plan.removeParentDir)
		}

		// 4. planPolystrataModelDelete preserves any file referenced by another model's symlink.
		dataDir := filepath.Join(modelsRoot, "polystrata-data")
		packDir := filepath.Join(dataDir, "models", "qwen")
		mustMkdir(t, packDir)
		weightFile := filepath.Join(packDir, "weights.gguf")
		mustWriteFile(t, weightFile, []byte("weights-data"), 0o600)
		if err := os.Symlink(weightFile, filepath.Join(modelsRoot, "ext-link-to-ps.gguf")); err != nil {
			rt.Fatalf("symlink ps weight: %v", err)
		}
		cfgPath := filepath.Join(packDir, "strata-qwen.json")
		mustWriteJSON(t, cfgPath, map[string]any{
			"exe":  "/usr/bin/strata",
			"args": []string{"--model", weightFile},
		}, 0o600)
		psPlan, psErr := planPolystrataModelDelete(u, nil, filepath.Join(ws, "engines"), polystrataModelDeleteInput{
			rawCfgPath:   cfgPath,
			canonCfgPath: cleanOrCanonical(cfgPath),
		})
		if psErr != nil {
			rt.Fatalf("planPolystrataModelDelete unexpected error: %+v", psErr)
		}
		if !psPlan.preservedShared {
			rt.Fatalf("expected planPolystrataModelDelete to mark symlink-referenced weight preservedShared")
		}
		for _, f := range psPlan.files {
			if sameFileOrPath(f, weightFile) {
				rt.Fatalf("planPolystrataModelDelete scheduled symlink-referenced weight %s for deletion", f)
			}
		}
	})
}

// TestPropRegistryModelBytesDedup covers INF-SBE-47d10575-02.
func TestPropRegistryModelBytesDedup(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		splitDir := filepath.Join(root, "split")
		mustMkdir(t, splitDir)

		s1Size := rapid.Int64Range(10, 500).Draw(rt, "s1Size")
		s2Size := rapid.Int64Range(10, 500).Draw(rt, "s2Size")
		soloSize := rapid.Int64Range(10, 500).Draw(rt, "soloSize")
		p1 := filepath.Join(splitDir, "m-00001-of-00002.gguf")
		p2 := filepath.Join(splitDir, "m-00002-of-00002.gguf")
		solo := filepath.Join(root, "solo.gguf")
		mustWriteFile(t, p1, make([]byte, s1Size), 0o600)
		mustWriteFile(t, p2, make([]byte, s2Size), 0o600)
		mustWriteFile(t, solo, make([]byte, soloSize), 0o600)
		linkSolo := filepath.Join(root, "solo-alias.gguf")
		if err := os.Symlink(solo, linkSolo); err != nil {
			rt.Fatalf("symlink solo: %v", err)
		}

		canonP1, canonP2, canonSolo := cleanOrCanonical(p1), cleanOrCanonical(p2), cleanOrCanonical(solo)
		entries := []registryEntry{
			{path: p1, model: ModelAsset{Format: "gguf", SizeBytes: ptr(s1Size + s2Size)}},
			{path: p2, model: ModelAsset{Format: "gguf", SizeBytes: ptr(s2Size)}},
			{path: solo, model: ModelAsset{Format: "gguf", SizeBytes: ptr(soloSize)}},
			{path: linkSolo, model: ModelAsset{Format: "gguf", SizeBytes: ptr(soloSize)}},
			{
				path: filepath.Join(root, "strata-1.json"),
				assetFiles: []assetFileSize{
					{path: canonP1, size: s1Size},
					{path: canonSolo, size: soloSize},
				},
				model: ModelAsset{Format: "strata_pack", SizeBytes: ptr(s1Size + soloSize)},
			},
		}

		want := s1Size + s2Size + soloSize
		if got := sumRegistryModelBytes(entries, []string{root}); got != want {
			rt.Fatalf("sumRegistryModelBytes = %d, want %d (canon=%s,%s,%s)", got, want, canonP1, canonP2, canonSolo)
		}

		// Permute standard entries and verify exact permutation invariance.
		perm := rapid.Permutation(entries).Draw(rt, "perm")
		if gotPerm := sumRegistryModelBytes(perm, []string{root}); gotPerm != want {
			rt.Fatalf("permuted sumRegistryModelBytes = %d, want %d", gotPerm, want)
		}
	})
}

// TestPropStrataMTPSidecarHidingAndRefFlags covers INF-SBE-47d10575-03.
func TestPropStrataMTPSidecarHidingAndRefFlags(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dataDir := filepath.Clean("/tmp/ps-data")
		firstSeg := rapid.SampledFrom([]string{"packs", "PACKS", "models", "mtp", "MTP-v2", "weights"}).Draw(rt, "firstSeg")
		midSeg := rapid.SampledFrom([]string{"sub", "mtp", "MTP", "mtp-head", "MTP-draft", "layers"}).Draw(rt, "midSeg")
		leaf := rapid.SampledFrom([]string{"model.gguf", "sidecar.gguf", "mtp-head.gguf"}).Draw(rt, "leaf")

		fullPath := filepath.Join(dataDir, firstSeg, midSeg, leaf)
		gotAux := isPolystrataDataDirAuxiliaryRel(dataDir, fullPath)
		wantAux := strings.EqualFold(firstSeg, "packs") ||
			isPolystrataMTPDir(firstSeg) || isPolystrataMTPDir(midSeg)
		if gotAux != wantAux {
			rt.Fatalf("isPolystrataDataDirAuxiliaryRel(%q, %q) = %v, want %v", dataDir, fullPath, gotAux, wantAux)
		}

		scope := polystrataDedupeScope{dataDirs: []string{dataDir}, coveredFiles: map[string]bool{}}
		if wantAux && !scope.covers(fullPath) {
			rt.Fatalf("polystrataDedupeScope.covers(%q) = false, want true for auxiliary path", fullPath)
		}

		// Verify extractPolystrataAssetRefs flag classification & numeric --mtp omission.
		mtpNumeric := rapid.Bool().Draw(rt, "mtpNumeric")
		mtpVal := "models/mtp-dir"
		if mtpNumeric {
			mtpVal = fmt.Sprintf("%d", rapid.IntRange(0, 8).Draw(rt, "mtpInt"))
		}
		args := []string{
			"--model", "a.gguf",
			"--native", "b.gguf",
			"--draft-model", "c.gguf",
			"--ple-gguf", "ple.gguf",
			"--embd-gguf", "embd.gguf",
			"--mmproj", "mm.gguf",
			"--pack", "packdir",
			"--mtp", mtpVal,
		}
		rawMap := map[string]any{"tokenizer": "tok.json"}
		refs := extractPolystrataAssetRefs(args, rawMap)

		byRaw := map[string]polystrataAssetRef{}
		for _, r := range refs {
			byRaw[r.raw] = r
		}
		for _, primary := range []string{"a.gguf", "b.gguf", "c.gguf"} {
			r, ok := byRaw[primary]
			if !ok || !r.expandShards || r.allowDir {
				rt.Fatalf("primary flag ref %q = (%+v, %v), want expandShards=true allowDir=false", primary, r, ok)
			}
		}
		for _, aux := range []string{"ple.gguf", "embd.gguf", "mm.gguf"} {
			r, ok := byRaw[aux]
			if !ok || r.expandShards || r.allowDir {
				rt.Fatalf("aux flag ref %q = (%+v, %v), want expandShards=false allowDir=false", aux, r, ok)
			}
		}
		for _, dirRef := range []string{"packdir", "tok.json"} {
			r, ok := byRaw[dirRef]
			if !ok || r.expandShards || !r.allowDir {
				rt.Fatalf("dir/tok ref %q = (%+v, %v), want expandShards=false allowDir=true", dirRef, r, ok)
			}
		}
		rMTP, hasMTP := byRaw[mtpVal]
		if mtpNumeric {
			if hasMTP {
				rt.Fatalf("numeric --mtp %q unexpectedly included in refs", mtpVal)
			}
		} else if !hasMTP || rMTP.expandShards || !rMTP.allowDir {
			rt.Fatalf("path --mtp %q = (%+v, %v), want expandShards=false allowDir=true", mtpVal, rMTP, hasMTP)
		}
	})
}

// TestPropPolystrataBenchSampleClassifier covers INF-SBE-5ff915e7-01.
func TestPropPolystrataBenchSampleClassifier(t *testing.T) {
	manifestSealedKeys := []string{"schema_version", "run_id", "benchmark_id", "bundle_id", "evidence_layout_version", "sealed"}
	eventsSealedKeys := []string{"event_type", "schema_version", "run_id"}

	rapid.Check(t, func(rt *rapid.T) {
		// 1. Manifest classifier.
		if isPolystrataBenchManifestSample(nil) || isPolystrataBenchManifestSample([]byte("{}")) ||
			isPolystrataBenchManifestSample([]byte("{bad")) ||
			isPolystrataBenchManifestSample(make([]byte, polystrataBenchSampleMaxBytes+1)) {
			rt.Fatalf("manifest classifier accepted empty/oversized/malformed payload")
		}
		injectManifestKey := rapid.Bool().Draw(rt, "injectManifestKey")
		mDoc := map[string]any{"model": "qwen", "tok_s": rapid.Float64Range(1, 200).Draw(rt, "tokS")}
		if injectManifestKey {
			k := rapid.SampledFrom(manifestSealedKeys).Draw(rt, "mSealedKey")
			mDoc[k] = "marker"
		}
		mRaw, _ := json.Marshal(mDoc)
		if got := isPolystrataBenchManifestSample(mRaw); got == injectManifestKey {
			rt.Fatalf("isPolystrataBenchManifestSample(%s) = %v, want %v", mRaw, got, !injectManifestKey)
		}

		// 2. Events classifier.
		if isPolystrataBenchEventsSample([]byte(""), false) || isPolystrataBenchEventsSample([]byte("  \n\n"), false) ||
			isPolystrataBenchEventsSample([]byte("not-json\n"), false) || isPolystrataBenchEventsSample([]byte("[1,2]\n"), false) {
			rt.Fatalf("events classifier accepted empty/malformed/non-object JSONL")
		}
		injectEventKey := rapid.Bool().Draw(rt, "injectEventKey")
		evLines := []string{`{"step":1,"tps":42.5}`}
		if injectEventKey {
			k := rapid.SampledFrom(eventsSealedKeys).Draw(rt, "eSealedKey")
			evLines = append(evLines, fmt.Sprintf(`{"%s":"v","step":2}`, k))
		}
		evRaw := []byte(strings.Join(evLines, "\n") + "\n")
		if got := isPolystrataBenchEventsSample(evRaw, false); got == injectEventKey {
			rt.Fatalf("isPolystrataBenchEventsSample(%s) = %v, want %v", evRaw, got, !injectEventKey)
		}

		// 3. Bundled sample path, archiveSHA, and symlink boundary.
		root := t.TempDir()
		prefix := rapid.SampledFrom(append(slices.Clone(polystrataBenchSamplePrefixes), "other/dir/", "")).Draw(rt, "prefix")
		fname := rapid.SampledFrom([]string{"manifest.json", "events.jsonl"}).Draw(rt, "fname")
		hasSHA := rapid.Bool().Draw(rt, "hasSHA")
		isSym := rapid.Bool().Draw(rt, "isSym")

		relPath := prefix + fname
		fullPath := filepath.Join(root, filepath.FromSlash(relPath))
		mustMkdir(t, filepath.Dir(fullPath))
		cleanPayload := []byte(`{"tps":50}` + "\n")
		if isSym {
			realFile := filepath.Join(root, "real-sample.json")
			mustWriteFile(t, realFile, cleanPayload, 0o600)
			if err := os.Symlink(realFile, fullPath); err != nil {
				rt.Fatalf("symlink sample: %v", err)
			}
		} else {
			mustWriteFile(t, fullPath, cleanPayload, 0o600)
		}
		entries, err := os.ReadDir(filepath.Dir(fullPath))
		if err != nil {
			rt.Fatalf("readdir: %v", err)
		}
		var dirEnt os.DirEntry
		for _, e := range entries {
			if e.Name() == fname {
				dirEnt = e
				break
			}
		}
		sha := ""
		if hasSHA {
			sha = strings.Repeat("f", 64)
		}
		inAllowedPrefix := slices.Contains(polystrataBenchSamplePrefixes, prefix)
		wantAllowed := hasSHA && !isSym && inAllowedPrefix
		if got := isPolystrataBundledBenchSample(sha, root, fullPath, dirEnt); got != wantAllowed {
			rt.Fatalf("isPolystrataBundledBenchSample(sha=%v, sym=%v, prefix=%q) = %v, want %v",
				hasSHA, isSym, prefix, got, wantAllowed)
		}
	})
}

// TestPropDownloadRateSanitizationAndTerminalClear covers INF-SBE-915ba42d-05.
func TestPropDownloadRateSanitizationAndTerminalClear(t *testing.T) {
	specialFloats := []float64{math.NaN(), math.Inf(1), math.Inf(-1), -100.5, -0.0001, 0, 0.5, 50, 100, 150.5, 1e12}

	rapid.Check(t, func(rt *rapid.T) {
		rawVal := rapid.OneOf(
			rapid.SampledFrom(specialFloats),
			rapid.Float64Range(-1000, 1000),
		).Draw(rt, "rawVal")

		gotRate := sanitizeProgressRate(&rawVal)
		if math.IsNaN(rawVal) || math.IsInf(rawVal, 0) || rawVal < 0 {
			if gotRate != nil {
				rt.Fatalf("sanitizeProgressRate(%v) = %v, want nil", rawVal, *gotRate)
			}
		} else if gotRate == nil || *gotRate != rawVal {
			rt.Fatalf("sanitizeProgressRate(%v) = %v, want %v", rawVal, gotRate, rawVal)
		}

		gotPct := sanitizeProgressPercent(&rawVal)
		if math.IsNaN(rawVal) || math.IsInf(rawVal, 0) {
			if gotPct != nil {
				rt.Fatalf("sanitizeProgressPercent(%v) = %v, want nil", rawVal, *gotPct)
			}
		} else if gotPct == nil || math.IsNaN(*gotPct) || *gotPct < 0 || *gotPct > 100 {
			rt.Fatalf("sanitizeProgressPercent(%v) = %v outside [0, 100]", rawVal, gotPct)
		}

		// pollModelDownloadPart with a pre-seeded future/equal timestamp NEVER yields NaN/Inf.
		dir := t.TempDir()
		mustWriteFile(t, filepath.Join(dir, "model.gguf.part"), []byte("0123456789"), 0o600)
		s := &Service{Bus: NewEventBus()}
		d := &downloadEntry{Task: DownloadTask{TaskId: "t1", State: "downloading", OutDir: dir, BytesPerSecond: ptr(1234.5)}}
		var streamSeen atomic.Bool
		// Seed window with timestamp in the future so dt <= 0.
		window := []partReading{{at: time.Now().Add(time.Hour), bytes: 0}}
		s.pollModelDownloadPart(d, &streamSeen, &window)
		if d.Task.BytesPerSecond != nil && (math.IsNaN(*d.Task.BytesPerSecond) || math.IsInf(*d.Task.BytesPerSecond, 0) || *d.Task.BytesPerSecond < 0) {
			rt.Fatalf("pollModelDownloadPart produced invalid rate %v", *d.Task.BytesPerSecond)
		}

		// finishModelDownloadLocked ALWAYS clears BytesPerSecond and sets FinishedAt.
		outcome := rapid.SampledFrom([]string{"done", "failed", "cancelled"}).Draw(rt, "outcome")
		ctx, cancel := context.WithCancel(context.Background())
		var details map[string]any
		var prepErr error
		switch outcome {
		case "done":
			details = map[string]any{"bytes": int64(10), "sha256": strings.Repeat("a", 64)}
		case "failed":
			prepErr = errors.New("boom")
		case "cancelled":
			cancel()
			prepErr = context.Canceled
		}
		d.Task.BytesPerSecond = ptr(999.0)
		s.mu.Lock()
		s.finishModelDownloadLocked(ctx, d, details, prepErr)
		s.mu.Unlock()
		cancel()

		if d.Task.BytesPerSecond != nil {
			rt.Fatalf("finishModelDownloadLocked(%s) left BytesPerSecond=%v, want nil", outcome, *d.Task.BytesPerSecond)
		}
		if d.Task.FinishedAt == nil || *d.Task.FinishedAt == "" {
			rt.Fatalf("finishModelDownloadLocked(%s) left FinishedAt empty", outcome)
		}
	})
}

// TestPropDownloadOutputResolutionCollisions covers INF-SBE-ba65c012-01.
func TestPropDownloadOutputResolutionCollisions(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		canonRoot, err := canonical(root)
		if err != nil {
			rt.Fatalf("canonical root: %v", err)
		}
		base := "model-" + rapid.StringMatching(`[a-z0-9]{2,5}`).Draw(rt, "base")

		diskOccupied := map[string]bool{}
		activeOccupied := map[string]bool{}
		s := &Service{Bus: NewEventBus()}

		maxSlot := rapid.IntRange(1, 6).Draw(rt, "maxSlot")
		for n := 1; n <= maxSlot; n++ {
			cand := base
			if n > 1 {
				cand = fmt.Sprintf("%s-%d", base, n)
			}
			full := filepath.Join(canonRoot, cand)
			if rapid.Bool().Draw(rt, fmt.Sprintf("disk_%d", n)) {
				mustMkdir(t, full)
				diskOccupied[cand] = true
			}
			st := rapid.SampledFrom([]string{"none", "downloading", "done", "failed", "cancelled"}).Draw(rt, fmt.Sprintf("dl_%d", n))
			if st != "none" {
				s.downloads = append(s.downloads, &downloadEntry{
					Task: DownloadTask{TaskId: fmt.Sprintf("dl-%d", n), State: st, OutDir: full},
				})
				if st == "downloading" {
					activeOccupied[cand] = true
				}
			}
		}

		// Auto mode: MUST pick smallest unoccupied slot ignoring terminal downloads.
		wantAuto := ""
		for n := 1; n <= 1000; n++ {
			cand := base
			if n > 1 {
				cand = fmt.Sprintf("%s-%d", base, n)
			}
			if !diskOccupied[cand] && !activeOccupied[cand] {
				wantAuto = cand
				break
			}
		}
		gotName, gotDir, apiErr := s.downloadOutputLocked(root, "", base)
		if apiErr != nil || gotName != wantAuto || !sameFileOrPath(gotDir, filepath.Join(canonRoot, wantAuto)) {
			rt.Fatalf("auto downloadOutputLocked = (%q, %q, %+v), want (%q, nil)", gotName, gotDir, apiErr, wantAuto)
		}

		// Explicit mode: succeeds iff neither on disk nor held by active 'downloading' task.
		expName, _, expErr := s.downloadOutputLocked(root, base, "ignored")
		baseBusy := diskOccupied[base] || activeOccupied[base]
		if baseBusy {
			if expErr == nil || expErr.Code != "conflict" || expErr.Details["reason"] != "output_exists" {
				rt.Fatalf("explicit busy downloadOutputLocked = (%q, %+v), want conflict/output_exists", expName, expErr)
			}
		} else if expErr != nil || expName != base {
			rt.Fatalf("explicit free downloadOutputLocked = (%q, %+v), want (%q, nil)", expName, expErr, base)
		}
	})
}

// TestPropRemoteDownloadGatingAndSyncStateMachine covers INF-SBE-0282a2db-01,
// INF-SBE-1ae77ea6-01, INF-SBE-0bf50810-01, and INF-SBE-c2f55456-01.
func TestPropRemoteDownloadGatingAndSyncStateMachine(t *testing.T) {
	validAssetsJSON := json.RawMessage(`{"definition":"asset-scan.v1","roots":[],"models":[],"engines":[],"model_requests_sent":0}`)

	newIsolatedNM := func(t *testing.T, nodeID string, failPersist bool) (*NodeManager, *RemoteNodeRuntime, *mockNodePeer) {
		t.Helper()
		base := t.TempDir()
		settingsPath := filepath.Join(base, "cfg", "settings.json")
		if failPersist {
			blocker := filepath.Join(base, "blocker")
			mustWriteFile(t, blocker, []byte("not-a-dir"), 0o600)
			settingsPath = filepath.Join(blocker, "settings.json")
		}
		peer := newMockNodePeer(nodeID, "linux/amd64")
		peer.setResponse(remote.MethodNodeAssetsScan, map[string]any{"snapshot": validAssetsJSON})
		hub := newMockRemoteHub()
		hub.peers[nodeID] = peer
		svc := &Service{
			ctx:          context.Background(),
			Bus:          NewEventBus(),
			settingsPath: settingsPath,
		}
		rtNode := &RemoteNodeRuntime{NodeID: nodeID, Online: true}
		nm := &NodeManager{
			service:  svc,
			hub:      hub,
			records:  map[string]NodeRecord{nodeID: {NodeID: nodeID, Hostname: "h1", Transport: NodeTransportMTLS}},
			runtimes: map[string]*RemoteNodeRuntime{nodeID: rtNode},
			done:     make(chan struct{}),
		}
		t.Cleanup(func() {
			nm.close()
			svc.closeDatabasesOnShutdown()
		})
		return nm, rtNode, peer
	}

	t.Run("touch_seq_preservation_and_done_gating_all_paths", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			nm, nodeRT, _ := newIsolatedNM(t, "node-a", false)
			// Hold librarySyncPending > 0 so ingestRemoteDownload does not launch background refreshes during synchronous checks.
			nodeRT.mu.Lock()
			nodeRT.librarySyncPending = 1
			nodeRT.mu.Unlock()

			// Seed initial downloads before fetchSeq.
			beforeIDs := []string{"stale-dl", "term-dl", "completing-dl"}
			nodeRT.mu.Lock()
			upsertNodeDownload(nodeRT, RemoteDownloadTask{TaskID: beforeIDs[0], State: "downloading"})
			upsertNodeDownload(nodeRT, RemoteDownloadTask{TaskID: beforeIDs[1], State: "failed"})
			upsertNodeDownload(nodeRT, RemoteDownloadTask{TaskID: beforeIDs[2], State: "downloading"})
			enqueueRemoteDownloadDoneAtSeqLocked(nodeRT, RemoteDownloadTask{TaskID: beforeIDs[2], State: "done"}, nodeRT.assetsScanSeq+1)
			beforeFetchSeq := nodeRT.downloadTouchSeq
			// Touch a newer download strictly after beforeFetchSeq.
			upsertNodeDownload(nodeRT, RemoteDownloadTask{TaskID: "newer-dl", State: "downloading"})
			nodeRT.mu.Unlock()

			// While completing-dl is in completingDownloads, non-terminal updates MUST be rejected.
			nodeRT.mu.Lock()
			for _, nonTerm := range []string{"queued", "preparing", "downloading"} {
				if updated, _ := upsertNodeDownload(nodeRT, RemoteDownloadTask{TaskID: "completing-dl", State: nonTerm}); updated {
					rt.Fatalf("upsertNodeDownload overwrote completing download with %q", nonTerm)
				}
			}
			// Terminal task MUST never regress to another state or queued.
			if updated, _ := upsertNodeDownload(nodeRT, RemoteDownloadTask{TaskID: "term-dl", State: "downloading"}); updated {
				rt.Fatalf("upsertNodeDownload regressed terminal task")
			}
			nodeRT.mu.Unlock()

			// Test ingestRemoteDownload vs applyNodeDownloadList done gating on a fresh unseen task.
			viaList := rapid.Bool().Draw(rt, "viaList")
			freshID := "fresh-" + rapid.StringMatching(`[a-z0-9]{3,6}`).Draw(rt, "freshID")
			listPayload := []RemoteDownloadTask{}
			if viaList {
				listPayload = append(listPayload, RemoteDownloadTask{TaskID: freshID, State: "done"})
			} else {
				nm.ingestRemoteDownload("node-a", RemoteDownloadTask{TaskID: freshID, State: "done"})
			}

			nm.applyNodeDownloadList("node-a", listPayload, beforeFetchSeq, true)

			nodeRT.mu.Lock()
			// Because librarySyncPending > 0, ensureDownloadAssetRefresh MUST NOT queue a background refresh.
			if nodeRT.downloadRefreshQueued {
				rt.Fatalf("ensureDownloadAssetRefresh queued refresh while librarySyncPending > 0")
			}
			present := map[string]RemoteDownloadTask{}
			for _, d := range nodeRT.Downloads {
				present[d.TaskID] = d
			}
			if _, ok := present["stale-dl"]; ok {
				rt.Fatalf("stale unseen non-terminal download was not pruned")
			}
			for _, mustKeep := range []string{"term-dl", "completing-dl", "newer-dl"} {
				if _, ok := present[mustKeep]; !ok {
					rt.Fatalf("download %q was erroneously pruned", mustKeep)
				}
			}
			if d, ok := present[freshID]; ok && d.State == "done" {
				rt.Fatalf("unseen done task %q exposed before asset scan completed (viaList=%v)", freshID, viaList)
			}
			if _, queued := nodeRT.completingDownloads[freshID]; !queued {
				rt.Fatalf("unseen done task %q not queued in completingDownloads (viaList=%v)", freshID, viaList)
			}
			nodeRT.mu.Unlock()
		})
	})

	t.Run("fifo_min_scan_seq_commit_and_persist_rollback", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			failPersist := rapid.Bool().Draw(rt, "failPersist")
			nm, nodeRT, peer := newIsolatedNM(t, "node-b", failPersist)
			_, _, startBusID := nm.service.Bus.Subscribe()

			// Enqueue 2..4 completing downloads with distinct minScanSeq and duplicate re-enqueue with higher/lower seq.
			nTasks := rapid.IntRange(2, 4).Draw(rt, "nTasks")
			type queuedTask struct {
				id     string
				minSeq uint64
				order  int
			}
			queued := make([]queuedTask, 0, nTasks)
			nodeRT.mu.Lock()
			for i := 0; i < nTasks; i++ {
				tid := fmt.Sprintf("dl-%d", i)
				seqReq := uint64(rapid.IntRange(1, 3).Draw(rt, fmt.Sprintf("seq_%d", i)))
				enqueueRemoteDownloadDoneAtSeqLocked(nodeRT, RemoteDownloadTask{TaskID: tid, State: "done"}, seqReq)
				// Duplicate enqueue with larger minSeq MUST keep min(prev, new) and original FIFO order.
				enqueueRemoteDownloadDoneAtSeqLocked(nodeRT, RemoteDownloadTask{TaskID: tid, State: "done"}, seqReq+5)
				if got := nodeRT.completingDownloads[tid].minScanSeq; got != seqReq {
					nodeRT.mu.Unlock()
					rt.Fatalf("duplicate enqueue raised minScanSeq from %d to %d", seqReq, got)
				}
				queued = append(queued, queuedTask{id: tid, minSeq: seqReq, order: i})
			}
			origRec := nm.records["node-b"]
			nodeRT.mu.Unlock()

			// Run 3 refreshes sharing the EXACT same coarse timestamp (tests monotonic scan seq too!).
			coarseTS := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
			for step := 1; step <= 3; step++ {
				snapJSON := json.RawMessage(fmt.Sprintf(`{"definition":"asset-scan.v1","roots":[],"models":[],"engines":[],"model_requests_sent":0,"total_model_bytes":%d}`, step*100))
				peer.setResponse(remote.MethodNodeAssetsScan, map[string]any{"snapshot": snapJSON})
				_, apiErr := nm.refreshNodeAssetsAt(context.Background(), "node-b", false, coarseTS)
				if failPersist {
					if apiErr == nil {
						rt.Fatalf("expected persist error when persistLocked fails")
					}
					nodeRT.mu.Lock()
					applied := nodeRT.appliedAssetsSeq
					pending := len(nodeRT.completingDownloads)
					nodeRT.mu.Unlock()
					nm.mu.RLock()
					recAfter := nm.records["node-b"]
					nm.mu.RUnlock()
					if applied != 0 || pending != nTasks || !reflect.DeepEqual(recAfter, origRec) {
						rt.Fatalf("persist failure did not rollback cleanly: applied=%d pending=%d", applied, pending)
					}
					return
				}
				if apiErr != nil {
					rt.Fatalf("refreshNodeAssetsAt step %d failed: %+v", step, apiErr)
				}
				nodeRT.mu.Lock()
				if nodeRT.appliedAssetsSeq != uint64(step) {
					rt.Fatalf("appliedAssetsSeq = %d, want %d", nodeRT.appliedAssetsSeq, step)
				}
				// Verify no completing task with minScanSeq <= appliedAssetsSeq remains uncommitted.
				for id, entry := range nodeRT.completingDownloads {
					if entry.minScanSeq <= nodeRT.appliedAssetsSeq {
						rt.Fatalf("task %s with minScanSeq=%d not committed at applied=%d", id, entry.minScanSeq, nodeRT.appliedAssetsSeq)
					}
				}
				nodeRT.mu.Unlock()
			}

			// Verify published node.download.updated events are strictly in FIFO enqueue order for equal-minSeq batches.
			events, _, _ := nm.service.Bus.After(startBusID)
			var committedIDs []string
			for _, ev := range events {
				if ev.Type == "node.download.updated" {
					var payload struct {
						Download RemoteDownloadTask `json:"download"`
					}
					if json.Unmarshal(ev.Data, &payload) == nil && payload.Download.State == "done" {
						committedIDs = append(committedIDs, payload.Download.TaskID)
					}
				}
			}
			// Expected exact commit order: sorted by (minSeq, enqueueOrder).
			slices.SortFunc(queued, func(a, b queuedTask) int {
				if a.minSeq != b.minSeq {
					if a.minSeq < b.minSeq {
						return -1
					}
					return 1
				}
				return a.order - b.order
			})
			wantIDs := make([]string, len(queued))
			for i, q := range queued {
				wantIDs[i] = q.id
			}
			if !reflect.DeepEqual(committedIDs, wantIDs) {
				rt.Fatalf("committed done order = %v, want FIFO %v", committedIDs, wantIDs)
			}

			// Monotonic scan seq: a slower earlier scan (lower scanSeq) MUST NOT overwrite a newer applied snapshot
			// even when sharing the exact same coarse timestamp.
			nodeRT.mu.Lock()
			latestSnap := append(json.RawMessage(nil), nodeRT.AssetsSnapshot.Snapshot...)
			// Simulate an earlier scan by temporarily rewinding assetsScanSeq below appliedAssetsSeq.
			savedScanSeq := nodeRT.assetsScanSeq
			nodeRT.assetsScanSeq = 0
			nodeRT.mu.Unlock()
			peer.setResponse(remote.MethodNodeAssetsScan, map[string]any{
				"snapshot": json.RawMessage(`{"definition":"asset-scan.v1","roots":[],"models":[],"engines":[],"model_requests_sent":0,"total_model_bytes":999999}`),
			})
			_, _ = nm.refreshNodeAssetsAt(context.Background(), "node-b", false, coarseTS)
			nodeRT.mu.Lock()
			afterStaleSnap := append(json.RawMessage(nil), nodeRT.AssetsSnapshot.Snapshot...)
			nodeRT.assetsScanSeq = savedScanSeq
			nodeRT.mu.Unlock()
			if string(afterStaleSnap) != string(latestSnap) {
				rt.Fatalf("stale scan with lower scanSeq overwrote AssetsSnapshot: %s -> %s", latestSnap, afterStaleSnap)
			}
		})
	})
}

// TestPropPolystrataModelDedupSplitShardsAndMetadata covers INF-SBE-b27c30b1-01.
func TestPropPolystrataModelDedupSplitShardsAndMetadata(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		dataDir := filepath.Join(root, "ps-data")
		outsideDir := filepath.Join(root, "outside")
		mustMkdir(t, dataDir, outsideDir)
		canonDataDir, _ := canonical(dataDir)
		canonOutside, _ := canonical(outsideDir)

		// 1. deduplicatePolystrataModels removes covered gguf inside dataDirs, preserves strata_pack & uncovered, is idempotent.
		coveredGGUF := filepath.Join(canonDataDir, "covered.gguf")
		uncoveredInside := filepath.Join(canonDataDir, "other.gguf")
		outsideGGUF := filepath.Join(canonOutside, "ext.gguf")
		packCfg := filepath.Join(canonDataDir, "strata-a.json")

		scope := polystrataDedupeScope{
			dataDirs:     []string{canonDataDir},
			coveredFiles: map[string]bool{coveredGGUF: true},
		}
		entries := []registryEntry{
			{path: coveredGGUF, model: ModelAsset{Format: "gguf"}},
			{path: uncoveredInside, model: ModelAsset{Format: "gguf"}},
			{path: outsideGGUF, model: ModelAsset{Format: "gguf"}},
			{path: packCfg, model: ModelAsset{Format: "strata_pack"}},
		}
		perm := rapid.Permutation(entries).Draw(rt, "entriesPerm")
		once := deduplicatePolystrataModels(perm, scope)
		twice := deduplicatePolystrataModels(once, scope)
		if !reflect.DeepEqual(once, twice) {
			rt.Fatalf("deduplicatePolystrataModels is not idempotent")
		}
		for _, e := range once {
			if e.path == coveredGGUF {
				rt.Fatalf("covered GGUF %s was not deduplicated", coveredGGUF)
			}
		}
		if len(once) != 3 {
			rt.Fatalf("expected 3 surviving entries, got %d", len(once))
		}

		// 2. expandSplitGGUFShards strict validation: complete vs missing vs symlink vs total > 256.
		splitDir := filepath.Join(root, "shards")
		mustMkdir(t, splitDir)
		mode := rapid.SampledFrom([]string{"complete", "missing", "symlink", "over256"}).Draw(rt, "shardMode")
		if mode == "over256" {
			p := filepath.Join(splitDir, "big-00001-of-00257.gguf")
			mustWriteFile(t, p, []byte("x"), 0o600)
			if _, ok := expandSplitGGUFShards(p); ok {
				rt.Fatalf("expandSplitGGUFShards accepted total=257 > 256")
			}
		} else {
			tot := rapid.IntRange(2, 5).Draw(rt, "tot")
			defectIdx := rapid.IntRange(1, tot).Draw(rt, "defectIdx")
			var expectedTotal int64
			for i := 1; i <= tot; i++ {
				sp := filepath.Join(splitDir, fmt.Sprintf("m-%05d-of-%05d.gguf", i, tot))
				if mode == "missing" && i == defectIdx && i != 1 {
					continue
				}
				if mode == "symlink" && i == defectIdx {
					target := filepath.Join(root, "real.gguf")
					mustWriteFile(t, target, []byte("sym"), 0o600)
					if err := os.Symlink(target, sp); err != nil {
						rt.Fatalf("symlink shard: %v", err)
					}
					continue
				}
				sz := int64(10 + i*7)
				mustWriteFile(t, sp, make([]byte, sz), 0o600)
				expectedTotal += sz
			}
			primary := filepath.Join(splitDir, fmt.Sprintf("m-00001-of-%05d.gguf", tot))
			if mode == "missing" && defectIdx == 1 {
				_ = os.Remove(primary)
			}
			gotShards, ok := expandSplitGGUFShards(primary)
			if mode == "complete" {
				if !ok || len(gotShards) != tot {
					rt.Fatalf("complete split shards failed: len=%d ok=%v", len(gotShards), ok)
				}
				var sum int64
				for _, sh := range gotShards {
					sum += sh.size
				}
				if sum != expectedTotal {
					rt.Fatalf("shard byte sum = %d, want %d", sum, expectedTotal)
				}
			} else if ok {
				rt.Fatalf("expandSplitGGUFShards(%s) unexpectedly returned ok=true", mode)
			}
		}

		// 3. parsePolystrataContextLength & extractAllStrataArgValues & polystrataConfigDisplayName.
		argCtx := rapid.SampledFrom([]string{"", "0", "-4096", "abc", "8192", "32768"}).Draw(rt, "argCtx")
		useEq := rapid.Bool().Draw(rt, "useEq")
		var args []string
		if argCtx != "" {
			if useEq {
				args = []string{"--max-context=" + argCtx}
			} else {
				args = []string{"--max-context", argCtx}
			}
		}
		var cfgCtx *int64
		if rapid.Bool().Draw(rt, "hasCfgCtx") {
			v := rapid.SampledFrom([]int64{-1, 0, 4096, 16384}).Draw(rt, "cfgCtxVal")
			cfgCtx = &v
		}
		gotCtx := parsePolystrataContextLength(args, cfgCtx)
		if gotCtx != nil && *gotCtx <= 0 {
			rt.Fatalf("parsePolystrataContextLength returned non-positive %d", *gotCtx)
		}
		if argCtx == "8192" || argCtx == "32768" {
			want := int64(8192)
			if argCtx == "32768" {
				want = 32768
			}
			if gotCtx == nil || *gotCtx != want {
				rt.Fatalf("expected arg --max-context=%d to take precedence, got %v", want, gotCtx)
			}
		} else if cfgCtx != nil && *cfgCtx > 0 {
			if gotCtx == nil || *gotCtx != *cfgCtx {
				rt.Fatalf("expected cfgContext=%d fallback, got %v", *cfgCtx, gotCtx)
			}
		} else if gotCtx != nil {
			rt.Fatalf("expected nil context length, got %d", *gotCtx)
		}

		dn := polystrataConfigDisplayName(
			rapid.SampledFrom([]string{"", "  ", "  My   Model \t 4B  "}).Draw(rt, "dn"),
			rapid.SampledFrom([]string{"", " ", "fallback-model"}).Draw(rt, "mn"),
			"/tmp/strata-demo.json",
		)
		if strings.TrimSpace(dn) == "" || strings.Contains(dn, "  ") {
			rt.Fatalf("polystrataConfigDisplayName returned invalid %q", dn)
		}
	})
}

// TestPropPolystrataMemoryArgsProbeAndAuxGGUF covers INF-SUI2-8da75bd5-02.
func TestPropPolystrataMemoryArgsProbeAndAuxGGUF(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := t.TempDir()
		mainFile := filepath.Join(root, "weights.gguf")
		pleFile := filepath.Join(root, "qwen-ple-q4.gguf")
		mtpDir := filepath.Join(root, "mtp")
		mtpRT := filepath.Join(mtpDir, "rt")
		mustMkdir(t, mtpRT)
		mustWriteFile(t, filepath.Join(mtpDir, "mtp-manifest.json"), []byte("{}"), 0o600)
		mtpGGUF := filepath.Join(mtpDir, "mtp-head.gguf")

		mainSz := rapid.Int64Range(100, 10000).Draw(rt, "mainSz")
		pleSz := rapid.Int64Range(100, 10000).Draw(rt, "pleSz")
		mtpSz := rapid.Int64Range(100, 10000).Draw(rt, "mtpSz")
		mustWriteFile(t, mainFile, make([]byte, mainSz), 0o600)
		mustWriteFile(t, pleFile, make([]byte, pleSz), 0o600)
		mustWriteFile(t, mtpGGUF, make([]byte, mtpSz), 0o600)

		canonMain, canonPLE, canonMTP := cleanOrCanonical(mainFile), cleanOrCanonical(pleFile), cleanOrCanonical(mtpGGUF)
		canonRT, canonMTPDir := cleanOrCanonical(mtpRT), cleanOrCanonical(mtpDir)
		if got := expandPolystrataAssetDir(canonRT); got != canonMTPDir {
			rt.Fatalf("expandPolystrataAssetDir(%q) = %q, want %q", canonRT, got, canonMTPDir)
		}

		// 1. Adding PLE/MTP auxiliary GGUFs never increases resident bytes, and 0 <= resident <= total.
		args := []string{"--model", canonMain, "--ple-gguf", canonPLE, "--mtp", canonRT}
		baseFiles := []assetFileSize{{path: canonMain, size: mainSz}}
		withAuxFiles := []assetFileSize{
			{path: canonMain, size: mainSz},
			{path: canonPLE, size: pleSz},
			{path: canonMTP, size: mtpSz},
		}
		resBase := estimatePolystrataResidentBytes(args, []string{root}, baseFiles, mainSz)
		resAux := estimatePolystrataResidentBytes(args, []string{root}, withAuxFiles, mainSz+pleSz+mtpSz)
		if resBase < 0 || resBase > mainSz || resAux < 0 || resAux > mainSz+pleSz+mtpSz || resAux > resBase {
			rt.Fatalf("resident bytes invariant violated: base=%d aux=%d main=%d", resBase, resAux, mainSz)
		}
		if !platforms.IsPolystrataAuxiliaryGGUF(mtpGGUF) ||
			!platforms.IsPolystrataAuxiliaryGGUF(filepath.Join(root, "polystrata-data", "packs", "ple.gguf")) ||
			!platforms.IsPolystrataAuxiliaryGGUF(filepath.Join(root, "polystrata-data", "mtp-v2", "draft.gguf")) ||
			platforms.IsPolystrataAuxiliaryGGUF(mainFile) {
			rt.Fatalf("IsPolystrataAuxiliaryGGUF misclassified auxiliary vs primary GGUF")
		}
		ma := ModelAsset{SizeBytes: ptr(mainSz + pleSz), ResidentBytes: ptr(resAux)}
		if eff := ma.EffectiveMemoryBytes(); eff == nil || *eff != resAux {
			rt.Fatalf("EffectiveMemoryBytes = %v, want %d", eff, resAux)
		}

		// 2. applyStandaloneArgs never injects llama flags onto non-llama families.
		family := rapid.SampledFrom([]string{"", "llama-cpp", "polystrata", "strata", "vllm", "mlx-lm", "omlx"}).Draw(rt, "family")
		gpuLayers := rapid.IntRange(0, 99).Draw(rt, "gpuLayers")
		threads := rapid.IntRange(1, 32).Draw(rt, "threads")
		out := applyStandaloneArgs(Startup{Family: family, Args: []string{"--port", "8080"}}, StandaloneStartRequest{
			Engine: "e", Model: "m", GPULayers: &gpuLayers, Threads: &threads,
		})
		hasLlamaFlag := slices.ContainsFunc(out.Args, func(a string) bool {
			return a == "--n-gpu-layers" || a == "-ngl" || a == "--threads" || a == "-t"
		})
		if startupSupportsLlamaFlags(family) != hasLlamaFlag {
			rt.Fatalf("family=%q supportsLlama=%v but hasLlamaFlag=%v (args=%v)", family, startupSupportsLlamaFlags(family), hasLlamaFlag, out.Args)
		}

		// 3. extractEndpointReply strict fallback order & <= 161 rune truncation with '…'.
		genText := func(label string) string {
			kind := rapid.IntRange(0, 3).Draw(rt, label)
			switch kind {
			case 0:
				return ""
			case 1:
				return "   "
			case 2:
				return strings.Repeat("中", rapid.IntRange(1, 10).Draw(rt, label+"_short"))
			default:
				return strings.Repeat("🚀", rapid.IntRange(161, 240).Draw(rt, label+"_long"))
			}
		}
		content := genText("content")
		textField := genText("text")
		reasoningContent := genText("reasoningContent")
		reasoning := genText("reasoning")

		payload, _ := json.Marshal(map[string]any{
			"choices": []map[string]any{{
				"text": textField,
				"message": map[string]any{
					"content":           content,
					"reasoning_content": reasoningContent,
					"reasoning":         reasoning,
				},
			}},
		})
		reply := extractEndpointReply(payload)
		if !utf8.ValidString(reply) {
			rt.Fatalf("extractEndpointReply produced invalid UTF-8")
		}
		if rc := utf8.RuneCountInString(reply); rc > 161 {
			rt.Fatalf("extractEndpointReply rune count %d > 161", rc)
		}
		var wantSrc string
		for _, cand := range []string{content, textField, reasoningContent, reasoning} {
			if tr := strings.TrimSpace(cand); tr != "" {
				wantSrc = tr
				break
			}
		}
		if wantSrc == "" {
			if reply != "" {
				rt.Fatalf("expected empty reply, got %q", reply)
			}
		} else if runes := []rune(wantSrc); len(runes) > 160 {
			want := string(runes[:160]) + "…"
			if reply != want {
				rt.Fatalf("truncated reply mismatch: got len=%d want len=%d", utf8.RuneCountInString(reply), utf8.RuneCountInString(want))
			}
		} else if reply != wantSrc {
			rt.Fatalf("reply = %q, want %q", reply, wantSrc)
		}
	})
}
