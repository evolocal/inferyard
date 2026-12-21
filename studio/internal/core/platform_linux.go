//go:build linux

package core

import (
	"context"
	"os"
	"path/filepath"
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
	return finalizeUnixPlatformUpdate(plan, plan.ExePath, "core.update.err.relaunch_failed_restart", false)
}
