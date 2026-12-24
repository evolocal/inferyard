package preparation

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"inferyard/internal/evidence"
	"inferyard/internal/platforms"
)

func TestBindServiceRejectsRootChangeDuringWorkerObservation(t *testing.T) {
	exeResolved, err := evidence.ResolvePathStrict(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	origInspect, origWorkers := bindInspectLiveFn, bindObserveWorkersFn
	t.Cleanup(func() {
		bindInspectLiveFn, bindObserveWorkersFn = origInspect, origWorkers
	})
	for _, tc := range []struct {
		name   string
		code   string
		mutate func(*platforms.LiveProcessSnapshot)
	}{
		{name: "cwd", code: "local_engine_service_changed", mutate: func(s *platforms.LiveProcessSnapshot) { s.CWD += "-moved" }},
		{name: "start-ticks", code: "local_engine_pid_reused", mutate: func(s *platforms.LiveProcessSnapshot) { s.StartTicks++ }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			port := bindTestFreePort(t)
			fix := bindTestBuildFixture(t, filepath.Join(tmp, "fixture"), exeResolved, port, []string{
				"-test.run=^TestBindServiceHelperProcess$", "--", "-m", "$MODEL", "-c", "4096", "-ngl", "99", "--host", "127.0.0.1", "--port", "$PORT",
			}, true)
			cmd, _, _ := bindTestStartHelper(t, "listen", fix.workDir,
				"-test.run=^TestBindServiceHelperProcess$", "--", "-m", fix.modelPath, "-c", "4096", "-ngl", "99", "--host", "127.0.0.1", "--port", strconv.Itoa(port),
			)
			base, err := origInspect(cmd.Process.Pid)
			if err != nil {
				t.Fatal(err)
			}
			mutated := base
			tc.mutate(&mutated)
			changed := false
			bindInspectLiveFn = func(pid int) (platforms.LiveProcessSnapshot, error) {
				if changed {
					return mutated, nil
				}
				return origInspect(pid)
			}
			bindObserveWorkersFn = func(pid int) ([]map[string]any, error) {
				rows, err := origWorkers(pid)
				changed = true
				return rows, err
			}
			_, err = BindService(context.Background(), BindServiceOptions{
				CandidatePath: fix.candidatePath, PID: cmd.Process.Pid,
				Endpoint: "http://127.0.0.1:" + strconv.Itoa(port), OutDir: filepath.Join(tmp, "bound"),
			})
			var pf *evidence.PreflightError
			if !errors.As(err, &pf) || pf.Code != tc.code {
				t.Fatalf("err = %v, want %s", err, tc.code)
			}
			if !changed {
				t.Fatal("worker observation was not performed")
			}
		})
	}
}
