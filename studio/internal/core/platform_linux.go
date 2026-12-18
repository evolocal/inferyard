//go:build linux

package core

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

func inspectPlatformInstallTarget(exePath string) updateInstallTarget {
	return inspectWritableDirInstallTarget(exePath)
}

func applyPlatformUpdate(_ context.Context, plan platformApplyPlan) error {
	if _, err := requireWritableInstallDir(plan); err != nil {
		return err
	}
	extractDir := filepath.Join(plan.StagingDir, "extract")
	extractedRoot, err := extractUpdateTarGz(plan.ArtifactPath, extractDir)
	if err != nil {
		return newUpdateErr("update_extract_failed", "core.update.err.linux_extract_failed", err)
	}
	defer func() { _ = os.RemoveAll(extractDir) }()
	if err := applyLinuxExtracted(extractedRoot, plan.ExePath); err != nil {
		return err
	}
	if plan.StagingDir != "" {
		_ = os.RemoveAll(plan.StagingDir)
	}
	if plan.Shutdown != nil {
		_ = plan.Shutdown()
	}
	if !plan.SkipRelaunch {
		if err := spawnLinuxRelaunch(os.Getpid(), plan.ExePath); err != nil {
			return newUpdateErr("update_relaunch_failed", "core.update.err.relaunch_failed_restart", err)
		}
	}
	if plan.RequestQuit != nil {
		plan.RequestQuit()
	}
	return nil
}

func spawnLinuxRelaunch(pid int, exePath string) error {
	script := `pid="$1"; exe="$2"; i=0; while kill -0 "$pid" 2>/dev/null && [ "$i" -lt 150 ]; do sleep 0.1; i=$((i+1)); done; exec "$exe"`
	cmd := exec.Command("/bin/sh", "-c", script, "relaunch", strconv.Itoa(pid), exePath)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return cmd.Start()
}
