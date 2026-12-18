package core

import (
	"context"
	"fmt"
	iyruntime "inferyard/internal/runtime"
	"inferyard/studio/internal/inferyard"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testService(t *testing.T) *Service {
	t.Helper()
	ctx, c := context.WithCancel(context.Background())
	t.Cleanup(c)
	s, e := New(ctx, Options{SettingsPath: filepath.Join(t.TempDir(), "settings.json"), HostStatePath: filepath.Join(t.TempDir(), "host.json")})
	must(t, e)
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s
}

func config(t *testing.T, root, bundle string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	mustWriteJSON(t, filepath.Join(filepath.Dir(p), bundle+".json"), map[string]string{"bundle_id": bundle}, 0o600)
	mustWriteFile(t, p, []byte(fmt.Sprintf("[output]\nroot = %q\n[bundle]\npath = %q\n[endpoint]\nserver_pid = 1\nprocess_start_ticks = 1\n", root, bundle+".json")), 0o600)
	return p
}

func wait(t *testing.T, f func() bool) {
	t.Helper()
	end := time.Now().Add(5 * time.Second)
	for time.Now().Before(end) {
		if f() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func mustResolve(t *testing.T, root, path string) string {
	t.Helper()
	p, e := Resolve(root, path)
	must(t, e)
	return p
}

func quoteWizardArg(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func TestQueueCancellationAndExitMapping(t *testing.T) {
	started := make(chan struct{}, 1)
	restoreCancel := SetTestExecuteSingleRun(func(ctx context.Context, _ iyruntime.SingleRunOptions) iyruntime.RunResult {
		started <- struct{}{}
		<-ctx.Done()
		return iyruntime.RunResult{ExitCode: inferyard.ExitCancelled, Status: "interrupted", Completeness: "incomplete"}
	})
	s := testService(t)
	ws := t.TempDir()
	root := filepath.Join(ws, "results")
	s.settings.WorkspaceRoot = &ws
	tasks, e := s.StartRuns(StartRunsRequest{ConfigPaths: []string{config(t, root, "a"), config(t, root, "b")}})
	mustAPI(t, e)
	<-started
	if queued, e := s.CancelRun(tasks[1].TaskId); e != nil || queued.State != "cancelled" || queued.Exit != nil || queued.FinishedAt == nil {
		t.Fatalf("queued cancellation: %+v %v", queued, e)
	}
	_, e = s.CancelRun(tasks[0].TaskId)
	mustAPI(t, e)
	wait(t, func() bool { v, _ := s.RunDetail(tasks[0].TaskId); return v.Task.State == "cancelled" })
	restoreCancel()
	if v, _ := s.RunDetail(tasks[0].TaskId); v.Task.Exit.ExitCode != 130 {
		t.Fatal(v)
	}
	select {
	case <-started:
		t.Fatal("cancelled queued run executed")
	default:
	}
	if _, e = s.CancelRun(tasks[0].TaskId); e == nil || e.Details["reason"] != "invalid_state" {
		t.Fatal(e)
	}
	wantStates := map[int]string{0: "done", 2: "failed", 3: "done", 4: "failed", 130: "cancelled"}
	for _, code := range []int{0, 2, 3, 4, 130} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			t.Cleanup(SetTestExecuteSingleRun(func(_ context.Context, _ iyruntime.SingleRunOptions) iyruntime.RunResult {
				return iyruntime.RunResult{ExitCode: code, Status: "complete", Completeness: "complete", Limitations: []string{}}
			}))
			s := testService(t)
			ws := t.TempDir()
			s.settings.WorkspaceRoot = &ws
			ts, e := s.StartRuns(StartRunsRequest{ConfigPaths: []string{config(t, filepath.Join(ws, "results"), "a")}, AllowSingleBundle: ptr(true)})
			mustAPI(t, e)
			wait(t, func() bool { v, _ := s.RunDetail(ts[0].TaskId); return terminal(v.Task.State) })
			v, _ := s.RunDetail(ts[0].TaskId)
			if v.Task.State != wantStates[code] || (code == 3 && str(v.Task.Exit.Completeness) != "incomplete") {
				t.Fatal(v)
			}
		})
	}
}

func TestContainmentAndSourceValidation(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	if _, e := Resolve(root, "../escape"); e == nil {
		t.Fatal("escape")
	}
	if e := os.Symlink(outside, filepath.Join(root, "link")); e == nil {
		if _, e = Resolve(root, "link/new"); e == nil {
			t.Fatal("symlink escape")
		}
	}
	good := "https://huggingface.co/org/repo/blob/0123456789012345678901234567890123456789/m.gguf"
	if !validSource(good) {
		t.Fatal("valid source")
	}
	for _, v := range []string{"https://example.com/a.gguf", "https://huggingface.co/org/repo/blob/main/m.gguf", good + "?token=secret"} {
		if validSource(v) {
			t.Fatal(v)
		}
	}
}

func TestReportCreationAndResumeValidation(t *testing.T) {
	s := testService(t)
	ws := t.TempDir()
	root := filepath.Join(ws, "results")
	run := filepath.Join(root, "run")
	entries, dirErr := os.ReadDir("../../../internal/reporting/testdata/sealed_run")
	must(t, dirErr)
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		raw, readErr := os.ReadFile(filepath.Join("../../../internal/reporting/testdata/sealed_run", ent.Name()))
		must(t, readErr)
		mustWriteFile(t, filepath.Join(run, ent.Name()), raw, 0o600)
	}
	s.settings.WorkspaceRoot = &ws
	if _, apiErr := s.Resume(ResumeRunRequest{FromRun: run}); apiErr == nil || apiErr.Details["reason"] != "not_resumable" {
		t.Fatal(apiErr)
	}
	if _, apiErr := s.CreateReport(CreateReportRequest{[]string{run, run}}); apiErr == nil || apiErr.Code != "invalid_request" {
		t.Fatal(apiErr)
	}
	r, apiErr := s.CreateReport(CreateReportRequest{[]string{run}})
	mustAPI(t, apiErr)
	if r.RunIds[0] != "sealed_run" || str(r.RunPaths[0]) != mustResolve(t, root, run) {
		t.Fatal(r)
	}
	if r2, apiErr2 := s.CreateReport(CreateReportRequest{[]string{run}}); apiErr2 != nil || r2.ReportId == r.ReportId {
		t.Fatal(r2, apiErr2)
	}
	_ = os.RemoveAll(run)
	if _, rs, apiErr3 := s.Reports(); apiErr3 != nil || len(rs) != 2 || rs[0].RunPaths[0] != nil {
		t.Fatal(rs, apiErr3)
	}

	// Verify WizardExecute("report"): canceled ctx writes nothing, valid run returns "complete",
	// and duplicate run preserves "duplicate_report_run" in Limitations.
	runWiz := filepath.Join(root, "run-wiz")
	for _, ent := range entries {
		if ent.IsDir() {
			continue
		}
		raw, readErr := os.ReadFile(filepath.Join("../../../internal/reporting/testdata/sealed_run", ent.Name()))
		must(t, readErr)
		mustWriteFile(t, filepath.Join(runWiz, ent.Name()), raw, 0o600)
	}
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	canceledOut := filepath.Join(ws, "reports", "wiz-canceled")
	if _, cErr := s.WizardExecute(canceledCtx, WizardRequest{Command: "inferyard report --runs " + quoteWizardArg(runWiz) + " --out " + quoteWizardArg(canceledOut)}); cErr == nil || cErr.Code != "cancelled" {
		t.Fatalf("expected cancelled error, got %+v", cErr)
	}
	if _, statErr := os.Lstat(canceledOut); !os.IsNotExist(statErr) {
		t.Fatalf("canceled WizardExecute wrote output dir: %v", statErr)
	}
	okOut := filepath.Join(ws, "reports", "wiz-ok")
	wRes, wErr := s.WizardExecute(context.Background(), WizardRequest{Command: "inferyard report --runs " + quoteWizardArg(runWiz) + " --out " + quoteWizardArg(okOut)})
	if wErr != nil || wRes.ExitCode != 0 || wRes.Status != "complete" {
		t.Fatalf("expected complete/0, got res=%+v err=%+v", wRes, wErr)
	}
	dupOut := filepath.Join(ws, "reports", "wiz-dup")
	dupRes, dupErr := s.WizardExecute(context.Background(), WizardRequest{Command: "inferyard report --runs " + quoteWizardArg(runWiz) + " " + quoteWizardArg(runWiz) + " --out " + quoteWizardArg(dupOut)})
	if dupErr != nil || dupRes.ExitCode != 4 || dupRes.Status != "error" || len(dupRes.Limitations) != 1 || dupRes.Limitations[0] != "duplicate_report_run" {
		t.Fatalf("expected error/4 duplicate_report_run, got res=%+v err=%+v", dupRes, dupErr)
	}
}
