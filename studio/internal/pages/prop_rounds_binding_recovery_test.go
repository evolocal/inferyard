package pages

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"pgregory.net/rapid"
)

type pre11RoundBenchBackend struct {
	startTasks []core.RunTask
	pollTasks  []core.RunTask
	wizardErr  *core.ApiError
}

func (b *pre11RoundBenchBackend) StartEngine(string) (core.EngineState, *core.ApiError) {
	return core.EngineState{}, nil
}
func (b *pre11RoundBenchBackend) Engine() core.EngineState { return core.EngineState{} }
func (b *pre11RoundBenchBackend) Progress(context.Context) (core.ProgressResponse, *core.ApiError) {
	return core.ProgressResponse{}, nil
}
func (b *pre11RoundBenchBackend) WizardExecute(context.Context, core.WizardRequest) (core.WizardResult, *core.ApiError) {
	if b.wizardErr != nil {
		return core.WizardResult{}, b.wizardErr
	}
	return core.WizardResult{ExitCode: 0}, nil
}
func (b *pre11RoundBenchBackend) StartRuns(core.StartRunsRequest) ([]core.RunTask, *core.ApiError) {
	return nil, nil
}
func (b *pre11RoundBenchBackend) RunTasks() []core.RunTask { return slices.Clone(b.pollTasks) }
func (b *pre11RoundBenchBackend) PrepareLocalCandidates(_ context.Context, req core.LocalCandidateRequest) ([]core.CandidateRun, *core.ApiError) {
	out := make([]core.CandidateRun, len(req.Bundles))
	for i, name := range req.Bundles {
		out[i] = core.CandidateRun{Bundle: name, CandidatePath: "/w/c/" + name}
	}
	return out, nil
}
func (b *pre11RoundBenchBackend) StartCandidateRuns(core.CandidateRunsRequest) ([]core.RunTask, *core.ApiError) {
	return slices.Clone(b.startTasks), nil
}

func TestPropLocalCandidateTaskInspectionRootCausePriorityAndCurrentRoundLookup(t *testing.T) {
	allBundles := []string{"zh-core", "zh-svg-pelican", "os-ops", "en-core", "math-bench"}
	rankOf := func(e *core.ApiError) int {
		if e == nil {
			return 0
		}
		if e.Code == "previous_scope_incomplete" {
			return 1
		}
		return 2
	}

	rapid.Check(t, func(rt *rapid.T) {
		ws := t.TempDir()
		n := rapid.IntRange(1, len(allBundles)).Draw(rt, "nBundles")
		bundles := slices.Clone(allBundles[:n])
		cands := make([]core.CandidateRun, n)
		tasks := make([]core.RunTask, 0, n)
		localTasks := make(map[string]string, n)

		for i, b := range bundles {
			id := fmt.Sprintf("cur-task-%d", i)
			localTasks[b] = id
			cands[i] = core.CandidateRun{Bundle: b, CandidatePath: filepath.Join(ws, "cand-"+b+".json")}
			state := rapid.SampledFrom([]string{"done", "failed", "cancelled"}).Draw(rt, fmt.Sprintf("st_%d", i))
			errKind := rapid.SampledFrom([]string{"real", "cascade", "none"}).Draw(rt, fmt.Sprintf("ek_%d", i))

			task := core.RunTask{TaskId: id, Bundle: ptr(b), State: state}
			if state == "done" && errKind == "none" {
				runDir := filepath.Join(ws, "runs", b)
				if err := os.MkdirAll(runDir, 0o755); err != nil {
					rt.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), []byte(`{}`), 0o644); err != nil {
					rt.Fatal(err)
				}
				task.Exit = &core.RunExit{ExitCode: 0, Completeness: ptr("complete")}
				task.RunPath = ptr(runDir)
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

		olderTask := core.RunTask{TaskId: "old-round-0", Bundle: ptr(bundles[0]), State: "failed", Error: core.Err("stale_round")}
		olderRunning := core.RunTask{TaskId: "old-round-run", Bundle: ptr(bundles[0]), State: "running"}
		withOlder := append([]core.RunTask{olderTask, olderRunning}, tasks...)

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

		perm := rapid.Permutation(withOlder).Draw(rt, "perm")
		b1 := &benchmarkBindings{completed: map[string]string{}}
		b2 := &benchmarkBindings{completed: map[string]string{}}
		res := startChainResult{workspace: ws, reportsRoot: ws, localCandidates: cands}
		err1 := runBenchmarkFlow(context.Background(), benchmarkFlowRequest{
			backend:  &pre11RoundBenchBackend{startTasks: tasks, pollTasks: withOlder},
			result:   res,
			names:    bundles,
			bindings: b1,
			announce: func(string) {},
			queued:   func([]string) {},
			report:   func([]string, string) {},
		})
		err2 := runBenchmarkFlow(context.Background(), benchmarkFlowRequest{
			backend:  &pre11RoundBenchBackend{startTasks: tasks, pollTasks: perm},
			result:   res,
			names:    bundles,
			bindings: b2,
			announce: func(string) {},
			queued:   func([]string) {},
			report:   func([]string, string) {},
		})

		if (err1 == nil) != (err2 == nil) || (err1 != nil && err1.Code != err2.Code) || b1.failedBundle != b2.failedBundle {
			rt.Fatalf("runBenchmarkFlow not permutation-invariant: (%+v,%q) vs (%+v,%q)", err1, b1.failedBundle, err2, b2.failedBundle)
		}
		if !maps.Equal(b1.completed, b2.completed) {
			rt.Fatalf("completed maps diverged under permutation: %v vs %v", b1.completed, b2.completed)
		}
		if b1.failedBundle != "" && b1.completed[b1.failedBundle] != "" {
			rt.Fatalf("completed bundle %q registered as failedBundle", b1.failedBundle)
		}
		for _, task := range tasks {
			completed := task.State == "done" && runTaskCompletedCleanly(task.Error, task.Exit) && emptyText(task.RunPath) != ""
			if !completed && task.Error != nil && rankOf(task.Error) == 2 {
				if err1 == nil || rankOf(err1) < 2 {
					rt.Fatalf("real failure %q outranked by %+v", task.Error.Code, err1)
				}
			}
		}
	})
}

func TestPropManagedEngineRebindFailureAttributionAndBindingChain(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ws := t.TempDir()
		stState := rapid.SampledFrom([]string{"running", "stopped", "failed", "starting"}).Draw(rt, "stState")
		stCand := rapid.SampledFrom([]string{"", ws + "/c1.json", ws + "/c2.json"}).Draw(rt, "stCand")
		bCandNil := rapid.Bool().Draw(rt, "bCandNil")
		bCandVal := rapid.SampledFrom([]string{ws + "/c1.json", ws + "/c2.json"}).Draw(rt, "bCandVal")
		var bCand *string
		if !bCandNil {
			bCand = &bCandVal
		}
		bp := inferyard.BundleProgress{
			Bundle:        "zh-core",
			Phase:         "bound_ready",
			NextAction:    "run",
			CandidatePath: bCand,
			BoundPath:     ptr(ws + "/bound/old"),
			NextCommand:   ptr("inferyard run --config old.toml"),
		}
		engSt := core.EngineState{State: stState, Candidate: stCand, Pid: 4321, Endpoint: "http://127.0.0.1:18080"}
		var cmds []string
		execErr := executeExistingBundle(context.Background(), bp, ws, engSt, func(_ context.Context, req core.WizardRequest) (core.WizardResult, *core.ApiError) {
			cmds = append(cmds, req.Command)
			return core.WizardResult{ExitCode: 0}, nil
		})
		wantOwns := stState == "running" && stCand != "" && bCand != nil && stCand == *bCand
		wantCmds := pick(wantOwns, 2, 1)
		if execErr != nil || len(cmds) != wantCmds {
			rt.Fatalf("executeExistingBundle(owns=%v) got err=%+v cmds=%d want=%d", wantOwns, execErr, len(cmds), wantCmds)
		}

		s := readyState("benchmarks")
		s.task.stage = "bind"
		s.task.bundles = []string{"zh-core", "zh-svg-pelican", "os-ops"}
		s.progress = &inferyard.WorkspaceProgress{
			NextAction: "bind",
			Bundles: []inferyard.BundleProgress{
				{Bundle: "zh-core", Phase: "run_complete", BoundPath: ptr("/w/b1")},
				{Bundle: "zh-svg-pelican", Phase: "bound_missing", NextAction: "bind", CandidatePath: ptr("/w/c-pelican.json")},
				{Bundle: "os-ops", Phase: "bound_missing", NextAction: "bind", CandidatePath: ptr("/w/c-os.json")},
			},
		}
		jobs := s.pendingBindJobs()
		if len(jobs) != 2 || jobs[0].bundle != "zh-svg-pelican" || jobs[1].bundle != "os-ops" {
			rt.Fatalf("pendingBindJobs=%+v want [zh-svg-pelican, os-ops]", jobs)
		}

		s.executeBindingFor("os-ops", "", core.Err("bind_failed"))
		if s.failedBundle != "os-ops" || s.bindFailure == nil || s.bindFailure.Code != "bind_failed" {
			rt.Fatalf("executeBindingFor error did not attribute failure: bundle=%q err=%+v", s.failedBundle, s.bindFailure)
		}
		fb := s.failedBundles()
		if fb["zh-core"] {
			rt.Fatalf("failedBundles included run_complete bundle zh-core: %v", fb)
		}
		if !fb["os-ops"] || fb["zh-svg-pelican"] {
			rt.Fatalf("failedBundles misattributed sibling: %v", fb)
		}

		s.task.failure = core.Err("task_err")
		s.engineState = core.EngineState{State: "failed", Error: core.Err("eng_err")}
		if cause, failed := s.stepDiagnosis(); !failed || cause.Code != "bind_failed" {
			rt.Fatalf("stepDiagnosis priority wrong: (%+v, %v)", cause, failed)
		}
		matchingTask := core.RunTask{TaskId: "t-match", State: "failed", Error: core.Err("bind_failed")}
		s.tasks = []core.RunTask{matchingTask}
		if notices := s.dashboardTaskNotices(); len(notices) != 0 {
			rt.Fatalf("dashboardTaskNotices failed to suppress owned terminal task error on benchmarks list: %+v", notices)
		}
		s.detailID = "t-1"
		if notices := s.dashboardTaskNotices(); len(notices) != 1 || notices[0].TaskId != "t-match" {
			rt.Fatalf("dashboardTaskNotices wrongly suppressed task notice on detail subpage: %+v", notices)
		}
	})
}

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

		if s.engineFailureKey() == "" || !s.stepFailed() {
			rt.Fatalf("failed engine (hasErr=%v) on stage=%q must trigger stepFailed", hasErr, stepStage)
		}

		s.bindFailure = core.Err("bind_err")
		s.task.failure = core.Err("task_err")
		s.failure = core.Err("top_err")
		s.clearRecoveredBinding()
		if s.bindFailure != nil || s.task.failure != nil || s.failure != nil {
			rt.Fatalf("clearRecoveredBinding left failure state active")
		}
		if stepStage == "bind" && s.task.stage != "" {
			rt.Fatalf("clearRecoveredBinding did not reset task.stage=='bind' to empty")
		}
		s.task.stage = stepStage
		if s.stepFailed() {
			rt.Fatalf("clearRecoveredBinding did not suppress cleared engine failure tuple")
		}

		changeAxis := rapid.IntRange(0, 2).Draw(rt, "changeAxis")
		switch changeAxis {
		case 0:
			s.engineState.Pid = pid + 1
		case 1:
			s.engineState.Endpoint = ep + "/v2"
		case 2:
			s.engineState.Error = core.Err("distinct_code")
		}
		if !s.stepFailed() {
			rt.Fatalf("new distinct failed engine tuple (axis=%d) stayed suppressed", changeAxis)
		}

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
