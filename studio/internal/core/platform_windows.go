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

type fileInodeKey struct {
	dev uint64
	ino uint64
}

func DiskFreeBytesForPath(string) *int64 { return nil }

func fileInodeLinks(path string, _ os.FileInfo) (fileInodeKey, uint64, bool) {
	p, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return fileInodeKey{}, 1, false
	}
	h, err := syscall.CreateFile(p, 0, syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE, nil, syscall.OPEN_EXISTING, syscall.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fileInodeKey{}, 1, false
	}
	defer func() { _ = syscall.CloseHandle(h) }()
	var bhfi syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(h, &bhfi); err != nil || bhfi.NumberOfLinks == 0 {
		return fileInodeKey{}, 1, false
	}
	ino := (uint64(bhfi.FileIndexHigh) << 32) | uint64(bhfi.FileIndexLow)
	return fileInodeKey{dev: uint64(bhfi.VolumeSerialNumber), ino: ino}, uint64(bhfi.NumberOfLinks), true
}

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
	if _, err := scriptFile.WriteString(windowsUpdateScriptContent()); err != nil {
		_ = scriptFile.Close()
		_ = os.Remove(scriptPath)
		return newUpdateErr("update_apply_failed", "core.update.err.windows_script_write_failed", err)
	}
	if err := scriptFile.Close(); err != nil {
		_ = os.Remove(scriptPath)
		return newUpdateErr("update_apply_failed", "core.update.err.windows_script_close_failed", err)
	}

	launchExe := plan.ExePath
	if plan.SkipRelaunch {
		launchExe = ""
	}
	if plan.PreserveDir != nil {
		plan.PreserveDir()
	}
	cmd := exec.Command(
		psPath, "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-ExecutionPolicy", "Bypass",
		"-File", scriptPath, "-TargetPid", strconv.Itoa(os.Getpid()), "-InstallerPath", plan.ArtifactPath,
		"-InstallDir", installDir, "-StagingDir", plan.StagingDir, "-LaunchExe", launchExe,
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
