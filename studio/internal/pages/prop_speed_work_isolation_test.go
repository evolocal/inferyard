package pages

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"pgregory.net/rapid"
)

// INF-696-studio-pages-01: openSpeed guards missing IDs, startSpeed guards remoteView, preserveSpeedResult/syncSpeedTasks preserve cached results & speedPartial.
func TestPropSpeedGuardsAndPartialResultPreservation(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		origPage := rapid.SampledFrom([]string{"benchmarks", "reports", "models", "overview"}).Draw(rt, "origPage")
		reqID := rapid.SampledFrom([]string{"cs-missing", "cs-other", ""}).Draw(rt, "reqID")
		prevStage := rapid.SampledFrom([]speedStage{speedPartial, speedDone, speedMeasuring, speedFailed}).Draw(rt, "prevStage")
		nextStage := rapid.SampledFrom([]speedStage{speedDone, speedMeasuring, speedFailed, speedCancelled}).Draw(rt, "nextStage")
		sameID := rapid.Bool().Draw(rt, "sameID")
		hasPrevRes := rapid.Bool().Draw(rt, "hasPrevRes")

		// 1. openSpeed with non-existent ID leaves s.selected & s.openedReport untouched.
		s := readyState(origPage)
		origRep := &reportViewState{reference: "rep-keep"}
		s.openedReport = origRep
		s.service = &core.Service{}
		s.ensureSpeedWorkspace().history = []*speedTask{{id: "cs-1"}, {id: "cs-2"}}
		s.openSpeed(reqID)
		if s.selected != origPage || s.openedReport != origRep {
			rt.Fatalf("openSpeed(%q) mutated page/report: page=%q report=%v", reqID, s.selected, s.openedReport == origRep)
		}

		// 2. startSpeed in remoteView is a strict no-op.
		sr, _ := newRemoteTargetTestState()
		sr.nodes.activeID = "node-a"
		sr.ensureSpeedWorkspace().context = inferyard.ContextSpeed64K
		sr.busy = false
		sr.startSpeed()
		if sr.busy {
			rt.Fatalf("startSpeed launched work while in remoteView")
		}

		// 3. preserveSpeedResult preserves cached result/samples/summary when next.result==nil and never upgrades same-ID speedPartial -> speedDone.
		res := &inferyard.ContextSpeedResult{ReadState: "readable"}
		samples := []speedSample{{reason: "partial"}}
		summary := &speedSample{}
		prev := &speedTask{id: "cs-1", stage: prevStage}
		if hasPrevRes {
			prev.result, prev.samples, prev.summary = res, samples, summary
		}
		next := &speedTask{id: pick(sameID, "cs-1", "cs-2"), stage: nextStage}
		preserveSpeedResult(prev, next)
		if hasPrevRes {
			if next.result != res || len(next.samples) != 1 || next.summary != summary {
				rt.Fatalf("preserveSpeedResult dropped cached result/samples/summary")
			}
		}
		if sameID && prevStage == speedPartial && nextStage == speedDone && next.stage != speedPartial {
			rt.Fatalf("preserveSpeedResult upgraded same-ID speedPartial to %v", next.stage)
		}

		// 4. syncSpeedTasks preserves partial result & stage on matching current ID.
		ss := readyState("benchmarks")
		w := ss.ensureSpeedWorkspace()
		w.current = &speedTask{id: "cs-sync", stage: speedPartial, result: res, samples: samples, summary: summary}
		ss.syncSpeedTasks([]core.RunTask{{
			TaskId:       "cs-sync",
			Kind:         "context_speed",
			State:        "done",
			ContextSpeed: &core.ContextSpeedTask{Model: "m", Engine: "e", Context: 65536, Stage: "done"},
		}})
		if w.current == nil || w.current.result != res || w.current.stage != speedPartial {
			rt.Fatalf("syncSpeedTasks dropped partial result/stage: %+v", w.current)
		}
	})
}

// INF-CORE-bbdc202f-02: speedFromTask preserves stoppedPhase for every active pre-terminal phase transitioning to failed/cancelled.
func TestPropContextSpeedFailedOrCancelledPreservesStoppedPhase(t *testing.T) {
	preTerminalWire := []struct {
		wire  string
		stage speedStage
	}{
		{"queued", speedQueued},
		{"preparing", speedPreparing},
		{"binding", speedBinding},
		{"planning", speedPlanning},
		{"measuring", speedMeasuring},
		{"reading", speedReading},
	}

	rapid.Check(t, func(rt *rapid.T) {
		phase := rapid.SampledFrom(preTerminalWire).Draw(rt, "phase")
		termState := rapid.SampledFrom([]string{"failed", "cancelled"}).Draw(rt, "termState")

		got := speedFromTask(core.RunTask{
			TaskId: "cs-phase",
			Kind:   "context_speed",
			State:  termState,
			ContextSpeed: &core.ContextSpeedTask{
				Model:   "qwen3-8b",
				Engine:  "llama-cpp",
				Context: 65536,
				Stage:   phase.wire,
			},
		})
		wantStage := pick(termState == "failed", speedFailed, speedCancelled)
		if got.stage != wantStage {
			rt.Fatalf("stage=%v want=%v", got.stage, wantStage)
		}
		wantStopped := speedPhaseCurrent(phase.stage) + 1
		if got.stoppedPhase != wantStopped || got.stoppedPhase <= 0 {
			rt.Fatalf("wire=%q state=%q stoppedPhase=%d want=%d (phase=%d)",
				phase.wire, termState, got.stoppedPhase, wantStopped, speedPhaseCurrent(phase.stage))
		}
	})
}

// INF-SUI1-6064f4b2-62: localSpeedCurrent/activeSpeedCurrent node scoping and finishWorkOnTarget cross-node isolation.
func TestPropMultiNodeSpeedAndWorkCompletionIsolation(t *testing.T) {
	nodes := []string{core.LocalNodeID, "node-a", "node-b"}
	speedNodes := []string{"", "node-a", "node-b"}

	rapid.Check(t, func(rt *rapid.T) {
		activeNode := rapid.SampledFrom(nodes).Draw(rt, "activeNode")
		taskNode := rapid.SampledFrom(speedNodes).Draw(rt, "taskNode")
		hasTask := rapid.Bool().Draw(rt, "hasTask")

		s, _ := newRemoteTargetTestState()
		s.nodes.activeID = activeNode
		if hasTask {
			s.ensureSpeedWorkspace().current = &speedTask{id: "sp-iso", nodeID: taskNode, stage: speedMeasuring}
		}

		gotLocal := s.localSpeedCurrent()
		wantLocal := hasTask && taskNode == ""
		if (gotLocal != nil) != wantLocal {
			rt.Fatalf("localSpeedCurrent()=%v want=%v (hasTask=%v taskNode=%q)", gotLocal != nil, wantLocal, hasTask, taskNode)
		}

		gotActive := s.activeSpeedCurrent()
		wantActive := hasTask && ((activeNode == core.LocalNodeID && taskNode == "") || (activeNode != core.LocalNodeID && taskNode == activeNode))
		if (gotActive != nil) != wantActive {
			rt.Fatalf("activeSpeedCurrent()=%v want=%v (active=%q taskNode=%q)", gotActive != nil, wantActive, activeNode, taskNode)
		}

		// finishWorkOnTarget always clears busy/busyAction/pendingToast; never clobbers failure or enqueues toast on mismatched targetNode.
		targetNode := rapid.SampledFrom([]string{"", core.LocalNodeID, "node-a", "node-b"}).Draw(rt, "targetNode")
		withErr := rapid.Bool().Draw(rt, "withErr")
		origErr := core.Err("existing_err")
		s.busy, s.busyAction, s.pendingToast = true, "act", "old-toast"
		s.failure, s.failurePage = origErr, "overview"
		s.pendingToasts = nil

		var workErr *core.ApiError
		if withErr {
			workErr = core.Err("new_work_err")
		}
		s.finishWorkOnTarget("models", targetNode, "completed!", workErr)
		if s.busy || s.busyAction != "" || s.pendingToast != "" {
			rt.Fatalf("finishWorkOnTarget did not clear busy/busyAction/pendingToast")
		}
		mismatched := targetNode != "" && targetNode != s.activeNodeID()
		if mismatched {
			if s.failure != origErr || s.failurePage != "overview" || len(s.pendingToasts) != 0 {
				rt.Fatalf("mismatched finishWorkOnTarget(target=%q active=%q) leaked failure/toast: fail=%+v page=%q toasts=%d",
					targetNode, s.activeNodeID(), s.failure, s.failurePage, len(s.pendingToasts))
			}
		} else {
			if s.failure != workErr {
				rt.Fatalf("matching finishWorkOnTarget did not update s.failure: got %+v want %+v", s.failure, workErr)
			}
			if !withErr && len(s.pendingToasts) != 1 {
				rt.Fatalf("matching finishWorkOnTarget with message did not enqueue toast")
			}
		}
	})
}

// INF-SUI2-5499838f-24: newBenchmarkWithSelection synchronously clears speed.selected & speed.sweep.
func TestPropNewBenchmarkClearsSpeedModeSynchronously(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		sel := rapid.Bool().Draw(rt, "speedSelected")
		sw := rapid.Bool().Draw(rt, "speedSweep")
		alreadyPending := rapid.Bool().Draw(rt, "alreadyPending")

		s := readyState("benchmarks")
		w := s.ensureSpeedWorkspace()
		w.selected, w.sweep = sel, sw
		s.newTaskPending = alreadyPending
		s.benchmarksTab = benchmarksTabHistory
		s.historyDetailPath = "/tmp/old"

		s.newBenchmarkWithSelection("llama-cpp", "qwen3-8b")
		if w.selected || w.sweep {
			rt.Fatalf("newBenchmarkWithSelection did not synchronously clear speed mode: selected=%v sweep=%v", w.selected, w.sweep)
		}
		if s.benchmarksTab != benchmarksTabTasks || s.historyDetailPath != "" {
			rt.Fatalf("newBenchmarkWithSelection did not reset benchmarksTab/historyDetailPath")
		}
	})
}

// INF-SUI2-30b2b750-67: speedStartBlockReason returns "" iff ALL preconditions simultaneously hold.
func TestPropSpeedStartBlockReasonCompleteness(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		isLocalEng := rapid.Bool().Draw(rt, "isLocalEng")
		envMissing := rapid.Bool().Draw(rt, "envMissing")
		preflightOK := rapid.Bool().Draw(rt, "preflightOK")
		newPending := rapid.Bool().Draw(rt, "newPending")
		busy := rapid.Bool().Draw(rt, "busy")
		hasRunning := rapid.Bool().Draw(rt, "hasRunning")
		hasEng := rapid.Bool().Draw(rt, "hasEng")
		engState := rapid.SampledFrom([]string{"", "stopped", "orphaned", "starting"}).Draw(rt, "engState")
		eligState := rapid.SampledFrom([]string{core.EngineCheckEligible, core.EngineCheckChecking, core.EngineCheckIneligible, ""}).Draw(rt, "eligState")
		hasModel := rapid.Bool().Draw(rt, "hasModel")
		modelCompat := rapid.Bool().Draw(rt, "modelCompat")
		ctxShort := rapid.Bool().Draw(rt, "ctxShort")

		s := readyState("benchmarks")
		s.ensureSpeedWorkspace().context = inferyard.ContextSpeed64K
		if envMissing {
			s.ready.CLI.Status = "not_found"
		}
		if preflightOK {
			s.progress = &inferyard.WorkspaceProgress{NextAction: "prepare_candidate"}
			s.progress.DevicePreflight.Status = "ok"
			s.progress.DevicePreflight.Path = ptr("/w/pf.json")
		}
		s.newTaskPending = newPending
		s.busy = busy
		if hasRunning {
			s.tasks = []core.RunTask{{TaskId: "r-1", State: "running"}}
		}
		s.engineState = core.EngineState{State: engState}

		eng := core.EngineAsset{Name: "llama-1", Family: "llama-cpp", Kind: pick(isLocalEng, "local_installation", "binary")}
		ctxLen := int64(pick(ctxShort, 8192, 131072))
		mod := core.ModelAsset{
			Name:          "mod-1",
			Format:        pick(modelCompat, "gguf", "directory"),
			Available:     true,
			ContextLength: &ctxLen,
		}
		s.registry = core.Registry{Engines: []core.EngineAsset{eng}, Models: []core.ModelAsset{mod}}
		s.checks = core.EngineCheckOverview{
			Supported: true,
			Engines:   map[string]core.EngineEligibility{"llama-1": {State: eligState, Family: "llama-cpp", Reason: "cli_outdated"}},
		}
		if hasEng {
			s.engine = "llama-1"
		}
		if hasModel {
			s.model = "mod-1"
		}

		reason := s.speedStartBlockReason()
		allOK := !isLocalEng && !envMissing && preflightOK && !newPending && !busy && !hasRunning &&
			hasEng && engState != "orphaned" && !engineLocked(engState) &&
			eligState == core.EngineCheckEligible && hasModel && modelCompat && !ctxShort

		if allOK && reason != "" {
			rt.Fatalf("all preconditions satisfied yet speedStartBlockReason()=%q", reason)
		}
		if !allOK && reason == "" {
			rt.Fatalf("violated precondition returned empty speedStartBlockReason()")
		}
	})
}

// INF-SUI1-31b72b71-25: sameCandidatePath symmetry/normalization, invalid candidate guard, stopReasonBannerLine, and clean refresh recovery.
func TestPropInvalidCandidateStartGuardAndIncompleteStopReason(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := rapid.SampledFrom([]string{"/tmp/cand-a", "/tmp/cand-a/", "/tmp/cand-a/./sub/.."}).Draw(rt, "dir")
		candFile := filepath.Join(filepath.Clean(dir), "candidate.toml")
		otherDir := "/tmp/cand-b"

		// 1. sameCandidatePath symmetry, empty rejection, dir == dir/candidate.json equivalence.
		if sameCandidatePath("", dir) || sameCandidatePath("   ", candFile) {
			rt.Fatalf("sameCandidatePath returned true on empty/whitespace")
		}
		if !sameCandidatePath(dir, candFile) || !sameCandidatePath(candFile, dir) {
			rt.Fatalf("sameCandidatePath failed dir/candidate.json equivalence: %q vs %q", dir, candFile)
		}
		if sameCandidatePath(dir, otherDir) != sameCandidatePath(otherDir, dir) || sameCandidatePath(dir, otherDir) {
			rt.Fatalf("sameCandidatePath failed distinctness/symmetry")
		}

		// 2. managedEngineCandidate NEVER returns invalidated s.candidate or equivalent task.start.candidate.
		candInvalid := rapid.Bool().Draw(rt, "candInvalid")
		startSame := rapid.Bool().Draw(rt, "startSame")
		hasStart := rapid.Bool().Draw(rt, "hasStart")
		s := readyState("benchmarks")
		s.candidate = dir
		s.candidateInvalid = candInvalid
		if hasStart {
			s.task.start.candidate = pick(startSame, candFile, otherDir)
		}
		got := s.managedEngineCandidate()
		if candInvalid {
			if (!hasStart || startSame) && got != "" {
				rt.Fatalf("managedEngineCandidate returned invalid candidate %q", got)
			}
			if hasStart && !startSame && got != otherDir {
				rt.Fatalf("managedEngineCandidate dropped unrelated start candidate: got %q want %q", got, otherDir)
			}
		}

		// 3. stopReasonBannerLine returns non-empty iff code=="run_incomplete" && trimmed stop_reason != "".
		code := rapid.SampledFrom([]string{"run_incomplete", "cli_blocked", "network_error"}).Draw(rt, "code")
		stopReason := rapid.SampledFrom([]string{"", "   ", "memory_limit", "oom"}).Draw(rt, "stopReason")
		e := &core.ApiError{Code: code, Details: map[string]any{"stop_reason": stopReason}}
		line := stopReasonBannerLine(e)
		wantLine := code == "run_incomplete" && strings.TrimSpace(stopReason) != ""
		if (line != "") != wantLine {
			rt.Fatalf("stopReasonBannerLine(code=%q stop=%q)=%q wantNonEmpty=%v", code, stopReason, line, wantLine)
		}

		// 4. Clean non-progress refresh clears both candidateInvalid and stale refreshFailure.
		s.progress = &inferyard.WorkspaceProgress{NextAction: "bind"}
		s.candidateInvalid = true
		s.refreshFailure = core.Err("workspace_artifact_unreadable")
		s.applyRefreshNodeAndProgress(refreshBatch{dashboard: dashboardSnapshot{}}, refreshCore)
		if s.candidateInvalid || s.refreshFailure != nil {
			rt.Fatalf("clean refresh failed to clear candidateInvalid=%v refreshFailure=%+v", s.candidateInvalid, s.refreshFailure)
		}
	})
}

// INF-SUI2-830d4524-79: benchmarkResetReady & cancelBenchmarkRuns single-cancel + concurrent terminal completion tolerance.
func TestPropBenchmarkResetWaitsForTerminalAndToleratesConcurrentCompletion(t *testing.T) {
	states := []string{"queued", "starting", "running", "done", "failed", "cancelled"}

	rapid.Check(t, func(rt *rapid.T) {
		busy := rapid.Bool().Draw(rt, "busy")
		n := rapid.IntRange(0, 5).Draw(rt, "nTasks")
		tasks := make([]core.RunTask, n)
		allTerm := true
		for i := range n {
			st := rapid.SampledFrom(states).Draw(rt, fmt.Sprintf("st_%d", i))
			if !terminal(st) {
				allTerm = false
			}
			tasks[i] = core.RunTask{TaskId: fmt.Sprintf("t-%d", i), State: st}
		}
		if got := benchmarkResetReady(busy, tasks); got != (!busy && allTerm) {
			rt.Fatalf("benchmarkResetReady(busy=%v, allTerm=%v)=%v", busy, allTerm, got)
		}

		cancelErrs := rapid.Bool().Draw(rt, "cancelErrs")
		concurrentDone := rapid.Bool().Draw(rt, "concurrentDone")
		curTasks := slices.Clone(tasks)
		cancelCounts := map[string]int{}

		err := cancelBenchmarkRuns(context.Background(),
			func() []core.RunTask { return slices.Clone(curTasks) },
			func(id string) (core.RunTask, *core.ApiError) {
				cancelCounts[id]++
				if cancelErrs {
					if concurrentDone {
						for i := range curTasks {
							if curTasks[i].TaskId == id {
								curTasks[i].State = "done"
							}
						}
					}
					return core.RunTask{}, core.Err("cancel_race")
				}
				for i := range curTasks {
					if curTasks[i].TaskId == id {
						curTasks[i].State = "cancelled"
					}
				}
				return core.RunTask{TaskId: id, State: "cancelled"}, nil
			},
		)

		for id, cnt := range cancelCounts {
			if cnt > 1 {
				rt.Fatalf("cancel called %d times for task %q, want <= 1", cnt, id)
			}
		}
		if !allTerm && cancelErrs && !concurrentDone {
			if err == nil {
				rt.Fatalf("cancel error for still-running task must propagate")
			}
		} else if err != nil {
			rt.Fatalf("expected nil error (allTerm=%v cancelErrs=%v concDone=%v), got %+v", allTerm, cancelErrs, concurrentDone, err)
		}
	})
}

// INF-SUI2-e9f5de6f-80: pendingLocalCandidates excludes completed bundles, preserves order, and only re-prepares unfinished bundles.
type fakeLocalBenchBackend struct {
	preparedBundles []string
}

func (f *fakeLocalBenchBackend) PrepareLocalCandidates(_ context.Context, req core.LocalCandidateRequest) ([]core.CandidateRun, *core.ApiError) {
	f.preparedBundles = slices.Clone(req.Bundles)
	out := make([]core.CandidateRun, len(req.Bundles))
	for i, b := range req.Bundles {
		out[i] = core.CandidateRun{Bundle: b, CandidatePath: "/w/reprep/" + b}
	}
	return out, nil
}

func (f *fakeLocalBenchBackend) StartCandidateRuns(core.CandidateRunsRequest) ([]core.RunTask, *core.ApiError) {
	return nil, nil
}

func TestPropMultiBundleRetrySkipsCompletedBundlesInOrder(t *testing.T) {
	all := []string{"zh-core", "zh-svg-pelican", "os-ops", "en-core", "code-gen"}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, len(all)).Draw(rt, "n")
		bundles := slices.Clone(all[:n])
		completed := map[string]string{}
		var wantUnfinished []string
		cands := make([]core.CandidateRun, n)
		for i, b := range bundles {
			cands[i] = core.CandidateRun{Bundle: b, CandidatePath: "/w/init/" + b}
			if rapid.Bool().Draw(rt, fmt.Sprintf("done_%d", i)) {
				completed[b] = "/w/runs/" + b
			} else {
				wantUnfinished = append(wantUnfinished, b)
			}
		}
		hasPriorTasks := rapid.Bool().Draw(rt, "hasPriorTasks")

		bindings := &benchmarkBindings{completed: completed}
		if hasPriorTasks {
			bindings.localTasks = map[string]string{"prev-1": bundles[0]}
		}
		res := startChainResult{
			localCandidates: cands,
			localRequest:    &core.LocalCandidateRequest{ModelName: "m", EngineName: "e", Bundles: bundles},
		}
		fake := &fakeLocalBenchBackend{}
		got, err := pendingLocalCandidates(context.Background(), fake, res, bindings)
		if err != nil {
			rt.Fatalf("unexpected error: %+v", err)
		}
		gotNames := make([]string, len(got))
		for i, c := range got {
			gotNames[i] = c.Bundle
		}
		if !slices.Equal(gotNames, wantUnfinished) {
			rt.Fatalf("pendingLocalCandidates=%v want=%v", gotNames, wantUnfinished)
		}
		if hasPriorTasks && len(wantUnfinished) > 0 {
			if !slices.Equal(fake.preparedBundles, wantUnfinished) {
				rt.Fatalf("re-prepared bundles=%v want strictly unfinished %v", fake.preparedBundles, wantUnfinished)
			}
		} else if len(fake.preparedBundles) != 0 {
			rt.Fatalf("unexpected PrepareLocalCandidates call with %v", fake.preparedBundles)
		}
	})
}
