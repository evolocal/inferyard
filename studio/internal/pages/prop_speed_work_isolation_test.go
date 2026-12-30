package pages

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"inferyard/studio/internal/core"
	"inferyard/studio/internal/inferyard"
	"inferyard/studio/internal/l10n"
	"pgregory.net/rapid"
)

func TestPropInvalidCandidateStartGuardAndIncompleteStopReason(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := rapid.SampledFrom([]string{"/tmp/cand-a", "/tmp/cand-a/", "/tmp/cand-a/./sub/.."}).Draw(rt, "dir")
		candFile := filepath.Join(filepath.Clean(dir), "candidate.toml")
		otherDir := "/tmp/cand-b"

		if sameCandidatePath("", dir) || sameCandidatePath("   ", candFile) {
			rt.Fatalf("sameCandidatePath returned true on empty/whitespace")
		}
		if !sameCandidatePath(dir, candFile) || !sameCandidatePath(candFile, dir) {
			rt.Fatalf("sameCandidatePath failed dir/candidate.toml equivalence: %q vs %q", dir, candFile)
		}
		if sameCandidatePath(dir, otherDir) != sameCandidatePath(otherDir, dir) || sameCandidatePath(dir, otherDir) {
			rt.Fatalf("sameCandidatePath failed distinctness/symmetry")
		}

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

		code := rapid.SampledFrom([]string{"run_incomplete", "cli_blocked", "network_error"}).Draw(rt, "code")
		stopReason := rapid.SampledFrom([]string{"", "   ", "memory_limit", "oom"}).Draw(rt, "stopReason")
		e := &core.ApiError{Code: code, Details: map[string]any{"stop_reason": stopReason}}
		_, extraLines, _, _ := resolveErrorBannerParts(e)
		stopPrefix := l10n.TR("common.stop_reason") + ": "
		hasStopLine := slices.ContainsFunc(extraLines, func(line string) bool {
			return strings.HasPrefix(line, stopPrefix)
		})
		wantLine := code == "run_incomplete" && strings.TrimSpace(stopReason) != ""
		if hasStopLine != wantLine {
			rt.Fatalf("resolveErrorBannerParts(code=%q stop=%q) extraLines=%v wantStopLine=%v", code, stopReason, extraLines, wantLine)
		}

		s.progress = &inferyard.WorkspaceProgress{NextAction: "bind"}
		s.candidateInvalid = true
		s.refreshFailure = core.Err("workspace_artifact_unreadable")
		s.applyRefreshNodeAndProgress(refreshBatch{dashboard: dashboardSnapshot{}}, refreshCore)
		if s.candidateInvalid || s.refreshFailure != nil {
			rt.Fatalf("clean refresh failed to clear candidateInvalid=%v refreshFailure=%+v", s.candidateInvalid, s.refreshFailure)
		}
	})
}

func TestPropBenchmarkResetWaitsForTerminalAndToleratesConcurrentCompletion(t *testing.T) {
	states := []string{"queued", "starting", "running", "done", "failed", "cancelled"}

	rapid.Check(t, func(rt *rapid.T) {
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

		cancelErrs := rapid.Bool().Draw(rt, "cancelErrs")
		concurrentDone := rapid.Bool().Draw(rt, "concurrentDone")
		startBusy := rapid.Bool().Draw(rt, "startBusy")

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		var mu, uiMu sync.Mutex
		curTasks := slices.Clone(tasks)
		cancelCounts := map[string]int{}
		doneCh := make(chan struct{}, 1)

		s := readyState("benchmarks")
		s.ctx = ctx
		s.busy = startBusy
		s.engine = "orig-eng"
		s.model = "orig-mod"
		s.runTasks = func() []core.RunTask {
			mu.Lock()
			defer mu.Unlock()
			return slices.Clone(curTasks)
		}
		s.cancelRound = func(id string) (core.RunTask, *core.ApiError) {
			mu.Lock()
			defer mu.Unlock()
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
		}
		busyChecks := 0
		s.updateWindow = func(fn func()) {
			uiMu.Lock()
			defer uiMu.Unlock()
			fn()
			if s.busy && s.newTaskPending {
				busyChecks++
				if busyChecks == 1 {
					if s.engine != "orig-eng" || s.model != "orig-mod" {
						return
					}
					s.busy = false
				}
			}
			if !s.newTaskPending {
				select {
				case doneCh <- struct{}{}:
				default:
				}
			}
		}

		s.newBenchmarkWithSelection("next-eng", "next-mod")
		select {
		case <-doneCh:
		case <-time.After(3 * time.Second):
			rt.Fatalf("timed out waiting for newBenchmarkWithSelection to settle")
		}

		uiMu.Lock()
		defer uiMu.Unlock()
		mu.Lock()
		defer mu.Unlock()
		for id, cnt := range cancelCounts {
			if cnt > 1 {
				rt.Fatalf("cancel called %d times for task %q, want <= 1", cnt, id)
			}
		}
		wantErr := !allTerm && cancelErrs && !concurrentDone
		if wantErr {
			if s.failure == nil || s.failure.Code != "cancel_race" {
				rt.Fatalf("cancel error for still-running task must propagate, got %+v", s.failure)
			}
			if s.engine != "orig-eng" || s.model != "orig-mod" {
				rt.Fatalf("failed cancel reset selection prematurely: (%q,%q)", s.engine, s.model)
			}
		} else {
			if s.failure != nil {
				rt.Fatalf("expected nil failure (allTerm=%v cancelErrs=%v concDone=%v), got %+v", allTerm, cancelErrs, concurrentDone, s.failure)
			}
			if s.engine != "next-eng" || s.model != "next-mod" || s.task.stage != "prepare_candidate" {
				rt.Fatalf("settled reset did not apply next selection: eng=%q mod=%q stage=%q", s.engine, s.model, s.task.stage)
			}
		}
	})
}

type pre11RetryBenchBackend struct {
	preparedBundles []string
	startedCands    []core.CandidateRun
}

func (f *pre11RetryBenchBackend) StartEngine(string) (core.EngineState, *core.ApiError) {
	return core.EngineState{}, nil
}
func (f *pre11RetryBenchBackend) Engine() core.EngineState { return core.EngineState{} }
func (f *pre11RetryBenchBackend) Progress(context.Context) (core.ProgressResponse, *core.ApiError) {
	return core.ProgressResponse{}, nil
}
func (f *pre11RetryBenchBackend) WizardExecute(context.Context, core.WizardRequest) (core.WizardResult, *core.ApiError) {
	return core.WizardResult{ExitCode: 0}, nil
}
func (f *pre11RetryBenchBackend) StartRuns(core.StartRunsRequest) ([]core.RunTask, *core.ApiError) {
	return nil, nil
}
func (f *pre11RetryBenchBackend) RunTasks() []core.RunTask { return nil }
func (f *pre11RetryBenchBackend) PrepareLocalCandidates(_ context.Context, req core.LocalCandidateRequest) ([]core.CandidateRun, *core.ApiError) {
	f.preparedBundles = slices.Clone(req.Bundles)
	out := make([]core.CandidateRun, len(req.Bundles))
	for i, b := range req.Bundles {
		out[i] = core.CandidateRun{Bundle: b, CandidatePath: "/w/reprep/" + b}
	}
	return out, nil
}
func (f *pre11RetryBenchBackend) StartCandidateRuns(req core.CandidateRunsRequest) ([]core.RunTask, *core.ApiError) {
	f.startedCands = slices.Clone(req.Candidates)
	return nil, core.Err("stop_after_capture")
}

func TestPropMultiBundleRetrySkipsCompletedBundlesInOrder(t *testing.T) {
	all := []string{"zh-core", "zh-svg-pelican", "os-ops", "en-core", "code-gen"}

	rapid.Check(t, func(rt *rapid.T) {
		ws := t.TempDir()
		n := rapid.IntRange(1, len(all)).Draw(rt, "n")
		bundles := slices.Clone(all[:n])
		completed := map[string]string{}
		var wantUnfinished []string
		cands := make([]core.CandidateRun, n)
		for i, b := range bundles {
			cands[i] = core.CandidateRun{Bundle: b, CandidatePath: "/w/init/" + b}
			if rapid.Bool().Draw(rt, fmt.Sprintf("done_%d", i)) {
				runDir := filepath.Join(ws, "runs", b)
				if err := os.MkdirAll(runDir, 0o755); err != nil {
					rt.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(runDir, "manifest.json"), []byte(`{}`), 0o644); err != nil {
					rt.Fatal(err)
				}
				completed[b] = runDir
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
			workspace:       ws,
			reportsRoot:     ws,
			localCandidates: cands,
			localRequest:    &core.LocalCandidateRequest{ModelName: "m", EngineName: "e", Bundles: bundles},
		}
		fake := &pre11RetryBenchBackend{}
		err := runBenchmarkFlow(context.Background(), benchmarkFlowRequest{
			backend:  fake,
			result:   res,
			names:    bundles,
			bindings: bindings,
			announce: func(string) {},
			queued:   func([]string) {},
			report:   func([]string, string) {},
		})
		if len(wantUnfinished) == 0 {
			if err != nil {
				rt.Fatalf("all-completed flow returned error: %+v", err)
			}
			if len(fake.startedCands) != 0 {
				rt.Fatalf("all-completed flow started runs: %+v", fake.startedCands)
			}
		} else {
			if err == nil || err.Code != "stop_after_capture" {
				rt.Fatalf("expected stop_after_capture sentinel, got %+v", err)
			}
			gotNames := make([]string, len(fake.startedCands))
			for i, c := range fake.startedCands {
				gotNames[i] = c.Bundle
			}
			if !slices.Equal(gotNames, wantUnfinished) {
				rt.Fatalf("started candidate bundles=%v want=%v", gotNames, wantUnfinished)
			}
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
