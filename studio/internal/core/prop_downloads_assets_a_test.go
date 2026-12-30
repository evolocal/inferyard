package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"

	"inferyard/internal/engines"
	"inferyard/internal/platforms"
	"inferyard/internal/provisioning"
	"inferyard/studio/internal/inferyard"

	"pgregory.net/rapid"
)

func propDAMkdir(t *testing.T, dirs ...string) {
	t.Helper()
	for _, d := range dirs {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

func propDAWriteJSON(t *testing.T, path string, v any) {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	mustWriteFile(t, path, raw, 0o600)
}

func propDANewService(t *testing.T, ws string) *Service {
	t.Helper()
	return newTestService(t, ws)
}

func TestPropAssetDeleteAtomicityAndGuards(t *testing.T) {
	restoreScan := swapHook(&scanAssets, func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		return &platforms.AssetScanExecution{
			ExitCode:     0,
			Status:       "scanned",
			Completeness: "complete",
			Result: &platforms.AssetScan{
				Definition: inferyard.AssetScanDefinition,
				Roots:      []inferyard.ScannedRoot{},
				Models:     []inferyard.ScannedModel{},
				Engines:    []inferyard.ScannedEngine{},
			},
		}, nil
	})
	t.Cleanup(restoreScan)

	ws := t.TempDir()
	s := propDANewService(t, ws)
	modelsRoot := filepath.Join(ws, "models")
	enginesRoot := filepath.Join(ws, "engines")
	propDAMkdir(t, modelsRoot, enginesRoot)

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
			propDAMkdir(t, dir)
			createdDir = dir
			p := filepath.Join(dir, "model-"+iter+".gguf")
			mustWriteFile(t, p, []byte("gguf-payload-"+iter), 0o600)
			name, assetPath = "model-"+iter, p
			targetPath = cleanOrCanonical(dir)
			checkExist = []string{p}
		case "split_gguf":
			kind = "model"
			dir := filepath.Join(modelsRoot, "split-"+iter)
			propDAMkdir(t, dir)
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
			propDAMkdir(t, dir)
			createdDir = dir
			bin := filepath.Join(dir, "llama-server")
			mustWriteFile(t, bin, []byte("#!/bin/sh\n"), 0o755)
			name, assetPath = "eng-"+iter, bin
			targetPath = cleanOrCanonical(dir)
			checkExist = []string{bin}
		}
		defer func() { _ = os.RemoveAll(createdDir) }()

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
			expectedFP, _ = standardAssetDeleteSummary(kind, targetPath)
		}

		switch mode {
		case "busy":
			s.mu.Lock()
			s.activeSweep = "sweep-" + iter
			s.mu.Unlock()
			err := s.DeleteManagedAssetVerified(kind, name, targetPath, expectedFP)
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
			err := s.DeleteManagedAssetVerified(kind, name, filepath.Join(ws, "wrong-"+iter), expectedFP)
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
			err := s.DeleteManagedAssetVerified(kind, name, targetPath, strings.Repeat("0", 64))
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
			var wg sync.WaitGroup
			errs := make([]*ApiError, 2)
			for i := 0; i < 2; i++ {
				i := i
				wg.Go(func() {
					errs[i] = s.DeleteManagedAssetVerified(kind, name, targetPath, expectedFP)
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

func TestPropDownloadEngineSealsCommitBeforeReplacingOldEngine(t *testing.T) {
	restoreCheck := SetTestCheckEngine(func(context.Context, engines.CheckOptions) (*engines.CheckExecution, error) {
		return &engines.CheckExecution{ExitCode: 0}, nil
	})
	t.Cleanup(restoreCheck)
	restoreScan := swapHook(&scanAssets, func(context.Context, platforms.ScanAssetsOptions) (*platforms.AssetScanExecution, error) {
		return &platforms.AssetScanExecution{
			ExitCode:     0,
			Status:       "scanned",
			Completeness: "complete",
			Result: &platforms.AssetScan{
				Definition: inferyard.AssetScanDefinition,
				Roots:      []inferyard.ScannedRoot{},
				Models:     []inferyard.ScannedModel{},
				Engines:    []inferyard.ScannedEngine{},
			},
		}, nil
	})
	t.Cleanup(restoreScan)

	ws := t.TempDir()
	s := propDANewService(t, ws)
	enginesRoot := filepath.Join(ws, "engines")
	propDAMkdir(t, enginesRoot)

	rapid.Check(t, func(rt *rapid.T) {
		iter := rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "iter")
		mode := rapid.SampledFrom([]string{"cancel_ctx_before_seal", "supersede_state_before_seal", "succeed_and_replace"}).Draw(rt, "mode")

		oldDir := filepath.Join(enginesRoot, "old-eng-"+iter)
		newDir := filepath.Join(enginesRoot, "new-eng-"+iter)
		propDAMkdir(t, oldDir, newDir)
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
		var evWake <-chan struct{}
		var unsub func()
		var seq uint64
		if mode == "succeed_and_replace" {
			evWake, unsub, seq = s.Bus.Subscribe()
		}
		s.downloadEngine(ctx, d)
		restore()
		if evWake != nil {
			for done := false; !done; {
				evs, _, next := s.Bus.After(seq)
				seq = next
				for _, ev := range evs {
					if ev.Type == "engine.updates" {
						done = true
						break
					}
				}
				if !done {
					<-evWake
				}
			}
			unsub()
		}
		s.postSetupWG.Wait()
		s.execWG.Wait()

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
