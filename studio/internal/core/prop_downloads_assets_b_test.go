package core

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"inferyard/internal/provisioning"

	"pgregory.net/rapid"
)

func TestPropStrataPolystrataMutualExclusionAndSafeResume(t *testing.T) {
	const srcURL = "https://example.org/runtime.zip"
	shaA := strings.Repeat("a", 64)
	shaB := strings.Repeat("b", 64)

	t.Run("same_engine_mutex_and_cross_engine_independence", func(t *testing.T) {
		release := make(chan struct{})
		entered := make(chan struct{}, 1)
		var inFlight sync.WaitGroup
		t.Cleanup(SetTestPreparePolystrata(func(ctx context.Context, _ provisioning.PolystrataPrepareOptions) (map[string]any, error) {
			inFlight.Add(1)
			defer inFlight.Done()
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, context.Canceled
		}))
		t.Cleanup(swapHook(&prepareStrata, func(ctx context.Context, _ provisioning.StrataPrepareOptions) (map[string]any, error) {
			select {
			case <-release:
			case <-ctx.Done():
			}
			return nil, context.Canceled
		}))

		ws := t.TempDir()
		s := propDANewService(t, ws)
		t.Cleanup(func() {
			close(release)
			inFlight.Wait()
		})
		_, root, apiErr := s.prepareDownloadEnv(ManagedStrataInstallMode)
		if apiErr != nil {
			t.Fatalf("prepareDownloadEnv: %+v", apiErr)
		}
		activeDir := filepath.Join(root, "strata-active")
		propDAMkdir(t, activeDir)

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

			_, errDiffStrata := s.CreateStrataSetup(StrataSetupRequest{
				TerminalURL: srcURL, TerminalSHA256: otherSHA, FeedURL: srcURL, OutName: "strata-other",
			}, nil)
			if errDiffStrata == nil || errDiffStrata.Code != "conflict" || errDiffStrata.Details["reason"] != "strata_setup_active" {
				rt.Fatalf("different Strata setup err=%+v, want conflict/strata_setup_active", errDiffStrata)
			}

			reusedStrata, errSameStrata := s.CreateStrataSetup(activeStrata, nil)
			if errSameStrata != nil || reusedStrata.TaskId != "strata-active-1" {
				rt.Fatalf("identical Strata setup = (%+v, %+v), want reused strata-active-1", reusedStrata, errSameStrata)
			}

			polyTask, errPoly := s.createPolystrataSetupWithRetry(PolystrataSetupRequest{
				EngineOnly: true, PrebuiltSource: srcURL, PrebuiltSHA256: shaA,
			}, "", nil, nil, nil)
			if errPoly != nil || polyTask.TaskId == "" || polyTask.Kind != "polystrata" {
				rt.Fatalf("independent PolyStrata setup = (%+v, %+v), want active polystrata task", polyTask, errPoly)
			}
			<-entered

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
		var hookMu sync.Mutex
		var hookEntered chan context.Context
		t.Cleanup(swapHook(&prepareStrata, func(c context.Context, _ provisioning.StrataPrepareOptions) (map[string]any, error) {
			hookMu.Lock()
			ch := hookEntered
			hookMu.Unlock()
			if ch != nil {
				select {
				case ch <- c:
				default:
				}
			}
			return nil, context.Canceled
		}))

		rapid.Check(t, func(rt *rapid.T) {
			base := t.TempDir()
			ws := filepath.Join(base, "ws")
			root := filepath.Join(ws, "engines")
			outside := filepath.Join(base, "outside")
			propDAMkdir(t, root, outside)

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := &Service{
				ctx:      ctx,
				Bus:      NewEventBus(),
				settings: UserSettings{WorkspaceRoot: ptr(ws)},
			}
			prevName := "strata-retry-" + rapid.StringMatching(`[a-z0-9]{3,6}`).Draw(rt, "prevName")
			prevDir := filepath.Join(root, prevName)
			propDAMkdir(t, prevDir)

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
				propDAMkdir(t, retryDir)
			}
			if badDirContent {
				mustWriteFile(t, filepath.Join(retryDir, "already-extracted.bin"), []byte("x"), 0o600)
			} else {
				mustWriteFile(t, filepath.Join(retryDir, "archive.part"), []byte("partial"), 0o600)
			}

			s.downloads = append(s.downloads, &downloadEntry{
				Task: DownloadTask{TaskId: "old-1", Kind: ManagedStrataInstallMode, State: "failed", OutDir: retryDir, OutName: prevName},
			})
			if hasActiveWriter {
				s.downloads = append(s.downloads, &downloadEntry{
					Task: DownloadTask{TaskId: "w1", Kind: "engine", State: "downloading", OutDir: retryDir},
				})
			}
			if hasDoneTask {
				s.downloads = append(s.downloads, &downloadEntry{
					Task: DownloadTask{TaskId: "d1", Kind: ManagedStrataInstallMode, State: "done", OutDir: retryDir},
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

			req := StrataSetupRequest{TerminalURL: srcURL, TerminalSHA256: shaB, FeedURL: srcURL}
			retry := &downloadRetrySpec{retryOf: "old-1", prevOutDir: retryDir, prevOutName: retryName}
			entered := make(chan context.Context, 1)
			hookMu.Lock()
			hookEntered = entered
			hookMu.Unlock()
			snap, apiErr := s.createStrataSetup(req, nil, retry)
			if apiErr != nil {
				rt.Fatalf("createStrataSetup unexpected error: %+v", apiErr)
			}
			var created *downloadEntry
			s.mu.Lock()
			for _, d := range s.downloads {
				if d.Task.TaskId == snap.TaskId {
					created = d
					break
				}
			}
			s.mu.Unlock()
			if created == nil {
				rt.Fatalf("created download entry %q not registered", snap.TaskId)
			}
			resume := created.resume
			taskCtx := <-entered
			<-taskCtx.Done()
			cancel()
			s.execWG.Wait()

			wantResume := !outsidePrev && !hasActiveWriter && !hasDoneTask && !engineInUse && !badDirContent && !mismatchName && !invalidPrevName
			if resume != wantResume {
				rt.Fatalf("resume=%v, want %v (outside=%v writer=%v done=%v inUse=%v badContent=%v mismatch=%v invalidName=%v)",
					resume, wantResume, outsidePrev, hasActiveWriter, hasDoneTask, engineInUse, badDirContent, mismatchName, invalidPrevName)
			}
			if resume {
				if snap.OutName != prevName || !sameFileOrPath(snap.OutDir, prevDir) {
					rt.Fatalf("resumed output (%q, %q) != (%q, %q)", snap.OutName, snap.OutDir, prevName, prevDir)
				}
			}
		})
	})
}

func TestPropCleanRemoteReportCacheSymlinksAndLock(t *testing.T) {
	states := []string{"absent", "regular_dir", "regular_file", "symlink_to_dir"}

	rapid.Check(t, func(rt *rapid.T) {
		base := t.TempDir()
		ws := filepath.Join(base, "ws")
		propDAMkdir(t, ws)
		s := &Service{
			Bus:          NewEventBus(),
			settingsPath: filepath.Join(base, "cfg", "settings.json"),
			settings:     UserSettings{WorkspaceRoot: ptr(ws)},
		}
		defer s.dbs.studio.close(true)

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
		propDAMkdir(t, outsideTarget)
		victimFile := filepath.Join(outsideTarget, "keep.txt")
		mustWriteFile(t, victimFile, []byte("precious"), 0o600)

		switch rootState {
		case "regular_dir":
			propDAMkdir(t, root)
		case "regular_file":
			propDAMkdir(t, filepath.Dir(root))
			mustWriteFile(t, root, []byte("not-a-dir"), 0o600)
		case "symlink_to_dir":
			propDAMkdir(t, filepath.Dir(root))
			if err := os.Symlink(outsideTarget, root); err != nil {
				rt.Fatalf("symlink root: %v", err)
			}
		}

		target := root
		if nodeID != "" && rootState == "regular_dir" {
			target = filepath.Join(root, nodeID)
			switch targetState {
			case "regular_dir":
				propDAMkdir(t, target)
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

type propDADownloadRetryMachine struct {
	s       *Service
	nextSeq int
	allIDs  []string
}

func (m *propDADownloadRetryMachine) Init(_ *rapid.T) {
	m.s = &Service{Bus: NewEventBus()}
	m.nextSeq = 1
	m.allIDs = nil
}

func (m *propDADownloadRetryMachine) SeedEntry(rt *rapid.T) {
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

func (m *propDADownloadRetryMachine) MutateState(rt *rapid.T) {
	if len(m.s.downloads) == 0 {
		return
	}
	idx := rapid.IntRange(0, len(m.s.downloads)-1).Draw(rt, "idx")
	nextState := rapid.SampledFrom([]string{"downloading", "failed", "cancelled", "done"}).Draw(rt, "nextState")
	m.s.mu.Lock()
	m.s.downloads[idx].Task.State = nextState
	m.s.mu.Unlock()
}

func (m *propDADownloadRetryMachine) AttemptRetry(rt *rapid.T) {
	var targetID string
	if len(m.allIDs) > 0 && rapid.Bool().Draw(rt, "knownID") {
		targetID = rapid.SampledFrom(m.allIDs).Draw(rt, "targetID")
	} else {
		targetID = "missing-id"
	}

	m.s.mu.Lock()
	defer m.s.mu.Unlock()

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

func (m *propDADownloadRetryMachine) Check(rt *rapid.T) {
	m.s.mu.Lock()
	defer m.s.mu.Unlock()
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

func TestPropDownloadRetryStateMachine(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		m := &propDADownloadRetryMachine{}
		m.Init(rt)
		rt.Repeat(rapid.StateMachineActions(m))
	})
}
