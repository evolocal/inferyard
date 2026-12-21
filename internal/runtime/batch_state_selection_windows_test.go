//go:build windows

package runtime

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"

	"inferyard/internal/analysis"
)

func winShortPathName(t *testing.T, p string) string {
	t.Helper()
	longPtr, err := windows.UTF16PtrFromString(p)
	mustNoErr(t, err)
	n, err := windows.GetShortPathName(longPtr, nil, 0)
	assertT(t, err == nil && n > 0, "GetShortPathName size(%q): n=%d err=%v", p, n, err)
	buf := make([]uint16, n)
	written, err := windows.GetShortPathName(longPtr, &buf[0], n)
	assertT(t, err == nil && written > 0, "GetShortPathName(%q): written=%d err=%v", p, written, err)
	return windows.UTF16ToString(buf[:written])
}

func TestResolveResumeSourceWindowsNativeShortPath(t *testing.T) {
	base := t.TempDir()
	longRoot := filepath.Join(base, "runneradmin_long_profile_directory", "batch-win83")
	runDir, outsideLong := filepath.Join(longRoot, "runs", "run-01"), filepath.Join(base, "other_long_batch_directory", "runs", "run-01")
	_ = os.MkdirAll(runDir, 0o755)
	_ = os.MkdirAll(outsideLong, 0o755)
	canonRoot, _ := filepath.EvalSymlinks(longRoot)
	canonRun, _ := filepath.EvalSymlinks(runDir)
	wantRun := &analysis.BatchRun{Path: filepath.Clean(canonRun), Trial: &analysis.TrialData{Run: M{"run_id": "run-01", "trial_id": "t1"}}}
	hist := PlanHistory{Root: filepath.Clean(canonRoot), Runs: []*analysis.BatchRun{wantRun}}
	got, err := resolveResumeSource(hist, winShortPathName(t, canonRun))
	_, outErr := resolveResumeSource(hist, winShortPathName(t, outsideLong))
	assertT(t, err == nil && got == wantRun && outErr != nil, "short path: got=%+v err=%v outErr=%v", got, err, outErr)
}
