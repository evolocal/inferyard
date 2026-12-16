package core

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"inferyard/internal/preparation"
	"inferyard/internal/provisioning"
)

func TestManagedCandidateRunAutoCleansCandidatesAndBound(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("local process isolation is unavailable on Windows")
	}
	f := newLocalQueueFixture(t, "llama-cpp")
	candDirs := []string{
		filepath.Dir(f.candidates[0].CandidatePath),
		filepath.Dir(f.candidates[1].CandidatePath),
	}
	for _, dir := range candDirs {
		mustExist(t, dir)
	}

	tasks, failure := f.s.StartCandidateRuns(CandidateRunsRequest{Candidates: f.candidates})
	mustAPI(t, failure)
	doneTasks := f.done(t, tasks)
	for _, task := range doneTasks {
		if task.State != "done" || task.Exit == nil || task.Exit.ExitCode != 0 {
			t.Fatalf("unexpected task state: %+v", task)
		}
		if task.ConfigPath == nil || *task.ConfigPath == "" {
			t.Fatalf("expected bound config path recorded on task: %+v", task)
		}
		mustNotExist(t, filepath.Dir(*task.ConfigPath))
	}
	for _, dir := range candDirs {
		mustNotExist(t, dir)
	}
	if entries, err := os.ReadDir(filepath.Join(f.workspace, "bound")); err == nil && len(entries) != 0 {
		t.Fatalf("expected bound directory empty after completion, found %d entries", len(entries))
	}
	mustExist(t, filepath.Join(f.workspace, "candidates"))
	mustExist(t, filepath.Join(f.workspace, "bound"))
}

func TestManagedCandidateRunFailedPreparationCleansBoundAndCandidate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("local process isolation is unavailable on Windows")
	}
	f := newLocalQueueFixture(t, "llama-cpp")
	var createdBoundDir string
	t.Cleanup(SetTestBindService(func(_ context.Context, opts preparation.BindServiceOptions) (map[string]any, error) {
		createdBoundDir = opts.OutDir
		mustWriteFile(t, filepath.Join(opts.OutDir, "partial.tmp"), []byte("partial"), 0o600)
		return nil, provisioning.NewPrepError("invalid_input", 2, nil)
	}))

	candDir := filepath.Dir(f.candidates[0].CandidatePath)
	tasks, failure := f.s.StartCandidateRuns(CandidateRunsRequest{
		Candidates:        []CandidateRun{f.candidates[0]},
		AllowSingleBundle: true,
	})
	mustAPI(t, failure)
	doneTasks := f.done(t, tasks)
	if len(doneTasks) != 1 || doneTasks[0].State != "failed" {
		t.Fatalf("expected failed task, got %+v", doneTasks)
	}
	if createdBoundDir == "" {
		t.Fatal("expected bind hook to allocate bound dir")
	}
	mustNotExist(t, candDir)
	mustNotExist(t, createdBoundDir)
}

func TestExternalStartRunsConfigNotCleaned(t *testing.T) {
	f := newLocalQueueFixture(t, "llama-cpp")
	cfgPath := filepath.Join(f.workspace, "bound", "external-manual", "config.toml")
	must(t, f.writeConfig(cfgPath, "zh-core"))

	allowSingle := true
	tasks, apiErr := f.s.StartRuns(StartRunsRequest{
		ConfigPaths:       []string{cfgPath},
		AllowSingleBundle: &allowSingle,
	})
	mustAPI(t, apiErr)
	doneTasks := f.done(t, tasks)
	if len(doneTasks) != 1 || doneTasks[0].State != "done" {
		t.Fatalf("expected external run done, got %+v", doneTasks)
	}
	mustExist(t, cfgPath)
}

func TestManagedRunCleanupSkipsDirReferencedByOtherActiveRun(t *testing.T) {
	ws, err := canonical(t.TempDir())
	must(t, err)
	s := newNoCLICandidateService(t, ws)

	candDir := filepath.Join(ws, "candidates", "shared-1")
	boundDir := filepath.Join(ws, "bound", "shared-1")
	candFile := filepath.Join(candDir, "candidate.toml")
	cfgFile := filepath.Join(boundDir, "config.toml")
	mustWriteFile(t, candFile, []byte("candidate"), 0o600)
	mustWriteFile(t, cfgFile, []byte("config"), 0o600)

	finishing := &runEntry{
		Task:  RunTask{TaskId: "t1", Kind: "run", State: "running", CandidatePath: &candFile, ConfigPath: &cfgFile},
		local: &candidateRunState{candidate: candFile, boundDir: boundDir},
	}
	otherActive := &runEntry{
		Task:  RunTask{TaskId: "t2", Kind: "run", State: "starting", Queued: true, CandidatePath: &candFile, ConfigPath: &cfgFile},
		local: &candidateRunState{candidate: candFile, boundDir: boundDir},
	}
	s.mu.Lock()
	s.runs = append(s.runs, finishing, otherActive)
	s.mu.Unlock()

	s.cleanupManagedRunDirs(finishing)
	mustExist(t, candDir)
	mustExist(t, boundDir)

	s.mu.Lock()
	otherActive.Task.State = "done"
	s.mu.Unlock()

	s.cleanupManagedRunDirs(finishing)
	mustNotExist(t, candDir)
	mustNotExist(t, boundDir)
}

func TestSafeWorkspaceDirectChildDirGuards(t *testing.T) {
	ws, err := canonical(t.TempDir())
	must(t, err)
	outside, err := canonical(t.TempDir())
	must(t, err)

	candRoot := filepath.Join(ws, "candidates")
	validChild := filepath.Join(candRoot, "zh-core-1")
	grandChild := filepath.Join(validChild, "nested")
	resultsChild := filepath.Join(ws, "results", "run-1")
	outsideTarget := filepath.Join(outside, "victim")
	mustMkdir(t, grandChild, resultsChild, outsideTarget)

	if _, ok := safeWorkspaceDirectChildDir(ws, "candidates", candRoot); ok {
		t.Fatal("must reject category root itself")
	}
	if _, ok := safeWorkspaceDirectChildDir(ws, "candidates", grandChild); ok {
		t.Fatal("must reject nested grandchild directory")
	}
	if _, ok := safeWorkspaceDirectChildDir(ws, "candidates", resultsChild); ok {
		t.Fatal("must reject directory under another workspace category")
	}
	if _, ok := safeWorkspaceDirectChildDir(ws, "candidates", outsideTarget); ok {
		t.Fatal("must reject directory outside workspace")
	}
	if got, ok := safeWorkspaceDirectChildDir(ws, "candidates", validChild); !ok || !sameFileOrPath(got, validChild) {
		t.Fatalf("expected valid direct child %q accepted, got %q ok=%v", validChild, got, ok)
	}

	if runtime.GOOS != "windows" {
		symChild := filepath.Join(candRoot, "sym-child")
		must(t, os.Symlink(outsideTarget, symChild))
		if _, ok := safeWorkspaceDirectChildDir(ws, "candidates", symChild); ok {
			t.Fatal("must reject symlinked direct child")
		}
		symCat := filepath.Join(ws, "bound")
		must(t, os.Symlink(outside, symCat))
		if _, ok := safeWorkspaceDirectChildDir(ws, "bound", filepath.Join(symCat, "victim")); ok {
			t.Fatal("must reject symlinked category directory")
		}
		mustExist(t, outsideTarget)
	}
}

func TestQueuedManagedCandidatesCleanedOnCancelAndShutdown(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("local process isolation is unavailable on Windows")
	}

	setupQueued := func(t *testing.T) (*localQueueFixture, []RunTask, []string) {
		t.Helper()
		f := newLocalQueueFixture(t, "llama-cpp")
		f.blockRun = true
		dirs := make([]string, len(f.candidates))
		for i := range f.candidates {
			dirs[i] = filepath.Dir(f.candidates[i].CandidatePath)
			mustExist(t, dirs[i])
		}
		tasks, failure := f.s.StartCandidateRuns(CandidateRunsRequest{Candidates: f.candidates})
		mustAPI(t, failure)
		select {
		case <-f.runStarted:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for first queued run to start")
		}
		return f, tasks, dirs
	}

	t.Run("whole round cancel cleans queued candidate dirs", func(t *testing.T) {
		f, tasks, dirs := setupQueued(t)
		for _, task := range f.s.RunTasks() {
			_, apiErr := f.s.CancelRun(task.TaskId)
			mustAPI(t, apiErr)
		}
		done := f.done(t, tasks)
		for _, task := range done {
			if task.State != "cancelled" {
				t.Fatalf("expected cancelled state, got %+v", task)
			}
		}
		for _, dir := range dirs {
			mustNotExist(t, dir)
		}
	})

	t.Run("shutdown cleans queued candidate dirs", func(t *testing.T) {
		f, tasks, dirs := setupQueued(t)
		must(t, f.s.Shutdown(context.Background()))
		done := f.done(t, tasks)
		for _, task := range done {
			if task.State != "cancelled" {
				t.Fatalf("expected cancelled state after shutdown, got %+v", task)
			}
		}
		for _, dir := range dirs {
			mustNotExist(t, dir)
		}
	})

	t.Run("cancel queued external StartRuns preserves user config", func(t *testing.T) {
		f := newLocalQueueFixture(t, "llama-cpp")
		f.blockRun = true
		extDir := filepath.Join(t.TempDir(), "user-external")
		extA := filepath.Join(extDir, "a.toml")
		extB := filepath.Join(extDir, "b.toml")
		must(t, f.writeConfig(extA, "zh-core"))
		must(t, f.writeConfig(extB, "zh-svg-pelican"))

		tasks, failure := f.s.StartRuns(StartRunsRequest{ConfigPaths: []string{extA, extB}})
		mustAPI(t, failure)
		select {
		case <-f.runStarted:
		case <-time.After(10 * time.Second):
			t.Fatal("timed out waiting for first external run to start")
		}
		for _, task := range f.s.RunTasks() {
			_, apiErr := f.s.CancelRun(task.TaskId)
			mustAPI(t, apiErr)
		}
		_ = f.done(t, tasks)
		mustExist(t, extA)
		mustExist(t, extB)
	})
}
