package pages

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"pgregory.net/rapid"
)

// INF-SUI2-d19ff11e-31 & INF-SUI2-6eeac3c5-32:
// inspectLocalCandidateTasks root-cause priority & permutation invariance; currentRoundTask ignores prior rounds.
func TestPropLocalCandidateTaskInspectionRootCausePriorityAndCurrentRoundLookup(t *testing.T) {
	allBundles := []string{"zh-core", "zh-svg-pelican", "os-ops", "en-core", "math-bench"}

	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, len(allBundles)).Draw(rt, "nBundles")
		bundles := slices.Clone(allBundles[:n])
		order := make(map[string]int, n)
		tasks := make([]core.RunTask, 0, n+2)
		localTasks := make(map[string]string, n)

		for i, b := range bundles {
			order[b] = i
			id := fmt.Sprintf("cur-task-%d", i)
			localTasks[b] = id
			state := rapid.SampledFrom([]string{"queued", "running", "done", "failed", "cancelled"}).Draw(rt, fmt.Sprintf("st_%d", i))
			errKind := rapid.SampledFrom([]string{"real", "cascade", "none"}).Draw(rt, fmt.Sprintf("ek_%d", i))

			task := core.RunTask{TaskId: id, Bundle: ptr(b), State: state}
			if state == "done" && errKind == "none" {
				task.Exit = &core.RunExit{ExitCode: 0, Completeness: ptr("complete")}
				task.RunPath = ptr("/w/runs/" + b)
			} else if state == "failed" || state == "cancelled" {
				switch errKind {
				case "real":
					task.Error = core.Err(fmt.Sprintf("real_err_%d", i))
				case "cascade":
					task.Error = core.Err("previous_scope_incomplete")
				}
			}
			tasks = append(tasks, task)
		}

		// Prepend older-round tasks sharing the same bundle names (INF-SUI2-6eeac3c5-32).
		olderTask := core.RunTask{TaskId: "old-round-0", Bundle: ptr(bundles[0]), State: "failed", Error: core.Err("stale_round")}
		withOlder := append([]core.RunTask{olderTask}, tasks...)

		// currentRoundTask must ONLY match current round's bindings.localTasks task ID, NEVER olderTask.
		s := readyState("benchmarks")
		s.tasks = withOlder
		inv := make(map[string]string, len(localTasks))
		for b, id := range localTasks {
			inv[id] = b
		}
		s.task.bindings = &benchmarkBindings{localTasks: inv, completed: map[string]string{}}
		for _, b := range bundles {
			got := s.currentRoundTask(b)
			if got == nil || got.TaskId != localTasks[b] {
				rt.Fatalf("currentRoundTask(%q)=%+v want TaskId=%q", b, got, localTasks[b])
			}
		}
		if s.currentRoundTask("unknown-bundle") != nil {
			rt.Fatalf("currentRoundTask(unknown) must return nil")
		}

		// inspectLocalCandidateTasks permutation invariance, causeRank priority, and completed recording (INF-SUI2-d19ff11e-31).
		perm := rapid.Permutation(withOlder).Draw(rt, "perm")
		b1 := &benchmarkBindings{localTasks: maps.Clone(inv), completed: map[string]string{}}
		b2 := &benchmarkBindings{localTasks: maps.Clone(inv), completed: map[string]string{}}
		rem1, stop1, sb1 := inspectLocalCandidateTasks(withOlder, b1, order)
		rem2, stop2, sb2 := inspectLocalCandidateTasks(perm, b2, order)

		if rem1 != rem2 || sb1 != sb2 || (stop1 == nil) != (stop2 == nil) || (stop1 != nil && stop1.Code != stop2.Code) {
			rt.Fatalf("inspectLocalCandidateTasks not permutation-invariant: (%d,%+v,%q) vs (%d,%+v,%q)",
				rem1, stop1, sb1, rem2, stop2, sb2)
		}
		if !maps.Equal(b1.completed, b2.completed) {
			rt.Fatalf("completed maps diverged under permutation")
		}
		// Any completed bundle never registers as stoppedBundle; any real failure strictly beats previous_scope_incomplete.
		if sb1 != "" && b1.completed[sb1] != "" {
			rt.Fatalf("completed bundle %q registered as stoppedBundle", sb1)
		}
		for _, task := range tasks {
			if terminal(task.State) && !candidateTaskCompleted(task) && task.Error != nil && causeRank(task.Error) == 2 {
				if stop1 == nil || causeRank(stop1) < 2 {
					rt.Fatalf("real failure %q outranked by %+v", task.Error.Code, stop1)
				}
			}
		}
	})
}

// INF-SUI2-ea87446e-34 & INF-SUI2-2727806f-41:
// managedOwnsBundle, executeExistingBundle rebinding, stepOwnsTaskError, failedBundles attribution, and runBindingChain.
func TestPropManagedEngineRebindFailureAttributionAndBindingChain(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. managedOwnsBundle exact predicate.
		stState := rapid.SampledFrom([]string{"running", "stopped", "failed", "starting"}).Draw(rt, "stState")
		stCand := rapid.SampledFrom([]string{"", "/w/c1", "/w/c2"}).Draw(rt, "stCand")
		bCandNil := rapid.Bool().Draw(rt, "bCandNil")
		bCandVal := rapid.SampledFrom([]string{"/w/c1", "/w/c2"}).Draw(rt, "bCandVal")
		var bCand *string
		if !bCandNil {
			bCand = &bCandVal
		}
		bp := inferyard.BundleProgress{Bundle: "zh-core", CandidatePath: bCand}
		engSt := core.EngineState{State: stState, Candidate: stCand, Pid: 1234, Endpoint: "http://127.0.0.1:18080"}
		wantOwns := stState == "running" && stCand != "" && bCand != nil && stCand == *bCand
		if got := managedOwnsBundle(bp, engSt); got != wantOwns {
			rt.Fatalf("managedOwnsBundle=%v want=%v", got, wantOwns)
		}

		// 2. When managedOwnsBundle is true, executeExistingBundle runs bind command BEFORE run command.
		ws := t.TempDir()
		bpRun := inferyard.BundleProgress{
			Bundle:        "zh-core",
			Phase:         "bound_ready",
			NextAction:    "run",
			CandidatePath: ptr(ws + "/cand.json"),
			BoundPath:     ptr(ws + "/bound/old"),
			NextCommand:   ptr("inferyard run --config old.toml"),
		}
		engOwns := core.EngineState{State: "running", Candidate: *bpRun.CandidatePath, Pid: 4321, Endpoint: "http://127.0.0.1:18080"}
		var cmds []string
		execErr := executeExistingBundle(context.Background(), bpRun, ws, engOwns, func(_ context.Context, req core.WizardRequest) (core.WizardResult, *core.ApiError) {
			cmds = append(cmds, req.Command)
			return core.WizardResult{ExitCode: 0}, nil
		})
		if execErr != nil || len(cmds) != 2 {
			rt.Fatalf("expected bind+run (2 commands) when managedOwnsBundle=true, got err=%+v cmds=%v", execErr, cmds)
		}

		// 3. failedBundles NEVER includes run_complete bundles and scopes strictly to failedBundle when set (INF-SUI2-2727806f-41).
		s := readyState("benchmarks")
		s.task.stage = "bind"
		s.task.bundles = []string{"zh-core", "zh-svg-pelican", "os-ops"}
		s.progress = &inferyard.WorkspaceProgress{
			NextAction: "bind",
			Bundles: []inferyard.BundleProgress{
				{Bundle: "zh-core", Phase: "run_complete", BoundPath: ptr("/w/b1")},
				{Bundle: "zh-svg-pelican", Phase: "bound_missing", NextAction: "bind"},
				{Bundle: "os-ops", Phase: "bound_missing", NextAction: "bind"},
			},
		}
		s.failBindingFor("zh-svg-pelican", core.Err("bind_failed"))
		fb := s.failedBundles()
		if fb["zh-core"] {
			rt.Fatalf("failedBundles included run_complete bundle zh-core: %v", fb)
		}
		if !fb["zh-svg-pelican"] || fb["os-ops"] {
			rt.Fatalf("failedBundles misattributed sibling: %v", fb)
		}

		// 4. stepOwnsTaskError & stepDiagnosis priority: bindFailure > task.failure > engineFailureBlocks.
		s.task.failure = core.Err("task_err")
		s.engineState = core.EngineState{State: "failed", Error: core.Err("eng_err")}
		if cause, failed := s.stepDiagnosis(); !failed || cause.Code != "bind_failed" {
			rt.Fatalf("stepDiagnosis priority wrong: (%+v, %v)", cause, failed)
		}
		if !s.stepOwnsTaskError(core.RunTask{State: "failed", Error: core.Err("bind_failed")}) {
			rt.Fatalf("stepOwnsTaskError=false on matching terminal task error")
		}
		s.detailID = "t-1"
		if s.stepOwnsTaskError(core.RunTask{State: "failed", Error: core.Err("bind_failed")}) {
			rt.Fatalf("stepOwnsTaskError=true on detail subpage")
		}

		// 5. runBindingChain stops at first failing job index k and returns job[k].bundle.
		nJobs := rapid.IntRange(1, 5).Draw(rt, "nJobs")
		failIdx := rapid.IntRange(0, nJobs-1).Draw(rt, "failIdx")
		jobs := make([]bindingJob, nJobs)
		for i := range nJobs {
			jobs[i] = bindingJob{bundle: fmt.Sprintf("b-%d", i), candidate: fmt.Sprintf("/w/c-%d.json", i)}
		}
		calls := 0
		failedB, err := runBindingChain(context.Background(), "/w", jobs, 100, "http://127.0.0.1:18080",
			func(context.Context) (core.ProgressResponse, *core.ApiError) {
				idx := calls
				calls++
				if idx == failIdx {
					return core.ProgressResponse{}, core.Err("probe_boom")
				}
				return core.ProgressResponse{
					ExitCode: 0,
					Progress: &inferyard.WorkspaceProgress{
						Workspace:  "/w",
						NextAction: "bind",
						Bundles: []inferyard.BundleProgress{{
							Bundle:        jobs[idx].bundle,
							Phase:         "bound_missing",
							NextAction:    "bind",
							CandidatePath: ptr(jobs[idx].candidate),
							NextCommand:   ptr("inferyard config bind --candidate " + jobs[idx].candidate),
						}},
					},
				}, nil
			},
			func(context.Context, core.WizardRequest) (core.WizardResult, *core.ApiError) {
				return core.WizardResult{ExitCode: 0}, nil
			},
			func(string) {},
		)
		if err == nil || failedB != jobs[failIdx].bundle || calls != failIdx+1 {
			rt.Fatalf("runBindingChain failedB=%q err=%+v calls=%d want bundle=%q calls=%d",
				failedB, err, calls, jobs[failIdx].bundle, failIdx+1)
		}
		s.bindingOutcome(failedB, err)
		if s.failedBundle != failedB || s.bindFailure != err {
			rt.Fatalf("bindingOutcome did not record failedBundle=%q err=%+v", failedB, err)
		}
	})
}

// INF-SUI2-303293a5-38: bindTarget selects first unbound selected incomplete bundle; beginStart/beginRetry failure hygiene.
func TestPropBindTargetFirstUnboundAndAttemptFailureHygiene(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 5).Draw(rt, "n")
		bundles := make([]inferyard.BundleProgress, n)
		selected := make([]string, 0, n)
		wantFirstUnbound := ""
		wantFirstIncomplete := ""

		for i := range n {
			name := fmt.Sprintf("b-%d", i)
			isSel := rapid.Bool().Draw(rt, fmt.Sprintf("sel_%d", i))
			if isSel {
				selected = append(selected, name)
			}
			kind := rapid.SampledFrom([]string{"complete", "bound", "unbound"}).Draw(rt, fmt.Sprintf("kind_%d", i))
			bp := inferyard.BundleProgress{Bundle: name}
			switch kind {
			case "complete":
				bp.Phase = "run_complete"
				bp.BoundPath = ptr("/w/b/" + name)
			case "bound":
				bp.Phase = "bound_ready"
				bp.NextAction = "run"
				bp.BoundPath = ptr("/w/b/" + name)
			case "unbound":
				bp.Phase = "bound_missing"
				bp.NextAction = "bind"
			}
			bundles[i] = bp
		}
		for _, bp := range bundles {
			if len(selected) > 0 && !slices.Contains(selected, bp.Bundle) {
				continue
			}
			if bp.Phase == "run_complete" {
				continue
			}
			if wantFirstIncomplete == "" {
				wantFirstIncomplete = bp.Bundle
			}
			if wantFirstUnbound == "" && (bp.NextAction == "bind" || bp.BoundPath == nil) {
				wantFirstUnbound = bp.Bundle
			}
		}

		s := readyState("benchmarks")
		s.task.bundles = selected
		s.progress = &inferyard.WorkspaceProgress{Bundles: bundles}
		got := s.bindTarget()
		want := wantFirstUnbound
		if want == "" {
			want = wantFirstIncomplete
		}
		if want == "" {
			if got != nil {
				rt.Fatalf("bindTarget()=%q want nil", got.Bundle)
			}
		} else if got == nil || got.Bundle != want {
			rt.Fatalf("bindTarget()=%v want %q", got, want)
		}

		// beginStart hygiene: gated off -> preserves bindFailure/failedBundle; allowed -> clears only matching s.failure code.
		gatedOff := rapid.Bool().Draw(rt, "gatedOff")
		sameCode := rapid.Bool().Draw(rt, "sameCode")
		s2 := readyState("benchmarks")
		s2.candidate = pick(gatedOff, "", "/w/c.json")
		s2.progress = &inferyard.WorkspaceProgress{Bundles: []inferyard.BundleProgress{{Bundle: "b-0", Phase: "bound_missing", NextAction: "bind"}}}
		s2.bindFailure = core.Err("bind_err")
		s2.failedBundle = "b-0"
		s2.failure = core.Err(pick(sameCode, "bind_err", "unrelated_err"))

		ok := s2.beginStart()
		if gatedOff {
			if ok || s2.bindFailure == nil || s2.failedBundle != "b-0" {
				rt.Fatalf("gated beginStart mutated bindFailure/failedBundle: ok=%v", ok)
			}
		} else {
			if !ok || s2.bindFailure != nil || s2.failedBundle != "" {
				rt.Fatalf("allowed beginStart failed to clear bindFailure/failedBundle")
			}
			if sameCode && s2.failure != nil {
				rt.Fatalf("beginStart did not clear matching s.failure code")
			}
			if !sameCode && (s2.failure == nil || s2.failure.Code != "unrelated_err") {
				rt.Fatalf("beginStart wiped unrelated s.failure")
			}
		}
	})
}

// INF-SUI2-4133977e-44 & INF-SUI2-84795833-48:
// clearRecoveredBinding suppresses only cleared engine failure tuple; nil-Error failed engine still triggers stepFailed & keeps serviceCardVisible.
func TestPropRecoveredBindingEngineFailureKeyAndServiceCardVisibility(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		pid := rapid.Int64Range(1, 50000).Draw(rt, "pid")
		ep := rapid.SampledFrom([]string{"http://127.0.0.1:18080", "http://127.0.0.1:19090", ""}).Draw(rt, "ep")
		hasErr := rapid.Bool().Draw(rt, "hasErr")
		errCode := rapid.SampledFrom([]string{"engine_crash", "oom", "start_timeout"}).Draw(rt, "errCode")
		stepStage := rapid.SampledFrom([]string{"bind", "run"}).Draw(rt, "stepStage")

		s := readyState("benchmarks")
		s.task.stage = stepStage
		var engErr *core.ApiError
		if hasErr {
			engErr = core.Err(errCode)
		}
		s.engineState = core.EngineState{State: "failed", Pid: pid, Endpoint: ep, Error: engErr}
		s.bindFailure = nil
		s.task.failure = nil

		// INF-SUI2-84795833-48: failed engine on step 3..4 triggers stepFailed even when Error == nil.
		if !s.engineFailureBlocks() || !s.stepFailed() {
			rt.Fatalf("failed engine (hasErr=%v) on stage=%q must trigger stepFailed", hasErr, stepStage)
		}

		// INF-SUI2-4133977e-44: clearRecoveredBinding suppresses exact tuple, clears failures & bind stage.
		s.bindFailure = core.Err("bind_err")
		s.task.failure = core.Err("task_err")
		s.failure = core.Err("top_err")
		s.clearRecoveredBinding()
		if s.engineFailureBlocks() || s.bindFailure != nil || s.task.failure != nil || s.failure != nil {
			rt.Fatalf("clearRecoveredBinding left failure state active")
		}
		if stepStage == "bind" && s.task.stage != "" {
			rt.Fatalf("clearRecoveredBinding did not reset task.stage=='bind' to empty")
		}

		// Mutating any tuple component (Pid, Endpoint, Error.Code) immediately re-enables engineFailureBlocks.
		changeAxis := rapid.IntRange(0, 2).Draw(rt, "changeAxis")
		switch changeAxis {
		case 0:
			s.engineState.Pid = pid + 1
		case 1:
			s.engineState.Endpoint = ep + "/v2"
		case 2:
			s.engineState.Error = core.Err("distinct_code")
		}
		if !s.engineFailureBlocks() {
			rt.Fatalf("new distinct failed engine tuple (axis=%d) stayed suppressed", changeAxis)
		}

		// serviceCardVisible remains true after task failure when idle and unblocked bindTarget has candidate/bound path.
		s.task.stage = "run"
		s.task.failure = core.Err("run_failed")
		s.tasks = nil
		s.progress = &inferyard.WorkspaceProgress{
			NextAction: "bind",
			Bundles:    []inferyard.BundleProgress{{Bundle: "zh-core", Phase: "bound_missing", CandidatePath: ptr("/w/c.json")}},
		}
		if !s.serviceCardVisible() {
			rt.Fatalf("serviceCardVisible()=false after task failure with recoverable bindTarget")
		}
	})
}

// INF-SUI2-9c95a45b-43, INF-SUI2-c5aa918d-45, INF-SUI2-8c371d0d-46:
// engine transitions keep roundWorkActive=true; failed rounds (bind/run/report) release roundWorkActive=false so new task entry is enabled.
func TestPropRoundWorkActiveEngineTransitionsAndFailedRoundEscape(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		stage := rapid.SampledFrom([]string{"bind", "run", "report"}).Draw(rt, "stage")
		hasTaskFail := rapid.Bool().Draw(rt, "hasTaskFail")
		engState := rapid.SampledFrom([]string{"", "stopped", "running", "starting", "stopping", "failed"}).Draw(rt, "engState")
		page := rapid.SampledFrom([]string{"overview", "benchmarks", "reports"}).Draw(rt, "page")

		s := readyState(page)
		s.task.stage = stage
		if hasTaskFail {
			s.task.failure = core.Err("stage_failed")
		}
		s.engineState = core.EngineState{State: engState, Origin: core.EngineOriginBenchmark}

		active := s.roundWorkActive()
		if engState == "starting" || engState == "stopping" {
			if !active {
				rt.Fatalf("roundWorkActive()=false during engine transition %q (stage=%q)", engState, stage)
			}
			if s.newTaskEntryHintFor("") == "" {
				rt.Fatalf("newTaskEntryHintFor enabled during engine transition %q", engState)
			}
			return
		}

		wantActive := !hasTaskFail && engState != "failed"
		if active != wantActive {
			rt.Fatalf("roundWorkActive()=%v want=%v (stage=%q taskFail=%v engState=%q)", active, wantActive, stage, hasTaskFail, engState)
		}
		if !wantActive && page != "benchmarks" {
			if hint := s.newTaskEntryHintFor(""); hint != "" {
				rt.Fatalf("failed round (stage=%q) kept new-task entry disabled with hint %q", stage, hint)
			}
		}
	})
}
