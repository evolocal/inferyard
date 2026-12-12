package core

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
)

func overallOf(t *testing.T, task DownloadTask) float64 {
	t.Helper()
	if task.OverallPercent == nil {
		t.Fatalf("overall_percent missing for %+v", task)
	}
	return *task.OverallPercent
}

func newPolystrataProgressEntry(kind string) *downloadEntry {
	return &downloadEntry{Task: DownloadTask{Kind: kind, TaskId: "t1", State: "downloading", Stage: "preflight", StartedAt: now()}}
}

func TestOverallPercentWeightedMonotonicAndDoneOnly(t *testing.T) {
	svc := newTestService(t, Options{})
	d := newPolystrataProgressEntry("polystrata")
	svc.mu.Lock()
	svc.registerDownloadLocked(d)
	svc.mu.Unlock()
	if got := overallOf(t, d.Task); got != 0 {
		t.Fatalf("initial overall = %v, want 0", got)
	}
	if d.Task.StageStartedAt == "" {
		t.Fatal("stage_started_at not set at registration")
	}
	st := 4
	step := func(n int) *int { return &n }
	total := int64(1000)
	half, full := int64(500), int64(1000)
	pct := func(v float64) *float64 { return &v }
	cases := []struct {
		ev   transferProgressLine
		want float64
	}{
		{transferProgressLine{Stage: "preflight", Step: step(1), StepTotal: &st}, 0},
		{transferProgressLine{Stage: "downloading_runtime", Step: step(2), StepTotal: &st, DownloadedBytes: &half, TotalBytes: &total}, 5 + 20},
		{transferProgressLine{Stage: "downloading_runtime", Step: step(2), StepTotal: &st, DownloadedBytes: &full, TotalBytes: &total}, 45},
		{transferProgressLine{Stage: "setup_engine", Step: step(3), StepTotal: &st}, 45},
		{transferProgressLine{Stage: "setup_engine", Step: step(3), StepTotal: &st, Percent: pct(50)}, 45 + 22.5},
		// A second pip run inside setup_engine drops the in-phase percent; overall must not regress.
		{transferProgressLine{Stage: "setup_engine", Step: step(3), StepTotal: &st, Percent: pct(5)}, 67.5},
		{transferProgressLine{Stage: "verifying", Step: step(4), StepTotal: &st, Percent: pct(100)}, overallProgressCap},
	}
	prevStageAt := d.Task.StageStartedAt
	for i, c := range cases {
		svc.applyTransferProgress(d, c.ev)
		if got := overallOf(t, d.Task); got != c.want {
			t.Fatalf("case %d overall = %v, want %v", i, got, c.want)
		}
		if d.Task.StageStartedAt == "" {
			t.Fatalf("case %d stage_started_at empty", i)
		}
	}
	if d.Task.StageStartedAt < prevStageAt {
		t.Fatalf("stage_started_at went backwards: %q < %q", d.Task.StageStartedAt, prevStageAt)
	}
	svc.mu.Lock()
	d.Task.State, d.Task.Stage = "done", ""
	advanceDownloadProgress(&d.Task, d.Task)
	svc.mu.Unlock()
	if got := overallOf(t, d.Task); got != 100 {
		t.Fatalf("done overall = %v, want 100", got)
	}
}

func TestOverallPercentPolystrataModelWeights(t *testing.T) {
	task := DownloadTask{Kind: "polystrata_model", State: "downloading", Stage: "downloading_model", Step: ptr(2), StepTotal: ptr(3), Percent: ptr(50.0)}
	advanceDownloadProgress(&task, DownloadTask{})
	if got := overallOf(t, task); got != 5+42.5 {
		t.Fatalf("model overall = %v, want 47.5", got)
	}
}

func TestOverallPercentSkipsUnweightedDownloads(t *testing.T) {
	task := DownloadTask{Kind: "model", State: "downloading", Stage: "downloading", Percent: ptr(40.0)}
	advanceDownloadProgress(&task, DownloadTask{})
	if task.OverallPercent != nil {
		t.Fatalf("plain model download got overall %v, want nil", *task.OverallPercent)
	}
	task.State = "done"
	advanceDownloadProgress(&task, task)
	if task.OverallPercent != nil {
		t.Fatal("plain download must not fabricate overall_percent on done")
	}
}

func TestStageStartedAtResetsOnPhaseChangeOnly(t *testing.T) {
	task := DownloadTask{Kind: "polystrata", State: "downloading", Stage: "downloading_runtime", Step: ptr(2), StepTotal: ptr(4), StageStartedAt: "2000-01-01T00:00:00Z"}
	prev := task
	task.Stage = "extracting"
	advanceDownloadProgress(&task, prev)
	if task.StageStartedAt != "2000-01-01T00:00:00Z" {
		t.Fatalf("same phase reset stage clock: %q", task.StageStartedAt)
	}
	prev = task
	task.Stage, task.Step = "setup_engine", ptr(3)
	advanceDownloadProgress(&task, prev)
	if task.StageStartedAt == "2000-01-01T00:00:00Z" {
		t.Fatal("phase change did not reset stage clock")
	}
}

func TestManagedInstallerSinkDrivesInPhasePercent(t *testing.T) {
	svc := newTestService(t, Options{})
	d := &downloadEntry{Task: DownloadTask{
		Kind: "engine", TaskId: "m1", State: "downloading", Stage: "preparing_uv", RequestedSourceUrl: "vllm:r1:b1",
		Step: ptr(1), StepTotal: ptr(4), StartedAt: now(),
	}}
	svc.mu.Lock()
	svc.registerDownloadLocked(d)
	svc.mu.Unlock()
	svc.setManagedEngineStage(d, "installing_packages", 3)
	if got := overallOf(t, d.Task); got != 20 {
		t.Fatalf("install phase start overall = %v, want 20", got)
	}
	sink := svc.managedInstallerSink(d)
	sink("Resolved 2 packages in 1s")
	sink("Prepared 2 packages in 1s")
	if d.Task.Percent == nil || *d.Task.Percent != 70 || d.Task.Detail == nil {
		t.Fatalf("in-phase percent/detail = %v/%v", d.Task.Percent, d.Task.Detail)
	}
	if got := overallOf(t, d.Task); got != 20+49 {
		t.Fatalf("install overall = %v, want 69", got)
	}
	svc.setManagedEngineStage(d, "registering_engine", 4)
	if d.Task.Percent != nil || overallOf(t, d.Task) != 90 {
		t.Fatalf("register phase percent=%v overall=%v", d.Task.Percent, *d.Task.OverallPercent)
	}
	svc.finishManagedEngineInstall(context.Background(), d, "/tmp/inst.json", nil)
	if overallOf(t, d.Task) != 100 {
		t.Fatalf("done overall = %v", *d.Task.OverallPercent)
	}
}

func TestHelperProcessPrintInstallerLines(t *testing.T) {
	if os.Getenv("INFERYARD_HELPER_INSTALLER_LINES") != "1" {
		return
	}
	fmt.Fprint(os.Stderr, "Resolved 1 package in 1ms\n")
	fmt.Fprint(os.Stdout, "Installed 1 package in 1ms")
	os.Exit(0)
}

func TestRunCombinedOutputStreamsLinesToSink(t *testing.T) {
	var lines []string
	ctx := withInstallLineSink(context.Background(), func(s string) { lines = append(lines, s) })
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperProcessPrintInstallerLines$")
	cmd.Env = append(os.Environ(), "INFERYARD_HELPER_INSTALLER_LINES=1")
	out, err := runCombinedOutput(ctx, cmd)
	if err != nil {
		t.Fatalf("helper failed: %v (%s)", err, out)
	}
	if len(lines) != 2 || lines[0] != "Resolved 1 package in 1ms" || lines[1] != "Installed 1 package in 1ms" {
		t.Fatalf("lines = %q out = %q", lines, out)
	}
}

func TestOverallPercentPrebuiltThenInstallerStrictlyIncreases(t *testing.T) {
	svc := newTestService(t, Options{})
	d := newPolystrataProgressEntry("polystrata")
	svc.mu.Lock()
	svc.registerDownloadLocked(d)
	svc.mu.Unlock()
	st, s1, s2, s3, s4 := 4, 1, 2, 3, 4
	rt, pb, zero := int64(223), int64(330), int64(0)
	pct := func(v float64) *float64 { return &v }
	str := func(v string) *string { return &v }
	seq := []transferProgressLine{
		{Stage: "preflight", Step: &s1, StepTotal: &st, Detail: str("checking prerequisites")},
		{Stage: "downloading_runtime", Step: &s2, StepTotal: &st, DownloadedBytes: &rt, TotalBytes: &rt, Percent: pct(100)},
		{Stage: "setup_engine", Step: &s3, StepTotal: &st, DownloadedBytes: &zero, Detail: str("creating Python environment")},
		{Stage: "setup_engine", Step: &s3, StepTotal: &st, DownloadedBytes: &pb, TotalBytes: &pb, Detail: str("downloading prebuilt strata-poly")},
		{Stage: "setup_engine", Step: &s3, StepTotal: &st, DownloadedBytes: &zero, Detail: str("installing runtime packages")},
		{Stage: "setup_engine", Step: &s3, StepTotal: &st, DownloadedBytes: &zero, Percent: pct(5), Detail: str("Resolved 4 packages in 1s")},
		{Stage: "setup_engine", Step: &s3, StepTotal: &st, DownloadedBytes: &zero, Percent: pct(21.25), Detail: str("Downloaded torch (1/4)")},
		{Stage: "setup_engine", Step: &s3, StepTotal: &st, DownloadedBytes: &zero, Percent: pct(70), Detail: str("Prepared 4 packages in 3s")},
		{Stage: "setup_engine", Step: &s3, StepTotal: &st, DownloadedBytes: &zero, Percent: pct(100), Detail: str("Installed 4 packages in 1s")},
		{Stage: "verifying", Step: &s4, StepTotal: &st, DownloadedBytes: &zero, Detail: str("verifying PolyStrata engine")},
	}
	got := make([]float64, len(seq))
	for i, ev := range seq {
		svc.applyTransferProgress(d, ev)
		got[i] = overallOf(t, d.Task)
	}
	if prebuiltDone := got[3]; prebuiltDone != 45+45*prebuiltSetupShare {
		t.Fatalf("prebuilt complete overall = %v, want %v (got %v)", prebuiltDone, 45+45*prebuiltSetupShare, got)
	}
	for i := 5; i <= 8; i++ {
		if got[i] <= got[i-1] {
			t.Fatalf("installer step %d did not increase overall: %v", i, got)
		}
	}
	if got[8] != 90 || got[9] != 90 {
		t.Fatalf("installer done/verify start = %v/%v, want 90/90 (%v)", got[8], got[9], got)
	}
}

func TestOverallPercentInstallerUsesFullSetupRangeWithoutPrebuilt(t *testing.T) {
	task := DownloadTask{Kind: "polystrata", State: "downloading", Stage: "setup_engine", Step: ptr(3), StepTotal: ptr(4), Percent: ptr(50.0)}
	advanceDownloadProgress(&task, task)
	if got := overallOf(t, task); got != 45+22.5 {
		t.Fatalf("no-prebuilt installer overall = %v, want 67.5", got)
	}
}

func TestIsManagedEngineInstallTask(t *testing.T) {
	if !IsManagedEngineInstallTask(DownloadTask{Kind: "engine", RequestedSourceUrl: "vllm:r1:b1"}) {
		t.Fatal("managed identity not recognised")
	}
	if IsManagedEngineInstallTask(DownloadTask{Kind: "engine", RequestedSourceUrl: "https://example.com/a.zip"}) {
		t.Fatal("plain engine download reported as managed")
	}
	if len(ManagedEngineInstallStages) != 4 || ManagedEngineInstallStages[2] != "installing_packages" {
		t.Fatalf("stages = %v", ManagedEngineInstallStages)
	}
}
