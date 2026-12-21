//go:build !windows

package core

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

func finalizeUnixPlatformUpdate(plan platformApplyPlan, target, errKey string, openApp bool) error {
	if plan.StagingDir != "" {
		_ = os.RemoveAll(plan.StagingDir)
	}
	if plan.Shutdown != nil {
		_ = plan.Shutdown()
	}
	if !plan.SkipRelaunch {
		execLine := pickStr(openApp, `exec open -n "$target"`, `exec "$target"`)
		script := `pid="$1"; target="$2"; i=0; while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 150 ]; do sleep 0.1; i=$((i+1)); done; ` + execLine
		cmd := exec.Command("/bin/sh", "-c", script, "relaunch", strconv.Itoa(os.Getpid()), target)
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if err := cmd.Start(); err != nil {
			return newUpdateErr("update_relaunch_failed", errKey, err)
		}
	}
	if plan.RequestQuit != nil {
		plan.RequestQuit()
	}
	return nil
}
