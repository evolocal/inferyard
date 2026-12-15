package core

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestAdvanceDownloadProgressVenvEngineUpdate(t *testing.T) {
	task := DownloadTask{
		Kind: "engine_update", State: "downloading", Stage: "preparing_uv",
		Step: ptr(1), StepTotal: ptr(len(VenvEngineUpdateStages)),
	}
	advanceDownloadProgress(&task, task)
	if task.OverallPercent == nil || *task.OverallPercent != 0 {
		t.Fatalf("preparing_uv OverallPercent = %v, want 0", task.OverallPercent)
	}

	prev := task
	task.Stage, task.Step, task.Percent = "installing_packages", ptr(2), nil
	advanceDownloadProgress(&task, prev)
	if task.OverallPercent == nil || *task.OverallPercent != 5 {
		t.Fatalf("installing_packages start OverallPercent = %v, want 5", task.OverallPercent)
	}

	prev = task
	task.Percent = ptr(50.0)
	advanceDownloadProgress(&task, prev)
	if task.OverallPercent == nil || *task.OverallPercent != 45 {
		t.Fatalf("installing_packages 50%% OverallPercent = %v, want 45", task.OverallPercent)
	}

	// Regression guard: stage-only fallback (no Step) maps installing_packages & legacy upgrading to phase 1.
	legacy := DownloadTask{Kind: "engine_update", State: "downloading", Stage: "upgrading", Percent: ptr(50.0)}
	advanceDownloadProgress(&legacy, legacy)
	if legacy.OverallPercent == nil || *legacy.OverallPercent != 45 {
		t.Fatalf("legacy upgrading fallback OverallPercent = %v, want 45", legacy.OverallPercent)
	}

	prev = task
	task.Stage, task.Step, task.Percent = "verifying_installation", ptr(3), nil
	advanceDownloadProgress(&task, prev)
	if task.OverallPercent == nil || *task.OverallPercent != 85 {
		t.Fatalf("verifying_installation OverallPercent = %v, want 85", task.OverallPercent)
	}

	prev = task
	task.Percent = ptr(100.0)
	advanceDownloadProgress(&task, prev)
	if task.OverallPercent == nil || *task.OverallPercent != overallProgressCap {
		t.Fatalf("non-terminal cap OverallPercent = %v, want %v", task.OverallPercent, overallProgressCap)
	}

	prev = task
	task.State, task.Stage, task.Percent = "done", "", ptr(100.0)
	advanceDownloadProgress(&task, prev)
	if task.OverallPercent == nil || *task.OverallPercent != 100 {
		t.Fatalf("done OverallPercent = %v, want 100", task.OverallPercent)
	}
}

func TestVenvEngineUpdateStreamsUVProgressAndPhases(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake uv shell script requires POSIX sh")
	}

	dir := t.TempDir()
	mlxInst, _, siteDir := setupVenvEngineFixture(t, filepath.Join(dir, "mlx-venv"), "mlx-lm", "mlx-lm", "mlx_lm-0.31.0.dist-info", "0.31.0")
	fakeUV := filepath.Join(dir, "fake-uv")
	script := fmt.Sprintf(`#!/bin/sh
set -e
printf 'Resolved 4 packages in 10ms\n' >&2
printf 'Downloaded mlx-lm\n' >&2
printf 'Prepared 2 packages in 20ms\n' >&2
printf '+ mlx-lm==0.32.2\n' >&2
printf 'Installed 2 packages in 5ms\n' >&2
cat <<'EOF' > %q
Name: mlx-lm
Version: 0.32.2
EOF
`, filepath.Join(siteDir, "METADATA"))
	mustWriteFile(t, fakeUV, []byte(script), 0o755)

	origFindUV := managedEngineFindUV
	managedEngineFindUV = func(_ context.Context, _ string) (string, bool) { return fakeUV, true }
	t.Cleanup(func() { managedEngineFindUV = origFindUV })

	svc := newTestService(t, Options{
		SettingsPath: filepath.Join(dir, "settings.json"),
		EngineUpdate: EngineUpdateOptions{Platform: "darwin/arm64"},
	})
	configureTestService(svc, "", mlxInst)
	engName := svc.Registry().Engines[0].Name

	_, cursor := svc.Bus.Recent(0)
	task, apiErr := svc.UpdateEngine(engName)
	if apiErr != nil || task.Kind != "engine_update" {
		t.Fatalf("UpdateEngine failed: task=%+v err=%+v", task, apiErr)
	}
	if task.Stage != "preparing_uv" || task.Step == nil || *task.Step != 1 || task.StepTotal == nil || *task.StepTotal != 3 {
		t.Fatalf("unexpected initial upgrade task stage/step: %+v", task)
	}

	done := waitDownloadState(t, svc, func(d DownloadTask) bool {
		return d.TaskId == task.TaskId && (d.State == "done" || d.State == "failed")
	})
	if done.State != "done" {
		t.Fatalf("venv upgrade did not succeed: %+v", done)
	}
	if done.Percent == nil || *done.Percent != 100 || done.OverallPercent == nil || *done.OverallPercent != 100 {
		t.Fatalf("expected 100%% on done, got percent=%v overall=%v", done.Percent, done.OverallPercent)
	}

	events, _, _ := svc.Bus.After(cursor)
	var stages []string
	var sawLiveDetail, sawMidProgress bool
	lastOverall := -1.0
	for _, ev := range events {
		if ev.Type != "download.state" {
			continue
		}
		var env struct {
			Task DownloadTask `json:"task"`
		}
		if err := json.Unmarshal(ev.Data, &env); err != nil {
			t.Fatalf("unmarshal download.state payload: %v", err)
		}
		snap := env.Task
		if snap.TaskId != task.TaskId {
			continue
		}
		if snap.Stage != "" && (len(stages) == 0 || stages[len(stages)-1] != snap.Stage) {
			stages = append(stages, snap.Stage)
		}
		if snap.OverallPercent != nil {
			if *snap.OverallPercent < lastOverall {
				t.Fatalf("OverallPercent regressed from %v to %v", lastOverall, *snap.OverallPercent)
			}
			lastOverall = *snap.OverallPercent
			if snap.Stage == "installing_packages" && *snap.OverallPercent > 5 && *snap.OverallPercent <= 85 {
				sawMidProgress = true
			}
		}
		if snap.Detail != nil && strings.TrimSpace(*snap.Detail) != "" {
			sawLiveDetail = true
		}
	}
	for _, wantStage := range VenvEngineUpdateStages {
		if !slices.Contains(stages, wantStage) {
			t.Fatalf("expected stage %q in emitted sequence %v", wantStage, stages)
		}
	}
	if !sawMidProgress {
		t.Fatalf("expected intermediate installing_packages progress events, stages=%v", stages)
	}
	if !sawLiveDetail {
		t.Fatal("expected live uv output detail on engine_update progress events")
	}
}
