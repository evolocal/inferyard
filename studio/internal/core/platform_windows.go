//go:build windows

package core

import (
	"context"
	"inferyard/internal/supervisor/proctree"
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

func inspectPlatformInstallTarget(exePath string) updateInstallTarget {
	return inspectWritableDirInstallTarget(exePath)
}

func applyPlatformUpdate(_ context.Context, plan platformApplyPlan) error {
	installDir, err := requireWritableInstallDir(plan)
	if err != nil {
		return err
	}
	psPath, err := exec.LookPath("powershell.exe")
	if err != nil {
		return newUpdateErr("update_apply_failed", "core.update.err.windows_powershell_missing", err)
	}
	scriptFile, err := os.CreateTemp("", "inferyard-studio-update-*.ps1")
	if err != nil {
		return newUpdateErr("update_apply_failed", "core.update.err.windows_script_create_failed", err)
	}
	scriptPath := scriptFile.Name()
	_, writeErr := scriptFile.WriteString(windowsUpdateScriptContent())
	closeErr := scriptFile.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(scriptPath)
		return newUpdateErr("update_apply_failed", pickStr(writeErr != nil, "core.update.err.windows_script_write_failed", "core.update.err.windows_script_close_failed"), pick(writeErr != nil, writeErr, closeErr))
	}
	if plan.PreserveDir != nil {
		plan.PreserveDir()
	}
	cmd := exec.Command(
		psPath, "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-ExecutionPolicy", "Bypass",
		"-File", scriptPath, "-TargetPid", strconv.Itoa(os.Getpid()), "-InstallerPath", plan.ArtifactPath,
		"-InstallDir", installDir, "-StagingDir", plan.StagingDir, "-LaunchExe", pickStr(plan.SkipRelaunch, "", plan.ExePath),
		"-ErrorRecordPath", plan.ErrorRecordPath, "-TargetVersion", plan.TargetVersion, "-ReleaseURL", plan.ReleaseURL,
	)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: proctree.WindowsDetachedFlags}
	if err := cmd.Start(); err != nil {
		_ = os.Remove(scriptPath)
		return newUpdateErr("update_apply_failed", "core.update.err.windows_installer_launch_failed", err)
	}
	if plan.Shutdown != nil {
		_ = plan.Shutdown()
	}
	if plan.RequestQuit != nil {
		plan.RequestQuit()
	}
	return nil
}
